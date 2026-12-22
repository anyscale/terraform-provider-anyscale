//go:build !windows

package provider

import (
	"io/fs"
	"os"
	"syscall"
	"testing"
)

// permissionBitsDenyAccess reports whether permission bits can deny access;
// they cannot for a root process.
func permissionBitsDenyAccess() bool {
	return os.Geteuid() != 0
}

// uidFileInfo is a fake FileInfo whose Sys returns a Stat_t with a chosen uid.
type uidFileInfo struct {
	fs.FileInfo
	uid uint32
}

func (u uidFileInfo) Sys() any { return &syscall.Stat_t{Uid: u.uid} }

// TestFileOwnedByUserChecksUID checks that ownership compares the file's owner
// uid with the current process's uid.
func TestFileOwnedByUserChecksUID(t *testing.T) {
	me := uint32(os.Getuid())
	if !fileOwnedByUser(uidFileInfo{uid: me}) {
		t.Error("a file owned by the current uid should be owned by the user")
	}
	if fileOwnedByUser(uidFileInfo{uid: me + 1}) {
		t.Error("a file owned by another uid should not be owned by the user")
	}
}
