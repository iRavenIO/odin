//go:build release

package upgrade_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/iRavenIO/odin/internal/config"
	"github.com/iRavenIO/odin/pkg/cache"
	"github.com/iRavenIO/odin/pkg/clock"
	"github.com/iRavenIO/odin/pkg/ids"
	"github.com/iRavenIO/odin/pkg/rq"
	"github.com/iRavenIO/odin/pkg/testkit"
	"github.com/iRavenIO/odin/pkg/version"
)

const (
	brand    = "/odin/v1/settings/odin.brand.name"
	document = "/odin/v1/documents/check.rules"
	hooks    = "/odin/v1/webhooks"
	hookURL  = "https://example.org/odin"
	patience = 2 * time.Minute
)

// site is an installation of Odin alone. Heimdall is not there: testkit signs the owner's tokens, and the state
// "installed" is written into the database, since the steps of the installer need an owner.
type site struct {
	t        *testing.T
	stack    *testkit.Env
	db       *rq.DB
	old, new string // the two programs
	env      []string
	issuer   *testkit.Issuer
	owner    string
	client   *http.Client
	webhook  string // what the old release made, as its list shows it
}

// copyOf is one running copy of a service.
type copyOf struct {
	name, public, internal string
	cmd                    *exec.Cmd
	log                    string
	exited                 chan struct{}
	ended                  error
}

func address(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer func() { _ = l.Close() }()
	return l.Addr().String()
}

func newSite(t *testing.T) *site {
	t.Helper()
	s := &site{t: t, stack: testkit.Stack(t), owner: ids.New("usr"), client: &http.Client{Timeout: 20 * time.Second}}
	s.issuer = testkit.NewIssuer(t, s.stack.Cache(), clock.System{})
	s.issuer.Tenant = s.stack.Tenant
	for name, program := range map[string]*string{"ODIN_TEST_OLD": &s.old, "ODIN_TEST_NEW": &s.new} {
		*program = os.Getenv(name)
		require.NotEmpty(t, *program, "%s names the program of a release", name)
	}
	s.db = s.stack.DB()
	require.Empty(t, s.tables(), "this test needs a stack without tables")

	dir := t.TempDir()
	file := func(name string, v any) string {
		b, err := json.Marshal(v)
		require.NoError(t, err)
		path := filepath.Join(dir, name)
		require.NoError(t, os.WriteFile(path, b, 0o600))
		return path
	}
	store := map[string]any{}
	for field, name := range map[string]string{"endpoint": "ENDPOINT", "region": "REGION", "bucket": "BUCKET",
		"access_key": "ACCESS_KEY", "secret_key": "SECRET_KEY"} {
		store["odin.resource.object_store."+field] = s.stack.Var("DEV_OBJECT_STORE_" + name)
	}
	s.env = append(os.Environ(), "ODIN_BASE_URL="+s.issuer.Base, "ODIN_TENANT_ID="+s.stack.Tenant, "ODIN_NAME="+s.stack.Name().String(),
		"ODIN_KEYSERVICE_TOKEN_FILE="+s.stack.KeyServiceTokenFile(), "ODIN_LOCKED_SETTINGS_FILE="+file("locked.json", store),
		"ODIN_DOCUMENTS_FILE="+file("documents.json", []map[string]string{{"name": "check.rules", "label": "Rules"}}))
	for _, name := range []string{"ODIN_ODIN_DB_URL", "ODIN_CACHE_URL", "ODIN_QUEUE_URL", "ODIN_KEYSERVICE_URL"} {
		s.env = append(s.env, name+"="+s.stack.Var(name))
	}
	return s
}

func (s *site) tables() (names []string) {
	s.t.Helper()
	rows, err := s.db.Query(s.t.Context(), rq.Strong, rq.Stmt{SQL: "SELECT name FROM sqlite_master WHERE type = 'table' AND name LIKE 'odin\\_%' ESCAPE '\\'"})
	require.NoError(s.t, err)
	for rows.Next() {
		var name string
		require.NoError(s.t, rows.Scan(&name))
		names = append(names, name)
	}
	return names
}

func (s *site) count(sql string) (n int) {
	s.t.Helper()
	require.NoError(s.t, s.db.QueryOne(s.t.Context(), rq.Strong, rq.Stmt{SQL: sql}, &n))
	return n
}

// run runs a command of a program to its end.
func (s *site) run(program string, args ...string) (string, error) {
	s.t.Helper()
	ctx, stop := context.WithTimeout(s.t.Context(), 5*time.Minute)
	defer stop()
	cmd := exec.CommandContext(ctx, program, args...)
	cmd.Env = s.env
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func (s *site) must(program string, args ...string) string {
	s.t.Helper()
	out, err := s.run(program, args...)
	require.NoError(s.t, err, "%v\n%s", args, out)
	s.t.Logf("%s %s\n%s", filepath.Base(program), strings.Join(args, " "), out)
	return out
}

func (s *site) begin(program, service string) *copyOf {
	s.t.Helper()
	c := &copyOf{name: filepath.Base(program) + " " + service, public: address(s.t), internal: address(s.t), exited: make(chan struct{})}
	log, err := os.CreateTemp(s.t.TempDir(), "log")
	require.NoError(s.t, err)
	c.log = log.Name()
	c.cmd = exec.Command(program, service)
	c.cmd.Env = append(append([]string{}, s.env...), "ODIN_HTTP_ADDR="+c.public, "ODIN_INTERNAL_ADDR="+c.internal)
	c.cmd.Stdout, c.cmd.Stderr = log, log
	require.NoError(s.t, c.cmd.Start())
	require.NoError(s.t, log.Close())
	go func() { c.ended = c.cmd.Wait(); close(c.exited) }()
	s.t.Cleanup(func() {
		_ = c.cmd.Process.Kill()
		<-c.exited
		if s.t.Failed() {
			s.t.Logf("--- %s\n%s", c.name, c.said())
		}
	})
	return c
}

func (c *copyOf) said() string {
	b, _ := os.ReadFile(c.log)
	lines := strings.Split(string(b), "\n")
	return strings.Join(lines[max(0, len(lines)-60):], "\n")
}

func (s *site) isReady(c *copyOf) bool {
	res, err := s.client.Get("http://" + c.internal + "/readyz")
	if err != nil {
		return false
	}
	_ = res.Body.Close()
	return res.StatusCode == http.StatusOK
}

func (s *site) start(program, service string) *copyOf {
	s.t.Helper()
	c := s.begin(program, service)
	for end := time.Now().Add(patience); !s.isReady(c); time.Sleep(100 * time.Millisecond) {
		select {
		case <-c.exited:
			s.t.Fatalf("%s ended: %v", c.name, c.ended)
		default:
		}
		if time.Now().After(end) {
			s.t.Fatalf("%s is not ready", c.name)
		}
	}
	return c
}

func (s *site) stop(copies ...*copyOf) {
	s.t.Helper()
	for _, c := range copies {
		require.NoError(s.t, c.cmd.Process.Signal(syscall.SIGTERM))
		select {
		case <-c.exited:
			require.NoError(s.t, c.ended, c.name)
		case <-time.After(patience):
			s.t.Fatalf("%s does not end", c.name)
		}
	}
}

// services starts one copy of each service of Odin.
func (s *site) services(program string) (settings, events *copyOf, all []*copyOf) {
	s.t.Helper()
	settings, events = s.start(program, "config"), s.start(program, "events")
	return settings, events, []*copyOf{settings, events, s.start(program, "mail")}
}

func (s *site) call(c *copyOf, method, path, body string, headers ...string) (int, []byte) {
	s.t.Helper()
	req, err := http.NewRequestWithContext(s.t.Context(), method, "http://"+c.public+path, strings.NewReader(body))
	require.NoError(s.t, err)
	req.Header.Set("Authorization", "Bearer "+s.issuer.Token(s.t, map[string]any{"sub": s.owner, "role": "owner"}))
	req.Header.Set("Content-Type", "application/json")
	for i := 0; i < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	res, err := s.client.Do(req)
	require.NoError(s.t, err)
	defer func() { _ = res.Body.Close() }()
	b, err := io.ReadAll(res.Body)
	require.NoError(s.t, err)
	return res.StatusCode, b
}

// name reads the name of the installation, and names writes it.
func (s *site) name(c *copyOf) (value string, at int64) {
	s.t.Helper()
	status, b := s.call(c, "GET", brand, "")
	require.Equal(s.t, 200, status, "%s", b)
	var a struct {
		Value   string `json:"value"`
		Version int64  `json:"version"`
	}
	require.NoError(s.t, json.Unmarshal(b, &a))
	return a.Value, a.Version
}

func (s *site) names(c *copyOf, value string) {
	s.t.Helper()
	_, at := s.name(c)
	status, b := s.call(c, "PUT", brand, fmt.Sprintf(`{"value":%q,"if_version":%d}`, value, at))
	require.Equal(s.t, 200, status, "%s", b)
	now, after := s.name(c)
	require.Equal(s.t, value, now)
	require.Greater(s.t, after, at)
}

// holds checks what the old release saved before the upgrade.
func (s *site) holds(settings, events *copyOf) {
	s.t.Helper()
	status, b := s.call(settings, "GET", document+"/versions/1", "")
	require.Equal(s.t, 200, status, "%s", b)
	require.Equal(s.t, "# Rules", string(b))
	status, b = s.call(events, "GET", hooks, "")
	require.Equal(s.t, 200, status, "%s", b)
	require.Equal(s.t, s.webhook, s.hook(b))
}

// hook is the id and the version of the only webhook.
func (s *site) hook(list []byte) string {
	s.t.Helper()
	var a struct {
		Webhooks []struct {
			ID      string `json:"id"`
			Version int64  `json:"version"`
		} `json:"webhooks"`
	}
	require.NoError(s.t, json.Unmarshal(list, &a))
	require.Len(s.t, a.Webhooks, 1)
	require.NotEmpty(s.t, a.Webhooks[0].ID)
	return fmt.Sprintf("%s at %d", a.Webhooks[0].ID, a.Webhooks[0].Version)
}

// stay looks for longer than a copy repeats its last answer of /readyz.
func (s *site) stay(copies ...*copyOf) {
	s.t.Helper()
	for end := time.Now().Add(12 * time.Second); time.Now().Before(end); time.Sleep(500 * time.Millisecond) {
		for _, c := range copies {
			require.True(s.t, s.isReady(c), c.name)
		}
	}
}

// told counts the events in the queue that tell of a version of the setting. They have no text of a setting.
func (s *site) told(version int64) (n int) {
	s.t.Helper()
	nc, err := nats.Connect(s.stack.Var("ODIN_QUEUE_URL"))
	require.NoError(s.t, err)
	defer nc.Close()
	js, err := jetstream.New(nc)
	require.NoError(s.t, err)
	c, err := js.OrderedConsumer(s.t.Context(), "EVENTS", jetstream.OrderedConsumerConfig{FilterSubjects: []string{config.Changed}})
	require.NoError(s.t, err)
	for {
		batch, err := c.FetchNoWait(100)
		require.NoError(s.t, err)
		got := 0
		for m := range batch.Messages() {
			got++
			var of struct {
				Data struct {
					Name    string
					Version int64
				}
			}
			require.NoError(s.t, json.Unmarshal(m.Data(), &of))
			if strings.HasSuffix(brand, "/"+of.Data.Name) && of.Data.Version == version {
				n++
			}
		}
		require.NoError(s.t, batch.Error())
		if got == 0 {
			return n
		}
	}
}

func releaseOf(t *testing.T, s *site, program string) string {
	t.Helper()
	out := strings.TrimSpace(s.must(program, "version"))
	_, err := version.Parse(out)
	require.NoError(t, err)
	return out
}

// The way of an installation from the release before to this one, and back from the backup.
func TestRelease_ThereAndBack(t *testing.T) {
	s := newSite(t)
	ctx := t.Context()
	from, to := releaseOf(t, s, s.old), releaseOf(t, s, s.new)
	t.Logf("from %s to %s", from, to)

	// 1. The old release, with something saved.
	s.must(s.old, "migrate")
	first := s.start(s.old, "config")
	s.stop(first)
	res, err := s.db.Exec(ctx, rq.Stmt{SQL: "UPDATE odin_install SET state = 'installed', installed_at = 1, setup_code_hash = NULL, " +
		"setup_code_used_at = 1 WHERE id = 1 AND version = ?", Args: []any{from}})
	require.NoError(t, err)
	require.EqualValues(t, 1, res[0].RowsAffected, "the row names the old release")
	oldSettings, oldEvents, oldAll := s.services(s.old)
	s.names(oldSettings, "Before")
	status, b := s.call(oldSettings, "PUT", document, "# Rules", "If-Match", `"0"`, "Content-Type", "text/markdown")
	require.Less(t, status, 300, "%s", b)
	// Nothing here sends such an event, so the address is never called.
	status, b = s.call(oldEvents, "POST", hooks, `{"url":"`+hookURL+`","types":["muninn."]}`)
	require.Less(t, status, 300, "%s", b)
	status, b = s.call(oldEvents, "GET", hooks, "")
	require.Equal(t, 200, status, "%s", b)
	s.webhook = s.hook(b)
	s.holds(oldSettings, oldEvents)
	_, saved := s.name(oldSettings)
	before := s.tables()

	// 2. The new program brings no table before expand. A release without a new file of Odin has nothing to refuse.
	out, err := s.run(s.new, "migrate")
	if version.Released[version.Minor(from)]["odin"] == version.Released[version.Minor(to)]["odin"] {
		require.NoError(t, err, "%s", out)
	} else {
		require.Error(t, err)
		require.Contains(t, out, "has not begun")
	}
	require.Equal(t, before, s.tables())
	s.stay(oldAll...)

	// 3. A backup, of which the way back is made below.
	require.Contains(t, s.must(s.new, "upgrade", "check"), "can follow")
	s.must(s.new, "upgrade", "backup")
	objects, err := s.stack.Blob("odin").List(ctx, "backup/", "")
	require.NoError(t, err)
	require.Len(t, objects, 1)
	require.Contains(t, objects[0].Key, from+"-to-"+to)

	// 4. Expand and the tables, while the old copies run.
	s.must(s.new, "upgrade", "expand")
	s.must(s.new, "migrate")
	s.stay(oldAll...)
	s.names(oldSettings, "Between")
	_, between := s.name(oldSettings)

	// 5. The new copies take their place.
	newSettings, newEvents, newAll := s.services(s.new)
	s.stop(oldAll...)
	s.must(s.new, "upgrade", "wait")
	s.must(s.new, "upgrade", "finish")
	value, at := s.name(newSettings)
	require.Equal(t, "Between", value)
	require.Equal(t, between, at)
	s.holds(newSettings, newEvents)
	require.Equal(t, 1, s.count("SELECT COUNT(*) FROM odin_install WHERE version = '"+to+"' AND COALESCE(upgrading_to, '') = ''"))

	// 6. A write stands while the queue is away, and is told once when it is back.
	s.stack.Stop("nats")
	s.names(newSettings, "Without a queue")
	require.Positive(t, s.count("SELECT COUNT(*) FROM odin_event_out"))
	s.stack.Start("nats")
	require.Eventually(t, func() bool { return s.count("SELECT COUNT(*) FROM odin_event_out") == 0 }, patience, 500*time.Millisecond)
	_, at = s.name(newSettings)
	require.Equal(t, 1, s.told(at))

	// 7. Back: the database of the backup, and the old release.
	s.stop(newAll...)
	s.load(objects[0].Key)
	refused := s.begin(s.old, "config")
	select {
	case <-refused.exited:
		var exit *exec.ExitError
		require.True(t, errors.As(refused.ended, &exit))
		require.Equal(t, version.ExitRefused, exit.ExitCode(), "the cache still names the new release")
	case <-time.After(patience):
		t.Fatal("the old release starts beside a cache of the new one")
	}
	// The operator takes out this one entry. All others stay, as they do there.
	require.NoError(t, s.stack.Cache().Del(ctx, cache.Key("odin", "install")))
	oldSettings, oldEvents, _ = s.services(s.old)
	value, at = s.name(oldSettings)
	require.Equal(t, "Before", value)
	require.Equal(t, saved, at)
	s.holds(oldSettings, oldEvents)
	require.ElementsMatch(t, before, s.tables())
	s.names(oldSettings, "After the way back")
}

// load puts a backup in the place of the database. The stack has three nodes and no keeper. The backup goes to the first
// node, which passes it to the one that leads. Where the chart's keeper of the database runs, the way back is the
// chart's own.
func (s *site) load(key string) {
	s.t.Helper()
	r, err := s.stack.Blob("odin").Get(s.t.Context(), key)
	require.NoError(s.t, err)
	defer func() { _ = r.Close() }()
	b, err := io.ReadAll(r)
	require.NoError(s.t, err)
	node, _, _ := strings.Cut(s.stack.Var("ODIN_ODIN_DB_URL"), ",")
	res, err := s.client.Post(node+"/db/load", "application/octet-stream", bytes.NewReader(b))
	require.NoError(s.t, err)
	defer func() { _ = res.Body.Close() }()
	said, err := io.ReadAll(res.Body)
	require.NoError(s.t, err)
	require.Equal(s.t, 200, res.StatusCode, "%s", said)
	require.NotContains(s.t, string(said), "error")
}
