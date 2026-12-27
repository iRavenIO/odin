// Package formstest is the test of a product's forms.txt and of its readers of two
// forms. A product calls Check from one test.
//
// For every name whose number N is above 1 the product keeps testdata/forms/<name>/<N-1> and <N>, each as .json or
// .bin: a sample written by that form, both of the same thing. The present code must read both, and what it writes
// while the old form is still written must equal the sample of N-1. Samples of N-2 and older are deleted.
package formstest

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/iRavenIO/odin/pkg/version"
)

// Form is what the code says about one line of forms.txt.
type Form struct {
	// Number is the number the code writes, the constant of the code.
	Number int
	// Read reads a sample of either form as the program reads it. It is needed from number 2 on.
	Read func(sample []byte) (any, error)
	// Write writes a value that Read returned as the program writes it, old being what WriteOld says.
	Write func(value any, old bool) ([]byte, error)
	// Wider says that the new form holds only what the old one cannot hold, and that everything else is still written
	// in the old form. The two samples are then of two things, and each is read and written back as itself. The
	// product must have a test of its own that nothing of the new form is written while the release before may run.
	Wider bool
}

// Check fails the test for every difference between root/forms.txt, the code and the samples.
func Check(t *testing.T, root string, forms map[string]Form) {
	t.Helper()
	for _, p := range Problems(root, forms) {
		t.Error(p)
	}
}

// Problems is what Check reports, in the order of the names.
func Problems(root string, forms map[string]Form) []string {
	f, err := os.Open(filepath.Join(root, "forms.txt"))
	if err != nil {
		return []string{err.Error()}
	}
	defer func() { _ = f.Close() }()
	lines, err := version.ReadForms(f)
	if err != nil {
		return []string{err.Error()}
	}
	var names []string
	for name := range lines {
		names = append(names, name)
	}
	for name := range forms {
		if _, ok := lines[name]; !ok {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	var out []string
	for _, name := range names {
		number, listed := lines[name]
		form, known := forms[name]
		switch {
		case !listed:
			out = append(out, name+": the code has this form and forms.txt does not")
		case !known:
			out = append(out, name+": forms.txt names it and the test does not")
		case form.Number != number:
			out = append(out, fmt.Sprintf("%s: forms.txt says %d, the code says %d", name, number, form.Number))
		default:
			for _, p := range samples(filepath.Join(root, "testdata", "forms", name), number, form) {
				out = append(out, name+": "+p)
			}
		}
	}
	return out
}

func samples(dir string, number int, form Form) (out []string) {
	entries, err := os.ReadDir(dir)
	if err != nil && !os.IsNotExist(err) {
		return []string{err.Error()}
	}
	found := map[int]string{}
	for _, e := range entries {
		ext := filepath.Ext(e.Name())
		n, err := strconv.Atoi(strings.TrimSuffix(e.Name(), ext))
		if err != nil || (ext != ".json" && ext != ".bin") {
			continue
		}
		if n < number-1 || n > number {
			out = append(out, fmt.Sprintf("the sample %s is of a form this release does not read: delete it and the code that read it", e.Name()))
			continue
		}
		found[n] = filepath.Join(dir, e.Name())
	}
	if number < 2 {
		return out
	}
	if form.Read == nil || form.Write == nil {
		return append(out, "a number above 1 needs Read and Write")
	}
	values, raw := map[int]any{}, map[int][]byte{}
	for _, n := range []int{number - 1, number} {
		if found[n] == "" {
			out = append(out, fmt.Sprintf("no sample of form %d", n))
			continue
		}
		b, err := os.ReadFile(found[n])
		if err != nil {
			return append(out, err.Error())
		}
		v, err := form.Read(b)
		if err != nil {
			out = append(out, fmt.Sprintf("form %d is not read: %v", n, err))
			continue
		}
		values[n], raw[n] = v, b
	}
	if len(values) != 2 {
		return out
	}
	for _, w := range []struct {
		old  bool
		want int
	}{{true, number - 1}, {false, number}} {
		value := values[number]
		if form.Wider {
			value = values[w.want]
		}
		b, err := form.Write(value, w.old)
		if err != nil {
			out = append(out, err.Error())
		} else if !same(found[w.want], raw[w.want], b) {
			out = append(out, fmt.Sprintf("with WriteOld %t the code does not write form %d", w.old, w.want))
		}
	}
	return out
}

// same compares a sample with what was written: JSON after parsing, anything else byte for byte.
func same(name string, sample, written []byte) bool {
	if filepath.Ext(name) != ".json" {
		return bytes.Equal(sample, written)
	}
	var a, b any
	return json.Unmarshal(sample, &a) == nil && json.Unmarshal(written, &b) == nil && reflect.DeepEqual(a, b)
}
