// Package sqlitefile checks the filesystem identity of live SQLite databases.
package sqlitefile

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
)

var (
	ErrInvalid = errors.New("live SQLite database and journal files must be regular files with a single hard link")
	Suffixes   = [...]string{"", "-wal", "-shm", "-journal"}
)

func SingleRegular(info os.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return info.Mode().IsRegular() && ok && stat.Nlink == 1
}

// ResolvePath converts path to an absolute canonical path (resolving symlinks on the file or parent dir).
func ResolvePath(path string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	if canonical, err := filepath.EvalSymlinks(abs); err == nil {
		return canonical, nil
	}
	if canonical, err := filepath.EvalSymlinks(filepath.Dir(abs)); err == nil {
		return filepath.Join(canonical, filepath.Base(abs)), nil
	}
	return abs, nil
}

// CheckLive expects a resolved database path. SQLite derives its journal names
// from this path, so a hard link can expose a different view of committed data.
func CheckLive(path string) error {
	for _, suffix := range Suffixes {
		info, err := os.Lstat(path + suffix)
		if suffix != "" && errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if !SingleRegular(info) {
			return ErrInvalid
		}
	}
	return nil
}
