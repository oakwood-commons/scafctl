// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package gotmplfunction

import (
	"context"
	_ "embed"
	"fmt"
	"strings"
	"sync"

	"github.com/oakwood-commons/kvx/pkg/tui"
	"github.com/oakwood-commons/scafctl/pkg/cmd/flags"
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/gotmpl"
	gotmpldetail "github.com/oakwood-commons/scafctl/pkg/gotmpl/detail"
	gotmplext "github.com/oakwood-commons/scafctl/pkg/gotmpl/ext"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/kvx"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/spf13/cobra"
)

//go:embed gotmplfunction_schema.json
var gotmplFunctionSchemaJSON []byte

var parsedGotmplFunctionDisplaySchema = sync.OnceValues(func() (*tui.DisplaySchema, error) {
	_, ds, err := tui.ParseSchemaWithDisplay(gotmplFunctionSchemaJSON)
	return ds, err
})

// FunctionSummary is the table-friendly output for function listing.
type FunctionSummary struct {
	Name        string `json:"name" yaml:"name" required:"true"`
	Description string `json:"description" yaml:"description"`
	Custom      bool   `json:"custom" yaml:"custom"`
	Source      string `json:"source,omitempty" yaml:"source,omitempty"`
}

// Options holds configuration for the get template functions command
type Options struct {
	BinaryName string
	IOStreams  *terminal.IOStreams
	CliParams  *settings.Run

	// kvx output integration
	flags.KvxOutputFlags

	// Filter options
	Custom   bool   // Show only custom (scafctl-specific) functions
	Sprig    bool   // Show only sprig library functions
	Embedder bool   // Show only embedder-registered functions
	Search   string // Search functions by name or description

	// For dependency injection in tests
	allFn      func() gotmpl.ExtFunctionList
	customFn   func() gotmpl.ExtFunctionList
	sprigFn    func() gotmpl.ExtFunctionList
	embedderFn func() gotmpl.ExtFunctionList
}

// CommandFunctions creates the canonical 'get template function' subcommand,
// wired as a child of the 'get template' group.
func CommandFunctions(cliParams *settings.Run, ioStreams *terminal.IOStreams, _ string) *cobra.Command {
	return newCommand(cliParams, ioStreams, "function", []string{"functions", "func", "funcs"}, "", false)
}

// CommandGotmplFunctionDeprecated creates the hidden, deprecated
// 'get go-template-functions' leaf command. It shares the same RunE/flags as the
// canonical 'get template functions' child via newCommand.
func CommandGotmplFunctionDeprecated(cliParams *settings.Run, ioStreams *terminal.IOStreams, _ string) *cobra.Command {
	name := cliParams.BinaryName
	if name == "" {
		name = settings.CliBinaryName
	}
	deprecated := fmt.Sprintf(`use "%s get template functions" instead`, name)
	return newCommand(cliParams, ioStreams, "go-template-functions", []string{"gotmpl-funcs", "gotmpl", "gtf"}, deprecated, true)
}

// newCommand is the shared builder for both the canonical
// 'get template functions' child and the deprecated 'get go-template-functions'
// leaf. Both forms wire identical Options, RunE, and flags so their behavior is
// guaranteed to match.
func newCommand(cliParams *settings.Run, ioStreams *terminal.IOStreams, use string, aliases []string, deprecated string, hidden bool) *cobra.Command {
	options := &Options{}

	name := cliParams.BinaryName
	if name == "" {
		name = settings.CliBinaryName
	}

	cCmd := &cobra.Command{
		Use:     use,
		Aliases: aliases,
		Short:   "List available Go template extension functions",
		Long: fmt.Sprintf(`List all available Go template extension functions, including sprig
library functions and custom scafctl-specific functions.

By default, lists all functions. Use --custom, --sprig, or --embedder to filter.

OUTPUT FORMATS:
  table     Table view with key information (default)
  json      Full function information as JSON
  yaml      Full function information as YAML
  quiet     Suppress output (exit code only)

Examples:
  # List all Go template functions
  %[1]s get template functions

  # List only custom scafctl functions
  %[1]s get template functions --custom

  # List only sprig library functions
  %[1]s get template functions --sprig

  # List only embedder-registered functions
  %[1]s get template functions --embedder

  # Output as JSON
  %[1]s get template functions -o json

  # Get details about a specific function
  %[1]s get template functions toHcl

  # Browse interactively
  %[1]s get template functions -i`, name),
		Deprecated: deprecated,
		Hidden:     hidden,
		RunE: func(cCmd *cobra.Command, args []string) error {
			ctx := settings.IntoContext(cCmd.Context(), cliParams)

			options.IOStreams = ioStreams
			options.CliParams = cliParams
			options.AppName = cliParams.BinaryName
			options.BinaryName = cliParams.BinaryName

			if len(args) > 0 {
				return options.RunGetFunction(ctx, args[0])
			}
			return options.RunListFunctions(ctx)
		},
		SilenceUsage: true,
	}

	// Add kvx output flags (-o, -i, -e, -w)
	flags.AddKvxOutputFlagsToStruct(cCmd, &options.KvxOutputFlags)

	// Filter flags
	cCmd.Flags().BoolVar(&options.Custom, "custom", false, fmt.Sprintf("Show only custom %s functions", cliParams.BinaryName))
	cCmd.Flags().BoolVar(&options.Sprig, "sprig", false, "Show only sprig library functions")
	cCmd.Flags().BoolVar(&options.Embedder, "embedder", false, "Show only embedder-registered functions")
	cCmd.Flags().StringVarP(&options.Search, "search", "s", "", "Search functions by name or description")

	return cCmd
}

// getFunctions returns the appropriate function list based on flags
func (o *Options) getFunctions() gotmpl.ExtFunctionList {
	allFn := gotmplext.All
	customFn := gotmplext.Custom
	sprigFn := gotmplext.Sprig
	embedderFn := gotmpl.RegisteredFuncs

	// Allow test injection
	if o.allFn != nil {
		allFn = o.allFn
	}
	if o.customFn != nil {
		customFn = o.customFn
	}
	if o.sprigFn != nil {
		sprigFn = o.sprigFn
	}
	if o.embedderFn != nil {
		embedderFn = o.embedderFn
	}

	switch {
	case o.Custom:
		return customFn()
	case o.Sprig:
		return sprigFn()
	case o.Embedder:
		return embedderFn()
	default:
		return gotmpl.CombinedFuncs(allFn(), embedderFn())
	}
}

// RunListFunctions lists all Go template extension functions
func (o *Options) RunListFunctions(ctx context.Context) error {
	if o.BinaryName == "" {
		o.BinaryName = settings.CliBinaryName
	}

	funcs := o.getFunctions()

	// Apply search filter
	if o.Search != "" {
		funcs = filterBySearch(funcs, o.Search)
		if len(funcs) == 0 {
			err := fmt.Errorf("no Go template functions matching %q found", o.Search)
			if w := writer.FromContext(ctx); w != nil {
				w.Errorf("%v", err)
			}
			return exitcode.WithCode(err, exitcode.FileNotFound)
		}
	}

	// Interactive mode
	if o.Interactive {
		if o.IOStreams == nil || o.IOStreams.Out == nil || !kvx.IsTerminal(o.IOStreams.Out) {
			err := kvx.ErrNonInteractive
			if w := writer.FromContext(ctx); w != nil {
				w.Errorf("%v", err)
			}
			return exitcode.WithCode(err, exitcode.InvalidInput)
		}
	}

	if o.Where != "" {
		filtered, err := kvx.FilterSliceWhere(o.Where, funcs, func(fn gotmpl.ExtFunction) any {
			return gotmplFunctionFilterMap(fn)
		})
		if err != nil {
			return err
		}
		funcs = filtered
	}

	// Full data for structured formats, tree, expression, and interactive TUI
	format, _ := kvx.ParseOutputFormat(o.Output)
	return o.writeOutputWithWhereCleared(ctx, o.buildListPayload(funcs, format))
}

func (o *Options) buildListPayload(funcs gotmpl.ExtFunctionList, format kvx.OutputFormat) any {
	// Every interactive route (including -i with -e or -o tree) needs both the
	// normalized empty-field defaults for CEL predicates (description, source,
	// links, examples) and the enriched card fields (defaulted source,
	// exampleCode) expected by gotmplfunction_schema.json.
	if o.Interactive {
		output := make([]map[string]any, 0, len(funcs))
		for i := range funcs {
			item := gotmplFunctionFilterMap(funcs[i])
			enrichFunctionCardFields(item, &funcs[i])
			output = append(output, item)
		}
		return output
	}

	if format == kvx.OutputFormatCard && o.Expression == "" {
		output := make([]map[string]any, 0, len(funcs))
		for i := range funcs {
			output = append(output, buildFunctionCardData(&funcs[i]))
		}
		return output
	}

	if kvx.IsStructuredFormat(format) || kvx.IsDiagramFormat(format) || o.Expression != "" {
		return gotmpldetail.BuildFunctionList(funcs)
	}

	// Table-friendly summary for auto/table/quiet
	summaries := make([]FunctionSummary, 0, len(funcs))
	for _, fn := range funcs {
		summaries = append(summaries, FunctionSummary{
			Name:        fn.Name,
			Description: fn.Description,
			Custom:      fn.Custom,
			Source:      fn.Source,
		})
	}
	return summaries
}

// RunGetFunction gets details about a specific function
func (o *Options) RunGetFunction(ctx context.Context, name string) error {
	funcs := o.getFunctions()

	// Find the function by name (case-insensitive)
	var found *gotmpl.ExtFunction
	for i := range funcs {
		if strings.EqualFold(funcs[i].Name, name) {
			found = &funcs[i]
			break
		}
	}

	if found == nil {
		err := fmt.Errorf("go template function %q not found", name)
		if w := writer.FromContext(ctx); w != nil {
			w.Errorf("%v", err)
		}
		return exitcode.WithCode(err, exitcode.FileNotFound)
	}

	// Default: custom formatted view unless any kvx flag was passed
	if !flags.ShouldUseKvx(&o.KvxOutputFlags) {
		return o.printFunctionDetail(ctx, found)
	}

	return o.writeOutput(ctx, o.buildDetailPayload(found))
}

func (o *Options) buildDetailPayload(fn *gotmpl.ExtFunction) map[string]any {
	format, _ := kvx.ParseOutputFormat(o.Output)
	if o.Interactive || (format == kvx.OutputFormatCard && o.Expression == "") {
		return buildFunctionCardData(fn)
	}
	return gotmpldetail.BuildFunctionDetail(fn)
}

// printFunctionDetail renders a theme-aware, NoColor-safe kvx detail card for a Go template function.
func (o *Options) printFunctionDetail(ctx context.Context, fn *gotmpl.ExtFunction) error {
	w := writer.FromContext(ctx)
	if w == nil {
		return nil
	}

	ds, err := parsedGotmplFunctionDisplaySchema()
	if err != nil {
		return fmt.Errorf("failed to parse template function display schema: %w", err)
	}

	card, err := kvx.RenderCard(buildFunctionCardData(fn), tui.TableOptions{
		Schema:  ds,
		NoColor: kvx.ShouldDisableColor(w),
	})
	if err != nil {
		return fmt.Errorf("failed to render template function detail card: %w", err)
	}

	w.Plain(card)
	return nil
}

func buildFunctionCardData(fn *gotmpl.ExtFunction) map[string]any {
	m := gotmpldetail.BuildFunctionDetail(fn)
	enrichFunctionCardFields(m, fn)
	return m
}

func enrichFunctionCardFields(m map[string]any, fn *gotmpl.ExtFunction) {
	if _, ok := m["source"]; !ok || fn.Source == "" {
		if fn.Custom {
			m["source"] = "custom"
		} else {
			m["source"] = "sprig"
		}
	}
	if codeBlocks := formatGotmplExamples(fn.Examples); len(codeBlocks) > 0 {
		m["exampleCode"] = codeBlocks
	}
}

func gotmplFunctionFilterMap(fn gotmpl.ExtFunction) map[string]any {
	m := gotmpldetail.BuildFunctionDetail(&fn)
	if _, ok := m["description"]; !ok {
		m["description"] = ""
	}
	if _, ok := m["source"]; !ok {
		m["source"] = fn.Source
	}
	if _, ok := m["links"]; !ok {
		m["links"] = []string{}
	}
	if _, ok := m["examples"]; !ok {
		m["examples"] = []any{}
	}
	return m
}

func formatGotmplExamples(examples []gotmpl.Example) []string {
	if len(examples) == 0 {
		return nil
	}
	blocks := make([]string, 0, len(examples))
	for _, ex := range examples {
		var lines []string
		if ex.Description != "" {
			lines = append(lines, "# "+ex.Description)
		}
		if ex.Template != "" {
			lines = append(lines, ex.Template)
		}
		if len(lines) > 0 {
			blocks = append(blocks, strings.Join(lines, "\n"))
		}
	}
	return blocks
}

// writeOutput writes the output using kvx
func (o *Options) writeOutput(ctx context.Context, data any) error {
	bin := o.BinaryName
	if bin == "" {
		bin = settings.CliBinaryName
	}
	noColor := o.CliParams != nil && o.CliParams.NoColor
	format, _ := kvx.ParseOutputFormat(o.Output)
	hints := map[string]tui.ColumnHint{
		"name":        {DisplayName: "Name", MaxWidth: 48, Priority: 20, Required: true},
		"description": {DisplayName: "Description", MaxWidth: 36, Priority: 10, Flex: true},
	}
	if !o.Interactive && format != kvx.OutputFormatCard {
		hints["source"] = tui.ColumnHint{Hidden: true}
		hints["custom"] = tui.ColumnHint{Hidden: true}
		hints["functionNames"] = tui.ColumnHint{Hidden: true}
		hints["links"] = tui.ColumnHint{Hidden: true}
		hints["examples"] = tui.ColumnHint{Hidden: true}
		hints["exampleCode"] = tui.ColumnHint{Hidden: true}
	}
	kvxOpts := flags.ToKvxOutputOptions(&o.KvxOutputFlags,
		kvx.WithOutputContext(ctx),
		kvx.WithOutputNoColor(noColor),
		kvx.WithOutputAppName(bin+" get template functions"),
		kvx.WithIOStreams(o.IOStreams),
		kvx.WithOutputDisplaySchemaJSON(gotmplFunctionSchemaJSON),
		kvx.WithOutputColumnOrder([]string{"name", "description"}),
		kvx.WithOutputColumnHints(hints),
	)

	return kvxOpts.Write(data)
}

func (o *Options) writeOutputWithWhereCleared(ctx context.Context, data any) error {
	savedWhere := o.Where
	o.Where = ""
	defer func() { o.Where = savedWhere }()
	return o.writeOutput(ctx, data)
}

// filterBySearch filters functions by substring match on name or description.
func filterBySearch(funcs gotmpl.ExtFunctionList, query string) gotmpl.ExtFunctionList {
	q := strings.ToLower(query)
	filtered := make(gotmpl.ExtFunctionList, 0, len(funcs))
	for _, fn := range funcs {
		if strings.Contains(strings.ToLower(fn.Name), q) ||
			strings.Contains(strings.ToLower(fn.Description), q) {
			filtered = append(filtered, fn)
		}
	}
	return filtered
}
