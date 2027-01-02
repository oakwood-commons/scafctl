// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package action

import (
	"fmt"
	"sort"

	"github.com/oakwood-commons/scafctl/pkg/spec"
	"k8s.io/apimachinery/pkg/util/sets"
)

// FilterWorkflowActions returns a new Workflow containing only the specified
// actions and their transitive dependencies (both declared dependsOn entries
// and same-section dependencies inferred from __actions references). Finally
// actions are always included regardless of the filter. When targetNames is
// empty, explicit actions (and their exclusive dependents) are excluded; any
// non-explicit action whose transitive deps include an explicit action will
// still pull that explicit action into the result.
//
// An error is returned if any target name does not match an action in the
// workflow's actions section.
func FilterWorkflowActions(w *Workflow, targetNames []string) (*Workflow, error) {
	if w == nil {
		return w, nil
	}

	if len(targetNames) == 0 {
		// Exclude explicit actions from bare invocations, but preserve
		// dependency closure: start from all non-explicit actions, then
		// collect their transitive deps (which may include explicit ones).
		hasExplicit := false
		for _, act := range w.Actions {
			if act != nil && act.Explicit {
				hasExplicit = true
				break
			}
		}
		if !hasExplicit {
			return w, nil
		}

		roots := make([]string, 0, len(w.Actions))
		for name, act := range w.Actions {
			if act != nil && !act.Explicit {
				roots = append(roots, name)
			}
		}
		needed := collectActionClosure(w.Actions, roots)

		filtered := &Workflow{
			Env:              w.Env,
			Actions:          make(map[string]*Action, len(needed)),
			Finally:          w.Finally,
			Outputs:          w.Outputs,
			DefaultOutputDir: w.DefaultOutputDir,
			ResultSchemaMode: w.ResultSchemaMode,
			AllAliases:       w.EffectiveAliasMap(),
		}
		for name := range needed {
			filtered.Actions[name] = w.Actions[name]
		}
		return filtered, nil
	}

	// Build alias -> canonical name map for resolving targetNames.
	aliasMap := make(map[string]string)
	for name, a := range w.Actions {
		if a != nil && a.Alias != "" {
			aliasMap[a.Alias] = name
		}
	}

	// Resolve target names (may be aliases) and validate existence
	resolved := make([]string, 0, len(targetNames))
	for _, t := range targetNames {
		name := t
		if canonical, ok := aliasMap[t]; ok {
			name = canonical
		}
		if act, exists := w.Actions[name]; !exists || act == nil {
			available := VisibleActionNames(w.Actions, false)
			return nil, fmt.Errorf("action %q not found in workflow (available: %v)", t, available)
		}
		resolved = append(resolved, name)
	}

	needed := collectActionClosure(w.Actions, resolved)

	// Build filtered actions map preserving only needed actions
	filtered := make(map[string]*Action, len(needed))
	for name := range needed {
		filtered[name] = w.Actions[name]
	}

	return &Workflow{
		Env:              w.Env,
		Actions:          filtered,
		Finally:          w.Finally,
		Outputs:          w.Outputs,
		DefaultOutputDir: w.DefaultOutputDir,
		ResultSchemaMode: w.ResultSchemaMode,
		AllAliases:       w.EffectiveAliasMap(),
	}, nil
}

func collectActionClosure(actions map[string]*Action, roots []string) map[string]bool {
	needed := make(map[string]bool)
	var collectDeps func(name string)
	collectDeps = func(name string) {
		if needed[name] {
			return
		}
		a, exists := actions[name]
		if !exists || a == nil {
			return
		}
		needed[name] = true
		for _, dep := range a.DependsOn {
			collectDeps(dep)
		}
		for _, dep := range inferredActionDeps(a, name, actions) {
			collectDeps(dep)
		}
	}
	for _, root := range roots {
		collectDeps(root)
	}
	return needed
}

// AllActionsExplicit reports whether w declares at least one non-nil regular
// action and every non-nil regular action has Explicit set to true.
func AllActionsExplicit(w *Workflow) bool {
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

// HasFinallyActions reports whether w declares at least one non-nil action in
// workflow.finally.
func HasFinallyActions(w *Workflow) bool {
	if w == nil {
		return false
	}
	for _, act := range w.Finally {
		if act != nil {
			return true
		}
	}
	return false
}

// HasWorkflowOutputs reports whether w declares at least one non-nil output in
// workflow.outputs.
func HasWorkflowOutputs(w *Workflow) bool {
	if w == nil {
		return false
	}
	for _, out := range w.Outputs {
		if out != nil {
			return true
		}
	}
	return false
}

// VisibleActionNames returns sorted non-nil action names from actions. When
// includeInternal is false, actions with Internal set to true are omitted
// whenever at least one non-internal action exists; if every non-nil action is
// internal, all non-nil action names are returned as a fallback.
func VisibleActionNames(actions map[string]*Action, includeInternal bool) []string {
	if len(actions) == 0 {
		return []string{}
	}
	available := make([]string, 0, len(actions))
	allNames := make([]string, 0, len(actions))
	for name, act := range actions {
		if act == nil {
			continue
		}
		allNames = append(allNames, name)
		if includeInternal || !act.Internal {
			available = append(available, name)
		}
	}
	if len(available) == 0 {
		available = allNames
	}
	sort.Strings(available)
	return available
}

// ReferencedActionNames returns the set of regular workflow action names in
// w.Actions that are transitively reachable via dependsOn or __actions starting
// from default or public entrypoints (actions where Explicit is false or
// Internal is false). Disconnected internal+explicit cycles, dead chains, and
// w.Finally-only references are excluded because FilterWorkflowActions never
// schedules them on bare or public-entrypoint invocations.
func ReferencedActionNames(w *Workflow) map[string]bool {
	if w == nil || len(w.Actions) == 0 {
		return map[string]bool{}
	}

	roots := make([]string, 0, len(w.Actions))
	for name, act := range w.Actions {
		if act != nil && (!act.Explicit || !act.Internal) {
			roots = append(roots, name)
		}
	}
	if len(roots) == 0 {
		return map[string]bool{}
	}
	return collectActionClosure(w.Actions, roots)
}

// EffectiveActionDependencies returns the sorted, deduplicated effective
// dependencies of action a within sectionActions (authored dependsOn plus
// inferred same-section __actions references, resolving action aliases) and
// sorted cross-section __actions references resolved against
// otherSectionActions (for example, finally actions referencing main actions).
func EffectiveActionDependencies(
	a *Action,
	selfName string,
	sectionActions map[string]*Action,
	otherSectionActions map[string]*Action,
) (sameSection, crossSection []string) {
	if a == nil {
		return nil, nil
	}

	sectionAliases := buildSectionAliasMap(sectionActions)
	otherAliases := buildSectionAliasMap(otherSectionActions)

	sameSet := sets.Set[string]{}
	crossSet := sets.Set[string]{}

	resolveIn := func(raw string, actions map[string]*Action, aliases map[string]string) (string, bool) {
		if raw == "" {
			return "", false
		}
		if _, ok := actions[raw]; ok {
			return raw, true
		}
		if canonical, ok := aliases[raw]; ok {
			if _, exists := actions[canonical]; exists {
				return canonical, true
			}
		}
		return "", false
	}

	addCandidate := func(raw string) {
		if name, ok := resolveIn(raw, sectionActions, sectionAliases); ok {
			if name != selfName {
				sameSet.Insert(name)
			}
			return
		}
		if name, ok := resolveIn(raw, otherSectionActions, otherAliases); ok {
			if name != selfName {
				crossSet.Insert(name)
			}
		}
	}

	for _, dep := range a.DependsOn {
		addCandidate(dep)
	}
	for _, ref := range collectActionExpressionRefs(a) {
		addCandidate(ref)
	}

	return sets.List(sameSet), sets.List(crossSet)
}

func buildSectionAliasMap(actions map[string]*Action) map[string]string {
	if len(actions) == 0 {
		return nil
	}
	aliases := make(map[string]string)
	for name, act := range actions {
		if act != nil && act.Alias != "" {
			aliases[act.Alias] = name
		}
	}
	return aliases
}

func collectActionExpressionRefs(a *Action) []string {
	if a == nil {
		return nil
	}
	refs := sets.Set[string]{}
	for _, v := range a.Inputs {
		if v != nil {
			refs.Insert(extractActionsRefsFromValueRef(v)...)
		}
	}
	for _, v := range a.Args {
		if v != nil {
			refs.Insert(extractActionsRefsFromValueRef(v)...)
		}
	}
	if a.When != nil && a.When.Expr != nil {
		refs.Insert(parseActionsRefsForGraph(string(*a.When.Expr))...)
	}
	if a.ForEach != nil && a.ForEach.In != nil {
		refs.Insert(extractActionsRefsFromValueRef(a.ForEach.In)...)
	}
	if a.Retry != nil {
		if a.Retry.RetryIf != nil {
			refs.Insert(parseActionsRefsForGraph(string(*a.Retry.RetryIf))...)
		}
		if a.Retry.Until != nil {
			refs.Insert(parseActionsRefsForGraph(string(*a.Retry.Until))...)
		}
	}
	return sets.List(refs)
}

// inferredActionDeps returns sorted same-section action names referenced via
// __actions.<name> in inputs, call args, when conditions, forEach.in, or retry
// conditions (retryIf and until), matching computeEffectiveDependencies in BuildGraph.
func inferredActionDeps(a *Action, selfName string, sectionActions map[string]*Action) []string {
	if a == nil {
		return nil
	}
	sectionAliases := buildSectionAliasMap(sectionActions)
	deps := sets.Set[string]{}
	for _, raw := range collectActionExpressionRefs(a) {
		if raw == "" || raw == selfName {
			continue
		}
		if _, exists := sectionActions[raw]; exists {
			deps.Insert(raw)
			continue
		}
		if canonical, ok := sectionAliases[raw]; ok && canonical != selfName {
			deps.Insert(canonical)
		}
	}
	return sets.List(deps)
}

// ExtractOutputActionRefs returns sorted canonical action names referenced by
// vr via __actions.<name>, __actions["<name>"], Go template `index .__actions`,
// or top-level action aliases resolved through aliasMap.
func ExtractOutputActionRefs(vr *spec.ValueRef, aliasMap map[string]string) []string {
	if vr == nil {
		return nil
	}
	refSet := make(map[string]struct{})
	extractRefsFromValueRef(vr, refSet)

	canonical := make(map[string]struct{}, len(refSet))
	for raw := range refSet {
		if target, isAlias := aliasMap[raw]; isAlias {
			canonical[target] = struct{}{}
		} else {
			canonical[raw] = struct{}{}
		}
	}
	for _, alias := range collectTopLevelActionAliasRefs(vr, aliasMap) {
		if target, ok := aliasMap[alias]; ok {
			canonical[target] = struct{}{}
		}
	}
	if len(canonical) == 0 {
		return nil
	}
	sorted := make([]string, 0, len(canonical))
	for ref := range canonical {
		sorted = append(sorted, ref)
	}
	sort.Strings(sorted)
	return sorted
}
