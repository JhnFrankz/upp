//go:build windows

package output

import (
	"os"

	"golang.org/x/sys/windows"
)

// enableVirtualTerminal turns on ENABLE_VIRTUAL_TERMINAL_PROCESSING for a
// Windows console handle so legacy ConHost (cmd.exe / PowerShell 5.1) renders
// ANSI escape sequences instead of printing raw control characters.
func enableVirtualTerminal(f *os.File) bool {
	h := windows.Handle(f.Fd())
	var mode uint32
	if err := windows.GetConsoleMode(h, &mode); err != nil {
		return false
	}
	if mode&windows.ENABLE_VIRTUAL_TERMINAL_PROCESSING != 0 {
		return true
	}
	return windows.SetConsoleMode(h, mode|windows.ENABLE_VIRTUAL_TERMINAL_PROCESSING) == nil
}
