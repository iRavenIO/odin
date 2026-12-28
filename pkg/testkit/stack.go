package testkit

import (
	"bufio"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/iRavenIO/odin/pkg/blob"
	"github.com/iRavenIO/odin/pkg/cache"
	"github.com/iRavenIO/odin/pkg/ch"
	"github.com/iRavenIO/odin/pkg/ids"
	"github.com/iRavenIO/odin/pkg/instance"
	"github.com/iRavenIO/odin/pkg/queue"
	"github.com/iRavenIO/odin/pkg/rq"
)

// Env is the development stack as one test sees it: with a tenant of its own.
type Env struct {
	Tenant string
	t      *testing.T
	dev    string
	vars   map[string]string
}

// Stack finds the development stack: dev/stack.env in a folder above the test, or in an odin that was cloned beside
// the service. Without it the test is skipped, and a skipped test is reported as not run.
//
// ODIN_STACK_PARTS may name the parts that are running, "rqlite,cache" for example; a test that needs another part
// is then skipped too. Without it, a part that does not answer fails the test.
func Stack(t *testing.T) *Env {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		for _, dev := range []string{filepath.Join(dir, "dev"), filepath.Join(dir, "odin", "dev")} {
			if vars, err := variables(filepath.Join(dev, "stack.env")); err == nil {
				return &Env{Tenant: ids.New("tnt"), t: t, dev: dev, vars: vars}
			}
		}
		up := filepath.Dir(dir)
		if up == dir {
			t.Skip("NOT RUN: there is no dev/stack.env above this folder")
		}
		dir = up
	}
}

func variables(file string) (map[string]string, error) {
	f, err := os.Open(file)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	vars := map[string]string{}
	s := bufio.NewScanner(f)
	for s.Scan() {
		if k, v, ok := strings.Cut(s.Text(), "="); ok && !strings.HasPrefix(k, "#") {
			vars[k] = v
		}
	}
	return vars, s.Err()
}

func (e *Env) need(part string) {
	e.t.Helper()
	if p, ok := os.LookupEnv("ODIN_STACK_PARTS"); ok && !slices.Contains(strings.Split(p, ","), part) {
		e.t.Skip("NOT RUN: the development stack runs without " + part)
	}
}

func must[T any](t *testing.T, v T, err error) T {
	t.Helper()
	if err != nil {
		t.Fatalf("the development stack does not answer: %v", err)
	}
	return v
}

// Var returns a value of dev/stack.env.
func (e *Env) Var(name string) string {
	e.t.Helper()
	v, ok := e.vars[name]
	if !ok {
		e.t.Fatalf("dev/stack.env has no %s", name)
	}
	return v
}

// Name is the stack's ODIN_NAME. A stack.env without one is a development stack from before the name.
func (e *Env) Name() instance.Name {
	e.t.Helper()
	v, ok := e.vars["ODIN_NAME"]
	if !ok {
		v = instance.Dev
	}
	n, err := instance.Parse(v)
	if err != nil {
		e.t.Fatal(err)
	}
	return n
}

// DB connects to rqlite.
func (e *Env) DB() *rq.DB {
	e.t.Helper()
	e.need("rqlite")
	db, err := rq.Open(e.Var("ODIN_ODIN_DB_URL"))
	return must(e.t, db, err)
}

// Cache connects to the cache.
func (e *Env) Cache() cache.Client {
	e.t.Helper()
	e.need("cache")
	c, err := cache.Open(e.Var("ODIN_CACHE_URL"), e.Name())
	must(e.t, c, err)
	e.t.Cleanup(func() { _ = c.Close() })
	return c
}

// Queue connects to the queue, for the test's own tenant.
func (e *Env) Queue() *queue.Conn {
	e.t.Helper()
	e.need("queue")
	c, err := queue.Open(e.Var("ODIN_QUEUE_URL"), e.Tenant)
	must(e.t, c, err)
	e.t.Cleanup(c.Close)
	return c
}

// ClickHouse connects to a database of the trace store, by the name it has there.
func (e *Env) ClickHouse(database string) *ch.Conn {
	e.t.Helper()
	e.need("clickhouse")
	c, err := ch.Open(ch.Config{Address: e.Var("DEV_TRACE_STORE_NATIVE"), Database: database,
		User: e.Var("DEV_TRACE_STORE_USER"), Password: e.Var("DEV_TRACE_STORE_PASSWORD")})
	must(e.t, c, err)
	e.t.Cleanup(func() { _ = c.Close() })
	return c
}

// Blob opens a product's part of the object store, under the test's own tenant.
func (e *Env) Blob(product string) *blob.Store {
	e.t.Helper()
	e.need("rustfs")
	s, err := blob.Open(blob.Config{Endpoint: e.Var("DEV_OBJECT_STORE_ENDPOINT"), Region: e.Var("DEV_OBJECT_STORE_REGION"),
		Bucket: e.Var("DEV_OBJECT_STORE_BUCKET"), AccessKey: e.Var("DEV_OBJECT_STORE_ACCESS_KEY"),
		SecretKey: e.Var("DEV_OBJECT_STORE_SECRET_KEY"), Tenant: e.Tenant, Product: product})
	return must(e.t, s, err)
}

// Stop stops one part of the stack, by its name in compose.yaml. Such a test runs alone. The part is started again
// when the test ends.
func (e *Env) Stop(name string) {
	e.t.Helper()
	e.compose("stop", name)
	e.t.Cleanup(func() { e.compose("start", name) })
}

// Start starts a part that was stopped.
func (e *Env) Start(name string) { e.t.Helper(); e.compose("start", name) }

// Prepare runs again one of the parts that prepare the stack, "keyservice-init" for example, and waits for its end.
func (e *Env) Prepare(name string) { e.t.Helper(); e.compose("run", "--rm", "--no-deps", name) }

func (e *Env) compose(args ...string) {
	e.t.Helper()
	if _, own := os.LookupEnv("ODIN_STACK_PARTS"); own {
		e.t.Skip("NOT RUN: the stack was not started by compose, so compose cannot reach its parts")
	}
	cmd := exec.Command("docker", append([]string{"compose", "-f", "compose.yaml"}, args...)...)
	cmd.Dir = e.dev
	if out, err := cmd.CombinedOutput(); err != nil {
		e.t.Fatalf("docker compose %s: %v\n%s", strings.Join(args, " "), err, out)
	}
}

// KeyServiceTokenFile is the file with the development token of the key service.
func (e *Env) KeyServiceTokenFile() string {
	e.t.Helper()
	e.need("keyservice")
	return filepath.Join(filepath.Dir(e.dev), e.Var("ODIN_KEYSERVICE_TOKEN_FILE"))
}
