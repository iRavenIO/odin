package detect

import "unicode"

// The words are matched with the method of Aho and Corasick: one pass over the text, however many words.
type node struct {
	next map[rune]int
	fail int
	// length is that of the word which ends here, and shorter the next node on the way of failures where
	// one ends.
	length, shorter int
}

// caseless gives every letter that differs only in case the same rune.
func caseless(r rune) rune {
	low := r
	for f := unicode.SimpleFold(r); f != r; f = unicode.SimpleFold(f) {
		low = min(low, f)
	}
	return low
}

// phrase folds a word or a text for matching: case is dropped and a row of white space is one space.
func phrase(v *view) *view {
	out := &view{r: v.r[:0], start: v.start[:0], end: v.end[:0]}
	for i, r := range v.r {
		start, end := v.start[i], v.end[i]
		if r == ' ' || r == '\n' {
			if n := out.len(); n > 0 && out.r[n-1] == ' ' {
				out.end[n-1] = end
				continue
			}
			r = ' '
		}
		out.r = append(out.r, caseless(r))
		out.start = append(out.start, start)
		out.end = append(out.end, end)
	}
	return out
}

// isWordRune says which characters make a word go on. Scripts written without spaces are left out: there a
// word is found wherever it stands.
func isWordRune(r rune) bool {
	if unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Thai, unicode.Lao, unicode.Khmer, unicode.Myanmar) {
		return false
	}
	return unicode.IsLetter(r) || unicode.IsMark(r) || unicode.IsDigit(r) || r == '_'
}

func compileWords(words [][]rune) func(string) []Span {
	nodes := []node{{next: map[rune]int{}}}
	for _, w := range words {
		at := 0
		for _, r := range w {
			to, ok := nodes[at].next[r]
			if !ok {
				to = len(nodes)
				nodes = append(nodes, node{next: map[rune]int{}})
				nodes[at].next[r] = to
			}
			at = to
		}
		nodes[at].length = len(w)
	}
	step := func(at int, r rune) int {
		for {
			if to, ok := nodes[at].next[r]; ok {
				return to
			}
			if at == 0 {
				return 0
			}
			at = nodes[at].fail
		}
	}
	queue := []int{0}
	for k := 0; k < len(queue); k++ {
		at := queue[k]
		for r, to := range nodes[at].next {
			if at != 0 {
				f := step(nodes[at].fail, r)
				nodes[to].fail = f
				if nodes[f].length > 0 {
					nodes[to].shorter = f
				} else {
					nodes[to].shorter = nodes[f].shorter
				}
			}
			queue = append(queue, to)
		}
	}
	return func(text string) []Span {
		v := phrase(read(text))
		var out []Span
		at := 0
		for j, r := range v.r {
			at = step(at, r)
			// The longest word that stands whole here covers every shorter one.
			for m := at; m != 0; m = nodes[m].shorter {
				n := nodes[m].length
				if n == 0 {
					continue
				}
				i := j + 1 - n
				if isWordRune(v.r[i]) && isWordRune(v.at(i-1)) || isWordRune(v.r[j]) && isWordRune(v.at(j+1)) {
					continue
				}
				out = append(out, v.span(i, j+1))
				break
			}
		}
		return out
	}
}
