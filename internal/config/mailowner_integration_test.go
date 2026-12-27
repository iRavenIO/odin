//go:build integration

package config_test

import (
	"strconv"
	"testing"

	"github.com/stretchr/testify/require"
)

// Who holds the mail server reads every link to set a password, the owner's too. So the settings that say where
// mails go and who sends them are the owner's: an admin reads them, secrets masked, and writes none, and neither
// does a key that may change settings.
func TestMailServer_OnlyTheOwnerWrites(t *testing.T) {
	o := newOutside(t)
	held := map[string]string{"host": `"mail.example.test"`, "port": "587", "user": `"sender"`,
		"password": `"stored-mail-secret"`, "encryption": `"starttls"`, "from_address": `"odin@example.org"`,
		"from_name": `"Odin"`}
	for name, value := range held {
		o.seed(t, field("mail", name), value)
	}
	before := o.rows(t)
	for who, credential := range map[string]string{"admin": o.admin, "key": o.issuer.Key(t, "odin.settings.write", "odin.settings.read")} {
		for name, value := range held {
			refused(t, o.put(t, credential, field("mail", name), value, 1), 403, "forbidden")
			refused(t, o.del(t, credential, field("mail", name), 1), 403, "forbidden")
		}
		refused(t, o.save(t, credential, "mail", o.mailFields(t)), 403, "forbidden")
		require.Equal(t, before, o.rows(t), who)
	}
	for name := range held {
		got := o.get(t, field("mail", name))
		require.True(t, got.IsSet, name)
		require.Equal(t, "owner", got.WriteRole, name)
	}
	seen := o.call(t, o.admin, "GET", "/odin/v1/settings/"+field("mail", "password"), "")
	require.Equal(t, 200, seen.Status, strconv.Itoa(seen.Status))
	require.NotContains(t, seen.Body, "stored-mail-secret")
	require.Contains(t, o.call(t, o.admin, "GET", "/odin/v1/settings/"+field("mail", "host"), "").Body, "mail.example.test")
}
