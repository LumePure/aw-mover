package claude

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/LumePure/aw-mover/internal/agentscan"
	"github.com/LumePure/aw-mover/internal/digest"
	"github.com/LumePure/aw-mover/internal/jsonlines"
	"github.com/LumePure/aw-mover/internal/model"
	"github.com/LumePure/aw-mover/internal/operations"
	"github.com/LumePure/aw-mover/internal/pathmap"
)

const AgentName = "claude"

type inspection struct {
	Matches    []cwdMatch
	OtherCWDs  int
	ParseError int
}

type cwdMatch struct {
	Line     int
	Value    string
	Proposed string
}

func Scan(home, source, target string, excluded ...string) (agentscan.Result, error) {
	var result agentscan.Result
	projects := filepath.Join(home, "projects")
	if info, err := os.Stat(projects); os.IsNotExist(err) {
		return result, nil
	} else if err != nil {
		return result, fmt.Errorf("inspect Claude home %s: %w", home, err)
	} else if !info.IsDir() {
		return result, fmt.Errorf("Claude projects path is not a directory: %s", projects)
	}
	result.Homes = append(result.Homes, model.AgentHome{Agent: AgentName, Path: home})

	sourceBucket := filepath.Join(projects, pathmap.EncodeClaudeBucket(source))
	targetBucket := filepath.Join(projects, pathmap.EncodeClaudeBucket(target))
	relevantInSourceBucket := map[string]struct{}{}
	allInSourceBucket := map[string]struct{}{}

	err := filepath.WalkDir(projects, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() || !strings.EqualFold(filepath.Ext(path), ".jsonl") {
			return nil
		}
		if pathmap.CompareKey(filepath.Dir(path)) == pathmap.CompareKey(sourceBucket) {
			allInSourceBucket[pathmap.CompareKey(path)] = struct{}{}
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		inspected := inspectSession(data, source, target, excluded)
		if len(inspected.Matches) == 0 {
			return nil
		}
		if pathmap.CompareKey(filepath.Dir(path)) == pathmap.CompareKey(sourceBucket) {
			relevantInSourceBucket[pathmap.CompareKey(path)] = struct{}{}
		}
		return appendSession(&result, home, path, targetBucket, source, target, excluded, data, inspected)
	})
	if err != nil {
		return result, fmt.Errorf("scan Claude sessions: %w", err)
	}

	memorySource := filepath.Join(sourceBucket, "memory")
	if info, err := os.Stat(memorySource); err == nil && info.IsDir() {
		memoryTarget := filepath.Join(targetBucket, "memory")
		if pathmap.CompareKey(memorySource) == pathmap.CompareKey(memoryTarget) {
			result.Findings = append(result.Findings, model.Finding{
				Code: "claude-memory-shared-bucket", Severity: model.SeverityWarning,
				Message: "Claude 源目录与目标目录编码到同一个项目桶，memory 保持原位",
				Paths:   []string{memorySource},
			})
		} else if len(allInSourceBucket) != len(relevantInSourceBucket) {
			result.Findings = append(result.Findings, model.Finding{
				Code: "claude-memory-ambiguous", Severity: model.SeverityError,
				Message: "Claude 项目桶包含其他工作区会话，无法安全判定 memory 的归属",
				Paths:   []string{memorySource}, Blocking: true,
				Resolution: "手工拆分该项目桶的 memory 后重新扫描",
			})
		} else if _, err := os.Stat(memoryTarget); err == nil {
			result.Findings = append(result.Findings, model.Finding{
				Code: "claude-memory-target-conflict", Severity: model.SeverityError,
				Message: "Claude 目标项目桶已经存在 memory，首版不自动合并",
				Paths:   []string{memorySource, memoryTarget}, Blocking: true,
			})
		} else if !os.IsNotExist(err) {
			return result, err
		} else {
			params, _ := json.Marshal(operations.ClaudeMemoryParams{SourceDir: memorySource, TargetDir: memoryTarget})
			result.Candidates = append(result.Candidates, model.Operation{
				ID: agentscan.StableID("claude-memory", memorySource), Kind: model.OperationClaudeMemory,
				Agent: AgentName, Phase: 31, DependsOn: []string{"workspace-copy"}, Params: params,
			})
		}
	} else if err != nil && !os.IsNotExist(err) {
		return result, err
	}

	sortResult(&result)
	return result, nil
}

func appendSession(result *agentscan.Result, home, sourceFile, targetBucket, oldRoot, newRoot string, excluded []string, data []byte, inspected inspection) error {
	sessionID := strings.TrimSuffix(filepath.Base(sourceFile), filepath.Ext(sourceFile))
	targetFile := filepath.Join(targetBucket, sessionID+".jsonl")
	sourceSidecar := filepath.Join(filepath.Dir(sourceFile), sessionID)
	targetSidecar := filepath.Join(targetBucket, sessionID)
	if pathmap.CompareKey(sourceFile) != pathmap.CompareKey(targetFile) {
		if _, err := os.Lstat(targetFile); err == nil {
			result.Findings = append(result.Findings, conflictFinding("claude-session-target-conflict", sourceFile, targetFile))
			return nil
		} else if !os.IsNotExist(err) {
			return err
		}
		if _, err := os.Lstat(sourceSidecar); err == nil {
			if _, targetErr := os.Lstat(targetSidecar); targetErr == nil {
				result.Findings = append(result.Findings, conflictFinding("claude-sidecar-target-conflict", sourceSidecar, targetSidecar))
				return nil
			} else if !os.IsNotExist(targetErr) {
				return targetErr
			}
		} else if !os.IsNotExist(err) {
			return err
		}
	}

	sha := digest.Bytes(data)
	assetID := agentscan.StableID("claude-session", sourceFile)
	metadata, _ := json.Marshal(map[string]any{
		"sessionId": sessionID, "cwdRewrites": len(inspected.Matches),
		"otherCwds": inspected.OtherCWDs, "parseErrors": inspected.ParseError,
	})
	result.Assets = append(result.Assets, model.Asset{
		ID: assetID, Agent: AgentName, Kind: "session", Path: sourceFile, SHA256: sha, Metadata: metadata,
	})
	for _, match := range inspected.Matches {
		relation := model.RelationSource
		if pathmap.RelationTo(match.Value, oldRoot, newRoot) == pathmap.UnderSource {
			relation = model.RelationDescendant
		}
		result.References = append(result.References, model.Reference{
			ID: agentscan.StableID("claude-cwd", sourceFile, fmt.Sprint(match.Line)), AssetID: assetID,
			Agent: AgentName, Path: sourceFile, Locator: model.Locator{Line: match.Line, JSONPointer: "/cwd"},
			Value: match.Value, Proposed: match.Proposed, Relation: relation, Classification: model.ClassRewrite,
		})
	}
	if inspected.ParseError > 0 {
		result.Findings = append(result.Findings, model.Finding{
			Code: "claude-jsonl-parse-warning", Severity: model.SeverityWarning,
			Message: "Claude 会话包含无法解析的 JSONL 行，已识别的 cwd 仍可迁移",
			Paths:   []string{sourceFile}, AssetIDs: []string{assetID},
		})
	}
	if inspected.OtherCWDs > 0 {
		result.Findings = append(result.Findings, model.Finding{
			Code: "claude-session-mixed-cwd", Severity: model.SeverityWarning,
			Message: "Claude 会话还包含源目录以外的 cwd，仅改写源目录前缀",
			Paths:   []string{sourceFile}, AssetIDs: []string{assetID},
		})
	}
	params, _ := json.Marshal(operations.ClaudeSessionParams{
		Home: home, SessionID: sessionID, SourceFile: sourceFile, TargetFile: targetFile,
		OldRoot: oldRoot, NewRoot: newRoot, BeforeSHA256: sha, ExpectedRewrites: len(inspected.Matches), ExcludedRoots: excluded,
	})
	if info, err := os.Stat(sourceSidecar); err == nil && info.IsDir() {
		var decoded operations.ClaudeSessionParams
		_ = json.Unmarshal(params, &decoded)
		decoded.SourceSidecar = sourceSidecar
		decoded.TargetSidecar = targetSidecar
		params, _ = json.Marshal(decoded)
	}
	result.Candidates = append(result.Candidates, model.Operation{
		ID: agentscan.StableID("claude-session", sourceFile), Kind: model.OperationClaudeSession,
		Agent: AgentName, Phase: 30, DependsOn: []string{"workspace-copy"}, Params: params,
	})
	return nil
}

func inspectSession(data []byte, source, target string, excluded []string) inspection {
	var result inspection
	for _, line := range jsonlines.Split(data) {
		if len(bytes.TrimSpace(line.Content)) == 0 {
			continue
		}
		var record struct {
			CWD string `json:"cwd"`
		}
		if err := json.Unmarshal(line.Content, &record); err != nil {
			result.ParseError++
			continue
		}
		if record.CWD == "" {
			continue
		}
		if proposed, changed := pathmap.RewritePrefixExcept(record.CWD, source, target, excluded); changed {
			result.Matches = append(result.Matches, cwdMatch{Line: line.Number, Value: record.CWD, Proposed: proposed})
		} else {
			result.OtherCWDs++
		}
	}
	return result
}

func RewriteSession(data []byte, source, target string) ([]byte, int, error) {
	return RewriteSessionExcept(data, source, target, nil)
}

func RewriteSessionExcept(data []byte, source, target string, excluded []string) ([]byte, int, error) {
	lines := jsonlines.Split(data)
	rewrites := 0
	for index := range lines {
		line := &lines[index]
		if len(bytes.TrimSpace(line.Content)) == 0 {
			continue
		}
		var record map[string]json.RawMessage
		if err := json.Unmarshal(line.Content, &record); err != nil {
			continue
		}
		raw, ok := record["cwd"]
		if !ok {
			continue
		}
		var cwd string
		if err := json.Unmarshal(raw, &cwd); err != nil {
			continue
		}
		proposed, changed := pathmap.RewritePrefixExcept(cwd, source, target, excluded)
		if !changed {
			continue
		}
		encoded, _ := json.Marshal(proposed)
		candidate := bytes.Replace(line.Content, raw, encoded, 1)
		var check struct {
			CWD string `json:"cwd"`
		}
		if err := json.Unmarshal(candidate, &check); err != nil || check.CWD != proposed {
			record["cwd"] = encoded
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

func conflictFinding(code string, paths ...string) model.Finding {
	return model.Finding{
		Code: code, Severity: model.SeverityError, Message: "Claude 目标会话资产已存在，拒绝覆盖",
		Paths: paths, Blocking: true, Resolution: "确认目标资产后手工处理冲突",
	}
}

func sortResult(result *agentscan.Result) {
	sort.Slice(result.Assets, func(i, j int) bool { return result.Assets[i].Path < result.Assets[j].Path })
	sort.Slice(result.References, func(i, j int) bool {
		if result.References[i].Path == result.References[j].Path {
			return result.References[i].Locator.Line < result.References[j].Locator.Line
		}
		return result.References[i].Path < result.References[j].Path
	})
	sort.Slice(result.Candidates, func(i, j int) bool { return result.Candidates[i].ID < result.Candidates[j].ID })
}
