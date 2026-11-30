// Package sqlitefile checks the filesystem identity of live SQLite databases.
package sqlitefile

import (
	"errors"
	"os"
	"syscall"
)

var ErrInvalid = errors.New("live SQLite database and journal files must be regular files with a single hard link")

func SingleRegular(info os.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return info.Mode().IsRegular() && ok && stat.Nlink == 1
}

// CheckLive expects a resolved database path. SQLite derives its journal names
// from this path, so a hard link can expose a different view of committed data.
func CheckLive(path string) error {
	for _, suffix := range []string{"", "-wal", "-shm", "-journal"} {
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
