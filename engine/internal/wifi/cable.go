package wifi

import (
	"context"
	"errors"
	"net"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"droiddrop/internal/adb"
)

// A phone that is plugged in while files go to it over Wi-Fi gets some of them
// through the cable. adb connects to the app on the phone, so this is the same
// protocol, with the same check that it is the right phone, and either side
// can carry on with what the other one started.

const (
	cableLanes = 2
	// adb takes in far more than the cable carries, so each connection stays
	// at most this far ahead of the phone's answers.
	cableAhead = 32 << 20
)

var cableEvery = 3 * time.Second // shorter in tests

// openCable signs in to the app on a phone that is plugged in.
func (s *Sender) openCable(ctx context.Context, serial string) (*conn, reply, error) {
	port := Port
	if _, p, err := net.SplitHostPort(s.addr()); err == nil {
		if n, err := strconv.Atoi(p); err == nil {
			port = n
		}
	}
	nc, err := adb.Dial(ctx, serial, port)
	if err != nil {
		return nil, reply{}, err
	}
	return signIn(ctx, nc, s.Phone, s.Dest)
}

// findCable looks for the phone among those that are plugged in. others are
// known to be different phones.
func (s *Sender) findCable(ctx context.Context, others map[string]bool) (string, *conn, reply) {
	here := map[string]bool{}
	for _, serial := range adb.Plugged(ctx) {
		here[serial] = true
		if others[serial] || slices.Contains(s.NotUSB, serial) || adb.Wireless(serial) || strings.HasPrefix(serial, "emulator-") {
			continue
		}
		c, hello, err := s.openCable(ctx, serial)
		if err == nil {
			return serial, c, hello
		}
		var no refused
		if errors.Is(err, errWrongDevice) || errors.As(err, &no) {
			others[serial] = true
		}
	}
	for serial := range others {
		if !here[serial] {
			delete(others, serial) // unplugged, so ask again next time
		}
	}
	return "", nil, reply{}
}

// useCable sends over the cable whenever the phone is plugged in.
func (s *Sender) useCable(ctx context.Context, q *queue, fail func(error)) {
	others := map[string]bool{}
	for {
		if serial, first, hello := s.findCable(ctx, others); first != nil {
			s.cable.Store(&serial)
			s.Rep.SetNote("") // it is not lost any more
			var wg sync.WaitGroup
			for i := range cableLanes {
				wg.Add(1)
				go func() {
					defer wg.Done()
					c, hello := first, hello
					if i > 0 {
						var err error
						if c, hello, err = s.openCable(ctx, serial); err != nil {
							return
						}
					}
					if err := s.lane(ctx, q, c, hello); err != nil {
						fail(err)
					}
				}()
			}
			wg.Wait()
			s.cable.Store(nil)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(cableEvery):
		}
	}
}

// lane sends over one connection through the cable, until it breaks.
func (s *Sender) lane(ctx context.Context, q *queue, c *conn, hello reply) error {
	w := s.session(hello)
	w.ahead = cableAhead
	defer w.stream.Close()
	defer c.close()
	s.route(q, 0, 1)
	defer s.route(q, 0, -1)
	w.run(ctx, c, q)
	return q.giveBack(w.redo)
}

// route keeps count of the connections of each kind, to say which are in use.
func (s *Sender) route(q *queue, wifi, cable int) {
	s.routes.Lock()
	defer s.routes.Unlock()
	s.onWifi += wifi
	s.onCable += cable
	switch {
	case q.finished(): // they close one by one, which means nothing
	case s.onCable == 0:
		s.Rep.SetOver("")
	case s.onWifi == 0:
		s.Rep.SetOver("usb")
	default:
		s.Rep.SetOver("both")
	}
}
