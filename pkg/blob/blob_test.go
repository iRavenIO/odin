package blob

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/iRavenIO/odin/pkg/errs"
	"github.com/iRavenIO/odin/pkg/ids"
)

func store(t *testing.T) (*Store, string) {
	t.Helper()
	tenant := ids.New("tnt")
	s, err := Open(Config{Endpoint: "http://127.0.0.1:1", Region: "us-east-1", Bucket: "bucket", AccessKey: "a", SecretKey: "s", Tenant: tenant, Product: "muninn"})
	require.NoError(t, err)
	return s, tenant
}

func TestPath_AlwaysUnderTenantAndProduct(t *testing.T) {
	s, tenant := store(t)
	p, err := s.path("a/b")
	require.NoError(t, err)
	require.Equal(t, tenant+"/muninn/a/b", p)
	for _, bad := range []string{"", "/a", "a//b", "../saga/x", "a/../../x", "a/."} {
		_, err := s.path(bad)
		require.Error(t, err, bad)
	}
}

func TestOpen_NeedsATenant(t *testing.T) {
	_, err := Open(Config{Endpoint: "http://a", Product: "muninn"})
	require.Error(t, err)
}

func TestPresign_OneMethodOneObject(t *testing.T) {
	s, tenant := store(t)
	u, err := s.Presign(context.Background(), http.MethodGet, "a", time.Minute)
	require.NoError(t, err)
	require.True(t, strings.HasPrefix(u, "http://127.0.0.1:1/bucket/"+tenant+"/muninn/a?"))
	_, err = s.Presign(context.Background(), http.MethodDelete, "a", time.Minute)
	require.Error(t, err)
}

// With a dial function every connection is made by it, and a proxy of the environment is not asked.
func TestOpen_DialFunctionMakesEveryConnection(t *testing.T) {
	t.Setenv("HTTP_PROXY", "http://proxy.invalid:3128")
	var asked []string
	s, err := Open(Config{Endpoint: "http://store.example:9000", Region: "r", Bucket: "bucket", AccessKey: "a", SecretKey: "s",
		Tenant: ids.New("tnt"), Product: "odin", Dial: func(_ context.Context, _, address string) (net.Conn, error) {
			asked = append(asked, address)
			return nil, errors.New("refused by the test")
		}})
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	require.Error(t, s.Delete(ctx, "a"))
	require.NotEmpty(t, asked)
	for _, a := range asked {
		require.Equal(t, "store.example:9000", a)
	}
}

// An upload of unknown size goes out in parts that a service can hold in memory.
func TestPut_UnknownSizeGoesInSmallParts(t *testing.T) {
	var mu sync.Mutex
	sizes := map[string]string{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		q := r.URL.Query()
		switch {
		case r.Method == http.MethodPost && q.Has("uploads"):
			_, _ = fmt.Fprint(w, "<InitiateMultipartUploadResult><UploadId>u</UploadId></InitiateMultipartUploadResult>")
		case r.Method == http.MethodPost:
			_, _ = fmt.Fprint(w, "<CompleteMultipartUploadResult><Bucket>bucket</Bucket><ETag>e</ETag></CompleteMultipartUploadResult>")
		default:
			size := r.Header.Get("X-Amz-Decoded-Content-Length")
			if size == "" {
				size = fmt.Sprint(r.ContentLength)
			}
			mu.Lock()
			sizes[q.Get("partNumber")] = size
			mu.Unlock()
			w.Header().Set("ETag", `"e"`)
		}
	}))
	defer srv.Close()
	s, err := Open(Config{Endpoint: srv.URL, Region: "r", Bucket: "bucket", AccessKey: "a", SecretKey: "s",
		Tenant: ids.New("tnt"), Product: "muninn"})
	require.NoError(t, err)
	body := io.LimitReader(zeros{}, unknownPart+5)
	require.NoError(t, s.Put(t.Context(), "a", body, -1))
	require.Equal(t, map[string]string{"1": fmt.Sprint(unknownPart), "2": "5"}, sizes)
}

type zeros struct{}

func (zeros) Read(p []byte) (int, error) {
	clear(p)
	return len(p), nil
}

// The named headers are part of what is signed, so the store refuses an upload that sends others.
func TestPresignPut_SignsTheHeaders(t *testing.T) {
	s, tenant := store(t)
	h := http.Header{"Content-Type": {"image/png"}, "Content-Length": {"5"}, "X-Amz-Checksum-Sha256": {"LPJNul+wow4m6DsqxbninhsWHlwfp0JecwQzYpOLmCQ="}}
	u, err := s.PresignPut(context.Background(), "a", h, time.Minute)
	require.NoError(t, err)
	require.True(t, strings.HasPrefix(u, "http://127.0.0.1:1/bucket/"+tenant+"/muninn/a?"))
	signed := strings.SplitN(strings.SplitN(u, "X-Amz-SignedHeaders=", 2)[1], "&", 2)[0]
	for _, name := range []string{"content-type", "content-length", "x-amz-checksum-sha256", "host"} {
		require.Contains(t, signed, name)
	}
	require.NotContains(t, u, "LPJNul", "a value of a header is not in the address")
	_, err = s.PresignPut(context.Background(), "../x", h, time.Minute)
	require.Error(t, err)
	_, err = s.PresignPut(context.Background(), "a", nil, time.Minute)
	require.Error(t, err, "without headers Presign is the function to use")
}

func TestPresignPut_OnlyTheNamedHeaders(t *testing.T) {
	s, _ := store(t)
	for _, h := range []http.Header{{"X-Amz-Acl": {"public-read"}}, {"Host": {"elsewhere"}}, {"Content-Type": {"a", "b"}}, {"Content-Type": {""}}} {
		_, err := s.PresignPut(context.Background(), "a", h, time.Minute)
		require.Error(t, err, h)
	}
}

func TestVersions_WhatTheStoreAnswers(t *testing.T) {
	const form = `<VersioningConfiguration xmlns="http://s3.amazonaws.com/doc/2006-03-01/">%s</VersioningConfiguration>`
	for name, c := range map[string]struct {
		status  int
		body    string
		want    bool
		refused string
	}{
		"never set": {200, fmt.Sprintf(form, ""), false, ""},
		"enabled":   {200, fmt.Sprintf(form, "<Status>Enabled</Status>"), true, ""},
		"suspended": {200, fmt.Sprintf(form, "<Status>Suspended</Status>"), true, ""},
		"not known": {501, "<Error><Code>NotImplemented</Code></Error>", false, ""},
		"no words":  {501, "", false, ""},
		"forbidden": {403, "<Error><Code>AccessDenied</Code></Error>", false, "AccessDenied"},
		"no bucket": {404, "<Error><Code>NoSuchBucket</Code></Error>", false, "NoSuchBucket"},
	} {
		t.Run(name, func(t *testing.T) {
			var asked []string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				asked = append(asked, r.Method+" "+r.URL.RequestURI())
				w.WriteHeader(c.status)
				_, _ = io.WriteString(w, c.body)
			}))
			defer srv.Close()
			s, err := Open(Config{Endpoint: srv.URL, Region: "r", Bucket: "bucket", AccessKey: "a", SecretKey: "s",
				Tenant: ids.New("tnt"), Product: "vor"})
			require.NoError(t, err)
			got, err := s.Versions(t.Context())
			require.Equal(t, c.want, got)
			require.Equal(t, []string{"GET /bucket/?versioning="}, asked)
			if c.refused == "" {
				require.NoError(t, err)
				return
			}
			code, status := Refusal(err)
			require.Equal(t, c.refused, code)
			require.Equal(t, c.status, status)
		})
	}
}

func TestList_AnErrorWithStatus200(t *testing.T) {
	const page = `<ListBucketResult><IsTruncated>true</IsTruncated><NextContinuationToken>n</NextContinuationToken>` +
		`<Contents><Key>tnt_x/p/a</Key><Size>1</Size></Contents></ListBucketResult>`
	const refused = `<?xml version="1.0"?>` + "\n" + `<Error><Code>AccessDenied</Code><Message>no</Message></Error>`
	for name, c := range map[string]struct {
		pages []string
		code  string
		fails bool
	}{
		"an error":                {[]string{refused}, "AccessDenied", true},
		"an error without a code": {[]string{`<Error/>`}, "", true},
		"an error cut short":      {[]string{`<Error><Code>Acc`}, "", true},
		"on the second page":      {[]string{page, refused}, "AccessDenied", true},
		"nothing there":           {[]string{`<?xml version="1.0"?><ListBucketResult></ListBucketResult>`}, "", false},
	} {
		asked := 0
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, c.pages[asked])
			asked++
		}))
		s, err := Open(Config{Endpoint: srv.URL, Region: "r", Bucket: "bucket", AccessKey: "a", SecretKey: "s", Tenant: ids.New("tnt"), Product: "p"})
		require.NoError(t, err)
		out, err := s.List(t.Context(), "", "")
		srv.Close()
		require.Empty(t, out, name)
		require.Equal(t, len(c.pages), asked, name)
		if !c.fails {
			require.NoError(t, err, name)
			continue
		}
		require.True(t, errs.Is(err, "store_unavailable"), "%s: %v", name, err)
		code, status := Refusal(err)
		require.Equal(t, c.code, code, name)
		require.Equal(t, http.StatusOK, status, name)
	}
}
