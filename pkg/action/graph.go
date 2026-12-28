// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package action

import (
	"context"
	"fmt"
	"maps"
	"sort"

	"github.com/oakwood-commons/scafctl/pkg/celexp"
	"github.com/oakwood-commons/scafctl/pkg/gotmpl"
	"github.com/oakwood-commons/scafctl/pkg/spec"
	"k8s.io/apimachinery/pkg/util/sets"
)

// Graph represents the executable action dependency graph.
// It contains expanded actions with materialized inputs and execution order.
type Graph struct {
	// Actions is a map of all expanded actions keyed by their name.
	// ForEach actions are expanded with indexed names like "deploy[0]", "deploy[1]".
	Actions map[string]*ExpandedAction `json:"actions" yaml:"actions" doc:"All expanded actions"`

	// ExecutionOrder contains phases of action names that can run in parallel.
	// Phase 0 contains actions with no dependencies, phase 1 contains actions
	// that depend only on phase 0 actions, and so on.
	ExecutionOrder [][]string `json:"executionOrder" yaml:"executionOrder" doc:"Parallel execution phases for main actions"`

	// FinallyOrder contains phases for the finally section.
	// Finally actions have an implicit dependency on all main actions completing.
	FinallyOrder [][]string `json:"finallyOrder,omitempty" yaml:"finallyOrder,omitempty" doc:"Parallel execution phases for finally actions"`

	// AliasMap maps action aliases to their original action names.
	// This enables shorter, more readable references in CEL expressions.
	// For example, alias "config" → action name "fetchConfiguration".
	AliasMap map[string]string `json:"aliasMap,omitempty" yaml:"aliasMap,omitempty" doc:"Alias-to-action-name mapping"`
}

// WorkflowStageLabel returns the human-readable DAG stage heading for a
// workflow action in section ("actions" or "finally") at 1-based sectionPhase
// out of totalSectionPhases.
func WorkflowStageLabel(section string, sectionPhase, totalSectionPhases int) string {
	p := max(sectionPhase, 1)
	if section == "finally" {
		if totalSectionPhases <= 1 && p <= 1 {
			return "Finally"
		}
		return fmt.Sprintf("Finally Phase %d", p)
	}
	return fmt.Sprintf("Action Phase %d", p)
}

// ExpandedAction is an action with materialized inputs ready for execution.
// For forEach actions, each iteration becomes a separate ExpandedAction.
type ExpandedAction struct {
	// Action is the original action definition.
	*Action `json:",inline" yaml:",inline"`

	// ExpandedName is the name for this expanded action.
	// For forEach actions, this is "baseName[index]" (e.g., "deploy[0]").
	// For regular actions, this matches the action's name.
	ExpandedName string `json:"expandedName" yaml:"expandedName" doc:"Name for this expanded action" example:"deploy[0]"`

	// MaterializedInputs contains inputs that were fully resolved during graph building.
	// These do not reference __actions and can be used directly.
	MaterializedInputs map[string]any `json:"materializedInputs,omitempty" yaml:"materializedInputs,omitempty" doc:"Resolved input values"`

	// DeferredInputs contains inputs that reference __actions and must be resolved at runtime.
	DeferredInputs map[string]*DeferredValue `json:"deferredInputs,omitempty" yaml:"deferredInputs,omitempty" doc:"Inputs requiring runtime resolution"`

	// Section indicates which workflow section this action belongs to.
	Section string `json:"section" yaml:"section" doc:"Workflow section (actions or finally)" example:"actions"`

	// ForEachMetadata contains expansion information if this action was expanded from a forEach.
	ForEachMetadata *ForEachExpansionMetadata `json:"forEachMetadata,omitempty" yaml:"forEachMetadata,omitempty" doc:"ForEach expansion info"`

	// Dependencies contains the same-section scheduling dependencies for this expanded action.
	// This includes explicit dependsOn entries and any __actions references that resolve to actions
	// within the same section. Only same-section deps affect ExecutionOrder / FinallyOrder phase
	// computation; use CrossSectionRefs for informational traceability of cross-section reads.
	// For expanded forEach actions, this includes dependencies on all iterations of referenced forEach actions.
	Dependencies []string `json:"dependencies" yaml:"dependencies" doc:"Same-section scheduling dependencies"`

	// CrossSectionRefs lists action names from a different section that this action reads via
	// __actions references (e.g., a finally action reading results from a main actions action).
	// These are informational only—they do not affect FinallyOrder or ExecutionOrder phase
	// computation because cross-section ordering is guaranteed structurally (all main actions
	// complete before any finally action runs).
	CrossSectionRefs []string `json:"crossSectionRefs,omitempty" yaml:"crossSectionRefs,omitempty" doc:"Cross-section __actions references (informational, not scheduling deps)"`

	// WhenSkipped is true when the action's when condition was evaluated at graph-build
	// time (because it only references resolver data or __request, not __actions/aliases) and returned
	// false. The executor skips this action without re-evaluating the condition.
	WhenSkipped bool `json:"whenSkipped,omitempty" yaml:"whenSkipped,omitempty" doc:"Action pre-skipped by when condition during graph building"`

	// ExpandedExclusive contains the effective exclusive action names for this expanded action.
	// For forEach base action references, this expands to all iterations (e.g., "deploy" → "deploy[0]", "deploy[1]").
	ExpandedExclusive []string `json:"expandedExclusive,omitempty" yaml:"expandedExclusive,omitempty" doc:"Effective exclusive action names (post-forEach expansion)"`

	// WorkflowEnv holds workflow-level env ValueRefs inherited by this action
	// when its target provider accepts an env map. Omitted from serialized
	// graph output; used for runtime resolution and structural secret masking.
	WorkflowEnv map[string]*spec.ValueRef `json:"-" yaml:"-"`

	// StaticWorkflowEnv holds non-deferred workflow.env entries evaluated once
	// during BuildGraph so direct actions, call actions, and runtime deferred
	// merges share a single snapshot per run.
	StaticWorkflowEnv map[string]any `json:"-" yaml:"-"`

	// WorkflowEnvMaterialized indicates BuildGraph evaluated static workflow.env
	// entries for this expanded action.
	WorkflowEnvMaterialized bool `json:"-" yaml:"-"`

	// ActionEnvOverride and HasActionEnvOverride preserve the action's own
	// non-deferred inputs.env value prior to merging StaticWorkflowEnv into
	// MaterializedInputs so runtime deferred merges apply action overrides only.
	ActionEnvOverride    any  `json:"-" yaml:"-"`
	HasActionEnvOverride bool `json:"-" yaml:"-"`
}

// ForEachExpansionMetadata tracks forEach expansion information.
type ForEachExpansionMetadata struct {
	// ExpandedFrom is the original action name before forEach expansion.
	ExpandedFrom string `json:"expandedFrom" yaml:"expandedFrom" doc:"Original action name" example:"deploy"`

	// Index is the iteration index (0-based) within the forEach expansion.
	Index int `json:"index" yaml:"index" doc:"Iteration index" example:"0"`

	// Item is the current iteration item value.
	Item any `json:"item,omitempty" yaml:"item,omitempty" doc:"Current iteration item"`
}

// BuildGraphOptions configures graph building behavior.
type BuildGraphOptions struct {
	// SkipInputMaterialization skips input materialization (for validation-only use cases).
	SkipInputMaterialization bool

	// Registry provides optional provider/descriptor lookup for schema-gated
	// workflow features such as workflow.env inheritance.
	Registry any

	// Calls provides reusable call definitions so call-based actions resolve
	// their target provider when determining workflow.env eligibility.
	Calls map[string]*spec.Call

	// PluginAliases maps solution-local plugin names (bundle.plugins[].name)
	// to canonical catalog artifact names when descriptors are not yet loaded.
	PluginAliases map[string]string
}

// BuildGraph constructs the action dependency graph from a workflow.
// It expands forEach actions, materializes inputs (where possible), extracts dependencies,
// and computes execution phases.
func BuildGraph(ctx context.Context, w *Workflow, resolverData map[string]any, opts *BuildGraphOptions) (*Graph, error) {
	if w == nil {
		return nil, fmt.Errorf("workflow cannot be nil")
	}

	if opts == nil {
		opts = &BuildGraphOptions{}
	}

	graph := &Graph{
		Actions:  make(map[string]*ExpandedAction),
		AliasMap: make(map[string]string),
	}

	// Build alias map from all sections
	aliasNames := buildAliasNames(w.Actions, w.Finally)
	envMat := newWorkflowEnvMaterializer(w.Env)

	// Process main actions section
	mainExpanded, mainDeps, err := expandSection(ctx, w.Actions, "actions", resolverData, aliasNames, envMat, opts)
	if err != nil {
		return nil, fmt.Errorf("failed to expand actions section: %w", err)
	}

	for name, action := range mainExpanded {
		graph.Actions[name] = action
	}

	// Process finally section
	finallyExpanded, finallyDeps, err := expandSection(ctx, w.Finally, "finally", resolverData, aliasNames, envMat, opts)
	if err != nil {
		return nil, fmt.Errorf("failed to expand finally section: %w", err)
	}

	for name, action := range finallyExpanded {
		graph.Actions[name] = action
	}

	// Compute execution order for main actions
	mainOrder, err := computeExecutionPhases(mainExpanded, mainDeps)
	if err != nil {
		return nil, fmt.Errorf("failed to compute main execution order: %w", err)
	}
	graph.ExecutionOrder = splitPhasesForExclusive(mainOrder, mainExpanded)

	// Compute execution order for finally actions
	if len(finallyExpanded) > 0 {
		finallyOrder, err := computeExecutionPhases(finallyExpanded, finallyDeps)
		if err != nil {
			return nil, fmt.Errorf("failed to compute finally execution order: %w", err)
		}
		graph.FinallyOrder = splitPhasesForExclusive(finallyOrder, finallyExpanded)
	}

	// Populate alias map from action definitions
	for _, actions := range []map[string]*Action{w.Actions, w.Finally} {
		for name, action := range actions {
			if action != nil && action.Alias != "" {
				graph.AliasMap[action.Alias] = name
			}
		}
	}

	return graph, nil
}

// expandSection expands all actions in a section, handling forEach expansion.
// Returns the expanded actions and their dependencies.
func expandSection(
	ctx context.Context,
	actions map[string]*Action,
	section string,
	resolverData map[string]any,
	aliasNames []string,
	envMat *workflowEnvMaterializer,
	opts *BuildGraphOptions,
) (map[string]*ExpandedAction, map[string][]string, error) {
	expanded := make(map[string]*ExpandedAction)
	deps := make(map[string][]string)

	// Track which actions have forEach for dependency rewriting
	forEachActions := make(map[string]bool)
	forEachExpansions := make(map[string][]string) // original name -> expanded names

	// First pass: identify forEach actions and expand them
	for name, action := range actions {
		if action == nil {
			continue
		}
		// Set name from map key
		if action.Name != name {
			action.Name = name
		}

		if action.ForEach != nil {
			if err := action.ForEach.ValidateAliases(); err != nil {
				return nil, nil, fmt.Errorf("action %q: %w", name, err)
			}
			forEachActions[name] = true

			// Evaluate the forEach.In array
			items, err := evaluateForEachArray(ctx, action.ForEach, resolverData)
			if err != nil {
				return nil, nil, fmt.Errorf("action %q: failed to evaluate forEach: %w", name, err)
			}

			expandedNames := make([]string, 0, len(items))

			// Store original name before creating iterations
			originalName := name

			// Create an expanded action for each iteration
			for i, item := range items {
				expandedName := fmt.Sprintf("%s[%d]", originalName, i)
				expandedNames = append(expandedNames, expandedName)

				expandedAction, err := createExpandedAction(ctx, action, section, i, item, originalName, resolverData, aliasNames, envMat, opts)
				if err != nil {
					return nil, nil, fmt.Errorf("action %q iteration %d: %w", originalName, i, err)
				}
				// Set the expanded name (this is a separate field to avoid overwriting the base action's name)
				expandedAction.ExpandedName = expandedName

				expanded[expandedName] = expandedAction
			}

			forEachExpansions[originalName] = expandedNames
		} else {
			// Non-forEach action - create single expanded action
			expandedAction, err := createExpandedAction(ctx, action, section, -1, nil, name, resolverData, aliasNames, envMat, opts)
			if err != nil {
				return nil, nil, fmt.Errorf("action %q: %w", name, err)
			}

			expanded[name] = expandedAction
		}
	}

	// Build the set of action names that belong to this section for cross-section detection.
	sectionNames := make(map[string]struct{}, len(expanded))
	for name := range expanded {
		sectionNames[name] = struct{}{}
	}

	// Second pass: compute dependencies with rewriting for forEach expansions.
	// Only same-section deps are placed in Dependencies and the scheduling deps map.
	// Cross-section __actions references are recorded in CrossSectionRefs (informational).
	for name, expandedAction := range expanded {
		sameDeps, crossRefs := computeEffectiveDependencies(expandedAction, forEachExpansions, sectionNames)
		expandedAction.Dependencies = sameDeps
		if len(crossRefs) > 0 {
			expandedAction.CrossSectionRefs = crossRefs
		}
		deps[name] = sameDeps
	}

	// Third pass: compute expanded exclusive references with forEach rewriting
	for _, expandedAction := range expanded {
		expandedAction.ExpandedExclusive = computeExpandedExclusive(expandedAction, forEachExpansions)
	}

	return expanded, deps, nil
}

// evaluateForEachArray evaluates the forEach.In expression to get the array to iterate over.
func evaluateForEachArray(ctx context.Context, forEach *spec.ForEachClause, resolverData map[string]any) ([]any, error) {
	if forEach == nil {
		return nil, fmt.Errorf("forEach clause is nil")
	}

	if forEach.In == nil {
		return nil, fmt.Errorf("forEach.in is required for actions")
	}

	// Evaluate the In expression
	result, err := forEach.In.Resolve(ctx, resolverData, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to evaluate forEach.in: %w", err)
	}

	// Convert to []any
	switch v := result.(type) {
	case []any:
		return v, nil
	case []string:
		items := make([]any, len(v))
		for i, s := range v {
			items[i] = s
		}
		return items, nil
	case []int:
		items := make([]any, len(v))
		for i, n := range v {
			items[i] = n
		}
		return items, nil
	case []float64:
		items := make([]any, len(v))
		for i, f := range v {
			items[i] = f
		}
		return items, nil
	case nil:
		return []any{}, nil
	default:
		return nil, fmt.Errorf("forEach.in must evaluate to an array, got %T", result)
	}
}

// createExpandedAction creates an ExpandedAction from an action definition.
// For forEach iterations, index >= 0, item is set, and originalName is the base action name.
func createExpandedAction(
	ctx context.Context,
	action *Action,
	section string,
	index int,
	item any,
	originalName string,
	resolverData map[string]any,
	aliasNames []string,
	envMat *workflowEnvMaterializer,
	opts *BuildGraphOptions,
) (*ExpandedAction, error) {
	expanded := &ExpandedAction{
		Action:       action,
		Section:      section,
		ExpandedName: originalName, // Default to original name, may be overwritten for forEach
	}

	acceptsWorkflowEnv := envMat != nil && len(envMat.raw) > 0 &&
		AcceptsWorkflowEnv(action, opts.Calls, opts.Registry, opts.PluginAliases)
	if acceptsWorkflowEnv {
		expanded.WorkflowEnv = envMat.raw
	}

	// Set forEach metadata if this is an iteration
	if index >= 0 {
		expanded.ForEachMetadata = &ForEachExpansionMetadata{
			ExpandedFrom: originalName,
			Index:        index,
			Item:         item,
		}
	}

	// Early when-condition evaluation: if the action has a when condition that
	// only references resolver data or __request (not __actions, __cwd, __outputDir, __execution, or aliases),
	// evaluate it now. If false, skip input materialization entirely — the action
	// will be skipped at execution time anyway.
	if !opts.SkipInputMaterialization && action.When != nil && action.When.Expr != nil && !conditionReferencesActions(action.When, aliasNames) {
		shouldRun, err := spec.EvaluateCondition(ctx, action.When, resolverData, nil)
		if err == nil && !shouldRun {
			expanded.WhenSkipped = true
			return expanded, nil
		}
		// If evaluation fails, fall through to normal materialization —
		// the executor will re-evaluate and surface the error in context.
	}

	// Materialize inputs unless skipped
	if !opts.SkipInputMaterialization && action.Inputs != nil {
		materialized := make(map[string]any)
		deferred := make(map[string]*DeferredValue)

		// Build iteration context for forEach actions
		var iterCtx *spec.IterationContext
		if index >= 0 && action.ForEach != nil {
			iterCtx = &spec.IterationContext{
				Item:       item,
				Index:      index,
				ItemAlias:  action.ForEach.Item,
				IndexAlias: action.ForEach.Index,
			}
		}

		for inputName, valueRef := range action.Inputs {
			if valueRef == nil {
				materialized[inputName] = nil
				continue
			}

			// Check if the value references __actions, an alias, or a credential (scrt:/tkn:)
			if referencesActionsOrAlias(valueRef, aliasNames) || valueRef.ContainsCredentialRef() {
				dv, err := materializeDeferredWithIter(valueRef, iterCtx)
				if err != nil {
					return nil, fmt.Errorf("failed to defer input %q: %w", inputName, err)
				}
				deferred[inputName] = dv
				continue
			}

			// Evaluate immediately with iteration context if available
			var val any
			var err error
			if iterCtx != nil {
				val, err = valueRef.ResolveWithIterationContext(ctx, resolverData, nil, iterCtx)
			} else {
				val, err = valueRef.Resolve(ctx, resolverData, nil)
			}
			if err != nil {
				return nil, fmt.Errorf("failed to materialize input %q: %w", inputName, err)
			}
			materialized[inputName] = val
		}

		if len(materialized) > 0 {
			expanded.MaterializedInputs = materialized
		}
		if len(deferred) > 0 {
			expanded.DeferredInputs = deferred
		}
	}

	if !opts.SkipInputMaterialization && acceptsWorkflowEnv {
		staticEnv, err := envMat.resolveStatic(ctx, resolverData)
		if err != nil {
			return nil, err
		}
		expanded.WorkflowEnvMaterialized = true
		if len(staticEnv) > 0 {
			expanded.StaticWorkflowEnv = maps.Clone(staticEnv)
		}
		if !action.HasCall() && (expanded.DeferredInputs == nil || expanded.DeferredInputs["env"] == nil) {
			if expanded.MaterializedInputs != nil {
				if actEnv, hasActEnv := expanded.MaterializedInputs["env"]; hasActEnv {
					expanded.HasActionEnvOverride = true
					expanded.ActionEnvOverride = cloneEnvOverrideValue(actEnv)
				}
			}
			if len(staticEnv) > 0 {
				if expanded.MaterializedInputs == nil {
					expanded.MaterializedInputs = make(map[string]any, 1)
				}
				expanded.MaterializedInputs["env"] = MergeEnvMap(staticEnv, expanded.HasActionEnvOverride, expanded.ActionEnvOverride)
			}
		}
		if err := recordDeferredWorkflowEnvPreview(expanded, action, opts.Calls, envMat.raw); err != nil {
			return nil, err
		}
	}

	return expanded, nil
}

// computeEffectiveDependencies computes the effective dependencies for an expanded action.
// This includes explicit dependsOn entries and implicit dependencies from __actions references.
// Dependencies on forEach actions are rewritten to depend on all iterations.
// computeEffectiveDependencies resolves all __actions references and explicit dependsOn entries
// for an expanded action and partitions them into two groups:
//
//   - sameSectionDeps: references to actions within sectionNames — used for scheduling
//     (fed into ExecutionOrder / FinallyOrder phase computation).
//   - crossSectionRefs: references to actions outside sectionNames — informational only,
//     recorded in CrossSectionRefs for traceability. Cross-section ordering is guaranteed
//     structurally (all main actions complete before any finally action starts).
func computeEffectiveDependencies(
	expanded *ExpandedAction,
	forEachExpansions map[string][]string,
	sectionNames map[string]struct{},
) ([]string, []string) {
	sameSet := sets.Set[string]{}
	crossSet := sets.Set[string]{}

	insertRef := func(ref string) {
		if _, inSection := sectionNames[ref]; inSection {
			sameSet.Insert(ref)
		} else {
			crossSet.Insert(ref)
		}
	}

	insertRefs := func(rawRef string) {
		if expandedNames, ok := forEachExpansions[rawRef]; ok {
			for _, n := range expandedNames {
				insertRef(n)
			}
		} else {
			insertRef(rawRef)
		}
	}

	// Add explicit dependsOn entries (validated upstream to be same-section, but route
	// through insertRef so cross-section smuggled entries are still partitioned correctly).
	if expanded.Action != nil {
		for _, dep := range expanded.DependsOn {
			insertRefs(dep)
		}
	}

	// Add implicit dependencies from __actions references in deferred inputs.
	for _, dv := range expanded.DeferredInputs {
		for _, ref := range extractActionsRefsFromDeferred(dv) {
			insertRefs(ref)
		}
	}

	// Add implicit dependencies from __actions references in the when condition.
	// The when expression is evaluated at runtime (not deferred via DeferredInputs), so we
	// extract its __actions references here to partition them into scheduling vs informational.
	if expanded.Action != nil && expanded.When != nil && expanded.When.Expr != nil {
		for _, ref := range parseActionsRefsForGraph(string(*expanded.When.Expr)) {
			insertRefs(ref)
		}
	}

	// Add implicit dependencies from __actions references in retry conditions (retryIf/until),
	// which are also evaluated at runtime against completed upstream actions.
	if expanded.Action != nil && expanded.Retry != nil {
		if expanded.Retry.RetryIf != nil {
			for _, ref := range parseActionsRefsForGraph(string(*expanded.Retry.RetryIf)) {
				insertRefs(ref)
			}
		}
		if expanded.Retry.Until != nil {
			for _, ref := range parseActionsRefsForGraph(string(*expanded.Retry.Until)) {
				insertRefs(ref)
			}
		}
	}

	// Add implicit dependencies from __actions references in call-site args.
	// Call args are resolved at runtime (not materialized via DeferredInputs), so
	// extract their __actions references here to schedule referenced actions first.
	if expanded.Action != nil {
		for _, arg := range expanded.Args {
			for _, ref := range extractActionsRefsFromValueRef(arg) {
				insertRefs(ref)
			}
		}
	}

	same := sets.List(sameSet)
	sort.Strings(same)
	cross := sets.List(crossSet)
	sort.Strings(cross)
	return same, cross
}

// computeExpandedExclusive computes the effective exclusive action names for an expanded action.
// forEach base action references are rewritten to all their iterations.
func computeExpandedExclusive(
	expanded *ExpandedAction,
	forEachExpansions map[string][]string,
) []string {
	if expanded.Action == nil || len(expanded.Exclusive) == 0 {
		return nil
	}

	set := sets.Set[string]{}
	for _, name := range expanded.Exclusive {
		if iters, ok := forEachExpansions[name]; ok {
			set.Insert(iters...)
		} else {
			set.Insert(name)
		}
	}

	return sets.List(set)
}

// splitPhasesForExclusive post-processes execution phases, splitting any phase that
// contains mutually exclusive actions into deterministic sequential sub-phases.
// Actions without any exclusive conflicts in their phase pass through unchanged.
func splitPhasesForExclusive(phases [][]string, actions map[string]*ExpandedAction) [][]string {
	if len(phases) == 0 {
		return phases // preserve nil vs empty distinction
	}
	result := make([][]string, 0, len(phases))
	for _, phase := range phases {
		result = append(result, splitPhaseForExclusive(phase, actions)...)
	}
	return result
}

// splitPhaseForExclusive splits a single phase into sub-phases so that no two exclusive
// actions appear in the same sub-phase. Uses greedy graph coloring on the conflict graph
// built from bidirectional exclusive declarations within the phase.
func splitPhaseForExclusive(phase []string, actions map[string]*ExpandedAction) [][]string {
	if len(phase) == 0 {
		return nil
	}
	if len(phase) == 1 {
		return [][]string{phase}
	}

	// Build set of names present in this phase for fast lookup
	inPhase := make(map[string]struct{}, len(phase))
	for _, name := range phase {
		inPhase[name] = struct{}{}
	}

	// Build bidirectional conflict graph restricted to this phase
	conflicts := make(map[string]sets.Set[string], len(phase))
	for _, name := range phase {
		conflicts[name] = sets.Set[string]{}
	}

	for _, name := range phase {
		action := actions[name]
		if action == nil {
			continue
		}
		for _, excl := range action.ExpandedExclusive {
			if _, ok := inPhase[excl]; ok {
				conflicts[name].Insert(excl)
				conflicts[excl].Insert(name)
			}
		}
	}

	// Short-circuit: if no conflicts exist, return the phase unchanged
	hasConflicts := false
	for _, c := range conflicts {
		if c.Len() > 0 {
			hasConflicts = true
			break
		}
	}
	if !hasConflicts {
		return [][]string{phase}
	}

	// Greedy graph coloring — phase is already sorted, giving deterministic coloring
	color := make(map[string]int, len(phase))
	for _, name := range phase {
		color[name] = -1
	}

	maxColor := -1
	for _, name := range phase {
		usedColors := make(map[int]struct{})
		for _, neighbor := range sets.List(conflicts[name]) {
			if c, ok := color[neighbor]; ok && c >= 0 {
				usedColors[c] = struct{}{}
			}
		}

		c := 0
		for {
			if _, used := usedColors[c]; !used {
				break
			}
			c++
		}
		color[name] = c
		if c > maxColor {
			maxColor = c
		}
	}

	// Group actions by color to form sub-phases
	subPhaseCount := maxColor + 1
	subPhases := make([][]string, subPhaseCount)
	for _, name := range phase {
		c := color[name]
		subPhases[c] = append(subPhases[c], name)
	}

	// Each sub-phase is already sorted because phase was sorted and we iterate in order
	return subPhases
}

// extractActionsRefsFromDeferred extracts __actions references from a deferred value,
// including inline expr:/tmpl: ValueRef nodes nested inside maps and arrays.
func extractActionsRefsFromDeferred(dv *DeferredValue) []string {
	if dv == nil {
		return nil
	}

	refs := sets.Set[string]{}

	if dv.OriginalExpr != "" {
		exprRefs := parseActionsRefsForGraph(dv.OriginalExpr)
		refs.Insert(exprRefs...)
	}

	if dv.OriginalTmpl != "" {
		tmplRefs := parseActionsRefsForGraph(dv.OriginalTmpl)
		refs.Insert(tmplRefs...)
	}

	if dv.OriginalValueRef != nil {
		refs.Insert(extractActionsRefsFromValueRef(dv.OriginalValueRef)...)
	}

	return sets.List(refs)
}

// extractActionsRefsFromValueRef extracts __actions references from a ValueRef
// (its top-level expr/tmpl form or inline {expr:...}/{tmpl:...} ValueRef maps
// nested inside map/array literals). Ordinary literal strings are intentionally
// not scanned so literal data containing "__actions." never creates phantom
// dependency edges.
func extractActionsRefsFromValueRef(v *spec.ValueRef) []string {
	if v == nil {
		return nil
	}

	refs := sets.Set[string]{}
	if v.Expr != nil {
		refs.Insert(parseActionsRefsForGraph(string(*v.Expr))...)
	}
	if v.Tmpl != nil {
		refs.Insert(parseActionsRefsForGraph(string(*v.Tmpl))...)
		tmplRefs := make(map[string]struct{})
		extractRefsFromTemplate(v.Tmpl, tmplRefs)
		for ref := range tmplRefs {
			refs.Insert(ref)
		}
	}
	if v.Literal != nil {
		extractActionsRefsFromNestedLiteral(v.Literal, refs, 0)
	}
	return sets.List(refs)
}

func extractActionsRefsFromNestedLiteral(val any, refs sets.Set[string], depth int) {
	if depth > maxDeferredLiteralDepth || val == nil {
		return
	}
	switch typed := val.(type) {
	case map[string]any:
		if spec.IsValueRefMap(typed) {
			if exprStr, ok := typed["expr"].(string); ok {
				refs.Insert(parseActionsRefsForGraph(exprStr)...)
			}
			if tmplStr, ok := typed["tmpl"].(string); ok {
				refs.Insert(parseActionsRefsForGraph(tmplStr)...)
				tmplContent := gotmpl.GoTemplatingContent(tmplStr)
				tmplRefs := make(map[string]struct{})
				extractRefsFromTemplate(&tmplContent, tmplRefs)
				for ref := range tmplRefs {
					refs.Insert(ref)
				}
			}
			return
		}
		for _, item := range typed {
			extractActionsRefsFromNestedLiteral(item, refs, depth+1)
		}
	case []any:
		for _, item := range typed {
			extractActionsRefsFromNestedLiteral(item, refs, depth+1)
		}
	}
}

// computeExecutionPhases computes topologically sorted execution phases.
// Each phase contains actions that can run in parallel (all dependencies satisfied).
func computeExecutionPhases(
	actions map[string]*ExpandedAction,
	deps map[string][]string,
) ([][]string, error) {
	if len(actions) == 0 {
		return nil, nil
	}

	// Build in-degree map and adjacency list
	inDegree := make(map[string]int)
	dependents := make(map[string][]string) // action -> actions that depend on it

	// Initialize in-degree for all actions
	for name := range actions {
		inDegree[name] = 0
	}

	// Calculate in-degrees
	for name, actionDeps := range deps {
		for _, dep := range actionDeps {
			// Only count dependencies that exist in this section
			if _, exists := actions[dep]; exists {
				inDegree[name]++
				dependents[dep] = append(dependents[dep], name)
			}
		}
	}

	// Kahn's algorithm with phase tracking
	var phases [][]string
	remaining := len(actions)

	for remaining > 0 {
		// Find all actions with in-degree 0
		var phase []string
		for name, degree := range inDegree {
			if degree == 0 {
				phase = append(phase, name)
			}
		}

		if len(phase) == 0 {
			// Cycle detected - should have been caught by validation
			return nil, fmt.Errorf("cycle detected in action dependencies")
		}

		// Sort phase for deterministic ordering
		sort.Strings(phase)
		phases = append(phases, phase)

		// Remove processed actions and update in-degrees
		for _, name := range phase {
			delete(inDegree, name)
			remaining--

			// Decrease in-degree of dependents
			for _, dependent := range dependents[name] {
				if _, exists := inDegree[dependent]; exists {
					inDegree[dependent]--
				}
			}
		}
	}

	return phases, nil
}

// GetAllActionNames returns all action names in the graph including expanded forEach names.
func (g *Graph) GetAllActionNames() []string {
	names := make([]string, 0, len(g.Actions))
	for name := range g.Actions {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// GetMainActionNames returns only the main section action names.
func (g *Graph) GetMainActionNames() []string {
	var names []string
	for name, action := range g.Actions {
		if action.Section == "actions" {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	return names
}

// GetFinallyActionNames returns only the finally section action names.
func (g *Graph) GetFinallyActionNames() []string {
	var names []string
	for name, action := range g.Actions {
		if action.Section == "finally" {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	return names
}

// GetForEachIterations returns all expanded iteration names for a base action name.
// Returns nil if the action is not a forEach action or doesn't exist.
func (g *Graph) GetForEachIterations(baseName string) []string {
	var iterations []string
	for name, action := range g.Actions {
		if action.ForEachMetadata != nil && action.ForEachMetadata.ExpandedFrom == baseName {
			iterations = append(iterations, name)
		}
	}
	sort.Strings(iterations)
	return iterations
}

// HasDeferredInputs returns true if the action has any deferred inputs.
func (e *ExpandedAction) HasDeferredInputs() bool {
	return len(e.DeferredInputs) > 0
}

// GetOriginalName returns the original action name (before forEach expansion).
func (e *ExpandedAction) GetOriginalName() string {
	if e.ForEachMetadata != nil {
		return e.ForEachMetadata.ExpandedFrom
	}
	return e.ExpandedName
}

// GetExpandedName returns the expanded action name.
// For forEach actions this is "baseName[index]", for regular actions it matches the original name.
func (e *ExpandedAction) GetExpandedName() string {
	return e.ExpandedName
}

// IsForEachIteration returns true if this action is an expanded forEach iteration.
func (e *ExpandedAction) IsForEachIteration() bool {
	return e.ForEachMetadata != nil
}

// TotalPhases returns the total number of execution phases for main actions.
func (g *Graph) TotalPhases() int {
	return len(g.ExecutionOrder)
}

// TotalFinallyPhases returns the total number of execution phases for finally actions.
func (g *Graph) TotalFinallyPhases() int {
	return len(g.FinallyOrder)
}

// GetActionsByPhase returns all actions in a specific execution phase.
func (g *Graph) GetActionsByPhase(phase int) []*ExpandedAction {
	if phase < 0 || phase >= len(g.ExecutionOrder) {
		return nil
	}

	var actions []*ExpandedAction
	for _, name := range g.ExecutionOrder[phase] {
		if action, ok := g.Actions[name]; ok {
			actions = append(actions, action)
		}
	}
	return actions
}

// GetFinallyActionsByPhase returns all finally actions in a specific execution phase.
func (g *Graph) GetFinallyActionsByPhase(phase int) []*ExpandedAction {
	if phase < 0 || phase >= len(g.FinallyOrder) {
		return nil
	}

	var actions []*ExpandedAction
	for _, name := range g.FinallyOrder[phase] {
		if action, ok := g.Actions[name]; ok {
			actions = append(actions, action)
		}
	}
	return actions
}

// parseActionsRefsForGraph extracts action names from __actions.NAME.results patterns.
// This wraps the parseActionsRefsFromString function for use in graph building.
func parseActionsRefsForGraph(s string) []string {
	refs := make(map[string]struct{})
	parseActionsRefsFromString(s, refs)

	result := make([]string, 0, len(refs))
	for name := range refs {
		result = append(result, name)
	}
	return result
}

// buildAliasNames collects all alias names from all workflow sections.
// Returns a deduplicated slice of alias strings used during graph building
// to detect which ValueRefs need deferral (because they reference an alias).
func buildAliasNames(sections ...map[string]*Action) []string {
	aliases := make([]string, 0)
	seen := make(map[string]bool)

	for _, actions := range sections {
		for _, action := range actions {
			if action != nil && action.Alias != "" && !seen[action.Alias] {
				aliases = append(aliases, action.Alias)
				seen[action.Alias] = true
			}
		}
	}

	return aliases
}

// referencesActionsOrAlias checks if a ValueRef references __actions, __cwd, __outputDir, __execution, __request, or any action alias.
// If any is true, the value must be deferred until runtime when action results and executor context are available.
func referencesActionsOrAlias(v *spec.ValueRef, aliasNames []string) bool {
	vars := v.ReferencedVariables()

	if _, ok := vars[celexp.VarActions]; ok {
		return true
	}
	if _, ok := vars["__dynamic_root"]; ok {
		return true
	}
	if _, ok := vars["__dynamic_actions"]; ok {
		return true
	}
	if _, ok := vars[celexp.VarCwd]; ok {
		return true
	}
	if _, ok := vars[celexp.VarOutputDir]; ok {
		return true
	}
	if _, ok := vars[celexp.VarExecution]; ok {
		return true
	}
	if _, ok := vars[celexp.VarRequest]; ok {
		return true
	}

	for _, alias := range aliasNames {
		if _, ok := vars[alias]; ok {
			return true
		}
	}

	return false
}

// conditionReferencesActions checks if a Condition's expression references
// __actions, __cwd, __outputDir, __execution, or any action alias -- meaning it cannot
// be evaluated at graph-build time and must be deferred to the executor.
// __request is invariant across the run and already bound in spec.EvaluateCondition,
// so request-gated conditions evaluate eagerly during BuildGraph.
func conditionReferencesActions(when *spec.Condition, aliasNames []string) bool {
	if when == nil || when.Expr == nil {
		return false
	}

	vars, err := when.Expr.RequiredVariables(context.TODO())
	if err != nil {
		// If we can't parse, assume it references actions (safe fallback).
		return true
	}

	for _, v := range vars {
		switch v {
		case celexp.VarActions, celexp.VarCwd, celexp.VarOutputDir, celexp.VarExecution:
			return true
		}
		for _, alias := range aliasNames {
			if v == alias {
				return true
			}
		}
	}

	return false
}

func recordDeferredWorkflowEnvPreview(
	expanded *ExpandedAction,
	action *Action,
	calls map[string]*spec.Call,
	wfEnv map[string]*spec.ValueRef,
) error {
	if expanded == nil || len(wfEnv) == 0 || !WorkflowEnvHasDeferred(wfEnv) {
		return nil
	}
	overridden := make(map[string]bool)
	if expanded.HasActionEnvOverride {
		switch typed := expanded.ActionEnvOverride.(type) {
		case map[string]any:
			for k := range typed {
				overridden[k] = true
			}
		case map[string]string:
			for k := range typed {
				overridden[k] = true
			}
		default:
			if expanded.ActionEnvOverride != nil {
				return nil
			}
		}
	}
	if action != nil && action.Inputs != nil && action.Inputs["env"] != nil {
		if litMap, ok := action.Inputs["env"].Literal.(map[string]any); ok {
			for k := range litMap {
				overridden[k] = true
			}
		}
	}
	if action != nil && action.HasCall() && calls != nil {
		if def := calls[action.Call]; def != nil && def.Inputs != nil && def.Inputs["env"] != nil {
			if litMap, ok := def.Inputs["env"].Literal.(map[string]any); ok {
				for k := range litMap {
					overridden[k] = true
				}
			}
		}
	}

	keys := make([]string, 0, len(wfEnv))
	for k := range wfEnv {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	for _, k := range keys {
		vr := wfEnv[k]
		if overridden[k] || !WorkflowEnvValueIsDeferred(vr) {
			continue
		}
		dv, err := materializeDeferredWithIter(vr, nil)
		if err != nil {
			return fmt.Errorf("failed to defer workflow.env.%s: %w", k, err)
		}
		dv.WorkflowEnvEntry = true
		if expanded.DeferredInputs == nil {
			expanded.DeferredInputs = make(map[string]*DeferredValue)
		}
		expanded.DeferredInputs["env."+k] = dv
	}
	return nil
}
