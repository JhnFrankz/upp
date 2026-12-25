package doctor

import (
	"context"
	"errors"
	"fmt"
	"go/parser"
	"go/token"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/JhnFrankz/upp/internal/adapters"
	"github.com/JhnFrankz/upp/internal/config"
	"github.com/JhnFrankz/upp/internal/lock"
	"github.com/JhnFrankz/upp/internal/platform"
)

func TestHasErrorsAndWarnings(t *testing.T) {
	tests := []struct {
		name         string
		results      []CheckResult
		wantErrors   bool
		wantWarnings bool
	}{
		{
			name:         "empty",
			results:      nil,
			wantErrors:   false,
			wantWarnings: false,
		},
		{
			name: "all ok",
			results: []CheckResult{
				{Status: SeverityOK, Message: "All good"},
			},
			wantErrors:   false,
			wantWarnings: false,
		},
		{
			name: "has warning",
			results: []CheckResult{
				{Status: SeverityOK},
				{Status: SeverityWarn, Message: "Warning"},
			},
			wantErrors:   false,
			wantWarnings: true,
		},
		{
			name: "has error",
			results: []CheckResult{
				{Status: SeverityOK},
				{Status: SeverityError, Message: "Error"},
			},
			wantErrors:   true,
			wantWarnings: false,
		},
		{
			name: "has both",
			results: []CheckResult{
				{Status: SeverityWarn},
				{Status: SeverityError},
			},
			wantErrors:   true,
			wantWarnings: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := HasErrors(tt.results); got != tt.wantErrors {
				t.Errorf("HasErrors() = %v, want %v", got, tt.wantErrors)
			}
		})
	}
}

func baseTestDeps(t *testing.T) DoctorDeps {
	t.Helper()
	tmp := t.TempDir()
	cfgDir := filepath.Join(tmp, "config")
	cacheDir := filepath.Join(tmp, "cache")
	_ = os.MkdirAll(cfgDir, 0o755)
	_ = os.MkdirAll(cacheDir, 0o755)

	cfgPath := filepath.Join(cfgDir, "config.toml")
	_ = os.WriteFile(cfgPath, []byte("version = 1\n"), 0o644)

	return DoctorDeps{
		ConfigPath: func() (string, error) {
			return cfgPath, nil
		},
		ConfigDir: func() (string, error) {
			return cfgDir, nil
		},
		CacheDir: func() (string, error) {
			return cacheDir, nil
		},
		LoadConfig: func() (*config.Config, []string, error) {
			return &config.Config{Version: 1, Tools: make(map[string]config.ToolConfig)}, nil, nil
		},
		LockPath: func() (string, error) {
			return filepath.Join(cacheDir, "upp.lock"), nil
		},
		ProcessAlive: func(pid int) bool {
			return false
		},
		LookPath: func(name string) (string, error) {
			return "/usr/bin/" + name, nil
		},
		FindAllPaths: func(name string) []string {
			return []string{"/usr/bin/" + name}
		},
		Platform: platform.Platform{OS: platform.OSLinux, Arch: "x86_64"},
		Adapters: nil,
		HTTPGet: func(ctx context.Context, url string) (int, error) {
			return http.StatusOK, nil
		},
	}
}

func findResult(results []CheckResult, category, name string) *CheckResult {
	for i := range results {
		if (category == "" || results[i].Category == category) &&
			(name == "" || results[i].Name == name || strings.Contains(results[i].Name, name)) {
			return &results[i]
		}
	}
	return nil
}

func TestDiagnose_StorageAndConfig(t *testing.T) {
	t.Run("valid config and writable directories", func(t *testing.T) {
		deps := baseTestDeps(t)
		results := Diagnose(context.Background(), deps)

		cfgRes := findResult(results, "Configuration & Storage", "Config File")
		if cfgRes == nil {
			t.Fatalf("expected Config File result, got results: %+v", results)
		}
		if cfgRes.Status != SeverityOK {
			t.Errorf("expected SeverityOK for valid config, got %v: %s", cfgRes.Status, cfgRes.Message)
		}

		cfgDirRes := findResult(results, "Configuration & Storage", "Config Directory")
		if cfgDirRes == nil || cfgDirRes.Status != SeverityOK {
			t.Errorf("expected SeverityOK for config dir, got %+v", cfgDirRes)
		}

		cacheDirRes := findResult(results, "Configuration & Storage", "Cache Directory")
		if cacheDirRes == nil || cacheDirRes.Status != SeverityOK {
			t.Errorf("expected SeverityOK for cache dir, got %+v", cacheDirRes)
		}
	})

	t.Run("missing config file", func(t *testing.T) {
		deps := baseTestDeps(t)
		deps.ConfigPath = func() (string, error) {
			return filepath.Join(t.TempDir(), "nonexistent", "config.toml"), nil
		}
		results := Diagnose(context.Background(), deps)

		cfgRes := findResult(results, "Configuration & Storage", "Config File")
		if cfgRes == nil {
			t.Fatal("missing Config File result")
		}
		if cfgRes.Status != SeverityWarn {
			t.Errorf("expected SeverityWarn for missing config, got %v", cfgRes.Status)
		}
		if !strings.Contains(cfgRes.FixHint, "upp init") {
			t.Errorf("expected fix hint to mention 'upp init', got %q", cfgRes.FixHint)
		}
	})

	t.Run("invalid config TOML", func(t *testing.T) {
		deps := baseTestDeps(t)
		deps.LoadConfig = func() (*config.Config, []string, error) {
			return nil, nil, errors.New("invalid TOML syntax")
		}
		results := Diagnose(context.Background(), deps)

		cfgRes := findResult(results, "Configuration & Storage", "Config File")
		if cfgRes == nil {
			t.Fatal("missing Config File result")
		}
		if cfgRes.Status != SeverityError {
			t.Errorf("expected SeverityError for invalid config, got %v", cfgRes.Status)
		}
	})

	t.Run("valid config with warnings", func(t *testing.T) {
		deps := baseTestDeps(t)
		cfgPath, _ := deps.ConfigPath()
		warnings := []string{
			`custom tool "alpha": unknown manager "nope" ignored; tool proceeds standalone`,
			`custom tool "zeta": unknown manager "bogus" ignored; tool proceeds standalone`,
		}
		deps.LoadConfig = func() (*config.Config, []string, error) {
			return &config.Config{Version: 1, Tools: make(map[string]config.ToolConfig)}, warnings, nil
		}
		results := Diagnose(context.Background(), deps)

		cfgRes := findResult(results, "Configuration & Storage", "Config File")
		if cfgRes == nil {
			t.Fatal("missing Config File result")
		}
		if cfgRes.Status != SeverityWarn {
			t.Errorf("expected SeverityWarn for config with warnings, got %v", cfgRes.Status)
		}
		if cfgRes.Message != "Configuration file is valid with warnings" {
			t.Errorf("Message = %q, want %q", cfgRes.Message, "Configuration file is valid with warnings")
		}
		wantDetail := cfgPath + "\n" + warnings[0] + "\n" + warnings[1]
		if cfgRes.Detail != wantDetail {
			t.Errorf("Detail = %q, want %q", cfgRes.Detail, wantDetail)
		}
		wantHint := "Fix the ignored settings in " + cfgPath + " (run with --verbose to list them)"
		if cfgRes.FixHint != wantHint {
			t.Errorf("FixHint = %q, want %q", cfgRes.FixHint, wantHint)
		}
	})

	t.Run("config path resolution error fix hint", func(t *testing.T) {
		deps := baseTestDeps(t)
		deps.ConfigPath = func() (string, error) {
			return "", errors.New("cannot determine home directory")
		}
		results := Diagnose(context.Background(), deps)

		cfgRes := findResult(results, "Configuration & Storage", "Config File")
		if cfgRes == nil {
			t.Fatal("missing Config File result")
		}
		if cfgRes.Status != SeverityError {
			t.Errorf("expected SeverityError, got %v", cfgRes.Status)
		}
		if strings.Contains(cfgRes.FixHint, "XDG_CONFIG_HOME") {
			t.Errorf("FixHint must not mention XDG_CONFIG_HOME per spec, got: %q", cfgRes.FixHint)
		}
		if !strings.Contains(cfgRes.FixHint, "HOME or APPDATA") {
			t.Errorf("FixHint must mention HOME or APPDATA, got: %q", cfgRes.FixHint)
		}
	})

	t.Run("unwritable config directory", func(t *testing.T) {
		deps := baseTestDeps(t)
		regularFile := filepath.Join(t.TempDir(), "blocking_file")
		if err := os.WriteFile(regularFile, []byte("block"), 0o644); err != nil {
			t.Fatal(err)
		}
		deps.ConfigDir = func() (string, error) {
			return filepath.Join(regularFile, "never_writable_subdir"), nil
		}
		results := Diagnose(context.Background(), deps)

		cfgDirRes := findResult(results, "Configuration & Storage", "Config Directory")
		if cfgDirRes == nil {
			t.Fatal("missing Config Directory result")
		}
		if cfgDirRes.Status != SeverityError {
			t.Errorf("expected SeverityError for unwritable config dir, got %v", cfgDirRes.Status)
		}
	})

	t.Run("non-existent config and cache directories are not created on disk (read-only)", func(t *testing.T) {
		deps := baseTestDeps(t)
		tmp := t.TempDir()
		missingCfgDir := filepath.Join(tmp, "nested", "config", "upp")
		missingCacheDir := filepath.Join(tmp, "nested", "cache", "upp")
		deps.ConfigDir = func() (string, error) { return missingCfgDir, nil }
		deps.CacheDir = func() (string, error) { return missingCacheDir, nil }

		results := Diagnose(context.Background(), deps)

		cfgDirRes := findResult(results, "Configuration & Storage", "Config Directory")
		if cfgDirRes == nil || cfgDirRes.Status != SeverityOK {
			t.Errorf("expected SeverityOK when ancestor of missing config dir is writable, got %+v", cfgDirRes)
		}
		cacheDirRes := findResult(results, "Configuration & Storage", "Cache Directory")
		if cacheDirRes == nil || cacheDirRes.Status != SeverityOK {
			t.Errorf("expected SeverityOK when ancestor of missing cache dir is writable, got %+v", cacheDirRes)
		}

		if _, err := os.Stat(filepath.Join(tmp, "nested")); !os.IsNotExist(err) {
			t.Errorf("Diagnose must not create missing directories on disk; stat err = %v", err)
		}
	})
}

func TestDiagnose_ProcessLock(t *testing.T) {
	t.Run("no lock file present", func(t *testing.T) {
		deps := baseTestDeps(t)
		results := Diagnose(context.Background(), deps)

		lockRes := findResult(results, "Process Lock", "Process Lock")
		if lockRes == nil {
			t.Fatal("missing Process Lock result")
		}
		if lockRes.Status != SeverityOK {
			t.Errorf("expected SeverityOK when no lock file, got %v", lockRes.Status)
		}
	})

	t.Run("stale lock with dead PID", func(t *testing.T) {
		deps := baseTestDeps(t)
		tmp := t.TempDir()
		lockPath := filepath.Join(tmp, "upp.lock")
		_ = os.WriteFile(lockPath, []byte("999999\n"), 0o644)

		deps.LockPath = func() (string, error) { return lockPath, nil }
		deps.ProcessAlive = func(pid int) bool { return false }

		results := Diagnose(context.Background(), deps)
		lockRes := findResult(results, "Process Lock", "Process Lock")
		if lockRes == nil {
			t.Fatal("missing Process Lock result")
		}
		if lockRes.Status != SeverityWarn {
			t.Errorf("expected SeverityWarn for stale lock, got %v", lockRes.Status)
		}
		if !strings.Contains(lockRes.Message, "Stale") && !strings.Contains(lockRes.Message, "dead") {
			t.Errorf("expected message to mention stale/dead, got %q", lockRes.Message)
		}
		if !strings.Contains(lockRes.FixHint, "rm") && !strings.Contains(lockRes.FixHint, "Remove") {
			t.Errorf("expected FixHint to suggest removing lock, got %q", lockRes.FixHint)
		}
	})

	t.Run("active process holds lock via TryLock fake", func(t *testing.T) {
		deps := baseTestDeps(t)
		tmp := t.TempDir()
		lockPath := filepath.Join(tmp, "upp.lock")
		_ = os.WriteFile(lockPath, []byte("1234\n"), 0o644)

		deps.LockPath = func() (string, error) { return lockPath, nil }
		deps.ProcessAlive = func(pid int) bool { return pid == 1234 }
		deps.TryLock = func(f *os.File) error { return lock.ErrLocked }

		results := Diagnose(context.Background(), deps)
		lockRes := findResult(results, "Process Lock", "Process Lock")
		if lockRes == nil {
			t.Fatal("missing Process Lock result")
		}
		if lockRes.Status != SeverityWarn {
			t.Errorf("expected SeverityWarn for active lock held, got %v", lockRes.Status)
		}
		if !strings.Contains(lockRes.Message, "Lock held by active process") || !strings.Contains(lockRes.Message, "1234") {
			t.Errorf("expected message to mention active process and PID 1234, got %q", lockRes.Message)
		}
	})

	t.Run("active process holds lock via real acquire", func(t *testing.T) {
		deps := baseTestDeps(t)
		tmp := t.TempDir()
		lockPath := filepath.Join(tmp, "upp.lock")
		l, err := lock.Acquire(lockPath)
		if err != nil {
			t.Fatalf("failed to acquire lock: %v", err)
		}
		defer func() { _ = l.Release() }()

		deps.LockPath = func() (string, error) { return lockPath, nil }

		results := Diagnose(context.Background(), deps)
		lockRes := findResult(results, "Process Lock", "Process Lock")
		if lockRes == nil {
			t.Fatal("missing Process Lock result")
		}
		if lockRes.Status != SeverityWarn {
			t.Errorf("expected SeverityWarn for active lock held, got %v", lockRes.Status)
		}
		if !strings.Contains(lockRes.Message, "Lock held by active process") {
			t.Errorf("expected message to mention active process, got %q", lockRes.Message)
		}
	})

	t.Run("lock clean release removes file and doctor reports SeverityOK", func(t *testing.T) {
		deps := baseTestDeps(t)
		tmp := t.TempDir()
		lockPath := filepath.Join(tmp, "upp.lock")
		l, err := lock.Acquire(lockPath)
		if err != nil {
			t.Fatalf("failed to acquire lock: %v", err)
		}
		if err := l.Release(); err != nil {
			t.Fatalf("failed to release lock: %v", err)
		}

		deps.LockPath = func() (string, error) { return lockPath, nil }

		results := Diagnose(context.Background(), deps)
		lockRes := findResult(results, "Process Lock", "Process Lock")
		if lockRes == nil {
			t.Fatal("missing Process Lock result")
		}
		if lockRes.Status != SeverityOK {
			t.Errorf("expected SeverityOK after lock release, got %v", lockRes.Status)
		}
	})

	t.Run("stale lock with alive PID not holding lock", func(t *testing.T) {
		deps := baseTestDeps(t)
		tmp := t.TempDir()
		lockPath := filepath.Join(tmp, "upp.lock")
		_ = os.WriteFile(lockPath, []byte("5678\n"), 0o644)

		deps.LockPath = func() (string, error) { return lockPath, nil }
		deps.ProcessAlive = func(pid int) bool { return pid == 5678 }
		deps.TryLock = func(f *os.File) error { return nil }

		results := Diagnose(context.Background(), deps)
		lockRes := findResult(results, "Process Lock", "Process Lock")
		if lockRes == nil {
			t.Fatal("missing Process Lock result")
		}
		if lockRes.Status != SeverityWarn {
			t.Errorf("expected SeverityWarn for stale lock, got %v", lockRes.Status)
		}
		if !strings.Contains(lockRes.Message, "does not hold lock") {
			t.Errorf("expected message to mention does not hold lock, got %q", lockRes.Message)
		}
	})

	t.Run("tryLock unexpected error", func(t *testing.T) {
		deps := baseTestDeps(t)
		tmp := t.TempDir()
		lockPath := filepath.Join(tmp, "upp.lock")
		_ = os.WriteFile(lockPath, []byte("1234\n"), 0o644)

		deps.LockPath = func() (string, error) { return lockPath, nil }
		deps.TryLock = func(f *os.File) error { return errors.New("simulated I/O failure") }

		results := Diagnose(context.Background(), deps)
		lockRes := findResult(results, "Process Lock", "Process Lock")
		if lockRes == nil {
			t.Fatal("missing Process Lock result")
		}
		if lockRes.Status != SeverityWarn {
			t.Errorf("expected SeverityWarn for tryLock error, got %v", lockRes.Status)
		}
		if !strings.Contains(lockRes.Message, "Cannot test lock on file") {
			t.Errorf("expected message to mention Cannot test lock on file, got %q", lockRes.Message)
		}
	})

	t.Run("corrupted lock file", func(t *testing.T) {
		deps := baseTestDeps(t)
		tmp := t.TempDir()
		lockPath := filepath.Join(tmp, "upp.lock")
		_ = os.WriteFile(lockPath, []byte("not-a-number\n"), 0o644)

		deps.LockPath = func() (string, error) { return lockPath, nil }

		results := Diagnose(context.Background(), deps)
		lockRes := findResult(results, "Process Lock", "Process Lock")
		if lockRes == nil {
			t.Fatal("missing Process Lock result")
		}
		if lockRes.Status != SeverityWarn {
			t.Errorf("expected SeverityWarn for corrupted lock, got %v", lockRes.Status)
		}
	})
}

func TestDiagnose_PackageManagers(t *testing.T) {
	t.Run("single package manager detected on Linux", func(t *testing.T) {
		deps := baseTestDeps(t)
		deps.Platform = platform.Platform{OS: platform.OSLinux, Arch: "x86_64"}
		deps.LookPath = func(name string) (string, error) {
			if name == "apt" || name == "apt-get" {
				return "/usr/bin/apt", nil
			}
			return "", os.ErrNotExist
		}

		results := Diagnose(context.Background(), deps)
		pmRes := findResult(results, "Package Managers", "Package Managers")
		if pmRes == nil {
			t.Fatal("missing Package Managers result")
		}
		if pmRes.Status != SeverityOK {
			t.Errorf("expected SeverityOK for single manager, got %v: %s", pmRes.Status, pmRes.Message)
		}
	})

	t.Run("Linux with brew and apt conflict warning", func(t *testing.T) {
		deps := baseTestDeps(t)
		deps.Platform = platform.Platform{OS: platform.OSLinux, Arch: "x86_64"}
		deps.LookPath = func(name string) (string, error) {
			if name == "brew" {
				return "/home/linuxbrew/.linuxbrew/bin/brew", nil
			}
			if name == "apt" || name == "apt-get" {
				return "/usr/bin/apt", nil
			}
			return "", os.ErrNotExist
		}

		results := Diagnose(context.Background(), deps)
		pmRes := findResult(results, "Package Managers", "Package Managers")
		if pmRes == nil {
			t.Fatal("missing Package Managers result")
		}
		if pmRes.Status != SeverityWarn {
			t.Errorf("expected SeverityWarn for brew + apt conflict on Linux, got %v", pmRes.Status)
		}
		if !strings.Contains(pmRes.Message, "brew") || !strings.Contains(pmRes.Message, "apt") {
			t.Errorf("expected message to mention brew and apt, got %q", pmRes.Message)
		}
	})

	t.Run("no package manager detected", func(t *testing.T) {
		deps := baseTestDeps(t)
		deps.LookPath = func(name string) (string, error) {
			return "", os.ErrNotExist
		}

		results := Diagnose(context.Background(), deps)
		pmRes := findResult(results, "Package Managers", "Package Managers")
		if pmRes == nil {
			t.Fatal("missing Package Managers result")
		}
		if pmRes.Status != SeverityWarn {
			t.Errorf("expected SeverityWarn when no manager detected, got %v", pmRes.Status)
		}
	})
}

// mockAdapter is a minimal Adapter for tests.
type mockAdapter struct {
	name      string
	installed bool
}

func (m *mockAdapter) Name() string { return m.name }
func (m *mockAdapter) Detect() bool { return m.installed }
func (m *mockAdapter) Check(ctx context.Context) (adapters.UpdateInfo, error) {
	return adapters.UpdateInfo{}, nil
}
func (m *mockAdapter) Update(ctx context.Context, dryRun bool) (adapters.Result, error) {
	return adapters.Result{}, nil
}
func (m *mockAdapter) Info() adapters.ToolInfo {
	return adapters.ToolInfo{ID: m.name, Name: m.name}
}

func TestDiagnose_ToolPaths(t *testing.T) {
	t.Run("tool single installation", func(t *testing.T) {
		deps := baseTestDeps(t)
		deps.Adapters = []adapters.Adapter{
			&mockAdapter{name: "go", installed: true},
		}
		deps.FindAllPaths = func(name string) []string {
			if name == "go" {
				return []string{"/usr/local/go/bin/go"}
			}
			return nil
		}
		deps.LookPath = func(name string) (string, error) {
			if name == "go" {
				return "/usr/local/go/bin/go", nil
			}
			return "", os.ErrNotExist
		}

		results := Diagnose(context.Background(), deps)
		toolRes := findResult(results, "Tool Paths", "go")
		if toolRes == nil {
			t.Fatal("missing Tool Paths result for go")
		}
		if toolRes.Status != SeverityOK {
			t.Errorf("expected SeverityOK for unshadowed tool, got %v: %s", toolRes.Status, toolRes.Message)
		}
	})

	t.Run("tool shadowed installation", func(t *testing.T) {
		deps := baseTestDeps(t)
		deps.Adapters = []adapters.Adapter{
			&mockAdapter{name: "node", installed: true},
		}
		deps.FindAllPaths = func(name string) []string {
			if name == "node" {
				return []string{"/home/user/.nvm/versions/node/v20/bin/node", "/usr/bin/node"}
			}
			return nil
		}

		results := Diagnose(context.Background(), deps)
		toolRes := findResult(results, "Tool Paths", "node")
		if toolRes == nil {
			t.Fatal("missing Tool Paths result for node")
		}
		if toolRes.Status != SeverityWarn {
			t.Errorf("expected SeverityWarn for shadowed tool, got %v", toolRes.Status)
		}
		if !strings.Contains(toolRes.Message, "shadowed") {
			t.Errorf("expected message to mention shadowed, got %q", toolRes.Message)
		}
		if !strings.Contains(toolRes.Detail, "/usr/bin/node") {
			t.Errorf("expected Detail to show secondary path, got %q", toolRes.Detail)
		}
	})

	t.Run("configured tool missing from PATH", func(t *testing.T) {
		deps := baseTestDeps(t)
		deps.LoadConfig = func() (*config.Config, []string, error) {
			return &config.Config{
				Version: 1,
				Tools: map[string]config.ToolConfig{
					"uv": {Enabled: true},
				},
			}, nil, nil
		}
		deps.FindAllPaths = func(name string) []string {
			return nil
		}
		deps.LookPath = func(name string) (string, error) {
			return "", os.ErrNotExist
		}

		results := Diagnose(context.Background(), deps)
		toolRes := findResult(results, "Tool Paths", "uv")
		if toolRes == nil {
			t.Fatal("missing Tool Paths result for missing uv tool")
		}
		if toolRes.Status != SeverityWarn {
			t.Errorf("expected SeverityWarn for missing tool, got %v", toolRes.Status)
		}
	})

	t.Run("defaulted catalog tools from ApplyDefaults do not warn when uninstalled", func(t *testing.T) {
		deps := baseTestDeps(t)
		deps.Adapters = []adapters.Adapter{
			&mockAdapter{name: "uv", installed: false},
			&mockAdapter{name: "bun", installed: false},
		}
		deps.LoadConfig = func() (*config.Config, []string, error) {
			cfg := config.DefaultConfig()
			cfg.Tools["uv"] = config.ToolConfig{Enabled: true}
			config.ApplyDefaults(cfg)
			return cfg, nil, nil
		}
		deps.FindAllPaths = func(name string) []string { return nil }
		deps.LookPath = func(name string) (string, error) { return "", os.ErrNotExist }

		results := Diagnose(context.Background(), deps)
		if uvRes := findResult(results, "Tool Paths", "uv"); uvRes == nil || uvRes.Status != SeverityWarn {
			t.Errorf("expected explicit tool uv to warn when missing, got %+v", uvRes)
		}
		if bunRes := findResult(results, "Tool Paths", "bun"); bunRes != nil {
			t.Errorf("expected ApplyDefaults-injected uninstalled tool bun not to warn, got %+v", bunRes)
		}
	})

	t.Run("disabled custom tool via tools section is skipped", func(t *testing.T) {
		deps := baseTestDeps(t)
		deps.Adapters = []adapters.Adapter{}
		deps.LoadConfig = func() (*config.Config, []string, error) {
			return &config.Config{
				Version: 1,
				Tools: map[string]config.ToolConfig{
					"disabled-custom": {Enabled: false},
				},
				Custom: map[string]config.CustomTool{
					"disabled-custom": {Command: "nonexistent-bin --update"},
				},
			}, nil, nil
		}
		deps.FindAllPaths = func(name string) []string { return nil }
		deps.LookPath = func(name string) (string, error) { return "", os.ErrNotExist }

		results := Diagnose(context.Background(), deps)
		if res := findResult(results, "Tool Paths", "disabled-custom"); res != nil {
			t.Errorf("expected disabled custom tool not to be checked or warned, got %+v", res)
		}
	})

	t.Run("custom tool probes executable extracted from command", func(t *testing.T) {
		deps := baseTestDeps(t)
		deps.Adapters = []adapters.Adapter{}
		deps.LoadConfig = func() (*config.Config, []string, error) {
			return &config.Config{
				Version: 1,
				Tools:   map[string]config.ToolConfig{},
				Custom: map[string]config.CustomTool{
					"my-rust-updater": {Command: "FOO=1 sudo -u root rustup update"},
				},
			}, nil, nil
		}
		deps.FindAllPaths = func(name string) []string {
			if name == "rustup" {
				return []string{"/home/user/.cargo/bin/rustup"}
			}
			return nil
		}
		deps.LookPath = func(name string) (string, error) {
			if name == "rustup" {
				return "/home/user/.cargo/bin/rustup", nil
			}
			return "", os.ErrNotExist
		}

		results := Diagnose(context.Background(), deps)
		res := findResult(results, "Tool Paths", "my-rust-updater")
		if res == nil {
			t.Fatal("missing Tool Paths result for my-rust-updater")
		}
		if res.Status != SeverityOK {
			t.Errorf("expected SeverityOK when custom command binary 'rustup' is in PATH, got %v: %s", res.Status, res.Message)
		}
	})

	t.Run("apt avoids false-positive missing warning when apt-get present or Detect succeeds", func(t *testing.T) {
		deps := baseTestDeps(t)
		deps.Adapters = []adapters.Adapter{
			&mockAdapter{name: "apt", installed: true},
		}
		deps.LoadConfig = func() (*config.Config, []string, error) {
			return &config.Config{
				Version: 1,
				Tools: map[string]config.ToolConfig{
					"apt": {Enabled: true},
				},
			}, nil, nil
		}
		deps.FindAllPaths = func(name string) []string {
			if name == "apt-get" {
				return []string{"/usr/bin/apt-get"}
			}
			return nil
		}
		deps.LookPath = func(name string) (string, error) {
			if name == "apt-get" {
				return "/usr/bin/apt-get", nil
			}
			return "", os.ErrNotExist
		}

		results := Diagnose(context.Background(), deps)
		res := findResult(results, "Tool Paths", "apt")
		if res == nil {
			t.Fatal("missing Tool Paths result for apt")
		}
		if res.Status != SeverityOK {
			t.Errorf("expected SeverityOK for apt when apt-get/Detect succeeds, got %v: %s", res.Status, res.Message)
		}
	})
}

func TestDiagnose_Network(t *testing.T) {
	t.Run("network reachable", func(t *testing.T) {
		deps := baseTestDeps(t)
		deps.HTTPGet = func(ctx context.Context, url string) (int, error) {
			return http.StatusOK, nil
		}

		results := Diagnose(context.Background(), deps)
		ghRes := findResult(results, "Network", "api.github.com")
		if ghRes == nil {
			t.Fatal("missing GitHub API network result")
		}
		if ghRes.Status != SeverityOK {
			t.Errorf("expected SeverityOK for reachable github, got %v", ghRes.Status)
		}

		goRes := findResult(results, "Network", "go.dev")
		if goRes == nil {
			t.Fatal("missing go.dev network result")
		}
		if goRes.Status != SeverityOK {
			t.Errorf("expected SeverityOK for reachable go.dev, got %v", goRes.Status)
		}
	})

	t.Run("network unreachable", func(t *testing.T) {
		deps := baseTestDeps(t)
		deps.HTTPGet = func(ctx context.Context, url string) (int, error) {
			return 0, fmt.Errorf("connection refused to %s", url)
		}

		results := Diagnose(context.Background(), deps)
		ghRes := findResult(results, "Network", "api.github.com")
		if ghRes == nil {
			t.Fatal("missing GitHub API network result")
		}
		if ghRes.Status != SeverityWarn {
			t.Errorf("expected SeverityWarn for unreachable network, got %v", ghRes.Status)
		}
		if ghRes.FixHint == "" {
			t.Errorf("expected FixHint for network error, got empty")
		}
	})
}

func TestDefaultFindAllPaths_SymlinkAndHardlinkDeduplication(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink tests require special privileges on Windows")
	}

	t.Run("symlink across directories deduplicated", func(t *testing.T) {
		tmp := t.TempDir()
		binDir := filepath.Join(tmp, "bin")
		usrBinDir := filepath.Join(tmp, "usr_bin")
		if err := os.MkdirAll(binDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(usrBinDir, 0o755); err != nil {
			t.Fatal(err)
		}

		targetBin := filepath.Join(usrBinDir, "tool")
		if err := os.WriteFile(targetBin, []byte("#!/bin/sh\necho hi\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		symlinkBin := filepath.Join(binDir, "tool")
		if err := os.Symlink(targetBin, symlinkBin); err != nil {
			t.Fatal(err)
		}

		t.Setenv("PATH", binDir+string(filepath.ListSeparator)+usrBinDir)

		found := defaultFindAllPaths("tool")
		if len(found) != 1 {
			t.Fatalf("expected 1 deduplicated path, got %d: %v", len(found), found)
		}

		// Diagnose integration check: should not trigger shadowed warning
		deps := baseTestDeps(t)
		deps.FindAllPaths = defaultFindAllPaths
		deps.LookPath = func(name string) (string, error) {
			if name == "tool" {
				return found[0], nil
			}
			return "", os.ErrNotExist
		}
		deps.Adapters = []adapters.Adapter{
			&mockAdapter{name: "tool", installed: true},
		}

		results := Diagnose(context.Background(), deps)
		res := findResult(results, "Tool Paths", "tool")
		if res == nil {
			t.Fatal("missing Tool Paths result for tool")
		}
		if res.Status != SeverityOK {
			t.Errorf("expected SeverityOK (no shadowing), got %v: %s", res.Status, res.Message)
		}
	})

	t.Run("hardlink across directories deduplicated", func(t *testing.T) {
		tmp := t.TempDir()
		dir1 := filepath.Join(tmp, "dir1")
		dir2 := filepath.Join(tmp, "dir2")
		if err := os.MkdirAll(dir1, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(dir2, 0o755); err != nil {
			t.Fatal(err)
		}

		bin1 := filepath.Join(dir1, "tool")
		if err := os.WriteFile(bin1, []byte("#!/bin/sh\necho same\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		bin2 := filepath.Join(dir2, "tool")
		if err := os.Link(bin1, bin2); err != nil {
			t.Fatal(err)
		}

		t.Setenv("PATH", dir1+string(filepath.ListSeparator)+dir2)

		found := defaultFindAllPaths("tool")
		if len(found) != 1 {
			t.Fatalf("expected 1 deduplicated path for hardlinks, got %d: %v", len(found), found)
		}
	})

	t.Run("distinct binaries both returned and shadowed status triggered", func(t *testing.T) {
		tmp := t.TempDir()
		dir1 := filepath.Join(tmp, "dir1")
		dir2 := filepath.Join(tmp, "dir2")
		if err := os.MkdirAll(dir1, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(dir2, 0o755); err != nil {
			t.Fatal(err)
		}

		bin1 := filepath.Join(dir1, "tool")
		if err := os.WriteFile(bin1, []byte("#!/bin/sh\necho v1\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		bin2 := filepath.Join(dir2, "tool")
		if err := os.WriteFile(bin2, []byte("#!/bin/sh\necho v2\n"), 0o755); err != nil {
			t.Fatal(err)
		}

		t.Setenv("PATH", dir1+string(filepath.ListSeparator)+dir2)

		found := defaultFindAllPaths("tool")
		if len(found) != 2 {
			t.Fatalf("expected 2 distinct paths, got %d: %v", len(found), found)
		}

		// Diagnose integration check: should trigger shadowed warning
		deps := baseTestDeps(t)
		deps.FindAllPaths = defaultFindAllPaths
		deps.LookPath = func(name string) (string, error) {
			if name == "tool" {
				return found[0], nil
			}
			return "", os.ErrNotExist
		}
		deps.Adapters = []adapters.Adapter{
			&mockAdapter{name: "tool", installed: true},
		}

		results := Diagnose(context.Background(), deps)
		res := findResult(results, "Tool Paths", "tool")
		if res == nil {
			t.Fatal("missing Tool Paths result for tool")
		}
		if res.Status != SeverityWarn {
			t.Errorf("expected SeverityWarn (shadowed), got %v: %s", res.Status, res.Message)
		}
		if !strings.Contains(res.Message, "shadowed") {
			t.Errorf("expected shadowed message, got %q", res.Message)
		}
	})
}

func TestDoctor_NetworkParallel(t *testing.T) {
	started := make(chan struct{}, 2)
	release := make(chan struct{})
	deps := DoctorDeps{
		HTTPGet: func(ctx context.Context, url string) (int, error) {
			started <- struct{}{}
			select {
			case <-release:
				return 200, nil
			case <-ctx.Done():
				return 0, ctx.Err()
			}
		},
	}

	bothStarted := make(chan bool, 1)
	go func() {
		for i := 0; i < 2; i++ {
			select {
			case <-started:
			case <-time.After(2 * time.Second):
				close(release)
				bothStarted <- false
				return
			}
		}
		close(release)
		bothStarted <- true
	}()

	results := checkNetwork(context.Background(), nil, deps)
	if !<-bothStarted {
		t.Error("checkNetwork did not issue both HTTP requests concurrently")
	}

	if len(results) != 2 {
		t.Fatalf("expected 2 results, got %d", len(results))
	}
	if results[0].Name != "api.github.com" {
		t.Errorf("results[0].Name = %q, want api.github.com", results[0].Name)
	}
	if results[1].Name != "go.dev" {
		t.Errorf("results[1].Name = %q, want go.dev", results[1].Name)
	}
	for i, res := range results {
		if res.Status != SeverityOK {
			t.Errorf("results[%d].Status = %v, want SeverityOK", i, res.Status)
		}
	}
}

func TestDoctor_Network_ContextCanceled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	deps := DoctorDeps{
		HTTPGet: func(ctx context.Context, url string) (int, error) {
			t.Errorf("HTTPGet called unexpectedly for %s with canceled context", url)
			return 200, nil
		},
	}

	start := time.Now()
	results := checkNetwork(ctx, nil, deps)
	duration := time.Since(start)

	if duration >= 50*time.Millisecond {
		t.Errorf("checkNetwork with canceled context took %v, expected immediate abort", duration)
	}

	if len(results) != 2 {
		t.Fatalf("expected 2 results, got %d", len(results))
	}
	for i, res := range results {
		if res.Status != SeverityWarn {
			t.Errorf("results[%d].Status = %v, want SeverityWarn", i, res.Status)
		}
		if !strings.Contains(res.Message, "aborted") && !strings.Contains(res.Message, "canceled") {
			t.Errorf("results[%d].Message = %q, want abort/canceled message", i, res.Message)
		}
	}
}

func TestDiagnose_ContextCanceled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	invoked := false
	deps := baseTestDeps(t)
	deps.ConfigPath = func() (string, error) {
		invoked = true
		return "", errors.New("should not be called")
	}

	results := Diagnose(ctx, deps)
	if len(results) != 0 {
		t.Fatalf("Diagnose with canceled context returned %d results, want 0", len(results))
	}
	if invoked {
		t.Fatal("Diagnose with canceled context should return early without executing check phases")
	}
}

func TestGetPathDirs_CachingAndInvalidation(t *testing.T) {
	t.Setenv("PATH", "")
	if got := getPathDirs(); got != nil {
		t.Errorf("getPathDirs() on empty PATH = %v, want nil", got)
	}

	testPath := "/bin" + string(filepath.ListSeparator) + "/usr/bin"
	t.Setenv("PATH", testPath)
	dirs1 := getPathDirs()
	want0 := filepath.Clean("/bin")
	want1 := filepath.Clean("/usr/bin")
	if len(dirs1) != 2 || dirs1[0] != want0 || dirs1[1] != want1 {
		t.Fatalf("unexpected getPathDirs() = %v, want [%s %s]", dirs1, want0, want1)
	}

	dirs2 := getPathDirs()
	if len(dirs2) != len(dirs1) || &dirs1[0] != &dirs2[0] {
		t.Errorf("expected cached slice pointer to be reused, got %p vs %p", dirs1, dirs2)
	}

	newPath := "/opt/bin"
	t.Setenv("PATH", newPath)
	dirs3 := getPathDirs()
	want3 := filepath.Clean(newPath)
	if len(dirs3) != 1 || dirs3[0] != want3 {
		t.Fatalf("expected invalidated cache with new path, got %v, want [%s]", dirs3, want3)
	}
}

func TestGetPathDirs_Deduplication(t *testing.T) {
	sep := string(filepath.ListSeparator)
	// Includes duplicates and uncleaned paths (trailing slashes)
	dupPath := "/usr/bin" + sep + "/bin" + sep + "/usr/bin/" + sep + "/bin" + sep + "/opt/bin"
	t.Setenv("PATH", dupPath)

	dirs := getPathDirs()
	want := []string{filepath.Clean("/usr/bin"), filepath.Clean("/bin"), filepath.Clean("/opt/bin")}
	if len(dirs) != len(want) {
		t.Fatalf("got %d dirs (%v), want %d (%v)", len(dirs), dirs, len(want), want)
	}
	for i, w := range want {
		if dirs[i] != w {
			t.Errorf("dirs[%d] = %q, want %q", i, dirs[i], w)
		}
	}
}

func TestGetPathDirs_Concurrent(t *testing.T) {
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			for j := 0; j < 50; j++ {
				_ = getPathDirs()
			}
		}(i)
	}
	wg.Wait()
}

func TestDiagnose_LoadConfigMemoized(t *testing.T) {
	deps := baseTestDeps(t)
	loadCount := 0
	deps.LoadConfig = func() (*config.Config, []string, error) {
		loadCount++
		return &config.Config{
			Version: 1,
			Tools: map[string]config.ToolConfig{
				"git": {Enabled: true},
			},
		}, nil, nil
	}

	results := Diagnose(context.Background(), deps)
	if len(results) == 0 {
		t.Fatalf("expected diagnostic results, got empty")
	}

	if loadCount != 1 {
		t.Fatalf("expected deps.LoadConfig to be called exactly once, got %d", loadCount)
	}
}

type mockEnvToolAdapter struct {
	name     string
	detected bool
}

func (m *mockEnvToolAdapter) Name() string { return m.name }
func (m *mockEnvToolAdapter) Detect() bool { return m.detected }
func (m *mockEnvToolAdapter) Check(context.Context) (adapters.UpdateInfo, error) {
	return adapters.UpdateInfo{}, nil
}
func (m *mockEnvToolAdapter) Update(context.Context, bool) (adapters.Result, error) {
	return adapters.Result{}, nil
}
func (m *mockEnvToolAdapter) Info() adapters.ToolInfo {
	return adapters.ToolInfo{ID: m.name, Name: m.name}
}

func TestDiagnose_ShellFunctionEnvironmentTool(t *testing.T) {
	deps := baseTestDeps(t)
	deps.FindAllPaths = func(string) []string { return nil }
	deps.LookPath = func(string) (string, error) { return "", errors.New("not found in PATH") }
	deps.LoadConfig = func() (*config.Config, []string, error) {
		return &config.Config{
			Version: 1,
			Tools: map[string]config.ToolConfig{
				"nvm": {Enabled: true},
			},
		}, nil, nil
	}
	deps.Adapters = []adapters.Adapter{
		&mockEnvToolAdapter{name: "nvm", detected: true},
	}

	results := Diagnose(context.Background(), deps)
	res := findResult(results, "Tool Paths", "nvm")
	if res == nil {
		t.Fatal("expected result for nvm in Tool Paths")
	}
	if res.Status != SeverityOK {
		t.Errorf("expected SeverityOK for environment detected tool, got %v (msg: %s)", res.Status, res.Message)
	}
	if !strings.Contains(res.Message, "detected via environment") {
		t.Errorf("expected message to mention detected via environment, got %q", res.Message)
	}
}

func TestExtractCustomBinary(t *testing.T) {
	tests := []struct {
		name     string
		command  string
		fallback string
		want     string
	}{
		{
			name:     "empty command uses fallback",
			command:  "   ",
			fallback: "my-tool",
			want:     "my-tool",
		},
		{
			name:     "simple binary and args",
			command:  "rustup update",
			fallback: "my-rust",
			want:     "rustup",
		},
		{
			name:     "leading env var assignments",
			command:  "FOO=bar BAZ_1=qux mybin --update",
			fallback: "custom",
			want:     "mybin",
		},
		{
			name:     "env wrapper with flags and assignments",
			command:  "/usr/bin/env -i -u OLD_VAR FOO=1 target-bin upgrade",
			fallback: "custom",
			want:     "target-bin",
		},
		{
			name:     "sudo with user and preserve-env flags",
			command:  "sudo -u root -E apt-get update",
			fallback: "custom",
			want:     "apt-get",
		},
		{
			name:     "doas with user flag",
			command:  "doas -u admin pkg-tool upgrade",
			fallback: "custom",
			want:     "pkg-tool",
		},
		{
			name:     "pkexec with user flag",
			command:  "pkexec --user root fwupdmgr update",
			fallback: "custom",
			want:     "fwupdmgr",
		},
		{
			name:     "runas on windows",
			command:  "runas /user:Administrator updater.exe /silent",
			fallback: "custom",
			want:     "updater.exe",
		},
		{
			name:     "compound command with trailing semicolon",
			command:  "mytool; echo done",
			fallback: "custom",
			want:     "mytool",
		},
		{
			name:     "only env vars falls back to name",
			command:  "FOO=bar BAZ=1",
			fallback: "fallback-bin",
			want:     "fallback-bin",
		},
		{
			name:     "double-quoted path with spaces",
			command:  `"/Program Files/My Tool/updater.exe" --silent`,
			fallback: "custom",
			want:     "/Program Files/My Tool/updater.exe",
		},
		{
			name:     "single-quoted path with spaces",
			command:  `'/opt/My App/bin/tool' update`,
			fallback: "custom",
			want:     "/opt/My App/bin/tool",
		},
		{
			name:     "quoted env var value with spaces",
			command:  `FOO="bar baz" BAZ='hello world' mybin --update`,
			fallback: "custom",
			want:     "mybin",
		},
		{
			name:     "su with login flag username and -c command",
			command:  "su - root -c 'fwupdmgr update'",
			fallback: "custom",
			want:     "fwupdmgr",
		},
		{
			name:     "su with --command equals syntax",
			command:  `su root --command="FOO=1 fwupdmgr update"`,
			fallback: "custom",
			want:     "fwupdmgr",
		},
		{
			name:     "sudo combined short flags ending in -u",
			command:  "sudo -Eu root apt-get update",
			fallback: "custom",
			want:     "apt-get",
		},
		{
			name:     "chained privilege and env wrappers",
			command:  "sudo env -u VAR doas -nu user my-binary --flag",
			fallback: "custom",
			want:     "my-binary",
		},
		{
			name:     "sh -c wrapper extracts inner binary",
			command:  "sh -c 'rustup update'",
			fallback: "custom",
			want:     "rustup",
		},
		{
			name:     "sudo sh -c compound command extracts first inner binary",
			command:  "sudo sh -c 'apt-get update && apt-get upgrade -y'",
			fallback: "custom",
			want:     "apt-get",
		},
		{
			name:     "bash -lc wrapper with env var extracts inner binary",
			command:  "bash -lc 'FOO=1 my-custom-bin --upgrade'",
			fallback: "custom",
			want:     "my-custom-bin",
		},
		{
			name:     "cmd.exe /c wrapper on windows",
			command:  `cmd.exe /c "winget upgrade --all"`,
			fallback: "custom",
			want:     "winget",
		},
		{
			name:     "unquoted semicolon without space",
			command:  "mytool;echo done",
			fallback: "custom",
			want:     "mytool",
		},
		{
			name:     "unquoted and-and without space",
			command:  "mytool&&echo done",
			fallback: "custom",
			want:     "mytool",
		},
		{
			name:     "windows backslash path and .exe privilege wrapper",
			command:  `C:\Windows\System32\runas.exe /user:Admin updater.exe /silent`,
			fallback: "custom",
			want:     "updater.exe",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := platform.ExtractCommandBinary(tt.command, tt.fallback); got != tt.want {
				t.Errorf("platform.ExtractCommandBinary(%q, %q) = %q, want %q", tt.command, tt.fallback, got, tt.want)
			}
		})
	}
}

func TestCheckDirWritable_EdgeCases(t *testing.T) {
	t.Run("empty directory path fails", func(t *testing.T) {
		exists, err := checkDirWritable("   ")
		if exists || err == nil {
			t.Errorf("expected (false, err) for empty path, got (%v, %v)", exists, err)
		}
	})

	t.Run("target path is regular file", func(t *testing.T) {
		tmp := t.TempDir()
		f := filepath.Join(tmp, "file")
		if err := os.WriteFile(f, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		exists, err := checkDirWritable(f)
		if exists || err == nil {
			t.Errorf("expected (false, err) when target is a file, got (%v, %v)", exists, err)
		}
	})

	t.Run("does not create temp files or mutate directory mtime", func(t *testing.T) {
		tmp := t.TempDir()
		past := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
		if err := os.Chtimes(tmp, past, past); err != nil {
			t.Fatal(err)
		}
		beforeFi, err := os.Stat(tmp)
		if err != nil {
			t.Fatal(err)
		}

		exists, writeErr := checkDirWritable(tmp)
		if !exists || writeErr != nil {
			t.Fatalf("expected (true, nil) for writable temp dir, got (%v, %v)", exists, writeErr)
		}

		afterFi, err := os.Stat(tmp)
		if err != nil {
			t.Fatal(err)
		}
		if !afterFi.ModTime().Equal(beforeFi.ModTime()) {
			t.Errorf("checkDirWritable mutated directory mtime: before=%v, after=%v", beforeFi.ModTime(), afterFi.ModTime())
		}
	})

	t.Run("read-only existing directory on unix", func(t *testing.T) {
		if runtime.GOOS == "windows" || os.Geteuid() == 0 {
			t.Skip("chmod 0555 writability test applies to non-root unix")
		}
		tmp := t.TempDir()
		roDir := filepath.Join(tmp, "ro")
		if err := os.MkdirAll(roDir, 0o555); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(roDir, 0o755) })

		exists, err := checkDirWritable(roDir)
		if !exists || err == nil {
			t.Errorf("expected (true, err) for existing read-only dir, got (%v, %v)", exists, err)
		}

		missingChild := filepath.Join(roDir, "upp", "nested")
		existsChild, errChild := checkDirWritable(missingChild)
		if existsChild || errChild == nil {
			t.Errorf("expected (false, err) for missing child under read-only ancestor, got (%v, %v)", existsChild, errChild)
		}
		if _, statErr := os.Stat(filepath.Join(roDir, "upp")); !os.IsNotExist(statErr) {
			t.Errorf("checkDirWritable must not create child directory, statErr = %v", statErr)
		}
	})
}

func TestDiagnose_AptDetectFallbackWithoutAptGetInLookPath(t *testing.T) {
	deps := baseTestDeps(t)
	deps.Adapters = []adapters.Adapter{
		&mockAdapter{name: "apt", installed: true},
	}
	deps.LoadConfig = func() (*config.Config, []string, error) {
		return &config.Config{
			Version: 1,
			Tools: map[string]config.ToolConfig{
				"apt": {Enabled: true},
			},
		}, nil, nil
	}
	deps.FindAllPaths = func(string) []string { return nil }
	deps.LookPath = func(string) (string, error) { return "", os.ErrNotExist }

	results := Diagnose(context.Background(), deps)
	res := findResult(results, "Tool Paths", "apt")
	if res == nil {
		t.Fatal("expected Tool Paths result for apt")
	}
	if res.Status != SeverityOK {
		t.Errorf("expected SeverityOK when apt Detect() succeeds, got %v: %s", res.Status, res.Message)
	}
}

func TestDiagnose_ToolPaths_ExplicitMissingPathDoesNotFallbackToBasename(t *testing.T) {
	deps := baseTestDeps(t)
	deps.Adapters = []adapters.Adapter{}
	missingGit := filepath.Join(t.TempDir(), "nonexistent", "bin", "git")
	deps.LoadConfig = func() (*config.Config, []string, error) {
		return &config.Config{
			Version: 1,
			Custom: map[string]config.CustomTool{
				"custom-git": {Command: missingGit + " pull"},
			},
		}, nil, nil
	}
	deps.FindAllPaths = func(name string) []string {
		if name == "git" {
			return []string{"/usr/bin/git"}
		}
		return nil
	}
	deps.LookPath = func(name string) (string, error) {
		if name == "git" {
			return "/usr/bin/git", nil
		}
		return "", os.ErrNotExist
	}

	results := Diagnose(context.Background(), deps)
	res := findResult(results, "Tool Paths", "custom-git")
	if res == nil {
		t.Fatal("expected Tool Paths result for custom-git")
	}
	if res.Status != SeverityWarn {
		t.Errorf("expected SeverityWarn for missing explicit binary path %s, got %v: %s", missingGit, res.Status, res.Message)
	}
}

func TestDiagnose_ToolPaths_SkipsOtherPlatformToolsAndRespectsLookPathOnly(t *testing.T) {
	deps := baseTestDeps(t)
	deps.Platform = platform.Platform{OS: platform.OSLinux, Arch: "x86_64"}
	deps.Adapters = []adapters.Adapter{}
	deps.FindAllPaths = nil
	deps.LookPath = func(name string) (string, error) {
		if name == "rustup" {
			return "/home/user/.cargo/bin/rustup", nil
		}
		return "", os.ErrNotExist
	}
	deps.LoadConfig = func() (*config.Config, []string, error) {
		return &config.Config{
			Version: 1,
			Tools: map[string]config.ToolConfig{
				"winget":   {Enabled: true},
				"brew":     {Enabled: true, Platforms: []string{"macos"}},
				"mac-tool": {Enabled: true, Platforms: []string{"darwin"}},
			},
			Custom: map[string]config.CustomTool{
				"mac-tool":   {Command: "mac-only-bin --update"},
				"linux-rust": {Command: "sh -c 'rustup update'"},
			},
		}, nil, nil
	}

	results := Diagnose(context.Background(), deps)
	if res := findResult(results, "Tool Paths", "winget"); res != nil {
		t.Errorf("expected Windows-only official tool winget to be skipped on Linux, got %+v", res)
	}
	if res := findResult(results, "Tool Paths", "brew"); res != nil {
		t.Errorf("expected macOS-restricted brew to be skipped on Linux, got %+v", res)
	}
	if res := findResult(results, "Tool Paths", "mac-tool"); res != nil {
		t.Errorf("expected darwin-restricted custom tool mac-tool to be skipped on Linux, got %+v", res)
	}
	rustRes := findResult(results, "Tool Paths", "linux-rust")
	if rustRes == nil || rustRes.Status != SeverityOK {
		t.Errorf("expected linux-rust to resolve rustup via LookPath when FindAllPaths is nil, got %+v", rustRes)
	}
}

func TestDoctor_ToolPaths_UninstalledNvmWarnsWithHint(t *testing.T) {
	deps := baseTestDeps(t)
	deps.LoadConfig = func() (*config.Config, []string, error) {
		return &config.Config{
			Tools: map[string]config.ToolConfig{
				"nvm": {Enabled: true},
			},
		}, nil, nil
	}
	deps.Adapters = []adapters.Adapter{
		&mockEnvToolAdapter{name: "nvm", detected: false},
	}
	deps.FindAllPaths = func(name string) []string {
		t.Errorf("FindAllPaths(%q) should not be called for shell-function tool nvm", name)
		return nil
	}

	results := Diagnose(context.Background(), deps)
	res := findResult(results, "Tool Paths", "nvm")
	if res == nil {
		t.Fatal("expected result for nvm in Tool Paths")
	}
	if res.Status != SeverityWarn {
		t.Errorf("expected Status SeverityWarn, got %v (%s)", res.Status, res.Message)
	}
	if !strings.Contains(res.FixHint, "NVM_DIR") || !strings.Contains(res.FixHint, "~/.nvm/nvm.sh") {
		t.Errorf("expected FixHint to mention NVM_DIR and ~/.nvm/nvm.sh, got: %q", res.FixHint)
	}
}

func TestDoctorPackage_NoOfficialAdaptersImport(t *testing.T) {
	fset := token.NewFileSet()
	pkgs, err := parser.ParseDir(fset, ".", func(fi os.FileInfo) bool {
		return !strings.HasSuffix(fi.Name(), "_test.go")
	}, parser.ImportsOnly)
	if err != nil {
		t.Fatalf("failed to parse doctor package directory: %v", err)
	}

	const forbidden = "github.com/JhnFrankz/upp/internal/adapters/official"
	for _, pkg := range pkgs {
		for filename, file := range pkg.Files {
			for _, imp := range file.Imports {
				path := strings.Trim(imp.Path.Value, `"`)
				if strings.Contains(path, forbidden) {
					t.Errorf("architectural boundary violation: %s imports %q", filename, path)
				}
			}
		}
	}
}

func TestDiagnose_ToolPaths_DuplicateAdaptersPrioritizesDetecting(t *testing.T) {
	tmpDir := t.TempDir()
	deps := DoctorDeps{
		ConfigPath: func() (string, error) { return filepath.Join(tmpDir, "config.toml"), nil },
		ConfigDir:  func() (string, error) { return tmpDir, nil },
		CacheDir:   func() (string, error) { return tmpDir, nil },
		LoadConfig: func() (*config.Config, []string, error) {
			return &config.Config{}, nil, nil
		},
		LockPath:     func() (string, error) { return filepath.Join(tmpDir, "lock"), nil },
		ProcessAlive: func(pid int) bool { return false },
		TryLock:      func(f *os.File) error { return nil },
		LookPath:     func(name string) (string, error) { return "", os.ErrNotExist },
		FindAllPaths: func(name string) []string { return nil },
		Platform:     platform.Platform{OS: "linux", Arch: "x86_64"},
		Adapters: []adapters.Adapter{
			&mockAdapter{name: "nvm", installed: false},
			&mockAdapter{name: "nvm", installed: true},
		},
		HTTPGet: func(ctx context.Context, url string) (int, error) { return 200, nil },
	}

	results := Diagnose(context.Background(), deps)

	var nvmRes *CheckResult
	for i := range results {
		if results[i].Name == "nvm" && results[i].Category == "Tool Paths" {
			nvmRes = &results[i]
			break
		}
	}
	if nvmRes == nil {
		t.Fatalf("expected nvm check result, got none in %+v", results)
	}
	if nvmRes.Status != SeverityOK {
		t.Errorf("expected nvm status OK, got %v (%s)", nvmRes.Status, nvmRes.Message)
	}
	if !strings.Contains(nvmRes.Message, "detected via environment") {
		t.Errorf("expected message containing 'detected via environment', got: %s", nvmRes.Message)
	}
}

func TestDefaultHTTPGet_UsesHEAD(t *testing.T) {
	var method string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method = r.Method
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	status, err := defaultHTTPGet(context.Background(), srv.URL)
	if err != nil {
		t.Fatalf("defaultHTTPGet error: %v", err)
	}
	if status != http.StatusOK {
		t.Fatalf("status = %d, want 200", status)
	}
	if method != http.MethodHead {
		t.Errorf("method = %q, want HEAD", method)
	}
}

func TestDiagnose_OverlapsNetworkWithLocalChecks(t *testing.T) {
	localEntered := make(chan struct{})
	netEntered := make(chan struct{})
	var localOnce, netOnce sync.Once
	var overlapped bool

	deps := DoctorDeps{
		ConfigPath: func() (string, error) { return "/nonexistent/config.toml", nil },
		ConfigDir:  func() (string, error) { return "/nonexistent/cfg", nil },
		CacheDir:   func() (string, error) { return "/nonexistent/cache", nil },
		LockPath:   func() (string, error) { return "/nonexistent/upp.lock", nil },
		LoadConfig: func() (*config.Config, []string, error) { return config.DefaultConfig(), nil, nil },
		Platform:   platform.Platform{OS: platform.OSLinux, Arch: "x86_64"},
		LookPath: func(string) (string, error) {
			localOnce.Do(func() {
				close(localEntered)
				select {
				case <-netEntered:
					overlapped = true
				case <-time.After(150 * time.Millisecond):
				}
			})
			return "", os.ErrNotExist
		},
		FindAllPaths: func(string) []string { return nil },
		HTTPGet: func(ctx context.Context, url string) (int, error) {
			netOnce.Do(func() {
				close(netEntered)
				select {
				case <-localEntered:
				case <-time.After(150 * time.Millisecond):
				}
			})
			return 200, nil
		},
	}

	_ = Diagnose(context.Background(), deps)
	if !overlapped {
		t.Error("expected checkNetwork to overlap concurrently with local checks")
	}
}

func TestGetPathDirs_SkipsEmptySegmentsWithoutDot(t *testing.T) {
	t.Setenv("PATH", "/usr/bin::/bin:")
	dirs := getPathDirs()
	for _, d := range dirs {
		if d == "." || d == "" {
			t.Errorf("getPathDirs() produced %q from empty PATH segment in %v", d, dirs)
		}
	}
}

func TestRemoveLockHintForOS(t *testing.T) {
	if got := removeLockHintForOS("windows", `C:\my dir\[upp]\upp.lock`); got != `Remove-Item -Force -LiteralPath 'C:\my dir\[upp]\upp.lock'` {
		t.Errorf("windows hint = %q, want Remove-Item -Force -LiteralPath", got)
	}
	if got := removeLockHintForOS("linux", "/tmp/my dir/upp.lock"); got != "rm '/tmp/my dir/upp.lock'" {
		t.Errorf("linux hint = %q, want quoted rm path", got)
	}
}

func TestWindowsPathExts(t *testing.T) {
	t.Setenv("PATHEXT", ".COM;.EXE;.PS1")
	got := windowsPathExts("mytool")
	for _, want := range []string{".com", ".exe", ".ps1"} {
		found := false
		for _, g := range got {
			if g == want {
				found = true
			}
		}
		if !found {
			t.Errorf("windowsPathExts(mytool) = %v, missing %q", got, want)
		}
	}
	for _, g := range got {
		if g == "" {
			t.Errorf("windowsPathExts(mytool) = %v, must not include empty extension when name has no ext", got)
		}
	}
	gotWithExt := windowsPathExts("mytool.exe")
	if len(gotWithExt) == 0 || gotWithExt[0] != "" {
		t.Errorf("windowsPathExts(mytool.exe) = %v, want empty ext first", gotWithExt)
	}
}

func TestCheckLockOpenError_ENOENTReturnsOK(t *testing.T) {
	res := lockOpenErrorResult("/tmp/upp.lock", os.ErrNotExist)
	if res.Status != SeverityOK {
		t.Errorf("status = %v, want SeverityOK on concurrent lock removal", res.Status)
	}
}

func TestCheckToolPaths_IgnoresCollidingCustomEntries(t *testing.T) {
	cfg := config.DefaultConfig()
	config.ApplyDefaults(cfg)
	cfg.Tools["go"] = config.ToolConfig{Enabled: true}
	cfg.Custom["go"] = config.CustomTool{Command: "echo colliding-custom-go"}
	cfg.Custom["winget"] = config.CustomTool{Command: "echo colliding-off-platform-winget"}

	var probed []string
	deps := DoctorDeps{
		Platform: platform.Platform{OS: platform.OSLinux, Arch: "amd64"},
		LoadConfig: func() (*config.Config, []string, error) {
			return cfg, nil, nil
		},
		LookPath: func(name string) (string, error) {
			probed = append(probed, name)
			if name == "go" {
				return "/usr/local/go/bin/go", nil
			}
			return "", os.ErrNotExist
		},
		FindAllPaths: func(name string) []string {
			if name == "go" {
				return []string{"/usr/local/go/bin/go"}
			}
			return nil
		},
	}

	results := checkToolPaths(nil, deps)
	for _, p := range probed {
		if p == "echo" {
			t.Errorf("doctor probed colliding custom binary %q; official tools must take precedence", p)
		}
		if p == "winget" {
			t.Errorf("doctor probed off-platform colliding custom tool %q on linux", p)
		}
	}
	for _, r := range results {
		if r.Name == "winget" {
			t.Errorf("doctor reported off-platform colliding tool %q on linux: %+v", r.Name, r)
		}
		if r.Name == "go" && strings.Contains(r.Message, "echo") {
			t.Errorf("doctor reported colliding custom binary for go: %+v", r)
		}
	}
}
