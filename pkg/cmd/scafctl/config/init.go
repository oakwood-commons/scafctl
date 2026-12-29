// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package config

import (
	"context"
	"embed"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/MakeNowJust/heredoc/v2"
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/logger"
	"github.com/oakwood-commons/scafctl/pkg/paths"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/spf13/cobra"
)

//go:embed templates/*.yaml
var configTemplates embed.FS

// InitOptions holds options for the config init command.
type InitOptions struct {
	BinaryName string
	IOStreams  *terminal.IOStreams
	CliParams  *settings.Run
	ConfigPath string
	Full       bool
	DryRun     bool
	OutputFile string
	Force      bool
}

// CommandInit creates the 'config init' command.
//
//nolint:dupl // Cobra command boilerplate is intentionally similar across commands
func CommandInit(cliParams *settings.Run, ioStreams *terminal.IOStreams, _ string) *cobra.Command {
	opts := &InitOptions{}

	binaryName := settings.CliBinaryName
	if cliParams != nil && cliParams.BinaryName != "" {
		binaryName = cliParams.BinaryName
	}

	cCmd := &cobra.Command{
		Use:   "init",
		Short: "Initialize a configuration file",
		Long: strings.ReplaceAll(heredoc.Doc(`
			Initialize a scafctl configuration file.

			By default, creates a minimal configuration file at ~/.scafctl/config.yaml.
			Use --full to include all available options with documentation.

			The command will not overwrite an existing config file unless --force is used.

			Examples:
			  # Create minimal config at default location
			  scafctl config init

			  # Create full config with all options documented
			  scafctl config init --full

			  # Preview config without writing (dry run)
			  scafctl config init --dry-run

			  # Write to custom location
			  scafctl config init --output-file ./my-config.yaml

			  # Overwrite existing config
			  scafctl config init --force
		`), settings.CliBinaryName, binaryName),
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

			opts.IOStreams = ioStreams
			opts.CliParams = cliParams
			opts.BinaryName = binaryName

			// Get config path from inherited command flags (supports subcommand mounts)
			if configFlag := cCmd.Flag("config"); configFlag != nil && configFlag.Value.String() != "" {
				opts.ConfigPath = configFlag.Value.String()
			}

			return opts.Run(ctx)
		},
		SilenceUsage: true,
	}

	cCmd.Flags().BoolVar(&opts.Full, "full", false, "Generate full config with all options documented")
	cCmd.Flags().BoolVar(&opts.DryRun, "dry-run", false, "Preview config without writing to file")
	cCmd.Flags().StringVar(&opts.OutputFile, "output-file", "", fmt.Sprintf("Output file path (default: ~/.%s/config.yaml)", binaryName))
	cCmd.Flags().BoolVar(&opts.Force, "force", false, "Overwrite existing config file")

	return cCmd
}

// Run executes the config init command.
func (o *InitOptions) Run(ctx context.Context) error {
	if o.BinaryName == "" {
		o.BinaryName = settings.CliBinaryName
	}

	w := writer.FromContext(ctx)
	if w == nil {
		return fmt.Errorf("writer not initialized in context")
	}

	// Determine output path
	outputPath := o.OutputFile
	if outputPath != "" {
		if cwd, ok := provider.WorkingDirectoryFromContext(ctx); ok && cwd != "" {
			if resolved, absErr := provider.AbsFromContext(ctx, outputPath); absErr == nil {
				outputPath = resolved
			}
		}
	} else {
		if o.ConfigPath != "" {
			outputPath = o.ConfigPath
		} else {
			var err error
			outputPath, err = paths.ConfigFileFor(o.BinaryName)
			if err != nil {
				err = fmt.Errorf("failed to determine config path: %w", err)
				w.Errorf("%v", err)
				return exitcode.WithCode(err, exitcode.ConfigError)
			}
		}
	}

	// Check if file exists (unless dry-run or force)
	if !o.DryRun && !o.Force {
		if _, err := os.Stat(outputPath); err == nil {
			err := fmt.Errorf("config file already exists: %s\nUse --force to overwrite or --output-file to specify a different location", outputPath)
			w.Errorf("%v", err)
			return exitcode.WithCode(err, exitcode.ConfigError)
		}
	}

	// Select template
	templateName := "templates/minimal.yaml"
	if o.Full {
		templateName = "templates/full.yaml"
	}

	content, err := configTemplates.ReadFile(templateName)
	if err != nil {
		err = fmt.Errorf("failed to read config template: %w", err)
		w.Errorf("%v", err)
		return exitcode.WithCode(err, exitcode.GeneralError)
	}

	// Dry run - just print
	if o.DryRun {
		w.Infof("# Would write to: %s\n", outputPath)
		w.Plainf("%s", string(content))
		return nil
	}

	// Ensure directory exists
	configDir := filepath.Dir(outputPath)
	if err := os.MkdirAll(configDir, 0o700); err != nil {
		err = fmt.Errorf("failed to create config directory: %w", err)
		w.Errorf("%v", err)
		return exitcode.WithCode(err, exitcode.ConfigError)
	}

	// Write file
	if err := os.WriteFile(outputPath, content, 0o600); err != nil {
		err = fmt.Errorf("failed to write config file: %w", err)
		w.Errorf("%v", err)
		return exitcode.WithCode(err, exitcode.ConfigError)
	}

	w.Successf("Created config file: %s\n", outputPath)
	if o.Full {
		w.Infof("Full config with all options. Edit as needed.\n")
	} else {
		w.Infof("Minimal config created. Use '%s config init --full' for all options.\n", o.BinaryName)
	}

	return nil
}
