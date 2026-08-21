package sqlitestate

import (
	"context"
	"database/sql"
	"net/url"
	"path/filepath"
	"testing"
)

func TestFindUpdateAndVerifyThreadRows(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.sqlite")
	u := &url.URL{Scheme: "file", Opaque: filepath.ToSlash(path)}
	db, err := sql.Open("sqlite3", u.String())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TABLE threads (id TEXT PRIMARY KEY, cwd TEXT); INSERT INTO threads VALUES ('one', 'C:\work\old\pkg')`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	rows, err := FindThreadRows(ctx, path, `C:\work\old`, `E:\work\new`)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].NewCWD != `E:\work\new\pkg` {
		t.Fatalf("unexpected rows: %#v", rows)
	}
	if err := UpdateThreadRows(ctx, path, rows); err != nil {
		t.Fatal(err)
	}
	if err := VerifyThreadRows(ctx, path, rows, false); err != nil {
		t.Fatal(err)
	}
}

func TestFindThreadRowsExceptSkipsExcludedRoots(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.sqlite")
	u := &url.URL{Scheme: "file", Opaque: filepath.ToSlash(path)}
	db, err := sql.Open("sqlite3", u.String())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TABLE threads (id TEXT PRIMARY KEY, cwd TEXT);
INSERT INTO threads VALUES ('included', 'C:\work\old\src');
INSERT INTO threads VALUES ('excluded', 'C:\work\old\build\src')`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	rows, err := FindThreadRowsExcept(context.Background(), path, `C:\work\old`, `E:\work\new`, []string{`C:\work\old\build`})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].ID != "included" || rows[0].NewCWD != `E:\work\new\src` {
		t.Fatalf("unexpected rows: %#v", rows)
	}
}
