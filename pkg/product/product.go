// Package product is the one table of the products of Odin. Lists of products elsewhere are made from it.
package product

import (
	"slices"
	"time"
)

// Product is one entry. Its name begins everything it has in a shared store: its tables (<name>_), its keys in the
// cache (<name>:), its part of the object store, its settings (<name>.) and its events (odin.<name>.>).
type Product struct {
	Name string
	// Title is how a text writes the name.
	Title string
	// Front is a front end: it has nothing in a shared store and sends no event.
	Front bool
	// Listed may stand in ODIN_PRODUCTS.
	Listed bool
	// Always is on in every installation.
	Always bool
	// ByDefault is on without a list. Only a product that has a release is.
	ByDefault bool
	// Switch is the setting of the deployment that says whether the product is on. Empty is a product without one.
	Switch string
	// Services are what an upgrade waits for.
	Services []string
	// Judged says that an upgrade compares the product's migrations with those of the release (version.Released).
	Judged bool
	// Traces says that the product has a database in the trace store.
	Traces bool
	// Streams are the streams of commands that this product reads.
	Streams []Stream
	// Roles are the product's accounts at the key service. Without one the product has no keys.
	Roles []Role
	// Access says what each role of a member holds in the product. Nil is not known yet: the product still registers a list of
	// its own.
	Access *Access
}

// Stream is a stream of commands.
type Stream struct {
	Name, Subject string
	Kept          time.Duration
	// Bytes bounds one copy of the stream, and SmallBytes does so in a small installation.
	Bytes, SmallBytes int64
	// Everywhere is a stream that an installation has also without the product in its list.
	Everywhere bool
	// Named is a stream that only an installation whose list names the product has: without a list it is not made. So
	// an account with no room for it meets no new stream in an upgrade.
	Named bool
}

// Role is one account at the key service.
type Role struct {
	Name string
	// Seals and Opens are purposes: "signing" is the key odin-<product>-signing. Every role also opens the product's
	// settings.
	Seals, Opens []string
	// SealsMail says that the role seals addresses for the mail service.
	SealsMail bool
	// OpensSigners says that the role opens the secrets of the signing keys that Heimdall makes for the product: the key
	// odin-<product>-signers. Heimdall seals with that key and cannot open, and the role opens and cannot seal.
	OpensSigners bool
}

// Signers is the purpose of the key that the secrets of signing keys are sealed with. No role names it in Seals or
// Opens: OpensSigners gives it.
const Signers = "signers"

const day = 24 * time.Hour

// all is in the order in which products are published and brought up to date. A product comes in with a release of Odin.
var all = []Product{
	{Name: "heimdall", Title: "Heimdall", Listed: true, Always: true, ByDefault: true, Judged: true,
		Services: []string{"auth", "members", "keys"},
		Roles:    []Role{both("heimdall", true, "secrets", "signing")}},
	{Name: "odin", Title: "Odin", Listed: true, Always: true, ByDefault: true, Judged: true, Traces: true,
		Services: []string{"config", "events", "mail"},
		Streams: []Stream{
			{Name: "MAIL", Subject: "odin.cmd.mail.>", Kept: time.Hour, Bytes: 64 << 20, SmallBytes: 16 << 20, Everywhere: true},
			{Name: "WEBHOOK", Subject: "odin.cmd.odin.webhook", Kept: 5 * day, Bytes: 256 << 20, SmallBytes: 64 << 20, Everywhere: true},
		},
		Roles: []Role{both("odin", true)},
		Access: &Access{Roles: ladder(
			[]string{"odin.settings.read", "odin.events.read", "odin.webhooks.read", "odin.alerts.read"},
			[]string{"odin.webhooks.write"},
			[]string{"odin.settings.write", "odin.documents.write", "odin.alerts.write"},
			[]string{"odin.resources.write"})}},
	{Name: "huginn", Title: "Huginn", Listed: true, ByDefault: true, Judged: true, Traces: true,
		Services: []string{"gateway", "catalog", "meter", "jobs"},
		Roles:    []Role{both("huginn", true, "providers")}},
	{Name: "saga", Title: "Saga", Listed: true, ByDefault: true, Judged: true, Traces: true,
		Services: []string{"ingest", "query", "evals"},
		Streams:  []Stream{{Name: "TRACE", Subject: "odin.cmd.saga.>", Kept: day, Bytes: 2 << 30, SmallBytes: 512 << 20}},
		Roles:    []Role{both("saga", true)}},
	{Name: "muninn", Title: "Muninn", Listed: true, ByDefault: true, Judged: true,
		Services: []string{"store", "data", "index"},
		Roles:    []Role{{Name: "muninn", Seals: []string{"spaces"}, Opens: []string{"spaces"}, SealsMail: true, OpensSigners: true}}},
	{Name: "vor", Title: "Vör", Listed: true, Traces: true,
		Services: []string{"ingest", "query"},
		Streams:  []Stream{{Name: "VOR", Subject: "odin.cmd.vor.>", Kept: 7 * day, Bytes: 64 << 20, SmallBytes: 16 << 20}},
		Roles:    []Role{both("vor", true, "streams", "receipt", "persons")}},
	// Only one service of Forseti may open the signing key. The service of Brokkr that opens uploaded archives may not
	// open its one either. So each of the two has two roles.
	{Name: "forseti", Title: "Forseti", Switch: "odin.forseti.enabled",
		Roles: []Role{both("forseti-effective", false, "signing"), both("forseti-documents", false)}},
	{Name: "brokkr", Title: "Brokkr", Switch: "odin.brokkr.enabled",
		Roles: []Role{both("brokkr-sign", false, "signing"), both("brokkr-library", false, "bundles")}},
	// Only Bifröst's gate holds keys: the door that the outside reaches has no account at the key service. The stream is
	// made for an installation whose own migrate names the product, so no other installation needs room for it.
	{Name: "bifrost", Title: "Bifröst", Switch: "odin.bifrost.enabled",
		Streams: []Stream{{Name: "BIFROST", Subject: "odin.cmd.bifrost.>", Kept: 7 * day, Bytes: 256 << 20, SmallBytes: 64 << 20, Named: true}},
		Roles:   []Role{both("bifrost-gate", false, "tokens", "apps", "held", "rows", "signing", "surfaces")}},
	// The service that answers requests writes the log of a run and reads it. The one that works on runs does so too, and
	// alone opens the credential of a run. It renews it too, and so seals the new one.
	{Name: "sleipnir", Title: "Sleipnir", Listed: true,
		Services: []string{"api", "work"},
		Streams:  []Stream{{Name: "SLEIPNIR", Subject: "odin.cmd.sleipnir.>", Kept: time.Hour, Bytes: 16 << 20, SmallBytes: 4 << 20, Named: true}},
		Roles: []Role{
			{Name: "sleipnir-api", Seals: []string{"runs", "credentials"}, Opens: []string{"runs"}},
			{Name: "sleipnir-work", Seals: []string{"runs", "credentials"}, Opens: []string{"runs", "credentials"}},
		}},
	// The runner has no release yet, so a list must name it. Its events tell Dagr that a run ended.
	{Name: "gleipnir", Title: "Gleipnir", Listed: true,
		Services: []string{"api", "follow"},
		Roles:    []Role{both("gleipnir", false)}},
	// The service that answers requests seals what a schedule does, and the one that fires opens it and never seals. The
	// secret of a hook is sealed by the first and opened only by the second. The door that takes deliveries has no role.
	{Name: "dagr", Title: "Dagr", Listed: true, Switch: "odin.dagr.enabled",
		Services: []string{"api", "tick"},
		Streams:  []Stream{{Name: "DAGR", Subject: "odin.cmd.dagr.>", Kept: day, Bytes: 64 << 20, SmallBytes: 16 << 20, Named: true}},
		Roles: []Role{
			{Name: "dagr-api", Seals: []string{"what", "hooks"}, Opens: []string{"what"}},
			{Name: "dagr-tick", Opens: []string{"what", "hooks"}},
		}},
	// The service of Mímir that answers holds no key. The one that takes what is handed in signs a verdict on a change.
	{Name: "mimir", Title: "Mímir", Switch: "odin.mimir.enabled",
		Roles: []Role{both("mimir-door", false, "signing"), both("mimir-api", false)}},
	{Name: "yggdrasil", Title: "Yggdrasil", Front: true, Listed: true, ByDefault: true},
	{Name: "draupnir", Title: "Draupnir", Front: true, Listed: true, ByDefault: true},
}

func both(name string, mail bool, purposes ...string) Role {
	return Role{Name: name, Seals: purposes, Opens: purposes, SealsMail: mail}
}

// All gives every product, in the order of the table. Nobody may change what an entry holds.
func All() []Product { return slices.Clone(all) }

// Names gives the names of the products that are wanted.
func Names(want func(Product) bool) []string {
	var out []string
	for _, p := range all {
		if want(p) {
			out = append(out, p.Name)
		}
	}
	return out
}
