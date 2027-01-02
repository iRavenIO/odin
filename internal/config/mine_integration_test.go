//go:build integration

package config_test

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/iRavenIO/odin/internal/publish"
	"github.com/iRavenIO/odin/pkg/cache"
	"github.com/iRavenIO/odin/pkg/install"
)

func TestMyProducts(t *testing.T) {
	const route = "/odin/v1/me/products"
	w, ctx := newWeb(t), context.Background()
	entry := cache.Key("odin", "install")
	set := func(key string, value any) {
		t.Helper()
		b, err := json.Marshal(value)
		require.NoError(t, err)
		require.NoError(t, w.cache.Set(ctx, key, string(b), 0))
	}
	for _, key := range []string{entry, publish.ProductsKey} {
		was, there, err := w.cache.Get(ctx, key)
		require.NoError(t, err)
		t.Cleanup(func() {
			if there {
				require.NoError(t, w.cache.Set(ctx, key, was, 0))
				return
			}
			require.NoError(t, w.cache.Del(ctx, key))
		})
	}
	state := install.State{Form: install.Form, State: install.Installed, Products: []string{"heimdall", "odin", "huginn", "gleipnir"}}
	switches := map[string]map[string]bool{"forseti": {"enabled": true}, "brokkr": {"enabled": false}, "bifrost": {"enabled": false},
		"dagr": {"enabled": false}, "mimir": {"enabled": false}}
	set(entry, state)
	set(publish.ProductsKey, switches)

	type one struct {
		Installed bool
		Use       *[]string
	}
	asks := func(credential string) map[string]one {
		t.Helper()
		a := w.call(t, credential, "GET", route, "")
		require.Equal(t, 200, a.Status, a.Body)
		var out struct{ Products map[string]one }
		require.NoError(t, json.Unmarshal([]byte(a.Body), &out))
		return out.Products
	}
	read := []string{"odin.alerts.read", "odin.events.read", "odin.settings.read", "odin.webhooks.read"}
	for name, who := range map[string]struct {
		credential string
		want       []string
	}{
		"owner": {w.owner, []string{"odin.alerts.read", "odin.alerts.write", "odin.documents.write", "odin.events.read", "odin.resources.write",
			"odin.settings.read", "odin.settings.write", "odin.webhooks.read", "odin.webhooks.write"}},
		"developer": {w.as(t, "developer"), append(read[:4:4], "odin.webhooks.write")},
		"reader":    {w.as(t, "reader"), read},
		"manager":   {w.manager(t, "odin.settings.read:"+timeout), []string{"odin.settings.read:" + timeout}},
		"no role":   {w.issuer.Token(t, nil), []string{}},
		"app":       {w.issuer.AppToken(t, map[string]any{"role": "owner"}, "openid", "odin.settings.read"), []string{}},
	} {
		got := asks(who.credential)
		require.Equal(t, &who.want, got["odin"].Use, name)
		for product, installed := range map[string]bool{"heimdall": true, "odin": true, "huginn": true, "gleipnir": true, "forseti": true,
			"vor": false, "saga": false, "brokkr": false, "dagr": false} {
			require.Contains(t, got, product)
			require.Equal(t, installed, got[product].Installed, product)
		}
		require.NotContains(t, got, "yggdrasil")
	}
	// An app that the owner marked as own needs no scope.
	asks(w.issuer.AppToken(t, map[string]any{"own_app": true}))

	require.Equal(t, 401, w.call(t, "", "GET", route, "").Status)
	require.Equal(t, 403, w.call(t, w.issuer.AppToken(t, nil, "email"), "GET", route, "").Status)
	require.Equal(t, 403, w.call(t, w.issuer.Key(t, "odin.settings.read"), "GET", route, "").Status)

	// A record that is missing or broken never means that a product is not there.
	for key, good := range map[string]any{entry: state, publish.ProductsKey: switches} {
		for _, broken := range []string{"", "nonsense", "{}"} {
			require.NoError(t, w.cache.Del(ctx, key))
			if broken != "" {
				require.NoError(t, w.cache.Set(ctx, key, broken, 0))
			}
			a := w.call(t, w.owner, "GET", route, "")
			require.Equal(t, 503, a.Status, "%s %q: %s", key, broken, a.Body)
			require.NotContains(t, a.Body, "installed\":")
		}
		set(key, good)
	}
	asks(w.owner)
}
