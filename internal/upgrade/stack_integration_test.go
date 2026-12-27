//go:build integration

package upgrade

import (
	"context"
	"io"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/iRavenIO/odin/pkg/cache"
	"github.com/iRavenIO/odin/pkg/testkit"
)

// The two things the job asks of the real stores that no fake shows. Both only read, but for one key that ends by
// itself.
func TestStack_BackupOfRqliteIsWhole_AndTheCacheListsKeys(t *testing.T) {
	stack := testkit.Stack(t)
	ctx, stop := context.WithTimeout(context.Background(), 2*time.Minute)
	defer stop()

	c := newCheck()
	n, err := stack.DB().Backup(ctx, io.MultiWriter(c))
	require.NoError(t, err)
	require.Equal(t, n, c.size)
	require.NoError(t, c.whole())

	client := stack.Cache()
	key := cache.Key("odin", "service", "odin", "config", stack.Tenant)
	require.NoError(t, client.Set(ctx, key, "0.5.0", 30*time.Second))
	defer func() { _ = client.Del(ctx, key) }()
	keys, err := client.(cache.Lister).Keys(ctx, cache.Key("odin", "service", ""))
	require.NoError(t, err)
	require.Contains(t, keys, key)
}
