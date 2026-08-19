package scanner

import (
	"context"
	"fmt"
	"sort"
	"time"

	"github.com/Q561608501/aw-mover/internal/agents"
	"github.com/Q561608501/aw-mover/internal/model"
	"github.com/Q561608501/aw-mover/internal/pathmap"
	"github.com/Q561608501/aw-mover/internal/state"
	"github.com/Q561608501/aw-mover/internal/workspace"
)

type Options struct {
	Source   string
	Target   string
	Excludes []string
	Agents   agents.Options
}

func Scan(ctx context.Context, options Options) (model.ScanReport, error) {
	var report model.ScanReport
	source, err := pathmap.CleanInput(options.Source)
	if err != nil {
		return report, fmt.Errorf("source: %w", err)
	}
	target, err := pathmap.CleanInput(options.Target)
	if err != nil {
		return report, fmt.Errorf("target: %w", err)
	}
	workspaceResult, err := workspace.Scan(source, target, options.Excludes)
	if err != nil {
		return report, err
	}
	agentResult, err := agents.Scan(ctx, source, target, options.Agents)
	if err != nil {
		return report, err
	}
	id, err := state.NewID("scan")
	if err != nil {
		return report, err
	}
	report = model.ScanReport{
		SchemaVersion: model.SchemaVersion, ID: id, CreatedAt: time.Now().UTC(),
		Source: source, Target: target, Excludes: workspaceResult.Excludes,
		Workspace:  workspaceResult.Manifest,
		AgentHomes: agentResult.Homes,
		Assets:     append([]model.Asset(nil), agentResult.Assets...),
		References: append(workspaceResult.References, agentResult.References...),
		Findings:   append(workspaceResult.Findings, agentResult.Findings...),
		Candidates: append(workspaceResult.Candidates, agentResult.Candidates...),
	}
	sortReport(&report)
	if err := validateOperationIDs(report.Candidates); err != nil {
		return report, err
	}
	return report, nil
}

func sortReport(report *model.ScanReport) {
	sort.Slice(report.AgentHomes, func(i, j int) bool {
		if report.AgentHomes[i].Agent == report.AgentHomes[j].Agent {
			return report.AgentHomes[i].Path < report.AgentHomes[j].Path
		}
		return report.AgentHomes[i].Agent < report.AgentHomes[j].Agent
	})
	sort.Slice(report.Assets, func(i, j int) bool { return report.Assets[i].ID < report.Assets[j].ID })
	sort.Slice(report.References, func(i, j int) bool { return report.References[i].ID < report.References[j].ID })
	sort.Slice(report.Findings, func(i, j int) bool {
		if report.Findings[i].Severity == report.Findings[j].Severity {
			return report.Findings[i].Code < report.Findings[j].Code
		}
		return report.Findings[i].Severity > report.Findings[j].Severity
	})
	sort.Slice(report.Candidates, func(i, j int) bool {
		if report.Candidates[i].Phase == report.Candidates[j].Phase {
			return report.Candidates[i].ID < report.Candidates[j].ID
		}
		return report.Candidates[i].Phase < report.Candidates[j].Phase
	})
}

func validateOperationIDs(operations []model.Operation) error {
	seen := map[string]struct{}{}
	for _, operation := range operations {
		if operation.ID == "" {
			return fmt.Errorf("operation has empty id")
		}
		if _, exists := seen[operation.ID]; exists {
			return fmt.Errorf("duplicate operation id: %s", operation.ID)
		}
		seen[operation.ID] = struct{}{}
	}
	return nil
}
