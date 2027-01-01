package authz

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/iRavenIO/odin/pkg/credential"
)

func TestRun_OnlyWhereTheRuleSaysSo(t *testing.T) {
	RegisterRole("t_own", "p.own.write")
	run := func(scopes ...string) credential.Caller {
		return credential.Caller{Kind: credential.Run, User: "usr_1", ActingRole: "t_own", Scopes: scopes}
	}
	for _, rule := range tableRules() {
		if rule.AllowAnonymous && !rule.Internal {
			continue // it takes everybody
		}
		for _, c := range []credential.Caller{run("p.user"), run("p.own.write"), run("p.user:x"), run("openid")} {
			require.NotEqual(t, ".", answer(rule, c), "%+v %+v", rule, c)
		}
	}
	door := Rule{AllowUser: true, UserScope: "p.user", Run: true}
	one := Rule{AllowUser: true, UserScope: "p.user", Run: true, RunForOne: true}
	write := Rule{Permission: "p.own.write", Run: true}
	for _, c := range []struct {
		rule   Rule
		caller credential.Caller
		want   bool
	}{
		{door, run("p.user"), true}, {door, run("p.own.write"), false}, {door, run("p.user:x"), false}, {door, run(), false},
		{one, run("p.user:x"), true}, {one, run("p.user"), true}, {one, run("p.userx:x"), false},
		{write, run("p.own.write"), true}, {write, run("p.user"), false}, // the role of the person never helps
		{door, credential.Caller{Kind: credential.Run, Scopes: []string{"p.user"}}, false},
	} {
		require.Equal(t, c.want, c.rule.Decide(c.caller) == nil, "%+v %+v", c.rule, c.caller)
	}
	for _, c := range []struct {
		scope, permission, thing string
		want                     bool
	}{{"p.read", "p.read", "x", true}, {"p.read:x", "p.read", "x", true}, {"p.read:x", "p.read", "y", false}, {"p.read:x", "p.read", "", false},
		{"p.read:x", "p", "read", false}, {"p.read:x", "", "x", false}, {"p.user", "p.own.write", "x", false}} {
		require.Equal(t, c.want, HoldsFor(run(c.scope), c.permission, c.thing), "%+v", c)
	}
	require.Panics(t, func() { Require(Rule{AllowUser: true, Run: true}) })
	require.Panics(t, func() { Require(Rule{AllowUser: true, UserScope: credential.OpenID, Run: true}) })
	require.Panics(t, func() { Require(Rule{AllowUser: true, UserScope: "p.user", RunForOne: true}) })
	require.NotPanics(t, func() { Require(write) })
}
