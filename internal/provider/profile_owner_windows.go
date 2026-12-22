//go:build windows

package provider

import "io/fs"

// fileOwnedByUser mirrors the Anyscale CLI's _owned_by_user on Windows: there
// is no uid to compare, so the CLI treats every file there as owned.
func fileOwnedByUser(fs.FileInfo) bool {
	return true
}
