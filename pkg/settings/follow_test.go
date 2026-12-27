package settings

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/iRavenIO/odin/pkg/cache"
	"github.com/iRavenIO/odin/pkg/logx"
	"github.com/iRavenIO/odin/pkg/queue"
)

// fakeCache holds one value: the entry.
type fakeCache struct {
	cache.Client
	mu    sync.Mutex
	value string
	err   error
	reads int
}

func (f *fakeCache) Get(context.Context, string) (string, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reads++
	return f.value, f.value != "", f.err
}

func (f *fakeCache) put(value string, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.value, f.err = value, err
}

func (f *fakeCache) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.reads
}

type fakeBus struct {
	mu   sync.Mutex
	fail bool
	sent map[string]json.RawMessage
}

func (b *fakeBus) Publish(_ context.Context, subject string, _ queue.Actor, data any) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.fail {
		return errors.New("down")
	}
	if b.sent == nil {
		b.sent = map[string]json.RawMessage{}
	}
	raw, err := json.Marshal(data)
	b.sent[subject] = raw
	return err
}

func (b *fakeBus) Follow(context.Context, string, func(queue.Message)) error { return nil }

func (b *fakeBus) get(subject string) (string, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	v, ok := b.sent[subject]
	return string(v), ok
}

type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

type fakeOpener struct {
	mu          sync.Mutex
	calls       int
	key, bound  string
	wait        chan struct{}
	givenValues [][]byte
}

func (o *fakeOpener) Open(_ context.Context, key, sealed, aad string) ([]byte, error) {
	if o.wait != nil {
		<-o.wait
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	o.calls++
	o.key, o.bound = key, aad
	v := []byte("plain-of-" + sealed)
	o.givenValues = append(o.givenValues, v)
	return v, nil
}

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func logs(t *testing.T) *syncBuffer {
	out := &syncBuffer{}
	logx.Setup(out, "", false)
	t.Cleanup(func() { logx.Setup(os.Stdout, "", false) })
	return out
}

const (
	on     = "huginn.a.on"
	number = "huginn.a.number"
	word   = "huginn.a.word"
	words  = "huginn.a.words"
	titles = "huginn.a.titles"
	token  = "huginn.a.token"
)

func sample() *Set {
	low, high := 1.0, 10.0
	return Declare("huginn", []Def{
		{Name: on, Type: "bool", Default: false, WriteRole: "admin"},
		{Name: number, Type: "number", Default: 5, Min: &low, Max: &high, WriteRole: "admin"},
		{Name: word, Type: "text", Default: "a", Allowed: []string{"a", "b", "c"}, WriteRole: "admin"},
		{Name: words, Type: "list", Default: []string{"x"}, MaxItems: 2, WriteRole: "owner"},
		{Name: titles, Type: "map", Default: map[string]string{}, WriteRole: "admin", Public: true},
		{Name: token, Type: "secret", WriteRole: "owner"},
	})
}

type v struct {
	Value   any   `json:"value"`
	Version int64 `json:"version"`
}

func entryOf(values map[string]v) string {
	raw, _ := json.Marshal(map[string]any{"v": 1, "version": 0, "values": values})
	return string(raw)
}

func give(s *Set, values map[string]v) {
	s.read(context.Background(), &fakeCache{value: entryOf(values)}, false)
}

func TestNotReadyBeforeFirstRead(t *testing.T) {
	logs(t)
	s, c := sample(), &fakeCache{}
	s.retry, s.every = time.Millisecond, time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	require.NoError(t, s.start(ctx, c, &fakeBus{}))
	for _, bad := range []struct {
		raw string
		err error
	}{{"", nil}, {"{", nil}, {`{"v":2,"values":{}}`, nil}, {`{"v":1}`, nil}, {entryOf(nil), errors.New("stopped")}} {
		c.put(bad.raw, bad.err)
		n := c.count()
		require.Eventually(t, func() bool { return c.count() > n+2 }, time.Second, time.Millisecond)
		require.False(t, s.Ready(), bad.raw)
	}
	c.put(entryOf(map[string]v{number: {7, 1}}), nil)
	require.Eventually(t, s.Ready, time.Second, time.Millisecond)
	require.EqualValues(t, 7, s.Int(number))
}

func TestEntry_FaultKeepsValues(t *testing.T) {
	logs(t)
	s := sample()
	give(s, map[string]v{number: {7, 1}})
	for _, c := range []*fakeCache{{}, {value: "{"}, {value: `{"v":2,"values":{"huginn.a.number":{"value":9,"version":2}}}`},
		{value: `{"v":1,"values":null}`}, {value: `{"v":1,"values":{}}`},
		{value: entryOf(map[string]v{number: {9, 2}}), err: errors.New("stopped")}} {
		s.read(context.Background(), c, true)
		require.EqualValues(t, 7, s.Int(number), c.value)
		require.True(t, s.Ready())
	}
}

func TestValue_NotOfTheDeclaredType_IgnoredAndNeverLogged(t *testing.T) {
	out := logs(t)
	s := sample()
	give(s, map[string]v{on: {true, 1}, number: {7, 1}, word: {"b", 1}, words: {[]string{"y"}, 1},
		titles: {map[string]string{"en": "hi"}, 1}})
	const leak = "leak-7f3a"
	for i, bad := range []map[string]any{
		{on: leak, number: leak, word: leak, words: leak, titles: leak, token: leak},
		{on: nil, number: 11, word: 3, words: []any{nil}, titles: map[string]any{"en": nil}, token: map[string]string{"sealed": ""}},
		{number: 1.5, words: []string{"1", "2", "3"}, titles: []string{leak}},
	} {
		values := map[string]v{}
		for name, value := range bad {
			values[name] = v{value, int64(i + 2)}
		}
		give(s, values)
		require.True(t, s.Bool(on))
		require.EqualValues(t, 7, s.Int(number))
		require.Equal(t, "b", s.Text(word))
		require.Equal(t, []string{"y"}, s.List(words))
		require.Equal(t, map[string]string{"en": "hi"}, s.Map(titles))
	}
	require.Contains(t, out.String(), "settings.value_ignored")
	require.Contains(t, out.String(), number)
	require.NotContains(t, out.String(), leak)
}

func TestEntry_OlderNotTaken_SetBackIsSeen(t *testing.T) {
	logs(t)
	s := sample()
	at := func(value int, version int64, periodic bool) int64 {
		s.read(context.Background(), &fakeCache{value: entryOf(map[string]v{number: {value, version}})}, periodic)
		return s.Int(number)
	}
	require.EqualValues(t, 7, at(7, 3, false))
	require.EqualValues(t, 7, at(6, 2, false), "older")
	require.EqualValues(t, 7, at(6, 2, false), "older, and not confirmed by messages")
	require.EqualValues(t, 7, at(6, 2, true), "older, first periodic read")
	require.EqualValues(t, 8, at(8, 4, true))
	require.EqualValues(t, 5, at(5, 0, false), "set back to the default")
	require.EqualValues(t, 9, at(9, 5, false))
	// Set back and written again while both messages were lost.
	require.EqualValues(t, 9, at(2, 1, true))
	require.EqualValues(t, 2, at(2, 1, true))
	// The same with the message of the write.
	require.EqualValues(t, 4, at(4, 3, false))
	s.hear(queue.Message{Data: json.RawMessage(`{"name":"huginn.a.number","version":1}`)})
	require.EqualValues(t, 3, at(3, 1, false))
}

func TestOnChange_Called(t *testing.T) {
	out := logs(t)
	s := sample()
	var seen []string
	calls := 0
	s.OnChange(word, func() {
		// The new value can be read, and no lock is held.
		seen = append(seen, s.Text(word))
		s.OnChange(on, func() {})
	})
	s.OnChange(on, func() { panic("a fault") })
	s.OnChange(number, func() { calls++ })
	give(s, map[string]v{word: {"a", 0}, number: {5, 0}, on: {false, 0}})
	require.Empty(t, seen, "the defaults are no change")
	give(s, map[string]v{word: {"b", 1}, on: {true, 1}})
	give(s, map[string]v{word: {"b", 2}, on: {true, 1}})
	require.Equal(t, []string{"b"}, seen, "a new version with the same value is no change")
	give(s, map[string]v{word: {"c", 3}, number: {6, 1}})
	require.Equal(t, []string{"b", "c"}, seen)
	require.Equal(t, 1, calls)
	require.Contains(t, out.String(), "settings.callback_panicked")
	require.Panics(t, func() { s.OnChange("huginn.none", func() {}) })
}

func TestSecret_OpenedAndHeld60s(t *testing.T) {
	out := logs(t)
	ctx := context.Background()
	o := &fakeOpener{wait: make(chan struct{})}
	clk := &fakeClock{now: time.Unix(1000, 0)}
	s := sample().OpenWith(o)
	s.clock = clk
	_, err := s.Secret(ctx, token)
	require.ErrorIs(t, err, ErrNotSet)
	seal := func(sealed string, version int64) {
		give(s, map[string]v{token: {map[string]string{"sealed": sealed}, version}})
	}
	changes := 0
	s.OnChange(token, func() { changes++ })
	seal("one", 1)

	var wg sync.WaitGroup
	got := make([][]byte, 20)
	for i := range got {
		wg.Go(func() { got[i], _ = s.Secret(ctx, token) })
	}
	close(o.wait)
	wg.Wait()
	require.Equal(t, 1, o.calls, "opened once")
	require.Equal(t, "odin-huginn-settings", o.key)
	require.Equal(t, "settings/huginn.a.token", o.bound)
	got[0][0] = 'X'
	require.Equal(t, "plain-of-one", string(got[1]), "each caller has a copy")

	read := func() string {
		b, err := s.Secret(ctx, token)
		require.NoError(t, err)
		return string(b)
	}
	clk.add(59 * time.Second)
	require.Equal(t, "plain-of-one", read())
	require.Equal(t, 1, o.calls)
	clk.add(time.Second)
	read()
	require.Equal(t, 2, o.calls, "not held longer than 60 seconds")

	clk.add(59 * time.Second)
	s.forget(holdFor - time.Second)
	require.Empty(t, s.plain, "wiped without anyone asking")
	require.Equal(t, make([]byte, len("plain-of-one")), o.givenValues[1])

	read()
	seal("two", 2)
	require.Equal(t, "plain-of-two", read(), "dropped at once when it changes")
	require.Equal(t, 2, changes)
	seal("two-again", 2)
	require.Equal(t, 2, changes, "sealed anew by another copy is no change")
	n := o.calls
	s.hear(queue.Message{Data: json.RawMessage(`{"name":"huginn.a.token","version":2}`)})
	read()
	require.Equal(t, n+1, o.calls, "a message drops it")

	give(s, map[string]v{token: {nil, 0}})
	_, err = s.Secret(ctx, token)
	require.ErrorIs(t, err, ErrNotSet)
	require.NotContains(t, out.String(), "plain-of")
	require.Panics(t, func() { _, _ = s.Secret(ctx, word) })
}

func TestDeclaration_Published(t *testing.T) {
	logs(t)
	s, b, c := sample().Needs("object_store"), &fakeBus{fail: true}, &fakeCache{value: entryOf(nil)}
	s.retry, s.every = time.Millisecond, time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	require.NoError(t, s.start(ctx, c, b))
	b.mu.Lock()
	b.fail = false
	b.mu.Unlock()
	const subject = "odin.huginn.settings.declared"
	require.Eventually(t, func() bool { _, ok := b.get(subject); return ok }, time.Second, time.Millisecond, "tried again")
	got, _ := b.get(subject)
	require.JSONEq(t, `{"product":"huginn","release":"0.0.0","constraints":[],"resources":["object_store"],"settings":[
	 {"name":"huginn.a.on","type":"bool","default":false,"write_role":"admin"},
	 {"name":"huginn.a.number","type":"number","default":5,"min":1,"max":10,"write_role":"admin"},
	 {"name":"huginn.a.word","type":"text","default":"a","allowed":["a","b","c"],"write_role":"admin"},
	 {"name":"huginn.a.words","type":"list","default":["x"],"max_items":2,"write_role":"owner"},
	 {"name":"huginn.a.titles","type":"map","default":{},"write_role":"admin","public":true},
	 {"name":"huginn.a.token","type":"secret","default":null,"write_role":"owner"}]}`, got)

	cancel()
	// It ends: after a while no more reads are made.
	require.Eventually(t, func() bool {
		n := c.count()
		for range 50 {
			if time.Sleep(time.Millisecond); c.count() != n {
				return false
			}
		}
		return true
	}, 2*time.Second, time.Millisecond)

	own := Declare("odin", nil)
	b = &fakeBus{}
	ctx, cancel = context.WithCancel(context.Background())
	defer cancel()
	require.NoError(t, own.start(ctx, c, b))
	require.Empty(t, b.sent, "the config service declares Odin's settings itself")
	require.Equal(t, 60*time.Second, own.every)
}

func TestDeclarationFailing_ReadsNoOftener(t *testing.T) {
	logs(t)
	s, c := sample(), &fakeCache{value: entryOf(map[string]v{})}
	s.retry, s.every = time.Millisecond, time.Hour
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	require.NoError(t, s.start(ctx, c, &fakeBus{fail: true}))
	require.True(t, s.Ready())
	require.Never(t, func() bool { return c.count() > 1 }, 100*time.Millisecond, time.Millisecond)
}

func TestResource_FieldsReadByAProductThatNeedsIt(t *testing.T) {
	logs(t)
	s := sample().Needs("mail", "object_store").OpenWith(&fakeOpener{})
	require.EqualValues(t, 587, s.Int("odin.resource.mail.port"))
	give(s, map[string]v{"odin.resource.mail.port": {25, 1}, "odin.resource.object_store.endpoint": {"https://s3.test", 1},
		"odin.resource.object_store.secret_key": {map[string]string{"sealed": "k"}, 1}})
	require.EqualValues(t, 25, s.Int("odin.resource.mail.port"))
	require.Equal(t, "https://s3.test", s.Text("odin.resource.object_store.endpoint"))
	plain, err := s.Secret(context.Background(), "odin.resource.object_store.secret_key")
	require.NoError(t, err)
	require.Equal(t, "plain-of-k", string(plain))
	require.Panics(t, func() { s.Text("odin.resource.trace_store.endpoint") }, "not needed")
	require.Panics(t, func() { s.Text("odin.resource.mail.port") }, "another type")
	require.Panics(t, func() { sample().Needs("disk") })
}

func TestDeclaration_NamesAWriteRole(t *testing.T) {
	d := Declare("huginn", []Def{{Name: "huginn.a", Type: "bool", Default: true},
		{Name: "huginn.b", Type: "bool", Default: true, WriteRole: "owner"}}).declaration()
	got, err := json.Marshal(d.Settings)
	require.NoError(t, err)
	require.JSONEq(t, `[{"name":"huginn.a","type":"bool","default":true,"write_role":"admin"},
	 {"name":"huginn.b","type":"bool","default":true,"write_role":"owner"}]`, string(got))
}
