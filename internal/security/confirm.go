package security

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
)

// ConfirmDecision represents the outcome of a confirmation prompt.
type ConfirmDecision int

const (
	// ConfirmError is the ZERO value on purpose: an unset decision MUST fail
	// visibly — tool marked failed, --ci exits non-zero — never auto-proceed.
	// The zero value MUST stay the failure outcome — never insert before it.
	ConfirmError ConfirmDecision = 0
	// ConfirmDeny means the user denied the action.
	ConfirmDeny ConfirmDecision = 1
	// ConfirmAuto means --ci mode auto-proceeded (no prompt shown).
	ConfirmAuto ConfirmDecision = 2
	// ConfirmProceed means the user approved the action.
	ConfirmProceed ConfirmDecision = 3
	// ConfirmCanceled means the prompt's context was canceled before an answer arrived.
	ConfirmCanceled ConfirmDecision = 4
)

// ConfirmConfig holds the parameters for a confirmation prompt.
type ConfirmConfig struct {
	Context    context.Context // optional cancellation context for interactive prompts
	ToolName   string
	TrustLevel TrustLevel // typed: official, custom-trusted, custom-untrusted
	RiskLevel  RiskLevel
	Command    string
	Privileges []string
	CI         bool
	Quiet      bool      // suppresses informational output from printInfo
	Reader     io.Reader // injectable for testing
	Writer     io.Writer // injectable for testing (defaults to os.Stdout)
	// EnforceRisk bypasses the TrustOfficial → ConfirmAuto short-circuit so
	// the REAL command risk decides (design D4). Default false keeps every
	// existing decision byte-identical. The CLI sets it based on real command
	// risk and mode (enforceRiskFor): interactive runs prompt for any command
	// above RiskLow, while --ci auto-proceeds for TrustOfficial rows.
	EnforceRisk bool
}

// ConfirmAction determines whether to prompt and returns the decision.
//
// Risk is evaluated before trust: the risk tier decides whether a prompt or
// error is required; trust only refines behavior within a tier and never
// bypasses the risk matrix.
//
// Decision matrix (from design.md D4 / security-model spec):
//
//	Official tools: auto-proceed (unless EnforceRisk=true in interactive mode)
//	CI: Low → Auto (any trust); Medium/High → Error (custom, even when trusted);
//	    Official → Auto (EnforceRisk=false)
//	Interactive: High → prompt (any trust); Medium → info (trusted) / prompt
//	    (untrusted); Low → info
func ConfirmAction(cfg ConfirmConfig) ConfirmDecision {
	// Official tools always auto-proceed — UNLESS EnforceRisk is set (design
	// D4), where the real command risk decides even for TrustOfficial rows.
	// This is how a sudo-heavy owned-tool group update (e.g.
	// `sudo apt install --only-upgrade gh`) prompts despite each owned tool
	// being TrustOfficial.
	if cfg.TrustLevel == TrustOfficial && !cfg.EnforceRisk {
		return ConfirmAuto
	}

	effectiveRisk := cfg.RiskLevel
	if len(cfg.Privileges) > 0 || (effectiveRisk != RiskLow && effectiveRisk != RiskMedium) {
		effectiveRisk = RiskHigh
	}
	cfg.RiskLevel = effectiveRisk

	switch effectiveRisk {
	case RiskLow:
		// Low risk never requires confirmation; CI auto-proceeds without info.
		if cfg.CI {
			return ConfirmAuto
		}
		printInfo(cfg)
		return ConfirmProceed

	case RiskMedium:
		// CI: fail closed for all custom commands above RiskLow, even when trusted.
		if cfg.CI {
			return ConfirmError
		}
		// Interactive: trusted shows info, untrusted prompts.
		if cfg.TrustLevel == TrustCustomTrusted {
			printInfo(cfg)
			return ConfirmProceed
		}
		return promptUser(cfg)

	default: // RiskHigh
		// High risk requires confirmation; trust never waives it.
		// Deliberately a default, NOT `case RiskHigh:`: an unknown future
		// RiskLevel (e.g. RiskLevel(99)) MUST resolve to High by semantics —
		// interactive prompt, CI error — not by zero-value coincidence.
		// Relying on the zero value would be fragile against future enum edits.
		if cfg.CI {
			return ConfirmError
		}
		return promptUser(cfg)
	}
}

func confirmWriter(cfg ConfirmConfig) io.Writer {
	if cfg.Writer != nil {
		return cfg.Writer
	}
	return os.Stdout
}

// printInfo shows the command details without asking for confirmation.
func printInfo(cfg ConfirmConfig) {
	if cfg.Quiet {
		return
	}
	_, _ = fmt.Fprintf(confirmWriter(cfg), "  %s (%s) — Command: %s — Risk: %s\n",
		cfg.ToolName, cfg.TrustLevel, cfg.Command, cfg.RiskLevel)
}

// promptUser displays the confirmation prompt and reads the user's response.
func promptUser(cfg ConfirmConfig) ConfirmDecision {
	privs := "none"
	if len(cfg.Privileges) > 0 {
		privs = strings.Join(cfg.Privileges, ", ")
	}

	w := confirmWriter(cfg)
	_, _ = fmt.Fprintf(w, "\n  %s (%s)\n", cfg.ToolName, cfg.TrustLevel)
	_, _ = fmt.Fprintf(w, "  Command: %s\n", cfg.Command)
	_, _ = fmt.Fprintf(w, "  Privileges: %s\n", privs)
	_, _ = fmt.Fprintf(w, "  Risk: %s\n", cfg.RiskLevel)
	_, _ = fmt.Fprintf(w, "  Proceed? [y/N] ")

	reader := cfg.Reader
	if reader == nil {
		reader = os.Stdin
	}

	const maxPromptInputBytes = 4096
	ctx := cfg.Context
	if ctx != nil {
		if ctx.Err() != nil {
			return ConfirmCanceled
		}
		lineCh := make(chan string, 1)
		go func() {
			lineCh <- readPromptLine(reader, maxPromptInputBytes)
		}()
		select {
		case <-ctx.Done():
			return ConfirmCanceled
		case raw := <-lineCh:
			input := strings.TrimSpace(strings.ToLower(raw))
			if input == "y" || input == "yes" {
				return ConfirmProceed
			}
			return ConfirmDeny
		}
	}

	input := strings.TrimSpace(strings.ToLower(readPromptLine(reader, maxPromptInputBytes)))
	if input == "y" || input == "yes" {
		return ConfirmProceed
	}

	return ConfirmDeny
}

var (
	promptReaderMu   sync.Mutex
	lastPromptSource io.Reader
	lastPromptBuf    *bufio.Reader
)

func readPromptLine(reader io.Reader, maxBytes int) string {
	if br, ok := reader.(io.ByteReader); ok {
		buf := make([]byte, 0, 16)
		sawEnd := false
		for len(buf) < maxBytes {
			b, err := br.ReadByte()
			if err != nil {
				sawEnd = true
				break
			}
			if b == '\n' {
				sawEnd = true
				break
			}
			buf = append(buf, b)
		}
		if !sawEnd {
			// Drain the rest of the overlong line so trailing bytes do not
			// contaminate the next confirmation prompt.
			for {
				b, err := br.ReadByte()
				if err != nil || b == '\n' {
					break
				}
			}
			return ""
		}
		return string(buf)
	}

	promptReaderMu.Lock()
	if reader != lastPromptSource {
		lastPromptSource = reader
		lastPromptBuf = bufio.NewReaderSize(reader, maxBytes)
	}
	br := lastPromptBuf
	promptReaderMu.Unlock()

	line, err := br.ReadSlice('\n')
	if errors.Is(err, bufio.ErrBufferFull) {
		// Drain the rest of the overlong line so trailing bytes do not
		// contaminate the next confirmation prompt.
		for errors.Is(err, bufio.ErrBufferFull) {
			_, err = br.ReadSlice('\n')
		}
		return ""
	}
	return string(line)
}
