// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

// Package envprovider implements the built-in env provider for reading and
// managing environment variables within the current process.
package envprovider

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/Masterminds/semver/v3"
	"github.com/google/jsonschema-go/jsonschema"
	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/logger"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/provider/schemahelper"
	"github.com/oakwood-commons/scafctl/pkg/runmode"
)

const (
	// ProviderName is the name of the environment provider.
	ProviderName = "env"
	// Version is the version of the environment provider.
	Version = "1.0.0"
)

// Ops defines the interface for environment variable operations.
type Ops interface {
	LookupEnv(key string) (string, bool)
	Setenv(key, value string) error
	Unsetenv(key string) error
	Environ() []string
}

// DefaultEnvOps provides real OS environment operations.
type DefaultEnvOps struct{}

// LookupEnv looks up an environment variable.
func (d *DefaultEnvOps) LookupEnv(key string) (string, bool) {
	return os.LookupEnv(key)
}

// Setenv sets an environment variable.
func (d *DefaultEnvOps) Setenv(key, value string) error {
	return os.Setenv(key, value)
}

// Unsetenv unsets an environment variable.
func (d *DefaultEnvOps) Unsetenv(key string) error {
	return os.Unsetenv(key)
}

// Environ returns all environment variables.
func (d *DefaultEnvOps) Environ() []string {
	return os.Environ()
}

// EnvProvider implements the provider.Provider interface for environment variable operations.
type EnvProvider struct {
	envOps     Ops
	descriptor *provider.Descriptor
}

// Option is a functional option for configuring EnvProvider.
type Option func(*EnvProvider)

// WithOps sets custom environment operations (for testing).
func WithOps(ops Ops) Option {
	return func(p *EnvProvider) {
		p.envOps = ops
	}
}

// New creates a new environment variable provider with the given options.
func New(opts ...Option) *EnvProvider {
	p := &EnvProvider{
		descriptor: buildDescriptor(),
	}
	for _, opt := range opts {
		opt(p)
	}
	return p
}

// ops returns the Ops implementation, defaulting to real OS operations.
func (p *EnvProvider) ops() Ops {
	if p.envOps != nil {
		return p.envOps
	}
	return &DefaultEnvOps{}
}

func buildDescriptor() *provider.Descriptor {
	fromTransformSchema := schemahelper.AnyProp("Full result map (operation, name, value, exists) by default; value string when raw: true")
	return &provider.Descriptor{
		Name:            ProviderName,
		DisplayName:     "Environment Variables",
		APIVersion:      "v1",
		Description:     "Provider for reading and setting environment variables",
		Version:         semver.MustParse(Version),
		Category:        "system",
		Tags:            []string{"env", "environment", "system", "variables"},
		SensitiveFields: []string{"value"},
		WriteOperations: []string{"set", "unset"},
		Capabilities: []provider.Capability{
			provider.CapabilityFrom,
		},
		Schema: schemahelper.ObjectSchema([]string{"operation"}, map[string]*jsonschema.Schema{
			"operation": schemahelper.StringProp("Operation to perform: 'get' to read a variable, 'set' to set a variable, 'list' to list variables with a prefix, 'unset' to remove a variable",
				schemahelper.WithEnum("get", "set", "list", "unset"),
				schemahelper.WithExample("get"),
				schemahelper.WithMaxLength(10)),
			"name": schemahelper.StringProp("Name of the environment variable (required for get, set, unset operations)",
				schemahelper.WithMaxLength(256),
				schemahelper.WithPattern(`^[A-Za-z_][A-Za-z0-9_]*$`),
				schemahelper.WithExample("HOME")),
			"value": schemahelper.StringProp("Value to set (required for set operation)",
				schemahelper.WithMaxLength(4096),
				schemahelper.WithExample("/home/user")),
			"default": schemahelper.StringProp("Default value to return if variable is not set (only for get operation)",
				schemahelper.WithMaxLength(4096),
				schemahelper.WithExample("default-value")),
			"prefix": schemahelper.StringProp("Filter environment variables by prefix (required for list operation)",
				schemahelper.WithMaxLength(256),
				schemahelper.WithExample("APP_")),
			"raw": schemahelper.BoolProp("Return just the value string instead of the full result map. Only applies in resolver/transform mode"),
		}),
		OutputSchemas: map[provider.Capability]*jsonschema.Schema{
			provider.CapabilityFrom: fromTransformSchema,
		},
		WhatIf: func(_ context.Context, input any) (string, error) {
			inputs, ok := input.(map[string]any)
			if !ok {
				return "", nil
			}
			return describeWhatIf(inputs), nil
		},
		Examples: []provider.Example{
			{
				Name:        "Get environment variable",
				Description: "Read an environment variable with a default value fallback",
				YAML: `name: get-home
provider: env
inputs:
  operation: get
  name: HOME
  default: "/home/default"`,
			},
			{
				Name:        "Set environment variable",
				Description: "Set an environment variable for the current process",
				YAML: `name: set-api-key
provider: env
inputs:
  operation: set
  name: API_KEY
  value: "secret-key-value"`,
			},
			{
				Name:        "List environment variables",
				Description: "List all environment variables with a specific prefix",
				YAML: `name: list-app-vars
provider: env
inputs:
  operation: list
  prefix: "APP_"`,
			},
			{
				Name:        "Unset environment variable",
				Description: "Remove an environment variable from the current process",
				YAML: `name: unset-temp-var
provider: env
inputs:
  operation: unset
  name: TEMP_VAR`,
			},
		},
	}
}

func describeWhatIf(inputs map[string]any) string {
	operation, _ := inputs["operation"].(string)
	name, _ := inputs["name"].(string)

	switch operation {
	case "get":
		dflt, _ := inputs["default"].(string)
		if dflt != "" {
			return fmt.Sprintf("Read environment variable %q (default: %q)", name, dflt)
		}
		return fmt.Sprintf("Read environment variable %q", name)
	case "set":
		return fmt.Sprintf("Set environment variable %q (current process only)", name)
	case "list":
		prefix, _ := inputs["prefix"].(string)
		return fmt.Sprintf("List environment variables with prefix %q", prefix)
	case "unset":
		return fmt.Sprintf("Remove environment variable %q (current process only)", name)
	default:
		return fmt.Sprintf("Unknown env operation: %s", operation)
	}
}

// Descriptor returns the provider descriptor.
func (p *EnvProvider) Descriptor() *provider.Descriptor {
	return p.descriptor
}

// Execute performs the environment variable operation.
func (p *EnvProvider) Execute(ctx context.Context, input any) (*provider.Output, error) {
	inputs, ok := input.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("%s: expected map[string]any, got %T", ProviderName, input)
	}

	lgr := logger.FromContext(ctx)

	operation, ok := inputs["operation"].(string)
	if !ok {
		return nil, fmt.Errorf("%s: operation is required and must be a string", ProviderName)
	}

	lgr.V(1).Info("executing provider", "provider", ProviderName, "operation", operation)

	if runmode.FromContext(ctx) == runmode.API {
		return p.executeAPISandboxed(ctx, operation, inputs)
	}

	if provider.DryRunFromContext(ctx) {
		return p.executeDryRun(operation, inputs), nil
	}

	var result *provider.Output
	var err error

	switch operation {
	case "get":
		result, err = p.executeGet(ctx, inputs)
	case "set":
		result, err = p.executeSet(inputs)
	case "list":
		result, err = p.executeList(inputs)
	case "unset":
		result, err = p.executeUnset(inputs)
	default:
		return nil, fmt.Errorf("%s: unsupported operation: %s", ProviderName, operation)
	}

	if err != nil {
		return nil, fmt.Errorf("%s: %w", ProviderName, err)
	}

	lgr.V(1).Info("provider execution completed", "provider", ProviderName, "operation", operation)
	return result, nil
}

// executeAPISandboxed enforces host environment variable isolation when executed
// in multi-tenant API server mode even if invoked without the plugin wrapper.
func (p *EnvProvider) executeAPISandboxed(ctx context.Context, operation string, inputs map[string]any) (*provider.Output, error) {
	cfg := config.FromContext(ctx)
	dryRun := provider.DryRunFromContext(ctx)

	switch operation {
	case "get":
		name, _ := inputs["name"].(string)
		if name == "" {
			return nil, errors.New("env: name is required for get operation")
		}
		if cfg == nil || !cfg.APIServer.Sandbox.IsEnvAllowed(name) {
			return nil, fmt.Errorf("env: environment variable %q is not permitted in API server mode (configure apiServer.sandbox.allowedEnvPrefixes)", name)
		}
		if dryRun {
			return p.executeDryRun(operation, inputs), nil
		}
		return p.executeGet(ctx, inputs)

	case "list":
		if cfg == nil || len(cfg.APIServer.Sandbox.AllowedEnvPrefixes) == 0 {
			return nil, errors.New("env: listing environment variables is not permitted in API server mode (configure apiServer.sandbox.allowedEnvPrefixes)")
		}
		prefix, _ := inputs["prefix"].(string)
		if prefix == "" {
			return nil, errors.New("env: prefix is required for list operation")
		}
		overlaps := false
		for _, allowed := range cfg.APIServer.Sandbox.AllowedEnvPrefixes {
			if allowed != "" && (strings.HasPrefix(prefix, allowed) || strings.HasPrefix(allowed, prefix)) {
				overlaps = true
				break
			}
		}
		if !overlaps {
			return nil, fmt.Errorf("env: prefix %q is not permitted in API server mode (configure apiServer.sandbox.allowedEnvPrefixes)", prefix)
		}
		if dryRun {
			return p.executeDryRun(operation, inputs), nil
		}
		envVars := make(map[string]string)
		for _, entry := range p.ops().Environ() {
			k, v, hasEq := strings.Cut(entry, "=")
			if !hasEq {
				continue
			}
			if strings.HasPrefix(k, prefix) && cfg.APIServer.Sandbox.IsEnvAllowed(k) {
				envVars[k] = v
			}
		}
		return &provider.Output{
			Data: map[string]any{
				"operation": "list",
				"variables": envVars,
				"count":     len(envVars),
				"success":   true,
			},
		}, nil

	case "set", "unset":
		return nil, fmt.Errorf("env: operation %q is not permitted in API server mode", operation)

	default:
		return nil, fmt.Errorf("env: unsupported operation %q", operation)
	}
}

func (p *EnvProvider) executeGet(ctx context.Context, inputs map[string]any) (*provider.Output, error) {
	name, ok := inputs["name"].(string)
	if !ok || name == "" {
		return nil, fmt.Errorf("name is required for get operation")
	}

	value, exists := p.ops().LookupEnv(name)
	if !exists {
		if defaultValue, hasDefault := inputs["default"].(string); hasDefault {
			value = defaultValue
		}
	}

	raw, _ := inputs["raw"].(bool)
	if raw {
		if mode, modeOK := provider.ExecutionModeFromContext(ctx); modeOK &&
			(mode == provider.CapabilityFrom || mode == provider.CapabilityTransform) {
			return &provider.Output{Data: value}, nil
		}
	}

	return &provider.Output{
		Data: map[string]any{
			"operation": "get",
			"name":      name,
			"value":     value,
			"exists":    exists,
		},
	}, nil
}

func (p *EnvProvider) executeSet(inputs map[string]any) (*provider.Output, error) {
	name, ok := inputs["name"].(string)
	if !ok || name == "" {
		return nil, fmt.Errorf("name is required for set operation")
	}

	value, ok := inputs["value"].(string)
	if !ok {
		return nil, fmt.Errorf("value is required for set operation")
	}

	if err := p.ops().Setenv(name, value); err != nil {
		return nil, fmt.Errorf("failed to set environment variable: %w", err)
	}

	return &provider.Output{
		Data: map[string]any{
			"operation": "set",
			"name":      name,
			"value":     value,
		},
		Metadata: map[string]any{
			"warning": "Environment variable changes only affect the current process",
		},
	}, nil
}

func (p *EnvProvider) executeList(inputs map[string]any) (*provider.Output, error) {
	prefix, _ := inputs["prefix"].(string)
	if prefix == "" {
		return nil, fmt.Errorf("prefix is required for list operation: listing all environment variables without a scope would expose process secrets")
	}

	envVars := make(map[string]string)

	for _, entry := range p.ops().Environ() {
		key, value, hasEq := strings.Cut(entry, "=")
		if !hasEq {
			continue
		}
		if strings.HasPrefix(key, prefix) {
			envVars[key] = value
		}
	}

	return &provider.Output{
		Data: map[string]any{
			"operation": "list",
			"variables": envVars,
			"count":     len(envVars),
		},
	}, nil
}

func (p *EnvProvider) executeUnset(inputs map[string]any) (*provider.Output, error) {
	name, ok := inputs["name"].(string)
	if !ok || name == "" {
		return nil, fmt.Errorf("name is required for unset operation")
	}

	if err := p.ops().Unsetenv(name); err != nil {
		return nil, fmt.Errorf("failed to unset environment variable: %w", err)
	}

	return &provider.Output{
		Data: map[string]any{
			"operation": "unset",
			"name":      name,
		},
		Metadata: map[string]any{
			"warning": "Environment variable changes only affect the current process",
		},
	}, nil
}

func (p *EnvProvider) executeDryRun(operation string, inputs map[string]any) *provider.Output {
	result := map[string]any{
		"operation": operation,
	}

	switch operation {
	case "get":
		if name, ok := inputs["name"].(string); ok {
			result["name"] = name
			result["value"] = "[DRY-RUN] Value not retrieved"
			result["exists"] = false
		}
	case "set":
		if name, ok := inputs["name"].(string); ok {
			result["name"] = name
		}
		if _, ok := inputs["value"].(string); ok {
			result["value"] = "[DRY-RUN] Value not set"
		}
	case "list":
		result["variables"] = map[string]string{}
		result["count"] = 0
	case "unset":
		if name, ok := inputs["name"].(string); ok {
			result["name"] = name
		}
	}

	return &provider.Output{
		Data: result,
		Metadata: map[string]any{
			"dryRun": true,
		},
	}
}
