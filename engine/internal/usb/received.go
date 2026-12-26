package usb

import (
	"bufio"
	"errors"
	"io"
	"strconv"
	"strings"
	"sync"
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
	return "exec 3<&0; tar -xof - -C " + quote(dest) + " <&3 & p=$!; " +
		"(read -r k n </proc/$p/io || echo NO; " +
		"while sleep 0.1 </dev/null >/dev/null 2>&1 3<&-; do read -r k n </proc/$p/io && echo AT $n; done) 2>/dev/null 3<&- & q=$!; " +
		"wait $p; s=$?; kill $q; echo END $s"
}

var errGone = errors.New("the USB connection was cut off")

// received follows one stream: what was written, and what the phone has read.
type received struct {
	count interface{ Add(int64) int64 } // the progress people see

	mu      sync.Mutex
	change  *sync.Cond
	written int64 // of the stream
	files   int64 // of that, file contents
	at      int64 // read by the phone
	shown   int64 // added to count so far
	same    int   // reports in a row without news
	blind   bool  // the phone cannot tell
	closed  bool
	status  string
}

func newReceived(count interface{ Add(int64) int64 }) *received {
	r := &received{count: count}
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

// show brings the progress up to date.
func (r *received) show() {
	n := r.files
	if !r.blind {
		n = min(n, r.at)
	}
	if n > r.shown {
		r.count.Add(n - r.shown)
		r.shown = n
	}
	r.change.Broadcast()
}

// Add counts file contents that were written to the stream.
func (r *received) Add(n int64) int64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.files += n
	r.show()
	return r.files
}

// finish settles the progress: everything arrived, or this try counts for nothing.
func (r *received) finish(ok bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := int64(0)
	if ok {
		n = r.files
	}
	r.count.Add(n - r.shown)
	r.shown = n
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
