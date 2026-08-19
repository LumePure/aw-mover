package transaction

import (
	"context"
	"fmt"
	"time"

	"github.com/Q561608501/aw-mover/internal/model"
	"github.com/Q561608501/aw-mover/internal/processcheck"
)

func Undo(_ context.Context, journalPath string, options UndoOptions) (model.Journal, error) {
	journal, plan, err := loadJournalAndPlan(journalPath)
	if err != nil {
		return journal, err
	}
	if journal.State == "undone" || journal.State == "rolled-back" {
		return journal, nil
	}
	release, err := acquireLock()
	if err != nil {
		return journal, err
	}
	defer release()
	if !options.SkipProcessCheck {
		if err := processcheck.EnsureAgentsStopped(); err != nil {
			return journal, err
		}
	}
	exec := executor{plan: plan, journal: &journal, journalPath: journalPath}
	if err := exec.rollback(options.Force); err != nil {
		journal.State = "undo-failed"
		journal.Error = err.Error()
		_ = exec.save()
		return journal, err
	}
	journal.State = "undone"
	journal.Error = ""
	if err := exec.save(); err != nil {
		return journal, err
	}
	return journal, nil
}

func (e *executor) rollback(force bool) error {
	for stepIndex := len(e.journal.Steps) - 1; stepIndex >= 0; stepIndex-- {
		step := &e.journal.Steps[stepIndex]
		if len(step.Backups) == 0 {
			if step.Status == "pending" {
				continue
			}
			step.Status = "undone"
			step.FinishedAt = time.Now().UTC()
			continue
		}
		for backupIndex := len(step.Backups) - 1; backupIndex >= 0; backupIndex-- {
			if err := restoreBackup(step.Backups[backupIndex], force); err != nil {
				return fmt.Errorf("restore %s for operation %s: %w", step.Backups[backupIndex].Path, step.OperationID, err)
			}
		}
		step.Status = "undone"
		step.Error = ""
		step.FinishedAt = time.Now().UTC()
		if err := e.save(); err != nil {
			return err
		}
	}
	return nil
}
