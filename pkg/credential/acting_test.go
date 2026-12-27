package credential_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/iRavenIO/odin/pkg/credential"
	"github.com/iRavenIO/odin/pkg/ids"
	"github.com/iRavenIO/odin/pkg/testkit"
)

func (w *world) acting(t *testing.T) (key, user string) {
	t.Helper()
	user = ids.New("usr")
	w.iss.User(t, user, map[string]any{"role": "admin", "groups": []string{"grp_1"}, "attrs": map[string]string{"team": "a"}})
	return w.iss.Key(t, "huginn.call", "act_for_user"), user
}

func (w *world) entry(t *testing.T, user, value string) {
	t.Helper()
	require.NoError(t, w.cache.Set(context.Background(), testkit.UserEntry(user), value, 0))
}

func TestActing_TheCallerIsTheUser(t *testing.T) {
	w := setup(t)
	key, user := w.acting(t)
	status, _ := w.send(key, "odin-user", user)
	require.Equal(t, 200, status)
	require.Equal(t, credential.Key, w.got.Kind)
	require.Equal(t, user, w.got.User)
	require.Equal(t, []string{"grp_1"}, w.got.Groups)
	require.Equal(t, map[string]string{"team": "a"}, w.got.Attrs)
	require.Equal(t, "admin", w.got.ActingRole)
	require.Empty(t, w.got.Role, "the role of the user is never the key's")
	require.Equal(t, []string{"huginn.call", "act_for_user"}, w.got.Scopes)

	bare := ids.New("usr")
	w.iss.User(t, bare, nil)
	status, _ = w.send(key, "odin-user", bare)
	require.Equal(t, 200, status)
	require.Empty(t, w.got.ActingRole+w.got.Role)
	require.Empty(t, w.got.Groups)
	require.Empty(t, w.got.Attrs)
}

func TestActing_NoRecordOrAWrongOneIsRefusedAlike(t *testing.T) {
	w := setup(t)
	key := w.iss.Key(t, "act_for_user")
	for name, value := range map[string]string{
		"none": "", "broken": "{", "not an object": `[1]`, "null": `null`, "no version": `{"role":"admin"}`,
		"another version": `{"v":2,"role":"admin"}`, "a version as text": `{"v":"1"}`, "groups of another form": `{"v":1,"groups":"grp_1"}`,
	} {
		t.Run(name, func(t *testing.T) {
			user := ids.New("usr")
			if value != "" {
				w.entry(t, user, value)
			}
			status, code := w.send(key, "odin-user", user)
			require.Equal(t, 403, status)
			require.Equal(t, "forbidden", code)
			require.Empty(t, w.got.Kind, "the handler ran")
		})
	}
}

func TestActing_AChangeOrRemovalHoldsWithin5s(t *testing.T) {
	w := setup(t)
	key, user := w.acting(t)
	status, _ := w.send(key, "odin-user", user)
	require.Equal(t, 200, status)

	w.iss.User(t, user, map[string]any{"role": "viewer", "groups": []string{"grp_2"}, "attrs": map[string]string{"team": "b"}})
	w.clock.Add(5 * time.Second)
	w.send(key, "odin-user", user)
	require.Equal(t, "viewer", w.got.ActingRole)
	require.Equal(t, []string{"grp_2"}, w.got.Groups)
	require.Equal(t, map[string]string{"team": "b"}, w.got.Attrs)

	require.NoError(t, w.cache.Del(context.Background(), testkit.UserEntry(user)))
	w.clock.Add(5 * time.Second)
	w.refused(t, "forbidden", key, "odin-user", user)
}

func TestActing_CacheDown(t *testing.T) {
	w := setup(t)
	key, user := w.acting(t)
	status, _ := w.send(key)
	require.Equal(t, 200, status)
	w.cache.SetDown(true)
	status, code := w.send(key, "odin-user", user) // the key is remembered, the user is not
	require.Equal(t, 503, status)
	require.Equal(t, "cache_unavailable", code)
	require.Empty(t, w.got.Kind)
}

func TestActing_WithoutTheScopeNothingIsSaidOfTheUser(t *testing.T) {
	w := setup(t)
	_, user := w.acting(t)
	plain := w.iss.Key(t, "huginn.call")
	w.refused(t, "forbidden", plain, "odin-user", user)
	w.refused(t, "forbidden", plain, "odin-user", ids.New("usr"))
}

// A user's own key that names its own user works as before: the record of the user is not asked.
func TestActing_OwnKeyNamingItsUser(t *testing.T) {
	w := setup(t)
	user := ids.New("usr")
	key := w.iss.KeyWith(t, map[string]any{"user": user, "groups": []string{"grp_1"}}, "huginn.call")
	status, _ := w.send(key, "odin-user", user)
	require.Equal(t, 200, status)
	require.Equal(t, []string{"grp_1"}, w.got.Groups)
	require.Empty(t, w.got.ActingRole)
}

func TestActing_TheRecordOfTheTestkit(t *testing.T) {
	w := setup(t)
	user := ids.New("usr")
	w.iss.User(t, user, nil)
	v, found, err := w.cache.Get(context.Background(), "heimdall:user:"+user)
	require.NoError(t, err)
	require.True(t, found)
	var got map[string]any
	require.NoError(t, json.Unmarshal([]byte(v), &got))
	require.Equal(t, map[string]any{"v": float64(1)}, got)
}

// What a service may read of the owner of a key for its rules. A missing record, or one of another form, is
// not found; only a cache that does not answer is an error.
func TestPublished(t *testing.T) {
	w := setup(t)
	_, user := w.acting(t)
	v := w.iss.Verifier()
	got, found, err := v.Published(t.Context(), user)
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, credential.Published{Role: "admin", Groups: []string{"grp_1"}, Attrs: map[string]string{"team": "a"}}, got)

	other := ids.New("usr")
	for _, value := range []string{"", "{", `{"v":2,"role":"admin"}`} {
		if value != "" {
			w.entry(t, other, value)
		}
		got, found, err = w.iss.Verifier().Published(t.Context(), other)
		require.NoError(t, err)
		require.False(t, found, value)
		require.Zero(t, got)
	}
	w.cache.SetDown(true)
	_, _, err = w.iss.Verifier().Published(t.Context(), user)
	require.Error(t, err)
}
