package cli

import (
	"context"
	"errors"
	"io"

	"github.com/JhnFrankz/upp/internal/adapters/official"
	"github.com/JhnFrankz/upp/internal/doctor"
	"github.com/JhnFrankz/upp/internal/output"
	"github.com/spf13/cobra"
)

type doctorDeps struct {
	diagnose func(ctx context.Context, deps doctor.DoctorDeps) []doctor.CheckResult
	deps     doctor.DoctorDeps
}

// NewDoctorCommand creates the `upp doctor` command.
func NewDoctorCommand(gf *GlobalFlags) *cobra.Command {
	var noNetwork bool
	cmd := &cobra.Command{
		Use:   "doctor",
		Args:  cobra.NoArgs,
		Short: "Run environment and configuration diagnostics",
		Long: "Run environment and configuration diagnostics: inspect configuration validity, " +
			"storage permissions, orphaned process locks, package manager conflicts, active tool PATH shadowing, " +
			"and upstream network connectivity.",
		RunE: func(cmd *cobra.Command, args []string) error {
			d := cliDeps.doctor
			if noNetwork {
				d.deps.SkipNetwork = true
			}
			return runDoctor(cmd.Context(), gf, cmd.OutOrStdout(), d)
		},
	}
	cmd.Flags().BoolVar(&noNetwork, "no-network", false, "Skip upstream HTTPS connectivity checks")
	return cmd
}

func runDoctor(ctx context.Context, gf *GlobalFlags, out io.Writer, deps doctorDeps) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if gf == nil {
		gf = &GlobalFlags{}
	}

	if deps.diagnose == nil {
		deps.diagnose = doctor.Diagnose
	}
	if deps.deps.Adapters == nil {
		deps.deps.Adapters = official.AdaptersForCurrentPlatform()
	}

	results := deps.diagnose(ctx, deps.deps)
	if err := ctx.Err(); err != nil {
		return err
	}

	r := output.NewRendererVerbose(out, gf.Quiet, gf.Verbose)
	presentDoctorResults(r, results, gf.Quiet, gf.Verbose)

	if doctor.HasErrors(results) {
		return errors.New("doctor found issues that require attention")
	}

	return nil
}
