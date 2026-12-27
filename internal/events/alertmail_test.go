package events

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/iRavenIO/odin/internal/domain"
	"github.com/iRavenIO/odin/internal/store"
)

func TestAlertMail_Data(t *testing.T) {
	at := int64(1798041600000) // 2026-12-23 16:00 UTC
	const link = "https://id.example.test/console/alerts"
	for name, c := range map[string]struct{ data, about, amount, limit string }{
		"a ceiling": {`{"subject_kind":"tenant","window":"day","percent":80}`, "subject kind tenant, window day", "80%", "-"},
		"money":     {`{"amount_credits":12500000,"limit_credits":20000001}`, "-", "$12.50", "$20.000001"},
		"a rule":    {`{"rule":"rul_01j00000000000000000000000","value":2.5,"threshold":2}`, "rule rul_01j00000000000000000000000", "2.5", "2"},
		"a route":   {`{"route":"main","provider":"openai","model":"gpt-4o"}`, "provider openai, model gpt-4o, route main", "-", "-"},
		// A person is not named, nor a field that is not in the list.
		"a person": {`{"subject_kind":"user","subject_id":"usr_01j00000000000000000000000","user":"jane.doe"}`,
			"subject kind user", "-", "-"},
		"a named group": {`{"subject_kind":"group","subject_id":"grp_01j00000000000000000000000","subject_name":"sales"}`,
			"subject kind group, subject name sales", "-", "-"},
		"a key without a name": {`{"subject_kind":"key","subject_id":"key_01j00000000000000000000000"}`,
			"subject kind key, subject id key_01j00000000000000000000000", "-", "-"},
		"a person by name": {`{"subject_kind":"user","subject_name":"jane"}`, "subject kind user", "-", "-"},
		"not credits":      {`{"amount_credits":1.5,"limit_credits":"9"}`, "-", "-", "-"},
		"nothing":          {`{}`, "-", "-", "-"},
	} {
		got := mailData(store.Alert{Key: "huginn.ceiling.warn", Severity: "warning", FirstAt: at, Data: c.data}, link)
		require.Equal(t, map[string]string{"alert_key": "huginn.ceiling.warn", "severity": "warning", "link": link,
			"started_at": "2026-12-23 16:00 UTC", "about": c.about, "amount": c.amount, "limit": c.limit}, got, name)
	}
}

// A name with marks of html is text in the mail, and text as it is in the text form.
func TestAlertMail_NameIsText(t *testing.T) {
	data := domain.WithName(`{"subject_kind":"group","subject_id":"grp_01j00000000000000000000000"}`, "<a href=x>Ops</a>\nAbout")
	got := mailData(store.Alert{Data: data}, "")
	require.Equal(t, "subject kind group, subject name <a href=x>Ops</a> About", got["about"])
}
