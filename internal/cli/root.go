package cli

import (
	"fmt"
	"io"
	"os"

	"github.com/JhnFrankz/upp/internal/adapters/official"
	"github.com/JhnFrankz/upp/internal/config"
	"github.com/JhnFrankz/upp/internal/output"
	"github.com/JhnFrankz/upp/internal/platform"
)

type dashboardDeps struct {
	configExists   func() bool
	loadConfig     func() (*config.Config, []string, error)
	detectPlatform func() (platform.Platform, error)
	errOut         io.Writer
}

func runDashboard(gf *GlobalFlags, version string, w io.Writer, deps dashboardDeps) error {
	if deps.configExists == nil {
		deps.configExists = config.Exists
	}
	if deps.loadConfig == nil {
		deps.loadConfig = config.Load
	}
	if deps.detectPlatform == nil {
		deps.detectPlatform = platform.Detect
	}
	if deps.errOut == nil {
		deps.errOut = os.Stderr
	}

	p, err := deps.detectPlatform()
	if err != nil {
		p = platform.Platform{OS: "unknown", Arch: "unknown"}
	}

	r := output.NewRenderer(w, gf.Quiet)

	if !deps.configExists() {
		r.DashboardNoConfig(version, fmt.Sprintf("%s/%s", p.OS, p.Arch))
		return nil
	}

	cfg, warnings, err := deps.loadConfig()
	if err != nil {
		return fmt.Errorf("cannot load config: %w", err)
	}
	renderConfigWarnings(deps.errOut, warnings)
	if cfg == nil {
		cfg = config.DefaultConfig()
	}

	// Count enabled tools vs available platform catalog tools + custom tools
	names := official.ToolNamesForPlatform(p.OS)
	officialSet := make(map[string]bool, len(names))

	enabledCount := 0
	for _, name := range names {
		officialSet[name] = true
		tCfg, ok := cfg.Tools[name]
		if !ok || (tCfg.Enabled && dashboardSupportsPlatform(tCfg.Platforms, p.OS)) {
			enabledCount++
		}
	}

	totalAvailable := len(names)
	for name := range cfg.Custom {
		if officialSet[name] {
			continue
		}
		tCfg, ok := cfg.Tools[name]
		if ok && !dashboardSupportsPlatform(tCfg.Platforms, p.OS) {
			continue
		}
		totalAvailable++
		if !ok || tCfg.Enabled {
			enabledCount++
		}
	}

	r.Dashboard(output.DashboardData{
		Version:        version,
		Platform:       fmt.Sprintf("%s/%s", p.OS, p.Arch),
		EnabledTools:   enabledCount,
		AvailableTools: totalAvailable,
	})

	return nil
}

func dashboardSupportsPlatform(platforms []string, currentOS string) bool {
	if len(platforms) == 0 || currentOS == "" || currentOS == "unknown" {
		return true
	}
	canonOS := currentOS
	if norm, err := platform.NormalizeOS(currentOS); err == nil {
		canonOS = norm
	}
	for _, p := range platforms {
		if p == canonOS || p == currentOS {
			return true
		}
		if norm, err := platform.NormalizeOS(p); err == nil && norm == canonOS {
			return true
		}
	}
	return false
}
