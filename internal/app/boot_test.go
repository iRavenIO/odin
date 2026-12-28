package app

import (
	"os"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/iRavenIO/odin/pkg/install"
)

func TestBoot_NameAndProducts(t *testing.T) {
	for _, n := range []string{"ODIN_BASE_URL", "ODIN_TENANT_ID", "ODIN_ODIN_DB_URL", "ODIN_CACHE_URL", "ODIN_QUEUE_URL",
		"ODIN_KEYSERVICE_URL", "ODIN_KEYSERVICE_ROLE"} {
		t.Setenv(n, "x")
	}
	t.Setenv("ODIN_PRODUCTS", "")
	require.NoError(t, os.Unsetenv("ODIN_PRODUCTS"))
	t.Setenv("ODIN_NAME", "")
	_, err := readBoot()
	require.ErrorContains(t, err, "missing boot settings: ODIN_NAME")
	t.Setenv("ODIN_NAME", "North")
	_, err = readBoot()
	require.ErrorContains(t, err, "ODIN_NAME")

	t.Setenv("ODIN_NAME", "north")
	b, err := readBoot()
	require.NoError(t, err)
	require.Equal(t, install.Default, b.products)
	require.Empty(t, b.named, "every stream is made, also that of a product that has no release yet")
	require.Equal(t, []string{"north_odin", "north_huginn", "north_saga"}, (&app{boot: b}).traceDatabases())

	t.Setenv("ODIN_PRODUCTS", "saga, odin")
	b, err = readBoot()
	require.NoError(t, err)
	require.Equal(t, []string{"heimdall", "odin", "saga"}, b.products)
	require.Equal(t, b.products, b.named)
	require.Equal(t, []string{"north_odin", "north_saga"}, (&app{boot: b}).traceDatabases())
	t.Setenv("ODIN_PRODUCTS", "odin,heimdall,vor")
	b, err = readBoot()
	require.NoError(t, err)
	require.Equal(t, []string{"heimdall", "odin", "vor"}, b.products)
	require.Equal(t, []string{"north_odin", "north_vor"}, (&app{boot: b}).traceDatabases())
	require.Equal(t, b.products, b.named)
	for _, bad := range []string{"", "odin,", "loki", "Saga"} {
		t.Setenv("ODIN_PRODUCTS", bad)
		_, err = readBoot()
		require.ErrorContains(t, err, "ODIN_PRODUCTS", bad)
	}
}
