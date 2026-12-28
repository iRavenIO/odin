package blob

import (
	"context"
	"errors"
	"io"
	"iter"
	"net/http"
	"strings"
	"time"

	"github.com/minio/minio-go/v7"

	"github.com/iRavenIO/odin/pkg/errs"
)

var (
	// ErrNoLock is a bucket without the lock (S3 Object Lock). Only who makes a bucket can give it one.
	ErrNoLock = errors.New("blob: the bucket has no lock")
	// ErrEarlier is a retention that would end before the one that is set.
	ErrEarlier = errors.New("blob: a retention cannot be made shorter")

	errVersion = errors.New("blob: not a version")
	// errAnswer is an answer that says half of what it should. It is never told as "nothing keeps the version".
	errAnswer = errs.New("store_unavailable", map[string]any{"store": "object"})
)

// Mode says who can end a retention before its time.
type Mode string

const (
	// Governance lets a user of the store with a right of its own end the retention. This package never does.
	Governance Mode = "governance"
	// Compliance lets nobody.
	Compliance Mode = "compliance"
)

// Retention keeps the store from deleting a version until a moment.
type Retention struct {
	Mode  Mode
	Until time.Time
}

// Lock is what a bucket can do.
type Lock struct {
	// Locks says that the bucket takes retentions and legal holds.
	Locks bool
	// Versions is the answer of Store.Versions.
	Versions bool
}

// Version is one version of an object, or a mark that the object was deleted. Key is as in Object.
type Version struct {
	Key, ID  string
	Size     int64
	Modified time.Time
	// Latest is the version that Get reads.
	Latest bool
	// Deleted is a delete marker. It has no bytes.
	Deleted bool
}

// LockState tells whether the bucket has the lock and versions. A store that does not know the lock has none.
func (s *Store) LockState(ctx context.Context) (Lock, error) {
	enabled, _, _, _, err := s.c.GetObjectLockConfig(ctx, s.bucket)
	r := minio.ToErrorResponse(err)
	if err != nil && r.Code != "ObjectLockConfigurationNotFoundError" && r.StatusCode != http.StatusNotImplemented {
		return Lock{}, fault(err)
	}
	versions, wrong := s.Versions(ctx)
	if wrong != nil {
		return Lock{}, wrong
	}
	return Lock{Locks: err == nil && enabled == "Enabled", Versions: versions}, nil
}

// lockable gives the path of a version in a bucket that has the lock. The bucket is asked each time, because a store
// without the lock could take the call and keep nothing.
func (s *Store) lockable(ctx context.Context, key, version string) (string, error) {
	p, err := s.versioned(key, version)
	if err != nil {
		return "", err
	}
	state, err := s.LockState(ctx)
	if err != nil {
		return "", err
	}
	if !state.Locks {
		return "", ErrNoLock
	}
	return p, nil
}

func (s *Store) versioned(key, version string) (string, error) {
	if version == "" {
		return "", errVersion
	}
	return s.path(key)
}

// versionFault is fault for a call that names a version.
func versionFault(err error) error {
	if minio.ToErrorResponse(err).Code == "NoSuchVersion" {
		return errs.New("not_found")
	}
	return fault(err)
}

// PutRetention keeps the store from deleting a version until a moment, which is taken up to the next whole second. An
// earlier one than the version has is ErrEarlier, and the store is not asked to set it.
func (s *Store) PutRetention(ctx context.Context, key, version string, mode Mode, until time.Time) error {
	if mode != Governance && mode != Compliance {
		return errors.New("blob: a retention is governance or compliance")
	}
	if until.IsZero() {
		return errors.New("blob: a retention needs its end")
	}
	p, err := s.lockable(ctx, key, version)
	if err != nil {
		return err
	}
	if whole := until.Truncate(time.Second); whole.Before(until) {
		until = whole.Add(time.Second)
	}
	is, set, err := s.retention(ctx, p, version)
	if err != nil {
		return err
	}
	if set && until.Before(is.Until) {
		return ErrEarlier
	}
	as := minio.RetentionMode(strings.ToUpper(string(mode)))
	return versionFault(s.c.PutObjectRetention(ctx, s.bucket, p, minio.PutObjectRetentionOptions{Mode: &as, RetainUntilDate: &until, VersionID: version}))
}

// GetRetention reads the retention of a version and tells whether it has one. One that has ended is still told.
func (s *Store) GetRetention(ctx context.Context, key, version string) (Retention, bool, error) {
	p, err := s.lockable(ctx, key, version)
	if err != nil {
		return Retention{}, false, err
	}
	return s.retention(ctx, p, version)
}

func (s *Store) retention(ctx context.Context, path, version string) (Retention, bool, error) {
	mode, until, err := s.c.GetObjectRetention(ctx, s.bucket, path, version)
	if unset(err) {
		return Retention{}, false, nil
	}
	if err != nil {
		return Retention{}, false, versionFault(err)
	}
	if (mode == nil || *mode == "") && until == nil {
		return Retention{}, false, nil
	}
	if mode == nil || !mode.IsValid() || until == nil {
		return Retention{}, false, errAnswer
	}
	return Retention{Mode(strings.ToLower(string(*mode))), *until}, true, nil
}

// unset is the answer of a store for a version without a retention or a legal hold.
func unset(err error) bool {
	return minio.ToErrorResponse(err).Code == "NoSuchObjectLockConfiguration"
}

// PutLegalHold sets or ends the legal hold of a version. While it is set the store does not delete the version, whatever
// its retention says.
func (s *Store) PutLegalHold(ctx context.Context, key, version string, on bool) error {
	p, err := s.lockable(ctx, key, version)
	if err != nil {
		return err
	}
	status := minio.LegalHoldDisabled
	if on {
		status = minio.LegalHoldEnabled
	}
	return versionFault(s.c.PutObjectLegalHold(ctx, s.bucket, p, minio.PutObjectLegalHoldOptions{Status: &status, VersionID: version}))
}

// GetLegalHold tells whether a version has a legal hold.
func (s *Store) GetLegalHold(ctx context.Context, key, version string) (bool, error) {
	p, err := s.lockable(ctx, key, version)
	if err != nil {
		return false, err
	}
	status, err := s.c.GetObjectLegalHold(ctx, s.bucket, p, minio.GetObjectLegalHoldOptions{VersionID: version})
	if unset(err) {
		return false, nil
	}
	if err != nil {
		return false, versionFault(err)
	}
	if status == nil || !status.IsValid() {
		return false, errAnswer
	}
	return *status == minio.LegalHoldEnabled, nil
}

// ListVersions gives every version and delete marker whose key begins with prefix, in the order of the keys and the
// newest first. After an error it ends.
func (s *Store) ListVersions(ctx context.Context, prefix string) iter.Seq2[Version, error] {
	return func(yield func(Version, error) bool) {
		var w wrong
		o := minio.ListObjectsOptions{Prefix: s.prefix + prefix, Recursive: true, WithVersions: true}
		for i := range s.c.ListObjectsIter(context.WithValue(ctx, wrongKey{}, &w), s.bucket, o) {
			if w.is {
				break
			}
			if i.Err != nil {
				yield(Version{}, fault(i.Err))
				return
			}
			v := Version{Key: strings.TrimPrefix(i.Key, s.prefix), ID: i.VersionID, Size: i.Size, Modified: i.LastModified,
				Latest: i.IsLatest, Deleted: i.IsDeleteMarker}
			if !yield(v, nil) {
				return
			}
		}
		// The client ends the list without a word when the context ended between two pages.
		if err := ctx.Err(); err != nil {
			yield(Version{}, fault(err))
			return
		}
		if w.is {
			yield(Version{}, w.fault())
		}
	}
}

// GetVersion opens a version of an object. The caller closes it.
func (s *Store) GetVersion(ctx context.Context, key, version string) (io.ReadCloser, error) {
	if _, err := s.versioned(key, version); err != nil {
		return nil, err
	}
	body, err := s.get(ctx, key, minio.GetObjectOptions{VersionID: version})
	if code, _ := Refusal(err); code == "NoSuchVersion" {
		return nil, errs.New("not_found")
	}
	return body, err
}

// DeleteVersion removes a version for good, or a delete marker, which brings the object back. A missing one is success.
// One that a retention or a legal hold keeps is a fault, and Refusal gives the store's code. A retention under
// governance is not passed by.
func (s *Store) DeleteVersion(ctx context.Context, key, version string) error {
	p, err := s.versioned(key, version)
	if err != nil {
		return err
	}
	err = versionFault(s.c.RemoveObject(ctx, s.bucket, p, minio.RemoveObjectOptions{VersionID: version}))
	if errs.Is(err, "not_found") {
		return nil
	}
	return err
}
