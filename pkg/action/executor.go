// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package action

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"reflect"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/oakwood-commons/scafctl/pkg/call"
	"github.com/oakwood-commons/scafctl/pkg/celexp"
	"github.com/oakwood-commons/scafctl/pkg/fingerprint"
	"github.com/oakwood-commons/scafctl/pkg/logger"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/redact"
	"github.com/oakwood-commons/scafctl/pkg/runmode"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/spec"
	"github.com/oakwood-commons/scafctl/pkg/telemetry"
	"github.com/oakwood-commons/scafctl/pkg/terminal/output"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
)

// Executor runs actions in dependency order with support for parallel execution,
// retry, timeout, and error handling.
type Executor struct {
	// registry provides access to action providers
	registry RegistryInterface

	// resolverData contains resolved data from the resolver phase
	resolverData map[string]any

	// executionData contains resolver execution metadata (phases, timing, providers).
	// When set, it is injected as __execution into action when conditions and inputs,
	// allowing actions to inspect how resolvers ran (status, duration, phase, etc.).
	executionData map[string]any

	// actionContext manages the __actions namespace
	actionContext *Context

	// progressCallback receives execution events
	progressCallback ProgressCallback

	// activeProgress is the mutex-synchronized wrapper around progressCallback
	// initialized at the start of Execute and shared with nested executors.
	activeProgress ProgressCallback

	// maxConcurrency limits parallel action execution (0 = unlimited)
	maxConcurrency int

	// gracePeriod is how long to wait for running actions during cancellation
	gracePeriod time.Duration

	// defaultTimeout is the default timeout for actions without a specific timeout
	defaultTimeout time.Duration

	// workflowResultSchemaMode is the workflow-level default for result schema validation
	workflowResultSchemaMode ResultSchemaMode

	// ioStreams provides terminal IO for providers that support streaming output.
	// When set, providers can write output directly to the terminal in real-time.
	ioStreams *provider.IOStreams

	// activeIOStreams holds the mutex-synchronized wrapper around ioStreams
	// initialized at the start of Execute and cleared on Reset.
	activeIOStreams *provider.IOStreams

	// perActionStreams optionally supplies isolated IOStreams per action name
	// (e.g., bounded ring buffers under interactive TUI mode). When set and
	// returning non-nil for an action, it takes precedence over ioStreams.
	perActionStreams func(actionName string) *provider.IOStreams

	// cwd is the original working directory captured at executor creation time.
	// Exposed as __cwd in action expressions for referencing the original CWD.
	cwd string

	// outputDir is the effective target output directory for action execution.
	// Exposed as __outputDir in action and output expressions (empty in runmode.API).
	outputDir string

	// fingerprintChecker evaluates source/generates file hashes for up-to-date checks.
	// When nil, fingerprint-based skipping is disabled.
	fingerprintChecker *fingerprint.Checker

	// noCache disables fingerprint-based up-to-date checks when true.
	noCache bool

	// calls holds reusable call definitions invoked by actions via call + args.
	calls map[string]*spec.Call

	// dedupMemo is a per-run memo for opt-in call de-duplication.
	dedupMemo *call.Memo

	// templateFuncBinder holds the solution's author-defined template helper
	// functions (spec.functions), injected into provider context so templates
	// rendered by actions can invoke them.
	templateFuncBinder provider.TemplateFuncBinder

	// sensitiveResolvers lists resolver names marked sensitive: true or backed
	// by credentials so ActionResult.Inputs and coercion errors mask them
	// regardless of value length or coerced scalar type.
	sensitiveResolvers map[string]bool

	// pluginAliases maps solution-local plugin names (bundle.plugins[].name) to
	// canonical catalog artifact names when descriptors are not loaded.
	pluginAliases map[string]string

	// Per-run workflow.env caches populated lazily at most once per Execute call.
	runCtx             context.Context
	liveEnvMu          sync.Mutex
	liveEnvDone        bool
	liveWorkflowEnv    map[string]any
	liveWorkflowEnvErr error
	fpEnvOnce          sync.Once
	fpWorkflowEnv      map[string]any
	fpWorkflowEnvErr   error
}

// ExecutorOption configures the executor.
type ExecutorOption func(*Executor)

// WithRegistry sets the provider registry for the executor.
func WithRegistry(registry RegistryInterface) ExecutorOption {
	return func(e *Executor) {
		e.registry = registry
	}
}

// WithResolverData sets the resolver data for input resolution.
func WithResolverData(data map[string]any) ExecutorOption {
	return func(e *Executor) {
		e.resolverData = data
	}
}

// WithExecutionData sets the resolver execution metadata for action contexts.
// When set, the data is injected as __execution into action when conditions and
// provider inputs, allowing actions to read resolver status, duration, and phase.
func WithExecutionData(data map[string]any) ExecutorOption {
	return func(e *Executor) {
		e.executionData = data
	}
}

// WithProgressCallback sets the progress callback for execution events.
func WithProgressCallback(callback ProgressCallback) ExecutorOption {
	return func(e *Executor) {
		e.progressCallback = callback
	}
}

// WithMaxConcurrency limits the number of parallel actions.
// Set to 0 for unlimited concurrency.
func WithMaxConcurrency(n int) ExecutorOption {
	return func(e *Executor) {
		e.maxConcurrency = n
	}
}

// WithGracePeriod sets how long to wait for running actions during cancellation.
func WithGracePeriod(d time.Duration) ExecutorOption {
	return func(e *Executor) {
		e.gracePeriod = d
	}
}

// WithDefaultTimeout sets the default timeout for actions.
func WithDefaultTimeout(d time.Duration) ExecutorOption {
	return func(e *Executor) {
		e.defaultTimeout = d
	}
}

// WithIOStreams sets the terminal IO streams for provider output streaming.
// When set, providers that support streaming (e.g., exec, message) can write
// output directly to the terminal in real-time. All actions share the same
// raw streams; use the message provider for structured terminal output.
func WithIOStreams(streams *provider.IOStreams) ExecutorOption {
	return func(e *Executor) {
		e.ioStreams = streams
	}
}

// WithPerActionStreams sets a factory that supplies isolated IOStreams per
// action name during execution (for example, bounded capture buffers under
// interactive TUI mode so raw output never corrupts the alt-screen terminal).
// When the factory returns a non-nil *provider.IOStreams for an action, it
// takes precedence over WithIOStreams for that action and its child workflows.
func WithPerActionStreams(fn func(actionName string) *provider.IOStreams) ExecutorOption {
	return func(e *Executor) {
		e.perActionStreams = fn
	}
}

// NewPerActionLineBufferedStreams allocates per-action (and per-forEach
// iteration) line-buffered IOStreams backed by base, returning an
// ExecutorOption and a FlushAll cleanup function. Complete newline-terminated
// lines flush atomically without sub-line interleaving across concurrent actions.
func NewPerActionLineBufferedStreams(base *provider.IOStreams) (ExecutorOption, func() error) {
	if base == nil {
		return nil, func() error { return nil }
	}
	group := output.NewLineStreamGroup(base.Out, base.ErrOut)
	opt := WithPerActionStreams(func(actionName string) *provider.IOStreams {
		outW, errW := group.StreamsFor(actionName)
		if outW == nil && errW == nil {
			return nil
		}
		return &provider.IOStreams{
			Out:    outW,
			ErrOut: errW,
		}
	})
	return opt, group.FlushAll
}

// WithCwd sets the original working directory for the executor.
// This is exposed as __cwd in action expressions.
func WithCwd(cwd string) ExecutorOption {
	return func(e *Executor) {
		e.cwd = cwd
	}
}

// WithOutputDir sets the effective output directory exposed as __outputDir in
// action and workflow output expressions. When unset, __outputDir falls back to
// provider.OutputDirectoryFromContext(ctx) or cwd (and is always empty in runmode.API).
func WithOutputDir(outputDir string) ExecutorOption {
	return func(e *Executor) {
		e.outputDir = outputDir
	}
}

// WithFingerprintChecker sets the fingerprint checker for up-to-date detection.
// When set, actions with sources/generates fields are checked for staleness.
func WithFingerprintChecker(checker *fingerprint.Checker) ExecutorOption {
	return func(e *Executor) {
		e.fingerprintChecker = checker
	}
}

// WithNoCache disables fingerprint-based up-to-date checks.
// All actions will execute regardless of fingerprint state.
func WithNoCache(noCache bool) ExecutorOption {
	return func(e *Executor) {
		e.noCache = noCache
	}
}

// WithCalls sets the reusable call definitions available to actions that invoke
// providers via call + args.
func WithCalls(calls map[string]*spec.Call) ExecutorOption {
	return func(e *Executor) {
		e.calls = calls
	}
}

// WithTemplateFuncBinder sets the solution's author-defined template helper
// functions (spec.functions) so templates rendered by actions can invoke them
// as {{ name arg... }}. A nil binder is a no-op.
func WithTemplateFuncBinder(binder provider.TemplateFuncBinder) ExecutorOption {
	return func(e *Executor) {
		e.templateFuncBinder = binder
	}
}

// WithPluginAliases sets the solution-local plugin alias map (local name ->
// canonical artifact name) used when checking workflow.env eligibility before
// plugin descriptors are loaded.
func WithPluginAliases(aliases map[string]string) ExecutorOption {
	return func(e *Executor) {
		if len(aliases) == 0 {
			return
		}
		e.pluginAliases = maps.Clone(aliases)
	}
}

// NewExecutor creates a new action executor with the given options.
// It captures the current working directory at creation time for use as __cwd
// in action expressions.
func NewExecutor(opts ...ExecutorOption) *Executor {
	cwd, _ := os.Getwd()

	e := &Executor{
		actionContext:  NewContext(),
		gracePeriod:    settings.DefaultGracePeriod,
		defaultTimeout: settings.DefaultActionTimeout,
		cwd:            cwd,
		dedupMemo:      call.NewMemo(),
	}

	for _, opt := range opts {
		opt(e)
	}

	return e
}

// ConfigInput holds the configuration values for action executor initialization.
// This mirrors config.ActionConfig but avoids circular dependencies.
type ConfigInput struct {
	// DefaultTimeout is the default timeout per action execution
	DefaultTimeout time.Duration `json:"defaultTimeout" yaml:"defaultTimeout" doc:"Default timeout per action execution"`
	// GracePeriod is the cancellation grace period
	GracePeriod time.Duration `json:"gracePeriod" yaml:"gracePeriod" doc:"Cancellation grace period"`
	// MaxConcurrency is the max concurrent actions (0 = unlimited)
	MaxConcurrency int `json:"maxConcurrency" yaml:"maxConcurrency" doc:"Maximum concurrent actions (0 = unlimited)" maximum:"1000" example:"5"`
}

// OptionsFromAppConfig creates executor options from app configuration.
// CLI flags can override these defaults using the returned executor options.
//
// Example:
//
//	cfg := action.ActionConfigInput{
//	    DefaultTimeout: 5 * time.Minute,
//	    GracePeriod:    30 * time.Second,
//	    MaxConcurrency: 0,
//	}
//	opts := action.OptionsFromAppConfig(cfg)
//	executor := action.NewExecutor(opts...)
func OptionsFromAppConfig(cfg ConfigInput) []ExecutorOption {
	var opts []ExecutorOption

	if cfg.DefaultTimeout > 0 {
		opts = append(opts, WithDefaultTimeout(cfg.DefaultTimeout))
	}
	if cfg.GracePeriod > 0 {
		opts = append(opts, WithGracePeriod(cfg.GracePeriod))
	}
	if cfg.MaxConcurrency > 0 {
		opts = append(opts, WithMaxConcurrency(cfg.MaxConcurrency))
	}

	return opts
}

// ProgressCallback receives execution events for progress reporting.
// It composes ActionObserver, PhaseObserver, and RetryObserver for full
// lifecycle coverage. New code should prefer accepting the narrower
// observer interface(s) it actually needs.
type ProgressCallback interface {
	Observer
	PhaseObserver
	RetryObserver
}

// OutputResult holds the evaluated result of a single declared workflow output.
type OutputResult struct {
	// Value is the evaluated output value (nil when a referenced action did not succeed).
	Value any `json:"value" yaml:"value" doc:"Evaluated output value"`

	// Description is the declared output description, if any.
	Description string `json:"description,omitempty" yaml:"description,omitempty" doc:"Human-readable description of the output" maxLength:"500" example:"URL of the deployed application"`

	// Sensitive indicates whether the output is marked sensitive.
	Sensitive bool `json:"sensitive,omitempty" yaml:"sensitive,omitempty" doc:"Whether the output value is sensitive"`

	// Warning holds a non-fatal diagnostic message when a referenced action did not succeed.
	Warning string `json:"warning,omitempty" yaml:"warning,omitempty" doc:"Warning message when a referenced action did not succeed" maxLength:"1024" example:"output \"url\" set to null because referenced action(s) did not succeed: deploy (failed)"`
}

// ExecutionResult contains the final execution state.
type ExecutionResult struct {
	// Actions contains results for all executed actions
	Actions map[string]*ActionResult `json:"actions" yaml:"actions" doc:"Results for all actions"`

	// Outputs contains evaluated workflow outputs keyed by output name.
	Outputs map[string]OutputResult `json:"outputs,omitempty" yaml:"outputs,omitempty" doc:"Evaluated workflow outputs"`

	// FinalStatus is the overall execution status
	FinalStatus ExecutionStatus `json:"finalStatus" yaml:"finalStatus" doc:"Overall execution status"`

	// StartTime is when execution began
	StartTime time.Time `json:"startTime" yaml:"startTime" doc:"Execution start time"`

	// EndTime is when execution completed
	EndTime time.Time `json:"endTime" yaml:"endTime" doc:"Execution end time"`

	// FailedActions contains names of actions that failed
	FailedActions []string `json:"failedActions,omitempty" yaml:"failedActions,omitempty" doc:"Names of failed actions"`

	// SkippedActions contains names of actions that were skipped
	SkippedActions []string `json:"skippedActions,omitempty" yaml:"skippedActions,omitempty" doc:"Names of skipped actions"`

	// Graph retains the expanded action dependency graph used for execution so
	// downstream renderers (such as -o graph) preserve phase and edge topology.
	Graph *Graph `json:"-" yaml:"-"`
}

// Duration returns the total execution duration.
func (r *ExecutionResult) Duration() time.Duration {
	return r.EndTime.Sub(r.StartTime)
}

// ExecutionStatus represents the overall execution status.
type ExecutionStatus string

const (
	// ExecutionSucceeded means all actions completed successfully.
	ExecutionSucceeded ExecutionStatus = "succeeded"

	// ExecutionFailed means one or more actions failed.
	ExecutionFailed ExecutionStatus = "failed"

	// ExecutionCancelled means execution was cancelled.
	ExecutionCancelled ExecutionStatus = "cancelled"

	// ExecutionPartialSuccess means some actions succeeded with onError:continue.
	ExecutionPartialSuccess ExecutionStatus = "partial-success"
)

// Execute runs the workflow actions in dependency order.
// It executes main actions first, then always runs finally actions regardless of failures.
func (e *Executor) Execute(ctx context.Context, w *Workflow) (*ExecutionResult, error) {
	if w == nil {
		return nil, fmt.Errorf("workflow cannot be nil")
	}

	// Store workflow-level result schema mode for use during action execution
	e.workflowResultSchemaMode = w.ResultSchemaMode

	// Reset the opt-in de-duplication memo and workflow.env caches at the start of each run.
	e.dedupMemo = call.NewMemo()
	e.liveEnvDone = false
	e.liveWorkflowEnv = nil
	e.liveWorkflowEnvErr = nil
	e.fpEnvOnce = sync.Once{}
	e.fpWorkflowEnv = nil
	e.fpWorkflowEnvErr = nil

	// Wrap progressCallback in a single mutex-serialized adapter so parent and
	// nested sub-solution executors never race on unsynchronized observers.
	e.activeProgress = SynchronizeProgressCallback(e.progressCallback)

	// Wrap ioStreams writers in mutex-synchronized adapters so concurrent
	// actions streaming or flushing buffered output never race.
	e.activeIOStreams = synchronizeIOStreams(e.ioStreams)

	inheritedCfg := InheritedExecutorConfig{
		DefaultTimeout:   e.defaultTimeout,
		GracePeriod:      e.gracePeriod,
		MaxConcurrency:   e.maxConcurrency,
		ProgressCallback: e.activeProgress,
		IOStreams:        e.activeIOStreams,
		Cwd:              e.cwd,
	}
	ctx = WithInheritedExecutorConfig(ctx, inheritedCfg)

	// Ensure a run-scoped secret redaction tracker is present in ctx.
	runTracker := redact.FromContext(ctx)
	if runTracker == nil {
		runTracker = redact.NewTracker()
		ctx = redact.WithTracker(ctx, runTracker)
	}

	// Attach author-defined template functions once for the full workflow
	// execution so graph building, action inputs, and workflow.outputs templates
	// can all invoke declared spec.functions helpers.
	if e.templateFuncBinder != nil {
		ctx = provider.WithTemplateFuncBinder(ctx, e.templateFuncBinder)
	}

	// Create a span for the full workflow execution.
	ctx, span := telemetry.Tracer(telemetry.TracerAction).Start(ctx, "action.Execute",
		trace.WithAttributes(attribute.Int("action.count", len(w.Actions))),
	)
	defer span.End()

	e.runCtx = ctx
	defer func() {
		e.runCtx = nil
	}()

	result := &ExecutionResult{
		Actions:   make(map[string]*ActionResult),
		StartTime: time.Now(),
	}

	defer func() {
		result.EndTime = time.Now()
	}()

	// Build the action graph
	graph, err := BuildGraph(ctx, w, e.resolverData, &BuildGraphOptions{
		Registry:      e.registry,
		Calls:         e.calls,
		PluginAliases: e.pluginAliases,
	})
	if err != nil {
		err = runTracker.RedactError(err)
		result.FinalStatus = ExecutionFailed
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return result, fmt.Errorf("failed to build action graph: %w", err)
	}
	result.Graph = graph

	// Execute main actions
	mainErr := e.executePhases(ctx, graph, graph.ExecutionOrder, false)

	// Always execute finally section, regardless of main errors
	var finallyErr error
	if len(graph.FinallyOrder) > 0 {
		if cb := e.progress(); cb != nil {
			cb.OnFinallyStart()
		}

		// Create a context for finally that ignores parent cancellation while
		// preserving all runtime values (loader, registry, ancestor stack, redaction tracker).
		finallyCtx := ctx
		if ctx.Err() != nil {
			finallyCtx = context.WithoutCancel(ctx)
		}

		finallyErr = e.executePhases(finallyCtx, graph, graph.FinallyOrder, true)

		if cb := e.progress(); cb != nil {
			cb.OnFinallyComplete()
		}
	}

	// Collect results from context
	for name := range graph.Actions {
		if ar, ok := e.actionContext.GetResult(name); ok {
			result.Actions[name] = ar
			switch ar.Status {
			case StatusFailed, StatusTimeout:
				result.FailedActions = append(result.FailedActions, name)
			case StatusSkipped:
				result.SkippedActions = append(result.SkippedActions, name)
			case StatusPending, StatusRunning, StatusSucceeded, StatusCancelled:
				// No action needed for these statuses
			}
		}
	}

	// Evaluate workflow outputs after all actions (including finally) complete,
	// even when main or finally actions failed.
	sensitiveOutputVals, outputErr := e.evaluateOutputs(ctx, w, graph, result)

	if len(sensitiveOutputVals) > 0 || (runTracker != nil && runTracker.Count() > 0) {
		if mainErr != nil {
			mainErr = redact.DisplayError(mainErr, sensitiveOutputVals, runTracker)
		}
		if finallyErr != nil {
			finallyErr = redact.DisplayError(finallyErr, sensitiveOutputVals, runTracker)
		}
	}

	// Determine final status
	result.FinalStatus = e.determineFinalStatus(ctx, mainErr, finallyErr, result)
	if outputErr != nil && result.FinalStatus != ExecutionCancelled {
		result.FinalStatus = ExecutionFailed
	}

	if result.FinalStatus == ExecutionFailed {
		var errs []error
		if mainErr != nil {
			errs = append(errs, mainErr)
		}
		if finallyErr != nil {
			errs = append(errs, finallyErr)
		}
		if outputErr != nil {
			errs = append(errs, outputErr)
		}
		if len(errs) == 1 {
			return result, errs[0]
		}
		if len(errs) > 1 {
			return result, errors.Join(errs...)
		}
	}

	return result, nil
}

// evaluateOutputs evaluates declared workflow.outputs once after all regular
// and finally actions complete. Outputs referencing actions that did not
// succeed evaluate to nil with a warning; genuine expression/template errors
// fail the run. Sensitive output values are tracked on the context redaction
// tracker while remaining intact in result.Outputs for in-memory consumers
// such as parent workflows; non-sensitive outputs, warnings, errors, and
// result.Actions are retroactively scrubbed against all sensitive output values.
func (e *Executor) evaluateOutputs(ctx context.Context, w *Workflow, graph *Graph, result *ExecutionResult) ([]any, error) {
	if w == nil || len(w.Outputs) == 0 {
		return nil, nil
	}

	evalCtx := ctx
	if evalCtx.Err() != nil {
		grace := e.gracePeriod
		if grace <= 0 {
			grace = settings.DefaultGracePeriod
		}
		var cancel context.CancelFunc
		evalCtx, cancel = context.WithTimeout(context.WithoutCancel(evalCtx), grace)
		defer cancel()
	}

	var graphAliases map[string]string
	if graph != nil {
		graphAliases = graph.AliasMap
	}
	fullAliasMap := w.EffectiveAliasMap()
	for alias, canonical := range graphAliases {
		if fullAliasMap == nil {
			fullAliasMap = make(map[string]string, len(graphAliases))
		}
		fullAliasMap[alias] = canonical
	}

	additionalVars := e.buildAdditionalVarsWithContext(evalCtx, graphAliases)
	e.synthesizeForEachBaseNamespaceEntries(w, graph, additionalVars)

	var childMask *childSecretMask
	if e.actionContext != nil {
		if sensKeys := e.actionContext.GetSensitiveOutputKeys(); len(sensKeys) > 0 {
			childMask = &childSecretMask{
				keysByAction: sensKeys,
				aliasMap:     fullAliasMap,
			}
		}
	}

	runTracker := redact.FromContext(evalCtx)
	lgr := logger.FromContext(evalCtx)

	names := make([]string, 0, len(w.Outputs))
	for name := range w.Outputs {
		names = append(names, name)
	}
	sort.Strings(names)

	result.Outputs = make(map[string]OutputResult, len(w.Outputs))
	var (
		evalErrs      []error
		sensitiveVals []any
	)

	for _, name := range names {
		outDef := w.Outputs[name]
		if outDef == nil || outDef.Value == nil {
			continue
		}

		if nonSucceeded := e.nonSucceededReferencedActions(outDef.Value, w, graph, fullAliasMap); len(nonSucceeded) > 0 {
			warning := fmt.Sprintf("output %q set to null because referenced action(s) did not succeed: %s", name, strings.Join(nonSucceeded, ", "))
			lgr.V(0).Info("workflow output evaluated to null due to non-succeeded action reference",
				"output", name,
				"warning", warning,
			)
			result.Outputs[name] = OutputResult{
				Value:       nil,
				Description: outDef.Description,
				Sensitive:   outDef.Sensitive,
				Warning:     warning,
			}
			continue
		}

		outCtx := evalCtx
		var childTracker *redact.Tracker
		if runTracker != nil {
			childTracker = redact.NewChildTracker(runTracker)
			outCtx = redact.WithTracker(evalCtx, childTracker)
		}

		val, err := evaluateValueRefWithActionVars(outCtx, outDef.Value, e.resolverData, additionalVars, nil)
		if err != nil {
			evalErrs = append(evalErrs, fmt.Errorf("workflow output %q: %w", name, err))
			continue
		}

		effectiveSensitive := outDef.Sensitive ||
			(childTracker != nil && childTracker.HadCredential()) ||
			valueRefIsSecretWithChildOutputs(outDef.Value, e.sensitiveResolvers, nil, childMask)

		if effectiveSensitive && val != nil {
			if runTracker != nil {
				runTracker.TrackDisplayValues([]any{val})
			}
			sensitiveVals = append(sensitiveVals, val)
		}

		result.Outputs[name] = OutputResult{
			Value:       val,
			Description: outDef.Description,
			Sensitive:   effectiveSensitive,
		}
	}

	// Scrub non-sensitive outputs, warnings, evaluation errors, and action
	// snapshots after all outputs have been evaluated so alphabetical order
	// never leaks a later sensitive output into an earlier error or action entry.
	hasSecrets := len(sensitiveVals) > 0 || (runTracker != nil && runTracker.Count() > 0)
	if hasSecrets {
		for _, name := range names {
			out, ok := result.Outputs[name]
			if !ok {
				continue
			}
			changed := false
			if !out.Sensitive && out.Value != nil {
				out.Value = redact.DisplayAny(out.Value, sensitiveVals, runTracker)
				changed = true
			}
			if out.Warning != "" {
				out.Warning = redact.DisplayError(errors.New(out.Warning), sensitiveVals, runTracker).Error()
				changed = true
			}
			if changed {
				result.Outputs[name] = out
			}
		}

		if len(sensitiveVals) > 0 {
			for actName, ar := range result.Actions {
				if ar == nil {
					continue
				}
				cp := *ar
				if ar.Results != nil {
					cp.Results = redact.DisplayAny(ar.Results, sensitiveVals, runTracker)
				}
				if ar.Inputs != nil {
					if m, ok := redact.DisplayAny(ar.Inputs, sensitiveVals, runTracker).(map[string]any); ok {
						cp.Inputs = m
					}
				}
				if ar.Error != "" {
					cp.Error = redact.DisplayError(errors.New(ar.Error), sensitiveVals, runTracker).Error()
				}
				result.Actions[actName] = &cp
			}
		}

		for i, err := range evalErrs {
			evalErrs[i] = redact.DisplayError(err, sensitiveVals, runTracker)
		}
	}

	if len(evalErrs) > 0 {
		return sensitiveVals, errors.Join(evalErrs...)
	}
	return sensitiveVals, nil
}

type forEachIterEntry struct {
	name  string
	index int
}

// forEachIterationsForBase returns all expanded forEach action entries for
// baseName sorted numerically by ForEachMetadata.Index.
func forEachIterationsForBase(graph *Graph, baseName string) []forEachIterEntry {
	if graph == nil {
		return nil
	}
	var entries []forEachIterEntry
	for expName, ea := range graph.Actions {
		if ea != nil && ea.ForEachMetadata != nil && ea.ForEachMetadata.ExpandedFrom == baseName {
			entries = append(entries, forEachIterEntry{
				name:  expName,
				index: ea.ForEachMetadata.Index,
			})
		}
	}
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].index != entries[j].index {
			return entries[i].index < entries[j].index
		}
		return entries[i].name < entries[j].name
	})
	return entries
}

// synthesizeForEachBaseNamespaceEntries populates aggregated __actions.<base>
// (and alias) entries in additionalVars for workflow forEach actions so
// workflow.outputs referencing a forEach base name or alias resolve an ordered
// results slice (including [] for a 0-item loop).
func (e *Executor) synthesizeForEachBaseNamespaceEntries(w *Workflow, graph *Graph, additionalVars map[string]any) {
	if w == nil || additionalVars == nil {
		return
	}
	namespace, ok := additionalVars[celexp.VarActions].(map[string]any)
	if !ok {
		return
	}
	for _, section := range []map[string]*Action{w.Actions, w.Finally} {
		for baseName, act := range section {
			if act == nil || act.ForEach == nil {
				continue
			}
			if _, exists := namespace[baseName]; exists {
				continue
			}
			iters := forEachIterationsForBase(graph, baseName)
			iterResults := make([]any, 0, len(iters))
			for _, it := range iters {
				if entry, ok := namespace[it.name].(map[string]any); ok {
					iterResults = append(iterResults, entry["results"])
				}
			}
			agg := map[string]any{
				"results": iterResults,
				"status":  string(StatusSucceeded),
			}
			namespace[baseName] = agg
			if act.Alias != "" {
				additionalVars[act.Alias] = agg
			}
		}
	}
}

// nonSucceededReferencedActions returns sorted human-readable descriptions
// ("<name> (<status>)") for every action referenced by vr (via __actions,
// Go template index .__actions, or top-level action aliases) that did not
// complete with StatusSucceeded.
func (e *Executor) nonSucceededReferencedActions(vr *spec.ValueRef, w *Workflow, graph *Graph, fullAliasMap map[string]string) []string {
	if vr == nil {
		return nil
	}

	sortedRefs := ExtractOutputActionRefs(vr, fullAliasMap)
	if len(sortedRefs) == 0 {
		return nil
	}

	var nonSucceeded []string
	for _, actName := range sortedRefs {
		if ar, ok := e.actionContext.GetResult(actName); ok {
			if !ar.Status.IsSuccess() {
				nonSucceeded = append(nonSucceeded, fmt.Sprintf("%s (%s)", actName, ar.Status))
			}
			continue
		}

		// If actName is the base name of an expanded forEach action, inspect its
		// expanded iterations in numeric index order.
		iters := forEachIterationsForBase(graph, actName)
		if len(iters) > 0 {
			for _, iter := range iters {
				if ar, ok := e.actionContext.GetResult(iter.name); ok {
					if !ar.Status.IsSuccess() {
						nonSucceeded = append(nonSucceeded, fmt.Sprintf("%s (%s)", iter.name, ar.Status))
					}
				} else {
					nonSucceeded = append(nonSucceeded, fmt.Sprintf("%s (not-run)", iter.name))
				}
			}
			continue
		}

		// A non-filtered forEach action (in actions or finally) whose `in` evaluated
		// to an empty slice expands to zero iterations and is a valid empty completion.
		if w != nil {
			if act, exists := w.Actions[actName]; exists && act != nil && act.ForEach != nil {
				continue
			}
			if act, exists := w.Finally[actName]; exists && act != nil && act.ForEach != nil {
				continue
			}
		}

		nonSucceeded = append(nonSucceeded, fmt.Sprintf("%s (not-run)", actName))
	}

	return nonSucceeded
}

// executePhases executes actions phase by phase with parallel execution within each phase.
func (e *Executor) executePhases(ctx context.Context, graph *Graph, phases [][]string, isFinally bool) error {
	cb := e.progress()
	for phaseNum, phase := range phases {
		if ctx.Err() != nil {
			// Mark remaining actions as cancelled
			for _, name := range phase {
				e.actionContext.MarkCancelled(name)
				if cb != nil {
					cb.OnActionCancelled(name)
				}
			}
			return ctx.Err()
		}

		if cb != nil && !isFinally {
			cb.OnPhaseStart(phaseNum, phase)
		}

		err := e.executePhase(ctx, graph, phase)

		if cb != nil && !isFinally {
			cb.OnPhaseComplete(phaseNum)
		}

		if err != nil {
			// Check if we should continue despite errors
			allContinue := true
			for _, name := range phase {
				action := graph.Actions[name]
				if action == nil {
					continue
				}
				var actionErr error
				attempts := 1
				if ar, ok := e.actionContext.GetResult(name); ok && ar.Error != "" {
					actionErr = errors.New(ar.Error)
					if ar.Attempts > 0 {
						attempts = ar.Attempts
					}
				}
				// Only consult continueOnError for actions that actually failed.
				// A successful action must not gate workflow continuation, and
				// evaluating a continueOnError expression that references __error
				// would fail with an undefined-variable error.
				if actionErr == nil {
					continue
				}
				// Reuse the action's recorded attempt count (and its configured
				// maxAttempts) so this re-check matches the decision executeAction
				// already made, including expressions that read __error.attempt.
				maxAttempts := NewRetryExecutor(action.Retry).MaxAttempts()
				cont, decideErr := e.actionShouldContinue(ctx, action, actionErr, attempts, maxAttempts)
				if decideErr != nil || !cont {
					allContinue = false
					break
				}
			}

			if !allContinue {
				// Mark all actions in subsequent phases as skipped due to dependency failure
				for _, remainingPhase := range phases[phaseNum+1:] {
					for _, name := range remainingPhase {
						e.actionContext.MarkSkipped(name, SkipReasonDependencyFailed)
						if cb != nil {
							cb.OnActionSkipped(name, string(SkipReasonDependencyFailed))
						}
					}
				}
				return err
			}
		}
	}

	return nil
}

// actionShouldContinue reports whether a failed action should allow the workflow
// to continue. The effective continue-on-error policy is resolved by
// effectiveOnErrorPolicy: for forEach iterations the loop-level
// forEach.continueOnError/onError take precedence; otherwise the action-level
// fields apply. When the policy is a CEL expression it is evaluated with the
// structured error bound as __error (carrying the real attempt/maxAttempts) and,
// for forEach iterations, the iteration variables (__item/__index plus any
// configured aliases). A truthy result continues the workflow.
func (e *Executor) actionShouldContinue(ctx context.Context, action *ExpandedAction, actionErr error, attempt, maxAttempts int) (bool, error) {
	cond, fallback := effectiveOnErrorPolicy(action)
	if cond != nil && cond.Expr != nil {
		additionalVars := e.continueOnErrorVars(ctx, action, actionErr, attempt, maxAttempts)
		result, evalErr := celexp.EvaluateExpression(ctx, string(*cond.Expr), e.resolverData, additionalVars)
		if evalErr != nil {
			return false, fmt.Errorf("continueOnError condition evaluation failed: %w", evalErr)
		}
		cont, ok := result.(bool)
		if !ok {
			return false, fmt.Errorf("continueOnError condition must evaluate to boolean, got %T", result)
		}
		return cont, nil
	}
	return fallback.OrDefault() == spec.OnErrorContinue, nil
}

// effectiveOnErrorPolicy resolves the continue-on-error condition and deprecated
// onError fallback that govern a failed action. For a forEach iteration the
// loop-level policy wins when the forEach clause sets either continueOnError or
// the deprecated onError, because the user attached the error policy to the
// loop; it falls back to the action-level fields only when the loop specifies
// neither. For a non-forEach action the action-level fields always apply.
func effectiveOnErrorPolicy(action *ExpandedAction) (*spec.Condition, spec.OnErrorBehavior) {
	if action.IsForEachIteration() && action.ForEach != nil {
		fe := action.ForEach
		//nolint:staticcheck // deprecated onError still supported for back-compat
		if (fe.ContinueOnError != nil && fe.ContinueOnError.Expr != nil) || fe.OnError != "" {
			//nolint:staticcheck // deprecated onError still supported for back-compat
			return fe.ContinueOnError, fe.OnError
		}
	}
	//nolint:staticcheck // deprecated onError still supported for back-compat
	return action.ContinueOnError, action.OnError
}

// continueOnErrorVars builds the additional CEL variables for a continueOnError
// expression: the structured __error context (with the real attempt count) and,
// for forEach iterations, the iteration variables (__item/__index and any
// configured aliases) so the expression can branch on the failing item.
func (e *Executor) continueOnErrorVars(ctx context.Context, action *ExpandedAction, actionErr error, attempt, maxAttempts int) map[string]any {
	vars := make(map[string]any, 7)
	vars[celexp.VarCwd] = e.cwd
	vars[celexp.VarOutputDir] = e.effectiveOutputDir(ctx)
	vars[celexp.VarRequest] = e.requestMetadata(ctx)
	if actionErr != nil {
		errCtx := NewErrorContext(actionErr, attempt, maxAttempts)
		vars[celexp.VarError] = errCtx.ToMap()
	}
	if action.IsForEachIteration() && action.ForEachMetadata != nil {
		meta := action.ForEachMetadata
		vars[celexp.VarItem] = meta.Item
		vars[celexp.VarIndex] = meta.Index
		if action.ForEach != nil {
			if action.ForEach.Item != "" {
				vars[action.ForEach.Item] = meta.Item
			}
			if action.ForEach.Index != "" {
				vars[action.ForEach.Index] = meta.Index
			}
		}
	}
	return vars
}

// executePhase executes all actions in a phase with concurrency control.
func (e *Executor) executePhase(ctx context.Context, graph *Graph, actionNames []string) error {
	if len(actionNames) == 0 {
		return nil
	}

	cb := e.progress()

	// Filter out actions that should be skipped due to dependency failures
	actionsToRun := make([]string, 0, len(actionNames))
	for _, name := range actionNames {
		action := graph.Actions[name]
		if action == nil {
			continue
		}

		// Check if any dependencies failed
		shouldSkip := false
		for _, dep := range action.Dependencies {
			if ar, ok := e.actionContext.GetResult(dep); ok {
				if ar.Status == StatusFailed || ar.Status == StatusTimeout {
					shouldSkip = true
					break
				}
			}
		}

		if shouldSkip {
			e.actionContext.MarkSkipped(name, SkipReasonDependencyFailed)
			if cb != nil {
				cb.OnActionSkipped(name, string(SkipReasonDependencyFailed))
			}
			continue
		}

		actionsToRun = append(actionsToRun, name)
	}

	if len(actionsToRun) == 0 {
		return nil
	}

	// Determine concurrency limit
	concurrency := len(actionsToRun)
	if e.maxConcurrency > 0 && concurrency > e.maxConcurrency {
		concurrency = e.maxConcurrency
	}

	// Create semaphore for concurrency control
	sem := make(chan struct{}, concurrency)

	// Channel for collecting errors
	errChan := make(chan error, len(actionsToRun))

	var wg sync.WaitGroup

	for _, name := range actionsToRun {
		wg.Add(1)
		go func(actionName string) {
			defer wg.Done()

			// Acquire semaphore
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				e.actionContext.MarkCancelled(actionName)
				if cb != nil {
					cb.OnActionCancelled(actionName)
				}
				return
			}

			// Inject IOStreams into context for streaming providers
			actionCtx := ctx
			var actionErr error
			if streams := e.streamsForAction(actionName); streams != nil {
				actionCtx = provider.WithIOStreams(ctx, streams)
				if inherited, ok := InheritedExecutorConfigFromContext(actionCtx); ok {
					inherited.IOStreams = streams
					actionCtx = WithInheritedExecutorConfig(actionCtx, inherited)
				}
				defer func(s *provider.IOStreams) {
					if flushErr := flushIOStreams(s); flushErr != nil && actionErr == nil {
						if ar, ok := e.actionContext.GetResult(actionName); ok && ar.Status == StatusFailed {
							return
						}
						e.actionContext.MarkFailed(actionName, flushErr.Error())
						if cb != nil {
							cb.OnActionFailed(actionName, flushErr)
						}
						errChan <- fmt.Errorf("action %q: flushing output: %w", actionName, flushErr)
					}
				}(streams)
			}

			// Execute the action
			actionErr = e.executeAction(actionCtx, graph, actionName)
			if actionErr != nil {
				errChan <- fmt.Errorf("action %q: %w", actionName, actionErr)
			}
		}(name)
	}

	// Wait for all actions to complete
	wg.Wait()
	close(errChan)

	// Collect errors
	var errs []error
	for err := range errChan {
		errs = append(errs, err)
	}

	if len(errs) > 0 {
		return fmt.Errorf("phase execution failed: %w", errs[0])
	}

	return nil
}

// executeAction executes a single action with retry, timeout, and error handling.
func (e *Executor) executeAction(ctx context.Context, graph *Graph, actionName string) error {
	action := graph.Actions[actionName]
	if action == nil {
		return fmt.Errorf("action not found in graph")
	}

	cb := e.progress()

	// Create a child span for this individual action execution.
	ctx, span := telemetry.Tracer(telemetry.TracerAction).Start(ctx, "action.executeAction",
		trace.WithAttributes(attribute.String("action.name", actionName)),
	)
	defer span.End()

	actionTracker := redact.FromContext(ctx)
	if actionTracker == nil {
		actionTracker = redact.NewTracker()
		ctx = redact.WithTracker(ctx, actionTracker)
	}

	// Evaluate condition if present
	if action.WhenSkipped {
		e.actionContext.MarkSkipped(actionName, SkipReasonCondition)
		if cb != nil {
			cb.OnActionSkipped(actionName, string(SkipReasonCondition))
		}
		return nil
	}
	if action.When != nil && action.When.Expr != nil {
		additionalVars := e.buildAdditionalVarsWithContext(ctx, graph.AliasMap)
		shouldRun, err := spec.EvaluateCondition(ctx, action.When, e.resolverData, additionalVars)
		if err != nil {
			err = e.scrubActionError(err, actionTracker)
			e.actionContext.MarkFailed(actionName, fmt.Sprintf("condition evaluation failed: %v", err))
			if cb != nil {
				cb.OnActionFailed(actionName, err)
			}
			return err
		}

		if !shouldRun {
			e.actionContext.MarkSkipped(actionName, SkipReasonCondition)
			if cb != nil {
				cb.OnActionSkipped(actionName, string(SkipReasonCondition))
			}
			return nil
		}
	}

	// Phase 1: File-based fingerprint check (cheap, before input resolution).
	// If files changed, we know we need to re-execute -- skip Phase 2.
	var filesFresh bool
	if e.fingerprintChecker != nil && !e.noCache && len(action.Sources) > 0 {
		fpResult, fpErr := e.fingerprintChecker.CheckFiles(ctx, actionName, action.Sources, action.Generates, e.cwd)
		if fpErr != nil {
			// A malformed, absolute, or path-traversing glob is a user/security
			// error, not a transient miss -- fail the action hard rather than
			// silently executing it (fail-open would defeat the pattern
			// validation and its containment checks).
			if errors.Is(fpErr, fingerprint.ErrPatternInvalid) {
				fpErr = e.scrubActionError(fpErr, actionTracker)
				e.actionContext.MarkFailed(actionName, fmt.Sprintf("invalid sources/generates pattern: %v", fpErr))
				if cb != nil {
					cb.OnActionFailed(actionName, fpErr)
				}
				span.RecordError(fpErr)
				span.SetStatus(codes.Error, fpErr.Error())
				return fpErr
			}
			// Other errors are non-fatal: log and continue execution (fail-open).
			logger.FromContext(ctx).V(0).Info("fingerprint file check failed, executing action",
				"action", actionName, "error", e.scrubActionError(fpErr, actionTracker).Error())
		} else {
			e.warnEmptySources(ctx, actionName, fpResult.SourcesEmptyPatterns, fpResult.SourcesAllEmpty)
			if !fpResult.Stale {
				filesFresh = true
			}
		}
	}

	// Resolve inputs (including deferred values). Call-based actions expand the
	// referenced definition instead of resolving direct provider inputs.
	var (
		resolvedInputs map[string]any
		providerName   string
		callPlan       *actionCallPlan
		err            error
	)

	// Phase 2: Input-based fingerprint check (only when files were fresh).
	// Compares fingerprint-normalized inputs hash against stored state so rotating
	// credential bytes stay cache-hit stable while scrt:/tkn: reference or option
	// changes invalidate the cache.
	// Skipped when fingerprint.scope is "files" (user opted out of input hashing).
	var fingerprintInputs map[string]any
	needFingerprintInputs := e.fingerprintChecker != nil && len(action.Sources) > 0 && fingerprintScope(action.Action) != FingerprintScopeFiles
	if filesFresh {
		scope := fingerprintScope(action.Action)
		if scope == FingerprintScopeFiles {
			// scope: files — skip input check, files alone determine freshness
			e.actionContext.MarkSkipped(actionName, SkipReasonUpToDate)
			if cb != nil {
				cb.OnActionSkipped(actionName, string(SkipReasonUpToDate))
			}
			return nil
		}

		var fpInputsErr error
		fingerprintInputs, fpInputsErr = e.resolveFingerprintInputs(ctx, action, graph.AliasMap, actionTracker)
		if fpInputsErr == nil {
			fpResult, fpErr := e.fingerprintChecker.CheckInputs(ctx, actionName, fingerprintInputs)
			if fpErr != nil {
				logger.FromContext(ctx).V(0).Info("fingerprint inputs check failed, executing action",
					"action", actionName, "error", fpErr.Error())
			} else if !fpResult.Stale {
				e.actionContext.MarkSkipped(actionName, SkipReasonUpToDate)
				if cb != nil {
					cb.OnActionSkipped(actionName, string(SkipReasonUpToDate))
				}
				return nil
			}
		}
	}

	if action.HasCall() {
		if def := e.calls[action.Call]; def != nil {
			providerName = def.Provider
		}
		callPlan, err = e.expandActionCall(ctx, action, graph.AliasMap)
		if err == nil {
			resolvedInputs = callPlan.Inputs
			providerName = callPlan.ProviderName
		}
	} else {
		providerName = action.Provider
		resolvedInputs, err = e.resolveInputs(ctx, action, graph.AliasMap)
	}
	if err != nil {
		err = e.scrubActionError(err, actionTracker)
		if providerName != "" {
			_, provVer, provSrc, _ := provider.ResolveProvider(e.registry, providerName)
			e.actionContext.RecordProviderInfo(actionName, providerName, provVer, provSrc)
		}
		e.actionContext.MarkFailed(actionName, fmt.Sprintf("input resolution failed: %v", err))
		if cb != nil {
			cb.OnActionFailed(actionName, err)
		}
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return err
	}

	redactedInputs, secretProps := e.maskResolvedActionInputs(action, resolvedInputs, graph.AliasMap, actionTracker)
	if needFingerprintInputs && fingerprintInputs == nil {
		if fpIn, fpErr := e.resolveFingerprintInputs(ctx, action, graph.AliasMap, actionTracker); fpErr == nil {
			fingerprintInputs = fpIn
		} else {
			fingerprintInputs = redactedInputs
		}
	}

	var (
		resolvedProv provider.Provider
		provVer      string
		provSrc      string
		provFound    bool
	)
	if e.registry != nil && providerName != "" {
		resolvedProv, provVer, provSrc, provFound = provider.ResolveProvider(e.registry, providerName)
	}

	// Mark as running with redacted inputs so plaintext credentials never leak
	// into __actions.<name>.inputs or API/CLI execution envelopes.
	e.actionContext.MarkRunning(actionName, redactedInputs)
	if providerName != "" {
		e.actionContext.RecordProviderInfo(actionName, providerName, provVer, provSrc)
	}
	if cb != nil {
		cb.OnActionStart(actionName, action.Description)
	}

	// Set up timeout
	timeout := e.defaultTimeout
	if action.Timeout != nil {
		timeout = action.Timeout.Duration
	}

	actionCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	pollingUntil := action.Retry != nil && action.Retry.Until != nil

	// Create the execution function
	sensOutputSink := &sensitiveOutputSink{}

	callFn := func(execCtx context.Context) (*provider.Output, provider.CapturedStreamLogs, error) {
		// Install the resolver data as the provider resolver context so
		// providers that render templates or expressions internally (e.g. the
		// file provider's write-tree outputPath, or cel) can read resolver
		// values. Call-based actions use the enriched resolver data (carrying
		// the args namespace) so providers can read _.args.* like resolver
		// calls; regular actions use the base resolver data.
		//
		// Clone the map before installing it: actions run concurrently and
		// some providers mutate the resolver context they receive (e.g. the
		// cel provider deletes special keys), so sharing the map by reference
		// would cause data races and cross-action interference.
		var provData map[string]any
		switch {
		case callPlan != nil && callPlan.ResolverData != nil:
			provData = maps.Clone(callPlan.ResolverData)
		case e.resolverData != nil:
			provData = maps.Clone(e.resolverData)
		default:
			provData = make(map[string]any)
		}
		provData[celexp.VarOutputDir] = e.effectiveOutputDir(execCtx)
		provData[celexp.VarRequest] = e.requestMetadata(execCtx)
		execCtx = provider.WithResolverContext(execCtx, provData)
		// Expose the author-defined template functions to providers that render
		// Go templates (e.g. go-template, file) during action execution.
		if e.templateFuncBinder != nil {
			execCtx = provider.WithTemplateFuncBinder(execCtx, e.templateFuncBinder)
		}
		if len(secretProps) > 0 {
			execCtx = provider.WithSecretProperties(execCtx, secretProps)
		}
		sensOutputSink.reset()
		execCtx = withSensitiveOutputSink(execCtx, sensOutputSink)
		return e.callResolvedProvider(execCtx, providerName, resolvedProv, provVer, provFound, resolvedInputs)
	}

	// Opt-in de-duplication: identical call args within a run run the provider once.
	// Actions with retry.until poll live external state across attempts, so they
	// always execute the provider directly rather than replaying a memoized first poll.
	if callPlan != nil && callPlan.Dedup && e.dedupMemo != nil && !pollingUntil {
		inner := callFn
		callFn = func(execCtx context.Context) (*provider.Output, provider.CapturedStreamLogs, error) {
			val, dedupErr := e.dedupMemo.Do(callPlan.DedupKey, func() (any, error) {
				out, logs, callErr := inner(execCtx)
				return dedupProviderResult{
					output:   out,
					logs:     logs,
					provVer:  provVer,
					provSrc:  provSrc,
					sensKeys: sensOutputSink.keys(),
				}, callErr
			})
			var res dedupProviderResult
			if val != nil {
				var ok bool
				res, ok = val.(dedupProviderResult)
				if !ok && dedupErr == nil {
					return nil, provider.CapturedStreamLogs{}, fmt.Errorf("action %q: dedup memo returned unexpected type %T (want dedupProviderResult)", actionName, val)
				}
				if ok {
					sensOutputSink.reset()
					sensOutputSink.record(res.sensKeys)
					if providerName != "" {
						e.actionContext.RecordProviderInfo(actionName, providerName, res.provVer, res.provSrc)
					}
				}
			}
			return res.output, res.logs, dedupErr
		}
	}

	var (
		lastCapturedLogs     provider.CapturedStreamLogs
		currentCandidateLogs provider.CapturedStreamLogs
		lastAttemptCapture   *attemptStreamCapture
		lastOrigStreamed     bool
	)
	execFunc := func(execCtx context.Context) (*provider.Output, error) {
		var capture *attemptStreamCapture
		if pollingUntil {
			capture = &attemptStreamCapture{}
			execCtx = withSuppressDisplayTracker(execCtx)
			execCtx = redact.WithSuppressGitHubActionsMasks(execCtx)
			execCtx = provider.WithIOStreams(execCtx, capture.providerStreams())
			inheritedCfg, ok := InheritedExecutorConfigFromContext(execCtx)
			if !ok {
				inheritedCfg = InheritedExecutorConfig{
					DefaultTimeout:   e.defaultTimeout,
					GracePeriod:      e.gracePeriod,
					MaxConcurrency:   e.maxConcurrency,
					ProgressCallback: e.activeProgress,
					Cwd:              e.cwd,
				}
			}
			inheritedCfg.IOStreams = capture.childStreams()
			execCtx = WithInheritedExecutorConfig(execCtx, inheritedCfg)
		}

		out, logs, callErr := callFn(execCtx)
		origStreamed := out != nil && out.Streamed
		if pollingUntil && origStreamed {
			cp := *out
			cp.Streamed = false
			out = &cp
		}
		provLogs := capture.providerLogs(actionTracker)
		candidateLogs := mergeCapturedStreamLogs(logs, provLogs)
		resultLogs := logs
		if shouldMergeAttemptLogsIntoResults(out, e.actionStreamsFromContext(ctx) != nil, providerName) {
			resultLogs = candidateLogs
		}
		if out == nil && (!resultLogs.Empty() || (capture != nil && !capture.empty())) {
			out = &provider.Output{}
		}
		currentCandidateLogs = candidateLogs
		lastAttemptCapture = capture
		lastOrigStreamed = origStreamed
		if callErr == nil || out != nil {
			lastCapturedLogs = resultLogs
		}
		return out, callErr
	}

	// Create retry executor; build action CEL scope only when retryIf or until
	// is configured so ordinary actions avoid unnecessary namespace copies.
	retryExecutor := NewRetryExecutor(action.Retry)
	if action.Retry != nil && (action.Retry.RetryIf != nil || action.Retry.Until != nil) {
		retryExecutor.
			WithRootData(e.resolverData).
			WithAdditionalVars(e.buildActionEvalVars(ctx, action, graph.AliasMap))
	}
	if pollingUntil {
		retryExecutor.WithCandidateExtractor(func(out *provider.Output) any {
			var data any
			if out != nil && out.Data != nil {
				data = actionTracker.RedactAny(out.Data)
			}
			return currentCandidateLogs.MergeIntoData(data)
		})
	}

	// Execute with retry
	var retryCallback RetryCallback
	if cb != nil {
		retryCallback = &progressRetryAdapter{
			callback:        cb,
			actionName:      actionName,
			tracker:         actionTracker,
			sensitiveValues: e.collectSensitiveResolverValues(),
		}
	}

	output, attempts, err := retryExecutor.ExecuteWithRetry(actionCtx, actionName, execFunc, retryCallback)
	err = e.scrubActionError(err, actionTracker)
	maxAttempts := retryExecutor.MaxAttempts()
	e.actionContext.RecordAttempts(actionName, attempts)

	// Handle results
	if actionCtx.Err() == context.DeadlineExceeded {
		failedResults, streamed, writeErr := e.flushFinalActionOutput(ctx, output, lastCapturedLogs, lastAttemptCapture, lastOrigStreamed, actionTracker)
		if output != nil {
			if sensKeys := sensOutputSink.keys(); len(sensKeys) > 0 {
				failedResults, _ = splitSensitiveChildOutputs(failedResults, output.Data, sensKeys)
			}
		}
		e.actionContext.RecordOutput(actionName, failedResults, streamed)
		flushErr := errors.Join(writeErr, flushIOStreams(e.actionStreamsFromContext(ctx)))
		e.actionContext.MarkTimeout(actionName)
		if cb != nil {
			cb.OnActionTimeout(actionName, timeout)
		}
		timeoutErr := fmt.Errorf("action timed out after %v", timeout)
		if flushErr != nil {
			timeoutErr = errors.Join(timeoutErr, e.scrubActionError(flushErr, actionTracker))
		}
		span.RecordError(timeoutErr)
		span.SetStatus(codes.Error, timeoutErr.Error())
		return timeoutErr
	}

	if err != nil {
		failedResults, streamed, writeErr := e.flushFinalActionOutput(ctx, output, lastCapturedLogs, lastAttemptCapture, lastOrigStreamed, actionTracker)
		if output != nil {
			if sensKeys := sensOutputSink.keys(); len(sensKeys) > 0 {
				failedResults, _ = splitSensitiveChildOutputs(failedResults, output.Data, sensKeys)
			}
		}
		e.actionContext.RecordOutput(actionName, failedResults, streamed)
		if flushErr := errors.Join(writeErr, flushIOStreams(e.actionStreamsFromContext(ctx))); flushErr != nil {
			err = errors.Join(err, e.scrubActionError(flushErr, actionTracker))
		}

		// Evaluate continueOnError before recording/reporting the failure so any
		// expression evaluation error (decideErr) is included in ActionResult.Error
		// and observer diagnostics rather than swallowed.
		cont, decideErr := e.actionShouldContinue(ctx, action, err, attempts, maxAttempts)
		if decideErr != nil {
			err = errors.Join(err, e.scrubActionError(decideErr, actionTracker))
			cont = false
		}
		e.actionContext.MarkFailed(actionName, err.Error())
		if cb != nil {
			cb.OnActionFailed(actionName, err)
		}
		if cont {
			return nil
		}
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return err
	}

	// Success (read output without mutating it in place, since dedupMemo may
	// share the *provider.Output pointer across concurrent actions in a phase).
	var rawResults any
	if output != nil {
		rawResults = output.Data
	}

	// Validate original provider output against schema before redacting or
	// merging captured stream chunks so credential-bearing fields and non-TTY
	// JSON/YAML log capture never change resultSchema validation outcomes.
	if action.ResultSchema != nil {
		mode := action.ResultSchemaMode
		if mode == "" {
			mode = e.workflowResultSchemaMode
		}
		mode = mode.OrDefault()

		if mode != ResultSchemaModeIgnore {
			if validationErr := ValidateResult(rawResults, action.ResultSchema); validationErr != nil {
				validationErr = e.scrubActionError(validationErr, actionTracker)
				switch mode {
				case ResultSchemaModeError:
					failedResults, streamed, writeErr := e.flushFinalActionOutput(ctx, output, lastCapturedLogs, lastAttemptCapture, lastOrigStreamed, actionTracker)
					if output != nil {
						if sensKeys := sensOutputSink.keys(); len(sensKeys) > 0 {
							failedResults, _ = splitSensitiveChildOutputs(failedResults, output.Data, sensKeys)
						}
					}
					e.actionContext.RecordOutput(actionName, failedResults, streamed)
					if flushErr := errors.Join(writeErr, flushIOStreams(e.actionStreamsFromContext(ctx))); flushErr != nil {
						validationErr = errors.Join(validationErr, e.scrubActionError(flushErr, actionTracker))
					}
					cont, decideErr := e.actionShouldContinue(ctx, action, validationErr, attempts, maxAttempts)
					reportErr := validationErr
					retErr := fmt.Errorf("result schema validation failed: %w", validationErr)
					if decideErr != nil {
						decideErr = e.scrubActionError(decideErr, actionTracker)
						reportErr = errors.Join(validationErr, decideErr)
						retErr = errors.Join(retErr, decideErr)
						cont = false
					}
					e.actionContext.MarkFailed(actionName, reportErr.Error())
					if cb != nil {
						cb.OnActionFailed(actionName, reportErr)
					}
					if cont {
						return nil
					}
					span.RecordError(retErr)
					span.SetStatus(codes.Error, retErr.Error())
					return retErr
				case ResultSchemaModeWarn:
					logger.FromContext(ctx).V(0).Info("result schema validation warning",
						"action", actionName,
						"error", validationErr.Error())
				case ResultSchemaModeIgnore:
				}
			}
		}
	}

	results, streamed, writeErr := e.flushFinalActionOutput(ctx, output, lastCapturedLogs, lastAttemptCapture, lastOrigStreamed, actionTracker)

	var namespaceResults any
	sensKeys := sensOutputSink.keys()
	if len(sensKeys) > 0 {
		results, namespaceResults = splitSensitiveChildOutputs(results, rawResults, sensKeys)
	}

	if flushErr := errors.Join(writeErr, flushIOStreams(e.actionStreamsFromContext(ctx))); flushErr != nil {
		flushErr = e.scrubActionError(fmt.Errorf("flushing action output: %w", flushErr), actionTracker)
		e.actionContext.RecordOutput(actionName, results, streamed)
		cont, decideErr := e.actionShouldContinue(ctx, action, flushErr, attempts, maxAttempts)
		reportErr := flushErr
		if decideErr != nil {
			decideErr = e.scrubActionError(decideErr, actionTracker)
			reportErr = errors.Join(flushErr, decideErr)
			cont = false
		}
		e.actionContext.MarkFailed(actionName, reportErr.Error())
		if cb != nil {
			cb.OnActionFailed(actionName, reportErr)
		}
		if cont {
			return nil
		}
		span.RecordError(reportErr)
		span.SetStatus(codes.Error, reportErr.Error())
		return reportErr
	}

	e.actionContext.MarkSucceededWithNamespace(actionName, results, namespaceResults, sensKeys)

	// Record fingerprint after successful execution using symbolic credential
	// identity markers (no live credential bytes) so rotating JWT claims stay
	// cache-hit stable while scrt:/tkn: reference or option edits invalidate.
	if e.fingerprintChecker != nil && len(action.Sources) > 0 {
		scope := fingerprintScope(action.Action)
		var recordInputs map[string]any
		if scope != FingerprintScopeFiles {
			recordInputs = fingerprintInputs
		}
		if recordErr := e.fingerprintChecker.Record(ctx, actionName, action.Sources, action.Generates, e.cwd, recordInputs); recordErr != nil {
			logger.FromContext(ctx).V(0).Info("fingerprint record failed",
				"action", actionName, "error", recordErr.Error())
		}
	}

	// Track whether the provider streamed or flushed output to the terminal
	if streamed {
		e.actionContext.MarkStreamed(actionName)
	}

	if cb != nil {
		cb.OnActionComplete(actionName, results)
	}

	return nil
}

type dedupProviderResult struct {
	output   *provider.Output
	logs     provider.CapturedStreamLogs
	provVer  string
	provSrc  string
	sensKeys []string
}

type streamChunkRecord struct {
	stderr bool
	data   string
}

// attemptStreamCapture buffers direct provider IOStreams writes and inherited
// child-executor IOStreams writes for a single retry.until attempt so pending
// polls do not write prematurely to live terminal streams or process stdio.
type attemptStreamCapture struct {
	mu         sync.Mutex
	chunks     []streamChunkRecord
	provStdout strings.Builder
	provStderr strings.Builder
}

type attemptStreamWriter struct {
	capture *attemptStreamCapture
	stderr  bool
	direct  bool
}

func (w *attemptStreamWriter) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	s := string(p)
	w.capture.mu.Lock()
	w.capture.chunks = append(w.capture.chunks, streamChunkRecord{stderr: w.stderr, data: s})
	if w.direct {
		if w.stderr {
			w.capture.provStderr.WriteString(s)
		} else {
			w.capture.provStdout.WriteString(s)
		}
	}
	w.capture.mu.Unlock()
	return len(p), nil
}

func (c *attemptStreamCapture) providerStreams() *provider.IOStreams {
	return &provider.IOStreams{
		Out:    redact.NewStreamWriter(&attemptStreamWriter{capture: c, direct: true}, nil),
		ErrOut: redact.NewStreamWriter(&attemptStreamWriter{capture: c, stderr: true, direct: true}, nil),
	}
}

func (c *attemptStreamCapture) childStreams() *provider.IOStreams {
	return &provider.IOStreams{
		Out:    redact.NewStreamWriter(&attemptStreamWriter{capture: c}, nil),
		ErrOut: redact.NewStreamWriter(&attemptStreamWriter{capture: c, stderr: true}, nil),
	}
}

func (c *attemptStreamCapture) empty() bool {
	if c == nil {
		return true
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.chunks) == 0
}

func (c *attemptStreamCapture) providerLogs(tracker *redact.Tracker) provider.CapturedStreamLogs {
	if c == nil {
		return provider.CapturedStreamLogs{}
	}
	c.mu.Lock()
	stdout := c.provStdout.String()
	stderr := c.provStderr.String()
	c.mu.Unlock()
	if tracker != nil {
		stdout = tracker.RedactString(stdout)
		stderr = tracker.RedactString(stderr)
	}
	return provider.CapturedStreamLogs{
		Stdout: stdout,
		Stderr: stderr,
	}
}

func (c *attemptStreamCapture) snapshotChunks() []streamChunkRecord {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.chunks) == 0 {
		return nil
	}
	chunks := make([]streamChunkRecord, len(c.chunks))
	copy(chunks, c.chunks)
	return chunks
}

func mergeCapturedStreamLogs(primary, fallback provider.CapturedStreamLogs) provider.CapturedStreamLogs {
	out := primary.Stdout
	if out == "" {
		out = fallback.Stdout
	}
	errOut := primary.Stderr
	if errOut == "" {
		errOut = fallback.Stderr
	}
	return provider.CapturedStreamLogs{
		Stdout: out,
		Stderr: errOut,
	}
}

func shouldMergeAttemptLogsIntoResults(out *provider.Output, hasLiveStreams bool, providerName string) bool {
	if providerName == "message" || providerName == "debug" {
		return false
	}
	if !hasLiveStreams {
		return true
	}
	if out == nil || out.Data == nil {
		return true
	}
	if m, ok := out.Data.(map[string]any); ok {
		_, hasOut := m["stdout"]
		_, hasErr := m["stderr"]
		return hasOut || hasErr
	}
	return false
}

func (e *Executor) flushFinalActionOutput(
	ctx context.Context,
	output *provider.Output,
	capturedLogs provider.CapturedStreamLogs,
	attemptCapture *attemptStreamCapture,
	origStreamed bool,
	actionTracker *redact.Tracker,
) (any, bool, error) {
	if attemptCapture == nil || attemptCapture.empty() {
		return e.flushBufferedActionOutput(ctx, output, capturedLogs, actionTracker)
	}
	if cliParams, ok := settings.FromContext(ctx); ok && cliParams != nil && cliParams.IsQuiet {
		return e.flushBufferedActionOutput(ctx, output, capturedLogs, actionTracker)
	}

	streams := e.actionStreamsFromContext(ctx)
	if streams == nil {
		return e.flushBufferedActionOutput(ctx, output, capturedLogs, actionTracker)
	}

	chunks := attemptCapture.snapshotChunks()
	if len(chunks) == 0 {
		return e.flushBufferedActionOutput(ctx, output, capturedLogs, actionTracker)
	}

	var explicitStdout, explicitStderr string
	if !origStreamed && output != nil {
		if rawMap, ok := output.Data.(map[string]any); ok {
			explicitStdout, _ = rawMap["stdout"].(string)
			explicitStderr, _ = rawMap["stderr"].(string)
		}
	}

	// Share one boundary-safe redacting writer per channel across captured chunks
	// and trailing buffered stdout/stderr, flushing only after both sources write.
	sensVals := e.displaySensitiveValues(ctx)
	dispStreams, flushDisplay := wrapStreamsForDisplayWithValues(streams, DisplayTrackerFromContext(ctx), sensVals)
	flushCtx, flushRedacting := provider.WrapDirectiveAlignedRedactingIOStreams(
		provider.WithStreamSensitiveValues(provider.WithIOStreams(ctx, dispStreams), sensVals),
		actionTracker,
		nil,
	)
	wrappedStreams, _ := provider.IOStreamsFromContext(flushCtx)
	if wrappedStreams == nil {
		wrappedStreams = streams
	}

	var (
		flushedOut bool
		flushedErr bool
		writeErrs  []error
	)
	for _, ch := range chunks {
		if ch.data == "" {
			continue
		}
		if ch.stderr {
			if streams.ErrOut != nil && wrappedStreams.ErrOut != nil {
				if _, err := io.WriteString(wrappedStreams.ErrOut, ch.data); err != nil {
					writeErrs = append(writeErrs, err)
				}
				flushedErr = true
			}
			continue
		}
		if streams.Out != nil && wrappedStreams.Out != nil {
			if _, err := io.WriteString(wrappedStreams.Out, ch.data); err != nil {
				writeErrs = append(writeErrs, err)
			}
			flushedOut = true
		}
	}

	if !origStreamed {
		tailOut := explicitStdout
		if !flushedOut && tailOut == "" {
			tailOut = capturedLogs.Stdout
		}
		if tailOut != "" && streams.Out != nil && wrappedStreams.Out != nil {
			if _, err := io.WriteString(wrappedStreams.Out, tailOut); err != nil {
				writeErrs = append(writeErrs, err)
			}
			flushedOut = true
		}

		tailErr := explicitStderr
		if !flushedErr && tailErr == "" {
			tailErr = capturedLogs.Stderr
		}
		if tailErr != "" && streams.ErrOut != nil && wrappedStreams.ErrOut != nil {
			if _, err := io.WriteString(wrappedStreams.ErrOut, tailErr); err != nil {
				writeErrs = append(writeErrs, err)
			}
			flushedErr = true
		}
	}

	flushRedacting()
	flushDisplay()

	if !flushedOut && !flushedErr {
		res, streamed, bufErr := e.flushBufferedActionOutput(ctx, output, capturedLogs, actionTracker)
		return res, streamed, errors.Join(append(writeErrs, bufErr)...)
	}

	var marked provider.Output
	if output != nil {
		marked = *output
	}
	marked.Streamed = true
	results, _, bufErr := e.flushBufferedActionOutput(ctx, &marked, capturedLogs, actionTracker)
	return results, true, errors.Join(append(writeErrs, bufErr)...)
}

// flushBufferedActionOutput scrubs output.Data via actionTracker, merges any
// non-TTY captured stream chunks into the result envelope, and -- when terminal
// IOStreams are attached and the provider did not already stream its
// output -- writes exact buffered stdout/stderr bytes before completion/failure
// callbacks run so output stays inside the action's log group and is never lost
// on failure.
func (e *Executor) flushBufferedActionOutput(
	ctx context.Context,
	output *provider.Output,
	capturedLogs provider.CapturedStreamLogs,
	actionTracker *redact.Tracker,
) (any, bool, error) {
	if output == nil && capturedLogs.Empty() {
		return nil, false, nil
	}

	var streamed bool
	var results any
	if output != nil {
		streamed = output.Streamed
		if output.Data != nil {
			results = actionTracker.RedactAny(output.Data)
		}
	}
	if !capturedLogs.Empty() {
		redactedLogs := provider.CapturedStreamLogs{
			Stdout: actionTracker.RedactString(capturedLogs.Stdout),
			Stderr: actionTracker.RedactString(capturedLogs.Stderr),
		}
		results = redactedLogs.MergeIntoData(results)
	}

	streams := e.actionStreamsFromContext(ctx)
	if streamed || streams == nil {
		return results, streamed, nil
	}
	if cliParams, ok := settings.FromContext(ctx); ok && cliParams != nil && cliParams.IsQuiet {
		return results, streamed, nil
	}

	resMap, ok := results.(map[string]any)
	if !ok {
		return results, false, nil
	}

	stdout, _ := resMap["stdout"].(string)
	stderr, _ := resMap["stderr"].(string)
	if stdout == "" && stderr == "" {
		return results, false, nil
	}

	dt := DisplayTrackerFromContext(ctx)
	sensVals := e.displaySensitiveValues(ctx)
	var writeErrs []error
	if stdout != "" && streams.Out != nil {
		if _, err := io.WriteString(streams.Out, redactDisplayString(stdout, sensVals, dt)); err != nil {
			writeErrs = append(writeErrs, err)
		}
	}
	if stderr != "" && streams.ErrOut != nil {
		if _, err := io.WriteString(streams.ErrOut, redactDisplayString(stderr, sensVals, dt)); err != nil {
			writeErrs = append(writeErrs, err)
		}
	}

	return results, true, errors.Join(writeErrs...)
}

// resolveFingerprintInputs evaluates action inputs against FingerprintCredentialResolver
// so scrt: names and full tkn: options are preserved deterministically without
// touching secret stores or minting tokens, then scrubs any resolver-derived
// tracked secrets from the resulting map.
func (e *Executor) resolveFingerprintInputs(
	ctx context.Context,
	action *ExpandedAction,
	aliasMap map[string]string,
	actionTracker *redact.Tracker,
) (map[string]any, error) {
	fpCtx := spec.WithCredentialResolver(
		redact.WithTracker(ctx, redact.NewTracker()),
		spec.FingerprintCredentialResolver(),
	)
	var (
		fpInputs map[string]any
		err      error
	)
	if action.HasCall() {
		plan, callErr := e.expandActionCallWithMode(fpCtx, action, aliasMap, true)
		if callErr != nil {
			return nil, callErr
		}
		fpInputs = plan.Inputs
	} else {
		fpInputs, err = e.resolveInputsWithMode(fpCtx, action, aliasMap, true)
		if err != nil {
			return nil, err
		}
	}
	return actionTracker.RedactMap(fpInputs), nil
}

// warnEmptySources surfaces user-visible warnings when an action's source globs
// match no files. A total no-match (allEmpty) means the action cannot be
// fingerprinted meaningfully, so caching is effectively disabled. A partial
// no-match (some patterns matched) still fingerprints correctly and is a milder
// typo hint. Both are written to stderr so they never corrupt structured
// command output (e.g. -o json). It is a no-op when no writer is attached to the
// context (e.g. embedded/library use) so domain behavior never depends on CLI
// wiring.
func (e *Executor) warnEmptySources(ctx context.Context, actionName string, emptyPatterns []string, allEmpty bool) {
	if len(emptyPatterns) == 0 {
		return
	}
	w := writer.FromContext(ctx)
	if w == nil {
		return
	}
	if allEmpty {
		w.WarnStderrf("%s: sources matched no files (fingerprint disabled, action will always re-run): %v",
			actionName, emptyPatterns)
		return
	}
	w.WarnStderrf("%s: source pattern(s) matched no files (ignored): %v",
		actionName, emptyPatterns)
}

// resolveInputs resolves all inputs including deferred values.
func (e *Executor) resolveInputs(ctx context.Context, action *ExpandedAction, aliasMap map[string]string) (map[string]any, error) {
	return e.resolveInputsWithMode(ctx, action, aliasMap, false)
}

func (e *Executor) resolveInputsWithMode(
	ctx context.Context,
	action *ExpandedAction,
	aliasMap map[string]string,
	forFingerprint bool,
) (map[string]any, error) {
	// Start with materialized inputs
	inputs := make(map[string]any, len(action.MaterializedInputs))
	for k, v := range action.MaterializedInputs {
		inputs[k] = v
	}

	// Resolve deferred inputs using current action results
	if len(action.DeferredInputs) > 0 {
		additionalVars := e.buildAdditionalVarsWithContext(ctx, aliasMap)

		for name, deferredVal := range action.DeferredInputs {
			if deferredVal == nil || !deferredVal.IsDeferred() || deferredVal.WorkflowEnvEntry {
				continue
			}

			resolved, err := deferredVal.Evaluate(ctx, e.resolverData, additionalVars)
			if err != nil {
				return nil, fmt.Errorf("failed to resolve deferred input %q: %w", name, err)
			}
			inputs[name] = resolved
		}
	}

	if len(action.WorkflowEnv) > 0 {
		_, hasEnv := inputs["env"]
		hasDeferredActionEnv := action.DeferredInputs != nil && action.DeferredInputs["env"] != nil
		needRuntimeEnv := WorkflowEnvHasDeferred(action.WorkflowEnv) ||
			hasDeferredActionEnv ||
			!hasEnv ||
			!action.WorkflowEnvMaterialized
		if needRuntimeEnv {
			wfEnv, err := e.resolveWorkflowEnvForAction(ctx, action, forFingerprint)
			if err != nil {
				return nil, err
			}
			switch {
			case hasDeferredActionEnv:
				actEnv, exists := inputs["env"]
				inputs["env"] = MergeEnvMap(wfEnv, exists, actEnv)
			case action.WorkflowEnvMaterialized:
				if !action.HasActionEnvOverride {
					inputs["env"] = maps.Clone(wfEnv)
				} else {
					inputs["env"] = MergeEnvMap(wfEnv, true, action.ActionEnvOverride)
				}
			default:
				hasActionEnvSpec := action.Action != nil && action.Inputs != nil && action.Inputs["env"] != nil
				if !hasActionEnvSpec {
					inputs["env"] = maps.Clone(wfEnv)
				} else {
					actEnv, exists := inputs["env"]
					inputs["env"] = MergeEnvMap(wfEnv, exists, actEnv)
				}
			}
		}
	}

	return inputs, nil
}

func (e *Executor) requestMetadata(ctx context.Context) map[string]any {
	if ctx != nil {
		if meta, ok := provider.RequestMetadataFromContext(ctx); ok {
			return meta
		}
	}
	if e.runCtx != nil {
		if meta, ok := provider.RequestMetadataFromContext(e.runCtx); ok {
			return meta
		}
	}
	return provider.ResolveRequestMetadata(ctx, e.resolverData)
}

func (e *Executor) effectiveOutputDir(ctx context.Context) string {
	if ctx != nil && runmode.FromContext(ctx) == runmode.API {
		return ""
	}
	if e.runCtx != nil && runmode.FromContext(e.runCtx) == runmode.API {
		return ""
	}
	if e.outputDir != "" {
		return e.outputDir
	}
	if ctx != nil {
		if outDir, ok := provider.OutputDirectoryFromContext(ctx); ok && outDir != "" {
			return outDir
		}
	}
	if e.runCtx != nil {
		if outDir, ok := provider.OutputDirectoryFromContext(e.runCtx); ok && outDir != "" {
			return outDir
		}
	}
	return e.cwd
}

func (e *Executor) buildWorkflowEnvVars(ctx context.Context) map[string]any {
	vars := map[string]any{
		celexp.VarCwd:       e.cwd,
		celexp.VarOutputDir: e.effectiveOutputDir(ctx),
		celexp.VarRequest:   e.requestMetadata(ctx),
	}
	if e.executionData != nil {
		vars[celexp.VarExecution] = e.executionData
	}
	return vars
}

func (e *Executor) resolveWorkflowEnvForAction(
	ctx context.Context,
	action *ExpandedAction,
	forFingerprint bool,
) (map[string]any, error) {
	if action == nil || len(action.WorkflowEnv) == 0 {
		return nil, nil
	}
	env := action.WorkflowEnv
	vars := e.buildWorkflowEnvVars(ctx)

	if !action.WorkflowEnvMaterialized {
		return ResolveWorkflowEnvMap(ctx, env, e.resolverData, vars)
	}
	if !WorkflowEnvHasDeferred(env) {
		return maps.Clone(action.StaticWorkflowEnv), nil
	}
	if e.runCtx == nil {
		deferredEnv, err := ResolveDeferredWorkflowEnvMap(ctx, env, e.resolverData, vars)
		if err != nil {
			return nil, err
		}
		return mergeStaticAndDeferredWorkflowEnv(action.StaticWorkflowEnv, deferredEnv), nil
	}
	if forFingerprint {
		e.fpEnvOnce.Do(func() {
			fpCtx := spec.WithCredentialResolver(
				redact.WithTracker(context.WithoutCancel(e.runCtx), redact.NewTracker()),
				spec.FingerprintCredentialResolver(),
			)
			e.fpWorkflowEnv, e.fpWorkflowEnvErr = ResolveDeferredWorkflowEnvMap(fpCtx, env, e.resolverData, vars)
		})
		if e.fpWorkflowEnvErr != nil {
			return nil, e.fpWorkflowEnvErr
		}
		return mergeStaticAndDeferredWorkflowEnv(action.StaticWorkflowEnv, e.fpWorkflowEnv), nil
	}
	e.liveEnvMu.Lock()
	defer e.liveEnvMu.Unlock()

	retryAfterCancel := e.liveWorkflowEnvErr != nil && ctx.Err() == nil &&
		(errors.Is(e.liveWorkflowEnvErr, context.Canceled) || errors.Is(e.liveWorkflowEnvErr, context.DeadlineExceeded))
	if !e.liveEnvDone || retryAfterCancel {
		evalCtx := e.runCtx
		switch {
		case evalCtx == nil:
			evalCtx = ctx
		case evalCtx.Err() != nil && ctx.Err() == nil:
			evalCtx = context.WithoutCancel(evalCtx)
		case evalCtx.Err() != nil:
			evalCtx = ctx
		}
		e.liveWorkflowEnv, e.liveWorkflowEnvErr = ResolveDeferredWorkflowEnvMap(evalCtx, env, e.resolverData, vars)
		e.liveEnvDone = true
	}
	if e.liveWorkflowEnvErr != nil {
		return nil, e.liveWorkflowEnvErr
	}
	return mergeStaticAndDeferredWorkflowEnv(action.StaticWorkflowEnv, e.liveWorkflowEnv), nil
}

func mergeStaticAndDeferredWorkflowEnv(staticEnv, deferredEnv map[string]any) map[string]any {
	if len(staticEnv) == 0 && len(deferredEnv) == 0 {
		return map[string]any{}
	}
	merged := make(map[string]any, len(staticEnv))
	maps.Copy(merged, staticEnv)
	maps.Copy(merged, deferredEnv)
	return merged
}

// buildAdditionalVars creates the additional variables map for CEL evaluation.
// It includes the __actions namespace and any alias top-level variables.
// Each alias points to the same data as __actions.<actionName> for the aliased action.
func (e *Executor) buildAdditionalVars(aliasMap map[string]string) map[string]any {
	return e.buildAdditionalVarsWithContext(e.runCtx, aliasMap)
}

func (e *Executor) buildAdditionalVarsWithContext(ctx context.Context, aliasMap map[string]string) map[string]any {
	namespace := e.actionContext.GetNamespace()

	additionalVars := map[string]any{
		celexp.VarActions:   namespace,
		celexp.VarCwd:       e.cwd,
		celexp.VarOutputDir: e.effectiveOutputDir(ctx),
		celexp.VarRequest:   e.requestMetadata(ctx),
	}

	// Inject resolver execution metadata when available so action when conditions
	// and provider inputs can read __execution.resolvers.<name>.status, duration, etc.
	if e.executionData != nil {
		additionalVars[celexp.VarExecution] = e.executionData
	}

	// Add aliases as top-level variables
	for alias, actionName := range aliasMap {
		if actionData, ok := namespace[actionName]; ok {
			additionalVars[alias] = actionData
		}
	}

	return additionalVars
}

// buildActionEvalVars returns the CEL variables available to an action's runtime
// retry conditions (retryIf and until), combining buildAdditionalVarsWithContext with any
// forEach iteration bindings when the action is an expanded forEach iteration.
func (e *Executor) buildActionEvalVars(ctx context.Context, action *ExpandedAction, aliasMap map[string]string) map[string]any {
	vars := e.buildAdditionalVarsWithContext(ctx, aliasMap)
	if action != nil && action.IsForEachIteration() && action.ForEachMetadata != nil {
		meta := action.ForEachMetadata
		vars[celexp.VarItem] = meta.Item
		vars[celexp.VarIndex] = meta.Index
		if action.ForEach != nil {
			if action.ForEach.Item != "" {
				vars[action.ForEach.Item] = meta.Item
			}
			if action.ForEach.Index != "" {
				vars[action.ForEach.Index] = meta.Index
			}
		}
	}
	return vars
}

// callResolvedProvider executes a pre-resolved provider snapshot for an action,
// ensuring results and metrics report the exact version selected at lookup time.
func (e *Executor) callResolvedProvider(ctx context.Context, providerName string, prov provider.Provider, provVer string, provFound bool, inputs map[string]any) (*provider.Output, provider.CapturedStreamLogs, error) {
	if e.registry == nil {
		return nil, provider.CapturedStreamLogs{}, fmt.Errorf("no provider registry configured")
	}
	if !provFound || prov == nil {
		return nil, provider.CapturedStreamLogs{}, fmt.Errorf("provider %q not found", providerName)
	}

	// Check for CapabilityAction
	desc := prov.Descriptor()
	hasActionCap := false
	for _, cp := range desc.Capabilities {
		if cp == provider.CapabilityAction {
			hasActionCap = true
			break
		}
	}
	if !hasActionCap {
		return nil, provider.CapturedStreamLogs{}, fmt.Errorf("provider %q does not support action capability", providerName)
	}

	// Set up execution context with action mode, pre-resolved input marker, and
	// a CapturedStreamSink so non-TTY stream chunks stay separate during
	// resultSchema validation.
	sink := &provider.CapturedStreamSink{}
	execCtx := provider.WithCapturedStreamSink(
		provider.WithPreResolvedInputs(provider.WithExecutionMode(ctx, provider.CapabilityAction)),
		sink,
	)

	// Pass through IOStreams from context if available (set by executePhase)
	flushDisplay := func() {}
	if errVals := e.collectSensitiveResolverValues(); len(errVals) > 0 {
		execCtx = provider.WithErrorSensitiveValues(execCtx, errVals)
	}
	sensVals := e.displaySensitiveValues(ctx)
	if len(sensVals) > 0 {
		execCtx = provider.WithStreamSensitiveValues(execCtx, sensVals)
	}
	if streams, ok := provider.IOStreamsFromContext(ctx); ok && streams != nil {
		if !provider.IsFallbackIOStreams(ctx) {
			streams, flushDisplay = wrapStreamsForDisplayWithValues(streams, DisplayTrackerFromContext(ctx), sensVals)
		}
		execCtx = provider.WithIOStreams(execCtx, streams)
	}
	if provVer != "" {
		execCtx = provider.WithResolvedVersion(execCtx, provVer)
	}

	// Create executor and run
	providerExecutor := provider.NewExecutor()
	result, err := providerExecutor.Execute(execCtx, prov, inputs)
	flushDisplay()
	logs := sink.Logs()
	if err != nil {
		if result != nil {
			return &result.Output, logs, err
		}
		return nil, logs, err
	}

	return &result.Output, logs, nil
}

type (
	displayTrackerKey         struct{}
	displayValuesKey          struct{}
	suppressDisplayTrackerKey struct{}
	sensitiveOutputSinkKey    struct{}
)

type displayValuesCarrier struct {
	values []any
}

// WithDisplayValues attaches exact sensitive values (including short scalars
// below redact.MinSecretLength) for live and buffered action display streams.
// Unlike WithDisplayTracker, an explicit empty slice overrides fallback
// collection from Executor.sensitiveResolvers so reveal flags stay honored.
func WithDisplayValues(ctx context.Context, values []any) context.Context {
	if ctx == nil {
		return nil
	}
	cp := append([]any(nil), values...)
	return context.WithValue(ctx, displayValuesKey{}, displayValuesCarrier{values: cp})
}

// DisplayValuesFromContext returns exact sensitive display values stored in
// ctx and whether an explicit override was attached, unless display redaction is
// suppressed for an internal capture scope.
func DisplayValuesFromContext(ctx context.Context) ([]any, bool) {
	if ctx == nil {
		return nil, false
	}
	if suppressed, _ := ctx.Value(suppressDisplayTrackerKey{}).(bool); suppressed {
		return nil, true
	}
	carrier, ok := ctx.Value(displayValuesKey{}).(displayValuesCarrier)
	if !ok {
		return nil, false
	}
	return carrier.values, true
}

func (e *Executor) collectSensitiveResolverValues() []any {
	if e == nil || len(e.sensitiveResolvers) == 0 || len(e.resolverData) == 0 {
		return nil
	}
	vals := make([]any, 0, len(e.sensitiveResolvers))
	for name := range e.sensitiveResolvers {
		if v, ok := e.resolverData[name]; ok && v != nil {
			vals = append(vals, v)
		}
	}
	return vals
}

func (e *Executor) displaySensitiveValues(ctx context.Context) []any {
	if e == nil {
		return nil
	}
	if ctx != nil {
		if suppressed, _ := ctx.Value(suppressDisplayTrackerKey{}).(bool); suppressed {
			return nil
		}
		if vals, ok := DisplayValuesFromContext(ctx); ok {
			return vals
		}
	}
	return e.collectSensitiveResolverValues()
}

func (e *Executor) scrubActionError(err error, tracker *redact.Tracker) error {
	if err == nil {
		return nil
	}
	if vals := e.collectSensitiveResolverValues(); len(vals) > 0 {
		err = redact.DisplayError(err, vals, tracker)
	}
	return tracker.RedactError(err)
}

// sensitiveOutputSink records child workflow output keys marked sensitive: true
// during a single provider invocation so the parent executor can preserve real
// values in __actions.<step>.results.outputs for downstream parent steps while
// masking those keys in ActionResult.Results (CLI/MCP/API/logs).
type sensitiveOutputSink struct {
	mu      sync.Mutex
	keyList []string
}

func (s *sensitiveOutputSink) reset() {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.keyList = nil
}

func (s *sensitiveOutputSink) record(keys []string) {
	if s == nil || len(keys) == 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.keyList = append(s.keyList, keys...)
}

func (s *sensitiveOutputSink) keys() []string {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.keyList) == 0 {
		return nil
	}
	cp := make([]string, len(s.keyList))
	copy(cp, s.keyList)
	return cp
}

func withSensitiveOutputSink(ctx context.Context, sink *sensitiveOutputSink) context.Context {
	if ctx == nil || sink == nil {
		return ctx
	}
	return context.WithValue(ctx, sensitiveOutputSinkKey{}, sink)
}

// RecordSensitiveOutputKeys notifies the enclosing action executor that the
// named keys under the provider's returned "outputs" map hold sensitive values
// that should remain intact in the parent's in-memory __actions namespace while
// being masked in ActionResult.Results.
func RecordSensitiveOutputKeys(ctx context.Context, keys []string) {
	if ctx == nil {
		return
	}
	sink, ok := ctx.Value(sensitiveOutputSinkKey{}).(*sensitiveOutputSink)
	if !ok || sink == nil || len(keys) == 0 {
		return
	}
	sink.record(keys)
}

// splitSensitiveChildOutputs masks sensitive keys in redactedResults["outputs"]
// (even for short or numeric values below redact.MinSecretLength) while building
// an in-memory namespaceResults copy that restores raw values for those keys
// from rawResults["outputs"].
func splitSensitiveChildOutputs(redactedResults, rawResults any, sensitiveKeys []string) (maskedResults, namespaceResults any) {
	redMap, redOK := redactedResults.(map[string]any)
	rawMap, rawOK := rawResults.(map[string]any)
	if !redOK || !rawOK {
		return redactedResults, nil
	}
	rawOutputs, rawOutOK := rawMap["outputs"].(map[string]any)
	if !rawOutOK || len(rawOutputs) == 0 {
		return redactedResults, nil
	}

	redOutputs, _ := redMap["outputs"].(map[string]any)
	maskedOutputs := make(map[string]any, len(rawOutputs))
	nsOutputs := make(map[string]any, len(rawOutputs))

	if redOutputs != nil {
		maps.Copy(maskedOutputs, redOutputs)
		maps.Copy(nsOutputs, redOutputs)
	} else {
		maps.Copy(maskedOutputs, rawOutputs)
		maps.Copy(nsOutputs, rawOutputs)
	}

	for _, key := range sensitiveKeys {
		if rawVal, exists := rawOutputs[key]; exists {
			nsOutputs[key] = rawVal
			if rawVal != nil {
				maskedOutputs[key] = redact.RedactedPlaceholder
			}
		}
	}

	maskedMap := maps.Clone(redMap)
	maskedMap["outputs"] = maskedOutputs

	nsMap := maps.Clone(redMap)
	nsMap["outputs"] = nsOutputs

	return maskedMap, nsMap
}

// WithDisplayTracker attaches a display-only secret Tracker to ctx so live and
// buffered terminal output streams scrub non-credential sensitive values per
// action producer and flush before completion/failure callbacks without mutating
// structured action results or state persistence.
func WithDisplayTracker(ctx context.Context, t *redact.Tracker) context.Context {
	if ctx == nil || t == nil || t.Count() == 0 {
		return ctx
	}
	return context.WithValue(ctx, displayTrackerKey{}, t)
}

func withSuppressDisplayTracker(ctx context.Context) context.Context {
	if ctx == nil {
		return nil
	}
	return context.WithValue(ctx, suppressDisplayTrackerKey{}, true)
}

// DisplayTrackerFromContext returns the display-only Tracker stored in ctx,
// unless ctx is inside an internal retry.until attempt capture scope where
// streams feed condition evaluation and structured results rather than terminal
// output.
func DisplayTrackerFromContext(ctx context.Context) *redact.Tracker {
	if ctx == nil {
		return nil
	}
	if suppressed, _ := ctx.Value(suppressDisplayTrackerKey{}).(bool); suppressed {
		return nil
	}
	t, _ := ctx.Value(displayTrackerKey{}).(*redact.Tracker)
	return t
}

type displayStreamSink struct {
	sw     *redact.StreamWriter
	target io.Writer
}

func (d *displayStreamSink) Write(p []byte) (int, error) { return d.sw.Write(p) }

// WriteDirectiveLine forwards CI workflow directives (such as ::add-mask::) to
// the underlying synchronized target without flushing held-back bytes in d.sw,
// so dynamic mask emission between streamed chunks cannot expose split secrets
// before the producer finishes.
func (d *displayStreamSink) WriteDirectiveLine(line string) error {
	if dlw, ok := d.target.(interface{ WriteDirectiveLine(string) error }); ok {
		return dlw.WriteDirectiveLine(line)
	}
	_, err := io.WriteString(d.target, strings.TrimRight(line, "\r\n")+"\n")
	return err
}

func redactDisplayString(s string, sensVals []any, dt *redact.Tracker) string {
	if len(sensVals) > 0 {
		if masked, ok := redact.DisplayAny(s, sensVals, dt).(string); ok {
			return masked
		}
	}
	return dt.RedactString(s)
}

func wrapStreamsForDisplayWithValues(streams *provider.IOStreams, dt *redact.Tracker, sensitiveValues []any) (*provider.IOStreams, func()) {
	if streams == nil || (len(sensitiveValues) == 0 && (dt == nil || dt.Count() == 0)) {
		return streams, func() {}
	}
	cp := *streams
	var outSW, errSW *redact.StreamWriter
	if streams.Out != nil {
		outTarget := wrapSyncWriter(streams.Out)
		outSW = redact.NewStreamWriterWithValues(outTarget, dt, sensitiveValues)
		cp.Out = &displayStreamSink{sw: outSW, target: outTarget}
	}
	if streams.ErrOut != nil {
		if sameUnderlyingWriter(streams.Out, streams.ErrOut) && outSW != nil {
			cp.ErrOut = cp.Out
		} else {
			errTarget := wrapSyncWriter(streams.ErrOut)
			errSW = redact.NewStreamWriterWithValues(errTarget, dt, sensitiveValues)
			cp.ErrOut = &displayStreamSink{sw: errSW, target: errTarget}
		}
	}
	return &cp, func() {
		_ = outSW.Flush()
		_ = errSW.Flush()
	}
}

// syncWriter serializes concurrent writes to an underlying io.Writer while
// keeping ordinary Write calls strictly byte-preserving. Explicit CI directives
// use WriteDirectiveLine to align onto column 0 after unterminated output.
type syncWriter struct {
	mu          sync.Mutex
	w           io.Writer
	atLineStart bool
}

func wrapSyncWriter(w io.Writer) io.Writer {
	if w == nil {
		return nil
	}
	if _, ok := w.(*syncWriter); ok {
		return w
	}
	return &syncWriter{w: w, atLineStart: true}
}

func (s *syncWriter) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	n, err := s.w.Write(p)
	if n > 0 {
		s.atLineStart = p[n-1] == '\n'
	}
	return n, err
}

// Flush flushes any buffered bytes in the wrapped writer when it implements
// a Flush() error method.
func (s *syncWriter) Flush() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if flusher, ok := s.w.(interface{ Flush() error }); ok {
		return flusher.Flush()
	}
	return nil
}

// WriteDirectiveLine writes a CI workflow directive on its own line, inserting
// a leading newline first when preceding output did not end with '\n'.
func (s *syncWriter) WriteDirectiveLine(line string) error {
	trimmed := strings.TrimRight(line, "\r\n")
	if trimmed == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if dlw, ok := s.w.(interface{ WriteDirectiveLine(string) error }); ok {
		if err := dlw.WriteDirectiveLine(trimmed); err != nil {
			return err
		}
		s.atLineStart = true
		return nil
	}
	if !s.atLineStart {
		if _, err := s.w.Write([]byte{'\n'}); err != nil {
			return err
		}
		s.atLineStart = true
	}
	target := trimmed + "\n"
	n, err := io.WriteString(s.w, target)
	if n > 0 {
		s.atLineStart = target[n-1] == '\n'
	}
	return err
}

func sameUnderlyingWriter(a, b io.Writer) bool {
	if a == nil || b == nil {
		return false
	}
	ta := reflect.TypeOf(a)
	tb := reflect.TypeOf(b)
	if ta != tb || !ta.Comparable() {
		return false
	}
	return a == b
}

func synchronizeIOStreams(streams *provider.IOStreams) *provider.IOStreams {
	if streams == nil {
		return nil
	}
	syncOut := wrapSyncWriter(streams.Out)
	var syncErr io.Writer
	if sameUnderlyingWriter(streams.Out, streams.ErrOut) {
		syncErr = syncOut
	} else {
		syncErr = wrapSyncWriter(streams.ErrOut)
	}
	return &provider.IOStreams{
		Out:    syncOut,
		ErrOut: syncErr,
	}
}

func flushIOStreams(streams *provider.IOStreams) error {
	if streams == nil {
		return nil
	}
	var errs []error
	if flusher, ok := streams.Out.(interface{ Flush() error }); ok {
		if err := flusher.Flush(); err != nil {
			errs = append(errs, err)
		}
	}
	if streams.ErrOut != nil && !sameUnderlyingWriter(streams.Out, streams.ErrOut) {
		if flusher, ok := streams.ErrOut.(interface{ Flush() error }); ok {
			if err := flusher.Flush(); err != nil {
				errs = append(errs, err)
			}
		}
	}
	return errors.Join(errs...)
}

func (e *Executor) streams() *provider.IOStreams {
	if e.activeIOStreams != nil {
		return e.activeIOStreams
	}
	return e.ioStreams
}

func (e *Executor) streamsForAction(actionName string) *provider.IOStreams {
	if e.perActionStreams != nil {
		if streams := e.perActionStreams(actionName); streams != nil {
			return synchronizeIOStreams(streams)
		}
	}
	return e.streams()
}

func (e *Executor) actionStreamsFromContext(ctx context.Context) *provider.IOStreams {
	if !provider.IsFallbackIOStreams(ctx) {
		if streams, ok := provider.IOStreamsFromContext(ctx); ok && streams != nil {
			return streams
		}
	}
	return e.streams()
}

// determineFinalStatus determines the overall execution status.
func (e *Executor) determineFinalStatus(ctx context.Context, mainErr, finallyErr error, result *ExecutionResult) ExecutionStatus {
	if ctx.Err() != nil {
		return ExecutionCancelled
	}

	if len(result.FailedActions) == 0 && mainErr == nil && finallyErr == nil {
		return ExecutionSucceeded
	}

	// Check if all failures were actions with onError:continue
	if mainErr == nil && finallyErr == nil && len(result.FailedActions) > 0 {
		return ExecutionPartialSuccess
	}

	return ExecutionFailed
}

// GetContext returns the action context for inspection.
func (e *Executor) GetContext() *Context {
	return e.actionContext
}

// progress returns the synchronized progress callback initialized by Execute,
// falling back to progressCallback when internal helpers are called directly.
func (e *Executor) progress() ProgressCallback {
	if e.activeProgress != nil {
		return e.activeProgress
	}
	return e.progressCallback
}

// Reset clears the executor state for reuse.
func (e *Executor) Reset() {
	e.actionContext.Reset()
	e.activeProgress = nil
	e.activeIOStreams = nil
	e.runCtx = nil
	e.liveEnvDone = false
	e.liveWorkflowEnv = nil
	e.liveWorkflowEnvErr = nil
	e.fpEnvOnce = sync.Once{}
	e.fpWorkflowEnv = nil
	e.fpWorkflowEnvErr = nil
}

// progressRetryAdapter adapts RetryObserver to RetryCallback.
type progressRetryAdapter struct {
	callback        RetryObserver
	actionName      string
	tracker         *redact.Tracker
	sensitiveValues []any
}

func (a *progressRetryAdapter) OnRetryAttempt(actionName string, attempt, maxAttempts int, err error) {
	if a.callback != nil {
		if len(a.sensitiveValues) > 0 {
			err = redact.DisplayError(err, a.sensitiveValues, a.tracker)
		}
		a.callback.OnRetryAttempt(actionName, attempt, maxAttempts, a.tracker.RedactError(err))
	}
}

// NoOpProgressCallback is a progress callback that does nothing.
// Useful for testing or when progress tracking is not needed.
type NoOpProgressCallback struct{}

func (NoOpProgressCallback) OnActionStart(_, _ string)                  {}
func (NoOpProgressCallback) OnActionComplete(_ string, _ any)           {}
func (NoOpProgressCallback) OnActionFailed(_ string, _ error)           {}
func (NoOpProgressCallback) OnActionSkipped(_, _ string)                {}
func (NoOpProgressCallback) OnActionTimeout(_ string, _ time.Duration)  {}
func (NoOpProgressCallback) OnActionCancelled(_ string)                 {}
func (NoOpProgressCallback) OnRetryAttempt(_ string, _, _ int, _ error) {}
func (NoOpProgressCallback) OnForEachProgress(_ string, _, _ int)       {}
func (NoOpProgressCallback) OnPhaseStart(_ int, _ []string)             {}
func (NoOpProgressCallback) OnPhaseComplete(_ int)                      {}
func (NoOpProgressCallback) OnFinallyStart()                            {}
func (NoOpProgressCallback) OnFinallyComplete()                         {}

// fingerprintScope returns the effective fingerprint scope for an action.
// Returns FingerprintScopeAll when no fingerprint config is set.
func fingerprintScope(act *Action) FingerprintScope {
	if act.Fingerprint == nil {
		return FingerprintScopeAll
	}
	return act.Fingerprint.Scope.OrDefault()
}
