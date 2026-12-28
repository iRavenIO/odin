// Package instance is the name of an installation, and what the stores that several installations share call its
// part. Nothing else forms one of these names.
package instance

import (
	"errors"
	"regexp"
)

// Dev is the name of a development stack. It keeps the names without an installation in them, so it must never
// share a store with an installation: sealer.Open refuses it.
const Dev = "dev"

var form = regexp.MustCompile(`^[a-z][a-z0-9]{0,15}$`)

// reserved are the names that a store the installations share has for itself, each with the reason. The users,
// accounts and policies of an installation have its name, so one of these would take over what is there. Some have a
// form that no name has; they are here so that the list is whole wherever it is copied.
var reserved = map[string]string{
	"default":            "the built-in user with every right in Valkey and ClickHouse, and a built-in policy of the key service",
	"root":               "the policy with every right of the key service, and a usual administrator",
	"admin":              "a usual administrator of a store",
	"sys":                "the key service's own path, and the system account of NATS",
	"system":             "ClickHouse's own database",
	"information_schema": "ClickHouse's own database",
	"INFORMATION_SCHEMA": "ClickHouse's own database",
	"$SYS":               "the system account of NATS",
	"$G":                 "the account of NATS for whoever names none",
	"odin":               "the first word of the keys of Odin in the installation that has no prefix",
	"heimdall":           "the first word of the keys of Heimdall in the installation that has no prefix",
	"huginn":             "the first word of the keys of Huginn in the installation that has no prefix",
	"saga":               "the first word of the keys of Saga in the installation that has no prefix",
	"muninn":             "the first word of the keys of Muninn in the installation that has no prefix",
	"vor":                "the first word of the keys of Vör in the installation that has no prefix",
	"forseti":            "the first word of the keys of Forseti in the installation that has no prefix",
	"brokkr":             "the first word of the keys of Brokkr in the installation that has no prefix",
	"rustfsadmin":        "the built-in administrator of RustFS",
	"minioadmin":         "the built-in administrator of MinIO",
	"all":                "a word of ClickHouse for every user or role",
	"any":                "a word of ClickHouse for every user",
	"none":               "a word of ClickHouse for no user or role",
}

// Name is the name of an installation. The zero value is no name, and what takes a Name refuses it.
type Name struct{ s string }

// Parse checks the value of ODIN_NAME.
func Parse(value string) (Name, error) {
	if why, ok := reserved[value]; ok {
		return Name{}, errors.New("ODIN_NAME must not be " + value + ": it is " + why)
	}
	if !form.MatchString(value) {
		return Name{}, errors.New("ODIN_NAME must be 1 to 16 lower-case letters and digits, beginning with a letter")
	}
	return Name{value}, nil
}

// Check is an error for the zero value.
func (n Name) Check() error {
	if n.s == "" {
		return errors.New("instance: the name of the installation is needed")
	}
	return nil
}

func (n Name) String() string { return n.s }

// IsDev tells whether this is a development stack.
func (n Name) IsDev() bool { return n.s == Dev }

// CachePrefix is what stands before every key of the installation in the cache.
func (n Name) CachePrefix() string {
	if n.IsDev() {
		return ""
	}
	return n.s + ":"
}

// Database is the name of a product's database in the trace store.
func (n Name) Database(product string) string {
	if n.IsDev() {
		return product
	}
	return n.s + "_" + product
}

// TransitMount is where the key service has the installation's keys.
func (n Name) TransitMount() string {
	if n.IsDev() {
		return "transit"
	}
	return n.s + "-transit"
}

// SignInPath is where the installation's services sign in to the key service with their Kubernetes accounts.
func (n Name) SignInPath() string {
	if n.IsDev() {
		return "auth/kubernetes"
	}
	return "auth/" + n.s + "-kubernetes"
}
