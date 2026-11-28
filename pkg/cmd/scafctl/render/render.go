// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package render

import (
	"fmt"
	"strings"

	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/spf13/cobra"
)

// CommandRender creates the 'render' command that renders artifacts for
// external execution. When invoked without a subcommand, it defaults to
// rendering a solution directly (equivalent to 'render solution').
func CommandRender(cliParams *settings.Run, ioStreams *terminal.IOStreams, path string) *cobra.Command {
	options := &SolutionOptions{}

	binName := settings.CliBinaryName
	if cliParams != nil && cliParams.BinaryName != "" {
		binName = cliParams.BinaryName
	} else if path != "" {
		binName = strings.SplitN(path, "/", 2)[0]
	}

	cCmd := &cobra.Command{
		Use:     "render [name[@version]]",
		Aliases: []string{"rn"},
		Short:   fmt.Sprintf("Renders %s artifacts for external execution", binName),
		Long: strings.ReplaceAll(`Render produces executor-ready artifacts from solutions.

When invoked without a subcommand, runs 'render solution': resolves defined
resolvers and outputs the materialized action graph (or emits the post-compose
effective YAML with --effective, visualizes dependencies with --action-graph,
or saves a resolver execution snapshot with --snapshot).

SUBCOMMANDS:
  solution  Render a solution's action graph, dependency graph, effective YAML, or snapshot (default)

Examples:
  # Render auto-discovered solution in the current directory
  scafctl render

  # Emit the effective (post-compose) solution YAML without executing resolvers
  scafctl render --effective -o yaml

  # Render a specific solution file as YAML
  scafctl render -f ./solution.yaml -o yaml

  # Render a solution from the catalog by name
  scafctl render my-app`, settings.CliBinaryName, binName),
		Args:         cobra.MaximumNArgs(1),
		PreRun:       newSolutionPreRun(options),
		RunE:         newSolutionRunE(options, cliParams, ioStreams, path, "render"),
		SilenceUsage: true,
	}

	registerSolutionFlags(cCmd, options)

	cCmd.AddCommand(CommandSolution(cliParams, ioStreams, fmt.Sprintf("%s/%s", path, cCmd.Name())))

	return cCmd
}
