// Package errs holds the error codes an installation can answer. One code has one status and one meaning.
package errs

import (
	"encoding/json"
	"errors"
	"net/http"
	"sync"
)

// Error is a refusal or a fault that is told to the caller. Message is the fixed sentence of the code.
type Error struct {
	Code    string
	Status  int
	Message string
	Details map[string]any
}

// Error returns the code and its sentence.
func (e *Error) Error() string { return e.Code + ": " + e.Message }

type meaning struct {
	status  int
	message string
}

var (
	mu    sync.RWMutex
	codes = map[string]meaning{}
)

func init() {
	for _, c := range []struct {
		code    string
		status  int
		message string
	}{
		{"invalid_request", 400, "The request is not well formed or holds an unknown field."},
		{"missing_credentials", 401, "This route needs a token or a key."},
		{"invalid_token", 401, "The token was refused."},
		{"invalid_key", 401, "The key is unknown, revoked or expired."},
		{"wrong_kind_of_key", 401, "This is a signing key. It signs a request and is never sent as a token or a key."},
		{"forbidden", 403, "The caller may not do this."},
		{"setup_code_invalid", 403, "The setup code is wrong or used, or the installation already has an owner."},
		{"not_found", 404, "There is no such thing, or the caller may not see it."},
		{"idempotency_conflict", 409, "This Idempotency-Key was used with another request, or that request is still running."},
		{"version_conflict", 409, "This was changed since it was read."},
		{"rate_limited", 429, "Too many requests. Try again later."},
		{"internal_error", 500, "The service failed. The request id finds the fault in the logs."},
		{"not_installed", 503, "The installation is not set up yet."},
		{"store_unavailable", 503, "A store this route needs does not answer."},
		{"cache_unavailable", 503, "The cache does not answer."},
		{"queue_unavailable", 503, "The queue does not answer."},
		{"key_service_unavailable", 503, "The key service does not answer."},
	} {
		Register(c.code, c.status, c.message)
	}
}

// Register adds a product's own code. It is called at start; a code registered twice is a fault of the program.
func Register(code string, status int, message string) {
	mu.Lock()
	defer mu.Unlock()
	if _, ok := codes[code]; ok {
		panic("errs: code registered twice: " + code)
	}
	if code == "" || status < 400 || status > 599 || message == "" {
		panic("errs: a code needs a name, an error status and a sentence: " + code)
	}
	codes[code] = meaning{status, message}
}

// New makes the error of a registered code. It panics on an unknown one.
func New(code string, details ...map[string]any) *Error {
	mu.RLock()
	m, ok := codes[code]
	mu.RUnlock()
	if !ok {
		panic("errs: unknown code: " + code)
	}
	e := &Error{Code: code, Status: m.status, Message: m.message}
	for _, d := range details {
		for k, v := range d {
			if e.Details == nil {
				e.Details = map[string]any{}
			}
			e.Details[k] = v
		}
	}
	return e
}

// Is tells whether err is, or wraps, an error with this code.
func Is(err error, code string) bool {
	var e *Error
	return errors.As(err, &e) && e.Code == code
}

// Write answers with the error in the one form every product uses.
func Write(w http.ResponseWriter, e *Error, requestID string) {
	details := e.Details
	if details == nil {
		details = map[string]any{}
	}
	body, err := json.Marshal(map[string]any{"error": map[string]any{
		"code": e.Code, "message": e.Message, "request_id": requestID, "details": details,
	}})
	if err != nil {
		body = []byte(`{"error":{"code":"internal_error","message":"The service failed.","request_id":"","details":{}}}`)
		e = &Error{Status: http.StatusInternalServerError}
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(e.Status)
	_, _ = w.Write(body)
}
