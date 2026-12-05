// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package validate

import (
	"context"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/oakwood-commons/kvx/pkg/tui"
	"github.com/oakwood-commons/scafctl/pkg/cmd/cmdutil"
	"github.com/oakwood-commons/scafctl/pkg/cmd/flags"
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/fs"
	"github.com/oakwood-commons/scafctl/pkg/logger"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/schema"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/kvx"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/spf13/cobra"
	"sigs.k8s.io/yaml"
)

var validateSchemaColumnHints = map[string]tui.ColumnHint{
	"path":    {MaxWidth: 28, Priority: 10},
	"message": {MaxWidth: 30, Priority: 9, Flex: true},
}

// SchemaValidationResult is the structured result emitted when explicit kvx
// output flags (-o json|yaml|table|..., -i, -e, -w) are requested.
type SchemaValidationResult struct {
	Valid          bool               `json:"valid" yaml:"valid" doc:"Whether the data conforms to the schema"`
	Schema         string             `json:"schema" yaml:"schema" doc:"Schema file path" maxLength:"4096" example:"schema.json"`
	Data           string             `json:"data" yaml:"data" doc:"Data source path or '-' for stdin" maxLength:"4096" example:"data.json"`
	ViolationCount int                `json:"violationCount" yaml:"violationCount" doc:"Number of schema violations" maximum:"100000" example:"0"`
	Violations     []schema.Violation `json:"violations" yaml:"violations" doc:"Schema violations (empty when valid)" maxItems:"10000"`
}

// schemaOptions holds flags for the 'validate schema' command.
type schemaOptions struct {
	SchemaFile string
	DataFile   string
	CliParams  *settings.Run
	flags.KvxOutputFlags
}

// CommandValidateSchema creates the 'validate schema' subcommand. It validates
// arbitrary data (JSON or YAML) against a JSON Schema (JSON or YAML).
func CommandValidateSchema(cliParams *settings.Run, ioStreams *terminal.IOStreams, _ string) *cobra.Command {
	opts := &schemaOptions{CliParams: cliParams}

	binaryName := settings.CliBinaryName
	var cmdPrefix []string
	if cliParams != nil {
		if cliParams.BinaryName != "" {
			binaryName = cliParams.BinaryName
		}
		cmdPrefix = cliParams.CommandPrefix
	}
	invPrefix := settings.InvocationPrefix(binaryName, cmdPrefix)
	opts.AppName = invPrefix + " validate schema"

	cCmd := &cobra.Command{
		Use:   "schema --schema <schema> --data <data>",
		Short: fmt.Sprintf("Validate data against a JSON Schema (used by %s as a low-level gate)", binaryName),
		Long: strings.ReplaceAll(`Validate arbitrary data against a JSON Schema and fail on any violation.

Both the schema and the data may be supplied as JSON or YAML. Pass '-' to
--data to read the data from stdin. Unlike 'validate solution', this command
checks raw JSON Schema conformance on arbitrary documents rather than
validating a scafctl solution, which makes it useful for validating
configuration files, API payloads, or any document against a schema of your
choosing.

EXIT CODES:
  0  Data conforms to the schema
  2  Data violates the schema
  3  The schema is invalid, or the data could not be parsed as JSON/YAML
  4  A schema or data file was not found

Examples:
  # Validate a data file against a schema (both JSON)
  scafctl validate schema --schema schema.json --data data.json

  # Schema and data as YAML
  scafctl validate schema --schema schema.yaml --data data.yaml

  # Emit structured JSON result
  scafctl validate schema --schema schema.json --data data.json -o json

  # Read the data from stdin
  cat data.yaml | scafctl validate schema --schema schema.json --data -`, settings.CliBinaryName, invPrefix),
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			// Bare invocation (no flags at all): show help rather than a raw
			// "required flag(s) not set" error (grammar Rule 8).
			if opts.SchemaFile == "" && opts.DataFile == "" {
				return cmd.Help()
			}
			baseCtx := context.Background()
			if cmd != nil && cmd.Context() != nil {
				baseCtx = cmd.Context()
			}
			opts.CliParams = cliParams
			opts.FormatExplicit = cmd.Flags().Changed("output")
			opts.AppName = invPrefix + " validate schema"

			// Only one of the two provided: give a clear, actionable message
			// naming exactly what is missing and how to supply it.
			var missing []string
			if opts.SchemaFile == "" {
				missing = append(missing, "--schema <file>")
			}
			if opts.DataFile == "" {
				missing = append(missing, "--data <file|->")
			}
			if len(missing) > 0 {
				w := writer.FromContext(baseCtx)
				if w == nil && ioStreams != nil {
					p := cliParams
					if p == nil {
						p = settings.NewCliParams()
					}
					w = writer.New(ioStreams, p)
				}
				if w != nil {
					w.Errorf("missing required flag(s): %s", strings.Join(missing, ", "))
					if !strings.EqualFold(opts.Output, string(kvx.OutputFormatQuiet)) {
						w.PlainStderrf("Usage: %s validate schema --schema <schema> --data <data|->", invPrefix)
						w.PlainStderrf("Run '%s validate schema --help' for details.", invPrefix)
					}
				}
				return exitcode.WithCode(fmt.Errorf("missing required flags: %s", strings.Join(missing, ", ")), exitcode.InvalidInput)
			}

			ctx := baseCtx
			if cliParams != nil {
				ctx = settings.IntoContext(ctx, cliParams)
			}
			if lgr := logger.FromContext(baseCtx); lgr != nil {
				ctx = logger.WithLogger(ctx, lgr)
			}
			w := writer.FromContext(baseCtx)
			if w == nil && ioStreams != nil {
				p := cliParams
				if p == nil {
					p = settings.NewCliParams()
				}
				w = writer.New(ioStreams, p)
			}
			if w != nil {
				ctx = writer.WithWriter(ctx, w)
			}

			return runValidateSchema(ctx, opts, ioStreams)
		},
		SilenceUsage: true,
	}

	cCmd.Flags().StringVar(&opts.SchemaFile, "schema", "", "Path to the JSON Schema file (JSON or YAML) (required)")
	cCmd.Flags().StringVar(&opts.DataFile, "data", "", "Path to the data file to validate (JSON or YAML); use '-' for stdin (required)")
	flags.AddKvxOutputFlagsToStruct(cCmd, &opts.KvxOutputFlags)

	return cCmd
}

// runValidateSchema reads the schema and data, validates, renders violations,
// and returns an exit-coded error on any failure. Failures are printed to the
// writer so the user sees an actionable message, not a silent non-zero exit.
func runValidateSchema(ctx context.Context, opts *schemaOptions, ioStreams *terminal.IOStreams) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := flags.ValidateKvxOutputFormat(opts.Output); err != nil {
		return exitcode.WithCode(err, exitcode.InvalidInput)
	}
	w := writer.FromContext(ctx)

	fail := func(err error, code int) error {
		if w != nil {
			w.WriteError(err)
		}
		return exitcode.WithCode(err, code)
	}

	schemaPath := opts.SchemaFile
	if resolved, err := provider.AbsFromContext(ctx, schemaPath); err == nil {
		schemaPath = resolved
	}
	schemaBytes, err := fs.ReadFileConfined(schemaPath)
	if err != nil {
		return fail(fmt.Errorf("reading schema file %q: %w", opts.SchemaFile, err), exitcode.FileNotFound)
	}

	dataBytes, err := readData(ctx, opts.DataFile, ioStreams)
	if err != nil {
		if w != nil {
			w.WriteError(err)
		}
		return err
	}

	var data any
	if err := yaml.Unmarshal(dataBytes, &data); err != nil {
		return fail(fmt.Errorf("parsing data as JSON/YAML: %w", err), exitcode.InvalidInput)
	}

	violations, err := schema.ValidateDataAgainstSchema(schemaBytes, data)
	if err != nil {
		return fail(fmt.Errorf("invalid schema: %w", err), exitcode.InvalidInput)
	}

	noColor := opts.CliParams != nil && opts.CliParams.NoColor
	kvxOpts := flags.ToKvxOutputOptions(&opts.KvxOutputFlags,
		kvx.WithIOStreams(ioStreams),
		kvx.WithOutputContext(ctx),
		kvx.WithOutputNoColor(noColor),
		kvx.WithOutputAppName(opts.AppName),
		kvx.WithOutputColumnOrder([]string{"path", "message"}),
		kvx.WithOutputColumnHints(validateSchemaColumnHints),
	)

	if cmdutil.ShouldUseKvx(kvxOpts) {
		if kvx.IsQuietFormat(kvxOpts.Format) {
			if len(violations) > 0 {
				return exitcode.WithCode(fmt.Errorf("data failed schema validation with %d violation(s)", len(violations)), exitcode.ValidationFailed)
			}
			return nil
		}

		displayViolations := violations
		if displayViolations == nil {
			displayViolations = []schema.Violation{}
		}
		if kvxOpts.Where != "" {
			filtered, filterErr := kvx.FilterSliceWhere(kvxOpts.Where, displayViolations, nil)
			if filterErr != nil {
				return fail(filterErr, exitcode.InvalidInput)
			}
			displayViolations = filtered
			kvxOpts.Where = ""
		}

		res := SchemaValidationResult{
			Valid:          len(violations) == 0,
			Schema:         opts.SchemaFile,
			Data:           opts.DataFile,
			ViolationCount: len(displayViolations),
			Violations:     displayViolations,
		}
		if writeErr := cmdutil.WriteKvxResult(kvxOpts, res); writeErr != nil {
			return fail(writeErr, exitcode.GeneralError)
		}
		if len(violations) > 0 {
			return exitcode.WithCode(fmt.Errorf("data failed schema validation with %d violation(s)", len(violations)), exitcode.ValidationFailed)
		}
		return nil
	}

	if len(violations) == 0 {
		if w != nil {
			w.Success("Data is valid against the schema.")
		}
		return nil
	}

	if w != nil {
		w.WarnStderrf("%d schema violation(s):", len(violations))
		for _, v := range violations {
			if v.Path != "" {
				w.PlainStderrf("  - %s: %s", v.Path, v.Message)
			} else {
				w.PlainStderrf("  - %s", v.Message)
			}
		}
	}

	return exitcode.WithCode(fmt.Errorf("data failed schema validation with %d violation(s)", len(violations)), exitcode.ValidationFailed)
}

// readData reads the data document from a file, or from stdin when the path is
// '-'. Errors are already exit-coded: a stdin read failure maps to GeneralError
// (it is not a missing file), while a missing/unreadable file maps to
// FileNotFound.
func readData(ctx context.Context, dataFile string, ioStreams *terminal.IOStreams) ([]byte, error) {
	if dataFile == "-" {
		var in io.Reader = os.Stdin
		if ioStreams != nil && ioStreams.In != nil {
			in = ioStreams.In
		}
		b, err := io.ReadAll(in)
		if err != nil {
			return nil, exitcode.WithCode(fmt.Errorf("reading data from stdin: %w", err), exitcode.GeneralError)
		}
		return b, nil
	}

	resolvedPath := dataFile
	if resolved, err := provider.AbsFromContext(ctx, dataFile); err == nil {
		resolvedPath = resolved
	}
	b, err := fs.ReadFileConfined(resolvedPath)
	if err != nil {
		return nil, exitcode.WithCode(fmt.Errorf("reading data file %q: %w", dataFile, err), exitcode.FileNotFound)
	}
	return b, nil
}
