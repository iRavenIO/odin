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
	asked   int
}

func newStack(t *testing.T) *stack {
	t.Helper()
	raw, err := sql.Open("sqlite3", filepath.Join(t.TempDir(), "d.sqlite"))
	require.NoError(t, err)
	raw.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = raw.Close() })
	s := &stack{t: t, raw: raw, members: NoMembers(), cache: &swapping{FakeCache: testkit.Cache(testkit.Clock(time.Unix(1, 0)))}}
	text, err := Tables("thing_")
	require.NoError(t, err)
	s.exec(text)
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
	s.asked++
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
	asked := s.asked
	began, err := k.Start(s.t.Context(), reason, above, "usr_a", request, NoHook())
	require.Less(s.t, s.asked-asked, 30, "it does not ask without end")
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
	if err != nil {
		require.Nil(s.t, b)
		return err
	}
	var key signed.JWK
	require.NoError(s.t, json.Unmarshal([]byte(public), &key))
	require.Equal(s.t, key.Kid, k.live.kid, "signed with a key that is not published")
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

// A head with the kid of nobody costs a question to the database and stops nothing.
func TestSign_AHeadWithAnotherKid(t *testing.T) {
	s := newStack(t)
	k := s.open()
	s.setHeads(map[string]string{"main": `{"v":1,"epoch":1,"seq":0,"kid":"x"}`})
	require.NoError(t, s.signs(k))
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
	for _, above := range []int64{topmost - 1, topmost, 1<<53 - 1} {
		_, err := s.start(k, signed.Restored, above, "r1")
		require.ErrorIs(t, err, ErrNoNumber, "%d: the hard bound needs a deleted head", above)
	}
	s.setHeads(nil)
	_, err := s.start(k, signed.Restored, topmost, "r1")
	require.ErrorIs(t, err, ErrNoNumber)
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

	_, err = s.start(k, signed.Restored, topmost-1, "r5")
	require.NoError(t, err)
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
