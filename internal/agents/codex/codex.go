package codex

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/LumePure/aw-mover/internal/agentscan"
	"github.com/LumePure/aw-mover/internal/digest"
	"github.com/LumePure/aw-mover/internal/fileid"
	"github.com/LumePure/aw-mover/internal/jsonlines"
	"github.com/LumePure/aw-mover/internal/jsonx"
	"github.com/LumePure/aw-mover/internal/model"
	"github.com/LumePure/aw-mover/internal/operations"
	"github.com/LumePure/aw-mover/internal/pathmap"
	"github.com/LumePure/aw-mover/internal/sqlitestate"
)

const AgentName = "codex"

type pathMatch struct {
	Line     int
	Pointer  string
	Value    string
	Proposed string
	ID       string
}

type rolloutInspection struct {
	Matches    []pathMatch
	ParseError int
}

type globalInspection struct {
	Matches []pathMatch
	Unknown []pathMatch
}

type fileGroup struct {
	Paths     []string
	FileID    string
	LinkCount uint64
	Data      []byte
	Rollout   rolloutInspection
	Global    globalInspection
}

func Scan(ctx context.Context, homes []string, source, target string, excluded ...string) (agentscan.Result, error) {
	var result agentscan.Result
	homes = existingHomes(homes)
	for _, home := range homes {
		kind := "user"
		if strings.Contains(strings.ToLower(filepath.ToSlash(home)), "/orca/") {
			kind = "orca"
		}
		result.Homes = append(result.Homes, model.AgentHome{Agent: AgentName, Path: home, Kind: kind})
	}

	rollouts, err := collectRollouts(homes, source, target, excluded)
	if err != nil {
		return result, err
	}
	for _, group := range rollouts {
		if len(group.Rollout.Matches) == 0 {
			continue
		}
		appendRollout(&result, group, source, target, excluded)
	}

	globalStates, err := collectGlobalStates(homes, source, target, excluded)
	if err != nil {
		return result, err
	}
	for _, group := range globalStates {
		if len(group.Global.Matches) == 0 && len(group.Global.Unknown) == 0 {
			continue
		}
		appendGlobalState(&result, group, source, target, excluded)
	}

	for _, home := range homes {
		path := filepath.Join(home, "state_5.sqlite")
		if _, err := os.Stat(path); os.IsNotExist(err) {
			continue
		} else if err != nil {
			return result, err
		}
		rows, err := sqlitestate.FindThreadRowsExcept(ctx, path, source, target, excluded)
		if err != nil {
			result.Findings = append(result.Findings, model.Finding{
				Code: "codex-sqlite-scan-failed", Severity: model.SeverityError,
				Message: "无法读取 Codex state_5.sqlite 的 threads.cwd",
				Paths:   []string{path}, Blocking: true, Resolution: err.Error(),
			})
			continue
		}
		if len(rows) == 0 {
			continue
		}
		if err := appendSQLite(&result, path, rows); err != nil {
			return result, err
		}
	}

	sortResult(&result)
	return result, nil
}

func existingHomes(homes []string) []string {
	seen := map[string]struct{}{}
	var result []string
	for _, home := range homes {
		if home == "" {
			continue
		}
		abs, err := filepath.Abs(home)
		if err != nil {
			continue
		}
		key := pathmap.CompareKey(abs)
		if _, ok := seen[key]; ok {
			continue
		}
		if info, err := os.Stat(abs); err != nil || !info.IsDir() {
			continue
		}
		seen[key] = struct{}{}
		result = append(result, abs)
	}
	sort.Strings(result)
	return result
}

func collectRollouts(homes []string, source, target string, excluded []string) ([]fileGroup, error) {
	groups := map[string]*fileGroup{}
	for _, home := range homes {
		root := filepath.Join(home, "sessions")
		if _, err := os.Stat(root); os.IsNotExist(err) {
			continue
		}
		err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if entry.IsDir() || !strings.EqualFold(filepath.Ext(path), ".jsonl") {
				return nil
			}
			id, links, err := fileid.Read(path)
			if err != nil {
				return err
			}
			key := id
			if key == "" {
				key = pathmap.CompareKey(path)
			}
			group := groups[key]
			if group == nil {
				data, err := os.ReadFile(path)
				if err != nil {
					return err
				}
				group = &fileGroup{FileID: id, LinkCount: links, Data: data, Rollout: inspectRollout(data, source, target, excluded)}
				groups[key] = group
			}
			group.Paths = appendUniquePath(group.Paths, path)
			return nil
		})
		if err != nil {
			return nil, fmt.Errorf("scan Codex rollouts in %s: %w", root, err)
		}
	}
	return sortedGroups(groups), nil
}

func collectGlobalStates(homes []string, source, target string, excluded []string) ([]fileGroup, error) {
	groups := map[string]*fileGroup{}
	for _, home := range homes {
		path := filepath.Join(home, ".codex-global-state.json")
		if _, err := os.Stat(path); os.IsNotExist(err) {
			continue
		} else if err != nil {
			return nil, err
		}
		id, links, err := fileid.Read(path)
		if err != nil {
			return nil, err
		}
		key := id
		if key == "" {
			key = pathmap.CompareKey(path)
		}
		group := groups[key]
		if group == nil {
			data, err := os.ReadFile(path)
			if err != nil {
				return nil, err
			}
			inspected, err := inspectGlobalState(data, source, target, excluded...)
			if err != nil {
				return nil, fmt.Errorf("decode Codex global state %s: %w", path, err)
			}
			group = &fileGroup{FileID: id, LinkCount: links, Data: data, Global: inspected}
			groups[key] = group
		}
		group.Paths = appendUniquePath(group.Paths, path)
	}
	return sortedGroups(groups), nil
}

func appendRollout(result *agentscan.Result, group fileGroup, source, target string, excluded []string) {
	sort.Strings(group.Paths)
	primary := group.Paths[0]
	sha := digest.Bytes(group.Data)
	assetID := agentscan.StableID("codex-rollout", group.FileID, primary)
	aliases := append([]string(nil), group.Paths[1:]...)
	metadata, _ := json.Marshal(map[string]any{
		"cwdRewrites": len(group.Rollout.Matches), "parseErrors": group.Rollout.ParseError,
		"fileId": group.FileID, "linkCount": group.LinkCount,
	})
	result.Assets = append(result.Assets, model.Asset{
		ID: assetID, Agent: AgentName, Kind: "rollout", Path: primary, Aliases: aliases, SHA256: sha, Metadata: metadata,
	})
	for _, match := range group.Rollout.Matches {
		relation := model.RelationSource
		if pathmap.RelationTo(match.Value, source, target) == pathmap.UnderSource {
			relation = model.RelationDescendant
		}
		result.References = append(result.References, model.Reference{
			ID: agentscan.StableID("codex-cwd", primary, fmt.Sprint(match.Line)), AssetID: assetID,
			Agent: AgentName, Path: primary, Locator: model.Locator{Line: match.Line, JSONPointer: "/payload/cwd"},
			Value: match.Value, Proposed: match.Proposed, Relation: relation, Classification: model.ClassRewrite,
		})
	}
	if group.LinkCount > uint64(len(group.Paths)) {
		result.Findings = append(result.Findings, model.Finding{
			Code: "codex-untracked-hardlink-alias", Severity: model.SeverityWarning,
			Message: "Codex rollout 还有未被当前 home 列表覆盖的硬链接别名；原位写入仍会同步这些别名",
			Paths:   group.Paths, AssetIDs: []string{assetID},
		})
	}
	if group.Rollout.ParseError > 0 {
		result.Findings = append(result.Findings, model.Finding{
			Code: "codex-jsonl-parse-warning", Severity: model.SeverityWarning,
			Message: "Codex rollout 包含无法解析的 JSONL 行，已识别的 session_meta.cwd 仍可改写",
			Paths:   group.Paths, AssetIDs: []string{assetID},
		})
	}
	params, _ := json.Marshal(operations.CodexRolloutParams{
		Primary: primary, Aliases: aliases, OldRoot: source, NewRoot: target,
		BeforeSHA256: sha, ExpectedRewrites: len(group.Rollout.Matches), ExcludedRoots: excluded,
	})
	result.Candidates = append(result.Candidates, model.Operation{
		ID: agentscan.StableID("codex-rollout", group.FileID, primary), Kind: model.OperationCodexRollout,
		Agent: AgentName, Phase: 30, DependsOn: []string{"workspace-copy"}, Params: params,
	})
}

func appendGlobalState(result *agentscan.Result, group fileGroup, source, target string, excluded []string) {
	sort.Strings(group.Paths)
	primary := group.Paths[0]
	assetID := agentscan.StableID("codex-global-state", group.FileID, primary)
	sha := digest.Bytes(group.Data)
	aliases := append([]string(nil), group.Paths[1:]...)
	result.Assets = append(result.Assets, model.Asset{
		ID: assetID, Agent: AgentName, Kind: "global-state", Path: primary, Aliases: aliases, SHA256: sha,
	})
	for _, match := range group.Global.Matches {
		result.References = append(result.References, model.Reference{
			ID: agentscan.StableID("codex-state-ref", primary, match.Pointer), AssetID: assetID,
			Agent: AgentName, Path: primary, Locator: model.Locator{JSONPointer: match.Pointer},
			Value: match.Value, Proposed: match.Proposed, Relation: model.RelationSource, Classification: model.ClassRewrite,
		})
	}
	for _, match := range group.Global.Unknown {
		result.References = append(result.References, model.Reference{
			ID: agentscan.StableID("codex-state-unknown", primary, match.Pointer), AssetID: assetID,
			Agent: AgentName, Path: primary, Locator: model.Locator{JSONPointer: match.Pointer},
			Value: match.Value, Relation: model.RelationSource, Classification: model.ClassUnknown, Blocking: true,
		})
		result.Findings = append(result.Findings, model.Finding{
			Code: "codex-global-state-unknown-path", Severity: model.SeverityError,
			Message: "Codex 全局状态在未知字段中包含源目录路径，拒绝猜测其语义",
			Paths:   []string{primary}, AssetIDs: []string{assetID}, Blocking: true,
			Resolution: "检查扫描报告中的 JSON Pointer 后扩展字段白名单",
		})
	}
	if len(group.Global.Matches) == 0 {
		return
	}
	params, _ := json.Marshal(operations.CodexGlobalStateParams{
		Path: primary, Aliases: aliases, OldRoot: source, NewRoot: target,
		BeforeSHA256: sha, ExpectedRewrites: len(group.Global.Matches), ExcludedRoots: excluded,
	})
	result.Candidates = append(result.Candidates, model.Operation{
		ID: agentscan.StableID("codex-global-state", group.FileID, primary), Kind: model.OperationCodexGlobalState,
		Agent: AgentName, Phase: 31, DependsOn: []string{"workspace-copy"}, Params: params,
	})
}

func appendSQLite(result *agentscan.Result, path string, rows []sqlitestate.ThreadRow) error {
	beforeFiles, err := databaseDigests(path)
	if err != nil {
		return err
	}
	assetID := agentscan.StableID("codex-sqlite", path)
	metadata, _ := json.Marshal(map[string]any{"rows": len(rows)})
	result.Assets = append(result.Assets, model.Asset{
		ID: assetID, Agent: AgentName, Kind: "sqlite", Path: path, SHA256: beforeFiles[0].SHA256, Metadata: metadata,
	})
	params := operations.CodexSQLiteParams{Path: path, BeforeFiles: beforeFiles}
	for _, row := range rows {
		params.Rows = append(params.Rows, operations.CodexSQLiteRow{ID: row.ID, OldCWD: row.OldCWD, NewCWD: row.NewCWD})
		result.References = append(result.References, model.Reference{
			ID: agentscan.StableID("codex-sqlite-ref", path, row.ID), AssetID: assetID,
			Agent: AgentName, Path: path, Locator: model.Locator{Table: "threads", Row: row.ID, Column: "cwd"},
			Value: row.OldCWD, Proposed: row.NewCWD, Relation: model.RelationSource, Classification: model.ClassRewrite,
		})
	}
	encoded, _ := json.Marshal(params)
	result.Candidates = append(result.Candidates, model.Operation{
		ID: agentscan.StableID("codex-sqlite", path), Kind: model.OperationCodexSQLite,
		Agent: AgentName, Phase: 32, DependsOn: []string{"workspace-copy"}, Params: encoded,
	})
	return nil
}

func databaseDigests(path string) ([]operations.FileDigest, error) {
	paths := []string{path, path + "-wal", path + "-shm"}
	var result []operations.FileDigest
	for _, candidate := range paths {
		if _, err := os.Stat(candidate); os.IsNotExist(err) {
			continue
		} else if err != nil {
			return nil, err
		}
		sha, err := digest.File(candidate)
		if err != nil {
			return nil, err
		}
		result = append(result, operations.FileDigest{Path: candidate, SHA256: sha})
	}
	return result, nil
}

func inspectRollout(data []byte, source, target string, excluded []string) rolloutInspection {
	var result rolloutInspection
	for _, line := range jsonlines.Split(data) {
		if len(bytes.TrimSpace(line.Content)) == 0 {
			continue
		}
		var record struct {
			Type    string `json:"type"`
			Payload struct {
				ID  string `json:"id"`
				CWD string `json:"cwd"`
			} `json:"payload"`
		}
		if err := json.Unmarshal(line.Content, &record); err != nil {
			result.ParseError++
			continue
		}
		if record.Type != "session_meta" {
			continue
		}
		if proposed, changed := pathmap.RewritePrefixExcept(record.Payload.CWD, source, target, excluded); changed {
			result.Matches = append(result.Matches, pathMatch{
				Line: line.Number, Pointer: "/payload/cwd", Value: record.Payload.CWD, Proposed: proposed, ID: record.Payload.ID,
			})
		}
	}
	return result
}

func RewriteRollout(data []byte, source, target string) ([]byte, int, error) {
	return RewriteRolloutExcept(data, source, target, nil)
}

func RewriteRolloutExcept(data []byte, source, target string, excluded []string) ([]byte, int, error) {
	lines := jsonlines.Split(data)
	rewrites := 0
	for index := range lines {
		line := &lines[index]
		var record map[string]json.RawMessage
		if err := json.Unmarshal(line.Content, &record); err != nil {
			continue
		}
		var kind string
		if err := json.Unmarshal(record["type"], &kind); err != nil || kind != "session_meta" {
			continue
		}
		var payload map[string]json.RawMessage
		if err := json.Unmarshal(record["payload"], &payload); err != nil {
			continue
		}
		var cwd string
		if err := json.Unmarshal(payload["cwd"], &cwd); err != nil {
			continue
		}
		proposed, changed := pathmap.RewritePrefixExcept(cwd, source, target, excluded)
		if !changed {
			continue
		}
		encoded, _ := json.Marshal(proposed)
		candidate := bytes.Replace(line.Content, payload["cwd"], encoded, 1)
		var check struct {
			Payload struct {
				CWD string `json:"cwd"`
			} `json:"payload"`
		}
		if err := json.Unmarshal(candidate, &check); err != nil || check.Payload.CWD != proposed {
			payload["cwd"] = encoded
			payloadData, err := json.Marshal(payload)
			if err != nil {
				return nil, rewrites, err
			}
			record["payload"] = payloadData
			candidate, err = json.Marshal(record)
			if err != nil {
				return nil, rewrites, err
			}
		}
		line.Content = candidate
		rewrites++
	}
	return jsonlines.Join(lines), rewrites, nil
}

func inspectGlobalState(data []byte, source, target string, excluded ...string) (globalInspection, error) {
	var result globalInspection
	value, err := jsonx.Decode(data)
	if err != nil {
		return result, err
	}
	jsonx.VisitStrings(value, func(visit jsonx.StringVisit) {
		if ignoredGlobalPointer(visit.Pointer) {
			return
		}
		proposed, changed := pathmap.RewritePrefixExcept(visit.Value, source, target, excluded)
		if !changed {
			return
		}
		match := pathMatch{Pointer: visit.Pointer, Value: visit.Value, Proposed: proposed}
		if allowedGlobalPointer(visit.Pointer) {
			result.Matches = append(result.Matches, match)
		} else {
			result.Unknown = append(result.Unknown, match)
		}
	})
	return result, nil
}

func ignoredGlobalPointer(pointer string) bool {
	return strings.HasPrefix(pointer, "/electron-persisted-atom-state/prompt-history/")
}

func RewriteGlobalState(data []byte, source, target string) ([]byte, int, error) {
	return RewriteGlobalStateExcept(data, source, target, nil)
}

func RewriteGlobalStateExcept(data []byte, source, target string, excluded []string) ([]byte, int, error) {
	value, err := jsonx.Decode(data)
	if err != nil {
		return nil, 0, err
	}
	count := jsonx.RewriteStrings(value, func(pointer, value string) (string, bool) {
		if !allowedGlobalPointer(pointer) {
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

func allowedGlobalPointer(pointer string) bool {
	parts := strings.Split(pointer, "/")
	if len(parts) == 3 && (parts[1] == "project-order" || parts[1] == "active-workspace-roots") {
		return true
	}
	if len(parts) == 3 && parts[1] == "electron-saved-workspace-roots" {
		_, err := strconv.Atoi(parts[2])
		return err == nil
	}
	if len(parts) == 5 && parts[1] == "local-projects" && parts[3] == "rootPaths" {
		_, err := strconv.Atoi(parts[4])
		return err == nil
	}
	return len(parts) == 4 && parts[1] == "thread-project-assignments" && parts[3] == "cwd"
}

func appendUniquePath(paths []string, path string) []string {
	key := pathmap.CompareKey(path)
	for _, existing := range paths {
		if pathmap.CompareKey(existing) == key {
			return paths
		}
	}
	return append(paths, path)
}

func sortedGroups(groups map[string]*fileGroup) []fileGroup {
	result := make([]fileGroup, 0, len(groups))
	for _, group := range groups {
		sort.Strings(group.Paths)
		result = append(result, *group)
	}
	sort.Slice(result, func(i, j int) bool { return result[i].Paths[0] < result[j].Paths[0] })
	return result
}

func sortResult(result *agentscan.Result) {
	sort.Slice(result.Assets, func(i, j int) bool { return result.Assets[i].Path < result.Assets[j].Path })
	sort.Slice(result.References, func(i, j int) bool {
		if result.References[i].Path == result.References[j].Path {
			if result.References[i].Locator.Line == result.References[j].Locator.Line {
				return result.References[i].Locator.JSONPointer < result.References[j].Locator.JSONPointer
			}
			return result.References[i].Locator.Line < result.References[j].Locator.Line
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
