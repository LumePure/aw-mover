package pathmap

import (
	"crypto/md5"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
)

type TextReplacement struct {
	Old string
	New string
}

var windowsPath = regexp.MustCompile(`^(?:[A-Za-z]:[\\/]|\\\\|//)`)

func CleanInput(path string) (string, error) {
	if strings.TrimSpace(path) == "" {
		return "", fmt.Errorf("path is empty")
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	return filepath.Clean(abs), nil
}

func StripExtendedPrefix(path string) string {
	if strings.HasPrefix(path, `\\?\UNC\`) {
		return `\\` + strings.TrimPrefix(path, `\\?\UNC\`)
	}
	return strings.TrimPrefix(path, `\\?\`)
}

func CompareKey(path string) string {
	path = StripExtendedPrefix(strings.TrimSpace(path))
	path = strings.ReplaceAll(path, "/", `\`)
	path = strings.TrimRight(path, `\`)
	if path == "" {
		return ""
	}
	if runtime.GOOS == "windows" || windowsPath.MatchString(path) {
		return strings.ToLower(path)
	}
	return filepath.Clean(path)
}

func RelationTo(path, source, target string) Relation {
	pathKey := CompareKey(path)
	sourceKey := CompareKey(source)
	targetKey := CompareKey(target)
	switch {
	case pathKey == sourceKey:
		return ExactSource
	case hasPathPrefix(pathKey, sourceKey):
		return UnderSource
	case pathKey == targetKey || hasPathPrefix(pathKey, targetKey):
		return UnderTarget
	default:
		return Outside
	}
}

type Relation int

const (
	Outside Relation = iota
	ExactSource
	UnderSource
	UnderTarget
)

func hasPathPrefix(path, root string) bool {
	if root == "" || len(path) <= len(root) || !strings.HasPrefix(path, root) {
		return false
	}
	return path[len(root)] == '\\' || path[len(root)] == '/'
}

func RewritePrefix(value, source, target string) (string, bool) {
	relation := RelationTo(value, source, target)
	if relation != ExactSource && relation != UnderSource {
		return value, false
	}

	plainValue := StripExtendedPrefix(value)
	plainSource := StripExtendedPrefix(source)
	valueSlash := strings.ReplaceAll(plainValue, `\`, "/")
	sourceSlash := strings.TrimRight(strings.ReplaceAll(plainSource, `\`, "/"), "/")
	targetSlash := strings.TrimRight(strings.ReplaceAll(StripExtendedPrefix(target), `\`, "/"), "/")
	suffix := valueSlash[len(sourceSlash):]
	rewritten := targetSlash + suffix
	if strings.Contains(value, `\`) || !strings.Contains(value, "/") {
		rewritten = strings.ReplaceAll(rewritten, "/", `\`)
	}
	if strings.HasPrefix(value, `\\?\`) {
		rewritten = AddExtendedPrefix(rewritten)
	}
	return rewritten, true
}

// RewritePrefixExcept preserves values that belong to explicitly excluded
// source subtrees, keeping workspace exclusions and session rewrites aligned.
func RewritePrefixExcept(value, source, target string, excluded []string) (string, bool) {
	if _, changed := RewritePrefix(value, source, target); !changed {
		return value, false
	}
	for _, root := range excluded {
		relation := RelationTo(value, root, "")
		if relation == ExactSource || relation == UnderSource {
			return value, false
		}
	}
	return RewritePrefix(value, source, target)
}

func RewriteText(data []byte, source, target string) ([]byte, int) {
	return NewTextMatcher(source, target).Rewrite(data)
}

func TextReplacements(source, target string) []TextReplacement {
	plainSource := StripExtendedPrefix(source)
	plainTarget := StripExtendedPrefix(target)
	sourceBack := strings.ReplaceAll(plainSource, "/", `\`)
	targetBack := strings.ReplaceAll(plainTarget, "/", `\`)
	sourceForward := strings.ReplaceAll(plainSource, `\`, "/")
	targetForward := strings.ReplaceAll(plainTarget, `\`, "/")
	pairs := []TextReplacement{
		{Old: strings.ReplaceAll(AddExtendedPrefix(sourceBack), `\`, `\\`), New: strings.ReplaceAll(AddExtendedPrefix(targetBack), `\`, `\\`)},
		{Old: strings.ReplaceAll(sourceBack, `\`, `\\`), New: strings.ReplaceAll(targetBack, `\`, `\\`)},
		{Old: AddExtendedPrefix(sourceBack), New: AddExtendedPrefix(targetBack)},
		{Old: sourceBack, New: targetBack},
		{Old: sourceForward, New: targetForward},
	}
	seen := map[string]struct{}{}
	result := pairs[:0]
	for _, pair := range pairs {
		if pair.Old == "" || pair.Old == pair.New {
			continue
		}
		if _, exists := seen[pair.Old]; exists {
			continue
		}
		seen[pair.Old] = struct{}{}
		result = append(result, pair)
	}
	sort.SliceStable(result, func(i, j int) bool { return len(result[i].Old) > len(result[j].Old) })
	return result
}

func AddExtendedPrefix(path string) string {
	if strings.HasPrefix(path, `\\?\`) {
		return path
	}
	if strings.HasPrefix(path, `\\`) {
		return `\\?\UNC\` + strings.TrimPrefix(path, `\\`)
	}
	return `\\?\` + path
}

func EncodeClaudeBucket(cwd string) string {
	var b strings.Builder
	for _, r := range cwd {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' {
			b.WriteRune(r)
		} else {
			b.WriteByte('-')
		}
	}
	return b.String()
}

func EncodeKimiWorkspace(workDir string) string {
	normalized := strings.TrimRight(strings.ReplaceAll(workDir, `\`, "/"), "/")
	parts := strings.Split(normalized, "/")
	base := normalized
	if len(parts) > 0 {
		base = parts[len(parts)-1]
	}
	slug := slugifyKimi(base)
	digest := sha256.Sum256([]byte(normalized))
	return "wd_" + slug + "_" + hex.EncodeToString(digest[:])[:12]
}

func EncodeKimiLegacyWorkspace(workDir string) string {
	digest := md5.Sum([]byte(workDir))
	return hex.EncodeToString(digest[:])
}

func slugifyKimi(name string) string {
	name = strings.ToLower(name)
	var b strings.Builder
	lastDash := false
	for _, r := range name {
		valid := r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '.' || r == '_' || r == '-'
		if valid {
			b.WriteRune(r)
			lastDash = false
		} else if !lastDash {
			b.WriteByte('-')
			lastDash = true
		}
	}
	slug := strings.Trim(b.String(), "-")
	if len(slug) > 40 {
		slug = strings.Trim(slug[:40], "-")
	}
	if slug == "" || slug == "." || slug == ".." {
		return "workspace"
	}
	return slug
}
