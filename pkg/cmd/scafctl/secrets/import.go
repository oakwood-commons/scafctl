// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package secrets

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/oakwood-commons/kvx/pkg/tui"
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/secrets"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	skvx "github.com/oakwood-commons/scafctl/pkg/terminal/kvx"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/spf13/cobra"
)

const maxPasswordStdinBytes = 64 * 1024

type importRunOptions struct {
	inputFile     string
	dryRun        bool
	overwrite     bool
	passwordStdin bool
	ioStreams     *terminal.IOStreams
	readPassword  func(ctx context.Context) (string, error)
}

// CommandImport creates the 'secrets import' command.
func CommandImport(cliParams *settings.Run, ioStreams *terminal.IOStreams, _ string) *cobra.Command {
	var (
		fileFlag          string
		dryRunFlag        bool
		overwriteFlag     bool
		passwordStdinFlag bool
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
Use --password-stdin to read the decryption password from stdin in non-interactive pipelines.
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
				inputFile:     inputFile,
				dryRun:        dryRunFlag,
				overwrite:     overwriteFlag,
				passwordStdin: passwordStdinFlag,
				ioStreams:     ioStreams,
			})
		},
	}

	cmd.Flags().StringVarP(&fileFlag, "file", "f", "", "Import file path")
	cmd.Flags().BoolVar(&dryRunFlag, "dry-run", false, "Preview import without making changes")
	cmd.Flags().BoolVar(&overwriteFlag, "overwrite", false, "Overwrite existing secrets")
	cmd.Flags().BoolVar(&passwordStdinFlag, "password-stdin", false, "Read decryption password from stdin (for non-interactive use)")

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
		switch {
		case opts.readPassword != nil:
			password, err = opts.readPassword(ctx)
		case opts.passwordStdin:
			password, err = readPasswordFromStdin(opts.ioStreams)
			if err != nil {
				w.Errorf("%v", err)
				return exitcode.WithCode(err, exitcode.InvalidInput)
			}
		default:
			gate := skvx.PromptGateOptions{
				IOStreams: opts.ioStreams,
				CliParams: cliParams,
			}
			password, err = skvx.PromptSecret(
				ctx,
				"Enter decryption password",
				gate,
				tui.WithPromptValidate(func(s string) error {
					if s == "" {
						return fmt.Errorf("password cannot be empty")
					}
					return nil
				}),
			)
			if errors.Is(err, skvx.ErrCancelled) {
				w.Info("Import cancelled.")
				return exitcode.WithCode(err, exitcode.Interrupted)
			}
			if errors.Is(err, skvx.ErrNonInteractive) {
				err = fmt.Errorf("cannot read password: %w (pass --password-stdin for non-interactive use)", err)
			}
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

	now := time.Now().UTC().Truncate(time.Second)

	for _, secret := range importResult.Secrets {
		outcome, err := secrets.ImportSecretEntry(ctx, store, secret, opts.overwrite, now)
		if err != nil {
			w.Warningf("%v\n", err)
			failed++
			continue
		}
		switch outcome {
		case secrets.ImportOutcomeSkipped:
			w.Warningf("Skipping existing secret: %s (use --overwrite to replace)\n", secret.Name)
			skipped++
		case secrets.ImportOutcomeUpdated:
			updated++
		case secrets.ImportOutcomeCreated:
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

func readPasswordFromStdin(ioStreams *terminal.IOStreams) (string, error) {
	if ioStreams == nil || ioStreams.In == nil {
		return "", fmt.Errorf("stdin is not available for --password-stdin")
	}
	raw, err := io.ReadAll(io.LimitReader(ioStreams.In, maxPasswordStdinBytes+1))
	if err != nil {
		return "", fmt.Errorf("failed to read password from stdin: %w", err)
	}
	if len(raw) > maxPasswordStdinBytes {
		return "", fmt.Errorf("password from stdin exceeds maximum length of %d bytes", maxPasswordStdinBytes)
	}
	pw := strings.TrimSuffix(strings.TrimSuffix(string(raw), "\n"), "\r")
	if pw == "" {
		return "", fmt.Errorf("decryption password from stdin cannot be empty")
	}
	return pw, nil
}
