// Package proof asks a person for a recent proof of who they are before a write that matters, by the rule of Heimdall for its
// own routes.
package proof

import (
	"context"

	"github.com/iRavenIO/odin/pkg/clock"
	"github.com/iRavenIO/odin/pkg/credential"
	"github.com/iRavenIO/odin/pkg/errs"
	"github.com/iRavenIO/odin/pkg/queue"
)

// Route is where Heimdall tells a person the ways they have to prove who they are, and takes a password or a code for the
// running session. A new token then says so.
const Route = "/heimdall/v1/me/proof"

const (
	help = "Prove who you are with your password or a time-based code, then send this again with a new token. " + Route +
		" takes both, and names every way you have. If you have none, set a password first, by the link from the sign-in page, or by " +
		"one that whoever runs the installation makes with the command heimdall password-link and your address."
	tooOld = "Heimdall is older than this service needs: its tokens do not say when a person last proved who they are. " +
		"Upgrade Heimdall first, then sign in again."
)

// Actor is who the record names for a change: the person, or the key.
func Actor(c credential.Caller) queue.Actor {
	if c.Kind == credential.Key {
		return queue.Actor{Kind: c.Kind, ID: c.Key}
	}
	return queue.Actor{Kind: c.Kind, ID: c.User}
}

// Ask refuses a person without a proof from the last 10 minutes. A key of the installation is a program: it cannot sign in,
// and its scope, which the caller has checked, is its whole right. A key that is a person's own or that names a person is
// refused, or it would be the way round this rule.
func Ask(ctx context.Context, clk clock.Clock) error {
	c := credential.From(ctx)
	switch {
	case c.Kind == credential.Key && c.User == "", c.Recent(clk.Now()):
		return nil
	case c.Kind != credential.User || c.App:
		return errs.New("forbidden")
	case !c.SaysSignedInAt:
		return errs.New("forbidden", map[string]any{"reason": "heimdall_too_old", "help": tooOld})
	}
	return errs.New("forbidden", map[string]any{"reason": "sign_in_again", "proof_at": Route, "help": help})
}
