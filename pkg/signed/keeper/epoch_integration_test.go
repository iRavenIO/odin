//go:build integration

package keeper_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/iRavenIO/odin/pkg/cache"
	"github.com/iRavenIO/odin/pkg/rq"
	"github.com/iRavenIO/odin/pkg/sealer"
	"github.com/iRavenIO/odin/pkg/signed"
	"github.com/iRavenIO/odin/pkg/signed/keeper"
)

func (r *rig) exec(sql string, args ...any) {
	r.t.Helper()
	_, err := r.db.Exec(r.t.Context(), rq.Stmt{SQL: sql, Args: args})
	require.NoError(r.t, err)
}

func (r *rig) head(name string) (signed.Head, map[string]any) {
	r.t.Helper()
	text, there, err := r.cache.Get(r.t.Context(), r.headKey(name))
	require.NoError(r.t, err)
	require.True(r.t, there)
	h, err := signed.ReadHead([]byte(text))
	require.NoError(r.t, err)
	all := map[string]any{}
	require.NoError(r.t, json.Unmarshal([]byte(text), &all))
	return h, all
}

func (r *rig) falseHead(name string, epoch, seq int64) string {
	r.t.Helper()
	text := fmt.Sprintf(`{"v":1,"epoch":%d,"seq":%d,"kid":"x"}`, epoch, seq)
	require.NoError(r.t, r.cache.Set(r.t.Context(), r.headKey(name), text, 0))
	return text
}

func (r *rig) keyState(epoch int64) (state string) {
	r.t.Helper()
	require.NoError(r.t, r.db.QueryOne(r.t.Context(), rq.Weak, rq.Stmt{SQL: "SELECT state FROM " + r.prefix + "signing_key WHERE epoch = ?",
		Args: []any{epoch}}, &state))
	return state
}

// sign reads the state and signs with it, as a product does.
func (r *rig) sign(k *keeper.Keeper, name string) ([]byte, error) {
	r.t.Helper()
	epoch, seq := r.state(k, name)
	d := document(name)
	d.IssuedAt, d.Expires = r.clock.Now().Unix(), r.clock.Now().Unix()+3600
	return k.Sign(r.t.Context(), docType, d, epoch, seq)
}

func (r *rig) bump(k interface{ Bump(string) (rq.Stmt, error) }, name string) {
	r.t.Helper()
	s, err := k.Bump(name)
	require.NoError(r.t, err)
	_, err = r.db.Exec(r.t.Context(), s)
	require.NoError(r.t, err)
}

// walks shows that a device with a mark of the document before takes the new one.
func (r *rig) walks(k *keeper.Keeper, x signed.Expect) {
	r.t.Helper()
	b, err := r.sign(k, x.Name)
	require.NoError(r.t, err)
	x.Now = r.clock.Now()
	_, err = signed.Open(r.t.Context(), b, x)
	require.NoError(r.t, err)
}

func TestStart_Changed(t *testing.T) {
	r := newRig(t)
	k := r.open()
	old := r.device(k.Reader, "main")
	r.walks(k, old)
	before, _ := r.head("main")

	began, err := k.Start(t.Context(), signed.Changed, 0, "usr_a", "r1", keeper.NoHook())
	require.NoError(t, err)
	h, _ := r.head("main")
	require.Equal(t, signed.Head{Epoch: 2, Seq: 0, Kid: began.Kid}, h)
	require.NotEqual(t, before.Kid, h.Kid)
	require.Equal(t, keeper.Epoch{Epoch: 2, Kid: h.Kid, Reason: signed.Changed, Actor: "usr_a"}, began)
	require.Equal(t, []keeper.Epoch{began}, r.epochs)

	var list struct {
		Statements []struct {
			Signatures []json.RawMessage `json:"signatures"`
		} `json:"statements"`
	}
	require.NoError(t, json.Unmarshal(answer(t, k.Epochs()), &list))
	require.Len(t, list.Statements, 2)
	require.Len(t, list.Statements[1].Signatures, 2)
	require.Len(t, published(t, k.Reader), 2)
	r.walks(k, old)
	r.walks(k, r.device(k.Reader, "main"))

	r.clock.Add(time.Hour - time.Millisecond)
	require.NoError(t, k.Pass(t.Context()))
	require.Equal(t, "kept", r.keyState(1))
	r.clock.Add(time.Millisecond)
	require.NoError(t, k.Pass(t.Context()))
	require.Equal(t, "ended", r.keyState(1))
	require.Len(t, published(t, k.Reader), 1)
}

func TestStart_WithoutTheOldKey(t *testing.T) {
	r := newRig(t)
	k := r.open()
	old := r.device(k.Reader, "main")
	r.walks(k, old)
	seen := map[string]bool{}
	for i, reason := range []signed.Reason{signed.Stolen, signed.Lost, signed.Restored} {
		_, err := k.Start(t.Context(), signed.Changed, 0, "usr_a", fmt.Sprint("changed", i), keeper.NoHook())
		require.NoError(t, err)
		require.Len(t, published(t, k.Reader), 2)
		began, err := k.Start(t.Context(), reason, 0, "usr_a", string(reason), keeper.NoHook())
		require.NoError(t, err)
		keys := published(t, k.Reader)
		require.Len(t, keys, 1, "neither the old key nor one that was kept")
		require.Equal(t, began.Kid, keys[0].Kid)
		require.False(t, seen[began.Kid])
		seen[began.Kid] = true
		r.walks(k, old)
	}
}

func TestStart_LostWhenTheKeyDoesNotOpen(t *testing.T) {
	r := newRig(t)
	r.open()
	r.sealer.set(sealer.ErrOpen)
	k := r.open()
	_, err := r.sign(k, "main")
	require.ErrorIs(t, err, keeper.ErrKeyClosed)
	_, err = k.Start(t.Context(), signed.Changed, 0, "usr_a", "r1", keeper.NoHook())
	require.ErrorIs(t, err, keeper.ErrOldKey)
	require.ErrorContains(t, err, "lost")
	require.Equal(t, 1, r.count("epoch"))
	_, err = k.Start(t.Context(), signed.Lost, 0, "usr_a", "r2", keeper.NoHook())
	require.NoError(t, err)
	_, err = r.sign(k, "main")
	require.NoError(t, err)
}

func TestStart_RestoredAboveAnEpoch(t *testing.T) {
	r := newRig(t)
	k := r.open()
	old := r.device(k.Reader, "main")
	_, err := k.Start(t.Context(), signed.Changed, 0, "usr_a", "r1", keeper.NoHook())
	require.NoError(t, err)
	r.walks(k, old)
	began, err := k.Start(t.Context(), signed.Restored, 9, "usr_a", "r2", keeper.NoHook())
	require.NoError(t, err)
	require.EqualValues(t, 10, began.Epoch)
	r.walks(k, old)
	r.walks(k, r.device(k.Reader, "main"))

	_, err = k.Start(t.Context(), signed.Restored, 1<<53-1, "usr_a", "r3", keeper.NoHook())
	require.ErrorIs(t, err, keeper.ErrNoNumber)
}

func TestStart_TheHookIsPartOfIt(t *testing.T) {
	r := newRig(t)
	k := r.open()
	bump, err := k.Bump("second")
	require.NoError(t, err)
	broken := rq.Stmt{SQL: "INSERT INTO " + r.prefix + "epoch (epoch, reason, statement, at, actor) VALUES (1, 'first', '', 0, '')"}
	_, err = k.Start(t.Context(), signed.Restored, 0, "usr_a", "r1", keeper.WithHook(bump, broken))
	require.True(t, rq.IsConstraint(err), "%v", err)
	require.Equal(t, 1, r.count("signing_key"))
	require.Equal(t, 1, r.count("epoch"))
	epoch, seq := r.state(k, "second")
	require.Equal(t, []int64{1, 0}, []int64{epoch, seq})
	require.Equal(t, "live", r.keyState(1))
	require.Empty(t, r.epochs)
	_, err = r.sign(k, "main")
	require.NoError(t, err, "the old key still signs")

	_, err = k.Start(t.Context(), signed.Restored, 0, "usr_a", "r1", keeper.WithHook(bump))
	require.NoError(t, err)
	epoch, seq = r.state(k, "second")
	require.Equal(t, []int64{2, 1}, []int64{epoch, seq})
}

// failing is a cache that refuses to write while fail is set.
type failing struct {
	cache.Client
	fail bool
}

func (f *failing) Run(ctx context.Context, s *cache.Script, keys []string, args ...any) (any, error) {
	if f.fail {
		return nil, errors.New("the cache is away")
	}
	return f.Client.Run(ctx, s, keys, args...)
}

func TestStart_TheSameRequestFinishes(t *testing.T) {
	r := newRig(t)
	away := &failing{Client: r.cache}
	r.cache = away
	k := r.open()
	away.fail = true
	_, err := k.Start(t.Context(), signed.Stolen, 0, "usr_a", "r1", keeper.NoHook())
	require.Error(t, err)
	require.Equal(t, 2, r.count("epoch"))
	h, _ := r.head("main")
	require.EqualValues(t, 1, h.Epoch)
	require.Empty(t, r.epochs)

	away.fail = false
	r.lost = errors.New("no event")
	_, err = k.Start(t.Context(), signed.Stolen, 0, "usr_a", "r1", keeper.NoHook())
	require.ErrorIs(t, err, r.lost)
	r.lost = nil
	first, err := k.Start(t.Context(), signed.Stolen, 0, "usr_a", "r1", keeper.NoHook())
	require.NoError(t, err)
	again, err := r.open().Start(t.Context(), signed.Stolen, 0, "usr_b", "r1", keeper.NoHook())
	require.NoError(t, err)
	require.Equal(t, first, again)
	require.EqualValues(t, 2, first.Epoch)
	require.Equal(t, 2, r.count("epoch"))
	h, _ = r.head("second")
	require.Equal(t, signed.Head{Epoch: 2, Seq: 0, Kid: first.Kid}, h)
	_, err = k.Start(t.Context(), signed.Lost, 0, "usr_a", "r1", keeper.NoHook())
	require.ErrorIs(t, err, keeper.ErrRequest)
}

func TestStart_ManyAtOnce(t *testing.T) {
	r := newRig(t)
	reasons := []signed.Reason{signed.Changed, signed.Stolen, signed.Restored, signed.Changed}
	keepers := make([]*keeper.Keeper, len(reasons))
	for i := range keepers {
		keepers[i] = r.open()
	}
	old := r.device(keepers[0].Reader, "main")
	r.walks(keepers[0], old)
	var done sync.WaitGroup
	began, errs := make([]keeper.Epoch, 2*len(reasons)), make([]error, 2*len(reasons))
	for i := range began {
		done.Go(func() {
			n := i % len(reasons)
			above := int64(0)
			if reasons[n] == signed.Restored {
				above = 20
			}
			began[i], errs[i] = keepers[(i+i/len(reasons))%len(reasons)].Start(context.Background(), reasons[n], above, "usr_a", fmt.Sprint("r", n), keeper.NoHook())
		})
	}
	done.Wait()
	for i := range began {
		require.NoError(t, errs[i])
		require.Equal(t, began[i%len(reasons)], began[i], "one request, one epoch")
	}
	require.Equal(t, 1+len(reasons), r.count("epoch"))
	for _, k := range keepers {
		r.walks(k, old)
		r.walks(k, r.device(k.Reader, "main"))
	}
}

func TestStart_AnotherCopySignsWithTheNewKey(t *testing.T) {
	r := newRig(t)
	a, b := r.open(), r.open()
	device := r.device(b.Reader, "main")
	r.walks(b, device)
	epoch, seq := r.state(b, "main")
	_, err := a.Start(t.Context(), signed.Stolen, 0, "usr_a", "r1", keeper.NoHook())
	require.NoError(t, err)
	_, err = b.Sign(t.Context(), docType, document("main"), epoch, seq)
	require.ErrorIs(t, err, keeper.ErrEpoch, "what was read before the epoch")
	r.walks(b, device)
}

func TestHead_Members(t *testing.T) {
	r := newRig(t)
	given := map[string]any{"keys": []string{"a"}, "none": nil}
	r.members = keeper.WithMembers(func(_ context.Context, name string) (map[string]any, error) { return given, nil }, "keys", "none")
	k := r.open()
	_, err := k.Start(t.Context(), signed.Stolen, 0, "usr_a", "r1", keeper.NoHook())
	require.NoError(t, err)
	h, all := r.head("main")
	require.EqualValues(t, 2, h.Epoch)
	require.Equal(t, []any{"a"}, all["keys"])
	require.Contains(t, all, "none")

	for name, wrong := range map[string]map[string]any{
		"left out":       {"keys": 1},
		"one too much":   {"keys": 1, "none": 1, "more": 1},
		"another name":   {"keys": 1, "epoch": 9},
		"not JSON":       {"keys": 1, "none": func() {}},
		"a double name":  {"keys": 1, "none": json.RawMessage(`{"a":1,"a":2}`)},
		"nothing at all": nil,
	} {
		given = wrong
		r.bump(k, "main")
		require.Error(t, k.WriteHead(t.Context(), "main"), name)
		require.Error(t, k.Pass(t.Context()), name)
		after, _ := r.head("main")
		require.Equal(t, h, after, name)
	}
}

func TestHead_AnEmptiedCache(t *testing.T) {
	r := newRig(t)
	r.members = keeper.WithMembers(func(_ context.Context, name string) (map[string]any, error) {
		return map[string]any{"keys": name}, nil
	}, "keys")
	k := r.open()
	r.bump(k, "second")
	require.NoError(t, k.WriteHead(t.Context(), "second"))
	require.NoError(t, r.cache.Del(t.Context(), r.headKey("main")))
	require.NoError(t, r.cache.Set(t.Context(), r.headKey("second"), "nonsense", 0))
	for _, name := range []string{"main", "second"} {
		_, err := r.sign(k, name)
		require.ErrorIs(t, err, keeper.ErrHead)
	}
	require.NoError(t, k.Pass(t.Context()))
	for i, name := range []string{"main", "second"} {
		h, all := r.head(name)
		require.EqualValues(t, i, h.Seq)
		require.Equal(t, name, all["keys"])
		_, err := r.sign(k, name)
		require.NoError(t, err)
	}
	require.Empty(t, r.behind)
}

func TestHead_NeverLower(t *testing.T) {
	r := newRig(t)
	const copies, changes = 4, 5
	var done sync.WaitGroup
	errs := make([]error, copies)
	for i := range copies {
		k := r.open()
		done.Go(func() {
			s, err := k.Bump("main")
			for range changes {
				if err == nil {
					_, err = r.db.Exec(context.Background(), s)
				}
				if err == nil {
					err = k.WriteHead(context.Background(), "main")
				}
			}
			errs[i] = err
		})
	}
	done.Wait()
	for _, err := range errs {
		require.NoError(t, err)
	}
	h, _ := r.head("main")
	require.EqualValues(t, copies*changes, h.Seq)
	require.Empty(t, r.behind, "a change of another copy is no store that is behind")
}

// slow does something after the cache was read and before it is written.
type slow struct {
	cache.Client
	do func()
}

func (s *slow) Run(ctx context.Context, script *cache.Script, keys []string, args ...any) (any, error) {
	if s.do != nil {
		do := s.do
		s.do = nil
		do()
	}
	return s.Client.Run(ctx, script, keys, args...)
}

func TestHead_AWriteOfAnotherCopyInBetween(t *testing.T) {
	r := newRig(t)
	fast := r.open()
	late := &slow{Client: r.cache}
	r.cache = late
	k := r.open()
	r.bump(k, "main")
	late.do = func() {
		r.bump(fast, "main")
		require.NoError(t, fast.WriteHead(t.Context(), "main"))
	}
	require.NoError(t, k.WriteHead(t.Context(), "main"))
	h, _ := r.head("main")
	require.EqualValues(t, 2, h.Seq)
	require.Empty(t, r.behind)
}

func TestBump_InARequestThatFails(t *testing.T) {
	r := newRig(t)
	k := r.open()
	s, err := k.Bump("main")
	require.NoError(t, err)
	_, err = r.db.Exec(t.Context(), s, rq.Stmt{SQL: "INSERT INTO " + r.prefix + "state (name, epoch, seq) VALUES ('main', 1, 0)"})
	require.Error(t, err)
	_, seq := r.state(k, "main")
	require.Zero(t, seq)
	_, err = k.Bump("third")
	require.ErrorIs(t, err, keeper.ErrName)
	require.ErrorIs(t, k.WriteHead(t.Context(), "third"), keeper.ErrName)
}

func TestBehind(t *testing.T) {
	r := newRig(t)
	k := r.open()
	for range 3 {
		r.bump(k, "main")
	}
	require.NoError(t, k.WriteHead(t.Context(), "main"))
	was, _, err := r.cache.Get(t.Context(), r.headKey("main"))
	require.NoError(t, err)
	// The database comes back from a backup.
	r.exec("UPDATE " + r.prefix + "state SET seq = 1 WHERE name = 'main'")

	_, err = r.sign(k, "main")
	require.ErrorIs(t, err, keeper.ErrBehind, "also before the next pass")
	require.True(t, k.Behind())
	_, err = r.sign(k, "second")
	require.ErrorIs(t, err, keeper.ErrBehind, "the store is one")
	require.ErrorIs(t, k.WriteHead(t.Context(), "main"), keeper.ErrBehind)
	require.NoError(t, k.Pass(t.Context()))
	require.Equal(t, []bool{true}, r.behind)
	now, _, err := r.cache.Get(t.Context(), r.headKey("main"))
	require.NoError(t, err)
	require.Equal(t, was, now, "nothing is written")
	for _, reason := range []signed.Reason{signed.Changed, signed.Stolen, signed.Lost} {
		_, err = k.Start(t.Context(), reason, 0, "usr_a", string(reason), keeper.NoHook())
		require.ErrorIs(t, err, keeper.ErrBehind)
	}

	other := r.open()
	require.True(t, other.Behind(), "a copy that starts now sees it, and starts")
	r.behind = nil
	_, err = k.Start(t.Context(), signed.Restored, 0, "usr_a", "r1", keeper.NoHook())
	require.NoError(t, err)
	require.False(t, k.Behind())
	require.Equal(t, []bool{false}, r.behind)
	_, err = r.sign(k, "main")
	require.NoError(t, err)
	_, err = r.sign(other, "second")
	require.NoError(t, err, "the other copy looks again before it signs")
	require.False(t, other.Behind())
}

// The cache comes back empty together with an older database, under a copy that runs on.
func TestBehind_TheCacheIsEmptiedToo(t *testing.T) {
	r := newRig(t)
	k := r.open()
	_, err := k.Start(t.Context(), signed.Stolen, 0, "usr_a", "r1", keeper.NoHook())
	require.NoError(t, err)
	r.exec("UPDATE " + r.prefix + "signing_key SET state = 'ended' WHERE epoch = 2")
	r.exec("DELETE FROM " + r.prefix + "signing_key WHERE epoch = 2")
	r.exec("DELETE FROM " + r.prefix + "epoch WHERE epoch = 2")
	r.exec("UPDATE " + r.prefix + "signing_key SET state = 'live', ended_at = NULL WHERE epoch = 1")
	r.exec("UPDATE " + r.prefix + "state SET epoch = 1")
	for _, name := range []string{"main", "second"} {
		require.NoError(t, r.cache.Del(t.Context(), r.headKey(name)))
	}
	_, err = r.sign(k, "main")
	require.ErrorIs(t, err, keeper.ErrBehind)
	_, err = k.Start(t.Context(), signed.Changed, 0, "usr_a", "r2", keeper.NoHook())
	require.ErrorIs(t, err, keeper.ErrBehind)
	began, err := k.Start(t.Context(), signed.Restored, 0, "usr_a", "r3", keeper.NoHook())
	require.NoError(t, err)
	require.EqualValues(t, 3, began.Epoch)
	r.walks(k, r.device(k.Reader, "main"))
}

// The database comes back without any state: with empty tables, or without tables.
func TestBehind_TheDatabaseIsLost(t *testing.T) {
	r := newRig(t)
	k := r.open()
	r.bump(k, "main")
	require.NoError(t, k.WriteHead(t.Context(), "main"))
	was, _ := r.head("main")
	for _, table := range []string{"state", "epoch", "signing_key"} {
		r.exec("DELETE FROM " + r.prefix + table)
	}
	for range 2 {
		require.NoError(t, k.Pass(t.Context()))
		require.True(t, k.Behind())
	}
	require.Equal(t, []bool{true}, r.behind)
	reader, err := keeper.OpenReader(t.Context(), r.config().ReaderConfig)
	require.NoError(t, err)
	require.True(t, reader.Behind())

	r.behind = nil
	fresh := r.open()
	r.bump(fresh, "main")
	require.ErrorIs(t, fresh.WriteHead(t.Context(), "main"), keeper.ErrBehind)
	require.NoError(t, reader.Pass(t.Context()))
	require.True(t, reader.Behind())
	require.Equal(t, []bool{true}, r.behind, "told once, by the fresh copy, and no end")
	h, _ := r.head("main")
	require.Equal(t, was, h, "the new first key writes over nothing")

	began, err := fresh.Start(t.Context(), signed.Restored, 0, "usr_a", "r1", keeper.NoHook())
	require.NoError(t, err)
	require.EqualValues(t, 2, began.Epoch)
	require.NoError(t, reader.Pass(t.Context()))
	require.NoError(t, k.Pass(t.Context()))
	require.False(t, fresh.Behind() || reader.Behind() || k.Behind())
	_, err = r.sign(k, "main")
	require.NoError(t, err)

	for _, table := range []string{"state", "signing_key"} {
		r.exec("ALTER TABLE " + r.prefix + table + " RENAME TO " + r.prefix + table + "_away")
	}
	defer func() {
		for _, table := range []string{"state", "signing_key"} {
			r.exec("ALTER TABLE " + r.prefix + table + "_away RENAME TO " + r.prefix + table)
		}
	}()
	require.ErrorIs(t, reader.WriteHead(t.Context(), "main"), keeper.ErrBehind)
}

func TestBehind_AnEpochOfTheHeads(t *testing.T) {
	r := newRig(t)
	k := r.open()
	r.falseHead("second", 7, 3)
	require.NoError(t, k.Pass(t.Context()))
	require.True(t, k.Behind())
	began, err := k.Start(t.Context(), signed.Restored, 0, "usr_a", "r1", keeper.NoHook())
	require.NoError(t, err)
	require.EqualValues(t, 8, began.Epoch)
	require.False(t, k.Behind())
}

func TestReader_WritesHeads(t *testing.T) {
	r := newRig(t)
	k := r.open()
	reader, err := keeper.OpenReader(t.Context(), r.config().ReaderConfig)
	require.NoError(t, err)
	r.bump(reader, "main")
	require.NoError(t, reader.WriteHead(t.Context(), "main"))
	h, _ := r.head("main")
	require.EqualValues(t, 1, h.Seq)
	require.NoError(t, r.cache.Del(t.Context(), r.headKey("main")))
	require.NoError(t, reader.Pass(t.Context()))
	r.head("main")
	require.False(t, reader.Behind())
	var signs any = reader
	_, can := signs.(interface {
		Sign(context.Context, string, keeper.Document, int64, int64) ([]byte, error)
	})
	require.False(t, can)
	_, can = signs.(interface {
		Start(context.Context, signed.Reason, int64, string, string, keeper.Hook) (keeper.Epoch, error)
	})
	require.False(t, can)
	_, err = r.sign(k, "main")
	require.NoError(t, err)
}

func TestOpen_TheHeadOfEveryName(t *testing.T) {
	r := newRig(t)
	reader, err := keeper.OpenReader(t.Context(), r.config().ReaderConfig)
	require.NoError(t, err)
	_, there, err := r.cache.Get(t.Context(), r.headKey("main"))
	require.NoError(t, err)
	require.False(t, there, "no epoch, no head")
	require.ErrorIs(t, reader.WriteHead(t.Context(), "main"), keeper.ErrNoEpoch)
	k := r.open()
	for _, name := range []string{"main", "second"} {
		h, _ := r.head(name)
		require.Equal(t, signed.Head{Epoch: 1, Kid: published(t, k.Reader)[0].Kid}, h)
	}
}
