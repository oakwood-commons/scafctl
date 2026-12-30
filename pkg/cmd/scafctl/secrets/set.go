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
	"slices"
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
	nameFlag           string
	valueFlag          string
	valueChanged       bool
	fileFlag           string
	overwrite          bool
	description        string
	descriptionChanged bool
	tags               []string
	clearTags          bool
	interactive        bool
}

// CommandSet creates the 'secrets set' command.
func CommandSet(cliParams *settings.Run, ioStreams *terminal.IOStreams, _ string) *cobra.Command {
	var (
		nameFlag        string
		valueFlag       string
		fileFlag        string
		overwriteFlag   bool
		descriptionFlag string
		tagFlags        []string
		clearTagsFlag   bool
		interactiveFlag bool
	)

	binaryName := effectiveBinaryName(cliParams)

	cmd := &cobra.Command{
		Use:   "set [name] [value]",
		Short: "Set a secret value or update its metadata",
		Long: strings.ReplaceAll(`Store a secret value and optional plaintext metadata. The value can be provided via:
  - Prompt:   scafctl secrets set name (interactive TTY masked prompt)
  - Form:     scafctl secrets set [name] -i (interactive schema form)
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
		Args:         cobra.RangeArgs(0, 2),
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runSet(cmd.Context(), cliParams, ioStreams, setRunOptions{
				args:               args,
				nameFlag:           nameFlag,
				valueFlag:          valueFlag,
				valueChanged:       cmd.Flags().Changed("value"),
				fileFlag:           fileFlag,
				overwrite:          overwriteFlag,
				description:        descriptionFlag,
				descriptionChanged: cmd.Flags().Changed("description"),
				tags:               tagFlags,
				clearTags:          clearTagsFlag,
				interactive:        interactiveFlag,
			})
		},
	}

	cmd.Flags().StringVar(&nameFlag, "name", "", "Secret name (alternative to positional <name>)")
	cmd.Flags().StringVar(&valueFlag, "value", "", "Secret value")
	cmd.Flags().StringVarP(&fileFlag, "file", "f", "", "Read value from file")
	cmd.Flags().BoolVar(&overwriteFlag, "overwrite", false, "Overwrite existing secret value")
	cmd.Flags().StringVarP(&descriptionFlag, "description", "d", "", "Plaintext description for the secret (use \"\" to clear; never store secrets here)")
	cmd.Flags().StringArrayVarP(&tagFlags, "tag", "t", nil, "Plaintext metadata tag in key=value format (repeatable; never store secrets here)")
	cmd.Flags().BoolVar(&clearTagsFlag, "clear-tags", false, "Clear existing metadata tags")
	cmd.Flags().BoolVarP(&interactiveFlag, "interactive", "i", false, "Enter secret name, masked value, description, and tags in an interactive form")

	return cmd
}

func runSet(ctx context.Context, cliParams *settings.Run, ioStreams *terminal.IOStreams, opts setRunOptions) error {
	w := writer.FromContext(ctx)
	if w == nil {
		return fmt.Errorf("writer not initialized in context")
	}

	if opts.interactive {
		return runSetInteractive(ctx, cliParams, ioStreams, opts)
	}

	var name string
	posName := ""
	if len(opts.args) >= 1 {
		posName = opts.args[0]
	}
	flagName := strings.TrimSpace(opts.nameFlag)
	switch {
	case posName != "" && flagName != "" && posName != flagName:
		err := fmt.Errorf("conflicting secret names: positional argument %q does not match --name %q", posName, flagName)
		w.Errorf("%v", err)
		return exitcode.WithCode(err, exitcode.InvalidInput)
	case posName != "":
		name = posName
	case flagName != "":
		name = flagName
	default:
		err := fmt.Errorf("secret name is required (pass <name>, --name, or use -i/--interactive)")
		w.Errorf("%v", err)
		return exitcode.WithCode(err, exitcode.InvalidInput)
	}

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

	// Metadata-only update on an existing secret (no value source provided).
	if sourceCount == 0 && exists && metaUpdate.HasChanges() {
		if _, err := secrets.UpdateSecretMetadata(ctx, store, name, metaUpdate); err != nil {
			w.Errorf("%v", err)
			return exitcode.WithCode(err, metadataErrorExitCode(err))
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
		gate := skvx.PromptGateOptions{
			IOStreams: ioStreams,
			CliParams: cliParams,
		}
		if skvx.CanPrompt(ctx, gate) {
			secretVal, promptErr := skvx.PromptSecret(
				ctx,
				fmt.Sprintf("Secret value for %q", name),
				gate,
				tui.WithPromptValidate(func(s string) error {
					if s == "" {
						return fmt.Errorf("secret value cannot be empty (pass --value \"\" to store an empty secret)")
					}
					return nil
				}),
			)
			if promptErr != nil {
				if errors.Is(promptErr, skvx.ErrCancelled) {
					w.Info("Cancelled.")
					return exitcode.WithCode(promptErr, exitcode.Interrupted)
				}
				err := fmt.Errorf("failed to read secret value: %w", promptErr)
				w.Errorf("%v", err)
				return exitcode.WithCode(err, exitcode.GeneralError)
			}
			value = []byte(secretVal)
			sourceCount++
		}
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

	if _, err := secrets.SaveSecretWithMetadata(ctx, store, name, value, exists, metaUpdate); err != nil {
		w.Errorf("%v", err)
		return exitcode.WithCode(err, metadataErrorExitCode(err))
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

func runSetInteractive(ctx context.Context, cliParams *settings.Run, ioStreams *terminal.IOStreams, opts setRunOptions) error {
	w := writer.FromContext(ctx)
	if len(opts.args) == 2 || opts.valueChanged || opts.fileFlag != "" {
		err := fmt.Errorf("-i/--interactive cannot be combined with positional value, --value, or --file")
		w.Errorf("%v", err)
		return exitcode.WithCode(err, exitcode.InvalidInput)
	}

	gate := skvx.PromptGateOptions{
		IOStreams: ioStreams,
		CliParams: cliParams,
	}
	if err := skvx.CheckPromptGate(ctx, gate); err != nil {
		err = fmt.Errorf("-i/--interactive requires an interactive terminal: %w", err)
		w.Errorf("%v", err)
		return exitcode.WithCode(err, exitcode.InvalidInput)
	}

	binName := effectiveBinaryName(cliParams)

	var preservedTags []string
	initialValues := make(map[string]any)
	posName := ""
	if len(opts.args) >= 1 {
		posName = strings.TrimSpace(opts.args[0])
	}
	flagName := strings.TrimSpace(opts.nameFlag)
	if posName != "" && flagName != "" && posName != flagName {
		err := fmt.Errorf("conflicting secret names: positional argument %q does not match --name %q", posName, flagName)
		w.Errorf("%v", err)
		return exitcode.WithCode(err, exitcode.InvalidInput)
	}
	if posName != "" {
		initialValues["name"] = posName
	} else if flagName != "" {
		initialValues["name"] = flagName
	}
	if opts.descriptionChanged {
		initialValues["description"] = opts.description
	}
	if len(opts.tags) == 1 {
		initialValues["tag"] = opts.tags[0]
	} else if len(opts.tags) > 1 {
		preservedTags = slices.Clone(opts.tags)
	}
	if opts.overwrite {
		initialValues["overwrite"] = true
	}

	schemaJSON, err := secrets.SetFormSchemaWithOptions(binName, secrets.SetFormOptions{
		ExtraTags:    preservedTags,
		ClearTags:    opts.clearTags,
		ShellDialect: skvx.DetectShellDialect(),
	})
	if err != nil {
		w.Errorf("%v", err)
		return exitcode.WithCode(err, exitcode.GeneralError)
	}

	prefix := secrets.InternalSecretPrefixFor(binName)
	combineTags := func(formTags []string) []string {
		if len(preservedTags) == 0 {
			return formTags
		}
		combined := make([]string, 0, len(preservedTags)+len(formTags))
		combined = append(combined, preservedTags...)
		combined = append(combined, formTags...)
		return combined
	}

	res, err := skvx.RunPromptForm(ctx, skvx.FormRunOptions{
		Gate:          gate,
		AppName:       binName + " secrets set",
		InitialValues: initialValues,
		SchemaJSON:    schemaJSON,
		NoColor:       cliParams != nil && cliParams.NoColor,
		OnFormSubmit: func(formRes tui.FormResult) error {
			parsed := secrets.ParseSetFormValues(formRes.Values)
			if vErr := secrets.ValidateUserSecretNameFor(parsed.Name, prefix); vErr != nil {
				return vErr
			}
			parsedTags, tErr := secrets.ParseTags(combineTags(parsed.Tags))
			if tErr != nil {
				return tErr
			}
			mu := secrets.MetadataUpdate{Tags: parsedTags}
			if parsed.DescriptionSet {
				d := parsed.Description
				mu.Description = &d
			}
			_, mErr := secrets.ApplyMetadataUpdate(secrets.SecretMetadata{}, false, mu, time.Now())
			return mErr
		},
	})
	if err != nil {
		if errors.Is(err, skvx.ErrCancelled) {
			w.Info("Cancelled.")
			return exitcode.WithCode(err, exitcode.Interrupted)
		}
		w.Errorf("%v", err)
		return exitcode.WithCode(err, exitcode.GeneralError)
	}
	if res == nil || !res.Submitted {
		w.Info("Cancelled.")
		return exitcode.WithCode(skvx.ErrCancelled, exitcode.Interrupted)
	}

	parsed := secrets.ParseSetFormValues(res.Values)
	return runSet(ctx, cliParams, ioStreams, setRunOptions{
		args:               []string{parsed.Name},
		valueFlag:          parsed.Value,
		valueChanged:       true,
		overwrite:          parsed.Overwrite,
		description:        parsed.Description,
		descriptionChanged: parsed.DescriptionSet || opts.descriptionChanged,
		tags:               combineTags(parsed.Tags),
		clearTags:          opts.clearTags,
	})
}

func metadataErrorExitCode(err error) int {
	switch {
	case errors.Is(err, secrets.ErrMetadataUnsupported):
		return exitcode.ConfigError
	case errors.Is(err, secrets.ErrInvalidMetadata):
		return exitcode.InvalidInput
	default:
		return exitcode.GeneralError
	}
}
