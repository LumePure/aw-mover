package kimi

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Q561608501/aw-mover/internal/operations"
	"github.com/Q561608501/aw-mover/internal/pathmap"
)

func TestScanLegacyKimiWorkspace(t *testing.T) {
	root := t.TempDir()
	home := filepath.Join(root, ".kimi")
	source := filepath.Join(root, "source")
	target := filepath.Join(root, "target")
	oldID := pathmap.EncodeKimiLegacyWorkspace(source)
	session := filepath.Join(home, "sessions", oldID, "session-1")
	if err := os.MkdirAll(session, 0o755); err != nil {
		t.Fatal(err)
	}
	registry, _ := json.Marshal(map[string]any{"work_dirs": []any{map[string]any{"path": source, "kaos": "local"}}})
	if err := os.WriteFile(filepath.Join(home, "kimi.json"), registry, 0o600); err != nil {
		t.Fatal(err)
	}
	state, _ := json.Marshal(map[string]any{"additional_dirs": []string{filepath.Join(source, "extra")}})
	if err := os.WriteFile(filepath.Join(session, "state.json"), state, 0o600); err != nil {
		t.Fatal(err)
	}

	result, err := Scan(home, source, target)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Candidates) != 2 || len(result.References) != 1 {
		t.Fatalf("candidates=%d refs=%d findings=%#v", len(result.Candidates), len(result.References), result.Findings)
	}
}

func TestRewriteV2RegistryAndAppendIndex(t *testing.T) {
	oldRoot := `C:\work\old`
	newRoot := `E:\work\new`
	oldID := pathmap.EncodeKimiWorkspace(oldRoot)
	newID := pathmap.EncodeKimiWorkspace(newRoot)
	data, _ := json.Marshal(map[string]any{
		"version":               1,
		"workspaces":            map[string]any{oldID: map[string]any{"root": oldRoot, "name": "old", "created_at": "2026-01-01T00:00:00Z", "last_opened_at": "2026-01-01T00:00:00Z"}},
		"deleted_workspace_ids": []string{},
	})
	mapping := operations.KimiWorkspaceMapping{OldRoot: oldRoot, NewRoot: newRoot, OldWorkspaceIDs: []string{oldID}, NewWorkspaceID: newID}
	rewritten, count, err := RewriteV2Registry(data, []operations.KimiWorkspaceMapping{mapping}, time.Unix(0, 0))
	if err != nil {
		t.Fatal(err)
	}
	if count != 2 || !json.Valid(rewritten) {
		t.Fatalf("count=%d data=%s", count, rewritten)
	}
	index, appended, err := AppendIndex(nil, []operations.KimiIndexRecord{{SessionID: "s", SessionDir: `E:\home\s`, WorkDir: newRoot}})
	if err != nil || appended != 1 || len(parseIndex(index)) != 1 {
		t.Fatalf("append=%d err=%v data=%s", appended, err, index)
	}
}
