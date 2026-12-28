//go:build integration

package config_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/iRavenIO/odin/internal/config"
	"github.com/iRavenIO/odin/pkg/authz"
)

func (w *web) manager(t *testing.T, rights ...string) string {
	t.Helper()
	return w.issuer.Token(t, map[string]any{"role": "manager", "rights": rights})
}

// A manager who has no right gets 403 on every route that asks for a permission.
func TestManager_WithoutARight(t *testing.T) {
	w := newDocuments(t)
	open := []string{"GET /odin/v1/install", "GET /odin/v1/brand", "GET /odin/v1/portal", "GET /odin/v1/products", "GET /odin/v1/documents/{name}"}
	asked := 0
	for _, route := range config.Routes(authz.Deps{Verifier: w.issuer.Verifier()}, w.svc).Routes() {
		if route.Rule.AllowAnonymous || route.Rule.AllowUser || route.Rule.Internal {
			continue
		}
		asked++
		method, path, _ := strings.Cut(route.Pattern, " ")
		for _, name := range []string{timeout, "example.policy", "nothing.like.this"} {
			at := strings.NewReplacer("{name}", name, "{step}", "brand", "{version}", "1").Replace(path)
			require.Equal(t, 403, w.ask(t, w.manager(t), method, at, []byte("not json")).status, route.Pattern)
			// A right for another thing opens nothing here.
			other := w.manager(t, "odin.settings.write:huginn.test.other", "odin.documents.write:example.absent", "odin.resources.write")
			if name != "nothing.like.this" && !strings.HasSuffix(route.Pattern, "/settings") && !strings.HasSuffix(route.Pattern, "/documents") {
				require.Equal(t, 403, w.ask(t, other, method, at, []byte("not json")).status, route.Pattern)
			}
		}
	}
	require.Greater(t, asked, 12, open)
}

func TestManager_OneSetting(t *testing.T) {
	w := newWeb(t)
	who := w.manager(t, "odin.settings.write:"+timeout, "odin.settings.read:"+first, "odin.settings.write:"+strict)
	ok(t, w.put(t, who, timeout, "700", 0))
	ok(t, w.call(t, who, "GET", path(timeout), ""))
	ok(t, w.call(t, who, "GET", path(first), ""))
	refused(t, w.put(t, who, first, "true", 0), 403, "forbidden")
	refused(t, w.call(t, who, "GET", path(second), ""), 403, "forbidden")
	// The owner's own setting stays the owner's, also when somebody put it into the list.
	refused(t, w.put(t, who, strict, "2", 0), 403, "forbidden")
	// The missing right is told before anything about the setting, the version and the value.
	for _, name := range []string{second, "odin.no.such", "odin.resource.mail.host"} {
		refused(t, w.call(t, who, "PUT", path(name), `{"value":`), 403, "forbidden")
	}
	refused(t, w.put(t, who, timeout, "800", 0), 409, "version_conflict")
	ok(t, w.del(t, who, timeout, 1))

	var names []string
	for _, one := range ok(t, w.call(t, who, "GET", "/odin/v1/settings", "")).Settings {
		names = append(names, one.Name)
	}
	require.ElementsMatch(t, []string{timeout, first, strict}, names)

	w.svc.Publisher.Locked = map[string]json.RawMessage{timeout: json.RawMessage("5")}
	refused(t, w.put(t, who, timeout, "900", 2), 409, "setting_locked")
}

func TestManager_OneDocument(t *testing.T) {
	w := newDocuments(t)
	who := w.manager(t, "odin.documents.write:example.policy")
	put := func(name string) given {
		return w.ask(t, who, "PUT", "/odin/v1/documents/"+name, []byte("a"), "If-Match", `"0"`, "Content-Type", "text/plain")
	}
	require.Equal(t, 200, put("example.policy").status)
	require.Equal(t, 403, put("example.other").status)
	require.Equal(t, 403, put("example.unknown").status)
	require.Equal(t, 200, w.ask(t, who, "GET", policy+"/versions", nil).status)
	require.Equal(t, 403, w.ask(t, who, "GET", "/odin/v1/documents/example.other/versions", nil).status)
	require.Equal(t, 204, w.ask(t, who, "GET", "/odin/v1/documents/example.other", nil).status, "every signed-in person reads")
	var list struct{ Documents []config.Document }
	require.NoError(t, json.Unmarshal(w.ask(t, who, "GET", "/odin/v1/documents", nil).body, &list))
	require.Len(t, list.Documents, 1)
}
