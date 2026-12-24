// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package dryrun

import (
	"slices"
	"sort"

	"github.com/oakwood-commons/scafctl/pkg/action"
)

// GraphAction extends WhatIfAction with a section-aware stage heading for
// phased DAG rendering without altering native JSON/YAML Report output.
type GraphAction struct {
	WhatIfAction `yaml:",inline"`
	Stage        string `json:"stage,omitempty" yaml:"stage,omitempty" doc:"Human-readable stage heading" maxLength:"128" example:"Action Phase 1"`
}

// GraphView is a non-mutating projection of Report tailored for single-namespace
// phased DAG visualization (such as `-o graph`). Finally-section actions have
// their phase numbers offset after all main-section phases and root finally
// actions receive barrier edges from terminal main actions so cleanup always
// renders strictly after the main workflow without altering native JSON/YAML
// Report semantics.
type GraphView struct {
	Solution     string        `json:"solution" yaml:"solution" doc:"Solution name" maxLength:"256" example:"my-solution"`
	Version      string        `json:"version,omitempty" yaml:"version,omitempty" doc:"Solution version" maxLength:"64" example:"1.0.0"`
	HasWorkflow  bool          `json:"hasWorkflow" yaml:"hasWorkflow" doc:"Whether the solution has a workflow"`
	TotalActions int           `json:"totalActions" yaml:"totalActions" doc:"Total number of planned actions" maximum:"1000" example:"5"`
	TotalPhases  int           `json:"totalPhases" yaml:"totalPhases" doc:"Total number of execution phases" maximum:"100" example:"3"`
	ActionPlan   []GraphAction `json:"actionPlan,omitempty" yaml:"actionPlan,omitempty" doc:"Section-aware planned actions for DAG rendering" maxItems:"1000"`
	Warnings     []string      `json:"warnings,omitempty" yaml:"warnings,omitempty" doc:"Warnings about the dry-run" maxItems:"100"`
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
	maxFinallyPhase := 0
	mainNames := make(map[string]bool)
	mainHasDependent := make(map[string]bool)
	for _, act := range report.ActionPlan {
		if act.Section == "finally" {
			fp := max(act.Phase, 1)
			if fp > maxFinallyPhase {
				maxFinallyPhase = fp
			}
			continue
		}
		mainNames[act.Name] = true
		mp := max(act.Phase, 1)
		if mp > maxMainPhase {
			maxMainPhase = mp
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

	projected := make([]GraphAction, len(report.ActionPlan))
	maxTotalPhase := maxMainPhase
	for i, act := range report.ActionPlan {
		entry := act
		entry.Dependencies = slices.Clone(act.Dependencies)
		entry.CrossSectionRefs = slices.Clone(act.CrossSectionRefs)

		var stage string
		if act.Section == "finally" {
			basePhase := max(act.Phase, 1)
			entry.Phase = maxMainPhase + basePhase
			stage = action.WorkflowStageLabel("finally", basePhase, maxFinallyPhase)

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
		} else {
			entry.Phase = max(act.Phase, 1)
			stage = action.WorkflowStageLabel("actions", entry.Phase, maxMainPhase)
		}

		if entry.Phase > maxTotalPhase {
			maxTotalPhase = entry.Phase
		}
		projected[i] = GraphAction{
			WhatIfAction: entry,
			Stage:        stage,
		}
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
