// Package once keeps Idempotency-Keys in a service's database, and ties a key to the thing that its request made.
package once

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/iRavenIO/odin/pkg/clock"
	"github.com/iRavenIO/odin/pkg/errs"
	"github.com/iRavenIO/odin/pkg/httpx"
	"github.com/iRavenIO/odin/pkg/ids"
	"github.com/iRavenIO/odin/pkg/logx"
	"github.com/iRavenIO/odin/pkg/rq"
)

const (
	sweepEvery = 10 * time.Minute
	// goneLife is how long a user or a thing that was forgotten is remembered, for the runs that are still at work.
	goneLife = 24 * time.Hour
	// batch is how many things one request to the database forgets.
	batch = 100
)

var prefixForm = regexp.MustCompile(`^[a-z][a-z0-9_]*_$`)

const table = `CREATE TABLE {p}request_key (
  place TEXT PRIMARY KEY, user TEXT NOT NULL, request TEXT NOT NULL,
  run TEXT NOT NULL, claimed_until INTEGER NOT NULL,
  made TEXT NOT NULL DEFAULT '', answer TEXT, ends_at INTEGER NOT NULL
) STRICT;
CREATE INDEX {p}request_key_end ON {p}request_key (ends_at);
CREATE INDEX {p}request_key_user ON {p}request_key (user) WHERE user <> '';
`

// Tables is the SQL of the table for a product's prefix, such as "saga_". The product puts it into a migration of its
// own.
func Tables(prefix string) (string, error) {
	if !prefixForm.MatchString(prefix) {
		return "", errors.New("once: a prefix of tables is lower-case letters, digits and underscores, with an underscore at its end")
	}
	return strings.ReplaceAll(table, "{p}", prefix), nil
}

// Keeper is the httpx.KeyStore of a service with a database.
type Keeper struct {
	db    *rq.DB
	table string
	clock clock.Clock
}

var _ httpx.KeyStore = (*Keeper)(nil)

// Open makes the Keeper of the table with the prefix. It asks the database nothing.
func Open(db *rq.DB, prefix string, c clock.Clock) (*Keeper, error) {
	if _, err := Tables(prefix); err != nil {
		return nil, err
	}
	return &Keeper{db, prefix + "request_key", c}, nil
}

// Take claims a key. A key whose request broke off is given to the next one like it, with the id of what was made; to
// another request only if nothing was made. It is safe to send twice.
func (k *Keeper) Take(ctx context.Context, key httpx.RequestKey, claim, life time.Duration) (httpx.Claim, *httpx.Answer, error) {
	now, run := k.clock.Now(), ids.New("run")
	at := now.UnixMilli()
	if _, err := k.db.Exec(ctx, rq.Stmt{SQL: "INSERT INTO " + k.table + " AS k (place, user, request, run, claimed_until, ends_at) " +
		"VALUES (?, ?, ?, ?, ?, ?) ON CONFLICT(place) DO UPDATE SET user = excluded.user, request = excluded.request, " +
		"run = excluded.run, claimed_until = excluded.claimed_until, ends_at = excluded.ends_at, answer = NULL, " +
		"made = CASE WHEN k.ends_at <= ? THEN '' ELSE k.made END " +
		"WHERE k.ends_at <= ? OR (k.answer IS NULL AND k.claimed_until <= ? AND (k.request = excluded.request OR k.made = ''))",
		Args: []any{key.Place, key.User, key.Request, run, now.Add(claim).UnixMilli(), now.Add(life).UnixMilli(), at, at, at}}); err != nil {
		return nil, nil, err
	}
	rows, err := k.db.Query(ctx, rq.Weak, rq.Stmt{SQL: "SELECT request, run, made, COALESCE(answer, '') FROM " + k.table + " WHERE place = ?",
		Args: []any{key.Place}})
	if err != nil {
		return nil, nil, err
	}
	var request, holder, made, answer string
	if !rows.Next() {
		return nil, nil, httpx.InProgress() // it was removed between the two
	}
	if err := rows.Scan(&request, &holder, &made, &answer); err != nil {
		return nil, nil, err
	}
	switch {
	case holder == run:
		return &claimed{Keeper: k, place: key.Place, user: key.User, run: run, made: made, found: made != ""}, nil, nil
	case request != key.Request:
		return nil, nil, errs.New("idempotency_conflict")
	case answer == "":
		return nil, nil, httpx.InProgress()
	}
	var a httpx.Answer
	if json.Unmarshal([]byte(answer), &a) != nil {
		return nil, nil, errors.New("once: a kept answer cannot be read")
	}
	return nil, &a, nil
}

// claimed is a key that this run of the handler holds.
type claimed struct {
	*Keeper
	place, user, run, made string
	found                  bool
}

type claimKey struct{}

func (c *claimed) Context(ctx context.Context) context.Context {
	return context.WithValue(ctx, claimKey{}, c)
}

func (c *claimed) Made() string { return c.made }

// exec changes the row while the claim is this run's, and tells whether it was.
func (c *claimed) exec(ctx context.Context, sql string, args ...any) (bool, error) {
	res, err := c.db.Exec(ctx, rq.Stmt{SQL: sql, Args: append(args, c.place, c.run)})
	return err == nil && len(res) == 1 && res[0].RowsAffected == 1, err
}

func (c *claimed) Renew(ctx context.Context, claim time.Duration) error {
	_, err := c.exec(ctx, "UPDATE "+c.table+" SET claimed_until = ? WHERE place = ? AND run = ? AND answer IS NULL", c.clock.Now().Add(claim).UnixMilli())
	return err
}

// Keep keeps no answer of a user or of a thing that was forgotten while the run was at work.
func (c *claimed) Keep(ctx context.Context, a httpx.Answer, life time.Duration) (bool, error) {
	b, err := json.Marshal(a)
	if err != nil {
		return false, err
	}
	res, err := c.db.Exec(ctx, rq.Stmt{SQL: "UPDATE " + c.table + " SET answer = ?, ends_at = ? WHERE place = ? AND run = ? AND " +
		"NOT EXISTS (SELECT 1 FROM " + c.table + " WHERE place IN (?, ?))",
		Args: []any{string(b), c.clock.Now().Add(life).UnixMilli(), c.place, c.run, goneUser(c.user), goneThing(c.made)}},
		// Without an answer the claim ends, so that a repeat need not wait.
		rq.Stmt{SQL: "UPDATE " + c.table + " SET claimed_until = 0 WHERE place = ? AND run = ? AND answer IS NULL", Args: []any{c.place, c.run}})
	return err == nil && len(res) == 2 && res[0].RowsAffected == 1, err
}

// Free leaves the row: it tells the next request what was made, and stops a transaction of an earlier run that is still
// on its way.
func (c *claimed) Free(ctx context.Context) error {
	_, err := c.exec(ctx, "UPDATE "+c.table+" SET claimed_until = 0 WHERE place = ? AND run = ? AND answer IS NULL")
	return err
}

// Made names the thing that a request makes. What it gives belongs into the transaction that makes the thing, and is
// nothing when the request has no key. The transaction fails when the key is no longer this run's, because another run
// has taken it or Forget has removed it: see TakenOver.
func Made(ctx context.Context, id string) []rq.Stmt {
	c, ok := ctx.Value(claimKey{}).(*claimed)
	if !ok {
		return nil
	}
	c.made = id
	// An insert, not an update: without a row an update would do nothing and pass. The run is NULL then, which is refused.
	return []rq.Stmt{{SQL: "INSERT INTO " + c.table + " (place, user, request, run, claimed_until, ends_at, made) " +
		"VALUES (?, '', '', (SELECT run FROM " + c.table + " WHERE place = ? AND run = ?), 0, 0, ?) " +
		"ON CONFLICT(place) DO UPDATE SET made = excluded.made", Args: []any{c.place, c.place, c.run, id}}}
}

// Found gives the id of the thing that an earlier run of this request made before it broke off. The handler makes
// nothing then: it finishes what may be missing and answers with that thing.
func Found(ctx context.Context) (string, bool) {
	c, ok := ctx.Value(claimKey{}).(*claimed)
	if !ok || !c.found {
		return "", false
	}
	return c.made, true
}

// TakenOver tells whether a transaction with Made failed because the key is no longer this run's. Ask it before
// rq.IsConstraint.
func TakenOver(err error) bool {
	return rq.IsConstraint(err) && strings.Contains(err.Error(), "request_key.run")
}

// goneUser and goneThing are the places of the rows that remember what was forgotten. No key has such a place.
func goneUser(hash string) string { return "gone:user:" + hash }

func goneThing(id string) string { return "gone:thing:" + httpx.UserHash(id) }

func (k *Keeper) gone(place string) rq.Stmt {
	return rq.Stmt{SQL: "INSERT INTO " + k.table + " (place, user, request, run, claimed_until, ends_at) VALUES (?, '', '', '', 0, ?) " +
		"ON CONFLICT(place) DO UPDATE SET ends_at = excluded.ends_at", Args: []any{place, k.clock.Now().Add(goneLife).UnixMilli()}}
}

// Forget removes the keys of a user, with the answers that are kept, for the deletion of an account. A run that is still
// at work keeps no answer afterwards. The cache holds none. Answers of other callers that tell of the user are for
// ForgetMade. After an error, call it again.
func (k *Keeper) Forget(ctx context.Context, user string) error {
	if user == "" {
		return errors.New("once: Forget needs a user")
	}
	hash := httpx.UserHash(user)
	_, err := k.db.Exec(ctx, k.gone(goneUser(hash)), rq.Stmt{SQL: "DELETE FROM " + k.table + " WHERE user = ?", Args: []any{hash}})
	return err
}

// ForgetMade removes the answers that tell of the things with these ids, whoever the caller was, for the deletion of
// those things. The ids are the ones that the handlers gave to Made. The keys stay until their 24 hours are over: a
// repeat finds the id with Found, makes nothing and answers that the thing is gone. A run that is still at work keeps no
// answer afterwards. After an error, call it again with the same ids.
func (k *Keeper) ForgetMade(ctx context.Context, things ...string) error {
	if slices.Contains(things, "") {
		return errors.New("once: ForgetMade needs ids that are not empty")
	}
	for some := range slices.Chunk(things, batch) {
		stmts := make([]rq.Stmt, 0, len(some)+1)
		args := make([]any, len(some))
		for i, id := range some {
			stmts, args[i] = append(stmts, k.gone(goneThing(id))), id
		}
		// Without a run the row is nobody's, so that the run at work cannot keep its answer.
		stmts = append(stmts, rq.Stmt{SQL: "UPDATE " + k.table + " SET answer = NULL, run = '', claimed_until = 0 WHERE made IN (?" +
			strings.Repeat(", ?", len(some)-1) + ")", Args: args})
		if _, err := k.db.Exec(ctx, stmts...); err != nil {
			return err
		}
	}
	return nil
}

// Sweep removes the keys whose life is over.
func (k *Keeper) Sweep(ctx context.Context) error {
	_, err := k.db.Exec(ctx, rq.Stmt{SQL: "DELETE FROM " + k.table + " WHERE ends_at <= ?", Args: []any{k.clock.Now().UnixMilli()}})
	return err
}

// Run sweeps now and every ten minutes until ctx ends. Every copy may do it.
func (k *Keeper) Run(ctx context.Context) {
	tick := time.NewTicker(sweepEvery)
	defer tick.Stop()
	for {
		if err := k.Sweep(ctx); err != nil && ctx.Err() == nil {
			logx.Event(ctx, "idempotency.not_swept", logx.ErrorKind("store"))
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}
