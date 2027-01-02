// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package run

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"strings"

	"github.com/oakwood-commons/kvx/pkg/tui"
	"github.com/oakwood-commons/scafctl/pkg/action"
	cmdflags "github.com/oakwood-commons/scafctl/pkg/cmd/flags"
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	provdetail "github.com/oakwood-commons/scafctl/pkg/provider/detail"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/solution/inspect"
	"github.com/oakwood-commons/scafctl/pkg/solution/load"
	"github.com/oakwood-commons/scafctl/pkg/solution/prepare"
	"github.com/oakwood-commons/scafctl/pkg/solution/source"
	"github.com/oakwood-commons/scafctl/pkg/terminal/kvx"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
)

//go:embed action_list_schema.json
var actionListSchemaJSON []byte

// runList loads the solution metadata/spec directly without preparing plugins,
// running resolvers, or creating output directories, and renders the workflow's
// regular actions via kvx.
func (o *ActionOptions) runList(ctx context.Context) error {
	if o.DryRun {
		return o.exitWithCode(ctx, fmt.Errorf("--list cannot be combined with --dry-run"), exitcode.InvalidInput)
	}
	if len(o.ResolverParams) > 0 || len(o.DynamicArgs) > 0 {
		return o.exitWithCode(ctx, fmt.Errorf("--list does not accept resolver parameters"), exitcode.InvalidInput)
	}
	if err := cmdflags.ValidateKvxOutputFormat(o.Output); err != nil {
		return o.exitWithCode(ctx, err, exitcode.InvalidInput)
	}
	if o.Output == string(kvx.OutputFormatTest) {
		return o.exitWithCode(ctx,
			fmt.Errorf("output format %q is not supported with --list", kvx.OutputFormatTest),
			exitcode.InvalidInput)
	}

	invPrefix := settings.InvocationPrefix(o.BinaryName, settings.CommandPrefixFromContext(ctx))
	explicitSource, err := o.resolveExplicitSource(invPrefix+" run action", o.Names)
	if err != nil {
		return o.exitWithCode(ctx, err, exitcode.InvalidInput)
	}

	loader := o.newSolutionLoader(ctx)
	sel, err := loader.Select(ctx, explicitSource, o.Names, load.ArgsAreNames, o.sourceOptions()...)
	if err != nil {
		// Under ArgsAreNames, unambiguous source refs in args[0] (URL, remote ref,
		// versioned name) are selected before discovery. If discovery failed with
		// ErrNoSolutionFound while positional args were supplied, those args are
		// bare action names, which --list rejects regardless of CWD contents.
		if errors.Is(err, load.ErrNoSolutionFound) && len(o.Names) > 0 {
			return o.exitWithCode(ctx,
				fmt.Errorf("--list does not accept action names (got: %s)", strings.Join(o.Names, ", ")),
				exitcode.InvalidInput)
		}
		return o.exitWithCode(ctx, err, prepare.ErrorExitCode(err))
	}
	if len(sel.Args) > 0 {
		return o.exitWithCode(ctx,
			fmt.Errorf("--list does not accept action names (got: %s)", strings.Join(sel.Args, ", ")),
			exitcode.InvalidInput)
	}

	load.ReportSource(ctx, sel.Source)
	ms, err := loader.SelectionLoader(sel).Load(ctx, sel.Source)
	if err != nil {
		return o.exitWithCode(ctx, err, prepare.ErrorExitCode(err))
	}
	load.ReportDiscovery(ctx, ms)

	sol := ms.Solution
	cmdOpts := o.usageCommandOptions(sel.Source)
	if projectRoot := sel.DiscoveredProjectRoot(); projectRoot != "" {
		cmdOpts = append(cmdOpts, inspect.WithCwd(projectRoot))
	}
	if ms.Served != nil && ms.Served.Version != nil {
		cmdOpts = append(cmdOpts, inspect.WithResolvedVersion(ms.Served.Version.String()))
	}
	entries := inspect.BuildActionList(ctx, sol, sel.Source.Ref, invPrefix, cmdOpts...)
	outputOpts := o.actionListOutputOptions(ctx)

	if len(entries) == 0 && !o.Interactive && o.Expression == "" && o.Where == "" &&
		!kvx.IsStructuredFormat(outputOpts.Format) && !kvx.IsQuietFormat(outputOpts.Format) {
		if w := writer.FromContext(ctx); w != nil {
			warnEmptyActionList(w, sol, sel.Source.Ref, invPrefix, cmdOpts)
		}
		return nil
	}

	if err := outputOpts.Write(entries); err != nil {
		return o.exitWithCode(ctx, err, exitcode.InvalidInput)
	}
	return nil
}

func warnEmptyActionList(w *writer.Writer, sol *solution.Solution, rawPath, binaryName string, cmdOpts []inspect.RunCommandOption) {
	if w == nil {
		return
	}
	hasNonNilActions := false
	if sol != nil && sol.Spec.HasWorkflow() && sol.Spec.Workflow != nil {
		for _, act := range sol.Spec.Workflow.Actions {
			if act != nil {
				hasNonNilActions = true
				break
			}
		}
	}
	binName := binaryName
	if binName == "" {
		binName = settings.CliBinaryName
	}
	usageOpts := append(append([]inspect.RunCommandOption(nil), cmdOpts...), inspect.WithIncludeInternal(true))
	usageCmd := provdetail.SanitizeCommandText(
		inspect.BuildUsageCommand(sol, rawPath, binName, usageOpts...),
	)
	solName := ""
	if sol != nil {
		solName = provdetail.SanitizeInlineText(sol.Metadata.Name)
	}
	switch {
	case hasNonNilActions && solName != "":
		w.WarnStderrf("No public actions defined in solution %q; to include internal actions, run: %s", solName, usageCmd)
	case hasNonNilActions:
		w.WarnStderrf("No public actions defined in solution; to include internal actions, run: %s", usageCmd)
	case solName != "":
		w.WarnStderrf("No actions defined in solution %q.", solName)
	default:
		w.WarnStderr("No actions defined in solution.")
	}
}

// usageCommandOptions translates the selected source's catalog, version, and
// pre-release flags into RunCommandOptions so generated commands target the
// exact same solution selector.
func (o *sharedResolverOptions) usageCommandOptions(src source.Classification) []inspect.RunCommandOption {
	var opts []inspect.RunCommandOption
	if src.Catalog != "" {
		opts = append(opts, inspect.WithCatalog(src.Catalog))
	}
	if src.Version != "" {
		opts = append(opts, inspect.WithVersionConstraint(src.Version))
	}
	if o.PreRelease {
		opts = append(opts, inspect.WithPreRelease(true))
	}
	return opts
}

// resolveAvailableActions returns the workflow's displayable ActionUsage entries
// (falling back to include internal actions when all actions are internal) and
// their sanitized names for human-facing diagnostics.
func (o *sharedResolverOptions) resolveAvailableActions(
	ctx context.Context,
	binaryName string,
	sol *solution.Solution,
	src source.Classification,
) ([]inspect.ActionUsage, []string) {
	var actions []inspect.ActionUsage
	invPrefix := settings.InvocationPrefix(binaryName, settings.CommandPrefixFromContext(ctx))
	opts := o.usageCommandOptions(src)
	if usage, err := inspect.BuildUsage(ctx, sol, src.Ref, invPrefix, opts...); err == nil {
		actions = usage.Actions
	}
	if len(actions) == 0 {
		fallbackOpts := append(append([]inspect.RunCommandOption(nil), opts...), inspect.WithIncludeInternal(true))
		if usage, err := inspect.BuildUsage(ctx, sol, src.Ref, invPrefix, fallbackOpts...); err == nil {
			actions = usage.Actions
		}
	}

	actionNames := make([]string, 0, len(actions))
	for _, a := range actions {
		actionNames = append(actionNames, provdetail.SanitizeInlineText(a.Name))
	}
	if len(actionNames) == 0 && sol != nil && sol.Spec.Workflow != nil {
		for _, name := range action.VisibleActionNames(sol.Spec.Workflow.Actions, false) {
			actionNames = append(actionNames, provdetail.SanitizeInlineText(name))
		}
	}
	return actions, actionNames
}

// writeAvailableActions writes an aligned "Available actions:" block to stderr
// unless quiet output is active.
func (o *sharedResolverOptions) writeAvailableActions(ctx context.Context, actions []inspect.ActionUsage) {
	if strings.EqualFold(strings.TrimSpace(o.Output), string(kvx.OutputFormatQuiet)) ||
		(o.CliParams != nil && o.CliParams.IsQuiet) {
		return
	}
	w := writer.FromContext(ctx)
	if w == nil || w.IsQuiet() || len(actions) == 0 {
		return
	}
	w.PlainStderr("Available actions:")
	for _, line := range inspect.FormatAvailableActions(actions) {
		w.PlainStderr(line)
	}
}

func formatNoDefaultActionsMessage(selectionHint string, actionNames []string, futureError bool) string {
	msg := fmt.Sprintf("no default actions; %s: %s", selectionHint, strings.Join(actionNames, ", "))
	if futureError {
		msg += " (this will become an error in a later release)"
	}
	return msg
}

// actionListOutputOptions builds the kvx output configuration for 'run action --list'.
func (o *ActionOptions) actionListOutputOptions(ctx context.Context) *kvx.OutputOptions {
	noColor := o.CliParams != nil && o.CliParams.NoColor
	return cmdflags.ToKvxOutputOptions(&o.KvxOutputFlags,
		kvx.WithIOStreams(o.IOStreams),
		kvx.WithOutputContext(ctx),
		kvx.WithOutputNoColor(noColor),
		kvx.WithOutputAppName(o.BinaryName+" run action"),
		kvx.WithOutputDisplaySchemaJSON(actionListSchemaJSON),
		kvx.WithOutputColumnOrder([]string{"name", "alias", "default", "description"}),
		kvx.WithOutputColumnHints(map[string]tui.ColumnHint{
			"name":        {MaxWidth: 24, Priority: 10},
			"alias":       {MaxWidth: 12, Priority: 8},
			"default":     {MaxWidth: 7, Priority: 7},
			"description": {MaxWidth: 36, Priority: 6, Flex: true},
			"command":     {Hidden: true},
		}),
	)
}
