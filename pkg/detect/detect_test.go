package detect

import (
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/stretchr/testify/require"
)

func build(t testing.TB, name, config string) Detector {
	t.Helper()
	d, err := New(name, []byte(config))
	require.NoError(t, err)
	return d
}

// found writes each find of the text between « and ».
func found(text string, d Detector) []string {
	var out []string
	for _, s := range Find(text, d) {
		out = append(out, text[s.Start:s.End])
	}
	return out
}

type finds struct {
	text string
	want []string
}

func check(t *testing.T, d Detector, cases []finds) {
	t.Helper()
	for _, c := range cases {
		require.Equal(t, c.want, found(c.text, d), "%q", c.text)
	}
}

func none(t *testing.T, d Detector, texts ...string) {
	t.Helper()
	for _, s := range texts {
		require.Empty(t, found(s, d), "%q", s)
	}
}

func one(text string, want string) finds { return finds{text, []string{want}} }

func TestDetect_email_Finds(t *testing.T) {
	a := "ann@example.com"
	check(t, build(t, Email, ""), []finds{
		one(a, a),
		one("write to ann@example.com.", a),
		one("<ann@example.com>, please", a),
		one("mailto:ann@example.com?subject=x", a),
		one("https://example.com/u?email=ann@example.com&x=1", a),
		one("?email=ann%40example.com", "ann%40example.com"),
		one("?to=%3Cann@example.com", a),
		one(`{"to":"ann\u0040example.com"}`, `ann\u0040example.com`),
		one(`{"t":"hi\nann@example.com"}`, a),
		one(`{"t":"{\"a\":\"x\\nann@example.com\"}"}`, a),
		one(`C:\domain\bob@example.com`, "bob@example.com"),
		one("Ann.O'Neil+tag@mail.example.co.uk", "Ann.O'Neil+tag@mail.example.co.uk"),
		one("jörg@exämple.de", "jörg@exämple.de"),
		one("کاربر@مثال.آزمایشی", "کاربر@مثال.آزمایشی"),
		one("ａｎｎ＠ｅｘａｍｐｌｅ．ｃｏｍ", "ａｎｎ＠ｅｘａｍｐｌｅ．ｃｏｍ"),
		one("ann\u200b@example.com", "ann\u200b@example.com"),
		one(`"ann smith"@example.com`, `"ann smith"@example.com`),
		{"a@example.com,b@example.com", []string{"a@example.com", "b@example.com"}},
	})
}

func TestDetect_email_NearMisses(t *testing.T) {
	none(t, build(t, Email, ""), "", "@", "ann@", "@example.com", "ann@localhost", "npm i pkg@1.2.3",
		"ann at example.com", "a @ b.com", "@ann on the board", "ann@.com", "..@example.com", "x@y.z")
}

// The card numbers are published test numbers.
func TestDetect_card_Finds(t *testing.T) {
	v := "4111111111111111"
	check(t, build(t, Card, "{}"), []finds{
		one(v, v),
		one("4111 1111 1111 1111", "4111 1111 1111 1111"),
		one("4111-1111-1111-1111.", "4111-1111-1111-1111"),
		one("4111.1111.1111.1111", "4111.1111.1111.1111"),
		one("4111 - 1111 - 1111 - 1111", "4111 - 1111 - 1111 - 1111"),
		one("card"+v+"ok", v),
		one("amex 3782 822463 10005", "3782 822463 10005"),
		one("5555555555554444", "5555555555554444"),
		one("4222222222222", "4222222222222"),
		one("qty 2 4111 1111 1111 1111 99", "4111 1111 1111 1111"),
		one("100%4111111111111111", v),
		one(`{"c":"\n4111111111111111"}`, v),
		one("۴۱۱۱ ۱۱۱۱ ۱۱۱۱ ۱۱۱۱", "۴۱۱۱ ۱۱۱۱ ۱۱۱۱ ۱۱۱۱"),
		one("٤١١١١١١١١١١١١١١١", "٤١١١١١١١١١١١١١١١"),
		one("４１１１１１１１１１１１１１１１", "４１１１１１１１１１１１１１１１"),
		one("4111\u00a01111\u20131111\u20111111", "4111\u00a01111\u20131111\u20111111"),
		{"4111111111111111 5555555555554444", []string{"4111111111111111", "5555555555554444"}},
	})
}

func TestDetect_card_NearMisses(t *testing.T) {
	none(t, build(t, Card, ""), "4111111111111112", "4111 1111 1111 1112", "41111111110", "41111111111111111111111",
		"0000000000000000", "4111\n1111\n1111\n1111", "4111,1111,1111,1111", "4111 and 1111 1111 1111")
}

// The IBANs are the examples that the registry and banks publish.
func TestDetect_iban_Finds(t *testing.T) {
	v := "DE89370400440532013000"
	check(t, build(t, IBAN, ""), []finds{
		one(v, v),
		one("DE89 3704 0044 0532 0130 00", "DE89 3704 0044 0532 0130 00"),
		one("de89-3704-0044-0532-0130-00.", "de89-3704-0044-0532-0130-00"),
		one("IBAN"+v+"x", v),
		one("GB82 WEST 1234 5698 7654 32", "GB82 WEST 1234 5698 7654 32"),
		one("NO9386011117947", "NO9386011117947"),
		one("https://example.com/?iban="+v, v),
		one(`{"i":"\u000aDE89370400440532013000"}`, v),
		one("DE۸۹ ۳۷۰۴ ۰۰۴۴ ۰۵۳۲ ۰۱۳۰ ۰۰", "DE۸۹ ۳۷۰۴ ۰۰۴۴ ۰۵۳۲ ۰۱۳۰ ۰۰"),
	})
}

func TestDetect_iban_NearMisses(t *testing.T) {
	none(t, build(t, IBAN, ""), "DE89370400440532013001", "DE8937040044053201300", "ZZ89370400440532013000",
		"DEAB370400440532013000", "DE89,3704,0044,0532,0130,00", "D", "DE89")
}

func TestDetect_phone_Finds(t *testing.T) {
	p := "+1 202 555 0143"
	check(t, build(t, Phone, ""), []finds{
		one(p, p),
		one("call +12025550143.", "+12025550143"),
		one("(202) 555-0143", "(202) 555-0143"),
		one("202.555.0143", "202.555.0143"),
		one("1-202-555-0143", "1-202-555-0143"),
		one("555-0143", "555-0143"),
		one("+44 (0)20 7946 0958", "+44 (0)20 7946 0958"),
		one("0044 20 7946 0958", "0044 20 7946 0958"),
		one("02079460958", "02079460958"),
		one("tel:+12025550143", "+12025550143"),
		one("tel=%2B12025550143", "%2B12025550143"),
		one("phone2025550143x", "2025550143"),
		one(`{"p":"\n2025550143"}`, "2025550143"),
		one("۰۹۱۲۱۲۳۴۵۶۷", "۰۹۱۲۱۲۳۴۵۶۷"),
		one("+۹۸ ۹۱۲ ۱۲۳ ۴۵۶۷", "+۹۸ ۹۱۲ ۱۲۳ ۴۵۶۷"),
		one("on 2025-01-15 202-555-0143", "202-555-0143"),
		{"+1 202 555 0143 +1 202 555 0199", []string{"+1 202 555 0143", "+1 202 555 0199"}},
		{"02079460958 02079460959", []string{"02079460958", "02079460959"}},
	})
}

func TestDetect_phone_NearMisses(t *testing.T) {
	none(t, build(t, Phone, ""), "123456", "12345678", "2025-01-15", "15.01.2025", "2025-01-15 10:30",
		"192.0.2.146", "1.2.3.4", "3.14159265358", "1,000,000,000", "pi is 3 and 4", "12 34", "1 000 000")
}

func TestDetect_ip_address_Finds(t *testing.T) {
	check(t, build(t, IPAddress, ""), []finds{
		one("192.0.2.1", "192.0.2.1"),
		one("at 198.51.100.255.", "198.51.100.255"),
		one("http://203.0.113.7:8080/x", "203.0.113.7"),
		one("v1.2.3.4", "1.2.3.4"),
		one("192.000.002.001", "192.000.002.001"),
		one("۱۹۲.۰.۲.۱", "۱۹۲.۰.۲.۱"),
		one("2001:db8::1", "2001:db8::1"),
		one("2001:0DB8:0000:0000:0000:0000:0000:0001", "2001:0DB8:0000:0000:0000:0000:0000:0001"),
		one("http://[2001:db8::2]:443/", "2001:db8::2"),
		one("::1", "::1"),
		one("2001:db8::", "2001:db8::"),
		one("::ffff:192.0.2.1", "::ffff:192.0.2.1"),
		one("fe80::1%eth0 up", "fe80::1%eth0"),
		one("ip:2001:db8::3.", "2001:db8::3"),
		one(`{"a":"\n2001:db8::4"}`, "2001:db8::4"),
		{"192.0.2.1-192.0.2.9", []string{"192.0.2.1", "192.0.2.9"}},
	})
}

func TestDetect_ip_address_NearMisses(t *testing.T) {
	none(t, build(t, IPAddress, ""), "1.2.3", "1.2.3.4.5", "256.1.1.1", "1..2.3.4", "12:30:45",
		"aa:bb:cc:dd:ee:ff", "std::cout", "a : b", "::", "2001:db8:::1")
}

func TestDetect_words_Finds(t *testing.T) {
	d := build(t, Words, `{"words":["Project Zephyr","ann","Ärger","σοφός","c++","张伟"]}`)
	check(t, d, []finds{
		one("ann", "ann"),
		one("ANN, hello", "ANN"),
		one("say project  zephyr now", "project  zephyr"),
		one("Project\nZephyr", "Project\nZephyr"),
		one(`x\nann`, "ann"),
		one(`\u0061nn`, `\u0061nn`),
		one("äRGER!", "äRGER"),
		one("ΣΟΦΌΣ", "ΣΟΦΌΣ"),
		one("use c++.", "c++"),
		one("我是张伟的", "张伟"),
		one("a\u00adnn", "a\u00adnn"),
		one("http://example.com/ann/x", "ann"),
	})
}

func TestDetect_words_NearMisses(t *testing.T) {
	d := build(t, Words, `{"words":["ann","email"]}`)
	none(t, d, "anna", "joann", "ann1", "my_ann", "a nn", "[email]", "x [email] y")
}

func TestDetect_regex_Finds(t *testing.T) {
	d := build(t, Regex, `{"patterns":["EMP-[0-9]{4}","(?i)secret","[0-9]{4}-X"]}`)
	check(t, d, []finds{
		one("EMP-0042", "EMP-0042"),
		one("aEMP-0042b", "EMP-0042"),
		one("EMP-0042-X", "EMP-0042-X"),
		{"Secret EMP-0001", []string{"Secret", "EMP-0001"}},
	})
}

func TestDetect_regex_NearMisses(t *testing.T) {
	none(t, build(t, Regex, `{"patterns":["EMP-[0-9]{4}"]}`), "emp-0042", "EMP-42")
	// A pattern that matches the empty text finds nothing, also where it could match more.
	none(t, build(t, Regex, `{"patterns":["x*","^","a?"]}`), "xxx a")
}

func TestDetect_max_chars_Finds(t *testing.T) {
	check(t, build(t, MaxChars, `{"max":3}`), []finds{
		one("abcd", "d"),
		one("äöüß€", "ß€"),
		one("ab[email]c", "[email]c"),
	})
}

func TestDetect_max_chars_NearMisses(t *testing.T) {
	none(t, build(t, MaxChars, `{"max":3}`), "", "abc", "äöü")
}

func TestNew_RefusesWithoutTheValue(t *testing.T) {
	secret := "zz-secret-zz"
	long := strings.Repeat("s", 501)
	cases := []struct{ name, config, field string }{
		{secret, "", "name"},
		{Email, `{"words":["` + secret + `"]}`, `"words"`},
		{Email, `"` + secret + `"`, "config"},
		{Words, `{"other":"` + secret + `"}`, `"other"`},
		{Words, `{"Words":["` + secret + `"]}`, `"Words"`},
		{Words, "", "words"},
		{Words, `{"words":[]}`, "words"},
		{Words, `{"words":"` + secret + `"}`, "words"},
		{Words, `{"words":["a",""]}`, "words[1]"},
		{Words, `{"words":[" \t\u200b"]}`, "words[0]"},
		{Words, `{"words":["` + long + `"]}`, "words[0]"},
		{Regex, `{"patterns":["a","(` + secret + `"]}`, "patterns[1]"},
		{Regex, `{"patterns":[""]}`, "patterns[0]"},
		{Regex, `{"patterns":["` + long + `"]}`, "patterns[0]"},
		{Regex, `{"patterns":[` + strings.Repeat(`"a",`, 20) + `"a"]}`, "patterns"},
		{MaxChars, `{"max":0}`, "max"},
		{MaxChars, `{"max":-1}`, "max"},
		{MaxChars, `{"max":1.5}`, "max"},
		{MaxChars, `{"max":100000001}`, "max"},
		{MaxChars, `{"max":"` + secret + `"}`, "max"},
		{MaxChars, `{}`, "max"},
	}
	for _, c := range cases {
		_, err := New(c.name, []byte(c.config))
		require.Error(t, err, "%s %s", c.name, c.config)
		require.Contains(t, err.Error(), c.field)
		require.NotContains(t, err.Error(), secret)
		require.NotContains(t, err.Error(), long)
	}
}

func every(t testing.TB) []Detector {
	return []Detector{
		build(t, Email, ""), build(t, Card, ""), build(t, IBAN, ""), build(t, Phone, ""), build(t, IPAddress, ""),
		build(t, Words, `{"words":["ann","email","project zephyr","c++"]}`),
		build(t, Regex, `{"patterns":["EMP-[0-9]{4}"]}`), build(t, MaxChars, `{"max":200}`),
	}
}

func TestMask_Order(t *testing.T) {
	email, words := build(t, Email, ""), build(t, Words, `{"words":["ann","email"]}`)
	text := "ann: ann@example.com"
	require.Equal(t, "[words]: [email]", Mask(text, []Detector{email, words}))
	require.Equal(t, "[words]: [words]@example.com", Mask(text, []Detector{words, email}))
	// A later detector does not take a part of an earlier placeholder.
	require.Equal(t, "[email]", Mask("ann@example.com", []Detector{email, words}))
	require.Equal(t, "ab[email]", Mask("ab[email]", []Detector{words}))
	require.Equal(t, "ab [max_chars]", Mask("ab ann@example.com", []Detector{email, build(t, MaxChars, `{"max":4}`)}))
	// A rule of the owner that reaches into a placeholder takes the whole of it.
	require.Equal(t, "[regex]", Mask("x [email]", []Detector{build(t, Regex, `{"patterns":["x \\[em"]}`)}))
}

func TestMask_Twice(t *testing.T) {
	ds := every(t)
	for _, text := range []string{
		"ann ann@example.com +1 202 555 0143 4111 1111 1111 1111 DE89 3704 0044 0532 0130 00 192.0.2.1 EMP-0042",
		"123 456789012 4111 1111 1111 1111 12345 678",
		"12 345 678 +1 202 555 0143 0207 946 0958 11 22 33",
		strings.Repeat("ann@example.com ", 40),
		`x\n4111111111111111\u0040 c++c++`,
	} {
		once := Mask(text, ds)
		require.Equal(t, once, Mask(once, ds), "%q", text)
		require.NotContains(t, once, "@example")
	}
}

func promises(t *testing.T, ds []Detector, text string) {
	t.Helper()
	for _, d := range ds {
		last := 0
		var kept strings.Builder
		for _, s := range Find(text, d) {
			require.GreaterOrEqual(t, s.Start, last, "%s %q", d.Name(), text)
			require.Greater(t, s.End, s.Start, "%s %q", d.Name(), text)
			require.LessOrEqual(t, s.End, len(text), "%s %q", d.Name(), text)
			if utf8.ValidString(text) {
				require.True(t, utf8.ValidString(text[s.Start:s.End]), "%s %q", d.Name(), text)
				require.True(t, utf8.ValidString(text[last:s.Start]), "%s %q", d.Name(), text)
			}
			kept.WriteString(text[last:s.Start])
			kept.WriteString("[" + d.Name() + "]")
			last = s.End
		}
		kept.WriteString(text[last:])
		require.Equal(t, kept.String(), Mask(text, []Detector{d}), "%s %q", d.Name(), text)
	}
}

var seeds = []string{
	"", "ann@example.com", "4111 1111 1111 1111", "DE89370400440532013000", "+1 (202) 555-0143", "::ffff:192.0.2.1%x",
	`\u0040\ud835\udfce\\n%40%`, "\xff\xfeann@example.com\x80", "[email][max_chars] ann c++", "۰۹۱۲۱۲۳۴۵۶۷ ＠",
}

func FuzzFind_Spans(f *testing.F) {
	for _, s := range seeds {
		f.Add(s)
	}
	ds := append(every(f), build(f, MaxChars, `{"max":5}`))
	f.Fuzz(func(t *testing.T, text string) { promises(t, ds, text) })
}

// Each built-in detector alone changes nothing when it masks a second time.
func FuzzMask_Twice(f *testing.F) {
	for _, s := range seeds {
		f.Add(s)
	}
	ds := every(f)
	f.Fuzz(func(t *testing.T, text string) {
		for _, d := range ds {
			if d.Name() == Regex {
				continue
			}
			once := Mask(text, []Detector{d})
			require.Equal(t, once, Mask(once, []Detector{d}), "%s %q", d.Name(), text)
		}
	})
}

func FuzzFind_InvalidText(f *testing.F) {
	for _, s := range seeds {
		f.Add([]byte(s), 3)
	}
	ds := every(f)
	f.Fuzz(func(t *testing.T, raw []byte, at int) {
		cut := 0
		if len(raw) > 0 {
			cut = int(uint(at) % uint(len(raw)))
		}
		promises(t, ds, string(raw[:cut])+"\xc3"+string(raw[cut:]))
	})
}

func BenchmarkFind(b *testing.B) {
	texts := map[string]string{
		"mixed":  "Ann wrote ann@example.com, +1 202 555 0143, 4111 1111 1111 1111, DE89370400440532013000, 2001:db8::1. ",
		"digits": "1234 5678 ", "single": "1 ", "at": "a@", "backslash": `\`, "colon": "a:", "iban": "DE89 ", "word": "ann ",
		"run": "a",
	}
	for _, size := range []int{64 << 10, 4 << 20} {
		for kind, unit := range texts {
			text := strings.Repeat(unit, size/len(unit))
			for _, d := range every(b) {
				b.Run(fmt.Sprintf("%s/%s/%dKB", d.Name(), kind, size>>10), func(b *testing.B) {
					b.SetBytes(int64(len(text)))
					for b.Loop() {
						Find(text, d)
					}
				})
			}
		}
	}
}
