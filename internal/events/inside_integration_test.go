//go:build integration

package events

import (
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// inside is a server on a private address of this machine: what stands in the installation's own network. A call
// to it takes one second of the test's clock.
func (r *hookRig) inside() (address string, calls *atomic.Int64) {
	r.t.Helper()
	all, err := net.InterfaceAddrs()
	require.NoError(r.t, err)
	var ip string
	for _, a := range all {
		if n, ok := a.(*net.IPNet); ok && n.IP.To4() != nil && n.IP.IsPrivate() {
			ip = n.IP.String()
			break
		}
	}
	require.NotEmpty(r.t, ip, "this test needs a private IPv4 address on the machine")
	l, err := net.Listen("tcp", ip+":0")
	require.NoError(r.t, err)
	calls = &atomic.Int64{}
	s := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		_, _ = io.ReadAll(req.Body)
		calls.Add(1)
		r.clock.Add(time.Second)
	}))
	require.NoError(r.t, s.Listener.Close())
	s.Listener = l
	s.Start()
	r.t.Cleanup(s.Close)
	return s.URL, calls
}

type hookAnswer struct {
	ID            string `json:"id"`
	Version       int64  `json:"version"`
	MayReachInner *bool  `json:"may_reach_inside"`
	Status        int    `json:"status"`
	DurationMS    int64  `json:"duration_ms"`
}

// ask calls a route and gives the status and what was answered.
func (r *hookRig) ask(method, pattern, id, token string, body any) (int, hookAnswer) {
	r.t.Helper()
	text := ""
	if body != nil {
		b, err := json.Marshal(body)
		require.NoError(r.t, err)
		text = string(b)
	}
	status, b := r.request(method, pattern, id, token, text)
	var out hookAnswer
	if status < 300 && len(b) > 0 {
		require.NoError(r.t, json.Unmarshal(b, &out))
	}
	return status, out
}

const (
	hooksPath = "/odin/v1/webhooks"
	hookPath  = "/odin/v1/webhooks/{id}"
	testPath  = "/odin/v1/webhooks/{id}/test"
)

func subscribe(address string) map[string]any {
	return map[string]any{"url": address, "types": []string{"heimdall."}}
}

// guarded makes the rig judge and call addresses as the program does.
func guarded(t *testing.T) *hookRig {
	r := newHooks(t)
	r.hooks.Check, r.hooks.Client = nil, nil
	return r
}

func TestInside_OnlyAnAdminWritesAnInsideAddress(t *testing.T) {
	r := guarded(t)
	address, _ := r.inside()
	dev, admin := r.token("developer", ""), r.token("admin", "")

	status, _ := r.ask("POST", hooksPath, "", dev, subscribe(address))
	require.Equal(t, 400, status, "a developer wrote an inside address")
	status, _ = r.ask("POST", hooksPath, "", r.issuer.Key(t, "odin.webhooks.write"), subscribe(address))
	require.Equal(t, 400, status, "a key without the right wrote an inside address")

	for _, who := range []string{admin, r.token("owner", ""), r.issuer.Key(t, "odin.webhooks.write", "odin.settings.write")} {
		status, made := r.ask("POST", hooksPath, "", who, subscribe(address))
		require.Equal(t, 201, status)
		require.NotNil(t, made.MayReachInner)
		require.True(t, *made.MayReachInner)
	}
	// With the setting off, nobody.
	r.hooks.Settings = allow(false)
	status, _ = r.ask("POST", hooksPath, "", admin, subscribe(address))
	require.Equal(t, 400, status)
}

func TestInside_ChangesByADeveloper(t *testing.T) {
	r := guarded(t)
	address, calls := r.inside()
	dev, admin := r.token("developer", ""), r.token("admin", "")
	_, made := r.ask("POST", hooksPath, "", admin, subscribe(address))
	require.NotEmpty(t, made.ID)
	change := func(who string, body map[string]any) (int, hookAnswer) {
		t.Helper()
		body["version"] = r.read(made.ID).Version
		return r.ask("PATCH", hookPath, made.ID, who, body)
	}
	may := func(want bool, got hookAnswer) {
		t.Helper()
		require.NotNil(t, got.MayReachInner)
		require.Equal(t, want, *got.MayReachInner)
	}

	// Other fields, and the address it already has, leave the permission as it is.
	for _, body := range []map[string]any{{"types": []string{"odin."}}, {"enabled": false}, {"enabled": true}, {"url": address}} {
		status, got := change(dev, body)
		require.Equal(t, 200, status, "%v", body)
		may(true, got)
	}
	// A test by a developer tells the status and nothing else; by an admin also how long it took.
	status, got := r.ask("POST", testPath, made.ID, dev, nil)
	require.Equal(t, 200, status)
	require.Equal(t, hookAnswer{Status: 200}, got)
	_, got = r.ask("POST", testPath, made.ID, admin, nil)
	require.Equal(t, hookAnswer{Status: 200, DurationMS: 1000}, got)
	require.EqualValues(t, 2, calls.Load())
	for who, most := range map[string]int64{dev: 0, admin: 1000} {
		_, b := r.request("GET", "/odin/v1/webhooks/{id}/deliveries", made.ID, who, "")
		var list struct {
			Deliveries []hookAnswer `json:"deliveries"`
		}
		require.NoError(t, json.Unmarshal(b, &list))
		require.Len(t, list.Deliveries, 2)
		for _, d := range list.Deliveries {
			require.Equal(t, most, d.DurationMS)
		}
	}

	// A new address by a developer loses it: another inside address is refused, an outside one is taken.
	status, _ = change(dev, map[string]any{"url": address + "/other"})
	require.Equal(t, 400, status)
	status, got = change(dev, map[string]any{"url": "https://8.8.8.8/hook"})
	require.Equal(t, 200, status)
	may(false, got)
	status, _ = change(dev, map[string]any{"url": address})
	require.Equal(t, 400, status)
	// An admin gives it again by writing the address, also the one it has.
	status, got = change(admin, map[string]any{"url": address})
	require.Equal(t, 200, status)
	may(true, got)
	status, got = change(admin, map[string]any{"url": address})
	require.Equal(t, 200, status)
	may(true, got)
}

// The name was public when it was written and leads inside when it is called: the guard of the connection has the
// webhook's permission, for a delivery, a later try and a test.
func TestInside_TurnsPrivateAfterTheWrite(t *testing.T) {
	r := newHooks(t)
	address, calls := r.inside()
	// At the write the name looked public.
	r.hooks.Client = nil
	dev, admin := r.token("developer", ""), r.token("admin", "")
	_, theirs := r.ask("POST", hooksPath, "", dev, subscribe(address))
	require.NotEmpty(t, theirs.ID)
	item := r.one("heimdall.user.created")
	require.Equal(t, time.Minute, r.handle(item))
	r.clock.Add(time.Minute)
	require.Equal(t, 5*time.Minute, r.handle(item))
	status, got := r.ask("POST", testPath, theirs.ID, admin, nil)
	require.Equal(t, 200, status)
	require.Zero(t, got.Status)
	require.Zero(t, calls.Load(), "a developer's webhook reached inside")

	// An admin's reaches it, until the setting is off.
	status, _ = r.ask("PATCH", hookPath, theirs.ID, admin, map[string]any{"version": r.read(theirs.ID).Version, "url": address})
	require.Equal(t, 200, status)
	_, got = r.ask("POST", testPath, theirs.ID, dev, nil)
	require.Equal(t, 200, got.Status)
	require.EqualValues(t, 1, calls.Load())
	r.hooks.Settings = allow(false)
	_, got = r.ask("POST", testPath, theirs.ID, dev, nil)
	require.Zero(t, got.Status)
	require.EqualValues(t, 1, calls.Load())
}
