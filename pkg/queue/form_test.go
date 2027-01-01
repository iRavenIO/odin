package queue

import (
	"fmt"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"
)

func TestPut_AnOlderProgramSetsNothingBack(t *testing.T) {
	newer := jetstream.StreamConfig{Name: "A", Subjects: []string{"odin.a.>", "odin.b.>"}, MaxAge: 48 * time.Hour,
		Duplicates: time.Minute, MaxBytes: 8 << 20, Discard: jetstream.DiscardOld, Metadata: map[string]string{formKey: "2"}}
	older := Stream{Name: "A", Subjects: []string{"odin.a.>"}, Kept: time.Hour, MaxBytes: 1 << 20, Commands: true, form: 1}
	got := newer
	older.put(&got)
	require.Equal(t, newer, got)
	require.True(t, older.fits(newer), "the way of keeping messages is the newer one's too")

	older.Subjects = append(older.Subjects, "odin.c.>")
	require.False(t, older.fits(newer))
	older.put(&got)
	newer.Subjects = []string{"odin.a.>", "odin.b.>", "odin.c.>"}
	require.Equal(t, newer, got, "only the subject that was missing")
}

func TestPut_TheSameOrALowerForm(t *testing.T) {
	s := Stream{Name: "A", Subjects: []string{"odin.a.>"}, Kept: time.Hour, MaxBytes: 1 << 20, form: 2}
	for _, metadata := range []map[string]string{nil, {}, {formKey: "x"}, {formKey: "1"}, {formKey: "2"}, {"_nats.level": "1"}} {
		have := jetstream.StreamConfig{Name: "A", Subjects: []string{"odin.b.>"}, MaxAge: 48 * time.Hour, MaxBytes: 8 << 20, Metadata: metadata}
		before := fmt.Sprint(metadata)
		require.False(t, s.fits(have))
		s.put(&have)
		require.Equal(t, before, fmt.Sprint(metadata), "what was read is not changed")
		require.Equal(t, []string{"odin.b.>", "odin.a.>"}, have.Subjects)
		require.Equal(t, time.Hour, have.MaxAge)
		require.EqualValues(t, 1<<20, have.MaxBytes)
		require.Equal(t, "2", have.Metadata[formKey])
		require.Equal(t, metadata["_nats.level"], have.Metadata["_nats.level"])
		require.True(t, s.fits(have), "a second run changes nothing")
		delete(have.Metadata, formKey)
		require.False(t, s.fits(have), "the form is written also when all else fits")
	}
}

// When this fails, a setting was changed: raise streamsForm, and write the new settings with the new number here.
func TestStreams_AChangedSettingNeedsANewForm(t *testing.T) {
	got := []string{fmt.Sprint(streamsForm)}
	for _, s := range Streams {
		require.Zero(t, s.form)
		c := s.config()
		got = append(got, fmt.Sprintf("%s: %s, twice within %s, %d or %d bytes, %s, %s", s.Name, c.MaxAge, c.Duplicates, c.MaxBytes,
			smallBytes[s.Name], c.Discard, c.Retention))
	}
	require.Equal(t, []string{"1",
		"EVENTS: 336h0m0s, twice within 2m0s, 4294967296 or 1073741824 bytes, DiscardNew, Limits",
		"MAIL: 1h0m0s, twice within 2m0s, 67108864 or 16777216 bytes, DiscardNew, WorkQueue",
		"WEBHOOK: 120h0m0s, twice within 2m0s, 268435456 or 67108864 bytes, DiscardNew, WorkQueue",
		"TRACE: 24h0m0s, twice within 2m0s, 2147483648 or 536870912 bytes, DiscardNew, WorkQueue",
		"VOR: 168h0m0s, twice within 2m0s, 67108864 or 16777216 bytes, DiscardNew, WorkQueue",
		"BIFROST: 168h0m0s, twice within 2m0s, 268435456 or 67108864 bytes, DiscardNew, WorkQueue",
		"SLEIPNIR: 1h0m0s, twice within 2m0s, 16777216 or 4194304 bytes, DiscardNew, WorkQueue",
		"DAGR: 24h0m0s, twice within 2m0s, 67108864 or 16777216 bytes, DiscardNew, WorkQueue",
	}, got)
}
