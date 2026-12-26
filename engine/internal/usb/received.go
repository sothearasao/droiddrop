package usb

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"strconv"
	"strings"
	"sync"

	"droiddrop/internal/event"
)

// adb takes data much faster than the cable carries it and keeps the rest in
// memory, gigabytes if it is let. What it took says nothing about what has
// arrived, so the phone reports how much its tar has read.

// ahead is how far one stream may run ahead of the phone: enough to keep a
// fast cable busy.
const ahead = 32 << 20

// stuck is how many reports without news, ten a second, end the trust in them.
const stuck = 300

// untar is the phone's side. It prints "AT bytes" as it goes, or "NO" if this
// phone cannot tell, and ends with "END status".
func untar(dest string) string {
	return "exec 3<&0; tar -xof - -C " + quote(dest) + " <&3 & " + reports("") + "echo END $s"
}

// reports is shell code that prints how much the program just started has read,
// as "AT bytes" ten times a second, until it ends with status $s. It prints
// "NO" if this phone cannot tell. to is where to print, such as ">&2".
func reports(to string) string {
	return "p=$!; (exec 3<&- " + to + " 2>/dev/null; read -r k n </proc/$p/io || echo NO; " +
		"while sleep 0.1 </dev/null >/dev/null; do read -r k n </proc/$p/io && echo AT $n; done) & q=$!; " +
		"wait $p; s=$?; kill $q; "
}

var errGone = errors.New("the USB connection was cut off")

// part is one file in the stream.
type part struct {
	file        *event.File
	start, size int64 // where its contents are
}

// received follows one stream: what was written, and what the phone has read.
type received struct {
	rep    *event.Reporter // the progress people see
	stream *event.Stream

	mu      sync.Mutex
	change  *sync.Cond
	written int64 // to adb
	packed  int64 // of the archive
	at      int64 // read by the phone
	parts   []part
	passed  int   // parts the phone has read whole
	inside  int64 // and what it has of the next one
	files   int64 // counted so far
	bytes   int64
	same    int  // reports in a row without news
	blind   bool // the phone cannot tell
	closed  bool
	status  string
}

func newReceived(rep *event.Reporter, stream *event.Stream) *received {
	r := &received{rep: rep, stream: stream}
	r.change = sync.NewCond(&r.mu)
	return r
}

// follow reads the phone's reports until they end.
func (r *received) follow(out io.Reader) {
	in := bufio.NewScanner(out)
	for in.Scan() {
		word, rest, _ := strings.Cut(strings.TrimSpace(in.Text()), " ")
		r.mu.Lock()
		switch word {
		case "NO":
			r.blind = true
		case "AT":
			if n, err := strconv.ParseInt(rest, 10, 64); err == nil && n > r.at {
				r.at, r.same = n, 0
			} else if r.same++; r.same > stuck {
				r.blind = true // better a wrong number than waiting for good
			}
		case "END":
			r.status = rest
		}
		r.show()
		r.mu.Unlock()
	}
	io.Copy(io.Discard, out)
	r.mu.Lock()
	r.closed = true
	r.change.Broadcast()
	r.mu.Unlock()
}

// begin notes that a file's contents come next in the archive.
func (r *received) begin(name string, size int64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.parts = append(r.parts, part{event.NewFile(name, size), r.packed, size})
	r.show()
}

// Write counts the archive as it is made.
func (r *received) Write(b []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.packed += int64(len(b))
	if r.blind {
		r.show()
	}
	return len(b), nil
}

// show brings the progress up to date.
func (r *received) show() {
	pos := r.packed
	if !r.blind {
		pos = min(pos, r.at)
	}
	for ; r.passed < len(r.parts); r.passed++ {
		p := r.parts[r.passed]
		n := min(max(pos-p.start, 0), p.size)
		p.file.Add(n - r.inside)
		r.count(0, n-r.inside)
		r.inside = n
		r.stream.Show(p.file)
		if pos < p.start || n < p.size {
			break
		}
		r.count(1, 0)
		r.inside = 0
	}
	r.change.Broadcast()
}

func (r *received) count(files, bytes int64) {
	r.files += files
	r.bytes += bytes
	r.rep.FilesDone.Add(files)
	r.rep.BytesDone.Add(bytes)
}

// settle sets what this stream has added, now that the outcome is known.
func (r *received) settle(files, bytes int64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.count(files-r.files, bytes-r.bytes)
}

// paced writes to the phone, waiting whenever it is too far ahead.
type paced struct {
	w io.Writer
	r *received
}

func (p paced) Write(b []byte) (int, error) {
	r := p.r
	r.mu.Lock()
	for !r.closed && !r.blind && r.written-r.at > ahead {
		r.change.Wait()
	}
	closed := r.closed
	r.written += int64(len(b))
	r.mu.Unlock()
	if closed {
		return 0, errGone
	}
	return p.w.Write(b)
}

// reading takes the phone's reports out of a program's error messages.
type reading struct {
	read func(int64)
	line []byte
	text bytes.Buffer // not embedded, or copying would go around Write
}

func (r *reading) Reset() { r.line = nil; r.text.Reset() }

func (r *reading) Write(b []byte) (int, error) {
	r.line = append(r.line, b...)
	for {
		l, rest, ok := bytes.Cut(r.line, []byte("\n"))
		if !ok {
			return len(b), nil
		}
		r.line = rest
		word, num, _ := strings.Cut(strings.TrimSpace(string(l)), " ")
		if n, err := strconv.ParseInt(num, 10, 64); word == "AT" && err == nil {
			r.read(n)
		} else if word != "NO" {
			r.text.Write(append(l, '\n'))
		}
	}
}

// String also has a last line without an end.
func (r *reading) String() string { return r.text.String() + string(r.line) }
