package verify

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
	"path/filepath"
	"testing"

	"droiddrop/internal/event"
	"droiddrop/internal/scan"
)

// One large file must not sit at 0 % until it is done, nor run ahead of the phone.
func TestCheckingOneLargeFileShowsProgress(t *testing.T) {
	const size = 80 << 20
	name := filepath.Join(t.TempDir(), "big")
	os.WriteFile(name, make([]byte, size), 0o600)
	st, _ := os.Stat(name)
	sum := sha256.Sum256(make([]byte, size))
	rep := event.New(io.Discard, true)
	err := Run(context.Background(), rep, 2, []Item{Sent(scan.Entry{Local: name, Rel: "big", Size: size, MTime: st.ModTime().Unix()}, 0)}, Phone{
		Hash: func(_ context.Context, _ int, p []Piece, read func(int64)) ([]string, error) {
			for at := int64(0); at <= size; at += size / 8 {
				read(at)
				if n := rep.BytesChecked.Load(); n > at {
					t.Errorf("checked %d when the phone was at %d", n, at)

				}
			}
			return []string{hex.EncodeToString(sum[:])}, nil
		},
	})
	if err != nil || rep.BytesChecked.Load() != size || rep.FilesChecked.Load() != 1 {
		t.Fatal(err, rep.BytesChecked.Load(), rep.FilesChecked.Load())
	}
}
