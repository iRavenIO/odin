package queue

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// released is the envelope of 0.6.2, as that release reads it.
type released struct {
	V      int             `json:"v"`
	ID     string          `json:"id"`
	At     string          `json:"at"`
	Tenant string          `json:"tenant"`
	Type   string          `json:"type"`
	Actor  *Actor          `json:"actor,omitempty"`
	Data   json.RawMessage `json:"data"`
}

func TestTold_TheReleaseBefore(t *testing.T) {
	// A message of 0.6.2 is written again with the same bytes.
	for _, stored := range []string{
		`{"v":1,"id":"evt_1","at":"2026-12-22T10:00:00.000Z","tenant":"tnt_1","type":"heimdall.user.created","actor":{"kind":"user","id":"usr_1"},"data":{"user":"usr_2"}}`,
		`{"v":1,"id":"evt_2","at":"2026-12-22T10:00:00.000Z","tenant":"tnt_1","type":"odin.alert.raised","data":{}}`,
	} {
		var m Message
		require.NoError(t, json.Unmarshal([]byte(stored), &m))
		again, err := json.Marshal(m)
		require.NoError(t, err)
		require.Equal(t, stored, string(again))
	}

	// 0.6.2 reads one with both parts, and finds in it what it knows.
	m, err := EnvelopeTold("tnt_1", "odin.bifrost.source.told", Actor{Kind: "service", ID: "bifrost"}, map[string]int{"n": 1},
		Told{&About{Source: "code", Kind: Opened}, &Cause{"run_1", 2}}, time.Unix(0, 0))
	require.NoError(t, err)
	b, err := json.Marshal(m)
	require.NoError(t, err)
	var old released
	require.NoError(t, json.Unmarshal(b, &old))
	require.Equal(t, released{m.V, m.ID, m.At, m.Tenant, m.Type, m.Actor, m.Data}, old)
}

func TestTold_TwoSources(t *testing.T) {
	no := false
	for name, one := range map[string]About{
		"a code host": {Source: "code", Place: "42", Kind: Opened, Subject: "request-7", Thread: "branch-9", Revision: "3f2a9c1"},
		"a mailbox":   {Source: "mail", Place: "box_support", Kind: Answered, Subject: "message-881", Thread: "conversation-12", Stranger: &no},
	} {
		m, err := EnvelopeTold("tnt_1", "odin.bifrost.source.told", Actor{}, nil, Told{About: &one}, time.Unix(0, 0))
		require.NoError(t, err, name)
		// Nobody said whether a stranger wrote it, so it counts as written by one.
		require.NotNil(t, m.About.Stranger, name)
		require.Equal(t, one.Stranger == nil, *m.About.Stranger, name)
		require.Equal(t, one.FromStranger(), m.About.FromStranger(), name)
	}
	var unsaid About
	require.NoError(t, json.Unmarshal([]byte(`{"source":"x","kind":"due"}`), &unsaid))
	require.True(t, unsaid.FromStranger())
}

func TestTold_Refuses(t *testing.T) {
	good := About{Source: "code", Kind: Changed}
	with := func(change func(*About)) *About { a := good; change(&a); return &a }
	for name, told := range map[string]Told{
		"an unknown kind":      {About: with(func(a *About) { a.Kind = "merged" })},
		"no kind":              {About: with(func(a *About) { a.Kind = "" })},
		"no source":            {About: with(func(a *About) { a.Source = "" })},
		"a long source":        {About: with(func(a *About) { a.Source = strings.Repeat("a", 201) })},
		"a long place":         {About: with(func(a *About) { a.Place = strings.Repeat("a", 201) })},
		"a long subject":       {About: with(func(a *About) { a.Subject = strings.Repeat("a", 201) })},
		"a long thread":        {About: with(func(a *About) { a.Thread = strings.Repeat("a", 201) })},
		"a long revision":      {About: with(func(a *About) { a.Revision = strings.Repeat("a", 201) })},
		"a sentence":           {About: with(func(a *About) { a.Subject = "please look at this" })},
		"a line":               {About: with(func(a *About) { a.Subject = "a\nb" })},
		"no text at all":       {About: with(func(a *About) { a.Subject = "a\xff" })},
		"a cause without run":  {Cause: &Cause{Depth: 1}},
		"a cause of depth 0":   {Cause: &Cause{Run: "run_1"}},
		"a cause with a space": {Cause: &Cause{Run: "run 1", Depth: 1}},
	} {
		_, err := EnvelopeTold("tnt_1", "odin.bifrost.source.told", Actor{}, nil, told, time.Unix(0, 0))
		require.ErrorIs(t, err, ErrTold, name)
	}
	// 200 characters are allowed, however many bytes they have.
	_, err := EnvelopeTold("tnt_1", "odin.bifrost.source.told", Actor{}, nil,
		Told{About: with(func(a *About) { a.Subject = strings.Repeat("é", 200) })}, time.Unix(0, 0))
	require.NoError(t, err)
}
