package uninstall_test

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/JhnFrankz/upp/internal/uninstall"
)

func TestDiscoverTargets_SymlinkAndBackups(t *testing.T) {
	tmpDir := t.TempDir()

	binDir := filepath.Join(tmpDir, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatalf("mkdir binDir: %v", err)
	}

	realBin := filepath.Join(binDir, "upp-real")
	if err := os.WriteFile(realBin, []byte("binary-content"), 0o755); err != nil {
		t.Fatalf("write realBin: %v", err)
	}

	symlinkBin := filepath.Join(binDir, "upp")
	if err := os.Symlink(realBin, symlinkBin); err != nil {
		t.Fatalf("symlink: %v", err)
	}

	// Create backup files matching realBin name: upp-real.backup.20260812
	backup1 := filepath.Join(binDir, "upp-real.backup.20260812")
	if err := os.WriteFile(backup1, []byte("backup-1"), 0o755); err != nil {
		t.Fatalf("write backup1: %v", err)
	}
	backup2 := filepath.Join(binDir, "upp-real.backup.20260813")
	if err := os.WriteFile(backup2, []byte("backup-2"), 0o755); err != nil {
		t.Fatalf("write backup2: %v", err)
	}
	// Other unrelated file in same dir
	unrelated := filepath.Join(binDir, "other.txt")
	if err := os.WriteFile(unrelated, []byte("unrelated"), 0o644); err != nil {
		t.Fatalf("write unrelated: %v", err)
	}

	configDir := filepath.Join(tmpDir, "config", "upp")
	if err := os.MkdirAll(configDir, 0o755); err != nil {
		t.Fatalf("mkdir configDir: %v", err)
	}

	cacheDir := filepath.Join(tmpDir, "cache", "upp")
	if err := os.MkdirAll(cacheDir, 0o755); err != nil {
		t.Fatalf("mkdir cacheDir: %v", err)
	}

	targets, err := uninstall.DiscoverTargets(symlinkBin, configDir, cacheDir)
	if err != nil {
		t.Fatalf("DiscoverTargets failed: %v", err)
	}

	realBinResolved, err := filepath.EvalSymlinks(realBin)
	if err != nil {
		t.Fatalf("eval realBin: %v", err)
	}
	backup1Resolved, err := filepath.EvalSymlinks(backup1)
	if err != nil {
		t.Fatalf("eval backup1: %v", err)
	}
	backup2Resolved, err := filepath.EvalSymlinks(backup2)
	if err != nil {
		t.Fatalf("eval backup2: %v", err)
	}

	symlinkResolved, err := filepath.EvalSymlinks(filepath.Dir(symlinkBin))
	if err != nil {
		t.Fatalf("eval symlinkBin dir: %v", err)
	}
	expectedSymlinkPath := filepath.Join(symlinkResolved, filepath.Base(symlinkBin))

	// Should have:
	// 1 binary (resolved to realBin)
	// 1 binary symlink (symlinkBin, when resolved != execPath)
	// 2 backups
	// 1 config
	// 1 cache
	if len(targets) != 6 {
		t.Fatalf("expected 6 targets, got %d: %+v", len(targets), targets)
	}

	// Verify main binary resolved to realBin and symlink target is included
	if targets[0].Type != uninstall.TargetBinary || targets[0].Path != realBinResolved || !targets[0].Exists {
		t.Errorf("unexpected binary target: %+v", targets[0])
	}
	if targets[1].Type != uninstall.TargetBinary || (targets[1].Path != symlinkBin && targets[1].Path != expectedSymlinkPath) || !targets[1].Exists {
		t.Errorf("unexpected symlink binary target: %+v", targets[1])
	}

	// Verify config and cache
	var foundConfig, foundCache bool
	backupCount := 0
	for _, target := range targets[2:] {
		switch target.Type {
		case uninstall.TargetBackup:
			backupCount++
			if target.Path != backup1Resolved && target.Path != backup2Resolved {
				t.Errorf("unexpected backup path: %s", target.Path)
			}
		case uninstall.TargetConfig:
			foundConfig = true
			if target.Path != configDir || !target.Exists {
				t.Errorf("unexpected config target: %+v", target)
			}
		case uninstall.TargetCache:
			foundCache = true
			if target.Path != cacheDir || !target.Exists {
				t.Errorf("unexpected cache target: %+v", target)
			}
		}
	}

	if backupCount != 2 {
		t.Errorf("expected 2 backups, got %d", backupCount)
	}
	if !foundConfig {
		t.Errorf("config target missing")
	}
	if !foundCache {
		t.Errorf("cache target missing")
	}

	// Executing removal over discovered targets must remove both realBin and symlinkBin
	// without leaving a dangling symlink.
	for _, target := range targets {
		if target.Type == uninstall.TargetBinary || target.Type == uninstall.TargetBackup {
			if err := os.Remove(target.Path); err != nil {
				t.Fatalf("remove %s: %v", target.Path, err)
			}
		}
	}
	if _, err := os.Lstat(symlinkBin); !os.IsNotExist(err) {
		t.Errorf("expected symlink %s to be removed, lstat err = %v", symlinkBin, err)
	}
}

func TestDiscoverTargets_EmptyExecPath(t *testing.T) {
	_, err := uninstall.DiscoverTargets("", "", "")
	if err == nil {
		t.Errorf("expected error for empty execPath, got nil")
	}
}

func TestDiscoverTargets_WindowsBackups(t *testing.T) {
	tmpDir := t.TempDir()

	binDir := filepath.Join(tmpDir, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatalf("mkdir binDir: %v", err)
	}

	exeBin := filepath.Join(binDir, "upp.exe")
	if err := os.WriteFile(exeBin, []byte("binary-content"), 0o755); err != nil {
		t.Fatalf("write exeBin: %v", err)
	}

	// Windows self-update backup: upp.backup.<timestamp>.exe
	backup1 := filepath.Join(binDir, "upp.backup.20261012.150405.exe")
	if err := os.WriteFile(backup1, []byte("backup-1"), 0o755); err != nil {
		t.Fatalf("write backup1: %v", err)
	}
	// Windows legacy/alternative backup: upp.exe.backup.20261012
	backup2 := filepath.Join(binDir, "upp.exe.backup.20261012")
	if err := os.WriteFile(backup2, []byte("backup-2"), 0o755); err != nil {
		t.Fatalf("write backup2: %v", err)
	}
	// Unrelated files that should not match
	unrelated1 := filepath.Join(binDir, "upp.backup.txt")
	_ = os.WriteFile(unrelated1, []byte("unrelated"), 0o644)
	unrelated2 := filepath.Join(binDir, "other.backup.20261012.exe")
	_ = os.WriteFile(unrelated2, []byte("unrelated"), 0o644)

	backup1Resolved, err := filepath.EvalSymlinks(backup1)
	if err != nil {
		t.Fatalf("eval backup1: %v", err)
	}
	backup2Resolved, err := filepath.EvalSymlinks(backup2)
	if err != nil {
		t.Fatalf("eval backup2: %v", err)
	}

	targets, err := uninstall.DiscoverTargets(exeBin, "", "")
	if err != nil {
		t.Fatalf("DiscoverTargets failed: %v", err)
	}

	var foundBackup1, foundBackup2 int
	for _, target := range targets {
		if target.Type == uninstall.TargetBackup {
			if target.Path == backup1Resolved {
				foundBackup1++
			}
			if target.Path == backup2Resolved {
				foundBackup2++
			}
		}
	}

	if foundBackup1 != 1 {
		t.Errorf("expected backup1 (upp.backup.*.exe) to be discovered once, got %d", foundBackup1)
	}
	if foundBackup2 != 1 {
		t.Errorf("expected backup2 (upp.exe.backup.*) to be discovered once, got %d", foundBackup2)
	}
}

func TestExecute_Success(t *testing.T) {
	tmpDir := t.TempDir()

	binPath := filepath.Join(tmpDir, "upp")
	if err := os.WriteFile(binPath, []byte("bin"), 0o755); err != nil {
		t.Fatalf("write bin: %v", err)
	}
	configDir := filepath.Join(tmpDir, "config")
	if err := os.MkdirAll(configDir, 0o755); err != nil {
		t.Fatalf("mkdir config: %v", err)
	}

	targets := []uninstall.Target{
		{Type: uninstall.TargetBinary, Path: binPath, Exists: true},
		{Type: uninstall.TargetConfig, Path: configDir, Exists: true},
		{Type: uninstall.TargetCache, Path: filepath.Join(tmpDir, "non-existent"), Exists: false},
	}

	errs := uninstall.Execute(targets, nil, nil)
	if len(errs) != 0 {
		t.Fatalf("expected 0 errors, got: %v", errs)
	}

	if _, err := os.Stat(binPath); !os.IsNotExist(err) {
		t.Errorf("expected binary to be removed")
	}
	if _, err := os.Stat(configDir); !os.IsNotExist(err) {
		t.Errorf("expected config to be removed")
	}
}

func TestExecute_BestEffortPartialFailure(t *testing.T) {
	targets := []uninstall.Target{
		{Type: uninstall.TargetBinary, Path: "/usr/local/bin/upp", Exists: true},
		{Type: uninstall.TargetConfig, Path: "/home/user/.config/upp", Exists: true},
	}

	mockRemove := func(path string) error {
		if path == "/usr/local/bin/upp" {
			return errors.New("permission denied")
		}
		return nil
	}
	mockRemoveAll := func(path string) error {
		return nil
	}

	errs := uninstall.Execute(targets, mockRemove, mockRemoveAll)
	if len(errs) != 1 {
		t.Fatalf("expected 1 error, got %d: %v", len(errs), errs)
	}

	if errs[0].Target.Path != "/usr/local/bin/upp" {
		t.Errorf("expected failure on binary path, got: %s", errs[0].Target.Path)
	}
}

func TestDiscoverTargets_RejectsRelativeAndNonUppDirs(t *testing.T) {
	tmpDir := t.TempDir()
	binPath := filepath.Join(tmpDir, "upp")
	if err := os.WriteFile(binPath, []byte("bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	nonUppDir := filepath.Join(tmpDir, "important-data")
	if err := os.MkdirAll(nonUppDir, 0o755); err != nil {
		t.Fatal(err)
	}

	targets, err := uninstall.DiscoverTargets(binPath, "./upp", nonUppDir)
	if err != nil {
		t.Fatalf("DiscoverTargets() error = %v", err)
	}
	for _, tgt := range targets {
		if tgt.Type == uninstall.TargetConfig || tgt.Type == uninstall.TargetCache {
			t.Errorf("unexpected unsafe removable target: %+v", tgt)
		}
	}
}
