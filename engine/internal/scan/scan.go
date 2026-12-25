// Package scan walks the chosen files and folders and streams what it finds.
package scan

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"

	"droiddrop/internal/event"
	"droiddrop/internal/host"
)

// Entry is a file, or an empty folder, to send.
type Entry struct {
	Local string // path on this computer
	Rel   string // slash-separated path on the phone, below the destination
	Size  int64
	MTime int64 // unix seconds
	Dir   bool  // an empty folder
}

// Root is one chosen file or folder and its name on the phone. An empty name
// puts the contents of a folder straight into the destination.
type Root struct{ Local, Name string }

// Roots settles the name each input gets on the phone.
func Roots(inputs []string, onErr func(string, error)) ([]Root, error) {
	used := map[string]bool{}
	var out []Root
	for _, in := range inputs {
		abs, err := filepath.Abs(in)
		if err != nil {
			return nil, err
		}
		if real, err := filepath.EvalSymlinks(abs); err == nil {
			abs = real // the user named this one directly, so follow it
		}
		if _, err := os.Lstat(abs); err != nil {
			onErr(in, err)
			continue
		}
		out = append(out, Root{abs, uniqueName(phoneName(base(abs)), used)})
	}
	return out, nil
}

// base is the last part of a path. A whole Windows drive is called "C".
func base(p string) string {
	if v := filepath.VolumeName(p); v != "" && len(p) <= len(v)+1 {
		return strings.Trim(v, `:\`)
	}
	return filepath.Base(p)
}

// Merge handles sending a folder to a destination of the same name, such as
// Trip to Pictures/Trip. That means "fill that folder", not Pictures/Trip/Trip.
func Merge(roots []Root, dest string) bool {
	if len(roots) != 1 || dest == "" || !strings.EqualFold(roots[0].Name, path.Base(dest)) {
		return false
	}
	if st, err := os.Stat(roots[0].Local); err != nil || !st.IsDir() {
		return false
	}
	roots[0].Name = ""
	return true
}

// Walk calls emit for each file under the roots. Files it cannot read are
// reported and the walk carries on. Symlinks and special files are reported
// too, so nothing is left out silently.
//
// It looks ahead without waiting for emit, which is as slow as the transfer:
// otherwise the total would only ever be a little more than what has been sent.
func Walk(ctx context.Context, roots []Root, rep *event.Reporter, emit func(Entry) error) error {
	ctx, cancel := context.WithCancel(ctx)
	var mu sync.Mutex
	var queue []Entry
	var walkErr error
	more, done := make(chan struct{}, 1), make(chan struct{})
	go func() {
		defer close(done)
		defer rep.Scanning.Store(false)
		for _, r := range roots {
			walkErr = walk(ctx, r.Local, r.Name, func(e Entry) error {
				rep.FilesFound.Add(1)
				rep.BytesFound.Add(e.Size)
				mu.Lock()
				queue = append(queue, e)
				mu.Unlock()
				select {
				case more <- struct{}{}:
				default:
				}
				return nil
			}, rep.FileError)
			if walkErr != nil {
				return
			}
		}
	}()
	defer func() { cancel(); <-done }()

	for last := false; ; {
		mu.Lock()
		found := queue
		queue = nil
		mu.Unlock()
		for _, e := range found {
			if err := ctx.Err(); err != nil {
				return err
			}
			if err := emit(e); err != nil {
				return err
			}
		}
		if last {
			return walkErr
		}
		select {
		case <-more:
		case <-done:
			last = true // once more, for what came in just before the end
		}
	}
}

func walk(ctx context.Context, abs, root string, emit func(Entry) error, onErr func(string, error)) error {
	return filepath.WalkDir(abs, func(p string, d fs.DirEntry, err error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			onErr(p, err)
			if d != nil && d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		sub, err := filepath.Rel(abs, p)
		if err != nil {
			return err
		}
		rel := path.Join(root, phoneName(filepath.ToSlash(sub)))
		if d.IsDir() {
			// Only empty folders need sending: files create their own parents.
			if f, err := os.Open(p); err == nil {
				_, rerr := f.Readdirnames(1)
				f.Close()
				if rerr != nil && rel != "." {
					return emit(Entry{Local: p, Rel: rel, Dir: true})
				}
			}
			return nil
		}
		if host.Clutter(d.Name()) {
			return nil
		}
		if d.Type()&fs.ModeSymlink != 0 {
			onErr(p, errors.New("symbolic link, not sent"))
			return nil
		}
		if !d.Type().IsRegular() {
			onErr(p, errors.New("not a regular file, not sent"))
			return nil
		}
		info, err := d.Info()
		if err != nil {
			onErr(p, err)
			return nil
		}
		return emit(Entry{Local: p, Rel: rel, Size: info.Size(), MTime: info.ModTime().Unix()})
	})
}

// Android refuses these characters in shared storage. Each becomes its wide
// form, which looks the same and keeps two different names different.
var wide = strings.NewReplacer(`"`, "＂", "*", "＊", ":", "：", "<", "＜", ">", "＞", "?", "？", `\`, "＼", "|", "｜")

func phoneName(s string) string {
	return strings.Map(func(r rune) rune {
		if r < 0x20 {
			return 0x2400 + r // a visible symbol for the control character
		}
		return r
	}, wide.Replace(s))
}

// uniqueName keeps two inputs with the same name, such as a/photos and
// b/photos, from being merged on the phone.
func uniqueName(name string, used map[string]bool) string {
	if name == "/" || name == "." {
		name = "root"
	}
	ext := path.Ext(name)
	stem := strings.TrimSuffix(name, ext)
	if stem == "" {
		stem, ext = name, ""
	}
	out := name
	// The phone's shared storage ignores case, so compare without it.
	for i := 2; used[strings.ToLower(out)]; i++ {
		out = fmt.Sprintf("%s (%d)%s", stem, i, ext)
	}
	used[strings.ToLower(out)] = true
	return out
}
