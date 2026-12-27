//go:build integration

package events

// What the events service does when a part it needs is away. A part is made to be away by a relay that
// only this test's client goes through.

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/iRavenIO/odin/pkg/clock"
	"github.com/iRavenIO/odin/pkg/queue"
	"github.com/iRavenIO/odin/pkg/rq"
	"github.com/iRavenIO/odin/pkg/sealer"
	"github.com/iRavenIO/odin/pkg/testkit"
)

func TestFailure_KeyServiceDown(t *testing.T) {
	r, to := newHooks(t), newReceiver(t)
	env := testkit.Stack(t)
	way := testkit.NewRelay(t, env.Var("ODIN_KEYSERVICE_URL"))
	seal, err := sealer.OpenWithTokenFile(way.URL(env.Var("ODIN_KEYSERVICE_URL")), env.KeyServiceTokenFile(), env.Name())
	require.NoError(t, err)
	r.hooks.Sealer = seal
	r.create(to.url, "", "muninn.")
	work := r.one("muninn.thing.made")
	way.Down()

	status, b := r.request("POST", "/odin/v1/webhooks", "", r.token("developer", ""), `{"url":"`+to.url+`","types":["muninn."]}`)
	require.Equal(t, 503, status, string(b))
	require.Contains(t, string(b), "key_service_unavailable")
	require.Positive(t, r.handle(work), "the call is left for later")
	require.Empty(t, to.got())

	way.Up()
	require.Zero(t, r.handle(work))
	require.Zero(t, r.handle(work))
	require.Len(t, to.got(), 1)
}

func TestFailure_DatabaseHasNoLeader(t *testing.T) {
	h, to := newHooks(t), newReceiver(t)
	h.create(to.url, "", "muninn.")
	a := alertsOn(t, h)
	env := testkit.Stack(t)
	nodes, ways := testkit.Relays(t, env.Var("ODIN_ODIN_DB_URL"))
	db, err := rq.Open(nodes)
	require.NoError(t, err)
	work := a.hookRig.one("muninn.thing.made")
	real := a.hooks.Store.DB
	require.NoError(t, db.Ping(context.Background()))
	for _, way := range ways {
		way.Down()
	}
	a.hooks.Store.DB = db

	alert := a.raised(a.key("down"))
	require.Error(t, a.alerts.Handle(context.Background(), alert), "the event stays on the queue")
	require.Error(t, a.hooks.FanOut(context.Background(), []queue.Message{a.event("muninn.thing.made", `{}`)}))
	require.Positive(t, a.handle(work))
	require.Empty(t, to.got())

	for _, way := range ways {
		way.Up()
	}
	a.send(alert)
	a.send(alert)
	require.Zero(t, a.handle(work))
	require.Zero(t, a.handle(work))
	require.Len(t, to.got(), 1)
	require.Len(t, a.mails(), 0, "nobody is a member to mail")
	a.hooks.Store.DB = real
	require.Contains(t, a.all("").keys(), a.key("down"))
}

// What the queue holds when it is away from the service, or while the trace store is away, is not lost.
func TestFailure_QueueDown_EventsAndWebhooksWait(t *testing.T) {
	r, to := newHooks(t), newReceiver(t)
	rig := newRig(t, "")
	way := testkit.NewRelay(t, rig.env.Var("ODIN_QUEUE_URL"))
	q, err := queue.Open(way.URL(rig.env.Var("ODIN_QUEUE_URL")), rig.env.Tenant)
	require.NoError(t, err)
	t.Cleanup(q.Close)

	r.create(to.url, "", "muninn.")
	own, work := "T_"+strings.ToUpper(rig.name), "odin.cmd.t"+rig.name+".webhook"
	ctx := context.Background()
	_, err = rig.js.CreateStream(ctx, streamOf(own, work))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, rig.js.DeleteStream(ctx, own)) })
	r.hooks.Queue, r.hooks.WorkSubject = q, work
	running, stop := context.WithCancel(ctx)
	var all sync.WaitGroup
	all.Go(func() {
		_ = r.hooks.Fan(running, q, "odin-events-webhooks-test-"+rig.name, []string{rig.subject + ">"}, nil)
	})
	all.Go(func() { _ = r.hooks.Deliver(running, q, own, "odin-events-deliver-"+rig.name) })
	all.Go(func() {
		_ = rig.svc.Record(running, q, rig.consumer, []string{rig.subject + ">"}, func() bool { return true })
	})
	t.Cleanup(func() {
		stop()
		all.Wait()
		_ = rig.stream.DeleteConsumer(ctx, "odin-events-webhooks-test-"+rig.name)
	})
	// By the real clock, since the list covers the last 24 hours of it.
	first := rig.message(clock.System{}.Now(), "made", `{}`)
	rig.publish(t, first)
	require.Eventually(t, func() bool { return len(to.got()) == 1 }, time.Minute, 20*time.Millisecond)
	rig.settle(t)

	way.Down()
	second := rig.message(clock.System{}.Now(), "made", `{}`)
	rig.publish(t, second)
	require.Len(t, to.got(), 1)

	way.Up()
	require.Eventually(t, func() bool { return len(to.got()) == 2 }, 2*time.Minute, 20*time.Millisecond)
	rig.settle(t)
	require.ElementsMatch(t, []string{first.ID, second.ID}, found(rig.list(t, "")))
	require.Len(t, to.got(), 2, "each is called once")
}

func TestFailure_TraceStoreDown_WebhooksAndAlertsWork(t *testing.T) {
	h, to := newHooks(t), newReceiver(t)
	h.create(to.url, "", "muninn.")
	a := alertsOn(t, h)
	env := testkit.Stack(t)
	way := testkit.NewRelay(t, env.Var("DEV_TRACE_STORE_NATIVE"))
	way.Down()
	rig := newRig(t, way.Address)
	g := &gate{to: rig.svc}
	rig.svc.recorder.Store = g
	rig.record(t)
	// By the real clock, as the list reads it.
	m := rig.message(clock.System{}.Now(), "made", `{}`)
	rig.publish(t, m)
	require.Eventually(t, func() bool { return g.failed.Load() > 0 }, time.Minute, 20*time.Millisecond)

	require.Zero(t, a.handle(a.hookRig.one("muninn.thing.made")))
	require.Len(t, to.got(), 1)
	a.raise(a.key("trace"))
	require.Contains(t, a.all("").keys(), a.key("trace"))
	n, _ := rig.waiting(t)
	require.Equal(t, 1, n, "the record waits in the queue")

	way.Up()
	rig.settle(t)
	require.Equal(t, []string{m.ID}, found(rig.list(t, "")))
}

func (p AlertPage) keys() (out []string) {
	for _, one := range p.Alerts {
		out = append(out, one.Key)
	}
	return out
}
