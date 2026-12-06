// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package state

import (
	"fmt"
	"strings"

	"github.com/MakeNowJust/heredoc/v2"
	"github.com/oakwood-commons/scafctl/pkg/cmd/flags"
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/kvx"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/spf13/cobra"
)

// getOptions holds the options for the get command.
type getOptions struct {
	flags.KvxOutputFlags
	Path string
	Key  string
}

// CommandGet creates the 'state get' command.
func CommandGet(cliParams *settings.Run, ioStreams *terminal.IOStreams, _ string) *cobra.Command {
	binName := settings.CliBinaryName
	if cliParams != nil && cliParams.BinaryName != "" {
		binName = cliParams.BinaryName
	}

	opts := &getOptions{
		KvxOutputFlags: flags.KvxOutputFlags{AppName: binName},
	}

	cmd := &cobra.Command{
		Use:   "get [key]",
		Short: "Get a state value or view the full state file",
		Long: strings.ReplaceAll(heredoc.Doc(`
			Retrieve and display a state key from parameters or persisted resolvers,
			or display the full state document when invoked with no key.

			Examples:
			  # Show the full state document
			  scafctl state get -f state.json

			  # Retrieve a single key positionally
			  scafctl state get region -f state.json

			  # Retrieve a single key as JSON
			  scafctl state get region -f state.json -o json
		`), settings.CliBinaryName, binName),
		Args:         cobra.MaximumNArgs(1),
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			w := writer.FromContext(ctx)
			if w == nil {
				return fmt.Errorf("writer not initialized in context")
			}

			keyFlagChanged := cmd.Flags().Changed("key")
			if len(args) == 1 && keyFlagChanged && args[0] != opts.Key {
				err := fmt.Errorf("conflicting keys: positional argument %q does not match --key %q", args[0], opts.Key)
				w.Errorf("%v", err)
				return exitcode.WithCode(err, exitcode.InvalidInput)
			}

			hasKey := len(args) == 1 || keyFlagChanged
			key := opts.Key
			if len(args) == 1 {
				key = args[0]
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

			if !hasKey {
				if !wantsCardView(&opts.KvxOutputFlags, kvxOpts.Format) {
					normalized, normErr := kvx.StructToMap(sd)
					if normErr != nil {
						normErr = fmt.Errorf("failed to prepare state for output: %w", normErr)
						w.Errorf("%v", normErr)
						return exitcode.WithCode(normErr, exitcode.GeneralError)
					}
					return kvxOpts.Write(normalized)
				}
				return writeFullView(w, kvxOpts, sd, cliParams != nil && cliParams.IsQuiet)
			}

			directAutoValue := kvx.IsAutoFormat(kvxOpts.Format) &&
				!opts.Interactive &&
				opts.Expression == "" &&
				opts.Where == ""

			// Check parameters first, then persisted resolvers
			if val, ok := sd.Parameters[key]; ok {
				if directAutoValue {
					return kvxOpts.Write(val)
				}
				data := []map[string]any{{
					"key":     key,
					"value":   val,
					"section": "parameters",
				}}
				return kvxOpts.Write(data)
			}

			if entry, ok := sd.Resolvers[key]; ok {
				if directAutoValue {
					return kvxOpts.Write(entry.Value)
				}
				createdAt := ""
				if !entry.CreatedAt.IsZero() {
					createdAt = entry.CreatedAt.Format("2006-01-02T15:04:05Z")
				}
				section := "persisted"
				if entry.Immutable {
					section = "immutable"
				}
				data := []map[string]any{{
					"key":       key,
					"value":     entry.Value,
					"type":      entry.Type,
					"section":   section,
					"immutable": entry.Immutable,
					"createdAt": createdAt,
				}}
				return kvxOpts.Write(data)
			}

			err = fmt.Errorf("key %q not found in state", key)
			w.Errorf("%v", err)
			return exitcode.WithCode(err, exitcode.InvalidInput)
		},
	}

	flags.AddKvxOutputFlagsToStruct(cmd, &opts.KvxOutputFlags)
	addStatePathFlags(cmd, &opts.Path)
	cmd.Flags().StringVar(&opts.Key, "key", "", "Key to retrieve (optional; may also be passed positionally)")

	return cmd
}
