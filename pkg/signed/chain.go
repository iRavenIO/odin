package signed

import (
	"context"
	"crypto/ecdsa"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"net/http"
)

// EpochsFunc reads the list of epoch statements that an issuer publishes: {"statements":[...]}, every one since the
// first, in order. Open gives it the expected issuer.
type EpochsFunc func(ctx context.Context, issuer string) ([]byte, error)

// ReadEpochs reads the list at <issuer>/.well-known/epochs, with the client or with one of its own when it is nil. The
// address needs TLS, because a device trusts it for every step but a planned change.
func ReadEpochs(client *http.Client) EpochsFunc {
	c := publicReader(client)
	return func(ctx context.Context, issuer string) ([]byte, error) {
		address, err := wellKnown(issuer, "epochs")
		if err != nil {
			return nil, err
		}
		return fetch(ctx, c, address)
	}
}

// trusted is the key that a device trusts for an epoch.
type trusted struct {
	epoch int64
	kid   string
	key   *ecdsa.PublicKey
}

// newest is where a walk ends.
type newest struct {
	trusted
	// ended is the last epoch on the way that began without the key before it, or 0. Documents of the epochs below it no
	// longer hold.
	ended int64
}

// walk goes from the epoch the device trusts to the newest one. Without a mark, which is a nil from, it takes the newest
// on the word of the issuer's address.
func walk(list []byte, issuer, tenant string, from *trusted) (newest, error) {
	var form struct {
		Statements []jsontext.Value `json:"statements"`
	}
	if json.Unmarshal(list, &form) != nil || len(form.Statements) == 0 {
		return newest{}, ChainMalformed
	}
	var at newest
	if from != nil {
		at.trusted = *from
	}
	var before step
	for i, raw := range form.Statements {
		s, err := readStatement(raw, issuer, tenant)
		if err != nil {
			return newest{}, fmt.Errorf("%w: statement %d", err, i+1)
		}
		if s.Epoch <= before.Epoch || (s.Reason == First) != (i == 0) {
			return newest{}, fmt.Errorf("%w: statement %d", ChainGap, i+1)
		}
		if from != nil && s.Epoch > from.epoch {
			if err := at.follow(s, before); err != nil {
				return newest{}, fmt.Errorf("%w: statement %d", err, i+1)
			}
		}
		if from == nil || s.Epoch > from.epoch {
			at.trusted = trusted{s.Epoch, s.kid, s.key}
		}
		before = s
	}
	return at, nil
}

// follow checks the step from the key that is trusted to the next statement. before is the statement in front of it.
func (n *newest) follow(s, before step) error {
	if s.kid == n.kid {
		return ChainWrongPrevious
	}
	if s.Reason == Restored {
		// The backup may be older than what the device has seen: the statement then follows an epoch that the device left.
		if s.Previous != before.kid {
			return ChainWrongPrevious
		}
		n.ended = s.Epoch
		return nil
	}
	if s.Epoch != n.epoch+1 {
		return ChainGap
	}
	if s.Previous != n.kid {
		return ChainWrongPrevious
	}
	if s.Reason != Changed {
		n.ended = s.Epoch
		return nil
	}
	if verify(n.key, s.byOld.Protected, s.payload, s.byOld.Signature) != nil {
		return ChainOldKeyMissing
	}
	return nil
}
