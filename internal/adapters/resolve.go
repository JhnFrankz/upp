package adapters

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"sync"

	"github.com/JhnFrankz/upp/internal/catalog"
	"github.com/JhnFrankz/upp/internal/config"
	"github.com/JhnFrankz/upp/internal/platform"
	"github.com/JhnFrankz/upp/internal/security"
)

// unavailableManagerAdapter fails closed when a custom tool declares a known
// package manager that is disabled in config or unavailable on the host OS,
// ensuring the raw inert custom.Command is never executed as a fallback.
type unavailableManagerAdapter struct {
	id      string
	trusted bool
	reason  string
}

func (u *unavailableManagerAdapter) Name() string { return u.id }
func (u *unavailableManagerAdapter) Detect() bool { return true }
func (u *unavailableManagerAdapter) Check(context.Context) (UpdateInfo, error) {
	return UpdateInfo{}, fmt.Errorf("%s: %s", u.id, u.reason)
}
func (u *unavailableManagerAdapter) Update(context.Context, bool) (Result, error) {
	err := fmt.Errorf("%s: %s", u.id, u.reason)
	return Result{Success: false, Error: err}, err
}
func (u *unavailableManagerAdapter) Info() ToolInfo {
	trust := security.TrustCustomUntrusted
	if u.trusted {
		trust = security.TrustCustomTrusted
	}
	return ToolInfo{
		ID:           u.id,
		Name:         u.id,
		Platforms:    platformsAll,
		Trust:        trust,
		UpdatePolicy: PolicyGated,
		Kind:         KindTool,
	}
}

// Provider defines the interface for querying platform-specific official or built-in adapters.
type Provider interface {
	AdaptersForPlatform(os string) []Adapter
	AdapterByName(name string) Adapter
	ResolveOwner(tool, os string) Adapter
}

var (
	providerMu     sync.RWMutex
	globalProvider Provider
)

// RegisterProvider registers the official/global adapter provider.
func RegisterProvider(p Provider) {
	providerMu.Lock()
	defer providerMu.Unlock()
	globalProvider = p
}

func currentProvider() Provider {
	providerMu.RLock()
	defer providerMu.RUnlock()
	return globalProvider
}

// AdapterByName returns an adapter by tool ID using the registered provider, or nil.
func AdapterByName(name string) Adapter {
	providerMu.RLock()
	p := globalProvider
	providerMu.RUnlock()
	if p != nil {
		return p.AdapterByName(name)
	}
	return nil
}

// ResolveOwner resolves the owning manager using the registered provider, or nil.
// It normalizes the OS identifier (e.g. "darwin" -> "macos") while falling back to
// the raw input if the provider uses custom keys.
func ResolveOwner(tool, osName string) Adapter {
	providerMu.RLock()
	p := globalProvider
	providerMu.RUnlock()
	if p == nil {
		return nil
	}
	canonOS := osName
	if norm, err := platform.NormalizeOS(osName); err == nil {
		canonOS = norm
	}
	if owner := p.ResolveOwner(tool, canonOS); owner != nil {
		return owner
	}
	if canonOS != osName {
		return p.ResolveOwner(tool, osName)
	}
	return nil
}

// ResolveAdapters discovers, instantiates, and filters active tool adapters according to
// the configuration and platform.
func ResolveAdapters(cfg *config.Config, osName string) ([]Adapter, error) {
	return resolveAdaptersWithProvider(cfg, osName, currentProvider())
}

func resolveAdaptersWithProvider(cfg *config.Config, osName string, provider Provider) ([]Adapter, error) {

	canonOS := osName
	if norm, err := platform.NormalizeOS(osName); err == nil {
		canonOS = norm
	}

	var platformAdapters []Adapter
	if provider != nil {
		platformAdapters = provider.AdaptersForPlatform(canonOS)
		if len(platformAdapters) == 0 && canonOS != osName {
			platformAdapters = provider.AdaptersForPlatform(osName)
		}
	}

	customCount := 0
	if cfg != nil {
		customCount = len(cfg.Custom)
	}

	source := make([]Adapter, 0, len(platformAdapters)+customCount)
	for _, a := range platformAdapters {
		if a == nil {
			continue
		}
		info := a.Info()
		if cfg != nil && cfg.Tools != nil {
			toolCfg, exists := cfg.Tools[info.ID]
			if !exists {
				toolCfg, exists = cfg.Tools[a.Name()]
			}
			if exists && (!toolCfg.Enabled || !platform.SupportsPlatform(toolCfg.Platforms, osName)) {
				continue
			}
		}
		source = append(source, a)
	}

	if cfg != nil && len(cfg.Custom) > 0 {
		customIDs := make([]string, 0, len(cfg.Custom))
		for id := range cfg.Custom {
			customIDs = append(customIDs, id)
		}
		sort.Strings(customIDs)

		for _, id := range customIDs {
			if catalog.IsOfficial(id) {
				continue
			}
			custom := cfg.Custom[id]
			if cfg.Tools != nil {
				if toolCfg, exists := cfg.Tools[id]; exists && (!toolCfg.Enabled || !platform.SupportsPlatform(toolCfg.Platforms, osName)) {
					continue
				}
			}

			var managerArgs []Adapter
			if custom.Manager != "" && catalog.IsManager(custom.Manager) {
				mgrKey := strings.ToLower(custom.Manager)
				managerDisabled := false
				if cfg.Tools != nil {
					if toolCfg, exists := cfg.Tools[custom.Manager]; exists && (!toolCfg.Enabled || !platform.SupportsPlatform(toolCfg.Platforms, osName)) {
						managerDisabled = true
					} else if mgrKey != custom.Manager {
						if toolCfg, exists := cfg.Tools[mgrKey]; exists && (!toolCfg.Enabled || !platform.SupportsPlatform(toolCfg.Platforms, osName)) {
							managerDisabled = true
						}
					}
				}
				if managerDisabled {
					source = append(source, &unavailableManagerAdapter{
						id:      id,
						trusted: custom.Trusted,
						reason:  fmt.Sprintf("manager %q is disabled in configuration", mgrKey),
					})
					continue
				}
				if provider != nil {
					mgr := provider.AdapterByName(mgrKey)
					if mgr == nil && mgrKey != custom.Manager {
						mgr = provider.AdapterByName(custom.Manager)
					}
					if mgr == nil || mgr.Info().Kind != KindManager || (!mgr.Info().SupportsPlatform(canonOS) && !mgr.Info().SupportsPlatform(osName)) {
						source = append(source, &unavailableManagerAdapter{
							id:      id,
							trusted: custom.Trusted,
							reason:  fmt.Sprintf("manager %q is not available on %s", mgrKey, osName),
						})
						continue
					}
					if cfg.Tools != nil {
						if toolCfg, exists := cfg.Tools[mgr.Info().ID]; exists && !toolCfg.Enabled {
							managerDisabled = true
						}
						if toolCfg, exists := cfg.Tools[mgr.Name()]; exists && !toolCfg.Enabled {
							managerDisabled = true
						}
					}
					if managerDisabled {
						source = append(source, &unavailableManagerAdapter{
							id:      id,
							trusted: custom.Trusted,
							reason:  fmt.Sprintf("manager %q is disabled in configuration", mgrKey),
						})
						continue
					}
					managerArgs = append(managerArgs, mgr)
				}
			}

			a, err := NewCustomAdapterWithPackage(id, custom.Command, custom.CheckCmd, custom.Package, custom.Trusted, managerArgs...)
			if err != nil {
				continue
			}
			source = append(source, a)
		}
	}

	if source == nil {
		return []Adapter{}, nil
	}
	return source, nil
}
