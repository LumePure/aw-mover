//go:build aix || darwin || dragonfly || freebsd || linux || netbsd || openbsd || solaris

package fileid

import (
	"fmt"
	"os"
	"syscall"
)

func Read(path string) (string, uint64, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return "", 0, err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return "", 1, nil
	}
	return fmt.Sprintf("%x:%x", stat.Dev, stat.Ino), uint64(stat.Nlink), nil
}
