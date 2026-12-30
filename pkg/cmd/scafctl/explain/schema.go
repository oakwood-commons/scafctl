// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package explain

import (
	"context"
	_ "embed"
	"fmt"
	"maps"
	"sort"
	"strings"

	"github.com/oakwood-commons/kvx/pkg/tui"
	"github.com/oakwood-commons/scafctl/pkg/cmd/cmdutil"
	"github.com/oakwood-commons/scafctl/pkg/cmd/flags"
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/schema"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/shellquote"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/kvx"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/spf13/cobra"
)

const (
	defaultStructuredDepth   = 2
	recursiveStructuredDepth = 10
)

//go:embed explain_schema.json
var explainSchemaJSON []byte

var explainColumnOrder = []string{"name", "type", "required", "description"}

var explainColumnHints = map[string]tui.ColumnHint{
	"name":                  {MaxWidth: 24, Priority: 10},
	"type":                  {MaxWidth: 22, Priority: 9},
	"required":              {MaxWidth: 8, Priority: 8},
	"description":           {MaxWidth: 30, Priority: 7, Flex: true},
	"goName":                {Hidden: true},
	"kind":                  {Hidden: true},
	"deprecated":            {Hidden: true},
	"deprecatedReplacement": {Hidden: true},
	"deprecatedMessage":     {Hidden: true},
	"example":               {Hidden: true},
	"default":               {Hidden: true},
	"pattern":               {Hidden: true},
	"patternDescription":    {Hidden: true},
	"format":                {Hidden: true},
	"minLength":             {Hidden: true},
	"maxLength":             {Hidden: true},
	"minimum":               {Hidden: true},
	"maximum":               {Hidden: true},
	"minItems":              {Hidden: true},
	"maxItems":              {Hidden: true},
	"enum":                  {Hidden: true},
	"omitempty":             {Hidden: true},
	"elemType":              {Hidden: true},
	"keyType":               {Hidden: true},
	"isPointer":             {Hidden: true},
	"fields":                {Hidden: true},
}

// SchemaOptions holds configuration for the explain schema command.
type SchemaOptions struct {
	IOStreams *terminal.IOStreams
	CliParams *settings.Run

	flags.KvxOutputFlags

	// Recursive shows all nested fields at full depth.
	Recursive bool
}

// CommandSchema creates the 'explain <kind>' subcommand for schema browsing.
func CommandSchema(cliParams *settings.Run, ioStreams *terminal.IOStreams, _ string) *cobra.Command {
	binName := resolveExplainBinaryName(cliParams)
	options := &SchemaOptions{
		KvxOutputFlags: flags.KvxOutputFlags{AppName: binName + " explain"},
	}

	// Get available kinds for documentation
	reg, err := schema.GetGlobalRegistry()
	var kindNames []string
	if err == nil {
		kindNames = reg.Names()
	}
	sort.Strings(kindNames)

	cCmd := &cobra.Command{
		Use:   "<kind> [field.path]",
		Short: "Explain the schema for a resource kind",
		Long: strings.ReplaceAll(fmt.Sprintf(`Show detailed schema documentation for a resource kind.

This command displays the struct definition, field types, validation rules,
and documentation extracted from Go struct tags. Use it to understand what
fields are available and their constraints.

AVAILABLE KINDS:
  %s

FIELD PATH:
  Use dot notation or space-separated arguments to drill into nested fields:
    scafctl explain provider.schema
    scafctl explain solution.metadata
    scafctl explain action.retry
    scafctl explain action retry

OUTPUT:
  - Field name and type
  - Required/optional status
  - Validation constraints (minLength, maxLength, pattern, etc.)
  - Field description from documentation
  - Example values

Examples:
  # Show the full Provider Descriptor schema
  scafctl explain provider

  # Drill into the schema field
  scafctl explain provider.schema

  # Show Action schema with all nested fields
  scafctl explain action --recursive

  # Emit structured JSON or filter fields with CEL
  scafctl explain solution -o json
  scafctl explain action.retry -e '_.fields.map(f, f.name)'`, strings.Join(kindNames, ", ")), settings.CliBinaryName, binName),
		Args: cobra.MinimumNArgs(1),
		RunE: func(cCmd *cobra.Command, args []string) error {
			ctx := settings.IntoContext(cCmd.Context(), cliParams)
			options.IOStreams = ioStreams
			options.CliParams = cliParams
			options.FormatExplicit = cCmd.Flags().Changed("output")
			options.AppName = resolveExplainBinaryName(cliParams) + " explain"
			return options.Run(ctx, args)
		},
		ValidArgsFunction: func(_ *cobra.Command, args []string, toComplete string) ([]string, cobra.ShellCompDirective) {
			if len(args) == 0 {
				kinds, err := schema.ListKinds()
				if err != nil {
					return nil, cobra.ShellCompDirectiveNoFileComp
				}
				var completions []string
				for _, kind := range kinds {
					if strings.HasPrefix(strings.ToLower(kind.Name), strings.ToLower(toComplete)) {
						completions = append(completions, kind.Name)
					}
				}
				return completions, cobra.ShellCompDirectiveNoFileComp
			}
			return nil, cobra.ShellCompDirectiveNoFileComp
		},
		SilenceUsage: true,
	}

	cCmd.Flags().BoolVarP(&options.Recursive, "recursive", "R", false, "Show all nested fields at maximum depth")
	flags.AddKvxOutputFlagsToStruct(cCmd, &options.KvxOutputFlags)

	return cCmd
}

// Run executes the explain schema command.
func (o *SchemaOptions) Run(ctx context.Context, args []string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := flags.ValidateKvxOutputFormat(o.Output); err != nil {
		return exitcode.WithCode(err, exitcode.InvalidInput)
	}

	w := writer.FromContext(ctx)
	if w == nil {
		params := o.CliParams
		if params == nil {
			params = settings.NewCliParams()
		}
		w = writer.New(o.IOStreams, params)
	}

	// Parse the kind and optional field path (dot notation and/or trailing args).
	parts := strings.SplitN(args[0], ".", 2)
	kindName := parts[0]

	var fieldPath string
	if len(parts) > 1 {
		fieldPath = parts[1]
	}
	if len(args) > 1 {
		tail := strings.Join(args[1:], ".")
		if fieldPath != "" {
			fieldPath = fieldPath + "." + tail
		} else {
			fieldPath = tail
		}
	}

	// Look up the kind
	kindDef, err := schema.GetKind(kindName)
	if err != nil {
		reg, regErr := schema.GetGlobalRegistry()
		var availableKinds string
		if regErr == nil {
			availableKinds = strings.Join(reg.Names(), ", ")
		}
		err = fmt.Errorf("unknown kind %q. Available kinds: %s", kindName, availableKinds)
		w.Errorf("%v", err)
		return exitcode.WithCode(err, exitcode.InvalidInput)
	}

	var fieldInfo *schema.FieldInfo
	if fieldPath != "" {
		fieldInfo, err = schema.IntrospectField(kindDef.TypeInstance, fieldPath)
		if err != nil {
			err = fmt.Errorf("cannot find field %q in %s: %w", fieldPath, kindDef.Name, err)
			w.Errorf("%v", err)
			kindLower := strings.ToLower(kindDef.Name)
			if (kindLower == "provider" || kindLower == "solution") &&
				len(parts) == 1 && len(args) == 2 && args[1] != "" && !strings.Contains(args[1], ".") {
				errWriter := w.Clone(writer.WithHumanToStderr())
				errWriter.Sublinef("To inspect a specific %s, run: %s get %s %s",
					kindLower, o.resolveInvocationPrefix(ctx), kindLower, shellquote.Quote(args[1]))
			}
			return exitcode.WithCode(err, exitcode.InvalidInput)
		}
	}

	kvxOpts, renderData, err := o.prepareExplainRender(ctx, kindDef, fieldInfo)
	if err != nil {
		w.Errorf("%v", err)
		return exitcode.WithCode(err, exitcode.InvalidInput)
	}

	isQuiet := (o.CliParams != nil && o.CliParams.IsQuiet) || (w != nil && w.IsQuiet())
	if !isQuiet || kvx.IsStructuredFormat(kvxOpts.Format) || kvxOpts.Expression != "" {
		if err := cmdutil.WriteKvxResult(kvxOpts, renderData); err != nil {
			w.Errorf("%v", err)
			return exitcode.WithCode(err, exitcode.GeneralError)
		}
	}
	return nil
}

func (o *SchemaOptions) resolveInvocationPrefix(ctx context.Context) string {
	bin := resolveExplainBinaryName(o.CliParams)
	if o.CliParams == nil || o.CliParams.BinaryName == "" {
		if ctxBin := settings.BinaryNameFromContext(ctx); ctxBin != "" {
			bin = ctxBin
		}
	}
	var cmdPrefix []string
	if o.CliParams != nil && len(o.CliParams.CommandPrefix) > 0 {
		cmdPrefix = o.CliParams.CommandPrefix
	} else {
		cmdPrefix = settings.CommandPrefixFromContext(ctx)
	}
	return settings.InvocationPrefix(bin, cmdPrefix)
}

// shouldUseExplainCard reports whether the explain output renders through the
// x-kvx-detail Resource Schema card (default auto or explicit -o card, including
// plain -i and -i -o card, without a CEL expression). Explicit non-auto/non-card
// formats such as -i -o tree or -i -o table bypass the card schema and formatting.
func (o *SchemaOptions) shouldUseExplainCard() bool {
	if o.Expression != "" {
		return false
	}
	parsedFmt, _ := kvx.ParseOutputFormat(o.Output)
	return kvx.IsAutoFormat(parsedFmt) || parsedFmt == kvx.OutputFormatCard
}

// prepareExplainRender builds the kvx OutputOptions and formatted or raw schema
// payload for a resolved kind or field.
func (o *SchemaOptions) prepareExplainRender(ctx context.Context, kindDef *schema.KindDefinition, fieldInfo *schema.FieldInfo) (*kvx.OutputOptions, map[string]any, error) {
	appName := o.AppName
	if appName == "" {
		appName = resolveExplainBinaryName(o.CliParams) + " explain"
	}
	noColor := o.CliParams != nil && o.CliParams.NoColor
	parsedFmt, _ := kvx.ParseOutputFormat(o.Output)
	isCard := o.shouldUseExplainCard()

	kvxOptionList := []kvx.OutputOption{
		kvx.WithIOStreams(o.IOStreams),
		kvx.WithOutputContext(ctx),
		kvx.WithOutputNoColor(noColor),
		kvx.WithOutputAppName(appName),
	}
	if isCard {
		kvxOptionList = append(kvxOptionList, kvx.WithOutputDisplaySchemaJSON(explainSchemaJSON))
	}
	if !kvx.IsAutoFormat(parsedFmt) && parsedFmt != kvx.OutputFormatCard && !o.Interactive && o.Expression == "" {
		kvxOptionList = append(kvxOptionList,
			kvx.WithOutputColumnOrder(explainColumnOrder),
			kvx.WithOutputColumnHints(explainColumnHints),
			kvx.WithOutputColumnarMode(tui.ColumnarModeAlways),
		)
	}
	kvxOpts := flags.ToKvxOutputOptions(&o.KvxOutputFlags, kvxOptionList...)

	maxDepth := defaultStructuredDepth
	if isCard && !o.Recursive && !kvxOpts.Interactive && kvxOpts.Where == "" {
		maxDepth = 1
	}
	if o.Recursive || kvxOpts.Interactive {
		maxDepth = recursiveStructuredDepth
	}
	var data map[string]any
	if fieldInfo == nil {
		data = kindDef.TypeInfo.ToMap(kindDef.Name, maxDepth)
	} else {
		// Ensure direct child fields of the drilled-into field are always included.
		fieldDepth := maxDepth
		if fieldDepth < 1 {
			fieldDepth = 1
		}
		data = fieldInfo.ToMap(fieldDepth)
	}

	if kvxOpts.Where != "" {
		if rawFields, ok := data["fields"].([]any); ok {
			filtered, filterErr := kvx.FilterSliceWhere(kvxOpts.Where, rawFields, nil)
			if filterErr != nil {
				return nil, nil, filterErr
			}
			data["fields"] = filtered
			kvxOpts.Where = ""
		}
	}

	renderData := data
	if isCard {
		renderData = formatExplainCardData(data)
	}
	return kvxOpts, renderData, nil
}

// formatExplainCardData adapts boolean flags (required, deprecated) and child
// deprecation replacement notes on an explain object and its nested fields for
// human x-kvx-detail card rendering while leaving structured output (-o json|yaml),
// tabular/tree formats, and CEL expressions untouched.
func formatExplainCardData(raw map[string]any) map[string]any {
	return formatExplainCardNode(raw, false)
}

func formatExplainCardNode(raw map[string]any, isChild bool) map[string]any {
	view := maps.Clone(raw)
	if req, ok := view["required"].(bool); ok {
		if req {
			view["requiredLabel"] = "required"
		} else {
			delete(view, "required")
		}
	}
	if dep, ok := view["deprecated"].(bool); ok {
		if dep {
			view["deprecatedLabel"] = "DEPRECATED"
			if isChild {
				if repl, _ := view["deprecatedReplacement"].(string); repl != "" {
					desc, _ := view["description"].(string)
					hint := "(use " + repl + ")"
					if !strings.Contains(desc, hint) {
						if desc != "" {
							view["description"] = hint + " " + desc
						} else {
							view["description"] = hint
						}
					}
				}
			}
		} else {
			delete(view, "deprecated")
		}
	}
	if rawFields, ok := view["fields"].([]any); ok {
		out := make([]any, len(rawFields))
		for i, elem := range rawFields {
			fm, ok := elem.(map[string]any)
			if !ok {
				out[i] = elem
				continue
			}
			out[i] = formatExplainCardNode(fm, true)
		}
		view["fields"] = out
	}
	return view
}
