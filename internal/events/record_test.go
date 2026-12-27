package events

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/iRavenIO/odin/pkg/queue"
)

type kept struct{ rows [][]any }

func (k *kept) Insert(_ context.Context, rows [][]any) error {
	k.rows = append(k.rows, rows...)
	return nil
}

func delivery(typ, data string) *queue.Delivery {
	return &queue.Delivery{Message: queue.Message{V: queue.Form, ID: "evt_0", At: "2026-12-22T10:00:00.000Z", Type: typ,
		Data: []byte(data)}}
}

func TestCommandsAreNotRecorded(t *testing.T) {
	// The recorder reads the stream of events only, and no subject of a command is in it.
	require.Equal(t, "EVENTS", Stream)
	for _, s := range queue.Streams {
		if s.Name == Stream {
			for _, subject := range s.Subjects {
				require.False(t, strings.HasPrefix(subject, "odin.cmd.") || subject == "odin.>", subject)
			}
		}
	}
	// One that came all the same is not written.
	store := &kept{}
	r := &Recorder{Store: store}
	require.NoError(t, r.Write(t.Context(), []*queue.Delivery{
		delivery("cmd.mail.send", `{"code":"123456"}`), delivery("heimdall.user.created", `{}`)}))
	require.Len(t, store.rows, 1)
	require.Equal(t, "heimdall.user.created", store.rows[0][2])
}

func TestRowOf(t *testing.T) {
	const user, group, key = "usr_01j00000000000000000000000", "grp_01j00000000000000000000001",
		"key_01j00000000000000000000002"
	row, ok := rowOf(delivery("saga.alert.raised",
		`{"a":{"b":["`+user+`","`+user+`",{"c":"`+group+`"}]},"`+key+`":1e400,"d":"usr_short"}`).Message)
	require.True(t, ok)
	require.ElementsMatch(t, []string{user, group}, row[6], "values only, each once")
	require.Equal(t, "saga", row[3])

	empty, ok := rowOf(delivery("odin.a.b", ``).Message)
	require.True(t, ok)
	require.Equal(t, "{}", empty[7])

	for name, change := range map[string]func(*queue.Message){
		"no time":              func(m *queue.Message) { m.At = "yesterday" },
		"a time too late":      func(m *queue.Message) { m.At = "3000-01-01T00:00:00Z" },
		"a time too early":     func(m *queue.Message) { m.At = "1800-01-01T00:00:00Z" },
		"no id":                func(m *queue.Message) { m.ID = "" },
		"an id too long":       func(m *queue.Message) { m.ID = strings.Repeat("a", longestID+1) },
		"a type too long":      func(m *queue.Message) { m.Type = "a." + strings.Repeat("a", longestType) },
		"a type of no product": func(m *queue.Message) { m.Type = "word" },
	} {
		m := delivery("odin.a.b", `{}`).Message
		change(&m)
		_, ok := rowOf(m)
		require.False(t, ok, name)
	}
}

func TestStatement_ValuesAreBoundAndTheTenantIsNamed(t *testing.T) {
	s := &Service{Tenant: "tnt_secret", Settings: &fakeSettings{}, Table: "odin." + table}
	now := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	query, a := s.statement(Filter{Type: "x' OR 1=1 --", Actor: "usr_actor", ID: "usr_inside", From: now, To: now},
		&position{At: 1, ID: "evt_cursor"}, 7, now)
	require.Contains(t, query, "WHERE tenant = {p1:String} AND ")
	for _, value := range []string{"tnt_secret", "OR 1=1", "usr_actor", "usr_inside", "evt_cursor", "8"} {
		require.NotContains(t, query[strings.Index(query, "WHERE"):], " "+value, value)
		require.NotContains(t, query, "'"+value)
	}
	require.NotContains(t, query, "tnt_secret")
	require.NotContains(t, query, "usr_")
	require.NotContains(t, query, "evt_")
	require.Len(t, a, 13)
}

var errStore = errors.New("the store is away")

type refusing struct{}

func (refusing) Insert(context.Context, [][]any) error { return errStore }

func TestWrite_FailsWhenTheInsertFails(t *testing.T) {
	r := &Recorder{Store: refusing{}}
	require.ErrorIs(t, r.Write(t.Context(), []*queue.Delivery{delivery("odin.a.b", `{}`)}), errStore)
}
