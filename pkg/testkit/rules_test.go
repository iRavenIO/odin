package testkit

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/iRavenIO/odin/pkg/cache"
)

func cacheRules(t *testing.T, c cache.Client, prefix string, pass func(time.Duration)) {
	t.Helper()
	ctx := context.Background()
	k := func(s string) string { return prefix + s }
	_, ok, err := c.Get(ctx, k("none"))
	require.NoError(t, err)
	require.False(t, ok)

	done, err := c.SetNX(ctx, k("nx"), "1", 200*time.Millisecond)
	require.NoError(t, err)
	require.True(t, done)
	done, err = c.SetNX(ctx, k("nx"), "2", time.Minute)
	require.NoError(t, err)
	require.False(t, done)
	v, ok, err := c.Get(ctx, k("nx"))
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, "1", v)

	for want := int64(1); want <= 3; want++ {
		n, err := c.Incr(ctx, k("n"), 200*time.Millisecond)
		require.NoError(t, err)
		require.Equal(t, want, n)
	}
	pass(300 * time.Millisecond) // the life counts from the first Incr
	n, err := c.Incr(ctx, k("n"), time.Minute)
	require.NoError(t, err)
	require.EqualValues(t, 1, n)
	_, ok, err = c.Get(ctx, k("nx"))
	require.NoError(t, err)
	require.False(t, ok)

	require.NoError(t, c.Set(ctx, k("held"), "mine", time.Minute))
	for _, one := range []struct {
		key, was string
		want     bool
	}{{"held", "other", false}, {"absent", "", false}, {"held", "mine", true}} {
		done, err = cache.SetIf(ctx, c, k(one.key), one.was, "new", 200*time.Millisecond)
		require.NoError(t, err)
		require.Equal(t, one.want, done, one)
	}
	_, ok, err = c.Get(ctx, k("absent"))
	require.NoError(t, err)
	require.False(t, ok)
	pass(300 * time.Millisecond)
	_, ok, err = c.Get(ctx, k("held"))
	require.NoError(t, err)
	require.False(t, ok, "it has the new life")
	_, err = cache.SetIf(ctx, c, k("held"), "", "new", 0)
	require.Error(t, err)
	require.NoError(t, c.Set(ctx, k("held"), "mine", time.Minute))
	for _, one := range []struct {
		was  string
		want bool
	}{{"other", false}, {"mine", true}, {"mine", false}} {
		done, err = cache.DelIf(ctx, c, k("held"), one.was)
		require.NoError(t, err)
		require.Equal(t, one.want, done, one)
	}

	require.NoError(t, c.Set(ctx, k("once"), "x", time.Minute))
	v, ok, err = c.GetDel(ctx, k("once"))
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, "x", v)
	_, ok, err = c.GetDel(ctx, k("once"))
	require.NoError(t, err)
	require.False(t, ok)

	require.NoError(t, c.SAdd(ctx, k("s"), "a", "b", "a"))
	require.NoError(t, c.SRem(ctx, k("s"), "a"))
	m, err := c.SMembers(ctx, k("s"))
	require.NoError(t, err)
	require.Equal(t, []string{"b"}, m)
	for _, s := range []string{"n", "s"} {
		require.NoError(t, c.Del(ctx, k(s)))
	}
}
