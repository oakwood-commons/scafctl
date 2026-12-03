// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package serve

import (
	"context"
	"fmt"
	"strings"

	"github.com/MakeNowJust/heredoc/v2"
	getopenapi "github.com/oakwood-commons/scafctl/pkg/cmd/scafctl/get/openapi"
	"github.com/oakwood-commons/scafctl/pkg/cmdinfo"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/spf13/cobra"
)

// CommandOpenAPI creates the hidden, deprecated `serve openapi` alias forwarding
// to `get openapi`.
//
// Compatibility warnings are emitted on stderr via writer.WarnStderrf rather
// than cobra.Command.Deprecated so embedders configuring SetOut(stdout) receive
// uncorrupted JSON/YAML output on stdout.
func CommandOpenAPI(cliParams *settings.Run, ioStreams *terminal.IOStreams) *cobra.Command {
	opts := &getopenapi.Options{
		CliParams: cliParams,
		IOStreams: ioStreams,
	}

	binaryName := settings.CliBinaryName
	if cliParams != nil && cliParams.BinaryName != "" {
		binaryName = cliParams.BinaryName
	}
	opts.BinaryName = binaryName
	deprecatedMsg := fmt.Sprintf("use '%s get openapi' instead", binaryName)

	cmd := &cobra.Command{
		Use:   "openapi",
		Short: "Export OpenAPI specification",
		Long: strings.ReplaceAll(heredoc.Doc(`
			Generate the full OpenAPI specification for the scafctl REST API
			without starting the server.

			The specification includes all endpoints, request/response schemas,
			authentication schemes, and documentation.

			Deprecated: use 'scafctl get openapi' instead.
		`), settings.CliBinaryName, binaryName),
		Example: strings.ReplaceAll(heredoc.Doc(`
			# Export as JSON to stdout
			scafctl get openapi

			# Export as YAML to a file
			scafctl get openapi -o yaml --output-file openapi.yaml

			# Export as JSON to a file
			scafctl get openapi -o json --output-file openapi.json
		`), settings.CliBinaryName, binaryName),
		Hidden:       true,
		Annotations:  map[string]string{cmdinfo.DeprecationAnnotationKey: deprecatedMsg},
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			emitDeprecatedOpenAPIWarning(cmd.Context(), cmd, cliParams, ioStreams, deprecatedMsg)
			return opts.Run(cmd.Context())
		},
	}

	cmd.Flags().StringVarP(&opts.OutputFormat, "output", "o", "json", "Output format (json, yaml)")
	cmd.Flags().StringVar(&opts.OutputFile, "output-file", "", "Output file path (default: stdout)")

	return cmd
}

func emitDeprecatedOpenAPIWarning(ctx context.Context, cmd *cobra.Command, cliParams *settings.Run, ioStreams *terminal.IOStreams, deprecatedMsg string) {
	w := writer.FromContext(ctx)
	if w != nil && ioStreams != nil {
		w = w.Clone(writer.WithIOStreams(ioStreams))
	} else if w == nil && ioStreams != nil {
		p := cliParams
		if p == nil {
			p = settings.NewCliParams()
		}
		w = writer.New(ioStreams, p)
	}
	if w != nil {
		w.WarnStderrf("Command %q is deprecated, %s", cmd.Name(), deprecatedMsg)
		return
	}
	cmd.PrintErrf("Command %q is deprecated, %s\n", cmd.Name(), deprecatedMsg)
}
