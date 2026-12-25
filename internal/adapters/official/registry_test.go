package official

import (
	"testing"

	"github.com/JhnFrankz/upp/internal/adapters"
	"github.com/JhnFrankz/upp/internal/catalog"
	"github.com/JhnFrankz/upp/internal/platform"
	"github.com/JhnFrankz/upp/internal/security"
)

var allAdapters = []adapters.Adapter{
	aptAdapter, brewAdapter, pacmanAdapter, wingetAdapter, scoopAdapter,
	nvmAdapter, npmAdapter, pnpmAdapter, bunAdapter, uvAdapter,
	ghAdapter, dockerAdapter, goAdapter, openCodeAdapter,
}

func TestAllAdaptersCount(t *testing.T) {
	all := allAdapters
	if len(all) != 14 {
		t.Errorf("allAdapters returned %d adapters, want 14", len(all))
	}
}

func TestAllAdaptersImplementInterface(t *testing.T) {
	all := allAdapters
	for _, a := range all {
		// allAdapters already returns []adapters.Adapter, so interface
		// conformance is enforced by the compiler at the return sites.

		// Name must be non-empty.
		if a.Name() == "" {
			t.Errorf("adapter %T has empty Name()", a)
		}

		// Info must return valid metadata.
		info := a.Info()
		if info.ID == "" {
			t.Errorf("adapter %T has empty Info().ID", a)
		}
		if info.Name == "" {
			t.Errorf("adapter %T has empty Info().Name", a)
		}
		if len(info.Platforms) == 0 {
			t.Errorf("adapter %T has empty Info().Platforms", a)
		}
		if info.Trust != security.TrustOfficial {
			t.Errorf("adapter %T has trust level %d, want TrustOfficial", a, info.Trust)
		}
	}
}

func TestAllAdaptersUniqueNames(t *testing.T) {
	all := allAdapters
	seen := make(map[string]bool)
	for _, a := range all {
		name := a.Name()
		if seen[name] {
			t.Errorf("duplicate adapter name: %s", name)
		}
		seen[name] = true
	}
}

func TestAdaptersForPlatformLinux(t *testing.T) {
	result := AdaptersForPlatform(platform.OSLinux)

	ids := make(map[string]bool)
	for _, a := range result {
		ids[a.Name()] = true
	}

	// Linux should include: apt, brew, pacman, nvm, npm, pnpm, bun, gh, docker, go, opencode, uv
	expectedPresent := []string{"apt", "brew", "pacman", "nvm", "npm", "pnpm", "bun", "gh", "docker", "go", "opencode", "uv"}
	for _, id := range expectedPresent {
		if !ids[id] {
			t.Errorf("AdaptersForPlatform(linux) missing adapter: %s", id)
		}
	}

	// Linux should NOT include: winget, scoop
	expectedAbsent := []string{"winget", "scoop"}
	for _, id := range expectedAbsent {
		if ids[id] {
			t.Errorf("AdaptersForPlatform(linux) should not contain: %s", id)
		}
	}
}

func TestAdaptersForPlatformMacOS(t *testing.T) {
	result := AdaptersForPlatform(platform.OSMacOS)

	ids := make(map[string]bool)
	for _, a := range result {
		ids[a.Name()] = true
	}

	// macOS should include: brew, nvm, npm, pnpm, bun, gh, docker, go, opencode, uv
	if !ids["brew"] {
		t.Error("AdaptersForPlatform(macos) missing brew")
	}
	if !ids["nvm"] {
		t.Error("AdaptersForPlatform(macos) missing nvm")
	}
	if !ids["gh"] {
		t.Error("AdaptersForPlatform(macos) missing gh")
	}
	if !ids["uv"] {
		t.Error("AdaptersForPlatform(macos) missing uv")
	}

	// macOS should NOT include: apt, winget, scoop
	if ids["apt"] {
		t.Error("AdaptersForPlatform(macos) should not contain apt")
	}
	if ids["winget"] {
		t.Error("AdaptersForPlatform(macos) should not contain winget")
	}
	if ids["scoop"] {
		t.Error("AdaptersForPlatform(macos) should not contain scoop")
	}
}

func TestAdaptersForPlatformWindows(t *testing.T) {
	result := AdaptersForPlatform(platform.OSWindows)

	ids := make(map[string]bool)
	for _, a := range result {
		ids[a.Name()] = true
	}

	// Windows should include: winget, scoop, npm, pnpm, bun, gh, docker, go, opencode, uv
	if !ids["winget"] {
		t.Error("AdaptersForPlatform(windows) missing winget")
	}
	if !ids["scoop"] {
		t.Error("AdaptersForPlatform(windows) missing scoop")
	}
	if !ids["uv"] {
		t.Error("AdaptersForPlatform(windows) missing uv")
	}

	// Windows should NOT include: apt, brew, nvm
	if ids["apt"] {
		t.Error("AdaptersForPlatform(windows) should not contain apt")
	}
	if ids["brew"] {
		t.Error("AdaptersForPlatform(windows) should not contain brew")
	}
	if ids["nvm"] {
		t.Error("AdaptersForPlatform(windows) should not contain nvm")
	}
}

// TestResolveOwner is the golden per-platform ownership table (spec Tool
// Ownership Declaration): gh/docker resolve to apt on Linux, brew on macOS,
// winget on Windows; go resolves to brew on macOS and winget on Windows but
// has NO owner on Linux (standalone — manual binary replace); a manager
// adapter with no owner on a platform resolves to nil.
func TestResolveOwner(t *testing.T) {
	setExecFakes(t, execFakes{lookPath: map[string]bool{"apt": true}})
	tests := []struct {
		name    string
		tool    string
		os      string
		wantID  string
		wantNil bool
	}{
		{"gh-linux", "gh", "linux", "apt", false},
		{"gh-macos", "gh", "macos", "brew", false},
		{"gh-windows", "gh", "windows", "winget", false},
		{"docker-linux", "docker", "linux", "apt", false},
		{"docker-macos", "docker", "macos", "brew", false},
		{"docker-windows", "docker", "windows", "winget", false},
		{"go-macos", "go", "macos", "brew", false},
		{"go-windows", "go", "windows", "winget", false},
		{"go-linux-standalone", "go", "linux", "", true},
		{"npm-standalone", "npm", "linux", "", true},
		{"uv-linux-standalone", "uv", "linux", "", true},
		{"uv-macos-standalone", "uv", "macos", "", true},
		{"uv-windows-standalone", "uv", "windows", "", true},
		{"brew-manager-no-owner", "brew", "macos", "", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			goos := tt.os
			if goos == "macos" {
				goos = "darwin"
			}
			setExecFakes(t, execFakes{
				goos:         goos,
				goBinaryPath: "/usr/local/go/bin/go",
				lookPath:     map[string]bool{"apt": true, "brew": true, "winget": true},
			})
			owner := ResolveOwner(tt.tool, tt.os)
			if tt.wantNil {
				if owner != nil {
					t.Errorf("ResolveOwner(%q, %q) = %v, want nil", tt.tool, tt.os, owner)
				}
				return
			}
			if owner == nil {
				t.Fatalf("ResolveOwner(%q, %q) = nil, want %q", tt.tool, tt.os, tt.wantID)
			}
			if owner.Name() != tt.wantID {
				t.Errorf("ResolveOwner(%q, %q).Name() = %q, want %q", tt.tool, tt.os, owner.Name(), tt.wantID)
			}
		})
	}
}

// TestRuntimeGOOSToPlatform pins the WU1-documented gotcha translation:
// ResolveOwner is keyed by PLATFORM constants (linux/macos/windows), not
// runtime.GOOS (which returns "darwin" on macOS). A delegated Update() that
// calls ResolveOwner(id, plat) must translate darwin->macos, so macOS
// owner resolution succeeds on every host without needing to run on a Mac.
func TestRuntimeGOOSToPlatform(t *testing.T) {
	tests := []struct {
		goos string
		want string
	}{
		{"linux", platform.OSLinux},
		{"darwin", platform.OSMacOS},
		{"windows", platform.OSWindows},
	}
	for _, tt := range tests {
		t.Run(tt.goos, func(t *testing.T) {
			got, err := platform.NormalizeOS(tt.goos)
			if err != nil {
				t.Fatalf("platform.NormalizeOS(%q) unexpected error: %v", tt.goos, err)
			}
			if got != tt.want {
				t.Errorf("platform.NormalizeOS(%q) = %q, want %q", tt.goos, got, tt.want)
			}
		})
	}
}

// TestResolveOwnerViaRuntimeGOOSToPlatform proves the exact delegation
// resolution chain the gh/docker/go Update() methods use: translate
// runtime.GOOS to the platform key, then ResolveOwner. This closes the loop on
// the GOTCHA on any host — the darwin branch cannot run natively here, but the
// translation+resolution chain is fully exercised by supplying the translated
// key directly (the same value a real darwin runtime.GOOS would produce after
// platform.NormalizeOS).
func TestResolveOwnerViaRuntimeGOOSToPlatform(t *testing.T) {
	tests := []struct {
		name   string
		tool   string
		goos   string
		wantID string
	}{
		{"gh-darwin", "gh", "darwin", "brew"},
		{"docker-darwin", "docker", "darwin", "brew"},
		{"go-darwin", "go", "darwin", "brew"},
		{"go-linux", "go", "linux", ""}, // standalone, no owner
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setExecFakes(t, execFakes{
				goos:         tt.goos,
				goBinaryPath: "/usr/local/go/bin/go",
				lookPath:     map[string]bool{"brew": tt.goos == "darwin"},
			})
			key, _ := platform.NormalizeOS(tt.goos)
			owner := ResolveOwner(tt.tool, key)
			if tt.wantID == "" {
				if owner != nil {
					t.Errorf("ResolveOwner(%q, %q) = %v, want nil (standalone)", tt.tool, key, owner)
				}
				return
			}
			if owner == nil {
				t.Fatalf("ResolveOwner(%q, %q) = nil, want %q", tt.tool, key, tt.wantID)
			}
			if owner.Name() != tt.wantID {
				t.Errorf("ResolveOwner(%q, %q).Name() = %q, want %q", tt.tool, key, owner.Name(), tt.wantID)
			}
		})
	}
}

// TestKindManagerConsistency pins that every KindManager adapter is the
// documented owner set (apt, brew, pacman, winget, scoop) and every other adapter is
// KindTool, so the manager/tool dichotomy cannot silently drift.
func TestKindManagerConsistency(t *testing.T) {
	managers := map[string]bool{"apt": true, "brew": true, "pacman": true, "winget": true, "scoop": true}
	for _, a := range allAdapters {
		id := a.Name()
		info := a.Info()
		if managers[id] {
			if info.Kind != adapters.KindManager {
				t.Errorf("adapter %q should be KindManager, got %d", id, info.Kind)
			}
		} else {
			if info.Kind != adapters.KindTool {
				t.Errorf("adapter %q should be KindTool, got %d", id, info.Kind)
			}
		}
	}
}

// TestManagerOwnedToolCardinality verifies a manager reports the tools it owns
// on each platform by scanning owner declarations (spec Manager Owned-Tool
// Cardinality), not a hardcoded per-platform set.
func TestManagerOwnedToolCardinality(t *testing.T) {
	setExecFakes(t, execFakes{
		goos:         "linux",
		goBinaryPath: "/usr/local/go/bin/go",
		lookPath:     map[string]bool{"apt": true, "brew": true, "winget": true},
	})
	tests := []struct {
		name      string
		manager   string
		os        string
		wantOwned []string
	}{
		{"apt-linux", "apt", "linux", []string{"gh", "docker"}},
		{"brew-macos", "brew", "macos", []string{"gh", "docker", "go"}},
		{"winget-windows", "winget", "windows", []string{"gh", "docker", "go"}},
		{"pacman-linux", "pacman", "linux", []string{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var owned []string
			for _, a := range allAdapters {
				info := a.Info()
				if info.Kind != adapters.KindTool {
					continue
				}
				if info.Manager[tt.os] == tt.manager {
					owned = append(owned, a.Name())
				}
			}
			if len(owned) != len(tt.wantOwned) {
				t.Errorf("manager %q owns %v on %q, want %v", tt.manager, owned, tt.os, tt.wantOwned)
			}
			for _, want := range tt.wantOwned {
				found := false
				for _, got := range owned {
					if got == want {
						found = true
						break
					}
				}
				if !found {
					t.Errorf("manager %q should own %q on %q (owns %v)", tt.manager, want, tt.os, owned)
				}
			}
		})
	}

	t.Run("pacman-linux-when-apt-absent", func(t *testing.T) {
		setExecFakes(t, execFakes{goos: "linux", lookPath: map[string]bool{"apt": false, "pacman": true}})
		var owned []string
		for _, a := range allAdapters {
			info := a.Info()
			if info.Kind != adapters.KindTool {
				continue
			}
			if info.Manager["linux"] == "pacman" {
				owned = append(owned, a.Name())
			}
		}
		wantOwned := []string{"gh", "docker"}
		if len(owned) != len(wantOwned) {
			t.Errorf("pacman owns %v on linux when apt absent, want %v", owned, wantOwned)
		}
	})
}

func TestAdapterByName(t *testing.T) {
	tests := []struct {
		name    string
		wantNil bool
	}{
		{"apt", false},
		{"brew", false},
		{"pacman", false},
		{"winget", false},
		{"scoop", false},
		{"nvm", false},
		{"npm", false},
		{"pnpm", false},
		{"bun", false},
		{"gh", false},
		{"docker", false},
		{"go", false},
		{"opencode", false},
		{"uv", false},
		{"nonexistent", true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a := AdapterByName(tt.name)
			if tt.wantNil {
				if a != nil {
					t.Errorf("AdapterByName(%q) = %v, want nil", tt.name, a)
				}
			} else {
				if a == nil {
					t.Errorf("AdapterByName(%q) = nil, want non-nil", tt.name)
				} else if a.Name() != tt.name {
					t.Errorf("AdapterByName(%q).Name() = %q", tt.name, a.Name())
				}
			}
		})
	}
}

func TestAdapterSingletons(t *testing.T) {
	tools := []string{"apt", "brew", "bun", "docker", "gh", "go", "npm", "nvm", "opencode", "pacman", "pnpm", "scoop", "uv", "winget"}
	for _, tool := range tools {
		t.Run(tool, func(t *testing.T) {
			a1 := AdapterByName(tool)
			a2 := AdapterByName(tool)
			if a1 == nil || a2 == nil {
				t.Fatalf("AdapterByName(%q) returned nil", tool)
			}
			if a1 != a2 {
				t.Errorf("AdapterByName(%q) returned different instances (%p != %p), expected singleton", tool, a1, a2)
			}
		})
	}
}

func TestAdaptersForCurrentPlatform(t *testing.T) {
	p, err := platform.Detect()
	if err != nil {
		t.Skipf("unsupported platform: %v", err)
	}
	result := AdaptersForCurrentPlatform()

	if len(result) == 0 {
		t.Errorf("AdaptersForCurrentPlatform() returned empty for OS %q", p.OS)
	}

	// Verify all returned adapters claim to support the current platform.
	for _, a := range result {
		info := a.Info()
		found := false
		for _, plat := range info.Platforms {
			if plat == p.OS {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("adapter %s does not claim platform %q but was returned", a.Name(), p.OS)
		}
	}
}

func TestToolNamesForPlatform(t *testing.T) {
	platforms := []string{platform.OSLinux, platform.OSMacOS, platform.OSWindows}
	for _, p := range platforms {
		t.Run(p, func(t *testing.T) {
			names := catalog.ToolNamesForPlatform(p)
			adapters := AdaptersForPlatform(p)
			if len(names) != len(adapters) {
				t.Fatalf("ToolNamesForPlatform(%q) returned %d tools, want %d", p, len(names), len(adapters))
			}
			for i, a := range adapters {
				if names[i] != a.Name() {
					t.Errorf("ToolNamesForPlatform(%q)[%d] = %q, want %q", p, i, names[i], a.Name())
				}
			}
		})
	}

	t.Run("unknown platform", func(t *testing.T) {
		if got := catalog.ToolNamesForPlatform("freebsd"); got != nil {
			t.Errorf("ToolNamesForPlatform(freebsd) = %v, want nil", got)
		}
	})
}
