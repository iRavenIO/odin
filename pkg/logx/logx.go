// Package logx writes the structured log. It offers a fixed set of attributes, so that a value of a user
// cannot be logged by accident.
package logx

import (
	"context"
	"io"
	"log/slog"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/iRavenIO/odin/pkg/ids"
)

// Word is a fixed word chosen by the code, written as a constant. An error's text is never converted to one.
type Word string

// Attr is one attribute of a line. Only the functions of this package make one.
type Attr struct{ a slog.Attr }

var allowed = map[string]bool{
	slog.TimeKey: true, slog.LevelKey: true, slog.MessageKey: true,
	"request_id": true, "service": true, "route": true, "caller": true, "status": true, "duration_ms": true,
	"bytes_in": true, "bytes_out": true, "code": true, "id": true, "count": true, "error_kind": true,
	"attempt": true, "version": true,
}

const redacted = "[redacted]"

type requestKey struct{}

var logger atomic.Pointer[slog.Logger]

func init() { Setup(os.Stdout, "", false) }

// Setup sends the log to w. It also takes over the default logger: of a library's line only the time and the
// level are kept, because its message and its values are not ours to trust.
func Setup(w io.Writer, service Word, debug bool) {
	level := slog.LevelInfo
	if debug {
		level = slog.LevelDebug
	}
	// Both write to w, so they share one lock.
	out := &lockedWriter{w: w}
	l := slog.New(slog.NewJSONHandler(out, &slog.HandlerOptions{Level: level, ReplaceAttr: filter}))
	if service != "" {
		l = l.With("service", string(service))
	}
	logger.Store(l)
	slog.SetDefault(slog.New(slog.NewJSONHandler(out, &slog.HandlerOptions{Level: level, ReplaceAttr: filterLibrary})))
}

type lockedWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func (l *lockedWriter) Write(b []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(b)
}

func filterLibrary(groups []string, a slog.Attr) slog.Attr {
	if len(groups) == 0 {
		switch a.Key {
		case slog.TimeKey, slog.LevelKey:
			// A library may give its own value the same name.
			switch a.Value.Kind() {
			case slog.KindTime:
				return a
			case slog.KindAny:
				if _, ok := a.Value.Any().(slog.Level); ok {
					return a
				}
			}
		case slog.MessageKey:
			return slog.String(a.Key, "library")
		}
	}
	return slog.String(redacted, redacted)
}

func filter(groups []string, a slog.Attr) slog.Attr {
	if len(groups) > 0 || !allowed[a.Key] {
		return slog.String(a.Key, redacted)
	}
	return a
}

// WithRequestID puts the request's id where every line written with ctx finds it.
func WithRequestID(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, requestKey{}, id)
}

// Request writes the one line of a request.
func Request(ctx context.Context, attrs ...Attr) { write(ctx, "request", attrs) }

// Event writes a line about something the service did or met.
func Event(ctx context.Context, msg Word, attrs ...Attr) { write(ctx, msg, attrs) }

func write(ctx context.Context, msg Word, attrs []Attr) {
	out := make([]slog.Attr, 0, len(attrs)+1)
	if id, ok := ctx.Value(requestKey{}).(string); ok {
		out = append(out, slog.String("request_id", id))
	}
	for _, a := range attrs {
		out = append(out, a.a)
	}
	logger.Load().LogAttrs(ctx, slog.LevelInfo, string(msg), out...)
}

// Route is the pattern a request matched, never its path: a path can hold a value of a user.
func Route(pattern string) Attr { return Attr{slog.String("route", pattern)} }

// Caller is the caller's kind.
func Caller(kind string) Attr {
	switch kind {
	case "anonymous", "user", "key", "internal":
	default:
		kind = redacted
	}
	return Attr{slog.String("caller", kind)}
}

// Status is the HTTP status of an answer.
func Status(s int) Attr { return Attr{slog.Int("status", s)} }

// Duration is how long something took.
func Duration(d time.Duration) Attr { return Attr{slog.Int64("duration_ms", d.Milliseconds())} }

// BytesIn is the size of a request.
func BytesIn(n int64) Attr { return Attr{slog.Int64("bytes_in", n)} }

// BytesOut is the size of an answer.
func BytesOut(n int64) Attr { return Attr{slog.Int64("bytes_out", n)} }

// Code is an error code.
func Code(c Word) Attr { return Attr{slog.String("code", string(c))} }

// ID is the id of a record. Anything that does not have the form of an id is not written.
func ID(id string) Attr {
	if ids.Prefix(id) == "" {
		id = redacted
	}
	return Attr{slog.String("id", id)}
}

// Count is a number of things.
func Count(n int) Attr { return Attr{slog.Int("count", n)} }

// ErrorKind says in one fixed word what went wrong.
func ErrorKind(k Word) Attr { return Attr{slog.String("error_kind", string(k))} }

// Attempt is the number of a try.
func Attempt(n int) Attr { return Attr{slog.Int("attempt", n)} }

// Version is a release or the number of a form.
func Version(v Word) Attr { return Attr{slog.String("version", string(v))} }
