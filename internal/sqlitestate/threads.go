package sqlitestate

import (
	"context"
	"database/sql"
	"fmt"
	"net/url"
	"path/filepath"

	"github.com/Q561608501/aw-mover/internal/pathmap"

	_ "github.com/ncruces/go-sqlite3/driver"
)

type ThreadRow struct {
	ID     string
	OldCWD string
	NewCWD string
}

func FindThreadRows(ctx context.Context, path, source, target string) ([]ThreadRow, error) {
	db, err := open(path, true)
	if err != nil {
		return nil, err
	}
	defer db.Close()

	rows, err := db.QueryContext(ctx, `SELECT id, cwd FROM threads WHERE cwd IS NOT NULL`)
	if err != nil {
		return nil, fmt.Errorf("query Codex threads in %s: %w", path, err)
	}
	defer rows.Close()
	var result []ThreadRow
	for rows.Next() {
		var id, cwd string
		if err := rows.Scan(&id, &cwd); err != nil {
			return nil, err
		}
		if replacement, changed := pathmap.RewritePrefix(cwd, source, target); changed {
			result = append(result, ThreadRow{ID: id, OldCWD: cwd, NewCWD: replacement})
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return result, nil
}

func UpdateThreadRows(ctx context.Context, path string, rows []ThreadRow) error {
	db, err := open(path, false)
	if err != nil {
		return err
	}
	defer db.Close()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, row := range rows {
		result, err := tx.ExecContext(ctx, `UPDATE threads SET cwd = ? WHERE id = ? AND cwd = ?`, row.NewCWD, row.ID, row.OldCWD)
		if err != nil {
			return err
		}
		changed, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if changed != 1 {
			return fmt.Errorf("Codex thread %s changed since scan", row.ID)
		}
	}
	return tx.Commit()
}

func VerifyThreadRows(ctx context.Context, path string, expected []ThreadRow, reverted bool) error {
	db, err := open(path, true)
	if err != nil {
		return err
	}
	defer db.Close()
	for _, row := range expected {
		want := row.NewCWD
		if reverted {
			want = row.OldCWD
		}
		var cwd string
		if err := db.QueryRowContext(ctx, `SELECT cwd FROM threads WHERE id = ?`, row.ID).Scan(&cwd); err != nil {
			return err
		}
		if pathmap.CompareKey(cwd) != pathmap.CompareKey(want) {
			return fmt.Errorf("Codex thread %s cwd is %q, want %q", row.ID, cwd, want)
		}
	}
	return nil
}

func open(path string, readOnly bool) (*sql.DB, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	u := &url.URL{Scheme: "file", Opaque: filepath.ToSlash(abs)}
	if readOnly {
		query := u.Query()
		query.Set("mode", "ro")
		u.RawQuery = query.Encode()
	}
	db, err := sql.Open("sqlite3", u.String())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if err := db.Ping(); err != nil {
		db.Close()
		return nil, fmt.Errorf("open SQLite %s: %w", path, err)
	}
	return db, nil
}
