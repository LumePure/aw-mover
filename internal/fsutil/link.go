package fsutil

import (
	"io/fs"
	"os"
)

// IsLink also recognizes Windows junctions. DirEntry.Type and Lstat do not
// expose junctions as ModeSymlink on all supported Windows versions, while
// Readlink still resolves their reparse-point target.
func IsLink(path string, entry fs.DirEntry) bool {
	if entry != nil && entry.Type()&os.ModeSymlink != 0 {
		return true
	}
	info, err := os.Lstat(path)
	if err != nil {
		return false
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return true
	}
	if info.Mode()&os.ModeIrregular == 0 {
		return false
	}
	_, err = os.Readlink(path)
	return err == nil
}
