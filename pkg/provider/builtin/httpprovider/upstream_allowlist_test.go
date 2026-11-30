// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package httpprovider

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/runmode"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestHTTPProvider_APIModeAllowedUpstreamHosts(t *testing.T) {
	t.Parallel()

	disallowedSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"secret":true}`))
	}))
	t.Cleanup(disallowedSrv.Close)

	allowedSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/redirect-disallowed" {
			http.Redirect(w, r, disallowedSrv.URL+"/secret", http.StatusFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	t.Cleanup(allowedSrv.Close)

	allowPrivate := true
	cfg := &config.Config{
		HTTPClient: config.HTTPClientConfig{AllowPrivateIPs: &allowPrivate},
		APIServer: config.APIServerConfig{
			Sandbox: config.APISandboxConfig{
				AllowedUpstreamHosts: []string{allowedSrv.URL},
			},
		},
	}

	p := NewHTTPProvider()
	t.Cleanup(func() { _ = p.Close() })

	apiCtx := config.WithConfig(runmode.WithMode(context.Background(), runmode.API), cfg)

	// Allowed origin succeeds.
	out, err := p.Execute(apiCtx, map[string]any{
		"url":    allowedSrv.URL + "/items",
		"method": "GET",
	})
	require.NoError(t, err)
	assert.Equal(t, http.StatusOK, out.Data.(map[string]any)["statusCode"])

	// Disallowed origin fails before connecting.
	_, err = p.Execute(apiCtx, map[string]any{
		"url":    disallowedSrv.URL + "/secret",
		"method": "GET",
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "allowedUpstreamHosts")

	// Redirect from allowed origin to disallowed origin is blocked.
	_, err = p.Execute(apiCtx, map[string]any{
		"url":    allowedSrv.URL + "/redirect-disallowed",
		"method": "GET",
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "allowedUpstreamHosts")

	// State operations enforce allowedUpstreamHosts as well.
	_, err = p.Execute(apiCtx, map[string]any{
		"operation": "state_load",
		"url":       disallowedSrv.URL + "/state",
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "allowedUpstreamHosts")

	// CLI mode is unrestricted by apiServer.sandbox.allowedUpstreamHosts.
	cliCtx := config.WithConfig(runmode.WithMode(context.Background(), runmode.CLI), cfg)
	cliOut, err := p.Execute(cliCtx, map[string]any{
		"url":    disallowedSrv.URL + "/secret",
		"method": "GET",
	})
	require.NoError(t, err)
	assert.Equal(t, http.StatusOK, cliOut.Data.(map[string]any)["statusCode"])
}

func BenchmarkValidateUpstreamURL(b *testing.B) {
	cfg := &config.Config{
		APIServer: config.APIServerConfig{
			Sandbox: config.APISandboxConfig{
				AllowedUpstreamHosts: []string{
					"https://api.example.com",
					"https://*.internal.example.com",
				},
			},
		},
	}
	ctx := config.WithConfig(runmode.WithMode(context.Background(), runmode.API), cfg)
	for b.Loop() {
		if err := validateUpstreamURL(ctx, "https://svc.internal.example.com/v1/items"); err != nil {
			b.Fatal(err)
		}
	}
}
