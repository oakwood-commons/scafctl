// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package celfunction

import (
	"context"
	_ "embed"
	"fmt"
	"strings"

	"github.com/oakwood-commons/kvx/pkg/tui"
	"github.com/oakwood-commons/scafctl/pkg/celexp"
	celdetail "github.com/oakwood-commons/scafctl/pkg/celexp/detail"
	"github.com/oakwood-commons/scafctl/pkg/celexp/ext"
	"github.com/oakwood-commons/scafctl/pkg/cmd/flags"
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/kvx"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/spf13/cobra"
)

//go:embed celfunction_schema.json
var celFunctionSchemaJSON []byte

// FunctionSummary is the table-friendly output for function listing.
type FunctionSummary struct {
	Name        string `json:"name" yaml:"name" required:"true"`
	Description string `json:"description" yaml:"description"`
	Functions   string `json:"functions" yaml:"functions"`
	Custom      bool   `json:"custom" yaml:"custom"`
}

// Options holds configuration for the get cel functions command
type Options struct {
	BinaryName string
	IOStreams  *terminal.IOStreams
	CliParams  *settings.Run

	// kvx output integration
	flags.KvxOutputFlags

	// Filter options
	Custom  bool   // Show only custom (scafctl-specific) functions
	BuiltIn bool   // Show only built-in (cel-go) functions
	Search  string // Search functions by name or description

	// For dependency injection in tests
	allFn     func() celexp.ExtFunctionList
	customFn  func() celexp.ExtFunctionList
	builtInFn func() celexp.ExtFunctionList
}

// CommandFunctions creates the canonical 'get cel function' subcommand,
// wired as a child of the 'get cel' group.
func CommandFunctions(cliParams *settings.Run, ioStreams *terminal.IOStreams, _ string) *cobra.Command {
	return newCommand(cliParams, ioStreams, "function", []string{"functions", "func", "funcs"}, "", false)
}

// CommandCelFunctionDeprecated creates the hidden, deprecated 'get cel-functions'
// leaf command. It shares the same RunE/flags as the canonical
// 'get cel functions' child via newCommand.
func CommandCelFunctionDeprecated(cliParams *settings.Run, ioStreams *terminal.IOStreams, _ string) *cobra.Command {
	name := cliParams.BinaryName
	if name == "" {
		name = settings.CliBinaryName
	}
	deprecated := fmt.Sprintf(`use "%s get cel functions" instead`, name)
	return newCommand(cliParams, ioStreams, "cel-functions", []string{"cel-funcs", "cf"}, deprecated, true)
}

// newCommand is the shared builder for both the canonical 'get cel functions'
// child and the deprecated 'get cel-functions' leaf. Both forms wire identical
// Options, RunE, and flags so their behavior is guaranteed to match.
func newCommand(cliParams *settings.Run, ioStreams *terminal.IOStreams, use string, aliases []string, deprecated string, hidden bool) *cobra.Command {
	options := &Options{}

	name := cliParams.BinaryName
	if name == "" {
		name = settings.CliBinaryName
	}

	cCmd := &cobra.Command{
		Use:     use,
		Aliases: aliases,
		Short:   "List available CEL extension functions",
		Long: fmt.Sprintf(`List all available CEL extension functions, including built-in cel-go
extensions and custom scafctl-specific functions.

By default, lists all functions. Use --custom or --builtin to filter.

OUTPUT FORMATS:
  table     Table view with key information (default)
  json      Full function information as JSON
  yaml      Full function information as YAML
  quiet     Suppress output (exit code only)

Examples:
  # List all CEL functions
  %[1]s get cel functions

  # List only custom scafctl functions
  %[1]s get cel functions --custom

  # List only built-in cel-go functions
  %[1]s get cel functions --builtin

  # Output as JSON
  %[1]s get cel functions -o json

  # Get details about a specific function
  %[1]s get cel functions map.merge

  # Browse interactively
  %[1]s get cel functions -i`, name),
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
	cCmd.Flags().BoolVar(&options.BuiltIn, "builtin", false, "Show only built-in cel-go functions")
	cCmd.Flags().StringVarP(&options.Search, "search", "s", "", "Search functions by name or description")

	return cCmd
}

// getFunctions returns the appropriate function list based on flags
func (o *Options) getFunctions() celexp.ExtFunctionList {
	allFn := ext.All
	customFn := ext.Custom
	builtInFn := ext.BuiltIn

	// Allow test injection
	if o.allFn != nil {
		allFn = o.allFn
	}
	if o.customFn != nil {
		customFn = o.customFn
	}
	if o.builtInFn != nil {
		builtInFn = o.builtInFn
	}

	switch {
	case o.Custom:
		return customFn()
	case o.BuiltIn:
		return builtInFn()
	default:
		return allFn()
	}
}

// RunListFunctions lists all CEL extension functions
func (o *Options) RunListFunctions(ctx context.Context) error {
	if o.BinaryName == "" {
		o.BinaryName = settings.CliBinaryName
	}

	funcs := o.getFunctions()

	// Populate function names via CEL env introspection
	if err := ext.SetFunctionNames(funcs); err != nil {
		if w := writer.FromContext(ctx); w != nil {
			w.Warningf("could not resolve function names: %v", err)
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

	// Apply search filter
	if o.Search != "" {
		funcs = filterBySearch(funcs, o.Search)
		if len(funcs) == 0 {
			err := fmt.Errorf("no CEL functions matching %q found", o.Search)
			if w := writer.FromContext(ctx); w != nil {
				w.Errorf("%v", err)
			}
			return exitcode.WithCode(err, exitcode.FileNotFound)
		}
	}

	if o.Where != "" {
		filtered, err := kvx.FilterSliceWhere(o.Where, funcs, func(fn celexp.ExtFunction) any {
			return celFunctionFilterMap(fn)
		})
		if err != nil {
			return err
		}
		funcs = filtered
	}

	format, _ := kvx.ParseOutputFormat(o.Output)
	if o.Expression != "" && !kvx.IsStructuredFormat(format) {
		maps := make([]map[string]any, len(funcs))
		for i, fn := range funcs {
			maps[i] = celFunctionFilterMap(fn)
		}
		return o.writeOutputWithWhereCleared(ctx, maps)
	}

	// Full data for structured formats, tree, and interactive TUI
	if kvx.IsStructuredFormat(format) || format == kvx.OutputFormatTree || o.Interactive {
		output := celdetail.BuildFunctionList(funcs)
		return o.writeOutputWithWhereCleared(ctx, output)
	}

	// Table-friendly summary for auto/table/quiet
	summaries := make([]FunctionSummary, 0, len(funcs))
	for _, fn := range funcs {
		summaries = append(summaries, FunctionSummary{
			Name:        fn.Name,
			Description: fn.Description,
			Functions:   strings.Join(fn.FunctionNames, ", "),
			Custom:      fn.Custom,
		})
	}
	return o.writeOutputWithWhereCleared(ctx, summaries)
}

// RunGetFunction gets details about a specific function
func (o *Options) RunGetFunction(ctx context.Context, name string) error {
	funcs := o.getFunctions()

	// Populate function names
	if err := ext.SetFunctionNames(funcs); err != nil {
		if w := writer.FromContext(ctx); w != nil {
			w.Warningf("could not resolve function names: %v", err)
		}
	}

	// Find the function by name (case-insensitive)
	var found *celexp.ExtFunction
	for i := range funcs {
		if strings.EqualFold(funcs[i].Name, name) {
			found = &funcs[i]
			break
		}
	}

	if found == nil {
		err := fmt.Errorf("CEL function %q not found", name)
		if w := writer.FromContext(ctx); w != nil {
			w.Errorf("%v", err)
		}
		return exitcode.WithCode(err, exitcode.FileNotFound)
	}

	// Default: custom formatted view unless any kvx flag was passed
	if !flags.ShouldUseKvx(&o.KvxOutputFlags) {
		return o.printFunctionDetail(ctx, found)
	}

	output := celdetail.BuildFunctionDetail(found)
	return o.writeOutput(ctx, output)
}

// printFunctionDetail prints a nicely formatted function detail view
func (o *Options) printFunctionDetail(ctx context.Context, fn *celexp.ExtFunction) error {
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
		w.Plainf(" %s", tagStyle("built-in"))
	}
	w.Plainln("")

	// Description
	if fn.Description != "" {
		w.Plainln("")
		w.Plainln(keyStyle("Description:"))
		w.Plainlnf("  %s", fn.Description)
	}

	// Function names
	if len(fn.FunctionNames) > 0 {
		w.Plainln("")
		w.Plainln(keyStyle("Functions:"))
		for _, name := range fn.FunctionNames {
			w.Plainlnf("  %s", name)
		}
	}

	// Examples
	if len(fn.Examples) > 0 {
		w.Plainln("")
		w.Plainln(keyStyle("Examples:"))
		for _, ex := range fn.Examples {
			if ex.Description != "" {
				w.Plainlnf("  %s", dimStyle(ex.Description))
			}
			if ex.Expression != "" {
				w.Plainlnf("    %s", ex.Expression)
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
		kvx.WithOutputAppName(bin+" get cel functions"),
		kvx.WithIOStreams(o.IOStreams),
		kvx.WithOutputDisplaySchemaJSON(celFunctionSchemaJSON),
		kvx.WithOutputColumnOrder([]string{"name", "functions", "description"}),
		kvx.WithOutputColumnHints(map[string]tui.ColumnHint{
			"name":          {MaxWidth: 22, Priority: 10},
			"functions":     {MaxWidth: 28, Priority: 8},
			"description":   {MaxWidth: 32, Priority: 6, Flex: true},
			"custom":        {Hidden: true},
			"functionNames": {Hidden: true},
			"subFunctions":  {Hidden: true},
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

func celFunctionFilterMap(fn celexp.ExtFunction) map[string]any {
	m := celdetail.BuildFunctionDetail(&fn)
	if _, ok := m["description"]; !ok {
		m["description"] = ""
	}
	if _, ok := m["functionNames"]; !ok {
		m["functionNames"] = []string{}
	}
	if _, ok := m["links"]; !ok {
		m["links"] = []string{}
	}
	if _, ok := m["examples"]; !ok {
		m["examples"] = []any{}
	}
	m["functions"] = strings.Join(fn.FunctionNames, ", ")
	return m
}

// filterBySearch filters functions by substring match on name, description,
// or function names. This enables CLI discoverability of individual functions
// within groups (e.g., searching "base64" finds the "encoders" group).
func filterBySearch(funcs celexp.ExtFunctionList, query string) celexp.ExtFunctionList {
	q := strings.ToLower(query)
	filtered := make(celexp.ExtFunctionList, 0, len(funcs))
	for _, fn := range funcs {
		if strings.Contains(strings.ToLower(fn.Name), q) ||
			strings.Contains(strings.ToLower(fn.Description), q) {
			filtered = append(filtered, fn)
			continue
		}
		for _, name := range fn.FunctionNames {
			if strings.Contains(strings.ToLower(name), q) {
				filtered = append(filtered, fn)
				break
			}
		}
	}
	return filtered
}
