package keeper

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/iRavenIO/odin/pkg/cache"
	"github.com/iRavenIO/odin/pkg/errs"
	"github.com/iRavenIO/odin/pkg/rq"
	"github.com/iRavenIO/odin/pkg/signed"
)

var (
	// ErrBehind is a database that holds less than the head in the cache, or less than this copy has read from it
	// before: it was lost or came back from a backup, or somebody wrote a false head. Nothing is signed until an epoch
	// begins with the reason restored.
	ErrBehind = errors.New("keeper: the store is behind what was published; start an epoch with the reason restored")
	// ErrHead is a head that is not in the cache or cannot be read.
	ErrHead = errors.New("keeper: there is no head that can be read")
	// ErrMembers is a function of the product that did not give exactly the members that were named.
	ErrMembers = errors.New("keeper: the product did not give exactly the members of the head that it named")
	// ErrNoEpoch is a name without a state and without a trace of one: the service that signs has not made the first
	// key yet.
	ErrNoEpoch = errors.New("keeper: there is no epoch yet")
	// ErrNotBehind is a call of WriteMembers for a name whose store is not behind. WriteHead writes its head.
	ErrNotBehind = errors.New("keeper: the store is not behind for this name; WriteHead writes its head")
)

//go:embed swap.lua
var swapText string

var swap = cache.NewScript(swapText)

// own are the members of a head that the keeper writes.
var own = []string{"v", "epoch", "seq", "kid"}

// Members is what a product adds to its heads, or the word that it adds nothing. Its zero value is refused.
type Members struct {
	given  bool
	names  []string
	values func(ctx context.Context, name string) (map[string]any, error)
	// ofState is for members that are written only with the numbers of the same store.
	ofState bool
}

// WithMembers names the members and the function that gives their values for the head of a name. The function gives
// every member, each time; a value may be nil. It is called after epoch and seq are read, so a change of a value
// belongs into one request with Bump: else a slower copy can write the value from before.
func WithMembers(values func(ctx context.Context, name string) (map[string]any, error), names ...string) Members {
	return Members{given: true, names: slices.Clone(names), values: values}
}

// WithStateMembers is WithMembers for members that say what holds at the epoch and the seq of the head, a document for
// example. They are only ever written together with the numbers of the same store. While the store is behind, the ones that
// were published stay: the older store would put its older document, or none, under the number of the newer one.
func WithStateMembers(values func(ctx context.Context, name string) (map[string]any, error), names ...string) Members {
	m := WithMembers(values, names...)
	m.ofState = true
	return m
}

// NoMembers says that the product adds nothing.
func NoMembers() Members { return Members{given: true} }

func (m Members) check() error {
	if !m.given {
		return errors.New("keeper: neither the members of the head nor NoMembers are given")
	}
	if (m.values == nil) != (len(m.names) == 0) {
		return errors.New("keeper: members need names and a function")
	}
	for i, name := range m.names {
		if name == "" || slices.Contains(own, name) || slices.Contains(m.names[:i], name) {
			return errors.New("keeper: a member of the head is empty, named twice or one of the keeper's own")
		}
	}
	return nil
}

// record makes the head as it stands in the cache.
func (r *Reader) record(ctx context.Context, name string, h signed.Head) (string, error) {
	out := map[string]any{}
	if r.base.Members.values != nil {
		given, err := r.base.Members.values(ctx, name)
		if err != nil {
			return "", err
		}
		for _, member := range r.base.Members.names {
			value, ok := given[member]
			if !ok {
				return "", ErrMembers
			}
			out[member] = value
		}
		if len(given) != len(out) {
			return "", ErrMembers
		}
	}
	out["v"], out["epoch"], out["seq"], out["kid"] = 1, h.Epoch, h.Seq, h.Kid
	b, err := json.Marshal(out)
	if err != nil {
		return "", errors.New("keeper: the members of the head are not JSON")
	}
	// A value can be made so that no reader takes the whole.
	if _, err := signed.ReadHead(b); err != nil {
		return "", errors.New("keeper: the members of the head cannot be read again")
	}
	return string(b), nil
}

// head reads what the cache holds. there is false when nothing is there or no reader would take it.
func (r *Reader) head(ctx context.Context, name string) (h signed.Head, text string, exists, there bool, err error) {
	text, exists, err = r.base.Cache.Get(ctx, r.base.Names[name])
	if err != nil || !exists {
		return h, "", false, false, err
	}
	h, wrong := signed.ReadHead([]byte(text))
	return h, text, true, wrong == nil, nil
}

func above(h signed.Head, epoch, seq int64) bool {
	return h.Epoch > epoch || h.Epoch == epoch && h.Seq > seq
}

// past tells whether a state that was published, or read from the database before, cannot be one from before now: it is
// higher, or its epoch had another key, which is an epoch that a loss or a restore took away and that began a second
// time.
func past(before, now signed.Head) bool {
	return above(before, now.Epoch, now.Seq) || before.Epoch == now.Epoch && before.Kid != now.Kid
}

// WriteHead writes the head of a name from the database. The product calls it after each change, before it answers. It
// never writes a lower state: if the cache holds a higher one, or this copy has read a higher one before, it writes
// nothing and gives ErrBehind. It does the same when the database has no state at all and one of the two shows that
// there was one.
func (r *Reader) WriteHead(ctx context.Context, name string) error {
	if err := r.knows(name); err != nil {
		return err
	}
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		before, lost := r.remembered(name), r.lostHead(name)
		// The cache is read before the database, and so is what this copy remembers. A head is written after its
		// change, so what the cache holds must be in the database by then. In the other order a change in between would
		// look like a store that is behind.
		seen, old, exists, there, err := r.head(ctx, name)
		if err != nil {
			return err
		}
		now, err := r.stored(ctx, name)
		trace := there || before.Epoch > 0 || lost.Epoch > 0
		if errs.Is(err, "not_found") || trace && r.noTables(ctx, err) {
			if !trace {
				return ErrNoEpoch
			}
			if there {
				r.lose(name, seen)
			}
			r.found(ctx, name, true)
			return ErrBehind
		}
		if err != nil {
			return err
		}
		if there && past(seen, now) || past(before, now) || past(lost, now) {
			r.found(ctx, name, true)
			return ErrBehind
		}
		r.remember(name, now)
		next, err := r.record(ctx, name, now)
		if err != nil {
			return err
		}
		if next != old {
			// What was compared is what is replaced. When another copy wrote in between, the comparison is made again.
			wrote, err := r.swap(ctx, name, exists, old, next)
			if err != nil {
				return err
			}
			if !wrote {
				continue
			}
		}
		r.compared(name, lost)
		r.found(ctx, name, false)
		return nil
	}
}

// stored reads the state of a name from the database.
func (r *Reader) stored(ctx context.Context, name string) (h signed.Head, err error) {
	err = r.base.DB.QueryOne(ctx, rq.Weak, r.sql(`SELECT s.epoch, s.seq, k.kid FROM {p}state s JOIN {p}signing_key k ON k.epoch = s.epoch
		WHERE s.name = ?`, name), &h.Epoch, &h.Seq, &h.Kid)
	return h, err
}

// noTables tells whether the database refused a statement because the keeper's tables are gone. Only an answer of the
// database counts: one that cannot be reached says nothing about its tables.
func (r *Reader) noTables(ctx context.Context, refused error) bool {
	var refusal *rq.SQLError
	if !errors.As(refused, &refusal) {
		return false
	}
	var tables int
	err := r.base.DB.QueryOne(ctx, rq.Weak, r.sql(`SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND
		name IN ('{p}state', '{p}signing_key')`), &tables)
	return err == nil && tables < 2
}

func (r *Reader) swap(ctx context.Context, name string, exists bool, old, next string) (bool, error) {
	was := "0"
	if exists {
		was = "1"
	}
	v, err := r.base.Cache.Run(ctx, swap, []string{r.base.Names[name]}, was, old, next)
	if err != nil {
		return false, err
	}
	n, ok := v.(int64)
	if !ok {
		return false, errors.New("keeper: the cache gave another answer than the script has")
	}
	return n == 1, nil
}

// WriteMembers writes the product's members of a head again while the store is behind, with the epoch, the seq and the
// kid that the head in the cache has. It neither raises nor lowers them and ends nothing: the store stays behind, and
// nothing is signed. So a list that a product keeps in its head, and that somebody emptied there, is back with the
// next pass and not only with the next epoch. For a name that is not behind it gives ErrNotBehind and writes nothing,
// and without a head that can be read ErrHead. Members of WithStateMembers are never written so: it gives ErrBehind.
func (r *Reader) WriteMembers(ctx context.Context, name string) error {
	if err := r.knows(name); err != nil {
		return err
	}
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		if !slices.Contains(r.namesBehind(), name) {
			return ErrNotBehind
		}
		if r.base.Members.ofState {
			return ErrBehind
		}
		seen, old, exists, there, err := r.head(ctx, name)
		if err != nil {
			return err
		}
		if !there {
			return ErrHead
		}
		next, err := r.record(ctx, name, seen)
		if err != nil {
			return err
		}
		if next == old {
			return nil
		}
		// What was read is what is replaced. When another copy wrote in between, its head is read and kept instead.
		wrote, err := r.swap(ctx, name, exists, old, next)
		if err != nil {
			return err
		}
		if wrote {
			return nil
		}
	}
}

// Pass writes every head again. The product runs it every 60 seconds in every copy, so that a cache that was emptied
// has them back. A store that is behind is no error of Pass: Behind and OnBehind say it, and Pass then writes the
// members of the head that is there, except those of WithStateMembers.
func (r *Reader) Pass(ctx context.Context) error {
	var failed error
	for _, name := range r.names {
		err := r.WriteHead(ctx, name)
		if errors.Is(err, ErrBehind) {
			// Without a head there is nothing to keep the numbers of, and another copy may have ended it in between.
			if err = r.WriteMembers(ctx, name); errors.Is(err, ErrHead) || errors.Is(err, ErrNotBehind) || errors.Is(err, ErrBehind) {
				err = nil
			}
		}
		if err != nil && !errors.Is(err, ErrNoEpoch) {
			failed = errors.Join(failed, fmt.Errorf("the head of %q: %w", name, err))
		}
	}
	return failed
}

// current looks before a signature whether the store is behind, and gives the present state of the name.
func (r *Reader) current(ctx context.Context, name string, epoch, seq int64) (signed.Head, error) {
	h, _, _, there, err := r.head(ctx, name)
	if err != nil {
		return h, fmt.Errorf("%w: %w", ErrHead, err)
	}
	before, look := r.remembered(name), r.namesBehind()
	// A head or a memory above the numbers of the caller is a change since it read them, or a store that is behind. A
	// head below them was not written yet. In each case the database is asked.
	doubt := there && (h.Epoch != epoch || h.Seq > seq || past(before, h)) || above(before, epoch, seq)
	if doubt && !slices.Contains(look, name) {
		look = append(look, name)
	}
	for _, name := range look {
		if err := r.WriteHead(ctx, name); err != nil {
			return h, err
		}
	}
	if !there {
		return h, ErrHead
	}
	if doubt {
		return r.remembered(name), nil
	}
	return h, nil
}
