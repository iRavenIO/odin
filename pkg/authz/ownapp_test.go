package authz

import (
	_ "embed"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/iRavenIO/odin/pkg/credential"
	"github.com/iRavenIO/odin/pkg/errs"
)

// The answers of Decide before Rule and Caller had OwnApp, written by the code of that time: a line for
// each of tableRules, in it a letter for each of tableCallers. It is not made again when Decide changes.
//
//go:embed testdata/before_own_app.txt
var beforeOwnApp string

func tableRules() (out []Rule) {
	for _, permission := range []string{"", "p.own.write"} {
		for _, userScope := range []string{"", "p.user", credential.OpenID} {
			for bits := range 8 {
				out = append(out, Rule{Permission: permission, UserScope: userScope,
					AllowUser: bits&1 != 0, AllowAnonymous: bits&2 != 0, Internal: bits&4 != 0})
			}
		}
	}
	return out
}

func tableCallers() (out []credential.Caller) {
	for _, kind := range []string{"", credential.Anonymous, credential.User, credential.Key, credential.Internal} {
		for _, app := range []bool{false, true} {
			for _, user := range []string{"", "usr_1"} {
				for _, role := range []string{"", "t_own"} {
					for _, scopes := range [][]string{nil, {"p.own.write"}, {"p.user"}, {credential.OpenID}, {credential.ActForUser}} {
						out = append(out, credential.Caller{Kind: kind, App: app, User: user, Role: role, Scopes: scopes})
					}
				}
			}
		}
	}
	return out
}

func answer(rule Rule, c credential.Caller) string {
	err := rule.Decide(c)
	for letter, code := range map[string]string{"n": "not_found", "m": "missing_credentials", "f": "forbidden"} {
		if errs.Is(err, code) {
			return letter
		}
	}
	if err != nil {
		return "?"
	}
	return "."
}

func TestDecide_WithoutOwnAppAnswersAsBefore(t *testing.T) {
	RegisterRole("t_own", "p.own.write")
	rules, callers, lines := tableRules(), tableCallers(), strings.Fields(beforeOwnApp)
	require.Len(t, lines, len(rules))
	for i, rule := range rules {
		require.Len(t, lines[i], len(callers))
		for j, c := range callers {
			before := lines[i][j : j+1]
			marked, open := c, rule
			marked.OwnApp, open.OwnApp = true, true
			what := fmt.Sprintf("%+v %+v", rule, c)

			require.Equal(t, before, answer(rule, c), what)
			require.Equal(t, before, answer(rule, marked), "the mark helps on a route that does not name it: "+what)
			require.Equal(t, before, answer(open, c), "the route takes somebody without the mark: "+what)

			// The mark stands for the scope only: where users may not call, or need a role, it opens nothing.
			want := before
			if c.Kind == credential.User && c.App && c.User != "" && rule.AllowUser && !rule.Internal {
				want = "."
			}
			require.Equal(t, want, answer(open, marked), "a route for own applications: "+what)
		}
	}
}

func TestOwnApp_IsNoPermission(t *testing.T) {
	RegisterRole("t_own", "p.own.write")
	rule := Rule{Permission: "p.own.write", OwnApp: true}
	require.Equal(t, ".", answer(rule, credential.Caller{Kind: credential.User, User: "usr_1", Role: "t_own"}))
	for _, role := range []string{"", "t_own"} {
		require.Equal(t, "f", answer(rule, credential.Caller{Kind: credential.User, User: "usr_1", Role: role, App: true, OwnApp: true}))
	}
	require.Panics(t, func() { Require(rule) })
	require.Panics(t, func() { Require(Rule{OwnApp: true}) })
	require.NotPanics(t, func() { Require(Rule{AllowUser: true, OwnApp: true}) })
}
