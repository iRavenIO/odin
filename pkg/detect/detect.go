// Package detect finds personal data in a text, so that it can be masked before it is stored and a call can be
// guarded. It logs nothing, and no error of it holds a value it was given.
//
// The built-in detectors and words read the text as a person would: JSON escapes and percent-encoded
// punctuation are decoded, digits of every script count as digits, and invisible characters are passed over.
// Spans are always byte offsets in the text as it was given.
//
// A phone, for this package, is a row of 7 to 15 digits (17 after 00), parted at most by spaces and the signs
// - . / ( ), that is written in a common shape of a telephone number or has 9 digits or more. So other long
// numbers are found too: a Unix time in seconds or milliseconds written as a bare number, also inside JSON,
// an order number, a row of small numbers. An owner who masks phone accepts that.
//
// Every built-in detector and words read the text in time linear to it, with no regular expression. regex has
// a budget of work, see Search.
package detect

import (
	"cmp"
	"slices"
	"strings"
)

// The names of the detectors. A mask writes the name between square brackets.
const (
	Email     = "email"
	Phone     = "phone"
	Card      = "card"
	IBAN      = "iban"
	IPAddress = "ip_address"
	Words     = "words"
	Regex     = "regex"
	MaxChars  = "max_chars"
)

var names = []string{Email, Phone, Card, IBAN, IPAddress, Words, Regex, MaxChars}

// Span is one find: the bytes text[Start:End].
type Span struct{ Start, End int }

// Detector is one detector with its settings, made by New. The zero value finds nothing.
type Detector struct {
	name string
	find func(text string) []Span
	// bounded stands in place of find where the work has a budget, and tells when it was used up.
	bounded func(text string) ([]Span, bool)
}

// Name is the name the detector was made with.
func (d Detector) Name() string { return d.name }

// Find returns the finds in the text: sorted, not overlapping, not empty, on rune boundaries.
func Find(text string, d Detector) []Span {
	spans, _ := Search(text, d)
	return spans
}

// Search is Find, and tells whether the budget of a pattern was used up, so that a service can count it. The
// finds then take in all of the text that the pattern did not get to. Only regex has a budget.
func Search(text string, d Detector) (spans []Span, overBudget bool) {
	switch {
	case text == "":
		return nil, false
	case d.bounded != nil:
		spans, overBudget = d.bounded(text)
	case d.find != nil:
		spans = d.find(text)
	}
	spans = merge(spans)
	if len(spans) == 0 {
		return nil, overBudget
	}
	return keepPlaceholders(text, spans), overBudget
}

// Mask replaces every find by [<detector>]. The detectors run in the order given, each on what the ones before
// it left.
func Mask(text string, ds []Detector) string {
	masked, _ := MaskCounted(text, ds)
	return masked
}

// MaskCounted is Mask, and gives the number of detectors whose budget was used up.
func MaskCounted(text string, ds []Detector) (masked string, overBudget int) {
	for _, d := range ds {
		spans, spent := Search(text, d)
		if spent {
			overBudget++
		}
		if len(spans) == 0 {
			continue
		}
		var b strings.Builder
		b.Grow(len(text))
		last := 0
		for _, s := range spans {
			b.WriteString(text[last:s.Start])
			b.WriteByte('[')
			b.WriteString(d.name)
			b.WriteByte(']')
			last = s.End
		}
		b.WriteString(text[last:])
		text = b.String()
	}
	return text, overBudget
}

// merge sorts the spans, drops the empty ones and joins those that overlap.
func merge(spans []Span) []Span {
	slices.SortFunc(spans, func(a, b Span) int { return cmp.Compare(a.Start, b.Start) })
	out := spans[:0]
	for _, s := range spans {
		switch {
		case s.End <= s.Start:
		case len(out) > 0 && s.Start < out[len(out)-1].End:
			out[len(out)-1].End = max(out[len(out)-1].End, s.End)
		default:
			out = append(out, s)
		}
	}
	return out
}

// keepPlaceholders sees that no find takes a part of a placeholder: a find inside one is dropped, and a find
// that reaches into one is widened to the whole of it, so that nothing of the find stays behind.
func keepPlaceholders(text string, spans []Span) []Span {
	var marks []Span
	for i := 0; i < len(text); i++ {
		if text[i] != '[' {
			continue
		}
		for _, n := range names {
			end := i + len(n) + 2
			if end <= len(text) && text[end-1] == ']' && text[i+1:end-1] == n {
				marks = append(marks, Span{i, end})
				break
			}
		}
	}
	if len(marks) == 0 {
		return spans
	}
	out := spans[:0]
	m := 0
	for _, s := range spans {
		for m < len(marks) && marks[m].End <= s.Start {
			m++
		}
		if m < len(marks) && marks[m].Start <= s.Start && s.End <= marks[m].End {
			if s != marks[m] {
				continue
			}
		}
		if m < len(marks) && marks[m].Start < s.Start {
			s.Start = marks[m].Start
		}
		for k := m; k < len(marks) && marks[k].Start < s.End; k++ {
			s.End = max(s.End, marks[k].End)
		}
		out = append(out, s)
	}
	return merge(out)
}

// maxChars finds what stands past the first n characters. It never cuts a placeholder in two.
func maxChars(n int) func(string) []Span {
	return func(text string) []Span {
		count := 0
		for i := range text {
			if count == n {
				for _, name := range names {
					// A placeholder that begins before the cut and ends after it goes with the rest.
					for back := 1; back <= len(name)+1 && back <= i; back++ {
						if strings.HasPrefix(text[i-back:], "["+name+"]") {
							return []Span{{i - back, len(text)}}
						}
					}
				}
				return []Span{{i, len(text)}}
			}
			count++
		}
		return nil
	}
}
