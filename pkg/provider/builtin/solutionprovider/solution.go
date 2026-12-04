// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package solutionprovider

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Masterminds/semver/v3"
	"github.com/go-logr/logr"
	"github.com/google/jsonschema-go/jsonschema"

	"github.com/oakwood-commons/scafctl/pkg/action"
	"github.com/oakwood-commons/scafctl/pkg/contextvars"
	"github.com/oakwood-commons/scafctl/pkg/dryrun"
	"github.com/oakwood-commons/scafctl/pkg/logger"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/provider/schemahelper"
	"github.com/oakwood-commons/scafctl/pkg/redact"
	"github.com/oakwood-commons/scafctl/pkg/resolver"
	"github.com/oakwood-commons/scafctl/pkg/runmode"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/solution/bundler"
	"github.com/oakwood-commons/scafctl/pkg/solution/execute"
	"github.com/oakwood-commons/scafctl/pkg/spec"
)

const (
	// ProviderName is the unique identifier for the solution provider.
	ProviderName = "solution"

	// Version is the semantic version of this provider.
	Version = "1.0.0"

	// MaxActionTargets is the maximum number of target action names accepted in the actions input.
	MaxActionTargets = 100

	// defaultMaxDepth is the default maximum nesting depth for recursive composition.
	defaultMaxDepth = 10
)

// Loader loads a child solution from its absolute local file path. The
// provider locates the file through the solution scope; the default loader
// reads it from the local filesystem.
type Loader interface {
	Get(ctx context.Context, path string) (*solution.Solution, error)
}

// SolutionProvider executes sub-solutions and returns their results.
type SolutionProvider struct {
	loader     Loader
	descriptor *provider.Descriptor

	// mu protects shared solution mutation and the loader.
	mu sync.Mutex
}

// Option configures a SolutionProvider.
type Option func(*SolutionProvider)

// WithLoader sets the loader child solution files are read with, in place of
// the local file loader.
func WithLoader(l Loader) Option {
	return func(p *SolutionProvider) { p.loader = l }
}

// New creates a new SolutionProvider with the given options.
func New(opts ...Option) *SolutionProvider {
	p := &SolutionProvider{}
	for _, opt := range opts {
		opt(p)
	}
	p.descriptor = buildDescriptor()
	return p
}

// Descriptor returns the provider's metadata and schema.
func (p *SolutionProvider) Descriptor() *provider.Descriptor {
	return p.descriptor
}

// Execute runs the sub-solution and returns its results as a structured envelope.
// The input may be *Input (when called via the action Executor which runs Decode)
// or map[string]any (when called directly by the resolver framework).
func (p *SolutionProvider) Execute(ctx context.Context, input any) (*provider.Output, error) {
	var in *Input
	switch v := input.(type) {
	case *Input:
		if v == nil {
			return nil, fmt.Errorf("%s: input cannot be nil", ProviderName)
		}
		in = v
	case map[string]any:
		decoded, err := decodeInput(v)
		if err != nil {
			return nil, err
		}
		var ok bool
		in, ok = decoded.(*Input)
		if !ok {
			return nil, fmt.Errorf("%s: decodeInput returned unexpected type %T", ProviderName, decoded)
		}
	default:
		return nil, fmt.Errorf("%s: expected *Input or map[string]any, got %T", ProviderName, input)
	}

	if len(in.Actions) > MaxActionTargets {
		return nil, fmt.Errorf("%s: 'actions' exceeds maximum of %d items (got %d)", ProviderName, MaxActionTargets, len(in.Actions))
	}

	mode, _ := provider.ExecutionModeFromContext(ctx)
	if in.Actions != nil && mode != provider.CapabilityAction {
		return nil, fmt.Errorf("%s: 'actions' input is only supported in %q capability (got %q)", ProviderName, provider.CapabilityAction, mode)
	}

	if ScopeFromContext(ctx) == nil {
		return nil, fmt.Errorf("%s: %w", ProviderName, ErrNoScope)
	}

	// Ensure a run-scoped redaction tracker is shared between parent and child.
	tracker := redact.FromContext(ctx)
	if tracker == nil {
		tracker = redact.NewTracker()
		ctx = redact.WithTracker(ctx, tracker)
	}

	lgr := logger.FromContext(ctx)

	// The source is a bundle.solutions alias. Redact it from display strings
	// exposed to progress observers, logs, warnings, and errors when the
	// caller marked it secret.
	secretSource := provider.SecretPropertiesFromContext(ctx)["source"]
	if secretSource {
		tracker.Track(in.Source)
	}
	rawSourceVals := make([]string, 0, 2)
	rawSourceVals = append(rawSourceVals, in.Source)
	displaySource := redactSourceDisplay(ctx, in.Source)

	lgr.V(1).Info("loading sub-solution", "source", displaySource)

	run, err := p.locateChild(ctx, in.Source)
	if err != nil {
		scrubbedLoadErr := scrubSourceError(err, tracker, secretSource, rawSourceVals...)
		if in.shouldPropagateErrors() {
			return nil, fmt.Errorf("solution %q: failed to load: %w", displaySource, scrubbedLoadErr)
		}
		return buildLoadFailureOutput(ctx, displaySource, scrubbedLoadErr), nil
	}
	defer run.cleanup()
	rawSourceVals = append(rawSourceVals, run.key)
	if secretSource {
		tracker.Track(run.key)
	}

	// Check circular references — always a hard error regardless of propagateErrors.
	ctx, err = PushAncestor(ctx, run.key)
	if err != nil {
		return nil, scrubSourceError(err, tracker, secretSource, rawSourceVals...)
	}

	// Check depth limit — always a hard error.
	if err := CheckDepth(ctx, in.maxDepthOrDefault()); err != nil {
		return nil, scrubSourceError(err, tracker, secretSource, rawSourceVals...)
	}

	reg, release, err := buildChildRegistry(ctx, run)
	if err != nil {
		scrubbedPluginErr := scrubSourceError(err, tracker, secretSource, rawSourceVals...)
		if in.shouldPropagateErrors() {
			return nil, fmt.Errorf("solution %q: %w", displaySource, scrubbedPluginErr)
		}
		return buildLoadFailureOutput(ctx, displaySource, scrubbedPluginErr), nil
	}
	defer release()

	timeoutDur, _, timeoutErr := in.timeoutDuration()
	if timeoutErr != nil {
		return nil, timeoutErr
	}

	// Validate requested child action targets ahead of dry-run.
	isAction := mode == provider.CapabilityAction
	var filteredWorkflow *action.Workflow
	if isAction && len(in.Actions) > 0 {
		var filterErr error
		filteredWorkflow, filterErr = filterChildActionTargets(run.sol, in.Actions)
		if filterErr != nil {
			scrubbedErr := scrubSourceError(filterErr, tracker, secretSource, rawSourceVals...)
			return buildActionTargetFilterFailure(tracker, displaySource, in, scrubbedErr)
		}
	}

	if provider.DryRunFromContext(ctx) {
		envelope := BuildDryRunEnvelope(isAction)
		return &provider.Output{Data: envelope.ToMap(), Warnings: run.warnings}, nil
	}

	parentWorkDir := resolveParentWorkingDir(ctx)

	// Build isolated context for sub-solution execution.
	subCtx := childContext(ctx, run, displaySource, in.Inputs)

	out, err := p.executeSubSolution(subCtx, mode, displaySource, displaySource, parentWorkDir, run.sol, in, reg, filteredWorkflow, timeoutDur)
	if out != nil && len(run.warnings) > 0 {
		out.Warnings = append(slices.Clone(run.warnings), out.Warnings...)
	}
	return out, err
}

// buildChildRegistry builds the provider registry run executes on with its
// scope's builder. The release function is never nil.
func buildChildRegistry(ctx context.Context, run *childRun) (execute.ProviderLookup, func(), error) {
	if run.scope.Build == nil {
		return nil, func() {}, fmt.Errorf("%s: the solution scope has no child registry builder", ProviderName)
	}
	reg, release, err := run.scope.Build(ctx, run.sol, run.scope.Lock)
	if err != nil {
		return nil, func() {}, err
	}
	if release == nil {
		release = func() {}
	}
	return reg, release, nil
}

// childContext returns the isolated context run executes in: the parent's
// scoped values are masked, and the child's directory, inputs, scope, and
// execution settings are attached.
func childContext(ctx context.Context, run *childRun, displayName string, params map[string]any) context.Context {
	subCtx := buildIsolatedContext(ctx, displayName, params, run.dir)
	subCtx = WithScope(subCtx, run.scope)
	if run.scope.Settings != nil {
		subCtx = provider.WithExecutionSettings(subCtx, run.scope.Settings(run.sol))
	}
	return subCtx
}

var _ dryrun.NestedPlanProvider = (*SolutionProvider)(nil)

type nonRecoverableNestedError struct {
	err error
}

func (e *nonRecoverableNestedError) Error() string { return e.err.Error() }
func (e *nonRecoverableNestedError) Unwrap() error { return e.err }

// GenerateNestedPlan loads the referenced sub-solution, executes its resolvers
// side-effect-free, and builds its recursive WhatIf action plan without invoking
// any child action provider.
func (p *SolutionProvider) GenerateNestedPlan(
	ctx context.Context,
	inputs map[string]any,
	opts dryrun.Options,
) ([]dryrun.WhatIfAction, error) {
	callerCtx := ctx
	ctx = spec.WithCredentialResolver(ctx, spec.PlaceholderCredentialResolver())

	if inputs == nil {
		inputs = map[string]any{}
	}

	tracker := redact.FromContext(ctx)
	if tracker == nil {
		tracker = redact.NewTracker()
		ctx = redact.WithTracker(ctx, tracker)
	}

	secretProps := provider.SecretPropertiesFromContext(ctx)
	rawSecretVals := collectSecretPropertyStrings(inputs, secretProps)
	for _, s := range rawSecretVals {
		tracker.Track(s)
	}
	hasSecretProp := len(secretProps) > 0

	desc := p.Descriptor()
	coercedInputs, err := provider.NewInputResolver(
		provider.WithPreResolvedInputs(ctx),
		desc.Schema,
		desc.SensitiveFields,
	).ResolveInputs(inputs)
	if err != nil {
		return nil, &nonRecoverableNestedError{err: scrubSourceError(err, tracker, hasSecretProp, rawSecretVals...)}
	}
	if desc.Schema != nil && desc.Schema.Properties != nil {
		for k, v := range inputs {
			if _, declared := desc.Schema.Properties[k]; !declared {
				coercedInputs[k] = v
			}
		}
	}

	decoded, err := decodeInput(coercedInputs)
	if err != nil {
		return nil, &nonRecoverableNestedError{err: scrubSourceError(err, tracker, hasSecretProp, rawSecretVals...)}
	}
	in, ok := decoded.(*Input)
	if !ok {
		return nil, &nonRecoverableNestedError{err: fmt.Errorf("%s: decodeInput returned unexpected type %T", ProviderName, decoded)}
	}
	if len(in.Actions) > MaxActionTargets {
		return nil, &nonRecoverableNestedError{
			err: fmt.Errorf("%s: 'actions' exceeds maximum of %d items (got %d)", ProviderName, MaxActionTargets, len(in.Actions)),
		}
	}
	timeoutDur, _, timeoutErr := in.timeoutDuration()
	if timeoutErr != nil {
		return nil, &nonRecoverableNestedError{err: scrubSourceError(timeoutErr, tracker, hasSecretProp, rawSecretVals...)}
	}

	parentSensitiveParams := dryrun.SensitiveInputKeysFromContext(ctx)
	hasDeferredInputs := dryrun.HasDeferredChildInputsFromContext(ctx)
	trackSensitiveParamStrings(tracker, in.Inputs, parentSensitiveParams)

	secretSource := secretProps["source"]
	if secretSource {
		tracker.Track(in.Source)
	}
	rawSourceVals := append([]string{in.Source}, rawSecretVals...)
	scrubAll := secretSource || hasSecretProp
	displaySource := redactSourceDisplay(ctx, in.Source)

	if timeoutDur > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeoutDur)
		defer cancel()
	}

	lgr := logger.FromContext(ctx)
	lgr.V(1).Info("loading sub-solution for dry-run", "source", displaySource)

	shouldPropagate := in.shouldPropagateErrors() && !dryrun.IsPropagateErrorsDeferred(ctx)

	degradeOrFail := func(errTarget, phase string, rawErr error) ([]dryrun.WhatIfAction, error) {
		if callerCtx.Err() != nil {
			return nil, &nonRecoverableNestedError{
				err: fmt.Errorf("solution %q: %w", displaySource, callerCtx.Err()),
			}
		}
		scrubbed := scrubSourceError(rawErr, tracker, scrubAll, rawSourceVals...)
		if shouldPropagate {
			if phase == "" {
				return nil, fmt.Errorf("solution %q: %w", errTarget, scrubbed)
			}
			return nil, fmt.Errorf("solution %q: %s: %w", errTarget, phase, scrubbed)
		}
		note := scrubbed.Error()
		if phase != "" {
			note = fmt.Sprintf("%s: %s", phase, scrubbed.Error())
		}
		dryrun.RecordNestedEntryNote(ctx, note)
		dryrun.RecordNestedWarning(ctx, fmt.Sprintf("sub-solution %q: %s", errTarget, note))
		return nil, nil
	}

	run, err := p.locateChild(ctx, in.Source)
	if err != nil {
		return degradeOrFail(displaySource, "failed to load", err)
	}
	defer run.cleanup()
	rawSourceVals = append(rawSourceVals, run.key)
	if secretSource {
		tracker.Track(run.key)
	}
	for _, w := range run.warnings {
		dryrun.RecordNestedWarning(ctx, w)
	}
	sol := run.sol

	// Circular reference detection and max nesting depth are always hard errors
	// regardless of propagateErrors.
	ctx, err = PushAncestor(ctx, run.key)
	if err != nil {
		return nil, &nonRecoverableNestedError{err: scrubSourceError(err, tracker, scrubAll, rawSourceVals...)}
	}
	if err := CheckDepth(ctx, in.maxDepthOrDefault()); err != nil {
		return nil, &nonRecoverableNestedError{err: scrubSourceError(err, tracker, scrubAll, rawSourceVals...)}
	}

	// The child plans on the registry its scope builds; without a builder it
	// falls back to the caller's registry.
	var lookup execute.ProviderLookup
	childReg := opts.Registry
	if run.scope.Build != nil {
		reg, release, buildErr := buildChildRegistry(ctx, run)
		if buildErr != nil {
			return degradeOrFail(displaySource, "", buildErr)
		}
		defer release()
		lookup, childReg = reg, reg
	} else if pl, ok := opts.Registry.(execute.ProviderLookup); ok {
		lookup = pl
	}

	// Validate requested child action targets and filter explicit actions ahead of
	// child resolver execution.
	var filteredWorkflow *action.Workflow
	switch {
	case len(in.Actions) > 0:
		var filterErr error
		filteredWorkflow, filterErr = filterChildActionTargets(sol, in.Actions)
		if filterErr != nil {
			return degradeOrFail(displaySource, "workflow failed", filterErr)
		}
	case sol.Spec.HasWorkflow():
		var filterErr error
		filteredWorkflow, filterErr = action.FilterWorkflowActions(sol.Spec.Workflow, nil)
		if filterErr != nil {
			return degradeOrFail(displaySource, "workflow failed", filterErr)
		}
	}

	parentWorkDir := resolveParentWorkingDir(ctx)

	subCtx := childContext(ctx, run, displaySource, in.Inputs)
	subCtx = dryrun.WithSensitiveInputKeys(subCtx, nil)
	subCtx = dryrun.WithDeferredChildInputs(subCtx, false, false)
	subCtx = spec.WithCredentialResolver(subCtx, spec.PlaceholderCredentialResolver())

	var descLookup resolver.DescriptorLookup
	if lookup != nil {
		descLookup = lookup.DescriptorLookup()
	}

	childSensitive := taintedChildResolvers(sol, descLookup, parentSensitiveParams)

	executedResolvers := sol.Spec.ResolversToSlice()
	resolverCfg := buildChildResolverConfig(subCtx, executedResolvers)
	switch {
	case in.Resolvers != nil:
		executedResolvers, err = filterResolvers(executedResolvers, in.Resolvers)
		if err != nil {
			return nil, &nonRecoverableNestedError{err: scrubSourceError(err, tracker, scrubAll, rawSourceVals...)}
		}
		resolverCfg.Resolvers = executedResolvers
	case len(in.Actions) > 0 && filteredWorkflow != nil:
		skipOpt := execute.WithSkipValidationDeps(resolverCfg.SkipValidation || resolverCfg.SkipTransform)
		executedResolvers = execute.ResolversForWorkflow(sol, filteredWorkflow, nil, descLookup, skipOpt)
		resolverCfg.Resolvers = executedResolvers
	}

	if len(childSensitive) > 0 && len(executedResolvers) > 0 {
		marked := make([]*resolver.Resolver, len(executedResolvers))
		for i, r := range executedResolvers {
			if r != nil && childSensitive[r.Name] && !r.Sensitive {
				cp := *r
				cp.Sensitive = true
				marked[i] = &cp
			} else {
				marked[i] = r
			}
		}
		executedResolvers = marked
		resolverCfg.Resolvers = executedResolvers
	}

	resolverData := make(map[string]any)
	var resolverCtx *resolver.Context
	if len(executedResolvers) > 0 {
		if lookup == nil {
			return nil, &nonRecoverableNestedError{
				err: fmt.Errorf("%s: no provider registry available for sub-solution %q", ProviderName, displaySource),
			}
		}
		resExecCtx := wrapChildSensitiveDiagnostics(subCtx, childSensitive)
		resResult, resErr := execute.Resolvers(resExecCtx, sol, in.Inputs, lookup, resolverCfg)
		if resErr != nil {
			if callerCtx.Err() != nil {
				return nil, &nonRecoverableNestedError{
					err: fmt.Errorf("solution %q: %w", displaySource, callerCtx.Err()),
				}
			}
			var execErr *execute.ResolverExecutionError
			if errors.As(resErr, &execErr) && execErr.PartialResult != nil {
				if execErr.PartialResult.Data != nil {
					resolverData = execErr.PartialResult.Data
				}
				resolverCtx = execErr.PartialResult.Context
			}

			hasSensitiveChild := len(childSensitive) > 0 || len(execute.SensitiveResolverNames(sol, resolverCtx)) > 0
			var errDetail string
			if hasSensitiveChild {
				errDetail = redact.RedactedPlaceholder
			} else {
				errDetail = scrubSourceError(resErr, tracker, scrubAll, rawSourceVals...).Error()
			}

			// Child timeout expiration leaves subCtx canceled; handle per shouldPropagate
			// and return before invoking dryrun.Generate on an expired context.
			if subCtx.Err() != nil {
				if shouldPropagate && !hasDeferredInputs {
					return nil, fmt.Errorf("solution %q: resolver phase failed: %s", displaySource, errDetail)
				}
				note := fmt.Sprintf("resolver phase failed: %s", errDetail)
				dryrun.RecordNestedEntryNote(ctx, note)
				dryrun.RecordNestedWarning(ctx, fmt.Sprintf("sub-solution %q: %s", displaySource, note))
				return nil, nil
			}

			// Degrade child resolver errors to warnings/notes and continue generating the
			// child's partial action plan, matching parent dry-run behavior across CLI/MCP/API.
			note := fmt.Sprintf("resolver phase failed: %s", errDetail)
			dryrun.RecordNestedEntryNote(ctx, note)
			dryrun.RecordNestedWarning(ctx, fmt.Sprintf("sub-solution %q: %s", displaySource, note))
		} else if resResult != nil {
			resolverData = resResult.Data
			resolverCtx = resResult.Context
		}
	}

	if !sol.Spec.HasWorkflow() || filteredWorkflow == nil {
		return nil, nil
	}

	childActionCtx := subCtx
	if parentWorkDir != "" {
		childActionCtx = provider.WithWorkingDirectory(childActionCtx, parentWorkDir)
	}

	childReport, genErr := dryrun.Generate(childActionCtx, sol, dryrun.Options{
		Registry:           childReg,
		ResolverData:       resolverData,
		ResolverContext:    resolverCtx,
		Verbose:            opts.Verbose,
		Cwd:                parentWorkDir,
		Workflow:           filteredWorkflow,
		SensitiveResolvers: childSensitive,
	})
	if genErr != nil {
		if callerCtx.Err() != nil {
			return nil, &nonRecoverableNestedError{
				err: fmt.Errorf("solution %q: %w", displaySource, callerCtx.Err()),
			}
		}
		var nonRec *nonRecoverableNestedError
		if errors.As(genErr, &nonRec) || shouldPropagate {
			return nil, scrubSourceError(genErr, tracker, scrubAll, rawSourceVals...)
		}
		return degradeOrFail(displaySource, "workflow failed", genErr)
	}

	for _, wn := range childReport.Warnings {
		if strings.HasPrefix(wn, "sub-solution ") {
			dryrun.RecordNestedWarning(ctx, wn)
		} else {
			dryrun.RecordNestedWarning(ctx, fmt.Sprintf("sub-solution %q: %s", displaySource, wn))
		}
	}

	return childReport.ActionPlan, nil
}

func collectSecretPropertyStrings(inputs map[string]any, secretProps map[string]bool) []string {
	if len(inputs) == 0 || len(secretProps) == 0 {
		return nil
	}
	var out []string
	var walk func(v any)
	walk = func(v any) {
		switch typed := v.(type) {
		case string:
			if typed != "" {
				out = append(out, typed)
			}
		case []string:
			for _, s := range typed {
				if s != "" {
					out = append(out, s)
				}
			}
		case []any:
			for _, item := range typed {
				walk(item)
			}
		case map[string]any:
			for _, elem := range typed {
				walk(elem)
			}
		case map[string]string:
			for _, elem := range typed {
				if elem != "" {
					out = append(out, elem)
				}
			}
		}
	}
	for k, isSec := range secretProps {
		if !isSec || k == "inputs" {
			continue
		}
		walk(inputs[k])
	}
	return out
}

func trackSensitiveParamStrings(tracker *redact.Tracker, params map[string]any, sensitiveKeys map[string]bool) {
	if tracker == nil || len(params) == 0 || len(sensitiveKeys) == 0 {
		return
	}
	for k, v := range params {
		if sensitiveKeys[k] {
			tracker.TrackValue(v)
		}
	}
}

var errRedactedDiagnostic = errors.New(redact.RedactedPlaceholder)

// wrapChildSensitiveDiagnostics wraps ctx's structured logger so child resolvers
// marked sensitive (or tainted by sensitive parent parameters) mask data-bearing
// log fields and bound WithValues fields even for numeric or sub-MinSecretLength
// parameter values, without altering provider errors returned to execution logic.
func wrapChildSensitiveDiagnostics(
	ctx context.Context,
	sensitiveResolvers map[string]bool,
) context.Context {
	var baseSink logr.LogSink
	if baseLgr := logger.FromContext(ctx); baseLgr != nil {
		baseSink = baseLgr.GetSink()
	}
	wrappedLgr := logr.New(&childSensitiveLogSink{
		sink:               baseSink,
		sensitiveResolvers: sensitiveResolvers,
	})
	return logger.WithLogger(ctx, &wrappedLgr)
}

type childSensitiveLogSink struct {
	sink               logr.LogSink
	sensitiveResolvers map[string]bool
	pendingNames       []string
	pendingKVs         []any
	sensitive          bool
}

var _ logr.LogSink = (*childSensitiveLogSink)(nil)

func (s *childSensitiveLogSink) Init(info logr.RuntimeInfo) {
	if s.sink != nil {
		s.sink.Init(info)
	}
}

func (s *childSensitiveLogSink) Enabled(level int) bool {
	if s.sink == nil {
		return false
	}
	return s.sink.Enabled(level)
}

func (s *childSensitiveLogSink) targetSink() logr.LogSink {
	if s.sink == nil {
		return nil
	}
	target := s.sink
	for _, n := range s.pendingNames {
		target = target.WithName(n)
	}
	if len(s.pendingKVs) > 0 {
		target = target.WithValues(s.pendingKVs...)
	}
	return target
}

func (s *childSensitiveLogSink) Info(level int, msg string, keysAndValues ...any) {
	target := s.targetSink()
	if target == nil {
		return
	}
	if s.sensitive && len(keysAndValues) > 0 {
		keysAndValues = redactSensitiveLogKVs(keysAndValues)
	}
	target.Info(level, msg, keysAndValues...)
}

func (s *childSensitiveLogSink) Error(err error, msg string, keysAndValues ...any) {
	target := s.targetSink()
	if target == nil {
		return
	}
	if s.sensitive {
		if err != nil {
			err = errRedactedDiagnostic
		}
		if len(keysAndValues) > 0 {
			keysAndValues = redactSensitiveLogKVs(keysAndValues)
		}
	}
	target.Error(err, msg, keysAndValues...)
}

func (s *childSensitiveLogSink) WithValues(keysAndValues ...any) logr.LogSink {
	nextSensitive := s.sensitive
	for i := 0; i+1 < len(keysAndValues); i += 2 {
		key, ok := keysAndValues[i].(string)
		if !ok {
			continue
		}
		switch key {
		case "sensitive":
			if b, ok := keysAndValues[i+1].(bool); ok && b {
				nextSensitive = true
			}
		case "resolver":
			if name, ok := keysAndValues[i+1].(string); ok && s.sensitiveResolvers[name] {
				nextSensitive = true
			}
		}
	}

	if !nextSensitive {
		var cpNames []string
		if len(s.pendingNames) > 0 {
			cpNames = make([]string, len(s.pendingNames))
			copy(cpNames, s.pendingNames)
		}
		combined := make([]any, 0, len(s.pendingKVs)+len(keysAndValues))
		combined = append(combined, s.pendingKVs...)
		combined = append(combined, keysAndValues...)
		return &childSensitiveLogSink{
			sink:               s.sink,
			sensitiveResolvers: s.sensitiveResolvers,
			pendingNames:       cpNames,
			pendingKVs:         combined,
			sensitive:          false,
		}
	}

	nextInner := s.sink
	if nextInner != nil {
		for _, n := range s.pendingNames {
			nextInner = nextInner.WithName(redactSensitiveLoggerName(n))
		}
		if len(s.pendingKVs) > 0 {
			nextInner = nextInner.WithValues(redactSensitiveLogKVs(s.pendingKVs)...)
		}
		if len(keysAndValues) > 0 {
			nextInner = nextInner.WithValues(redactSensitiveLogKVs(keysAndValues)...)
		}
	}
	return &childSensitiveLogSink{
		sink:               nextInner,
		sensitiveResolvers: s.sensitiveResolvers,
		sensitive:          true,
	}
}

func (s *childSensitiveLogSink) WithName(name string) logr.LogSink {
	if !s.sensitive {
		cpNames := make([]string, len(s.pendingNames)+1)
		copy(cpNames, s.pendingNames)
		cpNames[len(s.pendingNames)] = name
		var cpPending []any
		if len(s.pendingKVs) > 0 {
			cpPending = make([]any, len(s.pendingKVs))
			copy(cpPending, s.pendingKVs)
		}
		return &childSensitiveLogSink{
			sink:               s.sink,
			sensitiveResolvers: s.sensitiveResolvers,
			pendingNames:       cpNames,
			pendingKVs:         cpPending,
			sensitive:          false,
		}
	}
	var nextInner logr.LogSink
	if s.sink != nil {
		nextInner = s.sink.WithName(redactSensitiveLoggerName(name))
	}
	return &childSensitiveLogSink{
		sink:               nextInner,
		sensitiveResolvers: s.sensitiveResolvers,
		sensitive:          true,
	}
}

func redactSensitiveLoggerName(name string) string {
	if strings.HasPrefix(name, "solution:") {
		return "solution:" + redact.RedactedPlaceholder
	}
	return redact.RedactedPlaceholder
}

func redactSensitiveLogKVs(keysAndValues []any) []any {
	cp := make([]any, len(keysAndValues))
	copy(cp, keysAndValues)
	for i := 0; i+1 < len(cp); i += 2 {
		key, ok := cp[i].(string)
		if !ok || !isSafeSensitiveLogMetadataKey(key) {
			cp[i+1] = redact.RedactedPlaceholder
		}
	}
	return cp
}

func isSafeSensitiveLogMetadataKey(key string) bool {
	switch key {
	case "resolver", "phase", "sensitive", "step",
		"provider", "operation", "method", "statusCode", "status",
		"duration", "providerCalls", "failedAttempts", "onError",
		"index", "itemCount", "concurrency", "attempt", "maxAttempts",
		"interval", "page", "strategy", "backup", "count", "selected",
		"targetActions", "phases", "total_phases", "resolvedCount":
		return true
	default:
		return false
	}
}

func taintedChildResolvers(sol *solution.Solution, descLookup resolver.DescriptorLookup, sensitiveParams map[string]bool) map[string]bool {
	if sol == nil || len(sol.Spec.Resolvers) == 0 {
		return nil
	}

	seed := make(map[string]bool)
	for rName, r := range sol.Spec.Resolvers {
		if r == nil {
			continue
		}
		if r.Sensitive || (len(sensitiveParams) > 0 && resolverReadsSensitiveParam(rName, r, sol.Spec.Calls, sensitiveParams)) {
			seed[rName] = true
		}
	}
	if len(seed) == 0 {
		return nil
	}

	return resolver.SensitiveTransitiveDependents(sol.Spec.ResolversToSlice(), descLookup, sol.Spec.Calls, seed)
}

func resolverReadsSensitiveParam(
	resolverName string,
	r *resolver.Resolver,
	calls map[string]*spec.Call,
	sensitiveParams map[string]bool,
) bool {
	checkStep := func(prov, callName string, inputs, args map[string]*spec.ValueRef) bool {
		switch {
		case prov == "parameter":
			return parameterStepReadsSensitive(resolverName, inputs, sensitiveParams)
		case callName != "":
			if def, ok := calls[callName]; ok && def != nil && def.Provider == "parameter" {
				return parameterCallReadsSensitive(resolverName, def, args, sensitiveParams)
			}
		}
		return false
	}

	if r.Resolve != nil {
		for i := range r.Resolve.With {
			s := &r.Resolve.With[i]
			if checkStep(s.Provider, s.Call, s.Inputs, s.Args) {
				return true
			}
		}
	}
	if r.Transform != nil {
		for i := range r.Transform.With {
			s := &r.Transform.With[i]
			if checkStep(s.Provider, s.Call, s.Inputs, s.Args) {
				return true
			}
		}
	}
	if r.Validate != nil {
		for i := range r.Validate.With {
			s := &r.Validate.With[i]
			if checkStep(s.Provider, s.Call, s.Inputs, s.Args) {
				return true
			}
		}
	}
	return false
}

func parameterCallReadsSensitive(
	resolverName string,
	def *spec.Call,
	args map[string]*spec.ValueRef,
	sensitiveParams map[string]bool,
) bool {
	if parameterStepReadsSensitive(resolverName, def.Inputs, sensitiveParams) {
		return true
	}
	for _, argVR := range args {
		if argVR == nil {
			continue
		}
		if s, ok := argVR.Literal.(string); ok && sensitiveParams[s] {
			return true
		}
	}
	return false
}

func parameterStepReadsSensitive(resolverName string, inputs map[string]*spec.ValueRef, sensitiveParams map[string]bool) bool {
	if len(inputs) == 0 {
		return sensitiveParams[resolverName]
	}
	if allVR := inputs["all"]; allVR != nil {
		if b, ok := allVR.Literal.(bool); !ok || b {
			return true
		}
	}
	keyVR := inputs["key"]
	keysVR := inputs["keys"]
	if keyVR == nil && keysVR == nil {
		return sensitiveParams[resolverName]
	}
	if keyVR != nil {
		s, ok := keyVR.Literal.(string)
		if !ok || sensitiveParams[s] {
			return true
		}
	}
	if keysVR != nil {
		switch arr := keysVR.Literal.(type) {
		case []any:
			for _, item := range arr {
				s, ok := item.(string)
				if !ok || sensitiveParams[s] {
					return true
				}
			}
			return false
		case []string:
			for _, s := range arr {
				if sensitiveParams[s] {
					return true
				}
			}
			return false
		default:
			return true
		}
	}
	return false
}

func extractChildBundle(ctx context.Context, bundleData []byte) (string, func(), error) {
	noop := func() {}
	prefix := settings.SanitizeBinaryName(settings.BinaryNameFromContext(ctx)) + "-bundle-*"
	dir, err := os.MkdirTemp("", prefix)
	if err != nil {
		return "", noop, fmt.Errorf("creating temp directory for bundle: %w", err)
	}
	cleanup := func() { _ = os.RemoveAll(dir) }

	manifest, err := bundler.ExtractBundleTarLimited(bundleData, dir, bundler.DefaultMaxBundleSize)
	if err != nil {
		cleanup()
		return "", noop, fmt.Errorf("extracting bundle: %w", err)
	}

	if lgr := logger.FromContext(ctx); lgr != nil {
		lgr.V(1).Info("extracted sub-solution bundle", "files", len(manifest.Files), "dir", dir)
	}
	return dir, cleanup, nil
}

// resolveParentWorkingDir captures the caller's logical working directory
// before isolatedContext masks it, preferring WorkingDirectoryFromContext,
// then an enclosing action executor's Cwd, then InvokingDirectoryFromContext,
// and finally os.Getwd(). Multi-tenant API executions always return "".
func resolveParentWorkingDir(ctx context.Context) string {
	if runmode.FromContext(ctx) == runmode.API {
		return ""
	}
	if cwd, ok := provider.WorkingDirectoryFromContext(ctx); ok && cwd != "" {
		return cwd
	}
	if inherited, ok := action.InheritedExecutorConfigFromContext(ctx); ok && inherited.Cwd != "" {
		return inherited.Cwd
	}
	if cwd, ok := provider.InvokingDirectoryFromContext(ctx); ok {
		return cwd
	}
	if cwd, err := os.Getwd(); err == nil {
		return cwd
	}
	return ""
}

// resolveChildInvokingDir determines the invoking directory to expose as __cwd
// in child resolvers before isolatedContext masks parent directory keys,
// without setting WorkingDirectory on the child resolver context.
func resolveChildInvokingDir(ctx context.Context) (string, bool) {
	if runmode.FromContext(ctx) == runmode.API {
		return "", true
	}
	if dir, ok := provider.InvokingDirectoryFromContext(ctx); ok {
		return dir, true
	}
	if cwd, ok := provider.WorkingDirectoryFromContext(ctx); ok && cwd != "" {
		return cwd, true
	}
	if inherited, ok := action.InheritedExecutorConfigFromContext(ctx); ok && inherited.Cwd != "" {
		return inherited.Cwd, true
	}
	return "", false
}

// normalizeSolutionNames populates map-key-derived Name fields on resolvers and
// workflow actions and merges declared bundle plugin defaults under p.mu so
// concurrent executions sharing an in-memory *solution.Solution never race on
// initial mutation.
func (p *SolutionProvider) normalizeSolutionNames(sol *solution.Solution) {
	if sol == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for name, r := range sol.Spec.Resolvers {
		if r != nil && r.Name != name {
			r.Name = name
		}
	}
	if sol.Spec.Workflow != nil {
		for name, a := range sol.Spec.Workflow.Actions {
			if a != nil && a.Name != name {
				a.Name = name
			}
		}
		for name, a := range sol.Spec.Workflow.Finally {
			if a != nil && a.Name != name {
				a.Name = name
			}
		}
	}
	if len(sol.Bundle.Plugins) > 0 {
		mergeChildPluginDefaults(sol)
	}
}

func mergeChildPluginDefaults(sol *solution.Solution) {
	defaultsMap := make(map[string]map[string]*spec.ValueRef)
	for _, plug := range sol.Bundle.Plugins {
		if plug.Kind == solution.PluginKindProvider && len(plug.Defaults) > 0 {
			defaultsMap[plug.LocalName()] = plug.Defaults
		}
	}
	if len(defaultsMap) == 0 {
		return
	}

	// Pre-initialize nil Inputs maps on resolver steps whose provider declares
	// defaults so bundler.MergePluginDefaults populates steps that omitted `inputs:`.
	visitResolverStepInputs(sol, func(prov string, inputs *map[string]*spec.ValueRef) {
		if *inputs == nil && len(defaultsMap[prov]) > 0 {
			*inputs = make(map[string]*spec.ValueRef)
		}
	})

	hasNilAction := false
	if sol.Spec.Workflow != nil {
		for _, a := range sol.Spec.Workflow.Actions {
			if a == nil {
				hasNilAction = true
				break
			}
		}
	}
	if !hasNilAction {
		bundler.MergePluginDefaults(sol)
	} else {
		visitResolverStepInputs(sol, func(prov string, inputs *map[string]*spec.ValueRef) {
			applyStepDefaults(inputs, defaultsMap[prov])
		})
		for _, a := range sol.Spec.Workflow.Actions {
			if a != nil {
				applyStepDefaults(&a.Inputs, defaultsMap[a.Provider])
			}
		}
	}

	if sol.Spec.Workflow != nil {
		for _, a := range sol.Spec.Workflow.Finally {
			if a != nil {
				applyStepDefaults(&a.Inputs, defaultsMap[a.Provider])
			}
		}
	}
}

func visitResolverStepInputs(sol *solution.Solution, fn func(provider string, inputs *map[string]*spec.ValueRef)) {
	for _, r := range sol.Spec.Resolvers {
		if r == nil {
			continue
		}
		if r.Resolve != nil {
			for i := range r.Resolve.With {
				fn(r.Resolve.With[i].Provider, &r.Resolve.With[i].Inputs)
			}
		}
		if r.Transform != nil {
			for i := range r.Transform.With {
				fn(r.Transform.With[i].Provider, &r.Transform.With[i].Inputs)
			}
		}
		if r.Validate != nil {
			for i := range r.Validate.With {
				fn(r.Validate.With[i].Provider, &r.Validate.With[i].Inputs)
			}
		}
	}
}

func applyStepDefaults(inputs *map[string]*spec.ValueRef, defaults map[string]*spec.ValueRef) {
	if len(defaults) == 0 {
		return
	}
	if *inputs == nil {
		*inputs = make(map[string]*spec.ValueRef, len(defaults))
	}
	for k, v := range defaults {
		if _, exists := (*inputs)[k]; !exists {
			(*inputs)[k] = v
		}
	}
}

// executeSubSolution runs the child solution through the shared execute.Resolvers
// and (in CapabilityAction mode) execute.Actions pipelines.
func (p *SolutionProvider) executeSubSolution(
	ctx context.Context,
	mode provider.Capability,
	displayName string,
	displaySource string,
	parentWorkDir string,
	sol *solution.Solution,
	in *Input,
	reg execute.ProviderLookup,
	filteredWorkflow *action.Workflow,
	timeoutDur time.Duration,
) (*provider.Output, error) {
	lgr := logger.FromContext(ctx)
	tracker := redact.FromContext(ctx)
	isAction := mode == provider.CapabilityAction
	parentCtx := ctx

	// Apply timeout if specified across both resolver and workflow phases.
	if timeoutDur > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeoutDur)
		defer cancel()
	}

	executedResolvers := sol.Spec.ResolversToSlice()
	resolverCfg := buildChildResolverConfig(ctx, executedResolvers)
	switch {
	case in.Resolvers != nil:
		var err error
		executedResolvers, err = filterResolvers(executedResolvers, in.Resolvers)
		if err != nil {
			return nil, err
		}
		resolverCfg.Resolvers = executedResolvers
	case isAction && len(in.Actions) > 0:
		var lookup resolver.DescriptorLookup
		if reg != nil {
			lookup = reg.DescriptorLookup()
		}
		skipOpt := execute.WithSkipValidationDeps(resolverCfg.SkipValidation || resolverCfg.SkipTransform)
		executedResolvers = execute.ResolversForWorkflow(sol, filteredWorkflow, nil, lookup, skipOpt)
		resolverCfg.Resolvers = executedResolvers
	}

	resolverData := make(map[string]any)
	var (
		resolverErrors  []ResolverError
		resolverCtx     *resolver.Context
		resolverElapsed time.Duration
	)

	if len(executedResolvers) > 0 {
		lgr.V(1).Info("executing sub-solution resolvers", "count", len(executedResolvers), "selected", len(in.Resolvers), "targetActions", len(in.Actions))
	}

	resResult, resErr := execute.Resolvers(ctx, sol, in.Inputs, reg, resolverCfg)
	if resErr != nil {
		if parentCtx.Err() != nil {
			return nil, fmt.Errorf("solution %q: %w", displaySource, parentCtx.Err())
		}

		var execErr *execute.ResolverExecutionError
		if errors.As(resErr, &execErr) && execErr.PartialResult != nil {
			resolverData = execErr.PartialResult.Data
			resolverCtx = execErr.PartialResult.Context
		}

		resolverErrors = append(resolverErrors, ResolverError{
			Resolver: "_executor",
			Message:  tracker.RedactString(resErr.Error()),
		})

		if in.shouldPropagateErrors() {
			if isAction {
				return nil, fmt.Errorf("solution %q: resolver phase failed: %w", displaySource, tracker.RedactError(resErr))
			}
			return nil, fmt.Errorf("solution %q: resolver execution failed: %w", displaySource, tracker.RedactError(resErr))
		}

		if isAction {
			sanitized := execute.SanitizeResolverDataForResponse(sol, resolverCtx, resolverData, tracker)
			envelope := BuildActionEnvelope(sanitized, nil, resolverErrors)
			return &provider.Output{
				Data: envelope.ToMap(),
				Warnings: []string{
					fmt.Sprintf("sub-solution %q resolver phase failed", displaySource),
				},
			}, nil
		}

		envelope := BuildFromEnvelope(resolverData, resolverErrors)
		return &provider.Output{
			Data: envelope.ToMap(),
			Warnings: []string{
				fmt.Sprintf("sub-solution %q had %d resolver error(s)", displaySource, len(resolverErrors)),
			},
		}, nil
	}

	resolverData = resResult.Data
	resolverCtx = resResult.Context
	resolverElapsed = resResult.Elapsed

	if !isAction {
		envelope := BuildFromEnvelope(resolverData, resolverErrors)
		return &provider.Output{Data: envelope.ToMap()}, nil
	}

	// CapabilityAction always returns an action envelope (including success: bool)
	// even when the child solution defines no workflow. Sanitize sensitive and
	// credential-backed child resolvers before exposing them in action results.
	if !sol.Spec.HasWorkflow() {
		sanitized := execute.SanitizeResolverDataForResponse(sol, resolverCtx, resolverData, tracker)
		envelope := BuildActionEnvelope(sanitized, nil, resolverErrors)
		return &provider.Output{Data: envelope.ToMap()}, nil
	}

	lgr.V(1).Info("executing sub-solution workflow")

	childActionCtx := ctx
	if parentWorkDir != "" {
		childActionCtx = provider.WithWorkingDirectory(childActionCtx, parentWorkDir)
	}
	actionCfg := buildChildActionConfig(childActionCtx, displayName, parentWorkDir, resolverCtx, executedResolvers, resolverElapsed)
	actionCfg.TargetActions = in.Actions
	actResult, actErr := execute.Actions(childActionCtx, sol, resolverData, reg, actionCfg)

	var workflowResult *WorkflowResult
	if actResult != nil && actResult.Result != nil {
		workflowResult = buildWorkflowResult(actResult.Result)
	} else if actErr != nil {
		var execErr *execute.ActionExecutionError
		if errors.As(actErr, &execErr) && execErr.PartialResult != nil {
			workflowResult = buildWorkflowResult(execErr.PartialResult)
		}
	}

	if actErr != nil {
		if parentCtx.Err() != nil {
			return nil, fmt.Errorf("solution %q: %w", displaySource, parentCtx.Err())
		}
		if in.shouldPropagateErrors() {
			return nil, fmt.Errorf("solution %q: workflow failed: %w", displaySource, tracker.RedactError(actErr))
		}
		if workflowResult == nil || (workflowResult.FinalStatus == string(action.ExecutionFailed) && len(workflowResult.FailedActions) == 0) {
			resolverErrors = append(resolverErrors, ResolverError{
				Resolver: "_workflow",
				Message:  tracker.RedactString(actErr.Error()),
			})
		}
	}

	sanitized := execute.SanitizeResolverDataForResponse(sol, resolverCtx, resolverData, tracker)
	envelope := BuildActionEnvelope(sanitized, workflowResult, resolverErrors)
	output := &provider.Output{Data: envelope.ToMap()}

	if envelope.Status == "failed" {
		output.Warnings = []string{
			fmt.Sprintf("sub-solution %q failed", displaySource),
		}
	}

	return output, nil
}

// buildChildResolverConfig derives resolver execution settings from context and
// caps timeouts against any remaining context deadline.
func buildChildResolverConfig(ctx context.Context, resolvers []*resolver.Resolver) execute.ResolverExecutionConfig {
	cfg := execute.ResolverExecutionConfigFromContext(ctx)
	cfg.Resolvers = resolvers

	if deadline, ok := ctx.Deadline(); ok {
		if remaining := time.Until(deadline); remaining > 0 {
			if cfg.Timeout == 0 || remaining < cfg.Timeout {
				cfg.Timeout = remaining
			}
			if cfg.PhaseTimeout == 0 || remaining < cfg.PhaseTimeout {
				cfg.PhaseTimeout = remaining
			}
		}
	}
	return cfg
}

// buildChildActionConfig derives action execution settings from application
// config and any enclosing parent action.Executor, wrapping parent progress
// callbacks with the child solution's redacted display name prefix.
func buildChildActionConfig(
	ctx context.Context,
	displayName string,
	parentWorkDir string,
	resolverCtx *resolver.Context,
	executedResolvers []*resolver.Resolver,
	resolverElapsed time.Duration,
) execute.ActionExecutionConfig {
	cfg := execute.ActionExecutionConfigFromContext(ctx)
	if outDir, hasOutDir := provider.OutputDirectoryFromContext(ctx); hasOutDir {
		cfg.OutputDir = outDir
	}

	if inherited, ok := action.InheritedExecutorConfigFromContext(ctx); ok {
		// Inherit the enclosing executor's effective output directory (including
		// an explicit opt-out to CWD when OutputDirectory is absent on ctx) rather
		// than reapplying the application config default.
		outDir, _ := provider.OutputDirectoryFromContext(ctx)
		cfg.OutputDir = outDir

		if inherited.DefaultTimeout > 0 {
			cfg.DefaultTimeout = inherited.DefaultTimeout
		}
		if inherited.GracePeriod > 0 {
			cfg.GracePeriod = inherited.GracePeriod
		}
		if inherited.MaxConcurrency >= 0 {
			cfg.MaxConcurrency = inherited.MaxConcurrency
		}
		if inherited.Cwd != "" {
			cfg.Cwd = inherited.Cwd
		}
		if inherited.IOStreams != nil {
			cfg.IOStreams = inherited.IOStreams
		}
		if inherited.ProgressCallback != nil {
			cfg.ProgressCallback = action.NewSolutionProgressCallback(
				inherited.ProgressCallback,
				redactSourceDisplay(ctx, displayName),
			)
		}
	}
	if parentWorkDir != "" {
		cfg.Cwd = parentWorkDir
	}

	if cfg.IOStreams == nil && !provider.IsFallbackIOStreams(ctx) {
		if streams, ok := provider.IOStreamsFromContext(ctx); ok && streams != nil {
			cfg.IOStreams = streams
		}
	}

	if deadline, ok := ctx.Deadline(); ok {
		if remaining := time.Until(deadline); remaining > 0 && (cfg.DefaultTimeout == 0 || remaining < cfg.DefaultTimeout) {
			cfg.DefaultTimeout = remaining
		}
	}

	cfg.ResolverContext = resolverCtx
	if resolverCtx != nil {
		cfg.ExecutionData = execute.BuildExecutionData(resolverCtx, executedResolvers, resolverElapsed)
	}

	return cfg
}

func filterChildActionTargets(sol *solution.Solution, targets []string) (*action.Workflow, error) {
	if sol == nil || !sol.Spec.HasWorkflow() {
		var name string
		if sol != nil {
			name = sol.Metadata.Name
		}
		return nil, fmt.Errorf("solution %q has no workflow defined", name)
	}
	return action.FilterWorkflowActions(sol.Spec.Workflow, targets)
}

func buildActionTargetFilterFailure(tracker *redact.Tracker, displaySource string, in *Input, filterErr error) (*provider.Output, error) {
	redactedErr := tracker.RedactError(filterErr)
	if in.shouldPropagateErrors() {
		return nil, fmt.Errorf("solution %q: workflow failed: %w", displaySource, redactedErr)
	}
	envelope := BuildActionEnvelope(nil, nil, []ResolverError{{Resolver: "_workflow", Message: tracker.RedactString(redactedErr.Error())}})
	return &provider.Output{
		Data:     envelope.ToMap(),
		Warnings: []string{fmt.Sprintf("sub-solution %q failed", displaySource)},
	}, nil
}

func describeWhatIf(ctx context.Context, input any) (string, error) {
	var src string
	var actions []string
	switch v := input.(type) {
	case *Input:
		if v != nil {
			src, actions = v.Source, v.Actions
		}
	case map[string]any:
		src, _ = v["source"].(string)
		switch arr := v["actions"].(type) {
		case []string:
			actions = arr
		case []any:
			for _, item := range arr {
				if s, ok := item.(string); ok {
					actions = append(actions, s)
				}
			}
		case string:
			if arr == redact.RedactedPlaceholder {
				actions = []string{arr}
			}
		}
	}
	base := "Would execute sub-solution"
	if src != "" {
		base = fmt.Sprintf("Would execute solution %q", redactSourceDisplay(ctx, src))
	}
	if len(actions) == 0 {
		return base, nil
	}
	if t := redact.FromContext(ctx); t != nil {
		actions = t.RedactSlice(actions)
	}
	return fmt.Sprintf("%s (actions: %s)", base, strings.Join(actions, ", ")), nil
}

// buildLoadFailureOutput constructs a degraded envelope for load/parse failures
// when propagateErrors is false. The envelope reports status "failed" with the
// error detail, allowing the parent to continue execution.
func buildLoadFailureOutput(ctx context.Context, src string, loadErr error) *provider.Output {
	errMsg := redact.FromContext(ctx).RedactString(fmt.Sprintf("%s: %s", src, loadErr.Error()))
	errors := []ResolverError{{
		Resolver: "_loader",
		Message:  errMsg,
	}}

	mode, _ := provider.ExecutionModeFromContext(ctx)
	var envelope *Envelope
	if mode == provider.CapabilityAction {
		envelope = BuildActionEnvelope(nil, nil, errors)
	} else {
		envelope = BuildFromEnvelope(nil, errors)
	}

	return &provider.Output{
		Data: envelope.ToMap(),
		Warnings: []string{
			fmt.Sprintf("sub-solution failed to load: %s", errMsg),
		},
	}
}

// redactSourceDisplay scrubs tracked credentials (and secret-marked source
// inputs) from a raw or canonical source string before exposing it in progress
// prefixes, logger names, warnings, or error messages.
func redactSourceDisplay(ctx context.Context, s string) string {
	if provider.SecretPropertiesFromContext(ctx)["source"] {
		return redact.RedactedPlaceholder
	}
	if t := redact.FromContext(ctx); t != nil {
		return t.RedactString(s)
	}
	return s
}

type scrubbedSourceError struct {
	msg   string
	cause error
}

func (e *scrubbedSourceError) Error() string        { return e.msg }
func (e *scrubbedSourceError) Is(target error) bool { return errors.Is(e.cause, target) }
func (e *scrubbedSourceError) As(target any) bool   { return errors.As(e.cause, target) }

// scrubSourceError redacts tracked secrets from err and, when secretSource is
// true, also replaces any short (< redact.MinSecretLength) raw source tokens
// while preserving errors.Is and errors.As matching on the underlying cause.
func scrubSourceError(err error, tracker *redact.Tracker, secretSource bool, rawVals ...string) error {
	if err == nil {
		return nil
	}
	err = tracker.RedactError(err)
	if !secretSource {
		return err
	}
	msg := err.Error()
	changed := false
	for _, raw := range rawVals {
		if raw != "" && strings.Contains(msg, raw) {
			msg = strings.ReplaceAll(msg, raw, redact.RedactedPlaceholder)
			changed = true
		}
	}
	if !changed {
		return err
	}
	return &scrubbedSourceError{msg: msg, cause: err}
}

// buildIsolatedContext constructs an isolated context for sub-solution execution.
// Parent CLI parameters, forEach iteration context, persisted state data,
// author-defined template functions, working/solution directories, and resolved
// values are stripped so they never leak into the child, while logger, writer,
// auth, config, dry-run, output directory, conflict/backup settings, redaction
// tracker, and ancestor stack are inherited from the parent.
func buildIsolatedContext(ctx context.Context, displayName string, params map[string]any, childSolutionDir string) context.Context {
	safeName := redactSourceDisplay(ctx, displayName)
	childInvokingDir, hasChildInvokingDir := resolveChildInvokingDir(ctx)

	// Mask parent-scoped keys before installing child-scoped values.
	ctx = &isolatedContext{Context: ctx}

	// Scoped logger.
	subLogger := logger.FromContext(ctx).WithName("solution:" + safeName)
	ctx = logger.WithLogger(ctx, &subLogger)

	// Fresh resolver context — sub-solution cannot see parent's resolved values.
	ctx = provider.WithResolverContext(ctx, map[string]any{})

	// Preserve the caller's invoking directory for child __cwd without setting
	// WorkingDirectory (so child SolutionDirectory continues governing relative reads).
	if hasChildInvokingDir {
		ctx = provider.WithInvokingDirectory(ctx, childInvokingDir)
	}

	// Attach the child solution directory (the path child's directory, its
	// vendored copy, or its materialized catalog bundle).
	if childSolutionDir != "" {
		ctx = provider.WithSolutionDirectory(ctx, childSolutionDir)
	}

	// Inject inputs as parameters for the sub-solution's parameter provider.
	if params != nil {
		ctx = provider.WithParameters(ctx, params)
	}

	return ctx
}

// buildWorkflowResult converts an action.ExecutionResult to a WorkflowResult for the envelope.
func buildWorkflowResult(result *action.ExecutionResult) *WorkflowResult {
	wr := &WorkflowResult{
		FinalStatus:    string(result.FinalStatus),
		FailedActions:  result.FailedActions,
		SkippedActions: result.SkippedActions,
	}

	if wr.FailedActions == nil {
		wr.FailedActions = []string{}
	}
	if wr.SkippedActions == nil {
		wr.SkippedActions = []string{}
	}

	return wr
}

// --- Input ---

// Input is the decoded input for the solution provider.
type Input struct {
	Source          string         `json:"source" yaml:"source" doc:"Alias of the sub-solution in the calling solution's bundle.solutions" maxLength:"128" example:"deploy"`
	Inputs          map[string]any `json:"inputs,omitempty" yaml:"inputs,omitempty" doc:"Parameters passed to the sub-solution's parameter provider"`
	Resolvers       []string       `json:"resolvers,omitempty" yaml:"resolvers,omitempty" doc:"Resolver names to execute from the child solution; when empty all resolvers run" maxItems:"100"`
	Actions         []string       `json:"actions,omitempty" yaml:"actions,omitempty" doc:"Action names or aliases to execute from the child workflow with their transitive dependsOn dependencies and finally actions (action capability only); when empty all non-explicit actions run" maxItems:"100"`
	PropagateErrors *bool          `json:"propagateErrors,omitempty" yaml:"propagateErrors,omitempty" doc:"Whether sub-solution failures (including load/parse) cause a Go error (default: true)"`
	MaxDepth        *int           `json:"maxDepth,omitempty" yaml:"maxDepth,omitempty" doc:"Maximum nesting depth for recursive composition (default: 10)" minimum:"1" maximum:"100"`
	Timeout         *string        `json:"timeout,omitempty" yaml:"timeout,omitempty" doc:"Maximum duration for sub-solution execution (e.g. 30s, 5m)" example:"30s" pattern:"^[0-9]+(ns|us|µs|ms|s|m|h)+$" patternDescription:"Go duration string"`
}

func (i *Input) shouldPropagateErrors() bool {
	if i.PropagateErrors == nil {
		return true
	}
	return *i.PropagateErrors
}

func (i *Input) maxDepthOrDefault() int {
	if i.MaxDepth == nil {
		return defaultMaxDepth
	}
	return *i.MaxDepth
}

func (i *Input) timeoutDuration() (time.Duration, bool, error) {
	if i.Timeout == nil || *i.Timeout == "" {
		return 0, false, nil
	}
	d, err := time.ParseDuration(*i.Timeout)
	if err != nil {
		return 0, false, fmt.Errorf("%s: invalid timeout %q: %w", ProviderName, *i.Timeout, err)
	}
	if d <= 0 {
		return 0, false, fmt.Errorf("%s: timeout must be positive, got %s", ProviderName, d)
	}
	return d, true, nil
}

// filterResolvers returns only the resolvers whose names appear in the
// allowlist. If the allowlist is empty, all resolvers are returned unchanged.
// Returns an error if any requested name does not exist in the child solution.
func filterResolvers(all []*resolver.Resolver, allowlist []string) ([]*resolver.Resolver, error) {
	if len(allowlist) == 0 {
		return all, nil
	}

	byName := make(map[string]*resolver.Resolver, len(all))
	for _, r := range all {
		byName[r.Name] = r
	}

	filtered := make([]*resolver.Resolver, 0, len(allowlist))
	for _, name := range allowlist {
		r, ok := byName[name]
		if !ok {
			return nil, fmt.Errorf("%s: requested resolver %q does not exist in child solution", ProviderName, name)
		}
		filtered = append(filtered, r)
	}
	return filtered, nil
}

// --- Decode ---

// decodeInput converts a map[string]any to *Input.
func decodeInput(m map[string]any) (any, error) {
	in := &Input{}

	src, ok := m["source"].(string)
	if !ok || src == "" {
		return nil, fmt.Errorf("%s: 'source' is required and must be a string", ProviderName)
	}
	in.Source = src

	if inputs, ok := m["inputs"].(map[string]any); ok {
		in.Inputs = inputs
	}

	if v, ok := m["propagateErrors"]; ok {
		switch b := v.(type) {
		case bool:
			in.PropagateErrors = &b
		default:
			return nil, fmt.Errorf("%s: 'propagateErrors' must be a boolean", ProviderName)
		}
	}

	if v, ok := m["maxDepth"]; ok {
		switch n := v.(type) {
		case int:
			in.MaxDepth = &n
		case float64:
			d := int(n)
			in.MaxDepth = &d
		default:
			return nil, fmt.Errorf("%s: 'maxDepth' must be an integer", ProviderName)
		}
	}

	if v, ok := m["resolvers"]; ok {
		names, err := decodeStringSlice(v, "resolvers", 0)
		if err != nil {
			return nil, err
		}
		in.Resolvers = names
	}

	if v, ok := m["actions"]; ok {
		names, err := decodeStringSlice(v, "actions", MaxActionTargets)
		if err != nil {
			return nil, err
		}
		in.Actions = names
	}

	if v, ok := m["timeout"]; ok {
		s, ok := v.(string)
		if !ok {
			return nil, fmt.Errorf("%s: 'timeout' must be a string (e.g. \"30s\")", ProviderName)
		}
		in.Timeout = &s
	}

	return in, nil
}

func decodeStringSlice(v any, field string, maxItems int) ([]string, error) {
	var names []string
	switch arr := v.(type) {
	case []any:
		names = make([]string, len(arr))
		for i, item := range arr {
			s, ok := item.(string)
			if !ok {
				return nil, fmt.Errorf("%s: '%s[%d]' must be a string, got %T", ProviderName, field, i, item)
			}
			names[i] = s
		}
	case []string:
		names = make([]string, len(arr))
		copy(names, arr)
	default:
		return nil, fmt.Errorf("%s: '%s' must be an array of strings", ProviderName, field)
	}
	if maxItems > 0 && len(names) > maxItems {
		return nil, fmt.Errorf("%s: '%s' exceeds maximum of %d items (got %d)", ProviderName, field, maxItems, len(names))
	}
	return names, nil
}

// --- Dependency Extraction ---

// extractDependencies scans the raw input map for resolver references.
// The returned slice is sorted for deterministic output.
func extractDependencies(inputs map[string]any) []string {
	var deps []string

	if src, ok := inputs["source"]; ok {
		deps = append(deps, extractRefsFromValue(src)...)
	}

	if subInputs, ok := inputs["inputs"].(map[string]any); ok {
		keys := make([]string, 0, len(subInputs))
		for k := range subInputs {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			deps = append(deps, extractRefsFromValue(subInputs[k])...)
		}
	}

	return deps
}

// extractRefsFromValue extracts resolver references from a value.
// Handles string CEL expressions (_.resolverName), maps with rslvr/expr/tmpl keys, etc.
func extractRefsFromValue(v any) []string {
	switch val := v.(type) {
	case string:
		return extractRefsFromString(val)
	case map[string]any:
		return extractRefsFromMap(val)
	default:
		return nil
	}
}

// extractRefsFromString extracts resolver references from a string value.
// Scans for patterns like "_.resolverName".
func extractRefsFromString(s string) []string {
	// Simple pattern: look for _.word patterns in CEL-like expressions.
	var refs []string
	for i := 0; i < len(s)-2; i++ {
		if s[i] == '_' && s[i+1] == '.' {
			// Extract the identifier after _.
			j := i + 2
			for j < len(s) && isIdentChar(s[j]) {
				j++
			}
			if j > i+2 {
				refs = append(refs, s[i+2:j])
			}
		}
	}
	return refs
}

// extractRefsFromMap extracts resolver references from a map value.
// Handles rslvr, expr, and tmpl keys.
func extractRefsFromMap(m map[string]any) []string {
	var refs []string

	// Direct resolver reference: {"rslvr": "resolverName"}
	if rslvr, ok := m["rslvr"].(string); ok {
		refs = append(refs, rslvr)
	}

	// CEL expression: {"expr": "_.resolverName + ..."}
	if expr, ok := m["expr"].(string); ok {
		refs = append(refs, extractRefsFromString(expr)...)
	}

	// Go template: {"tmpl": "{{.resolverName}}"}
	if tmpl, ok := m["tmpl"].(string); ok {
		refs = append(refs, extractRefsFromTemplate(tmpl)...)
	}

	return refs
}

// extractRefsFromTemplate extracts resolver references from a Go template string.
// Scans for patterns like {{.resolverName}}.
func extractRefsFromTemplate(tmpl string) []string {
	var refs []string
	for i := 0; i < len(tmpl)-3; i++ {
		if tmpl[i] == '{' && tmpl[i+1] == '{' {
			// Find the closing }}
			end := -1
			for j := i + 2; j < len(tmpl)-1; j++ {
				if tmpl[j] == '}' && tmpl[j+1] == '}' {
					end = j
					break
				}
			}
			if end == -1 {
				continue
			}

			// Extract content between {{ and }}
			content := tmpl[i+2 : end]
			// Look for .identifier patterns (Go template fields)
			for k := 0; k < len(content)-1; k++ {
				if content[k] == '.' && k < len(content)-1 && isIdentStartChar(content[k+1]) {
					j := k + 1
					for j < len(content) && isIdentChar(content[j]) {
						j++
					}
					ident := content[k+1 : j]
					if !contextvars.Has(ident) {
						refs = append(refs, ident)
					}
				}
			}
		}
	}
	return refs
}

func isIdentChar(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_'
}

func isIdentStartChar(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '_'
}

// --- Descriptor ---

func buildDescriptor() *provider.Descriptor {
	version, _ := semver.NewVersion(Version)

	return &provider.Descriptor{
		Name:        ProviderName,
		DisplayName: "Solution Composition",
		APIVersion:  "v1",
		Version:     version,
		Description: "Executes a sub-solution and returns its results as a structured envelope",
		Category:    "composition",
		WhatIf:      describeWhatIf,
		Capabilities: []provider.Capability{
			provider.CapabilityFrom,
			provider.CapabilityAction,
		},
		Schema: schemahelper.ObjectSchema([]string{"source"}, map[string]*jsonschema.Schema{
			"source": schemahelper.StringProp("Alias of the sub-solution in the calling solution's bundle.solutions",
				schemahelper.WithExample("deploy"),
			),
			"inputs": {
				Type:                 "object",
				Description:          "Parameters passed to the sub-solution's parameter provider",
				AdditionalProperties: &jsonschema.Schema{},
			},
			"resolvers": schemahelper.ArrayProp("Resolver names to execute from the child solution; when empty all resolvers run",
				schemahelper.WithItems(schemahelper.StringProp("Resolver name")),
			),
			"actions": schemahelper.ArrayProp(
				"Action names or aliases to execute from the child workflow with their transitive dependsOn dependencies and finally actions (action capability only); when empty all non-explicit actions run",
				schemahelper.WithItems(schemahelper.StringProp("Action name or alias")),
				schemahelper.WithMaxItems(MaxActionTargets),
			),
			"propagateErrors": schemahelper.BoolProp("Whether sub-solution failures cause a Go error (default: true)"),
			"maxDepth": schemahelper.IntProp("Maximum nesting depth for recursive composition",
				schemahelper.WithMinimum(1),
				schemahelper.WithMaximum(100),
			),
			"timeout": schemahelper.StringProp("Maximum duration for sub-solution execution (e.g. 30s, 5m)",
				schemahelper.WithExample("30s"),
			),
		}),
		OutputSchemas: map[provider.Capability]*jsonschema.Schema{
			provider.CapabilityFrom: schemahelper.ObjectSchema(nil, map[string]*jsonschema.Schema{
				"resolvers": schemahelper.AnyProp("Resolver values from the sub-solution"),
				"status":    schemahelper.StringProp("Overall status: success or failed"),
				"errors":    schemahelper.ArrayProp("Resolver errors encountered during execution"),
			}),
			provider.CapabilityAction: schemahelper.ObjectSchema(nil, map[string]*jsonschema.Schema{
				"resolvers": schemahelper.AnyProp("Resolver values from the sub-solution"),
				"workflow":  schemahelper.AnyProp("Aggregate workflow status"),
				"status":    schemahelper.StringProp("Overall status: success or failed"),
				"errors":    schemahelper.ArrayProp("Resolver errors encountered during execution"),
				"success":   schemahelper.BoolProp("Whether the solution succeeded"),
			}),
		},
		Decode:              decodeInput,
		ExtractDependencies: extractDependencies,
		Tags:                []string{"composition", "orchestration", "solution"},
		Examples: []provider.Example{
			{
				Name:        "Load child solution (from capability)",
				Description: "Execute a child solution declared in bundle.solutions (for example `- name: child` with `source: {path: ./child}`) and consume its resolver values",
				YAML: `name: child-data
provider: solution
inputs:
  source: child
  inputs:
    environment: "production"`,
			},
			{
				Name:        "Compose a catalog solution (action capability)",
				Description: "Execute a catalog solution declared in bundle.solutions (for example `- name: deploy` with `version: ^2.0.0`) as an action step",
				YAML: `name: deploy-infra
provider: solution
inputs:
  source: deploy
  inputs:
    cluster: "prod-west"
  propagateErrors: false`,
			},
			{
				Name:        "Selective resolver execution",
				Description: "Run only specific resolvers from a child solution",
				YAML: `name: db-config
provider: solution
inputs:
  source: infra-config
  resolvers:
    - database-url
    - cache-ttl
  timeout: "30s"`,
			},
			{
				Name:        "Selective action execution (action capability)",
				Description: "Execute specific target actions (plus their transitive dependencies and finally actions) from a child workflow",
				YAML: `name: deploy-prod
provider: solution
inputs:
  source: deploy
  actions:
    - deploy
  inputs:
    environment: "production"`,
			},
		},
	}
}
