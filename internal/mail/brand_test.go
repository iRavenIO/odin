package mail

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// lightPairs are brandTokens(colour).light of theme.ts for the colours of its tests: the brands, the hard ones and
// forty of its random ones. The ground of the button, then the word on it.
var lightPairs = map[string][2]string{
	"#fff6bf": {"#fff6bf", "#0c2029"},
	"#ffff00": {"#ffff00", "#0c2029"},
	"#ff0000": {"#ec0000", "#ffffff"},
	"#00ff00": {"#00ff00", "#0c2029"},
	"#0000ff": {"#0000ff", "#ffffff"},
	"#000000": {"#000000", "#ffffff"},
	"#ffffff": {"#ffffff", "#0c2029"},
	"#7a7a7a": {"#747474", "#ffffff"},
	"#5b7fa6": {"#5579a0", "#ffffff"},
	"#17617c": {"#17617c", "#ffffff"},
	"#ff8a5c": {"#ff8a5c", "#0c2029"},
	"#0c3442": {"#0c3442", "#ffffff"},
	"#5b2a78": {"#5b2a78", "#ffffff"},
	"#0e625c": {"#0e625c", "#ffffff"},
	"#777777": {"#747474", "#ffffff"},
	"#808080": {"#868686", "#0c2029"},
	"#3d20bd": {"#3d20bd", "#ffffff"},
	"#e9dab1": {"#e9dab1", "#0c2029"},
	"#9ccc40": {"#9ccc40", "#0c2029"},
	"#ed4ea8": {"#ed4ea8", "#0c2029"},
	"#0ca19f": {"#0ca19f", "#0c2029"},
	"#db14a1": {"#db14a1", "#ffffff"},
	"#5c6985": {"#5c6985", "#ffffff"},
	"#0d9860": {"#0d9860", "#0c2029"},
	"#119bd4": {"#119bd4", "#0c2029"},
	"#fbe34b": {"#fbe34b", "#0c2029"},
	"#f909c0": {"#f909c0", "#0c2029"},
	"#88000d": {"#88000d", "#ffffff"},
	"#73acf0": {"#73acf0", "#0c2029"},
	"#8c3f33": {"#8c3f33", "#ffffff"},
	"#9ae3a3": {"#9ae3a3", "#0c2029"},
	"#c704d2": {"#c704d2", "#ffffff"},
	"#c7a1c8": {"#c7a1c8", "#0c2029"},
	"#6b071e": {"#6b071e", "#ffffff"},
	"#795f24": {"#795f24", "#ffffff"},
	"#da2613": {"#da2613", "#ffffff"},
	"#5cca6f": {"#5cca6f", "#0c2029"},
	"#7b440f": {"#7b440f", "#ffffff"},
	"#178976": {"#088370", "#ffffff"},
	"#bfc774": {"#bfc774", "#0c2029"},
	"#d58e39": {"#d58e39", "#0c2029"},
	"#5bad4a": {"#5bad4a", "#0c2029"},
	"#2dc90d": {"#2dc90d", "#0c2029"},
	"#fb54da": {"#fb54da", "#0c2029"},
	"#1f3fba": {"#1f3fba", "#ffffff"},
	"#746c53": {"#746c53", "#ffffff"},
	"#74d19d": {"#74d19d", "#0c2029"},
	"#1ba668": {"#1ba668", "#0c2029"},
	"#1d30c7": {"#1d30c7", "#ffffff"},
	"#9f20ee": {"#9f20ee", "#ffffff"},
	"#c5d81b": {"#c5d81b", "#0c2029"},
	"#15a482": {"#15a482", "#0c2029"},
	"#9b0673": {"#9b0673", "#ffffff"},
	"#ed2520": {"#e61817", "#ffffff"},
	"#4406ba": {"#4406ba", "#ffffff"},
	"#972bcc": {"#972bcc", "#ffffff"},
}

func TestAccent_AsThePagesDoIt(t *testing.T) {
	for colour, want := range lightPairs {
		ground, word, ok := accent(colour)
		if colour == standardColour {
			require.False(t, ok, "the default has its own colours in the template")
			continue
		}
		require.True(t, ok, colour)
		require.Equal(t, want, [2]string{ground, word}, colour)
		require.GreaterOrEqual(t, contrast(word, ground), 4.5, colour)
		upper, _, _ := accent(strings.ToUpper(colour))
		require.Equal(t, ground, upper)
	}
	require.InDelta(t, 21, contrast("#000000", "#ffffff"), 1e-5)
	require.InDelta(t, 4.54, contrast("#767676", "#ffffff"), 0.01)
	for _, bad := range []string{"", "red", "#fff", "#12345g", "#1234567", "123456", "#123456;x", "#FF8A5C"} {
		ground, word, ok := accent(bad)
		require.False(t, ok, bad)
		require.Empty(t, ground+word)
	}
}

func TestTimeInWords(t *testing.T) {
	for lang, want := range map[string]string{"en": "24 December 2026, 14:05 UTC", "nl-BE": "24 december 2026, 14:05 UTC",
		"de": "24. Dezember 2026, 14:05 UTC", "fr": "24 décembre 2026, 14:05 UTC",
		"es": "24 December 2026, 14:05 UTC"} {
		require.Equal(t, want, timeInWords("2026-12-24 14:05 UTC", lang), lang)
	}
	require.Equal(t, "1er août 2026, 09:00 UTC", timeInWords("2026-08-01 09:00 UTC", "fr-CH"))
	require.Equal(t, "-", timeInWords("-", "en"))
}
