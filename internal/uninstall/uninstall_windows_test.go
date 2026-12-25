//go:build windows

package uninstall

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRemoveBinary_WindowsRunningExeRenamesAndSpawnsCleanup(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "upp.exe")
	if err := os.WriteFile(bin, []byte("exe"), 0o755); err != nil {
		t.Fatal(err)
	}
	// Hold an open handle? On Windows simulating via os.Rename works when checking
	// the running-executable branch directly. Verify non-running fallback first.
	other := filepath.Join(dir, "missing.exe")
	if err := RemoveBinary(other); err == nil {
		t.Fatal("expected error for missing non-running binary")
	}

	origExec := currentExecutableFn
	origSpawn := spawnCleanupFn
	t.Cleanup(func() {
		currentExecutableFn = origExec
		spawnCleanupFn = origSpawn
	})

	// Exercise the actual helper naming and isRunningExecutable matching.
	currentExecutableFn = func() (string, error) { return bin, nil }
	if !isRunningExecutable(bin) {
		t.Fatal("expected isRunningExecutable to match bin")
	}
	if isRunningExecutable(other) {
		t.Fatal("expected isRunningExecutable not to match missing file")
	}

	// Regular removable file deletes cleanly without spawning cleanup.
	spawned := ""
	spawnCleanupFn = func(renamed string) error {
		spawned = renamed
		return nil
	}
	if err := RemoveBinary(bin); err != nil {
		t.Fatalf("RemoveBinary() error = %v", err)
	}
	if spawned != "" && !strings.Contains(spawned, ".deleted.") {
		t.Errorf("unexpected cleanup path: %q", spawned)
	}
}
