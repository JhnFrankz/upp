package official

import (
	"context"
	"fmt"

	"github.com/JhnFrankz/upp/internal/adapters"
	"github.com/JhnFrankz/upp/internal/security"
)

// BrewAdapter manages Homebrew packages on Linux and macOS.
type BrewAdapter struct{}

var brewOutdatedQuery coalescedQuery

var brewEnvOverrides = []string{"HOMEBREW_NO_AUTO_UPDATE=1", "HOMEBREW_NO_ENV_HINTS=1"}

func brewOutdatedOutput(ctx context.Context) (string, error) {
	return brewOutdatedQuery.run(ctx, func(c context.Context) (string, error) {
		return commandOutputErrForEnv(c, brewEnvOverrides, "brew", "brew", "outdated", "--json")
	})
}

func resetBrewOutdatedCache() {
	brewOutdatedQuery.invalidate()
}

// brewSelfUpdateCmd is brew's real self-update command — declared by Info()
// and executed by Update() (design D2 single source of truth).
const brewSelfUpdateCmd = "brew update"

// brewPackageUpdateTemplate is brew's per-package update command template;
// the PackagePlaceholder is rendered per owned package by UpdatePackage().
const brewPackageUpdateTemplate = "brew upgrade <pkg>"

func (a *BrewAdapter) Name() string { return "brew" }

func (a *BrewAdapter) Detect() bool {
	return lookPath("brew")
}

func (a *BrewAdapter) Check(ctx context.Context) (adapters.UpdateInfo, error) {
	if !a.Detect() {
		return adapters.UpdateInfo{}, fmt.Errorf("%w: brew is not installed", adapters.ErrNotInstalled)
	}

	out, err := commandOutputErr(ctx, "brew", "--version")
	if err != nil {
		return adapters.UpdateInfo{}, err
	}
	current := extractVersionFromString(out)

	// brew doesn't have a direct "latest version" command for itself,
	// but outdated packages can be checked.
	latest := current // Assume current is latest for brew itself.

	return adapters.UpdateInfo{
		CurrentVersion:  current,
		LatestVersion:   latest,
		UpdateAvailable: false, // brew self-updates via `brew update`
	}, nil
}

// CheckPackage reports the installed vs latest version of an owned package
// (e.g. `gh`, `docker`, `golang`) under brew, so an owned tool's delegated
// Check() and the manager-group bulk path know a real update exists (design
// D2). It coalesces concurrent callers onto a single `brew outdated --json`
// call and matches the requested package in the JSON output. brew is an
// AlwaysUpdate manager, so this is still the real availability signal: a brew
// formula or cask present in the outdated JSON output has a newer version.
func (a *BrewAdapter) CheckPackage(ctx context.Context, pkg string) (adapters.UpdateInfo, error) {
	if !a.Detect() {
		return adapters.UpdateInfo{}, fmt.Errorf("%w: brew is not installed", adapters.ErrNotInstalled)
	}
	if err := validatePackageName(pkg); err != nil {
		return adapters.UpdateInfo{}, err
	}
	stdout, err := brewOutdatedOutput(ctx)
	if err != nil {
		return adapters.UpdateInfo{}, err
	}
	current, latest, found, parseErr := parseBrewOutdatedPackageJSONErr(stdout, pkg)
	if parseErr != nil {
		return adapters.UpdateInfo{}, fmt.Errorf("brew outdated JSON parse failed: %w", parseErr)
	}
	return adapters.UpdateInfo{
		CurrentVersion:  current,
		LatestVersion:   latest,
		UpdateAvailable: found,
	}, nil
}

func (a *BrewAdapter) installedVersion(ctx context.Context, pkg string) string {
	return parseBrewListVersionsOutput(commandOutput(ctx, "brew", "list", "--versions", pkg), pkg)
}

// UpdatePackage runs the per-package update command for an owned tool under
// brew (e.g. `brew upgrade gh`), via brew's executor. This is the manager-group
// bulk path (design D3): it upgrades the owned FORMULA, NOT brew's self-only
// `brew update`. brew is a non-privileged (no sudo) manager, so the group
// update may auto-proceed (spec security-model "Non-sudo group proceeds").
func (a *BrewAdapter) UpdatePackage(ctx context.Context, pkg string) (adapters.Result, error) {
	if !a.Detect() {
		return adapters.Result{Success: false}, fmt.Errorf("%w: brew is not installed", adapters.ErrNotInstalled)
	}
	if err := validatePackageName(pkg); err != nil {
		return adapters.Result{Success: false, Error: err}, err
	}

	before := "unknown"
	if v := a.installedVersion(ctx, pkg); v != "" {
		before = v
	}

	return executeUpdateCmd(ctx, updateExecConfig{
		label:   "brew upgrade",
		before:  before,
		cmd:     "brew",
		args:    []string{"upgrade", pkg},
		onDone:  brewOutdatedQuery.invalidate,
		afterFn: func() string { return a.installedVersion(ctx, pkg) },
	})
}

func (a *BrewAdapter) Update(ctx context.Context, dryRun bool) (adapters.Result, error) {
	if !a.Detect() {
		return adapters.Result{Success: false}, fmt.Errorf("%w: brew is not installed", adapters.ErrNotInstalled)
	}

	before := commandOutput(ctx, "brew", "--version")
	before = extractVersionFromString(before)

	if dryRun {
		return adapters.Result{
			Success: true,
			Before:  before,
			After:   before,
		}, nil
	}

	// Self-only: `brew update` refreshes Homebrew's git metadata (a mutating
	// operation, so it must never run inside Check) but does NOT bump the
	// versions of the packages brew manages. `brew upgrade brew` is
	// intentionally avoided — it is non-canonical and is a known portable-ruby
	// footgun (Homebrew's ruby shims make it error-prone).
	return executeUpdateCmd(ctx, updateExecConfig{
		label:  "brew update",
		before: before,
		cmd:    "brew",
		args:   []string{"update"},
		onDone: resetBrewOutdatedCache,
		afterFn: func() string {
			return extractVersionFromString(commandOutput(ctx, "brew", "--version"))
		},
	})
}

var brewInfo = adapters.ToolInfo{
	ID:                   "brew",
	Name:                 "Homebrew",
	Platforms:            platformsLinuxMacOS,
	Trust:                security.TrustOfficial,
	UpdatePolicy:         adapters.PolicyAlwaysUpdate,
	Kind:                 adapters.KindManager,
	SelfUpdateCommand:    brewSelfUpdateCmd,
	PackageUpdateCommand: brewPackageUpdateTemplate,
}

func (a *BrewAdapter) Info() adapters.ToolInfo {
	return brewInfo
}
