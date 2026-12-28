package store

import (
	"context"
	"errors"
	"strings"

	"github.com/iRavenIO/odin/pkg/errs"
	"github.com/iRavenIO/odin/pkg/queue"
	"github.com/iRavenIO/odin/pkg/rq"
)

// Row is the written value of a setting. Value is JSON; for a secret it holds the sealed value only.
type Row struct {
	Name, Value, UpdatedBy string
	Version, UpdatedAt     int64
}

const rowColumns = "SELECT name, value, version, updated_by, updated_at FROM odin_setting WHERE tenant_id = ?"

func (s *Store) rows(ctx context.Context, q rq.Stmt) (map[string]Row, error) {
	rows, err := s.DB.Query(ctx, rq.Weak, q)
	if err != nil {
		return nil, err
	}
	out := map[string]Row{}
	for rows.Next() {
		var r Row
		if err := rows.Scan(&r.Name, &r.Value, &r.Version, &r.UpdatedBy, &r.UpdatedAt); err != nil {
			return nil, err
		}
		out[r.Name] = r
	}
	return out, nil
}

// Values are the written values, by name, those of settings that are no longer declared among them.
func (s *Store) Values(ctx context.Context) (map[string]Row, error) {
	return s.rows(ctx, rq.Stmt{SQL: rowColumns, Args: []any{s.Tenant}})
}

// Value is the written value of one setting, and whether there is one.
func (s *Store) Value(ctx context.Context, name string) (Row, bool, error) {
	m, err := s.rows(ctx, rq.Stmt{SQL: rowColumns + " AND name = ?", Args: []any{s.Tenant, name}})
	r, ok := m[name]
	return r, ok, err
}

func conflict(r Row) error {
	return errs.New("version_conflict", map[string]any{"version": r.Version})
}

// Put writes a value over the version the caller read; 0 says there was none. It is safe to send twice. The events are
// kept if the row changed, and wait for Release: other services read a setting from its entry in the cache.
func (s *Store) Put(ctx context.Context, name, value, by string, ifVersion int64, events ...queue.Message) (Row, error) {
	now := s.Clock.Now().UnixMilli()
	stmt := rq.Stmt{SQL: "INSERT INTO odin_setting (tenant_id, name, value, version, updated_by, updated_at, created_at) " +
		"VALUES (?, ?, ?, 1, ?, ?, ?) ON CONFLICT(name) DO NOTHING", Args: []any{s.Tenant, name, value, by, now, now}}
	if ifVersion != 0 {
		stmt = rq.Stmt{SQL: "UPDATE odin_setting SET value = ?, version = version + 1, updated_by = ?, updated_at = ? " +
			"WHERE name = ? AND tenant_id = ? AND version = ?", Args: []any{value, by, now, name, s.Tenant, ifVersion}}
	}
	stmts, err := s.held(stmt, events, EventHeld)
	if err != nil {
		return Row{}, err
	}
	res, err := s.DB.Exec(ctx, stmts...)
	if err != nil {
		return Row{}, err
	}
	r, ok, err := s.Value(ctx, name)
	if err != nil {
		return Row{}, err
	}
	// No row changed: either an earlier try of this write did it, or someone else wrote.
	if res[0].RowsAffected == 0 && (!ok || r.Version != ifVersion+1 || r.Value != value || r.UpdatedBy != by) {
		return Row{}, conflict(r)
	}
	return r, nil
}

// Delete removes the value of the version the caller read. A value that is not there is success.
func (s *Store) Delete(ctx context.Context, name string, ifVersion int64, events ...queue.Message) error {
	stmts, err := s.held(rq.Stmt{SQL: "DELETE FROM odin_setting WHERE name = ? AND tenant_id = ? AND version = ?",
		Args: []any{name, s.Tenant, ifVersion}}, events, EventHeld)
	if err != nil {
		return err
	}
	res, err := s.DB.Exec(ctx, stmts...)
	if err != nil || res[0].RowsAffected != 0 {
		return err
	}
	r, ok, err := s.Value(ctx, name)
	if err != nil || !ok {
		return err
	}
	return conflict(r)
}

// Write is one value of PutAll. A Value of "" keeps the row as it is and only checks its version.
type Write struct {
	Name, Value string
	IfVersion   int64
}

// ErrChanged says that PutAll wrote nothing, because one of the rows is not at the version the caller read.
var ErrChanged = errors.New("store: a setting was changed since it was read")

// PutAll writes several values in one transaction: all of them, or none. The first statement fails the
// transaction when any row is not at its IfVersion, by writing a row without a value.
func (s *Store) PutAll(ctx context.Context, writes []Write, by string, events ...queue.Message) error {
	now := s.Clock.Now().UnixMilli()
	var marks []string
	args := []any{s.Tenant, s.Tenant}
	for _, w := range writes {
		marks = append(marks, "(?, ?)")
		args = append(args, w.Name, w.IfVersion)
	}
	args = append(args, s.Tenant)
	stmts := []rq.Stmt{{SQL: "INSERT INTO odin_setting (tenant_id, name, value, version, updated_by, updated_at, created_at) " +
		"SELECT ?, 'odin.guard', NULL, 0, ?, 0, 0 WHERE EXISTS (SELECT 1 FROM (VALUES " + strings.Join(marks, ", ") + ") AS w " +
		"LEFT JOIN odin_setting s ON s.name = w.column1 AND s.tenant_id = ? WHERE COALESCE(s.version, 0) <> w.column2)", Args: args}}
	for _, w := range writes {
		if w.Value == "" {
			continue
		}
		stmts = append(stmts, rq.Stmt{SQL: "INSERT INTO odin_setting (tenant_id, name, value, version, updated_by, updated_at, created_at) " +
			"VALUES (?, ?, ?, 1, ?, ?, ?) ON CONFLICT(name) DO UPDATE SET value = excluded.value, version = version + 1, " +
			"updated_by = excluded.updated_by, updated_at = excluded.updated_at WHERE tenant_id = excluded.tenant_id",
			Args: []any{s.Tenant, w.Name, w.Value, by, now, now}})
	}
	last, err := s.held(stmts[len(stmts)-1], events, EventHeld)
	if err != nil {
		return err
	}
	_, err = s.DB.Exec(ctx, append(stmts[:len(stmts)-1], last...)...)
	if !rq.IsConstraint(err) {
		return err
	}
	// An earlier try of this same write may have done it.
	rows, err := s.Values(ctx)
	if err != nil {
		return err
	}
	for _, w := range writes {
		r := rows[w.Name]
		if w.Value != "" && (r.Version != w.IfVersion+1 || r.Value != w.Value || r.UpdatedBy != by) {
			return ErrChanged
		}
		if w.Value == "" && r.Version != w.IfVersion {
			return ErrChanged
		}
	}
	return nil
}
