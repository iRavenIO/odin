package keeper

import (
	"context"
	"crypto/ecdsa"
	"errors"
	"fmt"

	"github.com/iRavenIO/odin/pkg/errs"
	"github.com/iRavenIO/odin/pkg/rq"
	"github.com/iRavenIO/odin/pkg/signed"
)

const (
	// farAbove is how far a head may be above the database before the owner has to name the epoch.
	farAbove = 1_000_000
	// topmost is an epoch that no product reaches. The reason restored begins nothing at it or above, so that a head it
	// wrote is never taken for one that is too high to be true.
	topmost = 1 << 32
)

var (
	// ErrOldKey is a planned change without the old key, which has to sign too.
	ErrOldKey = errors.New("keeper: a planned change needs the old key, which cannot be opened; try again, and if it stays " +
		"closed although the key service answers, start the epoch with the reason lost")
	// ErrNoHook is a restore without a word about the product's own numbers.
	ErrNoHook = errors.New("keeper: the reason restored needs a hook or NoHook")
	// ErrRequest is the key of a request that began an epoch for another reason.
	ErrRequest = errors.New("keeper: this request has begun an epoch with another reason")
	// ErrNoNumber is a head or an epoch to begin above that is too high to be true. A false one would else use up the
	// numbers for ever.
	ErrNoNumber = errors.New("keeper: the epoch to begin above is too high to be true")
)

// Hook is what the product writes together with a new epoch. Its zero value says nothing, which the reason restored
// refuses.
type Hook struct {
	given bool
	stmts []rq.Stmt
}

// WithHook gives the product's statements. They run in the transaction of the epoch, after the keeper's own. After a
// restore a product makes sure with them that numbers of its own never repeat.
func WithHook(stmts ...rq.Stmt) Hook { return Hook{len(stmts) > 0, stmts} }

// NoHook says that the product has nothing to write.
func NoHook() Hook { return Hook{given: true} }

// Epoch is an epoch that began.
type Epoch struct {
	Epoch  int64
	Kid    string
	Reason signed.Reason
	Actor  string
}

// Start begins a new epoch with a new key. actor is who asked, and request is a key of the request: called again with
// the same one, Start finishes what is missing and makes no second epoch. epochAbove is allowed only with the reason
// restored, and is an epoch that a device has named, or 0. It also confirms a head that is more than 1,000,000 above
// the database. The highest epoch that the reason restored begins is 4,294,967,295.
//
// When Start returns without an error, the head of every name has the new epoch and OnEpoch was called. After an error
// the epoch may have begun: call Start again with the same request.
func (k *Keeper) Start(ctx context.Context, reason signed.Reason, epochAbove int64, actor, request string, hook Hook) (Epoch, error) {
	switch reason {
	case signed.Changed, signed.Stolen, signed.Lost:
		if epochAbove != 0 {
			return Epoch{}, errors.New("keeper: only the reason restored takes an epoch to begin above")
		}
	case signed.Restored:
		if !hook.given {
			return Epoch{}, ErrNoHook
		}
	default:
		return Epoch{}, errors.New("keeper: a new epoch begins as changed, stolen, lost or restored")
	}
	if epochAbove < 0 {
		return Epoch{}, errors.New("keeper: the epoch to begin above is less than 0")
	}
	if actor == "" || request == "" {
		return Epoch{}, errors.New("keeper: the actor or the key of the request is empty")
	}
	began, err := k.begin(ctx, reason, epochAbove, actor, request, hook)
	if err != nil {
		return Epoch{}, err
	}
	for _, name := range k.names {
		if err := k.WriteHead(ctx, name); err != nil {
			return began, err
		}
	}
	return began, k.cfg.OnEpoch(ctx, began)
}

// begin writes the epoch, or finds the one that the request made.
func (k *Keeper) begin(ctx context.Context, reason signed.Reason, epochAbove int64, actor, request string, hook Hook) (Epoch, error) {
	var refused error
	var tried int64
	for {
		if err := ctx.Err(); err != nil {
			return Epoch{}, err
		}
		began, err := k.begun(ctx, request)
		if !errs.Is(err, "not_found") {
			if err == nil && began.Reason != reason {
				err = ErrRequest
			}
			if err == nil {
				k.written(request)
			}
			return began, err
		}
		last, kid, next, err := k.next(ctx, reason, epochAbove)
		if err != nil {
			return Epoch{}, err
		}
		if refused != nil && last == tried {
			// No other call came first, so the constraint is one of the hook's.
			return Epoch{}, refused
		}
		var old *ecdsa.PrivateKey
		if reason == signed.Changed {
			key, err := k.key(ctx, kid)
			if ctx.Err() != nil {
				return Epoch{}, ctx.Err()
			}
			if err != nil {
				return Epoch{}, ErrOldKey
			}
			if key.kid != kid {
				// Another call came first, and the database has its key.
				continue
			}
			old = key.private
		}
		n, err := k.newKey(ctx, signed.Statement{Epoch: next, Reason: reason, Previous: kid}, last, old)
		if err != nil {
			return Epoch{}, err
		}
		if reason == signed.Restored {
			k.mu.Lock()
			k.sent[request] = true
			k.mu.Unlock()
		}
		_, err = k.base.DB.Exec(ctx, k.change(n, reason, actor, request, hook)...)
		if err == nil {
			k.use(&n.opened)
			k.written(request)
			return Epoch{next, n.kid, reason, actor}, nil
		}
		if !rq.IsConstraint(err) {
			return Epoch{}, err
		}
		refused, tried = err, last
	}
}

// written ends every loss when the epoch of the request is in the database and this copy has just learned that its own
// request for a restored one began it. A request that it never sent, or whose answer it has had, can come from the
// backup, and it does not end a loss that was found since.
func (k *Keeper) written(request string) {
	k.mu.Lock()
	sent := k.sent[request]
	delete(k.sent, request)
	k.mu.Unlock()
	if sent {
		k.restored()
	}
}

func (k *Keeper) begun(ctx context.Context, request string) (Epoch, error) {
	var e Epoch
	var reason string
	err := k.base.DB.QueryOne(ctx, rq.Weak, k.sql(`SELECT e.epoch, k.kid, e.reason, e.actor FROM {p}epoch e JOIN {p}signing_key k ON k.epoch = e.epoch
		WHERE e.request = ?`, request), &e.Epoch, &e.Kid, &reason, &e.Actor)
	e.Reason = signed.Reason(reason)
	return e, err
}

// next gives the last epoch, the kid of its key and the number of the epoch to begin. That is above every epoch that
// the database, the heads and this copy know of. Clients take a gap in the numbers only before restored, so for another
// reason a head above the database is refused.
func (k *Keeper) next(ctx context.Context, reason signed.Reason, epochAbove int64) (last int64, kid string, next int64, err error) {
	// The heads and the memory come before the database, for the reason that WriteHead gives.
	var head, known int64
	var where string
	var lost []int64
	for _, name := range k.names {
		h, _, _, there, err := k.head(ctx, name)
		if err != nil {
			return 0, "", 0, err
		}
		if there && h.Epoch > head {
			head, where = h.Epoch, k.base.Names[name]
		}
		known = max(known, k.remembered(name).Epoch)
		lost = append(lost, k.lostHead(name).Epoch)
	}
	k.mu.Lock()
	if k.live != nil {
		known = max(known, k.live.epoch)
	}
	k.mu.Unlock()
	err = k.base.DB.QueryOne(ctx, rq.Weak, k.sql("SELECT epoch, kid FROM {p}signing_key WHERE state = 'live'"), &last, &kid)
	if errs.Is(err, "not_found") {
		return 0, "", 0, ErrNoEpoch
	}
	if err != nil {
		return 0, "", 0, err
	}
	if reason != signed.Restored {
		for _, name := range k.names {
			if err := k.WriteHead(ctx, name); err != nil {
				return 0, "", 0, err
			}
		}
		if known > last {
			return 0, "", 0, ErrBehind
		}
		return last, kid, last + 1, nil
	}
	if epochAbove >= topmost-1 {
		return 0, "", 0, ErrNoNumber
	}
	top := max(last, known)
	if head >= topmost || head > top+farAbove && head > epochAbove {
		return 0, "", 0, fmt.Errorf("%w: the head %s in the cache has the epoch %d; delete it if it is false", ErrNoNumber, where, head)
	}
	next = max(top, head, epochAbove)
	for _, epoch := range lost {
		// Nobody can delete a lost head that is false, so one that is too high is passed over and not refused.
		if epoch < topmost && epoch <= top+farAbove {
			next = max(next, epoch)
		}
	}
	if next+1 >= topmost {
		return 0, "", 0, fmt.Errorf("%w: no epoch is left under %d", ErrNoNumber, int64(topmost))
	}
	return last, kid, next + 1, nil
}

// change is everything that the epoch writes, for one transaction. The statement of the epoch comes first: it breaks
// the transaction when another epoch began since the last one was read.
func (k *Keeper) change(n made, reason signed.Reason, actor, request string, hook Hook) []rq.Stmt {
	out := []rq.Stmt{n.insertEpoch(actor, request)}
	if reason == signed.Changed {
		out = append(out, k.sql("UPDATE {p}signing_key SET state = 'kept' WHERE state = 'live'"))
	} else {
		// A key that was kept goes too: its documents are of an epoch that no longer counts.
		out = append(out, k.sql("UPDATE {p}signing_key SET state = 'ended', ended_at = ?, sealed_private = '' WHERE state IN ('live','kept')", n.at.UnixMilli()))
	}
	out = append(out, n.insertKey, k.sql("UPDATE {p}state SET epoch = ?, seq = 0", n.epoch))
	out = append(out, k.states()...)
	return append(out, hook.stmts...)
}

// Pass writes every head again, as a reader's does, and ends the keys whose time after a planned change is over.
func (k *Keeper) Pass(ctx context.Context) error {
	now := k.cfg.Clock.Now()
	_, err := k.base.DB.Exec(ctx, k.sql(`UPDATE {p}signing_key SET state = 'ended', ended_at = ?, sealed_private = '' WHERE state = 'kept' AND
		(SELECT MIN(e.at) FROM {p}epoch e WHERE e.epoch > {p}signing_key.epoch) <= ?`, now.UnixMilli(), now.Add(-k.cfg.Keep).UnixMilli()))
	return errors.Join(err, k.Reader.Pass(ctx))
}
