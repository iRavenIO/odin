package signed

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"math/big"
	"strings"
)

const (
	algorithm = "ES256"
	// half is the length of each of the two numbers of a signature, and of each coordinate of a key.
	half = 32
)

// header is the protected header. A member that is not here has no effect, a key among them; only crit asks for one,
// and is refused.
type header struct {
	Alg  string         `json:"alg"`
	Kid  string         `json:"kid"`
	Typ  string         `json:"typ"`
	Crit jsontext.Value `json:"crit,omitempty"`
}

func encode(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

// decode takes the one spelling of base64url that encode gives. The library passes over line ends.
func decode(s string) ([]byte, error) {
	if strings.ContainsAny(s, "\r\n") {
		return nil, Malformed
	}
	b, err := base64.RawURLEncoding.Strict().DecodeString(s)
	if err != nil {
		return nil, Malformed
	}
	return b, nil
}

// readHeader checks what a header says of itself: its type and its algorithm.
func readHeader(protected, typ string) (header, error) {
	b, err := decode(protected)
	if err != nil {
		return header{}, err
	}
	var h header
	if json.Unmarshal(b, &h) != nil {
		return header{}, Malformed
	}
	switch {
	case h.Typ != typ:
		return header{}, WrongType
	case h.Alg != algorithm:
		return header{}, WrongAlgorithm
	case h.Crit != nil || h.Kid == "":
		return header{}, Malformed
	}
	return h, nil
}

// sign gives the protected header and the signature over it and the encoded payload.
func sign(typ, payload string, key *ecdsa.PrivateKey, kid string) (protected, signature string, err error) {
	if typ == "" {
		return "", "", errors.New("signed: the type is empty")
	}
	if key == nil {
		return "", "", errors.New("signed: there is no key")
	}
	print, err := Thumbprint(&key.PublicKey)
	if err != nil {
		return "", "", err
	}
	if kid != print {
		return "", "", errors.New("signed: the kid is not the thumbprint of the key")
	}
	h, err := json.Marshal(header{Alg: algorithm, Kid: kid, Typ: typ})
	if err != nil {
		return "", "", errors.New("signed: the type is not text")
	}
	protected = encode(h)
	sum := sha256.Sum256([]byte(protected + "." + payload))
	r, s, err := ecdsa.Sign(rand.Reader, key, sum[:])
	if err != nil {
		return "", "", errors.New("signed: the signature could not be made")
	}
	var raw [2 * half]byte
	r.FillBytes(raw[:half])
	s.FillBytes(raw[half:])
	return protected, encode(raw[:]), nil
}

func verify(key *ecdsa.PublicKey, protected, payload, signature string) error {
	raw, err := decode(signature)
	if err != nil {
		return err
	}
	if len(raw) != 2*half {
		return WrongSignature
	}
	sum := sha256.Sum256([]byte(protected + "." + payload))
	if !ecdsa.Verify(key, sum[:], new(big.Int).SetBytes(raw[:half]), new(big.Int).SetBytes(raw[half:])) {
		return WrongSignature
	}
	return nil
}

// bare says whether v is a JSON value with nothing around it.
func bare(v []byte) bool { return len(v) > 0 && len(bytes.Trim(v, " \t\r\n")) == len(v) }
