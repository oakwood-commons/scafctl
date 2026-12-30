// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"slices"
	"text/template"

	sdkprovider "github.com/oakwood-commons/scafctl-plugin-sdk/provider"
	"github.com/oakwood-commons/scafctl/pkg/redact"
	"github.com/oakwood-commons/scafctl/pkg/spec"
)

// --- SDK type aliases ---

// SolutionMeta holds solution metadata fields made available to providers via context.
type SolutionMeta = sdkprovider.SolutionMeta

// IOStreams holds terminal IO writers for providers that support streaming output.
type IOStreams = sdkprovider.IOStreams

// IterationContext holds information about the current forEach iteration.
type IterationContext = sdkprovider.IterationContext

// --- SDK function wrappers ---

// WithSolutionMetadata returns a new context with the solution metadata attached.
func WithSolutionMetadata(ctx context.Context, meta *SolutionMeta) context.Context {
	return sdkprovider.WithSolutionMetadata(ctx, meta)
}

// SolutionMetadataFromContext retrieves the solution metadata from the context.
func SolutionMetadataFromContext(ctx context.Context) (*SolutionMeta, bool) {
	return sdkprovider.SolutionMetadataFromContext(ctx)
}

// WithOutputDirectory returns a new context with the output directory path attached.
func WithOutputDirectory(ctx context.Context, dir string) context.Context {
	return sdkprovider.WithOutputDirectory(ctx, dir)
}

// OutputDirectoryFromContext retrieves the output directory from the context.
func OutputDirectoryFromContext(ctx context.Context) (string, bool) {
	return sdkprovider.OutputDirectoryFromContext(ctx)
}

// WithWorkingDirectory returns a new context with the logical working directory attached.
func WithWorkingDirectory(ctx context.Context, dir string) context.Context {
	return sdkprovider.WithWorkingDirectory(ctx, dir)
}

// WorkingDirectoryFromContext retrieves the logical working directory from the context.
func WorkingDirectoryFromContext(ctx context.Context) (string, bool) {
	return sdkprovider.WorkingDirectoryFromContext(ctx)
}

// WithIOStreams returns a new context with IO streams for provider terminal output.
func WithIOStreams(ctx context.Context, streams *IOStreams) context.Context {
	return sdkprovider.WithIOStreams(ctx, streams)
}

// IOStreamsFromContext retrieves the IO streams from the context.
func IOStreamsFromContext(ctx context.Context) (*IOStreams, bool) {
	return sdkprovider.IOStreamsFromContext(ctx)
}

// WithExecutionMode returns a new context with the specified execution mode (capability).
func WithExecutionMode(ctx context.Context, mode Capability) context.Context {
	return sdkprovider.WithExecutionMode(ctx, mode)
}

// ExecutionModeFromContext retrieves the execution mode from the context.
func ExecutionModeFromContext(ctx context.Context) (Capability, bool) {
	return sdkprovider.ExecutionModeFromContext(ctx)
}

// WithDryRun returns a new context with the dry-run flag set.
func WithDryRun(ctx context.Context, dryRun bool) context.Context {
	return sdkprovider.WithDryRun(ctx, dryRun)
}

// DryRunFromContext retrieves the dry-run flag from the context. Defaults to false if not set.
func DryRunFromContext(ctx context.Context) bool {
	return sdkprovider.DryRunFromContext(ctx)
}

// WithResolverContext returns a new context with the resolver context map.
func WithResolverContext(ctx context.Context, resolverContext map[string]any) context.Context {
	return sdkprovider.WithResolverContext(ctx, resolverContext)
}

// ResolverContextFromContext retrieves the resolver context map from the context.
func ResolverContextFromContext(ctx context.Context) (map[string]any, bool) {
	return sdkprovider.ResolverContextFromContext(ctx)
}

// WithParameters returns a new context with the CLI parameters map.
func WithParameters(ctx context.Context, parameters map[string]any) context.Context {
	return sdkprovider.WithParameters(ctx, parameters)
}

// ParametersFromContext retrieves the CLI parameters map from the context.
func ParametersFromContext(ctx context.Context) (map[string]any, bool) {
	return sdkprovider.ParametersFromContext(ctx)
}

// WithConflictStrategy returns a new context with the conflict strategy attached.
func WithConflictStrategy(ctx context.Context, strategy string) context.Context {
	return sdkprovider.WithConflictStrategy(ctx, strategy)
}

// ConflictStrategyFromContext retrieves the conflict strategy from the context.
func ConflictStrategyFromContext(ctx context.Context) (string, bool) {
	return sdkprovider.ConflictStrategyFromContext(ctx)
}

// WithBackup returns a new context with the backup flag attached.
func WithBackup(ctx context.Context, backup bool) context.Context {
	return sdkprovider.WithBackup(ctx, backup)
}

// BackupFromContext retrieves the backup flag from the context.
func BackupFromContext(ctx context.Context) (bool, bool) {
	return sdkprovider.BackupFromContext(ctx)
}

// WithIterationContext returns a new context with the iteration context.
func WithIterationContext(ctx context.Context, iterCtx *IterationContext) context.Context {
	return sdkprovider.WithIterationContext(ctx, iterCtx)
}

// IterationContextFromContext retrieves the iteration context from the context.
func IterationContextFromContext(ctx context.Context) (*IterationContext, bool) {
	return sdkprovider.IterationContextFromContext(ctx)
}

// --- scafctl-only context functions ---

// solutionDirectoryKey is a scafctl-only context key for solution directory.
type scafctlContextKey string

const solutionDirectoryKey scafctlContextKey = "scafctl.provider.solutionDirectory"

// WithSolutionDirectory returns a new context with the solution file's parent directory.
// When set, resolver-phase path resolution uses this as the base for relative paths
// instead of the process CWD, ensuring consistent behaviour between local and bundled execution.
func WithSolutionDirectory(ctx context.Context, dir string) context.Context {
	return context.WithValue(ctx, solutionDirectoryKey, dir)
}

// SolutionDirectoryFromContext retrieves the solution file's parent directory.
// Returns the directory path and true if found, empty string and false otherwise.
func SolutionDirectoryFromContext(ctx context.Context) (string, bool) {
	dir, ok := ctx.Value(solutionDirectoryKey).(string)
	return dir, ok
}

const invokingDirectoryKey scafctlContextKey = "scafctl.provider.invokingDirectory"

// WithInvokingDirectory returns a new context carrying the caller's original
// invoking working directory (captured before any bundle extraction or
// directory switch) for exposure as __cwd in resolver evaluation. An explicit
// empty string ("") is preserved so multi-tenant hosts such as the API server
// can suppress host working-directory fallback.
func WithInvokingDirectory(ctx context.Context, dir string) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, invokingDirectoryKey, dir)
}

// InvokingDirectoryFromContext retrieves the caller's invoking working
// directory from ctx. The boolean reports whether WithInvokingDirectory was
// called on ctx, distinguishing an explicit empty binding ("", true) from an
// unset context ("", false).
func InvokingDirectoryFromContext(ctx context.Context) (string, bool) {
	if ctx == nil {
		return "", false
	}
	dir, ok := ctx.Value(invokingDirectoryKey).(string)
	return dir, ok
}

// DefaultCLIRequestMap returns a fresh canonical __request map for CLI and
// unauthenticated execution contexts. See spec.DefaultCLIRequestMap.
func DefaultCLIRequestMap() map[string]any {
	return spec.DefaultCLIRequestMap()
}

// WithRequestMetadata attaches a deep-copied snapshot of sanitized inbound HTTP
// request metadata to ctx for __request evaluation. See spec.WithRequestMetadata.
func WithRequestMetadata(ctx context.Context, meta map[string]any) context.Context {
	return spec.WithRequestMetadata(ctx, meta)
}

// RequestMetadataFromContext retrieves a deep-copied __request metadata map from
// ctx. Returns (nil, false) when unset. See spec.RequestMetadataFromContext.
func RequestMetadataFromContext(ctx context.Context) (map[string]any, bool) {
	return spec.RequestMetadataFromContext(ctx)
}

// RequestMetadataOrDefault returns a cloned copy of the request metadata stored
// in ctx, or DefaultCLIRequestMap() when none is attached.
func RequestMetadataOrDefault(ctx context.Context) map[string]any {
	return spec.RequestMetadataOrDefault(ctx)
}

// CloneRequestMetadata returns a deep-copied __request metadata map, or
// DefaultCLIRequestMap() when meta is nil. See spec.CloneRequestMetadata.
func CloneRequestMetadata(meta map[string]any) map[string]any {
	return spec.CloneRequestMetadata(meta)
}

// ResolveRequestMetadata returns an isolated, deep-copied __request map from
// ctx first, falling back to fallback["__request"], then DefaultCLIRequestMap().
// See spec.ResolveRequestMetadata.
func ResolveRequestMetadata(ctx context.Context, fallback map[string]any) map[string]any {
	return spec.ResolveRequestMetadata(ctx, fallback)
}

// executionSettingsKey is a scafctl-only context key carrying the per-execution
// host settings that the host serializes into ExecuteProviderRequest.settings.
const executionSettingsKey scafctlContextKey = "scafctl.provider.executionSettings"

// WithExecutionSettings returns a new context carrying the per-execution host
// settings map that the host serializes into ExecuteProviderRequest.settings on
// each provider execution. This is the host-side (producer) counterpart to the
// SDK's provider.WithSettings, which the plugin server uses to expose the merged
// effective settings to the plugin (consumer). Pooled hosts use this channel to
// deliver per-solution values that the one-time ConfigureProvider call cannot.
// The map and its values are treated as read-only.
func WithExecutionSettings(ctx context.Context, settings map[string]json.RawMessage) context.Context {
	return context.WithValue(ctx, executionSettingsKey, settings)
}

// ExecutionSettingsFromContext retrieves the per-execution host settings map.
// Returns the settings map and true if present, nil and false otherwise.
func ExecutionSettingsFromContext(ctx context.Context) (map[string]json.RawMessage, bool) {
	settings, ok := ctx.Value(executionSettingsKey).(map[string]json.RawMessage)
	return settings, ok
}

// declaredScalarTypeKey is a scafctl-only context key carrying the enclosing
// resolver's declared scalar output type (string/int/float/bool). The builtin
// parameter provider consults it so a raw CLI string is coerced directly to the
// intended type instead of being inferred and then re-coerced (which loses e.g.
// the trailing ".0" of "2.0" when the declared type is string).
const declaredScalarTypeKey scafctlContextKey = "scafctl.provider.declaredScalarType"

// WithDeclaredScalarType returns a new context carrying the enclosing resolver's
// declared scalar output type. An empty string clears/omits it.
func WithDeclaredScalarType(ctx context.Context, t string) context.Context {
	return context.WithValue(ctx, declaredScalarTypeKey, t)
}

// DeclaredScalarTypeFromContext retrieves the declared scalar output type.
// Returns the type and true when a non-empty one was set, "" and false otherwise.
func DeclaredScalarTypeFromContext(ctx context.Context) (string, bool) {
	t, ok := ctx.Value(declaredScalarTypeKey).(string)
	if !ok || t == "" {
		return "", false
	}
	return t, true
}

// TemplateFuncBinder supplies solution-author-defined Go template helper
// functions to the go-template provider. It is implemented by the authorfuncs
// library compiled from a solution's spec.functions. Keeping the provider layer
// dependent only on this interface (rather than the concrete library) avoids an
// import cycle between the provider/executor packages and the higher-level
// solution/authorfuncs packages.
type TemplateFuncBinder interface {
	// Bind returns the author-defined functions as a template.FuncMap whose
	// closures capture ctx (for CEL evaluation and nested rendering). It returns
	// nil when there are no functions to bind.
	Bind(ctx context.Context) template.FuncMap

	// Fingerprint returns a stable identifier for the function *implementations*
	// so template caches can distinguish same-named functions with different
	// bodies. It returns an empty string when there are no functions.
	Fingerprint() string
}

// templateFuncBinderKey is a scafctl-only context key carrying the author
// function binder into provider execution.
const templateFuncBinderKey scafctlContextKey = "scafctl.provider.templateFuncBinder"

// WithTemplateFuncBinder returns a new context carrying the author-defined
// template function binder. A nil binder is not attached, so downstream lookups
// behave as if no functions were declared.
func WithTemplateFuncBinder(ctx context.Context, binder TemplateFuncBinder) context.Context {
	if binder == nil {
		return ctx
	}
	return context.WithValue(ctx, templateFuncBinderKey, binder)
}

// TemplateFuncBinderFromContext retrieves the author-defined template function
// binder. Returns the binder and true if present, nil and false otherwise.
func TemplateFuncBinderFromContext(ctx context.Context) (TemplateFuncBinder, bool) {
	binder, ok := ctx.Value(templateFuncBinderKey).(TemplateFuncBinder)
	return binder, ok
}

// DynamicCredentialStreamingProvider is implemented by providers (such as plugin
// wrappers) that may fetch credentials dynamically from host services during
// Execute rather than solely through static input resolution. Executors wrap
// their output streams up front even when the redaction tracker starts empty.
type DynamicCredentialStreamingProvider interface {
	UsesDynamicHostCredentials() bool
}

const (
	fallbackIOStreamsFlagKey scafctlContextKey = "scafctl.provider.fallbackIOStreams"
	fallbackWritersKey       scafctlContextKey = "scafctl.provider.fallbackWriters"
	preResolvedInputsKey     scafctlContextKey = "scafctl.provider.preResolvedInputs"
	maskedPropsKey           scafctlContextKey = "scafctl.provider.maskedProps"
)

// WithPreResolvedInputs marks ctx so InputResolver treats incoming provider
// inputs as already-resolved concrete values (skipping ValueRef form-key
// extraction and nested ValueRef evaluation while still applying schema
// defaults and type coercion). Used by action and state executors that have
// already evaluated spec.ValueRef inputs before calling provider.Execute.
func WithPreResolvedInputs(ctx context.Context) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, preResolvedInputsKey, true)
}

// PreResolvedInputsFromContext reports whether incoming provider inputs have
// already undergone spec.ValueRef resolution.
func PreResolvedInputsFromContext(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	v, _ := ctx.Value(preResolvedInputsKey).(bool)
	return v
}

// WithSecretProperties attaches additional property names whose values came
// from secret/credential sources so InputResolver masks coercion errors even
// when inputs were pre-resolved or shorter than redact.MinSecretLength.
func WithSecretProperties(ctx context.Context, props map[string]bool) context.Context {
	if ctx == nil || len(props) == 0 {
		return ctx
	}
	cp := make(map[string]bool, len(props))
	for k, v := range props {
		if v {
			cp[k] = true
		}
	}
	return context.WithValue(ctx, maskedPropsKey, cp)
}

// SecretPropertiesFromContext returns the secret property set stored in ctx, or nil.
func SecretPropertiesFromContext(ctx context.Context) map[string]bool {
	if ctx == nil {
		return nil
	}
	m, _ := ctx.Value(maskedPropsKey).(map[string]bool)
	return m
}

type fallbackWriters struct {
	out    io.Writer
	errOut io.Writer
}

// WithFallbackWriters overrides the default process-level fallback writers
// (os.Stdout and os.Stderr) used when redacting streams are installed for
// executions that omit IOStreams or leave individual destinations nil.
func WithFallbackWriters(ctx context.Context, out, errOut io.Writer) context.Context {
	return context.WithValue(ctx, fallbackWritersKey, fallbackWriters{out: out, errOut: errOut})
}

func resolveFallbackWriters(ctx context.Context) (out, errOut io.Writer) {
	out = os.Stdout
	errOut = os.Stderr
	if ctx == nil {
		return out, errOut
	}
	if fw, ok := ctx.Value(fallbackWritersKey).(fallbackWriters); ok {
		if fw.out != nil {
			out = fw.out
		}
		if fw.errOut != nil {
			errOut = fw.errOut
		}
	}
	return out, errOut
}

// IsFallbackIOStreams reports whether the IOStreams in ctx were synthesized
// solely as a redacting fallback for providers (like debug) that write to
// os.Stdout/os.Stderr when IOStreams are absent, rather than supplied by a
// caller opting into interactive terminal streaming.
func IsFallbackIOStreams(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	v, _ := ctx.Value(fallbackIOStreamsFlagKey).(bool)
	return v
}

const (
	streamSensitiveValuesKey scafctlContextKey = "scafctl.provider.streamSensitiveValues"
	errorSensitiveValuesKey  scafctlContextKey = "scafctl.provider.errorSensitiveValues"
)

// WithStreamSensitiveValues attaches exact sensitive values (including short
// scalars below redact.MinSecretLength) to ctx so WrapRedactingIOStreams and
// WrapDirectiveAlignedRedactingIOStreams mask them on live and fallback writes.
func WithStreamSensitiveValues(ctx context.Context, values []any) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	if len(values) == 0 {
		return ctx
	}
	cp := append([]any(nil), values...)
	return context.WithValue(ctx, streamSensitiveValuesKey, cp)
}

// StreamSensitiveValuesFromContext returns exact sensitive values attached to
// ctx for stream redaction, if any.
func StreamSensitiveValuesFromContext(ctx context.Context) []any {
	if ctx == nil {
		return nil
	}
	vals, _ := ctx.Value(streamSensitiveValuesKey).([]any)
	return vals
}

// WithErrorSensitiveValues attaches exact sensitive values (including short
// scalars below redact.MinSecretLength) to ctx so provider error messages and
// telemetry spans remain redacted even when stream masking is suppressed.
func WithErrorSensitiveValues(ctx context.Context, values []any) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	if len(values) == 0 {
		return ctx
	}
	cp := append([]any(nil), values...)
	return context.WithValue(ctx, errorSensitiveValuesKey, cp)
}

// ErrorSensitiveValuesFromContext returns exact sensitive values attached to
// ctx for provider error and telemetry redaction, if any.
func ErrorSensitiveValuesFromContext(ctx context.Context) []any {
	if ctx == nil {
		return nil
	}
	vals, _ := ctx.Value(errorSensitiveValuesKey).([]any)
	return vals
}

// WrapRedactingIOStreams ensures that whenever credentials are tracked in
// tracker (or prov implements DynamicCredentialStreamingProvider), ctx carries
// non-nil Out and ErrOut StreamWriters backed by tracker. It returns the
// derived context and an idempotent flush function.
func WrapRedactingIOStreams(ctx context.Context, tracker *redact.Tracker, prov any) (context.Context, func()) {
	return WrapRedactingIOStreamsWithValues(ctx, tracker, prov, nil)
}

// WrapRedactingIOStreamsWithValues behaves like WrapRedactingIOStreams while also
// masking exact sensitiveValues (including short secrets below MinSecretLength)
// across provider stdout and stderr streams.
func WrapRedactingIOStreamsWithValues(ctx context.Context, tracker *redact.Tracker, prov any, sensitiveValues []any) (context.Context, func()) {
	noop := func() {}
	if ctxVals := StreamSensitiveValuesFromContext(ctx); len(ctxVals) > 0 {
		sensitiveValues = slices.Concat(ctxVals, sensitiveValues)
	}
	if tracker == nil && len(sensitiveValues) == 0 {
		return ctx, noop
	}
	forceWrap := false
	if dyn, ok := prov.(DynamicCredentialStreamingProvider); ok && dyn.UsesDynamicHostCredentials() {
		forceWrap = true
	}
	hasValues := len(sensitiveValues) > 0
	if !forceWrap && !hasValues && (tracker == nil || tracker.Count() == 0) {
		return ctx, noop
	}

	emitMasks := !redact.SuppressGitHubActionsMasksFromContext(ctx)
	fbOut, fbErr := resolveFallbackWriters(ctx)

	var outSW, errSW *redact.StreamWriter
	wrapOut := func(target io.Writer) io.Writer {
		if target == nil {
			target = fbOut
		}
		if existing, ok := target.(*redact.StreamWriter); ok {
			if !hasValues {
				return existing
			}
			outSW = redact.NewStreamWriterWithValues(existing, tracker, sensitiveValues)
			return outSW
		}
		outSW = redact.NewStreamWriterWithMasksAndValues(target, tracker, emitMasks, sensitiveValues)
		return outSW
	}
	wrapErr := func(target io.Writer) io.Writer {
		if target == nil {
			target = fbErr
		}
		if existing, ok := target.(*redact.StreamWriter); ok {
			if !hasValues {
				return existing
			}
			errSW = redact.NewStreamWriterWithValues(existing, tracker, sensitiveValues)
			return errSW
		}
		errSW = redact.NewStreamWriterWithValues(target, tracker, sensitiveValues)
		return errSW
	}

	if streams, ok := IOStreamsFromContext(ctx); ok && streams != nil {
		wrapped := *streams
		wrapped.Out = wrapOut(streams.Out)
		wrapped.ErrOut = wrapErr(streams.ErrOut)
		ctx = WithIOStreams(ctx, &wrapped)
	} else {
		wrapped := &IOStreams{
			Out:    wrapOut(fbOut),
			ErrOut: wrapErr(fbErr),
		}
		ctx = WithIOStreams(ctx, wrapped)
		ctx = context.WithValue(ctx, fallbackIOStreamsFlagKey, true)
	}

	return ctx, func() {
		if outSW != nil {
			_ = outSW.Flush()
		}
		if errSW != nil {
			_ = errSW.Flush()
		}
	}
}
