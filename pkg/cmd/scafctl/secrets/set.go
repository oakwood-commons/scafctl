// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package secrets

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"strings"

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
// interactive character device. For non-file readers (e.g. bytes.Reader in test
// harnesses), an empty buffer reports ok=false so missing-value invocations fail
// cleanly; real OS pipes/file redirects report ok=true regardless of byte length.
func readPipedSecretInput(in io.Reader) ([]byte, bool, error) {
	if in == nil {
		return nil, false, nil
	}
	isOSFile := false
	if f, ok := in.(*os.File); ok {
		isOSFile = true
		if !isNonInteractiveOSFile(f) {
			return nil, false, nil
		}
	}

	data, err := io.ReadAll(bufio.NewReader(in))
	if err != nil {
		return nil, false, err
	}
	if !isOSFile && len(data) == 0 {
		return nil, false, nil
	}
	return data, true, nil
}

// CommandSet creates the 'secrets set' command.
func CommandSet(cliParams *settings.Run, ioStreams *terminal.IOStreams, _ string) *cobra.Command {
	var (
		valueFlag     string
		fileFlag      string
		overwriteFlag bool
	)

	binaryName := effectiveBinaryName(cliParams)

	cmd := &cobra.Command{
		Use:   "set <name> [value]",
		Short: "Set a secret value",
		Long: strings.ReplaceAll(`Store a secret value. The value can be provided via:
  - Argument: scafctl secrets set name value
  - Flag:     scafctl secrets set name --value value
  - File:     scafctl secrets set name -f /path/to/file
  - Stdin:    echo value | scafctl secrets set name

If the secret already exists, use --overwrite to replace it.`, settings.CliBinaryName, binaryName),
		Args:         cobra.RangeArgs(1, 2),
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			w := writer.FromContext(ctx)
			if w == nil {
				return fmt.Errorf("writer not initialized in context")
			}
			name := args[0]

			// Validate name against both the embedder internal prefix and default internal prefix
			prefix := secrets.InternalSecretPrefixFor(effectiveBinaryName(cliParams))
			if err := secrets.ValidateUserSecretNameFor(name, prefix); err != nil {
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

			if exists && !overwriteFlag {
				err := fmt.Errorf("secret '%s' already exists. Use --overwrite to replace it", name)
				w.Errorf("%v", err)
				return exitcode.WithCode(err, exitcode.InvalidInput)
			}

			// Determine value source
			var value []byte
			sourceCount := 0

			// From argument
			if len(args) == 2 {
				value = []byte(args[1])
				sourceCount++
			}

			// From --value flag
			if cmd.Flags().Changed("value") {
				value = []byte(valueFlag)
				sourceCount++
			}

			// From --file flag
			if fileFlag != "" {
				fileData, err := os.ReadFile(fileFlag)
				if err != nil {
					err := fmt.Errorf("failed to read file '%s': %w", fileFlag, err)
					w.Errorf("%v", err)
					return exitcode.WithCode(err, exitcode.FileNotFound)
				}
				value = fileData
				sourceCount++
			}

			// From stdin (if not a terminal and no other source)
			if sourceCount == 0 && ioStreams != nil {
				stdinData, ok, err := readPipedSecretInput(ioStreams.In)
				if err != nil {
					err := fmt.Errorf("failed to read from stdin: %w", err)
					w.Errorf("%v", err)
					return exitcode.WithCode(err, exitcode.GeneralError)
				}
				if ok {
					value = stdinData
					sourceCount++
				}
			}

			if sourceCount == 0 {
				err := fmt.Errorf("no value provided. Use argument, --value, --file, or pipe to stdin")
				w.Errorf("%v", err)
				return exitcode.WithCode(err, exitcode.InvalidInput)
			}

			if sourceCount > 1 {
				err := fmt.Errorf("multiple value sources provided. Use only one of: argument, --value, --file, or stdin")
				w.Errorf("%v", err)
				return exitcode.WithCode(err, exitcode.InvalidInput)
			}

			// Store the secret
			if err := store.Set(ctx, name, value); err != nil {
				err := fmt.Errorf("failed to set secret '%s': %w", name, err)
				w.Errorf("%v", err)
				return exitcode.WithCode(err, exitcode.GeneralError)
			}

			if cliParams == nil || !cliParams.IsQuiet {
				if exists {
					w.Successf("Updated secret '%s' (%d bytes)\n", name, len(value))
				} else {
					w.Successf("Created secret '%s' (%d bytes)\n", name, len(value))
				}
			}

			return nil
		},
	}

	cmd.Flags().StringVar(&valueFlag, "value", "", "Secret value")
	cmd.Flags().StringVarP(&fileFlag, "file", "f", "", "Read value from file")
	cmd.Flags().BoolVar(&overwriteFlag, "overwrite", false, "Overwrite existing secret")

	return cmd
}
