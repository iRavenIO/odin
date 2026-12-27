package events

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/iRavenIO/odin/pkg/cache"
	"github.com/iRavenIO/odin/pkg/testkit"
)

// The name of a key comes from what Heimdall publishes, cleaned. Without it, or when it would be a link, the id is
// told.
func TestAlertName_FromThePublishedNames(t *testing.T) {
	c := testkit.Cache(testkit.Clock(time.Now()))
	s := &Alerts{Cache: c}
	const data = `{"subject_id":"key_01j00000000000000000000000","subject_kind":"key"}`
	assert.Equal(t, data, s.named(t.Context(), data), "nothing is published")
	publish := func(name string) {
		require.NoError(t, c.Set(t.Context(), cache.Key("heimdall", "names"), `{"v":1,"names":{"key_01j00000000000000000000000":"`+name+`"}}`, 0))
	}
	publish("CI runner")
	assert.Contains(t, s.named(t.Context(), data), `"subject_name":"CI runner"`)
	publish("jane@example.com laptop")
	assert.Equal(t, data, s.named(t.Context(), data))
}
