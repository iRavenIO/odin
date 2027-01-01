package signed_test

import (
	"context"
	"crypto/ecdsa"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/iRavenIO/odin/pkg/signed"
)

const (
	recordType = "thing-record+jws"
	recordDir  = "testdata/records"
	recordBody = `{"published_by": "usr_a",  "digest":"sha256:<é&>", "n":2.50}`
)

func base64url(text string) string { return base64.RawURLEncoding.EncodeToString([]byte(text)) }

func record() signed.Record {
	return signed.Record{Issuer: issuer, Tenant: tenant, Body: []byte(recordBody)}
}

func sealRecord(t *testing.T, typ string, r signed.Record, with pair) string {
	t.Helper()
	b, err := signed.SealRecord(typ, r, with.key, with.kid)
	require.NoError(t, err)
	return string(b)
}

// recordCase is a record, what a service on a cluster expects, and what comes of it. The files of testdata/records
// have the same members.
type recordCase struct {
	Name string `json:"name"`
	// File has the record.
	File   string `json:"file"`
	Record string `json:"-"`
	Type   string `json:"type"`
	Issuer string `json:"issuer"`
	Tenant string `json:"tenant"`
	// Head is the head as it was read; empty when there is none.
	Head string `json:"head"`
	// Refusal is empty for a record that opens.
	Refusal signed.Refusal `json:"refusal"`
	// Body is what a record that opens holds, byte for byte.
	Body string `json:"body,omitempty"`
}

type recordFile struct {
	KeySets map[string][]signed.JWK `json:"key_sets"`
	Cases   []recordCase            `json:"cases"`
}

func (c recordCase) expect(keys signed.KeyFunc) signed.ExpectRecord {
	return signed.ExpectRecord{Type: c.Type, Issuer: c.Issuer, Tenant: c.Tenant, Keys: keys,
		OnCluster: &signed.Cluster{Head: []byte(c.Head)}}
}

func (c recordCase) run(t *testing.T, keys signed.KeyFunc) {
	t.Helper()
	got, err := signed.OpenRecord(t.Context(), []byte(c.Record), c.expect(keys))
	if c.Refusal == "" {
		require.NoError(t, err)
		require.Equal(t, c.Body, string(got.Body))
		require.Equal(t, c.Issuer, got.Issuer)
		require.Equal(t, c.Tenant, got.Tenant)
		return
	}
	require.ErrorIs(t, err, c.Refusal)
	require.Equal(t, signed.Record{}, got, "a refused record gives nothing")
}

func allRecords(t *testing.T) recordFile {
	live, old, stranger, other := newPair(t), newPair(t), newPair(t), newPair(t)
	const otherIssuer = "https://odin.example.com/other"
	f := recordFile{KeySets: set{issuer: {old.jwk(t), live.jwk(t)}, otherIssuer: {other.jwk(t)}}}
	add := func(name, record string, refusal signed.Refusal, change ...func(*recordCase)) {
		c := recordCase{Name: name, File: strings.ReplaceAll(name, " ", "_") + ".json", Record: record, Type: recordType,
			Issuer: issuer, Tenant: tenant, Head: headOf(3, 41, live.kid), Refusal: refusal}
		if refusal == "" {
			c.Body = recordBody
		}
		for _, f := range change {
			f(&c)
		}
		f.Cases = append(f.Cases, c)
	}
	head := func(alg, kid, more string) string {
		return fmt.Sprintf(`{"alg":%q,"kid":%q,"typ":%q%s}`, alg, kid, recordType, more)
	}
	fine := sealRecord(t, recordType, record(), live)
	const text = `{"v":1,"iss":"` + issuer + `","tid":"tnt_a","body":{}}`
	var parts struct{ Payload, Protected, Signature string }
	require.NoError(t, json.Unmarshal([]byte(fine), &parts))
	join := func(payload, protected, signature string) string {
		return fmt.Sprintf(`{"payload":%q,"protected":%q,"signature":%q}`, payload, protected, signature)
	}

	add("good", fine, "")
	add("good under a head of another state", fine, "", func(c *recordCase) { c.Head = headOf(9, 0, live.kid) })

	add("no envelope", "[]", signed.Malformed)
	add("cut off", fine[:len(fine)-10], signed.Malformed)
	add("a header with crit", raw(t, head("ES256", live.kid, `,"crit":["exp"]`), text, live.key), signed.Malformed)
	add("a header without a kid", raw(t, head("ES256", "", ""), text, live.key), signed.Malformed)

	add("another type", sealRecord(t, "thing-other+jws", record(), live), signed.WrongType)
	add("a document as a record", seal(t, docType, payload(), live), signed.WrongType)
	add("algorithm none", raw(t, head("none", live.kid, ""), text, live.key), signed.WrongAlgorithm)
	add("algorithm none without a signature", join(parts.Payload,
		base64url(head("none", live.kid, "")), ""), signed.WrongAlgorithm)
	add("algorithm HS256", raw(t, head("HS256", live.kid, ""), text, live.key), signed.WrongAlgorithm)

	inside, err := json.Marshal(stranger.jwk(t))
	require.NoError(t, err)
	add("a key that is only in the record", raw(t, head("ES256", stranger.kid, `,"jwk":`+string(inside)), text, stranger.key),
		signed.KeyUnknown)
	add("a key of another issuer", sealRecord(t, recordType, record(), other), signed.KeyUnknown)

	add("signed by another key", raw(t, head("ES256", live.kid, ""), text, stranger.key), signed.WrongSignature)
	add("another payload", join(base64url(text), parts.Protected, parts.Signature), signed.WrongSignature)

	add("another version", raw(t, head("ES256", live.kid, ""), strings.Replace(text, `"v":1`, `"v":2`, 1), live.key),
		signed.WrongVersion)
	add("no version", raw(t, head("ES256", live.kid, ""), strings.Replace(text, `"v":1,`, ``, 1), live.key), signed.Malformed)
	add("no body", raw(t, head("ES256", live.kid, ""), strings.Replace(text, `,"body":{}`, ``, 1), live.key), signed.Malformed)
	add("the payload of a document", raw(t, head("ES256", live.kid, ""),
		fmt.Sprintf(`{"v":1,"iss":%q,"tid":"tnt_a","name":"main","epoch":3,"seq":41,"iat":%d,"exp":%d,"body":{}}`, issuer, start,
			start+day), live.key), signed.Malformed)
	add("an expiry", raw(t, head("ES256", live.kid, ""), strings.Replace(text, `,"body"`, `,"exp":1,"body"`, 1), live.key),
		signed.Malformed)

	add("another issuer", sealRecord(t, recordType, signed.Record{Issuer: otherIssuer, Tenant: tenant, Body: []byte(`{}`)}, live),
		signed.WrongIssuer)
	add("another tenant", sealRecord(t, recordType, signed.Record{Issuer: issuer, Tenant: "tnt_b", Body: []byte(`{}`)}, live),
		signed.WrongTenant)

	add("no head", fine, signed.HeadMissing, func(c *recordCase) { c.Head = "" })
	add("a head of another form", fine, signed.HeadMissing, func(c *recordCase) { c.Head = `{"v":2,"epoch":3,"seq":41,"kid":"x"}` })
	add("a key that is published and not the live one", sealRecord(t, recordType, record(), old), signed.Stale)
	add("a head of the key before", fine, signed.Stale, func(c *recordCase) { c.Head = headOf(2, 7, old.kid) })
	return f
}

func TestOpenRecord_EachStep(t *testing.T) {
	f := allRecords(t)
	for _, c := range f.Cases {
		t.Run(c.Name, func(t *testing.T) { c.run(t, set(f.KeySets).find) })
	}
	if !*update {
		return
	}
	require.NoError(t, os.RemoveAll(recordDir))
	require.NoError(t, os.MkdirAll(recordDir, 0o755))
	for _, c := range f.Cases {
		require.NoError(t, os.WriteFile(filepath.Join(recordDir, c.File), []byte(c.Record+"\n"), 0o644))
	}
	b, err := json.MarshalIndent(f, "", "  ")
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(recordDir, "cases.json"), append(b, '\n'), 0o644))
}

// The files are for libraries in other languages. They were signed once and stay as they are.
func TestOpenRecord_CasesOfTheFiles(t *testing.T) {
	b, err := os.ReadFile(filepath.Join(recordDir, "cases.json"))
	require.NoError(t, err)
	var f recordFile
	require.NoError(t, json.Unmarshal(b, &f))
	require.Len(t, f.Cases, len(allRecords(t).Cases), "run the test with -update")
	for _, c := range f.Cases {
		t.Run(c.Name, func(t *testing.T) {
			record, err := os.ReadFile(filepath.Join(recordDir, c.File))
			require.NoError(t, err)
			c.Record = strings.TrimSuffix(string(record), "\n")
			c.run(t, set(f.KeySets).find)
		})
	}
}

func TestOpenRecord_NothingForgottenPasses(t *testing.T) {
	live := newPair(t)
	keys := set{issuer: {live.jwk(t)}}.find
	fine := []byte(sealRecord(t, recordType, record(), live))
	whole := func() signed.ExpectRecord {
		return signed.ExpectRecord{Type: recordType, Issuer: issuer, Tenant: tenant, Keys: keys,
			OnCluster: &signed.Cluster{Head: []byte(headOf(1, 0, live.kid))}}
	}
	_, err := signed.OpenRecord(t.Context(), fine, whole())
	require.NoError(t, err)
	marks, err := signed.NewFileMarks(t.TempDir())
	require.NoError(t, err)
	beside := func() *signed.Beside {
		return &signed.Beside{Marks: marks, Type: docType, Name: docName, Person: signed.ForPerson(person)}
	}
	for name, forget := range map[string]func(*signed.ExpectRecord){
		"the type":               func(x *signed.ExpectRecord) { x.Type = "" },
		"the type of statements": func(x *signed.ExpectRecord) { x.Type = "odin-epoch+jws" },
		"the issuer":             func(x *signed.ExpectRecord) { x.Issuer = "" },
		"the tenant":             func(x *signed.ExpectRecord) { x.Tenant = "" },
		"the keys":               func(x *signed.ExpectRecord) { x.Keys = nil },
		"both ways":              func(x *signed.ExpectRecord) { x.OnDevice = beside() },
		"no way":                 func(x *signed.ExpectRecord) { x.OnCluster = nil },
		"the marks":              func(x *signed.ExpectRecord) { x.OnCluster, x.OnDevice = nil, beside(); x.OnDevice.Marks = nil },
		"the type of the mark":   func(x *signed.ExpectRecord) { x.OnCluster, x.OnDevice = nil, beside(); x.OnDevice.Type = "" },
		"the name of the mark":   func(x *signed.ExpectRecord) { x.OnCluster, x.OnDevice = nil, beside(); x.OnDevice.Name = "" },
		"the person of the mark": func(x *signed.ExpectRecord) {
			x.OnCluster, x.OnDevice = nil, beside()
			x.OnDevice.Person = signed.Person{}
		},
		"an empty person of that": func(x *signed.ExpectRecord) {
			x.OnCluster, x.OnDevice = nil, beside()
			x.OnDevice.Person = signed.ForPerson("")
		},
	} {
		x := whole()
		forget(&x)
		got, err := signed.OpenRecord(t.Context(), fine, x)
		require.Error(t, err, name)
		var refusal signed.Refusal
		require.NotErrorAs(t, err, &refusal, "%s: it is the caller's mistake, and no refusal of the record", name)
		require.Equal(t, signed.Record{}, got, name)
	}
}

func TestSealRecord_RefusesWhatOpenRecordWouldRefuse(t *testing.T) {
	live := newPair(t)
	for name, change := range map[string]func(*signed.Record){
		"no issuer":            func(r *signed.Record) { r.Issuer = "" },
		"no tenant":            func(r *signed.Record) { r.Tenant = "" },
		"no body":              func(r *signed.Record) { r.Body = nil },
		"a body with space":    func(r *signed.Record) { r.Body = []byte(" {}") },
		"a body that is cut":   func(r *signed.Record) { r.Body = []byte(`{"a":`) },
		"two values as one":    func(r *signed.Record) { r.Body = []byte(`{},"exp":1,"x":{}`) },
		"an issuer of no text": func(r *signed.Record) { r.Issuer = "\xff" },
	} {
		r := record()
		change(&r)
		b, err := signed.SealRecord(recordType, r, live.key, live.kid)
		require.Error(t, err, name)
		require.Nil(t, b, name)
	}
	for _, typ := range []string{"", "odin-epoch+jws"} {
		_, err := signed.SealRecord(typ, record(), live.key, live.kid)
		require.Error(t, err)
	}
	_, err := signed.SealRecord(recordType, record(), live.key, newPair(t).kid)
	require.Error(t, err, "a kid of another key")
	_, err = signed.SealRecord(recordType, record(), nil, live.kid)
	require.Error(t, err)
}

// A device opens a record with the key of the epoch in the mark of a document that it took.
func TestOpenRecord_OnADevice(t *testing.T) {
	p, d := newProduct(t), newDevice(t)
	expect := func(who string) signed.ExpectRecord {
		with := signed.ForPerson(who)
		return signed.ExpectRecord{Type: recordType, Issuer: issuer, Tenant: tenant,
			Keys: func(ctx context.Context, issuer, kid string) (*ecdsa.PublicKey, error) {
				return set{issuer: d.keys}.find(ctx, issuer, kid)
			},
			OnDevice: &signed.Beside{Marks: d.marks, Type: docType, Name: docName, Person: with}}
	}
	open := func(record string) error {
		d.see(p)
		got, err := signed.OpenRecord(t.Context(), []byte(record), expect(person))
		if err != nil {
			require.Equal(t, signed.Record{}, got)
			return err
		}
		require.Equal(t, recordBody, string(got.Body))
		return nil
	}
	first := p.live
	one := sealRecord(t, recordType, record(), first)
	require.ErrorIs(t, open(one), signed.NothingHeld, "before the device took a document")

	require.NoError(t, d.open(p, p.document(0, start), start))
	asked := d.asked
	require.NoError(t, open(one))
	d.restart()
	require.NoError(t, open(one), "from the file of the mark")
	require.Equal(t, asked, d.asked, "a record needs no network")
	d.see(p)
	_, err := signed.OpenRecord(t.Context(), []byte(one), expect("usr_b"))
	require.ErrorIs(t, err, signed.NothingHeld, "the mark of another person")

	// A planned change: the key before stays published, and its records end all the same.
	p.begin(signed.Changed, 2)
	two := sealRecord(t, recordType, record(), p.live)
	require.ErrorIs(t, open(two), signed.Stale, "the device has not taken a document of the new epoch yet")
	require.NoError(t, open(one))
	require.NoError(t, d.open(p, p.document(0, start+1), start+1))
	require.NoError(t, open(two))
	require.ErrorIs(t, open(one), signed.Stale, "a key that is still published, under a mark of a newer epoch")

	// A stolen key: the device learns of the new epoch from a document of it that it does not take.
	stolen := p.live
	p.begin(signed.Stolen, 3)
	require.ErrorIs(t, d.open(p, p.document(0, start+3), start+9*day), signed.Expired)
	d.keys = append(d.keys, stolen.jwk(t))
	_, err = signed.OpenRecord(t.Context(), []byte(two), expect(person))
	require.ErrorIs(t, err, signed.EpochEnded, "the epoch of the mark has ended, and nothing of the new one is held")
	require.NoError(t, d.open(p, p.document(0, start+3), start+3))
	three := sealRecord(t, recordType, record(), p.live)
	require.NoError(t, open(three))
	d.keys = append(d.keys, stolen.jwk(t))
	_, err = signed.OpenRecord(t.Context(), []byte(two), expect(person))
	require.ErrorIs(t, err, signed.Stale)

	// A mark that was changed by hand gives no key.
	for _, name := range files(t, d.dir) {
		b, err := os.ReadFile(name)
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(name, []byte(strings.Replace(string(b), `"seq":0`, `"seq":5`, 1)), 0o600))
	}
	d.restart()
	require.ErrorIs(t, open(three), signed.MarkUnavailable)

	note, err := signed.ForgetMark(t.Context(), d.marks, issuer, time.Unix(start, 0))
	require.NoError(t, err)
	require.Equal(t, issuer, note.Issuer)
	require.ErrorIs(t, open(three), signed.NothingHeld, "after the marks were removed")
}
