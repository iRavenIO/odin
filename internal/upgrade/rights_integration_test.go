//go:build integration

package upgrade

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"

	"github.com/iRavenIO/odin/pkg/cache"
	"github.com/iRavenIO/odin/pkg/ids"
	"github.com/iRavenIO/odin/pkg/install"
	"github.com/iRavenIO/odin/pkg/instance"
	"github.com/iRavenIO/odin/pkg/testkit"
	"github.com/iRavenIO/odin/pkg/version"
)

// The whole job with a user of the cache that has only the rights of a named installation: it lists no keys. The
// other stores are fakes.
func TestStack_JobWithTheRightsOfAnInstallation(t *testing.T) {
	stack := testkit.Stack(t)
	ctx := t.Context()
	address := stack.Var("ODIN_CACHE_URL")
	o, err := redis.ParseURL(address)
	require.NoError(t, err)
	admin := redis.NewClient(o)
	t.Cleanup(func() { _ = admin.Close() })
	id := ids.New("tst")
	name, err := instance.Parse("u" + id[len(id)-14:])
	require.NoError(t, err)
	password := ids.New("tst")
	// Before the user is made, so that no failure leaves it behind.
	t.Cleanup(func() { require.NoError(t, admin.Do(context.Background(), "ACL", "DELUSER", name.String()).Err()) })
	rule := []any{"ACL", "SETUSER", name.String(), "reset", "resetchannels", "on", ">" + password, "~" + name.CachePrefix() + "*"}
	for _, r := range cache.Rights {
		rule = append(rule, r)
	}
	require.NoError(t, admin.Do(ctx, rule...).Err())
	c, err := cache.Open(strings.Replace(address, "://", "://"+name.String()+":"+password+"@", 1), name)
	require.NoError(t, err)
	t.Cleanup(func() { _ = c.Close() })
	_, err = c.(cache.Lister).Keys(ctx, "odin:")
	require.ErrorIs(t, err, cache.ErrNoScan)

	w := newWorld(t, "0.4.0", "0.5.0")
	w.Cache, w.Hold, w.Look, w.Now = c, 2*time.Second, 100*time.Millisecond, time.Now
	w.objects.clock = time.Now
	// What the publisher of the config service writes: the copies are asked for their finishing work through it.
	w.Publish = func(ctx context.Context) error {
		e := install.State{Form: install.Form, State: install.Installed, Version: w.rows.row.Version,
			UpgradingTo: w.rows.row.UpgradingTo}
		if f := w.rows.marks.Finishing; f != nil {
			e.Finishing, e.Asking = f.To, f.At
		}
		b, err := json.Marshal(e)
		if err != nil {
			return err
		}
		return c.Set(ctx, cache.Key("odin", "install"), string(b), 0)
	}
	// A step that hangs ends here, so that the clean-up still runs.
	run := func(step string) error {
		limit, stop := context.WithTimeout(ctx, 2*time.Minute)
		defer stop()
		return w.Run(limit, step)
	}
	reporting, end := context.WithCancel(ctx)
	done := make(chan struct{})
	services := 0
	for _, p := range []string{"odin", "heimdall"} {
		for _, s := range Services[p] {
			services++
			go func() {
				defer func() { done <- struct{}{} }()
				version.Report(reporting, c, p, s, "c1")
			}()
		}
	}
	t.Cleanup(func() {
		end()
		for range services {
			<-done
		}
		require.NoError(t, c.Del(context.Background(), version.ServicesKey()))
		require.NoError(t, c.Del(context.Background(), cache.Key("odin", "install")))
		for _, p := range []string{"odin", "heimdall"} {
			require.NoError(t, c.Del(context.Background(), version.FinishKey(p)))
			for _, s := range Services[p] {
				require.NoError(t, c.Del(context.Background(), cache.Key("odin", "service", p, s, "c1")))
			}
		}
	})

	for _, step := range []string{"check", "backup", "expand"} {
		require.NoError(t, run(step), step)
	}
	require.ErrorContains(t, run("wait"), "--old-copies-checked")
	w.OldCopiesChecked = true
	require.NoError(t, run("wait"))
	require.NoError(t, run("finish"))
	require.Equal(t, "0.5.0", w.rows.row.Version)
}
