// Package verify compares file contents on this computer and the phone, and sends
// files again when they differ.
package verify

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"sync"

	"droiddrop/internal/event"
	"droiddrop/internal/scan"
)

const (
	repairs    = 2 // times a file is sent again before giving up
	batchBytes = 64 << 20
	batchFiles = 500
)

// Item is a file that should now be on the phone.
type Item struct {
	scan.Entry
	Had int64 // bytes that were already there, and so were not sent

	sent bool
	show *event.File
}

// Skipped reports whether the whole file was already there.
func (i Item) Skipped() bool { return !i.sent }

// Sent makes an Item for a file that was sent, of which had bytes were there before.
func Sent(e scan.Entry, had int64) Item { return Item{Entry: e, Had: had, sent: true} }

// Piece is a part of a file that is hashed at once.
type Piece struct {
	*Item
	Off, Len int64
}

type Phone struct {
	// PieceSize splits large files, if above zero.
	PieceSize int64
	// Hash returns the SHA-256 of each piece on the phone, in hex, or "" if
	// the file is missing or has another size. It may call read with the bytes
	// the phone has gone through so far.
	Hash func(ctx context.Context, worker int, p []Piece, read func(int64)) ([]string, error)
	// Resend sends files even though they seem to be there. It reports files
	// that fail and returns those that were sent.
	Resend func(ctx context.Context, e []scan.Entry) ([]scan.Entry, error)
}

// Run checks all items and repairs the ones that differ.
func Run(ctx context.Context, rep *event.Reporter, workers int, items []Item, ph Phone) error {
	for round := 0; ; round++ {
		bad, err := check(ctx, rep, workers, items, ph)
		if err != nil {
			return fmt.Errorf("checking file contents: %w", err)
		}
		if len(bad) == 0 {
			return nil
		}
		// These no longer count as sent or already there.
		again := make([]scan.Entry, len(bad))
		for i, b := range bad {
			again[i] = b.Entry
			if b.Skipped() {
				rep.FilesSkipped.Add(-1)
			} else {
				rep.FilesDone.Add(-1)
			}
			rep.BytesSkipped.Add(-b.Had)
			rep.BytesDone.Add(b.Had - b.Size)
		}
		if round == repairs {
			for _, b := range bad {
				rep.FileError(b.Local, errors.New("still missing or different on the phone after sending again"))
			}
			return nil
		}
		rep.SetPhase("repair")
		sent, err := ph.Resend(ctx, again)
		if err != nil {
			return err
		}
		rep.FilesRepaired.Add(int64(len(sent)))
		items = nil
		for _, e := range sent {
			items = append(items, Sent(e, 0))
		}
	}
}

func check(ctx context.Context, rep *event.Reporter, workers int, items []Item, ph Phone) ([]Item, error) {
	rep.FilesChecked.Store(0)
	rep.BytesChecked.Store(0)
	var total int64
	for i := range items {
		total += items[i].Size
		items[i].show = event.NewFile(items[i].Rel, items[i].Size)
	}
	rep.FilesToCheck.Store(int64(len(items)))
	rep.BytesToCheck.Store(total)
	rep.SetPhase("verify")

	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	batches := make(chan []Piece)
	var mu sync.Mutex
	differs := map[*Item]bool{}
	failed := map[*Item]error{}

	var wg sync.WaitGroup
	for w := range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			buf := make([]byte, 1<<20)
			stream := rep.Stream()
			defer stream.Close()
			for b := range batches {
				var remote []string
				var rerr error
				both := &progress{rep: rep, file: b[0].show, most: b[0].Len, single: len(b) == 1}
				done := make(chan struct{})
				go func() { // both sides read at the same time
					defer close(done)
					remote, rerr = ph.Hash(ctx, w, b, both.phone)
				}()
				local := make([]string, len(b))
				lerrs := make([]error, len(b))
				for i, p := range b {
					stream.Show(p.show)
					local[i], lerrs[i] = hashLocal(ctx, p, buf, both.computer)
				}
				<-done
				if rerr != nil {
					cancel(rerr)
					return
				}
				if len(remote) != len(b) {
					cancel(errors.New("the phone sent an invalid reply"))
					return
				}
				both.end()
				mu.Lock()
				for i, p := range b {
					if lerrs[i] != nil {
						failed[p.Item] = lerrs[i]
					} else if local[i] != remote[i] {
						differs[p.Item] = true
					}
					rep.BytesChecked.Add(p.Len)
					p.show.Add(p.Len)
					if p.Off+p.Len == p.Size {
						rep.FilesChecked.Add(1)
					}
				}
				mu.Unlock()
			}
		}()
	}

	var batch []Piece
	var size int64
	push := func() {
		if len(batch) > 0 {
			select {
			case batches <- batch:
			case <-ctx.Done():
			}
			batch, size = nil, 0
		}
	}
	for i := range items {
		it := &items[i]
		for off := int64(0); ; {
			n := it.Size - off
			if ph.PieceSize > 0 {
				n = min(n, ph.PieceSize)
			}
			if size+n > batchBytes || len(batch) == batchFiles {
				push()
			}
			batch = append(batch, Piece{it, off, n})
			size += n
			if off += n; off >= it.Size {
				break
			}
		}
		if ctx.Err() != nil {
			break
		}
	}
	push()
	close(batches)
	wg.Wait()
	if err := context.Cause(ctx); err != nil {
		return nil, err
	}

	var bad []Item
	for i := range items {
		it := &items[i]
		if err := failed[it]; err != nil {
			if it.Skipped() {
				rep.FilesSkipped.Add(-1)
			} else {
				rep.FilesDone.Add(-1)
			}
			rep.FileError(it.Local, err)
		} else if differs[it] {
			bad = append(bad, *it)
		}
	}
	return bad, nil
}

// progress follows one large piece. It is as far as the slower side.
type progress struct {
	rep    *event.Reporter
	file   *event.File
	most   int64
	single bool

	mu                 sync.Mutex
	here, there, sofar int64
}

func (p *progress) phone(n int64)    { p.set(&p.there, n) }
func (p *progress) computer(n int64) { p.set(&p.here, n) }

func (p *progress) set(side *int64, n int64) {
	if !p.single {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	*side = min(n, p.most)
	if n := min(p.here, p.there); n > p.sofar {
		p.add(n - p.sofar)
	}
}

func (p *progress) add(n int64) {
	p.sofar += n
	p.rep.BytesChecked.Add(n)
	p.file.Add(n)
}

// end takes back what was counted: the caller counts whole pieces.
func (p *progress) end() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.single = false
	p.add(-p.sofar)
}

func hashLocal(ctx context.Context, p Piece, buf []byte, read func(int64)) (string, error) {
	f, err := os.Open(p.Local)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	r := io.NewSectionReader(f, p.Off, p.Len)
	var at int64
	for {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		n, err := r.Read(buf)
		h.Write(buf[:n])
		at += int64(n)
		read(at)
		if err == io.EOF {
			break
		}
		if err != nil {
			return "", err
		}
	}
	if st, err := f.Stat(); err != nil || st.Size() != p.Size || st.ModTime().Unix() != p.MTime {
		return "", errors.New("changed on this computer during the transfer; send it again")
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
