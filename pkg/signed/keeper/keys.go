package keeper

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"errors"
	"time"

	"github.com/iRavenIO/odin/pkg/errs"
	"github.com/iRavenIO/odin/pkg/ids"
	"github.com/iRavenIO/odin/pkg/logx"
	"github.com/iRavenIO/odin/pkg/rq"
	"github.com/iRavenIO/odin/pkg/signed"
)

// pause is the least time between two tries to open a key that did not open.
const pause = 10 * time.Second

// opened is a signing key in memory. It must never reach a log line or an error.
type opened struct {
	epoch   int64
	kid     string
	private *ecdsa.PrivateKey
}

// made is a new key with its statement, before it is written.
type made struct {
	opened
	id          string
	at          time.Time
	insertKey   rq.Stmt
	insertEpoch func(actor, request string) rq.Stmt
}

// newKey makes a key, seals it and signs the statement of its epoch, which follows the epoch last. old signs too after
// a planned change.
func (k *Keeper) newKey(ctx context.Context, s signed.Statement, last int64, old *ecdsa.PrivateKey) (made, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return made{}, errors.New("keeper: no key could be made")
	}
	jwk, err := signed.NewJWK(&key.PublicKey)
	if err != nil {
		return made{}, err
	}
	public, err := json.Marshal(jwk)
	if err != nil {
		return made{}, err
	}
	now := k.cfg.Clock.Now()
	s.Issuer, s.Tenant, s.At = k.cfg.Issuer, k.cfg.Tenant, now.Unix()
	statement, err := signed.MakeStatement(s, key, old)
	if err != nil {
		return made{}, err
	}
	raw, err := key.Bytes()
	if err != nil {
		return made{}, errors.New("keeper: no key could be made")
	}
	n := made{opened: opened{s.Epoch, jwk.Kid, key}, id: ids.New(k.cfg.IDPrefix), at: now}
	sealed, err := k.cfg.Sealer.Seal(ctx, k.cfg.SealKey, raw, k.place(n.id))
	if err != nil {
		return made{}, err
	}
	n.insertKey = k.sql(`INSERT INTO {p}signing_key (id, epoch, kid, public_jwk, sealed_private, state, made_at) VALUES (?, ?, ?, ?, ?, 'live', ?)`,
		n.id, s.Epoch, jwk.Kid, string(public), sealed, now.UnixMilli())
	n.insertEpoch = func(actor, request string) rq.Stmt {
		var once any
		if request != "" {
			once = request
		}
		// Without a reason, when another epoch is the last one by now, the table refuses the row.
		return k.sql(`INSERT INTO {p}epoch (epoch, reason, statement, at, actor, request)
			VALUES (?, (SELECT CASE WHEN COALESCE(MAX(epoch), 0) = ? THEN ? END FROM {p}epoch), ?, ?, ?, ?)`,
			s.Epoch, last, string(s.Reason), string(statement), now.UnixMilli(), actor, once)
	}
	return n, nil
}

// place binds a sealed key to its row.
func (k *Keeper) place(id string) string {
	return k.base.Prefix + "signing_key/" + id + "/sealed_private"
}

// use takes a key that this copy made.
func (k *Keeper) use(key *opened) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.live == nil || k.live.epoch < key.epoch {
		k.live, k.tried, k.told = key, time.Time{}, false
	}
}

// key gives the key kid, or the live key of the database if that is another one. A key is told by its kid and never by
// its epoch: after a restore a number can come a second time. Without a kid any live key will do. A key is opened once.
// One that does not open is tried again, not more often than every 10 seconds, because the key service may only have
// been away.
func (k *Keeper) key(ctx context.Context, kid string) (*opened, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.live != nil && (kid == "" || k.live.kid == kid) {
		return k.live, nil
	}
	now := k.cfg.Clock.Now()
	if since := now.Sub(k.tried); !k.tried.IsZero() && since >= 0 && since < pause && (kid == k.triedFor || kid == k.triedKid) {
		return nil, ErrKeyClosed
	}
	key, tried, why := k.unseal(ctx, now)
	if ctx.Err() != nil && why != "" {
		return nil, ctx.Err()
	}
	if why == waiting {
		return nil, ErrKeyClosed
	}
	if why != "" {
		k.live, k.tried, k.triedFor, k.triedKid = nil, now, kid, tried
		if !k.told {
			k.told = true
			logx.Event(ctx, "signed.key_not_opened", logx.ErrorKind(why))
		}
		return nil, ErrKeyClosed
	}
	k.live, k.tried, k.told = key, time.Time{}, false
	return key, nil
}

// waiting is the word of a key that did not open a moment ago and is not tried again yet.
const waiting logx.Word = "waiting"

// unseal opens the key of the live row, or says in a word why it cannot, and gives its kid. The key service is not
// asked again for a key that did not open within the pause, whatever kid the caller names: a head can be false.
func (k *Keeper) unseal(ctx context.Context, now time.Time) (*opened, string, logx.Word) {
	var id, kid, sealed string
	var epoch int64
	err := k.base.DB.QueryOne(ctx, rq.Weak, k.sql("SELECT id, epoch, kid, sealed_private FROM {p}signing_key WHERE state = 'live'"),
		&id, &epoch, &kid, &sealed)
	switch {
	case errs.Is(err, "not_found"):
		return nil, "", "missing"
	case err != nil:
		return nil, "", "store"
	}
	if k.live != nil && k.live.kid == kid {
		return k.live, kid, ""
	}
	if since := now.Sub(k.tried); !k.tried.IsZero() && since >= 0 && since < pause && kid == k.triedKid {
		return nil, kid, waiting
	}
	raw, err := k.cfg.Sealer.Open(ctx, k.cfg.SealKey, sealed, k.place(id))
	switch {
	case errs.Is(err, "key_service_unavailable"):
		return nil, kid, "key_service"
	case err != nil:
		return nil, kid, "refused"
	}
	private, err := ecdsa.ParseRawPrivateKey(elliptic.P256(), raw)
	if err != nil {
		return nil, kid, "malformed"
	}
	if own, err := signed.Thumbprint(&private.PublicKey); err != nil || own != kid {
		return nil, kid, "another_key"
	}
	return &opened{epoch, kid, private}, kid, ""
}
