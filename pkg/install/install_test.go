package install_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/iRavenIO/odin/pkg/errs"
	"github.com/iRavenIO/odin/pkg/install"
	"github.com/iRavenIO/odin/pkg/testkit"
)

// The end of the installer is seen at once: its last answer sends the owner to routes that ask for it.
func TestState_OnlyInstalledIsRemembered(t *testing.T) {
	ctx := context.Background()
	clk := testkit.Clock(time.Now())
	c := testkit.Cache(clk)
	r := install.NewReader(c, clk)
	p, err := r.Phase(ctx)
	require.NoError(t, err)
	require.Equal(t, install.Fresh, p)
	require.NoError(t, c.Set(ctx, "odin:install", `{"v":1,"state":"installed","setup_code_hash":"x","version":"0.2.1","upgrading_to":"","tenant":"tnt_1"}`, 0))
	want := install.State{Form: 1, State: "installed", Version: "0.2.1", Tenant: "tnt_1"}
	s, err := r.State(ctx)
	require.NoError(t, err)
	require.Equal(t, want, s)
	c.SetDown(true)
	s, err = r.State(ctx)
	require.NoError(t, err)
	require.Equal(t, want, s)
	clk.Add(5 * time.Second)
	_, err = r.State(ctx)
	require.True(t, errs.Is(err, "cache_unavailable"))
}

func TestState_UnreadableEntryIsAnError(t *testing.T) {
	ctx := context.Background()
	clk := testkit.Clock(time.Now())
	for _, bad := range []string{"x", `{"v":3,"state":"installed"}`} {
		c := testkit.Cache(clk)
		require.NoError(t, c.Set(ctx, "odin:install", bad, 0))
		_, err := install.NewReader(c, clk).State(ctx)
		require.Error(t, err)
	}
}
