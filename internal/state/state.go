package state

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"time"
)

func Root() (string, error) {
	if configured := os.Getenv("AWM_STATE_HOME"); configured != "" {
		return filepath.Abs(configured)
	}
	if runtime.GOOS == "windows" {
		if local := os.Getenv("LOCALAPPDATA"); local != "" {
			return filepath.Join(local, "agent-workspace-mover"), nil
		}
	}
	if xdg := os.Getenv("XDG_STATE_HOME"); xdg != "" {
		return filepath.Join(xdg, "agent-workspace-mover"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".local", "state", "agent-workspace-mover"), nil
}

func NewID(prefix string) (string, error) {
	random := make([]byte, 6)
	if _, err := rand.Read(random); err != nil {
		return "", err
	}
	return fmt.Sprintf("%s-%s-%s", prefix, time.Now().UTC().Format("20060102T150405Z"), hex.EncodeToString(random)), nil
}

func ArtifactPath(kind, id string) (string, error) {
	root, err := Root()
	if err != nil {
		return "", err
	}
	dir := filepath.Join(root, kind+"s")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	return filepath.Join(dir, id+".json"), nil
}

func TransactionDir(id string) (string, error) {
	root, err := Root()
	if err != nil {
		return "", err
	}
	dir := filepath.Join(root, "transactions", id)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	return dir, nil
}

func WriteJSONAtomic(path string, value any) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".awm-*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	committed := false
	defer func() {
		if !committed {
			_ = tmp.Close()
			_ = os.Remove(tmpPath)
		}
	}()
	encoder := json.NewEncoder(tmp)
	encoder.SetIndent("", "  ")
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		return err
	}
	if err := tmp.Sync(); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	// Windows antivirus / endpoint-protection filters briefly hold a handle on a
	// freshly written temp file while they scan it, which makes the commit rename
	// fail with ERROR_ACCESS_DENIED. Retry for a short window; the scan releases
	// the handle in well under a second, so a few attempts are enough.
	if err := renameWithRetry(tmpPath, path, os.Rename, time.Sleep); err != nil {
		return err
	}
	committed = true
	return nil
}

const maxRenameAttempts = 6

func renameWithRetry(source, target string, rename func(string, string) error, sleep func(time.Duration)) error {
	var renameErr error
	for attempt := 0; attempt < maxRenameAttempts; attempt++ {
		if renameErr = rename(source, target); renameErr == nil {
			return nil
		}
		if attempt+1 < maxRenameAttempts {
			sleep(time.Duration(100*(attempt+1)) * time.Millisecond)
		}
	}
	return renameErr
}

func ReadJSON(path string, value any) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(data, value); err != nil {
		return fmt.Errorf("decode %s: %w", path, err)
	}
	return nil
}
