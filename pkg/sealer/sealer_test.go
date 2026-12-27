package sealer

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/iRavenIO/odin/pkg/errs"
	"github.com/iRavenIO/odin/pkg/instance"
	"github.com/iRavenIO/odin/pkg/logx"
)

func north(t *testing.T) instance.Name {
	t.Helper()
	n, err := instance.Parse("north")
	require.NoError(t, err)
	return n
}

// Outside a development stack nobody signs in without the name of an installation.
func TestOpen_NeedsTheNameOfAnInstallation(t *testing.T) {
	dev, err := instance.Parse(instance.Dev)
	require.NoError(t, err)
	_, err = Open("http://127.0.0.1:1", "heimdall", dev)
	require.ErrorContains(t, err, "ODIN_NAME")
	_, err = Open("http://127.0.0.1:1", "heimdall", instance.Name{})
	require.Error(t, err)
	_, err = OpenWithTokenFile("http://127.0.0.1:1", "x", instance.Name{})
	require.Error(t, err)
}

type handClock struct{ t time.Time }

func (c *handClock) Now() time.Time { return c.t }

// service stands for the key service. "Sealing" puts the key's name before the value; it hides nothing.
type service struct {
	signIns, status atomic.Int32
	valid           atomic.Value
}

func (f *service) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var in map[string]string
	_ = json.NewDecoder(r.Body).Decode(&in)
	out := func(v any) { _ = json.NewEncoder(w).Encode(v) }
	if s := f.status.Load(); s != 0 {
		w.WriteHeader(int(s))
		return
	}
	if r.URL.Path == "/v1/auth/north-kubernetes/login" {
		if in["role"] != "heimdall" || in["jwt"] != "account" {
			w.WriteHeader(400)
			return
		}
		token := "token-" + string(rune('0'+f.signIns.Add(1)))
		f.valid.Store(token)
		out(map[string]any{"auth": map[string]any{"client_token": token, "lease_duration": 300}})
		return
	}
	if v, _ := f.valid.Load().(string); r.Header.Get("X-Vault-Token") != v {
		w.WriteHeader(403)
		return
	}
	parts := strings.Split(r.URL.Path, "/")
	if parts[2] != "north-transit" {
		w.WriteHeader(403)
		return
	}
	verb, key := parts[3], parts[4]
	if verb == "encrypt" {
		out(map[string]any{"data": map[string]any{"ciphertext": key + "|" + in["plaintext"]}})
		return
	}
	name, value, _ := strings.Cut(in["ciphertext"], "|")
	if name != key {
		w.WriteHeader(400)
		return
	}
	out(map[string]any{"data": map[string]any{"plaintext": value}})
}

func setup(t *testing.T) (*Sealer, *service, *handClock) {
	t.Helper()
	f := &service{}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	account := filepath.Join(t.TempDir(), "account")
	require.NoError(t, os.WriteFile(account, []byte("account\n"), 0o600))
	s, err := Open(srv.URL, "heimdall", north(t))
	require.NoError(t, err)
	clk := &handClock{time.Now()}
	s.clock = clk
	s.signIn = func(ctx context.Context) (string, time.Duration, error) {
		return s.kubernetes(ctx, "heimdall", account)
	}
	return s, f, clk
}

const key, place = "odin-heimdall-secrets", "heimdall/provider/prv_1/secret"

func TestSealOpen_RoundTrip(t *testing.T) {
	s, _, _ := setup(t)
	for _, v := range [][]byte{[]byte("hunter2"), {}, {0, 255}} {
		sealed, err := s.Seal(context.Background(), key, v, place)
		require.NoError(t, err)
		got, err := s.Open(context.Background(), key, sealed, place)
		require.NoError(t, err)
		require.Equal(t, v, append([]byte{}, got...))
	}
}

func TestOpen_WrongAAD_Fails(t *testing.T) {
	s, _, _ := setup(t)
	sealed, err := s.Seal(context.Background(), key, []byte("hunter2"), place)
	require.NoError(t, err)
	for _, bad := range []string{"", "heimdall/provider/prv_2/secret", place + "h", place[:len(place)-1]} {
		_, err := s.Open(context.Background(), key, sealed, bad)
		require.ErrorIs(t, err, ErrOpen, bad)
	}
	_, err = s.Open(context.Background(), "odin-heimdall-signing", sealed, place)
	require.ErrorIs(t, err, ErrOpen)
	_, err = s.Seal(context.Background(), key, []byte("x"), "")
	require.Error(t, err)
}

func TestKeyName_CannotReachAnotherRoute(t *testing.T) {
	s, f, _ := setup(t)
	for _, bad := range []string{"", "a", "../../sys/seal", "odin-a-b/../c", "odin-a-b?x=1"} {
		_, err := s.Seal(context.Background(), bad, []byte("x"), place)
		require.Error(t, err, bad)
	}
	require.Zero(t, f.signIns.Load())
}

func TestToken_RenewedBeforeItEnds(t *testing.T) {
	s, f, clk := setup(t)
	seal := func() { _, err := s.Seal(context.Background(), key, nil, place); require.NoError(t, err) }
	seal()
	seal()
	require.EqualValues(t, 1, f.signIns.Load())
	clk.t = clk.t.Add(200 * time.Second)
	seal()
	require.EqualValues(t, 2, f.signIns.Load())
	f.valid.Store("ended early")
	seal()
	require.EqualValues(t, 3, f.signIns.Load())
}

func TestKeyServiceDown_503_NoFallback(t *testing.T) {
	s, f, _ := setup(t)
	sealed, err := s.Seal(context.Background(), key, []byte("x"), place)
	require.NoError(t, err)
	f.status.Store(503)
	out, err := s.Seal(context.Background(), key, []byte("x"), place)
	require.True(t, errs.Is(err, "key_service_unavailable"))
	require.Empty(t, out)
	_, err = s.Open(context.Background(), key, sealed, place)
	require.True(t, errs.Is(err, "key_service_unavailable"))
	gone, err := OpenWithTokenFile("http://127.0.0.1:1", filepath.Join(t.TempDir(), "none"), north(t))
	require.NoError(t, err)
	_, err = gone.Seal(context.Background(), key, []byte("x"), place)
	require.Error(t, err)
}

func TestNoKeyMaterialInLogs(t *testing.T) {
	var b bytes.Buffer
	logx.Setup(&b, "", true)
	defer logx.Setup(os.Stdout, "", false)
	s, f, _ := setup(t)
	sealed, err := s.Seal(context.Background(), key, []byte("hunter2"), place)
	require.NoError(t, err)
	_, errWrong := s.Open(context.Background(), key, sealed, "elsewhere")
	f.status.Store(500)
	_, errDown := s.Open(context.Background(), key, sealed, place)
	for _, text := range []string{b.String(), errWrong.Error(), errDown.Error()} {
		for _, secret := range []string{"hunter2", "aHVudGVyMg", "token-1", sealed} {
			require.NotContains(t, text, secret)
		}
	}
}

func TestUnexpectedStatus_IsUnavailable(t *testing.T) {
	s, f, _ := setup(t)
	sealed, err := s.Seal(context.Background(), key, []byte("x"), place)
	require.NoError(t, err)
	for _, status := range []int32{204, 307, 404, 429, 500} {
		f.status.Store(status)
		_, err = s.Open(context.Background(), key, sealed, place)
		require.True(t, errs.Is(err, "key_service_unavailable"), status)
		_, err = s.Seal(context.Background(), key, []byte("x"), place)
		require.True(t, errs.Is(err, "key_service_unavailable"), status)
	}
	f.status.Store(400)
	_, err = s.Open(context.Background(), key, sealed, place)
	require.ErrorIs(t, err, ErrOpen)
}
