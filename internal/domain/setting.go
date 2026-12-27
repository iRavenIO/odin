package domain

import (
	"bytes"
	"encoding/json"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"time"
	"unicode"
	"unicode/utf8"

	// A program in an empty image still knows the names of the time zones.
	_ "time/tzdata"

	"golang.org/x/text/language"

	"github.com/iRavenIO/odin/pkg/authz"
	"github.com/iRavenIO/odin/pkg/errs"
)

// The limits of a setting.
const (
	MaxText    = 2000
	MaxItems   = 50
	MaxKeys    = 50
	MaxSecret  = 8192
	MaxNameLen = 60
)

// AtLeastOneTrue is the one kind of constraint.
const AtLeastOneTrue = "at_least_one_true"

// Def is the definition of a setting, as a product declares it.
type Def struct {
	Name      string          `json:"name"`
	Product   string          `json:"-"`
	Type      string          `json:"type"`
	Default   json.RawMessage `json:"default"`
	Min       *float64        `json:"min,omitempty"`
	Max       *float64        `json:"max,omitempty"`
	Allowed   []string        `json:"allowed,omitempty"`
	Format    string          `json:"format,omitempty"`
	MaxItems  int             `json:"max_items,omitempty"`
	WriteRole string          `json:"write_role"`
	Public    bool            `json:"public,omitempty"`
}

// Constraint is a rule over several settings of one product.
type Constraint struct {
	Kind  string   `json:"kind"`
	Names []string `json:"names"`
}

// Declaration is what a product publishes on odin.<product>.settings.declared.
type Declaration struct {
	Product     string       `json:"product"`
	Release     string       `json:"release"`
	Settings    []Def        `json:"settings"`
	Constraints []Constraint `json:"constraints"`
	Resources   []string     `json:"resources"`
}

// Invalid is the refusal of a value. It names the setting and the rule, never the value.
func Invalid(name, rule string) error {
	return errs.New("setting_invalid", map[string]any{"name": name, "rule": rule})
}

var (
	hexColor = regexp.MustCompile(`^#([0-9a-fA-F]{3}|[0-9a-fA-F]{6})$`)
	integer  = regexp.MustCompile(`^-?(0|[1-9][0-9]*)$`)
)

// Formats are the forms a text can be asked to have.
var Formats = []string{"url", "hex_color", "timezone", "bcp47", "name", "manager_right"}

// fits tells whether a text has a form. An address may be empty, which says there is none.
func fits(format, s string) bool {
	switch format {
	case "url":
		if s == "" {
			return true
		}
		u, err := url.Parse(s)
		return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Hostname() != "" && u.User == nil
	case "hex_color":
		return hexColor.MatchString(s)
	case "timezone":
		if s == "" || s == "Local" {
			return false
		}
		_, err := time.LoadLocation(s)
		return err == nil
	case "bcp47":
		_, err := language.Parse(s)
		return err == nil
	case "name":
		n := utf8.RuneCountInString(s)
		return n >= 1 && n <= MaxNameLen && !slices.ContainsFunc([]rune(s), unicode.IsControl)
	case "manager_right":
		return authz.Right(s)
	}
	return format == ""
}

func (d Def) text(s string) error {
	switch {
	case utf8.RuneCountInString(s) > MaxText:
		return Invalid(d.Name, "length")
	case len(d.Allowed) > 0 && !slices.Contains(d.Allowed, s):
		return Invalid(d.Name, "allowed")
	case !fits(d.Format, s):
		return Invalid(d.Name, "format")
	}
	return nil
}

// Validate checks a value, written as JSON, against its definition.
func Validate(d Def, value json.RawMessage) error {
	raw := bytes.TrimSpace(value)
	if !json.Valid(raw) || string(raw) == "null" {
		return Invalid(d.Name, "type")
	}
	wrong := Invalid(d.Name, "type")
	switch d.Type {
	case "bool":
		var b bool
		if json.Unmarshal(raw, &b) != nil {
			return wrong
		}
	case "number":
		if !integer.Match(raw) {
			return wrong
		}
		n, err := strconv.ParseInt(string(raw), 10, 64)
		if err != nil {
			return wrong
		}
		if d.Min != nil && float64(n) < *d.Min {
			return Invalid(d.Name, "min")
		}
		if d.Max != nil && float64(n) > *d.Max {
			return Invalid(d.Name, "max")
		}
	case "text":
		var s string
		if json.Unmarshal(raw, &s) != nil {
			return wrong
		}
		return d.text(s)
	case "list":
		var l []*string
		if json.Unmarshal(raw, &l) != nil {
			return wrong
		}
		most := d.MaxItems
		if most <= 0 {
			most = MaxItems
		}
		if len(l) > most {
			return Invalid(d.Name, "max_items")
		}
		for _, s := range l {
			if s == nil {
				return wrong
			}
			if err := d.text(*s); err != nil {
				return err
			}
		}
	case "map":
		var m map[string]*string
		if json.Unmarshal(raw, &m) != nil {
			return wrong
		}
		if len(m) > MaxKeys {
			return Invalid(d.Name, "max_keys")
		}
		for k, s := range m {
			if s == nil {
				return wrong
			}
			if utf8.RuneCountInString(k) > MaxText {
				return Invalid(d.Name, "length")
			}
			if err := d.text(*s); err != nil {
				return err
			}
		}
	case "secret":
		var s string
		if json.Unmarshal(raw, &s) != nil {
			return wrong
		}
		if len(s) < 1 || len(s) > MaxSecret {
			return Invalid(d.Name, "length")
		}
	default:
		return wrong
	}
	return nil
}

// CheckConstraints checks the values as they would be after a write. A name without a value counts as false.
func CheckConstraints(constraints []Constraint, values map[string]json.RawMessage) error {
	for _, c := range constraints {
		if c.Kind != AtLeastOneTrue || len(c.Names) == 0 {
			continue
		}
		if !slices.ContainsFunc(c.Names, func(n string) bool { return string(bytes.TrimSpace(values[n])) == "true" }) {
			return Invalid(c.Names[0], c.Kind)
		}
	}
	return nil
}
