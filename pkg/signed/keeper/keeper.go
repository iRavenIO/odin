package keeper

import (
	"context"
	"encoding/json/jsontext"
	"errors"
	"sync"
	"time"

	"github.com/iRavenIO/odin/pkg/clock"
	"github.com/iRavenIO/odin/pkg/ids"
	"github.com/iRavenIO/odin/pkg/rq"
	"github.com/iRavenIO/odin/pkg/signed"
)

var (
	// ErrKeyClosed is a signing key that could not be opened, so nothing can be signed.
	ErrKeyClosed = errors.New("keeper: the signing key cannot be opened")
	// ErrEpoch is an epoch that is not the one of the live key: the body was read before the key changed.
	ErrEpoch = errors.New("keeper: not the epoch of the live key")
)

// Sealer seals and opens the private key. *sealer.Sealer is one.
type Sealer interface {
	Seal(ctx context.Context, key string, plaintext []byte, aad string) (string, error)
	Open(ctx context.Context, key, sealed, aad string) ([]byte, error)
}

// Config is what the one service that signs gives.
type Config struct {
	ReaderConfig
	Sealer Sealer
	Clock  clock.Clock
	// SealKey is the name of the product's key in the key service, "odin-forseti-signing" for example.
	SealKey string
	// Issuer is the base address and the product's path.
	Issuer string
	Tenant string
	// IDPrefix begins the id of a signing key, "fsk" for example.
	IDPrefix string
	// Keep is how long the old key stays published after a planned change: the longest that a document can live.
	Keep time.Duration
	// OnEpoch is told of each epoch that Start began, so that the product publishes its event. Start gives its error back,
	// and may tell it of one epoch again when it is called again with the same request.
	OnEpoch func(ctx context.Context, began Epoch) error
}

// Keeper signs a product's documents.
type Keeper struct {
	*Reader
	cfg Config

	mu   sync.Mutex
	live *opened
	// tried is when the key triedKid last did not open, asked for as triedFor, and told that the log says so.
	tried              time.Time
	triedFor, triedKid string
	told               bool
	// sent are the requests for an epoch with the reason restored that this copy has sent to the database and that nobody
	// has answered yet. The answer to one can be lost, and it is then found as written.
	sent map[string]bool
}

// Open makes the first key if there is none, and opens the live one. The tables must be there. A key that cannot be
// opened is no error here: Sign then fails, and everything else works.
func Open(ctx context.Context, cfg Config) (*Keeper, error) {
	r, err := newReader(cfg.ReaderConfig)
	if err != nil {
		return nil, err
	}
	switch {
	case cfg.Sealer == nil || cfg.Clock == nil:
		return nil, errors.New("keeper: the sealer or the clock is missing")
	case cfg.SealKey == "" || cfg.Issuer == "" || cfg.Tenant == "":
		return nil, errors.New("keeper: the name of the sealing key, the issuer or the tenant is empty")
	case cfg.Keep <= 0 || cfg.OnEpoch == nil:
		return nil, errors.New("keeper: the time that an old key is kept or OnEpoch is missing")
	case !ids.Valid(cfg.IDPrefix+"_00000000000000000000000000", cfg.IDPrefix):
		return nil, errors.New("keeper: the prefix of the ids is not lower-case letters")
	}
	k := &Keeper{Reader: r, cfg: cfg, sent: map[string]bool{}}
	if err := k.first(ctx); err != nil {
		return nil, err
	}
	if err := k.ready(ctx); err != nil {
		return nil, err
	}
	// The log says why, and a later call tries again.
	_, _ = k.key(ctx, "")
	return k, nil
}

// first makes the key and the statement of the first epoch, unless there is a key. Of several copies that start
// together one writes, by the epoch that is unique.
func (k *Keeper) first(ctx context.Context) error {
	if there, err := k.anyKey(ctx); err != nil || there {
		return err
	}
	n, err := k.newKey(ctx, signed.Statement{Epoch: 1, Reason: signed.First}, 0, nil)
	if err != nil {
		return err
	}
	_, err = k.base.DB.Exec(ctx, n.insertKey, n.insertEpoch("", ""))
	if rq.IsConstraint(err) {
		if there, again := k.anyKey(ctx); again != nil || there {
			return again
		}
	}
	return err
}

func (k *Keeper) anyKey(ctx context.Context) (bool, error) {
	var keys int
	err := k.base.DB.QueryOne(ctx, rq.Weak, k.sql("SELECT COUNT(*) FROM {p}signing_key"), &keys)
	return keys > 0, err
}

// Document is what the product says in an envelope. The keeper adds the issuer, the tenant and the version.
type Document struct {
	// Subject is the person the document is for, or empty when it is for nobody in particular.
	Subject string
	Name    string
	// IssuedAt and Expires are seconds since 1970.
	IssuedAt, Expires int64
	Body              jsontext.Value
}

// Sign signs a document with the live key. epoch and seq are the ones that the product read together with what the body
// is made from. Sign never reads them itself: after a change in between, an old body would get the new seq and pass as
// the current one. It fails with ErrBehind while the store is behind the heads, and with ErrHead without a head.
func (k *Keeper) Sign(ctx context.Context, typ string, d Document, epoch, seq int64) ([]byte, error) {
	key, err := k.signer(ctx, d.Name, epoch, seq)
	if err != nil {
		return nil, err
	}
	return signed.Seal(typ, signed.Payload{Issuer: k.cfg.Issuer, Tenant: k.cfg.Tenant, Subject: d.Subject, Name: d.Name,
		Epoch: epoch, Seq: seq, IssuedAt: d.IssuedAt, Expires: d.Expires, Body: d.Body}, key.private, key.kid)
}

// Kid gives the id of the key that Sign would sign with, after every check of Sign and with its errors. It signs nothing. So
// a product can find that a client already holds the current document, and answer 304 without making one.
func (k *Keeper) Kid(ctx context.Context, name string, epoch, seq int64) (string, error) {
	key, err := k.signer(ctx, name, epoch, seq)
	if err != nil {
		return "", err
	}
	return key.kid, nil
}

// signer gives the live key when a document of this epoch and seq may be signed with it.
func (k *Keeper) signer(ctx context.Context, name string, epoch, seq int64) (*opened, error) {
	if err := k.knows(name); err != nil {
		return nil, err
	}
	now, err := k.current(ctx, name, epoch, seq)
	if err != nil {
		return nil, err
	}
	if now.Epoch != epoch {
		return nil, ErrEpoch
	}
	key, err := k.key(ctx, now.Kid)
	if err != nil {
		return nil, err
	}
	if key.epoch != epoch {
		return nil, ErrEpoch
	}
	return key, nil
}
