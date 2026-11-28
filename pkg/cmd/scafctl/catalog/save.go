// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package catalog

import (
	"context"
	"fmt"

	"github.com/MakeNowJust/heredoc/v2"
	"github.com/oakwood-commons/scafctl/pkg/catalog"
	"github.com/oakwood-commons/scafctl/pkg/cmd/flags"
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/logger"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/format"
	"github.com/oakwood-commons/scafctl/pkg/terminal/kvx"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/spf13/cobra"
)

// SaveOptions holds options for the save command.
type SaveOptions struct {
	Reference  string
	OutputPath string
	CliParams  *settings.Run
	IOStreams  *terminal.IOStreams
	flags.KvxOutputFlags
}

// SaveOutput represents the structured output of a save operation.
type SaveOutput struct {
	Name       string `json:"name" yaml:"name"`
	Version    string `json:"version" yaml:"version"`
	Kind       string `json:"kind" yaml:"kind"`
	Digest     string `json:"digest" yaml:"digest"`
	Size       int64  `json:"size" yaml:"size"`
	OutputPath string `json:"outputPath" yaml:"outputPath"`
}

// CommandSave creates the save command.
func CommandSave(cliParams *settings.Run, ioStreams *terminal.IOStreams, _ string) *cobra.Command {
	binName := cliBinaryName(cliParams)
	options := &SaveOptions{
		CliParams:      cliParams,
		IOStreams:      ioStreams,
		KvxOutputFlags: flags.KvxOutputFlags{AppName: binName},
	}

	cmd := &cobra.Command{
		Use:          "save <name[@version]> --output-file <file.tar>",
		Short:        "Export an artifact to a tar archive",
		SilenceUsage: true,
		Long: heredoc.Docf(`
			Export a catalog artifact to an OCI Image Layout tar archive.

			The archive can be transferred to another machine and imported
			using '%[1]s catalog load'. This is useful for air-gapped
			environments or sharing solutions without a registry.

			If no version is specified, the latest version is exported.

			The archive format is compatible with OCI tools like 'oras'.

			Examples:
			  # Export latest version
			  %[1]s catalog save my-solution --output-file my-solution.tar

			  # Export specific version
			  %[1]s catalog save my-solution@1.0.0 --output-file my-solution-v1.0.0.tar

			  # Output result as JSON
			  %[1]s catalog save my-solution@1.0.0 --output-file my-solution-v1.0.0.tar -o json
		`, binName),
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			options.Reference = args[0]
			options.AppName = cliBinaryName(cliParams)
			kvxOpts := flags.ToKvxOutputOptions(&options.KvxOutputFlags,
				kvx.WithIOStreams(ioStreams),
				kvx.WithOutputContext(cmd.Context()),
				kvx.WithOutputNoColor(cliParams != nil && cliParams.NoColor),
			)
			return runSave(cmd.Context(), options, kvxOpts)
		},
	}

	cmd.Flags().StringVar(&options.OutputPath, "output-file", "", "Output file path (required)")
	_ = cmd.MarkFlagRequired("output-file")

	flags.AddKvxOutputFlagsToStruct(cmd, &options.KvxOutputFlags)

	return cmd
}

func runSave(ctx context.Context, opts *SaveOptions, outputOpts *kvx.OutputOptions) error {
	lgr := logger.FromContext(ctx)
	w := writer.FromContext(ctx)
	if w == nil && opts.IOStreams != nil {
		params := opts.CliParams
		if params == nil {
			params = settings.NewCliParams()
		}
		w = writer.New(opts.IOStreams, params)
	}
	if outputOpts == nil {
		outputOpts = flags.ToKvxOutputOptions(&opts.KvxOutputFlags,
			kvx.WithIOStreams(opts.IOStreams),
			kvx.WithOutputContext(ctx),
		)
	}

	if err := validateSaveOutputOptions(outputOpts); err != nil {
		if w != nil {
			w.Errorf("%v", err)
		}
		return exitcode.WithCode(err, exitcode.InvalidInput)
	}

	// Parse reference
	name, version := catalog.ParseNameVersion(opts.Reference)

	// Create local catalog
	localCatalog, err := catalog.NewLocalCatalog(*lgr)
	if err != nil {
		err = fmt.Errorf("failed to open catalog: %w", err)
		if w != nil {
			w.Errorf("%v", err)
		}
		return exitcode.WithCode(err, exitcode.CatalogError)
	}

	// Save to archive
	result, err := localCatalog.Save(ctx, name, version, opts.OutputPath)
	if err != nil {
		if catalog.IsNotFound(err) {
			if w != nil {
				w.Errorf("artifact %q not found in catalog", opts.Reference)
			}
			return exitcode.WithCode(err, exitcode.FileNotFound)
		}
		err = fmt.Errorf("failed to save artifact: %w", err)
		if w != nil {
			w.Errorf("%v", err)
		}
		return exitcode.WithCode(err, exitcode.CatalogError)
	}

	versionVal := ""
	versionSuffix := ""
	if result.Reference.Version != nil {
		versionVal = result.Reference.Version.String()
		versionSuffix = "@" + versionVal
	}

	output := SaveOutput{
		Name:       result.Reference.Name,
		Version:    versionVal,
		Kind:       string(result.Reference.Kind),
		Digest:     result.Digest,
		Size:       result.Size,
		OutputPath: result.OutputPath,
	}

	isQuiet := opts.CliParams != nil && opts.CliParams.IsQuiet
	if !outputOpts.FormatExplicit && !outputOpts.Interactive && outputOpts.Expression == "" && outputOpts.Where == "" {
		if !isQuiet && w != nil {
			w.Successf("Saved %s%s to %s (%s)",
				result.Reference.Name,
				versionSuffix,
				opts.OutputPath,
				format.Bytes(result.Size))
		}
		return nil
	}

	return outputOpts.Write(output)
}

// validateSaveOutputOptions rejects unsupported reporting modes before
// LocalCatalog.Save creates or truncates the destination archive.
func validateSaveOutputOptions(outputOpts *kvx.OutputOptions) error {
	if outputOpts.Format == kvx.OutputFormatTest {
		return fmt.Errorf("output format %q is not supported by this command", kvx.OutputFormatTest)
	}
	if outputOpts.Interactive && outputOpts.IOStreams != nil && !kvx.IsTerminal(outputOpts.IOStreams.Out) {
		return fmt.Errorf("interactive mode requires a terminal; use -o json or -o yaml for piped output")
	}
	return nil
}
