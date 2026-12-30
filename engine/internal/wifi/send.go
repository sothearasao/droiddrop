package wifi

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"hash"
	"io"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"droiddrop/internal/event"
	"droiddrop/internal/scan"
	"droiddrop/internal/verify"
)

const (
	chunkSize   = 16 << 20
	splitAbove  = 64 << 20
	checkFiles  = 500
	maxInflight = 512
	attempts    = 12 // with the pauses in sleep, about a minute
)

type Sender struct {
	Phone   Paired
	Addr    string
	Dest    string // folder in shared storage, or "" for the app's own choice
	Streams int
	Verify  bool // compare contents afterwards
	Rep     *event.Reporter

	Cable  bool     // also use a cable, when the phone is plugged in
	NotUSB []string // serial numbers of phones to leave alone on the cable

	moved atomic.Pointer[string] // the phone's new address, if it changed
	cable atomic.Pointer[string] // the phone's serial number while the cable is in use

	routes          sync.Mutex
	onWifi, onCable int // connections in use
}

func (s *Sender) addr() string {
	if a := s.moved.Load(); a != nil {
		return *a
	}
	return s.Addr
}

// refind looks for the phone again. Its address changes when the computer moves
// between Wi-Fi and the phone's hotspot.
func (s *Sender) refind(ctx context.Context) {
	for _, f := range Discover(ctx, time.Second, s.Phone.ID) {
		if f.ID == s.Phone.ID && f.Host != s.addr() {
			s.moved.Store(&f.Host)
		}
	}
}

// file tracks one file across its chunks.
type file struct {
	scan.Entry
	had    int64 // bytes the phone already had
	left   atomic.Int32
	failed atomic.Bool
	sent   atomic.Bool
	show   *event.File
}

func newFile(e scan.Entry) *file { return &file{Entry: e, show: event.NewFile(e.Rel, e.Size)} }

// count adds to the progress, or takes back what did not arrive.
func (s *Sender) count(f *file, n int64) {
	s.Rep.BytesDone.Add(n)
	f.show.Add(n)
}

type job struct {
	f        *file
	index    int
	off, len int64
	returns  int // how often a connection was lost with it
}

func (s *Sender) Send(ctx context.Context, inputs []string) error {
	if s.Streams < 1 {
		s.Streams = 4
	}
	ctl := &line{s: s}
	defer ctl.close()
	c, hello, err := open(ctx, s.addr(), s.Phone, s.Dest)
	if err != nil {
		return fmt.Errorf("could not connect to the phone: %w", err)
	}
	ctl.c = c
	if s.Verify && hello.Version < 2 {
		return errOldApp
	}
	roots, err := scan.Roots(inputs, s.Rep.FileError)
	if err != nil {
		return err
	}

	if scan.Merge(roots, s.Dest) {
		s.Rep.Status("Filling the existing folder " + s.Dest)
	}

	var skipped []verify.Item
	var files []*file
	err = s.transfer(ctx, func(ctx context.Context, push func(job) error) error {
		var batch []*file
		var need int64
		check := func() error {
			if len(batch) == 0 {
				return nil
			}
			items := make([]map[string]any, len(batch))
			for i, f := range batch {
				items[i] = map[string]any{"path": f.Rel, "size": f.Size, "mtime": f.MTime}
			}
			r, err := ctl.call(ctx, map[string]any{"type": "check", "files": items})
			if err != nil {
				return err
			}
			if len(r.Files) != len(batch) {
				return errors.New("the phone sent an invalid reply")
			}
			for i, f := range batch {
				if r.Files[i].State == "done" {
					s.Rep.FilesSkipped.Add(1)
					s.Rep.BytesSkipped.Add(f.Size)
					if s.Verify {
						skipped = append(skipped, verify.Item{Entry: f.Entry, Had: f.Size})
					}
					continue
				}
				var todo []job
				todo, f.had = split(f, r.Files[i].Chunks)
				s.Rep.BytesSkipped.Add(f.had)
				f.show.Add(f.had)
				need += f.Size - f.had
				if need > hello.Free {
					return errors.New("not enough free space on the phone")
				}
				if s.Verify {
					files = append(files, f)
				}
				f.left.Store(int32(len(todo)))
				for _, j := range todo {
					if err := push(j); err != nil {
						return err
					}
				}
			}
			batch = batch[:0]
			return nil
		}
		err := scan.Walk(ctx, roots, s.Rep, func(e scan.Entry) error {
			f := newFile(e)
			if e.Dir {
				f.left.Store(1)
				return push(job{f: f})
			}
			if batch = append(batch, f); len(batch) >= checkFiles {
				return check()
			}
			return nil
		})
		if err != nil {
			return err
		}
		return check()
	})
	if err != nil || !s.Verify {
		return err
	}

	items := skipped
	for _, f := range files {
		if f.sent.Load() {
			items = append(items, verify.Sent(f.Entry, f.had))
		}
	}
	lines := make([]*line, s.Streams)
	for i := range lines {
		lines[i] = &line{s: s}
		defer lines[i].close()
	}
	return verify.Run(ctx, s.Rep, s.Streams, items, verify.Phone{
		PieceSize: splitAbove, // so that one answer never takes long
		Hash: func(ctx context.Context, w int, ps []verify.Piece, _ func(int64)) ([]string, error) {
			req := make([]map[string]any, len(ps))
			for i, p := range ps {
				req[i] = map[string]any{"path": p.Rel, "size": p.Size, "offset": p.Off, "length": p.Len}
			}
			r, err := lines[w].call(ctx, map[string]any{"type": "hash", "files": req})
			return r.Hashes, err
		},
		Resend: s.resend,
	})
}

// resend sends files without asking whether the phone has them.
func (s *Sender) resend(ctx context.Context, all []scan.Entry) (sent []scan.Entry, err error) {
	files := make([]*file, len(all))
	err = s.transfer(ctx, func(_ context.Context, push func(job) error) error {
		for i, e := range all {
			f := newFile(e)
			files[i] = f
			todo, _ := split(f, nil)
			f.left.Store(int32(len(todo)))
			for _, j := range todo {
				if err := push(j); err != nil {
					return err
				}
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	for _, f := range files {
		if f.sent.Load() {
			sent = append(sent, f.Entry)
		}
	}
	return sent, nil
}

// transfer runs the parallel connections while feed supplies the work.
func (s *Sender) transfer(ctx context.Context, feed func(ctx context.Context, push func(job) error) error) error {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	q := newQueue()
	// Once everything has arrived, nobody needs to go on looking for the phone.
	work, stop := context.WithCancel(ctx)
	defer stop()
	go func() {
		select {
		case <-q.over:
			stop()
		case <-work.Done():
		}
	}()
	var wg sync.WaitGroup
	for range s.Streams {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := s.worker(work, q); err != nil && !q.finished() {
				cancel(err)
			}
		}()
	}
	if s.Cable {
		wg.Add(1)
		go func() {
			defer wg.Done()
			s.useCable(work, q, func(err error) { cancel(err) })
		}()
	}
	if err := feed(ctx, func(j job) error { return q.push(ctx, j) }); err != nil {
		cancel(err)
	}
	q.close()
	wg.Wait()
	s.Rep.ClearOver()
	return context.Cause(ctx)
}

// split lists the chunks still to send and the bytes the phone already has.
func split(f *file, have []int) (todo []job, had int64) {
	if f.Size <= splitAbove {
		return []job{{f: f, len: f.Size}}, 0
	}
	done := map[int]bool{}
	for _, i := range have {
		done[i] = true
	}
	for i, off := 0, int64(0); off < f.Size; i, off = i+1, off+chunkSize {
		n := min(chunkSize, f.Size-off)
		if done[i] {
			had += n
			continue
		}
		todo = append(todo, job{f: f, index: i, off: off, len: n})
	}
	if len(todo) == 0 { // everything is there, so have the phone finish the file
		n := min(chunkSize, f.Size)
		return []job{{f: f, len: n}}, had - n
	}
	return todo, had
}

func (s *Sender) session(hello reply) *session {
	return &session{s: s, buf: make([]byte, 1<<20), sum: sha256.New(), pack: newBlockWriter(), stream: s.Rep.Stream(),
		blocks: hello.Version >= 3, prompt: hello.Version >= 5}
}

// worker sends jobs over one connection and reconnects if it drops.
func (s *Sender) worker(ctx context.Context, q *queue) error {
	w := s.session(reply{})
	defer w.stream.Close()
	for try := 0; ; {
		c, hello, err := open(ctx, s.addr(), s.Phone, s.Dest)
		if err == nil {
			s.Rep.SetNote("")
			w.blocks, w.prompt = hello.Version >= 3, hello.Version >= 5
			var finished bool
			before := w.acked
			s.route(q, 1, 0)
			finished, err = w.run(ctx, c, q)
			s.route(q, -1, 0)
			c.close()
			if finished {
				return nil
			}
			if w.acked > before {
				try = 0
			}
		}
		if ctx.Err() != nil {
			return context.Cause(ctx)
		}
		cable := s.cable.Load() != nil
		if cable { // which does what this one could not
			err := q.giveBack(w.redo)
			if w.redo = nil; err != nil {
				return err
			}
			try = min(try, 2)
			w.stream.Show(nil)
		}
		var no refused
		if try++; try >= attempts || errors.As(err, &no) || errors.Is(err, errWrongDevice) {
			return fmt.Errorf("lost the connection to the phone: %w (send again to carry on where it stopped)", err)
		}
		if try > 1 {
			if !cable {
				s.Rep.SetNote("Lost the phone on Wi-Fi. Trying to connect again.")
			}
			s.refind(ctx)
		}
		if !sleep(ctx, try) {
			return context.Cause(ctx)
		}
	}
}

var pauseEvery = 8 * time.Second // shorter in tests

type session struct {
	s      *Sender
	buf    []byte
	sum    hash.Hash
	pack   *blockWriter
	blocks bool  // the app understands blocks
	prompt bool  // the app answers each large piece at once
	redo   []job // sent but not confirmed before the connection dropped
	acked  int
	ahead  int64 // how many bytes may wait for an answer, or 0 for any number
	stream *event.Stream
}

type flight struct {
	job
	readErr error
}

// run sends without waiting for each answer. Answers arrive in order, so the
// oldest job in flight is always the next one answered.
func (w *session) run(ctx context.Context, c *conn, q *queue) (finished bool, err error) {
	defer context.AfterFunc(ctx, c.close)()
	alive, lost := context.WithCancel(ctx) // ends the wait for a job when the connection is lost
	defer lost()
	inflight := make(chan flight, maxInflight)
	ackErr := make(chan error, 1)
	var unacked []job
	acks := 0
	open := newFlying()
	go func() {
		var failed error
		for f := range inflight {
			if failed == nil {
				_, err := c.recv()
				var no refused
				if err == nil || errors.As(err, &no) {
					acks++
					w.s.finish(f, err)
					q.settle()
					open.done(f.len)
					continue
				}
				failed = err
				c.close() // unblocks the writer
				lost()
			}
			unacked = append(unacked, f.job)
			w.s.count(f.f, -f.len)
			open.done(f.len)
		}
		ackErr <- failed
	}()

	todo := w.redo
	w.redo = nil
	paused := time.Now()
	werr := func() error {
		for {
			var j job
			if len(todo) > 0 {
				j, todo = todo[0], todo[1:]
			} else {
				var ok bool
				if j, ok = q.poll(); !ok { // about to wait, so let what is buffered go out
					if err := c.w.Flush(); err != nil {
						return err
					}
					var err error
					if j, ok, err = q.take(alive); err != nil {
						return err
					}
				}
				if !ok {
					finished = true
					return nil
				}
			}
			if w.ahead > 0 && !open.fits(j.len, w.ahead) {
				err := c.w.Flush()
				if err == nil {
					open.wait(j.len, w.ahead)
				} else {
					todo = append([]job{j}, todo...)
					return err
				}
			}
			n, rerr, err := w.write(c, j)
			if err != nil {
				w.s.count(j.f, -n)
				todo = append([]job{j}, todo...)
				return err
			}
			open.add(j.len)
			select {
			case inflight <- flight{j, rerr}:
			default:
				ferr := c.w.Flush()
				inflight <- flight{j, rerr}
				if ferr != nil {
					return ferr
				}
			}
			// Older apps answer only when nothing more is coming in. Without a pause
			// now and then, a dropped connection would undo everything since it began.
			if !w.prompt && time.Since(paused) > pauseEvery {
				if err := c.w.Flush(); err != nil {
					return err
				}
				open.wait(1, 0)
				paused = time.Now()
			}
		}
	}()
	if werr != nil {
		c.close()
	}
	close(inflight)
	aerr := <-ackErr
	w.acked += acks
	w.redo = append(unacked, todo...)
	if werr == nil && aerr == nil {
		return finished, nil
	}
	if len(w.redo) == 0 && finished {
		return true, nil
	}
	return false, errors.Join(aerr, werr)
}

func (s *Sender) finish(f flight, err error) {
	if f.readErr != nil {
		err = f.readErr // explains the refusal better than a bad checksum does
	}
	if err != nil {
		s.count(f.f, -f.len)
		if !f.f.failed.Swap(true) {
			s.Rep.FileError(f.f.Local, err)
		}
	}
	if f.f.left.Add(-1) == 0 && !f.f.failed.Load() {
		f.f.sent.Store(true)
		s.Rep.FilesDone.Add(1)
	}
}

// write sends one job. rerr is a problem reading the file; err a broken
// connection. On rerr the checksum is spoiled so the phone drops the data.
func (w *session) write(c *conn, j job) (n int64, rerr, err error) {
	w.stream.Show(j.f.show)
	if j.f.Dir {
		return 0, nil, c.send(map[string]any{"type": "mkdir", "path": j.f.Rel})
	}
	err = c.send(map[string]any{"type": "file", "path": j.f.Rel, "size": j.f.Size, "mtime": j.f.MTime,
		"index": j.index, "offset": j.off, "length": j.len, "blocks": w.blocks})
	if err != nil {
		return 0, nil, err
	}
	f, rerr := os.Open(j.f.Local)
	if rerr == nil {
		defer f.Close()
	}
	w.sum.Reset()
	w.pack.reset()
	for n < j.len {
		b := w.buf[:min(int64(len(w.buf)), j.len-n)]
		if rerr == nil {
			var m int
			if m, rerr = f.ReadAt(b, j.off+n); m == len(b) {
				rerr = nil
			}
		}
		if rerr != nil {
			clear(b)
		}
		w.sum.Write(b)
		if err := w.body(c, b); err != nil {
			return n, rerr, err
		}
		n += int64(len(b))
		w.s.count(j.f, int64(len(b)))
	}
	if rerr == nil {
		if st, serr := f.Stat(); serr != nil || st.Size() != j.f.Size || st.ModTime().Unix() != j.f.MTime {
			rerr = errors.New("changed while sending; send it again")
		}
	} else if errors.Is(rerr, io.EOF) {
		rerr = errors.New("became shorter while sending; send it again")
	}
	sum := w.sum.Sum(nil)
	if rerr != nil {
		sum[0] ^= 0xff
	}
	_, err = c.w.Write(sum)
	return n, rerr, err
}

func (w *session) body(c *conn, b []byte) error {
	if !w.blocks {
		_, err := c.w.Write(b)
		return err
	}
	for len(b) > 0 {
		n := min(len(b), blockSize)
		if err := w.pack.write(c.w, b[:n]); err != nil {
			return err
		}
		b = b[n:]
	}
	return nil
}

func sleep(ctx context.Context, try int) bool {
	select {
	case <-time.After(time.Duration(min(try, 6)) * time.Second):
		return true
	case <-ctx.Done():
		return false
	}
}
