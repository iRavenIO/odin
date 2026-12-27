package migrate

import (
	"context"
	"errors"
	"testing"
	"testing/fstest"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/iRavenIO/odin/pkg/cache"
	"github.com/iRavenIO/odin/pkg/settings"
)

var errLock = errors.New("the lock was asked for")

// lockAsked is a cache that only tells that Apply came as far as the lock.
type lockAsked struct{ cache.Client }

func (lockAsked) SetNX(context.Context, string, string, time.Duration) (bool, error) {
	return false, errLock
}

type fakeSettings struct {
	user   string
	secret error
}

func (f fakeSettings) Ready() bool { return true }
func (f fakeSettings) Text(name string) string {
	return map[string]string{traceSetting + "endpoint": "127.0.0.1:1", traceSetting + "user": f.user}[name]
}
func (f fakeSettings) Bool(string) bool                               { return false }
func (f fakeSettings) Secret(context.Context, string) ([]byte, error) { return nil, f.secret }
func (f fakeSettings) OnChange(string, func())                        {}

func TestTraceStore_Password(t *testing.T) {
	broken := errors.New("the key service is away")
	for name, c := range map[string]struct {
		settings fakeSettings
		want     error
	}{
		"a user without a password goes on":       {fakeSettings{"default", settings.ErrNotSet}, errLock},
		"no user and no password goes on":         {fakeSettings{"", settings.ErrNotSet}, errLock},
		"a password that cannot be read stops":    {fakeSettings{"default", broken}, broken},
		"it stops without the name of a user too": {fakeSettings{"", broken}, broken},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := NewTraceStore(called(t, "north"), "huginn", fstest.MapFS{}, c.settings, lockAsked{}).Apply(t.Context())
			require.ErrorIs(t, err, c.want)
		})
	}
}
