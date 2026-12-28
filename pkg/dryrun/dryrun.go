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
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"

	"github.com/oakwood-commons/scafctl/pkg/action"
	"github.com/oakwood-commons/scafctl/pkg/celexp"
	"github.com/oakwood-commons/scafctl/pkg/fingerprint"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/redact"
	"github.com/oakwood-commons/scafctl/pkg/resolver"
	"github.com/oakwood-commons/scafctl/pkg/runmode"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/solution/execute"
	"github.com/oakwood-commons/scafctl/pkg/solution/source"
	"github.com/oakwood-commons/scafctl/pkg/spec"
	"github.com/oakwood-commons/scafctl/pkg/state"
)

// Report is the full structured WhatIf dry-run output.
type Report struct {
	DryRun       bool           `json:"dryRun" yaml:"dryRun" doc:"Whether this is a dry-run report"`
	Solution     string         `json:"solution" yaml:"solution" doc:"Solution name" maxLength:"256" example:"my-solution"`
	Version      string         `json:"version,omitempty" yaml:"version,omitempty" doc:"Solution version" maxLength:"64" example:"1.0.0"`
	HasWorkflow  bool           `json:"hasWorkflow" yaml:"hasWorkflow" doc:"Whether the solution has a workflow"`
	OutputDir    string         `json:"outputDir,omitempty" yaml:"outputDir,omitempty" doc:"Effective output directory when set via --output-dir, config, or workflow.defaultOutputDir" maxLength:"4096" example:"/tmp/output"`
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
	WhenSkipped        bool              `json:"whenSkipped,omitempty" yaml:"whenSkipped,omitempty" doc:"Whether the action will be skipped because its when condition evaluated to false at plan time"`
	MaterializedInputs map[string]any    `json:"materializedInputs,omitempty" yaml:"materializedInputs,omitempty" doc:"Inputs resolved at plan time (only with --verbose)"`
	DeferredInputs     map[string]string `json:"deferredInputs,omitempty" yaml:"deferredInputs,omitempty" doc:"Inputs deferred until runtime"`
	FingerprintStatus  string            `json:"fingerprintStatus,omitempty" yaml:"fingerprintStatus,omitempty" doc:"Fingerprint cache status: up-to-date, stale, or error" maxLength:"32" example:"up-to-date"`
	FingerprintReason  string            `json:"fingerprintReason,omitempty" yaml:"fingerprintReason,omitempty" doc:"Reason for fingerprint status" maxLength:"64" example:"sources changed"`
	Children           []WhatIfAction    `json:"children,omitempty" yaml:"children,omitempty" doc:"Nested action plan for composite actions" maxItems:"1000"`
}

// NestedPlanProvider is an optional interface implemented by composite action
// providers that expand their planned child actions recursively during dry-run
// report generation without executing side effects.
type NestedPlanProvider interface {
	GenerateNestedPlan(ctx context.Context, inputs map[string]any, opts Options) ([]WhatIfAction, error)
}

type (
	nestedCollectorKey     struct{}
	sensitiveInputKeysKey  struct{}
	deferredChildInputsKey struct{}
)

type nestedPlanCollector struct {
	warnings  []string
	entryNote string
}

type deferredChildInputsState struct {
	hasDeferredInputs       bool
	propagateErrorsDeferred bool
}

// RecordNestedWarning appends a warning to the enclosing dry-run report when
// called during NestedPlanProvider.GenerateNestedPlan.
func RecordNestedWarning(ctx context.Context, warning string) {
	if warning == "" {
		return
	}
	if c, ok := ctx.Value(nestedCollectorKey{}).(*nestedPlanCollector); ok && c != nil {
		c.warnings = append(c.warnings, warning)
	}
}

// RecordNestedEntryNote attaches a diagnostic note to the enclosing WhatIfAction's
// WhatIf description when a nested plan degrades without aborting the parent report.
func RecordNestedEntryNote(ctx context.Context, note string) {
	if note == "" {
		return
	}
	if c, ok := ctx.Value(nestedCollectorKey{}).(*nestedPlanCollector); ok && c != nil {
		if c.entryNote == "" {
			c.entryNote = note
		} else {
			c.entryNote += "; " + note
		}
	}
}

// WithSensitiveInputKeys returns a context carrying the set of sub-solution
// parameter names whose values were derived from sensitive or credential-backed
// parent resolvers. Passing an empty or nil map clears any ancestor keys.
func WithSensitiveInputKeys(ctx context.Context, keys map[string]bool) context.Context {
	if len(keys) == 0 {
		return context.WithValue(ctx, sensitiveInputKeysKey{}, (map[string]bool)(nil))
	}
	cp := make(map[string]bool, len(keys))
	for k, v := range keys {
		if v {
			cp[k] = true
		}
	}
	return context.WithValue(ctx, sensitiveInputKeysKey{}, cp)
}

// SensitiveInputKeysFromContext retrieves the sensitive sub-solution parameter
// names attached by WithSensitiveInputKeys, or nil when none are set.
func SensitiveInputKeysFromContext(ctx context.Context) map[string]bool {
	keys, _ := ctx.Value(sensitiveInputKeysKey{}).(map[string]bool)
	return keys
}

// WithDeferredChildInputs records whether the composite action had runtime-deferred
// inputs or a deferred propagateErrors setting when building its nested dry-run plan.
func WithDeferredChildInputs(ctx context.Context, hasDeferredInputs, propagateErrorsDeferred bool) context.Context {
	return context.WithValue(ctx, deferredChildInputsKey{}, deferredChildInputsState{
		hasDeferredInputs:       hasDeferredInputs,
		propagateErrorsDeferred: propagateErrorsDeferred,
	})
}

// HasDeferredChildInputsFromContext reports whether any input on the enclosing
// composite action was deferred until runtime.
func HasDeferredChildInputsFromContext(ctx context.Context) bool {
	st, _ := ctx.Value(deferredChildInputsKey{}).(deferredChildInputsState)
	return st.hasDeferredInputs
}

// IsPropagateErrorsDeferred reports whether propagateErrors on the enclosing
// composite action was deferred until runtime.
func IsPropagateErrorsDeferred(ctx context.Context) bool {
	st, _ := ctx.Value(deferredChildInputsKey{}).(deferredChildInputsState)
	return st.propagateErrorsDeferred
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

func sensitiveResolverSet(
	sol *solution.Solution,
	resolverCtx *resolver.Context,
	extra map[string]bool,
	reg ProviderGetter,
) map[string]bool {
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
	if sol != nil && len(sol.Spec.Resolvers) > 0 {
		var descLookup resolver.DescriptorLookup
		if dl, ok := reg.(interface {
			DescriptorLookup() provider.DescriptorLookup
		}); ok {
			descLookup = dl.DescriptorLookup()
		}
		return resolver.SensitiveTransitiveDependents(sol.Spec.ResolversToSlice(), descLookup, sol.Spec.Calls, names)
	}
	return names
}

func resolveDryRunOutputDirVars(ctx context.Context, graph *action.Graph, resolverData map[string]any, planOutputDir string) {
	if graph == nil || len(graph.Actions) == 0 {
		return
	}
	planVars := map[string]any{
		celexp.VarOutputDir: planOutputDir,
		celexp.VarRequest:   spec.ResolveRequestMetadata(ctx, resolverData),
	}
	for _, ea := range graph.Actions {
		if ea == nil {
			continue
		}
		if !ea.WhenSkipped && ea.When != nil && ea.When.Expr != nil {
			if whenVars, err := ea.When.Expr.RequiredVariables(ctx); err == nil && slices.Contains(whenVars, celexp.VarOutputDir) {
				if !whenVarsContainRuntimeState(whenVars, graph.AliasMap) {
					res, evalErr := celexp.EvaluateExpression(ctx, string(*ea.When.Expr), resolverData, planVars)
					if evalErr == nil && res == false {
						ea.WhenSkipped = true
						ea.MaterializedInputs = nil
						ea.DeferredInputs = nil
						continue
					}
				}
			}
		}
		if ea.WhenSkipped || len(ea.DeferredInputs) == 0 {
			continue
		}
		for inputKey, dv := range ea.DeferredInputs {
			if dv == nil || dv.WorkflowEnvEntry || dv.OriginalValueRef == nil || !valueRefHasOnlyOutputDirRuntimeVar(dv.OriginalValueRef, graph.AliasMap) {
				continue
			}
			resolvedVal, evalErr := dv.Evaluate(ctx, resolverData, planVars)
			if evalErr != nil {
				continue
			}
			if ea.MaterializedInputs == nil {
				ea.MaterializedInputs = make(map[string]any)
			}
			ea.MaterializedInputs[inputKey] = resolvedVal
			delete(ea.DeferredInputs, inputKey)
		}
		if len(ea.DeferredInputs) == 0 {
			ea.DeferredInputs = nil
		}
	}
}

func whenVarsContainRuntimeState(vars []string, aliasMap map[string]string) bool {
	for _, v := range vars {
		switch v {
		case celexp.VarActions, celexp.VarCwd, celexp.VarExecution:
			return true
		}
		if _, isAlias := aliasMap[v]; isAlias {
			return true
		}
	}
	return false
}

func valueRefHasOnlyOutputDirRuntimeVar(vr *spec.ValueRef, aliasMap map[string]string) bool {
	if vr == nil || vr.ContainsCredentialRef() {
		return false
	}
	vars := vr.ReferencedVariables()
	if _, ok := vars[celexp.VarOutputDir]; !ok {
		return false
	}
	for varName := range vars {
		switch varName {
		case celexp.VarActions, "__dynamic_root", "__dynamic_actions", celexp.VarCwd, celexp.VarExecution, celexp.VarItem, celexp.VarIndex:
			return false
		}
		if _, isAlias := aliasMap[varName]; isAlias {
			return false
		}
	}
	return true
}

// Generate builds a structured WhatIf dry-run report from a solution and
// pre-executed resolver data. Callers must execute resolvers (normally, not
// mocked) themselves and pass the data via Options.ResolverData.
// For each action, the provider's DescribeWhatIf is called with the
// materialized inputs to generate a context-specific WhatIf message.
func Generate(ctx context.Context, sol *solution.Solution, opts Options) (*Report, error) {
	ctx = spec.WithCredentialResolver(ctx, spec.PlaceholderCredentialResolver())
	tracker := redact.FromContext(ctx)
	if tracker == nil {
		tracker = redact.NewTracker()
		ctx = redact.WithTracker(ctx, tracker)
	}

	if _, ok := provider.SolutionDirectoryFromContext(ctx); !ok && sol != nil && runmode.FromContext(ctx) != runmode.API {
		if solPath := sol.GetPath(); solPath != "" && solPath != "-" &&
			!strings.HasPrefix(solPath, "catalog:") &&
			!strings.HasPrefix(solPath, "remote:") &&
			!strings.Contains(solPath, "://") {
			if c, classErr := source.Classify(solPath); classErr == nil && c.Kind == source.KindLocalFile {
				if absPath, absErr := provider.AbsFromContext(ctx, solPath); absErr == nil {
					ctx = provider.WithSolutionDirectory(ctx, filepath.Dir(absPath))
				}
			}
		}
	}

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

	var sensitiveVals []any
	sensitive := sensitiveResolverSet(sol, opts.ResolverContext, opts.SensitiveResolvers, reg)
	if len(sensitive) > 0 {
		sensitiveVals = execute.CollectSensitiveResolverValues(sol, opts.ResolverContext, resolverData)
		for name := range sensitive {
			if opts.ResolverContext != nil {
				if r, ok := opts.ResolverContext.GetResult(name); ok && r != nil && r.Value != nil {
					sensitiveVals = append(sensitiveVals, r.Value)
					continue
				}
			}
			if v, ok := resolverData[name]; ok && v != nil {
				sensitiveVals = append(sensitiveVals, v)
			}
		}
		ctx, tracker = execute.EnsureRedactionTracker(ctx, sensitiveVals)
	}

	// Build action plan with WhatIf messages
	if workflow != nil {
		if sol != nil && sol.Spec.HasFunctions() {
			if _, hasBinder := provider.TemplateFuncBinderFromContext(ctx); !hasBinder {
				binder, binderErr := sol.TemplateFuncBinder()
				if binderErr != nil {
					report.Warnings = append(report.Warnings, tracker.RedactString(fmt.Sprintf("compiling spec.functions: %v", binderErr)))
				} else if binder != nil {
					ctx = provider.WithTemplateFuncBinder(ctx, binder)
				}
			}
		}

		baseCwd := opts.Cwd
		if baseCwd == "" && runmode.FromContext(ctx) != runmode.API {
			if wd, ok := provider.WorkingDirectoryFromContext(ctx); ok && wd != "" {
				baseCwd = wd
			} else if invDir, ok := provider.InvokingDirectoryFromContext(ctx); ok && invDir != "" {
				baseCwd = invDir
			} else if wd, wdErr := provider.GetWorkingDirectory(ctx); wdErr == nil {
				baseCwd = wd
			}
		}

		if outDir, hasOutDir := provider.OutputDirectoryFromContext(ctx); (!hasOutDir || outDir == "") && runmode.FromContext(ctx) != runmode.API {
			cfgOutDir := execute.ActionExecutionConfigFromContext(ctx).OutputDir
			if cfgOutDir != "" || workflow.DefaultOutputDir != nil {
				resolvedOutDir, defErr := execute.ResolveEffectiveOutputDir(ctx, cfgOutDir, sol, workflow, resolverData, baseCwd, true, sensitive)
				if defErr != nil {
					prefix := "defaultOutputDir evaluation failed"
					if cfgOutDir != "" {
						prefix = "output directory resolution failed"
					}
					report.Warnings = append(report.Warnings, redact.DisplayError(fmt.Errorf("%s: %w", prefix, defErr), sensitiveVals, tracker).Error())
				} else if resolvedOutDir != "" {
					ctx = provider.WithOutputDirectory(ctx, resolvedOutDir)
				}
			}
		}

		planOutputDir := ""
		if runmode.FromContext(ctx) != runmode.API {
			if outDir, ok := provider.OutputDirectoryFromContext(ctx); ok && outDir != "" {
				planOutputDir = outDir
				report.OutputDir = tracker.RedactString(outDir)
			} else {
				planOutputDir = baseCwd
			}
		}

		graph, err := action.BuildGraph(ctx, workflow, resolverData, &action.BuildGraphOptions{
			Registry:      reg,
			Calls:         sol.Spec.Calls,
			PluginAliases: sol.PluginAliasMap(),
		})
		if err != nil {
			if len(sensitive) > 0 {
				report.Warnings = append(report.Warnings, fmt.Sprintf("action graph build failed: %s", redact.RedactedPlaceholder))
			} else {
				report.Warnings = append(report.Warnings, tracker.RedactString(fmt.Sprintf("action graph build failed: %v", err)))
			}
		} else {
			resolveDryRunOutputDirVars(ctx, graph, resolverData, planOutputDir)
			// Preserve unredacted materialized inputs for composite providers before
			// RedactGraphInputs replaces sensitive values in place with [REDACTED].
			var rawNestedInputs map[string]map[string]any
			var extraNestedTaint map[string]map[string]bool
			if reg != nil {
				for name, ea := range graph.Actions {
					if !canExpandNestedPlan(ea) {
						continue
					}
					p, found := reg.Get(ea.Provider)
					if !found {
						continue
					}
					if _, isNested := p.(NestedPlanProvider); isNested {
						rawCopy := cloneInputMap(ea.MaterializedInputs)
						var partialTaint map[string]bool
						if _, inputsDeferred := ea.DeferredInputs["inputs"]; inputsDeferred {
							var allResolved bool
							var resolvedSub map[string]any
							resolvedSub, partialTaint, allResolved = materializeCredentialOnlySubInputs(ctx, ea, resolverData, sensitive, graph.AliasMap)
							if !allResolved {
								// Leave nested plan deferred when any sub-input depends on
								// runtime __actions outputs rather than substituting child defaults.
								continue
							}
							if len(resolvedSub) > 0 {
								rawCopy["inputs"] = resolvedSub
							}
						}
						if rawNestedInputs == nil {
							rawNestedInputs = make(map[string]map[string]any)
						}
						rawNestedInputs[name] = rawCopy
						if len(partialTaint) > 0 {
							if extraNestedTaint == nil {
								extraNestedTaint = make(map[string]map[string]bool)
							}
							extraNestedTaint[name] = partialTaint
						}
					}
				}
			}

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

			childBaseOpts := Options{
				Registry: reg,
				Verbose:  opts.Verbose,
				Cwd:      opts.Cwd,
			}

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
					WhenSkipped:      ea.WhenSkipped,
				}

				if ea.When != nil && ea.When.Expr != nil {
					entry.When = tracker.RedactString(string(*ea.When.Expr))
				}

				// Deferred inputs
				if len(ea.DeferredInputs) > 0 {
					entry.DeferredInputs = make(map[string]string, len(ea.DeferredInputs))
					for k, v := range ea.DeferredInputs {
						entry.DeferredInputs[k] = v.Summary()
					}
				}

				// Generate WhatIf message from the provider, unless the action was
				// already determined to be skipped by its when condition at plan time
				// (in which case inputs were intentionally not materialized).
				matInputs := tracker.RedactMap(ea.MaterializedInputs)
				if ea.WhenSkipped {
					if entry.When != "" {
						entry.WhatIf = tracker.RedactString(fmt.Sprintf("Would be skipped (when condition %q evaluated to false)", entry.When))
					} else {
						entry.WhatIf = "Would be skipped (when condition evaluated to false)"
					}
				} else {
					entry.WhatIf = tracker.RedactString(describeWhatIf(ctx, reg, ea.Provider, matInputs))
				}

				// Check fingerprint status for actions with sources
				if !ea.WhenSkipped && len(ea.Sources) > 0 && opts.StateData != nil && opts.Cwd != "" {
					entry.FingerprintStatus, entry.FingerprintReason = checkFingerprintStatus(
						ctx, ea, opts.StateData, opts.Cwd,
					)
				}

				// Only include MaterializedInputs in verbose mode
				if opts.Verbose && len(matInputs) > 0 {
					entry.MaterializedInputs = matInputs
				}

				// Expand nested WhatIf plan when the provider supports NestedPlanProvider
				// and structural target/limit inputs are known at plan time.
				if rawInputs, hasNested := rawNestedInputs[name]; hasNested {
					if p, found := reg.Get(ea.Provider); found {
						if np, ok := p.(NestedPlanProvider); ok {
							secretProps, taintedSubInputs := detectNestedSecretInputs(ea, rawInputs, matInputs, sensitive)
							for k, v := range extraNestedTaint[name] {
								if v {
									if taintedSubInputs == nil {
										taintedSubInputs = make(map[string]bool)
									}
									taintedSubInputs[k] = true
								}
							}
							_, propDeferred := ea.DeferredInputs["propagateErrors"]
							collector := &nestedPlanCollector{}
							nestedCtx := context.WithValue(ctx, nestedCollectorKey{}, collector)
							if len(secretProps) > 0 {
								nestedCtx = provider.WithSecretProperties(nestedCtx, secretProps)
							}
							nestedCtx = WithSensitiveInputKeys(nestedCtx, taintedSubInputs)
							nestedCtx = WithDeferredChildInputs(nestedCtx, len(ea.DeferredInputs) > 0, propDeferred)

							children, nestedErr := np.GenerateNestedPlan(nestedCtx, rawInputs, childBaseOpts)
							if nestedErr != nil {
								return nil, nestedErr
							}
							for _, wn := range collector.warnings {
								report.Warnings = append(report.Warnings, tracker.RedactString(wn))
							}
							if collector.entryNote != "" {
								entry.WhatIf = fmt.Sprintf("%s (%s)", entry.WhatIf, tracker.RedactString(collector.entryNote))
							}
							if len(children) > 0 {
								entry.Children = children
							}
						}
					}
				}

				report.ActionPlan = append(report.ActionPlan, entry)
			}
		}
	}

	return report, nil
}

func canExpandNestedPlan(ea *action.ExpandedAction) bool {
	if ea == nil || ea.WhenSkipped || ea.Provider == "" {
		return false
	}
	for _, structuralKey := range []string{"source", "actions", "resolvers", "maxDepth"} {
		if _, deferred := ea.DeferredInputs[structuralKey]; deferred {
			return false
		}
	}
	return true
}

func materializeCredentialOnlySubInputs(
	ctx context.Context,
	ea *action.ExpandedAction,
	resolverData map[string]any,
	sensitive map[string]bool,
	aliasMap map[string]string,
) (map[string]any, map[string]bool, bool) {
	if ea == nil || ea.Action == nil || ea.Inputs == nil {
		return nil, nil, false
	}
	inVR := ea.Inputs["inputs"]
	if inVR == nil || inVR.Literal == nil {
		return nil, nil, false
	}
	litMap, ok := inVR.Literal.(map[string]any)
	if !ok || spec.IsValueRefMap(litMap) {
		return nil, nil, false
	}
	if len(litMap) == 0 {
		return map[string]any{}, nil, true
	}

	actionSensitive := effectiveActionSensitiveVars(ea, sensitive)

	var iterCtx *spec.IterationContext
	if ea.ForEachMetadata != nil && ea.ForEach != nil {
		iterCtx = &spec.IterationContext{
			Item:       ea.ForEachMetadata.Item,
			Index:      ea.ForEachMetadata.Index,
			ItemAlias:  ea.ForEach.Item,
			IndexAlias: ea.ForEach.Index,
		}
	}

	resolved := make(map[string]any, len(litMap))
	var tainted map[string]bool
	for subKey, rawSpec := range litMap {
		vr := nestedSpecToValueRef(rawSpec)
		if valueRefReferencesRuntimeState(vr, aliasMap) {
			return nil, nil, false
		}
		var val any
		var err error
		if iterCtx != nil {
			val, err = vr.ResolveWithIterationContext(ctx, resolverData, nil, iterCtx)
		} else {
			val, err = vr.Resolve(ctx, resolverData, nil)
		}
		if err != nil {
			// Runtime __actions dependencies cannot be evaluated accurately at plan
			// time; return false so the nested plan remains deferred rather than
			// substituting child default values.
			return nil, nil, false
		}
		resolved[subKey] = val
		if valueRefTaintedBySensitive(vr, actionSensitive, 0) {
			if tainted == nil {
				tainted = make(map[string]bool)
			}
			tainted[subKey] = true
		}
	}
	return resolved, tainted, true
}

func effectiveActionSensitiveVars(ea *action.ExpandedAction, sensitive map[string]bool) map[string]bool {
	if ea == nil || ea.Action == nil || ea.ForEach == nil || ea.ForEach.In == nil {
		return sensitive
	}
	inVR := ea.ForEach.In
	itemTainted := false
	if inVR.Literal != nil {
		if slice, ok := inVR.Literal.([]any); ok && ea.ForEachMetadata != nil &&
			ea.ForEachMetadata.Index >= 0 && ea.ForEachMetadata.Index < len(slice) {
			itemTainted = valueRefTaintedBySensitive(nestedSpecToValueRef(slice[ea.ForEachMetadata.Index]), sensitive, 0)
		} else {
			itemTainted = valueRefTaintedBySensitive(inVR, sensitive, 0)
		}
	} else {
		itemTainted = valueRefTaintedBySensitive(inVR, sensitive, 0)
	}
	if !itemTainted {
		return sensitive
	}
	cp := make(map[string]bool, len(sensitive)+2)
	for k, v := range sensitive {
		if v {
			cp[k] = true
		}
	}
	cp["__item"] = true
	if ea.ForEach.Item != "" {
		cp[ea.ForEach.Item] = true
	}
	return cp
}

func nestedSpecToValueRef(rawSpec any) *spec.ValueRef {
	if m, ok := rawSpec.(map[string]any); ok && spec.IsValueRefMap(m) {
		if parsed, err := spec.ParseNestedValueRef(m); err == nil {
			return parsed
		}
	}
	return &spec.ValueRef{Literal: rawSpec}
}

func valueRefReferencesRuntimeState(vr *spec.ValueRef, aliasMap map[string]string) bool {
	if vr == nil {
		return false
	}
	for varName := range vr.ReferencedVariables() {
		switch varName {
		case celexp.VarActions, celexp.VarCwd, celexp.VarOutputDir, celexp.VarExecution, celexp.VarRequest, "__dynamic_root", "__dynamic_actions":
			return true
		}
		if _, isAlias := aliasMap[varName]; isAlias {
			return true
		}
	}
	return false
}

func valueRefTaintedBySensitive(vr *spec.ValueRef, sensitive map[string]bool, depth int) bool {
	if vr == nil || depth > 32 {
		return false
	}
	if vr.ContainsCredentialRef() {
		return true
	}
	if vr.Resolver != nil {
		root := strings.TrimPrefix(*vr.Resolver, "_.")
		root, _, _ = strings.Cut(root, ".")
		return sensitive[root]
	}
	if vr.Expr != nil || vr.Tmpl != nil {
		if len(sensitive) == 0 {
			return false
		}
		for varName := range vr.ReferencedVariables() {
			if sensitive[varName] || varName == "__dynamic_root" || varName == "__dynamic_resolvers" {
				return true
			}
		}
		return false
	}
	if vr.Literal != nil {
		switch typed := vr.Literal.(type) {
		case map[string]any:
			if spec.IsValueRefMap(typed) {
				if nested, err := spec.ParseNestedValueRef(typed); err == nil {
					return valueRefTaintedBySensitive(nested, sensitive, depth+1)
				}
				return false
			}
			for _, elem := range typed {
				if valueRefTaintedBySensitive(nestedSpecToValueRef(elem), sensitive, depth+1) {
					return true
				}
			}
		case []any:
			for _, elem := range typed {
				if valueRefTaintedBySensitive(nestedSpecToValueRef(elem), sensitive, depth+1) {
					return true
				}
			}
		}
	}
	return false
}

func cloneInputMap(m map[string]any) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = cloneInputValue(v)
	}
	return out
}

func cloneInputValue(v any) any {
	switch typed := v.(type) {
	case map[string]any:
		return cloneInputMap(typed)
	case map[string]string:
		cp := make(map[string]string, len(typed))
		for k, elem := range typed {
			cp[k] = elem
		}
		return cp
	case []any:
		cp := make([]any, len(typed))
		for i, elem := range typed {
			cp[i] = cloneInputValue(elem)
		}
		return cp
	case []string:
		cp := make([]string, len(typed))
		copy(cp, typed)
		return cp
	case []byte:
		cp := make([]byte, len(typed))
		copy(cp, typed)
		return cp
	default:
		return v
	}
}

func detectNestedSecretInputs(
	ea *action.ExpandedAction,
	rawInputs, maskedInputs map[string]any,
	sensitive map[string]bool,
) (secretProps, taintedSubInputs map[string]bool) {
	actionSensitive := effectiveActionSensitiveVars(ea, sensitive)

	if ea != nil && ea.Action != nil && ea.Inputs != nil {
		for k, vr := range ea.Inputs {
			if k == "inputs" {
				// Sub-parameter sensitivity is tracked per key in taintedSubInputs so
				// public sibling parameters are never scrubbed as secret properties.
				continue
			}
			if valueRefTaintedBySensitive(vr, actionSensitive, 0) {
				if secretProps == nil {
					secretProps = make(map[string]bool)
				}
				secretProps[k] = true
			}
		}
		if inVR := ea.Inputs["inputs"]; inVR != nil {
			if litMap, ok := inVR.Literal.(map[string]any); ok && !spec.IsValueRefMap(litMap) {
				for subKey, subSpec := range litMap {
					if valueRefTaintedBySensitive(nestedSpecToValueRef(subSpec), actionSensitive, 0) {
						if taintedSubInputs == nil {
							taintedSubInputs = make(map[string]bool)
						}
						taintedSubInputs[subKey] = true
					}
				}
			} else if valueRefTaintedBySensitive(inVR, actionSensitive, 0) {
				if rawSub, ok := rawInputs["inputs"].(map[string]any); ok {
					for subKey := range rawSub {
						if taintedSubInputs == nil {
							taintedSubInputs = make(map[string]bool)
						}
						taintedSubInputs[subKey] = true
					}
				}
			}
		}
	}

	for k, rawVal := range rawInputs {
		if k == "inputs" {
			continue
		}
		var isDeferred bool
		if ea != nil {
			_, isDeferred = ea.DeferredInputs[k]
		}
		maskedVal, exists := maskedInputs[k]
		if (!exists && !isDeferred) || (exists && containsRedactedDiff(rawVal, maskedVal)) {
			if secretProps == nil {
				secretProps = make(map[string]bool)
			}
			secretProps[k] = true
		}
	}

	rawSub, ok := rawInputs["inputs"].(map[string]any)
	if !ok || len(rawSub) == 0 {
		return secretProps, taintedSubInputs
	}

	if maskedStr, isStr := maskedInputs["inputs"].(string); isStr && maskedStr == redact.RedactedPlaceholder {
		if taintedSubInputs == nil {
			taintedSubInputs = make(map[string]bool, len(rawSub))
		}
		for k := range rawSub {
			taintedSubInputs[k] = true
		}
		return secretProps, taintedSubInputs
	}

	if maskedSub, isMap := maskedInputs["inputs"].(map[string]any); isMap {
		for k, rawVal := range rawSub {
			maskedVal, exists := maskedSub[k]
			if !exists || containsRedactedDiff(rawVal, maskedVal) {
				if taintedSubInputs == nil {
					taintedSubInputs = make(map[string]bool)
				}
				taintedSubInputs[k] = true
			}
		}
	}

	return secretProps, taintedSubInputs
}

func containsRedactedDiff(rawVal, maskedVal any) bool {
	if maskedStr, ok := maskedVal.(string); ok {
		if maskedStr == redact.RedactedPlaceholder {
			rawStr, rawIsStr := rawVal.(string)
			return !rawIsStr || rawStr != redact.RedactedPlaceholder
		}
		if rawStr, rawIsStr := rawVal.(string); rawIsStr {
			return rawStr != maskedStr && strings.Contains(maskedStr, redact.RedactedPlaceholder)
		}
		return false
	}

	switch rawTyped := rawVal.(type) {
	case map[string]any:
		maskedMap, ok := maskedVal.(map[string]any)
		if !ok {
			return false
		}
		for k, rv := range rawTyped {
			mv, exists := maskedMap[k]
			if !exists || containsRedactedDiff(rv, mv) {
				return true
			}
		}
	case map[string]string:
		maskedMap, ok := maskedVal.(map[string]string)
		if !ok {
			return false
		}
		for k, rv := range rawTyped {
			mv, exists := maskedMap[k]
			if !exists || containsRedactedDiff(rv, mv) {
				return true
			}
		}
	case []any:
		maskedSlice, ok := maskedVal.([]any)
		if !ok {
			return false
		}
		for i, rv := range rawTyped {
			if i < len(maskedSlice) && containsRedactedDiff(rv, maskedSlice[i]) {
				return true
			}
		}
	case []string:
		maskedSlice, ok := maskedVal.([]string)
		if !ok {
			return false
		}
		for i, rv := range rawTyped {
			if i < len(maskedSlice) && containsRedactedDiff(rv, maskedSlice[i]) {
				return true
			}
		}
	case []byte:
		maskedBytes, ok := maskedVal.([]byte)
		if !ok {
			return false
		}
		return string(rawTyped) != string(maskedBytes) && strings.Contains(string(maskedBytes), redact.RedactedPlaceholder)
	}
	return false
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
