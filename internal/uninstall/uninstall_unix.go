//go:build !windows

package uninstall

import "os"

// RemoveBinary removes a binary file. On Unix, unlinking a running executable
// succeeds directly.
func RemoveBinary(path string) error {
	return os.Remove(path)
}
