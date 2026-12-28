//go:build integration

package config_test

// What the config service does when a part it needs is away. A part is made to be away by a relay that
// only this test's client goes through.

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/iRavenIO/odin/internal/config"
	"github.com/iRavenIO/odin/internal/publish"
	"github.com/iRavenIO/odin/internal/store"
	"github.com/iRavenIO/odin/pkg/cache"
	"github.com/iRavenIO/odin/pkg/queue"
	"github.com/iRavenIO/odin/pkg/rq"
	"github.com/iRavenIO/odin/pkg/sealer"
	"github.com/iRavenIO/odin/pkg/testkit"
)

func (w *web) stored(t *testing.T) map[string]store.Row {
	t.Helper()
	rows, err := w.store.Values(context.Background())
	require.NoError(t, err)
	return rows
}

func (w *web) published(t *testing.T) string {
	t.Helper()
	v, _, err := w.cache.Get(context.Background(), publish.EntryKey("huginn"))
	require.NoError(t, err)
	return v
}

func TestFailure_KeyServiceDown(t *testing.T) {
	w := newWeb(t)
	way := testkit.NewRelay(t, w.env.Var("ODIN_KEYSERVICE_URL"))
	seal, err := sealer.OpenWithTokenFile(way.URL(w.env.Var("ODIN_KEYSERVICE_URL")), w.env.KeyServiceTokenFile(), w.env.Name())
	require.NoError(t, err)
	w.pub.Sealer = seal
	ok(t, w.put(t, w.admin, timeout, "700", 0))
	before := w.published(t)
	way.Down()

	refused(t, w.put(t, w.admin, token, `"made-up-secret"`, 0), 503, "key_service_unavailable")
	require.NotContains(t, w.stored(t), token, "nothing is written without being sealed")
	require.Equal(t, before, w.published(t))
	// What needs no key goes on.
	require.Equal(t, 200, w.call(t, w.admin, "GET", "/odin/v1/settings/"+timeout, "").Status)
	ok(t, w.put(t, w.admin, timeout, "800", 1))

	way.Up()
	ok(t, w.put(t, w.admin, token, `"made-up-secret"`, 0))
	require.Equal(t, int64(1), w.stored(t)[token].Version)
}

func TestFailure_DatabaseHasNoLeader(t *testing.T) {
	w := newWeb(t)
	nodes, ways := testkit.Relays(t, w.env.Var("ODIN_ODIN_DB_URL"))
	db, err := rq.Open(nodes)
	require.NoError(t, err)
	ok(t, w.put(t, w.admin, timeout, "700", 0))
	before := w.published(t)
	real := w.store.DB
	require.NoError(t, db.Ping(context.Background()))
	for _, way := range ways {
		way.Down()
	}
	w.store.DB = db

	refused(t, w.put(t, w.admin, timeout, "800", 1), 503, "store_unavailable")
	require.Equal(t, before, w.published(t), "the services keep what they have")

	for _, way := range ways {
		way.Up()
	}
	ok(t, w.put(t, w.admin, timeout, "800", 1))
	w.store.DB = real
	require.Equal(t, int64(2), w.stored(t)[timeout].Version, "written once")
}

func TestFailure_CacheEmptied(t *testing.T) {
	w := newWeb(t)
	ok(t, w.put(t, w.admin, timeout, "700", 0))
	before := w.published(t)
	require.NotEmpty(t, before)
	keep(t, w.cache, cache.Key("odin", "lock", "publish"))
	require.NoError(t, w.cache.Del(context.Background(), publish.EntryKey("huginn")))

	running, stop := context.WithCancel(context.Background())
	ended := make(chan struct{})
	go func() { w.pub.Run(running); close(ended) }()
	defer func() { stop(); <-ended }()
	require.Eventually(t, func() bool { return w.published(t) != "" }, time.Minute, 20*time.Millisecond)
	require.JSONEq(t, before, w.published(t))
}

func TestFailure_QueueDown_TheWriteStands(t *testing.T) {
	w := newWeb(t)
	way := testkit.NewRelay(t, w.env.Var("ODIN_QUEUE_URL"))
	q, err := queue.Open(way.URL(w.env.Var("ODIN_QUEUE_URL")), w.env.Tenant)
	require.NoError(t, err)
	t.Cleanup(q.Close)
	w.svc.Queue = q
	require.NoError(t, q.Ping(context.Background()))
	way.Down()

	ok(t, w.put(t, w.admin, timeout, "700", 0))
	require.Contains(t, w.published(t), "700", "the reading every 60 seconds then finds it")
	require.Empty(t, w.events(t), "the news waits in the database")

	way.Up()
	require.Eventually(t, func() bool { return q.Ping(context.Background()) == nil }, time.Minute, 20*time.Millisecond)
	ok(t, w.put(t, w.admin, timeout, "800", 1))
	var versions []int64
	for _, m := range w.events(t) {
		var c config.Change
		require.NoError(t, json.Unmarshal(m.Data, &c))
		versions = append(versions, c.Version)
	}
	require.Equal(t, []int64{1, 2}, versions, "both, in their order")
}

func TestFailure_MailNotSetUp_ThePanelSaysSo(t *testing.T) {
	o := newOutside(t)
	r, _ := o.one(t, "mail")
	require.Equal(t, "unset", r.Status)
}
