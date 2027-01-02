package events

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/iRavenIO/odin/internal/ledger"
	"github.com/iRavenIO/odin/internal/ledger/ledgertest"
	"github.com/iRavenIO/odin/pkg/queue"
)

func TestReleases(t *testing.T) {
	b := &ledgertest.Book{}
	s := &Releases{Ledger: ledger.Ledger{Teller: b, Installation: "tnt_one"}, Products: []string{"odin", "vor"}}
	for _, data := range []string{`{"version":"0.9.0"}`, `{"version":"newest"}`, `{}`, `[]`} {
		s.Handle(t.Context(), queue.Message{ID: "evt_one", Data: json.RawMessage(data)})
	}
	require.Len(t, b.Acts(), 1)
	require.Equal(t, "release.0.9.0", b.Acts()[0].Event.SourceID)
	require.Len(t, b.Acts()[0].Event.Targets, 2)
}
