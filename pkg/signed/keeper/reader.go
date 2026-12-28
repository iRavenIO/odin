// Package keeper is the server's side of pkg/signed: it keeps a product's signing key and its epochs, signs, and
// publishes the public keys and the statements about them. It is written once for every product that signs documents.
//
// A Keeper is for the one service that signs. A Reader is for the other services of the product: it has the state and
// the statements, and no way to the private key.
package keeper

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"

	"github.com/iRavenIO/odin/pkg/cache"
	"github.com/iRavenIO/odin/pkg/httpx"
	"github.com/iRavenIO/odin/pkg/rq"
	"github.com/iRavenIO/odin/pkg/signed"
)

// ErrName is a name that the product did not give.
var ErrName = errors.New("keeper: not one of the product's names")

// ReaderConfig is what every service of a product gives in the same way.
type ReaderConfig struct {
	DB *rq.DB
	// Prefix begins the names of the product's tables, "forseti_" for example.
	Prefix string
	// Names are the product's documents, each with the key of its head in the cache, "forseti:live:run" for example.
	Names map[string]string
	Cache cache.Client
	// Members is what the product adds to its heads, or NoMembers. Every service of the product gives the same.
	Members Members
	// OnBehind is told when the store is found behind the heads and when that ends, so that the product raises and clears
	// an alert. It may be called before Open returns, and it must not call the keeper, except Behind.
	OnBehind func(ctx context.Context, behind bool)
}

// Reader gives the state, the heads and the statements of a product.
type Reader struct {
	base  ReaderConfig
	names []string

	// telling keeps the calls of OnBehind in order. mu guards the maps.
	telling, mu sync.Mutex
	behind      map[string]bool
	// known is the highest state of each name that this copy has read from the database. It tells of a database that was
	// put back when the cache was emptied or put back too.
	known map[string]signed.Head
	// lost is the head that was published for a name when the database had no state for it. It stays until a state was
	// compared with it, so that a new first key does not hide the loss when the head is gone by then.
	lost map[string]signed.Head
}

// OpenReader opens the reader of a service that never signs. The tables must be there.
func OpenReader(ctx context.Context, cfg ReaderConfig) (*Reader, error) {
	r, err := newReader(cfg)
	if err != nil {
		return nil, err
	}
	if err := r.ready(ctx); err != nil {
		return nil, err
	}
	return r, nil
}

func newReader(cfg ReaderConfig) (*Reader, error) {
	switch {
	case cfg.DB == nil:
		return nil, errors.New("keeper: there is no database")
	case !prefixForm.MatchString(cfg.Prefix):
		return nil, errors.New("keeper: the prefix of the tables is wrong")
	case cfg.Cache == nil || cfg.OnBehind == nil:
		return nil, errors.New("keeper: the cache or OnBehind is missing")
	case len(cfg.Names) == 0:
		return nil, errors.New("keeper: the product has no names")
	}
	heads := map[string]bool{}
	for name, head := range cfg.Names {
		if name == "" || head == "" || heads[head] {
			return nil, errors.New("keeper: a name or the key of its head is empty, or two names have one key")
		}
		heads[head] = true
	}
	if err := cfg.Members.check(); err != nil {
		return nil, err
	}
	cfg.Names = maps.Clone(cfg.Names)
	return &Reader{base: cfg, names: slices.Sorted(maps.Keys(cfg.Names)), behind: map[string]bool{},
		known: map[string]signed.Head{}, lost: map[string]signed.Head{}}, nil
}

// sql puts the prefix into a statement.
func (r *Reader) sql(text string, args ...any) rq.Stmt {
	return rq.Stmt{SQL: strings.ReplaceAll(text, "{p}", r.base.Prefix), Args: args}
}

// ready makes the states and the heads that are missing.
func (r *Reader) ready(ctx context.Context) error {
	if _, err := r.base.DB.Exec(ctx, r.states()...); err != nil {
		return err
	}
	return r.Pass(ctx)
}

// Keys answers with the public keys as a JWK set. The product mounts it at <issuer>/.well-known/jwks.json, open to
// anyone.
func (r *Reader) Keys() httpx.HandlerFunc {
	return func(w http.ResponseWriter, req *http.Request) error {
		texts, err := r.texts(req.Context(), "SELECT public_jwk FROM {p}signing_key WHERE state IN ('live','kept') ORDER BY epoch")
		if err != nil {
			return err
		}
		return public(w, "keys", texts)
	}
}

// Epochs answers with every epoch statement since the first. The product mounts it at <issuer>/.well-known/epochs, open
// to anyone.
func (r *Reader) Epochs() httpx.HandlerFunc {
	return func(w http.ResponseWriter, req *http.Request) error {
		texts, err := r.texts(req.Context(), "SELECT statement FROM {p}epoch ORDER BY epoch")
		if err != nil {
			return err
		}
		return public(w, "statements", texts)
	}
}

// texts reads a column of JSON.
func (r *Reader) texts(ctx context.Context, sql string) ([]json.RawMessage, error) {
	rows, err := r.base.DB.Query(ctx, rq.Weak, r.sql(sql))
	if err != nil {
		return nil, err
	}
	out := make([]json.RawMessage, 0, rows.Len())
	for rows.Next() {
		var text string
		if err := rows.Scan(&text); err != nil {
			return nil, err
		}
		out = append(out, json.RawMessage(text))
	}
	return out, nil
}

func public(w http.ResponseWriter, member string, list []json.RawMessage) error {
	w.Header().Set("Cache-Control", "max-age=3600")
	err := httpx.JSON(w, http.StatusOK, map[string][]json.RawMessage{member: list})
	if err != nil {
		// A fault must not stay in a cache after it is repaired.
		w.Header().Del("Cache-Control")
	}
	return err
}
