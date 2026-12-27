//go:build integration

package settings

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/iRavenIO/odin/pkg/cache"
	"github.com/iRavenIO/odin/pkg/queue"
	"github.com/iRavenIO/odin/pkg/sealer"
	"github.com/iRavenIO/odin/pkg/testkit"
)

// product is a name no other test has, and its entry is removed afterwards.
func product(t *testing.T, e *testkit.Env, c cache.Client) (string, string) {
	t.Helper()
	p := "t" + strings.ToLower(strings.TrimPrefix(e.Tenant, "tnt_"))
	p = strings.Map(func(r rune) rune {
		if r >= '0' && r <= '9' {
			return 'a' + r - '0'
		}
		return r
	}, p)
	key := cache.Key("odin", "settings", p)
	t.Cleanup(func() { require.NoError(t, c.Del(context.Background(), key)) })
	return p, key
}

// removeSent takes out of the stream the messages this test's tenant sent last on the subject.
func removeSent(t *testing.T, e *testkit.Env, subject string) {
	t.Cleanup(func() {
		nc, err := nats.Connect(e.Var("ODIN_QUEUE_URL"))
		require.NoError(t, err)
		defer nc.Close()
		js, err := jetstream.New(nc)
		require.NoError(t, err)
		stream, err := js.Stream(context.Background(), "EVENTS")
		require.NoError(t, err)
		for {
			raw, err := stream.GetLastMsgForSubject(context.Background(), subject)
			var m queue.Message
			if err != nil || json.Unmarshal(raw.Data, &m) != nil || m.Tenant != e.Tenant ||
				stream.DeleteMsg(context.Background(), raw.Sequence) != nil {
				return
			}
		}
	})
}

func numbers(p string) *Set {
	return Declare(p, []Def{{Name: p + ".a", Type: "number", Default: 1, WriteRole: "admin"}})
}

func write(t *testing.T, c cache.Client, key, p string, value int, version int64) {
	t.Helper()
	require.NoError(t, c.Set(context.Background(), key, entryOf(map[string]v{p + ".a": {value, version}}), 0))
}

func TestChange_ReachesServiceWithin2s(t *testing.T) {
	e := testkit.Stack(t)
	c, q := e.Cache(), e.Queue()
	require.NoError(t, q.EnsureStreams(context.Background()))
	p, key := product(t, e, c)
	write(t, c, key, p, 2, 1)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	// Two copies of one service: both hear.
	one, two := numbers(p), numbers(p)
	require.NoError(t, one.Start(ctx, c, e.Queue()))
	require.NoError(t, two.Start(ctx, c, e.Queue()))
	require.True(t, one.Ready() && two.Ready())

	write(t, c, key, p, 3, 2)
	removeSent(t, e, settingChanged)
	require.NoError(t, q.Publish(context.Background(), settingChanged, queue.Actor{}, map[string]any{"name": p + ".a", "version": 2}))
	require.Eventually(t, func() bool { return one.Int(p+".a") == 3 && two.Int(p+".a") == 3 }, 2*time.Second, 10*time.Millisecond)
}

func TestQueueStopped_Within60s(t *testing.T) {
	e := testkit.Stack(t)
	c := e.Cache()
	p, key := product(t, e, c)
	write(t, c, key, p, 2, 1)
	q, err := queue.Open(e.Var("ODIN_QUEUE_URL"), e.Tenant)
	require.NoError(t, err)
	s := numbers(p)
	require.Equal(t, 60*time.Second, s.every)
	// The interval is moved, so that the test does not take a minute.
	s.every = 200 * time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	require.NoError(t, s.Start(ctx, c, q))
	// This connection is the test's own: the service has no queue from here on.
	q.Close()
	write(t, c, key, p, 3, 2)
	require.Eventually(t, func() bool { return s.Int(p+".a") == 3 }, 5*time.Second, 10*time.Millisecond)
}

func TestCacheEmptied_KeepsValues(t *testing.T) {
	e := testkit.Stack(t)
	c := &counted{Client: e.Cache()}
	p, key := product(t, e, c.Client)
	write(t, c, key, p, 2, 1)
	s := numbers(p)
	s.every = 50 * time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	require.NoError(t, s.Start(ctx, c, e.Queue()))
	require.NoError(t, c.Del(context.Background(), key))
	require.Eventually(t, func() bool { return c.missed.Load() >= 3 }, 5*time.Second, 10*time.Millisecond)
	require.True(t, s.Ready())
	require.EqualValues(t, 2, s.Int(p+".a"))
}

func TestSecret_SealedForTheProduct_OpensWithItsPolicy(t *testing.T) {
	e := testkit.Stack(t)
	ctx := context.Background()
	root, err := sealer.OpenWithTokenFile(e.Var("ODIN_KEYSERVICE_URL"), e.KeyServiceTokenFile(), e.Name())
	require.NoError(t, err)
	own := productSealer(t, e, "huginn")
	name := "huginn.a.token"
	// As internal/publish seals it. Nothing is written to the cache: huginn's entry may be in use.
	sealed, err := root.Seal(ctx, "odin-huginn-settings", []byte("v4lue"), "settings/"+name)
	require.NoError(t, err)
	s := sample().OpenWith(own)
	give(s, map[string]v{token: {map[string]string{"sealed": sealed}, 1}})
	got, err := s.Secret(ctx, name)
	require.NoError(t, err)
	require.Equal(t, "v4lue", string(got))

	// Sealed for another name, it does not open.
	other, err := root.Seal(ctx, "odin-huginn-settings", []byte("v4lue"), "settings/huginn.a.other")
	require.NoError(t, err)
	give(s, map[string]v{token: {map[string]string{"sealed": other}, 2}})
	_, err = s.Secret(ctx, name)
	require.ErrorIs(t, err, sealer.ErrOpen)
}

func TestDeclaration_ReachesTheQueue(t *testing.T) {
	e := testkit.Stack(t)
	c, q := e.Cache(), e.Queue()
	require.NoError(t, q.EnsureStreams(context.Background()))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	const subject = "odin.muninn.settings.declared"
	heard := make(chan queue.Message, 4)
	require.NoError(t, q.Follow(ctx, subject, func(m queue.Message) { heard <- m }))
	removeSent(t, e, subject)
	require.NoError(t, Declare("muninn", nil).Needs("object_store").Start(ctx, c, e.Queue()))
	select {
	case m := <-heard:
		require.Contains(t, string(m.Data), `"resources":["object_store"]`)
	case <-time.After(5 * time.Second):
		t.Fatal("no declaration")
	}
}

type counted struct {
	cache.Client
	missed atomic.Int64
}

func (c *counted) Get(ctx context.Context, key string) (string, bool, error) {
	value, found, err := c.Client.Get(ctx, key)
	if err == nil && !found {
		c.missed.Add(1)
	}
	return value, found, err
}

// productSealer signs in with one product's policy, which dev/init/keyservice.sh made.
func productSealer(t *testing.T, e *testkit.Env, p string) *sealer.Sealer {
	t.Helper()
	root, err := os.ReadFile(e.KeyServiceTokenFile())
	require.NoError(t, err)
	body, err := json.Marshal(map[string]any{"policies": []string{"odin-" + p}, "ttl": "5m"})
	require.NoError(t, err)
	req, err := http.NewRequest(http.MethodPost, e.Var("ODIN_KEYSERVICE_URL")+"/v1/auth/token/create", bytes.NewReader(body))
	require.NoError(t, err)
	req.Header.Set("X-Vault-Token", strings.TrimSpace(string(root)))
	res, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer func() { _ = res.Body.Close() }()
	var a struct {
		Auth struct {
			Token string `json:"client_token"`
		} `json:"auth"`
	}
	require.NoError(t, json.NewDecoder(res.Body).Decode(&a))
	require.True(t, a.Auth.Token != "", "no token for the policy")
	file := filepath.Join(t.TempDir(), "token")
	require.NoError(t, os.WriteFile(file, []byte(a.Auth.Token), 0o600))
	s, err := sealer.OpenWithTokenFile(e.Var("ODIN_KEYSERVICE_URL"), file, e.Name())
	require.NoError(t, err)
	return s
}
