// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package test

import (
	"context"
	"fmt"

	"github.com/oakwood-commons/scafctl/pkg/cmd/flags"
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/solution/load"
	"github.com/oakwood-commons/scafctl/pkg/solution/soltesting"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/kvx"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/spf13/cobra"
)

// ListOptions holds configuration for the test list command.
type ListOptions struct {
	IOStreams       *terminal.IOStreams
	CliParams       *settings.Run
	File            string
	TestsPath       string
	IncludeBuiltins bool
	Filter          []string
	Tag             []string
	Solution        []string
	positionalRef   string

	// selector overrides the solution source router; tests inject a fake.
	selector load.Selector

	// kvx output integration
	flags.KvxOutputFlags
}

// CommandList creates the 'test list' subcommand.
func CommandList(cliParams *settings.Run, ioStreams *terminal.IOStreams, _ string) *cobra.Command {
	opts := &ListOptions{}

	cCmd := &cobra.Command{
		Use:     "list [name[@version]]",
		Aliases: []string{"ls", "l"},
		Short:   "List available tests without executing them",
		Long: fmt.Sprintf(`List all functional tests defined in solution files.

Shows test names, commands, tags, and skip status without running any tests.
Useful for discovering available tests and verifying test configuration.

Examples:
  # Auto-discover solution in current directory
  %[1]s test list

  # List all tests in a solution
  %[1]s test list -f ./solution.yaml

  # List tests from a catalog solution
  %[1]s test list my-solution@1.0.0

  # List tests from a directory
  %[1]s test list --tests-path ./solutions/

  # Include builtin tests
  %[1]s test list -f ./solution.yaml --include-builtins

  # Filter by tag
  %[1]s test list -f ./solution.yaml --tag smoke

  # Output as JSON
  %[1]s test list -f ./solution.yaml -o json`, cliParams.BinaryName),
		Args:         cobra.MaximumNArgs(1),
		SilenceUsage: true,
		PreRunE:      newVersionedPositionalPreRunE(&opts.File, &opts.positionalRef, cliParams, ioStreams, "test list"),
		RunE: func(cCmd *cobra.Command, _ []string) error {
			ctx := settings.IntoContext(cCmd.Context(), cliParams)

			runOpts := *opts
			if runOpts.File == "" && runOpts.positionalRef != "" {
				runOpts.File = runOpts.positionalRef
			}
			runOpts.IOStreams = ioStreams
			runOpts.CliParams = cliParams
			runOpts.AppName = resolveTestAppName(cliParams, "test list")

			return runList(ctx, &runOpts)
		},
	}

	// Register flags
	cCmd.Flags().StringVarP(&opts.File, "file", "f", "", "Solution file path (auto-discovered if not provided)")
	cCmd.Flags().StringVar(&opts.TestsPath, "tests-path", "", "Path to directory containing solution files with tests")
	flags.AddKvxOutputFlagsToStruct(cCmd, &opts.KvxOutputFlags)
	cCmd.Flags().BoolVar(&opts.IncludeBuiltins, "include-builtins", false, "Include builtin tests in the listing")
	cCmd.Flags().StringArrayVar(&opts.Filter, "filter", nil, "Filter tests by name glob pattern (can be repeated)")
	cCmd.Flags().StringArrayVar(&opts.Tag, "tag", nil, "Filter tests by tag (can be repeated)")
	cCmd.Flags().StringArrayVar(&opts.Solution, "solution", nil, "Filter by solution name glob pattern (can be repeated)")

	return cCmd
}

// runList implements the test list command logic.
func runList(ctx context.Context, opts *ListOptions) error {
	w := writer.FromContext(ctx)
	if w == nil {
		w = writer.New(opts.IOStreams, opts.CliParams)
	}

	// Priority: --tests-path > -f/positional arg > auto-discover. A URL,
	// registry, or catalog reference is fetched to a temp directory.
	emitNotice := !kvx.IsQuietFormat(kvx.OutputFormat(opts.Output))
	local, err := localSolutionWithNotice(ctx, w, opts.selector, opts.TestsPath, opts.File, testsPathHint, emitNotice)
	if err != nil {
		return err
	}
	defer func() { _ = local.Close() }()

	solutions, err := soltesting.DiscoverSolutions(local.Path)
	if err != nil {
		if w != nil {
			w.Errorf("discovery failed: %s", err)
		}
		return exitcode.WithCode(err, exitcode.FileNotFound)
	}

	// Apply filters
	filterOpts := soltesting.FilterOptions{
		NamePatterns:     opts.Filter,
		Tags:             opts.Tag,
		SolutionPatterns: opts.Solution,
	}
	solutions = soltesting.FilterTests(solutions, filterOpts)

	if len(solutions) == 0 {
		if w != nil {
			w.Info("No solutions with tests found.")
		}
		return nil
	}

	// Report
	noColor := opts.CliParams != nil && opts.CliParams.NoColor
	outputOpts := flags.ToKvxOutputOptions(&opts.KvxOutputFlags,
		kvx.WithIOStreams(opts.IOStreams),
		kvx.WithOutputContext(ctx),
		kvx.WithOutputNoColor(noColor),
	)

	return soltesting.ReportList(solutions, outputOpts, opts.IncludeBuiltins)
}

func resolveTestAppName(cliParams *settings.Run, subcmd string) string {
	bin := settings.CliBinaryName
	var cmdPrefix []string
	if cliParams != nil {
		if cliParams.BinaryName != "" {
			bin = cliParams.BinaryName
		}
		cmdPrefix = cliParams.CommandPrefix
	}
	return settings.InvocationPrefix(bin, cmdPrefix) + " " + subcmd
}
