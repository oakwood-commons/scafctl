// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package dryrun

import (
	"slices"
	"sort"
)

// GraphView is a non-mutating projection of Report tailored for single-namespace
// phased DAG visualization (such as `-o graph`). Finally-section actions have
// their phase numbers offset after all main-section phases and root finally
// actions receive barrier edges from terminal main actions so cleanup always
// renders strictly after the main workflow without altering native JSON/YAML
// Report semantics.
type GraphView struct {
	Solution     string         `json:"solution" yaml:"solution"`
	Version      string         `json:"version,omitempty" yaml:"version,omitempty"`
	HasWorkflow  bool           `json:"hasWorkflow" yaml:"hasWorkflow"`
	TotalActions int            `json:"totalActions" yaml:"totalActions"`
	TotalPhases  int            `json:"totalPhases" yaml:"totalPhases"`
	ActionPlan   []WhatIfAction `json:"actionPlan,omitempty" yaml:"actionPlan,omitempty"`
	Warnings     []string       `json:"warnings,omitempty" yaml:"warnings,omitempty"`
}

// BuildGraphView projects report into a section-aware GraphView without
// mutating report.
func BuildGraphView(report *Report) *GraphView {
	if report == nil {
		return &GraphView{}
	}

	view := &GraphView{
		Solution:     report.Solution,
		Version:      report.Version,
		HasWorkflow:  report.HasWorkflow,
		TotalActions: report.TotalActions,
		TotalPhases:  report.TotalPhases,
		Warnings:     slices.Clone(report.Warnings),
	}
	if len(report.ActionPlan) == 0 {
		return view
	}

	maxMainPhase := 0
	mainNames := make(map[string]bool)
	mainHasDependent := make(map[string]bool)
	for _, act := range report.ActionPlan {
		if act.Section == "finally" {
			continue
		}
		mainNames[act.Name] = true
		if act.Phase > maxMainPhase {
			maxMainPhase = act.Phase
		}
		for _, dep := range act.Dependencies {
			mainHasDependent[dep] = true
		}
	}

	var terminalMain []string
	for name := range mainNames {
		if !mainHasDependent[name] {
			terminalMain = append(terminalMain, name)
		}
	}
	sort.Strings(terminalMain)

	projected := make([]WhatIfAction, len(report.ActionPlan))
	maxTotalPhase := maxMainPhase
	for i, act := range report.ActionPlan {
		entry := act
		entry.Dependencies = slices.Clone(act.Dependencies)
		entry.CrossSectionRefs = slices.Clone(act.CrossSectionRefs)

		if act.Section == "finally" {
			basePhase := act.Phase
			if basePhase <= 0 {
				basePhase = 1
			}
			entry.Phase = maxMainPhase + basePhase

			// Preserve cross-section edges and enforce the main-to-finally
			// ordering barrier on root finally actions.
			var validCross []string
			for _, ref := range act.CrossSectionRefs {
				if mainNames[ref] {
					validCross = append(validCross, ref)
				}
			}
			entry.Dependencies = mergeUniqueStrings(entry.Dependencies, validCross)
			if maxMainPhase > 0 && len(act.Dependencies) == 0 {
				entry.Dependencies = mergeUniqueStrings(entry.Dependencies, terminalMain)
			}
		}

		if entry.Phase > maxTotalPhase {
			maxTotalPhase = entry.Phase
		}
		projected[i] = entry
	}

	view.ActionPlan = projected
	view.TotalPhases = maxTotalPhase
	return view
}

func mergeUniqueStrings(base, extra []string) []string {
	if len(extra) == 0 {
		return base
	}
	seen := make(map[string]struct{}, len(base)+len(extra))
	out := make([]string, 0, len(base)+len(extra))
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
