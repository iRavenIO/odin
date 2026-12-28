package signed_test

import (
	"context"
	"crypto/ecdsa"
	"encoding/base64"
	"encoding/json"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/iRavenIO/odin/pkg/signed"
)

const deviceFile = "testdata/device.json"

// product is an issuer with its epochs.
type product struct {
	t      *testing.T
	epoch  int64
	live   pair
	List   []json.RawMessage
	keys   []signed.JWK
	issuer string
	tenant string
}

func newProduct(t *testing.T) *product {
	p := &product{t: t, issuer: issuer, tenant: tenant}
	p.begin(signed.First, 1)
	return p
}

// begin starts an epoch. The old key stays published after a planned change only.
func (p *product) begin(reason signed.Reason, epoch int64) {
	p.t.Helper()
	next, old := newPair(p.t), p.live
	var signer *ecdsa.PrivateKey
	if reason == signed.Changed {
		signer = old.key
	} else {
		p.keys = nil
	}
	p.List = append(p.List, p.state(reason, epoch, old.kid, next.key, signer))
	p.keys = append(p.keys, next.jwk(p.t))
	p.epoch, p.live = epoch, next
}

func (p *product) state(reason signed.Reason, epoch int64, previous string, key, old *ecdsa.PrivateKey) json.RawMessage {
	p.t.Helper()
	b, err := signed.MakeStatement(signed.Statement{Issuer: p.issuer, Tenant: p.tenant, Epoch: epoch, Reason: reason,
		At: start, Previous: previous}, key, old)
	require.NoError(p.t, err)
	return b
}

func (p *product) document(seq, iat int64, change ...func(*signed.Payload)) json.RawMessage {
	p.t.Helper()
	return p.by(p.live, seq, iat, change...)
}

func (p *product) by(key pair, seq, iat int64, change ...func(*signed.Payload)) json.RawMessage {
	p.t.Helper()
	d := payload()
	d.Issuer, d.Tenant, d.Epoch, d.Seq, d.IssuedAt, d.Expires = p.issuer, p.tenant, p.epoch, seq, iat, iat+3*day
	for _, f := range change {
		f(&d)
	}
	return json.RawMessage(seal(p.t, docType, d, key))
}

// step is one thing that happens on a device. The file for other languages has the same members.
type step struct {
	// Do is open, held, forget or restart, which is a new store on the same files.
	Do       string          `json:"do"`
	Document json.RawMessage `json:"document,omitempty"`
	// Statements and Keys are what the issuer publishes at this moment.
	Statements []json.RawMessage `json:"statements"`
	Keys       []signed.JWK      `json:"keys"`
	Person     string            `json:"person"`
	Now        int64             `json:"now"`
	Refusal    signed.Refusal    `json:"refusal"`
	// Seq is the seq of the document that is held after held.
	Seq int64 `json:"seq,omitempty"`
	// ExpiredSince is 0 while the held document holds.
	ExpiredSince int64 `json:"expired_since,omitempty"`
	// Jumped says that the clock's jump is reported.
	Jumped bool `json:"jumped"`
}

type story struct {
	Name  string `json:"name"`
	Steps []step `json:"steps"`
}

type stories struct {
	Type    string  `json:"type"`
	Issuer  string  `json:"issuer"`
	Tenant  string  `json:"tenant"`
	Name    string  `json:"expected_name"`
	Stories []story `json:"stories"`
}

// device is a device of one test.
type device struct {
	t      *testing.T
	dir    string
	marks  signed.Marks
	keys   []signed.JWK
	list   []json.RawMessage
	rule   signed.Rule
	jumped bool
	asked  int
}

func newDevice(t *testing.T) *device {
	d := &device{t: t, dir: t.TempDir(), rule: signed.NoRule}
	d.restart()
	return d
}

func (d *device) restart() {
	marks, err := signed.NewFileMarks(d.dir)
	require.NoError(d.t, err)
	d.marks = marks
}

func (d *device) expect(person string, now int64) signed.Expect {
	who := signed.ForPerson(person)
	if person == "" {
		who = signed.NoPerson()
	}
	return signed.Expect{Type: docType, Issuer: issuer, Tenant: tenant, Person: who, Name: docName, Now: time.Unix(now, 0),
		Keys: func(ctx context.Context, issuer, kid string) (*ecdsa.PublicKey, error) {
			return set{issuer: d.keys}.find(ctx, issuer, kid)
		},
		OnDevice: &signed.Device{Marks: d.marks, Rule: d.rule,
			Epochs: func(_ context.Context, from string) ([]byte, error) {
				require.Equal(d.t, issuer, from)
				d.asked++
				if d.list == nil {
					return nil, errors.New("away")
				}
				return json.Marshal(map[string]any{"statements": d.list})
			},
			ClockJumped: func(_, _ time.Time) { d.jumped = true }}}
}

func (d *device) see(p *product) { d.keys, d.list = p.keys, p.List }

func (d *device) open(p *product, document []byte, now int64) error {
	d.see(p)
	got, err := signed.Open(d.t.Context(), document, d.expect(person, now))
	if err != nil {
		require.Equal(d.t, signed.Payload{}, got, "a refused document gives nothing")
	}
	return err
}

func (s step) run(d *device) {
	t := d.t
	t.Helper()
	d.keys, d.list, d.jumped = s.Keys, s.Statements, false
	var err error
	switch s.Do {
	case "open":
		var got signed.Payload
		got, err = signed.Open(t.Context(), s.Document, d.expect(s.Person, s.Now))
		if err != nil {
			require.Equal(t, signed.Payload{}, got)
		} else {
			require.Equal(t, s.Person, got.Subject)
		}
	case "held":
		var h signed.HeldDocument
		h, err = signed.Held(t.Context(), d.expect(s.Person, s.Now))
		if err != nil {
			require.Equal(t, signed.HeldDocument{}, h)
			break
		}
		require.Equal(t, s.Seq, h.Payload.Seq)
		require.Equal(t, s.Person, h.Payload.Subject)
		require.Equal(t, s.ExpiredSince != 0, !h.ExpiredSince.IsZero())
		if s.ExpiredSince != 0 {
			require.Equal(t, s.ExpiredSince, h.ExpiredSince.Unix())
		}
	case "forget":
		_, err = signed.ForgetMark(t.Context(), d.marks, issuer, time.Unix(s.Now, 0))
	case "restart":
		d.restart()
	default:
		t.Fatal("unknown step " + s.Do)
	}
	if s.Refusal == "" {
		require.NoError(t, err)
	} else {
		require.ErrorIs(t, err, s.Refusal)
	}
	require.Equal(t, s.Jumped, d.jumped, "the clock's jump")
}

// teller writes a story step by step.
type teller struct {
	*product
	story *story
}

func (w teller) add(do string, document json.RawMessage, now int64, refusal signed.Refusal, change ...func(*step)) {
	s := step{Do: do, Document: document, Statements: append([]json.RawMessage{}, w.List...), Keys: append([]signed.JWK{}, w.keys...),
		Person: person, Now: now, Refusal: refusal}
	for _, f := range change {
		f(&s)
	}
	w.story.Steps = append(w.story.Steps, s)
}

func (w teller) open(document json.RawMessage, now int64, refusal signed.Refusal, change ...func(*step)) {
	w.add("open", document, now, refusal, change...)
}

func (w teller) held(now, seq, since int64, change ...func(*step)) {
	w.add("held", nil, now, "", append([]func(*step){func(s *step) { s.Seq, s.ExpiredSince = seq, since }}, change...)...)
}

func jumped(s *step) { s.Jumped = true }

func as(person string) func(*step) { return func(s *step) { s.Person = person } }

func allStories(t *testing.T) stories {
	out := stories{Type: docType, Issuer: issuer, Tenant: tenant, Name: docName}
	tell := func(name string, f func(w teller)) {
		s := story{Name: name}
		f(teller{newProduct(t), &s})
		out.Stories = append(out.Stories, s)
	}
	const later = start + 900

	tell("older is refused, also after a restart", func(w teller) {
		w.open(w.document(5, start), start, "")
		w.open(w.document(7, later), later, "")
		w.open(w.document(7, later), later, "")
		w.open(w.document(7, later+1), later+1, "")
		w.open(w.document(6, later+5), later+5, signed.OlderSeq)
		w.open(w.document(7, later), later+5, signed.OlderTime)
		w.add("restart", nil, later, "")
		w.open(w.document(6, later+5), later+5, signed.OlderSeq)
		w.open(w.document(8, later+5), later+5, "")
	})
	tell("an older epoch", func(w teller) {
		old := w.document(5, start)
		w.open(old, start, "")
		w.begin(signed.Changed, 2)
		w.open(w.document(0, later), later, "")
		w.open(old, later, signed.OlderEpoch)
	})
	tell("the first document of a device comes from the newest epoch only", func(w teller) {
		old := w.document(5, start)
		thief := w.live
		w.begin(signed.Changed, 2)
		w.open(old, start, signed.OlderEpoch)
		w.open(w.by(thief, 9, start), start, signed.WrongEpochKey)
		w.open(w.document(0, start), start, "")
	})
	tell("the old key writes the new epoch", func(w teller) {
		w.open(w.document(5, start), start, "")
		thief := w.live
		w.begin(signed.Changed, 2)
		w.open(w.by(thief, 9, later), later, signed.WrongEpochKey)
		w.open(w.document(1, later), later, "")
		w.open(w.by(thief, 9, later), later, signed.WrongEpochKey)
	})
	tell("a higher epoch than the issuer publishes", func(w teller) {
		w.open(w.document(5, start), start, "")
		w.open(w.document(6, start, func(p *signed.Payload) { p.Epoch = 2 }), start, signed.EpochUnpublished)
		w.held(start, 5, 0)
	})
	tell("the statements cannot be read", func(w teller) {
		away := func(s *step) { s.Statements = nil }
		w.open(w.document(5, start), start, signed.ChainUnavailable, away)
		w.open(w.document(5, start), start, "")
		w.open(w.document(6, start), start, "", away)
		w.begin(signed.Changed, 2)
		w.open(w.document(0, start), start, signed.ChainUnavailable, away)
	})
	tell("two epochs behind, one step changed and one stolen", func(w teller) {
		w.open(w.document(5, start), start, "")
		w.begin(signed.Changed, 2)
		w.begin(signed.Stolen, 3)
		w.open(w.document(0, later), later, "")
		w.held(later, 0, 0)
	})
	tell("a changed step that another key signed", func(w teller) {
		w.open(w.document(5, start), start, "")
		known := w.live
		w.begin(signed.Changed, 2)
		// The statement names the key of the device and is signed by another one under its kid.
		w.List[1] = forged(t, w.product, known.kid, newPair(t))
		w.begin(signed.Stolen, 3)
		w.open(w.document(0, later), later, signed.ChainOldKeyMissing)
		w.held(later, 5, 0)
	})
	tell("a changed step without the old signature", func(w teller) {
		w.open(w.document(5, start), start, "")
		w.begin(signed.Changed, 2)
		var s map[string]any
		require.NoError(t, json.Unmarshal(w.List[1], &s))
		s["signatures"] = s["signatures"].([]any)[:1]
		b, err := json.Marshal(s)
		require.NoError(t, err)
		w.List[1] = b
		w.open(w.document(0, later), later, signed.ChainOldKeyMissing)
	})
	for _, c := range []struct {
		reason  signed.Reason
		refusal signed.Refusal
	}{{signed.Restored, ""}, {signed.Changed, signed.ChainGap}, {signed.Stolen, signed.ChainGap}, {signed.Lost, signed.ChainGap}} {
		tell("a gap before "+string(c.reason), func(w teller) {
			w.open(w.document(5, start), start, "")
			w.begin(c.reason, 10)
			w.open(w.document(0, later), later, c.refusal)
		})
	}
	tell("a backup from before the epoch of the device", func(w teller) {
		first := w.live
		w.begin(signed.Stolen, 2)
		w.begin(signed.Changed, 3)
		w.open(w.document(5, start), start, "")
		// The database is back at epoch 1, and the owner names the epoch of the device.
		w.List, w.live = w.List[:1], first
		w.begin(signed.Restored, 4)
		w.open(w.document(0, later), later, "")
		w.begin(signed.Changed, 5)
		w.open(w.document(0, later), later, "")
	})
	tell("a backup and an epoch without the reason restored", func(w teller) {
		first := w.live
		w.begin(signed.Stolen, 2)
		w.open(w.document(5, start), start, "")
		w.List, w.live = w.List[:1], first
		w.begin(signed.Stolen, 2)
		w.open(w.document(6, later), later, signed.WrongEpochKey)
		w.begin(signed.Stolen, 3)
		w.open(w.document(0, later), later, signed.ChainWrongPrevious)
	})
	tell("a false document with a huge seq", func(w teller) {
		w.open(w.document(5, start), start, "")
		w.open(w.document(1<<53-1, start), start, "")
		w.open(w.document(6, later), later, signed.OlderSeq)
		w.begin(signed.Stolen, 2)
		w.open(w.document(0, later), later, "")
	})
	tell("a statement of another issuer or tenant", func(w teller) {
		w.open(w.document(5, start), start, "")
		for _, change := range []func(*product){func(p *product) { p.issuer += "x" }, func(p *product) { p.tenant += "x" }} {
			known := w.List
			foreign := *w.product
			change(&foreign)
			foreign.List = append([]json.RawMessage{}, known...)
			foreign.begin(signed.Changed, 2)
			w.List = foreign.List
			keys := append([]signed.JWK{}, w.keys...)
			w.keys = foreign.keys
			w.open(w.by(foreign.live, 0, later, func(p *signed.Payload) { p.Epoch = 2 }), later, signed.ChainForeign)
			w.List, w.keys = known, keys
		}
	})
	tell("a list that is no chain", func(w teller) {
		good := w.List
		for refusal, lists := range map[signed.Refusal][][]json.RawMessage{
			signed.ChainMalformed:      {{}, {json.RawMessage(`{}`)}, {json.RawMessage(`5`)}},
			signed.ChainWrongType:      {{retype(t, w.product, docType)}},
			signed.ChainWrongSignature: {{unsigned(t, good[0])}},
			signed.ChainGap:            {{good[0], good[0]}, {w.state(signed.Stolen, 1, "x", w.live.key, nil)}},
		} {
			for _, list := range lists {
				w.open(w.document(5, start), start, refusal, func(s *step) { s.Statements = list })
			}
		}
	})
	tell("the clock is set back", func(w teller) {
		short := func(p *signed.Payload) { p.Expires = p.IssuedAt + 100 }
		w.open(w.document(5, start, short), start, "")
		w.open(w.document(6, later, short), later, "")
		// The device's clock says that the document of seq 7 is still good; the one it took says that it is not.
		w.open(w.document(7, start, short), start+50, signed.Expired, jumped)
		w.held(start, 6, 0, jumped)
		w.held(later+100, 6, later+100)
		w.open(w.document(6, later, short), start, "", jumped)
	})
	tell("the clock stood in the future", func(w teller) {
		w.open(w.document(5, start), start, "")
		w.open(w.document(6, start), start+1000*day, signed.Expired)
		w.held(start+1000*day, 5, start+3*day)
		w.held(start, 5, 0)
		w.open(w.document(6, start), start, "")
	})
	tell("a document of the future", func(w teller) {
		w.open(w.document(5, start+61), start, signed.FromTheFuture)
		w.open(w.document(5, start+60), start, "")
		w.held(start, 5, 0, jumped)
	})
	tell("expired documents are held and new ones are refused", func(w teller) {
		w.add("held", nil, start, signed.NothingHeld)
		w.open(w.document(5, start), start, "")
		w.held(start+3*day-1, 5, 0)
		w.held(start+3*day, 5, start+3*day)
		w.open(w.document(6, start), start+3*day, signed.Expired)
		w.held(start+9*day, 5, start+3*day)
	})
	tell("false documents carry the time forward", func(w teller) {
		w.open(w.document(5, start), start, "")
		w.open(w.document(5, start+60), start, "")
		w.open(w.document(5, start+61), start, signed.FromTheFuture, jumped)
		w.open(w.document(5, start+120), start, signed.FromTheFuture, jumped)
		w.open(w.document(5, start+60), start, "", jumped)
	})
	for name, f := range map[string]func(w teller) (json.RawMessage, int64, signed.Refusal){
		"expired": func(w teller) (json.RawMessage, int64, signed.Refusal) {
			return w.document(0, start), start + 3*day, signed.Expired
		},
		"of the future": func(w teller) (json.RawMessage, int64, signed.Refusal) {
			return w.document(0, later+100), later, signed.FromTheFuture
		},
		"by another key": func(w teller) (json.RawMessage, int64, signed.Refusal) {
			other := newPair(t)
			w.keys = append(w.keys, other.jwk(t))
			return w.by(other, 0, later), later, signed.WrongEpochKey
		},
		"above the published epoch": func(w teller) (json.RawMessage, int64, signed.Refusal) {
			return w.document(0, later, func(p *signed.Payload) { p.Epoch = 3 }), later, signed.EpochUnpublished
		},
	} {
		tell("an epoch after a stolen key stays known when the document was refused, "+name, func(w teller) {
			w.open(w.document(5, start), start, "")
			false99, stolen := w.document(99, start), w.live.jwk(t)
			w.begin(signed.Stolen, 2)
			good := w.document(0, later)
			document, now, refusal := f(w)
			w.open(document, now, refusal)
			w.keys = append(w.keys, stolen)
			w.open(false99, later, signed.OlderEpoch)
			w.add("held", nil, later, signed.EpochEnded)
			w.add("restart", nil, later, "")
			w.open(false99, later, signed.OlderEpoch)
			w.open(good, later, "")
			w.held(later, 0, 0)
		})
	}
	tell("two people on one device", func(w teller) {
		w.open(w.document(5, start), start, "")
		w.add("held", nil, start, signed.NothingHeld, as("usr_b"))
		w.open(w.document(5, start), start, signed.WrongPerson, as("usr_b"))
		w.open(w.document(2, start, func(p *signed.Payload) { p.Subject = "usr_b" }), start, "", as("usr_b"))
		w.held(start, 5, 0)
		w.held(start, 2, 0, as("usr_b"))
	})
	tell("the mark is forgotten", func(w teller) {
		w.open(w.document(5, start), start, "")
		w.add("forget", nil, start, "")
		w.add("held", nil, start, signed.NothingHeld)
		w.add("forget", nil, start, "")
		w.open(w.document(1, start), start, "")
		w.open(w.document(0, start), start, signed.OlderSeq)
	})
	return out
}

// forged is the statement of the last epoch, whose second signature another key made under the kid of the old one.
func forged(t *testing.T, p *product, kid string, by pair) json.RawMessage {
	t.Helper()
	var s struct {
		Payload    string           `json:"payload"`
		Signatures []map[string]any `json:"signatures"`
	}
	require.NoError(t, json.Unmarshal(p.List[len(p.List)-1], &s))
	body, err := base64.RawURLEncoding.DecodeString(s.Payload)
	require.NoError(t, err)
	var again map[string]any
	require.NoError(t, json.Unmarshal([]byte(raw(t, fmt.Sprintf(`{"alg":"ES256","kid":%q,"typ":"odin-epoch+jws"}`, kid), string(body), by.key)), &again))
	s.Signatures[1] = map[string]any{"protected": again["protected"], "signature": again["signature"]}
	b, err := json.Marshal(s)
	require.NoError(t, err)
	return b
}

// retype is the first statement, signed anew under another type.
func retype(t *testing.T, p *product, typ string) json.RawMessage {
	t.Helper()
	var s map[string]any
	require.NoError(t, json.Unmarshal(p.List[0], &s))
	body, err := base64.RawURLEncoding.DecodeString(s["payload"].(string))
	require.NoError(t, err)
	var again map[string]any
	require.NoError(t, json.Unmarshal([]byte(raw(t, fmt.Sprintf(`{"alg":"ES256","kid":%q,"typ":%q}`, p.live.kid, typ), string(body), p.live.key)), &again))
	b, err := json.Marshal(map[string]any{"payload": again["payload"], "signatures": []any{map[string]any{"protected": again["protected"], "signature": again["signature"]}}})
	require.NoError(t, err)
	return b
}

// unsigned is a statement whose signature belongs to something else.
func unsigned(t *testing.T, statement json.RawMessage) json.RawMessage {
	t.Helper()
	var s map[string]any
	require.NoError(t, json.Unmarshal(statement, &s))
	s["signatures"].([]any)[0].(map[string]any)["signature"] = base64.RawURLEncoding.EncodeToString(make([]byte, 64))
	b, err := json.Marshal(s)
	require.NoError(t, err)
	return b
}

func tellAll(t *testing.T, all stories) {
	for _, s := range all.Stories {
		t.Run(s.Name, func(t *testing.T) {
			d := newDevice(t)
			for i, step := range s.Steps {
				if !t.Run(fmt.Sprintf("%d %s", i+1, step.Do), func(t *testing.T) { d.t = t; step.run(d) }) {
					return
				}
			}
		})
	}
}

func TestDevice_Stories(t *testing.T) {
	all := allStories(t)
	tellAll(t, all)
	if *update {
		b, err := json.MarshalIndent(all, "", " ")
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(deviceFile, append(b, '\n'), 0o644))
	}
}

func TestDevice_StoriesOfTheFile(t *testing.T) {
	b, err := os.ReadFile(deviceFile)
	require.NoError(t, err)
	var all stories
	require.NoError(t, json.Unmarshal(b, &all))
	require.Len(t, all.Stories, len(allStories(t).Stories), "run the test with -update")
	tellAll(t, all)
}

func TestDevice_NothingForgottenPasses(t *testing.T) {
	p, d := newProduct(t), newDevice(t)
	document := p.document(5, start)
	d.see(p)
	for name, forget := range map[string]func(*signed.Device){
		"rule":   func(o *signed.Device) { o.Rule = nil },
		"marks":  func(o *signed.Device) { o.Marks = nil },
		"epochs": func(o *signed.Device) { o.Epochs = nil },
		"clock":  func(o *signed.Device) { o.ClockJumped = nil },
	} {
		x := d.expect(person, start)
		forget(x.OnDevice)
		_, err := signed.Open(t.Context(), document, x)
		require.Error(t, err, name)
		_, err = signed.Held(t.Context(), x)
		require.Error(t, err, name)
	}
	x := d.expect(person, start)
	x.OnDevice, x.OnCluster = nil, &signed.Cluster{}
	_, err := signed.Held(t.Context(), x)
	require.Error(t, err)
	require.Zero(t, d.asked)
}

func TestDevice_TheProductsRule(t *testing.T) {
	p, d := newProduct(t), newDevice(t)
	var seen []string
	d.rule = func(held, fresh jsontext.Value) error {
		seen = append(seen, string(held)+">"+string(fresh))
		if strings.Contains(string(fresh), "bad") {
			return errors.New("a part is missing")
		}
		return nil
	}
	body := func(s string) func(*signed.Payload) {
		return func(p *signed.Payload) { p.Body = jsontext.Value(s) }
	}
	require.NoError(t, d.open(p, p.document(5, start, body(`"a"`)), start))
	err := d.open(p, p.document(6, start+10, body(`"bad"`)), start+10)
	require.ErrorIs(t, err, signed.RefusedByRule)
	require.ErrorContains(t, err, "a part is missing")
	h, err := signed.Held(t.Context(), d.expect(person, start))
	require.NoError(t, err, "the mark is as before: no jump of the clock, no higher seq")
	require.EqualValues(t, 5, h.Payload.Seq)
	require.False(t, d.jumped)
	require.ErrorIs(t, d.open(p, p.document(4, start+10), start+10), signed.OlderSeq)
	require.Len(t, seen, 2, "the rule comes after the package's own steps")
	require.NoError(t, d.open(p, p.document(5, start+1, body(`"b"`)), start+10))

	p.begin(signed.Changed, 2)
	require.ErrorIs(t, d.open(p, p.document(0, start+20, body(`"bad"`)), start+20), signed.RefusedByRule)
	require.NoError(t, d.open(p, p.document(0, start+20, body(`"c"`)), start+20))
	p.begin(signed.Stolen, 3)
	require.ErrorIs(t, d.open(p, p.document(0, start+30, body(`"bad"`)), start+30), signed.RefusedByRule)
	_, err = signed.Held(t.Context(), d.expect(person, start+30))
	require.ErrorIs(t, err, signed.EpochEnded, "what the device learned stays")
	require.NoError(t, d.open(p, p.document(0, start+30, body(`"d"`)), start+30))
	require.Equal(t, []string{`>"a"`, `"a">"bad"`, `"a">"b"`, `"b">"bad"`, `"b">"c"`, `>"bad"`, `>"d"`}, seen,
		"after a key was stolen nobody knows who made the held document")
}

func files(t *testing.T, dir string) []string {
	t.Helper()
	names, err := filepath.Glob(filepath.Join(dir, "*.mark"))
	require.NoError(t, err)
	return names
}

func TestDevice_AnEditedMark(t *testing.T) {
	p, d := newProduct(t), newDevice(t)
	require.NoError(t, d.open(p, p.document(5, start), start))
	mine := files(t, d.dir)
	require.Len(t, mine, 1)
	require.NoError(t, func() error {
		_, err := signed.Open(t.Context(), p.document(2, start, func(p *signed.Payload) { p.Subject = "usr_b" }), d.expect("usr_b", start))
		return err
	}())
	var theirs string
	for _, name := range files(t, d.dir) {
		if name != mine[0] {
			theirs = name
		}
	}
	first, err := os.ReadFile(mine[0])
	require.NoError(t, err)
	second, err := os.ReadFile(theirs)
	require.NoError(t, err)
	var a, b map[string]any
	require.NoError(t, json.Unmarshal(first, &a))
	require.NoError(t, json.Unmarshal(second, &b))
	write := func(change func(map[string]any)) {
		m := map[string]any{}
		for k, v := range b {
			m[k] = v
		}
		change(m)
		out, err := json.Marshal(m)
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(theirs, out, 0o600))
	}
	for name, change := range map[string]func(map[string]any){
		"the whole of the first": func(m map[string]any) {
			for k, v := range a {
				m[k] = v
			}
		},
		"the first's document": func(m map[string]any) { m["document"], m["seq"], m["iat"] = a["document"], a["seq"], a["iat"] },
		"a lower seq":          func(m map[string]any) { m["seq"] = 1 },
		"another key":          func(m map[string]any) { m["jwk"] = newPair(t).jwk(t) },
		"no document":          func(m map[string]any) { delete(m, "document") },
		"an epoch that ended":  func(m map[string]any) { m["ended"] = 1 },
		"no revision":          func(m map[string]any) { delete(m, "revision") },
		"the last revision":    func(m map[string]any) { m["revision"] = 1<<53 - 1 },
		"another form":         func(m map[string]any) { m["v"] = 2 },
		"another tenant":       func(m map[string]any) { m["tid"] = "tnt_b" },
	} {
		write(change)
		h, err := signed.Held(t.Context(), d.expect("usr_b", start))
		require.ErrorIs(t, err, signed.MarkUnavailable, name)
		require.Equal(t, signed.HeldDocument{}, h, name)
		_, err = signed.Open(t.Context(), p.document(9, start, func(p *signed.Payload) { p.Subject = "usr_b" }), d.expect("usr_b", start))
		require.ErrorIs(t, err, signed.MarkUnavailable, "%s: never as if nothing was marked", name)
	}
	require.NoError(t, os.WriteFile(theirs, nil, 0o600))
	_, err = signed.Held(t.Context(), d.expect("usr_b", start))
	require.ErrorIs(t, err, signed.MarkUnavailable)
	h, err := signed.Held(t.Context(), d.expect(person, start))
	require.NoError(t, err)
	require.EqualValues(t, 5, h.Payload.Seq)
}

func TestForgetMark_OneIssuerOnly(t *testing.T) {
	p, d := newProduct(t), newDevice(t)
	require.NoError(t, d.open(p, p.document(5, start), start))
	other := signed.Mark{Place: signed.Place{Issuer: issuer + "/other", Name: docName, Person: person}, Revision: 1, Document: []byte("x")}
	wrote, err := d.marks.Save(t.Context(), other)
	require.NoError(t, err)
	require.True(t, wrote)

	note, err := signed.ForgetMark(t.Context(), d.marks, issuer, time.Unix(start, 0))
	require.NoError(t, err)
	require.Equal(t, signed.Note{Issuer: issuer, At: time.Unix(start, 0), Marks: 1}, note)
	require.Contains(t, note.String(), issuer)
	_, err = signed.Held(t.Context(), d.expect(person, start))
	require.ErrorIs(t, err, signed.NothingHeld)
	got, err := d.marks.Load(t.Context(), other.Place)
	require.NoError(t, err)
	require.Equal(t, &other, got)
	_, err = signed.ForgetMark(t.Context(), d.marks, "", time.Unix(start, 0))
	require.Error(t, err)
}

func TestFileMarks_NeverALowerMark(t *testing.T) {
	d := newDevice(t)
	place := signed.Place{Issuer: issuer, Name: docName, Person: person}
	save := func(revision int64) bool {
		wrote, err := d.marks.Save(t.Context(), signed.Mark{Place: place, Revision: revision})
		require.NoError(t, err)
		return wrote
	}
	require.False(t, save(2))
	require.True(t, save(1))
	require.False(t, save(1))
	require.False(t, save(3))
	require.True(t, save(2))
	require.False(t, save(2))
	require.Len(t, files(t, d.dir), 1, "older files go")
}

// between does something after a mark was loaded and before it is saved.
type between struct {
	signed.Marks
	do func()
}

func (b *between) Save(ctx context.Context, m signed.Mark) (bool, error) {
	if b.do != nil {
		do := b.do
		b.do = nil
		do()
	}
	return b.Marks.Save(ctx, m)
}

func TestForgetMark_ACallFromBeforeDoesNotBringItBack(t *testing.T) {
	p, d := newProduct(t), newDevice(t)
	store := d.marks
	forget := func() {
		_, err := signed.ForgetMark(t.Context(), store, issuer, time.Unix(start, 0))
		require.NoError(t, err)
	}
	require.NoError(t, d.open(p, p.document(1<<53-1, start), start))
	d.marks = &between{store, forget}
	require.NoError(t, d.open(p, p.document(1<<53-1, start+1), start+1), "it counts as the first document")
	forget()
	require.NoError(t, d.open(p, p.document(5, start), start))
	d.marks = &between{store, func() {
		forget()
		d.marks = store
		require.NoError(t, d.open(p, p.document(50, start), start))
	}}
	require.ErrorIs(t, d.open(p, p.document(6, start), start), signed.OlderSeq)
	h, err := signed.Held(t.Context(), d.expect(person, start))
	require.NoError(t, err)
	require.EqualValues(t, 50, h.Payload.Seq)
}

func TestFileMarks_WhatADeadProgramLeft(t *testing.T) {
	p, d := newProduct(t), newDevice(t)
	require.NoError(t, d.open(p, p.document(5, start), start))
	left := filepath.Join(d.dir, "new-1")
	require.NoError(t, os.WriteFile(left, []byte("x"), 0o600))
	h, err := signed.Held(t.Context(), d.expect(person, start))
	require.NoError(t, err)
	require.EqualValues(t, 5, h.Payload.Seq)
	name := files(t, d.dir)[0]
	require.NoError(t, os.Remove(name))
	require.NoError(t, os.Symlink("nowhere", name))
	_, err = signed.Held(t.Context(), d.expect(person, start))
	require.ErrorIs(t, err, signed.MarkUnavailable, "a name without a file ends in a refusal")
	note, err := signed.ForgetMark(t.Context(), d.marks, issuer, time.Unix(start, 0))
	require.NoError(t, err)
	require.Equal(t, 1, note.Marks)
	require.NoFileExists(t, left)
	require.NoError(t, d.open(p, p.document(5, start), start))
}

func TestForgetMark_AMarkThatCannotBeRead(t *testing.T) {
	place := signed.Place{Issuer: issuer, Name: docName, Person: person}
	for _, content := range []string{"", "x", `{"v":1}`, "9999999999999999", "9007199254740991", "9007199254740989"} {
		p, d := newProduct(t), newDevice(t)
		require.NoError(t, d.open(p, p.document(5, start), start))
		before, err := d.marks.Load(t.Context(), place)
		require.NoError(t, err)
		name := files(t, d.dir)[0]
		b, err := os.ReadFile(name)
		require.NoError(t, err)
		if len(content) == 16 {
			content = strings.Replace(string(b), `"revision":1`, `"revision":`+content, 1)
		}
		require.NoError(t, os.WriteFile(name, []byte(content), 0o600))
		if !strings.Contains(content, "9007199254740989") {
			_, err = signed.Held(t.Context(), d.expect(person, start))
			require.ErrorIs(t, err, signed.MarkUnavailable, content)
			require.ErrorIs(t, d.open(p, p.document(6, start), start), signed.MarkUnavailable, content)
		}
		note, err := signed.ForgetMark(t.Context(), d.marks, issuer, time.Unix(start, 0))
		require.NoError(t, err, content)
		require.Equal(t, 1, note.Marks, content)

		before.Revision++
		wrote, err := d.marks.Save(t.Context(), *before)
		require.NoError(t, err, content)
		require.False(t, wrote, "%s: a call from before", content)
		_, err = signed.Held(t.Context(), d.expect(person, start))
		require.ErrorIs(t, err, signed.NothingHeld, content)
		for seq := range int64(4) {
			require.NoError(t, d.open(p, p.document(seq, start), start), content)
		}
		for _, want := range []int{1, 0} {
			note, err = signed.ForgetMark(t.Context(), d.marks, issuer, time.Unix(start, 0))
			require.NoError(t, err)
			require.Equal(t, want, note.Marks)
		}
	}
}

// Many programs take documents at once, each with a store of its own on the same folder.
func TestDevice_ManyAtOnceKeepTheHighest(t *testing.T) {
	p, d := newProduct(t), newDevice(t)
	d.see(p)
	const calls = 24
	var all sync.WaitGroup
	errs := make([]error, calls)
	for i := range calls {
		document := p.document(int64(i), start)
		marks, err := signed.NewFileMarks(d.dir)
		require.NoError(t, err)
		x := d.expect(person, start)
		x.OnDevice.Marks = marks
		list, err := x.OnDevice.Epochs(t.Context(), issuer)
		require.NoError(t, err)
		x.OnDevice.Epochs = func(context.Context, string) ([]byte, error) { return list, nil }
		all.Go(func() { _, errs[i] = signed.Open(context.Background(), document, x) })
	}
	all.Wait()
	for i, err := range errs {
		if err != nil {
			require.ErrorIs(t, err, signed.OlderSeq, i)
		}
	}
	require.NoError(t, errs[calls-1])
	h, err := signed.Held(t.Context(), d.expect(person, start))
	require.NoError(t, err)
	require.EqualValues(t, calls-1, h.Payload.Seq)
}

// broken is a store that cannot do one thing.
type broken struct {
	signed.Marks
	load, save error
	busy       bool
}

func (b broken) Load(ctx context.Context, p signed.Place) (*signed.Mark, error) {
	if b.load != nil {
		return nil, b.load
	}
	return b.Marks.Load(ctx, p)
}

func (b broken) Save(ctx context.Context, m signed.Mark) (bool, error) {
	if b.save != nil || b.busy {
		return false, b.save
	}
	return b.Marks.Save(ctx, m)
}

func TestDevice_AMarkThatCannotBeKeptTakesNothing(t *testing.T) {
	p, d := newProduct(t), newDevice(t)
	files := d.marks
	for _, marks := range []signed.Marks{broken{Marks: files, load: errors.New("no disk")}, broken{Marks: files, save: errors.New("full")},
		broken{Marks: files, busy: true}} {
		d.marks = marks
		require.ErrorIs(t, d.open(p, p.document(5, start), start), signed.MarkUnavailable)
	}
}

func TestReadEpochs(t *testing.T) {
	_, w, _ := reader()
	w.set("https://a.example.com/thing/.well-known/epochs", `{"statements":[]}`)
	w.set("https://b.example.com/thing/.well-known/epochs", "to https://a.example.com/thing/.well-known/epochs")
	read := signed.ReadEpochs(w.client())
	b, err := read(t.Context(), issA)
	require.NoError(t, err)
	require.Equal(t, `{"statements":[]}`, string(b))
	for _, issuer := range []string{issB, "http://a.example.com/thing", "https://c.example.com"} {
		_, err = read(t.Context(), issuer)
		require.Error(t, err, issuer)
	}
}

func TestMakeStatement_Refuses(t *testing.T) {
	key, old := newPair(t), newPair(t)
	good := signed.Statement{Issuer: issuer, Tenant: tenant, Epoch: 2, Reason: signed.Changed, At: start, Previous: old.kid}
	make := func(change func(*signed.Statement), key, old *ecdsa.PrivateKey) error {
		s := good
		change(&s)
		_, err := signed.MakeStatement(s, key, old)
		return err
	}
	same := func(*signed.Statement) {}
	reason := func(r signed.Reason) func(*signed.Statement) {
		return func(s *signed.Statement) { s.Reason = r }
	}
	require.NoError(t, make(same, key.key, old.key))
	require.NoError(t, make(reason(signed.Lost), key.key, nil))
	for name, err := range map[string]error{
		"no old key":              make(same, key.key, nil),
		"no key":                  make(same, nil, old.key),
		"old key with stolen":     make(reason(signed.Stolen), key.key, old.key),
		"another old key":         make(same, key.key, newPair(t).key),
		"the same key":            make(same, old.key, old.key),
		"unknown reason":          make(reason("tired"), key.key, nil),
		"first with a key before": make(reason(signed.First), key.key, nil),
		"no previous":             make(func(s *signed.Statement) { s.Previous = "" }, key.key, old.key),
		"no issuer":               make(func(s *signed.Statement) { s.Issuer = "" }, key.key, old.key),
		"no tenant":               make(func(s *signed.Statement) { s.Tenant = "" }, key.key, old.key),
		"epoch 0":                 make(func(s *signed.Statement) { s.Epoch = 0 }, key.key, old.key),
	} {
		require.Error(t, err, name)
	}
}
