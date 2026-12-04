// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package secrets

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"strings"
	"time"

	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/secrets"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/input"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/spf13/cobra"
)

type importRunOptions struct {
	inputFile    string
	dryRun       bool
	overwrite    bool
	readPassword func(ctx context.Context) (string, error)
}

// CommandImport creates the 'secrets import' command.
func CommandImport(cliParams *settings.Run, _ *terminal.IOStreams, _ string) *cobra.Command {
	var (
		fileFlag      string
		dryRunFlag    bool
		overwriteFlag bool
	)

	binName := effectiveBinaryName(cliParams)

	cmd := &cobra.Command{
		Use:   "import [file]",
		Short: "Import secrets from a file",
		Long: strings.ReplaceAll(`Import secrets from a file created by 'secrets export'.

Supports both plaintext (YAML/JSON) and encrypted formats.
Format is auto-detected from file content.

Internal secrets (scafctl.*) in the import file are automatically skipped.
Any exported metadata (description, tags, createdAt, updatedAt) is restored when supported by the store.

Pass the file path either positionally or via -f/--file.
Use --dry-run to preview what would be imported without making changes.
Use --overwrite to replace existing secrets.`, settings.CliBinaryName, binName),
		Args:         cobra.MaximumNArgs(1),
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			w := writer.FromContext(ctx)
			if w == nil {
				return fmt.Errorf("writer not initialized in context")
			}

			if len(args) == 1 && fileFlag != "" {
				err := fmt.Errorf("cannot specify both positional file argument and -f/--file flag")
				w.Errorf("%v", err)
				return exitcode.WithCode(err, exitcode.InvalidInput)
			}

			inputFile := fileFlag
			if len(args) == 1 {
				inputFile = args[0]
			}
			if inputFile == "" {
				err := fmt.Errorf("import file is required (pass <file> or -f/--file)")
				w.Errorf("%v", err)
				return exitcode.WithCode(err, exitcode.InvalidInput)
			}

			return runImport(ctx, cliParams, importRunOptions{
				inputFile: inputFile,
				dryRun:    dryRunFlag,
				overwrite: overwriteFlag,
			})
		},
	}

	cmd.Flags().StringVarP(&fileFlag, "file", "f", "", "Import file path")
	cmd.Flags().BoolVar(&dryRunFlag, "dry-run", false, "Preview import without making changes")
	cmd.Flags().BoolVar(&overwriteFlag, "overwrite", false, "Overwrite existing secrets")

	return cmd
}

func runImport(ctx context.Context, cliParams *settings.Run, opts importRunOptions) error {
	w := writer.FromContext(ctx)
	if w == nil {
		return fmt.Errorf("writer not initialized in context")
	}

	store, err := newStoreFromContext(ctx, cliParams)
	if err != nil {
		err := fmt.Errorf("failed to initialize secrets store: %w", err)
		w.Errorf("%v", err)
		return exitcode.WithCode(err, exitcode.ConfigError)
	}

	// Read file
	fileData, err := os.ReadFile(opts.inputFile)
	if err != nil {
		err := fmt.Errorf("failed to read file '%s': %w", opts.inputFile, err)
		w.Errorf("%v", err)
		return exitcode.WithCode(err, exitcode.FileNotFound)
	}

	// Read password for encrypted files if needed
	var password string
	if secrets.IsEncrypted(fileData) {
		if opts.readPassword != nil {
			password, err = opts.readPassword(ctx)
		} else {
			in := input.FromContext(ctx)
			if in == nil {
				return fmt.Errorf("input not initialized in context")
			}
			password, err = in.ReadPassword(input.NewPasswordOptions().
				WithPrompt("Enter decryption password: ").
				WithConfirmation(false).
				WithMinLength(1))
		}
		if err != nil {
			err := fmt.Errorf("failed to read password: %w", err)
			w.Errorf("%v", err)
			return exitcode.WithCode(err, exitcode.GeneralError)
		}
	}

	// Parse and validate import data
	binName := effectiveBinaryName(cliParams)
	importResult, err := secrets.Import(fileData, secrets.ImportOptions{
		Password:       password,
		InternalPrefix: secrets.InternalSecretPrefixFor(binName),
	})
	if err != nil {
		w.Errorf("%v", err)
		return exitcode.WithCode(err, exitcode.InvalidInput)
	}

	if importResult.VersionMismatch {
		w.Warningf("Warning: Import file version '%s' does not match expected version\n",
			importResult.Version)
	}

	if len(importResult.Secrets) == 0 {
		w.Warning("No user secrets found in import file")
		return nil
	}

	// Dry run - just preview
	if opts.dryRun {
		w.Info("Dry run - would import:")
		for _, secret := range importResult.Secrets {
			w.Sublinef("- %s (%d bytes)", secret.Name, len(secret.Value))
		}
		if importResult.SkippedInternal > 0 {
			w.Warningf("Skipped %d internal secret(s)", importResult.SkippedInternal)
		}
		return nil
	}

	// Import secrets
	imported := 0
	updated := 0
	skipped := 0
	failed := 0

	ms, hasMetadataStore := store.(secrets.MetadataStore)
	now := time.Now().UTC().Truncate(time.Second)

	for _, secret := range importResult.Secrets {
		exists, err := store.Exists(ctx, secret.Name)
		if err != nil {
			w.Warningf("Failed to check if '%s' exists: %v\n", secret.Name, err)
			failed++
			continue
		}

		if exists && !opts.overwrite {
			w.Warningf("Skipping existing secret: %s (use --overwrite to replace)\n", secret.Name)
			skipped++
			continue
		}

		var meta secrets.SecretMetadata
		if hasMetadataStore {
			var priorCreatedAt time.Time
			if exists {
				if existingMeta, metaErr := ms.GetMetadata(ctx, secret.Name); metaErr == nil {
					priorCreatedAt = existingMeta.CreatedAt
				} else if !errors.Is(metaErr, secrets.ErrNotFound) {
					w.Warningf("Failed to read metadata for '%s': %v\n", secret.Name, metaErr)
					failed++
					continue
				}
			}

			meta = secrets.SecretMetadata{
				Description: secret.Description,
				CreatedAt:   priorCreatedAt,
				UpdatedAt:   now,
			}
			if len(secret.Tags) > 0 {
				meta.Tags = maps.Clone(secret.Tags)
			}
			if secret.CreatedAt != nil && !secret.CreatedAt.IsZero() {
				meta.CreatedAt = secret.CreatedAt.UTC()
			} else if meta.CreatedAt.IsZero() {
				meta.CreatedAt = now
			}
			if secret.UpdatedAt != nil && !secret.UpdatedAt.IsZero() {
				meta.UpdatedAt = secret.UpdatedAt.UTC()
			}
			if err := secrets.ValidateMetadata(meta); err != nil {
				w.Warningf("Invalid metadata for '%s': %v\n", secret.Name, err)
				failed++
				continue
			}
		}

		if err := store.Set(ctx, secret.Name, []byte(secret.Value)); err != nil {
			w.Warningf("Failed to import '%s': %v\n", secret.Name, err)
			failed++
			continue
		}

		if hasMetadataStore {
			if err := ms.SetMetadata(ctx, secret.Name, meta); err != nil {
				if !exists {
					_ = store.Delete(context.WithoutCancel(ctx), secret.Name)
				}
				w.Warningf("Failed to store metadata for '%s': %v\n", secret.Name, err)
				failed++
				continue
			}
		}

		if exists {
			updated++
		} else {
			imported++
		}
	}

	// Summary
	if cliParams == nil || !cliParams.IsQuiet {
		if failed > 0 {
			w.Warning("Import finished with errors:")
		} else {
			w.Success("Import complete:")
		}
		if imported > 0 {
			w.Sublinef("- Created: %d", imported)
		}
		if updated > 0 {
			w.Sublinef("- Updated: %d", updated)
		}
		if failed > 0 {
			w.Warningf("Failed: %d", failed)
		}
		if skipped > 0 {
			w.Warningf("Skipped: %d", skipped)
		}
		if importResult.SkippedInternal > 0 {
			w.Warningf("Skipped internal: %d", importResult.SkippedInternal)
		}
	}

	if failed > 0 {
		err := fmt.Errorf("failed to import %d secret(s)", failed)
		w.Errorf("%v", err)
		return exitcode.WithCode(err, exitcode.GeneralError)
	}

	return nil
}
