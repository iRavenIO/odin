package queue

import (
	"context"
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/iRavenIO/odin/pkg/product"
)

func TestEnvelope_Shape(t *testing.T) {
	at := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)
	m, err := envelope("tnt_1", "odin.heimdall.user.deleted", Actor{"user", "usr_1"}, map[string]any{"user": "usr_2"}, at)
	require.NoError(t, err)
	id := m.ID
	b, err := json.Marshal(m)
	require.NoError(t, err)
	require.JSONEq(t, `{"v":1,"id":"`+id+`","at":"2026-12-11T10:00:00.000Z","tenant":"tnt_1","type":"heimdall.user.deleted","actor":{"kind":"user","id":"usr_1"},"data":{"user":"usr_2"}}`, string(b))
	m, err = envelope("tnt_1", "odin.cmd.mail.send", Actor{}, nil, at)
	require.NoError(t, err)
	b, err = json.Marshal(m)
	require.NoError(t, err)
	require.NotContains(t, string(b), "actor")
	for _, bad := range []string{"", "odin.a", "a.b.c.d", "odin.a..b", "odin.a.b.*", "odin.a.b.>", "odin.a.b.c d"} {
		_, err := envelope("tnt_1", bad, Actor{}, nil, at)
		require.Error(t, err, bad)
	}
}

func TestRetryWait_Schedule(t *testing.T) {
	for n, want := range map[uint64]time.Duration{1: time.Second, 2: 5 * time.Second, 3: 30 * time.Second, 4: 2 * time.Minute, 5: 10 * time.Minute, 99: 10 * time.Minute} {
		require.Equal(t, want, retryWait(n))
	}
}

func TestGuard_PanicIsAFailure(t *testing.T) {
	require.Error(t, guard(context.Background(), Message{}, func(context.Context, Message) error { panic("x") }))
}

func TestGiveUp_AfterADayOfTriesOnly(t *testing.T) {
	day := 24 * time.Hour
	require.False(t, giveUp(1, 13*day), "a message that waited long for its first try")
	require.False(t, giveUp(148, 2*day))
	require.True(t, giveUp(149, day+3*time.Minute))
	require.False(t, giveUp(500, 9*time.Hour), "a service that died each time before it answered")
}

func TestStreamsOf_LeavesOutWhatOnlyAnOffProductReads(t *testing.T) {
	names := func(products ...string) (out []string) {
		for _, s := range streamsOf(Streams, products) {
			out = append(out, s.Name)
		}
		return out
	}
	require.Equal(t, []string{"EVENTS", "MAIL", "WEBHOOK", "TRACE", "VOR"}, names())
	require.Equal(t, []string{"EVENTS", "MAIL", "WEBHOOK", "TRACE"}, names("odin", "saga"))
	require.Equal(t, []string{"EVENTS", "MAIL", "WEBHOOK"}, names("huginn"))
	require.Equal(t, []string{"EVENTS", "MAIL", "WEBHOOK", "VOR"}, names("vor"))
	require.Equal(t, []string{"EVENTS", "MAIL", "WEBHOOK", "SLEIPNIR"}, names("sleipnir"))
	require.Equal(t, []string{"EVENTS", "MAIL", "WEBHOOK", "BIFROST"}, names("bifrost"))
	require.Equal(t, []string{"EVENTS", "MAIL", "WEBHOOK", "DAGR"}, names("dagr"))
	require.Len(t, Streams, 8)
}

// A change here changes a stream of an installation in its next upgrade.
func TestStreams_TheSettingsOfEach(t *testing.T) {
	day := 24 * time.Hour
	require.ElementsMatch(t, []Stream{
		{Name: "EVENTS", Subjects: []string{"odin.heimdall.>", "odin.odin.>", "odin.huginn.>", "odin.saga.>", "odin.muninn.>",
			"odin.vor.>", "odin.forseti.>", "odin.brokkr.>", "odin.bifrost.>", "odin.sleipnir.>", "odin.gleipnir.>", "odin.dagr.>", "odin.mimir.>"}, Kept: 14 * day, MaxBytes: 4 << 30},
		{Name: "MAIL", Subjects: []string{"odin.cmd.mail.>"}, Kept: time.Hour, MaxBytes: 64 << 20, Commands: true},
		{Name: "TRACE", Subjects: []string{"odin.cmd.saga.>"}, Kept: day, MaxBytes: 2 << 30, Commands: true, Product: "saga"},
		{Name: "WEBHOOK", Subjects: []string{"odin.cmd.odin.webhook"}, Kept: 5 * day, MaxBytes: 256 << 20, Commands: true},
		{Name: "VOR", Subjects: []string{"odin.cmd.vor.>"}, Kept: 7 * day, MaxBytes: 64 << 20, Commands: true, Product: "vor"},
		{Name: "SLEIPNIR", Subjects: []string{"odin.cmd.sleipnir.>"}, Kept: time.Hour, MaxBytes: 16 << 20, Commands: true,
			Product: "sleipnir", Named: true},
		{Name: "BIFROST", Subjects: []string{"odin.cmd.bifrost.>"}, Kept: 7 * day, MaxBytes: 256 << 20, Commands: true,
			Product: "bifrost", Named: true},
		{Name: "DAGR", Subjects: []string{"odin.cmd.dagr.>"}, Kept: day, MaxBytes: 64 << 20, Commands: true, Product: "dagr", Named: true},
	}, Streams)
	require.Equal(t, map[string]int64{"EVENTS": 1 << 30, "MAIL": 16 << 20, "TRACE": 512 << 20, "WEBHOOK": 64 << 20, "VOR": 16 << 20, "SLEIPNIR": 4 << 20,
		"BIFROST": 64 << 20, "DAGR": 16 << 20},
		smallBytes)
}

func TestStreams_AProductComesInByOneEntry(t *testing.T) {
	made := product.Product{Name: "made", Streams: []product.Stream{{Name: "MADE", Subject: "odin.cmd.made.>", Kept: time.Hour, Bytes: 2, SmallBytes: 1}}}
	got, small := streams(append(product.All(), made))
	require.Equal(t, append(slices.Clone(Streams[0].Subjects), "odin.made.>"), got[0].Subjects)
	require.Equal(t, append(slices.Clone(Streams[1:]),
		Stream{Name: "MADE", Subjects: []string{"odin.cmd.made.>"}, Kept: time.Hour, MaxBytes: 2, Commands: true, Product: "made"}), got[1:])
	require.EqualValues(t, 1, small["MADE"])
}

// The room of an installation with every product, in bytes. A chart that installs them all reserves this much.
func TestSized_RoomTheChartsReserve(t *testing.T) {
	small, err := Sized("small")
	require.NoError(t, err)
	require.EqualValues(t, 1800404992, roomOf(small))
	require.EqualValues(t, 7198474240, RoomNeeded())
	for i, s := range small {
		full := Streams[i]
		require.Positive(t, s.MaxBytes, s.Name)
		require.Less(t, s.MaxBytes, full.MaxBytes, s.Name)
		full.MaxBytes = s.MaxBytes
		require.Equal(t, full, s, "only the bound differs")
	}
	for _, size := range []string{"", "full"} {
		all, err := Sized(size)
		require.NoError(t, err)
		require.Equal(t, Streams, all)
	}
	_, err = Sized("tiny")
	require.Error(t, err)
}

func TestEnsureStreams_UnknownSizeIsRefused(t *testing.T) {
	t.Setenv(SizeVariable, "tiny")
	require.ErrorContains(t, (&Conn{}).EnsureStreams(t.Context()), SizeVariable)
}

func TestListens_NoSubjectIsTakenAway(t *testing.T) {
	s := Stream{Name: "T", Subjects: []string{"a.x.>", "a.y.>"}}
	for _, c := range []struct{ have, want []string }{
		{nil, []string{"a.x.>", "a.y.>"}},
		{[]string{"a.y.>", "a.x.>"}, []string{"a.y.>", "a.x.>"}},
		{[]string{"a.x.>", "a.new.>"}, []string{"a.x.>", "a.new.>", "a.y.>"}},
		{[]string{"a.x.one", "a.y.>"}, []string{"a.y.>", "a.x.>"}},
		{[]string{"a.>"}, []string{"a.>"}},
		{[]string{sealedSubject + "T"}, []string{"a.x.>", "a.y.>"}},
	} {
		got := s.listens(c.have)
		require.Equal(t, c.want, got, "%v", c.have)
		require.Equal(t, got, s.listens(got), "a second run changes nothing")
	}
}
