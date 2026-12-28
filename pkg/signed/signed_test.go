package signed_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/iRavenIO/odin/pkg/signed"
)

const (
	docType = "thing-current+jws"
	issuer  = "https://odin.example.com/thing"
	tenant  = "tnt_a"
	person  = "usr_a"
	docName = "main"
	start   = 1798400000
	day     = 24 * 60 * 60
)

var update = flag.Bool("update", false, "write testdata anew, with new keys")

type pair struct {
	key *ecdsa.PrivateKey
	kid string
}

func newPair(t *testing.T) pair {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	kid, err := signed.Thumbprint(&key.PublicKey)
	require.NoError(t, err)
	return pair{key, kid}
}

func (p pair) jwk(t *testing.T) signed.JWK {
	t.Helper()
	j, err := signed.NewJWK(&p.key.PublicKey)
	require.NoError(t, err)
	return j
}

// set is the key sets of a place that has read them already.
type set map[string][]signed.JWK

func (s set) find(_ context.Context, issuer, kid string) (*ecdsa.PublicKey, error) {
	for _, j := range s[issuer] {
		if j.Kid == kid {
			return j.Key()
		}
	}
	return nil, signed.KeyUnknown
}

func payload() signed.Payload {
	return signed.Payload{Issuer: issuer, Tenant: tenant, Subject: person, Name: docName, Epoch: 3, Seq: 41,
		IssuedAt: start, Expires: start + 3*day, Body: []byte(`{"a": [1, 2.50, "<é&>"],  "b":null}`)}
}

func headOf(epoch, seq int64, kid string) string {
	return fmt.Sprintf(`{"v":1,"epoch":%d,"seq":%d,"kid":%q,"more":{"x":1}}`, epoch, seq, kid)
}

func seal(t *testing.T, typ string, p signed.Payload, with pair) string {
	t.Helper()
	b, err := signed.Seal(typ, p, with.key, with.kid)
	require.NoError(t, err)
	return string(b)
}

// raw signs a header and a payload that Seal would refuse.
func raw(t *testing.T, header, payload string, key *ecdsa.PrivateKey) string {
	t.Helper()
	enc := base64.RawURLEncoding.EncodeToString
	content := enc([]byte(header)) + "." + enc([]byte(payload))
	sum := sha256.Sum256([]byte(content))
	r, s, err := ecdsa.Sign(rand.Reader, key, sum[:])
	require.NoError(t, err)
	var sig [64]byte
	r.FillBytes(sig[:32])
	s.FillBytes(sig[32:])
	protected, body, _ := strings.Cut(content, ".")
	return fmt.Sprintf(`{"payload":%q,"protected":%q,"signature":%q}`, body, protected, enc(sig[:]))
}

func header(kid string) string { return fmt.Sprintf(`{"alg":"ES256","kid":%q,"typ":%q}`, kid, docType) }

// oneCase is a document, what a place expects, and what comes of it. The files of testdata have the same members.
type oneCase struct {
	Name string `json:"name"`
	// File has the document.
	File     string `json:"file"`
	Document string `json:"-"`
	Type     string `json:"type"`
	Issuer   string `json:"issuer"`
	Tenant   string `json:"tenant"`
	// Person is null where a document for nobody in particular is expected.
	Person *string `json:"person"`
	Expect string  `json:"expected_name"`
	Now    int64   `json:"now"`
	// Head is the record as it was read; empty when there is none.
	Head string `json:"head"`
	// Refusal is empty for a document that opens.
	Refusal signed.Refusal `json:"refusal"`
	// Body is what a document that opens holds, byte for byte.
	Body string `json:"body,omitempty"`
}

type caseFile struct {
	KeySets map[string][]signed.JWK `json:"key_sets"`
	Cases   []oneCase               `json:"cases"`
}

func (c oneCase) expect(keys signed.KeyFunc) signed.Expect {
	who := signed.NoPerson()
	if c.Person != nil {
		who = signed.ForPerson(*c.Person)
	}
	return signed.Expect{Type: c.Type, Issuer: c.Issuer, Tenant: c.Tenant, Person: who, Name: c.Expect,
		Now: time.Unix(c.Now, 0), Keys: keys, OnCluster: &signed.Cluster{Head: []byte(c.Head)}}
}

func (c oneCase) run(t *testing.T, keys signed.KeyFunc) {
	t.Helper()
	got, err := signed.Open(t.Context(), []byte(c.Document), c.expect(keys))
	if c.Refusal == "" {
		require.NoError(t, err)
		require.Equal(t, c.Body, string(got.Body))
		return
	}
	require.ErrorIs(t, err, c.Refusal)
	require.Equal(t, signed.Payload{}, got, "a refused document gives nothing")
}

func allCases(t *testing.T) caseFile {
	live, old, stranger, other := newPair(t), newPair(t), newPair(t), newPair(t)
	const otherIssuer = "https://odin.example.com/other"
	f := caseFile{KeySets: set{issuer: {old.jwk(t), live.jwk(t)}, otherIssuer: {other.jwk(t)}}}
	good := payload()
	who := person
	add := func(name, document string, refusal signed.Refusal, change ...func(*oneCase)) {
		c := oneCase{Name: name, File: strings.ReplaceAll(name, " ", "_") + ".json", Document: document, Type: docType,
			Issuer: issuer, Tenant: tenant, Person: &who, Expect: docName, Now: start + day, Head: headOf(3, 41, live.kid),
			Refusal: refusal}
		if refusal == "" {
			c.Body = string(good.Body)
		}
		for _, f := range change {
			f(&c)
		}
		f.Cases = append(f.Cases, c)
	}
	with := func(change func(*signed.Payload)) string {
		p := payload()
		change(&p)
		return seal(t, docType, p, live)
	}
	fine := seal(t, docType, good, live)
	text := func(iss, more, body string) string {
		return fmt.Sprintf(`{%s"iss":%q,"tid":"tnt_a","sub":"usr_a","name":"main"%s,"iat":%d,"exp":%d%s}`, `"v":1,`, iss, more, start, start+day*3, body)
	}
	const numbers, body = `,"epoch":3,"seq":41`, `,"body":{}`

	add("good", fine, "")
	add("good for nobody", with(func(p *signed.Payload) { p.Subject = "" }), "", func(c *oneCase) { c.Person = nil })
	add("last second", fine, "", func(c *oneCase) { c.Now = start + 3*day - 1 })
	add("a minute ahead", fine, "", func(c *oneCase) { c.Now = start - 60 })

	add("no envelope", "[]", signed.Malformed)
	add("cut off", fine[:len(fine)-10], signed.Malformed)
	add("member twice", strings.Replace(fine, `{`, `{"payload":"e30",`, 1), signed.Malformed)
	add("unknown critical member", raw(t, fmt.Sprintf(`{"alg":"ES256","kid":%q,"typ":%q,"crit":["b64"],"b64":false}`, live.kid, docType),
		text(issuer, numbers, body), live.key), signed.Malformed)

	add("another type", seal(t, "other+jws", good, live), signed.WrongType)
	add("no type", raw(t, fmt.Sprintf(`{"alg":"ES256","kid":%q}`, live.kid), text(issuer, numbers, body), live.key), signed.WrongType)
	for _, alg := range []string{"none", "HS256", "ES384", "es256", ""} {
		add("algorithm "+alg, raw(t, fmt.Sprintf(`{"alg":%q,"kid":%q,"typ":%q}`, alg, live.kid, docType), text(issuer, numbers, body), live.key), signed.WrongAlgorithm)
	}
	var e map[string]string
	require.NoError(t, json.Unmarshal([]byte(raw(t, fmt.Sprintf(`{"alg":"none","kid":%q,"typ":%q}`, live.kid, docType), text(issuer, numbers, body), live.key)), &e))
	add("algorithm none without a signature", fmt.Sprintf(`{"payload":%q,"protected":%q,"signature":""}`, e["payload"], e["protected"]), signed.WrongAlgorithm)

	add("no kid", raw(t, fmt.Sprintf(`{"alg":"ES256","typ":%q}`, docType), text(issuer, numbers, body), live.key), signed.Malformed)
	add("key not published", seal(t, docType, good, stranger), signed.KeyUnknown)
	jwk, err := json.Marshal(stranger.jwk(t))
	require.NoError(t, err)
	add("key inside the envelope", raw(t, fmt.Sprintf(`{"alg":"ES256","kid":%q,"typ":%q,"jwk":%s}`, stranger.kid, docType, jwk),
		text(issuer, numbers, body), stranger.key), signed.KeyUnknown)
	add("key inside the envelope under a published kid", raw(t, fmt.Sprintf(`{"alg":"ES256","kid":%q,"typ":%q,"jwk":%s}`, live.kid, docType, jwk),
		text(issuer, numbers, body), stranger.key), signed.WrongSignature)
	add("key of another issuer", seal(t, docType, good, other), signed.KeyUnknown)
	theirs := good
	theirs.Issuer = otherIssuer
	add("a good document of another issuer", seal(t, docType, theirs, other), signed.KeyUnknown)

	var one, two map[string]string
	require.NoError(t, json.Unmarshal([]byte(fine), &one))
	require.NoError(t, json.Unmarshal([]byte(with(func(p *signed.Payload) { p.Seq = 42 })), &two))
	put := func(payload, signature string) string {
		return fmt.Sprintf(`{"payload":%q,"protected":%q,"signature":%q}`, payload, one["protected"], signature)
	}
	add("another payload", put(two["payload"], one["signature"]), signed.WrongSignature)
	add("no signature", put(one["payload"], ""), signed.WrongSignature)
	add("signature of zeros", put(one["payload"], base64.RawURLEncoding.EncodeToString(make([]byte, 64))), signed.WrongSignature)

	add("version 2", raw(t, header(live.kid), strings.Replace(text(issuer, numbers, body), `"v":1`, `"v":2`, 1), live.key), signed.WrongVersion)
	add("no version", raw(t, header(live.kid), strings.Replace(text(issuer, numbers, body), `"v":1,`, ``, 1), live.key), signed.Malformed)
	add("no epoch", raw(t, header(live.kid), text(issuer, `,"seq":41`, body), live.key), signed.Malformed)
	add("no seq", raw(t, header(live.kid), text(issuer, `,"epoch":3`, body), live.key), signed.Malformed)
	add("seq beyond exact numbers", raw(t, header(live.kid), text(issuer, `,"epoch":3,"seq":9007199254740992`, body), live.key), signed.Malformed)
	add("no body", raw(t, header(live.kid), text(issuer, numbers, ""), live.key), signed.Malformed)
	add("person twice", raw(t, header(live.kid), text(issuer, numbers+`,"sub":"usr_b"`, body), live.key), signed.Malformed)

	add("another issuer", with(func(p *signed.Payload) { p.Issuer = otherIssuer }), signed.WrongIssuer)
	add("another tenant", with(func(p *signed.Payload) { p.Tenant = "tnt_b" }), signed.WrongTenant)
	add("another person", with(func(p *signed.Payload) { p.Subject = "usr_b" }), signed.WrongPerson)
	add("no person", with(func(p *signed.Payload) { p.Subject = "" }), signed.WrongPerson)
	add("a person where none is expected", fine, signed.WrongPerson, func(c *oneCase) { c.Person = nil })
	add("another name", with(func(p *signed.Payload) { p.Name = "second" }), signed.WrongName)
	add("from the future", fine, signed.FromTheFuture, func(c *oneCase) { c.Now = start - 61 })
	add("expired", fine, signed.Expired, func(c *oneCase) { c.Now = start + 3*day })

	for name, head := range map[string]string{"no head": "", "head null": "null", "head not JSON": "x", "head of another version": strings.Replace(headOf(3, 41, live.kid), `"v":1`, `"v":2`, 1),
		"head without epoch": fmt.Sprintf(`{"v":1,"seq":41,"kid":%q}`, live.kid), "head without seq": fmt.Sprintf(`{"v":1,"epoch":3,"kid":%q}`, live.kid),
		"head without kid": `{"v":1,"epoch":3,"seq":41}`} {
		add(name, fine, signed.HeadMissing, func(c *oneCase) { c.Head = head })
	}
	for name, head := range map[string]string{"head seq rose": headOf(3, 42, live.kid), "head epoch rose": headOf(4, 41, live.kid),
		"head epoch rose and seq began anew": headOf(4, 0, live.kid), "head below": headOf(3, 40, live.kid), "head names another key": headOf(3, 41, old.kid)} {
		add(name, fine, signed.Stale, func(c *oneCase) { c.Head = head })
	}
	add("old key that is still published", seal(t, docType, good, old), signed.Stale)
	return f
}

func TestOpen_EachStep(t *testing.T) {
	f := allCases(t)
	for _, c := range f.Cases {
		t.Run(c.Name, func(t *testing.T) { c.run(t, set(f.KeySets).find) })
	}
	if !*update {
		return
	}
	was, err := filepath.Glob("testdata/*.json")
	require.NoError(t, err)
	for _, name := range was {
		if name != deviceFile {
			require.NoError(t, os.Remove(name))
		}
	}
	for _, c := range f.Cases {
		require.NoError(t, os.WriteFile(filepath.Join("testdata", c.File), []byte(c.Document+"\n"), 0o644))
	}
	b, err := json.MarshalIndent(f, "", "  ")
	require.NoError(t, err)
	require.NoError(t, os.WriteFile("testdata/cases.json", append(b, '\n'), 0o644))
}

// The files are for libraries in other languages. They were signed once and stay as they are.
func TestOpen_CasesOfTheFiles(t *testing.T) {
	b, err := os.ReadFile("testdata/cases.json")
	require.NoError(t, err)
	var f caseFile
	require.NoError(t, json.Unmarshal(b, &f))
	require.Len(t, f.Cases, len(allCases(t).Cases), "run the test with -update")
	for _, c := range f.Cases {
		t.Run(c.Name, func(t *testing.T) {
			document, err := os.ReadFile(filepath.Join("testdata", c.File))
			require.NoError(t, err)
			c.Document = string(document)
			c.run(t, set(f.KeySets).find)
		})
	}
}

func TestOpen_GivesWhatWasSealed(t *testing.T) {
	key := newPair(t)
	for _, body := range []string{`{}`, `null`, `"<\u003c&\u2028>"`, "{ \"b\" : 1.0,\n\t\"a\":1e2 }", `[9007199254740993]`} {
		p := payload()
		p.Body = []byte(body)
		c := oneCase{Document: seal(t, docType, p, key), Type: docType, Issuer: issuer, Tenant: tenant, Expect: docName,
			Now: start, Head: headOf(3, 41, key.kid)}
		x := c.expect(set{issuer: {key.jwk(t)}}.find)
		x.Person = signed.ForPerson(person)
		got, err := signed.Open(t.Context(), []byte(c.Document), x)
		require.NoError(t, err)
		require.Equal(t, p, got)
		require.Equal(t, body, string(got.Body))
	}
}

func TestOpen_NothingForgottenPasses(t *testing.T) {
	key := newPair(t)
	document := seal(t, docType, payload(), key)
	whole := func() signed.Expect {
		return signed.Expect{Type: docType, Issuer: issuer, Tenant: tenant, Person: signed.ForPerson(person), Name: docName,
			Now: time.Unix(start, 0), Keys: set{issuer: {key.jwk(t)}}.find, OnCluster: &signed.Cluster{Head: []byte(headOf(3, 41, key.kid))}}
	}
	_, err := signed.Open(t.Context(), []byte(document), whole())
	require.NoError(t, err)
	for name, forget := range map[string]func(*signed.Expect){
		"type":                   func(x *signed.Expect) { x.Type = "" },
		"issuer":                 func(x *signed.Expect) { x.Issuer = "" },
		"tenant":                 func(x *signed.Expect) { x.Tenant = "" },
		"name":                   func(x *signed.Expect) { x.Name = "" },
		"person":                 func(x *signed.Expect) { x.Person = signed.Person{} },
		"empty person":           func(x *signed.Expect) { x.Person = signed.ForPerson("") },
		"time":                   func(x *signed.Expect) { x.Now = time.Time{} },
		"keys":                   func(x *signed.Expect) { x.Keys = nil },
		"way":                    func(x *signed.Expect) { x.OnCluster = nil },
		"one way":                func(x *signed.Expect) { x.OnDevice = &signed.Device{} },
		"type of the statements": func(x *signed.Expect) { x.Type = "odin-epoch+jws" },
	} {
		x := whole()
		forget(&x)
		got, err := signed.Open(t.Context(), []byte(document), x)
		require.Error(t, err, name)
		var refusal signed.Refusal
		require.False(t, errors.As(err, &refusal), "%s: a fault of the caller is no refusal of the document", name)
		require.Equal(t, signed.Payload{}, got, name)
	}
}

func TestOpen_TrustsNoKeyOfAnotherName(t *testing.T) {
	key, other := newPair(t), newPair(t)
	c := oneCase{Document: seal(t, docType, payload(), key), Type: docType, Issuer: issuer, Tenant: tenant, Expect: docName,
		Now: start, Head: headOf(3, 41, key.kid)}
	for want, find := range map[signed.Refusal]signed.KeyFunc{
		signed.KeyUnknown: func(context.Context, string, string) (*ecdsa.PublicKey, error) { return &other.key.PublicKey, nil },
		signed.KeysUnavailable: func(context.Context, string, string) (*ecdsa.PublicKey, error) {
			return &key.key.PublicKey, errors.New("away")
		},
	} {
		c.Refusal = want
		c.run(t, find)
	}
	c.Refusal = signed.KeyUnknown
	c.run(t, func(context.Context, string, string) (*ecdsa.PublicKey, error) { return nil, nil })
}

func TestSeal_RefusesWhatOpenWouldRefuse(t *testing.T) {
	key, other := newPair(t), newPair(t)
	for name, change := range map[string]func(*signed.Payload){
		"issuer":        func(p *signed.Payload) { p.Issuer = "" },
		"tenant":        func(p *signed.Payload) { p.Tenant = "" },
		"name":          func(p *signed.Payload) { p.Name = "" },
		"epoch 0":       func(p *signed.Payload) { p.Epoch = 0 },
		"seq below 0":   func(p *signed.Payload) { p.Seq = -1 },
		"seq too large": func(p *signed.Payload) { p.Seq = 1 << 53 },
		"no life":       func(p *signed.Payload) { p.Expires = p.IssuedAt },
		"no body":       func(p *signed.Payload) { p.Body = nil },
		"body not JSON": func(p *signed.Payload) { p.Body = []byte(`{}}`) },
		"body too deep": func(p *signed.Payload) {
			p.Body = []byte(strings.Repeat("[", 10000) + strings.Repeat("]", 10000))
		},
		"space around body": func(p *signed.Payload) { p.Body = []byte("{}\n") },
		"text not UTF-8":    func(p *signed.Payload) { p.Subject = "\xff" },
	} {
		p := payload()
		change(&p)
		_, err := signed.Seal(docType, p, key.key, key.kid)
		require.Error(t, err, name)
	}
	for _, err := range []error{
		second(signed.Seal("", payload(), key.key, key.kid)),
		second(signed.Seal("odin-epoch+jws", payload(), key.key, key.kid)),
		second(signed.Seal(docType, payload(), nil, key.kid)),
		second(signed.Seal(docType, payload(), key.key, other.kid)),
	} {
		require.Error(t, err)
	}
}

func second[T any](_ T, err error) error { return err }

func TestPackage_NeedsTheStandardLibraryOnly(t *testing.T) {
	out, err := exec.CommandContext(t.Context(), "go", "list", "-deps", "-f", "{{if not .Standard}}{{.ImportPath}}{{end}}", ".").Output()
	require.NoError(t, err)
	require.Equal(t, "github.com/iRavenIO/odin/pkg/signed", strings.TrimSpace(string(out)))
}
