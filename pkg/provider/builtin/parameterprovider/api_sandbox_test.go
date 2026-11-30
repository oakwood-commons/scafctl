// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package parameterprovider

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/httpc"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/runmode"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParameterProvider_APIModeBlocksFileURI(t *testing.T) {
	t.Parallel()

	secretFile := filepath.Join(t.TempDir(), "secret.txt")
	require.NoError(t, os.WriteFile(secretFile, []byte("host-file-secret"), 0o600))

	p := NewParameterProvider()

	// CLI mode allows file:// reads.
	cliCtx := provider.WithParameters(runmode.WithMode(context.Background(), runmode.CLI), map[string]any{
		"cfg": "file://" + secretFile,
	})
	cliOut, err := p.Execute(cliCtx, map[string]any{"key": "cfg"})
	require.NoError(t, err)
	assert.Equal(t, "host-file-secret", cliOut.Data)

	// API mode blocks file:// reads in single-key mode.
	apiCtx := provider.WithParameters(runmode.WithMode(context.Background(), runmode.API), map[string]any{
		"cfg": "file://" + secretFile,
	})
	_, err = p.Execute(apiCtx, map[string]any{"key": "cfg"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "file:// parameter values are not allowed in API server mode")

	// API mode also blocks file:// reads when resolving multiple parameters as a map.
	_, err = p.Execute(apiCtx, map[string]any{"keys": []any{"cfg"}, "as": "map"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "file:// parameter values are not allowed in API server mode")

	// Ordinary non-file parameters continue working in API mode.
	safeCtx := provider.WithParameters(runmode.WithMode(context.Background(), runmode.API), map[string]any{
		"env":   "prod",
		"count": "42",
	})
	safeOut, err := p.Execute(safeCtx, map[string]any{"key": "count"})
	require.NoError(t, err)
	assert.Equal(t, int64(42), safeOut.Data)
}

func TestParameterProvider_APIModeFetchHonorsAllowedUpstreamHosts(t *testing.T) {
	t.Parallel()

	var disallowedHits atomic.Int32
	disallowedSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		disallowedHits.Add(1)
		_, _ = w.Write([]byte("disallowed-data"))
	}))
	t.Cleanup(disallowedSrv.Close)

	allowedSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/redirect" {
			http.Redirect(w, r, disallowedSrv.URL+"/secret", http.StatusFound)
			return
		}
		_, _ = w.Write([]byte("allowed-data"))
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

	baseCtx := config.WithConfig(runmode.WithMode(context.Background(), runmode.API), cfg)

	p := NewParameterProvider(WithHTTPClient(httpc.FetchClient(baseCtx)))

	okCtx := provider.WithParameters(baseCtx, map[string]any{"remote": allowedSrv.URL + "/ok"})
	out, err := p.Execute(okCtx, map[string]any{"key": "remote", "type": "fetch"})
	require.NoError(t, err)
	assert.Equal(t, "allowed-data", out.Data)

	badCtx := provider.WithParameters(baseCtx, map[string]any{"remote": disallowedSrv.URL + "/secret"})
	_, err = p.Execute(badCtx, map[string]any{"key": "remote", "type": "fetch"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "allowedUpstreamHosts")

	redirCtx := provider.WithParameters(baseCtx, map[string]any{"remote": allowedSrv.URL + "/redirect"})
	_, err = p.Execute(redirCtx, map[string]any{"key": "remote", "type": "fetch"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "allowedUpstreamHosts")
	assert.Equal(t, int32(0), disallowedHits.Load(), "disallowed redirect target must be blocked before dialing")

	// Configured HTTP client bounds (e.g. maxResponseBodySize) remain enforced
	// when allowedUpstreamHosts is set.
	limitedCfg := &config.Config{
		HTTPClient: config.HTTPClientConfig{
			AllowPrivateIPs:     &allowPrivate,
			MaxResponseBodySize: 4, // smaller than "allowed-data" (12 bytes)
		},
		APIServer: config.APIServerConfig{
			Sandbox: config.APISandboxConfig{
				AllowedUpstreamHosts: []string{allowedSrv.URL},
			},
		},
	}
	limitedCtx := provider.WithParameters(
		config.WithConfig(runmode.WithMode(context.Background(), runmode.API), limitedCfg),
		map[string]any{"remote": allowedSrv.URL + "/ok"},
	)
	_, err = NewParameterProvider().Execute(limitedCtx, map[string]any{"key": "remote", "type": "fetch"})
	require.Error(t, err, "allowedUpstreamHosts must preserve configured maxResponseBodySize")
}
