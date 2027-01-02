//go:build integration

package keeper_test

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/iRavenIO/odin/pkg/cache"
	"github.com/iRavenIO/odin/pkg/httpx"
	"github.com/iRavenIO/odin/pkg/logx"
	"github.com/iRavenIO/odin/pkg/rq"
	"github.com/iRavenIO/odin/pkg/sealer"
	"github.com/iRavenIO/odin/pkg/signed"
	"github.com/iRavenIO/odin/pkg/signed/keeper"
	"github.com/iRavenIO/odin/pkg/testkit"
)

const (
	issuer  = "https://odin.example.com/thing"
	docType = "thing-current+jws"
	start   = 1798400000
)

// spy is a sealer that remembers the plain values and can refuse to open.
type spy struct {
	keeper.Sealer
	mu     sync.Mutex
	plain  [][]byte
	refuse error
	opens  int
}

func (s *spy) Seal(ctx context.Context, key string, plaintext []byte, aad string) (string, error) {
	s.mu.Lock()
	s.plain = append(s.plain, bytes.Clone(plaintext))
	s.mu.Unlock()
	return s.Sealer.Seal(ctx, key, plaintext, aad)
}

func (s *spy) Open(ctx context.Context, key, sealed, aad string) ([]byte, error) {
	s.mu.Lock()
	s.opens++
	refuse := s.refuse
	s.mu.Unlock()
	if refuse != nil {
		return nil, refuse
	}
	return s.Sealer.Open(ctx, key, sealed, aad)
}

func (s *spy) set(refuse error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.refuse = refuse
}

type rig struct {
	t      *testing.T
	env    *testkit.Env
	db     *rq.DB
	sealer *spy
	clock  *testkit.FakeClock
	prefix string
	cache  cache.Client

	members keeper.Members
	mu      sync.Mutex
	behind  []bool
	epochs  []keeper.Epoch
	// lost is what OnEpoch answers.
	lost error
}

func (r *rig) headKey(name string) string { return cache.Key("signedtest", r.prefix, name) }

func newRig(t *testing.T) *rig {
	t.Helper()
	e := testkit.Stack(t)
	s, err := sealer.OpenWithTokenFile(e.Var("ODIN_KEYSERVICE_URL"), e.KeyServiceTokenFile(), e.Name())
	require.NoError(t, err)
	r := &rig{t: t, env: e, db: e.DB(), sealer: &spy{Sealer: s}, clock: testkit.Clock(time.Unix(start, 0)), cache: e.Cache(), members: keeper.NoMembers()}
	r.prefix = r.tables("signedtest_")
	return r
}

// tables makes the tables of a prefix of the test's own, and drops them at the end.
func (r *rig) tables(prefix string) string {
	r.t.Helper()
	prefix += strings.TrimPrefix(r.env.Tenant, "tnt_") + "_"
	sql, err := keeper.Tables(prefix)
	require.NoError(r.t, err)
	var stmts []rq.Stmt
	for _, s := range strings.Split(sql, ";\n") {
		if strings.TrimSpace(s) != "" {
			stmts = append(stmts, rq.Stmt{SQL: s})
		}
	}
	_, err = r.db.Exec(r.t.Context(), stmts...)
	require.NoError(r.t, err)
	r.t.Cleanup(func() {
		for _, name := range []string{"main", "second"} {
			require.NoError(r.t, r.cache.Del(context.Background(), cache.Key("signedtest", prefix, name)))
		}
		for _, table := range []string{"signing_key", "epoch", "state"} {
			_, err := r.db.Exec(context.Background(), rq.Stmt{SQL: "DROP TABLE " + prefix + table})
			require.NoError(r.t, err)
		}
	})
	return prefix
}

func (r *rig) config() keeper.Config {
	return keeper.Config{ReaderConfig: keeper.ReaderConfig{DB: r.db, Prefix: r.prefix, Cache: r.cache, Members: r.members,
		Names: map[string]string{"main": r.headKey("main"), "second": r.headKey("second")},
		OnBehind: func(_ context.Context, behind bool) {
			r.mu.Lock()
			defer r.mu.Unlock()
			r.behind = append(r.behind, behind)
		}},
		Keep: time.Hour, OnEpoch: func(_ context.Context, began keeper.Epoch) error {
			r.mu.Lock()
			defer r.mu.Unlock()
			r.epochs = append(r.epochs, began)
			return r.lost
		},
		Sealer: r.sealer, Clock: r.clock, SealKey: "odin-signed-test", Issuer: issuer, Tenant: r.env.Tenant, IDPrefix: "tsk"}
}

func (r *rig) open() *keeper.Keeper {
	r.t.Helper()
	k, err := keeper.Open(r.t.Context(), r.config())
	require.NoError(r.t, err)
	return k
}

func (r *rig) count(table string) (n int) {
	r.t.Helper()
	require.NoError(r.t, r.db.QueryOne(r.t.Context(), rq.Strong, rq.Stmt{SQL: "SELECT COUNT(*) FROM " + r.prefix + table}, &n))
	return n
}

func (r *rig) state(from interface{ ReadState(string) (rq.Stmt, error) }, name string) (epoch, seq int64) {
	r.t.Helper()
	s, err := from.ReadState(name)
	require.NoError(r.t, err)
	require.NoError(r.t, r.db.QueryOne(r.t.Context(), rq.Weak, s, &epoch, &seq))
	return epoch, seq
}

func answer(t *testing.T, h httpx.HandlerFunc) []byte {
	t.Helper()
	w := httptest.NewRecorder()
	httpx.Handle(h).ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/", nil))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.Equal(t, "max-age=3600", w.Header().Get("Cache-Control"))
	return w.Body.Bytes()
}

func published(t *testing.T, r *keeper.Reader) []signed.JWK {
	t.Helper()
	var a struct {
		Keys []signed.JWK `json:"keys"`
	}
	require.NoError(t, json.Unmarshal(answer(t, r.Keys()), &a))
	return a.Keys
}

// device is a new device that takes what the keeper publishes.
func (r *rig) device(from *keeper.Reader, name string) signed.Expect {
	r.t.Helper()
	marks, err := signed.NewFileMarks(r.t.TempDir())
	require.NoError(r.t, err)
	return signed.Expect{Type: docType, Issuer: issuer, Tenant: r.env.Tenant, Person: signed.ForPerson("usr_a"), Name: name,
		Now: r.clock.Now(),
		Keys: func(_ context.Context, _, kid string) (*ecdsa.PublicKey, error) {
			for _, j := range published(r.t, from) {
				if j.Kid == kid {
					return j.Key()
				}
			}
			return nil, signed.KeyUnknown
		},
		OnDevice: &signed.Device{Marks: marks, Rule: signed.NoRule, ClockJumped: func(_, _ time.Time) {},
			Epochs: func(context.Context, string) ([]byte, error) { return answer(r.t, from.Epochs()), nil }}}
}

func document(name string) keeper.Document {
	return keeper.Document{Subject: "usr_a", Name: name, IssuedAt: start, Expires: start + 3600, Body: []byte(`{"a": 1}`)}
}

func TestOpen_TwoTogetherMakeOneKey(t *testing.T) {
	r := newRig(t)
	const copies = 4
	keepers, errs := make([]*keeper.Keeper, copies), make([]error, copies)
	var ready, done sync.WaitGroup
	ready.Add(copies)
	for i := range copies {
		done.Go(func() {
			ready.Done()
			ready.Wait()
			keepers[i], errs[i] = keeper.Open(t.Context(), r.config())
		})
	}
	done.Wait()
	require.Equal(t, 1, r.count("signing_key"))
	require.Equal(t, 1, r.count("epoch"))
	require.Equal(t, 2, r.count("state"))
	for i, k := range keepers {
		require.NoError(t, errs[i])
		epoch, seq := r.state(k, "main")
		b, err := k.Sign(t.Context(), docType, document("main"), epoch, seq)
		require.NoError(t, err)
		p, err := signed.Open(t.Context(), b, r.device(k.Reader, "main"))
		require.NoError(t, err)
		require.Equal(t, `{"a": 1}`, string(p.Body))
	}
	keys := published(t, keepers[0].Reader)
	require.Len(t, keys, 1)
	key, err := keys[0].Key()
	require.NoError(t, err, "the kid is the thumbprint")
	require.Equal(t, elliptic.P256(), key.Curve)
	require.Equal(t, "sig", keys[0].Use)
	require.Equal(t, "ES256", keys[0].Alg)
}

func TestOpen_ASecondOneChangesNothing(t *testing.T) {
	r := newRig(t)
	before := answer(t, r.open().Epochs())
	k := r.open()
	require.Equal(t, 1, r.count("signing_key"))
	require.JSONEq(t, string(before), string(answer(t, k.Epochs())))
	for _, name := range []string{"main", "second"} {
		epoch, seq := r.state(k, name)
		require.EqualValues(t, 1, epoch)
		require.Zero(t, seq)
	}
	// A state that has moved is not set back.
	_, err := r.db.Exec(t.Context(), rq.Stmt{SQL: "UPDATE " + r.prefix + "state SET seq = 7 WHERE name = 'main'"})
	require.NoError(t, err)
	_, seq := r.state(r.open(), "main")
	require.EqualValues(t, 7, seq)
}

func TestSign_AChangeInBetween(t *testing.T) {
	r := newRig(t)
	k := r.open()
	epoch, seq := r.state(k, "main")
	_, err := r.db.Exec(t.Context(), rq.Stmt{SQL: "UPDATE " + r.prefix + "state SET seq = seq + 1 WHERE name = 'main'"})
	require.NoError(t, err)
	b, err := k.Sign(t.Context(), docType, document("main"), epoch, seq)
	require.NoError(t, err)
	p, err := signed.Open(t.Context(), b, r.device(k.Reader, "main"))
	require.NoError(t, err)
	require.Zero(t, p.Seq, "the seq that was read with the body")
	require.Equal(t, issuer, p.Issuer)
	require.Equal(t, r.env.Tenant, p.Tenant)

	_, err = k.Sign(t.Context(), docType, document("main"), epoch+1, seq)
	require.ErrorIs(t, err, keeper.ErrEpoch)
	_, err = k.Kid(t.Context(), "main", epoch+1, seq)
	require.ErrorIs(t, err, keeper.ErrEpoch)
	_, err = k.Sign(t.Context(), docType, document("third"), epoch, seq)
	require.ErrorIs(t, err, keeper.ErrName)
	_, err = k.Kid(t.Context(), "third", epoch, seq)
	require.ErrorIs(t, err, keeper.ErrName)
	_, err = k.ReadState("third")
	require.ErrorIs(t, err, keeper.ErrName)
}

func TestReadState_JoinsTheProductsOwnRows(t *testing.T) {
	r := newRig(t)
	s, err := r.open().ReadState("main")
	require.NoError(t, err)
	var epoch, seq, more int64
	require.NoError(t, r.db.QueryOne(t.Context(), rq.Weak, rq.Stmt{SQL: "SELECT s.epoch, s.seq, d.n FROM (" + s.SQL +
		") s LEFT JOIN (SELECT 5 AS n WHERE 1 = ?) d", Args: append(s.Args, 1)}, &epoch, &seq, &more))
	require.Equal(t, []int64{1, 0, 5}, []int64{epoch, seq, more})
}

func TestSign_TheKeyDoesNotOpen(t *testing.T) {
	r := newRig(t)
	r.open()
	var log bytes.Buffer
	logx.Setup(&log, "odin", true)
	t.Cleanup(func() { logx.Setup(&bytes.Buffer{}, "odin", false) })
	r.sealer.set(sealer.ErrOpen)
	r.sealer.opens = 0

	k := r.open()
	for range 3 {
		_, err := k.Sign(t.Context(), docType, document("main"), 1, 0)
		require.ErrorIs(t, err, keeper.ErrKeyClosed)
	}
	require.Equal(t, 1, r.sealer.opens, "not asked again within the pause")
	r.clock.Add(10 * time.Second)
	_, err := k.Sign(t.Context(), docType, document("main"), 1, 0)
	require.ErrorIs(t, err, keeper.ErrKeyClosed)
	require.Equal(t, 1, strings.Count(log.String(), "signed.key_not_opened"), "the log says it once")
	require.Contains(t, log.String(), "refused")
	require.Len(t, published(t, k.Reader), 1)
	require.Contains(t, string(answer(t, k.Epochs())), "signatures")
	r.state(k, "main")

	// The key service was only away.
	r.sealer.set(nil)
	r.clock.Add(10 * time.Second)
	_, err = k.Sign(t.Context(), docType, document("main"), 1, 0)
	require.NoError(t, err)
}

func TestSign_AKeyOfAnotherRow(t *testing.T) {
	r := newRig(t)
	r.open()
	other := &rig{t: t, env: r.env, db: r.db, sealer: r.sealer, clock: r.clock, cache: r.cache, members: r.members}
	other.prefix = other.tables("signedother_")
	other.open()
	_, err := r.db.Exec(t.Context(), rq.Stmt{SQL: "UPDATE " + r.prefix + "signing_key SET sealed_private = (SELECT sealed_private FROM " +
		other.prefix + "signing_key)"})
	require.NoError(t, err)
	_, err = r.open().Sign(t.Context(), docType, document("main"), 1, 0)
	require.ErrorIs(t, err, keeper.ErrKeyClosed)
}

func TestKeeper_NoPrivateKeyInClear(t *testing.T) {
	var log bytes.Buffer
	logx.Setup(&log, "odin", true)
	t.Cleanup(func() { logx.Setup(&bytes.Buffer{}, "odin", false) })
	r := newRig(t)
	k := r.open()
	r.sealer.set(errors.New("away"))
	_, failed := r.open().Sign(t.Context(), docType, document("main"), 1, 0)
	require.Error(t, failed)

	var row string
	require.NoError(t, r.db.QueryOne(t.Context(), rq.Weak, rq.Stmt{SQL: "SELECT id || public_jwk || sealed_private || kid || (SELECT statement FROM " +
		r.prefix + "epoch) FROM " + r.prefix + "signing_key"}, &row))
	everything := row + log.String() + failed.Error() + string(answer(t, k.Keys())) + string(answer(t, k.Epochs()))
	require.Len(t, r.sealer.plain, 1)
	raw := r.sealer.plain[0]
	require.Len(t, raw, 32)
	testkit.AssertNoSecrets(t, []byte(everything), string(raw), hex.EncodeToString(raw), base64.StdEncoding.EncodeToString(raw)[:40],
		base64.RawURLEncoding.EncodeToString(raw)[:40])
}

func TestKeeper_TwoPrefixesDoNotSeeEachOther(t *testing.T) {
	r := newRig(t)
	a := r.open()
	other := &rig{t: t, env: r.env, db: r.db, sealer: r.sealer, clock: r.clock, cache: r.cache, members: r.members}
	other.prefix = other.tables("signedother_")
	b := other.open()
	require.Equal(t, 1, r.count("signing_key"))
	require.Equal(t, 1, other.count("signing_key"))
	require.NotEqual(t, published(t, a.Reader)[0].Kid, published(t, b.Reader)[0].Kid)
}

func TestKeeper_AFaultIsNotCached(t *testing.T) {
	r := newRig(t)
	k := r.open()
	_, err := r.db.Exec(t.Context(), rq.Stmt{SQL: "UPDATE " + r.prefix + "signing_key SET public_jwk = '{broken'"},
		rq.Stmt{SQL: "UPDATE " + r.prefix + "epoch SET statement = ''"})
	require.NoError(t, err)
	for _, h := range []httpx.HandlerFunc{k.Keys(), k.Epochs()} {
		w := httptest.NewRecorder()
		httpx.Handle(h).ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/", nil))
		require.Equal(t, http.StatusInternalServerError, w.Code)
		require.Empty(t, w.Header().Get("Cache-Control"))
	}
}

func TestReader_HasTheStateAndTheStatements(t *testing.T) {
	r := newRig(t)
	reader, err := keeper.OpenReader(t.Context(), r.config().ReaderConfig)
	require.NoError(t, err, "also before the first key")
	require.Zero(t, r.count("state"))
	require.JSONEq(t, `{"keys":[]}`, string(answer(t, reader.Keys())))
	k := r.open()
	epoch, seq := r.state(reader, "second")
	require.Equal(t, []int64{1, 0}, []int64{epoch, seq})
	require.JSONEq(t, string(answer(t, k.Epochs())), string(answer(t, reader.Epochs())))
}
