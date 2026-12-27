package events

import (
	"context"
	"sync"

	"github.com/iRavenIO/odin/pkg/settings"
)

// fakeSettings is Odin's settings as far as the service reads them.
type fakeSettings struct {
	mu                       sync.Mutex
	endpoint, user, password string
	days                     int64
	onDays                   func()
}

func (f *fakeSettings) Ready() bool      { return true }
func (f *fakeSettings) Bool(string) bool { return false }

func (f *fakeSettings) Text(name string) string {
	return map[string]string{traceStore + "endpoint": f.endpoint, traceStore + "user": f.user}[name]
}

func (f *fakeSettings) Secret(context.Context, string) ([]byte, error) {
	if f.password == "" {
		return nil, settings.ErrNotSet
	}
	return []byte(f.password), nil
}

func (f *fakeSettings) Int(name string) int64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	if name != keepDays {
		return 0
	}
	return f.days
}

func (f *fakeSettings) OnChange(name string, changed func()) {
	if name == keepDays {
		f.onDays = changed
	}
}
