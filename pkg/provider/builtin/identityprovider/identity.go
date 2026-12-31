// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

// Package identityprovider implements the built-in identity provider for
// inspecting authentication identity information (claims, status, group
// memberships, and registered auth handlers) without exposing raw tokens.
package identityprovider

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/Masterminds/semver/v3"
	"github.com/google/jsonschema-go/jsonschema"
	"github.com/oakwood-commons/scafctl/pkg/auth"
	"github.com/oakwood-commons/scafctl/pkg/logger"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/provider/schemahelper"
	"github.com/oakwood-commons/scafctl/pkg/redact"
	"github.com/oakwood-commons/scafctl/pkg/spec"
)

const (
	// ProviderName is the unique identifier for this provider.
	ProviderName = "identity"
	// Version is the semantic version of this provider.
	Version = "1.0.0"

	// OpStatus retrieves authentication status details.
	OpStatus = "status"
	// OpClaims retrieves normalized identity claims.
	OpClaims = "claims"
	// OpGroups retrieves group memberships for an identity.
	OpGroups = "groups"
	// OpList lists registered auth handlers.
	OpList = "list"

	maxHandlerLen = 128
	maxScopeLen   = 1024
	maxOpLen      = 10
)

// registryOps adapts an in-process auth.Registry with profile resolution,
// placeholder credential handling, and redaction tracking.
type registryOps struct {
	override *auth.Registry
}

func (o *registryOps) resolveRegistry(ctx context.Context) *auth.Registry {
	if o.override != nil {
		return o.override
	}
	return auth.RegistryFromContext(ctx)
}

func resolveHandlerContext(ctx context.Context, reg *auth.Registry, rawHandler string) (context.Context, string, auth.Handler, error) {
	if auth.RegistryFromContext(ctx) == nil {
		ctx = auth.WithRegistry(ctx, reg)
	}

	baseHandler, explicitProfile := auth.ParseProfileKey(rawHandler)
	if idx := strings.Index(rawHandler, auth.ProfileSeparator); idx >= 0 {
		if baseHandler == "" {
			return ctx, "", nil, fmt.Errorf("%s: auth handler name must not be empty in %q", ProviderName, rawHandler)
		}
		rawProfile := rawHandler[idx+1:]
		if rawProfile == "" {
			return ctx, "", nil, fmt.Errorf("%s: invalid profile in handler %q: profile name must not be empty", ProviderName, rawHandler)
		}
		if explicitProfile != "" {
			if err := auth.ValidateProfileName(explicitProfile); err != nil {
				return ctx, "", nil, fmt.Errorf("%s: invalid profile in handler %q: %w", ProviderName, rawHandler, err)
			}
		}
		ctx = auth.WithProfileResolved(auth.WithProfile(ctx, explicitProfile))
	}

	if baseHandler == "" {
		handlers := reg.ListContext(ctx)
		if len(handlers) == 0 {
			return ctx, "", nil, fmt.Errorf("no auth handlers registered")
		}
		baseHandler = handlers[0]
	}

	if !auth.IsProfileResolved(ctx) {
		ctx = auth.WithProfileResolved(auth.WithProfile(ctx, auth.ResolveActiveProfile(ctx, baseHandler)))
	}

	h, err := reg.GetContext(ctx, baseHandler)
	if err != nil {
		return ctx, "", nil, fmt.Errorf("auth handler %q: %w", baseHandler, err)
	}
	return ctx, baseHandler, h, nil
}

func (o *registryOps) GetIdentity(ctx context.Context, handlerName, _ string) (*Claims, error) {
	if spec.IsPlaceholderCredentialResolver(ctx) {
		return nil, nil
	}
	reg := o.resolveRegistry(ctx)
	if reg == nil {
		return nil, fmt.Errorf("%s: auth registry not available; auth operations require an authentication registry", ProviderName)
	}

	resolvedCtx, baseHandler, h, err := resolveHandlerContext(ctx, reg, handlerName)
	if err != nil {
		return nil, err
	}

	st, serr := h.Status(resolvedCtx)
	if serr != nil {
		return nil, fmt.Errorf("get auth status from %q: %w", baseHandler, serr)
	}
	if st == nil || !st.Authenticated {
		return nil, fmt.Errorf("auth handler %q is not authenticated", baseHandler)
	}
	if st.Claims == nil || st.Claims.IsEmpty() {
		return nil, fmt.Errorf(
			"no identity claims available for auth handler %q without a scope; "+
				"supply a scope (e.g. inputs.scope: api://<app-id>/.default) so a "+
				"scoped token can be minted to derive identity claims", baseHandler,
		)
	}
	return st.Claims, nil
}

func (o *registryOps) ListHandlers(ctx context.Context) ([]string, string, error) {
	if spec.IsPlaceholderCredentialResolver(ctx) {
		return []string{}, "", nil
	}
	reg := o.resolveRegistry(ctx)
	if reg == nil {
		return []string{}, "", nil
	}
	handlers := reg.ListContext(ctx)
	if handlers == nil {
		handlers = []string{}
	}
	var defaultHandler string
	if len(handlers) > 0 {
		defaultHandler = handlers[0]
	}
	return handlers, defaultHandler, nil
}

func (o *registryOps) GetToken(ctx context.Context, handlerName, scope string, minValidFor time.Duration, forceRefresh bool) (*TokenInfo, error) {
	if spec.IsPlaceholderCredentialResolver(ctx) {
		label := handlerName
		if label == "" {
			label = "default"
		}
		return &TokenInfo{
			AccessToken: fmt.Sprintf("<redacted:tkn:%s>", label),
			TokenType:   "Bearer",
			ExpiresAt:   time.Now().Add(time.Hour),
			Scope:       scope,
		}, nil
	}
	reg := o.resolveRegistry(ctx)
	if reg == nil {
		return nil, fmt.Errorf("%s: auth registry not available; auth operations require an authentication registry", ProviderName)
	}

	resolvedCtx, baseHandler, h, err := resolveHandlerContext(ctx, reg, handlerName)
	if err != nil {
		return nil, err
	}

	if minValidFor < 0 {
		minValidFor = 0
	}

	token, err := h.GetToken(resolvedCtx, auth.TokenOptions{
		Scope:        scope,
		MinValidFor:  minValidFor,
		ForceRefresh: forceRefresh,
	})
	if err != nil {
		return nil, fmt.Errorf("get token from %q: %w", baseHandler, err)
	}
	if token == nil || token.AccessToken == "" {
		return nil, fmt.Errorf("get token from %q: handler returned empty token", baseHandler)
	}

	if tr := redact.FromContext(resolvedCtx); tr != nil {
		tr.Track(token.AccessToken)
	}

	return &TokenInfo{
		AccessToken: token.AccessToken,
		TokenType:   token.TokenType,
		ExpiresAt:   token.ExpiresAt,
		Scope:       token.Scope,
	}, nil
}

func (o *registryOps) GetGroups(ctx context.Context, handlerName string) ([]string, error) {
	if spec.IsPlaceholderCredentialResolver(ctx) {
		return []string{}, nil
	}
	reg := o.resolveRegistry(ctx)
	if reg == nil {
		return nil, fmt.Errorf("%s: auth registry not available; auth operations require an authentication registry", ProviderName)
	}

	resolvedCtx, baseHandler, h, err := resolveHandlerContext(ctx, reg, handlerName)
	if err != nil {
		return nil, err
	}

	// Group membership is served via the optional GroupsProvider interface
	// rather than the token claim set because providers like Entra cap in-token groups.
	gp, ok := h.(auth.GroupsProvider)
	if !ok {
		return nil, auth.NewGroupsNotSupportedError(baseHandler)
	}
	groups, err := gp.GetGroups(resolvedCtx)
	if err != nil {
		if auth.IsGroupsNotSupported(err) {
			return nil, err
		}
		return nil, fmt.Errorf("get groups from %q: %w", baseHandler, err)
	}
	if groups == nil {
		groups = []string{}
	}
	return groups, nil
}

// Option configures IdentityProvider.
type Option func(*IdentityProvider)

// WithOps sets custom identity operations (for unit testing).
func WithOps(ops Ops) Option {
	return func(p *IdentityProvider) {
		p.identityOps = ops
	}
}

// WithRegistry sets an explicit auth.Registry (for testing without context injection).
func WithRegistry(reg *auth.Registry) Option {
	return func(p *IdentityProvider) {
		p.identityOps = &registryOps{override: reg}
	}
}

// IdentityProvider implements provider.Provider for inspecting auth identities.
type IdentityProvider struct {
	identityOps Ops
	descriptor  *provider.Descriptor
}

// New creates a new built-in identity provider.
func New(opts ...Option) *IdentityProvider {
	p := &IdentityProvider{
		descriptor: &provider.Descriptor{
			Name:        ProviderName,
			DisplayName: "Identity",
			APIVersion:  "v1",
			Description: "Provides authentication identity information (claims, status, identity type) from auth handlers without exposing tokens or secrets",
			Version:     semver.MustParse(Version),
			Category:    "security",
			Capabilities: []provider.Capability{
				provider.CapabilityFrom,
			},
			Tags:          []string{"auth", "identity", "claims", "security"},
			Schema:        buildSchema(),
			OutputSchemas: buildOutputSchemas(),
			Examples:      buildExamples(),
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
// because minted scoped tokens are registered in the redaction tracker during Execute.
func (p *IdentityProvider) UsesDynamicHostCredentials() bool {
	return true
}

func (p *IdentityProvider) ops() Ops {
	if p.identityOps != nil {
		return p.identityOps
	}
	return &registryOps{}
}

// Descriptor returns the provider descriptor.
func (p *IdentityProvider) Descriptor() *provider.Descriptor {
	return p.descriptor
}

func buildSchema() *jsonschema.Schema {
	return schemahelper.ObjectSchema([]string{"operation"}, map[string]*jsonschema.Schema{
		"operation": schemahelper.StringProp(
			"Operation to perform: 'status' to get auth status, 'claims' to get identity claims, 'groups' to get group memberships (Entra only), 'list' to list available handlers",
			schemahelper.WithEnum(OpStatus, OpClaims, OpGroups, OpList),
			schemahelper.WithExample("claims"),
			schemahelper.WithMaxLength(maxOpLen),
		),
		"handler": schemahelper.StringProp(
			"Name of the auth handler to query (e.g., 'entra' or 'entra@work'). If not specified, uses the first registered handler.",
			schemahelper.WithMaxLength(maxHandlerLen),
			schemahelper.WithPattern(`^[a-z][a-z0-9-]*(@[a-zA-Z0-9][a-zA-Z0-9_-]*)?$`),
			schemahelper.WithExample("entra"),
		),
		"scope": schemahelper.StringProp(
			"OAuth scope for scoped token operations. When set, 'claims' and 'status' operations mint a token with this scope and return its details instead of stored metadata. Required for device-code (and other token-only) sessions where no ID token is cached: without a scope, live 'claims'/'status' return an error (dry-run and placeholder modes return the unauthenticated fallback with a warning). Not supported for 'groups' or 'list' operations.",
			schemahelper.WithMaxLength(maxScopeLen),
			schemahelper.WithExample("api://my-app/.default"),
		),
	})
}

func buildOutputSchemas() map[provider.Capability]*jsonschema.Schema {
	return map[provider.Capability]*jsonschema.Schema{
		provider.CapabilityFrom: schemahelper.ObjectSchema(nil, map[string]*jsonschema.Schema{
			"operation":     schemahelper.StringProp("Operation that was performed", schemahelper.WithExample("claims")),
			"handler":       schemahelper.StringProp("Name of the auth handler queried", schemahelper.WithExample("entra")),
			"authenticated": schemahelper.BoolProp("Whether the user is authenticated", schemahelper.WithExample(true)),
			"identityType":  schemahelper.StringProp("Type of identity: 'user' or 'service-principal'", schemahelper.WithExample("user")),
			"claims":        schemahelper.AnyProp("Identity claims (name, email, subject, etc.)"),
			"groups":        schemahelper.ArrayProp("List of group names the user belongs to (groups operation only)"),
			"count":         schemahelper.AnyProp("Number of items returned"),
			"tenantId":      schemahelper.StringProp("Tenant ID for the authenticated identity"),
			"expiresAt":     schemahelper.StringProp("Token expiration time in RFC3339 format"),
			"expiresIn":     schemahelper.StringProp("Human-readable duration until token expires"),
			"handlers":      schemahelper.ArrayProp("List of available auth handler names (for 'list' operation)"),
			"scopedToken":   schemahelper.BoolProp("Whether the response was derived from a scoped access token"),
			"tokenScope":    schemahelper.StringProp("The OAuth scope the token was minted for"),
			"tokenType":     schemahelper.StringProp("Token type, typically Bearer"),
		}),
	}
}

func buildExamples() []provider.Example {
	return []provider.Example{
		{
			Name:        "Get identity claims",
			Description: "Retrieve claims (name, email, etc.) from the authenticated user",
			YAML: `name: get-claims
provider: identity
inputs:
  operation: claims`,
		},
		{
			Name:        "Check authentication status",
			Description: "Check if user is authenticated and get status details",
			YAML: `name: check-auth
provider: identity
inputs:
  operation: status
  handler: entra`,
		},
		{
			Name:        "Get group memberships",
			Description: "Retrieve group names the authenticated user belongs to",
			YAML: `name: user-groups
provider: identity
inputs:
  operation: groups
  handler: entra`,
		},
		{
			Name:        "List available handlers",
			Description: "List all registered auth handlers",
			YAML: `name: list-handlers
provider: identity
inputs:
  operation: list`,
		},
		{
			Name:        "Get claims from a scoped token",
			Description: "Mint a token for a specific OAuth scope and return the claims parsed from the access token JWT",
			YAML: `name: scoped-claims
provider: identity
inputs:
  operation: claims
  scope: api://my-app/.default`,
		},
	}
}

func describeWhatIf(inputs map[string]any) string {
	operation, _ := inputs["operation"].(string)
	handlerName, _ := inputs["handler"].(string)
	scope, _ := inputs["scope"].(string)

	switch operation {
	case OpStatus:
		if scope != "" {
			return fmt.Sprintf("Would mint a scoped token (scope=%q) via handler %q and return token status", scope, handlerName)
		}
		return fmt.Sprintf("Would check authentication status for handler %q", handlerName)
	case OpClaims:
		if scope != "" {
			return fmt.Sprintf("Would mint a scoped token (scope=%q) via handler %q and parse JWT claims", scope, handlerName)
		}
		return fmt.Sprintf("Would retrieve identity claims from handler %q", handlerName)
	case OpGroups:
		return fmt.Sprintf("Would retrieve group memberships from handler %q", handlerName)
	case OpList:
		return "Would list all available auth handlers"
	default:
		return fmt.Sprintf("Unknown operation %q", operation)
	}
}

// Execute runs the identity provider logic.
func (p *IdentityProvider) Execute(ctx context.Context, input any) (*provider.Output, error) {
	inputs, ok := input.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("%s: expected map[string]any, got %T", ProviderName, input)
	}

	operation, ok := inputs["operation"].(string)
	if !ok || operation == "" {
		return nil, fmt.Errorf("%s: operation is required and must be a string", ProviderName)
	}

	handlerName, _ := inputs["handler"].(string)
	scope, _ := inputs["scope"].(string)

	if scope != "" && (operation == OpGroups || operation == OpList) {
		return nil, fmt.Errorf("%s: scope is not supported for the %q operation; it can only be used with 'claims' or 'status'", ProviderName, operation)
	}

	if provider.DryRunFromContext(ctx) {
		return executeDryRun(operation, handlerName, scope)
	}

	lgr := logger.FromContext(ctx)
	lgr.V(1).Info("executing provider", "provider", ProviderName, "operation", operation)

	return p.execute(ctx, p.ops(), operation, handlerName, scope)
}

func (p *IdentityProvider) execute(ctx context.Context, ops Ops, operation, handlerName, scope string) (*provider.Output, error) {
	switch operation {
	case OpStatus:
		if scope != "" {
			return executeScopedStatus(ctx, ops, handlerName, scope)
		}
		return executeStatus(ctx, ops, handlerName)
	case OpClaims:
		if scope != "" {
			return executeScopedClaims(ctx, ops, handlerName, scope)
		}
		return executeClaims(ctx, ops, handlerName)
	case OpGroups:
		return executeGroups(ctx, ops, handlerName)
	case OpList:
		return executeList(ctx, ops)
	default:
		return nil, fmt.Errorf("%s: unsupported operation: %s", ProviderName, operation)
	}
}

func executeStatus(ctx context.Context, ops Ops, handlerName string) (*provider.Output, error) {
	claims, err := ops.GetIdentity(ctx, handlerName, "")
	if err != nil {
		return nil, fmt.Errorf("failed to get identity from handler %q: %w", handlerName, err)
	}

	result := map[string]any{
		"operation":     OpStatus,
		"handler":       handlerName,
		"authenticated": claims != nil,
	}

	if claims == nil {
		return &provider.Output{
			Data:     result,
			Warnings: []string{unauthenticatedFallbackWarning(handlerName)},
		}, nil
	}

	populateStatusFromClaims(result, claims)
	return &provider.Output{Data: result}, nil
}

func executeClaims(ctx context.Context, ops Ops, handlerName string) (*provider.Output, error) {
	claims, err := ops.GetIdentity(ctx, handlerName, "")
	if err != nil {
		return nil, fmt.Errorf("failed to get identity from handler %q: %w", handlerName, err)
	}

	result := map[string]any{
		"operation":     OpClaims,
		"handler":       handlerName,
		"authenticated": claims != nil,
	}

	if claims == nil {
		result["claims"] = nil
		return &provider.Output{
			Data:     result,
			Warnings: []string{unauthenticatedFallbackWarning(handlerName)},
		}, nil
	}

	result["claims"] = claimsToMap(claims)
	result["identityType"] = identityTypeFromClaims(claims)
	return &provider.Output{Data: result}, nil
}

func executeScopedStatus(ctx context.Context, ops Ops, handlerName, scope string) (*provider.Output, error) {
	tokenInfo, err := ops.GetToken(ctx, handlerName, scope, 0, false)
	if err != nil {
		return nil, fmt.Errorf("failed to mint scoped token from handler %q for scope %q: %w", handlerName, scope, err)
	}

	result := map[string]any{
		"operation":     OpStatus,
		"handler":       handlerName,
		"authenticated": true,
		"scopedToken":   true,
		"tokenScope":    scope,
	}

	if tokenInfo.TokenType != "" {
		result["tokenType"] = tokenInfo.TokenType
	}

	if !tokenInfo.ExpiresAt.IsZero() {
		result["expiresAt"] = tokenInfo.ExpiresAt.Format(time.RFC3339)
		remaining := time.Until(tokenInfo.ExpiresAt)
		if remaining > 0 {
			result["expiresIn"] = remaining.Truncate(time.Second).String()
		} else {
			result["expiresIn"] = "expired"
		}
	}

	var warnings []string
	parsed, parseErr := ParseJWTClaims(tokenInfo.AccessToken)
	if parseErr != nil {
		if errors.Is(parseErr, ErrOpaqueToken) {
			warnings = append(warnings, fmt.Sprintf("access token is not a decodable JWT -- identity details unavailable: %v", parseErr))
		} else {
			warnings = append(warnings, fmt.Sprintf("failed to parse access token claims: %v", parseErr))
		}
	} else {
		if parsed.TenantID != "" {
			result["tenantId"] = parsed.TenantID
		}
		result["identityType"] = identityTypeFromClaims(parsed)
	}

	output := &provider.Output{Data: result}
	if len(warnings) > 0 {
		output.Warnings = warnings
	}
	return output, nil
}

func executeScopedClaims(ctx context.Context, ops Ops, handlerName, scope string) (*provider.Output, error) {
	tokenInfo, err := ops.GetToken(ctx, handlerName, scope, 0, false)
	if err != nil {
		return nil, fmt.Errorf("failed to mint scoped token from handler %q for scope %q: %w", handlerName, scope, err)
	}

	result := map[string]any{
		"operation":     OpClaims,
		"handler":       handlerName,
		"authenticated": true,
		"scopedToken":   true,
		"tokenScope":    scope,
	}

	var warnings []string
	parsed, parseErr := ParseJWTClaims(tokenInfo.AccessToken)
	if parseErr != nil {
		if errors.Is(parseErr, ErrOpaqueToken) {
			warnings = append(warnings, fmt.Sprintf("access token is not a decodable JWT -- claims unavailable: %v", parseErr))
		} else {
			warnings = append(warnings, fmt.Sprintf("failed to parse access token claims: %v", parseErr))
		}
		result["claims"] = nil
		if !tokenInfo.ExpiresAt.IsZero() {
			result["expiresAt"] = tokenInfo.ExpiresAt.Format(time.RFC3339)
		}
	} else {
		result["claims"] = claimsToMap(parsed)
		result["identityType"] = identityTypeFromClaims(parsed)
	}

	output := &provider.Output{Data: result}
	if len(warnings) > 0 {
		output.Warnings = warnings
	}
	return output, nil
}

func executeGroups(ctx context.Context, ops Ops, handlerName string) (*provider.Output, error) {
	groups, err := ops.GetGroups(ctx, handlerName)
	if err != nil {
		return nil, fmt.Errorf("failed to retrieve group memberships from handler %q: %w", handlerName, err)
	}
	if groups == nil {
		groups = []string{}
	}

	return &provider.Output{
		Data: map[string]any{
			"operation": OpGroups,
			"handler":   handlerName,
			"groups":    groups,
			"count":     len(groups),
		},
	}, nil
}

func executeList(ctx context.Context, ops Ops) (*provider.Output, error) {
	handlers, defaultHandler, err := ops.ListHandlers(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to list auth handlers: %w", err)
	}

	handlerInfo := make([]map[string]any, 0, len(handlers))
	for _, name := range handlers {
		handlerInfo = append(handlerInfo, map[string]any{
			"name":    name,
			"default": name == defaultHandler,
		})
	}

	return &provider.Output{
		Data: map[string]any{
			"operation": OpList,
			"handlers":  handlerInfo,
			"count":     len(handlerInfo),
		},
	}, nil
}

func claimsToMap(c *Claims) map[string]any {
	if c == nil {
		return nil
	}
	m := make(map[string]any)
	if c.Issuer != "" {
		m["issuer"] = c.Issuer
	}
	if c.Subject != "" {
		m["subject"] = c.Subject
	}
	if c.TenantID != "" {
		m["tenantId"] = c.TenantID
	}
	if c.ObjectID != "" {
		m["objectId"] = c.ObjectID
	}
	if c.ClientID != "" {
		m["clientId"] = c.ClientID
	}
	if c.Email != "" {
		m["email"] = c.Email
	}
	if c.Name != "" {
		m["name"] = c.Name
	}
	if c.Username != "" {
		m["username"] = c.Username
	}
	if !c.IssuedAt.IsZero() {
		m["issuedAt"] = c.IssuedAt.Format(time.RFC3339)
	}
	if !c.ExpiresAt.IsZero() {
		m["expiresAt"] = c.ExpiresAt.Format(time.RFC3339)
	}
	m["displayIdentity"] = displayIdentity(c)
	return m
}

func displayIdentity(c *Claims) string {
	if c == nil {
		return ""
	}
	if c.Name != "" && c.Email != "" {
		return c.Name + " <" + c.Email + ">"
	}
	if c.Name != "" {
		return c.Name
	}
	if c.Email != "" {
		return c.Email
	}
	if c.Username != "" {
		return c.Username
	}
	if c.Subject != "" {
		return c.Subject
	}
	return ""
}

func identityTypeFromClaims(c *Claims) string {
	if c == nil {
		return "user"
	}
	if c.Name == "" && c.Email == "" && c.Username == "" && c.ObjectID != "" {
		return "service-principal"
	}
	return "user"
}

func populateStatusFromClaims(result map[string]any, c *Claims) {
	if c == nil {
		return
	}
	result["identityType"] = identityTypeFromClaims(c)
	if c.TenantID != "" {
		result["tenantId"] = c.TenantID
	}
	if !c.ExpiresAt.IsZero() {
		result["expiresAt"] = c.ExpiresAt.Format(time.RFC3339)
		remaining := time.Until(c.ExpiresAt)
		if remaining > 0 {
			result["expiresIn"] = remaining.Truncate(time.Second).String()
		} else {
			result["expiresIn"] = "expired"
		}
	}
}

// unauthenticatedFallbackWarning explains why a non-scoped claims/status
// lookup returned the unauthenticated fallback when no ID token is cached.
func unauthenticatedFallbackWarning(handlerName string) string {
	h := handlerName
	if h == "" {
		h = "(default)"
	}
	return fmt.Sprintf(
		"no identity claims available from handler %q: ensure you're authenticated; if the "+
			"session has no cached ID token (common with device-code or other token-only auth), "+
			"provide a 'scope' input to derive identity (e.g., scope: api://<app-id>/.default). "+
			"Returning unauthenticated fallback.",
		h,
	)
}

func executeDryRun(operation, handlerName, scope string) (*provider.Output, error) {
	data := map[string]any{
		"operation":     operation,
		"authenticated": false,
	}

	if scope != "" {
		data["scopedToken"] = true
		data["tokenScope"] = scope
	}

	switch operation {
	case OpStatus:
		data["handler"] = handlerName
		if scope == "" {
			return &provider.Output{
				Data:     data,
				Warnings: []string{unauthenticatedFallbackWarning(handlerName)},
			}, nil
		}
	case OpClaims:
		data["handler"] = handlerName
		data["claims"] = nil
		if scope == "" {
			return &provider.Output{
				Data:     data,
				Warnings: []string{unauthenticatedFallbackWarning(handlerName)},
			}, nil
		}
		return &provider.Output{Data: data}, nil
	case OpGroups:
		data["handler"] = handlerName
		data["groups"] = []string{}
		data["count"] = 0
	case OpList:
		data["handlers"] = []map[string]any{}
		data["count"] = 0
	default:
		return nil, fmt.Errorf("%s: unsupported operation: %s", ProviderName, operation)
	}

	return &provider.Output{Data: data}, nil
}
