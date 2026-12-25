package official

import (
	"context"
	"fmt"
	"strings"
	"sync"

	"github.com/JhnFrankz/upp/internal/adapters"
	"github.com/JhnFrankz/upp/internal/security"
)

// PnpmAdapter manages pnpm global packages on all platforms.
// Includes corruption recovery: if `pnpm update -g` fails, it attempts
// to remove and reinstall the global store.
type PnpmAdapter struct{}

func (a *PnpmAdapter) Name() string { return "pnpm" }

func (a *PnpmAdapter) Detect() bool {
	return lookPath("pnpm")
}

func (a *PnpmAdapter) Check(ctx context.Context) (adapters.UpdateInfo, error) {
	if !a.Detect() {
		return adapters.UpdateInfo{}, fmt.Errorf("%w: pnpm is not installed", adapters.ErrNotInstalled)
	}

	var current string
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		current = strings.TrimSpace(commandOutput(ctx, "pnpm", "--version"))
		if current == "" {
			current = "unknown"
		}
	}()

	// Check for outdated packages. Run pnpm directly (no shell wrapper):
	// the runCmdArgsFn seam bounds the check with CheckTimeout, portable
	// (no GNU `timeout` dependency — macOS) and keeps stderr for the
	// failure excerpt. pnpm exits 1 when outdated packages exist — a valid
	// detection only when stdout carries the outdated table; exit 1 with
	// empty stdout is an operational failure, and any other non-zero exit
	// is a structured failure.
	stdout, err := commandOutputErr(ctx, "pnpm", "outdated", "-g")
	wg.Wait()
	if err != nil {
		if !isExitCode(err, 1) || (!strings.Contains(stdout, "│") && !strings.Contains(stdout, "|")) {
			return adapters.UpdateInfo{}, err
		}
	}
	updateAvailable := false
	remaining := stdout
	for len(remaining) > 0 {
		var line string
		line, remaining, _ = strings.Cut(remaining, "\n")
		line = strings.TrimSpace(line)
		hasBorder := strings.Contains(line, "│") || strings.Contains(line, "|")
		isHeader := strings.Contains(line, "Package") && strings.Contains(line, "Current")
		if hasBorder && !isHeader {
			if strings.Trim(line, "+-| ") != "" {
				updateAvailable = true
				break
			}
		}
	}

	return adapters.UpdateInfo{
		CurrentVersion:  current,
		LatestVersion:   current, // pnpm doesn't easily expose its own latest version
		UpdateAvailable: updateAvailable,
	}, nil
}

// isCorruptPnpmStore reports whether pnpm's stderr indicates a corrupt global
// store that should be pruned. Generic ENOENT errors (e.g. missing git binary
// or package.json) and permission errors (EACCES) must not trigger store prune.
func isCorruptPnpmStore(stderr string) bool {
	if stderr == "" {
		return false
	}
	lower := strings.ToLower(stderr)
	if strings.Contains(stderr, "ERR_PNPM_CORRUPT") ||
		strings.Contains(stderr, "ERR_PNPM_TARBALL_INTEGRITY") ||
		strings.Contains(stderr, "ERR_PNPM_UNEXPECTED_STORE") ||
		strings.Contains(lower, "corrupt") {
		return true
	}
	if strings.Contains(stderr, "ENOENT") &&
		(strings.Contains(lower, "pnpm-store") || strings.Contains(lower, "files_index") || strings.Contains(lower, "store/")) {
		return true
	}
	return false
}

func (a *PnpmAdapter) Update(ctx context.Context, dryRun bool) (adapters.Result, error) {
	if !a.Detect() {
		return adapters.Result{Success: false}, fmt.Errorf("%w: pnpm is not installed", adapters.ErrNotInstalled)
	}

	before := commandOutput(ctx, "pnpm", "--version")
	before = strings.TrimSpace(before)

	if dryRun {
		return adapters.Result{
			Success: true,
			Before:  before,
			After:   before,
		}, nil
	}

	// First attempt: standard update.
	_, stderr, err := runCmdArgsUpdate(ctx, "pnpm", "update", "-g")
	if err == nil {
		after := commandOutput(ctx, "pnpm", "--version")
		after = strings.TrimSpace(after)
		return adapters.Result{
			Success: true,
			Before:  before,
			After:   after,
		}, nil
	}

	// Corruption recovery: prune global store and retry.
	if isCorruptPnpmStore(stderr) {
		_, pruneStderr, pruneErr := runCmdArgsUpdate(ctx, "pnpm", "store", "prune")
		if pruneErr != nil {
			return adapters.Result{
				Success: false,
				Before:  before,
				After:   before,
				Error:   fmt.Errorf("pnpm store prune failed during recovery: %w (original error: %v)", pruneErr, err),
				Stderr:  pruneStderr,
			}, nil
		}
		_, stderr2, err2 := runCmdArgsUpdate(ctx, "pnpm", "update", "-g")
		if err2 == nil {
			after := commandOutput(ctx, "pnpm", "--version")
			after = strings.TrimSpace(after)
			return adapters.Result{
				Success: true,
				Before:  before,
				After:   after,
			}, nil
		}
		return adapters.Result{
			Success: false,
			Before:  before,
			After:   before,
			Error:   fmt.Errorf("pnpm update failed (even after recovery): %w (stderr: %s)", err2, truncate(stderr2, 200)),
			Stderr:  stderr2,
		}, nil
	}

	return adapters.Result{
		Success: false,
		Before:  before,
		After:   before,
		Error:   fmt.Errorf("pnpm update failed: %w", err),
		Stderr:  stderr,
	}, nil
}

var pnpmInfo = adapters.ToolInfo{
	ID:           "pnpm",
	Name:         "pnpm",
	Platforms:    platformsLinuxMacOSWindows,
	Trust:        security.TrustOfficial,
	UpdatePolicy: adapters.PolicyGated,
	Kind:         adapters.KindTool,
	Command:      "pnpm update -g",
}

func (a *PnpmAdapter) Info() adapters.ToolInfo {
	return pnpmInfo
}
