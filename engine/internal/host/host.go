// Package host holds what differs between macOS, Windows and Linux.
package host

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"unicode/utf8"
)

// Machine is what messages call this computer.
var Machine = map[bool]string{true: "Mac", false: "computer"}[runtime.GOOS == "darwin"]

// Place is one of the usual folders, such as Downloads.
type Place struct {
	Name string `json:"name"`
	Path string `json:"path"`
}

// Places lists the usual folders of this user that exist.
func Places() []Place {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil
	}
	videos := "Videos"
	if runtime.GOOS == "darwin" {
		videos = "Movies"
	}
	var out []Place
	for _, name := range []string{"Desktop", "Documents", "Downloads", "Music", "Pictures", videos} {
		p := moved(home, name) // people and OneDrive move these
		if p == "" {
			p = filepath.Join(home, name)
		}
		if st, err := os.Stat(p); err == nil && st.IsDir() && filepath.Clean(p) != filepath.Clean(home) {
			out = append(out, Place{name, p})
		}
	}
	return out
}

// Downloads is where files go when nobody chose a folder.
func Downloads() (string, error) {
	for _, p := range Places() {
		if p.Name == "Downloads" {
			return p.Path, nil
		}
	}
	home, err := os.UserHomeDir()
	return filepath.Join(home, "Downloads"), err
}

// Quiet keeps a program from opening a console window on Windows.
func Quiet(cmd *exec.Cmd) *exec.Cmd {
	quiet(cmd)
	return cmd
}

// Name makes one part of a phone's path safe to use as a name here. The phone
// may use characters that mean something else to this system.
func Name(part string) string { return name(part, runtime.GOOS) }

var wide = strings.NewReplacer(`"`, "＂", "*", "＊", ":", "：", "<", "＜", ">", "＞", "?", "？", `\`, "＼", "|", "｜")

func name(part, system string) string {
	if system != "windows" {
		return part
	}
	part = strings.Map(func(r rune) rune {
		if r < 0x20 {
			return 0x2400 + r
		}
		return r
	}, wide.Replace(part))
	// Windows drops dots and spaces at the end, so two names could become one.
	if last, n := utf8.DecodeLastRuneInString(part); last == '.' || last == ' ' {
		part = part[:len(part)-n] + "_"
	}
	stem, _, _ := strings.Cut(part, ".")
	switch s := strings.ToUpper(strings.TrimSpace(stem)); s {
	case "CON", "PRN", "AUX", "NUL", "CONIN$", "CONOUT$":
		return "_" + part
	default:
		// COM1 to COM9, LPT1 to LPT9, and the same with superscript digits.
		if d, n := utf8.DecodeLastRuneInString(s); strings.ContainsRune("0123456789¹²³", d) && (s[:len(s)-n] == "COM" || s[:len(s)-n] == "LPT") {
			return "_" + part
		}
	}
	return part
}

// Clutter reports files that the system keeps for itself and nobody wants on a phone.
func Clutter(name string) bool {
	return name == ".DS_Store" || strings.EqualFold(name, "desktop.ini") || strings.EqualFold(name, "Thumbs.db")
}
