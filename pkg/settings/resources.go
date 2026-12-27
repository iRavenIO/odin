package settings

// AllowPrivate is the switch that lets an address a member typed be a private one. It reads as false until it has
// been read from the product's entry, whatever its default is.
const AllowPrivate = "odin.net.allow_private"

// Resource is the settings of Odin that a product may need: those of one outside system (object_store,
// trace_store or mail), or of the network (the switch for private addresses). Odin declares them; a product that
// needs them reads them by these names. Any other name is a fault of the program.
func Resource(name string) []Def {
	field := func(f, typ string, value any) Def {
		return Def{Name: "odin.resource." + name + "." + f, Type: typ, Default: value, WriteRole: "owner"}
	}
	switch name {
	case "network":
		return []Def{{Name: AllowPrivate, Type: "bool", Default: true, WriteRole: "owner"}}
	case "object_store":
		endpoint := field("endpoint", "text", "")
		endpoint.Format = "url"
		return []Def{endpoint, field("region", "text", ""), field("bucket", "text", ""), field("access_key", "text", ""),
			field("secret_key", "secret", nil),
			// The bucket is in the path, not in the host's name: what a store of one's own understands.
			field("path_style", "bool", true),
			// Whether the store refuses to write over an object when asked to. The test of the resource sets it.
			field("conditional_writes", "bool", false)}
	case "trace_store":
		return []Def{field("endpoint", "text", ""), field("user", "text", ""),
			field("password", "secret", nil), field("secure", "bool", true)}
	case "mail":
		port := field("port", "number", 587)
		low, high := 1.0, 65535.0
		port.Min, port.Max = &low, &high
		encryption := field("encryption", "text", "starttls")
		encryption.Allowed = []string{"starttls", "tls", "none"}
		return []Def{field("host", "text", ""), port, field("user", "text", ""), field("password", "secret", nil),
			encryption, field("from_address", "text", ""), field("from_name", "text", "")}
	}
	panic("settings: there is no such resource: " + name)
}
