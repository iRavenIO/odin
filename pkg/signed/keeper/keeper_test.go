package keeper

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/iRavenIO/odin/pkg/clock"
	"github.com/iRavenIO/odin/pkg/rq"
	"github.com/iRavenIO/odin/pkg/sealer"
)

func TestTables_OnlyAPrefix(t *testing.T) {
	sql, err := Tables("thing_")
	require.NoError(t, err)
	for _, table := range []string{"thing_signing_key", "thing_epoch", "thing_state"} {
		require.Contains(t, sql, "CREATE TABLE "+table+" (")
	}
	require.NotContains(t, sql, "{p}")
	for _, prefix := range []string{"", "thing", "_", "Thing_", "thing; DROP TABLE x_", "1_", "thing_\n"} {
		_, err := Tables(prefix)
		require.Error(t, err, prefix)
	}
}

// refusing is a sealer that opens nothing.
type refusing struct{}

func (refusing) Seal(context.Context, string, []byte, string) (string, error) {
	return "", sealer.ErrRefused
}

func (refusing) Open(context.Context, string, string, string) ([]byte, error) {
	return nil, sealer.ErrRefused
}

// oneKey answers as an rqlite that holds one key.
func oneKey(t *testing.T) *rq.DB {
	t.Helper()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
		}
		answer := `{"results":[{"rows_affected":0},{"rows_affected":0}]}`
		switch asked := string(b); {
		case strings.Contains(asked, "COUNT(*)"):
			answer = `{"results":[{"columns":["n"],"types":["integer"],"values":[[1]]}]}`
		case strings.Contains(asked, "sealed_private"):
			answer = `{"results":[{"columns":["id","epoch","kid","sealed_private"],"types":["text","integer","text","text"],"values":[["tsk_1",1,"kid","sealed"]]}]}`
		}
		_, _ = io.WriteString(w, answer)
	}))
	t.Cleanup(s.Close)
	db, err := rq.Open(s.URL)
	require.NoError(t, err)
	return db
}

func whole(db *rq.DB) Config {
	return Config{ReaderConfig: ReaderConfig{DB: db, Prefix: "thing_", Names: []string{"main", "second"}}, Sealer: refusing{}, Clock: clock.System{},
		SealKey: "key", Issuer: "https://odin.example.com/thing", Tenant: "tnt_a", IDPrefix: "tsk"}
}

func TestSign_ASealerThatRefuses(t *testing.T) {
	k, err := Open(t.Context(), whole(oneKey(t)))
	require.NoError(t, err)
	_, err = k.Sign(t.Context(), "thing+jws", Document{Name: "main", IssuedAt: 1, Expires: 2, Body: []byte("{}")}, 1, 0)
	require.ErrorIs(t, err, ErrKeyClosed)
	require.False(t, errors.Is(err, sealer.ErrRefused), "the reason is in the log only")
}

// A caller that left says nothing about the key service.
func TestSign_ACallerThatLeft(t *testing.T) {
	k, err := Open(t.Context(), whole(oneKey(t)))
	require.NoError(t, err)
	k.tried = time.Time{}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err = k.key(ctx)
	require.ErrorIs(t, err, context.Canceled)
	require.True(t, k.tried.IsZero())
}

func TestOpen_NothingForgottenPasses(t *testing.T) {
	for name, forget := range map[string]func(*Config){
		"database":   func(c *Config) { c.DB = nil },
		"prefix":     func(c *Config) { c.Prefix = "" },
		"names":      func(c *Config) { c.Names = nil },
		"empty name": func(c *Config) { c.Names = []string{"main", ""} },
		"sealer":     func(c *Config) { c.Sealer = nil },
		"clock":      func(c *Config) { c.Clock = nil },
		"seal key":   func(c *Config) { c.SealKey = "" },
		"issuer":     func(c *Config) { c.Issuer = "" },
		"tenant":     func(c *Config) { c.Tenant = "" },
		"id prefix":  func(c *Config) { c.IDPrefix = "tsk_" },
	} {
		c := whole(oneKey(t))
		forget(&c)
		k, err := Open(t.Context(), c)
		require.Error(t, err, name)
		require.Nil(t, k, name)
	}
}
