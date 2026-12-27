package authz

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/iRavenIO/odin/pkg/credential"
)

func manager(rights ...string) credential.Caller {
	return credential.Caller{Kind: credential.User, User: "usr_1", Role: Manager, Rights: rights}
}

func TestRight(t *testing.T) {
	for _, one := range []string{"heimdall.users.read", "heimdall.users.create", "heimdall.users.write", "heimdall.users.delete",
		"heimdall.providers.read", "heimdall.users.attribute.write:desk", "odin.settings.read:heimdall.registration.mode",
		"odin.settings.write:heimdall.registration.mode", "odin.documents.write:example.policy"} {
		require.True(t, Right(one), one)
	}
	for _, one := range []string{"", ":", "heimdall.members.write", "heimdall.owner.transfer", "heimdall.keys.write", "heimdall.config.write",
		"odin.settings.write", "odin.settings.read", "odin.settings.write:", "odin.settings.write:*", "odin.settings.write:odin",
		"odin.settings.write:odin.brand.name ", "odin.settings.write:odin.brand.name:x", "odin.documents.write", "odin.webhooks.write",
		"odin.resources.write", "odin.resources.write:mail.x", "heimdall.users.attribute.write", "heimdall.users.attribute.write:A b",
		"heimdall.users.write:usr_1", "heimdall.members.write:x", "huginn.models.write", "saga.traces.read", "muninn.content.read",
		"heimdall.users.read:x", "Heimdall.users.read"} {
		require.False(t, Right(one), one)
	}
}

// A right that is not in the list opens nothing, even when a token holds it.
func TestManager_OnlyWhatTheListHas(t *testing.T) {
	for _, one := range []string{"heimdall.members.write", "odin.settings.write", "odin.resources.write", "odin.documents.write", "*", ""} {
		c := manager(one)
		require.False(t, Holds(c, one), one)
		require.Error(t, Rule{Permission: "x." + one, Narrow: one}.Decide(c))
		if one != "" {
			require.Error(t, Rule{Permission: one, Narrow: one}.Decide(c), one)
		}
	}
}

func TestManager_OneThing(t *testing.T) {
	c := manager("odin.settings.write:odin.brand.name", "odin.documents.write:example.policy")
	require.True(t, HoldsFor(c, "odin.settings.write", "odin.brand.name"))
	require.True(t, HoldsFor(c, "odin.settings.read", "odin.brand.name"), "who writes it may read it")
	require.False(t, HoldsFor(c, "odin.settings.write", "odin.brand.logo_url"))
	require.False(t, HoldsFor(c, "odin.settings.write", "example.policy"))
	require.False(t, HoldsFor(c, "odin.settings.write", ""))
	require.False(t, HoldsFor(manager("odin.settings.read:odin.brand.name"), "odin.settings.write", "odin.brand.name"))
	require.False(t, Holds(c, "odin.settings.write"))

	// Only a route that says that its handler asks for the one thing lets such a manager through.
	require.NoError(t, Rule{Permission: "odin.settings.write", Narrow: "odin.settings.write"}.Decide(c))
	require.Error(t, Rule{Permission: "odin.settings.write"}.Decide(c))
	require.NoError(t, Rule{Permission: "heimdall.users.write", Narrow: "odin.documents.write"}.Decide(c))
	require.Error(t, Rule{Permission: "odin.settings.write", Narrow: "heimdall.users.attribute.write"}.Decide(c))
	require.NoError(t, Rule{Permission: "heimdall.users.read"}.Decide(manager("heimdall.users.read")))
	require.Error(t, Rule{Permission: "heimdall.users.write"}.Decide(manager("heimdall.users.read")))
	require.Error(t, Rule{Permission: "heimdall.users.read"}.Decide(manager()))
}

// Rights count for nobody but a manager who acts as themself.
func TestManager_NobodyElse(t *testing.T) {
	rule := Rule{Permission: "heimdall.users.read", Narrow: "odin.settings.write"}
	for name, change := range map[string]func(*credential.Caller){
		"another role": func(c *credential.Caller) { c.Role = "none" }, "no role": func(c *credential.Caller) { c.Role = "" },
		"an application": func(c *credential.Caller) { c.App = true }, "a key": func(c *credential.Caller) { c.Kind = credential.Key },
	} {
		c := manager("heimdall.users.read", "odin.settings.write:odin.brand.name")
		change(&c)
		require.Error(t, rule.Decide(c), name)
		require.False(t, HoldsFor(c, "odin.settings.write", "odin.brand.name"), name)
	}
	require.Panics(t, func() { RegisterRole(Manager, "heimdall.users.read") })
	require.Panics(t, func() { Require(Rule{AllowUser: true, Narrow: "heimdall.users.read"}) })
}
