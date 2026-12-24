package wifi

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"time"

	"droiddrop/internal/host"
)

const probe = "DROIDDROP1?"

// Found is a phone that answered on the local network.
type Found struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Port int    `json:"port"`
	Host string `json:"host"`
}

// Discover asks every local network for phones and collects answers for wait.
// With wantID set, it returns as soon as that phone answers.
func Discover(ctx context.Context, wait time.Duration, wantID string) []Found {
	to := broadcastAddrs()
	// Some networks drop broadcasts, so also ask directly where a phone was
	// before, and the gateway, which is the phone itself on its own hotspot.
	paired, _ := LoadPaired()
	hosts := []string{gateway(ctx)}
	for _, p := range paired {
		if h, _, err := net.SplitHostPort(p.Host); err == nil {
			hosts = append(hosts, h)
		}
	}
	for _, h := range hosts {
		if ip := net.ParseIP(h).To4(); ip != nil {
			to = append(to, &net.UDPAddr{IP: ip, Port: DiscoverPort})
		}
	}
	return discover(ctx, wait, wantID, to)
}

func gateway(ctx context.Context) string {
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	return host.Gateway(ctx)
}

func discover(ctx context.Context, wait time.Duration, wantID string, to []*net.UDPAddr) []Found {
	found := []Found{}
	pc, err := net.ListenUDP("udp4", nil)
	if err != nil {
		return found
	}
	defer pc.Close()
	defer context.AfterFunc(ctx, func() { pc.Close() })()

	seen := map[string]bool{}
	end := time.Now().Add(wait)
	buf := make([]byte, 2048)
	for time.Now().Before(end) && ctx.Err() == nil {
		for _, a := range to { // asked again each round, since UDP may be lost
			pc.WriteToUDP([]byte(probe), a)
		}
		round := time.Now().Add(400 * time.Millisecond)
		if round.After(end) {
			round = end
		}
		pc.SetReadDeadline(round)
		for {
			n, from, err := pc.ReadFromUDP(buf)
			if err != nil {
				break
			}
			var f Found
			if json.Unmarshal(buf[:n], &f) != nil || len(f.ID) != 64 || f.Port < 1 || f.Port > 65535 || seen[f.ID] {
				continue
			}
			seen[f.ID] = true
			f.Host = (&net.TCPAddr{IP: from.IP, Port: f.Port}).String()
			found = append(found, f)
			if f.ID == wantID {
				return found
			}
		}
	}
	return found
}

func broadcastAddrs() []*net.UDPAddr {
	out := []*net.UDPAddr{{IP: net.IPv4bcast, Port: DiscoverPort}}
	ifs, _ := net.Interfaces()
	for _, i := range ifs {
		if i.Flags&net.FlagUp == 0 || i.Flags&net.FlagBroadcast == 0 {
			continue
		}
		addrs, _ := i.Addrs()
		for _, a := range addrs {
			n, ok := a.(*net.IPNet)
			if !ok || n.IP.To4() == nil {
				continue
			}
			ip, mask := n.IP.To4(), net.IP(n.Mask).To4()
			if mask == nil {
				continue
			}
			b := make(net.IP, 4)
			for k := range b {
				b[k] = ip[k] | ^mask[k]
			}
			out = append(out, &net.UDPAddr{IP: b, Port: DiscoverPort})
		}
	}
	return out
}

// Paired is a phone this computer may send to. Token is a secret.
type Paired struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Host  string `json:"host"` // last known address
	Token string `json:"token"`
}

func storePath() (string, error) {
	dir := os.Getenv("DROIDDROP_HOME")
	if dir == "" {
		base, err := os.UserConfigDir()
		if err != nil {
			return "", err
		}
		dir = filepath.Join(base, "DroidDrop")
	}
	return filepath.Join(dir, "devices.json"), nil
}

func LoadPaired() ([]Paired, error) {
	p, err := storePath()
	if err != nil {
		return nil, err
	}
	b, err := os.ReadFile(p)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []Paired
	return out, json.Unmarshal(b, &out)
}

// SavePaired adds or replaces one phone.
func SavePaired(d Paired) error {
	return update(d.ID, &d)
}

func Forget(id string) error { return update(id, nil) }

func update(id string, d *Paired) error {
	all, err := LoadPaired()
	if err != nil {
		return err
	}
	out := []Paired{}
	for _, x := range all {
		if x.ID != id {
			out = append(out, x)
		}
	}
	if d != nil {
		out = append(out, *d)
	}
	p, err := storePath()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(out, "", "  ")
	if err != nil {
		return err
	}
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}
