// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

// Package lint provides hidden, deprecated compatibility shims forwarding to
// pkg/cmd/scafctl/validate while keeping exported domain type aliases intact.
package lint

import (
	"context"
	"fmt"
	"strings"

	"github.com/MakeNowJust/heredoc/v2"
	"github.com/oakwood-commons/scafctl/pkg/cmd/flags"
	validatecmd "github.com/oakwood-commons/scafctl/pkg/cmd/scafctl/validate"
	"github.com/oakwood-commons/scafctl/pkg/cmd/scafctl/validate/render"
	"github.com/oakwood-commons/scafctl/pkg/cmdinfo"
	pkglint "github.com/oakwood-commons/scafctl/pkg/lint"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/spf13/cobra"
)

// Type aliases re-exporting from pkg/lint and pkg/cmd/scafctl/validate for backward compatibility.
type (
	SeverityLevel    = pkglint.SeverityLevel
	Finding          = pkglint.Finding
	Result           = pkglint.Result
	BatchResult      = pkglint.BatchResult
	BatchFileSummary = pkglint.BatchFileSummary
	Options          = validatecmd.SolutionOptions
)

// Severity constant re-exports.
const (
	SeverityError   = pkglint.SeverityError
	SeverityWarning = pkglint.SeverityWarning
	SeverityInfo    = pkglint.SeverityInfo
)

type providerLookup interface {
	DescriptorLookup() provider.DescriptorLookup
	Get(name string) (provider.Provider, bool)
	Has(name string) bool
}

// Solution delegates to pkg/lint.Solution.
func Solution(sol *solution.Solution, filePath string, registry providerLookup, opts ...pkglint.Option) *Result {
	return pkglint.Solution(sol, filePath, registry, opts...)
}

// FilterBySeverity delegates to pkg/lint.FilterBySeverity.
func FilterBySeverity(result *Result, minSeverity string) *Result {
	return pkglint.FilterBySeverity(result, minSeverity)
}

// RenderResult delegates to pkg/cmd/scafctl/validate/render.Result.
func RenderResult(
	ctx context.Context,
	result *Result,
	appName string,
	ioStreams *terminal.IOStreams,
	outputFlags flags.KvxOutputFlags,
	noColor bool,
) error {
	return render.Result(ctx, result, appName, ioStreams, outputFlags, noColor)
}

// RenderBatchResult delegates to pkg/cmd/scafctl/validate/render.BatchResult.
func RenderBatchResult(
	ctx context.Context,
	batch *BatchResult,
	appName string,
	ioStreams *terminal.IOStreams,
	outputFlags flags.KvxOutputFlags,
	noColor bool,
) error {
	return render.BatchResult(ctx, batch, appName, ioStreams, outputFlags, noColor)
}

// CommandLint creates the hidden, deprecated 'lint' command shim forwarding to
// 'validate' handlers while emitting a compatibility warning on stderr.
func CommandLint(cliParams *settings.Run, ioStreams *terminal.IOStreams, path string) *cobra.Command {
	options := &Options{
		CliParams:  cliParams,
		IOStreams:  ioStreams,
		Subcommand: "lint",
	}

	bin := resolveBin(cliParams)
	invPrefix := resolveInvocationPrefix(cliParams)
	deprecatedMsg := fmt.Sprintf("use '%s validate' instead", invPrefix)
	baseRunE := validatecmd.NewSolutionRunE(options, cliParams, ioStreams)

	cmd := &cobra.Command{
		Use:     "lint [name[@version]]",
		Aliases: []string{"l", "check"},
		Short:   fmt.Sprintf("Validate a %s solution (deprecated: use '%s validate')", bin, invPrefix),
		Hidden:  true,
		Annotations: map[string]string{
			cmdinfo.DeprecationAnnotationKey: deprecatedMsg,
		},
		Long: strings.ReplaceAll(heredoc.Docf(`
			Analyze a solution file for schema conformance, potential issues, anti-patterns, and best practices.

			Deprecated: use 'scafctl validate' instead.

			%s

			  Run 'scafctl validate rules' for the full rule list with descriptions,
			  or 'scafctl validate rules <name>' to explain a single rule.
		`, pkglint.RuleSummaryText()), settings.CliBinaryName, invPrefix),
		Example: strings.ReplaceAll(heredoc.Doc(`
			# Validate a solution file
			scafctl validate -f ./solution.yaml

			# Auto-fix fixable findings
			scafctl validate -f ./solution.yaml --fix

			# Validate multiple files, directories, and globs while excluding fixtures
			scafctl validate -f actions.yaml -f examples/solutions -f "tests/**/*.yaml" --exclude "**/bad-*/**"
		`), settings.CliBinaryName, invPrefix),
		Args:    cobra.MaximumNArgs(1),
		PreRunE: validatecmd.NewSolutionPreRunE(options, cliParams, ioStreams, "lint"),
		RunE: func(cmd *cobra.Command, args []string) error {
			emitDeprecationNotice(cmd, cliParams, ioStreams, options.KvxOutputFlags.Output, deprecatedMsg)
			return baseRunE(cmd, args)
		},
		SilenceUsage: true,
	}

	validatecmd.RegisterSolutionFlags(cmd, options)

	lintPath := fmt.Sprintf("%s/%s", path, cmd.Name())
	cmd.AddCommand(CommandLintSolution(cliParams, ioStreams, lintPath))
	cmd.AddCommand(CommandRules(cliParams, ioStreams, lintPath))
	cmd.AddCommand(CommandRule(cliParams, ioStreams, lintPath))
	cmd.AddCommand(CommandExplainRuleDeprecated(cliParams, ioStreams, lintPath))

	return cmd
}

// CommandLintSolution creates the hidden, deprecated 'lint solution' subcommand shim.
func CommandLintSolution(cliParams *settings.Run, ioStreams *terminal.IOStreams, _ string) *cobra.Command {
	options := &Options{
		CliParams:  cliParams,
		IOStreams:  ioStreams,
		Subcommand: "lint solution",
	}

	bin := resolveBin(cliParams)
	invPrefix := resolveInvocationPrefix(cliParams)
	deprecatedMsg := fmt.Sprintf("use '%s validate solution' instead", invPrefix)
	baseRunE := validatecmd.NewSolutionRunE(options, cliParams, ioStreams)

	cmd := &cobra.Command{
		Use:     "solution [name[@version]]",
		Aliases: []string{"sol", "s", "solutions"},
		Short:   fmt.Sprintf("Validate a %s solution (deprecated: use '%s validate solution')", bin, invPrefix),
		Hidden:  true,
		Annotations: map[string]string{
			cmdinfo.DeprecationAnnotationKey: deprecatedMsg,
		},
		Long: strings.ReplaceAll(heredoc.Docf(`
			Analyze a solution file or catalog reference for potential issues and best practices.

			Deprecated: use 'scafctl validate solution' instead.

			%s

			  Run 'scafctl validate rules' for the full rule list with descriptions,
			  or 'scafctl validate rules <name>' to explain a single rule.
		`, pkglint.RuleSummaryText()), settings.CliBinaryName, invPrefix),
		Example: strings.ReplaceAll(heredoc.Doc(`
			# Validate a local solution file
			scafctl validate solution -f ./solution.yaml

			# Validate a catalog solution by name
			scafctl validate solution my-app@1.0.0
		`), settings.CliBinaryName, invPrefix),
		Args:    cobra.MaximumNArgs(1),
		PreRunE: validatecmd.NewSolutionPreRunE(options, cliParams, ioStreams, "lint solution"),
		RunE: func(cmd *cobra.Command, args []string) error {
			emitDeprecationNotice(cmd, cliParams, ioStreams, options.KvxOutputFlags.Output, deprecatedMsg)
			return baseRunE(cmd, args)
		},
		SilenceUsage: true,
	}

	validatecmd.RegisterSolutionFlags(cmd, options)
	return cmd
}

func resolveBin(cliParams *settings.Run) string {
	if cliParams != nil && cliParams.BinaryName != "" {
		return cliParams.BinaryName
	}
	return settings.CliBinaryName
}

func resolveInvocationPrefix(cliParams *settings.Run) string {
	bin := resolveBin(cliParams)
	if cliParams != nil {
		return settings.InvocationPrefix(bin, cliParams.CommandPrefix)
	}
	return settings.InvocationPrefix(bin, nil)
}

func emitDeprecationNotice(cmd *cobra.Command, cliParams *settings.Run, ioStreams *terminal.IOStreams, outputFormat, deprecatedMsg string) {
	if strings.EqualFold(strings.TrimSpace(outputFormat), "quiet") {
		return
	}
	called := "lint"
	var ctx context.Context
	if cmd != nil {
		if c := cmd.CalledAs(); c != "" {
			called = c
		} else if n := cmd.Name(); n != "" {
			called = n
		}
		ctx = cmd.Context()
	}

	var w *writer.Writer
	if ctx != nil {
		w = writer.FromContext(ctx)
	}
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
		w.WarnStderrf("Command %q is deprecated, %s", called, deprecatedMsg)
		return
	}
	if cmd != nil {
		cmd.PrintErrf("Command %q is deprecated, %s\n", called, deprecatedMsg)
	}
}
