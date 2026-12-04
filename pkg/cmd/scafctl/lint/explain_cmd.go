// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package lint

import (
	"context"
	"fmt"

	"github.com/oakwood-commons/scafctl/pkg/cmd/flags"
	validatecmd "github.com/oakwood-commons/scafctl/pkg/cmd/scafctl/validate"
	"github.com/oakwood-commons/scafctl/pkg/cmdinfo"
	"github.com/oakwood-commons/scafctl/pkg/logger"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/spf13/cobra"
)

// RuleOptions holds options for the deprecated 'lint rule' and 'lint explain' command shims.
type RuleOptions struct {
	BinaryName     string
	IOStreams      *terminal.IOStreams
	CliParams      *settings.Run
	KvxOutputFlags flags.KvxOutputFlags
}

// CommandRule creates the hidden, deprecated 'lint rule <rule-name>' command shim
// forwarding to 'validate rules <rule-name>'.
func CommandRule(cliParams *settings.Run, ioStreams *terminal.IOStreams, _ string) *cobra.Command {
	return newRuleCommand(cliParams, ioStreams, "rule <rule-name>")
}

// CommandExplainRuleDeprecated creates the hidden, deprecated 'lint explain <rule-name>'
// alias forwarding to 'validate rules <rule-name>'.
func CommandExplainRuleDeprecated(cliParams *settings.Run, ioStreams *terminal.IOStreams, _ string) *cobra.Command {
	return newRuleCommand(cliParams, ioStreams, "explain <rule-name>")
}

func newRuleCommand(cliParams *settings.Run, ioStreams *terminal.IOStreams, use string) *cobra.Command {
	opts := &RuleOptions{}
	bin := resolveBin(cliParams)
	invPrefix := resolveInvocationPrefix(cliParams)
	deprecatedMsg := fmt.Sprintf("use '%s validate rules <rule-name>' instead", invPrefix)

	cCmd := &cobra.Command{
		Use:    use,
		Short:  fmt.Sprintf("Explain a validation rule in detail (deprecated: use '%s validate rules <rule-name>')", invPrefix),
		Hidden: true,
		Annotations: map[string]string{
			cmdinfo.DeprecationAnnotationKey: deprecatedMsg,
		},
		Long: fmt.Sprintf(`Show detailed information about a specific validation rule, including
its severity, category, description, why it matters, how to fix it,
and examples that would trigger it.

Deprecated: use '%[1]s validate rules <rule-name>' instead.

Examples:
  # Explain a rule
  %[1]s validate rules missing-description

  # Explain with JSON output
  %[1]s validate rules unknown-provider-input -o json`, invPrefix),
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			emitDeprecationNotice(cmd, cliParams, ioStreams, opts.KvxOutputFlags.Output, deprecatedMsg)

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

			opts.IOStreams = ioStreams
			opts.CliParams = cliParams
			opts.BinaryName = bin
			opts.KvxOutputFlags.AppName = invPrefix

			return opts.Run(ctx, args[0])
		},
		SilenceUsage: true,
	}

	flags.AddKvxOutputFlagsToStruct(cCmd, &opts.KvxOutputFlags)

	return cCmd
}

// Run delegates single-rule detail rendering to validate.RulesOptions.RunDetail.
func (o *RuleOptions) Run(ctx context.Context, ruleName string) error {
	bin := o.BinaryName
	if bin == "" {
		bin = resolveBin(o.CliParams)
	}
	var cmdPrefix []string
	if o.CliParams != nil {
		cmdPrefix = o.CliParams.CommandPrefix
	}
	invPrefix := settings.InvocationPrefix(bin, cmdPrefix)
	delegate := &validatecmd.RulesOptions{
		BinaryName:     bin,
		AppNamePrefix:  invPrefix + " lint rule",
		IOStreams:      o.IOStreams,
		CliParams:      o.CliParams,
		KvxOutputFlags: o.KvxOutputFlags,
	}
	return delegate.RunDetail(ctx, ruleName)
}
