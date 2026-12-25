package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"runtime"
	"strings"

	"github.com/spf13/cobra"

	"github.com/JhnFrankz/upp/internal/config"
	"github.com/JhnFrankz/upp/internal/lock"
	"github.com/JhnFrankz/upp/internal/output"
	"github.com/JhnFrankz/upp/internal/uninstall"
)

var (
	ErrUninstallDeniedCI = errors.New("uninstall denied in --ci mode; rerun with -y/--yes to confirm")
	ErrUninstallNotTTY   = errors.New("uninstall requires an interactive terminal; run with -y/--yes to confirm")
)

// UninstallFlags holds flags specific to the uninstall command.
type UninstallFlags struct {
	DryRun bool
	Yes    bool
}

// uninstallDeps carries the injectable seams for runUninstall.
type uninstallDeps struct {
	acquireLock func() (*lock.Lock, error)
	execPath    func() (string, error)
	configDir   func() (string, error)
	cacheDir    func() (string, error)
	discover    func(execPath, configDir, cacheDir string) ([]uninstall.Target, error)
	remove      func(string) error
	removeAll   func(string) error
	stdin       io.Reader
	errOut      io.Writer
	isTTY       func() bool
}

// NewUninstallCommand creates the `upp uninstall` command.
func NewUninstallCommand(gf *GlobalFlags) *cobra.Command {
	flags := UninstallFlags{}

	cmd := &cobra.Command{
		Use:   "uninstall",
		Args:  cobra.NoArgs,
		Short: "Uninstall upp and remove all binaries, configuration, and caches",
		Long: "Completely uninstall upp by removing the active binary, historical backups, " +
			"config directory, and cache directory.\n" +
			"Zero-Sudo policy: upp never escalates privileges. If an unwritable path is encountered, " +
			"it performs best-effort deletion, emits remediation instructions, and exits with code 1.",
		RunE: func(cmd *cobra.Command, args []string) error {
			d := cliDeps.uninstall
			if d.stdin == nil {
				d.stdin = cmd.InOrStdin()
			}
			if d.errOut == nil {
				d.errOut = cmd.ErrOrStderr()
			}
			return runUninstall(cmd.Context(), gf, flags, cmd.OutOrStdout(), d)
		},
	}

	cmd.Flags().BoolVarP(&flags.DryRun, "dry-run", "n", false, "preview targets to be removed without deleting anything")
	cmd.Flags().BoolVarP(&flags.Yes, "yes", "y", false, "confirm uninstallation without interactive prompt")

	return cmd
}

// runUninstall executes the uninstallation process or simulates it under --dry-run.
func runUninstall(ctx context.Context, gf *GlobalFlags, flags UninstallFlags, out io.Writer, deps uninstallDeps) error {
	if err := ctx.Err(); err != nil {
		return err
	}

	if deps.execPath == nil {
		deps.execPath = os.Executable
	}
	if deps.configDir == nil {
		deps.configDir = config.ConfigDir
	}
	if deps.cacheDir == nil {
		deps.cacheDir = config.CacheDir
	}
	if deps.discover == nil {
		deps.discover = uninstall.DiscoverTargets
	}
	if deps.remove == nil {
		deps.remove = uninstall.RemoveBinary
	}
	if deps.removeAll == nil {
		deps.removeAll = os.RemoveAll
	}
	if deps.stdin == nil {
		deps.stdin = os.Stdin
	}
	if deps.isTTY == nil {
		deps.isTTY = stdinIsTTY
	}

	if !flags.DryRun && !flags.Yes {
		if gf.CI {
			return ErrUninstallDeniedCI
		}
		if deps.isTTY != nil && !deps.isTTY() {
			return ErrUninstallNotTTY
		}
	}

	if err := ctx.Err(); err != nil {
		return err
	}

	execPath, err := deps.execPath()
	if err != nil {
		return fmt.Errorf("cannot locate upp binary: %w", err)
	}

	cfgDir, err := deps.configDir()
	if err != nil {
		return fmt.Errorf("cannot resolve config directory: %w", err)
	}
	cDir, err := deps.cacheDir()
	if err != nil {
		return fmt.Errorf("cannot resolve cache directory: %w", err)
	}

	if err := ctx.Err(); err != nil {
		return err
	}

	var releaseLock func()
	if !flags.DryRun {
		var err error
		releaseLock, err = acquireOptionalLock(deps.acquireLock)
		if err != nil {
			return err
		}
		defer func() {
			if releaseLock != nil {
				releaseLock()
			}
		}()
	}

	targets, err := deps.discover(execPath, cfgDir, cDir)
	if err != nil {
		return fmt.Errorf("cannot discover uninstall targets: %w", err)
	}

	if err := ctx.Err(); err != nil {
		return err
	}

	r := output.NewRenderer(out, gf.Quiet)

	if flags.DryRun {
		r.UninstallDryRunHeader()
		for _, t := range targets {
			if err := ctx.Err(); err != nil {
				return err
			}
			if !t.Exists {
				continue
			}
			r.UninstallDryRunTarget(string(t.Type), t.Path)
		}
		return nil
	}

	if !flags.Yes {
		presentUninstallPlan(r, targets)
		_, _ = fmt.Fprint(out, "Proceed with uninstallation? [y/N]: ")
		confirmed, err := confirmYesNoCtx(ctx, deps.stdin)
		if err != nil {
			_, _ = fmt.Fprintln(out)
		}
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return err
		}
		if err != nil || !confirmed {
			r.UninstallCanceled()
			return nil
		}
	}

	if err := ctx.Err(); err != nil {
		return err
	}

	removeWrapper := func(p string) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		return deps.remove(p)
	}
	removeAllWrapper := func(p string) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		return deps.removeAll(p)
	}

	if releaseLock != nil {
		releaseLock()
		releaseLock = nil
	}

	errs := uninstall.Execute(targets, removeWrapper, removeAllWrapper)
	if err := ctx.Err(); err != nil {
		return err
	}

	// Report successful deletions
	failedMap := make(map[string]bool)
	for _, e := range errs {
		failedMap[e.Target.Path] = true
	}
	for _, t := range targets {
		if t.Exists && !failedMap[t.Path] {
			r.UninstallRemoved(string(t.Type), t.Path)
		}
	}

	if len(errs) > 0 {
		errOut := deps.errOut
		if errOut == nil {
			errOut = os.Stderr
		}
		errR := output.NewRenderer(errOut, gf.Quiet)
		for _, e := range errs {
			errR.Warning(fmt.Sprintf("could not remove %s (%s): %v. Run manual command: %s",
				e.Target.Type, e.Target.Path, e.Err, manualRemoveCommand(runtime.GOOS, e.Target)))
		}
		return errors.New("uninstall completed with warnings; some files could not be removed due to permissions")
	}

	r.UninstallDone()
	return nil
}

// manualRemoveCommand returns the command a user can run by hand to remove a
// target that upp could not delete. It is only ever printed, never executed.
// Binaries and backups are single files (no recursion); config and cache
// targets are directories. Windows gets a PowerShell command, other systems a
// sudo rm, since the usual failure there is a permission denial.
func manualRemoveCommand(goos string, t uninstall.Target) string {
	recursive := t.Type != uninstall.TargetBinary && t.Type != uninstall.TargetBackup
	if goos == "windows" {
		flags := "-Force"
		if recursive {
			flags = "-Force -Recurse"
		}
		return "Remove-Item " + flags + " -LiteralPath '" + strings.ReplaceAll(t.Path, "'", "''") + "'"
	}
	flags := "-f"
	if recursive {
		flags = "-rf"
	}
	return "sudo rm " + flags + " " + shellQuote(t.Path)
}

// shellQuote leaves plain paths untouched and single-quotes anything else.
func shellQuote(p string) string {
	plain := p != ""
	for _, c := range p {
		isAlnum := c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
		if !isAlnum && !strings.ContainsRune("/._-+:@%=,", c) {
			plain = false
			break
		}
	}
	if plain {
		return p
	}
	return "'" + strings.ReplaceAll(p, "'", `'\''`) + "'"
}
