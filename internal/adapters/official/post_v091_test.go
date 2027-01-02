package official

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestWingetCheck_NormalizedAndParsedCurrent(t *testing.T) {
	t.Run("v prefix mismatch is not a phantom update", func(t *testing.T) {
		setExecFakes(t, execFakes{
			lookPath: map[string]bool{"winget": true},
			cmdArgs: map[string]fakeResult{
				"winget --version": {stdout: "v1.8.2311"},
				"winget upgrade --accept-source-agreements --disable-interactivity": {stdout: "winget  Microsoft.AppInstaller  1.8.2311  1.8.2311  winget\n"},
			},
		})
		info, err := (&WingetAdapter{}).Check(context.Background())
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if info.UpdateAvailable {
			t.Errorf("UpdateAvailable = true, want false for v1.8.2311 vs 1.8.2311 (info=%+v)", info)
		}
	})

	t.Run("uses parsed row current when winget --version fails", func(t *testing.T) {
		setExecFakes(t, execFakes{
			lookPath: map[string]bool{"winget": true},
			cmdArgs: map[string]fakeResult{
				"winget --version": {err: errors.New("boom")},
				"winget upgrade --accept-source-agreements --disable-interactivity": {stdout: "winget  Microsoft.AppInstaller  1.8.2301  1.8.2311  winget\n"},
			},
		})
		info, err := (&WingetAdapter{}).Check(context.Background())
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if info.CurrentVersion != "1.8.2301" || !info.UpdateAvailable {
			t.Errorf("got %+v, want CurrentVersion=1.8.2301 UpdateAvailable=true", info)
		}
	})
}

func TestParseBrewOutdatedJSON_BracketedBanner(t *testing.T) {
	out := "==> Warning: [deprecated] tap foo/bar\n==> Downloading Homebrew API data\n[{\"name\":\"gh\",\"installed_versions\":[\"2.45.0\"],\"current_version\":\"2.46.0\"}]\n"
	cur, lat, found, err := parseBrewOutdatedPackageJSONErr(out, "gh")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !found || cur != "2.45.0" || lat != "2.46.0" {
		t.Errorf("got (%q, %q, %v), want (2.45.0, 2.46.0, true)", cur, lat, found)
	}
}

func TestHasNpmFatalStderr(t *testing.T) {
	tests := []struct {
		stderr string
		want   bool
	}{
		{"", false},
		{"npm WARN deprecated pkg: see ERR! notes", false},
		{"npm ERR! code EACCES\n", true},
		{"  ERR! something failed\n", true},
		{"error: network failed", true},
	}
	for _, tt := range tests {
		if got := hasNpmFatalStderr(tt.stderr); got != tt.want {
			t.Errorf("hasNpmFatalStderr(%q) = %v, want %v", tt.stderr, got, tt.want)
		}
	}
}

func TestPnpmUpdate_PruneFailureReturned(t *testing.T) {
	setExecFakes(t, execFakes{
		lookPath: map[string]bool{"pnpm": true},
		cmdArgs:  map[string]fakeResult{"pnpm --version": {stdout: "9.0.0"}},
	})
	orig := runCmdArgsUpdateFn
	t.Cleanup(func() { runCmdArgsUpdateFn = orig })
	runCmdArgsUpdateFn = func(ctx context.Context, name string, args ...string) (string, string, error) {
		if len(args) >= 2 && args[0] == "store" && args[1] == "prune" {
			return "", "prune boom", errors.New("prune failed")
		}
		return "", "ERR_PNPM_CORRUPT: store corrupt", errors.New("exit 1")
	}
	res, err := (&PnpmAdapter{}).Update(context.Background(), false)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if res.Success || res.Error == nil || !strings.Contains(res.Error.Error(), "prune failed") {
		t.Errorf("got (%+v, %v), want failure naming prune failed", res, err)
	}
}

func TestPacmanCompareVersions_PropagatesError(t *testing.T) {
	boom := errors.New("vercmp crashed")
	setExecFakes(t, execFakes{
		lookPath: map[string]bool{"pacman": true, "vercmp": true},
		cmdArgs: map[string]fakeResult{
			"vercmp 2.0 1.0": {err: boom},
		},
	})
	_, err := (&PacmanAdapter{}).compareVersions(context.Background(), "1.0", "2.0")
	if !errors.Is(err, boom) {
		t.Fatalf("compareVersions err = %v, want errors.Is(boom)", err)
	}
}

func TestAptCheckPackage_DpkgCompareVersions(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("real sh child not available on windows")
	}
	exit1 := exec.Command("sh", "-c", "exit 1").Run()
	if exit1 == nil {
		t.Fatal("expected exit 1 error")
	}
	setExecFakes(t, execFakes{
		lookPath: map[string]bool{"apt": true, "dpkg": true},
		cmdArgs: map[string]fakeResult{
			"apt-cache policy gh":                      {stdout: "gh:\n  Installed: 2.50.0\n  Candidate: 2.45.0\n"},
			"dpkg --compare-versions 2.50.0 lt 2.45.0": {err: exit1},
		},
	})
	info, err := (&AptAdapter{}).CheckPackage(context.Background(), "gh")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if info.UpdateAvailable {
		t.Errorf("UpdateAvailable = true, want false when installed 2.50.0 > candidate 2.45.0")
	}
}

func TestGoCheck_UnmanagedNonLinuxDoesNotScheduleUnsupportedUpdate(t *testing.T) {
	for _, goos := range []string{"darwin", "windows"} {
		t.Run(goos, func(t *testing.T) {
			goDevCalled := false
			setExecFakes(t, execFakes{
				goos:     goos,
				lookPath: map[string]bool{"go": true, "brew": false, "winget": false},
				cmdArgs: map[string]fakeResult{
					"go version": {stdout: "go version go1.22.0 " + goos + "/amd64"},
				},
			})
			origGoDev := goDevVersionFn
			goDevVersionFn = func(context.Context) (string, error) {
				goDevCalled = true
				return "go1.27.5\ntime 2026-12-27T00:00:00Z", nil
			}
			t.Cleanup(func() { goDevVersionFn = origGoDev })

			info, err := (&GoAdapter{}).Check(context.Background())
			if err != nil {
				t.Fatalf("Check() unexpected error: %v", err)
			}
			if info.UpdateAvailable {
				t.Errorf("Check() on unmanaged %s: UpdateAvailable = true, want false (info=%+v)", goos, info)
			}
			if info.CurrentVersion != "1.22.0" || info.LatestVersion != "1.22.0" {
				t.Errorf("Check() on unmanaged %s: got %+v, want Current=Latest=1.22.0", goos, info)
			}
			if goDevCalled {
				t.Errorf("goDevVersionFn was called on unmanaged %s; should skip unsupported manual check", goos)
			}
		})
	}
}

func TestNVMSourcePrefix_StaleNVMDirExportsFallback(t *testing.T) {
	home := t.TempDir()
	nvmDir := filepath.Join(home, ".nvm")
	if err := os.MkdirAll(nvmDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(nvmDir, "nvm.sh"), []byte("#!/bin/sh\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("NVM_DIR", filepath.Join(home, "stale-missing-nvm"))

	got := nvmSourcePrefix()
	want := `export NVM_DIR='` + nvmDir + `' && source "$NVM_DIR/nvm.sh"`
	if got != want {
		t.Errorf("nvmSourcePrefix() with stale NVM_DIR = %q, want %q", got, want)
	}

	// Valid NVM_DIR keeps the canonical source expression unchanged.
	t.Setenv("NVM_DIR", nvmDir)
	if gotValid := nvmSourcePrefix(); gotValid != `source "${NVM_DIR:-$HOME/.nvm}/nvm.sh"` {
		t.Errorf("nvmSourcePrefix() with valid NVM_DIR = %q, want canonical source", gotValid)
	}
}
