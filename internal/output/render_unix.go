//go:build !windows

package output

import "os"

func enableVirtualTerminal(_ *os.File) bool {
	return true
}
