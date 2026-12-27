// Package resources tests the outside systems of an installation: one tester for each. A test changes
// nothing lasting, takes ten seconds at most, and tells a cause, never the system's own words.
package resources

import (
	"context"
	"crypto/x509"
	"errors"
	"net"
	"sync"
	"time"

	"github.com/iRavenIO/odin/pkg/netguard"
)

// The causes of a failed test.
const (
	NoAddress        = "no_address"
	Refused          = "refused"
	WrongCredentials = "wrong_credentials"
	Timeout          = "timeout"
	NotAllowed       = "not_allowed"
)

// limit is how long a test takes at most, the removing of what it made included.
const limit = 10 * time.Second

// DialFunc makes a connection.
type DialFunc = func(ctx context.Context, network, address string) (net.Conn, error)

// Tester tests the resources. The zero value, with Boot set, is what the program uses.
type Tester struct {
	// Databases are those the trace store test tries, by the names the installation gives them.
	Databases []string
	// Dial gives what connects to an address a person typed; plain says that the connection stays without TLS.
	// nil is netguard, which is what the program uses: only a test sets this.
	Dial func(allowPrivate, plain bool) DialFunc
	// Roots are the certificates that are trusted; nil is the system's.
	Roots *x509.CertPool
	// Limit replaces ten seconds in a test.
	Limit time.Duration
	Boot  Boot
}

func guarded(allowPrivate, plain bool) DialFunc {
	if plain {
		return netguard.PlainDialer(allowPrivate).DialContext
	}
	return netguard.Dialer(allowPrivate).DialContext
}

// probe is one run of one test.
type probe struct {
	ctx, after context.Context // the steps of the test, and the removing after them
	stop       context.CancelFunc

	mu        sync.Mutex
	dialErr   error
	connected bool
}

// Bound is the time within which every test has ended, with a tenth for what a library does after it.
func (t *Tester) Bound() time.Duration {
	total := t.total()
	return total + total/10
}

func (t *Tester) total() time.Duration {
	if t.Limit == 0 {
		return limit
	}
	return t.Limit
}

// run gives the steps four fifths of the time and the removing the rest. A caller who goes away stops neither,
// so that nothing is left behind.
func (t *Tester) run(ctx context.Context, f func(p *probe) (string, error)) (cause string) {
	all, end := context.WithTimeout(context.WithoutCancel(ctx), t.total())
	defer end()
	p := &probe{after: all}
	p.ctx, p.stop = context.WithTimeout(all, t.total()*4/5)
	defer p.stop()
	cause, err := f(p)
	if err == nil && cause == "" {
		return ""
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	var timed net.Error
	switch {
	case errors.Is(p.dialErr, netguard.ErrNotAllowed):
		return NotAllowed
	case errors.As(p.dialErr, &timed) && timed.Timeout():
		return Timeout
	case p.dialErr != nil:
		return NoAddress
	case errors.Is(p.ctx.Err(), context.DeadlineExceeded), errors.Is(err, context.DeadlineExceeded):
		return Timeout
	case cause != "":
		return cause
	}
	return Refused
}

// dialer is what a library connects with. A connection that cannot be made ends the steps at once, so that no
// library tries again and again, and a connection is closed when its part of the test is over.
func (t *Tester) dialer(p *probe, allowPrivate, plain bool) DialFunc {
	dial := t.Dial
	if dial == nil {
		dial = guarded
	}
	raw := dial(allowPrivate, plain)
	return func(ctx context.Context, network, address string) (net.Conn, error) {
		conn, err := raw(ctx, network, address)
		p.mu.Lock()
		defer p.mu.Unlock()
		if err != nil {
			// A dial that the end of the steps cut off says nothing about the address.
			if p.ctx.Err() == nil || errors.Is(err, netguard.ErrNotAllowed) {
				p.dialErr = err
				p.stop()
			}
			return nil, err
		}
		p.dialErr, p.connected = nil, true
		phase := p.ctx
		if phase.Err() != nil {
			phase = p.after
		}
		context.AfterFunc(phase, func() { _ = conn.Close() })
		return conn, nil
	}
}

func (p *probe) reached() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.connected
}
