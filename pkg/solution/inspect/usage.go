// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package inspect

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/oakwood-commons/scafctl/pkg/action"
	"github.com/oakwood-commons/scafctl/pkg/provider/builtin"
	provdetail "github.com/oakwood-commons/scafctl/pkg/provider/detail"
	"github.com/oakwood-commons/scafctl/pkg/resolver"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/solution/execute"
	"github.com/oakwood-commons/scafctl/pkg/spec"
	"github.com/oakwood-commons/scafctl/pkg/state"
)

// UsageInfo is the user-facing "how do I consume this solution" view. It is a
// projection over a solution's metadata, parameters, and actions, rendered via
// the kvx pipeline (table/json/yaml/tui).
type UsageInfo struct {
	Name        string              `json:"name" yaml:"name" doc:"Solution name" maxLength:"256"`
	DisplayName string              `json:"displayName,omitempty" yaml:"displayName,omitempty" doc:"Human-readable display name" maxLength:"256"`
	Version     string              `json:"version,omitempty" yaml:"version,omitempty" doc:"Solution version" maxLength:"64"`
	Synopsis    string              `json:"synopsis,omitempty" yaml:"synopsis,omitempty" doc:"How to consume this solution" maxLength:"5000"`
	Details     string              `json:"details,omitempty" yaml:"details,omitempty" doc:"Long-form description of how the solution works and when to use it" maxLength:"20000"`
	Source      string              `json:"source,omitempty" yaml:"source,omitempty" doc:"Resolved solution path" maxLength:"1024"`
	Run         string              `json:"run,omitempty" yaml:"run,omitempty" doc:"Base command to run the solution" maxLength:"2048"`
	Tags        []string            `json:"tags,omitempty" yaml:"tags,omitempty" doc:"Searchable tags" maxItems:"100"`
	Links       []LinkInfo          `json:"links,omitempty" yaml:"links,omitempty" doc:"Related documentation and resources" maxItems:"10"`
	Params      []ParamUsage        `json:"parameters,omitempty" yaml:"parameters,omitempty" doc:"User-supplied parameters" maxItems:"100"`
	Actions     []ActionUsage       `json:"actions,omitempty" yaml:"actions,omitempty" doc:"Runnable actions with commands" maxItems:"200"`
	Examples    []spec.UsageExample `json:"examples,omitempty" yaml:"examples,omitempty" doc:"Curated usage examples" maxItems:"50"`
}

// ParamUsage describes a single user-supplied parameter in the usage view.
type ParamUsage struct {
	Name          string           `json:"name" yaml:"name" doc:"Parameter name" maxLength:"256"`
	Type          string           `json:"type,omitempty" yaml:"type,omitempty" doc:"Parameter type" maxLength:"64"`
	DisplayName   string           `json:"displayName,omitempty" yaml:"displayName,omitempty" doc:"Human-readable display name" maxLength:"80" example:"Project Name" pattern:"^[\\s\\S]*$" patternDescription:"Free-form display title"`
	Description   string           `json:"description,omitempty" yaml:"description,omitempty" doc:"Parameter description" maxLength:"512"`
	Example       any              `json:"example,omitempty" yaml:"example,omitempty" doc:"Example value for the parameter"`
	Default       any              `json:"default,omitempty" yaml:"default,omitempty" doc:"Default value when omitted"`
	Required      bool             `json:"required,omitempty" yaml:"required,omitempty" doc:"Whether the parameter must be supplied"`
	Sensitive     bool             `json:"sensitive,omitempty" yaml:"sensitive,omitempty" doc:"Whether parameter value is sensitive and should be masked in UIs and logs"`
	AllowedValues []any            `json:"allowedValues,omitempty" yaml:"allowedValues,omitempty" doc:"Discovered allowed values (best-effort)" maxItems:"100"`
	Validation    *ParamValidation `json:"validation,omitempty" yaml:"validation,omitempty" doc:"Statically extracted validation constraints"`
}

// ActionUsage describes a runnable action and the command to invoke it.
type ActionUsage struct {
	Name        string   `json:"name" yaml:"name" doc:"Action name" maxLength:"150"`
	Alias       string   `json:"alias,omitempty" yaml:"alias,omitempty" doc:"Short alias accepted in place of the action name" maxLength:"100" example:"b" pattern:"^[a-zA-Z_][a-zA-Z0-9_-]*$" patternDescription:"Must start with letter/underscore, followed by alphanumerics, underscores, or hyphens"`
	Description string   `json:"description,omitempty" yaml:"description,omitempty" doc:"What the action does" maxLength:"512"`
	Default     bool     `json:"default,omitempty" yaml:"default,omitempty" doc:"Runs on a bare invocation (not explicit, not gated by a when clause)"`
	Internal    bool     `json:"internal,omitempty" yaml:"internal,omitempty" doc:"Whether the action is an internal helper step"`
	Command     string   `json:"command" yaml:"command" doc:"CLI command to run this action" maxLength:"2048"`
	Parameters  []string `json:"parameters,omitempty" yaml:"parameters,omitempty" doc:"CLI parameter names consumed by this action and its dependencies" maxItems:"100"`
}

// ActionListEntry is a single row in 'run action --list' output. Fields
// intentionally omit omitempty so every serialized row carries an identical key
// set for kvx homogeneous-array detection and CEL -w/-e filters.
type ActionListEntry struct {
	Name        string `json:"name" yaml:"name" doc:"Action name" maxLength:"150" example:"build" pattern:"^[a-zA-Z_][a-zA-Z0-9_-]*$" patternDescription:"Must start with letter/underscore, followed by alphanumerics, underscores, or hyphens"`
	Alias       string `json:"alias" yaml:"alias" doc:"Short alias accepted in place of the action name (empty when unset)" maxLength:"100" example:"b" pattern:"^([a-zA-Z_][a-zA-Z0-9_-]*)?$" patternDescription:"Empty or an identifier starting with a letter/underscore, followed by alphanumerics, underscores, or hyphens"`
	Default     bool   `json:"default" yaml:"default" doc:"Whether the action runs on a bare invocation (not explicit and not gated by when)"`
	Description string `json:"description" yaml:"description" doc:"Human-readable description of what the action does" maxLength:"512" example:"Compile the binary" pattern:"^[\\s\\S]*$" patternDescription:"Free-form action description"`
	Command     string `json:"command" yaml:"command" doc:"CLI command to run this action" maxLength:"2048" example:"scafctl run action build" pattern:"^\\S.*$" patternDescription:"Non-empty CLI invocation command"`
}

// AllActionsExplicit reports whether w declares at least one non-nil regular
// action and every non-nil regular action has Explicit set to true.
func AllActionsExplicit(w *action.Workflow) bool {
	if w == nil || len(w.Actions) == 0 {
		return false
	}
	hasAction := false
	for _, act := range w.Actions {
		if act == nil {
			continue
		}
		hasAction = true
		if !act.Explicit {
			return false
		}
	}
	return hasAction
}

// BuildActionList returns the sorted list of regular workflow actions for a
// solution, suitable for 'run action --list' and kvx array rendering. It always
// returns a non-nil slice so structured serialization emits [] instead of null
// when the solution defines no regular actions.
func BuildActionList(ctx context.Context, sol *solution.Solution, path, binaryName string, opts ...RunCommandOption) []ActionListEntry {
	if sol == nil || !sol.Spec.HasWorkflow() || sol.Spec.Workflow == nil || len(sol.Spec.Workflow.Actions) == 0 {
		return []ActionListEntry{}
	}
	usage, err := BuildUsage(ctx, sol, path, binaryName, opts...)
	if err != nil || len(usage.Actions) == 0 {
		return []ActionListEntry{}
	}
	entries := make([]ActionListEntry, 0, len(usage.Actions))
	for _, a := range usage.Actions {
		entries = append(entries, ActionListEntry{
			Name:        a.Name,
			Alias:       a.Alias,
			Default:     a.Default,
			Description: a.Description,
			Command:     a.Command,
		})
	}
	return entries
}

// FormatAvailableActions formats ActionUsage entries into aligned single-line
// rows suitable for terminal stderr output, sanitizing inline text.
func FormatAvailableActions(actions []ActionUsage) []string {
	if len(actions) == 0 {
		return []string{}
	}

	type formattedRow struct {
		label string
		desc  string
		width int
	}

	rows := make([]formattedRow, 0, len(actions))
	maxWidth := 0
	for _, a := range actions {
		label := provdetail.SanitizeInlineText(a.Name)
		if alias := provdetail.SanitizeInlineText(a.Alias); alias != "" {
			label += " (" + alias + ")"
		}
		if a.Default {
			label += " (default)"
		}
		width := utf8.RuneCountInString(label)
		if width > maxWidth {
			maxWidth = width
		}
		rows = append(rows, formattedRow{
			label: label,
			desc:  provdetail.SanitizeInlineText(a.Description),
			width: width,
		})
	}

	lines := make([]string, 0, len(rows))
	for _, r := range rows {
		if r.desc != "" {
			pad := strings.Repeat(" ", maxWidth-r.width)
			lines = append(lines, "  "+r.label+pad+"  "+r.desc)
		} else {
			lines = append(lines, "  "+r.label)
		}
	}
	return lines
}

// FormatParamDefault formats a parameter default value for human-readable
// usage output. It returns ("", false) when val is nil or an empty string,
// slice, array, or map so callers never render empty badges such as
// "[default: ]", "[default: []]", or "[default: map[]]". Non-empty slices and
// maps are formatted as compact JSON for deterministic display.
func FormatParamDefault(val any) (string, bool) {
	if val == nil {
		return "", false
	}
	if s, ok := val.(string); ok {
		if s == "" {
			return "", false
		}
		return s, true
	}
	rv := reflect.ValueOf(val)
	kind := rv.Kind()
	if kind == reflect.Slice || kind == reflect.Array || kind == reflect.Map {
		if rv.Len() == 0 {
			return "", false
		}
		if raw, err := json.Marshal(val); err == nil {
			return string(raw), true
		}
		return fmt.Sprintf("%v", val), true
	}
	if kind == reflect.Pointer || kind == reflect.Interface {
		if rv.IsNil() {
			return "", false
		}
		return FormatParamDefault(rv.Elem().Interface())
	}
	return fmt.Sprintf("%v", val), true
}

// BuildUsage assembles the user-facing usage view for a solution. It never fails
// on best-effort discovery (allowed-value inference); it returns an error when
// the solution cannot be run at all (no resolvers and no workflow) or when a
// requested WithAction target does not exist in workflow.actions.
//
// binaryName is used to generate embedder-safe commands; it falls back to the
// default CLI binary name when empty.
func BuildUsage(ctx context.Context, sol *solution.Solution, path, binaryName string, opts ...RunCommandOption) (*UsageInfo, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if binaryName == "" {
		binaryName = settings.CliBinaryName
	}

	var cfg runCommandConfig
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}

	runInfo, err := BuildRunCommand(sol, path, binaryName, opts...)
	if err != nil {
		return nil, fmt.Errorf("building usage view: %w", err)
	}

	runSubcommand := runInfo.BaseCommand
	if AllActionsExplicit(sol.Spec.Workflow) {
		runSubcommand = binaryName + " run action <name>"
	}

	info := &UsageInfo{
		Name:        sol.Metadata.Name,
		DisplayName: sol.Metadata.DisplayName,
		Synopsis:    usageSynopsis(sol),
		Source:      sol.Metadata.Source,
		Run:         runSubcommand,
		Tags:        sol.Metadata.Tags,
		Links:       usageLinks(sol.Metadata.Links),
	}
	if sol.Metadata.Version != nil {
		info.Version = sol.Metadata.Version.String()
	}
	if sol.Metadata.Usage != nil {
		info.Details = sol.Metadata.Usage.Details
		info.Examples = sol.Metadata.Usage.Examples
	}

	sensitiveKeys, sensitiveResolvers := collectSensitiveParameters(ctx, sol)

	// Map resolver name -> CLI parameter key(s). Scalar parameters map 1:1 for
	// actionCommand equality suggestions, while resolverToKeys preserves every
	// expanded map-mode key for action-scoped parameter summaries.
	resolverToKey := make(map[string]string, len(runInfo.Parameters))
	resolverToKeys := make(map[string][]string, len(runInfo.Parameters))
	for _, p := range runInfo.Parameters {
		if p.ResolverName == "" {
			continue
		}
		if !p.mapMode {
			resolverToKey[p.ResolverName] = p.Name
		}
		resolverToKeys[p.ResolverName] = append(resolverToKeys[p.ResolverName], p.Name)
	}

	lookup := cfg.lookup
	if lookup == nil && sol.Spec.HasResolvers() {
		if reg, regErr := builtin.DefaultRegistry(ctx); regErr == nil && reg != nil {
			lookup = reg.DescriptorLookup()
		}
	}

	if cfg.actionName != "" {
		if !sol.Spec.HasWorkflow() || sol.Spec.Workflow == nil || len(sol.Spec.Workflow.Actions) == 0 {
			if sol.Metadata.Name != "" {
				return nil, fmt.Errorf("solution %q has no workflow actions defined", sol.Metadata.Name)
			}
			return nil, fmt.Errorf("solution has no workflow actions defined")
		}
		targetName, targetAct, resolveErr := resolveUsageAction(sol.Spec.Workflow, cfg.actionName, cfg.includeInternal)
		if resolveErr != nil {
			return nil, resolveErr
		}
		filteredWf, filterErr := action.FilterWorkflowActions(sol.Spec.Workflow, []string{targetName})
		if filterErr != nil {
			return nil, fmt.Errorf("filtering workflow for action %q: %w", targetName, filterErr)
		}

		allowed := discoverAllowedValuesForWorkflow(ctx, filteredWf)
		var scopedParams []ParamInfo
		var paramNames []string
		if len(runInfo.Parameters) > 0 {
			scopedResolvers := resolversForUsageWorkflow(sol, filteredWf, sol.State, lookup)
			scopedParams = filterParamInfosByResolvers(runInfo.Parameters, scopedResolvers, false)
			paramNames = paramNamesFromInfos(scopedParams)
		}

		drillBase := runInfo.BaseCommand + " --action " + shellQuote(targetName)
		actUsage := ActionUsage{
			Name:        targetName,
			Alias:       targetAct.Alias,
			Description: targetAct.Description,
			Default:     !targetAct.Explicit && targetAct.When == nil,
			Internal:    targetAct.Internal,
			Command:     actionCommand(ctx, sol, binaryName, drillBase, runInfo.actionSource, targetName, targetAct, resolverToKey, sensitiveKeys, sensitiveResolvers, cfg.includeInternal),
			Parameters:  paramNames,
		}
		info.Params = buildParamUsage(ctx, sol, scopedParams, allowed, sensitiveKeys, sensitiveResolvers)
		info.Actions = []ActionUsage{actUsage}
		info.Run = actUsage.Command
		return info, nil
	}

	// Discover allowed parameter values from action when-clauses (best-effort).
	// These are keyed by RESOLVER name (what `_.x` references in a when-clause).
	allowed := discoverAllowedValues(ctx, sol)

	visibleParams := runInfo.Parameters
	if cfg.hasActiveRes {
		visibleParams = filterParamInfosByResolvers(visibleParams, cfg.activeResolvers, false)
	} else if !cfg.includeInternal && len(visibleParams) > 0 && sol.Spec.HasWorkflow() &&
		sol.Spec.Workflow != nil && workflowHasExplicitAction(sol.Spec.Workflow) {
		if defaultWf, wfErr := action.FilterWorkflowActions(sol.Spec.Workflow, nil); wfErr == nil && defaultWf != nil {
			defaultResolvers := resolversForUsageWorkflow(sol, defaultWf, sol.State, lookup)
			// Bare 'run solution' and 'run action' execute all resolvers unless
			// explicit action names are passed, so retain required parameters
			// whenever a bare workflow command is advertised.
			retainRequired := !AllActionsExplicit(sol.Spec.Workflow)
			visibleParams = filterParamInfosByResolvers(visibleParams, defaultResolvers, retainRequired)
		}
	}

	info.Params = buildParamUsage(ctx, sol, visibleParams, allowed, sensitiveKeys, sensitiveResolvers)
	info.Actions = buildActionUsage(ctx, sol, runInfo.BaseCommand, runInfo.actionSource, binaryName, resolverToKey, resolverToKeys, sensitiveKeys, sensitiveResolvers, lookup, cfg.includeInternal)

	return info, nil
}

func workflowHasExplicitAction(w *action.Workflow) bool {
	if w == nil {
		return false
	}
	for _, act := range w.Actions {
		if act != nil && act.Explicit {
			return true
		}
	}
	return false
}

func resolveUsageAction(w *action.Workflow, requested string, includeInternal bool) (string, *action.Action, error) {
	if act, ok := w.Actions[requested]; ok && act != nil {
		return requested, act, nil
	}
	for name, act := range w.Actions {
		if act != nil && act.Alias != "" && act.Alias == requested {
			return name, act, nil
		}
	}
	available := action.VisibleActionNames(w.Actions, includeInternal)
	return "", nil, fmt.Errorf("action %q not found in workflow (available: %s)", requested, strings.Join(available, ", "))
}

func filterParamInfosByResolvers(params []ParamInfo, resolvers []*resolver.Resolver, retainRequired bool) []ParamInfo {
	if len(params) == 0 || (len(resolvers) == 0 && !retainRequired) {
		return nil
	}
	allowedResolvers := make(map[string]struct{}, len(resolvers))
	for _, r := range resolvers {
		if r != nil && r.Name != "" {
			allowedResolvers[r.Name] = struct{}{}
		}
	}
	out := make([]ParamInfo, 0, len(params))
	for _, p := range params {
		if _, ok := allowedResolvers[p.ResolverName]; ok || (retainRequired && p.Required) {
			out = append(out, p)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func paramNamesFromInfos(params []ParamInfo) []string {
	if len(params) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(params))
	names := make([]string, 0, len(params))
	for _, p := range params {
		if p.Name == "" {
			continue
		}
		if _, dup := seen[p.Name]; dup {
			continue
		}
		seen[p.Name] = struct{}{}
		names = append(names, p.Name)
	}
	sort.Strings(names)
	if len(names) == 0 {
		return nil
	}
	return names
}

// usageSynopsis picks the best available one-line description: an explicit
// metadata.usage.synopsis, else the description, else the display name.
func usageSynopsis(sol *solution.Solution) string {
	if sol.Metadata.Usage != nil && sol.Metadata.Usage.Synopsis != "" {
		return sol.Metadata.Usage.Synopsis
	}
	if sol.Metadata.Description != "" {
		return sol.Metadata.Description
	}
	return sol.Metadata.DisplayName
}

// discoverAllowedValues scans every action's when-clause for `_.param == value`
// / `_.param in [...]` comparisons and aggregates the discovered literals per
// parameter. It is strictly best-effort: expressions it cannot statically reduce
// contribute nothing.
func discoverAllowedValues(ctx context.Context, sol *solution.Solution) map[string][]any {
	if !sol.Spec.HasWorkflow() || sol.Spec.Workflow == nil {
		return nil
	}
	return discoverAllowedValuesForWorkflow(ctx, sol.Spec.Workflow)
}

func discoverAllowedValuesForWorkflow(ctx context.Context, wf *action.Workflow) map[string][]any {
	if wf == nil {
		return nil
	}
	agg := make(map[string][]any)
	collect := func(actions map[string]*action.Action) {
		for _, act := range actions {
			if act == nil || act.When == nil || act.When.Expr == nil {
				continue
			}
			eqs, ok := act.When.Expr.ParamEqualities(ctx)
			if !ok {
				continue
			}
			for name, vals := range eqs {
				agg[name] = append(agg[name], vals...)
			}
		}
	}
	collect(wf.Actions)
	collect(wf.Finally)

	// Deduplicate/sort each list for stable output.
	for name, vals := range agg {
		agg[name] = dedupeSortAny(vals)
	}
	return agg
}

// usageLinks converts solution metadata links into the inspect view's link shape.
func usageLinks(links []solution.Link) []LinkInfo {
	if len(links) == 0 {
		return nil
	}
	out := make([]LinkInfo, 0, len(links))
	for _, l := range links {
		out = append(out, LinkInfo{Name: l.Name, URL: l.URL})
	}
	return out
}

// buildParamUsage merges run-command parameter info with discovered allowed
// values. Allowed values are discovered keyed by RESOLVER name (what a
// when-clause references), so they are looked up by ParamInfo.ResolverName; the
// displayed parameter name is the CLI key (ParamInfo.Name).
func buildParamUsage(
	ctx context.Context,
	sol *solution.Solution,
	params []ParamInfo,
	allowedByResolver map[string][]any,
	sensitiveKeys, sensitiveResolvers map[string]struct{},
) []ParamUsage {
	if len(params) == 0 {
		return nil
	}
	out := make([]ParamUsage, 0, len(params))
	for _, p := range params {
		var rslvr *resolver.Resolver
		if sol != nil && p.ResolverName != "" {
			rslvr = sol.Spec.Resolvers[p.ResolverName]
		}
		_, keySens := sensitiveKeys[p.Name]
		_, resSens := sensitiveResolvers[p.ResolverName]
		isSensitive := p.Sensitive || keySens || resSens || (rslvr != nil && rslvr.Sensitive)

		def := p.Default
		ex := p.Example
		var allowed []any
		if isSensitive {
			def = nil
			ex = nil
		} else if !p.mapMode && !resolverHasActiveTransform(rslvr) {
			allowed = allowedByResolver[p.ResolverName]
		}
		var validation *ParamValidation
		if rslvr != nil && !p.mapMode {
			validation = extractResolverValidationForSensitivity(ctx, rslvr, isSensitive)
		}
		out = append(out, ParamUsage{
			Name:          p.Name,
			Type:          p.Type,
			DisplayName:   p.DisplayName,
			Description:   p.Description,
			Example:       ex,
			Default:       def,
			Required:      p.Required,
			Sensitive:     isSensitive,
			AllowedValues: allowed,
			Validation:    validation,
		})
	}
	return out
}

// buildActionUsage produces the per-action command list. An action is "default"
// when it runs on a bare invocation: not explicit, and not gated by a when
// clause. Internal helper actions are omitted unless includeInternal is true.
// Each entry carries the sorted CLI parameter keys consumed by that action and
// its transitive workflow.actions dependencies (excluding global finally/state
// references so per-entrypoint summaries remain concise).
func buildActionUsage(
	ctx context.Context,
	sol *solution.Solution,
	base, actionSource, binaryName string,
	resolverToKey map[string]string,
	resolverToKeys map[string][]string,
	sensitiveKeys, sensitiveResolvers map[string]struct{},
	lookup resolver.DescriptorLookup,
	includeInternal bool,
) []ActionUsage {
	if !sol.Spec.HasWorkflow() || sol.Spec.Workflow == nil {
		return nil
	}
	names := make([]string, 0, len(sol.Spec.Workflow.Actions))
	for name, act := range sol.Spec.Workflow.Actions {
		if act == nil || (!includeInternal && act.Internal) {
			continue
		}
		names = append(names, name)
	}
	sort.Strings(names)

	out := make([]ActionUsage, 0, len(names))
	for _, name := range names {
		act := sol.Spec.Workflow.Actions[name]
		isDefault := !act.Explicit && act.When == nil
		out = append(out, ActionUsage{
			Name:        name,
			Alias:       act.Alias,
			Description: act.Description,
			Default:     isDefault,
			Internal:    act.Internal,
			Command:     actionCommand(ctx, sol, binaryName, base, actionSource, name, act, resolverToKey, sensitiveKeys, sensitiveResolvers, includeInternal),
			Parameters:  actionScopedParameterNames(sol, name, resolverToKeys, lookup),
		})
	}
	return out
}

func actionScopedParameterNames(
	sol *solution.Solution,
	actionName string,
	resolverToKeys map[string][]string,
	lookup resolver.DescriptorLookup,
) []string {
	if len(resolverToKeys) == 0 || sol == nil || sol.Spec.Workflow == nil {
		return nil
	}
	filteredWf, err := action.FilterWorkflowActions(sol.Spec.Workflow, []string{actionName})
	if err != nil || filteredWf == nil {
		return nil
	}
	wfNoFinally := &action.Workflow{
		Env:              filteredWf.Env,
		Actions:          filteredWf.Actions,
		DefaultOutputDir: filteredWf.DefaultOutputDir,
		ResultSchemaMode: filteredWf.ResultSchemaMode,
	}
	resolvers := resolversForUsageWorkflow(sol, wfNoFinally, nil, lookup)
	if len(resolvers) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(resolvers))
	var keys []string
	for _, r := range resolvers {
		if r == nil {
			continue
		}
		for _, key := range resolverToKeys[r.Name] {
			if key == "" {
				continue
			}
			if _, dup := seen[key]; !dup {
				seen[key] = struct{}{}
				keys = append(keys, key)
			}
		}
	}
	if len(keys) == 0 {
		return nil
	}
	sort.Strings(keys)
	return keys
}

// resolversForUsageWorkflow computes the transitive resolver closure required
// by workflow and stateCfg without mutating sol.Spec.Resolvers in-place (unlike
// sol.Spec.ResolversToSlice, which writes r.Name on the caller's pointers).
func resolversForUsageWorkflow(
	sol *solution.Solution,
	workflow *action.Workflow,
	stateCfg *state.Config,
	lookup resolver.DescriptorLookup,
) []*resolver.Resolver {
	if sol == nil || len(sol.Spec.Resolvers) == 0 {
		return nil
	}
	roots := execute.WorkflowResolverRefs(sol, workflow, stateCfg, lookup)
	if len(roots) == 0 {
		return nil
	}
	copied := make([]*resolver.Resolver, 0, len(sol.Spec.Resolvers))
	for name, r := range sol.Spec.Resolvers {
		if r == nil {
			continue
		}
		cp := *r
		cp.Name = name
		copied = append(copied, &cp)
	}
	return execute.FilterResolversWithDependencies(copied, roots, lookup)
}

// actionCommand generates the CLI command that triggers a specific action.
//   - default action: the bare run command (with the solution source).
//   - explicit action: 'run action <name>' against the same source (preserving
//     -f, catalog, version, and pre-release selectors).
//   - when-gated action: only when the ENTIRE when-clause reduces to a single
//     `_.param == value` (or membership with one value) do we suggest the
//     enabling `-r <key>=value`; otherwise we fall back to the base command so
//     we never print a command that would not actually satisfy the gate.
func actionCommand(
	ctx context.Context,
	sol *solution.Solution,
	binaryName, base, actionSource, name string,
	act *action.Action,
	resolverToKey map[string]string,
	sensitiveKeys, sensitiveResolvers map[string]struct{},
	includeInternal bool,
) string {
	if act.Explicit {
		return fmt.Sprintf("%s run action %s%s", binaryName, shellQuote(name), actionSource)
	}
	if act.When != nil && act.When.Expr != nil {
		eqs, reducible, ok := act.When.Expr.ParamEqualitiesFullyReducible(ctx)
		// Only emit a runnable -r command when the whole clause is satisfied by
		// setting a single parameter to a single value.
		if ok && reducible && len(eqs) == 1 {
			for resolverName, vals := range eqs {
				if len(vals) == 1 {
					if _, resSens := sensitiveResolvers[resolverName]; resSens {
						return base
					}
					if sol != nil {
						if r := sol.Spec.Resolvers[resolverName]; r != nil && (r.Sensitive || (r.Internal && !includeInternal)) {
							return base
						}
					}
					key := resolverName
					if k, mapped := resolverToKey[resolverName]; mapped {
						key = k
					}
					if _, keySens := sensitiveKeys[key]; keySens {
						return base
					}
					return fmt.Sprintf("%s -r %s=%s", base, shellQuote(key), shellQuote(fmt.Sprintf("%v", vals[0])))
				}
			}
		}
	}
	return base
}

// shellQuote quotes s for safe shell copy-paste. Control characters (C0/C1,
// ESC, CR, LF, TAB) and invalid UTF-8 bytes are encoded using POSIX ANSI-C
// $'...' escapes so generated commands never emit raw terminal control bytes
// or lose closing quotes during terminal sanitization. Printable values with
// spaces or shell metacharacters are wrapped in single quotes.
func shellQuote(s string) string {
	if s == "" {
		return "''"
	}
	hasControl := !utf8.ValidString(s)
	if !hasControl {
		for _, r := range s {
			if unicode.IsControl(r) {
				hasControl = true
				break
			}
		}
	}
	if hasControl {
		return ansiCQuote(s)
	}
	if !strings.ContainsAny(s, " \"'`$&|;<>(){}[]*?!#~\\^") {
		return s
	}
	// Single-quote and escape embedded single quotes as '\''.
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func ansiCQuote(s string) string {
	var b strings.Builder
	b.Grow(len(s) + 6)
	b.WriteString("$'")
	for i := 0; i < len(s); {
		r, width := utf8.DecodeRuneInString(s[i:])
		if r == utf8.RuneError && width == 1 {
			fmt.Fprintf(&b, "\\x%02x", s[i])
			i++
			continue
		}
		i += width
		switch {
		case r == '\\':
			b.WriteString(`\\`)
		case r == '\'':
			b.WriteString(`\'`)
		case r == '\n':
			b.WriteString(`\n`)
		case r == '\r':
			b.WriteString(`\r`)
		case r == '\t':
			b.WriteString(`\t`)
		case r < 0x20 || r == 0x7f:
			fmt.Fprintf(&b, "\\x%02x", r)
		case unicode.IsControl(r):
			fmt.Fprintf(&b, "\\u%04x", r)
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte('\'')
	return b.String()
}

// dedupeSortAny removes duplicate literal values and sorts them for stable output.
func dedupeSortAny(vals []any) []any {
	seen := make(map[string]struct{}, len(vals))
	out := make([]any, 0, len(vals))
	for _, v := range vals {
		key := fmt.Sprintf("%T:%v", v, v)
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, v)
	}
	sort.Slice(out, func(i, j int) bool {
		return fmt.Sprintf("%v", out[i]) < fmt.Sprintf("%v", out[j])
	})
	return out
}
