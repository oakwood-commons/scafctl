// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package resolver

import (
	"time"

	"github.com/oakwood-commons/scafctl/pkg/spec"
)

// Type is an alias to spec.Type for backward compatibility.
type Type = spec.Type

// Type constants re-exported from spec for backward compatibility.
const (
	TypeString   = spec.TypeString
	TypeInt      = spec.TypeInt
	TypeFloat    = spec.TypeFloat
	TypeBool     = spec.TypeBool
	TypeArray    = spec.TypeArray
	TypeObject   = spec.TypeObject
	TypeTime     = spec.TypeTime
	TypeDuration = spec.TypeDuration
	TypeAny      = spec.TypeAny
)

// ErrorBehavior is an alias to spec.OnErrorBehavior for backward compatibility.
// New code should use spec.OnErrorBehavior directly.
type ErrorBehavior = spec.OnErrorBehavior

// ErrorBehavior constants re-exported from spec for backward compatibility.
const (
	ErrorBehaviorFail     = spec.OnErrorFail
	ErrorBehaviorContinue = spec.OnErrorContinue
)

// Phase step-count caps. These bound the number of provider steps allowed in a
// resolver phase, guarding against pathological solutions while leaving ample
// headroom for values assembled from many sequential steps. They must stay in
// sync with the maxItems struct tags on ResolvePhase.With, TransformPhase.With,
// and ValidatePhase.With (enforced by a drift-guard test). They are unexported
// because the tags do the enforcing; the constants exist only to document the
// value and guard against drift.
const (
	// maxResolveSteps is the maximum number of steps in a resolve phase.
	maxResolveSteps = 200
	// maxTransformSteps is the maximum number of steps in a transform phase.
	maxTransformSteps = 200
	// maxValidateSteps is the maximum number of steps in a validate phase.
	maxValidateSteps = 200
)

// Condition is an alias to spec.Condition for backward compatibility.
type Condition = spec.Condition

// ForEachClause is an alias to spec.ForEachClause for backward compatibility.
type ForEachClause = spec.ForEachClause

// CoerceType is re-exported from spec for backward compatibility.
var CoerceType = spec.CoerceType

// Config contains global resolver configuration
type Config struct {
	MaxValueSizeBytes  int64         `json:"maxValueSizeBytes,omitempty" yaml:"maxValueSizeBytes,omitempty" doc:"Maximum size in bytes for resolver values (default: 10MB)" example:"10485760"`
	WarnValueSizeBytes int64         `json:"warnValueSizeBytes,omitempty" yaml:"warnValueSizeBytes,omitempty" doc:"Warn when resolver value exceeds this size (default: 1MB)" example:"1048576"`
	MaxConcurrency     int           `json:"maxConcurrency,omitempty" yaml:"maxConcurrency,omitempty" doc:"Maximum number of resolvers executing concurrently per phase (default: unlimited)" example:"10"`
	PhaseTimeout       time.Duration `json:"phaseTimeout,omitempty" yaml:"phaseTimeout,omitempty" doc:"Maximum time for an entire phase to complete (default: 5m)" example:"300s"`
}

// Resolver represents a single resolver definition
type Resolver struct {
	// Metadata
	Name        string `json:"name" yaml:"name" doc:"Resolver name (must be unique)" example:"environment" pattern:"^[a-zA-Z_][a-zA-Z0-9_-]*$" patternDescription:"Must start with a letter or underscore, followed by letters, numbers, underscores, or hyphens"`
	Description string `json:"description,omitempty" yaml:"description,omitempty" doc:"Human-readable description" maxLength:"500" example:"Resolves the target deployment environment"`
	DisplayName string `json:"displayName,omitempty" yaml:"displayName,omitempty" doc:"Display name for UI" maxLength:"80" example:"Environment"`
	Sensitive   bool   `json:"sensitive,omitempty" yaml:"sensitive,omitempty" doc:"Whether value should be redacted in table output and logs (JSON/YAML output reveals values for machine consumption)" example:"false"`
	Internal    bool   `json:"internal,omitempty" yaml:"internal,omitempty" doc:"Whether this resolver is internal (excluded from default output, included in structured output)"`
	Explicit    bool   `json:"explicit,omitempty" yaml:"explicit,omitempty" doc:"If true, resolver only runs when explicitly named on the CLI"`
	Example     any    `json:"example,omitempty" yaml:"example,omitempty" doc:"Example value for documentation"`

	// Type declaration
	Type Type `json:"type,omitempty" yaml:"type,omitempty" doc:"Expected type of the resolved value" example:"string"`

	// Conditional execution
	When *Condition `json:"when,omitempty" yaml:"when,omitempty" doc:"Condition for executing this resolver"`

	// Explicit dependencies
	DependsOn []string `json:"dependsOn,omitempty" yaml:"dependsOn,omitempty" doc:"Explicit resolver dependencies (merged with auto-extracted dependencies)" maxItems:"100" example:"[\"config\", \"credentials\"]"`

	// Timeout
	Timeout *time.Duration `json:"timeout,omitempty" yaml:"timeout,omitempty" doc:"Maximum execution time (default: 30s)" example:"30s"`

	// Immutable locks the resolver's value in state after first execution. On subsequent
	// runs, the resolver still executes but its value is compared against the stored value.
	// If the values differ, execution fails with an error. Use this for non-deterministic
	// values (e.g., UUIDs) that must remain stable across runs. Requires the solution to
	// have a state block configured and enabled. Setting Immutable implies Persist.
	Immutable bool `json:"immutable,omitempty" yaml:"immutable,omitempty" doc:"Lock resolver value in state after first execution" example:"true"`

	// Persist records the resolver's value in state after each successful run so it can be
	// read back on a later run via the state provider. Unlike Immutable, the value is not
	// locked or verified -- it is overwritten with the latest value every run. Persistence
	// does not affect replay, does not skip execution, and does not feed the value back into
	// resolver inputs automatically. Requires the solution to have a state block configured
	// and enabled.
	Persist bool `json:"persist,omitempty" yaml:"persist,omitempty" doc:"Record resolver value in state after each run for later retrieval via the state provider" example:"true"`

	// Phases
	Resolve   *ResolvePhase   `json:"resolve" yaml:"resolve" doc:"Value resolution phase"`
	Transform *TransformPhase `json:"transform,omitempty" yaml:"transform,omitempty" doc:"Value transformation phase"`
	Validate  *ValidatePhase  `json:"validate,omitempty" yaml:"validate,omitempty" doc:"Value validation phase"`

	// Messages contains user-defined messages shown on resolver outcomes.
	Messages *Messages `json:"messages,omitempty" yaml:"messages,omitempty" doc:"Custom messages for resolver outcomes"`
}

// Messages holds user-defined messages displayed on resolver outcomes.
type Messages struct {
	// Error is shown when the resolver fails (resolve, transform, or validate phase).
	// Supports static strings, CEL expressions (expr:), and Go templates (tmpl:).
	// The resolver data map is available as _ and the error message as __error.
	Error *ValueRef `json:"error,omitempty" yaml:"error,omitempty" doc:"Custom message on resolver failure"`
}

// ResolvePhase defines how to obtain an initial value
type ResolvePhase struct {
	With  []ProviderSource `json:"with" yaml:"with" doc:"Ordered list of value sources" minItems:"1" maxItems:"200"`
	Until *Condition       `json:"until,omitempty" yaml:"until,omitempty" doc:"Stop condition (default: first non-null)"`
	When  *Condition       `json:"when,omitempty" yaml:"when,omitempty" doc:"Phase-level condition"`
}

// TransformPhase defines how to derive a new value
type TransformPhase struct {
	With []ProviderTransform `json:"with" yaml:"with" doc:"Ordered list of transformations" minItems:"1" maxItems:"200"`
	When *Condition          `json:"when,omitempty" yaml:"when,omitempty" doc:"Phase-level condition"`
}

// ValidatePhase defines validation constraints
type ValidatePhase struct {
	With []ProviderValidation `json:"with" yaml:"with" doc:"Validation rules" minItems:"1" maxItems:"200"`
	When *Condition           `json:"when,omitempty" yaml:"when,omitempty" doc:"Phase-level condition"`
}

// ProviderSource represents a single source in the resolve phase
type ProviderSource struct {
	spec.CallRef    `yaml:",inline"`
	Provider        string               `json:"provider,omitempty" yaml:"provider,omitempty" doc:"Provider reference (mutually exclusive with call): a short name resolved via builtins or bundle.plugins (parameter). A remote plugin is sourced by declaring its registry and version in bundle.plugins; the registry is never inlined in this name." example:"parameter" maxLength:"256"`
	Inputs          map[string]*ValueRef `json:"inputs,omitempty" yaml:"inputs,omitempty" doc:"Provider inputs" required:"false"`
	When            *Condition           `json:"when,omitempty" yaml:"when,omitempty" doc:"Source-level condition"`
	ContinueOnError *Condition           `json:"continueOnError,omitempty" yaml:"continueOnError,omitempty" doc:"Whether to continue (recover) when the provider fails. Accepts a boolean or a CEL expression evaluated with the error text bound as __error. Truthy skips this source and continues the fallback chain; falsy fails the resolver. Overrides the deprecated onError field."`
	OnError         ErrorBehavior        `json:"onError,omitempty" yaml:"onError,omitempty" deprecated:"true" deprecatedReplacement:"continueOnError" doc:"DEPRECATED: use continueOnError instead. Behavior when provider fails (continue, fail). Defaults to continue (fallback chain semantics). Use fail to stop on first error." example:"continue" default:"continue"`
	ForEach         *ForEachClause       `json:"forEach,omitempty" yaml:"forEach,omitempty" doc:"Iterate over array, executing provider for each element. Requires forEach.in (no __self in resolve phase)."`
}

// ProviderTransform represents a single transform step
type ProviderTransform struct {
	spec.CallRef    `yaml:",inline"`
	Provider        string               `json:"provider,omitempty" yaml:"provider,omitempty" doc:"Provider reference (mutually exclusive with call): a short name resolved via builtins or bundle.plugins (cel). A remote plugin is sourced by declaring its registry and version in bundle.plugins; the registry is never inlined in this name." example:"cel" maxLength:"256"`
	Inputs          map[string]*ValueRef `json:"inputs,omitempty" yaml:"inputs,omitempty" doc:"Provider inputs" required:"false"`
	When            *Condition           `json:"when,omitempty" yaml:"when,omitempty" doc:"Step-level condition"`
	ContinueOnError *Condition           `json:"continueOnError,omitempty" yaml:"continueOnError,omitempty" doc:"Whether to continue (recover) when the provider fails. Accepts a boolean or a CEL expression evaluated with the error text bound as __error. Truthy skips this step and keeps the current value; falsy fails the resolver. Overrides the deprecated onError field."`
	OnError         ErrorBehavior        `json:"onError,omitempty" yaml:"onError,omitempty" deprecated:"true" deprecatedReplacement:"continueOnError" doc:"DEPRECATED: use continueOnError instead. Behavior when provider fails (continue, fail)" example:"fail" default:"fail"`
	ForEach         *ForEachClause       `json:"forEach,omitempty" yaml:"forEach,omitempty" doc:"Iterate over array, executing provider for each element"`
}

// ProviderValidation represents a single validation rule
type ProviderValidation struct {
	spec.CallRef `yaml:",inline"`
	Provider     string               `json:"provider,omitempty" yaml:"provider,omitempty" doc:"Provider reference (mutually exclusive with call): a short name resolved via builtins or bundle.plugins (validation). A remote plugin is sourced by declaring its registry and version in bundle.plugins; the registry is never inlined in this name." example:"validation" maxLength:"256"`
	Inputs       map[string]*ValueRef `json:"inputs,omitempty" yaml:"inputs,omitempty" doc:"Provider inputs" required:"false"`
	When         *Condition           `json:"when,omitempty" yaml:"when,omitempty" doc:"Rule-level condition; the rule is skipped when this evaluates to false"`
	Message      *ValueRef            `json:"message,omitempty" yaml:"message,omitempty" doc:"Error message on validation failure"`
}
