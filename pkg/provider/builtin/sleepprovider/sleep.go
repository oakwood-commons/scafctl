// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

// Package sleepprovider implements the built-in sleep provider for pausing
// execution for a configured duration.
package sleepprovider

import (
	"context"
	"fmt"
	"time"

	"github.com/Masterminds/semver/v3"
	"github.com/google/jsonschema-go/jsonschema"
	"github.com/oakwood-commons/scafctl/pkg/logger"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/provider/schemahelper"
)

const (
	// ProviderName is the unique identifier for this provider.
	ProviderName = "sleep"

	// Version is the provider version.
	Version = "1.0.0"
)

// Ops abstracts timer delays for deterministic testing.
type Ops interface {
	Sleep(ctx context.Context, d time.Duration) error
}

// DefaultSleepOps uses time.NewTimer with context cancellation support.
type DefaultSleepOps struct{}

// Sleep waits for d or returns ctx.Err() if the context is cancelled first.
func (DefaultSleepOps) Sleep(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()

	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Option configures SleepProvider.
type Option func(*SleepProvider)

// WithOps overrides the timer implementation (for testing).
func WithOps(ops Ops) Option {
	return func(p *SleepProvider) {
		p.sleepOps = ops
	}
}

// SleepProvider implements provider.Provider for workflow/resolver delays.
type SleepProvider struct {
	sleepOps   Ops
	descriptor *provider.Descriptor
}

// New creates a new sleep provider instance.
func New(opts ...Option) *SleepProvider {
	p := &SleepProvider{
		descriptor: buildDescriptor(),
	}
	for _, opt := range opts {
		opt(p)
	}
	return p
}

func (p *SleepProvider) ops() Ops {
	if p.sleepOps != nil {
		return p.sleepOps
	}
	return DefaultSleepOps{}
}

func buildDescriptor() *provider.Descriptor {
	commonOutputSchema := schemahelper.ObjectSchema(nil, map[string]*jsonschema.Schema{
		"duration": schemahelper.StringProp("The duration that was slept"),
		"elapsed":  schemahelper.StringProp("The actual elapsed time"),
	})

	return &provider.Descriptor{
		Name:        ProviderName,
		DisplayName: "Sleep Provider",
		Description: "Provides sleep/delay functionality for workflow control. Useful for rate limiting, waiting for external systems, or pacing workflow execution.",
		APIVersion:  "v1",
		Version:     semver.MustParse(Version),
		Category:    "Utility",
		Tags:        []string{"sleep", "delay", "wait", "workflow", "utility"},
		Capabilities: []provider.Capability{
			provider.CapabilityFrom,
			provider.CapabilityTransform,
			provider.CapabilityValidation,
			provider.CapabilityAuthentication,
			provider.CapabilityAction,
		},
		Schema: schemahelper.ObjectSchema(
			[]string{"duration"},
			map[string]*jsonschema.Schema{
				"duration": schemahelper.StringProp(
					"Duration to sleep. Accepts Go duration format (e.g., '1s', '500ms', '2m', '1h30m'). Valid time units are 'ns', 'us' (or 'µs'), 'ms', 's', 'm', 'h'.",
					schemahelper.WithExample("5s"),
					schemahelper.WithMaxLength(50),
					schemahelper.WithPattern(`^(\d+(\.\d+)?(ns|us|µs|ms|s|m|h))+$`),
				),
			},
		),
		OutputSchemas: map[provider.Capability]*jsonschema.Schema{
			provider.CapabilityFrom:      commonOutputSchema,
			provider.CapabilityTransform: commonOutputSchema,
			provider.CapabilityValidation: schemahelper.ObjectSchema(nil, map[string]*jsonschema.Schema{
				"valid":    schemahelper.BoolProp("Whether the sleep operation completed successfully (always true if no error)"),
				"errors":   schemahelper.ArrayProp("Validation errors (empty if valid)"),
				"duration": schemahelper.StringProp("The duration that was slept"),
				"elapsed":  schemahelper.StringProp("The actual elapsed time"),
			}),
			provider.CapabilityAuthentication: schemahelper.ObjectSchema(nil, map[string]*jsonschema.Schema{
				"authenticated": schemahelper.BoolProp("Whether authentication succeeded (always true for sleep)"),
				"token":         schemahelper.StringProp("The authentication token (empty for sleep provider)"),
				"duration":      schemahelper.StringProp("The duration that was slept"),
				"elapsed":       schemahelper.StringProp("The actual elapsed time"),
			}),
			provider.CapabilityAction: schemahelper.ObjectSchema(nil, map[string]*jsonschema.Schema{
				"success":  schemahelper.BoolProp("Whether the sleep operation completed successfully"),
				"duration": schemahelper.StringProp("The duration that was slept"),
				"elapsed":  schemahelper.StringProp("The actual elapsed time"),
			}),
		},
		WhatIf: func(_ context.Context, input any) (string, error) {
			inputs, ok := input.(map[string]any)
			if !ok {
				return "", nil
			}
			duration, _ := inputs["duration"].(string)
			if duration != "" {
				return fmt.Sprintf("Would sleep for %s", duration), nil
			}
			return "Would sleep for configured duration", nil
		},
		Examples: []provider.Example{
			{
				Name:        "Short delay",
				Description: "Pause workflow execution for 5 seconds",
				YAML: `name: wait-5-seconds
provider: sleep
inputs:
  duration: "5s"`,
			},
			{
				Name:        "Millisecond precision delay",
				Description: "Pause for 500 milliseconds for precise timing control",
				YAML: `name: half-second-delay
provider: sleep
inputs:
  duration: "500ms"`,
			},
			{
				Name:        "Rate limiting delay",
				Description: "Wait 2 minutes between API calls to respect rate limits",
				YAML: `name: rate-limit-pause
provider: sleep
inputs:
  duration: "2m"`,
			},
			{
				Name:        "Combined duration units",
				Description: "Use multiple time units for complex durations (1 hour 30 minutes)",
				YAML: `name: long-wait
provider: sleep
inputs:
  duration: "1h30m"`,
			},
		},
	}
}

// Descriptor returns the provider descriptor.
func (p *SleepProvider) Descriptor() *provider.Descriptor {
	return p.descriptor
}

// Execute performs the sleep operation.
func (p *SleepProvider) Execute(ctx context.Context, input any) (*provider.Output, error) {
	inputs, ok := input.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("%s: expected map[string]any, got %T", ProviderName, input)
	}

	lgr := logger.FromContext(ctx)

	if provider.DryRunFromContext(ctx) {
		return p.executeDryRun(ctx, inputs)
	}

	durationStr, ok := inputs["duration"].(string)
	if !ok || durationStr == "" {
		return nil, fmt.Errorf("%s: duration is required and must be a string", ProviderName)
	}

	duration, err := time.ParseDuration(durationStr)
	if err != nil {
		return nil, fmt.Errorf("%s: invalid duration format: %w (expected format like '1s', '500ms', '2m')", ProviderName, err)
	}

	if duration < 0 {
		return nil, fmt.Errorf("%s: duration cannot be negative: %s", ProviderName, durationStr)
	}

	lgr.V(1).Info("Starting sleep", "duration", durationStr)

	start := time.Now()
	if err := p.ops().Sleep(ctx, duration); err != nil {
		elapsed := time.Since(start)
		lgr.V(1).Info("Sleep interrupted by context cancellation", "duration", durationStr, "elapsed", elapsed)
		return nil, fmt.Errorf("%s: sleep interrupted: %w", ProviderName, err)
	}

	elapsed := time.Since(start)
	lgr.V(1).Info("Sleep completed", "duration", durationStr, "elapsed", elapsed)

	return &provider.Output{
		Data: buildOutputData(ctx, durationStr, elapsed.String(), false),
	}, nil
}

func (p *SleepProvider) executeDryRun(ctx context.Context, inputs map[string]any) (*provider.Output, error) {
	durationStr, _ := inputs["duration"].(string)

	if durationStr != "" {
		d, err := time.ParseDuration(durationStr)
		if err != nil {
			return nil, fmt.Errorf("%s: invalid duration format: %w (expected format like '1s', '500ms', '2m')", ProviderName, err)
		}
		if d < 0 {
			return nil, fmt.Errorf("%s: duration cannot be negative: %s", ProviderName, durationStr)
		}
	}

	return &provider.Output{
		Data: buildOutputData(ctx, durationStr, "0s", true),
	}, nil
}

func buildOutputData(ctx context.Context, durationStr, elapsedStr string, dryRun bool) map[string]any {
	mode, _ := provider.ExecutionModeFromContext(ctx)
	var data map[string]any
	switch mode {
	case provider.CapabilityValidation:
		data = map[string]any{
			"valid":    true,
			"errors":   []string{},
			"duration": durationStr,
			"elapsed":  elapsedStr,
		}
	case provider.CapabilityAuthentication:
		data = map[string]any{
			"authenticated": true,
			"token":         "",
			"duration":      durationStr,
			"elapsed":       elapsedStr,
		}
	case provider.CapabilityFrom, provider.CapabilityTransform:
		data = map[string]any{
			"duration": durationStr,
			"elapsed":  elapsedStr,
		}
	case provider.CapabilityAction, provider.CapabilityState, provider.CapabilityKubeconfig:
		data = map[string]any{
			"success":  true,
			"duration": durationStr,
			"elapsed":  elapsedStr,
		}
	default:
		data = map[string]any{
			"success":  true,
			"duration": durationStr,
			"elapsed":  elapsedStr,
		}
	}
	if dryRun {
		data["_dryRun"] = true
		data["_message"] = fmt.Sprintf("Would sleep for %s", durationStr)
	}
	return data
}
