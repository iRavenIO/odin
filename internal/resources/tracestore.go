package resources

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/ClickHouse/clickhouse-go/v2"

	"github.com/iRavenIO/odin/pkg/ch"
	"github.com/iRavenIO/odin/pkg/ids"
	"github.com/iRavenIO/odin/pkg/product"
)

// TraceStore are the fields of the resource trace_store.
type TraceStore struct {
	Endpoint, User string
	Password       []byte
	Secure         bool
}

// TraceProducts are the products that keep records in the trace store, each in a database of its own.
var TraceProducts = product.Names(func(p product.Product) bool { return p.Traces })

// What ClickHouse answers for a database that is there already.
const databaseExists = 82

// TraceStore does in the database of every product what the product will do there: it makes the database if it
// is absent, then creates a table, writes to it, reads it and drops it.
func (t *Tester) TraceStore(ctx context.Context, c TraceStore, allowPrivate bool) string {
	return t.run(ctx, func(p *probe) (string, error) {
		conn, err := ch.Open(ch.Config{Address: c.Endpoint, User: c.User, Password: string(c.Password),
			TLS: c.Secure, Roots: t.Roots, Dial: t.dialer(p, allowPrivate, !c.Secure)})
		if err != nil {
			return NoAddress, err
		}
		defer func() { _ = conn.Close() }()
		if err := conn.Ping(p.ctx); err != nil {
			return traceCause(err), err
		}
		if len(t.Databases) == 0 {
			return Refused, errors.New("resources: no database to try")
		}
		for _, database := range t.Databases {
			if err := tryDatabase(p, conn, database); err != nil {
				return traceCause(err), err
			}
		}
		return "", nil
	})
}

// tryDatabase leaves the database as it found it.
func tryDatabase(p *probe, conn *ch.Conn, database string) (err error) {
	table := database + ".odin_selftest_" + strings.ToLower(strings.TrimPrefix(ids.New("tst"), "tst_"))
	made, dropped := false, false
	defer func() {
		if !p.reached() {
			return
		}
		if !dropped {
			_ = conn.Exec(p.after, "DROP TABLE IF EXISTS "+table)
		}
		// Only a database this test made, and only while nobody else has put a table into it.
		if made {
			rows, err := conn.Strings(p.after, "SELECT toString(count()), '' FROM system.tables WHERE database = '"+database+"'")
			if err == nil && len(rows) == 1 && rows[0][0] == "0" {
				_ = conn.Exec(p.after, "DROP DATABASE "+database)
			}
		}
	}()
	// Where the store is shared, the database is there and the user may not make one, so that is asked first.
	there, err := conn.Strings(p.ctx, "SELECT name, '' FROM system.databases WHERE name = '"+database+"'")
	if err != nil {
		return err
	}
	if len(there) == 0 {
		// Without IF NOT EXISTS, so that the answer says whose the database is.
		err = conn.Exec(p.ctx, "CREATE DATABASE "+database)
		var refused *clickhouse.Exception
		switch {
		case err == nil:
			made = true
		case !errors.As(err, &refused) || refused.Code != databaseExists:
			return err
		}
	}
	if err := conn.Exec(p.ctx, "CREATE TABLE "+table+" (v String) ENGINE = MergeTree ORDER BY v"); err != nil {
		return err
	}
	if err := conn.Insert(p.ctx, table, [][]any{{table}}); err != nil {
		return err
	}
	rows, err := conn.Strings(p.ctx, "SELECT v, v FROM "+table)
	if err != nil || len(rows) != 1 || rows[0][0] != table {
		return errors.Join(err, errors.New("resources: another row was read"))
	}
	if err := conn.Exec(p.ctx, "DROP TABLE "+table); err != nil {
		return err
	}
	dropped = true
	return nil
}

// traceCause tells a refused sign-in apart: unknown user, wrong password, authentication failed.
func traceCause(err error) string {
	var refused *clickhouse.Exception
	if errors.As(err, &refused) && slices.Contains([]int32{192, 193, 516}, refused.Code) {
		return WrongCredentials
	}
	return Refused
}
