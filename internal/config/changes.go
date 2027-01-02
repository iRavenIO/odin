package config

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"

	"github.com/iRavenIO/odin/internal/store"
	"github.com/iRavenIO/odin/pkg/authz"
	"github.com/iRavenIO/odin/pkg/credential"
	"github.com/iRavenIO/odin/pkg/errs"
	"github.com/iRavenIO/odin/pkg/httpx"
	"github.com/iRavenIO/odin/pkg/queue"
)

// mostChanges is the most changes of one answer.
const mostChanges = 200

// pastChange is a change of a setting as the route answers it.
type pastChange struct {
	Number  int64           `json:"number"`
	Version int64           `json:"version"`
	At      string          `json:"at"`
	Old     json.RawMessage `json:"old,omitempty"`
	New     json.RawMessage `json:"new,omitempty"`
	LeftOut bool            `json:"left_out,omitempty"`
	Actor   *queue.Actor    `json:"actor,omitempty"`
	User    string          `json:"user,omitempty"`
}

// changes answers the changes of a setting after one that the caller knows. complete says whether none is missing between
// that one and the first of the answer.
func (s *Service) changes(w http.ResponseWriter, r *http.Request) error {
	name := r.PathValue("name")
	// Before every other check, so that a refusal says nothing about the setting.
	if err := only(r, read); err != nil {
		return err
	}
	product, _, _ := strings.Cut(name, ".")
	if c := credential.From(r.Context()); c.Kind == credential.Key && !authz.HoldsFor(c, read, product) {
		return errs.New("forbidden")
	}
	def, err := s.Store.Definition(r.Context(), name)
	if err != nil {
		return err
	}
	if def.Product != product {
		return errs.New("forbidden")
	}
	q := r.URL.Query()
	after, version := int64(0), int64(0)
	byNumber := q.Has("after")
	for _, one := range []struct {
		name string
		to   *int64
	}{{"after", &after}, {"after_version", &version}} {
		if !q.Has(one.name) {
			continue
		}
		if *one.to, err = strconv.ParseInt(q.Get(one.name), 10, 64); err != nil || *one.to < 0 || byNumber && one.name == "after_version" {
			return httpx.Invalid(one.name)
		}
	}
	complete := false
	if byNumber {
		first, err := s.Store.FirstChange(r.Context())
		if err != nil {
			return err
		}
		complete = after >= first-1
	} else if after, err = s.Store.ChangeOf(r.Context(), name, version); err != nil {
		return err
	} else if after != 0 {
		complete = true
	}
	all, err := s.Store.Changes(r.Context(), name, after, mostChanges+1)
	if err != nil {
		return err
	}
	if !byNumber && !complete {
		// The change that gave this version is not kept. The next one shows whether it follows at once.
		if len(all) > 0 {
			complete = all[0].Version == version+1
		} else {
			row, _, err := s.Store.Value(r.Context(), name)
			if err != nil {
				return err
			}
			complete = row.Version == version
		}
	}
	more := len(all) > mostChanges
	if more {
		all = all[:mostChanges]
	}
	out := make([]pastChange, 0, len(all))
	for _, c := range all {
		one, err := past(c)
		if err != nil {
			return err
		}
		out = append(out, one)
	}
	return httpx.JSON(w, http.StatusOK, map[string]any{"changes": out, "complete": complete, "more": more})
}

func past(c store.Change) (pastChange, error) {
	var data Change
	if err := json.Unmarshal(c.Message.Data, &data); err != nil {
		return pastChange{}, err
	}
	return pastChange{Number: c.Number, Version: c.Version, At: c.Message.At, Old: data.Old, New: data.New, LeftOut: data.LeftOut,
		Actor: c.Message.Actor, User: data.User}, nil
}
