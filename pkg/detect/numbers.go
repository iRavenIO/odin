package detect

import "strings"

// longestGap is the most separators between two groups of one number, as in "12 - 34".
const longestGap = 3

// group is a row of digits in the view: the runes i to j.
type group struct{ i, j int }

func (g group) n() int { return g.j - g.i }

// runs gathers the groups of digits that stand together, parted only by the separators given.
func runs(v *view, separators string) [][]group {
	var out [][]group
	var run []group
	for i := 0; i < v.len(); {
		if !isDigit(v.r[i]) {
			i++
			continue
		}
		j := i + 1
		for j < v.len() && isDigit(v.r[j]) {
			j++
		}
		if len(run) > 0 && !gap(v, run[len(run)-1].j, i, separators) {
			out, run = append(out, run), nil
		}
		run = append(run, group{i, j})
		i = j
	}
	if len(run) > 0 {
		out = append(out, run)
	}
	return out
}

func gap(v *view, from, to int, separators string) bool {
	if to-from > longestGap {
		return false
	}
	for _, r := range v.r[from:to] {
		if !strings.ContainsRune(separators, r) {
			return false
		}
	}
	return true
}

// Card numbers have 12 to 19 digits.
const (
	shortestCard = 12
	longestCard  = 19
)

// findCard takes every row of whole groups that has the length of a card number and passes the Luhn sum. The
// first group has four digits or more, as printed cards do.
func findCard(text string) []Span {
	v := read(text)
	var out []Span
	digits := make([]byte, 0, longestCard)
	for _, run := range runs(v, " -._") {
		for a := range run {
			if run[a].n() < 4 || v.r[run[a].i] == '0' {
				continue
			}
			digits = digits[:0]
			end := 0
			for b := a; b < len(run) && len(digits)+run[b].n() <= longestCard; b++ {
				for _, r := range v.r[run[b].i:run[b].j] {
					digits = append(digits, byte(r))
				}
				if len(digits) >= shortestCard && luhn(digits) {
					end = run[b].j
				}
			}
			if end > 0 {
				out = append(out, v.span(run[a].i, end))
			}
		}
	}
	return out
}

// luhn doubles every second digit from the right and asks for a sum that ten divides.
func luhn(digits []byte) bool {
	sum := 0
	for i := range digits {
		d := int(digits[len(digits)-1-i] - '0')
		if i%2 == 1 {
			if d *= 2; d > 9 {
				d -= 9
			}
		}
		sum += d
	}
	return sum%10 == 0
}

// ibanLength is the length of an IBAN in each country of the registry.
var ibanLength = map[string]int{
	"AD": 24, "AE": 23, "AL": 28, "AT": 20, "AZ": 28, "BA": 20, "BE": 16, "BG": 22, "BH": 22, "BI": 27,
	"BR": 29, "BY": 28, "CH": 21, "CR": 22, "CY": 28, "CZ": 24, "DE": 22, "DJ": 27, "DK": 18, "DO": 28,
	"EE": 20, "EG": 29, "ES": 24, "FI": 18, "FK": 18, "FO": 18, "FR": 27, "GB": 22, "GE": 22, "GI": 23,
	"GL": 18, "GR": 27, "GT": 28, "HN": 28, "HR": 21, "HU": 28, "IE": 22, "IL": 23, "IQ": 23, "IS": 26,
	"IT": 27, "JO": 30, "KW": 30, "KZ": 20, "LB": 28, "LC": 32, "LI": 21, "LT": 20, "LU": 20, "LV": 21,
	"LY": 25, "MC": 27, "MD": 24, "ME": 22, "MK": 19, "MN": 20, "MR": 27, "MT": 31, "MU": 30, "NI": 28,
	"NL": 18, "NO": 15, "OM": 23, "PK": 24, "PL": 28, "PS": 29, "PT": 25, "QA": 29, "RO": 24, "RS": 22,
	"RU": 33, "SA": 24, "SC": 31, "SD": 18, "SE": 24, "SI": 19, "SK": 24, "SM": 27, "SO": 23, "ST": 25,
	"SV": 28, "TL": 23, "TN": 24, "TR": 26, "UA": 29, "VA": 22, "VG": 24, "XK": 20, "YE": 30,
}

func findIBAN(text string) []Span {
	v := read(text)
	var out []Span
	for i := 0; i+3 < v.len(); i++ {
		if !isASCIILetter(v.r[i]) || !isASCIILetter(v.r[i+1]) {
			continue
		}
		length, ok := ibanLength[strings.ToUpper(string(v.r[i:i+2]))]
		if !ok {
			continue
		}
		if end := ibanEnd(v, i, length); end > 0 {
			out = append(out, v.span(i, end))
		}
	}
	return out
}

// ibanEnd reads length letters and digits from i, with separators between them, and returns where they end
// when the check digits hold (ISO 7064, mod 97), else 0.
func ibanEnd(v *view, i, length int) int {
	var chars [34]rune
	n, apart := 0, 0
	j := i
	for ; j < v.len() && n < length; j++ {
		switch r := v.r[j]; {
		case isDigit(r) || isASCIILetter(r):
			if (n == 2 || n == 3) && !isDigit(r) {
				return 0
			}
			chars[n] = r
			n, apart = n+1, 0
		case strings.ContainsRune(" -._", r) && apart < longestGap:
			apart++
		default:
			return 0
		}
	}
	if n < length {
		return 0
	}
	rest := 0
	for k := range length {
		r := chars[(k+4)%length] // the first four go to the end
		switch {
		case isDigit(r):
			rest = (rest*10 + int(r-'0')) % 97
		default:
			rest = (rest*100 + int(r|0x20-'a') + 10) % 97
		}
	}
	if rest != 1 {
		return 0
	}
	return j
}
