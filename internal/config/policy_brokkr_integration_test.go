//go:build integration

package config_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/iRavenIO/odin/pkg/sealer"
	"github.com/iRavenIO/odin/pkg/testkit"
)

func TestPolicyOfBrokkr_TheSigningKeyAndTheBundlesApart(t *testing.T) {
	e := testkit.Stack(t)
	sign, library := with(t, e, "DEV_BROKKR_SIGN_TOKEN_FILE"), with(t, e, "DEV_BROKKR_LIBRARY_TOKEN_FILE")
	odin, forseti := as(t, e, "odin"), with(t, e, "DEV_FORSETI_EFFECTIVE_TOKEN_FILE")
	for key, c := range map[string]struct{ may, mayNot *sealer.Sealer }{
		"odin-brokkr-signing": {sign, library},
		"odin-brokkr-bundles": {library, sign},
	} {
		sealed, err := c.may.Seal(t.Context(), key, []byte("content"), "a")
		require.NoError(t, err, key)
		plain, err := c.may.Open(t.Context(), key, sealed, "a")
		require.NoError(t, err, key)
		require.Equal(t, "content", string(plain))
		for _, other := range []*sealer.Sealer{c.mayNot, odin, forseti} {
			_, err = other.Open(t.Context(), key, sealed, "a")
			require.ErrorIs(t, err, sealer.ErrRefused, key)
			_, err = other.Seal(t.Context(), key, []byte("content"), "a")
			require.ErrorIs(t, err, sealer.ErrRefused, key)
		}
	}
	sealed, err := odin.Seal(t.Context(), "odin-brokkr-settings", []byte("content"), "a")
	require.NoError(t, err)
	for _, own := range []*sealer.Sealer{sign, library} {
		plain, err := own.Open(t.Context(), "odin-brokkr-settings", sealed, "a")
		require.NoError(t, err)
		require.Equal(t, "content", string(plain))
		_, err = own.Seal(t.Context(), "odin-brokkr-settings", []byte("content"), "a")
		require.ErrorIs(t, err, sealer.ErrRefused)
	}
}
