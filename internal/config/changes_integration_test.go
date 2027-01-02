//go:build integration

package config_test

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/iRavenIO/odin/internal/store"
	"github.com/iRavenIO/odin/pkg/queue"
	"github.com/iRavenIO/odin/pkg/rq"
)

type missed struct {
	Changes []struct {
		Number, Version int64
		At              string
		Old, New        json.RawMessage
		LeftOut         bool `json:"left_out"`
		Actor           *queue.Actor
	}
	Complete, More bool
}

func (w *web) missed(t *testing.T, credential, name, query string) missed {
	t.Helper()
	a := w.call(t, credential, "GET", path(name)+"/changes"+query, "")
	require.Equal(t, 200, a.Status, a.Body)
	var m missed
	require.NoError(t, json.Unmarshal([]byte(a.Body), &m))
	return m
}

func (m missed) values() (out []string) {
	for _, c := range m.Changes {
		out = append(out, fmt.Sprintf("%d: %s to %s", c.Version, c.Old, c.New))
	}
	return out
}

// A service that starts after three changes reads all three, in order, and cannot read those of another product.
func TestChanges_WhatAServiceMissed(t *testing.T) {
	w := newWeb(t)
	service := w.issuer.Key(t, "odin.settings.read:huginn")
	require.Equal(t, missed{Changes: w.missed(t, service, timeout, "").Changes, Complete: true}, w.missed(t, service, timeout, ""))
	other := w.as(t, "owner")
	ok(t, w.put(t, w.admin, timeout, "700", 0))
	ok(t, w.put(t, other, timeout, "800", 1))
	ok(t, w.put(t, w.admin, timeout, "900", 2))

	all := w.missed(t, service, timeout, "")
	require.Equal(t, []string{"1: 600 to 700", "2: 700 to 800", "3: 800 to 900"}, all.values())
	require.True(t, all.Complete)
	require.False(t, all.More)
	// The event of each says the same.
	events := w.events(t)
	require.Len(t, events, 3)
	for i, m := range events {
		require.Equal(t, m.Actor, all.Changes[i].Actor)
		require.Equal(t, m.At, all.Changes[i].At)
		require.JSONEq(t, string(all.Changes[i].New), fmt.Sprint(data(t, m)["new"]))
	}
	require.NotEqual(t, all.Changes[0].Actor, all.Changes[1].Actor)
	require.Equal(t, []string{"3: 800 to 900"}, w.missed(t, service, timeout, "?after_version=2").values())

	// Back to the default, and written again: the version begins again, and the number does not.
	last := all.Changes[2].Number
	ok(t, w.del(t, w.admin, timeout, 3))
	ok(t, w.put(t, w.admin, timeout, "1000", 0))
	since := w.missed(t, service, timeout, fmt.Sprintf("?after=%d", last))
	require.Equal(t, []string{"0: 900 to 600", "1: 600 to 1000"}, since.values())
	require.True(t, since.Complete)

	// The write that changed nothing is none.
	ok(t, w.put(t, w.admin, timeout, "1000", 0))
	require.Empty(t, w.missed(t, service, timeout, fmt.Sprintf("?after=%d", since.Changes[1].Number)).Changes)

	// Each asks for its own product only.
	path := path(timeout) + "/changes"
	for name, key := range map[string]string{"another product": w.issuer.Key(t, "odin.settings.read:vor"), "another scope": w.issuer.Key(t, "odin.events.read")} {
		a := w.call(t, key, "GET", path, "")
		require.Equal(t, 403, a.Status, name)
	}
	refused(t, w.call(t, service, "GET", "/odin/v1/settings/odin.net.allow_private/changes", ""), 403, "forbidden")
	refused(t, w.call(t, service, "GET", "/odin/v1/settings/vor.none/changes", ""), 403, "forbidden")
	refused(t, w.call(t, service, "GET", "/odin/v1/settings/huginn.none/changes", ""), 404, "setting_unknown")
	refused(t, w.call(t, service, "GET", "/odin/v1/settings/"+timeout, ""), 403, "forbidden")
	refused(t, w.call(t, service, "GET", "/odin/v1/settings", ""), 403, "forbidden")
	for _, query := range []string{"?after=x", "?after=-1", "?after_version=x", "?after=1&after_version=1"} {
		refused(t, w.call(t, service, "GET", path+query, ""), 400, "invalid_request")
	}
}

func TestChanges_WithoutValues(t *testing.T) {
	w := newWeb(t)
	ok(t, w.put(t, w.admin, token, `"first-secret"`, 0))
	ok(t, w.put(t, w.owner, token, `"next-secret"`, 1))
	a := w.call(t, w.as(t, "reader"), "GET", path(token)+"/changes", "")
	require.Equal(t, 200, a.Status, a.Body)
	require.NotContains(t, a.Body, "-secret")
	require.NotContains(t, a.Body, `"new"`)
	require.Len(t, w.missed(t, w.owner, token, "").Changes, 2)
}

// What is too old is removed, and an answer that may lack something says so.
func TestChanges_TooOld(t *testing.T) {
	w := newWeb(t)
	for i, v := range []string{"700", "800", "900"} {
		ok(t, w.put(t, w.admin, timeout, v, int64(i)))
	}
	all := w.missed(t, w.owner, timeout, "").Changes
	old := all[1].Number
	_, err := w.db.Exec(context.Background(), rq.Stmt{SQL: "UPDATE odin_setting_change SET created_at = ? WHERE seq <= ?",
		Args: []any{w.store.Clock.Now().Add(-store.ChangesKept).UnixMilli() - 1, old}})
	require.NoError(t, err)
	ok(t, w.put(t, w.admin, timeout, "1000", 3))

	for query, complete := range map[string]bool{"": false, "?after_version=1": false, "?after_version=2": true, "?after_version=3": true,
		"?after=0": false, fmt.Sprintf("?after=%d", old-1): false, fmt.Sprintf("?after=%d", old): true} {
		got := w.missed(t, w.owner, timeout, query)
		require.Equal(t, complete, got.Complete, query)
		if query != "?after_version=3" {
			require.Equal(t, []string{"3: 800 to 900", "4: 900 to 1000"}, got.values(), query)
		}
	}
}
