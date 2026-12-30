// Package adb runs commands on a phone, either through the adb program or by
// talking to its server.
package adb

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"droiddrop/internal/host"
)

// Direct skips the adb program for data. On Windows a program's input and
// output may be changed on the way, as text; a connection to the server never is.
var Direct = runtime.GOOS == "windows" || os.Getenv("DROIDDROP_ADB_DIRECT") != ""

// ErrMissing means adb is not installed.
var ErrMissing = errors.New("adb not found; " + map[string]string{
	"darwin":  "install it with: brew install android-platform-tools",
	"linux":   "install the adb package, for example: sudo apt install adb",
	"windows": "install it with: winget install Google.PlatformTools",
}[runtime.GOOS])

// Own is where DroidDrop keeps an adb that it downloaded itself.
func Own() string {
	dir := os.Getenv("DROIDDROP_HOME")
	if dir == "" {
		base, err := os.UserConfigDir()
		if err != nil {
			return ""
		}
		dir = filepath.Join(base, "DroidDrop")
	}
	return filepath.Join(dir, "platform-tools", program)
}

var program = "adb" + map[bool]string{true: ".exe"}[runtime.GOOS == "windows"]

// Find locates adb. Apps opened from a desktop do not get the shell's PATH, so
// the usual install places are checked as well.
func Find() (string, error) {
	if p := os.Getenv("DROIDDROP_ADB"); p != "" {
		return p, nil
	}
	if p, err := exec.LookPath("adb"); err == nil {
		return p, nil
	}
	home, _ := os.UserHomeDir()
	places := []string{Own()}
	switch runtime.GOOS {
	case "windows":
		local := os.Getenv("LOCALAPPDATA")
		places = append(places, filepath.Join(local, "Android", "Sdk", "platform-tools", program),
			filepath.Join(local, "Microsoft", "WinGet", "Links", program))
	case "linux":
		places = append(places, filepath.Join(home, "Android", "Sdk", "platform-tools", program), "/usr/bin/adb", "/snap/bin/adb")
	default:
		places = append(places, "/opt/homebrew/bin/adb", "/usr/local/bin/adb", filepath.Join(home, "Library", "Android", "sdk", "platform-tools", program))
	}
	for _, p := range places {
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			return p, nil
		}
	}
	return "", ErrMissing
}

// Cmd is a command on the phone, used like exec.Cmd.
type Cmd struct {
	Stdin          io.Reader
	Stdout, Stderr io.Writer
	// WaitDelay is how long Wait goes on reading after the command was stopped.
	WaitDelay time.Duration

	ctx            context.Context
	serial, script string
	cmd            *exec.Cmd // when run through the adb program

	conn    net.Conn
	in      *io.PipeReader
	inW     *io.PipeWriter
	out     *io.PipeReader
	outW    *io.PipeWriter
	done    chan struct{}
	err     error
	unwatch func() bool
	writing sync.WaitGroup
}

// Command prepares a shell script to run on a phone.
func Command(ctx context.Context, program, serial, script string) *Cmd {
	c := &Cmd{ctx: ctx, serial: serial, script: script}
	if !Direct {
		c.cmd = host.Quiet(exec.CommandContext(ctx, program, "-s", serial, "shell", "-T", script))
	}
	return c
}

func (c *Cmd) StdinPipe() (io.WriteCloser, error) {
	if c.cmd != nil {
		return c.cmd.StdinPipe()
	}
	c.in, c.inW = io.Pipe()
	c.Stdin = c.in
	return c.inW, nil
}

func (c *Cmd) StdoutPipe() (io.ReadCloser, error) {
	if c.cmd != nil {
		return c.cmd.StdoutPipe()
	}
	c.out, c.outW = io.Pipe()
	c.Stdout = c.outW
	return c.out, nil
}

func (c *Cmd) Start() error {
	if c.cmd != nil {
		if c.Stdin != nil {
			c.cmd.Stdin = c.Stdin
		}
		if c.Stdout != nil {
			c.cmd.Stdout = c.Stdout
		}
		c.cmd.Stderr, c.cmd.WaitDelay = c.Stderr, c.WaitDelay
		return c.cmd.Start()
	}
	conn, err := transport(c.ctx, c.serial)
	if err != nil {
		return err
	}
	if err := ask(conn, "shell,v2,raw:"+c.script); err != nil {
		conn.Close()
		return err
	}
	c.conn, c.done = conn, make(chan struct{})
	c.unwatch = context.AfterFunc(c.ctx, c.Kill)
	c.writing.Add(1)
	go c.write()
	go c.read()
	return nil
}

// The shell protocol sends packets of one kind byte, a length and the data.
const (
	toStdin = iota
	toStdout
	toStderr
	exited
	closeStdin
)

func (c *Cmd) write() {
	defer c.writing.Done()
	if c.Stdin != nil {
		buf := make([]byte, 5+256<<10)
		for {
			n, err := c.Stdin.Read(buf[5:])
			if n > 0 {
				buf[0] = toStdin
				binary.LittleEndian.PutUint32(buf[1:], uint32(n))
				if _, werr := c.conn.Write(buf[:5+n]); werr != nil {
					if c.in != nil {
						c.in.CloseWithError(werr)
					}
					return
				}
			}
			if err != nil {
				break
			}
		}
	}
	c.conn.Write([]byte{closeStdin, 0, 0, 0, 0})
}

func (c *Cmd) read() {
	defer close(c.done)
	status := errors.New("the USB connection was cut off")
	head := make([]byte, 5)
	for {
		if _, err := io.ReadFull(c.conn, head); err != nil {
			break
		}
		r := io.LimitReader(c.conn, int64(binary.LittleEndian.Uint32(head[1:])))
		switch head[0] {
		case toStdout:
			io.Copy(writer(c.Stdout), r)
		case toStderr:
			io.Copy(writer(c.Stderr), r)
		case exited:
			code, _ := io.ReadAll(r)
			if status = nil; len(code) > 0 && code[0] != 0 {
				status = fmt.Errorf("exit status %d", code[0])
			}
		}
		if _, err := io.Copy(io.Discard, r); err != nil || head[0] == exited {
			break
		}
	}
	c.err = status
	c.conn.Close()
	if c.in != nil {
		c.in.CloseWithError(io.ErrClosedPipe) // nobody reads what is still to be written
	}
	if c.outW != nil {
		c.outW.Close()
	}
}

func writer(w io.Writer) io.Writer {
	if w == nil {
		return io.Discard
	}
	return w
}

func (c *Cmd) Wait() error {
	if c.cmd != nil {
		return c.cmd.Wait()
	}
	<-c.done
	c.unwatch()
	if c.ctx.Err() != nil {
		return c.ctx.Err()
	}
	return c.err
}

func (c *Cmd) Run() error {
	if err := c.Start(); err != nil {
		return err
	}
	return c.Wait()
}

func (c *Cmd) Output() ([]byte, error) {
	var out bytes.Buffer
	c.Stdout = &out
	err := c.Run()
	return out.Bytes(), err
}

// Kill stops the command at once.
func (c *Cmd) Kill() {
	if c.cmd != nil {
		c.cmd.Process.Kill()
		return
	}
	c.conn.Close()
	if c.out != nil {
		c.out.CloseWithError(errors.New("stopped"))
	}
}

// Devices lists the phones, one on each line.
func Devices(ctx context.Context) (string, error) {
	program, err := Find()
	if err != nil {
		return "", err
	}
	if Direct {
		return query(ctx, "host:devices-l")
	}
	out, err := host.Quiet(exec.CommandContext(ctx, program, "devices", "-l")).Output()
	if err != nil {
		return "", fmt.Errorf("adb devices: %w", err)
	}
	return string(out), nil
}

// Plugged lists the phones that are connected and allow commands.
func Plugged(ctx context.Context) (serials []string) {
	out, err := query(ctx, "host:devices")
	if err != nil {
		return nil
	}
	for _, line := range strings.Split(out, "\n") {
		if f := strings.Fields(line); len(f) >= 2 && f[1] == "device" {
			serials = append(serials, f[0])
		}
	}
	return serials
}

// Wireless reports whether adb reaches this phone over the network, not a cable.
// Its serial number is then an address, or a name like adb-X._adb-tls-connect._tcp.
func Wireless(serial string) bool {
	return strings.Contains(serial, ":") || strings.Contains(serial, "._adb")
}

// Dial connects to a port on the phone through the cable.
func Dial(ctx context.Context, serial string, port int) (net.Conn, error) {
	conn, err := connect(ctx)
	if err != nil {
		return nil, err
	}
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	for _, request := range []string{"host:transport:" + serial, "tcp:" + strconv.Itoa(port)} {
		if err == nil {
			err = ask(conn, request)
		}
	}
	if !stop() && err == nil {
		err = ctx.Err()
	}
	if err != nil {
		conn.Close()
		return nil, err
	}
	return conn, nil
}

// Ready reports whether a phone is connected and allows commands.
func Ready(ctx context.Context, program, serial string) bool {
	var out string
	if Direct {
		out, _ = query(ctx, "host-serial:"+serial+":get-state")
	} else {
		b, _ := host.Quiet(exec.CommandContext(ctx, program, "-s", serial, "get-state")).Output()
		out = string(b)
	}
	return strings.TrimSpace(out) == "device"
}

// query asks the server for a short text.
func query(ctx context.Context, request string) (string, error) {
	conn, err := connect(ctx)
	if err != nil {
		return "", err
	}
	defer conn.Close()
	defer context.AfterFunc(ctx, func() { conn.Close() })()
	if err := ask(conn, request); err != nil {
		return "", err
	}
	conn.SetDeadline(time.Now().Add(20 * time.Second))
	return text(conn)
}

// text reads a length in four hex digits, and that much text.
func text(conn net.Conn) (string, error) {
	b := make([]byte, 4)
	if _, err := io.ReadFull(conn, b); err != nil {
		return "", err
	}
	n, err := strconv.ParseUint(string(b), 16, 16)
	if err != nil {
		return "", err
	}
	b = make([]byte, n)
	_, err = io.ReadFull(conn, b)
	return string(b), err
}

func server() string {
	port := os.Getenv("ANDROID_ADB_SERVER_PORT")
	if port == "" {
		port = "5037"
	}
	return "127.0.0.1:" + port
}

func connect(ctx context.Context) (net.Conn, error) {
	d := net.Dialer{Timeout: 5 * time.Second}
	conn, err := d.DialContext(ctx, "tcp", server())
	if err != nil { // "adb devices" starts it, but it may have been stopped since
		if p, ferr := Find(); ferr == nil {
			host.Quiet(exec.CommandContext(ctx, p, "start-server")).Run()
		}
		if conn, err = d.DialContext(ctx, "tcp", server()); err != nil {
			return nil, fmt.Errorf("could not reach the adb server: %w", err)
		}
	}
	return conn, nil
}

func transport(ctx context.Context, serial string) (net.Conn, error) {
	conn, err := connect(ctx)
	if err != nil {
		return nil, err
	}
	if err := ask(conn, "host:transport:"+serial); err != nil {
		conn.Close()
		return nil, err
	}
	return conn, nil
}

// ask sends one request to the adb server and waits for it to agree.
func ask(conn net.Conn, request string) error {
	conn.SetDeadline(time.Now().Add(20 * time.Second))
	defer conn.SetDeadline(time.Time{})
	if _, err := fmt.Fprintf(conn, "%04x%s", len(request), request); err != nil {
		return err
	}
	b := make([]byte, 4)
	if _, err := io.ReadFull(conn, b); err != nil {
		return err
	}
	if string(b) == "OKAY" {
		return nil
	}
	why, err := text(conn)
	if err != nil {
		return errors.New("adb refused")
	}
	return fmt.Errorf("adb: %s", why)
}
