package detect

import (
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/stretchr/testify/require"
)

// standard is what regexp itself finds, without the empty matches.
func standard(p pattern, text string) []Span {
	var out []Span
	for _, m := range p.first.FindAllStringIndex(text, -1) {
		if m[1] > m[0] {
			out = append(out, Span{m[0], m[1]})
		}
	}
	return out
}

func TestRegex_EqualsFindAll(t *testing.T) {
	patterns := []string{
		`^a`, `a$`, `\Aa`, `a\z`, `\bword\b`, `\Bord`, `(?m)^x`, `(?m)x$`, `(?i)abc`, `((a)(b+))+`, `a|ab|b`,
		`ab|a`, `a`, `aa`, `é+`, `.`, `(?s).b`, `\x{fffd}`, `[^a]`, `a*?b`, `\b`, `a|\b`, `\b|a`, `$|a`,
		`(?U)a+`, `\Qa.b`, `\Qa\E+`, `(?m)^|b`, `a(?i)b`, `x+y|x`,
	}
	texts := []string{
		"", "a", "aaaa", "ba ab", "word sword words word", "x\nx x\nx", "ABC abc aBc", "ababbab",
		"ééaé€a", "a\xffb\xc3a\x80\x80b", "\xe2\x82a", "a.b a.b.b", "aXb\n\nb", "xxxyxx",
	}
	for _, s := range patterns {
		p, err := compilePattern(s)
		require.NoError(t, err, s)
		for _, text := range texts {
			c := &counted{text: text, limit: 1 << 30}
			require.Equal(t, standard(p, text), p.all(c, nil), "%q on %q", s, text)
		}
	}
}

// pieces turns bytes into a pattern or a text made of a few parts.
func pieces(raw []byte, parts []string) string {
	var b strings.Builder
	for _, c := range raw {
		b.WriteString(parts[int(c)%len(parts)])
	}
	return b.String()
}

func FuzzRegex_EqualsFindAll(f *testing.F) {
	inPattern := []string{
		"a", "b", "é", " ", "\n", ".", "*", "+", "?", "|", "(", ")", "^", "$", `\b`, `\B`, `\A`, `\z`,
		"(?m)", "(?i)", "(?s)", "(?U)", `\Q`, `\E`, "[^a]", "{2}",
	}
	inText := []string{"a", "b", "A", "é", " ", "\n", "_", "\xff", "\xc3", "\xa9", "."}
	f.Add([]byte{0, 7, 9, 0}, []byte{0, 0, 1, 4, 0})
	f.Add([]byte{14, 0, 14}, []byte{0, 4, 0, 9, 0})
	f.Add([]byte{18, 12, 9, 1}, []byte{1, 5, 1, 8, 9})
	f.Fuzz(func(t *testing.T, rawPattern, rawText []byte) {
		if len(rawPattern) > 40 || len(rawText) > 200 {
			return
		}
		s, text := pieces(rawPattern, inPattern), pieces(rawText, inText)
		p, err := compilePattern(s)
		if err != nil {
			return
		}
		c := &counted{text: text, limit: 1 << 30}
		require.Equal(t, standard(p, text), p.all(c, nil), "%q on %q", s, text)
	})
}

// A pattern that compiles alone must compile in the form used after the first match.
func TestRegex_LongestPatternsCompile(t *testing.T) {
	for _, s := range []string{strings.Repeat("a", 500), strings.Repeat("(", 250) + strings.Repeat(")", 250), `\Q` + strings.Repeat(")", 498)} {
		_, err := compilePattern(s)
		require.NoError(t, err)
	}
}

func TestRegex_Budget(t *testing.T) {
	p, err := compilePattern(`x+y|x`)
	require.NoError(t, err)
	d := build(t, Regex, `{"patterns":["x+y|x"]}`)
	for _, kb := range []int{4, 64, 256} {
		t.Run(fmt.Sprintf("%dKB", kb), func(t *testing.T) {
			text := strings.Repeat("x", kb<<10)
			limit := budgetPerRune*utf8.RuneCountInString(text) + budgetFloor
			c := &counted{text: text, limit: limit}
			p.all(c, nil)
			require.True(t, c.spent)
			require.LessOrEqual(t, c.read, limit)

			spans, over := Search(text, d)
			require.True(t, over)
			end := 0
			for _, s := range spans {
				require.Equal(t, end, s.Start, "a part of the text is left out")
				end = s.End
			}
			require.Equal(t, len(text), end)
			masked, n := MaskCounted(text, []Detector{d})
			require.Equal(t, 1, n)
			require.NotContains(t, strings.ReplaceAll(masked, "[regex]", ""), "x")
		})
	}
}

func TestRegex_OrdinaryPatternKeepsInBudget(t *testing.T) {
	d := build(t, Regex, `{"patterns":["EMP-[0-9]{4}","a"]}`)
	for _, unit := range []string{"EMP-0042 ", "a", "nothing here "} {
		_, over := Search(strings.Repeat(unit, (256<<10)/len(unit)), d)
		require.False(t, over, unit)
	}
}

func BenchmarkRegex(b *testing.B) {
	cases := []struct{ name, config, unit string }{
		{"hostile", `{"patterns":["x+y|x"]}`, "x"},
		{"ordinary", `{"patterns":["EMP-[0-9]{4}"]}`, "call EMP-0042 about the order. "},
	}
	for _, size := range []int{256 << 10, 4 << 20} {
		for _, c := range cases {
			d, text := build(b, Regex, c.config), strings.Repeat(c.unit, size/len(c.unit))
			b.Run(fmt.Sprintf("%s/%dKB", c.name, size>>10), func(b *testing.B) {
				b.SetBytes(int64(len(text)))
				for b.Loop() {
					Find(text, d)
				}
			})
		}
	}
}
