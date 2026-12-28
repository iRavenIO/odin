package blob

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
	"github.com/stretchr/testify/require"

	"github.com/iRavenIO/odin/pkg/errs"
	"github.com/iRavenIO/odin/pkg/ids"
)

type answer struct {
	status int
	body   string
}

const (
	locked   = `<ObjectLockConfiguration><ObjectLockEnabled>Enabled</ObjectLockEnabled></ObjectLockConfiguration>`
	keeps    = `<VersioningConfiguration><Status>Enabled</Status></VersioningConfiguration>`
	keepsNot = `<VersioningConfiguration></VersioningConfiguration>`
)

func fail(status int, code string) answer {
	return answer{status, "<Error><Code>" + code + "</Code></Error>"}
}

// storeOf answers each question, "GET retention" or "DELETE", and writes down what was asked with its body.
func storeOf(t *testing.T, answers map[string]answer) (*Store, *[]string) {
	t.Helper()
	asked := &[]string{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		what := r.Method
		for _, q := range []string{"object-lock", "versioning", "retention", "legal-hold", "versions"} {
			if r.URL.Query().Has(q) {
				what += " " + q
			}
		}
		body, _ := io.ReadAll(r.Body)
		if v := r.URL.Query().Get("versionId"); v != "" {
			require.True(t, strings.HasSuffix(r.URL.Path, "/vor/a/b"), r.URL.Path)
			*asked = append(*asked, what+" "+v+" "+string(body))
		}
		a, ok := answers[what]
		if !ok {
			a = answer{status: 200}
		}
		w.WriteHeader(a.status)
		_, _ = io.WriteString(w, a.body)
	}))
	t.Cleanup(srv.Close)
	s, err := Open(Config{Endpoint: srv.URL, Region: "r", Bucket: "bucket", AccessKey: "a", SecretKey: "s", Tenant: ids.New("tnt"), Product: "vor"})
	require.NoError(t, err)
	return s, asked
}

func withLock(more map[string]answer) map[string]answer {
	more["GET object-lock"], more["GET versioning"] = answer{200, locked}, answer{200, keeps}
	return more
}

func TestLockState_WhatTheStoreAnswers(t *testing.T) {
	for name, c := range map[string]struct {
		lock, versions answer
		want           Lock
		refused        string
	}{
		"both":           {answer{200, locked}, answer{200, keeps}, Lock{true, true}, ""},
		"no lock":        {fail(404, "ObjectLockConfigurationNotFoundError"), answer{200, keeps}, Lock{false, true}, ""},
		"neither":        {fail(404, "ObjectLockConfigurationNotFoundError"), answer{200, keepsNot}, Lock{}, ""},
		"not known":      {fail(501, "NotImplemented"), fail(501, "NotImplemented"), Lock{}, ""},
		"not enabled":    {answer{200, "<ObjectLockConfiguration></ObjectLockConfiguration>"}, answer{200, keeps}, Lock{false, true}, ""},
		"forbidden":      {fail(403, "AccessDenied"), answer{200, keeps}, Lock{}, "AccessDenied"},
		"no bucket":      {fail(404, "NoSuchBucket"), answer{200, keeps}, Lock{}, "NoSuchBucket"},
		"half an answer": {answer{200, locked}, fail(403, "AccessDenied"), Lock{}, "AccessDenied"},
	} {
		t.Run(name, func(t *testing.T) {
			s, _ := storeOf(t, map[string]answer{"GET object-lock": c.lock, "GET versioning": c.versions})
			got, err := s.LockState(t.Context())
			require.Equal(t, c.want, got)
			code, _ := Refusal(err)
			require.Equal(t, c.refused, code)
			require.Equal(t, c.refused == "", err == nil)
		})
	}
}

func TestLock_ABucketWithoutOne(t *testing.T) {
	s, asked := storeOf(t, map[string]answer{"GET object-lock": fail(404, "ObjectLockConfigurationNotFoundError"), "GET versioning": {200, keeps}})
	require.ErrorIs(t, s.PutRetention(t.Context(), "a/b", "v1", Compliance, time.Now().Add(time.Hour)), ErrNoLock)
	require.ErrorIs(t, s.PutLegalHold(t.Context(), "a/b", "v1", true), ErrNoLock)
	_, _, err := s.GetRetention(t.Context(), "a/b", "v1")
	require.ErrorIs(t, err, ErrNoLock)
	_, err = s.GetLegalHold(t.Context(), "a/b", "v1")
	require.ErrorIs(t, err, ErrNoLock)
	require.Empty(t, *asked, "nothing is asked of the object")
}

func TestPutRetention_NeverShorter(t *testing.T) {
	const is = `<Retention><Mode>GOVERNANCE</Mode><RetainUntilDate>2030-01-02T03:04:05Z</RetainUntilDate></Retention>`
	at := time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC)
	s, asked := storeOf(t, withLock(map[string]answer{"GET retention": {200, is}}))
	got, set, err := s.GetRetention(t.Context(), "a/b", "v1")
	require.NoError(t, err)
	require.True(t, set)
	require.Equal(t, Retention{Governance, at}, got)
	for _, mode := range []Mode{Governance, Compliance} {
		require.ErrorIs(t, s.PutRetention(t.Context(), "a/b", "v1", mode, at.Add(-time.Second)), ErrEarlier)
	}
	for _, each := range *asked {
		require.Equal(t, "GET retention v1 ", each)
	}
	*asked = nil
	for until, want := range map[time.Time]string{
		at:                           "2030-01-02T03:04:05Z",
		at.Add(-time.Nanosecond):     "2030-01-02T03:04:05Z",
		at.Add(time.Nanosecond):      "2030-01-02T03:04:06Z",
		at.In(time.FixedZone("", 7)): "2030-01-02T03:04:05Z",
	} {
		*asked = nil
		require.NoError(t, s.PutRetention(t.Context(), "a/b", "v1", Compliance, until))
		require.Len(t, *asked, 2)
		require.Contains(t, (*asked)[1], "PUT retention v1 ")
		require.Contains(t, (*asked)[1], "<Mode>COMPLIANCE</Mode><RetainUntilDate>"+want+"</RetainUntilDate>")
	}
}

func TestLock_AVersionWithoutOne(t *testing.T) {
	s, _ := storeOf(t, withLock(map[string]answer{"GET retention": fail(404, "NoSuchObjectLockConfiguration"),
		"GET legal-hold": fail(404, "NoSuchObjectLockConfiguration")}))
	_, set, err := s.GetRetention(t.Context(), "a/b", "v1")
	require.NoError(t, err)
	require.False(t, set)
	on, err := s.GetLegalHold(t.Context(), "a/b", "v1")
	require.NoError(t, err)
	require.False(t, on)
	require.NoError(t, s.PutRetention(t.Context(), "a/b", "v1", Compliance, time.Now().Add(time.Hour)))
}

// A fault is never told as a version without a lock.
func TestLock_AFaultOfTheStore(t *testing.T) {
	for code, status := range map[string]int{"AccessDenied": 403, "InvalidRequest": 400} {
		s, asked := storeOf(t, withLock(map[string]answer{"GET retention": fail(status, code), "GET legal-hold": fail(status, code)}))
		_, _, err := s.GetRetention(t.Context(), "a/b", "v1")
		require.True(t, errs.Is(err, "store_unavailable"))
		_, err = s.GetLegalHold(t.Context(), "a/b", "v1")
		require.True(t, errs.Is(err, "store_unavailable"))
		require.Error(t, s.PutRetention(t.Context(), "a/b", "v1", Compliance, time.Now().Add(time.Hour)))
		require.NotContains(t, strings.Join(*asked, "\n"), "PUT")
	}
	s, _ := storeOf(t, withLock(map[string]answer{"GET retention": fail(404, "NoSuchVersion")}))
	_, _, err := s.GetRetention(t.Context(), "a/b", "v1")
	require.True(t, errs.Is(err, "not_found"))
}

func TestLock_HalfAnAnswer(t *testing.T) {
	for _, body := range []string{"<Mode>COMPLIANCE</Mode>", "<RetainUntilDate>2030-01-02T03:04:05Z</RetainUntilDate>",
		"<Mode>compliance</Mode><RetainUntilDate>2030-01-02T03:04:05Z</RetainUntilDate>"} {
		s, asked := storeOf(t, withLock(map[string]answer{"GET retention": {200, "<Retention>" + body + "</Retention>"}}))
		_, _, err := s.GetRetention(t.Context(), "a/b", "v1")
		require.True(t, errs.Is(err, "store_unavailable"), body)
		require.Error(t, s.PutRetention(t.Context(), "a/b", "v1", Compliance, time.Now().Add(time.Hour)))
		require.NotContains(t, strings.Join(*asked, "\n"), "PUT")
	}
	s, _ := storeOf(t, withLock(map[string]answer{"GET retention": {200, "<Retention></Retention>"}}))
	_, set, err := s.GetRetention(t.Context(), "a/b", "v1")
	require.NoError(t, err)
	require.False(t, set)
	for _, status := range []string{"on", "", "x"} {
		s, _ := storeOf(t, withLock(map[string]answer{"GET legal-hold": {200, "<LegalHold><Status>" + status + "</Status></LegalHold>"}}))
		_, err := s.GetLegalHold(t.Context(), "a/b", "v1")
		require.True(t, errs.Is(err, "store_unavailable"), status)
	}
}

func TestLegalHold(t *testing.T) {
	for status, want := range map[string]bool{"ON": true, "OFF": false} {
		s, asked := storeOf(t, withLock(map[string]answer{"GET legal-hold": {200, "<LegalHold><Status>" + status + "</Status></LegalHold>"}}))
		on, err := s.GetLegalHold(t.Context(), "a/b", "v1")
		require.NoError(t, err)
		require.Equal(t, want, on)
		require.NoError(t, s.PutLegalHold(t.Context(), "a/b", "v1", want))
		require.Contains(t, (*asked)[1], "<Status>"+status+"</Status>")
	}
}

func TestVersion_NeedsItsNameAndAKey(t *testing.T) {
	s, asked := storeOf(t, withLock(map[string]answer{}))
	for _, c := range [][2]string{{"a/b", ""}, {"../a", "v1"}, {"", "v1"}} {
		_, err := s.GetVersion(t.Context(), c[0], c[1])
		require.Error(t, err)
		require.Error(t, s.DeleteVersion(t.Context(), c[0], c[1]))
		require.Error(t, s.PutRetention(t.Context(), c[0], c[1], Compliance, time.Now().Add(time.Hour)))
		require.Error(t, s.PutLegalHold(t.Context(), c[0], c[1], true))
	}
	require.Error(t, s.PutRetention(t.Context(), "a/b", "v1", "COMPLIANCE", time.Now().Add(time.Hour)))
	require.Error(t, s.PutRetention(t.Context(), "a/b", "v1", Compliance, time.Time{}))
	require.Empty(t, *asked)
}

func TestDeleteVersion_WhatTheStoreAnswers(t *testing.T) {
	for code, status := range map[string]int{"": 204, "NoSuchVersion": 404, "NoSuchKey": 404, "AccessDenied": 403} {
		a := answer{status: status}
		if code != "" {
			a = fail(status, code)
		}
		s, asked := storeOf(t, map[string]answer{"DELETE": a})
		err := s.DeleteVersion(t.Context(), "a/b", "v1")
		require.Equal(t, []string{"DELETE v1 "}, *asked)
		if code != "AccessDenied" {
			require.NoError(t, err, code)
			continue
		}
		told, _ := Refusal(err)
		require.Equal(t, code, told)
	}
}

func TestListVersions(t *testing.T) {
	var s *Store
	const entry = `<%s><Key>%s</Key><VersionId>%s</VersionId><IsLatest>%t</IsLatest><LastModified>2030-01-02T03:04:05Z</LastModified><Size>%d</Size></%[1]s>`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, s.prefix+"a", r.URL.Query().Get("prefix"))
		if r.URL.Query().Get("key-marker") == "" {
			_, _ = io.WriteString(w, `<ListVersionsResult><IsTruncated>true</IsTruncated><NextKeyMarker>x</NextKeyMarker><NextVersionIdMarker>y</NextVersionIdMarker>`+
				fmt.Sprintf(entry, "DeleteMarker", s.prefix+"a/b", "v2", true, 0)+fmt.Sprintf(entry, "Version", s.prefix+"a/b", "v1", false, 5)+`</ListVersionsResult>`)
			return
		}
		w.WriteHeader(403)
		_, _ = io.WriteString(w, "<Error><Code>AccessDenied</Code></Error>")
	}))
	defer srv.Close()
	s, err := Open(Config{Endpoint: srv.URL, Region: "r", Bucket: "bucket", AccessKey: "a", SecretKey: "s", Tenant: ids.New("tnt"), Product: "vor"})
	require.NoError(t, err)
	at := time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC)
	var got []Version
	var wrong []error
	for v, err := range s.ListVersions(t.Context(), "a") {
		if err != nil {
			wrong = append(wrong, err)
			continue
		}
		got = append(got, v)
	}
	require.Equal(t, []Version{{"a/b", "v2", 0, at, true, true}, {"a/b", "v1", 5, at, false, false}}, got)
	require.Len(t, wrong, 1, "a list that breaks off says so")
	for range s.ListVersions(t.Context(), "a") {
		break
	}
}

// onePage answers every question with the same page, which says that more follow.
type onePage struct {
	page   string
	closed func()
}

func (p onePage) RoundTrip(r *http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Request: r, Body: body{strings.NewReader(p.page), p.closed}}, nil
}

func (p onePage) store(t *testing.T) *Store {
	t.Helper()
	c, err := minio.New("store.example", &minio.Options{Creds: credentials.NewStaticV4("a", "s", ""), Region: "r", Transport: p})
	require.NoError(t, err)
	return &Store{c: c, bucket: "bucket"}
}

type body struct {
	io.Reader
	closed func()
}

func (b body) Close() error {
	b.closed()
	return nil
}

// The client library ends the list without a word when the caller leaves between two pages, but not each time.
func TestList_TheCallerLeavesBetweenPages(t *testing.T) {
	const versions = `<ListVersionsResult><IsTruncated>true</IsTruncated><NextKeyMarker>x</NextKeyMarker><NextVersionIdMarker>y</NextVersionIdMarker>` +
		`<Version><Key>a</Key><VersionId>v1</VersionId></Version></ListVersionsResult>`
	const objects = `<ListBucketResult><IsTruncated>true</IsTruncated><NextContinuationToken>x</NextContinuationToken>` +
		`<Contents><Key>a</Key></Contents></ListBucketResult>`
	for range 50 {
		ctx, cancel := context.WithCancel(t.Context())
		var last error
		for _, err := range (onePage{versions, cancel}).store(t).ListVersions(ctx, "") {
			last = err
		}
		cancel()
		require.ErrorIs(t, last, context.Canceled)

		ctx, cancel = context.WithCancel(t.Context())
		out, err := (onePage{objects, cancel}).store(t).List(ctx, "", "")
		cancel()
		require.ErrorIs(t, err, context.Canceled)
		require.Nil(t, out)
	}
}

func TestList_StopsAtAThousand(t *testing.T) {
	page := `<ListBucketResult><IsTruncated>true</IsTruncated><NextContinuationToken>x</NextContinuationToken>` +
		strings.Repeat(`<Contents><Key>a</Key></Contents>`, 300) + `</ListBucketResult>`
	out, err := (onePage{page, func() {}}).store(t).List(t.Context(), "", "")
	require.NoError(t, err)
	require.Len(t, out, 1000)
}

// Nothing here waits, so no goroutine is on its way out when they are counted.
func TestList_LeftEarlyLeavesNothingBehind(t *testing.T) {
	versions := (onePage{`<ListVersionsResult><IsTruncated>true</IsTruncated><NextKeyMarker>x</NextKeyMarker><NextVersionIdMarker>y</NextVersionIdMarker>` +
		strings.Repeat(`<Version><Key>a</Key><VersionId>v1</VersionId></Version>`, 100) + `</ListVersionsResult>`, func() {}}).store(t)
	objects := (onePage{`<ListBucketResult><IsTruncated>true</IsTruncated><NextContinuationToken>x</NextContinuationToken>` +
		strings.Repeat(`<Contents><Key>a</Key></Contents>`, 300) + `</ListBucketResult>`, func() {}}).store(t)
	before := runtime.NumGoroutine()
	for range 100 {
		for _, err := range versions.ListVersions(t.Context(), "") {
			require.NoError(t, err)
			break
		}
	}
	require.Less(t, runtime.NumGoroutine(), before+50, "versions")
	before = runtime.NumGoroutine()
	for range 100 {
		out, err := objects.List(t.Context(), "", "")
		require.NoError(t, err)
		require.Len(t, out, 1000)
	}
	require.Less(t, runtime.NumGoroutine(), before+50, "objects")
}
