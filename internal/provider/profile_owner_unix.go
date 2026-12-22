//go:build !windows

package provider

import (
	"io/fs"
	"os"
	"syscall"
)

// fileOwnedByUser mirrors the Anyscale CLI's _owned_by_user on Unix: a file is
// owned when its owner UID is the current process's user ID.
func fileOwnedByUser(info fs.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && int(stat.Uid) == os.Getuid()
}
