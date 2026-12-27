package resources

import (
	"bytes"
	"context"
	"errors"
	"io"

	"github.com/iRavenIO/odin/pkg/blob"
	"github.com/iRavenIO/odin/pkg/ids"
)

// ObjectStore are the fields of the resource object_store.
type ObjectStore struct {
	Endpoint, Region, Bucket, AccessKey string
	SecretKey                           []byte
	PathStyle                           bool
}

// ObjectStore writes, reads, writes again on condition and removes one object under the tenant's self-test path.
// conditional says whether the store refused to write over the object.
func (t *Tester) ObjectStore(ctx context.Context, tenant string, c ObjectStore, allowPrivate bool) (conditional bool, cause string) {
	cause = t.run(ctx, func(p *probe) (string, error) {
		plain := len(c.Endpoint) >= 7 && c.Endpoint[:7] == "http://"
		s, err := blob.Open(blob.Config{Endpoint: c.Endpoint, Region: c.Region, Bucket: c.Bucket, AccessKey: c.AccessKey,
			SecretKey: string(c.SecretKey), Tenant: tenant, Product: "odin", VirtualHost: !c.PathStyle,
			Dial: t.dialer(p, allowPrivate, plain)})
		if err != nil {
			return NoAddress, err
		}
		key, body := "selftest/"+ids.New("tst"), []byte(ids.New("tst"))
		removed := false
		defer func() {
			// Also after a write whose answer did not arrive.
			if !removed && p.reached() {
				_ = s.Delete(p.after, key)
			}
		}()
		if err := s.Put(p.ctx, key, bytes.NewReader(body), int64(len(body))); err != nil {
			return objectCause(err), err
		}
		r, err := s.Get(p.ctx, key)
		if err != nil {
			return objectCause(err), err
		}
		got, err := io.ReadAll(io.LimitReader(r, 1024))
		_ = r.Close()
		if err != nil || !bytes.Equal(got, body) {
			return Refused, errors.Join(err, errors.New("resources: another object was read"))
		}
		wrote, err := s.PutIfAbsent(p.ctx, key, bytes.NewReader(body), int64(len(body)))
		switch code, status := blob.Refusal(err); {
		case err == nil:
			conditional = !wrote
		case status == 501 || code == "NotImplemented":
			// The store does not know conditions, which is a thing to record and not a failure.
		default:
			return objectCause(err), err
		}
		if err := s.Delete(p.ctx, key); err != nil {
			return objectCause(err), err
		}
		removed = true
		return "", nil
	})
	return conditional && cause == "", cause
}

func objectCause(err error) string {
	switch code, status := blob.Refusal(err); {
	case code == "InvalidAccessKeyId", code == "SignatureDoesNotMatch", status == 401:
		return WrongCredentials
	}
	return Refused
}
