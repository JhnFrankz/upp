package official

import (
	"context"
	"fmt"

	"github.com/JhnFrankz/upp/internal/adapters"
	"github.com/JhnFrankz/upp/internal/security"
)

// BunAdapter manages Bun runtime on all platforms.
type BunAdapter struct{}

func (a *BunAdapter) Name() string { return "bun" }

func (a *BunAdapter) Detect() bool {
	return lookPath("bun")
}

func (a *BunAdapter) Check(ctx context.Context) (adapters.UpdateInfo, error) {
	if !a.Detect() {
		return adapters.UpdateInfo{}, fmt.Errorf("%w: bun is not installed", adapters.ErrNotInstalled)
	}

	current, err := commandOutputErr(ctx, "bun", "--version")
	if err != nil {
		return adapters.UpdateInfo{}, err
	}
	if current == "" {
		current = "unknown"
	}

	return adapters.UpdateInfo{
		CurrentVersion:  current,
		LatestVersion:   current, // bun upgrade handles version resolution internally
		UpdateAvailable: false,
	}, nil
}

func (a *BunAdapter) Update(ctx context.Context, dryRun bool) (adapters.Result, error) {
	if !a.Detect() {
		return adapters.Result{Success: false}, fmt.Errorf("%w: bun is not installed", adapters.ErrNotInstalled)
	}

	before := commandOutput(ctx, "bun", "--version")

	if dryRun {
		return adapters.Result{
			Success: true,
			Before:  before,
			After:   before,
		}, nil
	}

	_, stderr, err := runCmdArgsUpdate(ctx, "bun", "upgrade")
	if err != nil {
		return adapters.Result{
			Success: false,
			Before:  before,
			After:   before,
			Error:   fmt.Errorf("bun upgrade failed: %w", err),
			Stderr:  stderr,
		}, nil
	}

	if hasFatalStderr(stderr) {
		return adapters.Result{
			Success: false,
			Before:  before,
			After:   before,
			Error:   fmt.Errorf("bun upgrade error: %s", truncate(stderr, 200)),
			Stderr:  stderr,
		}, nil
	}

	after := commandOutput(ctx, "bun", "--version")

	return adapters.Result{
		Success: true,
		Before:  before,
		After:   after,
	}, nil
}

var bunInfo = adapters.ToolInfo{
	ID:           "bun",
	Name:         "Bun",
	Platforms:    platformsLinuxMacOSWindows,
	Trust:        security.TrustOfficial,
	UpdatePolicy: adapters.PolicyAlwaysUpdate,
	Kind:         adapters.KindTool,
	Command:      "bun upgrade",
}

func (a *BunAdapter) Info() adapters.ToolInfo {
	return bunInfo
}
