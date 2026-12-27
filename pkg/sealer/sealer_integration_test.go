//go:build integration

package sealer_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/iRavenIO/odin/pkg/ids"
	"github.com/iRavenIO/odin/pkg/instance"
	"github.com/iRavenIO/odin/pkg/sealer"
	"github.com/iRavenIO/odin/pkg/testkit"
)

// as signs in with one product's policy, which dev/init/keyservice.sh made.
func as(t *testing.T, e *testkit.Env, product string) *sealer.Sealer {
	t.Helper()
	root, err := os.ReadFile(e.KeyServiceTokenFile())
	require.NoError(t, err)
	body, err := json.Marshal(map[string]any{"policies": []string{"odin-" + product}, "ttl": "5m"})
	require.NoError(t, err)
	req, err := http.NewRequest(http.MethodPost, e.Var("ODIN_KEYSERVICE_URL")+"/v1/auth/token/create", bytes.NewReader(body))
	require.NoError(t, err)
	req.Header.Set("X-Vault-Token", strings.TrimSpace(string(root)))
	res, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer func() { _ = res.Body.Close() }()
	var a struct {
		Auth struct {
			Token string `json:"client_token"`
		} `json:"auth"`
	}
	require.NoError(t, json.NewDecoder(res.Body).Decode(&a))
	file := filepath.Join(t.TempDir(), "token")
	require.NoError(t, os.WriteFile(file, []byte(a.Auth.Token), 0o600))
	s, err := sealer.OpenWithTokenFile(e.Var("ODIN_KEYSERVICE_URL"), file, e.Name())
	require.NoError(t, err)
	return s
}

func TestOpen_OtherProductsKey_Refused(t *testing.T) {
	e := testkit.Stack(t)
	ctx := context.Background()
	huginn, heimdall := as(t, e, "huginn"), as(t, e, "heimdall")
	sealed, err := huginn.Seal(ctx, "odin-huginn-providers", []byte("x"), "a/b")
	require.NoError(t, err)
	got, err := huginn.Open(ctx, "odin-huginn-providers", sealed, "a/b")
	require.NoError(t, err)
	require.Equal(t, "x", string(got))
	_, err = heimdall.Open(ctx, "odin-huginn-providers", sealed, "a/b")
	require.ErrorIs(t, err, sealer.ErrRefused)
}

func TestSettingsKey_OdinSealsTheProductOpens(t *testing.T) {
	e := testkit.Stack(t)
	ctx := context.Background()
	sealed, err := as(t, e, "odin").Seal(ctx, "odin-huginn-settings", []byte("x"), "settings/a")
	require.NoError(t, err)
	_, err = as(t, e, "huginn").Open(ctx, "odin-huginn-settings", sealed, "settings/a")
	require.NoError(t, err)
	_, err = as(t, e, "odin").Open(ctx, "odin-huginn-settings", sealed, "settings/a")
	require.ErrorIs(t, err, sealer.ErrRefused)
}

func TestMailAddress_EncryptOnly(t *testing.T) {
	e := testkit.Stack(t)
	ctx := context.Background()
	heimdall := as(t, e, "heimdall")
	sealed, err := heimdall.Seal(ctx, "odin-mail-address", []byte("a@example.com"), "mail")
	require.NoError(t, err)
	_, err = heimdall.Open(ctx, "odin-mail-address", sealed, "mail")
	require.ErrorIs(t, err, sealer.ErrRefused)
	got, err := as(t, e, "odin").Open(ctx, "odin-mail-address", sealed, "mail")
	require.NoError(t, err)
	require.Equal(t, "a@example.com", string(got))
}

// Two installations on one key service: what one sealed does not open for the other, by the policy and by the key.
func TestTwoInstallations_OneKeyService(t *testing.T) {
	e, ctx := testkit.Stack(t), context.Background()
	const key = "odin-odin-settings"
	raw, err := os.ReadFile(e.KeyServiceTokenFile())
	require.NoError(t, err)
	admin := func(method, path string, in, out any) {
		t.Helper()
		body, err := json.Marshal(in)
		require.NoError(t, err)
		req, err := http.NewRequest(method, e.Var("ODIN_KEYSERVICE_URL")+"/v1/"+path, bytes.NewReader(body))
		require.NoError(t, err)
		req.Header.Set("X-Vault-Token", strings.TrimSpace(string(raw)))
		res, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		defer func() { _ = res.Body.Close() }()
		require.Less(t, res.StatusCode, 300, "%s %s", method, path)
		if out != nil {
			require.NoError(t, json.NewDecoder(res.Body).Decode(out))
		}
	}
	type installation struct {
		name  instance.Name
		token string
	}
	start := func() installation {
		id := ids.New("tst")
		name, err := instance.Parse("t" + id[len(id)-14:])
		require.NoError(t, err)
		mount := name.TransitMount()
		admin("POST", "sys/mounts/"+mount, map[string]string{"type": "transit"}, nil)
		t.Cleanup(func() { admin("DELETE", "sys/mounts/"+mount, nil, nil) })
		admin("POST", mount+"/keys/"+key, struct{}{}, nil)
		policy := "sys/policies/acl/" + name.String()
		admin("PUT", policy, map[string]string{"policy": `path "` + mount + `/*" { capabilities = ["update"] }`}, nil)
		t.Cleanup(func() { admin("DELETE", policy, nil, nil) })
		var a struct {
			Auth struct {
				Token string `json:"client_token"`
			} `json:"auth"`
		}
		admin("POST", "auth/token/create", map[string]any{"policies": []string{name.String()}, "ttl": "5m"}, &a)
		file := filepath.Join(t.TempDir(), "token")
		require.NoError(t, os.WriteFile(file, []byte(a.Auth.Token), 0o600))
		return installation{name, file}
	}
	as := func(who installation, where instance.Name) *sealer.Sealer {
		s, err := sealer.OpenWithTokenFile(e.Var("ODIN_KEYSERVICE_URL"), who.token, where)
		require.NoError(t, err)
		return s
	}
	north, south := start(), start()
	sealed, err := as(north, north.name).Seal(ctx, key, []byte("x"), "a/b")
	require.NoError(t, err)
	got, err := as(north, north.name).Open(ctx, key, sealed, "a/b")
	require.NoError(t, err)
	require.Equal(t, "x", string(got))
	_, err = as(south, south.name).Open(ctx, key, sealed, "a/b")
	require.ErrorIs(t, err, sealer.ErrOpen, "by the key")
	_, err = as(south, north.name).Open(ctx, key, sealed, "a/b")
	require.ErrorIs(t, err, sealer.ErrRefused, "by the policy")
	_, err = as(south, e.Name()).Open(ctx, key, sealed, "a/b")
	require.ErrorIs(t, err, sealer.ErrRefused, "the mount of the development stack")
}
