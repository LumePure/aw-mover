package planner

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"sort"
	"time"

	"github.com/LumePure/aw-mover/internal/model"
	"github.com/LumePure/aw-mover/internal/operations"
	"github.com/LumePure/aw-mover/internal/state"
)

func Create(report model.ScanReport) (model.Plan, error) {
	return CreateWithResolutions(report, nil)
}

func CreateWithResolutions(report model.ScanReport, resolutions map[string]model.Classification) (model.Plan, error) {
	var plan model.Plan
	if report.SchemaVersion != model.SchemaVersion {
		return plan, fmt.Errorf("unsupported scan schema version %d", report.SchemaVersion)
	}
	resolved, reviewedReferences, err := resolveWorkspaceReferences(report, resolutions)
	if err != nil {
		return plan, err
	}
	report = resolved
	if report.HasBlockingFindings() {
		return plan, fmt.Errorf("scan %s has blocking findings", report.ID)
	}
	if len(report.Candidates) == 0 {
		return plan, fmt.Errorf("scan %s has no candidate operations", report.ID)
	}
	operations := append([]model.Operation(nil), report.Candidates...)
	sort.Slice(operations, func(i, j int) bool {
		if operations[i].Phase == operations[j].Phase {
			return operations[i].ID < operations[j].ID
		}
		return operations[i].Phase < operations[j].Phase
	})
	if err := validateDependencies(operations); err != nil {
		return plan, err
	}
	id, err := state.NewID("plan")
	if err != nil {
		return plan, err
	}
	plan = model.Plan{
		SchemaVersion: model.SchemaVersion, ID: id, ScanID: report.ID, CreatedAt: time.Now().UTC(),
		Source: report.Source, Target: report.Target, Excludes: append([]string(nil), report.Excludes...),
		MergeExisting:      report.MergeExisting,
		Workspace:          report.Workspace,
		AgentHomes:         append([]model.AgentHome(nil), report.AgentHomes...),
		ReviewedReferences: reviewedReferences,
		Findings:           append([]model.Finding(nil), report.Findings...),
		Operations:         operations,
	}
	return plan, nil
}

func resolveWorkspaceReferences(report model.ScanReport, resolutions map[string]model.Classification) (model.ScanReport, []model.ReviewedReference, error) {
	known := map[string]struct{}{}
	resolvedPaths := map[string]struct{}{}
	rewritePaths := map[string]struct{}{}
	reviewedByPath := map[string]model.ReviewedReference{}
	for index := range report.References {
		reference := &report.References[index]
		if reference.Classification != model.ClassUnknown || !reference.Blocking || reference.Agent != "" {
			continue
		}
		known[reference.ID] = struct{}{}
		classification, ok := resolutions[reference.ID]
		if !ok {
			continue
		}
		switch classification {
		case model.ClassRewrite, model.ClassHistorical, model.ClassExternal:
		default:
			return report, nil, fmt.Errorf("invalid resolution %q for %s", classification, reference.ID)
		}
		key := filepath.Clean(reference.Path)
		if previous, exists := reviewedByPath[key]; exists && previous.Classification != classification {
			return report, nil, fmt.Errorf("conflicting resolutions for %s", reference.Path)
		}
		reviewedByPath[key] = model.ReviewedReference{ID: reference.ID, Path: reference.Path, Classification: classification}
		reference.Classification = classification
		reference.Blocking = false
		resolvedPaths[reference.Path] = struct{}{}
		if classification == model.ClassRewrite {
			rel, err := filepath.Rel(report.Source, reference.Path)
			if err != nil || rel == "." || filepath.IsAbs(rel) || rel == ".." {
				return report, nil, fmt.Errorf("reference %s is not inside the source workspace", reference.ID)
			}
			rewritePaths[filepath.ToSlash(rel)] = struct{}{}
		}
	}
	for id := range resolutions {
		if _, ok := known[id]; !ok {
			return report, nil, fmt.Errorf("resolution references unknown or non-workspace id %s", id)
		}
	}
	if len(resolvedPaths) > 0 {
		findings := report.Findings[:0]
		for _, finding := range report.Findings {
			if finding.Code == "unknown-workspace-reference" && len(finding.Paths) == 1 {
				if _, ok := resolvedPaths[finding.Paths[0]]; ok {
					continue
				}
			}
			findings = append(findings, finding)
		}
		report.Findings = findings
	}
	if len(rewritePaths) > 0 {
		expandHardlinkPaths(report.Workspace, rewritePaths)
		if err := mergeRewritePaths(&report, rewritePaths); err != nil {
			return report, nil, err
		}
	}
	reviewed := make([]model.ReviewedReference, 0, len(reviewedByPath))
	for _, reference := range reviewedByPath {
		reviewed = append(reviewed, reference)
	}
	sort.Slice(reviewed, func(i, j int) bool {
		if reviewed[i].Path == reviewed[j].Path {
			return reviewed[i].ID < reviewed[j].ID
		}
		return reviewed[i].Path < reviewed[j].Path
	})
	return report, reviewed, nil
}

func expandHardlinkPaths(manifest model.WorkspaceManifest, paths map[string]struct{}) {
	peers := map[string][]string{}
	byPath := map[string]model.FileEntry{}
	for _, entry := range manifest.Files {
		rel := filepath.ToSlash(entry.Path)
		byPath[rel] = entry
		if entry.InternalRefs > 1 && entry.FileID != "" {
			peers[entry.FileID] = append(peers[entry.FileID], rel)
		}
	}
	for rel := range paths {
		entry, ok := byPath[filepath.ToSlash(rel)]
		if !ok || entry.FileID == "" {
			continue
		}
		for _, peer := range peers[entry.FileID] {
			paths[peer] = struct{}{}
		}
	}
}

func mergeRewritePaths(report *model.ScanReport, paths map[string]struct{}) error {
	for index := range report.Candidates {
		candidate := &report.Candidates[index]
		if candidate.Kind != model.OperationWorkspaceRewriteText {
			continue
		}
		var params operations.WorkspaceRewriteTextParams
		if err := json.Unmarshal(candidate.Params, &params); err != nil {
			return err
		}
		for _, path := range params.RelativePaths {
			paths[filepath.ToSlash(path)] = struct{}{}
		}
		params.RelativePaths = sortedKeys(paths)
		candidate.Params, _ = json.Marshal(params)
		return nil
	}
	params := operations.WorkspaceRewriteTextParams{
		TargetRoot: report.Target, RelativePaths: sortedKeys(paths), OldRoot: report.Source, NewRoot: report.Target,
	}
	encoded, _ := json.Marshal(params)
	report.Candidates = append(report.Candidates, model.Operation{
		ID: model.OperationWorkspaceRewriteReviewed, Kind: model.OperationWorkspaceRewriteText,
		Phase: 20, DependsOn: []string{"workspace-copy"}, Params: encoded,
	})
	return nil
}

func sortedKeys(values map[string]struct{}) []string {
	result := make([]string, 0, len(values))
	for value := range values {
		result = append(result, value)
	}
	sort.Strings(result)
	return result
}

func validateDependencies(operations []model.Operation) error {
	byID := map[string]model.Operation{}
	for _, operation := range operations {
		if _, exists := byID[operation.ID]; exists {
			return fmt.Errorf("duplicate operation id: %s", operation.ID)
		}
		byID[operation.ID] = operation
	}
	for _, operation := range operations {
		for _, dependency := range operation.DependsOn {
			dep, exists := byID[dependency]
			if !exists {
				return fmt.Errorf("operation %s depends on missing %s", operation.ID, dependency)
			}
			if dep.Phase >= operation.Phase {
				return fmt.Errorf("operation %s depends on non-earlier operation %s", operation.ID, dependency)
			}
		}
	}
	return nil
}
