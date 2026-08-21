package kimi

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/LumePure/aw-mover/internal/agentscan"
	"github.com/LumePure/aw-mover/internal/digest"
	"github.com/LumePure/aw-mover/internal/jsonlines"
	"github.com/LumePure/aw-mover/internal/jsonx"
	"github.com/LumePure/aw-mover/internal/model"
	"github.com/LumePure/aw-mover/internal/operations"
	"github.com/LumePure/aw-mover/internal/pathmap"
)

const (
	AgentName    = "kimicode"
	FormatLegacy = "legacy"
	FormatV2     = "v2"
)

type mapping struct {
	OldRoot string
	NewRoot string
	OldIDs  []string
	NewID   string
}

type indexLine struct {
	SessionID  string `json:"sessionId"`
	SessionDir string `json:"sessionDir"`
	WorkDir    string `json:"workDir"`
}

type stateInspection struct {
	Matches []stateMatch
	Unknown []stateMatch
}

type stateMatch struct {
	Pointer  string
	Value    string
	Proposed string
}

func Scan(home, source, target string, excluded ...string) (agentscan.Result, error) {
	var result agentscan.Result
	info, err := os.Stat(home)
	if os.IsNotExist(err) {
		return result, nil
	}
	if err != nil {
		return result, err
	}
	if !info.IsDir() {
		return result, fmt.Errorf("KimiCode home is not a directory: %s", home)
	}
	result.Homes = append(result.Homes, model.AgentHome{Agent: AgentName, Path: home})
	if err := scanLegacy(&result, home, source, target, excluded); err != nil {
		return result, err
	}
	if err := scanV2(&result, home, source, target, excluded); err != nil {
		return result, err
	}
	sortResult(&result)
	return result, nil
}

func scanLegacy(result *agentscan.Result, home, source, target string, excluded []string) error {
	registryPath := filepath.Join(home, "kimi.json")
	data, err := os.ReadFile(registryPath)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	value, err := jsonx.Decode(data)
	if err != nil {
		return fmt.Errorf("decode legacy Kimi registry %s: %w", registryPath, err)
	}
	doc, ok := value.(map[string]any)
	if !ok {
		return fmt.Errorf("legacy Kimi registry is not an object: %s", registryPath)
	}
	items, _ := doc["work_dirs"].([]any)
	var mappings []mapping
	targetRoots := map[string]struct{}{}
	for _, item := range items {
		entry, ok := item.(map[string]any)
		if !ok {
			continue
		}
		workDir, _ := entry["path"].(string)
		if workDir != "" {
			targetRoots[pathmap.CompareKey(workDir)] = struct{}{}
		}
		newRoot, changed := pathmap.RewritePrefixExcept(workDir, source, target, excluded)
		if !changed {
			continue
		}
		mappings = append(mappings, mapping{
			OldRoot: workDir, NewRoot: newRoot,
			OldIDs: []string{pathmap.EncodeKimiLegacyWorkspace(workDir)},
			NewID:  pathmap.EncodeKimiLegacyWorkspace(newRoot),
		})
	}
	for _, item := range mappings {
		if _, conflict := targetRoots[pathmap.CompareKey(item.NewRoot)]; conflict && pathmap.CompareKey(item.OldRoot) != pathmap.CompareKey(item.NewRoot) {
			result.Findings = append(result.Findings, model.Finding{
				Code: "kimi-legacy-registry-conflict", Severity: model.SeverityError,
				Message: "KimiCode 旧版 work_dirs 已包含迁移目标路径，拒绝自动合并",
				Paths:   []string{registryPath, item.OldRoot, item.NewRoot}, Blocking: true,
			})
		}
	}
	return appendMappings(result, FormatLegacy, home, registryPath, "", data, nil, mappings, excluded)
}

func scanV2(result *agentscan.Result, home, source, target string, excluded []string) error {
	registryPath := filepath.Join(home, "workspaces.json")
	indexPath := filepath.Join(home, "session_index.jsonl")
	registryData, registryErr := os.ReadFile(registryPath)
	if registryErr != nil && !os.IsNotExist(registryErr) {
		return registryErr
	}
	indexData, indexErr := os.ReadFile(indexPath)
	if indexErr != nil && !os.IsNotExist(indexErr) {
		return indexErr
	}
	mappingByRoot := map[string]*mapping{}
	if registryErr == nil {
		value, err := jsonx.Decode(registryData)
		if err != nil {
			return fmt.Errorf("decode KimiCode workspaces %s: %w", registryPath, err)
		}
		if doc, ok := value.(map[string]any); ok {
			if workspaces, ok := doc["workspaces"].(map[string]any); ok {
				for id, raw := range workspaces {
					entry, _ := raw.(map[string]any)
					root, _ := entry["root"].(string)
					newRoot, changed := pathmap.RewritePrefixExcept(root, source, target, excluded)
					if !changed {
						continue
					}
					addMapping(mappingByRoot, root, newRoot, id)
				}
			}
		}
	}
	indexEntries := parseIndex(indexData)
	for _, entry := range indexEntries {
		newRoot, changed := pathmap.RewritePrefixExcept(entry.WorkDir, source, target, excluded)
		if !changed {
			continue
		}
		addMapping(mappingByRoot, entry.WorkDir, newRoot, pathmap.EncodeKimiWorkspace(entry.WorkDir))
		if workspaceID := indexedWorkspaceID(home, entry); workspaceID != "" {
			addMapping(mappingByRoot, entry.WorkDir, newRoot, workspaceID)
		}
	}
	canonicalSource := pathmap.EncodeKimiWorkspace(source)
	canonicalDir := filepath.Join(home, "sessions", canonicalSource)
	if info, err := os.Stat(canonicalDir); err == nil && info.IsDir() {
		addMapping(mappingByRoot, source, target, canonicalSource)
	} else if err != nil && !os.IsNotExist(err) {
		return err
	}
	if len(mappingByRoot) == 0 {
		return nil
	}
	var mappings []mapping
	for _, item := range mappingByRoot {
		sort.Strings(item.OldIDs)
		mappings = append(mappings, *item)
	}
	sort.Slice(mappings, func(i, j int) bool { return mappings[i].OldRoot < mappings[j].OldRoot })
	if registryErr != nil {
		registryData = nil
	}
	if indexErr != nil {
		indexData = nil
	}
	return appendMappings(result, FormatV2, home, registryPath, indexPath, registryData, indexData, mappings, excluded)
}

func indexedWorkspaceID(home string, entry indexLine) string {
	if entry.SessionDir == "" || entry.SessionID == "" {
		return ""
	}
	relative, err := filepath.Rel(filepath.Join(home, "sessions"), filepath.Clean(entry.SessionDir))
	if err != nil {
		return ""
	}
	parts := strings.Split(filepath.ToSlash(relative), "/")
	if len(parts) != 2 || parts[0] == "" || parts[0] == "." || parts[0] == ".." || parts[1] != entry.SessionID {
		return ""
	}
	return parts[0]
}

func addMapping(byRoot map[string]*mapping, oldRoot, newRoot, oldID string) {
	key := pathmap.CompareKey(oldRoot)
	item := byRoot[key]
	if item == nil {
		item = &mapping{OldRoot: oldRoot, NewRoot: newRoot, NewID: pathmap.EncodeKimiWorkspace(newRoot)}
		byRoot[key] = item
	}
	for _, existing := range item.OldIDs {
		if existing == oldID {
			return
		}
	}
	item.OldIDs = append(item.OldIDs, oldID)
}

func appendMappings(result *agentscan.Result, format, home, registryPath, indexPath string, registryData, indexData []byte, mappings []mapping, excluded []string) error {
	if len(mappings) == 0 {
		return nil
	}
	var dependencies []string
	var indexRecords []operations.KimiIndexRecord
	seenSessions := map[string]string{}
	for _, item := range mappings {
		for _, oldID := range item.OldIDs {
			bucket := filepath.Join(home, "sessions", oldID)
			entries, err := os.ReadDir(bucket)
			if os.IsNotExist(err) {
				continue
			}
			if err != nil {
				return err
			}
			for _, entry := range entries {
				if !entry.IsDir() {
					continue
				}
				sessionID := entry.Name()
				sourceDir := filepath.Join(bucket, sessionID)
				targetDir := filepath.Join(home, "sessions", item.NewID, sessionID)
				key := item.NewID + "\x00" + sessionID
				if previous, exists := seenSessions[key]; exists && pathmap.CompareKey(previous) != pathmap.CompareKey(sourceDir) {
					result.Findings = append(result.Findings, model.Finding{
						Code: "kimi-session-alias-conflict", Severity: model.SeverityError,
						Message: "KimiCode 多个旧工作区别名包含同名会话，无法判定应保留哪份",
						Paths:   []string{previous, sourceDir}, Blocking: true,
					})
					continue
				}
				seenSessions[key] = sourceDir
				if pathmap.CompareKey(sourceDir) != pathmap.CompareKey(targetDir) {
					if _, err := os.Lstat(targetDir); err == nil {
						result.Findings = append(result.Findings, model.Finding{
							Code: "kimi-session-target-conflict", Severity: model.SeverityError,
							Message: "KimiCode 目标会话目录已存在，拒绝覆盖",
							Paths:   []string{sourceDir, targetDir}, Blocking: true,
						})
						continue
					} else if !os.IsNotExist(err) {
						return err
					}
				}
				opID, records, err := appendSession(result, format, home, sessionID, oldID, item, sourceDir, targetDir, excluded)
				if err != nil {
					return err
				}
				dependencies = append(dependencies, opID)
				indexRecords = append(indexRecords, records...)
			}
		}
	}

	registrySHA := "absent"
	if registryData != nil {
		registrySHA = digest.Bytes(registryData)
	}
	indexSHA := ""
	if indexPath != "" {
		indexSHA = "absent"
		if indexData != nil {
			indexSHA = digest.Bytes(indexData)
		}
	}
	params := operations.KimiRegistryParams{
		Format: format, Home: home, RegistryPath: registryPath, IndexPath: indexPath,
		BeforeRegistrySHA256: registrySHA, BeforeIndexSHA256: indexSHA, IndexRecords: indexRecords, ExcludedRoots: excluded,
	}
	for _, item := range mappings {
		params.Mappings = append(params.Mappings, operations.KimiWorkspaceMapping{
			OldRoot: item.OldRoot, NewRoot: item.NewRoot, OldWorkspaceIDs: item.OldIDs, NewWorkspaceID: item.NewID,
		})
	}
	encoded, _ := json.Marshal(params)
	dependencies = append(dependencies, "workspace-copy")
	sort.Strings(dependencies)
	result.Candidates = append(result.Candidates, model.Operation{
		ID: agentscan.StableID("kimi-registry", format, registryPath), Kind: model.OperationKimiRegistry,
		Agent: AgentName, Phase: 40, DependsOn: uniqueStrings(dependencies), Params: encoded,
	})
	result.Assets = append(result.Assets, model.Asset{
		ID: agentscan.StableID("kimi-registry", format, registryPath), Agent: AgentName,
		Kind: "registry-" + format, Path: registryPath, SHA256: registrySHA,
	})
	return nil
}

func appendSession(result *agentscan.Result, format, home, sessionID, oldID string, item mapping, sourceDir, targetDir string, excluded []string) (string, []operations.KimiIndexRecord, error) {
	before, err := digest.Path(sourceDir)
	if err != nil {
		return "", nil, err
	}
	statePath := filepath.Join(sourceDir, "state.json")
	var inspected stateInspection
	if data, err := os.ReadFile(statePath); err == nil {
		inspected, err = inspectState(data, item.OldRoot, item.NewRoot, excluded)
		if err != nil {
			return "", nil, fmt.Errorf("decode KimiCode state %s: %w", statePath, err)
		}
	} else if !os.IsNotExist(err) {
		return "", nil, err
	}
	assetID := agentscan.StableID("kimi-session", format, sourceDir)
	metadata, _ := json.Marshal(map[string]any{"sessionId": sessionID, "stateRewrites": len(inspected.Matches), "format": format})
	result.Assets = append(result.Assets, model.Asset{
		ID: assetID, Agent: AgentName, Kind: "session-" + format, Path: sourceDir, SHA256: before, Metadata: metadata,
	})
	for _, match := range inspected.Matches {
		result.References = append(result.References, model.Reference{
			ID: agentscan.StableID("kimi-state-ref", statePath, match.Pointer), AssetID: assetID,
			Agent: AgentName, Path: statePath, Locator: model.Locator{JSONPointer: match.Pointer},
			Value: match.Value, Proposed: match.Proposed, Relation: model.RelationSource, Classification: model.ClassRewrite,
		})
	}
	for _, match := range inspected.Unknown {
		result.References = append(result.References, model.Reference{
			ID: agentscan.StableID("kimi-state-unknown", statePath, match.Pointer), AssetID: assetID,
			Agent: AgentName, Path: statePath, Locator: model.Locator{JSONPointer: match.Pointer},
			Value: match.Value, Relation: model.RelationSource, Classification: model.ClassUnknown, Blocking: true,
		})
		result.Findings = append(result.Findings, model.Finding{
			Code: "kimi-state-unknown-path", Severity: model.SeverityError,
			Message: "KimiCode state.json 的未知字段包含源目录路径",
			Paths:   []string{statePath}, AssetIDs: []string{assetID}, Blocking: true,
			Resolution: "检查 JSON Pointer 后扩展 KimiCode 状态字段白名单",
		})
	}
	params, _ := json.Marshal(operations.KimiSessionParams{
		Format: format, Home: home, SessionID: sessionID, OldWorkspaceID: oldID, NewWorkspaceID: item.NewID,
		SourceDir: sourceDir, TargetDir: targetDir, OldRoot: item.OldRoot, NewRoot: item.NewRoot,
		BeforeDigest: before, ExpectedRewrites: len(inspected.Matches), ExcludedRoots: excluded,
	})
	opID := agentscan.StableID("kimi-session", format, sourceDir)
	result.Candidates = append(result.Candidates, model.Operation{
		ID: opID, Kind: model.OperationKimiSession, Agent: AgentName, Phase: 30,
		DependsOn: []string{"workspace-copy"}, Params: params,
	})
	if format != FormatV2 {
		return opID, nil, nil
	}
	return opID, []operations.KimiIndexRecord{{SessionID: sessionID, SessionDir: targetDir, WorkDir: item.NewRoot}}, nil
}

func inspectState(data []byte, source, target string, excluded []string) (stateInspection, error) {
	var result stateInspection
	value, err := jsonx.Decode(data)
	if err != nil {
		return result, err
	}
	jsonx.VisitStrings(value, func(visit jsonx.StringVisit) {
		if ignoredStatePointer(visit.Pointer) {
			return
		}
		proposed, changed := pathmap.RewritePrefixExcept(visit.Value, source, target, excluded)
		if !changed {
			return
		}
		match := stateMatch{Pointer: visit.Pointer, Value: visit.Value, Proposed: proposed}
		if allowedStatePointer(visit.Pointer) {
			result.Matches = append(result.Matches, match)
		} else {
			result.Unknown = append(result.Unknown, match)
		}
	})
	return result, nil
}

func ignoredStatePointer(pointer string) bool {
	if pointer == "/title" || pointer == "/lastPrompt" {
		return true
	}
	parts := strings.Split(pointer, "/")
	return len(parts) == 4 && parts[1] == "agents" && parts[3] == "swarmItem"
}

func RewriteState(data []byte, source, target string) ([]byte, int, error) {
	return RewriteStateExcept(data, source, target, nil)
}

func RewriteStateExcept(data []byte, source, target string, excluded []string) ([]byte, int, error) {
	value, err := jsonx.Decode(data)
	if err != nil {
		return nil, 0, err
	}
	count := jsonx.RewriteStrings(value, func(pointer, value string) (string, bool) {
		if !allowedStatePointer(pointer) {
			return value, false
		}
		return pathmap.RewritePrefixExcept(value, source, target, excluded)
	})
	encoded, err := jsonx.Encode(value)
	if err != nil {
		return nil, 0, err
	}
	return append(encoded, '\n'), count, nil
}

func allowedStatePointer(pointer string) bool {
	if pointer == "/cwd" || pointer == "/workDir" || pointer == "/custom/cwd" {
		return true
	}
	parts := strings.Split(pointer, "/")
	if len(parts) == 3 && parts[1] == "additional_dirs" {
		_, err := strconv.Atoi(parts[2])
		return err == nil
	}
	return len(parts) == 4 && parts[1] == "agents" && parts[3] == "homedir"
}

func RewriteLegacyRegistry(data []byte, mappings []operations.KimiWorkspaceMapping) ([]byte, int, error) {
	value, err := jsonx.Decode(data)
	if err != nil {
		return nil, 0, err
	}
	doc, ok := value.(map[string]any)
	if !ok {
		return nil, 0, fmt.Errorf("legacy Kimi registry is not an object")
	}
	items, _ := doc["work_dirs"].([]any)
	count := 0
	for _, raw := range items {
		entry, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		workDir, _ := entry["path"].(string)
		for _, item := range mappings {
			if pathmap.CompareKey(workDir) == pathmap.CompareKey(item.OldRoot) {
				entry["path"] = item.NewRoot
				count++
				break
			}
		}
	}
	encoded, err := jsonx.Encode(value)
	if err != nil {
		return nil, 0, err
	}
	return append(encoded, '\n'), count, nil
}

func RewriteV2Registry(data []byte, mappings []operations.KimiWorkspaceMapping, now time.Time) ([]byte, int, error) {
	var value any
	if len(bytes.TrimSpace(data)) == 0 {
		value = map[string]any{"version": json.Number("1"), "workspaces": map[string]any{}, "deleted_workspace_ids": []any{}}
	} else {
		var err error
		value, err = jsonx.Decode(data)
		if err != nil {
			return nil, 0, err
		}
	}
	doc, ok := value.(map[string]any)
	if !ok {
		return nil, 0, fmt.Errorf("KimiCode workspaces registry is not an object")
	}
	workspaces, _ := doc["workspaces"].(map[string]any)
	if workspaces == nil {
		workspaces = map[string]any{}
		doc["workspaces"] = workspaces
	}
	deleted, _ := doc["deleted_workspace_ids"].([]any)
	deletedSet := map[string]struct{}{}
	for _, raw := range deleted {
		if id, ok := raw.(string); ok {
			deletedSet[id] = struct{}{}
		}
	}
	count := 0
	for _, item := range mappings {
		var sourceEntry map[string]any
		for _, oldID := range item.OldWorkspaceIDs {
			if raw, exists := workspaces[oldID]; exists && sourceEntry == nil {
				sourceEntry, _ = raw.(map[string]any)
			}
			if _, exists := workspaces[oldID]; exists {
				delete(workspaces, oldID)
				count++
			}
			if _, exists := deletedSet[oldID]; !exists {
				deleted = append(deleted, oldID)
				deletedSet[oldID] = struct{}{}
			}
		}
		if existing, exists := workspaces[item.NewWorkspaceID]; exists {
			entry, _ := existing.(map[string]any)
			if root, _ := entry["root"].(string); pathmap.CompareKey(root) != pathmap.CompareKey(item.NewRoot) {
				return nil, count, fmt.Errorf("KimiCode workspace id collision for %s", item.NewWorkspaceID)
			}
			continue
		}
		if sourceEntry == nil {
			timestamp := now.UTC().Format(time.RFC3339Nano)
			sourceEntry = map[string]any{"created_at": timestamp, "last_opened_at": timestamp}
		}
		sourceEntry["root"] = item.NewRoot
		sourceEntry["name"] = filepath.Base(item.NewRoot)
		workspaces[item.NewWorkspaceID] = sourceEntry
		count++
	}
	doc["deleted_workspace_ids"] = deleted
	encoded, err := jsonx.Encode(doc)
	if err != nil {
		return nil, count, err
	}
	return append(encoded, '\n'), count, nil
}

func AppendIndex(data []byte, records []operations.KimiIndexRecord) ([]byte, int, error) {
	lines := jsonlines.Split(data)
	if len(lines) > 0 && len(lines[len(lines)-1].Ending) == 0 {
		lines[len(lines)-1].Ending = []byte{'\n'}
	}
	existing := map[string]struct{}{}
	for _, entry := range parseIndex(data) {
		existing[entry.SessionID+"\x00"+pathmap.CompareKey(entry.WorkDir)] = struct{}{}
	}
	count := 0
	for _, record := range records {
		key := record.SessionID + "\x00" + pathmap.CompareKey(record.WorkDir)
		if _, ok := existing[key]; ok {
			continue
		}
		encoded, err := json.Marshal(indexLine(record))
		if err != nil {
			return nil, count, err
		}
		lines = append(lines, jsonlines.Line{Number: len(lines) + 1, Content: encoded, Ending: []byte{'\n'}})
		existing[key] = struct{}{}
		count++
	}
	return jsonlines.Join(lines), count, nil
}

// RewriteIndex updates the workspace and session-directory references in the
// KimiCode v2 session index while preserving unrelated JSON fields.
func RewriteIndex(data []byte, mappings []operations.KimiWorkspaceMapping, sourceHome, targetHome string) ([]byte, int, error) {
	lines := jsonlines.Split(data)
	count := 0
	for index := range lines {
		line := &lines[index]
		if len(strings.TrimSpace(string(line.Content))) == 0 {
			continue
		}
		var document map[string]json.RawMessage
		if err := json.Unmarshal(line.Content, &document); err != nil {
			continue
		}
		changed := false
		if raw, ok := document["workDir"]; ok {
			var workDir string
			if json.Unmarshal(raw, &workDir) == nil {
				for _, mapping := range mappings {
					if pathmap.CompareKey(workDir) != pathmap.CompareKey(mapping.OldRoot) {
						continue
					}
					encoded, _ := json.Marshal(mapping.NewRoot)
					document["workDir"] = encoded
					changed = true
					break
				}
			}
		}
		if raw, ok := document["sessionDir"]; ok {
			var sessionDir string
			if json.Unmarshal(raw, &sessionDir) == nil {
				rewritten := sessionDir
				if sourceHome != "" && targetHome != "" {
					rewritten, _ = pathmap.RewritePrefix(rewritten, sourceHome, targetHome)
				}
				for _, mapping := range mappings {
					for _, oldID := range mapping.OldWorkspaceIDs {
						rewritten = replaceSessionWorkspaceID(rewritten, oldID, mapping.NewWorkspaceID)
					}
				}
				if rewritten != sessionDir {
					encoded, _ := json.Marshal(rewritten)
					document["sessionDir"] = encoded
					changed = true
				}
			}
		}
		if !changed {
			continue
		}
		encoded, err := json.Marshal(document)
		if err != nil {
			return nil, count, err
		}
		line.Content = encoded
		line.Ending = []byte{'\n'}
		count++
	}
	return jsonlines.Join(lines), count, nil
}

func replaceSessionWorkspaceID(value, oldID, newID string) string {
	if oldID == "" || newID == "" || oldID == newID {
		return value
	}
	for _, separator := range []string{"/", `\`} {
		oldPart := separator + "sessions" + separator + oldID
		newPart := separator + "sessions" + separator + newID
		lowerValue := strings.ToLower(value)
		lowerOld := strings.ToLower(oldPart)
		if index := strings.Index(lowerValue, lowerOld); index >= 0 {
			return value[:index] + newPart + value[index+len(oldPart):]
		}
	}
	return value
}

func parseIndex(data []byte) []indexLine {
	var result []indexLine
	for _, line := range jsonlines.Split(data) {
		var entry indexLine
		if err := json.Unmarshal(line.Content, &entry); err == nil && entry.SessionID != "" && entry.SessionDir != "" && entry.WorkDir != "" {
			result = append(result, entry)
		}
	}
	return result
}

func uniqueStrings(values []string) []string {
	seen := map[string]struct{}{}
	result := values[:0]
	for _, value := range values {
		if _, ok := seen[value]; ok {
			continue
		}
		seen[value] = struct{}{}
		result = append(result, value)
	}
	return result
}

func sortResult(result *agentscan.Result) {
	sort.Slice(result.Assets, func(i, j int) bool { return result.Assets[i].Path < result.Assets[j].Path })
	sort.Slice(result.References, func(i, j int) bool {
		if result.References[i].Path == result.References[j].Path {
			return result.References[i].Locator.JSONPointer < result.References[j].Locator.JSONPointer
		}
		return result.References[i].Path < result.References[j].Path
	})
	sort.Slice(result.Candidates, func(i, j int) bool {
		if result.Candidates[i].Phase == result.Candidates[j].Phase {
			return result.Candidates[i].ID < result.Candidates[j].ID
		}
		return result.Candidates[i].Phase < result.Candidates[j].Phase
	})
}
