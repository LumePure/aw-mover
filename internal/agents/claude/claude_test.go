package claude

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Q561608501/aw-mover/internal/operations"
	"github.com/Q561608501/aw-mover/internal/pathmap"
)

func TestScanAndRewriteSessionWithDescendantCWD(t *testing.T) {
	root := t.TempDir()
	home := filepath.Join(root, ".claude")
	source := filepath.Join(root, "source")
	target := filepath.Join(root, "target")
	bucket := filepath.Join(home, "projects", pathmap.EncodeClaudeBucket(source))
	if err := os.MkdirAll(bucket, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(bucket, "session-1.jsonl")
	data := []byte("{\"type\":\"user\",\"cwd\":" + quote(source) + "}\n" +
		"{\"type\":\"assistant\",\"cwd\":" + quote(filepath.Join(source, "child")) + "}\r\n")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}

	result, err := Scan(home, source, target)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Candidates) != 1 || len(result.References) != 2 {
		t.Fatalf("candidates=%d references=%d", len(result.Candidates), len(result.References))
	}
	var params operations.ClaudeSessionParams
	if err := json.Unmarshal(result.Candidates[0].Params, &params); err != nil {
		t.Fatal(err)
	}
	if params.ExpectedRewrites != 2 || !strings.Contains(params.TargetFile, pathmap.EncodeClaudeBucket(target)) {
		t.Fatalf("unexpected params: %#v", params)
	}
	rewritten, count, err := RewriteSession(data, source, target)
	if err != nil {
		t.Fatal(err)
	}
	if count != 2 || strings.Contains(string(rewritten), strings.ReplaceAll(source, `\`, `\\`)) {
		t.Fatalf("rewrite count=%d data=%s", count, rewritten)
	}
}

func quote(value string) string {
	data, _ := json.Marshal(value)
	return string(data)
}
