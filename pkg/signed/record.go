package signed

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
)

// Record is a signed statement of what was: who published a thing, who checked it, the digest of its files. It is for
// no person, has no expiry and no counter, so it is no envelope. It is valid while the key that signed it is the live
// one, and no longer.
type Record struct {
	// Issuer is the base address and the product's path.
	Issuer string
	Tenant string
	// Body is the product's own. This package does not read it.
	Body jsontext.Value
}

// stated is the payload of a record as it is written, without the body.
type stated struct {
	V   *int64 `json:"v"`
	Iss string `json:"iss"`
	Tid string `json:"tid"`
}

func (r Record) check() error {
	switch {
	case r.Issuer == "" || r.Tenant == "":
		return errors.New("signed: the issuer or the tenant is empty")
	case !r.Body.IsValid() || !bare(r.Body):
		return errors.New("signed: the body is not one JSON value without space around it")
	}
	return nil
}

// SealRecord signs a record. typ is the product's name for this kind of record, and kid the thumbprint of the key. The
// body is kept byte for byte.
func SealRecord(typ string, r Record, key *ecdsa.PrivateKey, kid string) ([]byte, error) {
	if err := checkType(typ); err != nil {
		return nil, err
	}
	if err := r.check(); err != nil {
		return nil, err
	}
	v := int64(version)
	b, err := json.Marshal(stated{V: &v, Iss: r.Issuer, Tid: r.Tenant})
	if err != nil {
		return nil, errors.New("signed: the payload is not text")
	}
	// A library that writes the whole payload would write the body anew.
	b = append(bytes.TrimSuffix(b, []byte("}")), `,"body":`...)
	b = append(append(b, r.Body...), '}')
	e := envelope{Payload: encode(b)}
	// What OpenRecord would refuse is never signed.
	if _, err := readRecord(e.Payload); err != nil {
		return nil, errors.New("signed: the payload cannot be read back")
	}
	if e.Protected, e.Signature, err = sign(typ, e.Payload, key, kid); err != nil {
		return nil, err
	}
	return json.Marshal(e)
}

// readRecord reads the payload of a record. A member that a record does not have makes it malformed, so an envelope is
// never read as a record.
func readRecord(encoded string) (Record, error) {
	b, err := decode(encoded)
	if err != nil {
		return Record{}, err
	}
	var form struct {
		V *int64 `json:"v"`
	}
	if json.Unmarshal(b, &form) != nil || form.V == nil {
		return Record{}, Malformed
	}
	if *form.V != version {
		return Record{}, WrongVersion
	}
	var m struct {
		stated
		Body jsontext.Value `json:"body"`
	}
	if json.Unmarshal(b, &m, json.RejectUnknownMembers(true)) != nil {
		return Record{}, Malformed
	}
	r := Record{Issuer: m.Iss, Tenant: m.Tid, Body: m.Body}
	if r.check() != nil {
		return Record{}, Malformed
	}
	return r, nil
}

// ExpectRecord is what a place knows before it opens a record. Every member is needed, and exactly one of the ways.
type ExpectRecord struct {
	// Type is the typ of the product's records of this kind.
	Type string
	// Issuer is the base address and the product's path, from the place's own settings and never from the record.
	Issuer string
	Tenant string
	// Keys finds the issuer's public keys: the method Key of KeySets.
	Keys KeyFunc

	// OnCluster is the way of a service that can read the product's head: the key of the record must be the one that
	// the head names.
	OnCluster *Cluster
	// OnDevice is the way of a program that keeps a mark: the key of the record must be the key of the epoch in the
	// mark of a document of the same issuer that the device took.
	OnDevice *Beside
}

// Beside is the way of a device: the record stands beside a document of the same issuer, and the device took that
// document with Open. It needs no network.
type Beside struct {
	Marks Marks
	// Type, Name and Person are those of the document, as in the Expect that it was opened with.
	Type   string
	Name   string
	Person Person
}

func (b *Beside) check() error {
	if err := checkType(b.Type); err != nil {
		return err
	}
	switch {
	case b.Marks == nil:
		return errors.New("signed: the device has no marks")
	case b.Name == "":
		return errors.New("signed: the document of the mark has no name")
	case b.Person == Person{}:
		return errors.New("signed: no person is expected, and NoPerson is not said")
	}
	return nil
}

func (x ExpectRecord) check() error {
	if err := checkType(x.Type); err != nil {
		return err
	}
	switch {
	case x.Issuer == "":
		return errors.New("signed: no issuer is expected")
	case x.Tenant == "":
		return errors.New("signed: no tenant is expected")
	case x.Keys == nil:
		return errors.New("signed: there is no way to the keys")
	case (x.OnCluster == nil) == (x.OnDevice == nil):
		return errors.New("signed: exactly one way is needed")
	case x.OnDevice != nil:
		return x.OnDevice.check()
	}
	return nil
}

// OpenRecord checks a record and gives what it says. The error is a Refusal, or says what the caller forgot; the record
// is then empty.
//
// A record that was made before a new epoch is refused after it, whatever the reason of the epoch. A product signs its
// records at each request from its own rows, and a client fetches them again.
func OpenRecord(ctx context.Context, record []byte, x ExpectRecord) (Record, error) {
	if err := x.check(); err != nil {
		return Record{}, err
	}
	var e envelope
	if json.Unmarshal(record, &e) != nil {
		return Record{}, Malformed
	}
	h, err := readHeader(e.Protected, x.Type)
	if err != nil {
		return Record{}, err
	}
	// The key is read as for an envelope. One that stands inside the record is never used.
	key, err := Expect{Issuer: x.Issuer, Keys: x.Keys}.key(ctx, h.Kid)
	if err != nil {
		return Record{}, err
	}
	if err := verify(key, e.Protected, e.Payload, e.Signature); err != nil {
		return Record{}, err
	}
	r, err := readRecord(e.Payload)
	if err != nil {
		return Record{}, err
	}
	switch {
	case r.Issuer != x.Issuer:
		return Record{}, WrongIssuer
	case r.Tenant != x.Tenant:
		return Record{}, WrongTenant
	}
	live, err := x.live(ctx)
	if err != nil {
		return Record{}, err
	}
	if h.Kid != live {
		return Record{}, Stale
	}
	return r, nil
}

// live gives the kid of the key that is the live one for this place.
func (x ExpectRecord) live(ctx context.Context) (string, error) {
	if x.OnCluster != nil {
		head, err := ReadHead(x.OnCluster.Head)
		if err != nil {
			return "", err
		}
		return head.Kid, nil
	}
	b := x.OnDevice
	// The mark is checked as for its own document: a file can be changed.
	m, _, err := (&Device{Marks: b.Marks}).load(ctx, Expect{Type: b.Type, Issuer: x.Issuer, Tenant: x.Tenant, Person: b.Person, Name: b.Name})
	switch {
	case err != nil:
		return "", err
	case m == nil:
		return "", NothingHeld
	case m.Ended != 0:
		// An epoch began without the key of the mark. Nobody can say who signed with that key.
		return "", EpochEnded
	}
	return m.Key.Kid, nil
}
