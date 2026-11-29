// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package secrets

import (
	"encoding/json"
	"fmt"

	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/secrets"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/spf13/cobra"
	"gopkg.in/yaml.v3"
)

func validateGetOutputFormat(format string) error {
	switch format {
	case "", "auto", "raw", "text", "json", "yaml", "quiet":
		return nil
	default:
		return fmt.Errorf("invalid output format %q (valid: raw, text, json, yaml, quiet)", format)
	}
}

// CommandGet creates the 'secrets get' command.
func CommandGet(cliParams *settings.Run, ioStreams *terminal.IOStreams, _ string) *cobra.Command {
	var (
		outputFormat string
		noNewline    bool
		allFlag      bool
	)

	cmd := &cobra.Command{
		Use:          "get <name>",
		Short:        "Get a secret value",
		Long:         "Retrieve and display the value of a secret. By default, prints the raw value to stdout.\nUse --all to access internal secrets (e.g. auth tokens).",
		Args:         cobra.ExactArgs(1),
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			w := writer.FromContext(ctx)
			if w == nil {
				return fmt.Errorf("writer not initialized in context")
			}

			if err := validateGetOutputFormat(outputFormat); err != nil {
				w.Errorf("%v", err)
				return exitcode.WithCode(err, exitcode.InvalidInput)
			}

			name := args[0]

			// Validate name
			prefix := secrets.InternalSecretPrefixFor(effectiveBinaryName(cliParams))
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

			value, err := store.Get(ctx, name)
			if err != nil {
				err := fmt.Errorf("failed to get secret '%s': %w", name, err)
				w.Errorf("%v", err)
				return exitcode.WithCode(err, exitcode.FileNotFound)
			}

			switch outputFormat {
			case "quiet":
				return nil
			case "json":
				data := map[string]string{
					"name":  name,
					"value": string(value),
				}
				jsonBytes, err := json.Marshal(data)
				if err != nil {
					err := fmt.Errorf("failed to encode as JSON: %w", err)
					w.Errorf("%v", err)
					return exitcode.WithCode(err, exitcode.GeneralError)
				}
				if _, err := ioStreams.Out.Write(append(jsonBytes, '\n')); err != nil {
					err := fmt.Errorf("failed to write JSON: %w", err)
					w.Errorf("%v", err)
					return exitcode.WithCode(err, exitcode.GeneralError)
				}
			case "yaml":
				data := map[string]string{
					"name":  name,
					"value": string(value),
				}
				encoder := yaml.NewEncoder(ioStreams.Out)
				encoder.SetIndent(2)
				if err := encoder.Encode(data); err != nil {
					err := fmt.Errorf("failed to encode as YAML: %w", err)
					w.Errorf("%v", err)
					return exitcode.WithCode(err, exitcode.GeneralError)
				}
				_ = encoder.Close()
			default:
				if _, err := ioStreams.Out.Write(value); err != nil {
					err := fmt.Errorf("failed to write value: %w", err)
					w.Errorf("%v", err)
					return exitcode.WithCode(err, exitcode.GeneralError)
				}
				if !noNewline {
					if _, err := ioStreams.Out.Write([]byte("\n")); err != nil {
						err := fmt.Errorf("failed to write trailing newline: %w", err)
						w.Errorf("%v", err)
						return exitcode.WithCode(err, exitcode.GeneralError)
					}
				}
			}

			return nil
		},
	}

	cmd.Flags().StringVarP(&outputFormat, "output", "o", "", "Output format: raw, text, json, yaml, quiet (default: raw)")
	cmd.Flags().BoolVar(&noNewline, "no-newline", false, "Don't print trailing newline in raw output")
	cmd.Flags().BoolVarP(&allFlag, "all", "a", false, "Include internal secrets (e.g. auth tokens)")

	return cmd
}
