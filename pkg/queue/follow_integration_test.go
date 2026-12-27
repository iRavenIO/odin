//go:build integration

package queue_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/iRavenIO/odin/pkg/queue"
	"github.com/iRavenIO/odin/pkg/testkit"
)

func TestFollow_EveryCopyHears_AnotherTenantRefused(t *testing.T) {
	e := testkit.Stack(t)
	other := testkit.Stack(t)
	q := e.Queue()
	require.NoError(t, q.EnsureStreams(context.Background()))
	subject := "odin.odin.selftest." + strings.TrimPrefix(e.Tenant, "tnt_")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	one, two := make(chan string, 8), make(chan string, 8)
	require.NoError(t, e.Queue().Follow(ctx, subject, func(m queue.Message) { one <- m.Tenant; panic("a fault") }))
	require.NoError(t, e.Queue().Follow(ctx, subject, func(m queue.Message) { two <- m.Tenant }))
	require.NoError(t, other.Queue().Publish(context.Background(), subject, queue.Actor{}, nil))
	require.NoError(t, q.Publish(context.Background(), subject, queue.Actor{}, nil))
	require.NoError(t, q.Publish(context.Background(), subject, queue.Actor{}, nil))
	for _, got := range []chan string{one, two} {
		for range 2 {
			select {
			case tenant := <-got:
				require.Equal(t, e.Tenant, tenant, "a message of another tenant is not handled")
			case <-time.After(5 * time.Second):
				t.Fatal("not heard")
			}
		}
	}
}
