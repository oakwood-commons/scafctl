// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

// Package dryrun provides structured WhatIf report generation for scafctl solutions.
//
// It coordinates resolver execution (real data, no mocking) and action graph building
// to produce a unified report showing what a solution execution would do without
// performing side effects. Each action includes a provider-generated WhatIf message
// describing the specific operation it would perform with the resolved inputs.
package dryrun

import (
	"context"
	"fmt"
	"reflect"
	"sort"

	"github.com/oakwood-commons/scafctl/pkg/action"
	"github.com/oakwood-commons/scafctl/pkg/fingerprint"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/redact"
	"github.com/oakwood-commons/scafctl/pkg/resolver"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/spec"
	"github.com/oakwood-commons/scafctl/pkg/state"
)

// Report is the full structured WhatIf dry-run output.
type Report struct {
	DryRun       bool           `json:"dryRun" yaml:"dryRun" doc:"Whether this is a dry-run report"`
	Solution     string         `json:"solution" yaml:"solution" doc:"Solution name" maxLength:"256" example:"my-solution"`
	Version      string         `json:"version,omitempty" yaml:"version,omitempty" doc:"Solution version" maxLength:"64" example:"1.0.0"`
	HasWorkflow  bool           `json:"hasWorkflow" yaml:"hasWorkflow" doc:"Whether the solution has a workflow"`
	ActionPlan   []WhatIfAction `json:"actionPlan,omitempty" yaml:"actionPlan,omitempty" doc:"Planned action execution order with WhatIf descriptions" maxItems:"1000"`
	TotalActions int            `json:"totalActions,omitempty" yaml:"totalActions,omitempty" doc:"Total number of planned actions" maximum:"1000" example:"5"`
	TotalPhases  int            `json:"totalPhases,omitempty" yaml:"totalPhases,omitempty" doc:"Total number of execution phases" maximum:"100" example:"3"`
	Warnings     []string       `json:"warnings,omitempty" yaml:"warnings,omitempty" doc:"Warnings about the dry-run" maxItems:"100"`
}

// WhatIfAction describes a single action in the WhatIf plan with a
// provider-generated description of what it would do.
type WhatIfAction struct {
	Name        string `json:"name" yaml:"name" doc:"Action name" maxLength:"256" example:"deploy-service"`
	Provider    string `json:"provider" yaml:"provider" doc:"Provider name" maxLength:"128" example:"exec"`
	Description string `json:"description,omitempty" yaml:"description,omitempty" doc:"Action description" maxLength:"512" example:"Deploy the service"`
	// WhatIf is the Go field name because it represents the provider's WhatIf
	// capability ("can this provider describe what it would do?"). The JSON/YAML
	// tag is "wouldDo" to give API consumers a clearer name for the response
	// value ("here's what it would do") vs the internal concept.
	WhatIf             string            `json:"wouldDo" yaml:"wouldDo" doc:"Provider-generated description of what this action would do" maxLength:"1024" example:"Would execute command ./deploy.sh via bash in /app"`
	Phase              int               `json:"phase" yaml:"phase" doc:"Execution phase number" maximum:"100" example:"1"`
	Section            string            `json:"section" yaml:"section" doc:"Workflow section (actions or finally)" maxLength:"16" example:"actions"`
	Dependencies       []string          `json:"dependencies,omitempty" yaml:"dependencies,omitempty" doc:"Action dependencies" maxItems:"100"`
	CrossSectionRefs   []string          `json:"crossSectionRefs,omitempty" yaml:"crossSectionRefs,omitempty" doc:"Cross-section action references (informational, not scheduling)" maxItems:"100"`
	When               string            `json:"when,omitempty" yaml:"when,omitempty" doc:"Conditional expression" maxLength:"2048" example:"_.enabled == true"`
	MaterializedInputs map[string]any    `json:"materializedInputs,omitempty" yaml:"materializedInputs,omitempty" doc:"Inputs resolved at plan time (only with --verbose)"`
	DeferredInputs     map[string]string `json:"deferredInputs,omitempty" yaml:"deferredInputs,omitempty" doc:"Inputs deferred until runtime"`
	FingerprintStatus  string            `json:"fingerprintStatus,omitempty" yaml:"fingerprintStatus,omitempty" doc:"Fingerprint cache status: up-to-date, stale, or error" maxLength:"32" example:"up-to-date"`
	FingerprintReason  string            `json:"fingerprintReason,omitempty" yaml:"fingerprintReason,omitempty" doc:"Reason for fingerprint status" maxLength:"64" example:"sources changed"`
}

// ProviderGetter is the minimal registry surface dryrun needs: it looks up
// providers by name to generate WhatIf descriptions. Both *provider.Registry
// and the request-scoped executionregistry.ExecutionRegistry satisfy it.
type ProviderGetter interface {
	Get(name string) (provider.Provider, bool)
}

// Options controls the dry-run generation.
type Options struct {
	// Registry provides provider descriptors for WhatIf message generation.
	Registry ProviderGetter `json:"-" yaml:"-"`
	// ResolverData is the pre-executed resolver data (from real resolver execution).
	// Callers should execute resolvers normally (they are side-effect-free) before
	// calling Generate and pass the results here.
	// If nil, the report will generate WhatIf messages without resolver context.
	ResolverData map[string]any `json:"-" yaml:"-"`
	// Verbose includes MaterializedInputs in the report when true.
	Verbose bool `json:"-" yaml:"-"`
	// StateData is the loaded state for fingerprint up-to-date checks.
	// When set, actions with sources are checked against stored fingerprints
	// to report whether they would be skipped as up-to-date.
	StateData *state.Data `json:"-" yaml:"-"`
	// Cwd is the working directory for glob expansion during fingerprint checks.
	Cwd string `json:"-" yaml:"-"`
	// Workflow overrides the solution's workflow for report generation.
	// When set, this workflow is used instead of sol.Spec.Workflow,
	// allowing callers to pass a filtered workflow without mutating the solution.
	Workflow *action.Workflow `json:"-" yaml:"-"`
	// ResolverContext optionally carries resolver execution metadata so dry-run
	// masks CredentialBacked resolvers (including numeric and <4-byte values)
	// alongside resolvers declared sensitive: true on the solution.
	ResolverContext *resolver.Context `json:"-" yaml:"-"`
	// SensitiveResolvers optionally supplies extra resolver names to mask
	// structurally before generating WhatIf descriptions or MaterializedInputs.
	SensitiveResolvers map[string]bool `json:"-" yaml:"-"`
}

func sensitiveResolverSet(sol *solution.Solution, resolverCtx *resolver.Context, extra map[string]bool) map[string]bool {
	names := make(map[string]bool)
	for k, v := range extra {
		if v {
			names[k] = true
		}
	}
	if sol != nil {
		for name, r := range sol.Spec.Resolvers {
			if r != nil && r.Sensitive {
				names[name] = true
			}
		}
	}
	if resolverCtx != nil {
		for name, res := range resolverCtx.GetAllResults() {
			if res != nil && res.CredentialBacked {
				names[name] = true
			}
		}
	}
	if len(names) == 0 {
		return nil
	}
	return names
}

// Generate builds a structured WhatIf dry-run report from a solution and
// pre-executed resolver data. Callers must execute resolvers (normally, not
// mocked) themselves and pass the data via Options.ResolverData.
// For each action, the provider's DescribeWhatIf is called with the
// materialized inputs to generate a context-specific WhatIf message.
func Generate(ctx context.Context, sol *solution.Solution, opts Options) (*Report, error) {
	ctx = spec.WithCredentialResolver(ctx, spec.PlaceholderCredentialResolver())
	tracker := redact.FromContext(ctx)

	reg := opts.Registry
	resolverData := opts.ResolverData
	if resolverData == nil {
		resolverData = make(map[string]any)
	}

	report := &Report{
		DryRun:      true,
		Solution:    sol.Metadata.Name,
		Version:     versionString(sol.Metadata.Version),
		HasWorkflow: sol.Spec.HasWorkflow(),
	}

	// Use the workflow override if provided, otherwise fall back to the solution's workflow.
	workflow := opts.Workflow
	if workflow == nil {
		workflow = sol.Spec.Workflow
	}

	// Build action plan with WhatIf messages
	if workflow != nil {
		sensitive := sensitiveResolverSet(sol, opts.ResolverContext, opts.SensitiveResolvers)
		graph, err := action.BuildGraph(ctx, workflow, resolverData, nil)
		if err != nil {
			if len(sensitive) > 0 {
				report.Warnings = append(report.Warnings, fmt.Sprintf("action graph build failed: %s", redact.RedactedPlaceholder))
			} else {
				report.Warnings = append(report.Warnings, tracker.RedactString(fmt.Sprintf("action graph build failed: %v", err)))
			}
		} else {
			action.RedactGraphInputs(graph, tracker, sensitive)
			report.TotalActions = len(graph.Actions)
			report.TotalPhases = graph.TotalPhases()

			// Build phase map
			phaseMap := make(map[string]int)
			for i, phase := range graph.ExecutionOrder {
				for _, name := range phase {
					phaseMap[name] = i + 1
				}
			}
			for i, phase := range graph.FinallyOrder {
				for _, name := range phase {
					phaseMap[name] = i + 1
				}
			}

			// Build section map (actions=0, finally=1 for sorting)
			sectionOrder := map[string]int{"actions": 0, "finally": 1}

			// Collect action entries sorted by (section, phase, name) for accurate
			// DAG phase-order previews instead of alphabetical order.
			names := make([]string, 0, len(graph.Actions))
			for name := range graph.Actions {
				names = append(names, name)
			}
			sort.Slice(names, func(i, j int) bool {
				ai, aj := graph.Actions[names[i]], graph.Actions[names[j]]
				si, sj := sectionOrder[ai.Section], sectionOrder[aj.Section]
				if si != sj {
					return si < sj
				}
				pi, pj := phaseMap[names[i]], phaseMap[names[j]]
				if pi != pj {
					return pi < pj
				}
				return names[i] < names[j]
			})

			for _, name := range names {
				ea := graph.Actions[name]
				entry := WhatIfAction{
					Name:             name,
					Provider:         ea.Provider,
					Description:      ea.Description,
					Dependencies:     ea.Dependencies,
					CrossSectionRefs: ea.CrossSectionRefs,
					Section:          ea.Section,
					Phase:            phaseMap[name],
				}

				if ea.When != nil && ea.When.Expr != nil {
					entry.When = string(*ea.When.Expr)
				}

				// Deferred inputs
				if len(ea.DeferredInputs) > 0 {
					entry.DeferredInputs = make(map[string]string, len(ea.DeferredInputs))
					for k, v := range ea.DeferredInputs {
						entry.DeferredInputs[k] = v.Summary()
					}
				}

				// Generate WhatIf message from the provider
				matInputs := tracker.RedactMap(ea.MaterializedInputs)
				entry.WhatIf = tracker.RedactString(describeWhatIf(ctx, reg, ea.Provider, matInputs))

				// Check fingerprint status for actions with sources
				if len(ea.Sources) > 0 && opts.StateData != nil && opts.Cwd != "" {
					entry.FingerprintStatus, entry.FingerprintReason = checkFingerprintStatus(
						ctx, ea, opts.StateData, opts.Cwd,
					)
				}

				// Only include MaterializedInputs in verbose mode
				if opts.Verbose && len(matInputs) > 0 {
					entry.MaterializedInputs = matInputs
				}

				report.ActionPlan = append(report.ActionPlan, entry)
			}
		}
	}

	return report, nil
}

// describeWhatIf generates a WhatIf message for an action using the provider's
// DescribeWhatIf method, falling back gracefully when the registry or provider
// is unavailable.
func describeWhatIf(ctx context.Context, reg ProviderGetter, providerName string, inputs map[string]any) string {
	if reg == nil || providerName == "" {
		if providerName != "" {
			return fmt.Sprintf("Would execute %s provider", providerName)
		}
		return "Would execute action"
	}
	p, found := reg.Get(providerName)
	if !found {
		return fmt.Sprintf("Would execute %s provider", providerName)
	}
	return p.Descriptor().DescribeWhatIf(ctx, inputs)
}

func versionString(v fmt.Stringer) string {
	if v == nil {
		return ""
	}
	// Handle nil pointer wrapped in a non-nil interface
	// (e.g. (*semver.Version)(nil) passed as fmt.Stringer).
	if rv := reflect.ValueOf(v); rv.Kind() == reflect.Pointer && rv.IsNil() {
		return ""
	}
	return v.String()
}

// checkFingerprintStatus checks the fingerprint cache status for an action
// with sources. Returns a human-readable status and reason.
func checkFingerprintStatus(ctx context.Context, ea *action.ExpandedAction, sd *state.Data, cwd string) (string, string) {
	checker := fingerprint.NewChecker(sd)
	result, err := checker.CheckFiles(ctx, ea.ExpandedName, ea.Sources, ea.Generates, cwd)
	if err != nil {
		return "error", err.Error()
	}
	if result.SourcesAllEmpty {
		return "no-sources", fmt.Sprintf("source pattern(s) matched no files: %v", result.SourcesEmptyPatterns)
	}
	if !result.Stale {
		return "up-to-date", string(result.Reason)
	}
	return "stale", string(result.Reason)
}
