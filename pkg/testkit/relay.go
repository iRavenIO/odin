package testkit

import (
	"io"
	"net"
	"net/url"
	"strings"
	"sync"
	"testing"
)

// Relay stands between a test and one part of the stack, so that the part can be away for one client only. No
// part of the stack is stopped.
type Relay struct {
	// Address is host:port of the relay; it stays the same over Down and Up.
	Address string

	t        testing.TB
	to       string
	mu       sync.Mutex
	listener net.Listener
	open     []net.Conn
}

// NewRelay passes connections on to the part at the address, which is host:port or a URL.
func NewRelay(t testing.TB, to string) *Relay {
	t.Helper()
	if u, err := url.Parse(to); err == nil && u.Host != "" {
		to = u.Host
	}
	r := &Relay{t: t, to: to, Address: "127.0.0.1:0"}
	r.Up()
	t.Cleanup(r.Down)
	return r
}

// Up takes connections again.
func (r *Relay) Up() {
	r.t.Helper()
	l, err := net.Listen("tcp", r.Address)
	if err != nil {
		r.t.Fatalf("relay: %v", err)
	}
	r.mu.Lock()
	r.listener, r.Address = l, l.Addr().String()
	r.mu.Unlock()
	go func() {
		for {
			from, err := l.Accept()
			if err != nil {
				return
			}
			to, err := net.Dial("tcp", r.to)
			r.mu.Lock()
			if err != nil || r.listener != l {
				r.mu.Unlock()
				_ = from.Close()
				continue
			}
			r.open = append(r.open, from, to)
			r.mu.Unlock()
			go pass(to, from)
			go pass(from, to)
		}
	}()
}

func pass(to, from net.Conn) {
	_, _ = io.Copy(to, from)
	_ = to.Close()
}

// Down ends every connection and takes no new one, as a part that has stopped does.
func (r *Relay) Down() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.listener != nil {
		_ = r.listener.Close()
		r.listener = nil
	}
	for _, c := range r.open {
		_ = c.Close()
	}
	r.open = nil
}

// URL is the address of the part with the relay's host and port in it: the name and password stay.
func (r *Relay) URL(part string) string {
	r.t.Helper()
	u, err := url.Parse(part)
	if err != nil || u.Host == "" {
		r.t.Fatalf("relay: not a URL")
	}
	u.Host = r.Address
	return u.String()
}

// Relays puts a relay before every node of a list of URLs, as a cluster is named, and gives the list through them.
func Relays(t testing.TB, list string) (string, []*Relay) {
	t.Helper()
	var (
		out  []string
		ways []*Relay
	)
	for _, part := range strings.Split(list, ",") {
		way := NewRelay(t, part)
		out, ways = append(out, way.URL(part)), append(ways, way)
	}
	return strings.Join(out, ","), ways
}
