package credential_test

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/iRavenIO/odin/pkg/credential"
	"github.com/iRavenIO/odin/pkg/ids"
)

// Every form of own_app beside every form of first_party. The JSON is what the token holds; "" is no claim.
func TestToken_OwnApp(t *testing.T) {
	w := setup(t)
	user, ses := ids.New("usr"), ids.New("ses")
	forms := []string{"", "null", "true", "false", `"true"`, "1", "[true]", `{"own_app":true}`}
	there := func(form string) bool { return form != "" && form != "null" }
	send := func(first, own, client string) (int, string) {
		claims := map[string]any{"sub": user, "sid": ses, "cid": client, "role": "owner", "scope": "openid muninn.user",
			"groups": []string{"grp_1"}, "first_party": nil}
		for name, form := range map[string]string{"first_party": first, "own_app": own} {
			if form != "" {
				claims[name] = json.RawMessage(form)
			}
		}
		return w.send(w.iss.Token(t, claims))
	}
	for _, first := range forms {
		for _, own := range forms {
			what := fmt.Sprintf("first_party %s, own_app %s", first, own)
			status, code := send(first, own, "cli_app")
			if there(first) && there(own) {
				require.Equal(t, 401, status, what)
				require.Equal(t, "invalid_token", code, what)
				require.Empty(t, w.got.Kind, "the handler ran: "+what)
				continue
			}
			require.Equal(t, 200, status, what)
			want := credential.Caller{Tenant: w.iss.Tenant, Kind: credential.User, User: user, Client: "cli_app", Session: ses,
				Groups: []string{"grp_1"}}
			if first == "true" {
				want.Role, want.AMR = "owner", []string{"pwd"}
				want.SignedInAt, want.SaysSignedInAt = time.Unix(w.clock.Now().Unix(), 0), true
			} else {
				want.App, want.OwnApp, want.Scopes = true, own == "true", []string{"openid", "muninn.user"}
			}
			require.Equal(t, want, w.got, what)
		}
	}

	// The mark is of an application: a service's token with it is refused, and without a client there is none.
	status, _ := send("", "true", "odin-internal")
	require.Equal(t, 401, status)
	status, _ = send("", "true", "")
	require.Equal(t, 200, status)
	require.True(t, w.got.App)
	require.False(t, w.got.OwnApp)
}
