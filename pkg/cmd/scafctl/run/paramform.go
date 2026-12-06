// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package run

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"sort"
	"strings"

	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/flags"
	"github.com/oakwood-commons/scafctl/pkg/resolver"
	"github.com/oakwood-commons/scafctl/pkg/schema/formschema"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/solution/inspect"
	"github.com/oakwood-commons/scafctl/pkg/solution/source"
	"github.com/oakwood-commons/scafctl/pkg/state"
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
			scopedParams = enrichMissingParamMetadata(scopedParams, fullParams, req.extraRequiredParams, aliases)
		}
	}

	missingNames, scopedParams = mergeExtraRequiredParams(missingNames, missingDescs, scopedParams, req.extraRequiredParams, req.params)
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

	cmdPrefix := buildRunCommandPrefix(binName, req)
	schemaJSON, err := formschema.BuildRunFormSchema(scopedParams, formschema.RunFormOptions{
		Title:           title,
		Description:     desc,
		Target:          target,
		CommandPrefix:   cmdPrefix,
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

	return formschema.MergeFormValuesWithAliases(req.params, res.Values, scopedParams, aliasUsed), true, nil
}

func enrichMissingParamMetadata(
	scopedParams, fullParams []inspect.ParamUsage,
	extraRequired []string,
	aliases map[string][]string,
) []inspect.ParamUsage {
	if len(extraRequired) == 0 {
		return scopedParams
	}
	existing := make(map[string]struct{}, len(scopedParams))
	metaByName := make(map[string]inspect.ParamUsage, len(scopedParams)+len(fullParams))
	for _, p := range fullParams {
		if p.Name != "" {
			metaByName[p.Name] = p
		}
	}
	for _, p := range scopedParams {
		if p.Name != "" {
			existing[p.Name] = struct{}{}
			if _, ok := metaByName[p.Name]; !ok {
				metaByName[p.Name] = p
			}
		}
	}
	aliasToCanonical := make(map[string]string)
	for canonical, candidates := range aliases {
		for _, cand := range candidates {
			if cand != "" && cand != canonical {
				if _, dup := aliasToCanonical[cand]; !dup {
					aliasToCanonical[cand] = canonical
				}
			}
		}
	}

	out := make([]inspect.ParamUsage, len(scopedParams), len(scopedParams)+len(extraRequired))
	copy(out, scopedParams)
	for _, name := range extraRequired {
		if _, already := existing[name]; already {
			continue
		}
		meta, ok := metaByName[name]
		if !ok {
			if canonical, isAlias := aliasToCanonical[name]; isAlias {
				meta, ok = metaByName[canonical]
			}
		}
		if ok {
			meta.Name = name
			meta.Required = true
			out = append(out, meta)
			existing[name] = struct{}{}
		}
	}
	return out
}

func mergeExtraRequiredParams(
	missingNames []string,
	missingDescs map[string]string,
	scopedParams []inspect.ParamUsage,
	extraRequired []string,
	provided map[string]any,
) ([]string, []inspect.ParamUsage) {
	missingSet := make(map[string]struct{}, len(missingNames)+len(extraRequired))
	mergedMissing := make([]string, 0, len(missingNames)+len(extraRequired))
	for _, name := range missingNames {
		if name == "" {
			continue
		}
		if _, dup := missingSet[name]; dup {
			continue
		}
		missingSet[name] = struct{}{}
		mergedMissing = append(mergedMissing, name)
	}
	for _, name := range extraRequired {
		if name == "" {
			continue
		}
		if provided != nil {
			if _, ok := provided[name]; ok {
				continue
			}
		}
		if _, dup := missingSet[name]; dup {
			continue
		}
		missingSet[name] = struct{}{}
		mergedMissing = append(mergedMissing, name)
	}
	sort.Strings(mergedMissing)

	paramSet := make(map[string]struct{}, len(scopedParams))
	for _, p := range scopedParams {
		if p.Name != "" {
			paramSet[p.Name] = struct{}{}
		}
	}

	outParams := make([]inspect.ParamUsage, len(scopedParams), len(scopedParams)+len(mergedMissing))
	copy(outParams, scopedParams)
	for _, name := range mergedMissing {
		if _, exists := paramSet[name]; exists {
			continue
		}
		desc := missingDescs[name]
		if desc == "" {
			desc = "Required parameter"
		}
		outParams = append(outParams, inspect.ParamUsage{
			Name:        name,
			Type:        "string",
			Required:    true,
			Description: desc,
		})
		paramSet[name] = struct{}{}
	}
	return mergedMissing, outParams
}

// missingStateLoadParams returns the deduplicated, sorted list of CLI
// parameters missing at state-load time, covering both direct __params.*
// references in state.enabled / state.load.inputs and Phase A pre-load
// resolvers.
func missingStateLoadParams(
	ctx context.Context,
	sol *solution.Solution,
	stateCfg *state.Config,
	allResolvers []*resolver.Resolver,
	lookup resolver.DescriptorLookup,
	params map[string]any,
) []string {
	if stateCfg == nil {
		return nil
	}
	seen := make(map[string]struct{})
	var missing []string
	add := func(k string) {
		if k == "" {
			return
		}
		if _, dup := seen[k]; dup {
			return
		}
		seen[k] = struct{}{}
		missing = append(missing, k)
	}

	for _, k := range state.MissingParams(ctx, stateCfg, params) {
		add(k)
	}

	if phaseA := statePhaseAResolvers(sol, stateCfg, allResolvers, lookup); len(phaseA) > 0 {
		phaseAMissing, _ := inspect.MissingParameters(ctx, phaseA, params)
		for _, k := range phaseAMissing {
			add(k)
		}
	}

	sort.Strings(missing)
	return missing
}

func statePhaseAResolvers(
	sol *solution.Solution,
	stateCfg *state.Config,
	allResolvers []*resolver.Resolver,
	lookup resolver.DescriptorLookup,
) []*resolver.Resolver {
	if sol == nil || stateCfg == nil || len(allResolvers) == 0 {
		return nil
	}
	part := state.BuildPartition(allResolvers, lookup, sol.Spec.Calls, state.ReadProviderName)
	roots := state.PhaseARoots(stateCfg, part)
	if len(roots) == 0 {
		return nil
	}
	phaseASet := resolver.TransitiveDependencies(allResolvers, lookup, sol.Spec.Calls, roots)
	if len(phaseASet) == 0 {
		return nil
	}
	subset := make([]*resolver.Resolver, 0, len(phaseASet))
	for _, r := range allResolvers {
		if r != nil && phaseASet[r.Name] {
			subset = append(subset, r)
		}
	}
	return subset
}

func unionResolvers(base, extra []*resolver.Resolver) []*resolver.Resolver {
	if len(extra) == 0 {
		return base
	}
	seen := make(map[string]struct{}, len(base)+len(extra))
	out := make([]*resolver.Resolver, 0, len(base)+len(extra))
	for _, r := range base {
		if r == nil {
			continue
		}
		if _, dup := seen[r.Name]; dup {
			continue
		}
		seen[r.Name] = struct{}{}
		out = append(out, r)
	}
	for _, r := range extra {
		if r == nil {
			continue
		}
		if _, dup := seen[r.Name]; dup {
			continue
		}
		seen[r.Name] = struct{}{}
		out = append(out, r)
	}
	return out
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
	parts := []string{shellQuoteArg(binaryName), req.subcommand}
	src := req.source
	if src.Ref != "" && src.Ref != "-" {
		switch src.Kind {
		case source.KindLocalFile, source.KindAutoDiscover, source.KindUnknown:
			parts = append(parts, "-f", shellQuoteArg(src.Ref))
		case source.KindStdin:
			// stdin source is never re-emitted as a file flag
		case source.KindURL, source.KindRemoteRef, source.KindCatalogQualified, source.KindBareName:
			if req.subcommand == "run resolver" || req.subcommand == "validate resolver" {
				parts = append(parts, "-s", shellQuoteArg(src.Ref))
			} else {
				parts = append(parts, shellQuoteArg(src.Ref))
			}
		}
	}
	if src.Catalog != "" {
		parts = append(parts, "--catalog", shellQuoteArg(src.Catalog))
	}
	if src.Version != "" {
		parts = append(parts, "--version", shellQuoteArg(src.Version))
	}
	if req.dryRun {
		parts = append(parts, "--dry-run")
	}
	if req.snapshot {
		parts = append(parts, "--snapshot")
		if req.snapshotFile != "" {
			parts = append(parts, "--snapshot-file", shellQuoteArg(req.snapshotFile))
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
				parts = append(parts, shellQuoteArg(a))
			}
		}
	} else {
		for _, a := range req.actionNames {
			if a != "" {
				parts = append(parts, "-a", shellQuoteArg(a))
			}
		}
	}
	if req.subcommand == "run resolver" || req.subcommand == "validate resolver" {
		for _, r := range req.resolverNames {
			if r != "" {
				parts = append(parts, shellQuoteArg(r))
			}
		}
	}
	return strings.Join(parts, " ")
}

// applyFormParamDiff applies only keys that were added, modified, or removed
// during an interactive form session onto baseCLI (the CLI-originated inputs,
// without previously replayed state parameters). When a form edit switches the
// loaded state document, reloading with the result prevents saved values from
// the first state document from overriding values in the newly selected state.
func applyFormParamDiff(baseCLI, beforeForm, afterForm map[string]any) map[string]any {
	out := make(map[string]any, len(baseCLI))
	maps.Copy(out, baseCLI)

	for k, afterVal := range afterForm {
		beforeVal, existed := beforeForm[k]
		if !existed || !formschema.ValuesJSONEqual(beforeVal, afterVal) {
			out[k] = afterVal
		}
	}
	for k := range beforeForm {
		if _, stillExists := afterForm[k]; !stillExists {
			delete(out, k)
		}
	}
	return out
}

func shellQuoteArg(s string) string {
	if s == "" {
		return "''"
	}
	for _, r := range s {
		if isSafeShellRune(r) {
			continue
		}
		return "'" + strings.ReplaceAll(s, "'", "'\"'\"'") + "'"
	}
	return s
}

func isSafeShellRune(r rune) bool {
	return (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') ||
		r == '-' || r == '_' || r == '.' || r == '/' || r == ':' || r == '@' || r == '='
}
