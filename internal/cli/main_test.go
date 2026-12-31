package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// TestMain enforces package-wide hermeticity for internal/cli tests so no
// existing or future test can accidentally read, mutate, or unlink the host
// user's real config.toml or upp.lock under HOME / XDG_* / APPDATA / LOCALAPPDATA.
func TestMain(m *testing.M) {
	tmpHome, err := os.MkdirTemp("", "upp-cli-test-*")
	if err != nil {
		fmt.Fprintf(os.Stderr, "upp cli TestMain: failed to create temp home: %v\n", err)
		os.Exit(1)
	}

	envOverrides := map[string]string{
		"HOME":            tmpHome,
		"USERPROFILE":     tmpHome,
		"XDG_CONFIG_HOME": filepath.Join(tmpHome, ".config"),
		"XDG_CACHE_HOME":  filepath.Join(tmpHome, ".cache"),
		"APPDATA":         filepath.Join(tmpHome, "AppData", "Roaming"),
		"LOCALAPPDATA":    filepath.Join(tmpHome, "AppData", "Local"),
	}
	for k, v := range envOverrides {
		if err := os.Setenv(k, v); err != nil {
			_ = os.RemoveAll(tmpHome)
			fmt.Fprintf(os.Stderr, "upp cli TestMain: failed to set %s: %v\n", k, err)
			os.Exit(1)
		}
	}

	code := m.Run()
	_ = os.RemoveAll(tmpHome)
	os.Exit(code)
}
