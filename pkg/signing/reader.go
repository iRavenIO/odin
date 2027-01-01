package signing

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"sync"
	"time"

	"github.com/iRavenIO/odin/pkg/cache"
	"github.com/iRavenIO/odin/pkg/clock"
	"github.com/iRavenIO/odin/pkg/logx"
	"github.com/iRavenIO/odin/pkg/sealer"
)

// ErrNoKey is a key that is unknown, ended or revoked, or whose owner is gone. It is one error, so that a caller
// cannot tell which ids exist. The service answers it as it answers a wrong signature.
var ErrNoKey = errors.New("signing: there is no such key")

const (
	// kept is how long an opened secret stays in memory. A key that was revoked is refused that much later at most.
	kept = 60 * time.Second
	// most is how many opened secrets are in memory at once.
	most = 10000
	// noted is how often the use of one key is written to the cache.
	noted = time.Hour
	// usedLife is how long a note of use stays for Heimdall to copy.
	usedLife = 90000 * time.Second
	// told bounds the log of secrets that do not open.
	told = time.Minute
)

// Sealer opens what Heimdall sealed. *sealer.Sealer is one, with the service's role at the key service.
type Sealer interface {
	Open(ctx context.Context, key, sealed, aad string) ([]byte, error)
}

// Reader reads the signing keys of one service.
type Reader struct {
	cache   cache.Client
	sealer  Sealer
	service string
	clock   clock.Clock

	mu     sync.Mutex
	open   map[string]*opened // by public id
	used   map[string]time.Time
	toldAt time.Time
}

// opened is a key in memory.
type opened struct {
	key   Key
	until time.Time
}

// Open makes the reader of a service. The sealer has the role of that service.
func Open(c cache.Client, s Sealer, service string) (*Reader, error) {
	switch {
	case c == nil:
		return nil, errors.New("signing: there is no cache")
	case s == nil:
		return nil, errors.New("signing: there is no sealer")
	case !ValidService(service):
		return nil, errors.New("signing: the service is not the name of a product")
	}
	return &Reader{cache: c, sealer: s, service: service, clock: clock.System{}, open: map[string]*opened{}, used: map[string]time.Time{}}, nil
}

// WithClock gives the reader another clock, for a test.
func (r *Reader) WithClock(c clock.Clock) *Reader {
	r.clock = c
	return r
}

// Key gives the key with a public id. Unknown, ended and revoked are ErrNoKey. Any other error is a store or a key
// service that did not answer: nothing is known of the key then, and the service answers that it is not available.
//
// The secret is opened once and kept for at most 60 seconds, so a key that Heimdall removed is refused within that
// time. The Key that is returned has bytes of its own.
func (r *Reader) Key(ctx context.Context, publicID string) (Key, error) {
	if !ValidPublicID(publicID) {
		return Key{}, ErrNoKey
	}
	now := r.clock.Now()
	if k, ok := r.remembered(publicID, now); ok {
		return k, nil
	}
	value, found, err := r.cache.Get(ctx, Entry(r.service, publicID))
	if err != nil {
		return Key{}, err
	}
	var rec Record
	if !found || json.Unmarshal([]byte(value), &rec) != nil || !rec.usable() || now.UnixMilli() >= rec.ExpiresAt {
		return Key{}, ErrNoKey
	}
	secret, err := r.sealer.Open(ctx, SealKey(r.service), rec.Sealed, AAD(rec.ID, rec.Owner, rec.Use))
	if errors.Is(err, sealer.ErrOpen) || err == nil && len(secret) == 0 {
		// A record that somebody wrote, or moved to another key, owner or use. The log tells it apart from a key that
		// is unknown; the caller cannot. A role that may not open is another error: the key service refused.
		r.tell(ctx, now)
		return Key{}, ErrNoKey
	}
	if err != nil {
		return Key{}, err
	}
	k := Key{ID: rec.ID, PublicID: publicID, Owner: rec.Owner, OwnerKind: rec.OwnerKind, Use: rec.Use,
		Expires: time.UnixMilli(rec.ExpiresAt).UTC(), secret: secret, reader: r}
	r.keep(k, now)
	return k.own(), nil
}

// own gives the key with a copy of the secret.
func (k Key) own() Key {
	k.secret = bytes.Clone(k.secret)
	return k
}

// remembered gives a key from memory. One whose time there or whose own time is over leaves, and is wiped.
func (r *Reader) remembered(publicID string, now time.Time) (Key, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	o, ok := r.open[publicID]
	if !ok {
		return Key{}, false
	}
	if !now.Before(o.until) || !now.Before(o.key.Expires) || now.Before(o.until.Add(-kept)) {
		r.leave(publicID)
		return Key{}, false
	}
	return o.key.own(), true
}

// leave removes a key from memory and wipes its secret. The caller holds the lock.
func (r *Reader) leave(publicID string) {
	if o, ok := r.open[publicID]; ok {
		o.key.Wipe()
		delete(r.open, publicID)
	}
}

// keep puts a key into memory. At the bound the ones whose time is over leave, and then the one that is there longest.
func (r *Reader) keep(k Key, now time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.leave(k.PublicID)
	if len(r.open) >= most {
		oldest := ""
		for id, o := range r.open {
			if !now.Before(o.until) {
				r.leave(id)
			} else if oldest == "" || o.until.Before(r.open[oldest].until) {
				oldest = id
			}
		}
		if len(r.open) >= most {
			r.leave(oldest)
		}
	}
	r.open[k.PublicID] = &opened{key: k, until: now.Add(kept)}
}

// tell logs, at most once a minute, that a secret did not open.
func (r *Reader) tell(ctx context.Context, now time.Time) {
	r.mu.Lock()
	quiet := !r.toldAt.IsZero() && now.Sub(r.toldAt) < told && !now.Before(r.toldAt)
	if !quiet {
		r.toldAt = now
	}
	r.mu.Unlock()
	if !quiet {
		logx.Event(ctx, "signing.secret_not_opened", logx.ErrorKind("sealer"))
	}
}

// Used notes, for Heimdall, the day on which a key was used: at most once an hour for a key. The service calls it
// after a signature was right. It never fails a request.
func (r *Reader) Used(ctx context.Context, publicID string) {
	now := r.clock.Now()
	r.mu.Lock()
	o, ok := r.open[publicID]
	if !ok {
		r.mu.Unlock()
		return
	}
	id := o.key.ID
	last, seen := r.used[id]
	if seen && now.Sub(last) < noted && !now.Before(last) {
		r.mu.Unlock()
		return
	}
	if len(r.used) >= most {
		clear(r.used)
	}
	r.used[id] = now
	r.mu.Unlock()
	if err := r.cache.Set(ctx, UsedEntry(id), now.UTC().Format(time.DateOnly), usedLife); err != nil {
		logx.Event(ctx, "signing.use_not_noted", logx.ErrorKind("cache"))
	}
}
