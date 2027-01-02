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
	removeFileFn        = os.Remove
	spawnCleanupFn      = spawnWindowsDeferredDelete
)

// RemoveBinary removes a binary file on Windows. If path is the currently
// running executable (which Windows prevents deleting directly with
// ERROR_ACCESS_DENIED), it renames the file to a unique sibling so the binary
// path is freed immediately, then spawns an unprivileged detached cleanup
// helper to delete the renamed file after this process exits.
func RemoveBinary(path string) error {
	err := removeFileFn(path)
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

func buildWindowsDeferredDeleteCmd(cmdExe, renamed string) *exec.Cmd {
	cmd := exec.Command(cmdExe)
	cmd.Env = append(os.Environ(), "UPP_DELETE_TARGET="+renamed)
	cmd.SysProcAttr = &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: windows.CREATE_NO_WINDOW | windows.DETACHED_PROCESS,
		// Read the target from UPP_DELETE_TARGET so literal %VAR% sequences in
		// the path are never expanded when constructing CmdLine, and retry up
		// to 10 times (~1s apart) while this process finishes exiting.
		CmdLine: fmt.Sprintf(`"%s" /C "for /L %%i in (1,1,10) do (del /f /q "%%UPP_DELETE_TARGET%%" >nul 2>&1 & if not exist "%%UPP_DELETE_TARGET%%" (exit /b 0) else (ping -n 2 127.0.0.1 >nul))"`, cmdExe),
	}
	return cmd
}

func spawnWindowsDeferredDelete(renamed string) error {
	cmdExe := "cmd.exe"
	if sysRoot := os.Getenv("SystemRoot"); sysRoot != "" {
		cmdExe = filepath.Join(sysRoot, "System32", "cmd.exe")
	}
	return buildWindowsDeferredDeleteCmd(cmdExe, renamed).Start()
}
