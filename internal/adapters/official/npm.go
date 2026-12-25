package official

import (
	"context"
	"fmt"
	"strings"
	"sync"

	"github.com/JhnFrankz/upp/internal/adapters"
	"github.com/JhnFrankz/upp/internal/security"
)

// NpmAdapter manages npm global packages on all platforms.
type NpmAdapter struct{}

func (a *NpmAdapter) Name() string { return "npm" }

func (a *NpmAdapter) Detect() bool {
	return lookPath("npm")
}

func (a *NpmAdapter) Check(ctx context.Context) (adapters.UpdateInfo, error) {
	if !a.Detect() {
		return adapters.UpdateInfo{}, fmt.Errorf("%w: npm is not installed", adapters.ErrNotInstalled)
	}

	var current string
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		current = commandOutput(ctx, "npm", "--version")
		if current == "" {
			current = "unknown"
		}
	}()

	// Check for npm updates. Run npm directly (no shell wrapper): the
	// runCmdArgsFn seam bounds the check with CheckTimeout, which is
	// portable (no GNU `timeout` dependency — macOS) and keeps stderr for
	// the failure excerpt. npm exits 1 when outdated packages exist — a
	// valid detection only when stdout carries the outdated table; exit 1
	// with empty stdout is an operational failure (EACCES, unreachable
	// registry), and any other non-zero exit is a structured failure.
	stdout, err := commandOutputErr(ctx, "npm", "outdated", "-g", "--depth=0")
	wg.Wait()
	if err != nil {
		if !isExitCode(err, 1) || strings.TrimSpace(stdout) == "" {
			return adapters.UpdateInfo{}, err
		}
	}
	updateAvailable := strings.TrimSpace(stdout) != ""

	return adapters.UpdateInfo{
		CurrentVersion:  current,
		LatestVersion:   current, // npm doesn't easily expose its own latest version
		UpdateAvailable: updateAvailable,
	}, nil
}

func (a *NpmAdapter) Update(ctx context.Context, dryRun bool) (adapters.Result, error) {
	if !a.Detect() {
		return adapters.Result{Success: false}, fmt.Errorf("%w: npm is not installed", adapters.ErrNotInstalled)
	}

	before := commandOutput(ctx, "npm", "--version")

	if dryRun {
		return adapters.Result{
			Success: true,
			Before:  before,
			After:   before,
		}, nil
	}

	_, stderr, err := runCmdArgsUpdate(ctx, "npm", "update", "-g")
	if err != nil {
		return adapters.Result{
			Success: false,
			Before:  before,
			After:   before,
			Error:   fmt.Errorf("npm update failed: %w", err),
			Stderr:  stderr,
		}, nil
	}

	if hasNpmFatalStderr(stderr) {
		return adapters.Result{
			Success: false,
			Before:  before,
			After:   before,
			Error:   fmt.Errorf("npm update error: %s", truncate(stderr, 200)),
			Stderr:  stderr,
		}, nil
	}

	after := commandOutput(ctx, "npm", "--version")

	return adapters.Result{
		Success: true,
		Before:  before,
		After:   after,
	}, nil
}

// hasNpmFatalStderr checks line prefixes for npm's fatal error marker ("npm ERR!")
// or generic fatal prefixes, avoiding false positives on benign exit-0 stderr.
func hasNpmFatalStderr(stderr string) bool {
	if hasFatalStderr(stderr) {
		return true
	}
	for len(stderr) > 0 {
		var line string
		line, stderr, _ = strings.Cut(stderr, "\n")
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "npm ERR!") || strings.HasPrefix(trimmed, "ERR!") {
			return true
		}
	}
	return false
}

var npmInfo = adapters.ToolInfo{
	ID:           "npm",
	Name:         "npm",
	Platforms:    platformsLinuxMacOSWindows,
	Trust:        security.TrustOfficial,
	UpdatePolicy: adapters.PolicyGated,
	Kind:         adapters.KindTool,
	Command:      "npm update -g",
}

func (a *NpmAdapter) Info() adapters.ToolInfo {
	return npmInfo
}
