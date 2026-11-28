// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/oakwood-commons/scafctl/pkg/auth"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIsAuthRequiredError(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name        string
		err         error
		wantAuth    bool
		wantHandler string
	}{
		{
			name:     "nil error",
			err:      nil,
			wantAuth: false,
		},
		{
			name:        "typed ErrNotAuthenticated",
			err:         auth.ErrNotAuthenticated,
			wantAuth:    true,
			wantHandler: "",
		},
		{
			name:        "typed ErrAuthenticationFailed",
			err:         auth.ErrAuthenticationFailed,
			wantAuth:    true,
			wantHandler: "",
		},
		{
			name:        "typed ErrTokenExpired",
			err:         auth.ErrTokenExpired,
			wantAuth:    true,
			wantHandler: "",
		},
		{
			name:        "typed ErrGrantInvalid",
			err:         auth.ErrGrantInvalid,
			wantAuth:    true,
			wantHandler: "",
		},
		{
			name:        "typed ClaimsChallengeError",
			err:         &auth.ClaimsChallengeError{Scope: "api://example/.default"},
			wantAuth:    true,
			wantHandler: "",
		},
		{
			name:        "typed ErrConsentRequired",
			err:         auth.ErrConsentRequired,
			wantAuth:    true,
			wantHandler: "",
		},
		{
			name:        "auth.Error with profile-qualified handler strips profile",
			err:         auth.NewError("github@work", "token", auth.ErrNotAuthenticated),
			wantAuth:    true,
			wantHandler: "github",
		},
		{
			name:     "auth.Error wrapping DeadlineExceeded is not auth required",
			err:      auth.NewError("entra", "get_token", context.DeadlineExceeded),
			wantAuth: false,
		},
		{
			name:     "auth.ErrTimeout excluded",
			err:      auth.ErrTimeout,
			wantAuth: false,
		},
		{
			name:     "auth.ErrUserCancelled excluded",
			err:      auth.ErrUserCancelled,
			wantAuth: false,
		},
		{
			name:     "auth.ErrHandlerNotFound excluded",
			err:      auth.ErrHandlerNotFound,
			wantAuth: false,
		},
		{
			name:     "auth.ErrHandlerDisabled excluded",
			err:      auth.ErrHandlerDisabled,
			wantAuth: false,
		},
		{
			name:     "auth.ErrGroupsNotSupported excluded",
			err:      auth.NewGroupsNotSupportedError("github"),
			wantAuth: false,
		},
		{
			name:     "auth.ErrFlowNotSupported excluded",
			err:      auth.ErrFlowNotSupported,
			wantAuth: false,
		},
		{
			name:     "auth.ErrInvalidScope excluded",
			err:      auth.ErrInvalidScope,
			wantAuth: false,
		},
		{
			name:        "gRPC GetAuthToken string with profile-qualified handler",
			err:         errors.New(`host GetAuthToken: get token from "entra@corp": oauth2: "invalid_grant"`),
			wantAuth:    true,
			wantHandler: "entra",
		},
		{
			name:        "gRPC GetAuthIdentity status prefix",
			err:         errors.New(`host GetAuthIdentity: get auth status from "entra": credentials expired`),
			wantAuth:    true,
			wantHandler: "entra",
		},
		{
			name:        "gRPC GetAuthIdentity unauthenticated handler prefix",
			err:         errors.New(`host GetAuthIdentity: auth handler "github" is not authenticated`),
			wantAuth:    true,
			wantHandler: "github",
		},
		{
			name:        "gRPC GetAuthGroups prefix",
			err:         errors.New(`host GetAuthGroups: get groups from "entra": re-authentication required`),
			wantAuth:    true,
			wantHandler: "entra",
		},
		{
			name:        "HTTP provider auth token prefix",
			err:         errors.New(`http: failed to get auth token for "gcp@prod": not authenticated`),
			wantAuth:    true,
			wantHandler: "gcp",
		},
		{
			name:        "HTTP authProvider prefix",
			err:         errors.New(`http: authProvider "openshift" authentication required`),
			wantAuth:    true,
			wantHandler: "openshift",
		},
		{
			name:     "combined ErrNotAuthenticated and context.DeadlineExceeded excluded",
			err:      fmt.Errorf("get token from \"github\": %w: %w", auth.ErrNotAuthenticated, context.DeadlineExceeded),
			wantAuth: false,
		},
		{
			name:     "flattened not authenticated with context deadline exceeded excluded",
			err:      errors.New(`get token from "github": not authenticated: context deadline exceeded`),
			wantAuth: false,
		},
		{
			name:     "flattened not authenticated with context canceled excluded",
			err:      errors.New(`get token from "github": not authenticated: context canceled`),
			wantAuth: false,
		},
		{
			name:        "flattened ErrAuthenticationFailed over gRPC matches canonical component",
			err:         errors.New(`get token from "github": rpc error: code = Unknown desc = authentication failed`),
			wantAuth:    true,
			wantHandler: "github",
		},
		{
			name:     "crypto cipher message authentication failed excluded",
			err:      errors.New("decrypt secret: cipher: message authentication failed"),
			wantAuth: false,
		},
		{
			name:        "gRPC Unauthenticated status code matches",
			err:         errors.New(`rpc error: code = Unauthenticated desc = missing bearer token`),
			wantAuth:    true,
			wantHandler: "",
		},
		{
			name:     "ValidateInputKeys unknown input key named unauthenticated excluded",
			err:      errors.New(`unknown input keys for provider "static": [unauthenticated] (valid keys: [value])`),
			wantAuth: false,
		},
		{
			name:     "ValidateInputKeys unknown input key named not authenticated excluded",
			err:      errors.New(`unknown input keys for provider "static": [not authenticated] (valid keys: [value])`),
			wantAuth: false,
		},
		{
			name:     "arbitrary file path containing unauthenticated excluded",
			err:      errors.New(`open /tmp/unauthenticated/config.yaml: no such file or directory`),
			wantAuth: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			gotHandler, gotAuth := isAuthRequiredError(tc.err)
			assert.Equal(t, tc.wantAuth, gotAuth)
			assert.Equal(t, tc.wantHandler, gotHandler)
		})
	}
}

func TestAuthRequiredToolError_NilServerFallback(t *testing.T) {
	t.Parallel()

	var nilSrv *Server
	res, ok := nilSrv.authRequiredToolError("unauthenticated call", auth.ErrNotAuthenticated, "github")
	require.True(t, ok)
	require.NotNil(t, res)
	assert.True(t, res.IsError)

	var te ToolError
	require.NoError(t, json.Unmarshal([]byte(res.Content[0].(mcp.TextContent).Text), &te))
	assert.Equal(t, ErrCodeAuthRequired, te.Code)
	assert.Contains(t, te.Suggestion, settings.CliBinaryName+" auth login <handler>")
	assert.Equal(t, []string{"auth_status", "auth_set_profile"}, te.Related)
}
