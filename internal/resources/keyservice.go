package resources

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"

	"github.com/iRavenIO/odin/pkg/errs"
	"github.com/iRavenIO/odin/pkg/sealer"
)

// selfTestKey seals the value of the test, under a place of its own.
const (
	selfTestKey = "odin-odin-settings"
	selfTestAAD = "odin/selftest"
)

// KeyService seals and opens a random value.
func (t *Tester) KeyService(ctx context.Context) string {
	return t.run(ctx, func(p *probe) (string, error) {
		value := make([]byte, 32)
		if _, err := rand.Read(value); err != nil {
			return Refused, err
		}
		sealed, err := t.Boot.Sealer.Seal(p.ctx, selfTestKey, value, selfTestAAD)
		if err != nil {
			return keyCause(err), err
		}
		got, err := t.Boot.Sealer.Open(p.ctx, selfTestKey, sealed, selfTestAAD)
		if err != nil || !bytes.Equal(got, value) {
			return keyCause(err), errors.Join(err, errors.New("resources: another value was opened"))
		}
		return "", nil
	})
}

func keyCause(err error) string {
	if errs.Is(err, "key_service_unavailable") && !errors.Is(err, sealer.ErrRefused) {
		return NoAddress
	}
	return Refused
}
