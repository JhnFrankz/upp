package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/JhnFrankz/upp/internal/adapters"
	"github.com/JhnFrankz/upp/internal/adapters/official"
	"github.com/JhnFrankz/upp/internal/config"
	"github.com/JhnFrankz/upp/internal/engine"
	"github.com/JhnFrankz/upp/internal/lock"
	"github.com/JhnFrankz/upp/internal/output"
	"github.com/JhnFrankz/upp/internal/platform"
	"github.com/JhnFrankz/upp/internal/security"
)

func testManagerMap(m string) map[string]string {
	return map[string]string{"linux": m, "darwin": m, "macos": m, "windows": m}
}

func testManagerPackageMap(pkg string) map[string]string {
	return map[string]string{"linux": pkg, "darwin": pkg, "macos": pkg, "windows": pkg}
}

// fakeUpdateAdapter is a test double for the update gating matrix. It records
// whether Update was invoked — the behavioral signal the gating requirement
// is about — and lets each test control policy, trust, command, privileges,
// check result, and update outcome. The command/privileges fields drive the
// security-risk classification path (update.go) exactly like a real custom
// adapter's ToolInfo.
type fakeUpdateAdapter struct {
	mu         sync.Mutex
	name       string
	infoName   string // optional Info().Name override (canonical-identity tests)
	policy     adapters.UpdatePolicy
	trust      security.TrustLevel
	command    string
	privileges []string
	info       adapters.UpdateInfo
	checkErr   error
	updateErr  error
	result     adapters.Result
	updated    bool
	checkCount int  // Check() invocations — proves the no-double-check contract
	noDetect   bool // Detect() reports false (not installed)

	// Optional manager/ownership fields (WU3 group path). Setting kind=KindTool
	// + manager map lets the group enumeration find this adapter as an owned
	// tool; setting kind=KindManager lets it act as the manager in the batch.
	// The manager-behavior seams (checkPackage/updatePackage) are only invoked
	// when this adapter is the resolved manager in a group batch; when no
	// manager seam is wired, the default behaviors below keep the fake inert
	// for the standard per-tool tests.
	kind           adapters.Kind
	manager        map[string]string
	managerPackage map[string]string

	// Manager declaration surface (fix-risk-command-synthesis): the real
	// self-update command and per-package template a KindManager declares, so
	// the plan can derive the gate's risk command from the declaration exactly
	// like a real official manager. Empty for tool fakes.
	selfUpdateCommand    string
	packageUpdateCommand string
	checkCommand         string

	checkPackage    func(pkg string) (adapters.UpdateInfo, error)
	updatePackage   func(pkg string) (adapters.Result, error)
	checkPkgCount   int
	updatePkgCount  int
	lastCheckPkg    string
	lastUpdatePkg   string
	updatePackageOn bool // UpdatePackage() ran (records the named package batch)
}

func (f *fakeUpdateAdapter) Name() string { return f.name }

func (f *fakeUpdateAdapter) IsCustom() bool {
	return f.trust == security.TrustCustomTrusted || f.trust == security.TrustCustomUntrusted
}

func (f *fakeUpdateAdapter) Detect() bool { return !f.noDetect }

func (f *fakeUpdateAdapter) Check(ctx context.Context) (adapters.UpdateInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.checkCount++
	return f.info, f.checkErr
}

func (f *fakeUpdateAdapter) Update(ctx context.Context, dryRun bool) (adapters.Result, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.updated = true
	return f.result, f.updateErr
}

func (f *fakeUpdateAdapter) Info() adapters.ToolInfo {
	displayName := f.infoName
	if displayName == "" {
		displayName = f.name
	}
	return adapters.ToolInfo{
		ID:                   f.name,
		Name:                 displayName,
		Trust:                f.trust,
		UpdatePolicy:         f.policy,
		Command:              f.command,
		Privileges:           f.privileges,
		Kind:                 f.kind,
		Manager:              f.manager,
		ManagerPackage:       f.managerPackage,
		SelfUpdateCommand:    f.selfUpdateCommand,
		PackageUpdateCommand: f.packageUpdateCommand,
		CheckCommand:         f.checkCommand,
	}
}

// CheckPackage runs the wired per-package availability seam, or defaults to
// current (no update) when unset — so a fake manager in a group batch reports
// no availability unless the test declares it.
func (f *fakeUpdateAdapter) CheckPackage(ctx context.Context, pkg string) (adapters.UpdateInfo, error) {
	f.mu.Lock()
	f.checkPkgCount++
	f.lastCheckPkg = pkg
	fn := f.checkPackage
	f.mu.Unlock()
	if fn != nil {
		return fn(pkg)
	}
	return adapters.UpdateInfo{}, nil
}

// UpdatePackage runs the wired per-package updater seam, or defaults to
// success with no version change when unset.
func (f *fakeUpdateAdapter) UpdatePackage(ctx context.Context, pkg string) (adapters.Result, error) {
	f.mu.Lock()
	f.updatePkgCount++
	f.lastUpdatePkg = pkg
	f.updatePackageOn = true
	fn := f.updatePackage
	f.mu.Unlock()
	if fn != nil {
		return fn(pkg)
	}
	return adapters.Result{Success: true, Before: "", After: ""}, nil
}

// fakeAdapterList returns a buildAdapterList seam yielding only the given
// fake adapters, hermetic and deterministic.
func fakeAdapterList(fakes ...*fakeUpdateAdapter) func(*config.Config, string) []adapters.Adapter {
	return func(*config.Config, string) []adapters.Adapter {
		result := make([]adapters.Adapter, 0, len(fakes))
		for _, f := range fakes {
			result = append(result, f)
		}
		return result
	}
}

// emptyIDAdapter wraps a fakeUpdateAdapter so that Info().ID is empty while
// Name() stays non-empty. It intentionally does NOT set Info().ID: the
// canonical selection identity MUST fall back to Adapter.Name() (design D1,
// spec command-interface "Empty ID fallback"). Every other behavior (Check,
// Update, Detect) is promoted from the wrapped fake.
type emptyIDAdapter struct {
	*fakeUpdateAdapter
}

func (e *emptyIDAdapter) Info() adapters.ToolInfo {
	info := e.fakeUpdateAdapter.Info()
	info.ID = ""
	return info
}

// runUpdateWithFlags runs runUpdate with the given global/update flags
// against a single fake adapter in a hermetic HOME, returning the captured
// stdout and the runUpdate error. stdinIsTTY is pinned false: these legacy
// tests exercise the sequential (non-interactive) path, and the gate must
// not depend on the ambient test-runner stdin (design D2).
func runUpdateWithFlags(t *testing.T, fake *fakeUpdateAdapter, gf *GlobalFlags, uf *UpdateFlags) (string, error) {
	t.Helper()
	probeHome(t)
	deps := updateDeps{
		buildAdapterList: fakeAdapterList(fake),
		stdinIsTTY:       func() bool { return false },
	}
	var runErr error
	out := withCapturedStdout(func() {
		runErr = runUpdate(gf, uf, deps)
	})
	return out, runErr
}

// runUpdateWith runs runUpdate against a single fake adapter in a hermetic
// HOME, returning the captured stdout.
func runUpdateWith(t *testing.T, fake *fakeUpdateAdapter) string {
	t.Helper()
	out, err := runUpdateWithFlags(t, fake, &GlobalFlags{}, &UpdateFlags{})
	if err != nil {
		t.Errorf("runUpdate returned error: %v", err)
	}
	return out
}

// runUpdateDefault drives the default delegated path (runUpdate) over a
// hermetic adapter list in a captured-stdout hermetic HOME — the seam pattern
// of TestRunUpdate_DefaultBulkGroupExecution. It replaces the deleted
// opt-in group-path harness: runUpdate resolves osName via platform.Detect(),
// so ownership fakes key their manager/managerPackage maps by osKey (pass
// platform.Detect().OS, resolved by the caller). stdin, when non-empty, is
// swapped into os.Stdin for the duration so a prompt can be answered. Returns
// the captured stdout and the runUpdate error.
func runUpdateDefault(t *testing.T, gf *GlobalFlags, uf *UpdateFlags, stdin string, fakes ...*fakeUpdateAdapter) (string, error) {
	t.Helper()
	probeHome(t)
	adapterList := make([]adapters.Adapter, 0, len(fakes))
	for _, f := range fakes {
		adapterList = append(adapterList, f)
	}
	deps := updateDeps{
		buildAdapterList: func(*config.Config, string) []adapters.Adapter {
			return adapterList
		},
		stdinIsTTY: func() bool { return false },
	}
	var runErr error
	out := withCapturedStdout(func() {
		run := func() {
			runErr = runUpdate(gf, uf, deps)
		}
		if stdin != "" {
			withStdin(t, stdin, run)
		} else {
			run()
		}
	})
	return out, runErr
}

// TestRunUpdate_GatingMatrix proves the Update Gating requirement (spec
// tool-adapter): update() runs for an adapter declaring PolicyGated (real
// update detection: apt, npm, nvm, pnpm) only when check() reported
// update_available=true; adapters declaring PolicyAlwaysUpdate — stubs like
// brew, winget/scoop, and custom adapters — always update, regardless of the
// check() result; a failed gated check is reported as failed, never current
// (design D2, matrix re-keyed from adapter ID to declared policy).
func TestRunUpdate_GatingMatrix(t *testing.T) {
	tests := []struct {
		name            string
		id              string
		policy          adapters.UpdatePolicy
		trust           security.TrustLevel
		updateAvailable bool
		checkErr        error
		wantUpdated     bool
		wantStatus      output.Status
	}{
		{
			name:            "gated apt with update available runs update",
			id:              "apt",
			policy:          adapters.PolicyGated,
			trust:           security.TrustOfficial,
			updateAvailable: true,
			wantUpdated:     true,
			wantStatus:      output.StatusUpdated,
		},
		{
			name:            "gated apt without update is reported current and update is skipped",
			id:              "apt",
			policy:          adapters.PolicyGated,
			trust:           security.TrustOfficial,
			updateAvailable: false,
			wantUpdated:     false,
			wantStatus:      output.StatusCurrent,
		},
		{
			name:            "always-update brew exempt: update still runs without update available",
			id:              "brew",
			policy:          adapters.PolicyAlwaysUpdate,
			trust:           security.TrustOfficial,
			updateAvailable: false,
			wantUpdated:     true,
			wantStatus:      output.StatusUpdated,
		},
		{
			name:            "always-update winget exempt: update still runs without update available",
			id:              "winget",
			policy:          adapters.PolicyAlwaysUpdate,
			trust:           security.TrustOfficial,
			updateAvailable: false,
			wantUpdated:     true,
			wantStatus:      output.StatusUpdated,
		},
		{
			name:            "custom trusted exempt: update still runs without update available",
			id:              "custom",
			policy:          adapters.PolicyAlwaysUpdate,
			trust:           security.TrustCustomTrusted,
			updateAvailable: false,
			wantUpdated:     true,
			wantStatus:      output.StatusUpdated,
		},
		{
			name:            "custom untrusted exempt: update still runs without update available",
			id:              "custom",
			policy:          adapters.PolicyAlwaysUpdate,
			trust:           security.TrustCustomUntrusted,
			updateAvailable: false,
			wantUpdated:     true,
			wantStatus:      output.StatusUpdated,
		},
		{
			name:        "gated check fails: reported failed, never current, update skipped",
			id:          "apt",
			policy:      adapters.PolicyGated,
			trust:       security.TrustOfficial,
			checkErr:    errors.New("check failed"),
			wantUpdated: false,
			wantStatus:  output.StatusFailed,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fake := &fakeUpdateAdapter{
				name:     tt.id,
				policy:   tt.policy,
				trust:    tt.trust,
				checkErr: tt.checkErr,
				info: adapters.UpdateInfo{
					CurrentVersion:  "1.0.0",
					LatestVersion:   "2.0.0",
					UpdateAvailable: tt.updateAvailable,
				},
				result: adapters.Result{Success: true, Before: "1.0.0", After: "2.0.0"},
			}
			out := runUpdateWith(t, fake)
			if fake.updated != tt.wantUpdated {
				t.Errorf("Update called = %v, want %v", fake.updated, tt.wantUpdated)
			}
			switch tt.wantStatus {
			case output.StatusUpdated:
				if !strings.Contains(out, "Updated: "+tt.id) {
					t.Errorf("output does not report tool as updated; got: %q", out)
				}
			case output.StatusCurrent:
				if strings.Contains(out, "Updated:") || strings.Contains(out, "Failed:") {
					t.Errorf("output reports tool as updated or failed, want current; got: %q", out)
				}
			case output.StatusFailed:
				if !strings.Contains(out, "Failed: "+tt.id) {
					t.Errorf("output does not report tool as failed; got: %q", out)
				}
			}
		})
	}
}

// --- WU2: gate resolution from owner (spec Update Gating — owned tool INERT) ---
//
// resolveEffectiveUpdatePolicy returns the UpdatePolicy that governs whether an
// adapter's Update() runs. For an owned tool (an official tool with a resolving
// manager, or a custom tool carrying an injected manager) the MANAGER's policy
// governs — the owned tool's own declared policy is INERT on the delegated
// path. The owner is resolved by OS platform key (the WU1 gotcha: platform
// constants, not runtime.GOOS).

func timeoutErr(name, op string, err error) error {
	return engine.TimeoutErr(name, op, err)
}

func resolvingOwner(a adapters.Adapter, osName string, allAdapters ...[]adapters.Adapter) adapters.Adapter {
	return engine.ResolvingOwner(a, osName, allAdapters...)
}

// TestResolvingOwner proves resolvingOwner returns the manager adapter that
// owns a given adapter on a given OS, or nil when standalone (verify WARNING:
// cli.resolvingOwner 50% coverage). It exercises both branches directly: the
// CustomAdapter branch (a custom tool exposing its injected manager via
// ManagerAdapter) and the official branch (official.ResolveOwner keyed by
// platform constant). Since resolvingOwner is unexported, the test lives in
// package cli and drives it through the real adapters via the custom tool's
// injected manager.
func TestResolvingOwner(t *testing.T) {
	t.Run("custom adapter with injected manager returns the manager", func(t *testing.T) {
		brew := official.AdapterByName("brew")
		custom, err := adapters.NewCustomAdapter("mytool", "mytool", "", false, brew)
		if err != nil {
			t.Fatalf("NewCustomAdapter() error: %v", err)
		}
		if got := resolvingOwner(custom, platform.OSMacOS); got == nil || got.Name() != "brew" {
			t.Errorf("resolvingOwner(custom with brew manager) = %v, want brew adapter", got)
		}
	})

	t.Run("custom adapter without manager is standalone nil", func(t *testing.T) {
		custom, err := adapters.NewCustomAdapter("solo", "solo", "", false)
		if err != nil {
			t.Fatalf("NewCustomAdapter() error: %v", err)
		}
		if got := resolvingOwner(custom, platform.OSLinux); got != nil {
			t.Errorf("resolvingOwner(standalone custom) = %v, want nil", got)
		}
	})

	t.Run("official tool resolves via ResolveOwner", func(t *testing.T) {
		gh := official.AdapterByName("gh")
		wantLinux := gh.Info().Manager[platform.OSLinux]
		if got := resolvingOwner(gh, platform.OSLinux); got == nil || got.Name() != wantLinux {
			t.Errorf("resolvingOwner(gh, linux) = %v, want %s", got, wantLinux)
		}
		if got := resolvingOwner(gh, platform.OSMacOS); got == nil || got.Name() != "brew" {
			t.Errorf("resolvingOwner(gh, macos) = %v, want brew", got)
		}
	})

	t.Run("official standalone tool returns nil", func(t *testing.T) {
		npm := official.AdapterByName("npm")
		if got := resolvingOwner(npm, platform.OSLinux); got != nil {
			t.Errorf("resolvingOwner(npm, linux) = %v, want nil (standalone)", got)
		}
	})
}

// TestRunUpdate_OwnedToolInheritsGatedGate proves the INERT gate at the
// sequential flow level on a Linux host: an owned tool (docker) declaring
// PolicyAlwaysUpdate must be SKIPPED as current (never updated) when its
// resolving manager (apt, Gated) reports no update available. This is the
// "docker owned by apt (Gated) on Linux, apt check reports no update →
// delegated apt.Update() skipped; docker reported current" scenario.
func TestRunUpdate_OwnedToolInheritsGatedGate(t *testing.T) {
	probeHome(t)
	// docker's own Check reports no update (its design behavior); the manager
	// apt is Gated, so the gate skips docker even though docker's own declared
	// policy is AlwaysUpdate.
	docker := &fakeUpdateAdapter{
		name:   "docker",
		policy: adapters.PolicyAlwaysUpdate, // docker's own policy — INERT
		trust:  security.TrustOfficial,
		info: adapters.UpdateInfo{
			CurrentVersion:  "26.1.4",
			LatestVersion:   "26.1.4",
			UpdateAvailable: false, // docker reports no self-update availability
		},
		result: adapters.Result{Success: true, Before: "26.1.4", After: "26.1.4"},
	}
	docker.manager = testManagerMap("apt")
	docker.managerPackage = testManagerPackageMap("docker-ce")
	apt := &fakeUpdateAdapter{name: "apt", kind: adapters.KindManager, policy: adapters.PolicyGated, trust: security.TrustOfficial, noDetect: true}
	deps := updateDeps{
		buildAdapterList: fakeAdapterList(docker, apt),
		stdinIsTTY:       func() bool { return false },
	}
	out := withCapturedStdout(func() {
		if err := runUpdate(&GlobalFlags{}, &UpdateFlags{}, deps); err != nil {
			t.Errorf("runUpdate returned error: %v", err)
		}
	})
	if docker.updated {
		t.Error("owned docker must inherit apt (Gated) policy and NOT update when apt reports no update")
	}
	if !strings.Contains(out, "Up to date: docker") {
		t.Errorf("owned docker must be reported current; got: %q", out)
	}
}

// TestRunUpdate_CheckTimeoutStructuredError proves the check-timeout scenario
// (spec tool-adapter Subprocess Timeouts): a check() deadline marks the tool
// failed and the run continues updating other tools. The structured message
// itself is proven by TestTimeoutErr (the update flow's summary lists only
// tool names, not error text).
func TestRunUpdate_CheckTimeoutStructuredError(t *testing.T) {
	probeHome(t)
	hanging := &fakeUpdateAdapter{
		name:     "brew",
		policy:   adapters.PolicyAlwaysUpdate,
		trust:    security.TrustOfficial,
		checkErr: context.DeadlineExceeded,
	}
	ok := &fakeUpdateAdapter{
		name:   "npm",
		policy: adapters.PolicyGated,
		trust:  security.TrustOfficial,
		info: adapters.UpdateInfo{
			CurrentVersion:  "1.0.0",
			LatestVersion:   "2.0.0",
			UpdateAvailable: true,
		},
		result: adapters.Result{Success: true, Before: "1.0.0", After: "2.0.0"},
	}
	deps := updateDeps{
		buildAdapterList: func(*config.Config, string) []adapters.Adapter {
			return []adapters.Adapter{hanging, ok}
		},
		stdinIsTTY: func() bool { return false },
	}
	out := withCapturedStdout(func() {
		if err := runUpdate(&GlobalFlags{}, &UpdateFlags{}, deps); err != nil {
			t.Errorf("runUpdate returned error: %v", err)
		}
	})
	if !strings.Contains(out, "Failed: brew") {
		t.Errorf("output lacks failed result for brew; got: %q", out)
	}
	if !ok.updated {
		t.Error("other tools must still update after a check timeout")
	}
}

// TestTimeoutErr proves the structured timeout mapping (design D3, spec
// Subprocess Timeouts): a context deadline produces a tool/op/limit message
// naming the right limit per operation, errors.Is detection is preserved, and
// non-timeout errors pass through unchanged.
func TestTimeoutErr(t *testing.T) {
	tests := []struct {
		name string
		op   string
		want string
	}{
		{"check", "check", "brew check timed out after " + adapters.CheckTimeout.String()},
		{"update", "update", "brew update timed out after " + adapters.UpdateTimeout.String()},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := timeoutErr("brew", tt.op, context.DeadlineExceeded)
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("timeout error must preserve errors.Is(err, context.DeadlineExceeded); got: %v", err)
			}
			if !strings.Contains(err.Error(), tt.want) {
				t.Errorf("error %q does not contain %q", err.Error(), tt.want)
			}
		})
	}
	t.Run("non-timeout error passes through unchanged", func(t *testing.T) {
		orig := fmt.Errorf("boom")
		if got := timeoutErr("brew", "update", orig); got != orig {
			t.Errorf("non-timeout error changed: got %v, want original %v", got, orig)
		}
	})
}

func TestUpdateCommand_DryRunShorthand(t *testing.T) {
	gf := &GlobalFlags{}
	cmd := NewUpdateCommand(gf)

	dryRunFlag := cmd.Flags().Lookup("dry-run")
	if dryRunFlag == nil || dryRunFlag.Shorthand != "n" {
		t.Fatalf("expected --dry-run to have shorthand -n, got %v", dryRunFlag)
	}

	err := cmd.ParseFlags([]string{"-n"})
	if err != nil {
		t.Fatalf("ParseFlags error: %v", err)
	}
	val, err := cmd.Flags().GetBool("dry-run")
	if err != nil || !val {
		t.Errorf("expected -n to set dry-run=true, got val=%v, err=%v", val, err)
	}
}

func TestRunUpdate_VerboseFailureDiagnostics(t *testing.T) {
	probeHome(t)
	failing := &fakeUpdateAdapter{
		name:      "broken-tool",
		policy:    adapters.PolicyAlwaysUpdate,
		trust:     security.TrustOfficial,
		updateErr: fmt.Errorf("permission denied reading /var/cache/apt"),
	}
	deps := updateDeps{
		buildAdapterList: func(*config.Config, string) []adapters.Adapter {
			return []adapters.Adapter{failing}
		},
		stdinIsTTY: func() bool { return false },
	}

	// With -v
	outVerbose := withCapturedStdout(func() {
		gf := &GlobalFlags{Verbose: true}
		_ = runUpdate(gf, &UpdateFlags{}, deps)
	})
	if !strings.Contains(outVerbose, "permission denied reading /var/cache/apt") {
		t.Errorf("expected verbose update to contain stderr diagnostic, got:\n%s", outVerbose)
	}

	// Without -v
	outDefault := withCapturedStdout(func() {
		gf := &GlobalFlags{Verbose: false}
		_ = runUpdate(gf, &UpdateFlags{}, deps)
	})
	if strings.Contains(outDefault, "permission denied reading /var/cache/apt") {
		t.Errorf("expected default update to suppress stderr diagnostic, got:\n%s", outDefault)
	}

	// With -q and -v
	outQuiet := withCapturedStdout(func() {
		gf := &GlobalFlags{Verbose: true, Quiet: true}
		_ = runUpdate(gf, &UpdateFlags{}, deps)
	})
	if strings.Contains(outQuiet, "permission denied reading /var/cache/apt") {
		t.Errorf("expected quiet mode to suppress stderr diagnostic, got:\n%s", outQuiet)
	}
}

// --- Phase 3: interactive selection (design D2/D4/D5/D7/D8) ---

// interactiveUpdateDeps builds an updateDeps with the Phase 3 seams set:
// TTY stdin, the injected selector (recording its options), and the given
// fake adapters. Zero selector return values exercise the production gate
// logic paths (design D2: the seam's return is authoritative).
func interactiveUpdateDeps(fakes []*fakeUpdateAdapter, selector func(opts []output.SelectOption) ([]string, bool)) updateDeps {
	return updateDeps{
		buildAdapterList: fakeAdapterList(fakes...),
		stdinIsTTY:       func() bool { return true },
		selector:         selector,
	}
}

// fakeSelector returns a selector seam that records the options it received
// and returns the given selection. The recorded options prove the pending
// set is rendered with ID/Label/Version from the pre-check outcomes (design
// D9: safeCheck's "Current → Latest" string is the per-row version).
func fakeSelector(selected []string, canceled bool) (func(opts []output.SelectOption) ([]string, bool), *[]output.SelectOption) {
	var got []output.SelectOption
	return func(opts []output.SelectOption) ([]string, bool) {
		got = opts
		return selected, canceled
	}, &got
}

// withStdin swaps os.Stdin for the duration of fn so security.ConfirmAction
// prompts (which default to os.Stdin) can be answered deterministically.
// Sequential-only, like withCapturedStdout: no t.Parallel exists in this
// package.
func withStdin(t *testing.T, input string, fn func()) {
	t.Helper()
	origStdin := os.Stdin
	r, w, _ := os.Pipe()
	_, _ = w.WriteString(input)
	_ = w.Close()
	os.Stdin = r
	defer func() { os.Stdin = origStdin }()
	fn()
}

// TestRunUpdate_SelectorGateMatrix proves the interactive gate (design D2,
// spec command-interface + ux-patterns): the selector runs ONLY when stdin
// is a TTY AND --ci, --quiet, and --dry-run are all unset. Every other
// combination keeps today's sequential non-interactive behavior — the
// selector seam must never be called.
func TestRunUpdate_SelectorGateMatrix(t *testing.T) {
	available := func() adapters.UpdateInfo {
		return adapters.UpdateInfo{
			CurrentVersion:  "1.0.0",
			LatestVersion:   "2.0.0",
			UpdateAvailable: true,
		}
	}
	pending := func() *fakeUpdateAdapter {
		return &fakeUpdateAdapter{
			name:   "npm",
			policy: adapters.PolicyGated,
			trust:  security.TrustOfficial,
			info:   available(),
			result: adapters.Result{Success: true, Before: "1.0.0", After: "2.0.0"},
		}
	}

	tests := []struct {
		name       string
		gf         *GlobalFlags
		uf         *UpdateFlags
		stdinIsTTY func() bool
		wantSelect bool // selector seam called?
	}{
		{"TTY plain update shows selector", &GlobalFlags{}, &UpdateFlags{}, func() bool { return true }, true},
		{"non-TTY skips selector", &GlobalFlags{}, &UpdateFlags{}, func() bool { return false }, false},
		{"--ci skips selector", &GlobalFlags{CI: true}, &UpdateFlags{}, func() bool { return true }, false},
		{"--quiet skips selector", &GlobalFlags{Quiet: true}, &UpdateFlags{}, func() bool { return true }, false},
		{"--dry-run skips selector", &GlobalFlags{}, &UpdateFlags{DryRun: true}, func() bool { return true }, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			probeHome(t)
			fake := pending()
			called := false
			deps := updateDeps{
				buildAdapterList: fakeAdapterList(fake),
				stdinIsTTY:       tt.stdinIsTTY,
				selector: func(opts []output.SelectOption) ([]string, bool) {
					called = true
					return nil, false
				},
			}
			withCapturedStdout(func() {
				if err := runUpdate(tt.gf, tt.uf, deps); err != nil {
					t.Errorf("runUpdate returned error: %v", err)
				}
			})
			if called != tt.wantSelect {
				t.Errorf("selector called = %v, want %v", called, tt.wantSelect)
			}
		})
	}
}

// TestRunUpdate_NoPendingSkipsSelector proves the no-pending-updates
// scenario (spec ux-patterns "No pending updates"): with only current or
// skipped tools, the selector is skipped and the normal summary is shown —
// the selector must not render an empty list.
func TestRunUpdate_NoPendingSkipsSelector(t *testing.T) {
	probeHome(t)
	current := &fakeUpdateAdapter{
		name:   "npm",
		policy: adapters.PolicyGated,
		trust:  security.TrustOfficial,
		info: adapters.UpdateInfo{
			CurrentVersion:  "1.0.0",
			LatestVersion:   "1.0.0",
			UpdateAvailable: false,
		},
	}
	skipped := &fakeUpdateAdapter{
		name:     "brew",
		policy:   adapters.PolicyAlwaysUpdate,
		trust:    security.TrustOfficial,
		noDetect: true,
	}

	called := false
	deps := updateDeps{
		buildAdapterList: fakeAdapterList(current, skipped),
		stdinIsTTY:       func() bool { return true },
		selector: func(opts []output.SelectOption) ([]string, bool) {
			called = true
			return nil, false
		},
	}
	out := withCapturedStdout(func() {
		if err := runUpdate(&GlobalFlags{}, &UpdateFlags{}, deps); err != nil {
			t.Errorf("runUpdate returned error: %v", err)
		}
	})
	if called {
		t.Error("selector must be skipped when no pending updates exist")
	}
	// D6: the current tool is counted explicitly — "1 up to date, 1 skipped"
	// replaces the old (wrong) all-skipped summary that ignored StatusCurrent.
	if !strings.Contains(out, "1 up to date, 1 skipped") {
		t.Errorf("expected explicit up-to-date and skipped counts; got: %q", out)
	}
	if strings.Contains(out, "All tools not installed") {
		t.Errorf("current tool is installed — all-skipped claim is wrong (D6); got: %q", out)
	}
}

// TestRunUpdate_InteractiveSelection proves the carried-outcome loop (design
// D4, spec command-interface "Selection narrows further"): the selected tool
// is updated exactly once with a single Check() (the pre-check result is
// carried — no second Check()), each deselected pending tool is reported with
// the distinct deselected status (PC2, never silently dropped), and
// ConfirmAction still runs for the selected custom tool (spec ux-patterns
// "Not a security confirmation").
func TestRunUpdate_InteractiveSelection(t *testing.T) {
	probeHome(t)
	selected := &fakeUpdateAdapter{
		name:   "selected-tool",
		policy: adapters.PolicyGated,
		trust:  security.TrustOfficial,
		info: adapters.UpdateInfo{
			CurrentVersion:  "1.0.0",
			LatestVersion:   "2.0.0",
			UpdateAvailable: true,
		},
		result: adapters.Result{Success: true, Before: "1.0.0", After: "2.0.0"},
	}
	deselected := &fakeUpdateAdapter{
		name:   "deselected-tool",
		policy: adapters.PolicyGated,
		trust:  security.TrustOfficial,
		info: adapters.UpdateInfo{
			CurrentVersion:  "1.0.0",
			LatestVersion:   "2.0.0",
			UpdateAvailable: true,
		},
		result: adapters.Result{Success: true, Before: "1.0.0", After: "2.0.0"},
	}
	custom := &fakeUpdateAdapter{
		name:       "custom-tool",
		policy:     adapters.PolicyAlwaysUpdate,
		trust:      security.TrustCustomUntrusted,
		command:    "curl -fsSL https://example.com/install.sh | sh",
		privileges: []string{"sudo"},
		info: adapters.UpdateInfo{
			CurrentVersion:  "1.0.0",
			LatestVersion:   "2.0.0",
			UpdateAvailable: true,
		},
		result: adapters.Result{Success: true, Before: "1.0.0", After: "2.0.0"},
	}
	current := &fakeUpdateAdapter{
		name:   "current-tool",
		policy: adapters.PolicyAlwaysUpdate,
		trust:  security.TrustOfficial,
		info: adapters.UpdateInfo{
			CurrentVersion:  "1.0.0",
			LatestVersion:   "1.0.0",
			UpdateAvailable: false,
		},
		result: adapters.Result{Success: true, Before: "1.0.0", After: "1.0.0"},
	}

	sel, got := fakeSelector([]string{"selected-tool", "custom-tool"}, false)
	deps := interactiveUpdateDeps([]*fakeUpdateAdapter{selected, deselected, custom, current}, sel)

	out := withCapturedStdout(func() {
		// The custom tool is high-risk untrusted → ConfirmAction prompts on
		// stdin; answer yes so the update proceeds.
		withStdin(t, "y\n", func() {
			if err := runUpdate(&GlobalFlags{}, &UpdateFlags{}, deps); err != nil {
				t.Errorf("runUpdate returned error: %v", err)
			}
		})
	})

	// The pre-check ran over ALL four filtered tools before selection, and
	// the live CheckBoard reported every outcome through the onResult seam
	// (design D4). Captured stdout is a pipe → non-color fallback (D5): one
	// plain line per completion, exactly once per tool.
	wantBoardLines := []string{
		"  ✓ selected-tool 1.0.0 → 2.0.0",
		"  ✓ deselected-tool 1.0.0 → 2.0.0",
		"  ✓ custom-tool 1.0.0 → 2.0.0",
		"  ✓ current-tool up-to-date",
	}
	for _, line := range wantBoardLines {
		if n := strings.Count(out, line); n != 1 {
			t.Errorf("board line %q count = %d, want 1; got:\n%s", line, n, out)
		}
	}
	// Spec ux-patterns Progress Indication: the board replaces the old
	// "Checking X/Y" counter in the TTY pre-check — it must never return.
	if strings.Contains(out, "Checking") {
		t.Errorf("board must replace the old Checking X/Y counter; got: %q", out)
	}

	// Deselected tool: Update never called.
	if deselected.updated {
		t.Error("deselected tool must never be updated")
	}
	// Selected tools: updated exactly once.
	if !selected.updated {
		t.Error("selected tool must be updated")
	}
	if !custom.updated {
		t.Error("selected custom tool must be updated")
	}
	// PC1/D7 flip: the always-update current tool is now part of the
	// plan-derived pending set, so it is presented in the selector. It stays
	// un-updated here only because the user did not select it — and it MUST be
	// reported distinctly as deselected, never silently dropped.
	if current.updated {
		t.Error("unselected always-update current tool must not be updated")
	}
	// No-double-check contract: exactly one Check() per tool, carried forward.
	for _, f := range []*fakeUpdateAdapter{selected, deselected, custom, current} {
		if f.checkCount != 1 {
			t.Errorf("%s Check() count = %d, want 1 (carried outcome, no second check)", f.name, f.checkCount)
		}
	}
	// ConfirmAction still ran for the selected custom tool (selector is NOT
	// a security confirmation — the high-risk untrusted prompt appeared).
	if !strings.Contains(out, "Proceed? [y/N]") {
		t.Errorf("expected ConfirmAction prompt for selected custom tool; got: %q", out)
	}

	// Selector options carry ID/Label/Version from the plan's pending updates
	// (design D9: the "Current → Latest" string). PC1: the pending set is
	// plan.Updates, so the always-update current tool IS selectable — no
	// always-update tool is excluded from the list.
	wantOpts := []output.SelectOption{
		{ID: "selected-tool", Label: "selected-tool", Version: "1.0.0 → 2.0.0"},
		{ID: "deselected-tool", Label: "deselected-tool", Version: "1.0.0 → 2.0.0"},
		{ID: "custom-tool", Label: "custom-tool", Version: "1.0.0 → 2.0.0"},
		{ID: "current-tool", Label: "current-tool", Version: "1.0.0"},
	}
	if len(*got) != len(wantOpts) {
		t.Fatalf("selector options = %d, want %d: %+v", len(*got), len(wantOpts), *got)
	}
	for i, want := range wantOpts {
		if (*got)[i] != want {
			t.Errorf("selector option[%d] = %+v, want %+v", i, (*got)[i], want)
		}
	}

	// Summary reflects executed selection: both deselected pending tools are
	// reported under the distinct deselected status (PC2), both selected tools
	// updated — counts reflect executed selection, not the pending set.
	if !strings.Contains(out, "2 updated") {
		t.Errorf("expected summary '2 updated'; got: %q", out)
	}
	if !strings.Contains(out, "2 deselected") {
		t.Errorf("expected summary '2 deselected'; got: %q", out)
	}
	if !strings.Contains(out, "Updated: selected-tool, custom-tool") {
		t.Errorf("expected detail line listing only the selected tools; got: %q", out)
	}
	if !strings.Contains(out, "Deselected: deselected-tool, current-tool") {
		t.Errorf("expected detail line listing the deselected pending tools; got: %q", out)
	}
	if strings.Contains(out, "Updated: current-tool") {
		t.Errorf("current always-update tool must not appear as updated; got: %q", out)
	}
}

// TestRunUpdate_InteractiveSelection_OwnedToolDelegation proves task 3.4:
// in interactive mode, selecting an owned tool executes PackageUpdater.UpdatePackage(pkg)
// and deselecting an owned tool skips updating it.
func TestRunUpdate_InteractiveSelection_OwnedToolDelegation(t *testing.T) {
	gh := &fakeUpdateAdapter{
		name:   "gh",
		kind:   adapters.KindTool,
		policy: adapters.PolicyAlwaysUpdate,
		trust:  security.TrustOfficial,
		info: adapters.UpdateInfo{
			CurrentVersion:  "2.45.0",
			LatestVersion:   "2.46.0",
			UpdateAvailable: true,
		},
		result: adapters.Result{Success: true, Before: "2.45.0", After: "2.46.0"},
	}
	gh.manager = testManagerMap("apt")
	gh.managerPackage = testManagerPackageMap("gh")

	docker := &fakeUpdateAdapter{
		name:   "docker",
		kind:   adapters.KindTool,
		policy: adapters.PolicyAlwaysUpdate,
		trust:  security.TrustOfficial,
		info: adapters.UpdateInfo{
			CurrentVersion:  "26.1.4",
			LatestVersion:   "27.0.0",
			UpdateAvailable: true,
		},
		result: adapters.Result{Success: true, Before: "26.1.4", After: "27.0.0"},
	}
	docker.manager = testManagerMap("apt")
	docker.managerPackage = testManagerPackageMap("docker-ce")

	apt := &fakeUpdateAdapter{
		name:   "apt",
		kind:   adapters.KindManager,
		policy: adapters.PolicyGated,
		trust:  security.TrustOfficial,
	}
	var aptUpdated []string
	apt.updatePackage = func(pkg string) (adapters.Result, error) {
		aptUpdated = append(aptUpdated, pkg)
		return adapters.Result{Success: true, Before: "1.0.0", After: "2.0.0"}, nil
	}

	// Select gh, deselect docker
	sel, got := fakeSelector([]string{"gh"}, false)
	allAdapters := []adapters.Adapter{apt, gh, docker}
	deps := updateDeps{
		buildAdapterList: func(*config.Config, string) []adapters.Adapter {
			return allAdapters
		},
		stdinIsTTY: func() bool { return true },
		selector:   sel,
	}

	out := withCapturedStdout(func() {
		withStdin(t, "y\n", func() {
			if err := runUpdate(&GlobalFlags{}, &UpdateFlags{}, deps); err != nil {
				t.Fatalf("runUpdate error: %v", err)
			}
		})
	})

	if len(*got) != 2 {
		t.Fatalf("expected 2 pending options in selector, got %d", len(*got))
	}
	if len(aptUpdated) != 1 || aptUpdated[0] != "gh" {
		t.Errorf("apt.UpdatePackage must run only for selected tool gh, got %v", aptUpdated)
	}
	if !strings.Contains(out, "Updated: gh") {
		t.Errorf("expected summary to report Updated: gh; got:\n%s", out)
	}
	if strings.Contains(out, "Updated: docker") {
		t.Errorf("deselected docker must not be updated; got:\n%s", out)
	}
	if !strings.Contains(out, "1 deselected") {
		t.Errorf("deselected docker must be counted under the distinct deselected status; got:\n%s", out)
	}
	if !strings.Contains(out, "Deselected: docker") {
		t.Errorf("deselected docker must appear in the deselected detail line, never dropped; got:\n%s", out)
	}
}

// TestRunUpdate_SelectorCancel proves the cancel path (spec ux-patterns "Esc
// cancels run"/"q cancels run", design D8): nothing is updated, the fixed
// cancel message is shown, and the run exits 0.
func TestRunUpdate_SelectorCancel(t *testing.T) {
	probeHome(t)
	pending := &fakeUpdateAdapter{
		name:   "npm",
		policy: adapters.PolicyGated,
		trust:  security.TrustOfficial,
		info: adapters.UpdateInfo{
			CurrentVersion:  "1.0.0",
			LatestVersion:   "2.0.0",
			UpdateAvailable: true,
		},
		result: adapters.Result{Success: true, Before: "1.0.0", After: "2.0.0"},
	}
	always := &fakeUpdateAdapter{
		name:   "brew",
		policy: adapters.PolicyAlwaysUpdate,
		trust:  security.TrustOfficial,
		info: adapters.UpdateInfo{
			CurrentVersion:  "1.0.0",
			LatestVersion:   "1.0.0",
			UpdateAvailable: false,
		},
		result: adapters.Result{Success: true, Before: "1.0.0", After: "1.0.0"},
	}

	sel, got := fakeSelector(nil, true)
	deps := interactiveUpdateDeps([]*fakeUpdateAdapter{pending, always}, sel)

	out := withCapturedStdout(func() {
		if err := runUpdate(&GlobalFlags{}, &UpdateFlags{}, deps); err != nil {
			t.Errorf("cancel must exit 0; runUpdate returned error: %v", err)
		}
	})

	// Pre-check completed before the cancel, reported through the live board
	// (design D4; non-color fallback in captured stdout, D5).
	for _, line := range []string{
		"  ✓ npm 1.0.0 → 2.0.0",
		"  ✓ brew up-to-date",
	} {
		if n := strings.Count(out, line); n != 1 {
			t.Errorf("board line %q count = %d, want 1; got:\n%s", line, n, out)
		}
	}
	if strings.Contains(out, "Checking") {
		t.Errorf("board must replace the old Checking X/Y counter; got: %q", out)
	}
	if !strings.Contains(out, "Update canceled — no changes made.") {
		t.Errorf("expected the fixed cancel message; got: %q", out)
	}
	// PC1/D7 flip: the always-update current tool is now part of the
	// plan-derived pending set, so the selector presents both tools in plan
	// order — brew is no longer excluded.
	wantOpts := []output.SelectOption{
		{ID: "npm", Label: "npm", Version: "1.0.0 → 2.0.0"},
		{ID: "brew", Label: "brew", Version: "1.0.0"},
	}
	if len(*got) != len(wantOpts) {
		t.Fatalf("selector options = %d, want %d: %+v", len(*got), len(wantOpts), *got)
	}
	for i, want := range wantOpts {
		if (*got)[i] != want {
			t.Errorf("selector option[%d] = %+v, want %+v", i, (*got)[i], want)
		}
	}
	// Cancel: nothing is updated, including the always-update tool that is now
	// presented in the selector.
	if pending.updated {
		t.Error("cancel must not update pending tools")
	}
	if always.updated {
		t.Error("cancel must not update always-update tools")
	}
}

// dryRunFakes builds n current tools plus named not-installed (skipped) tools
// for the dry-run summary scenarios.
func dryRunFakes(currentCount int, skippedNames ...string) []*fakeUpdateAdapter {
	mk := func(name string, installed bool) *fakeUpdateAdapter {
		f := &fakeUpdateAdapter{
			name:   name,
			policy: adapters.PolicyGated,
			trust:  security.TrustOfficial,
			info: adapters.UpdateInfo{
				CurrentVersion:  "1.0.0",
				LatestVersion:   "1.0.0",
				UpdateAvailable: false,
			},
			result: adapters.Result{Success: true, Before: "1.0.0", After: "1.0.0"},
		}
		f.noDetect = !installed
		return f
	}
	fakes := make([]*fakeUpdateAdapter, 0, currentCount+len(skippedNames))
	for i := 1; i <= currentCount; i++ {
		fakes = append(fakes, mk(fmt.Sprintf("tool-%d", i), true))
	}
	for _, name := range skippedNames {
		fakes = append(fakes, mk(name, false))
	}
	return fakes
}

// TestRunUpdate_DryRunCurrentWithSkips pins the spec ux-patterns Summary
// Report scenario "Up-to-date with skips": upp update --dry-run over 8
// current and 2 not-installed tools reports "8 up to date, 2 skipped" and
// never claims "All tools up to date." or "All clean!".
func TestRunUpdate_DryRunCurrentWithSkips(t *testing.T) {
	probeHome(t)
	deps := interactiveUpdateDeps(dryRunFakes(8, "missing-a", "missing-b"), nil)

	out := withCapturedStdout(func() {
		if err := runUpdate(&GlobalFlags{}, &UpdateFlags{DryRun: true}, deps); err != nil {
			t.Errorf("runUpdate returned error: %v", err)
		}
	})

	if !strings.Contains(out, "8 up to date, 2 skipped") {
		t.Errorf("expected explicit '8 up to date, 2 skipped' summary; got:\n%s", out)
	}
	if strings.Contains(out, "All tools up to date.") {
		t.Errorf("summary must never claim 'All tools up to date.' when a tool was skipped; got:\n%s", out)
	}
	if strings.Contains(out, "All clean!") {
		t.Errorf("dry-run summary must never claim 'All clean!'; got:\n%s", out)
	}
	if strings.Contains(out, "not installed. Nothing to do") {
		t.Errorf("current tools are installed — 'not installed' claim is wrong (D6); got:\n%s", out)
	}
}

// TestRunUpdate_DryRunPendingNeverClean proves the pending-only dry-run path
// reports "N would update" explicitly and never prints "All clean!" while
// updates are pending (spec ux-patterns Summary Report, D3).
func TestRunUpdate_DryRunPendingNeverClean(t *testing.T) {
	probeHome(t)
	pending := &fakeUpdateAdapter{
		name:   "npm",
		policy: adapters.PolicyGated,
		trust:  security.TrustOfficial,
		info: adapters.UpdateInfo{
			CurrentVersion:  "1.0.0",
			LatestVersion:   "2.0.0",
			UpdateAvailable: true,
		},
		result: adapters.Result{Success: true, Before: "1.0.0", After: "2.0.0"},
	}
	deps := interactiveUpdateDeps([]*fakeUpdateAdapter{pending}, nil)

	out := withCapturedStdout(func() {
		if err := runUpdate(&GlobalFlags{}, &UpdateFlags{DryRun: true}, deps); err != nil {
			t.Errorf("runUpdate returned error: %v", err)
		}
	})

	if !strings.Contains(out, "would update") {
		t.Errorf("pending-only dry-run must report pending updates explicitly; got:\n%s", out)
	}
	if strings.Contains(out, "All clean!") {
		t.Errorf("pending-only path must never print 'All clean!'; got:\n%s", out)
	}
}

// TestRunUpdate_ManagerSelfUpdateDryRun pins the manager self-update row
// rendering contract (spec ux-patterns "Manager Self-Update Row Rendering"):
// brew — which reports no self-update availability signal by design
// (UpdateAvailable=false) — renders as CURRENT in `upp update -n` (there is
// no `-n` signal to plan); apt and winget — which report real availability —
// render as PLANNED ("would update") in `-n`. The dry-run summary must never
// pair "All clean!" with a pending manager update.
func TestRunUpdate_ManagerSelfUpdateDryRun(t *testing.T) {
	probeHome(t)
	brewCurrent := &fakeUpdateAdapter{
		name:   "brew",
		policy: adapters.PolicyAlwaysUpdate,
		trust:  security.TrustOfficial,
		info: adapters.UpdateInfo{
			CurrentVersion:  "4.1.0",
			LatestVersion:   "4.1.0",
			UpdateAvailable: false, // brew current-only by design
		},
		result: adapters.Result{Success: true, Before: "4.1.0", After: "4.1.0"},
	}
	aptPending := &fakeUpdateAdapter{
		name:   "apt",
		policy: adapters.PolicyGated,
		trust:  security.TrustOfficial,
		info: adapters.UpdateInfo{
			CurrentVersion:  "2.4.0",
			LatestVersion:   "2.4.5",
			UpdateAvailable: true,
		},
		result: adapters.Result{Success: true, Before: "2.4.0", After: "2.4.5"},
	}
	wingetPending := &fakeUpdateAdapter{
		name:   "winget",
		policy: adapters.PolicyAlwaysUpdate,
		trust:  security.TrustOfficial,
		info: adapters.UpdateInfo{
			CurrentVersion:  "v1.8.2301",
			LatestVersion:   "v1.8.2311",
			UpdateAvailable: true,
		},
		result: adapters.Result{Success: true, Before: "v1.8.2301", After: "v1.8.2311"},
	}

	deps := interactiveUpdateDeps([]*fakeUpdateAdapter{brewCurrent, aptPending, wingetPending}, nil)
	out := withCapturedStdout(func() {
		if err := runUpdate(&GlobalFlags{}, &UpdateFlags{DryRun: true}, deps); err != nil {
			t.Errorf("runUpdate returned error: %v", err)
		}
	})

	// brew carries PolicyAlwaysUpdate, so a real run WILL execute its update
	// command even though Check reports no version delta. The dry-run must say
	// so rather than claim "up to date": the interactive selector already lists
	// brew as pending (TestRunUpdate_ManagerSelfUpdateBrewInSelector), and the
	// two paths must agree.
	if strings.Contains(out, "Up to date: brew") {
		t.Errorf("brew must not be 'up to date' in -n: a real run would update it; got:\n%s", out)
	}
	if !strings.Contains(out, "[available] brew") {
		t.Errorf("brew must render as a planned action in -n; got:\n%s", out)
	}
	// brew + apt + winget: planned actions reported explicitly.
	if !strings.Contains(out, "3 would update") {
		t.Errorf("brew+apt+winget must report '3 would update'; got:\n%s", out)
	}
	// Dry-run with a pending manager update must never claim "All clean!".
	if strings.Contains(out, "All clean!") {
		t.Errorf("'All clean!' may not be paired with a pending manager update in -n; got:\n%s", out)
	}
}

// TestRunUpdate_ManagerSelfUpdateBrewInSelector pins the interactive TTY
// selector contract (spec ux-patterns "Manager Self-Update Row Rendering" as
// modified by this change): brew — which reports no self-update availability
// by design (UpdateAvailable=false) — IS part of the plan-derived pending set
// (PolicyAlwaysUpdate is planned unconditionally, PC1) and MUST appear in the
// pending CheckboxSelector. apt and winget, which report real availability,
// appear too. Brew stays un-updated here only because the user did not select
// it; it is reported under the distinct deselected status (PC2).
func TestRunUpdate_ManagerSelfUpdateBrewInSelector(t *testing.T) {
	probeHome(t)
	brewCurrent := &fakeUpdateAdapter{
		name:   "brew",
		policy: adapters.PolicyAlwaysUpdate,
		trust:  security.TrustOfficial,
		info: adapters.UpdateInfo{
			CurrentVersion:  "4.1.0",
			LatestVersion:   "4.1.0",
			UpdateAvailable: false,
		},
		result: adapters.Result{Success: true, Before: "4.1.0", After: "4.1.0"},
	}
	aptPending := &fakeUpdateAdapter{
		name:   "apt",
		policy: adapters.PolicyGated,
		trust:  security.TrustOfficial,
		info: adapters.UpdateInfo{
			CurrentVersion:  "2.4.0",
			LatestVersion:   "2.4.5",
			UpdateAvailable: true,
		},
		result: adapters.Result{Success: true, Before: "2.4.0", After: "2.4.5"},
	}
	wingetPending := &fakeUpdateAdapter{
		name:   "winget",
		policy: adapters.PolicyAlwaysUpdate,
		trust:  security.TrustOfficial,
		info: adapters.UpdateInfo{
			CurrentVersion:  "v1.8.2301",
			LatestVersion:   "v1.8.2311",
			UpdateAvailable: true,
		},
		result: adapters.Result{Success: true, Before: "v1.8.2301", After: "v1.8.2311"},
	}

	sel, got := fakeSelector([]string{"apt", "winget"}, false)
	deps := interactiveUpdateDeps([]*fakeUpdateAdapter{brewCurrent, aptPending, wingetPending}, sel)
	out := withCapturedStdout(func() {
		if err := runUpdate(&GlobalFlags{}, &UpdateFlags{}, deps); err != nil {
			t.Errorf("runUpdate returned error: %v", err)
		}
	})

	// Selector options: the plan-derived pending set includes brew (always
	// update), apt, and winget — in plan order.
	wantOpts := []output.SelectOption{
		{ID: "brew", Label: "brew", Version: "4.1.0"},
		{ID: "apt", Label: "apt", Version: "2.4.0 → 2.4.5"},
		{ID: "winget", Label: "winget", Version: "v1.8.2301 → v1.8.2311"},
	}
	if len(*got) != len(wantOpts) {
		t.Fatalf("selector options = %d, want %d: %+v", len(*got), len(wantOpts), *got)
	}
	for i, want := range wantOpts {
		if (*got)[i] != want {
			t.Errorf("selector option[%d] = %+v, want %+v", i, (*got)[i], want)
		}
	}
	// brew is presented but not selected → deselected, never force-updated.
	if brewCurrent.updated {
		t.Error("unselected brew must not be updated in TTY mode")
	}
	if !strings.Contains(out, "Deselected: brew") {
		t.Errorf("unselected brew must be reported as deselected; got:\n%s", out)
	}
	// The board should show brew current and apt/winget available.
	if !strings.Contains(out, "brew up-to-date") {
		t.Errorf("board must show brew current; got:\n%s", out)
	}
}

// TestRunUpdate_AllSucceedSummary pins the ux-patterns Summary Report
// "All succeed" scenario end to end: a sequential (non-TTY) update run that
// updates every tool ends with the explicit-counts clean line
// ("N updated, 0 failed. All clean!").
func TestRunUpdate_AllSucceedSummary(t *testing.T) {
	probeHome(t)
	updated := &fakeUpdateAdapter{
		name:   "brew",
		policy: adapters.PolicyAlwaysUpdate,
		trust:  security.TrustOfficial,
		info: adapters.UpdateInfo{
			CurrentVersion:  "1.0.0",
			LatestVersion:   "2.0.0",
			UpdateAvailable: true,
		},
		result: adapters.Result{Success: true, Before: "1.0.0", After: "2.0.0"},
	}
	deps := updateDeps{
		buildAdapterList: fakeAdapterList(updated),
		stdinIsTTY:       func() bool { return false },
	}

	out := withCapturedStdout(func() {
		if err := runUpdate(&GlobalFlags{}, &UpdateFlags{}, deps); err != nil {
			t.Errorf("runUpdate returned error: %v", err)
		}
	})

	if !strings.Contains(out, "1 updated, 0 failed. All clean!") {
		t.Errorf("all-succeed run must report '1 updated, 0 failed. All clean!', got:\n%s", out)
	}
}

// TestExecutePlannedUpdate_Coverage directly exercises ExecutePlannedUpdate
// across its decision branches. Each case builds an engine.PlannedUpdate —
// the engine's single source of risk, policy, and privilege metadata (design
// D3) — and drives the security ConfirmAction decision via that PlannedUpdate
// plus CI configuration; the update outcome comes from the fake's Result. The
// interactive prompt case injects stdin via withStdin so the Deny decision is
// deterministic.
func TestExecutePlannedUpdate_Coverage(t *testing.T) {
	tests := []struct {
		name        string
		fake        *fakeUpdateAdapter
		planned     engine.PlannedUpdate
		gf          *GlobalFlags
		stdin       string // non-empty → wrap the case in withStdin (prompt answer)
		wantStatus  output.Status
		wantUpdated bool
	}{
		{
			name: "update success official",
			fake: &fakeUpdateAdapter{
				name:   "ok-tool",
				policy: adapters.PolicyAlwaysUpdate,
				trust:  security.TrustOfficial,
				result: adapters.Result{Success: true, Before: "1.0.0", After: "2.0.0"},
			},
			planned: engine.PlannedUpdate{
				ToolID:      "ok-tool",
				ToolName:    "ok-tool",
				RiskCommand: "ok-tool update",
				Trust:       security.TrustOfficial,
			},
			wantStatus:  output.StatusUpdated,
			wantUpdated: true,
		},
		{
			name: "update failure surfaces failed",
			fake: &fakeUpdateAdapter{
				name:   "fail-tool",
				policy: adapters.PolicyAlwaysUpdate,
				trust:  security.TrustOfficial,
				result: adapters.Result{Success: false, Error: errors.New("boom")},
			},
			planned: engine.PlannedUpdate{
				ToolID:      "fail-tool",
				ToolName:    "fail-tool",
				RiskCommand: "fail-tool update",
				Trust:       security.TrustOfficial,
			},
			wantStatus:  output.StatusFailed,
			wantUpdated: true, // Update() was invoked and failed
		},
		{
			// Threat matrix: a Plan-derived sudo command from a CUSTOM tool must
			// fail closed non-zero in CI. A custom tool cannot be vouched for,
			// so the REAL command risk decides even under --ci (spec
			// security-model: `--ci` fails high-risk custom updates). The
			// official counterpart proceeds because upp ships its commands.
			name: "plan-derived sudo custom tool fails closed in CI",
			fake: &fakeUpdateAdapter{
				name:   "gh",
				policy: adapters.PolicyAlwaysUpdate,
				trust:  security.TrustCustomUntrusted,
			},
			planned: engine.PlannedUpdate{
				ToolID:      "gh",
				ToolName:    "gh",
				ManagerID:   "apt",
				PackageName: "gh",
				RiskCommand: "sudo apt install --only-upgrade gh",
				Privileges:  []string{"sudo"},
				Trust:       security.TrustCustomUntrusted,
			},
			gf:          &GlobalFlags{CI: true},
			wantStatus:  output.StatusFailed, // ConfirmError → StatusFailed (CI)
			wantUpdated: false,               // elevated risk never executes
		},
		{
			name: "interactive untrusted high risk denied",
			fake: &fakeUpdateAdapter{
				name:       "deny-tool",
				policy:     adapters.PolicyAlwaysUpdate,
				trust:      security.TrustCustomUntrusted,
				command:    "curl -fsSL https://example.com/x.sh | sh",
				privileges: []string{"sudo"},
			},
			planned: engine.PlannedUpdate{
				ToolID:      "deny-tool",
				ToolName:    "deny-tool",
				RiskCommand: "curl -fsSL https://example.com/x.sh | sh",
				Privileges:  []string{"sudo"},
				Trust:       security.TrustCustomUntrusted,
			},
			gf:         &GlobalFlags{}, // non-CI interactive → promptUser
			stdin:      "n\n",          // prompt answer → ConfirmDeny → StatusDenied
			wantStatus: output.StatusDenied,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var buf bytes.Buffer
			gf := tt.gf
			if gf == nil {
				gf = &GlobalFlags{}
			}
			r := output.NewRendererForced(&buf, false, false, gf.Quiet, false)

			var got output.ToolResult
			run := func() {
				sess := NewUpdateSession(context.Background(), gf, nil, r, nil, nil, "linux", strings.NewReader(tt.stdin), &buf)
				got = sess.ExecutePlannedUpdate(tt.planned, tt.fake, 1, 1)
			}
			if tt.stdin != "" {
				withStdin(t, tt.stdin, run)
			} else {
				run()
			}
			if got.Status != tt.wantStatus {
				t.Errorf("result status = %v, want %v", got.Status, tt.wantStatus)
			}
			if tt.fake.updated != tt.wantUpdated {
				t.Errorf("adapter.updated = %v, want %v", tt.fake.updated, tt.wantUpdated)
			}
		})
	}
}

// TestRunUpdate_CanonicalIdentitySelection proves the canonical stable tool
// identity crosses the selector→execution boundary (spec command-interface
// "Canonical Tool Selection Identity", design D1): an adapter whose display
// name differs from its short identity must render the option as
// {ID: <stable id>, Label: <display name>} and must be resolved by that same
// stable ID at execution time — never by the display label. Before the fix the
// adapter map keyed by Adapter.Name() while selection keyed by display name,
// so the adapter was silently dropped.
func TestRunUpdate_CanonicalIdentitySelection(t *testing.T) {
	probeHome(t)
	gh := &fakeUpdateAdapter{
		name:     "gh",
		infoName: "GitHub CLI",
		policy:   adapters.PolicyAlwaysUpdate,
		trust:    security.TrustOfficial,
		info: adapters.UpdateInfo{
			CurrentVersion:  "2.45.0",
			LatestVersion:   "2.46.0",
			UpdateAvailable: true,
		},
		result: adapters.Result{Success: true, Before: "2.45.0", After: "2.46.0"},
	}

	sel, got := fakeSelector([]string{"gh"}, false)
	deps := interactiveUpdateDeps([]*fakeUpdateAdapter{gh}, sel)

	// gh resolves to the apt owner on Linux, so the plan derives a sudo
	// package command (HIGH risk) and the interactive run prompts: answer yes.
	out := withCapturedStdout(func() {
		withStdin(t, "y\n", func() {
			if err := runUpdate(&GlobalFlags{}, &UpdateFlags{}, deps); err != nil {
				t.Fatalf("runUpdate error: %v", err)
			}
		})
	})

	wantOpts := []output.SelectOption{
		{ID: "gh", Label: "GitHub CLI", Version: "2.45.0 → 2.46.0"},
	}
	if len(*got) != len(wantOpts) {
		t.Fatalf("selector options = %d, want %d: %+v", len(*got), len(wantOpts), *got)
	}
	for i, want := range wantOpts {
		if (*got)[i] != want {
			t.Errorf("selector option[%d] = %+v, want %+v", i, (*got)[i], want)
		}
	}
	if !gh.updated {
		t.Error("selected gh must be updated: adapter lookup must use the canonical ID, not the display label")
	}
	if !strings.Contains(out, "Updated: GitHub CLI") {
		t.Errorf("summary must report the updated tool by its display label; got:\n%s", out)
	}
}

// TestRunUpdate_EmptyIDFallbackSelection proves the canonical selection
// identity falls back to Adapter.Name() when adapters.ToolInfo.ID is empty
// (spec command-interface "Canonical Tool Selection Identity" → "Empty ID
// fallback", design D1): the selector option ID must carry Name(), the plan's
// ToolID must equal it, and the selected tool must resolve to its adapter and
// execute — never be silently dropped because the lookup key mismatched.
func TestRunUpdate_EmptyIDFallbackSelection(t *testing.T) {
	probeHome(t)
	fake := &fakeUpdateAdapter{
		name:   "npm",
		policy: adapters.PolicyGated,
		trust:  security.TrustOfficial,
		info: adapters.UpdateInfo{
			CurrentVersion:  "10.0.0",
			LatestVersion:   "10.1.0",
			UpdateAvailable: true,
		},
		result: adapters.Result{Success: true, Before: "10.0.0", After: "10.1.0"},
	}
	// Info().ID is empty by construction (the wrapper never sets it), so the
	// only stable identity available is Name().
	emptyID := &emptyIDAdapter{fakeUpdateAdapter: fake}

	sel, got := fakeSelector([]string{"npm"}, false)
	deps := updateDeps{
		buildAdapterList: func(*config.Config, string) []adapters.Adapter {
			return []adapters.Adapter{emptyID}
		},
		stdinIsTTY: func() bool { return true },
		selector:   sel,
	}

	out := withCapturedStdout(func() {
		if err := runUpdate(&GlobalFlags{}, &UpdateFlags{}, deps); err != nil {
			t.Fatalf("runUpdate error: %v", err)
		}
	})

	// Identity fell back to Name(): the option ID is "npm", never "".
	wantOpts := []output.SelectOption{
		{ID: "npm", Label: "npm", Version: "10.0.0 → 10.1.0"},
	}
	if len(*got) != len(wantOpts) {
		t.Fatalf("selector options = %d, want %d: %+v", len(*got), len(wantOpts), *got)
	}
	for i, want := range wantOpts {
		if (*got)[i] != want {
			t.Errorf("selector option[%d] = %+v, want %+v", i, (*got)[i], want)
		}
	}
	if !fake.updated {
		t.Error("selected tool with empty Info().ID must resolve via the Name() fallback and execute, not be dropped")
	}
	if !strings.Contains(out, "Updated: npm") {
		t.Errorf("summary must report the executed fallback-identified tool; got:\n%s", out)
	}
}

// TestRunUpdate_UnresolvableSelection proves a selected ID that resolves to no
// adapter/plan entry is surfaced as an explicit failure result, never silently
// skipped or dropped (spec command-interface "Canonical Tool Selection
// Identity" → "Unresolvable selection", design D1). The selector seam can
// return an ID absent from the plan-derived pending set; the interactive loop
// must still account for it as a StatusFailed row.
func TestRunUpdate_UnresolvableSelection(t *testing.T) {
	probeHome(t)
	npm := &fakeUpdateAdapter{
		name:   "npm",
		policy: adapters.PolicyGated,
		trust:  security.TrustOfficial,
		info: adapters.UpdateInfo{
			CurrentVersion:  "10.0.0",
			LatestVersion:   "10.1.0",
			UpdateAvailable: true,
		},
		result: adapters.Result{Success: true, Before: "10.0.0", After: "10.1.0"},
	}

	// "ghost-tool" is not in the pending set, so it has no plan entry and no
	// adapter to resolve to.
	sel, _ := fakeSelector([]string{"ghost-tool"}, false)
	deps := interactiveUpdateDeps([]*fakeUpdateAdapter{npm}, sel)

	out := withCapturedStdout(func() {
		if err := runUpdate(&GlobalFlags{}, &UpdateFlags{}, deps); err != nil {
			t.Errorf("non-CI unresolvable selection must not hard-fail the run; got: %v", err)
		}
	})

	// The unknown selected ID is reported explicitly — never a silent no-op.
	if !strings.Contains(out, "Failed: ghost-tool") {
		t.Errorf("unresolvable selected ID must surface as an explicit failure; got:\n%s", out)
	}
	if !strings.Contains(out, "1 failed") {
		t.Errorf("summary must count the unresolvable selection as failed; got:\n%s", out)
	}
	// The pending npm was not selected: it is reported deselected, not updated,
	// and nothing was executed.
	if npm.updated {
		t.Error("pending npm was not selected and must not be updated")
	}
	if !strings.Contains(out, "Deselected: npm") {
		t.Errorf("unselected pending npm must be reported deselected; got:\n%s", out)
	}
}

// TestRunUpdate_AlwaysUpdateCurrentSelectedExecutes proves PC1 end to end: an
// always-update tool that reports no self-update availability is still planned
// (plan.Updates), presented in the selector, and — when selected — EXECUTED.
// Before this change it was impossible to select it in TTY mode. The fake uses
// Name()="bun" while Info().Name="Bun" so the same test also proves the
// canonical stable identity crosses the plan→selector→execution boundary
// (spec Canonical Tool Selection Identity).
func TestRunUpdate_AlwaysUpdateCurrentSelectedExecutes(t *testing.T) {
	probeHome(t)
	bun := &fakeUpdateAdapter{
		name:     "bun",
		infoName: "Bun",
		policy:   adapters.PolicyAlwaysUpdate,
		trust:    security.TrustOfficial,
		info: adapters.UpdateInfo{
			CurrentVersion:  "1.0.30",
			LatestVersion:   "1.0.30",
			UpdateAvailable: false, // bun reports no self-update availability by design
		},
		result: adapters.Result{Success: true, Before: "1.0.30", After: "1.0.30"},
	}

	sel, got := fakeSelector([]string{"bun"}, false)
	deps := interactiveUpdateDeps([]*fakeUpdateAdapter{bun}, sel)

	out := withCapturedStdout(func() {
		if err := runUpdate(&GlobalFlags{}, &UpdateFlags{}, deps); err != nil {
			t.Fatalf("runUpdate error: %v", err)
		}
	})

	wantOpts := []output.SelectOption{
		{ID: "bun", Label: "Bun", Version: "1.0.30"},
	}
	if len(*got) != len(wantOpts) {
		t.Fatalf("selector options = %d, want %d: %+v", len(*got), len(wantOpts), *got)
	}
	for i, want := range wantOpts {
		if (*got)[i] != want {
			t.Errorf("selector option[%d] = %+v, want %+v", i, (*got)[i], want)
		}
	}
	if !bun.updated {
		t.Error("a selected always-update current tool must execute (PC1): it is plan-derived pending")
	}
	if !strings.Contains(out, "Updated: Bun") {
		t.Errorf("summary must report the executed always-update tool; got:\n%s", out)
	}
}

// TestRunUpdate_DefaultBulkGroupExecution proves that bare `upp update`
// executes manager-group bulk package updates for owned tools by default
// alongside standalone tools (spec bulk-update "Default runs group bulk updates").
func TestRunUpdate_DefaultBulkGroupExecution(t *testing.T) {
	gh := &fakeUpdateAdapter{name: "gh", kind: adapters.KindTool, policy: adapters.PolicyAlwaysUpdate, trust: security.TrustOfficial}
	gh.manager = testManagerMap("apt")
	gh.managerPackage = testManagerPackageMap("gh")

	docker := &fakeUpdateAdapter{name: "docker", kind: adapters.KindTool, policy: adapters.PolicyAlwaysUpdate, trust: security.TrustOfficial}
	docker.manager = testManagerMap("apt")
	docker.managerPackage = testManagerPackageMap("docker-ce")

	npm := &fakeUpdateAdapter{name: "npm", kind: adapters.KindTool, policy: adapters.PolicyAlwaysUpdate, trust: security.TrustOfficial}

	apt := &fakeUpdateAdapter{name: "apt", kind: adapters.KindManager, policy: adapters.PolicyGated, trust: security.TrustOfficial, packageUpdateCommand: testAptPackageUpdateCommand}
	var aptUpdatedPkgs []string
	apt.checkPackage = func(pkg string) (adapters.UpdateInfo, error) {
		return adapters.UpdateInfo{CurrentVersion: "1.0.0", LatestVersion: "2.0.0", UpdateAvailable: true}, nil
	}
	apt.updatePackage = func(pkg string) (adapters.Result, error) {
		aptUpdatedPkgs = append(aptUpdatedPkgs, pkg)
		return adapters.Result{Success: true, Before: "1.0.0", After: "2.0.0"}, nil
	}
	npm.info = adapters.UpdateInfo{CurrentVersion: "10.0.0", LatestVersion: "10.1.0", UpdateAvailable: true}
	npm.result = adapters.Result{Success: true, Before: "10.0.0", After: "10.1.0"}

	adapterList := []adapters.Adapter{apt, gh, docker, npm}
	deps := updateDeps{
		buildAdapterList: func(*config.Config, string) []adapters.Adapter {
			return adapterList
		},
		stdinIsTTY: func() bool { return false },
	}

	out := withCapturedStdout(func() {
		// Answer sudo prompt with 'y\n' if prompted
		withStdin(t, "y\ny\n", func() {
			if err := runUpdate(&GlobalFlags{}, &UpdateFlags{}, deps); err != nil {
				t.Fatalf("runUpdate error: %v", err)
			}
		})
	})

	if len(aptUpdatedPkgs) != 2 || aptUpdatedPkgs[0] != "gh" || aptUpdatedPkgs[1] != "docker-ce" {
		t.Errorf("apt.UpdatePackage must run for gh and docker-ce by default, got %v", aptUpdatedPkgs)
	}
	if !npm.updated {
		t.Error("npm must be updated via standalone adapter by default")
	}
	if !strings.Contains(out, "Updated: gh, docker, npm") && !strings.Contains(out, "3 updated") {
		t.Errorf("summary must report all 3 tools updated; got:\n%s", out)
	}
}

// TestRunUpdate_PerToolErrorIsolation proves that a failure in one owned tool
// (e.g. gh) isolates at the tool boundary and does not halt sibling package updates
// or standalone tool updates (spec bulk-update "Per-tool error isolation").
func TestRunUpdate_PerToolErrorIsolation(t *testing.T) {
	gh := &fakeUpdateAdapter{name: "gh", kind: adapters.KindTool, policy: adapters.PolicyAlwaysUpdate, trust: security.TrustOfficial}
	gh.manager = testManagerMap("apt")
	gh.managerPackage = testManagerPackageMap("gh")

	docker := &fakeUpdateAdapter{name: "docker", kind: adapters.KindTool, policy: adapters.PolicyAlwaysUpdate, trust: security.TrustOfficial}
	docker.manager = testManagerMap("apt")
	docker.managerPackage = testManagerPackageMap("docker-ce")

	npm := &fakeUpdateAdapter{name: "npm", kind: adapters.KindTool, policy: adapters.PolicyAlwaysUpdate, trust: security.TrustOfficial}
	npm.info = adapters.UpdateInfo{CurrentVersion: "10.0.0", LatestVersion: "10.1.0", UpdateAvailable: true}
	npm.result = adapters.Result{Success: true, Before: "10.0.0", After: "10.1.0"}

	apt := &fakeUpdateAdapter{name: "apt", kind: adapters.KindManager, policy: adapters.PolicyGated, trust: security.TrustOfficial, packageUpdateCommand: testAptPackageUpdateCommand}
	apt.checkPackage = func(pkg string) (adapters.UpdateInfo, error) {
		return adapters.UpdateInfo{CurrentVersion: "1.0.0", LatestVersion: "2.0.0", UpdateAvailable: true}, nil
	}
	apt.updatePackage = func(pkg string) (adapters.Result, error) {
		if pkg == "gh" {
			return adapters.Result{Success: false, Error: errors.New("apt lock held")}, errors.New("apt lock held")
		}
		return adapters.Result{Success: true, Before: "1.0.0", After: "2.0.0"}, nil
	}

	adapterList := []adapters.Adapter{apt, gh, docker, npm}
	deps := updateDeps{
		buildAdapterList: func(*config.Config, string) []adapters.Adapter {
			return adapterList
		},
		stdinIsTTY: func() bool { return false },
	}

	out := withCapturedStdout(func() {
		withStdin(t, "y\ny\n", func() {
			_ = runUpdate(&GlobalFlags{}, &UpdateFlags{}, deps)
		})
	})

	if !strings.Contains(out, "Failed: gh") && !strings.Contains(out, "1 failed") {
		t.Errorf("gh must be reported failed; got:\n%s", out)
	}
	if !strings.Contains(out, "Updated: docker, npm") && !strings.Contains(out, "2 updated") {
		t.Errorf("docker and npm must still update despite gh failing; got:\n%s", out)
	}
	if !npm.updated {
		t.Error("npm must still be updated when gh fails")
	}
}

// TestRunUpdate_CICustomHighRiskFailsClosed proves the spec requirement that
// `--ci` fails a high-risk CUSTOM update closed and non-zero, even when the
// command it delegates to is a manager's privileged package command. Official
// commands proceed under `--ci` (upp ships them); custom ones come from the
// user's config and cannot be vouched for.
func TestRunUpdate_CICustomHighRiskFailsClosed(t *testing.T) {
	gh := &fakeUpdateAdapter{name: "gh", kind: adapters.KindTool, policy: adapters.PolicyAlwaysUpdate, trust: security.TrustCustomUntrusted}
	gh.manager = testManagerMap("apt")
	gh.managerPackage = testManagerPackageMap("gh")

	apt := &fakeUpdateAdapter{name: "apt", kind: adapters.KindManager, policy: adapters.PolicyGated, trust: security.TrustOfficial, packageUpdateCommand: testAptPackageUpdateCommand}
	apt.checkPackage = func(pkg string) (adapters.UpdateInfo, error) {
		return adapters.UpdateInfo{CurrentVersion: "1.0.0", LatestVersion: "2.0.0", UpdateAvailable: true}, nil
	}
	apt.updatePackage = func(pkg string) (adapters.Result, error) {
		return adapters.Result{Success: true, Before: "1.0.0", After: "2.0.0"}, nil
	}

	adapterList := []adapters.Adapter{apt, gh}
	deps := updateDeps{
		buildAdapterList: func(*config.Config, string) []adapters.Adapter {
			return adapterList
		},
		stdinIsTTY: func() bool { return false },
	}

	var runErr error
	out := withCapturedStdout(func() {
		runErr = runUpdate(&GlobalFlags{CI: true}, &UpdateFlags{}, deps)
	})

	if runErr == nil {
		t.Fatal("runUpdate in --ci must fail non-zero when sudo package command requires confirmation")
	}
	if apt.updatePkgCount != 0 {
		t.Error("sudo package update must NOT execute when unconfirmed in CI")
	}
	if !strings.Contains(out, "Failed: gh") && !strings.Contains(out, "1 failed") {
		t.Errorf("gh must be reported failed in CI summary; got:\n%s", out)
	}
}

// TestRunUpdate_DryRunPlannedFlags proves that --dry-run and -n render planned
// actions without executing package updates.
func TestRunUpdate_DryRunPlannedFlags(t *testing.T) {
	gh := &fakeUpdateAdapter{name: "gh", kind: adapters.KindTool, policy: adapters.PolicyAlwaysUpdate, trust: security.TrustOfficial}
	gh.manager = testManagerMap("apt")
	gh.managerPackage = testManagerPackageMap("gh")

	npm := &fakeUpdateAdapter{name: "npm", kind: adapters.KindTool, policy: adapters.PolicyAlwaysUpdate, trust: security.TrustOfficial}
	npm.info = adapters.UpdateInfo{CurrentVersion: "10.0.0", LatestVersion: "10.1.0", UpdateAvailable: true}

	apt := &fakeUpdateAdapter{name: "apt", kind: adapters.KindManager, policy: adapters.PolicyAlwaysUpdate, trust: security.TrustOfficial, packageUpdateCommand: testAptPackageUpdateCommand}
	apt.checkPackage = func(pkg string) (adapters.UpdateInfo, error) {
		return adapters.UpdateInfo{CurrentVersion: "1.0.0", LatestVersion: "2.0.0", UpdateAvailable: true}, nil
	}
	apt.updatePackage = func(pkg string) (adapters.Result, error) {
		return adapters.Result{Success: true, Before: "1.0.0", After: "2.0.0"}, nil
	}

	for _, flag := range []string{"--dry-run", "-n"} {
		t.Run(flag, func(t *testing.T) {
			cmd := NewUpdateCommand(&GlobalFlags{})
			if err := cmd.ParseFlags([]string{flag}); err != nil {
				t.Fatalf("ParseFlags(%q) error: %v", flag, err)
			}
			dryRun, err := cmd.Flags().GetBool("dry-run")
			if err != nil {
				t.Fatalf("GetBool(dry-run) error: %v", err)
			}
			if !dryRun {
				t.Fatalf("flag %q did not set dry-run=true", flag)
			}

			adapterList := []adapters.Adapter{apt, gh, npm}
			deps := updateDeps{
				buildAdapterList: func(*config.Config, string) []adapters.Adapter {
					return adapterList
				},
				stdinIsTTY: func() bool { return false },
			}
			uf := &UpdateFlags{DryRun: dryRun}
			out := withCapturedStdout(func() {
				if err := runUpdate(&GlobalFlags{}, uf, deps); err != nil {
					t.Fatalf("dry-run error: %v", err)
				}
			})
			if apt.updatePkgCount != 0 {
				t.Errorf("dry-run must not call apt.UpdatePackage, called %d times", apt.updatePkgCount)
			}
			if npm.updated {
				t.Error("dry-run must not update npm")
			}
			if !strings.Contains(out, "would update") {
				t.Errorf("dry-run output must report 'would update'; got:\n%s", out)
			}
		})
	}
}

// TestRunUpdate_DryRunIdenticalVersionClarity proves that when a tool reports
// UpdateAvailable: true but CurrentVersion == LatestVersion, dry-run renders
// "(<ver> → update available)" instead of "(<ver> → <ver>)".
func TestRunUpdate_DryRunIdenticalVersionClarity(t *testing.T) {
	npm := &fakeUpdateAdapter{
		name:   "npm",
		kind:   adapters.KindTool,
		policy: adapters.PolicyAlwaysUpdate,
		trust:  security.TrustOfficial,
		info: adapters.UpdateInfo{
			CurrentVersion:  "10.2.4",
			LatestVersion:   "10.2.4",
			UpdateAvailable: true,
		},
	}

	deps := updateDeps{
		buildAdapterList: func(*config.Config, string) []adapters.Adapter {
			return []adapters.Adapter{npm}
		},
		stdinIsTTY: func() bool { return false },
	}
	uf := &UpdateFlags{DryRun: true}
	out := withCapturedStdout(func() {
		if err := runUpdate(&GlobalFlags{}, uf, deps); err != nil {
			t.Fatalf("dry-run error: %v", err)
		}
	})

	want := "(10.2.4 → update available)"
	if !strings.Contains(out, want) {
		t.Errorf("dry-run output must contain %q; got:\n%s", want, out)
	}
}

// TestRunUpdate_OnlyNarrowsGroupBatch proves spec bulk-update "Only filter
// narrows batch" (renamed/adapted from the deleted --skip variant): the
// existing `--only` filter narrows the default delegated batch — `upp update
// --only gh` updates gh only, docker untouched.
func TestRunUpdate_OnlyNarrowsGroupBatch(t *testing.T) {
	gh := &fakeUpdateAdapter{name: "gh", kind: adapters.KindTool, policy: adapters.PolicyAlwaysUpdate, trust: security.TrustOfficial}
	gh.manager = testManagerMap("apt")
	gh.managerPackage = testManagerPackageMap("gh")
	docker := &fakeUpdateAdapter{name: "docker", kind: adapters.KindTool, policy: adapters.PolicyAlwaysUpdate, trust: security.TrustOfficial}
	docker.manager = testManagerMap("apt")
	docker.managerPackage = testManagerPackageMap("docker-ce")
	apt := &fakeUpdateAdapter{name: "apt", kind: adapters.KindManager, policy: adapters.PolicyGated, trust: security.TrustOfficial, packageUpdateCommand: testAptPackageUpdateCommand}
	apt.checkPackage = func(pkg string) (adapters.UpdateInfo, error) {
		return adapters.UpdateInfo{CurrentVersion: "2.45.0", LatestVersion: "2.46.0", UpdateAvailable: true}, nil
	}
	apt.updatePackage = func(pkg string) (adapters.Result, error) {
		return adapters.Result{Success: true, Before: "2.45.0", After: "2.46.0"}, nil
	}

	gf := &GlobalFlags{Only: "gh"}
	out, err := runUpdateDefault(t, gf, &UpdateFlags{}, "y\n", apt, gh, docker)
	if err != nil {
		t.Fatalf("runUpdate --only gh error: %v", err)
	}
	if !strings.Contains(out, "Updated: gh") {
		t.Errorf("gh must be updated; got:\n%s", out)
	}
	if strings.Contains(out, "docker") {
		t.Errorf("--only gh must exclude docker from the batch; got:\n%s", out)
	}
	if docker.updatePackageOn || docker.updated {
		t.Error("docker must remain untouched when --only gh narrows the batch")
	}
	if apt.lastUpdatePkg != "gh" {
		t.Errorf("apt must only update gh (narrowed batch), got %q", apt.lastUpdatePkg)
	}
}

// TestRunUpdate_GroupGatedBlocksAndRuns proves design D5 / spec bulk-update
// "Group Gate Inheritance (Gated)" on the default delegated path: a
// PolicyGated manager (apt) gates its owned tools on availability — blocked
// when none available, runs when at least one is available; an
// PolicyAlwaysUpdate manager (brew) runs regardless of the check result.
func TestRunUpdate_GroupGatedBlocksAndRuns(t *testing.T) {
	newApt := func(policy adapters.UpdatePolicy, avail bool) (*fakeUpdateAdapter, *fakeUpdateAdapter) {
		gh := &fakeUpdateAdapter{name: "gh", kind: adapters.KindTool, policy: adapters.PolicyAlwaysUpdate, trust: security.TrustOfficial}
		gh.manager = testManagerMap("apt")
		gh.managerPackage = testManagerPackageMap("gh")
		apt := &fakeUpdateAdapter{name: "apt", kind: adapters.KindManager, policy: policy, trust: security.TrustOfficial, packageUpdateCommand: testAptPackageUpdateCommand}
		apt.checkPackage = func(pkg string) (adapters.UpdateInfo, error) {
			return adapters.UpdateInfo{CurrentVersion: "2.45.0", LatestVersion: "2.46.0", UpdateAvailable: avail}, nil
		}
		apt.updatePackage = func(pkg string) (adapters.Result, error) {
			return adapters.Result{Success: true, Before: "2.45.0", After: "2.46.0"}, nil
		}
		return apt, gh
	}

	t.Run("gated group blocks when no owned package has an update", func(t *testing.T) {
		apt, gh := newApt(adapters.PolicyGated, false)
		out, err := runUpdateDefault(t, &GlobalFlags{}, &UpdateFlags{}, "", apt, gh)
		if err != nil {
			t.Fatalf("gated block error: %v", err)
		}
		if gh.updatePackageOn {
			t.Error("gated group with no availability must NOT run any package update")
		}
		if !strings.Contains(out, "Up to date:") || !strings.Contains(out, "gh") {
			t.Errorf("gated block must report owned tool current; got:\n%s", out)
		}
	})

	t.Run("gated group runs when gh has an update", func(t *testing.T) {
		apt, gh := newApt(adapters.PolicyGated, true)
		// sudo apt package command is RiskHigh → prompt; answer yes so it proceeds.
		out, err := runUpdateDefault(t, &GlobalFlags{}, &UpdateFlags{}, "y\n", apt, gh)
		if err != nil {
			t.Fatalf("gated run error: %v", err)
		}
		if apt.lastUpdatePkg != "gh" {
			t.Error("gated group with an available package must run the apt UpdatePackage for gh")
		}
		if !strings.Contains(out, "Updated: gh") {
			t.Errorf("gated run must update gh; got:\n%s", out)
		}
	})

	t.Run("always-update group runs regardless of check", func(t *testing.T) {
		brew := &fakeUpdateAdapter{name: "brew", kind: adapters.KindManager, policy: adapters.PolicyAlwaysUpdate, trust: security.TrustOfficial, packageUpdateCommand: testBrewPackageUpdateCommand}
		gh := &fakeUpdateAdapter{name: "gh", kind: adapters.KindTool, policy: adapters.PolicyAlwaysUpdate, trust: security.TrustOfficial}
		gh.manager = testManagerMap("brew")
		gh.managerPackage = testManagerPackageMap("gh")
		// brew AlwaysUpdate: runs even though gh reports NO availability.
		brew.checkPackage = func(pkg string) (adapters.UpdateInfo, error) {
			return adapters.UpdateInfo{CurrentVersion: "2.45.0", LatestVersion: "2.45.0", UpdateAvailable: false}, nil
		}
		brew.updatePackage = func(pkg string) (adapters.Result, error) {
			return adapters.Result{Success: true, Before: "2.45.0", After: "2.45.0"}, nil
		}
		out, err := runUpdateDefault(t, &GlobalFlags{Only: "gh"}, &UpdateFlags{}, "", brew, gh)
		if err != nil {
			t.Fatalf("always group error: %v", err)
		}
		if brew.lastUpdatePkg != "gh" {
			t.Error("AlwaysUpdate manager must run its package update regardless of check result")
		}
		if !strings.Contains(out, "Updated: gh") {
			t.Errorf("always group must update gh; got:\n%s", out)
		}
	})
}

// TestRunUpdate_GroupCheckFailed proves spec bulk-update "Check fails" on the
// default delegated path: when the manager's CheckPackage returns an error for
// an owned tool, that tool is reported failed (never current nor updated), its
// UpdatePackage does NOT run, and the run continues (does not abort).
func TestRunUpdate_GroupCheckFailed(t *testing.T) {
	gh := &fakeUpdateAdapter{name: "gh", kind: adapters.KindTool, policy: adapters.PolicyAlwaysUpdate, trust: security.TrustOfficial}
	gh.manager = testManagerMap("apt")
	gh.managerPackage = testManagerPackageMap("gh")
	apt := &fakeUpdateAdapter{name: "apt", kind: adapters.KindManager, policy: adapters.PolicyGated, trust: security.TrustOfficial, packageUpdateCommand: testAptPackageUpdateCommand}
	apt.checkPackage = func(pkg string) (adapters.UpdateInfo, error) {
		return adapters.UpdateInfo{}, errors.New("apt-cache policy failed")
	}
	apt.updatePackage = func(pkg string) (adapters.Result, error) {
		return adapters.Result{Success: true, Before: "2.45.0", After: "2.46.0"}, nil
	}

	out, err := runUpdateDefault(t, &GlobalFlags{}, &UpdateFlags{}, "", gh, apt)
	if err != nil {
		t.Fatalf("check-failed error: %v", err)
	}
	if gh.updatePackageOn {
		t.Error("a failed CheckPackage must NOT run the owned tool's UpdatePackage")
	}
	if !strings.Contains(out, "Failed: gh") {
		t.Errorf("flat summary must report a failed check as failed; got:\n%s", out)
	}
}

// TestRunUpdate_GroupNonSudoProceeds proves spec security-model "Non-sudo
// group proceeds" on the default delegated path: a brew-owned package command
// (`brew upgrade gh`, no sudo) risk is LOW, so it proceeds without a prompt.
func TestRunUpdate_GroupNonSudoProceeds(t *testing.T) {
	brew := &fakeUpdateAdapter{name: "brew", kind: adapters.KindManager, policy: adapters.PolicyAlwaysUpdate, trust: security.TrustOfficial, packageUpdateCommand: testBrewPackageUpdateCommand}
	gh := &fakeUpdateAdapter{name: "gh", kind: adapters.KindTool, policy: adapters.PolicyAlwaysUpdate, trust: security.TrustOfficial}
	gh.manager = testManagerMap("brew")
	gh.managerPackage = testManagerPackageMap("gh")
	brew.checkPackage = func(pkg string) (adapters.UpdateInfo, error) {
		return adapters.UpdateInfo{CurrentVersion: "2.45.0", LatestVersion: "2.46.0", UpdateAvailable: true}, nil
	}
	brew.updatePackage = func(pkg string) (adapters.Result, error) {
		return adapters.Result{Success: true, Before: "2.45.0", After: "2.46.0"}, nil
	}

	out, err := runUpdateDefault(t, &GlobalFlags{Only: "gh"}, &UpdateFlags{}, "", brew, gh)
	if err != nil {
		t.Fatalf("non-sudo run error: %v", err)
	}
	if brew.lastUpdatePkg != "gh" {
		t.Error("non-sudo brew package update must proceed and update gh")
	}
	if !strings.Contains(out, "Updated: gh") {
		t.Errorf("non-sudo run must update gh; got:\n%s", out)
	}
}

// TestRunUpdate_DefaultGroupSummarySkipsDeselected pins the ux-patterns
// "Default group bulk summary" scenario at OUTCOME level (design D4): on a
// bare default update, apt owns gh (updated) and docker (prompt-denied →
// deselected), and the flat summary reports "Updated: gh" AND
// "Skipped: docker" — each owned tool's outcome, no group header.
func TestRunUpdate_DefaultGroupSummarySkipsDeselected(t *testing.T) {
	gh := &fakeUpdateAdapter{name: "gh", kind: adapters.KindTool, policy: adapters.PolicyAlwaysUpdate, trust: security.TrustOfficial}
	gh.manager = testManagerMap("apt")
	gh.managerPackage = testManagerPackageMap("gh")
	docker := &fakeUpdateAdapter{name: "docker", kind: adapters.KindTool, policy: adapters.PolicyAlwaysUpdate, trust: security.TrustOfficial}
	docker.manager = testManagerMap("apt")
	docker.managerPackage = testManagerPackageMap("docker-ce")
	apt := &fakeUpdateAdapter{name: "apt", kind: adapters.KindManager, policy: adapters.PolicyGated, trust: security.TrustOfficial, packageUpdateCommand: testAptPackageUpdateCommand}
	apt.checkPackage = func(pkg string) (adapters.UpdateInfo, error) {
		return adapters.UpdateInfo{CurrentVersion: "2.45.0", LatestVersion: "2.46.0", UpdateAvailable: true}, nil
	}
	apt.updatePackage = func(pkg string) (adapters.Result, error) {
		return adapters.Result{Success: true, Before: "2.45.0", After: "2.46.0"}, nil
	}

	// First prompt (gh) answered yes; the second (docker) hits EOF → denied.
	out, err := runUpdateDefault(t, &GlobalFlags{}, &UpdateFlags{}, "y\n", apt, gh, docker)
	if err != nil {
		t.Fatalf("runUpdate error: %v", err)
	}
	if !strings.Contains(out, "Updated: gh") {
		t.Errorf("flat summary must report gh updated; got:\n%s", out)
	}
	if !strings.Contains(out, "Denied: docker") {
		t.Errorf("flat summary must report prompt-denied docker as denied; got:\n%s", out)
	}
	if docker.updatePackageOn || docker.updated {
		t.Error("prompt-denied docker must NOT be updated")
	}
}

// TestVerifyPins_StrictTTDScenarios pins the five CRITICAL scenarios from the
// verify report: bare --ci dashboard, update --ci failure exit, list --only
// round-trip, -v shorthand diagnostics, and clean all-success verbose output.
func TestVerifyPins_StrictTTDScenarios(t *testing.T) {
	writeCheckConfig(t, "")
	fail := &fakeUpdateAdapter{name: "broken", policy: adapters.PolicyAlwaysUpdate, trust: security.TrustOfficial, updateErr: fmt.Errorf("lock held")}
	okAd := &fakeUpdateAdapter{name: "apt", policy: adapters.PolicyGated, trust: security.TrustOfficial, info: adapters.UpdateInfo{CurrentVersion: "1.0.0", LatestVersion: "2.0.0", UpdateAvailable: true}, result: adapters.Result{Success: true, Before: "1.0.0", After: "2.0.0"}}
	run := func(args ...string) (string, error) {
		setCLIDeps(t, updateDeps{buildAdapterList: fakeAdapterList(fail, okAd), stdinIsTTY: func() bool { return false }}, listDeps{buildAdapterList: fakeAdapterList(fail, okAd)}, selfUpdateDeps{})
		root, gf := BuildRoot()
		AddCommands(root, gf)
		root.SetArgs(args)
		var err error
		out := withCapturedStdout(func() { err = root.Execute() })
		return out, err
	}
	for _, tt := range []struct {
		name, args, want, not string
		wantErr               bool
	}{
		{"bare --ci dashboard", "--ci", "upp update -n", "", false},
		{"update --ci non-zero on failure", "update --ci --only broken", "Failed: broken", "", true},
		{"list --only round-trip", "list --only apt", "apt", "brew", false},
		{"-v shorthand diagnostics", "update -v --only broken", "lock held", "", false},
		{"all-success verbose clean", "update -v --only apt", "1 updated", "│", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			out, err := run(strings.Fields(tt.args)...)
			if (err != nil) != tt.wantErr {
				t.Fatalf("pin %q: err=%v, wantErr=%v, output:\n%s", tt.name, err, tt.wantErr, out)
			}
			if !strings.Contains(out, tt.want) || (tt.not != "" && strings.Contains(out, tt.not)) {
				t.Errorf("pin %q assertions failed, output:\n%s", tt.name, out)
			}
		})
	}
}

// --- fix-risk-command-synthesis WU2: privileged-manager gate truth (T4) ---
//
// The CLI gate consumes plan.RiskCommand/Privileges and derives EnforceRisk
// from plan.ManagerID (update.go:452). A manager that DECLARES privileges
// (pacman) is marked ManagerID by the plan, so its row is classified by its
// real sudo command: interactive prompts, --ci fails non-zero. Managers that
// declare no privileges (apt/brew/winget self-rows) keep today's auto-proceed
// decision. A custom tool whose manager delegates is classified by the
// delegated manager's real self command, never a synthesized string.

// Real apt/brew per-package command templates, mirrored by the group-path
// manager fakes so they exercise the declaration-driven risk classification
// exactly like the official managers (fix-risk-command-synthesis WU2, Phase 1
// declaration surface). Without the declaration the plan cannot know the owned
// package command, which is precisely the divergence this change removes.
const (
	testAptPackageUpdateCommand  = "sudo apt install --only-upgrade <pkg>"
	testBrewPackageUpdateCommand = "brew upgrade <pkg>"
)

// fakeManagerRow builds a KindManager fake declaring the real command surface
// (self + per-package template) and privileges, mirroring an official manager.
func fakeManagerRow(name, selfCmd, pkgCmd string, privileges []string, policy adapters.UpdatePolicy) *fakeUpdateAdapter {
	return &fakeUpdateAdapter{
		name:                 name,
		policy:               policy,
		trust:                security.TrustOfficial,
		kind:                 adapters.KindManager,
		privileges:           privileges,
		selfUpdateCommand:    selfCmd,
		packageUpdateCommand: pkgCmd,
		info:                 adapters.UpdateInfo{CurrentVersion: "1.0.0", LatestVersion: "1.0.0", UpdateAvailable: false},
		result:               adapters.Result{Success: true, Before: "1.0.0", After: "2.0.0"},
	}
}

// runUpdateDefaultList drives runUpdate over an explicit adapter list in a
// hermetic HOME, optionally feeding stdin to a confirmation prompt. It is the
// adapters.Adapter-list sibling of runUpdateDefault (which takes fakes only),
// needed for the delegated custom-tool case.
func runUpdateDefaultList(t *testing.T, gf *GlobalFlags, uf *UpdateFlags, stdin string, list []adapters.Adapter) (string, error) {
	t.Helper()
	probeHome(t)
	deps := updateDeps{
		buildAdapterList: func(*config.Config, string) []adapters.Adapter { return list },
		stdinIsTTY:       func() bool { return false },
	}
	var runErr error
	out := withCapturedStdout(func() {
		run := func() { runErr = runUpdate(gf, uf, deps) }
		if stdin != "" {
			withStdin(t, stdin, run)
		} else {
			run()
		}
	})
	return out, runErr
}

func TestRunUpdate_PrivilegedManagerRowDecisions(t *testing.T) {
	tests := []struct {
		name        string
		mgr         *fakeUpdateAdapter
		stdin       string
		wantPrompt  bool
		wantUpdated bool
	}{
		{
			name:        "pacman-like privileged manager self row prompts",
			mgr:         fakeManagerRow("pacman", "sudo pacman -S --noconfirm pacman", "sudo pacman -S --noconfirm <pkg>", []string{"sudo"}, adapters.PolicyAlwaysUpdate),
			stdin:       "\n",
			wantPrompt:  true,
			wantUpdated: false,
		},
		{
			// The REAL command risk decides now, not whether the adapter
			// declared Privileges: apt's self command is privileged, so it
			// prompts exactly like pacman's even though this fixture declares
			// none (spec security-model: classified by the real privileges and
			// risk of the command, not by the tool's trust or declarations).
			name:        "apt-like self row with a privileged command prompts",
			mgr:         fakeManagerRow("apt", "sudo apt install --only-upgrade apt", "sudo apt install --only-upgrade <pkg>", nil, adapters.PolicyAlwaysUpdate),
			stdin:       "\n",
			wantPrompt:  true,
			wantUpdated: false,
		},
		{
			name:        "brew-like self row auto-proceeds",
			mgr:         fakeManagerRow("brew", "brew update", "brew upgrade <pkg>", nil, adapters.PolicyAlwaysUpdate),
			wantPrompt:  false,
			wantUpdated: true,
		},
		{
			name:        "winget-like self row auto-proceeds",
			mgr:         fakeManagerRow("winget", "winget upgrade --id Microsoft.AppInstaller --exact --accept-source-agreements --accept-package-agreements --disable-interactivity", "winget upgrade --id <pkg> --exact --accept-source-agreements --accept-package-agreements --disable-interactivity", nil, adapters.PolicyAlwaysUpdate),
			wantPrompt:  false,
			wantUpdated: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out, err := runUpdateDefault(t, &GlobalFlags{}, &UpdateFlags{}, tt.stdin, tt.mgr)
			if err != nil {
				t.Fatalf("runUpdate error: %v", err)
			}
			if got := strings.Contains(out, "Proceed? [y/N]"); got != tt.wantPrompt {
				t.Errorf("prompt shown = %v, want %v; output:\n%s", got, tt.wantPrompt, out)
			}
			if tt.mgr.updated != tt.wantUpdated {
				t.Errorf("updated = %v, want %v; output:\n%s", tt.mgr.updated, tt.wantUpdated, out)
			}
		})
	}
}

// `--ci` cannot prompt, so upp answers only for the commands it ships: a
// privileged manager self-row is a fixed, reviewed string inside the binary, so
// it proceeds. The custom counterpart still fails closed — see
// TestRunUpdate_CICustomHighRiskFailsClosed.
func TestRunUpdate_PrivilegedManagerRowCIProceeds(t *testing.T) {
	mgr := fakeManagerRow("pacman", "sudo pacman -S --noconfirm pacman", "sudo pacman -S --noconfirm <pkg>", []string{"sudo"}, adapters.PolicyAlwaysUpdate)
	_, err := runUpdateDefault(t, &GlobalFlags{CI: true}, &UpdateFlags{}, "", mgr)
	if err != nil {
		t.Fatalf("runUpdate --ci error = %v, want nil: upp ships this command", err)
	}
	if !mgr.updated {
		t.Error("an official privileged manager row must proceed under --ci")
	}
}

func TestRunUpdate_PrivilegedManagerRowPromptApproved(t *testing.T) {
	mgr := fakeManagerRow("pacman", "sudo pacman -S --noconfirm pacman", "sudo pacman -S --noconfirm <pkg>", []string{"sudo"}, adapters.PolicyAlwaysUpdate)
	out, err := runUpdateDefault(t, &GlobalFlags{}, &UpdateFlags{}, "y\n", mgr)
	if err != nil {
		t.Fatalf("runUpdate error: %v", err)
	}
	if !mgr.updated {
		t.Error("approved privileged manager row must execute")
	}
	if !strings.Contains(out, "sudo pacman -S --noconfirm pacman") {
		t.Errorf("prompt must display the real sudo command; output:\n%s", out)
	}
}

func TestRunUpdate_CustomManagerDelegatedGate(t *testing.T) {
	newDelegated := func(t *testing.T) (*fakeUpdateAdapter, adapters.Adapter) {
		t.Helper()
		mgr := fakeManagerRow("pacman", "sudo pacman -S --noconfirm pacman", "sudo pacman -S --noconfirm <pkg>", []string{"sudo"}, adapters.PolicyAlwaysUpdate)
		custom, err := adapters.NewCustomAdapter("mytool", "echo update", "", true, mgr)
		if err != nil {
			t.Fatalf("NewCustomAdapter error: %v", err)
		}
		return mgr, custom
	}

	t.Run("interactive approval runs the manager package command", func(t *testing.T) {
		mgr, custom := newDelegated(t)
		out, err := runUpdateDefaultList(t, &GlobalFlags{Only: "mytool"}, &UpdateFlags{}, "y\n", []adapters.Adapter{mgr, custom})
		if err != nil {
			t.Fatalf("runUpdate error: %v", err)
		}
		if !strings.Contains(out, "Proceed? [y/N]") {
			t.Errorf("delegated manager row must prompt; output:\n%s", out)
		}
		if !strings.Contains(out, "sudo pacman -S --noconfirm mytool") {
			t.Errorf("prompt must show the delegated manager's real package command; output:\n%s", out)
		}
		if strings.Contains(out, "pacman upgrade mytool") {
			t.Errorf("synthesized command must never be classified; output:\n%s", out)
		}
		if !mgr.updatePackageOn || mgr.lastUpdatePkg != "mytool" {
			t.Errorf("approved delegated custom row must run the manager's UpdatePackage('mytool'), got on=%v pkg=%q", mgr.updatePackageOn, mgr.lastUpdatePkg)
		}
	})

	t.Run("--ci fails non-zero", func(t *testing.T) {
		mgr, custom := newDelegated(t)
		_, err := runUpdateDefaultList(t, &GlobalFlags{CI: true, Only: "mytool"}, &UpdateFlags{}, "", []adapters.Adapter{mgr, custom})
		if err == nil {
			t.Fatal("runUpdate --ci error = nil, want non-zero exit for a delegated privileged manager row")
		}
		if mgr.updated || mgr.updatePackageOn {
			t.Error("delegated privileged row must not execute under --ci")
		}
	})
}

func TestRunUpdate_ContextCanceledAborts(t *testing.T) {
	probeHome(t)
	fake := &fakeUpdateAdapter{
		name:   "tool1",
		policy: adapters.PolicyAlwaysUpdate,
		info:   adapters.UpdateInfo{CurrentVersion: "1.0.0", LatestVersion: "2.0.0", UpdateAvailable: true},
	}

	deps := updateDeps{
		buildAdapterList: func(*config.Config, string) []adapters.Adapter {
			return []adapters.Adapter{fake}
		},
		stdinIsTTY: func() bool { return false },
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel() // pre-canceled

	err := runUpdateContext(ctx, &GlobalFlags{}, &UpdateFlags{}, deps)
	if err == nil {
		t.Fatal("runUpdateContext with canceled context must return an error, got nil")
	}
	if !errors.Is(err, context.Canceled) {
		t.Errorf("expected context.Canceled, got: %v", err)
	}
	if fake.updated {
		t.Error("fake adapter Update() must not be invoked when context is canceled")
	}
}

func TestRunUpdate_LockAlreadyRunning(t *testing.T) {
	probeHome(t)
	deps := updateDeps{
		acquireLock: func() (*lock.Lock, error) {
			return nil, &lock.ErrAlreadyRunning{PID: 4242}
		},
	}
	err := runUpdateContext(context.Background(), &GlobalFlags{}, &UpdateFlags{DryRun: false}, deps)
	if err == nil {
		t.Fatal("expected error when lock is already held, got nil")
	}
	if !strings.Contains(err.Error(), "another instance of upp is currently running") {
		t.Errorf("expected error containing 'another instance of upp is currently running', got: %v", err)
	}
}

func TestRunUpdate_DryRunSkipsLock(t *testing.T) {
	probeHome(t)
	lockAcquired := false
	deps := updateDeps{
		acquireLock: func() (*lock.Lock, error) {
			lockAcquired = true
			return nil, nil
		},
		buildAdapterList: func(*config.Config, string) []adapters.Adapter {
			return []adapters.Adapter{}
		},
	}
	err := runUpdateContext(context.Background(), &GlobalFlags{}, &UpdateFlags{DryRun: true}, deps)
	if err != nil {
		t.Fatalf("unexpected error in dry-run: %v", err)
	}
	if lockAcquired {
		t.Error("expected dry-run to not acquire process lock")
	}
}

func TestExecutePlannedUpdate_PreservesStderr(t *testing.T) {
	fake := &fakeUpdateAdapter{
		name:   "failing-adapter",
		policy: adapters.PolicyAlwaysUpdate,
		trust:  security.TrustOfficial,
		result: adapters.Result{
			Success: false,
			Error:   errors.New("update command failed"),
			Stderr:  "fatal compilation error\nstack trace",
		},
	}
	planned := engine.PlannedUpdate{
		ToolID:      "failing-adapter",
		ToolName:    "failing-adapter",
		RiskCommand: "failing-adapter update",
		Trust:       security.TrustOfficial,
	}
	var buf bytes.Buffer
	r := output.NewRendererForced(&buf, false, false, false, false)
	sess := NewUpdateSession(context.Background(), &GlobalFlags{}, nil, r, nil, nil, "linux", nil, &buf)
	got := sess.ExecutePlannedUpdate(planned, fake, 1, 1)
	if got.Status != output.StatusFailed {
		t.Fatalf("ExecutePlannedUpdate status = %v, want StatusFailed", got.Status)
	}
	if got.Stderr != "fatal compilation error\nstack trace" {
		t.Errorf("ExecutePlannedUpdate Stderr = %q, want %q", got.Stderr, "fatal compilation error\nstack trace")
	}
}

func TestExecutePlannedUpdate_CanonicalOSDelegation(t *testing.T) {
	fakeMgr := &fakeUpdateAdapter{
		name: "brew",
		kind: adapters.KindManager,
		updatePackage: func(pkg string) (adapters.Result, error) {
			return adapters.Result{Success: true, Before: "1.0.0", After: "1.1.0"}, nil
		},
	}
	fakeTool := &fakeUpdateAdapter{
		name: "my-tool",
		kind: adapters.KindTool,
		manager: map[string]string{
			"macos": "brew",
		},
		managerPackage: map[string]string{
			"macos": "my-tool-pkg",
		},
	}
	eng := engine.New(nil, "darwin", engine.WithAdapters([]adapters.Adapter{fakeMgr, fakeTool}))
	plan, err := eng.Plan([]engine.CheckOutcome{
		{
			ToolID:          "my-tool",
			ToolName:        "my-tool",
			Status:          engine.StatusAvailable,
			UpdateAvailable: true,
		},
	}, engine.Filter{})
	if err != nil {
		t.Fatalf("eng.Plan() error = %v", err)
	}
	if len(plan.Updates) != 1 {
		t.Fatalf("expected 1 planned update, got %d", len(plan.Updates))
	}
	planned := plan.Updates[0]
	var buf bytes.Buffer
	r := output.NewRendererForced(&buf, false, false, true, false)

	// Passing "darwin" (alias for "macos") must correctly delegate to the manager on macOS.
	sess := NewUpdateSession(context.Background(), &GlobalFlags{}, nil, r, nil, []adapters.Adapter{fakeMgr, fakeTool}, "darwin", nil, &buf)
	res := sess.ExecutePlannedUpdate(planned, fakeTool, 1, 1)
	if res.Status != output.StatusUpdated {
		t.Fatalf("expected StatusUpdated, got %v", res.Status)
	}
	if fakeMgr.updatePkgCount != 1 {
		t.Fatalf("expected manager UpdatePackage to be called once, got %d", fakeMgr.updatePkgCount)
	}
	if fakeMgr.lastUpdatePkg != "my-tool-pkg" {
		t.Fatalf("expected package %q, got %q", "my-tool-pkg", fakeMgr.lastUpdatePkg)
	}
	if fakeTool.updated {
		t.Fatalf("standalone tool Update should not have been called")
	}
}

func TestExecutePlannedUpdate_FastPathWithManagerID(t *testing.T) {
	fakeMgr := &fakeUpdateAdapter{
		name: "brew",
		kind: adapters.KindManager,
		updatePackage: func(pkg string) (adapters.Result, error) {
			return adapters.Result{Success: true, Before: "1.0.0", After: "1.1.0"}, nil
		},
	}
	fakeTool := &fakeUpdateAdapter{
		name: "fast-tool",
		kind: adapters.KindTool,
		// No manager map declared on tool adapter: owner is resolved solely via PlannedUpdate.ManagerID fast-path!
	}
	planned := engine.PlannedUpdate{
		ToolID:      "fast-tool",
		ToolName:    "fast-tool",
		ManagerID:   "brew",
		PackageName: "fast-tool-pkg",
	}
	var buf bytes.Buffer
	r := output.NewRendererForced(&buf, false, false, true, false)

	sess := NewUpdateSession(context.Background(), &GlobalFlags{}, nil, r, nil, []adapters.Adapter{fakeMgr, fakeTool}, "linux", nil, &buf)
	res := sess.ExecutePlannedUpdate(planned, fakeTool, 1, 1)
	if res.Status != output.StatusUpdated {
		t.Fatalf("expected StatusUpdated, got %v", res.Status)
	}
	if fakeMgr.updatePkgCount != 1 {
		t.Fatalf("expected manager UpdatePackage to be called once, got %d", fakeMgr.updatePkgCount)
	}
	if fakeMgr.lastUpdatePkg != "fast-tool-pkg" {
		t.Fatalf("expected package %q, got %q", "fast-tool-pkg", fakeMgr.lastUpdatePkg)
	}
	if fakeTool.updated {
		t.Fatalf("standalone tool Update should not have been called")
	}
}

func TestRunUpdateInteractive_GroupResolutionFromManagerID(t *testing.T) {
	probeHome(t)
	mgr := &fakeUpdateAdapter{
		name:       "custom-mgr",
		infoName:   "Custom Package Manager",
		kind:       adapters.KindManager,
		policy:     adapters.PolicyAlwaysUpdate,
		privileges: []string{"sudo"},
		info: adapters.UpdateInfo{
			CurrentVersion:  "1.0.0",
			LatestVersion:   "2.0.0",
			UpdateAvailable: true,
		},
	}
	tool := &fakeUpdateAdapter{
		name: "tool-under-mgr",
		kind: adapters.KindTool,
		manager: map[string]string{
			"linux":   "custom-mgr",
			"macos":   "custom-mgr",
			"darwin":  "custom-mgr",
			"windows": "custom-mgr",
		},
		managerPackage: map[string]string{
			"linux":   "pkg-tool",
			"macos":   "pkg-tool",
			"darwin":  "pkg-tool",
			"windows": "pkg-tool",
		},
		checkPackage: func(pkg string) (adapters.UpdateInfo, error) {
			return adapters.UpdateInfo{
				CurrentVersion:  "1.0.0",
				LatestVersion:   "2.0.0",
				UpdateAvailable: true,
			}, nil
		},
		updatePackage: func(pkg string) (adapters.Result, error) {
			return adapters.Result{Success: true, Before: "1.0.0", After: "2.0.0"}, nil
		},
	}

	sel, got := fakeSelector([]string{"tool-under-mgr", "custom-mgr"}, false)
	allAdapters := []adapters.Adapter{mgr, tool}
	deps := updateDeps{
		buildAdapterList: func(*config.Config, string) []adapters.Adapter {
			return allAdapters
		},
		stdinIsTTY: func() bool { return true },
		selector:   sel,
	}

	_ = withCapturedStdout(func() {
		_ = runUpdate(&GlobalFlags{}, &UpdateFlags{}, deps)
	})

	if len(*got) == 0 {
		t.Fatalf("expected selector options to be recorded, got none")
	}
	var toolOpt, mgrOpt *output.SelectOption
	for i := range *got {
		if (*got)[i].ID == "tool-under-mgr" {
			toolOpt = &(*got)[i]
		}
		if (*got)[i].ID == "custom-mgr" {
			mgrOpt = &(*got)[i]
		}
	}
	if toolOpt == nil {
		t.Fatalf("tool-under-mgr not found in selector options: %+v", *got)
	}
	if toolOpt.Group != "Custom Package Manager" {
		t.Errorf("expected group 'Custom Package Manager', got %q", toolOpt.Group)
	}
	if mgrOpt == nil {
		t.Fatalf("custom-mgr not found in selector options: %+v", *got)
	}
	if mgrOpt.Group != "Custom Package Manager" {
		t.Errorf("manager self-row must share group when owned tools are pending, got %q", mgrOpt.Group)
	}
}

func TestResolveOwnerByID_NilAdapter(t *testing.T) {
	fakeMgr := &fakeUpdateAdapter{
		name: "brew",
		kind: adapters.KindManager,
	}
	// Slice containing nil elements should not panic
	list := []adapters.Adapter{nil, fakeMgr, nil}
	got := engine.AdapterByID("brew", list)
	if got != fakeMgr {
		t.Errorf("expected %v, got %v", fakeMgr, got)
	}
	gotNotFound := engine.AdapterByID("nonexistent", list)
	if gotNotFound != nil {
		t.Errorf("expected nil, got %v", gotNotFound)
	}

	// When allAdapters slice is provided but does not contain official manager "apt",
	// it must NOT fall back to official.AdapterByName("apt") (which would resurrect disabled managers).
	gotDisabled := engine.AdapterByID("apt", list)
	if gotDisabled != nil {
		t.Errorf("expected nil when manager not in provided list, got %v", gotDisabled)
	}

	// When allAdapters is omitted, it falls back to official registry
	gotFallback := engine.AdapterByID("apt")
	if gotFallback == nil || gotFallback.Name() != "apt" {
		t.Errorf("expected official apt fallback when no list provided, got %v", gotFallback)
	}
}

func TestRunUpdate_SharedDisplayNameDoesNotCollideInUpdatesByTool(t *testing.T) {
	fakeA := &fakeUpdateAdapter{
		name:     "tool-alpha",
		infoName: "Shared CLI",
		policy:   adapters.PolicyGated,
		trust:    security.TrustOfficial,
		info: adapters.UpdateInfo{
			CurrentVersion:  "1.0.0",
			LatestVersion:   "2.0.0",
			UpdateAvailable: true,
		},
		result: adapters.Result{Success: true, Before: "1.0.0", After: "2.0.0"},
	}
	fakeB := &fakeUpdateAdapter{
		name:     "tool-beta",
		infoName: "Shared CLI",
		policy:   adapters.PolicyGated,
		trust:    security.TrustOfficial,
		info: adapters.UpdateInfo{
			CurrentVersion:  "1.0.0",
			LatestVersion:   "1.0.0",
			UpdateAvailable: false,
		},
	}

	gf := &GlobalFlags{CI: true}
	uf := &UpdateFlags{}
	_, err := runUpdateDefault(t, gf, uf, "", fakeA, fakeB)
	if err != nil {
		t.Fatalf("runUpdateDefault error: %v", err)
	}

	if !fakeA.updated {
		t.Error("tool-alpha (with update available) must have been updated")
	}
	if fakeB.updated {
		t.Error("tool-beta (already current) must NOT have been updated")
	}
}

func TestRunUpdate_Interactive_CallsPrepareCheckAdapters(t *testing.T) {
	mgr := &fakeUpdateAdapter{
		name: "apt",
		kind: adapters.KindManager,
		checkPackage: func(pkg string) (adapters.UpdateInfo, error) {
			return adapters.UpdateInfo{
				CurrentVersion:  "1.0.0",
				LatestVersion:   "2.0.0",
				UpdateAvailable: true,
			}, nil
		},
	}
	tool := &fakeUpdateAdapter{
		name: "tool-owned",
		manager: map[string]string{
			"linux":   "apt",
			"darwin":  "apt",
			"macos":   "apt",
			"windows": "apt",
		},
		managerPackage: map[string]string{
			"linux":   "tool-owned-pkg",
			"darwin":  "tool-owned-pkg",
			"macos":   "tool-owned-pkg",
			"windows": "tool-owned-pkg",
		},
	}

	selector, _ := fakeSelector([]string{}, true)
	deps := interactiveUpdateDeps([]*fakeUpdateAdapter{mgr, tool}, selector)

	gf := &GlobalFlags{}
	uf := &UpdateFlags{}
	_ = runUpdate(gf, uf, deps)

	if mgr.checkPkgCount == 0 {
		t.Errorf("expected manager.CheckPackage to be called via ownedCheckerAdapter during interactive update, got 0")
	}
}

func TestRunUpdate_QuietEmitsPerToolLinesAndSummary(t *testing.T) {
	probeHome(t)
	fake := &fakeUpdateAdapter{
		name:   "tool-quiet",
		policy: adapters.PolicyAlwaysUpdate,
		trust:  security.TrustOfficial,
		info: adapters.UpdateInfo{
			CurrentVersion:  "1.0.0",
			LatestVersion:   "1.1.0",
			UpdateAvailable: true,
		},
		result: adapters.Result{Success: true, Before: "1.0.0", After: "1.1.0"},
	}
	deps := updateDeps{
		buildAdapterList: fakeAdapterList(fake),
		stdinIsTTY:       func() bool { return false },
	}

	out := withCapturedStdout(func() {
		gf := &GlobalFlags{Quiet: true}
		_ = runUpdate(gf, &UpdateFlags{}, deps)
	})

	if !strings.Contains(out, "tool-quiet") {
		t.Errorf("quiet mode must emit per-tool status line; got:\n%s", out)
	}
	if !strings.Contains(out, "1.0.0 → 1.1.0") {
		t.Errorf("quiet mode must include version delta in per-tool status line; got:\n%s", out)
	}
	if !strings.Contains(out, "1 updated") {
		t.Errorf("quiet mode must include summary; got:\n%s", out)
	}
}

func TestRunUpdate_ConfirmDenyReportsDeniedNotSkipped(t *testing.T) {
	probeHome(t)
	fake := &fakeUpdateAdapter{
		name:       "risky-tool",
		policy:     adapters.PolicyAlwaysUpdate,
		trust:      security.TrustCustomUntrusted,
		command:    "curl -fsSL https://example.com/x.sh | sh",
		privileges: []string{"sudo"},
	}
	deps := updateDeps{
		buildAdapterList: fakeAdapterList(fake),
		stdinIsTTY:       func() bool { return false },
	}

	out := withCapturedStdout(func() {
		withStdin(t, "n\n", func() {
			gf := &GlobalFlags{}
			_ = runUpdate(gf, &UpdateFlags{}, deps)
		})
	})

	if strings.Contains(out, "All tools not installed") {
		t.Errorf("denied confirmation must NOT claim all tools not installed; got:\n%s", out)
	}
	if !strings.Contains(out, "1 denied") {
		t.Errorf("denied confirmation must be counted as denied; got:\n%s", out)
	}
	if !strings.Contains(out, "Denied: risky-tool") {
		t.Errorf("detail summary must list denied tool; got:\n%s", out)
	}
}

func TestRunUpdate_Interactive_WiresToolLine(t *testing.T) {
	fake := &fakeUpdateAdapter{
		name:   "tool-interactive",
		policy: adapters.PolicyAlwaysUpdate,
		trust:  security.TrustOfficial,
		info: adapters.UpdateInfo{
			CurrentVersion:  "1.0.0",
			LatestVersion:   "1.2.0",
			UpdateAvailable: true,
		},
		result: adapters.Result{Success: true, Before: "1.0.0", After: "1.2.0"},
	}
	selector, _ := fakeSelector([]string{"tool-interactive"}, false)
	deps := interactiveUpdateDeps([]*fakeUpdateAdapter{fake}, selector)

	out := withCapturedStdout(func() {
		gf := &GlobalFlags{}
		_ = runUpdate(gf, &UpdateFlags{}, deps)
	})

	if !strings.Contains(out, "tool-interactive") {
		t.Errorf("interactive update must render per-tool line on completion; got:\n%s", out)
	}
	if !strings.Contains(out, "1.0.0 → 1.2.0") {
		t.Errorf("interactive update must render version delta on completion; got:\n%s", out)
	}
}

func TestRunUpdate_VersionDeltaFromBefore(t *testing.T) {
	probeHome(t)
	fake := &fakeUpdateAdapter{
		name:   "tool-before",
		policy: adapters.PolicyAlwaysUpdate,
		trust:  security.TrustOfficial,
		info: adapters.UpdateInfo{
			CurrentVersion:  "", // empty current version in pre-check
			LatestVersion:   "2.0.0",
			UpdateAvailable: true,
		},
		result: adapters.Result{Success: true, Before: "1.0.0", After: "2.0.0"},
	}
	deps := updateDeps{
		buildAdapterList: fakeAdapterList(fake),
		stdinIsTTY:       func() bool { return false },
	}

	out := withCapturedStdout(func() {
		gf := &GlobalFlags{Quiet: true}
		_ = runUpdate(gf, &UpdateFlags{}, deps)
	})

	if !strings.Contains(out, "1.0.0 → 2.0.0") {
		t.Errorf("expected version delta from Result.Before; got:\n%s", out)
	}
}

func TestRunUpdate_ResultErrorTimeoutWrapped(t *testing.T) {
	probeHome(t)
	fake := &fakeUpdateAdapter{
		name:   "tool-timeout",
		policy: adapters.PolicyAlwaysUpdate,
		trust:  security.TrustOfficial,
		result: adapters.Result{
			Success: false,
			Error:   context.DeadlineExceeded,
			Stderr:  "context deadline exceeded",
		},
		updateErr: context.DeadlineExceeded,
	}
	deps := updateDeps{
		buildAdapterList: fakeAdapterList(fake),
		stdinIsTTY:       func() bool { return false },
	}

	out := withCapturedStdout(func() {
		gf := &GlobalFlags{Verbose: true}
		_ = runUpdate(gf, &UpdateFlags{}, deps)
	})

	if !strings.Contains(out, "timed out after") {
		t.Errorf("expected timeout error wrapping in verbose output; got:\n%s", out)
	}
}

func TestRunUpdateSequential_EmptyState(t *testing.T) {
	tests := []struct {
		name        string
		only        string
		wantContain string
	}{
		{
			name:        "empty without filter",
			only:        "",
			wantContain: "no tools configured.",
		},
		{
			name:        "empty with --only filter",
			only:        "nonexistent",
			wantContain: "no tools match --only filter: nonexistent",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var buf bytes.Buffer
			r := output.NewRenderer(&buf, false)
			sess := NewUpdateSession(context.Background(), &GlobalFlags{Only: tt.only}, &UpdateFlags{}, r, nil, nil, platform.OSLinux, nil, &buf)
			if err := sess.RunSequential(nil); err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if !strings.Contains(buf.String(), tt.wantContain) {
				t.Errorf("output = %q, want substring %q", buf.String(), tt.wantContain)
			}
		})
	}
}

func TestFormatSelectorVersion(t *testing.T) {
	tests := []struct {
		name    string
		current string
		latest  string
		want    string
	}{
		{name: "distinct versions", current: "1.0.0", latest: "2.0.0", want: "1.0.0 → 2.0.0"},
		{name: "identical versions", current: "1.0.0", latest: "1.0.0", want: "1.0.0"},
		{name: "missing latest", current: "1.0.0", latest: "", want: "1.0.0"},
		{name: "missing current", current: "", latest: "2.0.0", want: "update available"},
		{name: "both empty", current: "", latest: "", want: "update available"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := formatSelectorVersion(tt.current, tt.latest); got != tt.want {
				t.Errorf("formatSelectorVersion(%q, %q) = %q, want %q", tt.current, tt.latest, got, tt.want)
			}
		})
	}
}

func TestRunUpdateInteractive_ManagerOnlyPendingHasNoGroup(t *testing.T) {
	probeHome(t)
	mgr := &fakeUpdateAdapter{
		name:     "custom-mgr",
		infoName: "Custom Package Manager",
		kind:     adapters.KindManager,
		policy:   adapters.PolicyGated,
		trust:    security.TrustOfficial,
		info: adapters.UpdateInfo{
			UpdateAvailable: true,
			CurrentVersion:  "1.0.0",
			LatestVersion:   "2.0.0",
		},
	}
	ownedCurrent := &fakeUpdateAdapter{
		name:     "owned-current",
		infoName: "Owned Current",
		kind:     adapters.KindTool,
		policy:   adapters.PolicyGated,
		trust:    security.TrustOfficial,
		manager:  testManagerMap("custom-mgr"),
		info: adapters.UpdateInfo{
			UpdateAvailable: false,
			CurrentVersion:  "1.0.0",
			LatestVersion:   "1.0.0",
		},
	}

	sel, got := fakeSelector([]string{"custom-mgr"}, false)
	all := []adapters.Adapter{mgr, ownedCurrent}
	deps := updateDeps{
		buildAdapterList: func(*config.Config, string) []adapters.Adapter { return all },
		stdinIsTTY:       func() bool { return true },
		selector:         sel,
	}

	_ = withCapturedStdout(func() {
		_ = runUpdate(&GlobalFlags{}, &UpdateFlags{}, deps)
	})

	if len(*got) != 1 {
		t.Fatalf("expected 1 selector option, got %d: %+v", len(*got), *got)
	}
	if (*got)[0].Group != "" {
		t.Errorf("manager-only pending row must not have a group, got %q", (*got)[0].Group)
	}
}

func TestRunUpdateSequential_ProgressUsesPlannedCount(t *testing.T) {
	probeHome(t)
	current := &fakeUpdateAdapter{
		name:   "up-to-date",
		policy: adapters.PolicyGated,
		trust:  security.TrustOfficial,
		info: adapters.UpdateInfo{
			UpdateAvailable: false,
			CurrentVersion:  "1.0.0",
			LatestVersion:   "1.0.0",
		},
	}
	upd1 := &fakeUpdateAdapter{
		name:   "tool-a",
		policy: adapters.PolicyGated,
		trust:  security.TrustOfficial,
		info: adapters.UpdateInfo{
			UpdateAvailable: true,
			CurrentVersion:  "1.0.0",
			LatestVersion:   "1.1.0",
		},
		result: adapters.Result{Success: true, Before: "1.0.0", After: "1.1.0"},
	}
	upd2 := &fakeUpdateAdapter{
		name:   "tool-b",
		policy: adapters.PolicyGated,
		trust:  security.TrustOfficial,
		info: adapters.UpdateInfo{
			UpdateAvailable: true,
			CurrentVersion:  "2.0.0",
			LatestVersion:   "2.1.0",
		},
		result: adapters.Result{Success: true, Before: "2.0.0", After: "2.1.0"},
	}

	var dryBuf bytes.Buffer
	dryR := output.NewRenderer(&dryBuf, false)
	all := []adapters.Adapter{current, upd1, upd2}
	eng := engine.New(nil, platform.OSLinux, engine.WithAdapters(all))
	drySess := NewUpdateSession(context.Background(), &GlobalFlags{}, &UpdateFlags{DryRun: true}, dryR, eng, all, platform.OSLinux, nil, &dryBuf)

	if err := drySess.RunSequential(all); err != nil {
		t.Fatalf("unexpected dry-run error: %v", err)
	}
	if strings.Contains(dryBuf.String(), "Updating") {
		t.Errorf("dry-run must never print 'Updating', got:\n%s", dryBuf.String())
	}

	var buf bytes.Buffer
	r := output.NewRenderer(&buf, false)
	sess := NewUpdateSession(context.Background(), &GlobalFlags{}, &UpdateFlags{DryRun: false}, r, eng, all, platform.OSLinux, nil, &buf)

	if err := sess.RunSequential(all); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	out := buf.String()
	if !strings.Contains(out, "Updating 1/2:") || !strings.Contains(out, "Updating 2/2:") {
		t.Errorf("expected progress counters Updating 1/2: and Updating 2/2: for 2 planned updates, got:\n%s", out)
	}
	if strings.Contains(out, "/3:") {
		t.Errorf("progress counter must not use filteredAdapters length (3), got:\n%s", out)
	}
}

func TestRunInteractive_EmptyAdaptersGuard(t *testing.T) {
	tests := []struct {
		name       string
		only       string
		wantSubstr string
	}{
		{
			name:       "nonexistent only filter",
			only:       "nonexistent",
			wantSubstr: "no tools match",
		},
		{
			name:       "zero configured tools",
			only:       "",
			wantSubstr: "no tools configured",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var buf bytes.Buffer
			r := output.NewRendererForced(&buf, false, false, false, false)
			eng := engine.New(nil, platform.OSLinux)
			sess := NewUpdateSession(context.Background(), &GlobalFlags{Only: tt.only}, &UpdateFlags{}, r, eng, nil, platform.OSLinux, nil, &buf)

			if err := sess.RunInteractive(nil); err != nil {
				t.Fatalf("RunInteractive(nil) error = %v", err)
			}
			out := buf.String()
			if !strings.Contains(out, tt.wantSubstr) {
				t.Errorf("output = %q, want substring %q", out, tt.wantSubstr)
			}
			if strings.Contains(out, "All tools not installed") {
				t.Errorf("output must not print misleading 'All tools not installed', got %q", out)
			}
		})
	}
}

func TestOutcomeToToolResult_VersionFormatting(t *testing.T) {
	tests := []struct {
		name    string
		current string
		latest  string
		want    string
	}{
		{name: "distinct versions", current: "1.0.0", latest: "2.0.0", want: "1.0.0 → 2.0.0"},
		{name: "missing latest", current: "1.0.0", latest: "", want: "1.0.0"},
		{name: "equal versions", current: "1.0.0", latest: "1.0.0", want: "1.0.0"},
		{name: "both empty", current: "", latest: "", want: "update available"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			oc := &engine.CheckOutcome{
				ToolID:         "mytool",
				ToolName:       "MyTool",
				Status:         engine.StatusAvailable,
				CurrentVersion: tt.current,
				LatestVersion:  tt.latest,
			}
			got := outcomeToToolResult(oc)
			if got.Status != output.StatusAvailable {
				t.Fatalf("Status = %v, want StatusAvailable", got.Status)
			}
			if got.Version != tt.want {
				t.Errorf("Version = %q, want %q", got.Version, tt.want)
			}
		})
	}
}

func TestExecutePlannedUpdate_OfficialMissingManagerFailsClosed(t *testing.T) {
	fakeTool := &fakeUpdateAdapter{
		name:  "gh",
		kind:  adapters.KindTool,
		trust: security.TrustOfficial,
		manager: map[string]string{
			"linux": "apt",
		},
		managerPackage: map[string]string{
			"linux": "gh",
		},
	}
	planned := engine.PlannedUpdate{
		ToolID:      "gh",
		ToolName:    "GitHub CLI",
		ManagerID:   "",
		PackageName: "",
		RiskCommand: "GitHub CLI update",
		Trust:       security.TrustOfficial,
	}
	var buf bytes.Buffer
	r := output.NewRendererForced(&buf, false, false, true, false)

	// Explicitly pass AllAdapters WITHOUT apt (simulating disabled manager).
	sess := NewUpdateSession(context.Background(), &GlobalFlags{CI: true}, nil, r, nil, []adapters.Adapter{fakeTool}, "linux", nil, &buf)
	res := sess.ExecutePlannedUpdate(planned, fakeTool, 1, 1)
	if res.Status != output.StatusFailed {
		t.Fatalf("Status = %v, want StatusFailed", res.Status)
	}
	if fakeTool.updated {
		t.Fatalf("official delegated tool Update() MUST NOT be called when its manager is disabled")
	}
	if res.Error == nil || !strings.Contains(res.Error.Error(), "apt") {
		t.Fatalf("expected error mentioning disabled manager \"apt\", got %v", res.Error)
	}
}

func TestLeafCommands_RejectPositionalArgsAndEmptyOnly(t *testing.T) {
	for _, name := range []string{"list", "update", "init", "self-update", "uninstall", "doctor"} {
		t.Run("rejects positional arg/"+name, func(t *testing.T) {
			root, gf := BuildRoot()
			AddCommands(root, gf)
			root.SetArgs([]string{name, "unexpected-arg"})
			root.SetOut(&bytes.Buffer{})
			root.SetErr(&bytes.Buffer{})
			if err := root.Execute(); err == nil {
				t.Fatalf("expected %s to reject positional arg", name)
			}
		})
	}
	for _, name := range []string{"list", "update"} {
		t.Run("rejects empty --only/"+name, func(t *testing.T) {
			root, gf := BuildRoot()
			AddCommands(root, gf)
			root.SetArgs([]string{name, "--only", " , "})
			root.SetOut(&bytes.Buffer{})
			root.SetErr(&bytes.Buffer{})
			if err := root.Execute(); err == nil {
				t.Fatalf("expected %s --only ' , ' to fail", name)
			}
		})
	}
}

func TestRunUpdate_RedirectedStdoutStaysSequential(t *testing.T) {
	probeHome(t)
	selectorCalled := false
	fake := &fakeUpdateAdapter{
		name:   "bun",
		trust:  security.TrustOfficial,
		policy: adapters.PolicyGated,
		info:   adapters.UpdateInfo{CurrentVersion: "1.0.0", LatestVersion: "1.0.0"},
	}
	var out bytes.Buffer
	err := runUpdateContext(context.Background(), &GlobalFlags{}, &UpdateFlags{}, updateDeps{
		acquireLock:      func() (*lock.Lock, error) { return nil, nil },
		buildAdapterList: fakeAdapterList(fake),
		stdinIsTTY:       func() bool { return true },
		stdoutIsTTY:      writerIsTTY,
		selector: func([]output.SelectOption) ([]string, bool) {
			selectorCalled = true
			return nil, true
		},
		in:  strings.NewReader(""),
		out: &out,
	})
	if err != nil {
		t.Fatalf("runUpdateContext() error = %v", err)
	}
	if selectorCalled {
		t.Fatal("interactive selector MUST NOT run when stdout is redirected (non-TTY)")
	}
}

func TestRunSequential_FailedCheckRendersErrorAndVerboseStderr(t *testing.T) {
	probeHome(t)
	fake := &fakeUpdateAdapter{
		name:     "brew",
		trust:    security.TrustOfficial,
		policy:   adapters.PolicyGated,
		checkErr: errors.New("boom-check-failure"),
	}
	var out bytes.Buffer
	r := output.NewRendererForced(&out, false, false, false, true)
	eng := engine.New(&config.Config{}, "linux", engine.WithAdapters([]adapters.Adapter{fake}))
	sess := NewUpdateSession(context.Background(), &GlobalFlags{Verbose: true}, &UpdateFlags{DryRun: true}, r, eng, []adapters.Adapter{fake}, "linux", nil, &out)
	if err := sess.RunSequential([]adapters.Adapter{fake}); err != nil {
		t.Fatalf("RunSequential() error = %v", err)
	}
	if !strings.Contains(out.String(), "boom-check-failure") {
		t.Fatalf("expected failed check error in dry-run -v output, got:\n%s", out.String())
	}
}

type ctxCapturingAdapter struct {
	*fakeUpdateAdapter
	onCheck func(context.Context) (adapters.UpdateInfo, error)
}

func (a *ctxCapturingAdapter) Check(ctx context.Context) (adapters.UpdateInfo, error) {
	return a.onCheck(ctx)
}

func TestRunInteractive_SudoPreAuthRunsOnceAndSkipsLiveBoard(t *testing.T) {
	probeHome(t)
	authCalls := 0
	restore := adapters.SetSudoTestSeams(func() bool { return true }, func(context.Context) error {
		authCalls++
		return nil
	})
	defer restore()

	var sawPreAuthed bool
	fake := &ctxCapturingAdapter{
		fakeUpdateAdapter: &fakeUpdateAdapter{
			name:         "custom-sudo",
			trust:        security.TrustCustomTrusted,
			policy:       adapters.PolicyGated,
			checkCommand: "sudo custom-sudo --version",
		},
		onCheck: func(ctx context.Context) (adapters.UpdateInfo, error) {
			sawPreAuthed = adapters.IsSudoPreAuthed(ctx)
			return adapters.UpdateInfo{CurrentVersion: "1.0.0", LatestVersion: "1.0.0"}, nil
		},
	}

	var out bytes.Buffer
	r := output.NewRendererForced(&out, false, false, false, false)
	eng := engine.New(&config.Config{}, "linux", engine.WithAdapters([]adapters.Adapter{fake}))
	sess := NewUpdateSession(context.Background(), &GlobalFlags{}, &UpdateFlags{}, r, eng, []adapters.Adapter{fake}, "linux", strings.NewReader("y\n"), &out)
	if err := sess.RunInteractive([]adapters.Adapter{fake}); err != nil {
		t.Fatalf("RunInteractive() error = %v", err)
	}
	if authCalls != 1 {
		t.Errorf("EnsureSudoAuthForOS ran %d times, want 1", authCalls)
	}
	if !sawPreAuthed {
		t.Error("expected Engine.Check worker ctx to carry WithSudoPreAuthed marker")
	}
}
