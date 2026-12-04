// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package validate

import (
	"fmt"
	"strings"

	"github.com/MakeNowJust/heredoc/v2"
	"github.com/oakwood-commons/scafctl/pkg/cmd/scafctl/run"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/spf13/cobra"
)

// CommandValidate creates the 'validate' command that checks solutions,
// resolvers, schemas, and validation rules. When invoked without a subcommand,
// it defaults to 'validate solution'.
func CommandValidate(cliParams *settings.Run, ioStreams *terminal.IOStreams, path string) *cobra.Command {
	opts := &SolutionOptions{
		CliParams:  cliParams,
		IOStreams:  ioStreams,
		Subcommand: "validate",
	}

	binaryName := settings.CliBinaryName
	var cmdPrefix []string
	if cliParams != nil {
		if cliParams.BinaryName != "" {
			binaryName = cliParams.BinaryName
		}
		cmdPrefix = cliParams.CommandPrefix
	}
	invPrefix := settings.InvocationPrefix(binaryName, cmdPrefix)

	cCmd := &cobra.Command{
		Use:   "validate [name[@version]]",
		Short: fmt.Sprintf("Validate %s solutions, resolvers, and schemas", binaryName),
		Long: strings.ReplaceAll(heredoc.Doc(`
			Validate definitions and fail on any error.

			When invoked without a subcommand, runs 'validate solution': loads one or
			more solutions and checks JSON Schema conformance, expressions, templates,
			dependencies, provider inputs, and authoring rules. Errors and schema
			violations fail; warnings are surfaced and, with --strict, are also fatal.

			Run 'scafctl validate rules' for the full rule catalog, or
			'scafctl validate rules <name>' to explain a single rule in detail.

			SUBCOMMANDS:
			  solution  Validate one or more solutions end-to-end (default)
			  resolver  Execute resolvers (resolve, transform, validate) and check the solution
			  schema    Validate arbitrary data against a JSON Schema (JSON or YAML)
			  rules     List validation rules or explain a specific rule
		`), settings.CliBinaryName, invPrefix),
		Example: strings.ReplaceAll(heredoc.Doc(`
			# Validate the auto-discovered solution
			scafctl validate

			# Validate a specific solution file
			scafctl validate -f ./solution.yaml

			# Validate multiple files, directories, and globs while excluding fixtures
			scafctl validate -f actions.yaml -f examples/solutions -f "tests/**/*.yaml" --exclude "**/bad-*/**"

			# Treat warnings as fatal and require official providers to be declared
			scafctl validate -f ./solution.yaml --strict

			# Auto-fix fixable findings or preview a unified diff
			scafctl validate -f ./solution.yaml --fix
			scafctl validate -f ./solution.yaml --fix-dry-run --diff

			# List all validation rules or explain a single rule
			scafctl validate rules
			scafctl validate rules missing-description
		`), settings.CliBinaryName, invPrefix),
		Args:         cobra.MaximumNArgs(1),
		PreRunE:      NewSolutionPreRunE(opts, cliParams, ioStreams, "validate"),
		RunE:         NewSolutionRunE(opts, cliParams, ioStreams),
		SilenceUsage: true,
	}

	RegisterSolutionFlags(cCmd, opts)

	validatePath := fmt.Sprintf("%s/%s", path, cCmd.Name())
	cCmd.AddCommand(CommandValidateSolution(cliParams, ioStreams, validatePath))
	cCmd.AddCommand(run.CommandValidateResolver(cliParams, ioStreams, validatePath))
	cCmd.AddCommand(CommandValidateSchema(cliParams, ioStreams, validatePath))
	cCmd.AddCommand(CommandValidateRules(cliParams, ioStreams, validatePath))

	return cCmd
}
