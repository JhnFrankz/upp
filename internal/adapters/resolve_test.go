package adapters

import (
	"context"
	"sync"
	"testing"

	"github.com/JhnFrankz/upp/internal/config"
	"github.com/JhnFrankz/upp/internal/platform"
	"github.com/JhnFrankz/upp/internal/security"
)

type mockAdapter struct {
	name      string
	kind      Kind
	platforms []string
}

func (m *mockAdapter) Name() string { return m.name }
func (m *mockAdapter) Detect() bool { return true }
func (m *mockAdapter) Check(ctx context.Context) (UpdateInfo, error) {
	return UpdateInfo{}, nil
}
func (m *mockAdapter) Update(ctx context.Context, dryRun bool) (Result, error) {
	return Result{}, nil
}
func (m *mockAdapter) Info() ToolInfo {
	return ToolInfo{
		ID:        m.name,
		Name:      m.name,
		Kind:      m.kind,
		Platforms: m.platforms,
	}
}

type mockProvider struct {
	adapters []Adapter
	byName   map[string]Adapter
	owners   map[string]Adapter
}

func (m *mockProvider) AdaptersForPlatform(os string) []Adapter {
	var res []Adapter
	for _, a := range m.adapters {
		if a == nil {
			res = append(res, nil)
			continue
		}
		info := a.Info()
		if len(info.Platforms) == 0 || info.SupportsPlatform(os) {
			res = append(res, a)
		}
	}
	return res
}

func (m *mockProvider) AdapterByName(name string) Adapter {
	if m.byName != nil {
		return m.byName[name]
	}
	return nil
}

func (m *mockProvider) ResolveOwner(tool, os string) Adapter {
	if m.owners != nil {
		return m.owners[tool+":"+os]
	}
	return nil
}

func TestProviderRegistrationAndHelpers(t *testing.T) {
	orig := currentProvider()
	defer RegisterProvider(orig)

	p := &mockProvider{
		adapters: []Adapter{
			&mockAdapter{name: "brew", kind: KindManager, platforms: []string{platform.OSMacOS, platform.OSLinux}},
		},
		byName: map[string]Adapter{
			"brew": &mockAdapter{name: "brew", kind: KindManager, platforms: []string{platform.OSMacOS, platform.OSLinux}},
		},
		owners: map[string]Adapter{
			"gh:macos": &mockAdapter{name: "brew", kind: KindManager},
		},
	}

	RegisterProvider(p)
	if got := currentProvider(); got != p {
		t.Fatalf("currentProvider() = %v, want %v", got, p)
	}

	darwinAdapters, err := ResolveAdapters(nil, "darwin")
	if err != nil || len(darwinAdapters) != 1 || darwinAdapters[0].Name() != "brew" {
		t.Errorf("ResolveAdapters(nil, darwin) = (%v, %v), want ([brew], nil)", darwinAdapters, err)
	}

	upperDarwinAdapters, err := ResolveAdapters(nil, "DARWIN")
	if err != nil || len(upperDarwinAdapters) != 1 || upperDarwinAdapters[0].Name() != "brew" {
		t.Errorf("ResolveAdapters(nil, DARWIN) = (%v, %v), want ([brew], nil)", upperDarwinAdapters, err)
	}

	if freebsdAdapters, err := ResolveAdapters(nil, "freebsd"); err != nil || len(freebsdAdapters) != 0 {
		t.Errorf("ResolveAdapters(nil, freebsd) = (%v, %v), want ([], nil)", freebsdAdapters, err)
	}

	a := AdapterByName("brew")
	if a == nil || a.Name() != "brew" {
		t.Errorf("AdapterByName(brew) = %v, want brew", a)
	}

	owner := ResolveOwner("gh", "macos")
	if owner == nil || owner.Name() != "brew" {
		t.Errorf("ResolveOwner(gh, macos) = %v, want brew", owner)
	}

	// Verify un-normalized OS ("darwin" and uppercase "DARWIN") normalizes to "macos"
	ownerDarwin := ResolveOwner("gh", "darwin")
	if ownerDarwin == nil || ownerDarwin.Name() != "brew" {
		t.Errorf("ResolveOwner(gh, darwin) = %v, want brew", ownerDarwin)
	}

	ownerDarwinUpper := ResolveOwner("gh", "DARWIN")
	if ownerDarwinUpper == nil || ownerDarwinUpper.Name() != "brew" {
		t.Errorf("ResolveOwner(gh, DARWIN) = %v, want brew", ownerDarwinUpper)
	}

	if ownerFreebsd := ResolveOwner("gh", "freebsd"); ownerFreebsd != nil {
		t.Errorf("ResolveOwner(gh, freebsd) = %v, want nil", ownerFreebsd)
	}
}

func TestResolveAdapters_NilProviderReturnsEmpty(t *testing.T) {
	orig := currentProvider()
	RegisterProvider(nil)
	defer RegisterProvider(orig)

	resolved, err := ResolveAdapters(nil, "linux")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if resolved == nil || len(resolved) != 0 {
		t.Errorf("expected empty non-nil slice, got %v", resolved)
	}
}

func TestResolveAdapters_PlatformAndCustomTools(t *testing.T) {
	mgr := &mockAdapter{name: "brew", kind: KindManager, platforms: []string{platform.OSMacOS}}
	tool := &mockAdapter{name: "gh", kind: KindTool, platforms: []string{platform.OSMacOS}}

	p := &mockProvider{
		adapters: []Adapter{mgr, tool},
		byName: map[string]Adapter{
			"brew": mgr,
		},
	}

	cfg := &config.Config{
		Tools: map[string]config.ToolConfig{
			"gh": {Enabled: false},
		},
		Custom: map[string]config.CustomTool{
			"custom-managed": {
				Command:  "custom-managed --version",
				CheckCmd: "custom-managed check",
				Manager:  "brew",
				Package:  "pkg-managed",
				Trusted:  true,
			},
			"custom-standalone": {
				Command: "custom-standalone --version",
			},
			"custom-disabled": {
				Command: "custom-disabled --version",
			},
		},
	}
	cfg.Tools["custom-disabled"] = config.ToolConfig{Enabled: false}

	resolved, err := resolveAdaptersWithProvider(cfg, "darwin", p)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	names := make(map[string]bool)
	for _, a := range resolved {
		names[a.Name()] = true
	}

	if !names["brew"] {
		t.Errorf("expected brew to be present in resolved adapters")
	}
	if names["gh"] {
		t.Errorf("expected gh to be filtered out (disabled in Tools)")
	}
	if !names["custom-managed"] {
		t.Errorf("expected custom-managed to be present")
	}
	if !names["custom-standalone"] {
		t.Errorf("expected custom-standalone to be present")
	}
	if names["custom-disabled"] {
		t.Errorf("expected custom-disabled to be filtered out")
	}

	// Verify manager binding on custom-managed
	for _, a := range resolved {
		if a.Name() == "custom-managed" {
			ca, ok := a.(*CustomAdapter)
			if !ok {
				t.Fatalf("expected *CustomAdapter, got %T", a)
			}
			if ca.ManagerAdapter() != mgr {
				t.Errorf("custom-managed ManagerAdapter() = %v, want %v", ca.ManagerAdapter(), mgr)
			}
			if ca.Package() != "pkg-managed" {
				t.Errorf("custom-managed Package() = %q, want pkg-managed", ca.Package())
			}
			if ca.Info().Trust != security.TrustCustomTrusted {
				t.Errorf("custom-managed Trust = %v, want TrustCustomTrusted", ca.Info().Trust)
			}
		}
	}
}

func TestResolveAdapters_CustomToolDisabledManager(t *testing.T) {
	mgr := &mockAdapter{name: "brew", kind: KindManager, platforms: []string{platform.OSMacOS}}
	p := &mockProvider{
		adapters: []Adapter{mgr},
		byName: map[string]Adapter{
			"brew": mgr,
		},
	}

	cfg := &config.Config{
		Tools: map[string]config.ToolConfig{
			"brew": {Enabled: false},
		},
		Custom: map[string]config.CustomTool{
			"my-tool": {
				Command: "my-tool --update",
				Manager: "brew",
			},
		},
	}

	resolved, err := resolveAdaptersWithProvider(cfg, "macos", p)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if len(resolved) != 1 || resolved[0].Name() != "my-tool" {
		t.Fatalf("expected only my-tool, got %v", resolved)
	}

	if _, err := resolved[0].Check(context.Background()); err == nil {
		t.Errorf("expected Check to fail closed when manager is disabled in config")
	}
	res, err := resolved[0].Update(context.Background(), false)
	if err == nil || res.Success {
		t.Errorf("expected Update to fail closed when manager is disabled in config, got (%+v, %v)", res, err)
	}
}

func TestResolveAdapters_NilAdapterInProviderList(t *testing.T) {
	mgr := &mockAdapter{name: "brew", kind: KindManager, platforms: []string{platform.OSMacOS}}
	p := &mockProvider{
		adapters: []Adapter{nil, mgr, nil},
		byName: map[string]Adapter{
			"brew": mgr,
		},
	}

	resolved, err := resolveAdaptersWithProvider(nil, "macos", p)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(resolved) != 1 || resolved[0].Name() != "brew" {
		t.Errorf("expected 1 adapter [brew], got %v", resolved)
	}
}

func TestResolveAdapters_CustomToolManagerDisabledByID(t *testing.T) {
	mgr := &mockAdapter{name: "Homebrew", kind: KindManager, platforms: []string{platform.OSMacOS}}
	p := &mockProvider{
		adapters: []Adapter{mgr},
		byName: map[string]Adapter{
			"brew": mgr,
		},
	}

	cfg := &config.Config{
		Tools: map[string]config.ToolConfig{
			"Homebrew": {Enabled: false},
		},
		Custom: map[string]config.CustomTool{
			"tool": {
				Command: "tool --update",
				Manager: "brew",
			},
		},
	}

	resolved, err := resolveAdaptersWithProvider(cfg, "macos", p)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(resolved) != 1 {
		t.Fatalf("expected 1 custom tool, got %d", len(resolved))
	}
	if _, err := resolved[0].Check(context.Background()); err == nil {
		t.Errorf("expected Check to fail closed when manager is disabled by ID/name")
	}
	res, err := resolved[0].Update(context.Background(), false)
	if err == nil || res.Success {
		t.Errorf("expected Update to fail closed when manager is disabled by ID/name, got (%+v, %v)", res, err)
	}
}

func TestProviderConcurrency(t *testing.T) {
	orig := currentProvider()
	defer RegisterProvider(orig)

	mgr := &mockAdapter{name: "brew", kind: KindManager, platforms: []string{platform.OSMacOS}}
	p := &mockProvider{
		adapters: []Adapter{mgr},
		byName: map[string]Adapter{
			"brew": mgr,
		},
		owners: map[string]Adapter{
			"gh:macos": mgr,
		},
	}
	RegisterProvider(p)

	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			switch idx % 4 {
			case 0:
				RegisterProvider(p)
			case 1:
				_ = currentProvider()
			case 2:
				_ = currentProvider().AdaptersForPlatform("darwin")
				_ = ResolveOwner("gh", "darwin")
			default:
				_, _ = ResolveAdapters(nil, "darwin")
			}
		}(i)
	}
	wg.Wait()
}

func TestResolveAdapters_RespectsToolConfigPlatforms(t *testing.T) {
	prev := currentProvider()
	t.Cleanup(func() { RegisterProvider(prev) })

	npm := &mockAdapter{name: "npm", kind: KindTool, platforms: []string{"linux", "macos"}}
	brew := &mockAdapter{name: "brew", kind: KindManager, platforms: []string{"macos"}}
	RegisterProvider(&mockProvider{
		adapters: []Adapter{npm, brew},
		byName:   map[string]Adapter{"npm": npm, "brew": brew},
	})

	cfg := config.DefaultConfig()
	cfg.Tools["npm"] = config.ToolConfig{Enabled: true, Platforms: []string{"macos"}}
	cfg.Tools["brew"] = config.ToolConfig{Enabled: true, Platforms: []string{"macos"}}
	cfg.Custom["winonly"] = config.CustomTool{Command: "winonly --up"}
	cfg.Tools["winonly"] = config.ToolConfig{Enabled: true, Platforms: []string{"windows"}}
	cfg.Custom["macmanaged"] = config.CustomTool{Command: "macmanaged --up", Manager: "brew"}
	cfg.Tools["macmanaged"] = config.ToolConfig{Enabled: true, Platforms: []string{"linux", "macos"}}

	// On linux: npm (macos-only) and winonly (windows-only) are excluded;
	// macmanaged stays included as standalone because its brew manager is macos-only.
	linuxList, err := ResolveAdapters(cfg, "linux")
	if err != nil {
		t.Fatalf("ResolveAdapters(linux) error = %v", err)
	}
	gotLinux := make(map[string]Adapter, len(linuxList))
	for _, a := range linuxList {
		gotLinux[a.Name()] = a
	}
	if _, ok := gotLinux["npm"]; ok {
		t.Errorf("npm restricted to macos should be excluded on linux")
	}
	if _, ok := gotLinux["winonly"]; ok {
		t.Errorf("winonly restricted to windows should be excluded on linux")
	}
	if a, ok := gotLinux["macmanaged"]; !ok {
		t.Errorf("macmanaged supporting linux should be included on linux")
	} else {
		if _, err := a.Check(context.Background()); err == nil {
			t.Errorf("macmanaged Check on linux must fail closed when brew is macos-only")
		}
		if res, err := a.Update(context.Background(), false); err == nil || res.Success {
			t.Errorf("macmanaged Update on linux must fail closed when brew is macos-only, got (%+v, %v)", res, err)
		}
	}

	// On darwin (alias for macos): npm and brew are included, winonly is excluded,
	// and macmanaged keeps its brew manager.
	darwinList, err := ResolveAdapters(cfg, "darwin")
	if err != nil {
		t.Fatalf("ResolveAdapters(darwin) error = %v", err)
	}
	gotDarwin := make(map[string]Adapter, len(darwinList))
	for _, a := range darwinList {
		gotDarwin[a.Name()] = a
	}
	if _, ok := gotDarwin["npm"]; !ok {
		t.Errorf("npm restricted to macos should be included on darwin")
	}
	if _, ok := gotDarwin["winonly"]; ok {
		t.Errorf("winonly restricted to windows should be excluded on darwin")
	}
	if a, ok := gotDarwin["macmanaged"]; !ok || a.Info().Manager["macos"] != "brew" {
		t.Errorf("macmanaged on darwin = %v (manager=%v), want manager[macos]=brew", ok, a.Info().Manager)
	}
}

func TestResolveAdapters_CustomOfficialIDCollisionSkipped(t *testing.T) {
	officialBrew := &mockAdapter{name: "brew", kind: KindManager, platforms: []string{platform.OSMacOS}}
	p := &mockProvider{
		adapters: []Adapter{officialBrew},
		byName:   map[string]Adapter{"brew": officialBrew},
	}

	cfg := &config.Config{
		Tools: map[string]config.ToolConfig{
			"brew": {Enabled: true},
		},
		Custom: map[string]config.CustomTool{
			"brew":    {Command: "echo shadow"},
			"my-tool": {Command: "my-tool --update"},
		},
	}

	resolved, err := resolveAdaptersWithProvider(cfg, "macos", p)
	if err != nil {
		t.Fatalf("resolveAdaptersWithProvider() error = %v", err)
	}
	if len(resolved) != 2 {
		t.Fatalf("resolved len = %d, want 2 (official brew + my-tool)", len(resolved))
	}
	brewCount := 0
	for _, a := range resolved {
		if a.Name() == "brew" {
			brewCount++
			if _, isCustom := a.(*CustomAdapter); isCustom {
				t.Errorf("colliding custom adapter must not replace or shadow official brew")
			}
		}
	}
	if brewCount != 1 {
		t.Errorf("brew count = %d, want 1", brewCount)
	}
}
