// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package state

import (
	"fmt"

	"github.com/oakwood-commons/scafctl/pkg/cmd/flags"
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/kvx"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/spf13/cobra"
)

// showOptions holds the options for the show command.
type showOptions struct {
	flags.KvxOutputFlags
	Path string
}

// CommandShow creates the 'state show' command. It displays the full contents
// of a state file -- schema version, metadata, command, parameters, resolvers,
// and fingerprints -- rendered as a single multi-section x-kvx-detail card in
// auto mode. Use 'state list' to see just the persisted resolver values.
func CommandShow(cliParams *settings.Run, ioStreams *terminal.IOStreams, _ string) *cobra.Command {
	opts := &showOptions{
		KvxOutputFlags: flags.KvxOutputFlags{AppName: cliParams.BinaryName},
	}

	cmd := &cobra.Command{
		Use:     "show",
		Aliases: []string{"view"},
		Short:   "Show the full contents of a state file",
		Long: "Show the full contents of a state file as a multi-section overview " +
			"(metadata, command, parameters, resolvers, fingerprints). Use 'state list' " +
			"to see just the persisted resolver values.",
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx := cmd.Context()
			w := writer.FromContext(ctx)
			if w == nil {
				return fmt.Errorf("writer not initialized in context")
			}

			sd, err := loadStateForDisplay(w, opts.Path)
			if err != nil {
				return err
			}

			noColor := cliParams != nil && cliParams.NoColor
			kvxOpts := flags.ToKvxOutputOptions(&opts.KvxOutputFlags,
				kvx.WithIOStreams(ioStreams),
				kvx.WithOutputContext(ctx),
				kvx.WithOutputNoColor(noColor),
			)

			// Non-auto formats (-o json, -o yaml, -o table, -o list, -o tree,
			// -o quiet), interactive mode (-i), and CEL filters (-e/-w) operate
			// on the complete normalized state document in a single write.
			if !wantsCardView(&opts.KvxOutputFlags, kvxOpts.Format) {
				normalized, err := kvx.StructToMap(sd)
				if err != nil {
					err = fmt.Errorf("failed to prepare state for output: %w", err)
					w.Errorf("%v", err)
					return exitcode.WithCode(err, exitcode.GeneralError)
				}
				return kvxOpts.Write(normalized)
			}

			// Default auto mode renders a single cohesive x-kvx-detail card
			// with empty sections and blank fields omitted.
			return writeFullView(w, kvxOpts, sd, cliParams != nil && cliParams.IsQuiet)
		},
	}

	flags.AddKvxOutputFlagsToStruct(cmd, &opts.KvxOutputFlags)
	addStatePathFlags(cmd, &opts.Path)

	return cmd
}
