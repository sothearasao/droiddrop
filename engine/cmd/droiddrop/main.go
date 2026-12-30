// Command droiddrop moves files between a computer and an Android phone.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"droiddrop/internal/event"
	"droiddrop/internal/host"
	"droiddrop/internal/local"
	"droiddrop/internal/ui"
	"droiddrop/internal/usb"
	"droiddrop/internal/wifi"
)

var (
	version  = "dev"
	windowed = "" // "yes" in the build that people open from their desktop
)

const usage = `droiddrop moves files between your computer and an Android phone.

  droiddrop ui                               open the DroidDrop window

  droiddrop devices [--json]                 list phones on USB and Wi-Fi
  droiddrop pair --host ADDRESS --code CODE  pair with the DroidDrop Android app
  droiddrop forget ID                        remove a paired phone
  droiddrop folders [options] [PATH]         list folders on the phone
  droiddrop send [options] FILE...           send files and folders
  droiddrop ls [options] [PATH]              list files on the phone
  droiddrop get [--to FOLDER] PATH...        fetch files and folders from the phone
  droiddrop link [--wifi ID] [--browse]      stay connected and receive from the phone

Options for send:
  --usb SERIAL    use this USB phone
  --wifi ID       use this paired phone
  --wifi-only     with a paired phone, do not use a cable as well
  --streams N     parallel streams (default 4)
  --dest FOLDER   folder on the phone, such as Movies (default Download/DroidDrop)
  --verify        compare contents afterwards, and send files that differ again
  --json          print progress as JSON lines

A folder keeps its name inside FOLDER. If FOLDER already ends in that name, its
contents go straight in: sending Trip to Pictures/Trip fills Pictures/Trip.
Files with the same name and a different size or date are replaced.

Without --usb or --wifi, send and folders use the USB phone if one is connected,
and otherwise the paired phone it finds on Wi-Fi.
`

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if len(os.Args) < 2 && windowed == "yes" {
		os.Args = append(os.Args, "ui") // opened from the desktop
	}
	if len(os.Args) < 2 {
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	var err error
	args := os.Args[2:]
	switch os.Args[1] {
	case "devices":
		err = devices(ctx, args)
	case "pair":
		err = pair(ctx, args)
	case "forget":
		if len(args) != 1 {
			err = errors.New("usage: droiddrop forget ID")
		} else {
			err = wifi.Forget(args[0])
		}
	case "folders":
		err = folders(ctx, args)
	case "ls":
		err = ls(ctx, args)
	case "get":
		err = get(ctx, args)
	case "link":
		err = link(ctx, args)
	case "send":
		err = send(ctx, args)
	case "ui":
		err = ui.Run(ctx, version, args)
	case "version", "--version":
		fmt.Println("droiddrop", version)
	case "help", "-h", "--help":
		fmt.Print(usage)
	default:
		err = fmt.Errorf("unknown command %q; try: droiddrop help", os.Args[1])
	}
	if err != nil {
		if !errors.Is(err, errReported) {
			fmt.Fprintln(os.Stderr, "error:", err)
		}
		if windowed == "yes" && os.Args[1] == "ui" {
			host.Complain(err.Error())
		}
		os.Exit(1)
	}
}

var errReported = errors.New("already reported")

type wifiPhone struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Host   string `json:"host"`
	Paired bool   `json:"paired"`
	Online bool   `json:"online"`
	State  string `json:"state"` // for a paired phone: connected, off, paused or away
}

func devices(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("devices", flag.ExitOnError)
	quick := fs.Bool("quick", false, "") // the apps have a link that knows more
	asJSON := fs.Bool("json", false, "")
	fs.Parse(args)

	uctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	u, uerr := usb.Devices(uctx)
	paired, err := wifi.LoadPaired()
	if err != nil {
		return fmt.Errorf("reading paired phones: %w", err)
	}
	w := []wifiPhone{}
	known := map[string]int{}
	for _, p := range paired {
		known[p.ID] = len(w)
		w = append(w, wifiPhone{p.ID, p.Name, p.Host, true, false, string(wifi.Away)})
	}
	for _, f := range wifi.Discover(ctx, 1200*time.Millisecond, "") {
		if i, ok := known[f.ID]; ok {
			w[i].Online, w[i].Host, w[i].State = true, f.Host, string(wifi.Connected)
			continue
		}
		w = append(w, wifiPhone{f.ID, f.Name, f.Host, false, true, ""})
	}
	var wg sync.WaitGroup
	for i, p := range paired {
		if !w[i].Online && !*quick {
			wg.Add(1)
			go func() {
				defer wg.Done()
				s := wifi.Reach(ctx, p)
				w[i].Online, w[i].State = s == wifi.Connected, string(s)
			}()
		}
	}
	wg.Wait()

	if *asJSON {
		out := map[string]any{"usb": u, "wifi": w}
		if u == nil {
			out["usb"] = []usb.Device{}
		}
		if uerr != nil {
			out["usbError"] = uerr.Error()
		}
		return json.NewEncoder(os.Stdout).Encode(out)
	}
	if uerr != nil {
		fmt.Fprintln(os.Stderr, "USB:", uerr)
	}
	for _, d := range u {
		fmt.Printf("USB    %-24s %s (%s)\n", d.Model, d.Serial, d.State)
	}
	for _, d := range w {
		state := "not paired"
		if d.Paired && d.Online {
			state = "ready"
		} else if d.Paired {
			state = map[string]string{"off": "receiving is off on the phone", "paused": "paused by the phone to save battery",
				"away": "not on this network"}[d.State]
		}
		fmt.Printf("Wi-Fi  %-24s %s (%s)\n       id %s\n", d.Name, d.Host, state, d.ID)
	}
	if len(u)+len(w) == 0 {
		fmt.Println("No phones found.")
	}
	return nil
}

func pair(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("pair", flag.ExitOnError)
	host := fs.String("host", "", "")
	code := fs.String("code", "", "")
	name := fs.String("name", "", "")
	fs.Parse(args)
	if *host == "" || *code == "" {
		return errors.New("pair needs --host and --code, both shown in the Android app")
	}
	mac, _ := os.Hostname()
	p, err := wifi.Pair(ctx, *host, *code, strings.TrimSuffix(mac, ".local"))
	if err != nil {
		return err
	}
	if p.Name = *name; p.Name == "" {
		p.Name = "Android phone"
		for _, f := range wifi.Discover(ctx, time.Second, p.ID) {
			if f.ID == p.ID {
				p.Name = f.Name
			}
		}
	}
	if err := wifi.SavePaired(p); err != nil {
		return err
	}
	fmt.Println("Paired with", p.Name)
	return nil
}

func ls(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("ls", flag.ExitOnError)
	serial := fs.String("usb", "", "")
	id := fs.String("wifi", "", "")
	asJSON := fs.Bool("json", false, "")
	withSpace := fs.Bool("space", false, "") // also says how much room there is
	fs.Parse(args)
	t, err := choose(ctx, *serial, *id)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	var list []wifi.Entry
	var free, total int64
	if t.serial != "" {
		var l []usb.Entry
		var s usb.Space
		l, s, err = usb.List(ctx, t.serial, fs.Arg(0))
		free, total = s.Free, s.Total
		for _, e := range l {
			list = append(list, wifi.Entry(e))
		}
	} else {
		var dir string
		if dir, err = within(fs.Arg(0)); err == nil {
			list, free, total, err = wifi.List(ctx, t.phone, dir)
		}
	}
	if err != nil {
		return err
	}
	if *asJSON {
		if list == nil {
			list = []wifi.Entry{}
		}
		if *withSpace {
			return json.NewEncoder(os.Stdout).Encode(map[string]any{"files": list, "free": free, "total": total})
		}
		return json.NewEncoder(os.Stdout).Encode(list)
	}
	for _, e := range list {
		if e.Dir {
			fmt.Printf("%10s  %s/\n", "", e.Name)
		} else {
			fmt.Printf("%10s  %s\n", event.Bytes(e.Size), e.Name)
		}
	}
	if *withSpace && total > 0 {
		fmt.Printf("%s free of %s\n", event.Bytes(free), event.Bytes(total))
	}
	return nil
}

func within(p string) (string, error) {
	if p == "" || p == "/sdcard" {
		return "", nil
	}
	return wifi.Relative(p)
}

func get(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("get", flag.ExitOnError)
	serial := fs.String("usb", "", "")
	id := fs.String("wifi", "", "")
	to := fs.String("to", "", "")
	streams := fs.Int("streams", 4, "")
	asJSON := fs.Bool("json", false, "")
	ctx = untilEOF(ctx, fs, args)
	if fs.NArg() == 0 {
		return errors.New("nothing to fetch; name at least one file or folder on the phone")
	}
	dir, err := saveTo(*to)
	if err != nil {
		return err
	}
	rep := event.New(os.Stdout, *asJSON)
	t, err := choose(ctx, *serial, *id)
	rep.Start()
	var mu sync.Mutex
	var paths []string
	saved := func(p string) {
		mu.Lock()
		defer mu.Unlock()
		if len(paths) < 20 {
			paths = append(paths, p)
		}
	}
	if err == nil && t.serial != "" {
		err = (&usb.Puller{Serial: t.serial, Streams: *streams, To: dir, Rep: rep, Saved: saved}).Get(ctx, fs.Args())
	} else if err == nil {
		var from []string
		for _, a := range fs.Args() {
			p, perr := within(a)
			if perr != nil {
				err = perr
			}
			from = append(from, p)
		}
		if err == nil {
			err = (&wifi.Puller{Phone: t.phone, Streams: *streams, To: dir, Rep: rep, Saved: saved}).Get(ctx, from)
		}
	}
	if errors.Is(err, context.Canceled) {
		err = errors.New("stopped; fetch again to get the rest")
	}
	rep.Paths(paths)
	if !rep.Finish(err) {
		return errReported
	}
	return nil
}

// untilEOF reads the arguments. With --until-eof, the command stops when its
// input closes: with the app that started it, or when that app wants it to.
// Windows has no other way to ask a program to stop.
func untilEOF(ctx context.Context, fs *flag.FlagSet, args []string) context.Context {
	on := fs.Bool("until-eof", false, "")
	fs.Parse(args)
	if !*on {
		return ctx
	}
	ctx, stop := context.WithCancel(ctx)
	go func() {
		io.Copy(io.Discard, os.Stdin)
		stop()
	}()
	return ctx
}

func saveTo(dir string) (*local.Folder, error) {
	if dir == "" {
		d, err := host.Downloads()
		if err != nil {
			return nil, err
		}
		dir = filepath.Join(d, "DroidDrop")
	}
	dir, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	return &local.Folder{Dir: dir}, nil // made when the first file arrives
}

// link prints JSON lines until it is stopped.
func link(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("link", flag.ExitOnError)
	id := fs.String("wifi", "", "")
	to := fs.String("to", "", "")
	browse := fs.Bool("browse", false, "")
	ctx = untilEOF(ctx, fs, args)
	dir, err := saveTo(*to)
	if err != nil {
		return err
	}
	paired, err := wifi.LoadPaired()
	if err != nil {
		return err
	}
	for _, p := range paired {
		if p.ID != *id && (*id != "" || len(paired) > 1) {
			continue
		}
		var mu sync.Mutex
		out := json.NewEncoder(os.Stdout)
		l := &wifi.Link{Phone: p, To: dir, Browse: *browse, Emit: func(e any) {
			mu.Lock()
			defer mu.Unlock()
			out.Encode(e)
		}}
		l.Run(ctx)
		return nil
	}
	return errors.New("choose a paired phone with --wifi ID")
}

type sender interface {
	Send(context.Context, []string) error
}

func send(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("send", flag.ExitOnError)
	serial := fs.String("usb", "", "")
	id := fs.String("wifi", "", "")
	dest := fs.String("dest", "", "")
	streams := fs.Int("streams", 4, "")
	check := fs.Bool("verify", false, "")
	wifiOnly := fs.Bool("wifi-only", false, "")
	notUSB := fs.String("not-usb", "", "") // serial numbers, with commas between them
	asJSON := fs.Bool("json", false, "")
	ctx = untilEOF(ctx, fs, args)
	if fs.NArg() == 0 {
		return errors.New("nothing to send; name at least one file or folder")
	}
	if *streams < 1 || *streams > 16 {
		return errors.New("--streams must be between 1 and 16")
	}
	if *serial != "" && *id != "" {
		return errors.New("choose either --usb or --wifi")
	}
	rep := event.New(os.Stdout, *asJSON)
	t, err := choose(ctx, *serial, *id)
	var s sender
	if err == nil && t.serial != "" {
		s = &usb.Sender{Serial: t.serial, Dest: *dest, Streams: *streams, Verify: *check, Rep: rep}
	} else if err == nil {
		var rel string
		rel, err = wifi.Relative(*dest)
		s = &wifi.Sender{Phone: t.phone, Addr: t.phone.Host, Dest: rel, Streams: *streams, Verify: *check, Rep: rep, Cable: !*wifiOnly, NotUSB: strings.Split(*notUSB, ",")}
	}
	rep.Start()
	if err == nil {
		rep.Status("Sending to " + t.label)
		err = s.Send(ctx, fs.Args())
	}
	if errors.Is(err, context.Canceled) {
		err = errors.New("stopped; send again to carry on")
	}
	if !rep.Finish(err) {
		return errReported
	}
	return nil
}

func folders(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("folders", flag.ExitOnError)
	serial := fs.String("usb", "", "")
	id := fs.String("wifi", "", "")
	asJSON := fs.Bool("json", false, "")
	fs.Parse(args)
	t, err := choose(ctx, *serial, *id)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	var names []string
	if t.serial != "" {
		names, err = usb.Folders(ctx, t.serial, fs.Arg(0))
	} else {
		names, err = wifi.Folders(ctx, t.phone.Host, t.phone, fs.Arg(0))
	}
	if err != nil {
		return err
	}
	if *asJSON {
		return json.NewEncoder(os.Stdout).Encode(names)
	}
	for _, n := range names {
		fmt.Println(n)
	}
	return nil
}

// target is a USB phone if serial is set, and otherwise a paired one.
type target struct {
	serial string
	phone  wifi.Paired
	label  string
}

func choose(ctx context.Context, serial, id string) (target, error) {
	if id == "" {
		label := serial
		if serial == "" {
			devs, _ := usb.Devices(ctx)
			var ready []usb.Device
			for _, d := range devs {
				if d.State == "device" {
					ready = append(ready, d)
				}
			}
			if len(ready) > 1 {
				return target{}, errors.New("more than one USB phone is connected; choose one with --usb SERIAL")
			}
			if len(ready) == 1 {
				serial, label = ready[0].Serial, ready[0].Model
			}
		}
		if serial != "" {
			return target{serial: serial, label: label + " over USB"}, nil
		}
	}
	paired, err := wifi.LoadPaired()
	if err != nil {
		return target{}, err
	}
	if len(paired) == 0 {
		return target{}, errors.New("no USB phone connected and no phone paired over Wi-Fi")
	}
	if id == "" && len(paired) == 1 {
		id = paired[0].ID
	}
	found := wifi.Discover(ctx, 2*time.Second, id)
	online := map[string]string{}
	for _, f := range found {
		online[f.ID] = f.Host
	}
	var pick *wifi.Paired
	for i := range paired {
		p := &paired[i]
		if id != "" && p.ID != id {
			continue
		}
		host, ok := online[p.ID]
		if id == "" && !ok {
			continue
		}
		if pick != nil {
			return target{}, errors.New("more than one paired phone is online; choose one with --wifi ID")
		}
		if ok && host != p.Host {
			p.Host = host
			wifi.SavePaired(*p)
		}
		pick = p
	}
	if pick == nil {
		return target{}, errors.New("that phone is not paired or not online")
	}
	return target{phone: *pick, label: pick.Name + " over Wi-Fi"}, nil
}
