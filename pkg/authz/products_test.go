package authz_test

import (
	"slices"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/iRavenIO/odin/pkg/authz"
	"github.com/iRavenIO/odin/pkg/credential"
	"github.com/iRavenIO/odin/pkg/product"
)

// What HeldIn lists is what the routes let the caller do.
func TestHeldIn_WhatTheCallerHolds(t *testing.T) {
	p := product.Product{Name: "held", Access: &product.Access{
		Roles:  map[string][]string{"held_reader": {"held.a.read"}, "held_owner": {"held.a.write", "held.a.read", "odin.settings.write"}},
		Grants: map[string][]string{"held_reader": {"held.b.read", "held.c.read"}},
		Users:  []string{"held.call", "held.talk"},
	}}
	for role, permissions := range p.Access.Roles {
		authz.RegisterRole(role, permissions...)
	}
	for role, permissions := range p.Access.Grants {
		authz.RegisterGrant(role, permissions...)
	}
	person := func(role string, rights ...string) credential.Caller {
		return credential.Caller{Kind: credential.User, User: "usr_1", Role: role, Rights: rights}
	}
	app := credential.Caller{Kind: credential.User, User: "usr_1", App: true, Scopes: []string{"openid", "held.call", "held.a.read", "other.call"}}
	own := app
	own.OwnApp, own.Scopes = true, nil
	for name, one := range map[string]struct {
		caller credential.Caller
		want   []string
	}{
		"an owner":                       {person("held_owner"), []string{"held.a.read", "held.a.write", "held.call", "held.talk", "odin.settings.write"}},
		"a reader":                       {person("held_reader"), []string{"held.a.read", "held.call", "held.talk"}},
		"a reader with one grant":        {person("held_reader", "held.b.read"), []string{"held.a.read", "held.b.read", "held.call", "held.talk"}},
		"a person without a role":        {person(""), []string{"held.call", "held.talk"}},
		"a grant that the role has not":  {person("held_owner", "held.b.read"), []string{"held.a.read", "held.a.write", "held.call", "held.talk", "odin.settings.write"}},
		"a manager with a right for one": {person(authz.Manager, "odin.settings.write:huginn.test.timeout"), []string{"held.call", "held.talk", "odin.settings.write:huginn.test.timeout"}},
		"an app with fewer scopes":       {app, []string{"held.call"}},
		"an app of the installation":     {own, []string{}},
		"nobody":                         {credential.Caller{Kind: credential.Anonymous}, []string{}},
	} {
		got, known := authz.HeldIn(one.caller, p)
		require.True(t, known, name)
		require.Equal(t, one.want, got, name)
	}
	got, known := authz.HeldIn(person("held_owner"), product.Product{Name: "held"})
	require.False(t, known)
	require.Nil(t, got)
}

func TestRegisterProducts(t *testing.T) {
	require.Panics(t, func() { authz.RegisterProducts("nothing") })
	unknown := slices.IndexFunc(product.All(), func(p product.Product) bool { return p.Access == nil && !p.Front })
	if unknown >= 0 {
		require.Panics(t, func() { authz.RegisterProducts(product.All()[unknown].Name) })
	}
	authz.RegisterProducts("odin")
	require.True(t, authz.RoleHolds("owner", "odin.resources.write"))
	require.False(t, authz.RoleHolds("admin", "odin.resources.write"))
}
