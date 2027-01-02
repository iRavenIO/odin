package authz

import (
	"slices"

	"github.com/iRavenIO/odin/pkg/credential"
	"github.com/iRavenIO/odin/pkg/product"
)

// RegisterProducts adds to the roles what the table of package product says for these products, or for every product without a
// name. A product whose entry says nothing yet registers its own list with RegisterRole. An unknown name stops the program.
func RegisterProducts(names ...string) {
	for _, name := range names {
		if !slices.ContainsFunc(product.All(), func(p product.Product) bool { return p.Name == name && p.Access != nil }) {
			panic("authz: the table of products does not say what a role holds in " + name)
		}
	}
	for _, p := range product.All() {
		if p.Access == nil || len(names) > 0 && !slices.Contains(names, p.Name) {
			continue
		}
		for role, permissions := range p.Access.Roles {
			RegisterRole(role, permissions...)
		}
		for role, permissions := range p.Access.Grants {
			RegisterGrant(role, permissions...)
		}
	}
}

// HeldIn lists what the caller holds in a product, by name. It is false when the entry of the product does not say what there is
// to hold, which is not the same as nothing. What a manager holds for one thing stands with the thing, behind a colon. Another
// application has no role, so of a permission it holds nothing: for it only the scopes of the routes of a person count.
// It asks the same rules as a route does. A route still decides each call by itself.
func HeldIn(c credential.Caller, p product.Product) ([]string, bool) {
	if p.Access == nil {
		return nil, false
	}
	held := []string{}
	for _, permission := range p.Access.Permissions() {
		if (Rule{Permission: permission}).Decide(c) == nil {
			held = append(held, permission)
			continue
		}
		for _, thing := range narrow(c, permission) {
			held = append(held, permission+":"+thing)
		}
	}
	for _, scope := range p.Access.Users {
		if (Rule{AllowUser: true, UserScope: scope}).Decide(c) == nil {
			held = append(held, scope)
		}
	}
	slices.Sort(held)
	return slices.Compact(held), true
}
