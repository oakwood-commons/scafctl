// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package auth

import (
	"strings"

	"github.com/MakeNowJust/heredoc/v2"
	"github.com/oakwood-commons/scafctl/pkg/auth/handlerinfo"
	"github.com/oakwood-commons/scafctl/pkg/cmd/flags"
	"github.com/oakwood-commons/scafctl/pkg/cmd/scafctl/get/authhandler"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/spf13/cobra"
)

// CommandHandlers creates the 'auth handlers' command, delegating list and
// detail rendering to pkg/cmd/scafctl/get/authhandler while retaining the
// 'install' and 'remove' lifecycle subcommands.
func CommandHandlers(cliParams *settings.Run, ioStreams *terminal.IOStreams, _ string) *cobra.Command {
	var outputFlags flags.KvxOutputFlags
	var includeCatalog bool
	binName := resolveBinaryName(cliParams)
	outputFlags.AppName = binName

	cmd := &cobra.Command{
		Use:   "handlers [name]",
		Short: "List registered and available auth handlers",
		Long: strings.ReplaceAll(heredoc.Doc(`
			Show registered and auto-fetchable authentication handlers with their
			discovery metadata.

			Without arguments, lists all handlers. For each handler, shows:
			  - name: handler identifier
			  - status: installed or available
			  - source: built-in, custom-oauth2, plugin, config, or catalog
			  - version: cached or catalog version when known
			  - flows: supported authentication flows

			With a handler name argument, shows detailed information about that
			handler, including its display name, supported flows, capabilities,
			and live authentication status. Use 'scafctl auth status' to check
			live authentication status across all handlers.

			Use -c/--catalog to also include uninstalled auth-handler artifacts from
			local and configured remote catalogs.

			Use 'scafctl auth handlers install <name>' to pre-fetch a handler.
			Use 'scafctl auth handlers remove <name>' to delete a cached handler.
			Use 'scafctl get auth-handler' as the canonical inspection alias.

			Note: 'scafctl auth token list' shows cached tokens, not handlers. This
			command shows handler discovery and installation status.

			Examples:
			  # List all auth handlers
			  scafctl auth handlers

			  # Explore handlers interactively (TUI)
			  scafctl auth handlers -i

			  # Include uninstalled handlers from configured catalogs
			  scafctl auth handlers --catalog

			  # Show details for a specific handler (including live login status)
			  scafctl auth handlers github

			  # Show handler details as YAML
			  scafctl auth handlers github -o yaml

			  # Install a handler from the catalog
			  scafctl auth handlers install github

			  # Remove a cached handler
			  scafctl auth handlers remove github

			  # Output as JSON
			  scafctl auth handlers -o json
		`), settings.CliBinaryName, binName),
		SilenceUsage: true,
		Args:         cobra.MaximumNArgs(1),
		ValidArgsFunction: func(cmd *cobra.Command, args []string, _ string) ([]string, cobra.ShellCompDirective) {
			if len(args) > 0 {
				return nil, cobra.ShellCompDirectiveNoFileComp
			}
			names := handlerinfo.DiscoverNames(cmd.Context(), handlerinfo.Options{
				BinaryName:      binName,
				ScanPluginCache: true,
			})
			return names, cobra.ShellCompDirectiveNoFileComp
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := settings.IntoContext(cmd.Context(), cliParams)
			runner := &authhandler.Options{
				BinaryName:     binName,
				AppNamePrefix:  binName + " auth handlers",
				IOStreams:      ioStreams,
				CliParams:      cliParams,
				KvxOutputFlags: outputFlags,
				Catalog:        includeCatalog,
			}
			if len(args) == 1 {
				return runner.RunGetAuthHandler(ctx, args[0])
			}
			return runner.RunListAuthHandlers(ctx)
		},
	}

	flags.AddKvxOutputFlagsToStruct(cmd, &outputFlags)
	cmd.Flags().BoolVarP(&includeCatalog, "catalog", "c", false, "Include uninstalled auth-handler artifacts from local and configured remote catalogs")

	cmd.AddCommand(commandHandlersInstall(cliParams, ioStreams))
	cmd.AddCommand(commandHandlersRemove(cliParams, ioStreams))

	return cmd
}
