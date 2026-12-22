//go:build windows

package provider

// runningAsRoot reports whether permission bits cannot deny access. Windows
// has no root user; the permission-denial rows skip there.
func runningAsRoot() bool {
	return false
}
