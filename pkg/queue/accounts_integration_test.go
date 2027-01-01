//go:build integration

package queue_test

import (
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/iRavenIO/odin/pkg/ids"
	"github.com/iRavenIO/odin/pkg/install"
	"github.com/iRavenIO/odin/pkg/product"
	"github.com/iRavenIO/odin/pkg/queue"
)

// natsServer is the release that charts/stores of asgard installs. The stack's own has one account for all, and the tests may
// not change it, so this one is a program of the test.
const natsServer = "github.com/nats-io/nats-server/v2@v2.12.15"

// every names each product that has a stream or an event: those of ODIN_PRODUCTS, and those that a switch turns on.
var every = product.Names(func(p product.Product) bool { return !p.Front })

// accounts starts a server with an account for each name, each with room for one installation and no more, and
// gives the addresses.
func accounts(t *testing.T, room int64, names ...string) map[string]string {
	t.Helper()
	dir := t.TempDir()
	program := filepath.Join(dir, "nats-server")
	// The module is not in go.mod, because only this test runs it. One that was fetched before needs no network.
	out, err := exec.Command("go", "mod", "download", "-json", natsServer).Output()
	require.NoError(t, err, string(out))
	var module struct{ Dir string }
	require.NoError(t, json.Unmarshal(out, &module))
	build := exec.Command("go", "build", "-C", module.Dir, "-o", program, ".")
	build.Env = append(os.Environ(), "GOWORK=off", "GOFLAGS=-mod=readonly")
	out, err = build.CombinedOutput()
	require.NoError(t, err, string(out))
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	address := l.Addr().String()
	require.NoError(t, l.Close())

	urls, conf := map[string]string{}, &strings.Builder{}
	_, _ = fmt.Fprintf(conf, "listen: %q\njetstream { store_dir: %q, max_file_store: %d }\naccounts {\n", address,
		filepath.Join(dir, "data"), int64(len(names))*room)
	for _, n := range names {
		password := ids.New("tst")
		_, _ = fmt.Fprintf(conf, "  %s { jetstream { max_file: %d }, users: [{user: %s, password: %s}] }\n", n, room, n, password)
		urls[n] = "nats://" + n + ":" + password + "@" + address
	}
	conf.WriteString("}\n")
	file := filepath.Join(dir, "nats.conf")
	require.NoError(t, os.WriteFile(file, []byte(conf.String()), 0o600))
	server := exec.Command(program, "-c", file)
	require.NoError(t, server.Start())
	t.Cleanup(func() { _ = server.Process.Kill(); _ = server.Wait() })
	require.Eventually(t, func() bool {
		c, err := net.Dial("tcp", address)
		if err == nil {
			_ = c.Close()
		}
		return err == nil
	}, 30*time.Second, 50*time.Millisecond)
	return urls
}

// The bounds of a small installation fit into the room of one, and those of a full one do not.
func TestSmallInstallation_FitsItsRoom(t *testing.T) {
	const room = 1783627776
	ctx := t.Context()
	open := func(url string) (*queue.Conn, jetstream.JetStream) {
		q, err := queue.Open(url, ids.New("tnt"))
		require.NoError(t, err)
		t.Cleanup(q.Close)
		nc, err := nats.Connect(url)
		require.NoError(t, err)
		t.Cleanup(nc.Close)
		js, err := jetstream.New(nc)
		require.NoError(t, err)
		return q, js
	}
	urls := accounts(t, room, "north", "south")
	t.Setenv(queue.SizeVariable, "small")
	north, js := open(urls["north"])
	require.NoError(t, north.EnsureStreams(ctx, every...))
	require.NoError(t, north.EnsureStreams(ctx, every...), "a second migration")
	small, err := queue.Sized("small")
	require.NoError(t, err)
	bounds := func(js jetstream.JetStream, want []queue.Stream) {
		for _, w := range want {
			have, err := js.Stream(ctx, w.Name)
			require.NoError(t, err)
			require.Equal(t, w.MaxBytes, have.CachedInfo().Config.MaxBytes, w.Name)
			require.Equal(t, w.Kept, have.CachedInfo().Config.MaxAge, w.Name)
		}
	}
	bounds(js, small)
	t.Setenv(queue.SizeVariable, "full")
	south, _ := open(urls["south"])
	require.Error(t, south.EnsureStreams(ctx, every...))

	// An installation that is there becomes small.
	q, js := open(accounts(t, queue.RoomNeeded(), "west")["west"])
	require.NoError(t, q.EnsureStreams(ctx, every...))
	t.Setenv(queue.SizeVariable, "small")
	require.NoError(t, q.EnsureStreams(ctx, every...))
	bounds(js, small)
}

// An account that was sized before Sleipnir came holds the streams of an installation without a list, and there is no new
// one among them.
func TestStreamThatWaitsForItsName_NeedsNoRoomBefore(t *testing.T) {
	const room = 1712324608
	t.Setenv(queue.SizeVariable, "small")
	url, ctx := accounts(t, room, "north")["north"], t.Context()
	q, err := queue.Open(url, ids.New("tnt"))
	require.NoError(t, err)
	t.Cleanup(q.Close)
	require.NoError(t, q.EnsureStreams(ctx))
	require.NoError(t, q.EnsureStreams(ctx), "a second migration")
	require.ErrorContains(t, q.EnsureStreams(ctx, install.Products...), "SLEIPNIR")
}

// Two installations on one server: the credentials in the address choose the account, and nothing else is needed.
func TestTwoInstallations_OneServer(t *testing.T) {
	urls, ctx := accounts(t, queue.RoomNeeded(), "north", "south"), t.Context()
	// The same tenant in both, so that only the account keeps them apart.
	tenant := ids.New("tnt")
	open := func(name string) (*queue.Conn, jetstream.JetStream, *nats.Conn) {
		q, err := queue.Open(urls[name], tenant)
		require.NoError(t, err)
		t.Cleanup(q.Close)
		nc, err := nats.Connect(urls[name])
		require.NoError(t, err)
		t.Cleanup(nc.Close)
		js, err := jetstream.New(nc)
		require.NoError(t, err)
		return q, js, nc
	}
	north, northJS, _ := open("north")
	south, southJS, southNC := open("south")
	require.NoError(t, north.EnsureStreams(ctx, every...), "an account of RoomNeeded holds them all")
	require.NoError(t, south.EnsureStreams(ctx, every...))
	// The account is full now, but for the locks. A stream that has other settings is still brought back to its own.
	events, err := northJS.Stream(ctx, "EVENTS")
	require.NoError(t, err)
	other := events.CachedInfo().Config
	require.Equal(t, 1, other.Replicas)
	kept := other.MaxAge
	other.MaxAge = time.Hour
	_, err = northJS.UpdateStream(ctx, other)
	require.NoError(t, err)
	require.NoError(t, north.EnsureStreams(ctx, every...), "there is room for one copy of the locks")
	events, err = northJS.Stream(ctx, "EVENTS")
	require.NoError(t, err)
	require.Equal(t, kept, events.CachedInfo().Config.MaxAge)
	held := func(js jetstream.JetStream, stream string) uint64 {
		s, err := js.Stream(ctx, stream)
		require.NoError(t, err)
		return s.CachedInfo().State.Msgs
	}

	heard, err := southNC.SubscribeSync(">")
	require.NoError(t, err)
	require.NoError(t, southNC.Flush())
	const event, command = "odin.odin.install.state", "odin.cmd.mail.send"
	require.NoError(t, north.Publish(ctx, event, queue.Actor{}, nil))
	require.NoError(t, north.RoundTrip(ctx))
	require.EqualValues(t, 1, held(northJS, "EVENTS"))
	require.Zero(t, held(southJS, "EVENTS"))
	// What the server had for this connection is here once a round trip to it has ended.
	require.NoError(t, southNC.Flush())
	n, _, err := heard.Pending()
	require.NoError(t, err)
	for range n {
		m, err := heard.NextMsg(time.Second)
		require.NoError(t, err)
		// Its own questions about its streams are heard too, and nothing else.
		own := strings.HasPrefix(m.Subject, "$JS.") || strings.HasPrefix(m.Subject, "_INBOX.")
		require.True(t, own, "a message of the other account was heard: %s", m.Subject)
	}

	// The stream of mails of one account is full; the other's takes its mail.
	big := map[string]string{"x": strings.Repeat("x", 900<<10)}
	for sent := 0; ; sent++ {
		require.Less(t, sent, 100, "the stream takes more than its bound")
		if err = north.Publish(ctx, command, queue.Actor{}, big); err != nil {
			break
		}
	}
	require.NoError(t, south.Publish(ctx, command, queue.Actor{}, big))
	require.EqualValues(t, 1, held(southJS, "MAIL"))
	// The locks have not been needed, so their megabyte is still free.
	_, err = northJS.CreateStream(ctx, jetstream.StreamConfig{Name: "MORE", Subjects: []string{"more"}, MaxBytes: 2 << 20})
	require.Error(t, err, "the account has no room left")

	_, err = queue.Open(strings.Replace(urls["south"], "south:", "north:", 1), tenant)
	require.Error(t, err, "the password of one opens the other's account")
}

func TestVor_AFullStreamRefusesWhileEventsAreKept(t *testing.T) {
	url, ctx := accounts(t, queue.RoomNeeded(), "north")["north"], t.Context()
	q, err := queue.Open(url, ids.New("tnt"))
	require.NoError(t, err)
	t.Cleanup(q.Close)
	nc, err := nats.Connect(url)
	require.NoError(t, err)
	t.Cleanup(nc.Close)
	js, err := jetstream.New(nc)
	require.NoError(t, err)
	require.NoError(t, q.EnsureStreams(ctx, every...))
	state := func(stream string) jetstream.StreamState {
		t.Helper()
		s, err := js.Stream(ctx, stream)
		require.NoError(t, err)
		return s.CachedInfo().State
	}

	big := map[string]string{"x": strings.Repeat("x", 900<<10)}
	sent := 0
	for ; ; sent++ {
		require.Less(t, sent, 100, "the stream takes more than its bound")
		if err = q.Publish(ctx, "odin.cmd.vor.index", queue.Actor{}, big); err != nil {
			break
		}
	}
	require.Positive(t, sent)
	require.EqualValues(t, sent, state("VOR").Msgs)
	require.EqualValues(t, 1, state("VOR").FirstSeq, "the old messages stay")

	require.NoError(t, q.Publish(ctx, "odin.vor.sender.enrolled", queue.Actor{}, nil))
	events, err := js.Stream(ctx, "EVENTS")
	require.NoError(t, err)
	_, err = events.GetLastMsgForSubject(ctx, "odin.vor.sender.enrolled")
	require.NoError(t, err)
	require.Error(t, q.Publish(ctx, "odin.cmd.vor.index", queue.Actor{}, big), "it is still full")
}
