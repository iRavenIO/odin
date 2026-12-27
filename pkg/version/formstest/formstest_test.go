package formstest

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

// Every stored thing of the programs still has the number 1, so the harness is tried with a made-up form: form 2
// has a field that form 1 lacks.
type thing struct {
	V    int    `json:"v"`
	Name string `json:"name"`
	Note string `json:"note,omitempty"`
}

func made(number int) Form {
	return Form{Number: number,
		Read: func(b []byte) (any, error) {
			var t thing
			return t, json.Unmarshal(b, &t)
		},
		Write: func(v any, old bool) ([]byte, error) {
			t := v.(thing)
			t.V = 2
			if old {
				t.V, t.Note = 1, ""
			}
			return json.Marshal(t)
		}}
}

func root(t *testing.T, forms string, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	files["forms.txt"] = forms
	for name, text := range files {
		p := filepath.Join(dir, name)
		require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o700))
		require.NoError(t, os.WriteFile(p, []byte(text), 0o600))
	}
	return dir
}

const one, two = `{"v":1,"name":"a"}`, `{"name":"a","note":"n","v":2}`

func TestProblems_TwoForms(t *testing.T) {
	ok := func() map[string]string {
		return map[string]string{"testdata/forms/made.up/1.json": one, "testdata/forms/made.up/2.json": two}
	}
	require.Empty(t, Problems(root(t, "made.up 2\n", ok()), map[string]Form{"made.up": made(2)}))

	broken := made(2)
	broken.Write = func(v any, _ bool) ([]byte, error) { return json.Marshal(v) }
	require.Contains(t, Problems(root(t, "made.up 2\n", ok()), map[string]Form{"made.up": broken})[0], "does not write form 1")

	missing := ok()
	delete(missing, "testdata/forms/made.up/1.json")
	require.Contains(t, Problems(root(t, "made.up 2\n", missing), map[string]Form{"made.up": made(2)})[0], "no sample of form 1")

	require.Contains(t, Problems(root(t, "made.up 3\n", ok()), map[string]Form{"made.up": made(3)})[0], "delete it")

	require.Contains(t, Problems(root(t, "made.up 2\n", ok()), map[string]Form{"made.up": {Number: 2}})[0], "needs Read and Write")
}

// A form that only holds more than the old one: the samples are of two things, and each is written back as itself.
func TestProblems_WiderForm(t *testing.T) {
	files := func(second string) map[string]string {
		return map[string]string{"testdata/forms/made.up/1.json": one, "testdata/forms/made.up/2.json": second}
	}
	const long = `{"v":2,"name":"another","note":"n"}`
	wider := made(2)
	require.NotEmpty(t, Problems(root(t, "made.up 2\n", files(long)), map[string]Form{"made.up": wider}))
	wider.Wider = true
	require.Empty(t, Problems(root(t, "made.up 2\n", files(long)), map[string]Form{"made.up": wider}))
	wider.Write = func(any, bool) ([]byte, error) { return []byte(long), nil }
	require.Contains(t, Problems(root(t, "made.up 2\n", files(long)), map[string]Form{"made.up": wider})[0], "does not write form 1")
}

func TestProblems_FileAndCodeAgree(t *testing.T) {
	require.Empty(t, Problems(root(t, "a 1\n", map[string]string{}), map[string]Form{"a": {Number: 1}}))
	require.Empty(t, Problems(root(t, "", map[string]string{}), nil))
	got := Problems(root(t, "a 2\nb 1\n", map[string]string{}), map[string]Form{"a": {Number: 1}, "c": {Number: 1}})
	require.Len(t, got, 3)
}
