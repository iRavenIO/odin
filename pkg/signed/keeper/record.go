package keeper

import (
	"context"
	"encoding/json/jsontext"
	"slices"

	"github.com/iRavenIO/odin/pkg/signed"
)

// SignRecord signs a record with the live key. name is the name whose head the readers compare the record with; every
// head of a product names the same key. The keeper adds the issuer, the tenant and the version. Like Sign it fails with
// ErrBehind while the store is behind the heads.
//
// A record has no numbers that the product read, so nothing tells a head that is true from one that a restore left
// behind. The database is therefore asked each time, and the head is written before the record is signed: a reader
// then finds the head that the record fits.
//
// A record ends with its epoch. The product signs it at each request from its own rows and keeps no signed record.
func (k *Keeper) SignRecord(ctx context.Context, typ, name string, body jsontext.Value) ([]byte, error) {
	if err := k.knows(name); err != nil {
		return nil, err
	}
	look := k.namesBehind()
	if !slices.Contains(look, name) {
		look = append(look, name)
	}
	for _, name := range look {
		if err := k.WriteHead(ctx, name); err != nil {
			return nil, err
		}
	}
	now := k.remembered(name)
	key, err := k.key(ctx, now.Kid)
	if err != nil {
		return nil, err
	}
	if key.kid != now.Kid {
		// An epoch began in between. The next call signs with its key.
		return nil, ErrEpoch
	}
	return signed.SealRecord(typ, signed.Record{Issuer: k.cfg.Issuer, Tenant: k.cfg.Tenant, Body: body}, key.private, key.kid)
}
