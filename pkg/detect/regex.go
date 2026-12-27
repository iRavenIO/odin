package detect

import (
	"io"
	"regexp"
	"unicode/utf8"
)

// The owner's patterns run in time linear to the text for one search, but the search for all matches starts
// again after each one, and a pattern such as "x+y|x" reads to the end of the text every time. So the work is
// bounded, not the text: every pattern may read budgetPerRune characters for each one of the text, and
// budgetFloor more. When that is used up, all that is left of the text is one find, so that nothing private
// gets through and a guard that refuses does refuse.
const (
	budgetPerRune = 16
	budgetFloor   = 4096
)

// pattern is one of the owner's, compiled twice.
type pattern struct {
	// first searches from the start of the text. later searches from a position inside it: it takes the
	// character before that position first, so that ^, \b and (?m) see it, and its group is the match.
	first, later *regexp.Regexp
}

func compilePattern(s string) (pattern, error) {
	first, err := regexp.Compile(s)
	if err != nil {
		return pattern{}, err
	}
	wrap := func(body string) (*regexp.Regexp, error) {
		return regexp.Compile(`\A(?s:.)(?s:.*?)(` + body + `)`)
	}
	// A \Q without its \E would take in the closing bracket. With no \Q open, a \E does not compile.
	later, err := wrap(s + `\E`)
	if err != nil {
		later, err = wrap(s)
	}
	return pattern{first, later}, err
}

// counted hands out the characters of a text until the budget is used up.
type counted struct {
	text        string
	at          int
	read, limit int
	spent       bool
}

func (c *counted) ReadRune() (rune, int, error) {
	if c.at >= len(c.text) {
		return 0, 0, io.EOF
	}
	if c.read >= c.limit {
		c.spent = true
		return 0, 0, io.EOF
	}
	r, size := utf8.DecodeRuneInString(c.text[c.at:])
	c.at += size
	c.read++
	return r, size, nil
}

// all appends what FindAllStringIndex would give, without the empty matches, as long as the budget of c lasts.
func (p pattern) all(c *counted, out []Span) []Span {
	for pos := 0; pos < len(c.text); {
		from, re, group := 0, p.first, 0
		if pos > 0 {
			_, width := utf8.DecodeLastRuneInString(c.text[:pos])
			from, re, group = pos-width, p.later, 2
		}
		c.at = from
		m := re.FindReaderSubmatchIndex(c)
		if c.spent {
			// What the search gave saw a text cut short, so it does not count.
			return append(out, Span{pos, len(c.text)})
		}
		if m == nil {
			break
		}
		start, end := from+m[group], from+m[group+1]
		if end > start {
			out = append(out, Span{start, end})
		}
		// The steps of regexp's own search for all matches.
		if end == pos {
			_, width := utf8.DecodeRuneInString(c.text[pos:])
			pos += width
		} else {
			pos = end
		}
	}
	return out
}

func searchPatterns(patterns []pattern, text string) ([]Span, bool) {
	limit := budgetPerRune*utf8.RuneCountInString(text) + budgetFloor
	var out []Span
	spent := false
	for _, p := range patterns {
		c := &counted{text: text, limit: limit}
		out = p.all(c, out)
		spent = spent || c.spent
	}
	return out, spent
}
