// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package eval

import (
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/MakeNowJust/heredoc/v2"
	"github.com/oakwood-commons/scafctl/pkg/celexp"
	"github.com/oakwood-commons/scafctl/pkg/cmd/flags"
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/gotmpl"
	"github.com/oakwood-commons/scafctl/pkg/logger"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/spec"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/kvx"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/spf13/cobra"
)

// TemplateOptions holds options for the eval template command.
type TemplateOptions struct {
	IOStreams      *terminal.IOStreams
	CliParams      *settings.Run
	KvxOutputFlags flags.KvxOutputFlags
	Template       string
	TemplateFile   string
	Vars           []string
	Data           string
	File           string
	ShowRefs       bool
	MissingKey     string
}

// TemplateResult holds the result of evaluating a Go template.
type TemplateResult struct {
	Output     string                     `json:"output" yaml:"output" doc:"The rendered template output"`
	Template   string                     `json:"template" yaml:"template" doc:"The template that was evaluated"`
	References []gotmpl.TemplateReference `json:"references,omitempty" yaml:"references,omitempty" doc:"Referenced template variables"`
}

// CommandTemplate creates the 'eval template' command.
func CommandTemplate(cliParams *settings.Run, ioStreams *terminal.IOStreams, _ string) *cobra.Command {
	opts := &TemplateOptions{}

	binaryName := settings.CliBinaryName
	if cliParams != nil && cliParams.BinaryName != "" {
		binaryName = cliParams.BinaryName
	}

	cCmd := &cobra.Command{
		Use:     "template",
		Aliases: []string{"tmpl", "t"},
		Short:   "Evaluate a Go template",
		Long: strings.ReplaceAll(heredoc.Doc(`
			Evaluate a Go template with optional data context.

			Provide a template inline via --template or from a file via --template-file.
			Data can come from --var flags, inline JSON via -d/--data, or a file via -f/--file.

			Use --show-refs to also list template variable references found in the template.

			Examples:
			  # Simple variable rendering
			  scafctl eval template -t '{{ .name | upper }}' -v name=hello

			  # Template from file with data
			  scafctl eval template --template-file deploy.tmpl -d '{"env": "prod"}'

			  # Show referenced resolver fields
			  scafctl eval template -t '{{ ._.config.host }}' -f resolvers.json --show-refs

			  # Output as JSON
			  scafctl eval template -t '{{ .name }}' -v name=world -o json
		`), settings.CliBinaryName, binaryName),
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx := settings.IntoContext(cmd.Context(), cliParams)

			if lgr := logger.FromContext(cmd.Context()); lgr != nil {
				ctx = logger.WithLogger(ctx, lgr)
			}

			w := writer.FromContext(cmd.Context())
			if w == nil {
				w = writer.New(ioStreams, cliParams)
			}
			ctx = writer.WithWriter(ctx, w)

			opts.IOStreams = ioStreams
			opts.CliParams = cliParams

			return opts.Run(ctx)
		},
		SilenceUsage: true,
	}

	cCmd.Flags().StringVarP(&opts.Template, "template", "t", "", "Go template string (inline)")
	cCmd.Flags().StringVar(&opts.TemplateFile, "template-file", "", "Go template file path")
	cCmd.Flags().StringArrayVarP(&opts.Vars, "var", "v", nil, "Variable as key=value (repeatable)")
	cCmd.Flags().StringVarP(&opts.Data, "data", "d", "", "Inline JSON data context")
	cCmd.Flags().StringVarP(&opts.File, "file", "f", "", "JSON/YAML file for data context")
	cCmd.Flags().BoolVar(&opts.ShowRefs, "show-refs", false, "Also output referenced template variables")
	cCmd.Flags().StringVar(&opts.MissingKey, "missing-key", "error", "Behavior when a map key is missing: default, zero, error")
	flags.AddKvxOutputFormatFlagToStructWithFormats(cCmd, &opts.KvxOutputFlags, dataOutputFormats)

	cCmd.MarkFlagsMutuallyExclusive("template", "template-file")

	return cCmd
}

// Run executes the eval template command.
func (o *TemplateOptions) Run(ctx context.Context) error {
	w := writer.FromContext(ctx)
	if w == nil {
		return fmt.Errorf("writer not initialized in context")
	}

	// Get template content
	tmplContent, err := o.getTemplateContent()
	if err != nil {
		w.Errorf("failed to get template content: %v", err)
		return exitcode.WithCode(err, exitcode.InvalidInput)
	}

	// Build data context
	rootData, err := celexp.BuildDataContext(o.Data, o.File)
	if err != nil {
		w.Errorf("failed to build data context: %v", err)
		return exitcode.WithCode(err, exitcode.InvalidInput)
	}

	// Parse --var flags
	vars, err := celexp.ParseVars(o.Vars)
	if err != nil {
		w.Errorf("failed to parse variables: %v", err)
		return exitcode.WithCode(err, exitcode.InvalidInput)
	}

	// Merge root data and vars into a single data map
	data := mergeData(rootData, vars)
	if data == nil {
		data = make(map[string]any)
	}
	if _, exists := data[celexp.VarRequest]; !exists {
		data[celexp.VarRequest] = spec.RequestMetadataOrDefault(ctx)
	}

	// Execute template
	result, err := gotmpl.Execute(ctx, gotmpl.TemplateOptions{
		Content:    tmplContent,
		Name:       "eval",
		Data:       data,
		MissingKey: gotmpl.MissingKeyOption(o.MissingKey),
	})
	if err != nil {
		w.Errorf("template execution failed: %v", err)
		return exitcode.WithCode(err, exitcode.GeneralError)
	}

	tmplResult := &TemplateResult{
		Output:   result.Output,
		Template: tmplContent,
	}

	// Optionally extract references
	if o.ShowRefs {
		refs, refErr := gotmpl.GetGoTemplateReferences(tmplContent, "{{", "}}")
		if refErr == nil {
			tmplResult.References = refs
		}
	}

	kvxOpts := flags.ToKvxOutputOptions(&o.KvxOutputFlags, kvx.WithIOStreams(o.IOStreams))
	// auto keeps the bespoke human output (rendered template); json/yaml/text/quiet
	// render the TemplateResult wrapper through kvx.
	if kvxOpts.Format != kvx.OutputFormatAuto {
		return kvxOpts.Write(tmplResult)
	}

	// Plain output - just the rendered template
	w.Plainf("%s\n", result.Output)

	if o.ShowRefs && len(tmplResult.References) > 0 {
		w.Plainln("")
		w.Infof("Referenced variables:")
		for _, ref := range tmplResult.References {
			w.Plainlnf("  %s (at position %s)", ref.Path, ref.Position)
		}
	}

	return nil
}

// getTemplateContent returns the template string from flags.
func (o *TemplateOptions) getTemplateContent() (string, error) {
	if o.Template == "" && o.TemplateFile == "" {
		return "", fmt.Errorf("one of --template or --template-file is required")
	}

	if o.Template != "" {
		return o.Template, nil
	}

	data, err := os.ReadFile(o.TemplateFile)
	if err != nil {
		return "", fmt.Errorf("reading template file %s: %w", o.TemplateFile, err)
	}

	return string(data), nil
}

// mergeData combines root data and vars into a single map suitable for template execution.
func mergeData(rootData any, vars map[string]any) map[string]any {
	result := make(map[string]any)

	// If rootData is a map, merge it in
	if m, ok := rootData.(map[string]any); ok {
		for k, v := range m {
			result[k] = v
		}
	} else if rootData != nil {
		result["_"] = rootData
	}

	// Overlay vars
	for k, v := range vars {
		result[k] = v
	}

	return result
}
