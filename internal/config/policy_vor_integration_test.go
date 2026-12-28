//go:build integration

package config_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/iRavenIO/odin/pkg/testkit"
)

func TestPolicyOfVor_ItsOwnKeysOnly(t *testing.T) {
	e := testkit.Stack(t)
	vor, other := as(t, e, "vor"), as(t, e, "odin")
	for _, key := range []string{"odin-vor-streams", "odin-vor-receipt"} {
		sealed, err := vor.Seal(t.Context(), key, []byte("content"), "a")
		require.NoError(t, err, key)
		plain, err := vor.Open(t.Context(), key, sealed, "a")
		require.NoError(t, err, key)
		require.Equal(t, "content", string(plain))
		_, err = other.Open(t.Context(), key, sealed, "a")
		require.Error(t, err, key)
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
