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
