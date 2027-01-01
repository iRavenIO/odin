package install_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/iRavenIO/odin/pkg/cache"
	"github.com/iRavenIO/odin/pkg/clock"
	"github.com/iRavenIO/odin/pkg/install"
	"github.com/iRavenIO/odin/pkg/testkit"
)

// The entry of an Odin from before the list says nothing about a product, and then it is on.
func TestOn(t *testing.T) {
	c := testkit.Cache(testkit.Clock(clock.System{}.Now()))
	r := install.NewReader(c, clock.System{})
	for entry, want := range map[string]bool{
		`{"v":1,"state":"setup"}`: true,
		`{"v":1,"state":"setup","products":["heimdall","odin","saga"]}`:   true,
		`{"v":1,"state":"setup","products":["heimdall","odin","huginn"]}`: false,
	} {
		require.NoError(t, c.Set(t.Context(), cache.Key("odin", "install"), entry, 0))
		on, err := r.On(t.Context(), "saga")
		require.NoError(t, err)
		require.Equal(t, want, on, entry)
	}
}

func TestDefault_LeavesOutAProductWithoutARelease(t *testing.T) {
	require.Equal(t, []string{"heimdall", "odin", "huginn", "saga", "muninn", "yggdrasil", "draupnir"}, install.Default)
	require.ElementsMatch(t, append([]string{"vor", "sleipnir", "gleipnir", "dagr"}, install.Default...), install.Products)
	on, err := install.ParseProducts("vor")
	require.NoError(t, err)
	require.Equal(t, []string{"heimdall", "odin", "vor"}, on)
	on, err = install.ParseProducts("odin,heimdall,sleipnir")
	require.NoError(t, err)
	require.Equal(t, []string{"heimdall", "odin", "sleipnir"}, on)
	on, err = install.ParseProducts("dagr,gleipnir,odin,heimdall")
	require.NoError(t, err)
	require.Equal(t, []string{"heimdall", "odin", "gleipnir", "dagr"}, on)
}
