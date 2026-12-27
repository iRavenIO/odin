package events

import (
	"encoding/json"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/iRavenIO/odin/internal/store"
	"github.com/iRavenIO/odin/pkg/ids"
)

// none stands in a mail for what an alert does not have: a template has no condition.
const none = "-"

// What names the thing an alert is about, in the order it is told. Only these fields of the data go into a mail.
var aboutFields = []string{"rule", "provider", "model", "route", "template", "webhook", "space", "subject_kind",
	"subject_id", "window"}

// mailData are the variables of an alert's mail. A time is in UTC, because a mail cannot
// know the reader's zone; the mail service writes it in words, in the language of each reader.
func mailData(a store.Alert, link string) map[string]string {
	var in map[string]any
	_ = json.Unmarshal([]byte(a.Data), &in) // written by domain.AlertData; {} at worst
	var about []string
	for _, name := range aboutFields {
		v, ok := in[name].(string)
		// The id of a person says who, which no alert mail said before.
		if !ok || ids.Prefix(v) == "usr" {
			continue
		}
		// A group or a key is told by its name where the data holds one, and by its id where it does not. No product is
		// asked for it.
		if named, _ := in["subject_name"].(string); name == "subject_id" && named != "" &&
			(in["subject_kind"] == "group" || in["subject_kind"] == "key") {
			name, v = "subject_name", named
		}
		about = append(about, strings.ReplaceAll(name, "_", " ")+" "+v)
	}
	return map[string]string{"alert_key": a.Key, "severity": a.Severity, "link": link,
		"started_at": time.UnixMilli(a.FirstAt).UTC().Format("2006-01-02 15:04") + " UTC",
		"about":      or(strings.Join(about, ", ")),
		"amount":     or(money(in["amount_credits"]), number(in["value"], ""), number(in["percent"], "%")),
		"limit":      or(money(in["limit_credits"]), number(in["limit"], ""), number(in["threshold"], ""))}
}

func or(all ...string) string {
	for _, s := range all {
		if s != "" {
			return s
		}
	}
	return none
}

func number(v any, unit string) string {
	f, ok := v.(float64)
	if !ok {
		return ""
	}
	return strconv.FormatFloat(f, 'f', -1, 64) + unit
}

// money writes credits, millionths of a dollar, as the console does: two places at least, six at most.
func money(v any) string {
	f, ok := v.(float64)
	if !ok || f != math.Trunc(f) || math.Abs(f) >= 1<<53 {
		return ""
	}
	sign, n := "", int64(f)
	if n < 0 {
		sign, n = "-", -n
	}
	part := strconv.FormatInt(n%1_000_000+1_000_000, 10)[1:]
	part = strings.TrimRight(part, "0")
	for len(part) < 2 {
		part += "0"
	}
	return sign + "$" + strconv.FormatInt(n/1_000_000, 10) + "." + part
}
