// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package secrets

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/secrets"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/spf13/cobra"
)

// isNonInteractiveOSFile reports whether f is a readable non-TTY file or pipe.
func isNonInteractiveOSFile(f *os.File) bool {
	stat, err := f.Stat()
	if err != nil {
		return false
	}
	return (stat.Mode() & os.ModeCharDevice) == 0
}

// readPipedSecretInput reads secret bytes from in when in is not nil and not an
// interactive character device. Empty input (0 bytes, such as an EOF pipe in a
// non-interactive subprocess) reports ok=false so missing-value and metadata-only
// invocations behave consistently; pass --value "" to store an empty secret.
func readPipedSecretInput(in io.Reader) ([]byte, bool, error) {
	if in == nil {
		return nil, false, nil
	}
	if f, ok := in.(*os.File); ok {
		if !isNonInteractiveOSFile(f) {
			return nil, false, nil
		}
	}

	data, err := io.ReadAll(bufio.NewReader(in))
	if err != nil {
		return nil, false, err
	}
	if len(data) == 0 {
		return nil, false, nil
	}
	return data, true, nil
}

type setRunOptions struct {
	args               []string
	valueFlag          string
	valueChanged       bool
	fileFlag           string
	overwrite          bool
	description        string
	descriptionChanged bool
	tags               []string
	clearTags          bool
}

// CommandSet creates the 'secrets set' command.
func CommandSet(cliParams *settings.Run, ioStreams *terminal.IOStreams, _ string) *cobra.Command {
	var (
		valueFlag       string
		fileFlag        string
		overwriteFlag   bool
		descriptionFlag string
		tagFlags        []string
		clearTagsFlag   bool
	)

	binaryName := effectiveBinaryName(cliParams)

	cmd := &cobra.Command{
		Use:   "set <name> [value]",
		Short: "Set a secret value or update its metadata",
		Long: strings.ReplaceAll(`Store a secret value and optional plaintext metadata. The value can be provided via:
  - Argument: scafctl secrets set name value
  - Flag:     scafctl secrets set name --value value
  - File:     scafctl secrets set name -f /path/to/file
  - Stdin:    echo value | scafctl secrets set name

If the secret already exists, use --overwrite to replace its value (preserving existing
createdAt, description, and tags unless --description, --tag, or --clear-tags are passed).
To update only metadata on an existing secret without re-providing its value, omit the value:
  scafctl secrets set name --description "Production API token" --tag env=prod

NOTE: --description and --tag values are stored in plaintext in metadata.json (mode 0600)
so secrets can be listed without decrypting values. Never put secret values in metadata.`, settings.CliBinaryName, binaryName),
		Args:         cobra.RangeArgs(1, 2),
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runSet(cmd.Context(), cliParams, ioStreams, setRunOptions{
				args:               args,
				valueFlag:          valueFlag,
				valueChanged:       cmd.Flags().Changed("value"),
				fileFlag:           fileFlag,
				overwrite:          overwriteFlag,
				description:        descriptionFlag,
				descriptionChanged: cmd.Flags().Changed("description"),
				tags:               tagFlags,
				clearTags:          clearTagsFlag,
			})
		},
	}

	cmd.Flags().StringVar(&valueFlag, "value", "", "Secret value")
	cmd.Flags().StringVarP(&fileFlag, "file", "f", "", "Read value from file")
	cmd.Flags().BoolVar(&overwriteFlag, "overwrite", false, "Overwrite existing secret value")
	cmd.Flags().StringVarP(&descriptionFlag, "description", "d", "", "Plaintext description for the secret (use \"\" to clear; never store secrets here)")
	cmd.Flags().StringArrayVarP(&tagFlags, "tag", "t", nil, "Plaintext metadata tag in key=value format (repeatable; never store secrets here)")
	cmd.Flags().BoolVar(&clearTagsFlag, "clear-tags", false, "Clear existing metadata tags")

	return cmd
}

func runSet(ctx context.Context, cliParams *settings.Run, ioStreams *terminal.IOStreams, opts setRunOptions) error {
	w := writer.FromContext(ctx)
	if w == nil {
		return fmt.Errorf("writer not initialized in context")
	}
	name := opts.args[0]

	// Validate name against both the embedder internal prefix and default internal prefix.
	prefix := secrets.InternalSecretPrefixFor(effectiveBinaryName(cliParams))
	if err := secrets.ValidateUserSecretNameFor(name, prefix); err != nil {
		w.Errorf("%v", err)
		return exitcode.WithCode(err, exitcode.InvalidInput)
	}

	parsedTags, err := secrets.ParseTags(opts.tags)
	if err != nil {
		w.Errorf("%v", err)
		return exitcode.WithCode(err, exitcode.InvalidInput)
	}
	metaUpdate := secrets.MetadataUpdate{
		Tags:      parsedTags,
		ClearTags: opts.clearTags,
	}
	if opts.descriptionChanged {
		desc := opts.description
		metaUpdate.Description = &desc
	}
	if _, err := secrets.ApplyMetadataUpdate(secrets.SecretMetadata{}, false, metaUpdate, time.Now()); err != nil {
		w.Errorf("%v", err)
		return exitcode.WithCode(err, exitcode.InvalidInput)
	}

	// Determine value source.
	var value []byte
	sourceCount := 0

	if len(opts.args) == 2 {
		value = []byte(opts.args[1])
		sourceCount++
	}
	if opts.valueChanged {
		value = []byte(opts.valueFlag)
		sourceCount++
	}
	if opts.fileFlag != "" {
		fileData, readErr := os.ReadFile(opts.fileFlag)
		if readErr != nil {
			err := fmt.Errorf("failed to read file '%s': %w", opts.fileFlag, readErr)
			w.Errorf("%v", err)
			return exitcode.WithCode(err, exitcode.FileNotFound)
		}
		value = fileData
		sourceCount++
	}
	if sourceCount == 0 && ioStreams != nil {
		stdinData, ok, stdinErr := readPipedSecretInput(ioStreams.In)
		if stdinErr != nil {
			err := fmt.Errorf("failed to read from stdin: %w", stdinErr)
			w.Errorf("%v", err)
			return exitcode.WithCode(err, exitcode.GeneralError)
		}
		if ok {
			value = stdinData
			sourceCount++
		}
	}

	if sourceCount > 1 {
		err := fmt.Errorf("multiple value sources provided. Use only one of: argument, --value, --file, or stdin")
		w.Errorf("%v", err)
		return exitcode.WithCode(err, exitcode.InvalidInput)
	}

	store, err := newStoreFromContext(ctx, cliParams)
	if err != nil {
		err := fmt.Errorf("failed to initialize secrets store: %w", err)
		w.Errorf("%v", err)
		return exitcode.WithCode(err, exitcode.ConfigError)
	}

	exists, err := store.Exists(ctx, name)
	if err != nil {
		err := fmt.Errorf("failed to check if secret exists: %w", err)
		w.Errorf("%v", err)
		return exitcode.WithCode(err, exitcode.GeneralError)
	}

	ms, hasMetadataStore := store.(secrets.MetadataStore)

	// Metadata-only update on an existing secret (no value source provided).
	if sourceCount == 0 && exists && metaUpdate.HasChanges() {
		if !hasMetadataStore {
			err := fmt.Errorf("configured secret store does not support metadata")
			w.Errorf("%v", err)
			return exitcode.WithCode(err, exitcode.ConfigError)
		}
		updatedMeta, prepErr := prepareSecretMetadata(ctx, ms, name, true, metaUpdate)
		if prepErr != nil {
			w.Errorf("%v", prepErr)
			if errors.Is(prepErr, secrets.ErrInvalidMetadata) {
				return exitcode.WithCode(prepErr, exitcode.InvalidInput)
			}
			return exitcode.WithCode(prepErr, exitcode.GeneralError)
		}
		if err := ms.SetMetadata(ctx, name, updatedMeta); err != nil {
			err := fmt.Errorf("failed to update metadata for secret '%s': %w", name, err)
			w.Errorf("%v", err)
			return exitcode.WithCode(err, exitcode.GeneralError)
		}
		if cliParams == nil || !cliParams.IsQuiet {
			w.Successf("Updated metadata for secret '%s'\n", name)
		}
		return nil
	}

	if exists && !opts.overwrite {
		err := fmt.Errorf("secret '%s' already exists. Use --overwrite to replace it", name)
		w.Errorf("%v", err)
		return exitcode.WithCode(err, exitcode.InvalidInput)
	}

	if sourceCount == 0 {
		var err error
		if metaUpdate.HasChanges() {
			err = fmt.Errorf("secret '%s' does not exist; provide a value to create it (use argument, --value, --file, or pipe to stdin)", name)
		} else {
			err = fmt.Errorf("no value provided. Use argument, --value, --file, or pipe to stdin")
		}
		w.Errorf("%v", err)
		return exitcode.WithCode(err, exitcode.InvalidInput)
	}

	if metaUpdate.HasChanges() && !hasMetadataStore {
		err := fmt.Errorf("configured secret store does not support metadata")
		w.Errorf("%v", err)
		return exitcode.WithCode(err, exitcode.ConfigError)
	}

	var nextMeta secrets.SecretMetadata
	if hasMetadataStore {
		nextMeta, err = prepareSecretMetadata(ctx, ms, name, exists, metaUpdate)
		if err != nil {
			w.Errorf("%v", err)
			if errors.Is(err, secrets.ErrInvalidMetadata) {
				return exitcode.WithCode(err, exitcode.InvalidInput)
			}
			return exitcode.WithCode(err, exitcode.GeneralError)
		}
	}

	if err := store.Set(ctx, name, value); err != nil {
		err := fmt.Errorf("failed to set secret '%s': %w", name, err)
		w.Errorf("%v", err)
		return exitcode.WithCode(err, exitcode.GeneralError)
	}

	if hasMetadataStore {
		if err := ms.SetMetadata(ctx, name, nextMeta); err != nil {
			if !exists {
				_ = store.Delete(context.WithoutCancel(ctx), name)
			}
			err := fmt.Errorf("failed to store metadata for secret '%s': %w", name, err)
			w.Errorf("%v", err)
			return exitcode.WithCode(err, exitcode.GeneralError)
		}
	}

	if cliParams == nil || !cliParams.IsQuiet {
		if exists {
			w.Successf("Updated secret '%s' (%d bytes)\n", name, len(value))
		} else {
			w.Successf("Created secret '%s' (%d bytes)\n", name, len(value))
		}
	}

	return nil
}

func prepareSecretMetadata(ctx context.Context, ms secrets.MetadataStore, name string, secretExists bool, update secrets.MetadataUpdate) (secrets.SecretMetadata, error) {
	var existing secrets.SecretMetadata
	hasExisting := false
	if secretExists {
		meta, err := ms.GetMetadata(ctx, name)
		switch {
		case err == nil:
			existing = meta
			hasExisting = true
		case errors.Is(err, secrets.ErrNotFound):
			// Pre-existing secret without a sidecar metadata entry yet.
		default:
			return secrets.SecretMetadata{}, fmt.Errorf("failed to read metadata for secret '%s': %w", name, err)
		}
	}
	return secrets.ApplyMetadataUpdate(existing, hasExisting, update, time.Now())
}
