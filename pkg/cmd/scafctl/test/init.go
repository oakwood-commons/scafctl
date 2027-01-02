// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package test

import (
	"context"
	"fmt"
	"os"

	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/solution/bundler"
	"github.com/oakwood-commons/scafctl/pkg/solution/load"
	"github.com/oakwood-commons/scafctl/pkg/solution/soltesting"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/spf13/cobra"
)

// InitOptions holds configuration for the test init command.
type InitOptions struct {
	IOStreams     *terminal.IOStreams
	CliParams     *settings.Run
	File          string
	positionalRef string

	// selector overrides the solution source router; tests inject a fake.
	selector load.Selector
}

// CommandInit creates the 'test init' subcommand that generates a starter test suite.
func CommandInit(cliParams *settings.Run, ioStreams *terminal.IOStreams, _ string) *cobra.Command {
	opts := &InitOptions{}

	cCmd := &cobra.Command{
		Use:   "init [name[@version]]",
		Short: "Generate a starter test suite from a solution",
		Long: fmt.Sprintf(`Generate skeleton test cases by analyzing a solution's structure.

This command parses the solution YAML and generates starter test definitions
based on the resolvers, validation rules, and workflow actions it finds.
No commands are executed — this is structural analysis only.

The generated YAML is written to stdout and can be pasted into the solution's
spec.testing.cases section or saved to a separate test file.

Examples:
  # Generate tests from a solution file
  %[1]s test init -f solution.yaml

  # Generate tests from a catalog solution
  %[1]s test init my-solution@1.0.0

  # Save generated tests to a file
  %[1]s test init -f solution.yaml > tests.yaml

  # Pipe into a compose file
  %[1]s test init -f solution.yaml >> solution-tests.yaml`, cliParams.BinaryName),
		Args:         cobra.MaximumNArgs(1),
		SilenceUsage: true,
		PreRunE:      newVersionedPositionalPreRunE(&opts.File, &opts.positionalRef, cliParams, ioStreams, "test init"),
		RunE: func(cCmd *cobra.Command, _ []string) error {
			ctx := settings.IntoContext(cCmd.Context(), cliParams)

			runOpts := *opts
			if runOpts.File == "" && runOpts.positionalRef != "" {
				runOpts.File = runOpts.positionalRef
			}
			runOpts.IOStreams = ioStreams
			runOpts.CliParams = cliParams

			return runInit(ctx, &runOpts)
		},
	}

	cCmd.Flags().StringVarP(&opts.File, "file", "f", "", "Path to the solution file (auto-discovered if not provided)")

	return cCmd
}

// runInit implements the test init command logic.
func runInit(ctx context.Context, opts *InitOptions) error {
	w := writer.FromContext(ctx)
	if w == nil {
		w = writer.New(opts.IOStreams, opts.CliParams)
	}

	// Auto-discover the solution file when not provided; fetch a URL,
	// registry, or catalog reference to a temp directory.
	local, err := localSolution(ctx, w, opts.selector, "", opts.File, "")
	if err != nil {
		return err
	}
	defer func() { _ = local.Close() }()
	filePath := local.Path

	// The header names the solution as given, not a resolved or temp path.
	displayName := filePath
	if opts.File != "" {
		displayName = opts.File
	}

	// Read and parse the solution
	data, err := os.ReadFile(filePath)
	if err != nil {
		w.Errorf("reading solution file: %s", err)
		return exitcode.WithCode(fmt.Errorf("reading solution file: %w", err), exitcode.FileNotFound)
	}

	var sol solution.Solution
	if err := sol.UnmarshalFromBytes(data); err != nil {
		w.Errorf("parsing solution: %s", err)
		return exitcode.WithCode(fmt.Errorf("parsing solution: %w", err), exitcode.InvalidInput)
	}

	// Build scaffold input from the parsed solution
	input := &soltesting.ScaffoldInput{
		Resolvers:        sol.Spec.Resolvers,
		Workflow:         sol.Spec.Workflow,
		FileDependencies: bundler.LocalFileDependencies(&sol, filePath),
	}

	// Generate scaffold
	result := soltesting.Scaffold(input)

	// Marshal to YAML and write to stdout
	out, err := soltesting.ScaffoldToYAML(result)
	if err != nil {
		err = fmt.Errorf("marshalling test YAML: %w", err)
		w.Errorf("%v", err)
		return exitcode.WithCode(err, exitcode.GeneralError)
	}

	// Write YAML header comment
	w.Plainlnf("# Generated test scaffold for %s", displayName)
	w.Plainln("# Paste this into your solution's spec section or a compose test file.")
	w.Plainlnf("# Customize assertions and parameters to match your expected behavior.\n")
	w.Plain(string(out))

	return nil
}
