package detect

// A telephone number has at most 15 digits (ITU-T E.164), and two more when it is written with 00.
const (
	longestPhone = 15
	longestZeros = 17
)

const phoneSeparators = " -./()"

func findPhone(text string) []Span {
	v := read(text)
	var out []Span
	for _, run := range runs(v, phoneSeparators) {
		// A date is never part of a number: "2025-01-15 10:30" holds none.
		last := 0
		for a := 0; a+2 < len(run); a++ {
			if isDate(v, run[a:a+3]) {
				out = phonesIn(v, run[last:a], out)
				last, a = a+3, a+2
			}
		}
		out = phonesIn(v, run[last:], out)
	}
	return out
}

func isDate(v *view, g []group) bool {
	sep := v.at(g[0].j)
	if (sep != '-' && sep != '.' && sep != '/') || v.at(g[1].j) != sep || g[1].i != g[0].j+1 || g[2].i != g[1].j+1 {
		return false
	}
	short := func(k int) bool { return g[k].n() == 1 || g[k].n() == 2 }
	return g[0].n() == 4 && short(1) && short(2) || short(0) && short(1) && g[2].n() == 4
}

func count(run []group) int {
	n := 0
	for _, g := range run {
		n += g.n()
	}
	return n
}

// phonesIn judges a run as one number. A run too long to be one holds several: every part of it that begins
// as a number does is taken, and what stays between the parts is judged again.
func phonesIn(v *view, run []group, out []Span) []Span {
	if len(run) == 0 {
		return out
	}
	if count(run) <= longestZeros {
		return phone(v, run, out)
	}
	taken := make([]bool, len(run))
	until := 0
	for a := range run {
		first := run[a]
		international := v.at(first.i-1) == '+' || v.r[first.i] == '0'
		national := a+2 < len(run) && first.n() == 3 && run[a+1].n() == 3 && run[a+2].n() == 4
		if !international && !national && first.n() < 9 {
			continue
		}
		end, n := 0, 0
		for b := a; b < len(run) && n+run[b].n() <= longestZeros; b++ {
			n += run[b].n()
			if len(phone(v, run[a:b+1], nil)) > 0 {
				end = b + 1
			}
		}
		if end > 0 {
			out = append(out, phoneSpan(v, run[a:end]))
			for k := max(a, until); k < end; k++ {
				taken[k] = true
			}
			until = max(until, end)
		}
	}
	last := 0
	for k := 0; k <= len(run); k++ {
		if k == len(run) || taken[k] {
			if part := run[last:k]; count(part) <= longestZeros && len(part) > 0 {
				out = phone(v, part, out)
			}
			last = k + 1
		}
	}
	return out
}

// phone adds the span of the run when it reads as a telephone number.
func phone(v *view, run []group, out []Span) []Span {
	n := count(run)
	first := run[0]
	plus := v.at(first.i-1) == '+' || first.i >= 2 && v.r[first.i-1] == '(' && v.r[first.i-2] == '+'
	zero := v.r[first.i] == '0'
	limit := longestPhone
	if zero && first.n() > 1 && v.r[first.i+1] == '0' {
		limit = longestZeros
	}
	sep := func(i int) rune { return v.at(run[i].j) }
	switch {
	case n < 7 || n > limit:
		return out
	case plus:
	case len(run) == 2 && sep(0) == '.' && run[1].i == first.j+1: // a decimal fraction
		return out
	case isDottedQuad(v, run):
		return out
	case n >= 9, zero && n >= 8:
	case n == 7 && len(run) == 2 && first.n() == 3:
	case n == 8 && len(run) == 2 && first.n() == 4:
	case n == 8 && len(run) == 4 && first.n() == 2 && run[1].n() == 2 && run[2].n() == 2:
	default:
		return out
	}
	return append(out, phoneSpan(v, run))
}

// phoneSpan takes in the plus sign and the bracket before the digits.
func phoneSpan(v *view, run []group) Span {
	i := run[0].i
	for i > 0 && run[0].i-i < 2 && (v.r[i-1] == '+' || v.r[i-1] == '(') {
		i--
	}
	return v.span(i, run[len(run)-1].j)
}

func isDottedQuad(v *view, run []group) bool {
	if len(run) != 4 {
		return false
	}
	for k, g := range run {
		if g.n() > 3 || k < 3 && (v.at(g.j) != '.' || run[k+1].i != g.j+1) {
			return false
		}
	}
	return true
}
