// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/runmode"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestWithServerSandbox_AttachesAPIModeAndPreservesCallerConfig(t *testing.T) {
	t.Parallel()

	callerCfg := &config.Config{}
	envPrefix := settings.SafeEnvPrefix("mycli") + "_PUBLIC_"

	srv, err := NewServer(
		WithServerConfig(callerCfg),
		WithServerSandbox(config.APISandboxConfig{
			AllowedEnvPrefixes:   []string{envPrefix, "APP_"},
			AllowedUpstreamHosts: []string{"https://api.example.com"},
		}),
	)
	require.NoError(t, err)
	assert.Empty(t, callerCfg.APIServer.Sandbox.AllowedEnvPrefixes,
		"WithServerSandbox must not mutate the caller's Config")

	var sawAPIMode bool
	var allowedPublic, allowedSecret bool
	srv.Router().Get("/probe", func(w http.ResponseWriter, r *http.Request) {
		sawAPIMode = runmode.FromContext(r.Context()) == runmode.API
		allowedPublic = IsEnvVarAllowed(r.Context(), "MYCLI_PUBLIC_REGION")
		allowedSecret = IsEnvVarAllowed(r.Context(), "AWS_SECRET_ACCESS_KEY")
		w.WriteHeader(http.StatusNoContent)
	})

	rec := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/probe", nil)
	srv.Router().ServeHTTP(rec, req)

	assert.Equal(t, http.StatusNoContent, rec.Code)
	assert.True(t, sawAPIMode, "router middleware must mark every request as runmode.API")
	assert.True(t, allowedPublic)
	assert.False(t, allowedSecret)

	// CLI mode permits env lookups, while API mode with empty config denies by default.
	assert.True(t, IsEnvVarAllowed(runmode.WithMode(context.Background(), runmode.CLI), "AWS_SECRET_ACCESS_KEY"))
	assert.False(t, IsEnvVarAllowed(runmode.WithMode(context.Background(), runmode.API), "AWS_SECRET_ACCESS_KEY"))
}

func TestWithServerSandbox_RejectsInvalidSandboxConfig(t *testing.T) {
	t.Parallel()

	_, err := NewServer(
		WithServerSandbox(config.APISandboxConfig{
			AllowedUpstreamHosts: []string{"https://api.example.com/with-path"},
		}),
	)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "allowedUpstreamHosts")
}
