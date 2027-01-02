package ledger_test

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/iRavenIO/aviary/go/record"
	"github.com/iRavenIO/odin/internal/ledger"
	"github.com/iRavenIO/odin/internal/ledger/ledgertest"
	"github.com/iRavenIO/odin/internal/store"
	"github.com/iRavenIO/odin/pkg/errs"
	"github.com/iRavenIO/odin/pkg/queue"
	"github.com/iRavenIO/vor/send"
)

// fits builds the record as the sender does, and gives its text.
func fits(t *testing.T, e send.Event) string {
	t.Helper()
	made, err := record.ServiceEvent{DeviceID: "0198c0de-0000-7000-8000-000000000001", EventID: "0198c0de-0000-7000-8000-000000000002",
		Stream: "run_01MBB47F4BDZR3XKXT1P3VH0KQ", Seq: 1, Ts: 1, SeenTs: 1, Action: e.Action, Outcome: "ok", Trust: record.TrustService,
		Source: "odin", SourceID: e.SourceID, Actor: e.Actor, Targets: e.Targets, Attrs: e.Attrs}.Make()
	require.NoError(t, err)
	return string(made.Bytes)
}

func TestChanged(t *testing.T) {
	b := &ledgertest.Book{}
	l := ledger.Ledger{Teller: b, Installation: "tnt_one"}
	by := queue.Actor{Kind: "user", ID: "usr_one"}
	changes := []ledger.Setting{{Name: "odin.brand.name", Version: 3, Old: json.RawMessage(`"Before"`), New: json.RawMessage(`"After"`)},
		{Name: "odin.resource.mail.password", Secret: true, Version: 1, New: json.RawMessage(`"hunter2"`)}}
	wrote := 0
	require.NoError(t, l.Changed(t.Context(), by, changes, func() error { wrote++; return nil }))
	require.Equal(t, 1, wrote)
	acts := b.Acts()
	require.Len(t, acts, 2)
	secret, name := fits(t, acts[0].Event), fits(t, acts[1].Event)
	for _, part := range []string{`"action":"setting.changed"`, `"id":"odin.brand.name"`, `"version":3`, `"id":"usr_one"`, `"kind":"person"`, `"voucher_id":"tnt_one"`, `"old_sha256"`, `"new_sha256"`} {
		require.Contains(t, name, part)
	}
	require.NotContains(t, name, "After")
	require.Contains(t, secret, `"secret":true`)
	require.NotContains(t, secret, "sha256", "a short secret could be found by its digest")

	// Only an error that says that nothing was written is the end of the record.
	for _, err := range []error{store.ErrChanged, errs.New("version_conflict"), errors.New("the answer was lost")} {
		require.ErrorIs(t, l.Changed(t.Context(), by, changes[:1], func() error { return err }), err)
	}
	acts = b.Acts()[2:]
	require.Equal(t, store.ErrChanged, acts[0].Err)
	require.True(t, errs.Is(acts[1].Err, "version_conflict"))
	require.NotEqual(t, "the answer was lost", acts[2].Err, "it is marked as not known")

	key := fits(t, func() send.Event {
		require.NoError(t, l.Changed(t.Context(), queue.Actor{Kind: "key", ID: "key_one"}, changes[:1], func() error { return nil }))
		return b.Acts()[5].Event
	}())
	require.Contains(t, key, `"kind":"key"`)

	// Nobody to tell.
	require.NoError(t, ledger.Ledger{}.Changed(t.Context(), by, changes, func() error { wrote++; return nil }))
	require.Equal(t, 2, wrote)
	ledger.Ledger{}.Installed(t.Context(), "0.9.0", "", nil)
}

func TestAfter(t *testing.T) {
	b := &ledgertest.Book{}
	l := ledger.Ledger{Teller: b, Installation: "tnt_one"}
	l.Installed(t.Context(), "0.9.0", "sha256:ab", []string{"odin", "vor"})
	a := store.Alert{ID: "alt_one", Key: "huginn.budget", Product: "huginn", Severity: "warning", FirstAt: 7, Data: `{"n":1}`}
	l.Raised(t.Context(), a)
	l.Closed(t.Context(), a)
	acts := b.Acts()
	require.Len(t, acts, 3)
	for i, parts := range [][]string{{`"action":"release.installed"`, `"version":"0.9.0"`, `"image":"sha256:ab"`, `"id":"vor"`, `"source_id":"release.0.9.0"`},
		{`"action":"alert.raised"`, `"id":"alt_one"`, `"key":"huginn.budget"`, `"source_id":"alt_one.7.alert.raised"`},
		{`"action":"alert.closed"`, `"source_id":"alt_one.7.alert.closed"`}} {
		text := fits(t, acts[i].Event)
		for _, part := range append(parts, `"kind":"system"`) {
			require.Contains(t, text, part)
		}
	}
}
