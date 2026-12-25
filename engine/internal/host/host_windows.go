package host

import (
	"context"
	"errors"
	"net"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"unsafe"
)

func quiet(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000} // CREATE_NO_WINDOW
}

// Hidden reports whether the system hides a file.
func Hidden(path string) bool {
	if strings.HasPrefix(filepath.Base(path), ".") {
		return true
	}
	p, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return false
	}
	a, err := syscall.GetFileAttributes(p)
	return err == nil && a&(syscall.FILE_ATTRIBUTE_HIDDEN|syscall.FILE_ATTRIBUTE_SYSTEM) != 0
}

// NobodyListens reports whether a computer answered that a port is not in use.
func NobodyListens(err error) bool {
	return errors.Is(err, syscall.Errno(10061)) // WSAECONNREFUSED, which Go does not map
}

// Gateway is the address of the router, or "".
func Gateway(ctx context.Context) string {
	out, _ := Quiet(exec.CommandContext(ctx, "route", "print", "-4", "0.0.0.0")).Output()
	return windowsGateway(string(out))
}

func windowsGateway(table string) string {
	for _, line := range strings.Split(table, "\n") {
		f := strings.Fields(line) // destination, mask, gateway, interface, metric
		if len(f) == 5 && f[0] == "0.0.0.0" && f[1] == "0.0.0.0" && net.ParseIP(f[2]) != nil {
			return f[2]
		}
	}
	return ""
}

var known = map[string]syscall.GUID{
	"Desktop":   {Data1: 0xB4BFCC3A, Data2: 0xDB2C, Data3: 0x424C, Data4: [8]byte{0xB0, 0x29, 0x7F, 0xE9, 0x9A, 0x87, 0xC6, 0x41}},
	"Documents": {Data1: 0xFDD39AD0, Data2: 0x238F, Data3: 0x46AF, Data4: [8]byte{0xAD, 0xB4, 0x6C, 0x85, 0x48, 0x03, 0x69, 0xC7}},
	"Downloads": {Data1: 0x374DE290, Data2: 0x123F, Data3: 0x4565, Data4: [8]byte{0x91, 0x64, 0x39, 0xC4, 0x92, 0x5E, 0x46, 0x7B}},
	"Music":     {Data1: 0x4BD8D571, Data2: 0x6D19, Data3: 0x48D3, Data4: [8]byte{0xBE, 0x97, 0x42, 0x22, 0x20, 0x08, 0x0E, 0x43}},
	"Pictures":  {Data1: 0x33E28130, Data2: 0x4E1E, Data3: 0x4676, Data4: [8]byte{0x83, 0x5A, 0x98, 0x39, 0x5C, 0x3B, 0xC3, 0xBB}},
	"Videos":    {Data1: 0x18989B1D, Data2: 0x99B5, Data3: 0x455B, Data4: [8]byte{0x84, 0x1C, 0xAB, 0x7C, 0x74, 0xE4, 0xDD, 0xFC}},
}

var (
	folderPath = syscall.NewLazyDLL("shell32.dll").NewProc("SHGetKnownFolderPath")
	freeMemory = syscall.NewLazyDLL("ole32.dll").NewProc("CoTaskMemFree")
)

func moved(_, name string) string {
	id, ok := known[name]
	if !ok || folderPath.Find() != nil {
		return ""
	}
	var p *uint16
	r, _, _ := folderPath.Call(uintptr(unsafe.Pointer(&id)), 0, 0, uintptr(unsafe.Pointer(&p)))
	defer freeMemory.Call(uintptr(unsafe.Pointer(p)))
	if r != 0 || p == nil {
		return ""
	}
	return syscall.UTF16ToString(unsafe.Slice(p, length(p)))
}

func length(p *uint16) int {
	n := 0
	for ; n < 32767 && *(*uint16)(unsafe.Add(unsafe.Pointer(p), n*2)) != 0; n++ {
	}
	return n
}

// Complain shows a problem to somebody who has no terminal open.
func Complain(msg string) {
	t, _ := syscall.UTF16PtrFromString(msg)
	c, _ := syscall.UTF16PtrFromString("DroidDrop")
	syscall.NewLazyDLL("user32.dll").NewProc("MessageBoxW").Call(0, uintptr(unsafe.Pointer(t)), uintptr(unsafe.Pointer(c)), 0x30)
}

// Space is how many bytes are free, and in all, on the disk that holds a folder.
func Space(path string) (free, total int64) {
	p, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return 0, 0
	}
	r, _, _ := syscall.NewLazyDLL("kernel32.dll").NewProc("GetDiskFreeSpaceExW").Call(uintptr(unsafe.Pointer(p)), uintptr(unsafe.Pointer(&free)), uintptr(unsafe.Pointer(&total)), 0)
	if r == 0 {
		return 0, 0
	}
	return free, total
}
