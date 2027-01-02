package mail_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/iRavenIO/odin/internal/mail"
	"github.com/iRavenIO/odin/pkg/ids"
	"github.com/iRavenIO/odin/pkg/mailcode"
)

const dagrLink = "https://id.example.test/console/schedules/sch_1"

// dagrMails names, for each of Dagr's mails, the variable that holds a code and the list of its codes.
var dagrMails = map[string]struct {
	variable string
	codes    []string
}{
	"dagr/run_ended":     {"outcome", mailcode.DagrOutcomes},
	"dagr/not_started":   {"reason", mailcode.DagrReasons},
	"dagr/schedule_held": {"reason", mailcode.DagrReasons},
}

func (r *rig) dagr(template, lang string, data map[string]string) parsed {
	r.t.Helper()
	before := len(r.smtp.received())
	require.Zero(r.t, r.handle(r.message(ask{id: ids.New("mlr"), template: template, address: "a@example.test", lang: lang, data: data})))
	got := r.smtp.received()
	require.Len(r.t, got, before+1, "%s in %s with %v", template, lang, data)
	mail := parse(r.t, got[before])
	mail.text = strings.ReplaceAll(mail.text, "\r\n", "\n")
	return mail
}

func TestDagr_EachMailInEachLanguageWithEveryCode(t *testing.T) {
	r := newRig(t)
	r.conf["odin.mail.per_address_per_hour"] = 100000
	for template, of := range dagrMails {
		for _, lang := range []string{"en", "nl", "de", "fr"} {
			text := mail.Builtin(template, lang)
			if lang != "en" {
				require.NotEqual(t, mail.Builtin(template, "en"), text, "%s in %s", template, lang)
			}
			said := map[string]string{}
			for _, code := range of.codes {
				got := r.dagr(template, lang, map[string]string{of.variable: code, "name": "Nightly report", "link": dagrLink})
				require.Equal(t, text.Subject, got.subject)
				before, sentence, found := strings.Cut(strings.TrimSpace(got.text), "\n\nNightly report\n\n")
				require.True(t, found, got.text)
				require.NotContains(t, before, "\n")
				sentence, rest, found := strings.Cut(sentence, "\n\n")
				require.True(t, found, got.text)
				require.True(t, strings.HasSuffix(rest, "\n\n"+dagrLink), got.text)
				require.NotContains(t, got.text, "{{")
				require.NotEqual(t, code, sentence, "%s in %s is said in words", code, lang)
				require.True(t, strings.HasSuffix(sentence, "."), sentence)
				require.Empty(t, said[sentence], "%s in %s says the same as another", code, lang)
				said[sentence] = code
			}
		}
	}
	require.Empty(t, r.fronts.requests(), "no front end is asked for a mail of Dagr")
	require.Zero(t, r.alerts())
}

func TestDagr_WithoutANameTheMailReadsWell(t *testing.T) {
	r := newRig(t)
	for _, data := range []map[string]string{{"outcome": "failed", "link": dagrLink}, {"outcome": "failed", "name": "", "link": dagrLink}} {
		got := r.dagr("dagr/run_ended", "en", data)
		require.Equal(t, "A scheduled run at Acme ended.\n\nThe run failed.\n\nSee:\n\n"+dagrLink, strings.TrimSpace(got.text))
	}
	// A language that has no text is answered in English, words and frame alike.
	got := r.dagr("dagr/schedule_held", "es", map[string]string{"reason": "owner_away", "name": "Weekly", "link": dagrLink})
	require.Equal(t, "A schedule is on hold", got.subject)
	require.Contains(t, got.text, "Weekly\n\nThe account of its owner is suspended.")
}

func TestDagr_AnUnknownCodeOrABrokenNameIsDropped(t *testing.T) {
	r := newRig(t)
	n := 0
	for template, mail := range dagrMails {
		other := "reason"
		if mail.variable == "reason" {
			other = "outcome"
		}
		for name, data := range map[string]map[string]string{
			"unknown code":      {mail.variable: "later", "link": dagrLink},
			"no code":           {"link": dagrLink},
			"code of the other": {mail.variable: map[string]string{"outcome": "late", "reason": "completed"}[mail.variable], "link": dagrLink},
			"wrong variable":    {other: mail.codes[0], "link": dagrLink},
			"a sentence":        {mail.variable: "The run failed.", "link": dagrLink},
			"name with a break": {mail.variable: mail.codes[0], "name": "a\nb", "link": dagrLink},
			"name with a tab":   {mail.variable: mail.codes[0], "name": "a\tb", "link": dagrLink},
			"name too long":     {mail.variable: mail.codes[0], "name": strings.Repeat("ö", 121), "link": dagrLink},
			"no link":           {mail.variable: mail.codes[0], "name": "a"},
		} {
			require.Zero(t, r.handle(r.message(ask{template: template, data: data})), "%s: %s", template, name)
			n++
		}
	}
	require.Equal(t, float64(n), r.dropped("invalid"))
	require.Empty(t, r.smtp.heard())

	got := r.dagr("dagr/not_started", "en", map[string]string{"reason": "late", "name": strings.Repeat("ö", 120), "link": dagrLink})
	require.Contains(t, got.text, strings.Repeat("ö", 120))
}

func TestDagr_ConfirmDueAndSeveralInEachLanguage(t *testing.T) {
	r := newRig(t)
	for _, lang := range []string{"en", "nl", "de", "fr"} {
		for template, data := range map[string]map[string]string{
			"dagr/confirm_due": {"name": "Nightly report", "date": "2027-02-01", "link": dagrLink},
			"dagr/several":     {"count": "12", "link": dagrLink},
		} {
			text := mail.Builtin(template, lang)
			if lang != "en" {
				require.NotEqual(t, mail.Builtin(template, "en"), text, "%s in %s", template, lang)
			}
			got := r.dagr(template, lang, data)
			require.Equal(t, text.Subject, got.subject)
			require.NotContains(t, got.text, "{{")
			require.Contains(t, got.text, "Acme")
			require.True(t, strings.HasSuffix(strings.TrimSpace(got.text), "\n\n"+dagrLink), got.text)
			for name, value := range data {
				require.Equal(t, 1, strings.Count(got.text, value), "%s of %s in %s", name, template, lang)
			}
			if name := data["name"]; name != "" {
				require.Contains(t, got.text, "\n\n"+name+"\n\n")
				delete(data, "name")
				require.NotContains(t, r.dagr(template, lang, data).text, "\n\n\n")
			}
		}
	}
	require.Empty(t, r.fronts.requests(), "no front end is asked for a mail of Dagr")
}

func TestDagr_ConfirmDueAndSeveralWithAnotherForm(t *testing.T) {
	r := newRig(t)
	n := 0
	for template, all := range map[string][]map[string]string{
		"dagr/confirm_due": {{}, {"date": ""}, {"date": "1 February"}, {"date": "2027-13-01"}, {"date": "2027-02-01\n"}, {"date": "2027-02-01", "name": "a\nb"},
			{"date": "2027-02-01", "name": strings.Repeat("ö", 121)}},
		"dagr/several": {{}, {"count": ""}, {"count": "1"}, {"count": "-3"}, {"count": "many"}, {"count": "1234567"}},
	} {
		for _, data := range all {
			data["link"] = dagrLink
			require.Zero(t, r.handle(r.message(ask{template: template, data: data})), "%s: %v", template, data)
			n++
		}
		require.Zero(t, r.handle(r.message(ask{template: template, data: map[string]string{"date": "2027-02-01", "count": "3"}})), "no link")
		n++
	}
	require.Equal(t, float64(n), r.dropped("invalid"))
	require.Empty(t, r.smtp.heard())
}
