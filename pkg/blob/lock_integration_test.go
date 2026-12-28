//go:build integration

package blob_test

import (
	"context"
	"io"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
	"github.com/stretchr/testify/require"

	"github.com/iRavenIO/odin/pkg/blob"
	"github.com/iRavenIO/odin/pkg/errs"
	"github.com/iRavenIO/odin/pkg/ids"
	"github.com/iRavenIO/odin/pkg/testkit"
)

// ownBucket makes a bucket of the test. One with a lock stays in the store when a version in it is kept until tomorrow.
func ownBucket(t *testing.T, locked bool) *blob.Store {
	t.Helper()
	e := testkit.Stack(t)
	u, err := url.Parse(e.Var("DEV_OBJECT_STORE_ENDPOINT"))
	require.NoError(t, err)
	region, key, secret := e.Var("DEV_OBJECT_STORE_REGION"), e.Var("DEV_OBJECT_STORE_ACCESS_KEY"), e.Var("DEV_OBJECT_STORE_SECRET_KEY")
	c, err := minio.New(u.Host, &minio.Options{Creds: credentials.NewStaticV4(key, secret, ""), Region: region,
		Secure: u.Scheme == "https", BucketLookup: minio.BucketLookupPath})
	require.NoError(t, err)
	bucket := "odin-test-" + strings.ToLower(strings.TrimPrefix(ids.New("tst"), "tst_"))
	require.NoError(t, c.MakeBucket(t.Context(), bucket, minio.MakeBucketOptions{Region: region, ObjectLocking: locked}))
	t.Cleanup(func() {
		if err := c.RemoveBucket(context.Background(), bucket); !locked {
			require.NoError(t, err)
		}
	})
	s, err := blob.Open(blob.Config{Endpoint: u.String(), Region: region, Bucket: bucket, AccessKey: key, SecretKey: secret,
		Tenant: e.Tenant, Product: "vor"})
	require.NoError(t, err)
	return s
}

func versionsOf(t *testing.T, s *blob.Store, prefix string) (out []blob.Version) {
	t.Helper()
	for v, err := range s.ListVersions(t.Context(), prefix) {
		require.NoError(t, err)
		out = append(out, v)
	}
	return out
}

func putOne(t *testing.T, s *blob.Store, key, content string) string {
	t.Helper()
	require.NoError(t, s.Put(t.Context(), key, strings.NewReader(content), int64(len(content))))
	for _, v := range versionsOf(t, s, key) {
		if v.Latest {
			return v.ID
		}
	}
	require.Fail(t, "no version")
	return ""
}

func TestLock_OfTheStack(t *testing.T) {
	s := ownBucket(t, true)
	state, err := s.LockState(t.Context())
	require.NoError(t, err)
	require.Equal(t, blob.Lock{Locks: true, Versions: true}, state)

	kept := func(key, version string) {
		t.Helper()
		err := s.DeleteVersion(t.Context(), key, version)
		require.True(t, errs.Is(err, "store_unavailable"), "%v", err)
		r, err := s.GetVersion(t.Context(), key, version)
		require.NoError(t, err)
		require.NoError(t, r.Close())
	}

	until := time.Now().Add(24 * time.Hour)
	one := putOne(t, s, "one", "first")
	_, set, err := s.GetRetention(t.Context(), "one", one)
	require.NoError(t, err)
	require.False(t, set)
	require.NoError(t, s.PutRetention(t.Context(), "one", one, blob.Compliance, until))
	is, set, err := s.GetRetention(t.Context(), "one", one)
	require.NoError(t, err)
	require.True(t, set)
	require.Equal(t, blob.Compliance, is.Mode)
	require.False(t, is.Until.Before(until))
	require.ErrorIs(t, s.PutRetention(t.Context(), "one", one, blob.Compliance, until.Add(-time.Hour)), blob.ErrEarlier)
	kept("one", one)

	held := putOne(t, s, "held", "second")
	on, err := s.GetLegalHold(t.Context(), "held", held)
	require.NoError(t, err)
	require.False(t, on)
	require.NoError(t, s.PutLegalHold(t.Context(), "held", held, true))
	on, err = s.GetLegalHold(t.Context(), "held", held)
	require.NoError(t, err)
	require.True(t, on)
	kept("held", held)

	// A store refuses an end that is over when it arrives, so a slow machine gets a longer time.
	var end time.Time
	for wait := 2 * time.Second; ; wait *= 2 {
		end = time.Now().Add(wait)
		if err = s.PutRetention(t.Context(), "held", held, blob.Compliance, end); err == nil || wait > time.Minute {
			break
		}
	}
	require.NoError(t, err)
	time.Sleep(time.Until(end) + 2*time.Second)
	kept("held", held)
	require.NoError(t, s.PutLegalHold(t.Context(), "held", held, false))
	require.NoError(t, s.DeleteVersion(t.Context(), "held", held), "both ended")
	require.Empty(t, versionsOf(t, s, "held"))
	require.NoError(t, s.DeleteVersion(t.Context(), "held", held), "a missing one is success")
	_, err = s.GetVersion(t.Context(), "held", held)
	require.True(t, errs.Is(err, "not_found"), "%v", err)
}

func TestVersions_OfAnObject(t *testing.T) {
	s := ownBucket(t, true)
	first := putOne(t, s, "a/b", "first")
	second := putOne(t, s, "a/b", "second")
	require.NotEqual(t, first, second)
	require.NoError(t, s.Delete(t.Context(), "a/b"))
	all := versionsOf(t, s, "a/")
	require.Len(t, all, 3)
	require.True(t, all[0].Deleted && all[0].Latest)
	require.Equal(t, []string{second, first}, []string{all[1].ID, all[2].ID})
	r, err := s.GetVersion(t.Context(), "a/b", first)
	require.NoError(t, err)
	b, err := io.ReadAll(r)
	require.NoError(t, err)
	require.NoError(t, r.Close())
	require.Equal(t, "first", string(b))
	for _, v := range all {
		require.Equal(t, "a/b", v.Key)
		require.NoError(t, s.DeleteVersion(t.Context(), v.Key, v.ID))
	}
	require.Empty(t, versionsOf(t, s, "a/"))
}

func TestLock_ABucketOfTheStackWithoutOne(t *testing.T) {
	s := ownBucket(t, false)
	state, err := s.LockState(t.Context())
	require.NoError(t, err)
	require.Equal(t, blob.Lock{}, state)
	require.ErrorIs(t, s.PutRetention(t.Context(), "a", "v1", blob.Governance, time.Now().Add(time.Hour)), blob.ErrNoLock)
	require.ErrorIs(t, s.PutLegalHold(t.Context(), "a", "v1", true), blob.ErrNoLock)
}
