// Package testkit is for tests only: a clock that is set by hand, credentials that a test verifier trusts, fakes of
// the stores, and connections to the development stack.
package testkit

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/iRavenIO/odin/pkg/cache"
	"github.com/iRavenIO/odin/pkg/errs"
	"github.com/iRavenIO/odin/pkg/queue"
)

// FakeClock stands still until it is moved.
type FakeClock struct {
	mu sync.Mutex
	t  time.Time
}

// Clock makes a FakeClock.
func Clock(t time.Time) *FakeClock { return &FakeClock{t: t} }

// Now returns the time it was set to.
func (c *FakeClock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }

// Add moves the clock.
func (c *FakeClock) Add(d time.Duration) { c.mu.Lock(); defer c.mu.Unlock(); c.t = c.t.Add(d) }

// FakeCache is a cache in memory. Of scripts it knows only cache.IfSame: what depends on another is an integration test.
type FakeCache struct {
	clock *FakeClock
	mu    sync.Mutex
	m     map[string]entry
	down  bool
}

type entry struct {
	value string
	set   map[string]bool
	until time.Time
}

var _ cache.Client = (*FakeCache)(nil)

// Cache makes a FakeCache whose lives end by the clock.
func Cache(c *FakeClock) *FakeCache { return &FakeCache{clock: c, m: map[string]entry{}} }

// SetDown makes every call fail as if the cache did not answer.
func (f *FakeCache) SetDown(down bool) { f.mu.Lock(); defer f.mu.Unlock(); f.down = down }

// Life returns how long a key still lives; 0 for one without an end, and false for one that is absent.
func (f *FakeCache) Life(key string) (time.Duration, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	e, ok := f.live(key)
	if !ok || e.until.IsZero() {
		return 0, ok
	}
	return e.until.Sub(f.clock.Now()), true
}

func (f *FakeCache) live(key string) (entry, bool) {
	e, ok := f.m[key]
	if ok && !e.until.IsZero() && !f.clock.Now().Before(e.until) {
		delete(f.m, key)
		return entry{}, false
	}
	return e, ok
}

func (f *FakeCache) end(life time.Duration) time.Time {
	if life <= 0 {
		return time.Time{}
	}
	return f.clock.Now().Add(life)
}

func (f *FakeCache) do(ctx context.Context, fn func() error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.down {
		return errs.New("cache_unavailable")
	}
	return fn()
}

// Get reads a value.
func (f *FakeCache) Get(ctx context.Context, key string) (v string, ok bool, err error) {
	err = f.do(ctx, func() error { e, found := f.live(key); v, ok = e.value, found; return nil })
	return
}

// GetDel reads a value and removes it.
func (f *FakeCache) GetDel(ctx context.Context, key string) (v string, ok bool, err error) {
	err = f.do(ctx, func() error { e, found := f.live(key); v, ok = e.value, found; delete(f.m, key); return nil })
	return
}

// Set writes a value.
func (f *FakeCache) Set(ctx context.Context, key, value string, life time.Duration) error {
	return f.do(ctx, func() error { f.m[key] = entry{value: value, until: f.end(life)}; return nil })
}

// SetNX writes a value if the key is absent.
func (f *FakeCache) SetNX(ctx context.Context, key, value string, life time.Duration) (done bool, err error) {
	err = f.do(ctx, func() error {
		if _, ok := f.live(key); !ok {
			f.m[key], done = entry{value: value, until: f.end(life)}, true
		}
		return nil
	})
	return
}

// Del removes a key.
func (f *FakeCache) Del(ctx context.Context, key string) error {
	return f.do(ctx, func() error { delete(f.m, key); return nil })
}

// Incr adds one.
func (f *FakeCache) Incr(ctx context.Context, key string, life time.Duration) (n int64, err error) {
	err = f.do(ctx, func() error {
		e, ok := f.live(key)
		if !ok {
			e = entry{value: "0", until: f.end(life)}
		}
		if n, err = strconv.ParseInt(e.value, 10, 64); err != nil {
			return errs.New("cache_unavailable")
		}
		n++
		e.value = strconv.FormatInt(n, 10)
		f.m[key] = e
		return nil
	})
	return
}

// Expire sets a key's life.
func (f *FakeCache) Expire(ctx context.Context, key string, life time.Duration) error {
	return f.do(ctx, func() error {
		if e, ok := f.live(key); ok {
			e.until = f.end(life)
			f.m[key] = e
		}
		return nil
	})
}

// SAdd adds to a set.
func (f *FakeCache) SAdd(ctx context.Context, key string, members ...string) error {
	return f.do(ctx, func() error {
		e, ok := f.live(key)
		if !ok {
			e.set = map[string]bool{}
		}
		for _, m := range members {
			e.set[m] = true
		}
		f.m[key] = e
		return nil
	})
}

// SRem takes from a set.
func (f *FakeCache) SRem(ctx context.Context, key string, members ...string) error {
	return f.do(ctx, func() error {
		e, _ := f.live(key)
		for _, m := range members {
			delete(e.set, m)
		}
		if e.set != nil && len(e.set) == 0 {
			delete(f.m, key)
		}
		return nil
	})
}

// SMembers lists a set.
func (f *FakeCache) SMembers(ctx context.Context, key string) (out []string, err error) {
	err = f.do(ctx, func() error {
		e, _ := f.live(key)
		for m := range e.set {
			out = append(out, m)
		}
		slices.Sort(out)
		return nil
	})
	return
}

// Run does what cache.SetIf and cache.DelIf ask for, and refuses every other script.
func (f *FakeCache) Run(ctx context.Context, s *cache.Script, keys []string, args ...any) (any, error) {
	if s != cache.IfSame {
		return nil, errors.New("testkit: a script needs the development stack")
	}
	done := int64(0)
	err := f.do(ctx, func() error {
		if e, ok := f.live(keys[0]); !ok || e.value != args[0] {
			return nil
		}
		done = 1
		if life := args[1].(int64); life > 0 {
			f.m[keys[0]] = entry{value: args[2].(string), until: f.end(time.Duration(life) * time.Millisecond)}
		} else {
			delete(f.m, keys[0])
		}
		return nil
	})
	return done, err
}

// Ping answers unless the cache is down.
func (f *FakeCache) Ping(ctx context.Context) error { return f.do(ctx, func() error { return nil }) }

// Close does nothing.
func (f *FakeCache) Close() error { return nil }

// Sent is a message that a test's subject published.
type Sent struct {
	Subject string
	queue.Message
}

// FakeQueue keeps what is published.
type FakeQueue struct {
	tenant string
	clock  *FakeClock
	mu     sync.Mutex
	sent   []Sent
	down   bool
}

var _ queue.Publisher = (*FakeQueue)(nil)

// Queue makes a FakeQueue.
func Queue(tenant string, c *FakeClock) *FakeQueue { return &FakeQueue{tenant: tenant, clock: c} }

// SetDown makes publishing fail as if the queue did not answer.
func (f *FakeQueue) SetDown(down bool) { f.mu.Lock(); defer f.mu.Unlock(); f.down = down }

// Publish keeps the message.
func (f *FakeQueue) Publish(_ context.Context, subject string, actor queue.Actor, data any) error {
	m, err := queue.Envelope(f.tenant, subject, actor, data, f.clock.Now())
	if err != nil {
		return err
	}
	return f.keep(subject, m)
}

// PublishTold keeps the message with what it is about and what caused it.
func (f *FakeQueue) PublishTold(_ context.Context, subject string, actor queue.Actor, data any, told queue.Told) error {
	m, err := queue.EnvelopeTold(f.tenant, subject, actor, data, told, f.clock.Now())
	if err != nil {
		return err
	}
	return f.keep(subject, m)
}

// Send keeps a message that was made before. A second one with its id is the same message.
func (f *FakeQueue) Send(_ context.Context, m queue.Message) error { return f.keep("odin."+m.Type, m) }

func (f *FakeQueue) keep(subject string, m queue.Message) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.down {
		return errs.New("queue_unavailable")
	}
	if !slices.ContainsFunc(f.sent, func(s Sent) bool { return s.Message.ID == m.ID }) {
		f.sent = append(f.sent, Sent{subject, m})
	}
	return nil
}

// Sent returns what was published on a subject, or everything for an empty one.
func (f *FakeQueue) Sent(subject string) []Sent {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []Sent
	for _, s := range f.sent {
		if subject == "" || s.Subject == subject {
			out = append(out, s)
		}
	}
	return out
}

var _ cache.Lister = (*FakeCache)(nil)

// Keys returns the live keys that begin with prefix.
func (f *FakeCache) Keys(_ context.Context, prefix string) (out []string, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.down {
		return nil, errs.New("cache_unavailable")
	}
	for k := range f.m {
		if _, ok := f.live(k); ok && strings.HasPrefix(k, prefix) {
			out = append(out, k)
		}
	}
	return out, nil
}

// HSet sets one field of a hash, kept as an entry of its own.
func (f *FakeCache) HSet(ctx context.Context, key, field, value string) error {
	return f.Set(ctx, key+"\x00"+field, value, 0)
}

// HGetAll returns every field of a hash.
func (f *FakeCache) HGetAll(ctx context.Context, key string) (map[string]string, error) {
	keys, err := f.Keys(ctx, key+"\x00")
	out := map[string]string{}
	for _, k := range keys {
		v, ok, e := f.Get(ctx, k)
		if e != nil {
			return nil, e
		}
		if ok {
			out[strings.TrimPrefix(k, key+"\x00")] = v
		}
	}
	return out, err
}

// HDel removes fields of a hash.
func (f *FakeCache) HDel(ctx context.Context, key string, fields ...string) error {
	for _, field := range fields {
		if err := f.Del(ctx, key+"\x00"+field); err != nil {
			return err
		}
	}
	return nil
}

// Time is the fake clock's.
func (f *FakeCache) Time(context.Context) (time.Time, error) { return f.clock.Now(), nil }
