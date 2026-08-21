package bundle

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/LumePure/aw-mover/internal/agents"
	"github.com/LumePure/aw-mover/internal/agents/claude"
	"github.com/LumePure/aw-mover/internal/agents/codex"
	"github.com/LumePure/aw-mover/internal/agents/kimi"
	"github.com/LumePure/aw-mover/internal/digest"
	"github.com/LumePure/aw-mover/internal/fsops"
	"github.com/LumePure/aw-mover/internal/jsonlines"
	"github.com/LumePure/aw-mover/internal/jsonx"
	"github.com/LumePure/aw-mover/internal/operations"
	"github.com/LumePure/aw-mover/internal/pathmap"
	"github.com/LumePure/aw-mover/internal/processcheck"
	"github.com/LumePure/aw-mover/internal/sqlitestate"
	"github.com/LumePure/aw-mover/internal/state"
)

type restoreRecord struct {
	Path       string `json:"path"`
	BackupPath string `json:"backupPath,omitempty"`
	Existed    bool   `json:"existed"`
	Digest     string `json:"digest"`
}

type restoreJournal struct {
	ID        string          `json:"id"`
	State     string          `json:"state"`
	Bundle    string          `json:"bundle"`
	Target    string          `json:"target"`
	CreatedAt time.Time       `json:"createdAt"`
	UpdatedAt time.Time       `json:"updatedAt"`
	Backups   []restoreRecord `json:"backups"`
	Error     string          `json:"error,omitempty"`
}

type restoreTransaction struct {
	dir     string
	journal restoreJournal
	seen    map[string]struct{}
}

type restoredEntry struct {
	Entry       Entry
	Destination string
	Imported    bool
}

func Import(ctx context.Context, options ImportOptions) (report ImportReport, returnErr error) {
	bundlePath, err := filepath.Abs(options.Bundle)
	if err != nil {
		return report, err
	}
	target, err := pathmap.CleanInput(options.Target)
	if err != nil {
		return report, fmt.Errorf("target: %w", err)
	}
	if info, err := os.Stat(target); err != nil {
		return report, fmt.Errorf("inspect target workspace: %w", err)
	} else if !info.IsDir() {
		return report, fmt.Errorf("target workspace is not a directory: %s", target)
	}
	mode := options.Mode
	if mode == "" {
		mode = ConflictSkip
	}
	if mode != ConflictSkip && mode != ConflictKeepLocal && mode != ConflictOverwrite {
		return report, fmt.Errorf("unsupported conflict mode %q", mode)
	}
	manifest, err := verifyAndExtract(bundlePath, "")
	if err != nil {
		return report, err
	}
	if pathmap.CompareKey(manifest.SourceWorkspace) != pathmap.CompareKey(target) {
		var unsafe []string
		for _, entry := range manifest.Entries {
			if !entry.PathMappingSafe {
				label := entry.ID
				if entry.SessionID != "" {
					label = entry.Agent + ":" + entry.SessionID
				}
				unsafe = append(unsafe, label)
			}
		}
		if len(unsafe) > 0 {
			sort.Strings(unsafe)
			return report, fmt.Errorf("bundle contains unresolved absolute-path fields; cross-path restore is unsafe: %s", strings.Join(unsafe, ", "))
		}
	}
	if !options.SkipProcessCheck {
		if err := processcheck.EnsureAgentsStopped(); err != nil {
			return report, err
		}
	}

	tx, err := newRestoreTransaction(bundlePath, target)
	if err != nil {
		return report, err
	}
	report = ImportReport{Bundle: bundlePath, Target: target, Mode: mode, Transaction: filepath.Join(tx.dir, "restore.json")}
	staging := filepath.Join(tx.dir, "staging")
	defer func() { _ = fsops.SafeRemove(staging) }()
	if _, err := verifyAndExtract(bundlePath, staging); err != nil {
		tx.fail(err)
		return report, err
	}
	report.Verified = true

	mutated := false
	defer func() {
		if returnErr == nil || !mutated {
			return
		}
		if rollbackErr := tx.rollback(); rollbackErr != nil {
			returnErr = fmt.Errorf("%w; restore rollback failed: %v", returnErr, rollbackErr)
		}
		report.RolledBack = true
	}()

	var restored []restoredEntry
	for _, entry := range manifest.Entries {
		destinations, err := entryDestinations(entry, manifest.Homes, options.Agents, target)
		if err != nil {
			return report, err
		}
		if len(destinations) == 0 {
			return report, fmt.Errorf("bundle entry %s has no restorable destination", entry.ID)
		}
		primary := destinations[0]
		action, reason, err := conflictAction(primary, entry, mode)
		if err != nil {
			return report, err
		}
		item := ImportItem{EntryID: entry.ID, Agent: entry.Agent, SessionID: entry.SessionID, Destination: primary, Action: action, Reason: reason}
		if action == "skip" {
			report.Skipped++
			report.Items = append(report.Items, item)
			restored = append(restored, restoredEntry{Entry: entry, Destination: primary})
			continue
		}
		mutated = true
		if err := installEntry(tx, staging, manifest.SourceWorkspace, target, entry, primary); err != nil {
			return report, err
		}
		for _, alias := range destinations[1:] {
			aliasAction, _, err := conflictAction(alias, entry, mode)
			if err != nil {
				return report, err
			}
			if aliasAction == "skip" {
				report.Warnings = append(report.Warnings, "kept existing alias: "+alias)
				continue
			}
			if err := tx.backup(alias); err != nil {
				return report, err
			}
			if err := removeIfExists(alias); err != nil {
				return report, err
			}
			if err := os.MkdirAll(filepath.Dir(alias), 0o700); err != nil {
				return report, err
			}
			if err := os.Link(primary, alias); err != nil {
				if err := fsops.CopyPath(primary, alias); err != nil {
					return report, fmt.Errorf("restore alias %s: %w", alias, err)
				}
			}
		}
		report.Imported++
		report.Items = append(report.Items, item)
		restored = append(restored, restoredEntry{Entry: entry, Destination: primary, Imported: true})
	}

	indexCount, warnings, err := updateIndexes(ctx, tx, restored, manifest, options.Agents, target)
	if err != nil {
		return report, err
	}
	if indexCount > 0 {
		mutated = true
	}
	report.Indexes = indexCount
	report.Warnings = append(report.Warnings, warnings...)
	tx.journal.State = "completed"
	tx.journal.UpdatedAt = time.Now().UTC()
	if err := tx.save(); err != nil {
		return report, err
	}
	return report, nil
}

func ImportFull(ctx context.Context, options FullImportOptions) (report FullImportReport, returnErr error) {
	bundlePath, err := filepath.Abs(options.Bundle)
	if err != nil {
		return report, err
	}
	manifest, err := verifyAndExtract(bundlePath, "")
	if err != nil {
		return report, err
	}
	if manifest.Scope != ScopeFullAgentState {
		return report, fmt.Errorf("bundle is not a full agent-state bundle")
	}
	mappings, err := normalizeMappings(options.Mappings)
	if err != nil {
		return report, err
	}
	if len(mappings) == 0 {
		mappings, err = normalizeMappings(manifest.Mappings)
		if err != nil {
			return report, err
		}
	}
	if options.Mode == "" {
		options.Mode = ConflictSkip
	}
	if options.Mode != ConflictSkip && options.Mode != ConflictKeepLocal && options.Mode != ConflictOverwrite {
		return report, fmt.Errorf("unsupported conflict mode %q", options.Mode)
	}
	if !options.SkipProcessCheck {
		if err := processcheck.EnsureAgentsStopped(); err != nil {
			return report, err
		}
	}
	tx, err := newRestoreTransaction(bundlePath, "full-agent-state")
	if err != nil {
		return report, err
	}
	report = FullImportReport{Bundle: bundlePath, Transaction: filepath.Join(tx.dir, "restore.json")}
	staging := filepath.Join(tx.dir, "staging")
	defer func() { _ = fsops.SafeRemove(staging) }()
	if _, err := verifyAndExtract(bundlePath, staging); err != nil {
		tx.fail(err)
		return report, err
	}
	report.Verified = true
	mutated := false
	defer func() {
		if returnErr == nil || !mutated {
			return
		}
		if rollbackErr := tx.rollback(); rollbackErr != nil {
			returnErr = fmt.Errorf("%w; restore rollback failed: %v", returnErr, rollbackErr)
		}
		report.RolledBack = true
	}()

	entries := append([]Entry(nil), manifest.Entries...)
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].Type == entries[j].Type {
			return entries[i].ID < entries[j].ID
		}
		return entries[i].Type < entries[j].Type
	})
	for _, entry := range entries {
		destinations, err := fullEntryDestinations(entry, manifest.Homes, options.Agents, mappings)
		if err != nil {
			return report, err
		}
		if len(destinations) == 0 {
			return report, fmt.Errorf("bundle entry %s has no restorable destination", entry.ID)
		}
		primary := destinations[0]
		action, reason, err := conflictAction(primary, entry, options.Mode)
		if err != nil {
			return report, err
		}
		item := ImportItem{EntryID: entry.ID, Agent: entry.Agent, SessionID: entry.SessionID, Destination: primary, Action: action, Reason: reason}
		if action == "skip" {
			report.Skipped++
			report.Items = append(report.Items, item)
			continue
		}
		mutated = true
		if err := installFullEntry(tx, staging, entry, primary, mappings); err != nil {
			return report, err
		}
		for _, alias := range destinations[1:] {
			aliasAction, _, err := conflictAction(alias, entry, options.Mode)
			if err != nil {
				return report, err
			}
			if aliasAction == "skip" {
				report.Warnings = append(report.Warnings, "kept existing alias: "+alias)
				continue
			}
			if err := tx.backup(alias); err != nil {
				return report, err
			}
			if err := removeIfExists(alias); err != nil {
				return report, err
			}
			if err := os.MkdirAll(filepath.Dir(alias), 0o700); err != nil {
				return report, err
			}
			if err := fsops.CopyPath(primary, alias); err != nil {
				return report, fmt.Errorf("restore alias %s: %w", alias, err)
			}
		}
		report.Imported++
		report.Files += len(entry.Artifacts)
		report.Items = append(report.Items, item)
	}
	updated, warnings, err := rewriteFullIndexes(ctx, tx, options.Agents, mappings)
	if err != nil {
		return report, err
	}
	if updated > 0 {
		mutated = true
	}
	report.Files += updated
	report.Warnings = append(report.Warnings, warnings...)
	tx.journal.State = "completed"
	tx.journal.UpdatedAt = time.Now().UTC()
	if err := tx.save(); err != nil {
		return report, err
	}
	return report, nil
}

func normalizeMappings(values []PathMapping) ([]PathMapping, error) {
	result := make([]PathMapping, 0, len(values))
	seen := map[string]struct{}{}
	for _, value := range values {
		source, err := pathmap.CleanInput(value.Source)
		if err != nil {
			return nil, fmt.Errorf("mapping source: %w", err)
		}
		target, err := pathmap.CleanInput(value.Target)
		if err != nil {
			return nil, fmt.Errorf("mapping target: %w", err)
		}
		key := pathmap.CompareKey(source) + "\x00" + pathmap.CompareKey(target)
		if _, exists := seen[key]; exists {
			continue
		}
		seen[key] = struct{}{}
		result = append(result, PathMapping{Source: source, Target: target})
	}
	return result, nil
}

func mappedWorkspace(root string, mappings []PathMapping) string {
	for _, mapping := range mappings {
		if target, changed := pathmap.RewritePrefix(root, mapping.Source, mapping.Target); changed {
			return target
		}
	}
	return root
}

func fullEntryDestinations(entry Entry, homes []Home, options agents.Options, mappings []PathMapping) ([]string, error) {
	var result []string
	seen := map[string]struct{}{}
	locations := append([]Location(nil), entry.Locations...)
	for _, location := range locations {
		sourceHome, ok := findHome(homes, location.HomeID)
		if !ok {
			return nil, fmt.Errorf("entry %s references unknown home %s", entry.ID, location.HomeID)
		}
		home, err := targetHome(sourceHome, options)
		if err != nil {
			return nil, err
		}
		var destination string
		workspace := mappedWorkspace(entry.WorkspaceRoot, mappings)
		switch entry.Agent {
		case "claude":
			if entry.Kind == "session" || entry.Kind == "session-sidecar" || entry.Kind == "project-memory" {
				bucket := ""
				if workspace != "" {
					bucket = pathmap.EncodeClaudeBucket(workspace)
				} else {
					rel := filepath.FromSlash(location.RelativePath)
					parts := strings.Split(filepath.ToSlash(rel), "/")
					if len(parts) >= 2 && parts[0] == "projects" {
						bucket = parts[1]
					}
				}
				if bucket == "" {
					return nil, fmt.Errorf("Claude entry %s has no project bucket", entry.ID)
				}
				base := filepath.Base(filepath.FromSlash(location.RelativePath))
				destination = filepath.Join(home, "projects", bucket, base)
			} else {
				return nil, fmt.Errorf("unsupported Claude full entry kind %s", entry.Kind)
			}
		case "codex":
			if !safeRelative(location.RelativePath) {
				return nil, fmt.Errorf("unsafe Codex relative path %q", location.RelativePath)
			}
			destination = filepath.Join(home, filepath.FromSlash(location.RelativePath))
		case "kimicode":
			if entry.Kind == "session-v2" || entry.Kind == "session-legacy" {
				workspaceID := entry.SourceWorkspaceID
				if workspace != "" {
					workspaceID = pathmap.EncodeKimiWorkspace(workspace)
					if entry.Kind == "session-legacy" {
						workspaceID = pathmap.EncodeKimiLegacyWorkspace(workspace)
					}
				}
				destination = filepath.Join(home, "sessions", workspaceID, entry.SessionID)
			} else if safeRelative(location.RelativePath) {
				destination = filepath.Join(home, filepath.FromSlash(location.RelativePath))
			} else {
				return nil, fmt.Errorf("unsafe KimiCode relative path %q", location.RelativePath)
			}
		default:
			return nil, fmt.Errorf("unsupported bundle agent %s", entry.Agent)
		}
		if err := validateDestination(home, destination); err != nil {
			return nil, err
		}
		key := pathmap.CompareKey(destination)
		if _, exists := seen[key]; !exists {
			seen[key] = struct{}{}
			result = append(result, destination)
		}
	}
	return result, nil
}

func installFullEntry(tx *restoreTransaction, staging string, entry Entry, destination string, mappings []PathMapping) error {
	payload := filepath.Join(staging, filepath.FromSlash(entry.PayloadRoot))
	if entry.Type == "file" {
		payload = filepath.Join(payload, "content")
	}
	if err := tx.backup(destination); err != nil {
		return err
	}
	stage := filepath.Join(filepath.Dir(destination), "."+filepath.Base(destination)+"."+tx.journal.ID+".staging")
	if err := removeIfExists(stage); err != nil {
		return err
	}
	defer func() { _ = fsops.SafeRemove(stage) }()
	if entry.Type == "file" {
		data, err := os.ReadFile(payload)
		if err != nil {
			return err
		}
		data, err = rewriteFullFile(data, entry, mappings)
		if err != nil {
			return err
		}
		if err := fsops.WriteFileAtomic(stage, data, fs.FileMode(entry.Mode)); err != nil {
			return err
		}
	} else if err := fsops.CopyPath(payload, stage); err != nil {
		return err
	} else if entry.Agent == "kimicode" && strings.HasPrefix(entry.Kind, "session-") {
		if err := rewriteKimiSessionDirectory(stage, mappings); err != nil {
			return err
		}
	}
	if err := removeIfExists(destination); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(destination), 0o700); err != nil {
		return err
	}
	return os.Rename(stage, destination)
}

func rewriteFullFile(data []byte, entry Entry, mappings []PathMapping) ([]byte, error) {
	var err error
	for _, mapping := range mappings {
		switch {
		case entry.Agent == "claude" && entry.Kind == "session":
			data, _, err = claude.RewriteSession(data, mapping.Source, mapping.Target)
		case entry.Agent == "codex" && entry.Kind == "rollout":
			data, _, err = codex.RewriteRollout(data, mapping.Source, mapping.Target)
		case entry.Agent == "codex" && entry.Kind == "store" && filepath.Base(entry.Locations[0].RelativePath) == ".codex-global-state.json":
			data, _, err = codex.RewriteGlobalState(data, mapping.Source, mapping.Target)
		case entry.Agent == "kimicode" && entry.Kind == "events":
			data, _ = pathmap.RewriteText(data, mapping.Source, mapping.Target)
		case entry.Agent == "kimicode" && entry.Kind == "store":
			data, err = rewriteKimiStore(data, entry, mapping)
		}
		if err != nil {
			return nil, err
		}
	}
	return data, nil
}

func rewriteKimiSessionDirectory(root string, mappings []PathMapping) error {
	statePath := filepath.Join(root, "state.json")
	data, err := os.ReadFile(statePath)
	if os.IsNotExist(err) {
		return nil
	} else if err != nil {
		return err
	}
	for _, mapping := range mappings {
		data, _, err = kimi.RewriteState(data, mapping.Source, mapping.Target)
		if err != nil {
			return err
		}
	}
	return fsops.WriteFileAtomic(statePath, data, fileMode(statePath, 0o600))
}

func rewriteKimiStore(data []byte, entry Entry, mapping PathMapping) ([]byte, error) {
	name := filepath.Base(entry.Locations[0].RelativePath)
	oldV2 := pathmap.EncodeKimiWorkspace(mapping.Source)
	newV2 := pathmap.EncodeKimiWorkspace(mapping.Target)
	oldLegacy := pathmap.EncodeKimiLegacyWorkspace(mapping.Source)
	newLegacy := pathmap.EncodeKimiLegacyWorkspace(mapping.Target)
	workspaceMapping := operations.KimiWorkspaceMapping{OldRoot: mapping.Source, NewRoot: mapping.Target, OldWorkspaceIDs: []string{oldV2, oldLegacy}, NewWorkspaceID: newV2}
	switch name {
	case "workspaces.json":
		rewritten, _, err := kimi.RewriteV2Registry(data, []operations.KimiWorkspaceMapping{workspaceMapping}, time.Now().UTC())
		return rewritten, err
	case "kimi.json":
		rewritten, _, err := kimi.RewriteLegacyRegistry(data, []operations.KimiWorkspaceMapping{{OldRoot: mapping.Source, NewRoot: mapping.Target, OldWorkspaceIDs: []string{oldLegacy}, NewWorkspaceID: newLegacy}})
		return rewritten, err
	case "session_index.jsonl":
		rewritten, _, err := kimi.RewriteIndex(data, []operations.KimiWorkspaceMapping{workspaceMapping}, "", "")
		return rewritten, err
	default:
		return data, nil
	}
}

func rewriteFullIndexes(ctx context.Context, tx *restoreTransaction, options agents.Options, mappings []PathMapping) (int, []string, error) {
	updated := 0
	var warnings []string
	for _, home := range options.CodexHomes {
		database := filepath.Join(home, "state_5.sqlite")
		if _, err := os.Stat(database); os.IsNotExist(err) {
			continue
		} else if err != nil {
			return updated, warnings, err
		}
		for _, path := range []string{database, database + "-wal", database + "-shm"} {
			if err := tx.backup(path); err != nil {
				return updated, warnings, err
			}
		}
		for _, mapping := range mappings {
			rows, err := sqlitestate.FindThreadRows(ctx, database, mapping.Source, mapping.Target)
			if err != nil {
				warnings = append(warnings, fmt.Sprintf("Codex SQLite scan skipped for %s: %v", database, err))
				continue
			}
			if len(rows) == 0 {
				continue
			}
			if err := sqlitestate.UpdateThreadRows(ctx, database, rows); err != nil {
				return updated, warnings, err
			}
			updated++
		}
	}
	return updated, warnings, nil
}

func entryDestinations(entry Entry, homes []Home, options agents.Options, target string) ([]string, error) {
	locations := append([]Location(nil), entry.Locations...)
	sort.SliceStable(locations, func(i, j int) bool {
		left, _ := findHome(homes, locations[i].HomeID)
		right, _ := findHome(homes, locations[j].HomeID)
		if left.Agent == "codex" && left.Flavor != right.Flavor {
			return left.Flavor == "user"
		}
		return false
	})
	var result []string
	seen := map[string]struct{}{}
	for _, location := range locations {
		sourceHome, ok := findHome(homes, location.HomeID)
		if !ok {
			return nil, fmt.Errorf("entry %s references unknown home %s", entry.ID, location.HomeID)
		}
		home, err := targetHome(sourceHome, options)
		if err != nil {
			if len(result) > 0 {
				continue
			}
			return nil, err
		}
		var destination string
		switch entry.Agent {
		case "claude":
			bucket := filepath.Join(home, "projects", pathmap.EncodeClaudeBucket(target))
			switch entry.Kind {
			case "session":
				destination = filepath.Join(bucket, entry.SessionID+".jsonl")
			case "session-sidecar":
				destination = filepath.Join(bucket, entry.SessionID)
			case "project-memory":
				destination = filepath.Join(bucket, "memory")
			default:
				return nil, fmt.Errorf("unsupported Claude bundle entry kind %s", entry.Kind)
			}
		case "codex":
			if !safeRelative(location.RelativePath) {
				return nil, fmt.Errorf("unsafe Codex relative path %q", location.RelativePath)
			}
			destination = filepath.Join(home, filepath.FromSlash(location.RelativePath))
		case "kimicode":
			workspaceID := pathmap.EncodeKimiWorkspace(target)
			if entry.Format == kimi.FormatLegacy {
				workspaceID = pathmap.EncodeKimiLegacyWorkspace(target)
			}
			destination = filepath.Join(home, "sessions", workspaceID, entry.SessionID)
		default:
			return nil, fmt.Errorf("unsupported bundle agent %s", entry.Agent)
		}
		if err := validateDestination(home, destination); err != nil {
			return nil, err
		}
		key := pathmap.CompareKey(destination)
		if _, exists := seen[key]; !exists {
			seen[key] = struct{}{}
			result = append(result, destination)
		}
	}
	return result, nil
}

func installEntry(tx *restoreTransaction, staging, sourceWorkspace, targetWorkspace string, entry Entry, destination string) error {
	payload := filepath.Join(staging, filepath.FromSlash(entry.PayloadRoot))
	if entry.Type == "file" {
		payload = filepath.Join(payload, "content")
	}
	if err := tx.backup(destination); err != nil {
		return err
	}
	stage := filepath.Join(filepath.Dir(destination), "."+filepath.Base(destination)+"."+tx.journal.ID+".staging")
	if err := removeIfExists(stage); err != nil {
		return err
	}
	defer func() { _ = fsops.SafeRemove(stage) }()
	if entry.Type == "file" {
		data, err := os.ReadFile(payload)
		if err != nil {
			return err
		}
		if pathmap.CompareKey(sourceWorkspace) != pathmap.CompareKey(targetWorkspace) {
			switch entry.Agent {
			case "claude":
				if entry.Kind == "session" {
					data, _, err = claude.RewriteSession(data, sourceWorkspace, targetWorkspace)
				}
			case "codex":
				data, _, err = codex.RewriteRollout(data, sourceWorkspace, targetWorkspace)
			}
			if err != nil {
				return err
			}
		}
		if err := fsops.WriteFileAtomic(stage, data, fs.FileMode(entry.Mode)); err != nil {
			return err
		}
	} else {
		if err := fsops.CopyPath(payload, stage); err != nil {
			return err
		}
		if entry.Agent == "kimicode" && pathmap.CompareKey(sourceWorkspace) != pathmap.CompareKey(targetWorkspace) {
			statePath := filepath.Join(stage, "state.json")
			if data, err := os.ReadFile(statePath); err == nil {
				rewritten, count, err := kimi.RewriteState(data, sourceWorkspace, targetWorkspace)
				if err != nil {
					return err
				}
				if count > 0 {
					if err := fsops.WriteFileAtomic(statePath, rewritten, fileMode(statePath, 0o600)); err != nil {
						return err
					}
				}
			} else if !os.IsNotExist(err) {
				return err
			}
		}
	}
	if err := removeIfExists(destination); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(destination), 0o700); err != nil {
		return err
	}
	if err := os.Rename(stage, destination); err != nil {
		return fmt.Errorf("publish restored entry %s: %w", entry.ID, err)
	}
	return nil
}

func conflictAction(path string, entry Entry, mode ConflictMode) (string, string, error) {
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return "import", "", nil
	}
	if err != nil {
		return "", "", err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return "", "", fmt.Errorf("restore destination is a symlink or junction: %s", path)
	}
	switch mode {
	case ConflictSkip:
		return "skip", "destination already exists", nil
	case ConflictOverwrite:
		return "overwrite", "", nil
	case ConflictKeepLocal:
		latest, err := newestModTime(path)
		if err != nil {
			return "", "", err
		}
		if !latest.Before(entry.UpdatedAt) {
			return "skip", "local entry is newer or the same age", nil
		}
		return "overwrite", "bundle entry is newer", nil
	default:
		return "", "", fmt.Errorf("unsupported conflict mode %q", mode)
	}
}

func newestModTime(path string) (time.Time, error) {
	var latest time.Time
	err := filepath.WalkDir(path, func(current string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.Type()&os.ModeSymlink != 0 {
			return fmt.Errorf("restore destination contains symlink or junction: %s", current)
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if info.ModTime().UTC().After(latest) {
			latest = info.ModTime().UTC()
		}
		return nil
	})
	return latest, err
}

func updateIndexes(ctx context.Context, tx *restoreTransaction, restored []restoredEntry, manifest Manifest, options agents.Options, target string) (int, []string, error) {
	count := 0
	var warnings []string
	for _, item := range restored {
		if item.Entry.SessionID == "" {
			continue
		}
		switch item.Entry.Agent {
		case "codex":
			home := codexHomeForDestination(options.CodexHomes, item.Destination)
			if home == "" {
				return count, warnings, fmt.Errorf("cannot resolve Codex home for %s", item.Destination)
			}
			metadata := codexMetadata{Title: item.Entry.SessionID}
			_ = json.Unmarshal(item.Entry.Metadata, &metadata)
			if err := upsertCodexIndex(tx, home, item.Entry.SessionID, metadata.Title, item.Entry.UpdatedAt); err != nil {
				return count, warnings, err
			}
			count++
			database := filepath.Join(home, "state_5.sqlite")
			if _, err := os.Stat(database); err == nil {
				for _, path := range []string{database, database + "-wal", database + "-shm"} {
					if err := tx.backup(path); err != nil {
						return count, warnings, err
					}
				}
				updated := item.Entry.UpdatedAt
				if updated.IsZero() {
					updated = time.Now().UTC()
				}
				err := sqlitestate.UpsertImportedThread(ctx, database, sqlitestate.ImportedThread{
					ID: item.Entry.SessionID, RolloutPath: item.Destination, CWD: target,
					UpdatedAt: updated.Unix(), Title: metadata.Title, ModelProvider: metadata.ModelProvider, Source: metadata.Source,
				})
				if err != nil {
					warnings = append(warnings, fmt.Sprintf("Codex SQLite visibility update skipped for %s: %v", item.Entry.SessionID, err))
				}
			} else if !os.IsNotExist(err) {
				return count, warnings, err
			}
		}
	}
	kimiCount, err := updateKimiIndexes(tx, restored, manifest, options, target)
	if err != nil {
		return count, warnings, err
	}
	return count + kimiCount, warnings, nil
}

func upsertCodexIndex(tx *restoreTransaction, home, sessionID, title string, updatedAt time.Time) error {
	path := filepath.Join(home, "session_index.jsonl")
	if err := tx.backup(path); err != nil {
		return err
	}
	var data []byte
	if existing, err := os.ReadFile(path); err == nil {
		data = existing
	} else if !os.IsNotExist(err) {
		return err
	}
	if updatedAt.IsZero() {
		updatedAt = time.Now().UTC()
	}
	record, _ := json.Marshal(map[string]any{"id": sessionID, "thread_name": title, "updated_at": updatedAt.Format(time.RFC3339Nano)})
	var output []jsonlines.Line
	found := false
	for _, line := range jsonlines.Split(data) {
		var current map[string]any
		matches := false
		if json.Unmarshal(line.Content, &current) == nil {
			id, _ := current["id"].(string)
			if id == "" {
				id, _ = current["session_id"].(string)
			}
			matches = id == sessionID
		}
		if matches {
			if !found {
				output = append(output, jsonlines.Line{Content: record, Ending: []byte{'\n'}})
				found = true
			}
			continue
		}
		if len(strings.TrimSpace(string(line.Content))) > 0 {
			line.Ending = []byte{'\n'}
			output = append(output, line)
		}
	}
	if !found {
		output = append(output, jsonlines.Line{Content: record, Ending: []byte{'\n'}})
	}
	return fsops.WriteFileAtomic(path, jsonlines.Join(output), fileMode(path, 0o600))
}

func updateKimiIndexes(tx *restoreTransaction, restored []restoredEntry, manifest Manifest, options agents.Options, target string) (int, error) {
	type group struct {
		home    string
		format  string
		oldIDs  map[string]struct{}
		records []operations.KimiIndexRecord
	}
	groups := map[string]*group{}
	for _, item := range restored {
		if item.Entry.Agent != "kimicode" || item.Entry.SessionID == "" {
			continue
		}
		var sourceHome Home
		for _, location := range item.Entry.Locations {
			candidate, ok := findHome(manifest.Homes, location.HomeID)
			if ok {
				sourceHome = candidate
				break
			}
		}
		home, err := targetHome(sourceHome, options)
		if err != nil {
			return 0, err
		}
		key := pathmap.CompareKey(home) + "\x00" + item.Entry.Format
		current := groups[key]
		if current == nil {
			current = &group{home: home, format: item.Entry.Format, oldIDs: map[string]struct{}{}}
			groups[key] = current
		}
		if item.Entry.SourceWorkspaceID != "" {
			current.oldIDs[item.Entry.SourceWorkspaceID] = struct{}{}
		}
		if item.Entry.Format == kimi.FormatV2 {
			current.records = append(current.records, operations.KimiIndexRecord{SessionID: item.Entry.SessionID, SessionDir: item.Destination, WorkDir: target})
		}
	}
	count := 0
	for _, current := range groups {
		if current.format == kimi.FormatLegacy {
			registry := filepath.Join(current.home, "kimi.json")
			if err := tx.backup(registry); err != nil {
				return count, err
			}
			data, err := readOptional(registry)
			if err != nil {
				return count, err
			}
			merged, err := mergeLegacyRegistry(data, target)
			if err != nil {
				return count, err
			}
			if err := fsops.WriteFileAtomic(registry, merged, fileMode(registry, 0o600)); err != nil {
				return count, err
			}
			count++
			continue
		}
		registry := filepath.Join(current.home, "workspaces.json")
		index := filepath.Join(current.home, "session_index.jsonl")
		if err := tx.backup(registry); err != nil {
			return count, err
		}
		if err := tx.backup(index); err != nil {
			return count, err
		}
		registryData, err := readOptional(registry)
		if err != nil {
			return count, err
		}
		newID := pathmap.EncodeKimiWorkspace(target)
		var oldIDs []string
		for id := range current.oldIDs {
			if id != newID {
				oldIDs = append(oldIDs, id)
			}
		}
		sort.Strings(oldIDs)
		mapping := []operations.KimiWorkspaceMapping{{OldRoot: manifest.SourceWorkspace, NewRoot: target, OldWorkspaceIDs: oldIDs, NewWorkspaceID: newID}}
		registryData, _, err = kimi.RewriteV2Registry(registryData, mapping, time.Now().UTC())
		if err != nil {
			return count, err
		}
		if err := fsops.WriteFileAtomic(registry, registryData, fileMode(registry, 0o600)); err != nil {
			return count, err
		}
		indexData, err := readOptional(index)
		if err != nil {
			return count, err
		}
		indexData, _, err = kimi.AppendIndex(indexData, current.records)
		if err != nil {
			return count, err
		}
		if err := fsops.WriteFileAtomic(index, indexData, fileMode(index, 0o600)); err != nil {
			return count, err
		}
		count += 2
	}
	return count, nil
}

func mergeLegacyRegistry(data []byte, target string) ([]byte, error) {
	var value any
	if len(strings.TrimSpace(string(data))) == 0 {
		value = map[string]any{"work_dirs": []any{}}
	} else {
		var err error
		value, err = jsonx.Decode(data)
		if err != nil {
			return nil, err
		}
	}
	doc, ok := value.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("legacy Kimi registry is not an object")
	}
	items, _ := doc["work_dirs"].([]any)
	for _, raw := range items {
		entry, _ := raw.(map[string]any)
		path, _ := entry["path"].(string)
		if pathmap.CompareKey(path) == pathmap.CompareKey(target) {
			encoded, err := jsonx.Encode(doc)
			return append(encoded, '\n'), err
		}
	}
	doc["work_dirs"] = append(items, map[string]any{"path": target})
	encoded, err := jsonx.Encode(doc)
	if err != nil {
		return nil, err
	}
	return append(encoded, '\n'), nil
}

func newRestoreTransaction(bundlePath, target string) (*restoreTransaction, error) {
	id, err := state.NewID("restore")
	if err != nil {
		return nil, err
	}
	dir, err := state.TransactionDir(id)
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	tx := &restoreTransaction{dir: dir, seen: map[string]struct{}{}, journal: restoreJournal{
		ID: id, State: "running", Bundle: bundlePath, Target: target, CreatedAt: now, UpdatedAt: now,
	}}
	if err := tx.save(); err != nil {
		return nil, err
	}
	return tx, nil
}

func (tx *restoreTransaction) backup(path string) error {
	key := pathmap.CompareKey(path)
	if _, exists := tx.seen[key]; exists {
		return nil
	}
	tx.seen[key] = struct{}{}
	record := restoreRecord{Path: path}
	digestValue, err := digest.Path(path)
	if err != nil {
		return err
	}
	record.Digest = digestValue
	if digestValue != "absent" {
		record.Existed = true
		record.BackupPath = filepath.Join(tx.dir, "backups", fmt.Sprintf("%04d", len(tx.journal.Backups)))
		if err := fsops.CopyPath(path, record.BackupPath); err != nil {
			return err
		}
		copied, err := digest.Path(record.BackupPath)
		if err != nil {
			return err
		}
		if copied != digestValue {
			return fmt.Errorf("restore snapshot digest mismatch for %s", path)
		}
	}
	tx.journal.Backups = append(tx.journal.Backups, record)
	tx.journal.UpdatedAt = time.Now().UTC()
	return tx.save()
}

func (tx *restoreTransaction) rollback() error {
	var errors []string
	for index := len(tx.journal.Backups) - 1; index >= 0; index-- {
		record := tx.journal.Backups[index]
		if err := removeIfExists(record.Path); err != nil {
			errors = append(errors, err.Error())
			continue
		}
		if record.Existed {
			if err := fsops.CopyPath(record.BackupPath, record.Path); err != nil {
				errors = append(errors, err.Error())
			}
		}
	}
	tx.journal.State = "rolled-back"
	tx.journal.UpdatedAt = time.Now().UTC()
	if len(errors) > 0 {
		tx.journal.Error = strings.Join(errors, "; ")
	}
	if err := tx.save(); err != nil {
		errors = append(errors, err.Error())
	}
	if len(errors) > 0 {
		return fmt.Errorf("%s", strings.Join(errors, "; "))
	}
	return nil
}

func (tx *restoreTransaction) fail(err error) {
	tx.journal.State = "failed"
	tx.journal.Error = err.Error()
	tx.journal.UpdatedAt = time.Now().UTC()
	_ = tx.save()
}

func (tx *restoreTransaction) save() error {
	return state.WriteJSONAtomic(filepath.Join(tx.dir, "restore.json"), tx.journal)
}

func validateDestination(home, destination string) error {
	relative, err := filepath.Rel(filepath.Clean(home), filepath.Clean(destination))
	if err != nil || !safeRelative(relative) {
		return fmt.Errorf("restore destination escapes agent home: %s", destination)
	}
	current := filepath.Clean(home)
	parts := strings.Split(filepath.Clean(relative), string(filepath.Separator))
	for _, part := range parts[:len(parts)-1] {
		current = filepath.Join(current, part)
		info, err := os.Lstat(current)
		if os.IsNotExist(err) {
			break
		}
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return fmt.Errorf("restore destination parent is not a plain directory: %s", current)
		}
	}
	return nil
}

func codexHomeForDestination(homes []string, destination string) string {
	best := ""
	for _, home := range homes {
		abs, err := filepath.Abs(home)
		if err != nil {
			continue
		}
		rel, err := filepath.Rel(abs, destination)
		if err == nil && safeRelative(rel) && len(abs) > len(best) {
			best = abs
		}
	}
	return best
}

func removeIfExists(path string) error {
	if _, err := os.Lstat(path); os.IsNotExist(err) {
		return nil
	} else if err != nil {
		return err
	}
	return fsops.SafeRemove(path)
}

func readOptional(path string) ([]byte, error) {
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil, nil
	}
	return data, err
}

func fileMode(path string, fallback fs.FileMode) fs.FileMode {
	if info, err := os.Stat(path); err == nil {
		return info.Mode()
	}
	return fallback
}
