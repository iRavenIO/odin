// Package odin holds what the program carries with it: Odin's own settings and its migrations.
package odin

import (
	"embed"
	"encoding/json"
	"slices"

	"github.com/iRavenIO/odin/internal/domain"
	"github.com/iRavenIO/odin/pkg/product"
	"github.com/iRavenIO/odin/pkg/settings"
	"github.com/iRavenIO/odin/pkg/version"
	"github.com/iRavenIO/vor/tell"
)

// Migrations are the files that bring Odin's tables to the form of this program.
//
//go:embed migrations/*.sql migrations/clickhouse/*.sql
var Migrations embed.FS

func bound(n float64) *float64 { return &n }

func def(name, typ string, value any, role string) settings.Def {
	return settings.Def{Name: name, Type: typ, Default: value, WriteRole: role}
}

func within(d settings.Def, low, high float64) settings.Def {
	d.Min, d.Max = bound(low), bound(high)
	return d
}

func as(d settings.Def, format string) settings.Def {
	d.Format = format
	return d
}

func of(d settings.Def, words ...string) settings.Def {
	d.Allowed = words
	return d
}

func shown(d settings.Def) settings.Def {
	d.Public = true
	return d
}

func portal(name, typ string, value any) settings.Def {
	return shown(def("odin.portal."+name, typ, value, "admin"))
}

// switches say whether an optional product is installed. Only the deployment sets them (publish.SetByDeployment).
func switches() []settings.Def {
	var out []settings.Def
	for _, p := range product.All() {
		if p.Switch != "" {
			out = append(out, shown(def(p.Switch, "bool", false, "owner")))
		}
	}
	return out
}

var list = slices.Concat([]settings.Def{
	shown(as(def("odin.brand.name", "text", "Odin", "admin"), "name")),
	shown(as(def("odin.brand.logo_url", "text", "", "admin"), "url")),
	// Shown on dark grounds; without it the first logo is used.
	shown(as(def("odin.brand.logo_dark_url", "text", "", "admin"), "url")),
	shown(as(def("odin.brand.color", "text", "#FF8A5C", "admin"), "hex_color")),
},
	switches(),
	[]settings.Def{
		within(def("odin.events.keep_days", "number", 400, "admin"), 30, 3650),
		of(def("odin.alerts.mail_roles", "list", []string{"owner", "admin"}, "admin"), "owner", "admin", "developer", "reader"),
		within(def("odin.alerts.repeat_hours", "number", 24, "admin"), 1, 720),
		within(def("odin.ledger.waiting", "number", tell.Most, "admin"), 1000, 1_000_000),
		within(def("odin.mail.per_address_per_hour", "number", 20, "admin"), 1, 1000),
	},
	settings.Resource("network"),
	// The fields of the outside systems, which every product that needs one reads by the same names.
	settings.Resource("object_store"), settings.Resource("trace_store"), settings.Resource("mail"),
	[]settings.Def{
		as(portal("languages", "list", []string{"en", "nl", "de"}), "bcp47"),
		as(portal("default_language", "text", "en"), "bcp47"),
		portal("show_safe", "bool", true),
		portal("show_usage", "bool", true),
		portal("show_keys", "bool", true),
		portal("show_access", "bool", true),
		portal("signin_title", "map", map[string]string{}),
		portal("signin_text", "map", map[string]string{}),
		as(portal("terms_url", "text", ""), "url"),
		as(portal("privacy_url", "text", ""), "url"),
		as(portal("support_url", "text", ""), "url"),
		portal("home", "text", "safe"),
	})

// Settings are Odin's own settings, as its services read them.
var Settings = settings.Declare("odin", list)

// Declaration is what the config service declares for Odin itself.
func Declaration() domain.Declaration {
	d := domain.Declaration{Product: "odin", Release: version.Release, Resources: []string{"mail", "trace_store"}}
	for _, o := range list {
		value, err := json.Marshal(o.Default)
		if err != nil {
			panic("odin: a default cannot be written: " + o.Name)
		}
		d.Settings = append(d.Settings, domain.Def{Name: o.Name, Product: "odin", Type: o.Type, Default: value,
			Min: o.Min, Max: o.Max, Allowed: o.Allowed, Format: o.Format, MaxItems: o.MaxItems, WriteRole: o.WriteRole,
			Public: o.Public})
	}
	return d
}
