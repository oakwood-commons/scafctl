// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package secrets

import (
	"fmt"

	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/secrets"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/input"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/spf13/cobra"
)

// CommandDelete creates the 'secrets delete' command.
func CommandDelete(cliParams *settings.Run, _ *terminal.IOStreams, _ string) *cobra.Command {
	var (
		forceFlag      bool
		allFlag        bool
		ignoreNotFound bool
	)

	cmd := &cobra.Command{
		Use:          "delete <name>",
		Aliases:      []string{"rm", "remove"},
		Short:        "Delete a secret",
		Long:         "Delete a secret by name. Use --force to skip confirmation.\nUse --ignore-not-found to exit 0 when the secret does not exist.\nUse --all to allow deleting internal secrets (e.g. auth tokens).",
		Args:         cobra.ExactArgs(1),
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			w := writer.FromContext(ctx)
			if w == nil {
				return fmt.Errorf("writer not initialized in context")
			}
			name := args[0]
			binName := effectiveBinaryName(cliParams)
			isQuiet := cliParams != nil && cliParams.IsQuiet

			// Validate name
			prefix := secrets.InternalSecretPrefixFor(binName)
			if err := secrets.ValidateSecretNameFor(name, allFlag, prefix); err != nil {
				w.Errorf("%v", err)
				return exitcode.WithCode(err, exitcode.InvalidInput)
			}

			store, err := newStoreFromContext(ctx, cliParams)
			if err != nil {
				err := fmt.Errorf("failed to initialize secrets store: %w", err)
				w.Errorf("%v", err)
				return exitcode.WithCode(err, exitcode.ConfigError)
			}

			// Check if secret exists
			exists, err := store.Exists(ctx, name)
			if err != nil {
				err := fmt.Errorf("failed to check if secret exists: %w", err)
				w.Errorf("%v", err)
				return exitcode.WithCode(err, exitcode.GeneralError)
			}

			if !exists {
				if ignoreNotFound {
					if !isQuiet {
						w.PlainStderrf("Secret '%s' does not exist.", name)
					}
					return nil
				}
				err := fmt.Errorf("secret %q does not exist", name)
				w.Errorf("%v", err)
				return exitcode.WithCode(err, exitcode.FileNotFound)
			}

			// Warn about internal secret deletion
			if !isQuiet && (secrets.IsInternalSecretFor(name, prefix) || secrets.IsInternalSecret(name)) {
				w.Warningf("⚠️  WARNING: This is an internal secret managed by %s.", binName)
				w.Warning("   Deleting it may break authentication or other functionality.")
			}

			// Confirm deletion (skip in force mode, quiet handled by SkipCondition)
			in := input.FromContext(ctx)
			if in == nil {
				return fmt.Errorf("input not initialized in context")
			}
			skipConfirmation := forceFlag || isQuiet
			confirmed, err := in.Confirm(input.NewConfirmOptions().
				WithPrompt(fmt.Sprintf("Are you sure you want to delete secret '%s'?", name)).
				WithDefault(skipConfirmation).
				WithSkipCondition(skipConfirmation))
			if err != nil {
				err := fmt.Errorf("failed to read confirmation: %w", err)
				w.Errorf("%v", err)
				return exitcode.WithCode(err, exitcode.GeneralError)
			}
			if !confirmed {
				if !isQuiet {
					w.Info("Deletion cancelled")
				}
				return nil
			}

			// Delete the secret
			if err := store.Delete(ctx, name); err != nil {
				err := fmt.Errorf("failed to delete secret '%s': %w", name, err)
				w.Errorf("%v", err)
				return exitcode.WithCode(err, exitcode.GeneralError)
			}

			if !isQuiet {
				w.Successf("Deleted secret '%s'\n", name)
			}
			return nil
		},
	}

	cmd.Flags().BoolVar(&forceFlag, "force", false, "Skip confirmation prompt")
	cmd.Flags().BoolVar(&ignoreNotFound, "ignore-not-found", false, "Treat a missing secret as a no-op instead of returning an error")
	cmd.Flags().BoolVarP(&allFlag, "all", "a", false, "Include internal secrets (e.g. auth tokens)")

	return cmd
}
