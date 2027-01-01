package credential_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/iRavenIO/odin/pkg/credential"
	"github.com/iRavenIO/odin/pkg/testkit"
)

const (
	signingID     = "ODSK7Q2M4X9T1B6R8W3E"
	signingSecret = "odss_mZ3v8Q1xT6b0Yc4Kp9Rw2Ns7Lh5Jd8Gf3Ua6Vt1Eo0I"
)

func TestSigningForms(t *testing.T) {
	for value, is := range map[string]bool{
		signingID:                                      true,
		"ODSK" + strings.Repeat("A", 12):               true,
		"ODSK" + strings.Repeat("9", 60):               true,
		"ODSK" + strings.Repeat("A", 11):               false,
		"ODSK" + strings.Repeat("A", 61):               false,
		"odsk7Q2M4X9T1B6R8W3E":                         false,
		"AKIA7Q2M4X9T1B6R8W3E":                         false,
		signingID + "\n":                               false,
		"ODSK7Q2M4X9T1B6R8W3e":                         false,
		"":                                             false,
		"odk_" + strings.Repeat("a", 26):               false,
		"ODSK" + strings.Repeat("A", 8) + "_" + "AAAA": false,
	} {
		require.Equal(t, is, credential.SigningPublicID(value), "%q", value)
	}
	for value, is := range map[string]bool{
		signingSecret:                           true,
		"odss_" + strings.Repeat("a", 22):       true,
		"odss_" + strings.Repeat("-", 86):       true,
		"odss_" + strings.Repeat("a", 21):       false,
		"odss_" + strings.Repeat("a", 87):       false,
		"ODSS_" + strings.Repeat("a", 22):       false,
		"odss_" + strings.Repeat("a", 21) + "=": false,
		signingSecret + " ":                     false,
		signingID:                               false,
		"":                                      false,
	} {
		require.Equal(t, is, credential.SigningSecret(value), "%q", value)
	}
}

// A signing key that is sent as a bearer value is refused by name, and never looked up: the caller used the wrong thing.
func TestSigningKey_IsNoCredential(t *testing.T) {
	w := setup(t)
	for _, value := range []string{signingID, signingSecret} {
		w.got = credential.Caller{}
		w.refused(t, "wrong_kind_of_key", value)
		w.refused(t, "wrong_kind_of_key", value, "odin-user", "usr_01j00000000000000000000000")
		_, err := w.iss.Verifier().Token(t.Context(), value)
		require.ErrorContains(t, err, "wrong_kind_of_key")
	}
	status, code := w.send(signingSecret)
	require.Equal(t, 401, status)
	require.Equal(t, "wrong_kind_of_key", code)
	w.refused(t, "invalid_token", "odss_short")
}

func TestReadPublished(t *testing.T) {
	w := setup(t)
	const user = "usr_01j00000000000000000000000"
	w.iss.User(t, user, map[string]any{"role": "member", "groups": []string{"grp_a"}, "attrs": map[string]string{"team": "x"}})
	got, found, err := credential.ReadPublished(t.Context(), w.cache, user)
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, credential.Published{Role: "member", Groups: []string{"grp_a"}, Attrs: map[string]string{"team": "x"}}, got)

	require.NoError(t, w.cache.Del(t.Context(), testkit.UserEntry(user)))
	_, found, err = credential.ReadPublished(t.Context(), w.cache, user)
	require.NoError(t, err)
	require.False(t, found, "no memory: a record that is gone is gone at once")

	require.NoError(t, w.cache.Set(t.Context(), testkit.UserEntry(user), `{"v":2,"role":"owner"}`, 0))
	_, found, err = credential.ReadPublished(t.Context(), w.cache, user)
	require.NoError(t, err)
	require.False(t, found, "another form is not read")
}
