package config

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/iRavenIO/odin/internal/domain"
	"github.com/iRavenIO/odin/internal/store"
	"github.com/iRavenIO/odin/pkg/clock"
	"github.com/iRavenIO/odin/pkg/credential"
	"github.com/iRavenIO/odin/pkg/queue"
)

func TestChanged_WhatItTells(t *testing.T) {
	s := &Service{Store: &store.Store{Tenant: "tnt_1", Clock: clock.System{}}}
	by := queue.Actor{Kind: "user", ID: "usr_a"}
	for kind, want := range map[string]string{
		"number": `{"name":"a.b","version":1,"old":1,"new":2}`,
		"bool":   `{"name":"a.b","version":1,"old":1,"new":2}`,
		"text":   `{"name":"a.b","version":1,"left_out":true}`,
		"list":   `{"name":"a.b","version":1,"left_out":true}`,
		"map":    `{"name":"a.b","version":1,"left_out":true}`,
		"secret": `{"name":"a.b","version":1}`,
	} {
		m, err := s.changed(t.Context(), domain.Def{Name: "a.b", Type: kind}, by,
			Change{Name: "a.b", Version: 1, Old: json.RawMessage("1"), New: json.RawMessage("2")})
		require.NoError(t, err)
		require.JSONEq(t, want, string(m.Data), kind)
		require.Equal(t, &by, m.Actor)
	}
	// Of a key both are named: the key, and whose it is.
	for want, c := range map[string]credential.Caller{
		"usr_acts":  {Kind: credential.Key, Key: "key_1", User: "usr_acts", Maker: "usr_made"},
		"usr_made2": {Kind: credential.Key, Key: "key_1", Maker: "usr_made2"},
	} {
		m, err := s.changed(credential.With(t.Context(), c), domain.Def{Name: "a.b", Type: "secret"}, queue.Actor{Kind: credential.Key, ID: "key_1"},
			Change{Name: "a.b", Version: 1})
		require.NoError(t, err)
		require.JSONEq(t, `{"name":"a.b","version":1,"user":"`+want+`"}`, string(m.Data))
		require.Equal(t, "key_1", m.Actor.ID)
	}
}
