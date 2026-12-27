package authz

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/iRavenIO/odin/pkg/credential"
)

// The role of the user a key names is for rules of a product. It opens no route, whatever the form of the rule.
func TestRule_ActingRoleOpensNothing(t *testing.T) {
	RegisterRole("t_acting", "p.act.write", "p.act.read")
	forms := 0
	for _, permission := range []string{"", "p.act.write"} {
		for _, userScope := range []string{"", "p.user", credential.OpenID} {
			for bits := range 8 {
				rule := Rule{Permission: permission, UserScope: userScope,
					AllowUser: bits&1 != 0, AllowAnonymous: bits&2 != 0, Internal: bits&4 != 0}
				for _, scopes := range [][]string{nil, {"act_for_user"}, {"p.user"}, {"p.act.write"}} {
					for _, user := range []string{"", "usr_1"} {
						c := credential.Caller{Kind: credential.Key, User: user, Scopes: scopes}
						without := rule.Decide(c)
						c.ActingRole = "t_acting"
						require.Equal(t, without, rule.Decide(c), fmt.Sprintf("%+v %+v", rule, c))
						forms++
					}
				}
			}
		}
	}
	require.Equal(t, 2*3*8*4*2, forms)
}
