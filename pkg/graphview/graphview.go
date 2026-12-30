// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

// Package graphview adapts resolver dependency graphs, action execution graphs,
// dry-run WhatIf plans, and resolver execution snapshots into a unified
// x-kvx-graph document and JSON display schema for terminal DAG rendering and
// interactive exploration.
package graphview

import (
	_ "embed"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/oakwood-commons/scafctl/pkg/action"
	"github.com/oakwood-commons/scafctl/pkg/dryrun"
	"github.com/oakwood-commons/scafctl/pkg/resolver"
	"github.com/oakwood-commons/scafctl/pkg/terminal/format"
	"github.com/oakwood-commons/scafctl/pkg/terminal/kvx"
)

//go:embed graph_schema.json
var graphSchemaJSON []byte

// SchemaJSON returns the embedded JSON Schema containing x-kvx-graph and
// x-kvx-detail extensions for rendering View documents with kvx.
func SchemaJSON() []byte {
	return graphSchemaJSON
}

// LiveNavigationHint summarizes keyboard navigation and exit actions in live
// interactive graph views.
const LiveNavigationHint = "Select a node to inspect results, q to quit"

// FormatCompletionBanner formats a concise post-run completion banner with
// elapsed time and outcome counts for live interactive graph views.
func FormatCompletionBanner(status, elapsed string, succeeded, failed, skipped int) string {
	switch NormalizeStatus(status) {
	case "failed":
		return fmt.Sprintf("Failed in %s (%d failed, %d succeeded, %d skipped)", elapsed, failed, succeeded, skipped)
	case "warning":
		if failed > 0 {
			return fmt.Sprintf("Completed with warnings in %s (%d failed, %d succeeded, %d skipped)", elapsed, failed, succeeded, skipped)
		}
		return fmt.Sprintf("Completed with warnings in %s (%d succeeded, %d skipped)", elapsed, succeeded, skipped)
	case "skipped":
		if failed > 0 {
			return fmt.Sprintf("Cancelled in %s (%d failed, %d succeeded, %d skipped)", elapsed, failed, succeeded, skipped)
		}
		return fmt.Sprintf("Cancelled in %s (%d succeeded, %d skipped)", elapsed, succeeded, skipped)
	default:
		return fmt.Sprintf("Completed in %s (%d succeeded, %d skipped)", elapsed, succeeded, skipped)
	}
}

// View is the root x-kvx-graph document rendered by kvx FormatGraph and
// interactive graph views.
type View struct {
	Title   string         `json:"title" yaml:"title" doc:"Graph view title" maxLength:"256" example:"Resolver Dependency Graph"`
	Banner  string         `json:"banner,omitempty" yaml:"banner,omitempty" doc:"Post-run completion status banner" maxLength:"512" example:"Completed in 12ms (3 succeeded, 1 skipped)"`
	Nodes   []Node         `json:"nodes" yaml:"nodes" doc:"Ordered DAG nodes" maxItems:"10000"`
	Summary map[string]any `json:"summary,omitempty" yaml:"summary,omitempty" doc:"Graph summary metadata"`
}

// ExecutionOptions configures redaction and sensitivity metadata when building
// an execution-enriched graph view.
type ExecutionOptions struct {
	// SensitiveNames marks spec-declared or credential-backed sensitive resolvers.
	SensitiveNames map[string]bool
	// ShowSensitive preserves ValueSizeBytes for non-credential sensitive resolvers.
	ShowSensitive bool
	// RedactString scrubs sensitive or credential substrings from error messages
	// and failed-attempt diagnostics.
	RedactString func(string) string
	// ValidationWarn maps validation-failed resolver statuses to "warning"
	// rather than "failed" when non-fatal validation allows workflow execution
	// to continue.
	ValidationWarn bool
}

// FailedAttempt records a failed provider attempt attached to a graph node.
type FailedAttempt struct {
	Provider   string `json:"provider" yaml:"provider" doc:"Provider name" maxLength:"128" example:"http"`
	SourceStep int    `json:"sourceStep,omitempty" yaml:"sourceStep,omitempty" doc:"Source step index" maximum:"100" example:"0"`
	Error      string `json:"error" yaml:"error" doc:"Failure message" maxLength:"4096" example:"timeout"`
	Duration   string `json:"duration,omitempty" yaml:"duration,omitempty" doc:"Attempt duration" maxLength:"32" example:"50ms"`
	Timestamp  string `json:"timestamp,omitempty" yaml:"timestamp,omitempty" doc:"Attempt timestamp" maxLength:"64" example:"2026-01-01T00:00:00Z"`
}

// OutputItem represents a single named workflow output displayed in the
// terminal Outputs graph node detail table.
type OutputItem struct {
	Name  string `json:"name" yaml:"name" doc:"Output name" maxLength:"256" example:"endpoint"`
	Value any    `json:"value" yaml:"value" doc:"Resolved output value (redacted when sensitive)"`
}

// ResolverItem represents a single resolver's status, timing, value, and error
// displayed in the workflow Resolvers stage node detail table.
type ResolverItem struct {
	Name     string `json:"name" yaml:"name" doc:"Resolver name" maxLength:"256" example:"env"`
	Phase    int    `json:"phase" yaml:"phase" doc:"1-based resolver execution phase" maximum:"1000" example:"1"`
	Status   string `json:"status" yaml:"status" doc:"Semantic resolver execution status" maxLength:"32" example:"succeeded"`
	Duration string `json:"duration,omitempty" yaml:"duration,omitempty" doc:"Resolver execution duration" maxLength:"32" example:"15ms"`
	Value    any    `json:"value,omitempty" yaml:"value,omitempty" doc:"Resolved value (redacted when sensitive)"`
	Error    string `json:"error,omitempty" yaml:"error,omitempty" doc:"Scrubbed resolver failure message" maxLength:"4096" example:"validation failed"`
}

// Node represents one phased node in an x-kvx-graph DAG.
type Node struct {
	ID               string          `json:"id" yaml:"id" doc:"Unique node identifier" maxLength:"256" example:"config"`
	Label            string          `json:"label,omitempty" yaml:"label,omitempty" doc:"Display label" maxLength:"256" example:"config"`
	Kind             string          `json:"kind,omitempty" yaml:"kind,omitempty" doc:"Node kind (resolver, resolvers, action, finally, outputs, summary)" maxLength:"32" example:"resolver"`
	Phase            int             `json:"phase" yaml:"phase" doc:"1-based execution phase" maximum:"1000" example:"1"`
	Stage            string          `json:"stage,omitempty" yaml:"stage,omitempty" doc:"Human-readable stage heading" maxLength:"128" example:"Action Phase 1"`
	DependsOn        []string        `json:"dependsOn,omitempty" yaml:"dependsOn,omitempty" doc:"Upstream dependency node IDs" maxItems:"1000"`
	Status           string          `json:"status,omitempty" yaml:"status,omitempty" doc:"Semantic execution status" maxLength:"32" example:"succeeded"`
	RunStatus        string          `json:"runStatus,omitempty" yaml:"runStatus,omitempty" doc:"Completion banner summary for terminal nodes" maxLength:"512" example:"Completed in 12ms (3 succeeded, 1 skipped)"`
	Duration         string          `json:"duration,omitempty" yaml:"duration,omitempty" doc:"Execution duration" maxLength:"32" example:"120ms"`
	Subtitle         string          `json:"subtitle,omitempty" yaml:"subtitle,omitempty" doc:"Secondary metadata shown on the graph card" maxLength:"256" example:"120ms"`
	WouldDo          string          `json:"wouldDo,omitempty" yaml:"wouldDo,omitempty" doc:"Dry-run WhatIf description" maxLength:"1024" example:"Would execute command build.sh"`
	Provider         string          `json:"provider,omitempty" yaml:"provider,omitempty" doc:"Primary provider name" maxLength:"128" example:"static"`
	Section          string          `json:"section,omitempty" yaml:"section,omitempty" doc:"Workflow section (actions or finally)" maxLength:"32" example:"actions"`
	Type             string          `json:"type,omitempty" yaml:"type,omitempty" doc:"Resolver value type" maxLength:"64" example:"string"`
	Conditional      bool            `json:"conditional,omitempty" yaml:"conditional,omitempty" doc:"Whether execution is guarded by a when condition"`
	OnCriticalPath   bool            `json:"onCriticalPath,omitempty" yaml:"onCriticalPath,omitempty" doc:"Whether the node lies on the dependency critical path"`
	ProviderCalls    int             `json:"providerCalls,omitempty" yaml:"providerCalls,omitempty" doc:"Number of provider calls executed" maximum:"10000" example:"1"`
	Value            any             `json:"value,omitempty" yaml:"value,omitempty" doc:"Resolved value (redacted when sensitive)"`
	ValueSizeBytes   int64           `json:"valueSizeBytes,omitempty" yaml:"valueSizeBytes,omitempty" doc:"Serialized value size in bytes" maximum:"1073741824" example:"64"`
	Sensitive        bool            `json:"sensitive,omitempty" yaml:"sensitive,omitempty" doc:"Whether the value is sensitive or redacted"`
	Error            string          `json:"error,omitempty" yaml:"error,omitempty" doc:"Failure message" maxLength:"4096" example:"connection refused"`
	FailedAttempts   []FailedAttempt `json:"failedAttempts,omitempty" yaml:"failedAttempts,omitempty" doc:"Failed provider attempts" maxItems:"100"`
	CrossSectionRefs []string        `json:"crossSectionRefs,omitempty" yaml:"crossSectionRefs,omitempty" doc:"Informational cross-section references" maxItems:"1000"`
	ForEachFrom      string          `json:"forEachFrom,omitempty" yaml:"forEachFrom,omitempty" doc:"Base action name for forEach expansions" maxLength:"256" example:"deploy"`
	Inputs           map[string]any  `json:"inputs,omitempty" yaml:"inputs,omitempty" doc:"Materialized inputs"`
	DeferredInputs   []string        `json:"deferredInputs,omitempty" yaml:"deferredInputs,omitempty" doc:"Input keys deferred to runtime"`
	Output           string          `json:"output,omitempty" yaml:"output,omitempty" doc:"Captured stdout/stderr output preview" maxLength:"65536"`
	Resolvers        []ResolverItem  `json:"resolvers,omitempty" yaml:"resolvers,omitempty" doc:"Per-resolver execution summary items" maxItems:"10000"`
	Outputs          []OutputItem    `json:"outputs,omitempty" yaml:"outputs,omitempty" doc:"Workflow outputs summary items" maxItems:"1000"`
}

// NormalizeStatus maps scafctl execution status strings onto kvx's semantic
// status tokens (for example, "success" -> "succeeded").
func NormalizeStatus(status string) string {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "success", "succeeded", "up-to-date":
		return "succeeded"
	case "partial-success", "partial_success":
		return "warning"
	case "failed", "failure", "error", "timeout":
		return "failed"
	case "skipped", "cancelled", "canceled":
		return "skipped"
	case "running", "in_progress", "in-progress":
		return "running"
	case "pending", "queued", "waiting", "stale":
		return "pending"
	default:
		return strings.TrimSpace(status)
	}
}

// FilterWhere filters view.Nodes using a per-item CEL boolean expression while
// preserving the View wrapper structure for x-kvx-graph rendering.
func FilterWhere(view *View, where string) (*View, error) {
	if view == nil || where == "" {
		return view, nil
	}
	filtered, err := kvx.FilterSliceWhere(where, view.Nodes, nil)
	if err != nil {
		return nil, err
	}
	out := *view
	out.Nodes = filtered
	return &out, nil
}

// FromResolverGraph converts a static resolver dependency graph into a View.
func FromResolverGraph(graph *resolver.Graph) *View {
	view := &View{
		Title: "Resolver Dependency Graph",
		Nodes: []Node{},
	}
	if graph == nil {
		return view
	}

	critSet := make(map[string]bool)
	if graph.Stats != nil {
		for _, name := range graph.Stats.CriticalPath {
			critSet[name] = true
		}
		view.Summary = map[string]any{
			"totalResolvers":  graph.Stats.TotalResolvers,
			"totalPhases":     graph.Stats.TotalPhases,
			"maxParallelism":  graph.Stats.MaxParallelism,
			"avgDependencies": graph.Stats.AvgDependencies,
			"criticalPath":    slices.Clone(graph.Stats.CriticalPath),
			"criticalDepth":   graph.Stats.CriticalDepth,
		}
	}

	nodes := make([]Node, 0, len(graph.Nodes))
	for _, gn := range graph.Nodes {
		if gn == nil {
			continue
		}
		phase := gn.Phase
		if phase <= 0 {
			phase = 1
		}
		deps := uniqueSortedDeps(gn.Dependencies)
		onCrit := critSet[gn.Name]

		var subParts []string
		if gn.Type != "" {
			subParts = append(subParts, string(gn.Type))
		}
		if gn.Conditional {
			subParts = append(subParts, "conditional")
		}
		if onCrit {
			subParts = append(subParts, "critical")
		}

		nodes = append(nodes, Node{
			ID:             gn.Name,
			Label:          gn.Name,
			Kind:           "resolver",
			Phase:          phase,
			DependsOn:      deps,
			Type:           string(gn.Type),
			Conditional:    gn.Conditional,
			OnCriticalPath: onCrit,
			Subtitle:       strings.Join(subParts, " · "),
		})
	}

	sortNodes(nodes)
	view.Nodes = nodes
	return view
}

// FromResolverExecution enriches a resolver dependency graph with execution
// status, timing, provider metadata, scrubbed errors, and pre-redacted values
// from a completed resolver run. Values are taken exclusively from
// redactedValues so sensitive and credential-backed values preserve CLI
// redaction policies; ValueSizeBytes is zeroed whenever a node is sensitive
// (unless ShowSensitive is true for non-credential resolvers) or omitted from
// redactedValues.
func FromResolverExecution(
	graph *resolver.Graph,
	execCtx *resolver.Context,
	redactedValues map[string]any,
	opts ExecutionOptions,
) *View {
	view := FromResolverGraph(graph)
	view.Title = "Resolver Execution Graph"
	if execCtx == nil {
		return view
	}

	scrub := func(s string) string {
		if s == "" || opts.RedactString == nil {
			return s
		}
		return opts.RedactString(s)
	}

	var deferredByName map[string]resolver.DeferredValidationFailure
	if dv := execCtx.DeferredValidation(); dv != nil && dv.HasFailures() {
		deferredByName = make(map[string]resolver.DeferredValidationFailure, len(dv.Results))
		for _, rf := range dv.Results {
			if len(rf.Failures) > 0 {
				deferredByName[rf.ResolverName] = rf
			}
		}
	}

	for i := range view.Nodes {
		n := &view.Nodes[i]
		res, ok := execCtx.GetResult(n.ID)
		fatalFailure := false
		if ok && res != nil {
			n.Status = NormalizeStatus(string(res.Status))
			if n.Status == "failed" {
				if opts.ValidationWarn && isValidationOnlyResolverError(res.Error) {
					n.Status = "warning"
				} else {
					fatalFailure = true
				}
			}
			if res.TotalDuration > 0 {
				n.Duration = format.Duration(res.TotalDuration)
				n.Subtitle = n.Duration
			}
			if res.Provider != "" {
				n.Provider = res.Provider
			}
			n.ProviderCalls = res.ProviderCallCount

			isSensitive := res.CredentialBacked || opts.SensitiveNames[n.ID]
			if isSensitive {
				n.Sensitive = true
			}

			val, hasRedactedVal := redactedValues[n.ID]
			if hasRedactedVal {
				n.Value = val
			}

			hideSize := !hasRedactedVal || res.CredentialBacked || (isSensitive && !opts.ShowSensitive)
			if !hideSize && res.ValueSizeBytes > 0 {
				n.ValueSizeBytes = res.ValueSizeBytes
			}

			if res.Error != nil {
				n.Error = scrub(res.Error.Error())
			}
			if len(res.FailedAttempts) > 0 {
				attempts := make([]FailedAttempt, 0, len(res.FailedAttempts))
				for _, fa := range res.FailedAttempts {
					ts := ""
					if !fa.Timestamp.IsZero() {
						ts = fa.Timestamp.Format(time.RFC3339)
					}
					attempts = append(attempts, FailedAttempt{
						Provider:   fa.Provider,
						SourceStep: fa.SourceStep,
						Error:      scrub(fa.Error),
						Duration:   format.Duration(fa.Duration),
						Timestamp:  ts,
					})
				}
				n.FailedAttempts = attempts
			}
		}

		if dvf, hasDeferred := deferredByName[n.ID]; hasDeferred {
			if !fatalFailure {
				if opts.ValidationWarn {
					n.Status = "warning"
				} else {
					n.Status = "failed"
				}
			}
			msgs := make([]string, 0, len(dvf.Failures))
			for _, f := range dvf.Failures {
				msgs = append(msgs, scrub(f.Error()))
			}
			joined := strings.Join(msgs, "; ")
			if n.Error != "" {
				n.Error = n.Error + "; " + joined
			} else {
				n.Error = joined
			}
		}
	}

	return view
}

// FromActionGraph converts an executable action dependency graph into a View.
// Main phases are numbered 1..N and finally phases continue at N+1..N+M so
// kvx renders finally cleanup stages strictly after all main action stages.
// Callers must run action.RedactGraphInputs on graph beforehand so
// MaterializedInputs do not contain unredacted secrets or credentials.
func FromActionGraph(graph *action.Graph) *View {
	view := &View{
		Title: "Action Dependency Graph",
		Nodes: []Node{},
	}
	if graph == nil {
		return view
	}

	sectionPhaseByAction := make(map[string]int, len(graph.Actions))
	for i, phaseActions := range graph.ExecutionOrder {
		for _, name := range phaseActions {
			sectionPhaseByAction[name] = i + 1
		}
	}
	for i, phaseActions := range graph.FinallyOrder {
		for _, name := range phaseActions {
			sectionPhaseByAction[name] = i + 1
		}
	}

	effectiveMainPhases := len(graph.ExecutionOrder)
	totalFinallyPhases := len(graph.FinallyOrder)
	for _, act := range graph.Actions {
		if act == nil {
			continue
		}
		if act.Section == "finally" {
			if totalFinallyPhases == 0 {
				totalFinallyPhases = 1
			}
		} else if effectiveMainPhases == 0 {
			effectiveMainPhases = 1
		}
	}

	nodes := make([]Node, 0, len(graph.Actions))
	for name, act := range graph.Actions {
		if act == nil {
			continue
		}
		section := act.Section
		if section == "" {
			section = "actions"
		}
		kind := "action"
		if section == "finally" {
			kind = "finally"
		}

		secPhase := sectionPhaseByAction[name]
		if secPhase <= 0 {
			secPhase = 1
		}
		phase := secPhase
		var stage string
		if section == "finally" {
			phase = effectiveMainPhases + secPhase
			stage = action.WorkflowStageLabel("finally", secPhase, totalFinallyPhases)
		} else {
			stage = action.WorkflowStageLabel("actions", secPhase, effectiveMainPhases)
		}

		var providerName string
		var conditional bool
		if act.Action != nil {
			providerName = act.Provider
			if providerName == "" && act.Call != "" {
				providerName = "call:" + act.Call
			}
			conditional = act.When != nil
		}

		var subParts []string
		if section == "finally" {
			subParts = append(subParts, "finally")
		}
		if providerName != "" {
			subParts = append(subParts, providerName)
		}
		if act.ForEachMetadata != nil {
			subParts = append(subParts, "forEach")
		}

		status := ""
		if act.WhenSkipped {
			status = "skipped"
		}

		deps := sortedCopy(act.Dependencies)
		crossRefs := sortedCopy(act.CrossSectionRefs)

		var deferredKeys []string
		if len(act.DeferredInputs) > 0 {
			deferredKeys = make([]string, 0, len(act.DeferredInputs))
			for k := range act.DeferredInputs {
				deferredKeys = append(deferredKeys, k)
			}
			sort.Strings(deferredKeys)
		}

		var inputs map[string]any
		if len(act.MaterializedInputs) > 0 {
			inputs = maps.Clone(act.MaterializedInputs)
		}

		forEachFrom := ""
		if act.ForEachMetadata != nil {
			forEachFrom = act.ForEachMetadata.ExpandedFrom
		}

		nodes = append(nodes, Node{
			ID:               name,
			Label:            name,
			Kind:             kind,
			Phase:            phase,
			Stage:            stage,
			DependsOn:        deps,
			Status:           status,
			Subtitle:         strings.Join(subParts, " · "),
			Provider:         providerName,
			Section:          section,
			Conditional:      conditional,
			CrossSectionRefs: crossRefs,
			ForEachFrom:      forEachFrom,
			Inputs:           inputs,
			DeferredInputs:   deferredKeys,
		})
	}

	sortNodes(nodes)
	view.Nodes = nodes
	view.Summary = map[string]any{
		"totalActions":  len(nodes),
		"totalPhases":   len(graph.ExecutionOrder) + len(graph.FinallyOrder),
		"mainPhases":    len(graph.ExecutionOrder),
		"finallyPhases": len(graph.FinallyOrder),
		"hasFinally":    len(graph.FinallyOrder) > 0,
	}
	return view
}

// FromActionExecution enriches an action execution graph with runtime status,
// duration, and scrubbed error diagnostics from a completed ExecutionResult.
// Callers should ensure result errors/inputs are redacted or pass redactString.
func FromActionExecution(graph *action.Graph, result *action.ExecutionResult, redactString func(string) string) *View {
	scrub := func(s string) string {
		if s == "" || redactString == nil {
			return s
		}
		return redactString(s)
	}

	if graph == nil && result != nil {
		graph = result.Graph
	}

	if graph == nil {
		view := &View{
			Title: "Action Execution Graph",
			Nodes: []Node{},
		}
		if result == nil {
			return view
		}
		for name, ar := range result.Actions {
			if ar == nil {
				continue
			}
			dur := actionResultDuration(ar)
			sub := dur
			if sub == "" {
				sub = ar.Provider
			}
			view.Nodes = append(view.Nodes, Node{
				ID:       name,
				Label:    name,
				Kind:     "action",
				Phase:    1,
				Stage:    action.WorkflowStageLabel("actions", 1, 1),
				Status:   NormalizeStatus(string(ar.Status)),
				Duration: dur,
				Subtitle: sub,
				Provider: ar.Provider,
				Section:  "actions",
				Error:    scrub(ar.Error),
			})
		}
		sortNodes(view.Nodes)
		return view
	}

	view := FromActionGraph(graph)
	view.Title = "Action Execution Graph"
	if result == nil {
		return view
	}

	for i := range view.Nodes {
		n := &view.Nodes[i]
		// Do not expose raw pre-redaction MaterializedInputs from executor's internal graph.
		n.Inputs = nil
		ar, ok := result.Actions[n.ID]
		if !ok || ar == nil {
			continue
		}
		n.Status = NormalizeStatus(string(ar.Status))
		if ar.Provider != "" {
			n.Provider = ar.Provider
		}
		if dur := actionResultDuration(ar); dur != "" {
			n.Duration = dur
			if n.Section == "finally" {
				n.Subtitle = "finally · " + dur
			} else {
				n.Subtitle = dur
			}
		}
		if ar.Error != "" {
			n.Error = scrub(ar.Error)
		}
	}

	return view
}

// FromDryRunReport converts a dry-run WhatIf report into a phased DAG View.
func FromDryRunReport(report *dryrun.Report) *View {
	view := &View{
		Title: "Dry-Run Action Plan",
		Nodes: []Node{},
	}
	if report == nil {
		return view
	}

	if report.Solution != "" {
		if report.Version != "" {
			view.Title = fmt.Sprintf("%s (v%s) Dry Run", report.Solution, report.Version)
		} else {
			view.Title = report.Solution + " Dry Run"
		}
	}

	maxMainPhase := 0
	maxFinallyPhase := 0
	for _, act := range report.ActionPlan {
		if act.Section == "finally" {
			fp := max(act.Phase, 1)
			if fp > maxFinallyPhase {
				maxFinallyPhase = fp
			}
			continue
		}
		mp := max(act.Phase, 1)
		if mp > maxMainPhase {
			maxMainPhase = mp
		}
	}

	nodes := make([]Node, 0, len(report.ActionPlan))
	for _, act := range report.ActionPlan {
		section := act.Section
		if section == "" {
			section = "actions"
		}
		kind := "action"
		secPhase := max(act.Phase, 1)
		phase := secPhase
		var stage string
		if section == "finally" {
			kind = "finally"
			phase = maxMainPhase + secPhase
			stage = action.WorkflowStageLabel("finally", secPhase, maxFinallyPhase)
		} else {
			stage = action.WorkflowStageLabel("actions", secPhase, maxMainPhase)
		}

		var subParts []string
		if section == "finally" {
			subParts = append(subParts, "finally")
		}
		status := NormalizeStatus(act.FingerprintStatus)
		if act.WhenSkipped {
			status = "skipped"
			subParts = append(subParts, "skipped")
		}
		if act.Provider != "" {
			subParts = append(subParts, act.Provider)
		}
		if !act.WhenSkipped && act.FingerprintStatus != "" {
			subParts = append(subParts, act.FingerprintStatus)
		}

		var deferredKeys []string
		if len(act.DeferredInputs) > 0 {
			deferredKeys = make([]string, 0, len(act.DeferredInputs))
			for k := range act.DeferredInputs {
				deferredKeys = append(deferredKeys, k)
			}
			sort.Strings(deferredKeys)
		}

		var inputs map[string]any
		if len(act.MaterializedInputs) > 0 {
			inputs = maps.Clone(act.MaterializedInputs)
		}

		nodes = append(nodes, Node{
			ID:               act.Name,
			Label:            act.Name,
			Kind:             kind,
			Phase:            phase,
			Stage:            stage,
			DependsOn:        sortedCopy(act.Dependencies),
			Status:           status,
			Subtitle:         strings.Join(subParts, " · "),
			WouldDo:          act.WhatIf,
			Provider:         act.Provider,
			Section:          section,
			Conditional:      act.When != "",
			CrossSectionRefs: sortedCopy(act.CrossSectionRefs),
			Inputs:           inputs,
			DeferredInputs:   deferredKeys,
		})
	}

	sortNodes(nodes)
	view.Nodes = nodes
	totalPhases := report.TotalPhases
	if len(nodes) > 0 {
		phaseSet := make(map[int]struct{}, len(nodes))
		for _, n := range nodes {
			phaseSet[n.Phase] = struct{}{}
		}
		if len(phaseSet) > totalPhases {
			totalPhases = len(phaseSet)
		}
	}
	view.Summary = map[string]any{
		"solution":     report.Solution,
		"version":      report.Version,
		"dryRun":       report.DryRun,
		"totalActions": report.TotalActions,
		"totalPhases":  totalPhases,
	}
	return view
}

// FromSnapshot converts a recorded resolver execution snapshot into a View
// suitable for post-mortem phased DAG debugging via -o graph or -i.
func FromSnapshot(snapshot *resolver.Snapshot) *View {
	view := &View{
		Title: "Snapshot Execution Graph",
		Nodes: []Node{},
	}
	if snapshot == nil {
		return view
	}

	if snapshot.Metadata.Solution != "" {
		if snapshot.Metadata.Version != "" {
			view.Title = fmt.Sprintf("%s (v%s)", snapshot.Metadata.Solution, snapshot.Metadata.Version)
		} else {
			view.Title = snapshot.Metadata.Solution
		}
	}

	phaseFromPhases := make(map[string]int)
	for _, sp := range snapshot.Phases {
		for _, name := range sp.Resolvers {
			phaseFromPhases[name] = sp.Phase
		}
	}

	nodes := make([]Node, 0, len(snapshot.Resolvers))
	for name, sr := range snapshot.Resolvers {
		if sr == nil {
			continue
		}
		phase := sr.Phase
		if phase <= 0 {
			phase = phaseFromPhases[name]
		}
		if phase <= 0 {
			phase = 1
		}

		subtitle := sr.Duration
		if subtitle == "" && sr.ProviderCalls > 0 {
			subtitle = fmt.Sprintf("%d calls", sr.ProviderCalls)
		}

		var attempts []FailedAttempt
		if len(sr.FailedAttempts) > 0 {
			attempts = make([]FailedAttempt, 0, len(sr.FailedAttempts))
			for _, fa := range sr.FailedAttempts {
				attempts = append(attempts, FailedAttempt{
					Provider:   fa.Provider,
					SourceStep: fa.SourceStep,
					Error:      fa.Error,
					Duration:   fa.Duration,
					Timestamp:  fa.Timestamp,
				})
			}
		}

		nodes = append(nodes, Node{
			ID:             name,
			Label:          name,
			Kind:           "resolver",
			Phase:          phase,
			DependsOn:      uniqueSortedStrings(sr.DependsOn),
			Status:         NormalizeStatus(sr.Status),
			Duration:       sr.Duration,
			Subtitle:       subtitle,
			ProviderCalls:  sr.ProviderCalls,
			Value:          sr.Value,
			ValueSizeBytes: sr.ValueSizeBytes,
			Sensitive:      sr.Sensitive,
			Error:          sr.Error,
			FailedAttempts: attempts,
		})
	}

	sortNodes(nodes)
	view.Nodes = nodes
	view.Summary = map[string]any{
		"solution":       snapshot.Metadata.Solution,
		"version":        snapshot.Metadata.Version,
		"status":         NormalizeStatus(snapshot.Metadata.Status),
		"totalDuration":  snapshot.Metadata.TotalDuration,
		"totalResolvers": len(nodes),
		"totalPhases":    len(snapshot.Phases),
	}
	return view
}

func actionResultDuration(ar *action.ActionResult) string {
	if ar == nil || ar.StartTime == nil || ar.EndTime == nil {
		return ""
	}
	d := ar.EndTime.Sub(*ar.StartTime)
	if d < 0 {
		return ""
	}
	return format.Duration(d)
}

func uniqueSortedDeps(deps []resolver.GraphDependency) []string {
	if len(deps) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(deps))
	out := make([]string, 0, len(deps))
	for _, d := range deps {
		if d.Resolver != "" && !seen[d.Resolver] {
			seen[d.Resolver] = true
			out = append(out, d.Resolver)
		}
	}
	sort.Strings(out)
	return out
}

func uniqueSortedStrings(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(in))
	out := make([]string, 0, len(in))
	for _, s := range in {
		if s != "" && !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	if len(out) == 0 {
		return nil
	}
	sort.Strings(out)
	return out
}

func sortedCopy(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	out := slices.Clone(in)
	sort.Strings(out)
	return out
}

func sortNodes(nodes []Node) {
	sort.Slice(nodes, func(i, j int) bool {
		if nodes[i].Phase != nodes[j].Phase {
			return nodes[i].Phase < nodes[j].Phase
		}
		return nodes[i].ID < nodes[j].ID
	})
}
