// Package migrate brings a product's tables to the form its program was built with.
package migrate

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/iRavenIO/odin/pkg/clock"
	"github.com/iRavenIO/odin/pkg/errs"
	"github.com/iRavenIO/odin/pkg/instance"
	"github.com/iRavenIO/odin/pkg/product"
	"github.com/iRavenIO/odin/pkg/rq"
	"github.com/iRavenIO/odin/pkg/version"
)

// ErrChanged is a file whose contents differ from what was applied under its number.
var ErrChanged = errors.New("migrate: a migration that was applied has changed")

type file struct {
	number    int
	name, sum string
	text      string
}

var (
	fileName = regexp.MustCompile(`^([0-9]{4})_([a-z0-9_]+)\.sql$`)
	word     = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)
)

// read returns the files in order. files is the folder itself, or holds exactly the folder dir.
func read(files fs.FS, dir string) ([]file, error) {
	if s, err := fs.Stat(files, dir); err == nil && s.IsDir() {
		sub, err := fs.Sub(files, dir)
		if err != nil {
			return nil, err
		}
		files = sub
	}
	names, err := fs.Glob(files, "*.sql")
	if err != nil {
		return nil, err
	}
	sort.Strings(names)
	out := make([]file, 0, len(names))
	for i, n := range names {
		m := fileName.FindStringSubmatch(path.Base(n))
		if m == nil {
			return nil, fmt.Errorf("migrate: %s is not named NNNN_<name>.sql", n)
		}
		number, _ := strconv.Atoi(m[1])
		if number != i+1 {
			return nil, fmt.Errorf("migrate: %s breaks the sequence, %04d is expected", n, i+1)
		}
		b, err := fs.ReadFile(files, n)
		if err != nil {
			return nil, err
		}
		sum := sha256.Sum256(b)
		out = append(out, file{number, m[2], hex.EncodeToString(sum[:]), string(b)})
	}
	return out, nil
}

// pending checks what was applied against the files and returns those still to apply.
func pending(files []file, applied map[int]string) ([]file, error) {
	var out []file
	for _, f := range files {
		sum, ok := applied[f.number]
		switch {
		case !ok:
			out = append(out, f)
		case sum != f.sum:
			return nil, fmt.Errorf("%w: %04d_%s", ErrChanged, f.number, f.name)
		case len(out) > 0:
			return nil, fmt.Errorf("migrate: %04d is applied and %04d before it is not", f.number, out[0].number)
		}
	}
	return out, nil
}

// RQLite applies the product's files that are not applied yet. Each file and the record of its number are one
// transaction. Several runners may start at once: one applies, the others find it done.
func RQLite(ctx context.Context, db *rq.DB, product string, files fs.FS) (applied []int, err error) {
	if !word.MatchString(product) {
		return nil, errors.New("migrate: the product's name is not a word")
	}
	all, err := read(files, "migrations")
	if err != nil {
		return nil, err
	}
	table := product + "_schema_migration"
	if _, err := db.Exec(ctx, rq.Stmt{SQL: "CREATE TABLE IF NOT EXISTS " + table +
		" (number INTEGER PRIMARY KEY, name TEXT NOT NULL, sha256 TEXT NOT NULL, applied_at INTEGER NOT NULL) STRICT"}); err != nil {
		return nil, err
	}
	for {
		done, err := rqliteDone(ctx, db, table)
		if err != nil {
			return applied, err
		}
		todo, err := pending(all, done)
		if err != nil || len(todo) == 0 {
			return applied, err
		}
		if err := allowed(ctx, db); err != nil {
			return applied, err
		}
		f := todo[0]
		parts, err := split(f.text)
		if err != nil {
			return applied, fmt.Errorf("migrate: %04d_%s: %w", f.number, f.name, err)
		}
		// The number is taken first, so that a second runner stops before it touches a table.
		stmts := []rq.Stmt{{SQL: "INSERT INTO " + table + " (number, name, sha256, applied_at) VALUES (?, ?, ?, ?)",
			Args: []any{f.number, f.name, f.sum, clock.System{}.Now().UnixMilli()}}}
		for _, p := range parts {
			stmts = append(stmts, rq.Stmt{SQL: p})
		}
		if _, err := db.Exec(ctx, stmts...); err != nil {
			// Another runner, or an earlier try of this one whose answer was lost, may have done it.
			if now, e := rqliteDone(ctx, db, table); e == nil && now[f.number] == f.sum {
				continue
			}
			return applied, fmt.Errorf("migrate: %04d_%s: %w", f.number, f.name, err)
		}
		applied = append(applied, f.number)
	}
}

// allowed asks the installation's row whether this program may add to the tables: see version.MayApply. A database
// that has no row yet is a first installation.
func allowed(ctx context.Context, db *rq.DB) error {
	var installed, to string
	rows, err := db.Query(ctx, rq.Strong, rq.Stmt{SQL: "SELECT version, upgrading_to FROM odin_install WHERE id = 1"})
	var refused *rq.SQLError
	if errors.As(err, &refused) && strings.Contains(refused.Error(), "no such table") {
		return nil
	}
	if err != nil {
		return err
	}
	if !rows.Next() {
		return nil
	}
	if err := rows.Scan(&installed, &to); err != nil {
		return err
	}
	return version.MayApply(installed, to)
}

func rqliteDone(ctx context.Context, db *rq.DB, table string) (map[int]string, error) {
	rows, err := db.Query(ctx, rq.Strong, rq.Stmt{SQL: "SELECT number, sha256 FROM " + table})
	if err != nil {
		return nil, err
	}
	out := map[int]string{}
	for rows.Next() {
		var n int
		var sum string
		if err := rows.Scan(&n, &sum); err != nil {
			return nil, err
		}
		out[n] = sum
	}
	return out, nil
}

// Behind tells whether the recorded number is below the one the program was built with.
func Behind(ctx context.Context, db *rq.DB, product string, files fs.FS) (bool, error) {
	if !word.MatchString(product) {
		return true, errors.New("migrate: the product's name is not a word")
	}
	all, err := read(files, "migrations")
	if err != nil {
		return true, err
	}
	var n int
	err = db.QueryOne(ctx, rq.Weak, rq.Stmt{SQL: "SELECT COALESCE(MAX(number), 0) FROM " + product + "_schema_migration"}, &n)
	var refused *rq.SQLError
	if errors.As(err, &refused) {
		return true, nil // the table is not there yet
	}
	if err != nil {
		return true, err
	}
	return n < len(all), nil
}

// Conn is the part of a ClickHouse connection the runner uses.
type Conn interface {
	Exec(ctx context.Context, query string, args ...any) error
	// Strings returns the first two columns of every row, as text.
	Strings(ctx context.Context, query string) ([][2]string, error)
}

// traceProducts are the products that have a database in the trace store.
var traceProducts = product.Names(func(p product.Product) bool { return p.Traces })

var (
	comment = regexp.MustCompile(`--[^\n]*`)
	fixed   = regexp.MustCompile(`(?:^|[^\w.{'])(?:` + strings.Join(traceProducts, "|") + `)\.[a-z_]+`)
)

// unnamed refuses a file that names a database without a place for the installation's name. A development stack
// takes it, because there the two are the same.
func unnamed(all []file, name instance.Name) error {
	for _, f := range all {
		if !name.IsDev() && fixed.MatchString(comment.ReplaceAllString(f.text, "")) {
			return fmt.Errorf("migrate: %04d_%s names a fixed database; write {odin}, {huginn}, {saga} or {vor}", f.number, f.name)
		}
	}
	return nil
}

// named puts the installation's databases into the files: {huginn} is the name of Huginn's. The sum is taken of the
// text that is sent, so a file that an installation has applied stays the same for it.
func named(all []file, name instance.Name) []file {
	var pairs []string
	for _, p := range traceProducts {
		pairs = append(pairs, "{"+p+"}", name.Database(p))
	}
	r, out := strings.NewReplacer(pairs...), make([]file, len(all))
	for i, f := range all {
		f.text = r.Replace(f.text)
		sum := sha256.Sum256([]byte(f.text))
		f.sum = hex.EncodeToString(sum[:])
		out[i] = f
	}
	return out
}

// ClickHouse applies the product's ClickHouse files in the installation's database for it. In a file {odin},
// {huginn}, {saga} and {vor} stand for the names of the databases. There is no transaction around a file, so every
// statement is written to be safe when it is sent twice.
func ClickHouse(ctx context.Context, conn Conn, name instance.Name, product string, files fs.FS) (applied []int, err error) {
	return clickHouse(ctx, conn, name, product, files, func() error { return nil })
}

// clickHouse is ClickHouse with a question, asked only when a file is to be applied, whether it may be.
func clickHouse(ctx context.Context, conn Conn, name instance.Name, product string, files fs.FS,
	may func() error) (applied []int, err error) {
	if err := name.Check(); err != nil {
		return nil, err
	}
	if !word.MatchString(product) {
		return nil, errors.New("migrate: the product's name is not a word")
	}
	all, err := read(files, "migrations/clickhouse")
	if err != nil {
		return nil, err
	}
	if err := unnamed(all, name); err != nil {
		return nil, err
	}
	all = named(all, name)
	database := name.Database(product)
	// Where the stores are shared, the database is there already and the user may not make one.
	there, err := conn.Strings(ctx, "SELECT name, '' FROM system.databases WHERE name = '"+database+"'")
	if err != nil {
		return nil, traceFault(err)
	}
	if len(there) == 0 {
		if err := conn.Exec(ctx, "CREATE DATABASE IF NOT EXISTS "+database); err != nil {
			return nil, traceFault(err)
		}
	}
	table := database + ".schema_migration"
	if err := conn.Exec(ctx, "CREATE TABLE IF NOT EXISTS "+table+" (number UInt32, name String, sha256 String, "+
		"applied_at DateTime64(3, 'UTC')) ENGINE = ReplacingMergeTree ORDER BY number"); err != nil {
		return nil, traceFault(err)
	}
	rows, err := conn.Strings(ctx, "SELECT toString(number), sha256 FROM "+table+" FINAL")
	if err != nil {
		return nil, traceFault(err)
	}
	done := map[int]string{}
	for _, r := range rows {
		n, err := strconv.Atoi(r[0])
		if err != nil {
			return nil, err
		}
		done[n] = r[1]
	}
	todo, err := pending(all, done)
	if err != nil {
		return nil, err
	}
	if len(todo) > 0 {
		if err := may(); err != nil {
			return nil, err
		}
	}
	for _, f := range todo {
		for _, s := range next(f.text) {
			if err := conn.Exec(ctx, s); err != nil {
				return applied, fmt.Errorf("migrate: %04d_%s: %w", f.number, f.name, traceFault(err))
			}
		}
		if err := conn.Exec(ctx, "INSERT INTO "+table+" (number, name, sha256, applied_at) VALUES (?, ?, ?, ?)",
			uint32(f.number), f.name, f.sum, clock.System{}.Now().Truncate(time.Millisecond)); err != nil {
			return applied, traceFault(err)
		}
		applied = append(applied, f.number)
	}
	return applied, nil
}

func traceFault(err error) error {
	var e *errs.Error
	if errors.As(err, &e) {
		return err
	}
	return fmt.Errorf("migrate: ClickHouse refused a statement: %w", err)
}

// next cuts a ClickHouse file at the lines "-- +next".
func next(text string) []string {
	var out []string
	var b strings.Builder
	flush := func() {
		if s := strings.TrimSpace(b.String()); s != "" {
			out = append(out, strings.TrimSuffix(s, ";"))
		}
		b.Reset()
	}
	for line := range strings.Lines(text) {
		if strings.TrimSpace(line) == "-- +next" {
			flush()
			continue
		}
		b.WriteString(line)
	}
	flush()
	return out
}
