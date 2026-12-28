package signed

import (
	"bytes"
	"crypto/ecdsa"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
)

const (
	version = 1
	// largest is the highest number that every reader of JSON holds exactly.
	largest = 1<<53 - 1
)

// Payload is what an envelope says.
type Payload struct {
	// Issuer is the base address and the product's path.
	Issuer string
	Tenant string
	// Subject is the person the document is for. It is empty for a document that is for nobody in particular.
	Subject string
	// Name says which document of the product this is.
	Name string
	// Epoch is the life of one signing key, from 1.
	Epoch int64
	// Seq counts the changes of what the document is made from, inside an epoch, from 0.
	Seq int64
	// IssuedAt and Expires are seconds since 1970.
	IssuedAt, Expires int64
	// Body is the product's own. This package does not read it.
	Body jsontext.Value
}

type envelope struct {
	Payload   string `json:"payload"`
	Protected string `json:"protected"`
	Signature string `json:"signature"`
}

// members are the payload as it is written, without the body. A pointer tells a member that is absent from a zero.
type members struct {
	V     *int64  `json:"v"`
	Iss   string  `json:"iss"`
	Tid   string  `json:"tid"`
	Sub   *string `json:"sub,omitempty"`
	Name  string  `json:"name"`
	Epoch *int64  `json:"epoch"`
	Seq   *int64  `json:"seq"`
	Iat   *int64  `json:"iat"`
	Exp   *int64  `json:"exp"`
}

func checkType(typ string) error {
	switch typ {
	case "":
		return errors.New("signed: the type is empty")
	case statementType:
		return errors.New("signed: the type " + statementType + " is for epoch statements")
	}
	return nil
}

func (p Payload) check() error {
	switch {
	case p.Issuer == "" || p.Tenant == "" || p.Name == "":
		return errors.New("signed: the issuer, the tenant or the name is empty")
	case p.Epoch < 1 || p.Epoch > largest || p.Seq < 0 || p.Seq > largest:
		return errors.New("signed: the epoch or the seq is out of its range")
	case p.IssuedAt < 0 || p.Expires <= p.IssuedAt || p.Expires > largest:
		return errors.New("signed: the times are out of their range")
	case !p.Body.IsValid() || !bare(p.Body):
		return errors.New("signed: the body is not one JSON value without space around it")
	}
	return nil
}

// Seal signs a payload. typ is the product's name for this kind of document, and kid the thumbprint of the key. The
// body is kept byte for byte.
func Seal(typ string, p Payload, key *ecdsa.PrivateKey, kid string) ([]byte, error) {
	if err := checkType(typ); err != nil {
		return nil, err
	}
	if err := p.check(); err != nil {
		return nil, err
	}
	v := int64(version)
	m := members{V: &v, Iss: p.Issuer, Tid: p.Tenant, Name: p.Name, Epoch: &p.Epoch, Seq: &p.Seq, Iat: &p.IssuedAt, Exp: &p.Expires}
	if p.Subject != "" {
		m.Sub = &p.Subject
	}
	b, err := json.Marshal(m)
	if err != nil {
		return nil, errors.New("signed: the payload is not text")
	}
	// A library that writes the whole payload would write the body anew.
	b = append(bytes.TrimSuffix(b, []byte("}")), `,"body":`...)
	b = append(append(b, p.Body...), '}')
	e := envelope{Payload: encode(b)}
	// What Open would refuse is never signed.
	if _, err := readPayload(e.Payload); err != nil {
		return nil, errors.New("signed: the payload cannot be read back")
	}
	if e.Protected, e.Signature, err = sign(typ, e.Payload, key, kid); err != nil {
		return nil, err
	}
	return json.Marshal(e)
}

func readPayload(encoded string) (Payload, error) {
	b, err := decode(encoded)
	if err != nil {
		return Payload{}, err
	}
	var form struct {
		V *int64 `json:"v"`
	}
	if json.Unmarshal(b, &form) != nil || form.V == nil {
		return Payload{}, Malformed
	}
	if *form.V != version {
		return Payload{}, WrongVersion
	}
	var m struct {
		members
		Body jsontext.Value `json:"body"`
	}
	if json.Unmarshal(b, &m) != nil || m.Epoch == nil || m.Seq == nil || m.Iat == nil || m.Exp == nil || m.Sub != nil && *m.Sub == "" {
		return Payload{}, Malformed
	}
	p := Payload{Issuer: m.Iss, Tenant: m.Tid, Name: m.Name, Epoch: *m.Epoch, Seq: *m.Seq, IssuedAt: *m.Iat, Expires: *m.Exp, Body: m.Body}
	if m.Sub != nil {
		p.Subject = *m.Sub
	}
	if p.check() != nil {
		return Payload{}, Malformed
	}
	return p, nil
}
