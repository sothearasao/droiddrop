package wifi

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"droiddrop/internal/event"
	"droiddrop/internal/host"
	"droiddrop/internal/local"
)

// State says how things stand with a paired phone.
type State string

const (
	Connected State = "connected"
	Off       State = "off"    // the phone is there, but nothing is receiving
	Paused    State = "paused" // the app runs, but the phone keeps it off the network
	Away      State = "away"   // the phone does not answer at all
	Refused   State = "unpaired"
	OldApp    State = "old"
)

// diagnose finds out why connecting failed. A phone answers at once for a
// port nobody uses. If only DroidDrop's own port stays silent, the app is
// there but the phone has cut it off, as battery savers do.
func diagnose(ctx context.Context, p Paired, err error) State {
	var no refused
	switch {
	case errors.As(err, &no), errors.Is(err, errWrongDevice):
		return Refused
	case errors.Is(err, errOldForFiles):
		return OldApp
	case host.NobodyListens(err):
		return Off
	}
	addr, _, serr := net.SplitHostPort(p.Host)
	if serr != nil {
		return Away
	}
	d := net.Dialer{Timeout: 3 * time.Second}
	c, derr := d.DialContext(ctx, "tcp", net.JoinHostPort(addr, "9"))
	if derr == nil {
		c.Close()
		return Paused
	}
	if host.NobodyListens(derr) {
		return Paused
	}
	return Away
}

// Explain turns a failed connection into something a person can act on.
func Explain(ctx context.Context, p Paired, err error) error {
	switch diagnose(ctx, p, err) {
	case Off:
		return errors.New("receiving is off on the phone; open DroidDrop there and turn it on")
	case Paused:
		return errors.New("the phone has paused DroidDrop to save battery; open it there, and allow it to run in the background")
	case Away:
		return errors.New("the phone is not on this network")
	}
	return err
}

// Reach reports whether a phone can be reached at its last known address, and
// if not, why. A connection wakes a sleeping phone, which may have missed the
// discovery message.
func Reach(ctx context.Context, p Paired) State {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	c, err := dial(ctx, p.Host, p.ID)
	if err != nil {
		return diagnose(ctx, p, err)
	}
	c.close()
	return Connected
}

// Link stays connected to a phone. It fetches what the phone sends, and lets
// the phone browse this computer if Browse is set.
type Link struct {
	Phone  Paired
	To     *local.Folder
	Browse bool
	Emit   func(any)

	mu    sync.Mutex
	state State
}

func (l *Link) set(s State) {
	l.mu.Lock()
	changed := l.state != s
	l.state = s
	l.mu.Unlock()
	if changed {
		l.Emit(map[string]any{"type": "link", "state": s, "host": l.Phone.Host})
	}
}

type batch struct {
	number int
	files  []local.File
}

func (l *Link) Run(ctx context.Context) {
	batches := make(chan batch, 1000)
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case b := <-batches:
				l.fetch(ctx, b)
			case <-ctx.Done():
				return
			}
		}
	}()
	after, fails := 0, 0
	for ctx.Err() == nil {
		err := l.wait(ctx, &after, &fails, batches)
		if ctx.Err() != nil {
			break
		}
		s := diagnose(ctx, l.Phone, err)
		if s == Paused || s == Away || s == Off {
			// One lost connection is not worth showing: try once more first.
			if fails++; fails > 1 {
				l.set(s)
			}
			for _, f := range Discover(ctx, time.Second, l.Phone.ID) {
				if f.ID == l.Phone.ID && f.Host != l.Phone.Host {
					l.Phone.Host = f.Host
					SavePaired(l.Phone)
				}
			}
		} else {
			l.set(s)
		}
		select {
		case <-time.After(2 * time.Second):
		case <-ctx.Done():
		}
	}
	wg.Wait()
}

// wait keeps one request open on the phone until the connection breaks.
func (l *Link) wait(ctx context.Context, after, fails *int, batches chan<- batch) error {
	c, hello, err := open(ctx, l.Phone.Host, l.Phone, "")
	if err != nil {
		return err
	}
	defer c.close()
	defer context.AfterFunc(ctx, c.close)()
	if hello.Version < pullVersion {
		return errOldForFiles
	}
	*fails = 0
	for {
		l.set(Connected)
		r, err := c.call(map[string]any{"type": "wait", "after": *after, "browse": l.Browse})
		if err != nil {
			return err
		}
		if r.Batch > 0 {
			*after = r.Batch
			batches <- batch{r.Batch, r.Offers}
		}
		for _, a := range r.Asks {
			go l.answer(ctx, a)
		}
	}
}

func (l *Link) fetch(ctx context.Context, b batch) {
	rep := event.NewJob(l.Emit, "incoming")
	rep.Start()
	var saved []string
	var mu sync.Mutex
	p := &Puller{Phone: l.Phone, Streams: 4, To: l.To, Rep: rep, Saved: func(path string) {
		mu.Lock()
		defer mu.Unlock()
		if len(saved) < 20 {
			saved = append(saved, path)
		}
	}}
	err := p.Fetch(ctx, b.files)
	total := int64(len(b.files))
	failed := total - rep.FilesDone.Load() - rep.FilesSkipped.Load()
	rep.Paths(saved)
	rep.Finish(err)
	if ctx.Err() != nil {
		return // the phone offers them again next time
	}
	n := &line{s: &Sender{Phone: l.Phone, Addr: l.Phone.Host, Rep: rep}}
	defer n.close()
	n.call(ctx, map[string]any{"type": "got", "batch": b.number, "failed": failed})
}

type question struct {
	ID    int      `json:"ask"`
	Type  string   `json:"type"`
	Path  string   `json:"path"`
	Paths []string `json:"paths"`
}

func (l *Link) answer(ctx context.Context, q question) {
	reply := map[string]any{"type": "answer", "ask": q.ID}
	var send []string
	switch {
	case !l.Browse:
		reply["error"] = "Browsing is off on your " + host.Machine + ". In DroidDrop there, turn on “Let this phone browse this " + host.Machine + "”."
	case q.Type == "list":
		entries, err := listShared(q.Path)
		if err != nil {
			reply["error"] = err.Error()
		} else {
			reply["entries"] = entries
		}
	case q.Type == "send":
		for _, p := range q.Paths {
			full, err := sharedPath(p)
			if err != nil {
				reply["error"] = err.Error()
				break
			}
			send = append(send, full)
		}
	default:
		reply["error"] = "Update DroidDrop on your " + host.Machine
	}
	rep := event.NewJob(l.Emit, "outgoing")
	n := &line{s: &Sender{Phone: l.Phone, Addr: l.Phone.Host, Rep: rep}}
	defer n.close()
	if _, err := n.call(ctx, reply); err != nil || reply["error"] != nil || len(send) == 0 {
		return
	}
	rep.Start()
	s := &Sender{Phone: l.Phone, Addr: l.Phone.Host, Streams: 4, Rep: rep}
	rep.Paths(send)
	rep.Finish(s.Send(ctx, send))
}

// A phone may look only in the usual folders, never in the rest of the home
// folder, where keys and app data live.
func sharedPath(p string) (string, error) {
	parts := strings.Split(p, "/")
	root := ""
	for _, s := range host.Places() {
		if s.Name == parts[0] {
			root = s.Path
		}
	}
	ok := root != ""
	for _, part := range parts {
		// On Windows a name could otherwise hold a path of its own.
		ok = ok && part != "" && part[0] != '.' && !strings.ContainsRune(part, 0) && host.Name(part) == part
	}
	if !ok {
		return "", errors.New("This folder is not shared with the phone")
	}
	full, err := filepath.EvalSymlinks(filepath.Join(append([]string{root}, parts[1:]...)...))
	if err != nil {
		return "", errors.New("This is no longer on your " + host.Machine)
	}
	if r, err := filepath.EvalSymlinks(root); err == nil {
		root = r
	}
	if rel, err := filepath.Rel(root, full); err != nil || !filepath.IsLocal(rel) { // a link that leads out
		return "", errors.New("This folder is not shared with the phone")
	}
	return full, nil
}

func listShared(p string) ([]Entry, error) {
	out := []Entry{}
	if p == "" {
		for _, s := range host.Places() {
			if st, err := os.Stat(s.Path); err == nil {
				out = append(out, Entry{Name: s.Name, Dir: true, MTime: st.ModTime().Unix()})
			}
		}
		return out, nil
	}
	full, err := sharedPath(p)
	if err != nil {
		return nil, err
	}
	found, err := os.ReadDir(full)
	if err != nil {
		if os.IsPermission(err) && host.Machine == "Mac" {
			return nil, errors.New("Your Mac has not let DroidDrop open this folder. Allow it in System Settings, Privacy & Security, Files and Folders.")
		}
		return nil, errors.New("This folder cannot be opened")
	}
	size := 0
	for _, f := range found {
		if host.Hidden(filepath.Join(full, f.Name())) || host.Clutter(f.Name()) {
			continue
		}
		if f.Type()&os.ModeSymlink != 0 {
			if _, err := sharedPath(p + "/" + f.Name()); err != nil {
				continue // leads out of the shared folders
			}
		}
		st, err := os.Stat(filepath.Join(full, f.Name()))
		if err != nil || !(st.IsDir() || st.Mode().IsRegular()) {
			continue
		}
		e := Entry{Name: f.Name(), Dir: st.IsDir(), MTime: st.ModTime().Unix()}
		if !e.Dir {
			e.Size = st.Size()
		}
		if b, _ := json.Marshal(e); true {
			if size += len(b) + 1; size > maxFrame-100_000 {
				break // more than one answer can hold
			}
		}
		out = append(out, e)
	}
	return out, nil
}
