package config

import (
	"context"
	"crypto/sha512"
	"encoding/base64"
	"errors"
	"io"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/iRavenIO/odin/internal/domain"
	"github.com/iRavenIO/odin/internal/store"
	"github.com/iRavenIO/odin/pkg/authz"
	"github.com/iRavenIO/odin/pkg/credential"
	"github.com/iRavenIO/odin/pkg/errs"
	"github.com/iRavenIO/odin/pkg/httpx"
	"github.com/iRavenIO/odin/pkg/logx"
	"github.com/iRavenIO/odin/pkg/queue"
)

// DocumentChanged is the subject that tells of a write of a document. It never has the content.
const DocumentChanged = "odin.odin.document.changed"

// Document is a document as the routes describe it. Version 0 was never written.
type Document struct {
	Name      string  `json:"name"`
	Label     string  `json:"label"`
	Version   int64   `json:"version"`
	Empty     bool    `json:"empty"`
	MediaType string  `json:"media_type"`
	Size      int64   `json:"size"`
	UpdatedBy *string `json:"updated_by"`
	UpdatedAt *string `json:"updated_at"`
}

// DocumentChange is the data of the event of a write.
type DocumentChange struct {
	Name    string `json:"name"`
	Version int64  `json:"version"`
	Empty   bool   `json:"empty"`
}

// LoadDocuments reads the file in which the deployment names the documents. No file name is no document.
func LoadDocuments(path string) ([]domain.Document, error) {
	if path == "" {
		return nil, nil
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, errors.New("config: the file of the documents cannot be read")
	}
	return domain.ParseDocuments(b)
}

func describe(named domain.Document, d store.Document) Document {
	out := Document{Name: named.Name, Label: named.Label, Version: d.Version, Empty: d.Empty, MediaType: d.MediaType, Size: d.Size}
	if d.Version != 0 {
		at := time.UnixMilli(d.UpdatedAt).UTC().Format(timeForm)
		out.UpdatedBy, out.UpdatedAt = &d.UpdatedBy, &at
	}
	return out
}

// named finds the document of the path. An app may take "there are no rules" from document_unknown, so this code is
// answered only here.
func (s *Service) named(r *http.Request) (domain.Document, error) {
	i := slices.IndexFunc(s.Documents, func(d domain.Document) bool { return d.Name == r.PathValue("name") })
	if i < 0 {
		return domain.Document{}, errs.New("document_unknown")
	}
	return s.Documents[i], nil
}

func (s *Service) listDocuments(w http.ResponseWriter, r *http.Request) error {
	out := []Document{}
	c := credential.From(r.Context())
	for _, named := range s.Documents {
		if c.Role == authz.Manager && !authz.HoldsFor(c, draft, named.Name) {
			continue
		}
		d, err := s.Store.Document(r.Context(), named.Name)
		if err != nil {
			return err
		}
		out = append(out, describe(named, d))
	}
	return httpx.JSON(w, http.StatusOK, map[string]any{"documents": out})
}

func etag(version int64) string { return `"` + strconv.FormatInt(version, 10) + `"` }

// tagged reads the versions that If-Match or If-None-Match names. What lies between may mark a tag as weak when it
// packs the answer; a version stays the same version.
func tagged(header string) (out []int64) {
	for one := range strings.SplitSeq(header, ",") {
		one = strings.TrimPrefix(strings.TrimSpace(one), "W/")
		inner, open := strings.CutPrefix(one, `"`)
		inner, closed := strings.CutSuffix(inner, `"`)
		if v, err := strconv.ParseInt(inner, 10, 64); err == nil && open && closed && v >= 0 {
			out = append(out, v)
		}
	}
	return out
}

func (s *Service) readDocument(w http.ResponseWriter, r *http.Request) error {
	named, err := s.named(r)
	if err != nil {
		return err
	}
	d, err := s.Store.Document(r.Context(), named.Name)
	if err != nil {
		return err
	}
	h := w.Header()
	h.Set("Cache-Control", "private, no-cache")
	if slices.Contains(tagged(r.Header.Get("If-None-Match")), d.Version) {
		h.Set("ETag", etag(d.Version))
		w.WriteHeader(http.StatusNotModified)
		return nil
	}
	return s.content(w, r, d)
}

// content answers the bytes exactly as they came. They are somebody's own and stand on the address of the
// installation, so a browser must never show them as a page.
func (s *Service) content(w http.ResponseWriter, r *http.Request, d store.Document) error {
	h := w.Header()
	if d.Empty {
		h.Set("ETag", etag(d.Version))
		w.WriteHeader(http.StatusNoContent)
		return nil
	}
	b, found, err := s.Store.DocumentContent(r.Context(), d.Name, d.Version)
	if err != nil {
		return err
	}
	if !found {
		// Ten writes came between the two readings.
		return errs.New("version_conflict", map[string]any{"version": d.Version})
	}
	sum := sha512.Sum384(b)
	h.Set("ETag", etag(d.Version))
	h.Set("Repr-Digest", "sha-384=:"+base64.StdEncoding.EncodeToString(sum[:])+":")
	h.Set("Content-Type", d.MediaType)
	h.Set("Content-Length", strconv.Itoa(len(b)))
	h.Set("Content-Disposition", "attachment")
	h.Set("Content-Security-Policy", "sandbox; default-src 'none'")
	h.Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(b)
	return nil
}

func (s *Service) putDocument(w http.ResponseWriter, r *http.Request) error {
	return s.writeDocument(w, r, func(d *store.Document) error {
		d.MediaType = r.Header.Get("Content-Type")
		if !domain.MediaType(d.MediaType) {
			return httpx.Invalid("Content-Type")
		}
		b, err := io.ReadAll(http.MaxBytesReader(w, r.Body, domain.DocumentSize))
		var large *http.MaxBytesError
		if errors.As(err, &large) {
			return errs.New("document_too_large")
		}
		if err != nil {
			return httpx.Invalid("body")
		}
		d.Content = b
		return nil
	})
}

func (s *Service) emptyDocument(w http.ResponseWriter, r *http.Request) error {
	return s.writeDocument(w, r, func(d *store.Document) error { d.Empty = true; return nil })
}

func (s *Service) writeDocument(w http.ResponseWriter, r *http.Request, fill func(*store.Document) error) error {
	if err := only(r, draft); err != nil {
		return err
	}
	named, err := s.named(r)
	if err != nil {
		return err
	}
	read := tagged(r.Header.Get("If-Match"))
	if len(read) != 1 {
		return errs.New("version_required")
	}
	var above int64
	if text := r.URL.Query().Get("above"); text != "" {
		if above, err = strconv.ParseInt(text, 10, 64); err != nil || above < 0 || above > domain.DocumentVersionMost {
			return httpx.Invalid("above")
		}
	}
	d := store.Document{Name: named.Name}
	if err := fill(&d); err != nil {
		return err
	}
	c := credential.From(r.Context())
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), finishWrite)
	defer cancel()
	now, wrote, err := s.Store.PutDocument(ctx, d, c.User, read[0], above)
	if err != nil {
		return err
	}
	if wrote {
		change := DocumentChange{Name: now.Name, Version: now.Version, Empty: now.Empty}
		if err := s.Queue.Publish(ctx, DocumentChanged, queue.Actor{Kind: string(c.Kind), ID: c.User}, change); err != nil {
			// The write stands, so the answer is not an error. The record of events misses this change.
			logx.Event(ctx, "documents.change_not_announced", logx.ErrorKind("queue"))
		}
	}
	w.Header().Set("ETag", etag(now.Version))
	return httpx.JSON(w, http.StatusOK, describe(named, now))
}

func (s *Service) listVersions(w http.ResponseWriter, r *http.Request) error {
	if err := only(r, draft); err != nil {
		return err
	}
	named, err := s.named(r)
	if err != nil {
		return err
	}
	all, err := s.Store.DocumentVersions(r.Context(), named.Name)
	if err != nil {
		return err
	}
	out := []Document{}
	for _, d := range all {
		out = append(out, describe(named, d))
	}
	return httpx.JSON(w, http.StatusOK, map[string]any{"versions": out})
}

func (s *Service) readVersion(w http.ResponseWriter, r *http.Request) error {
	if err := only(r, draft); err != nil {
		return err
	}
	named, err := s.named(r)
	if err != nil {
		return err
	}
	all, err := s.Store.DocumentVersions(r.Context(), named.Name)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(all, func(d store.Document) bool { return strconv.FormatInt(d.Version, 10) == r.PathValue("version") })
	if i < 0 {
		return errs.New("not_found")
	}
	w.Header().Set("Cache-Control", "private, no-cache")
	return s.content(w, r, all[i])
}
