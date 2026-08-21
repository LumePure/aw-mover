package transaction

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"time"

	"github.com/LumePure/aw-mover/internal/digest"
	"github.com/LumePure/aw-mover/internal/model"
	"github.com/LumePure/aw-mover/internal/operations"
	"github.com/LumePure/aw-mover/internal/pathmap"
	"github.com/LumePure/aw-mover/internal/processcheck"
	"github.com/LumePure/aw-mover/internal/state"
	"github.com/LumePure/aw-mover/internal/workspace"
)

type ApplyOptions struct {
	SkipProcessCheck bool
}

type UndoOptions struct {
	Force            bool
	SkipProcessCheck bool
}

type executor struct {
	plan        model.Plan
	journal     *model.Journal
	journalPath string
	txDir       string
}

func Apply(ctx context.Context, planPath string, options ApplyOptions) (string, model.Journal, error) {
	var journal model.Journal
	release, err := acquireLock()
	if err != nil {
		return "", journal, err
	}
	defer release()
	if !options.SkipProcessCheck {
		if err := processcheck.EnsureAgentsStopped(); err != nil {
			return "", journal, err
		}
	}
	var plan model.Plan
	if err := state.ReadJSON(planPath, &plan); err != nil {
		return "", journal, err
	}
	if err := validatePlan(plan); err != nil {
		return "", journal, err
	}
	current, err := workspace.ScanWithOptions(plan.Source, plan.Target, plan.Excludes, workspace.ScanOptions{MergeExisting: plan.MergeExisting})
	if err != nil {
		return "", journal, err
	}
	if current.Manifest.TreeDigest != plan.Workspace.TreeDigest || !reflect.DeepEqual(current.Manifest, plan.Workspace) {
		return "", journal, fmt.Errorf("workspace changed since plan %s was created", plan.ID)
	}
	if currentHasBlocking(current.Findings, plan) {
		return "", journal, fmt.Errorf("workspace preflight has blocking findings")
	}

	id, err := state.NewID("tx")
	if err != nil {
		return "", journal, err
	}
	txDir, err := state.TransactionDir(id)
	if err != nil {
		return "", journal, err
	}
	internalPlanPath := filepath.Join(txDir, "plan.json")
	if err := state.WriteJSONAtomic(internalPlanPath, plan); err != nil {
		return "", journal, err
	}
	planSHA, err := digest.File(internalPlanPath)
	if err != nil {
		return "", journal, err
	}
	journalPath := filepath.Join(txDir, "journal.json")
	now := time.Now().UTC()
	journal = model.Journal{
		SchemaVersion: model.SchemaVersion, ID: id, PlanID: plan.ID, PlanPath: internalPlanPath,
		PlanSHA256: planSHA, CreatedAt: now, UpdatedAt: now, State: "applying",
		Source: plan.Source, Target: plan.Target,
	}
	for _, operation := range plan.Operations {
		journal.Steps = append(journal.Steps, model.StepRecord{OperationID: operation.ID, Status: "pending"})
	}
	exec := executor{plan: plan, journal: &journal, journalPath: journalPath, txDir: txDir}
	if err := exec.save(); err != nil {
		return journalPath, journal, err
	}
	completed := map[string]struct{}{}
	for index, operation := range plan.Operations {
		for _, dependency := range operation.DependsOn {
			if _, ok := completed[dependency]; !ok {
				return journalPath, journal, fmt.Errorf("operation %s dependency %s is incomplete", operation.ID, dependency)
			}
		}
		step := &journal.Steps[index]
		step.Status = "running"
		step.StartedAt = time.Now().UTC()
		if err := exec.save(); err != nil {
			return journalPath, journal, err
		}
		if err := exec.applyOperation(ctx, operation, step); err != nil {
			step.Status = "failed"
			step.Error = err.Error()
			step.FinishedAt = time.Now().UTC()
			journal.State = "failed"
			journal.Error = err.Error()
			_ = exec.save()
			if rollbackErr := exec.rollback(true); rollbackErr != nil {
				journal.State = "rollback-failed"
				journal.Error = fmt.Sprintf("apply: %v; rollback: %v", err, rollbackErr)
				_ = exec.save()
				return journalPath, journal, fmt.Errorf("apply failed: %w; rollback failed: %v", err, rollbackErr)
			}
			journal.State = "rolled-back"
			_ = exec.save()
			return journalPath, journal, fmt.Errorf("apply failed and was rolled back: %w", err)
		}
		if err := exec.captureAfter(step); err != nil {
			step.Status = "failed"
			step.Error = err.Error()
			journal.State = "failed"
			_ = exec.save()
			if rollbackErr := exec.rollback(true); rollbackErr != nil {
				return journalPath, journal, fmt.Errorf("capture after-state: %w; rollback: %v", err, rollbackErr)
			}
			journal.State = "rolled-back"
			_ = exec.save()
			return journalPath, journal, err
		}
		step.Status = "completed"
		step.FinishedAt = time.Now().UTC()
		completed[operation.ID] = struct{}{}
		if err := exec.save(); err != nil {
			return journalPath, journal, err
		}
	}
	journal.State = "applied"
	journal.Error = ""
	if err := exec.save(); err != nil {
		return journalPath, journal, err
	}
	return journalPath, journal, nil
}

func (e *executor) save() error {
	e.journal.UpdatedAt = time.Now().UTC()
	return state.WriteJSONAtomic(e.journalPath, e.journal)
}

func validatePlan(plan model.Plan) error {
	if plan.SchemaVersion != model.SchemaVersion {
		return fmt.Errorf("unsupported plan schema version %d", plan.SchemaVersion)
	}
	if plan.ID == "" || plan.Source == "" || plan.Target == "" {
		return fmt.Errorf("plan is missing required identity or paths")
	}
	if plan.HasBlockingFindings() {
		return fmt.Errorf("plan %s has blocking findings", plan.ID)
	}
	if len(plan.Operations) == 0 {
		return fmt.Errorf("plan %s has no operations", plan.ID)
	}
	return nil
}

func currentHasBlocking(findings []model.Finding, plan model.Plan) bool {
	reviewed := reviewedFindingPaths(plan)
	for _, finding := range findings {
		if !finding.Blocking {
			continue
		}
		if finding.Code == "unknown-workspace-reference" && len(finding.Paths) == 1 {
			if _, ok := reviewed[pathmap.CompareKey(finding.Paths[0])]; ok {
				continue
			}
		}
		if finding.Blocking {
			return true
		}
	}
	return false
}

func reviewedFindingPaths(plan model.Plan) map[string]struct{} {
	paths := map[string]struct{}{}
	for _, reference := range plan.ReviewedReferences {
		if reference.Path == "" {
			continue
		}
		switch reference.Classification {
		case model.ClassRewrite, model.ClassHistorical, model.ClassExternal:
			paths[pathmap.CompareKey(reference.Path)] = struct{}{}
		}
	}
	// Plans created before reviewedReferences was persisted can still be
	// applied when their reviewed rewrite operation is present.
	for _, operation := range plan.Operations {
		if operation.ID != model.OperationWorkspaceRewriteReviewed || operation.Kind != model.OperationWorkspaceRewriteText {
			continue
		}
		var params operations.WorkspaceRewriteTextParams
		if err := json.Unmarshal(operation.Params, &params); err != nil {
			continue
		}
		for _, relative := range params.RelativePaths {
			paths[pathmap.CompareKey(filepath.Join(plan.Source, filepath.FromSlash(relative)))] = struct{}{}
		}
	}
	return paths
}

func acquireLock() (func(), error) {
	root, err := state.Root()
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(root, 0o755); err != nil {
		return nil, err
	}
	path := filepath.Join(root, "transaction.lock")
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		if os.IsExist(err) {
			return nil, fmt.Errorf("another transaction is active or left a stale lock: %s", path)
		}
		return nil, err
	}
	_, _ = fmt.Fprintf(file, "pid=%d\ncreated=%s\n", os.Getpid(), time.Now().UTC().Format(time.RFC3339Nano))
	_ = file.Close()
	return func() { _ = os.Remove(path) }, nil
}
