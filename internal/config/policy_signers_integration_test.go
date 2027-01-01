//go:build integration

package config_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/iRavenIO/odin/pkg/ids"
	"github.com/iRavenIO/odin/pkg/sealer"
	"github.com/iRavenIO/odin/pkg/signing"
	"github.com/iRavenIO/odin/pkg/testkit"
)

// Heimdall seals the secret of a signing key for Muninn and cannot open it. Muninn opens it and cannot seal one.
func TestPolicyOfSigners_HeimdallSealsAndTheServiceOpens(t *testing.T) {
	e := testkit.Stack(t)
	heimdall, muninn := as(t, e, "heimdall"), as(t, e, "muninn")
	ctx, c := t.Context(), e.Cache()
	const service, public, secret = "muninn", "ODSK0TEST0OF0THE0ROLES", "odss_mZ3v8Q1xT6b0Yc4Kp9Rw2Ns7Lh5Jd8Gf3Ua6Vt1Eo0I"
	key := signing.SealKey(service)
	rec := signing.Record{Form: signing.Form, ID: ids.New("sgk"), Owner: ids.New("usr"), OwnerKind: signing.OwnerUser, Use: "s3",
		ExpiresAt: time.Now().Add(time.Hour).UnixMilli()}
	aad := signing.AAD(rec.ID, rec.Owner, rec.Use)

	var err error
	rec.Sealed, err = heimdall.Seal(ctx, key, []byte(secret), aad)
	require.NoError(t, err)
	_, err = heimdall.Open(ctx, key, rec.Sealed, aad)
	require.ErrorIs(t, err, sealer.ErrRefused, "Heimdall keeps what it cannot read")
	_, err = muninn.Seal(ctx, key, []byte(secret), aad)
	require.ErrorIs(t, err, sealer.ErrRefused, "the service makes no secret")
	for _, policy := range []string{"odin", "huginn", "saga", "vor", "forseti-effective", "brokkr-sign", "bifrost-gate", "mimir-door"} {
		other := as(t, e, policy)
		_, err = other.Open(ctx, key, rec.Sealed, aad)
		require.ErrorIs(t, err, sealer.ErrRefused, policy)
		_, err = other.Seal(ctx, key, []byte(secret), aad)
		require.ErrorIs(t, err, sealer.ErrRefused, policy)
	}

	b, err := json.Marshal(rec)
	require.NoError(t, err)
	keep(t, c, signing.Entry(service, public))
	require.NoError(t, c.Set(ctx, signing.Entry(service, public), string(b), 0))

	r, err := signing.Open(c, muninn, service)
	require.NoError(t, err)
	k, err := r.Key(ctx, public)
	require.NoError(t, err)
	require.Equal(t, secret, string(k.Secret()))
	require.Equal(t, rec.ID, k.ID)
	k.Wipe()

	// With the role of Heimdall the reader opens nothing, and says that the key service refused.
	r, err = signing.Open(c, heimdall, service)
	require.NoError(t, err)
	_, err = r.Key(ctx, public)
	require.ErrorIs(t, err, sealer.ErrRefused)

	// A secret that was moved to another use does not open, and is as an unknown key.
	rec.Use = "hook"
	b, err = json.Marshal(rec)
	require.NoError(t, err)
	require.NoError(t, c.Set(ctx, signing.Entry(service, public), string(b), 0))
	r, err = signing.Open(c, muninn, service)
	require.NoError(t, err)
	_, err = r.Key(ctx, public)
	require.Equal(t, signing.ErrNoKey, err)
}
