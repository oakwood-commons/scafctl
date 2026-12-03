// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package state

import (
	"fmt"
	"os"
	"sort"
	"strings"

	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/fingerprint"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/state"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/input"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/spf13/cobra"
)

// clearOptions holds the options for the clear command.
type clearOptions struct {
	Path             string
	Action           string
	FingerprintsOnly bool
	Yes              bool
	Force            bool
	CliParams        *settings.Run
	IOStreams        *terminal.IOStreams
}

// CommandClear creates the 'state clear' command.
func CommandClear(cliParams *settings.Run, ioStreams *terminal.IOStreams, _ string) *cobra.Command {
	opts := &clearOptions{
		CliParams: cliParams,
		IOStreams: ioStreams,
	}

	cmd := &cobra.Command{
		Use:   "clear",
		Short: "Clear state values",
		Long:  "Remove stored parameters, persisted resolvers, and fingerprints from a state file, preserving metadata.\nPrompts for confirmation unless --yes (-y) is passed. Immutable state entries require --force.",
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runClear(cmd, opts)
		},
	}

	addStatePathFlags(cmd, &opts.Path)
	cmd.Flags().StringVar(&opts.Action, "action", "", "Clear fingerprints for a specific action only")
	cmd.Flags().BoolVar(&opts.FingerprintsOnly, "fingerprints-only", false, "Clear only fingerprint entries, keep parameters and persisted resolvers")
	cmd.Flags().BoolVarP(&opts.Yes, "yes", "y", false, "Skip confirmation prompt")
	cmd.Flags().BoolVar(&opts.Force, "force", false, "Force clearing immutable state entries")
	cmd.MarkFlagsMutuallyExclusive("action", "fingerprints-only")

	return cmd
}

func runClear(cmd *cobra.Command, opts *clearOptions) error {
	ctx := cmd.Context()
	w := writer.FromContext(ctx)
	if w == nil {
		return fmt.Errorf("writer not initialized in context")
	}

	// Resolve and verify the file exists.
	cwd, err := os.Getwd()
	if err != nil {
		err := fmt.Errorf("cannot determine working directory: %w", err)
		w.Errorf("%v", err)
		return exitcode.WithCode(err, exitcode.GeneralError)
	}

	resolved, resolveErr := state.ResolveStatePath(opts.Path, cwd)
	if resolveErr != nil {
		w.Errorf("%v", resolveErr)
		return exitcode.WithCode(resolveErr, exitcode.InvalidInput)
	}
	if _, statErr := os.Stat(resolved); os.IsNotExist(statErr) {
		err := fmt.Errorf("state file not found: %s", resolved)
		w.Errorf("%v", err)
		return exitcode.WithCode(err, exitcode.FileNotFound)
	}

	sd, err := state.LoadFromFile(opts.Path, cwd)
	if err != nil {
		err := fmt.Errorf("failed to load state: %w", err)
		w.Errorf("%v", err)
		return exitcode.WithCode(err, exitcode.GeneralError)
	}

	if opts.Action == "" && !opts.FingerprintsOnly {
		var immutableKeys []string
		for k, entry := range sd.Resolvers {
			if entry != nil && entry.Immutable {
				immutableKeys = append(immutableKeys, k)
			}
		}
		sort.Strings(immutableKeys)
		if len(immutableKeys) > 0 && !opts.Force {
			err := fmt.Errorf(
				"state contains immutable key(s) (%s); clearing them will cause the next run to generate new values. Use --force to confirm",
				strings.Join(immutableKeys, ", "),
			)
			w.Errorf("%v", err)
			return exitcode.WithCode(err, exitcode.InvalidInput)
		}

		if !opts.Yes && (len(sd.Parameters) > 0 || len(sd.Resolvers) > 0) {
			in := input.FromContext(ctx)
			if in == nil && opts.IOStreams != nil && opts.IOStreams.In != nil {
				in = input.New(opts.IOStreams, opts.CliParams).WithContext(ctx)
			}
			if in != nil {
				confirmed, confirmErr := in.Confirm(input.NewConfirmOptions().
					WithPrompt(fmt.Sprintf("Clear all stored state entries from %s?", resolved)).
					WithDefault(false))
				if confirmErr != nil {
					err := fmt.Errorf("failed to read confirmation: %w", confirmErr)
					w.Errorf("%v", err)
					return exitcode.WithCode(err, exitcode.GeneralError)
				}
				if !confirmed {
					w.Info("State clear cancelled")
					return nil
				}
			}
		}
	}

	count := clearEntries(sd, opts)

	if err := state.SaveToFile(opts.Path, cwd, sd); err != nil {
		err := fmt.Errorf("failed to save state: %w", err)
		w.Errorf("%v", err)
		return exitcode.WithCode(err, exitcode.GeneralError)
	}

	w.Successf("Cleared %d entries\n", count)
	return nil
}

// clearEntries removes entries from state data based on the clear options.
// Returns the number of entries removed.
func clearEntries(sd *state.Data, opts *clearOptions) int {
	// --action: clear fingerprints for a specific action only
	if opts.Action != "" {
		return fingerprint.ClearAction(sd, opts.Action)
	}

	// --fingerprints-only: clear all fingerprints, keep parameters and persisted resolvers
	if opts.FingerprintsOnly {
		count := len(sd.Fingerprints)
		sd.Fingerprints = make(map[string]*state.FingerprintEntry)
		return count
	}

	// Default: clear everything
	count := len(sd.Parameters) + len(sd.Resolvers) + len(sd.Fingerprints)
	sd.Parameters = make(map[string]any)
	sd.Resolvers = make(map[string]*state.PersistedEntry)
	sd.Fingerprints = make(map[string]*state.FingerprintEntry)
	return count
}
