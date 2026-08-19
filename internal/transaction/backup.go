package transaction

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"

	"github.com/Q561608501/aw-mover/internal/digest"
	"github.com/Q561608501/aw-mover/internal/fileid"
	"github.com/Q561608501/aw-mover/internal/fsops"
	"github.com/Q561608501/aw-mover/internal/model"
	"github.com/Q561608501/aw-mover/internal/pathmap"
)

var unsafeName = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

func (e *executor) addBackup(step *model.StepRecord, path string, aliases []string) error {
	for _, existing := range step.Backups {
		if pathmap.CompareKey(existing.Path) == pathmap.CompareKey(path) {
			return nil
		}
	}
	entry := model.BackupEntry{Path: path, Aliases: append([]string(nil), aliases...)}
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		entry.Kind = "absent"
		entry.BeforeDigest = "absent"
		step.Backups = append(step.Backups, entry)
		return e.save()
	}
	if err != nil {
		return err
	}
	entry.Existed = true
	switch {
	case info.Mode()&os.ModeSymlink != 0:
		entry.Kind = "symlink"
	case info.IsDir():
		entry.Kind = "directory"
	case info.Mode().IsRegular():
		entry.Kind = "file"
	default:
		return fmt.Errorf("cannot back up unsupported file type: %s", path)
	}
	entry.BeforeDigest, err = digest.Path(path)
	if err != nil {
		return err
	}
	for _, alias := range aliases {
		aliasDigest, err := digest.Path(alias)
		if err != nil {
			return err
		}
		if aliasDigest != entry.BeforeDigest {
			return fmt.Errorf("hardlink alias content differs: %s", alias)
		}
		primaryID, _, err := fileid.Read(path)
		if err != nil {
			return err
		}
		aliasID, _, err := fileid.Read(alias)
		if err != nil {
			return err
		}
		if primaryID != "" && aliasID != primaryID {
			return fmt.Errorf("expected hardlink alias is a different file: %s", alias)
		}
	}
	dir := filepath.Join(e.txDir, "backups", unsafeName.ReplaceAllString(step.OperationID, "_"))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	entry.BackupPath = filepath.Join(dir, fmt.Sprintf("%04d", len(step.Backups)))
	if err := fsops.CopyPath(path, entry.BackupPath); err != nil {
		return err
	}
	step.Backups = append(step.Backups, entry)
	return e.save()
}

func (e *executor) captureAfter(step *model.StepRecord) error {
	for index := range step.Backups {
		after, err := digest.Path(step.Backups[index].Path)
		if err != nil {
			return err
		}
		step.Backups[index].AfterDigest = after
	}
	return e.save()
}

func restoreBackup(entry model.BackupEntry, force bool) error {
	current, err := digest.Path(entry.Path)
	if err != nil {
		return err
	}
	if !force && entry.AfterDigest != "" && current != entry.AfterDigest {
		return fmt.Errorf("path changed after migration: %s", entry.Path)
	}
	if !entry.Existed {
		if current == "absent" {
			return nil
		}
		return fsops.SafeRemove(entry.Path)
	}
	if entry.Kind == "file" && len(entry.Aliases) > 0 {
		data, err := os.ReadFile(entry.BackupPath)
		if err != nil {
			return err
		}
		if _, err := os.Stat(entry.Path); os.IsNotExist(err) {
			if err := fsops.CopyPath(entry.BackupPath, entry.Path); err != nil {
				return err
			}
		} else if err != nil {
			return err
		}
		if err := fsops.WriteFileInPlace(entry.Path, data); err != nil {
			return err
		}
		primaryID, _, err := fileid.Read(entry.Path)
		if err != nil {
			return err
		}
		for _, alias := range entry.Aliases {
			aliasID, _, aliasErr := fileid.Read(alias)
			if aliasErr == nil && aliasID == primaryID {
				continue
			}
			if aliasErr != nil && !os.IsNotExist(aliasErr) {
				return aliasErr
			}
			if aliasErr == nil {
				if err := fsops.SafeRemove(alias); err != nil {
					return err
				}
			}
			if err := os.MkdirAll(filepath.Dir(alias), 0o755); err != nil {
				return err
			}
			if err := os.Link(entry.Path, alias); err != nil {
				return err
			}
		}
	} else {
		if current != "absent" {
			if err := fsops.SafeRemove(entry.Path); err != nil {
				return err
			}
		}
		if err := fsops.CopyPath(entry.BackupPath, entry.Path); err != nil {
			return err
		}
	}
	restored, err := digest.Path(entry.Path)
	if err != nil {
		return err
	}
	if restored != entry.BeforeDigest {
		return fmt.Errorf("backup restoration digest mismatch: %s", entry.Path)
	}
	return nil
}
