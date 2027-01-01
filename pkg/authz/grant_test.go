package authz

import (
	"testing"

	"github.com/iRavenIO/odin/pkg/credential"
	"github.com/stretchr/testify/require"
)

func member(role string, rights ...string) credential.Caller {
	return credential.Caller{Kind: credential.User, User: "usr_one", Role: role, Rights: rights}
}

// One member of a role holds a permission that the role allows as a grant, and another does not.
func TestGrant_OnlyTheMemberWhoseTokenNamesIt(t *testing.T) {
	RegisterRole("grant_auditor", "grant.ledger.read")
	RegisterGrant("grant_auditor", "grant.content.read", "grant.identity.read")
	rule := Rule{Permission: "grant.content.read"}

	with, without := member("grant_auditor", "grant.content.read"), member("grant_auditor")
	require.True(t, Holds(with, "grant.content.read"))
	require.NoError(t, rule.Decide(with))
	require.True(t, HoldsFor(with, "grant.content.read", "one thing"), "a whole permission holds for each thing")
	require.False(t, Holds(without, "grant.content.read"))
	require.Error(t, rule.Decide(without))

	// The role still gives its own permissions to both, and a grant gives only what it names.
	require.True(t, Holds(with, "grant.ledger.read"))
	require.True(t, Holds(without, "grant.ledger.read"))
	require.False(t, Holds(with, "grant.identity.read"))
}

// A right widens nothing: it counts only where a product registered it as a grant of that role.
func TestGrant_ARightThatIsNotRegisteredGivesNothing(t *testing.T) {
	RegisterRole("grant_reader", "grant.ledger.read")
	RegisterRole("grant_writer", "grant.ledger.write")
	RegisterGrant("grant_checker", "grant.ledger.check")
	for name, c := range map[string]credential.Caller{
		"a right of no grant":            member("grant_reader", "grant.ledger.write"),
		"a grant of another role":        member("grant_reader", "grant.ledger.check"),
		"a role that nobody registered":  member("grant_nobody", "grant.ledger.check", "grant.ledger.write"),
		"no role":                        member("", "grant.ledger.check"),
		"a right of the manager's list":  member("grant_reader", "heimdall.users.read"),
		"a right for one thing":          member("grant_checker", "grant.ledger.check:one"),
		"everything":                     member("grant_reader", "*"),
		"a manager with another's grant": member(Manager, "grant.ledger.check"),
	} {
		for _, permission := range []string{"grant.ledger.write", "grant.ledger.check", "heimdall.users.read", "*", ""} {
			require.False(t, Holds(c, permission), name+": "+permission)
			require.False(t, HoldsFor(c, permission, "one"), name+": "+permission)
			if permission != "" {
				require.Error(t, Rule{Permission: permission}.Decide(c), name+": "+permission)
			}
		}
	}
}

// Only a signed-in person who acts as themself holds a grant.
func TestGrant_NobodyElse(t *testing.T) {
	RegisterGrant("grant_person", "grant.files.read")
	good := member("grant_person", "grant.files.read")
	require.True(t, Holds(good, "grant.files.read"))
	for name, change := range map[string]func(*credential.Caller){
		"another application": func(c *credential.Caller) { c.App = true },
		"an own application":  func(c *credential.Caller) { c.App, c.OwnApp = true, true },
		"a key":               func(c *credential.Caller) { c.Kind = credential.Key },
		"a key for a user":    func(c *credential.Caller) { c.Kind, c.ActingRole = credential.Key, "grant_person" },
		"a run":               func(c *credential.Caller) { c.Kind = credential.Run },
		"a service":           func(c *credential.Caller) { c.Kind = credential.Internal },
		"nobody":              func(c *credential.Caller) { c.Kind, c.User = credential.Anonymous, "" },
	} {
		c := good
		change(&c)
		require.False(t, Holds(c, "grant.files.read"), name)
		require.Error(t, Rule{Permission: "grant.files.read"}.Decide(c), name)
	}
	require.Panics(t, func() { RegisterGrant(Manager, "heimdall.users.read") })
	require.Panics(t, func() { RegisterGrant("", "grant.files.read") })
}
