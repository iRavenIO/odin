//go:build integration

package config_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/iRavenIO/odin/pkg/sealer"
	"github.com/iRavenIO/odin/pkg/testkit"
)

func TestPolicyOfMimir_OneServiceOpensTheSigningKey(t *testing.T) {
	e := testkit.Stack(t)
	door, api := with(t, e, "DEV_MIMIR_DOOR_TOKEN_FILE"), with(t, e, "DEV_MIMIR_API_TOKEN_FILE")
	odin := as(t, e, "odin")
	ctx, content := t.Context(), []byte("content")

	sealed, err := door.Seal(ctx, "odin-mimir-signing", content, "a")
	require.NoError(t, err)
	plain, err := door.Open(ctx, "odin-mimir-signing", sealed, "a")
	require.NoError(t, err)
	require.Equal(t, content, plain)

	others := map[string]*sealer.Sealer{"mimir-api": api, "odin": odin}
	for _, policy := range []string{"heimdall", "huginn", "saga", "muninn", "vor", "forseti-effective", "brokkr-sign", "bifrost-gate"} {
		others[policy] = as(t, e, policy)
	}
	for policy, other := range others {
		_, err = other.Open(ctx, "odin-mimir-signing", sealed, "a")
		require.ErrorIs(t, err, sealer.ErrRefused, policy)
		_, err = other.Seal(ctx, "odin-mimir-signing", content, "a")
		require.ErrorIs(t, err, sealer.ErrRefused, policy)
	}

	// Odin seals a setting of Mímir, and both services open it and cannot seal one.
	sealed, err = odin.Seal(ctx, "odin-mimir-settings", content, "a")
	require.NoError(t, err)
	for name, service := range map[string]*sealer.Sealer{"mimir-door": door, "mimir-api": api} {
		plain, err := service.Open(ctx, "odin-mimir-settings", sealed, "a")
		require.NoError(t, err, name)
		require.Equal(t, content, plain, name)
		_, err = service.Seal(ctx, "odin-mimir-settings", content, "a")
		require.ErrorIs(t, err, sealer.ErrRefused, name)
		for _, key := range []string{"odin-forseti-signing", "odin-heimdall-signing", "odin-odin-settings"} {
			_, err = service.Seal(ctx, key, content, "a")
			require.ErrorIs(t, err, sealer.ErrRefused, "%s with %s", name, key)
		}
	}
}
