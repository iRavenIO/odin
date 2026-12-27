package publish

import (
	"context"
	"testing"
	"time"

	"github.com/iRavenIO/odin/pkg/testkit"
	"github.com/stretchr/testify/require"
)

func TestLetGo_OnlyItsOwnLock(t *testing.T) {
	clk := testkit.Clock(time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC))
	p := &Publisher{Cache: testkit.Cache(clk)}
	ctx, cancel := context.WithCancel(context.Background())
	require.True(t, p.hold(ctx, "lock", "old"))
	require.False(t, p.hold(ctx, "lock", "new"))
	cancel() // the copy is stopping

	p.letGo(ctx, "lock", "new")
	require.False(t, p.hold(context.Background(), "lock", "new"), "the lock of another copy stays")
	p.letGo(ctx, "lock", "old")
	require.True(t, p.hold(context.Background(), "lock", "new"))
}
