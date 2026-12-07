// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package config

import (
	"context"
	"fmt"
	"strings"

	"github.com/MakeNowJust/heredoc/v2"
	"github.com/oakwood-commons/scafctl/pkg/cmd/flags"
	appconfig "github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/logger"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/kvx"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/spf13/cobra"
)

// GetOptions holds options for the config get command.
type GetOptions struct {
	BinaryName string
	IOStreams  *terminal.IOStreams
	CliParams  *settings.Run
	ConfigPath string
	Key        string

	hasKeyArg bool

	flags.KvxOutputFlags
}

// CommandGet creates the 'config get' command.
//
//nolint:dupl // Cobra command boilerplate is intentionally similar across commands
func CommandGet(cliParams *settings.Run, ioStreams *terminal.IOStreams, _ string) *cobra.Command {
	binName := settings.CliBinaryName
	if cliParams != nil && cliParams.BinaryName != "" {
		binName = cliParams.BinaryName
	}

	opts := &GetOptions{
		BinaryName: binName,
	}

	cCmd := &cobra.Command{
		Use:   "get [key]",
		Short: "Get a configuration value or view the full configuration",
		Long: strings.ReplaceAll(heredoc.Doc(`
			Get a specific configuration value by key, or display the full sanitized
			configuration when invoked with no arguments.

			Uses dot notation for nested values (e.g., settings.noColor).

			Examples:
			  # View full sanitized configuration
			  scafctl config get

			  # Get log level
			  scafctl config get logging.level

			  # Get default catalog
			  scafctl config get settings.defaultCatalog

			  # Get all catalogs as JSON
			  scafctl config get catalogs -o json
		`), settings.CliBinaryName, binName),
		Args: cobra.MaximumNArgs(1),
		RunE: func(cCmd *cobra.Command, args []string) error {
			ctx := settings.IntoContext(cCmd.Context(), cliParams)

			if lgr := logger.FromContext(cCmd.Context()); lgr != nil {
				ctx = logger.WithLogger(ctx, lgr)
			}

			w := writer.FromContext(cCmd.Context())
			if w == nil {
				w = writer.New(ioStreams, cliParams)
			}
			ctx = writer.WithWriter(ctx, w)

			opts.IOStreams = ioStreams
			opts.CliParams = cliParams
			opts.AppName = binName
			if len(args) == 1 {
				opts.Key = args[0]
				opts.hasKeyArg = true
			} else {
				opts.Key = ""
				opts.hasKeyArg = false
			}

			// Get config path from inherited command flags (supports subcommand mounts)
			if configFlag := cCmd.Flag("config"); configFlag != nil && configFlag.Value.String() != "" {
				opts.ConfigPath = configFlag.Value.String()
			}

			return opts.Run(ctx)
		},
		SilenceUsage: true,
	}

	flags.AddKvxOutputFlagsToStruct(cCmd, &opts.KvxOutputFlags)

	return cCmd
}

// Run executes the config get command.
func (o *GetOptions) Run(ctx context.Context) error {
	if o.BinaryName == "" {
		o.BinaryName = settings.CliBinaryName
	}

	w := writer.FromContext(ctx)
	if w == nil {
		return fmt.Errorf("writer not initialized in context")
	}

	mgr := appconfig.NewManager(o.ConfigPath, appconfig.ManagerOptionsFromContext(ctx)...)
	cfg, err := mgr.Load()
	if err != nil {
		w.Errorf("%v", err)
		return exitcode.WithCode(err, exitcode.ConfigError)
	}

	if o.Key == "" && !o.hasKeyArg {
		sanitized := appconfig.SanitizeConfig(cfg)
		cfgAny, normErr := kvx.StructToMap(sanitized)
		if normErr != nil {
			return fmt.Errorf("failed to normalize config: %w", normErr)
		}
		output, _ := cfgAny.(map[string]any)
		if output == nil {
			output = map[string]any{}
		}
		w.Verbosef("Config file: %s", mgr.ConfigPath())
		return o.writeOutput(ctx, output, true)
	}

	value := lookupSanitizedOrManagerValue(cfg, mgr, o.Key)
	if value == nil {
		err := fmt.Errorf("key %q not found in configuration", o.Key)
		w.Errorf("%v", err)
		return exitcode.WithCode(err, exitcode.InvalidInput)
	}

	return o.writeOutput(ctx, value, false)
}

func lookupSanitizedOrManagerValue(cfg *appconfig.Config, mgr *appconfig.Manager, key string) any {
	if v, ok := appconfig.LookupProvidersValue(cfg, key); ok {
		return v
	}
	if mgr.Get(key) == nil {
		return nil
	}
	if v, ok := appconfig.LookupSanitizedValue(cfg, key); ok {
		return v
	}
	return appconfig.RedactedValue
}

func (o *GetOptions) writeOutput(ctx context.Context, data any, fullConfig bool) error {
	noColor := o.CliParams != nil && o.CliParams.NoColor
	verbose := o.CliParams != nil && o.CliParams.Verbose
	kvxOpts := flags.ToKvxOutputOptions(
		&o.KvxOutputFlags,
		kvx.WithOutputContext(ctx),
		kvx.WithOutputNoColor(noColor),
		kvx.WithOutputAppName(o.BinaryName+" config get"),
	)
	kvxOpts.IOStreams = o.IOStreams
	if fullConfig && !verbose && kvx.IsAutoFormat(kvxOpts.Format) {
		kvxOpts.OmitEmpty = true
	}

	return kvxOpts.Write(data)
}
