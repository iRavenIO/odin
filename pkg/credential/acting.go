package credential

import (
	"context"
	"encoding/json"
	"time"

	"github.com/iRavenIO/odin/pkg/cache"
	"github.com/iRavenIO/odin/pkg/errs"
)

// The form of the published record of a user. Another form is not read.
const userRecordVersion = 1

type userRecord struct {
	Version int               `json:"v"`
	Role    string            `json:"role"`
	Groups  []string          `json:"groups"`
	Attrs   map[string]string `json:"attrs"`
}

// Published is what Heimdall publishes of a user. A service reads it of the owner of a user's own key, whose
// record says nothing of the role and the attributes, for its rules. It gives no permission.
type Published struct {
	Role   string
	Groups []string
	Attrs  map[string]string
}

// Published reads the record of a user. A record that is missing or cannot be used is not found, and only a
// cache that does not answer is an error. It is remembered as short as a revocation: suspending or deleting the
// user removes the record.
func (v *Verifier) Published(ctx context.Context, user string) (Published, bool, error) {
	value, found, err := v.remember(ctx, v.users, cache.Key("heimdall", "user", user), userLife)
	var rec userRecord
	if err != nil || !found || json.Unmarshal([]byte(value), &rec) != nil || rec.Version != userRecordVersion {
		return Published{}, false, err
	}
	return Published{Role: rec.Role, Groups: rec.Groups, Attrs: rec.Attrs}, true, nil
}

// actFor makes c, a call of a key, the call of the user it names, by what Heimdall publishes of that user.
// Whatever keeps the record from being used, the answer is the same.
func (v *Verifier) actFor(ctx context.Context, c *Caller, user string) error {
	rec, found, err := v.Published(ctx, user)
	if err != nil {
		return err
	}
	if !found {
		return errs.New("forbidden")
	}
	c.User, c.ActingRole, c.Groups, c.Attrs = user, rec.Role, rec.Groups, rec.Attrs
	return nil
}

func userLife(string) time.Duration { return revokedMemory }
