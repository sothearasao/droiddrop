// Command fakephone stands in for the adb server and a phone in tests. It runs
// the scripts meant for the phone in a local shell, with /sdcard as a folder here.
package main

import (
	"encoding/binary"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
)

func main() {
	addr := flag.String("listen", "127.0.0.1:5137", "")
	sd := flag.String("sdcard", "", "folder, as the shell writes it")
	sh := flag.String("sh", "sh", "")
	path := flag.String("path", "", "put before PATH")
	flag.Parse()
	l, err := net.Listen("tcp", *addr)
	if err != nil {
		log.Fatal(err)
	}
	if *path != "" {
		os.Setenv("PATH", *path+string(os.PathListSeparator)+os.Getenv("PATH"))
	}
	fmt.Println("ready")
	for {
		c, err := l.Accept()
		if err != nil {
			log.Fatal(err)
		}
		go serve(c, *sh, *sd)
	}
}

func serve(c net.Conn, sh, sd string) {
	defer c.Close()
	for {
		b := make([]byte, 4)
		if _, err := io.ReadFull(c, b); err != nil {
			return
		}
		n, _ := strconv.ParseUint(string(b), 16, 16)
		b = make([]byte, n)
		io.ReadFull(c, b)
		q := string(b)
		answer := func(s string) { fmt.Fprintf(c, "OKAY%04x%s", len(s), s) }
		switch {
		case q == "host:devices-l":
			answer(os.Getenv("FAKE_ALSO") + "FAKE123 device usb:1 product:x model:Fake_Phone device:x transport_id:1\n")
			return
		case q == "host:devices":
			answer("FAKE123\tdevice\n")
			return
		case strings.HasSuffix(q, ":get-state"):
			answer("device")
			return
		case q == "host:transport:FAKE123":
			io.WriteString(c, "OKAY")
		case strings.HasPrefix(q, "shell,v2,raw:"):
			io.WriteString(c, "OKAY")
			shell(c, sh, strings.ReplaceAll(strings.TrimPrefix(q, "shell,v2,raw:"), "/sdcard", sd))
			return
		case strings.HasPrefix(q, "tcp:"): // the app on the phone, which here listens on this computer
			app, err := net.Dial("tcp", "127.0.0.1:"+q[4:])
			if err != nil {
				fmt.Fprintf(c, "FAIL%04x%s", len("cannot connect"), "cannot connect")
				return
			}
			io.WriteString(c, "OKAY")
			go func() { io.Copy(app, c); app.Close() }()
			io.Copy(c, app)
			return
		default:
			fmt.Fprintf(c, "FAIL%04x%s", len("unknown request"), "unknown request")
			return
		}
	}
}

type packets struct {
	c    io.Writer
	mu   *sync.Mutex
	kind byte
}

func (p packets) Write(b []byte) (int, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	head := []byte{p.kind, 0, 0, 0, 0}
	binary.LittleEndian.PutUint32(head[1:], uint32(len(b)))
	if _, err := p.c.Write(head); err != nil {
		return 0, err
	}
	return p.c.Write(b)
}

func shell(c net.Conn, sh, script string) {
	var mu sync.Mutex
	cmd := exec.Command(sh, "-c", script)
	cmd.Stdout, cmd.Stderr = packets{c, &mu, 1}, packets{c, &mu, 2}
	in, _ := cmd.StdinPipe()
	if err := cmd.Start(); err != nil {
		log.Print(err)
		return
	}
	go func() {
		head := make([]byte, 5)
		for {
			if _, err := io.ReadFull(c, head); err != nil {
				cmd.Process.Kill() // unplugged, or stopped by the other side
				in.Close()
				return
			}
			if head[0] == 4 { // no more input
				in.Close()
				continue
			}
			io.CopyN(in, c, int64(binary.LittleEndian.Uint32(head[1:])))
		}
	}()
	code := 0
	if err := cmd.Wait(); err != nil {
		code = 1
	}
	packets{c, &mu, 3}.Write([]byte{byte(code)})
}
