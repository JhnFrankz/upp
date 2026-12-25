package official

import (
	"context"
	"fmt"
	"strings"

	"github.com/JhnFrankz/upp/internal/adapters"
	"github.com/JhnFrankz/upp/internal/security"
)

// AptAdapter manages APT packages on Linux.
type AptAdapter struct{}

// aptSelfUpdateCmd is apt's real self-update command — declared by Info() and
// executed by Update() (design D2 single source of truth).
const aptSelfUpdateCmd = "sudo apt install -y --only-upgrade apt"

// aptPackageUpdateTemplate is apt's per-package update command template; the
// PackagePlaceholder is rendered per owned package by UpdatePackage().
const aptPackageUpdateTemplate = "sudo apt install -y --only-upgrade <pkg>"

func (a *AptAdapter) Name() string { return "apt" }

func (a *AptAdapter) Detect() bool {
	return lookPath("apt")
}

func (a *AptAdapter) Check(ctx context.Context) (adapters.UpdateInfo, error) {
	if !a.Detect() {
		return adapters.UpdateInfo{}, fmt.Errorf("%w: apt is not installed", adapters.ErrNotInstalled)
	}
	return a.CheckPackage(ctx, "apt")
}

// parseAptPolicyOutput parses the stdout of `apt-cache policy <pkg>`.
func parseAptPolicyOutput(out string) (string, string) {
	var current, latest string
	for len(out) > 0 {
		var line string
		line, out, _ = strings.Cut(out, "\n")
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "Installed:") {
			val := strings.TrimSpace(strings.TrimPrefix(trimmed, "Installed:"))
			if val != "" {
				if idx := strings.IndexAny(val, " \t\r"); idx != -1 {
					val = val[:idx]
				}
				current = val
			}
		} else if strings.HasPrefix(trimmed, "Candidate:") {
			val := strings.TrimSpace(strings.TrimPrefix(trimmed, "Candidate:"))
			if val != "" {
				if idx := strings.IndexAny(val, " \t\r"); idx != -1 {
					val = val[:idx]
				}
				latest = val
			}
		}
		if current != "" && latest != "" {
			break
		}
	}
	if current == "" || current == "(none)" {
		current = "unknown"
	}
	if latest == "" || latest == "(none)" {
		latest = "unknown"
	}
	return current, latest
}

var cLocaleEnv = []string{"LC_ALL=C", "LANGUAGE=C"}

// CheckPackage reports the installed vs candidate version of an owned package
// (e.g. `gh`, `docker-ce`) under apt, so an owned tool's delegated Check() and
// the manager-group bulk path know a real update exists (design D2). It
// queries `apt-cache policy <pkg>` directly via structured execution, not
// through bash or awk.
func (a *AptAdapter) CheckPackage(ctx context.Context, pkg string) (adapters.UpdateInfo, error) {
	if !a.Detect() {
		return adapters.UpdateInfo{}, fmt.Errorf("%w: apt is not installed", adapters.ErrNotInstalled)
	}
	if err := validatePackageName(pkg); err != nil {
		return adapters.UpdateInfo{}, err
	}
	stdout, err := commandOutputErrForEnv(ctx, cLocaleEnv, "apt", "apt-cache", "policy", pkg)
	if err != nil {
		return adapters.UpdateInfo{}, err
	}
	current, latest := parseAptPolicyOutput(stdout)
	if current == "unknown" && latest == "unknown" {
		return adapters.UpdateInfo{}, nil
	}
	updateAvailable := false
	if current != "unknown" && latest != "unknown" && current != latest {
		if lookPath("dpkg") {
			_, cmpErr := commandOutputErr(ctx, "dpkg", "--compare-versions", current, "lt", latest)
			switch {
			case cmpErr == nil:
				updateAvailable = true
			case isExitCode(cmpErr, 1):
				updateAvailable = false
			default:
				return adapters.UpdateInfo{}, cmpErr
			}
		} else {
			updateAvailable = true
		}
	}

	return adapters.UpdateInfo{
		CurrentVersion:  current,
		LatestVersion:   latest,
		UpdateAvailable: updateAvailable,
	}, nil
}

// UpdatePackage runs the per-package update command for an owned tool under
// apt (e.g. `sudo apt install --only-upgrade gh`), via apt's privileged
// (sudo) executor. This is the manager-group bulk path (design D3): it
// upgrades the owned PACKAGE, NOT apt's self-only row. It is the sudo-gated
// mutating counterpart to CheckPackage's read-only availability query.
func (a *AptAdapter) UpdatePackage(ctx context.Context, pkg string) (adapters.Result, error) {
	if !a.Detect() {
		return adapters.Result{Success: false}, fmt.Errorf("%w: apt is not installed", adapters.ErrNotInstalled)
	}
	if err := validatePackageName(pkg); err != nil {
		return adapters.Result{Success: false, Error: err}, err
	}

	before := a.installedVersion(ctx, pkg)
	return executeUpdateCmd(ctx, updateExecConfig{
		label:      "apt upgrade",
		before:     before,
		privileges: []string{"sudo"},
		cmd:        "sudo",
		args:       []string{"apt", "install", "-y", "--only-upgrade", pkg},
		afterFn: func() string {
			if v := a.installedVersion(ctx, pkg); v != "unknown" {
				return v
			}
			return ""
		},
	})
}

func (a *AptAdapter) Update(ctx context.Context, dryRun bool) (adapters.Result, error) {
	if !a.Detect() {
		return adapters.Result{Success: false}, fmt.Errorf("%w: apt is not installed", adapters.ErrNotInstalled)
	}

	before, _ := a.CurrentVersion(ctx)

	if dryRun {
		return adapters.Result{
			Success: true,
			Before:  before,
			After:   before,
		}, nil
	}

	// Self-only: `sudo apt install --only-upgrade apt` upgrades the APT
	// package manager itself, never the packages it manages (a full
	// `apt upgrade` is intentionally avoided). Stays sudo-gated: the row means
	// "apt package stale" (distro-managed, often intentional). Check() stays
	// root-free and reports real Installed vs Candidate availability.
	return executeUpdateCmd(ctx, updateExecConfig{
		label:      "apt upgrade",
		before:     before,
		privileges: []string{"sudo"},
		cmd:        "sudo",
		args:       []string{"apt", "install", "-y", "--only-upgrade", "apt"},
		afterFn: func() string {
			after, _ := a.CurrentVersion(ctx)
			if after == "unknown" {
				return ""
			}
			return after
		},
	})
}

var aptInfo = adapters.ToolInfo{
	ID:                   "apt",
	Name:                 "APT Package Manager",
	Platforms:            platformsLinux,
	Trust:                security.TrustOfficial,
	UpdatePolicy:         adapters.PolicyGated,
	Kind:                 adapters.KindManager,
	SelfUpdateCommand:    aptSelfUpdateCmd,
	PackageUpdateCommand: aptPackageUpdateTemplate,
}

func (a *AptAdapter) Info() adapters.ToolInfo {
	return aptInfo
}

// CurrentVersion returns the currently installed apt version.
func (a *AptAdapter) CurrentVersion(ctx context.Context) (string, error) {
	stdout, err := commandOutputErrForEnv(ctx, cLocaleEnv, "apt", "apt-cache", "policy", "apt")
	if err != nil {
		return "unknown", nil
	}
	current, _ := parseAptPolicyOutput(stdout)
	return current, nil
}

func (a *AptAdapter) installedVersion(ctx context.Context, pkg string) string {
	stdout, err := commandOutputErrForEnv(ctx, cLocaleEnv, "apt", "apt-cache", "policy", pkg)
	if err != nil {
		return "unknown"
	}
	current, _ := parseAptPolicyOutput(stdout)
	return current
}
