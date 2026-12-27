//go:build integration

package testkit

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/iRavenIO/odin/pkg/cache"
	"github.com/iRavenIO/odin/pkg/errs"
	"github.com/iRavenIO/odin/pkg/migrate"
)

func TestRealCache_SameRules(t *testing.T) {
	e := Stack(t)
	cacheRules(t, e.Cache(), "odin:"+e.Tenant+":", time.Sleep)
}

func TestScript_TwoKeysInOneSlot(t *testing.T) {
	e := Stack(t)
	c := e.Cache()
	s := cache.NewScript(`redis.call('SET', KEYS[1], ARGV[1], 'PX', 5000); redis.call('SET', KEYS[2], ARGV[1], 'PX', 5000); return redis.call('GET', KEYS[2])`)
	a, b := cache.Slot("odin:"+e.Tenant, "a"), cache.Slot("odin:"+e.Tenant, "b")
	v, err := c.Run(context.Background(), s, []string{a, b}, "x")
	require.NoError(t, err)
	require.Equal(t, "x", v)
	_, err = c.Run(context.Background(), s, []string{a, cache.Key("odin", "elsewhere")}, "x")
	require.Error(t, err)
}

func TestBlob_ConditionalWriteRangeAndList(t *testing.T) {
	b := Stack(t).Blob("odin")
	ctx := context.Background()
	t.Cleanup(func() { _ = b.Delete(ctx, "a/one"); _ = b.Delete(ctx, "a/two") })
	done, err := b.PutIfAbsent(ctx, "a/one", strings.NewReader("hello"), 5)
	require.NoError(t, err)
	require.True(t, done)
	done, err = b.PutIfAbsent(ctx, "a/one", strings.NewReader("other"), 5)
	require.NoError(t, err)
	require.False(t, done)
	r, err := b.GetRange(ctx, "a/one", 1, 3)
	require.NoError(t, err)
	buf := make([]byte, 10)
	n, _ := r.Read(buf)
	require.NoError(t, r.Close())
	require.Equal(t, "ell", string(buf[:n]))
	require.NoError(t, b.Put(ctx, "a/two", strings.NewReader("x"), 1))
	l, err := b.List(ctx, "a/", "a/one")
	require.NoError(t, err)
	require.Len(t, l, 1)
	require.Equal(t, "a/two", l[0].Key)
	_, err = b.Get(ctx, "a/none")
	require.True(t, errs.Is(err, "not_found"))
	u, err := b.Presign(ctx, http.MethodGet, "a/one", time.Minute)
	require.NoError(t, err)
	res, err := http.Get(u)
	require.NoError(t, err)
	_ = res.Body.Close()
	require.Equal(t, 200, res.StatusCode)
}

// An address made by PresignPut takes the upload it was made for and no other.
func TestBlob_PresignPut_HoldsTypeSizeAndChecksum(t *testing.T) {
	b := Stack(t).Blob("odin")
	ctx := context.Background()
	t.Cleanup(func() { _ = b.Delete(ctx, "p/one") })
	body := []byte("hello")
	sum := sha256.Sum256(body)
	check := base64.StdEncoding.EncodeToString(sum[:])
	h := http.Header{"Content-Type": {"image/png"}, "Content-Length": {"5"}, "X-Amz-Checksum-Sha256": {check}}
	u, err := b.PresignPut(ctx, "p/one", h, time.Minute)
	require.NoError(t, err)
	send := func(body []byte, kind, check string) int {
		req, err := http.NewRequestWithContext(ctx, http.MethodPut, u, bytes.NewReader(body))
		require.NoError(t, err)
		req.Header.Set("Content-Type", kind)
		req.Header.Set("X-Amz-Checksum-Sha256", check)
		res, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		_, _ = io.Copy(io.Discard, res.Body)
		_ = res.Body.Close()
		return res.StatusCode
	}
	require.Equal(t, 403, send(body, "text/html", check), "another type")
	require.Equal(t, 403, send([]byte("hello, and more"), "image/png", check), "another size")
	other := sha256.Sum256([]byte("other"))
	require.Equal(t, 403, send(body, "image/png", base64.StdEncoding.EncodeToString(other[:])), "another checksum in the header")
	require.GreaterOrEqual(t, send([]byte("jello"), "image/png", check), 400, "other bytes of the same size")
	_, err = b.Get(ctx, "p/one")
	require.True(t, errs.Is(err, "not_found"), "nothing was stored by a refused upload")
	require.Equal(t, 200, send(body, "image/png", check))
	r, err := b.Get(ctx, "p/one")
	require.NoError(t, err)
	got, _ := io.ReadAll(r)
	require.NoError(t, r.Close())
	require.Equal(t, "hello", string(got))
}

// A writer that names its columns goes on working when the table gets a column it does not know.
func TestClickHouse_InsertInto_ATableWithANewColumn(t *testing.T) {
	c := Stack(t).ClickHouse("default")
	ctx := context.Background()
	db := "it" + strings.ToLower(strings.TrimPrefix(Stack(t).Tenant, "tnt_"))
	t.Cleanup(func() { _ = c.Exec(ctx, "DROP DATABASE IF EXISTS "+db) })
	files := fileMap{"0001_b.sql": "CREATE TABLE IF NOT EXISTS " + db + ".b (n UInt32, s String) ENGINE = MergeTree ORDER BY n"}.fs()
	_, err := migrate.ClickHouse(ctx, c, Stack(t).Name(), db, files)
	require.NoError(t, err)
	require.NoError(t, c.InsertInto(ctx, db+".b", []string{"n", "s"}, [][]any{{uint32(1), "one"}}))
	require.NoError(t, c.Exec(ctx, "ALTER TABLE "+db+".b ADD COLUMN later String DEFAULT 'unset'"))
	require.Error(t, c.Insert(ctx, db+".b", [][]any{{uint32(2), "two"}}), "without names the row no longer fits")
	require.NoError(t, c.InsertInto(ctx, db+".b", []string{"n", "s"}, [][]any{{uint32(2), "two"}}))
	require.NoError(t, c.InsertInto(ctx, db+".b", []string{"s", "n"}, [][]any{{"three", uint32(3)}}), "in the order of the names")
	rows, err := c.Strings(ctx, "SELECT toString(n), concat(s, ':', later) FROM "+db+".b ORDER BY n")
	require.NoError(t, err)
	require.Equal(t, [][2]string{{"1", "one:unset"}, {"2", "two:unset"}, {"3", "three:unset"}}, rows)
	for _, bad := range [][]string{nil, {}, {"n", "n"}, {"n; DROP"}, {"N"}, {""}} {
		require.Error(t, c.InsertInto(ctx, db+".b", bad, [][]any{{uint32(9), "x"}}), bad)
	}
	require.Error(t, c.InsertInto(ctx, db+".b", []string{"n", "s"}, [][]any{{uint32(9)}}), "a row shorter than the names")
}

func TestClickHouse_SentTwice_ChangesNothing(t *testing.T) {
	c := Stack(t).ClickHouse("default")
	ctx := context.Background()
	db := "it" + strings.ToLower(strings.TrimPrefix(Stack(t).Tenant, "tnt_"))
	t.Cleanup(func() { _ = c.Exec(ctx, "DROP DATABASE IF EXISTS "+db) })
	files := fileMap{"0001_a.sql": "CREATE TABLE IF NOT EXISTS " + db + ".a (n UInt32) ENGINE = MergeTree ORDER BY n"}.fs()
	got, err := migrate.ClickHouse(ctx, c, Stack(t).Name(), db, files)
	require.NoError(t, err)
	require.Equal(t, []int{1}, got)
	got, err = migrate.ClickHouse(ctx, c, Stack(t).Name(), db, files)
	require.NoError(t, err)
	require.Empty(t, got)
	require.NoError(t, c.Insert(ctx, db+".a", [][]any{{uint32(1)}, {uint32(2)}}))
	rows, err := c.Strings(ctx, "SELECT toString(count()), '' FROM "+db+".a")
	require.NoError(t, err)
	require.Equal(t, "2", rows[0][0])
}
