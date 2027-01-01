package keeper

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/iRavenIO/odin/pkg/clock"
	"github.com/iRavenIO/odin/pkg/rq"
	"github.com/iRavenIO/odin/pkg/sealer"
	"github.com/iRavenIO/odin/pkg/signed"
	"github.com/iRavenIO/odin/pkg/testkit"
)

func TestTables_OnlyAPrefix(t *testing.T) {
	sql, err := Tables("thing_")
	require.NoError(t, err)
	for _, table := range []string{"thing_signing_key", "thing_epoch", "thing_state"} {
		require.Contains(t, sql, "CREATE TABLE "+table+" (")
	}
	require.NotContains(t, sql, "{p}")
	for _, prefix := range []string{"", "thing", "_", "Thing_", "thing; DROP TABLE x_", "1_", "thing_\n"} {
		_, err := Tables(prefix)
		require.Error(t, err, prefix)
	}
}

// refusing is a sealer that opens nothing.
type refusing struct{}

func (refusing) Seal(context.Context, string, []byte, string) (string, error) {
	return "", sealer.ErrRefused
}

func (refusing) Open(context.Context, string, string, string) ([]byte, error) {
	return nil, sealer.ErrRefused
}

// oneKey answers as an rqlite that holds one key.
func oneKey(t *testing.T) *rq.DB {
	t.Helper()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
		}
		answer := `{"results":[{"rows_affected":0}]}`
		switch asked := string(b); {
		case strings.Contains(asked, "COUNT(*)"):
			answer = `{"results":[{"columns":["n"],"types":["integer"],"values":[[1]]}]}`
		case strings.Contains(asked, "JOIN"):
			answer = `{"results":[{"columns":["epoch","seq","kid"],"types":["integer","integer","text"],"values":[[1,0,"kid"]]}]}`
		case strings.Contains(asked, "sealed_private"):
			answer = `{"results":[{"columns":["id","epoch","kid","sealed_private"],"types":["text","integer","text","text"],"values":[["tsk_1",1,"kid","sealed"]]}]}`
		}
		_, _ = io.WriteString(w, answer)
	}))
	t.Cleanup(s.Close)
	db, err := rq.Open(s.URL)
	require.NoError(t, err)
	return db
}

// whole has a cache with the head that the database asks for, so nothing is written.
func whole(t *testing.T, db *rq.DB) Config {
	t.Helper()
	c := testkit.Cache(testkit.Clock(time.Unix(1, 0)))
	require.NoError(t, c.Set(t.Context(), "thing:live:main", `{"epoch":1,"kid":"kid","seq":0,"v":1}`, 0))
	return Config{ReaderConfig: ReaderConfig{DB: db, Prefix: "thing_", Names: map[string]string{"main": "thing:live:main"},
		Cache: c, Members: NoMembers(), OnBehind: func(context.Context, bool) {}},
		Sealer: refusing{}, Clock: clock.System{}, SealKey: "key", Issuer: "https://odin.example.com/thing", Tenant: "tnt_a",
		IDPrefix: "tsk", Keep: time.Hour, OnEpoch: func(context.Context, Epoch) error { return nil }}
}

func TestSign_ASealerThatRefuses(t *testing.T) {
	k, err := Open(t.Context(), whole(t, oneKey(t)))
	require.NoError(t, err)
	_, err = k.Sign(t.Context(), "thing+jws", Document{Name: "main", IssuedAt: 1, Expires: 2, Body: []byte("{}")}, 1, 0)
	require.ErrorIs(t, err, ErrKeyClosed)
	require.False(t, errors.Is(err, sealer.ErrRefused), "the reason is in the log only")
}

// counting is a sealer that opens nothing and counts how often it was asked.
type counting struct{ opens int }

func (*counting) Seal(context.Context, string, []byte, string) (string, error) {
	return "", sealer.ErrRefused
}

func (c *counting) Open(context.Context, string, string, string) ([]byte, error) {
	c.opens++
	return nil, sealer.ErrRefused
}

// Somebody who can write the cache names another key in the head each time. The key service is still asked once.
func TestSign_FalseHeadsDoNotAskTheKeyServiceEachTime(t *testing.T) {
	cfg := whole(t, oneKey(t))
	clk, asked := testkit.Clock(time.Unix(1_800_000_000, 0)), &counting{}
	cfg.Clock, cfg.Sealer = clk, asked
	k, err := Open(t.Context(), cfg)
	require.NoError(t, err)
	asked.opens = 0
	k.tried = time.Time{}
	sign := func(n int) {
		head := fmt.Sprintf(`{"epoch":1,"kid":"false-%d","seq":0,"v":1}`, n)
		require.NoError(t, cfg.Cache.Set(t.Context(), "thing:live:main", head, 0))
		// A copy that has not read the database yet has nothing to tell a false head by.
		k.Reader.mu.Lock()
		k.known = map[string]signed.Head{}
		k.Reader.mu.Unlock()
		_, err := k.Sign(t.Context(), "thing+jws", Document{Name: "main", IssuedAt: 1, Expires: 2, Body: []byte("{}")}, 1, 0)
		require.ErrorIs(t, err, ErrKeyClosed, n)
	}
	for n := range 20 {
		sign(n)
		clk.Add(pause / 21)
	}
	require.Equal(t, 1, asked.opens, "20 false heads within the pause")
	clk.Add(pause)
	sign(20)
	sign(21)
	require.Equal(t, 2, asked.opens, "and once more after it")
}

// A caller that left says nothing about the key service.
func TestSign_ACallerThatLeft(t *testing.T) {
	k, err := Open(t.Context(), whole(t, oneKey(t)))
	require.NoError(t, err)
	k.tried = time.Time{}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err = k.key(ctx, "kid")
	require.ErrorIs(t, err, context.Canceled)
	require.True(t, k.tried.IsZero())
}

func TestOpen_NothingForgottenPasses(t *testing.T) {
	for name, forget := range map[string]func(*Config){
		"database":   func(c *Config) { c.DB = nil },
		"prefix":     func(c *Config) { c.Prefix = "" },
		"names":      func(c *Config) { c.Names = nil },
		"empty name": func(c *Config) { c.Names[""] = "thing:live:" },
		"head":       func(c *Config) { c.Names["main"] = "" },
		"one head":   func(c *Config) { c.Names["second"] = c.Names["main"] },
		"cache":      func(c *Config) { c.Cache = nil },
		"members":    func(c *Config) { c.Members = Members{} },
		"on behind":  func(c *Config) { c.OnBehind = nil },
		"on epoch":   func(c *Config) { c.OnEpoch = nil },
		"keep":       func(c *Config) { c.Keep = 0 },
		"sealer":     func(c *Config) { c.Sealer = nil },
		"clock":      func(c *Config) { c.Clock = nil },
		"seal key":   func(c *Config) { c.SealKey = "" },
		"issuer":     func(c *Config) { c.Issuer = "" },
		"tenant":     func(c *Config) { c.Tenant = "" },
		"id prefix":  func(c *Config) { c.IDPrefix = "tsk_" },
	} {
		c := whole(t, oneKey(t))
		forget(&c)
		k, err := Open(t.Context(), c)
		require.Error(t, err, name)
		require.Nil(t, k, name)
	}
}

func TestMembers_TheirNames(t *testing.T) {
	values := func(context.Context, string) (map[string]any, error) { return nil, nil }
	require.NoError(t, WithMembers(values, "keys").check())
	for name, m := range map[string]Members{
		"no names":     WithMembers(values),
		"no function":  WithMembers(nil, "keys"),
		"an empty one": WithMembers(values, ""),
		"one twice":    WithMembers(values, "keys", "keys"),
		"kid":          WithMembers(values, "kid"),
		"epoch":        WithMembers(values, "epoch"),
	} {
		require.Error(t, m.check(), name)
	}
}

func TestStart_WhatItRefuses(t *testing.T) {
	k, err := Open(t.Context(), whole(t, oneKey(t)))
	require.NoError(t, err)
	_, err = k.Start(t.Context(), signed.Restored, 0, "usr_a", "r1", Hook{})
	require.ErrorIs(t, err, ErrNoHook)
	_, err = k.Start(t.Context(), signed.Restored, 0, "usr_a", "r1", WithHook())
	require.ErrorIs(t, err, ErrNoHook)
	for name, start := range map[string]func() (Epoch, error){
		"first":       func() (Epoch, error) { return k.Start(t.Context(), signed.First, 0, "usr_a", "r1", NoHook()) },
		"no reason":   func() (Epoch, error) { return k.Start(t.Context(), "", 0, "usr_a", "r1", NoHook()) },
		"epoch above": func() (Epoch, error) { return k.Start(t.Context(), signed.Stolen, 9, "usr_a", "r1", NoHook()) },
		"below 0":     func() (Epoch, error) { return k.Start(t.Context(), signed.Restored, -1, "usr_a", "r1", NoHook()) },
		"no actor":    func() (Epoch, error) { return k.Start(t.Context(), signed.Stolen, 0, "", "r1", NoHook()) },
		"no request":  func() (Epoch, error) { return k.Start(t.Context(), signed.Stolen, 0, "usr_a", "", NoHook()) },
	} {
		_, err := start()
		require.Error(t, err, name)
	}
}
