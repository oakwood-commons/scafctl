// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package inspect

import (
	"slices"
	"sort"

	"github.com/oakwood-commons/scafctl/pkg/action"
	"github.com/oakwood-commons/scafctl/pkg/solution"
)

// WorkflowGraphNode represents a single workflow action (main or finally)
// projected for phased DAG graph rendering with effective dependencies and
// section-aware phases.
type WorkflowGraphNode struct {
	Name             string   `json:"name" yaml:"name" doc:"Action name" maxLength:"256" example:"build"`
	Provider         string   `json:"provider,omitempty" yaml:"provider,omitempty" doc:"Provider or reusable call target" maxLength:"128" example:"exec"`
	Description      string   `json:"description,omitempty" yaml:"description,omitempty" doc:"Action description" maxLength:"1024" example:"Build artifacts"`
	Section          string   `json:"section" yaml:"section" doc:"Workflow section (actions or finally)" maxLength:"32" example:"actions"`
	Phase            int      `json:"phase" yaml:"phase" doc:"1-based execution phase (finally actions are offset after main phases)" maximum:"1000" example:"1"`
	Stage            string   `json:"stage,omitempty" yaml:"stage,omitempty" doc:"Human-readable stage heading" maxLength:"128" example:"Action Phase 1"`
	Conditional      bool     `json:"conditional,omitempty" yaml:"conditional,omitempty" doc:"Whether execution is guarded by a when condition"`
	DependsOn        []string `json:"dependsOn,omitempty" yaml:"dependsOn,omitempty" doc:"Effective dependency action names (authored, inferred, and barrier)" maxItems:"1000"`
	SameSectionDeps  []string `json:"sameSectionDeps,omitempty" yaml:"sameSectionDeps,omitempty" doc:"Effective same-section dependency action names without cross-section or barrier edges" maxItems:"1000"`
	CrossSectionRefs []string `json:"crossSectionRefs,omitempty" yaml:"crossSectionRefs,omitempty" doc:"References from finally actions into main actions" maxItems:"1000"`
}

// WorkflowGraph is a section-aware phased DAG projection of a solution's
// workflow (covering both actions and finally sections).
type WorkflowGraph struct {
	Solution string              `json:"solution,omitempty" yaml:"solution,omitempty" doc:"Solution name" maxLength:"256" example:"my-solution"`
	Actions  []WorkflowGraphNode `json:"actions" yaml:"actions" doc:"Flattened workflow actions ordered by phase and section" maxItems:"1000"`
}

// BuildWorkflowGraph constructs a static WorkflowGraph from sol's workflow
// including effective dependencies (authored dependsOn plus inferred __actions
// references) across both actions and finally sections. Cleanup actions in
// finally are placed in phases strictly after all main actions and root finally
// actions carry barrier edges from terminal main actions.
func BuildWorkflowGraph(sol *solution.Solution) *WorkflowGraph {
	if sol == nil {
		return &WorkflowGraph{Actions: []WorkflowGraphNode{}}
	}
	var wf *action.Workflow
	if sol.Spec.HasWorkflow() {
		wf = sol.Spec.Workflow
	}
	g := BuildWorkflowGraphFromWorkflow(wf)
	g.Solution = sol.Metadata.Name
	return g
}

// BuildWorkflowGraphFromWorkflow constructs a static WorkflowGraph directly
// from wf without requiring a full Solution or resolved runtime data. Each node
// carries both full graph DependsOn (including finally cross-section and
// barrier edges) and SameSectionDeps (same-section effective dependencies only,
// matching runtime FromActionGraph edges).
func BuildWorkflowGraphFromWorkflow(wf *action.Workflow) *WorkflowGraph {
	g := &WorkflowGraph{
		Actions: []WorkflowGraphNode{},
	}
	if wf == nil {
		return g
	}

	mainDeps := make(map[string][]string, len(wf.Actions))
	mainNames := make([]string, 0, len(wf.Actions))
	for name, act := range wf.Actions {
		if act == nil {
			continue
		}
		mainNames = append(mainNames, name)
		same, _ := action.EffectiveActionDependencies(act, name, wf.Actions, nil)
		mainDeps[name] = same
	}
	sort.Strings(mainNames)

	mainPhases, maxMainPhase := computeStaticPhases(mainNames, mainDeps, wf.Actions)
	terminalMain := findTerminalNodes(mainNames, mainDeps)

	for _, name := range mainNames {
		act := wf.Actions[name]
		sameDeps := slices.Clone(mainDeps[name])
		secPhase := mainPhases[name]
		g.Actions = append(g.Actions, WorkflowGraphNode{
			Name:            name,
			Provider:        workflowActionProviderLabel(act),
			Description:     act.Description,
			Section:         "actions",
			Phase:           secPhase,
			Stage:           action.WorkflowStageLabel("actions", secPhase, maxMainPhase),
			Conditional:     act.When != nil,
			DependsOn:       mainDeps[name],
			SameSectionDeps: sameDeps,
		})
	}

	finallySameDeps := make(map[string][]string, len(wf.Finally))
	finallyCrossRefs := make(map[string][]string, len(wf.Finally))
	finallyNames := make([]string, 0, len(wf.Finally))
	for name, act := range wf.Finally {
		if act == nil {
			continue
		}
		finallyNames = append(finallyNames, name)
		same, cross := action.EffectiveActionDependencies(act, name, wf.Finally, wf.Actions)
		finallySameDeps[name] = same
		finallyCrossRefs[name] = cross
	}
	sort.Strings(finallyNames)

	finallyPhases, maxFinallyPhase := computeStaticPhases(finallyNames, finallySameDeps, wf.Finally)
	for _, name := range finallyNames {
		act := wf.Finally[name]
		sameDeps := slices.Clone(finallySameDeps[name])
		deps := slices.Clone(finallySameDeps[name])
		cross := finallyCrossRefs[name]
		deps = mergeUniqueSorted(deps, cross)
		if maxMainPhase > 0 && len(finallySameDeps[name]) == 0 {
			deps = mergeUniqueSorted(deps, terminalMain)
		}
		finPhase := finallyPhases[name]
		g.Actions = append(g.Actions, WorkflowGraphNode{
			Name:             name,
			Provider:         workflowActionProviderLabel(act),
			Description:      act.Description,
			Section:          "finally",
			Phase:            maxMainPhase + finPhase,
			Stage:            action.WorkflowStageLabel("finally", finPhase, maxFinallyPhase),
			Conditional:      act.When != nil,
			DependsOn:        deps,
			SameSectionDeps:  sameDeps,
			CrossSectionRefs: cross,
		})
	}

	sectionRank := map[string]int{"actions": 0, "finally": 1}
	sort.Slice(g.Actions, func(i, j int) bool {
		if g.Actions[i].Phase != g.Actions[j].Phase {
			return g.Actions[i].Phase < g.Actions[j].Phase
		}
		if sectionRank[g.Actions[i].Section] != sectionRank[g.Actions[j].Section] {
			return sectionRank[g.Actions[i].Section] < sectionRank[g.Actions[j].Section]
		}
		return g.Actions[i].Name < g.Actions[j].Name
	})

	return g
}

func workflowActionProviderLabel(act *action.Action) string {
	if act == nil {
		return ""
	}
	if act.Provider != "" {
		return act.Provider
	}
	if act.Call != "" {
		return "call:" + act.Call
	}
	return ""
}

// computeStaticPhases assigns 1-based topological phases via Kahn's algorithm
// and splits each phase around bidirectional `exclusive` constraints using the
// same deterministic greedy graph coloring as action.BuildGraph. Any nodes
// participating in a dependency cycle are placed in a trailing phase after all
// acyclic nodes so inspection graphs always render without failing.
func computeStaticPhases(names []string, deps map[string][]string, actions map[string]*action.Action) (map[string]int, int) {
	phases := make(map[string]int, len(names))
	if len(names) == 0 {
		return phases, 0
	}

	inDegree := make(map[string]int, len(names))
	dependents := make(map[string][]string, len(names))
	nameSet := make(map[string]bool, len(names))
	for _, n := range names {
		nameSet[n] = true
		inDegree[n] = 0
	}
	for _, n := range names {
		for _, dep := range deps[n] {
			if nameSet[dep] {
				inDegree[n]++
				dependents[dep] = append(dependents[dep], n)
			}
		}
	}

	var rawPhases [][]string
	assigned := make(map[string]bool, len(names))
	remaining := len(names)
	for remaining > 0 {
		var ready []string
		for _, n := range names {
			if !assigned[n] && inDegree[n] == 0 {
				ready = append(ready, n)
			}
		}
		if len(ready) == 0 {
			var cyclic []string
			for _, n := range names {
				if !assigned[n] {
					cyclic = append(cyclic, n)
					assigned[n] = true
				}
			}
			rawPhases = append(rawPhases, cyclic)
			break
		}
		for _, n := range ready {
			assigned[n] = true
			remaining--
			for _, depOf := range dependents[n] {
				inDegree[depOf]--
			}
		}
		rawPhases = append(rawPhases, ready)
	}

	aliasToName := make(map[string]string)
	for name, act := range actions {
		if act != nil && act.Alias != "" {
			aliasToName[act.Alias] = name
		}
	}

	phaseNum := 0
	for _, rawPhase := range rawPhases {
		for _, subPhase := range splitStaticPhaseForExclusive(rawPhase, actions, aliasToName) {
			phaseNum++
			for _, n := range subPhase {
				phases[n] = phaseNum
			}
		}
	}
	return phases, phaseNum
}

// splitStaticPhaseForExclusive partitions a single topological phase into
// sequential sub-phases so actions declaring mutual exclusivity never share a
// parallel stage, matching runtime scheduling in pkg/action/graph.go.
func splitStaticPhaseForExclusive(phase []string, actions map[string]*action.Action, aliasToName map[string]string) [][]string {
	if len(phase) <= 1 {
		return [][]string{phase}
	}

	inPhase := make(map[string]struct{}, len(phase))
	for _, name := range phase {
		inPhase[name] = struct{}{}
	}

	conflicts := make(map[string]map[string]struct{}, len(phase))
	for _, name := range phase {
		conflicts[name] = make(map[string]struct{})
	}

	hasConflicts := false
	for _, name := range phase {
		act := actions[name]
		if act == nil {
			continue
		}
		for _, excl := range act.Exclusive {
			target := excl
			if canonical, ok := aliasToName[excl]; ok {
				target = canonical
			}
			if target == name {
				continue
			}
			if _, ok := inPhase[target]; ok {
				conflicts[name][target] = struct{}{}
				conflicts[target][name] = struct{}{}
				hasConflicts = true
			}
		}
	}
	if !hasConflicts {
		return [][]string{phase}
	}

	color := make(map[string]int, len(phase))
	for _, name := range phase {
		color[name] = -1
	}

	for _, name := range phase {
		used := make(map[int]struct{})
		for neighbor := range conflicts[name] {
			if c := color[neighbor]; c >= 0 {
				used[c] = struct{}{}
			}
		}
		c := 0
		for {
			if _, exists := used[c]; !exists {
				break
			}
			c++
		}
		color[name] = c
	}

	var subPhases [][]string
	for _, name := range phase {
		c := color[name]
		for len(subPhases) <= c {
			subPhases = append(subPhases, nil)
		}
		subPhases[c] = append(subPhases[c], name)
	}
	return subPhases
}

func findTerminalNodes(names []string, deps map[string][]string) []string {
	if len(names) == 0 {
		return nil
	}
	hasDependent := make(map[string]bool, len(names))
	for _, n := range names {
		for _, d := range deps[n] {
			hasDependent[d] = true
		}
	}
	var terminal []string
	for _, n := range names {
		if !hasDependent[n] {
			terminal = append(terminal, n)
		}
	}
	sort.Strings(terminal)
	return terminal
}

func mergeUniqueSorted(base, extra []string) []string {
	if len(extra) == 0 {
		return base
	}
	seen := make(map[string]struct{}, len(base))
	out := make([]string, 0, len(base))
	for _, s := range base {
		if _, ok := seen[s]; !ok {
			seen[s] = struct{}{}
			out = append(out, s)
		}
	}
	for _, s := range extra {
		if _, ok := seen[s]; !ok {
			seen[s] = struct{}{}
			out = append(out, s)
		}
	}
	sort.Strings(out)
	return out
}
