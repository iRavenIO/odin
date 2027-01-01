package store

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/iRavenIO/odin/pkg/install"
	"github.com/iRavenIO/odin/pkg/product"
	"github.com/iRavenIO/odin/pkg/rq"
	"github.com/iRavenIO/odin/pkg/version"
)

// Installation is the row odin_install. The database holds one, and it is one tenant's.
type Installation struct {
	State, CodeHash, Steps, Version, UpgradingTo string
	CodeUsedAt                                   int64
}

// Mark is something that was done, and when.
type Mark struct {
	At int64 `json:"at"`
}

// Marks reads the column steps.
func (i Installation) Marks() (map[string]Mark, error) {
	out := map[string]Mark{}
	return out, json.Unmarshal([]byte(i.Steps), &out)
}

// Installation is the row, and whether there is one.
func (s *Store) Installation(ctx context.Context) (Installation, bool, error) {
	rows, err := s.DB.Query(ctx, rq.Weak, rq.Stmt{SQL: "SELECT state, COALESCE(setup_code_hash, ''), steps, version, " +
		"upgrading_to, COALESCE(setup_code_used_at, 0) FROM odin_install WHERE tenant_id = ? AND id = 1",
		Args: []any{s.Tenant}})
	if err != nil {
		return Installation{}, false, err
	}
	var i Installation
	if !rows.Next() {
		return i, false, nil
	}
	err = rows.Scan(&i.State, &i.CodeHash, &i.Steps, &i.Version, &i.UpgradingTo, &i.CodeUsedAt)
	return i, err == nil, err
}

// CreateInstallation inserts the row in the state fresh, if the database has none. Who made it is told by the
// hash that the row then holds.
func (s *Store) CreateInstallation(ctx context.Context, codeHash, release string) error {
	now := s.Clock.Now().UnixMilli()
	_, err := s.DB.Exec(ctx, rq.Stmt{SQL: "INSERT INTO odin_install (tenant_id, id, state, setup_code_hash, version, " +
		"created_at, updated_at) VALUES (?, 1, ?, ?, ?, ?, ?) ON CONFLICT(id) DO NOTHING",
		Args: []any{s.Tenant, install.Fresh, codeHash, release, now, now}})
	return err
}

// ReplaceSetupCode gives a fresh installation another code.
func (s *Store) ReplaceSetupCode(ctx context.Context, codeHash string) error {
	_, err := s.DB.Exec(ctx, rq.Stmt{SQL: "UPDATE odin_install SET setup_code_hash = ?, updated_at = ? " +
		"WHERE tenant_id = ? AND id = 1 AND state = ? AND setup_code_used_at IS NULL",
		Args: []any{codeHash, s.Clock.Now().UnixMilli(), s.Tenant, install.Fresh}})
	return err
}

// TakeOwner moves a fresh installation to setup and ends its setup code. In any other state it does nothing.
func (s *Store) TakeOwner(ctx context.Context) error {
	now := s.Clock.Now().UnixMilli()
	_, err := s.DB.Exec(ctx, rq.Stmt{SQL: "UPDATE odin_install SET state = ?, setup_code_hash = NULL, " +
		"setup_code_used_at = ?, updated_at = ? WHERE tenant_id = ? AND id = 1 AND state = ?",
		Args: []any{install.Setup, now, now, s.Tenant, install.Fresh}})
	return err
}

// Mark records that something was done, keeping the first time, or takes that back. It is one statement, so two
// marks at once are both kept.
func (s *Store) Mark(ctx context.Context, name string, done bool) error {
	now := s.Clock.Now().UnixMilli()
	path := "$." + name
	q := rq.Stmt{SQL: "UPDATE odin_install SET steps = json_remove(steps, ?), updated_at = ? " +
		"WHERE tenant_id = ? AND id = 1 AND json_extract(steps, ?) IS NOT NULL", Args: []any{path, now, s.Tenant, path}}
	if done {
		b, err := json.Marshal(Mark{now})
		if err != nil {
			return err
		}
		q = rq.Stmt{SQL: "UPDATE odin_install SET steps = json_set(steps, ?, json(?)), updated_at = ? " +
			"WHERE tenant_id = ? AND id = 1 AND json_extract(steps, ?) IS NULL",
			Args: []any{path, string(b), now, s.Tenant, path}}
	}
	_, err := s.DB.Exec(ctx, q)
	return err
}

// Finish moves setup to installed, only while the column steps and the named settings are still what the caller
// judged; a setting that had no row is given as "". The caller reads the row to learn whether it did.
func (s *Store) Finish(ctx context.Context, steps string, settings map[string]string) error {
	if len(settings) == 0 {
		return errors.New("store: finishing needs the settings it was judged by")
	}
	now := s.Clock.Now().UnixMilli()
	args := []any{install.Installed, now, now, s.Tenant, install.Setup, steps}
	var marks []string
	for name, value := range settings {
		marks = append(marks, "(?, ?)")
		args = append(args, name, value)
	}
	args = append(args, s.Tenant)
	_, err := s.DB.Exec(ctx, rq.Stmt{SQL: "UPDATE odin_install SET state = ?, installed_at = ?, updated_at = ? " +
		"WHERE tenant_id = ? AND id = 1 AND state = ? AND steps = ? AND NOT EXISTS (SELECT 1 FROM (VALUES " +
		strings.Join(marks, ", ") + ") AS w LEFT JOIN odin_setting s ON s.name = w.column1 AND s.tenant_id = ? " +
		"WHERE COALESCE(s.value, '') <> w.column2)", Args: args})
	return err
}

// The marks of an upgrade are kept in the column steps beside those of the installer, so that they last without a
// table of their own, which the release before would not have.

// Upgrade is what the row says about an upgrade beside upgrading_to.
type Upgrade struct {
	// Backup is the last copy of the database that was read back and checked.
	Backup *Backup `json:"upgrade_backup"`
	// Finishing is the release whose finishing work is asked for.
	Finishing *Finishing `json:"upgrade_finishing"`
}

// Backup names a checked copy of the database: its object, what it holds and for which upgrade it was made.
type Backup struct {
	At     int64  `json:"at"`
	From   string `json:"from"`
	To     string `json:"to"`
	Key    string `json:"key"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

// Finishing is the mark that the finishing work of a release is asked for.
type Finishing struct {
	At int64  `json:"at"`
	To string `json:"to"`
}

// Upgrade reads the marks of the upgrade from the row.
func (i Installation) Upgrade() (Upgrade, error) {
	var u Upgrade
	if i.Steps == "" {
		return u, nil
	}
	return u, json.Unmarshal([]byte(i.Steps), &u)
}

// change runs one statement on the row and tells whether it changed it.
func (s *Store) change(ctx context.Context, sql string, args ...any) (bool, error) {
	res, err := s.DB.Exec(ctx, rq.Stmt{SQL: sql, Args: args})
	if err != nil {
		return false, err
	}
	return res[0].RowsAffected == 1, nil
}

// SaveBackup records a checked copy, if the row still has the release the copy was made from and no upgrade runs: the
// copy from before expand is never replaced, also not by a job that was held up.
func (s *Store) SaveBackup(ctx context.Context, b Backup) (bool, error) {
	text, err := json.Marshal(b)
	if err != nil {
		return false, err
	}
	return s.change(ctx, "UPDATE odin_install SET steps = json_set(steps, '$.upgrade_backup', json(?)), updated_at = ? "+
		"WHERE tenant_id = ? AND id = 1 AND version = ? AND upgrading_to = ''",
		string(text), s.Clock.Now().UnixMilli(), s.Tenant, b.From)
}

// BeginUpgrade sets upgrading_to, only for the upgrade whose copy is recorded: one that a patch of the same minor
// release made counts.
func (s *Store) BeginUpgrade(ctx context.Context, from, to string) (bool, error) {
	return s.change(ctx, "UPDATE odin_install SET upgrading_to = ?, updated_at = ? WHERE tenant_id = ? AND id = 1 "+
		"AND version = ? AND upgrading_to IN ('', ?) AND instr(json_extract(steps, '$.upgrade_backup.to'), ?) = 1 "+
		"AND json_extract(steps, '$.upgrade_backup.from') = ?",
		to, s.Clock.Now().UnixMilli(), s.Tenant, from, to, version.Minor(to)+".", from)
}

// TakeOver gives an upgrade that was begun to a later patch of the same release, and takes back what was asked of
// the patch before it.
func (s *Store) TakeOver(ctx context.Context, was, to string) (bool, error) {
	return s.change(ctx, "UPDATE odin_install SET upgrading_to = ?, steps = json_remove(steps, '$.upgrade_finishing'), "+
		"updated_at = ? WHERE tenant_id = ? AND id = 1 AND upgrading_to = ?", to, s.Clock.Now().UnixMilli(), s.Tenant, was)
}

// BeginFinishing asks for the finishing work of the upgrade that runs.
func (s *Store) BeginFinishing(ctx context.Context, to string) (bool, error) {
	now := s.Clock.Now().UnixMilli()
	text, err := json.Marshal(Finishing{At: now, To: to})
	if err != nil {
		return false, err
	}
	return s.change(ctx, "UPDATE odin_install SET steps = json_set(steps, '$.upgrade_finishing', json(?)), updated_at = ? "+
		"WHERE tenant_id = ? AND id = 1 AND upgrading_to = ?", string(text), now, s.Tenant, to)
}

// EndUpgrade makes the new release the installed one, in one statement.
func (s *Store) EndUpgrade(ctx context.Context, to string) (bool, error) {
	return s.change(ctx, "UPDATE odin_install SET version = ?, upgrading_to = '', "+
		"steps = json_remove(steps, '$.upgrade_finishing'), updated_at = ? "+
		"WHERE tenant_id = ? AND id = 1 AND upgrading_to = ?", to, s.Clock.Now().UnixMilli(), s.Tenant, to)
}

// Settle names the release that really runs, only while the row still has the older one and no upgrade runs.
func (s *Store) Settle(ctx context.Context, from, to string) (bool, error) {
	return s.change(ctx, "UPDATE odin_install SET version = ?, updated_at = ? WHERE tenant_id = ? AND id = 1 "+
		"AND version = ? AND upgrading_to = ''", to, s.Clock.Now().UnixMilli(), s.Tenant, from)
}

// Declared returns the products that have declared settings.
func (s *Store) Declared(ctx context.Context) ([]string, error) {
	rows, err := s.DB.Query(ctx, rq.Weak, rq.Stmt{SQL: "SELECT DISTINCT product FROM odin_setting_def WHERE tenant_id = ?",
		Args: []any{s.Tenant}})
	if err != nil {
		return nil, err
	}
	var out []string
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, nil
}

// Applied returns, for each product that an upgrade judges and that has tables, the highest number of its migrations that is recorded.
func (s *Store) Applied(ctx context.Context) (map[string]int, error) {
	out := map[string]int{}
	for _, product := range product.Names(func(p product.Product) bool { return p.Judged }) {
		rows, err := s.DB.Query(ctx, rq.Strong, rq.Stmt{SQL: "SELECT COALESCE(MAX(number), 0) FROM " + product + "_schema_migration"})
		var refused *rq.SQLError
		if errors.As(err, &refused) && strings.Contains(refused.Error(), "no such table") {
			continue
		}
		if err != nil {
			return nil, err
		}
		var n int
		if rows.Next() {
			if err := rows.Scan(&n); err != nil {
				return nil, err
			}
		}
		out[product] = n
	}
	return out, nil
}
