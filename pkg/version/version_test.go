package version

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/iRavenIO/odin/pkg/install"
	"github.com/iRavenIO/odin/pkg/testkit"
)

func release(t *testing.T, s string) {
	t.Helper()
	old := Release
	Release = s
	t.Cleanup(func() { Release = old })
}

func TestParse_Refuses(t *testing.T) {
	for _, bad := range []string{"", "1.2", "v1.2.3", "1.2.3-beta", "01.2.3", "1.2.3.4", "1.-2.3"} {
		_, err := Parse(bad)
		require.Error(t, err, bad)
	}
}

func TestStep_Table(t *testing.T) {
	lastMinor[1] = 9
	t.Cleanup(func() { delete(lastMinor, 1) })
	for _, x := range []struct {
		from, to string
		want     int
	}{{"0.1.6", "0.1.7", 0}, {"0.1.7", "0.1.6", 0}, {"0.1.6", "0.2.3", 1}, {"0.1.6", "0.3.0", -1}, {"0.2.0", "0.1.9", -1},
		{"1.9.4", "2.0.0", 1}, {"1.8.0", "2.0.0", -1}, {"1.9.0", "2.1.0", -1}, {"2.3.0", "3.0.0", -1}, {"1.9.0", "3.0.0", -1}} {
		from, err := Parse(x.from)
		require.NoError(t, err)
		to, err := Parse(x.to)
		require.NoError(t, err)
		require.Equal(t, x.want, Step(from, to), x.from+" to "+x.to)
	}
}

func TestCheckStart_NPlus2Refuses(t *testing.T) {
	release(t, "0.4.0")
	require.Error(t, CheckStart("0.2.0", ""))
	require.Error(t, CheckStart("0.5.0", ""))
	require.Error(t, CheckStart("0.2.0", "0.3.0"))
	require.Error(t, CheckStart("nonsense", ""))
}

func TestCheckStart_NPlus1Starts(t *testing.T) {
	release(t, "0.4.0")
	for _, ok := range []string{"", "0.3.9", "0.4.7"} {
		require.NoError(t, CheckStart(ok, ""), ok)
	}
}

func TestCheckStart_UpgradingToPasses(t *testing.T) {
	release(t, "0.4.0")
	require.NoError(t, CheckStart("0.2.0", "0.4.1"))
}

func TestWriteOld_UntilFinish(t *testing.T) {
	release(t, "0.4.0")
	ctx := context.Background()
	clk := testkit.Clock(time.Now())
	c := testkit.Cache(clk)
	f := NewForms(install.NewReader(c, clk))
	require.False(t, f.WriteOld(ctx), "a fresh installation")
	for version, want := range map[string]bool{"0.3.2": true, "0.4.0": false} {
		require.NoError(t, c.Set(ctx, "odin:install", `{"v":1,"state":"installed","version":"`+version+`"}`, 0))
		clk.Add(5 * time.Second)
		require.Equal(t, want, f.WriteOld(ctx), version)
	}
	c.SetDown(true)
	clk.Add(5 * time.Second)
	require.True(t, f.WriteOld(ctx), "the installed release is not known")
}

func TestReport_TellsTheRelease(t *testing.T) {
	c := testkit.Cache(testkit.Clock(time.Now()))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { Report(ctx, c, "odin", "config", "copy1"); close(done) }()
	require.Eventually(t, func() bool {
		v, ok, _ := c.Get(context.Background(), "odin:service:odin:config:copy1")
		return ok && v == Release
	}, time.Second, time.Millisecond)
	life, _ := c.Life("odin:service:odin:config:copy1")
	require.Equal(t, 30*time.Second, life)
	cancel()
	<-done
}
