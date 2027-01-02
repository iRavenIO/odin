package keeper

import (
	"context"
	"crypto/ecdsa"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/iRavenIO/odin/pkg/signed"
)

const (
	recordType = "thing-record+jws"
	recordBody = `{"published_by": "usr_a",  "n":2.50}`
)

// published finds a key among those that the database publishes, as the key set of the issuer does.
func (s *stack) published(_ context.Context, _, kid string) (*ecdsa.PublicKey, error) {
	rows, err := s.raw.Query("SELECT public_jwk FROM thing_signing_key WHERE state IN ('live', 'kept')")
	require.NoError(s.t, err)
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var text string
		require.NoError(s.t, rows.Scan(&text))
		var key signed.JWK
		require.NoError(s.t, json.Unmarshal([]byte(text), &key))
		if key.Kid == kid {
			return key.Key()
		}
	}
	return nil, signed.KeyUnknown
}

// opens reads a record as a service on the cluster does, with the head of main as the cache has it now.
func (s *stack) opens(record []byte) error {
	s.t.Helper()
	got, err := signed.OpenRecord(s.t.Context(), record, signed.ExpectRecord{Type: recordType, Issuer: "https://odin.example.com/thing",
		Tenant: "tnt_a", Keys: s.published, OnCluster: &signed.Cluster{Head: []byte(s.heads()["main"])}})
	if err == nil {
		require.Equal(s.t, recordBody, string(got.Body), "byte for byte")
	}
	return err
}

func (s *stack) record(k *Keeper) ([]byte, error) {
	return k.SignRecord(s.t.Context(), recordType, "main", []byte(recordBody))
}

func TestSignRecord_EndsWithItsEpoch(t *testing.T) {
	s := newStack(t)
	k := s.open()
	one, err := s.record(k)
	require.NoError(t, err)
	require.NoError(t, s.opens(one))
	s.bump(k)
	require.NoError(t, s.opens(one), "a change of the product ends no record")

	_, err = k.SignRecord(t.Context(), recordType, "third", []byte(`{}`))
	require.ErrorIs(t, err, ErrName)
	_, err = k.SignRecord(t.Context(), "", "main", []byte(`{}`))
	require.Error(t, err)
	_, err = k.SignRecord(t.Context(), recordType, "main", []byte(` {}`))
	require.Error(t, err)

	_, err = s.start(k, signed.Changed, 0, "planned")
	require.NoError(t, err)
	require.ErrorIs(t, s.opens(one), signed.Stale, "the key before is still published, and its record has ended")
	two, err := s.record(k)
	require.NoError(t, err)
	require.NoError(t, s.opens(two))
}

func TestSignRecord_WithoutAHead(t *testing.T) {
	s := newStack(t)
	k := s.open()
	s.setHeads(map[string]string{"second": s.heads()["second"]})
	b, err := s.record(k)
	require.NoError(t, err)
	require.NoError(t, s.opens(b), "the head is written before the record is signed")
}

// The head names the key before: another copy began an epoch and has not written the head yet, or somebody put an old
// head back.
func TestSignRecord_AHeadOfTheKeyBefore(t *testing.T) {
	for _, memory := range []string{"a copy that has read the database", "a copy without memory"} {
		t.Run(memory, func(t *testing.T) {
			s := newStack(t)
			k := s.open()
			was := s.heads()
			_, err := s.start(k, signed.Changed, 0, "planned")
			require.NoError(t, err)
			s.setHeads(was)
			if memory == "a copy without memory" {
				k.mu.Lock()
				clear(k.known)
				k.mu.Unlock()
			}
			b, err := s.record(k)
			require.NoError(t, err)
			require.NoError(t, s.opens(b), "the head was written before the record was signed")
			require.False(t, k.Behind())
		})
	}
}

func TestSignRecord_FailsWhileTheStoreIsBehind(t *testing.T) {
	for _, memory := range []string{"a copy that has read the database", "a copy without memory"} {
		t.Run(memory, func(t *testing.T) {
			s := newStack(t)
			k := s.open()
			s.backup()
			_, err := s.start(k, signed.Stolen, 0, "stolen")
			require.NoError(t, err)
			s.restore()
			if memory == "a copy without memory" {
				k.mu.Lock()
				clear(k.known)
				k.live = nil
				k.mu.Unlock()
			}
			b, err := s.record(k)
			require.ErrorIs(t, err, ErrBehind)
			require.Nil(t, b)
			require.True(t, k.Behind())
			_, err = s.start(k, signed.Restored, 0, "restored")
			require.NoError(t, err)
			b, err = s.record(k)
			require.NoError(t, err)
			require.NoError(t, s.opens(b))
		})
	}
}

// listed is a product that keeps a list in its head.
type listed struct {
	list []string
	// before runs once, when the keeper asks for the members: between its read of the head and its write.
	before func()
}

func (l *listed) members() Members {
	return WithMembers(func(context.Context, string) (map[string]any, error) {
		if do := l.before; do != nil {
			l.before = nil
			do()
		}
		return map[string]any{"blocked": l.list}, nil
	}, "blocked")
}

func blocked(t *testing.T, head string) []any {
	t.Helper()
	var all map[string]any
	require.NoError(t, json.Unmarshal([]byte(head), &all))
	require.Contains(t, all, "blocked")
	list, _ := all["blocked"].([]any)
	return list
}

func numbers(t *testing.T, head string) signed.Head {
	t.Helper()
	h, err := signed.ReadHead([]byte(head))
	require.NoError(t, err)
	return h
}

// behindWithAList gives a keeper whose database came back from a backup under heads of a later epoch.
func behindWithAList(t *testing.T) (*stack, *Keeper, *listed) {
	t.Helper()
	s, l := newStack(t), &listed{list: []string{"sha256:a", "sha256:b"}}
	s.members = l.members()
	k := s.open()
	s.backup()
	_, err := s.start(k, signed.Stolen, 0, "stolen")
	require.NoError(t, err)
	s.bump(k)
	s.restore()
	require.ErrorIs(t, k.WriteHead(t.Context(), "main"), ErrBehind)
	require.ErrorIs(t, k.WriteHead(t.Context(), "second"), ErrBehind)
	return s, k, l
}

func TestPass_WritesTheMembersBackWhileBehind(t *testing.T) {
	s, k, l := behindWithAList(t)
	was := s.heads()
	require.Equal(t, []any{"sha256:a", "sha256:b"}, blocked(t, was["main"]))
	require.EqualValues(t, 2, numbers(t, was["main"]).Epoch)
	require.EqualValues(t, 1, numbers(t, was["main"]).Seq)

	// Somebody who can write the cache empties the list, and leaves the numbers as they are.
	emptied := fmt.Sprintf(`{"v":1,"epoch":2,"seq":1,"kid":%q,"blocked":[]}`, numbers(t, was["main"]).Kid)
	s.setHeads(map[string]string{"main": emptied, "second": was["second"]})
	require.NoError(t, k.Pass(t.Context()))
	now := s.heads()
	require.Equal(t, was, now, "the list is back, and epoch, seq and kid are as they were")
	require.True(t, k.Behind())
	require.Equal(t, []bool{true}, s.behind, "nothing ended and nothing began")
	require.ErrorIs(t, s.signs(k), ErrBehind)
	_, err := s.record(k)
	require.ErrorIs(t, err, ErrBehind)

	// A false head above the database, of a key that nobody has: its numbers stay too.
	s.setHeads(map[string]string{"main": `{"v":1,"epoch":9,"seq":4,"kid":"x"}`, "second": was["second"]})
	require.NoError(t, k.Pass(t.Context()))
	now = s.heads()
	require.Equal(t, signed.Head{Epoch: 9, Seq: 4, Kid: "x"}, numbers(t, now["main"]))
	require.Equal(t, []any{"sha256:a", "sha256:b"}, blocked(t, now["main"]))

	// The list as it is now, not as it was.
	l.list = append(l.list, "sha256:c")
	require.NoError(t, k.Pass(t.Context()))
	now = s.heads()
	require.Equal(t, []any{"sha256:a", "sha256:b", "sha256:c"}, blocked(t, now["main"]))
	require.Equal(t, []any{"sha256:a", "sha256:b", "sha256:c"}, blocked(t, now["second"]))
	require.Equal(t, signed.Head{Epoch: 9, Seq: 4, Kid: "x"}, numbers(t, now["main"]))
	require.True(t, k.Behind())

	// The way out is the one from before.
	began, err := s.start(k, signed.Restored, 0, "restored")
	require.NoError(t, err)
	require.EqualValues(t, 10, began.Epoch)
	require.False(t, k.Behind())
	require.NoError(t, s.signs(k))
	require.Equal(t, []any{"sha256:a", "sha256:b", "sha256:c"}, blocked(t, s.heads()["main"]))
}

// A document in the head belongs to its epoch and seq. The store that is behind has an older one, and does not publish it.
func TestPass_LeavesTheMembersOfTheStateWhileBehind(t *testing.T) {
	s, k, l := behindWithAList(t)
	k.base.Members = WithStateMembers(l.members().values, "blocked")
	was := s.heads()
	l.list = nil
	require.NoError(t, k.Pass(t.Context()))
	require.Equal(t, was, s.heads())
	require.ErrorIs(t, k.WriteMembers(t.Context(), "main"), ErrBehind)
	require.Equal(t, was, s.heads())
	require.True(t, k.Behind())

	// The next epoch brings the document of the store.
	_, err := s.start(k, signed.Restored, 0, "restored")
	require.NoError(t, err)
	require.Empty(t, blocked(t, s.heads()["main"]))
}

func TestWriteMembers_OnlyWhileBehind(t *testing.T) {
	s, l := newStack(t), &listed{list: []string{"sha256:a"}}
	s.members = l.members()
	k := s.open()
	emptied := fmt.Sprintf(`{"v":1,"epoch":1,"seq":0,"kid":%q,"blocked":[]}`, numbers(t, s.heads()["main"]).Kid)
	good := s.heads()
	s.setHeads(map[string]string{"main": emptied, "second": good["second"]})
	require.ErrorIs(t, k.WriteMembers(t.Context(), "main"), ErrNotBehind)
	require.Equal(t, emptied, s.heads()["main"], "nothing is written")
	require.ErrorIs(t, k.WriteMembers(t.Context(), "third"), ErrName)
	require.NoError(t, k.WriteHead(t.Context(), "main"), "WriteHead is the way for a store that is not behind")
	require.Equal(t, good, s.heads())
}

func TestWriteMembers_WithoutAHead(t *testing.T) {
	s, k, _ := behindWithAList(t)
	for name, head := range map[string]string{"none": "", "of another form": `{"v":2,"epoch":2,"seq":1,"kid":"x","blocked":[]}`} {
		to := map[string]string{}
		if head != "" {
			to["main"] = head
		}
		s.setHeads(to)
		require.ErrorIs(t, k.WriteMembers(t.Context(), "main"), ErrHead, name)
		require.NoError(t, k.Pass(t.Context()), name)
		require.Equal(t, to, s.heads(), "%s: nothing is made up", name)
		require.True(t, k.Behind(), name)
	}
}

func TestWriteMembers_AMemberThatTheProductDoesNotGive(t *testing.T) {
	s, k, _ := behindWithAList(t)
	was := s.heads()
	k.base.Members = WithMembers(func(context.Context, string) (map[string]any, error) { return map[string]any{}, nil }, "blocked")
	require.ErrorIs(t, k.WriteMembers(t.Context(), "main"), ErrMembers)
	require.Error(t, k.Pass(t.Context()))
	require.Equal(t, was, s.heads())
}

// Another copy writes the head between the read and the write. Its head is read, and its numbers are the ones kept.
func TestWriteMembers_AWriteOfAnotherCopyInBetween(t *testing.T) {
	s, k, l := behindWithAList(t)
	kid := numbers(t, s.heads()["main"]).Kid
	between := fmt.Sprintf(`{"v":1,"epoch":2,"seq":7,"kid":%q,"blocked":[]}`, kid)
	s.setHeads(map[string]string{"main": fmt.Sprintf(`{"v":1,"epoch":2,"seq":1,"kid":%q,"blocked":[]}`, kid)})
	l.before = func() { s.setHeads(map[string]string{"main": between}) }
	require.NoError(t, k.WriteMembers(t.Context(), "main"))
	now := s.heads()["main"]
	require.Equal(t, signed.Head{Epoch: 2, Seq: 7, Kid: kid}, numbers(t, now), "the numbers that were read first are not written")
	require.Equal(t, []any{"sha256:a", "sha256:b"}, blocked(t, now))
}
