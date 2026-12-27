package mail_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/iRavenIO/odin/pkg/ids"
)

// alert asks for the alert mail, as it was asked for before its details were sent when data has none.
func (r *rig) alert(data map[string]string, lang string) parsed {
	r.t.Helper()
	all := map[string]string{"alert_key": "huginn.ceiling.reached", "severity": "critical",
		"link": "https://id.example.test/console/alerts"}
	for k, v := range data {
		all[k] = v
	}
	before := len(r.smtp.received())
	require.Zero(r.t, r.handle(r.message(ask{id: ids.New("mlr"), template: "yggdrasil/alert", address: "a@example.test",
		lang: lang, data: all})))
	got := r.smtp.received()
	require.Len(r.t, got, before+1)
	return parse(r.t, got[before])
}

func TestWords_SentenceForValue_EscapedAndOnOneLine(t *testing.T) {
	r := newRig(t)
	r.fronts.raw["alert"] = `{"subject":"S {{alert_key}}","text":"{{alert_key}}|{{severity}}|{{link}}","html":"<p>{{alert_key}}</p>",` +
		`"words":{"alert_key":{"huginn.ceiling.reached":"<b>Full</b> {{link}}\r\nBcc: x@example.test"},` +
		`"severity":{"warning":"Careful","__proto__":"proto","constructor":"built"}}}`
	got := r.alert(nil, "en")
	require.Equal(t, "S <b>Full</b> {{link}}Bcc: x@example.test", got.subject)
	require.Empty(t, got.header.Get("Bcc"))
	require.Contains(t, got.text, "<b>Full</b> {{link}}", "a sentence is placed once, as every value is")
	require.Contains(t, got.html, "&lt;b&gt;Full&lt;/b&gt; {{link}}")
	require.Contains(t, got.text, "|critical|", "a value without a sentence stays")
	require.Contains(t, r.alert(map[string]string{"severity": "__proto__"}, "en").text, "|proto|")
	require.Contains(t, r.alert(map[string]string{"severity": "constructor"}, "en").text, "|built|")
	require.Contains(t, r.alert(map[string]string{"severity": "toString"}, "en").text, "|toString|")
}

// Words of a wrong form or over the bounds are left out whole, and the template is still used.
func TestWords_WrongForm_Ignored(t *testing.T) {
	many := make([]string, 0, 201)
	for i := range 201 {
		many = append(many, fmt.Sprintf(`"v%d":"s"`, i))
	}
	variables := make([]string, 0, 32)
	for i := range 32 {
		variables = append(variables, fmt.Sprintf(`"v%d":{}`, i))
	}
	good := `"severity":{"critical":"Sentence"}`
	for name, words := range map[string]string{
		"a text":         `"words"`,
		"a list":         `[]`,
		"a number":       `{` + good + `,"alert_key":{"a":1}}`,
		"a flat map":     `{` + good + `,"alert_key":"x"}`,
		"empty sentence": `{` + good + `,"alert_key":{"a":""}}`,
		"long sentence":  `{` + good + `,"alert_key":{"a":"` + strings.Repeat("x", 1001) + `"}}`,
		"many values":    `{` + good + `,"alert_key":{` + strings.Join(many, ",") + `}}`,
		"many variables": `{` + good + `,` + strings.Join(variables, ",") + `}`,
	} {
		r := newRig(t)
		r.fronts.raw["alert"] = `{"subject":"Theirs","text":"{{alert_key}}|{{severity}}|{{link}}","words":` + words + `}`
		got := r.alert(nil, "en")
		require.Equal(t, "Theirs", got.subject, name)
		require.Contains(t, got.text, "|critical|", name)
		require.Zero(t, r.alerts(), name)
	}
}

// The words are those of the template they came with: by language, and kept with it over an ETag.
func TestWords_PerLanguage_KeptWithTheTemplate(t *testing.T) {
	r := newRig(t)
	for lang, sentence := range map[string]string{"nl": "Kritiek", "de": "Kritisch"} {
		r.fronts.raw["alert "+lang] = `{"subject":"{{severity}}","text":"{{alert_key}} {{link}}","words":{"severity":{"critical":"` +
			sentence + `"}}}`
	}
	r.fronts.etags = true
	for range 2 {
		require.Equal(t, "Kritiek", r.alert(nil, "nl").subject)
		require.Equal(t, "Kritisch", r.alert(nil, "de").subject)
	}
	require.Contains(t, strings.Join(r.fronts.requests(), "\n"), `nl "nl"`, "the second time with the tag")
}

// Without a front end the alert can be read, in one language, also when it was asked for before its details.
func TestWords_BuiltInAlert(t *testing.T) {
	r := newRig(t)
	r.fronts.status = 404
	got := r.alert(nil, "nl")
	require.Equal(t, "Alert: A spending ceiling is reached. Calls under it are refused.", got.subject)
	for _, line := range []string{"Severity: Critical", "Began: -", "About: -", "Amount: -", "Limit: -"} {
		require.Contains(t, got.text, line)
	}
	got = r.alert(map[string]string{"alert_key": "saga.rule.rul_01j00000000000000000000000",
		"started_at": "2026-12-22 10:00 UTC", "about": "window day", "amount": "80%", "limit": "$2.00"}, "en")
	require.Equal(t, "Alert: saga.rule.rul_01j00000000000000000000000", got.subject)
	for _, line := range []string{"Began: 22 December 2026, 10:00 UTC", "About: window day", "Amount: 80%", "Limit: $2.00"} {
		require.Contains(t, got.text, line)
	}
}

// A key that names the thing in its last part has the sentence of the key without it, in the built-in words
// and in those of a front end. A last part that is no id is a key of its own.
func TestWords_AlertKeyWithAnID(t *testing.T) {
	r := newRig(t)
	r.fronts.status = 404
	got := r.alert(map[string]string{"alert_key": "huginn.route.unhealthy." + ids.New("rte")}, "en")
	require.Equal(t, "Alert: A route to a model is failing.", got.subject)
	for _, key := range []string{"huginn.route.unhealthy.europe", "saga.rule." + ids.New("rul")} {
		require.Equal(t, "Alert: "+key, r.alert(map[string]string{"alert_key": key}, "en").subject)
	}
}
