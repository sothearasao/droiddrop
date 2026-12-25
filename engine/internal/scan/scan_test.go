package scan

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"droiddrop/internal/event"
)

func folder(t *testing.T, files int) []Root {
	dir := t.TempDir()
	for i := range files {
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprint(i)), make([]byte, 10), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return []Root{{dir, "x"}}
}

// The total must be known early, however slowly the files are sent.
func TestTotalDoesNotWaitForSending(t *testing.T) {
	rep, n := event.New(io.Discard, true), 0
	err := Walk(context.Background(), folder(t, 500), rep, func(Entry) error {
		if n++; n > 1 {
			return nil
		}
		for end := time.Now().Add(5 * time.Second); rep.Scanning.Load(); time.Sleep(time.Millisecond) {
			if time.Now().After(end) {
				return errors.New("still counting while the first file is being sent")
			}
		}
		if f, b := rep.FilesFound.Load(), rep.BytesFound.Load(); f != 500 || b != 5000 {
			return fmt.Errorf("found %d files, %d bytes", f, b)
		}
		return nil
	})
	if err != nil || n != 500 {
		t.Fatal(n, err)
	}
}

func TestWalkStops(t *testing.T) {
	want := errors.New("unplugged")
	if err := Walk(context.Background(), folder(t, 50), event.New(io.Discard, true), func(Entry) error { return want }); err != want {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	if err := Walk(ctx, folder(t, 50), event.New(io.Discard, true), func(Entry) error { cancel(); return nil }); err != context.Canceled {
		t.Fatal(err)
	}
}
