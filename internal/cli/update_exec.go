package cli

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/JhnFrankz/upp/internal/adapters"
	"github.com/JhnFrankz/upp/internal/engine"
	"github.com/JhnFrankz/upp/internal/output"
	"github.com/JhnFrankz/upp/internal/platform"
	"github.com/JhnFrankz/upp/internal/security"
)

// enforceRiskFor reports whether a planned row's REAL command risk must decide
// the confirmation decision instead of the TrustOfficial auto-proceed shortcut.
//
// Interactive: any command above RiskLow must be confirmed, whoever ships it,
// so no official row ever runs a dangerous command unseen — apt's
// `sudo apt install --only-upgrade apt` prompts exactly like pacman's.
//
// --ci cannot prompt, so upp answers only for the commands it ships. An official
// adapter's command is a fixed, reviewed string inside the binary, so it
// proceeds; a custom command comes from the user's config and cannot be vouched
// for, so anything above RiskLow fails closed (spec security-model: `--ci` MUST
// fail high-risk custom updates even when trusted).
func enforceRiskFor(trust security.TrustLevel, risk security.RiskLevel, ci bool) bool {
	if risk == security.RiskLow {
		return false
	}
	return !ci || trust != security.TrustOfficial
}

// allAdaptersArg returns a slice suitable for passing to variadic ...[]adapters.Adapter functions.
func (s *UpdateSession) allAdaptersArg() [][]adapters.Adapter {
	if s.AllAdapters != nil {
		return [][]adapters.Adapter{s.AllAdapters}
	}
	return nil
}

func isCustomAdapter(a adapters.Adapter) bool {
	if a == nil {
		return false
	}
	inner := adapters.UnwrapAdapter(a)
	if _, ok := inner.(*adapters.CustomAdapter); ok {
		return true
	}
	if c, ok := inner.(interface{ IsCustom() bool }); ok {
		return c.IsCustom()
	}
	return false
}

func lookupDeclaredManager(m map[string]string, osName string) string {
	if len(m) == 0 {
		return ""
	}
	if v := m[osName]; v != "" {
		return v
	}
	if canon, err := platform.NormalizeOS(osName); err == nil && canon != osName {
		return m[canon]
	}
	return ""
}

// ExecutePlannedUpdate is the single executor shared by the sequential and
// interactive update paths. It preserves the exact execution parity between
// them: (1) --quiet suppression; (2) security risk classification against the
// planned command; (3) confirm prompt; (4) PackageUpdater delegation for owned
// tools; (5) timeout wrapping.
//
// The single source of truth for the update command is PlannedUpdate.Command
// (design D2 — declared equals planned). The single source of truth for risk
// is PlannedUpdate.RiskCommand (design D3 — custom check/update elevated risk
// prompts on both paths). Confirmation risk is evaluated directly from
// RiskCommand in enforceRiskFor for every row.
func (s *UpdateSession) ExecutePlannedUpdate(p engine.PlannedUpdate, a adapters.Adapter, index, total int) output.ToolResult {
	if s == nil {
		return output.ToolResult{
			Name:   p.ToolName,
			Status: output.StatusFailed,
			Error:  fmt.Errorf("update session is nil"),
		}
	}
	s.ensureDefaults()

	if a == nil {
		return output.ToolResult{
			Name:   p.ToolName,
			Status: output.StatusFailed,
			Error:  fmt.Errorf("adapter is nil"),
		}
	}

	info := a.Info()

	if !s.GlobalFlags.Quiet && total > 1 {
		s.Renderer.Progress("Updating", index, total, info.Name)
	}

	ctx := s.Ctx
	if s.GlobalFlags.CI {
		ctx = adapters.WithNonInteractive(ctx)
	}
	riskLevel := security.ClassifyCommand(p.RiskCommand)
	decision := security.ConfirmAction(security.ConfirmConfig{
		Context:     ctx,
		ToolName:    p.ToolName,
		TrustLevel:  p.Trust,
		RiskLevel:   riskLevel,
		Command:     p.RiskCommand,
		Privileges:  p.Privileges,
		CI:          s.GlobalFlags.CI,
		Quiet:       s.GlobalFlags.Quiet,
		Reader:      s.In,
		Writer:      s.Out,
		EnforceRisk: enforceRiskFor(p.Trust, riskLevel, s.GlobalFlags.CI),
	})

	switch decision {
	case security.ConfirmCanceled:
		err := context.Canceled
		if ctx != nil && ctx.Err() != nil {
			err = ctx.Err()
		}
		return output.ToolResult{
			Name:   p.ToolName,
			Status: output.StatusFailed,
			Error:  err,
		}
	case security.ConfirmDeny:
		return output.ToolResult{
			Name:   p.ToolName,
			Status: output.StatusDenied,
		}
	case security.ConfirmError:
		return output.ToolResult{
			Name:   p.ToolName,
			Status: output.StatusFailed,
			Error:  fmt.Errorf("CI mode: elevated risk requires confirmation"),
		}
	}

	var result adapters.Result
	var updateErr error
	if p.ManagerID != "" && p.PackageName != "" {
		owner := engine.AdapterByID(p.ManagerID, s.allAdaptersArg()...)
		if updater, ok := owner.(adapters.PackageUpdater); ok {
			result, updateErr = updater.UpdatePackage(ctx, p.PackageName)
		} else if s.AllAdapters != nil && !isCustomAdapter(a) {
			return output.ToolResult{
				Name:   p.ToolName,
				Status: output.StatusFailed,
				Error:  fmt.Errorf("manager %q is unavailable or disabled in configuration; disable %q or enable %q", p.ManagerID, p.ToolID, p.ManagerID),
			}
		} else {
			result, updateErr = a.Update(ctx, false)
		}
	} else if s.AllAdapters != nil && !isCustomAdapter(a) {
		if declaredMgr := lookupDeclaredManager(info.Manager, s.OSName); declaredMgr != "" {
			return output.ToolResult{
				Name:   p.ToolName,
				Status: output.StatusFailed,
				Error:  fmt.Errorf("manager %q is disabled in configuration; disable %q or enable %q", declaredMgr, p.ToolID, declaredMgr),
			}
		}
		result, updateErr = a.Update(ctx, false)
	} else {
		result, updateErr = a.Update(ctx, false)
	}

	if updateErr != nil {
		errStderr := result.Stderr
		if errStderr == "" {
			errStderr = updateErr.Error()
		}
		errMsg := result.Error
		if errMsg == nil {
			if errors.Is(updateErr, context.DeadlineExceeded) {
				errMsg = engine.TimeoutErr(p.ToolName, "update", updateErr)
			} else if errors.Is(updateErr, context.Canceled) {
				errMsg = updateErr
			} else {
				errMsg = fmt.Errorf("update failed")
			}
		} else {
			errMsg = engine.TimeoutErr(p.ToolName, "update", errMsg)
		}
		return output.ToolResult{
			Name:   p.ToolName,
			Status: output.StatusFailed,
			Error:  errMsg,
			Stderr: errStderr,
		}
	}

	if result.Success {
		if result.NoUpdate {
			ver := result.Before
			if ver == "" || ver == "unknown" {
				ver = p.CurrentVersion
			}
			return output.ToolResult{
				Name:    p.ToolName,
				Status:  output.StatusCurrent,
				Version: ver,
			}
		}
		ver := result.After
		if ver == "" && p.LatestVersion != "" {
			ver = p.LatestVersion
		}
		fromVer := p.CurrentVersion
		if fromVer == "" {
			fromVer = result.Before
		}
		if fromVer != "" && ver != "" && fromVer != ver && !strings.Contains(ver, "→") {
			ver = fmt.Sprintf("%s → %s", fromVer, ver)
		}
		return output.ToolResult{
			Name:    p.ToolName,
			Status:  output.StatusUpdated,
			Version: ver,
		}
	}

	errMsg := result.Error
	if errMsg == nil {
		errMsg = fmt.Errorf("update failed")
	}
	errStderr := result.Stderr
	if errStderr == "" {
		errStderr = errMsg.Error()
	}
	return output.ToolResult{
		Name:   p.ToolName,
		Status: output.StatusFailed,
		Error:  engine.TimeoutErr(p.ToolName, "update", errMsg),
		Stderr: errStderr,
	}
}
