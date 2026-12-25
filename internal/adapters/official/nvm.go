package official

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/JhnFrankz/upp/internal/adapters"
	"github.com/JhnFrankz/upp/internal/security"
	"github.com/JhnFrankz/upp/internal/version"
)

// NVMAdapter manages Node Version Manager on Linux and macOS.
type NVMAdapter struct{}

func (a *NVMAdapter) Name() string { return "nvm" }

func resolveNVMSh() string {
	if dir := os.Getenv("NVM_DIR"); dir != "" {
		p := filepath.Join(dir, "nvm.sh")
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	p := filepath.Join(home, ".nvm", "nvm.sh")
	if _, err := os.Stat(p); err == nil {
		return p
	}
	return ""
}

func shellSingleQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func nvmSourceExpr() string {
	dir := os.Getenv("NVM_DIR")
	if dir != "" {
		if _, err := os.Stat(filepath.Join(dir, "nvm.sh")); err == nil {
			return `"${NVM_DIR:-$HOME/.nvm}/nvm.sh"`
		}
		// NVM_DIR is set but stale/missing nvm.sh — resolve ~/.nvm/nvm.sh in Go.
		if home, err := os.UserHomeDir(); err == nil {
			p := filepath.Join(home, ".nvm", "nvm.sh")
			if _, err := os.Stat(p); err == nil {
				return `"` + strings.ReplaceAll(strings.ReplaceAll(p, `\`, `\\`), `"`, `\"`) + `"`
			}
		}
	}
	return `"${NVM_DIR:-$HOME/.nvm}/nvm.sh"`
}

func nvmShellCmd(action string) string {
	return fmt.Sprintf("bash -c %s", shellSingleQuote(fmt.Sprintf("source %s >/dev/null 2>&1 && %s", nvmSourceExpr(), action)))
}

func (a *NVMAdapter) Detect() bool {
	return resolveNVMSh() != ""
}

// parseNVMLatestLTS parses `nvm ls-remote --lts` output in Go, handling both
// plain version lines ("v22.14.0") and the active-version arrow prefix
// ("->     v22.14.0   (Latest LTS: Jod)"), while skipping alias lines
// ("lts/* -> lts/jod (-> v22.14.0)").
func parseNVMLatestLTS(out string) string {
	latest := ""
	singleToken := ""
	nonEmptyLines := 0
	for len(out) > 0 {
		var line string
		line, out, _ = strings.Cut(out, "\n")
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "lts/") {
			continue
		}
		if strings.HasPrefix(trimmed, "->") {
			trimmed = strings.TrimSpace(strings.TrimPrefix(trimmed, "->"))
		}
		tok, _ := nextField(trimmed)
		if tok == "" {
			continue
		}
		nonEmptyLines++
		singleToken = tok
		cand := tok
		if strings.HasPrefix(cand, "v") || strings.HasPrefix(cand, "V") {
			cand = cand[1:]
		}
		if len(cand) > 0 && cand[0] >= '0' && cand[0] <= '9' && isVersionLike(cand) {
			latest = tok
		}
	}
	if latest == "" && nonEmptyLines == 1 {
		return singleToken
	}
	return latest
}

const (
	nvmCheckCmd      = "bash -o pipefail -c 'source \"${NVM_DIR:-$HOME/.nvm}/nvm.sh\" >/dev/null 2>&1 && printf \"CUR=%s\\n\" \"$(nvm current)\" && nvm ls-remote --lts'"
	nvmInstallLtsCmd = "bash -c 'source \"${NVM_DIR:-$HOME/.nvm}/nvm.sh\" >/dev/null 2>&1 && nvm install --lts --default'"
)

func (a *NVMAdapter) Check(ctx context.Context) (adapters.UpdateInfo, error) {
	if !a.Detect() {
		return adapters.UpdateInfo{}, fmt.Errorf("%w: nvm is not installed", adapters.ErrNotInstalled)
	}

	cmd := fmt.Sprintf("bash -o pipefail -c %s", shellSingleQuote(fmt.Sprintf("source %s >/dev/null 2>&1 && printf \"CUR=%%s\\n\" \"$(nvm current)\" && nvm ls-remote --lts", nvmSourceExpr())))
	stdout, err := shellOutputErrCheck(ctx, cmd, "nvm")
	if err != nil {
		return adapters.UpdateInfo{}, err
	}
	curLine, rest, _ := strings.Cut(stdout, "\n")
	current := strings.TrimSpace(strings.TrimPrefix(curLine, "CUR="))
	if current == "" {
		current = "unknown"
	}
	latest := parseNVMLatestLTS(rest)
	if latest == "" {
		latest = "unknown"
	}

	updateAvailable := current != "unknown" && latest != "unknown" && semverCompare(current, latest)

	return adapters.UpdateInfo{
		CurrentVersion:  current,
		LatestVersion:   latest,
		UpdateAvailable: updateAvailable,
	}, nil
}

// semverCompare reports whether an update is available from cur to latest
// using semantic version comparison (D7). A leading "v" prefix on either
// version is tolerated; both sides must parse as versions — a "dev" build
// or any unparseable value (e.g. the "stable" alias) fails closed to false
// with no error, so a newer current never reports a phantom downgrade and
// unknown versions never claim an update based on string inequality.
func semverCompare(cur, latest string) bool {
	diff, ok := version.CompareSemver(cur, latest)
	return ok && diff < 0
}

func (a *NVMAdapter) Update(ctx context.Context, dryRun bool) (adapters.Result, error) {
	if !a.Detect() {
		return adapters.Result{Success: false}, fmt.Errorf("%w: nvm is not installed", adapters.ErrNotInstalled)
	}

	before, _ := a.currentVersion(ctx)

	if dryRun {
		return adapters.Result{
			Success: true,
			Before:  before,
			After:   before,
		}, nil
	}

	_, stderr, err := runCmd(ctx, nvmShellCmd("nvm install --lts --default"))
	if err != nil {
		return adapters.Result{
			Success: false,
			Before:  before,
			After:   before,
			Error:   fmt.Errorf("nvm install --lts --default failed: %w", err),
			Stderr:  stderr,
		}, nil
	}

	if hasFatalStderr(stderr) {
		return adapters.Result{
			Success: false,
			Before:  before,
			After:   before,
			Error:   fmt.Errorf("nvm install error: %s", truncate(stderr, 200)),
			Stderr:  stderr,
		}, nil
	}

	after, _ := a.currentVersion(ctx)
	return adapters.Result{
		Success: true,
		Before:  before,
		After:   after,
	}, nil
}

var nvmInfo = adapters.ToolInfo{
	ID:           "nvm",
	Name:         "Node Version Manager",
	Platforms:    platformsLinuxMacOS,
	Trust:        security.TrustOfficial,
	UpdatePolicy: adapters.PolicyGated,
	Kind:         adapters.KindTool,
	Command:      nvmInstallLtsCmd,
}

func (a *NVMAdapter) Info() adapters.ToolInfo {
	return nvmInfo
}

func (a *NVMAdapter) currentVersion(ctx context.Context) (string, error) {
	stdout := shellOutput(ctx, nvmShellCmd("nvm current"))
	v := strings.TrimSpace(stdout)
	if v == "" {
		return "unknown", nil
	}
	return v, nil
}
