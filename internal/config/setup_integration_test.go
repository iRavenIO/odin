//go:build integration

package config_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	odin "github.com/iRavenIO/odin"
	"github.com/iRavenIO/odin/internal/config"
	"github.com/iRavenIO/odin/internal/domain"
	"github.com/iRavenIO/odin/internal/publish"
	"github.com/iRavenIO/odin/pkg/authz"
	"github.com/iRavenIO/odin/pkg/clock"
	"github.com/iRavenIO/odin/pkg/httpx"
	"github.com/iRavenIO/odin/pkg/install"
	"github.com/iRavenIO/odin/pkg/testkit"
)

// TestSetup_FromTheFileToInstalled: a run that fails on a resource leaves an installation that the next run
// finishes, one after that changes nothing, and no secret is seen anywhere. Heimdall is a stand-in that checks the
// setup code as Heimdall does.
func TestSetup_FromTheFileToInstalled(t *testing.T) {
	ctx, o := context.Background(), newOutside(t)
	keepInstall(t, o.rig)
	keep(t, o.cache, publish.InstallKey)
	o.keepProduct(t, "saga")
	require.NoError(t, o.svc.Declare(ctx, odin.Declaration()))

	const password, apiToken = "a password of the owner", "the-token-of-a-product"
	sent := testkit.Queue(o.env.Tenant, testkit.Clock(time.Now()))
	printed, out := &bytes.Buffer{}, &bytes.Buffer{}
	o.svc.Queue, o.svc.Out = sent, printed

	mux := http.NewServeMux()
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	mux.Handle("/", config.Routes(authz.Deps{Limits: httpx.Limits{Product: o.env.Tenant, Cache: o.cache, Clock: clock.System{}, Proxies: 1},
		BaseURL: server.URL, InstallState: func(context.Context) (string, error) { return install.Fresh, nil },
		Verifier: o.issuer.Verifier()}, o.svc).Public())
	var calls atomic.Int32
	reader := install.NewReader(o.cache, clock.System{})
	mux.HandleFunc("GET /heimdall/.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"issuer":"`+server.URL+`/heimdall"}`)
	})
	mux.HandleFunc("POST /heimdall/v1/install/first-owner", func(w http.ResponseWriter, r *http.Request) {
		// Heimdall may start later than this command.
		if calls.Add(1) == 1 {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		var in map[string]string
		if json.NewDecoder(r.Body).Decode(&in) != nil || in["password"] != password || in["email"] != "owner@example.org" ||
			r.Header.Get("Origin") != server.URL || !reader.CheckSetupCode(r.Context(), in["setup_code"]) {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		w.WriteHeader(http.StatusCreated)
		m := member(t, o.env.Tenant, "owner")
		time.AfterFunc(300*time.Millisecond, func() { _ = o.svc.HandleMember(context.Background(), m) })
	})

	// The command has a service of its own, beside that of the running one.
	command := func() *config.Service {
		return &config.Service{Store: o.store, Publisher: o.pub, Cache: o.cache, Queue: sent, Tests: o.svc.Tests,
			BaseURL: server.URL, Out: out, SetupWait: 20 * time.Second}
	}
	dir := t.TempDir()
	secret := func(name, text string) map[string]any {
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(text+"\n"), 0o600))
		return map[string]any{"file": name}
	}
	objects := o.storeFields()
	objects["secret_key"] = secret("object-store", o.env.Var("DEV_OBJECT_STORE_SECRET_KEY"))
	plan := map[string]any{
		"owner":                    map[string]any{"email": "owner@example.org", "display_name": "The Owner", "password": secret("owner", password)},
		"key_service_warning_read": true,
		"resources": map[string]any{"object_store": objects, "mail": o.mailFields(t),
			"trace_store": map[string]any{"endpoint": o.env.Var("DEV_TRACE_STORE_NATIVE"), "user": o.env.Var("DEV_TRACE_STORE_USER"),
				"password": secret("trace-store", "a-wrong-one"), "secure": false}},
		"settings": map[string]any{"odin.brand.name": "North", "saga.capture": "facts", token: secret("token", apiToken),
			// One of the two must be on: the order of the writes must not matter.
			first: true, second: false},
	}
	run := func() error {
		require.NoError(t, os.WriteFile(filepath.Join(dir, "setup.json"), []byte(object(plan)), 0o600))
		p, err := config.LoadPlan(filepath.Join(dir, "setup.json"))
		require.NoError(t, err)
		return command().Setup(ctx, p)
	}
	state := func() string {
		row, _, err := o.store.Installation(ctx)
		require.NoError(t, err)
		return row.State
	}
	require.NoError(t, o.svc.Begin(ctx))

	// A fault of the file is told before anything is made.
	settings := plan["settings"].(map[string]any)
	for name, wrong := range map[string]any{token: "a-secret-in-the-file", "odin.brand.color": "a-wrong-color", "huginn.test.unknown": 1, first: false,
		"odin.forseti.enabled": true, "odin.brokkr.enabled": true, "odin.bifrost.enabled": true, "odin.dagr.enabled": true,
		"odin.mimir.enabled": true} {
		was, had := settings[name]
		settings[name] = wrong
		err := run()
		require.Error(t, err, name)
		testkit.AssertNoSecrets(t, []byte(err.Error()), "a-secret-in-the-file", "a-wrong-color")
		if delete(settings, name); had {
			settings[name] = was
		}
	}
	require.Zero(t, calls.Load())
	require.Equal(t, install.Fresh, state())

	failed := run()
	require.ErrorContains(t, failed, "trace_store")
	require.Equal(t, install.Setup, state())
	require.EqualValues(t, 2, calls.Load())

	secret("trace-store", o.env.Var("DEV_TRACE_STORE_PASSWORD"))
	declared := time.AfterFunc(1500*time.Millisecond, func() {
		_ = o.svc.Declare(context.Background(), domain.Declaration{Product: "saga", Release: "1.0.0",
			Settings: []domain.Def{def("saga.capture", "text", `""`)}})
	})
	defer declared.Stop()
	require.NoError(t, run())
	require.Equal(t, install.Installed, state())
	require.EqualValues(t, 2, calls.Load(), "the owner is made once")
	st, err := reader.State(ctx)
	require.NoError(t, err)
	require.Equal(t, install.Installed, st.State)

	rows := o.rows(t)
	require.Equal(t, `"North"`, rows["odin.brand.name"].Value)
	require.Equal(t, "odin-setup", rows["saga.capture"].UpdatedBy)
	held, err := o.pub.OpenSecret(ctx, token, rows[token].Value)
	require.NoError(t, err)
	require.True(t, string(held) == apiToken, "the secret is another one")

	events := len(sent.Sent(""))
	require.NoError(t, os.Remove(filepath.Join(dir, "owner")))
	settings["odin.brand.name"] = "Another"
	require.NoError(t, run())
	require.Equal(t, rows, o.rows(t), "a run on an installed system writes nothing")
	require.Len(t, sent.Sent(""), events)
	require.EqualValues(t, 2, calls.Load())

	news, err := json.Marshal(sent.Sent(""))
	require.NoError(t, err)
	stored, err := json.Marshal(rows)
	require.NoError(t, err)
	seen := bytes.Join([][]byte{out.Bytes(), o.log.Bytes(), news, stored, []byte(failed.Error())}, []byte("\n"))
	testkit.AssertNoSecrets(t, seen, password, apiToken, "a-wrong-one", o.env.Var("DEV_TRACE_STORE_PASSWORD"),
		o.env.Var("DEV_OBJECT_STORE_SECRET_KEY"))
	require.NotContains(t, out.String(), "owner@example.org")
	require.NotRegexp(t, `[2-9A-Z]{4}-[2-9A-Z]{4}-`, out.String(), "the setup code of the command is seen by nobody")
}
