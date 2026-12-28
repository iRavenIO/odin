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
	"net/http"
	"slices"
	"strings"

	"github.com/iRavenIO/odin/pkg/httpx"
	"github.com/iRavenIO/odin/pkg/rq"
)

// ErrName is a name that the product did not give.
var ErrName = errors.New("keeper: not one of the product's names")

// ReaderConfig is what every service of a product gives in the same way.
type ReaderConfig struct {
	DB *rq.DB
	// Prefix begins the names of the product's tables, "forseti_" for example.
	Prefix string
	// Names are the product's documents.
	Names []string
}

// Reader gives the state and the statements of a product.
type Reader struct {
	base ReaderConfig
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
	case len(cfg.Names) == 0 || slices.Contains(cfg.Names, ""):
		return nil, errors.New("keeper: the product has no names, or an empty one")
	}
	cfg.Names = slices.Clone(cfg.Names)
	return &Reader{base: cfg}, nil
}

// sql puts the prefix into a statement.
func (r *Reader) sql(text string, args ...any) rq.Stmt {
	return rq.Stmt{SQL: strings.ReplaceAll(text, "{p}", r.base.Prefix), Args: args}
}

// states makes the row of each name that has none, in the present epoch. Before the first key there is no epoch, and
// nothing is made.
func (r *Reader) states() []rq.Stmt {
	out := make([]rq.Stmt, len(r.base.Names))
	for i, name := range r.base.Names {
		out[i] = r.sql(`INSERT INTO {p}state (name, epoch, seq) SELECT ?, epoch, 0 FROM {p}signing_key WHERE state = 'live'
			ON CONFLICT (name) DO NOTHING`, name)
	}
	return out
}

func (r *Reader) ready(ctx context.Context) error {
	_, err := r.base.DB.Exec(ctx, r.states()...)
	return err
}

func (r *Reader) knows(name string) error {
	if !slices.Contains(r.base.Names, name) {
		return ErrName
	}
	return nil
}

// ReadState gives the statement that reads epoch and seq of a name, one row of two columns. The product joins it, as a
// table in brackets, with what the body is made from, so that the numbers and the body are of one moment.
func (r *Reader) ReadState(name string) (rq.Stmt, error) {
	if err := r.knows(name); err != nil {
		return rq.Stmt{}, err
	}
	return r.sql("SELECT epoch, seq FROM {p}state WHERE name = ?", name), nil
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
