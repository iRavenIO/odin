//go:build integration

package config_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/iRavenIO/odin/pkg/sealer"
	"github.com/iRavenIO/odin/pkg/testkit"
)

func TestPolicyOfDagr_OneServiceSealsAndBothOpen(t *testing.T) {
	e := testkit.Stack(t)
	api, tick := with(t, e, "DEV_DAGR_API_TOKEN_FILE"), with(t, e, "DEV_DAGR_TICK_TOKEN_FILE")
	odin := as(t, e, "odin")
	ctx, content := t.Context(), []byte("content")

	sealed, err := api.Seal(ctx, "odin-dagr-what", content, "a")
	require.NoError(t, err)
	for name, service := range map[string]*sealer.Sealer{"dagr-api": api, "dagr-tick": tick} {
		plain, err := service.Open(ctx, "odin-dagr-what", sealed, "a")
		require.NoError(t, err, name)
		require.Equal(t, content, plain, name)
	}
	_, err = tick.Seal(ctx, "odin-dagr-what", content, "a")
	require.ErrorIs(t, err, sealer.ErrRefused, "the service that fires never seals")

	others := map[string]*sealer.Sealer{"odin": odin}
	for _, policy := range []string{"heimdall", "huginn", "saga", "muninn", "vor", "gleipnir", "bifrost-gate", "sleipnir-work"} {
		others[policy] = as(t, e, policy)
	}
	for policy, other := range others {
		_, err = other.Open(ctx, "odin-dagr-what", sealed, "a")
		require.ErrorIs(t, err, sealer.ErrRefused, policy)
		_, err = other.Seal(ctx, "odin-dagr-what", content, "a")
		require.ErrorIs(t, err, sealer.ErrRefused, policy)
	}

	// The secret of a hook: the service that answers seals it and cannot read it back.
	sealed, err = api.Seal(ctx, "odin-dagr-hooks", content, "a")
	require.NoError(t, err)
	plain, err := tick.Open(ctx, "odin-dagr-hooks", sealed, "a")
	require.NoError(t, err)
	require.Equal(t, content, plain)
	_, err = api.Open(ctx, "odin-dagr-hooks", sealed, "a")
	require.ErrorIs(t, err, sealer.ErrRefused)
	_, err = tick.Seal(ctx, "odin-dagr-hooks", content, "a")
	require.ErrorIs(t, err, sealer.ErrRefused)
	for policy, other := range others {
		_, err = other.Open(ctx, "odin-dagr-hooks", sealed, "a")
		require.ErrorIs(t, err, sealer.ErrRefused, policy)
		_, err = other.Seal(ctx, "odin-dagr-hooks", content, "a")
		require.ErrorIs(t, err, sealer.ErrRefused, policy)
	}

	// Odin seals a setting of Dagr, and both services open it and cannot seal one.
	sealed, err = odin.Seal(ctx, "odin-dagr-settings", content, "a")
	require.NoError(t, err)
	for name, service := range map[string]*sealer.Sealer{"dagr-api": api, "dagr-tick": tick} {
		plain, err := service.Open(ctx, "odin-dagr-settings", sealed, "a")
		require.NoError(t, err, name)
		require.Equal(t, content, plain, name)
		_, err = service.Seal(ctx, "odin-dagr-settings", content, "a")
		require.ErrorIs(t, err, sealer.ErrRefused, name)
		for _, key := range []string{"odin-sleipnir-runs", "odin-heimdall-signing", "odin-odin-settings"} {
			_, err = service.Seal(ctx, key, content, "a")
			require.ErrorIs(t, err, sealer.ErrRefused, "%s with %s", name, key)
		}
	}
}

func TestPolicyOfDagr_AValueOpensOnlyInItsOwnPlace(t *testing.T) {
	e := testkit.Stack(t)
	api, tick := with(t, e, "DEV_DAGR_API_TOKEN_FILE"), with(t, e, "DEV_DAGR_TICK_TOKEN_FILE")
	ctx, content := t.Context(), []byte("content")

	sealed, err := api.Seal(ctx, "odin-dagr-what", content, "dagr/schedule/sch_1/what/1")
	require.NoError(t, err)
	plain, err := tick.Open(ctx, "odin-dagr-what", sealed, "dagr/schedule/sch_1/what/1")
	require.NoError(t, err)
	require.Equal(t, content, plain)
	for _, place := range []string{"dagr/schedule/sch_2/what/1", "dagr/schedule/sch_1/what/2"} {
		_, err = tick.Open(ctx, "odin-dagr-what", sealed, place)
		require.Error(t, err, place)
	}
}
