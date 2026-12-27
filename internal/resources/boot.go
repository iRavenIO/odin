package resources

import (
	"context"
	"errors"
	"net"
	"net/url"
	"strings"
	"time"

	"github.com/iRavenIO/odin/pkg/cache"
	"github.com/iRavenIO/odin/pkg/errs"
	"github.com/iRavenIO/odin/pkg/ids"
	"github.com/iRavenIO/odin/pkg/rq"
)

// Boot are the systems the program was started with. Their addresses are the deployment's, so netguard does not
// judge them.
type Boot struct {
	DB     *rq.DB
	Tenant string
	Cache  cache.Client
	Queue  interface {
		RoundTrip(ctx context.Context) error
	}
	Sealer interface {
		Seal(ctx context.Context, key string, plaintext []byte, aad string) (string, error)
		Open(ctx context.Context, key, sealed, aad string) ([]byte, error)
	}
	DBURL, CacheURL, QueueURL, KeyURL, KeyRole string
}

func bootCause(err error) string {
	for _, code := range []string{"store_unavailable", "cache_unavailable", "queue_unavailable"} {
		if errs.Is(err, code) {
			return NoAddress
		}
	}
	return Refused
}

// reachable tells whether one of the addresses accepts a connection.
func reachable(ctx context.Context, addresses string) error {
	var last error
	for _, a := range strings.Split(addresses, ",") {
		u, err := url.Parse(strings.TrimSpace(a))
		if err != nil || u.Host == "" {
			return errors.New("resources: not an address")
		}
		conn, err := (&net.Dialer{Timeout: 3 * time.Second}).DialContext(ctx, "tcp", u.Host)
		if err == nil {
			_ = conn.Close()
			return nil
		}
		last = err
	}
	return last
}

// RQLite writes, reads and removes one row under a self-test name.
func (t *Tester) RQLite(ctx context.Context) string {
	return t.run(ctx, func(p *probe) (string, error) {
		// The client tries again and again where nothing listens, so that is asked first.
		if err := reachable(p.ctx, t.Boot.DBURL); err != nil {
			return NoAddress, err
		}
		db, name := t.Boot.DB, "odin.selftest."+ids.New("tst")
		remove := rq.Stmt{SQL: "DELETE FROM odin_setting WHERE name = ? AND tenant_id = ?", Args: []any{name, t.Boot.Tenant}}
		defer func() { _, _ = db.Exec(p.after, remove) }()
		_, err := db.Exec(p.ctx, rq.Stmt{SQL: "INSERT INTO odin_setting (tenant_id, name, value, version, updated_by, " +
			"updated_at, created_at) VALUES (?, ?, '1', 1, '', 0, 0)", Args: []any{t.Boot.Tenant, name}})
		if err != nil {
			return bootCause(err), err
		}
		var value string
		if err := db.QueryOne(p.ctx, rq.Weak, rq.Stmt{SQL: "SELECT value FROM odin_setting WHERE name = ? AND tenant_id = ?",
			Args: []any{name, t.Boot.Tenant}}, &value); err != nil || value != "1" {
			return bootCause(err), errors.Join(err, errors.New("resources: another value was read"))
		}
		return "", nil
	})
}

// Cache writes, reads and removes one value under a self-test name.
func (t *Tester) Cache(ctx context.Context) string {
	return t.run(ctx, func(p *probe) (string, error) {
		key, want := cache.Key("odin", "selftest", ids.New("tst")), ids.New("tst")
		defer func() { _ = t.Boot.Cache.Del(p.after, key) }()
		if err := t.Boot.Cache.Set(p.ctx, key, want, time.Minute); err != nil {
			return bootCause(err), err
		}
		got, _, err := t.Boot.Cache.Get(p.ctx, key)
		if err != nil || got != want {
			return bootCause(err), errors.Join(err, errors.New("resources: another value was read"))
		}
		return "", nil
	})
}

// Queue sends one value to itself.
func (t *Tester) Queue(ctx context.Context) string {
	return t.run(ctx, func(p *probe) (string, error) {
		if err := t.Boot.Queue.RoundTrip(p.ctx); err != nil {
			return bootCause(err), err
		}
		return "", nil
	})
}

// Redact is an address as it may be shown: without user, password, query and fragment. Several addresses are
// separated by commas. One that cannot be taken apart is not shown at all.
func Redact(addresses string) string {
	var out []string
	for _, a := range strings.Split(addresses, ",") {
		a = strings.TrimSpace(a)
		written := strings.Contains(a, "://")
		if !written {
			a = "x://" + a
		}
		u, err := url.Parse(a)
		if err != nil || u.Host == "" || strings.Contains(u.Path, "@") {
			out = append(out, "(not shown)")
			continue
		}
		shown := url.URL{Scheme: u.Scheme, Host: u.Host, Path: u.Path}
		if !written {
			out = append(out, u.Host+u.Path)
			continue
		}
		out = append(out, shown.String())
	}
	return strings.Join(out, ",")
}
