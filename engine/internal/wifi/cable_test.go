package wifi

import (
	"context"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"droiddrop/internal/event"
)

// path carries connections to the phone, and can be cut.
type path struct {
	mu    sync.Mutex
	up    bool
	conns map[net.Conn]bool
	bytes atomic.Int64 // toward the phone
}

func (p *path) set(up bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.up = up; !up {
		for c := range p.conns {
			c.Close()
		}
		p.conns = nil
	}
}

func (p *path) isUp() bool { p.mu.Lock(); defer p.mu.Unlock(); return p.up }

func (p *path) carry(a net.Conn, to string) {
	b, err := net.Dial("tcp", to)
	if err != nil {
		a.Close()
		return
	}
	p.mu.Lock()
	if !p.up {
		p.mu.Unlock()
		a.Close()
		b.Close()
		return
	}
	if p.conns == nil {
		p.conns = map[net.Conn]bool{}
	}
	p.conns[a], p.conns[b] = true, true
	p.mu.Unlock()
	go func() { io.Copy(a, b); a.Close(); b.Close() }()
	io.Copy(io.MultiWriter(b, counter{&p.bytes}), a)
	a.Close()
	b.Close()
}

type counter struct{ n *atomic.Int64 }

func (c counter) Write(b []byte) (int, error) { c.n.Add(int64(len(b))); return len(b), nil }

func listen(t *testing.T, serve func(net.Conn)) string {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go serve(c)
		}
	}()
	return l.Addr().String()
}

// startCable stands in for the adb server, with one phone on the cable.
func startCable(t *testing.T, phone string) *path {
	p := &path{}
	addr := listen(t, func(c net.Conn) {
		for {
			b := make([]byte, 4)
			if _, err := io.ReadFull(c, b); err != nil {
				c.Close()
				return
			}
			n, _ := strconv.ParseUint(string(b), 16, 16)
			b = make([]byte, n)
			io.ReadFull(c, b)
			switch q := string(b); {
			case q == "host:devices":
				list := "emulator-5554\tdevice\n192.168.1.5:5555\tdevice\nadb-X-y._adb-tls-connect._tcp\tdevice\n"
				if p.isUp() {
					list += "PHONE1\tdevice\n"
				}
				fmt.Fprintf(c, "OKAY%04x%s", len(list), list)
				c.Close()
				return
			case q == "host:transport:PHONE1" && p.isUp():
				io.WriteString(c, "OKAY")
			case strings.HasPrefix(q, "tcp:") && p.isUp():
				io.WriteString(c, "OKAY")
				p.carry(c, phone)
				return
			default:
				t.Error("asked adb for", q)
				fallthrough
			case strings.HasPrefix(q, "host:transport:PHONE1"), strings.HasPrefix(q, "tcp:"):
				io.WriteString(c, "FAIL0004gone")
				c.Close()
				return
			}
		}
	})
	_, port, _ := net.SplitHostPort(addr)
	t.Setenv("ANDROID_ADB_SERVER_PORT", port) // never the real one
	t.Setenv("DROIDDROP_ADB", "/nonexistent")
	return p
}

type trial struct {
	wifi, cable *path
	phone       *slowPhone
	rep         *event.Reporter
	size        int64
	overs       sync.Map
}

// try sends a file of size, and calls during once some of it has arrived.
func try(t *testing.T, size int64, other bool, during func(*trial), leave ...string) *trial {
	old := cableEvery
	cableEvery = 50 * time.Millisecond
	t.Cleanup(func() { cableEvery = old })
	t.Setenv("DROIDDROP_HOME", t.TempDir())
	p := startSlowPhone(t, 40<<20)
	plugged := p.Host
	if other {
		plugged = startSlowPhone(t, 40<<20).Host
	}
	x := &trial{wifi: &path{up: true}, phone: p, size: size}
	x.cable = startCable(t, plugged)
	addr := listen(t, func(c net.Conn) { x.wifi.carry(c, p.Host) })
	x.rep = event.NewJob(func(e any) {
		if e, ok := e.(event.Event); ok {
			x.overs.Store(e.Over, true)
		}
	}, "test")
	x.rep.Start()

	dir := t.TempDir()
	name := filepath.Join(dir, "big.bin")
	if err := os.WriteFile(name, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	os.Truncate(name, size)
	var small []string
	for i := range 40 {
		f := filepath.Join(dir, fmt.Sprint("small", i))
		os.WriteFile(f, []byte("hello"), 0o600)
		small = append(small, f)
	}
	go func() {
		for x.rep.BytesDone.Load() < 8<<20 {
			time.Sleep(10 * time.Millisecond)
		}
		during(x)
	}()
	s := &Sender{Phone: p.Paired, Addr: addr, Streams: 2, Rep: x.rep, Cable: true, NotUSB: leave}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	err := s.Send(ctx, append([]string{name}, small...))
	x.rep.Finish(err)
	if err != nil {
		t.Fatal(err)
	}
	if n := x.rep.BytesDone.Load(); n != size+200 {
		t.Errorf("counted %d bytes of %d", n, size+200)
	}
	if n := x.rep.FilesDone.Load(); n != 41 {
		t.Errorf("counted %d files", n)
	}
	var whole int64
	p.mu.Lock()
	for _, n := range p.got {
		whole += n
	}
	p.mu.Unlock()
	if whole != size+200 {
		t.Errorf("%d bytes arrived of %d", whole, size+200)
	}
	return x
}

func (x *trial) was(over string) bool { _, ok := x.overs.Load(over); return ok }

func TestPlugInWhileSending(t *testing.T) {
	x := try(t, 480<<20, false, func(x *trial) { x.cable.set(true) })
	t.Logf("%d MB over Wi-Fi, %d MB over the cable", x.wifi.bytes.Load()>>20, x.cable.bytes.Load()>>20)
	if w, c := x.wifi.bytes.Load(), x.cable.bytes.Load(); w < 64<<20 || c < 64<<20 {
		t.Errorf("%d MB over Wi-Fi and %d MB over the cable", w>>20, c>>20)
	}
	if !x.was("both") {
		t.Error("did not say that both are in use")
	}
}

func TestUnplugWhileSending(t *testing.T) {
	x := try(t, 480<<20, false, func(x *trial) {
		x.cable.set(true)
		for x.cable.bytes.Load() < 24<<20 {
			time.Sleep(5 * time.Millisecond)
		}
		x.cable.set(false)
	})
	if !x.was("both") {
		t.Error("the cable was not used")
	}
}

func TestWifiGoneWhileOnCable(t *testing.T) {
	x := try(t, 480<<20, false, func(x *trial) {
		x.cable.set(true)
		for x.cable.bytes.Load() < 8<<20 {
			time.Sleep(5 * time.Millisecond)
		}
		x.wifi.set(false)
	})
	if !x.was("usb") {
		t.Error("did not say that only the cable is in use")
	}
}

func TestBothGoneAndBack(t *testing.T) {
	try(t, 320<<20, false, func(x *trial) {
		x.cable.set(true)
		for x.cable.bytes.Load() < 8<<20 {
			time.Sleep(5 * time.Millisecond)
		}
		x.wifi.set(false)
		time.Sleep(200 * time.Millisecond)
		x.cable.set(false)
		time.Sleep(1500 * time.Millisecond)
		x.cable.set(true)
	})
}

// Another phone on the cable gets no files, and not the secret either.
func TestAnotherPhoneOnCable(t *testing.T) {
	x := try(t, 160<<20, true, func(x *trial) { x.cable.set(true) })
	if n := x.cable.bytes.Load(); n == 0 || n > 4096 {
		t.Errorf("%d bytes went to another phone", n)
	}
	if x.was("both") {
		t.Error("used another phone")
	}
}

func TestLeavesDisconnectedPhoneAlone(t *testing.T) {
	x := try(t, 160<<20, false, func(x *trial) { x.cable.set(true) }, "PHONE1")
	if n := x.cable.bytes.Load(); n != 0 {
		t.Errorf("%d bytes went over the cable", n)
	}
}
