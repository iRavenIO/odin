package migrate

import (
	"errors"
	"strings"
)

var errOpen = errors.New("a quote, a comment or a trigger is not closed")

// split cuts an SQLite file into its statements at each semicolon that ends one. It knows quotes, comments and
// the body of a trigger, whose statements belong to it.
func split(text string) ([]string, error) {
	var out []string
	var b strings.Builder
	var words []string // the words of the present statement, in upper case
	depth := 0         // open BEGIN and CASE of a trigger
	trigger := func() bool {
		for i, w := range words {
			if w == "TRIGGER" {
				return i > 0 && words[0] == "CREATE"
			}
			if i > 2 {
				break
			}
		}
		return false
	}
	for i := 0; i < len(text); {
		c := text[i]
		switch {
		case strings.HasPrefix(text[i:], "--"):
			end := strings.IndexByte(text[i:], '\n')
			if end < 0 {
				end = len(text) - i
			}
			i += end
		case strings.HasPrefix(text[i:], "/*"):
			end := strings.Index(text[i+2:], "*/")
			if end < 0 {
				return nil, errOpen
			}
			i += end + 4
			b.WriteByte(' ')
		case c == '\'' || c == '"' || c == '`' || c == '[':
			q := c
			if c == '[' {
				q = ']'
			}
			// A doubled quote inside is two quoted parts side by side, which copies the same.
			end := strings.IndexByte(text[i+1:], q)
			if end < 0 {
				return nil, errOpen
			}
			b.WriteString(text[i : i+end+2])
			i += end + 2
		case letter(c):
			j := i
			for j < len(text) && (letter(text[j]) || text[j] >= '0' && text[j] <= '9') {
				j++
			}
			w := strings.ToUpper(text[i:j])
			words = append(words, w)
			if trigger() {
				switch w {
				case "BEGIN", "CASE":
					depth++
				case "END":
					depth--
				}
			}
			b.WriteString(text[i:j])
			i = j
		case c == ';' && depth <= 0:
			if s := strings.TrimSpace(b.String()); s != "" {
				out = append(out, s)
			}
			b.Reset()
			words, depth = nil, 0
			i++
		default:
			b.WriteByte(c)
			i++
		}
	}
	if depth > 0 {
		return nil, errOpen
	}
	if s := strings.TrimSpace(b.String()); s != "" {
		out = append(out, s)
	}
	return out, nil
}

func letter(c byte) bool { return c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' }
