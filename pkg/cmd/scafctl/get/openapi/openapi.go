// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

// Package openapi implements the 'get openapi' command for exporting the REST API OpenAPI specification.
package openapi

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"github.com/MakeNowJust/heredoc/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humachi"
	"github.com/go-chi/chi/v5"
	"github.com/oakwood-commons/scafctl/pkg/api"
	"github.com/oakwood-commons/scafctl/pkg/api/endpoints"
	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/spf13/cobra"
	"gopkg.in/yaml.v3"
)

// Options holds configuration for OpenAPI specification export.
type Options struct {
	BinaryName   string
	CliParams    *settings.Run
	IOStreams    *terminal.IOStreams
	OutputFormat string
	OutputFile   string
}

// CommandOpenAPI creates the canonical 'get openapi' subcommand.
func CommandOpenAPI(cliParams *settings.Run, ioStreams *terminal.IOStreams, _ string) *cobra.Command {
	opts := &Options{
		CliParams: cliParams,
		IOStreams: ioStreams,
	}

	binaryName := settings.CliBinaryName
	if cliParams != nil && cliParams.BinaryName != "" {
		binaryName = cliParams.BinaryName
	}
	opts.BinaryName = binaryName

	cmd := &cobra.Command{
		Use:     "openapi",
		Aliases: []string{"openapis"},
		Short:   "Export OpenAPI specification",
		Long: strings.ReplaceAll(heredoc.Doc(`
			Generate the full OpenAPI specification for the scafctl REST API
			without starting the server.

			The specification includes all endpoints, request/response schemas,
			authentication schemes, and documentation.
		`), settings.CliBinaryName, binaryName),
		Example: strings.ReplaceAll(heredoc.Doc(`
			# Export as JSON to stdout
			scafctl get openapi

			# Export as YAML to a file
			scafctl get openapi -o yaml --output-file openapi.yaml

			# Export as JSON to a file
			scafctl get openapi -o json --output-file openapi.json
		`), settings.CliBinaryName, binaryName),
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return opts.Run(cmd.Context())
		},
	}

	cmd.Flags().StringVarP(&opts.OutputFormat, "output", "o", "json", "Output format (json, yaml)")
	cmd.Flags().StringVar(&opts.OutputFile, "output-file", "", "Output file path (default: stdout)")

	return cmd
}

// Run generates and emits the OpenAPI specification.
func (o *Options) Run(ctx context.Context) error {
	if _, ok := settings.FromContext(ctx); !ok && o.CliParams != nil {
		ctx = settings.IntoContext(ctx, o.CliParams)
	}
	w := writer.FromContext(ctx)
	if w == nil && o.IOStreams != nil {
		cliParams := o.CliParams
		if cliParams == nil {
			cliParams = settings.NewCliParams()
		}
		w = writer.New(o.IOStreams, cliParams)
	}
	if w == nil {
		return fmt.Errorf("writer not initialized in context")
	}

	router := chi.NewRouter()

	cfg := config.FromContext(ctx)
	apiVersion := settings.DefaultAPIVersion
	if cfg != nil && cfg.APIServer.APIVersion != "" {
		apiVersion = cfg.APIServer.APIVersion
	}
	humaConfig := api.BuildHumaConfigWithVersion(apiVersion, cfg, settings.EffectiveVersionFromContext(ctx))

	humaAPI := humachi.New(router, humaConfig)
	endpoints.RegisterAllForExport(humaAPI, apiVersion, cfg)

	spec := humaAPI.OpenAPI()

	var (
		data []byte
		err  error
	)
	switch o.OutputFormat {
	case "yaml", "yml":
		data, err = yaml.Marshal(spec)
	case "json":
		data, err = json.MarshalIndent(spec, "", "  ")
	default:
		err = fmt.Errorf("unsupported output format %q: use json or yaml", o.OutputFormat)
		return exitcode.WithCode(err, exitcode.InvalidInput)
	}
	if err != nil {
		return fmt.Errorf("marshaling OpenAPI spec: %w", err)
	}

	if o.OutputFile != "" {
		if err := os.WriteFile(o.OutputFile, data, 0o600); err != nil {
			return fmt.Errorf("writing OpenAPI spec to %s: %w", o.OutputFile, err)
		}
		w.Successf("OpenAPI spec written to %s\n", o.OutputFile)
		return nil
	}

	if !w.IsQuiet() && w.IOStreams() != nil && w.IOStreams().Out != nil {
		fmt.Fprintln(w.IOStreams().Out, string(data))
	}
	return nil
}
