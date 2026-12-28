package credential_test

import (
	"encoding/json"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/iRavenIO/odin/pkg/credential"
)

func TestToken_RecentSignIn(t *testing.T) {
	w := setup(t)
	now := w.clock.Now()
	at := func(d time.Duration) int64 { return now.Add(d).Unix() }
	for name, c := range map[string]struct {
		claim  any
		known  bool
		recent bool
	}{
		"now":              {at(0), true, true},
		"just recent":      {at(-10*time.Minute + time.Second), true, true},
		"10 minutes":       {at(-10 * time.Minute), true, false},
		"a day":            {at(-24 * time.Hour), true, false},
		"a minute ahead":   {at(time.Minute), true, true},
		"more ahead":       {at(time.Minute + time.Second), false, false},
		"in milliseconds":  {now.UnixMilli(), false, false},
		"missing":          {nil, false, false},
		"null":             {json.RawMessage("null"), false, false},
		"a text":           {strconv.FormatInt(at(0), 10), false, false},
		"a part of one":    {float64(at(0)) + 0.5, false, false},
		"nought":           {0, false, false},
		"below nought":     {-5, false, false},
		"a flag":           {true, false, false},
		"a list":           {[]int64{at(0)}, false, false},
		"beyond any clock": {1e300, false, false},
	} {
		status, _ := w.send(w.iss.Token(t, map[string]any{"role": "owner", "auth_time": c.claim}))
		require.Equal(t, 200, status, "%s: the token itself stays good", name)
		require.Equal(t, c.known, !w.got.SignedInAt.IsZero(), name)
		if c.known {
			require.Equal(t, c.claim, w.got.SignedInAt.Unix(), name)
		}
		require.Equal(t, c.recent, w.got.Recent(now), name)
		require.Equal(t, c.claim != nil, w.got.SaysSignedInAt, name)
	}
	w.send(w.iss.AppToken(t, nil, "openid"))
	require.True(t, w.got.App)
	require.True(t, w.got.SignedInAt.IsZero(), "another application's token says nothing here")
	w.send(w.iss.Key(t, "act_for_user"))
	require.Equal(t, credential.Key, w.got.Kind)
	require.False(t, w.got.Recent(now))
}
