package event

import (
	"slices"
	"sync/atomic"
)

// File is one file on the move. Several streams may carry parts of it.
type File struct {
	path string
	size int64
	done atomic.Int64
}

func NewFile(path string, size int64) *File { return &File{path: path, size: size} }

// Add counts bytes of the file that arrived, or takes them back.
func (f *File) Add(n int64) { f.done.Add(n) }

// Active is a file being moved or checked right now.
type Active struct {
	Path string `json:"path"`
	Size int64  `json:"size"`
	Done int64  `json:"done"`
}

// Stream is one of the transfers that run at the same time. It keeps showing
// its last file until the next one, so that the list does not flicker.
type Stream struct {
	rep  *Reporter
	file atomic.Pointer[File]
}

func (r *Reporter) Stream() *Stream {
	s := &Stream{rep: r}
	r.streamsMu.Lock()
	r.streams = append(r.streams, s)
	r.streamsMu.Unlock()
	return s
}

func (s *Stream) Show(f *File) { s.file.Store(f) }

func (s *Stream) Close() {
	s.rep.streamsMu.Lock()
	defer s.rep.streamsMu.Unlock()
	s.rep.streams = slices.DeleteFunc(s.rep.streams, func(o *Stream) bool { return o == s })
}

// active lists the files on the move, each once, and how many streams are busy.
func (r *Reporter) active() (files []Active, streams int) {
	r.streamsMu.Lock()
	defer r.streamsMu.Unlock()
	seen := map[*File]bool{}
	for _, s := range r.streams {
		f := s.file.Load()
		if f == nil {
			continue
		}
		streams++
		if !seen[f] {
			seen[f] = true
			files = append(files, Active{f.path, f.size, min(max(f.done.Load(), 0), f.size)})
		}
	}
	return files, streams
}
