package signing_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/iRavenIO/odin/pkg/credential"
	"github.com/iRavenIO/odin/pkg/sealer"
	"github.com/iRavenIO/odin/pkg/signing"
	"github.com/iRavenIO/odin/pkg/testkit"
)

const (
	service  = "muninn"
	publicID = "ODSK7Q2M4X9T1B6R8W3E"
	keyID    = "sgk_01j00000000000000000000001"
	owner    = "usr_01j00000000000000000000002"
	secret   = "odss_mZ3v8Q1xT6b0Yc4Kp9Rw2Ns7Lh5Jd8Gf3Ua6Vt1Eo0I"
)

// box is a key service in memory. It seals for a key and a place, and counts what it opens.
type box struct {
	opens int
	// fail is what the next calls of Open give.
	fail error
}

func (b *box) seal(key string, plain []byte, aad string) string {
	return key + "|" + aad + "|" + hex.EncodeToString(plain)
}

func (b *box) Open(_ context.Context, key, sealed, aad string) ([]byte, error) {
	b.opens++
	if b.fail != nil {
		return nil, b.fail
	}
	plain, ok := strings.CutPrefix(sealed, key+"|"+aad+"|")
	if !ok {
		return nil, sealer.ErrOpen
	}
	return hex.DecodeString(plain)
}

type world struct {
	t     *testing.T
	clock *testkit.FakeClock
	cache *testkit.FakeCache
	box   *box
	r     *signing.Reader
}

func setup(t *testing.T) *world {
	t.Helper()
	w := &world{t: t, clock: testkit.Clock(time.Date(2027, 1, 1, 10, 0, 0, 0, time.UTC)), box: &box{}}
	w.cache = testkit.Cache(w.clock)
	r, err := signing.Open(w.cache, w.box, service)
	require.NoError(t, err)
	w.r = r.WithClock(w.clock)
	return w
}

func (w *world) record(change ...func(*signing.Record)) signing.Record {
	rec := signing.Record{Form: signing.Form, ID: keyID, Owner: owner, OwnerKind: signing.OwnerUser, Use: "s3",
		ExpiresAt: w.clock.Now().Add(24 * time.Hour).UnixMilli()}
	for _, f := range change {
		f(&rec)
	}
	if rec.Sealed == "" {
		rec.Sealed = w.box.seal(signing.SealKey(service), []byte(secret), signing.AAD(rec.ID, rec.Owner, rec.Use))
	}
	return rec
}

// publish writes a record as Heimdall does.
func (w *world) publish(public string, rec signing.Record) {
	w.t.Helper()
	b, err := json.Marshal(rec)
	require.NoError(w.t, err)
	require.NoError(w.t, w.cache.Set(w.t.Context(), signing.Entry(service, public), string(b), 0))
}

func (w *world) remove(public string) {
	w.t.Helper()
	require.NoError(w.t, w.cache.Del(w.t.Context(), signing.Entry(service, public)))
}

func TestKey_GivesWhatHeimdallPublished(t *testing.T) {
	w := setup(t)
	rec := w.record()
	w.publish(publicID, rec)
	k, err := w.r.Key(t.Context(), publicID)
	require.NoError(t, err)
	require.Equal(t, keyID, k.ID)
	require.Equal(t, publicID, k.PublicID)
	require.Equal(t, owner, k.Owner)
	require.Equal(t, signing.OwnerUser, k.OwnerKind)
	require.Equal(t, "s3", k.Use)
	require.Equal(t, time.UnixMilli(rec.ExpiresAt).UTC(), k.Expires)
	require.Equal(t, secret, string(k.Secret()))
	require.Equal(t, "heimdall:signing:muninn:"+publicID, signing.Entry(service, publicID))
	require.Equal(t, "odin-muninn-signers", signing.SealKey(service))
}

func TestKey_UnknownEndedAndRevokedAreOneError(t *testing.T) {
	w := setup(t)
	other := func(n int) string { return fmt.Sprintf("ODSK%016d", n) }
	n := 0
	refused := func(name string, rec *signing.Record, raw ...string) {
		t.Helper()
		n++
		switch {
		case len(raw) > 0:
			require.NoError(t, w.cache.Set(t.Context(), signing.Entry(service, other(n)), raw[0], 0))
		case rec != nil:
			w.publish(other(n), *rec)
		}
		k, err := w.r.Key(t.Context(), other(n))
		require.Equal(t, signing.ErrNoKey, err, "%s: the error itself, with nothing around it", name)
		require.Nil(t, k.Secret(), name)
		require.Empty(t, k.ID, name)
	}
	with := func(change func(*signing.Record)) *signing.Record {
		rec := w.record(change)
		return &rec
	}
	refused("unknown", nil)
	refused("ended", with(func(r *signing.Record) { r.ExpiresAt = w.clock.Now().UnixMilli() }))
	refused("ended long ago", with(func(r *signing.Record) { r.ExpiresAt = 1 }))
	refused("no end", with(func(r *signing.Record) { r.ExpiresAt = 0 }))
	refused("another form", with(func(r *signing.Record) { r.Form = 2 }))
	refused("no id", with(func(r *signing.Record) { r.ID = "" }))
	refused("the id of a key", with(func(r *signing.Record) { r.ID = "key_01j00000000000000000000001" }))
	refused("an owner of another kind", with(func(r *signing.Record) { r.OwnerKind = "group" }))
	refused("a user that is no user", with(func(r *signing.Record) { r.Owner = "cli_app" }))
	refused("a client that is a user", with(func(r *signing.Record) { r.OwnerKind = signing.OwnerClient }))
	refused("no use", with(func(r *signing.Record) { r.Use = "" }))
	refused("a use with a slash", with(func(r *signing.Record) { r.Use = "s3/x" }))
	refused("nothing sealed", nil, `{"v":1,"id":"`+keyID+`","owner":"`+owner+`","owner_kind":"user","use":"s3","expires_at":99999999999999,"sealed":""}`)
	refused("not JSON", nil, "x")
	refused("sealed for another service", with(func(r *signing.Record) {
		r.Sealed = w.box.seal(signing.SealKey("brokkr"), []byte(secret), signing.AAD(r.ID, r.Owner, r.Use))
	}))
	refused("sealed for another owner", with(func(r *signing.Record) {
		r.Sealed = w.box.seal(signing.SealKey(service), []byte(secret), signing.AAD(r.ID, "usr_01j00000000000000000000009", r.Use))
	}))
	refused("sealed for another use", with(func(r *signing.Record) {
		r.Sealed = w.box.seal(signing.SealKey(service), []byte(secret), signing.AAD(r.ID, r.Owner, "hook"))
	}))
	refused("sealed for another key", with(func(r *signing.Record) {
		r.Sealed = w.box.seal(signing.SealKey(service), []byte(secret), signing.AAD("sgk_01j00000000000000000000009", r.Owner, r.Use))
	}))
	refused("an empty secret", with(func(r *signing.Record) {
		r.Sealed = w.box.seal(signing.SealKey(service), nil, signing.AAD(r.ID, r.Owner, r.Use))
	}))

	// A value that is no public id is not looked up.
	for _, value := range []string{"", "odk_x", "AKIA7Q2M4X9T1B6R8W3E", publicID + ":x", secret} {
		require.NoError(t, w.cache.Set(t.Context(), signing.Entry(service, value), "x", 0))
		_, err := w.r.Key(t.Context(), value)
		require.Equal(t, signing.ErrNoKey, err, value)
	}

	// A client opens. What it may do is another question: see Identity.
	rec := w.record(func(r *signing.Record) { r.Owner, r.OwnerKind = "cli_app", signing.OwnerClient })
	w.publish(publicID, rec)
	k, err := w.r.Key(t.Context(), publicID)
	require.NoError(t, err)
	require.Equal(t, "cli_app", k.Owner)
}

func TestKey_ARevokedKeyIsRefusedWithinAMinute(t *testing.T) {
	w := setup(t)
	w.publish(publicID, w.record())
	_, err := w.r.Key(t.Context(), publicID)
	require.NoError(t, err)
	require.Equal(t, 1, w.box.opens)

	// Heimdall removes the record at a revoke.
	w.remove(publicID)
	w.clock.Add(59 * time.Second)
	_, err = w.r.Key(t.Context(), publicID)
	require.NoError(t, err, "still in memory")
	require.Equal(t, 1, w.box.opens, "the key service is asked once")
	w.clock.Add(time.Second)
	_, err = w.r.Key(t.Context(), publicID)
	require.Equal(t, signing.ErrNoKey, err, "60 seconds after it was read")
	_, err = w.r.Key(t.Context(), publicID)
	require.Equal(t, signing.ErrNoKey, err)
	require.Equal(t, 1, w.box.opens)
}

func TestKey_EndsAtItsTimeAlsoInMemory(t *testing.T) {
	w := setup(t)
	w.publish(publicID, w.record(func(r *signing.Record) { r.ExpiresAt = w.clock.Now().Add(10 * time.Second).UnixMilli() }))
	_, err := w.r.Key(t.Context(), publicID)
	require.NoError(t, err)
	w.clock.Add(10 * time.Second)
	_, err = w.r.Key(t.Context(), publicID)
	require.Equal(t, signing.ErrNoKey, err)
}

func TestKey_AClockThatWentBackForgets(t *testing.T) {
	w := setup(t)
	w.publish(publicID, w.record())
	_, err := w.r.Key(t.Context(), publicID)
	require.NoError(t, err)
	w.remove(publicID)
	w.clock.Add(-time.Hour)
	_, err = w.r.Key(t.Context(), publicID)
	require.Equal(t, signing.ErrNoKey, err, "a memory from the future is not used")
}

func TestKey_TheSecretIsTheCallersOwnAndWiped(t *testing.T) {
	w := setup(t)
	w.publish(publicID, w.record())
	one, err := w.r.Key(t.Context(), publicID)
	require.NoError(t, err)
	two, err := w.r.Key(t.Context(), publicID)
	require.NoError(t, err)
	one.Wipe()
	require.Equal(t, make([]byte, len(secret)), one.Secret())
	require.Equal(t, secret, string(two.Secret()), "another call has its own bytes")
	three, err := w.r.Key(t.Context(), publicID)
	require.NoError(t, err)
	require.Equal(t, secret, string(three.Secret()), "and so has the memory")
}

// failing is a cache that does not answer.
type failing struct{ *testkit.FakeCache }

func (failing) Get(context.Context, string) (string, bool, error) {
	return "", false, errors.New("away")
}

func TestKey_AStoreOrAKeyServiceThatDoesNotAnswerIsNoRefusal(t *testing.T) {
	w := setup(t)
	w.publish(publicID, w.record())
	w.box.fail = errors.New("the key service is away")
	_, err := w.r.Key(t.Context(), publicID)
	require.Error(t, err)
	require.NotErrorIs(t, err, signing.ErrNoKey)
	w.box.fail = nil
	_, err = w.r.Key(t.Context(), publicID)
	require.NoError(t, err, "nothing was kept of the failure")

	r, err := signing.Open(failing{w.cache}, w.box, service)
	require.NoError(t, err)
	_, err = r.WithClock(w.clock).Key(t.Context(), publicID)
	require.Error(t, err)
	require.NotErrorIs(t, err, signing.ErrNoKey)

	// A role that may not open is a fault of the installation, and no unknown key.
	w.clock.Add(time.Minute)
	w.box.fail = sealer.ErrRefused
	_, err = w.r.Key(t.Context(), publicID)
	require.ErrorIs(t, err, sealer.ErrRefused)
	require.NotErrorIs(t, err, signing.ErrNoKey)
}

func TestOpen_NeedsEveryPart(t *testing.T) {
	w := setup(t)
	_, err := signing.Open(nil, w.box, service)
	require.Error(t, err)
	_, err = signing.Open(w.cache, nil, service)
	require.Error(t, err)
	for _, name := range []string{"", "Muninn", "muninn-api", "odin:x", strings.Repeat("a", 33)} {
		_, err = signing.Open(w.cache, w.box, name)
		require.Error(t, err, name)
	}
}

func TestMemory_HoldsTenThousandAndWipesWhatLeaves(t *testing.T) {
	w := setup(t)
	public := func(n int) string { return fmt.Sprintf("ODSK%016d", n) }
	for n := range 10001 {
		w.publish(public(n), w.record())
		if n == 5000 {
			w.clock.Add(time.Second)
		}
	}
	first, err := w.r.Key(t.Context(), public(0))
	require.NoError(t, err)
	w.clock.Add(time.Second)
	for n := 1; n < 10000; n++ {
		_, err := w.r.Key(t.Context(), public(n))
		require.NoError(t, err)
	}
	require.Equal(t, 10000, w.box.opens)
	_, err = w.r.Key(t.Context(), public(0))
	require.NoError(t, err)
	require.Equal(t, 10000, w.box.opens, "all of them are in memory")

	// One more: the one that is there longest leaves.
	_, err = w.r.Key(t.Context(), public(10000))
	require.NoError(t, err)
	require.Equal(t, 10001, w.box.opens)
	_, err = w.r.Key(t.Context(), public(1))
	require.NoError(t, err)
	require.Equal(t, 10001, w.box.opens, "a newer one stayed")
	_, err = w.r.Key(t.Context(), public(0))
	require.NoError(t, err)
	require.Equal(t, 10002, w.box.opens, "the oldest one was opened again")
	require.Equal(t, secret, string(first.Secret()), "what a caller holds is not touched")
}

func TestUsed_NotesTheDayOnceAnHour(t *testing.T) {
	w := setup(t)
	w.publish(publicID, w.record())
	w.r.Used(t.Context(), publicID)
	_, noted, _ := w.cache.Get(t.Context(), signing.UsedEntry(keyID))
	require.False(t, noted, "a key that was not read is not noted")

	_, err := w.r.Key(t.Context(), publicID)
	require.NoError(t, err)
	w.r.Used(t.Context(), publicID)
	day, noted, _ := w.cache.Get(t.Context(), signing.UsedEntry(keyID))
	require.True(t, noted)
	require.Equal(t, "2027-01-01", day)
	require.Equal(t, "heimdall:signing_used:"+keyID, signing.UsedEntry(keyID))

	// Heimdall copies the note and removes it. Within the hour nothing is written again.
	require.NoError(t, w.cache.Del(t.Context(), signing.UsedEntry(keyID)))
	w.clock.Add(59 * time.Minute)
	_, err = w.r.Key(t.Context(), publicID)
	require.NoError(t, err)
	w.r.Used(t.Context(), publicID)
	_, noted, _ = w.cache.Get(t.Context(), signing.UsedEntry(keyID))
	require.False(t, noted)
	w.clock.Add(14 * time.Hour)
	_, err = w.r.Key(t.Context(), publicID)
	require.NoError(t, err)
	w.r.Used(t.Context(), publicID)
	day, noted, _ = w.cache.Get(t.Context(), signing.UsedEntry(keyID))
	require.True(t, noted)
	require.Equal(t, "2027-01-02", day)
}

func TestIdentity_IsTheOwnerAsPublishedNow(t *testing.T) {
	w := setup(t)
	iss := testkit.NewIssuer(t, w.cache, w.clock)
	iss.User(t, owner, map[string]any{"role": "member", "groups": []string{"grp_a"}, "attrs": map[string]string{"team": "x"}})
	w.publish(publicID, w.record())
	k, err := w.r.Key(t.Context(), publicID)
	require.NoError(t, err)
	c, err := k.Identity(t.Context())
	require.NoError(t, err)
	require.Equal(t, credential.Caller{Kind: credential.User, User: owner, Role: "member", Groups: []string{"grp_a"},
		Attrs: map[string]string{"team": "x"}}, c)

	// A change of the owner counts at the next call, also for a key that is in memory.
	iss.User(t, owner, map[string]any{"role": "viewer"})
	c, err = k.Identity(t.Context())
	require.NoError(t, err)
	require.Equal(t, "viewer", c.Role)
	require.Empty(t, c.Groups)

	// A suspended owner has no record.
	require.NoError(t, w.cache.Del(t.Context(), testkit.UserEntry(owner)))
	_, err = k.Identity(t.Context())
	require.Equal(t, signing.ErrNoKey, err)

	// A bot has a user of its own.
	iss.User(t, owner, map[string]any{"role": "member"})
	w.publish(publicID, w.record(func(r *signing.Record) { r.OwnerKind = signing.OwnerBot }))
	w.clock.Add(time.Minute)
	k, err = w.r.Key(t.Context(), publicID)
	require.NoError(t, err)
	c, err = k.Identity(t.Context())
	require.NoError(t, err)
	require.Equal(t, owner, c.User)

	// Nothing is published of a client, so it has no rights to give.
	w.publish(publicID, w.record(func(r *signing.Record) { r.Owner, r.OwnerKind = "cli_app", signing.OwnerClient }))
	w.clock.Add(time.Minute)
	k, err = w.r.Key(t.Context(), publicID)
	require.NoError(t, err)
	c, err = k.Identity(t.Context())
	require.ErrorIs(t, err, signing.ErrNoIdentity)
	require.Equal(t, credential.Caller{}, c)

	_, err = signing.Key{Owner: owner, OwnerKind: signing.OwnerUser}.Identity(t.Context())
	require.Equal(t, signing.ErrNoKey, err, "a key that no reader gave")
}

// The secret is in no text that a program makes of a key, whatever the verb and whatever holds the key.
func TestKey_IsNeverWrittenWithItsSecret(t *testing.T) {
	w := setup(t)
	w.publish(publicID, w.record())
	k, err := w.r.Key(t.Context(), publicID)
	require.NoError(t, err)
	type holder struct {
		Key  signing.Key
		Keys []signing.Key
		At   *signing.Key
	}
	h := holder{Key: k, Keys: []signing.Key{k}, At: &k}
	var texts []string
	for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q", "%x", "%X", "%d", "%T%v"} {
		texts = append(texts, fmt.Sprintf(verb, k), fmt.Sprintf(verb, &k), fmt.Sprintf(verb, h), fmt.Sprintf(verb, &h),
			fmt.Sprintf(verb, []any{k}), fmt.Sprintf(verb, map[string]signing.Key{"k": k}))
	}
	texts = append(texts, fmt.Sprint(k), fmt.Sprintln(k, h), fmt.Errorf("refused: %w, key %v", signing.ErrNoKey, k).Error())
	var log bytes.Buffer
	for _, handler := range []slog.Handler{slog.NewJSONHandler(&log, nil), slog.NewTextHandler(&log, nil)} {
		l := slog.New(handler)
		l.Info("key", "key", k, "at", &k, "holder", h)
		l.Info("key", slog.Any("key", k), slog.Group("g", slog.Any("key", k)))
	}
	texts = append(texts, log.String())
	b, err := json.Marshal(k)
	require.Error(t, err, "a key is not written as JSON")
	texts = append(texts, string(b))
	b, _ = json.Marshal(h)
	texts = append(texts, string(b))

	plain := []byte(secret)
	var decimal []string
	for _, c := range plain {
		decimal = append(decimal, fmt.Sprint(c))
	}
	forms := []string{secret, secret[5:], hex.EncodeToString(plain), strings.ToUpper(hex.EncodeToString(plain)),
		base64.StdEncoding.EncodeToString(plain), base64.RawURLEncoding.EncodeToString(plain), strings.Join(decimal, " "),
		strings.Join(decimal, ","), strings.Join(decimal[:6], " "), hex.EncodeToString(plain[:8])}
	for _, text := range texts {
		for _, form := range forms {
			require.NotContains(t, text, form)
		}
	}
	require.Contains(t, texts[0], keyID, "what is no secret is written")
	require.Contains(t, texts[0], "secret:hidden")
	require.Contains(t, log.String(), keyID)
}
