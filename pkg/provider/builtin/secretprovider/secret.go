// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

// Package secretprovider implements the built-in secret provider for reading
// and listing encrypted secrets in-process via pkg/secrets.
package secretprovider

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"sort"

	"github.com/Masterminds/semver/v3"
	"github.com/google/jsonschema-go/jsonschema"
	"github.com/oakwood-commons/scafctl/pkg/credentials"
	"github.com/oakwood-commons/scafctl/pkg/logger"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/provider/schemahelper"
	"github.com/oakwood-commons/scafctl/pkg/redact"
	"github.com/oakwood-commons/scafctl/pkg/secrets"
	"github.com/oakwood-commons/scafctl/pkg/spec"
)

const (
	// ProviderName is the unique identifier for this provider.
	ProviderName = "secret"
	// Version is the semantic version of this provider.
	Version = "1.0.0"

	// OpGet is the operation type for retrieving a single secret.
	OpGet = "get"
	// OpList is the operation type for listing all secret names.
	OpList = "list"

	// FieldOperation is the input field name for the operation type.
	FieldOperation = "operation"
	// FieldName is the input field name for the secret name.
	FieldName = "name"
	// FieldPattern is the input field name for the regex pattern.
	FieldPattern = "pattern"
	// FieldRequired is the input field name for the required flag.
	FieldRequired = "required"
	// FieldFallback is the input field name for the fallback value.
	FieldFallback = "fallback"

	maxNameLen    = 253
	maxPatternLen = 512
)

// Ops abstracts secret store operations for testing.
type Ops interface {
	GetSecret(ctx context.Context, name string) (value string, found bool, err error)
	ListSecrets(ctx context.Context) ([]string, error)
}

// storeOps adapts an in-process secrets.Store with full validation,
// reserved-namespace enforcement, placeholder mode, and redaction tracking.
type storeOps struct {
	override secrets.Store
}

func (o *storeOps) resolveStore(ctx context.Context) secrets.Store {
	if o.override != nil {
		return o.override
	}
	return secrets.FromContext(ctx)
}

func (o *storeOps) GetSecret(ctx context.Context, name string) (string, bool, error) {
	if err := secrets.ValidateName(name); err != nil {
		return "", false, err
	}
	if credentials.IsDeniedInternalSecret(ctx, name) {
		return "", false, fmt.Errorf("access denied: secret %q is in a reserved internal namespace", name)
	}
	if spec.IsPlaceholderCredentialResolver(ctx) {
		return fmt.Sprintf("<redacted:scrt:%s>", name), true, nil
	}
	store := o.resolveStore(ctx)
	if store == nil {
		return "", false, fmt.Errorf("secret store not available")
	}

	valBytes, err := store.Get(ctx, name)
	if err != nil {
		if errors.Is(err, secrets.ErrNotFound) {
			return "", false, nil
		}
		return "", false, err
	}

	secretVal := string(valBytes)
	if tr := redact.FromContext(ctx); tr != nil && secretVal != "" {
		tr.Track(secretVal)
	}
	return secretVal, true, nil
}

func (o *storeOps) ListSecrets(ctx context.Context) ([]string, error) {
	if spec.IsPlaceholderCredentialResolver(ctx) {
		return []string{}, nil
	}
	store := o.resolveStore(ctx)
	if store == nil {
		return nil, fmt.Errorf("secret store not available")
	}

	names, err := store.List(ctx)
	if err != nil {
		return nil, err
	}

	filtered := make([]string, 0, len(names))
	for _, n := range names {
		if credentials.IsDeniedInternalSecret(ctx, n) {
			continue
		}
		filtered = append(filtered, n)
	}
	sort.Strings(filtered)
	return filtered, nil
}

// Option configures SecretProvider.
type Option func(*SecretProvider)

// WithOps sets custom secret operations (for unit testing).
func WithOps(ops Ops) Option {
	return func(p *SecretProvider) {
		p.secretOps = ops
	}
}

// WithStore sets an explicit secrets.Store (for testing without context injection).
func WithStore(store secrets.Store) Option {
	return func(p *SecretProvider) {
		p.secretOps = &storeOps{override: store}
	}
}

// SecretProvider implements provider.Provider for in-process secret retrieval.
type SecretProvider struct {
	secretOps  Ops
	descriptor *provider.Descriptor
}

// New creates a new built-in secret provider.
func New(opts ...Option) *SecretProvider {
	p := &SecretProvider{
		descriptor: &provider.Descriptor{
			Name:        ProviderName,
			DisplayName: "Secret",
			APIVersion:  "v1",
			Description: "Retrieves encrypted secrets from the scafctl secrets store",
			Version:     semver.MustParse(Version),
			Category:    "security",
			Capabilities: []provider.Capability{
				provider.CapabilityFrom,
			},
			Schema:        buildSchema(),
			OutputSchemas: buildOutputSchemas(),
			Examples:      buildExamples(),
			Tags:          []string{"secret", "security", "credential"},
			WhatIf: func(_ context.Context, input any) (string, error) {
				inputs, ok := input.(map[string]any)
				if !ok {
					return "", nil
				}
				return describeWhatIf(inputs), nil
			},
		},
	}
	for _, opt := range opts {
		opt(p)
	}
	return p
}

// UsesDynamicHostCredentials signals executors to wrap output streams up front
// because retrieved secrets are registered in the redaction tracker during Execute.
func (p *SecretProvider) UsesDynamicHostCredentials() bool {
	return true
}

func (p *SecretProvider) ops() Ops {
	if p.secretOps != nil {
		return p.secretOps
	}
	return &storeOps{}
}

// Descriptor returns the provider descriptor.
func (p *SecretProvider) Descriptor() *provider.Descriptor {
	return p.descriptor
}

func describeWhatIf(inputs map[string]any) string {
	operation, _ := inputs[FieldOperation].(string)
	name, _ := inputs[FieldName].(string)
	pattern, _ := inputs[FieldPattern].(string)

	switch operation {
	case OpGet:
		if name != "" {
			return fmt.Sprintf("Would retrieve secret %q", name)
		}
		if pattern != "" {
			return fmt.Sprintf("Would retrieve first secret matching pattern %q", pattern)
		}
		return "Would retrieve a secret (name or pattern required)"
	case OpList:
		return "Would list available secrets"
	default:
		return fmt.Sprintf("Would perform secret operation %q", operation)
	}
}

// Execute performs the secret operation in-process.
func (p *SecretProvider) Execute(ctx context.Context, input any) (*provider.Output, error) {
	inputs, ok := input.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("%s: expected map[string]any, got %T", ProviderName, input)
	}

	if provider.DryRunFromContext(ctx) {
		return executeDryRun(inputs), nil
	}

	operation, ok := inputs[FieldOperation].(string)
	if !ok || operation == "" {
		return nil, fmt.Errorf("operation field is required and must be a string")
	}

	lgr := logger.FromContext(ctx)
	lgr.V(1).Info("executing provider", "provider", ProviderName, "operation", operation)

	ops := p.ops()
	switch operation {
	case OpGet:
		return executeGet(ctx, ops, inputs)
	case OpList:
		return executeList(ctx, ops)
	default:
		return nil, fmt.Errorf("unsupported operation: %s (must be %q or %q)", operation, OpGet, OpList)
	}
}

func executeGet(ctx context.Context, ops Ops, inputs map[string]any) (*provider.Output, error) {
	name, hasName := inputs[FieldName].(string)
	pattern, hasPattern := inputs[FieldPattern].(string)

	if (!hasName || name == "") && (!hasPattern || pattern == "") {
		return nil, fmt.Errorf("either %q or %q field is required for get operation", FieldName, FieldPattern)
	}

	required := true
	if reqVal, ok := inputs[FieldRequired].(bool); ok {
		required = reqVal
	}

	fallback, _ := inputs[FieldFallback].(string)

	var secretName string
	if hasName && name != "" {
		secretName = name
	} else {
		matched, err := findMatchingSecret(ctx, ops, pattern)
		if err != nil {
			return nil, fmt.Errorf("failed to find secret matching pattern %q: %w", pattern, err)
		}
		if matched == "" {
			if required {
				return nil, fmt.Errorf("no secret found matching pattern %q", pattern)
			}
			return &provider.Output{Data: fallback}, nil
		}
		secretName = matched
	}

	value, found, err := ops.GetSecret(ctx, secretName)
	if err != nil {
		return nil, fmt.Errorf("failed to get secret %q: %w", secretName, err)
	}

	if !found {
		if required {
			return nil, fmt.Errorf("secret %q not found", secretName)
		}
		return &provider.Output{Data: fallback}, nil
	}

	if value != "" && !spec.IsPlaceholderCredentialResolver(ctx) {
		if tr := redact.FromContext(ctx); tr != nil {
			tr.Track(value)
		}
		provider.MarkOutputSensitive(ctx, value)
	}

	return &provider.Output{Data: value}, nil
}

func executeList(ctx context.Context, ops Ops) (*provider.Output, error) {
	names, err := ops.ListSecrets(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to list secrets: %w", err)
	}
	return &provider.Output{Data: names}, nil
}

func findMatchingSecret(ctx context.Context, ops Ops, pattern string) (string, error) {
	if len(pattern) > maxPatternLen {
		return "", fmt.Errorf("pattern too long: max %d characters", maxPatternLen)
	}
	re, err := regexp.Compile(pattern)
	if err != nil {
		return "", fmt.Errorf("invalid regex pattern: %w", err)
	}

	names, err := ops.ListSecrets(ctx)
	if err != nil {
		return "", fmt.Errorf("failed to list secrets: %w", err)
	}
	sort.Strings(names)

	for _, name := range names {
		if re.MatchString(name) {
			return name, nil
		}
	}

	return "", nil
}

func executeDryRun(inputs map[string]any) *provider.Output {
	operation, _ := inputs[FieldOperation].(string)
	return &provider.Output{
		Data: map[string]any{
			"_dry_run": true,
			"message":  fmt.Sprintf("dry-run: secret %s operation would be executed", operation),
		},
	}
}

func buildSchema() *jsonschema.Schema {
	return schemahelper.ObjectSchema([]string{FieldOperation}, map[string]*jsonschema.Schema{
		FieldOperation: schemahelper.StringProp(
			"Operation to perform: 'get' (retrieve single secret) or 'list' (list all secrets)",
			schemahelper.WithEnum(OpGet, OpList),
			schemahelper.WithExample(OpGet),
		),
		FieldName: schemahelper.StringProp(
			"Secret name (for 'get' operation). Required if pattern not specified.",
			schemahelper.WithExample("api-token"),
			schemahelper.WithPattern("^[a-zA-Z0-9._-]+$"),
			schemahelper.WithMaxLength(maxNameLen),
		),
		FieldPattern: schemahelper.StringProp(
			"Regular expression pattern to match secret names (for 'get' operation). Returns first match.",
			schemahelper.WithExample("^prod-.+$"),
			schemahelper.WithMaxLength(maxPatternLen),
		),
		FieldRequired: schemahelper.BoolProp(
			"If true, error when secret not found. If false, return fallback or empty string.",
			schemahelper.WithExample(true),
		),
		FieldFallback: schemahelper.StringProp(
			"Value to return when secret not found and required=false",
			schemahelper.WithExample("default-value"),
		),
	})
}

func buildOutputSchemas() map[provider.Capability]*jsonschema.Schema {
	return map[provider.Capability]*jsonschema.Schema{
		provider.CapabilityFrom: {
			Description: "For 'get' operation: the secret value as a string. For 'list' operation: array of secret names.",
			OneOf: []*jsonschema.Schema{
				schemahelper.StringProp(
					"For 'get' operation: the secret value as a string.",
					schemahelper.WithExample("my-secret-value"),
				),
				schemahelper.ArrayProp(
					"For 'list' operation: array of secret names.",
					schemahelper.WithItems(schemahelper.StringProp("Secret name")),
				),
			},
		},
	}
}

func buildExamples() []provider.Example {
	return []provider.Example{
		{
			Name:        "Get secret by name",
			Description: "Retrieve a specific secret",
			YAML: `name: get-api-token
provider: secret
inputs:
  operation: get
  name: api-token
  required: true`,
		},
		{
			Name:        "Get secret with fallback",
			Description: "Retrieve secret or use default value",
			YAML: `name: get-optional-token
provider: secret
inputs:
  operation: get
  name: optional-token
  required: false
  fallback: default-token`,
		},
		{
			Name:        "Get secret by pattern",
			Description: "Find and retrieve first secret matching regex pattern",
			YAML: `name: get-prod-secret
provider: secret
inputs:
  operation: get
  pattern: ^prod-.+$
  required: true`,
		},
		{
			Name:        "List all secrets",
			Description: "Get names of all stored secrets",
			YAML: `name: list-all-secrets
provider: secret
inputs:
  operation: list`,
		},
	}
}
