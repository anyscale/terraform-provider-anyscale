//go:build windows

package provider

// permissionBitsDenyAccess reports whether permission bits can deny access;
// Windows does not use POSIX permission bits to deny access.
func permissionBitsDenyAccess() bool {
	return false
}
