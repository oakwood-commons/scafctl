// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package lint

import (
	"context"
	"fmt"
	"strings"

	"github.com/MakeNowJust/heredoc/v2"
	"github.com/oakwood-commons/scafctl/pkg/cmd/flags"
	validatecmd "github.com/oakwood-commons/scafctl/pkg/cmd/scafctl/validate"
	"github.com/oakwood-commons/scafctl/pkg/cmdinfo"
	"github.com/oakwood-commons/scafctl/pkg/logger"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/spf13/cobra"
)

// RulesOptions holds options for the deprecated 'lint rules' command shim.
type RulesOptions struct {
	IOStreams      *terminal.IOStreams
	CliParams      *settings.Run
	KvxOutputFlags flags.KvxOutputFlags
	Severity       string
	Category       string
}

// CommandRules creates the hidden, deprecated 'lint rules' command shim forwarding
// to 'validate rules [rule-name]'.
func CommandRules(cliParams *settings.Run, ioStreams *terminal.IOStreams, _ string) *cobra.Command {
	opts := &RulesOptions{}
	bin := resolveBin(cliParams)
	invPrefix := resolveInvocationPrefix(cliParams)
	deprecatedMsg := fmt.Sprintf("use '%s validate rules' instead", invPrefix)

	cCmd := &cobra.Command{
		Use:     "rules [rule-name]",
		Aliases: []string{"r"},
		Short:   fmt.Sprintf("List validation rules (deprecated: use '%s validate rules')", invPrefix),
		Hidden:  true,
		Annotations: map[string]string{
			cmdinfo.DeprecationAnnotationKey: deprecatedMsg,
		},
		Long: strings.ReplaceAll(heredoc.Doc(`
			List all validation rules or explain a specific rule.

			Deprecated: use 'scafctl validate rules' instead.

			Examples:
			  # List all rules
			  scafctl validate rules

			  # Show only error-level rules
			  scafctl validate rules --severity error

			  # Filter by category
			  scafctl validate rules --category naming
		`), settings.CliBinaryName, invPrefix),
		Args: cobra.MaximumNArgs(1),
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
			opts.KvxOutputFlags.AppName = invPrefix

			if len(args) == 1 {
				delegate := &validatecmd.RulesOptions{
					BinaryName:     bin,
					AppNamePrefix:  invPrefix + " lint rules",
					IOStreams:      ioStreams,
					CliParams:      cliParams,
					KvxOutputFlags: opts.KvxOutputFlags,
				}
				return delegate.RunDetail(ctx, args[0])
			}
			return opts.Run(ctx)
		},
		SilenceUsage: true,
	}

	flags.AddKvxOutputFlagsToStruct(cCmd, &opts.KvxOutputFlags)
	cCmd.Flags().StringVar(&opts.Severity, "severity", "", "Filter by severity: error, warning, info")
	cCmd.Flags().StringVar(&opts.Category, "category", "", "Filter by category")

	return cCmd
}

// Run delegates rule listing to validate.RulesOptions.RunList.
func (o *RulesOptions) Run(ctx context.Context) error {
	bin := resolveBin(o.CliParams)
	invPrefix := resolveInvocationPrefix(o.CliParams)
	delegate := &validatecmd.RulesOptions{
		BinaryName:     bin,
		AppNamePrefix:  invPrefix + " lint rules",
		IOStreams:      o.IOStreams,
		CliParams:      o.CliParams,
		KvxOutputFlags: o.KvxOutputFlags,
		Severity:       o.Severity,
		Category:       o.Category,
	}
	return delegate.RunList(ctx)
}
