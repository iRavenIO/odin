package authz

import (
	"regexp"
	"slices"
	"strings"

	"github.com/iRavenIO/odin/pkg/credential"
)

// Manager is the role that holds nothing by itself. The owner chooses its rights from the list below, and Heimdall
// writes them into the token. What is not in the list is no right, whatever a token says.
const Manager = credential.RoleManager

// The rights that hold as a whole.
var wholeRights = []string{"heimdall.users.read", "heimdall.users.create", "heimdall.users.write", "heimdall.users.delete",
	"heimdall.providers.read"}

// The rights that hold for one thing, which stands behind the colon.
var narrowRights = map[string]*regexp.Regexp{
	"heimdall.users.attribute.write": regexp.MustCompile(`^[a-z][a-z0-9_]{0,39}$`),
	"odin.settings.read":             regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}(\.[a-z][a-z0-9_]{0,31}){1,4}$`),
	"odin.settings.write":            regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}(\.[a-z][a-z0-9_]{0,31}){1,4}$`),
	"odin.documents.write":           regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}(\.[a-z][a-z0-9_]{0,31}){1,3}$`),
}

// maxRight is the longest right. A token has room for a list of them.
const maxRight = 100

// Right tells whether a manager may have this right: a permission, or a permission, a colon and the one thing.
func Right(text string) bool {
	permission, thing, narrow := strings.Cut(text, ":")
	if !narrow {
		return slices.Contains(wholeRights, text)
	}
	form := narrowRights[permission]
	return len(text) <= maxRight && form != nil && form.MatchString(thing)
}

// Holds tells whether the signed-in caller holds the whole permission: by their role, by a grant to them that the
// role allows, or, as a manager, by a right.
func Holds(c credential.Caller, permission string) bool {
	if c.Kind != credential.User || c.App {
		return false
	}
	if c.Role == Manager {
		return slices.Contains(wholeRights, permission) && slices.Contains(c.Rights, permission)
	}
	return RoleHolds(c.Role, permission) || granted(c, permission)
}

// HoldsFor tells whether the signed-in caller, a key or the credential of a run holds the permission for this one thing. A
// handler behind a Rule that is Narrow or has RunForOne or KeyForOne asks this before every other check. Who may write a setting may read it.
func HoldsFor(c credential.Caller, permission, thing string) bool {
	if c.Kind == credential.Run || c.Kind == credential.Key {
		return permission != "" && thing != "" && (slices.Contains(c.Scopes, permission) || slices.Contains(c.Scopes, permission+":"+thing))
	}
	if Holds(c, permission) {
		return true
	}
	return slices.ContainsFunc(narrow(c, permission), func(one string) bool { return one == thing })
}

// narrow are the things for which a manager holds the permission.
func narrow(c credential.Caller, permission string) (things []string) {
	if c.Kind != credential.User || c.App || c.Role != Manager {
		return nil
	}
	for _, right := range c.Rights {
		of, thing, _ := strings.Cut(right, ":")
		if thing != "" && Right(right) && (of == permission || permission == "odin.settings.read" && of == "odin.settings.write") {
			things = append(things, thing)
		}
	}
	return things
}
