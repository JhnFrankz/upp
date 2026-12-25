package cli

import (
	"context"
	"fmt"
	"io"
	"os"

	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/JhnFrankz/upp/internal/adapters"
	"github.com/JhnFrankz/upp/internal/config"
	"github.com/JhnFrankz/upp/internal/engine"
	"github.com/JhnFrankz/upp/internal/lock"
	"github.com/JhnFrankz/upp/internal/output"
	"github.com/JhnFrankz/upp/internal/platform"
)

// NewUpdateCommand creates the `upp update` command.
func NewUpdateCommand(gf *GlobalFlags) *cobra.Command {
	uf := &UpdateFlags{}

	cmd := &cobra.Command{
		Use:   "update",
		Args:  cobra.NoArgs,
		Short: "Apply updates to enabled tools",
		Long:  "Process each enabled tool: detect, check, confirm, and update.",
		RunE: func(cmd *cobra.Command, args []string) error {
			if cmd.Flags().Changed("only") && len(ParseFilter(gf.Only)) == 0 {
				return fmt.Errorf("invalid --only filter %q: no tool names specified", gf.Only)
			}
			d := cliDeps.update
			if d.in == nil {
				d.in = cmd.InOrStdin()
			}
			if d.out == nil {
				d.out = cmd.OutOrStdout()
			}
			if d.errOut == nil {
				d.errOut = cmd.ErrOrStderr()
			}
			return runUpdateContext(cmd.Context(), gf, uf, d)
		},
	}

	cmd.Flags().BoolVarP(&uf.DryRun, "dry-run", "n", false, "show planned actions without executing")

	return cmd
}

// updateDeps carries the injectable seams for runUpdate (design D5),
// mirroring selfUpdateDeps. The zero value uses production
// behavior: the production adapter list builder, real TTY detection, and
// the real CheckboxSelector.
type updateDeps struct {
	acquireLock      func() (*lock.Lock, error)
	buildAdapterList func(cfg *config.Config, osName string) []adapters.Adapter
	// stdinIsTTY reports whether stdin is a TTY — the interactive gate
	// (design D2: TTY && !ci && !quiet && !dry-run). Zero value = production
	// stdinIsTTY().
	stdinIsTTY func() bool
	// stdoutIsTTY reports whether stdout is a TTY. Zero value defaults to
	// writerIsTTY when stdinIsTTY is also nil.
	stdoutIsTTY func(io.Writer) bool
	// selector runs the pending-set checkbox selector (design D2/D9) and
	// returns the selected tool IDs plus whether the user canceled. Zero
	// value = production CheckboxSelector over os.Stdout/os.Stdin.
	selector func(pending []output.SelectOption) ([]string, bool)
	in       io.Reader
	out      io.Writer
	errOut   io.Writer
}

// UpdateSession encapsulates the execution context, configuration flags,
// output streams, engine, and adapter inventory for an update invocation.
type UpdateSession struct {
	Ctx         context.Context
	GlobalFlags *GlobalFlags
	UpdateFlags *UpdateFlags
	Renderer    *output.Renderer
	Engine      *engine.Engine
	AllAdapters []adapters.Adapter
	OSName      string
	In          io.Reader
	Out         io.Writer
	ErrOut      io.Writer
	Selector    func(pending []output.SelectOption) ([]string, bool)
}

func (s *UpdateSession) ensureDefaults() {
	if s.Ctx == nil {
		s.Ctx = context.Background()
	}
	if s.GlobalFlags == nil {
		s.GlobalFlags = &GlobalFlags{}
	}
	if s.UpdateFlags == nil {
		s.UpdateFlags = &UpdateFlags{}
	}
	if s.In == nil {
		s.In = os.Stdin
	}
	if s.Out == nil {
		s.Out = os.Stdout
	}
	if s.ErrOut == nil {
		s.ErrOut = os.Stderr
	}
	if s.Renderer == nil {
		s.Renderer = output.NewRendererVerbose(s.Out, s.GlobalFlags.Quiet, s.GlobalFlags.Verbose)
	}
	if s.OSName == "" {
		if p, err := platform.Detect(); err == nil {
			s.OSName = p.OS
		}
	}
	if s.Engine == nil {
		var opts []engine.Option
		if s.AllAdapters != nil {
			opts = append(opts, engine.WithAdapters(s.AllAdapters))
		}
		s.Engine = engine.New(nil, s.OSName, opts...)
	}
}

// NewUpdateSession creates a populated UpdateSession with normalized defaults.
func NewUpdateSession(ctx context.Context, gf *GlobalFlags, uf *UpdateFlags, r *output.Renderer, eng *engine.Engine, allAdapters []adapters.Adapter, osName string, in io.Reader, out io.Writer, errOut ...io.Writer) *UpdateSession {
	var eo io.Writer
	if len(errOut) > 0 && errOut[0] != nil {
		eo = errOut[0]
	}
	s := &UpdateSession{
		Ctx:         ctx,
		GlobalFlags: gf,
		UpdateFlags: uf,
		Renderer:    r,
		Engine:      eng,
		AllAdapters: allAdapters,
		OSName:      osName,
		In:          in,
		Out:         out,
		ErrOut:      eo,
	}
	s.ensureDefaults()
	return s
}

func runUpdate(gf *GlobalFlags, uf *UpdateFlags, deps updateDeps) error {
	return runUpdateContext(context.Background(), gf, uf, deps)
}

func runUpdateContext(ctx context.Context, gf *GlobalFlags, uf *UpdateFlags, deps updateDeps) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if gf != nil && gf.CI {
		ctx = adapters.WithNonInteractive(ctx)
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	if !uf.DryRun {
		releaseLock, err := acquireOptionalLock(deps.acquireLock)
		if err != nil {
			return err
		}
		defer releaseLock()
	}

	in := deps.in
	if in == nil {
		in = os.Stdin
	}
	out := deps.out
	if out == nil {
		out = os.Stdout
	}
	errOut := deps.errOut
	if errOut == nil {
		errOut = os.Stderr
	}
	deps.in = in
	deps.out = out
	deps.errOut = errOut

	resolved, err := resolveSessionAdapters(gf, deps.buildAdapterList, errOut)
	if err != nil {
		return err
	}

	r := output.NewRendererVerbose(out, gf.Quiet, gf.Verbose)

	if uf.DryRun {
		r.DryRunHeader()
	}

	sess := NewUpdateSession(ctx, gf, uf, r, resolved.eng, resolved.allAdapters, resolved.osName, in, out, errOut)
	sess.Selector = deps.selector

	// Interactive gate (design D2): selector only when both stdin and stdout
	// are TTYs and --ci, --quiet, and --dry-run are all unset. Any other
	// combination keeps sequential behavior.
	stdinProbe := deps.stdinIsTTY
	stdoutProbe := deps.stdoutIsTTY
	if stdinProbe == nil {
		stdinProbe = stdinIsTTY
		if stdoutProbe == nil {
			stdoutProbe = writerIsTTY
		}
	}
	isStdoutTTY := true
	if stdoutProbe != nil {
		isStdoutTTY = stdoutProbe(out)
	}
	if stdinProbe() && isStdoutTTY && !gf.CI && !gf.Quiet && !uf.DryRun {
		return sess.RunInteractive(resolved.filteredAdapters)
	}

	return sess.RunSequential(resolved.filteredAdapters)
}

func writerIsTTY(w io.Writer) bool {
	f, ok := w.(*os.File)
	return ok && term.IsTerminal(int(f.Fd()))
}
