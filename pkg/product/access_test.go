package product

import (
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestAccess_EachListIsWhole(t *testing.T) {
	for _, p := range all {
		if p.Access == nil {
			continue
		}
		require.False(t, p.Front, p.Name)
		require.NotEmpty(t, p.Access.Permissions(), p.Name)
		for role, permissions := range p.Access.Roles {
			require.Empty(t, twice(permissions), "%s in %s", role, p.Name)
			require.NotEqual(t, "manager", role, "a manager holds only the rights of the list")
		}
		for _, name := range slices.Concat(p.Access.Permissions(), p.Access.Users) {
			require.True(t, strings.HasPrefix(name, p.Name+"."), name)
		}
	}
}

// What a role may do in Odin. A change here is a change of what people may do.
func TestAccess_OfOdin(t *testing.T) {
	read := []string{"odin.settings.read", "odin.events.read", "odin.webhooks.read", "odin.alerts.read"}
	admin := slices.Concat(read, []string{"odin.settings.write", "odin.documents.write", "odin.webhooks.write", "odin.alerts.write"})
	want := map[string][]string{"reader": read, "developer": append(slices.Clone(read), "odin.webhooks.write"), "admin": admin,
		"owner": append(slices.Clone(admin), "odin.resources.write")}
	i := slices.IndexFunc(all, func(p Product) bool { return p.Name == "odin" })
	require.Len(t, all[i].Access.Roles, len(want))
	for role, permissions := range want {
		require.ElementsMatch(t, permissions, all[i].Access.Roles[role], role)
	}
	require.Empty(t, all[i].Access.Grants)
}
