// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package gotmplfunction

import (
	"context"
	_ "embed"
	"fmt"
	"strings"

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
		if !kvx.IsTerminal(o.IOStreams.Out) {
			err := fmt.Errorf("interactive mode requires a terminal")
			if w := writer.FromContext(ctx); w != nil {
				w.Errorf("%v", err)
			}
			return exitcode.WithCode(err, exitcode.InvalidInput)
		}
	}

	if o.Where != "" {
		filtered, err := kvx.FilterSliceWhere(o.Where, funcs, func(fn gotmpl.ExtFunction) any {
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
		})
		if err != nil {
			return err
		}
		funcs = filtered
	}

	// Full data for structured formats, tree, expression, and interactive TUI
	format, _ := kvx.ParseOutputFormat(o.Output)
	if kvx.IsStructuredFormat(format) || format == kvx.OutputFormatTree || o.Interactive || o.Expression != "" {
		output := gotmpldetail.BuildFunctionList(funcs)
		return o.writeOutputWithWhereCleared(ctx, output)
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
	return o.writeOutputWithWhereCleared(ctx, summaries)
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

	output := gotmpldetail.BuildFunctionDetail(found)
	return o.writeOutput(ctx, output)
}

// printFunctionDetail prints a nicely formatted function detail view
func (o *Options) printFunctionDetail(ctx context.Context, fn *gotmpl.ExtFunction) error {
	w := writer.FromContext(ctx)
	if w == nil {
		return nil
	}
	noColor := w.NoColor()

	keyStyle := func(s string) string {
		if noColor {
			return s
		}
		return "\033[1;94m" + s + "\033[0m"
	}
	dimStyle := func(s string) string {
		if noColor {
			return s
		}
		return "\033[2m" + s + "\033[0m"
	}
	tagStyle := func(s string) string {
		if noColor {
			return "[" + s + "]"
		}
		return "\033[38;5;85;48;5;235m " + s + " \033[0m"
	}

	// Name and type
	w.Plainf("%s %s", keyStyle("Name:"), fn.Name)
	if fn.Custom {
		w.Plainf(" %s", tagStyle("custom"))
	} else {
		w.Plainf(" %s", tagStyle("sprig"))
	}
	w.Plainln("")

	// Description
	if fn.Description != "" {
		w.Plainln("")
		w.Plainln(keyStyle("Description:"))
		w.Plainlnf("  %s", fn.Description)
	}

	// Examples
	if len(fn.Examples) > 0 {
		w.Plainln("")
		w.Plainln(keyStyle("Examples:"))
		for _, ex := range fn.Examples {
			if ex.Description != "" {
				w.Plainlnf("  %s", dimStyle(ex.Description))
			}
			if ex.Template != "" {
				w.Plainlnf("    %s", ex.Template)
			}
		}
	}

	// Links
	if len(fn.Links) > 0 {
		w.Plainln("")
		w.Plainln(keyStyle("Links:"))
		for _, link := range fn.Links {
			w.Plainlnf("  %s", link)
		}
	}

	return nil
}

// writeOutput writes the output using kvx
func (o *Options) writeOutput(ctx context.Context, data any) error {
	bin := o.BinaryName
	if bin == "" {
		bin = settings.CliBinaryName
	}
	noColor := o.CliParams != nil && o.CliParams.NoColor
	kvxOpts := flags.ToKvxOutputOptions(&o.KvxOutputFlags,
		kvx.WithOutputContext(ctx),
		kvx.WithOutputNoColor(noColor),
		kvx.WithOutputAppName(bin+" get template functions"),
		kvx.WithIOStreams(o.IOStreams),
		kvx.WithOutputDisplaySchemaJSON(gotmplFunctionSchemaJSON),
		kvx.WithOutputColumnOrder([]string{"name", "description"}),
		kvx.WithOutputColumnHints(map[string]tui.ColumnHint{
			"name":          {MaxWidth: 24, Priority: 10},
			"description":   {MaxWidth: 50, Priority: 8, Flex: true},
			"source":        {Hidden: true},
			"custom":        {Hidden: true},
			"functionNames": {Hidden: true},
			"links":         {Hidden: true},
			"examples":      {Hidden: true},
		}),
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
