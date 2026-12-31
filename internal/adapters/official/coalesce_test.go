package official

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/JhnFrankz/upp/internal/adapters"
)

func TestWingetAndScoopCoalesceConcurrentQueries(t *testing.T) {
	t.Run("winget upgrade runs once across concurrent Check and CheckPackage calls", func(t *testing.T) {
		var upgradeCalls atomic.Int32
		setExecFakes(t, execFakes{
			lookPath: map[string]bool{"winget": true},
		})
		orig := runCmdArgsFn
		runCmdArgsFn = func(ctx context.Context, name string, args ...string) (string, string, error) {
			if name == "winget" && len(args) == 1 && args[0] == "--version" {
				return "v1.8.2301", "", nil
			}
			if name == "winget" && len(args) == 3 && args[0] == "upgrade" && args[1] == "--accept-source-agreements" && args[2] == "--disable-interactivity" {
				upgradeCalls.Add(1)
				return "winget  Microsoft.AppInstaller  v1.8.2301  v1.8.2311  winget\ngh  GitHub.cli  2.45.0  2.46.0  winget\nDocker Desktop  Docker.DockerDesktop  4.28.0  4.29.0  winget\nGoLang.Go  GoLang.Go  1.22.0  1.22.1  winget\n", "", nil
			}
			return orig(ctx, name, args...)
		}

		w := &WingetAdapter{}
		var wg sync.WaitGroup
		wg.Add(4)
		go func() { defer wg.Done(); _, _ = w.Check(context.Background()) }()
		go func() { defer wg.Done(); _, _ = w.CheckPackage(context.Background(), "GitHub.cli") }()
		go func() { defer wg.Done(); _, _ = w.CheckPackage(context.Background(), "Docker.DockerDesktop") }()
		go func() { defer wg.Done(); _, _ = w.CheckPackage(context.Background(), "GoLang.Go") }()
		wg.Wait()

		if got := upgradeCalls.Load(); got != 1 {
			t.Errorf("winget upgrade invoked %d times, want 1", got)
		}
	})

	t.Run("scoop status runs once across concurrent Check and CheckPackage calls", func(t *testing.T) {
		var statusCalls atomic.Int32
		setExecFakes(t, execFakes{
			lookPath: map[string]bool{"scoop": true},
		})
		orig := runCmdArgsFn
		runCmdArgsFn = func(ctx context.Context, name string, args ...string) (string, string, error) {
			if name == "scoop" && len(args) == 1 && args[0] == "status" {
				statusCalls.Add(1)
				return "Name   Installed Version Latest Version Missing Dependencies Info\n----   ----------------- -------------- -------------------- ----\nscoop  0.4.0             0.4.1\ngh     2.45.0            2.46.0\n", "", nil
			}
			return orig(ctx, name, args...)
		}

		s := &ScoopAdapter{}
		var wg sync.WaitGroup
		wg.Add(3)
		go func() { defer wg.Done(); _, _ = s.Check(context.Background()) }()
		go func() { defer wg.Done(); _, _ = s.CheckPackage(context.Background(), "gh") }()
		go func() { defer wg.Done(); _, _ = s.CheckPackage(context.Background(), "docker") }()
		wg.Wait()

		if got := statusCalls.Load(); got != 1 {
			t.Errorf("scoop status invoked %d times, want 1", got)
		}
	})
}

func TestPathCachesInvalidateOnPathChange(t *testing.T) {
	t.Run("defaultLinuxManager invalidates when PATH changes", func(t *testing.T) {
		setExecFakes(t, execFakes{goos: "linux"})
		calls := 0
		lookPathFn = func(name string) bool {
			calls++
			return name == "pacman"
		}

		t.Setenv("PATH", "/bin/first")
		if got := defaultLinuxManager(); got != "pacman" {
			t.Fatalf("first defaultLinuxManager() = %q, want pacman", got)
		}
		if got := defaultLinuxManager(); got != "pacman" {
			t.Fatalf("cached defaultLinuxManager() = %q, want pacman", got)
		}
		callsAfterFirstPath := calls

		t.Setenv("PATH", "/bin/second")
		lookPathFn = func(name string) bool {
			calls++
			return name == "apt"
		}
		if got := defaultLinuxManager(); got != "apt" {
			t.Fatalf("after PATH change defaultLinuxManager() = %q, want apt", got)
		}
		if calls <= callsAfterFirstPath {
			t.Error("expected lookPathFn to be re-evaluated after PATH change")
		}
	})

	t.Run("GoAdapter.Info invalidates when PATH changes", func(t *testing.T) {
		setExecFakes(t, execFakes{
			goos:         "linux",
			goBinaryPath: "/usr/bin/go",
			lookPath:     map[string]bool{"go": true, "apt": false, "pacman": true},
		})
		t.Setenv("PATH", "/bin/first")
		info1 := (&GoAdapter{}).Info()
		if info1.Manager["linux"] != "pacman" {
			t.Fatalf("first GoAdapter.Info().Manager[linux] = %q, want pacman", info1.Manager["linux"])
		}

		t.Setenv("PATH", "/bin/second")
		lookPathFn = func(name string) bool {
			return name == "go" || name == "apt"
		}
		info2 := (&GoAdapter{}).Info()
		if info2.Manager["linux"] != "apt" {
			t.Fatalf("after PATH change GoAdapter.Info().Manager[linux] = %q, want apt", info2.Manager["linux"])
		}
	})
}

func TestCoalescedQuery_PanicAndDetachedCtx(t *testing.T) {
	t.Run("panic in fn clears inflight so subsequent call runs cleanly", func(t *testing.T) {
		var q coalescedQuery
		if _, err := q.run(context.Background(), func(context.Context) (string, error) {
			panic("boom")
		}); err == nil {
			t.Fatal("expected error from panicked coalescedQuery.run, got nil")
		}

		done := make(chan string, 1)
		go func() {
			out, err := q.run(context.Background(), func(context.Context) (string, error) {
				return "ok", nil
			})
			if err != nil {
				t.Errorf("subsequent call error = %v", err)
			}
			done <- out
		}()
		select {
		case got := <-done:
			if got != "ok" {
				t.Errorf("got %q, want ok", got)
			}
		case <-time.After(time.Second):
			t.Fatal("subsequent call deadlocked after panic in coalescedQuery.run")
		}
	})

	t.Run("caller A cancel does not abort caller B", func(t *testing.T) {
		var q coalescedQuery
		started := make(chan struct{})
		release := make(chan struct{})

		ctxA, cancelA := context.WithCancel(context.Background())
		errA := make(chan error, 1)
		go func() {
			_, err := q.run(ctxA, func(c context.Context) (string, error) {
				close(started)
				<-release
				if c.Err() != nil {
					return "", c.Err()
				}
				return "shared-result", nil
			})
			errA <- err
		}()

		<-started
		type resB struct {
			out string
			err error
		}
		chB := make(chan resB, 1)
		bEntered := make(chan struct{})
		go func() {
			close(bEntered)
			out, err := q.run(context.Background(), func(context.Context) (string, error) {
				return "unexpected-second-run", nil
			})
			chB <- resB{out, err}
		}()

		<-bEntered
		cancelA()
		if err := <-errA; !errors.Is(err, context.Canceled) {
			t.Fatalf("caller A err = %v, want context.Canceled", err)
		}

		close(release)
		gotB := <-chB
		if gotB.err != nil || gotB.out != "shared-result" {
			t.Fatalf("caller B got (%q, %v), want (shared-result, nil)", gotB.out, gotB.err)
		}
	})
}

func TestNVMCheck_UsesCheckTimeoutSeam(t *testing.T) {
	setExecFakes(t, execFakes{goos: "linux"})
	origRunCmd := runCmdFn
	origRunCmdCheck := runCmdCheckFn
	defer func() {
		runCmdFn = origRunCmd
		runCmdCheckFn = origRunCmdCheck
	}()

	runCmdFn = func(context.Context, string) (string, string, error) {
		t.Fatal("NVMAdapter.Check used runCmdFn (UpdateTimeout) instead of runCmdCheckFn (CheckTimeout)")
		return "", "", nil
	}
	checkCalls := 0
	runCmdCheckFn = func(ctx context.Context, command string) (string, string, error) {
		checkCalls++
		return "CUR=v20.11.0\nv22.0.0", "", nil
	}

	// Ensure Detect() returns true via temporary NVM_DIR.
	nvmDir := t.TempDir()
	t.Setenv("NVM_DIR", nvmDir)
	if err := os.WriteFile(filepath.Join(nvmDir, "nvm.sh"), nil, 0o644); err != nil {
		t.Fatal(err)
	}

	info, err := (&NVMAdapter{}).Check(context.Background())
	if err != nil {
		t.Fatalf("Check error: %v", err)
	}
	if checkCalls != 1 {
		t.Errorf("runCmdCheckFn called %d times, want 1", checkCalls)
	}
	if info.CurrentVersion != "v20.11.0" || info.LatestVersion != "v22.0.0" || !info.UpdateAvailable {
		t.Errorf("got %+v, want v20.11.0 -> v22.0.0 (UpdateAvailable=true)", info)
	}
}

func TestUvCheck_RunsSelfAndToolsConcurrently(t *testing.T) {
	setExecFakes(t, execFakes{
		lookPath: map[string]bool{"uv": true},
	})
	orig := runCmdArgsFn
	var arrived atomic.Int32
	bothEntered := make(chan struct{})
	runCmdArgsFn = func(ctx context.Context, name string, args ...string) (string, string, error) {
		if name == "uv" && len(args) == 1 && args[0] == "--version" {
			return "uv 0.5.0", "", nil
		}
		if name == "uv" && len(args) >= 2 && (args[0] == "self" || args[0] == "tool") {
			if arrived.Add(1) == 2 {
				close(bothEntered)
			}
			select {
			case <-bothEntered:
			case <-time.After(500 * time.Millisecond):
				return "", "", errors.New("uv checks did not run concurrently")
			}
			if args[0] == "self" {
				return "Would update uv from 0.5.0 to 0.5.1", "", nil
			}
			return "", "", nil
		}
		return orig(ctx, name, args...)
	}

	info, err := (&UvAdapter{}).Check(context.Background())
	if err != nil {
		t.Fatalf("UvAdapter.Check error: %v", err)
	}
	if !info.UpdateAvailable {
		t.Errorf("expected UpdateAvailable=true, got %+v", info)
	}
}

func TestGoAdapterInfo_NoBinaryLookupOnCacheHitAndSingleOnMiss(t *testing.T) {
	var binCalls atomic.Int32
	setExecFakes(t, execFakes{
		goos:     "linux",
		lookPath: map[string]bool{"go": true, "apt": true},
	})
	goBinaryPathFn = func() string {
		binCalls.Add(1)
		return "/usr/bin/go"
	}
	t.Setenv("PATH", "/usr/bin")

	_ = (&GoAdapter{}).Info()
	if got := binCalls.Load(); got != 1 {
		t.Fatalf("cache miss called goBinaryPathFn %d times, want 1", got)
	}
	_ = (&GoAdapter{}).Info()
	if got := binCalls.Load(); got != 1 {
		t.Fatalf("cache hit called goBinaryPathFn %d times total, want 1", got)
	}
}

func TestPackageAdapters_RejectLeadingDashPackageName(t *testing.T) {
	setExecFakes(t, execFakes{
		lookPath: map[string]bool{"apt": true, "pacman": true, "brew": true, "winget": true, "scoop": true},
	})
	mgrs := []adapters.Adapter{
		&AptAdapter{},
		&PacmanAdapter{},
		&BrewAdapter{},
		&WingetAdapter{},
		&ScoopAdapter{},
	}
	for _, m := range mgrs {
		t.Run(m.Name(), func(t *testing.T) {
			if pc, ok := m.(adapters.PackageChecker); ok {
				if _, err := pc.CheckPackage(context.Background(), "--flag"); err == nil {
					t.Errorf("%s.CheckPackage(--flag) = nil, want error", m.Name())
				}
			}
			if pu, ok := m.(adapters.PackageUpdater); ok {
				if _, err := pu.UpdatePackage(context.Background(), "-evil"); err == nil {
					t.Errorf("%s.UpdatePackage(-evil) = nil, want error", m.Name())
				}
			}
		})
	}
}

func TestGoAdapter_UnmanagedInfoIsPolicyGated(t *testing.T) {
	tests := []struct {
		name    string
		fakes   execFakes
		wantMgr string
		wantCmd string
	}{
		{
			name: "linux non-standard path without apt/pacman",
			fakes: execFakes{
				goos:         "linux",
				goBinaryPath: "/opt/custom/go/bin/go",
				lookPath:     map[string]bool{"go": true},
			},
		},
		{
			name: "macos without brew",
			fakes: execFakes{
				goos:     "darwin",
				lookPath: map[string]bool{"go": true},
			},
		},
		{
			name: "windows without winget",
			fakes: execFakes{
				goos:     "windows",
				lookPath: map[string]bool{"go": true},
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			setExecFakes(t, tc.fakes)
			info := (&GoAdapter{}).Info()
			if info.UpdatePolicy != adapters.PolicyGated {
				t.Errorf("UpdatePolicy = %v, want PolicyGated", info.UpdatePolicy)
			}
			if info.Command != tc.wantCmd {
				t.Errorf("Command = %q, want %q", info.Command, tc.wantCmd)
			}
		})
	}
}

func TestDelegatedCheck_PreservesCurrentVersionWhenUpToDate(t *testing.T) {
	setExecFakes(t, execFakes{
		goos:     "darwin",
		lookPath: map[string]bool{"gh": true, "brew": true},
		cmdArgs: map[string]fakeResult{
			"gh --version":         {stdout: "gh version 2.45.0 (2024-01-01)"},
			"brew outdated --json": {stdout: "[]"},
		},
	})
	info, err := (&GhAdapter{}).Check(context.Background())
	if err != nil {
		t.Fatalf("Check error: %v", err)
	}
	if info.CurrentVersion != "2.45.0" || info.LatestVersion != "2.45.0" || info.UpdateAvailable {
		t.Errorf("got %+v, want {CurrentVersion: 2.45.0, LatestVersion: 2.45.0, UpdateAvailable: false}", info)
	}
}

func TestBrewCoalesceAndScoopErrorsAndWingetLtVersion(t *testing.T) {
	t.Run("brew CheckPackage coalesces concurrent calls for same pkg", func(t *testing.T) {
		var calls atomic.Int32
		setExecFakes(t, execFakes{
			goos:     "darwin",
			lookPath: map[string]bool{"brew": true},
		})
		orig := runCmdArgsFn
		runCmdArgsFn = func(ctx context.Context, name string, args ...string) (string, string, error) {
			if name == "brew" && len(args) == 2 && args[0] == "outdated" && args[1] == "--json" {
				calls.Add(1)
				time.Sleep(15 * time.Millisecond)
				return `{"formulae":[{"name":"gh","installed_versions":["2.45.0"],"current_version":"2.46.0"},{"name":"homebrew/core/golang","installed_versions":["1.22.0"],"current_version":"1.23.0"}],"casks":[{"name":"docker","installed_versions":["26.1.4"],"current_version":"26.2.0"}]}`, "", nil
			}
			return orig(ctx, name, args...)
		}

		b := &BrewAdapter{}
		pkgs := []string{"gh", "golang", "docker"}
		results := make([]adapters.UpdateInfo, len(pkgs))
		errs := make([]error, len(pkgs))
		var wg sync.WaitGroup
		wg.Add(len(pkgs))
		for i, pkg := range pkgs {
			go func(idx int, p string) {
				defer wg.Done()
				results[idx], errs[idx] = b.CheckPackage(context.Background(), p)
			}(i, pkg)
		}
		wg.Wait()
		if got := calls.Load(); got != 1 {
			t.Errorf("brew outdated invoked %d times, want 1", got)
		}
		if errs[0] != nil || !results[0].UpdateAvailable || results[0].LatestVersion != "2.46.0" {
			t.Errorf("gh = (%+v, %v), want 2.46.0 available", results[0], errs[0])
		}
		if errs[1] != nil || !results[1].UpdateAvailable || results[1].LatestVersion != "1.23.0" {
			t.Errorf("golang = (%+v, %v), want 1.23.0 available", results[1], errs[1])
		}
		if errs[2] != nil || !results[2].UpdateAvailable || results[2].LatestVersion != "26.2.0" {
			t.Errorf("docker cask = (%+v, %v), want 26.2.0 available", results[2], errs[2])
		}
	})

	t.Run("scoop Check surfaces command errors instead of caching empty output", func(t *testing.T) {
		setExecFakes(t, execFakes{
			lookPath: map[string]bool{"scoop": true},
			cmdArgs: map[string]fakeResult{
				"scoop status": {err: errors.New("scoop failed"), stderr: "network error"},
			},
		})
		if _, err := (&ScoopAdapter{}).Check(context.Background()); err == nil {
			t.Fatal("expected ScoopAdapter.Check error, got nil")
		}
		if _, err := (&ScoopAdapter{}).CheckPackage(context.Background(), "gh"); err == nil {
			t.Fatal("expected ScoopAdapter.CheckPackage error, got nil")
		}
	})

	t.Run("parseWingetPackageUpgradeOutput handles '< X.Y.Z' installed version", func(t *testing.T) {
		out := "Name    Id          Version    Available  Source\n" +
			"-------------------------------------------------\n" +
			"Git     Git.Git     < 2.40.0   2.45.0     winget\n"
		cur, lat, found := parseWingetPackageUpgradeOutput(out, "Git.Git")
		if !found || cur != "2.40.0" || lat != "2.45.0" {
			t.Errorf("got (%q, %q, %v), want (2.40.0, 2.45.0, true)", cur, lat, found)
		}
	})
}

func TestGoAdapterInfo_CachesLookPathOnDarwinAndWindows(t *testing.T) {
	tests := []struct {
		name      string
		goos      string
		lookBin   string
		wantOwner string
	}{
		{name: "darwin caches brew lookup", goos: "darwin", lookBin: "brew", wantOwner: "brew"},
		{name: "windows caches winget lookup", goos: "windows", lookBin: "winget", wantOwner: "winget"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var lookCalls atomic.Int32
			t.Setenv("PATH", "/test/path/1")
			setExecFakes(t, execFakes{
				goos:     tt.goos,
				lookPath: map[string]bool{tt.lookBin: true},
			})
			resetGoOwnerCache()
			origLookPath := lookPathFn
			lookPathFn = func(name string) bool {
				if name == tt.lookBin {
					lookCalls.Add(1)
				}
				return origLookPath(name)
			}

			adpt := &GoAdapter{}
			info1 := adpt.Info()
			info2 := adpt.Info()
			info3 := adpt.Info()
			if got := lookCalls.Load(); got != 1 {
				t.Errorf("lookPath(%q) called %d times for same PATH, want 1", tt.lookBin, got)
			}
			for _, info := range []adapters.ToolInfo{info1, info2, info3} {
				ownerKey := tt.goos
				if ownerKey == "darwin" {
					ownerKey = "macos"
				}
				if info.Manager[ownerKey] != tt.wantOwner {
					t.Errorf("Manager[%q] = %q, want %q", ownerKey, info.Manager[ownerKey], tt.wantOwner)
				}
			}

			// Changing PATH invalidates the cache.
			t.Setenv("PATH", "/test/path/2")
			_ = adpt.Info()
			if got := lookCalls.Load(); got != 2 {
				t.Errorf("lookPath(%q) after PATH change called %d times, want 2", tt.lookBin, got)
			}
		})
	}
}

func TestCoalescedQuery_CancelsWhenAllWaitersAbort(t *testing.T) {
	var q coalescedQuery
	started := make(chan struct{})
	var fnCanceled atomic.Bool

	ctx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() {
		_, err := q.run(ctx, func(fnCtx context.Context) (string, error) {
			close(started)
			<-fnCtx.Done()
			fnCanceled.Store(true)
			return "", fnCtx.Err()
		})
		errCh <- err
	}()

	<-started
	cancel()

	err := <-errCh
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("run() error = %v, want context.Canceled", err)
	}
	if !fnCanceled.Load() {
		t.Fatal("expected shared query fnCtx to be canceled when sole waiter aborted")
	}
	q.mu.Lock()
	inflight := q.inflight
	q.mu.Unlock()
	if inflight != nil {
		t.Fatal("expected q.inflight to be cleared after sole waiter aborted")
	}
}

func TestCoalescedQuery_KeepsAliveWhilePeerWaits(t *testing.T) {
	var q coalescedQuery
	started := make(chan struct{})
	release := make(chan struct{})

	ctx1, cancel1 := context.WithCancel(context.Background())
	errCh1 := make(chan error, 1)
	go func() {
		_, err := q.run(ctx1, func(fnCtx context.Context) (string, error) {
			close(started)
			select {
			case <-release:
				return "ok", nil
			case <-fnCtx.Done():
				return "", fnCtx.Err()
			}
		})
		errCh1 <- err
	}()
	<-started

	type result struct {
		out string
		err error
	}
	resCh2 := make(chan result, 1)
	go func() {
		out, err := q.run(context.Background(), func(context.Context) (string, error) {
			return "unexpected-second-call", nil
		})
		resCh2 <- result{out: out, err: err}
	}()

	// Wait until waiter 2 has joined q.inflight.
	for i := 0; i < 1000; i++ {
		q.mu.Lock()
		waiters := 0
		if q.inflight != nil {
			waiters = q.inflight.waiters
		}
		q.mu.Unlock()
		if waiters >= 2 {
			break
		}
		time.Sleep(time.Millisecond)
	}

	cancel1()
	if err := <-errCh1; !errors.Is(err, context.Canceled) {
		t.Fatalf("waiter 1 err = %v, want context.Canceled", err)
	}
	close(release)
	res2 := <-resCh2
	if res2.err != nil || res2.out != "ok" {
		t.Fatalf("waiter 2 = (%q, %v), want (\"ok\", nil)", res2.out, res2.err)
	}
}

func TestParseBrewOutdatedPackageJSONErr_BannerAndMalformed(t *testing.T) {
	banner := "==> Downloading Homebrew API data\n{\"formulae\":[{\"name\":\"gh\",\"installed_versions\":[\"2.45.0\"],\"current_version\":\"2.46.0\"}],\"casks\":[]}\n"
	cur, lat, found, err := parseBrewOutdatedPackageJSONErr(banner, "gh")
	if err != nil {
		t.Fatalf("unexpected error with banner prefix: %v", err)
	}
	if !found || cur != "2.45.0" || lat != "2.46.0" {
		t.Fatalf("got (%q, %q, %v), want (2.45.0, 2.46.0, true)", cur, lat, found)
	}
	if _, _, _, err := parseBrewOutdatedPackageJSONErr("not valid json {broken", "gh"); err == nil {
		t.Fatal("expected parse error for malformed non-empty JSON")
	}
}

func TestParseNVMLatestLTS_ActiveArrowPrefix(t *testing.T) {
	out := "       v20.18.0   (LTS: Iron)\n->     v22.14.0   (Latest LTS: Jod)\nlts/* -> lts/jod (-> v22.14.0)\n"
	if got := parseNVMLatestLTS(out); got != "v22.14.0" {
		t.Errorf("parseNVMLatestLTS() = %q, want %q", got, "v22.14.0")
	}
}

func TestScoopStatusMentionsOutOfDate(t *testing.T) {
	if !scoopStatusMentionsOutOfDate("WARN Scoop is out of date. Run 'scoop update' to get the latest changes.") {
		t.Error("expected WARN Scoop is out of date to be detected")
	}
	if scoopStatusMentionsOutOfDate("Everything is ok!") {
		t.Error("unexpected match on up-to-date scoop status")
	}
}
