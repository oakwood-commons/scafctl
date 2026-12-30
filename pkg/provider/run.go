// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/oakwood-commons/scafctl/pkg/redact"
	"github.com/oakwood-commons/scafctl/pkg/spec"
)

// RunOptions configures a direct provider execution.
type RunOptions struct {
	// Provider is the resolved provider to execute.  Required.
	Provider Provider `json:"-" yaml:"-" doc:"Resolved provider instance"`

	// Inputs are the key-value pairs passed to the provider.
	Inputs map[string]any `json:"inputs" yaml:"inputs" doc:"Provider input parameters"`

	// Capability is the capability to execute.
	// When empty, the first declared capability is used.
	Capability string `json:"capability,omitempty" yaml:"capability,omitempty" doc:"Capability to execute (from, transform, validation, authentication, action)" maxLength:"64"`

	// DryRun shows what would be executed without running the provider.
	DryRun bool `json:"dryRun,omitempty" yaml:"dryRun,omitempty" doc:"Preview execution without side effects"`
}

// RunResult is the structured output of a direct provider execution.
type RunResult struct {
	// Provider is the name of the provider that was executed.
	Provider string `json:"provider" yaml:"provider" doc:"Provider name" maxLength:"128" example:"http"`

	// Capability is the capability that was executed.
	Capability string `json:"capability" yaml:"capability" doc:"Capability that was executed" maxLength:"64" example:"from"`

	// Data is the provider's output data.
	Data any `json:"data" yaml:"data" doc:"Provider output data"`

	// Warnings from the provider execution.
	Warnings []string `json:"warnings,omitempty" yaml:"warnings,omitempty" doc:"Provider warnings"`

	// Metadata from the provider execution.
	Metadata map[string]any `json:"metadata,omitempty" yaml:"metadata,omitempty" doc:"Provider metadata"`

	// DryRun indicates this was a dry-run (no side effects).
	DryRun bool `json:"dryRun,omitempty" yaml:"dryRun,omitempty" doc:"Whether this was a dry-run"`

	// Duration is the execution time as a human-readable string (e.g. "1.23s").
	Duration string `json:"duration" yaml:"duration" doc:"Execution duration" maxLength:"32" example:"1.23s"`
}

// ResolveCapability determines which capability to use for execution.
// If capabilityName is non-empty it is validated against the provider's
// declared capabilities.  Otherwise the first declared capability is used.
func ResolveCapability(desc *Descriptor, capabilityName string) (Capability, error) {
	if desc == nil {
		return "", fmt.Errorf("provider descriptor cannot be nil")
	}

	if capabilityName != "" {
		requested := Capability(capabilityName)
		if !requested.IsValid() {
			return "", fmt.Errorf("invalid capability %q (valid: from, transform, validation, authentication, action)", capabilityName)
		}
		for _, c := range desc.Capabilities {
			if c == requested {
				return requested, nil
			}
		}
		capStrs := make([]string, len(desc.Capabilities))
		for i, c := range desc.Capabilities {
			capStrs[i] = string(c)
		}
		return "", fmt.Errorf("provider %q does not support capability %q (supported: %v)", desc.Name, capabilityName, capStrs)
	}

	if len(desc.Capabilities) == 0 {
		return "", fmt.Errorf("provider %q declares no capabilities", desc.Name)
	}
	return desc.Capabilities[0], nil
}

// EffectiveOperation returns the selected operation from inputs["operation"]
// when present and non-empty, falling back to defaultOperation.
func EffectiveOperation(inputs map[string]any, defaultOperation string) string {
	if op, ok := inputs["operation"].(string); ok && op != "" {
		return op
	}
	return defaultOperation
}

// ResolveCapabilityForInputs selects the execution capability for a direct
// provider invocation based on an optional explicit capabilityName and
// operation metadata. When capabilityName is empty:
//   - Write operations escalate to CapabilityAction when supported.
//   - Operations whose declared capabilities exclude the provider's primary
//     capability select the first operation capability supported by desc.
//   - Otherwise the provider's first declared capability is returned.
func ResolveCapabilityForInputs(desc *Descriptor, capabilityName string, inputs map[string]any, defaultOperation string) (Capability, error) {
	capability, err := ResolveCapability(desc, capabilityName)
	if err != nil || capabilityName != "" {
		return capability, err
	}

	opName := EffectiveOperation(inputs, defaultOperation)
	if opName != "" {
		if desc.IsWriteOperation(opName) && descriptorHasCapability(desc, CapabilityAction) {
			return CapabilityAction, nil
		}
		if op := desc.GetOperation(opName); op != nil && len(op.Capabilities) > 0 {
			if !slices.Contains(op.Capabilities, capability) {
				for _, c := range op.Capabilities {
					if descriptorHasCapability(desc, c) {
						return c, nil
					}
				}
			}
		}
	}

	return capability, nil
}

// CollectSensitiveInputValues returns all non-nil values across inputMaps whose
// keys match desc.SensitiveFields or extraSensitiveKeys (case-insensitive).
func CollectSensitiveInputValues(desc *Descriptor, extraSensitiveKeys []string, inputMaps ...map[string]any) []any {
	secretKeys := make(map[string]bool)
	for _, key := range extraSensitiveKeys {
		if trimmed := strings.TrimSpace(key); trimmed != "" {
			secretKeys[strings.ToLower(trimmed)] = true
		}
	}
	if desc != nil {
		for _, field := range desc.SensitiveFields {
			if trimmed := strings.TrimSpace(field); trimmed != "" {
				secretKeys[strings.ToLower(trimmed)] = true
			}
		}
	}
	if len(secretKeys) == 0 {
		return nil
	}

	var vals []any
	for _, m := range inputMaps {
		for k, v := range m {
			if v == nil {
				continue
			}
			if secretKeys[strings.ToLower(k)] {
				vals = append(vals, v)
			}
		}
	}
	return vals
}

// ValidateInputKeys checks that all keys in inputs exist in the provider
// schema's declared properties.  Returns an error listing unrecognized keys
// alongside the full list of valid keys.
func ValidateInputKeys(inputs map[string]any, desc *Descriptor) error {
	if desc.Schema == nil || len(desc.Schema.Properties) == 0 {
		return nil
	}

	validKeys := make(map[string]struct{}, len(desc.Schema.Properties))
	for k := range desc.Schema.Properties {
		validKeys[k] = struct{}{}
	}

	var unknown []string
	for k := range inputs {
		if _, ok := validKeys[k]; !ok {
			unknown = append(unknown, k)
		}
	}
	if len(unknown) == 0 {
		return nil
	}
	sort.Strings(unknown)

	valid := make([]string, 0, len(validKeys))
	for k := range validKeys {
		valid = append(valid, k)
	}
	sort.Strings(valid)

	return fmt.Errorf("unknown input keys for provider %q: %v (valid keys: %v)", desc.Name, unknown, valid)
}

// RunProvider executes a provider with the given options.  It resolves the
// capability, validates inputs, sets up the execution context, and calls
// Execute.  This is the shared domain entry point used by both the CLI
// command and the MCP tool.
//
// When no explicit capability is requested, RunProvider auto-promotes to
// action mode if the resolved operation is a write operation and the
// provider supports CapabilityAction.  This allows CLI and MCP callers to
// run write operations without explicitly specifying --capability action.
func RunProvider(ctx context.Context, opts RunOptions) (*RunResult, error) {
	if opts.Provider == nil {
		return nil, fmt.Errorf("provider is required")
	}

	desc := opts.Provider.Descriptor()
	if desc == nil {
		return nil, fmt.Errorf("provider returned a nil descriptor")
	}

	// Resolve capability, auto-promoting write operations to action mode when
	// no explicit capability was requested.
	capability, err := ResolveCapabilityForInputs(desc, opts.Capability, opts.Inputs, "")
	if err != nil {
		return nil, err
	}

	// Validate input keys against schema
	if err := ValidateInputKeys(opts.Inputs, desc); err != nil {
		return nil, err
	}

	// Set execution context
	ctx = WithExecutionMode(ctx, capability)
	ctx = WithDryRun(ctx, opts.DryRun)
	if opts.DryRun {
		ctx = spec.WithCredentialResolver(ctx, spec.PlaceholderCredentialResolver())
	}
	tracker := redact.FromContext(ctx)
	if tracker == nil {
		tracker = redact.NewTracker()
		ctx = redact.WithTracker(ctx, tracker)
	}

	// Execute
	start := time.Now()
	result, err := Execute(ctx, opts.Provider, opts.Inputs)
	elapsed := time.Since(start)
	if err != nil {
		return nil, tracker.RedactError(fmt.Errorf("provider execution failed: %w", err))
	}

	warnings := result.Output.Warnings
	metadata := result.Output.Metadata
	if len(result.SensitiveValues) > 0 {
		if len(warnings) > 0 {
			if scrubbed, ok := redact.DisplayAny(warnings, result.SensitiveValues, tracker).([]string); ok {
				warnings = scrubbed
			}
		}
		if len(metadata) > 0 {
			if scrubbed, ok := redact.DisplayAny(metadata, result.SensitiveValues, tracker).(map[string]any); ok {
				metadata = scrubbed
			}
		}
	}

	return &RunResult{
		Provider:   desc.Name,
		Capability: string(capability),
		Data:       ScrubPublicOutput(result.Output.Data, result.Sensitive, result.SensitiveValues, tracker),
		Warnings:   warnings,
		Metadata:   metadata,
		DryRun:     result.DryRun,
		Duration:   elapsed.String(),
	}, nil
}

// descriptorHasCapability reports whether the descriptor lists the given capability.
func descriptorHasCapability(desc *Descriptor, target Capability) bool {
	for _, c := range desc.Capabilities {
		if c == target {
			return true
		}
	}
	return false
}
