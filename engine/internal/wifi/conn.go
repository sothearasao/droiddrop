// Package wifi talks to the DroidDrop Android app. See docs/protocol.md.
package wifi

import (
	"bufio"
	"context"
	"crypto/hmac"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"time"

	"droiddrop/internal/local"
)

const (
	Port         = 47474
	DiscoverPort = 47475
	maxFrame     = 4 << 20
)

var ioTimeout = 90 * time.Second // shorter in tests

// timeoutConn fails a read or write that makes no progress, such as when the
// phone leaves the network.
type timeoutConn struct{ net.Conn }

func (c timeoutConn) Read(p []byte) (int, error) {
	c.SetReadDeadline(time.Now().Add(ioTimeout))
	return c.Conn.Read(p)
}

func (c timeoutConn) Write(p []byte) (int, error) {
	c.SetWriteDeadline(time.Now().Add(ioTimeout))
	n, err := c.Conn.Write(p)
	if err == nil {
		// The phone is taking data, so it is there, even if its answers come later.
		c.SetReadDeadline(time.Now().Add(ioTimeout))
	}
	return n, err
}

type conn struct {
	tls *tls.Conn
	r   *bufio.Reader
	w   *bufio.Writer
	id  string // hex SHA-256 of the phone's certificate
	raw []byte // the same, as bytes
}

var errWrongDevice = errors.New("this is not the phone you paired with; pair again if you reinstalled the app")

// dial connects. With pin set, only the phone with that id is accepted.
func dial(ctx context.Context, addr, pin string) (*conn, error) {
	nc, err := (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, err
	}
	return secure(ctx, nc, pin)
}

// secure starts the encrypted connection. See dial.
func secure(ctx context.Context, nc net.Conn, pin string) (*conn, error) {
	c := &conn{}
	c.tls = tls.Client(timeoutConn{nc}, &tls.Config{
		MinVersion: tls.VersionTLS13,
		// There is no certificate authority here. The certificate is checked
		// against the pin below or, when pairing, by the proof that covers it.
		InsecureSkipVerify: true,
		VerifyConnection: func(st tls.ConnectionState) error {
			sum := sha256.Sum256(st.PeerCertificates[0].Raw)
			c.raw, c.id = sum[:], hex.EncodeToString(sum[:])
			if pin != "" && subtle.ConstantTimeCompare([]byte(pin), []byte(c.id)) != 1 {
				return errWrongDevice
			}
			return nil
		},
	})
	hctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := c.tls.HandshakeContext(hctx); err != nil {
		nc.Close()
		return nil, err
	}
	c.r = bufio.NewReaderSize(c.tls, 64<<10)
	c.w = bufio.NewWriterSize(c.tls, 256<<10)
	return c, nil
}

func (c *conn) close() { c.tls.NetConn().Close() }

func (c *conn) send(v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	var n [4]byte
	binary.BigEndian.PutUint32(n[:], uint32(len(b)))
	c.w.Write(n[:])
	_, err = c.w.Write(b)
	return err
}

type reply struct {
	OK    bool   `json:"ok"`
	Error string `json:"error"`
	Proof string `json:"proof"`
	Token string `json:"token"`
	Free  int64  `json:"free"`
	Total int64  `json:"total"`

	Version int      `json:"version"`
	Folders []string `json:"folders"`
	Hashes  []string `json:"hashes"`

	Entries []Entry      `json:"entries"`
	Offers  []local.File `json:"offers"`
	More    bool         `json:"more"`
	Batch   int          `json:"batch"`
	Asks    []question   `json:"asks"`
	Files   []struct {
		State  string `json:"state"`
		Chunks []int  `json:"chunks"`
	} `json:"files"`
}

// refused is an answer from the phone, as opposed to a broken connection.
type refused struct{ msg string }

func (e refused) Error() string { return e.msg }

func (c *conn) recv() (reply, error) {
	var r reply
	var n [4]byte
	if _, err := io.ReadFull(c.r, n[:]); err != nil {
		return r, err
	}
	size := binary.BigEndian.Uint32(n[:])
	if size > maxFrame {
		return r, errors.New("the phone sent an invalid reply")
	}
	b := make([]byte, size)
	if _, err := io.ReadFull(c.r, b); err != nil {
		return r, err
	}
	if err := json.Unmarshal(b, &r); err != nil {
		return r, err
	}
	if !r.OK {
		return r, refused{r.Error}
	}
	return r, nil
}

func (c *conn) call(v any) (reply, error) {
	if err := c.send(v); err != nil {
		return reply{}, err
	}
	if err := c.w.Flush(); err != nil {
		return reply{}, err
	}
	return c.recv()
}

var errOldApp = errors.New("this needs DroidDrop 0.2.0 or later on the phone; please update the Android app")

// open connects to a paired phone and signs in. dest is a folder in shared
// storage, or "" for the app's own choice.
func open(ctx context.Context, addr string, p Paired, dest string) (*conn, reply, error) {
	c, err := dial(ctx, addr, p.ID)
	if err != nil {
		return nil, reply{}, err
	}
	return c.signIn(ctx, p, dest)
}

// signIn does the same over a connection that is there already.
func signIn(ctx context.Context, nc net.Conn, p Paired, dest string) (*conn, reply, error) {
	c, err := secure(ctx, nc, p.ID) // the token goes only to the phone it is for
	if err != nil {
		return nil, reply{}, err
	}
	return c.signIn(ctx, p, dest)
}

func (c *conn) signIn(ctx context.Context, p Paired, dest string) (*conn, reply, error) {
	defer context.AfterFunc(ctx, c.close)()
	r, err := c.call(map[string]any{"type": "session", "token": p.Token, "dest": dest})
	if err == nil && dest != "" && r.Version < 2 {
		err = errOldApp // an old app would quietly use its own folder
	}
	if err != nil {
		c.close()
		return nil, r, err
	}
	return c, r, nil
}

// Pair exchanges the code shown on the phone for a stored token.
func Pair(ctx context.Context, host, code, macName string) (Paired, error) {
	addr := withPort(host)
	c, err := dial(ctx, addr, "")
	if err != nil {
		return Paired{}, fmt.Errorf("could not reach the phone at %s: %w", addr, err)
	}
	defer c.close()
	nonce := make([]byte, 16)
	rand.Read(nonce)
	key, err := pairKey(code, c.raw, nonce)
	if err != nil {
		return Paired{}, err
	}
	r, err := c.call(map[string]any{"type": "pair", "name": macName,
		"nonce": hex.EncodeToString(nonce), "proof": hex.EncodeToString(mac(key, "client"))})
	if err != nil {
		return Paired{}, err
	}
	got, _ := hex.DecodeString(r.Proof)
	if !hmac.Equal(got, mac(key, "server")) {
		return Paired{}, errors.New("the phone could not prove it knows the code; not paired")
	}
	return Paired{ID: c.id, Token: r.Token, Host: addr}, nil
}

func pairKey(code string, cert, nonce []byte) ([]byte, error) {
	code = strings.ToUpper(strings.NewReplacer("-", "", " ", "").Replace(code))
	return pbkdf2.Key(sha256.New, code, append(append([]byte{}, cert...), nonce...), 100_000, 32)
}

func mac(key []byte, msg string) []byte {
	h := hmac.New(sha256.New, key)
	h.Write([]byte(msg))
	return h.Sum(nil)
}

// line is a connection for one request at a time that reconnects when needed.
type line struct {
	s     *Sender
	c     *conn
	hello reply
}

func (l *line) close() {
	if l.c != nil {
		l.c.close()
		l.c = nil
	}
}

func (l *line) call(ctx context.Context, req any) (reply, error) {
	for try := 1; ; try++ {
		var r reply
		var err error
		if l.c == nil {
			l.c, l.hello, err = open(ctx, l.s.addr(), l.s.Phone, l.s.Dest)
			if serial := l.s.cable.Load(); err != nil && serial != nil {
				if c, hello, cerr := l.s.openCable(ctx, *serial); cerr == nil {
					l.c, l.hello, err = c, hello, nil
				}
			}
		}
		if err == nil {
			stop := context.AfterFunc(ctx, l.c.close)
			r, err = l.c.call(req)
			stop()
		}
		var no refused
		if err == nil || errors.As(err, &no) {
			return r, err
		}
		l.close()
		if ctx.Err() != nil {
			return r, context.Cause(ctx)
		}
		if try >= attempts || errors.Is(err, errWrongDevice) || errors.Is(err, errOldApp) {
			return r, fmt.Errorf("lost the connection to the phone: %w", err)
		}
		if try > 1 {
			l.s.refind(ctx)
		}
		if !sleep(ctx, try) {
			return r, context.Cause(ctx)
		}
	}
}

// Relative turns a folder given as a full path into one within shared storage.
func Relative(dest string) (string, error) {
	for _, p := range []string{"/sdcard", "/storage/emulated/0"} {
		if dest == p {
			return "", errors.New("over Wi-Fi, choose a folder inside the phone's storage")
		}
		dest = strings.TrimPrefix(dest, p+"/")
	}
	if strings.HasPrefix(dest, "/") {
		return "", errors.New("over Wi-Fi, the folder must be in the phone's shared storage, for example Movies")
	}
	return strings.Trim(dest, "/"), nil
}

// Folders lists the folders inside dir in the phone's shared storage.
func Folders(ctx context.Context, addr string, p Paired, dir string) ([]string, error) {
	c, hello, err := open(ctx, addr, p, "")
	if err != nil {
		return nil, fmt.Errorf("could not connect to the phone: %w", err)
	}
	defer c.close()
	if hello.Version < 2 {
		return nil, errOldApp
	}
	r, err := c.call(map[string]any{"type": "list", "path": dir})
	return r.Folders, err
}

func withPort(host string) string {
	if _, _, err := net.SplitHostPort(host); err == nil {
		return host
	}
	return net.JoinHostPort(strings.Trim(host, "[]"), fmt.Sprint(Port))
}
