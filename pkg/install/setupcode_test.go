package install_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/iRavenIO/odin/pkg/install"
	"github.com/iRavenIO/odin/pkg/testkit"
)

func TestCheckSetupCode(t *testing.T) {
	ctx := context.Background()
	c := testkit.Cache(testkit.Clock(time.Now()))
	r := install.NewReader(c, testkit.Clock(time.Now()))
	const code = "ABCD-EFGH-2345-6789-WXYZ"
	require.False(t, r.CheckSetupCode(ctx, code), "there is no entry")
	put := func(state, hash string, form int) {
		b, err := json.Marshal(install.Published{State: install.State{Form: form, State: state}, SetupCodeHash: hash})
		require.NoError(t, err)
		require.NoError(t, c.Set(ctx, "odin:install", string(b), 0))
	}
	put(install.Fresh, install.HashSetupCode(code), 1)
	require.True(t, r.CheckSetupCode(ctx, code))
	require.True(t, r.CheckSetupCode(ctx, "abcdefgh23456789 wxyz"))
	require.False(t, r.CheckSetupCode(ctx, "ABCD-EFGH-2345-6789-WXY2"))
	require.False(t, r.CheckSetupCode(ctx, ""))
	for _, state := range []string{install.Setup, install.Installed} {
		put(state, install.HashSetupCode(code), 1)
		require.False(t, r.CheckSetupCode(ctx, code), state)
	}
	put(install.Fresh, "", 1)
	require.False(t, r.CheckSetupCode(ctx, ""))
	put(install.Fresh, install.HashSetupCode(code), 2)
	require.False(t, r.CheckSetupCode(ctx, code), "a form that is not known")
}
