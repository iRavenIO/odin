package domain

import (
	"encoding/json"
	"maps"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/iRavenIO/odin/pkg/ids"
)

// The limits of an alert.
const (
	maxAlertKey    = 128
	maxAlertData   = 4 << 10
	maxAlertFields = 16
	maxAlertName   = 64
)

// Severities are how grave an alert can be.
var Severities = []string{"info", "warning", "critical"}

var (
	alertKey   = regexp.MustCompile(`^[a-z][a-z0-9_]*(\.[a-z0-9_]+)+$`)
	alertField = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}$`)
	// A name is one word of lower-case letters, digits and the marks of a name: no sentence, no address.
	alertName = regexp.MustCompile(`^[a-z0-9_]+([./-][a-z0-9_]+)*$`)
	// What a mail program makes a link of: a scheme, an address of mail, "www." or something like a domain.
	alertLink = regexp.MustCompile(`(?i)://|@|\bwww\.|[\p{L}\p{N}][.。．｡][\p{L}]{2}|(\d{1,3}\.){3}\d|\b(mailto|tel|sms):`)
)

// shownName is a person's text that may stand in a mail as the name of a group or a key: on one line, with no
// character that hides or turns text, cut at a length. "" is a name that would be a link, or no name.
func shownName(v string) string {
	v = strings.Map(func(r rune) rune {
		switch {
		case unicode.IsSpace(r) || unicode.IsControl(r):
			return ' '
		case unicode.Is(unicode.Cf, r):
			return -1
		}
		return r
	}, v)
	v = strings.Join(strings.Fields(v), " ")
	if alertLink.MatchString(v) {
		return ""
	}
	if r := []rune(v); len(r) > maxAlertName {
		v = strings.TrimSpace(string(r[:maxAlertName])) + "..."
	}
	return v
}

// AlertKey tells whether a product may raise or clear this key: only one under its own name.
func AlertKey(product, key string) bool {
	return len(key) <= maxAlertKey && alertKey.MatchString(key) && strings.HasPrefix(key, product+".")
}

// Severity tells whether a severity is one.
func Severity(s string) bool { return slices.Contains(Severities, s) }

// AlertData keeps of an alert's data what is an id, a number, a switch or a name. Anything else is left out, so
// that no sentence and nothing that looks like a secret is kept; the alert itself is never lost to its data.
func AlertData(raw json.RawMessage) string {
	var in map[string]any
	if len(raw) > maxAlertData || json.Unmarshal(raw, &in) != nil {
		return "{}"
	}
	out := map[string]any{}
	for _, name := range slices.Sorted(maps.Keys(in)) {
		if len(out) == maxAlertFields || !alertField.MatchString(name) {
			continue
		}
		switch v := in[name].(type) {
		case float64, bool:
			out[name] = v
		case string:
			// The name of a group or a key is never taken from a message: see WithName.
			if name != "subject_name" && (ids.Prefix(v) != "" || (len(v) <= maxAlertName && alertName.MatchString(v))) {
				out[name] = v
			}
		}
	}
	b, err := json.Marshal(out)
	if err != nil {
		return "{}"
	}
	return string(b)
}

// NamedSubject is the id of the group or key that kept data is about, or "".
func NamedSubject(data string) string {
	var in map[string]any
	_ = json.Unmarshal([]byte(data), &in)
	id, _ := in["subject_id"].(string)
	if in["subject_kind"] != "group" && in["subject_kind"] != "key" || ids.Prefix(id) == "" {
		return ""
	}
	return id
}

// WithName gives kept data the name of its subject as subject_name, made safe to show. Without a name that can be
// shown, the data stays as it is and the id tells the subject.
func WithName(data, name string) string {
	var out map[string]any
	shown := shownName(name)
	if shown == "" || json.Unmarshal([]byte(data), &out) != nil {
		return data
	}
	out["subject_name"] = shown
	b, err := json.Marshal(out)
	if err != nil {
		return data
	}
	return string(b)
}
