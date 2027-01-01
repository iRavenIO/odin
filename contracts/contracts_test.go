package contracts

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/stretchr/testify/require"
)

var record = flag.Bool("record", false, "add the files of a new version to digests.txt")

// It runs in "make check": one changed letter in a published version fails it.
func TestPublished_NeverChanges(t *testing.T) {
	if *record {
		published, err := Published()
		require.NoError(t, err)
		have, err := Digests()
		require.NoError(t, err)
		list, err := os.OpenFile("digests.txt", os.O_APPEND|os.O_WRONLY, 0o644)
		require.NoError(t, err)
		for _, file := range slices.Sorted(func(yield func(string) bool) {
			for file := range have {
				if _, listed := published[file]; !listed && !yield(file) {
					return
				}
			}
		}) {
			_, err := fmt.Fprintf(list, "%s  %s\n", have[file], file)
			require.NoError(t, err)
		}
		require.NoError(t, list.Close())
		t.Skip("recorded; run the test again without -record")
	}
	require.NoError(t, Verify())
}

// The files on disk are the files in the module, so a file that the embedding leaves out cannot hide.
func TestDigests_AreOfTheFilesOnDisk(t *testing.T) {
	have, err := Digests()
	require.NoError(t, err)
	n := 0
	for _, name := range Names() {
		require.NoError(t, fsWalk(name, func(file string) {
			n++
			require.Contains(t, have, file)
		}))
	}
	require.Len(t, have, n)
}

func fsWalk(dir string, each func(file string)) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		file := dir + "/" + e.Name()
		if !e.IsDir() {
			each(file)
		} else if err := fsWalk(file, each); err != nil {
			return err
		}
	}
	return nil
}

func TestVerify_OneChangedLetterFails(t *testing.T) {
	published, err := Published()
	require.NoError(t, err)
	require.NotEmpty(t, published)
	const file = "event-envelope/v1/schema.json"
	require.Contains(t, published, file)
	for name, digest := range published {
		require.Len(t, digest, 64, name)
		require.Equal(t, strings.ToLower(digest), digest, name)
	}

	changed := sha256.Sum256(append(bytes.Clone(Schema("event-envelope", 1)), ' '))
	have := maps.Clone(published)
	have[file] = hex.EncodeToString(changed[:])
	require.Equal(t, []string{file + " is published and was changed"}, differ(published, have))

	have = maps.Clone(published)
	delete(have, file)
	require.Equal(t, []string{file + " is published and missing"}, differ(published, have))

	have = maps.Clone(published)
	have["event-envelope/v1/pass/new.json"] = have[file]
	require.Equal(t, []string{"event-envelope/v1/pass/new.json is not in digests.txt"}, differ(published, have))
	require.Empty(t, differ(published, maps.Clone(published)))
}

func compiled(t *testing.T, name string, version int) *jsonschema.Schema {
	t.Helper()
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(Schema(name, version)))
	require.NoError(t, err, "%s v%d", name, version)
	c := jsonschema.NewCompiler()
	require.NoError(t, c.AddResource("schema.json", doc))
	s, err := c.Compile("schema.json")
	require.NoError(t, err, "%s v%d", name, version)
	return s
}

func TestEveryVersion_ItsExamplesPassAndFail(t *testing.T) {
	require.Equal(t, []string{"event-envelope"}, Names())
	for _, name := range Names() {
		versions := Versions(name)
		require.NotEmpty(t, versions, name)
		for _, version := range versions {
			schema := compiled(t, name, version)
			pass, fail := Pass(name, version), Fail(name, version)
			require.NotEmpty(t, pass, "%s v%d", name, version)
			require.NotEmpty(t, fail, "%s v%d", name, version)
			for _, e := range pass {
				v, err := jsonschema.UnmarshalJSON(bytes.NewReader(e.JSON))
				require.NoError(t, err, e.Name)
				require.NoError(t, schema.Validate(v), "%s v%d: %s", name, version, e.Name)
				require.Empty(t, e.Reason)
			}
			reasons := map[string]string{}
			for _, e := range fail {
				require.NotEmpty(t, e.Reason, "%s v%d: %s gives no reason", name, version, e.Name)
				require.Empty(t, reasons[e.Reason], "%s and %s give the same reason", e.Name, reasons[e.Reason])
				reasons[e.Reason] = e.Name
				v, err := jsonschema.UnmarshalJSON(bytes.NewReader(e.JSON))
				require.NoError(t, err, e.Name)
				require.Error(t, schema.Validate(v), "%s v%d: %s fits although it must not: %s", name, version, e.Name, e.Reason)
			}
			page, err := files.ReadFile(folder(name, version) + "/README.md")
			require.NoError(t, err)
			var form struct {
				Properties map[string]json.RawMessage `json:"properties"`
			}
			require.NoError(t, json.Unmarshal(Schema(name, version), &form))
			for field := range form.Properties {
				require.Contains(t, string(page), "| `"+field+"` |", "%s v%d: the page does not explain %s", name, version, field)
			}
		}
	}
	require.Nil(t, Schema("event-envelope", 2))
	require.Empty(t, Pass("none", 1))
}

// No example holds an address or a secret.
func TestExamples_HoldNoAddress(t *testing.T) {
	for _, name := range Names() {
		for _, version := range Versions(name) {
			for _, e := range append(Pass(name, version), Fail(name, version)...) {
				for _, word := range []string{"http://", "https://", "@", "password", "secret", "Bearer "} {
					require.NotContains(t, string(e.JSON), word, "%s v%d: %s", name, version, e.Name)
				}
			}
		}
	}
}
