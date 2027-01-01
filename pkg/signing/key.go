package signing

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/iRavenIO/odin/pkg/credential"
)

// ErrNoIdentity is an owner of whom nothing is published that says what it may do. Today that is every client. The
// service refuses the call.
var ErrNoIdentity = errors.New("signing: nothing is published of this kind of owner")

// Key is a signing key as the service needs it. It is never written anywhere: every way of formatting it, and the log,
// leave the secret out.
type Key struct {
	// ID is the id of the key, and PublicID what the caller sent.
	ID, PublicID string
	// Owner is the id of the owner, and OwnerKind one of OwnerUser, OwnerBot and OwnerClient.
	Owner, OwnerKind string
	// Use is the service's word for what the key is for. A service with several uses checks that it is the right one.
	Use string
	// Expires is the end of the key.
	Expires time.Time

	secret []byte
	reader *Reader
}

// Secret gives the secret, as the bytes that the caller signs with. They are this Key's own: Wipe clears them.
func (k Key) Secret() []byte { return k.secret }

// Wipe clears the secret of this Key. Call it when the signature is checked.
func (k Key) Wipe() { clear(k.secret) }

// Identity gives what package credential gives for a token of the owner: a user with the role, the groups and the
// attributes that Heimdall publishes at this moment. So the service decides rights exactly as for any caller, and a
// right that ended is refused at the next call. It fills neither the tenant nor the request, which the service knows,
// and gives a manager no rights of a thing: those stand in a token only.
//
// An owner who is suspended or removed is ErrNoKey, as an unknown key is. A client is ErrNoIdentity.
func (k Key) Identity(ctx context.Context) (credential.Caller, error) {
	if k.reader == nil {
		return credential.Caller{}, ErrNoKey
	}
	if k.OwnerKind != OwnerUser && k.OwnerKind != OwnerBot {
		return credential.Caller{}, ErrNoIdentity
	}
	rec, found, err := credential.ReadPublished(ctx, k.reader.cache, k.Owner)
	if err != nil {
		return credential.Caller{}, err
	}
	if !found {
		return credential.Caller{}, ErrNoKey
	}
	return credential.Caller{Kind: credential.User, User: k.Owner, Role: rec.Role, Groups: rec.Groups, Attrs: rec.Attrs}, nil
}

// Format writes the key without its secret, whatever the verb.
func (k Key) Format(f fmt.State, _ rune) {
	_, _ = fmt.Fprintf(f, "signing.Key{ID:%s PublicID:%s Owner:%s OwnerKind:%s Use:%s Expires:%s secret:hidden}",
		k.ID, k.PublicID, k.Owner, k.OwnerKind, k.Use, k.Expires.UTC().Format(time.RFC3339))
}

// LogValue is the key in a log: its id and its use.
func (k Key) LogValue() slog.Value {
	return slog.GroupValue(slog.String("id", k.ID), slog.String("use", k.Use))
}

// MarshalJSON refuses: a key is not data to send.
func (k Key) MarshalJSON() ([]byte, error) {
	return nil, errors.New("signing: a key is not written as JSON")
}
