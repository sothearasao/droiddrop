// Package local saves fetched files on this computer.
package local

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"droiddrop/internal/host"
)

const partial = ".droiddrop-partial"

// File is a file to fetch. Path is relative, with slashes.
type File struct {
	Path  string `json:"path"`
	Size  int64  `json:"size"`
	MTime int64  `json:"mtime"`
	ID    string `json:"id,omitempty"` // set for files the phone offered
	From  string `json:"-"`            // where it is on the phone
}

// Folder is where fetched files go.
type Folder struct {
	Dir string
	mu  sync.Mutex // one name is chosen at a time
}

// Path checks a path that came from the phone, which must stay inside Dir.
func (d *Folder) Path(rel string) (string, error) {
	parts := strings.Split(rel, "/")
	for i, part := range parts {
		if part == "" || part == "." || part == ".." || part == partial || strings.ContainsRune(part, 0) {
			return "", errors.New("unsafe file name")
		}
		parts[i] = host.Name(part)
	}
	p := filepath.Join(parts...)
	if !filepath.IsLocal(p) {
		return "", errors.New("unsafe file name")
	}
	return filepath.Join(d.Dir, p), nil
}

// Has reports whether the file is already there, with the same size and date.
func (d *Folder) Has(f File) bool {
	p, err := d.Path(f.Path)
	if err != nil {
		return false
	}
	st, err := os.Lstat(p)
	return err == nil && st.Mode().IsRegular() && st.Size() == f.Size && near(st.ModTime().Unix(), f.MTime)
}

// Temp is a file being written. It shows up under its name only when whole.
type Temp struct {
	*os.File
	d *Folder
	f File
}

func (d *Folder) Create(f File) (*Temp, error) {
	if _, err := d.Path(f.Path); err != nil {
		return nil, err
	}
	dir := filepath.Join(d.Dir, partial)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	t, err := os.CreateTemp(dir, "get")
	if err != nil {
		return nil, err
	}
	return &Temp{t, d, f}, nil
}

func (t *Temp) Discard() {
	t.File.Close()
	os.Remove(t.Name())
}

// Keep puts the file in place and returns its path. It never replaces a
// different file: like Finder, it adds a number instead.
func (t *Temp) Keep() (string, error) {
	defer os.Remove(t.Name())
	if err := t.File.Close(); err != nil {
		return "", err
	}
	when := time.Unix(t.f.MTime, 0)
	if err := os.Chmod(t.Name(), 0o644); err != nil {
		return "", err
	}
	if err := os.Chtimes(t.Name(), when, when); err != nil {
		return "", err
	}
	p, err := t.d.Path(t.f.Path)
	if err != nil {
		return "", err
	}
	t.d.mu.Lock()
	defer t.d.mu.Unlock()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return "", err
	}
	ext := filepath.Ext(p)
	stem := strings.TrimSuffix(p, ext)
	for i := 1; i < 10000; i++ {
		if i > 1 {
			p = fmt.Sprintf("%s (%d)%s", stem, i, ext)
		}
		if err := os.Link(t.Name(), p); err == nil { // fails if the name is taken
			return p, nil
		} else if !os.IsExist(err) {
			// Some external drives have no links.
			if _, serr := os.Lstat(p); os.IsNotExist(serr) {
				return p, os.Rename(t.Name(), p)
			}
		}
	}
	return "", errors.New("too many files with this name")
}

// Clean removes the temporary folder if nothing is left in it.
func (d *Folder) Clean() { os.Remove(filepath.Join(d.Dir, partial)) }

func near(a, b int64) bool { return a-b >= -2 && a-b <= 2 }
