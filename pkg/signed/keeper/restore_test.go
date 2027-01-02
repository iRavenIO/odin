package keeper

import (
	"context"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	_ "github.com/ncruces/go-sqlite3/driver"
	"github.com/stretchr/testify/require"

	"github.com/iRavenIO/odin/pkg/cache"
	"github.com/iRavenIO/odin/pkg/rq"
	"github.com/iRavenIO/odin/pkg/signed"
	"github.com/iRavenIO/odin/pkg/testkit"
)

// open is a sealer that hides nothing.
type open struct{}

func (open) Seal(_ context.Context, _ string, plaintext []byte, aad string) (string, error) {
	return aad + "|" + hex.EncodeToString(plaintext), nil
}

func (open) Open(_ context.Context, _, sealed, aad string) ([]byte, error) {
	plain, ok := strings.CutPrefix(sealed, aad+"|")
	if !ok {
		return nil, errors.New("another place")
	}
	return hex.DecodeString(plain)
}

// swapping does what swap.lua does.
type swapping struct {
	*testkit.FakeCache
	mu sync.Mutex
}

func (s *swapping) Run(ctx context.Context, _ *cache.Script, keys []string, args ...any) (any, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now, there, err := s.Get(ctx, keys[0])
	if err != nil {
		return nil, err
	}
	if there != (args[0] == "1") || there && now != args[1] {
		return int64(0), nil
	}
	return int64(1), s.Set(ctx, keys[0], args[2].(string), 0)
}

// stack is SQLite behind the two requests of rqlite, and a cache, both in the test's own memory and folder.
type stack struct {
	t       *testing.T
	raw     *sql.DB
	db      *rq.DB
	cache   *swapping
	members Members
	behind  []bool
	// asked and drop are touched by the server too, which can still be at work when the client has given up. drop is how
	// many answers to a write are lost after the write was done or refused.
	asked, drop atomic.Int64
}

func newStack(t *testing.T) *stack {
	t.Helper()
	raw, err := sql.Open("sqlite3", filepath.Join(t.TempDir(), "d.sqlite"))
	require.NoError(t, err)
	raw.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = raw.Close() })
	s := &stack{t: t, raw: raw, members: NoMembers(), cache: &swapping{FakeCache: testkit.Cache(testkit.Clock(time.Unix(1, 0)))}}
	s.tables()
	srv := httptest.NewServer(http.HandlerFunc(s.answer))
	t.Cleanup(srv.Close)
	s.db, err = rq.Open(srv.URL)
	require.NoError(t, err)
	return s
}

func (s *stack) exec(text string) {
	s.t.Helper()
	_, err := s.raw.Exec(text)
	require.NoError(s.t, err)
}

func (s *stack) answer(w http.ResponseWriter, r *http.Request) {
	var stmts [][]any
	dec := json.NewDecoder(r.Body)
	dec.UseNumber()
	if err := dec.Decode(&stmts); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	s.asked.Add(1)
	tx, err := s.raw.Begin()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	defer func() { _ = tx.Rollback() }()
	var results []any
	failed := false
	for _, st := range stmts {
		args := st[1:]
		for i, a := range args {
			if n, ok := a.(json.Number); ok {
				args[i], _ = n.Int64()
			}
		}
		one, err := run(tx, strings.Contains(r.URL.Path, "query"), st[0].(string), args)
		if err != nil {
			results, failed = append(results, map[string]any{"error": err.Error()}), true
			break
		}
		results = append(results, one)
	}
	if !failed {
		_ = tx.Commit()
	}
	if s.drop.Load() > 0 && strings.Contains(r.URL.Path, "execute") {
		s.drop.Add(-1)
		panic(http.ErrAbortHandler)
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"results": results})
}

func run(tx *sql.Tx, query bool, text string, args []any) (any, error) {
	if !query {
		res, err := tx.Exec(text, args...)
		if err != nil {
			return nil, err
		}
		n, _ := res.RowsAffected()
		return map[string]any{"rows_affected": n}, nil
	}
	rows, err := tx.Query(text, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	columns, err := rows.Columns()
	if err != nil {
		return nil, err
	}
	values := [][]any{}
	for rows.Next() {
		row, at := make([]any, len(columns)), make([]any, len(columns))
		for i := range row {
			at[i] = &row[i]
		}
		if err := rows.Scan(at...); err != nil {
			return nil, err
		}
		values = append(values, row)
	}
	return map[string]any{"columns": columns, "types": make([]string, len(columns)), "values": values}, rows.Err()
}

// backup keeps the tables as they are, and restore puts them back.
func (s *stack) backup() {
	for _, table := range []string{"signing_key", "epoch", "state"} {
		s.exec("CREATE TABLE kept_" + table + " AS SELECT * FROM thing_" + table)
	}
}

func (s *stack) restore() {
	for _, table := range []string{"signing_key", "epoch", "state"} {
		s.exec("DELETE FROM thing_" + table)
		s.exec("INSERT INTO thing_" + table + " SELECT * FROM kept_" + table)
	}
}

var heads = map[string]string{"main": "thing:live:main", "second": "thing:live:second"}

func (s *stack) heads() map[string]string {
	s.t.Helper()
	out := map[string]string{}
	for name, key := range heads {
		text, there, err := s.cache.Get(s.t.Context(), key)
		require.NoError(s.t, err)
		if there {
			out[name] = text
		}
	}
	return out
}

func (s *stack) setHeads(to map[string]string) {
	s.t.Helper()
	for name, key := range heads {
		require.NoError(s.t, s.cache.Del(s.t.Context(), key))
		if text, ok := to[name]; ok {
			require.NoError(s.t, s.cache.Set(s.t.Context(), key, text, 0))
		}
	}
}

func (s *stack) open() *Keeper {
	s.t.Helper()
	c := whole(s.t, s.db)
	c.Names, c.Cache, c.Members, c.Sealer = heads, s.cache, s.members, open{}
	c.OnBehind = func(_ context.Context, behind bool) { s.behind = append(s.behind, behind) }
	k, err := Open(s.t.Context(), c)
	require.NoError(s.t, err)
	return k
}

func (s *stack) start(k *Keeper, reason signed.Reason, above int64, request string) (Epoch, error) {
	asked := s.asked.Load()
	began, err := k.Start(s.t.Context(), reason, above, "usr_a", request, NoHook())
	require.Less(s.t, s.asked.Load()-asked, int64(30), "it does not ask without end")
	return began, err
}

// signs reads the state and signs with it, and looks that the key is the one that the database publishes.
func (s *stack) signs(k *Keeper) error {
	s.t.Helper()
	var epoch, seq int64
	var public string
	require.NoError(s.t, s.raw.QueryRow("SELECT epoch, seq FROM thing_state WHERE name = 'main'").Scan(&epoch, &seq))
	require.NoError(s.t, s.raw.QueryRow("SELECT public_jwk FROM thing_signing_key WHERE state = 'live'").Scan(&public))
	b, err := k.Sign(s.t.Context(), "thing+jws", Document{Name: "main", IssuedAt: 1, Expires: 2, Body: []byte("{}")}, epoch, seq)
	kid, unsigned := k.Kid(s.t.Context(), "main", epoch, seq)
	require.Equal(s.t, err, unsigned, "Kid refuses what Sign refuses")
	if err != nil {
		require.Nil(s.t, b)
		require.Empty(s.t, kid)
		return err
	}
	var key signed.JWK
	require.NoError(s.t, json.Unmarshal([]byte(public), &key))
	require.Equal(s.t, key.Kid, k.live.kid, "signed with a key that is not published")
	require.Equal(s.t, key.Kid, kid)
	return nil
}

func (s *stack) bump(k *Keeper) {
	s.t.Helper()
	b, err := k.Bump("main")
	require.NoError(s.t, err)
	_, err = s.db.Exec(s.t.Context(), b)
	require.NoError(s.t, err)
	require.NoError(s.t, k.WriteHead(s.t.Context(), "main"))
}

func TestRestore_UnderARunningKeeper(t *testing.T) {
	for _, cached := range []string{"emptied", "put back too", "still above"} {
		t.Run(cached, func(t *testing.T) {
			s := newStack(t)
			k := s.open()
			s.backup()
			was := s.heads()
			for i, reason := range []signed.Reason{signed.Changed, signed.Stolen} {
				_, err := s.start(k, reason, 0, fmt.Sprint("before", i))
				require.NoError(t, err)
			}
			require.NoError(t, s.signs(k))

			s.restore()
			switch cached {
			case "emptied":
				s.setHeads(nil)
			case "put back too":
				s.setHeads(was)
			}
			require.ErrorIs(t, s.signs(k), ErrBehind, "before any pass")
			require.True(t, k.Behind())
			require.NoError(t, k.Pass(t.Context()))
			require.True(t, k.Behind())
			require.Equal(t, []bool{true}, s.behind)
			for _, reason := range []signed.Reason{signed.Changed, signed.Stolen, signed.Lost} {
				_, err := s.start(k, reason, 0, "after "+string(reason))
				require.ErrorIs(t, err, ErrBehind)
			}
			began, err := s.start(k, signed.Restored, 0, "restored")
			require.NoError(t, err)
			require.EqualValues(t, 4, began.Epoch)
			require.NoError(t, s.signs(k))
			require.False(t, k.Behind())
			require.Equal(t, []bool{true, false}, s.behind)
			began, err = s.start(k, signed.Restored, 0, "restored again")
			require.NoError(t, err)
			require.EqualValues(t, 5, began.Epoch)
			require.NoError(t, s.signs(k))
			_, err = s.start(k, signed.Changed, 0, "changed")
			require.NoError(t, err)
			require.NoError(t, s.signs(k))
		})
	}
}

// A copy that was started after the restore knows nothing of the epochs before it, and begins the same numbers again.
func TestRestore_TheNumbersComeASecondTime(t *testing.T) {
	s := newStack(t)
	old := s.open()
	s.backup()
	for i := range 2 {
		_, err := s.start(old, signed.Stolen, 0, fmt.Sprint("before", i))
		require.NoError(t, err)
	}
	require.NoError(t, s.signs(old))
	s.restore()
	s.setHeads(nil)
	fresh := s.open()
	require.NoError(t, s.signs(fresh))
	for epoch := int64(2); epoch <= 3; epoch++ {
		began, err := s.start(fresh, signed.Restored, 0, fmt.Sprint("fresh", epoch))
		require.NoError(t, err)
		require.Equal(t, epoch, began.Epoch)
		require.NoError(t, s.signs(fresh))
		require.ErrorIs(t, s.signs(old), ErrBehind)
	}
	began, err := s.start(old, signed.Restored, 0, "old")
	require.NoError(t, err)
	require.EqualValues(t, 4, began.Epoch)
	require.NoError(t, s.signs(old))
	require.NoError(t, s.signs(fresh))
}

func TestRestore_OneChangeBehind(t *testing.T) {
	s := newStack(t)
	k := s.open()
	s.bump(k)
	s.backup()
	s.bump(k)
	s.restore()
	s.setHeads(nil)
	require.ErrorIs(t, k.WriteHead(t.Context(), "main"), ErrBehind)
	require.ErrorIs(t, s.signs(k), ErrBehind)
	require.Empty(t, s.heads()["main"])
}

// empty takes every row away, as a new database does, and gone the tables too.
func (s *stack) empty() {
	for _, table := range []string{"signing_key", "epoch", "state"} {
		s.exec("DELETE FROM thing_" + table)
	}
}

func (s *stack) gone() {
	for _, table := range []string{"signing_key", "epoch", "state"} {
		s.exec("DROP TABLE thing_" + table)
	}
}

func (s *stack) tables() {
	s.t.Helper()
	text, err := Tables("thing_")
	require.NoError(s.t, err)
	s.exec(text)
}

// reader opens a copy that never signs, with a list of its own of what OnBehind was told.
func (s *stack) reader() (*Reader, *[]bool) {
	s.t.Helper()
	told := new([]bool)
	r, err := OpenReader(s.t.Context(), ReaderConfig{DB: s.db, Prefix: "thing_", Names: heads, Cache: s.cache, Members: s.members,
		OnBehind: func(_ context.Context, behind bool) { *told = append(*told, behind) }})
	require.NoError(s.t, err)
	return r, told
}

func TestLost_TheStateIsGone(t *testing.T) {
	for how, lose := range map[string]func(*stack){"no rows": (*stack).empty, "no tables": (*stack).gone} {
		for _, cached := range []string{"above", "emptied"} {
			t.Run(how+", the cache "+cached, func(t *testing.T) {
				s := newStack(t)
				k := s.open()
				s.bump(k)
				if cached == "emptied" {
					s.setHeads(nil)
				}
				was := s.heads()
				lose(s)
				for range 2 {
					require.ErrorIs(t, k.WriteHead(t.Context(), "main"), ErrBehind)
					require.NoError(t, k.Reader.Pass(t.Context()))
					require.True(t, k.Behind())
				}
				require.Equal(t, []bool{true}, s.behind)
				require.Equal(t, was, s.heads(), "nothing is written")
			})
		}
	}
}

func TestLost_AReaderThatStartsAfterwards(t *testing.T) {
	s := newStack(t)
	s.open()
	was := s.heads()
	s.empty()
	r, told := s.reader()
	require.True(t, r.Behind())
	require.NoError(t, r.Pass(t.Context()))
	require.Equal(t, []bool{true}, *told)
	require.Equal(t, was, s.heads())
}

func TestLost_AFreshInstallationIsNot(t *testing.T) {
	s := newStack(t)
	r, told := s.reader()
	require.ErrorIs(t, r.WriteHead(t.Context(), "main"), ErrNoEpoch)
	k := s.open()
	require.NoError(t, r.Pass(t.Context()))
	require.NoError(t, k.Pass(t.Context()))
	require.NoError(t, s.signs(k))
	require.False(t, r.Behind() || k.Behind())
	require.Empty(t, *told)
	require.Empty(t, s.behind)
}

// An error is told as it is unless the database itself says that its tables are gone.
func TestLost_AnErrorIsNoLoss(t *testing.T) {
	s := newStack(t)
	r, _ := s.reader()
	s.gone()
	var refused *rq.SQLError
	require.ErrorAs(t, r.WriteHead(t.Context(), "main"), &refused, "no trace of a state")
	s.tables()
	k := s.open()

	s.exec("ALTER TABLE thing_state RENAME COLUMN seq TO other")
	require.ErrorAs(t, k.WriteHead(t.Context(), "main"), &refused, "the tables are there")
	s.exec("ALTER TABLE thing_state RENAME COLUMN other TO seq")
	require.NoError(t, s.raw.Close())
	err := k.WriteHead(t.Context(), "main")
	require.Error(t, err)
	require.NotErrorIs(t, err, ErrBehind)
	require.False(t, k.Behind())
}

// The signing service starts again on the empty database and begins the numbers of before with another key.
func TestLost_ANewFirstKeyDoesNotHideIt(t *testing.T) {
	for _, changes := range []int{0, 1} {
		for _, cached := range []string{"above", "emptied after it was seen", "written by a copy that saw nothing"} {
			t.Run(fmt.Sprintf("seq %d, the cache %s", changes, cached), func(t *testing.T) {
				s := newStack(t)
				first := s.open()
				for range changes {
					s.bump(first)
				}
				was := s.heads()
				s.behind = nil
				s.empty()
				r, told := s.reader()
				require.True(t, r.Behind())

				if cached != "above" {
					s.setHeads(nil)
				}
				k := s.open()
				if cached == "above" {
					bump, err := k.Bump("main")
					require.NoError(t, err)
					_, err = s.db.Exec(t.Context(), bump)
					require.NoError(t, err)
					require.ErrorIs(t, k.WriteHead(t.Context(), "main"), ErrBehind)
					require.ErrorIs(t, s.signs(k), ErrBehind)
					require.Equal(t, []bool{true}, s.behind)
					require.Equal(t, was, s.heads())
				}
				if cached == "emptied after it was seen" {
					s.setHeads(nil)
				}
				for range 2 {
					require.NoError(t, r.Pass(t.Context()))
					require.True(t, r.Behind())
				}
				require.Equal(t, []bool{true}, *told, "no end was told")

				began, err := s.start(k, signed.Restored, 0, "r1")
				require.NoError(t, err)
				require.EqualValues(t, 2, began.Epoch)
				require.False(t, k.Behind())
				require.NoError(t, s.signs(k))
				require.NoError(t, r.Pass(t.Context()))
				require.False(t, r.Behind())
				require.Equal(t, []bool{true, false}, *told)
			})
		}
	}
}

// broken is a cache that does not write.
type broken struct{ *swapping }

func (broken) Run(context.Context, *cache.Script, []string, ...any) (any, error) {
	return nil, errors.New("no write")
}

func TestLost_AnErrorInBetweenEndsNothing(t *testing.T) {
	s := newStack(t)
	s.open()
	s.empty()
	r, told := s.reader()
	k := s.open()
	s.setHeads(nil)
	_, err := s.start(k, signed.Restored, 0, "r1")
	require.NoError(t, err)
	s.setHeads(nil)
	r.base.Cache = broken{s.cache}
	require.Error(t, r.Pass(t.Context()))
	require.True(t, r.Behind())
	require.EqualValues(t, 1, r.lostHead("main").Epoch, "still kept")
	r.base.Cache = s.cache
	require.NoError(t, r.Pass(t.Context()))
	require.Equal(t, []bool{true, false}, *told)
	require.Zero(t, r.lostHead("main"))
}

// A copy that saw the lost head begins above it, also when the head is gone by then. A false one uses up no numbers.
func TestLost_TheNumberOfTheNextEpoch(t *testing.T) {
	for lost, next := range map[int64]int64{7: 8, 1 + farAbove: 2 + farAbove, 2 + farAbove: 2, topmost: 2} {
		t.Run(fmt.Sprint(lost), func(t *testing.T) {
			s := newStack(t)
			s.open()
			s.setHeads(map[string]string{"second": fmt.Sprintf(`{"v":1,"epoch":%d,"seq":0,"kid":"x"}`, lost)})
			s.empty()
			r, _ := s.reader()
			require.True(t, r.Behind())
			s.setHeads(nil)
			k := s.open()
			k.lose("second", r.lostHead("second"))
			_, err := s.start(k, signed.Stolen, 0, "r1")
			require.ErrorIs(t, err, ErrBehind)
			began, err := s.start(k, signed.Restored, 0, "r2")
			require.NoError(t, err)
			require.Equal(t, next, began.Epoch)
			require.False(t, k.Behind())
			require.NoError(t, s.signs(k))
		})
	}
}

// The epoch was written and the answer lost: the same request ends the loss too. A request of the backup does not.
func TestLost_TheSameRequestFinishes(t *testing.T) {
	falseHead := map[string]string{"second": fmt.Sprintf(`{"v":1,"epoch":%d,"seq":0,"kid":"x"}`, int64(topmost))}
	for _, dropped := range []int64{1, 20} {
		t.Run(fmt.Sprint(dropped), func(t *testing.T) {
			s := newStack(t)
			k := s.open()
			s.empty()
			s.setHeads(falseHead)
			require.NoError(t, k.Reader.Pass(t.Context()))
			s.setHeads(nil)
			s.open()
			s.setHeads(nil)
			s.drop.Store(dropped)
			began, err := s.start(k, signed.Restored, 0, "r1")
			if dropped > 1 {
				require.Error(t, err, "no answer at all")
				require.Positive(t, s.drop.Load())
				s.drop.Store(0)
				began, err = s.start(k, signed.Restored, 0, "r1")
			}
			require.NoError(t, err)
			require.Zero(t, s.drop.Load())
			require.EqualValues(t, 2, began.Epoch)
			require.False(t, k.Behind())
			require.NoError(t, s.signs(k))
		})
	}

	for _, by := range []string{"another copy", "this copy"} {
		t.Run("in the backup, begun by "+by, func(t *testing.T) {
			s := newStack(t)
			k := s.open()
			first := k
			if by == "another copy" {
				first = s.open()
			}
			_, err := s.start(first, signed.Restored, 0, "r1")
			require.NoError(t, err)
			s.backup()
			s.empty()
			s.setHeads(map[string]string{"main": `{"v":1,"epoch":7,"seq":0,"kid":"x"}`})
			require.NoError(t, k.Reader.Pass(t.Context()))
			s.setHeads(nil)
			s.restore()
			_, err = s.start(k, signed.Restored, 0, "r1")
			require.ErrorIs(t, err, ErrBehind)
			require.True(t, k.Behind())
			began, err := s.start(k, signed.Restored, 0, "r2")
			require.NoError(t, err)
			require.EqualValues(t, 8, began.Epoch)
		})
	}
}

// Nothing on the server shows a restore when the cache is empty and every copy was started again. A signed list then lacks
// what was added after the backup. README.md, "After a restore", says so.
func TestRestore_NobodySeesItWithoutHeadsAndMemory(t *testing.T) {
	s := newStack(t)
	before := s.open()
	s.backup()
	s.bump(before)
	s.restore()
	s.setHeads(nil)
	fresh := s.open()
	require.NoError(t, s.signs(fresh))
	require.False(t, fresh.Behind())
	h, err := signed.ReadHead([]byte(s.heads()["main"]))
	require.NoError(t, err)
	require.Zero(t, h.Seq, "the head of before the change is published again")
}

// The present epoch with another key is an epoch of a database that was lost. An older epoch costs a question and stops
// nothing.
func TestSign_AHeadWithAnotherKid(t *testing.T) {
	s := newStack(t)
	k := s.open()
	_, err := s.start(k, signed.Stolen, 0, "r1")
	require.NoError(t, err)
	s.setHeads(map[string]string{"main": `{"v":1,"epoch":1,"seq":9,"kid":"x"}`})
	require.NoError(t, s.signs(k))
	require.Empty(t, s.behind)
	s.setHeads(map[string]string{"main": `{"v":1,"epoch":2,"seq":0,"kid":"x"}`})
	require.ErrorIs(t, s.signs(k), ErrBehind)
	s.setHeads(nil)
	require.NoError(t, k.Pass(t.Context()))
	require.NoError(t, s.signs(k))
	require.Equal(t, []bool{true, false}, s.behind)
}

func TestStart_AFalseHeadUsesUpNoNumbers(t *testing.T) {
	s := newStack(t)
	k := s.open()
	good := s.heads()
	head := func(epoch int64) {
		s.setHeads(map[string]string{"main": good["main"], "second": fmt.Sprintf(`{"v":1,"epoch":%d,"seq":0,"kid":"x"}`, epoch)})
	}
	for _, epoch := range []int64{1<<53 - 2, topmost, 1 + farAbove + 1} {
		head(epoch)
		_, err := s.start(k, signed.Restored, 0, "r1")
		require.ErrorIs(t, err, ErrNoNumber, epoch)
		require.ErrorContains(t, err, "thing:live:second")
	}
	head(topmost)
	for _, above := range []int64{topmost - 2, topmost - 1, topmost, 1<<53 - 1} {
		_, err := s.start(k, signed.Restored, above, "r1")
		require.ErrorIs(t, err, ErrNoNumber, "%d: the hard bound needs a deleted head", above)
	}
	s.setHeads(nil)
	for _, above := range []int64{topmost - 1, topmost} {
		_, err := s.start(k, signed.Restored, above, "r1")
		require.ErrorIs(t, err, ErrNoNumber, above)
	}
	began, err := s.start(k, signed.Stolen, 0, "r2")
	require.NoError(t, err)
	require.EqualValues(t, 2, began.Epoch, "nothing was used up")

	head(2 + farAbove)
	began, err = s.start(k, signed.Restored, 0, "r3")
	require.NoError(t, err)
	last := began.Epoch
	require.EqualValues(t, 2+farAbove+1, last)
	head(last + farAbove + 1)
	_, err = s.start(k, signed.Restored, last+farAbove, "r4")
	require.ErrorIs(t, err, ErrNoNumber)
	began, err = s.start(k, signed.Restored, last+farAbove+1, "r4")
	require.NoError(t, err, "the owner named it")
	require.Equal(t, last+farAbove+2, began.Epoch)

	// The highest epoch that restored begins is one under the bound, so its own head is never too high to be true.
	began, err = s.start(k, signed.Restored, topmost-2, "r5")
	require.NoError(t, err)
	require.EqualValues(t, topmost-1, began.Epoch)
	require.NoError(t, s.signs(k))
	_, err = s.start(k, signed.Restored, 0, "r6")
	require.ErrorIs(t, err, ErrNoNumber)
	require.NotContains(t, err.Error(), "delete it", "the true head is not called false: the numbers have ended")
	for _, reason := range []signed.Reason{signed.Changed, signed.Stolen} {
		_, err = s.start(k, reason, 0, "above "+string(reason))
		require.NoError(t, err, "a key can always be replaced")
		require.NoError(t, s.signs(k))
	}
}

func TestStart_AMemberLeftOut(t *testing.T) {
	s := newStack(t)
	given := map[string]any{"keys": 1}
	s.members = WithMembers(func(context.Context, string) (map[string]any, error) { return given, nil }, "keys")
	k := s.open()
	before := s.heads()
	given = map[string]any{}
	_, err := s.start(k, signed.Stolen, 0, "r1")
	require.ErrorIs(t, err, ErrMembers)
	require.Equal(t, before, s.heads(), "no head without the member")
	given = map[string]any{"keys": 2}
	began, err := s.start(k, signed.Stolen, 0, "r1")
	require.NoError(t, err)
	for _, text := range s.heads() {
		require.Contains(t, text, `"keys":2`)
		h, err := signed.ReadHead([]byte(text))
		require.NoError(t, err)
		require.Equal(t, began.Epoch, h.Epoch)
	}
}

func TestStart_AnEndedKeyLosesItsSealedForm(t *testing.T) {
	s := newStack(t)
	k := s.open()
	sealed := func(epoch int64) (n int) {
		require.NoError(t, s.raw.QueryRow("SELECT length(sealed_private) FROM thing_signing_key WHERE epoch = ?", epoch).Scan(&n))
		return n
	}
	for i, reason := range []signed.Reason{signed.Changed, signed.Stolen, signed.Lost, signed.Restored} {
		_, err := s.start(k, reason, 0, string(reason))
		require.NoError(t, err)
		require.Positive(t, sealed(int64(i)+2))
		if reason != signed.Changed {
			for epoch := range int64(i) + 1 {
				require.Zero(t, sealed(epoch+1), "%s: epoch %d", reason, epoch+1)
			}
		}
	}
}
