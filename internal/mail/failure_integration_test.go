//go:build integration

package mail_test

// What the mail service does when a part it needs is away. A part is made to be away by a relay that
// only this test's client goes through.

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/iRavenIO/odin/internal/mail"
	"github.com/iRavenIO/odin/pkg/ids"
	"github.com/iRavenIO/odin/pkg/queue"
	"github.com/iRavenIO/odin/pkg/sealer"
	"github.com/iRavenIO/odin/pkg/testkit"
)

// refusals counts the addresses that could not be opened.
type refusals struct {
	mail.Opener
	n atomic.Int32
}

func (r *refusals) Open(ctx context.Context, key, sealed, aad string) ([]byte, error) {
	b, err := r.Opener.Open(ctx, key, sealed, aad)
	if err != nil {
		r.n.Add(1)
	}
	return b, err
}

var code = map[string]string{"code": "918273"}

func TestFailure_KeyServiceDown_TheMailWaits(t *testing.T) {
	var way *testkit.Relay
	var opened *refusals
	l := newLive(t, func(l *live) {
		way = testkit.NewRelay(t, l.env.Var("ODIN_KEYSERVICE_URL"))
		seal, err := sealer.OpenWithTokenFile(way.URL(l.env.Var("ODIN_KEYSERVICE_URL")), l.env.KeyServiceTokenFile(), l.env.Name())
		require.NoError(t, err)
		way.Down()
		opened = &refusals{Opener: seal}
		l.svc.Sealer = opened
	})
	address := l.address()
	l.publish(ids.New("mlr"), "draupnir/signin_code", "", address, code)
	require.Eventually(t, func() bool { return opened.n.Load() > 0 }, time.Minute, 20*time.Millisecond)
	require.Empty(t, l.box(address))

	way.Up()
	l.drained()
	require.Len(t, l.box(address), 1)
}

func TestFailure_QueueDown_TheMailWaits(t *testing.T) {
	var way *testkit.Relay
	l := newLive(t, func(l *live) {
		way = testkit.NewRelay(t, l.env.Var("ODIN_QUEUE_URL"))
		q, err := queue.Open(way.URL(l.env.Var("ODIN_QUEUE_URL")), l.env.Tenant)
		require.NoError(t, err)
		t.Cleanup(q.Close)
		l.reads = q
	})
	first, second := l.address(), l.address()
	l.publish(ids.New("mlr"), "draupnir/signin_code", "", first, code)
	l.drained()
	require.Len(t, l.box(first), 1)

	way.Down()
	l.publish(ids.New("mlr"), "draupnir/signin_code", "", second, code)
	require.Empty(t, l.box(second))

	way.Up()
	l.drained()
	require.Len(t, l.box(second), 1)
	require.Empty(t, l.box(first), "not sent again")
}

func TestFailure_MailNotSetUp_DroppedAndCounted(t *testing.T) {
	l := newLive(t, func(l *live) { delete(l.conf, "odin.resource.mail.host") })
	address := l.address()
	l.publish(ids.New("mlr"), "draupnir/signin_code", "", address, code)
	l.drained()
	require.Empty(t, l.box(address))
	require.Equal(t, 1.0, l.dropped("not_set_up"))
}

func TestFailure_FrontEndDoesNotAnswer_BuiltInText(t *testing.T) {
	l := newLive(t, func(l *live) {
		way := testkit.NewRelay(t, l.fronts.url)
		way.Down()
		for product := range l.svc.Front {
			l.svc.Front[product] = way.URL(l.fronts.url)
		}
	})
	address := l.address()
	l.publish(ids.New("mlr"), "draupnir/signin_code", "", address, code)
	l.drained()
	got := l.box(address)
	require.Len(t, got, 1)
	require.Contains(t, got[0].Text, "918273")
	require.Empty(t, l.fronts.requests())
}
