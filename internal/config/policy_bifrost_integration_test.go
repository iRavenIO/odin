//go:build integration

package config_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/iRavenIO/odin/pkg/sealer"
	"github.com/iRavenIO/odin/pkg/testkit"
)

func TestPolicyOfBifrost_OnlyTheGateHoldsItsKeys(t *testing.T) {
	e := testkit.Stack(t)
	gate, odin := as(t, e, "bifrost-gate"), as(t, e, "odin")
	others := map[string]*sealer.Sealer{"odin": odin}
	for _, policy := range []string{"heimdall", "huginn", "saga", "muninn", "vor", "forseti-effective", "brokkr-sign", "sleipnir-work"} {
		others[policy] = as(t, e, policy)
	}
	ctx, content := t.Context(), []byte("content")
	for _, key := range []string{"odin-bifrost-tokens", "odin-bifrost-apps", "odin-bifrost-held", "odin-bifrost-rows", "odin-bifrost-signing",
		"odin-bifrost-surfaces"} {
		sealed, err := gate.Seal(ctx, key, content, "a")
		require.NoError(t, err, key)
		plain, err := gate.Open(ctx, key, sealed, "a")
		require.NoError(t, err, key)
		require.Equal(t, content, plain)
		for policy, other := range others {
			_, err = other.Open(ctx, key, sealed, "a")
			require.ErrorIs(t, err, sealer.ErrRefused, "%s with %s", policy, key)
			_, err = other.Seal(ctx, key, content, "a")
			require.ErrorIs(t, err, sealer.ErrRefused, "%s with %s", policy, key)
		}
	}
	// Odin seals a setting of Bifröst, and the gate opens it and cannot seal one.
	sealed, err := odin.Seal(ctx, "odin-bifrost-settings", content, "a")
	require.NoError(t, err)
	plain, err := gate.Open(ctx, "odin-bifrost-settings", sealed, "a")
	require.NoError(t, err)
	require.Equal(t, content, plain)
	_, err = gate.Seal(ctx, "odin-bifrost-settings", content, "a")
	require.ErrorIs(t, err, sealer.ErrRefused)
	for _, key := range []string{"odin-brokkr-signing", "odin-heimdall-signing", "odin-odin-settings"} {
		_, err = gate.Seal(ctx, key, content, "a")
		require.ErrorIs(t, err, sealer.ErrRefused, key)
	}
}
