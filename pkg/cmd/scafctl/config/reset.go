// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package config

import (
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/MakeNowJust/heredoc/v2"
	appconfig "github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/logger"
	"github.com/oakwood-commons/scafctl/pkg/paths"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/input"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/spf13/cobra"
)

// ResetOptions holds options for the config reset command.
type ResetOptions struct {
	IOStreams  *terminal.IOStreams
	CliParams  *settings.Run
	ConfigPath string
	Yes        bool
	All        bool
}

// CommandReset creates the 'config reset' command.
//
//nolint:dupl // Cobra command boilerplate is intentionally similar across commands
func CommandReset(cliParams *settings.Run, ioStreams *terminal.IOStreams, _ string) *cobra.Command {
	opts := &ResetOptions{}

	cCmd := &cobra.Command{
		Use:   "reset",
		Short: "Reset configuration to defaults",
		Long: strings.ReplaceAll(heredoc.Doc(`
			Reset the configuration file to defaults.

			This removes the existing config file and re-creates it from the
			defaults, whether they are embedded or supplied by the embedder.
			User customizations will be lost.

			Use --all to also clear cache and data directories (catalogs,
			secrets, build cache, plugins, HTTP cache).

			Prompts for confirmation on interactive terminals unless --yes (-y) is passed.

			Examples:
			  # Reset config file to defaults
			  scafctl config reset

			  # Reset config file without confirmation prompt
			  scafctl config reset --yes

			  # Reset everything: config, cache, and data
			  scafctl config reset --all --yes
		`), settings.CliBinaryName, cliParams.BinaryName),
		Args: cobra.NoArgs,
		RunE: func(cCmd *cobra.Command, _ []string) error {
			ctx := settings.IntoContext(cCmd.Context(), cliParams)

			if lgr := logger.FromContext(cCmd.Context()); lgr != nil {
				ctx = logger.WithLogger(ctx, lgr)
			}

			w := writer.FromContext(cCmd.Context())
			if w == nil {
				w = writer.New(ioStreams, cliParams)
			}
			ctx = writer.WithWriter(ctx, w)

			in := input.FromContext(cCmd.Context())
			if in == nil && ioStreams != nil {
				in = input.New(ioStreams, cliParams).WithContext(ctx)
			}
			if in != nil {
				ctx = input.WithInput(ctx, in)
			}

			opts.IOStreams = ioStreams
			opts.CliParams = cliParams

			if configFlag := cCmd.Flag("config"); configFlag != nil && configFlag.Value.String() != "" {
				opts.ConfigPath = configFlag.Value.String()
			}

			return opts.Run(ctx)
		},
		SilenceUsage: true,
	}

	cCmd.Flags().BoolVarP(&opts.Yes, "yes", "y", false, "Skip confirmation prompt")
	cCmd.Flags().BoolVar(&opts.All, "all", false, "Also clear cache and data directories")

	return cCmd
}

// Run executes the config reset command.
func (o *ResetOptions) Run(ctx context.Context) error {
	w := writer.FromContext(ctx)
	if w == nil {
		return fmt.Errorf("writer not initialized in context")
	}

	if !o.Yes {
		in := input.FromContext(ctx)
		if in == nil {
			if o.IOStreams == nil {
				return fmt.Errorf("input not initialized in context")
			}
			in = input.New(o.IOStreams, o.CliParams).WithContext(ctx)
		}
		prompt := "Reset configuration to defaults?"
		if o.All {
			prompt = "Reset configuration and clear all cache and data directories?"
		}
		confirmed, err := in.Confirm(input.NewConfirmOptions().
			WithPrompt(prompt).
			WithDefault(false))
		if err != nil {
			err = fmt.Errorf("failed to read confirmation: %w", err)
			w.Errorf("%v", err)
			return exitcode.WithCode(err, exitcode.GeneralError)
		}
		if !confirmed {
			w.Info("Reset cancelled")
			return nil
		}
	}

	binName := ""
	if o.CliParams != nil {
		binName = o.CliParams.BinaryName
	}
	if binName == "" {
		binName = paths.AppNameFromContext(ctx)
	}

	configPath := o.ConfigPath
	if configPath == "" {
		var err error
		configPath, err = paths.ConfigFileFor(binName)
		if err != nil {
			err = fmt.Errorf("failed to determine config path: %w", err)
			w.Errorf("%v", err)
			return exitcode.WithCode(err, exitcode.ConfigError)
		}
	}

	// Remove existing config file.
	if err := os.Remove(configPath); err != nil && !os.IsNotExist(err) {
		err = fmt.Errorf("removing config file: %w", err)
		w.Errorf("%v", err)
		return exitcode.WithCode(err, exitcode.ConfigError)
	}

	// Re-create from defaults. Use embedder defaults and toggle options when
	// available so that an embedding CLI resets to its own defaults rather
	// than scafctl's built-in defaults.
	baseDefaults := appconfig.BaseDefaultsFromContext(ctx)
	ensureOpts := appconfig.EnsureDefaultsOptionsFromContext(ctx)
	if cfg := appconfig.FromContext(ctx); cfg != nil {
		if cfg.Settings.DisableOfficialCatalog {
			ensureOpts.DisableOfficialCatalog = true
		}
		if cfg.Settings.DisableEmbeddedAuthDefaults {
			ensureOpts.DisableEmbeddedAuthDefaults = true
		}
	}
	ensureErr := appconfig.EnsureDefaultsWithOptions(configPath, baseDefaults, ensureOpts)
	if ensureErr != nil {
		err := fmt.Errorf("writing default config: %w", ensureErr)
		w.Errorf("%v", err)
		return exitcode.WithCode(err, exitcode.ConfigError)
	}

	w.Successf("Reset config file: %s", configPath)

	if o.All {
		dirs := []struct {
			name string
			path string
		}{
			{"cache", paths.CacheDirFor(binName)},
			{"data", paths.DataDirFor(binName)},
		}

		for _, d := range dirs {
			if err := os.RemoveAll(d.path); err != nil {
				err = fmt.Errorf("removing %s directory %s: %w", d.name, d.path, err)
				w.Errorf("%v", err)
				return exitcode.WithCode(err, exitcode.GeneralError)
			}
			w.Successf("Cleared %s directory: %s", d.name, d.path)
		}
	}

	return nil
}
