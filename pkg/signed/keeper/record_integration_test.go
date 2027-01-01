//go:build integration

package keeper_test

import (
	"context"
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/iRavenIO/odin/pkg/signed"
	"github.com/iRavenIO/odin/pkg/signed/keeper"
)

const recordType = "thing-record+jws"

// A record of the keeper opens on the cluster under the head, and on a device beside a document that the device took.
// After a planned change both refuse it, though its key is still published.
func TestSignRecord_OnTheClusterAndOnADevice(t *testing.T) {
	r := newRig(t)
	k := r.open()
	const body = `{"published_by": "usr_a",  "n":2.50}`
	x := r.device(k.Reader, "main")
	cluster := func(record []byte) error {
		text, _, err := r.cache.Get(t.Context(), r.headKey("main"))
		require.NoError(t, err)
		got, err := signed.OpenRecord(t.Context(), record, signed.ExpectRecord{Type: recordType, Issuer: issuer, Tenant: r.env.Tenant,
			Keys: x.Keys, OnCluster: &signed.Cluster{Head: []byte(text)}})
		if err == nil {
			require.Equal(t, body, string(got.Body))
		}
		return err
	}
	device := func(record []byte) error {
		got, err := signed.OpenRecord(t.Context(), record, signed.ExpectRecord{Type: recordType, Issuer: issuer, Tenant: r.env.Tenant,
			Keys: x.Keys, OnDevice: &signed.Beside{Marks: x.OnDevice.Marks, Type: docType, Name: "main", Person: x.Person}})
		if err == nil {
			require.Equal(t, body, string(got.Body))
		}
		return err
	}

	one, err := k.SignRecord(t.Context(), recordType, "main", []byte(body))
	require.NoError(t, err)
	require.NoError(t, cluster(one))
	require.ErrorIs(t, device(one), signed.NothingHeld)
	r.walks(k, x)
	require.NoError(t, device(one))

	_, err = k.Start(t.Context(), signed.Changed, 0, "usr_a", "r1", keeper.NoHook())
	require.NoError(t, err)
	require.ErrorIs(t, cluster(one), signed.Stale)
	two, err := k.SignRecord(t.Context(), recordType, "main", []byte(body))
	require.NoError(t, err)
	require.NoError(t, cluster(two))
	require.ErrorIs(t, device(two), signed.Stale, "the device has not taken a document of the new epoch yet")
	r.walks(k, x)
	require.NoError(t, device(two))
	require.ErrorIs(t, device(one), signed.Stale)

	// The database comes back from a backup.
	r.bump(k, "main")
	require.NoError(t, k.WriteHead(t.Context(), "main"))
	r.exec("UPDATE " + r.prefix + "state SET seq = 0 WHERE name = 'main'")
	_, err = k.SignRecord(t.Context(), recordType, "main", []byte(body))
	require.ErrorIs(t, err, keeper.ErrBehind)
	_, err = k.SignRecord(t.Context(), recordType, "second", []byte(body))
	require.ErrorIs(t, err, keeper.ErrBehind, "the store is one")
}

func TestWriteMembers_WhileBehind(t *testing.T) {
	r := newRig(t)
	list := []string{"sha256:a", "sha256:b"}
	r.members = keeper.WithMembers(func(context.Context, string) (map[string]any, error) {
		return map[string]any{"blocked": list}, nil
	}, "blocked")
	late := &slow{Client: r.cache}
	r.cache = late
	k := r.open()
	for range 3 {
		r.bump(k, "main")
	}
	require.NoError(t, k.WriteHead(t.Context(), "main"))
	was, _ := r.head("main")
	emptied := func(seq int64) string {
		return fmt.Sprintf(`{"v":1,"epoch":%d,"seq":%d,"kid":%q,"blocked":[]}`, was.Epoch, seq, was.Kid)
	}
	set := func(text string) { require.NoError(t, late.Client.Set(t.Context(), r.headKey("main"), text, 0)) }

	set(emptied(was.Seq))
	require.ErrorIs(t, k.WriteMembers(t.Context(), "main"), keeper.ErrNotBehind)
	text, _, err := r.cache.Get(t.Context(), r.headKey("main"))
	require.NoError(t, err)
	require.Equal(t, emptied(was.Seq), text, "nothing is written for a store that is not behind")
	require.NoError(t, k.WriteHead(t.Context(), "main"))

	// The database comes back from a backup, and somebody empties the list in the cache.
	r.exec("UPDATE " + r.prefix + "state SET seq = 1 WHERE name = 'main'")
	set(emptied(was.Seq))
	require.NoError(t, k.Pass(t.Context()))
	h, all := r.head("main")
	require.Equal(t, was, h, "epoch, seq and kid are as they were")
	require.Equal(t, []any{"sha256:a", "sha256:b"}, all["blocked"])
	require.True(t, k.Behind())
	require.Equal(t, []bool{true}, r.behind)
	_, err = r.sign(k, "main")
	require.ErrorIs(t, err, keeper.ErrBehind)

	// Another copy writes between the read and the write: its numbers stay.
	set(emptied(was.Seq))
	late.do = func() { set(emptied(was.Seq + 5)) }
	require.NoError(t, k.WriteMembers(t.Context(), "main"))
	h, all = r.head("main")
	require.Equal(t, signed.Head{Epoch: was.Epoch, Seq: was.Seq + 5, Kid: was.Kid}, h)
	require.Equal(t, []any{"sha256:a", "sha256:b"}, all["blocked"])
	require.True(t, k.Behind())
}
