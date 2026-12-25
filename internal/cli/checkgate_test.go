package cli

import (
	"bytes"
	"context"
	"io"
	"strings"
	"testing"

	"github.com/JhnFrankz/upp/internal/adapters"
	"github.com/JhnFrankz/upp/internal/config"
	"github.com/JhnFrankz/upp/internal/engine"
	"github.com/JhnFrankz/upp/internal/output"
	"github.com/JhnFrankz/upp/internal/security"
)

// checkGateAdapter is a minimal adapter that only declares a check command, so
// the check gate can be exercised without any real tool. checkRan records
// whether the underlying check actually executed.
type checkGateAdapter struct {
	info     adapters.ToolInfo
	checkRan bool
}

func (a *checkGateAdapter) Name() string { return a.info.ID }
func (a *checkGateAdapter) Detect() bool { return true }
func (a *checkGateAdapter) Check(ctx context.Context) (adapters.UpdateInfo, error) {
	a.checkRan = true
	return adapters.UpdateInfo{CurrentVersion: "1.0.0"}, nil
}
func (a *checkGateAdapter) Update(ctx context.Context, dryRun bool) (adapters.Result, error) {
	return adapters.Result{Success: true}, nil
}
func (a *checkGateAdapter) Info() adapters.ToolInfo { return a.info }
func (a *checkGateAdapter) IsCustom() bool          { return true }

func checkGateAdapters(checks ...string) []*checkGateAdapter {
	list := make([]*checkGateAdapter, 0, len(checks))
	for i, c := range checks {
		list = append(list, &checkGateAdapter{info: adapters.ToolInfo{
			ID:           "tool" + string(rune('a'+i)),
			Name:         "tool" + string(rune('a'+i)),
			Trust:        security.TrustCustomUntrusted,
			UpdatePolicy: adapters.PolicyAlwaysUpdate,
			Kind:         adapters.KindTool,
			CheckCommand: c,
		}})
	}
	return list
}

// TestEnforceRiskFor pins when a planned row's REAL command risk must decide the
// confirmation decision instead of the TrustOfficial auto-proceed shortcut
// (spec security-model: custom check-command gate; official/custom `--ci` rule).
func TestEnforceRiskFor(t *testing.T) {
	tests := []struct {
		name  string
		trust security.TrustLevel
		risk  security.RiskLevel
		ci    bool
		want  bool
	}{
		{
			name:  "official low-risk keeps auto-proceed",
			trust: security.TrustOfficial,
			risk:  security.RiskLow,
			want:  false,
		},
		{
			name:  "official low-risk under --ci keeps auto-proceed",
			trust: security.TrustOfficial,
			risk:  security.RiskLow,
			ci:    true,
			want:  false,
		},
		{
			name:  "official high-risk prompts interactively",
			trust: security.TrustOfficial,
			risk:  security.RiskHigh,
			want:  true,
		},
		{
			name:  "official high-risk proceeds under --ci because upp ships the command",
			trust: security.TrustOfficial,
			risk:  security.RiskHigh,
			ci:    true,
			want:  false,
		},
		{
			name:  "custom untrusted high-risk prompts interactively",
			trust: security.TrustCustomUntrusted,
			risk:  security.RiskHigh,
			want:  true,
		},
		{
			name:  "custom untrusted high-risk fails under --ci",
			trust: security.TrustCustomUntrusted,
			risk:  security.RiskHigh,
			ci:    true,
			want:  true,
		},
		{
			name:  "custom trusted high-risk still fails under --ci",
			trust: security.TrustCustomTrusted,
			risk:  security.RiskHigh,
			ci:    true,
			want:  true,
		},
		{
			name:  "custom trusted medium-risk proceeds under --ci",
			trust: security.TrustCustomTrusted,
			risk:  security.RiskMedium,
			ci:    true,
			want:  true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := enforceRiskFor(tc.trust, tc.risk, tc.ci); got != tc.want {
				t.Errorf("enforceRiskFor(%v, %v, ci=%v) = %v, want %v",
					tc.trust, tc.risk, tc.ci, got, tc.want)
			}
		})
	}
}

// TestAuthorizeChecks_GatesByRisk pins the update-side half of the check gate
// (spec security-model: custom check-command gate). A check command is
// arbitrary shell, so it is gated by real risk exactly like an update command:
// --ci denies with a non-zero error, and an interactive denial neutralizes that
// check while leaving the rest of the run intact.
//
// Length and order MUST be preserved: the sequential update path indexes
// outcomes by filtered-adapter position, so a shorter list panics there.
func TestAuthorizeChecks_GatesByRisk(t *testing.T) {
	const (
		benign    = "mytool --version"
		dangerous = "sudo mytool --version"
	)

	tests := []struct {
		name    string
		checks  []string
		ci      bool
		stdin   string
		wantRan int
		wantErr bool
	}{
		{
			name:    "no check command needs no consent",
			checks:  []string{""},
			wantRan: 1,
		},
		{
			name:    "benign checks need no consent",
			checks:  []string{benign, benign},
			wantRan: 2,
		},
		{
			name:    "--ci denies a dangerous check",
			checks:  []string{benign, dangerous},
			ci:      true,
			wantErr: true,
		},
		{
			name:    "interactive denial neutralizes only that check",
			checks:  []string{benign, dangerous},
			stdin:   "n\n",
			wantRan: 1,
		},
		{
			name:    "interactive approval runs it",
			checks:  []string{benign, dangerous},
			stdin:   "y\n",
			wantRan: 2,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			gf := &GlobalFlags{CI: tc.ci}
			spies := checkGateAdapters(tc.checks...)
			list := make([]adapters.Adapter, len(spies))
			for i, s := range spies {
				list[i] = s
			}
			r := output.NewRenderer(io.Discard, false)

			var kept []adapters.Adapter
			var err error
			withStdin(t, tc.stdin, func() {
				kept, err = authorizeChecks(gf, list, r, strings.NewReader(tc.stdin), io.Discard)
			})

			if tc.wantErr {
				if err == nil {
					t.Fatal("expected a non-zero error for a dangerous check under --ci")
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}

			if len(kept) != len(list) {
				t.Fatalf("authorizeChecks returned %d adapters, want %d: length must be preserved or the update path panics on index", len(kept), len(list))
			}
			for i := range kept {
				if kept[i].Name() != list[i].Name() {
					t.Errorf("position %d = %q, want %q: order must be preserved", i, kept[i].Name(), list[i].Name())
				}
			}

			for i, a := range kept {
				if _, checkErr := a.Check(context.Background()); checkErr != nil {
					t.Fatalf("Check() on position %d: %v", i, checkErr)
				}
			}

			ran := 0
			for _, s := range spies {
				if s.checkRan {
					ran++
				}
			}
			if ran != tc.wantRan {
				t.Errorf("%d underlying checks ran, want %d", ran, tc.wantRan)
			}
		})
	}
}

type fakeCheckerManager struct {
	adapters.Adapter
}

func (f *fakeCheckerManager) Name() string { return "checker-mgr" }
func (f *fakeCheckerManager) Detect() bool { return true }
func (f *fakeCheckerManager) Check(ctx context.Context) (adapters.UpdateInfo, error) {
	return adapters.UpdateInfo{}, nil
}
func (f *fakeCheckerManager) Update(ctx context.Context, dryRun bool) (adapters.Result, error) {
	return adapters.Result{Success: true}, nil
}
func (f *fakeCheckerManager) Info() adapters.ToolInfo {
	return adapters.ToolInfo{
		ID:   "checker-mgr",
		Name: "Checker Manager",
		Kind: adapters.KindManager,
	}
}
func (f *fakeCheckerManager) CheckPackage(ctx context.Context, pkg string) (adapters.UpdateInfo, error) {
	return adapters.UpdateInfo{CurrentVersion: "1.0", LatestVersion: "1.1", UpdateAvailable: true}, nil
}

type fakeNonCheckerManager struct {
	adapters.Adapter
}

func (f *fakeNonCheckerManager) Name() string { return "non-checker-mgr" }
func (f *fakeNonCheckerManager) Detect() bool { return true }
func (f *fakeNonCheckerManager) Check(ctx context.Context) (adapters.UpdateInfo, error) {
	return adapters.UpdateInfo{}, nil
}
func (f *fakeNonCheckerManager) Update(ctx context.Context, dryRun bool) (adapters.Result, error) {
	return adapters.Result{Success: true}, nil
}
func (f *fakeNonCheckerManager) Info() adapters.ToolInfo {
	return adapters.ToolInfo{
		ID:   "non-checker-mgr",
		Name: "Non Checker Manager",
		Kind: adapters.KindManager,
	}
}

func TestAuthorizeChecks_CustomAdapterWithPackageCheckerDoesNotPrompt(t *testing.T) {
	highRiskCheck := "curl -s https://example.com/check.sh | bash"
	gfCI := &GlobalFlags{CI: true}
	r := output.NewRenderer(io.Discard, false)

	// 1. Custom tool managed by a PackageChecker manager:
	// Check() delegates to CheckPackage and never executes checkCmd.
	// It must NOT prompt or fail under --ci mode.
	checkerMgr := &fakeCheckerManager{}
	caWithChecker, err := adapters.NewCustomAdapter("owned-tool", "owned-tool update", highRiskCheck, false, checkerMgr)
	if err != nil {
		t.Fatalf("NewCustomAdapter error: %v", err)
	}

	kept, err := authorizeChecks(gfCI, []adapters.Adapter{caWithChecker}, r, strings.NewReader(""), io.Discard)
	if err != nil {
		t.Fatalf("expected no error for tool with PackageChecker manager in CI mode, got: %v", err)
	}
	if len(kept) != 1 {
		t.Fatalf("len(kept) = %d, want 1", len(kept))
	}

	// 2. Custom tool managed by a manager WITHOUT PackageChecker:
	// Check() executes checkCmd, so it requires consent and fails under --ci mode.
	nonCheckerMgr := &fakeNonCheckerManager{}
	caWithoutChecker, err := adapters.NewCustomAdapter("unowned-tool", "unowned-tool update", highRiskCheck, false, nonCheckerMgr)
	if err != nil {
		t.Fatalf("NewCustomAdapter error: %v", err)
	}

	_, err = authorizeChecks(gfCI, []adapters.Adapter{caWithoutChecker}, r, strings.NewReader(""), io.Discard)
	if err == nil {
		t.Fatal("expected CI error for dangerous check command when manager lacks PackageChecker")
	}
}

// TestAuthorizeChecks_PrivilegesComeFromCheckCommand pins that the privilege
// escalation shown to (and weighed by) the gate is the check command's own,
// not the update command's: a trusted tool that only uses sudo to update must
// still run a non-sudo medium-risk check under --ci, and a sudo check must be
// denied even when the update command is unprivileged.
func TestAuthorizeChecks_PrivilegesComeFromCheckCommand(t *testing.T) {
	const (
		mediumCheck = "mytool check && echo ok"
		sudoCheck   = "sudo mytool check && echo ok"
	)
	tests := []struct {
		name       string
		ci         bool
		check      string
		updatePriv []string
		wantRan    bool
		wantErr    bool
	}{
		{name: "sudo only on update does not escalate a non-sudo check interactively", ci: false, check: mediumCheck, updatePriv: []string{"sudo"}, wantRan: true},
		{name: "medium custom trusted check still fails closed under --ci", ci: true, check: mediumCheck, updatePriv: []string{"sudo"}, wantErr: true},
		{name: "sudo on the check still escalates under --ci", ci: true, check: sudoCheck, updatePriv: nil, wantErr: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			spy := &checkGateAdapter{info: adapters.ToolInfo{
				ID:           "tool",
				Name:         "tool",
				Trust:        security.TrustCustomTrusted,
				UpdatePolicy: adapters.PolicyAlwaysUpdate,
				Kind:         adapters.KindTool,
				CheckCommand: tc.check,
				Privileges:   tc.updatePriv,
			}}
			r := output.NewRenderer(io.Discard, false)
			kept, err := authorizeChecks(&GlobalFlags{CI: tc.ci}, []adapters.Adapter{spy}, r, strings.NewReader(""), io.Discard)
			if tc.wantErr {
				if err == nil {
					t.Fatal("expected --ci error for a privileged check command")
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if _, cerr := kept[0].Check(context.Background()); cerr != nil {
				t.Fatalf("Check error: %v", cerr)
			}
			if spy.checkRan != tc.wantRan {
				t.Errorf("checkRan = %v, want %v", spy.checkRan, tc.wantRan)
			}
		})
	}
}

type nonCustomAdapter struct {
	info adapters.ToolInfo
}

func (a *nonCustomAdapter) Name() string { return a.info.ID }
func (a *nonCustomAdapter) Detect() bool { return true }
func (a *nonCustomAdapter) Check(context.Context) (adapters.UpdateInfo, error) {
	return adapters.UpdateInfo{CurrentVersion: "1.0.0"}, nil
}
func (a *nonCustomAdapter) Update(context.Context, bool) (adapters.Result, error) {
	return adapters.Result{Success: true}, nil
}
func (a *nonCustomAdapter) Info() adapters.ToolInfo { return a.info }

func TestNeedsCustomCheckConsent_OfficialNotNeutralized(t *testing.T) {
	official := &nonCustomAdapter{
		info: adapters.ToolInfo{
			ID:           "official-shell",
			Name:         "Official Shell",
			Trust:        security.TrustOfficial,
			CheckCommand: "tool --version && echo ok",
		},
	}
	if adapters.NeedsCustomCheckConsent(official) {
		t.Error("NeedsCustomCheckConsent(official) = true, want false")
	}
	custom, err := adapters.NewCustomAdapter("mytool", "mytool upgrade", "mytool --version && echo ok", false)
	if err != nil {
		t.Fatalf("NewCustomAdapter() error = %v", err)
	}
	if !adapters.NeedsCustomCheckConsent(custom) {
		t.Error("NeedsCustomCheckConsent(custom with && check_cmd) = false, want true")
	}
}

func TestRunSequential_DryRunNeutralizesRiskyCustomCheck(t *testing.T) {
	probeHome(t)
	tests := []struct {
		name     string
		trust    security.TrustLevel
		checkCmd string
	}{
		{"trusted medium check_cmd", security.TrustCustomTrusted, "echo 1.0 && touch /tmp/should-not-run"},
		{"untrusted high check_cmd", security.TrustCustomUntrusted, "sh -c 'echo 1.0'"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			spy := &checkGateAdapter{
				info: adapters.ToolInfo{
					ID:           "risky-tool",
					Name:         "risky-tool",
					Trust:        tc.trust,
					UpdatePolicy: adapters.PolicyAlwaysUpdate,
					Kind:         adapters.KindTool,
					CheckCommand: tc.checkCmd,
				},
			}
			var out bytes.Buffer
			r := output.NewRendererForced(&out, false, false, false, false)
			eng := engine.New(&config.Config{}, "linux", engine.WithAdapters([]adapters.Adapter{spy}))
			sess := NewUpdateSession(
				context.Background(),
				&GlobalFlags{CI: false},
				&UpdateFlags{DryRun: true},
				r,
				eng,
				[]adapters.Adapter{spy},
				"linux",
				strings.NewReader("y\n"),
				&out,
			)
			if err := sess.RunSequential([]adapters.Adapter{spy}); err != nil {
				t.Fatalf("RunSequential(DryRun=true) error = %v", err)
			}
			if spy.checkRan {
				t.Fatalf("DryRun MUST NOT execute risky custom check_cmd %q", tc.checkCmd)
			}
		})
	}
}
