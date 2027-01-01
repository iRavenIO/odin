//go:build integration

package config_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/iRavenIO/odin/pkg/sealer"
	"github.com/iRavenIO/odin/pkg/testkit"
)

func TestPolicyOfSleipnir_OnlyTheWorkerOpensACredential(t *testing.T) {
	e := testkit.Stack(t)
	api, work := with(t, e, "DEV_SLEIPNIR_API_TOKEN_FILE"), with(t, e, "DEV_SLEIPNIR_WORK_TOKEN_FILE")
	odin, brokkr := as(t, e, "odin"), with(t, e, "DEV_BROKKR_SIGN_TOKEN_FILE")
	ctx, content := t.Context(), []byte("content")

	var sealed string
	var plain []byte
	var err error
	// The one that answers requests seals the first credential of a run, and the worker each one that it renewed.
	for _, by := range []*sealer.Sealer{api, work} {
		sealed, err = by.Seal(ctx, "odin-sleipnir-credentials", content, "a")
		require.NoError(t, err)
		plain, err = work.Open(ctx, "odin-sleipnir-credentials", sealed, "a")
		require.NoError(t, err)
		require.Equal(t, content, plain)
		for _, other := range []*sealer.Sealer{api, odin, brokkr} {
			_, err = other.Open(ctx, "odin-sleipnir-credentials", sealed, "a")
			require.ErrorIs(t, err, sealer.ErrRefused)
		}
	}
	for _, other := range []*sealer.Sealer{odin, brokkr} {
		_, err = other.Seal(ctx, "odin-sleipnir-credentials", content, "a")
		require.ErrorIs(t, err, sealer.ErrRefused)
	}

	for _, by := range []*sealer.Sealer{api, work} {
		sealed, err = by.Seal(ctx, "odin-sleipnir-runs", content, "a")
		require.NoError(t, err)
		for _, reader := range []*sealer.Sealer{api, work} {
			plain, err = reader.Open(ctx, "odin-sleipnir-runs", sealed, "a")
			require.NoError(t, err)
			require.Equal(t, content, plain)
		}
		for _, other := range []*sealer.Sealer{odin, brokkr} {
			_, err = other.Open(ctx, "odin-sleipnir-runs", sealed, "a")
			require.ErrorIs(t, err, sealer.ErrRefused)
		}
	}

	sealed, err = odin.Seal(ctx, "odin-sleipnir-settings", content, "a")
	require.NoError(t, err)
	for _, own := range []*sealer.Sealer{api, work} {
		plain, err = own.Open(ctx, "odin-sleipnir-settings", sealed, "a")
		require.NoError(t, err)
		require.Equal(t, content, plain)
		_, err = own.Seal(ctx, "odin-sleipnir-settings", content, "a")
		require.ErrorIs(t, err, sealer.ErrRefused)
	}
}
