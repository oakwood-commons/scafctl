// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

// Package vendor provides CLI commands for managing solution lockfiles and vendored dependencies.
package vendor

import (
	"context"
	"fmt"

	"github.com/MakeNowJust/heredoc/v2"
	"github.com/oakwood-commons/scafctl/pkg/cmd/cmdutil"
	"github.com/oakwood-commons/scafctl/pkg/cmdinfo"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/spf13/cobra"
)

// CommandLock creates the primary lock command group.
func CommandLock(cliParams *settings.Run, ioStreams *terminal.IOStreams, path string) *cobra.Command {
	cmd := cmdutil.MakeHelpOnlyGroup(&cobra.Command{
		Use:          "lock",
		Short:        "Manage solution lockfile and pinned dependencies",
		SilenceUsage: true,
		Long: heredoc.Doc(`
			Commands for managing solution.lock and vendored catalog dependencies
			used by solution bundles.
		`),
	})

	cmd.AddCommand(CommandUpdate(cliParams, ioStreams, path))

	return cmd
}

// CommandVendor creates the hidden, deprecated vendor command group forwarding to lock subcommands.
//
// Compatibility warnings are emitted on stderr rather than cobra.Command.Deprecated
// so embedders configuring SetOut(stdout) receive clean stdout output.
func CommandVendor(cliParams *settings.Run, ioStreams *terminal.IOStreams, path string) *cobra.Command {
	binName := resolveBinaryName(context.Background(), cliParams, "")
	deprecatedMsg := fmt.Sprintf("use '%s lock' instead", binName)
	cmd := &cobra.Command{
		Use:          "vendor",
		Aliases:      []string{"vend"},
		Short:        "Manage vendored solution dependencies",
		Hidden:       true,
		Annotations:  map[string]string{cmdinfo.DeprecationAnnotationKey: deprecatedMsg},
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		Long: fmt.Sprintf(heredoc.Doc(`
			Commands for managing vendored catalog dependencies
			used by solution bundles.

			Deprecated: use '%s lock' instead.
		`), binName),
		RunE: func(c *cobra.Command, _ []string) error {
			w := writer.FromContext(c.Context())
			if w != nil && ioStreams != nil {
				w = w.Clone(writer.WithIOStreams(ioStreams))
			} else if w == nil && ioStreams != nil {
				p := cliParams
				if p == nil {
					p = settings.NewCliParams()
				}
				w = writer.New(ioStreams, p)
			}
			if w != nil {
				w.WarnStderrf("Command %q is deprecated, %s", c.Name(), deprecatedMsg)
			} else {
				c.PrintErrf("Command %q is deprecated, %s\n", c.Name(), deprecatedMsg)
			}
			return c.Help()
		},
	}

	cmd.AddCommand(CommandUpdate(cliParams, ioStreams, path))

	return cmd
}
