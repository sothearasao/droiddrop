package usb

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"droiddrop/internal/adb"
	"droiddrop/internal/event"
	"droiddrop/internal/scan"
)

// The test program doubles as an adb that takes data at once and passes it on
// slowly, as the real one does.
func TestMain(m *testing.M) {
	mode := os.Getenv("FAKE_ADB")
	if mode == "" {
		os.Exit(m.Run())
	}
	var took atomic.Int64
	var all atomic.Bool
	go func() {
		n, buf := 0, make([]byte, 1<<20)
		for err := error(nil); err == nil; {
			n, err = os.Stdin.Read(buf)
			took.Add(int64(n))
			os.WriteFile(os.Getenv("FAKE_TOOK"), []byte(fmt.Sprint(took.Load())), 0o600)
		}
		all.Store(true)
	}()
	if mode == "blind" {
		fmt.Println("NO")
	}
	for passed, end := int64(0), false; !end; {
		time.Sleep(10 * time.Millisecond)
		end = all.Load() && passed == took.Load()
		passed = min(passed+2<<20, took.Load())
		if mode == "cut" && passed > 20<<20 {
			os.Exit(1)
		}
		if mode != "blind" {
			fmt.Println("AT", passed)
		}
	}
	fmt.Println("END 0")
	os.Exit(0)
}

func send(t *testing.T, mode string, during func(took, shown int64)) (*event.Reporter, error) {
	dir := t.TempDir()
	big, note := filepath.Join(dir, "big"), filepath.Join(dir, "took")
	if err := os.WriteFile(big, make([]byte, size), 0o600); err != nil {
		t.Fatal(err)
	}
	direct := adb.Direct // Windows talks to the adb server itself, which would pass by the fake one
	adb.Direct = false
	t.Cleanup(func() { adb.Direct = direct })
	t.Setenv("FAKE_ADB", mode)
	t.Setenv("FAKE_TOOK", note)
	st, _ := os.Stat(big)
	rep := event.New(io.Discard, true)
	s := &Sender{Serial: "x", Rep: rep, Dest: "/x", adb: os.Args[0]}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, _, err := s.tarOnce(ctx, rep.Stream(), []scan.Entry{{Local: big, Rel: "big", Size: size, MTime: st.ModTime().Unix()}})
		done <- err
	}()
	for {
		select {
		case err := <-done:
			return rep, err
		case <-time.After(20 * time.Millisecond):
			var took int64
			b, _ := os.ReadFile(note)
			fmt.Sscan(string(b), &took)
			during(took, rep.BytesDone.Load())
		}
	}
}

const size = 150 << 20

func TestProgressIsWhatThePhoneHas(t *testing.T) {
	start, most := time.Now(), int64(0)
	rep, err := send(t, "slow", func(took, shown int64) {
		if arrived := int64(time.Since(start)/(10*time.Millisecond)+1) * 2 << 20; shown > arrived {
			t.Errorf("says %d MB arrived, at most %d MB can have", shown>>20, arrived>>20)
		}
		most = max(most, took-shown)
	})
	if err != nil || rep.BytesDone.Load() != size {
		t.Fatal(err, rep.BytesDone.Load())
	}
	if most > ahead+20<<20 {
		t.Errorf("adb was left holding %d MB", most>>20)
	}
}

func TestPhoneThatCannotTell(t *testing.T) {
	if rep, err := send(t, "blind", func(int64, int64) {}); err != nil || rep.BytesDone.Load() != size {
		t.Fatal(err, rep.BytesDone.Load())
	}
}

func TestCutOffCountsForNothing(t *testing.T) {
	rep, err := send(t, "cut", func(int64, int64) {})
	if err == nil || rep.BytesDone.Load() != 0 {
		t.Fatal(err, rep.BytesDone.Load())
	}
}

func TestUntarQuotes(t *testing.T) {
	if s := untar("/sdcard/it's"); !strings.Contains(s, quote("/sdcard/it's")) {
		t.Fatal(s)
	}
}

// Files count one by one as the phone gets them, not all at the end.
func TestFilesCountAsTheyArrive(t *testing.T) {
	rep := event.New(io.Discard, true)
	stream := rep.Stream()
	r := newReceived(rep, stream)
	for _, name := range []string{"a", "b"} {
		r.Write(make([]byte, 512))
		r.begin(name, 1000)
		r.Write(make([]byte, 1024))
	}
	r.begin("empty", 0)
	say := func(at string) { r.closed = false; r.follow(strings.NewReader(at + "\n")) }
	for _, c := range []struct {
		at           string
		files, bytes int64
	}{{"AT 100", 0, 0}, {"AT 612", 0, 100}, {"AT 1600", 1, 1000}, {"AT 2148", 1, 1100}, {"AT 9999", 3, 2000}} {
		say(c.at)
		if f, b := rep.FilesDone.Load(), rep.BytesDone.Load(); f != c.files || b != c.bytes {
			t.Errorf("%s: %d files, %d bytes", c.at, f, b)
		}
	}
	r.settle(2, 1500)
	if f, b := rep.FilesDone.Load(), rep.BytesDone.Load(); f != 2 || b != 1500 {
		t.Errorf("settled at %d files, %d bytes", f, b)
	}
}

func TestReportsAreNotErrors(t *testing.T) {
	var last int64
	r := reading{read: func(n int64) { last = n }}
	for _, b := range []string{"AT 1", "2\nsha256sum: x: No such file\nNO\nAT 30\n", "half"} {
		io.WriteString(&r, b)
	}
	if last != 30 || r.String() != "sha256sum: x: No such file\nhalf" {
		t.Fatal(last, r.String())
	}
}
