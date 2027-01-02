package cli

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"

	"github.com/spf13/cobra"

	"github.com/JhnFrankz/upp/internal/adapters"
	"github.com/JhnFrankz/upp/internal/adapters/official"
	"github.com/JhnFrankz/upp/internal/catalog"
	"github.com/JhnFrankz/upp/internal/config"
	"github.com/JhnFrankz/upp/internal/engine"
	"github.com/JhnFrankz/upp/internal/lock"
	"github.com/JhnFrankz/upp/internal/output"
	"github.com/JhnFrankz/upp/internal/platform"
)

// ErrInitDeniedCI is returned when `upp init --ci` would overwrite an existing
// config. The deny happens before any detection work: the exit is non-zero and
// the config file is never touched. This mirrors self-update's Confirmation
// Gate — never auto-proceed, never hang, never silently skip.
var ErrInitDeniedCI = errors.New("init denied in --ci mode")

// ErrInitNonInteractive is returned when `upp init` must confirm an overwrite
// but its input ends before any answer (pipe, cron, closed stdin). Treating
// that EOF as "no" would hide the fact that nothing could be confirmed.
var ErrInitNonInteractive = errors.New("init cannot confirm the overwrite without interactive input")

type initDeps struct {
	acquireLock func() (*lock.Lock, error)
	scanPrompt  func() string // test override; nil reads the answer from in
	in          io.Reader
	out         io.Writer
	errOut      io.Writer
}

// readConfirmation reads one answer line from in. Input that ends before any
// byte is read is ErrInitNonInteractive; a bare Enter is an empty answer.
func readConfirmation(in io.Reader) (string, error) {
	line, err := bufio.NewReader(in).ReadString('\n')
	if err != nil && line == "" {
		return "", ErrInitNonInteractive
	}
	return strings.TrimSpace(line), nil
}

// confirmYesNo reads one answer line from in and reports whether the user
// explicitly confirmed with "y" or "yes" (case-insensitive). Returns io.EOF if
// input ends before any byte is read.
func confirmYesNo(in io.Reader) (bool, error) {
	return confirmYesNoCtx(context.Background(), in)
}

// confirmYesNoCtx reads one answer line from in and unblocks immediately if
// ctx is canceled, returning ctx.Err().
func confirmYesNoCtx(ctx context.Context, in io.Reader) (bool, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if in == nil {
		in = os.Stdin
	}
	type answer struct {
		line string
		err  error
	}
	ch := make(chan answer, 1)
	go func() {
		line, err := readConfirmation(in)
		ch <- answer{line: line, err: err}
	}()
	select {
	case <-ctx.Done():
		return false, ctx.Err()
	case ans := <-ch:
		if ans.err != nil {
			return false, io.EOF
		}
		norm := strings.ToLower(strings.TrimSpace(ans.line))
		return norm == "y" || norm == "yes", nil
	}
}

// NewInitCommand creates the `upp init` command.
func NewInitCommand(gf *GlobalFlags) *cobra.Command {
	return &cobra.Command{
		Use:   "init",
		Args:  cobra.NoArgs,
		Short: "Initialize upp configuration",
		Long:  "Detect installed tools and generate the initial config file.",
		RunE: func(cmd *cobra.Command, args []string) error {
			d := cliDeps.init
			if d.out == nil {
				d.out = cmd.OutOrStdout()
			}
			if d.in == nil {
				d.in = cmd.InOrStdin()
			}
			if d.errOut == nil {
				d.errOut = cmd.ErrOrStderr()
			}
			return runInit(cmd.Context(), gf, d)
		},
	}
}

func runInit(ctx context.Context, gf *GlobalFlags, deps initDeps) error {
	if err := ctx.Err(); err != nil {
		return err
	}

	// An existing config gates the destructive overwrite this command
	// performs. --ci can never answer the overwrite prompt, and the repo's
	// doctrine is to deny rather than auto-proceed or silently skip
	// (self-update Confirmation Gate; security.ConfirmAction). Checked before
	// any detection work so the deny has no side effects.
	if config.Exists() && gf.CI {
		return fmt.Errorf("%w: rerun `upp init` interactively to confirm the overwrite", ErrInitDeniedCI)
	}

	releaseLock, err := acquireOptionalLock(deps.acquireLock)
	if err != nil {
		return err
	}
	defer releaseLock()

	// Re-check after acquiring the lock to close the TOCTOU window under
	// concurrent `upp init --ci` invocations.
	if config.Exists() && gf.CI {
		return fmt.Errorf("%w: rerun `upp init` interactively to confirm the overwrite", ErrInitDeniedCI)
	}

	out := deps.out
	if out == nil {
		out = os.Stdout
	}

	r := output.NewRenderer(out, gf.Quiet)
	r.InitHeader()

	// Detect platform
	p, err := platform.Detect()
	if err != nil {
		return fmt.Errorf("cannot detect platform: %w", err)
	}

	// Get platform-specific adapters
	platformAdapters := official.AdaptersForPlatform(p.OS)

	// Detect which tools are installed concurrently while preserving
	// deterministic platformAdapters ordering.
	present := make([]bool, len(platformAdapters))
	if len(platformAdapters) > 0 {
		jobs := make(chan int, len(platformAdapters))
		for i := range platformAdapters {
			jobs <- i
		}
		close(jobs)

		workers := min(engine.CalculateWorkerCount(runtime.NumCPU()), len(platformAdapters))
		var wg sync.WaitGroup
		for w := 0; w < workers; w++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for idx := range jobs {
					if ctx.Err() != nil {
						return
					}
					present[idx] = platformAdapters[idx].Detect()
				}
			}()
		}
		wg.Wait()
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	detectedSet, skippedReasons := applyInitOwnershipClosure(p.OS, platformAdapters, present)

	detected := make([]string, 0, len(platformAdapters))
	for _, a := range platformAdapters {
		info := a.Info()
		if detectedSet[info.ID] {
			detected = append(detected, info.ID)
			r.InitDetected(info.Name)
		}
	}

	errOut := deps.errOut
	if errOut == nil {
		errOut = os.Stderr
	}
	errRenderer := output.NewRenderer(errOut, gf.Quiet)
	for _, reason := range skippedReasons {
		errRenderer.Warning(reason)
	}
	if len(detected) == 0 {
		errRenderer.Warning("No supported tools detected.")
	}

	// First-run state comes from explicit file existence (D5) — never from
	// applied defaults. Existing config: confirm before overwriting. Reaching
	// here implies no --ci, which denied above.
	if config.Exists() {
		if gf.CI {
			return fmt.Errorf("%w: rerun `upp init` interactively to confirm the overwrite", ErrInitDeniedCI)
		}
		_, _ = fmt.Fprintln(out)
		_, _ = fmt.Fprintln(out, "  Config already exists. Overwrite with new detection?")
		_, _ = fmt.Fprint(out, "  [y/N] ")
		var confirmed bool
		if deps.scanPrompt != nil {
			norm := strings.ToLower(strings.TrimSpace(deps.scanPrompt()))
			confirmed = norm == "y" || norm == "yes"
		} else {
			var err error
			confirmed, err = confirmYesNoCtx(ctx, deps.in)
			if err != nil {
				_, _ = fmt.Fprintln(out)
				if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
					return err
				}
				return fmt.Errorf("%w: rerun `upp init` interactively to confirm the overwrite", ErrInitNonInteractive)
			}
		}
		if !confirmed {
			_, _ = fmt.Fprintln(out, "  Canceled.")
			return nil
		}
	}

	if err := ctx.Err(); err != nil {
		return err
	}
	// Build config with detected tools in a single pass
	cfg := config.DefaultConfig()
	names := catalog.ToolNamesForPlatform(p.OS)
	cfg.Tools = make(map[string]config.ToolConfig, len(names))
	for _, name := range names {
		cfg.Tools[name] = config.ToolConfig{Enabled: detectedSet[name]}
	}

	if err := config.Save(cfg); err != nil {
		return fmt.Errorf("cannot save config: %w", err)
	}
	if cacheDir, cerr := config.CacheDir(); cerr == nil {
		engine.New(cfg, p.OS, engine.WithCheckCache(filepath.Join(cacheDir, "check-cache.json"), engine.DefaultCheckCacheTTL)).InvalidateCheckCache()
	}

	path, _ := config.ConfigPath()
	r.InitConfigGenerated(path)
	return nil
}

// applyInitOwnershipClosure builds the enabled map for detected tools and
// disables any official delegated tool whose owning manager on osName was not
// detected, preventing `upp init` from writing a config that fails closed with
// disabledManagerAdapter on the very next command.
func applyInitOwnershipClosure(osName string, platformAdapters []adapters.Adapter, present []bool) (map[string]bool, []string) {
	detectedSet := make(map[string]bool, len(platformAdapters))
	for i, a := range platformAdapters {
		if present[i] {
			detectedSet[a.Info().ID] = true
		}
	}
	canonOS := osName
	if norm, err := platform.NormalizeOS(osName); err == nil {
		canonOS = norm
	}

	var skipped []string
	for i, a := range platformAdapters {
		if !present[i] {
			continue
		}
		info := a.Info()
		mgrID := info.Manager[osName]
		if mgrID == "" {
			mgrID = info.Manager[canonOS]
		}
		if mgrID == "" && canonOS == platform.OSMacOS {
			mgrID = info.Manager["darwin"]
		}
		if mgrID != "" && !detectedSet[mgrID] {
			detectedSet[info.ID] = false
			skipped = append(skipped, fmt.Sprintf(
				"Skipping %s: detected on PATH, but owning manager %q was not detected (define [custom.%s] to manage standalone)",
				info.Name, mgrID, info.ID,
			))
		}
	}
	return detectedSet, skipped
}
