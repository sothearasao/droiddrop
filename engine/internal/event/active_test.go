package event

import (
	"io"
	"testing"
	"time"
)

func TestActive(t *testing.T) {
	r := New(io.Discard, true)
	a, b, c := r.Stream(), r.Stream(), r.Stream()
	big, small := NewFile("x/big", 100), NewFile("small", 5)
	a.Show(big)
	b.Show(big)
	c.Show(small)
	big.Add(40)
	small.Add(9)
	files, streams := r.active()
	if streams != 3 || len(files) != 2 || files[0] != (Active{"x/big", 100, 40}) || files[1] != (Active{"small", 5, 5}) {
		t.Fatal(files, streams)
	}
	c.Close()
	if files, streams = r.active(); streams != 2 || len(files) != 1 {
		t.Fatal(files, streams)
	}
}

func TestPaceIsSteady(t *testing.T) {
	r, now := New(io.Discard, true), time.Now()
	for i := range 60 { // 8 MB every second, seen four times a second
		v := r.pace(now.Add(time.Duration(i)*250*time.Millisecond), "send", int64(i/4)*8e6)
		if i > 20 && (v < 5.9e6 || v > 10.1e6) {
			t.Errorf("%d: %.1f MB/s", i, v/1e6)
		}
	}
	if v := r.pace(now.Add(16*time.Second), "verify", 0); v != 0 {
		t.Error("the speed of sending was carried over to checking")
	}
}
