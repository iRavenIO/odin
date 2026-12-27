package detect

import (
	"net/netip"
	"strings"
	"unicode"
)

// longestIPv6 is the length of the longest written IPv6 address.
const longestIPv6 = 45

func findIPAddress(text string) []Span {
	v := read(text)
	return append(findIPv4(v), findIPv6(v)...)
}

// findIPv4 takes four numbers up to 255 parted by dots. A version such as 1.2.3.4 has the same form and is
// taken too; a row of five numbers or more is not an address.
func findIPv4(v *view) []Span {
	var out []Span
	for _, run := range runs(v, ".") {
		// A run is split where two dots stand together.
		last := 0
		for k := 1; k <= len(run); k++ {
			if k < len(run) && run[k].i == run[k-1].j+1 {
				continue
			}
			if part := run[last:k]; isDottedQuad(v, part) && inByte(v, part) {
				out = append(out, v.span(part[0].i, part[3].j))
			}
			last = k
		}
	}
	return out
}

func inByte(v *view, run []group) bool {
	for _, g := range run {
		n := 0
		for _, r := range v.r[g.i:g.j] {
			n = n*10 + int(r-'0')
		}
		if n > 255 {
			return false
		}
	}
	return true
}

func isAddressRune(r rune) bool {
	return isDigit(r) || r >= 'a' && r <= 'f' || r >= 'A' && r <= 'F' || r == ':' || r == '.'
}

func findIPv6(v *view) []Span {
	var out []Span
	for i := 0; i < v.len(); {
		if !isAddressRune(v.r[i]) {
			i++
			continue
		}
		end := i + 1
		for end < v.len() && isAddressRune(v.r[end]) {
			end++
		}
		if s, ok := ipv6(v, i, end); ok {
			out = append(out, s)
		}
		i = end
	}
	return out
}

func ipv6(v *view, i, j int) (Span, bool) {
	// A sentence's dot and the colon of a label are not part of the address; "::" is.
	for i < j && (v.r[i] == '.' || v.r[i] == ':' && v.at(i+1) != ':') {
		i++
	}
	for i < j && (v.r[j-1] == '.' || v.r[j-1] == ':' && (j-2 < i || v.r[j-2] != ':')) {
		j--
	}
	if j-i < 3 || j-i > longestIPv6 {
		return Span{}, false
	}
	s := string(v.r[i:j])
	if a, err := netip.ParseAddr(s); err != nil || !a.Is6() {
		return Span{}, false
	}
	// "std::cout" holds the address-like "d::c": glued to a word, an address needs a digit.
	glued := unicode.IsLetter(v.at(i-1)) || unicode.IsLetter(v.at(j))
	if glued && !strings.ContainsAny(s, "0123456789") {
		return Span{}, false
	}
	// A zone, as in fe80::1%eth0.
	if v.at(j) == '%' {
		k := j + 1
		for k < v.len() && (isASCIILetter(v.r[k]) || isDigit(v.r[k])) {
			k++
		}
		if k > j+1 {
			j = k
		}
	}
	return v.span(i, j), true
}
