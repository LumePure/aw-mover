package kimi

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/LumePure/aw-mover/internal/operations"
	"github.com/LumePure/aw-mover/internal/pathmap"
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

func TestScanV2UsesWorkspaceIDFromSessionIndex(t *testing.T) {
	root := t.TempDir()
	home := filepath.Join(root, ".kimi-code")
	source := filepath.Join(root, "source")
	target := filepath.Join(root, "target")
	canonicalID := pathmap.EncodeKimiWorkspace(source)
	indexedID := "wd_source_previous-format"
	sessionID := "session-indexed"
	sessionDir := filepath.Join(home, "sessions", indexedID, sessionID)
	if err := os.MkdirAll(sessionDir, 0o755); err != nil {
		t.Fatal(err)
	}
	registry, _ := json.Marshal(map[string]any{
		"version": 1,
		"workspaces": map[string]any{
			canonicalID: map[string]any{"root": source, "name": "source"},
		},
		"deleted_workspace_ids": []string{},
	})
	if err := os.WriteFile(filepath.Join(home, "workspaces.json"), registry, 0o600); err != nil {
		t.Fatal(err)
	}
	index, _ := json.Marshal(indexLine{SessionID: sessionID, SessionDir: sessionDir, WorkDir: source})
	if err := os.WriteFile(filepath.Join(home, "session_index.jsonl"), append(index, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}

	result, err := Scan(home, source, target)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Assets) != 2 || len(result.Candidates) != 2 {
		t.Fatalf("assets=%d candidates=%d findings=%#v", len(result.Assets), len(result.Candidates), result.Findings)
	}
	var params operations.KimiSessionParams
	for _, candidate := range result.Candidates {
		if candidate.Kind == "kimi-session-relocate" {
			if err := json.Unmarshal(candidate.Params, &params); err != nil {
				t.Fatal(err)
			}
		}
	}
	if params.OldWorkspaceID != indexedID || params.SessionID != sessionID {
		t.Fatalf("session params=%#v", params)
	}
}

func TestInspectStateIgnoresPromptHistoryFields(t *testing.T) {
	source := `C:\work\old`
	target := `E:\work\new`
	data := []byte(`{"cwd":"C:\\work\\old\\project","title":"C:\\work\\old\\project帮我看看","lastPrompt":"C:\\work\\old\\project继续","agents":{"agent-1":{"swarmItem":"C:\\work\\old\\project（历史提示）"}}}`)
	inspected, err := inspectState(data, source, target, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(inspected.Matches) != 1 || len(inspected.Unknown) != 0 {
		t.Fatalf("matches=%d unknown=%d", len(inspected.Matches), len(inspected.Unknown))
	}
}
