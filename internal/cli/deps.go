package cli

import (
	"fmt"
	"io"
	"path/filepath"

	"github.com/JhnFrankz/upp/internal/adapters"
	"github.com/JhnFrankz/upp/internal/config"
	"github.com/JhnFrankz/upp/internal/engine"
	"github.com/JhnFrankz/upp/internal/lock"
	"github.com/JhnFrankz/upp/internal/output"
	"github.com/JhnFrankz/upp/internal/platform"
)

// cliDeps is the package-level injection point for the cobra entry points.
// Each New*Command RunE body passes the matching field down to its run*
// function, whose deps struct nil-defaults every nil seam to the production
// implementation — the zero value IS production behavior (design D2, mirrors
// setExecFakes in official/helper.go).
//
// Sequential-only: this package has no t.Parallel tests, so mutation from
// tests (setCLIDeps) needs no synchronization. Adding t.Parallel tests
// requires a mutex or per-command dep construction.
var cliDeps = struct {
	dashboard  dashboardDeps
	update     updateDeps
	list       listDeps
	selfUpdate selfUpdateDeps
	uninstall  uninstallDeps
	init       initDeps
	doctor     doctorDeps
}{
	init: initDeps{
		acquireLock: defaultAcquireLock,
	},
}

func defaultAcquireLock() (*lock.Lock, error) {
	path, err := lock.DefaultLockPath()
	if err != nil {
		return nil, err
	}
	return lock.Acquire(path)
}

// acquireOptionalLock acquires the process lock via fn (defaulting to
// defaultAcquireLock when fn is nil) and returns a release function safe to
// defer unconditionally.
func acquireOptionalLock(fn func() (*lock.Lock, error)) (func(), error) {
	if fn == nil {
		fn = defaultAcquireLock
	}
	l, err := fn()
	if err != nil {
		return nil, err
	}
	if l == nil {
		return func() {}, nil
	}
	return func() { _ = l.Release() }, nil
}

type resolvedSession struct {
	osName           string
	eng              *engine.Engine
	allAdapters      []adapters.Adapter
	filteredAdapters []adapters.Adapter
	onlyList         []string
}

func resolveSessionAdapters(
	gf *GlobalFlags,
	buildAdapterList func(*config.Config, string) []adapters.Adapter,
	errOut io.Writer,
) (resolvedSession, error) {
	cfg, warnings, err := config.Load()
	if err != nil {
		return resolvedSession{}, fmt.Errorf("cannot load config: %w", err)
	}
	renderConfigWarnings(errOut, warnings)

	p, err := platform.Detect()
	if err != nil {
		return resolvedSession{}, fmt.Errorf("cannot detect platform: %w", err)
	}

	engOpts := make([]engine.Option, 0, 1)
	if buildAdapterList != nil {
		engOpts = append(engOpts, engine.WithAdapters(buildAdapterList(cfg, p.OS)))
	} else if cacheDir, cerr := config.CacheDir(); cerr == nil {
		engOpts = append(engOpts, engine.WithCheckCache(filepath.Join(cacheDir, "check-cache.json"), engine.DefaultCheckCacheTTL))
	}
	eng := engine.New(cfg, p.OS, engOpts...)

	allAdapters, err := eng.Resolve(engine.Filter{})
	if err != nil {
		return resolvedSession{}, fmt.Errorf("cannot resolve tools: %w", err)
	}

	onlyList := ParseFilter(gf.Only)
	filteredAdapters := allAdapters
	if len(onlyList) > 0 {
		FilterTools(adapterIDs(allAdapters), onlyList, errOut)
		filteredAdapters, err = eng.Resolve(engine.Filter{Only: onlyList})
		if err != nil {
			return resolvedSession{}, fmt.Errorf("cannot resolve filtered tools: %w", err)
		}
	}

	return resolvedSession{
		osName:           p.OS,
		eng:              eng,
		allAdapters:      allAdapters,
		filteredAdapters: filteredAdapters,
		onlyList:         onlyList,
	}, nil
}

// renderConfigWarnings writes non-fatal config validation warnings to errOut
// using the standard Renderer.Warning format (always visible, ignoring --quiet).
func renderConfigWarnings(errOut io.Writer, warnings []string) {
	if len(warnings) == 0 {
		return
	}
	if errOut == nil {
		errOut = io.Discard
	}
	warn := output.NewRenderer(errOut, false)
	for _, w := range warnings {
		warn.Warning(w)
	}
}
