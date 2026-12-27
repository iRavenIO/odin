package settings

import (
	"bytes"
	"context"
	"errors"
	"sync"
	"time"
)

// holdFor is the longest a plain secret is kept.
const holdFor = 60 * time.Second

// ErrNotSet is the answer for a secret that nobody has set.
var ErrNotSet = errors.New("settings: the secret is not set")

var errNoOpener = errors.New("settings: the program was given nothing that opens secrets")

// Opener opens a sealed value. *sealer.Sealer is one.
type Opener interface {
	Open(ctx context.Context, key, sealed, aad string) ([]byte, error)
}

type held struct {
	value []byte
	at    time.Time
}

// OpenWith gives the set what opens its secrets. It is called before Start.
func (s *Set) OpenWith(o Opener) *Set {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.opener = o
	return s
}

// drop wipes a plain value. The caller holds the lock.
func (s *Set) drop(name string) {
	if h, ok := s.plain[name]; ok {
		clear(h.value)
		delete(s.plain, name)
	}
}

// forget wipes every plain value held for the given time or longer.
func (s *Set) forget(age time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.clock.Now()
	for name, h := range s.plain {
		if now.Sub(h.at) >= age {
			s.drop(name)
		}
	}
}

// Secret returns a copy of the opened value of a secret, or ErrNotSet. The caller wipes it when it is done.
func (s *Set) Secret(ctx context.Context, name string) ([]byte, error) {
	s.mu.Lock()
	if d, ok := s.defs[name]; !ok || d.Type != "secret" {
		s.mu.Unlock()
		undeclared(name)
		return nil, ErrNotSet
	}
	one := s.opening[name]
	if one == nil {
		one = &sync.Mutex{}
		s.opening[name] = one
	}
	s.mu.Unlock()

	// One caller opens; the others wait and take what it opened.
	one.Lock()
	defer one.Unlock()
	for {
		s.mu.Lock()
		if h, ok := s.plain[name]; ok && s.clock.Now().Sub(h.at) < holdFor {
			out := bytes.Clone(h.value)
			s.mu.Unlock()
			return out, nil
		}
		s.drop(name)
		sealed, opener := s.state[name].sealed, s.opener
		s.mu.Unlock()
		if sealed == "" {
			return nil, ErrNotSet
		}
		if opener == nil {
			return nil, errNoOpener
		}
		// The key and the bound text are those the config service sealed with.
		value, err := opener.Open(ctx, "odin-"+s.product+"-settings", sealed, "settings/"+name)
		if err != nil {
			return nil, err
		}
		s.mu.Lock()
		if s.state[name].sealed == sealed {
			s.plain[name] = &held{value: value, at: s.clock.Now()}
			out := bytes.Clone(value)
			s.mu.Unlock()
			return out, nil
		}
		// It changed while it was opened.
		s.mu.Unlock()
		clear(value)
	}
}
