package transaction

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/LumePure/aw-mover/internal/agents/claude"
	"github.com/LumePure/aw-mover/internal/agents/codex"
	"github.com/LumePure/aw-mover/internal/agents/kimi"
	"github.com/LumePure/aw-mover/internal/digest"
	"github.com/LumePure/aw-mover/internal/fsops"
	"github.com/LumePure/aw-mover/internal/model"
	"github.com/LumePure/aw-mover/internal/operations"
	"github.com/LumePure/aw-mover/internal/pathmap"
	"github.com/LumePure/aw-mover/internal/sqlitestate"
)

func (e *executor) applyOperation(ctx context.Context, operation model.Operation, step *model.StepRecord) error {
	switch operation.Kind {
	case model.OperationWorkspaceCopy:
		return e.applyWorkspaceCopy(operation, step)
	case model.OperationWorkspaceRewriteText:
		return e.applyWorkspaceRewrite(operation, step)
	case model.OperationClaudeSession:
		return e.applyClaudeSession(operation, step)
	case model.OperationClaudeMemory:
		return e.applyClaudeMemory(operation, step)
	case model.OperationCodexRollout:
		return e.applyCodexRollout(operation, step)
	case model.OperationCodexGlobalState:
		return e.applyCodexGlobalState(operation, step)
	case model.OperationCodexSQLite:
		return e.applyCodexSQLite(ctx, operation, step)
	case model.OperationKimiSession:
		return e.applyKimiSession(operation, step)
	case model.OperationKimiRegistry:
		return e.applyKimiRegistry(operation, step)
	default:
		return fmt.Errorf("unsupported operation kind: %s", operation.Kind)
	}
}

func (e *executor) applyWorkspaceCopy(operation model.Operation, step *model.StepRecord) error {
	var params operations.WorkspaceCopyParams
	if err := decodeParams(operation, &params); err != nil {
		return err
	}
	if pathmap.CompareKey(params.Source) != pathmap.CompareKey(e.plan.Source) || pathmap.CompareKey(params.Target) != pathmap.CompareKey(e.plan.Target) {
		return fmt.Errorf("workspace copy paths do not match plan")
	}
	if params.MergeExisting {
		return fsops.MergeWorkspace(params.Source, params.Target, e.plan.Workspace, func(path string) error {
			return e.addBackup(step, path, nil)
		})
	}
	if err := e.addBackup(step, params.Target, nil); err != nil {
		return err
	}
	staging := filepath.Join(filepath.Dir(params.Target), "."+filepath.Base(params.Target)+".awm-"+e.journal.ID+".staging")
	defer func() { _ = fsops.SafeRemove(staging) }()
	if err := fsops.CopyWorkspace(params.Source, staging, params.Target, e.plan.Workspace); err != nil {
		return err
	}
	if _, err := os.Lstat(params.Target); err == nil {
		return fmt.Errorf("target appeared during staging: %s", params.Target)
	} else if !os.IsNotExist(err) {
		return err
	}
	if err := os.Rename(staging, params.Target); err != nil {
		return fmt.Errorf("publish staged workspace: %w", err)
	}
	return nil
}

func (e *executor) applyWorkspaceRewrite(operation model.Operation, step *model.StepRecord) error {
	var params operations.WorkspaceRewriteTextParams
	if err := decodeParams(operation, &params); err != nil {
		return err
	}
	if pathmap.CompareKey(params.TargetRoot) != pathmap.CompareKey(e.plan.Target) {
		return fmt.Errorf("workspace rewrite target does not match plan")
	}
	manifest := map[string]model.FileEntry{}
	for _, entry := range e.plan.Workspace.Files {
		manifest[filepath.ToSlash(entry.Path)] = entry
	}
	type rewriteFile struct {
		path        string
		entry       model.FileEntry
		hardlinkKey string
	}
	files := make([]rewriteFile, 0, len(params.RelativePaths))
	for _, rel := range params.RelativePaths {
		path, err := joinRelative(params.TargetRoot, rel)
		if err != nil {
			return err
		}
		entry, ok := manifest[filepath.ToSlash(rel)]
		if !ok {
			return fmt.Errorf("rewrite path is absent from workspace manifest: %s", rel)
		}
		hardlinkKey := ""
		if entry.InternalRefs > 1 && entry.FileID != "" {
			hardlinkKey = entry.FileID
		}
		sha, err := digest.File(path)
		if err != nil {
			return err
		}
		if sha != entry.SHA256 {
			return fmt.Errorf("workspace file changed before generated-path rewrite: %s", path)
		}
		files = append(files, rewriteFile{path: path, entry: entry, hardlinkKey: hardlinkKey})
	}
	// Hardlink peers share an inode, so every backup must be captured before the first write.
	for _, file := range files {
		if err := e.addBackup(step, file.path, nil); err != nil {
			return err
		}
	}

	rewrittenHardlinks := map[string]string{}
	for _, file := range files {
		if expectedSHA, alreadyRewritten := rewrittenHardlinks[file.hardlinkKey]; file.hardlinkKey != "" && alreadyRewritten {
			if got, err := digest.File(file.path); err != nil {
				return err
			} else if got != expectedSHA {
				return fmt.Errorf("hardlink peer changed during workspace rewrite: %s", file.path)
			}
			continue
		}
		data, err := os.ReadFile(file.path)
		if err != nil {
			return err
		}
		rewritten, count := pathmap.RewriteText(data, params.OldRoot, params.NewRoot)
		if count == 0 {
			return fmt.Errorf("expected generated path reference is no longer present: %s", file.path)
		}
		if file.hardlinkKey != "" {
			if err := fsops.WriteFileInPlace(file.path, rewritten); err != nil {
				return err
			}
			rewrittenHardlinks[file.hardlinkKey] = digest.Bytes(rewritten)
		} else if err := fsops.WriteFileAtomic(file.path, rewritten, fs.FileMode(file.entry.Mode)); err != nil {
			return err
		}
	}
	return nil
}

func (e *executor) applyClaudeSession(operation model.Operation, step *model.StepRecord) error {
	var params operations.ClaudeSessionParams
	if err := decodeParams(operation, &params); err != nil {
		return err
	}
	sha, err := digest.File(params.SourceFile)
	if err != nil {
		return err
	}
	if sha != params.BeforeSHA256 {
		return fmt.Errorf("Claude session changed since scan: %s", params.SourceFile)
	}
	if err := e.addBackup(step, params.SourceFile, nil); err != nil {
		return err
	}
	if err := e.addBackup(step, params.TargetFile, nil); err != nil {
		return err
	}
	if params.SourceSidecar != "" {
		if err := e.addBackup(step, params.SourceSidecar, nil); err != nil {
			return err
		}
		if err := e.addBackup(step, params.TargetSidecar, nil); err != nil {
			return err
		}
	}
	data, err := os.ReadFile(params.SourceFile)
	if err != nil {
		return err
	}
	rewritten, count, err := claude.RewriteSessionExcept(data, params.OldRoot, params.NewRoot, params.ExcludedRoots)
	if err != nil {
		return err
	}
	if count != params.ExpectedRewrites {
		return fmt.Errorf("Claude session rewrite count changed: got %d, want %d", count, params.ExpectedRewrites)
	}
	mode := fileMode(params.SourceFile, 0o600)
	if pathmap.CompareKey(params.SourceFile) == pathmap.CompareKey(params.TargetFile) {
		if err := fsops.WriteFileAtomic(params.SourceFile, rewritten, mode); err != nil {
			return err
		}
	} else {
		if err := fsops.WriteFileAtomic(params.TargetFile, rewritten, mode); err != nil {
			return err
		}
	}
	if params.SourceSidecar != "" && pathmap.CompareKey(params.SourceSidecar) != pathmap.CompareKey(params.TargetSidecar) {
		if err := fsops.CopyPath(params.SourceSidecar, params.TargetSidecar); err != nil {
			return err
		}
	}
	return nil
}

func (e *executor) applyClaudeMemory(operation model.Operation, step *model.StepRecord) error {
	var params operations.ClaudeMemoryParams
	if err := decodeParams(operation, &params); err != nil {
		return err
	}
	if err := e.addBackup(step, params.SourceDir, nil); err != nil {
		return err
	}
	if err := e.addBackup(step, params.TargetDir, nil); err != nil {
		return err
	}
	if pathmap.CompareKey(params.SourceDir) == pathmap.CompareKey(params.TargetDir) {
		return nil
	}
	return fsops.CopyPath(params.SourceDir, params.TargetDir)
}

func (e *executor) applyCodexRollout(operation model.Operation, step *model.StepRecord) error {
	var params operations.CodexRolloutParams
	if err := decodeParams(operation, &params); err != nil {
		return err
	}
	if err := verifyFileAndAliases(params.Primary, params.Aliases, params.BeforeSHA256); err != nil {
		return err
	}
	if err := e.addBackup(step, params.Primary, params.Aliases); err != nil {
		return err
	}
	data, err := os.ReadFile(params.Primary)
	if err != nil {
		return err
	}
	rewritten, count, err := codex.RewriteRolloutExcept(data, params.OldRoot, params.NewRoot, params.ExcludedRoots)
	if err != nil {
		return err
	}
	if count != params.ExpectedRewrites {
		return fmt.Errorf("Codex rollout rewrite count changed: got %d, want %d", count, params.ExpectedRewrites)
	}
	if err := fsops.WriteFileInPlace(params.Primary, rewritten); err != nil {
		return err
	}
	newSHA := digest.Bytes(rewritten)
	return verifyFileAndAliases(params.Primary, params.Aliases, newSHA)
}

func (e *executor) applyCodexGlobalState(operation model.Operation, step *model.StepRecord) error {
	var params operations.CodexGlobalStateParams
	if err := decodeParams(operation, &params); err != nil {
		return err
	}
	if err := verifyFileAndAliases(params.Path, params.Aliases, params.BeforeSHA256); err != nil {
		return err
	}
	if err := e.addBackup(step, params.Path, params.Aliases); err != nil {
		return err
	}
	data, err := os.ReadFile(params.Path)
	if err != nil {
		return err
	}
	rewritten, count, err := codex.RewriteGlobalStateExcept(data, params.OldRoot, params.NewRoot, params.ExcludedRoots)
	if err != nil {
		return err
	}
	if count != params.ExpectedRewrites {
		return fmt.Errorf("Codex global-state rewrite count changed: got %d, want %d", count, params.ExpectedRewrites)
	}
	if err := fsops.WriteFileInPlace(params.Path, rewritten); err != nil {
		return err
	}
	return verifyFileAndAliases(params.Path, params.Aliases, digest.Bytes(rewritten))
}

func (e *executor) applyCodexSQLite(ctx context.Context, operation model.Operation, step *model.StepRecord) error {
	var params operations.CodexSQLiteParams
	if err := decodeParams(operation, &params); err != nil {
		return err
	}
	expected := map[string]string{}
	for _, file := range params.BeforeFiles {
		expected[pathmap.CompareKey(file.Path)] = file.SHA256
	}
	for _, path := range []string{params.Path, params.Path + "-wal", params.Path + "-shm"} {
		want := expected[pathmap.CompareKey(path)]
		if want == "" {
			want = "absent"
		}
		got, err := digest.Path(path)
		if err != nil {
			return err
		}
		if got != want {
			return fmt.Errorf("Codex SQLite file changed since scan: %s", path)
		}
		if err := e.addBackup(step, path, nil); err != nil {
			return err
		}
	}
	rows := make([]sqlitestate.ThreadRow, 0, len(params.Rows))
	for _, row := range params.Rows {
		rows = append(rows, sqlitestate.ThreadRow{ID: row.ID, OldCWD: row.OldCWD, NewCWD: row.NewCWD})
	}
	if err := sqlitestate.UpdateThreadRows(ctx, params.Path, rows); err != nil {
		return err
	}
	return sqlitestate.VerifyThreadRows(ctx, params.Path, rows, false)
}

func (e *executor) applyKimiSession(operation model.Operation, step *model.StepRecord) error {
	var params operations.KimiSessionParams
	if err := decodeParams(operation, &params); err != nil {
		return err
	}
	before, err := digest.Path(params.SourceDir)
	if err != nil {
		return err
	}
	if before != params.BeforeDigest {
		return fmt.Errorf("KimiCode session changed since scan: %s", params.SourceDir)
	}
	if err := e.addBackup(step, params.SourceDir, nil); err != nil {
		return err
	}
	if err := e.addBackup(step, params.TargetDir, nil); err != nil {
		return err
	}
	if pathmap.CompareKey(params.SourceDir) == pathmap.CompareKey(params.TargetDir) {
		return fmt.Errorf("KimiCode source and target session directories are identical")
	}
	if err := fsops.CopyPath(params.SourceDir, params.TargetDir); err != nil {
		return err
	}
	statePath := filepath.Join(params.TargetDir, "state.json")
	count := 0
	if data, err := os.ReadFile(statePath); err == nil {
		rewritten, rewrites, err := kimi.RewriteStateExcept(data, params.OldRoot, params.NewRoot, params.ExcludedRoots)
		if err != nil {
			return err
		}
		count = rewrites
		if rewrites > 0 {
			if err := fsops.WriteFileAtomic(statePath, rewritten, fileMode(statePath, 0o600)); err != nil {
				return err
			}
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	if count != params.ExpectedRewrites {
		return fmt.Errorf("KimiCode state rewrite count changed: got %d, want %d", count, params.ExpectedRewrites)
	}
	return nil
}

func (e *executor) applyKimiRegistry(operation model.Operation, step *model.StepRecord) error {
	var params operations.KimiRegistryParams
	if err := decodeParams(operation, &params); err != nil {
		return err
	}
	if err := verifyDigest(params.RegistryPath, params.BeforeRegistrySHA256); err != nil {
		return err
	}
	if err := e.addBackup(step, params.RegistryPath, nil); err != nil {
		return err
	}
	var data []byte
	if params.BeforeRegistrySHA256 != "absent" {
		var err error
		data, err = os.ReadFile(params.RegistryPath)
		if err != nil {
			return err
		}
	}
	var rewritten []byte
	var err error
	switch params.Format {
	case kimi.FormatLegacy:
		rewritten, _, err = kimi.RewriteLegacyRegistry(data, params.Mappings)
	case kimi.FormatV2:
		rewritten, _, err = kimi.RewriteV2Registry(data, params.Mappings, time.Now().UTC())
	default:
		return fmt.Errorf("unsupported KimiCode registry format: %s", params.Format)
	}
	if err != nil {
		return err
	}
	if err := fsops.WriteFileAtomic(params.RegistryPath, rewritten, fileMode(params.RegistryPath, 0o600)); err != nil {
		return err
	}
	if params.IndexPath == "" {
		return nil
	}
	if err := verifyDigest(params.IndexPath, params.BeforeIndexSHA256); err != nil {
		return err
	}
	if err := e.addBackup(step, params.IndexPath, nil); err != nil {
		return err
	}
	var indexData []byte
	if params.BeforeIndexSHA256 != "absent" {
		indexData, err = os.ReadFile(params.IndexPath)
		if err != nil {
			return err
		}
	}
	indexData, appended, err := kimi.AppendIndex(indexData, params.IndexRecords)
	if err != nil {
		return err
	}
	if appended > 0 || params.BeforeIndexSHA256 != "absent" {
		if err := fsops.WriteFileAtomic(params.IndexPath, indexData, fileMode(params.IndexPath, 0o600)); err != nil {
			return err
		}
	}
	return nil
}

func decodeParams(operation model.Operation, value any) error {
	if len(operation.Params) == 0 {
		return fmt.Errorf("operation %s has empty params", operation.ID)
	}
	if err := json.Unmarshal(operation.Params, value); err != nil {
		return fmt.Errorf("decode operation %s params: %w", operation.ID, err)
	}
	return nil
}

func joinRelative(root, rel string) (string, error) {
	clean := filepath.Clean(filepath.FromSlash(strings.TrimSpace(rel)))
	if clean == "." || filepath.IsAbs(clean) || clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("path is not a safe workspace-relative path: %q", rel)
	}
	path := filepath.Join(root, clean)
	if relation := pathmap.RelationTo(path, root, ""); relation != pathmap.UnderSource {
		return "", fmt.Errorf("path escapes workspace: %q", rel)
	}
	return path, nil
}

func fileMode(path string, fallback fs.FileMode) fs.FileMode {
	if info, err := os.Stat(path); err == nil {
		return info.Mode()
	}
	return fallback
}

func verifyFileAndAliases(primary string, aliases []string, expected string) error {
	for _, path := range append([]string{primary}, aliases...) {
		sha, err := digest.File(path)
		if err != nil {
			return err
		}
		if sha != expected {
			return fmt.Errorf("file changed since scan or alias diverged: %s", path)
		}
	}
	return nil
}

func verifyDigest(path, expected string) error {
	got, err := digest.Path(path)
	if err != nil {
		return err
	}
	if got != expected {
		return fmt.Errorf("path changed since scan: %s", path)
	}
	return nil
}
