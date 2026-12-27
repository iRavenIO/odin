package domain

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The name of a group or a key is a person's text: one line, no hidden character, cut, and never a link.
func TestAlertData_SubjectName(t *testing.T) {
	name := func(kind, v string) any {
		data := AlertData([]byte(`{"subject_kind":"` + kind + `","subject_id":"grp_01j00000000000000000000000"}`))
		if NamedSubject(data) == "" {
			return nil
		}
		var out map[string]any
		require.NoError(t, json.Unmarshal([]byte(WithName(data, v)), &out))
		return out["subject_name"]
	}
	for _, v := range []string{"Sales Team", "Équipe d'été", "فروش", "<b>Ops & Co</b>", "Dr. Smith", "release 2.5"} {
		assert.Equal(t, v, name("group", v))
		assert.Equal(t, v, name("key", v))
	}
	assert.Equal(t, "one two three four", name("key", " one\r\ntwo\u2028three\t\u202efour\u200b "))
	assert.Equal(t, strings.Repeat("é", 64)+"...", name("group", strings.Repeat("é", 200)))
	for _, v := range []string{"http://evil.test", "see evil.example", "WWW.evil", "me@host", "10.0.0.1", "mailto:x", "evil\u200b.com", "evil。com", " \n "} {
		assert.Nil(t, name("group", v), v)
	}
	assert.Nil(t, name("user", "Jane Doe"), "a person is not named")
	assert.Nil(t, name("", "Some Sentence"))
	assert.Equal(t, `{"subject_kind":"group"}`, AlertData([]byte(`{"subject_kind":"group","subject_name":"sales"}`)),
		"a name is never taken from a message")
}
