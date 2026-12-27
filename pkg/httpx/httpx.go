// Package httpx carries the conventions every route follows: the form of an answer, of an error and of a list,
// and the middleware that stands before a handler.
package httpx

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/iRavenIO/odin/pkg/errs"
	"github.com/iRavenIO/odin/pkg/logx"
)

// MaxBody is the largest JSON body a route takes unless it says otherwise.
const MaxBody = 1 << 20

const (
	defaultLimit = 50
	maxLimit     = 200
)

// StatusCallerLeft is the status of a request whose caller went away before the answer. Nobody receives it: it
// stands in the log, where it is not taken for a fault of the service.
const StatusCallerLeft = 499

// HandlerFunc answers a request, or returns the error to answer with. It never writes an error itself.
type HandlerFunc func(w http.ResponseWriter, r *http.Request) error

// Handle makes an http.Handler of a HandlerFunc. An error that is not an *errs.Error becomes internal_error.
func Handle(h HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := h(w, r); err != nil {
			WriteError(w, r, err)
		}
	})
}

// WriteError answers with an error. If the answer has begun, it is left as it is.
func WriteError(w http.ResponseWriter, r *http.Request, err error) {
	var e *errs.Error
	known := errors.As(err, &e)
	// First of all, since a service may join its own error to this reason, or drop it: a read that the leaving
	// caller stopped then looks like a store that is away. The store's own event still says what it saw.
	if errors.Is(r.Context().Err(), context.Canceled) &&
		(errors.Is(err, context.Canceled) || known && e.Status == http.StatusServiceUnavailable) {
		w.WriteHeader(StatusCallerLeft)
		return
	}
	if !known {
		logx.Event(r.Context(), "handler.failed", logx.ErrorKind("unexpected"))
		e = errs.New("internal_error")
	}
	if rec, ok := w.(interface{ Begun() bool }); ok && rec.Begun() {
		logx.Event(r.Context(), "handler.failed_after_answer")
		return
	}
	if s, ok := e.Details["retry_after"].(int); ok {
		w.Header().Set("Retry-After", strconv.Itoa(s))
	}
	errs.Write(w, e, RequestID(r))
}

// Invalid is the error invalid_request about one field.
func Invalid(field string) error {
	return errs.New("invalid_request", map[string]any{"field": field})
}

// Decode reads a JSON body into v. An unknown field, a wrong type, a second value or too many bytes are refused.
func Decode(r *http.Request, v any, maxBytes int64) error {
	if maxBytes <= 0 {
		maxBytes = MaxBody
	}
	if r.Body == nil {
		return errs.New("invalid_request")
	}
	b, err := io.ReadAll(io.LimitReader(r.Body, maxBytes+1))
	if err != nil {
		return errs.New("invalid_request")
	}
	if int64(len(b)) > maxBytes {
		return errs.New("invalid_request", map[string]any{"max_bytes": maxBytes})
	}
	if !utf8.Valid(b) {
		return errs.New("invalid_request")
	}
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	if err := d.Decode(v); err != nil {
		var wrong *json.UnmarshalTypeError
		if errors.As(err, &wrong) && wrong.Field != "" {
			return Invalid(wrong.Field)
		}
		if _, name, ok := strings.Cut(err.Error(), "unknown field "); ok {
			return Invalid(strings.Trim(name, `"`))
		}
		return errs.New("invalid_request")
	}
	if _, err := d.Token(); !errors.Is(err, io.EOF) {
		return errs.New("invalid_request")
	}
	return nil
}

// JSON answers with v.
func JSON(w http.ResponseWriter, status int, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write(b)
	return nil
}

// NoContent answers 204.
func NoContent(w http.ResponseWriter) error {
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// Page is what a list request asks for.
type Page struct {
	Cursor string
	Limit  int
}

// ReadPage reads cursor and limit from the address.
func ReadPage(r *http.Request) (Page, error) {
	q := r.URL.Query()
	p := Page{Cursor: q.Get("cursor"), Limit: defaultLimit}
	if s := q.Get("limit"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n < 1 || n > maxLimit {
			return Page{}, Invalid("limit")
		}
		p.Limit = n
	}
	return p, nil
}

// EncodeCursor makes the opaque cursor from the sort key of the last row returned.
func EncodeCursor(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		panic("httpx: a cursor cannot be written as JSON")
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

// DecodeCursor reads a cursor made by EncodeCursor.
func DecodeCursor(s string, v any) error {
	b, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil || len(b) > 4096 {
		return Invalid("cursor")
	}
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	if d.Decode(v) != nil {
		return Invalid("cursor")
	}
	return nil
}

// Chain puts middleware before a handler. The first named is the first to see the request.
func Chain(h http.Handler, m ...func(http.Handler) http.Handler) http.Handler {
	for i := len(m) - 1; i >= 0; i-- {
		h = m[i](h)
	}
	return h
}
