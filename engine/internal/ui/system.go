package ui

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"droiddrop/internal/adb"
	"droiddrop/internal/host"
)

// openWindow shows a page in a window of its own, without tabs or an address
// bar, if a browser that can do that is installed.
func openWindow(url, dataDir string) error {
	for _, b := range browsers() {
		p, err := exec.LookPath(b)
		if err != nil {
			continue
		}
		// Its own profile keeps other pages' extensions away from this one.
		cmd := exec.Command(p, "--app="+url, "--user-data-dir="+filepath.Join(dataDir, "window"),
			"--window-size=1120,740", "--no-first-run", "--no-default-browser-check", "--disable-extensions", "--class=DroidDrop")
		if cmd.Start() == nil {
			go cmd.Wait()
			return nil
		}
	}
	return openFile(url)
}

func browsers() []string {
	switch runtime.GOOS {
	case "windows":
		var out []string
		for _, root := range []string{os.Getenv("ProgramFiles(x86)"), os.Getenv("ProgramFiles"), os.Getenv("LOCALAPPDATA")} {
			for _, b := range []string{`Microsoft\Edge\Application\msedge.exe`, `Google\Chrome\Application\chrome.exe`} {
				if root != "" {
					out = append(out, filepath.Join(root, b))
				}
			}
		}
		return out
	case "darwin":
		return []string{"/Applications/Google Chrome.app/Contents/MacOS/Google Chrome"}
	}
	return []string{"google-chrome", "google-chrome-stable", "chromium", "chromium-browser", "microsoft-edge", "brave-browser", "vivaldi"}
}

// openFile opens a file, folder or page with the program that handles it.
func openFile(p string) error {
	switch runtime.GOOS {
	case "windows":
		return start("rundll32", "url.dll,FileProtocolHandler", p)
	case "darwin":
		return start("open", "--", p)
	}
	return start("xdg-open", p)
}

// reveal shows a file in its folder.
func reveal(p string) error {
	switch runtime.GOOS {
	case "windows":
		cmd := exec.Command("explorer")
		showFile(cmd, p)
		return cmd.Start()
	case "darwin":
		return start("open", "-R", "--", p)
	}
	return start("xdg-open", filepath.Dir(p))
}

func start(name string, args ...string) error {
	cmd := host.Quiet(exec.Command(name, args...))
	if err := cmd.Start(); err != nil {
		return err
	}
	go cmd.Wait()
	return nil
}

// drives lists disks other than the one with the home folder.
func drives() []host.Place {
	out := []host.Place{}
	if runtime.GOOS == "windows" {
		for c := 'A'; c <= 'Z'; c++ {
			p := string(c) + `:\`
			if _, err := os.Stat(p); err == nil {
				out = append(out, host.Place{Name: string(c) + ":", Path: p})
			}
		}
		return out
	}
	roots := []string{"/Volumes"}
	if runtime.GOOS == "linux" {
		user := filepath.Base(os.Getenv("HOME"))
		roots = []string{"/media/" + user, "/run/media/" + user, "/mnt"}
	}
	for _, r := range roots {
		list, _ := os.ReadDir(r)
		for _, d := range list {
			p := filepath.Join(r, d.Name())
			if st, err := os.Stat(p); err == nil && st.IsDir() && d.Type()&os.ModeSymlink == 0 {
				out = append(out, host.Place{Name: d.Name(), Path: p})
			}
		}
	}
	return out
}

type file struct {
	Name  string `json:"name"`
	Dir   bool   `json:"dir"`
	Size  int64  `json:"size"`
	MTime int64  `json:"mtime"`
}

type listing struct {
	Path   string       `json:"path"`
	Crumbs []host.Place `json:"crumbs"`
	Files  []file       `json:"files"`
	Free   int64        `json:"free"`
	Total  int64        `json:"total"`
}

func list(dir string) (*listing, error) {
	if !filepath.IsAbs(dir) {
		return nil, errors.New("not a full path")
	}
	dir = filepath.Clean(dir)
	found, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrPermission) {
		return nil, errors.New("You are not allowed to open this folder")
	} else if err != nil {
		return nil, errors.New("This folder cannot be opened")
	}
	out := &listing{Path: dir, Crumbs: crumbs(dir), Files: []file{}}
	out.Free, out.Total = host.Space(dir)
	for _, f := range found {
		p := filepath.Join(dir, f.Name())
		if host.Hidden(p) || host.Clutter(f.Name()) {
			continue
		}
		st, err := os.Stat(p)
		if err != nil || !(st.IsDir() || st.Mode().IsRegular()) {
			continue
		}
		e := file{Name: f.Name(), Dir: st.IsDir(), MTime: st.ModTime().Unix()}
		if !e.Dir {
			e.Size = st.Size()
		}
		out.Files = append(out.Files, e)
	}
	sort.Slice(out.Files, func(i, j int) bool { return out.Files[i].Name < out.Files[j].Name })
	return out, nil
}

// crumbs lists the folders above and including dir, starting at the home folder if it is in there.
func crumbs(dir string) []host.Place {
	home, _ := os.UserHomeDir()
	home = filepath.Clean(home)
	var up []host.Place
	for p := dir; ; p = filepath.Dir(p) {
		if p == home {
			up = append(up, host.Place{Name: "Home", Path: p})
			break
		}
		if filepath.Dir(p) == p {
			name := strings.TrimRight(filepath.VolumeName(p), `\`)
			if name == "" {
				name = "This " + host.Machine
			}
			up = append(up, host.Place{Name: name, Path: p})
			break
		}
		up = append(up, host.Place{Name: filepath.Base(p), Path: p})
	}
	for i, j := 0, len(up)-1; i < j; i, j = i+1, j-1 {
		up[i], up[j] = up[j], up[i]
	}
	return up
}

// Google publishes adb for these systems.
func adbURL() string {
	switch {
	case runtime.GOOS == "windows":
		return "https://dl.google.com/android/repository/platform-tools-latest-windows.zip"
	case runtime.GOOS == "linux" && runtime.GOARCH == "amd64":
		return "https://dl.google.com/android/repository/platform-tools-latest-linux.zip"
	case runtime.GOOS == "darwin":
		return "https://dl.google.com/android/repository/platform-tools-latest-darwin.zip"
	}
	return ""
}

func getADB(ctx context.Context, url string) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		return err
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return errors.New("could not reach dl.google.com")
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return fmt.Errorf("Google answered %s", res.Status)
	}
	b, err := io.ReadAll(io.LimitReader(res.Body, 100<<20))
	if err != nil {
		return err
	}
	z, err := zip.NewReader(bytes.NewReader(b), int64(len(b)))
	if err != nil {
		return err
	}
	to := filepath.Dir(adb.Own())
	if err := os.MkdirAll(to, 0o755); err != nil {
		return err
	}
	for _, f := range z.File {
		// adb itself, the libraries it needs on Windows, and its license.
		name := path.Base(f.Name)
		if path.Dir(f.Name) != "platform-tools" || !filepath.IsLocal(name) ||
			!(name == filepath.Base(adb.Own()) || strings.HasPrefix(name, "AdbWin") || strings.HasPrefix(name, "libwinpthread") || name == "NOTICE.txt") {
			continue
		}
		r, err := f.Open()
		if err != nil {
			return err
		}
		data, err := io.ReadAll(r)
		r.Close()
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(to, name), data, 0o755); err != nil {
			return err
		}
	}
	if _, err := os.Stat(adb.Own()); err != nil {
		return errors.New("the download did not contain adb")
	}
	return nil
}
