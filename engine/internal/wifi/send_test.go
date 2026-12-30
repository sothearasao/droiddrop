package wifi

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"droiddrop/internal/event"
)

// slowPhone behaves like the app up to 0.10.4: it holds back its answers for as
// long as more is coming in, and it takes data slowly.
type slowPhone struct {
	Paired
	sessions, bytes atomic.Int64
	mu              sync.Mutex
	got             map[string]int64 // what arrived whole, by path and offset
}

func startSlowPhone(t *testing.T, perSecond int) *slowPhone {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.CreateCertificate(rand.Reader, &x509.Certificate{SerialNumber: big.NewInt(1)}, &x509.Certificate{SerialNumber: big.NewInt(1)}, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	l, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{cert}, PrivateKey: key}}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	id := sha256.Sum256(cert)
	p := &slowPhone{Paired: Paired{ID: hex.EncodeToString(id[:]), Name: "Slow", Host: l.Addr().String(), Token: "t"}, got: map[string]int64{}}
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go p.serve(c, perSecond)
		}
	}()
	return p
}

func (p *slowPhone) serve(c net.Conn, perSecond int) {
	defer c.Close()
	in := bufio.NewReaderSize(c, 256<<10)
	var held []byte
	answer := func(v any) {
		b, _ := json.Marshal(v)
		held = binary.BigEndian.AppendUint32(held, uint32(len(b)))
		held = append(held, b...)
	}
	for {
		// More is on its way if any arrives very soon.
		if len(held) > 0 {
			c.SetReadDeadline(time.Now().Add(30 * time.Millisecond))
			_, err := in.Peek(1)
			c.SetReadDeadline(time.Time{})
			if err != nil {
				c.Write(held)
				held = nil
			}
		}
		var n [4]byte
		if _, err := io.ReadFull(in, n[:]); err != nil {
			return
		}
		b := make([]byte, binary.BigEndian.Uint32(n[:]))
		if _, err := io.ReadFull(in, b); err != nil {
			return
		}
		var m struct {
			Type   string
			Length int64
			Path   string
			Offset int64
			Files  []any
		}
		json.Unmarshal(b, &m)
		switch m.Type {
		case "session":
			p.sessions.Add(1)
			answer(map[string]any{"ok": true, "free": int64(1) << 50, "version": 2})
			c.Write(held)
			held = nil
		case "check":
			files := make([]map[string]any, len(m.Files))
			for i := range files {
				files[i] = map[string]any{"state": "new"}
			}
			answer(map[string]any{"ok": true, "files": files})
		case "file":
			buf := make([]byte, 64<<10)
			for left := m.Length + sha256.Size; left > 0; {
				k, err := in.Read(buf[:min(left, int64(len(buf)))])
				if err != nil {
					return
				}
				left -= int64(k)
				p.bytes.Add(int64(k))
				time.Sleep(time.Duration(k) * time.Second / time.Duration(perSecond))
			}
			p.mu.Lock()
			p.got[fmt.Sprint(m.Path, " ", m.Offset)] = m.Length
			p.mu.Unlock()
			answer(map[string]any{"ok": true})
		}
	}
}

// One large file keeps data coming for longer than a connection may stay silent.
func TestLargeFileToSlowPhone(t *testing.T) {
	oldTimeout, oldPause := ioTimeout, pauseEvery
	ioTimeout, pauseEvery = 1500*time.Millisecond, 700*time.Millisecond
	defer func() { ioTimeout, pauseEvery = oldTimeout, oldPause }()
	t.Setenv("DROIDDROP_HOME", t.TempDir())

	const size = 160 << 20
	name := filepath.Join(t.TempDir(), "big.bin")
	if err := os.WriteFile(name, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(name, size); err != nil {
		t.Fatal(err)
	}
	p := startSlowPhone(t, 40<<20) // about 4 s, far beyond the timeout
	var mu sync.Mutex
	var most, back int64
	rep := event.NewJob(func(any) {}, "test")
	stop := make(chan struct{})
	go func() {
		for {
			select {
			case <-stop:
				return
			case <-time.After(20 * time.Millisecond):
			}
			mu.Lock()
			now := rep.BytesDone.Load()
			most = max(most, now)
			back = max(back, most-now)
			mu.Unlock()
		}
	}()
	s := &Sender{Phone: p.Paired, Addr: p.Host, Streams: 1, Rep: rep}
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	err := s.Send(ctx, []string{name})
	close(stop)
	if err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if n := p.sessions.Load(); n != 2 { // one to ask, one to send
		t.Errorf("connected %d times; the connection was given up while data was moving", n)
	}
	if sent := p.bytes.Load(); sent > size+(1<<20) {
		t.Errorf("sent %d MB for a file of %d MB", sent>>20, size>>20)
	}
	if back > 0 {
		t.Errorf("progress went back by %d MB", back>>20)
	}
}
