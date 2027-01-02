//go:build windows

package uninstall

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

func TestRemoveBinary_WindowsRunningExeRenamesAndSpawnsCleanup(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "upp.exe")
	if err := os.WriteFile(bin, []byte("exe"), 0o755); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(dir, "missing.exe")
	if err := RemoveBinary(other); err == nil {
		t.Fatal("expected error for missing non-running binary")
	}

	origExec := currentExecutableFn
	origRemove := removeFileFn
	origSpawn := spawnCleanupFn
	t.Cleanup(func() {
		currentExecutableFn = origExec
		removeFileFn = origRemove
		spawnCleanupFn = origSpawn
	})

	currentExecutableFn = func() (string, error) { return bin, nil }
	if !isRunningExecutable(bin) {
		t.Fatal("expected isRunningExecutable to match bin")
	}
	if isRunningExecutable(other) {
		t.Fatal("expected isRunningExecutable not to match missing file")
	}

	// Simulate ERROR_ACCESS_DENIED on the running executable and verify the
	// real rename + deferred cleanup path executes.
	spawned := ""
	removeFileFn = func(string) error { return os.ErrPermission }
	spawnCleanupFn = func(renamed string) error {
		spawned = renamed
		return nil
	}
	if err := RemoveBinary(bin); err != nil {
		t.Fatalf("RemoveBinary(locked running exe) error = %v", err)
	}
	if spawned == "" || !strings.Contains(spawned, ".deleted.") {
		t.Fatalf("expected non-empty .deleted. cleanup path, got %q", spawned)
	}
	if _, err := os.Stat(bin); !os.IsNotExist(err) {
		t.Fatalf("expected original binary %s to be moved away, stat err = %v", bin, err)
	}
	if _, err := os.Stat(spawned); err != nil {
		t.Fatalf("expected renamed binary %s to exist, stat err = %v", spawned, err)
	}

	// Failure to spawn deferred cleanup returns an error mentioning deferred cleanup.
	bin2 := filepath.Join(dir, "upp2.exe")
	if err := os.WriteFile(bin2, []byte("exe2"), 0o755); err != nil {
		t.Fatal(err)
	}
	currentExecutableFn = func() (string, error) { return bin2, nil }
	spawnCleanupFn = func(string) error { return errors.New("spawn boom") }
	if err := RemoveBinary(bin2); err == nil || !strings.Contains(err.Error(), "deferred cleanup") {
		t.Fatalf("expected deferred cleanup error, got %v", err)
	}

	// Non-running regular removable file deletes cleanly without spawning cleanup.
	bin3 := filepath.Join(dir, "upp3.exe")
	if err := os.WriteFile(bin3, []byte("exe3"), 0o755); err != nil {
		t.Fatal(err)
	}
	removeFileFn = os.Remove
	currentExecutableFn = func() (string, error) { return other, nil }
	spawned = ""
	spawnCleanupFn = func(renamed string) error {
		spawned = renamed
		return nil
	}
	if err := RemoveBinary(bin3); err != nil {
		t.Fatalf("RemoveBinary(regular file) error = %v", err)
	}
	if spawned != "" {
		t.Fatalf("expected no cleanup spawn for removable file, got %q", spawned)
	}
}

func TestBuildWindowsDeferredDeleteCmd(t *testing.T) {
	target := `C:\Program Files (x86)\upp & tools\%TEMP%\upp.exe.deleted.123`
	cmdExe := `C:\Windows\System32\cmd.exe`
	cmd := buildWindowsDeferredDeleteCmd(cmdExe, target)

	foundEnv := false
	for _, kv := range cmd.Env {
		if kv == "UPP_DELETE_TARGET="+target {
			foundEnv = true
			break
		}
	}
	if !foundEnv {
		t.Fatalf("expected UPP_DELETE_TARGET=%q in cmd.Env", target)
	}
	if cmd.SysProcAttr == nil || !cmd.SysProcAttr.HideWindow {
		t.Fatalf("expected HideWindow=true, got %+v", cmd.SysProcAttr)
	}
	wantFlags := uint32(windows.CREATE_NO_WINDOW | windows.DETACHED_PROCESS)
	if cmd.SysProcAttr.CreationFlags&wantFlags != wantFlags {
		t.Fatalf("CreationFlags = %#x, want bits %#x", cmd.SysProcAttr.CreationFlags, wantFlags)
	}
	if !strings.Contains(cmd.SysProcAttr.CmdLine, "%UPP_DELETE_TARGET%") {
		t.Fatalf("CmdLine must reference %%UPP_DELETE_TARGET%%, got %q", cmd.SysProcAttr.CmdLine)
	}
	if strings.Contains(cmd.SysProcAttr.CmdLine, target) {
		t.Fatalf("CmdLine must not inline raw target path %q", target)
	}
}
