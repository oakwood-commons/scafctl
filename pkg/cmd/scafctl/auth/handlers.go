// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package auth

import (
	"fmt"
	"strings"

	"github.com/MakeNowJust/heredoc/v2"
	"github.com/oakwood-commons/scafctl/pkg/auth/handlerinfo"
	"github.com/oakwood-commons/scafctl/pkg/cmd/flags"
	"github.com/oakwood-commons/scafctl/pkg/cmd/scafctl/get/authhandler"
	"github.com/oakwood-commons/scafctl/pkg/cmdinfo"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/spf13/cobra"
)

// CommandHandlers creates the hidden, deprecated 'auth handlers' alias,
// delegating read-only list and detail inspection to pkg/cmd/scafctl/get/authhandler.
//
// Compatibility warnings are emitted on stderr via writer.WarnStderrf rather
// than cobra.Command.Deprecated so embedders configuring SetOut(stdout) receive
// uncorrupted structured output on stdout.
func CommandHandlers(cliParams *settings.Run, ioStreams *terminal.IOStreams, _ string) *cobra.Command {
	var outputFlags flags.KvxOutputFlags
	var includeCatalog bool
	binName := resolveBinaryName(cliParams)
	outputFlags.AppName = binName
	deprecatedMsg := fmt.Sprintf("use '%s get auth-handler' instead", binName)

	cmd := &cobra.Command{
		Use:         "handlers [name]",
		Short:       "List registered and available auth handlers",
		Hidden:      true,
		Annotations: map[string]string{cmdinfo.DeprecationAnnotationKey: deprecatedMsg},
		Long: strings.ReplaceAll(heredoc.Doc(`
			Show registered and auto-fetchable authentication handlers with their
			discovery metadata.

			Deprecated: use 'scafctl get auth-handler' instead.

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

			Use 'scafctl plugins install <name>' to pre-fetch a handler plugin.
			Use 'scafctl plugins remove <name>' to delete a cached handler plugin.
			Use 'scafctl get auth-handler' as the canonical inspection alias.

			Note: 'scafctl auth token list' shows cached tokens, not handlers. This
			command shows handler discovery and installation status.

			Examples:
			  # List all auth handlers
			  scafctl get auth-handler

			  # Explore handlers interactively (TUI)
			  scafctl get auth-handler -i

			  # Include uninstalled handlers from configured catalogs
			  scafctl get auth-handler --catalog

			  # Show details for a specific handler (including live login status)
			  scafctl get auth-handler github

			  # Show handler details as YAML
			  scafctl get auth-handler github -o yaml

			  # Output as JSON
			  scafctl get auth-handler -o json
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
			w := writer.FromContext(ctx)
			if w != nil && ioStreams != nil {
				w = w.Clone(writer.WithIOStreams(ioStreams))
				ctx = writer.WithWriter(ctx, w)
			} else if w == nil && ioStreams != nil {
				p := cliParams
				if p == nil {
					p = settings.NewCliParams()
				}
				w = writer.New(ioStreams, p)
				ctx = writer.WithWriter(ctx, w)
			}
			if w != nil {
				w.WarnStderrf("Command %q is deprecated, %s", cmd.Name(), deprecatedMsg)
			} else {
				cmd.PrintErrf("Command %q is deprecated, %s\n", cmd.Name(), deprecatedMsg)
			}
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

	return cmd
}
