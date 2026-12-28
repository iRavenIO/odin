//go:build integration

package once_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/iRavenIO/odin/pkg/clock"
	"github.com/iRavenIO/odin/pkg/errs"
	"github.com/iRavenIO/odin/pkg/httpx"
	"github.com/iRavenIO/odin/pkg/once"
	"github.com/iRavenIO/odin/pkg/rq"
	"github.com/iRavenIO/odin/pkg/testkit"
)

// The statements as rqlite takes them: a claim, the thing in the same transaction, a claim that was taken over.
func TestKeeper_OnTheDatabase(t *testing.T) {
	env := testkit.Stack(t)
	db := env.DB()
	prefix := "once_" + strings.ToLower(env.Tenant[4:]) + "_"
	tables, err := once.Tables(prefix)
	require.NoError(t, err)
	var stmts []rq.Stmt
	for _, one := range strings.Split(strings.TrimSpace(tables), ";\n") {
		stmts = append(stmts, rq.Stmt{SQL: one})
	}
	_, err = db.Exec(t.Context(), append(stmts, rq.Stmt{SQL: "CREATE TABLE " + prefix + "thing (id TEXT PRIMARY KEY) STRICT"})...)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, err := db.Exec(context.Background(), rq.Stmt{SQL: "DROP TABLE " + prefix + "request_key"}, rq.Stmt{SQL: "DROP TABLE " + prefix + "thing"})
		require.NoError(t, err)
	})
	k, err := once.Open(db, prefix, clock.System{})
	require.NoError(t, err)

	ctx, key := t.Context(), httpx.RequestKey{Place: "p", User: "u", Request: "r"}
	thing := func(c httpx.Claim, id string) error {
		_, err := db.Exec(ctx, append([]rq.Stmt{{SQL: "INSERT INTO " + prefix + "thing (id) VALUES (?)", Args: []any{id}}},
			once.Made(c.Context(ctx), id)...)...)
		return err
	}
	first, _, err := k.Take(ctx, key, time.Hour, 24*time.Hour)
	require.NoError(t, err)
	_, _, err = k.Take(ctx, key, time.Hour, 24*time.Hour)
	require.True(t, errs.Is(err, "idempotency_conflict"), "%v", err)
	// Its claim is over at once.
	require.NoError(t, first.Renew(ctx, 0))
	second, _, err := k.Take(ctx, key, time.Hour, 24*time.Hour)
	require.NoError(t, err)
	err = thing(first, "one")
	require.True(t, once.TakenOver(err), "%v", err)
	require.NoError(t, thing(second, "two"))
	var made string
	require.NoError(t, db.QueryOne(ctx, rq.Weak, rq.Stmt{SQL: "SELECT group_concat(id) FROM " + prefix + "thing"}, &made))
	require.Equal(t, "two", made, "the transaction of the first one left nothing")

	require.NoError(t, second.Free(ctx))
	third, _, err := k.Take(ctx, key, time.Hour, 24*time.Hour)
	require.NoError(t, err)
	id, found := once.Found(third.Context(ctx))
	require.True(t, found)
	require.Equal(t, "two", id)
	held, err := third.Keep(ctx, httpx.Answer{Status: 201, Body: []byte("x")}, time.Hour)
	require.NoError(t, err)
	require.True(t, held)
	_, kept, err := k.Take(ctx, key, time.Hour, 24*time.Hour)
	require.NoError(t, err)
	require.Equal(t, httpx.Answer{Status: 201, Body: []byte("x")}, *kept)

	// A transaction that arrives after its run gave the key up, before the next one writes.
	key.Place = "late"
	late, _, err := k.Take(ctx, key, time.Hour, 24*time.Hour)
	require.NoError(t, err)
	require.NoError(t, late.Free(ctx))
	next, _, err := k.Take(ctx, key, time.Hour, 24*time.Hour)
	require.NoError(t, err)
	err = thing(late, "three")
	require.True(t, once.TakenOver(err), "%v", err)
	held, err = late.Keep(ctx, httpx.Answer{Status: 409}, time.Hour)
	require.NoError(t, err)
	require.False(t, held)
	require.NoError(t, k.Forget(ctx, "somebody else"))
	require.NoError(t, thing(next, "four"))
	key.Place = "p"
	require.NoError(t, k.Sweep(ctx))
	require.NoError(t, k.Forget(ctx, "somebody else"))
	_, kept, err = k.Take(ctx, key, time.Hour, 24*time.Hour)
	require.NoError(t, err)
	require.NotNil(t, kept)
}
