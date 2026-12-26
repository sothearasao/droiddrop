package wifi

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"slices"
	"sync"
	"sync/atomic"

	"droiddrop/internal/event"
	"droiddrop/internal/local"
)

// Entry is one line in a file browser.
type Entry struct {
	Name  string `json:"name"`
	Dir   bool   `json:"dir"`
	Size  int64  `json:"size"`
	MTime int64  `json:"mtime"`
}

const pullVersion = 4

var errOldForFiles = errors.New("this needs DroidDrop 0.7.0 or later on the phone; please update the Android app")

// List shows a folder in the phone's shared storage.
func List(ctx context.Context, p Paired, dir string) (list []Entry, free, total int64, err error) {
	c, hello, err := open(ctx, p.Host, p, "")
	if err != nil {
		return nil, 0, 0, Explain(ctx, p, err)
	}
	defer c.close()
	if hello.Version < pullVersion {
		return nil, 0, 0, errOldForFiles
	}
	r, err := c.call(map[string]any{"type": "ls", "path": dir})
	return r.Entries, max(r.Free, hello.Free), r.Total, err // older apps know only what is free
}

// Puller fetches files from the phone.
type Puller struct {
	Phone   Paired
	Streams int
	To      *local.Folder
	Rep     *event.Reporter
	Saved   func(path string) // called for each file kept
}

// Get fetches files and folders by their paths on the phone.
func (p *Puller) Get(ctx context.Context, paths []string) error {
	var files []local.File
	c, hello, err := open(ctx, p.Phone.Host, p.Phone, "")
	if err != nil {
		return Explain(ctx, p.Phone, err)
	}
	defer c.close()
	if hello.Version < pullVersion {
		return errOldForFiles
	}
	defer context.AfterFunc(ctx, c.close)()
	for _, path := range paths {
		if err := c.send(map[string]any{"type": "tree", "path": path}); err != nil {
			return err
		}
		if err := c.w.Flush(); err != nil {
			return err
		}
		for more := true; more; {
			r, err := c.recv()
			var no refused
			if errors.As(err, &no) {
				p.Rep.FileError(path, err)
				break
			}
			if err != nil {
				return err
			}
			for _, f := range r.Offers {
				f.From = join(parent(path), f.Path)
				files = append(files, f)
			}
			more = r.More
		}
	}
	return p.Fetch(ctx, files)
}

func parent(p string) string {
	for i := len(p) - 1; i >= 0; i-- {
		if p[i] == '/' {
			return p[:i]
		}
	}
	return ""
}

func join(dir, name string) string {
	if dir == "" {
		return name
	}
	return dir + "/" + name
}

type pullFile struct {
	local.File
	temp   *local.Temp
	once   sync.Once
	err    error // from creating the temporary file
	left   atomic.Int32
	failed atomic.Bool
	show   *event.File
}

type pullJob struct {
	f        *pullFile
	off, len int64
}

// Fetch gets the files over several connections, large ones in pieces.
func (p *Puller) Fetch(ctx context.Context, files []local.File) error {
	defer p.To.Clean()
	defer p.Rep.Scanning.Store(false)
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	jobs := make(chan pullJob, 256)
	var wg sync.WaitGroup
	workers := max(p.Streams, 1)
	if !slices.ContainsFunc(files, func(f local.File) bool { return f.Size > splitAbove }) {
		workers = min(workers, len(files)) // a single photo needs one connection
	}
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := p.worker(ctx, jobs); err != nil {
				cancel(err)
			}
		}()
	}
	all := make([]*pullFile, 0, len(files))
	for _, f := range files {
		p.Rep.FilesFound.Add(1)
		p.Rep.BytesFound.Add(f.Size)
	}
	p.Rep.Scanning.Store(false)
feed:
	for _, f := range files {
		if p.To.Has(f) {
			p.Rep.FilesSkipped.Add(1)
			p.Rep.BytesSkipped.Add(f.Size)
			continue
		}
		pf := &pullFile{File: f, show: event.NewFile(f.Path, f.Size)}
		all = append(all, pf)
		var parts []pullJob
		if f.Size <= splitAbove {
			parts = []pullJob{{pf, 0, f.Size}}
		} else {
			for off := int64(0); off < f.Size; off += chunkSize {
				parts = append(parts, pullJob{pf, off, min(chunkSize, f.Size-off)})
			}
		}
		pf.left.Store(int32(len(parts)))
		for _, j := range parts {
			select {
			case jobs <- j:
			case <-ctx.Done():
				break feed
			}
		}
	}
	close(jobs)
	wg.Wait()
	for _, f := range all { // whatever was not finished
		if f.temp != nil && f.left.Load() > 0 {
			f.temp.Discard()
		}
	}
	return context.Cause(ctx)
}

func (p *Puller) worker(ctx context.Context, jobs <-chan pullJob) error {
	var redo []pullJob
	stream := p.Rep.Stream()
	defer stream.Close()
	for try := 0; ; {
		c, _, err := open(ctx, p.Phone.Host, p.Phone, "")
		if err == nil {
			p.Rep.SetNote("")
			var n int
			var finished bool
			redo, n, finished, err = p.run(ctx, c, stream, redo, jobs)
			c.close()
			if finished {
				return nil
			}
			if n > 0 {
				try = 0
			}
		}
		if ctx.Err() != nil {
			return context.Cause(ctx)
		}
		var no refused
		if try++; try >= attempts || errors.As(err, &no) || errors.Is(err, errWrongDevice) {
			return fmt.Errorf("lost the connection to the phone: %w", err)
		}
		if try > 1 {
			p.Rep.SetNote("Lost the phone on Wi-Fi. Trying to connect again.")
		}
		if !sleep(ctx, try) {
			return context.Cause(ctx)
		}
	}
}

// run asks for several pieces ahead, so small files do not each cost a round trip.
func (p *Puller) run(ctx context.Context, c *conn, stream *event.Stream, redo []pullJob, jobs <-chan pullJob) (left []pullJob, n int, finished bool, err error) {
	defer context.AfterFunc(ctx, c.close)()
	inflight := make(chan pullJob, 64)
	var pending []pullJob // not asked for
	sendErr := make(chan error, 1)
	drained := false
	go func() {
		defer close(inflight)
		sendErr <- func() error {
			for {
				var j pullJob
				if len(redo) > 0 {
					j, redo = redo[0], redo[1:]
				} else {
					var ok bool
					select {
					case j, ok = <-jobs:
					default:
						if err := c.w.Flush(); err != nil {
							return err
						}
						select {
						case j, ok = <-jobs:
						case <-ctx.Done():
							return ctx.Err()
						}
					}
					if !ok {
						drained = true
						return c.w.Flush()
					}
				}
				req := map[string]any{"type": "get", "path": j.f.From, "size": j.f.Size, "offset": j.off, "length": j.len}
				if j.f.ID != "" {
					req = map[string]any{"type": "take", "id": j.f.ID, "offset": j.off, "length": j.len}
				}
				if err := c.send(req); err != nil {
					pending = append(pending, j)
					return err
				}
				select {
				case inflight <- j:
				default:
					err := c.w.Flush()
					inflight <- j
					if err != nil {
						return err
					}
				}
			}
		}()
	}()

	buf := make([]byte, 1<<20)
	var rerr error
	for j := range inflight {
		if rerr == nil {
			stream.Show(j.f.show)
			if rerr = p.receive(c, j, buf); rerr == nil {
				n++
				continue
			}
			c.close()
		}
		left = append(left, j)
	}
	serr := <-sendErr
	left = append(append(left, pending...), redo...)
	if rerr == nil && serr == nil {
		return left, n, drained, nil
	}
	return left, n, drained && len(left) == 0, errors.Join(rerr, serr)
}

// receive reads one piece. An error means the connection is broken; problems
// with the file itself are reported and do not stop the rest.
func (p *Puller) receive(c *conn, j pullJob, buf []byte) error {
	_, err := c.recv()
	var no refused
	if errors.As(err, &no) {
		p.finish(j, err)
		return nil
	}
	if err != nil {
		return err
	}
	f := j.f
	f.once.Do(func() { f.temp, f.err = p.To.Create(f.File) })
	problem := f.err
	h := sha256.New()
	var got int64
	for got < j.len {
		n, err := c.r.Read(buf[:min(int64(len(buf)), j.len-got)])
		if n > 0 {
			h.Write(buf[:n])
			if problem == nil {
				_, problem = f.temp.WriteAt(buf[:n], j.off+got)
			}
			got += int64(n)
			p.count(j.f, int64(n))
		}
		if err != nil && got < j.len {
			p.count(j.f, -got)
			return err
		}
	}
	sum := make([]byte, 32)
	if _, err := io.ReadFull(c.r, sum); err != nil {
		p.count(j.f, -got)
		return err
	}
	if problem == nil && string(sum) != string(h.Sum(nil)) {
		problem = errors.New("could not be read on the phone, or changed while it was being sent")
	}
	if problem != nil {
		p.count(j.f, -got)
	}
	p.finish(j, problem)
	return nil
}

func (p *Puller) count(f *pullFile, n int64) {
	p.Rep.BytesDone.Add(n)
	f.show.Add(n)
}

func (p *Puller) finish(j pullJob, err error) {
	f := j.f
	if err != nil && !f.failed.Swap(true) {
		p.Rep.FileError(f.Path, err)
	}
	if f.left.Add(-1) > 0 {
		return
	}
	if f.failed.Load() {
		if f.temp != nil {
			f.temp.Discard()
		}
		return
	}
	path, err := f.temp.Keep()
	if err != nil {
		p.Rep.FileError(f.Path, err)
		return
	}
	p.Rep.FilesDone.Add(1)
	if p.Saved != nil {
		p.Saved(path)
	}
}
