//go:build integration

package config_test

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/iRavenIO/odin/internal/app"
	"github.com/iRavenIO/odin/pkg/cache"
)

func TestMigrate_MakesTheStreamOfVor_ASecondRunChangesNothing(t *testing.T) {
	r, ctx := setup(t), context.Background()
	keep(t, r.cache, cache.Key("odin", "install"))
	keep(t, r.cache, cache.Key("odin", "lock", "trace_store"))
	env(t, r.env, `{}`)
	nc, err := nats.Connect(r.env.Var("ODIN_QUEUE_URL"))
	require.NoError(t, err)
	defer nc.Close()
	js, err := jetstream.New(nc)
	require.NoError(t, err)
	t.Setenv("ODIN_PRODUCTS", "")
	require.NoError(t, os.Unsetenv("ODIN_PRODUCTS"))
	migrated := func() *jetstream.StreamInfo {
		t.Helper()
		require.NoError(t, app.Migrate(ctx))
		s, err := js.Stream(ctx, "VOR")
		require.NoError(t, err)
		return s.CachedInfo()
	}
	one := migrated()
	require.Equal(t, []string{"odin.cmd.vor.>"}, one.Config.Subjects)
	require.Equal(t, 7*24*time.Hour, one.Config.MaxAge)
	require.EqualValues(t, 64<<20, one.Config.MaxBytes)
	require.Equal(t, jetstream.WorkQueuePolicy, one.Config.Retention)
	require.Equal(t, jetstream.DiscardNew, one.Config.Discard)
	two := migrated()
	require.Equal(t, one.Config, two.Config)
	require.Equal(t, one.Created, two.Created, "it was not made anew")
	t.Setenv("ODIN_PRODUCTS", "odin,heimdall,vor")
	three := migrated()
	require.Equal(t, one.Config, three.Config)
	require.Equal(t, one.Created, three.Created)
}
