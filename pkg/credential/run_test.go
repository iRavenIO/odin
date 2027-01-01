package credential_test

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/iRavenIO/odin/pkg/credential"
	"github.com/iRavenIO/odin/pkg/ids"
	"github.com/iRavenIO/odin/pkg/testkit"
)

func TestRun_FillsTheCaller(t *testing.T) {
	w, user := setup(t), ids.New("usr")
	w.iss.User(t, user, map[string]any{"role": "admin", "groups": []string{"grp_1"}, "attrs": map[string]string{"team": "a"}})
	digest := "sha256:" + strings.Repeat("a", 64)
	status, _ := w.send(w.iss.Run(t, user, "slr_1", map[string]any{"name": "chat", "digest": digest}, "huginn.call", "mimir.code.read:rep_1"))
	require.Equal(t, 200, status)
	service := w.got.Client
	require.True(t, ids.Valid(service, "kcl"))
	require.Equal(t, credential.Caller{Kind: credential.Run, Tenant: w.iss.Tenant, RequestID: w.got.RequestID, User: user, ActingRole: "admin",
		Groups: []string{"grp_1"}, Attrs: map[string]string{"team": "a"}, Client: service, Scopes: []string{"huginn.call", "mimir.code.read:rep_1"},
		Run: credential.RunOf{ID: "slr_1", Service: service, Name: "chat", Digest: digest}}, w.got)
}

func TestToken_FromABody(t *testing.T) {
	w, user := setup(t), ids.New("usr")
	v := w.iss.Verifier()
	c, err := v.Token(t.Context(), w.iss.Token(t, map[string]any{"sub": user}))
	require.NoError(t, err)
	require.Equal(t, []string{credential.User, user, w.iss.Tenant}, []string{c.Kind, c.User, c.Tenant})
	c, err = v.Token(t.Context(), w.iss.Run(t, user, "slr_1", nil, "huginn.call"))
	require.NoError(t, err)
	require.Equal(t, credential.Run, c.Kind)
	_, err = v.Token(t.Context(), w.iss.Key(t, "huginn.call"))
	require.Error(t, err)
}

func TestRun_EndsWithItsRecord(t *testing.T) {
	const grant = "rgr_01bx5zzkbkactav9wevgemmvrz"
	for name, end := range map[string]func(w *world, service, user string) error{
		"the run is ended": func(w *world, service, _ string) error {
			return w.cache.Del(t.Context(), credential.RunEntry(service, "slr_2"))
		},
		"it was begun again": func(w *world, service, _ string) error {
			return w.cache.Set(t.Context(), credential.RunEntry(service, "slr_2"), grant, 0)
		},
		"the parent is ended": func(w *world, service, _ string) error {
			return w.cache.Del(t.Context(), credential.RunEntry(service, "slr_1"))
		},
		"the person is closed": func(w *world, _, user string) error { return w.cache.Del(t.Context(), testkit.UserEntry(user)) },
	} {
		t.Run(name, func(t *testing.T) {
			w, user := setup(t), ids.New("usr")
			parent := w.iss.Run(t, user, "slr_1", nil, "huginn.call")
			_, _ = w.send(parent)
			service := w.got.Client
			child := w.iss.Run(t, user, "slr_2", map[string]any{"parent": "slr_1", "parent_grant": "rgr_01arz3ndektsv4rrffq69g5fav"}, "huginn.call")
			_, code := w.send(child)
			require.Empty(t, code)
			require.Equal(t, "slr_1", w.got.Run.Parent)

			require.NoError(t, end(w, service, user))
			w.clock.Add(5 * time.Second)
			w.refused(t, "invalid_token", child)
		})
	}
}

func TestRun_IsNoMixOfTwoKinds(t *testing.T) {
	w, user := setup(t), ids.New("usr")
	of := map[string]any{"id": "slr_1", "service": "kcl_01arz3ndektsv4rrffq69g5fav", "grant": "rgr_01arz3ndektsv4rrffq69g5fav"}
	good := map[string]any{"sub": user, "sid": nil, "cid": nil, "first_party": nil, "run": of, "scope": "huginn.call"}
	_ = w.iss.Run(t, user, "slr_1", nil, "huginn.call")
	with := func(name string, value any) string {
		claims := map[string]any{}
		for k, v := range good {
			claims[k] = v
		}
		claims[name] = value
		return w.iss.Token(t, claims)
	}
	_, code := w.send(with("nothing", 1))
	require.Empty(t, code)
	for name, values := range map[string][]any{
		"sid": {ids.New("ses")}, "cid": {"cli_test", "odin-internal"}, "first_party": {true, false}, "own_app": {true}, "role": {"owner"}, "rights": {[]string{"x"}},
		"sub": {"", "kcl_01arz3ndektsv4rrffq69g5fav"}, "aud": {[]string{"bifrost"}},
		"scope": {nil, "", "a  b", "a:b:c", "a:", "A", 7, strings.Repeat("a ", 20) + "a"},
		"run": {"slr_1", []any{}, map[string]any{}, map[string]any{"id": "slr_1"}, map[string]any{"id": "a b", "service": of["service"], "grant": of["grant"]},
			map[string]any{"id": "slr_1", "service": of["service"], "grant": of["grant"], "parent": "slr_0"},
			map[string]any{"id": "slr_1", "service": of["service"], "grant": of["grant"], "name": "a\nb"},
			map[string]any{"id": "slr_9", "service": of["service"], "grant": of["grant"]}},
	} {
		for _, value := range values {
			w.refused(t, "invalid_token", with(name, value))
		}
	}
	w.refused(t, "invalid_token", with("exp", w.clock.Now().Add(-time.Second).Unix()))
}
