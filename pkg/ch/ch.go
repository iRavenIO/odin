// Package ch opens the connection to the trace store, ClickHouse, over its native protocol.
package ch

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net"
	"regexp"
	"strings"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"

	"github.com/iRavenIO/odin/pkg/errs"
)

// Config says where the store is. Database is the product's own.
type Config struct {
	Address, Database, User, Password string
	TLS                               bool
	// Dial, if set, makes every connection. TLS is then put on it here, because the library does not do it.
	Dial func(ctx context.Context, network, address string) (net.Conn, error)
	// Roots are the certificates that are trusted; nil is the system's.
	Roots *x509.CertPool
}

// Conn is a pool of connections to one product's database.
type Conn struct{ c driver.Conn }

// Open makes the pool. It connects at the first use.
func Open(cfg Config) (*Conn, error) {
	o := &clickhouse.Options{Addr: []string{cfg.Address}, DialTimeout: 2 * time.Second, ReadTimeout: 30 * time.Second,
		Auth: clickhouse.Auth{Database: cfg.Database, Username: cfg.User, Password: cfg.Password}}
	if cfg.TLS {
		o.TLS = &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: cfg.Roots}
	}
	if cfg.Dial != nil {
		o.DialContext = dialWith(cfg.Dial, o.TLS)
	}
	c, err := clickhouse.Open(o)
	if err != nil {
		return nil, errors.New("ch: the settings of the trace store are wrong")
	}
	return &Conn{c}, nil
}

func dialWith(dial func(context.Context, string, string) (net.Conn, error), secure *tls.Config) func(context.Context, string) (net.Conn, error) {
	return func(ctx context.Context, address string) (net.Conn, error) {
		conn, err := dial(ctx, "tcp", address)
		if err != nil || secure == nil {
			return conn, err
		}
		cfg := secure.Clone()
		if cfg.ServerName, _, err = net.SplitHostPort(address); err != nil {
			_ = conn.Close()
			return nil, errors.New("ch: not an address")
		}
		t := tls.Client(conn, cfg)
		if err := t.HandshakeContext(ctx); err != nil {
			_ = conn.Close()
			return nil, err
		}
		return t, nil
	}
}

// fault keeps a refusal of the server apart from a server that does not answer.
func fault(err error) error {
	var refused *clickhouse.Exception
	if err == nil || errors.As(err, &refused) || errors.Is(err, context.Canceled) {
		return err
	}
	return errs.New("store_unavailable", map[string]any{"store": "trace"})
}

// Exec runs a statement that answers nothing.
func (c *Conn) Exec(ctx context.Context, query string, args ...any) error {
	return fault(c.c.Exec(ctx, query, args...))
}

// Query runs a reading statement. The caller closes the rows.
func (c *Conn) Query(ctx context.Context, query string, args ...any) (driver.Rows, error) {
	r, err := c.c.Query(ctx, query, args...)
	return r, fault(err)
}

// Strings returns the first two columns of every row, as text.
func (c *Conn) Strings(ctx context.Context, query string) ([][2]string, error) {
	rows, err := c.Query(ctx, query)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out [][2]string
	for rows.Next() {
		var r [2]string
		if err := rows.Scan(&r[0], &r[1]); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, fault(rows.Err())
}

var tableName = regexp.MustCompile(`^[a-z][a-z0-9_]*(\.[a-z][a-z0-9_]*)?$`)

// Insert sends the rows in one batch. Each row holds a value for every column, in the table's order.
func (c *Conn) Insert(ctx context.Context, table string, rows [][]any) error {
	if !tableName.MatchString(table) {
		return errors.New("ch: not the name of a table")
	}
	if len(rows) == 0 {
		return nil
	}
	b, err := c.c.PrepareBatch(ctx, "INSERT INTO "+table)
	if err != nil {
		return fault(err)
	}
	for _, r := range rows {
		if err := b.Append(r...); err != nil {
			_ = b.Abort()
			return errors.New("ch: a row does not fit the table")
		}
	}
	return fault(b.Send())
}

var columnName = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)

// InsertInto sends the rows in one batch into the named columns. Each row holds a value for each
// name, in the order of the names. A column that is not named gets its default, so a writer goes
// on working when a later version adds a column to the table. Use it for every table that more
// than one version of a service may write.
func (c *Conn) InsertInto(ctx context.Context, table string, columns []string, rows [][]any) error {
	if !tableName.MatchString(table) {
		return errors.New("ch: not the name of a table")
	}
	if len(columns) == 0 {
		return errors.New("ch: InsertInto needs the names of the columns")
	}
	seen := make(map[string]bool, len(columns))
	for _, name := range columns {
		if !columnName.MatchString(name) || seen[name] {
			return errors.New("ch: not the name of a column, or named twice")
		}
		seen[name] = true
	}
	for _, r := range rows {
		if len(r) != len(columns) {
			return errors.New("ch: a row does not fit the named columns")
		}
	}
	if len(rows) == 0 {
		return nil
	}
	b, err := c.c.PrepareBatch(ctx, "INSERT INTO "+table+" ("+strings.Join(columns, ", ")+")")
	if err != nil {
		return fault(err)
	}
	for _, r := range rows {
		if err := b.Append(r...); err != nil {
			_ = b.Abort()
			return errors.New("ch: a row does not fit the table")
		}
	}
	return fault(b.Send())
}

// Ping tells whether the store answers.
func (c *Conn) Ping(ctx context.Context) error { return fault(c.c.Ping(ctx)) }

// Close ends the pool.
func (c *Conn) Close() error { return c.c.Close() }
