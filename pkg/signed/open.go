package signed

import (
	"context"
	"crypto/ecdsa"
	"encoding/json/v2"
	"errors"
	"fmt"
	"time"
)

// ahead is how far the clock of the signer may be in front.
const ahead = 60

// Person is whom a document has to be for. The zero value is nobody's choice, and Open refuses it.
type Person struct {
	id   string
	none bool
}

// ForPerson expects a document for the person with this id. An empty id is an error of Open.
func ForPerson(id string) Person { return Person{id: id} }

// NoPerson expects a document that is for nobody in particular. A document that names a person is then refused.
func NoPerson() Person { return Person{none: true} }

// Expect is what a place knows before it opens a document. Every member is needed, and exactly one of the ways.
type Expect struct {
	// Type is the typ of the product's documents of this kind.
	Type string
	// Issuer is the base address and the product's path, from the place's own settings and never from the document.
	Issuer string
	Tenant string
	Person Person
	Name   string
	// Now is the present moment.
	Now time.Time
	// Keys finds the issuer's public keys: the method Key of KeySets.
	Keys KeyFunc

	// OnCluster is the way of a service that can read the product's head.
	OnCluster *Cluster
	// OnDevice is the way of a program that is often offline and keeps a mark.
	OnDevice *Device
}

// Cluster is the way of a service on a cluster: the document must be the one that the product's head names. So it needs
// no limit on its age, and work goes on while the product is away.
type Cluster struct {
	// Head is the record as it was read. Leave it empty when it is absent or could not be read: Open then refuses.
	Head []byte
}

func (x Expect) check() error {
	if err := checkType(x.Type); err != nil {
		return err
	}
	switch {
	case x.Issuer == "":
		return errors.New("signed: no issuer is expected")
	case x.Tenant == "":
		return errors.New("signed: no tenant is expected")
	case x.Person == Person{}:
		return errors.New("signed: no person is expected, and NoPerson is not said")
	case x.Name == "":
		return errors.New("signed: no name is expected")
	case x.Now.IsZero():
		return errors.New("signed: the time is not given")
	case x.Keys == nil:
		return errors.New("signed: there is no way to the keys")
	case (x.OnCluster == nil) == (x.OnDevice == nil):
		return errors.New("signed: exactly one way is needed")
	case x.OnDevice != nil:
		return x.OnDevice.check()
	}
	return nil
}

// Open checks a document and gives what it says. The error is a Refusal, or says what the caller forgot; the payload is
// then empty.
func Open(ctx context.Context, document []byte, x Expect) (Payload, error) {
	if err := x.check(); err != nil {
		return Payload{}, err
	}
	p, kid, err := x.genuine(document, func(kid string) (*ecdsa.PublicKey, error) { return x.key(ctx, kid) })
	if err != nil {
		return Payload{}, err
	}
	if x.OnDevice != nil {
		err = x.OnDevice.take(ctx, x, document, p, kid)
	} else if err = p.checkTimes(x.Now.Unix(), 0); err == nil {
		err = x.OnCluster.check(p, kid)
	}
	if err != nil {
		return Payload{}, err
	}
	return p, nil
}

// genuine does the steps that need no clock: the signature by a key that find gives, and for whom and what the document is.
func (x Expect) genuine(document []byte, find func(kid string) (*ecdsa.PublicKey, error)) (Payload, string, error) {
	var e envelope
	if json.Unmarshal(document, &e) != nil {
		return Payload{}, "", Malformed
	}
	h, err := readHeader(e.Protected, x.Type)
	if err != nil {
		return Payload{}, "", err
	}
	key, err := find(h.Kid)
	if err != nil {
		return Payload{}, "", err
	}
	if err := verify(key, e.Protected, e.Payload, e.Signature); err != nil {
		return Payload{}, "", err
	}
	p, err := readPayload(e.Payload)
	if err != nil {
		return Payload{}, "", err
	}
	switch {
	case p.Issuer != x.Issuer:
		err = WrongIssuer
	case p.Tenant != x.Tenant:
		err = WrongTenant
	case p.Subject != x.Person.id:
		err = WrongPerson
	case p.Name != x.Name:
		err = WrongName
	}
	if err != nil {
		return Payload{}, "", err
	}
	return p, h.Kid, nil
}

// checkTimes takes the clock and the latest iat that a device took, or 0. The latest one never counts for more than
// itself: with a minute added to it, false documents could carry it forward step by step.
func (p Payload) checkTimes(now, latest int64) error {
	switch {
	case p.IssuedAt > max(now+ahead, latest):
		return FromTheFuture
	case p.Expires <= max(now, latest):
		return Expired
	}
	return nil
}

func (x Expect) key(ctx context.Context, kid string) (*ecdsa.PublicKey, error) {
	key, err := x.Keys(ctx, x.Issuer, kid)
	var known Refusal
	switch {
	case err != nil && !errors.As(err, &known):
		return nil, fmt.Errorf("%w: %w", KeysUnavailable, err)
	case err != nil:
		return nil, err
	case key == nil:
		return nil, KeyUnknown
	}
	if print, err := Thumbprint(key); err != nil || print != kid {
		return nil, KeyUnknown
	}
	return key, nil
}

func (c *Cluster) check(p Payload, kid string) error {
	head, err := ReadHead(c.Head)
	if err != nil {
		return err
	}
	if p.Epoch != head.Epoch || p.Seq != head.Seq || kid != head.Kid {
		return Stale
	}
	return nil
}
