//go:build integration

package blob_test

import (
	"context"
	"io"
	"net/url"
	"strings"
	"testing"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
	"github.com/stretchr/testify/require"

	"github.com/iRavenIO/odin/pkg/blob"
	"github.com/iRavenIO/odin/pkg/errs"
	"github.com/iRavenIO/odin/pkg/ids"
	"github.com/iRavenIO/odin/pkg/testkit"
)

func TestPutIfAbsent_OfBrokkr(t *testing.T) {
	s := testkit.Stack(t).Blob("brokkr")
	t.Cleanup(func() { require.NoError(t, s.Delete(context.Background(), "bundle")) })
	put := func(content string) bool {
		t.Helper()
		wrote, err := s.PutIfAbsent(t.Context(), "bundle", strings.NewReader(content), int64(len(content)))
		require.NoError(t, err)
		return wrote
	}
	require.True(t, put("first"))
	require.False(t, put("second"))
	r, err := s.Get(t.Context(), "bundle")
	require.NoError(t, err)
	defer func() { _ = r.Close() }()
	got, err := io.ReadAll(r)
	require.NoError(t, err)
	require.Equal(t, "first", string(got))
}

func TestVersions_OfTheStack(t *testing.T) {
	e := testkit.Stack(t)
	kept, err := e.Blob("vor").Versions(t.Context())
	require.NoError(t, err)
	require.False(t, kept, "nobody turned versioning on for the bucket of the stack")

	// A bucket of the test's own goes through the other states.
	u, err := url.Parse(e.Var("DEV_OBJECT_STORE_ENDPOINT"))
	require.NoError(t, err)
	region, key, secret := e.Var("DEV_OBJECT_STORE_REGION"), e.Var("DEV_OBJECT_STORE_ACCESS_KEY"), e.Var("DEV_OBJECT_STORE_SECRET_KEY")
	c, err := minio.New(u.Host, &minio.Options{Creds: credentials.NewStaticV4(key, secret, ""), Region: region,
		Secure: u.Scheme == "https", BucketLookup: minio.BucketLookupPath})
	require.NoError(t, err)
	bucket := "odin-test-" + strings.ToLower(strings.TrimPrefix(ids.New("tst"), "tst_"))
	require.NoError(t, c.MakeBucket(t.Context(), bucket, minio.MakeBucketOptions{Region: region}))
	t.Cleanup(func() { require.NoError(t, c.RemoveBucket(context.Background(), bucket)) })
	s, err := blob.Open(blob.Config{Endpoint: u.String(), Region: region, Bucket: bucket, AccessKey: key, SecretKey: secret,
		Tenant: e.Tenant, Product: "vor"})
	require.NoError(t, err)
	versions := func() bool {
		t.Helper()
		kept, err := s.Versions(t.Context())
		require.NoError(t, err)
		return kept
	}
	require.False(t, versions())
	require.NoError(t, c.EnableVersioning(t.Context(), bucket))
	require.True(t, versions())
	require.NoError(t, c.SuspendVersioning(t.Context(), bucket))
	require.True(t, versions(), "old versions stay when versioning is suspended")
}

func TestFolder_OfTheStack(t *testing.T) {
	s := testkit.Stack(t).Blob("brokkr")
	keys := []string{"f/a", "f/b/one", "f/b/two", "f/b.txt", "g"}
	t.Cleanup(func() {
		for _, k := range keys {
			require.NoError(t, s.Delete(context.Background(), k))
		}
	})
	tags := map[string]string{"f/b/": ""}
	for _, k := range keys {
		tag, err := s.PutTold(t.Context(), k, strings.NewReader(k), int64(len(k)))
		require.NoError(t, err)
		require.NotEmpty(t, tag)
		tags[k] = tag
	}
	var got []string
	for o, err := range s.Folder(t.Context(), "f/") {
		require.NoError(t, err)
		got = append(got, o.Key)
		require.Equal(t, tags[o.Key], o.ETag)
		if o.Key == "f/b/" {
			require.EqualValues(t, -1, o.Size)
			continue
		}
		told, err := s.Stat(t.Context(), o.Key)
		require.NoError(t, err)
		require.Equal(t, []any{o.Key, o.Size, o.ETag}, []any{told.Key, told.Size, told.ETag})
		require.EqualValues(t, len(o.Key), o.Size)
		require.False(t, told.Modified.IsZero())
	}
	require.ElementsMatch(t, []string{"f/a", "f/b/", "f/b.txt"}, got)
	tag, put, err := s.PutIfAbsentTold(t.Context(), "g", strings.NewReader("x"), 1)
	require.NoError(t, err)
	require.False(t, put)
	require.Empty(t, tag)
	_, err = s.Stat(t.Context(), "none")
	require.True(t, errs.Is(err, "not_found"))
}
