package domain

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/iRavenIO/odin/pkg/errs"
)

func num(n float64) *float64 { return &n }

func text(n int) string { return `"` + strings.Repeat("é", n) + `"` }

func list(n int) string {
	return "[" + strings.TrimSuffix(strings.Repeat(`"a",`, n), ",") + "]"
}

func object(n int) string {
	m := map[string]string{}
	for i := range n {
		m[strings.Repeat("k", i+1)] = "v"
	}
	b, _ := json.Marshal(m)
	return string(b)
}

// run checks each value; rule is empty for one that is accepted.
func run(t *testing.T, d Def, cases map[string]string) {
	t.Helper()
	d.Name = "p.s"
	for value, rule := range cases {
		err := Validate(d, json.RawMessage(value))
		if rule == "" {
			require.NoError(t, err, "%.60s", value)
			continue
		}
		var e *errs.Error
		require.ErrorAs(t, err, &e, "%.60s", value)
		require.Equal(t, "setting_invalid", e.Code)
		require.Equal(t, map[string]any{"name": "p.s", "rule": rule}, e.Details, "%.60s", value)
	}
}

func TestValidate_bool(t *testing.T) {
	run(t, Def{Type: "bool"}, map[string]string{"true": "", "false": "", `"true"`: "type", "1": "type", "null": "type", "": "type", "true false": "type"})
}

func TestValidate_number(t *testing.T) {
	run(t, Def{Type: "number", Min: num(30), Max: num(3600)}, map[string]string{"30": "", "3600": "", "600": "",
		"29": "min", "3601": "max", "30.5": "type", "3e2": "type", `"60"`: "type", "null": "type", "99999999999999999999": "type"})
	run(t, Def{Type: "number"}, map[string]string{"-5": "", "0": ""})
}

func TestValidate_text(t *testing.T) {
	run(t, Def{Type: "text"}, map[string]string{`""`: "", text(2000): "", text(2001): "length", "3": "type", "null": "type"})
	run(t, Def{Type: "text", Allowed: []string{"a", "b"}}, map[string]string{`"a"`: "", `"c"`: "allowed", `""`: "allowed"})
	run(t, Def{Type: "text", Format: "url"}, map[string]string{`""`: "", `"https://a.example/x"`: "", `"http://10.0.0.1:9000"`: "",
		`"ftp://a.example"`: "format", `"javascript:alert(1)"`: "format", `"https://u:p@a.example"`: "format", `"a.example"`: "format", `"https://"`: "format"})
	run(t, Def{Type: "text", Format: "hex_color"}, map[string]string{`"#FF8A5C"`: "", `"#fff"`: "", `"FF8A5C"`: "format", `"#ggg"`: "format"})
	run(t, Def{Type: "text", Format: "timezone"}, map[string]string{`"Europe/Amsterdam"`: "", `"UTC"`: "", `"Local"`: "format", `""`: "format", `"Mars/Base"`: "format", `"../etc/passwd"`: "format"})
	run(t, Def{Type: "text", Format: "bcp47"}, map[string]string{`"en"`: "", `"nl-BE"`: "", `"not a tag"`: "format", `""`: "format"})
	run(t, Def{Type: "text", Format: "name"}, map[string]string{`"Odin"`: "", text(60): "", text(61): "format", `""`: "format", `"a\nb"`: "format"})
}

func TestValidate_list(t *testing.T) {
	run(t, Def{Type: "list"}, map[string]string{"[]": "", list(50): "", list(51): "max_items", `["a",1]`: "type",
		`[null]`: "type", `"a"`: "type", "null": "type", "[" + text(2001) + "]": "length"})
	run(t, Def{Type: "list", MaxItems: 2, Allowed: []string{"a"}}, map[string]string{list(2): "", list(3): "max_items", `["b"]`: "allowed"})
}

func TestValidate_map(t *testing.T) {
	run(t, Def{Type: "map"}, map[string]string{"{}": "", object(50): "", object(51): "max_keys", `{"a":1}`: "type",
		`{"a":null}`: "type", `[]`: "type", "null": "type", `{"a":` + text(2001) + `}`: "length",
		`{` + text(2001) + `:"a"}`: "length"})
}

func TestValidate_secret(t *testing.T) {
	run(t, Def{Type: "secret"}, map[string]string{`"x"`: "", `"` + strings.Repeat("x", 8192) + `"`: "",
		`""`: "length", `"` + strings.Repeat("x", 8193) + `"`: "length", text(4097): "length", "1": "type", "null": "type"})
}

func TestConstraint_AtLeastOneTrue(t *testing.T) {
	c := []Constraint{{Kind: AtLeastOneTrue, Names: []string{"p.a", "p.b"}}}
	values := func(a, b string) map[string]json.RawMessage {
		return map[string]json.RawMessage{"p.a": json.RawMessage(a), "p.b": json.RawMessage(b)}
	}
	require.NoError(t, CheckConstraints(c, values("true", "false")))
	require.NoError(t, CheckConstraints(c, values("false", "true")))
	require.True(t, errs.Is(CheckConstraints(c, values("false", "false")), "setting_invalid"))
	require.True(t, errs.Is(CheckConstraints(c, map[string]json.RawMessage{}), "setting_invalid"))
}
