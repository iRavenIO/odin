package authz

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/iRavenIO/odin/pkg/credential"
)

// A second permission opens a route beside the first one, and never for one thing.
func TestRule_Or(t *testing.T) {
	RegisterRole("t_or_wide", "or.write")
	RegisterRole("t_or_narrow", "or.run")
	rule := Rule{Permission: "or.write", Or: "or.run", KeyForOne: true}
	running := Rule{Permission: "or.write", Or: "or.run", Run: true, RunForOne: true}
	key := func(scopes ...string) credential.Caller {
		return credential.Caller{Kind: credential.Key, Key: "key_1", Scopes: scopes}
	}
	user := func(role string, scopes ...string) credential.Caller {
		return credential.Caller{Kind: credential.User, User: "usr_1", Role: role, Scopes: scopes}
	}
	run := func(scopes ...string) credential.Caller {
		return credential.Caller{Kind: credential.Run, User: "usr_1", Role: "t_or_wide", Scopes: scopes}
	}
	for _, c := range []struct {
		rule   Rule
		caller credential.Caller
		want   bool
	}{
		{rule, key("or.write"), true}, {rule, key("or.run"), true}, {rule, key("or.write:x"), true}, {rule, key("or.run:x"), false},
		{rule, key("or.other"), false}, {rule, key(), false}, {rule, key(""), false}, {Rule{Permission: "or.write"}, key("or.run"), false},
		{rule, user("t_or_wide"), true}, {rule, user("t_or_narrow"), true}, {rule, user("t_or_none", "or.run"), false},
		{rule, credential.Caller{Kind: credential.User, User: "usr_1", App: true, Role: "t_or_narrow", Scopes: []string{"or.run"}}, false},
		{rule, credential.Caller{}, false}, {rule, run("or.run"), false},
		{running, run("or.run"), true}, {running, run("or.write:x"), true}, {running, run("or.run:x"), false}, {running, run(""), false},
	} {
		require.Equal(t, c.want, c.rule.Decide(c.caller) == nil, "%+v %+v", c.rule, c.caller)
	}
	require.Panics(t, func() { Require(Rule{AllowUser: true, Or: "or.run"}) })
	require.Panics(t, func() { Require(Rule{Permission: "or.run", Or: "or.run"}) })
}
