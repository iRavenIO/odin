// Package contracts reads the forms that products agree on, and their examples, from the module. A repository tests
// against the version that its pinned module holds.
package contracts

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"fmt"
	"io/fs"
	"path"
	"slices"
	"strconv"
	"strings"
)

//go:embed digests.txt all:*/v*
var files embed.FS

// Example is one example of a form. Reason is why it does not fit, for an example that must fail.
type Example struct {
	Name   string
	JSON   []byte
	Reason string
}

// Names are the contracts.
func Names() []string { return folders(".", "") }

// Versions are the versions of a contract, the oldest first.
func Versions(name string) []int {
	var out []int
	for _, folder := range folders(name, "v") {
		if n, err := strconv.Atoi(folder[1:]); err == nil && n > 0 && folder == "v"+strconv.Itoa(n) {
			out = append(out, n)
		}
	}
	slices.Sort(out)
	return out
}

func folders(in, prefix string) []string {
	var out []string
	entries, _ := fs.ReadDir(files, in)
	for _, e := range entries {
		if e.IsDir() && strings.HasPrefix(e.Name(), prefix) {
			out = append(out, e.Name())
		}
	}
	return out
}

func folder(name string, version int) string { return path.Join(name, "v"+strconv.Itoa(version)) }

// Schema is the JSON Schema of a version, or nil when there is no such version.
func Schema(name string, version int) []byte {
	b, _ := fs.ReadFile(files, path.Join(folder(name, version), "schema.json"))
	return b
}

// Pass are the examples that fit the form.
func Pass(name string, version int) []Example {
	return examples(path.Join(folder(name, version), "pass"), false)
}

// Fail are the examples that do not fit the form, each with its reason.
func Fail(name string, version int) []Example {
	return examples(path.Join(folder(name, version), "fail"), true)
}

func examples(in string, reasons bool) []Example {
	var out []Example
	entries, _ := fs.ReadDir(files, in)
	for _, e := range entries {
		base, isJSON := strings.CutSuffix(e.Name(), ".json")
		if e.IsDir() || !isJSON {
			continue
		}
		b, _ := fs.ReadFile(files, path.Join(in, e.Name()))
		example := Example{Name: base, JSON: b}
		if reasons {
			reason, _ := fs.ReadFile(files, path.Join(in, base+".reason"))
			example.Reason = strings.TrimSpace(string(reason))
		}
		out = append(out, example)
	}
	return out
}

// Published are the digests of the files of every published version, by their path in this folder.
func Published() (map[string]string, error) {
	list, err := fs.ReadFile(files, "digests.txt")
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	lines := bufio.NewScanner(bytes.NewReader(list))
	for lines.Scan() {
		line := lines.Text()
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		digest, file, found := strings.Cut(line, "  ")
		if _, twice := out[file]; !found || len(digest) != 2*sha256.Size || twice {
			return nil, fmt.Errorf("contracts: digests.txt has a line that is not a digest, two spaces and a path, once: %q", line)
		}
		out[file] = digest
	}
	return out, lines.Err()
}

// Digests are the digests of the files that are in the folders of the versions.
func Digests() (map[string]string, error) {
	out := map[string]string{}
	for _, name := range Names() {
		err := fs.WalkDir(files, name, func(file string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			b, err := fs.ReadFile(files, file)
			if err != nil {
				return err
			}
			sum := sha256.Sum256(b)
			out[file] = hex.EncodeToString(sum[:])
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}

// Verify says what differs between the files and the list of published digests: a changed file, a missing one, and
// one that the list does not name. Nil means that every published version is as it was published.
func Verify() error {
	published, err := Published()
	if err != nil {
		return err
	}
	have, err := Digests()
	if err != nil {
		return err
	}
	if wrong := differ(published, have); len(wrong) > 0 {
		return fmt.Errorf("contracts: a published version never changes: %s", strings.Join(wrong, "; "))
	}
	return nil
}

// differ names each file whose digest is not the published one, that is missing, or that the list does not name.
func differ(published, have map[string]string) []string {
	var wrong []string
	for file, digest := range published {
		switch got, there := have[file]; {
		case !there:
			wrong = append(wrong, file+" is published and missing")
		case got != digest:
			wrong = append(wrong, file+" is published and was changed")
		}
	}
	for file := range have {
		if _, listed := published[file]; !listed {
			wrong = append(wrong, file+" is not in digests.txt")
		}
	}
	slices.Sort(wrong)
	return wrong
}
