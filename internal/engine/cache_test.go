package engine

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/JhnFrankz/upp/internal/adapters"
	"github.com/JhnFrankz/upp/internal/config"
	"github.com/JhnFrankz/upp/internal/platform"
)

type countingCheckAdapter struct {
	name     string
	calls    atomic.Int32
	detect   bool
	info     adapters.UpdateInfo
	err      error
	checkCmd string
}

func (c *countingCheckAdapter) Name() string { return c.name }
func (c *countingCheckAdapter) Detect() bool { return c.detect }
func (c *countingCheckAdapter) Check(ctx context.Context) (adapters.UpdateInfo, error) {
	c.calls.Add(1)
	return c.info, c.err
}
func (c *countingCheckAdapter) Update(ctx context.Context, dryRun bool) (adapters.Result, error) {
	return adapters.Result{}, nil
}
func (c *countingCheckAdapter) Info() adapters.ToolInfo {
	return adapters.ToolInfo{
		ID:           c.name,
		Name:         c.name,
		Kind:         adapters.KindTool,
		CheckCommand: c.checkCmd,
	}
}

func TestCheckCache_HitAndProgress(t *testing.T) {
	t.Setenv("PATH", "/usr/bin:/bin")
	cachePath := filepath.Join(t.TempDir(), "check-cache.json")

	a := &countingCheckAdapter{
		name:   "npm",
		detect: true,
		info: adapters.UpdateInfo{
			CurrentVersion:  "10.0.0",
			LatestVersion:   "10.1.0",
			UpdateAvailable: true,
		},
	}

	eng := New(nil, platform.OSLinux, WithAdapters([]adapters.Adapter{a}), WithCheckCache(cachePath, 60*time.Second))
	outcomes1, err := eng.Check(context.Background(), []adapters.Adapter{a}, nil)
	if err != nil {
		t.Fatalf("first Check() error = %v", err)
	}
	if got := a.calls.Load(); got != 1 {
		t.Fatalf("first Check() calls = %d, want 1", got)
	}
	if outcomes1[0].Status != StatusAvailable || outcomes1[0].LatestVersion != "10.1.0" {
		t.Fatalf("unexpected first outcome: %+v", outcomes1[0])
	}

	var progressCalls int
	outcomes2, err := eng.Check(context.Background(), []adapters.Adapter{a}, func(p CheckProgress) {
		progressCalls++
	})
	if err != nil {
		t.Fatalf("second Check() error = %v", err)
	}
	if got := a.calls.Load(); got != 1 {
		t.Fatalf("second Check() should hit cache (calls=%d, want 1)", got)
	}
	if progressCalls != 1 {
		t.Errorf("onProgress calls = %d, want 1", progressCalls)
	}
	if outcomes2[0].Status != StatusAvailable || outcomes2[0].CurrentVersion != "10.0.0" || outcomes2[0].LatestVersion != "10.1.0" {
		t.Errorf("cached outcome mismatch: %+v", outcomes2[0])
	}
}

func TestCheckCache_TTLExpiryAndPathInvalidation(t *testing.T) {
	t.Setenv("PATH", "/usr/bin:/bin")
	cachePath := filepath.Join(t.TempDir(), "check-cache.json")
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

	a := &countingCheckAdapter{
		name:   "uv",
		detect: true,
		info:   adapters.UpdateInfo{CurrentVersion: "0.5.0", LatestVersion: "0.5.0"},
	}

	eng := New(nil, platform.OSLinux, WithAdapters([]adapters.Adapter{a}), WithCheckCache(cachePath, 30*time.Second))
	eng.checkCache.nowFn = func() time.Time { return now }

	if _, err := eng.Check(context.Background(), []adapters.Adapter{a}, nil); err != nil {
		t.Fatalf("initial Check() error = %v", err)
	}
	if got := a.calls.Load(); got != 1 {
		t.Fatalf("calls = %d, want 1", got)
	}

	// Advance past TTL -> cache miss
	now = now.Add(31 * time.Second)
	if _, err := eng.Check(context.Background(), []adapters.Adapter{a}, nil); err != nil {
		t.Fatalf("expired Check() error = %v", err)
	}
	if got := a.calls.Load(); got != 2 {
		t.Fatalf("expired TTL calls = %d, want 2", got)
	}

	// Change PATH -> cache miss even within TTL
	t.Setenv("PATH", "/custom/bin:/usr/bin")
	if _, err := eng.Check(context.Background(), []adapters.Adapter{a}, nil); err != nil {
		t.Fatalf("PATH-changed Check() error = %v", err)
	}
	if got := a.calls.Load(); got != 3 {
		t.Fatalf("PATH-changed calls = %d, want 3", got)
	}
}

func TestCheckCache_SkipsFailuresAndInvalidateClears(t *testing.T) {
	t.Setenv("PATH", "/usr/bin:/bin")
	cachePath := filepath.Join(t.TempDir(), "check-cache.json")

	failing := &countingCheckAdapter{name: "bad", detect: true, err: errors.New("network down")}
	skipped := &countingCheckAdapter{name: "absent", detect: false}
	healthy := &countingCheckAdapter{name: "go", detect: true, info: adapters.UpdateInfo{CurrentVersion: "1.22.0", LatestVersion: "1.22.0"}}

	list := []adapters.Adapter{failing, skipped, healthy}
	eng := New(nil, platform.OSLinux, WithAdapters(list), WithCheckCache(cachePath, 60*time.Second))

	if _, err := eng.Check(context.Background(), list, nil); err != nil {
		t.Fatalf("first Check() error = %v", err)
	}
	if _, err := eng.Check(context.Background(), list, nil); err != nil {
		t.Fatalf("second Check() error = %v", err)
	}

	if got := failing.calls.Load(); got != 2 {
		t.Errorf("failing adapter must not be cached (calls=%d, want 2)", got)
	}
	if got := healthy.calls.Load(); got != 1 {
		t.Errorf("healthy adapter should be cached (calls=%d, want 1)", got)
	}

	eng.InvalidateCheckCache()
	if _, err := eng.Check(context.Background(), list, nil); err != nil {
		t.Fatalf("post-invalidate Check() error = %v", err)
	}
	if got := healthy.calls.Load(); got != 2 {
		t.Errorf("post-invalidate healthy calls = %d, want 2", got)
	}
}

func TestCheckCache_CorruptFileFallsBack(t *testing.T) {
	cachePath := filepath.Join(t.TempDir(), "check-cache.json")
	if err := os.WriteFile(cachePath, []byte("{not valid json"), 0o600); err != nil {
		t.Fatal(err)
	}

	a := &countingCheckAdapter{
		name:   "bun",
		detect: true,
		info:   adapters.UpdateInfo{CurrentVersion: "1.1.0", LatestVersion: "1.1.0"},
	}
	eng := New(nil, platform.OSLinux, WithAdapters([]adapters.Adapter{a}), WithCheckCache(cachePath, 60*time.Second))
	outcomes, err := eng.Check(context.Background(), []adapters.Adapter{a}, nil)
	if err != nil {
		t.Fatalf("Check() with corrupt cache error = %v", err)
	}
	if outcomes[0].Status != StatusCurrent || a.calls.Load() != 1 {
		t.Fatalf("expected live fallback on corrupt cache, got status=%v calls=%d", outcomes[0].Status, a.calls.Load())
	}
}

func TestCheckCache_InvalidateBlocksStaleSaveAndConfigChangeInvalidates(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("APPDATA", filepath.Join(home, "AppData", "Roaming"))
	cfgFile, err := config.ConfigPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(cfgFile), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfgFile, []byte("version = 1\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	cachePath := filepath.Join(t.TempDir(), "check-cache.json")
	c := newCheckCache(cachePath, 60*time.Second)
	started := c.now()
	c.Invalidate()
	// Save started before Invalidate must NOT resurrect stale entries.
	c.Save(platform.OSLinux, map[string]cachedOutcome{
		"npm": {ToolID: "npm", ToolName: "npm", Status: StatusCurrent, CheckedAt: started},
	}, started)
	if loaded := c.Load(platform.OSLinux); len(loaded) != 0 {
		t.Fatalf("expected stale Save after Invalidate to be dropped, got %+v", loaded)
	}

	// Fresh Save after Invalidate succeeds, then changing config.toml invalidates Load.
	freshTime := c.now().Add(time.Millisecond)
	c.Save(platform.OSLinux, map[string]cachedOutcome{
		"npm": {ToolID: "npm", ToolName: "npm", Status: StatusCurrent, StartedAt: freshTime, CheckedAt: freshTime},
	}, freshTime)
	if loaded := c.Load(platform.OSLinux); len(loaded) != 1 {
		t.Fatalf("expected 1 cached entry after fresh Save, got %+v", loaded)
	}
	if err := os.WriteFile(cfgFile, []byte("version = 1\n[tools.npm]\nenabled = false\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if loaded := c.Load(platform.OSLinux); len(loaded) != 0 {
		t.Fatalf("expected config change to invalidate cache, got %+v", loaded)
	}
}

func TestCheckCache_LoadRejectsEntriesStartedBeforeInvalidation(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("APPDATA", filepath.Join(home, "AppData", "Roaming"))

	cachePath := filepath.Join(t.TempDir(), "check-cache.json")
	c := newCheckCache(cachePath, 60*time.Second)
	base := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	c.nowFn = func() time.Time { return base }

	started := base
	// Advance clock to invalidate, then simulate a late rename that lands
	// check-cache.json AFTER Invalidate() completed.
	c.nowFn = func() time.Time { return base.Add(10 * time.Millisecond) }
	c.Invalidate()
	c.Save(platform.OSLinux, map[string]cachedOutcome{
		"npm": {ToolID: "npm", ToolName: "npm", Status: StatusCurrent, StartedAt: started, CheckedAt: started},
	})
	if loaded := c.Load(platform.OSLinux); len(loaded) != 0 {
		t.Fatalf("Load() returned stale entry started before invalidation marker: %+v", loaded)
	}
	// Back-to-back Invalidate at same timestamp must stay strictly monotonic.
	prevInv, ok := c.readInvalidationNano()
	if !ok {
		t.Fatal("expected invalidation marker to exist")
	}
	c.Invalidate()
	nextInv, ok := c.readInvalidationNano()
	if !ok || nextInv <= prevInv {
		t.Fatalf("expected strictly monotonic .inv stamp (%d > %d)", nextInv, prevInv)
	}
}
