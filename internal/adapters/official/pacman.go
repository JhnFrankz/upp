package official

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/JhnFrankz/upp/internal/adapters"
	"github.com/JhnFrankz/upp/internal/security"
)

var (
	_ adapters.Adapter        = (*PacmanAdapter)(nil)
	_ adapters.PackageChecker = (*PacmanAdapter)(nil)
	_ adapters.PackageUpdater = (*PacmanAdapter)(nil)
)

// PacmanAdapter manages Arch Linux packages.
type PacmanAdapter struct{}

// pacmanSelfUpdateCmd is pacman's real self-update command — declared by
// Info() and executed by Update() (design D2 single source of truth).
const pacmanSelfUpdateCmd = "sudo pacman -S --noconfirm pacman"

// pacmanPackageUpdateTemplate is pacman's per-package update command
// template; the PackagePlaceholder is rendered per owned package by
// UpdatePackage().
const pacmanPackageUpdateTemplate = "sudo pacman -S --noconfirm <pkg>"

func (a *PacmanAdapter) Name() string { return "pacman" }

func (a *PacmanAdapter) Detect() bool {
	return lookPath("pacman")
}

var (
	pacmanPrivileges = []string{"sudo"}
	pacmanInfo       = adapters.ToolInfo{
		ID:                   "pacman",
		Name:                 "Pacman Package Manager",
		Platforms:            platformsLinux,
		Trust:                security.TrustOfficial,
		UpdatePolicy:         adapters.PolicyGated,
		Kind:                 adapters.KindManager,
		Privileges:           pacmanPrivileges,
		SelfUpdateCommand:    pacmanSelfUpdateCmd,
		PackageUpdateCommand: pacmanPackageUpdateTemplate,
	}
)

func (a *PacmanAdapter) Info() adapters.ToolInfo {
	return pacmanInfo
}

// Check queries for updates to pacman itself.
func (a *PacmanAdapter) Check(ctx context.Context) (adapters.UpdateInfo, error) {
	return a.CheckPackage(ctx, "pacman")
}

// Update updates pacman itself.
func (a *PacmanAdapter) Update(ctx context.Context, dryRun bool) (adapters.Result, error) {
	if !a.Detect() {
		return adapters.Result{Success: false}, fmt.Errorf("%w: pacman is not installed", adapters.ErrNotInstalled)
	}

	before, _ := a.CurrentVersion(ctx)
	if dryRun {
		return adapters.Result{
			Success: true,
			Before:  before,
			After:   before,
		}, nil
	}

	return executeUpdateCmd(ctx, updateExecConfig{
		label:      "pacman update",
		before:     before,
		privileges: []string{"sudo"},
		cmd:        "sudo",
		args:       []string{"pacman", "-S", "--noconfirm", "pacman"},
		afterFn: func() string {
			after, _ := a.CurrentVersion(ctx)
			if after == "unknown" {
				return ""
			}
			return after
		},
	})
}

// parsePacmanQOutput extracts the package version from `pacman -Q <pkg>` output.
func parsePacmanQOutput(out string) string {
	trimmed := strings.TrimSpace(out)
	if trimmed == "" {
		return "unknown"
	}
	idx := strings.IndexAny(trimmed, " \t\n\r")
	if idx == -1 {
		return trimmed
	}
	rest := strings.TrimSpace(trimmed[idx:])
	if rest == "" {
		return trimmed[:idx]
	}
	end := strings.IndexAny(rest, " \t\n\r")
	if end == -1 {
		return rest
	}
	return rest[:end]
}

// parsePacmanSiOutput extracts the candidate version from `pacman -Si <pkg>` output.
func parsePacmanSiOutput(out string) string {
	for len(out) > 0 {
		var line string
		line, out, _ = strings.Cut(out, "\n")
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "Version") {
			before, after, found := strings.Cut(trimmed, ":")
			if found && strings.TrimRight(before, " \t") == "Version" {
				val := strings.TrimSpace(after)
				if val != "" {
					return val
				}
			}
		}
	}
	return "unknown"
}

// CheckPackage reports the installed vs candidate version of a package under pacman.
func (a *PacmanAdapter) CheckPackage(ctx context.Context, pkg string) (adapters.UpdateInfo, error) {
	if !a.Detect() {
		return adapters.UpdateInfo{}, fmt.Errorf("%w: pacman is not installed", adapters.ErrNotInstalled)
	}
	if err := validatePackageName(pkg); err != nil {
		return adapters.UpdateInfo{}, err
	}

	qOut, _ := commandOutputErrForEnv(ctx, cLocaleEnv, "pacman", "pacman", "-Q", pkg)
	current := parsePacmanQOutput(qOut)

	siOut, err := commandOutputErrForEnv(ctx, cLocaleEnv, "pacman", "pacman", "-Si", pkg)
	if err != nil {
		return adapters.UpdateInfo{}, err
	}
	latest := parsePacmanSiOutput(siOut)
	if current == "unknown" && latest == "unknown" {
		return adapters.UpdateInfo{}, nil
	}

	updateAvailable := false
	if current != "unknown" && latest != "unknown" {
		var cmpErr error
		updateAvailable, cmpErr = a.compareVersions(ctx, current, latest)
		if cmpErr != nil {
			return adapters.UpdateInfo{}, cmpErr
		}
	}

	return adapters.UpdateInfo{
		CurrentVersion:  current,
		LatestVersion:   latest,
		UpdateAvailable: updateAvailable,
	}, nil
}

// compareVersions compares current and latest versions using vercmp if available,
// propagating execution errors and falling back to string inequality only when
// vercmp is not installed.
func (a *PacmanAdapter) compareVersions(ctx context.Context, current, latest string) (bool, error) {
	if current == latest {
		return false, nil
	}
	if lookPath("vercmp") {
		out, err := commandOutputErr(ctx, "vercmp", latest, current)
		if err != nil {
			return false, err
		}
		if n, err := strconv.Atoi(strings.TrimSpace(out)); err == nil {
			return n > 0, nil
		}
		return false, fmt.Errorf("unexpected vercmp output %q", out)
	}
	return current != latest, nil
}

// CurrentVersion returns the currently installed pacman version.
func (a *PacmanAdapter) CurrentVersion(ctx context.Context) (string, error) {
	out := commandOutput(ctx, "pacman", "-Q", "pacman")
	v := parsePacmanQOutput(out)
	return v, nil
}

// UpdatePackage updates a single package using pacman.
func (a *PacmanAdapter) UpdatePackage(ctx context.Context, pkg string) (adapters.Result, error) {
	if !a.Detect() {
		return adapters.Result{Success: false}, fmt.Errorf("%w: pacman is not installed", adapters.ErrNotInstalled)
	}
	if err := validatePackageName(pkg); err != nil {
		return adapters.Result{Success: false, Error: err}, err
	}

	before := a.installedVersion(ctx, pkg)
	return executeUpdateCmd(ctx, updateExecConfig{
		label:      "pacman update",
		before:     before,
		privileges: []string{"sudo"},
		cmd:        "sudo",
		args:       []string{"pacman", "-S", "--noconfirm", pkg},
		afterFn: func() string {
			if v := a.installedVersion(ctx, pkg); v != "unknown" {
				return v
			}
			return ""
		},
	})
}

func (a *PacmanAdapter) installedVersion(ctx context.Context, pkg string) string {
	return parsePacmanQOutput(commandOutput(ctx, "pacman", "-Q", pkg))
}
