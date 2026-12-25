//go:build !windows

package host

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
)

func quiet(*exec.Cmd) {}

// Hidden reports whether the system hides a file.
func Hidden(path string) bool { return strings.HasPrefix(filepath.Base(path), ".") }

// NobodyListens reports whether a computer answered that a port is not in use.
func NobodyListens(err error) bool { return errors.Is(err, syscall.ECONNREFUSED) }

// Gateway is the address of the router, or "".
func Gateway(ctx context.Context) string {
	if runtime.GOOS == "linux" {
		b, _ := os.ReadFile("/proc/net/route")
		return linuxGateway(string(b))
	}
	out, _ := exec.CommandContext(ctx, "/sbin/route", "-n", "get", "default").Output()
	for _, line := range strings.Split(string(out), "\n") {
		if g, ok := strings.CutPrefix(strings.TrimSpace(line), "gateway: "); ok {
			return g
		}
	}
	return ""
}

func linuxGateway(table string) string {
	for _, line := range strings.Split(table, "\n") {
		f := strings.Fields(line)
		if len(f) < 3 || f[1] != "00000000" {
			continue
		}
		if n, err := strconv.ParseUint(f[2], 16, 32); err == nil && n != 0 {
			ip := make(net.IP, 4)
			binary.LittleEndian.PutUint32(ip, uint32(n))
			return ip.String()
		}
	}
	return ""
}

// moved reads where a Linux desktop keeps a folder, which also covers names in
// other languages.
func moved(home, name string) string {
	if runtime.GOOS != "linux" {
		return ""
	}
	key := map[string]string{"Downloads": "DOWNLOAD"}[name]
	if key == "" {
		key = strings.ToUpper(name)
	}
	dir := os.Getenv("XDG_CONFIG_HOME")
	if dir == "" {
		dir = filepath.Join(home, ".config")
	}
	f, err := os.Open(filepath.Join(dir, "user-dirs.dirs"))
	if err != nil {
		return ""
	}
	defer f.Close()
	for s := bufio.NewScanner(f); s.Scan(); {
		if v, ok := strings.CutPrefix(strings.TrimSpace(s.Text()), "XDG_"+key+"_DIR="); ok {
			p := strings.Trim(v, `"`)
			if rest, ok := strings.CutPrefix(p, "$HOME"); ok {
				p = home + rest
			}
			if filepath.IsAbs(p) {
				return filepath.Clean(p)
			}
		}
	}
	return ""
}

// Complain shows a problem to somebody who has no terminal open.
func Complain(string) {}

// Space is how many bytes are free, and in all, on the disk that holds a folder.
func Space(path string) (free, total int64) {
	var s syscall.Statfs_t
	if syscall.Statfs(path, &s) != nil {
		return 0, 0
	}
	return int64(s.Bavail) * int64(s.Bsize), int64(s.Blocks) * int64(s.Bsize)
}
