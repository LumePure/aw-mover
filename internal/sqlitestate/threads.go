package sqlitestate

import (
	"context"
	"database/sql"
	"fmt"
	"net/url"
	"path/filepath"
	"sort"
	"strings"

	"github.com/LumePure/aw-mover/internal/pathmap"

	_ "github.com/ncruces/go-sqlite3/driver"
)

type ThreadRow struct {
	ID     string
	OldCWD string
	NewCWD string
}

// ImportedThread contains the fields needed to make a restored rollout visible
// in Codex's thread index. Optional fields are used only when the target schema
// exposes them; existing rows keep all fields that are not part of this value.
type ImportedThread struct {
	ID            string
	RolloutPath   string
	CWD           string
	UpdatedAt     int64
	Title         string
	ModelProvider string
	Source        string
}

// UpsertImportedThread updates an existing thread or inserts a compatible row.
// Codex has added columns over time, so the statement is assembled from the
// actual threads schema instead of assuming one fixed database version.
func UpsertImportedThread(ctx context.Context, path string, item ImportedThread) error {
	if item.ID == "" || item.RolloutPath == "" || item.CWD == "" {
		return fmt.Errorf("imported Codex thread is missing id, rollout path, or cwd")
	}
	db, err := open(path, false)
	if err != nil {
		return err
	}
	defer db.Close()

	columns, err := threadColumns(ctx, db)
	if err != nil {
		return err
	}
	values := map[string]any{
		"id":           item.ID,
		"rollout_path": item.RolloutPath,
		"cwd":          item.CWD,
	}
	if item.UpdatedAt != 0 {
		values["updated_at"] = item.UpdatedAt
	}
	if item.Title != "" {
		values["title"] = item.Title
	}
	if item.ModelProvider != "" {
		values["model_provider"] = item.ModelProvider
	}
	if item.Source != "" {
		values["source"] = item.Source
	}
	if _, ok := columns["updated_at"]; !ok {
		return fmt.Errorf("Codex threads table has no updated_at column")
	}

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	updated, err := updateImportedThread(ctx, tx, columns, values, item.ID)
	if err != nil {
		return err
	}
	if updated == 0 {
		if err := insertImportedThread(ctx, tx, columns, values); err != nil {
			return err
		}
	}
	return tx.Commit()
}

type threadColumn struct {
	NotNull  bool
	HasValue bool
	Default  sql.NullString
}

func threadColumns(ctx context.Context, db *sql.DB) (map[string]threadColumn, error) {
	rows, err := db.QueryContext(ctx, `PRAGMA table_info(threads)`)
	if err != nil {
		return nil, fmt.Errorf("inspect Codex threads schema: %w", err)
	}
	defer rows.Close()
	result := map[string]threadColumn{}
	for rows.Next() {
		var cid, notNull, pk int
		var name, typeName string
		var defaultValue sql.NullString
		if err := rows.Scan(&cid, &name, &typeName, &notNull, &defaultValue, &pk); err != nil {
			return nil, err
		}
		result[name] = threadColumn{NotNull: notNull != 0, Default: defaultValue}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(result) == 0 {
		return nil, fmt.Errorf("Codex threads table is missing or has no columns")
	}
	return result, nil
}

func updateImportedThread(ctx context.Context, tx *sql.Tx, columns map[string]threadColumn, values map[string]any, id string) (int64, error) {
	keys := make([]string, 0, len(values))
	for key := range values {
		if key != "id" {
			if _, ok := columns[key]; ok {
				keys = append(keys, key)
			}
		}
	}
	sort.Strings(keys)
	if len(keys) == 0 {
		return 0, fmt.Errorf("Codex threads table has no importable columns")
	}
	sets := make([]string, 0, len(keys))
	args := make([]any, 0, len(keys)+1)
	for _, key := range keys {
		sets = append(sets, quoteIdentifier(key)+" = ?")
		args = append(args, values[key])
	}
	args = append(args, id)
	result, err := tx.ExecContext(ctx, `UPDATE threads SET `+strings.Join(sets, ", ")+` WHERE id = ?`, args...)
	if err != nil {
		return 0, fmt.Errorf("update Codex imported thread %s: %w", id, err)
	}
	return result.RowsAffected()
}

func insertImportedThread(ctx context.Context, tx *sql.Tx, columns map[string]threadColumn, values map[string]any) error {
	keys := make([]string, 0, len(values))
	for key := range values {
		if _, ok := columns[key]; ok {
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)
	for name, column := range columns {
		if !column.NotNull || column.Default.Valid {
			continue
		}
		value, ok := values[name]
		if !ok || !usableValue(value) {
			return fmt.Errorf("cannot insert Codex thread: required column %s has no known value", name)
		}
	}
	if len(keys) == 0 {
		return fmt.Errorf("Codex threads table has no importable columns")
	}
	quoted := make([]string, 0, len(keys))
	placeholders := make([]string, len(keys))
	args := make([]any, 0, len(keys))
	for index, key := range keys {
		quoted = append(quoted, quoteIdentifier(key))
		placeholders[index] = "?"
		args = append(args, values[key])
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO threads (`+strings.Join(quoted, ", ")+`) VALUES (`+strings.Join(placeholders, ", ")+`)`, args...); err != nil {
		return fmt.Errorf("insert Codex imported thread %s: %w", values["id"], err)
	}
	return nil
}

func usableValue(value any) bool {
	switch typed := value.(type) {
	case string:
		return typed != ""
	case int64:
		return typed != 0
	case int:
		return typed != 0
	default:
		return value != nil
	}
}

func quoteIdentifier(value string) string {
	return `"` + strings.ReplaceAll(value, `"`, `""`) + `"`
}

func FindThreadRows(ctx context.Context, path, source, target string) ([]ThreadRow, error) {
	return FindThreadRowsExcept(ctx, path, source, target, nil)
}

func FindThreadRowsExcept(ctx context.Context, path, source, target string, excluded []string) ([]ThreadRow, error) {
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
		if replacement, changed := pathmap.RewritePrefixExcept(cwd, source, target, excluded); changed {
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
