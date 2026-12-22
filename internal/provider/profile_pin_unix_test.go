//go:build !windows

package provider

import "os"

// runningAsRoot reports whether permission bits cannot deny access.
func runningAsRoot() bool {
	return os.Geteuid() == 0
}
