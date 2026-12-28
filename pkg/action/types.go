// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

// Package action provides types and execution logic for the Actions system.
// Actions consume resolved data from resolvers and perform side-effect operations.
package action

import (
	"time"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/oakwood-commons/scafctl/pkg/celexp"
	"github.com/oakwood-commons/scafctl/pkg/duration"
	"github.com/oakwood-commons/scafctl/pkg/spec"
)

// Workflow contains the action execution specification.
// It defines regular actions that execute based on dependencies, finally actions
// that execute after all regular actions complete, and optional named outputs
// evaluated once after all actions complete.
type Workflow struct {
	// Env defines default environment variables inherited by workflow actions
	// whose target provider schema accepts an object-compatible env input.
	// Per-action and call-definition env entries override matching workflow keys.
	Env map[string]*spec.ValueRef `json:"env,omitempty" yaml:"env,omitempty" doc:"Default environment variables inherited by actions whose provider accepts an env map"`

	// Actions is a map of action definitions that execute based on their dependencies.
	// Actions can depend on other actions and access their results via __actions.<name>.results.
	Actions map[string]*Action `json:"actions,omitempty" yaml:"actions,omitempty" doc:"Action definitions keyed by name"`

	// Finally is a map of actions that execute after all regular actions complete.
	// Finally actions cannot use dependsOn to reference regular actions, but can
	// access all regular action results. They have an implicit dependency on all regular actions.
	Finally map[string]*Action `json:"finally,omitempty" yaml:"finally,omitempty" doc:"Cleanup/finalization actions that run after all regular actions"`

	// Outputs defines named values evaluated once after all regular and finally
	// actions complete, with access to resolver values (_) and action results (__actions).
	// They form the public contract of a reusable workflow and are also surfaced
	// when the solution runs standalone.
	Outputs map[string]*WorkflowOutput `json:"outputs,omitempty" yaml:"outputs,omitempty" doc:"Named output values evaluated after workflow completion"`

	// DefaultOutputDir optionally specifies a default output directory for workflow
	// actions relative to the caller's working directory when --output-dir and
	// action.outputDir are unset. Containment validation restricts it to "." or a
	// relative subpath within the working directory.
	DefaultOutputDir *spec.ValueRef `json:"defaultOutputDir,omitempty" yaml:"defaultOutputDir,omitempty" doc:"Default output directory for workflow actions relative to the caller's working directory when --output-dir and action.outputDir are unset"`

	// ResultSchemaMode sets the default validation behavior for resultSchema across all actions.
	// Individual actions can override this setting. Default is "error".
	ResultSchemaMode ResultSchemaMode `json:"resultSchemaMode,omitempty" yaml:"resultSchemaMode,omitempty" doc:"Default result schema validation mode" maxLength:"16" example:"error" default:"error"`

	// AllAliases preserves the unfiltered alias -> canonical action name mapping
	// across FilterWorkflowActions so workflow.outputs referencing aliases of
	// pruned actions still resolve to "(not-run)" warnings instead of undeclared
	// variable errors.
	AllAliases map[string]string `json:"-" yaml:"-"`
}

// EffectiveAliasMap returns the merged alias -> canonical action name map across
// AllAliases (if populated by FilterWorkflowActions), Actions, and Finally.
func (w *Workflow) EffectiveAliasMap() map[string]string {
	if w == nil {
		return nil
	}
	aliases := make(map[string]string, len(w.AllAliases))
	for alias, canonical := range w.AllAliases {
		aliases[alias] = canonical
	}
	for name, act := range w.Actions {
		if act != nil && act.Alias != "" {
			aliases[act.Alias] = name
		}
	}
	for name, act := range w.Finally {
		if act != nil && act.Alias != "" {
			aliases[act.Alias] = name
		}
	}
	return aliases
}

// WorkflowOutput defines a single named output evaluated after workflow completion.
type WorkflowOutput struct {
	// Value specifies how to compute the output value (literal, rslvr, expr, or tmpl).
	// Evaluated once after all regular and finally actions complete.
	Value *spec.ValueRef `json:"value" yaml:"value" doc:"Output value specification (literal, resolver reference, CEL expression, or Go template)"`

	// Description provides human-readable documentation for the output.
	Description string `json:"description,omitempty" yaml:"description,omitempty" doc:"Human-readable description of the output" maxLength:"500" example:"URL of the deployed application"`

	// Sensitive masks the output value in human output, structured CLI/MCP/API responses, and logs.
	// In parent/child workflow composition, the real evaluated value is passed in memory to the
	// parent workflow while being tracked for redaction across streams, logs, and responses.
	Sensitive bool `json:"sensitive,omitempty" yaml:"sensitive,omitempty" doc:"If true, mask the output value in CLI/MCP output and logs"`
}

// Workflow section identifiers. A dependsOn entry may only reference actions in
// its OWN section (Rules 5 & 6 in validateDependsOn); these name the two.
const (
	// SectionActions is the regular workflow.actions section.
	SectionActions = "actions"
	// SectionFinally is the workflow.finally section (cleanup actions).
	SectionFinally = "finally"
)

// SectionActions returns the actions in the named workflow section -- the exact
// set a dependsOn entry declared in that section may reference. It is the single
// source of truth for the same-section dependsOn constraint, shared by
// validation (validateDependsOn) and editor tooling (dependsOn completion) so
// the set of *suggested* targets can never drift from the set of *valid* ones.
// An unknown section yields nil.
func (w *Workflow) SectionActions(section string) map[string]*Action {
	if w == nil {
		return nil
	}
	switch section {
	case SectionActions:
		return w.Actions
	case SectionFinally:
		return w.Finally
	default:
		return nil
	}
}

// WorkflowHasSources reports whether any regular or finally action in w
// declares at least one source glob pattern for fingerprint up-to-date checks.
func WorkflowHasSources(w *Workflow) bool {
	if w == nil {
		return false
	}
	for _, act := range w.Actions {
		if act != nil && len(act.Sources) > 0 {
			return true
		}
	}
	for _, act := range w.Finally {
		if act != nil && len(act.Sources) > 0 {
			return true
		}
	}
	return false
}

// Action represents a single action definition.
// Actions perform side-effect operations using providers and can depend on
// other actions for sequencing and data flow.
type Action struct {
	// CallRef allows the action to invoke a spec.calls definition instead of a
	// direct provider. Exactly one of {Call, Provider} may be set (enforced by
	// validation).
	spec.CallRef `yaml:",inline"`

	// Name is the action identifier, set from the map key.
	// Cannot start with "__" (reserved) or contain "[" or "]".
	Name string `json:"name" yaml:"name" doc:"Action identifier (set from map key)" maxLength:"100" example:"deploy-service" pattern:"^[a-zA-Z_][a-zA-Z0-9_-]*$" patternDescription:"Must start with letter/underscore, followed by alphanumerics, underscores, or hyphens"`

	// Alias provides a short name for use in CEL/template expressions.
	// When set, the action's result data is available as a top-level variable
	// under this alias, in addition to the standard __actions.<name> reference.
	// For example, alias: config allows using config.results.endpoint instead of
	// __actions.fetchConfiguration.results.endpoint.
	Alias string `json:"alias,omitempty" yaml:"alias,omitempty" doc:"Short alias for expression references" maxLength:"100" pattern:"^[a-zA-Z_][a-zA-Z0-9_-]*$" patternDescription:"Must start with letter/underscore, followed by alphanumerics, underscores, or hyphens"`

	// Description provides documentation for the action.
	Description string `json:"description,omitempty" yaml:"description,omitempty" doc:"Human-readable description of what the action does" maxLength:"500" example:"Deploys the service to the cluster"`

	// DisplayName is a human-friendly name for UI display.
	DisplayName string `json:"displayName,omitempty" yaml:"displayName,omitempty" doc:"Human-friendly display name" maxLength:"100" example:"Deploy Service"`

	// Sensitive indicates the action handles sensitive data (masks in logs).
	Sensitive bool `json:"sensitive,omitempty" yaml:"sensitive,omitempty" doc:"If true, inputs and outputs are masked in logs"`

	// Explicit marks this action as opt-in only. When true, the action is excluded
	// from bare "run action" invocations and only runs when explicitly named on the CLI.
	// Default is false (action runs normally). Not meaningful on finally actions.
	Explicit bool `json:"explicit,omitempty" yaml:"explicit,omitempty" doc:"If true, action only runs when explicitly named on the CLI"`

	// Internal marks this action as an internal workflow helper step. When true,
	// the action executes normally in the workflow DAG (or when directly named on
	// the CLI for debugging), remains visible under raw solution inspection and
	// --all, and is excluded from default usage views, action listings, and
	// available-action CLI hints. Not meaningful on finally actions.
	Internal bool `json:"internal,omitempty" yaml:"internal,omitempty" doc:"If true, action is an internal helper step excluded from default usage and action listings"`

	// Provider specifies which action provider to use for execution.
	// The provider must have CapabilityAction. It is a short local name (shell)
	// resolved via the builtins or a bundle.plugins declaration. Remote source and
	// version constraints are declared in bundle.plugins (via each plugin's source
	// and version), not inline here.
	Provider string `json:"provider,omitempty" yaml:"provider,omitempty" doc:"Action provider handle (mutually exclusive with call): short local name resolved via builtins or a bundle.plugins declaration (shell). Declare remote source and version in bundle.plugins." maxLength:"256" example:"shell"`

	// Inputs is a map of input values passed to the provider.
	// Values can be literals, resolver references, expressions, or templates.
	// Expressions referencing __actions are deferred until runtime.
	Inputs map[string]*spec.ValueRef `json:"inputs,omitempty" yaml:"inputs,omitempty" doc:"Input values for the provider"`

	// DependsOn lists action names that must complete before this action runs.
	// For regular actions, only other regular actions can be referenced.
	// For finally actions, only other finally actions can be referenced.
	DependsOn []string `json:"dependsOn,omitempty" yaml:"dependsOn,omitempty" doc:"Actions that must complete before this action runs" maxItems:"100"`

	// Exclusive lists action names that cannot run in parallel with this action.
	// Declaration is one-way: only this action needs to declare the exclusivity.
	// The executor serializes execution so that this action and any listed action
	// never run simultaneously, regardless of which starts first.
	// exclusive does NOT imply dependsOn — order is not guaranteed.
	// Referenced actions must exist in the same section (actions or finally).
	Exclusive []string `json:"exclusive,omitempty" yaml:"exclusive,omitempty" doc:"Actions that cannot run in parallel with this action" maxItems:"100"`

	// Sources declares glob patterns for input files this action depends on.
	// When provided (unless --no-state is passed), the action is skipped if source
	// files haven't changed and generated files haven't been externally modified
	// since the last successful run. Fingerprints are stored in configured state
	// when a top-level state block is set, or automatically under the XDG
	// fingerprint cache for local solution files. Supported by 'run solution'
	// and 'run action'.
	Sources []string `json:"sources,omitempty" yaml:"sources,omitempty" doc:"Glob patterns for input file dependencies" maxItems:"100"`

	// Generates declares glob patterns for output files this action produces.
	// If all generated files exist and their checksums match the stored hashes
	// from the last successful run, the action is skipped. Manual edits to
	// generated files will trigger re-execution.
	Generates []string `json:"generates,omitempty" yaml:"generates,omitempty" doc:"Glob patterns for output files" maxItems:"100"`

	// Fingerprint controls fingerprint behavior for up-to-date checks.
	// By default (scope: all), both file hashes and resolved input hashes are checked.
	// Set scope to "files" to skip input hashing when inputs contain volatile values.
	// Requires sources to be set.
	Fingerprint *FingerprintConfig `json:"fingerprint,omitempty" yaml:"fingerprint,omitempty" doc:"Fingerprint configuration for up-to-date checks"`

	// When is a condition that must evaluate to true for the action to execute.
	// If false, the action is skipped with SkipReasonCondition.
	When *spec.Condition `json:"when,omitempty" yaml:"when,omitempty" doc:"Condition for execution (skipped if false)"`

	// ContinueOnError controls whether a failure of this action allows the
	// workflow to continue. It accepts a boolean or a CEL expression evaluated
	// with the structured error bound as __error. Truthy continues the workflow;
	// falsy stops it. Overrides the deprecated OnError field.
	ContinueOnError *spec.Condition `json:"continueOnError,omitempty" yaml:"continueOnError,omitempty" doc:"Whether to continue the workflow when this action fails. Accepts a boolean or a CEL expression evaluated with the error bound as __error. Overrides the deprecated onError field."`

	// OnError defines behavior when this action fails.
	// Default is "fail" which stops workflow execution.
	//
	// Deprecated: use ContinueOnError instead.
	OnError spec.OnErrorBehavior `json:"onError,omitempty" yaml:"onError,omitempty" deprecated:"true" deprecatedReplacement:"continueOnError" doc:"DEPRECATED: use continueOnError instead. Error handling behavior (continue, fail)" maxLength:"16" example:"fail" default:"fail"`

	// Timeout limits how long the action can run.
	// If exceeded, the action fails with StatusTimeout.
	Timeout *duration.Duration `json:"timeout,omitempty" yaml:"timeout,omitempty" doc:"Maximum execution duration" example:"30s"`

	// Retry configures automatic retry on failure and declarative until polling.
	Retry *RetryConfig `json:"retry,omitempty" yaml:"retry,omitempty" doc:"Retry and polling configuration for transient failures or asynchronous conditions"`

	// ForEach enables iteration, executing the action once per array element.
	// Only allowed in workflow.actions, not workflow.finally.
	ForEach *spec.ForEachClause `json:"forEach,omitempty" yaml:"forEach,omitempty" doc:"Iteration configuration (not allowed in finally)"`

	// ResultSchema defines the expected structure of the action's output using JSON Schema.
	// If provided, the provider's output is validated against this schema at runtime.
	// Supports full JSON Schema 2020-12 specification including $ref, allOf, anyOf, oneOf, etc.
	// This enables self-documenting actions and catches mismatches early.
	// Use ResultSchemaMode to control validation behavior (error, warn, ignore).
	ResultSchema *jsonschema.Schema `json:"resultSchema,omitempty" yaml:"resultSchema,omitempty" doc:"JSON Schema for result validation"`

	// ResultSchemaMode controls behavior when result schema validation fails.
	// Overrides the workflow-level default. Options: "error" (fail action), "warn" (log and continue), "ignore" (skip validation).
	ResultSchemaMode ResultSchemaMode `json:"resultSchemaMode,omitempty" yaml:"resultSchemaMode,omitempty" doc:"Result schema validation mode" maxLength:"16" example:"error"`
}

// ResultSchemaMode defines the validation behavior when result schema validation fails.
type ResultSchemaMode string

const (
	// ResultSchemaModeError fails the action when schema validation fails (default).
	ResultSchemaModeError ResultSchemaMode = "error"

	// ResultSchemaModeWarn logs a warning and continues execution.
	ResultSchemaModeWarn ResultSchemaMode = "warn"

	// ResultSchemaModeIgnore skips schema validation entirely.
	ResultSchemaModeIgnore ResultSchemaMode = "ignore"
)

// IsValid returns true if the result schema mode is valid.
func (m ResultSchemaMode) IsValid() bool {
	switch m {
	case ResultSchemaModeError, ResultSchemaModeWarn, ResultSchemaModeIgnore, "":
		return true
	default:
		return false
	}
}

// OrDefault returns the mode or the default (ResultSchemaModeError) if empty.
func (m ResultSchemaMode) OrDefault() ResultSchemaMode {
	if m == "" {
		return ResultSchemaModeError
	}
	return m
}

// FingerprintScope controls which data is included in up-to-date fingerprint checks.
type FingerprintScope string

const (
	// FingerprintScopeAll includes file hashes and resolved input hashes (default).
	FingerprintScopeAll FingerprintScope = "all"

	// FingerprintScopeFiles includes only file hashes (sources + generates), skipping input hashing.
	FingerprintScopeFiles FingerprintScope = "files"
)

// IsValid returns true if the fingerprint scope is valid.
func (s FingerprintScope) IsValid() bool {
	switch s {
	case FingerprintScopeAll, FingerprintScopeFiles, "":
		return true
	default:
		return false
	}
}

// OrDefault returns the scope or the default (FingerprintScopeAll) if empty.
func (s FingerprintScope) OrDefault() FingerprintScope {
	if s == "" {
		return FingerprintScopeAll
	}
	return s
}

// FingerprintConfig controls fingerprint behavior for an action.
type FingerprintConfig struct {
	// Scope controls which data is included in the fingerprint check.
	// "all" (default) checks both file hashes and resolved input hashes.
	// "files" checks only file hashes (sources + generates), useful when
	// inputs contain volatile values like timestamps that change every run.
	Scope FingerprintScope `json:"scope,omitempty" yaml:"scope,omitempty" doc:"Fingerprint scope: all (files+inputs) or files (files only)" maxLength:"16" example:"files" default:"all"`
}

// RetryConfig defines automatic retry and polling behavior for actions.
type RetryConfig struct {
	// MaxAttempts is the total number of execution attempts (including initial).
	// Must be >= 1.
	MaxAttempts int `json:"maxAttempts" yaml:"maxAttempts" doc:"Total execution attempts (min: 1)" minimum:"1" maximum:"100" example:"3"`

	// Backoff defines the delay strategy between retries.
	// Default is "fixed".
	Backoff BackoffType `json:"backoff,omitempty" yaml:"backoff,omitempty" doc:"Backoff strategy" maxLength:"16" example:"exponential" default:"fixed"`

	// InitialDelay is the delay before the first retry.
	// For exponential backoff, subsequent delays are multiplied by 2.
	InitialDelay *duration.Duration `json:"initialDelay,omitempty" yaml:"initialDelay,omitempty" doc:"Delay before first retry" example:"1s"`

	// MaxDelay caps the maximum delay between retries.
	// Only meaningful for linear and exponential backoff.
	MaxDelay *duration.Duration `json:"maxDelay,omitempty" yaml:"maxDelay,omitempty" doc:"Maximum delay between retries" example:"30s"`

	// RetryIf is a CEL expression that determines whether a retry should occur on error.
	// The expression has access to __error as a structured map with error details:
	//   - __error.message: Error message string
	//   - __error.type: Error type ("http", "exec", "timeout", "validation", "unknown")
	//   - __error.statusCode: HTTP status code (0 if not HTTP)
	//   - __error.exitCode: Process exit code (0 if not exec)
	//   - __error.attempt: Current attempt number (1-based)
	//   - __error.maxAttempts: Maximum configured attempts
	// If not specified, all errors are retried (default behavior).
	// If specified and evaluates to false, no retry occurs.
	// Example: __error.message.contains('rate limit') || __error.statusCode == 429
	RetryIf *celexp.Expression `json:"retryIf,omitempty" yaml:"retryIf,omitempty" doc:"CEL expression evaluated on failure to determine if retry should occur. Binds __error as a map with keys: __error.message (string), __error.type ('http'|'exec'|'timeout'|'validation'|'unknown'), __error.statusCode (int), __error.exitCode (int), __error.attempt (int, 1-based), and __error.maxAttempts (int). Use __error.message.contains(...) rather than __error.contains(...)." maxLength:"4096" example:"__error.message.contains('rate limit') || __error.statusCode == 429"`

	// Until is a CEL expression evaluated after each non-error execution to
	// determine when asynchronous polling is complete. The candidate provider
	// output is bound to both __result and __self (alongside _, __actions,
	// __execution, __cwd, and __request). While false and attempt < maxAttempts,
	// RetryExecutor waits according to backoff, initialDelay, and maxDelay and
	// re-executes the action; when maxAttempts is exhausted with until still
	// false, the action fails and preserves the final candidate output.
	Until *celexp.Expression `json:"until,omitempty" yaml:"until,omitempty" doc:"CEL expression evaluated after each non-error execution to determine when polling is complete. Binds the candidate provider output to both __result and __self (alongside _, __actions, __execution, __cwd, and __request). Repeats per backoff/initialDelay/maxDelay while false until maxAttempts is reached." maxLength:"4096" example:"__result.status == 'completed'"`
}

// BackoffType defines the backoff strategy for retries.
type BackoffType string

const (
	// BackoffFixed uses a constant delay between retries.
	BackoffFixed BackoffType = "fixed"

	// BackoffLinear increases delay linearly (initialDelay * attempt).
	BackoffLinear BackoffType = "linear"

	// BackoffExponential doubles the delay with each retry.
	BackoffExponential BackoffType = "exponential"
)

// IsValid returns true if the backoff type is valid.
func (b BackoffType) IsValid() bool {
	switch b {
	case BackoffFixed, BackoffLinear, BackoffExponential, "":
		return true
	default:
		return false
	}
}

// OrDefault returns the backoff type or the default (BackoffFixed) if empty.
func (b BackoffType) OrDefault() BackoffType {
	if b == "" {
		return BackoffFixed
	}
	return b
}

// ActionStatus represents the execution status of an action.
//
//nolint:revive // ActionStatus is intentionally named for clarity in domain context
type ActionStatus string

const (
	// StatusPending indicates the action has not started.
	StatusPending ActionStatus = "pending"

	// StatusRunning indicates the action is currently executing.
	StatusRunning ActionStatus = "running"

	// StatusSucceeded indicates the action completed successfully.
	StatusSucceeded ActionStatus = "succeeded"

	// StatusFailed indicates the action failed.
	StatusFailed ActionStatus = "failed"

	// StatusSkipped indicates the action was not executed.
	StatusSkipped ActionStatus = "skipped"

	// StatusTimeout indicates the action exceeded its timeout.
	StatusTimeout ActionStatus = "timeout"

	// StatusCancelled indicates the action was cancelled.
	StatusCancelled ActionStatus = "cancelled"
)

// IsTerminal returns true if the status is a terminal state.
func (s ActionStatus) IsTerminal() bool {
	switch s {
	case StatusSucceeded, StatusFailed, StatusSkipped, StatusTimeout, StatusCancelled:
		return true
	case StatusPending, StatusRunning:
		return false
	default:
		return false
	}
}

// IsSuccess returns true if the status indicates successful completion.
func (s ActionStatus) IsSuccess() bool {
	return s == StatusSucceeded
}

// SkipReason indicates why an action was skipped.
type SkipReason string

const (
	// SkipReasonCondition indicates the when condition evaluated to false.
	SkipReasonCondition SkipReason = "condition"

	// SkipReasonDependencyFailed indicates a required dependency failed.
	SkipReasonDependencyFailed SkipReason = "dependency-failed"

	// SkipReasonUpToDate indicates the action was skipped because its source
	// and generates fingerprints match stored state (no changes since last run).
	SkipReasonUpToDate SkipReason = "up-to-date"
)

// ActionResult represents the result of an action execution.
// It is stored in the __actions namespace and accessible to dependent actions.
//
//nolint:revive // ActionResult is intentionally named for clarity in domain context
type ActionResult struct {
	// Inputs contains the resolved input values that were passed to the provider.
	Inputs map[string]any `json:"inputs" yaml:"inputs" doc:"Resolved inputs passed to provider"`

	// Results contains the output data from the provider.
	// This is accessible as __actions.<name>.results in CEL/templates.
	Results any `json:"results,omitempty" yaml:"results,omitempty" doc:"Provider output data"`

	// Status is the final execution status.
	Status ActionStatus `json:"status" yaml:"status" doc:"Execution status" maxLength:"16" example:"success"`

	// Provider is the name of the provider that executed the action.
	Provider string `json:"provider,omitempty" yaml:"provider,omitempty" doc:"Action provider name" maxLength:"256" example:"exec"`

	// ProviderVersion is the resolved version of the provider that executed the action.
	ProviderVersion string `json:"providerVersion,omitempty" yaml:"providerVersion,omitempty" doc:"Resolved provider version" maxLength:"64" example:"1.2.0"`

	// ProviderSource is the source provenance of the provider (builtin or catalog/origin).
	ProviderSource string `json:"providerSource,omitempty" yaml:"providerSource,omitempty" doc:"Provider source provenance (builtin or catalog/origin)" maxLength:"256" example:"builtin"`

	// SkipReason explains why the action was skipped (if Status is StatusSkipped).
	SkipReason SkipReason `json:"skipReason,omitempty" yaml:"skipReason,omitempty" doc:"Reason for skipping (if skipped)" maxLength:"32" example:"condition"`

	// StartTime is when execution began.
	StartTime *time.Time `json:"startTime,omitempty" yaml:"startTime,omitempty" doc:"Execution start time"`

	// EndTime is when execution completed.
	EndTime *time.Time `json:"endTime,omitempty" yaml:"endTime,omitempty" doc:"Execution end time"`

	// Error contains the error message if Status is StatusFailed or StatusTimeout.
	Error string `json:"error,omitempty" yaml:"error,omitempty" doc:"Error message (if failed)" maxLength:"4096" example:"command exited with code 1"`

	// Attempts is the number of execution attempts performed (including retries).
	// It is 1 for actions without retry, or the final attempt count when retry
	// is configured. Used to build the __error context for continueOnError.
	Attempts int `json:"attempts,omitempty" yaml:"attempts,omitempty" doc:"Number of execution attempts performed (including retries)" maximum:"100" example:"1"`

	// Streamed indicates the provider already wrote its output to the terminal.
	// When true, the CLI output layer should not re-print the action's results.
	Streamed bool `json:"streamed,omitempty" yaml:"streamed,omitempty" doc:"Whether output was streamed to terminal"`
}

// Duration returns the execution duration, or zero if not available.
func (r *ActionResult) Duration() time.Duration {
	if r.StartTime == nil || r.EndTime == nil {
		return 0
	}
	return r.EndTime.Sub(*r.StartTime)
}

// ForEachIterationResult represents the result of a single forEach iteration.
// When an action uses forEach, results are collected into an array of these.
type ForEachIterationResult struct {
	// Index is the 0-based iteration index.
	Index int `json:"index" yaml:"index" doc:"Iteration index (0-based)" maximum:"10000" example:"0"`

	// Name is the expanded action name (e.g., "deploy[0]", "deploy[1]").
	Name string `json:"name" yaml:"name" doc:"Expanded action name" maxLength:"150" example:"deploy[0]"`

	// Results contains the output data from this iteration.
	Results any `json:"results,omitempty" yaml:"results,omitempty" doc:"Iteration output data"`

	// Status is the execution status of this iteration.
	Status ActionStatus `json:"status" yaml:"status" doc:"Iteration execution status" maxLength:"16" example:"success"`

	// StartTime is when this iteration began.
	StartTime *time.Time `json:"startTime,omitempty" yaml:"startTime,omitempty" doc:"Iteration start time"`

	// EndTime is when this iteration completed.
	EndTime *time.Time `json:"endTime,omitempty" yaml:"endTime,omitempty" doc:"Iteration end time"`

	// Error contains the error message if this iteration failed.
	Error string `json:"error,omitempty" yaml:"error,omitempty" doc:"Error message (if failed)" maxLength:"4096" example:"timeout exceeded"`
}

// Duration returns the iteration execution duration, or zero if not available.
func (r *ForEachIterationResult) Duration() time.Duration {
	if r.StartTime == nil || r.EndTime == nil {
		return 0
	}
	return r.EndTime.Sub(*r.StartTime)
}
