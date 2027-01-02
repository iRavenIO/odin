package config

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/iRavenIO/odin/internal/publish"
	"github.com/iRavenIO/odin/pkg/cache"
	"github.com/iRavenIO/odin/pkg/credential"
	"github.com/iRavenIO/odin/pkg/testkit"
)

// For the owner too, a product that is off has an empty list, and one that says nothing of its roles has none.
func TestMyProducts_OffAndUnknown(t *testing.T) {
	c := testkit.Cache(testkit.Clock(time.Now()))
	for key, value := range map[string]string{
		cache.Key("odin", "install"): `{"v":1,"state":"installed","products":["heimdall","odin"]}`,
		publish.ProductsKey:          `{"forseti":{"enabled":false},"brokkr":{"enabled":true},"bifrost":{"enabled":false},"dagr":{"enabled":false},"mimir":{"enabled":false}}`,
	} {
		require.NoError(t, c.Set(t.Context(), key, value, 0))
	}
	ctx := credential.With(t.Context(), credential.Caller{Kind: credential.User, User: "usr_1", Role: "owner"})
	w := httptest.NewRecorder()
	require.NoError(t, (&Service{Cache: c}).myProducts(w, httptest.NewRequestWithContext(ctx, http.MethodGet, "/", nil)))
	require.Equal(t, "private, no-store", w.Header().Get("Cache-Control"))
	var got struct{ Products map[string]json.RawMessage }
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &got))
	require.JSONEq(t, `{"installed":true}`, string(got.Products["brokkr"]), "its entry does not say what a role holds")
	require.JSONEq(t, `{"installed":false}`, string(got.Products["saga"]))

	held := []string{"odin.settings.read"}
	require.Equal(t, &[]string{}, show(false, held, true).Use)
	require.Equal(t, &held, show(true, held, true).Use)
	require.Nil(t, show(false, nil, false).Use)
}
