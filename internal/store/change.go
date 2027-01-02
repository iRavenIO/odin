package store

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/iRavenIO/odin/pkg/queue"
	"github.com/iRavenIO/odin/pkg/rq"
)

// SettingChanged is the subject of the event of a changed setting. Its data has the members name and version.
const SettingChanged = "odin.odin.setting.changed"

// ChangesKept is how long a change of a setting can be read.
const ChangesKept = 90 * 24 * time.Hour

// Change is a change of a setting. Number only rises.
type Change struct {
	Number, Version int64
	Message         queue.Message
}

// kept is the statement that keeps the change a message tells of, and false for a message of something else. Like the
// message it is kept only if the statement before it changed a row.
func (s *Store) kept(m queue.Message, text string, now time.Time) (rq.Stmt, bool, error) {
	if "odin."+m.Type != SettingChanged {
		return rq.Stmt{}, false, nil
	}
	var of struct {
		Name    string `json:"name"`
		Version int64  `json:"version"`
	}
	if err := json.Unmarshal(m.Data, &of); err != nil || of.Name == "" {
		return rq.Stmt{}, false, errors.New("store: the event of a setting does not name it")
	}
	return rq.Stmt{SQL: "INSERT INTO odin_setting_change (id, tenant_id, name, version, message, created_at) " +
		"SELECT ?, ?, ?, ?, ?, ? WHERE changes() > 0 ON CONFLICT(id) DO NOTHING",
		Args: []any{m.ID, s.Tenant, of.Name, of.Version, text, now.UnixMilli()}}, true, nil
}

// dropChanges removes the changes that are too old.
func (s *Store) dropChanges(now time.Time) rq.Stmt {
	return rq.Stmt{SQL: "DELETE FROM odin_setting_change WHERE tenant_id = ? AND created_at < ?",
		Args: []any{s.Tenant, now.Add(-ChangesKept).UnixMilli()}}
}

// Changes are the changes of a setting after a number, oldest first, at most most of them.
func (s *Store) Changes(ctx context.Context, name string, after int64, most int) ([]Change, error) {
	rows, err := s.DB.Query(ctx, rq.Weak, rq.Stmt{SQL: "SELECT seq, version, message FROM odin_setting_change " +
		"WHERE tenant_id = ? AND name = ? AND seq > ? ORDER BY seq LIMIT ?", Args: []any{s.Tenant, name, after, int64(most)}})
	if err != nil {
		return nil, err
	}
	var out []Change
	for rows.Next() {
		var (
			c    Change
			text string
		)
		if err := rows.Scan(&c.Number, &c.Version, &text); err != nil {
			return nil, err
		}
		if json.Unmarshal([]byte(text), &c.Message) != nil {
			return nil, errors.New("store: a change of a setting cannot be read")
		}
		out = append(out, c)
	}
	return out, nil
}

// ChangeOf is the number of the last change that gave a setting a version, and 0 when none is kept.
func (s *Store) ChangeOf(ctx context.Context, name string, version int64) (int64, error) {
	var n int64
	err := s.DB.QueryOne(ctx, rq.Weak, rq.Stmt{SQL: "SELECT COALESCE(MAX(seq), 0) FROM odin_setting_change WHERE tenant_id = ? AND name = ? AND version = ?",
		Args: []any{s.Tenant, name, version}}, &n)
	return n, err
}

// FirstChange is the lowest number that is still kept, of any setting, or the next one when none is.
func (s *Store) FirstChange(ctx context.Context) (int64, error) {
	var n int64
	err := s.DB.QueryOne(ctx, rq.Weak, rq.Stmt{SQL: strings.Join([]string{"SELECT COALESCE((SELECT MIN(seq) FROM odin_setting_change)",
		"(SELECT seq + 1 FROM sqlite_sequence WHERE name = 'odin_setting_change')", "1)"}, ", ")}, &n)
	return n, err
}
