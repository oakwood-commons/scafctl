// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package state

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/MakeNowJust/heredoc/v2"
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/state"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/spf13/cobra"
)

// CommandSet creates the 'state set' command.
func CommandSet(cliParams *settings.Run, _ *terminal.IOStreams, _ string) *cobra.Command {
	binName := settings.CliBinaryName
	if cliParams != nil && cliParams.BinaryName != "" {
		binName = cliParams.BinaryName
	}

	var (
		path      string
		key       string
		value     string
		valueType string
		immutable bool
		persist   bool
	)

	cmd := &cobra.Command{
		Use:   "set <key> <value>",
		Short: "Set a state value",
		Long: strings.ReplaceAll(heredoc.Doc(`
			Set or update a value in a state file. Defaults to the parameters section.
			Use --immutable to store a locked value or --persist to store a persisted
			resolver value.

			Examples:
			  # Set a parameter positionally
			  scafctl state set region us-east-1 -f state.json

			  # Set a typed integer value
			  scafctl state set port 8080 --type int -f state.json
		`), settings.CliBinaryName, binName),
		Args:         cobra.MaximumNArgs(2),
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			w := writer.FromContext(ctx)
			if w == nil {
				return fmt.Errorf("writer not initialized in context")
			}

			resolvedKey, resolvedVal, argErr := resolveSetKeyValue(
				args,
				key, cmd.Flags().Changed("key"),
				value, cmd.Flags().Changed("value"),
			)
			if argErr != nil {
				w.Errorf("%v", argErr)
				return exitcode.WithCode(argErr, exitcode.InvalidInput)
			}

			if immutable && persist {
				err := fmt.Errorf("--immutable and --persist are mutually exclusive")
				w.Errorf("%v", err)
				return exitcode.WithCode(err, exitcode.InvalidInput)
			}

			coerced, coerceErr := coerceValue(resolvedVal, valueType)
			if coerceErr != nil {
				w.Errorf("%v", coerceErr)
				return exitcode.WithCode(coerceErr, exitcode.InvalidInput)
			}

			cwd, err := os.Getwd()
			if err != nil {
				err := fmt.Errorf("cannot determine working directory: %w", err)
				w.Errorf("%v", err)
				return exitcode.WithCode(err, exitcode.GeneralError)
			}

			sd, err := state.LoadFromFile(path, cwd)
			if err != nil {
				err := fmt.Errorf("failed to load state: %w", err)
				w.Errorf("%v", err)
				return exitcode.WithCode(err, exitcode.GeneralError)
			}

			// Block writes to keys locked by an immutable entry.
			if existing, ok := sd.Resolvers[resolvedKey]; ok && existing.Immutable {
				err := fmt.Errorf("key %q is immutable; use 'state delete --force %s' to remove it first", resolvedKey, resolvedKey)
				w.Errorf("%v", err)
				return exitcode.WithCode(err, exitcode.InvalidInput)
			}

			now := time.Now().UTC()
			switch {
			case immutable:
				sd.Resolvers[resolvedKey] = &state.PersistedEntry{
					Value:     coerced,
					Type:      valueType,
					Immutable: true,
					CreatedAt: now,
					UpdatedAt: now,
				}
			case persist:
				createdAt := now
				if existing, ok := sd.Resolvers[resolvedKey]; ok {
					createdAt = existing.CreatedAt
				}
				sd.Resolvers[resolvedKey] = &state.PersistedEntry{
					Value:     coerced,
					Type:      valueType,
					Immutable: false,
					CreatedAt: createdAt,
					UpdatedAt: now,
				}
			default:
				sd.Parameters[resolvedKey] = coerced
			}

			if err := state.SaveToFile(path, cwd, sd); err != nil {
				err := fmt.Errorf("failed to save state: %w", err)
				w.Errorf("%v", err)
				return exitcode.WithCode(err, exitcode.GeneralError)
			}

			w.Successf("Set key %q\n", resolvedKey)
			return nil
		},
	}

	addStatePathFlags(cmd, &path)
	cmd.Flags().StringVar(&key, "key", "", "Key to set (optional; may also be passed positionally)")
	cmd.Flags().StringVar(&value, "value", "", "Value to store (optional; may also be passed positionally)")
	cmd.Flags().StringVar(&valueType, "type", "string", "Value type (string, int, bool, etc.)")
	cmd.Flags().BoolVar(&immutable, "immutable", false, "Store as an immutable value (locked; cannot be overwritten)")
	cmd.Flags().BoolVar(&persist, "persist", false, "Store as a persisted resolver value (overwritten on the next run)")

	return cmd
}

func resolveSetKeyValue(args []string, flagKey string, keyChanged bool, flagVal string, valChanged bool) (string, string, error) {
	var resolvedKey string
	switch {
	case len(args) >= 1:
		if keyChanged && args[0] != flagKey {
			return "", "", fmt.Errorf("conflicting keys: positional argument %q does not match --key %q", args[0], flagKey)
		}
		resolvedKey = args[0]
	case keyChanged:
		resolvedKey = flagKey
	default:
		return "", "", fmt.Errorf("key is required: pass <key> <value> positionally or use --key and --value")
	}
	if resolvedKey == "" {
		return "", "", fmt.Errorf("key must not be empty")
	}

	var resolvedVal string
	switch {
	case len(args) == 2:
		if valChanged && args[1] != flagVal {
			return "", "", fmt.Errorf("conflicting values: positional argument %q does not match --value %q", args[1], flagVal)
		}
		resolvedVal = args[1]
	case valChanged:
		resolvedVal = flagVal
	default:
		return "", "", fmt.Errorf("value is required: pass <key> <value> positionally or use --value")
	}

	return resolvedKey, resolvedVal, nil
}

// coerceValue converts a string CLI value to the appropriate Go type based on
// the --type flag, so that state entries are stored with the correct type.
// Returns an error if the value cannot be parsed as the requested type.
func coerceValue(raw, typ string) (any, error) {
	switch typ {
	case "int":
		v, err := strconv.ParseInt(raw, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("cannot parse %q as int: %w", raw, err)
		}
		return v, nil
	case "float":
		v, err := strconv.ParseFloat(raw, 64)
		if err != nil {
			return nil, fmt.Errorf("cannot parse %q as float: %w", raw, err)
		}
		return v, nil
	case "bool":
		v, err := strconv.ParseBool(raw)
		if err != nil {
			return nil, fmt.Errorf("cannot parse %q as bool: %w", raw, err)
		}
		return v, nil
	default:
		return raw, nil
	}
}
