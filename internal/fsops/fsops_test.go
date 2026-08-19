package fsops

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/Q561608501/aw-mover/internal/workspace"
)

func TestCopyWorkspacePreservesHardlinksAndEmptyDirectories(t *testing.T) {
	root := t.TempDir()
	source := filepath.Join(root, "source")
	target := filepath.Join(root, "target")
	staging := filepath.Join(root, "staging")
	if err := os.MkdirAll(filepath.Join(source, "empty"), 0o755); err != nil {
		t.Fatal(err)
	}
	first := filepath.Join(source, "first.txt")
	second := filepath.Join(source, "second.txt")
	if err := os.WriteFile(first, []byte("same"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(first, second); err != nil {
		t.Fatal(err)
	}
	scan, err := workspace.Scan(source, target, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := CopyWorkspace(source, staging, target, scan.Manifest); err != nil {
		t.Fatal(err)
	}
	if err := VerifyWorkspace(staging, scan.Manifest, source, target, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(staging, "empty")); err != nil {
		t.Fatal(err)
	}
}

func TestSafeRemoveRejectsVolumeRoot(t *testing.T) {
	root := filepath.VolumeName(t.TempDir()) + string(filepath.Separator)
	if err := SafeRemove(root); err == nil {
		t.Fatal("expected unsafe path rejection")
	}
}
