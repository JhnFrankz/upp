package official

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"sync"

	"github.com/JhnFrankz/upp/internal/adapters"
	"github.com/JhnFrankz/upp/internal/security"
)

// wingetExitNoApplicableUpdate is WinGet's UPDATE_NOT_APPLICABLE exit code
// (0x8A15002B / -1978335189), returned when a package is already up to date
// or no newer compatible version applies.
const wingetExitNoApplicableUpdate uint32 = 0x8A15002B

func isWingetNoUpdateErr(err error) bool {
	var exitErr *exec.ExitError
	return errors.As(err, &exitErr) && uint32(exitErr.ExitCode()) == wingetExitNoApplicableUpdate
}

// WingetAdapter manages Windows Package Manager packages.
type WingetAdapter struct{}

var wingetUpgradeQuery coalescedQuery

// wingetReadOnlyArgs appends the mandatory non-interactive source-agreement
// flags to read-only winget queries so fresh/CI Windows hosts never hang or
// fail with APPINSTALLER_CLI_ERROR_SOURCE_AGREEMENTS_NOT_ACCEPTED (0x8A150042).
func wingetReadOnlyArgs(args ...string) []string {
	out := make([]string, 0, len(args)+2)
	out = append(out, args...)
	return append(out, "--accept-source-agreements", "--disable-interactivity")
}

// wingetUpgradeArgs appends the mandatory non-interactive source and package
// agreement flags to mutating winget upgrade commands.
func wingetUpgradeArgs(args ...string) []string {
	out := make([]string, 0, len(args)+3)
	out = append(out, args...)
	return append(out, "--accept-source-agreements", "--accept-package-agreements", "--disable-interactivity")
}

func wingetUpgradeOutput(ctx context.Context) (string, error) {
	return wingetUpgradeQuery.run(ctx, func(c context.Context) (string, error) {
		return commandOutputErr(c, "winget", wingetReadOnlyArgs("upgrade")...)
	})
}

// wingetSelfUpdateCmd is winget's real self-update command — declared by
// Info() and executed by Update() (design D2 single source of truth).
const wingetSelfUpdateCmd = "winget upgrade --id Microsoft.AppInstaller --exact --accept-source-agreements --accept-package-agreements --disable-interactivity"

// wingetPackageUpdateTemplate is winget's per-package update command
// template; the PackagePlaceholder is rendered per owned package by
// UpdatePackage().
const wingetPackageUpdateTemplate = "winget upgrade --id <pkg> --exact --accept-source-agreements --accept-package-agreements --disable-interactivity"

func (a *WingetAdapter) Name() string { return "winget" }

func (a *WingetAdapter) Detect() bool {
	return lookPath("winget")
}

func (a *WingetAdapter) Check(ctx context.Context) (adapters.UpdateInfo, error) {
	if !a.Detect() {
		return adapters.UpdateInfo{}, fmt.Errorf("%w: winget is not installed", adapters.ErrNotInstalled)
	}

	// Self-only: report winget's own version from `winget --version`, then
	// scan `winget upgrade` (no args) for winget's own row to report a real
	// self-update availability. The version extraction tolerates a leading v
	// (e.g. "v1.8.2311") through isVersionLike/extractVersionFromString.
	var current string
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		current = extractVersionFromString(commandOutput(ctx, "winget", "--version"))
		if current == "" {
			current = "unknown"
		}
	}()

	out, outErr := wingetUpgradeOutput(ctx)
	wg.Wait()

	if outErr != nil {
		return adapters.UpdateInfo{}, outErr
	}

	latest := current
	found := false
	if out != "" {
		if cur, lat, ok := parseWingetUpgradeOutput(out); ok && lat != "" {
			if cur != "" {
				current = cur
			}
			latest = lat
			found = true
		}
	}

	normCur := strings.TrimPrefix(strings.TrimSpace(current), "v")
	normLat := strings.TrimPrefix(strings.TrimSpace(latest), "v")
	// winget < 1.6 lists no self row (found=false) → availability unavailable
	// gracefully, no error. AlwaysUpdate policy still runs the update when
	// requested, but Check() reports current (no phantom upgrade).
	return adapters.UpdateInfo{
		CurrentVersion:  current,
		LatestVersion:   latest,
		UpdateAvailable: found && current != "unknown" && normCur != normLat,
	}, nil
}

// CheckPackage reports the installed vs available version of an owned package
// (e.g. `gh`, `Docker.DockerDesktop`, `GoLang.Go`) under winget, so an owned tool's
// delegated Check() and the manager-group bulk path know a real update exists
// (design D2). It runs the no-argument `winget upgrade` listing, which is the
// READ-ONLY form that merely lists available upgrades; `winget upgrade <query>`
// is the MUTATING upgrade command and MUST NEVER be used on this path. The
// parser anchors on the supplied package Id in that listing. Like winget.Check,
// a package that lists no row is reported current (fail-closed: no phantom
// update).
func (a *WingetAdapter) CheckPackage(ctx context.Context, pkg string) (adapters.UpdateInfo, error) {
	if !a.Detect() {
		return adapters.UpdateInfo{}, fmt.Errorf("%w: winget is not installed", adapters.ErrNotInstalled)
	}
	if err := validatePackageName(pkg); err != nil {
		return adapters.UpdateInfo{}, err
	}
	stdout, err := wingetUpgradeOutput(ctx)
	if err != nil {
		return adapters.UpdateInfo{}, err
	}
	current, latest, found := parseWingetPackageUpgradeOutput(stdout, pkg)
	return adapters.UpdateInfo{
		CurrentVersion:  current,
		LatestVersion:   latest,
		UpdateAvailable: found && current != latest,
	}, nil
}

func (a *WingetAdapter) installedVersion(ctx context.Context, pkg string) string {
	return parseWingetPackageListOutput(commandOutput(ctx, "winget", wingetReadOnlyArgs("list", "--id", pkg, "--exact")...), pkg)
}

// UpdatePackage runs the per-package update command for an owned tool under
// winget (e.g. `winget upgrade gh`), via winget's executor. This is the
// manager-group bulk path (design D3): it upgrades the owned PACKAGE, NOT
// winget's self-only `winget upgrade winget`. winget is a non-privileged
// manager, so the group update may auto-proceed.
func (a *WingetAdapter) UpdatePackage(ctx context.Context, pkg string) (adapters.Result, error) {
	if !a.Detect() {
		return adapters.Result{Success: false}, fmt.Errorf("%w: winget is not installed", adapters.ErrNotInstalled)
	}
	if err := validatePackageName(pkg); err != nil {
		return adapters.Result{Success: false, Error: err}, err
	}

	before := "unknown"
	if v := a.installedVersion(ctx, pkg); v != "" {
		before = v
	}

	return executeUpdateCmd(ctx, updateExecConfig{
		label:    "winget upgrade",
		before:   before,
		cmd:      "winget",
		args:     wingetUpgradeArgs("upgrade", "--id", pkg, "--exact"),
		onDone:   wingetUpgradeQuery.invalidate,
		allowErr: isWingetNoUpdateErr,
		afterFn:  func() string { return a.installedVersion(ctx, pkg) },
	})
}

func (a *WingetAdapter) Update(ctx context.Context, dryRun bool) (adapters.Result, error) {
	if !a.Detect() {
		return adapters.Result{Success: false}, fmt.Errorf("%w: winget is not installed", adapters.ErrNotInstalled)
	}

	before := commandOutput(ctx, "winget", "--version")
	before = extractVersionFromString(before)
	if before == "" {
		before = "unknown"
	}

	if dryRun {
		return adapters.Result{
			Success: true,
			Before:  before,
			After:   before,
		}, nil
	}

	// Self-only: upgrade Windows Package Manager by canonical manifest ID
	// (`Microsoft.AppInstaller`), never the packages it manages.
	return executeUpdateCmd(ctx, updateExecConfig{
		label:    "winget upgrade",
		before:   before,
		cmd:      "winget",
		args:     wingetUpgradeArgs("upgrade", "--id", "Microsoft.AppInstaller", "--exact"),
		onDone:   wingetUpgradeQuery.invalidate,
		allowErr: isWingetNoUpdateErr,
		afterFn: func() string {
			return extractVersionFromString(commandOutput(ctx, "winget", "--version"))
		},
	})
}

var wingetInfo = adapters.ToolInfo{
	ID:                   "winget",
	Name:                 "Windows Package Manager",
	Platforms:            platformsWindows,
	Trust:                security.TrustOfficial,
	UpdatePolicy:         adapters.PolicyAlwaysUpdate,
	Kind:                 adapters.KindManager,
	SelfUpdateCommand:    wingetSelfUpdateCmd,
	PackageUpdateCommand: wingetPackageUpdateTemplate,
}

func (a *WingetAdapter) Info() adapters.ToolInfo {
	return wingetInfo
}
