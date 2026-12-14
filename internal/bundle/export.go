package bundle

import (
	"archive/zip"
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/LumePure/aw-mover/internal/agents"
	"github.com/LumePure/aw-mover/internal/agentscan"
	"github.com/LumePure/aw-mover/internal/digest"
	"github.com/LumePure/aw-mover/internal/fileid"
	"github.com/LumePure/aw-mover/internal/jsonlines"
	"github.com/LumePure/aw-mover/internal/jsonx"
	"github.com/LumePure/aw-mover/internal/model"
	"github.com/LumePure/aw-mover/internal/operations"
	"github.com/LumePure/aw-mover/internal/pathmap"
	"github.com/LumePure/aw-mover/internal/processcheck"
)

type codexMetadata struct {
	Title         string `json:"title,omitempty"`
	ModelProvider string `json:"modelProvider,omitempty"`
	Source        string `json:"source,omitempty"`
}

func Export(ctx context.Context, options ExportOptions) (ExportReport, error) {
	var report ExportReport
	source, err := pathmap.CleanInput(options.Source)
	if err != nil {
		return report, fmt.Errorf("source: %w", err)
	}
	if info, err := os.Stat(source); err != nil {
		return report, fmt.Errorf("inspect source workspace: %w", err)
	} else if !info.IsDir() {
		return report, fmt.Errorf("source workspace is not a directory: %s", source)
	}
	output, err := filepath.Abs(options.Output)
	if err != nil {
		return report, err
	}
	if _, err := os.Lstat(output); err == nil {
		return report, fmt.Errorf("bundle output already exists: %s", output)
	} else if !os.IsNotExist(err) {
		return report, err
	}

	probeTarget := source + ".awm-portable-target"
	scanned, err := agents.Scan(ctx, source, probeTarget, options.Agents)
	if err != nil {
		return report, err
	}
	homes := buildHomes(scanned.Homes)
	entries, findings, err := collectEntries(scanned.Assets, scanned.Candidates, scanned.Findings, homes, source)
	if err != nil {
		return report, err
	}
	if len(entries) == 0 {
		return report, fmt.Errorf("no Claude Code, Codex, or KimiCode sessions found for %s", source)
	}

	manifest := Manifest{
		Format: Format, Version: Version, CreatedAt: time.Now().UTC(), SourceWorkspace: source,
		Homes: homes, Entries: entries, Findings: findings,
	}
	if err := writeBundle(output, &manifest); err != nil {
		return report, err
	}
	report = ExportReport{
		Path: output, Entries: len(manifest.Entries), Sessions: sessionCount(manifest.Entries),
		Files: manifest.FileCount, Bytes: manifest.TotalBytes, Findings: len(findings), Manifest: manifest,
	}
	return report, nil
}

// ExportFull captures session-bearing agent state without exporting provider
// configuration or credentials. It is intentionally independent of a single
// workspace so sessions opened from the user home or other external folders
// survive a machine reinstall as well.
func ExportFull(ctx context.Context, options FullExportOptions) (FullExportReport, error) {
	var report FullExportReport
	output, err := filepath.Abs(options.Output)
	if err != nil {
		return report, err
	}
	if _, err := os.Lstat(output); err == nil {
		return report, fmt.Errorf("bundle output already exists: %s", output)
	} else if !os.IsNotExist(err) {
		return report, err
	}
	if !options.SkipProcessCheck {
		if err := processcheck.EnsureAgentsStopped(); err != nil {
			return report, err
		}
	}
	probeSource := filepath.Join(os.TempDir(), "awm-full-backup-source")
	probeTarget := filepath.Join(os.TempDir(), "awm-full-backup-target")
	_ = os.RemoveAll(probeSource)
	_ = os.RemoveAll(probeTarget)
	defer os.RemoveAll(probeSource)
	defer os.RemoveAll(probeTarget)
	if err := os.MkdirAll(probeSource, 0o700); err != nil {
		return report, err
	}
	scanned, err := agents.Scan(ctx, probeSource, probeTarget, options.Agents)
	if err != nil {
		return report, err
	}
	homes := buildHomes(scanned.Homes)
	entries, err := collectAllSessionEntries(homes)
	if err != nil {
		return report, err
	}
	if len(entries) == 0 {
		return report, fmt.Errorf("no supported agent session state found")
	}
	manifest := Manifest{
		Format: Format, Version: Version, Scope: ScopeFullAgentState,
		CreatedAt: time.Now().UTC(), Mappings: append([]PathMapping(nil), options.Mappings...),
		Homes: homes, Entries: entries,
	}
	if err := writeBundle(output, &manifest); err != nil {
		return report, err
	}
	report = FullExportReport{Path: output, Entries: len(manifest.Entries), Files: manifest.FileCount, Bytes: manifest.TotalBytes, Manifest: manifest}
	return report, nil
}

func collectAllSessionEntries(homes []Home) ([]Entry, error) {
	var entries []Entry
	seen := map[string]struct{}{}
	for _, home := range homes {
		var part []Entry
		var err error
		switch home.Agent {
		case "claude":
			part, err = collectClaudeFullEntries(home)
		case "codex":
			part, err = collectCodexFullEntries(home, homes)
		case "kimicode":
			part, err = collectKimiFullEntries(home, homes)
		}
		if err != nil {
			return nil, err
		}
		for _, entry := range part {
			if _, exists := seen[entry.ID]; exists {
				continue
			}
			seen[entry.ID] = struct{}{}
			entries = append(entries, entry)
		}
	}
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].Agent == entries[j].Agent {
			return entries[i].ID < entries[j].ID
		}
		return entries[i].Agent < entries[j].Agent
	})
	return entries, nil
}

func collectClaudeFullEntries(home Home) ([]Entry, error) {
	root := filepath.Join(home.SourcePath, "projects")
	if _, err := os.Stat(root); os.IsNotExist(err) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	var entries []Entry
	seenDirs := map[string]struct{}{}
	err := filepath.WalkDir(root, func(path string, item fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if item.IsDir() || !strings.EqualFold(filepath.Ext(path), ".jsonl") {
			if item.IsDir() && filepath.Base(path) == "memory" {
				key := pathmap.CompareKey(path)
				if _, exists := seenDirs[key]; exists {
					return filepath.SkipDir
				}
				seenDirs[key] = struct{}{}
				entry, err := entryFromPath(agentscan.StableID("full-claude-memory", path), "claude", "project-memory", "", "", path, nil, []Home{home})
				if err != nil {
					return err
				}
				entry.PathMappingSafe = true
				entries = append(entries, entry)
				return filepath.SkipDir
			}
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		sessionID := strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
		entry, err := entryFromPath(agentscan.StableID("full-claude-session", path), "claude", "session", sessionID, "", path, nil, []Home{home})
		if err != nil {
			return err
		}
		entry.WorkspaceRoot = firstCWDFromJSONL(data)
		entry.PathMappingSafe = true
		entries = append(entries, entry)
		sidecar := strings.TrimSuffix(path, filepath.Ext(path))
		if info, err := os.Stat(sidecar); err == nil && info.IsDir() {
			side, err := entryFromPath(agentscan.StableID("full-claude-sidecar", sidecar), "claude", "session-sidecar", sessionID, "", sidecar, nil, []Home{home})
			if err != nil {
				return err
			}
			side.WorkspaceRoot = entry.WorkspaceRoot
			side.PathMappingSafe = true
			entries = append(entries, side)
		}
		return nil
	})
	return entries, err
}

func collectCodexFullEntries(home Home, homes []Home) ([]Entry, error) {
	root := filepath.Join(home.SourcePath, "sessions")
	if _, err := os.Stat(root); os.IsNotExist(err) {
		return collectCodexStoreEntries(home, homes)
	} else if err != nil {
		return nil, err
	}
	type group struct{ paths []string }
	groups := map[string]*group{}
	err := filepath.WalkDir(root, func(path string, item fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if item.IsDir() || !strings.EqualFold(filepath.Ext(path), ".jsonl") {
			return nil
		}
		id, _, err := fileid.Read(path)
		if err != nil {
			return err
		}
		if id == "" {
			id = pathmap.CompareKey(path)
		}
		if groups[id] == nil {
			groups[id] = &group{}
		}
		groups[id].paths = append(groups[id].paths, path)
		return nil
	})
	if err != nil {
		return nil, err
	}
	var entries []Entry
	for _, current := range groups {
		sort.Strings(current.paths)
		primary := current.paths[0]
		aliases := current.paths[1:]
		sessionID, updated, metadata, err := inspectCodexRollout(primary)
		if err != nil {
			return nil, err
		}
		entry, err := entryFromPath(agentscan.StableID("full-codex-rollout", primary), "codex", "rollout", sessionID, "", primary, aliases, homes)
		if err != nil {
			return nil, err
		}
		entry.WorkspaceRoot = firstCWDFromCodexRollout(primary)
		entry.Metadata = metadata
		entry.UpdatedAt = updated
		entry.PathMappingSafe = true
		entries = append(entries, entry)
	}
	stores, err := collectCodexStoreEntries(home, homes)
	if err != nil {
		return nil, err
	}
	return append(entries, stores...), nil
}

func collectCodexStoreEntries(home Home, homes []Home) ([]Entry, error) {
	patterns := []string{
		"session_index.jsonl", ".codex-global-state.json", "session_family.json", "history.jsonl",
		"*.sqlite", "*.sqlite-wal", "*.sqlite-shm",
	}
	seen := map[string]struct{}{}
	var entries []Entry
	for _, pattern := range patterns {
		matches, err := filepath.Glob(filepath.Join(home.SourcePath, pattern))
		if err != nil {
			return nil, err
		}
		for _, path := range matches {
			key := pathmap.CompareKey(path)
			if _, exists := seen[key]; exists {
				continue
			}
			seen[key] = struct{}{}
			info, err := os.Stat(path)
			if err != nil || !info.Mode().IsRegular() {
				continue
			}
			entry, err := entryFromPath(agentscan.StableID("full-codex-store", path), "codex", "store", "", "", path, nil, homes)
			if err != nil {
				return nil, err
			}
			entry.PathMappingSafe = true
			entries = append(entries, entry)
		}
	}
	return entries, nil
}

func collectKimiFullEntries(home Home, homes []Home) ([]Entry, error) {
	var entries []Entry
	roots, err := kimiWorkspaceRoots(home.SourcePath)
	if err != nil {
		return nil, err
	}
	sessionsRoot := filepath.Join(home.SourcePath, "sessions")
	buckets, err := os.ReadDir(sessionsRoot)
	if os.IsNotExist(err) {
		buckets = nil
	} else if err != nil {
		return nil, err
	}
	for _, bucket := range buckets {
		if !bucket.IsDir() {
			continue
		}
		workspaceID := bucket.Name()
		sessions, err := os.ReadDir(filepath.Join(sessionsRoot, workspaceID))
		if err != nil {
			return nil, err
		}
		for _, session := range sessions {
			if !session.IsDir() {
				continue
			}
			path := filepath.Join(sessionsRoot, workspaceID, session.Name())
			kind := "session-v2"
			if home.Flavor == "legacy" {
				kind = "session-legacy"
			}
			entry, err := entryFromPath(agentscan.StableID("full-kimi-session", path), "kimicode", kind, session.Name(), kind, path, nil, homes)
			if err != nil {
				return nil, err
			}
			entry.SourceWorkspaceID = workspaceID
			entry.WorkspaceRoot = roots[workspaceID]
			entry.PathMappingSafe = true
			entries = append(entries, entry)
		}
	}
	for _, name := range []string{"workspaces.json", "session_index.jsonl", "kimi.json"} {
		path := filepath.Join(home.SourcePath, name)
		if _, err := os.Stat(path); os.IsNotExist(err) {
			continue
		} else if err != nil {
			return nil, err
		}
		entry, err := entryFromPath(agentscan.StableID("full-kimi-store", path), "kimicode", "store", "", "", path, nil, homes)
		if err != nil {
			return nil, err
		}
		entry.PathMappingSafe = true
		entries = append(entries, entry)
	}
	events := filepath.Join(home.SourcePath, "server", "events")
	if info, err := os.Stat(events); err == nil && info.IsDir() {
		entries, err = appendDirectoryEntries(entries, home, homes, events, "events", "full-kimi-events")
		if err != nil {
			return nil, err
		}
	}
	return entries, nil
}

func appendDirectoryEntries(entries []Entry, home Home, homes []Home, root, kind, idPrefix string) ([]Entry, error) {
	items, err := os.ReadDir(root)
	if err != nil {
		return entries, err
	}
	for _, item := range items {
		path := filepath.Join(root, item.Name())
		entry, err := entryFromPath(agentscan.StableID(idPrefix, path), "kimicode", kind, "", "", path, nil, homes)
		if err != nil {
			return nil, err
		}
		entry.PathMappingSafe = true
		entries = append(entries, entry)
	}
	return entries, nil
}

func kimiWorkspaceRoots(home string) (map[string]string, error) {
	result := map[string]string{}
	for _, name := range []string{"workspaces.json", "kimi.json"} {
		data, err := os.ReadFile(filepath.Join(home, name))
		if os.IsNotExist(err) {
			continue
		} else if err != nil {
			return nil, err
		}
		value, err := jsonx.Decode(data)
		if err != nil {
			return nil, err
		}
		if name == "workspaces.json" {
			doc, _ := value.(map[string]any)
			workspaces, _ := doc["workspaces"].(map[string]any)
			for id, raw := range workspaces {
				entry, _ := raw.(map[string]any)
				root, _ := entry["root"].(string)
				if root != "" {
					result[id] = root
				}
			}
		} else {
			doc, _ := value.(map[string]any)
			items, _ := doc["work_dirs"].([]any)
			for _, raw := range items {
				entry, _ := raw.(map[string]any)
				root, _ := entry["path"].(string)
				if root != "" {
					result[pathmap.EncodeKimiLegacyWorkspace(root)] = root
				}
			}
		}
	}
	return result, nil
}

func firstCWDFromJSONL(data []byte) string {
	for _, line := range jsonlines.Split(data) {
		var record map[string]any
		if json.Unmarshal(line.Content, &record) != nil {
			continue
		}
		if cwd, ok := record["cwd"].(string); ok && cwd != "" {
			return cwd
		}
	}
	return ""
}

func firstCWDFromCodexRollout(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	for _, line := range jsonlines.Split(data) {
		var record struct {
			Type    string `json:"type"`
			Payload struct {
				CWD string `json:"cwd"`
			} `json:"payload"`
		}
		if json.Unmarshal(line.Content, &record) == nil && record.Type == "session_meta" && record.Payload.CWD != "" {
			return record.Payload.CWD
		}
	}
	return ""
}

func collectEntries(assets []model.Asset, operationsList []model.Operation, findings []model.Finding, homes []Home, source string) ([]Entry, []model.Finding, error) {
	unsafeAssets := map[string]struct{}{}
	var blocking []model.Finding
	for _, finding := range findings {
		if !finding.Blocking {
			continue
		}
		blocking = append(blocking, finding)
		for _, id := range finding.AssetIDs {
			unsafeAssets[id] = struct{}{}
		}
	}

	var entries []Entry
	byPath := map[string]int{}
	for _, asset := range assets {
		if !portableAsset(asset) {
			continue
		}
		entry, err := entryFromAsset(asset, homes, source)
		if err != nil {
			return nil, nil, err
		}
		_, unsafe := unsafeAssets[asset.ID]
		entry.PathMappingSafe = !unsafe
		byPath[pathmap.CompareKey(asset.Path)] = len(entries)
		entries = append(entries, entry)
	}

	for _, operation := range operationsList {
		switch operation.Kind {
		case model.OperationClaudeSession:
			var params operations.ClaudeSessionParams
			if err := json.Unmarshal(operation.Params, &params); err != nil {
				return nil, nil, fmt.Errorf("decode Claude session operation %s: %w", operation.ID, err)
			}
			if params.SourceSidecar == "" {
				continue
			}
			if _, exists := byPath[pathmap.CompareKey(params.SourceSidecar)]; exists {
				continue
			}
			entry, err := entryFromPath(operation.ID+"-sidecar", "claude", "session-sidecar", params.SessionID, "", params.SourceSidecar, nil, homes)
			if err != nil {
				return nil, nil, err
			}
			entry.PathMappingSafe = true
			byPath[pathmap.CompareKey(params.SourceSidecar)] = len(entries)
			entries = append(entries, entry)
		case model.OperationClaudeMemory:
			var params operations.ClaudeMemoryParams
			if err := json.Unmarshal(operation.Params, &params); err != nil {
				return nil, nil, fmt.Errorf("decode Claude memory operation %s: %w", operation.ID, err)
			}
			if _, exists := byPath[pathmap.CompareKey(params.SourceDir)]; exists {
				continue
			}
			entry, err := entryFromPath(operation.ID, "claude", "project-memory", "", "", params.SourceDir, nil, homes)
			if err != nil {
				return nil, nil, err
			}
			entry.PathMappingSafe = true
			byPath[pathmap.CompareKey(params.SourceDir)] = len(entries)
			entries = append(entries, entry)
		}
	}

	sort.Slice(entries, func(i, j int) bool {
		if entries[i].Agent == entries[j].Agent {
			if entries[i].SessionID == entries[j].SessionID {
				return entries[i].Kind < entries[j].Kind
			}
			return entries[i].SessionID < entries[j].SessionID
		}
		return entries[i].Agent < entries[j].Agent
	})
	return entries, blocking, nil
}

func portableAsset(asset model.Asset) bool {
	switch asset.Agent {
	case "claude":
		return asset.Kind == "session"
	case "codex":
		return asset.Kind == "rollout"
	case "kimicode":
		return strings.HasPrefix(asset.Kind, "session-")
	default:
		return false
	}
}

func entryFromAsset(asset model.Asset, homes []Home, source string) (Entry, error) {
	sessionID := metadataString(asset.Metadata, "sessionId")
	format := metadataString(asset.Metadata, "format")
	entry, err := entryFromPath(asset.ID, asset.Agent, asset.Kind, sessionID, format, asset.Path, asset.Aliases, homes)
	if err != nil {
		return Entry{}, err
	}
	entry.Metadata = asset.Metadata
	if asset.Agent == "codex" {
		id, updatedAt, metadata, err := inspectCodexRollout(asset.Path)
		if err != nil {
			return Entry{}, err
		}
		entry.SessionID = id
		if !updatedAt.IsZero() {
			entry.UpdatedAt = updatedAt
		}
		entry.Metadata = metadata
	}
	if asset.Agent == "kimicode" {
		location := entry.Locations[0]
		parts := strings.Split(filepath.ToSlash(location.RelativePath), "/")
		if len(parts) >= 3 && parts[0] == "sessions" {
			entry.SourceWorkspaceID = parts[1]
		}
		if entry.Format == "" {
			entry.Format = strings.TrimPrefix(asset.Kind, "session-")
		}
	}
	_ = source
	return entry, nil
}

func entryFromPath(id, agent, kind, sessionID, format, path string, aliases []string, homes []Home) (Entry, error) {
	location, err := locationForPath(homes, path)
	if err != nil {
		return Entry{}, err
	}
	locations := []Location{location}
	for _, alias := range aliases {
		location, err := locationForPath(homes, alias)
		if err != nil {
			return Entry{}, err
		}
		locations = append(locations, location)
	}
	info, err := os.Lstat(path)
	if err != nil {
		return Entry{}, err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return Entry{}, fmt.Errorf("portable bundle refuses symlink or junction asset: %s", path)
	}
	kindType := "file"
	if info.IsDir() {
		kindType = "directory"
	} else if !info.Mode().IsRegular() {
		return Entry{}, fmt.Errorf("portable bundle refuses unsupported asset type: %s", path)
	}
	sha, err := digest.Path(path)
	if err != nil {
		return Entry{}, err
	}
	return Entry{
		ID: id, Agent: agent, Kind: kind, Format: format, SessionID: sessionID,
		Locations: uniqueLocations(locations), PayloadRoot: "payload/" + id, Type: kindType,
		Mode: uint32(info.Mode()), SHA256: sha, UpdatedAt: info.ModTime().UTC(),
	}, nil
}

func metadataString(raw json.RawMessage, key string) string {
	if len(raw) == 0 {
		return ""
	}
	var value map[string]any
	if json.Unmarshal(raw, &value) != nil {
		return ""
	}
	result, _ := value[key].(string)
	return result
}

func inspectCodexRollout(path string) (string, time.Time, json.RawMessage, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", time.Time{}, nil, err
	}
	defer file.Close()
	reader := bufio.NewReader(file)
	var sessionID string
	var latest time.Time
	meta := codexMetadata{}
	for {
		line, readErr := reader.ReadBytes('\n')
		trimmed := strings.TrimSpace(string(line))
		if trimmed != "" {
			var record map[string]json.RawMessage
			if json.Unmarshal([]byte(trimmed), &record) == nil {
				if raw := record["timestamp"]; len(raw) > 0 {
					var text string
					if json.Unmarshal(raw, &text) == nil {
						if parsed, err := time.Parse(time.RFC3339Nano, text); err == nil && parsed.After(latest) {
							latest = parsed.UTC()
						}
					}
				}
				var kind string
				_ = json.Unmarshal(record["type"], &kind)
				if kind == "session_meta" {
					// source can be a plain string ("cli") or an object for spawned
					// subagent threads ({"subagent": {...}}); keep it as raw JSON so
					// either shape unmarshals successfully.
					var payload struct {
						ID            string          `json:"id"`
						ModelProvider string          `json:"model_provider"`
						Source        json.RawMessage `json:"source"`
					}
					if json.Unmarshal(record["payload"], &payload) == nil {
						sessionID = payload.ID
						meta.ModelProvider = payload.ModelProvider
						if len(payload.Source) > 0 {
							var sourceText string
							if json.Unmarshal(payload.Source, &sourceText) == nil {
								meta.Source = sourceText
							} else {
								meta.Source = string(payload.Source)
							}
						}
					}
				}
			}
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return "", time.Time{}, nil, readErr
		}
	}
	if sessionID == "" {
		return "", time.Time{}, nil, fmt.Errorf("Codex rollout has no session_meta.id: %s", path)
	}
	meta.Title = sessionID
	encoded, _ := json.Marshal(meta)
	return sessionID, latest, encoded, nil
}

func writeBundle(output string, manifest *Manifest) error {
	if err := os.MkdirAll(filepath.Dir(output), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(output), ".awm-bundle-*.tmp")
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
	writer := zip.NewWriter(tmp)
	for index := range manifest.Entries {
		if err := writeEntry(writer, &manifest.Entries[index], manifest.Homes); err != nil {
			_ = writer.Close()
			return err
		}
		manifest.FileCount += len(manifest.Entries[index].Artifacts)
		for _, artifact := range manifest.Entries[index].Artifacts {
			manifest.TotalBytes += artifact.Bytes
		}
	}
	data, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		_ = writer.Close()
		return err
	}
	header := &zip.FileHeader{Name: "manifest.json", Method: zip.Deflate}
	header.SetMode(0o600)
	destination, err := writer.CreateHeader(header)
	if err != nil {
		_ = writer.Close()
		return err
	}
	if _, err := destination.Write(append(data, '\n')); err != nil {
		_ = writer.Close()
		return err
	}
	if err := writer.Close(); err != nil {
		return err
	}
	if err := tmp.Sync(); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, output); err != nil {
		return err
	}
	committed = true
	return nil
}

func writeEntry(writer *zip.Writer, entry *Entry, homes []Home) error {
	if len(entry.Locations) == 0 {
		return fmt.Errorf("bundle entry %s has no source location", entry.ID)
	}
	home, ok := findHome(homes, entry.Locations[0].HomeID)
	if !ok {
		return fmt.Errorf("bundle entry %s references unknown home", entry.ID)
	}
	source := filepath.Join(home.SourcePath, filepath.FromSlash(entry.Locations[0].RelativePath))
	before, err := digest.Path(source)
	if err != nil {
		return err
	}
	if before != entry.SHA256 {
		return fmt.Errorf("agent asset changed before export: %s", source)
	}
	if entry.Type == "file" {
		artifact, err := writeArtifact(writer, source, entry.PayloadRoot+"/content")
		if err != nil {
			return err
		}
		entry.Artifacts = []Artifact{artifact}
	} else {
		err := filepath.WalkDir(source, func(path string, item fs.DirEntry, walkErr error) error {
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
			if item.Type()&os.ModeSymlink != 0 {
				return fmt.Errorf("portable bundle refuses symlink or junction: %s", path)
			}
			if item.IsDir() {
				entry.Directories = append(entry.Directories, filepath.ToSlash(rel))
				return nil
			}
			info, err := item.Info()
			if err != nil {
				return err
			}
			if !info.Mode().IsRegular() {
				return fmt.Errorf("portable bundle refuses unsupported file: %s", path)
			}
			artifact, err := writeArtifact(writer, path, entry.PayloadRoot+"/"+filepath.ToSlash(rel))
			if err != nil {
				return err
			}
			entry.Artifacts = append(entry.Artifacts, artifact)
			if info.ModTime().UTC().After(entry.UpdatedAt) {
				entry.UpdatedAt = info.ModTime().UTC()
			}
			return nil
		})
		if err != nil {
			return err
		}
		sort.Strings(entry.Directories)
		sort.Slice(entry.Artifacts, func(i, j int) bool { return entry.Artifacts[i].Path < entry.Artifacts[j].Path })
	}
	after, err := digest.Path(source)
	if err != nil {
		return err
	}
	if after != before {
		return fmt.Errorf("agent asset changed during export: %s", source)
	}
	return nil
}

func writeArtifact(writer *zip.Writer, source, archivePath string) (Artifact, error) {
	info, err := os.Lstat(source)
	if err != nil {
		return Artifact{}, err
	}
	if !info.Mode().IsRegular() {
		return Artifact{}, fmt.Errorf("bundle artifact is not a regular file: %s", source)
	}
	header := &zip.FileHeader{Name: filepath.ToSlash(archivePath), Method: zip.Deflate}
	header.SetMode(info.Mode())
	header.Modified = info.ModTime()
	target, err := writer.CreateHeader(header)
	if err != nil {
		return Artifact{}, err
	}
	file, err := os.Open(source)
	if err != nil {
		return Artifact{}, err
	}
	defer file.Close()
	hash := sha256.New()
	written, err := io.Copy(io.MultiWriter(target, hash), file)
	if err != nil {
		return Artifact{}, err
	}
	if written != info.Size() {
		return Artifact{}, fmt.Errorf("bundle source changed while reading: %s", source)
	}
	return Artifact{Path: header.Name, Bytes: written, Mode: uint32(info.Mode()), SHA256: hex.EncodeToString(hash.Sum(nil))}, nil
}

func sessionCount(entries []Entry) int {
	seen := map[string]struct{}{}
	for _, entry := range entries {
		if entry.SessionID != "" {
			seen[entry.Agent+"\x00"+entry.SessionID] = struct{}{}
		}
	}
	return len(seen)
}
