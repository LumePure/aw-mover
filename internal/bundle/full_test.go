package bundle

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	_ "github.com/ncruces/go-sqlite3/driver"

	"github.com/LumePure/aw-mover/internal/agents"
	"github.com/LumePure/aw-mover/internal/pathmap"
)

func TestFullExportImportRewritesClaudeCodexAndKimi(t *testing.T) {
	root := t.TempDir()
	oldWorkspace := filepath.Join(root, "old-workspace")
	newWorkspace := filepath.Join(root, "new-workspace")
	claudeHome := filepath.Join(root, "claude")
	codexHome := filepath.Join(root, "codex")
	kimiHome := filepath.Join(root, "kimi-code")
	restoredClaude := filepath.Join(root, "restored-claude")
	restoredCodex := filepath.Join(root, "restored-codex")
	restoredKimi := filepath.Join(root, "restored-kimi-code")
	if err := os.MkdirAll(oldWorkspace, 0o755); err != nil {
		t.Fatal(err)
	}

	claudeBucket := filepath.Join(claudeHome, "projects", pathmap.EncodeClaudeBucket(oldWorkspace))
	claudeSession := filepath.Join(claudeBucket, "claude-session.jsonl")
	if err := os.MkdirAll(filepath.Join(claudeBucket, "claude-session"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(claudeSession, []byte(`{"cwd":"`+jsonEscape(oldWorkspace)+`"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	rollout := filepath.Join(codexHome, "sessions", "2026", "rollout.jsonl")
	if err := os.MkdirAll(filepath.Dir(rollout), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(rollout, []byte(`{"type":"session_meta","payload":{"id":"codex-session","cwd":"`+jsonEscape(oldWorkspace)+`"}}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := createThreadsDatabase(filepath.Join(codexHome, "state_5.sqlite"), oldWorkspace); err != nil {
		t.Fatal(err)
	}

	kimiID := pathmap.EncodeKimiWorkspace(oldWorkspace)
	kimiSession := filepath.Join(kimiHome, "sessions", kimiID, "kimi-session")
	if err := os.MkdirAll(kimiSession, 0o755); err != nil {
		t.Fatal(err)
	}
	registry, _ := json.Marshal(map[string]any{"version": 1, "workspaces": map[string]any{kimiID: map[string]any{"root": oldWorkspace}}, "deleted_workspace_ids": []any{}})
	if err := os.WriteFile(filepath.Join(kimiHome, "workspaces.json"), registry, 0o600); err != nil {
		t.Fatal(err)
	}
	state, _ := json.Marshal(map[string]any{"cwd": oldWorkspace})
	if err := os.WriteFile(filepath.Join(kimiSession, "state.json"), state, 0o600); err != nil {
		t.Fatal(err)
	}

	agentsOptions := agents.Options{
		ClaudeHomes: []string{claudeHome}, CodexHomes: []string{codexHome}, KimiHomes: []string{kimiHome},
	}
	bundlePath := filepath.Join(root, "full.zip")
	mapping := []PathMapping{{Source: oldWorkspace, Target: newWorkspace}}
	exported, err := ExportFull(context.Background(), FullExportOptions{Output: bundlePath, Agents: agentsOptions, Mappings: mapping, SkipProcessCheck: true})
	if err != nil {
		t.Fatal(err)
	}
	if exported.Entries < 5 || exported.Files == 0 {
		t.Fatalf("unexpected export report: %#v", exported)
	}

	restored, err := ImportFull(context.Background(), FullImportOptions{
		Bundle:   bundlePath,
		Agents:   agents.Options{ClaudeHomes: []string{restoredClaude}, CodexHomes: []string{restoredCodex}, KimiHomes: []string{restoredKimi}},
		Mappings: mapping, Mode: ConflictOverwrite, SkipProcessCheck: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !restored.Verified || restored.Imported == 0 {
		t.Fatalf("unexpected import report: %#v", restored)
	}

	restoredClaudeSession := filepath.Join(restoredClaude, "projects", pathmap.EncodeClaudeBucket(newWorkspace), "claude-session.jsonl")
	assertContains(t, restoredClaudeSession, newWorkspace)
	restoredCodexRollout := filepath.Join(restoredCodex, "sessions", "2026", "rollout.jsonl")
	assertContains(t, restoredCodexRollout, newWorkspace)
	assertThreadCWD(t, filepath.Join(restoredCodex, "state_5.sqlite"), newWorkspace)
	restoredKimiSession := filepath.Join(restoredKimi, "sessions", pathmap.EncodeKimiWorkspace(newWorkspace), "kimi-session", "state.json")
	assertContains(t, restoredKimiSession, newWorkspace)
	assertContains(t, filepath.Join(restoredKimi, "workspaces.json"), newWorkspace)
}

func createThreadsDatabase(path, cwd string) error {
	u := &url.URL{Scheme: "file", Opaque: filepath.ToSlash(path)}
	db, err := sql.Open("sqlite3", u.String())
	if err != nil {
		return err
	}
	defer db.Close()
	if _, err := db.Exec(`CREATE TABLE threads (id TEXT PRIMARY KEY, cwd TEXT)`); err != nil {
		return err
	}
	if _, err := db.Exec(`INSERT INTO threads VALUES ('codex-session', ?)`, cwd); err != nil {
		return err
	}
	return db.Close()
}

func assertContains(t *testing.T, path, value string) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	if !strings.Contains(text, value) && !strings.Contains(text, strings.ReplaceAll(value, `\`, `\\`)) {
		t.Fatalf("%s does not contain %q: %s", path, value, data)
	}
}

func assertThreadCWD(t *testing.T, path, expected string) {
	t.Helper()
	u := &url.URL{Scheme: "file", Opaque: filepath.ToSlash(path), RawQuery: "mode=ro"}
	db, err := sql.Open("sqlite3", u.String())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var cwd string
	if err := db.QueryRow(`SELECT cwd FROM threads WHERE id = 'codex-session'`).Scan(&cwd); err != nil {
		t.Fatal(err)
	}
	if pathmap.CompareKey(cwd) != pathmap.CompareKey(expected) {
		t.Fatalf("cwd=%q expected=%q", cwd, expected)
	}
}

func jsonEscape(value string) string {
	data, _ := json.Marshal(value)
	return strings.Trim(string(data), `"`)
}
