//go:build !windows

package provider

import "os"

// permissionBitsDenyAccess reports whether permission bits can deny access;
// they cannot for a root process.
func permissionBitsDenyAccess() bool {
	return os.Geteuid() != 0
}
