package digest

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"

	"github.com/LumePure/aw-mover/internal/fsutil"
)

func File(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	hash := sha256.New()
	if _, err := io.Copy(hash, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

func Bytes(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func Path(path string) (string, error) {
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return "absent", nil
	}
	if err != nil {
		return "", err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		target, err := os.Readlink(path)
		if err != nil {
			return "", err
		}
		return Bytes([]byte("link\x00" + target)), nil
	}
	if info.Mode().IsRegular() {
		return File(path)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("unsupported file type at %s", path)
	}
	var records []string
	err = filepath.WalkDir(path, func(current string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if current == path {
			return nil
		}
		rel, err := filepath.Rel(path, current)
		if err != nil {
			return err
		}
		if fsutil.IsLink(current, entry) {
			target, err := os.Readlink(current)
			if err != nil {
				return err
			}
			records = append(records, "l\x00"+filepath.ToSlash(rel)+"\x00"+target)
			return nil
		}
		if entry.IsDir() {
			records = append(records, "d\x00"+filepath.ToSlash(rel))
			return nil
		}
		sha, err := File(current)
		if err != nil {
			return err
		}
		records = append(records, "f\x00"+filepath.ToSlash(rel)+"\x00"+sha)
		return nil
	})
	if err != nil {
		return "", err
	}
	sort.Strings(records)
	hash := sha256.New()
	for _, record := range records {
		_, _ = io.WriteString(hash, record)
		_, _ = io.WriteString(hash, "\n")
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}
