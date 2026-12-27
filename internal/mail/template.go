package mail

import (
	"context"
	"encoding/json"
	"errors"
	"html"
	"io"
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/iRavenIO/odin/pkg/ids"
	"github.com/iRavenIO/odin/pkg/logx"
)

const (
	fetchLimit    = 3 * time.Second
	largestAnswer = 256 << 10
	largestPart   = 512 << 10
	mostKept      = 200
)

var errTemplate = errors.New("mail: the template cannot be used")

var variable = regexp.MustCompile(`\{\{([A-Za-z0-9_]+)\}\}`)

type template struct {
	Subject string          `json:"subject"`
	HTML    string          `json:"html"`
	Text    string          `json:"text"`
	Words   json.RawMessage `json:"words"`
	words   words
	etag    string
}

// words are the sentences a template gives for values: by variable, then by value.
type words map[string]map[string]string

// The bounds of words. The answer they stand in is bounded too.
const (
	mostWordVariables = 32
	mostWordValues    = 200
	longestSentence   = 1000
)

// parseWords reads the words of an answer, whole or not at all.
func parseWords(raw json.RawMessage) (words, bool) {
	if len(raw) == 0 {
		return nil, true
	}
	var w words
	if json.Unmarshal(raw, &w) != nil || len(w) > mostWordVariables {
		return nil, false
	}
	for _, values := range w {
		if len(values) > mostWordValues {
			return nil, false
		}
		for _, sentence := range values {
			if sentence == "" || len(sentence) > longestSentence {
				return nil, false
			}
		}
	}
	return w, true
}

// say puts the sentence in place of each value that has one. A value without one stays. A value whose last
// part, after a dot, is an id has the sentence of the value without it, unless it has one of its own.
func (w words) say(values map[string]string) map[string]string {
	out := maps.Clone(values)
	for variable, sentences := range w {
		value := values[variable]
		sentence, ok := sentences[value]
		if at := strings.LastIndexByte(value, '.'); !ok && at >= 0 && ids.Prefix(value[at+1:]) != "" {
			sentence, ok = sentences[value[:at]]
		}
		if ok {
			out[variable] = sentence
		}
	}
	return out
}

// templates asks the front ends for their templates and keeps the answers.
type templates struct {
	mu   sync.Mutex
	kept map[string]template // by front end, mail and language
}

// fetch gets the template <front end>/<mail>, a name of the table, from the address of its front end.
func (t *templates) fetch(ctx context.Context, client *http.Client, base, mail, lang string) (template, error) {
	_, short, _ := strings.Cut(mail, "/")
	if base == "" {
		return template{}, errTemplate
	}
	key := mail + "\x00" + lang
	t.mu.Lock()
	held, have := t.kept[key]
	t.mu.Unlock()

	ctx, cancel := context.WithTimeout(ctx, fetchLimit)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		strings.TrimRight(base, "/")+"/_mail/"+short+"?lang="+url.QueryEscape(lang), nil)
	if err != nil {
		return template{}, errTemplate
	}
	if have && held.etag != "" {
		req.Header.Set("If-None-Match", held.etag)
	}
	res, err := client.Do(req)
	if err != nil {
		return template{}, errTemplate
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode == http.StatusNotModified && have {
		return held, nil
	}
	if res.StatusCode != http.StatusOK {
		return template{}, errTemplate
	}
	body, err := io.ReadAll(io.LimitReader(res.Body, largestAnswer+1))
	if err != nil || len(body) > largestAnswer {
		return template{}, errTemplate
	}
	var got template
	if json.Unmarshal(body, &got) != nil || got.Subject == "" || (got.HTML == "" && got.Text == "") {
		return template{}, errTemplate
	}
	got.etag = res.Header.Get("ETag")
	// Words that cannot be read are left out and the template is still used: the mail then has the code word
	// where it would have had the sentence, which costs less than the front end's language and design.
	w, ok := parseWords(got.Words)
	if !ok {
		logx.Event(ctx, "mail.words_ignored", logx.ErrorKind("template"))
	}
	got.words, got.Words = w, nil
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.kept == nil || len(t.kept) >= mostKept {
		t.kept = map[string]template{}
	}
	t.kept[key] = got
	return got, nil
}

// has tells whether every required variable appears in the html or in the text.
func (t template) has(required []string) bool {
	for _, name := range required {
		place := "{{" + name + "}}"
		if !strings.Contains(t.HTML, place) && !strings.Contains(t.Text, place) {
			return false
		}
	}
	return true
}

// fill places the values once: a value that looks like a variable stays as it is. An unknown name is left out.
func fill(s string, value func(string) string) (string, bool) {
	var b strings.Builder
	last := 0
	for _, at := range variable.FindAllStringSubmatchIndex(s, -1) {
		b.WriteString(s[last:at[0]])
		b.WriteString(value(s[at[2]:at[3]]))
		last = at[1]
		if b.Len() > largestPart {
			return "", false
		}
	}
	b.WriteString(s[last:])
	return b.String(), b.Len() <= largestPart
}

// oneLine takes out everything that could end a header line.
func oneLine(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || r == '\u2028' || r == '\u2029' {
			return -1
		}
		return r
	}, s)
}

const longestSubject = 200

// render makes the subject, the html and the text of a template with the values.
func (t template) render(values map[string]string) (m Message, ok bool) {
	values = t.words.say(values)
	plain := func(name string) string { return values[name] }
	subject, a := fill(t.Subject, func(name string) string { return oneLine(values[name]) })
	text, b := fill(t.Text, plain)
	page, c := fill(t.HTML, func(name string) string { return html.EscapeString(values[name]) })
	subject = oneLine(subject)
	if r := []rune(subject); len(r) > longestSubject {
		subject = string(r[:longestSubject])
	}
	return Message{Subject: subject, Text: text, HTML: page}, a && b && c
}
