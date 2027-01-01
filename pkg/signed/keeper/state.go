package keeper

import (
	"context"
	"maps"
	"slices"

	"github.com/iRavenIO/odin/pkg/rq"
	"github.com/iRavenIO/odin/pkg/signed"
)

// states makes the row of each name that has none, in the present epoch. Before the first key there is no epoch, and
// nothing is made.
func (r *Reader) states() []rq.Stmt {
	out := make([]rq.Stmt, len(r.names))
	for i, name := range r.names {
		out[i] = r.sql(`INSERT INTO {p}state (name, epoch, seq) SELECT ?, epoch, 0 FROM {p}signing_key WHERE state = 'live'
			ON CONFLICT (name) DO NOTHING`, name)
	}
	return out
}

func (r *Reader) knows(name string) error {
	if _, ok := r.base.Names[name]; !ok {
		return ErrName
	}
	return nil
}

// ReadState gives the statement that reads epoch and seq of a name, one row of two columns. The product joins it, as a
// table in brackets, with what the body is made from, so that the numbers and the body are of one moment.
func (r *Reader) ReadState(name string) (rq.Stmt, error) {
	if err := r.knows(name); err != nil {
		return rq.Stmt{}, err
	}
	return r.sql("SELECT epoch, seq FROM {p}state WHERE name = ?", name), nil
}

// Bump gives the statement that raises seq of a name by one. The product puts it into the same request as its own
// change, so that a change and its seq cannot part. A request that rq sends twice can raise it by two, which is no
// harm.
func (r *Reader) Bump(name string) (rq.Stmt, error) {
	if err := r.knows(name); err != nil {
		return rq.Stmt{}, err
	}
	return r.sql("UPDATE {p}state SET seq = seq + 1 WHERE name = ?", name), nil
}

// Behind tells whether the database, when it was last looked at, held less than the head of a name in the cache or than
// what this copy has read before. A database without any state is behind too when one of the two is there. The product
// then refuses its writes, and the way out is Start with the reason restored.
func (r *Reader) Behind() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.behind) > 0
}

func (r *Reader) namesBehind() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Sorted(maps.Keys(r.behind))
}

// remembered gives the highest state of a name that this copy has read from the database.
func (r *Reader) remembered(name string) signed.Head {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.known[name]
}

func (r *Reader) remember(name string, h signed.Head) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if was := r.known[name]; above(h, was.Epoch, was.Seq) {
		r.known[name] = h
	}
}

// lostHead gives the head that was published when the database had no state for a name.
func (r *Reader) lostHead(name string) signed.Head {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.lost[name]
}

func (r *Reader) lose(name string, h signed.Head) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if was := r.lost[name]; above(h, was.Epoch, was.Seq) {
		r.lost[name] = h
	}
}

// compared ends the loss of a name after a state passed the comparison with h. A loss that was found since then stays.
func (r *Reader) compared(name string, h signed.Head) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.lost[name] == h {
		delete(r.lost, name)
	}
}

// restored ends every loss when the owner began an epoch with the reason restored in this copy.
func (r *Reader) restored() {
	r.mu.Lock()
	defer r.mu.Unlock()
	clear(r.lost)
}

// found keeps whether a name is behind, and tells the product when the state of the whole store begins or ends.
func (r *Reader) found(ctx context.Context, name string, behind bool) {
	r.telling.Lock()
	defer r.telling.Unlock()
	r.mu.Lock()
	was := len(r.behind) > 0
	if behind {
		r.behind[name] = true
	} else {
		delete(r.behind, name)
	}
	is := len(r.behind) > 0
	r.mu.Unlock()
	if is != was {
		r.base.OnBehind(ctx, is)
	}
}
