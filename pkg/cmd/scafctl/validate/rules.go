// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package validate

import (
	"context"
	_ "embed"
	"fmt"
	"strings"

	"github.com/MakeNowJust/heredoc/v2"
	"github.com/oakwood-commons/kvx/pkg/tui"
	"github.com/oakwood-commons/scafctl/pkg/cmd/flags"
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	pkglint "github.com/oakwood-commons/scafctl/pkg/lint"
	"github.com/oakwood-commons/scafctl/pkg/logger"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/kvx"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/spf13/cobra"
)

//go:embed validate_rules_schema.json
var validateRulesSchemaJSON []byte

//go:embed validate_explain_schema.json
var validateExplainSchemaJSON []byte

// RulesOptions holds configuration for listing or explaining validation rules.
type RulesOptions struct {
	BinaryName     string
	AppNamePrefix  string
	IOStreams      *terminal.IOStreams
	CliParams      *settings.Run
	KvxOutputFlags flags.KvxOutputFlags
	Severity       string
	Category       string
}

func (o *RulesOptions) resolveInvocationPrefix() string {
	bin := o.BinaryName
	var cmdPrefix []string
	if o.CliParams != nil {
		if bin == "" && o.CliParams.BinaryName != "" {
			bin = o.CliParams.BinaryName
		}
		cmdPrefix = o.CliParams.CommandPrefix
	}
	if bin == "" {
		bin = settings.CliBinaryName
	}
	return settings.InvocationPrefix(bin, cmdPrefix)
}

// CommandValidateRules creates the 'validate rules [rule-name]' subcommand.
// With 0 arguments it lists all validation rules (optionally filtered by
// --severity and --category); with 1 argument it explains that rule in detail.
func CommandValidateRules(cliParams *settings.Run, ioStreams *terminal.IOStreams, _ string) *cobra.Command {
	opts := &RulesOptions{}

	bin := settings.CliBinaryName
	var cmdPrefix []string
	if cliParams != nil {
		if cliParams.BinaryName != "" {
			bin = cliParams.BinaryName
		}
		cmdPrefix = cliParams.CommandPrefix
	}
	invPrefix := settings.InvocationPrefix(bin, cmdPrefix)

	cCmd := &cobra.Command{
		Use:     "rules [rule-name]",
		Aliases: []string{"rule", "r"},
		Short:   "List validation rules or explain a specific rule in detail",
		Long: strings.ReplaceAll(heredoc.Doc(`
			Inspect the validation rules that scafctl checks on solutions.

			Without arguments, lists all rules ordered by severity (error, warning, info)
			and name. Use --severity and --category to filter the list, or -i for the
			interactive TUI explorer.

			With a rule name argument, shows full details for that rule: severity,
			category, description, why it matters, how to fix it, and examples.

			Examples:
			  # List all validation rules
			  scafctl validate rules

			  # Show only error-level rules
			  scafctl validate rules --severity error

			  # Filter rules by category
			  scafctl validate rules --category naming

			  # Explain a single rule in detail
			  scafctl validate rules missing-description

			  # Singular alias also works
			  scafctl validate rule unknown-provider-input -o json
		`), settings.CliBinaryName, invPrefix),
		Args: cobra.MaximumNArgs(1),
		ValidArgsFunction: func(_ *cobra.Command, args []string, _ string) ([]string, cobra.ShellCompDirective) {
			if len(args) > 0 {
				return nil, cobra.ShellCompDirectiveNoFileComp
			}
			rules := pkglint.ListRules()
			names := make([]string, 0, len(rules))
			for _, r := range rules {
				names = append(names, r.Rule+"\t"+r.Description)
			}
			return names, cobra.ShellCompDirectiveNoFileComp
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			baseCtx := context.Background()
			if cmd != nil && cmd.Context() != nil {
				baseCtx = cmd.Context()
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

			opts.BinaryName = bin
			opts.IOStreams = ioStreams
			opts.CliParams = cliParams
			opts.KvxOutputFlags.AppName = invPrefix
			opts.AppNamePrefix = invPrefix + " validate rules"

			if len(args) == 1 {
				return opts.RunDetail(ctx, args[0])
			}
			return opts.RunList(ctx)
		},
		SilenceUsage: true,
	}

	flags.AddKvxOutputFlagsToStruct(cCmd, &opts.KvxOutputFlags)
	cCmd.Flags().StringVar(&opts.Severity, "severity", "", "Filter by severity: error, warning, info")
	cCmd.Flags().StringVar(&opts.Category, "category", "", "Filter by category")

	return cCmd
}

var rulesColumnHints = map[string]tui.ColumnHint{
	"rule":        {MaxWidth: 25, Priority: 10, DisplayName: "Rule"},
	"severity":    {MaxWidth: 8, Priority: 9, DisplayName: "Severity"},
	"category":    {MaxWidth: 15, Priority: 8, DisplayName: "Category"},
	"description": {MaxWidth: 30, DisplayName: "Description", Flex: true},
	"fixable":     {Hidden: true},
}

var explainColumnOrder = []string{"rule", "severity", "category", "description", "why", "fix", "examples"}

// RunList lists all validation rules matching the configured severity and category filters.
func (o *RulesOptions) RunList(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	w := writer.FromContext(ctx)
	if w == nil {
		return fmt.Errorf("writer not initialized in context")
	}

	invPrefix := o.resolveInvocationPrefix()
	appName := o.AppNamePrefix
	if appName == "" {
		appName = invPrefix + " validate rules"
	}
	noColor := false
	if o.CliParams != nil {
		noColor = o.CliParams.NoColor
	}

	rules := pkglint.ListRules()

	if o.Severity != "" {
		severity := strings.ToLower(o.Severity)
		filtered := make([]pkglint.RuleMeta, 0, len(rules))
		for _, r := range rules {
			if strings.EqualFold(r.Severity, severity) {
				filtered = append(filtered, r)
			}
		}
		rules = filtered
	}

	if o.Category != "" {
		category := strings.ToLower(o.Category)
		filtered := make([]pkglint.RuleMeta, 0, len(rules))
		for _, r := range rules {
			if strings.EqualFold(r.Category, category) {
				filtered = append(filtered, r)
			}
		}
		rules = filtered
	}

	outputOpts := flags.ToKvxOutputOptions(&o.KvxOutputFlags,
		kvx.WithIOStreams(o.IOStreams),
		kvx.WithOutputContext(ctx),
		kvx.WithOutputNoColor(noColor),
		kvx.WithOutputAppName(appName),
		kvx.WithOutputDisplaySchemaJSON(validateRulesSchemaJSON),
		kvx.WithOutputColumnOrder([]string{"rule", "severity", "category", "description"}),
		kvx.WithOutputColumnHints(rulesColumnHints),
	)

	if len(rules) == 0 {
		if outputOpts.Format == kvx.OutputFormatQuiet {
			return nil
		}
		if kvx.IsStructuredFormat(outputOpts.Format) || outputOpts.Format == kvx.OutputFormatTest {
			return outputOpts.Write([]pkglint.RuleMeta{})
		}
		w.WarnStderrf("No rules match the specified filters.")
		return nil
	}

	if kvx.IsStructuredFormat(outputOpts.Format) {
		return outputOpts.Write(rules)
	}
	if o.KvxOutputFlags.Interactive {
		return outputOpts.Write(projectRulesInteractive(rules))
	}
	return outputOpts.Write(projectRules(rules))
}

// NonInteractiveDetailOutputOptions builds the kvx OutputOptions for structured
// and non-interactive visual rule detail rendering. Uses WithOutputDisplaySchemaJSON
// so visual output renders the unwrapped x-kvx-detail card while structured formats
// (json/yaml) continue emitting the raw RuleMeta document.
func (o *RulesOptions) NonInteractiveDetailOutputOptions(ctx context.Context) *kvx.OutputOptions {
	if ctx == nil {
		ctx = context.Background()
	}
	invPrefix := o.resolveInvocationPrefix()
	appName := o.AppNamePrefix
	if appName == "" {
		appName = invPrefix + " validate rules"
	}
	noColor := false
	if o.CliParams != nil {
		noColor = o.CliParams.NoColor
	}

	return flags.ToKvxOutputOptions(&o.KvxOutputFlags,
		kvx.WithIOStreams(o.IOStreams),
		kvx.WithOutputContext(ctx),
		kvx.WithOutputNoColor(noColor),
		kvx.WithOutputAppName(appName),
		kvx.WithOutputDisplaySchemaJSON(validateExplainSchemaJSON),
		kvx.WithOutputColumnOrder(explainColumnOrder),
		kvx.WithOutputColumnHints(map[string]tui.ColumnHint{
			"fixable": {Hidden: true},
		}),
	)
}

// RunDetail renders detailed metadata, rationale, remediation, and examples for a single rule.
func (o *RulesOptions) RunDetail(ctx context.Context, ruleName string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	invPrefix := o.resolveInvocationPrefix()

	w := writer.FromContext(ctx)
	if w == nil {
		return fmt.Errorf("writer not initialized in context")
	}

	rule, found := pkglint.GetRule(ruleName)
	if !found {
		hintCmd := invPrefix + " validate rules"
		err := fmt.Errorf("unknown rule %q; run '%s' to see available rules", ruleName, hintCmd)
		w.WriteError(err)
		return exitcode.WithCode(err, exitcode.InvalidInput)
	}

	outputOpts := o.NonInteractiveDetailOutputOptions(ctx)
	if kvx.IsStructuredFormat(outputOpts.Format) {
		return outputOpts.Write(rule)
	}

	if o.KvxOutputFlags.Interactive {
		appName := o.AppNamePrefix
		if appName == "" {
			appName = invPrefix + " validate rules"
		}
		noColor := false
		if o.CliParams != nil {
			noColor = o.CliParams.NoColor
		}
		interactiveOpts := flags.ToKvxOutputOptions(&o.KvxOutputFlags,
			kvx.WithIOStreams(o.IOStreams),
			kvx.WithOutputContext(ctx),
			kvx.WithOutputNoColor(noColor),
			kvx.WithOutputAppName(appName),
			kvx.WithOutputDisplaySchemaJSON(validateRulesSchemaJSON),
		)
		return interactiveOpts.Write([]any{ProjectRule(rule)})
	}

	return outputOpts.Write(ProjectRule(rule))
}

// ProjectRule converts a RuleMeta to a map omitting empty optional prose fields for visual rendering.
func ProjectRule(rule pkglint.RuleMeta) map[string]any {
	m := map[string]any{
		"rule":        rule.Rule,
		"severity":    rule.Severity,
		"category":    rule.Category,
		"description": rule.Description,
		"fixable":     rule.Fixable,
	}
	if rule.Why != "" {
		m["why"] = rule.Why
	}
	if rule.Fix != "" {
		m["fix"] = rule.Fix
	}
	if len(rule.Examples) > 0 {
		m["examples"] = strings.Join(rule.Examples, "\n---\n")
	}
	return m
}

func projectRulesInteractive(rules []pkglint.RuleMeta) []any {
	rows := make([]any, len(rules))
	for i, r := range rules {
		rows[i] = ProjectRule(r)
	}
	return rows
}

func projectRules(rules []pkglint.RuleMeta) []any {
	rows := make([]any, len(rules))
	for i, r := range rules {
		rows[i] = map[string]any{
			"rule":        r.Rule,
			"severity":    r.Severity,
			"category":    r.Category,
			"description": r.Description,
			"fixable":     r.Fixable,
		}
	}
	return rows
}
