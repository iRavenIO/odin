package instance

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestParse(t *testing.T) {
	for _, good := range []string{"a", "north", "n0rth2", "abcdefghijklmnop", "dev"} {
		n, err := Parse(good)
		require.NoError(t, err, good)
		require.Equal(t, good, n.String())
		require.NoError(t, n.Check())
	}
	for _, bad := range []string{"", "abcdefghijklmnopq", "2north", "North", "no-rth", "no_rth", "no:rth", "north\n", "nörth", "../x", "a*"} {
		n, err := Parse(bad)
		require.ErrorContains(t, err, "ODIN_NAME", bad)
		require.Error(t, n.Check())
	}
}

func TestParse_RefusesTheNamesOfTheStores(t *testing.T) {
	for _, name := range []string{"default", "system", "information_schema", "INFORMATION_SCHEMA", "admin", "root", "sys",
		"$SYS", "$G", "rustfsadmin", "minioadmin", "all", "any", "none",
		"odin", "heimdall", "huginn", "saga", "muninn", "vor", "forseti", "brokkr", "bifrost", "sleipnir", "gleipnir", "dagr", "mimir"} {
		n, err := Parse(name)
		require.ErrorContains(t, err, "ODIN_NAME must not be", name)
		require.Error(t, n.Check())
	}
}

func TestParts(t *testing.T) {
	parts := func(name string) []string {
		n, err := Parse(name)
		require.NoError(t, err)
		return []string{n.CachePrefix(), n.Database("huginn"), n.TransitMount(), n.SignInPath()}
	}
	require.Equal(t, []string{"north:", "north_huginn", "north-transit", "auth/north-kubernetes"}, parts("north"))
	require.Equal(t, []string{"", "huginn", "transit", "auth/kubernetes"}, parts("dev"))
}
