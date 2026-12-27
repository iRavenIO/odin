//go:build integration

package cache_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"

	"github.com/iRavenIO/odin/pkg/cache"
	"github.com/iRavenIO/odin/pkg/ids"
	"github.com/iRavenIO/odin/pkg/instance"
	"github.com/iRavenIO/odin/pkg/testkit"
)

// Two installations on one server in cluster mode, each with a user of its own.
func TestTwoInstallations_OneServer(t *testing.T) {
	env, ctx := testkit.Stack(t), t.Context()
	address := env.Var("ODIN_CACHE_URL")
	o, err := redis.ParseURL(address)
	require.NoError(t, err)
	admin := redis.NewClient(o)
	t.Cleanup(func() { _ = admin.Close() })

	type installation struct {
		name instance.Name
		url  string
		c    cache.Client
	}
	start := func() installation {
		id := ids.New("tst")
		name, err := instance.Parse("t" + id[len(id)-14:])
		require.NoError(t, err)
		password := ids.New("tst")
		// Before the user is made, so that no failure leaves it behind.
		t.Cleanup(func() { require.NoError(t, admin.Do(context.Background(), "ACL", "DELUSER", name.String()).Err()) })
		rule := []any{"ACL", "SETUSER", name.String(), "reset", "resetchannels", "on", ">" + password, "~" + name.CachePrefix() + "*"}
		for _, r := range cache.Rights {
			rule = append(rule, r)
		}
		require.NoError(t, admin.Do(ctx, rule...).Err())
		in := installation{name: name, url: strings.Replace(address, "://", "://"+name.String()+":"+password+"@", 1)}
		in.c, err = cache.Open(in.url, name)
		require.NoError(t, err)
		t.Cleanup(func() { _ = in.c.Close() })
		return in
	}
	north, south := start(), start()

	// Every way of the client, on the same key in both.
	user := cache.Slot("huginn:usr_1", "spent")
	script := cache.NewScript(`redis.call('SET', KEYS[2], redis.call('GET', KEYS[1]), 'PX', 60000) return redis.call('GET', KEYS[2])`)
	for _, in := range []installation{north, south} {
		me, c := in.name.String(), in.c
		require.NoError(t, c.Ping(ctx))
		got, err := c.SetNX(ctx, user, me, time.Minute)
		require.NoError(t, err)
		require.True(t, got, "the other installation's key is seen")
		ran, err := c.Run(ctx, script, []string{user, cache.Slot("huginn:usr_1", "copy")})
		require.NoError(t, err)
		require.Equal(t, me, ran)
		n, err := c.Incr(ctx, "huginn:n", time.Minute)
		require.NoError(t, err)
		require.EqualValues(t, 1, n)
		require.NoError(t, c.Expire(ctx, "huginn:n", time.Minute))
		require.NoError(t, c.SAdd(ctx, "huginn:set", me, "x"))
		require.NoError(t, c.Expire(ctx, "huginn:set", time.Minute))
		require.NoError(t, c.SRem(ctx, "huginn:set", "x"))
		members, err := c.SMembers(ctx, "huginn:set")
		require.NoError(t, err)
		require.Equal(t, []string{me}, members)
		require.EqualValues(t, 1, admin.Exists(ctx, me+":"+user).Val(), "the key as it is kept")
	}
	require.NoError(t, south.c.Set(ctx, "huginn:once", "s", time.Minute))
	require.NoError(t, north.c.Del(ctx, user))
	v, ok, err := south.c.GetDel(ctx, user)
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, south.name.String(), v)

	// The credentials of one with the name of the other: the start says so, and does not call it an outage.
	_, err = cache.Open(south.url, north.name)
	require.ErrorContains(t, err, "ODIN_NAME")

	// Nothing the user sends reads a foreign key or gives its name. Each is refused for the right, not for its form.
	raw, err := redis.ParseURL(south.url)
	require.NoError(t, err)
	bare := redis.NewClient(raw)
	t.Cleanup(func() { _ = bare.Close() })
	foreign, own := north.name.String()+":huginn:n", south.name.String()+":huginn:n"
	pattern, channel := north.name.String()+":*", north.name.String()+":news"
	slot, err := admin.ClusterKeySlot(ctx, foreign).Result()
	require.NoError(t, err)
	listed, err := admin.ClusterGetKeysInSlot(ctx, int(slot), 1000).Result()
	require.NoError(t, err)
	require.Contains(t, listed, foreign, "the key is there to be found")
	for _, c := range [][]any{
		{"KEYS", "*"}, {"SCAN", "0"}, {"RANDOMKEY"}, {"DBSIZE"},
		{"CLUSTER", "GETKEYSINSLOT", slot, "1000"}, {"CLUSTER", "COUNTKEYSINSLOT", slot}, {"CLUSTER", "SLOT-STATS", "SLOTSRANGE", slot, slot},
		{"OBJECT", "ENCODING", foreign}, {"MEMORY", "USAGE", foreign},
		{"SORT", own, "BY", pattern, "GET", pattern}, {"SORT_RO", own, "BY", pattern, "GET", pattern},
		{"MONITOR"}, {"CLIENT", "LIST"}, {"SLOWLOG", "GET"}, {"ACL", "LIST"}, {"ACL", "LOG"}, {"CONFIG", "GET", "*"},
		{"SUBSCRIBE", channel}, {"PSUBSCRIBE", pattern}, {"SSUBSCRIBE", channel}, {"PUBLISH", channel, "x"},
		{"SPUBLISH", channel, "x"}, {"PUBSUB", "CHANNELS"},
		{"GET", foreign}, {"EXISTS", foreign}, {"TYPE", foreign}, {"PTTL", foreign}, {"SET", foreign, "x"}, {"DEL", foreign},
		{"DUMP", foreign}, {"COPY", foreign, own}, {"RENAME", foreign, own}, {"MIGRATE", "127.0.0.1", "1", foreign, "0", "1"},
		{"FLUSHALL"}, {"FLUSHDB"}, {"SCRIPT", "FLUSH"}, {"FUNCTION", "LIST"},
		{"EVAL", "return 1", "1", foreign},
		{"EVAL", "return redis.call('GET', ARGV[1])", "0", foreign},
		{"EVAL", "return redis.call('KEYS', '*')", "0"},
		{"EVAL", "return redis.call('SCAN', '0')", "0"},
		{"EVAL", "return redis.call('RANDOMKEY')", "0"},
		{"EVAL", "return redis.call('CLUSTER', 'GETKEYSINSLOT', ARGV[1], '1000')", "0", slot},
	} {
		v, err := bare.Do(ctx, c...).Result()
		require.Error(t, err, "%v was answered with %v", c, v)
		require.Regexp(t, "NOPERM|ACL failure|not allowed from script", err.Error(), "%v", c)
	}
	// A server with DEBUG switched off refuses it before it looks at the right, so the right is asked for by itself.
	answer, err := admin.Do(ctx, "ACL", "DRYRUN", south.name.String(), "DEBUG", "OBJECT", own).Text()
	require.NoError(t, err)
	require.Contains(t, answer, "no permissions to run")
}

// A key without a tag and one that has the whole of it as its tag lie in one slot only without a prefix (trap 1).
func TestRun_LooksAtTheKeysAsTheyAreSent(t *testing.T) {
	env := testkit.Stack(t)
	name, err := instance.Parse("north")
	require.NoError(t, err)
	c, err := cache.Open(env.Var("ODIN_CACHE_URL"), name)
	require.NoError(t, err)
	t.Cleanup(func() { _ = c.Close() })
	nothing := cache.NewScript("return 1")
	keys := []string{"huginn:catalogue", "{huginn:catalogue}:version"}
	_, err = c.Run(t.Context(), nothing, keys)
	require.ErrorContains(t, err, "slot")
	_, err = c.Run(t.Context(), nothing, []string{cache.Slot("huginn:catalogue"), cache.Slot("huginn:catalogue", "version")})
	require.NoError(t, err)
	_, err = env.Cache().Run(t.Context(), nothing, keys)
	require.NoError(t, err, "on a development stack it goes on as before")
}
