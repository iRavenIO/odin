// Package blob reads and writes the object store, always under the tenant's and the product's own path.
package blob

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"io"
	"iter"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"

	"github.com/iRavenIO/odin/pkg/errs"
	"github.com/iRavenIO/odin/pkg/ids"
)

// Config says where the store is and whose path is used.
type Config struct {
	Endpoint, Region, Bucket, AccessKey, SecretKey string
	Tenant, Product                                string
	// VirtualHost puts the bucket into the host's name; without it the bucket is in the path.
	VirtualHost bool
	// Dial, if set, makes every connection, and no proxy of the environment is used.
	Dial func(ctx context.Context, network, address string) (net.Conn, error)
}

// Store is one product's part of the bucket.
type Store struct {
	c              *minio.Client
	bucket, prefix string
}

// Object is one entry of a list. Key is without the tenant's and the product's path.
type Object struct {
	Key      string
	Size     int64
	Modified time.Time
	// ETag is that of the store, without quotes. It is the MD5 of the bytes only for some objects.
	ETag string
}

// Open prepares the client. It sends nothing.
func Open(cfg Config) (*Store, error) {
	u, err := url.Parse(cfg.Endpoint)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return nil, errors.New("blob: the endpoint is not http:// or https://")
	}
	if !ids.Valid(cfg.Tenant, "tnt") || cfg.Product == "" || strings.Contains(cfg.Product, "/") {
		return nil, errors.New("blob: a tenant and a product are needed")
	}
	o := &minio.Options{Creds: credentials.NewStaticV4(cfg.AccessKey, cfg.SecretKey, ""),
		Secure: u.Scheme == "https", Region: cfg.Region, BucketLookup: minio.BucketLookupPath}
	if cfg.VirtualHost {
		o.BucketLookup = minio.BucketLookupDNS
	}
	t, err := minio.DefaultTransport(o.Secure)
	if err != nil {
		return nil, errors.New("blob: the connection cannot be prepared")
	}
	if cfg.Dial != nil {
		t.DialContext, t.Proxy = cfg.Dial, nil
	}
	o.Transport = answers{t}
	c, err := minio.New(u.Host, o)
	if err != nil {
		return nil, errors.New("blob: the settings of the object store are wrong")
	}
	return &Store{c, cfg.Bucket, cfg.Tenant + "/" + cfg.Product + "/"}, nil
}

// answers looks at the answers to a list for one that says success and is no list. The client takes it for a list
// without objects.
type answers struct{ http.RoundTripper }

type wrongKey struct{}

// wrong says that an answer to a list was none. The code is there when it was an error of the store.
type wrong struct {
	is     bool
	code   string
	status int
}

func (w wrong) fault() error {
	return &refusal{errs.New("store_unavailable", map[string]any{"store": "object"}), w.code, w.status}
}

func (a answers) RoundTrip(r *http.Request) (*http.Response, error) {
	res, err := a.RoundTripper.RoundTrip(r)
	w, ok := r.Context().Value(wrongKey{}).(*wrong)
	// The client may ask for the region of the bucket first, with the same context.
	if err != nil || !ok || res.StatusCode/100 != 2 || r.URL.Query().Has("location") {
		return res, err
	}
	w.status = res.StatusCode
	if w.status != http.StatusOK {
		w.is = true
		return res, nil
	}
	list := "ListBucketResult"
	if r.URL.Query().Has("versions") {
		list = "ListVersionsResult"
	}
	var read bytes.Buffer
	d := xml.NewDecoder(io.TeeReader(res.Body, &read))
	for {
		t, err := d.Token()
		if err != nil {
			w.is = true
			break
		}
		if first, ok := t.(xml.StartElement); ok {
			w.is = first.Name.Local != list
			if first.Name.Local == "Error" {
				var e struct{ Code string }
				_ = d.DecodeElement(&e, &first)
				w.code = e.Code
			}
			break
		}
	}
	res.Body = struct {
		io.Reader
		io.Closer
	}{io.MultiReader(&read, res.Body), res.Body}
	return res, nil
}

var errKey = errors.New("blob: not a key")

func (s *Store) path(key string) (string, error) {
	if key == "" || len(key) > 900 {
		return "", errKey
	}
	for _, part := range strings.Split(key, "/") {
		if part == "" || part == "." || part == ".." {
			return "", errKey
		}
	}
	return s.prefix + key, nil
}

func fault(err error) error {
	if err == nil || errors.Is(err, context.Canceled) || errors.Is(err, io.EOF) {
		return err
	}
	if minio.ToErrorResponse(err).Code == "NoSuchKey" {
		return errs.New("not_found")
	}
	r := minio.ToErrorResponse(err)
	return &refusal{errs.New("store_unavailable", map[string]any{"store": "object"}), r.Code, r.StatusCode}
}

// refusal keeps the store's code and status beside the error that is told. The store's own words are dropped.
type refusal struct {
	told   *errs.Error
	code   string
	status int
}

func (r *refusal) Error() string { return r.told.Error() }
func (r *refusal) Unwrap() error { return r.told }

// Refusal gives the code and HTTP status the store answered with; both are empty when it did not answer.
func Refusal(err error) (code string, status int) {
	var r *refusal
	if errors.As(err, &r) {
		return r.code, r.status
	}
	return "", 0
}

// unknownPart is the length of a part when the size of an object is not known. The client holds one part in memory,
// and without this it takes parts of about 512 MB. At most 10,000 parts make an object, so 160 GB fit.
const unknownPart = 16 << 20

// Put writes an object, over an older one if there is one. A size of -1 is one that is not known.
func (s *Store) Put(ctx context.Context, key string, r io.Reader, size int64) error {
	_, err := s.PutTold(ctx, key, r, size)
	return err
}

// PutTold is Put, and gives the ETag of what was written.
func (s *Store) PutTold(ctx context.Context, key string, r io.Reader, size int64) (etag string, err error) {
	p, err := s.path(key)
	if err != nil {
		return "", err
	}
	o := minio.PutObjectOptions{ContentType: "application/octet-stream"}
	if size < 0 {
		o.PartSize = unknownPart
	}
	told, err := s.c.PutObject(ctx, s.bucket, p, r, size, o)
	return told.ETag, fault(err)
}

// PutIfAbsent writes an object only if there is none, and tells whether it did. Of several writers one succeeds.
// The size must be known: the condition holds for an upload in one piece.
func (s *Store) PutIfAbsent(ctx context.Context, key string, r io.Reader, size int64) (bool, error) {
	_, put, err := s.PutIfAbsentTold(ctx, key, r, size)
	return put, err
}

// PutIfAbsentTold is PutIfAbsent, and gives the ETag of what was written.
func (s *Store) PutIfAbsentTold(ctx context.Context, key string, r io.Reader, size int64) (etag string, put bool, err error) {
	p, err := s.path(key)
	if err != nil {
		return "", false, err
	}
	if size < 0 {
		return "", false, errors.New("blob: the size must be known")
	}
	o := minio.PutObjectOptions{ContentType: "application/octet-stream", DisableMultipart: true}
	o.SetMatchETagExcept("*")
	told, err := s.c.PutObject(ctx, s.bucket, p, r, size, o)
	if minio.ToErrorResponse(err).StatusCode == http.StatusPreconditionFailed {
		return "", false, nil
	}
	return told.ETag, err == nil, fault(err)
}

// Stat tells of one object without its bytes.
func (s *Store) Stat(ctx context.Context, key string) (Object, error) {
	p, err := s.path(key)
	if err != nil {
		return Object{}, err
	}
	i, err := s.c.StatObject(ctx, s.bucket, p, minio.StatObjectOptions{})
	if err != nil {
		return Object{}, fault(err)
	}
	return Object{key, i.Size, i.LastModified, i.ETag}, nil
}

// Get opens an object. The caller closes it.
func (s *Store) Get(ctx context.Context, key string) (io.ReadCloser, error) {
	return s.get(ctx, key, minio.GetObjectOptions{})
}

// GetRange opens length bytes of an object from offset on.
func (s *Store) GetRange(ctx context.Context, key string, offset, length int64) (io.ReadCloser, error) {
	var o minio.GetObjectOptions
	if offset < 0 || length < 1 {
		return nil, errors.New("blob: not a range")
	}
	if err := o.SetRange(offset, offset+length-1); err != nil {
		return nil, errors.New("blob: not a range")
	}
	return s.get(ctx, key, o)
}

func (s *Store) get(ctx context.Context, key string, o minio.GetObjectOptions) (io.ReadCloser, error) {
	p, err := s.path(key)
	if err != nil {
		return nil, err
	}
	// The core call sends the request at once, so a missing object is known here and not at the first read.
	body, _, _, err := (&minio.Core{Client: s.c}).GetObject(ctx, s.bucket, p, o)
	if err != nil {
		return nil, fault(err)
	}
	return body, nil
}

// Delete removes an object. A missing one is success.
func (s *Store) Delete(ctx context.Context, key string) error {
	p, err := s.path(key)
	if err != nil {
		return err
	}
	err = fault(s.c.RemoveObject(ctx, s.bucket, p, minio.RemoveObjectOptions{}))
	if errs.Is(err, "not_found") {
		return nil
	}
	return err
}

// List returns up to 1,000 objects whose key begins with prefix, in order, after the key after.
func (s *Store) List(ctx context.Context, prefix, after string) ([]Object, error) {
	o := minio.ListObjectsOptions{Recursive: true}
	if after != "" {
		o.StartAfter = s.prefix + after
	}
	var out []Object
	for i, err := range s.list(ctx, prefix, o) {
		if err != nil {
			return nil, err
		}
		if out = append(out, i); len(out) == 1000 {
			break
		}
	}
	return out, nil
}

// Folder gives every object right below a folder and every folder there, in the order of the store, page by page. A folder has a
// key with a slash at its end and the size -1. prefix is empty or ends with a slash. An error is the last thing that it gives.
func (s *Store) Folder(ctx context.Context, prefix string) iter.Seq2[Object, error] {
	return s.list(ctx, prefix, minio.ListObjectsOptions{})
}

func (s *Store) list(ctx context.Context, prefix string, o minio.ListObjectsOptions) iter.Seq2[Object, error] {
	o.Prefix = s.prefix + prefix
	return func(yield func(Object, error) bool) {
		var w wrong
		for i := range s.c.ListObjectsIter(context.WithValue(ctx, wrongKey{}, &w), s.bucket, o) {
			if w.is {
				break
			}
			if i.Err != nil {
				yield(Object{}, fault(i.Err))
				return
			}
			out := Object{strings.TrimPrefix(i.Key, s.prefix), i.Size, i.LastModified, i.ETag}
			if !o.Recursive && strings.HasSuffix(i.Key, "/") {
				out.Size = -1
			}
			if !yield(out, nil) {
				return
			}
		}
		// The client ends the list without a word when the context ended between two pages.
		if err := ctx.Err(); err != nil {
			yield(Object{}, fault(err))
		} else if w.is {
			yield(Object{}, w.fault())
		}
	}
}

// Versions tells whether the bucket has old versions of objects: versioning is enabled, or it is suspended, which keeps
// those that are there. A store that does not know the question has none.
func (s *Store) Versions(ctx context.Context) (bool, error) {
	v, err := s.c.GetBucketVersioning(ctx, s.bucket)
	if minio.ToErrorResponse(err).StatusCode == http.StatusNotImplemented {
		return false, nil
	}
	if err != nil {
		return false, fault(err)
	}
	return v.Enabled() || v.Suspended(), nil
}

// Presign makes an address that allows one method on one object for a while.
func (s *Store) Presign(ctx context.Context, method, key string, life time.Duration) (string, error) {
	p, err := s.path(key)
	if err != nil {
		return "", err
	}
	if method != http.MethodGet && method != http.MethodPut {
		return "", errors.New("blob: only GET and PUT are signed")
	}
	u, err := s.c.Presign(ctx, method, s.bucket, p, life, nil)
	if err != nil {
		return "", fault(err)
	}
	return u.String(), nil
}

// signable are the headers PresignPut may bind an upload to. Others (an ACL, a storage class, the
// host) are refused, so a caller cannot give the uploader more than one object of one form.
var signable = map[string]bool{"Content-Type": true, "Content-Length": true, "Content-Md5": true, "X-Amz-Checksum-Sha256": true}

// PresignPut makes an address for one upload of one object for a while. The headers are signed
// with it: the uploader must send each of them with the same value, or the store refuses. With
// Content-Length and X-Amz-Checksum-Sha256 that fixes the size and the bytes of the object.
func (s *Store) PresignPut(ctx context.Context, key string, headers http.Header, life time.Duration) (string, error) {
	p, err := s.path(key)
	if err != nil {
		return "", err
	}
	if len(headers) == 0 {
		return "", errors.New("blob: PresignPut needs the headers to sign")
	}
	signed := http.Header{}
	for name, values := range headers {
		name = http.CanonicalHeaderKey(name)
		if !signable[name] || len(values) != 1 || values[0] == "" {
			return "", errors.New("blob: this header cannot be signed: " + name)
		}
		signed.Set(name, values[0])
	}
	u, err := s.c.PresignHeader(ctx, http.MethodPut, s.bucket, p, life, nil, signed)
	if err != nil {
		return "", fault(err)
	}
	return u.String(), nil
}
