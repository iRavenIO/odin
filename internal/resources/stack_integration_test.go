//go:build integration

package resources_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/iRavenIO/odin/internal/mail"
	"github.com/iRavenIO/odin/internal/resources"
	"github.com/iRavenIO/odin/pkg/ids"
	"github.com/iRavenIO/odin/pkg/testkit"
)

var stack = &resources.Tester{Dial: open, Databases: []string{"odin", "huginn", "saga"}}

func objects(e *testkit.Env) resources.ObjectStore {
	return resources.ObjectStore{Endpoint: e.Var("DEV_OBJECT_STORE_ENDPOINT"), Region: e.Var("DEV_OBJECT_STORE_REGION"),
		Bucket: e.Var("DEV_OBJECT_STORE_BUCKET"), AccessKey: e.Var("DEV_OBJECT_STORE_ACCESS_KEY"),
		SecretKey: []byte(e.Var("DEV_OBJECT_STORE_SECRET_KEY")), PathStyle: true}
}

// left are the objects a test of the store left under the test's tenant.
func left(t *testing.T, e *testkit.Env) int {
	t.Helper()
	all, err := e.Blob("odin").List(ctx, "selftest/", "")
	require.NoError(t, err)
	return len(all)
}

func TestResource_object_store_OK(t *testing.T) {
	e := testkit.Stack(t)
	_, cause := stack.ObjectStore(ctx, e.Tenant, objects(e), true)
	require.Empty(t, cause)
	require.Zero(t, left(t, e))
}

func TestObjectStore_RecordsConditionalWrites(t *testing.T) {
	e := testkit.Stack(t)
	conditional, cause := stack.ObjectStore(ctx, e.Tenant, objects(e), true)
	require.Empty(t, cause)
	t.Logf("conditional_writes of the store of the development stack: %t", conditional)
	// The store is asked again, apart from the tester, and must say the same.
	s := e.Blob("odin")
	key := "selftest/" + ids.New("tst")
	t.Cleanup(func() { require.NoError(t, s.Delete(ctx, key)) })
	require.NoError(t, s.Put(ctx, key, bytes.NewReader([]byte("a")), 1))
	wrote, err := s.PutIfAbsent(ctx, key, bytes.NewReader([]byte("b")), 1)
	require.NoError(t, err)
	require.Equal(t, !wrote, conditional)
}

func TestResource_object_store_wrong_credentials_OfTheStack(t *testing.T) {
	e := testkit.Stack(t)
	c := objects(e)
	c.SecretKey = []byte("not-the-secret-key")
	_, cause := stack.ObjectStore(ctx, e.Tenant, c, true)
	require.Equal(t, "wrong_credentials", cause)
	c = objects(e)
	c.Bucket = "no-such-bucket-of-a-test"
	_, cause = stack.ObjectStore(ctx, e.Tenant, c, true)
	require.Equal(t, "refused", cause)
}

func traces(e *testkit.Env) resources.TraceStore {
	return resources.TraceStore{Endpoint: e.Var("DEV_TRACE_STORE_NATIVE"), User: e.Var("DEV_TRACE_STORE_USER"), Password: []byte(e.Var("DEV_TRACE_STORE_PASSWORD"))}
}

// tables are the databases and tables of the products, the self-test's among them. Only one test of the trace
// store runs at a time.
func tables(t *testing.T, e *testkit.Env) [][2]string {
	t.Helper()
	rows, err := e.ClickHouse("").Strings(ctx, "SELECT * FROM (SELECT name, '' FROM system.databases WHERE name IN ('odin', 'huginn', 'saga') "+
		"UNION ALL SELECT database, name FROM system.tables WHERE database IN ('odin', 'huginn', 'saga')) ORDER BY 1, 2")
	require.NoError(t, err)
	return rows
}

func TestResource_trace_store_OK(t *testing.T) {
	e := testkit.Stack(t)
	before := tables(t, e)
	require.Empty(t, stack.TraceStore(ctx, traces(e), true))
	require.Equal(t, before, tables(t, e))
}

func TestResource_trace_store_wrong_credentials(t *testing.T) {
	e := testkit.Stack(t)
	c := traces(e)
	c.Password = []byte("not-the-password")
	require.Equal(t, "wrong_credentials", stack.TraceStore(ctx, c, true))
}

// The statement is refused by the store, after the sign-in was taken.
func TestResource_trace_store_refused(t *testing.T) {
	e := testkit.Stack(t)
	tester := &resources.Tester{Dial: stack.Dial, Databases: []string{"not a name"}}
	require.Equal(t, "refused", tester.TraceStore(ctx, traces(e), true))
}

// A user who may write to one database only passes there and fails where a product would.
func TestResource_trace_store_refused_WhereOnlyOneDatabaseMayBeWritten(t *testing.T) {
	e := testkit.Stack(t)
	admin := e.ClickHouse("")
	name := "tst" + strings.ToLower(strings.TrimPrefix(ids.New("tst"), "tst_"))
	t.Cleanup(func() {
		require.NoError(t, admin.Exec(ctx, "DROP USER IF EXISTS "+name))
		require.NoError(t, admin.Exec(ctx, "DROP DATABASE IF EXISTS "+name))
	})
	require.NoError(t, admin.Exec(ctx, "CREATE DATABASE "+name))
	require.NoError(t, admin.Exec(ctx, "CREATE USER "+name+" IDENTIFIED WITH plaintext_password BY 'made-for-a-test'"))
	require.NoError(t, admin.Exec(ctx, "GRANT CREATE TABLE, DROP TABLE, INSERT, SELECT ON "+name+".* TO "+name))
	c := traces(e)
	c.User, c.Password = name, []byte("made-for-a-test")
	before := tables(t, e)
	require.Equal(t, "refused", stack.TraceStore(ctx, c, true))
	require.Equal(t, before, tables(t, e))
	// The user of an installation: its databases are there, and it may not make one.
	require.Empty(t, (&resources.Tester{Dial: open, Databases: []string{name}}).TraceStore(ctx, c, true))
}

// A database the test made is removed again. One that was there stays, with what it holds, also when empty.
func TestResource_trace_store_OK_RemovesOnlyWhatItMade(t *testing.T) {
	e := testkit.Stack(t)
	admin := e.ClickHouse("")
	name := "tst" + strings.ToLower(strings.TrimPrefix(ids.New("tst"), "tst_"))
	absent, empty, held := name+"_absent", name+"_empty", name+"_held"
	t.Cleanup(func() {
		for _, d := range []string{absent, empty, held} {
			require.NoError(t, admin.Exec(ctx, "DROP DATABASE IF EXISTS "+d))
		}
	})
	require.NoError(t, admin.Exec(ctx, "CREATE DATABASE "+empty))
	require.NoError(t, admin.Exec(ctx, "CREATE DATABASE "+held))
	require.NoError(t, admin.Exec(ctx, "CREATE TABLE "+held+".kept (v String) ENGINE = MergeTree ORDER BY v"))
	tester := &resources.Tester{Dial: stack.Dial, Databases: []string{absent, empty, held}}
	require.Empty(t, tester.TraceStore(ctx, traces(e), true))
	rows, err := admin.Strings(ctx, "SELECT * FROM (SELECT name, '' FROM system.databases WHERE startsWith(name, '"+name+"') "+
		"UNION ALL SELECT database, name FROM system.tables WHERE startsWith(database, '"+name+"')) ORDER BY 1, 2")
	require.NoError(t, err)
	require.Equal(t, [][2]string{{empty, ""}, {held, ""}, {held, "kept"}}, rows)
}

// cut passes a connection on until the client sends what is named, then ends it.
type cut struct {
	net.Conn
	at   string
	once *sync.Once
	hit  *bool
}

func (c cut) Write(b []byte) (int, error) {
	stop := false
	if bytes.Contains(b, []byte(c.at)) {
		c.once.Do(func() { stop, *c.hit = true, true })
	}
	if stop {
		_ = c.Conn.Close()
		return 0, io.ErrClosedPipe
	}
	return c.Conn.Write(b)
}

func TestTraceStore_RemovesWhenItFailsHalfWay(t *testing.T) {
	e := testkit.Stack(t)
	before := tables(t, e)
	var (
		once sync.Once
		hit  bool
	)
	tester := &resources.Tester{Databases: stack.Databases, Dial: func(a, b bool) resources.DialFunc {
		raw := open(a, b)
		return func(c context.Context, network, address string) (net.Conn, error) {
			conn, err := raw(c, network, address)
			if err != nil {
				return nil, err
			}
			return cut{conn, "INSERT INTO odin.odin_selftest_", &once, &hit}, nil
		}
	}}
	require.Equal(t, "refused", tester.TraceStore(ctx, traces(e), true))
	require.True(t, hit, "the failure was not made")
	require.Equal(t, before, tables(t, e), "the table is still there")
}

// api asks the mail catcher of the stack.
func api(t *testing.T, method, address, body string) []byte {
	t.Helper()
	req, err := http.NewRequestWithContext(ctx, method, address, bytes.NewReader([]byte(body)))
	require.NoError(t, err)
	res, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
	require.NoError(t, err)
	defer func() { _ = res.Body.Close() }()
	require.Equal(t, 200, res.StatusCode)
	b, err := io.ReadAll(res.Body)
	require.NoError(t, err)
	return b
}

func TestResource_mail_OK(t *testing.T) {
	e := testkit.Stack(t)
	host, port, err := net.SplitHostPort(e.Var("DEV_MAIL_SMTP"))
	require.NoError(t, err)
	n, err := strconv.Atoi(port)
	require.NoError(t, err)
	to := ids.New("tst") + "@example.org"
	require.Empty(t, stack.Mail(ctx, mail.Config{Host: host, Port: n, Encryption: mail.None,
		FromAddress: "odin@example.org", FromName: "Odin"}, to, true))
	var found struct {
		Messages []struct{ ID, Subject string } `json:"messages"`
	}
	base := e.Var("DEV_MAIL_API")
	require.NoError(t, json.Unmarshal(api(t, "GET", base+"/api/v1/search?query="+url.QueryEscape("to:"+to), ""), &found))
	require.Len(t, found.Messages, 1)
	require.Equal(t, "Test of the mail settings", found.Messages[0].Subject)
	// Only this message is removed.
	api(t, "DELETE", base+"/api/v1/messages", `{"IDs":["`+found.Messages[0].ID+`"]}`)
}
