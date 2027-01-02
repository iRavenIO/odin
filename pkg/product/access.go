package product

import (
	"slices"
)

// Access says what there is to hold in a product, and who holds it. Package authz registers it, so a product keeps no list of
// its own beside it.
type Access struct {
	// Roles has the permissions of each role.
	Roles map[string][]string
	// Grants has the permissions that one member of a role may hold and another not.
	Grants map[string][]string
	// Users are the scopes of the routes that every signed-in person may call, such as huginn.call. Another application or a key
	// needs the scope.
	Users []string
}

// Permissions are all permissions of the roles and of the grants, by name.
func (a Access) Permissions() []string {
	var all []string
	for _, of := range []map[string][]string{a.Roles, a.Grants} {
		for _, permissions := range of {
			all = append(all, permissions...)
		}
	}
	slices.Sort(all)
	return slices.Compact(all)
}

// ladder gives each role what the one before it holds and something more: reader, developer, admin, owner.
func ladder(reader, developer, admin, owner []string) map[string][]string {
	out := map[string][]string{"reader": reader}
	out["developer"] = slices.Concat(reader, developer)
	out["admin"] = slices.Concat(out["developer"], admin)
	out["owner"] = slices.Concat(out["admin"], owner)
	return out
}
