// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package commands

import (
	"github.com/MakeNowJust/heredoc/v2"
	"github.com/oakwood-commons/scafctl/pkg/cmd/flags"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/spf13/cobra"
)

// CommandExplore creates the top-level 'explore' command, which serves as an
// ergonomic interactive alias for 'get command -i' with split preview and an
// x-kvx-form flag builder.
func CommandExplore(cliParams *settings.Run, ioStreams *terminal.IOStreams, binaryName string) *cobra.Command {
	opts := &Options{
		KvxOutputFlags: flags.KvxOutputFlags{
			Output:      "auto",
			Interactive: true,
		},
	}
	binaryName = resolveBinaryName(cliParams, binaryName)

	cmd := &cobra.Command{
		Use:   "explore [command...]",
		Short: "Interactively explore CLI commands and build invocations",
		Long: heredoc.Docf(`
			Launch an interactive TUI to browse, search, and build %[1]s CLI commands.

			Without arguments, opens the searchable command catalog with a live
			master-detail split preview (on wide terminals) and an interactive
			flag builder (x-kvx-form) for every command.

			With a command path argument (for example, 'run solution'), jumps
			directly into that command's interactive flag builder where you can
			edit flags, preview the invocation, copy it to the clipboard, or submit
			to emit the constructed command.

			Equivalent to '%[1]s get command -i'.
		`, binaryName),
		Example: heredoc.Docf(`
			# Browse all commands interactively
			$ %[1]s explore

			# Browse only actionable leaf commands
			$ %[1]s explore --leaf

			# Jump directly to the interactive flag builder for 'run solution'
			$ %[1]s explore run solution
		`, binaryName),
		RunE: func(cmd *cobra.Command, args []string) error {
			opts.IOStreams = ioStreams
			opts.CliParams = cliParams
			opts.AppName = binaryName
			opts.BinaryName = binaryName
			opts.Interactive = true
			return runCommands(cmd, args, opts, binaryName+" explore")
		},
		SilenceUsage: true,
	}

	cmd.Flags().BoolVar(&opts.LeafOnly, "leaf", false, "Show only leaf commands (actionable, no subcommands)")
	cmd.Flags().StringVarP(&opts.Where, "where", "w", "", "Per-item CEL boolean filter for commands (e.g., '_.group == \"core\"')")

	return cmd
}
