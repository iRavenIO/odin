package credential

import (
	"context"
	"encoding/json"
	"regexp"

	"github.com/iRavenIO/odin/pkg/cache"
)

// A signing key signs a request and is never sent, so it is no credential. Its two parts have forms that no token and
// no key has, and a route that gets one of them as a bearer value says so by name: the caller used the wrong thing.
var (
	signingPublicID = regexp.MustCompile(`^ODSK[0-9A-Z]{12,60}$`)
	signingSecret   = regexp.MustCompile(`^odss_[A-Za-z0-9_-]{22,86}$`)
)

// SigningPublicID tells whether a value has the form of the public id of a signing key: ODSK and 12 to 60 capital
// letters and digits. The form of a use in Heimdall's settings stays inside it.
func SigningPublicID(value string) bool { return signingPublicID.MatchString(value) }

// SigningSecret tells whether a value has the form of the secret of a signing key: odss_ and 22 to 86 letters, digits,
// hyphens and underscores.
func SigningSecret(value string) bool { return signingSecret.MatchString(value) }

// ReadPublished reads the record of a user straight from the cache, without a memory. It is for a caller that has no
// verifier and needs the record of this moment, such as package signing. A record that is missing or cannot be used is
// not found, and only a cache that does not answer is an error.
func ReadPublished(ctx context.Context, c cache.Client, user string) (Published, bool, error) {
	value, found, err := c.Get(ctx, cache.Key("heimdall", "user", user))
	var rec userRecord
	if err != nil || !found || json.Unmarshal([]byte(value), &rec) != nil || rec.Version != userRecordVersion {
		return Published{}, false, err
	}
	return Published{Role: rec.Role, Groups: rec.Groups, Attrs: rec.Attrs}, true, nil
}
