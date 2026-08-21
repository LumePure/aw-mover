package fsops

import (
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/LumePure/aw-mover/internal/digest"
	"github.com/LumePure/aw-mover/internal/fileid"
	"github.com/LumePure/aw-mover/internal/fsutil"
	"github.com/LumePure/aw-mover/internal/model"
	"github.com/LumePure/aw-mover/internal/pathmap"
)

func CopyWorkspace(source, staging, finalTarget string, manifest model.WorkspaceManifest) error {
	if _, err := os.Lstat(staging); err == nil {
		return fmt.Errorf("staging path already exists: %s", staging)
	} else if !os.IsNotExist(err) {
		return err
	}
	if err := os.MkdirAll(staging, 0o755); err != nil {
		return err
	}
	committed := false
	defer func() {
		if !committed {
			_ = os.RemoveAll(staging)
		}
	}()
	for _, rel := range manifest.DirectoryPaths {
		if err := os.MkdirAll(filepath.Join(staging, filepath.FromSlash(rel)), 0o755); err != nil {
			return err
		}
	}
	firstHardlink := map[string]string{}
	for _, entry := range manifest.Files {
		sourcePath := filepath.Join(source, filepath.FromSlash(entry.Path))
		targetPath := filepath.Join(staging, filepath.FromSlash(entry.Path))
		if err := os.MkdirAll(filepath.Dir(targetPath), 0o755); err != nil {
			return err
		}
		if entry.InternalRefs > 1 && entry.FileID != "" {
			if first := firstHardlink[entry.FileID]; first != "" {
				if err := os.Link(first, targetPath); err != nil {
					return fmt.Errorf("recreate hardlink %s: %w", targetPath, err)
				}
				continue
			}
		}
		sha, err := digest.File(sourcePath)
		if err != nil {
			return err
		}
		if sha != entry.SHA256 {
			return fmt.Errorf("source file changed since scan: %s", sourcePath)
		}
		if err := CopyFile(sourcePath, targetPath, fs.FileMode(entry.Mode)); err != nil {
			return err
		}
		if entry.InternalRefs > 1 && entry.FileID != "" {
			firstHardlink[entry.FileID] = targetPath
		}
	}
	for _, entry := range manifest.Symlinks {
		targetText := entry.Target
		if entry.Absolute && entry.Relation == "internal" {
			var changed bool
			targetText, changed = pathmap.RewritePrefix(targetText, source, finalTarget)
			if !changed {
				return fmt.Errorf("cannot map internal symlink %s", entry.Path)
			}
		}
		path := filepath.Join(staging, filepath.FromSlash(entry.Path))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return err
		}
		if err := os.Symlink(targetText, path); err != nil {
			return fmt.Errorf("create symlink %s -> %s: %w", path, targetText, err)
		}
	}
	if err := VerifyWorkspace(staging, manifest, source, finalTarget, nil); err != nil {
		return err
	}
	committed = true
	return nil
}

func VerifyWorkspace(root string, manifest model.WorkspaceManifest, source, target string, hashOverrides map[string]string) error {
	return verifyWorkspace(root, manifest, source, target, hashOverrides, false)
}

func VerifyWorkspaceSubset(root string, manifest model.WorkspaceManifest, source, target string, hashOverrides map[string]string) error {
	return verifyWorkspace(root, manifest, source, target, hashOverrides, true)
}

func verifyWorkspace(root string, manifest model.WorkspaceManifest, source, target string, hashOverrides map[string]string, allowExtras bool) error {
	expectedFiles := make(map[string]model.FileEntry, len(manifest.Files))
	for _, entry := range manifest.Files {
		expectedFiles[filepath.ToSlash(entry.Path)] = entry
	}
	expectedDirs := make(map[string]struct{}, len(manifest.DirectoryPaths))
	for _, path := range manifest.DirectoryPaths {
		expectedDirs[filepath.ToSlash(path)] = struct{}{}
	}
	expectedLinks := make(map[string]model.SymlinkEntry, len(manifest.Symlinks))
	for _, entry := range manifest.Symlinks {
		expectedLinks[filepath.ToSlash(entry.Path)] = entry
	}
	foundFiles := map[string]struct{}{}
	foundDirs := map[string]struct{}{}
	foundLinks := map[string]struct{}{}
	hardlinks := map[string]string{}
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if path == root {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if fsutil.IsLink(path, entry) {
			expected, ok := expectedLinks[rel]
			if !ok {
				if allowExtras {
					return nil
				}
				return fmt.Errorf("unexpected symlink: %s", rel)
			}
			got, err := os.Readlink(path)
			if err != nil {
				return err
			}
			want := expected.Target
			if expected.Absolute && expected.Relation == "internal" {
				want, _ = pathmap.RewritePrefix(want, source, target)
			}
			if got != want {
				return fmt.Errorf("symlink %s points to %q, want %q", rel, got, want)
			}
			foundLinks[rel] = struct{}{}
			return nil
		}
		if entry.IsDir() {
			if _, ok := expectedDirs[rel]; !ok {
				if allowExtras {
					if !hasExpectedPrefix(rel, expectedFiles, expectedDirs, expectedLinks) {
						return filepath.SkipDir
					}
					return nil
				}
				return fmt.Errorf("unexpected directory: %s", rel)
			}
			foundDirs[rel] = struct{}{}
			return nil
		}
		expected, ok := expectedFiles[rel]
		if !ok {
			if allowExtras {
				return nil
			}
			return fmt.Errorf("unexpected file: %s", rel)
		}
		sha, err := digest.File(path)
		if err != nil {
			return err
		}
		wantSHA := expected.SHA256
		if override := hashOverrides[rel]; override != "" {
			wantSHA = override
		}
		if sha != wantSHA {
			return fmt.Errorf("file digest mismatch for %s", rel)
		}
		if expected.InternalRefs > 1 && expected.FileID != "" {
			id, _, err := fileid.Read(path)
			if err != nil {
				return err
			}
			if previous := hardlinks[expected.FileID]; previous != "" && previous != id {
				return fmt.Errorf("hardlink group was not preserved for %s", rel)
			}
			hardlinks[expected.FileID] = id
		}
		foundFiles[rel] = struct{}{}
		return nil
	})
	if err != nil {
		return err
	}
	if len(foundFiles) != len(expectedFiles) || len(foundDirs) != len(expectedDirs) || len(foundLinks) != len(expectedLinks) {
		return fmt.Errorf("workspace entry count mismatch: files %d/%d, dirs %d/%d, links %d/%d",
			len(foundFiles), len(expectedFiles), len(foundDirs), len(expectedDirs), len(foundLinks), len(expectedLinks))
	}
	return nil
}

func hasExpectedPrefix(rel string, files map[string]model.FileEntry, dirs map[string]struct{}, links map[string]model.SymlinkEntry) bool {
	prefix := strings.Trim(filepath.ToSlash(rel), "/") + "/"
	for path := range files {
		if strings.HasPrefix(path, prefix) {
			return true
		}
	}
	for path := range dirs {
		if strings.HasPrefix(path, prefix) {
			return true
		}
	}
	for path := range links {
		if strings.HasPrefix(path, prefix) {
			return true
		}
	}
	return false
}

// MergeWorkspace copies only source entries that are absent from target. An
// existing file is accepted only when its digest matches; no target content is
// overwritten. The callback records each newly created path for transaction
// rollback before it is published.
func MergeWorkspace(source, target string, manifest model.WorkspaceManifest, beforeCreate func(string) error) error {
	if info, err := os.Lstat(target); err != nil {
		return err
	} else if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("merge target is not a plain directory: %s", target)
	}
	ensureDir := func(rel string) error { return nil }
	var ensure func(string) error
	ensure = func(rel string) error {
		rel = filepath.ToSlash(filepath.Clean(rel))
		if rel == "." || rel == "" {
			return nil
		}
		path := filepath.Join(target, filepath.FromSlash(rel))
		info, err := os.Lstat(path)
		if os.IsNotExist(err) {
			parent := filepath.ToSlash(filepath.Dir(rel))
			if parent != "." && parent != rel {
				if err := ensure(parent); err != nil {
					return err
				}
			}
			if err := beforeCreate(path); err != nil {
				return err
			}
			if err := os.Mkdir(path, 0o755); err != nil {
				return err
			}
			return nil
		}
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return fmt.Errorf("merge parent conflicts with non-directory: %s", path)
		}
		return nil
	}
	_ = ensureDir
	for _, rel := range manifest.DirectoryPaths {
		if err := ensure(rel); err != nil {
			return err
		}
	}
	firstHardlink := map[string]string{}
	for _, entry := range manifest.Files {
		if err := ensure(filepath.ToSlash(filepath.Dir(entry.Path))); err != nil {
			return err
		}
		sourcePath := filepath.Join(source, filepath.FromSlash(entry.Path))
		targetPath := filepath.Join(target, filepath.FromSlash(entry.Path))
		info, err := os.Lstat(targetPath)
		if os.IsNotExist(err) {
			if entry.InternalRefs > 1 && entry.FileID != "" && firstHardlink[entry.FileID] != "" {
				if err := beforeCreate(targetPath); err != nil {
					return err
				}
				if err := os.Link(firstHardlink[entry.FileID], targetPath); err != nil {
					return err
				}
				continue
			}
			sha, err := digest.File(sourcePath)
			if err != nil {
				return err
			}
			if sha != entry.SHA256 {
				return fmt.Errorf("source file changed during merge: %s", sourcePath)
			}
			if err := beforeCreate(targetPath); err != nil {
				return err
			}
			if err := CopyFile(sourcePath, targetPath, fs.FileMode(entry.Mode)); err != nil {
				return err
			}
			if entry.InternalRefs > 1 && entry.FileID != "" {
				firstHardlink[entry.FileID] = targetPath
			}
			continue
		}
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			return fmt.Errorf("merge file conflicts with non-file: %s", targetPath)
		}
		sha, err := digest.File(targetPath)
		if err != nil {
			return err
		}
		if sha != entry.SHA256 {
			return fmt.Errorf("target file content conflict: %s", targetPath)
		}
		if entry.InternalRefs > 1 && entry.FileID != "" {
			id, _, err := fileid.Read(targetPath)
			if err != nil {
				return err
			}
			if previous := firstHardlink[entry.FileID]; previous != "" {
				previousID, _, err := fileid.Read(previous)
				if err != nil || previousID != id {
					return fmt.Errorf("target hardlink relation conflict: %s", targetPath)
				}
			} else {
				firstHardlink[entry.FileID] = targetPath
			}
		}
	}
	for _, entry := range manifest.Symlinks {
		if err := ensure(filepath.ToSlash(filepath.Dir(entry.Path))); err != nil {
			return err
		}
		targetPath := filepath.Join(target, filepath.FromSlash(entry.Path))
		want := entry.Target
		if entry.Absolute && entry.Relation == "internal" {
			var changed bool
			want, changed = pathmap.RewritePrefix(want, source, target)
			if !changed {
				return fmt.Errorf("cannot map internal symlink %s", entry.Path)
			}
		}
		info, err := os.Lstat(targetPath)
		if os.IsNotExist(err) {
			if err := beforeCreate(targetPath); err != nil {
				return err
			}
			if err := os.Symlink(want, targetPath); err != nil {
				return err
			}
			continue
		}
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink == 0 {
			return fmt.Errorf("merge link conflicts with non-link: %s", targetPath)
		}
		got, err := os.Readlink(targetPath)
		if err != nil {
			return err
		}
		if got != want {
			return fmt.Errorf("target link conflict: %s", targetPath)
		}
	}
	return VerifyWorkspaceSubset(target, manifest, source, target, nil)
}

func CopyPath(source, target string) error {
	info, err := os.Lstat(source)
	if err != nil {
		return err
	}
	if _, err := os.Lstat(target); err == nil {
		return fmt.Errorf("copy target already exists: %s", target)
	} else if !os.IsNotExist(err) {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		link, err := os.Readlink(source)
		if err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		return os.Symlink(link, target)
	}
	if info.Mode().IsRegular() {
		return CopyFile(source, target, info.Mode())
	}
	if !info.IsDir() {
		return fmt.Errorf("unsupported file type: %s", source)
	}
	firstHardlink := map[string]string{}
	return filepath.WalkDir(source, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(source, path)
		if err != nil {
			return err
		}
		destination := target
		if rel != "." {
			destination = filepath.Join(target, rel)
		}
		if fsutil.IsLink(path, entry) {
			link, err := os.Readlink(path)
			if err != nil {
				return err
			}
			if err := os.MkdirAll(filepath.Dir(destination), 0o755); err != nil {
				return err
			}
			return os.Symlink(link, destination)
		}
		if entry.IsDir() {
			info, err := entry.Info()
			if err != nil {
				return err
			}
			return os.MkdirAll(destination, info.Mode().Perm())
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		id, links, err := fileid.Read(path)
		if err != nil {
			return err
		}
		if links > 1 && id != "" {
			if first := firstHardlink[id]; first != "" {
				if err := os.MkdirAll(filepath.Dir(destination), 0o755); err != nil {
					return err
				}
				return os.Link(first, destination)
			}
		}
		if err := CopyFile(path, destination, info.Mode()); err != nil {
			return err
		}
		if links > 1 && id != "" {
			firstHardlink[id] = destination
		}
		return nil
	})
}

func MovePath(source, target string) error {
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return err
	}
	if err := os.Rename(source, target); err == nil {
		return nil
	}
	before, err := digest.Path(source)
	if err != nil {
		return err
	}
	if err := CopyPath(source, target); err != nil {
		return err
	}
	after, err := digest.Path(target)
	if err != nil {
		return err
	}
	if before != after {
		_ = os.RemoveAll(target)
		return fmt.Errorf("copy verification failed while moving %s", source)
	}
	return os.RemoveAll(source)
}

func CopyFile(source, target string, mode fs.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return err
	}
	src, err := os.Open(source)
	if err != nil {
		return err
	}
	defer src.Close()
	dst, err := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode.Perm())
	if err != nil {
		return err
	}
	committed := false
	defer func() {
		_ = dst.Close()
		if !committed {
			_ = os.Remove(target)
		}
	}()
	if _, err := io.Copy(dst, src); err != nil {
		return err
	}
	if err := dst.Sync(); err != nil {
		return err
	}
	if err := dst.Close(); err != nil {
		return err
	}
	if err := os.Chmod(target, mode.Perm()); err != nil {
		return err
	}
	committed = true
	return nil
}

func WriteFileAtomic(path string, data []byte, mode fs.FileMode) error {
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
		_ = tmp.Close()
		if !committed {
			_ = os.Remove(tmpPath)
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		return err
	}
	if err := tmp.Sync(); err != nil {
		return err
	}
	if err := tmp.Chmod(mode.Perm()); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return err
	}
	committed = true
	return nil
}

func WriteFileInPlace(path string, data []byte) error {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_TRUNC, 0)
	if err != nil {
		return err
	}
	closed := false
	defer func() {
		if !closed {
			_ = file.Close()
		}
	}()
	if _, err := file.Write(data); err != nil {
		return err
	}
	if err := file.Sync(); err != nil {
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	closed = true
	return nil
}

func RemoveEmptyParents(path, stop string) {
	stopKey := pathmap.CompareKey(stop)
	current := filepath.Dir(path)
	for current != "" && pathmap.CompareKey(current) != stopKey {
		entries, err := os.ReadDir(current)
		if err != nil || len(entries) != 0 {
			return
		}
		if err := os.Remove(current); err != nil {
			return
		}
		parent := filepath.Dir(current)
		if parent == current {
			return
		}
		current = parent
	}
}

func SafeRemove(path string) error {
	clean := filepath.Clean(path)
	volume := filepath.VolumeName(clean)
	rest := strings.Trim(clean[len(volume):], `\/`)
	if clean == "" || clean == "." || rest == "" {
		return fmt.Errorf("refusing to remove unsafe path: %q", path)
	}
	return os.RemoveAll(clean)
}

func SortedRelativePaths(paths []string) []string {
	result := append([]string(nil), paths...)
	sort.Strings(result)
	return result
}
