// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

// Package execute provides business logic for validating and executing solutions.
// This package is the shared domain layer used by CLI, MCP, and future API consumers.
package execute

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/oakwood-commons/scafctl/pkg/action"
	"github.com/oakwood-commons/scafctl/pkg/celexp"
	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/logger"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/redact"
	"github.com/oakwood-commons/scafctl/pkg/resolver"
	"github.com/oakwood-commons/scafctl/pkg/runmode"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/spec"
)

// ---------------------------------------------------------------------------
// Validation
// ---------------------------------------------------------------------------

// SolutionValidationResult holds the structured results of validating a solution.
type SolutionValidationResult struct {
	// Valid is true when the solution passes all validation checks.
	Valid bool `json:"valid" yaml:"valid" doc:"Whether the solution is valid"`

	// HasResolvers indicates whether the solution defines resolvers.
	HasResolvers bool `json:"hasResolvers" yaml:"hasResolvers" doc:"Whether the solution has resolvers"`

	// HasWorkflow indicates whether the solution defines an action workflow.
	HasWorkflow bool `json:"hasWorkflow" yaml:"hasWorkflow" doc:"Whether the solution has a workflow"`

	// Errors contains any validation errors found.
	Errors []string `json:"errors,omitempty" yaml:"errors,omitempty" doc:"Validation errors"`
}

// ValidateSolution validates a loaded solution and its workflow against the
// given provider registry. This standalone function can be called from both
// the CLI and the MCP server without requiring CLI-specific types.
func ValidateSolution(_ context.Context, sol *solution.Solution, reg ProviderLookup) *SolutionValidationResult {
	result := &SolutionValidationResult{
		Valid:        true,
		HasResolvers: sol.Spec.HasResolvers(),
		HasWorkflow:  sol.Spec.HasWorkflow(),
	}

	// Validate workflow if present
	if sol.Spec.HasWorkflow() {
		if err := action.ValidateWorkflow(sol.Spec.Workflow, reg); err != nil {
			result.Valid = false
			result.Errors = append(result.Errors, fmt.Sprintf("workflow validation: %s", err))
		}
		if sol.Spec.Workflow.DefaultOutputDir != nil && !sol.Spec.Workflow.DefaultOutputDir.ContainsCredentialRef() {
			if err := ValidateDefaultOutputDir(sol, sol.Spec.Workflow); err != nil {
				result.Valid = false
				result.Errors = append(result.Errors, fmt.Sprintf("workflow validation: %s", err))
			}
		}
	}

	return result
}

// ---------------------------------------------------------------------------
// Resolver Execution
// ---------------------------------------------------------------------------

// ResolverExecutionConfig holds resolver execution parameters decoupled from CLI types.
// This allows the MCP server to configure resolver execution without constructing
// fake CLI scaffolding (IOStreams, flag sets, etc.).
type ResolverExecutionConfig struct {
	// Timeout is the default timeout per resolver.
	Timeout time.Duration `json:"timeout,omitempty" yaml:"timeout,omitempty" doc:"Default timeout per resolver"`

	// PhaseTimeout is the timeout for each execution phase.
	PhaseTimeout time.Duration `json:"phaseTimeout,omitempty" yaml:"phaseTimeout,omitempty" doc:"Timeout for each execution phase"`

	// MaxConcurrency limits concurrent resolver execution (0=unlimited).
	MaxConcurrency int `json:"maxConcurrency,omitempty" yaml:"maxConcurrency,omitempty" doc:"Maximum concurrent resolvers"`

	// WarnValueSize triggers a warning when resolver values exceed this size in bytes.
	WarnValueSize int64 `json:"warnValueSize,omitempty" yaml:"warnValueSize,omitempty" doc:"Warn when value exceeds this size"`

	// MaxValueSize rejects resolver values exceeding this size in bytes.
	MaxValueSize int64 `json:"maxValueSize,omitempty" yaml:"maxValueSize,omitempty" doc:"Reject values exceeding this size"`

	// ValidateAll validates all resolvers even if some fail.
	ValidateAll bool `json:"validateAll,omitempty" yaml:"validateAll,omitempty" doc:"Validate all resolvers even on failure"`

	// SkipValidation skips resolver validation.
	SkipValidation bool `json:"skipValidation,omitempty" yaml:"skipValidation,omitempty" doc:"Skip resolver validation"`

	// SkipTransform skips resolver transforms.
	SkipTransform bool `json:"skipTransform,omitempty" yaml:"skipTransform,omitempty" doc:"Skip resolver transforms"`

	// NonFatalValidation, when true, treats resolver validation-only failures
	// as non-fatal: the populated values are returned alongside structured
	// diagnostics (ResolverExecutionResult.Diagnostics) instead of aborting
	// with an error. Resolve- and transform-phase failures (where no value
	// could be produced) remain fatal. This is used by inspection and
	// troubleshooting paths (run resolver, preview_resolvers) so that resolver
	// output remains useful even when validation fails. It implies validate-all
	// semantics so that all reachable resolvers populate their values.
	NonFatalValidation bool `json:"nonFatalValidation,omitempty" yaml:"nonFatalValidation,omitempty" doc:"Treat validation failures as non-fatal and return partial values with diagnostics"`

	// Resolvers optionally supplies a pre-filtered slice of resolvers to execute
	// instead of all resolvers in sol.Spec.Resolvers. When nil, sol.Spec.ResolversToSlice() is used.
	Resolvers []*resolver.Resolver `json:"-" yaml:"-"`

	// SeededResults optionally pre-populates resolver results computed in an
	// earlier pass (such as Phase-A state pre-load resolvers) so they are reused
	// rather than re-executed.
	SeededResults map[string]*resolver.ExecutionResult `json:"-" yaml:"-"`
}

// ResolverExecutionResult holds the structured output of resolver execution.
type ResolverExecutionResult struct {
	// Data contains the resolved values keyed by resolver name. When
	// NonFatalValidation is enabled, this also includes partial values produced
	// by resolvers that failed validation (their value is captured post-transform
	// before the validate phase rejects it).
	Data map[string]any `json:"data" yaml:"data" doc:"Resolved values"`

	// Context is the resolver execution context with full metadata.
	Context *resolver.Context `json:"-" yaml:"-"`

	// Diagnostics holds the resolver validation or execution error collected
	// when NonFatalValidation is enabled. It is nil when execution was clean.
	// Use DiagnosticsFromError to convert it into a structured list.
	Diagnostics error `json:"-" yaml:"-"`

	// Elapsed is the wall-clock duration of resolver execution.
	Elapsed time.Duration `json:"-" yaml:"-"`
}

// ResolverExecutionError wraps a resolver execution failure while preserving any
// partial ResolverExecutionResult (values resolved before the failure) for callers
// such as the solution provider running with propagateErrors: false.
type ResolverExecutionError struct {
	// PartialResult holds the values and context resolved prior to the failure.
	PartialResult *ResolverExecutionResult
	// Err is the underlying resolver execution error.
	Err error
}

// Error implements error.
func (e *ResolverExecutionError) Error() string {
	return fmt.Sprintf("resolver execution failed: %s", e.Err)
}

// Unwrap returns the underlying error.
func (e *ResolverExecutionError) Unwrap() error {
	return e.Err
}

// ResolverDiagnostic describes a single resolver validation or execution
// failure surfaced during a non-fatal inspection run.
type ResolverDiagnostic struct {
	// Resolver is the name of the resolver that failed. It may be empty when
	// the failure is not attributable to a specific resolver.
	Resolver string `json:"resolver,omitempty" yaml:"resolver,omitempty" doc:"Name of the resolver that failed"`

	// Phase is the execution phase number where the failure occurred (0 when unknown).
	Phase int `json:"phase,omitempty" yaml:"phase,omitempty" doc:"Phase number where the failure occurred"`

	// Message is the human-readable failure description.
	Message string `json:"message" yaml:"message" doc:"Human-readable failure message"`
}

// DiagnosticsFromError converts a resolver execution error into a structured
// list of per-resolver diagnostics. It understands AggregatedExecutionError
// (validate-all mode) and AggregatedValidationError, and falls back to a single
// generic diagnostic for any other error. Returns nil when err is nil.
func DiagnosticsFromError(err error) []ResolverDiagnostic {
	if err == nil {
		return nil
	}

	var aggExec *resolver.AggregatedExecutionError
	if errors.As(err, &aggExec) {
		diags := make([]ResolverDiagnostic, 0, len(aggExec.Errors))
		for _, fr := range aggExec.Errors {
			if fr == nil {
				continue
			}
			msg := fr.ErrMessage
			if msg == "" && fr.Err != nil {
				msg = fr.Err.Error()
			}
			diags = append(diags, ResolverDiagnostic{
				Resolver: fr.ResolverName,
				Phase:    fr.Phase,
				Message:  msg,
			})
		}
		slices.SortFunc(diags, func(a, b ResolverDiagnostic) int {
			return cmp.Or(cmp.Compare(a.Phase, b.Phase), cmp.Compare(a.Resolver, b.Resolver), cmp.Compare(a.Message, b.Message))
		})
		return diags
	}

	var aggVal *resolver.AggregatedValidationError
	if errors.As(err, &aggVal) {
		return []ResolverDiagnostic{{
			Resolver: aggVal.ResolverName,
			Message:  aggVal.Error(),
		}}
	}

	var aggDef *resolver.AggregatedDeferredValidationError
	if errors.As(err, &aggDef) {
		diags := make([]ResolverDiagnostic, 0, len(aggDef.Failures))
		for _, rf := range aggDef.Failures {
			msg := ""
			if len(rf.Failures) == 1 {
				msg = rf.Failures[0].Error()
			} else if len(rf.Failures) > 1 {
				ve := &resolver.AggregatedValidationError{
					ResolverName: rf.ResolverName,
					Failures:     rf.Failures,
					Sensitive:    rf.Sensitive,
				}
				msg = ve.Error()
			}
			diags = append(diags, ResolverDiagnostic{
				Resolver: rf.ResolverName,
				Message:  msg,
			})
		}
		return diags
	}

	return []ResolverDiagnostic{{Message: err.Error()}}
}

// Reserved output keys and status values used to surface a structured failure
// envelope in machine-readable output formats (json/yaml). The DiagnosticsKey
// and StatusKey are double-underscore-prefixed so they never collide with a
// user-defined resolver name in the resolver output map, mirroring the existing
// __execution convention.
const (
	// DiagnosticsKey is the reserved key under which a []ResolverDiagnostic list
	// is attached to the resolver output map on failure.
	DiagnosticsKey = "__diagnostics"

	// StatusKey is the reserved key under which the run status ("failed") is
	// attached to the resolver output map on failure.
	StatusKey = "__status"

	// StatusFieldKey is the plain (non-underscore) status key used by the
	// action/solution failure envelope, matching action.BuildOutputData's
	// "status" field.
	StatusFieldKey = "status"

	// DiagnosticsFieldKey is the plain (non-underscore) diagnostics key used by
	// the action/solution failure envelope, matching its sibling keys
	// ("failedActions", "skippedActions").
	DiagnosticsFieldKey = "diagnostics"

	// ResolversFieldKey is the plain (non-underscore) key under which the
	// resolved (and partially-resolved) resolver values are attached to the
	// action/solution failure envelope so successfully-resolved values are
	// never dropped when a run aborts.
	ResolversFieldKey = "resolvers"

	// StatusFailed is the status value written when a run fails.
	StatusFailed = "failed"
)

// InjectResolverFailureEnvelope attaches a structured failure envelope to a
// resolver output map so machine-readable output (json/yaml) remains parseable
// even when the run fails. It sets StatusKey to StatusFailed and DiagnosticsKey
// to the structured diagnostics derived from err. A nil results map is created;
// a nil err is a no-op (the map is returned unchanged). Existing resolved values
// in the map are preserved so partial results stay inspectable.
func InjectResolverFailureEnvelope(results map[string]any, err error) map[string]any {
	if err == nil {
		return results
	}
	if results == nil {
		results = make(map[string]any)
	}
	results[StatusKey] = StatusFailed
	results[DiagnosticsKey] = DiagnosticsFromError(err)
	return results
}

// BuildFailureEnvelope builds a standalone structured failure envelope for
// commands whose output is a fixed-schema map (run solution / run action) rather
// than a bare resolver map. It returns {status: "failed", diagnostics: [...]}
// keyed to match action.BuildOutputData. When resolverData is non-empty, a
// "resolvers" key carrying the resolved (and partially-resolved) values is
// added so successfully-resolved values are never dropped when the run aborts.
// Returns nil when err is nil.
func BuildFailureEnvelope(err error, resolverData map[string]any) map[string]any {
	if err == nil {
		return nil
	}
	envelope := map[string]any{
		StatusFieldKey:      StatusFailed,
		DiagnosticsFieldKey: DiagnosticsFromError(err),
	}
	if len(resolverData) > 0 {
		envelope[ResolversFieldKey] = resolverData
	}
	return envelope
}

// InjectSolutionDiagnostics attaches non-fatal validation diagnostics (and the
// resolved values) to an otherwise-successful action/solution output envelope.
// It is used under the "warn" validation policy, where a validation-only
// failure does not abort the run: the workflow still executes, but the
// diagnostics and resolved values are surfaced in the structured output so the
// warning is visible to machine consumers. A nil err or nil envelope is a
// no-op. Existing keys in the envelope are preserved.
func InjectSolutionDiagnostics(envelope map[string]any, err error, resolverData map[string]any) map[string]any {
	if envelope == nil || err == nil {
		return envelope
	}
	envelope[DiagnosticsFieldKey] = DiagnosticsFromError(err)
	if len(resolverData) > 0 {
		envelope[ResolversFieldKey] = resolverData
	}
	return envelope
}

// isValidationFailure reports whether a single resolver failure originated from
// the validate phase. Resolve- and transform-phase failures (where no value
// could be produced) return false so callers keep treating them as fatal.
func isValidationFailure(err error) bool {
	if err == nil {
		return false
	}
	var aggVal *resolver.AggregatedValidationError
	if errors.As(err, &aggVal) {
		return true
	}
	var aggDef *resolver.AggregatedDeferredValidationError
	if errors.As(err, &aggDef) {
		return true
	}
	var execErr *resolver.ExecutionError
	if errors.As(err, &execErr) {
		return execErr.Phase == "validate"
	}
	return false
}

// IsValidationOnlyFailure reports whether every failure contained in err is a
// validation failure. It returns false when err contains any non-validation
// failure (such as a resolve- or transform-phase error) so those remain fatal.
// Non-fatal inspection mode only suppresses pure validation failures.
func IsValidationOnlyFailure(err error) bool {
	if err == nil {
		return false
	}
	var aggExec *resolver.AggregatedExecutionError
	if errors.As(err, &aggExec) {
		if len(aggExec.Errors) == 0 {
			return false
		}
		sawFailure := false
		for _, fr := range aggExec.Errors {
			if fr == nil {
				continue
			}
			sawFailure = true
			if !isValidationFailure(fr.Err) {
				return false
			}
		}
		// If every entry was nil there is no concrete failure to classify, so
		// do not treat the aggregated error as validation-only.
		return sawFailure
	}
	return isValidationFailure(err)
}

// ProviderGetter looks up providers by name.
type ProviderGetter interface {
	// Get returns a provider by name.
	Get(name string) (provider.Provider, bool)
	// Has reports whether a provider with the given name exists.
	Has(name string) bool
}

// DescriptorLookuper exposes provider descriptor lookup.
type DescriptorLookuper interface {
	// DescriptorLookup returns a function that looks up provider descriptors by name.
	DescriptorLookup() provider.DescriptorLookup
}

// ProviderLookup is the minimal provider registry surface required to execute
// resolvers. It matches resolver.RegistryInterface so a registry can be passed
// directly to the resolver executor without wrapping it in an adapter.
type ProviderLookup interface {
	ProviderGetter
	DescriptorLookuper
}

// Resolvers runs the resolver execution pipeline on the given solution.
// This standalone function decouples resolver execution from CLI-specific types
// (IOStreams, progress bars, output formatting). The MCP server uses this to
// execute resolvers and return structured results.
func Resolvers(
	ctx context.Context,
	sol *solution.Solution,
	params map[string]any,
	registry ProviderLookup,
	cfg ResolverExecutionConfig,
) (*ResolverExecutionResult, error) {
	lgr := logger.FromContext(ctx)

	// Attach solution metadata to the context so providers (e.g., metadata) can access it.
	ctx = provider.WithSolutionMetadata(ctx, toSolutionMeta(sol))

	resolvers := cfg.Resolvers
	if resolvers == nil {
		resolvers = sol.Spec.ResolversToSlice()
	}
	resolverData := make(map[string]any)

	if len(resolvers) == 0 {
		if lgr != nil {
			lgr.V(0).Info("no resolvers to execute")
		}
		return &ResolverExecutionResult{
			Data:    resolverData,
			Context: resolver.NewContext(),
		}, nil
	}

	// Build executor options from config
	var executorOpts []resolver.ExecutorOption
	if cfg.Timeout > 0 {
		executorOpts = append(executorOpts, resolver.WithDefaultTimeout(cfg.Timeout))
	}
	if cfg.PhaseTimeout > 0 {
		executorOpts = append(executorOpts, resolver.WithPhaseTimeout(cfg.PhaseTimeout))
	}
	if cfg.MaxConcurrency > 0 {
		executorOpts = append(executorOpts, resolver.WithMaxConcurrency(cfg.MaxConcurrency))
	}
	if cfg.WarnValueSize > 0 {
		executorOpts = append(executorOpts, resolver.WithWarnValueSize(cfg.WarnValueSize))
	}
	if cfg.MaxValueSize > 0 {
		executorOpts = append(executorOpts, resolver.WithMaxValueSize(cfg.MaxValueSize))
	}
	if cfg.ValidateAll {
		executorOpts = append(executorOpts, resolver.WithValidateAll(true))
	}
	// Non-fatal validation continues past failures and collects all errors like
	// validate-all, but a resolver that fails only a validation rule still
	// produces a usable value, so its dependents keep running and can read it.
	if cfg.NonFatalValidation {
		executorOpts = append(executorOpts, resolver.WithNonFatalValidation(true))
	}
	if cfg.SkipValidation {
		executorOpts = append(executorOpts, resolver.WithSkipValidation(true))
	}
	if cfg.SkipTransform {
		executorOpts = append(executorOpts, resolver.WithSkipTransform(true))
	}
	if len(cfg.SeededResults) > 0 {
		executorOpts = append(executorOpts, resolver.WithSeededResults(cfg.SeededResults))
	}
	if sol.Spec.HasCalls() {
		executorOpts = append(executorOpts, resolver.WithCalls(sol.Spec.Calls))
	}
	if binder, binderErr := sol.TemplateFuncBinder(); binderErr != nil {
		return nil, fmt.Errorf("compiling spec.functions: %w", binderErr)
	} else if binder != nil {
		executorOpts = append(executorOpts, resolver.WithTemplateFuncBinder(binder))
	}
	executor := resolver.NewExecutor(registry, executorOpts...)

	// Apply solution-level CEL cost limit if configured
	ctx = ApplySolutionCELCostLimit(ctx, sol)

	// Execute resolvers
	start := time.Now()
	resultCtx, execErr := executor.Execute(ctx, resolvers, params)
	elapsed := time.Since(start)

	// Get resolver context with results. This is populated even on failure, so
	// retrieve it before deciding how to handle execErr.
	resolverCtx, ok := resolver.FromContext(resultCtx)
	if !ok {
		// Execution failed before a resolver context could be established
		// (e.g., phase build failure). Surface the underlying error.
		if execErr != nil {
			return nil, fmt.Errorf("resolver execution failed: %w", execErr)
		}
		return nil, fmt.Errorf("failed to retrieve resolver results")
	}

	// Build resolver data map. In non-fatal mode, also include partial values
	// captured by resolvers that failed validation so callers can inspect them.
	for name := range sol.Spec.Resolvers {
		result, ok := resolverCtx.GetResult(name)
		if !ok {
			continue
		}
		if result.Status == resolver.ExecutionStatusSuccess {
			resolverData[name] = result.Value
		} else if cfg.NonFatalValidation && result.Status != resolver.ExecutionStatusSkipped && result.Value != nil {
			resolverData[name] = result.Value
		}
	}

	if execErr != nil {
		if cfg.NonFatalValidation {
			// Non-fatal: return the populated values plus diagnostics instead of
			// aborting, so the inspection path remains useful for ALL failure
			// kinds. Callers classify the error with IsValidationOnlyFailure to
			// decide status/exit behavior: validation-only failures are a soft
			// gate, while resolve/transform failures are a hard failure -- but
			// the partial values stay inspectable either way.
			if lgr != nil {
				lgr.V(1).Info("resolver execution completed with diagnostics",
					"resolvedCount", len(resolverData))
			}
			return &ResolverExecutionResult{
				Data:        resolverData,
				Context:     resolverCtx,
				Diagnostics: execErr,
				Elapsed:     elapsed,
			}, nil
		}
		return nil, &ResolverExecutionError{
			PartialResult: &ResolverExecutionResult{
				Data:    resolverData,
				Context: resolverCtx,
				Elapsed: elapsed,
			},
			Err: execErr,
		}
	}

	if lgr != nil {
		lgr.V(1).Info("resolver execution complete", "resolvedCount", len(resolverData))
	}

	return &ResolverExecutionResult{
		Data:    resolverData,
		Context: resolverCtx,
		Elapsed: elapsed,
	}, nil
}

// SensitiveResolverNames returns the set of resolver names in sol that are
// declared sensitive: true or were marked CredentialBacked in resolverCtx.
func SensitiveResolverNames(sol *solution.Solution, resolverCtx *resolver.Context) map[string]bool {
	names := make(map[string]bool)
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

// SanitizeResolverDataForResponse builds a response-only copy of resolverData
// suitable for REST API and MCP JSON responses without mutating resolverData
// (so downstream action execution continues to receive raw sensitive values).
// Engine-injected __request metadata is stripped so inbound caller claims and
// headers are never echoed back in resolverData. Every resolver marked
// sensitive: true in sol or flagged CredentialBacked in resolverCtx has its
// entire value replaced with [REDACTED] regardless of Go type (covering coerced
// ints, short strings, and byte slices), and remaining entries are scrubbed
// against tracker.
func SanitizeResolverDataForResponse(
	sol *solution.Solution,
	resolverCtx *resolver.Context,
	resolverData map[string]any,
	tracker *redact.Tracker,
) map[string]any {
	if resolverData == nil {
		return nil
	}
	out := make(map[string]any, len(resolverData))
	for name, val := range resolverData {
		if name == celexp.VarRequest {
			continue
		}
		if sol != nil {
			if r, ok := sol.Spec.Resolvers[name]; ok && r != nil && r.Sensitive {
				out[name] = redact.RedactedPlaceholder
				continue
			}
		}
		if resolverCtx != nil {
			if res, ok := resolverCtx.GetResult(name); ok && res != nil && res.CredentialBacked {
				out[name] = redact.RedactedPlaceholder
				continue
			}
		}
		out[name] = val
	}
	if tracker != nil {
		out = tracker.RedactMap(out)
	}
	return out
}

// ResolversWithContextForPreview runs resolvers under PlaceholderCredentialResolver
// and returns the full ResolverExecutionResult (both Data and Context) so render
// and preview callers can sanitize sensitive/credential-backed outputs after
// building action graphs. Callers must pass a non-nil registry (such as
// builtin.DefaultRegistry(ctx)) whenever sol defines resolvers; package execute
// does not import pkg/provider/builtin so built-in providers can reuse execute
// pipelines without an import cycle.
func ResolversWithContextForPreview(
	ctx context.Context,
	sol *solution.Solution,
	params map[string]any,
	registry ProviderLookup,
) (*ResolverExecutionResult, error) {
	if !sol.Spec.HasResolvers() {
		return &ResolverExecutionResult{
			Data:    make(map[string]any),
			Context: resolver.NewContext(),
		}, nil
	}

	if registry == nil {
		return nil, fmt.Errorf("no provider registry configured: pass a non-nil ProviderLookup (for example, builtin.DefaultRegistry(ctx))")
	}

	// Use the side-effect-free placeholder CredentialResolver during render/preview
	// so resolver-side scrt:/tkn: references emit symbolic placeholders without
	// touching keyrings or minting live tokens.
	ctx = spec.WithCredentialResolver(ctx, spec.PlaceholderCredentialResolver())

	cfg := ResolverExecutionConfigFromContext(ctx)
	return Resolvers(ctx, sol, params, registry, cfg)
}

// ResolversForPreview is a convenience wrapper over ResolversWithContextForPreview
// that returns only the resolved data map. Callers must pass a non-nil registry
// (such as builtin.DefaultRegistry(ctx)) whenever sol defines resolvers. This is
// the shared entry point for preview/render operations in both the MCP server
// and the CLI.
func ResolversForPreview(
	ctx context.Context,
	sol *solution.Solution,
	params map[string]any,
	registry ProviderLookup,
) (map[string]any, error) {
	result, err := ResolversWithContextForPreview(ctx, sol, params, registry)
	if err != nil {
		return nil, err
	}
	return result.Data, nil
}

// ResolverExecutionConfigFromContext creates a ResolverExecutionConfig from the
// application config stored in context, providing sensible defaults.
func ResolverExecutionConfigFromContext(ctx context.Context) ResolverExecutionConfig {
	cfg := config.FromContext(ctx)
	if cfg == nil {
		return ResolverExecutionConfig{
			Timeout:      30 * time.Second,
			PhaseTimeout: 5 * time.Minute,
		}
	}

	values, err := cfg.Resolver.ToResolverValues()
	if err != nil {
		return ResolverExecutionConfig{
			Timeout:      30 * time.Second,
			PhaseTimeout: 5 * time.Minute,
		}
	}

	return ResolverExecutionConfig{
		Timeout:        values.Timeout,
		PhaseTimeout:   values.PhaseTimeout,
		MaxConcurrency: values.MaxConcurrency,
		WarnValueSize:  values.WarnValueSize,
		MaxValueSize:   values.MaxValueSize,
		ValidateAll:    values.ValidateAll,
	}
}

// ---------------------------------------------------------------------------
// Action Execution
// ---------------------------------------------------------------------------

// ActionExecutionConfig holds action execution parameters decoupled from CLI types.
// This allows the MCP server and other consumers to configure action execution
// without constructing CLI-specific scaffolding (IOStreams, flag sets, etc.).
type ActionExecutionConfig struct {
	// DefaultTimeout is the default timeout per action execution.
	DefaultTimeout time.Duration `json:"defaultTimeout,omitempty" yaml:"defaultTimeout,omitempty" doc:"Default per-action execution timeout"`

	// GracePeriod is the cancellation grace period.
	GracePeriod time.Duration `json:"gracePeriod,omitempty" yaml:"gracePeriod,omitempty" doc:"Cancellation grace period"`

	// MaxConcurrency limits concurrent action execution (0=unlimited).
	MaxConcurrency int `json:"maxConcurrency,omitempty" yaml:"maxConcurrency,omitempty" doc:"Maximum concurrent actions" maximum:"1000"`

	// OutputDir is the target directory for action output. When set, providers
	// in action mode resolve relative paths against this directory instead of CWD.
	// An empty string means actions use CWD (backward-compatible default).
	OutputDir string `json:"outputDir,omitempty" yaml:"outputDir,omitempty" doc:"Target directory for action output" maxLength:"4096"`

	// TargetActions restricts execution to the named actions and their transitive
	// dependsOn dependencies. When empty, explicit actions are excluded unless
	// required as dependencies of non-explicit actions. Finally actions always run.
	TargetActions []string `json:"targetActions,omitempty" yaml:"targetActions,omitempty" doc:"Target action names to execute with their transitive dependencies" maxItems:"100"`

	// Cwd is the original working directory to expose as __cwd in action
	// expressions. When empty, the executor captures os.Getwd() at creation time.
	// Callers that change the working directory before creating the executor
	// (e.g., bundle extraction) should set this explicitly.
	Cwd string `json:"-" yaml:"-"`

	// ResolverContext optionally supplies resolver execution metadata so action
	// input snapshots mask CredentialBacked resolvers alongside sensitive: true ones.
	ResolverContext *resolver.Context `json:"-" yaml:"-"`

	// ExecutionData optionally supplies resolver execution metadata (__execution)
	// to action when conditions and provider inputs.
	ExecutionData map[string]any `json:"-" yaml:"-"`

	// ProgressCallback optionally receives action lifecycle events during execution.
	ProgressCallback action.ProgressCallback `json:"-" yaml:"-"`

	// IOStreams optionally supplies terminal streams for streaming action providers.
	IOStreams *provider.IOStreams `json:"-" yaml:"-"`
}

// ActionExecutionResult wraps the action executor result with additional metadata.
type ActionExecutionResult struct {
	// Result is the underlying action execution result.
	Result *action.ExecutionResult `json:"result" yaml:"result" doc:"Action execution result"`
}

// ActionExecutionError wraps an action execution failure while preserving any
// partial *action.ExecutionResult (failed/skipped action names, final status)
// for callers such as the solution provider running with propagateErrors: false.
type ActionExecutionError struct {
	// PartialResult holds the workflow execution summary if execution started.
	PartialResult *action.ExecutionResult
	// Err is the underlying validation or execution error.
	Err error
}

// Error implements error.
func (e *ActionExecutionError) Error() string {
	return fmt.Sprintf("action execution failed: %s", e.Err)
}

// Unwrap returns the underlying error.
func (e *ActionExecutionError) Unwrap() error {
	return e.Err
}

// Actions runs the action execution pipeline on the given solution.
// It accepts pre-resolved data from a prior resolver execution and a provider
// registry. When cfg.OutputDir is set, providers executing in action mode
// resolve relative paths against that directory instead of CWD.
//
// NOTE: This function performs real execution including filesystem changes
// (e.g. creating OutputDir). For dry-run semantics, callers should use
// dryrun.Generate instead — it builds the action graph and generates WhatIf
// descriptions without invoking providers or creating directories.
func Actions(
	ctx context.Context,
	sol *solution.Solution,
	resolverData map[string]any,
	registry ProviderGetter,
	cfg ActionExecutionConfig,
) (*ActionExecutionResult, error) {
	lgr := logger.FromContext(ctx)

	if !sol.Spec.HasWorkflow() {
		return nil, fmt.Errorf("solution %q has no workflow defined", sol.Metadata.Name)
	}

	// Validate the workflow
	if err := action.ValidateWorkflow(sol.Spec.Workflow, registry); err != nil {
		return nil, fmt.Errorf("workflow validation failed: %w", err)
	}

	// Filter workflow actions (excludes explicit actions on bare invocations, or
	// narrows to cfg.TargetActions plus transitive dependsOn closure).
	workflow, err := action.FilterWorkflowActions(sol.Spec.Workflow, cfg.TargetActions)
	if err != nil {
		return nil, err
	}

	funcBinder, err := sol.TemplateFuncBinder()
	if err != nil {
		return nil, fmt.Errorf("compiling spec.functions: %w", err)
	}

	// Attach solution metadata to the context.
	ctx = provider.WithSolutionMetadata(ctx, toSolutionMeta(sol))

	// Apply solution-level CEL cost limit if configured
	ctx = ApplySolutionCELCostLimit(ctx, sol)

	// Resolve the effective output directory: explicit cfg.OutputDir (--output-dir /
	// MCP output_dir / action.outputDir / API sandbox) > workflow.DefaultOutputDir > CWD.
	baseCwd := cfg.Cwd
	if baseCwd == "" {
		if wd, ok := provider.WorkingDirectoryFromContext(ctx); ok && wd != "" {
			baseCwd = wd
		} else if invDir, ok := provider.InvokingDirectoryFromContext(ctx); ok && invDir != "" {
			baseCwd = invDir
		}
	}
	sensitiveNames := SensitiveResolverNames(sol, cfg.ResolverContext)
	absDir, err := ResolveEffectiveOutputDir(ctx, cfg.OutputDir, sol, workflow, resolverData, baseCwd, false, sensitiveNames)
	if err != nil {
		return nil, err
	}
	if absDir != "" {
		ctx = provider.WithOutputDirectory(ctx, absDir)
	}

	// Build executor options from config
	executorOpts := []action.ExecutorOption{
		action.WithRegistry(registry),
		action.WithResolverData(resolverData),
		action.WithSensitiveResolvers(SensitiveResolverNames(sol, cfg.ResolverContext)),
	}
	if absDir != "" {
		executorOpts = append(executorOpts, action.WithOutputDir(absDir))
	}
	if cfg.DefaultTimeout > 0 {
		executorOpts = append(executorOpts, action.WithDefaultTimeout(cfg.DefaultTimeout))
	}
	if cfg.GracePeriod > 0 {
		executorOpts = append(executorOpts, action.WithGracePeriod(cfg.GracePeriod))
	}
	if cfg.MaxConcurrency > 0 {
		executorOpts = append(executorOpts, action.WithMaxConcurrency(cfg.MaxConcurrency))
	}
	if cfg.ExecutionData != nil {
		executorOpts = append(executorOpts, action.WithExecutionData(cfg.ExecutionData))
	}
	if cfg.ProgressCallback != nil {
		executorOpts = append(executorOpts, action.WithProgressCallback(cfg.ProgressCallback))
	}
	var flushStreams func() error
	if cfg.IOStreams != nil {
		var perActionOpt action.ExecutorOption
		perActionOpt, flushStreams = action.NewPerActionLineBufferedStreams(cfg.IOStreams)
		defer func() {
			if flushStreams != nil {
				_ = flushStreams()
			}
		}()
		executorOpts = append(executorOpts, action.WithIOStreams(cfg.IOStreams))
		if perActionOpt != nil {
			executorOpts = append(executorOpts, perActionOpt)
		}
	}
	if runmode.FromContext(ctx) == runmode.API {
		executorOpts = append(executorOpts, action.WithCwd(""))
	} else if cfg.Cwd != "" {
		executorOpts = append(executorOpts, action.WithCwd(cfg.Cwd))
	} else if cwd, ok := provider.WorkingDirectoryFromContext(ctx); ok && cwd != "" {
		executorOpts = append(executorOpts, action.WithCwd(cwd))
	} else if invDir, ok := provider.InvokingDirectoryFromContext(ctx); ok {
		executorOpts = append(executorOpts, action.WithCwd(invDir))
	}
	if sol.Spec.HasCalls() {
		executorOpts = append(executorOpts, action.WithCalls(sol.Spec.Calls))
	}
	if aliases := sol.PluginAliasMap(); len(aliases) > 0 {
		executorOpts = append(executorOpts, action.WithPluginAliases(aliases))
	}
	if funcBinder != nil {
		executorOpts = append(executorOpts, action.WithTemplateFuncBinder(funcBinder))
	}

	executor := action.NewExecutor(executorOpts...)

	if lgr != nil {
		lgr.V(1).Info("executing actions",
			"actionCount", len(workflow.Actions),
			"outputDir", absDir)
	}

	result, err := executor.Execute(ctx, workflow)
	if flushStreams != nil {
		if flushErr := flushStreams(); flushErr != nil {
			err = errors.Join(err, fmt.Errorf("flushing action output: %w", flushErr))
			if result != nil && result.FinalStatus != action.ExecutionCancelled {
				result.FinalStatus = action.ExecutionFailed
			}
		}
	}
	if err == nil && result != nil && result.FinalStatus == action.ExecutionCancelled && ctx.Err() != nil {
		err = ctx.Err()
	}
	if err != nil && (result == nil || result.FinalStatus != action.ExecutionPartialSuccess) {
		return nil, &ActionExecutionError{
			PartialResult: result,
			Err:           err,
		}
	}

	return &ActionExecutionResult{
		Result: result,
	}, nil
}

// ActionExecutionConfigFromContext creates an ActionExecutionConfig from the
// application config stored in context, providing sensible defaults.
func ActionExecutionConfigFromContext(ctx context.Context) ActionExecutionConfig {
	cfg := config.FromContext(ctx)
	if cfg == nil {
		return ActionExecutionConfig{
			DefaultTimeout: settings.DefaultActionTimeout,
			GracePeriod:    settings.DefaultGracePeriod,
		}
	}

	values, err := cfg.Action.ToActionValues()
	if err != nil {
		return ActionExecutionConfig{
			DefaultTimeout: settings.DefaultActionTimeout,
			GracePeriod:    settings.DefaultGracePeriod,
		}
	}

	return ActionExecutionConfig{
		DefaultTimeout: values.DefaultTimeout,
		GracePeriod:    values.GracePeriod,
		MaxConcurrency: values.MaxConcurrency,
		OutputDir:      values.OutputDir,
	}
}

// ---------------------------------------------------------------------------
// Adapter: action.RegistryInterface
// ---------------------------------------------------------------------------

// toSolutionMeta converts a solution's metadata into the provider-package SolutionMeta type.
func toSolutionMeta(sol *solution.Solution) *provider.SolutionMeta {
	meta := &provider.SolutionMeta{
		Name:        sol.Metadata.Name,
		DisplayName: sol.Metadata.DisplayName,
		Description: sol.Metadata.Description,
		Category:    sol.Metadata.Category,
		Tags:        sol.Metadata.Tags,
		Source:      sol.Provenance(),
	}
	if sol.Metadata.Version != nil {
		meta.Version = sol.Metadata.Version.String()
	}
	return meta
}

// ApplySolutionCELCostLimit injects the solution's CEL cost limit into the context
// if the solution defines one. The effective limit is min(solutionLimit, globalLimit, parentLimit)
// so that solutions cannot raise the limit above the operator-configured global default
// or an enclosing parent solution's limit.
// When global limiting is disabled (globalLimit == 0), solution overrides are ignored.
func ApplySolutionCELCostLimit(ctx context.Context, sol *solution.Solution) context.Context {
	if sol.Spec.Options == nil || sol.Spec.Options.CEL == nil || sol.Spec.Options.CEL.CostLimit == nil {
		return ctx
	}

	solutionLimit := *sol.Spec.Options.CEL.CostLimit
	if solutionLimit == 0 {
		return ctx
	}

	globalLimit := celexp.GetDefaultCostLimit()
	if globalLimit == 0 {
		// Global limiting is disabled; don't let a solution impose one.
		return ctx
	}

	effectiveLimit := solutionLimit
	if solutionLimit > globalLimit {
		effectiveLimit = globalLimit
	}
	if parentLimit, ok := celexp.CostLimitFromContext(ctx); ok && parentLimit > 0 && effectiveLimit > parentLimit {
		effectiveLimit = parentLimit
	}

	lgr := logger.FromContext(ctx)
	lgr.V(1).Info("applying solution-level CEL cost limit",
		"solutionLimit", solutionLimit,
		"globalLimit", globalLimit,
		"effectiveLimit", effectiveLimit,
	)

	return celexp.ContextWithCostLimit(ctx, effectiveLimit)
}
