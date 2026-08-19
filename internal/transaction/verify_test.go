package transaction

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/Q561608501/aw-mover/internal/digest"
	"github.com/Q561608501/aw-mover/internal/model"
)

func TestVerifyAfterBackupRejectsDivergedHardlinkAlias(t *testing.T) {
	root := t.TempDir()
	primary := filepath.Join(root, "primary.jsonl")
	alias := filepath.Join(root, "alias.jsonl")
	if err := os.WriteFile(primary, []byte("after"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(primary, alias); err != nil {
		t.Fatal(err)
	}
	after, err := digest.File(primary)
	if err != nil {
		t.Fatal(err)
	}
	entry := model.BackupEntry{Path: primary, Aliases: []string{alias}, AfterDigest: after}

	if err := os.Remove(alias); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(alias, []byte("diverged"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := verifyAfterBackup(entry); err == nil {
		t.Fatal("expected hardlink alias divergence to fail verification")
	}
}
