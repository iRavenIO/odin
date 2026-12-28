//go:build integration

package config_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/iRavenIO/odin/pkg/sealer"
	"github.com/iRavenIO/odin/pkg/testkit"
)

func TestPolicyOfVor_ItsOwnKeysOnly(t *testing.T) {
	e := testkit.Stack(t)
	vor, other := as(t, e, "vor"), as(t, e, "odin")
	others := map[string]*sealer.Sealer{"odin": other}
	for _, policy := range []string{"heimdall", "huginn", "saga", "muninn", "forseti-effective", "forseti-documents", "brokkr-sign", "brokkr-library"} {
		others[policy] = as(t, e, policy)
	}
	for _, key := range []string{"odin-vor-streams", "odin-vor-receipt", "odin-vor-persons"} {
		sealed, err := vor.Seal(t.Context(), key, []byte("content"), "a")
		require.NoError(t, err, key)
		plain, err := vor.Open(t.Context(), key, sealed, "a")
		require.NoError(t, err, key)
		require.Equal(t, "content", string(plain))
		for policy, s := range others {
			_, err = s.Open(t.Context(), key, sealed, "a")
			require.ErrorIs(t, err, sealer.ErrRefused, "%s with %s", policy, key)
			_, err = s.Seal(t.Context(), key, []byte("content"), "a")
			require.ErrorIs(t, err, sealer.ErrRefused, "%s with %s", policy, key)
		}
	}
	// Odin seals a setting of Vör, and Vör opens it.
	sealed, err := other.Seal(t.Context(), "odin-vor-settings", []byte("content"), "a")
	require.NoError(t, err)
	plain, err := vor.Open(t.Context(), "odin-vor-settings", sealed, "a")
	require.NoError(t, err)
	require.Equal(t, "content", string(plain))
	_, err = vor.Seal(t.Context(), "odin-vor-settings", []byte("content"), "a")
	require.Error(t, err)
	for _, key := range []string{"odin-muninn-spaces", "odin-huginn-providers", "odin-heimdall-signing", "odin-odin-settings"} {
		_, err := vor.Seal(t.Context(), key, []byte("content"), "a")
		require.Error(t, err, key)
	}
}
