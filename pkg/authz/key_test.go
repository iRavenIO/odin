package authz

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/iRavenIO/odin/pkg/credential"
)

// A key for one thing opens only a route that says so, and only for that thing.
func TestKey_ForOneThing(t *testing.T) {
	key := func(scopes ...string) credential.Caller {
		return credential.Caller{Kind: credential.Key, Key: "key_1", Scopes: scopes}
	}
	plain, one := Rule{Permission: "p.read"}, Rule{Permission: "p.read", KeyForOne: true}
	for _, c := range []struct {
		rule   Rule
		caller credential.Caller
		want   bool
	}{
		{plain, key("p.read"), true}, {plain, key("p.read:x"), false},
		{one, key("p.read"), true}, {one, key("p.read:x"), true}, {one, key("p.read:"), false}, {one, key("p.readx:x"), false}, {one, key(), false},
		{one, credential.Caller{Kind: credential.Run, User: "usr_1", Scopes: []string{"p.read:x"}}, false},
		{one, credential.Caller{Kind: credential.User, User: "usr_1", Scopes: []string{"p.read:x"}}, false},
	} {
		require.Equal(t, c.want, c.rule.Decide(c.caller) == nil, "%+v %+v", c.rule, c.caller)
	}
	require.True(t, HoldsFor(key("p.read:x"), "p.read", "x"))
	require.True(t, HoldsFor(key("p.read"), "p.read", "x"))
	require.False(t, HoldsFor(key("p.read:x"), "p.read", "y"))
	require.False(t, HoldsFor(key("p.read:x"), "p.read", ""))
	require.Panics(t, func() { Require(Rule{AllowUser: true, KeyForOne: true}) })
}
