package transaction

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/LumePure/aw-mover/internal/agents"
	"github.com/LumePure/aw-mover/internal/model"
	"github.com/LumePure/aw-mover/internal/pathmap"
	"github.com/LumePure/aw-mover/internal/planner"
	"github.com/LumePure/aw-mover/internal/scanner"
	"github.com/LumePure/aw-mover/internal/sqlitestate"
	"github.com/LumePure/aw-mover/internal/state"
)

func TestApplyVerifyUndoAcrossAllAgents(t *testing.T) {
	root := t.TempDir()
	t.Setenv("AWM_STATE_HOME", filepath.Join(root, "awm-state"))
	source := filepath.Join(root, "source")
	target := filepath.Join(root, "target")
	setupWorkspace(t, source)

	claudeHome := filepath.Join(root, "claude")
	claudeSource, claudeTarget := setupClaude(t, claudeHome, source, target)
	codexHomeA := filepath.Join(root, "codex-a")
	codexHomeB := filepath.Join(root, "codex-b")
	rolloutA, rolloutB, globalState, database := setupCodex(t, codexHomeA, codexHomeB, source)
	kimiHome := filepath.Join(root, "kimi")
	kimiSource, kimiTarget := setupKimi(t, kimiHome, source, target)

	report, err := scanner.Scan(context.Background(), scanner.Options{
		Source: source, Target: target,
		Agents: agents.Options{
			ClaudeHomes: []string{claudeHome},
			CodexHomes:  []string{codexHomeA, codexHomeB},
			KimiHomes:   []string{kimiHome},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if report.HasBlockingFindings() {
		t.Fatalf("unexpected blocking findings: %#v", report.Findings)
	}
	plan, err := planner.Create(report)
	if err != nil {
		t.Fatal(err)
	}
	planPath := filepath.Join(root, "plan.json")
	if err := state.WriteJSONAtomic(planPath, plan); err != nil {
		t.Fatal(err)
	}
	journalPath, journal, err := Apply(context.Background(), planPath, ApplyOptions{SkipProcessCheck: true})
	if err != nil {
		t.Fatalf("apply: %v (journal=%#v)", err, journal)
	}
	if err := Verify(context.Background(), journalPath); err != nil {
		t.Fatal(err)
	}
	assertContains(t, filepath.Join(target, "node_modules", ".bin", "tool.cmd"), target)
	assertContains(t, filepath.Join(target, "node_modules", ".bin", "tool-alias.cmd"), target)
	assertSameFile(t,
		filepath.Join(target, "node_modules", ".bin", "tool.cmd"),
		filepath.Join(target, "node_modules", ".bin", "tool-alias.cmd"),
	)
	if _, err := os.Stat(source); err != nil {
		t.Fatalf("source workspace must remain: %v", err)
	}
	assertExists(t, claudeTarget)
	assertExists(t, claudeSource)
	assertContains(t, rolloutA, target)
	assertContains(t, rolloutB, target)
	assertContains(t, globalState, target)
	rows := []sqlitestate.ThreadRow{{ID: "thread-1", OldCWD: pathmap.AddExtendedPrefix(source), NewCWD: pathmap.AddExtendedPrefix(target)}}
	if err := sqlitestate.VerifyThreadRows(context.Background(), database, rows, false); err != nil {
		t.Fatal(err)
	}
	assertExists(t, kimiTarget)
	assertExists(t, kimiSource)

	undone, err := Undo(context.Background(), journalPath, UndoOptions{SkipProcessCheck: true})
	if err != nil {
		t.Fatal(err)
	}
	if undone.State != "undone" {
		t.Fatalf("journal state=%s", undone.State)
	}
	assertAbsent(t, target)
	assertExists(t, claudeSource)
	assertAbsent(t, claudeTarget)
	assertContains(t, rolloutA, source)
	assertContains(t, rolloutB, source)
	assertContains(t, globalState, source)
	if err := sqlitestate.VerifyThreadRows(context.Background(), database, rows, true); err != nil {
		t.Fatal(err)
	}
	assertExists(t, kimiSource)
	assertAbsent(t, kimiTarget)
}

func TestApplyAcceptsReviewedWorkspaceReferenceAndPreservesSource(t *testing.T) {
	root := t.TempDir()
	t.Setenv("AWM_STATE_HOME", filepath.Join(root, "awm-state"))
	source := filepath.Join(root, "source")
	target := filepath.Join(root, "target")
	if err := os.MkdirAll(source, 0o755); err != nil {
		t.Fatal(err)
	}
	sourceFile := filepath.Join(source, "config.txt")
	if err := os.WriteFile(sourceFile, []byte("workspace="+source+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	report, err := scanner.Scan(context.Background(), scanner.Options{Source: source, Target: target})
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Findings) != 1 || report.Findings[0].Code != "unknown-workspace-reference" {
		t.Fatalf("expected one blocking workspace reference, got %#v", report.Findings)
	}
	if len(report.References) != 1 {
		t.Fatalf("references = %d, want 1", len(report.References))
	}
	plan, err := planner.CreateWithResolutions(report, map[string]model.Classification{
		report.References[0].ID: model.ClassRewrite,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.ReviewedReferences) != 1 {
		t.Fatalf("reviewed references = %d, want 1", len(plan.ReviewedReferences))
	}
	planPath := filepath.Join(root, "plan.json")
	if err := state.WriteJSONAtomic(planPath, plan); err != nil {
		t.Fatal(err)
	}

	journalPath, journal, err := Apply(context.Background(), planPath, ApplyOptions{SkipProcessCheck: true})
	if err != nil {
		t.Fatalf("apply reviewed plan: %v (journal=%#v)", err, journal)
	}
	if err := Verify(context.Background(), journalPath); err != nil {
		t.Fatal(err)
	}
	assertContains(t, sourceFile, source)
	assertContains(t, filepath.Join(target, "config.txt"), target)
	assertExists(t, sourceFile)
}

func TestApplyAcceptsLegacyReviewedWorkspaceOperation(t *testing.T) {
	root := t.TempDir()
	t.Setenv("AWM_STATE_HOME", filepath.Join(root, "awm-state"))
	source := filepath.Join(root, "source")
	target := filepath.Join(root, "target")
	if err := os.MkdirAll(source, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(source, "config.txt"), []byte("workspace="+source+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	report, err := scanner.Scan(context.Background(), scanner.Options{Source: source, Target: target})
	if err != nil {
		t.Fatal(err)
	}
	plan, err := planner.CreateWithResolutions(report, map[string]model.Classification{
		report.References[0].ID: model.ClassRewrite,
	})
	if err != nil {
		t.Fatal(err)
	}
	// This mirrors the frozen execution package plan created before the
	// reviewedReferences field was persisted.
	plan.ReviewedReferences = nil
	planPath := filepath.Join(root, "legacy-plan.json")
	if err := state.WriteJSONAtomic(planPath, plan); err != nil {
		t.Fatal(err)
	}

	journalPath, _, err := Apply(context.Background(), planPath, ApplyOptions{SkipProcessCheck: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := Verify(context.Background(), journalPath); err != nil {
		t.Fatal(err)
	}
	assertContains(t, filepath.Join(target, "config.txt"), target)
}

func setupWorkspace(t *testing.T, source string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(source, "node_modules", ".bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(source, "empty"), 0o755); err != nil {
		t.Fatal(err)
	}
	first := filepath.Join(source, "first.txt")
	if err := os.WriteFile(first, []byte("content"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(first, filepath.Join(source, "second.txt")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(source, "node_modules", ".bin", "tool.cmd"), []byte("run "+source), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(
		filepath.Join(source, "node_modules", ".bin", "tool.cmd"),
		filepath.Join(source, "node_modules", ".bin", "tool-alias.cmd"),
	); err != nil {
		t.Fatal(err)
	}
}

func setupClaude(t *testing.T, home, source, target string) (string, string) {
	t.Helper()
	sessionID := "session-claude"
	sourceBucket := filepath.Join(home, "projects", pathmap.EncodeClaudeBucket(source))
	targetBucket := filepath.Join(home, "projects", pathmap.EncodeClaudeBucket(target))
	if err := os.MkdirAll(filepath.Join(sourceBucket, sessionID), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sourceBucket, sessionID, "tool-result.txt"), []byte("sidecar"), 0o600); err != nil {
		t.Fatal(err)
	}
	data, _ := json.Marshal(map[string]any{"type": "user", "sessionId": sessionID, "cwd": source})
	sourceFile := filepath.Join(sourceBucket, sessionID+".jsonl")
	if err := os.WriteFile(sourceFile, append(data, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	return sourceFile, filepath.Join(targetBucket, sessionID+".jsonl")
}

func setupCodex(t *testing.T, homeA, homeB, source string) (string, string, string, string) {
	t.Helper()
	rolloutA := filepath.Join(homeA, "sessions", "2026", "rollout.jsonl")
	rolloutB := filepath.Join(homeB, "sessions", "2026", "rollout.jsonl")
	if err := os.MkdirAll(filepath.Dir(rolloutA), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(rolloutB), 0o755); err != nil {
		t.Fatal(err)
	}
	line, _ := json.Marshal(map[string]any{"type": "session_meta", "payload": map[string]any{"id": "thread-1", "cwd": source}})
	if err := os.WriteFile(rolloutA, append(line, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(rolloutA, rolloutB); err != nil {
		t.Fatal(err)
	}
	globalState := filepath.Join(homeA, ".codex-global-state.json")
	stateData, _ := json.Marshal(map[string]any{
		"project-order":              []string{source},
		"active-workspace-roots":     []string{source},
		"thread-project-assignments": map[string]any{"thread-1": map[string]any{"cwd": source}},
	})
	if err := os.WriteFile(globalState, stateData, 0o600); err != nil {
		t.Fatal(err)
	}
	database := filepath.Join(homeA, "state_5.sqlite")
	u := &url.URL{Scheme: "file", Opaque: filepath.ToSlash(database)}
	db, err := sql.Open("sqlite3", u.String())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TABLE threads (id TEXT PRIMARY KEY, cwd TEXT)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO threads (id, cwd) VALUES (?, ?)`, "thread-1", pathmap.AddExtendedPrefix(source)); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	return rolloutA, rolloutB, globalState, database
}

func setupKimi(t *testing.T, home, source, target string) (string, string) {
	t.Helper()
	oldID := pathmap.EncodeKimiLegacyWorkspace(source)
	newID := pathmap.EncodeKimiLegacyWorkspace(target)
	sourceDir := filepath.Join(home, "sessions", oldID, "session-kimi")
	targetDir := filepath.Join(home, "sessions", newID, "session-kimi")
	if err := os.MkdirAll(sourceDir, 0o755); err != nil {
		t.Fatal(err)
	}
	registry, _ := json.Marshal(map[string]any{"work_dirs": []any{map[string]any{"path": source, "kaos": "local"}}})
	if err := os.WriteFile(filepath.Join(home, "kimi.json"), registry, 0o600); err != nil {
		t.Fatal(err)
	}
	stateData, _ := json.Marshal(map[string]any{"additional_dirs": []string{filepath.Join(source, "extra")}})
	if err := os.WriteFile(filepath.Join(sourceDir, "state.json"), stateData, 0o600); err != nil {
		t.Fatal(err)
	}
	return sourceDir, targetDir
}

func assertExists(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("expected %s to exist: %v", path, err)
	}
}

func assertAbsent(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("expected %s to be absent, err=%v", path, err)
	}
}

func assertContains(t *testing.T, path, value string) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	escaped := strings.ReplaceAll(value, `\`, `\\`)
	if !strings.Contains(string(data), value) && !strings.Contains(string(data), escaped) {
		t.Fatalf("%s does not contain %q: %s", path, value, data)
	}
}

func assertSameFile(t *testing.T, first, second string) {
	t.Helper()
	firstInfo, err := os.Stat(first)
	if err != nil {
		t.Fatal(err)
	}
	secondInfo, err := os.Stat(second)
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(firstInfo, secondInfo) {
		t.Fatalf("expected hardlink identity to be preserved: %s != %s", first, second)
	}
}
