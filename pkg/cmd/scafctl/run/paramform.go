// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package run

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/flags"
	"github.com/oakwood-commons/scafctl/pkg/resolver"
	"github.com/oakwood-commons/scafctl/pkg/schema/formschema"
	"github.com/oakwood-commons/scafctl/pkg/shellquote"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/solution/inspect"
	"github.com/oakwood-commons/scafctl/pkg/solution/source"
	"github.com/oakwood-commons/scafctl/pkg/terminal/kvx"
)

type runParamPromptRequest struct {
	subcommand          string
	source              source.Classification
	actionNames         []string
	resolverNames       []string
	dryRun              bool
	snapshot            bool
	snapshotFile        string
	redact              bool
	resolveAll          bool
	activeResolvers     []*resolver.Resolver
	lookup              resolver.DescriptorLookup
	allRawParams        []string
	params              map[string]any
	extraRequiredParams []string
	disableAutoPrompt   bool
	loadTimeOnly        bool
	missingOnly         bool
}

// promptMissingParams opens an interactive x-kvx-form when either
// --interactive-params is explicitly requested or required parameters are
// missing on an interactive terminal. It returns the resulting parameter map
// and whether the interactive form actually ran. When the safety gate blocks
// prompting (non-TTY, CI, --no-input, --quiet, structured output, or piped
// stdin), auto-prompting is skipped so normal resolver execution fails fast
// with its existing exit code.
func (o *sharedResolverOptions) promptMissingParams(
	ctx context.Context,
	sol *solution.Solution,
	req runParamPromptRequest,
) (map[string]any, bool, error) {
	if sol == nil || (!sol.Spec.HasResolvers() && len(req.extraRequiredParams) == 0) {
		if o.InteractiveParams {
			gate := o.paramPromptGate(req.allRawParams)
			if err := kvx.CheckPromptGate(ctx, gate); err != nil {
				return nil, false, o.exitWithCode(ctx, fmt.Errorf("--interactive-params requires an interactive terminal: %w", err), exitcode.InvalidInput)
			}
		}
		return req.params, false, nil
	}

	binName := o.resolveBinaryName(ctx, "")

	var enabledResolvers []*resolver.Resolver
	if sol.Spec.HasResolvers() {
		sourceResolvers := req.activeResolvers
		if sourceResolvers == nil {
			sourceResolvers = sol.Spec.ResolversToSlice()
		}
		enabledResolvers = inspect.FilterEnabledResolvers(sourceResolvers)
	}

	var (
		usage        *inspect.UsageInfo
		scopedParams []inspect.ParamUsage
		missingNames []string
		missingDescs map[string]string
		aliases      map[string][]string
	)

	if sol.Spec.HasResolvers() {
		// Include internal resolvers so active internal sensitive/typed parameter
		// resolvers keep their masking, type, and validation metadata; active-resolver
		// scoping is enforced via WithResolvers. When loadTimeOnly is set or
		// extraRequiredParams are present (e.g. direct __params.<key> references in
		// state.enabled / state.load.inputs outside the active action's resolvers),
		// look up full metadata from all enabled resolvers so sensitivity, types,
		// and validation constraints are never lost.
		allEnabled := inspect.FilterEnabledResolvers(sol.Spec.ResolversToSlice())
		usageOpts := []inspect.RunCommandOption{
			inspect.WithIncludeInternal(true),
			inspect.WithResolvers(enabledResolvers),
		}
		if req.lookup != nil {
			usageOpts = append(usageOpts, inspect.WithDescriptorLookup(req.lookup))
		}
		if req.activeResolvers == nil && len(req.actionNames) == 1 {
			usageOpts = append(usageOpts, inspect.WithAction(req.actionNames[0]))
		}

		var err error
		usage, err = inspect.BuildUsage(ctx, sol, req.source.Ref, binName, usageOpts...)
		if err != nil {
			// Best-effort usage extraction: do not block execution when not explicitly requested.
			if o.InteractiveParams && !req.missingOnly {
				return nil, false, o.exitWithCode(ctx, fmt.Errorf("failed to build interactive parameter form: %w", err), exitcode.GeneralError)
			}
			return req.params, false, nil
		}
		scopedParams = usage.Params
		missingNames, missingDescs = inspect.MissingParameters(ctx, enabledResolvers, req.params)

		aliasResolvers := enabledResolvers
		fullParams := scopedParams
		if len(req.extraRequiredParams) > 0 {
			aliasResolvers = allEnabled
			if len(allEnabled) > len(enabledResolvers) {
				allUsageOpts := []inspect.RunCommandOption{
					inspect.WithIncludeInternal(true),
					inspect.WithResolvers(allEnabled),
				}
				if req.lookup != nil {
					allUsageOpts = append(allUsageOpts, inspect.WithDescriptorLookup(req.lookup))
				}
				if fullUsage, fullErr := inspect.BuildUsage(ctx, sol, req.source.Ref, binName, allUsageOpts...); fullErr == nil && fullUsage != nil {
					fullParams = fullUsage.Params
				}
			}
		}
		aliases = inspect.ParameterAliases(ctx, aliasResolvers, req.params)
		if len(req.extraRequiredParams) > 0 {
			scopedParams = formschema.EnrichMissingParamMetadata(scopedParams, fullParams, req.extraRequiredParams, aliases)
		}
	}

	missingNames, scopedParams = formschema.MergeExtraRequiredParams(missingNames, missingDescs, scopedParams, req.extraRequiredParams, req.params)
	if req.loadTimeOnly {
		// Before loading existing state, prompt strictly for missing load-time
		// inputs so untouched defaults of non-load-time parameters cannot
		// overwrite saved state values during MergeParameters.
		missingSet := make(map[string]struct{}, len(missingNames))
		for _, m := range missingNames {
			missingSet[m] = struct{}{}
		}
		loadOnlyParams := make([]inspect.ParamUsage, 0, len(missingNames))
		for _, p := range scopedParams {
			if _, needed := missingSet[p.Name]; needed {
				loadOnlyParams = append(loadOnlyParams, p)
			}
		}
		scopedParams = loadOnlyParams
	}

	explicitInteractive := o.InteractiveParams && !req.loadTimeOnly && !req.missingOnly
	if !explicitInteractive && (req.disableAutoPrompt || len(missingNames) == 0) {
		return req.params, false, nil
	}

	gate := o.paramPromptGate(req.allRawParams)
	if explicitInteractive {
		if gateErr := kvx.CheckPromptGate(ctx, gate); gateErr != nil {
			return nil, false, o.exitWithCode(ctx, fmt.Errorf("--interactive-params requires an interactive terminal: %w", gateErr), exitcode.InvalidInput)
		}
		if len(scopedParams) == 0 {
			return req.params, false, nil
		}
	} else if !kvx.CanPrompt(ctx, gate) {
		return req.params, false, nil
	}

	title := ""
	target := ""
	if usage != nil {
		title = usage.DisplayName
		if title == "" {
			title = usage.Name
		}
		target = usage.Name
	}
	if title == "" {
		title = sol.Metadata.DisplayName
		if title == "" {
			title = sol.Metadata.Name
		}
		target = sol.Metadata.Name
	}
	if title == "" {
		title = "Solution Parameters"
	} else {
		title += " Parameters"
	}

	desc := "Provide parameter values and press Ctrl+S to run (y to copy command)."
	if len(missingNames) > 0 && !o.InteractiveParams {
		desc = fmt.Sprintf("Missing required parameter(s): %s. Press Ctrl+S to run or Esc to cancel.", strings.Join(missingNames, ", "))
	}

	dialect := shellquote.DetectDialect()
	cmdPrefix := buildRunCommandPrefixWithDialect(binName, req, dialect)
	schemaJSON, err := formschema.BuildRunFormSchema(scopedParams, formschema.RunFormOptions{
		Title:           title,
		Description:     desc,
		Target:          target,
		CommandPrefix:   cmdPrefix,
		ShellDialect:    string(dialect),
		MissingRequired: missingNames,
	})
	if err != nil {
		return nil, false, o.exitWithCode(ctx, fmt.Errorf("failed to build parameter form schema: %w", err), exitcode.GeneralError)
	}

	initialValues, aliasUsed := formschema.PrepareInitialFormValuesWithAliases(req.params, scopedParams, aliases)

	res, err := kvx.RunPromptForm(ctx, kvx.FormRunOptions{
		Gate:          gate,
		AppName:       binName + " " + req.subcommand,
		InitialValues: initialValues,
		SchemaJSON:    schemaJSON,
		NoColor:       o.CliParams != nil && o.CliParams.NoColor,
		ShellDialect:  dialect,
	})
	if err != nil {
		if errors.Is(err, kvx.ErrCancelled) {
			return nil, false, o.exitWithCode(ctx, err, exitcode.Interrupted)
		}
		return nil, false, o.exitWithCode(ctx, fmt.Errorf("interactive parameter form failed: %w", err), exitcode.GeneralError)
	}
	if res == nil || !res.Submitted {
		return nil, false, o.exitWithCode(ctx, kvx.ErrCancelled, exitcode.Interrupted)
	}

	merged, mErr := formschema.MergeFormValuesValidated(req.params, res.Values, scopedParams, aliasUsed)
	if mErr != nil {
		return nil, false, o.exitWithCode(ctx, mErr, exitcode.InvalidInput)
	}
	return merged, true, nil
}

func (o *sharedResolverOptions) paramPromptGate(allRawParams []string) kvx.PromptGateOptions {
	parsedFmt, _ := kvx.ParseOutputFormat(o.Output)
	stdinConsumed := o.File == "-" || flags.ContainsStdinRef(allRawParams)
	return kvx.PromptGateOptions{
		IOStreams:     o.IOStreams,
		CliParams:     o.CliParams,
		OutputFormat:  parsedFmt,
		StdinConsumed: stdinConsumed,
	}
}

func buildRunCommandPrefix(binaryName string, req runParamPromptRequest) string {
	return buildRunCommandPrefixWithDialect(binaryName, req, shellquote.DialectAuto)
}

func buildRunCommandPrefixWithDialect(binaryName string, req runParamPromptRequest, dialect shellquote.Dialect) string {
	quote := func(s string) string {
		return shellQuoteArgWithDialect(s, dialect)
	}
	parts := []string{quote(binaryName), req.subcommand}
	src := req.source
	if src.Ref != "" && src.Ref != "-" {
		switch src.Kind {
		case source.KindLocalFile, source.KindAutoDiscover, source.KindUnknown:
			parts = append(parts, "-f", quote(src.Ref))
		case source.KindStdin:
			// stdin source is never re-emitted as a file flag
		case source.KindURL, source.KindRemoteRef, source.KindCatalogQualified, source.KindBareName:
			if req.subcommand == "run resolver" || req.subcommand == "validate resolver" {
				parts = append(parts, "-s", quote(src.Ref))
			} else {
				parts = append(parts, quote(src.Ref))
			}
		}
	}
	if src.Catalog != "" {
		parts = append(parts, "--catalog", quote(src.Catalog))
	}
	if src.Version != "" {
		parts = append(parts, "--version", quote(src.Version))
	}
	if req.dryRun {
		parts = append(parts, "--dry-run")
	}
	if req.snapshot {
		parts = append(parts, "--snapshot")
		if req.snapshotFile != "" {
			parts = append(parts, "--snapshot-file", quote(req.snapshotFile))
		}
		if req.redact {
			parts = append(parts, "--redact")
		}
	}
	if req.resolveAll {
		parts = append(parts, "--resolve-all")
	}
	if req.subcommand == "run action" {
		for _, a := range req.actionNames {
			if a != "" {
				parts = append(parts, quote(a))
			}
		}
	} else {
		for _, a := range req.actionNames {
			if a != "" {
				parts = append(parts, "-a", quote(a))
			}
		}
	}
	if req.subcommand == "run resolver" || req.subcommand == "validate resolver" {
		for _, r := range req.resolverNames {
			if r != "" {
				parts = append(parts, quote(r))
			}
		}
	}
	return strings.Join(parts, " ")
}

func shellQuoteArgWithDialect(s string, dialect shellquote.Dialect) string {
	return shellquote.QuoteWithDialect(s, dialect)
}
