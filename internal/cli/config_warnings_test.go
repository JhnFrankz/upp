package cli

import (
	"bytes"
	"testing"

	"github.com/JhnFrankz/upp/internal/adapters"
	"github.com/JhnFrankz/upp/internal/config"
	"github.com/JhnFrankz/upp/internal/platform"
)

const testConfigWarning = `custom tool "mytool": unknown manager "bogus" ignored; tool proceeds standalone`

// TestRunDashboard_ConfigWarnings pins that config warnings returned by
// loadConfig are rendered by the presentation layer on errOut with the
// standard Renderer.Warning format, never on stdout, and that --quiet does not
// hide them (same contract as the --only "not found, ignored" warning).
func TestRunDashboard_ConfigWarnings(t *testing.T) {
	tests := []struct {
		name  string
		quiet bool
	}{
		{name: "default", quiet: false},
		{name: "quiet still shows warnings", quiet: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("NO_COLOR", "1")
			var out, errOut bytes.Buffer
			deps := dashboardDeps{
				configExists: func() bool { return true },
				loadConfig: func() (*config.Config, []string, error) {
					return config.DefaultConfig(), []string{testConfigWarning}, nil
				},
				detectPlatform: func() (platform.Platform, error) {
					return platform.Platform{OS: "linux", Arch: "amd64"}, nil
				},
				errOut: &errOut,
			}

			if err := runDashboard(&GlobalFlags{Quiet: tt.quiet}, "v0.2.0", &out, deps); err != nil {
				t.Fatalf("runDashboard() error = %v", err)
			}

			want := "[!] " + testConfigWarning + "\n"
			if errOut.String() != want {
				t.Errorf("errOut = %q, want %q", errOut.String(), want)
			}
			if bytes.Contains(out.Bytes(), []byte(testConfigWarning)) {
				t.Errorf("config warning must not be written to stdout, got %q", out.String())
			}
		})
	}
}

// TestRunDashboard_NoConfigWarnings pins that a clean config writes nothing to
// errOut (previous behavior preserved).
func TestRunDashboard_NoConfigWarnings(t *testing.T) {
	var out, errOut bytes.Buffer
	deps := dashboardDeps{
		configExists: func() bool { return true },
		loadConfig: func() (*config.Config, []string, error) {
			return config.DefaultConfig(), nil, nil
		},
		detectPlatform: func() (platform.Platform, error) {
			return platform.Platform{OS: "linux", Arch: "amd64"}, nil
		},
		errOut: &errOut,
	}
	if err := runDashboard(&GlobalFlags{}, "v0.2.0", &out, deps); err != nil {
		t.Fatalf("runDashboard() error = %v", err)
	}
	if errOut.Len() != 0 {
		t.Errorf("errOut = %q, want empty", errOut.String())
	}
}

// TestResolveSessionAdapters_ConfigWarnings pins that list and update (which
// share resolveSessionAdapters) render config warnings on errOut through
// Renderer.Warning, and that a clean config writes nothing.
func TestResolveSessionAdapters_ConfigWarnings(t *testing.T) {
	tests := []struct {
		name   string
		extra  string
		wantOn string
	}{
		{
			name:   "unknown manager warning",
			extra:  "\n[custom.mytool]\ncommand = \"mytool --update\"\nmanager = \"bogus\"\n",
			wantOn: "[!] " + testConfigWarning + "\n",
		},
		{
			name:   "clean config",
			extra:  "",
			wantOn: "",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("NO_COLOR", "1")
			writeCheckConfig(t, tt.extra)
			var errOut bytes.Buffer
			build := func(*config.Config, string) []adapters.Adapter { return nil }

			if _, err := resolveSessionAdapters(&GlobalFlags{Quiet: true}, build, &errOut); err != nil {
				t.Fatalf("resolveSessionAdapters() error = %v", err)
			}
			if errOut.String() != tt.wantOn {
				t.Errorf("errOut = %q, want %q", errOut.String(), tt.wantOn)
			}
		})
	}
}
