package cli

import (
	"os"
	"path/filepath"
	"testing"
)

// probeHome isolates HOME, config, cache, and temp dirs to a fresh temp dir
// so every test exercises the real CLI against an empty, hermetic environment.
func probeHome(t *testing.T) string {
	t.Helper()
	tmpDir := t.TempDir()
	tmpSub := filepath.Join(tmpDir, "tmp")
	if err := os.MkdirAll(tmpSub, 0o755); err != nil {
		t.Fatalf("mkdir temp subdir: %v", err)
	}
	t.Setenv("HOME", tmpDir)
	t.Setenv("USERPROFILE", tmpDir)
	t.Setenv("APPDATA", filepath.Join(tmpDir, "AppData", "Roaming"))
	t.Setenv("LOCALAPPDATA", filepath.Join(tmpDir, "AppData", "Local"))
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(tmpDir, ".config"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(tmpDir, ".cache"))
	t.Setenv("TMPDIR", tmpSub)
	t.Setenv("TEMP", tmpSub)
	t.Setenv("TMP", tmpSub)
	return tmpDir
}
