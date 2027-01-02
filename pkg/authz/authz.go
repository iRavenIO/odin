// Package authz decides whether a caller may use a route. There is no other check of access.
package authz

import (
	"net/http"
	"slices"
	"strings"
	"sync"

	"github.com/iRavenIO/odin/pkg/credential"
	"github.com/iRavenIO/odin/pkg/errs"
	"github.com/iRavenIO/odin/pkg/httpx"
)

// Rule says who may call a route.
type Rule struct {
	Permission string
	// Or is a second permission that opens the route as Permission does, for a narrow right beside a wide one. What a caller who
	// holds only one of them may see or do is for the handler, which asks Decide with that one alone.
	Or             string
	AllowUser      bool
	AllowAnonymous bool
	Internal       bool
	// UserScope is the scope that a key, or another application with a user's token, needs on a route with
	// AllowUser, "muninn.user" for example. Without it, such a route takes neither. With "openid" it takes an
	// application and no key.
	UserScope string
	// OwnApp, on a route with AllowUser, asks no scope of an application that the owner marked as the installation's
	// own. It never stands for a permission. Without it such an application is judged as any other.
	OwnApp bool
	// Narrow is a permission that also opens the route to a manager who holds it for some thing only. The handler must
	// then ask HoldsFor for the one thing, before every other check. Without Narrow such a manager is refused here.
	Narrow string
	// Run also takes the credential of a run that holds UserScope, or Permission. Without it a route refuses every run.
	Run bool
	// RunForOne, with Run, also takes a run whose scope names one thing. The handler must then ask HoldsFor for the one
	// thing, before every other check.
	RunForOne bool
	// KeyForOne also takes a key whose scope is Permission for one thing, behind a colon. The handler must then ask HoldsFor for
	// the one thing, before every other check.
	KeyForOne bool
}

var (
	mu    sync.RWMutex
	roles = map[string]map[string]bool{}
	// grants are the permissions that a member of a role holds only when the token names them.
	grants = map[string]map[string]bool{}
)

// RegisterRole adds permissions to a role. Each product registers its own table at start.
func RegisterRole(role string, permissions ...string) {
	if role == Manager {
		panic("authz: a manager holds only the rights of the token")
	}
	mu.Lock()
	defer mu.Unlock()
	if roles[role] == nil {
		roles[role] = map[string]bool{}
	}
	for _, p := range permissions {
		roles[role][p] = true
	}
}

// RegisterGrant names permissions that one member of a role may hold and another not. The role does not give them:
// a member holds one only while the rights of their token name it. Heimdall decides who has a grant and until when.
func RegisterGrant(role string, permissions ...string) {
	if role == Manager || role == "" {
		panic("authz: a grant needs a role, and a manager holds only the rights of the list")
	}
	mu.Lock()
	defer mu.Unlock()
	if grants[role] == nil {
		grants[role] = map[string]bool{}
	}
	for _, p := range permissions {
		grants[role][p] = true
	}
}

// granted tells whether the caller's role may hold the permission by a grant, and the token names it.
func granted(c credential.Caller, permission string) bool {
	mu.RLock()
	defer mu.RUnlock()
	return permission != "" && grants[c.Role][permission] && slices.Contains(c.Rights, permission)
}

// RoleHolds tells whether a role holds a permission.
func RoleHolds(role, permission string) bool {
	mu.RLock()
	defer mu.RUnlock()
	return role != "" && permission != "" && roles[role][permission]
}

// Decide returns nil if the caller may pass, and otherwise the refusal.
func (rule Rule) Decide(c credential.Caller) error {
	switch {
	case rule.Internal:
		if c.Kind == credential.Internal {
			return nil
		}
		return errs.New("not_found")
	case rule.AllowAnonymous:
		return nil
	case c.Kind == credential.Anonymous || c.Kind == "":
		return errs.New("missing_credentials")
	case c.Kind == credential.User && c.App:
		// Another application has what the user allowed it, and no role of the user's ever helps it.
		if rule.AllowUser && c.User != "" && rule.UserScope != "" && slices.Contains(c.Scopes, rule.UserScope) {
			return nil
		}
		// The mark takes the place of the scope only, not of what the route asks of the user.
		if rule.AllowUser && c.User != "" && rule.OwnApp && c.OwnApp {
			return nil
		}
	case c.Kind == credential.User:
		if rule.AllowUser && c.User != "" || Holds(c, rule.Permission) || Holds(c, rule.Or) || len(narrow(c, rule.Narrow)) > 0 {
			return nil
		}
	case c.Kind == credential.Run:
		if rule.Run && c.User != "" && rule.takesRun(c.Scopes) {
			return nil
		}
	case c.Kind == credential.Key:
		if rule.Or != "" && slices.Contains(c.Scopes, rule.Or) {
			return nil
		}
		if rule.Permission != "" && slices.ContainsFunc(c.Scopes, func(held string) bool {
			name, thing, one := strings.Cut(held, ":")
			return held == rule.Permission || rule.KeyForOne && one && thing != "" && name == rule.Permission
		}) {
			return nil
		}
		if rule.AllowUser && c.User != "" && rule.UserScope != "" && rule.UserScope != credential.OpenID &&
			slices.Contains(c.Scopes, rule.UserScope) {
			return nil
		}
	}
	return errs.New("forbidden")
}

func (rule Rule) takesRun(scopes []string) bool {
	return slices.ContainsFunc(scopes, func(held string) bool {
		name, _, one := strings.Cut(held, ":")
		return (!one || rule.RunForOne) && (rule.Permission != "" && name == rule.Permission || rule.Or != "" && held == rule.Or ||
			rule.AllowUser && rule.UserScope != "" && rule.UserScope != credential.OpenID && name == rule.UserScope)
	})
}

// Require lets a request through only if the rule allows its caller.
func Require(rule Rule) func(http.Handler) http.Handler {
	if rule == (Rule{}) {
		panic("authz: a route without a rule")
	}
	if rule.OwnApp && !rule.AllowUser {
		panic("authz: OwnApp without AllowUser opens nothing")
	}
	if rule.RunForOne && !rule.Run || rule.Run && rule.Permission == "" && (!rule.AllowUser || rule.UserScope == "" || rule.UserScope == credential.OpenID) {
		panic("authz: Run without a scope opens nothing")
	}
	if rule.KeyForOne && rule.Permission == "" {
		panic("authz: KeyForOne without a permission opens nothing")
	}
	if rule.Or != "" && (rule.Permission == "" || rule.Or == rule.Permission) {
		panic("authz: Or stands beside another permission")
	}
	if rule.Narrow != "" && narrowRights[rule.Narrow] == nil {
		panic("authz: nobody holds this permission for one thing")
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if err := rule.Decide(credential.From(r.Context())); err != nil {
				httpx.WriteError(w, r, err)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}
