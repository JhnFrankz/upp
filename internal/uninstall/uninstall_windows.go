//go:build windows

package uninstall

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"

	"golang.org/x/sys/windows"
)

var (
	currentExecutableFn = os.Executable
	spawnCleanupFn      = spawnWindowsDeferredDelete
)

// RemoveBinary removes a binary file on Windows. If path is the currently
// running executable (which Windows prevents deleting directly with
// ERROR_ACCESS_DENIED), it renames the file to a unique sibling so the binary
// path is freed immediately, then spawns an unprivileged detached cleanup
// helper to delete the renamed file after this process exits.
func RemoveBinary(path string) error {
	err := os.Remove(path)
	if err == nil {
		return nil
	}

	if !isRunningExecutable(path) {
		return err
	}

	renamed := fmt.Sprintf("%s.deleted.%d", path, time.Now().UnixNano())
	if rerr := os.Rename(path, renamed); rerr != nil {
		return fmt.Errorf("cannot remove running binary %s: %w (rename failed: %v)", path, err, rerr)
	}

	if cerr := spawnCleanupFn(renamed); cerr != nil {
		return fmt.Errorf("renamed running binary to %s, but deferred cleanup could not start: %w", renamed, cerr)
	}
	return nil
}

func isRunningExecutable(path string) bool {
	self, err := currentExecutableFn()
	if err != nil || self == "" {
		return false
	}
	selfInfo, err1 := os.Stat(self)
	targetInfo, err2 := os.Stat(path)
	if err1 == nil && err2 == nil && os.SameFile(selfInfo, targetInfo) {
		return true
	}
	resolvedSelf, e1 := filepath.EvalSymlinks(self)
	resolvedTarget, e2 := filepath.EvalSymlinks(path)
	if e1 == nil && e2 == nil {
		return filepath.Clean(resolvedSelf) == filepath.Clean(resolvedTarget)
	}
	return filepath.Clean(self) == filepath.Clean(path)
}

func spawnWindowsDeferredDelete(renamed string) error {
	cmd := exec.Command("cmd.exe")
	cmd.SysProcAttr = &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: windows.CREATE_NO_WINDOW | windows.DETACHED_PROCESS,
		CmdLine:       fmt.Sprintf(`cmd.exe /C "ping -n 2 127.0.0.1 >nul & del /f /q "%s""`, renamed),
	}
	return cmd.Start()
}
