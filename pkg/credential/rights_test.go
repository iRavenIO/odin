package credential_test

import (
	"testing"

	"github.com/iRavenIO/odin/pkg/ids"
	"github.com/stretchr/testify/require"
)

// The rights of a token reach the caller only beside a role, and only in one of the platform's own applications.
func TestToken_RightsOnlyBesideARole(t *testing.T) {
	w := setup(t)
	claims := func(more map[string]any) map[string]any {
		out := map[string]any{"sub": ids.New("usr"), "sid": ids.New("ses"), "rights": []string{"vor.content.read"}}
		for k, v := range more {
			out[k] = v
		}
		return out
	}
	for _, role := range []string{"auditor", "manager", "admin"} {
		w.send(w.iss.Token(t, claims(map[string]any{"role": role})))
		require.Equal(t, role, w.got.Role)
		require.Equal(t, []string{"vor.content.read"}, w.got.Rights, role)
	}
	w.send(w.iss.Token(t, claims(nil)))
	require.Empty(t, w.got.Role)
	require.Empty(t, w.got.Rights, "no role, no rights")
	w.send(w.iss.Token(t, claims(map[string]any{"role": "auditor", "first_party": nil})))
	require.True(t, w.got.App)
	require.Empty(t, w.got.Role)
	require.Empty(t, w.got.Rights, "another application acts with its scopes alone")

	// A claim of another form is no right.
	long := make([]string, 21)
	for i := range long {
		long[i] = "vor.content.read"
	}
	for _, wrong := range []any{"vor.content.read", []any{"vor.content.read", 1}, long, map[string]bool{"vor.content.read": true}} {
		w.send(w.iss.Token(t, map[string]any{"sub": ids.New("usr"), "sid": ids.New("ses"), "role": "auditor", "rights": wrong}))
		require.Equal(t, "auditor", w.got.Role)
		require.Empty(t, w.got.Rights)
	}
}
