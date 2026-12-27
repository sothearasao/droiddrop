// Package usb sends files through adb. It packs them into several parallel tar
// streams that the phone's own tar unpacks, so no app is needed.
package usb

import (
	"archive/tar"
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"droiddrop/internal/adb"
	"droiddrop/internal/event"
	"droiddrop/internal/local"
	"droiddrop/internal/scan"
	"droiddrop/internal/verify"
)

const (
	DefaultDest = "/sdcard/Download/DroidDrop"
	// Small enough that streams finish together, and that a dropped cable
	// costs little to repeat.
	batchBytes = 32 << 20
	batchFiles = 500
	attempts   = 3
	drops      = 20 // reconnections allowed for one batch
	poll       = time.Second
)

type Device struct {
	Serial string `json:"serial"`
	Model  string `json:"model"`
	State  string `json:"state"`
}

func Devices(ctx context.Context) ([]Device, error) {
	out, err := adb.Devices(ctx)
	if err != nil {
		return nil, err
	}
	return parseDevices(out), nil
}

func parseDevices(out string) []Device {
	devs := []Device{}
	for _, line := range strings.Split(out, "\n") {
		f := strings.Fields(line)
		if len(f) < 2 || strings.HasPrefix(line, "List of") || strings.HasPrefix(line, "*") {
			continue
		}
		d := Device{Serial: f[0], State: f[1], Model: f[0]}
		for _, kv := range f[2:] {
			if m, ok := strings.CutPrefix(kv, "model:"); ok {
				d.Model = strings.ReplaceAll(m, "_", " ")
			}
		}
		devs = append(devs, d)
	}
	return devs
}

// reconnectWait is how long an unplugged phone may stay away.
var reconnectWait = 5 * time.Minute

// back waits for the phone if it is gone. It reports whether it had been gone
// and has come back, in which case the failure was not the transfer's fault.
func (s *Sender) back(ctx context.Context) bool {
	gone := false
	for end := time.Now().Add(reconnectWait); time.Now().Before(end); {
		if adb.Ready(ctx, s.adb, s.Serial) {
			if gone {
				s.Rep.SetNote("")
			}
			return gone
		}
		gone = true
		s.Rep.SetNote("The phone is disconnected. Plug it in again to carry on.")
		select {
		case <-time.After(poll):
		case <-ctx.Done():
			return false
		}
	}
	return false
}

type Sender struct {
	Serial  string
	Dest    string
	Streams int
	Verify  bool // compare contents, not only sizes
	Rep     *event.Reporter

	adb string

	mu       sync.Mutex
	refusals []string // what the phone's tar complained about
}

func (s *Sender) Send(ctx context.Context, inputs []string) error {
	var err error
	if s.adb, err = adb.Find(); err != nil {
		return err
	}
	asked := s.Dest
	s.Dest = absolute(s.Dest)
	if s.Streams < 1 {
		s.Streams = 4
	}
	if _, err := s.shell(ctx, "mkdir -p "+quote(s.Dest)); err != nil {
		return fmt.Errorf("could not create %s on the phone: %w", s.Dest, err)
	}
	roots, err := scan.Roots(inputs, s.Rep.FileError)
	if err != nil {
		return err
	}
	if scan.Merge(roots, asked) {
		s.Rep.Status("Filling the existing folder " + s.Dest)
	}
	have, err := s.list(ctx, roots)
	if err != nil {
		return fmt.Errorf("could not list files on the phone: %w", err)
	}

	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	batches := make(chan []scan.Entry, s.Streams)

	var mu sync.Mutex
	var sent []scan.Entry
	var wg sync.WaitGroup
	for range s.Streams {
		wg.Add(1)
		go func() {
			defer wg.Done()
			stream := s.Rep.Stream()
			defer stream.Close()
			for b := range batches {
				ok, err := s.sendBatch(ctx, stream, b)
				if err != nil {
					cancel(err)
					return
				}
				mu.Lock()
				sent = append(sent, ok...)
				mu.Unlock()
			}
		}()
	}

	var skipped []verify.Item
	var batch []scan.Entry
	var size int64
	flush := func() error {
		if len(batch) == 0 {
			return nil
		}
		select {
		case batches <- batch:
			batch, size = nil, 0
			return nil
		case <-ctx.Done():
			return context.Cause(ctx)
		}
	}
	walkErr := scan.Walk(ctx, roots, s.Rep, func(e scan.Entry) error {
		if r, ok := have[e.Rel]; ok && !e.Dir && r.size == e.Size && near(r.mtime, e.MTime) {
			s.Rep.FilesSkipped.Add(1)
			s.Rep.BytesSkipped.Add(e.Size)
			if s.Verify {
				skipped = append(skipped, verify.Item{Entry: e, Had: e.Size})
			}
			return nil
		}
		// A big file gets its own stream so small ones never wait behind it.
		if e.Size >= batchBytes {
			select {
			case batches <- []scan.Entry{e}:
				return nil
			case <-ctx.Done():
				return context.Cause(ctx)
			}
		}
		batch = append(batch, e)
		size += e.Size
		if size >= batchBytes || len(batch) >= batchFiles {
			return flush()
		}
		return nil
	})
	if walkErr == nil {
		walkErr = flush()
	}
	close(batches)
	wg.Wait()
	if cause := context.Cause(ctx); cause != nil {
		return cause
	}
	if walkErr != nil {
		return walkErr
	}
	if !s.Verify {
		return s.checkSizes(ctx, roots, sent)
	}
	items := skipped
	for _, e := range sent {
		if !e.Dir {
			items = append(items, verify.Sent(e, 0))
		}
	}
	return verify.Run(ctx, s.Rep, s.Streams, items, verify.Phone{Hash: s.hash, Resend: s.resend})
}

// resend sends files without looking at what the phone has.
func (s *Sender) resend(ctx context.Context, all []scan.Entry) (sent []scan.Entry, err error) {
	stream := s.Rep.Stream()
	defer stream.Close()
	for len(all) > 0 {
		n, size := 0, int64(0)
		for n < len(all) && n < batchFiles && (n == 0 || size+all[n].Size <= batchBytes) {
			size += all[n].Size
			n++
		}
		ok, err := s.sendBatch(ctx, stream, all[:n])
		if err != nil {
			return sent, err
		}
		sent, all = append(sent, ok...), all[n:]
	}
	return sent, nil
}

// hash runs the phone's own sha256sum.
func (s *Sender) hash(ctx context.Context, _ int, ps []verify.Piece, read func(int64)) ([]string, error) {
	var names strings.Builder // passed on stdin, where length and odd names do not matter
	for _, p := range ps {
		names.WriteString("./" + p.Rel + "\x00")
	}
	run := "xargs -0 sha256sum; "
	if len(ps) == 1 { // perhaps a large one, so follow it
		run = "sha256sum " + quote("./"+ps[0].Rel) + " & " + reports(">&2")
		names.Reset()
	}
	var out bytes.Buffer
	stderr := reading{read: read}
	var err error
	for try, dropped := 0, 0; try < attempts; try++ {
		out.Reset()
		stderr.Reset()
		cmd := adb.Command(ctx, s.adb, s.Serial, // A missing file makes sha256sum fail, but the other sums still count.
			"cd "+quote(s.Dest)+" && { "+run+"echo END; }")
		cmd.Stdin, cmd.Stdout, cmd.Stderr = strings.NewReader(names.String()), &out, &stderr
		err = cmd.Run()
		if ctx.Err() != nil {
			return nil, context.Cause(ctx)
		}
		if err == nil && strings.HasSuffix(out.String(), "END\n") {
			break
		}
		if err == nil {
			err = errors.New("the USB connection was cut off")
		}
		if s.back(ctx) && dropped < drops {
			try, dropped = -1, dropped+1
		}
		select {
		case <-time.After(time.Duration(max(try, 0)+1) * time.Second):
		case <-ctx.Done():
			return nil, context.Cause(ctx)
		}
	}
	if err != nil {
		return nil, fmt.Errorf("%w %s", err, strings.TrimSpace(stderr.String()))
	}
	sums := map[string]string{}
	rest := strings.ReplaceAll(out.String(), " *./", "  ./") // some builds mark files read as they are
	for _, p := range ps {                                   // sums come in the order asked, so names with newlines work too
		tail := "  ./" + p.Rel + "\n"
		if len(rest) >= 64+len(tail) && rest[64:64+len(tail)] == tail {
			sums[p.Rel] = rest[:64]
			rest = rest[64+len(tail):]
		}
	}
	if len(sums) == 0 && strings.Contains(stderr.String(), "not found") {
		return nil, errors.New("this phone has no sha256sum, so contents cannot be checked over USB")
	}
	res := make([]string, len(ps))
	for i, p := range ps {
		res[i] = sums[p.Rel]
	}
	return res, nil
}

// absolute turns a folder such as "Movies" into a path in shared storage.
func absolute(dest string) string {
	if dest == "" {
		return DefaultDest
	}
	if !strings.HasPrefix(dest, "/") {
		dest = "/sdcard/" + dest
	}
	return path.Clean(dest)
}

// Folders lists the folders inside dir on the phone.
func Folders(ctx context.Context, serial, dir string) ([]string, error) {
	program, err := adb.Find()
	if err != nil {
		return nil, err
	}
	if dir == "" {
		dir = "/sdcard"
	}
	s := &Sender{Serial: serial, adb: program}
	out, err := s.shell(ctx, "cd "+quote(absolute(dir))+" && find . -mindepth 1 -maxdepth 1 -type d -print0")
	if err != nil {
		return nil, err
	}
	names := []string{}
	for _, n := range strings.Split(out, "\x00") {
		if n = strings.TrimPrefix(n, "./"); n != "" && n[0] != '.' {
			names = append(names, n)
		}
	}
	sort.Slice(names, func(i, j int) bool { return strings.ToLower(names[i]) < strings.ToLower(names[j]) })
	return names, nil
}

// sendBatch sends one tar stream, retrying if the connection drops. It returns
// the entries that were sent.
func (s *Sender) sendBatch(ctx context.Context, stream *event.Stream, batch []scan.Entry) ([]scan.Entry, error) {
	var last error
	for try, dropped := 0, 0; try < attempts; try++ {
		if last != nil {
			if s.back(ctx) && dropped < drops {
				try, dropped = 0, dropped+1
			}
			select {
			case <-time.After(time.Duration(try+1) * time.Second):
			case <-ctx.Done():
				return nil, context.Cause(ctx)
			}
		}
		ok, failed, err := s.tarOnce(ctx, stream, batch)
		if ctx.Err() != nil {
			return nil, context.Cause(ctx)
		}
		var no refused
		if errors.As(err, &no) && !strings.Contains(no.msg, "No space left") {
			// The phone took the stream but not every file in it. The check at
			// the end finds out which ones are missing.
			s.mu.Lock()
			s.refusals = append(s.refusals, strings.Split(no.msg, "\n")...)
			s.mu.Unlock()
			err = nil
		}
		if err == nil {
			for _, f := range failed {
				s.Rep.FileError(f.path, f.err)
			}
			return ok, nil
		}
		last = err
	}
	return nil, fmt.Errorf("USB transfer failed after %d tries: %w", attempts, last)
}

// refused means tar on the phone ran to the end but reported errors.
type refused struct{ msg string }

func (e refused) Error() string { return e.msg }

// why finds the phone's reason for not saving a file.
func (s *Sender) why(rel string) error {
	for _, line := range s.refusals {
		if _, reason, ok := strings.Cut(line, rel+": "); ok {
			return errors.New("the phone did not save it: " + reason)
		}
	}
	return errors.New("missing or incomplete on the phone")
}

type fileErr struct {
	path string
	err  error
}

func (s *Sender) tarOnce(ctx context.Context, stream *event.Stream, batch []scan.Entry) (ok []scan.Entry, failed []fileErr, err error) {
	cmd := adb.Command(ctx, s.adb, s.Serial, untar(s.Dest))
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, nil, err
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	cmd.WaitDelay = 5 * time.Second
	if err := cmd.Start(); err != nil {
		return nil, nil, err
	}
	// Wait would only do this at the end, and a program left behind by adb could hold it open.
	defer context.AfterFunc(ctx, func() { stdout.Close() })()
	got := newReceived(s.Rep, stream)
	followed := make(chan struct{})
	go func() { got.follow(stdout); close(followed) }()

	bw := bufio.NewWriterSize(paced{stdin, got}, 256<<10)
	tw := tar.NewWriter(io.MultiWriter(got, bw))
	buf := make([]byte, 1<<20)
	var whole int64
	werr := func() error {
		for _, e := range batch {
			ferr, serr := writeEntry(tw, e, buf, got)
			if serr != nil {
				return serr
			}
			if ferr != nil {
				failed = append(failed, fileErr{e.Local, ferr})
				continue
			}
			ok = append(ok, e)
			whole += e.Size
		}
		if err := tw.Close(); err != nil {
			return err
		}
		return bw.Flush()
	}()
	stdin.Close()
	<-followed
	cerr := cmd.Wait()
	// Without a status the connection broke before tar was done.
	msg := strings.TrimSpace(stderr.String())
	if werr == nil && cerr == nil && got.status != "" {
		got.settle(int64(len(ok)), whole)
		if got.status != "0" {
			return ok, failed, refused{msg}
		}
		return ok, failed, nil
	}
	got.settle(0, 0)
	if msg == "" && werr == nil && cerr == nil {
		return nil, nil, errGone
	}
	if msg == "" {
		msg = errors.Join(werr, cerr).Error()
	}
	return nil, nil, errors.New(msg)
}

// writeEntry separates problems with one file (ferr) from a broken stream (serr).
func writeEntry(tw *tar.Writer, e scan.Entry, buf []byte, got *received) (ferr, serr error) {
	h := &tar.Header{Name: e.Rel, Mode: 0o644, ModTime: time.Unix(e.MTime, 0), Format: tar.FormatGNU, Typeflag: tar.TypeReg}
	if e.Dir {
		h.Name, h.Mode, h.Typeflag, h.ModTime = e.Rel+"/", 0o755, tar.TypeDir, time.Now().Truncate(time.Second)
		serr = tw.WriteHeader(h)
		got.begin(e.Rel, 0)
		return nil, serr
	}
	f, err := os.Open(e.Local)
	if err != nil {
		return err, nil
	}
	defer f.Close()
	h.Size = e.Size
	if err := tw.WriteHeader(h); err != nil {
		return nil, err
	}
	got.begin(e.Rel, e.Size)
	for n := int64(0); n < e.Size; {
		want := min(int64(len(buf)), e.Size-n)
		m, rerr := io.ReadFull(f, buf[:want])
		if rerr != nil {
			// The file shrank or became unreadable. The tar header has already
			// promised a size, so fill with zeros to keep the stream valid. The
			// file is reported as failed, and gets sent again next time because
			// its date is set wrong below.
			ferr = fmt.Errorf("changed or became unreadable while sending: %w", rerr)
			clear(buf[m:want])
		}
		if _, err := tw.Write(buf[:want]); err != nil {
			return ferr, err
		}
		n += want
	}
	if ferr == nil {
		if st, err := f.Stat(); err != nil || st.Size() != e.Size || st.ModTime().Unix() != e.MTime {
			ferr = errors.New("changed while sending; send it again")
		}
	}
	if ferr != nil {
		// Replace the bad copy with an empty file so it cannot pass for a good one.
		h.Size, h.ModTime = 0, time.Unix(0, 0)
		serr = tw.WriteHeader(h)
	}
	return ferr, serr
}

type remote struct{ size, mtime int64 }

// list finds the files below the roots that are already on the phone. It leaves
// the rest of the destination alone, which may be large or partly unreadable.
func (s *Sender) list(ctx context.Context, roots []scan.Root) (map[string]remote, error) {
	have := map[string]remote{}
	for len(roots) > 0 {
		// Android limits one argument to 128 KB, so long lists take several calls.
		var names strings.Builder
		n := 0
		for n < len(roots) && names.Len() < 64<<10 {
			if roots[n].Name == "" {
				names.WriteString(" .")
			} else {
				names.WriteString(" " + quote("./"+roots[n].Name))
			}
			n++
		}
		roots = roots[n:]
		out, err := s.shell(ctx, "cd "+quote(s.Dest)+" && for p in"+names.String()+
			`; do if [ -e "$p" ]; then find "$p" -type f -exec stat -c '%s %Y %n' {} + || exit 1; fi; done`)
		if err != nil {
			return nil, err
		}
		for _, line := range strings.Split(out, "\n") {
			p := strings.SplitN(line, " ", 3)
			if len(p) != 3 {
				continue
			}
			size, e1 := strconv.ParseInt(p[0], 10, 64)
			mtime, e2 := strconv.ParseInt(p[1], 10, 64)
			if e1 == nil && e2 == nil {
				have[strings.TrimPrefix(p[2], "./")] = remote{size, mtime}
			}
		}
	}
	return have, nil
}

// checkSizes lists the phone's files again and checks that each one arrived whole.
func (s *Sender) checkSizes(ctx context.Context, roots []scan.Root, sent []scan.Entry) error {
	if len(sent) == 0 {
		return nil
	}
	s.Rep.Status("Checking files on the phone")
	have, err := s.list(ctx, roots)
	if err != nil {
		return fmt.Errorf("files were sent, but checking them failed: %w", err)
	}
	for _, e := range sent {
		if e.Dir || strings.Contains(e.Rel, "\n") {
			continue // the listing cannot show these
		}
		if r, ok := have[e.Rel]; !ok || r.size != e.Size {
			s.Rep.FilesDone.Add(-1)
			s.Rep.FileError(e.Local, s.why(e.Rel))
		}
	}
	return nil
}

func (s *Sender) shell(ctx context.Context, script string) (string, error) {
	cmd := adb.Command(ctx, s.adb, s.Serial, script)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		if msg := strings.TrimSpace(stderr.String()); msg != "" {
			return "", errors.New(msg)
		}
		return "", err
	}
	return string(out), nil
}

func quote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

func near(a, b int64) bool { d := a - b; return d >= -2 && d <= 2 }

// Entry is one line in a file browser.
type Entry struct {
	Name  string `json:"name"`
	Dir   bool   `json:"dir"`
	Size  int64  `json:"size"`
	MTime int64  `json:"mtime"`
}

// Space is how much the storage holds, in bytes. Zero means unknown.
type Space struct {
	Free  int64 `json:"free"`
	Total int64 `json:"total"`
}

// List shows a folder on the phone, and how much space is left there.
func List(ctx context.Context, serial, dir string) ([]Entry, Space, error) {
	var space Space
	program, err := adb.Find()
	if err != nil {
		return nil, space, err
	}
	s := &Sender{Serial: serial, adb: program}
	out, err := s.shell(ctx, "cd "+quote(under(dir))+" && find . -mindepth 1 -maxdepth 1 -exec stat -L -c '%F|%s|%Y|%n' {} + 2>/dev/null; [ -r . ] && echo // $(df -k . | tail -n 1)")
	if err != nil {
		return nil, space, errors.New("this folder cannot be opened")
	}
	list := []Entry{}
	for _, line := range strings.Split(out, "\n") {
		if df, ok := strings.CutPrefix(line, "// "); ok { // device, kilobytes, used, free
			if f := strings.Fields(df); len(f) >= 4 {
				total, e1 := strconv.ParseInt(f[1], 10, 64)
				free, e2 := strconv.ParseInt(f[3], 10, 64)
				if e1 == nil && e2 == nil {
					space = Space{free * 1024, total * 1024}
				}
			}
			continue
		}
		p := strings.SplitN(line, "|", 4)
		if len(p) != 4 {
			continue
		}
		e := Entry{Name: strings.TrimPrefix(p[3], "./"), Dir: p[0] == "directory"}
		if e.Name == "" || e.Name[0] == '.' || !(e.Dir || strings.HasPrefix(p[0], "regular")) {
			continue
		}
		e.Size, _ = strconv.ParseInt(p[1], 10, 64)
		if e.Dir {
			e.Size = 0
		}
		e.MTime, _ = strconv.ParseInt(p[2], 10, 64)
		list = append(list, e)
	}
	return list, space, nil
}

// under is a path in shared storage; "" is the top.
func under(dir string) string {
	if dir == "" {
		return "/sdcard"
	}
	return absolute(dir)
}

// Puller fetches files from the phone with its own tar.
type Puller struct {
	Serial  string
	Streams int
	To      *local.Folder
	Rep     *event.Reporter
	Saved   func(path string)
}

func (p *Puller) Get(ctx context.Context, paths []string) error {
	program, err := adb.Find()
	if err != nil {
		return err
	}
	defer p.To.Clean()
	s := &Sender{Serial: p.Serial, Rep: p.Rep, adb: program}
	groups := map[string][]local.File{} // by the folder they are in
	for _, path_ := range paths {
		full := under(path_)
		dir, name := path.Split(full)
		out, err := s.shell(ctx, "cd "+quote(dir)+" && find "+quote("./"+name)+" -type f ! -path '*/.thumbnails/*' ! -name .nomedia ! -name '.trashed-*' ! -name '.pending-*' -exec stat -c '%s %Y %n' {} +")
		if err != nil {
			p.Rep.FileError(path_, errors.New("could not be read on the phone"))
			continue
		}
		for _, line := range strings.Split(out, "\n") {
			f := strings.SplitN(line, " ", 3)
			if len(f) != 3 {
				continue
			}
			size, e1 := strconv.ParseInt(f[0], 10, 64)
			mtime, e2 := strconv.ParseInt(f[1], 10, 64)
			if e1 != nil || e2 != nil {
				continue
			}
			file := local.File{Path: strings.TrimPrefix(f[2], "./"), Size: size, MTime: mtime}
			p.Rep.FilesFound.Add(1)
			p.Rep.BytesFound.Add(size)
			if p.To.Has(file) {
				p.Rep.FilesSkipped.Add(1)
				p.Rep.BytesSkipped.Add(size)
				continue
			}
			groups[dir] = append(groups[dir], file)
		}
	}
	p.Rep.Scanning.Store(false)

	type batch struct {
		dir   string
		files []local.File
	}
	batches := make(chan batch)
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	var wg sync.WaitGroup
	for range max(p.Streams, 1) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			stream := p.Rep.Stream()
			defer stream.Close()
			for b := range batches {
				if err := p.fetch(ctx, s, stream, b.dir, b.files); err != nil {
					cancel(err)
					return
				}
			}
		}()
	}
feed:
	for dir, files := range groups {
		for len(files) > 0 {
			n, size, names := 0, int64(0), 0
			for n < len(files) && names < 60<<10 && (n == 0 || size+files[n].Size <= batchBytes) {
				size += files[n].Size
				names += len(files[n].Path) + 6
				n++
			}
			select {
			case batches <- batch{dir, files[:n]}:
			case <-ctx.Done():
				break feed
			}
			files = files[n:]
		}
	}
	close(batches)
	wg.Wait()
	return context.Cause(ctx)
}

func (p *Puller) fetch(ctx context.Context, s *Sender, stream *event.Stream, dir string, files []local.File) error {
	want := map[string]local.File{}
	for _, f := range files {
		want[f.Path] = f
	}
	var last error
	for try, dropped := 0, 0; len(want) > 0 && try < attempts; try++ {
		if try > 0 {
			if s.back(ctx) && dropped < drops {
				try, dropped = 0, dropped+1
			}
		}
		last = p.tarOnce(ctx, s, stream, dir, want)
		if ctx.Err() != nil {
			return context.Cause(ctx)
		}
	}
	for _, f := range want {
		if last == nil {
			last = errors.New("could not be read on the phone")
		}
		p.Rep.FileError(f.Path, last)
	}
	return nil
}

// tarOnce fetches the wanted files and removes from want the ones it kept.
func (p *Puller) tarOnce(ctx context.Context, s *Sender, stream *event.Stream, dir string, want map[string]local.File) error {
	var names strings.Builder
	for n := range want {
		names.WriteString(" " + quote("./"+n))
	}
	cmd := adb.Command(ctx, s.adb, s.Serial, "cd "+quote(dir)+" && tar -cf -"+names.String())
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	cmd.WaitDelay = time.Second
	if err := cmd.Start(); err != nil {
		return err
	}
	// Stops at once even if something else still holds the other end open.
	defer context.AfterFunc(ctx, func() { out.Close() })()
	rerr := func() error {
		tr := tar.NewReader(bufio.NewReaderSize(out, 1<<20))
		buf := make([]byte, 1<<20)
		for {
			h, err := tr.Next()
			if err == io.EOF {
				return nil
			}
			if err != nil {
				return err
			}
			name := strings.TrimPrefix(h.Name, "./")
			f, ok := want[name]
			if !ok || h.Typeflag != tar.TypeReg {
				continue
			}
			if h.Size != f.Size {
				return errors.New("changed while it was being sent")
			}
			t, err := p.To.Create(f)
			if err != nil {
				return err
			}
			file := event.NewFile(name, f.Size)
			stream.Show(file)
			n, err := io.CopyBuffer(io.MultiWriter(t, counter{ctx, p.Rep, file}), struct{ io.Reader }{tr}, buf)
			if err != nil {
				t.Discard()
				p.Rep.BytesDone.Add(-n)
				return err
			}
			path, err := t.Keep()
			if err != nil {
				p.Rep.BytesDone.Add(-n)
				return err
			}
			delete(want, name)
			p.Rep.FilesDone.Add(1)
			if p.Saved != nil {
				p.Saved(path)
			}
		}
	}()
	if rerr != nil {
		cmd.Kill()
	}
	io.Copy(io.Discard, out)
	werr := cmd.Wait()
	if msg := strings.TrimSpace(stderr.String()); msg != "" && (rerr != nil || werr != nil) {
		return errors.New(msg)
	}
	return errors.Join(rerr, werr)
}

// counter counts what is written, and ends the writing when ctx does.
type counter struct {
	ctx  context.Context
	rep  *event.Reporter
	file *event.File
}

func (c counter) Write(b []byte) (int, error) {
	c.rep.BytesDone.Add(int64(len(b)))
	c.file.Add(int64(len(b)))
	return len(b), c.ctx.Err()
}
