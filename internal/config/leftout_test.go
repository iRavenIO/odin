package config

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/iRavenIO/odin/internal/domain"
	"github.com/iRavenIO/odin/internal/store"
	"github.com/iRavenIO/odin/pkg/clock"
	"github.com/iRavenIO/odin/pkg/queue"
)

func TestHoldsAddress(t *testing.T) {
	for value, want := range map[string]bool{
		`{"someone@example.org":"name of a field"}`:  true,
		`{"a":[{"b":"mailto:someone@example.org"}]}`: true,
		`"someone\u0040example.org"`:                 true,
		`not JSON`:                                   true,
		``:                                           false,
		`null`:                                       false,
		`12`:                                         false,
		`["a @ b","pkg@1.2.3"]`:                      false,
	} {
		require.Equal(t, want, holdsAddress(json.RawMessage(value)), value)
	}
}

func TestAnnounced_WhatTheQueueWouldNotTake(t *testing.T) {
	half := json.RawMessage(`"` + strings.Repeat("<", mostAnnounced/2-2) + `"`)
	c := announced(Change{Name: "a.b", Version: 2, Old: half, New: half})
	require.False(t, c.LeftOut)
	b, err := json.Marshal(c)
	require.NoError(t, err)
	require.Less(t, len(b), 1<<20-1<<10, "with the envelope it is under the queue's 1 MB")
	require.Equal(t, Change{Name: "a.b", Version: 2, LeftOut: true}, announced(Change{Name: "a.b", Version: 2, Old: half, New: append(half, ' ')}))
}

func TestChanged_NothingOfASecret(t *testing.T) {
	s := &Service{Store: &store.Store{Tenant: "tnt_1", Clock: clock.System{}}}
	m, err := s.changed(domain.Def{Name: "a.b", Type: "secret"}, queue.Actor{Kind: "user", ID: "usr_a"},
		Change{Name: "a.b", Version: 1, Old: json.RawMessage(`"old"`), New: json.RawMessage(`"new"`)})
	require.NoError(t, err)
	require.JSONEq(t, `{"name":"a.b","version":1}`, string(m.Data))
	m, err = s.changed(domain.Def{Name: "a.b", Type: "text"}, queue.Actor{}, Change{Name: "a.b", Version: 1, New: json.RawMessage(`"a@example.org"`)})
	require.NoError(t, err)
	require.NotContains(t, string(m.Data), "example.org")
}
