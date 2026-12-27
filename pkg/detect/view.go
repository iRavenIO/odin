package detect

import (
	"unicode"
	"unicode/utf8"
)

// view is the text as the built-in detectors read it: one folded rune for each written character, with the
// bytes of the text it came from.
type view struct {
	r          []rune
	start, end []int
}

func (v *view) len() int { return len(v.r) }

// at is the rune at i, or zero outside the text.
func (v *view) at(i int) rune {
	if i < 0 || i >= len(v.r) {
		return 0
	}
	return v.r[i]
}

// span is the bytes under the runes i to j, j not included.
func (v *view) span(i, j int) Span { return Span{v.start[i], v.end[j-1]} }

func read(text string) *view {
	n := utf8.RuneCountInString(text)
	v := &view{r: make([]rune, 0, n), start: make([]int, 0, n), end: make([]int, 0, n)}
	for i := 0; i < len(text); {
		r, size := next(text, i)
		if r = fold(r); r >= 0 {
			v.r = append(v.r, r)
			v.start = append(v.start, i)
			v.end = append(v.end, i+size)
		}
		i += size
	}
	return v
}

// next reads the character written at i and the number of bytes it takes. A JSON escape counts as the one
// character it stands for, also when the JSON was itself put in JSON and has more backslashes.
func next(text string, i int) (rune, int) {
	switch text[i] {
	case '\\':
		j := i
		for j < len(text) && text[j] == '\\' {
			j++
		}
		if j < len(text) {
			// \b and \f are left alone: they are rare in JSON, and "domain\bob" is not.
			switch text[j] {
			case 'n', 'r':
				return '\n', j + 1 - i
			case 't':
				return '\t', j + 1 - i
			case '"', '/':
				return rune(text[j]), j + 1 - i
			case 'u':
				if r, ok := hex(text, j+1, 4); ok {
					end := j + 5
					if r >= 0xD800 && r < 0xDC00 && end+1 < len(text) && text[end] == '\\' && text[end+1] == 'u' {
						if low, ok := hex(text, end+2, 4); ok && low >= 0xDC00 && low < 0xE000 {
							return 0x10000 + (r-0xD800)<<10 + (low - 0xDC00), end + 6 - i
						}
					}
					return r, end - i
				}
			}
		}
		// A long row of backslashes is taken whole, so that it is read once.
		return '\\', j - i
	case '%':
		// Only punctuation and the space are decoded, so that "100%4111..." keeps its digits.
		if r, ok := hex(text, i+1, 2); ok && r >= ' ' && r < 0x7f && !unicode.IsLetter(r) && !unicode.IsDigit(r) {
			return r, 3
		}
		return '%', 1
	}
	return utf8.DecodeRuneInString(text[i:])
}

func hex(text string, i, n int) (rune, bool) {
	if i+n > len(text) {
		return 0, false
	}
	var r rune
	for _, c := range []byte(text[i : i+n]) {
		switch {
		case c >= '0' && c <= '9':
			r = r<<4 | rune(c-'0')
		case c >= 'a' && c <= 'f':
			r = r<<4 | rune(c-'a'+10)
		case c >= 'A' && c <= 'F':
			r = r<<4 | rune(c-'A'+10)
		default:
			return 0, false
		}
	}
	return r, true
}

// fold gives one form to what reads the same, and -1 for a character that is not seen.
func fold(r rune) rune {
	switch {
	case r >= 0xFF01 && r <= 0xFF5E: // full width
		return r - 0xFEE0
	case r == '\n' || r == '\r' || r == 0x2028 || r == 0x2029:
		return '\n'
	case r < utf8.RuneSelf:
		if r == '\t' || r == '\v' || r == '\f' {
			return ' '
		}
		return r
	case unicode.Is(unicode.Cf, r): // zero width, direction marks, soft hyphen
		return -1
	case unicode.IsSpace(r):
		return ' '
	case unicode.Is(unicode.Pd, r) || r == 0x2212:
		return '-'
	case unicode.IsDigit(r):
		for _, t := range unicode.Nd.R16 {
			if r >= rune(t.Lo) && r <= rune(t.Hi) {
				return '0' + (r-rune(t.Lo))%10
			}
		}
		for _, t := range unicode.Nd.R32 {
			if r >= rune(t.Lo) && r <= rune(t.Hi) {
				return '0' + (r-rune(t.Lo))%10
			}
		}
	}
	return r
}

func isDigit(r rune) bool { return r >= '0' && r <= '9' }

func isASCIILetter(r rune) bool { return r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' }
