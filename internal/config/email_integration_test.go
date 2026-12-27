//go:build integration

package config_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/iRavenIO/odin/internal/domain"
	"github.com/iRavenIO/odin/internal/events"
	"github.com/iRavenIO/odin/pkg/queue"
	"github.com/iRavenIO/odin/pkg/settings"
)

// The data of odin.odin.setting.changed holds no email address.
func TestSettingChanged_LeavesOutAnAddress(t *testing.T) {
	w, ctx := newWeb(t), context.Background()
	p := w.product(t)
	text, list, object, plain := p+".text", p+".list", p+".map", p+".plain"
	require.NoError(t, w.svc.Declare(ctx, domain.Declaration{Product: p, Release: "1.0.0", Settings: []domain.Def{
		def(text, "text", `""`), def(list, "list", `[]`), def(object, "map", `{}`), def(plain, "text", `""`)}}))
	following := settings.Declare(p, []settings.Def{{Name: text, Type: "text", Default: "", WriteRole: "admin"}})
	running, stop := context.WithCancel(ctx)
	defer stop()
	require.NoError(t, following.Start(running, w.cache, w.env.Queue()))

	ok(t, w.put(t, w.admin, text, `"someone@example.org"`, 0))
	// Sooner than the next read of the entry, which is after a minute.
	require.Eventually(t, func() bool { return following.Text(text) == "someone@example.org" }, 30*time.Second,
		10*time.Millisecond, "the follower applies the change")
	ok(t, w.put(t, w.admin, list, `["one", "someone@example.org"]`, 0))
	ok(t, w.put(t, w.admin, object, `{"en":"Odin <someone@example.org>"}`, 0))
	// The old value holds an address and the new one none.
	ok(t, w.put(t, w.admin, text, `"nobody"`, 1))
	// Written with an escape, the address is found in the value, not in the JSON.
	ok(t, w.put(t, w.admin, text, `"someone\u0040example.org"`, 2))
	ok(t, w.put(t, w.admin, plain, `"ask at the desk @ noon"`, 0))

	got := w.events(t)
	require.Len(t, got, 6)
	for i, name := range []string{text, list, object, text, text} {
		version := []float64{1, 1, 1, 2, 3}[i]
		// Not require: each case is told by itself.
		assert.Equal(t, map[string]any{"name": name, "version": version, "left_out": true}, data(t, got[i]),
			[]string{"plain address", "in a list", "display form", "old with an address, new without", "escaped"}[i])
		require.NotNil(t, got[i].Actor)
	}
	require.Equal(t, map[string]any{"name": plain, "version": 1.0, "old": "", "new": "ask at the desk @ noon"}, data(t, got[5]))
	noAddress(t, got)
}

// The resources are the other place that publishes the event.
func TestResourceChanged_NoAddressInTheRecord(t *testing.T) {
	o := newOutside(t)
	owner, to := o.known(t, "owner")
	ok(t, o.save(t, owner, "mail", o.mailFields(t)))
	removeMail(t, o.env, to)
	fields := o.mailFields(t)
	fields["from_address"] = "Odin <other@example.org>"
	a := o.save(t, owner, "mail", fields)
	if a.Status != 200 { // a display form may be no sender's address
		fields["from_address"] = "other@example.org"
		a = o.save(t, owner, "mail", fields)
	}
	ok(t, a)
	removeMail(t, o.env, to)

	var sender []map[string]any
	for _, m := range o.events(t) {
		if d := data(t, m); d["name"] == field("mail", "from_address") {
			sender = append(sender, d)
		}
	}
	require.Equal(t, []map[string]any{
		{"name": field("mail", "from_address"), "version": 1.0, "left_out": true},
		{"name": field("mail", "from_address"), "version": 2.0, "left_out": true}}, sender)
	noAddress(t, o.events(t))
}

type recorded struct{ rows [][]any }

func (r *recorded) Insert(_ context.Context, rows [][]any) error {
	r.rows = append(r.rows, rows...)
	return nil
}

// noAddress makes the rows of the record from the messages and looks for an address in them.
func noAddress(t *testing.T, messages []queue.Message) {
	t.Helper()
	var batch []*queue.Delivery
	for _, m := range messages {
		batch = append(batch, &queue.Delivery{Message: m})
	}
	store := &recorded{}
	require.NoError(t, (&events.Recorder{Store: store}).Write(context.Background(), batch))
	require.Len(t, store.rows, len(messages))
	for _, row := range store.rows {
		for _, v := range row {
			if s, ok := v.(string); ok {
				require.False(t, strings.Contains(s, "example.org"), s)
			}
		}
	}
}
