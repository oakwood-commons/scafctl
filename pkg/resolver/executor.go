// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package resolver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/oakwood-commons/scafctl/pkg/call"
	"github.com/oakwood-commons/scafctl/pkg/celexp"
	"github.com/oakwood-commons/scafctl/pkg/logger"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/redact"
	"github.com/oakwood-commons/scafctl/pkg/runmode"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/spec"
	"github.com/oakwood-commons/scafctl/pkg/telemetry"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
)

// RegistryInterface defines the interface for provider registries

// Log key constants for structured logging.
const (
	logKeyProvider = "provider"
	logKeyStep     = "step"
)

type RegistryInterface interface {
	// Register(p provider.Provider) error
	Get(name string) (provider.Provider, bool)
	// List() []provider.Provider
	// DescriptorLookup returns a function that looks up provider descriptors by name.
	// Returns nil if the registry does not support descriptor lookup.
	DescriptorLookup() DescriptorLookup
}

const (
	// SkipReasonCondition indicates a resolver was skipped because its when condition evaluated to false.
	SkipReasonCondition = "condition"
	// SkipReasonDependencyFailed indicates a resolver was skipped because a dependency failed.
	SkipReasonDependencyFailed = "dependency-failed"
)

// ProgressCallback is an interface for receiving execution progress events.
// Implementations can use this to display progress bars, log events, etc.
type ProgressCallback interface {
	// OnPhaseStart is called when a new execution phase begins
	OnPhaseStart(phaseNum int, resolverNames []string)
	// OnResolverComplete is called when a resolver completes successfully.
	// elapsed is the pure execution time of the resolver.
	OnResolverComplete(resolverName string, elapsed time.Duration)
	// OnResolverFailed is called when a resolver fails
	OnResolverFailed(resolverName string, err error)
	// OnResolverSkipped is called when a resolver is skipped
	OnResolverSkipped(resolverName string)
}

// SkipReasonProgressCallback is an optional extension of ProgressCallback that
// receives the structured reason a resolver was skipped (such as
// SkipReasonCondition or SkipReasonDependencyFailed).
type SkipReasonProgressCallback interface {
	ProgressCallback
	OnResolverSkippedWithReason(resolverName, reason string)
}

func (e *Executor) notifyResolverSkipped(resolverName, reason string) {
	if e.progressCallback == nil {
		return
	}
	if cb, ok := e.progressCallback.(SkipReasonProgressCallback); ok {
		cb.OnResolverSkippedWithReason(resolverName, reason)
		return
	}
	e.progressCallback.OnResolverSkipped(resolverName)
}

// Executor executes resolvers in phases with concurrency control
type Executor struct {
	registry           RegistryInterface
	timeout            time.Duration
	maxConcurrency     int                         // Max concurrent resolvers per phase (0 = unlimited)
	phaseTimeout       time.Duration               // Max time per phase
	warnValueSize      int64                       // Warn when value exceeds this size in bytes (0 = disabled)
	maxValueSize       int64                       // Fail when value exceeds this size in bytes (0 = disabled)
	progressCallback   ProgressCallback            // Optional callback for progress events
	validateAll        bool                        // Continue execution and collect all errors instead of stopping at first
	nonFatalValidation bool                        // Treat validation failures as non-fatal: collect them but do not skip dependents
	skipValidation     bool                        // Skip the validation phase of all resolvers
	skipTransform      bool                        // Skip the transform and validation phases of all resolvers
	deferredValidation bool                        // Run the post-resolution deferred (cross-resolver) validation phase
	mockedResolvers    map[string]any              // Pre-populated resolver values that skip execution
	seededResults      map[string]*ExecutionResult // Pre-computed results (e.g. state pre-load phase) reused without re-execution
	calls              map[string]*spec.Call       // Reusable call definitions invoked via call + args
	dedupMemo          *call.Memo                  // Per-run memo for opt-in call de-duplication
	templateFuncBinder provider.TemplateFuncBinder // Author-defined template helper functions (spec.functions)
}

// ExecutorOption is a functional option for configuring the Executor
type ExecutorOption func(*Executor)

// WithMaxConcurrency sets the maximum number of resolvers that can execute concurrently per phase
func WithMaxConcurrency(maxConcurrency int) ExecutorOption {
	return func(e *Executor) {
		e.maxConcurrency = maxConcurrency
	}
}

// WithPhaseTimeout sets the maximum time allowed for each phase to complete
func WithPhaseTimeout(timeout time.Duration) ExecutorOption {
	return func(e *Executor) {
		e.phaseTimeout = timeout
	}
}

// WithDefaultTimeout sets the default timeout for individual resolver execution
func WithDefaultTimeout(timeout time.Duration) ExecutorOption {
	return func(e *Executor) {
		e.timeout = timeout
	}
}

// WithWarnValueSize sets the size threshold for warning about large values
// Set to 0 to disable warnings
func WithWarnValueSize(bytes int64) ExecutorOption {
	return func(e *Executor) {
		e.warnValueSize = bytes
	}
}

// WithMaxValueSize sets the maximum allowed value size in bytes
// Values exceeding this limit will cause resolver execution to fail
// Set to 0 to disable the limit
func WithMaxValueSize(bytes int64) ExecutorOption {
	return func(e *Executor) {
		e.maxValueSize = bytes
	}
}

// WithProgressCallback sets a callback for receiving execution progress events.
// This enables real-time progress reporting during resolver execution.
func WithProgressCallback(callback ProgressCallback) ExecutorOption {
	return func(e *Executor) {
		e.progressCallback = callback
	}
}

// WithValidateAll enables validate-all mode where execution continues even when
// resolvers fail, collecting all errors instead of stopping at the first error.
// Resolvers that depend on failed resolvers will be skipped.
func WithValidateAll(enabled bool) ExecutorOption {
	return func(e *Executor) {
		e.validateAll = enabled
	}
}

// WithNonFatalValidation treats validation-rule failures as non-fatal: execution
// continues and all errors are collected (like validate-all), but a resolver
// that fails only a validation rule still produces a usable value, so its
// dependents are NOT skipped. Resolve and transform failures remain fatal and
// still skip dependents. This powers `run resolver`, which must surface a full,
// inspectable view of the data layer even when business-rule validations fail.
func WithNonFatalValidation(enabled bool) ExecutorOption {
	return func(e *Executor) {
		e.nonFatalValidation = enabled
	}
}

// WithSkipValidation disables the validation phase for all resolvers.
// When enabled, resolvers will execute their resolve and transform phases
// but skip validation entirely.
func WithSkipValidation(enabled bool) ExecutorOption {
	return func(e *Executor) {
		e.skipValidation = enabled
	}
}

// WithSkipTransform disables the transform and validation phases for all resolvers.
// When enabled, resolvers will execute only the resolve phase, returning the raw
// resolved value without any transformations or validations applied.
func WithSkipTransform(enabled bool) ExecutorOption {
	return func(e *Executor) {
		e.skipTransform = enabled
	}
}

// WithDeferredValidation enables or disables the post-resolution deferred
// validation phase, which evaluates cross-resolver validation rules (rules that
// reference resolvers other than their owner) after every resolver has resolved.
// It is enabled by default; disable it to evaluate only inline (self-only)
// validations. Disabling has no effect when validation is already skipped via
// WithSkipValidation or WithSkipTransform.
func WithDeferredValidation(enabled bool) ExecutorOption {
	return func(e *Executor) {
		e.deferredValidation = enabled
	}
}

// WithMockedResolvers pre-populates resolver values so that the corresponding
// resolvers skip execution entirely and return the mocked value. This enables
// functional testing of downstream resolvers and CEL expressions without
// hitting external APIs or services.
func WithMockedResolvers(mocks map[string]any) ExecutorOption {
	return func(e *Executor) {
		e.mockedResolvers = mocks
	}
}

// WithSeededResults pre-populates resolver results computed in an earlier pass
// (for example the resolvers run during the two-phase state pre-load) so that
// those resolvers are not executed a second time in the main run. Unlike
// WithMockedResolvers -- a testing affordance that supplies synthetic values --
// seeded results are the genuine outputs of a real prior execution. A seeded
// resolver skips execution entirely (including its when condition) and its
// value is reused verbatim; as with mocked resolvers, per-run execution metadata
// (provider call count, duration) reflects the skipped main-run pass rather than
// the original execution.
func WithSeededResults(seeded map[string]*ExecutionResult) ExecutorOption {
	return func(e *Executor) {
		e.seededResults = seeded
	}
}

// WithCalls registers the solution's reusable call definitions (spec.calls) so
// that resolve/transform/validate steps invoking a definition via call + args
// can be expanded and executed.
func WithCalls(calls map[string]*spec.Call) ExecutorOption {
	return func(e *Executor) {
		e.calls = calls
	}
}

// WithTemplateFuncBinder registers the solution's author-defined template helper
// functions (spec.functions) so that Go templates rendered during resolution can
// invoke them as {{ name arg... }}. A nil binder is a no-op.
func WithTemplateFuncBinder(binder provider.TemplateFuncBinder) ExecutorOption {
	return func(e *Executor) {
		e.templateFuncBinder = binder
	}
}

// NewExecutor creates a new resolver executor
func NewExecutor(registry RegistryInterface, opts ...ExecutorOption) *Executor {
	executor := &Executor{
		registry:           registry,
		timeout:            settings.DefaultResolverTimeout,
		maxConcurrency:     0, // unlimited by default
		phaseTimeout:       settings.DefaultPhaseTimeout,
		deferredValidation: true, // deferred cross-resolver validation is on by default
		dedupMemo:          call.NewMemo(),
	}

	for _, opt := range opts {
		opt(executor)
	}

	return executor
}

// ConfigInput holds the configuration values for resolver executor initialization.
// This mirrors config.ResolverConfig but avoids circular dependencies.
type ConfigInput struct {
	// Timeout is the default timeout per resolver execution
	Timeout time.Duration `json:"timeout" yaml:"timeout" doc:"Default timeout per resolver execution"`
	// PhaseTimeout is the maximum time for each resolution phase
	PhaseTimeout time.Duration `json:"phaseTimeout" yaml:"phaseTimeout" doc:"Maximum time for each resolution phase"`
	// MaxConcurrency is the maximum concurrent resolvers per phase (0 = unlimited)
	MaxConcurrency int `json:"maxConcurrency" yaml:"maxConcurrency" doc:"Maximum concurrent resolvers per phase (0 = unlimited)" maximum:"1000" example:"10"`
	// WarnValueSize is the warn threshold in bytes (0 = disabled)
	WarnValueSize int64 `json:"warnValueSize" yaml:"warnValueSize" doc:"Warn threshold in bytes (0 = disabled)" example:"1048576"`
	// MaxValueSize is the max value size in bytes (0 = disabled)
	MaxValueSize int64 `json:"maxValueSize" yaml:"maxValueSize" doc:"Max value size in bytes (0 = disabled)" example:"10485760"`
	// ValidateAll enables collecting all errors instead of stopping at first
	ValidateAll bool `json:"validateAll" yaml:"validateAll" doc:"Collect all validation errors instead of stopping at first"`
}

// NewExecutorFromAppConfig creates a new resolver executor using app configuration.
// CLI flags can override these defaults using the returned executor options.
//
// Example:
//
//	cfg := resolver.ResolverConfigInput{
//	    Timeout:        30 * time.Second,
//	    PhaseTimeout:   5 * time.Minute,
//	    MaxConcurrency: 0,
//	}
//	opts := resolver.OptionsFromAppConfig(cfg)
//	executor := resolver.NewExecutor(registry, opts...)
func OptionsFromAppConfig(cfg ConfigInput) []ExecutorOption {
	var opts []ExecutorOption

	if cfg.Timeout > 0 {
		opts = append(opts, WithDefaultTimeout(cfg.Timeout))
	}
	if cfg.PhaseTimeout > 0 {
		opts = append(opts, WithPhaseTimeout(cfg.PhaseTimeout))
	}
	if cfg.MaxConcurrency > 0 {
		opts = append(opts, WithMaxConcurrency(cfg.MaxConcurrency))
	}
	if cfg.WarnValueSize > 0 {
		opts = append(opts, WithWarnValueSize(cfg.WarnValueSize))
	}
	if cfg.MaxValueSize > 0 {
		opts = append(opts, WithMaxValueSize(cfg.MaxValueSize))
	}
	if cfg.ValidateAll {
		opts = append(opts, WithValidateAll(true))
	}

	return opts
}

// Execute runs all resolvers in phases and returns the enriched context.
// Use FromContext(ctx) to retrieve the resolver results.
func (e *Executor) Execute(ctx context.Context, resolvers []*Resolver, params map[string]any) (context.Context, error) {
	lgr := logger.FromContext(ctx)

	// Span for the full resolver pass so per-resolver child spans nest under it.
	ctx, span := telemetry.Tracer(telemetry.TracerResolver).Start(ctx, "resolver.Execute",
		trace.WithAttributes(attribute.Int("resolver.count", len(resolvers))),
	)
	defer span.End()

	// Create descriptor lookup function from registry
	lookup := e.registry.DescriptorLookup()

	// Reset the opt-in de-duplication memo at the start of each run.
	e.dedupMemo = call.NewMemo()

	// Build execution phases. Call definitions are strictly isolated, so invoking
	// a call contributes no extra resolver dependencies.
	buildResult, err := BuildPhasesWithCalls(resolvers, lookup, e.calls)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return ctx, fmt.Errorf("failed to build execution phases: %w", err)
	}

	lgr.V(1).Info("resolver execution plan", "phases", len(buildResult.Phases))

	// Ensure a run-level secret redaction tracker is attached to ctx and
	// propagated on the returned context so downstream phases (such as actions)
	// scrub secrets resolved or derived during resolver execution.
	if redact.FromContext(ctx) == nil {
		ctx = redact.WithTracker(ctx, redact.NewTracker())
	}
	sensitiveResolvers := make(map[string]bool, len(resolvers))
	for _, r := range resolvers {
		if r != nil && r.Sensitive {
			sensitiveResolvers[r.Name] = true
		}
	}
	ctx = context.WithValue(ctx, sensitiveResolversKey{}, sensitiveResolvers)

	// Create resolver context
	resolverCtx := NewContext()
	ctx = WithContext(ctx, resolverCtx)

	// Inject pre-execution plan topology as __plan so resolvers can reference
	// phase number, dependency list, and dependency count in when conditions
	// and provider inputs before any resolver executes.
	resolverCtx.Set(celexp.VarPlan, buildResult.Plan.ToMap())

	// Add parameters to context for parameter provider
	ctx = provider.WithParameters(ctx, params)

	// Inject the author-defined template function binder (spec.functions) so the
	// go-template provider can expose the solution's helpers to its templates.
	if e.templateFuncBinder != nil {
		ctx = provider.WithTemplateFuncBinder(ctx, e.templateFuncBinder)
	}

	// Also add parameters directly to resolver context for CEL expressions
	for key, value := range params {
		if key == celexp.VarRequest {
			continue
		}
		resolverCtx.Set(key, value)
	}

	// Inject mocked resolver values. These resolvers will be skipped during
	// execution (see executeResolver) and downstream resolvers can reference
	// them normally via CEL expressions.
	for name, value := range e.mockedResolvers {
		resolverCtx.SetResult(name, &ExecutionResult{
			Value:  value,
			Status: ExecutionStatusSuccess,
		})
		lgr.V(1).Info("injected mocked resolver value", "resolver", name)
	}

	// Inject seeded resolver results (e.g. from the two-phase state pre-load).
	// These resolvers already ran, so their values are made available up front
	// and their execution is skipped (see executeResolver) rather than repeated.
	for name, seeded := range e.seededResults {
		if seeded == nil {
			continue
		}
		// A seeded resolver that was skipped must stay absent from _ (the
		// resolver context map), while preserving its metadata in results.
		if seeded.Status == ExecutionStatusSkipped {
			resolverCtx.SetSkippedResult(name, seeded)
			lgr.V(1).Info("skipped seeded resolver result — kept absent from evaluation context", "resolver", name)
			continue
		}
		resolverCtx.SetResult(name, seeded)
		if seeded.CredentialBacked && seeded.Value != nil && sensitiveResolvers[name] {
			redact.FromContext(ctx).TrackValue(seeded.Value)
		}
		lgr.V(1).Info("injected seeded resolver result", "resolver", name)
	}

	// Inject the caller's invoking working directory as __cwd in the evaluation
	// data map only (never in results or snapshots). Multi-tenant API executions
	// always bind an empty string so host filesystem paths are never exposed,
	// and binding after params ensures caller-supplied parameters cannot override __cwd.
	var invokingCwd string
	if runmode.FromContext(ctx) == runmode.API {
		invokingCwd = ""
	} else if dir, ok := provider.InvokingDirectoryFromContext(ctx); ok {
		invokingCwd = dir
	} else if dir, wdErr := provider.GetWorkingDirectory(ctx); wdErr == nil {
		invokingCwd = dir
	}
	resolverCtx.SetContextVar(celexp.VarCwd, invokingCwd)
	if _, ok := provider.RequestMetadataFromContext(ctx); !ok {
		ctx = provider.WithRequestMetadata(ctx, provider.DefaultCLIRequestMap())
	}

	// Track failed resolvers for validate-all / non-fatal-validation mode. The
	// stored value classifies why the resolver failed so dependents are only
	// skipped when the dependency produced no usable value.
	var failedResolvers sync.Map // key: resolver name, value: resolverFailureKind
	var aggregatedError *AggregatedExecutionError
	if e.collectErrors() {
		aggregatedError = &AggregatedExecutionError{}
	}

	// Build dependency map for all resolvers (used in validate-all mode).
	// Re-use the deps map already computed by BuildPhases.
	depsMap := buildResult.Deps

	// Execute phases sequentially
	for _, phase := range buildResult.Phases {
		lgr.V(1).Info("executing resolver phase",
			"phase", phase.Phase,
			"resolvers", len(phase.Resolvers))

		// Notify callback of phase start
		if e.progressCallback != nil {
			resolverNames := make([]string, len(phase.Resolvers))
			for i, r := range phase.Resolvers {
				resolverNames[i] = r.Name
			}
			e.progressCallback.OnPhaseStart(phase.Phase, resolverNames)
		}

		phaseErr := e.executePhase(ctx, phase, &failedResolvers, depsMap, aggregatedError)
		if phaseErr != nil {
			if !e.collectErrors() {
				phaseWrapErr := fmt.Errorf("phase %d failed: %w", phase.Phase, phaseErr)
				recordSpanError(span, phaseWrapErr, "resolver phase failed", errorTouchesSensitiveResolver(phaseErr, sensitiveResolvers))
				return ctx, phaseWrapErr
			}
			// In collect-errors mode, continue to next phase
			lgr.V(1).Info("phase had errors but continuing in collect-errors mode",
				"phase", phase.Phase)
		}
	}

	lgr.V(1).Info("resolver execution complete", "total_phases", len(buildResult.Phases))

	// Deferred (cross-resolver) validation phase. Runs after all resolvers have
	// resolved so rules that reference other resolvers can read their final
	// values. Skipped when validation is disabled or deferred validation is off.
	if e.deferredValidation && !e.skipValidation && !e.skipTransform && len(buildResult.DeferredWork) > 0 {
		resolverMap := make(map[string]*Resolver, len(resolvers))
		for _, r := range resolvers {
			resolverMap[r.Name] = r
		}

		summary := e.runDeferredValidation(ctx, buildResult.DeferredWork, resolverMap, &failedResolvers)
		resolverCtx.SetDeferredValidation(summary)

		if summary.HasFailures() {
			switch {
			case e.nonFatalValidation, e.validateAll:
				// Collect-errors modes (run resolver non-fatal, validate-all): fold
				// deferred failures into the aggregated error so they surface through
				// the same validation-diagnostic path as inline failures. Values stay
				// inspectable and state persistence is skipped. The typed summary is
				// also available via the context.
				if aggregatedError == nil {
					aggregatedError = &AggregatedExecutionError{}
				}
				// Deferred validation runs after all resolver phases, so report it
				// as an extra 1-based phase after the last resolver phase to satisfy
				// FailedResolver.Phase's minimum:"1" contract.
				deferredPhase := len(buildResult.Phases) + 1
				for _, rf := range summary.Results {
					aggregatedError.Add(rf.ResolverName, deferredPhase, &AggregatedValidationError{
						ResolverName: rf.ResolverName,
						Failures:     rf.Failures,
						Sensitive:    rf.Sensitive,
					})
				}
			default:
				derr := &AggregatedDeferredValidationError{
					Failures:   summary.Results,
					Suppressed: summary.Suppressed,
				}
				recordSpanError(span, derr, "deferred validation failed", deferredSummaryHasSensitive(summary))
				return ctx, derr
			}
		}
	}

	// In collect-errors mode, return aggregated error if there were any failures
	if e.collectErrors() && aggregatedError != nil && aggregatedError.HasErrors() {
		recordSpanError(span, aggregatedError, "resolver execution failed", aggregatedErrHasSensitive(aggregatedError, sensitiveResolvers))
		return ctx, aggregatedError
	}

	return ctx, nil
}

// collectErrors reports whether the executor should continue past resolver
// failures and aggregate every error rather than stopping at the first. This is
// enabled by both validate-all mode and non-fatal-validation mode.
func (e *Executor) collectErrors() bool {
	return e.validateAll || e.nonFatalValidation
}

// resolverFailureKind classifies why a resolver failed so the executor can
// decide whether dependent resolvers must be skipped.
type resolverFailureKind int

const (
	// failureFatal means the resolver produced no usable value (resolve,
	// transform, coercion, timeout, or size failure). Dependents cannot run.
	failureFatal resolverFailureKind = iota
	// failureValidation means the resolver produced a value but a validation
	// rule failed. Dependents can still read the value, so they are only skipped
	// when validation failures are treated as fatal.
	failureValidation
)

// classifyFailure maps a resolver execution error to a failure kind. Validation
// rule failures (which still emit the resolved value) are distinguished from
// resolve/transform failures (which do not).
func classifyFailure(err error) resolverFailureKind {
	if err == nil {
		return failureFatal
	}
	var aggVal *AggregatedValidationError
	if errors.As(err, &aggVal) {
		return failureValidation
	}
	var execErr *ExecutionError
	if errors.As(err, &execErr) && execErr.Phase == "validate" {
		return failureValidation
	}
	return failureFatal
}

// executePhase executes all resolvers in a phase concurrently with optional concurrency limit.
// In validate-all mode, it tracks failed resolvers and skips resolvers whose dependencies failed.
func (e *Executor) executePhase(ctx context.Context, phase *PhaseGroup, failedResolvers *sync.Map, depsMap map[string][]string, aggregatedError *AggregatedExecutionError) error {
	lgr := logger.FromContext(ctx)

	// Apply phase timeout
	phaseCtx, cancel := context.WithTimeout(ctx, e.phaseTimeout)
	defer cancel()

	warnings := &phaseWarningCollector{}
	phaseCtx = context.WithValue(phaseCtx, phaseWarningsKey{}, warnings)

	var wg sync.WaitGroup

	// Use struct to track both error and resolver name for aggregation
	type resolverResult struct {
		resolverName string
		err          error
		skipped      bool // skipped due to when condition
		depSkipped   bool // skipped due to failed dependency
	}
	resultChan := make(chan resolverResult, len(phase.Resolvers))

	// Create semaphore for concurrency control (if limit is set)
	var sem chan struct{}
	if e.maxConcurrency > 0 {
		sem = make(chan struct{}, e.maxConcurrency)
		lgr.V(1).Info("phase concurrency limit enabled",
			"phase", phase.Phase,
			"maxConcurrency", e.maxConcurrency)
	}

	for _, resolver := range phase.Resolvers {
		wg.Add(1)

		go func(r *Resolver) {
			defer wg.Done()

			// In collect-errors mode, check if any dependencies have failed.
			if e.collectErrors() && failedResolvers != nil {
				deps := depsMap[r.Name]
				for _, depName := range deps {
					v, failed := failedResolvers.Load(depName)
					if !failed {
						continue
					}
					// A dependency that only failed a validation rule still
					// produced a usable value; in non-fatal-validation mode its
					// dependents must still run and read that value.
					if kind, _ := v.(resolverFailureKind); kind == failureValidation && e.nonFatalValidation {
						continue
					}
					lgr.V(1).Info("skipping resolver due to failed dependency",
						"resolver", r.Name,
						"failedDependency", depName)
					e.notifyResolverSkipped(r.Name, SkipReasonDependencyFailed)
					// Mark this resolver as failed too (it produced no value).
					failedResolvers.Store(r.Name, failureFatal)
					resultChan <- resolverResult{resolverName: r.Name, depSkipped: true}
					return
				}
			}

			// Acquire semaphore slot (blocks if at limit)
			if sem != nil {
				select {
				case sem <- struct{}{}:
					defer func() { <-sem }() // Release on completion
				case <-phaseCtx.Done():
					if e.progressCallback != nil {
						e.progressCallback.OnResolverFailed(r.Name, fmt.Errorf("phase timeout before execution"))
					}
					err := fmt.Errorf("resolver %q: phase timeout before execution", r.Name)
					if failedResolvers != nil {
						failedResolvers.Store(r.Name, failureFatal)
					}
					resultChan <- resolverResult{resolverName: r.Name, err: err}
					return
				}
			}

			// Check for phase timeout before executing
			if phaseCtx.Err() != nil {
				if e.progressCallback != nil {
					e.progressCallback.OnResolverFailed(r.Name, fmt.Errorf("phase timeout"))
				}
				err := fmt.Errorf("resolver %q: phase timeout", r.Name)
				if failedResolvers != nil {
					failedResolvers.Store(r.Name, failureFatal)
				}
				resultChan <- resolverResult{resolverName: r.Name, err: err}
				return
			}

			resolverStart := time.Now()
			skipped, err := e.executeResolver(phaseCtx, r, phase.Phase, depsMap[r.Name])
			resolverElapsed := time.Since(resolverStart)
			switch {
			case err != nil:
				if e.progressCallback != nil {
					e.progressCallback.OnResolverFailed(r.Name, err)
				}
				if failedResolvers != nil {
					failedResolvers.Store(r.Name, classifyFailure(err))
				}
				resultChan <- resolverResult{resolverName: r.Name, err: fmt.Errorf("resolver %q failed: %w", r.Name, err)}
			case skipped:
				resultChan <- resolverResult{resolverName: r.Name, skipped: true}
			default:
				// Resolver completed successfully
				if e.progressCallback != nil {
					e.progressCallback.OnResolverComplete(r.Name, resolverElapsed)
				}
				resultChan <- resolverResult{resolverName: r.Name}
			}
		}(resolver)
	}

	// Wait for all resolvers in phase to complete
	wg.Wait()
	close(resultChan)

	for _, warnedName := range warnings.sortedUnique() {
		emitUnmarkedCredentialWarning(ctx, redact.FromContext(ctx), warnedName)
	}

	// Collect results
	var errs []error
	for result := range resultChan {
		switch {
		case result.err != nil:
			errs = append(errs, result.err)
			if aggregatedError != nil {
				aggregatedError.Add(result.resolverName, phase.Phase, result.err)
			}
		case result.depSkipped:
			if aggregatedError != nil {
				aggregatedError.AddSkipped(result.resolverName)
			}
		case !result.skipped:
			// Only count as success if not skipped for any reason
			if aggregatedError != nil {
				aggregatedError.IncrementSucceeded()
			}
		}
	}

	if len(errs) > 0 {
		if e.validateAll {
			// In validate-all mode, we've already recorded errors, just return non-nil to signal there were errors
			return errs[0]
		}
		// In normal mode, return first error
		return errs[0]
	}

	return nil
}

// executeResolver executes a single resolver through all phases and tracks execution metadata.
// Returns (skipped, error) where skipped is true if the resolver was skipped due to when condition.
func (e *Executor) executeResolver(ctx context.Context, r *Resolver, phaseNum int, deps []string) (bool, error) {
	lgr := logger.FromContext(ctx)

	// Add resolver-specific context fields for all logging
	resolverLgr := lgr.WithValues("resolver", r.Name, "phase", phaseNum)
	if r.Sensitive {
		resolverLgr = resolverLgr.WithValues("sensitive", true)
	}
	ctx = logger.WithLogger(ctx, &resolverLgr)

	// Create a child span for this individual resolver execution.
	ctx, span := telemetry.Tracer(telemetry.TracerResolver).Start(ctx, "resolver.executeResolver",
		trace.WithAttributes(
			attribute.String("resolver.name", r.Name),
			attribute.Int("resolver.phase", phaseNum),
			attribute.Bool("resolver.sensitive", r.Sensitive),
		),
	)
	defer span.End()

	resolverLgr.V(1).Info("executing resolver")

	// Get resolver context from context
	resolverCtx, _ := FromContext(ctx)

	// Initialize execution result
	result := &ExecutionResult{
		Phase:          phaseNum,
		StartTime:      time.Now(),
		Status:         ExecutionStatusSuccess,
		PhaseMetrics:   []PhaseMetrics{},
		FailedAttempts: []ProviderAttempt{},
	}
	providerCallCount := 0

	isPlaceholderCreds := spec.IsPlaceholderCredentialResolver(ctx)
	warnedUnmarkedCred := false
	recordUnmarkedWarning := func(tracker *redact.Tracker) {
		if warnedUnmarkedCred || isPlaceholderCreds {
			return
		}
		warnedUnmarkedCred = true
		resolverLgr.V(0).Info("resolver output contained or shaped credential material without sensitive: true and was redacted",
			"suggestion", "add 'sensitive: true' to spec.resolvers."+r.Name)
		if collector, _ := ctx.Value(phaseWarningsKey{}).(*phaseWarningCollector); collector != nil {
			collector.add(r.Name)
		} else {
			emitUnmarkedCredentialWarning(ctx, tracker, r.Name)
		}
	}

	credState := &resolverCredState{}
	rawSeedDeps := deps
	if rawSeedDeps == nil {
		rawSeedDeps = extractDependencies(r, nil)
	}
	if len(rawSeedDeps) > 0 {
		sensSet, _ := ctx.Value(sensitiveResolversKey{}).(map[string]bool)
		var depSensVals []any
		for _, depName := range rawSeedDeps {
			if depRes, ok := resolverCtx.GetResult(depName); ok && depRes != nil && depRes.Value != nil {
				if depRes.CredentialBacked || sensSet[depName] {
					depSensVals = append(depSensVals, depRes.Value)
				}
			}
		}
		if len(depSensVals) > 0 {
			credState.seedSensitiveDependencyValues(depSensVals)
		}
	}

	// Ensure result is stored even on early return
	defer func() {
		result.EndTime = time.Now()
		result.TotalDuration = result.EndTime.Sub(result.StartTime)
		result.ProviderCallCount = providerCallCount

		// Calculate value size
		if result.Value != nil {
			result.ValueSizeBytes = calculateValueSize(result.Value)
		}

		// Record effective dependencies computed during phase planning (or fall
		// back to static extraction when executeResolver is invoked without a
		// pre-computed dependency slice).
		rawDeps := deps
		if rawDeps == nil {
			rawDeps = extractDependencies(r, nil)
		}
		if len(rawDeps) > 0 {
			seen := make(map[string]struct{}, len(rawDeps))
			effectiveDeps := make([]string, 0, len(rawDeps))
			for _, dep := range rawDeps {
				if dep == "" {
					continue
				}
				if _, ok := seen[dep]; ok {
					continue
				}
				seen[dep] = struct{}{}
				effectiveDeps = append(effectiveDeps, dep)
			}
			sort.Strings(effectiveDeps)
			if len(effectiveDeps) > 0 {
				result.DependsOn = effectiveDeps
			}
		}
		result.DependencyCount = len(result.DependsOn)

		// Collect failed attempts from context
		runTracker := redact.FromContext(ctx)
		if existing, ok := resolverCtx.data.Load("__failed_attempts"); ok {
			if attempts, ok := existing.([]ProviderAttempt); ok {
				result.FailedAttempts = attempts
			}
			// Clean up temporary storage
			resolverCtx.data.Delete("__failed_attempts")
		}
		if !r.Sensitive && result.Value != nil {
			if scrubbedVal, scrubbed := scrubResolverUnmarkedValue(runTracker, result.Value, credState, false, recordUnmarkedWarning); scrubbed {
				result.Value = scrubbedVal
				result.CredentialBacked = true
			}
		}
		if result.Error != nil {
			if _, accumVals := credState.sensitiveOutputSnapshot(); len(accumVals) > 0 {
				result.Error = redact.DisplayError(result.Error, accumVals, runTracker)
			}
			result.Error = runTracker.RedactError(result.Error)
		}

		// Record execution metadata for every resolver, keeping skipped
		// resolvers absent from _ (the evaluation data map).
		if result.Status == ExecutionStatusSkipped {
			resolverCtx.SetSkippedResult(r.Name, result)
		} else {
			resolverCtx.SetResult(r.Name, result)
		}

		// Record metrics (always, including skipped)
		RecordResolverExecution(r.Name, result)

		// Log completion with status
		switch result.Status {
		case ExecutionStatusSuccess:
			resolverLgr.V(1).Info("resolver completed successfully",
				"duration", result.TotalDuration,
				"providerCalls", result.ProviderCallCount,
				"valueSizeBytes", result.ValueSizeBytes)
		case ExecutionStatusSkipped:
			resolverLgr.V(1).Info("resolver skipped")
		case ExecutionStatusFailed:
			// Redact error message if sensitive
			errorMsg := "error message redacted"
			if !r.Sensitive && result.Error != nil {
				errorMsg = result.Error.Error()
			}
			resolverLgr.V(1).Info("resolver failed",
				"duration", result.TotalDuration,
				"providerCalls", result.ProviderCallCount,
				"failedAttempts", len(result.FailedAttempts),
				"error", errorMsg)
			// Record failure on the span (never expose redacted messages to telemetry).
			if result.Error != nil {
				recordSpanError(span, result.Error, "resolver failed", r.Sensitive)
			}
		}
	}()

	// Apply resolver timeout
	timeout := e.timeout
	if r.Timeout != nil {
		timeout = *r.Timeout
	}

	resolverContext, cancelResolver := context.WithTimeout(ctx, timeout)
	defer cancelResolver()

	runTracker := redact.FromContext(resolverContext)
	resTracker := redact.NewChildTracker(runTracker)
	resolverContext = context.WithValue(redact.WithTracker(resolverContext, resTracker), resolverCredStateKey{}, credState)

	// Check if this resolver has a mocked value (injected via WithMockedResolvers).
	// If so, the value is already in the resolver context; skip execution entirely.
	// Note: we do NOT call OnResolverComplete here because the phase runner
	// (executePhase) already emits the completion callback after executeResolver returns.
	if resolverCtx.Has(r.Name) && e.isMocked(r.Name) {
		mockedValue, _ := resolverCtx.Get(r.Name)
		result.Value = mockedValue
		result.Status = ExecutionStatusSuccess
		resolverLgr.V(1).Info("resolver mocked — skipping execution")
		return false, nil
	}

	// Check if this resolver has a seeded result (injected via WithSeededResults).
	// It already ran in an earlier pass (e.g. the two-phase state pre-load), so we
	// reuse its value and skip execution to avoid invoking the provider twice.
	if seeded, ok := e.seededResult(r.Name); ok {
		result.Value = seeded.Value
		result.CredentialBacked = seeded.CredentialBacked
		result.Provider = seeded.Provider
		result.ProviderVersion = seeded.ProviderVersion
		result.ProviderSource = seeded.ProviderSource
		if result.Provider == "" && r.Resolve != nil && len(r.Resolve.With) > 0 {
			step := r.Resolve.With[0]
			if step.Provider != "" {
				result.Provider = step.Provider
			} else if step.Call != "" && e.calls != nil {
				if c, ok := e.calls[step.Call]; ok && c != nil {
					result.Provider = c.Provider
				}
			}
		}
		if result.Provider != "" && result.ProviderVersion == "" {
			if v, s, ok := provider.ResolveProviderInfo(e.registry, result.Provider); ok {
				result.ProviderVersion = v
				if result.ProviderSource == "" {
					result.ProviderSource = s
				}
			}
		}
		// Preserve the seeded status/error rather than assuming success. A
		// seeded ExecutionResult carries its own outcome, and forcing success
		// here would mask a failed pre-pass result and let the main run proceed
		// on incomplete or incorrect data.
		result.Status = seeded.Status
		result.Error = seeded.Error
		if seeded.Status == ExecutionStatusFailed {
			if result.Error == nil {
				result.Error = fmt.Errorf("seeded resolver %q has a failed result", r.Name)
			}
			resolverLgr.V(1).Info("resolver seeded with a failed result — propagating failure")
			return false, result.Error
		}
		if seeded.Status == ExecutionStatusSkipped {
			e.notifyResolverSkipped(r.Name, SkipReasonCondition)
			resolverLgr.V(1).Info("resolver seeded with a skipped result — keeping skipped")
			return true, nil
		}
		// A real pre-pass result always sets a status; default a missing one to
		// success so the value is still surfaced downstream.
		if result.Status == "" {
			result.Status = ExecutionStatusSuccess
		}
		resolverLgr.V(1).Info("resolver seeded — skipping execution", "status", result.Status)
		return false, nil
	}

	// Check when condition
	if r.When != nil {
		shouldExecute, err := e.evaluateCondition(resolverContext, r.When)
		if err != nil {
			result.Status = ExecutionStatusFailed
			result.Error = fmt.Errorf("failed to evaluate when condition: %w", err)
			return false, result.Error
		}
		if !shouldExecute {
			lgr.V(1).Info("skipping resolver due to when condition", "name", r.Name)
			result.Status = ExecutionStatusSkipped
			// Notify callback that resolver was skipped
			e.notifyResolverSkipped(r.Name, SkipReasonCondition)
			return true, nil
		}
	}

	// Execute resolve phase
	phaseStart := time.Now()
	// Propagate the resolver's declared scalar output type into the resolve
	// phase only, so the parameter provider can coerce a raw CLI string
	// directly to the intended type instead of guessing (avoids lossy
	// "2.0" -> float -> "2"). Only scalar types (string/int/float/bool) are
	// propagated -- composite/temporal/any types keep the provider's normal
	// auto inference. Scoping this to the resolve phase keeps it from governing
	// intermediate parameter reads inside a transform, whose values are not the
	// resolver's output contract.
	resolveContext := resolverContext
	if r.Type.IsScalar() {
		resolveContext = provider.WithDeclaredScalarType(resolverContext, string(r.Type))
	}
	value, providerCalls, err := e.executeResolvePhase(resolveContext, r.Resolve)
	providerCallCount += providerCalls
	if snap := credState.lastResolveProvider.Load(); snap != nil && snap.name != "" {
		populateResultProviderSnapshot(result, snap)
	}
	result.PhaseMetrics = append(result.PhaseMetrics, PhaseMetrics{
		Phase:    "resolve",
		Duration: time.Since(phaseStart),
		Started:  phaseStart,
		Ended:    time.Now(),
	})

	if err != nil {
		err = resTracker.RedactError(err)
		result.CredentialBacked = resTracker.HadCredential() || credState.hadCredential.Load()
		// Emit nil on failure (partial emission)
		result.Value = nil
		result.Status = ExecutionStatusFailed
		result.Error = &ExecutionError{
			ResolverName:  r.Name,
			Phase:         "resolve",
			Step:          0,
			Cause:         err,
			CustomMessage: resolveCustomErrorMessage(resolverContext, r, err),
		}
		return false, result.Error
	}

	// Execute transform phase
	// Skip if transform is disabled via executor option (also skips validate)
	coercionPhase := "resolve"
	if r.Transform != nil && !e.skipTransform {
		coercionPhase = "transform"
		phaseStart := time.Now()
		transformed, providerCalls, err := e.executeTransformPhase(resolverContext, r.Transform, value)
		providerCallCount += providerCalls
		result.PhaseMetrics = append(result.PhaseMetrics, PhaseMetrics{
			Phase:    "transform",
			Duration: time.Since(phaseStart),
			Started:  phaseStart,
			Ended:    time.Now(),
		})

		if err != nil {
			err = resTracker.RedactError(err)
			hadCred := resTracker.HadCredential() || credState.hadCredential.Load()
			// Emit pre-transform value (partial emission)
			if r.Sensitive {
				result.CredentialBacked = hadCred || runTracker.ContainsTracked(value)
				result.Value = value
			} else {
				result.Value, result.CredentialBacked = scrubResolverUnmarkedValue(runTracker, value, credState, credState.valueShaperUsedCred.Load(), recordUnmarkedWarning)
			}
			result.Status = ExecutionStatusFailed
			result.Error = &ExecutionError{
				ResolverName:  r.Name,
				Phase:         "transform",
				Step:          0,
				Cause:         err,
				CustomMessage: resolveCustomErrorMessage(resolverContext, r, err),
			}
			return false, result.Error
		}

		value = transformed
	}

	// Scrub credential material from non-sensitive resolver outputs immediately
	// after resolve/transform (before type coercion, validation, or size checks
	// can emit partial values or embed value in errors), while keeping
	// sensitive: true resolver values intact in memory for downstream steps and
	// registering derived values in the run-level tracker only when the resolver
	// actually resolved or derived from a credential. Non-sensitive resolvers
	// whose external I/O providers consumed credentials solely as inputs to fetch
	// non-secret data keep CredentialBacked false and emit no warning.
	hadCred := resTracker.HadCredential() || credState.hadCredential.Load()
	if r.Sensitive {
		result.CredentialBacked = hadCred || runTracker.ContainsTracked(value)
		if result.CredentialBacked {
			runTracker.TrackValue(value)
		}
	} else {
		value, result.CredentialBacked = scrubResolverUnmarkedValue(runTracker, value, credState, credState.valueShaperUsedCred.Load(), recordUnmarkedWarning)
	}

	// Type coercion on the final value (after resolve + optional transform)
	// The type field describes the resolver's output contract, so we enforce it
	// exactly once on whatever the final value is.
	if r.Type != "" && r.Type != TypeAny {
		coerced, err := CoerceType(value, r.Type)
		if err != nil {
			if !spec.IsPlaceholderCredentialResolver(resolverContext) || (!hadCred && !result.CredentialBacked) {
				result.Value = value
				result.Status = ExecutionStatusFailed
				result.Error = &TypeCoercionError{
					ResolverName:  r.Name,
					Phase:         coercionPhase,
					SourceType:    fmt.Sprintf("%T", value),
					TargetType:    r.Type,
					Cause:         err,
					CustomMessage: resolveCustomErrorMessage(resolverContext, r, err),
				}
				return false, result.Error
			}
		} else {
			value = coerced
		}
	}

	// Execute validate phase (runs all validations and aggregates failures)
	// Skip if validation is disabled via executor option, or if transform is skipped (implies skip validation)
	if r.Validate != nil && !e.skipValidation && !e.skipTransform {
		phaseStart := time.Now()
		providerCalls, validationErr := e.executeValidatePhase(resolverContext, r.Name, r.Sensitive, r.Validate, value)
		providerCallCount += providerCalls
		result.PhaseMetrics = append(result.PhaseMetrics, PhaseMetrics{
			Phase:    "validate",
			Duration: time.Since(phaseStart),
			Started:  phaseStart,
			Ended:    time.Now(),
		})

		if validationErr != nil {
			// Emit transformed value even on validation failure (partial emission)
			result.Value = value
			result.Status = ExecutionStatusFailed
			// Inject custom message from messages.error if configured
			var aggErr *AggregatedValidationError
			if errors.As(validationErr, &aggErr) {
				aggErr.CustomMessage = resolveCustomErrorMessage(resolverContext, r, validationErr)
			}
			result.Error = validationErr
			return false, result.Error
		}
	}

	// Check value size limits before storing final value
	if valueSize := calculateValueSize(value); valueSize > 0 {
		if e.maxValueSize > 0 && valueSize > e.maxValueSize {
			result.Value = value
			result.Status = ExecutionStatusFailed
			result.Error = &ValueSizeError{
				ResolverName: r.Name,
				ActualSize:   valueSize,
				MaxSize:      e.maxValueSize,
			}
			return false, result.Error
		}
		if e.warnValueSize > 0 && valueSize > e.warnValueSize {
			lgr.V(0).Info("resolver value exceeds recommended size",
				"resolver", r.Name,
				"size", valueSize,
				"limit", e.warnValueSize)
		}
	}

	// Re-apply redaction/tracking after coercion in case CoerceType converted a
	// composite/typed value into a string.
	hadCred = resTracker.HadCredential() || credState.hadCredential.Load()
	if r.Sensitive {
		result.CredentialBacked = result.CredentialBacked || hadCred || runTracker.ContainsTracked(value)
		if result.CredentialBacked {
			runTracker.TrackValue(value)
		}
	} else if scrubbedVal, scrubbed := scrubResolverUnmarkedValue(runTracker, value, credState, false, recordUnmarkedWarning); scrubbed {
		value = scrubbedVal
		result.CredentialBacked = true
	}

	// Emit final value
	result.Value = value
	lgr.V(1).Info("resolver completed",
		"name", r.Name,
		"duration", result.TotalDuration,
		"providerCalls", result.ProviderCallCount)

	return false, nil
}

// isMocked returns true if the resolver name is in the mocked resolvers set.
func (e *Executor) isMocked(name string) bool {
	if e.mockedResolvers == nil {
		return false
	}
	_, ok := e.mockedResolvers[name]
	return ok
}

// seededResult returns the seeded result for a resolver name, if one was
// injected via WithSeededResults. A nil seed entry is treated as absent.
func (e *Executor) seededResult(name string) (*ExecutionResult, bool) {
	if e.seededResults == nil {
		return nil, false
	}
	seeded, ok := e.seededResults[name]
	if !ok || seeded == nil {
		return nil, false
	}
	return seeded, true
}

func (e *Executor) evaluateCondition(ctx context.Context, cond *Condition) (bool, error) {
	if cond == nil || cond.Expr == nil {
		return true, nil
	}

	// Get resolver context from context
	resolverCtx, _ := FromContext(ctx)

	// Get resolver data for CEL evaluation
	data := resolverCtx.ToMap()

	// Promote __plan and __cwd to top-level CEL variables so when conditions can
	// use __plan["resolverName"].phase and __cwd directly without mutating __cwd in data.
	additionalVars := map[string]any{}
	if plan, ok := data[celexp.VarPlan]; ok {
		additionalVars[celexp.VarPlan] = plan
		delete(data, celexp.VarPlan)
	}
	if cwd, ok := data[celexp.VarCwd]; ok {
		additionalVars[celexp.VarCwd] = cwd
	}
	additionalVars[celexp.VarRequest] = provider.ResolveRequestMetadata(ctx, data)
	delete(data, celexp.VarRequest)

	// Evaluate the CEL expression
	result, err := celexp.EvaluateExpression(ctx, string(*cond.Expr), data, additionalVars)
	if err != nil {
		return false, fmt.Errorf("condition evaluation failed: %w", err)
	}

	// Check if result is boolean
	boolResult, ok := result.(bool)
	if !ok {
		return false, fmt.Errorf("condition must evaluate to boolean, got %T", result)
	}

	return boolResult, nil
}

// evaluateConditionWithSelf evaluates a condition expression with __self set to the provided value
// This is used for until: conditions where __self should be the current resolved value
func (e *Executor) evaluateConditionWithSelf(ctx context.Context, cond *Condition, self any) (bool, error) {
	if cond == nil || cond.Expr == nil {
		return true, nil
	}

	// Get resolver context from context
	resolverCtx, _ := FromContext(ctx)

	// Get resolver data for CEL evaluation
	data := resolverCtx.ToMap()

	// Pass __self as an additional variable so it's available as a top-level CEL variable.
	// Also promote __plan and __cwd so conditions can reference topology data and invoking CWD.
	additionalVars := map[string]any{
		celexp.VarSelf: self,
	}
	if plan, ok := data[celexp.VarPlan]; ok {
		additionalVars[celexp.VarPlan] = plan
		delete(data, celexp.VarPlan)
	}
	if cwd, ok := data[celexp.VarCwd]; ok {
		additionalVars[celexp.VarCwd] = cwd
	}
	additionalVars[celexp.VarRequest] = provider.ResolveRequestMetadata(ctx, data)
	delete(data, celexp.VarRequest)

	// Evaluate the CEL expression
	result, err := celexp.EvaluateExpression(ctx, string(*cond.Expr), data, additionalVars)
	if err != nil {
		return false, fmt.Errorf("condition evaluation failed: %w", err)
	}

	// Check if result is boolean
	boolResult, ok := result.(bool)
	if !ok {
		return false, fmt.Errorf("condition must evaluate to boolean, got %T", result)
	}

	return boolResult, nil
}

// evaluateContinueCondition evaluates a continueOnError condition with the
// failing error bound as the top-level __error variable (matching how __self and
// __plan are exposed to other condition evaluators). It returns true when the
// condition is truthy, meaning execution should continue (the error is recovered).
func (e *Executor) evaluateContinueCondition(ctx context.Context, cond *Condition, srcErr error) (bool, error) {
	if cond == nil || cond.Expr == nil {
		return false, nil
	}

	resolverCtx, _ := FromContext(ctx)
	data := resolverCtx.ToMap()

	additionalVars := map[string]any{
		celexp.VarError: srcErr.Error(),
	}
	if plan, ok := data[celexp.VarPlan]; ok {
		additionalVars[celexp.VarPlan] = plan
		delete(data, celexp.VarPlan)
	}
	if cwd, ok := data[celexp.VarCwd]; ok {
		additionalVars[celexp.VarCwd] = cwd
	}
	additionalVars[celexp.VarRequest] = provider.ResolveRequestMetadata(ctx, data)
	delete(data, celexp.VarRequest)

	result, err := celexp.EvaluateExpression(ctx, string(*cond.Expr), data, additionalVars)
	if err != nil {
		return false, fmt.Errorf("continueOnError condition evaluation failed: %w", err)
	}

	boolResult, ok := result.(bool)
	if !ok {
		return false, fmt.Errorf("continueOnError condition must evaluate to boolean, got %T", result)
	}
	return boolResult, nil
}

// effectiveShouldFail decides whether a failing source/transform step should fail
// the resolver.
//   - When continueOnError is set it wins: the step is recovered (continue) when
//     the condition is truthy, otherwise the resolver fails.
//   - Otherwise baseFail decides. baseFail is derived from the deprecated onError
//     enum or the phase default.
//
// A condition evaluation error always fails the resolver.
func (e *Executor) effectiveShouldFail(ctx context.Context, continueOnError *Condition, srcErr error, baseFail bool) (bool, error) {
	// A nil condition, or a non-nil condition with no expression (e.g. from
	// `continueOnError: null`), is treated as unset: fall back to baseFail
	// instead of forcing a hard failure.
	if continueOnError == nil || continueOnError.Expr == nil {
		return baseFail, nil
	}
	cont, err := e.evaluateContinueCondition(ctx, continueOnError, srcErr)
	if err != nil {
		return true, err
	}
	return !cont, nil
}

// executeResolvePhase executes the resolve phase with provider fallback chain
func (e *Executor) executeResolvePhase(ctx context.Context, phase *ResolvePhase) (any, int, error) {
	if phase == nil {
		return nil, 0, fmt.Errorf("resolve phase is required")
	}

	lgr := logger.FromContext(ctx)
	providerCallCount := 0

	// Get resolver context to track failed attempts
	resolverCtx, _ := FromContext(ctx)

	// Check phase-level when condition
	if phase.When != nil {
		shouldExecute, err := e.evaluateCondition(ctx, phase.When)
		if err != nil {
			return nil, providerCallCount, fmt.Errorf("failed to evaluate resolve phase when condition: %w", err)
		}
		if !shouldExecute {
			lgr.V(1).Info("skipping resolve phase due to when condition")
			return nil, providerCallCount, fmt.Errorf("resolve phase skipped by when condition")
		}
	}

	// Try sources in order until one succeeds or we reach the end
	var lastErr error
	for i := range phase.With {
		source := phase.With[i]
		attemptStart := time.Now()

		// Check source-level when condition
		if source.When != nil {
			shouldExecute, err := e.evaluateCondition(ctx, source.When)
			if err != nil {
				lgr.V(1).Info("failed to evaluate source when condition",
					"source", i+1,
					logKeyProvider, source.Provider,
					"error", err)
				if source.OnError == ErrorBehaviorFail {
					return nil, providerCallCount, fmt.Errorf("source %d: when condition evaluation failed: %w", i+1, err)
				}
				// Default: continue to next source (resolve phase is a fallback chain)
				lastErr = err
				continue
			}
			if !shouldExecute {
				lgr.V(1).Info("skipping source due to when condition",
					"source", i+1,
					logKeyProvider, source.Provider)
				continue
			}
		}

		// Handle forEach iteration on resolve sources
		if source.ForEach != nil {
			e.recordResolveStepProvider(ctx, source.CallRef, source.Provider)
			stepTracker := redact.NewChildTracker(redact.FromContext(ctx))
			stepCtx := redact.WithTracker(ctx, stepTracker)
			result, calls, err := e.executeForEachSource(stepCtx, &phase.With[i], i)
			e.recordStepCredentialUsage(ctx, stepTracker, source.CallRef, source.Provider, source.Inputs, source.ForEach, err == nil)
			providerCallCount += calls
			if err != nil {
				shouldFail, decideErr := e.effectiveShouldFail(ctx, source.ContinueOnError, err, source.OnError == ErrorBehaviorFail)
				scrubbedErr := scrubResolverError(ctx, err)
				lgr.V(1).Info("forEach source failed",
					"source", i+1,
					logKeyProvider, source.Provider,
					"error", scrubbedErr)
				if decideErr != nil {
					return nil, providerCallCount, fmt.Errorf("source %d (%s) forEach: %w", i+1, source.Provider, scrubResolverError(ctx, decideErr))
				}
				if shouldFail {
					return nil, providerCallCount, fmt.Errorf("source %d (%s) forEach failed: %w", i+1, source.Provider, scrubbedErr)
				}
				lastErr = scrubbedErr
				continue
			}
			return result, providerCallCount, nil
		}

		// Execute provider in resolve (from) mode. When the source invokes a
		// call definition, dispatch through the call expansion path.
		e.recordResolveStepProvider(ctx, source.CallRef, source.Provider)
		stepTracker := redact.NewChildTracker(redact.FromContext(ctx))
		stepCtx := redact.WithTracker(ctx, stepTracker)
		value, err := e.runStepProvider(provider.WithExecutionMode(stepCtx, provider.CapabilityFrom), source.CallRef, source.Provider, source.Inputs, nil)
		e.recordStepCredentialUsage(ctx, stepTracker, source.CallRef, source.Provider, source.Inputs, nil, err == nil)
		providerCallCount++
		attemptDuration := time.Since(attemptStart)

		if err != nil {
			// Evaluate continueOnError against the unredacted step error first so
			// expressions checking dependency values can recover; logs, telemetry,
			// and attempt records always receive the scrubbed error.
			shouldFail, decideErr := e.effectiveShouldFail(ctx, source.ContinueOnError, err, source.OnError == ErrorBehaviorFail)
			scrubbedErr := scrubResolverError(ctx, err)
			lgr.V(1).Info("provider failed",
				"source", i+1,
				logKeyProvider, source.Provider,
				"error", scrubbedErr,
				"onError", source.OnError,
				"duration", attemptDuration)

			// Track failed attempt
			e.trackFailedAttempt(resolverCtx, source.Provider, "resolve", scrubbedErr, attemptDuration, string(source.OnError), i)

			lastErr = scrubbedErr

			if decideErr != nil {
				return nil, providerCallCount, fmt.Errorf("source %d (%s): %w", i+1, source.Provider, scrubResolverError(ctx, decideErr))
			}
			if shouldFail {
				return nil, providerCallCount, fmt.Errorf("source %d (%s) failed: %w", i+1, source.Provider, scrubbedErr)
			}

			continue // Try next source
		}

		// Success - check until condition with __self set to current value
		if phase.Until != nil {
			stop, err := e.evaluateConditionWithSelf(ctx, phase.Until, value)
			if err != nil {
				return nil, providerCallCount, fmt.Errorf("until condition evaluation failed: %w", err)
			}
			if stop {
				lgr.V(1).Info("stopping resolve chain due to until condition", "source", i+1)
				return value, providerCallCount, nil
			}
		}

		// Default: return first successful value
		return value, providerCallCount, nil
	}

	// All sources failed
	if lastErr != nil {
		return nil, providerCallCount, fmt.Errorf("all sources failed, last error: %w", lastErr)
	}

	return nil, providerCallCount, fmt.Errorf("no sources produced a value")
}

// executeTransformPhase executes the transform phase as a chain of transformations
func (e *Executor) executeTransformPhase(ctx context.Context, phase *TransformPhase, value any) (any, int, error) {
	if phase == nil {
		return value, 0, nil
	}

	lgr := logger.FromContext(ctx)
	providerCallCount := 0

	// Get resolver context from context
	resolverCtx, _ := FromContext(ctx)

	// Check phase-level when condition
	if phase.When != nil {
		shouldExecute, err := e.evaluateCondition(ctx, phase.When)
		if err != nil {
			return value, providerCallCount, fmt.Errorf("failed to evaluate transform phase when condition: %w", err)
		}
		if !shouldExecute {
			lgr.V(1).Info("skipping transform phase due to when condition")
			return value, providerCallCount, nil
		}
	}

	// Apply transformations in sequence
	currentValue := value
	for i := range phase.With {
		transform := phase.With[i]
		attemptStart := time.Now()

		// Handle forEach iteration
		if transform.ForEach != nil {
			stepTracker := redact.NewChildTracker(redact.FromContext(ctx))
			stepCtx := redact.WithTracker(ctx, stepTracker)
			transformed, calls, err := e.executeForEachTransform(stepCtx, &phase.With[i], currentValue, i)
			e.recordStepCredentialUsage(ctx, stepTracker, transform.CallRef, transform.Provider, transform.Inputs, transform.ForEach, err == nil)
			providerCallCount += calls
			if err != nil {
				shouldFail, decideErr := e.effectiveShouldFail(ctx, transform.ContinueOnError, err, transform.OnError != ErrorBehaviorContinue)
				scrubbedErr := scrubResolverError(ctx, err)
				if decideErr != nil {
					return currentValue, providerCallCount, fmt.Errorf("step %d (%s) forEach: %w", i+1, transform.Provider, scrubResolverError(ctx, decideErr))
				}
				if !shouldFail {
					lgr.V(1).Info("forEach transform failed, continuing",
						logKeyStep, i+1,
						logKeyProvider, transform.Provider,
						"error", scrubbedErr)
					continue
				}
				return currentValue, providerCallCount, scrubbedErr
			}
			currentValue = transformed
			continue
		}

		// Check transform-level when condition (with __self set to current value)
		if transform.When != nil {
			shouldExecute, err := e.evaluateConditionWithSelf(ctx, transform.When, currentValue)
			if err != nil {
				lgr.V(1).Info("failed to evaluate transform when condition",
					logKeyStep, i+1,
					logKeyProvider, transform.Provider,
					"error", err)
				if transform.OnError == ErrorBehaviorContinue {
					continue
				}
				return currentValue, providerCallCount, fmt.Errorf("step %d: when condition evaluation failed: %w", i+1, err)
			}
			if !shouldExecute {
				lgr.V(1).Info("skipping transform step due to when condition",
					logKeyStep, i+1,
					logKeyProvider, transform.Provider)
				continue
			}
		}

		// Execute provider with __self set to current value (transform mode).
		// When the step invokes a call definition, dispatch through the call
		// expansion path.
		stepTracker := redact.NewChildTracker(redact.FromContext(ctx))
		stepCtx := redact.WithTracker(ctx, stepTracker)
		transformed, err := e.runStepProvider(provider.WithExecutionMode(stepCtx, provider.CapabilityTransform), transform.CallRef, transform.Provider, transform.Inputs, currentValue)
		e.recordStepCredentialUsage(ctx, stepTracker, transform.CallRef, transform.Provider, transform.Inputs, nil, err == nil)
		providerCallCount++
		attemptDuration := time.Since(attemptStart)

		if err != nil {
			shouldFail, decideErr := e.effectiveShouldFail(ctx, transform.ContinueOnError, err, transform.OnError != ErrorBehaviorContinue)
			scrubbedErr := scrubResolverError(ctx, err)
			lgr.V(1).Info("transform provider failed",
				logKeyStep, i+1,
				logKeyProvider, transform.Provider,
				"error", scrubbedErr,
				"onError", transform.OnError,
				"duration", attemptDuration)

			// Track failed attempt
			e.trackFailedAttempt(resolverCtx, transform.Provider, "transform", scrubbedErr, attemptDuration, string(transform.OnError), i)

			if decideErr != nil {
				return currentValue, providerCallCount, fmt.Errorf("step %d (%s): %w", i+1, transform.Provider, scrubResolverError(ctx, decideErr))
			}
			if !shouldFail {
				continue // Skip this transform, keep current value
			}

			return currentValue, providerCallCount, fmt.Errorf("step %d (%s) failed: %w", i+1, transform.Provider, scrubbedErr)
		}

		// Update current value for next transform
		currentValue = transformed
	}

	return currentValue, providerCallCount, nil
}

// executeForEachTransform executes a transform step with forEach iteration.
// It iterates over the input array, executing the provider for each element in parallel,
// and collects results preserving order.
func (e *Executor) executeForEachTransform(ctx context.Context, transform *ProviderTransform, currentValue any, stepIndex int) (any, int, error) {
	if err := transform.ForEach.ValidateAliases(); err != nil {
		return currentValue, 0, fmt.Errorf("step %d: %w", stepIndex+1, err)
	}
	lgr := logger.FromContext(ctx)
	resolverCtx, _ := FromContext(ctx)
	resolverData := resolverCtx.ToMap()

	// Determine the array to iterate over
	var inputArray []any
	if transform.ForEach.In != nil {
		// Use explicit 'in' source
		resolved, err := transform.ForEach.In.Resolve(ctx, resolverData, currentValue)
		if err != nil {
			return currentValue, 0, fmt.Errorf("step %d: failed to resolve forEach.in: %w", stepIndex+1, err)
		}
		arr, ok := toSlice(resolved)
		if !ok {
			return currentValue, 0, &ForEachTypeError{
				Step:       stepIndex,
				ActualType: fmt.Sprintf("%T", resolved),
			}
		}
		inputArray = arr
	} else {
		// Default to __self (currentValue)
		arr, ok := toSlice(currentValue)
		if !ok {
			return currentValue, 0, &ForEachTypeError{
				Step:       stepIndex,
				ActualType: fmt.Sprintf("%T", currentValue),
			}
		}
		inputArray = arr
	}

	// Handle empty array - return empty array
	if len(inputArray) == 0 {
		lgr.V(1).Info("forEach: empty input array, returning []",
			logKeyStep, stepIndex+1,
			logKeyProvider, transform.Provider)
		return []any{}, 0, nil
	}

	lgr.V(1).Info("executing forEach transform",
		logKeyStep, stepIndex+1,
		logKeyProvider, transform.Provider,
		"itemCount", len(inputArray),
		"concurrency", transform.ForEach.Concurrency)

	// Create result slice and error tracking
	results := make([]any, len(inputArray))
	errors := make([]error, len(inputArray))
	providerCallCount := 0
	var providerCallCountMu sync.Mutex

	// Create semaphore for concurrency control
	var sem chan struct{}
	if transform.ForEach.Concurrency > 0 {
		sem = make(chan struct{}, transform.ForEach.Concurrency)
	}

	var wg sync.WaitGroup
	for idx, item := range inputArray {
		wg.Add(1)
		go func(i int, itm any) {
			defer wg.Done()

			// Acquire semaphore if concurrency limited
			if sem != nil {
				sem <- struct{}{}
				defer func() { <-sem }()
			}

			// Build iteration context
			iterCtx := &IterationContext{
				Item:       itm,
				Index:      i,
				ItemAlias:  transform.ForEach.Item,
				IndexAlias: transform.ForEach.Index,
			}

			// Check when condition with iteration variables
			if transform.When != nil {
				shouldExecute, err := e.evaluateConditionWithIterationContext(ctx, transform.When, currentValue, iterCtx)
				if err != nil {
					errors[i] = fmt.Errorf("when condition evaluation failed: %w", err)
					return
				}
				if !shouldExecute {
					lgr.V(2).Info("skipping forEach iteration due to when condition",
						logKeyStep, stepIndex+1,
						"index", i)
					// Mark as skipped with nil result
					results[i] = nil
					return
				}
			}

			// Execute provider (or expanded call) with iteration context (transform mode)
			result, err := e.runStepProviderIter(provider.WithExecutionMode(ctx, provider.CapabilityTransform), transform.CallRef, transform.Provider, transform.Inputs, currentValue, iterCtx)
			providerCallCountMu.Lock()
			providerCallCount++
			providerCallCountMu.Unlock()

			if err != nil {
				errors[i] = err
				lgr.V(1).Info("forEach iteration failed",
					logKeyStep, stepIndex+1,
					"index", i,
					"error", scrubResolverError(ctx, err))
			} else {
				results[i] = result
			}
		}(idx, item)
	}

	wg.Wait()

	// Check for errors and build output
	var hasErrors bool
	for _, err := range errors {
		if err != nil {
			hasErrors = true
			break
		}
	}

	if hasErrors {
		if transform.OnError == ErrorBehaviorContinue {
			// Build result array with error metadata for failed items
			outputResults := make([]any, len(inputArray))
			for i := range inputArray {
				if errors[i] != nil {
					outputResults[i] = ForEachIterationResult{
						Index: i,
						Error: errors[i].Error(),
						Item:  inputArray[i],
					}
				} else {
					outputResults[i] = ForEachIterationResult{
						Index: i,
						Data:  results[i],
						Item:  inputArray[i],
					}
				}
			}
			return outputResults, providerCallCount, nil
		}
		// Return first error
		for i, err := range errors {
			if err != nil {
				return currentValue, providerCallCount, fmt.Errorf("step %d forEach iteration %d failed: %w", stepIndex+1, i, err)
			}
		}
	}

	// All succeeded - filter out nil entries for skipped items unless keepSkipped is set
	if transform.When != nil && !transform.ForEach.KeepSkipped {
		filtered := results[:0]
		for _, r := range results {
			if r != nil {
				filtered = append(filtered, r)
			}
		}
		return filtered, providerCallCount, nil
	}
	return results, providerCallCount, nil
}

// executeForEachSource executes a resolve source with forEach iteration.
// Unlike transform forEach, resolve forEach has no __self and requires forEach.in.
func (e *Executor) executeForEachSource(ctx context.Context, source *ProviderSource, sourceIndex int) (any, int, error) {
	if err := source.ForEach.ValidateAliases(); err != nil {
		return nil, 0, fmt.Errorf("source %d: %w", sourceIndex+1, err)
	}
	lgr := logger.FromContext(ctx)
	resolverCtx, _ := FromContext(ctx)
	resolverData := resolverCtx.ToMap()

	// forEach.in is required for resolve sources (no __self to default to)
	if source.ForEach.In == nil {
		return nil, 0, fmt.Errorf("source %d: forEach.in is required on resolve steps (no __self available)", sourceIndex+1)
	}

	// Resolve the input array
	resolved, err := source.ForEach.In.Resolve(ctx, resolverData, nil)
	if err != nil {
		return nil, 0, fmt.Errorf("source %d: failed to resolve forEach.in: %w", sourceIndex+1, err)
	}
	inputArray, ok := toSlice(resolved)
	if !ok {
		return nil, 0, &ForEachTypeError{
			Step:       sourceIndex,
			ActualType: fmt.Sprintf("%T", resolved),
		}
	}

	// Handle empty array
	if len(inputArray) == 0 {
		lgr.V(1).Info("forEach: empty input array, returning []",
			"source", sourceIndex+1,
			logKeyProvider, source.Provider)
		return []any{}, 0, nil
	}

	lgr.V(1).Info("executing forEach resolve source",
		"source", sourceIndex+1,
		logKeyProvider, source.Provider,
		"itemCount", len(inputArray),
		"concurrency", source.ForEach.Concurrency)

	// Create result slice and error tracking
	results := make([]any, len(inputArray))
	errors := make([]error, len(inputArray))
	providerCallCount := 0
	var providerCallCountMu sync.Mutex

	// Create semaphore for concurrency control
	var sem chan struct{}
	if source.ForEach.Concurrency > 0 {
		sem = make(chan struct{}, source.ForEach.Concurrency)
	}

	var wg sync.WaitGroup
	for idx, item := range inputArray {
		wg.Add(1)
		go func(i int, itm any) {
			defer wg.Done()

			// Acquire semaphore if concurrency limited
			if sem != nil {
				sem <- struct{}{}
				defer func() { <-sem }()
			}

			// Build iteration context
			iterCtx := &IterationContext{
				Item:       itm,
				Index:      i,
				ItemAlias:  source.ForEach.Item,
				IndexAlias: source.ForEach.Index,
			}

			// Check when condition with iteration variables (no __self in resolve phase)
			if source.When != nil {
				shouldExecute, err := e.evaluateConditionWithIterationContext(ctx, source.When, nil, iterCtx)
				if err != nil {
					errors[i] = fmt.Errorf("when condition evaluation failed: %w", err)
					return
				}
				if !shouldExecute {
					lgr.V(2).Info("skipping forEach iteration due to when condition",
						"source", sourceIndex+1,
						"index", i)
					results[i] = nil
					return
				}
			}

			// Execute provider (or expanded call) with iteration context (resolve/from mode)
			result, err := e.runStepProviderIter(provider.WithExecutionMode(ctx, provider.CapabilityFrom), source.CallRef, source.Provider, source.Inputs, nil, iterCtx)
			providerCallCountMu.Lock()
			providerCallCount++
			providerCallCountMu.Unlock()

			if err != nil {
				errors[i] = err
				lgr.V(1).Info("forEach iteration failed",
					"source", sourceIndex+1,
					"index", i,
					"error", scrubResolverError(ctx, err))
			} else {
				results[i] = result
			}
		}(idx, item)
	}

	wg.Wait()

	// Check for errors
	var hasErrors bool
	for _, err := range errors {
		if err != nil {
			hasErrors = true
			break
		}
	}

	if hasErrors {
		if source.OnError == ErrorBehaviorContinue {
			outputResults := make([]any, len(inputArray))
			for i := range inputArray {
				if errors[i] != nil {
					outputResults[i] = ForEachIterationResult{
						Index: i,
						Error: errors[i].Error(),
						Item:  inputArray[i],
					}
				} else {
					outputResults[i] = ForEachIterationResult{
						Index: i,
						Data:  results[i],
						Item:  inputArray[i],
					}
				}
			}
			return outputResults, providerCallCount, nil
		}
		// Return first error
		for i, err := range errors {
			if err != nil {
				return nil, providerCallCount, fmt.Errorf("source %d forEach iteration %d failed: %w", sourceIndex+1, i, err)
			}
		}
	}

	// All succeeded - filter out nil entries for skipped items unless keepSkipped is set
	if source.When != nil && !source.ForEach.KeepSkipped {
		filtered := results[:0]
		for _, r := range results {
			if r != nil {
				filtered = append(filtered, r)
			}
		}
		return filtered, providerCallCount, nil
	}
	return results, providerCallCount, nil
}

// evaluateConditionWithIterationContext evaluates a condition with forEach iteration variables
func (e *Executor) evaluateConditionWithIterationContext(ctx context.Context, cond *Condition, self any, iterCtx *IterationContext) (bool, error) {
	if cond == nil || cond.Expr == nil {
		return true, nil
	}

	resolverCtx, _ := FromContext(ctx)
	data := resolverCtx.ToMap()

	// Build additional variables for iteration context
	// All iteration variables go in additionalVars
	additionalVars := make(map[string]any, 7)
	additionalVars[celexp.VarSelf] = self
	additionalVars[celexp.VarItem] = iterCtx.Item
	additionalVars[celexp.VarIndex] = iterCtx.Index
	if iterCtx.ItemAlias != "" {
		if spec.IsReservedForEachAlias(iterCtx.ItemAlias) {
			return false, fmt.Errorf("forEach.item alias %q is reserved", iterCtx.ItemAlias)
		}
		additionalVars[iterCtx.ItemAlias] = iterCtx.Item
	}
	if iterCtx.IndexAlias != "" {
		if spec.IsReservedForEachAlias(iterCtx.IndexAlias) {
			return false, fmt.Errorf("forEach.index alias %q is reserved", iterCtx.IndexAlias)
		}
		additionalVars[iterCtx.IndexAlias] = iterCtx.Index
	}
	if plan, ok := data[celexp.VarPlan]; ok {
		additionalVars[celexp.VarPlan] = plan
		delete(data, celexp.VarPlan)
	}
	if cwd, ok := data[celexp.VarCwd]; ok {
		additionalVars[celexp.VarCwd] = cwd
	}
	additionalVars[celexp.VarRequest] = provider.ResolveRequestMetadata(ctx, data)
	delete(data, celexp.VarRequest)

	result, err := celexp.EvaluateExpression(ctx, string(*cond.Expr), data, additionalVars)
	if err != nil {
		return false, fmt.Errorf("condition evaluation failed: %w", err)
	}

	boolResult, ok := result.(bool)
	if !ok {
		return false, fmt.Errorf("condition must evaluate to boolean, got %T", result)
	}

	return boolResult, nil
}

// executeProviderWithIterationContext executes a provider with forEach iteration context
func (e *Executor) executeProviderWithIterationContext(ctx context.Context, providerName string, inputRefs map[string]*ValueRef, self any, iterCtx *IterationContext) (any, error) {
	resolverCtx, _ := FromContext(ctx)

	prov, snap, err := e.resolveStepProvider(ctx, providerName)
	if err != nil {
		return nil, err
	}
	provVer := snap.version

	// Resolve all inputs with iteration context
	inputs := make(map[string]any)
	resolverData := resolverCtx.ToMap()

	for key, valueRef := range inputRefs {
		resolved, err := valueRef.ResolveWithIterationContext(ctx, resolverData, self, iterCtx)
		if err != nil {
			return nil, fmt.Errorf("failed to resolve input %q: %w", key, err)
		}
		inputs[key] = resolved
	}

	// Add context variables for provider access
	resolverData["__self"] = self
	resolverData["__item"] = iterCtx.Item
	resolverData["__index"] = iterCtx.Index
	if iterCtx.ItemAlias != "" && !spec.IsReservedForEachAlias(iterCtx.ItemAlias) {
		resolverData[iterCtx.ItemAlias] = iterCtx.Item
	}
	if iterCtx.IndexAlias != "" && !spec.IsReservedForEachAlias(iterCtx.IndexAlias) {
		resolverData[iterCtx.IndexAlias] = iterCtx.Index
	}

	ctxWithResolvers := provider.WithResolverContext(ctx, resolverData)

	// Check for write operations in resolver context
	if err := provider.ValidateWriteOperation(ctxWithResolvers, prov, inputs); err != nil {
		return nil, err
	}

	// Also pass the iteration context separately so providers can access aliases
	provIterCtx := &provider.IterationContext{
		Item:       iterCtx.Item,
		Index:      iterCtx.Index,
		ItemAlias:  iterCtx.ItemAlias,
		IndexAlias: iterCtx.IndexAlias,
	}
	ctxWithResolvers = provider.WithIterationContext(ctxWithResolvers, provIterCtx)
	if provVer != "" {
		ctxWithResolvers = provider.WithResolvedVersion(ctxWithResolvers, provVer)
	}

	output, err := invokeResolverProvider(ctxWithResolvers, prov, inputs)
	if err != nil {
		return nil, err
	}

	return output.Data, nil
}

// toSlice converts a value to []any if it's a slice or array type
func toSlice(v any) ([]any, bool) {
	if v == nil {
		return nil, false
	}

	// Handle []any directly
	if arr, ok := v.([]any); ok {
		return arr, true
	}

	// Handle []interface{} (sometimes returned by JSON unmarshal)
	if arr, ok := v.([]interface{}); ok {
		result := make([]any, len(arr))
		copy(result, arr)
		return result, true
	}

	// Use reflection for other slice types
	val := reflect.ValueOf(v)
	if val.Kind() != reflect.Slice && val.Kind() != reflect.Array {
		return nil, false
	}

	result := make([]any, val.Len())
	for i := 0; i < val.Len(); i++ {
		result[i] = val.Index(i).Interface()
	}
	return result, true
}

// executeValidatePhase executes all validation rules and aggregates failures.
// All validations run regardless of failures to provide comprehensive error reporting.
func (e *Executor) executeValidatePhase(ctx context.Context, resolverName string, sensitive bool, phase *ValidatePhase, value any) (int, error) {
	if phase == nil {
		return 0, nil
	}

	lgr := logger.FromContext(ctx)
	providerCallCount := 0

	// Partition the phase: only inline (self-only) rules run here. Cross-resolver
	// rules -- and every rule when the phase-level when references a foreign
	// resolver -- are deferred to runDeferredValidation, which executes after all
	// resolvers have resolved.
	part := partitionValidatePhaseFor(phase, resolverName, e.registry.DescriptorLookup())
	if part.PhaseWhenDeferred || len(part.InlineRules) == 0 {
		return providerCallCount, nil
	}

	// Check phase-level when condition (with __self so conditions can reference the resolved value)
	if phase.When != nil {
		shouldExecute, err := e.evaluateConditionWithSelf(ctx, phase.When, value)
		if err != nil {
			return providerCallCount, fmt.Errorf("failed to evaluate validate phase when condition: %w", err)
		}
		if !shouldExecute {
			lgr.V(1).Info("skipping validate phase due to when condition")
			return providerCallCount, nil
		}
	}

	// Create validation error to collect failures
	validationErr := &AggregatedValidationError{
		ResolverName: resolverName,
		Value:        value,
		Sensitive:    sensitive,
		Failures:     make([]ValidationFailure, 0),
	}

	// Run only the inline validation rules and collect failures.
	for _, i := range part.InlineRules {
		validation := phase.With[i]
		calls, failure, err := e.evaluateValidationRule(ctx, i, sensitive, validation, value)
		providerCallCount += calls
		if err != nil {
			return providerCallCount, err
		}
		if failure != nil {
			validationErr.AddFailure(*failure)
			lgr.V(1).Info("validation rule failed",
				"rule", i+1,
				logKeyProvider, validation.Provider,
				"message", redactForLog(failure.Message, sensitive))
		}
	}

	// Return aggregated error if any failures occurred
	if validationErr.HasFailures() {
		return providerCallCount, validationErr
	}

	return providerCallCount, nil
}

// evaluateValidationRule evaluates a single validation rule against value with
// __self set to value. It returns the number of provider calls made and a
// non-nil *ValidationFailure when the rule's provider reports a failure. A
// returned error indicates a fatal problem evaluating the rule itself (for
// example a malformed when condition), which is distinct from a validation
// failure. This helper is shared by the inline validate phase and the deferred
// (cross-resolver) validation phase so both report failures identically.
func (e *Executor) evaluateValidationRule(ctx context.Context, ruleIndex int, sensitive bool, validation ProviderValidation, value any) (int, *ValidationFailure, error) {
	// Check rule-level when condition (with __self so conditions can reference the
	// resolved value). A false condition skips the rule.
	if validation.When != nil {
		shouldExecute, err := e.evaluateConditionWithSelf(ctx, validation.When, value)
		if err != nil {
			return 0, nil, fmt.Errorf("failed to evaluate validate rule %d when condition: %w", ruleIndex+1, err)
		}
		if !shouldExecute {
			return 0, nil, nil
		}
	}

	// Execute validation provider (or expanded call) with __self set to value being validated
	_, err := e.runStepProvider(ctx, validation.CallRef, validation.Provider, validation.Inputs, value)
	if err == nil {
		return 1, nil, nil
	}

	// Build failure message, preferring a custom message when provided.
	message := err.Error()
	if validation.Message != nil {
		resolverCtx, _ := FromContext(ctx)
		if customMsg, msgErr := validation.Message.Resolve(ctx, resolverCtx.ToMap(), &value); msgErr == nil {
			if msgStr, ok := customMsg.(string); ok {
				message = msgStr
			}
		}
	}

	// Redact message if sensitive, or scrub tracked/seeded credentials otherwise
	err = scrubResolverError(ctx, err)
	if sensitive {
		message = "[REDACTED]"
	} else {
		message = scrubResolverError(ctx, errors.New(message)).Error()
	}

	return 1, &ValidationFailure{
		Rule:      ruleIndex,
		Provider:  validation.Provider,
		Message:   message,
		Cause:     err,
		Sensitive: sensitive,
	}, nil
}

// executeProviderWithSelf executes a provider with resolved inputs and __self set to the provided value
// If self is nil, __self will not be available during input resolution
func (e *Executor) executeProviderWithSelf(ctx context.Context, providerName string, inputRefs map[string]*ValueRef, self any) (any, error) {
	// Get resolver context from context
	resolverCtx, _ := FromContext(ctx)

	// Resolve provider and snapshot its concrete version/source once
	prov, snap, err := e.resolveStepProvider(ctx, providerName)
	if err != nil {
		return nil, err
	}
	provVer := snap.version

	// Resolve all inputs with __self if provided
	inputs := make(map[string]any)
	resolverData := resolverCtx.ToMap()

	for key, valueRef := range inputRefs {
		if valueRef == nil {
			return nil, fmt.Errorf("input %q has no value (nil); check for dangling YAML keys with no value", key)
		}
		resolved, err := valueRef.Resolve(ctx, resolverData, self)
		if err != nil {
			return nil, fmt.Errorf("failed to resolve input %q: %w", key, err)
		}
		inputs[key] = resolved
	}

	// Add resolver data to context for provider access (including __self if present)
	if self != nil {
		resolverData["__self"] = self
	}
	ctxWithResolvers := provider.WithResolverContext(ctx, resolverData)

	// Check for write operations in resolver context
	if err := provider.ValidateWriteOperation(ctxWithResolvers, prov, inputs); err != nil {
		return nil, err
	}
	if provVer != "" {
		ctxWithResolvers = provider.WithResolvedVersion(ctxWithResolvers, provVer)
	}

	// Execute provider
	output, err := invokeResolverProvider(ctxWithResolvers, prov, inputs)
	if err != nil {
		return nil, err
	}

	return output.Data, nil
}

// calculateValueSize estimates the size of a value in bytes using JSON serialization
func calculateValueSize(value any) int64 {
	if value == nil {
		return 0
	}

	// Use json.Marshal as a rough estimate of size
	data, err := json.Marshal(value)
	if err != nil {
		return 0
	}
	return int64(len(data))
}

// invokeResolverProvider executes prov with stream-level redaction, GitHub Actions
// masking, global provider metrics recording, and output warning/metadata/error scrubbing.
func invokeResolverProvider(ctx context.Context, prov provider.Provider, inputs map[string]any) (*provider.Output, error) {
	tracker := redact.FromContext(ctx)
	if tracker == nil {
		tracker = redact.NewTracker()
		ctx = redact.WithTracker(ctx, tracker)
	}
	var accumVals []any
	if cs, _ := ctx.Value(resolverCredStateKey{}).(*resolverCredState); cs != nil {
		_, accumVals = cs.sensitiveOutputSnapshot()
	}
	execCtx, flushStreams := provider.WrapRedactingIOStreamsWithValues(ctx, tracker, prov, accumVals)
	execCtx, sensState := provider.WithSensitiveOutputRecorder(execCtx)

	startTime := time.Now()
	output, err := prov.Execute(execCtx, inputs)
	flushStreams()
	sens, sensVals := sensState.Snapshot()
	if sens {
		if cs, _ := ctx.Value(resolverCredStateKey{}).(*resolverCredState); cs != nil {
			cs.recordSensitiveOutput(sensVals)
		}
	}
	executionDuration := time.Since(startTime)
	if desc := prov.Descriptor(); desc != nil && desc.Name != "" {
		provVersion := provider.ResolvedVersionFromContext(ctx)
		if provVersion == "" && desc.Version != nil {
			provVersion = desc.Version.String()
		}
		provider.GlobalMetrics.RecordWithVersion(ctx, desc.Name, provVersion, executionDuration, err == nil && output != nil)
	}
	// Preserve raw step errors so internal continueOnError conditions can inspect
	// them; callers scrub errors via scrubResolverError before logging,
	// recording attempts, or returning publicly.
	if err != nil {
		return nil, err
	}
	if output == nil {
		return nil, fmt.Errorf("provider returned nil output")
	}
	scrubbed := *output
	scrubbed.Warnings = tracker.RedactSlice(scrubbed.Warnings)
	scrubbed.Metadata = tracker.RedactMap(scrubbed.Metadata)
	return &scrubbed, nil
}

func scrubResolverError(ctx context.Context, err error) error {
	if err == nil {
		return nil
	}
	tracker := redact.FromContext(ctx)
	if cs, _ := ctx.Value(resolverCredStateKey{}).(*resolverCredState); cs != nil {
		if _, accumVals := cs.sensitiveOutputSnapshot(); len(accumVals) > 0 {
			err = redact.DisplayError(err, accumVals, tracker)
		}
	}
	return tracker.RedactError(err)
}

// trackFailedAttempt records a failed provider attempt in the current resolver's execution result
func (e *Executor) trackFailedAttempt(resolverCtx *Context, providerName, phase string, err error, duration time.Duration, onError string, sourceStep int) {
	// This will be called from within executeResolver's defer, so we need to get the current result
	// We'll add the attempt to a temporary storage that the defer can pick up
	// For now, we'll use a simple approach: store in context with a special key

	attempt := ProviderAttempt{
		Provider:   providerName,
		Phase:      phase,
		Error:      err.Error(),
		Duration:   duration,
		OnError:    onError,
		Timestamp:  time.Now(),
		SourceStep: sourceStep,
	}

	// Get the current resolver name from the logger context
	// Since we're in the execution flow, we can't easily access the resolver name here
	// Instead, we'll need to pass it down or use a context value
	// For now, we'll store it in a slice in the context that the defer will pick up

	// Copy existing attempts into a new backing slice so concurrent resolvers in
	// the same phase never share or overwrite backing array capacity.
	var existingAttempts []ProviderAttempt
	if existing, ok := resolverCtx.data.Load("__failed_attempts"); ok {
		existingAttempts, _ = existing.([]ProviderAttempt)
	}
	attempts := make([]ProviderAttempt, len(existingAttempts)+1)
	copy(attempts, existingAttempts)
	attempts[len(existingAttempts)] = attempt

	// Store back
	resolverCtx.data.Store("__failed_attempts", attempts)
}

// redactForLog returns [REDACTED] if sensitive is true, otherwise returns the original value
func redactForLog(value string, sensitive bool) string {
	if sensitive {
		return "[REDACTED]"
	}
	return value
}

// RedactValue returns [REDACTED] for any value if sensitive is true, otherwise returns the value unchanged.
// This is safe for use in logs, error messages, and JSON output.
func RedactValue(value any, sensitive bool) any {
	if !sensitive {
		return value
	}
	return "[REDACTED]"
}

// RedactError wraps an error with redaction if sensitive is true.
// The original error is preserved and can be accessed via errors.Unwrap.
func RedactError(err error, sensitive bool) error {
	if err == nil || !sensitive {
		return err
	}
	return NewRedactedError(err)
}

// RedactMapValues redacts all values in a map if sensitive is true.
// Keys are preserved, only values are replaced with [REDACTED].
func RedactMapValues(m map[string]any, sensitive bool) map[string]any {
	if !sensitive {
		return m
	}
	result := make(map[string]any, len(m))
	for k := range m {
		result[k] = "[REDACTED]"
	}
	return result
}

// resolveCustomErrorMessage evaluates a resolver's messages.error field and returns the
// resolved string, or "" if no custom message is configured or evaluation fails.
func resolveCustomErrorMessage(ctx context.Context, r *Resolver, originalErr error) string {
	if r.Messages == nil || r.Messages.Error == nil {
		return ""
	}

	resolverCtx, ok := FromContext(ctx)
	if !ok {
		return ""
	}

	resolverData := resolverCtx.ToMap()

	// Pass __error as the self parameter so it's available as __self in CEL/templates,
	// and also add it to resolverData so it's available as _.__error or _["__error"].
	errorMsg := originalErr.Error()
	resolverData[celexp.VarError] = errorMsg

	resolved, err := r.Messages.Error.Resolve(ctx, resolverData, errorMsg)
	if err != nil {
		return ""
	}

	if msg, ok := resolved.(string); ok {
		return msg
	}
	return fmt.Sprintf("%v", resolved)
}

func recordSpanError(span trace.Span, err error, redactedDesc string, sensitive bool) {
	if err == nil {
		return
	}
	if sensitive {
		span.RecordError(RedactError(err, true))
		span.SetStatus(codes.Error, redactedDesc)
		return
	}
	span.RecordError(err)
	span.SetStatus(codes.Error, err.Error())
}

func errorTouchesSensitiveResolver(err error, sensitiveResolvers map[string]bool) bool {
	if err == nil || len(sensitiveResolvers) == 0 {
		return false
	}
	var execErr *ExecutionError
	if errors.As(err, &execErr) && sensitiveResolvers[execErr.ResolverName] {
		return true
	}
	var coerceErr *TypeCoercionError
	if errors.As(err, &coerceErr) && sensitiveResolvers[coerceErr.ResolverName] {
		return true
	}
	var sizeErr *ValueSizeError
	if errors.As(err, &sizeErr) && sensitiveResolvers[sizeErr.ResolverName] {
		return true
	}
	var valErr *AggregatedValidationError
	if errors.As(err, &valErr) && (valErr.Sensitive || sensitiveResolvers[valErr.ResolverName]) {
		return true
	}
	msg := err.Error()
	for name, isSens := range sensitiveResolvers {
		if isSens && strings.Contains(msg, fmt.Sprintf("resolver %q", name)) {
			return true
		}
	}
	return false
}

func deferredSummaryHasSensitive(summary *DeferredValidationSummary) bool {
	if summary == nil {
		return false
	}
	for _, rf := range summary.Results {
		if rf.Sensitive {
			return true
		}
	}
	return false
}

func aggregatedErrHasSensitive(agg *AggregatedExecutionError, sensitiveResolvers map[string]bool) bool {
	if agg == nil {
		return false
	}
	for _, fr := range agg.Errors {
		if fr == nil {
			continue
		}
		if sensitiveResolvers[fr.ResolverName] || errorTouchesSensitiveResolver(fr.Err, sensitiveResolvers) {
			return true
		}
	}
	return false
}

type (
	resolverCredStateKey  struct{}
	phaseWarningsKey      struct{}
	sensitiveResolversKey struct{}
	forceStreamWrap       struct{}
)

func (forceStreamWrap) UsesDynamicHostCredentials() bool { return true }

type resolvedProviderSnapshot struct {
	name     string
	version  string
	source   string
	executed bool
}

type resolverCredState struct {
	hadCredential, valueShaperUsedCred, outputSensitive atomic.Bool
	lastResolveProvider                                 atomic.Pointer[resolvedProviderSnapshot]
	sensMu                                              sync.Mutex
	depSensitiveValues                                  []any
	sensitiveValues                                     []any
}

func appendUniqueSensitiveValues(dst, incoming []any) []any {
	if len(incoming) == 0 {
		return dst
	}
	seenComp := make(map[any]struct{}, len(dst))
	for _, existing := range dst {
		if existing == nil {
			continue
		}
		if rv := reflect.ValueOf(existing); rv.IsValid() && rv.Comparable() {
			seenComp[existing] = struct{}{}
		}
	}
	for _, val := range incoming {
		if val == nil {
			continue
		}
		if rv := reflect.ValueOf(val); rv.IsValid() && rv.Comparable() {
			if _, ok := seenComp[val]; ok {
				continue
			}
			seenComp[val] = struct{}{}
			dst = append(dst, val)
			continue
		}
		dup := false
		for _, existing := range dst {
			if reflect.DeepEqual(existing, val) {
				dup = true
				break
			}
		}
		if !dup {
			dst = append(dst, val)
		}
	}
	return dst
}

func (cs *resolverCredState) seedSensitiveDependencyValues(values []any) {
	if cs == nil || len(values) == 0 {
		return
	}
	cs.sensMu.Lock()
	defer cs.sensMu.Unlock()
	cs.depSensitiveValues = appendUniqueSensitiveValues(cs.depSensitiveValues, values)
}

func (cs *resolverCredState) recordSensitiveOutput(values []any) {
	if cs == nil {
		return
	}
	cs.hadCredential.Store(true)
	cs.outputSensitive.Store(true)
	if len(values) == 0 {
		return
	}
	cs.sensMu.Lock()
	defer cs.sensMu.Unlock()
	cs.sensitiveValues = appendUniqueSensitiveValues(cs.sensitiveValues, values)
}

func (cs *resolverCredState) sensitiveOutputSnapshot() (bool, []any) {
	if cs == nil {
		return false, nil
	}
	cs.sensMu.Lock()
	defer cs.sensMu.Unlock()
	out := appendUniqueSensitiveValues(nil, cs.depSensitiveValues)
	out = appendUniqueSensitiveValues(out, cs.sensitiveValues)
	return cs.outputSensitive.Load(), out
}

func (cs *resolverCredState) recordedSensitiveSnapshot() (bool, []any) {
	if cs == nil {
		return false, nil
	}
	cs.sensMu.Lock()
	defer cs.sensMu.Unlock()
	return cs.outputSensitive.Load(), append([]any(nil), cs.sensitiveValues...)
}

func (cs *resolverCredState) depSensitiveSnapshot() []any {
	if cs == nil {
		return nil
	}
	cs.sensMu.Lock()
	defer cs.sensMu.Unlock()
	return append([]any(nil), cs.depSensitiveValues...)
}

func (cs *resolverCredState) recordExecutedProvider(name, version, source string) {
	if cs == nil || name == "" {
		return
	}
	for {
		cur := cs.lastResolveProvider.Load()
		if cur == nil || !cur.executed || cur.name != name {
			next := &resolvedProviderSnapshot{
				name:     name,
				version:  version,
				source:   source,
				executed: true,
			}
			if cs.lastResolveProvider.CompareAndSwap(cur, next) {
				return
			}
			continue
		}
		if cur.version == version && cur.source == source {
			return
		}
		nextVer := cur.version
		if version != "" {
			if nextVer == "" {
				nextVer = version
			} else if nextVer != version {
				nextVer = provider.VersionMultiple
			}
		}
		nextSrc := cur.source
		if source != "" {
			if nextSrc == "" {
				nextSrc = source
			} else if nextSrc != source {
				nextSrc = provider.VersionMultiple
			}
		}
		next := &resolvedProviderSnapshot{
			name:     name,
			version:  nextVer,
			source:   nextSrc,
			executed: true,
		}
		if cs.lastResolveProvider.CompareAndSwap(cur, next) {
			return
		}
	}
}

func (e *Executor) stepProviderName(ref spec.CallRef, providerName string) string {
	if ref.HasCall() {
		if def := e.calls[ref.Call]; def != nil {
			return def.Provider
		}
	}
	return providerName
}

func (e *Executor) recordResolveStepProvider(ctx context.Context, ref spec.CallRef, providerName string) {
	cs, _ := ctx.Value(resolverCredStateKey{}).(*resolverCredState)
	if cs == nil {
		return
	}
	resolved := e.stepProviderName(ref, providerName)
	if resolved == "" {
		return
	}
	_, ver, src, _ := provider.ResolveProvider(e.registry, resolved)
	cs.lastResolveProvider.Store(&resolvedProviderSnapshot{
		name:    resolved,
		version: ver,
		source:  src,
	})
}

func (e *Executor) resolveStepProvider(ctx context.Context, providerName string) (provider.Provider, resolvedProviderSnapshot, error) {
	prov, ver, src, ok := provider.ResolveProvider(e.registry, providerName)
	if !ok {
		return nil, resolvedProviderSnapshot{}, fmt.Errorf("provider %q not found", providerName)
	}
	snap := resolvedProviderSnapshot{
		name:     providerName,
		version:  ver,
		source:   src,
		executed: true,
	}
	e.applyResolveProviderSnapshot(ctx, snap)
	return prov, snap, nil
}

func (e *Executor) applyResolveProviderSnapshot(ctx context.Context, snap resolvedProviderSnapshot) {
	if snap.name == "" {
		return
	}
	if mode, hasMode := provider.ExecutionModeFromContext(ctx); hasMode && mode == provider.CapabilityFrom {
		if cs, _ := ctx.Value(resolverCredStateKey{}).(*resolverCredState); cs != nil {
			cs.recordExecutedProvider(snap.name, snap.version, snap.source)
		}
	}
}

func populateResultProviderSnapshot(result *ExecutionResult, snap *resolvedProviderSnapshot) {
	if result == nil || snap == nil || snap.name == "" {
		return
	}
	result.Provider = snap.name
	result.ProviderVersion = snap.version
	result.ProviderSource = snap.source
}

func (e *Executor) recordStepCredentialUsage(ctx context.Context, stepTracker *redact.Tracker, ref spec.CallRef, providerName string, inputs map[string]*ValueRef, forEach *ForEachClause, succeeded bool) {
	cs, _ := ctx.Value(resolverCredStateKey{}).(*resolverCredState)
	if cs == nil {
		return
	}
	if ref.HasCall() {
		if def := e.calls[ref.Call]; def != nil {
			providerName = def.Provider
		}
	}
	usedCred := stepTracker.HadCredential()
	if !usedCred && ref.HasCall() {
		if def := e.calls[ref.Call]; def != nil {
			for _, vr := range def.Inputs {
				if vr.ContainsCredentialRef() {
					usedCred = true
					break
				}
			}
		}
	}
	if !usedCred {
		sensSet, _ := ctx.Value(sensitiveResolversKey{}).(map[string]bool)
		if resolverCtx, ok := FromContext(ctx); ok && resolverCtx != nil && len(sensSet) > 0 {
			deps := make(map[string]bool)
			var lookup DescriptorLookup
			if e.registry != nil {
				lookup = e.registry.DescriptorLookup()
			}
			extractDepsFromPhaseStep(providerName, ref.Args, inputs, nil, nil, forEach, deps, lookup)
			if providerName == "cel" {
				extractDepsFromValueRefWithAliases(inputs["variables"], deps, forEachAliases(forEach))
			}
			for dep := range deps {
				if sensSet[dep] {
					if res, exists := resolverCtx.GetResult(dep); exists && res != nil && res.CredentialBacked {
						usedCred = true
						break
					}
				}
			}
		}
	}
	if !usedCred {
		return
	}
	cs.hadCredential.Store(true)
	if succeeded && (providerName == "static" || providerName == "cel" || providerName == "go-template") {
		cs.valueShaperUsedCred.Store(true)
	}
}

func scrubResolverUnmarkedValue(runTracker *redact.Tracker, value any, credState *resolverCredState, valueShaperUsedCred bool, warn func(*redact.Tracker)) (any, bool) {
	outputSensitive, sensVals := credState.sensitiveOutputSnapshot()
	if scrubbedFE, hasFE := redactForEachResultsWithValues(runTracker, sensVals, value); hasFE {
		warn(runTracker)
		return scrubbedFE, true
	}
	if len(sensVals) > 0 && value != nil {
		masked := redact.DisplayAny(value, sensVals, runTracker)
		if !redact.ValueEqual(masked, value) {
			warn(runTracker)
			return masked, true
		}
	}
	return scrubUnmarkedValue(runTracker, value, valueShaperUsedCred || outputSensitive, warn)
}

func scrubUnmarkedValue(runTracker *redact.Tracker, value any, valueShaperUsedCred bool, warn func(*redact.Tracker)) (any, bool) {
	scrubbedFE, hasTrackedFE := redactForEachResults(runTracker, value)
	containsTracked := hasTrackedFE || runTracker.ContainsTracked(value)
	if !containsTracked && !valueShaperUsedCred {
		return value, false
	}
	switch {
	case hasTrackedFE:
		value = scrubbedFE
	case containsTracked:
		value = runTracker.RedactAny(value)
	default:
		value = redact.RedactedPlaceholder
	}
	warn(runTracker)
	return value, true
}

func redactForEachResults(t *redact.Tracker, value any) (any, bool) {
	return redactForEachResultsWithValues(t, nil, value)
}

func maskForEachValue(v any, sensVals []any, t *redact.Tracker) (any, bool) {
	if v == nil {
		return nil, false
	}
	masked := redact.DisplayAny(v, sensVals, t)
	if reflect.DeepEqual(masked, v) || redact.ValueEqual(masked, v) {
		return v, false
	}
	return masked, true
}

func redactForEachResultsWithValues(t *redact.Tracker, sensVals []any, value any) (any, bool) {
	arr, ok := value.([]any)
	if !ok || len(arr) == 0 {
		return value, false
	}
	if len(sensVals) == 0 && (t == nil || t.Count() == 0) {
		return value, false
	}
	if _, isFE := arr[0].(ForEachIterationResult); !isFE {
		return value, false
	}
	found := false
	out := make([]any, len(arr))
	for i, elem := range arr {
		it, ok := elem.(ForEachIterationResult)
		if !ok {
			if len(sensVals) > 0 {
				maskedElem, changed := maskForEachValue(elem, sensVals, t)
				out[i] = maskedElem
				found = found || changed
			} else {
				out[i] = t.RedactAny(elem)
				found = found || t.ContainsTracked(elem)
			}
			continue
		}
		if len(sensVals) == 0 {
			if t.ContainsTracked(it.Error) || t.ContainsTracked(it.Data) || t.ContainsTracked(it.Item) {
				found = true
			}
			out[i] = ForEachIterationResult{
				Index: it.Index,
				Data:  t.RedactAny(it.Data),
				Error: t.RedactString(it.Error),
				Item:  t.RedactAny(it.Item),
			}
			continue
		}
		maskedData, dataChanged := maskForEachValue(it.Data, sensVals, t)
		maskedItem, itemChanged := maskForEachValue(it.Item, sensVals, t)
		maskedErr := it.Error
		errChanged := false
		if it.Error != "" {
			if s, ok := redact.DisplayAny(it.Error, sensVals, t).(string); ok && s != it.Error {
				maskedErr = s
				errChanged = true
			}
		}
		if dataChanged || itemChanged || errChanged {
			found = true
		}
		out[i] = ForEachIterationResult{
			Index: it.Index,
			Data:  maskedData,
			Error: maskedErr,
			Item:  maskedItem,
		}
	}
	if !found {
		return value, false
	}
	return out, true
}

type phaseWarningCollector struct {
	mu    sync.Mutex
	names []string
}

func (c *phaseWarningCollector) add(name string) {
	c.mu.Lock()
	c.names = append(c.names, name)
	c.mu.Unlock()
}

func (c *phaseWarningCollector) sortedUnique() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.names) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(c.names))
	out := make([]string, 0, len(c.names))
	for _, n := range c.names {
		if _, ok := seen[n]; !ok {
			seen[n] = struct{}{}
			out = append(out, n)
		}
	}
	sort.Strings(out)
	return out
}

func emitUnmarkedCredentialWarning(ctx context.Context, runTracker *redact.Tracker, resolverName string) {
	msg := fmt.Sprintf(
		"warning: resolver %q resolved credential material without 'sensitive: true' and its output was redacted to %s; add 'sensitive: true' to spec.resolvers.%s if downstream steps or actions require the raw credential",
		resolverName, redact.RedactedPlaceholder, resolverName,
	)
	if runTracker != nil {
		msg = runTracker.RedactString(msg)
	}
	if streams, ok := provider.IOStreamsFromContext(ctx); ok && streams != nil && streams.ErrOut != nil {
		_, _ = fmt.Fprintln(streams.ErrOut, msg)
		return
	}
	tracker := runTracker
	if tracker == nil {
		tracker = redact.NewTracker()
	}
	wrappedCtx, flush := provider.WrapRedactingIOStreams(ctx, tracker, forceStreamWrap{})
	if wrappedStreams, ok := provider.IOStreamsFromContext(wrappedCtx); ok && wrappedStreams != nil && wrappedStreams.ErrOut != nil {
		_, _ = fmt.Fprintln(wrappedStreams.ErrOut, msg)
	}
	flush()
}
