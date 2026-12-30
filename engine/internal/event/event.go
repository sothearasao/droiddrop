// Package event reports transfer progress, as text for people or as JSON lines
// for the apps.
package event

import (
	"encoding/json"
	"fmt"
	"io"
	"path"
	"sync"
	"sync/atomic"
	"time"
)

// Event is one JSON line on stdout.
type Event struct {
	Job          string   `json:"job,omitempty"` // incoming or outgoing, on a link
	Paths        []string `json:"paths,omitempty"`
	Type         string   `json:"type"` // status, progress, file_error, done
	Message      string   `json:"message,omitempty"`
	Path         string   `json:"path,omitempty"`
	FilesFound   int64    `json:"filesFound"`
	BytesFound   int64    `json:"bytesFound"`
	FilesDone    int64    `json:"filesDone"`
	FilesSkipped int64    `json:"filesSkipped"`
	FilesFailed  int64    `json:"filesFailed"`
	BytesDone    int64    `json:"bytesDone"`
	BytesSkipped int64    `json:"bytesSkipped"`
	BytesPerSec  float64  `json:"bytesPerSec"`
	Scanning     bool     `json:"scanning"`
	OK           bool     `json:"ok"`

	Note          string `json:"note,omitempty"` // shown until it is cleared
	Phase         string `json:"phase"`          // send, verify, repair
	FilesChecked  int64  `json:"filesChecked"`
	FilesToCheck  int64  `json:"filesToCheck"`
	BytesChecked  int64  `json:"bytesChecked"`
	BytesToCheck  int64  `json:"bytesToCheck"`
	FilesRepaired int64  `json:"filesRepaired"`

	Active  []Active `json:"active,omitempty"`  // files on the move now, in progress events
	Streams int      `json:"streams,omitempty"` // how many run at the same time
	Over    string   `json:"over,omitempty"`    // both, when Wi-Fi and the cable are used together, or usb when Wi-Fi is gone
}

type Reporter struct {
	FilesChecked, FilesToCheck atomic.Int64
	BytesChecked, BytesToCheck atomic.Int64
	FilesRepaired              atomic.Int64
	phase, note, over          atomic.Value

	FilesFound, BytesFound  atomic.Int64
	FilesDone, FilesSkipped atomic.Int64
	FilesFailed             atomic.Int64
	BytesDone, BytesSkipped atomic.Int64
	Scanning                atomic.Bool

	streamsMu sync.Mutex
	streams   []*Stream

	json   bool
	emitTo func(any) // used instead of out
	job    string
	paths  []string
	out    io.Writer
	mu     sync.Mutex
	stop   chan struct{}
	wg     sync.WaitGroup
	start  time.Time

	speed  float64
	recent []sample
	during string // the phase they are from
}

func New(out io.Writer, asJSON bool) *Reporter {
	now := time.Now()
	r := &Reporter{json: asJSON, out: out, stop: make(chan struct{}), start: now,
		recent: []sample{{now, 0}}, during: "send"}
	r.Scanning.Store(true)
	r.phase.Store("send")
	r.note.Store("")
	r.over.Store("")
	return r
}

// NewJob reports one of several transfers that share an output.
func NewJob(emit func(any), job string) *Reporter {
	r := New(io.Discard, true)
	r.emitTo, r.job = emit, job
	return r
}

// Paths names the files the final event is about.
func (r *Reporter) Paths(p []string) { r.mu.Lock(); r.paths = p; r.mu.Unlock() }

// Start emits progress until Finish is called.
func (r *Reporter) Start() {
	r.wg.Add(1)
	go func() {
		defer r.wg.Done()
		t := time.NewTicker(250 * time.Millisecond)
		defer t.Stop()
		for {
			select {
			case <-r.stop:
				return
			case <-t.C:
				r.emit(Event{Type: "progress"})
			}
		}
	}()
}

func (r *Reporter) Status(msg string) { r.emit(Event{Type: "status", Message: msg}) }

// SetPhase says what is going on now: send, verify or repair.
func (r *Reporter) SetPhase(p string) { r.phase.Store(p) }

// SetNote shows a message for as long as something is the matter; "" clears it.
func (r *Reporter) SetNote(n string) {
	if r.note.Swap(n) != n && n != "" && !r.json {
		r.Status(n)
	}
}

// SetOver says how the files travel, when that is not as they started.
func (r *Reporter) SetOver(o string) {
	if was := r.over.Swap(o); was != o && !r.json {
		r.Status(map[string]string{"both": "Using Wi-Fi and the cable together", "usb": "Using the cable"}[o] +
			map[bool]string{true: "Using Wi-Fi only"}[o == ""])
	}
}

// ClearOver forgets it without a word, at the end.
func (r *Reporter) ClearOver() { r.over.Store("") }

func (r *Reporter) FileError(path string, err error) {
	r.FilesFailed.Add(1)
	r.emit(Event{Type: "file_error", Path: path, Message: err.Error()})
}

// Finish stops progress and emits the final event. It reports overall success.
func (r *Reporter) Finish(err error) bool {
	close(r.stop)
	r.wg.Wait()
	r.Scanning.Store(false)
	e := Event{Type: "done", OK: err == nil && r.FilesFailed.Load() == 0}
	if err != nil {
		e.Message = err.Error()
	}
	r.emit(e)
	return e.OK
}

type sample struct {
	at    time.Time
	bytes int64
}

// window is long enough that the speed, and the time left, stay readable:
// what arrives is only known in steps of several megabytes.
const window = 4 * time.Second

// pace is the speed over the last few seconds.
func (r *Reporter) pace(now time.Time, phase string, bytes int64) float64 {
	if phase != r.during {
		r.recent, r.during = nil, phase
	}
	r.recent = append(r.recent, sample{now, bytes})
	for len(r.recent) > 2 && now.Sub(r.recent[1].at) >= window {
		r.recent = r.recent[1:]
	}
	first := r.recent[0]
	dt := now.Sub(first.at).Seconds()
	if dt <= 0 || bytes < first.bytes { // a retry took bytes back
		return 0
	}
	return float64(bytes-first.bytes) / dt
}

func (r *Reporter) emit(e Event) {
	r.mu.Lock()
	defer r.mu.Unlock()
	e.FilesFound, e.BytesFound = r.FilesFound.Load(), r.BytesFound.Load()
	e.FilesDone, e.FilesSkipped = r.FilesDone.Load(), r.FilesSkipped.Load()
	e.FilesFailed = r.FilesFailed.Load()
	e.BytesDone, e.BytesSkipped = r.BytesDone.Load(), r.BytesSkipped.Load()
	e.Scanning = r.Scanning.Load()
	e.Phase, e.Note = r.phase.Load().(string), r.note.Load().(string)
	e.FilesChecked, e.FilesToCheck = r.FilesChecked.Load(), r.FilesToCheck.Load()
	e.BytesChecked, e.BytesToCheck = r.BytesChecked.Load(), r.BytesToCheck.Load()
	e.FilesRepaired = r.FilesRepaired.Load()

	now := time.Now()
	switch e.Type {
	case "progress":
		if n := e.BytesDone; e.Phase != "verify" {
			r.speed = r.pace(now, e.Phase, n)
		} else {
			r.speed = r.pace(now, e.Phase, e.BytesChecked)
		}
	case "done": // average over the whole run
		if dt := now.Sub(r.start).Seconds(); dt > 0 {
			e.BytesPerSec = float64(e.BytesDone) / dt
		}
	}

	if e.Type != "done" { // a failed file in between must not blank the screen
		e.BytesPerSec = r.speed
		e.Active, e.Streams = r.active()
		e.Over = r.over.Load().(string)
	}

	e.Job = r.job
	if e.Type == "done" {
		e.Paths = r.paths
	}
	if r.emitTo != nil {
		r.emitTo(e)
		return
	}
	if r.json {
		b, _ := json.Marshal(e)
		r.out.Write(append(b, '\n'))
		return
	}
	switch e.Type {
	case "status":
		fmt.Fprintf(r.out, "\r\033[K%s\n", e.Message)
	case "file_error":
		fmt.Fprintf(r.out, "\r\033[Kfailed: %s: %s\n", e.Path, e.Message)
	case "progress":
		if e.Phase == "verify" {
			fmt.Fprintf(r.out, "\r\033[Kchecking %d/%d files  %s/%s%s", e.FilesChecked, e.FilesToCheck,
				Bytes(e.BytesChecked), Bytes(e.BytesToCheck), current(e))
			return
		}
		fmt.Fprintf(r.out, "\r\033[K%d/%d files  %s/%s  %s/s%s", e.FilesDone+e.FilesSkipped, e.FilesFound,
			Bytes(e.BytesDone+e.BytesSkipped), Bytes(e.BytesFound), Bytes(int64(e.BytesPerSec)), current(e))
	case "done":
		fmt.Fprintf(r.out, "\r\033[K%d sent, %d already there, %d failed  %s at %s/s\n", e.FilesDone,
			e.FilesSkipped, e.FilesFailed, Bytes(e.BytesDone), Bytes(int64(e.BytesPerSec)))
		if e.FilesRepaired > 0 {
			fmt.Fprintf(r.out, "%d differed on the phone and were sent again\n", e.FilesRepaired)
		}
		if e.Message != "" {
			fmt.Fprintln(r.out, "error:", e.Message)
		}
	}
}

// current names a file on the move, short enough for one line.
func current(e Event) string {
	if len(e.Active) == 0 {
		return ""
	}
	name := []rune(path.Base(e.Active[0].Path))
	if len(name) > 28 {
		name = append(name[:27], '…')
	}
	if n := len(e.Active) - 1; n > 0 {
		return fmt.Sprintf("  %s and %d more", string(name), n)
	}
	return "  " + string(name)
}

func Bytes(n int64) string {
	f, units := float64(n), []string{"B", "KB", "MB", "GB", "TB"}
	i := 0
	for f >= 1000 && i < len(units)-1 {
		f /= 1000
		i++
	}
	if i == 0 {
		return fmt.Sprintf("%d B", n)
	}
	return fmt.Sprintf("%.1f %s", f, units[i])
}
