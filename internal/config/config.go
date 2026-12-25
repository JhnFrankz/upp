// Package config manages the TOML configuration file for upp.
package config

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"github.com/BurntSushi/toml"
	"github.com/JhnFrankz/upp/internal/catalog"
	"github.com/JhnFrankz/upp/internal/platform"
)

// Test seam for platform detection.
var detectPlatformFn = platform.Detect

// ConfigVersion is the current config schema version.
const ConfigVersion = 1

// Config is the root configuration structure.
type Config struct {
	Version  int                   `toml:"version"`
	Settings Settings              `toml:"settings"`
	Tools    map[string]ToolConfig `toml:"tools"`
	Custom   map[string]CustomTool `toml:"custom"`
}

// Settings holds global preferences. Intentionally empty since the
// unified-update-flow removals: `check_self_update` (the opt-in hint
// toggle) was deleted with the hint feature. Existing configs carrying
// the key are tolerated as an unknown settings key by BurntSushi's
// non-strict decode and are never written back by Save (spec
// config-system forward compatibility).
type Settings struct{}

// ToolConfig holds per-tool configuration.
type ToolConfig struct {
	Enabled   bool     `toml:"enabled"`
	Platforms []string `toml:"platforms,omitempty"`
	Defaulted bool     `toml:"-"`
}

// CustomTool holds a user-defined tool configuration.
type CustomTool struct {
	Command  string `toml:"command"`
	CheckCmd string `toml:"check_cmd,omitempty"`
	Trusted  bool   `toml:"trusted"`
	// Manager is an optional owning manager ID (apt, brew, pacman, winget, scoop).
	// When declared and resolvable on the current platform, the custom tool
	// groups and updates under that manager (spec Config Format / design
	// Config). It is NOT written by `upp init` — an optional, user-declared
	// field. An unknown or non-manager value is ignored with a warning
	// (forward-compatible), leaving the tool standalone.
	Manager string `toml:"manager,omitempty"`
	Package string `toml:"package,omitempty"`
}

// DefaultConfig returns a Config with sensible defaults.
func DefaultConfig() *Config {
	return &Config{
		Version:  ConfigVersion,
		Settings: Settings{},
		Tools:    make(map[string]ToolConfig),
		Custom:   make(map[string]CustomTool),
	}
}

// ConfigDir returns the platform-appropriate config directory.
func ConfigDir() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("cannot determine home directory: %w", err)
	}

	p, err := detectPlatformFn()
	if err != nil {
		// Fallback to Linux-style path for unsupported platforms
		return filepath.Join(home, ".config", "upp"), nil
	}
	switch p.OS {
	case platform.OSWindows:
		appData := os.Getenv("APPDATA")
		if appData == "" || !filepath.IsAbs(appData) {
			appData = filepath.Join(home, "AppData", "Roaming")
		}
		return filepath.Join(appData, "upp"), nil
	default:
		return filepath.Join(home, ".config", "upp"), nil
	}
}

// CacheDir returns the platform-appropriate cache directory for upp.
// Relative XDG_CACHE_HOME/LOCALAPPDATA values are ignored so callers such as
// `upp uninstall` can never resolve cache paths inside the current directory.
func CacheDir() (string, error) {
	cacheRoot, err := os.UserCacheDir()
	if err != nil || !filepath.IsAbs(cacheRoot) {
		home, herr := os.UserHomeDir()
		if herr != nil {
			return "", fmt.Errorf("cannot determine cache directory: %w", err)
		}
		if p, perr := detectPlatformFn(); perr == nil && p.OS == platform.OSWindows {
			return filepath.Join(home, "AppData", "Local", "upp"), nil
		}
		return filepath.Join(home, ".cache", "upp"), nil
	}
	return filepath.Join(cacheRoot, "upp"), nil
}

var (
	configPathMu     sync.RWMutex
	cachedHome       string
	cachedAppData    string
	cachedConfigPath string
)

// ConfigPath returns the full path to config.toml.
func ConfigPath() (string, error) {
	home := os.Getenv("HOME")
	if home == "" {
		if h, err := os.UserHomeDir(); err == nil {
			home = h
		}
	}
	appData := os.Getenv("APPDATA")

	configPathMu.RLock()
	if cachedConfigPath != "" && cachedHome == home && cachedAppData == appData {
		p := cachedConfigPath
		configPathMu.RUnlock()
		return p, nil
	}
	configPathMu.RUnlock()

	dir, err := ConfigDir()
	if err != nil {
		return "", err
	}
	fullPath := filepath.Join(dir, "config.toml")

	configPathMu.Lock()
	if cachedConfigPath != "" && cachedHome == home && cachedAppData == appData {
		p := cachedConfigPath
		configPathMu.Unlock()
		return p, nil
	}
	cachedHome = home
	cachedAppData = appData
	cachedConfigPath = fullPath
	configPathMu.Unlock()

	return fullPath, nil
}

// Exists reports whether the config file already exists on disk.
// First-run state is determined by explicit file existence (D5), never by
// inspecting applied defaults.
func Exists() bool {
	path, err := ConfigPath()
	if err != nil {
		return false
	}
	_, err = os.Stat(path)
	return err == nil
}

// Load reads and parses the config file. Returns defaults if file doesn't exist.
// Non-fatal validation warnings are returned to the caller for rendering; Load
// never writes to a terminal stream itself.
func Load() (*Config, []string, error) {
	cfg := DefaultConfig()

	path, err := ConfigPath()
	if err != nil {
		return nil, nil, err
	}

	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return cfg, nil, nil // first run: use defaults
	}
	if err != nil {
		return nil, nil, fmt.Errorf("cannot read config: %w", err)
	}

	if err := toml.Unmarshal(data, cfg); err != nil {
		return nil, nil, fmt.Errorf("invalid TOML in %s: %w", path, err)
	}

	if err := normalizeConfigKeys(cfg); err != nil {
		return nil, nil, err
	}

	warnings, err := Validate(cfg)
	if err != nil {
		return nil, nil, err
	}

	// The file exists: merge platform catalog defaults for absent fields (D6).
	// A missing file returns the base config without catalog defaults — first
	// run is determined by explicit file existence (config.Exists()).
	ApplyDefaults(cfg)

	return cfg, warnings, nil
}

// normalizeConfigKeys canonicalizes cfg.Tools and cfg.Custom keys to lowercase
// and rejects colliding sections (e.g. [tools.apt] and [tools.APT]).
func normalizeConfigKeys(cfg *Config) error {
	if cfg == nil {
		return nil
	}
	if len(cfg.Tools) > 0 {
		keys := make([]string, 0, len(cfg.Tools))
		for k := range cfg.Tools {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		normTools := make(map[string]ToolConfig, len(cfg.Tools))
		seen := make(map[string]string, len(cfg.Tools))
		for _, k := range keys {
			lower := strings.ToLower(k)
			if prev, exists := seen[lower]; exists {
				return fmt.Errorf("tool %q conflicts with %q (case-insensitive duplicate ID)", k, prev)
			}
			seen[lower] = k
			normTools[lower] = cfg.Tools[k]
		}
		cfg.Tools = normTools
	}
	if len(cfg.Custom) > 0 {
		keys := make([]string, 0, len(cfg.Custom))
		for k := range cfg.Custom {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		normCustom := make(map[string]CustomTool, len(cfg.Custom))
		seen := make(map[string]string, len(cfg.Custom))
		for _, k := range keys {
			lower := strings.ToLower(k)
			if prev, exists := seen[lower]; exists {
				return fmt.Errorf("custom tool %q conflicts with %q (case-insensitive duplicate ID)", k, prev)
			}
			seen[lower] = k
			normCustom[lower] = cfg.Custom[k]
		}
		cfg.Custom = normCustom
	}
	return nil
}

// Save writes the config to disk atomically, creating directories as needed.
func Save(cfg *Config) error {
	path, err := ConfigPath()
	if err != nil {
		return err
	}

	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("cannot create config directory: %w", err)
	}

	tmpFile, err := os.CreateTemp(dir, "config-*.tmp")
	if err != nil {
		return fmt.Errorf("cannot create temporary config file: %w", err)
	}
	tmpName := tmpFile.Name()
	closed := false
	defer func() {
		if !closed {
			_ = tmpFile.Close()
		}
		_ = os.Remove(tmpName) // safe no-op if already renamed
	}()

	enc := toml.NewEncoder(tmpFile)
	if err := enc.Encode(cfg); err != nil {
		closed = true
		_ = tmpFile.Close()
		return fmt.Errorf("cannot encode config: %w", err)
	}

	if err := tmpFile.Sync(); err != nil {
		closed = true
		_ = tmpFile.Close()
		return fmt.Errorf("cannot sync config file: %w", err)
	}

	closed = true
	if err := tmpFile.Close(); err != nil {
		return fmt.Errorf("cannot close temporary config file: %w", err)
	}

	if err := os.Rename(tmpName, path); err != nil {
		return fmt.Errorf("cannot atomically replace config file: %w", err)
	}

	return nil
}

// Validate checks the config for structural issues.
//
// It returns an error only for fatal structural problems. Non-fatal warnings
// (e.g. an unknown custom-tool manager, which is ignored for forward
// compatibility) are returned as data, sorted by tool ID, so the presentation
// layer decides how to render them. Validate never writes to a terminal stream
// and never mutates cfg (CQS).
func Validate(cfg *Config) ([]string, error) {
	if cfg == nil {
		return nil, fmt.Errorf("config is nil")
	}
	if cfg.Version < 1 {
		return nil, fmt.Errorf("config version must be >= 1, got %d", cfg.Version)
	}

	// Check for case-insensitive duplicate [tools.*] keys without mutating cfg.
	toolIDs := make([]string, 0, len(cfg.Tools))
	for id := range cfg.Tools {
		toolIDs = append(toolIDs, id)
	}
	sort.Strings(toolIDs)
	seenTools := make(map[string]string, len(toolIDs))
	for _, id := range toolIDs {
		lower := strings.ToLower(id)
		if prev, exists := seenTools[lower]; exists {
			return nil, fmt.Errorf("tool %q conflicts with %q (case-insensitive duplicate ID)", id, prev)
		}
		seenTools[lower] = id
	}

	// Build a lowercase lookup for custom tools so mixed-case references validate.
	customByLower := make(map[string]CustomTool, len(cfg.Custom))
	for id, custom := range cfg.Custom {
		lower := strings.ToLower(id)
		if _, exists := customByLower[lower]; !exists {
			customByLower[lower] = custom
		}
	}

	// Validate tools reference official catalog where possible
	for _, id := range toolIDs {
		tool := cfg.Tools[id]
		if tool.Enabled && !catalog.IsOfficial(id) && customByLower[strings.ToLower(id)].Command == "" {
			return nil, fmt.Errorf("tool %q is enabled but not official and has no custom command", id)
		}
	}

	// Validate custom tools have required fields. Iterate in sorted order so
	// both the first fatal error and the warning list are deterministic.
	ids := make([]string, 0, len(cfg.Custom))
	for id := range cfg.Custom {
		ids = append(ids, id)
	}
	sort.Strings(ids)

	var warnings []string
	seenLower := make(map[string]string, len(ids))
	for _, id := range ids {
		if catalog.IsOfficial(id) {
			warnings = append(warnings, fmt.Sprintf("custom tool %q conflicts with official tool; official tool takes precedence", id))
			continue
		}
		lower := strings.ToLower(id)
		if prev, exists := seenLower[lower]; exists {
			return nil, fmt.Errorf("custom tool %q conflicts with %q (case-insensitive duplicate ID)", id, prev)
		}
		seenLower[lower] = id
		custom := cfg.Custom[id]
		if custom.Command == "" {
			return nil, fmt.Errorf("custom tool %q missing required 'command' field", id)
		}

		// A custom tool MAY declare an owning manager (spec Config Format).
		// A non-empty manager value naming something other than a known
		// manager-kind official tool is IGNORED (the tool proceeds standalone)
		// and a warning is returned — forward-compatible. Empty is a valid
		// "no manager" declaration.
		if custom.Manager != "" && !catalog.IsManager(custom.Manager) {
			warnings = append(warnings, fmt.Sprintf("custom tool %q: unknown manager %q ignored; tool proceeds standalone", id, custom.Manager))
		}
	}

	return warnings, nil
}
