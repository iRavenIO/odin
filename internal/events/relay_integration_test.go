//go:build integration

package events

import (
	"io"
	"net"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
)

// relay stands between the service and the trace store, so that a test can take the store away without touching
// the server that others use.
type relay struct {
	t           *testing.T
	to, address string
	mu          sync.Mutex
	listener    net.Listener
	open        []net.Conn
	silent      bool
	whileSilent chan struct{}
}

func newRelay(t *testing.T, to string) *relay {
	t.Helper()
	r := &relay{t: t, to: to, address: "127.0.0.1:0", whileSilent: make(chan struct{}, 1)}
	r.up()
	t.Cleanup(r.down)
	return r
}

func (r *relay) up() {
	r.t.Helper()
	l, err := net.Listen("tcp", r.address)
	require.NoError(r.t, err)
	r.mu.Lock()
	r.listener, r.address = l, l.Addr().String()
	r.mu.Unlock()
	go func() {
		for {
			in, err := l.Accept()
			if err != nil {
				return
			}
			out, err := net.Dial("tcp", r.to)
			if err != nil {
				_ = in.Close()
				continue
			}
			r.mu.Lock()
			r.open = append(r.open, in, out)
			r.mu.Unlock()
			go r.copy(out, in, true)
			go r.copy(in, out, false)
		}
	}()
}

// copy moves bytes. While the relay is silent nothing goes either way, and a byte of the client is noted.
func (r *relay) copy(to, from net.Conn, client bool) {
	defer func() { _ = to.Close() }()
	b := make([]byte, 32<<10)
	for {
		n, err := from.Read(b)
		r.mu.Lock()
		silent := r.silent
		r.mu.Unlock()
		if silent && n > 0 {
			if client {
				select {
				case r.whileSilent <- struct{}{}:
				default:
				}
			}
		} else if _, werr := to.Write(b[:n]); werr != nil {
			return
		}
		if err != nil {
			if err != io.EOF {
				_ = from.Close()
			}
			return
		}
	}
}

// hush makes the store silent: it takes what it is given and never answers.
func (r *relay) hush() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.silent = true
}

func (r *relay) down() {
	r.mu.Lock()
	defer r.mu.Unlock()
	_ = r.listener.Close()
	for _, c := range r.open {
		_ = c.Close()
	}
	r.open = nil
}
