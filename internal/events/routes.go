package events

import (
	"net/http"
	"regexp"
	"slices"
	"time"

	// Odin's codes and roles are registered by this package when the program starts.
	_ "github.com/iRavenIO/odin/internal/domain"
	"github.com/iRavenIO/odin/pkg/authz"
	"github.com/iRavenIO/odin/pkg/httpx"
	"github.com/iRavenIO/odin/pkg/ids"
	"github.com/iRavenIO/odin/pkg/queue"
)

const (
	readEvents = "odin.events.read"

	defaultRange = 24 * time.Hour
	longestRange = 31 * 24 * time.Hour
)

var (
	typePrefix = regexp.MustCompile(`^[a-z0-9_.-]{1,200}$`)
	actorID    = regexp.MustCompile(`^[A-Za-z0-9_.:-]{1,128}$`)
	// word is a text of what an event is about, or the id of a run.
	word = regexp.MustCompile(`^\S{1,200}$`)
	// rowID is the form of an id of a row, as far as a cursor is concerned.
	rowID = regexp.MustCompile(`^[\x21-\x7e]{1,64}$`)
)

// Page is the answer of the list of events.
type Page struct {
	Events     []Event `json:"events"`
	NextCursor *string `json:"next_cursor"`
}

// Routes registers the events service's routes.
func Routes(d authz.Deps, s *Service) *authz.Router {
	rt := authz.NewRouter(d)
	rt.Handle("GET /odin/v1/events", s.list, authz.Rule{Permission: readEvents})
	return rt
}

func (s *Service) list(w http.ResponseWriter, r *http.Request) error {
	page, err := httpx.ReadPage(r)
	if err != nil {
		return err
	}
	f, err := s.filter(r)
	if err != nil {
		return err
	}
	var after *position
	if page.Cursor != "" {
		after = &position{}
		if err := httpx.DecodeCursor(page.Cursor, after); err != nil {
			return err
		}
		if !rowID.MatchString(after.ID) || !storable(time.UnixMilli(after.At)) {
			return httpx.Invalid("cursor")
		}
	}
	found, last, err := s.read(r.Context(), f, after, page.Limit)
	if err != nil {
		return err
	}
	out := Page{Events: found}
	if last != nil {
		next := httpx.EncodeCursor(*last)
		out.NextCursor = &next
	}
	return httpx.JSON(w, http.StatusOK, out)
}

// filter reads what the address asks for. A range that is not named is the last 24 hours; none is longer than
// 31 days.
func (s *Service) filter(r *http.Request) (Filter, error) {
	q := r.URL.Query()
	f := Filter{Type: q.Get("type"), Actor: q.Get("actor"), ID: q.Get("id"),
		Kind: q.Get("kind"), Source: q.Get("source"), Place: q.Get("place"), Run: q.Get("run"), To: s.Clock.Now()}
	switch {
	case f.Type != "" && !typePrefix.MatchString(f.Type):
		return f, httpx.Invalid("type")
	case f.Kind != "" && !slices.Contains(queue.Kinds(), f.Kind):
		return f, httpx.Invalid("kind")
	case f.Source != "" && !word.MatchString(f.Source):
		return f, httpx.Invalid("source")
	case f.Place != "" && !word.MatchString(f.Place):
		return f, httpx.Invalid("place")
	case f.Run != "" && !word.MatchString(f.Run):
		return f, httpx.Invalid("run")
	case f.Actor != "" && !actorID.MatchString(f.Actor):
		return f, httpx.Invalid("actor")
	case f.ID != "" && !isID(f.ID):
		return f, httpx.Invalid("id")
	}
	// In this order, so that the same address is always refused for the same field.
	for _, end := range []struct {
		name string
		to   *time.Time
	}{{"from", &f.From}, {"to", &f.To}} {
		if v := q.Get(end.name); v != "" {
			t, err := time.Parse(time.RFC3339Nano, v)
			if err != nil || !storable(t) {
				return f, httpx.Invalid(end.name)
			}
			*end.to = t
		}
	}
	if f.From.IsZero() {
		f.From = f.To.Add(-defaultRange)
	}
	if f.From.After(f.To) || f.To.Sub(f.From) > longestRange {
		return f, httpx.Invalid("from")
	}
	return f, nil
}

// isID tells whether a text has the form of an id, the only kind of value the record lists.
func isID(v string) bool { return ids.Prefix(v) != "" }
