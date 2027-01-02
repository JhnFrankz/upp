package security

import (
	"bufio"
	"context"
	"io"
	"strings"
	"testing"
)

func TestConfirmAction_OfficialTools(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name      string
		riskLevel RiskLevel
	}{
		{"official low risk", RiskLow},
		{"official medium risk", RiskMedium},
		{"official high risk", RiskHigh},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			cfg := ConfirmConfig{
				ToolName:   "brew",
				TrustLevel: TrustOfficial,
				RiskLevel:  tt.riskLevel,
				Command:    "brew upgrade",
				CI:         false,
			}
			got := ConfirmAction(cfg)
			if got != ConfirmAuto {
				t.Errorf("ConfirmAction() = %v, want ConfirmAuto", got)
			}
		})
	}
}

func TestConfirmAction_CustomUntrusted_CI(t *testing.T) {
	t.Parallel()
	// D4: CI Low→Auto (even untrusted); Medium→Err; High→Err — no prompts possible.
	tests := []struct {
		name      string
		riskLevel RiskLevel
		want      ConfirmDecision
	}{
		{"low risk CI auto", RiskLow, ConfirmAuto},
		{"medium risk CI error", RiskMedium, ConfirmError},
		{"high risk CI error", RiskHigh, ConfirmError},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			cfg := ConfirmConfig{
				ToolName:   "mytool",
				TrustLevel: TrustCustomUntrusted,
				RiskLevel:  tt.riskLevel,
				Command:    "mytool --update",
				CI:         true,
			}
			got := ConfirmAction(cfg)
			if got != tt.want {
				t.Errorf("ConfirmAction() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestConfirmAction_CustomTrusted_CI(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name      string
		riskLevel RiskLevel
		want      ConfirmDecision
	}{
		{"low risk CI auto", RiskLow, ConfirmAuto},
		{"medium risk CI error", RiskMedium, ConfirmError},
		{"high risk CI error", RiskHigh, ConfirmError},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			cfg := ConfirmConfig{
				ToolName:   "mytool",
				TrustLevel: TrustCustomTrusted,
				RiskLevel:  tt.riskLevel,
				Command:    "mytool --update",
				CI:         true,
			}
			got := ConfirmAction(cfg)
			if got != tt.want {
				t.Errorf("ConfirmAction() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestConfirmAction_CustomHighRisk_Interactive(t *testing.T) {
	t.Parallel()
	// High risk always prompts — regardless of trust.
	tests := []struct {
		name  string
		trust TrustLevel
		input string
		want  ConfirmDecision
	}{
		{"untrusted yes", TrustCustomUntrusted, "y\n", ConfirmProceed},
		{"untrusted no", TrustCustomUntrusted, "n\n", ConfirmDeny},
		{"trusted yes", TrustCustomTrusted, "y\n", ConfirmProceed},
		{"trusted no", TrustCustomTrusted, "n\n", ConfirmDeny},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			cfg := ConfirmConfig{
				ToolName:   "mytool",
				TrustLevel: tt.trust,
				RiskLevel:  RiskHigh,
				Command:    "sudo mytool --update",
				CI:         false,
				Privileges: []string{"sudo"},
				Reader:     strings.NewReader(tt.input),
			}
			got := ConfirmAction(cfg)
			if got != tt.want {
				t.Errorf("ConfirmAction() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestConfirmAction_CustomMediumRisk_Interactive(t *testing.T) {
	t.Parallel()
	// Untrusted medium risk prompts; trusted medium risk shows info and proceeds.
	tests := []struct {
		name  string
		trust TrustLevel
		input string
		want  ConfirmDecision
	}{
		{"untrusted yes", TrustCustomUntrusted, "y\n", ConfirmProceed},
		{"untrusted no", TrustCustomUntrusted, "n\n", ConfirmDeny},
		{"trusted no input needed", TrustCustomTrusted, "", ConfirmProceed},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var reader *strings.Reader
			if tt.input != "" {
				reader = strings.NewReader(tt.input)
			}
			cfg := ConfirmConfig{
				ToolName:   "mytool",
				TrustLevel: tt.trust,
				RiskLevel:  RiskMedium,
				Command:    "mytool --update",
				CI:         false,
				Reader:     reader,
			}
			got := ConfirmAction(cfg)
			if got != tt.want {
				t.Errorf("ConfirmAction() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestConfirmAction_EnforceRiskOfficialHigh_Interactive(t *testing.T) {
	t.Parallel()
	// D4 reclassification: an owned tool is TrustOfficial, but with
	// EnforceRisk:true the REAL command risk decides — so a sudo-heavy High
	// risk must PROMPT (any trust), never short-circuit to ConfirmAuto.
	tests := []struct {
		name  string
		input string
		want  ConfirmDecision
	}{
		{"yes proceeds", "y\n", ConfirmProceed},
		{"no denies", "n\n", ConfirmDeny},
		{"empty defaults deny", "\n", ConfirmDeny},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			cfg := ConfirmConfig{
				ToolName:    "gh",
				TrustLevel:  TrustOfficial,
				RiskLevel:   RiskHigh,
				Command:     "sudo apt install --only-upgrade gh",
				Privileges:  []string{"sudo"},
				CI:          false,
				EnforceRisk: true,
				Reader:      strings.NewReader(tt.input),
			}
			got := ConfirmAction(cfg)
			if got != tt.want {
				t.Errorf("ConfirmAction(EnforceRisk:true, TrustOfficial, High) = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestConfirmAction_EnforceRiskOfficialHigh_CI(t *testing.T) {
	t.Parallel()
	// D4 reclassification in --ci: EnforceRisk:true + TrustOfficial + High
	// risk MUST error (non-zero die), not auto-proceed as the official
	// short-circuit would.
	cfg := ConfirmConfig{
		ToolName:    "gh",
		TrustLevel:  TrustOfficial,
		RiskLevel:   RiskHigh,
		Command:     "sudo apt install --only-upgrade gh",
		Privileges:  []string{"sudo"},
		CI:          true,
		EnforceRisk: true,
	}
	got := ConfirmAction(cfg)
	if got != ConfirmError {
		t.Errorf("ConfirmAction(EnforceRisk:true, TrustOfficial, High, CI) = %v, want ConfirmError", got)
	}
}

func TestConfirmAction_EnforceRiskOfficialLow(t *testing.T) {
	t.Parallel()
	// D4 triangulation: EnforceRisk:true + TrustOfficial does NOT make every
	// official row prompt — the RISK decides. A Low (non-sudo) command stays
	// auto-proceed (CI) / info-proceed (interactive) because Low never
	// requires confirmation, even for an owned official tool.
	tests := []struct {
		name string
		ci   bool
		want ConfirmDecision
	}{
		{"interactive low info-proceeds", false, ConfirmProceed},
		{"CI low auto", true, ConfirmAuto},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			cfg := ConfirmConfig{
				ToolName:    "gh",
				TrustLevel:  TrustOfficial,
				RiskLevel:   RiskLow,
				Command:     "brew upgrade gh",
				CI:          tt.ci,
				EnforceRisk: true,
			}
			got := ConfirmAction(cfg)
			if got != tt.want {
				t.Errorf("ConfirmAction(EnforceRisk:true, TrustOfficial, Low, ci=%v) = %v, want %v", tt.ci, got, tt.want)
			}
		})
	}
}

func TestConfirmAction_CustomLowRisk_Interactive(t *testing.T) {
	t.Parallel()
	// Low risk always shows info and proceeds — regardless of trust.
	tests := []struct {
		name  string
		trust TrustLevel
	}{
		{"untrusted", TrustCustomUntrusted},
		{"trusted", TrustCustomTrusted},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			cfg := ConfirmConfig{
				ToolName:   "mytool",
				TrustLevel: tt.trust,
				RiskLevel:  RiskLow,
				Command:    "mytool --version",
				CI:         false,
			}
			got := ConfirmAction(cfg)
			if got != ConfirmProceed {
				t.Errorf("ConfirmAction() = %v, want ConfirmProceed", got)
			}
		})
	}
}

func TestConfirmAction_WriterCapture(t *testing.T) {
	t.Parallel()
	var out strings.Builder
	cfg := ConfirmConfig{
		ToolName:   "mytool",
		TrustLevel: TrustCustomUntrusted,
		RiskLevel:  RiskHigh,
		Command:    "sudo mytool --update",
		CI:         false,
		Privileges: []string{"sudo"},
		Reader:     strings.NewReader("y\n"),
		Writer:     &out,
	}

	got := ConfirmAction(cfg)
	if got != ConfirmProceed {
		t.Errorf("ConfirmAction() = %v, want ConfirmProceed", got)
	}

	output := out.String()
	if !strings.Contains(output, "Proceed? [y/N]") {
		t.Errorf("expected prompt text in Writer, got: %q", output)
	}
	if !strings.Contains(output, "Command: sudo mytool --update") {
		t.Errorf("expected command details in Writer, got: %q", output)
	}
}

func TestConfirmAction_PrivilegesElevateLowRisk(t *testing.T) {
	t.Parallel()

	// In CI, a custom tool with privileges must fail-closed with ConfirmError even if RiskLevel is RiskLow.
	ciCfg := ConfirmConfig{
		ToolName:   "privtool",
		TrustLevel: TrustCustomUntrusted,
		RiskLevel:  RiskLow,
		Command:    "su -c 'update'",
		Privileges: []string{"su"},
		CI:         true,
	}
	if got := ConfirmAction(ciCfg); got != ConfirmError {
		t.Errorf("ConfirmAction(ci, privileges) = %v, want ConfirmError", got)
	}

	// Interactively, a custom tool with privileges must prompt (promptUser), requiring confirmation.
	interactivePromptCfg := ConfirmConfig{
		ToolName:   "privtool",
		TrustLevel: TrustCustomUntrusted,
		RiskLevel:  RiskLow,
		Command:    "su -c 'update'",
		Privileges: []string{"su"},
		CI:         false,
		Reader:     strings.NewReader("y\n"),
		Writer:     io.Discard,
	}
	if got := ConfirmAction(interactivePromptCfg); got != ConfirmProceed {
		t.Errorf("ConfirmAction(interactive yes, privileges) = %v, want ConfirmProceed", got)
	}

	interactiveDenyCfg := ConfirmConfig{
		ToolName:   "privtool",
		TrustLevel: TrustCustomUntrusted,
		RiskLevel:  RiskLow,
		Command:    "su -c 'update'",
		Privileges: []string{"su"},
		CI:         false,
		Reader:     strings.NewReader("n\n"),
		Writer:     io.Discard,
	}
	if got := ConfirmAction(interactiveDenyCfg); got != ConfirmDeny {
		t.Errorf("ConfirmAction(interactive no, privileges) = %v, want ConfirmDeny", got)
	}
}

func TestConfirmAction_EffectiveRiskDisplayInPrompt(t *testing.T) {
	t.Parallel()

	// 1. Privileges escalate Low risk to High in prompt output.
	var outPriv strings.Builder
	privCfg := ConfirmConfig{
		ToolName:   "privtool",
		TrustLevel: TrustCustomUntrusted,
		RiskLevel:  RiskLow,
		Command:    "sudo privtool --update",
		Privileges: []string{"sudo"},
		CI:         false,
		Reader:     strings.NewReader("n\n"),
		Writer:     &outPriv,
	}
	ConfirmAction(privCfg)
	if !strings.Contains(outPriv.String(), "Risk: HIGH") {
		t.Errorf("expected escalated 'Risk: HIGH' in prompt output, got: %q", outPriv.String())
	}
	if strings.Contains(outPriv.String(), "Risk: LOW") {
		t.Errorf("expected unescalated 'Risk: LOW' NOT to be displayed, got: %q", outPriv.String())
	}

	// 2. Unrecognized RiskLevel escalates to High in prompt output.
	var outUnknown strings.Builder
	unknownCfg := ConfirmConfig{
		ToolName:   "unknowntool",
		TrustLevel: TrustCustomUntrusted,
		RiskLevel:  RiskLevel(99),
		Command:    "unknowntool --update",
		CI:         false,
		Reader:     strings.NewReader("n\n"),
		Writer:     &outUnknown,
	}
	ConfirmAction(unknownCfg)
	if !strings.Contains(outUnknown.String(), "Risk: HIGH") {
		t.Errorf("expected escalated 'Risk: HIGH' in prompt output for unrecognized risk, got: %q", outUnknown.String())
	}
	if strings.Contains(outUnknown.String(), "Risk: UNKNOWN") {
		t.Errorf("expected unescalated 'Risk: UNKNOWN' NOT to be displayed, got: %q", outUnknown.String())
	}
}

func TestConfirmAction_QuietSuppressesPrintInfo(t *testing.T) {
	t.Parallel()

	// Quiet=false prints info for low risk
	var outVerbose strings.Builder
	normalCfg := ConfirmConfig{
		ToolName:   "lowtool",
		TrustLevel: TrustCustomTrusted,
		RiskLevel:  RiskLow,
		Command:    "lowtool --check",
		CI:         false,
		Quiet:      false,
		Writer:     &outVerbose,
	}
	ConfirmAction(normalCfg)
	if !strings.Contains(outVerbose.String(), "Command: lowtool --check") {
		t.Errorf("expected info output when Quiet=false, got: %q", outVerbose.String())
	}

	// Quiet=true suppresses info output
	var outQuiet strings.Builder
	quietCfg := ConfirmConfig{
		ToolName:   "lowtool",
		TrustLevel: TrustCustomTrusted,
		RiskLevel:  RiskLow,
		Command:    "lowtool --check",
		CI:         false,
		Quiet:      true,
		Writer:     &outQuiet,
	}
	ConfirmAction(quietCfg)
	if outQuiet.Len() != 0 {
		t.Errorf("expected no output when Quiet=true, got: %q", outQuiet.String())
	}
}

func TestPromptUser_BoundedReadAndEOF(t *testing.T) {
	t.Parallel()

	// EOF without trailing newline still accepts "y".
	cfgEOF := ConfirmConfig{
		ToolName:   "mytool",
		TrustLevel: TrustCustomUntrusted,
		RiskLevel:  RiskHigh,
		Command:    "sudo mytool --update",
		Reader:     strings.NewReader("y"),
		Writer:     io.Discard,
	}
	if got := ConfirmAction(cfgEOF); got != ConfirmProceed {
		t.Errorf("ConfirmAction(EOF yes) = %v, want ConfirmProceed", got)
	}

	// Oversized input past maxPromptInputBytes is bounded and safely denied.
	oversized := strings.Repeat("x", 8192) + "\n"
	cfgOversized := ConfirmConfig{
		ToolName:   "mytool",
		TrustLevel: TrustCustomUntrusted,
		RiskLevel:  RiskHigh,
		Command:    "sudo mytool --update",
		Reader:     strings.NewReader(oversized),
		Writer:     io.Discard,
	}
	if got := ConfirmAction(cfgOversized); got != ConfirmDeny {
		t.Errorf("ConfirmAction(oversized) = %v, want ConfirmDeny", got)
	}
}

type readerOnly struct{ r io.Reader }

func (ro readerOnly) Read(p []byte) (int, error) { return ro.r.Read(p) }

func TestReadPromptLine_OverlongDrainsLine(t *testing.T) {
	// Not parallel: shares package-level lastPromptBuf state intentionally.
	src := &readerOnly{r: strings.NewReader(strings.Repeat("a", 5000) + "y\nn\n")}

	cfg1 := ConfirmConfig{
		ToolName:   "tool1",
		TrustLevel: TrustCustomUntrusted,
		RiskLevel:  RiskHigh,
		Command:    "sudo tool1",
		Reader:     src,
		Writer:     io.Discard,
	}
	if got := ConfirmAction(cfg1); got != ConfirmDeny {
		t.Errorf("first ConfirmAction(overlong) = %v, want ConfirmDeny", got)
	}

	cfg2 := cfg1
	cfg2.ToolName = "tool2"
	cfg2.Command = "sudo tool2"
	if got := ConfirmAction(cfg2); got != ConfirmDeny {
		t.Errorf("second ConfirmAction(after overlong) = %v, want ConfirmDeny (trailing bytes leaked)", got)
	}
}

func TestReadPromptLine_OverlongDrainsLine_ByteReader(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name      string
		newReader func(s string) io.Reader
	}{
		{"bufio.Reader", func(s string) io.Reader { return bufio.NewReader(strings.NewReader(s)) }},
		{"strings.Reader", func(s string) io.Reader { return strings.NewReader(s) }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			src := tt.newReader(strings.Repeat("a", 5000) + "y\nn\n")
			cfg1 := ConfirmConfig{
				ToolName:   "tool1",
				TrustLevel: TrustCustomUntrusted,
				RiskLevel:  RiskHigh,
				Command:    "sudo tool1",
				Reader:     src,
				Writer:     io.Discard,
			}
			if got := ConfirmAction(cfg1); got != ConfirmDeny {
				t.Errorf("first ConfirmAction(overlong) = %v, want ConfirmDeny", got)
			}
			cfg2 := cfg1
			cfg2.ToolName = "tool2"
			cfg2.Command = "sudo tool2"
			if got := ConfirmAction(cfg2); got != ConfirmDeny {
				t.Errorf("second ConfirmAction(after overlong) = %v, want ConfirmDeny (trailing bytes leaked)", got)
			}
		})
	}
}

func TestConfirmAction_CustomTrustedMedium_CheckCmdCI(t *testing.T) {
	t.Parallel()
	checkCmd := "mytool --version && echo extra"
	risk := ClassifyCommand(checkCmd)
	if risk != RiskMedium {
		t.Fatalf("ClassifyCommand(%q) = %v, want RiskMedium", checkCmd, risk)
	}
	if !CheckNeedsConsent(checkCmd) {
		t.Fatalf("CheckNeedsConsent(%q) = false, want true", checkCmd)
	}
	got := ConfirmAction(ConfirmConfig{
		ToolName:   "mytool",
		TrustLevel: TrustCustomTrusted,
		RiskLevel:  risk,
		Command:    checkCmd,
		CI:         true,
		Writer:     io.Discard,
	})
	if got != ConfirmError {
		t.Errorf("ConfirmAction(trusted medium check_cmd in CI) = %v, want ConfirmError", got)
	}
}

func TestConfirmAction_ContextCanceledUnblocksPrompt(t *testing.T) {
	pr, pw := io.Pipe()
	defer func() { _ = pw.Close() }()
	defer func() { _ = pr.Close() }()

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan ConfirmDecision, 1)
	go func() {
		done <- ConfirmAction(ConfirmConfig{
			Context:    ctx,
			ToolName:   "mytool",
			TrustLevel: TrustCustomUntrusted,
			RiskLevel:  RiskHigh,
			Command:    "sudo mytool",
			Reader:     pr,
			Writer:     io.Discard,
		})
	}()
	cancel()

	if got := <-done; got != ConfirmCanceled {
		t.Fatalf("ConfirmAction(canceled ctx) = %v, want ConfirmCanceled", got)
	}

	// Second prompt on the same blocking reader must reuse the in-flight reader
	// goroutine cleanly with zero data race under -race.
	done2 := make(chan ConfirmDecision, 1)
	go func() {
		done2 <- ConfirmAction(ConfirmConfig{
			Context:    context.Background(),
			ToolName:   "mytool2",
			TrustLevel: TrustCustomUntrusted,
			RiskLevel:  RiskHigh,
			Command:    "sudo mytool2",
			Reader:     pr,
			Writer:     io.Discard,
		})
	}()
	if _, err := io.WriteString(pw, "n\n"); err != nil {
		t.Fatalf("write to pipe: %v", err)
	}
	if got := <-done2; got != ConfirmDeny {
		t.Fatalf("second ConfirmAction after cancel = %v, want ConfirmDeny", got)
	}
}

func TestConfirmAction_ConcurrentNilContextDoesNotDeadlock(t *testing.T) {
	pr, pw := io.Pipe()
	defer func() { _ = pw.Close() }()
	defer func() { _ = pr.Close() }()

	done1 := make(chan ConfirmDecision, 1)
	done2 := make(chan ConfirmDecision, 1)

	go func() {
		done1 <- ConfirmAction(ConfirmConfig{
			Context:    nil,
			ToolName:   "tool1",
			TrustLevel: TrustCustomUntrusted,
			RiskLevel:  RiskHigh,
			Command:    "sudo tool1",
			Reader:     pr,
			Writer:     io.Discard,
		})
	}()
	go func() {
		done2 <- ConfirmAction(ConfirmConfig{
			Context:    context.Background(),
			ToolName:   "tool2",
			TrustLevel: TrustCustomUntrusted,
			RiskLevel:  RiskHigh,
			Command:    "sudo tool2",
			Reader:     pr,
			Writer:     io.Discard,
		})
	}()

	if _, err := io.WriteString(pw, "y\nn\n"); err != nil {
		t.Fatalf("write to pipe: %v", err)
	}

	got1 := <-done1
	got2 := <-done2
	if (got1 == ConfirmProceed && got2 == ConfirmDeny) || (got1 == ConfirmDeny && got2 == ConfirmProceed) {
		return
	}
	t.Fatalf("unexpected concurrent decisions: got1=%v got2=%v (want one Proceed and one Deny)", got1, got2)
}

func TestConfirmAction_EvictionPreservesBufferedLinesAndActiveReaders(t *testing.T) {
	// Register a non-ByteReader with two buffered lines, read only the first
	// line so the second remains in entry.br's internal buffer.
	primary := &readerOnly{r: strings.NewReader("n\ny\n")}
	first := ConfirmAction(ConfirmConfig{
		Context:    context.Background(),
		ToolName:   "primary-1",
		TrustLevel: TrustCustomUntrusted,
		RiskLevel:  RiskHigh,
		Command:    "sudo primary",
		Reader:     primary,
		Writer:     io.Discard,
	})
	if first != ConfirmDeny {
		t.Fatalf("first read = %v, want ConfirmDeny", first)
	}

	// Register >16 other readers to trigger promptEntries pruning.
	for i := 0; i < 20; i++ {
		r := &readerOnly{r: strings.NewReader("n\n")}
		_ = ConfirmAction(ConfirmConfig{
			Context:    context.Background(),
			ToolName:   "filler",
			TrustLevel: TrustCustomUntrusted,
			RiskLevel:  RiskHigh,
			Command:    "sudo filler",
			Reader:     r,
			Writer:     io.Discard,
		})
	}

	// The buffered second line ("y\n") on primary must NOT have been dropped.
	second := ConfirmAction(ConfirmConfig{
		Context:    context.Background(),
		ToolName:   "primary-2",
		TrustLevel: TrustCustomUntrusted,
		RiskLevel:  RiskHigh,
		Command:    "sudo primary",
		Reader:     primary,
		Writer:     io.Discard,
	})
	if second != ConfirmProceed {
		t.Fatalf("second read after >16-reader eviction = %v, want ConfirmProceed (buffered line was dropped)", second)
	}
}
