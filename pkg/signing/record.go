// Package signing finds, opens and keeps the secret of a signing key for the one service that may read it. A signing
// key is a secret that a caller signs with and never sends. Heimdall makes it and seals it for a service; this package
// is that service's side. It checks no signature: the protocol is the service's.
package signing

import (
	"regexp"

	"github.com/iRavenIO/odin/pkg/cache"
	"github.com/iRavenIO/odin/pkg/credential"
	"github.com/iRavenIO/odin/pkg/ids"
)

// Form is the number of the form of a published record. Another form is not read.
const Form = 1

// The kinds of owner.
const (
	OwnerUser   = "user"
	OwnerBot    = "bot"
	OwnerClient = "client"
)

// Record is what Heimdall publishes of a signing key, at Entry. Heimdall writes it at the create and removes it when
// the key ends or is revoked, and when its owner is suspended or removed.
type Record struct {
	Form int `json:"v"`
	// ID is the id of the key, sgk_ and 26 characters. PublicID, which the caller sends, is in the name of the entry.
	ID string `json:"id"`
	// Owner is the id of the user, the bot's own user or the client, and OwnerKind says which.
	Owner     string `json:"owner"`
	OwnerKind string `json:"owner_kind"`
	// Use is the service's word for what the key is for.
	Use string `json:"use"`
	// ExpiresAt is the end, in milliseconds since 1970. Every signing key has one.
	ExpiresAt int64 `json:"expires_at"`
	// Sealed is the secret, sealed with SealKey for the place AAD.
	Sealed string `json:"sealed"`
}

var (
	serviceForm = regexp.MustCompile(`^[a-z]{1,32}$`)
	useForm     = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}$`)
	clientForm  = regexp.MustCompile(`^(cli|kcl)_[0-9a-z_]{1,64}$`)
)

// ValidService tells whether a name can be the service of a signing key: a product's name.
func ValidService(service string) bool { return serviceForm.MatchString(service) }

// ValidUse tells whether a word can be a use: a small letter, then up to 31 small letters, digits and underscores.
func ValidUse(use string) bool { return useForm.MatchString(use) }

// usable tells whether a record has every part in its form.
func (r Record) usable() bool {
	var owner bool
	switch r.OwnerKind {
	case OwnerUser, OwnerBot:
		// A bot has a user of its own.
		owner = ids.Valid(r.Owner, "usr")
	case OwnerClient:
		owner = clientForm.MatchString(r.Owner)
	}
	return r.Form == Form && ids.Valid(r.ID, "sgk") && owner && ValidUse(r.Use) && r.ExpiresAt > 0 && r.Sealed != ""
}

// SealKey is the key of the key service that the secrets for a service are sealed with. Heimdall's role may seal with
// it and not open; the service's role may open and not seal.
func SealKey(service string) string { return "odin-" + service + "-signers" }

// AAD is the place that a secret is sealed for: the key, its owner and its use. A sealed secret that was moved to
// another key, owner or use does not open.
func AAD(id, owner, use string) string {
	return "heimdall_signing_key/" + id + "/sealed_secret/" + owner + "/" + use
}

// Entry is where the record of a signing key is published.
func Entry(service, publicID string) string {
	return cache.Key("heimdall", "signing", service, publicID)
}

// UsedEntry is where Used notes the day on which a key was used, for Heimdall to copy.
func UsedEntry(id string) string { return cache.Key("heimdall", "signing_used", id) }

// ValidPublicID tells whether a value has the form of a public id.
func ValidPublicID(publicID string) bool { return credential.SigningPublicID(publicID) }
