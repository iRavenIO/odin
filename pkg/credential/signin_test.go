package credential_test

import (
	"bytes"
	"encoding/json"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/iRavenIO/odin/pkg/credential"
	"github.com/iRavenIO/odin/pkg/ids"
	"github.com/iRavenIO/odin/pkg/logx"
)

// with sends a token of one of the platform's own applications, or of another one, with a claim as it is written.
func (w *world) with(t *testing.T, own bool, claim, form string) credential.Caller {
	t.Helper()
	claims := map[string]any{"sub": ids.New("usr"), "sid": ids.New("ses"), "cid": "cli_app", "first_party": nil}
	if own {
		claims["first_party"] = true
	}
	claims[claim] = nil // removes what the issuer writes
	if form != "" {
		claims[claim] = json.RawMessage(form)
	}
	status, _ := w.send(w.iss.Token(t, claims))
	require.Equal(t, 200, status, "%s %s: a claim that is not known refuses nobody here", claim, form)
	return w.got
}

var notWhole = []string{"", "null", "-1", "1.5", `"1796126400123"`, "true", "[1796126400123]", "{}", "1e300", "1e999", "99999999999999999999"}

func TestToken_IdentitiesChangedAt(t *testing.T) {
	w := setup(t)
	const claim = "identities_changed_at"
	for form, want := range map[string]int64{"1796126400123": 1796126400123, "0": 0} {
		at := w.with(t, true, claim, form).IdentitiesChangedAt
		require.NotNil(t, at, form)
		require.Equal(t, want, at.UnixMilli())
		require.Nil(t, w.with(t, false, claim, form).IdentitiesChangedAt, "another application")
	}
	for _, form := range notWhole {
		require.Nil(t, w.with(t, true, claim, form).IdentitiesChangedAt, form)
	}
}

func TestToken_SignedInAt(t *testing.T) {
	w := setup(t)
	const claim = "auth_time"
	now := w.clock.Now().Unix()
	seconds := func(n int64) string { return strconv.FormatInt(n, 10) }
	for _, n := range []int64{now, now - 86400, now + 60, 1} {
		require.Equal(t, time.Unix(n, 0), w.with(t, true, claim, seconds(n)).SignedInAt)
		require.Zero(t, w.with(t, false, claim, seconds(n)).SignedInAt, "another application")
	}
	for _, form := range append([]string{"0", seconds(now + 61), seconds(now * 1000)}, notWhole...) {
		require.Zero(t, w.with(t, true, claim, form).SignedInAt, form)
	}
}

func TestToken_AnAuthTimeThatIsNotReadIsSaidOnce(t *testing.T) {
	var b bytes.Buffer
	logx.Setup(&b, "", true)
	defer logx.Setup(os.Stdout, "", false)
	w := setup(t)
	now := strconv.FormatInt(w.clock.Now().Unix(), 10)
	for _, form := range []string{now, "", "null"} {
		w.with(t, true, "auth_time", form)
	}
	w.with(t, false, "auth_time", now+"000")
	require.NotContains(t, b.String(), "auth_time")
	for _, form := range []string{now + "000", `"soon"`, "0", "-1"} {
		b.Reset()
		w := setup(t)
		for range 3 {
			w.with(t, true, "auth_time", form)
			require.Zero(t, w.got.SignedInAt)
		}
		require.Equal(t, 1, strings.Count(b.String(), "token.auth_time_not_read"), form)
		if len(form) > 2 {
			require.NotContains(t, b.String(), form)
		}
		require.NotContains(t, b.String(), w.got.User)
		require.NotContains(t, b.String(), w.got.Session)
	}
}

func TestToken_AMR(t *testing.T) {
	w := setup(t)
	require.Equal(t, []string{"otp", "mfa"}, w.with(t, true, "amr", `["otp","mfa"]`).AMR)
	require.Empty(t, w.with(t, false, "amr", `["otp","mfa"]`).AMR, "another application")
	for _, form := range []string{"", "null", "[]", `"pwd"`, "true", "1", `{"pwd":true}`, `["pwd",1]`, `["pwd",null]`, `[["pwd"]]`, "[1e999]",
		`["1","2","3","4","5","6","7","8","9","10","11"]`} {
		require.Empty(t, w.with(t, true, "amr", form).AMR, form)
	}
}

func TestKey_SaysNothingOfASignIn(t *testing.T) {
	w := setup(t)
	status, _ := w.send(w.iss.KeyWith(t, map[string]any{"user_id": ids.New("usr"), "identities_changed_at": 1, "auth_time": 1, "amr": []string{"pwd"}}))
	require.Equal(t, 200, status)
	require.Equal(t, credential.Key, w.got.Kind)
	require.Nil(t, w.got.IdentitiesChangedAt)
	require.Zero(t, w.got.SignedInAt)
	require.Empty(t, w.got.AMR)
}
