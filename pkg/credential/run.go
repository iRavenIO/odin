package credential

import (
	"context"
	"encoding/json"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/iRavenIO/odin/pkg/cache"
	"github.com/iRavenIO/odin/pkg/errs"
	"github.com/iRavenIO/odin/pkg/ids"
)

// RunOf says for which run a credential of the kind Run was made. A service made the run, and only it ends the credential.
type RunOf struct {
	// ID is the run's id at the service that made it. Two services may use one id, so Service belongs to it.
	ID string
	// Service is the key client (kcl_...) of that service.
	Service string
	// Parent is the run that started this one with its own credential, at the same service. It is empty for the first run.
	Parent string
	// Name and Digest say what runs, if the service told it. Nobody has checked them.
	Name, Digest string
}

var (
	runForm    = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)
	grantForm  = regexp.MustCompile(`^[a-z0-9._]{1,64}(:[A-Za-z0-9_-]{1,64})?$`)
	nameForm   = regexp.MustCompile(`^[A-Za-z0-9._/@-]{1,128}$`)
	digestForm = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
)

// ValidRun tells whether a text can be the id of a run.
func ValidRun(id string) bool { return runForm.MatchString(id) }

// ValidRunScope tells whether a text has the form of a scope of a run: the name of a scope, or a name with the id of the one
// thing that it opens, as in mimir.code.read:rep_1.
func ValidRunScope(scope string) bool { return grantForm.MatchString(scope) }

// ValidRunName and ValidRunDigest tell whether a text can say what runs.
func ValidRunName(name string) bool     { return nameForm.MatchString(name) }
func ValidRunDigest(digest string) bool { return digestForm.MatchString(digest) }

// RunEntry is where Heimdall publishes that the credentials of a run are good. Its value is the grant that they name.
// Without the entry every credential of the run is refused.
func RunEntry(service, run string) string { return cache.Key("heimdall", "run", service, run) }

// MaxRunScopes is the most scopes that a credential of a run holds.
const MaxRunScopes = maxScopes

// RunClaim is the claim run of a token. Heimdall writes it and nobody else reads it.
type RunClaim struct {
	ID      string `json:"id"`
	Service string `json:"service"`
	// Grant is the id of the yes that the token comes from. A run that was ended and begun again has another one.
	Grant       string `json:"grant"`
	Parent      string `json:"parent,omitempty"`
	ParentGrant string `json:"parent_grant,omitempty"`
	Name        string `json:"name,omitempty"`
	Digest      string `json:"digest,omitempty"`
}

func (r RunClaim) valid() bool {
	return ValidRun(r.ID) && ids.Valid(r.Service, "kcl") && ids.Valid(r.Grant, "rgr") &&
		(r.Parent == "") == (r.ParentGrant == "") && (r.Parent == "" || ValidRun(r.Parent) && ids.Valid(r.ParentGrant, "rgr")) &&
		(r.Name == "" || ValidRunName(r.Name)) && (r.Digest == "" || ValidRunDigest(r.Digest))
}

// run judges a token that names a run. Its signature, its audience and its times are good.
func (v *Verifier) run(ctx context.Context, c claims) (Caller, error) {
	refused := errs.New("invalid_token")
	var of RunClaim
	// A token is for a session or for a run. One that claims something of both was not written by Heimdall.
	if v.named() || json.Unmarshal(c.Run, &of) != nil || !of.valid() || !ids.Valid(c.Subject, "usr") || c.Session != "" || c.Client != "" ||
		c.Role != "" || c.FirstParty != nil || c.OwnApp != nil || c.Rights != nil {
		return Caller{}, refused
	}
	granted, ok := c.Scope.(string)
	scopes := strings.Split(granted, " ")
	if !ok || len(scopes) > MaxRunScopes || slices.ContainsFunc(scopes, func(s string) bool { return !ValidRunScope(s) }) {
		return Caller{}, refused
	}
	alive := [][2]string{{of.ID, of.Grant}}
	if of.Parent != "" {
		alive = append(alive, [2]string{of.Parent, of.ParentGrant})
	}
	for _, one := range alive {
		grant, found, err := v.remember(ctx, v.revoked, RunEntry(of.Service, one[0]), func(string) time.Duration { return revokedMemory })
		if err != nil {
			return Caller{}, err
		}
		if !found || grant != one[1] {
			return Caller{}, refused
		}
	}
	// The record of the person is gone as soon as they are suspended or deleted, and it has their groups of now.
	person, found, err := v.Published(ctx, c.Subject)
	if err != nil {
		return Caller{}, err
	}
	if !found {
		return Caller{}, refused
	}
	return Caller{Kind: Run, User: c.Subject, ActingRole: person.Role, Groups: person.Groups, Attrs: person.Attrs, Client: of.Service, Scopes: scopes,
		Run: RunOf{ID: of.ID, Service: of.Service, Parent: of.Parent, Name: of.Name, Digest: of.Digest}}, nil
}
