package transaction

import (
	"context"
	"fmt"
	"path/filepath"

	"github.com/LumePure/aw-mover/internal/digest"
	"github.com/LumePure/aw-mover/internal/fileid"
	"github.com/LumePure/aw-mover/internal/fsops"
	"github.com/LumePure/aw-mover/internal/model"
	"github.com/LumePure/aw-mover/internal/operations"
	"github.com/LumePure/aw-mover/internal/pathmap"
	"github.com/LumePure/aw-mover/internal/sqlitestate"
	"github.com/LumePure/aw-mover/internal/state"
)

func Verify(ctx context.Context, journalPath string) error {
	journal, plan, err := loadJournalAndPlan(journalPath)
	if err != nil {
		return err
	}
	if journal.State != "applied" {
		return fmt.Errorf("journal state is %s, want applied", journal.State)
	}
	operationsByID := make(map[string]model.Operation, len(plan.Operations))
	for _, operation := range plan.Operations {
		operationsByID[operation.ID] = operation
	}
	hashOverrides := map[string]string{}
	for _, step := range journal.Steps {
		if step.Status != "completed" {
			return fmt.Errorf("operation %s is %s", step.OperationID, step.Status)
		}
		operation, ok := operationsByID[step.OperationID]
		if !ok {
			return fmt.Errorf("journal references unknown operation %s", step.OperationID)
		}
		if operation.Kind == model.OperationWorkspaceRewriteText {
			for _, backup := range step.Backups {
				if relation := pathmap.RelationTo(backup.Path, plan.Target, ""); relation == pathmap.UnderSource {
					rel, err := filepath.Rel(plan.Target, backup.Path)
					if err != nil {
						return err
					}
					hashOverrides[filepath.ToSlash(rel)] = backup.AfterDigest
				}
			}
		}
		if operation.Kind == model.OperationWorkspaceCopy || operation.Kind == model.OperationCodexSQLite {
			continue
		}
		for _, backup := range step.Backups {
			if err := verifyAfterBackup(backup); err != nil {
				return err
			}
		}
	}
	verifyWorkspace := fsops.VerifyWorkspace
	if plan.MergeExisting {
		verifyWorkspace = fsops.VerifyWorkspaceSubset
	}
	if err := verifyWorkspace(plan.Target, plan.Workspace, plan.Source, plan.Target, hashOverrides); err != nil {
		return fmt.Errorf("verify workspace: %w", err)
	}
	for _, operation := range plan.Operations {
		if operation.Kind != model.OperationCodexSQLite {
			continue
		}
		var params operations.CodexSQLiteParams
		if err := decodeParams(operation, &params); err != nil {
			return err
		}
		rows := make([]sqlitestate.ThreadRow, 0, len(params.Rows))
		for _, row := range params.Rows {
			rows = append(rows, sqlitestate.ThreadRow{ID: row.ID, OldCWD: row.OldCWD, NewCWD: row.NewCWD})
		}
		if err := sqlitestate.VerifyThreadRows(ctx, params.Path, rows, false); err != nil {
			return fmt.Errorf("verify Codex SQLite: %w", err)
		}
	}
	return nil
}

func verifyAfterBackup(backup model.BackupEntry) error {
	current, err := digest.Path(backup.Path)
	if err != nil {
		return err
	}
	if current != backup.AfterDigest {
		return fmt.Errorf("verification digest mismatch: %s", backup.Path)
	}
	if len(backup.Aliases) == 0 {
		return nil
	}
	primaryID, _, err := fileid.Read(backup.Path)
	if err != nil {
		return err
	}
	for _, alias := range backup.Aliases {
		aliasDigest, err := digest.Path(alias)
		if err != nil {
			return err
		}
		if aliasDigest != backup.AfterDigest {
			return fmt.Errorf("verification hardlink alias digest mismatch: %s", alias)
		}
		aliasID, _, err := fileid.Read(alias)
		if err != nil {
			return err
		}
		if primaryID != "" && aliasID != primaryID {
			return fmt.Errorf("verification hardlink alias diverged: %s", alias)
		}
	}
	return nil
}

func loadJournalAndPlan(journalPath string) (model.Journal, model.Plan, error) {
	var journal model.Journal
	var plan model.Plan
	if err := state.ReadJSON(journalPath, &journal); err != nil {
		return journal, plan, err
	}
	if journal.SchemaVersion != model.SchemaVersion {
		return journal, plan, fmt.Errorf("unsupported journal schema version %d", journal.SchemaVersion)
	}
	sha, err := digest.File(journal.PlanPath)
	if err != nil {
		return journal, plan, err
	}
	if sha != journal.PlanSHA256 {
		return journal, plan, fmt.Errorf("transaction plan digest mismatch: %s", journal.PlanPath)
	}
	if err := state.ReadJSON(journal.PlanPath, &plan); err != nil {
		return journal, plan, err
	}
	if plan.ID != journal.PlanID {
		return journal, plan, fmt.Errorf("journal plan id mismatch")
	}
	return journal, plan, nil
}
