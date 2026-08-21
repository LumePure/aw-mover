package codex

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/LumePure/aw-mover/internal/operations"
)

func TestScanGroupsHardlinkedRolloutsAndRewritesAllMetadata(t *testing.T) {
	root := t.TempDir()
	homeA := filepath.Join(root, "a")
	homeB := filepath.Join(root, "b")
	source := filepath.Join(root, "source")
	target := filepath.Join(root, "target")
	pathA := filepath.Join(homeA, "sessions", "2026", "rollout.jsonl")
	pathB := filepath.Join(homeB, "sessions", "2026", "rollout.jsonl")
	if err := os.MkdirAll(filepath.Dir(pathA), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(pathB), 0o755); err != nil {
		t.Fatal(err)
	}
	data := []byte("{\"type\":\"session_meta\",\"payload\":{\"id\":\"parent\",\"cwd\":" + quote(source) + "}}\n" +
		"{\"type\":\"session_meta\",\"payload\":{\"id\":\"child\",\"cwd\":" + quote(filepath.Join(source, "pkg")) + "}}\n")
	if err := os.WriteFile(pathA, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(pathA, pathB); err != nil {
		t.Fatal(err)
	}

	result, err := Scan(t.Context(), []string{homeA, homeB}, source, target)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Candidates) != 1 || len(result.Assets) != 1 || len(result.Assets[0].Aliases) != 1 {
		t.Fatalf("unexpected result: candidates=%d assets=%#v", len(result.Candidates), result.Assets)
	}
	var params operations.CodexRolloutParams
	if err := json.Unmarshal(result.Candidates[0].Params, &params); err != nil {
		t.Fatal(err)
	}
	if params.ExpectedRewrites != 2 {
		t.Fatalf("expected rewrites=%d", params.ExpectedRewrites)
	}
	rewritten, count, err := RewriteRollout(data, source, target)
	if err != nil {
		t.Fatal(err)
	}
	if count != 2 || strings.Contains(string(rewritten), strings.ReplaceAll(source, `\`, `\\`)) {
		t.Fatalf("rewrite count=%d data=%s", count, rewritten)
	}
}

func TestGlobalStateOnlyRewritesKnownPathFields(t *testing.T) {
	source := `C:\work\old`
	target := `E:\work\new`
	data := []byte(`{"project-order":["C:\\work\\old"],"thread-project-assignments":{"id":{"cwd":"C:\\work\\old\\pkg"}},"note":"C:\\work\\old"}`)
	inspected, err := inspectGlobalState(data, source, target)
	if err != nil {
		t.Fatal(err)
	}
	if len(inspected.Matches) != 2 || len(inspected.Unknown) != 1 {
		t.Fatalf("matches=%d unknown=%d", len(inspected.Matches), len(inspected.Unknown))
	}
	rewritten, count, err := RewriteGlobalState(data, source, target)
	if err != nil {
		t.Fatal(err)
	}
	if count != 2 || !strings.Contains(string(rewritten), `"note": "C:\\work\\old"`) {
		t.Fatalf("count=%d rewritten=%s", count, rewritten)
	}
}

func TestGlobalStateRewritesKnownWorkspaceIndexFields(t *testing.T) {
	source := `C:\work\old`
	target := `E:\work\new`
	data := []byte(`{"local-projects":{"p":{"rootPaths":["C:\\work\\old\\pkg"]}},"electron-saved-workspace-roots":["C:\\work\\old"],"note":"C:\\work\\old"}`)
	inspected, err := inspectGlobalState(data, source, target)
	if err != nil {
		t.Fatal(err)
	}
	if len(inspected.Matches) != 2 || len(inspected.Unknown) != 1 {
		t.Fatalf("matches=%d unknown=%d", len(inspected.Matches), len(inspected.Unknown))
	}
	rewritten, count, err := RewriteGlobalState(data, source, target)
	if err != nil {
		t.Fatal(err)
	}
	if count != 2 || !strings.Contains(string(rewritten), `"note": "C:\\work\\old"`) {
		t.Fatalf("count=%d rewritten=%s", count, rewritten)
	}
}

func TestGlobalStateIgnoresPromptHistory(t *testing.T) {
	source := `C:\work\old`
	target := `E:\work\new`
	data := []byte(`{"electron-persisted-atom-state":{"prompt-history":{"session":["C:\\work\\old继续"]}},"project-order":["C:\\work\\old"]}`)
	inspected, err := inspectGlobalState(data, source, target)
	if err != nil {
		t.Fatal(err)
	}
	if len(inspected.Matches) != 1 || len(inspected.Unknown) != 0 {
		t.Fatalf("matches=%d unknown=%d", len(inspected.Matches), len(inspected.Unknown))
	}
	rewritten, count, err := RewriteGlobalState(data, source, target)
	if err != nil {
		t.Fatal(err)
	}
	if count != 1 || !strings.Contains(string(rewritten), `"C:\\work\\old继续"`) {
		t.Fatalf("count=%d rewritten=%s", count, rewritten)
	}
}

func quote(value string) string {
	data, _ := json.Marshal(value)
	return string(data)
}
