// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package endpoints

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2/adapters/humachi"
	"github.com/go-chi/chi/v5"
	"github.com/go-logr/logr"
	"github.com/oakwood-commons/scafctl/pkg/api"
	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestEmbedderVersionAndEngineVersionInEndpoints(t *testing.T) {
	t.Parallel()

	router := chi.NewRouter()
	humaCfg := api.BuildHumaConfigWithVersion("v1", &config.Config{}, "3.2.1")
	humaAPI := humachi.New(router, humaCfg)

	var shuttingDown int32
	cfg := &config.Config{
		Catalogs: []config.CatalogConfig{
			{
				Name:              "enterprise",
				Type:              config.CatalogTypeOCI,
				URL:               "oci://registry.example.com/platform",
				AuthProvider:      "entra",
				AuthScope:         "api://catalog/.default",
				DiscoveryStrategy: config.DiscoveryStrategyIndex,
				HTTPClient: &config.HTTPClientConfig{
					Timeout: "30s",
				},
			},
		},
		Telemetry: config.TelemetryConfig{
			Endpoint: "https://otel.example.com",
			Protocol: "http/protobuf",
			Headers: map[string]string{
				"X-Honeycomb-Team": "secret-honeycomb-team-value",
				"Cookie":           "session=super-secret",
			},
		},
	}
	hctx := api.NewHandlerContext(cfg, nil, nil, logr.Discard(), &shuttingDown, time.Now())
	hctx.Version = "3.2.1"
	hctx.EngineVersion = "0.19.0"

	RegisterHealthEndpoints(humaAPI, hctx)
	RegisterAdminEndpoints(humaAPI, hctx, "/v1")
	RegisterConfigEndpoints(humaAPI, hctx, "/v1")

	assert.Equal(t, "3.2.1", humaAPI.OpenAPI().Info.Version)

	for _, path := range []string{"/", "/health", "/v1/admin/info"} {
		req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, path, nil)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		require.Equal(t, http.StatusOK, rec.Code, "GET %s", path)

		var payload map[string]any
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &payload), "GET %s JSON", path)
		assert.Equal(t, "3.2.1", payload["version"], "GET %s version", path)
		assert.Equal(t, "0.19.0", payload["engineVersion"], "GET %s engineVersion", path)
	}

	cfgReq := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/v1/config", nil)
	cfgRec := httptest.NewRecorder()
	router.ServeHTTP(cfgRec, cfgReq)
	require.Equal(t, http.StatusOK, cfgRec.Code)
	assert.NotContains(t, cfgRec.Body.String(), "secret-honeycomb-team-value")
	assert.NotContains(t, cfgRec.Body.String(), "super-secret")
	assert.Contains(t, cfgRec.Body.String(), config.RedactedValue)
	assert.Contains(t, cfgRec.Body.String(), `"authProvider":"entra"`)
	assert.Contains(t, cfgRec.Body.String(), `"authScope":"api://catalog/.default"`)
	assert.Contains(t, cfgRec.Body.String(), `"discoveryStrategy":"index"`)
	assert.Contains(t, cfgRec.Body.String(), `"timeout":"30s"`)
}
