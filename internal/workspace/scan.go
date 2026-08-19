package workspace

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/Q561608501/aw-mover/internal/digest"
	"github.com/Q561608501/aw-mover/internal/fileid"
	"github.com/Q561608501/aw-mover/internal/model"
	"github.com/Q561608501/aw-mover/internal/operations"
	"github.com/Q561608501/aw-mover/internal/pathmap"
)

const maxTextScanSize = 16 << 20

type Result struct {
	Excludes   []string
	Manifest   model.WorkspaceManifest
	References []model.Reference
	Findings   []model.Finding
	Candidates []model.Operation
}

func Scan(source, target string, excludes []string) (Result, error) {
	var result Result
	info, err := os.Stat(source)
	if err != nil {
		return result, fmt.Errorf("stat source: %w", err)
	}
	if !info.IsDir() {
		return result, fmt.Errorf("source is not a directory: %s", source)
	}
	cleanExcludes, excludeSet, err := normalizeExcludes(excludes)
	if err != nil {
		return result, err
	}
	result.Excludes = cleanExcludes

	if _, err := os.Lstat(target); err == nil {
		result.Findings = append(result.Findings, model.Finding{
			Code:       "target-exists",
			Severity:   model.SeverityError,
			Message:    "目标目录已经存在，首版不执行目录合并",
			Paths:      []string{target},
			Blocking:   true,
			Resolution: "选择不存在的目标目录，或先处理现有目录",
		})
	} else if !os.IsNotExist(err) {
		return result, fmt.Errorf("inspect target: %w", err)
	}
	if relation := pathmap.RelationTo(target, source, ""); relation == pathmap.ExactSource || relation == pathmap.UnderSource {
		result.Findings = append(result.Findings, model.Finding{
			Code:     "target-inside-source",
			Severity: model.SeverityError,
			Message:  "目标目录不能位于源目录内部",
			Paths:    []string{source, target},
			Blocking: true,
		})
	}

	manifest := model.WorkspaceManifest{}
	textMatcher := pathmap.NewTextMatcher(source, target)
	hashByID := map[string]string{}
	indicesByID := map[string][]int{}
	generatedPaths := map[string]struct{}{}
	casePaths := map[string]string{}
	referenceSeq := 0

	err = filepath.WalkDir(source, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if path == source {
			return nil
		}
		rel, err := filepath.Rel(source, path)
		if err != nil {
			return err
		}
		relSlash := filepath.ToSlash(rel)
		if excluded(relSlash, excludeSet) {
			if entry.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}

		folded := strings.ToLower(relSlash)
		if previous, ok := casePaths[folded]; ok && previous != relSlash {
			result.Findings = append(result.Findings, model.Finding{
				Code:     "case-collision",
				Severity: model.SeverityError,
				Message:  "目标文件系统上可能发生大小写路径冲突",
				Paths:    []string{previous, relSlash},
				Blocking: true,
			})
		} else {
			casePaths[folded] = relSlash
		}
		if runtime.GOOS == "windows" && len(filepath.Join(target, rel)) >= 32760 {
			result.Findings = append(result.Findings, model.Finding{
				Code:     "path-too-long",
				Severity: model.SeverityError,
				Message:  "迁移后的路径超过 Windows 长路径上限",
				Paths:    []string{filepath.Join(target, rel)},
				Blocking: true,
			})
		}

		if entry.Type()&os.ModeSymlink != 0 {
			targetText, err := os.Readlink(path)
			if err != nil {
				return err
			}
			absolute := filepath.IsAbs(targetText)
			resolved := targetText
			if !absolute {
				resolved = filepath.Clean(filepath.Join(filepath.Dir(path), targetText))
			}
			relation := "external"
			if r := pathmap.RelationTo(resolved, source, target); r == pathmap.ExactSource || r == pathmap.UnderSource {
				relation = "internal"
			}
			manifest.Symlinks = append(manifest.Symlinks, model.SymlinkEntry{
				Path:       relSlash,
				Target:     targetText,
				Relation:   relation,
				Absolute:   absolute,
				TargetPath: resolved,
			})
			if absolute && relation == "internal" {
				referenceSeq++
				proposed, _ := pathmap.RewritePrefix(targetText, source, target)
				result.References = append(result.References, model.Reference{
					ID:             fmt.Sprintf("workspace-link-%d", referenceSeq),
					Path:           path,
					Value:          targetText,
					Proposed:       proposed,
					Relation:       model.RelationDescendant,
					Classification: model.ClassRewrite,
					Occurrences:    1,
				})
			}
			return nil
		}
		if entry.IsDir() {
			manifest.Directories++
			manifest.DirectoryPaths = append(manifest.DirectoryPaths, relSlash)
			return nil
		}
		fileInfo, err := entry.Info()
		if err != nil {
			return err
		}
		if !fileInfo.Mode().IsRegular() {
			result.Findings = append(result.Findings, model.Finding{
				Code:     "unsupported-file-type",
				Severity: model.SeverityError,
				Message:  "工作区包含暂不支持的文件类型",
				Paths:    []string{path},
				Blocking: true,
			})
			return nil
		}

		id, links, err := fileid.Read(path)
		if err != nil {
			return fmt.Errorf("read file identity %s: %w", path, err)
		}
		sha := hashByID[id]
		if sha == "" {
			sha, err = stableFileHash(path, fileInfo)
			if err != nil {
				return err
			}
			if id != "" {
				hashByID[id] = sha
			}
		}
		manifest.Files = append(manifest.Files, model.FileEntry{
			Path:      relSlash,
			Size:      fileInfo.Size(),
			Mode:      uint32(fileInfo.Mode()),
			SHA256:    sha,
			FileID:    id,
			LinkCount: links,
		})
		index := len(manifest.Files) - 1
		if id != "" {
			indicesByID[id] = append(indicesByID[id], index)
		}
		manifest.Bytes += fileInfo.Size()

		if fileInfo.Size() <= maxTextScanSize {
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			if isText(data) {
				occurrences, firstOffset := textMatcher.Occurrences(data)
				if occurrences > 0 {
					class, blocking := classifyReference(relSlash)
					referenceSeq++
					result.References = append(result.References, model.Reference{
						ID:             fmt.Sprintf("workspace-text-%d", referenceSeq),
						Path:           path,
						Locator:        model.Locator{Line: 1 + bytes.Count(data[:firstOffset], []byte("\n"))},
						Value:          source,
						Proposed:       target,
						Relation:       model.RelationSource,
						Classification: class,
						Occurrences:    occurrences,
						Blocking:       blocking,
					})
					if class == model.ClassGenerated {
						generatedPaths[relSlash] = struct{}{}
					}
					if blocking {
						result.Findings = append(result.Findings, model.Finding{
							Code:       "unknown-workspace-reference",
							Severity:   model.SeverityError,
							Message:    "项目文件包含无法自动判定语义的源目录绝对路径",
							Paths:      []string{path},
							Blocking:   true,
							Resolution: "由智能体检查后，将该引用标记为 rewrite、historical 或 external",
						})
					}
				}
			}
		}
		return nil
	})
	if err != nil {
		return result, fmt.Errorf("scan workspace: %w", err)
	}

	for id, indices := range indicesByID {
		links := manifest.Files[indices[0]].LinkCount
		if links <= 1 {
			continue
		}
		manifest.HardlinkPaths += len(indices)
		if len(indices) > 1 {
			manifest.HardlinkGroups++
		}
		if links > uint64(len(indices)) {
			manifest.ExternalHardlinks++
		}
		for _, index := range indices {
			manifest.Files[index].InternalRefs = len(indices)
		}
		_ = id
	}
	sort.Slice(manifest.Files, func(i, j int) bool { return manifest.Files[i].Path < manifest.Files[j].Path })
	sort.Slice(manifest.Symlinks, func(i, j int) bool { return manifest.Symlinks[i].Path < manifest.Symlinks[j].Path })
	sort.Strings(manifest.DirectoryPaths)
	manifest.TreeDigest = manifestDigest(manifest)
	result.Manifest = manifest
	expandHardlinkPaths(manifest, generatedPaths)

	copyParams, _ := json.Marshal(operations.WorkspaceCopyParams{Source: source, Target: target, Excludes: cleanExcludes})
	result.Candidates = append(result.Candidates, model.Operation{
		ID:     "workspace-copy",
		Kind:   model.OperationWorkspaceCopy,
		Phase:  10,
		Params: copyParams,
	})
	if len(generatedPaths) > 0 {
		paths := make([]string, 0, len(generatedPaths))
		for path := range generatedPaths {
			paths = append(paths, path)
		}
		sort.Strings(paths)
		params, _ := json.Marshal(operations.WorkspaceRewriteTextParams{
			TargetRoot: target, RelativePaths: paths, OldRoot: source, NewRoot: target,
		})
		result.Candidates = append(result.Candidates, model.Operation{
			ID:        "workspace-rewrite-generated-paths",
			Kind:      model.OperationWorkspaceRewriteText,
			Phase:     20,
			DependsOn: []string{"workspace-copy"},
			Params:    params,
		})
	}
	return result, nil
}

func expandHardlinkPaths(manifest model.WorkspaceManifest, paths map[string]struct{}) {
	peers := map[string][]string{}
	for _, entry := range manifest.Files {
		if entry.InternalRefs > 1 && entry.FileID != "" {
			peers[entry.FileID] = append(peers[entry.FileID], filepath.ToSlash(entry.Path))
		}
	}
	for rel := range paths {
		for _, entry := range manifest.Files {
			if filepath.ToSlash(entry.Path) != filepath.ToSlash(rel) || entry.FileID == "" {
				continue
			}
			for _, peer := range peers[entry.FileID] {
				paths[peer] = struct{}{}
			}
			break
		}
	}
}

func normalizeExcludes(excludes []string) ([]string, map[string]struct{}, error) {
	set := make(map[string]struct{}, len(excludes))
	cleaned := make([]string, 0, len(excludes))
	for _, exclude := range excludes {
		exclude = filepath.ToSlash(filepath.Clean(strings.TrimSpace(exclude)))
		if exclude == "." || exclude == "" || filepath.IsAbs(exclude) || exclude == ".." || strings.HasPrefix(exclude, "../") {
			return nil, nil, fmt.Errorf("exclude must be a relative path inside the source: %q", exclude)
		}
		key := strings.Trim(exclude, "/")
		if _, exists := set[key]; exists {
			continue
		}
		set[key] = struct{}{}
		cleaned = append(cleaned, key)
	}
	sort.Strings(cleaned)
	return cleaned, set, nil
}

func excluded(rel string, excludes map[string]struct{}) bool {
	rel = strings.Trim(filepath.ToSlash(rel), "/")
	for exclude := range excludes {
		if rel == exclude || strings.HasPrefix(rel, exclude+"/") {
			return true
		}
	}
	return false
}

func stableFileHash(path string, before fs.FileInfo) (string, error) {
	sha, err := digest.File(path)
	if err != nil {
		return "", err
	}
	after, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	if before.Size() != after.Size() || !before.ModTime().Equal(after.ModTime()) {
		return "", fmt.Errorf("file changed while scanning: %s", path)
	}
	return sha, nil
}

func isText(data []byte) bool {
	if bytes.IndexByte(data, 0) >= 0 {
		return false
	}
	return utf8.Valid(data)
}

func classifyReference(rel string) (model.Classification, bool) {
	lower := strings.ToLower(filepath.ToSlash(rel))
	if strings.HasSuffix(lower, ".log") || strings.Contains(lower, "/logs/") {
		return model.ClassHistorical, false
	}
	if strings.HasPrefix(lower, "node_modules/") || strings.Contains(lower, "/node_modules/") {
		return model.ClassGenerated, false
	}
	return model.ClassUnknown, true
}

func manifestDigest(manifest model.WorkspaceManifest) string {
	hash := sha256.New()
	for _, directory := range manifest.DirectoryPaths {
		_, _ = io.WriteString(hash, "d\x00"+directory+"\n")
	}
	for _, file := range manifest.Files {
		_, _ = io.WriteString(hash, "f\x00"+file.Path+"\x00"+file.SHA256+"\x00"+fmt.Sprint(file.Mode)+"\n")
	}
	for _, link := range manifest.Symlinks {
		_, _ = io.WriteString(hash, "l\x00"+link.Path+"\x00"+link.Target+"\n")
	}
	return hex.EncodeToString(hash.Sum(nil))
}
