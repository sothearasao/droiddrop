// Package ui is the DroidDrop window on Windows and Linux: a page in its own
// browser window, served only to this computer and only to whoever started it.
package ui

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"droiddrop/internal/adb"
	"droiddrop/internal/host"
	"droiddrop/internal/wifi"
)

//go:embed web
var web embed.FS

// Phone is one phone in the list.
type Phone struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Link   string `json:"link"` // usb or wifi
	Host   string `json:"host"`
	Paired bool   `json:"paired"`
	Ready  bool   `json:"ready"`
	Note   string `json:"note"`
	State  string `json:"state"`
	Browse bool   `json:"browse"`
}

type failure struct {
	Path   string `json:"path"`
	Reason string `json:"reason"`
}

// job is one transfer that was asked for in the window.
type job struct {
	Kind   string   `json:"kind"` // send or get
	Phone  Phone    `json:"phone"`
	Paths  []string `json:"paths"`
	To     string   `json:"to"` // a folder on the phone, or here
	Verify bool     `json:"verify"`
	Open   bool     `json:"open"` // open the file afterwards
	Once   bool     `json:"once"` // cannot be tried again
	temp   string   // removed afterwards
}

// state is everything the page shows.
type state struct {
	Version  string         `json:"version"`
	Machine  string         `json:"machine"`
	System   string         `json:"system"`
	Sep      string         `json:"sep"`
	Inbox    string         `json:"inbox"`
	Loaded   bool           `json:"loaded"`
	Phones   []Phone        `json:"phones"`
	USB      string         `json:"usb"` // what is wrong with adb
	GetADB   bool           `json:"getAdb"`
	Getting  bool           `json:"getting"`
	Job      *job           `json:"job"`
	Busy     bool           `json:"busy"`
	Waiting  int            `json:"waiting"`
	Progress map[string]any `json:"progress"`
	Failures []failure      `json:"failures"`
	Incoming map[string]any `json:"incoming"`
	Keep     bool           `json:"keep"`
	Finished int            `json:"finished"` // goes up when files may have changed
}

type settings struct {
	Browse map[string]bool `json:"browse"`
	Off    map[string]bool `json:"off"` // phones that were disconnected here
	Keep   bool            `json:"keep"`
}

type app struct {
	ctx   context.Context
	quit  context.CancelFunc
	exe   string
	dir   string // for settings
	inbox string
	host  string // address of the page

	mu      sync.Mutex
	st      state
	set     settings
	token   string
	keys    map[string]time.Time // each opens the page once
	watch   map[chan struct{}]bool
	links   map[string]*link
	states  map[string]string
	queue   []*job
	stopJob func()
}

type link struct {
	stop   func()
	browse bool
}

// Run opens the window and serves it until it is closed.
func Run(ctx context.Context, version string, args []string) error {
	fs := flag.NewFlagSet("ui", flag.ExitOnError)
	noWindow := fs.Bool("no-window", false, "") // prints the address instead
	fs.Parse(args)

	exe, err := os.Executable()
	if err != nil {
		return err
	}
	dir := os.Getenv("DROIDDROP_HOME")
	if dir == "" {
		base, err := os.UserConfigDir()
		if err != nil {
			return err
		}
		dir = filepath.Join(base, "DroidDrop")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if !*noWindow && openRunning(ctx, dir) {
		return nil
	}
	down, err := host.Downloads()
	if err != nil {
		return err
	}
	// The same address each time lets the page keep its own settings.
	l, err := net.Listen("tcp", "127.0.0.1:47490")
	if err != nil {
		l, err = net.Listen("tcp", "127.0.0.1:0")
	}
	if err != nil {
		return err
	}
	ctx, quit := context.WithCancel(ctx)
	defer quit()
	a := &app{ctx: ctx, quit: quit, exe: exe, dir: dir, inbox: filepath.Join(down, "DroidDrop"), host: l.Addr().String(),
		token: random(), keys: map[string]time.Time{}, watch: map[chan struct{}]bool{}, links: map[string]*link{}, states: map[string]string{}}
	a.set.Browse, a.set.Off = map[string]bool{}, map[string]bool{}
	if b, err := os.ReadFile(filepath.Join(dir, "window.json")); err == nil {
		json.Unmarshal(b, &a.set)
	}
	a.st = state{Version: version, Machine: host.Machine, System: runtime.GOOS, Sep: string(os.PathSeparator), Inbox: a.inbox, Phones: []Phone{}, Failures: []failure{}, Keep: a.set.Keep}
	os.RemoveAll(a.temp())

	srv := &http.Server{Handler: a.routes(), ReadHeaderTimeout: 10 * time.Second, BaseContext: func(net.Listener) context.Context { return ctx }}
	go srv.Serve(l)
	defer srv.Close()

	running := filepath.Join(dir, "running.json")
	b, _ := json.Marshal(map[string]string{"host": a.host, "token": a.token})
	if err := os.WriteFile(running, b, 0o600); err != nil {
		return err
	}
	defer os.Remove(running)

	if *noWindow {
		fmt.Println(a.address())
	} else if err := openWindow(a.address(), dir); err != nil {
		return fmt.Errorf("could not open a browser: %w", err)
	}
	go a.watchPhones()
	a.untilClosed(*noWindow)
	a.mu.Lock()
	for _, l := range a.links {
		l.stop()
	}
	if a.stopJob != nil {
		a.stopJob()
	}
	a.mu.Unlock()
	os.RemoveAll(a.temp())
	return nil
}

func random() string {
	b := make([]byte, 24)
	rand.Read(b)
	return hex.EncodeToString(b)
}

func (a *app) temp() string { return filepath.Join(a.dir, "temp") }

// address holds a key that works once. Other users may see it among the
// running programs, but by then it is spent.
func (a *app) address() string {
	k := random()
	a.mu.Lock()
	a.keys[k] = time.Now().Add(time.Minute)
	a.mu.Unlock()
	return "http://" + a.host + "/#" + k
}

// openRunning asks a DroidDrop that is already running to show its window.
func openRunning(ctx context.Context, dir string) bool {
	b, err := os.ReadFile(filepath.Join(dir, "running.json"))
	if err != nil {
		return false
	}
	var r struct{ Host, Token string }
	if json.Unmarshal(b, &r) != nil {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "POST", "http://"+r.Host+"/api/window", strings.NewReader("{}"))
	if err != nil {
		return false
	}
	req.Header.Set("X-Token", r.Token)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return false
	}
	res.Body.Close()
	return res.StatusCode == 200
}

// untilClosed returns some time after the last window closed, unless a transfer
// is running or the person wants to keep receiving.
func (a *app) untilClosed(stay bool) {
	last := time.Now().Add(time.Minute) // the first window may take a while
	for {
		select {
		case <-a.ctx.Done():
			return
		case <-time.After(time.Second):
		}
		a.mu.Lock()
		busy := len(a.watch) > 0 || a.st.Busy || a.set.Keep || stay
		if in := a.st.Incoming; in != nil && in["type"] != "done" {
			busy = true
		}
		a.mu.Unlock()
		if busy {
			last = time.Now().Add(6 * time.Second)
		} else if time.Now().After(last) {
			return
		}
	}
}

// change edits what the page shows and tells every window.
func (a *app) change(f func(*state)) {
	a.mu.Lock()
	defer a.mu.Unlock()
	f(&a.st)
	for c := range a.watch {
		select {
		case c <- struct{}{}:
		default:
		}
	}
}

func (a *app) save() { // with the lock held
	b, _ := json.Marshal(a.set)
	os.WriteFile(filepath.Join(a.dir, "window.json"), b, 0o600)
}

// ---- Running the engine

// output runs one short command and returns what it printed.
func (a *app) output(ctx context.Context, args ...string) ([]byte, error) {
	cmd := host.Quiet(exec.CommandContext(ctx, a.exe, args...))
	out, err := cmd.Output()
	var bad *exec.ExitError
	if errors.As(err, &bad) {
		msg := strings.TrimPrefix(strings.TrimSpace(string(bad.Stderr)), "error: ")
		if msg == "" {
			msg = err.Error()
		}
		return nil, errors.New(msg)
	}
	return out, err
}

// lines runs a long command and hands over each JSON line. The returned
// function stops it by closing its input, which works on every system.
func (a *app) lines(each func(map[string]any), done func(), args ...string) (func(), error) {
	cmd := host.Quiet(exec.Command(a.exe, args...))
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	go func() {
		s := bufio.NewScanner(out)
		s.Buffer(nil, 4<<20)
		for s.Scan() {
			var e map[string]any
			if json.Unmarshal(s.Bytes(), &e) == nil {
				each(e)
			}
		}
		cmd.Wait()
		done()
	}()
	var once sync.Once
	return func() { once.Do(func() { in.Close() }) }, nil
}

func (a *app) watchPhones() {
	for a.ctx.Err() == nil {
		a.mu.Lock()
		busy, seen := a.st.Busy, len(a.watch) > 0
		a.mu.Unlock()
		if !busy {
			a.refresh()
		}
		wait := 4 * time.Second
		if !seen {
			wait = 15 * time.Second
		}
		select {
		case <-a.ctx.Done():
		case <-time.After(wait):
		}
	}
}

func (a *app) refresh() {
	ctx, cancel := context.WithTimeout(a.ctx, 20*time.Second)
	defer cancel()
	b, err := a.output(ctx, "devices", "--json", "--quick")
	if err != nil {
		a.change(func(s *state) { s.USB, s.Loaded = err.Error(), true })
		return
	}
	var r struct {
		USB  []struct{ Serial, Model, State string }
		Wifi []struct {
			ID, Name, Host string
			Paired, Online bool
		}
		USBError string
	}
	json.Unmarshal(b, &r)
	phones := []Phone{}
	for _, d := range r.USB {
		note := map[string]string{"device": "USB", "unauthorized": "Allow USB debugging on the phone"}[d.State]
		if note == "" {
			note = "USB, " + d.State
		}
		if d.State == "device" && strings.HasPrefix(d.Serial, "emulator-") {
			note = "Emulator on this computer"
		}
		if d.State == "device" && adb.Wireless(d.Serial) {
			note = "Wireless debugging"
		}
		phones = append(phones, Phone{ID: d.Serial, Name: d.Model, Link: "usb", Paired: true, Ready: d.State == "device", Note: note})
	}
	for _, d := range r.Wifi {
		note := "Wi-Fi"
		if !d.Paired {
			note = "Wi-Fi, not paired"
		}
		phones = append(phones, Phone{ID: d.ID, Name: d.Name, Link: "wifi", Host: d.Host, Paired: d.Paired, Ready: d.Paired && d.Online, Note: note})
	}
	// The same phone may be here twice, and its own app is the better way.
	slices.SortStableFunc(phones, func(a, b Phone) int { return wireless(a) - wireless(b) })
	_, missing := adb.Find()
	a.change(func(s *state) {
		s.Phones, s.USB, s.Loaded = phones, r.USBError, true
		s.GetADB = missing != nil && adbURL() != ""
		a.describe()
		a.keepLinks()
	})
}

func wireless(p Phone) int {
	if p.Link == "usb" && adb.Wireless(p.ID) {
		return 1
	}
	return 0
}

// connect lets DroidDrop use a phone, or leave it alone. A phone on USB stays connected for other programs.
func (a *app) connect(id string, on bool) {
	a.change(func(*state) {
		delete(a.set.Off, id)
		if !on {
			a.set.Off[id] = true
		}
		delete(a.states, id)
		a.save()
		a.describe()
		a.keepLinks()
	})
}

// describe adds what the links know. The lock is held.
func (a *app) describe() {
	for i := range a.st.Phones {
		p := &a.st.Phones[i]
		p.Browse = a.set.Browse[p.ID]
		if a.set.Off[p.ID] && p.Paired {
			p.Ready, p.State, p.Note = false, "disconnected", "Disconnected"
			continue
		}
		if p.Link != "wifi" || !p.Paired {
			continue
		}
		p.State = a.states[p.ID]
		switch p.State {
		case "connected":
			p.Ready, p.Note = true, "Wi-Fi, connected"
		case "off":
			p.Ready, p.Note = false, "Receiving is off on the phone"
		case "paused":
			p.Ready, p.Note = false, "Paused by the phone to save battery"
		case "unpaired":
			p.Ready, p.Note = false, "Pair this phone again"
		case "old":
			p.Note = "Wi-Fi. Update DroidDrop on the phone"
		default:
			if !p.Ready {
				p.Note = "Not on this network"
			}
		}
	}
}

// keepLinks stays connected to every paired phone, so it can send at any time. The lock is held.
func (a *app) keepLinks() {
	want := map[string]bool{}
	for _, p := range a.st.Phones {
		if p.Link == "wifi" && p.Paired && !a.set.Off[p.ID] {
			want[p.ID] = true
		}
	}
	for id, l := range a.links {
		if !want[id] || l.browse != a.set.Browse[id] {
			l.stop()
			delete(a.links, id)
		}
	}
	for id := range want {
		if a.links[id] != nil {
			continue
		}
		args := []string{"link", "--wifi", id, "--until-eof", "--to", a.inbox}
		if a.set.Browse[id] {
			args = append(args, "--browse")
		}
		l := &link{browse: a.set.Browse[id]}
		stop, err := a.lines(func(e map[string]any) { a.heard(id, e) }, func() {
			a.mu.Lock()
			defer a.mu.Unlock()
			if a.links[id] == l { // it ended by itself; the next look starts it again
				delete(a.links, id)
				delete(a.states, id)
			}
		}, args...)
		if err == nil {
			l.stop = stop
			a.links[id] = l
		}
	}
}

func (a *app) heard(id string, e map[string]any) {
	a.change(func(s *state) {
		if e["type"] == "link" {
			a.states[id], _ = e["state"].(string)
			a.describe()
			return
		}
		if e["job"] == nil {
			return
		}
		name := "your phone"
		for _, p := range s.Phones {
			if p.ID == id {
				name = p.Name
			}
		}
		e["from"] = name
		s.Incoming = e
		if e["type"] == "done" {
			s.Finished++
		}
	})
}

// add queues a transfer and starts it if nothing else is running.
func (a *app) add(j *job) {
	a.mu.Lock()
	a.queue = append(a.queue, j)
	a.st.Waiting = len(a.queue)
	idle := !a.st.Busy
	a.st.Busy = true
	a.mu.Unlock()
	if idle {
		go a.work()
	}
}

func (a *app) work() {
	for {
		var j *job
		a.change(func(s *state) {
			if len(a.queue) == 0 {
				s.Busy = false
				return
			}
			j, a.queue = a.queue[0], a.queue[1:]
			s.Job, s.Waiting, s.Failures, s.Progress = j, len(a.queue), []failure{}, map[string]any{"type": "progress"}
		})
		if j == nil {
			return
		}
		a.run(j)
	}
}

// off lists the phones that were disconnected here.
func (a *app) off() (ids []string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for id := range a.set.Off {
		ids = append(ids, id)
	}
	return ids
}

func (a *app) run(j *job) {
	args := []string{j.Kind, "--" + j.Phone.Link, j.Phone.ID, "--json", "--until-eof"}
	if j.Kind == "send" {
		args = append(args, "--dest", j.To)
		if j.Verify {
			args = append(args, "--verify")
		}
		if off := a.off(); j.Phone.Link == "wifi" && len(off) > 0 {
			args = append(args, "--not-usb", strings.Join(off, ","))
		}
	} else {
		args = append(args, "--to", j.To)
	}
	args = append(append(args, "--"), j.Paths...)
	last := map[string]any{}
	done := make(chan struct{})
	stop, err := a.lines(func(e map[string]any) {
		last = e
		a.change(func(s *state) {
			if e["type"] == "file_error" && len(s.Failures) < 500 {
				p, _ := e["path"].(string)
				m, _ := e["message"].(string)
				s.Failures = append(s.Failures, failure{p, m})
			}
			s.Progress = e
		})
	}, func() { close(done) }, args...)
	if err == nil {
		a.mu.Lock()
		a.stopJob = stop
		a.mu.Unlock()
		<-done
		stop()
	}
	if last["type"] != "done" {
		last = map[string]any{"type": "done", "ok": false, "message": "The transfer stopped unexpectedly."}
	}
	if j.temp != "" {
		os.RemoveAll(j.temp)
	}
	if ps, _ := last["paths"].([]any); j.Open && last["ok"] == true && len(ps) > 0 {
		if p, _ := ps[0].(string); p != "" {
			fromElsewhere(p)
			openFile(p)
		}
	}
	a.change(func(s *state) {
		a.stopJob = nil
		s.Progress = last
		s.Finished++
		if last["message"] != nil { // the phone is gone, so the rest would fail too
			for _, w := range a.queue {
				if w.temp != "" {
					os.RemoveAll(w.temp)
				}
			}
			a.queue, s.Waiting = nil, 0
		}
	})
}

// ---- The page's requests

func (a *app) routes() http.Handler {
	files, _ := fs.Sub(web, "web")
	static := http.FileServerFS(files)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self' data:; connect-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Cache-Control", "no-store")
		static.ServeHTTP(w, r)
	})
	mux.HandleFunc("POST /api/enter", func(w http.ResponseWriter, r *http.Request) {
		var q struct{ Key string }
		read(r, &q)
		a.mu.Lock()
		end, ok := a.keys[q.Key]
		delete(a.keys, q.Key)
		a.mu.Unlock()
		if !ok || time.Now().After(end) {
			http.Error(w, "This window is no longer valid. Open DroidDrop again.", 403)
			return
		}
		json.NewEncoder(w).Encode(map[string]string{"token": a.token})
	})
	mux.HandleFunc("GET /api/events", a.private(a.events))
	mux.HandleFunc("PUT /api/upload", a.private(a.upload))
	for name, f := range map[string]func(*http.Request) (any, error){
		"window": func(*http.Request) (any, error) { return nil, openWindow(a.address(), a.dir) },
		"places": func(*http.Request) (any, error) {
			home, _ := os.UserHomeDir()
			return map[string]any{"home": home, "places": append([]host.Place{{Name: "Home", Path: home}}, host.Places()...), "drives": drives()}, nil
		},
		"list": func(r *http.Request) (any, error) {
			var q struct{ Path string }
			read(r, &q)
			return list(q.Path)
		},
		"phone": a.listPhone, "send": a.send, "get": a.get, "pair": a.pair,
		"stop": func(*http.Request) (any, error) {
			a.change(func(s *state) {
				for _, w := range a.queue {
					if w.temp != "" {
						os.RemoveAll(w.temp)
					}
				}
				a.queue, s.Waiting = nil, 0
				if a.stopJob != nil {
					a.stopJob()
				}
			})
			return nil, nil
		},
		"dismiss": func(r *http.Request) (any, error) {
			var q struct{ Incoming bool }
			read(r, &q)
			a.change(func(s *state) {
				if q.Incoming {
					s.Incoming = nil
				} else if !s.Busy {
					s.Progress, s.Job, s.Failures = nil, nil, []failure{}
				}
			})
			return nil, nil
		},
		"forget": func(r *http.Request) (any, error) {
			var q struct{ ID string }
			read(r, &q)
			_, err := a.output(r.Context(), "forget", q.ID)
			a.refresh()
			a.connect(q.ID, true)
			return nil, err
		},
		"connect": func(r *http.Request) (any, error) {
			var q struct {
				ID string
				On bool
			}
			read(r, &q)
			a.connect(q.ID, q.On)
			if q.On {
				a.refresh()
			}
			return nil, nil
		},
		"browse": func(r *http.Request) (any, error) {
			var q struct {
				ID string
				On bool
			}
			read(r, &q)
			a.change(func(*state) {
				a.set.Browse[q.ID] = q.On
				a.save()
				a.describe()
				a.keepLinks()
			})
			return nil, nil
		},
		"keep": func(r *http.Request) (any, error) {
			var q struct{ On bool }
			read(r, &q)
			a.change(func(s *state) { a.set.Keep, s.Keep = q.On, q.On; a.save() })
			return nil, nil
		},
		"open": func(r *http.Request) (any, error) {
			var q struct {
				Path   string
				Reveal bool
			}
			read(r, &q)
			if !filepath.IsAbs(q.Path) {
				return nil, errors.New("not a full path")
			}
			if q.Reveal {
				return nil, reveal(q.Path)
			}
			return nil, openFile(q.Path)
		},
		"support": func(*http.Request) (any, error) { return nil, openFile("https://ko-fi.com/saosotheara") },
		"adb": func(*http.Request) (any, error) {
			a.change(func(s *state) { s.Getting = true })
			err := getADB(a.ctx, adbURL())
			a.change(func(s *state) { s.Getting = false })
			a.refresh()
			return nil, err
		},
		"quit": func(*http.Request) (any, error) {
			time.AfterFunc(200*time.Millisecond, a.quit)
			return nil, nil
		},
	} {
		mux.HandleFunc("POST /api/"+name, a.private(func(w http.ResponseWriter, r *http.Request) {
			out, err := f(r)
			w.Header().Set("Content-Type", "application/json")
			if err != nil {
				w.WriteHeader(400)
				out = map[string]string{"error": err.Error()}
			} else if out == nil {
				out = struct{}{}
			}
			json.NewEncoder(w).Encode(out)
		}))
	}
	// A page elsewhere could point its own name at this address. Only the real
	// address is served, and only to this page.
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if o := r.Header.Get("Origin"); r.Host != a.host || o != "" && o != "http://"+a.host {
			http.Error(w, "not here", 403)
			return
		}
		mux.ServeHTTP(w, r)
	})
}

func (a *app) private(f http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if subtle.ConstantTimeCompare([]byte(r.Header.Get("X-Token")), []byte(a.token)) != 1 {
			http.Error(w, "This window is no longer valid. Open DroidDrop again.", 403)
			return
		}
		f(w, r)
	}
}

func read(r *http.Request, to any) { json.NewDecoder(io.LimitReader(r.Body, 8<<20)).Decode(to) }

// events sends the whole state whenever it changes, at most ten times a second.
func (a *app) events(w http.ResponseWriter, r *http.Request) {
	c := make(chan struct{}, 1)
	c <- struct{}{}
	a.mu.Lock()
	a.watch[c] = true
	a.mu.Unlock()
	defer func() {
		a.mu.Lock()
		delete(a.watch, c)
		a.mu.Unlock()
	}()
	w.Header().Set("Content-Type", "application/x-ndjson")
	alive := time.NewTicker(5 * time.Second)
	defer alive.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-alive.C: // finds out about windows that are gone
			if _, err := io.WriteString(w, "\n"); err != nil {
				return
			}
		case <-c:
			a.mu.Lock()
			b, _ := json.Marshal(a.st)
			a.mu.Unlock()
			if _, err := w.Write(append(b, '\n')); err != nil {
				return
			}
		}
		w.(http.Flusher).Flush()
		time.Sleep(100 * time.Millisecond)
	}
}

func (a *app) phone(id string) (Phone, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	i := slices.IndexFunc(a.st.Phones, func(p Phone) bool { return p.ID == id })
	if i < 0 || !(a.st.Phones[i].Ready || a.st.Busy) {
		return Phone{}, errors.New("Choose a phone that is connected first.")
	}
	return a.st.Phones[i], nil
}

func (a *app) listPhone(r *http.Request) (any, error) {
	var q struct{ ID, Path string }
	read(r, &q)
	p, err := a.phone(q.ID)
	if err != nil {
		return nil, err
	}
	b, err := a.output(r.Context(), "ls", "--"+p.Link, p.ID, "--json", "--space", "--", q.Path)
	if err != nil {
		return nil, err
	}
	out := listing{Path: q.Path, Crumbs: []host.Place{{Name: "Phone storage", Path: ""}}}
	for i, part := range strings.Split(q.Path, "/") {
		if part != "" {
			out.Crumbs = append(out.Crumbs, host.Place{Name: part, Path: strings.Join(strings.Split(q.Path, "/")[:i+1], "/")})
		}
	}
	return out, json.Unmarshal(b, &out)
}

func (a *app) send(r *http.Request) (any, error) {
	var q struct {
		ID, To string
		Paths  []string
		Upload string
		Verify bool
	}
	read(r, &q)
	p, err := a.phone(q.ID)
	if err != nil {
		return nil, err
	}
	j := &job{Kind: "send", Phone: p, Paths: q.Paths, To: q.To, Verify: q.Verify}
	if q.Upload != "" { // dropped from another window
		dir, err := a.uploadDir(q.Upload)
		if err != nil {
			return nil, err
		}
		found, _ := os.ReadDir(dir)
		for _, f := range found {
			j.Paths = append(j.Paths, filepath.Join(dir, f.Name()))
		}
		j.temp, j.Once = dir, true
	}
	if len(j.Paths) == 0 {
		return nil, errors.New("Nothing to send")
	}
	a.add(j)
	return nil, nil
}

func (a *app) get(r *http.Request) (any, error) {
	var q struct {
		ID, To string
		Paths  []string
		Open   bool
	}
	read(r, &q)
	p, err := a.phone(q.ID)
	if err != nil {
		return nil, err
	}
	if len(q.Paths) == 0 {
		return nil, errors.New("Nothing to save")
	}
	if q.Open {
		q.To = filepath.Join(a.temp(), "open-"+random()[:12])
	} else if q.To == "" {
		q.To = a.inbox
	}
	if !filepath.IsAbs(q.To) {
		return nil, errors.New("not a full path")
	}
	a.add(&job{Kind: "get", Phone: p, Paths: q.Paths, To: q.To, Open: q.Open})
	return nil, nil
}

func (a *app) pair(r *http.Request) (any, error) {
	var q struct{ Host, Code, Name string }
	read(r, &q)
	args := []string{"pair", "--host", q.Host, "--code", q.Code}
	if q.Name != "" {
		args = append(args, "--name", q.Name)
	}
	_, err := a.output(r.Context(), args...)
	if err != nil {
		return nil, err
	}
	a.refresh()
	all, err := wifi.LoadPaired()
	if err != nil || len(all) == 0 {
		return nil, err
	}
	id := all[len(all)-1].ID // the newest is last
	a.connect(id, true)
	return map[string]string{"id": id}, nil
}

func (a *app) uploadDir(id string) (string, error) {
	if len(id) < 8 || len(id) > 64 || strings.Trim(id, "0123456789abcdef") != "" {
		return "", errors.New("bad upload")
	}
	return filepath.Join(a.temp(), "upload-"+id), nil
}

// upload takes in one file that was dropped from another program. A page is
// given the contents of such files, but not where they are.
func (a *app) upload(w http.ResponseWriter, r *http.Request) {
	err := func() error {
		dir, err := a.uploadDir(r.URL.Query().Get("id"))
		if err != nil {
			return err
		}
		parts := strings.Split(r.URL.Query().Get("path"), "/")
		for i := range parts {
			if parts[i] == "" || parts[i] == "." || parts[i] == ".." {
				return errors.New("unsafe file name")
			}
			parts[i] = host.Name(parts[i])
		}
		rel := filepath.Join(parts...)
		if !filepath.IsLocal(rel) {
			return errors.New("unsafe file name")
		}
		p := filepath.Join(dir, rel)
		if r.URL.Query().Get("dir") != "" {
			return os.MkdirAll(p, 0o700)
		}
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			return err
		}
		f, err := os.Create(p)
		if err != nil {
			return err
		}
		_, err = io.Copy(f, r.Body)
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if ms, perr := strconv.ParseInt(r.URL.Query().Get("mtime"), 10, 64); err == nil && perr == nil {
			t := time.UnixMilli(ms)
			os.Chtimes(p, t, t)
		}
		return err
	}()
	if err != nil {
		http.Error(w, err.Error(), 400)
	}
}
