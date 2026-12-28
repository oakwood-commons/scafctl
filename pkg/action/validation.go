// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package action

import (
	"context"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/bmatcuk/doublestar/v4"
	"github.com/oakwood-commons/scafctl/pkg/celexp"
	"github.com/oakwood-commons/scafctl/pkg/gotmpl"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/spec"
)

// actionNameRegex validates action names.
// Names must start with a letter or underscore, followed by alphanumerics, underscores, or hyphens.
var actionNameRegex = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_-]*$`)

// reservedNames are variable names that cannot be used as action aliases.
// These are reserved for the CEL expression context.
var reservedNames = map[string]bool{
	"_":           true,
	"__actions":   true,
	"__cwd":       true,
	"__outputDir": true,
	"__execution": true,
	"__plan":      true,
	"__item":      true,
	"__index":     true,
	"__error":     true,
	"__self":      true,
	"__request":   true,
	"__result":    true,
	"true":        true,
	"false":       true,
	"null":        true,
}

// ValidationError provides detailed validation failure information.
// It contains context about where the validation error occurred.
type ValidationError struct {
	// Section is the workflow section where the error occurred ("actions" or "finally").
	Section string `json:"section,omitempty" yaml:"section,omitempty" doc:"Workflow section (actions or finally)" example:"actions"`

	// ActionName is the name of the action with the validation error.
	ActionName string `json:"actionName,omitempty" yaml:"actionName,omitempty" doc:"Action that failed validation" example:"deploy"`

	// Field is the specific field that failed validation.
	Field string `json:"field,omitempty" yaml:"field,omitempty" doc:"Field that failed validation" example:"dependsOn"`

	// Message is the human-readable validation error message.
	Message string `json:"message" yaml:"message" doc:"Validation failure message" maxLength:"500"`
}

// Error implements the error interface.
func (e *ValidationError) Error() string {
	var parts []string

	if e.Section != "" {
		parts = append(parts, e.Section)
	}
	if e.ActionName != "" {
		parts = append(parts, e.ActionName)
	}
	if e.Field != "" {
		parts = append(parts, e.Field)
	}

	if len(parts) > 0 {
		return fmt.Sprintf("%s: %s", strings.Join(parts, "."), e.Message)
	}
	return e.Message
}

// AggregatedValidationError represents multiple validation errors.
// This is returned when ValidateWorkflow finds multiple issues.
type AggregatedValidationError struct {
	// Errors contains all validation errors found.
	Errors []*ValidationError `json:"errors" yaml:"errors" doc:"All validation errors" minItems:"1"`
}

// Error implements the error interface.
func (e *AggregatedValidationError) Error() string {
	if len(e.Errors) == 0 {
		return "validation failed (no details)"
	}

	if len(e.Errors) == 1 {
		return e.Errors[0].Error()
	}

	var sb strings.Builder
	fmt.Fprintf(&sb, "workflow validation failed with %d errors:\n", len(e.Errors))
	for i, err := range e.Errors {
		fmt.Fprintf(&sb, "  %d. %s\n", i+1, err.Error())
	}
	return strings.TrimSuffix(sb.String(), "\n")
}

// HasErrors returns true if there are any validation errors.
func (e *AggregatedValidationError) HasErrors() bool {
	return len(e.Errors) > 0
}

// AddError adds a validation error.
func (e *AggregatedValidationError) AddError(err *ValidationError) {
	e.Errors = append(e.Errors, err)
}

// ToError returns nil if no errors, or the AggregatedValidationError itself.
func (e *AggregatedValidationError) ToError() error {
	if !e.HasErrors() {
		return nil
	}
	return e
}

// RegistryInterface defines the provider registry operations needed for validation.
// This interface allows for mocking in tests.
type RegistryInterface interface {
	// Get retrieves a provider by name.
	Get(name string) (provider.Provider, bool)

	// Has checks if a provider exists.
	Has(name string) bool
}

// ValidateWorkflow validates the entire workflow definition.
// It checks all validation rules and returns an aggregated error if any fail.
// Pass nil for registry to skip provider capability checks.
func ValidateWorkflow(w *Workflow, registry RegistryInterface) error {
	if w == nil {
		return &ValidationError{
			Message: "workflow cannot be nil",
		}
	}

	errs := &AggregatedValidationError{}

	// Validate workflow-level resultSchemaMode
	if w.ResultSchemaMode != "" && !w.ResultSchemaMode.IsValid() {
		errs.AddError(&ValidationError{
			Field:   "resultSchemaMode",
			Message: fmt.Sprintf("resultSchemaMode must be 'error', 'warn', or 'ignore', got %q", w.ResultSchemaMode),
		})
	}

	// Collect all action names across sections for uniqueness check
	allNames := make(map[string]string) // name -> section

	// Pre-collect all action names from both sections for alias conflict detection.
	// This is separate from allNames because allNames is populated incrementally
	// during validation to detect duplicate action names, while allActionNames
	// needs all names upfront to catch alias-vs-action-name conflicts.
	allActionNames := make(map[string]string) // name -> section
	for name := range w.Actions {
		allActionNames[name] = "actions"
	}
	for name := range w.Finally {
		if _, exists := allActionNames[name]; !exists {
			allActionNames[name] = "finally"
		}
	}

	// Collect all aliases for uniqueness check (alias -> section.actionName)
	allAliases := make(map[string]string)

	// Validate actions section
	validateSection(w.Actions, "actions", allNames, allActionNames, allAliases, w, registry, errs)

	// Validate finally section
	validateSection(w.Finally, "finally", allNames, allActionNames, allAliases, w, registry, errs)

	// Validate workflow-level env map after sections so allAliases is complete.
	validateWorkflowEnv(w, allAliases, errs)

	// Validate workflow-level defaultOutputDir after sections so allAliases is complete.
	validateWorkflowDefaultOutputDir(w, allAliases, errs)

	// Validate workflow outputs after sections so allActionNames is complete.
	validateWorkflowOutputs(w, allActionNames, errs)

	return errs.ToError()
}

func validateWorkflowOutputs(w *Workflow, allActionNames map[string]string, errs *AggregatedValidationError) {
	if w == nil || len(w.Outputs) == 0 {
		return
	}

	names := make([]string, 0, len(w.Outputs))
	for name := range w.Outputs {
		names = append(names, name)
	}
	sort.Strings(names)

	for _, name := range names {
		if !actionNameRegex.MatchString(name) {
			errs.AddError(&ValidationError{
				Section:    "outputs",
				ActionName: name,
				Field:      "name",
				Message:    fmt.Sprintf("output name must match pattern ^[a-zA-Z_][a-zA-Z0-9_-]*$, got %q", name),
			})
		}
		if strings.HasPrefix(name, "__") {
			errs.AddError(&ValidationError{
				Section:    "outputs",
				ActionName: name,
				Field:      "name",
				Message:    "output names starting with '__' are reserved",
			})
		}
		if strings.ContainsAny(name, "[]") {
			errs.AddError(&ValidationError{
				Section:    "outputs",
				ActionName: name,
				Field:      "name",
				Message:    "output names cannot contain '[' or ']'",
			})
		}

		out := w.Outputs[name]
		if out == nil {
			errs.AddError(&ValidationError{
				Section:    "outputs",
				ActionName: name,
				Message:    "output definition cannot be nil",
			})
			continue
		}

		if out.Value == nil {
			errs.AddError(&ValidationError{
				Section:    "outputs",
				ActionName: name,
				Field:      "value",
				Message:    "output value is required",
			})
			continue
		}

		vars := out.Value.ReferencedVariables()
		disallowedVars := []struct {
			name   string
			reason string
		}{
			{celexp.VarItem, "not inside a forEach loop"},
			{celexp.VarIndex, "not inside a forEach loop"},
			{celexp.VarError, "only available in error-handling expressions"},
			{celexp.VarSelf, "only available in resolver transform/validate phases"},
			{"__result", "only available in retry.until expressions"},
			{celexp.VarPlan, "only available in resolver phases"},
			{celexp.VarParams, "only available in resolver phases"},
		}
		for _, dv := range disallowedVars {
			if _, ok := vars[dv.name]; ok {
				errs.AddError(&ValidationError{
					Section:    "outputs",
					ActionName: name,
					Field:      "value",
					Message:    fmt.Sprintf("workflow.outputs cannot reference %s (%s)", dv.name, dv.reason),
				})
			}
		}

		actionRefs := make(map[string]struct{})
		extractRefsFromValueRef(out.Value, actionRefs)
		if len(actionRefs) > 0 {
			sortedRefs := make([]string, 0, len(actionRefs))
			for ref := range actionRefs {
				sortedRefs = append(sortedRefs, ref)
			}
			sort.Strings(sortedRefs)

			for _, ref := range sortedRefs {
				// Strip optional forEach index suffix (e.g., "deploy[0]" -> "deploy")
				// so outputs referencing expanded forEach iterations validate cleanly.
				baseRef := ref
				if idx := strings.IndexByte(ref, '['); idx > 0 {
					baseRef = ref[:idx]
				}
				if _, exists := allActionNames[ref]; !exists {
					if _, baseExists := allActionNames[baseRef]; !baseExists {
						errs.AddError(&ValidationError{
							Section:    "outputs",
							ActionName: name,
							Field:      "value",
							Message:    fmt.Sprintf("__actions reference to %q: action not found", ref),
						})
					}
				}
			}
		}
	}
}

func validateWorkflowEnv(w *Workflow, allAliases map[string]string, errs *AggregatedValidationError) {
	if w == nil || len(w.Env) == 0 {
		return
	}
	keys := make([]string, 0, len(w.Env))
	for k := range w.Env {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	for _, key := range keys {
		field := fmt.Sprintf("env.%s", key)
		if key == "" {
			field = "env"
		}
		if err := ValidateEnvVarName(key); err != nil {
			errs.AddError(&ValidationError{
				Field:   field,
				Message: err.Error(),
			})
		}

		vr := w.Env[key]
		if vr == nil {
			continue
		}
		vars := vr.ReferencedVariables()
		if _, ok := vars[celexp.VarActions]; ok {
			errs.AddError(&ValidationError{
				Field:   field,
				Message: "workflow.env cannot reference __actions (evaluated before actions run)",
			})
		}
		if _, ok := vars[celexp.VarItem]; ok {
			errs.AddError(&ValidationError{
				Field:   field,
				Message: "workflow.env cannot reference __item (not inside a forEach loop)",
			})
		}
		if _, ok := vars[celexp.VarIndex]; ok {
			errs.AddError(&ValidationError{
				Field:   field,
				Message: "workflow.env cannot reference __index (not inside a forEach loop)",
			})
		}
		for _, alias := range collectTopLevelActionAliasRefs(vr, allAliases) {
			errs.AddError(&ValidationError{
				Field:   field,
				Message: fmt.Sprintf("workflow.env cannot reference action alias %q (evaluated before actions run)", alias),
			})
		}
	}
}

// ErrMsgDefaultOutputDirSensitive is reported when spec.workflow.defaultOutputDir
// references credentials (scrt:/tkn:) or sensitive resolvers.
const ErrMsgDefaultOutputDirSensitive = "spec.workflow.defaultOutputDir cannot reference secrets or sensitive resolvers: output directory paths are visible on disk"

func validateWorkflowDefaultOutputDir(w *Workflow, allAliases map[string]string, errs *AggregatedValidationError) {
	if w == nil || w.DefaultOutputDir == nil {
		return
	}
	if w.DefaultOutputDir.ContainsCredentialRef() {
		errs.AddError(&ValidationError{
			Field:   "defaultOutputDir",
			Message: ErrMsgDefaultOutputDirSensitive,
		})
	}
	vars := w.DefaultOutputDir.ReferencedVariables()
	disallowedVars := []struct {
		name   string
		reason string
	}{
		{celexp.VarActions, "evaluated before actions run"},
		{celexp.VarOutputDir, "cannot reference itself before output directory is resolved"},
		{celexp.VarExecution, "only available during action and output phases"},
		{celexp.VarItem, "not inside a forEach loop"},
		{celexp.VarIndex, "not inside a forEach loop"},
		{celexp.VarError, "only available in error-handling expressions"},
		{celexp.VarSelf, "only available in resolver transform/validate phases"},
		{"__result", "only available in retry.until expressions"},
		{celexp.VarPlan, "only available in resolver phases"},
		{celexp.VarParams, "only available in resolver phases"},
	}
	for _, dv := range disallowedVars {
		if _, ok := vars[dv.name]; ok {
			errs.AddError(&ValidationError{
				Field:   "defaultOutputDir",
				Message: fmt.Sprintf("workflow.defaultOutputDir cannot reference %s (%s)", dv.name, dv.reason),
			})
		}
	}
	for _, alias := range collectTopLevelActionAliasRefs(w.DefaultOutputDir, allAliases) {
		errs.AddError(&ValidationError{
			Field:   "defaultOutputDir",
			Message: fmt.Sprintf("workflow.defaultOutputDir cannot reference action alias %q (evaluated before actions run)", alias),
		})
	}
}

// validateSection validates all actions in a workflow section.
func validateSection(
	actions map[string]*Action,
	section string,
	allNames map[string]string,
	allActionNames map[string]string,
	allAliases map[string]string,
	workflow *Workflow,
	registry RegistryInterface,
	errs *AggregatedValidationError,
) {
	for name, action := range actions {
		// Set action name from map key
		if action != nil && action.Name != name {
			action.Name = name
		}

		// Validate action name
		validateActionName(name, section, allNames, errs)

		// Register name for uniqueness tracking
		if _, exists := allNames[name]; !exists {
			allNames[name] = section
		}

		if action == nil {
			errs.AddError(&ValidationError{
				Section:    section,
				ActionName: name,
				Message:    "action definition cannot be nil",
			})
			continue
		}

		// Validate alias if present
		if action.Alias != "" {
			validateAlias(action, section, allActionNames, allAliases, errs)
		}

		// Validate individual action
		validateAction(action, section, workflow, registry, errs)
	}

	// Validate no dependency cycles within section
	validateNoCycles(actions, section, errs)
}

// validateActionName validates an action name.
func validateActionName(name, section string, allNames map[string]string, errs *AggregatedValidationError) {
	// Rule 1: Action names must match regex
	if !actionNameRegex.MatchString(name) {
		errs.AddError(&ValidationError{
			Section:    section,
			ActionName: name,
			Field:      "name",
			Message:    fmt.Sprintf("action name must match pattern ^[a-zA-Z_][a-zA-Z0-9_-]*$, got %q", name),
		})
	}

	// Rule 2: Action names starting with __ are reserved
	if strings.HasPrefix(name, "__") {
		errs.AddError(&ValidationError{
			Section:    section,
			ActionName: name,
			Field:      "name",
			Message:    "action names starting with '__' are reserved",
		})
	}

	// Rule 3: Action names containing [ or ] are reserved
	if strings.ContainsAny(name, "[]") {
		errs.AddError(&ValidationError{
			Section:    section,
			ActionName: name,
			Field:      "name",
			Message:    "action names containing '[' or ']' are reserved for forEach expansion",
		})
	}

	// Rule 4: Action names must be unique across all sections
	if existingSection, exists := allNames[name]; exists {
		errs.AddError(&ValidationError{
			Section:    section,
			ActionName: name,
			Field:      "name",
			Message:    fmt.Sprintf("action name %q already defined in %s section", name, existingSection),
		})
	}
}

// validateAlias validates an action's alias.
func validateAlias(
	action *Action,
	section string,
	allNames map[string]string,
	allAliases map[string]string,
	errs *AggregatedValidationError,
) {
	alias := action.Alias

	// Rule: Alias must match the action name regex
	if !actionNameRegex.MatchString(alias) {
		errs.AddError(&ValidationError{
			Section:    section,
			ActionName: action.Name,
			Field:      "alias",
			Message:    fmt.Sprintf("alias must match pattern ^[a-zA-Z_][a-zA-Z0-9_-]*$, got %q", alias),
		})
	}

	// Rule: Alias cannot start with "__" (reserved prefix)
	if strings.HasPrefix(alias, "__") {
		errs.AddError(&ValidationError{
			Section:    section,
			ActionName: action.Name,
			Field:      "alias",
			Message:    fmt.Sprintf("alias %q cannot start with '__' (reserved prefix)", alias),
		})
	}

	// Rule: Alias cannot be a reserved name
	if reservedNames[alias] {
		errs.AddError(&ValidationError{
			Section:    section,
			ActionName: action.Name,
			Field:      "alias",
			Message:    fmt.Sprintf("alias %q is a reserved name", alias),
		})
	}

	// Rule: Alias cannot conflict with any action name
	if existingSection, exists := allNames[alias]; exists {
		errs.AddError(&ValidationError{
			Section:    section,
			ActionName: action.Name,
			Field:      "alias",
			Message:    fmt.Sprintf("alias %q conflicts with action name in %s section", alias, existingSection),
		})
	}

	// Rule: Alias must be unique across all aliases
	if existingAction, exists := allAliases[alias]; exists {
		errs.AddError(&ValidationError{
			Section:    section,
			ActionName: action.Name,
			Field:      "alias",
			Message:    fmt.Sprintf("alias %q already used by action %s", alias, existingAction),
		})
	}

	// Register alias for uniqueness tracking
	allAliases[alias] = section + "." + action.Name
}

// validateAction validates an individual action definition.
func validateAction(
	action *Action,
	section string,
	workflow *Workflow,
	registry RegistryInterface,
	errs *AggregatedValidationError,
) {
	// Validate dependsOn references
	validateDependsOn(action, section, workflow, errs)

	// Validate exclusive references
	if len(action.Exclusive) > 0 {
		validateExclusive(action, section, workflow, errs)
	}

	// Validate provider
	validateProvider(action, section, registry, errs)

	// Validate __actions references in inputs
	validateActionsReferences(action, section, workflow, errs)

	// Rule 10: ForEach only allowed in actions section
	if action.ForEach != nil && section == "finally" {
		errs.AddError(&ValidationError{
			Section:    section,
			ActionName: action.Name,
			Field:      "forEach",
			Message:    "forEach is not allowed in finally section",
		})
	}

	// Validate forEach configuration
	if action.ForEach != nil {
		validateForEach(action, section, errs)
	}

	// Validate retry configuration
	if action.Retry != nil {
		validateRetry(action, section, errs)
	}

	// Validate onError
	if action.OnError != "" && !action.OnError.IsValid() {
		errs.AddError(&ValidationError{
			Section:    section,
			ActionName: action.Name,
			Field:      "onError",
			Message:    fmt.Sprintf("onError must be 'fail' or 'continue', got %q", action.OnError),
		})
	}

	// Validate resultSchemaMode
	if action.ResultSchemaMode != "" && !action.ResultSchemaMode.IsValid() {
		errs.AddError(&ValidationError{
			Section:    section,
			ActionName: action.Name,
			Field:      "resultSchemaMode",
			Message:    fmt.Sprintf("resultSchemaMode must be 'error', 'warn', or 'ignore', got %q", action.ResultSchemaMode),
		})
	}

	// Validate sources/generates glob patterns
	validateSources(action, section, errs)
}

// validateExclusive validates exclusive action references.
// Referenced actions must exist in the same section and cannot be self-references.
func validateExclusive(action *Action, section string, workflow *Workflow, errs *AggregatedValidationError) {
	var validActions map[string]*Action
	switch section {
	case "actions":
		validActions = workflow.Actions
	case "finally":
		validActions = workflow.Finally
	}

	for i, ref := range action.Exclusive {
		// Self-reference is invalid
		if ref == action.Name {
			errs.AddError(&ValidationError{
				Section:    section,
				ActionName: action.Name,
				Field:      fmt.Sprintf("exclusive[%d]", i),
				Message:    "action cannot exclude itself",
			})
			continue
		}

		// Referenced action must exist in the same section
		if _, exists := validActions[ref]; !exists {
			errs.AddError(&ValidationError{
				Section:    section,
				ActionName: action.Name,
				Field:      fmt.Sprintf("exclusive[%d]", i),
				Message:    fmt.Sprintf("exclusive reference %q not found in %s section", ref, section),
			})
		}
	}
}

// validateDependsOn validates action dependencies.
func validateDependsOn(action *Action, section string, workflow *Workflow, errs *AggregatedValidationError) {
	for _, dep := range action.DependsOn {
		// Rule 5 & 6: dependsOn must reference actions in the same section. The
		// valid-target set is derived from the shared source of truth so it stays
		// in lockstep with dependsOn completion.
		validActions := workflow.SectionActions(section)

		if _, exists := validActions[dep]; !exists {
			msg := fmt.Sprintf("dependency %q not found in %s section", dep, section)
			if section == "finally" {
				msg += fmt.Sprintf("; to read results from %q, reference it via __actions['%s'] in your inputs or when condition (dependencies are auto-inferred from __actions references)", dep, dep)
			}
			errs.AddError(&ValidationError{
				Section:    section,
				ActionName: action.Name,
				Field:      "dependsOn",
				Message:    msg,
			})
		}

		// Check for self-reference
		if dep == action.Name {
			errs.AddError(&ValidationError{
				Section:    section,
				ActionName: action.Name,
				Field:      "dependsOn",
				Message:    "action cannot depend on itself",
			})
		}
	}
}

// validateProvider validates the provider configuration.
func validateProvider(action *Action, section string, registry RegistryInterface, errs *AggregatedValidationError) {
	// An action may invoke a call definition instead of naming a provider
	// directly. In that case the provider is supplied by the call definition,
	// so a missing provider here is expected and validated by call validation.
	// Enforce mutual exclusivity here too: an action must not set both call and
	// provider, even though solution-level call validation also checks it.
	if action.HasCall() {
		if action.Provider != "" {
			errs.AddError(&ValidationError{
				Section:    section,
				ActionName: action.Name,
				Field:      "provider",
				Message:    fmt.Sprintf("action sets both call %q and provider %q — they are mutually exclusive", action.Call, action.Provider),
			})
		}
		return
	}

	if action.Provider == "" {
		errs.AddError(&ValidationError{
			Section:    section,
			ActionName: action.Name,
			Field:      "provider",
			Message:    "provider is required",
		})
		return
	}

	// Rule 8: Provider must exist and have CapabilityAction
	if registry == nil {
		// Skip provider validation if no registry provided
		return
	}

	p, exists := registry.Get(action.Provider)
	if !exists {
		errs.AddError(&ValidationError{
			Section:    section,
			ActionName: action.Name,
			Field:      "provider",
			Message:    fmt.Sprintf("provider %q not found", action.Provider),
		})
		return
	}

	// Skip capability checks when the provider is known by name only
	// (e.g. from bundle.plugins) — no implementation is loaded yet.
	if p == nil {
		return
	}

	// Check for CapabilityAction
	desc := p.Descriptor()
	if desc == nil {
		errs.AddError(&ValidationError{
			Section:    section,
			ActionName: action.Name,
			Field:      "provider",
			Message:    fmt.Sprintf("provider %q has no descriptor", action.Provider),
		})
		return
	}

	hasActionCapability := false
	for _, cp := range desc.Capabilities {
		if cp == provider.CapabilityAction {
			hasActionCapability = true
			break
		}
	}

	if !hasActionCapability {
		errs.AddError(&ValidationError{
			Section:    section,
			ActionName: action.Name,
			Field:      "provider",
			Message:    fmt.Sprintf("provider %q does not have action capability", action.Provider),
		})
	}
}

// validateActionsReferences validates __actions references in action inputs and when condition.
// Dependencies are automatically inferred from __actions references during graph
// building, so only existence of the referenced action is validated here.
func validateActionsReferences(action *Action, section string, workflow *Workflow, errs *AggregatedValidationError) {
	// Build a map from ref name -> the field that first introduces it, so each
	// validation error names the correct source field ("inputs" or "when").
	refField := make(map[string]string)

	// Collect refs from inputs first.
	inputRefs := make(map[string]struct{})
	for _, valueRef := range action.Inputs {
		extractRefsFromValueRef(valueRef, inputRefs)
	}
	for ref := range inputRefs {
		refField[ref] = "inputs"
	}

	// Collect refs from when condition; only record the field if not already seen in inputs.
	if action.When != nil && action.When.Expr != nil {
		whenRefs := make(map[string]struct{})
		extractRefsFromExpression(action.When.Expr, whenRefs)
		for ref := range whenRefs {
			if _, alreadyInInputs := refField[ref]; !alreadyInInputs {
				refField[ref] = "when"
			}
		}
	}

	// Collect refs from retry conditions so __actions references in retryIf/until are validated.
	if action.Retry != nil {
		if action.Retry.RetryIf != nil {
			retryRefs := make(map[string]struct{})
			extractRefsFromExpression(action.Retry.RetryIf, retryRefs)
			for ref := range retryRefs {
				if _, exists := refField[ref]; !exists {
					refField[ref] = "retry.retryIf"
				}
			}
		}
		if action.Retry.Until != nil {
			untilRefs := make(map[string]struct{})
			extractRefsFromExpression(action.Retry.Until, untilRefs)
			for ref := range untilRefs {
				if _, exists := refField[ref]; !exists {
					refField[ref] = "retry.until"
				}
			}
		}
	}

	// Sort ref names for deterministic validation error ordering.
	refs := make([]string, 0, len(refField))
	for ref := range refField {
		refs = append(refs, ref)
	}
	sort.Strings(refs)

	for _, ref := range refs {
		field := refField[ref]
		// Self-references create an implicit cycle during graph building; catch them early.
		if ref == action.Name {
			errs.AddError(&ValidationError{
				Section:    section,
				ActionName: action.Name,
				Field:      field,
				Message:    fmt.Sprintf("__actions reference to %q: an action cannot reference itself", ref),
			})
			continue
		}

		// For regular actions: referenced action must exist in the actions section
		if section == "actions" {
			if _, exists := workflow.Actions[ref]; !exists {
				errs.AddError(&ValidationError{
					Section:    section,
					ActionName: action.Name,
					Field:      field,
					Message:    fmt.Sprintf("__actions reference to %q: action not found", ref),
				})
			}
		}

		// For finally actions: referenced action must exist in regular actions or finally actions
		if section == "finally" {
			_, inActions := workflow.Actions[ref]
			_, inFinally := workflow.Finally[ref]

			if !inActions && !inFinally {
				errs.AddError(&ValidationError{
					Section:    section,
					ActionName: action.Name,
					Field:      field,
					Message:    fmt.Sprintf("__actions reference to %q: action not found", ref),
				})
			}
		}
	}
}

// extractRefsFromValueRef extracts __actions references from a ValueRef,
// including inline {expr:...}/{tmpl:...} ValueRef maps nested in map/array literals.
func extractRefsFromValueRef(v *spec.ValueRef, refs map[string]struct{}) {
	if v == nil {
		return
	}

	if v.Expr != nil {
		extractRefsFromExpression(v.Expr, refs)
	}

	if v.Tmpl != nil {
		extractRefsFromTemplate(v.Tmpl, refs)
	}

	if v.Literal != nil {
		extractRefsFromNestedLiteral(v.Literal, refs, 0)
	}
}

func extractRefsFromNestedLiteral(val any, refs map[string]struct{}, depth int) {
	if depth > maxDeferredLiteralDepth || val == nil {
		return
	}
	switch typed := val.(type) {
	case map[string]any:
		if spec.IsValueRefMap(typed) {
			if exprStr, ok := typed["expr"].(string); ok {
				e := celexp.Expression(exprStr)
				extractRefsFromExpression(&e, refs)
			}
			if tmplStr, ok := typed["tmpl"].(string); ok {
				t := gotmpl.GoTemplatingContent(tmplStr)
				extractRefsFromTemplate(&t, refs)
			}
			return
		}
		for _, item := range typed {
			extractRefsFromNestedLiteral(item, refs, depth+1)
		}
	case []any:
		for _, item := range typed {
			extractRefsFromNestedLiteral(item, refs, depth+1)
		}
	}
}

// extractRefsFromExpression extracts __actions references from a CEL expression.
func extractRefsFromExpression(expr *celexp.Expression, refs map[string]struct{}) {
	if expr == nil {
		return
	}

	// Use the RequiredVariables to check for __actions, then parse action names
	requiredVars, err := expr.RequiredVariables(context.TODO())
	if err != nil {
		// Can't parse expression, skip reference extraction
		return
	}

	if !slices.Contains(requiredVars, celexp.VarActions) {
		return
	}

	// Parse the expression to find __actions.<name> patterns
	exprStr := string(*expr)
	parseActionsRefsFromString(exprStr, refs)
}

// extractRefsFromTemplate extracts __actions references from a Go template.
func extractRefsFromTemplate(tmpl *gotmpl.GoTemplatingContent, refs map[string]struct{}) {
	if tmpl == nil {
		return
	}

	// Use GetGoTemplateReferences to parse the template
	tmplRefs, err := gotmpl.GetGoTemplateReferences(string(*tmpl), "", "")
	if err != nil {
		// Can't parse template, skip reference extraction
		return
	}

	for _, ref := range tmplRefs {
		// Skip scoped references inside {{ with }}/{{ range }} bodies
		if ref.Scoped {
			continue
		}

		// Template references come as .__actions.name.field or __actions.name.field
		// (including hyphenated or indexed keys from `index .__actions "deploy[0]"`).
		path := ref.Path
		if rest, ok := strings.CutPrefix(path, ".__actions."); ok {
			if name, _, _ := strings.Cut(rest, "."); name != "" {
				refs[name] = struct{}{}
			}
		} else if rest, ok := strings.CutPrefix(path, "__actions."); ok {
			if name, _, _ := strings.Cut(rest, "."); name != "" {
				refs[name] = struct{}{}
			}
		}
	}
}

// parseActionsRefsFromString parses __actions.<name> patterns from a string.
func parseActionsRefsFromString(s string, refs map[string]struct{}) {
	// Pattern: __actions.actionName or __actions["actionName"]
	// Occurrences inside single-quoted, double-quoted, or backtick-delimited string
	// literals are skipped so that e.g. 'prefix_actions.build' in a CEL string does
	// not produce a false dep.

	const sentinel = "__actions"
	idx := 0
	quoteChar := byte(0) // 0 = not inside a quoted string

	for idx < len(s) {
		ch := s[idx]

		// Track quote context; handle backslash-escaped quotes inside strings.
		// Backtick strings are raw (no escape sequences), so only the closing
		// backtick ends them.
		if quoteChar == 0 {
			if ch == '"' || ch == '\'' || ch == '`' {
				quoteChar = ch
				idx++
				continue
			}
		} else {
			// Backtick strings cannot contain escape sequences
			if quoteChar != '`' && ch == '\\' && idx+1 < len(s) {
				idx += 2 // skip escaped character (e.g. \", \')
				continue
			}
			if ch == quoteChar {
				quoteChar = 0
			}
			idx++
			continue
		}

		// Only attempt matches outside quoted strings
		if !strings.HasPrefix(s[idx:], sentinel) {
			idx++
			continue
		}

		idx += len(sentinel)
		if idx >= len(s) {
			break
		}

		// Expect . or [
		switch s[idx] {
		case '.':
			// __actions.name pattern
			idx++
			name := parseIdentifier(s[idx:])
			if name != "" {
				refs[name] = struct{}{}
				idx += len(name)
			}

		case '[':
			// __actions["name"] or __actions['name'] pattern
			idx++
			name := parseQuotedString(s[idx:])
			if name != "" {
				refs[name] = struct{}{}
				// Skip past the quoted string and closing bracket
				idx += len(name) + 2 // quotes
				if idx < len(s) && s[idx] == ']' {
					idx++
				}
			}
		}
	}
}

// parseIdentifier parses an identifier (action name) from a string.
func parseIdentifier(s string) string {
	var sb strings.Builder
	for _, c := range s {
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '-' {
			sb.WriteRune(c)
		} else {
			break
		}
	}
	return sb.String()
}

// parseQuotedString parses a quoted string.
func parseQuotedString(s string) string {
	if len(s) < 2 {
		return ""
	}

	quote := s[0]
	if quote != '"' && quote != '\'' {
		return ""
	}

	end := strings.IndexByte(s[1:], quote)
	if end == -1 {
		return ""
	}

	return s[1 : end+1]
}

// validateForEach validates the forEach configuration.
func validateForEach(action *Action, section string, errs *AggregatedValidationError) {
	forEach := action.ForEach

	// Rule 13: forEach.onError must be valid (deprecated field, still validated for back-compat)
	//nolint:staticcheck // validating the deprecated field while it remains supported
	if forEach.OnError != "" && !forEach.OnError.IsValid() {
		errs.AddError(&ValidationError{
			Section:    section,
			ActionName: action.Name,
			Field:      "forEach.onError",
			Message:    fmt.Sprintf("forEach.onError must be 'fail' or 'continue', got %q", forEach.OnError), //nolint:staticcheck // validating the deprecated field while it remains supported
		})
	}

	// Rule 14: forEach.concurrency must be >= 0
	if forEach.Concurrency < 0 {
		errs.AddError(&ValidationError{
			Section:    section,
			ActionName: action.Name,
			Field:      "forEach.concurrency",
			Message:    fmt.Sprintf("forEach.concurrency must be >= 0, got %d", forEach.Concurrency),
		})
	}

	// Rule 15: forEach item/index aliases cannot shadow engine-owned variables
	if err := (&spec.ForEachClause{Item: forEach.Item}).ValidateAliases(); err != nil {
		errs.AddError(&ValidationError{
			Section:    section,
			ActionName: action.Name,
			Field:      "forEach.item",
			Message:    err.Error(),
		})
	}
	if err := (&spec.ForEachClause{Index: forEach.Index}).ValidateAliases(); err != nil {
		errs.AddError(&ValidationError{
			Section:    section,
			ActionName: action.Name,
			Field:      "forEach.index",
			Message:    err.Error(),
		})
	}
}

// validateRetry validates the retry configuration.
func validateRetry(action *Action, section string, errs *AggregatedValidationError) {
	retry := action.Retry

	// Rule 11: retry.maxAttempts must be >= 1
	if retry.MaxAttempts < 1 {
		errs.AddError(&ValidationError{
			Section:    section,
			ActionName: action.Name,
			Field:      "retry.maxAttempts",
			Message:    fmt.Sprintf("retry.maxAttempts must be >= 1, got %d", retry.MaxAttempts),
		})
	}

	// Validate backoff type
	if retry.Backoff != "" && !retry.Backoff.IsValid() {
		errs.AddError(&ValidationError{
			Section:    section,
			ActionName: action.Name,
			Field:      "retry.backoff",
			Message:    fmt.Sprintf("retry.backoff must be 'fixed', 'linear', or 'exponential', got %q", retry.Backoff),
		})
	}

	// Validate retryIf CEL syntax when configured
	if retry.RetryIf != nil {
		expr := strings.TrimSpace(string(*retry.RetryIf))
		if expr == "" {
			errs.AddError(&ValidationError{
				Section:    section,
				ActionName: action.Name,
				Field:      "retry.retryIf",
				Message:    "retry.retryIf cannot be empty",
			})
		} else if err := celexp.ValidateSyntax(context.Background(), expr); err != nil {
			errs.AddError(&ValidationError{
				Section:    section,
				ActionName: action.Name,
				Field:      "retry.retryIf",
				Message:    fmt.Sprintf("invalid CEL expression in retry.retryIf: %v", err),
			})
		}
	}

	// Validate until CEL syntax when configured
	if retry.Until != nil {
		expr := strings.TrimSpace(string(*retry.Until))
		if expr == "" {
			errs.AddError(&ValidationError{
				Section:    section,
				ActionName: action.Name,
				Field:      "retry.until",
				Message:    "retry.until cannot be empty",
			})
		} else if err := celexp.ValidateSyntax(context.Background(), expr); err != nil {
			errs.AddError(&ValidationError{
				Section:    section,
				ActionName: action.Name,
				Field:      "retry.until",
				Message:    fmt.Sprintf("invalid CEL expression in retry.until: %v", err),
			})
		}
	}
}

// validateSources validates glob patterns in sources and generates fields.
func validateSources(action *Action, section string, errs *AggregatedValidationError) {
	for _, pattern := range action.Sources {
		if !doublestar.ValidatePattern(pattern) {
			errs.AddError(&ValidationError{
				Section:    section,
				ActionName: action.Name,
				Field:      "sources",
				Message:    fmt.Sprintf("invalid glob pattern: %q", pattern),
			})
		}
		if err := validateGlobSafety(pattern); err != nil {
			errs.AddError(&ValidationError{
				Section:    section,
				ActionName: action.Name,
				Field:      "sources",
				Message:    err.Error(),
			})
		}
	}
	for _, pattern := range action.Generates {
		if !doublestar.ValidatePattern(pattern) {
			errs.AddError(&ValidationError{
				Section:    section,
				ActionName: action.Name,
				Field:      "generates",
				Message:    fmt.Sprintf("invalid glob pattern: %q", pattern),
			})
		}
		if err := validateGlobSafety(pattern); err != nil {
			errs.AddError(&ValidationError{
				Section:    section,
				ActionName: action.Name,
				Field:      "generates",
				Message:    err.Error(),
			})
		}
	}
	// generates without sources is not useful
	if len(action.Generates) > 0 && len(action.Sources) == 0 {
		errs.AddError(&ValidationError{
			Section:    section,
			ActionName: action.Name,
			Field:      "generates",
			Message:    "generates requires sources to be set",
		})
	}

	// Validate fingerprint.scope
	if action.Fingerprint != nil && !action.Fingerprint.Scope.IsValid() {
		errs.AddError(&ValidationError{
			Section:    section,
			ActionName: action.Name,
			Field:      "fingerprint.scope",
			Message:    fmt.Sprintf("fingerprint.scope must be 'all' or 'files', got %q", action.Fingerprint.Scope),
		})
	}
}

// validateGlobSafety rejects absolute patterns and path traversal segments
// to prevent fingerprinting files outside the solution tree.
func validateGlobSafety(pattern string) error {
	if filepath.IsAbs(pattern) || strings.HasPrefix(pattern, "/") {
		return fmt.Errorf("absolute patterns not allowed: %q", pattern)
	}
	for _, seg := range strings.Split(filepath.Clean(pattern), string(filepath.Separator)) {
		if seg == ".." {
			return fmt.Errorf("path traversal not allowed: %q", pattern)
		}
	}
	return nil
}

// validateNoCycles checks for dependency cycles within a section.
func validateNoCycles(actions map[string]*Action, section string, errs *AggregatedValidationError) {
	// Build adjacency list
	deps := make(map[string][]string)
	for name, action := range actions {
		if action != nil {
			deps[name] = action.DependsOn
		}
	}

	// Rule 7: No dependency cycles
	cycle := findCycle(deps)
	if cycle != nil {
		errs.AddError(&ValidationError{
			Section: section,
			Field:   "dependsOn",
			Message: fmt.Sprintf("circular dependency detected: %s", strings.Join(cycle, " → ")),
		})
	}
}

// findCycle detects cycles in a dependency graph using DFS.
// Returns the cycle path if found, nil otherwise.
func findCycle(deps map[string][]string) []string {
	// State: 0 = unvisited, 1 = visiting, 2 = visited
	state := make(map[string]int)
	parent := make(map[string]string)

	var cycle []string

	var dfs func(node string) bool
	dfs = func(node string) bool {
		state[node] = 1 // visiting

		for _, dep := range deps[node] {
			if state[dep] == 1 {
				// Found a cycle - reconstruct the path
				cycle = []string{dep}
				for curr := node; curr != dep; curr = parent[curr] {
					cycle = append([]string{curr}, cycle...)
				}
				cycle = append(cycle, dep) // close the cycle
				return true
			}

			if state[dep] == 0 {
				parent[dep] = node
				if dfs(dep) {
					return true
				}
			}
		}

		state[node] = 2 // visited
		return false
	}

	// Start DFS from all unvisited nodes
	for node := range deps {
		if state[node] == 0 {
			if dfs(node) {
				return cycle
			}
		}
	}

	return nil
}
