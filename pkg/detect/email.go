package detect

import (
	"strings"
	"unicode"
)

// The signs "/", "=" and "?" are allowed in an address but left out here: in a link they stand before it far
// more often than inside it.
const localSigns = ".!#$%&'*+-^_`{|}~"

// longestQuoted bounds the search for the opening quote of a quoted local part.
const longestQuoted = 64

func isNameRune(r rune) bool { return unicode.IsLetter(r) || unicode.IsMark(r) || isDigit(r) }

func findEmail(text string) []Span {
	v := read(text)
	var out []Span
	for at := range v.r {
		if v.r[at] != '@' {
			continue
		}
		start := at
		if v.at(at-1) == '"' {
			for i := at - 2; i >= 0 && i >= at-longestQuoted && v.r[i] != '\n'; i-- {
				if v.r[i] == '"' {
					start = i
					break
				}
			}
		} else {
			for start > 0 && (isNameRune(v.r[start-1]) || strings.ContainsRune(localSigns, v.r[start-1])) {
				start--
			}
			for start < at && v.r[start] == '.' {
				start++
			}
		}
		if start == at {
			continue
		}
		if end := domainEnd(v, at+1); end > 0 {
			out = append(out, v.span(start, end))
		}
	}
	return out
}

// domainEnd reads a domain of two labels or more that begins at i, and returns where it ends, or 0.
func domainEnd(v *view, i int) int {
	labels, end := 0, 0
	for {
		j, letters := i, 0
		for j < v.len() && (isNameRune(v.r[j]) || v.r[j] == '-' || v.r[j] == '_') {
			if unicode.IsLetter(v.r[j]) {
				letters++
			}
			j++
		}
		if j == i {
			return end
		}
		labels++
		// The last label of a domain has two characters or more and a letter, which keeps "pkg@1.2.3" out.
		if labels >= 2 && letters > 0 && j-i >= 2 {
			end = j
		}
		if v.at(j) != '.' {
			return end
		}
		i = j + 1
	}
}
