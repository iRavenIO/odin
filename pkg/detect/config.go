package detect

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"
)

// The bounds of a detector's settings. Those of patterns bound their work; the others keep a setting
// from filling the memory.
const (
	mostWords      = 1000
	longestWord    = 500
	mostPatterns   = 20
	longestPattern = 500
	largestMax     = 100_000_000
)

// New makes a detector from its name and its settings in JSON:
//
//	email, phone, card, iban, ip_address   none: empty, null or {}
//	words                                  {"words": ["..."]}
//	regex                                  {"patterns": ["..."]}
//	max_chars                              {"max": 4000}
//
// An error names the field at fault and never holds what was given.
func New(name string, config []byte) (Detector, error) {
	if !slices.Contains(names, name) {
		return Detector{}, errors.New("detect: name: unknown detector")
	}
	var fields map[string]json.RawMessage
	if len(bytes.TrimSpace(config)) > 0 {
		if err := json.Unmarshal(config, &fields); err != nil {
			return Detector{}, errors.New("detect: config: not a JSON object")
		}
	}
	allowed := map[string]string{Words: "words", Regex: "patterns", MaxChars: "max"}[name]
	for key := range fields {
		if key != allowed || allowed == "" {
			// The key is cut short: it is the caller's and may be anything.
			return Detector{}, fmt.Errorf("detect: config: unknown field %.32q", key)
		}
	}
	d := Detector{name: name}
	var err error
	switch name {
	case Email:
		d.find = findEmail
	case Phone:
		d.find = findPhone
	case Card:
		d.find = findCard
	case IBAN:
		d.find = findIBAN
	case IPAddress:
		d.find = findIPAddress
	case Words:
		d.find, err = newWords(fields[allowed])
	case Regex:
		d.bounded, err = newRegex(fields[allowed])
	case MaxChars:
		var n int
		if json.Unmarshal(fields[allowed], &n) != nil || n < 1 || n > largestMax {
			err = fmt.Errorf("detect: max: a whole number from 1 to %d", largestMax)
		}
		d.find = maxChars(n)
	}
	if err != nil {
		return Detector{}, err
	}
	return d, nil
}

func list(raw json.RawMessage, field string, most, longest int) ([]string, error) {
	var items []string
	if json.Unmarshal(raw, &items) != nil || len(items) < 1 || len(items) > most {
		return nil, fmt.Errorf("detect: %s: a list of 1 to %d texts", field, most)
	}
	for i, s := range items {
		if s == "" || utf8.RuneCountInString(s) > longest {
			return nil, fmt.Errorf("detect: %s[%d]: 1 to %d characters", field, i, longest)
		}
	}
	return items, nil
}

func newWords(raw json.RawMessage) (func(string) []Span, error) {
	items, err := list(raw, "words", mostWords, longestWord)
	if err != nil {
		return nil, err
	}
	words := make([][]rune, len(items))
	for i, s := range items {
		// The word is read as written, without the decoding of escapes that a text gets.
		v := &view{}
		for _, r := range strings.TrimSpace(s) {
			if r = fold(r); r >= 0 {
				v.r, v.start, v.end = append(v.r, r), append(v.start, 0), append(v.end, 0)
			}
		}
		if words[i] = []rune(strings.TrimSpace(string(phrase(v).r))); len(words[i]) == 0 {
			return nil, fmt.Errorf("detect: words[%d]: an empty word", i)
		}
	}
	return compileWords(words), nil
}

func newRegex(raw json.RawMessage) (func(string) ([]Span, bool), error) {
	items, err := list(raw, "patterns", mostPatterns, longestPattern)
	if err != nil {
		return nil, err
	}
	var patterns []pattern
	for i, s := range items {
		p, err := compilePattern(s)
		if err != nil {
			// The compiler's own message holds the pattern, so it is not passed on.
			return nil, fmt.Errorf("detect: patterns[%d]: does not compile", i)
		}
		// A pattern that matches the empty text finds nothing.
		if !p.first.MatchString("") {
			patterns = append(patterns, p)
		}
	}
	// The patterns are the owner's and are run on the text as it is written.
	return func(text string) ([]Span, bool) { return searchPatterns(patterns, text) }, nil
}
