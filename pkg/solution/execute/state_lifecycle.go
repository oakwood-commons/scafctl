// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package execute

import (
	"context"
	"fmt"

	"github.com/oakwood-commons/scafctl/pkg/action"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/resolver"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/state"
)

// ScopeWorkflowAndResolvers filters sol.Spec.Workflow to targetActions (plus
// transitive dependsOn and finally actions) and computes the matching resolver
// dependency closure when targetActions is non-empty.
//
// When sol has no workflow, a non-empty targetActions returns an error; an
// empty targetActions returns (nil, sol.Spec.ResolversToSlice(), nil).
// When targetActions is empty on a workflow solution, all solution resolvers
// are returned alongside the default-filtered workflow.
func ScopeWorkflowAndResolvers(
	sol *solution.Solution,
	targetActions []string,
	stateCfg *state.Config,
	lookup ProviderLookup,
	opts ...FilterOption,
) (*action.Workflow, []*resolver.Resolver, error) {
	if sol == nil {
		return nil, nil, fmt.Errorf("solution cannot be nil")
	}

	if !sol.Spec.HasWorkflow() {
		if len(targetActions) > 0 {
			return nil, nil, fmt.Errorf("solution %q defines no workflow actions", sol.Metadata.Name)
		}
		return nil, sol.Spec.ResolversToSlice(), nil
	}

	wf, err := action.FilterWorkflowActions(sol.Spec.Workflow, targetActions)
	if err != nil {
		return nil, nil, err
	}
	if len(targetActions) == 0 {
		return wf, sol.Spec.ResolversToSlice(), nil
	}

	var descLookup provider.DescriptorLookup
	if lookup != nil {
		descLookup = lookup.DescriptorLookup()
	}
	scoped := ResolversForWorkflow(sol, wf, stateCfg, descLookup, opts...)
	if scoped == nil {
		// Explicit empty slice prevents execute.Resolvers from falling back to
		// executing all solution resolvers when the target action references none.
		scoped = []*resolver.Resolver{}
	}
	return wf, scoped, nil
}

// HasBareWorkflowSideEffects reports whether a workflow run without selected
// default actions still has work to perform: finally steps, declared workflow
// outputs, or at least one state.save target that is not statically disabled.
func HasBareWorkflowSideEffects(w *action.Workflow, stateCfg *state.Config) bool {
	return action.HasFinallyActions(w) || action.HasWorkflowOutputs(w) || state.HasActiveSaveTarget(stateCfg)
}

// BuildStateCommandInfo constructs state.CommandInfo from a subcommand label
// and parameter map for state provenance metadata.
func BuildStateCommandInfo(subcommand string, params map[string]any) state.CommandInfo {
	paramStrs := make(map[string]string, len(params))
	for k, v := range params {
		paramStrs[k] = fmt.Sprintf("%v", v)
	}
	return state.CommandInfo{
		Subcommand: subcommand,
		Parameters: paramStrs,
	}
}

// BuildStateSolutionMeta constructs state.SolutionMeta from a solution's metadata.
func BuildStateSolutionMeta(sol *solution.Solution) state.SolutionMeta {
	if sol == nil {
		return state.SolutionMeta{}
	}
	meta := state.SolutionMeta{
		Name: sol.Metadata.Name,
	}
	if sol.Metadata.Version != nil {
		meta.Version = sol.Metadata.Version.String()
	}
	return meta
}

// DeferredValidationFailures returns the set of resolver names whose deferred
// (cross-resolver) validation failed so their immutable values are not locked.
// Returns nil when deferred validation did not run or reported no failures.
func DeferredValidationFailures(resolverCtx *resolver.Context) map[string]bool {
	if resolverCtx == nil {
		return nil
	}
	summary := resolverCtx.DeferredValidation()
	if summary == nil || len(summary.Results) == 0 {
		return nil
	}
	failed := make(map[string]bool, len(summary.Results))
	for _, rf := range summary.Results {
		failed[rf.ResolverName] = true
	}
	return failed
}

// StateLoadOptions configures pre-execution state loading via LoadState.
type StateLoadOptions struct {
	// Config overrides sol.State when non-nil. When nil, sol.State is used.
	Config *state.Config

	// Subcommand records the invoking command label in state metadata.
	Subcommand string

	// WorkingDir sets the base directory for relative state provider locations.
	WorkingDir string

	// DryRun records missing-lock errors as warnings instead of aborting load
	// and marks the session read-only (callers must not checkpoint or save).
	DryRun bool

	// AllowMissingLocks waives missing-lock errors on lock-less state documents.
	AllowMissingLocks bool

	// ManagerOptions appends optional state.ManagerOption values.
	ManagerOptions []state.ManagerOption

	// ResolverConfig configures Phase-A pre-load resolver execution when
	// state.enabled or state.load inputs reference state-independent resolvers.
	ResolverConfig ResolverExecutionConfig
}

// StateSession holds the active state lifecycle handles established by
// LoadState for use across resolver execution, immutable verification,
// checkpointing, and post-execution saving.
type StateSession struct {
	// Manager orchestrates state verification, checkpointing, and saving.
	// Nil when no state configuration is active.
	Manager *state.Manager

	// Config is the effective state configuration when state is enabled, or nil
	// when unconfigured or skipped by state.enabled.
	Config *state.Config

	// Data is the loaded state document, or nil when state is inactive/skipped.
	Data *state.Data

	// LoadResult holds the detailed outcome returned by the state manager.
	LoadResult *state.LoadResult

	// MergedParams is the effective parameter set (saved params merged with
	// supplied params, supplied params winning on conflict).
	MergedParams map[string]any

	// Seed holds Phase-A resolver results computed during two-phase state load.
	// Pass via ResolverExecutionConfig.SeededResults to avoid re-executing them.
	Seed map[string]*resolver.ExecutionResult

	// MissingLocksWarning holds a non-fatal *state.MissingLocksError when
	// DryRun or AllowMissingLocks allowed execution to proceed.
	MissingLocksWarning error
}

// Active reports whether state was loaded and is active for verification and
// persistence in this session.
func (s *StateSession) Active() bool {
	return s != nil && s.Manager != nil && s.Data != nil
}

// VerifyImmutables checks resolved immutable values against loaded locks before
// any side-effecting action runs or state is written.
func (s *StateSession) VerifyImmutables(resolverCtx *resolver.Context, resolvers []*resolver.Resolver) error {
	if !s.Active() {
		return nil
	}
	return s.Manager.VerifyImmutables(s.Data, resolverCtx, resolvers)
}

// Checkpoint writes any checkpoint: true save targets after immutable
// verification and before workflow actions run. Returns the deferred-validation
// skip set to reuse in Save.
func (s *StateSession) Checkpoint(
	ctx context.Context,
	sol *solution.Solution,
	resolverCtx *resolver.Context,
	resolvers []*resolver.Resolver,
	params, resolverData map[string]any,
) (map[string]bool, error) {
	if !s.Active() {
		return nil, nil
	}
	skip := DeferredValidationFailures(resolverCtx)
	if err := s.Manager.Checkpoint(ctx, s.Data, resolverCtx, resolvers, params, resolverData, BuildStateSolutionMeta(sol), skip); err != nil {
		return skip, err
	}
	return skip, nil
}

// Save persists state to every configured save target after successful
// execution.
func (s *StateSession) Save(
	ctx context.Context,
	sol *solution.Solution,
	resolverCtx *resolver.Context,
	resolvers []*resolver.Resolver,
	params, resolverData map[string]any,
	skip map[string]bool,
) (*state.SaveResult, error) {
	if !s.Active() {
		return nil, nil
	}
	return s.Manager.Save(ctx, s.Data, resolverCtx, resolvers, params, resolverData, BuildStateSolutionMeta(sol), skip)
}

// LoadState executes the pre-execution state lifecycle for sol:
//  1. Resolves the state config (opts.Config, falling back to sol.State).
//  2. Runs two-phase state pre-load (LoadTwoPhase) so state.enabled and load
//     inputs can reference state-independent resolvers.
//  3. Checks missing immutable locks (failing unless opts.DryRun or
//     opts.AllowMissingLocks is set).
//  4. Enriches the returned context with state.WithState and exposes merged
//     parameters and Phase-A seeds on the returned StateSession.
func LoadState(
	ctx context.Context,
	sol *solution.Solution,
	params map[string]any,
	registry ProviderLookup,
	opts StateLoadOptions,
) (context.Context, *StateSession, error) {
	stateCfg := opts.Config
	if stateCfg == nil && sol != nil {
		stateCfg = sol.State
	}
	if stateCfg == nil {
		return ctx, &StateSession{MergedParams: params}, nil
	}
	if sol == nil {
		return ctx, nil, fmt.Errorf("solution cannot be nil")
	}

	mgrOpts := make([]state.ManagerOption, 0, len(opts.ManagerOptions)+1)
	if opts.WorkingDir != "" {
		mgrOpts = append(mgrOpts, state.WithWorkingDirectory(opts.WorkingDir))
	}
	mgrOpts = append(mgrOpts, opts.ManagerOptions...)

	mgr := state.NewManager(stateCfg, registry, state.RuntimeProvenanceFromContext(ctx), mgrOpts...)

	allResolvers := sol.Spec.ResolversToSlice()
	var descLookup resolver.DescriptorLookup
	if registry != nil {
		descLookup = registry.DescriptorLookup()
	}

	phaseACfg := opts.ResolverConfig
	twoPhaseIn := state.TwoPhaseInput{
		Resolvers: allResolvers,
		Lookup:    descLookup,
		Calls:     sol.Spec.Calls,
		RunResolvers: func(rctx context.Context, subset []*resolver.Resolver) (*resolver.Context, error) {
			cfgCopy := phaseACfg
			cfgCopy.Resolvers = subset
			cfgCopy.SeededResults = nil
			out, err := Resolvers(rctx, sol, params, registry, cfgCopy)
			if err != nil {
				return nil, err
			}
			return out.Context, nil
		},
	}

	loadRes, err := mgr.LoadTwoPhase(ctx, params, BuildStateCommandInfo(opts.Subcommand, params), twoPhaseIn)
	if err != nil {
		return ctx, nil, err
	}

	session := &StateSession{
		Manager:      mgr,
		LoadResult:   loadRes.LoadResult,
		MergedParams: params,
		Seed:         loadRes.Seed,
	}

	if mlErr := state.CheckMissingLocks(loadRes.LoadResult, allResolvers); mlErr != nil {
		if !opts.DryRun && !opts.AllowMissingLocks {
			return ctx, nil, fmt.Errorf("state load: %w", mlErr)
		}
		session.MissingLocksWarning = mlErr
	}

	if !loadRes.Skipped {
		ctx = loadRes.Ctx
		session.Config = stateCfg
		session.Data = loadRes.Data
		session.MergedParams = loadRes.MergedParams
	}

	return ctx, session, nil
}

// StatePhaseAResolvers returns the transitive dependency closure of Phase A
// pre-load resolvers required to evaluate state.enabled and state.load.inputs
// before existing state is loaded.
func StatePhaseAResolvers(
	sol *solution.Solution,
	stateCfg *state.Config,
	allResolvers []*resolver.Resolver,
	lookup resolver.DescriptorLookup,
) []*resolver.Resolver {
	if sol == nil || stateCfg == nil || len(allResolvers) == 0 {
		return nil
	}
	part := state.BuildPartition(allResolvers, lookup, sol.Spec.Calls, state.ReadProviderName)
	roots := state.PhaseARoots(stateCfg, part)
	if len(roots) == 0 {
		return nil
	}
	phaseASet := resolver.TransitiveDependencies(allResolvers, lookup, sol.Spec.Calls, roots)
	if len(phaseASet) == 0 {
		return nil
	}
	subset := make([]*resolver.Resolver, 0, len(phaseASet))
	for _, r := range allResolvers {
		if r != nil && phaseASet[r.Name] {
			subset = append(subset, r)
		}
	}
	return subset
}

// UnionResolvers returns a deduplicated slice containing all non-nil resolvers
// from base followed by any additional non-nil resolvers from extra not already
// present by name.
func UnionResolvers(base, extra []*resolver.Resolver) []*resolver.Resolver {
	if len(extra) == 0 {
		return base
	}
	seen := make(map[string]struct{}, len(base)+len(extra))
	out := make([]*resolver.Resolver, 0, len(base)+len(extra))
	for _, r := range base {
		if r == nil {
			continue
		}
		if _, dup := seen[r.Name]; dup {
			continue
		}
		seen[r.Name] = struct{}{}
		out = append(out, r)
	}
	for _, r := range extra {
		if r == nil {
			continue
		}
		if _, dup := seen[r.Name]; dup {
			continue
		}
		seen[r.Name] = struct{}{}
		out = append(out, r)
	}
	return out
}
