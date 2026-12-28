package signed

import (
	"crypto/ecdsa"
	"encoding/json/v2"
	"errors"
)

// statementType is the typ of an epoch statement. No envelope has it.
const statementType = "odin-epoch+jws"

// Reason says why an epoch began.
type Reason string

const (
	// First is the first epoch.
	First Reason = "first"
	// Changed is a planned change of the key. The old key signs too.
	Changed Reason = "changed"
	// Stolen is a key that somebody else may know.
	Stolen Reason = "stolen"
	// Lost is a key that cannot be opened any more.
	Lost Reason = "lost"
	// Restored is a database that came back from a backup.
	Restored Reason = "restored"
)

// Statement says which key an epoch has. The key itself comes from the private key that signs.
type Statement struct {
	Issuer, Tenant string
	Epoch          int64
	Reason         Reason
	// At is the time in seconds since 1970.
	At int64
	// Previous is the kid of the key before, and empty for the first.
	Previous string
}

type statementPayload struct {
	V        int64   `json:"v"`
	Iss      string  `json:"iss"`
	Tid      string  `json:"tid"`
	Epoch    int64   `json:"epoch"`
	Reason   Reason  `json:"reason"`
	At       int64   `json:"at"`
	Kid      string  `json:"kid"`
	JWK      JWK     `json:"jwk"`
	Previous *string `json:"previous"`
}

type signature struct {
	Protected string `json:"protected"`
	Signature string `json:"signature"`
}

// statement is a JWS in the general JSON form (RFC 7515 section 7.2.1).
type statement struct {
	Payload    string      `json:"payload"`
	Signatures []signature `json:"signatures"`
}

func (s Statement) check() error {
	switch {
	case s.Issuer == "" || s.Tenant == "":
		return errors.New("signed: the issuer or the tenant is empty")
	case s.Epoch < 1 || s.Epoch > largest || s.At < 0 || s.At > largest:
		return errors.New("signed: the epoch or the time is out of its range")
	case (s.Reason == First) != (s.Previous == ""):
		return errors.New("signed: every epoch but the first names the key before")
	}
	switch s.Reason {
	case First, Changed, Stolen, Lost, Restored:
		return nil
	}
	return errors.New("signed: the reason is not known")
}

// MakeStatement signs the statement of an epoch with the epoch's own key. For the reason Changed, and for no other, old
// is the key before, which signs too.
func MakeStatement(s Statement, key, old *ecdsa.PrivateKey) ([]byte, error) {
	if err := s.check(); err != nil {
		return nil, err
	}
	if key == nil || (s.Reason == Changed) != (old != nil) {
		return nil, errors.New("signed: a change is signed by the new key and the old one, every other epoch by the new key alone")
	}
	jwk, err := NewJWK(&key.PublicKey)
	if err != nil {
		return nil, err
	}
	if jwk.Kid == s.Previous {
		return nil, errors.New("signed: a new epoch has a new key")
	}
	p := statementPayload{V: version, Iss: s.Issuer, Tid: s.Tenant, Epoch: s.Epoch, Reason: s.Reason, At: s.At, Kid: jwk.Kid, JWK: jwk}
	if s.Previous != "" {
		p.Previous = &s.Previous
	}
	b, err := json.Marshal(p)
	if err != nil {
		return nil, errors.New("signed: the statement is not text")
	}
	out := statement{Payload: encode(b)}
	add := func(key *ecdsa.PrivateKey, kid string) error {
		protected, by, err := sign(statementType, out.Payload, key, kid)
		out.Signatures = append(out.Signatures, signature{protected, by})
		return err
	}
	if err := add(key, jwk.Kid); err != nil {
		return nil, err
	}
	if old != nil {
		if err := add(old, s.Previous); err != nil {
			return nil, err
		}
	}
	return json.Marshal(out)
}

// step is a statement that its own key signed.
type step struct {
	Statement
	kid string
	key *ecdsa.PublicKey
	// payload and byOld are for the check of the old key's signature. byOld is empty where the reason has none.
	payload string
	byOld   signature
}

func readStatement(raw []byte, issuer, tenant string) (step, error) {
	var form statement
	if json.Unmarshal(raw, &form) != nil || len(form.Signatures) < 1 || len(form.Signatures) > 2 {
		return step{}, ChainMalformed
	}
	kids := make([]string, len(form.Signatures))
	for i, s := range form.Signatures {
		h, err := readHeader(s.Protected, statementType)
		if errors.Is(err, WrongType) {
			return step{}, ChainWrongType
		}
		if err != nil {
			return step{}, ChainMalformed
		}
		kids[i] = h.Kid
	}
	b, err := decode(form.Payload)
	if err != nil {
		return step{}, ChainMalformed
	}
	var p statementPayload
	if json.Unmarshal(b, &p) != nil || p.V != version {
		return step{}, ChainMalformed
	}
	s := step{Statement: Statement{Issuer: p.Iss, Tenant: p.Tid, Epoch: p.Epoch, Reason: p.Reason, At: p.At}, kid: p.Kid, payload: form.Payload}
	if p.Previous != nil {
		s.Previous = *p.Previous
	}
	if s.check() != nil || p.Previous != nil && *p.Previous == "" {
		return step{}, ChainMalformed
	}
	// A JWK that is taken has its thumbprint as its kid.
	if s.key, err = p.JWK.Key(); err != nil || p.JWK.Kid != p.Kid {
		return step{}, ChainWrongSignature
	}
	own := 0
	if kids[0] != s.kid {
		own = len(kids) - 1
	}
	if kids[own] != s.kid || verify(s.key, form.Signatures[own].Protected, form.Payload, form.Signatures[own].Signature) != nil {
		return step{}, ChainWrongSignature
	}
	if s.Issuer != issuer || s.Tenant != tenant {
		return step{}, ChainForeign
	}
	switch {
	case s.Reason != Changed && len(kids) != 1:
		return step{}, ChainMalformed
	case s.Reason == Changed && (len(kids) != 2 || kids[1-own] != s.Previous):
		return step{}, ChainOldKeyMissing
	case s.Reason == Changed:
		s.byOld = form.Signatures[1-own]
	}
	return s, nil
}
