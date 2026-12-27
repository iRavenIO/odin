package mail

import (
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// The colour of a mail's button and of the word on it: brandTokens(...).light of packages/ui/src/theme.ts in
// Yggdrasil, by the same rule and the same numbers.

const (
	standardColour = "#ff8a5c" // --color-primary of the design: a mail has it, light and dark, by itself
	ink            = "#0c2029" // --color-primary-text of the design
	white          = "#ffffff"
	leastText      = 4.5
)

var hexColour = regexp.MustCompile(`^#[0-9a-fA-F]{6}$`)

// accent gives the two colours, or ok false where a mail keeps its own: no #rrggbb, or the default.
func accent(colour string) (ground, word string, ok bool) {
	colour = strings.ToLower(colour)
	if !hexColour.MatchString(colour) || colour == standardColour {
		return "", "", false
	}
	read := func(c string) bool { return contrast(better(c), c) >= leastText }
	ground = colour
	// Darker or lighter, whichever is nearer.
	for k := 1; !read(ground) && k <= 50; k++ {
		for _, by := range []float64{-0.01 * float64(k), 0.01 * float64(k)} {
			if c := shift(colour, by); read(c) {
				ground = c
				break
			}
		}
	}
	return ground, better(ground), true
}

// better is the word, ink or white, that is read better on a ground.
func better(ground string) string {
	if contrast(ink, ground) >= contrast(white, ground) {
		return ink
	}
	return white
}

// channels are red, green and blue in linear light.
func channels(hex string) (out [3]float64) {
	for i := range out {
		n, _ := strconv.ParseUint(hex[1+2*i:3+2*i], 16, 8)
		c := float64(n) / 255
		if c <= 0.04045 {
			out[i] = c / 12.92
		} else {
			out[i] = math.Pow((c+0.055)/1.055, 2.4)
		}
	}
	return out
}

// contrast is the ratio of WCAG 2.
func contrast(a, b string) float64 {
	luminance := func(hex string) float64 {
		c := channels(hex)
		return 0.2126*c[0] + 0.7152*c[1] + 0.0722*c[2]
	}
	x, y := luminance(a), luminance(b)
	return (max(x, y) + 0.05) / (min(x, y) + 0.05)
}

// shift moves the lightness in OKLab, with the matrices of its author, and keeps chroma and hue.
func shift(hex string, by float64) string {
	c := channels(hex)
	r, g, b := c[0], c[1], c[2]
	l := math.Cbrt(0.4122214708*r + 0.5363325363*g + 0.0514459929*b)
	m := math.Cbrt(0.2119034982*r + 0.6806995451*g + 0.1073969566*b)
	s := math.Cbrt(0.0883024619*r + 0.2817188376*g + 0.6299787005*b)
	lightness := min(1, max(0, 0.2104542553*l+0.793617785*m-0.0040720468*s+by))
	va := 1.9779984951*l - 2.428592205*m + 0.4505937099*s
	vb := 0.0259040371*l + 0.7827717662*m - 0.808675766*s
	cube := func(x float64) float64 { return x * x * x }
	l = cube(lightness + 0.3963377774*va + 0.2158037573*vb)
	m = cube(lightness - 0.1055613458*va - 0.0638541728*vb)
	s = cube(lightness - 0.0894841775*va - 1.291485548*vb)
	out := "#"
	for _, x := range []float64{
		4.0767416621*l - 3.3077115913*m + 0.2309699292*s,
		-1.2684380046*l + 2.6097574011*m - 0.3413193965*s,
		-0.0041960863*l - 0.7034186147*m + 1.707614701*s,
	} {
		if x <= 0.0031308 {
			x *= 12.92
		} else {
			x = 1.055*math.Pow(x, 1/2.4) - 0.055
		}
		// A colour that sRGB cannot show is clipped.
		n := int(math.Floor(min(1, max(0, x))*255 + 0.5))
		out += string("0123456789abcdef"[n>>4]) + string("0123456789abcdef"[n&15])
	}
	return out
}

// sentTime is how a request names a time.
const sentTime = "2006-01-02 15:04 UTC"

var months = map[string][12]string{
	"en": {"January", "February", "March", "April", "May", "June", "July", "August", "September", "October",
		"November", "December"},
	"nl": {"januari", "februari", "maart", "april", "mei", "juni", "juli", "augustus", "september", "oktober",
		"november", "december"},
	"de": {"Januar", "Februar", "März", "April", "Mai", "Juni", "Juli", "August", "September", "Oktober",
		"November", "Dezember"},
	"fr": {"janvier", "février", "mars", "avril", "mai", "juin", "juillet", "août", "septembre", "octobre",
		"novembre", "décembre"},
}

// timeInWords writes the time of a request as a person reads it, in the language of the mail, or in English where
// Odin has no words for that one. It stays in UTC, because a mail cannot know the reader's zone. What is not a time
// of that form stays as it is.
func timeInWords(value, lang string) string {
	at, err := time.Parse(sentTime, value)
	if err != nil {
		return value
	}
	primary, _, _ := strings.Cut(strings.ToLower(lang), "-")
	names, known := months[primary]
	if !known {
		primary, names = "en", months["en"]
	}
	day := strconv.Itoa(at.Day())
	switch {
	case primary == "de":
		day += "."
	case primary == "fr" && at.Day() == 1:
		day = "1er"
	}
	return day + " " + names[at.Month()-1] + " " + strconv.Itoa(at.Year()) + ", " + at.Format("15:04") + " UTC"
}
