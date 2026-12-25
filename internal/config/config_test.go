package config

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/JhnFrankz/upp/internal/platform"
)

func testConfigDir(t *testing.T, tmpDir string) string {
	t.Helper()
	t.Setenv("HOME", tmpDir)
	t.Setenv("APPDATA", filepath.Join(tmpDir, "AppData", "Roaming"))
	dir, err := ConfigDir()
	if err != nil {
		t.Fatalf("ConfigDir: %v", err)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	return dir
}

func TestDefaultConfig(t *testing.T) {
	cfg := DefaultConfig()

	if cfg.Version != 1 {
		t.Errorf("expected version 1, got %d", cfg.Version)
	}
	if cfg.Tools == nil {
		t.Error("tools map should not be nil")
	}
	if cfg.Custom == nil {
		t.Error("custom map should not be nil")
	}
}

func TestValidate(t *testing.T) {
	tests := []struct {
		name    string
		cfg     *Config
		wantErr bool
	}{
		{
			name:    "valid config",
			cfg:     DefaultConfig(),
			wantErr: false,
		},
		{
			name:    "nil config",
			cfg:     nil,
			wantErr: true,
		},
		{
			name: "invalid version",
			cfg: &Config{
				Version:  0,
				Settings: Settings{},
			},
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Validate(tt.cfg)
			if (err != nil) != tt.wantErr {
				t.Errorf("Validate() error = %v, wantErr %v", err, tt.wantErr)
			}
		})
	}
}

func TestValidate_DarwinPlatformAliasOnMacOS(t *testing.T) {
	oldDetect := detectPlatformFn
	detectPlatformFn = func() (platform.Platform, error) {
		return platform.Platform{OS: platform.OSMacOS, Arch: platform.ArchArm64}, nil
	}
	defer func() { detectPlatformFn = oldDetect }()

	cfg := DefaultConfig()
	cfg.Tools["mytool"] = ToolConfig{
		Enabled:   true,
		Platforms: []string{"darwin"},
	}
	cfg.Custom["mytool"] = CustomTool{
		Command: "mytool --update",
	}

	cfg.Tools["mytool-upper"] = ToolConfig{
		Enabled:   true,
		Platforms: []string{"Darwin"},
	}
	cfg.Custom["mytool-upper"] = CustomTool{
		Command: "mytool --update",
	}

	cfg.Tools["mytool-spaces"] = ToolConfig{
		Enabled:   true,
		Platforms: []string{" darwin "},
	}
	cfg.Custom["mytool-spaces"] = CustomTool{
		Command: "mytool --update",
	}

	cfg.Tools["mytool-macos-upper"] = ToolConfig{
		Enabled:   true,
		Platforms: []string{"MacOS"},
	}
	cfg.Custom["mytool-macos-upper"] = CustomTool{
		Command: "mytool --update",
	}

	if _, err := Validate(cfg); err != nil {
		t.Fatalf("Validate() unexpected error: %v", err)
	}

	for _, id := range []string{"mytool", "mytool-upper", "mytool-spaces", "mytool-macos-upper"} {
		if !cfg.Tools[id].Enabled {
			t.Errorf("tool %q with platform normalization/alias should remain enabled on macOS, got disabled", id)
		}
	}
}

func TestValidate_ReadOnlyDoesNotMutateTools(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Tools["linux-tool"] = ToolConfig{
		Enabled:   true,
		Platforms: []string{"linux"},
	}
	cfg.Custom["linux-tool"] = CustomTool{
		Command: "linux-tool-update",
	}

	cfg.Tools["windows-tool"] = ToolConfig{
		Enabled:   true,
		Platforms: []string{"windows"},
	}
	cfg.Custom["windows-tool"] = CustomTool{
		Command: "windows-tool-update",
	}

	// Also verify official tools whose platforms are resolved via official catalog
	cfg.Tools["apt"] = ToolConfig{Enabled: true}
	cfg.Tools["winget"] = ToolConfig{Enabled: true}
	cfg.Tools["nvm"] = ToolConfig{Enabled: true}

	if _, err := Validate(cfg); err != nil {
		t.Fatalf("Validate() unexpected error: %v", err)
	}

	if !cfg.Tools["linux-tool"].Enabled {
		t.Errorf("Validate() must not mutate tool.Enabled to false for linux-tool")
	}
	if !cfg.Tools["windows-tool"].Enabled {
		t.Errorf("Validate() must not mutate tool.Enabled to false for windows-tool")
	}
	if !cfg.Tools["apt"].Enabled {
		t.Errorf("Validate() must not mutate tool.Enabled to false for official tool apt")
	}
	if !cfg.Tools["winget"].Enabled {
		t.Errorf("Validate() must not mutate tool.Enabled to false for official tool winget")
	}
	if !cfg.Tools["nvm"].Enabled {
		t.Errorf("Validate() must not mutate tool.Enabled to false for official tool nvm")
	}
}

func TestLoadMissingFile(t *testing.T) {
	tmpDir := t.TempDir()
	testConfigDir(t, tmpDir)

	cfg, _, err := Load()
	if err != nil {
		t.Fatalf("Load() on missing file should not error: %v", err)
	}

	if cfg.Version != 1 {
		t.Errorf("expected default version 1, got %d", cfg.Version)
	}
}

func TestLoadValidTOML(t *testing.T) {
	tmpDir := t.TempDir()
	cfgDir := testConfigDir(t, tmpDir)

	tomlContent := `
version = 1

[settings]
check_self_update = false

[tools.npm]
enabled = true
`
	if err := os.WriteFile(filepath.Join(cfgDir, "config.toml"), []byte(tomlContent), 0o644); err != nil {
		t.Fatal(err)
	}

	// The removed check_self_update key must be tolerated as an unknown
	// settings key (spec config-system forward compatibility).
	cfg, _, err := Load()
	if err != nil {
		t.Fatalf("Load() error: %v", err)
	}

	if !cfg.Tools["npm"].Enabled {
		t.Error("expected npm to be enabled")
	}
}

func TestLoadInvalidTOML(t *testing.T) {
	tmpDir := t.TempDir()
	cfgDir := testConfigDir(t, tmpDir)

	badToml := `this is not valid toml {{{`
	if err := os.WriteFile(filepath.Join(cfgDir, "config.toml"), []byte(badToml), 0o644); err != nil {
		t.Fatal(err)
	}

	_, _, err := Load()
	if err == nil {
		t.Error("Load() should error on invalid TOML")
	}
}

// --- Phase 2: Defaults Tests ---

func TestApplyDefaultsEmptyConfig(t *testing.T) {
	cfg := &Config{
		Version:  ConfigVersion,
		Settings: Settings{},
		Tools:    nil,
		Custom:   nil,
	}

	ApplyDefaults(cfg)

	if cfg.Tools == nil {
		t.Fatal("ApplyDefaults should initialize Tools map")
	}
	// Should have tools from the platform catalog
	if len(cfg.Tools) == 0 {
		t.Error("expected at least one tool from platform catalog")
	}
}

func TestApplyDefaultsPartialConfig(t *testing.T) {
	cfg := &Config{
		Version:  ConfigVersion,
		Settings: Settings{},
		Tools: map[string]ToolConfig{
			"apt": {Enabled: false},
		},
		Custom: make(map[string]CustomTool),
	}

	ApplyDefaults(cfg)

	// User's explicit setting should be preserved

	// User's explicit tool config should be preserved
	if cfg.Tools["apt"].Enabled {
		t.Error("expected apt to remain disabled (user override)")
	}

	// Other platform tools should be added with defaults
	for id, tool := range cfg.Tools {
		if id == "apt" {
			continue
		}
		if !tool.Enabled {
			t.Errorf("expected tool %q to be enabled by default", id)
		}
	}
}

func TestApplyDefaultsDoesNotOverride(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Tools["npm"] = ToolConfig{Enabled: false}

	ApplyDefaults(cfg)

	if cfg.Tools["npm"].Enabled {
		t.Error("ApplyDefaults should not override existing tool config")
	}
}

func TestApplyDefaults_OnDefaultConfig(t *testing.T) {
	cfg := DefaultConfig()
	ApplyDefaults(cfg)

	if cfg.Version != 1 {
		t.Errorf("expected version 1, got %d", cfg.Version)
	}
	if len(cfg.Tools) == 0 {
		t.Error("expected platform tools to be populated")
	}
}

// --- Phase 2: Load-state Tests (D6: defaults only for existing files) ---

func TestExists_MissingFile(t *testing.T) {
	tmpDir := t.TempDir()
	testConfigDir(t, tmpDir)

	if Exists() {
		t.Error("Exists() should be false when no config file exists")
	}
}

func TestExists_ExistingFile(t *testing.T) {
	tmpDir := t.TempDir()
	testConfigDir(t, tmpDir)

	if err := Save(DefaultConfig()); err != nil {
		t.Fatal(err)
	}
	if !Exists() {
		t.Error("Exists() should be true after Save")
	}
}

// TestLoadStrayInteractiveKey locks the D8 tolerance contract: an existing
// config with a leftover `interactive` key loads silently (unknown settings
// ignored), and export/import NEVER re-emit the key.
func TestLoadStrayInteractiveKey(t *testing.T) {
	tmpDir := t.TempDir()
	cfgDir := testConfigDir(t, tmpDir)

	tomlContent := "version = 1\n\n[settings]\ninteractive = false\n"
	if err := os.WriteFile(filepath.Join(cfgDir, "config.toml"), []byte(tomlContent), 0o644); err != nil {
		t.Fatal(err)
	}

	cfg, _, err := Load()
	if err != nil {
		t.Fatalf("Load() with stray interactive key should not error: %v", err)
	}
	if cfg.Version != 1 {
		t.Errorf("version = %d, want 1", cfg.Version)
	}
}

// TestLoadStrayCheckSelfUpdateKey_NeverRewritten locks the config-system
// forward-compatibility contract for the removed hint setting (spec
// config-system migration): an existing config containing
// `check_self_update = true` loads silently as an unknown settings key,
// and Save NEVER rewrites the key back into the file.
func TestLoadStrayCheckSelfUpdateKey_NeverRewritten(t *testing.T) {
	tmpDir := t.TempDir()
	cfgDir := testConfigDir(t, tmpDir)

	tomlContent := "version = 1\n\n[settings]\ncheck_self_update = true\n"
	path := filepath.Join(cfgDir, "config.toml")
	if err := os.WriteFile(path, []byte(tomlContent), 0o644); err != nil {
		t.Fatal(err)
	}

	cfg, _, err := Load()
	if err != nil {
		t.Fatalf("Load() with stray check_self_update key should not error: %v", err)
	}
	if cfg.Version != 1 {
		t.Errorf("version = %d, want 1", cfg.Version)
	}

	// Save must never re-emit the removed key: struct-only encoding drops it.
	if err := Save(cfg); err != nil {
		t.Fatalf("Save() error: %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "check_self_update") {
		t.Errorf("Save must not rewrite the removed check_self_update key, got:\n%s", data)
	}
}

func TestLoadMissingFile_NoDefaults(t *testing.T) {
	tmpDir := t.TempDir()
	testConfigDir(t, tmpDir)

	cfg, _, err := Load()
	if err != nil {
		t.Fatalf("Load() on missing file should not error: %v", err)
	}
	// D6: ApplyDefaults runs only when the file exists — a missing file must
	// NOT be merged with the platform catalog.
	if len(cfg.Tools) != 0 {
		t.Errorf("missing file: expected no catalog defaults, got %d tools", len(cfg.Tools))
	}
}

func TestLoadEmptyFile_AppliesDefaults(t *testing.T) {
	tmpDir := t.TempDir()
	cfgDir := testConfigDir(t, tmpDir)

	if err := os.WriteFile(filepath.Join(cfgDir, "config.toml"), []byte(""), 0o644); err != nil {
		t.Fatal(err)
	}

	cfg, _, err := Load()
	if err != nil {
		t.Fatalf("Load() on empty file should not error: %v", err)
	}
	// Empty existing file → all defaults applied; NOT first-run.
	if len(cfg.Tools) == 0 {
		t.Error("empty existing file should get platform catalog defaults")
	}
}

func TestLoadPartialConfig_CatalogDefaults(t *testing.T) {
	tmpDir := t.TempDir()
	cfgDir := testConfigDir(t, tmpDir)

	tomlContent := "version = 1\n\n[settings]\nlanguage = \"es\"\n"
	if err := os.WriteFile(filepath.Join(cfgDir, "config.toml"), []byte(tomlContent), 0o644); err != nil {
		t.Fatal(err)
	}

	cfg, _, err := Load()
	if err != nil {
		t.Fatalf("Load() on partial config should not error: %v", err)
	}
	// Unknown settings (e.g. a leftover language key) are tolerated and
	// ignored; tool sections default to the catalog.
	if len(cfg.Tools) == 0 {
		t.Error("partial config: tool sections should default to the platform catalog")
	}
}

func TestLoadFullConfig_AsIs(t *testing.T) {
	tmpDir := t.TempDir()
	testConfigDir(t, tmpDir)

	orig := DefaultConfig()
	ApplyDefaults(orig)
	orig.Custom["mytool"] = CustomTool{Command: "mytool --update", Trusted: true}
	if err := Save(orig); err != nil {
		t.Fatal(err)
	}

	loaded, _, err := Load()
	if err != nil {
		t.Fatalf("Load() on full config should not error: %v", err)
	}
	if len(loaded.Tools) != len(orig.Tools) {
		t.Errorf("full config: defaults must not add tools (got %d, want %d)", len(loaded.Tools), len(orig.Tools))
	}
	if loaded.Custom["mytool"].Command != "mytool --update" {
		t.Errorf("full config: custom tool lost, got %q", loaded.Custom["mytool"].Command)
	}
}

// --- WU4: config CustomTool.Manager + validation/init hygiene ---

// TestValidate_ValidManager pins that a custom tool declaring a known official
// manager (a manager-kind tool, e.g. "brew") loads and validates cleanly; the
// Manager field round-trips unchanged (spec Config Format: a custom tool MAY
// declare an owning manager).
func TestValidate_ValidManager(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Custom["mytool"] = CustomTool{
		Command: "mytool --update",
		Trusted: true,
		Manager: "brew",
	}

	_, err := Validate(cfg)
	if err != nil {
		t.Fatalf("Validate() with a valid manager should not error: %v", err)
	}
	if cfg.Custom["mytool"].Manager != "brew" {
		t.Errorf("CustomTool.Manager = %q, want %q", cfg.Custom["mytool"].Manager, "brew")
	}
}

// TestValidate_UnknownManagerIgnoredWarn pins the forward-compatible contract
// (spec Config Format): an unknown or non-manager `manager` value MUST be
// ignored (the tool proceeds standalone) AND a warning MUST be returned to the
// caller as data. Validate itself returns a nil error (non-fatal) and never
// writes to a terminal stream; the presentation layer renders the warnings.
func TestValidate_UnknownManagerIgnoredWarn(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Custom["mytool"] = CustomTool{
		Command: "mytool --update",
		Manager: "bogus", // not a known manager
	}

	warnings, err := Validate(cfg)
	if err != nil {
		t.Fatalf("Validate() with an unknown manager must not error (forward-compatible): %v", err)
	}

	// Validate is strictly read-only (CQS): it must NOT mutate cfg.Custom["mytool"].Manager.
	if cell, ok := cfg.Custom["mytool"]; !ok || cell.Manager != "bogus" {
		t.Errorf("Validate() must preserve declared manager on struct (read-only CQS), got %+v", cfg.Custom["mytool"])
	}

	want := []string{`custom tool "mytool": unknown manager "bogus" ignored; tool proceeds standalone`}
	if !slices.Equal(warnings, want) {
		t.Errorf("Validate() warnings = %q, want %q", warnings, want)
	}
}

// TestValidate_NonManagerWarning pins that a value naming a NOT-manager official
// tool (e.g. "nvm", KindTool) is also rejected with a warning — manager must be
// a manager-kind official tool, not merely any known tool ID.
func TestValidate_NonManagerWarning(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Custom["mytool"] = CustomTool{
		Command: "mytool --update",
		Manager: "nvm", // official tool, but KindTool, not a manager
	}

	warnings, err := Validate(cfg)
	if err != nil {
		t.Fatalf("Validate() with a non-manager tool manager must not error: %v", err)
	}
	if len(warnings) != 1 || !strings.Contains(warnings[0], `"nvm"`) {
		t.Errorf("Validate() must warn when manager names a non-manager official tool, got %q", warnings)
	}
}

// TestValidate_WarningsTable pins warning collection as returned data: no
// warnings for valid managers, and a deterministic (sorted by tool ID) order
// when several custom tools declare invalid managers.
func TestValidate_WarningsTable(t *testing.T) {
	tests := []struct {
		name   string
		custom map[string]CustomTool
		want   []string
	}{
		{
			name:   "no custom tools",
			custom: map[string]CustomTool{},
			want:   nil,
		},
		{
			name: "valid and empty managers",
			custom: map[string]CustomTool{
				"a": {Command: "a up", Manager: "brew"},
				"b": {Command: "b up"},
			},
			want: nil,
		},
		{
			name: "multiple invalid managers sorted by tool id",
			custom: map[string]CustomTool{
				"zeta":  {Command: "z up", Manager: "bogus"},
				"alpha": {Command: "a up", Manager: "nope"},
			},
			want: []string{
				`custom tool "alpha": unknown manager "nope" ignored; tool proceeds standalone`,
				`custom tool "zeta": unknown manager "bogus" ignored; tool proceeds standalone`,
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := DefaultConfig()
			cfg.Custom = tt.custom
			got, err := Validate(cfg)
			if err != nil {
				t.Fatalf("Validate() error = %v", err)
			}
			if !slices.Equal(got, tt.want) {
				t.Errorf("Validate() warnings = %q, want %q", got, tt.want)
			}
		})
	}
}

// TestLoad_ReturnsWarningsWithoutWritingStderr pins that Load surfaces
// non-fatal validation warnings to its caller and never writes to os.Stderr
// itself: the config layer has no terminal side effects.
func TestLoad_ReturnsWarningsWithoutWritingStderr(t *testing.T) {
	cfgDir := testConfigDir(t, t.TempDir())
	content := "version = 1\n\n[custom.mytool]\ncommand = \"mytool --update\"\nmanager = \"bogus\"\n"
	if err := os.WriteFile(filepath.Join(cfgDir, "config.toml"), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}

	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	origStderr := os.Stderr
	os.Stderr = w
	cfg, warnings, loadErr := Load()
	os.Stderr = origStderr
	_ = w.Close()
	var captured bytes.Buffer
	_, _ = captured.ReadFrom(r)
	_ = r.Close()

	if loadErr != nil {
		t.Fatalf("Load() error = %v", loadErr)
	}
	if cfg == nil || cfg.Custom["mytool"].Manager != "bogus" {
		t.Fatalf("Load() must preserve the declared manager, got %+v", cfg)
	}
	want := []string{`custom tool "mytool": unknown manager "bogus" ignored; tool proceeds standalone`}
	if !slices.Equal(warnings, want) {
		t.Errorf("Load() warnings = %q, want %q", warnings, want)
	}
	if captured.Len() != 0 {
		t.Errorf("Load() must not write to os.Stderr, got %q", captured.String())
	}
}

// TestValidate_ManagerRoundTrip pins that Save/Decode preserve the manager key
// for a valid manager so the CLI can thread it through buildAdapterList.
func TestValidate_ManagerRoundTrip(t *testing.T) {
	cfg := DefaultConfig()
	ApplyDefaults(cfg)
	cfg.Custom["mytool"] = CustomTool{
		Command: "mytool --update",
		Manager: "brew",
	}
	if _, err := Validate(cfg); err != nil {
		t.Fatalf("Validate() error: %v", err)
	}
	if cfg.Custom["mytool"].Manager != "brew" {
		t.Errorf("Manager round-trip = %q, want %q", cfg.Custom["mytool"].Manager, "brew")
	}
}

// TestValidate_SavePreservesUnknownManagerRoundTrip pins that validating and
// saving a config does not strip forward-compatible unknown manager values.
func TestValidate_SavePreservesUnknownManagerRoundTrip(t *testing.T) {
	tmpDir := t.TempDir()
	testConfigDir(t, tmpDir)

	cfg := DefaultConfig()
	ApplyDefaults(cfg)
	cfg.Custom["mytool"] = CustomTool{
		Command: "mytool --update",
		Manager: "future-pm",
	}

	if _, err := Validate(cfg); err != nil {
		t.Fatalf("Validate() error: %v", err)
	}

	if err := Save(cfg); err != nil {
		t.Fatalf("Save() error: %v", err)
	}

	loaded, _, err := Load()
	if err != nil {
		t.Fatalf("Load() error: %v", err)
	}
	if loaded.Custom["mytool"].Manager != "future-pm" {
		t.Errorf("Save/Load must preserve declared manager (CQS), got %q", loaded.Custom["mytool"].Manager)
	}
}

// TestSave_NeverWritesManager pins the init-hygiene contract (spec Config
// Format): the `manager` key is an optional, user-declared field that `upp
// init` MUST NOT write. A config whose custom tool declares no manager must
// never serialize the key, so a freshly generated init config carries no
// `manager` line.
func TestSave_NeverWritesManager(t *testing.T) {
	tmpDir := t.TempDir()
	testConfigDir(t, tmpDir)

	cfg := DefaultConfig()
	ApplyDefaults(cfg)
	cfg.Custom["mytool"] = CustomTool{Command: "mytool --update", Trusted: true}

	if err := Save(cfg); err != nil {
		t.Fatalf("Save() error: %v", err)
	}
	path, err := ConfigPath()
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "manager") {
		t.Errorf("Save must never write the optional manager key, got:\n%s", data)
	}
}

func TestSave_AtomicPersistence(t *testing.T) {
	tmpDir := t.TempDir()
	testConfigDir(t, tmpDir)

	cfg := DefaultConfig()
	ApplyDefaults(cfg)
	cfg.Custom["initial"] = CustomTool{Command: "echo 1"}

	if err := Save(cfg); err != nil {
		t.Fatalf("Save() initial error: %v", err)
	}

	path, err := ConfigPath()
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Dir(path)

	// Check no leftover tmp files
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "config-") && strings.HasSuffix(e.Name(), ".tmp") {
			t.Errorf("temporary config file leaked: %s", e.Name())
		}
	}

	// Update config and verify file exists with updated content
	cfg.Custom["second"] = CustomTool{Command: "echo 2"}
	if err := Save(cfg); err != nil {
		t.Fatalf("Save() updated error: %v", err)
	}

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "second") {
		t.Errorf("saved content missing updated entry, got:\n%s", data)
	}

	// Ensure still no leftover tmp files
	entries, err = os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "config-") && strings.HasSuffix(e.Name(), ".tmp") {
			t.Errorf("temporary config file leaked: %s", e.Name())
		}
	}
}

func TestLoadCustomTool_PackageField(t *testing.T) {
	tmpDir := t.TempDir()
	cfgDir := testConfigDir(t, tmpDir)

	tomlContent := `version = 1

[custom.rg]
command = "rg --version"
manager = "brew"
package = "ripgrep"
`
	if err := os.WriteFile(filepath.Join(cfgDir, "config.toml"), []byte(tomlContent), 0o644); err != nil {
		t.Fatal(err)
	}

	cfg, _, err := Load()
	if err != nil {
		t.Fatalf("Load() error: %v", err)
	}
	if cfg.Custom["rg"].Package != "ripgrep" {
		t.Errorf("CustomTool.Package = %q, want ripgrep", cfg.Custom["rg"].Package)
	}
}

func TestApplyDefaults_Nil(t *testing.T) {
	// Should not panic on nil config
	ApplyDefaults(nil)
}

func TestConfigPath_Concurrent(t *testing.T) {
	const goroutines = 20
	var wg sync.WaitGroup
	errCh := make(chan error, goroutines)

	for i := 0; i < goroutines; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			p, err := ConfigPath()
			if err != nil {
				errCh <- err
				return
			}
			if p == "" || !strings.HasSuffix(p, "config.toml") {
				errCh <- fmt.Errorf("unexpected config path: %s", p)
				return
			}
		}()
	}

	wg.Wait()
	close(errCh)

	for err := range errCh {
		t.Errorf("concurrent ConfigPath() error: %v", err)
	}
}

func TestValidate_CustomCollidesWithOfficial(t *testing.T) {
	cfg := DefaultConfig()
	ApplyDefaults(cfg)
	cfg.Custom["apt"] = CustomTool{Command: "echo custom"}

	warnings, err := Validate(cfg)
	if err != nil {
		t.Fatalf("Validate() unexpected error for official/custom collision: %v", err)
	}
	want := `custom tool "apt" conflicts with official tool; official tool takes precedence`
	if len(warnings) != 1 || warnings[0] != want {
		t.Errorf("Validate() warnings = %q, want [%q]", warnings, want)
	}
}

func TestValidate_CaseInsensitiveCustomCollisions(t *testing.T) {
	t.Run("uppercase official collision warns", func(t *testing.T) {
		cfg := DefaultConfig()
		ApplyDefaults(cfg)
		cfg.Custom["APT"] = CustomTool{Command: "echo custom"}

		warnings, err := Validate(cfg)
		if err != nil {
			t.Fatalf("Validate() unexpected error: %v", err)
		}
		want := `custom tool "APT" conflicts with official tool; official tool takes precedence`
		if len(warnings) != 1 || warnings[0] != want {
			t.Errorf("Validate() warnings = %q, want [%q]", warnings, want)
		}
	})

	t.Run("case-insensitive duplicate custom IDs error", func(t *testing.T) {
		cfg := DefaultConfig()
		ApplyDefaults(cfg)
		cfg.Custom["MyTool"] = CustomTool{Command: "echo one"}
		cfg.Custom["mytool"] = CustomTool{Command: "echo two"}

		if _, err := Validate(cfg); err == nil {
			t.Fatalf("Validate() expected error for case-insensitive duplicate custom IDs")
		}
	})

	t.Run("case-insensitive duplicate tool IDs error", func(t *testing.T) {
		cfg := DefaultConfig()
		cfg.Tools["apt"] = ToolConfig{Enabled: true}
		cfg.Tools["APT"] = ToolConfig{Enabled: false}

		if _, err := Validate(cfg); err == nil {
			t.Fatalf("Validate() expected error for case-insensitive duplicate tool IDs")
		}
	})

	t.Run("mixed-case custom reference validates", func(t *testing.T) {
		cfg := DefaultConfig()
		cfg.Custom["MyTool"] = CustomTool{Command: "echo ok"}
		cfg.Tools["mytool"] = ToolConfig{Enabled: true}

		if _, err := Validate(cfg); err != nil {
			t.Fatalf("Validate() unexpected error for mixed-case custom reference: %v", err)
		}
	})
}

func TestLoad_NormalizesKeysToLowercase(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("APPDATA", filepath.Join(home, "AppData", "Roaming"))
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))

	cfgPath, err := ConfigPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(cfgPath), 0o755); err != nil {
		t.Fatal(err)
	}
	content := "version = 1\n\n[tools.APT]\nenabled = false\n\n[custom.MyTool]\ncommand = \"echo ok\"\n"
	if err := os.WriteFile(cfgPath, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}

	cfg, _, err := Load()
	if err != nil {
		t.Fatalf("Load() unexpected error: %v", err)
	}
	if tc, ok := cfg.Tools["apt"]; !ok || tc.Enabled {
		t.Errorf("cfg.Tools[apt] = (%+v, %v), want Enabled=false", tc, ok)
	}
	if _, ok := cfg.Tools["APT"]; ok {
		t.Errorf("expected uppercase APT key to be normalized to apt")
	}
	if _, ok := cfg.Custom["mytool"]; !ok {
		t.Errorf("expected MyTool key to be normalized to mytool")
	}
}

func TestCacheDir_RejectsRelativeEnv(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CACHE_HOME", ".")

	dir, err := CacheDir()
	if err != nil {
		t.Fatalf("CacheDir() error = %v", err)
	}
	if !filepath.IsAbs(dir) {
		t.Fatalf("CacheDir() = %q, want absolute path", dir)
	}
	if filepath.Base(filepath.Clean(dir)) != "upp" {
		t.Fatalf("CacheDir() = %q, want basename upp", dir)
	}
}
