package workspace

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/LumePure/aw-mover/internal/model"
)

func TestScanClassifiesGeneratedAndUnknownReferences(t *testing.T) {
	root := t.TempDir()
	source := filepath.Join(root, "source")
	target := filepath.Join(root, "target")
	if err := os.MkdirAll(filepath.Join(source, "node_modules", ".bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(source, "node_modules", ".bin", "tool.cmd"), []byte("run "+source), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(source, "config.txt"), []byte("root="+source), 0o644); err != nil {
		t.Fatal(err)
	}

	result, err := Scan(source, target, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.References) != 2 {
		t.Fatalf("references = %d, want 2", len(result.References))
	}
	classes := map[model.Classification]int{}
	for _, ref := range result.References {
		classes[ref.Classification]++
	}
	if classes[model.ClassGenerated] != 1 || classes[model.ClassUnknown] != 1 {
		t.Fatalf("unexpected classes: %#v", classes)
	}
	if len(result.Candidates) != 2 {
		t.Fatalf("candidates = %d, want copy + generated rewrite", len(result.Candidates))
	}
	if !hasBlocking(result.Findings) {
		t.Fatal("unknown reference should block planning")
	}
}

func TestScanDoesNotClassifySiblingPath(t *testing.T) {
	root := t.TempDir()
	source := filepath.Join(root, "source")
	target := filepath.Join(root, "target")
	if err := os.MkdirAll(source, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(source, "config.txt")
	if err := os.WriteFile(path, []byte("sibling="+source+"-copy\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	result, err := Scan(source, target, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.References) != 0 {
		t.Fatalf("sibling path was classified as a source reference: %#v", result.References)
	}
}

func TestScanHonorsExactExcludes(t *testing.T) {
	root := t.TempDir()
	source := filepath.Join(root, "source")
	if err := os.MkdirAll(filepath.Join(source, "cache"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(source, "keep.txt"), []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(source, "cache", "skip.txt"), []byte("skip"), 0o644); err != nil {
		t.Fatal(err)
	}
	result, err := Scan(source, filepath.Join(root, "target"), []string{"cache"})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Manifest.Files) != 1 || result.Manifest.Files[0].Path != "keep.txt" {
		t.Fatalf("unexpected manifest: %#v", result.Manifest.Files)
	}
}

func TestScanRecordsEmptyDirectories(t *testing.T) {
	root := t.TempDir()
	source := filepath.Join(root, "source")
	if err := os.MkdirAll(filepath.Join(source, "empty", "nested"), 0o755); err != nil {
		t.Fatal(err)
	}
	result, err := Scan(source, filepath.Join(root, "target"), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Manifest.DirectoryPaths) != 2 || result.Manifest.DirectoryPaths[0] != "empty" {
		t.Fatalf("unexpected directories: %#v", result.Manifest.DirectoryPaths)
	}
}

func TestScanRecordsWindowsJunction(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows junction support")
	}
	root := t.TempDir()
	source := filepath.Join(root, "source")
	realDir := filepath.Join(source, "real")
	link := filepath.Join(source, "link")
	if err := os.MkdirAll(realDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(realDir, "file.txt"), []byte("ok"), 0o644); err != nil {
		t.Fatal(err)
	}
	if output, err := exec.Command("cmd.exe", "/c", "mklink", "/J", link, realDir).CombinedOutput(); err != nil {
		t.Skipf("cannot create junction: %v (%s)", err, output)
	}
	result, err := Scan(source, filepath.Join(root, "target"), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Manifest.Symlinks) != 1 || result.Manifest.Symlinks[0].Path != "link" {
		t.Fatalf("junctions=%#v", result.Manifest.Symlinks)
	}
	if hasBlockingCode(result.Findings, "unsupported-file-type") {
		t.Fatalf("junction was classified as unsupported: %#v", result.Findings)
	}
}

func hasBlocking(findings []model.Finding) bool {
	for _, finding := range findings {
		if finding.Blocking {
			return true
		}
	}
	return false
}

func hasBlockingCode(findings []model.Finding, code string) bool {
	for _, finding := range findings {
		if finding.Blocking && finding.Code == code {
			return true
		}
	}
	return false
}
