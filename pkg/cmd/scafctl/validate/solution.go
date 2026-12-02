// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package validate

import (
	"context"
	"fmt"
	"strings"

	"github.com/oakwood-commons/scafctl/pkg/cmd/flags"
	cmdlint "github.com/oakwood-commons/scafctl/pkg/cmd/scafctl/lint"
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/lint"
	"github.com/oakwood-commons/scafctl/pkg/logger"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/provider/builtin"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/solution/load"
	"github.com/oakwood-commons/scafctl/pkg/solution/prepare"
	"github.com/oakwood-commons/scafctl/pkg/solution/source"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	pkgvalidate "github.com/oakwood-commons/scafctl/pkg/validate"

	"github.com/spf13/cobra"
)

// solutionOptions holds flags for the 'validate solution' command.
type solutionOptions struct {
	File           string
	Strict         bool
	KvxOutputFlags flags.KvxOutputFlags
}

// CommandValidateSolution creates the 'validate solution' subcommand -- the
// primary validation gate. It loads a solution and runs lint: lint errors (and
// schema violations, which lint reports) fail; lint warnings are surfaced and,
// with --strict, are also fatal. Schema conformance is covered by lint's
// built-in schema check, so it is not double-reported here.
func CommandValidateSolution(cliParams *settings.Run, ioStreams *terminal.IOStreams, path string) *cobra.Command {
	opts := &solutionOptions{}

	binaryName := settings.CliBinaryName
	if cliParams != nil && cliParams.BinaryName != "" {
		binaryName = cliParams.BinaryName
	}

	cCmd := &cobra.Command{
		Use:     "solution [name[@version]]",
		Aliases: []string{"sol", "s", "solutions"},
		Short:   fmt.Sprintf("Validate that a %s solution is correct and ready (runs lint)", binaryName),
		Long: strings.ReplaceAll(`Validate a solution and fail on any error. This is the primary gate: it loads
the solution and runs lint, which includes a JSON Schema conformance check.

Lint errors (including schema violations) always fail. Lint warnings are
surfaced but do not fail by default; pass --strict to treat warnings as fatal
too. --strict also requires official providers to be declared in
bundle.plugins, matching 'run --strict'. Use it in CI pipelines or pre-commit
checks as a single pass/fail gate.

EXIT CODES:
  0  Solution is valid (no errors; warnings allowed unless --strict)
  2  Validation failed (lint errors, or warnings with --strict)
  3  Invalid input (malformed reference or ambiguous discovery)
  4  Solution file or catalog artifact not found
  7  Configuration error (unknown or unconfigured catalog)
  8  Catalog error (catalog unreachable or fetch failed)

Examples:
  # Validate the auto-discovered solution
  scafctl validate solution

  # Validate a specific solution file
  scafctl validate solution -f ./my-solution.yaml

  # Treat warnings as fatal and require official providers to be declared
  scafctl validate solution -f ./my-solution.yaml --strict`, settings.CliBinaryName, binaryName),
		Args:         cobra.MaximumNArgs(1),
		PreRunE:      newValidateSolutionPreRunE(opts, cliParams, ioStreams, binaryName, "validate solution"),
		RunE:         newValidateSolutionRunE(opts, cliParams, ioStreams, path),
		SilenceUsage: true,
	}

	registerValidateSolutionFlags(cCmd, opts)

	return cCmd
}

func registerValidateSolutionFlags(cCmd *cobra.Command, opts *solutionOptions) {
	cCmd.Flags().StringVarP(&opts.File, "file", "f", "", "Solution file path (auto-discovered if not provided, use '-' for stdin)")
	cCmd.Flags().BoolVar(&opts.Strict, "strict", false, "Treat lint warnings as fatal and require official providers to be declared in bundle.plugins, as 'run --strict' does (errors and schema violations are always fatal)")
	flags.AddKvxOutputFlagsToStruct(cCmd, &opts.KvxOutputFlags)
}

func newValidateSolutionPreRunE(opts *solutionOptions, cliParams *settings.Run, ioStreams *terminal.IOStreams, binaryName, subcmd string) func(*cobra.Command, []string) error {
	return func(cmd *cobra.Command, args []string) error {
		fail := func(err error) error {
			var w *writer.Writer
			if cmd != nil && cmd.Context() != nil {
				w = writer.FromContext(cmd.Context())
			}
			if w == nil && ioStreams != nil {
				w = writer.New(ioStreams, cliParams)
			}
			if w != nil {
				w.Errorf("%v", err)
			}
			return exitcode.WithCode(err, exitcode.InvalidInput)
		}
		cmdUsage := binaryName + " " + subcmd
		if _, err := source.ValidateFileFlagPositional(opts.File, cmdUsage); err != nil {
			return fail(err)
		}
		if len(args) > 0 {
			if _, err := source.ValidatePositionalRef(args[0], opts.File, cmdUsage); err != nil {
				return fail(err)
			}
			opts.File = args[0]
		}
		return nil
	}
}

func newValidateSolutionRunE(opts *solutionOptions, cliParams *settings.Run, ioStreams *terminal.IOStreams, _ string) func(*cobra.Command, []string) error {
	return func(cmd *cobra.Command, _ []string) error {
		ctx := settings.IntoContext(cmd.Context(), cliParams)
		if lgr := logger.FromContext(cmd.Context()); lgr != nil {
			ctx = logger.WithLogger(ctx, lgr)
		}
		w := writer.FromContext(cmd.Context())
		if w == nil {
			w = writer.New(ioStreams, cliParams)
		}
		ctx = writer.WithWriter(ctx, w)

		return runValidateSolution(ctx, opts, cliParams, ioStreams)
	}
}

// runValidateSolution orchestrates loading + linting via the domain helper,
// renders findings using the lint command's shared renderer, and applies the
// pass/fail policy. The finding FORMAT is identical to 'scafctl lint' (same
// renderer), but validate is intentionally UNFILTERED: as a gate it shows all
// findings regardless of severity, whereas 'scafctl lint' filters by
// --severity (default info). So the two match at default severity but validate
// deliberately never hides findings.
func runValidateSolution(ctx context.Context, opts *solutionOptions, cliParams *settings.Run, ioStreams *terminal.IOStreams) error {
	registry := defaultRegistry(ctx)

	var routerOpts []load.RouterOption
	if ioStreams != nil && ioStreams.In != nil {
		routerOpts = append(routerOpts, load.WithStdin(ioStreams.In))
	}
	res, err := pkgvalidate.Solution(ctx, opts.File, registry, []lint.Option{lint.WithStrict(opts.Strict)}, routerOpts...)
	if err != nil {
		if w := writer.FromContext(ctx); w != nil {
			w.Errorf("%v", err)
		}
		return exitcode.WithCode(err, prepare.ErrorExitCode(err))
	}

	appName := cliParams.BinaryName
	if appName == "" {
		appName = settings.CliBinaryName
	}
	if renderErr := cmdlint.RenderResult(ctx, res.Lint, appName+" validate solution", ioStreams, opts.KvxOutputFlags, cliParams.NoColor); renderErr != nil {
		return renderErr
	}

	if res.Passed(opts.Strict) {
		return nil
	}

	// Failure: distinguish error-driven vs strict-warning-driven failures.
	if res.Lint.ErrorCount > 0 {
		return exitcode.WithCode(
			fmt.Errorf("validation failed: %d error(s)", res.Lint.ErrorCount),
			exitcode.ValidationFailed,
		)
	}
	return exitcode.WithCode(
		fmt.Errorf("validation failed: %d warning(s) (strict mode)", res.Lint.WarnCount),
		exitcode.ValidationFailed,
	)
}

// defaultRegistry returns the builtin provider registry, falling back to the
// global registry so provider-aware lint rules resolve correctly.
func defaultRegistry(ctx context.Context) *provider.Registry {
	reg, err := builtin.DefaultRegistry(ctx)
	if err != nil {
		return provider.GetGlobalRegistry()
	}
	return reg
}
