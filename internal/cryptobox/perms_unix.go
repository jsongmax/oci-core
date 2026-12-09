//go:build !windows

package cryptobox

import "os"

func tightenPermissions(path string, isDir bool) error {
	mode := os.FileMode(0o600)
	if isDir {
		mode = 0o700
	}
	return os.Chmod(path, mode)
}
