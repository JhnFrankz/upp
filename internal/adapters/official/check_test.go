package official

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/JhnFrankz/upp/internal/adapters"
)

// checkCase is one table row for Check(): fakes drive the exec seam, setup
// prepares the environment (nvm), want is the expected UpdateInfo.
type checkCase struct {
	name    string
	newAdpt func() adapters.Adapter
	fakes   execFakes
	setup   func(t *testing.T)
	// goos restricts a row to one runtime.GOOS ("" = any). Needed because the
	// owned tools (gh/docker/go) delegate to a platform-specific manager after
	// WU2, so a given Check() result depends on the host OS.
	goos    string
	want    adapters.UpdateInfo
	wantErr bool
	// wantErrContains, when set with wantErr, requires the error message to
	// contain the substring (structured tool/operation failure, task 3.2).
	wantErrContains string
	// wantDeadline requires errors.Is(err, context.DeadlineExceeded) — the
	// CLI timeoutErr mapping must survive the %w chain (D3).
	wantDeadline bool
	// exitCode, when non-nil, replaces the fakes' seam errors with a REAL
	// *exec.ExitError from an `sh -c exit N` child so exit-code
	// interpretation runs against a genuine ExitError, not a plain fake
	// (task 3.3). Skipped on windows like TestRunCmd_*.
	exitCode *int
}

const (
	aptInstalledCmd    = "bash -o pipefail -c 'apt-cache policy apt 2>/dev/null | grep \"Installed:\" | awk \"{print \\$2}\"'"
	aptCandidateCmd    = "bash -o pipefail -c 'apt-cache policy apt 2>/dev/null | grep \"Candidate:\" | awk \"{print \\$2}\"'"
	pacmanInstalledCmd = "bash -o pipefail -c 'pacman -Q pacman 2>/dev/null | awk \"{print \\$2}\"'"
	pacmanCandidateCmd = "bash -o pipefail -c 'pacman -Si pacman 2>/dev/null | grep -E \"^Version\" | head -1 | awk \"{print \\$3}\"'"
	nvmCurrentCmd      = "bash -c 'source \"${NVM_DIR:-$HOME/.nvm}/nvm.sh\" >/dev/null 2>&1 && nvm current'"
)

// aptPolicyCmd builds the exact `apt-cache policy <pkg>` shell command that
// AptAdapter.CheckPackage runs to extract one field (Installed / Candidate).
// The test builds the fake key with the same format string the production
// adapter uses, so a key mismatch is a test failure rather than a silent fake
// miss.
func aptPolicyCmd(pkg, field string) string {
	return fmt.Sprintf("bash -o pipefail -c 'apt-cache policy %s 2>/dev/null | grep \"%s:\" | awk \"{print \\$2}\"'", pkg, field)
}

func pacmanInstalledQueryCmd(pkg string) string {
	return fmt.Sprintf("bash -o pipefail -c 'pacman -Q %s 2>/dev/null | awk \"{print \\$2}\"'", pkg)
}

func pacmanCandidateQueryCmd(pkg string) string {
	return fmt.Sprintf("bash -o pipefail -c 'pacman -Si %s 2>/dev/null | grep -E \"^Version\" | head -1 | awk \"{print \\$3}\"'", pkg)
}

// exitErrFromChild runs `sh -c "exit N"` for real and returns its error — a
// genuine *exec.ExitError — so exit-code interpretation rows exercise a real
// child result (precedent: TestRunCmd_*, task 3.1).
func exitErrFromChild(t *testing.T, code int) error {
	t.Helper()
	err := exec.Command("sh", "-c", fmt.Sprintf("exit %d", code)).Run()
	if err == nil {
		t.Fatal("sh -c exit N unexpectedly succeeded")
	}
	return err
}

func nvmInstalledSetup(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "nvm.sh"), []byte("#!/bin/sh\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("NVM_DIR", dir)
	t.Setenv("HOME", t.TempDir())
}

func nvmMissingSetup(t *testing.T) {
	t.Helper()
	t.Setenv("NVM_DIR", "")
	t.Setenv("HOME", t.TempDir())
}

// TestCheck covers Check() for all 12 official adapters hermetically.
// Every row drives the exec seam; no real subprocess runs.
func TestCheck(t *testing.T) {
	tests := []checkCase{
		// --- apt (shell output parsing) ---
		{
			name:    "apt/update-available",
			newAdpt: func() adapters.Adapter { return &AptAdapter{} },
			fakes: execFakes{
				lookPath: map[string]bool{"apt": true},
				shell: map[string]fakeResult{
					aptInstalledCmd: {stdout: "2.4.0"},
					aptCandidateCmd: {stdout: "2.4.5"},
				},
			},
			want: adapters.UpdateInfo{CurrentVersion: "2.4.0", LatestVersion: "2.4.5", UpdateAvailable: true},
		},
		{
			name:    "apt/not-installed-version-none",
			newAdpt: func() adapters.Adapter { return &AptAdapter{} },
			fakes: execFakes{
				lookPath: map[string]bool{"apt": true},
				shell: map[string]fakeResult{
					aptInstalledCmd: {stdout: "(none)"},
					aptCandidateCmd: {stdout: "2.4.5"},
				},
			},
			want: adapters.UpdateInfo{CurrentVersion: "unknown", LatestVersion: "2.4.5", UpdateAvailable: false},
		},
		{
			name:    "apt/empty-output",
			newAdpt: func() adapters.Adapter { return &AptAdapter{} },
			fakes: execFakes{
				lookPath: map[string]bool{"apt": true},
				shell: map[string]fakeResult{
					aptInstalledCmd: {stdout: ""},
					aptCandidateCmd: {stdout: ""},
				},
			},
			want: adapters.UpdateInfo{},
		},
		{
			name:    "apt/command-fails",
			newAdpt: func() adapters.Adapter { return &AptAdapter{} },
			fakes: execFakes{
				lookPath: map[string]bool{"apt": true},
				shell: map[string]fakeResult{
					aptInstalledCmd: {err: errors.New("apt-cache: command not found")},
					aptCandidateCmd: {err: errors.New("apt-cache: command not found")},
				},
			},
			wantErr:         true,
			wantErrContains: "apt check failed",
		},
		{
			name:    "apt/not-installed-error",
			newAdpt: func() adapters.Adapter { return &AptAdapter{} },
			fakes:   execFakes{lookPath: map[string]bool{"apt": false}},
			wantErr: true,
		},

		// --- pacman (root-free query & vercmp comparison) ---
		{
			name:    "pacman/update-available",
			newAdpt: func() adapters.Adapter { return &PacmanAdapter{} },
			fakes: execFakes{
				lookPath: map[string]bool{"pacman": true, "vercmp": true},
				shell: map[string]fakeResult{
					pacmanInstalledCmd: {stdout: "6.1.0-1"},
					pacmanCandidateCmd: {stdout: "7.0.0-1"},
				},
				cmdArgs: map[string]fakeResult{
					"vercmp 7.0.0-1 6.1.0-1": {stdout: "1"},
				},
			},
			want: adapters.UpdateInfo{CurrentVersion: "6.1.0-1", LatestVersion: "7.0.0-1", UpdateAvailable: true},
		},
		{
			name:    "pacman/current",
			newAdpt: func() adapters.Adapter { return &PacmanAdapter{} },
			fakes: execFakes{
				lookPath: map[string]bool{"pacman": true, "vercmp": true},
				shell: map[string]fakeResult{
					pacmanInstalledCmd: {stdout: "7.0.0-1"},
					pacmanCandidateCmd: {stdout: "7.0.0-1"},
				},
			},
			want: adapters.UpdateInfo{CurrentVersion: "7.0.0-1", LatestVersion: "7.0.0-1", UpdateAvailable: false},
		},
		{
			name:    "pacman/epoch-precedence",
			newAdpt: func() adapters.Adapter { return &PacmanAdapter{} },
			fakes: execFakes{
				lookPath: map[string]bool{"pacman": true, "vercmp": true},
				shell: map[string]fakeResult{
					pacmanInstalledCmd: {stdout: "1:6.1.0-1"},
					pacmanCandidateCmd: {stdout: "7.0.0-1"},
				},
				cmdArgs: map[string]fakeResult{
					"vercmp 7.0.0-1 1:6.1.0-1": {stdout: "-1"},
				},
			},
			want: adapters.UpdateInfo{CurrentVersion: "1:6.1.0-1", LatestVersion: "7.0.0-1", UpdateAvailable: false},
		},
		{
			name:    "pacman/vercmp-fallback",
			newAdpt: func() adapters.Adapter { return &PacmanAdapter{} },
			fakes: execFakes{
				lookPath: map[string]bool{"pacman": true, "vercmp": false},
				shell: map[string]fakeResult{
					pacmanInstalledCmd: {stdout: "6.1.0-1"},
					pacmanCandidateCmd: {stdout: "7.0.0-1"},
				},
			},
			want: adapters.UpdateInfo{CurrentVersion: "6.1.0-1", LatestVersion: "7.0.0-1", UpdateAvailable: true},
		},
		{
			name:    "pacman/candidate-command-fails",
			newAdpt: func() adapters.Adapter { return &PacmanAdapter{} },
			fakes: execFakes{
				lookPath: map[string]bool{"pacman": true},
				shell: map[string]fakeResult{
					pacmanInstalledCmd: {stdout: "6.1.0-1"},
					pacmanCandidateCmd: {err: errors.New("exit status 1")},
				},
			},
			wantErr:         true,
			wantErrContains: "pacman check failed",
		},
		{
			name:            "pacman/not-installed-error",
			newAdpt:         func() adapters.Adapter { return &PacmanAdapter{} },
			fakes:           execFakes{lookPath: map[string]bool{"pacman": false}},
			wantErr:         true,
			wantErrContains: "pacman is not installed",
		},

		// --- brew (version extraction) ---
		// Every check row keys the update command with failIfRun so that if
		// Check() is ever (incorrectly) changed to invoke `brew update`, the
		// mutating command runs inside check and the row fails loudly.
		{
			name:    "brew/normal",
			newAdpt: func() adapters.Adapter { return &BrewAdapter{} },
			fakes: execFakes{
				lookPath: map[string]bool{"brew": true},
				cmdArgs:  map[string]fakeResult{"brew": {stdout: "Homebrew 4.1.0"}},
				shell:    map[string]fakeResult{brewUpdateCmd: failIfRun},
			},
			want: adapters.UpdateInfo{CurrentVersion: "4.1.0", LatestVersion: "4.1.0", UpdateAvailable: false},
		},
		{
			name:    "brew/multiline-output",
			newAdpt: func() adapters.Adapter { return &BrewAdapter{} },
			fakes: execFakes{
				lookPath: map[string]bool{"brew": true},
				cmdArgs:  map[string]fakeResult{"brew": {stdout: "Homebrew 4.1.0\nUpdating Homebrew...\n==> Auto-updated!"}},
				shell:    map[string]fakeResult{brewUpdateCmd: failIfRun},
			},
			want: adapters.UpdateInfo{CurrentVersion: "4.1.0", LatestVersion: "4.1.0", UpdateAvailable: false},
		},
		{
			name:    "brew/empty-output",
			newAdpt: func() adapters.Adapter { return &BrewAdapter{} },
			fakes: execFakes{
				lookPath: map[string]bool{"brew": true},
				cmdArgs:  map[string]fakeResult{"brew": {}},
				shell:    map[string]fakeResult{brewUpdateCmd: failIfRun},
			},
			want: adapters.UpdateInfo{CurrentVersion: "", LatestVersion: "", UpdateAvailable: false},
		},
		{
			name:    "brew/command-fails",
			newAdpt: func() adapters.Adapter { return &BrewAdapter{} },
			fakes: execFakes{
				lookPath: map[string]bool{"brew": true},
				cmdArgs:  map[string]fakeResult{"brew": {err: errors.New("brew: command not found")}},
				shell:    map[string]fakeResult{brewUpdateCmd: failIfRun},
			},
			wantErr: true,
		},
		{
			name:    "brew/not-installed-error",
			newAdpt: func() adapters.Adapter { return &BrewAdapter{} },
			fakes:   execFakes{lookPath: map[string]bool{"brew": false}},
			wantErr: true,
		},

		// --- npm (version + outdated) ---
		{
			name:    "npm/update-available",
			newAdpt: func() adapters.Adapter { return &NpmAdapter{} },
			fakes: execFakes{
				lookPath: map[string]bool{"npm": true},
				cmdArgs: map[string]fakeResult{
					"npm":                       {stdout: "10.2.4"},
					"npm outdated -g --depth=0": {stdout: "npm  10.2.5  10.2.5  10.2.5"},
				},
			},
			want: adapters.UpdateInfo{CurrentVersion: "10.2.4", LatestVersion: "10.2.4", UpdateAvailable: true},
		},
		{
			name:    "npm/no-outdated",
			newAdpt: func() adapters.Adapter { return &NpmAdapter{} },
			fakes: execFakes{
				lookPath: map[string]bool{"npm": true},
				cmdArgs: map[string]fakeResult{
					"npm":                       {stdout: "10.2.4"},
					"npm outdated -g --depth=0": {stdout: ""},
				},
			},
			want: adapters.UpdateInfo{CurrentVersion: "10.2.4", LatestVersion: "10.2.4", UpdateAvailable: false},
		},
		{
			name:    "npm/empty-version-unknown",
			newAdpt: func() adapters.Adapter { return &NpmAdapter{} },
			fakes: execFakes{
				lookPath: map[string]bool{"npm": true},
				cmdArgs: map[string]fakeResult{
					"npm":                       {},
					"npm outdated -g --depth=0": {stdout: ""},
				},
			},
			want: adapters.UpdateInfo{CurrentVersion: "unknown", LatestVersion: "unknown", UpdateAvailable: false},
		},
		{
			name:    "npm/exit-1-outdated",
			newAdpt: func() adapters.Adapter { return &NpmAdapter{} },
			fakes: execFakes{
				lookPath: map[string]bool{"npm": true},
				cmdArgs: map[string]fakeResult{
					"npm":                       {stdout: "10.2.4"},
					"npm outdated -g --depth=0": {stdout: "npm  10.2.5  10.2.5  10.2.5", err: errors.New("sentinel")},
				},
			},
			exitCode: &one,
			want:     adapters.UpdateInfo{CurrentVersion: "10.2.4", LatestVersion: "10.2.4", UpdateAvailable: true},
		},
		{
			name:    "npm/exit-1-empty-output",
			newAdpt: func() adapters.Adapter { return &NpmAdapter{} },
			fakes: execFakes{
				lookPath: map[string]bool{"npm": true},
				cmdArgs: map[string]fakeResult{
					"npm":                       {stdout: "10.2.4"},
					"npm outdated -g --depth=0": {stdout: "", err: errors.New("sentinel")},
				},
			},
			exitCode:        &one,
			wantErr:         true,
			wantErrContains: "(exit 1)",
		},
		{
			name:    "npm/other-nonzero-exit",
			newAdpt: func() adapters.Adapter { return &NpmAdapter{} },
			fakes: execFakes{
				lookPath: map[string]bool{"npm": true},
				cmdArgs: map[string]fakeResult{
					"npm":                       {stdout: "10.2.4"},
					"npm outdated -g --depth=0": {stdout: "", err: errors.New("sentinel")},
				},
			},
			exitCode:        &two,
			wantErr:         true,
			wantErrContains: "(exit 2)",
		},
		{
			name:    "npm/deadline-exceeded",
			newAdpt: func() adapters.Adapter { return &NpmAdapter{} },
			fakes: execFakes{
				lookPath: map[string]bool{"npm": true},
				cmdArgs: map[string]fakeResult{
					"npm":                       {stdout: "10.2.4"},
					"npm outdated -g --depth=0": {err: context.DeadlineExceeded},
				},
			},
			wantErr:      true,
			wantDeadline: true,
		},
		{
			name:    "npm/not-installed-error",
			newAdpt: func() adapters.Adapter { return &NpmAdapter{} },
			fakes:   execFakes{lookPath: map[string]bool{"npm": false}},
			wantErr: true,
		},

		// --- pnpm (version + outdated table parsing) ---
		{
			name:    "pnpm/update-available",
			newAdpt: func() adapters.Adapter { return &PnpmAdapter{} },
			fakes: execFakes{
				lookPath: map[string]bool{"pnpm": true},
				cmdArgs: map[string]fakeResult{
					"pnpm":             {stdout: "8.14.0"},
					"pnpm outdated -g": {stdout: "│ Package │ Current │ Latest │\n│ eslint  │ 8.0.0   │ 9.0.0  │"},
				},
			},
			want: adapters.UpdateInfo{CurrentVersion: "8.14.0", LatestVersion: "8.14.0", UpdateAvailable: true},
		},
		{
			name:    "pnpm/outdated-header-only",
			newAdpt: func() adapters.Adapter { return &PnpmAdapter{} },
			fakes: execFakes{
				lookPath: map[string]bool{"pnpm": true},
				cmdArgs: map[string]fakeResult{
					"pnpm":             {stdout: "8.14.0"},
					"pnpm outdated -g": {stdout: "│ Package │ Current │ Latest │"},
				},
			},
			want: adapters.UpdateInfo{CurrentVersion: "8.14.0", LatestVersion: "8.14.0", UpdateAvailable: false},
		},
		{
			name:    "pnpm/empty-version-unknown",
			newAdpt: func() adapters.Adapter { return &PnpmAdapter{} },
			fakes: execFakes{
				lookPath: map[string]bool{"pnpm": true},
				cmdArgs: map[string]fakeResult{
					"pnpm":             {},
					"pnpm outdated -g": {stdout: ""},
				},
			},
			want: adapters.UpdateInfo{CurrentVersion: "unknown", LatestVersion: "unknown", UpdateAvailable: false},
		},
		{
			name:    "pnpm/exit-1-outdated",
			newAdpt: func() adapters.Adapter { return &PnpmAdapter{} },
			fakes: execFakes{
				lookPath: map[string]bool{"pnpm": true},
				cmdArgs: map[string]fakeResult{
					"pnpm":             {stdout: "8.14.0"},
					"pnpm outdated -g": {stdout: "│ Package │ Current │ Latest │\n│ eslint  │ 8.0.0   │ 9.0.0  │", err: errors.New("sentinel")},
				},
			},
			exitCode: &one,
			want:     adapters.UpdateInfo{CurrentVersion: "8.14.0", LatestVersion: "8.14.0", UpdateAvailable: true},
		},
		{
			name:    "pnpm/outdated-package-with-package-name",
			newAdpt: func() adapters.Adapter { return &PnpmAdapter{} },
			fakes: execFakes{
				lookPath: map[string]bool{"pnpm": true},
				cmdArgs: map[string]fakeResult{
					"pnpm":             {stdout: "8.14.0"},
					"pnpm outdated -g": {stdout: "│ Package │ Current │ Latest │\n│ my-Package │ 1.0.0 │ 2.0.0 │"},
				},
			},
			want: adapters.UpdateInfo{CurrentVersion: "8.14.0", LatestVersion: "8.14.0", UpdateAvailable: true},
		},
		{
			name:    "pnpm/outdated-ascii-table",
			newAdpt: func() adapters.Adapter { return &PnpmAdapter{} },
			fakes: execFakes{
				lookPath: map[string]bool{"pnpm": true},
				cmdArgs: map[string]fakeResult{
					"pnpm":             {stdout: "8.14.0"},
					"pnpm outdated -g": {stdout: "+---------+---------+---------+\n| Package | Current | Latest  |\n+---------+---------+---------+\n| eslint  | 8.0.0   | 9.0.0   |\n+---------+---------+---------+"},
				},
			},
			want: adapters.UpdateInfo{CurrentVersion: "8.14.0", LatestVersion: "8.14.0", UpdateAvailable: true},
		},
		{
			name:    "pnpm/exit-1-empty-output",
			newAdpt: func() adapters.Adapter { return &PnpmAdapter{} },
			fakes: execFakes{
				lookPath: map[string]bool{"pnpm": true},
				cmdArgs: map[string]fakeResult{
					"pnpm":             {stdout: "8.14.0"},
					"pnpm outdated -g": {stdout: "", err: errors.New("sentinel")},
				},
			},
			exitCode:        &one,
			wantErr:         true,
			wantErrContains: "(exit 1)",
		},
		{
			name:    "pnpm/other-nonzero-exit",
			newAdpt: func() adapters.Adapter { return &PnpmAdapter{} },
			fakes: execFakes{
				lookPath: map[string]bool{"pnpm": true},
				cmdArgs: map[string]fakeResult{
					"pnpm":             {stdout: "8.14.0"},
					"pnpm outdated -g": {stdout: "", err: errors.New("sentinel")},
				},
			},
			exitCode:        &two,
			wantErr:         true,
			wantErrContains: "(exit 2)",
		},
		{
			name:    "pnpm/not-installed-error",
			newAdpt: func() adapters.Adapter { return &PnpmAdapter{} },
			fakes:   execFakes{lookPath: map[string]bool{"pnpm": false}},
			wantErr: true,
		},

		// --- bun (version only) ---
		{
			name:    "bun/normal",
			newAdpt: func() adapters.Adapter { return &BunAdapter{} },
			fakes: execFakes{
				lookPath: map[string]bool{"bun": true},
				cmdArgs:  map[string]fakeResult{"bun": {stdout: "1.0.30"}},
			},
			want: adapters.UpdateInfo{CurrentVersion: "1.0.30", LatestVersion: "1.0.30", UpdateAvailable: false},
		},
		{
			name:    "bun/empty-version-unknown",
			newAdpt: func() adapters.Adapter { return &BunAdapter{} },
			fakes: execFakes{
				lookPath: map[string]bool{"bun": true},
				cmdArgs:  map[string]fakeResult{"bun": {}},
			},
			want: adapters.UpdateInfo{CurrentVersion: "unknown", LatestVersion: "unknown", UpdateAvailable: false},
		},
		{
			name:    "bun/command-fails",
			newAdpt: func() adapters.Adapter { return &BunAdapter{} },
			fakes: execFakes{
				lookPath: map[string]bool{"bun": true},
				cmdArgs:  map[string]fakeResult{"bun": {err: errors.New("bun: command failed")}},
			},
			wantErr: true,
		},
		{
			name:    "bun/not-installed-error",
			newAdpt: func() adapters.Adapter { return &BunAdapter{} },
			fakes:   execFakes{lookPath: map[string]bool{"bun": false}},
			wantErr: true,
		},

		// --- gh (WU2: delegated to the resolving manager's CheckPackage) ---
		// gh is owned on every supported platform, so its Check() delegates to
		// the resolving manager's CheckPackage(pkg) rather than reading its own
		// version. Each row is GOOS-gated because the resolving manager (and
		// thus the package query) differs per platform. The fake keys build the
		// exact manager package-query command the manager adapter runs
		// (apt-cache policy / brew outdated --json / winget upgrade), so a key
		// mismatch is a test failure, never a silent fake miss.
		{
			name:    "gh/not-installed-error",
			newAdpt: func() adapters.Adapter { return &GhAdapter{} },
			fakes:   execFakes{lookPath: map[string]bool{"gh": false}},
			wantErr: true,
		},
		{
			name:    "gh/linux-delegates-apt-available",
			newAdpt: func() adapters.Adapter { return &GhAdapter{} },
			goos:    "linux",
			fakes: execFakes{
				lookPath: map[string]bool{"gh": true, "apt": true},
				shell: map[string]fakeResult{
					aptPolicyCmd("gh", "Installed"): {stdout: "2.45.0"},
					aptPolicyCmd("gh", "Candidate"): {stdout: "2.46.0"},
				},
			},
			want: adapters.UpdateInfo{CurrentVersion: "2.45.0", LatestVersion: "2.46.0", UpdateAvailable: true},
		},
		{
			name:    "gh/linux-delegates-apt-current",
			newAdpt: func() adapters.Adapter { return &GhAdapter{} },
			goos:    "linux",
			fakes: execFakes{
				lookPath: map[string]bool{"gh": true, "apt": true},
				shell: map[string]fakeResult{
					aptPolicyCmd("gh", "Installed"): {stdout: "2.45.0"},
					aptPolicyCmd("gh", "Candidate"): {stdout: "2.45.0"},
				},
			},
			want: adapters.UpdateInfo{CurrentVersion: "2.45.0", LatestVersion: "2.45.0", UpdateAvailable: false},
		},
		{
			name:    "gh/linux-delegates-apt-command-fails",
			newAdpt: func() adapters.Adapter { return &GhAdapter{} },
			goos:    "linux",
			fakes: execFakes{
				lookPath: map[string]bool{"gh": true, "apt": true},
				shell: map[string]fakeResult{
					aptPolicyCmd("gh", "Installed"): {err: errors.New("apt-cache: command not found")},
					aptPolicyCmd("gh", "Candidate"): {err: errors.New("apt-cache: command not found")},
				},
			},
			wantErr:         true,
			wantErrContains: "apt check failed",
		},
		{
			name:    "gh/linux-delegates-pacman-available",
			newAdpt: func() adapters.Adapter { return &GhAdapter{} },
			goos:    "linux",
			fakes: execFakes{
				lookPath: map[string]bool{"gh": true, "apt": false, "pacman": true, "vercmp": true},
				cmdArgs: map[string]fakeResult{
					"pacman -Q github-cli":     {stdout: "github-cli 2.45.0-1"},
					"pacman -Si github-cli":    {stdout: "Repository : extra\nName : github-cli\nVersion : 2.46.0-1\n"},
					"vercmp 2.46.0-1 2.45.0-1": {stdout: "1"},
				},
			},
			want: adapters.UpdateInfo{CurrentVersion: "2.45.0-1", LatestVersion: "2.46.0-1", UpdateAvailable: true},
		},
		{
			name:    "gh/macos-delegates-brew-available",
			newAdpt: func() adapters.Adapter { return &GhAdapter{} },
			goos:    "darwin",
			fakes: execFakes{
				lookPath: map[string]bool{"gh": true, "brew": true},
				cmdArgs: map[string]fakeResult{
					"brew outdated --json": {stdout: `[{"name":"gh","installed_versions":["2.45.0"],"current_version":"2.46.0"}]`},
				},
			},
			want: adapters.UpdateInfo{CurrentVersion: "2.45.0", LatestVersion: "2.46.0", UpdateAvailable: true},
		},
		{
			name:    "gh/macos-delegates-brew-current",
			newAdpt: func() adapters.Adapter { return &GhAdapter{} },
			goos:    "darwin",
			fakes: execFakes{
				lookPath: map[string]bool{"gh": true, "brew": true},
				cmdArgs: map[string]fakeResult{
					"brew outdated --json": {stdout: `[{"name":"gh","installed_versions":["2.45.0"],"current_version":"2.45.0"}]`},
				},
			},
			want: adapters.UpdateInfo{CurrentVersion: "2.45.0", LatestVersion: "2.45.0", UpdateAvailable: false},
		},
		{
			name:    "gh/windows-delegates-winget-available",
			newAdpt: func() adapters.Adapter { return &GhAdapter{} },
			goos:    "windows",
			fakes: execFakes{
				lookPath: map[string]bool{"gh": true, "winget": true},
				cmdArgs: map[string]fakeResult{
					"winget upgrade --accept-source-agreements --disable-interactivity": {stdout: "Name  Id  Version  Available  Source\n------\ngithub-cli  GitHub.cli  2.45.0  2.46.0  winget\n"},
				},
			},
			want: adapters.UpdateInfo{CurrentVersion: "2.45.0", LatestVersion: "2.46.0", UpdateAvailable: true},
		},

		// --- docker (WU2: delegated to the resolving manager's CheckPackage) ---
		{
			name:    "docker/not-installed-error",
			newAdpt: func() adapters.Adapter { return &DockerAdapter{} },
			fakes:   execFakes{lookPath: map[string]bool{"docker": false}},
			wantErr: true,
		},
		{
			name:    "docker/linux-delegates-apt-available",
			newAdpt: func() adapters.Adapter { return &DockerAdapter{} },
			goos:    "linux",
			fakes: execFakes{
				lookPath: map[string]bool{"docker": true, "apt": true},
				shell: map[string]fakeResult{
					aptPolicyCmd("docker-ce", "Installed"): {stdout: "26.1.4"},
					aptPolicyCmd("docker-ce", "Candidate"): {stdout: "26.2.0"},
				},
			},
			want: adapters.UpdateInfo{CurrentVersion: "26.1.4", LatestVersion: "26.2.0", UpdateAvailable: true},
		},
		{
			name:    "docker/linux-delegates-apt-current",
			newAdpt: func() adapters.Adapter { return &DockerAdapter{} },
			goos:    "linux",
			fakes: execFakes{
				lookPath: map[string]bool{"docker": true, "apt": true},
				shell: map[string]fakeResult{
					aptPolicyCmd("docker-ce", "Installed"): {stdout: "26.1.4"},
					aptPolicyCmd("docker-ce", "Candidate"): {stdout: "26.1.4"},
				},
			},
			want: adapters.UpdateInfo{CurrentVersion: "26.1.4", LatestVersion: "26.1.4", UpdateAvailable: false},
		},
		{
			name:    "docker/linux-delegates-pacman-available",
			newAdpt: func() adapters.Adapter { return &DockerAdapter{} },
			goos:    "linux",
			fakes: execFakes{
				lookPath: map[string]bool{"docker": true, "apt": false, "pacman": true, "vercmp": true},
				cmdArgs: map[string]fakeResult{
					"pacman -Q docker":         {stdout: "docker 26.1.4-1"},
					"pacman -Si docker":        {stdout: "Repository : extra\nName : docker\nVersion : 26.2.0-1\n"},
					"vercmp 26.2.0-1 26.1.4-1": {stdout: "1"},
				},
			},
			want: adapters.UpdateInfo{CurrentVersion: "26.1.4-1", LatestVersion: "26.2.0-1", UpdateAvailable: true},
		},
		{
			name:    "docker/macos-delegates-brew-available",
			newAdpt: func() adapters.Adapter { return &DockerAdapter{} },
			goos:    "darwin",
			fakes: execFakes{
				lookPath: map[string]bool{"docker": true, "brew": true},
				cmdArgs: map[string]fakeResult{
					"brew outdated --json": {stdout: `[{"name":"docker","installed_versions":["26.1.4"],"current_version":"26.2.0"}]`},
				},
			},
			want: adapters.UpdateInfo{CurrentVersion: "26.1.4", LatestVersion: "26.2.0", UpdateAvailable: true},
		},
		{
			name:    "docker/windows-delegates-winget-available",
			newAdpt: func() adapters.Adapter { return &DockerAdapter{} },
			goos:    "windows",
			fakes: execFakes{
				lookPath: map[string]bool{"docker": true, "winget": true},
				cmdArgs: map[string]fakeResult{
					"winget upgrade --accept-source-agreements --disable-interactivity": {stdout: "Name  Id  Version  Available  Source\n------\nDocker  Docker.DockerDesktop  26.1.4  26.2.0  winget\n"},
				},
			},
			want: adapters.UpdateInfo{CurrentVersion: "26.1.4", LatestVersion: "26.2.0", UpdateAvailable: true},
		},

		// --- go (WU2: delegated when owned, standalone on linux) ---
		// go is owned only on macOS (brew) and Windows (winget); on Linux it has
		// no resolving owner, so Check() reads its own `go version` (standalone
		// manual binary path, matching its Update()).
		{
			name:    "go/not-installed-error",
			newAdpt: func() adapters.Adapter { return &GoAdapter{} },
			fakes:   execFakes{lookPath: map[string]bool{"go": false}},
			wantErr: true,
		},
		{
			name:    "go/linux-standalone-normal",
			newAdpt: func() adapters.Adapter { return &GoAdapter{} },
			goos:    "linux",
			fakes: execFakes{
				lookPath: map[string]bool{"go": true},
				cmdArgs:  map[string]fakeResult{"go": {stdout: "go version go1.22.0 linux/amd64"}},
			},
			want: adapters.UpdateInfo{CurrentVersion: "1.22.0", LatestVersion: "1.22.0", UpdateAvailable: false},
		},
		{
			name:    "go/linux-standalone-update-available",
			newAdpt: func() adapters.Adapter { return &GoAdapter{} },
			goos:    "linux",
			fakes: execFakes{
				lookPath:     map[string]bool{"go": true},
				cmdArgs:      map[string]fakeResult{"go": {stdout: "go version go1.22.0 linux/amd64"}},
				goDevVersion: "go1.27.1\ntime 2026-08-28T16:20:06Z",
			},
			want: adapters.UpdateInfo{CurrentVersion: "1.22.0", LatestVersion: "1.27.1", UpdateAvailable: true},
		},
		{
			name:    "go/linux-standalone-network-error-surfaces",
			newAdpt: func() adapters.Adapter { return &GoAdapter{} },
			goos:    "linux",
			fakes: execFakes{
				lookPath:        map[string]bool{"go": true},
				cmdArgs:         map[string]fakeResult{"go": {stdout: "go version go1.22.0 linux/amd64"}},
				goDevVersionErr: errors.New("network unreachable"),
			},
			wantErr:         true,
			wantErrContains: "go latest version check failed",
		},
		{
			name:    "go/linux-standalone-already-latest",
			newAdpt: func() adapters.Adapter { return &GoAdapter{} },
			goos:    "linux",
			fakes: execFakes{
				lookPath:     map[string]bool{"go": true},
				cmdArgs:      map[string]fakeResult{"go": {stdout: "go version go1.27.1 linux/amd64"}},
				goDevVersion: "go1.27.1\ntime 2026-08-28T16:20:06Z",
			},
			want: adapters.UpdateInfo{CurrentVersion: "1.27.1", LatestVersion: "1.27.1", UpdateAvailable: false},
		},
		{
			name:    "go/linux-apt-delegation-available",
			newAdpt: func() adapters.Adapter { return &GoAdapter{} },
			goos:    "linux",
			fakes: execFakes{
				goBinaryPath: "/usr/bin/go",
				lookPath:     map[string]bool{"go": true, "apt": true},
				shell: map[string]fakeResult{
					aptPolicyCmd("golang-go", "Installed"): {stdout: "1.22.0"},
					aptPolicyCmd("golang-go", "Candidate"): {stdout: "1.23.0"},
				},
			},
			want: adapters.UpdateInfo{CurrentVersion: "1.22.0", LatestVersion: "1.23.0", UpdateAvailable: true},
		},
		{
			name:    "go/linux-pacman-delegation-available",
			newAdpt: func() adapters.Adapter { return &GoAdapter{} },
			goos:    "linux",
			fakes: execFakes{
				goBinaryPath: "/usr/bin/go",
				lookPath:     map[string]bool{"go": true, "pacman": true},
				shell: map[string]fakeResult{
					"bash -o pipefail -c 'pacman -Q go 2>/dev/null | awk \"{print \\$2}\"'":                                   {stdout: "1.22.0-1"},
					"bash -o pipefail -c 'pacman -Si go 2>/dev/null | grep -E \"^Version\" | head -1 | awk \"{print \\$3}\"'": {stdout: "1.23.0-1"},
				},
			},
			want: adapters.UpdateInfo{CurrentVersion: "1.22.0-1", LatestVersion: "1.23.0-1", UpdateAvailable: true},
		},
		{
			name:    "go/macos-delegates-brew-available",
			newAdpt: func() adapters.Adapter { return &GoAdapter{} },
			goos:    "darwin",
			fakes: execFakes{
				lookPath: map[string]bool{"go": true, "brew": true},
				cmdArgs: map[string]fakeResult{
					"brew outdated --json": {stdout: `[{"name":"go","installed_versions":["1.21.0"],"current_version":"1.22.0"}]`},
				},
			},
			want: adapters.UpdateInfo{CurrentVersion: "1.21.0", LatestVersion: "1.22.0", UpdateAvailable: true},
		},
		{
			name:    "go/windows-delegates-winget-available",
			newAdpt: func() adapters.Adapter { return &GoAdapter{} },
			goos:    "windows",
			fakes: execFakes{
				lookPath: map[string]bool{"go": true, "winget": true},
				cmdArgs: map[string]fakeResult{
					"winget upgrade --accept-source-agreements --disable-interactivity": {stdout: "Name  Id  Version  Available  Source\n------\nGo  GoLang.Go  1.21.0  1.22.0  winget\n"},
				},
			},
			want: adapters.UpdateInfo{CurrentVersion: "1.21.0", LatestVersion: "1.22.0", UpdateAvailable: true},
		},

		// --- opencode (version extraction) ---
		{
			name:    "opencode/normal",
			newAdpt: func() adapters.Adapter { return &OpenCodeAdapter{} },
			fakes: execFakes{
				lookPath: map[string]bool{"opencode": true},
				cmdArgs:  map[string]fakeResult{"opencode": {stdout: "opencode v0.3.6"}},
			},
			want: adapters.UpdateInfo{CurrentVersion: "v0.3.6", LatestVersion: "v0.3.6", UpdateAvailable: false},
		},
		{
			name:    "opencode/update-available",
			newAdpt: func() adapters.Adapter { return &OpenCodeAdapter{} },
			fakes: execFakes{
				lookPath:    map[string]bool{"opencode": true},
				cmdArgs:     map[string]fakeResult{"opencode": {stdout: "opencode v0.3.6"}},
				opencodeTag: "v1.18.31",
			},
			want: adapters.UpdateInfo{CurrentVersion: "v0.3.6", LatestVersion: "v1.18.31", UpdateAvailable: true},
		},
		{
			name:    "opencode/already-latest",
			newAdpt: func() adapters.Adapter { return &OpenCodeAdapter{} },
			fakes: execFakes{
				lookPath:    map[string]bool{"opencode": true},
				cmdArgs:     map[string]fakeResult{"opencode": {stdout: "opencode v1.18.31"}},
				opencodeTag: "v1.18.31",
			},
			want: adapters.UpdateInfo{CurrentVersion: "v1.18.31", LatestVersion: "v1.18.31", UpdateAvailable: false},
		},
		{
			name:    "opencode/network-error-surfaces",
			newAdpt: func() adapters.Adapter { return &OpenCodeAdapter{} },
			fakes: execFakes{
				lookPath:       map[string]bool{"opencode": true},
				cmdArgs:        map[string]fakeResult{"opencode": {stdout: "opencode v0.3.6"}},
				opencodeTagErr: errors.New("network unreachable"),
			},
			wantErr:         true,
			wantErrContains: "opencode latest version check failed",
		},
		{
			name:    "opencode/empty-output",
			newAdpt: func() adapters.Adapter { return &OpenCodeAdapter{} },
			fakes: execFakes{
				lookPath: map[string]bool{"opencode": true},
				cmdArgs:  map[string]fakeResult{"opencode": {}},
			},
			want: adapters.UpdateInfo{CurrentVersion: "", LatestVersion: "", UpdateAvailable: false},
		},
		{
			name:    "opencode/not-installed-error",
			newAdpt: func() adapters.Adapter { return &OpenCodeAdapter{} },
			fakes:   execFakes{lookPath: map[string]bool{"opencode": false}},
			wantErr: true,
		},

		// --- winget (self-only: version + own-row parse from `winget upgrade`) ---
		// The self row identifies Windows Package Manager by its manifest Id
		// (Microsoft.AppInstaller). The winget update key is guarded with
		// failIfRun so a Check() that (incorrectly) runs the mutating
		// self-update command fails loudly (mirrors the brew Check guard).
		{
			name:    "winget/update-available",
			newAdpt: func() adapters.Adapter { return &WingetAdapter{} },
			fakes: execFakes{
				lookPath: map[string]bool{"winget": true},
				cmdArgs: map[string]fakeResult{
					"winget --version": {stdout: "v1.8.2301"},
					"winget upgrade --accept-source-agreements --disable-interactivity": {stdout: "winget  Microsoft.AppInstaller  v1.8.2301  v1.8.2311  winget\n"},
				},
				shell: map[string]fakeResult{wingetUpdateCmd: failIfRun},
			},
			want: adapters.UpdateInfo{CurrentVersion: "v1.8.2301", LatestVersion: "v1.8.2311", UpdateAvailable: true},
		},
		{
			name:    "winget/old-version-no-row",
			newAdpt: func() adapters.Adapter { return &WingetAdapter{} },
			fakes: execFakes{
				lookPath: map[string]bool{"winget": true},
				cmdArgs: map[string]fakeResult{
					"winget --version": {stdout: "v1.4.0"},
					"winget upgrade --accept-source-agreements --disable-interactivity": {stdout: ""},
				},
				shell: map[string]fakeResult{wingetUpdateCmd: failIfRun},
			},
			want: adapters.UpdateInfo{CurrentVersion: "v1.4.0", LatestVersion: "v1.4.0", UpdateAvailable: false},
		},
		{
			name:    "winget/upgrade-command-fails",
			newAdpt: func() adapters.Adapter { return &WingetAdapter{} },
			fakes: execFakes{
				lookPath: map[string]bool{"winget": true},
				cmdArgs: map[string]fakeResult{
					"winget --version": {stdout: "v1.8.2301"},
					"winget upgrade --accept-source-agreements --disable-interactivity": {err: context.DeadlineExceeded},
				},
				shell: map[string]fakeResult{wingetUpdateCmd: failIfRun},
			},
			wantErr: true,
		},
		{
			name:    "winget/not-installed-error",
			newAdpt: func() adapters.Adapter { return &WingetAdapter{} },
			fakes:   execFakes{lookPath: map[string]bool{"winget": false}},
			wantErr: true,
		},

		// --- scoop (self-only: parse `scoop status` own row) ---
		// The self row anchors on the scoop tool-name field (Installed /
		// Latest after it). The scoop update key is guarded with failIfRun
		// so a Check() that (incorrectly) runs the mutating self-update
		// command fails loudly (mirrors the brew/winget Check guards).
		{
			name:    "scoop/update-available",
			newAdpt: func() adapters.Adapter { return &ScoopAdapter{} },
			fakes: execFakes{
				lookPath: map[string]bool{"scoop": true},
				cmdArgs: map[string]fakeResult{
					"scoop status": {stdout: "Name       Installed  Latest\n----       ---------  ------\nscoop      1.0.0      1.2.0\n"},
				},
				shell: map[string]fakeResult{scoopUpdateCmd: failIfRun},
			},
			want: adapters.UpdateInfo{CurrentVersion: "1.0.0", LatestVersion: "1.2.0", UpdateAvailable: true},
		},
		{
			name:    "scoop/no-own-row-current-only",
			newAdpt: func() adapters.Adapter { return &ScoopAdapter{} },
			fakes: execFakes{
				lookPath: map[string]bool{"scoop": true},
				cmdArgs: map[string]fakeResult{
					"scoop status": {stdout: "Name       Installed  Latest\n----       ---------  ------\nfoo        1.0.0      1.2.0\n"},
				},
				shell: map[string]fakeResult{scoopUpdateCmd: failIfRun},
			},
			want: adapters.UpdateInfo{CurrentVersion: "unknown", LatestVersion: "unknown", UpdateAvailable: false},
		},
		{
			name:    "scoop/empty-status-output-current-only",
			newAdpt: func() adapters.Adapter { return &ScoopAdapter{} },
			fakes: execFakes{
				lookPath: map[string]bool{"scoop": true},
				cmdArgs:  map[string]fakeResult{"scoop status": {}},
				shell:    map[string]fakeResult{scoopUpdateCmd: failIfRun},
			},
			want: adapters.UpdateInfo{CurrentVersion: "unknown", LatestVersion: "unknown", UpdateAvailable: false},
		},
		{
			name:    "scoop/not-installed-error",
			newAdpt: func() adapters.Adapter { return &ScoopAdapter{} },
			fakes:   execFakes{lookPath: map[string]bool{"scoop": false}},
			wantErr: true,
		},

		// --- nvm (env-driven detect + shell version parsing) ---
		{
			name:    "nvm/update-available",
			newAdpt: func() adapters.Adapter { return &NVMAdapter{} },
			setup:   nvmInstalledSetup,
			fakes: execFakes{
				shell: map[string]fakeResult{
					nvmCheckCmd: {stdout: "CUR=v20.11.0\nv22.0.0"},
				},
			},
			want: adapters.UpdateInfo{CurrentVersion: "v20.11.0", LatestVersion: "v22.0.0", UpdateAvailable: true},
		},
		{
			name:    "nvm/empty-current-unknown",
			newAdpt: func() adapters.Adapter { return &NVMAdapter{} },
			setup:   nvmInstalledSetup,
			fakes: execFakes{
				shell: map[string]fakeResult{
					nvmCheckCmd: {stdout: "CUR=\nv22.0.0"},
				},
			},
			want: adapters.UpdateInfo{CurrentVersion: "unknown", LatestVersion: "v22.0.0", UpdateAvailable: false},
		},
		{
			name:    "nvm/same-version",
			newAdpt: func() adapters.Adapter { return &NVMAdapter{} },
			setup:   nvmInstalledSetup,
			fakes: execFakes{
				shell: map[string]fakeResult{
					nvmCheckCmd: {stdout: "CUR=v20.11.0\nv20.11.0"},
				},
			},
			want: adapters.UpdateInfo{CurrentVersion: "v20.11.0", LatestVersion: "v20.11.0", UpdateAvailable: false},
		},
		// S2 D7: newer current must NOT be reported as an update (no phantom
		// downgrade) — semver comparison, not string inequality.
		{
			name:    "nvm/newer-current-no-downgrade",
			newAdpt: func() adapters.Adapter { return &NVMAdapter{} },
			setup:   nvmInstalledSetup,
			fakes: execFakes{
				shell: map[string]fakeResult{
					nvmCheckCmd: {stdout: "CUR=v26.7.0\nv24.19.0"},
				},
			},
			want: adapters.UpdateInfo{CurrentVersion: "v26.7.0", LatestVersion: "v24.19.0", UpdateAvailable: false},
		},
		// S2 D7: equal versions with/without the v prefix parse to the same
		// version — no update.
		{
			name:    "nvm/equal-versions-v-prefix-tolerated",
			newAdpt: func() adapters.Adapter { return &NVMAdapter{} },
			setup:   nvmInstalledSetup,
			fakes: execFakes{
				shell: map[string]fakeResult{
					nvmCheckCmd: {stdout: "CUR=v20.11.0\n20.11.0"},
				},
			},
			want: adapters.UpdateInfo{CurrentVersion: "v20.11.0", LatestVersion: "20.11.0", UpdateAvailable: false},
		},
		// S2 D7: an unparseable latest (nvm ls-remote alias like "stable")
		// is unknown — false, no error (adapter Unparseable scenario).
		{
			name:    "nvm/unparseable-stable-no-error",
			newAdpt: func() adapters.Adapter { return &NVMAdapter{} },
			setup:   nvmInstalledSetup,
			fakes: execFakes{
				shell: map[string]fakeResult{
					nvmCheckCmd: {stdout: "CUR=v26.7.0\nstable"},
				},
			},
			want: adapters.UpdateInfo{CurrentVersion: "v26.7.0", LatestVersion: "stable", UpdateAvailable: false},
		},
		// S2 D7: a dev-ish current parses as Dev → fail-closed false.
		{
			name:    "nvm/current-dev-no-update",
			newAdpt: func() adapters.Adapter { return &NVMAdapter{} },
			setup:   nvmInstalledSetup,
			fakes: execFakes{
				shell: map[string]fakeResult{
					nvmCheckCmd: {stdout: "CUR=dev\nv22.0.0"},
				},
			},
			want: adapters.UpdateInfo{CurrentVersion: "dev", LatestVersion: "v22.0.0", UpdateAvailable: false},
		},
		// Multi-LTS: ls-remote ends with an alias line ("lts/* -> lts/jod").
		// The latest version must come from the last real vX.Y.Z line, not the
		// alias line — otherwise a real update is silently missed (regression
		// guard for the tail -1 | awk extraction).
		{
			name:    "nvm/multi-lts-alias-line",
			newAdpt: func() adapters.Adapter { return &NVMAdapter{} },
			setup:   nvmInstalledSetup,
			fakes: execFakes{
				shell: map[string]fakeResult{
					nvmCheckCmd: {stdout: "CUR=v20.11.0\nv22.3.0"},
				},
			},
			want: adapters.UpdateInfo{CurrentVersion: "v20.11.0", LatestVersion: "v22.3.0", UpdateAvailable: true},
		},
		{
			name:    "nvm/command-fails",
			newAdpt: func() adapters.Adapter { return &NVMAdapter{} },
			setup:   nvmInstalledSetup,
			fakes: execFakes{
				shell: map[string]fakeResult{
					nvmCheckCmd: {err: errors.New("nvm: command not found")},
				},
			},
			wantErr:         true,
			wantErrContains: "nvm check failed",
		},
		{
			name:            "nvm/not-installed-error",
			newAdpt:         func() adapters.Adapter { return &NVMAdapter{} },
			setup:           nvmMissingSetup,
			fakes:           execFakes{},
			wantErr:         true,
			wantErrContains: "nvm is not installed",
		},

		// --- uv (dual-scope: self update + tool list) ---
		{
			name:    "uv/self-update-available",
			newAdpt: func() adapters.Adapter { return &UvAdapter{} },
			fakes: execFakes{
				lookPath: map[string]bool{"uv": true},
				cmdArgs: map[string]fakeResult{
					"uv":                       {stdout: "uv 0.5.0 (085c7b399 2024-12-16)"},
					"uv --version":             {stdout: "uv 0.5.0 (085c7b399 2024-12-16)"},
					"uv self update --dry-run": {stdout: "Would update uv from 0.5.0 to 0.5.11"},
					"uv tool list --outdated":  {stdout: "No outdated tools"},
				},
			},
			want: adapters.UpdateInfo{CurrentVersion: "0.5.0", LatestVersion: "0.5.11", UpdateAvailable: true},
		},
		{
			name:    "uv/tools-outdated",
			newAdpt: func() adapters.Adapter { return &UvAdapter{} },
			fakes: execFakes{
				lookPath: map[string]bool{"uv": true},
				cmdArgs: map[string]fakeResult{
					"uv":                       {stdout: "uv 0.5.11"},
					"uv --version":             {stdout: "uv 0.5.11"},
					"uv self update --dry-run": {stdout: "uv is already up to date"},
					"uv tool list --outdated":  {stdout: "ruff v0.8.0 (latest: v0.9.0)"},
				},
			},
			want: adapters.UpdateInfo{CurrentVersion: "0.5.11", LatestVersion: "0.5.11", UpdateAvailable: true},
		},
		{
			name:    "uv/tool-update-available",
			newAdpt: func() adapters.Adapter { return &UvAdapter{} },
			fakes: execFakes{
				lookPath: map[string]bool{"uv": true},
				cmdArgs: map[string]fakeResult{
					"uv":                       {stdout: "uv 0.5.11"},
					"uv --version":             {stdout: "uv 0.5.11"},
					"uv self update --dry-run": {stdout: "uv is already up to date"},
					"uv tool list --outdated":  {stdout: "ruff v0.8.0 (latest: v0.9.0)"},
				},
			},
			want: adapters.UpdateInfo{CurrentVersion: "0.5.11", LatestVersion: "0.5.11", UpdateAvailable: true},
		},
		{
			name:    "uv/both-available",
			newAdpt: func() adapters.Adapter { return &UvAdapter{} },
			fakes: execFakes{
				lookPath: map[string]bool{"uv": true},
				cmdArgs: map[string]fakeResult{
					"uv":                       {stdout: "uv 0.5.0 (085c7b399 2024-12-16)"},
					"uv --version":             {stdout: "uv 0.5.0 (085c7b399 2024-12-16)"},
					"uv self update --dry-run": {stdout: "Would update uv from 0.5.0 to 0.5.11"},
					"uv tool list --outdated":  {stdout: "ruff v0.8.0 (latest: v0.9.0)"},
				},
			},
			want: adapters.UpdateInfo{CurrentVersion: "0.5.0", LatestVersion: "0.5.11", UpdateAvailable: true},
		},
		{
			name:    "uv/all-clean",
			newAdpt: func() adapters.Adapter { return &UvAdapter{} },
			fakes: execFakes{
				lookPath: map[string]bool{"uv": true},
				cmdArgs: map[string]fakeResult{
					"uv":                       {stdout: "uv 0.5.11"},
					"uv --version":             {stdout: "uv 0.5.11"},
					"uv self update --dry-run": {stdout: "uv is already up to date"},
					"uv tool list --outdated":  {stdout: "No outdated tools"},
				},
			},
			want: adapters.UpdateInfo{CurrentVersion: "0.5.11", LatestVersion: "0.5.11", UpdateAvailable: false},
		},
		{
			name:    "uv/up-to-date",
			newAdpt: func() adapters.Adapter { return &UvAdapter{} },
			fakes: execFakes{
				lookPath: map[string]bool{"uv": true},
				cmdArgs: map[string]fakeResult{
					"uv":                       {stdout: "uv 0.5.11"},
					"uv --version":             {stdout: "uv 0.5.11"},
					"uv self update --dry-run": {stdout: "uv is already up to date"},
					"uv tool list --outdated":  {stdout: "No outdated tools"},
				},
			},
			want: adapters.UpdateInfo{CurrentVersion: "0.5.11", LatestVersion: "0.5.11", UpdateAvailable: false},
		},
		{
			name:    "uv/no-tools-installed",
			newAdpt: func() adapters.Adapter { return &UvAdapter{} },
			fakes: execFakes{
				lookPath: map[string]bool{"uv": true},
				cmdArgs: map[string]fakeResult{
					"uv":                       {stdout: "uv 0.5.11"},
					"uv --version":             {stdout: "uv 0.5.11"},
					"uv self update --dry-run": {stdout: "uv is already up to date"},
					"uv tool list --outdated":  {stdout: "No tools installed"},
				},
			},
			want: adapters.UpdateInfo{CurrentVersion: "0.5.11", LatestVersion: "0.5.11", UpdateAvailable: false},
		},
		{
			name:    "uv/external-manager-bypass-no-outdated",
			newAdpt: func() adapters.Adapter { return &UvAdapter{} },
			fakes: execFakes{
				lookPath: map[string]bool{"uv": true},
				cmdArgs: map[string]fakeResult{
					"uv":                       {stdout: "uv 0.5.11"},
					"uv --version":             {stdout: "uv 0.5.11"},
					"uv self update --dry-run": {stderr: "error: uv was installed through an external package manager. Please use that package manager to update uv.", err: errors.New("sentinel")},
					"uv tool list --outdated":  {stdout: "No tools installed"},
				},
			},
			exitCode: &two,
			want:     adapters.UpdateInfo{CurrentVersion: "0.5.11", LatestVersion: "0.5.11", UpdateAvailable: false},
		},
		{
			name:    "uv/external-manager-bypass-no-updates",
			newAdpt: func() adapters.Adapter { return &UvAdapter{} },
			fakes: execFakes{
				lookPath: map[string]bool{"uv": true},
				cmdArgs: map[string]fakeResult{
					"uv":                       {stdout: "uv 0.5.11"},
					"uv --version":             {stdout: "uv 0.5.11"},
					"uv self update --dry-run": {stderr: "error: uv was installed through an external package manager. Please use that package manager to update uv.", err: errors.New("sentinel")},
					"uv tool list --outdated":  {stdout: "No outdated tools"},
				},
			},
			exitCode: &two,
			want:     adapters.UpdateInfo{CurrentVersion: "0.5.11", LatestVersion: "0.5.11", UpdateAvailable: false},
		},
		{
			name:    "uv/external-manager-bypass-with-outdated-tools",
			newAdpt: func() adapters.Adapter { return &UvAdapter{} },
			fakes: execFakes{
				lookPath: map[string]bool{"uv": true},
				cmdArgs: map[string]fakeResult{
					"uv":                       {stdout: "uv 0.5.11"},
					"uv --version":             {stdout: "uv 0.5.11"},
					"uv self update --dry-run": {stderr: "error: uv was installed through an external package manager. Please use that package manager to update uv.", err: errors.New("sentinel")},
					"uv tool list --outdated":  {stdout: "black v24.1.0 (latest: v24.2.0)"},
				},
			},
			exitCode: &two,
			want:     adapters.UpdateInfo{CurrentVersion: "0.5.11", LatestVersion: "0.5.11", UpdateAvailable: true},
		},
		{
			name:    "uv/external-manager-bypass-with-tool-updates",
			newAdpt: func() adapters.Adapter { return &UvAdapter{} },
			fakes: execFakes{
				lookPath: map[string]bool{"uv": true},
				cmdArgs: map[string]fakeResult{
					"uv":                       {stdout: "uv 0.5.11"},
					"uv --version":             {stdout: "uv 0.5.11"},
					"uv self update --dry-run": {stderr: "error: uv was installed through an external package manager. Please use that package manager to update uv.", err: errors.New("sentinel")},
					"uv tool list --outdated":  {stdout: "black v24.1.0 (latest: v24.2.0)"},
				},
			},
			exitCode: &two,
			want:     adapters.UpdateInfo{CurrentVersion: "0.5.11", LatestVersion: "0.5.11", UpdateAvailable: true},
		},
		{
			name:    "uv/unexpected-self-update-error",
			newAdpt: func() adapters.Adapter { return &UvAdapter{} },
			fakes: execFakes{
				lookPath: map[string]bool{"uv": true},
				cmdArgs: map[string]fakeResult{
					"uv":                       {stdout: "uv 0.5.11"},
					"uv --version":             {stdout: "uv 0.5.11"},
					"uv self update --dry-run": {stderr: "network timeout", err: errors.New("sentinel")},
					"uv tool list --outdated":  {stdout: "No outdated tools"},
				},
			},
			exitCode:        &one,
			wantErr:         true,
			wantErrContains: "(exit 1)",
		},
		{
			name:    "uv/self-update-other-nonzero-fails",
			newAdpt: func() adapters.Adapter { return &UvAdapter{} },
			fakes: execFakes{
				lookPath: map[string]bool{"uv": true},
				cmdArgs: map[string]fakeResult{
					"uv":                       {stdout: "uv 0.5.11"},
					"uv --version":             {stdout: "uv 0.5.11"},
					"uv self update --dry-run": {stderr: "network timeout", err: errors.New("sentinel")},
					"uv tool list --outdated":  {stdout: "No outdated tools"},
				},
			},
			exitCode:        &one,
			wantErr:         true,
			wantErrContains: "(exit 1)",
		},
		{
			name:    "uv/tool-list-command-fails",
			newAdpt: func() adapters.Adapter { return &UvAdapter{} },
			fakes: execFakes{
				lookPath: map[string]bool{"uv": true},
				cmdArgs: map[string]fakeResult{
					"uv":                       {stdout: "uv 0.5.11"},
					"uv --version":             {stdout: "uv 0.5.11"},
					"uv self update --dry-run": {stdout: "uv is already up to date"},
					"uv tool list --outdated":  {stderr: "failed to parse receipts", err: errors.New("sentinel")},
				},
			},
			exitCode:        &one,
			wantErr:         true,
			wantErrContains: "(exit 1)",
		},
		{
			name:            "uv/not-installed",
			newAdpt:         func() adapters.Adapter { return &UvAdapter{} },
			fakes:           execFakes{lookPath: map[string]bool{"uv": false}},
			wantErr:         true,
			wantErrContains: "uv is not installed",
		},
		{
			name:            "uv/not-installed-error",
			newAdpt:         func() adapters.Adapter { return &UvAdapter{} },
			fakes:           execFakes{lookPath: map[string]bool{"uv": false}},
			wantErr:         true,
			wantErrContains: "uv is not installed",
		},
		{
			name:    "uv/empty-version-unknown",
			newAdpt: func() adapters.Adapter { return &UvAdapter{} },
			fakes: execFakes{
				lookPath: map[string]bool{"uv": true},
				cmdArgs: map[string]fakeResult{
					"uv":                       {stdout: ""},
					"uv --version":             {stdout: ""},
					"uv self update --dry-run": {stdout: "uv is already up to date"},
					"uv tool list --outdated":  {stdout: "No outdated tools"},
				},
			},
			want: adapters.UpdateInfo{CurrentVersion: "unknown", LatestVersion: "unknown", UpdateAvailable: false},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.setup != nil {
				tt.setup(t)
			}
			if tt.goos != "" {
				tt.fakes.goos = tt.goos
			}
			setExecFakes(t, tt.fakes)
			if tt.exitCode != nil {
				if runtime.GOOS == "windows" {
					t.Skip("exit-code rows run a real sh child")
				}
				realErr := exitErrFromChild(t, *tt.exitCode)
				for key, r := range tt.fakes.shell {
					if r.err != nil {
						r.err = realErr
						tt.fakes.shell[key] = r
					}
				}
				for key, r := range tt.fakes.cmdArgs {
					if r.err != nil {
						r.err = realErr
						tt.fakes.cmdArgs[key] = r
					}
				}
			}

			got, err := tt.newAdpt().Check(context.Background())
			if tt.wantErr {
				if err == nil {
					t.Fatal("Check() error = nil, want error")
				}
				if tt.wantErrContains != "" && !strings.Contains(err.Error(), tt.wantErrContains) {
					t.Errorf("Check() error = %q, want contains %q", err, tt.wantErrContains)
				}
				if strings.Contains(tt.wantErrContains, "is not installed") && !errors.Is(err, adapters.ErrNotInstalled) {
					t.Errorf("Check() error = %v, want errors.Is(err, adapters.ErrNotInstalled)", err)
				}
				if tt.wantDeadline && !errors.Is(err, context.DeadlineExceeded) {
					t.Errorf("Check() error = %v, want errors.Is(err, context.DeadlineExceeded)", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("Check() unexpected error: %v", err)
			}
			if got != tt.want {
				t.Errorf("Check() = %+v, want %+v", got, tt.want)
			}
		})
	}
}

var (
	one = 1
	two = 2
)

// checkPackageCase is one table row for CheckPackage(): fakes drive the exec
// seam and pkg supplies the package name under the manager.
type checkPackageCase struct {
	name    string
	checker adapters.PackageChecker
	pkg     string
	fakes   execFakes
	want    adapters.UpdateInfo
	wantErr bool
	// wantErrContains, when set with wantErr, requires the error message to
	// contain the substring (structured tool/operation failure).
	wantErrContains string
}

// TestCheckPackage covers the WU2 manager-level package-availability check
// (design D2): apt/brew/winget each implement CheckPackage(pkg) by querying
// the package system for a specific owned package (apt-cache policy / brew
// outdated --json / winget upgrade), NOT the manager's own self check. Every
// row is hermetic — setExecFakes swaps the exec seam, no real subprocess runs.
func TestCheckPackage(t *testing.T) {
	tests := []checkPackageCase{
		// --- apt: apt-cache policy <pkg> Installed vs Candidate ---
		{
			name:    "apt/available",
			checker: &AptAdapter{},
			pkg:     "gh",
			fakes: execFakes{
				lookPath: map[string]bool{"apt": true},
				shell: map[string]fakeResult{
					aptPolicyCmd("gh", "Installed"): {stdout: "2.45.0"},
					aptPolicyCmd("gh", "Candidate"): {stdout: "2.46.0"},
				},
			},
			want: adapters.UpdateInfo{CurrentVersion: "2.45.0", LatestVersion: "2.46.0", UpdateAvailable: true},
		},
		{
			name:    "apt/current",
			checker: &AptAdapter{},
			pkg:     "docker-ce",
			fakes: execFakes{
				lookPath: map[string]bool{"apt": true},
				shell: map[string]fakeResult{
					aptPolicyCmd("docker-ce", "Installed"): {stdout: "26.1.4"},
					aptPolicyCmd("docker-ce", "Candidate"): {stdout: "26.1.4"},
				},
			},
			want: adapters.UpdateInfo{CurrentVersion: "26.1.4", LatestVersion: "26.1.4", UpdateAvailable: false},
		},
		{
			name:    "apt/not-installed-none",
			checker: &AptAdapter{},
			pkg:     "gh",
			fakes: execFakes{
				lookPath: map[string]bool{"apt": true},
				shell: map[string]fakeResult{
					aptPolicyCmd("gh", "Installed"): {stdout: "(none)"},
					aptPolicyCmd("gh", "Candidate"): {stdout: "2.46.0"},
				},
			},
			want: adapters.UpdateInfo{CurrentVersion: "unknown", LatestVersion: "2.46.0", UpdateAvailable: false},
		},
		{
			name:    "apt/command-fails",
			checker: &AptAdapter{},
			pkg:     "gh",
			fakes: execFakes{
				lookPath: map[string]bool{"apt": true},
				shell: map[string]fakeResult{
					aptPolicyCmd("gh", "Installed"): {err: errors.New("apt-cache: command not found")},
					aptPolicyCmd("gh", "Candidate"): {err: errors.New("apt-cache: command not found")},
				},
			},
			wantErr:         true,
			wantErrContains: "apt check failed",
		},

		// --- brew: brew outdated --json <pkg> current vs latest ---
		{
			name:    "brew/available",
			checker: &BrewAdapter{},
			pkg:     "gh",
			fakes: execFakes{
				lookPath: map[string]bool{"brew": true},
				cmdArgs: map[string]fakeResult{
					"brew outdated --json": {stdout: `[{"name":"gh","installed_versions":["2.45.0"],"current_version":"2.46.0"}]`},
				},
			},
			want: adapters.UpdateInfo{CurrentVersion: "2.45.0", LatestVersion: "2.46.0", UpdateAvailable: true},
		},
		{
			name:    "brew/current-empty",
			checker: &BrewAdapter{},
			pkg:     "gh",
			fakes: execFakes{
				lookPath: map[string]bool{"brew": true},
				cmdArgs: map[string]fakeResult{
					"brew outdated --json": {stdout: `[]`},
				},
			},
			want: adapters.UpdateInfo{CurrentVersion: "", LatestVersion: "", UpdateAvailable: false},
		},
		{
			name:    "brew/command-fails",
			checker: &BrewAdapter{},
			pkg:     "gh",
			fakes: execFakes{
				lookPath: map[string]bool{"brew": true},
				cmdArgs: map[string]fakeResult{
					"brew outdated --json": {err: errors.New("brew: network error")},
				},
			},
			wantErr:         true,
			wantErrContains: "brew check failed",
		},

		// --- winget: no-argument `winget upgrade` listing own row (generalized) ---
		{
			name:    "winget/available",
			checker: &WingetAdapter{},
			pkg:     "gh",
			fakes: execFakes{
				lookPath: map[string]bool{"winget": true},
				cmdArgs: map[string]fakeResult{
					"winget upgrade --accept-source-agreements --disable-interactivity": {stdout: "Name  Id  Version  Available  Source\n------\ngithub-cli  gh  2.45.0  2.46.0  winget\n"},
				},
			},
			want: adapters.UpdateInfo{CurrentVersion: "2.45.0", LatestVersion: "2.46.0", UpdateAvailable: true},
		},
		{
			name:    "winget/current",
			checker: &WingetAdapter{},
			pkg:     "gh",
			fakes: execFakes{
				lookPath: map[string]bool{"winget": true},
				cmdArgs: map[string]fakeResult{
					"winget upgrade --accept-source-agreements --disable-interactivity": {stdout: "Name  Id  Version  Available  Source\n------\nfoo  Baz.Corp.App  1.0.0  2.0.0  winget\n"},
				},
			},
			want: adapters.UpdateInfo{CurrentVersion: "", LatestVersion: "", UpdateAvailable: false},
		},
		{
			name:    "winget/empty-output",
			checker: &WingetAdapter{},
			pkg:     "gh",
			fakes: execFakes{
				lookPath: map[string]bool{"winget": true},
				cmdArgs: map[string]fakeResult{
					"winget upgrade --accept-source-agreements --disable-interactivity": {stdout: ""},
				},
			},
			want: adapters.UpdateInfo{CurrentVersion: "", LatestVersion: "", UpdateAvailable: false},
		},

		// --- pacman: pacman -Q vs pacman -Si Installed vs Candidate ---
		{
			name:    "pacman/available",
			checker: &PacmanAdapter{},
			pkg:     "ripgrep",
			fakes: execFakes{
				lookPath: map[string]bool{"pacman": true, "vercmp": true},
				shell: map[string]fakeResult{
					pacmanInstalledQueryCmd("ripgrep"): {stdout: "14.1.0-1"},
					pacmanCandidateQueryCmd("ripgrep"): {stdout: "14.1.1-1"},
				},
				cmdArgs: map[string]fakeResult{
					"vercmp 14.1.1-1 14.1.0-1": {stdout: "1"},
				},
			},
			want: adapters.UpdateInfo{CurrentVersion: "14.1.0-1", LatestVersion: "14.1.1-1", UpdateAvailable: true},
		},
		{
			name:    "pacman/current",
			checker: &PacmanAdapter{},
			pkg:     "ripgrep",
			fakes: execFakes{
				lookPath: map[string]bool{"pacman": true, "vercmp": true},
				shell: map[string]fakeResult{
					pacmanInstalledQueryCmd("ripgrep"): {stdout: "14.1.1-1"},
					pacmanCandidateQueryCmd("ripgrep"): {stdout: "14.1.1-1"},
				},
			},
			want: adapters.UpdateInfo{CurrentVersion: "14.1.1-1", LatestVersion: "14.1.1-1", UpdateAvailable: false},
		},
		{
			name:    "pacman/not-installed",
			checker: &PacmanAdapter{},
			pkg:     "ripgrep",
			fakes: execFakes{
				lookPath: map[string]bool{"pacman": true, "vercmp": true},
				shell: map[string]fakeResult{
					pacmanInstalledQueryCmd("ripgrep"): {stdout: ""},
					pacmanCandidateQueryCmd("ripgrep"): {stdout: "14.1.1-1"},
				},
			},
			want: adapters.UpdateInfo{CurrentVersion: "unknown", LatestVersion: "14.1.1-1", UpdateAvailable: false},
		},
		{
			name:    "pacman/multi-repo-priority",
			checker: &PacmanAdapter{},
			pkg:     "ripgrep",
			fakes: execFakes{
				lookPath: map[string]bool{"pacman": true, "vercmp": true},
				shell: map[string]fakeResult{
					pacmanInstalledQueryCmd("ripgrep"): {stdout: "14.1.0-1"},
					pacmanCandidateQueryCmd("ripgrep"): {stdout: "14.1.2-1"},
				},
				cmdArgs: map[string]fakeResult{
					"vercmp 14.1.2-1 14.1.0-1": {stdout: "1"},
				},
			},
			want: adapters.UpdateInfo{CurrentVersion: "14.1.0-1", LatestVersion: "14.1.2-1", UpdateAvailable: true},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setExecFakes(t, tt.fakes)

			got, err := tt.checker.CheckPackage(context.Background(), tt.pkg)
			if tt.wantErr {
				if err == nil {
					t.Fatal("CheckPackage() error = nil, want error")
				}
				if tt.wantErrContains != "" && !strings.Contains(err.Error(), tt.wantErrContains) {
					t.Errorf("CheckPackage() error = %q, want contains %q", err, tt.wantErrContains)
				}
				if strings.Contains(tt.wantErrContains, "is not installed") && !errors.Is(err, adapters.ErrNotInstalled) {
					t.Errorf("CheckPackage() error = %v, want errors.Is(err, adapters.ErrNotInstalled)", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("CheckPackage() unexpected error: %v", err)
			}
			if got != tt.want {
				t.Errorf("CheckPackage() = %+v, want %+v", got, tt.want)
			}
		})
	}
}

// TestWingetCheckPackageRunsReadOnlyListing is the regression guard for the
// winget check path: CheckPackage MUST run the READ-ONLY no-argument
// `winget upgrade` listing and MUST NEVER run the MUTATING
// `winget upgrade <pkg>` form. The recorder captures the exact argv so the
// absence of the package argument is asserted structurally, not by intent.
func TestWingetCheckPackageRunsReadOnlyListing(t *testing.T) {
	const pkg = "gh"
	const table = "Name  Id  Version  Available  Source\n" +
		"------\n" +
		"github-cli  gh  2.45.0  2.46.0  winget\n"

	// Recorder seam: capture every argv the check path executes. The fake
	// listing table is returned for any invocation so the parser can still
	// report the package's versions.
	var captured [][]string
	origRunCmd := runCmdFn
	origRunCmdArgs := runCmdArgsFn
	origLookPath := lookPathFn
	runCmdFn = func(context.Context, string) (string, string, error) { return "", "", nil }
	runCmdArgsFn = func(ctx context.Context, name string, args ...string) (string, string, error) {
		captured = append(captured, append([]string{name}, args...))
		return table, "", nil
	}
	lookPathFn = func(string) bool { return true }
	t.Cleanup(func() {
		runCmdFn = origRunCmd
		runCmdArgsFn = origRunCmdArgs
		lookPathFn = origLookPath
	})

	got, err := (&WingetAdapter{}).CheckPackage(context.Background(), pkg)
	if err != nil {
		t.Fatalf("CheckPackage() unexpected error: %v", err)
	}

	wantArgv := []string{"winget", "upgrade", "--accept-source-agreements", "--disable-interactivity"}
	if len(captured) != 1 {
		t.Fatalf("CheckPackage() executed %d commands, want exactly 1: %v", len(captured), captured)
	}
	if !slices.Equal(captured[0], wantArgv) {
		t.Errorf("CheckPackage() argv = %v, want exactly %v (read-only listing, NO package argument)", captured[0], wantArgv)
	}
	for _, argv := range captured {
		for _, a := range argv[2:] {
			if a == pkg || a == "--id" {
				t.Errorf("CheckPackage() executed mutating upgrade argv %v; the check path must never target a package", argv)
			}
		}
	}

	wantInfo := adapters.UpdateInfo{CurrentVersion: "2.45.0", LatestVersion: "2.46.0", UpdateAvailable: true}
	if got != wantInfo {
		t.Errorf("CheckPackage() = %+v, want %+v", got, wantInfo)
	}
}

func TestIsExternalManagerError(t *testing.T) {
	if isExternalManagerError(nil, "some output") {
		t.Error("expected false for nil error")
	}

	if runtime.GOOS != "windows" {
		exit2 := exitErrFromChild(t, 2)
		exit1 := exitErrFromChild(t, 1)

		if !isExternalManagerError(exit2, "error: uv was installed through an external package manager") {
			t.Error("expected true for exit 2 with external package manager message")
		}
		if isExternalManagerError(exit1, "error: uv was installed through an external package manager") {
			t.Error("expected false for exit 1 even with external package manager message")
		}
		if isExternalManagerError(exit2, "some other error occurred") {
			t.Error("expected false for exit 2 without external package manager message")
		}
	}

	if !isExternalManagerError(errors.New("exit status 2"), "installed through an external package manager") {
		t.Error("expected true for exit status 2 error string with message")
	}
	if isExternalManagerError(errors.New("other error"), "installed through an external package manager") {
		t.Error("expected false for non-exit-2 error string with message")
	}
}

func TestParseUvSelfUpdateOutput(t *testing.T) {
	tests := []struct {
		output string
		want   bool
	}{
		{"Would update uv from 0.5.0 to 0.5.11", true},
		{"uv is already up to date", false},
		{"", false},
		{"   ", false},
		{"new version available", true},
		{"updating uv...", true},
	}
	for _, tt := range tests {
		if got := parseUvSelfUpdateOutput(tt.output); got != tt.want {
			t.Errorf("parseUvSelfUpdateOutput(%q) = %v, want %v", tt.output, got, tt.want)
		}
	}
}

func TestParseUvToolListOutdatedOutput(t *testing.T) {
	tests := []struct {
		output string
		want   bool
	}{
		{"ruff v0.8.0 (latest: v0.9.0)", true},
		{"black v24.1.0 (latest: v24.2.0)\nruff v0.8.0 (latest: v0.9.0)", true},
		{"No tools installed", false},
		{"No outdated tools", false},
		{"", false},
		{"   ", false},
	}
	for _, tt := range tests {
		if got := parseUvToolListOutdatedOutput(tt.output); got != tt.want {
			t.Errorf("parseUvToolListOutdatedOutput(%q) = %v, want %v", tt.output, got, tt.want)
		}
	}
}

func TestExtractUvVersion(t *testing.T) {
	tests := []struct {
		raw  string
		want string
	}{
		{"uv 0.12.10 (c294fb8e9 2024-08-20)", "0.12.10"},
		{"uv 0.5.0 (085c7b399 2024-12-16)", "0.5.0"},
		{"uv 0.5.11", "0.5.11"},
		{"0.5.11", "0.5.11"},
		{"", ""},
		{"   ", ""},
	}
	for _, tt := range tests {
		if got := extractUvVersion(tt.raw); got != tt.want {
			t.Errorf("extractUvVersion(%q) = %q, want %q", tt.raw, got, tt.want)
		}
	}
}

func TestExtractUvLatestVersion(t *testing.T) {
	tests := []struct {
		name    string
		output  string
		current string
		want    string
	}{
		{
			name:    "updating from to",
			output:  "Updating uv from 0.1.10 to 0.1.14\n",
			current: "0.1.10",
			want:    "0.1.14",
		},
		{
			name:    "would update to with punctuation",
			output:  "Would update uv to 0.2.0 (from 0.1.0)",
			current: "0.1.0",
			want:    "0.2.0",
		},
		{
			name:    "fallback to token on line",
			output:  "Some header\n0.1.10 0.1.15\n",
			current: "0.1.10",
			want:    "0.1.15",
		},
		{
			name:    "no version found returns current",
			output:  "Up to date\n",
			current: "0.1.10",
			want:    "0.1.10",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := extractUvLatestVersion(tt.output, tt.current)
			if got != tt.want {
				t.Errorf("extractUvLatestVersion(%q, %q) = %q, want %q", tt.output, tt.current, got, tt.want)
			}
		})
	}
}

func TestParseWingetUpgradeOutput(t *testing.T) {
	fixture := `Name                          Id                             Version        Available      Source
-------------------------------------------------------------------------------------------------
App Installer                 Microsoft.AppInstaller         1.22.11261.0   1.24.1101.0    winget
GitHub CLI                    GitHub.cli                     2.40.0         2.45.0         winget
`
	cur, lat, found := parseWingetUpgradeOutput(fixture)
	if !found || cur != "1.22.11261.0" || lat != "1.24.1101.0" {
		t.Fatalf("parseWingetUpgradeOutput got (%q, %q, %v), want (1.22.11261.0, 1.24.1101.0, true)", cur, lat, found)
	}

	_, _, notFound := parseWingetUpgradeOutput("no match here")
	if notFound {
		t.Fatal("expected found=false for missing self row")
	}
}

func TestParseWingetPackageUpgradeOutput(t *testing.T) {
	fixture := `Name                          Id                             Version        Available      Source
-------------------------------------------------------------------------------------------------
App Installer                 Microsoft.AppInstaller         1.22.11261.0   1.24.1101.0    winget
GitHub CLI                    GitHub.cli                     2.40.0         2.45.0         winget
Docker Desktop                Docker.DockerDesktop           4.28.0         4.29.0         winget
`
	cur, lat, found := parseWingetPackageUpgradeOutput(fixture, "github.cli")
	if !found || cur != "2.40.0" || lat != "2.45.0" {
		t.Fatalf("parseWingetPackageUpgradeOutput got (%q, %q, %v), want (2.40.0, 2.45.0, true)", cur, lat, found)
	}

	curGH, latGH, foundGH := parseWingetPackageUpgradeOutput(fixture, "gh")
	if !foundGH || curGH != "2.40.0" || latGH != "2.45.0" {
		t.Fatalf("parseWingetPackageUpgradeOutput with alias 'gh' got (%q, %q, %v), want (2.40.0, 2.45.0, true)", curGH, latGH, foundGH)
	}

	_, _, notFound := parseWingetPackageUpgradeOutput(fixture, "Missing.Package")
	if notFound {
		t.Fatal("expected found=false for missing package")
	}

	bannerFixture := `Notice: Checking updates for GitHub.cli
Name                          Id                             Version        Available      Source
-------------------------------------------------------------------------------------------------
GitHub CLI                    GitHub.cli                     2.40.0         2.45.0         winget
`
	curB, latB, foundB := parseWingetPackageUpgradeOutput(bannerFixture, "github.cli")
	if !foundB || curB != "2.40.0" || latB != "2.45.0" {
		t.Fatalf("parseWingetPackageUpgradeOutput with banner got (%q, %q, %v), want (2.40.0, 2.45.0, true)", curB, latB, foundB)
	}

	identicalNameFixture := `Name                          Id                             Version        Available      Source
-------------------------------------------------------------------------------------------------
GitHub.cli                    GitHub.cli                     2.40.0         2.45.0         winget
`
	curI, latI, foundI := parseWingetPackageUpgradeOutput(identicalNameFixture, "GitHub.cli")
	if !foundI || curI != "2.40.0" || latI != "2.45.0" {
		t.Fatalf("parseWingetPackageUpgradeOutput with identical Name/Id got (%q, %q, %v), want (2.40.0, 2.45.0, true)", curI, latI, foundI)
	}

	curIAlias, latIAlias, foundIAlias := parseWingetPackageUpgradeOutput(identicalNameFixture, "gh")
	if !foundIAlias || curIAlias != "2.40.0" || latIAlias != "2.45.0" {
		t.Fatalf("parseWingetPackageUpgradeOutput with alias on identical Name/Id got (%q, %q, %v), want (2.40.0, 2.45.0, true)", curIAlias, latIAlias, foundIAlias)
	}
}

func TestParseBrewOutdatedJSON(t *testing.T) {
	tests := []struct {
		name        string
		input       string
		wantCurrent string
		wantLatest  string
		wantFound   bool
	}{
		{
			name:        "empty string",
			input:       "",
			wantCurrent: "",
			wantLatest:  "",
			wantFound:   false,
		},
		{
			name:        "empty array",
			input:       "[]",
			wantCurrent: "",
			wantLatest:  "",
			wantFound:   false,
		},
		{
			name:        "v1 array format with update",
			input:       `[{"name":"gh","installed_versions":["2.40.0"],"current_version":"2.45.0"}]`,
			wantCurrent: "2.40.0",
			wantLatest:  "2.45.0",
			wantFound:   true,
		},
		{
			name:        "v1 array format up to date",
			input:       `[{"name":"gh","installed_versions":["2.45.0"],"current_version":"2.45.0"}]`,
			wantCurrent: "2.45.0",
			wantLatest:  "2.45.0",
			wantFound:   false,
		},
		{
			name:        "v2 object formulae format with update",
			input:       `{"formulae":[{"name":"gh","installed_versions":["2.40.0"],"current_version":"2.45.0"}],"casks":[]}`,
			wantCurrent: "2.40.0",
			wantLatest:  "2.45.0",
			wantFound:   true,
		},
		{
			name:        "v2 object casks format with update",
			input:       `{"formulae":[],"casks":[{"name":"docker","installed_versions":["4.28.0"],"current_version":"4.29.0"}]}`,
			wantCurrent: "4.28.0",
			wantLatest:  "4.29.0",
			wantFound:   true,
		},
		{
			name:        "malformed json",
			input:       `{"corrupt`,
			wantCurrent: "",
			wantLatest:  "",
			wantFound:   false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gotCur, gotLat, gotFound := parseBrewOutdatedJSON(tt.input)
			if gotCur != tt.wantCurrent || gotLat != tt.wantLatest || gotFound != tt.wantFound {
				t.Errorf("parseBrewOutdatedJSON(%q) = (%q, %q, %v), want (%q, %q, %v)",
					tt.input, gotCur, gotLat, gotFound, tt.wantCurrent, tt.wantLatest, tt.wantFound)
			}
		})
	}
}

func TestParseScoopStatusOutput(t *testing.T) {
	fixture := `WARN Scoop is out of date.
Name       Installed  Latest
----       ---------  ------
scoop      1.0.0      1.2.0
git        2.43.0     2.44.0
`
	cur, lat, found := parseScoopStatusOutput(fixture)
	if !found || cur != "1.0.0" || lat != "1.2.0" {
		t.Fatalf("parseScoopStatusOutput got (%q, %q, %v), want (1.0.0, 1.2.0, true)", cur, lat, found)
	}

	gitCur, gitLat, gitFound := parseScoopPackageStatusOutput(fixture, "git")
	if !gitFound || gitCur != "2.43.0" || gitLat != "2.44.0" {
		t.Fatalf("parseScoopPackageStatusOutput got (%q, %q, %v), want (2.43.0, 2.44.0, true)", gitCur, gitLat, gitFound)
	}

	_, _, missingFound := parseScoopPackageStatusOutput(fixture, "nonexistent")
	if missingFound {
		t.Fatal("expected missing package to not be found")
	}

	_, _, notFound := parseScoopStatusOutput("WARN Scoop is out of date.\n")
	if notFound {
		t.Fatal("expected found=false for banner-only output")
	}
}

func TestParseInstalledVersionParsers(t *testing.T) {
	t.Run("brew list --versions", func(t *testing.T) {
		tests := []struct {
			name string
			out  string
			pkg  string
			want string
		}{
			{name: "single-version", out: "gh 2.46.0\n", pkg: "gh", want: "2.46.0"},
			{name: "multiple-kegs-picks-latest", out: "gh 2.45.0 2.46.0_1\n", pkg: "gh", want: "2.46.0_1"},
			{name: "empty", out: "", pkg: "gh", want: ""},
			{name: "mismatch", out: "git 2.44.0\n", pkg: "gh", want: ""},
		}
		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				if got := parseBrewListVersionsOutput(tt.out, tt.pkg); got != tt.want {
					t.Errorf("parseBrewListVersionsOutput(%q, %q) = %q, want %q", tt.out, tt.pkg, got, tt.want)
				}
			})
		}
	})

	t.Run("winget list", func(t *testing.T) {
		tests := []struct {
			name  string
			out   string
			pkgID string
			want  string
		}{
			{
				name:  "up-to-date-no-available-col",
				out:   "Name        Id          Version  Source\n---------------------------------------\nGitHub CLI  GitHub.cli  2.46.0   winget\n",
				pkgID: "gh",
				want:  "2.46.0",
			},
			{
				name:  "less-than-prefix",
				out:   "Name  Id       Version   Source\n-------------------------------\nGit   Git.Git  < 2.45.0  winget\n",
				pkgID: "Git.Git",
				want:  "2.45.0",
			},
			{
				name:  "absent",
				out:   "No installed package found matching input criteria.\n",
				pkgID: "gh",
				want:  "",
			},
		}
		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				if got := parseWingetPackageListOutput(tt.out, tt.pkgID); got != tt.want {
					t.Errorf("parseWingetPackageListOutput(%q, %q) = %q, want %q", tt.out, tt.pkgID, got, tt.want)
				}
			})
		}
	})

	t.Run("scoop list", func(t *testing.T) {
		tests := []struct {
			name string
			out  string
			pkg  string
			want string
		}{
			{
				name: "installed-app",
				out:  "Installed apps:\n\nName   Version  Source  Updated\n----   -------  ------  -------\ngh     2.46.0   main    2024-05-01\n",
				pkg:  "gh",
				want: "2.46.0",
			},
			{
				name: "absent",
				out:  "Installed apps:\n",
				pkg:  "gh",
				want: "",
			},
		}
		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				if got := parseScoopListOutput(tt.out, tt.pkg); got != tt.want {
					t.Errorf("parseScoopListOutput(%q, %q) = %q, want %q", tt.out, tt.pkg, got, tt.want)
				}
			})
		}
	})
}

func TestScoopCheckPackage_Execution(t *testing.T) {
	scoop := &ScoopAdapter{}
	fixture := "Name       Installed  Latest\n----       ---------  ------\nneovim     0.9.0      0.10.0\n"
	setExecFakes(t, execFakes{
		lookPath: map[string]bool{"scoop": true},
		cmdArgs: map[string]fakeResult{
			"scoop status": {stdout: fixture},
		},
	})

	info, err := scoop.CheckPackage(context.Background(), "neovim")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !info.UpdateAvailable {
		t.Error("expected UpdateAvailable to be true")
	}
	if info.CurrentVersion != "0.9.0" || info.LatestVersion != "0.10.0" {
		t.Errorf("got versions (%q, %q), want (0.9.0, 0.10.0)", info.CurrentVersion, info.LatestVersion)
	}

	// Package up to date
	fixtureUpToDate := "Name       Installed  Latest\n----       ---------  ------\nneovim     0.10.0     0.10.0\n"
	setExecFakes(t, execFakes{
		lookPath: map[string]bool{"scoop": true},
		cmdArgs: map[string]fakeResult{
			"scoop status": {stdout: fixtureUpToDate},
		},
	})
	infoUpToDate, err := scoop.CheckPackage(context.Background(), "neovim")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if infoUpToDate.UpdateAvailable {
		t.Error("expected UpdateAvailable to be false for up-to-date package")
	}
}

func TestAptCheckPackage_StructuredExecution(t *testing.T) {
	apt := &AptAdapter{}
	setExecFakes(t, execFakes{
		lookPath: map[string]bool{"apt": true},
		cmdArgs: map[string]fakeResult{
			"apt-cache policy gh": {
				stdout: "gh:\n  Installed: 2.45.0-1\n  Candidate: 2.46.0-1\n  Version table:\n",
			},
		},
	})
	var shellCalled bool
	origRunCmd := runCmdFn
	runCmdFn = func(ctx context.Context, command string) (string, string, error) {
		shellCalled = true
		return "", "", nil
	}
	t.Cleanup(func() { runCmdFn = origRunCmd })

	info, err := apt.CheckPackage(context.Background(), "gh")
	if err != nil {
		t.Fatalf("CheckPackage() unexpected error: %v", err)
	}
	if shellCalled {
		t.Errorf("CheckPackage() invoked shell runner; structured commandOutputErr must be used instead")
	}
	if info.CurrentVersion != "2.45.0-1" || info.LatestVersion != "2.46.0-1" || !info.UpdateAvailable {
		t.Errorf("CheckPackage() = %+v, want 2.45.0-1 -> 2.46.0-1 (available)", info)
	}
}

func TestPacmanCheckPackage_StructuredExecution(t *testing.T) {
	pac := &PacmanAdapter{}
	setExecFakes(t, execFakes{
		lookPath: map[string]bool{"pacman": true, "vercmp": true},
		cmdArgs: map[string]fakeResult{
			"pacman -Q ripgrep": {
				stdout: "ripgrep 14.1.0-1\n",
			},
			"pacman -Si ripgrep": {
				stdout: "Repository      : extra\nName            : ripgrep\nVersion         : 14.1.2-1\n",
			},
			"vercmp 14.1.2-1 14.1.0-1": {
				stdout: "1\n",
			},
		},
	})
	var shellCalled bool
	origRunCmd := runCmdFn
	runCmdFn = func(ctx context.Context, command string) (string, string, error) {
		shellCalled = true
		return "", "", nil
	}
	t.Cleanup(func() { runCmdFn = origRunCmd })

	info, err := pac.CheckPackage(context.Background(), "ripgrep")
	if err != nil {
		t.Fatalf("CheckPackage() unexpected error: %v", err)
	}
	if shellCalled {
		t.Errorf("CheckPackage() invoked shell runner; structured commandOutputErr must be used instead")
	}
	if info.CurrentVersion != "14.1.0-1" || info.LatestVersion != "14.1.2-1" || !info.UpdateAvailable {
		t.Errorf("CheckPackage() = %+v, want 14.1.0-1 -> 14.1.2-1 (available)", info)
	}
}

func TestAptCheckPackage_NotInstalled(t *testing.T) {
	apt := &AptAdapter{}
	setExecFakes(t, execFakes{
		lookPath: map[string]bool{"apt": false},
	})
	_, err := apt.CheckPackage(context.Background(), "gh")
	if err == nil {
		t.Fatal("CheckPackage() expected error when apt is not installed, got nil")
	}
	if !strings.Contains(err.Error(), "apt is not installed") {
		t.Errorf("error = %q, want contains 'apt is not installed'", err.Error())
	}
	if !errors.Is(err, adapters.ErrNotInstalled) {
		t.Errorf("error = %v, want errors.Is(err, adapters.ErrNotInstalled)", err)
	}
}

func TestBrewCheckPackage_NotInstalled(t *testing.T) {
	brew := &BrewAdapter{}
	setExecFakes(t, execFakes{
		lookPath: map[string]bool{"brew": false},
	})
	_, err := brew.CheckPackage(context.Background(), "gh")
	if err == nil {
		t.Fatal("CheckPackage() expected error when brew is not installed, got nil")
	}
	if !strings.Contains(err.Error(), "brew is not installed") {
		t.Errorf("error = %q, want contains 'brew is not installed'", err.Error())
	}
	if !errors.Is(err, adapters.ErrNotInstalled) {
		t.Errorf("error = %v, want errors.Is(err, adapters.ErrNotInstalled)", err)
	}
}

func TestWingetCheckPackage_NotInstalled(t *testing.T) {
	winget := &WingetAdapter{}
	setExecFakes(t, execFakes{
		lookPath: map[string]bool{"winget": false},
	})
	_, err := winget.CheckPackage(context.Background(), "gh")
	if err == nil {
		t.Fatal("CheckPackage() expected error when winget is not installed, got nil")
	}
	if !strings.Contains(err.Error(), "winget is not installed") {
		t.Errorf("error = %q, want contains 'winget is not installed'", err.Error())
	}
	if !errors.Is(err, adapters.ErrNotInstalled) {
		t.Errorf("error = %v, want errors.Is(err, adapters.ErrNotInstalled)", err)
	}
}

func TestPacmanCheckPackage_NotInstalled(t *testing.T) {
	pacman := &PacmanAdapter{}
	setExecFakes(t, execFakes{
		lookPath: map[string]bool{"pacman": false},
	})
	_, err := pacman.CheckPackage(context.Background(), "gh")
	if err == nil {
		t.Fatal("CheckPackage() expected error when pacman is not installed, got nil")
	}
	if !strings.Contains(err.Error(), "pacman is not installed") {
		t.Errorf("error = %q, want contains 'pacman is not installed'", err.Error())
	}
	if !errors.Is(err, adapters.ErrNotInstalled) {
		t.Errorf("error = %v, want errors.Is(err, adapters.ErrNotInstalled)", err)
	}
}

func TestScoopCheckPackage_NotInstalled(t *testing.T) {
	scoop := &ScoopAdapter{}
	setExecFakes(t, execFakes{
		lookPath: map[string]bool{"scoop": false},
	})
	_, err := scoop.CheckPackage(context.Background(), "gh")
	if err == nil {
		t.Fatal("CheckPackage() expected error when scoop is not installed, got nil")
	}
	if !strings.Contains(err.Error(), "scoop is not installed") {
		t.Errorf("error = %q, want contains 'scoop is not installed'", err.Error())
	}
	if !errors.Is(err, adapters.ErrNotInstalled) {
		t.Errorf("error = %v, want errors.Is(err, adapters.ErrNotInstalled)", err)
	}
}

func TestOfficialAdapters_Check_NotInstalled(t *testing.T) {
	adaptersList := []struct {
		name    string
		adapter adapters.Adapter
	}{
		{"apt", &AptAdapter{}},
		{"brew", &BrewAdapter{}},
		{"bun", &BunAdapter{}},
		{"docker", &DockerAdapter{}},
		{"gh", &GhAdapter{}},
		{"go", &GoAdapter{}},
		{"npm", &NpmAdapter{}},
		{"nvm", &NVMAdapter{}},
		{"opencode", &OpenCodeAdapter{}},
		{"pacman", &PacmanAdapter{}},
		{"pnpm", &PnpmAdapter{}},
		{"scoop", &ScoopAdapter{}},
		{"uv", &UvAdapter{}},
		{"winget", &WingetAdapter{}},
	}

	for _, tc := range adaptersList {
		t.Run(tc.name, func(t *testing.T) {
			if tc.name == "nvm" {
				nvmMissingSetup(t)
			}
			setExecFakes(t, execFakes{
				lookPath: map[string]bool{tc.name: false},
			})
			_, err := tc.adapter.Check(context.Background())
			if err == nil {
				t.Fatalf("%s.Check() expected error when tool not installed, got nil", tc.name)
			}
			if !errors.Is(err, adapters.ErrNotInstalled) {
				t.Errorf("%s.Check() error = %v, want errors.Is(err, adapters.ErrNotInstalled)", tc.name, err)
			}
		})
	}
}

func TestCheck_ManagerNotInstalled_Fallback(t *testing.T) {
	t.Run("gh fallback when owning manager is not detected", func(t *testing.T) {
		gh := &GhAdapter{}
		setExecFakes(t, execFakes{
			lookPath: map[string]bool{"gh": true, "apt": false, "pacman": false, "brew": false, "winget": false},
			cmdArgs: map[string]fakeResult{
				"gh --version": {stdout: "gh version 2.45.0 (2024-03-04)\n"},
			},
		})

		info, err := gh.Check(context.Background())
		if err != nil {
			t.Fatalf("Check() unexpected error: %v", err)
		}
		if info.CurrentVersion != "2.45.0" || info.LatestVersion != "2.45.0" || info.UpdateAvailable {
			t.Errorf("Check() = %+v, want Current=2.45.0, Latest=2.45.0, UpdateAvailable=false", info)
		}
	})

	t.Run("docker fallback when owning manager is not detected", func(t *testing.T) {
		docker := &DockerAdapter{}
		setExecFakes(t, execFakes{
			lookPath: map[string]bool{"docker": true, "apt": false, "pacman": false, "brew": false, "winget": false},
			cmdArgs: map[string]fakeResult{
				"docker --version": {stdout: "Docker version 26.1.4, build 5650f9b\n"},
			},
		})

		info, err := docker.Check(context.Background())
		if err != nil {
			t.Fatalf("Check() unexpected error: %v", err)
		}
		if info.CurrentVersion != "26.1.4" || info.LatestVersion != "26.1.4" || info.UpdateAvailable {
			t.Errorf("Check() = %+v, want Current=26.1.4, Latest=26.1.4, UpdateAvailable=false", info)
		}
	})
}
