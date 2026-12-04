// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package action

import (
	"fmt"
	"sort"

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
			ResultSchemaMode: w.ResultSchemaMode,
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
		ResultSchemaMode: w.ResultSchemaMode,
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

// inferredActionDeps returns sorted same-section action names referenced via
// __actions.<name> in inputs, call args, when conditions, or retry conditions
// (retryIf and until), matching computeEffectiveDependencies in BuildGraph.
func inferredActionDeps(a *Action, selfName string, sectionActions map[string]*Action) []string {
	if a == nil {
		return nil
	}
	deps := sets.Set[string]{}
	addCandidate := func(raw string) {
		if raw == "" || raw == selfName {
			return
		}
		if _, exists := sectionActions[raw]; exists {
			deps.Insert(raw)
		}
	}

	for _, v := range a.Inputs {
		if v == nil {
			continue
		}
		for _, ref := range extractActionsRefsFromValueRef(v) {
			addCandidate(ref)
		}
	}

	for _, v := range a.Args {
		if v == nil {
			continue
		}
		for _, ref := range extractActionsRefsFromValueRef(v) {
			addCandidate(ref)
		}
	}

	if a.When != nil && a.When.Expr != nil {
		for _, ref := range parseActionsRefsForGraph(string(*a.When.Expr)) {
			addCandidate(ref)
		}
	}

	if a.Retry != nil {
		if a.Retry.RetryIf != nil {
			for _, ref := range parseActionsRefsForGraph(string(*a.Retry.RetryIf)) {
				addCandidate(ref)
			}
		}
		if a.Retry.Until != nil {
			for _, ref := range parseActionsRefsForGraph(string(*a.Retry.Until)) {
				addCandidate(ref)
			}
		}
	}

	return sets.List(deps)
}
