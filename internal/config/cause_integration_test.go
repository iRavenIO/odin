//go:build integration

package config_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/iRavenIO/odin/pkg/cache"
)

// deadAddress is a port of this machine on which nothing listens.
const deadAddress = "127.0.0.1:1"

// The exact cause would tell an admin which hosts of the private network answer, so only the owner gets it, and
// everybody else gets one cause for every failed connection, after one time.
func TestResource_Cause_OnlyTheOwnerLearnsIt(t *testing.T) {
	o := newOutside(t)
	var waited []time.Duration
	o.svc.Pause(func(d time.Duration) { waited = append(waited, d) })
	trace := map[string]any{"endpoint": deadAddress, "user": "u", "password": "p", "secure": false}

	cause(t, o.test(t, o.owner, "trace_store", trace), "no_address")
	require.Empty(t, waited, "the owner does not wait")

	cause(t, o.test(t, o.admin, "trace_store", trace), "failed")
	o.svc.AllowPrivate = func() bool { return false }
	o.svc.Tests.Dial = nil // netguard
	cause(t, o.test(t, o.admin, "trace_store", trace), "failed")
	cause(t, o.test(t, o.owner, "trace_store", trace), "not_allowed")
	require.Len(t, waited, 2)
	for _, d := range waited {
		require.LessOrEqual(t, d, o.svc.Tests.Bound())
		require.Positive(t, d)
	}
}

// What is kept of a test is read by everybody who may read the settings.
func TestResource_Cause_OfTheLastTestOnlyForTheOwner(t *testing.T) {
	o := newOutside(t)
	o.svc.Tests.Boot.Sealer = as(t, o.env, "huginn")
	key := cache.Key("odin", "resource_test", "key_service")
	require.NoError(t, o.cache.Del(context.Background(), key))
	var kept bool
	o.svc.Pause(func(time.Duration) {
		_, found, err := o.cache.Get(context.Background(), key)
		require.NoError(t, err)
		kept = found
	})
	cause(t, o.test(t, o.admin, "key_service", map[string]any{}), "failed")
	require.False(t, kept, "the time of the kept result would tell how long the test took")
	mine, _ := o.one(t, "key_service")
	require.Equal(t, "refused", mine.LastTest.Cause)
	theirs := o.call(t, o.admin, "GET", "/odin/v1/resources", "")
	require.Equal(t, 200, theirs.Status, theirs.Body)
	require.NotContains(t, theirs.Body, "refused")
	require.Contains(t, theirs.Body, `"cause":"failed"`)
}

// An installation that was set up with the field "database" still has its row.
func TestResource_trace_store_OK_WithTheFieldThatIsGone(t *testing.T) {
	o := newOutside(t)
	o.seed(t, field("trace_store", "endpoint"), `"`+o.env.Var("DEV_TRACE_STORE_NATIVE")+`"`)
	// The row of the old field has no definition any more, so it is written past the check of one.
	_, err := o.svc.Store.Put(context.Background(), field("trace_store", "database"), `"odin"`, "usr_test", 0)
	require.NoError(t, err)
	o.seed(t, field("trace_store", "user"), `"`+o.env.Var("DEV_TRACE_STORE_USER")+`"`)
	o.seed(t, field("trace_store", "secure"), `false`)
	password := map[string]any{"password": o.env.Var("DEV_TRACE_STORE_PASSWORD")}
	ok(t, o.test(t, o.owner, "trace_store", password))
	r, body := o.one(t, "trace_store")
	require.NotContains(t, r.Fields, "database", body)
	require.NotEqual(t, "unset", r.Status)
}
