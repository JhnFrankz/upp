// Package adapters defines the core interface and types for tool adapters.
// Every tool adapter (official or custom) must implement the Adapter interface.
package adapters

import (
	"context"
	"strings"

	"github.com/JhnFrankz/upp/internal/platform"
	"github.com/JhnFrankz/upp/internal/security"
)

// UpdatePolicy controls when update() may run for a tool adapter.
type UpdatePolicy int

const (
	// PolicyGated means update() runs only when check() reported
	// update_available=true (apt, npm, pnpm, nvm).
	// It is the ZERO value on purpose: an unset UpdatePolicy MUST resolve
	// to the most conservative behavior (fail closed), mirroring the
	// TrustLevel convention above — never insert a new value before it.
	PolicyGated UpdatePolicy = 0
	// PolicyAlwaysUpdate means update() always runs when requested,
	// regardless of the check() result (brew, bun, docker, gh, go,
	// opencode, winget, scoop, and custom adapters).
	PolicyAlwaysUpdate UpdatePolicy = 1
)

// Adapter is the contract every tool adapter must implement.
// Each adapter handles detection, version checking, and updating for one tool.
type Adapter interface {
	// Name returns the tool identifier (e.g., "apt", "brew", "nvm").
	Name() string
	// Detect returns true if the tool is installed on the current platform.
	Detect() bool
	// Check queries the tool for current and latest versions.
	Check(ctx context.Context) (UpdateInfo, error)
	// Update performs the update operation.
	Update(ctx context.Context, dryRun bool) (Result, error)
	// Info returns static metadata about the tool.
	Info() ToolInfo
}

// UnwrapAdapter unwraps wrapper adapters implementing Unwrap() Adapter.
func UnwrapAdapter(a Adapter) Adapter {
	for a != nil {
		u, ok := a.(interface{ Unwrap() Adapter })
		if !ok {
			return a
		}
		next := u.Unwrap()
		if next == nil || next == a {
			return a
		}
		a = next
	}
	return nil
}

// NeedsCustomCheckConsent reports whether a carries a custom shell check
// command that requires consent before running. Official adapters and custom
// adapters that delegate checks to a manager PackageChecker never need consent.
func NeedsCustomCheckConsent(a Adapter) bool {
	inner := UnwrapAdapter(a)
	if inner == nil {
		return false
	}
	c, ok := inner.(interface{ IsCustom() bool })
	if !ok || !c.IsCustom() {
		return false
	}
	if mc, ok := inner.(interface{ HasManagerChecker() bool }); ok && mc.HasManagerChecker() {
		return false
	}
	return security.CheckNeedsConsent(inner.Info().CheckCommand)
}

// PackageChecker is implemented by manager adapters (apt/brew/winget) that can
// report whether a specific owned package has an update. It answers the
// package-system availability question (`apt-cache policy <pkg>`,
// `brew outdated --json <pkg>`, `winget upgrade`) for an owned tool's
// package under that manager — NOT the manager's own self check (design D2).
// One helper serves both an owned tool's delegated Check() (interactive
// pending) and the manager-group bulk path.
type PackageChecker interface {
	// CheckPackage reports the current vs latest version of an owned package
	// and whether an update is available.
	CheckPackage(ctx context.Context, packageName string) (UpdateInfo, error)
}

// PackageUpdater is implemented by manager adapters (apt/brew/winget) that can
// run the per-package update COMMAND for an owned tool under that manager
// (e.g. `sudo apt install --only-upgrade gh`, `brew upgrade gh`,
// `winget upgrade gh`). This is the manager-group bulk path's privileged
// executor (design D3): each owned tool's package command runs through its
// resolving manager, NOT the manager's self-only Update(). The manager's own
// self-only row is never conflated with the owned-tool group update.
type PackageUpdater interface {
	// UpdatePackage runs the package update command for one owned package and
	// returns the per-tool Result.
	UpdatePackage(ctx context.Context, packageName string) (Result, error)
}

// UpdateInfo holds version information returned by Check().
type UpdateInfo struct {
	CurrentVersion   string
	LatestVersion    string
	UpdateAvailable  bool
	OwnerUnavailable bool // true when an owned tool's manager is enabled in config but absent on PATH
}

// Result holds the outcome of an Update() call.
type Result struct {
	Success    bool
	NoUpdate   bool // true when the update command succeeded because no update applied
	Before     string
	After      string
	Error      error
	Stderr     string
	Privileges []string // e.g., ["sudo"]
}

// Kind distinguishes manager adapters (which own other tools) from
// owned/standalone tool adapters. It is the declared ownership kind a tool
// reports through ToolInfo (spec Tool Ownership Declaration).
type Kind int

const (
	// KindTool is the ZERO value on purpose: a tool with no manager (or an
	// owned tool that is itself not a manager). An unset Kind MUST resolve to
	// the tool tier so an undeclared ownership kind fails open toward
	// standalone behavior, mirroring the TrustLevel/UpdatePolicy convention.
	KindTool Kind = iota
	// KindManager is for manager adapters (apt, brew, winget, scoop) that
	// declare owning a set of tools per platform.
	KindManager
)

// PackagePlaceholder marks where the owned package name goes inside a
// manager's declared PackageUpdateCommand template. RenderPackageCommand
// replaces its first occurrence with the concrete package name.
const PackagePlaceholder = "<pkg>"

// RenderPackageCommand renders a manager's per-package update command
// template (PackageUpdateCommand) for one owned package: the FIRST
// PackagePlaceholder occurrence is replaced by pkg; a template without the
// placeholder appends " "+pkg. This is the declaration-driven replacement for
// UpdateCmdName synthesis (design D6): the rendered string is both what the
// manager's UpdatePackage() executes and what the plan declares, so the
// confirmation gate always classifies the real command (design D2).
func RenderPackageCommand(template, pkg string) string {
	if strings.Contains(template, PackagePlaceholder) {
		return strings.Replace(template, PackagePlaceholder, pkg, 1)
	}
	return template + " " + pkg
}

// ToolInfo holds static metadata about a tool.
type ToolInfo struct {
	ID             string
	Name           string
	Platforms      []string
	Trust          security.TrustLevel
	UpdatePolicy   UpdatePolicy
	Kind           Kind
	Manager        map[string]string // platform -> owning manager ID (nil for standalone)
	ManagerPackage map[string]string // platform -> package name under that platform's manager
	Command        string            // real update command; empty for manager-owned/delegated official adapters
	Privileges     []string          // e.g., ["sudo"]

	// CheckCommand is the custom tool's declared check command — the exact
	// command its Check() executes. Empty for official adapters and for custom
	// tools that declare no check_cmd. A check command is arbitrary shell, so
	// the check gate classifies it by real risk before letting it run without
	// consent (spec security-model: custom check-command gate).
	CheckCommand string

	// SelfUpdateCommand is the manager adapter's real self-update command —
	// the exact command its Update() executes (design D1/D2). Declared by
	// every KindManager adapter; empty for KindTool adapters.
	SelfUpdateCommand string
	// PackageUpdateCommand is the manager adapter's per-package update
	// command template carrying PackagePlaceholder, rendered per owned
	// package via RenderPackageCommand (design D1/D2). Declared by package
	// managers (apt/brew/winget/pacman/scoop); KindTool adapters leave it empty.
	PackageUpdateCommand string
}

// SupportsPlatform reports whether the tool supports the given platform.
func (t ToolInfo) SupportsPlatform(osName string) bool {
	norm := strings.ToLower(strings.TrimSpace(osName))
	if canonical, err := platform.NormalizeOS(norm); err == nil {
		norm = canonical
	}
	for _, p := range t.Platforms {
		pNorm := strings.ToLower(strings.TrimSpace(p))
		if canonical, err := platform.NormalizeOS(pNorm); err == nil {
			pNorm = canonical
		}
		if pNorm == norm {
			return true
		}
	}
	return false
}
