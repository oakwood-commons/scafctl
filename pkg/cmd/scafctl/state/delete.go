// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package state

import (
	"fmt"
	"os"
	"strings"

	"github.com/MakeNowJust/heredoc/v2"
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/state"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/spf13/cobra"
)

// CommandDelete creates the 'state delete' command.
func CommandDelete(cliParams *settings.Run, _ *terminal.IOStreams, _ string) *cobra.Command {
	binName := settings.CliBinaryName
	if cliParams != nil && cliParams.BinaryName != "" {
		binName = cliParams.BinaryName
	}

	var (
		path  string
		key   string
		force bool
	)

	cmd := &cobra.Command{
		Use:   "delete <key>",
		Short: "Delete a state key",
		Long: strings.ReplaceAll(heredoc.Doc(`
			Remove a specific key from a state file (parameters or persisted resolvers).

			Examples:
			  # Delete a key positionally
			  scafctl state delete region -f state.json

			  # Force-delete an immutable key
			  scafctl state delete --force project_id -f state.json
		`), settings.CliBinaryName, binName),
		Args:         cobra.MaximumNArgs(1),
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			w := writer.FromContext(ctx)
			if w == nil {
				return fmt.Errorf("writer not initialized in context")
			}

			resolvedKey, argErr := resolveSingleKeyArg(args, key, cmd.Flags().Changed("key"))
			if argErr != nil {
				w.Errorf("%v", argErr)
				return exitcode.WithCode(argErr, exitcode.InvalidInput)
			}

			cwd, err := os.Getwd()
			if err != nil {
				err := fmt.Errorf("cannot determine working directory: %w", err)
				w.Errorf("%v", err)
				return exitcode.WithCode(err, exitcode.GeneralError)
			}

			// Verify the file actually exists (LoadFromFile returns empty for non-existent).
			resolved, resolveErr := state.ResolveStatePath(path, cwd)
			if resolveErr != nil {
				w.Errorf("%v", resolveErr)
				return exitcode.WithCode(resolveErr, exitcode.InvalidInput)
			}
			if _, statErr := os.Stat(resolved); os.IsNotExist(statErr) {
				err := fmt.Errorf("state file not found: %s", resolved)
				w.Errorf("%v", err)
				return exitcode.WithCode(err, exitcode.FileNotFound)
			}

			sd, err := state.LoadFromFile(path, cwd)
			if err != nil {
				err := fmt.Errorf("failed to load state: %w", err)
				w.Errorf("%v", err)
				return exitcode.WithCode(err, exitcode.GeneralError)
			}

			// Check where the key exists
			_, inParams := sd.Parameters[resolvedKey]
			resEntry, inResolvers := sd.Resolvers[resolvedKey]
			isImmutable := inResolvers && resEntry.Immutable

			if !inParams && !inResolvers {
				err := fmt.Errorf("key %q not found in state", resolvedKey)
				w.Errorf("%v", err)
				return exitcode.WithCode(err, exitcode.InvalidInput)
			}

			// If the key is immutable, require --force
			if isImmutable && !force {
				err := fmt.Errorf("key %q is immutable; deleting it will cause the next run to generate a new value. Use --force to confirm", resolvedKey)
				w.Errorf("%v", err)
				return exitcode.WithCode(err, exitcode.InvalidInput)
			}

			// Delete from both maps in one pass
			if inParams {
				delete(sd.Parameters, resolvedKey)
			}
			if inResolvers {
				delete(sd.Resolvers, resolvedKey)
			}

			if err := state.SaveToFile(path, cwd, sd); err != nil {
				err := fmt.Errorf("failed to save state: %w", err)
				w.Errorf("%v", err)
				return exitcode.WithCode(err, exitcode.GeneralError)
			}

			switch {
			case inParams && isImmutable:
				w.Successf("Deleted parameter and immutable key %q\n", resolvedKey)
			case inParams && inResolvers:
				w.Successf("Deleted parameter and persisted key %q\n", resolvedKey)
			case isImmutable:
				w.Successf("Deleted immutable key %q\n", resolvedKey)
			case inResolvers:
				w.Successf("Deleted persisted key %q\n", resolvedKey)
			default:
				w.Successf("Deleted parameter %q\n", resolvedKey)
			}
			return nil
		},
	}

	addStatePathFlags(cmd, &path)
	cmd.Flags().StringVar(&key, "key", "", "Key to delete (optional; may also be passed positionally)")
	cmd.Flags().BoolVar(&force, "force", false, "Force deletion of immutable keys")

	return cmd
}

func resolveSingleKeyArg(args []string, flagKey string, keyChanged bool) (string, error) {
	var resolved string
	switch {
	case len(args) == 1:
		if keyChanged && args[0] != flagKey {
			return "", fmt.Errorf("conflicting keys: positional argument %q does not match --key %q", args[0], flagKey)
		}
		resolved = args[0]
	case keyChanged:
		resolved = flagKey
	default:
		return "", fmt.Errorf("key is required: pass <key> positionally or use --key")
	}
	if resolved == "" {
		return "", fmt.Errorf("key must not be empty")
	}
	return resolved, nil
}
