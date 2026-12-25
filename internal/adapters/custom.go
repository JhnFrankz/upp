// Package adapters provides the core interface and types for tool adapters.
package adapters

import (
	"context"
	"fmt"
	"strings"

	"github.com/JhnFrankz/upp/internal/platform"
	"github.com/JhnFrankz/upp/internal/security"
	"github.com/JhnFrankz/upp/internal/version"
)

var platformsAll = []string{"linux", "macos", "windows"}

// CustomAdapter implements Adapter for user-defined tools from config.
// Commands are executed via the platform shell.
type CustomAdapter struct {
	id       string
	command  string
	checkCmd string
	trusted  bool
	manager  Adapter // resolving owner adapter (nil = standalone custom tool)
	pkg      string  // package name under manager (defaults to id if empty)
	info     ToolInfo
}

// NewCustomAdapter creates a CustomAdapter from config values.
// Returns an error if the command is empty (required field).
//
// manager is the optional resolving owner adapter (WU2, spec Official Adapter
// Catalog / Resolved Owner Update Delegation). A custom tool MAY declare an
// owning manager (config `manager` field, threaded through buildAdapterList):
// when present, Update() delegates to the manager rather than running the
// tool's own command, and the manager's UpdatePolicy governs the CLI gate
// (the custom tool's own declared policy is INERT on the delegated path).
// Passing no manager (or nil) keeps the custom tool standalone. The variadic
// form preserves backward compatibility with existing 4-arg callers.
func NewCustomAdapter(id, command, checkCmd string, trusted bool, manager ...Adapter) (*CustomAdapter, error) {
	if command == "" {
		return nil, fmt.Errorf("custom tool %q: command is required", id)
	}
	ca := &CustomAdapter{
		id:       id,
		command:  command,
		checkCmd: checkCmd,
		trusted:  trusted,
		pkg:      id,
	}
	if len(manager) > 0 {
		ca.manager = manager[0]
	}
	ca.info = ca.buildInfo()
	return ca, nil
}

// NewCustomAdapterWithPackage creates a CustomAdapter with an explicit package name.
// If pkg is empty, it defaults to id.
func NewCustomAdapterWithPackage(id, command, checkCmd, pkg string, trusted bool, manager ...Adapter) (*CustomAdapter, error) {
	ca, err := NewCustomAdapter(id, command, checkCmd, trusted, manager...)
	if err != nil {
		return nil, err
	}
	ca.SetPackage(pkg)
	return ca, nil
}

// Package returns the package name under the manager, or the tool id if unset.
func (c *CustomAdapter) Package() string {
	trimmed := strings.TrimSpace(c.pkg)
	if trimmed != "" {
		return trimmed
	}
	return c.id
}

// SetPackage sets the package name under the manager. If pkg is empty, it defaults to the tool id.
func (c *CustomAdapter) SetPackage(pkg string) {
	trimmed := strings.TrimSpace(pkg)
	if trimmed == "" {
		c.pkg = c.id
	} else {
		c.pkg = trimmed
	}
	c.info = c.buildInfo()
}

func (c *CustomAdapter) Name() string { return c.id }

// IsCustom reports that this adapter is a user-defined custom adapter.
func (c *CustomAdapter) IsCustom() bool { return true }

// HasManagerChecker reports whether this custom adapter delegates checks to a
// manager implementing PackageChecker instead of running its check_cmd shell.
func (c *CustomAdapter) HasManagerChecker() bool { return c.ManagerChecker() != nil }

// Detect returns true if the base command exists on PATH.
func (c *CustomAdapter) Detect() bool {
	base := extractBaseCommand(c.command)
	if base == "" {
		return false
	}
	_, err := lookPathFn(base)
	return err == nil
}

// Check executes the check_cmd and parses version output.
func (c *CustomAdapter) Check(ctx context.Context) (UpdateInfo, error) {
	if c.manager != nil {
		if checker, ok := c.manager.(PackageChecker); ok {
			return checker.CheckPackage(ctx, c.Package())
		}
	}

	if c.checkCmd == "" {
		return UpdateInfo{}, nil
	}

	base := extractBaseCommand(c.command)
	if base == "" {
		return UpdateInfo{}, fmt.Errorf("%w: tool %q is not installed (binary %q not found on PATH)", ErrNotInstalled, c.id, "")
	}
	if _, err := lookPathFn(base); err != nil {
		return UpdateInfo{}, fmt.Errorf("%w: tool %q is not installed (binary %q not found on PATH)", ErrNotInstalled, c.id, base)
	}

	stdout, stderr, err := shellExecWithTimeoutFn(ctx, c.checkCmd, CheckTimeout)
	if err != nil {
		trimmed := strings.TrimSpace(stderr)
		if len(trimmed) > 200 {
			trimmed = trimmed[:200] + "..."
		}
		if trimmed != "" {
			return UpdateInfo{}, fmt.Errorf("check command failed for %s: %s: %w", c.id, trimmed, err)
		}
		return UpdateInfo{}, fmt.Errorf("check command failed for %s: %w", c.id, err)
	}

	latest := version.ExtractVersionFromOutput(stdout)

	return UpdateInfo{
		CurrentVersion:  latest,
		LatestVersion:   latest,
		UpdateAvailable: false,
	}, nil
}

// Update executes the tool's update command.
func (c *CustomAdapter) Update(ctx context.Context, dryRun bool) (Result, error) {
	// Delegated update path (WU2, spec Resolved Owner Update Delegation): a
	// custom tool with a resolving owner manager delegates to the manager's
	// PackageUpdater interface when supported, or to the manager's Update()
	// as fallback.
	if c.manager != nil {
		if updater, ok := c.manager.(PackageUpdater); ok {
			if dryRun {
				return Result{
					Success: true,
					Before:  c.command,
					After:   c.command,
				}, nil
			}
			return updater.UpdatePackage(ctx, c.Package())
		}
		return c.manager.Update(ctx, dryRun)
	}

	privileges := security.DetectPrivileges(c.command)

	if !c.Detect() {
		return Result{
			Success:    false,
			Error:      fmt.Errorf("%w: tool %q is not installed (binary %q not found on PATH)", ErrNotInstalled, c.id, extractBaseCommand(c.command)),
			Privileges: privileges,
		}, nil
	}

	if dryRun {
		return Result{
			Success:    true,
			Before:     c.command,
			After:      c.command,
			Privileges: privileges,
		}, nil
	}

	_, stderr, err := shellExecWithTimeoutFn(ctx, c.command, UpdateTimeout)
	if err != nil {
		return Result{
			Success:    false,
			Error:      fmt.Errorf("update command failed for %s: %w", c.id, err),
			Stderr:     stderr,
			Privileges: privileges,
		}, nil
	}

	return Result{
		Success:    true,
		Privileges: privileges,
	}, nil
}

func (c *CustomAdapter) buildInfo() ToolInfo {
	trust := security.TrustCustomUntrusted
	if c.trusted {
		trust = security.TrustCustomTrusted
	}

	info := ToolInfo{
		ID:           c.id,
		Name:         c.id,
		Platforms:    platformsAll,
		Trust:        trust,
		UpdatePolicy: PolicyAlwaysUpdate,
		Kind:         KindTool,
		Command:      c.command,
		Privileges:   security.DetectPrivileges(c.command),
		CheckCommand: c.checkCmd,
	}
	if c.manager != nil {
		// An owned custom tool is not a manager itself and must not gate
		// independently: the manager's UpdatePolicy governs on the delegated
		// path (spec Update Gating). The declared policy here is INERT for the
		// CLI gate, which resolves the effective policy from the owner.
		// Likewise, c.command is never executed when delegated, so its
		// privileges must not pollute the delegated manager's risk decision.
		info.Kind = KindTool
		info.Privileges = nil
		if _, ok := c.manager.(PackageChecker); ok {
			// Delegated checks call PackageChecker.CheckPackage and never run
			// c.checkCmd, so an unused `sudo` check_cmd must not trigger auth.
			info.CheckCommand = ""
		}
		mgrID := c.manager.Name()
		pkg := c.Package()
		mgrPlatforms := c.manager.Info().Platforms
		if len(mgrPlatforms) == 0 {
			mgrPlatforms = platformsAll
		}
		info.Manager = make(map[string]string, len(mgrPlatforms))
		info.ManagerPackage = make(map[string]string, len(mgrPlatforms))
		for _, p := range mgrPlatforms {
			info.Manager[p] = mgrID
			info.ManagerPackage[p] = pkg
		}
	}
	return info
}

func (c *CustomAdapter) Info() ToolInfo {
	if c.info.ID == "" && c.id != "" {
		return c.buildInfo()
	}
	return c.info
}

// ManagerAdapter returns the injected resolving owner adapter a custom tool
// delegates to, or nil when the custom tool is standalone. The CLI gate uses
// it to derive the effective UpdatePolicy on the delegated path (the custom
// tool's own declared policy is INERT there, spec Update Gating).
func (c *CustomAdapter) ManagerAdapter() Adapter {
	return c.manager
}

// ManagerChecker returns the PackageChecker implemented by the resolving owner manager, or nil.
func (c *CustomAdapter) ManagerChecker() PackageChecker {
	if c.manager != nil {
		if chk, ok := c.manager.(PackageChecker); ok {
			return chk
		}
	}
	return nil
}

// extractBaseCommand gets the base executable from a command string.
func extractBaseCommand(cmd string) string {
	return platform.ExtractBaseCommand(cmd)
}
