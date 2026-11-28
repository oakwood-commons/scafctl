// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/oakwood-commons/scafctl/pkg/auth"
	"github.com/oakwood-commons/scafctl/pkg/provider/official"
	"github.com/oakwood-commons/scafctl/pkg/settings"
)

// ToolError represents a structured error response from an MCP tool.
// It provides machine-readable error codes, actionable suggestions,
// and references to related tools that may help resolve the issue.
type ToolError struct {
	// Code is a machine-readable error code (e.g., "INVALID_INPUT", "NOT_FOUND").
	Code string `json:"code"`
	// Message is a human-readable error description.
	Message string `json:"message"`
	// Field is the input field that caused the error (optional).
	Field string `json:"field,omitempty"`
	// Suggestion is an actionable hint for fixing the error (optional).
	Suggestion string `json:"suggestion,omitempty"`
	// Related lists tool names that may help resolve the issue (optional).
	Related []string `json:"related,omitempty"`
}

// ErrorOption configures a ToolError.
type ErrorOption func(*ToolError)

// WithField sets the field that caused the error.
func WithField(field string) ErrorOption {
	return func(e *ToolError) {
		e.Field = field
	}
}

// WithSuggestion sets an actionable fix suggestion.
func WithSuggestion(suggestion string) ErrorOption {
	return func(e *ToolError) {
		e.Suggestion = suggestion
	}
}

// WithRelatedTools sets related tools that may help.
func WithRelatedTools(tools ...string) ErrorOption {
	return func(e *ToolError) {
		e.Related = tools
	}
}

// newStructuredError creates a structured error result with machine-readable context.
// Use this instead of mcp.NewToolResultError for errors that benefit from
// additional context (e.g., field-specific validation, fix suggestions).
func newStructuredError(code, message string, opts ...ErrorOption) *mcp.CallToolResult {
	te := &ToolError{
		Code:    code,
		Message: message,
	}
	for _, opt := range opts {
		opt(te)
	}

	data, err := json.Marshal(te)
	if err != nil {
		// Fall back to plain text error
		return mcp.NewToolResultError(message)
	}

	return &mcp.CallToolResult{
		Content: []mcp.Content{
			mcp.TextContent{
				Type: "text",
				Text: string(data),
			},
		},
		IsError: true,
	}
}

// Common error codes for MCP tools.
const (
	ErrCodeInvalidInput    = "INVALID_INPUT"
	ErrCodeNotFound        = "NOT_FOUND"
	ErrCodeValidationError = "VALIDATION_ERROR"
	ErrCodeLoadFailed      = "LOAD_FAILED"
	ErrCodeExecFailed      = "EXECUTION_FAILED"
	ErrCodeAuthRequired    = "AUTH_REQUIRED"
	ErrCodeConfigError     = "CONFIG_ERROR"
	ErrCodeVersionMismatch = "VERSION_MISMATCH"
)

// quotedAuthHandlerPattern extracts an auth handler name (and optional @profile
// suffix) from host/plugin error strings when Go error types were flattened
// across a gRPC boundary.
var quotedAuthHandlerPattern = regexp.MustCompile(`(?:get token from|get auth status from|get groups from|auth handler|auth token for|authProvider)\s+"([a-z0-9][a-z0-9-]*(?:@[a-zA-Z0-9._-]+)?)"`)

// flattenedAuthComponentPattern matches canonical serialized pkg/auth and OAuth2
// error components across gRPC/plugin boundaries without matching echoed user
// input keys, file paths, or unrelated crypto errors such as
// "cipher: message authentication failed".
var flattenedAuthComponentPattern = regexp.MustCompile(
	`(?i)(?:^|:\s*|=\s*)(?:` +
		`not authenticated|` +
		`authentication failed|` +
		`authentication required|` +
		`requires authentication|` +
		`credentials expired|` +
		`token (?:has )?expired|` +
		`invalid grant|` +
		`(?:oauth2:\s*)?"?invalid_grant"?|` +
		`(?:claims challenge(?: required for scope "[^"]+")?:\s*)?re-authentication (?:required|needed)(?:\s+by conditional access policy)?|` +
		`consent required|` +
		`no valid credentials|` +
		`no auth handlers registered` +
		`)(?:\s*[:;(]|$)`,
)

// flattenedAuthStatusPattern matches gRPC Unauthenticated status codes and
// explicit HostService or HTTP auth-handler status phrases.
var flattenedAuthStatusPattern = regexp.MustCompile(
	`(?i)(?:\bcode\s*=\s*unauthenticated\b|` +
		`auth handler\s+"[a-z0-9][a-z0-9-]*(?:@[a-zA-Z0-9._-]+)?"\s+is not authenticated|` +
		`authProvider\s+"[a-z0-9][a-z0-9-]*(?:@[a-zA-Z0-9._-]+)?"\s+(?:is not authenticated|authentication required|requires authentication))`,
)

// authNonAuthErrorSubstrings identify flattened deadline, cancellation, and
// input/capability validation failures that must never be classified as
// AUTH_REQUIRED.
var authNonAuthErrorSubstrings = []string{
	"context deadline exceeded",
	"context canceled",
	"code = deadlineexceeded",
	"code = canceled",
	"unknown input keys for provider ",
	"invalid capability ",
	"does not support capability ",
	"declares no capabilities",
	"does not support per-request hostname ",
	"handler not found",
	"handler is disabled",
	"solution validation failed:",
}

// isAuthRequiredError reports whether err represents a missing, expired, or
// invalid authentication state, returning any auth handler name extracted from
// typed errors or error text.
func isAuthRequiredError(err error) (string, bool) {
	if err == nil {
		return "", false
	}
	if errors.Is(err, context.DeadlineExceeded) ||
		errors.Is(err, context.Canceled) ||
		auth.IsCapabilityNotSupported(err) ||
		auth.IsGroupsNotSupported(err) ||
		auth.IsFlowNotSupported(err) ||
		auth.IsInvalidScope(err) ||
		auth.IsTimeout(err) ||
		auth.IsUserCancelled(err) ||
		auth.IsHandlerNotFound(err) ||
		errors.Is(err, auth.ErrHandlerDisabled) {
		return "", false
	}

	msg := err.Error()
	lower := strings.ToLower(msg)
	for _, nonAuthSub := range authNonAuthErrorSubstrings {
		if strings.Contains(lower, nonAuthSub) {
			return "", false
		}
	}

	var handlerHint string
	var authErr *auth.Error
	if errors.As(err, &authErr) && authErr != nil {
		handlerHint = authErr.Handler
	}

	if auth.IsNotAuthenticated(err) ||
		auth.IsAuthenticationFailed(err) ||
		auth.IsTokenExpired(err) ||
		auth.IsGrantInvalid(err) ||
		auth.IsClaimsChallenge(err) ||
		auth.IsConsentRequired(err) {
		return extractAuthHandlerHint(msg, handlerHint), true
	}

	if flattenedAuthComponentPattern.MatchString(msg) || flattenedAuthStatusPattern.MatchString(msg) {
		return extractAuthHandlerHint(msg, handlerHint), true
	}
	return "", false
}

func extractAuthHandlerHint(msg, fallback string) string {
	if fallback != "" {
		h, _ := auth.ParseProfileKey(fallback)
		return h
	}
	if m := quotedAuthHandlerPattern.FindStringSubmatch(msg); len(m) == 2 {
		h, _ := auth.ParseProfileKey(m[1])
		return h
	}
	return ""
}

// authRequiredToolError builds an ErrCodeAuthRequired structured result when
// err represents an authentication failure, using the configured embedder
// binary name and best-known auth handler hint.
func (s *Server) authRequiredToolError(message string, err error, providerName string) (*mcp.CallToolResult, bool) {
	handlerHint, ok := isAuthRequiredError(err)
	if !ok {
		return nil, false
	}
	if handlerHint == "" && providerName != "" && s != nil && s.ctx != nil {
		if officialReg := official.RegistryFromContext(s.ctx); officialReg != nil {
			if op, found := officialReg.Get(providerName); found && op.AuthHandler != "" {
				handlerHint = op.AuthHandler
			}
		}
	}
	if handlerHint == "" {
		handlerHint = "<handler>"
	}
	bin := settings.CliBinaryName
	if s != nil && strings.TrimSpace(s.name) != "" {
		bin = s.name
	}
	suggestion := fmt.Sprintf("Check auth_status / auth_set_profile, or run '%s auth login %s'", bin, handlerHint)
	return newStructuredError(
		ErrCodeAuthRequired,
		message,
		WithSuggestion(suggestion),
		WithRelatedTools("auth_status", "auth_set_profile"),
	), true
}
