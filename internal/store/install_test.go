package store_test

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	_ "github.com/ncruces/go-sqlite3/driver"
	"github.com/stretchr/testify/require"

	"github.com/iRavenIO/odin"
	"github.com/iRavenIO/odin/internal/store"
	"github.com/iRavenIO/odin/pkg/migrate"
	"github.com/iRavenIO/odin/pkg/rq"
	"github.com/iRavenIO/odin/pkg/testkit"
)

// database is a real database of SQLite behind the two requests of rqlite that the store sends, so that each
// statement's conditions are judged by SQLite itself and nothing is shared with another test.
func database(t *testing.T) *rq.DB {
	t.Helper()
	out, err := rq.Open(serve(t))
	require.NoError(t, err)
	return out
}

func serve(t *testing.T) string {
	t.Helper()
	db, err := sql.Open("sqlite3", filepath.Join(t.TempDir(), "d.sqlite"))
	require.NoError(t, err)
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = db.Close() })
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var stmts [][]any
		dec := json.NewDecoder(r.Body)
		dec.UseNumber()
		if err := dec.Decode(&stmts); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		var results []any
		tx, err := db.BeginTx(r.Context(), nil)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		defer func() { _ = tx.Rollback() }()
		failed := false
		for _, s := range stmts {
			args := s[1:]
			for i, a := range args {
				switch a := a.(type) {
				case json.Number:
					args[i], _ = a.Int64()
				case []any: // the bytes of a blob
					b := make([]byte, len(a))
					for j, n := range a {
						n, _ := n.(json.Number).Int64()
						b[j] = byte(n)
					}
					args[i] = b
				}
			}
			if strings.Contains(r.URL.Path, "query") {
				results = append(results, query(r, tx, s[0].(string), args))
				continue
			}
			res, err := tx.ExecContext(r.Context(), s[0].(string), args...)
			if err != nil {
				results, failed = append(results, map[string]any{"error": err.Error()}), true
				break
			}
			n, _ := res.RowsAffected()
			results = append(results, map[string]any{"rows_affected": n})
		}
		if !failed && tx.Commit() != nil {
			http.Error(w, "commit", http.StatusInternalServerError)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"results": results})
	}))
	t.Cleanup(s.Close)
	return s.URL
}

func query(r *http.Request, db *sql.Tx, text string, args []any) any {
	rows, err := db.QueryContext(r.Context(), text, args...)
	if err != nil {
		return map[string]any{"error": err.Error()}
	}
	defer func() { _ = rows.Close() }()
	columns, _ := rows.Columns()
	values := [][]any{}
	for rows.Next() {
		row := make([]any, len(columns))
		at := make([]any, len(columns))
		for i := range row {
			at[i] = &row[i]
		}
		if err := rows.Scan(at...); err != nil {
			return map[string]any{"error": err.Error()}
		}
		values = append(values, row)
	}
	return map[string]any{"columns": columns, "types": make([]string, len(columns)), "values": values}
}

// The conditions that keep two jobs apart: each statement changes nothing where the row is not as its step saw it.
func TestUpgradeStatements_ChangeNothingOutOfTurn(t *testing.T) {
	ctx := t.Context()
	db := database(t)
	files, err := migrate.RQLite(ctx, db, "odin", odin.Migrations)
	require.NoError(t, err)
	s := &store.Store{DB: db, Tenant: "tnt_1", Clock: testkit.Clock(time.Unix(1_800_000_000, 0))}
	require.NoError(t, s.CreateInstallation(ctx, "hash", "0.3.1"))

	row := func() (string, string) {
		i, ok, err := s.Installation(ctx)
		require.NoError(t, err)
		require.True(t, ok)
		return i.Version, i.UpgradingTo
	}
	did := func(want bool) func(bool, error) {
		return func(got bool, err error) {
			t.Helper()
			require.NoError(t, err)
			require.Equal(t, want, got)
		}
	}

	applied, err := s.Applied(ctx)
	require.NoError(t, err)
	require.Equal(t, map[string]int{"odin": len(files)}, applied, "a product without tables is left out")

	did(false)(s.Settle(ctx, "0.3.0", "0.4.0"))
	did(true)(s.Settle(ctx, "0.3.1", "0.4.0"))
	did(false)(s.Settle(ctx, "0.3.1", "0.4.0"))

	copy1 := store.Backup{From: "0.4.0", To: "0.5.0", Key: "backup/first"}
	did(false)(s.BeginUpgrade(ctx, "0.4.0", "0.5.0")) // no backup recorded
	did(false)(s.SaveBackup(ctx, store.Backup{From: "0.3.1", To: "0.5.0"}))
	did(true)(s.SaveBackup(ctx, copy1))
	did(false)(s.BeginUpgrade(ctx, "0.4.0", "0.6.0")) // the copy is of another upgrade
	did(false)(s.BeginUpgrade(ctx, "0.3.1", "0.5.0"))
	did(false)(s.BeginFinishing(ctx, "0.5.0"))
	did(false)(s.EndUpgrade(ctx, "0.5.0"))
	// A later patch of the same release accepts the copy that 0.5.0 made.
	did(true)(s.BeginUpgrade(ctx, "0.4.0", "0.5.1"))
	did(true)(s.TakeOver(ctx, "0.5.1", "0.5.0"))
	did(true)(s.BeginUpgrade(ctx, "0.4.0", "0.5.0"))

	// Once an upgrade runs, the copy from before it is never replaced, also not by a job that was held up.
	did(false)(s.SaveBackup(ctx, store.Backup{From: "0.4.0", To: "0.5.0", Key: "backup/second"}))
	did(false)(s.Settle(ctx, "0.4.0", "0.4.0"))
	did(false)(s.TakeOver(ctx, "0.5.2", "0.5.3"))
	did(true)(s.BeginFinishing(ctx, "0.5.0"))
	did(true)(s.TakeOver(ctx, "0.5.0", "0.5.1"))
	did(false)(s.TakeOver(ctx, "0.5.0", "0.5.1"))
	i, _, err := s.Installation(ctx)
	require.NoError(t, err)
	marks, err := i.Upgrade()
	require.NoError(t, err)
	require.Nil(t, marks.Finishing)
	require.Equal(t, "backup/first", marks.Backup.Key)

	did(false)(s.BeginFinishing(ctx, "0.5.0"))
	did(false)(s.EndUpgrade(ctx, "0.5.0"))
	did(true)(s.EndUpgrade(ctx, "0.5.1"))
	did(false)(s.EndUpgrade(ctx, "0.5.1"))
	version, to := row()
	require.Equal(t, []string{"0.5.1", ""}, []string{version, to})
}
