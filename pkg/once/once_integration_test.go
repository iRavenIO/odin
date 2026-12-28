//go:build integration

package once_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/iRavenIO/odin/pkg/cache"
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

// The answers of an account and of a thing are forgotten in rqlite and in the cache, also those of a run at work.
func TestForget_OnTheStack(t *testing.T) {
	env := testkit.Stack(t)
	db, store, ctx := env.DB(), env.Cache(), t.Context()
	list, ok := store.(cache.Lister)
	require.True(t, ok)
	prefix := "once_" + strings.ToLower(env.Tenant[4:]) + "_"
	tables, err := once.Tables(prefix)
	require.NoError(t, err)
	var stmts []rq.Stmt
	for _, one := range strings.Split(strings.TrimSpace(tables), ";\n") {
		stmts = append(stmts, rq.Stmt{SQL: one})
	}
	_, err = db.Exec(ctx, stmts...)
	require.NoError(t, err)
	k, err := once.Open(db, prefix, clock.System{})
	require.NoError(t, err)
	product := strings.TrimSuffix(prefix, "_")
	t.Cleanup(func() {
		_, err := db.Exec(context.Background(), rq.Stmt{SQL: "DROP TABLE " + prefix + "request_key"})
		require.NoError(t, err)
		names, err := list.Keys(context.Background(), product+":")
		require.NoError(t, err)
		for _, name := range names {
			require.NoError(t, store.Del(context.Background(), name))
		}
	})

	who, runs := "", 0
	var during func()
	l := httpx.Limits{Product: product, Cache: store, Clock: clock.System{}, Keys: k,
		Caller: func(context.Context) httpx.CallerInfo { return httpx.CallerInfo{Kind: "user", Subject: who} }}
	h := l.Idempotency(0)(httpx.Handle(func(w http.ResponseWriter, r *http.Request) error {
		runs++
		if _, found := once.Found(r.Context()); found {
			return errs.New("not_found")
		}
		id := r.Header.Get("thing")
		if _, err := db.Exec(r.Context(), once.Made(r.Context(), id)...); err != nil {
			return err
		}
		if during != nil {
			during()
		}
		return httpx.JSON(w, http.StatusCreated, map[string]string{"id": id})
	}))
	call := func(user, thing string) int {
		who = user
		r := httptest.NewRequest("POST", "/", strings.NewReader("{}"))
		r.Header.Set("Idempotency-Key", "k")
		r.Header.Set("thing", thing)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Code
	}
	answers := func() (n int) {
		require.NoError(t, db.QueryOne(ctx, rq.Strong, rq.Stmt{SQL: "SELECT COUNT(*) FROM " + prefix + "request_key WHERE answer IS NOT NULL"}, &n))
		names, err := list.Keys(ctx, product+":")
		require.NoError(t, err)
		require.NotEmpty(t, names)
		for _, name := range names {
			text, _, err := store.Get(ctx, name)
			require.NoError(t, err)
			require.NotContains(t, text, `"body"`)
		}
		return n
	}
	require.Equal(t, 201, call("usr_1", "one"))
	require.Equal(t, 201, call("usr_2", "two"))
	require.Equal(t, 201, call("usr_3", "three"))
	require.Equal(t, 201, call("usr_3", "three"))
	require.Equal(t, 3, runs, "the repeat had its answer from the database")
	require.Equal(t, 3, answers())
	require.NoError(t, k.Forget(ctx, "usr_1"))
	require.Equal(t, 2, answers())
	require.NoError(t, k.ForgetMade(ctx, "two"))
	require.Equal(t, 1, answers())
	require.Equal(t, 404, call("usr_2", "two"), "the handler is told the id and makes nothing")
	require.Equal(t, 1, answers())

	during = func() { require.NoError(t, k.Forget(ctx, "usr_4")) }
	require.Equal(t, 201, call("usr_4", "four"))
	during = func() { require.NoError(t, k.ForgetMade(ctx, "five")) }
	require.Equal(t, 201, call("usr_5", "five"))
	require.Equal(t, 1, answers(), "only the one of usr_3")
}
