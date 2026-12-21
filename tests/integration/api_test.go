// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package integration

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Masterminds/semver/v3"
	"github.com/gavv/httpexpect/v2"
	"github.com/go-chi/chi/v5"
	"github.com/go-logr/logr"
	"github.com/golang-jwt/jwt/v5"
	"github.com/google/jsonschema-go/jsonschema"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/oakwood-commons/scafctl/pkg/api"
	"github.com/oakwood-commons/scafctl/pkg/api/endpoints"
	"github.com/oakwood-commons/scafctl/pkg/api/middleware"
	"github.com/oakwood-commons/scafctl/pkg/catalog"
	"github.com/oakwood-commons/scafctl/pkg/cmd/scafctl"
	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/gotmpl"
	"github.com/oakwood-commons/scafctl/pkg/plugin"
	"github.com/oakwood-commons/scafctl/pkg/plugin/identity"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/provider/builtin/celprovider"
	"github.com/oakwood-commons/scafctl/pkg/provider/builtin/fileprovider"
	"github.com/oakwood-commons/scafctl/pkg/provider/builtin/gotmplprovider"
	"github.com/oakwood-commons/scafctl/pkg/provider/builtin/httpprovider"
	"github.com/oakwood-commons/scafctl/pkg/provider/builtin/messageprovider"
	"github.com/oakwood-commons/scafctl/pkg/provider/builtin/parameterprovider"
	"github.com/oakwood-commons/scafctl/pkg/provider/builtin/staticprovider"
	"github.com/oakwood-commons/scafctl/pkg/provider/builtin/validationprovider"
	"github.com/oakwood-commons/scafctl/pkg/provider/official"
	"github.com/oakwood-commons/scafctl/pkg/provider/schemahelper"
	"github.com/oakwood-commons/scafctl/pkg/secrets"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/solution/bundler"
	"github.com/oakwood-commons/scafctl/pkg/solution/load"
	"github.com/oakwood-commons/scafctl/pkg/solution/source"
)

// loopbackHTTPClientConfig opts the test server in to fetching solutions from
// private/loopback addresses.
//
// Integration fixtures serve solution YAML from an httptest server, which always
// binds loopback, and the SSRF guard in the solution fetch path denies that by
// default. Production keeps the guard on; these tests deliberately opt out
// because the fixture server IS the system under test's input, not an untrusted
// third-party URL.
func loopbackHTTPClientConfig() config.HTTPClientConfig {
	allow := true
	noCache := false
	return config.HTTPClientConfig{
		AllowPrivateIPs: &allow,
		EnableCache:     &noCache,
	}
}

// setupTestServer creates a test HTTP server with all endpoints registered.
func setupTestServer(t testing.TB) *httptest.Server {
	t.Helper()

	cfg := &config.Config{
		HTTPClient: loopbackHTTPClientConfig(),
		APIServer: config.APIServerConfig{
			APIVersion: settings.DefaultAPIVersion,
		},
	}

	reg := provider.NewRegistry()
	require.NoError(t, reg.Register(messageprovider.NewMessageProvider()))
	require.NoError(t, reg.Register(fileprovider.NewFileProvider()))

	srv, err := api.NewServer(
		api.WithServerConfig(cfg),
		api.WithServerVersion("test-dev"),
		api.WithServerRegistry(reg),
		api.WithServerCompositeRegistry(provider.NewCompositeRegistryFromBase(reg)),
	)
	require.NoError(t, err)

	apiRouter, err := api.SetupMiddleware(t.Context(), srv.Router(), &cfg.APIServer, logr.Discard())
	require.NoError(t, err)
	srv.SetAPIRouter(apiRouter)
	srv.InitAPI()

	hctx := srv.HandlerCtx()
	endpoints.RegisterAll(srv.API(), srv.Router(), hctx)

	return httptest.NewServer(srv.Router())
}

// setupExpect creates an httpexpect instance bound to a test server.
func setupExpect(t *testing.T) (*httpexpect.Expect, *httptest.Server) {
	t.Helper()
	ts := setupTestServer(t)
	e := httpexpect.Default(t, ts.URL)
	return e, ts
}

// TestAPI_RootEndpoint verifies the root endpoint returns API info and links.
func TestAPI_RootEndpoint(t *testing.T) {
	e, ts := setupExpect(t)
	defer ts.Close()

	obj := e.GET("/").
		Expect().
		Status(http.StatusOK).
		JSON().Object()

	obj.HasValue("name", "scafctl API")
	obj.Value("version").String().NotEmpty()
	obj.Value("links").Array().NotEmpty()
}

// TestAPI_HealthEndpoint verifies the health endpoint.
func TestAPI_HealthEndpoint(t *testing.T) {
	e, ts := setupExpect(t)
	defer ts.Close()

	obj := e.GET("/health").
		Expect().
		Status(http.StatusOK).
		JSON().Object()

	obj.HasValue("status", "healthy")
	obj.Value("version").String().NotEmpty()
	obj.Value("uptime").String().NotEmpty()
	obj.Value("components").Array()
}

// TestAPI_LivenessProbe verifies lightweight liveness probe.
func TestAPI_LivenessProbe(t *testing.T) {
	e, ts := setupExpect(t)
	defer ts.Close()

	e.GET("/health/live").
		Expect().
		Status(http.StatusOK).
		JSON().Object().
		HasValue("status", "ok")
}

// TestAPI_ReadinessProbe verifies readiness probe.
func TestAPI_ReadinessProbe(t *testing.T) {
	e, ts := setupExpect(t)
	defer ts.Close()

	e.GET("/health/ready").
		Expect().
		Status(http.StatusOK).
		JSON().Object().
		HasValue("status", "ok")
}

// TestAPI_NotFound verifies custom 404 handler returns problem+json.
func TestAPI_NotFound(t *testing.T) {
	e, ts := setupExpect(t)
	defer ts.Close()

	e.GET("/nonexistent").
		Expect().
		Status(http.StatusNotFound).
		HasContentType("application/problem+json").
		Body().Contains("Not Found")
}

// TestAPI_MethodNotAllowed verifies custom 405 handler.
func TestAPI_MethodNotAllowed(t *testing.T) {
	e, ts := setupExpect(t)
	defer ts.Close()

	// Health is GET-only; POST should return 405
	e.POST("/health").
		Expect().
		Status(http.StatusMethodNotAllowed)
}

// TestAPI_ProvidersEndpoint verifies provider listing.
func TestAPI_ProvidersEndpoint(t *testing.T) {
	e, ts := setupExpect(t)
	defer ts.Close()

	e.GET("/v1/providers").
		Expect().
		Status(http.StatusOK).
		JSON().Object().NotEmpty()
}

// TestAPI_ProvidersEndpoint_Pagination verifies provider pagination parameters.
func TestAPI_ProvidersEndpoint_Pagination(t *testing.T) {
	e, ts := setupExpect(t)
	defer ts.Close()

	e.GET("/v1/providers").
		WithQuery("page", 1).
		WithQuery("per_page", 5).
		Expect().
		Status(http.StatusOK).
		JSON().Object().NotEmpty()
}

// TestAPI_ProvidersEndpoint_Filter verifies CEL filtering on providers.
func TestAPI_ProvidersEndpoint_Filter(t *testing.T) {
	e, ts := setupExpect(t)
	defer ts.Close()

	obj := e.GET("/v1/providers").
		WithQuery("filter", `item.name=="file"`).
		Expect().
		Status(http.StatusOK).
		JSON().Object()

	items := obj.Value("items").Array()
	items.Length().IsEqual(1)
	items.Value(0).Object().Value("name").IsEqual("file")
}

// TestAPI_AdminInfoEndpoint verifies admin info returns server metadata.
func TestAPI_AdminInfoEndpoint(t *testing.T) {
	e, ts := setupExpect(t)
	defer ts.Close()

	obj := e.GET("/v1/admin/info").
		Expect().
		Status(http.StatusOK).
		JSON().Object()

	obj.Value("version").String().NotEmpty()
	obj.Value("uptime").String().NotEmpty()
	obj.Value("startTime").String().NotEmpty()
	obj.Value("providers").Number().Ge(0)
}

// TestAPI_EvalCEL verifies CEL evaluation endpoint.
func TestAPI_EvalCEL(t *testing.T) {
	e, ts := setupExpect(t)
	defer ts.Close()

	obj := e.POST("/v1/eval/cel").
		WithJSON(map[string]any{"expression": "1 + 2"}).
		Expect().
		Status(http.StatusOK).
		JSON().Object()

	obj.Value("result").IsEqual(3)
	obj.Value("type").String().NotEmpty()
}

// TestAPI_EvalCEL_StringExpression verifies CEL evaluation with a string expression.
func TestAPI_EvalCEL_StringExpression(t *testing.T) {
	e, ts := setupExpect(t)
	defer ts.Close()

	obj := e.POST("/v1/eval/cel").
		WithJSON(map[string]any{"expression": `"hello" + " world"`}).
		Expect().
		Status(http.StatusOK).
		JSON().Object()

	obj.Value("result").IsEqual("hello world")
	obj.Value("type").String().NotEmpty()
}

// TestAPI_EvalCEL_InvalidExpression verifies CEL eval rejects bad expressions.
func TestAPI_EvalCEL_InvalidExpression(t *testing.T) {
	e, ts := setupExpect(t)
	defer ts.Close()

	e.POST("/v1/eval/cel").
		WithJSON(map[string]any{"expression": "???invalid"}).
		Expect().
		Status(http.StatusBadRequest)
}

// TestAPI_EvalTemplate verifies Go template evaluation endpoint.
func TestAPI_EvalTemplate(t *testing.T) {
	e, ts := setupExpect(t)
	defer ts.Close()

	obj := e.POST("/v1/eval/template").
		WithJSON(map[string]any{
			"template": "Hello, {{.name}}!",
			"data":     map[string]any{"name": "World"},
		}).
		Expect().
		Status(http.StatusOK).
		JSON().Object()

	obj.HasValue("output", "Hello, World!")
}

// TestAPI_MetricsEndpoint verifies Prometheus metrics endpoint.
func TestAPI_MetricsEndpoint(t *testing.T) {
	e, ts := setupExpect(t)
	defer ts.Close()

	body := e.GET("/metrics").
		Expect().
		Status(http.StatusOK).
		Body().Raw()

	// Prometheus metrics contain # HELP or # TYPE lines
	assert.True(t, strings.Contains(body, "# ") || strings.Contains(body, "go_"),
		"expected Prometheus-format metrics")
}

// TestAPI_ConfigEndpoint verifies config endpoint.
func TestAPI_ConfigEndpoint(t *testing.T) {
	e, ts := setupExpect(t)
	defer ts.Close()

	e.GET("/v1/config").
		Expect().
		Status(http.StatusOK).
		JSON().Object().NotEmpty()
}

// TestAPI_OpenAPIEndpoint verifies the OpenAPI spec endpoint.
// Huma appends .json to the configured OpenAPIPath and serves
// with content type application/openapi+json.
func TestAPI_OpenAPIEndpoint(t *testing.T) {
	e, ts := setupExpect(t)
	defer ts.Close()

	body := e.GET("/v1/openapi.json").
		Expect().
		Status(http.StatusOK).
		HasContentType("application/openapi+json").
		Body().Raw()

	assert.Contains(t, body, `"openapi"`)
	assert.Contains(t, body, `"scafctl API"`)
	assert.Contains(t, body, `"paths"`)
}

// TestAPI_ConcurrentRequests verifies the server handles concurrent requests.
func TestAPI_ConcurrentRequests(t *testing.T) {
	ts := setupTestServer(t)
	defer ts.Close()

	const numRequests = 50
	results := make(chan int, numRequests)

	for range numRequests {
		go func() {
			req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, ts.URL+"/health/live", nil)
			if err != nil {
				results <- 0
				return
			}
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				results <- 0
				return
			}
			defer resp.Body.Close()
			results <- resp.StatusCode
		}()
	}

	for range numRequests {
		status := <-results
		assert.Equal(t, http.StatusOK, status)
	}
}

// TestAPI_SetupMiddleware_RejectsInvalidOIDC verifies that misconfigured OIDC
// is caught at startup.
func TestAPI_SetupMiddleware_RejectsInvalidOIDC(t *testing.T) {
	router := chi.NewRouter()
	cfg := &config.APIServerConfig{
		Auth: config.APIAuthConfig{
			AzureOIDC: config.APIAzureOIDCConfig{
				Enabled:  true,
				TenantID: "",
				ClientID: "",
			},
		},
	}

	_, err := api.SetupMiddleware(t.Context(), router, cfg, logr.Discard())
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "tenantId or clientId is empty")
}

// ─── Provider Detail Endpoints ──────────────────────────────────────────────

// TestAPI_ProviderDetail_NotFound verifies 404 for a nonexistent provider.
func TestAPI_ProviderDetail_NotFound(t *testing.T) {
	ts := setupTestServer(t)
	defer ts.Close()

	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, ts.URL+"/v1/providers/does-not-exist", nil)
	require.NoError(t, err)

	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()

	assert.Equal(t, http.StatusNotFound, resp.StatusCode)
	assert.Equal(t, "application/problem+json", resp.Header.Get("Content-Type"))

	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	assert.Contains(t, string(body), "Not Found")
	assert.Contains(t, string(body), "does-not-exist")
}

// TestAPI_ProviderSchema_NotFound verifies 404 when requesting schema of a nonexistent provider.
func TestAPI_ProviderSchema_NotFound(t *testing.T) {
	e, ts := setupExpect(t)
	defer ts.Close()

	e.GET("/v1/providers/nonexistent/schema").
		Expect().
		Status(http.StatusNotFound)
}

// TestAPI_ProvidersEndpoint_InvalidFilter verifies that an invalid CEL filter
// returns 400 when there are items to filter against.
func TestAPI_ProvidersEndpoint_InvalidFilter(t *testing.T) {
	e, ts := setupExpect(t)
	defer ts.Close()

	e.GET("/v1/providers").
		WithQuery("filter", "???invalid-cel").
		Expect().
		Status(http.StatusBadRequest)
}

// TestAPI_ProvidersEndpoint_PaginationResponse verifies pagination metadata structure.
func TestAPI_ProvidersEndpoint_PaginationResponse(t *testing.T) {
	e, ts := setupExpect(t)
	defer ts.Close()

	obj := e.GET("/v1/providers").
		WithQuery("page", 1).
		WithQuery("per_page", 2).
		Expect().
		Status(http.StatusOK).
		JSON().Object()

	obj.ContainsKey("items")
	pag := obj.Value("pagination").Object()
	pag.Value("total_items").Number().Ge(0)
	pag.Value("total_pages").Number().Ge(0)
	pag.ContainsKey("has_more")
}

// TestAPI_ProvidersEndpoint_BeyondLastPage verifies empty items when requesting past the last page.
func TestAPI_ProvidersEndpoint_BeyondLastPage(t *testing.T) {
	e, ts := setupExpect(t)
	defer ts.Close()

	obj := e.GET("/v1/providers").
		WithQuery("page", 9999).
		WithQuery("per_page", 10).
		Expect().
		Status(http.StatusOK).
		JSON().Object()

	obj.Value("items").Array().IsEmpty()
	obj.Value("pagination").Object().Value("has_more").Boolean().IsFalse()
}

// ─── Eval Endpoint Extended Tests ───────────────────────────────────────────

// TestAPI_EvalCEL_WithData verifies CEL evaluation with data context.
// The data field is passed as the root variable "_" in the CEL environment.
func TestAPI_EvalCEL_WithData(t *testing.T) {
	e, ts := setupExpect(t)
	defer ts.Close()

	obj := e.POST("/v1/eval/cel").
		WithJSON(map[string]any{
			"expression": "_.x + _.y",
			"data":       map[string]any{"x": 10, "y": 20},
		}).
		Expect().
		Status(http.StatusOK).
		JSON().Object()

	obj.Value("result").IsEqual(30)
}

// TestAPI_EvalCEL_BoolExpression verifies CEL evaluation returning a boolean.
func TestAPI_EvalCEL_BoolExpression(t *testing.T) {
	e, ts := setupExpect(t)
	defer ts.Close()

	obj := e.POST("/v1/eval/cel").
		WithJSON(map[string]any{"expression": "1 > 0"}).
		Expect().
		Status(http.StatusOK).
		JSON().Object()

	obj.Value("result").IsEqual(true)
	obj.Value("type").String().NotEmpty()
}

// TestAPI_EvalCEL_ListExpression verifies CEL evaluation with lists.
func TestAPI_EvalCEL_ListExpression(t *testing.T) {
	e, ts := setupExpect(t)
	defer ts.Close()

	obj := e.POST("/v1/eval/cel").
		WithJSON(map[string]any{"expression": "[1, 2, 3].size()"}).
		Expect().
		Status(http.StatusOK).
		JSON().Object()

	obj.Value("result").IsEqual(3)
}

// TestAPI_EvalCEL_EmptyExpression verifies that an empty expression returns 400.
func TestAPI_EvalCEL_EmptyExpression(t *testing.T) {
	e, ts := setupExpect(t)
	defer ts.Close()

	e.POST("/v1/eval/cel").
		WithJSON(map[string]any{"expression": ""}).
		Expect().
		Status(http.StatusBadRequest)
}

// TestAPI_EvalCEL_MissingBody verifies that a missing body returns an error.
func TestAPI_EvalCEL_MissingBody(t *testing.T) {
	e, ts := setupExpect(t)
	defer ts.Close()

	e.POST("/v1/eval/cel").
		WithText("").
		Expect().
		Status(http.StatusBadRequest)
}

// TestAPI_EvalTemplate_InvalidSyntax verifies template evaluation rejects invalid templates.
func TestAPI_EvalTemplate_InvalidSyntax(t *testing.T) {
	e, ts := setupExpect(t)
	defer ts.Close()

	e.POST("/v1/eval/template").
		WithJSON(map[string]any{
			"template": "{{.name",
		}).
		Expect().
		Status(http.StatusBadRequest)
}

// TestAPI_EvalTemplate_EmptyTemplate verifies that an empty template returns 400.
func TestAPI_EvalTemplate_EmptyTemplate(t *testing.T) {
	e, ts := setupExpect(t)
	defer ts.Close()

	e.POST("/v1/eval/template").
		WithJSON(map[string]any{"template": ""}).
		Expect().
		Status(http.StatusBadRequest)
}

// TestAPI_EvalTemplate_NoData verifies template evaluation without data context.
func TestAPI_EvalTemplate_NoData(t *testing.T) {
	e, ts := setupExpect(t)
	defer ts.Close()

	obj := e.POST("/v1/eval/template").
		WithJSON(map[string]any{
			"template": "Hello, static!",
		}).
		Expect().
		Status(http.StatusOK).
		JSON().Object()

	obj.HasValue("output", "Hello, static!")
}

// TestAPI_EvalTemplate_CustomName verifies template with custom name field.
func TestAPI_EvalTemplate_CustomName(t *testing.T) {
	e, ts := setupExpect(t)
	defer ts.Close()

	obj := e.POST("/v1/eval/template").
		WithJSON(map[string]any{
			"template": "Greetings from {{.place}}",
			"data":     map[string]any{"place": "integration test"},
			"name":     "custom-tmpl",
		}).
		Expect().
		Status(http.StatusOK).
		JSON().Object()

	obj.HasValue("output", "Greetings from integration test")
}

// TestAPI_EvalTemplate_MissingKeyDefault verifies that missingKey=default renders
// missing keys as "<no value>" instead of returning an error.
func TestAPI_EvalTemplate_MissingKeyDefault(t *testing.T) {
	e, ts := setupExpect(t)
	defer ts.Close()

	obj := e.POST("/v1/eval/template").
		WithJSON(map[string]any{
			"template":   "Hello {{ .missing }}!",
			"missingKey": "default",
		}).
		Expect().
		Status(http.StatusOK).
		JSON().Object()

	obj.HasValue("output", "Hello <no value>!")
}

// TestAPI_EvalTemplate_MissingKeyError verifies that missing keys return a 400
// error by default (missingKey=error).
func TestAPI_EvalTemplate_MissingKeyError(t *testing.T) {
	e, ts := setupExpect(t)
	defer ts.Close()

	e.POST("/v1/eval/template").
		WithJSON(map[string]any{
			"template": "Hello {{ .missing }}!",
			"data":     map[string]any{},
		}).
		Expect().
		Status(http.StatusBadRequest)
}

// ─── Schema Endpoints ───────────────────────────────────────────────────────

// TestAPI_SchemaList verifies the schema list endpoint returns available schemas.
func TestAPI_SchemaList(t *testing.T) {
	e, ts := setupExpect(t)
	defer ts.Close()

	obj := e.GET("/v1/schemas").
		Expect().
		Status(http.StatusOK).
		JSON().Object()

	items := obj.Value("items").Array()
	items.Length().Ge(1)
	items.Value(0).Object().HasValue("name", "solution")

	obj.Value("pagination").Object().Value("total_items").Number().Ge(1)
}

// TestAPI_SchemaGet_Solution verifies getting the solution schema.
func TestAPI_SchemaGet_Solution(t *testing.T) {
	e, ts := setupExpect(t)
	defer ts.Close()

	obj := e.GET("/v1/schemas/solution").
		Expect().
		Status(http.StatusOK).
		JSON().Object()

	obj.HasValue("name", "solution")
	obj.Value("schema").NotNull()
}

// TestAPI_SchemaGet_NotFound verifies 404 for an unknown schema.
func TestAPI_SchemaGet_NotFound(t *testing.T) {
	e, ts := setupExpect(t)
	defer ts.Close()

	e.GET("/v1/schemas/nonexistent").
		Expect().
		Status(http.StatusNotFound)
}

// TestAPI_SchemaValidate_NullData verifies validation rejects null data.
func TestAPI_SchemaValidate_NullData(t *testing.T) {
	e, ts := setupExpect(t)
	defer ts.Close()

	e.POST("/v1/schemas/validate").
		WithJSON(map[string]any{
			"schema": "solution",
			"data":   nil,
		}).
		Expect().
		Status(http.StatusBadRequest)
}

// TestAPI_SchemaValidate_InvalidData verifies validation returns violations for bad data.
func TestAPI_SchemaValidate_InvalidData(t *testing.T) {
	e, ts := setupExpect(t)
	defer ts.Close()

	obj := e.POST("/v1/schemas/validate").
		WithJSON(map[string]any{
			"schema": "solution",
			"data":   map[string]any{"foo": "bar"},
		}).
		Expect().
		Status(http.StatusOK).
		JSON().Object()

	obj.Value("valid").Boolean().IsFalse()
	obj.Value("violations").Array().NotEmpty()
}

// TestAPI_SchemaValidate_ValidData verifies validation accepts a minimal valid solution.
func TestAPI_SchemaValidate_ValidData(t *testing.T) {
	e, ts := setupExpect(t)
	defer ts.Close()

	obj := e.POST("/v1/schemas/validate").
		WithJSON(map[string]any{
			"schema": "solution",
			"data": map[string]any{
				"apiVersion": "scafctl.io/v1",
				"kind":       "Solution",
				"metadata": map[string]any{
					"name":    "test-solution",
					"version": "1.0.0",
				},
			},
		}).
		Expect().
		Status(http.StatusOK).
		JSON().Object()

	obj.Value("valid").Boolean().IsTrue()
}

// ─── Catalog Endpoints ──────────────────────────────────────────────────────

// TestAPI_CatalogList verifies the catalog list endpoint.
func TestAPI_CatalogList(t *testing.T) {
	e, ts := setupExpect(t)
	defer ts.Close()

	obj := e.GET("/v1/catalogs").
		Expect().
		Status(http.StatusOK).
		JSON().Object()

	obj.ContainsKey("items")
	obj.Value("pagination").Object().ContainsKey("total_items")
}

// TestAPI_CatalogList_WithPagination verifies catalog list with pagination.
func TestAPI_CatalogList_WithPagination(t *testing.T) {
	e, ts := setupExpect(t)
	defer ts.Close()

	obj := e.GET("/v1/catalogs").
		WithQuery("page", 1).
		WithQuery("per_page", 5).
		Expect().
		Status(http.StatusOK).
		JSON().Object()

	pag := obj.Value("pagination").Object()
	pag.Value("page").Number().IsEqual(1)
	pag.Value("per_page").Number().IsEqual(5)
}

// TestAPI_CatalogDetail_NotFound verifies 404 for a nonexistent catalog.
func TestAPI_CatalogDetail_NotFound(t *testing.T) {
	e, ts := setupExpect(t)
	defer ts.Close()

	e.GET("/v1/catalogs/nonexistent-catalog").
		Expect().
		Status(http.StatusNotFound)
}

// TestAPI_CatalogList_InvalidFilter verifies that an invalid CEL filter
// returns 200 with empty items when the catalog list is empty (filter not evaluated).
func TestAPI_CatalogList_InvalidFilter(t *testing.T) {
	e, ts := setupExpect(t)
	defer ts.Close()

	// With no catalogs configured, the filter is never evaluated.
	e.GET("/v1/catalogs").
		WithQuery("filter", "!!!bad-cel").
		Expect().
		Status(http.StatusOK)
}

// ─── Snapshot Endpoints ─────────────────────────────────────────────────────

// TestAPI_SnapshotList verifies the snapshot list endpoint.
func TestAPI_SnapshotList(t *testing.T) {
	e, ts := setupExpect(t)
	defer ts.Close()

	obj := e.GET("/v1/snapshots").
		Expect().
		Status(http.StatusOK).
		JSON().Object()

	obj.ContainsKey("items")
	obj.Value("pagination").Object().ContainsKey("total_items")
}

// TestAPI_SnapshotDetail_NotFound verifies 404 for a nonexistent snapshot.
func TestAPI_SnapshotDetail_NotFound(t *testing.T) {
	e, ts := setupExpect(t)
	defer ts.Close()

	e.GET("/v1/snapshots/nonexistent-snap").
		Expect().
		Status(http.StatusNotFound)
}

// ─── Explain & Diff Endpoints ───────────────────────────────────────────────

// TestAPI_Explain_ValidSolution verifies the explain endpoint with a minimal solution.
func TestAPI_Explain_ValidSolution(t *testing.T) {
	e, ts := setupExpect(t)
	defer ts.Close()

	solutionYAML := `
apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: test-explain
  version: 1.0.0
  description: A test solution
  tags:
    - test
    - integration
spec:
  resolvers:
    myResolver:
      provider: write-new
      with:
        path: /tmp/test.txt
        content: hello
`

	obj := e.POST("/v1/explain").
		WithJSON(map[string]any{"solution": solutionYAML}).
		Expect().
		Status(http.StatusOK).
		JSON().Object()

	obj.HasValue("name", "test-explain")
	obj.Value("description").String().IsEqual("A test solution")
	obj.Value("resolverCount").Number().IsEqual(1)
	obj.Value("resolvers").Array().ContainsAny("myResolver")
	obj.Value("tags").Array().ContainsAny("test", "integration")
}

// TestAPI_Explain_EmptySolution verifies explain rejects an empty solution string.
func TestAPI_Explain_EmptySolution(t *testing.T) {
	e, ts := setupExpect(t)
	defer ts.Close()

	e.POST("/v1/explain").
		WithJSON(map[string]any{"solution": ""}).
		Expect().
		Status(http.StatusBadRequest)
}

// TestAPI_Explain_InvalidYAML verifies explain rejects malformed YAML.
func TestAPI_Explain_InvalidYAML(t *testing.T) {
	e, ts := setupExpect(t)
	defer ts.Close()

	e.POST("/v1/explain").
		WithJSON(map[string]any{"solution": "{{not valid yaml}}"}).
		Expect().
		Status(http.StatusBadRequest)
}

// TestAPI_Diff_ValidSolutions verifies the diff endpoint with two different solutions.
func TestAPI_Diff_ValidSolutions(t *testing.T) {
	e, ts := setupExpect(t)
	defer ts.Close()

	solA := `
apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: sol-a
  version: 1.0.0
  description: First solution
`
	solB := `
apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: sol-b
  version: 2.0.0
  description: Second solution
`

	obj := e.POST("/v1/diff").
		WithJSON(map[string]any{"solutionA": solA, "solutionB": solB}).
		Expect().
		Status(http.StatusOK).
		JSON().Object()

	obj.Value("changes").Array()
	summary := obj.Value("summary").Object()
	summary.ContainsKey("total")
	summary.ContainsKey("added")
	summary.ContainsKey("removed")
	summary.ContainsKey("changed")
}

// TestAPI_Diff_IdenticalSolutions verifies diff returns no changes for identical solutions.
func TestAPI_Diff_IdenticalSolutions(t *testing.T) {
	e, ts := setupExpect(t)
	defer ts.Close()

	sol := `
apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: same-sol
  version: 1.0.0
`

	obj := e.POST("/v1/diff").
		WithJSON(map[string]any{"solutionA": sol, "solutionB": sol}).
		Expect().
		Status(http.StatusOK).
		JSON().Object()

	obj.Value("summary").Object().Value("total").Number().IsEqual(0)
}

// TestAPI_Diff_MissingSolutionA verifies diff rejects when solutionA is empty.
func TestAPI_Diff_MissingSolutionA(t *testing.T) {
	e, ts := setupExpect(t)
	defer ts.Close()

	e.POST("/v1/diff").
		WithJSON(map[string]any{
			"solutionA": "",
			"solutionB": "apiVersion: scafctl.io/v1\nkind: Solution\nmetadata:\n  name: x\n  version: 1.0.0",
		}).
		Expect().
		Status(http.StatusBadRequest)
}

// TestAPI_Diff_MissingSolutionB verifies diff rejects when solutionB is empty.
func TestAPI_Diff_MissingSolutionB(t *testing.T) {
	e, ts := setupExpect(t)
	defer ts.Close()

	e.POST("/v1/diff").
		WithJSON(map[string]any{
			"solutionA": "apiVersion: scafctl.io/v1\nkind: Solution\nmetadata:\n  name: x\n  version: 1.0.0",
			"solutionB": "",
		}).
		Expect().
		Status(http.StatusBadRequest)
}

// TestAPI_Diff_InvalidYAML verifies diff rejects malformed YAML.
func TestAPI_Diff_InvalidYAML(t *testing.T) {
	e, ts := setupExpect(t)
	defer ts.Close()

	e.POST("/v1/diff").
		WithJSON(map[string]any{
			"solutionA": "{{bad yaml}}",
			"solutionB": "apiVersion: scafctl.io/v1\nkind: Solution\nmetadata:\n  name: x\n  version: 1.0.0",
		}).
		Expect().
		Status(http.StatusBadRequest)
}

// ─── Admin Endpoints ────────────────────────────────────────────────────────

// TestAPI_AdminReloadConfig verifies the admin reload-config endpoint returns 501 (not yet implemented).
func TestAPI_AdminReloadConfig(t *testing.T) {
	e, ts := setupExpect(t)
	defer ts.Close()

	e.POST("/v1/admin/reload-config").
		Expect().
		Status(http.StatusNotImplemented)
}

// TestAPI_AdminClearCache verifies the admin clear-cache endpoint returns 501 (not yet implemented).
func TestAPI_AdminClearCache(t *testing.T) {
	e, ts := setupExpect(t)
	defer ts.Close()

	e.POST("/v1/admin/clear-cache").
		Expect().
		Status(http.StatusNotImplemented)
}

// TestAPI_AdminInfo_ResponseFields verifies all fields in admin info response.
func TestAPI_AdminInfo_ResponseFields(t *testing.T) {
	e, ts := setupExpect(t)
	defer ts.Close()

	obj := e.GET("/v1/admin/info").
		Expect().
		Status(http.StatusOK).
		JSON().Object()

	obj.Value("version").String().NotEmpty()
	obj.Value("uptime").String().NotEmpty()
	obj.Value("startTime").String().NotEmpty()
	obj.Value("providers").Number().Ge(0)
}

// ─── Settings Endpoint ──────────────────────────────────────────────────────

// TestAPI_SettingsEndpoint verifies the settings endpoint returns runtime settings.
func TestAPI_SettingsEndpoint(t *testing.T) {
	e, ts := setupExpect(t)
	defer ts.Close()

	obj := e.GET("/v1/settings").
		Expect().
		Status(http.StatusOK).
		JSON().Object()

	obj.ContainsKey("noColor")
	obj.ContainsKey("quiet")
}

// ─── Error Response Structure ───────────────────────────────────────────────

// TestAPI_ErrorResponse_StructureOnNotFound verifies JSON error responses follow
// the standard RFC 7807 problem+json format.
func TestAPI_ErrorResponse_StructureOnNotFound(t *testing.T) {
	ts := setupTestServer(t)
	defer ts.Close()

	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, ts.URL+"/nonexistent-path", nil)
	require.NoError(t, err)

	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()

	assert.Equal(t, http.StatusNotFound, resp.StatusCode)
	assert.Equal(t, "application/problem+json", resp.Header.Get("Content-Type"))

	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	bodyStr := string(body)
	assert.Contains(t, bodyStr, `"status":404`)
	assert.Contains(t, bodyStr, `"title"`)
	assert.Contains(t, bodyStr, `"detail"`)
}

// TestAPI_ErrorResponse_StructureOnMethodNotAllowed verifies 405 responses.
func TestAPI_ErrorResponse_StructureOnMethodNotAllowed(t *testing.T) {
	ts := setupTestServer(t)
	defer ts.Close()

	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, ts.URL+"/health", nil)
	require.NoError(t, err)

	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()

	assert.Equal(t, http.StatusMethodNotAllowed, resp.StatusCode)
	assert.Equal(t, "application/problem+json", resp.Header.Get("Content-Type"))

	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	bodyStr := string(body)
	assert.Contains(t, bodyStr, `"status":405`)
	assert.Contains(t, bodyStr, `"title"`)
}

// TestAPI_ErrorResponse_StructureOnBadRequest verifies 400 error structure.
func TestAPI_ErrorResponse_StructureOnBadRequest(t *testing.T) {
	ts := setupTestServer(t)
	defer ts.Close()

	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, ts.URL+"/v1/eval/cel",
		strings.NewReader(`{"expression":"???invalid"}`))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")

	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()

	assert.Equal(t, http.StatusBadRequest, resp.StatusCode)
	assert.Equal(t, "application/problem+json", resp.Header.Get("Content-Type"))

	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	bodyStr := string(body)
	assert.Contains(t, bodyStr, `"status":400`)
	assert.Contains(t, bodyStr, `"title"`)
	assert.Contains(t, bodyStr, `"detail"`)
}

// ─── Security Headers ───────────────────────────────────────────────────────

// TestAPI_SecurityHeaders verifies that security headers are set on versioned endpoints.
// The makeVersionedOnly middleware wrapper ensures headers are applied for /v1/* paths.
func TestAPI_SecurityHeaders(t *testing.T) {
	ts := setupTestServer(t)
	defer ts.Close()

	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, ts.URL+"/v1/admin/info", nil)
	require.NoError(t, err)

	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()

	assert.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Equal(t, "nosniff", resp.Header.Get("X-Content-Type-Options"))
	assert.Equal(t, "DENY", resp.Header.Get("X-Frame-Options"))
	assert.NotEmpty(t, resp.Header.Get("Content-Security-Policy"))
}

// TestAPI_SecurityHeaders_NoHSTS_WhenTLSDisabled verifies HSTS is NOT set when TLS is off.
func TestAPI_SecurityHeaders_NoHSTS_WhenTLSDisabled(t *testing.T) {
	ts := setupTestServer(t)
	defer ts.Close()

	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, ts.URL+"/v1/admin/info", nil)
	require.NoError(t, err)

	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()

	// TLS is not enabled in test server, so HSTS should be absent.
	assert.Empty(t, resp.Header.Get("Strict-Transport-Security"))
}

// ─── CORS Configuration ─────────────────────────────────────────────────────

// setupTestServerWithCORS creates a test server with CORS enabled.
func setupTestServerWithCORS(t *testing.T) *httptest.Server {
	t.Helper()

	cfg := &config.Config{
		HTTPClient: loopbackHTTPClientConfig(),
		APIServer: config.APIServerConfig{
			APIVersion: settings.DefaultAPIVersion,
			CORS: config.APICORSConfig{
				Enabled:        true,
				AllowedOrigins: []string{"https://example.com"},
				AllowedMethods: []string{"GET", "POST", "OPTIONS"},
				AllowedHeaders: []string{"Content-Type", "Authorization"},
				MaxAge:         3600,
			},
		},
	}

	srv, err := api.NewServer(
		api.WithServerConfig(cfg),
		api.WithServerVersion("test-cors"),
	)
	require.NoError(t, err)

	apiRouter, err := api.SetupMiddleware(t.Context(), srv.Router(), &cfg.APIServer, logr.Discard())
	require.NoError(t, err)
	srv.SetAPIRouter(apiRouter)
	srv.InitAPI()

	hctx := srv.HandlerCtx()
	endpoints.RegisterAll(srv.API(), srv.Router(), hctx)

	return httptest.NewServer(srv.Router())
}

// TestAPI_CORS_PreflightRequest verifies that CORS middleware sets Allow-Origin for permitted origins.
// The makeVersionedOnly wrapper ensures CORS middleware runs for /v1/* requests.
func TestAPI_CORS_PreflightRequest(t *testing.T) {
	ts := setupTestServerWithCORS(t)
	defer ts.Close()

	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, ts.URL+"/v1/admin/info", nil)
	require.NoError(t, err)
	req.Header.Set("Origin", "https://example.com")

	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()

	assert.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Equal(t, "https://example.com", resp.Header.Get("Access-Control-Allow-Origin"))
}

// TestAPI_CORS_ServerRespondsDespiteDisallowedOrigin verifies that the server still
// returns a response for requests from unlisted origins. CORS does not block the
// server-side response; the browser enforces the policy via the absence of
// Access-Control-Allow-Origin on the response.
func TestAPI_CORS_ServerRespondsDespiteDisallowedOrigin(t *testing.T) {
	ts := setupTestServerWithCORS(t)
	defer ts.Close()

	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, ts.URL+"/v1/admin/info", nil)
	require.NoError(t, err)
	req.Header.Set("Origin", "https://evil.com")

	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()

	// Server responds successfully; browser-enforced CORS blocks client-side access.
	assert.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Empty(t, resp.Header.Get("Access-Control-Allow-Origin"))
}

// ─── Health Endpoint Deep Tests ─────────────────────────────────────────────

// TestAPI_HealthEndpoint_Components verifies health endpoint includes provider component status.
func TestAPI_HealthEndpoint_Components(t *testing.T) {
	e, ts := setupExpect(t)
	defer ts.Close()

	obj := e.GET("/health").
		Expect().
		Status(http.StatusOK).
		JSON().Object()

	components := obj.Value("components").Array()
	components.Length().Ge(1)

	// The first component should be "providers"
	components.Value(0).Object().Value("name").String().IsEqual("providers")
	components.Value(0).Object().Value("status").String().NotEmpty()
}

// TestAPI_RootEndpoint_Links verifies the root endpoint returns expected links.
func TestAPI_RootEndpoint_Links(t *testing.T) {
	e, ts := setupExpect(t)
	defer ts.Close()

	obj := e.GET("/").
		Expect().
		Status(http.StatusOK).
		JSON().Object()

	links := obj.Value("links").Array()
	links.Length().Ge(3)

	// Collect all link rels
	rels := make([]string, 0, int(links.Length().Raw()))
	for i := range links.Iter() {
		rels = append(rels, links.Value(i).Object().Value("rel").String().Raw())
	}
	assert.Contains(t, rels, "health")
	assert.Contains(t, rels, "providers")
	assert.Contains(t, rels, "catalogs")
}

// ─── Readiness During Shutdown ──────────────────────────────────────────────

// setupTestServerWithShutdown creates a test server in shutting-down state.
func setupTestServerWithShutdown(t *testing.T) *httptest.Server {
	t.Helper()

	cfg := &config.Config{
		HTTPClient: loopbackHTTPClientConfig(),
		APIServer: config.APIServerConfig{
			APIVersion: settings.DefaultAPIVersion,
		},
	}

	srv, err := api.NewServer(
		api.WithServerConfig(cfg),
		api.WithServerVersion("test-shutdown"),
	)
	require.NoError(t, err)

	apiRouter, err := api.SetupMiddleware(t.Context(), srv.Router(), &cfg.APIServer, logr.Discard())
	require.NoError(t, err)
	srv.SetAPIRouter(apiRouter)
	srv.InitAPI()

	hctx := srv.HandlerCtx()
	// Signal shutdown
	atomic.StoreInt32(hctx.IsShuttingDown, 1)

	endpoints.RegisterAll(srv.API(), srv.Router(), hctx)

	return httptest.NewServer(srv.Router())
}

// TestAPI_ReadinessProbe_DuringShutdown verifies readiness returns 503 during shutdown.
func TestAPI_ReadinessProbe_DuringShutdown(t *testing.T) {
	ts := setupTestServerWithShutdown(t)
	defer ts.Close()

	e := httpexpect.Default(t, ts.URL)

	e.GET("/health/ready").
		Expect().
		Status(http.StatusServiceUnavailable)
}

// TestAPI_HealthStatus_DuringShutdown verifies health reports shutting_down status.
func TestAPI_HealthStatus_DuringShutdown(t *testing.T) {
	ts := setupTestServerWithShutdown(t)
	defer ts.Close()

	e := httpexpect.Default(t, ts.URL)

	obj := e.GET("/health").
		Expect().
		Status(http.StatusOK).
		JSON().Object()

	obj.HasValue("status", "shutting_down")
}

// TestAPI_LivenessProbe_DuringShutdown verifies liveness still returns 200 during shutdown.
func TestAPI_LivenessProbe_DuringShutdown(t *testing.T) {
	ts := setupTestServerWithShutdown(t)
	defer ts.Close()

	e := httpexpect.Default(t, ts.URL)

	e.GET("/health/live").
		Expect().
		Status(http.StatusOK).
		JSON().Object().
		HasValue("status", "ok")
}

// ─── Content-Type Validation ────────────────────────────────────────────────

// TestAPI_PostEndpoints_RequireJSON verifies POST endpoints reject non-JSON content.
func TestAPI_PostEndpoints_RequireJSON(t *testing.T) {
	ts := setupTestServer(t)
	defer ts.Close()

	paths := []struct {
		name string
		path string
	}{
		{"eval/cel", "/v1/eval/cel"},
		{"eval/template", "/v1/eval/template"},
		{"explain", "/v1/explain"},
		{"diff", "/v1/diff"},
		{"schemas/validate", "/v1/schemas/validate"},
		{"solutions/run", "/v1/solutions/run"},
		{"solutions/render", "/v1/solutions/render"},
		{"solutions/test", "/v1/solutions/test"},
		{"solutions/lint", "/v1/solutions/lint"},
		{"solutions/inspect", "/v1/solutions/inspect"},
		{"solutions/dryrun", "/v1/solutions/dryrun"},
	}

	for _, tt := range paths {
		t.Run(tt.name, func(t *testing.T) {
			req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, ts.URL+tt.path, strings.NewReader("not json"))
			require.NoError(t, err)
			req.Header.Set("Content-Type", "text/plain")

			resp, err := http.DefaultClient.Do(req)
			require.NoError(t, err)
			defer resp.Body.Close()

			// Huma rejects non-JSON content types with 4xx
			assert.True(t, resp.StatusCode >= 400 && resp.StatusCode < 500,
				"expected 4xx for non-JSON content on %s, got %d", tt.path, resp.StatusCode)
		})
	}
}

// ─── Method Not Allowed for All Endpoints ───────────────────────────────────

// TestAPI_MethodNotAllowed_GETEndpoints verifies POST on GET-only endpoints
// returns an error. Chi root-level routes return 405, while Huma-registered
// routes on the API sub-router return 404 for unregistered method+path combos.
func TestAPI_MethodNotAllowed_GETEndpoints(t *testing.T) {
	ts := setupTestServer(t)
	defer ts.Close()

	tests := []struct {
		path string
		// Health endpoints are on root chi router → 405; API endpoints on Huma sub-router → 405 or 404
		expectedStatus int
	}{
		{"/health", http.StatusMethodNotAllowed},
		{"/health/live", http.StatusMethodNotAllowed},
		{"/health/ready", http.StatusMethodNotAllowed},
	}

	for _, tt := range tests {
		t.Run(tt.path, func(t *testing.T) {
			req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, ts.URL+tt.path, nil)
			require.NoError(t, err)

			resp, err := http.DefaultClient.Do(req)
			require.NoError(t, err)
			defer resp.Body.Close()

			assert.Equal(t, tt.expectedStatus, resp.StatusCode)
		})
	}
}

// TestAPI_MethodNotAllowed_POSTEndpoints verifies GET on POST-only endpoints
// returns an error (4xx). Huma sub-router returns 404 or 405 depending on routing.
func TestAPI_MethodNotAllowed_POSTEndpoints(t *testing.T) {
	ts := setupTestServer(t)
	defer ts.Close()

	postOnlyEndpoints := []string{
		"/v1/eval/cel",
		"/v1/eval/template",
		"/v1/explain",
		"/v1/diff",
		"/v1/schemas/validate",
		"/v1/admin/reload-config",
		"/v1/admin/clear-cache",
		"/v1/solutions/run",
		"/v1/solutions/render",
		"/v1/solutions/test",
		"/v1/solutions/lint",
		"/v1/solutions/inspect",
		"/v1/solutions/dryrun",
		"/v1/catalogs/sync",
	}

	for _, ep := range postOnlyEndpoints {
		t.Run(ep, func(t *testing.T) {
			req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, ts.URL+ep, nil)
			require.NoError(t, err)

			resp, err := http.DefaultClient.Do(req)
			require.NoError(t, err)
			defer resp.Body.Close()

			// Huma returns 404 or 405 for wrong method on API sub-router
			assert.True(t, resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusMethodNotAllowed,
				"expected 404 or 405 for GET on %s, got %d", ep, resp.StatusCode)
		})
	}
}

// ─── OpenAPI Endpoint Deep Tests ────────────────────────────────────────────

// TestAPI_OpenAPIEndpoint_ContainsPaths verifies OpenAPI spec includes expected paths.
func TestAPI_OpenAPIEndpoint_ContainsPaths(t *testing.T) {
	e, ts := setupExpect(t)
	defer ts.Close()

	body := e.GET("/v1/openapi.json").
		Expect().
		Status(http.StatusOK).
		Body().Raw()

	expectedPaths := []string{
		"/v1/providers",
		"/v1/eval/cel",
		"/v1/eval/template",
		"/v1/schemas",
		"/v1/catalogs",
		"/v1/explain",
		"/v1/diff",
		"/v1/admin/info",
		"/v1/snapshots",
		"/v1/config",
		"/v1/settings",
		"/v1/solutions/run",
		"/v1/solutions/render",
		"/v1/solutions/lint",
		"/v1/solutions/inspect",
		"/v1/solutions/test",
		"/v1/solutions/dryrun",
		"/v1/catalogs/sync",
		"/health",
	}

	for _, p := range expectedPaths {
		assert.Contains(t, body, p, "OpenAPI spec should contain path %s", p)
	}
}

// TestAPI_OpenAPIEndpoint_Info verifies the OpenAPI spec info section.
func TestAPI_OpenAPIEndpoint_Info(t *testing.T) {
	e, ts := setupExpect(t)
	defer ts.Close()

	body := e.GET("/v1/openapi.json").
		Expect().
		Status(http.StatusOK).
		Body().Raw()

	assert.Contains(t, body, `"openapi"`)
	assert.Contains(t, body, `"3.`)
	assert.Contains(t, body, `"scafctl API"`)
}

// ─── Config Endpoint ────────────────────────────────────────────────────────

// TestAPI_ConfigEndpoint_ResponseStructure verifies config response has expected sections.
func TestAPI_ConfigEndpoint_ResponseStructure(t *testing.T) {
	e, ts := setupExpect(t)
	defer ts.Close()

	obj := e.GET("/v1/config").
		Expect().
		Status(http.StatusOK).
		JSON().Object()

	obj.ContainsKey("apiServer")
}

// ─── Concurrent Request Stress Test ─────────────────────────────────────────

// TestAPI_ConcurrentRequests_MixedEndpoints verifies the server handles concurrent
// requests to different endpoints.
func TestAPI_ConcurrentRequests_MixedEndpoints(t *testing.T) {
	ts := setupTestServer(t)
	defer ts.Close()

	type req struct {
		method string
		path   string
		body   string
	}

	requests := []req{
		{http.MethodGet, "/health", ""},
		{http.MethodGet, "/health/live", ""},
		{http.MethodGet, "/health/ready", ""},
		{http.MethodGet, "/v1/providers", ""},
		{http.MethodGet, "/v1/schemas", ""},
		{http.MethodGet, "/v1/catalogs", ""},
		{http.MethodGet, "/v1/config", ""},
		{http.MethodGet, "/v1/admin/info", ""},
		{http.MethodPost, "/v1/eval/cel", `{"expression":"1+1"}`},
		{http.MethodPost, "/v1/eval/template", `{"template":"hello"}`},
	}

	const concurrentPerEndpoint = 5
	totalReqs := len(requests) * concurrentPerEndpoint
	results := make(chan int, totalReqs)

	for _, r := range requests {
		for range concurrentPerEndpoint {
			go func(r req) {
				var body *strings.Reader
				if r.body != "" {
					body = strings.NewReader(r.body)
				} else {
					body = strings.NewReader("")
				}
				httpReq, err := http.NewRequestWithContext(context.Background(), r.method, ts.URL+r.path, body)
				if err != nil {
					results <- 0
					return
				}
				if r.body != "" {
					httpReq.Header.Set("Content-Type", "application/json")
				}
				resp, err := http.DefaultClient.Do(httpReq)
				if err != nil {
					results <- 0
					return
				}
				defer resp.Body.Close()
				results <- resp.StatusCode
			}(r)
		}
	}

	for range totalReqs {
		status := <-results
		assert.True(t, status >= 200 && status < 500,
			"expected successful status code, got %d", status)
	}
}

// ─── Metrics Endpoint ───────────────────────────────────────────────────────

// TestAPI_MetricsEndpoint_ContainsGoMetrics verifies Prometheus output has Go runtime metrics.
func TestAPI_MetricsEndpoint_ContainsGoMetrics(t *testing.T) {
	e, ts := setupExpect(t)
	defer ts.Close()

	body := e.GET("/metrics").
		Expect().
		Status(http.StatusOK).
		Body().Raw()

	assert.Contains(t, body, "go_goroutines")
	assert.Contains(t, body, "go_memstats")
}

// ─── Benchmark Tests ────────────────────────────────────────────────────────

// BenchmarkAPI_HealthLive benchmarks the liveness probe endpoint.
func BenchmarkAPI_HealthLive(b *testing.B) {
	ts := setupTestServer(b)
	defer ts.Close()

	client := &http.Client{}

	b.ResetTimer()
	for b.Loop() {
		req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, ts.URL+"/health/live", nil)
		if err != nil {
			b.Fatal(err)
		}
		resp, err := client.Do(req)
		if err != nil {
			b.Fatal(err)
		}
		resp.Body.Close()
	}
}

// BenchmarkAPI_ProvidersGet benchmarks the provider list endpoint.
func BenchmarkAPI_ProvidersGet(b *testing.B) {
	ts := setupTestServer(b)
	defer ts.Close()

	client := &http.Client{}

	b.ResetTimer()
	for b.Loop() {
		req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, ts.URL+"/v1/providers", nil)
		if err != nil {
			b.Fatal(err)
		}
		resp, err := client.Do(req)
		if err != nil {
			b.Fatal(err)
		}
		resp.Body.Close()
	}
}

// BenchmarkAPI_EvalCEL benchmarks the CEL evaluation endpoint.
func BenchmarkAPI_EvalCEL(b *testing.B) {
	ts := setupTestServer(b)
	defer ts.Close()

	client := &http.Client{}

	b.ResetTimer()
	for b.Loop() {
		body := strings.NewReader(`{"expression":"1+2"}`)
		req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, ts.URL+"/v1/eval/cel", body)
		if err != nil {
			b.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		resp, err := client.Do(req)
		if err != nil {
			b.Fatal(err)
		}
		resp.Body.Close()
	}
}

// ─── Solution Run/Render/Test Endpoints ─────────────────────────────────────

// TestAPI_SolutionRun_MissingPath verifies run endpoint rejects missing path.
func TestAPI_SolutionRun_MissingPath(t *testing.T) {
	e, ts := setupExpect(t)
	defer ts.Close()

	e.POST("/v1/solutions/run").
		WithJSON(map[string]any{}).
		Expect().
		Status(http.StatusUnprocessableEntity)
}

// TestAPI_SolutionRun_InvalidPath verifies run endpoint rejects invalid path.
func TestAPI_SolutionRun_InvalidPath(t *testing.T) {
	e, ts := setupExpect(t)
	defer ts.Close()

	e.POST("/v1/solutions/run").
		WithJSON(map[string]any{"path": "/nonexistent/solution.yaml"}).
		Expect().
		Status(http.StatusBadRequest)
}

// TestAPI_SolutionRender_MissingPath verifies render endpoint rejects missing path.
func TestAPI_SolutionRender_MissingPath(t *testing.T) {
	e, ts := setupExpect(t)
	defer ts.Close()

	e.POST("/v1/solutions/render").
		WithJSON(map[string]any{}).
		Expect().
		Status(http.StatusUnprocessableEntity)
}

// TestAPI_SolutionRender_InvalidPath verifies render endpoint rejects invalid path.
func TestAPI_SolutionRender_InvalidPath(t *testing.T) {
	e, ts := setupExpect(t)
	defer ts.Close()

	e.POST("/v1/solutions/render").
		WithJSON(map[string]any{"path": "/nonexistent/solution.yaml"}).
		Expect().
		Status(http.StatusBadRequest)
}

type mockPluginPool struct{}

func (m *mockPluginPool) EnsureAndAcquire(_ context.Context, deps []solution.PluginDependency) (*plugin.Acquisition, error) {
	return plugin.NewAcquisition(deps, nil), nil
}

func (m *mockPluginPool) Shutdown() {
}

// TestAPI_SolutionRender_Calls exercises the spec.calls (parameterized calls)
// feature end-to-end through the render endpoint. It confirms that call
// definitions invoked from resolve steps bind their arguments -- defaults,
// call-site overrides, and resolver-sourced values -- and expose them to the
// underlying provider via the args namespace (_.args.x).
func TestAPI_SolutionRender_Calls(t *testing.T) {
	cfg := &config.Config{
		HTTPClient: loopbackHTTPClientConfig(),
		APIServer: config.APIServerConfig{
			APIVersion: settings.DefaultAPIVersion,
		},
	}

	reg := provider.NewRegistry()
	require.NoError(t, reg.Register(celprovider.NewCelProvider()))
	require.NoError(t, reg.Register(staticprovider.New()))

	srv, err := api.NewServer(
		api.WithServerConfig(cfg),
		api.WithServerVersion("test-dev"),
		api.WithServerRegistry(reg),
		api.WithServerCompositeRegistry(provider.NewCompositeRegistryFromBase(reg)),
		api.WithServerPluginPool(&mockPluginPool{}),
	)
	require.NoError(t, err)

	apiRouter, err := api.SetupMiddleware(t.Context(), srv.Router(), &cfg.APIServer, logr.Discard())
	require.NoError(t, err)
	srv.SetAPIRouter(apiRouter)
	srv.InitAPI()
	endpoints.RegisterAll(srv.API(), srv.Router(), srv.HandlerCtx())

	ts := httptest.NewServer(srv.Router())
	defer ts.Close()
	e := httpexpect.Default(t, ts.URL)

	content := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: api-calls-test
  version: 1.0.0
  description: Calls feature exercised over the API render endpoint
spec:
  calls:
    greet:
      provider: cel
      args:
        salutation:
          type: string
          default: Hello
        name:
          type: string
          required: true
      inputs:
        expression: '_.args.salutation + ", " + _.args.name + "!"'
  resolvers:
    english:
      type: string
      resolve:
        with:
          - call: greet
            args:
              name: World
    spanish:
      type: string
      resolve:
        with:
          - call: greet
            args:
              salutation: Hola
              name: Mundo
    requestor:
      type: string
      resolve:
        with:
          - provider: static
            inputs:
              value: Ada
    personalized:
      type: string
      resolve:
        with:
          - call: greet
            args:
              salutation: Hey
              name:
                expr: _.requestor
`

	solServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/x-yaml")
		_, _ = w.Write([]byte(content))
	}))
	defer solServer.Close()

	obj := e.POST("/v1/solutions/render").
		WithJSON(map[string]any{"path": solServer.URL + "/solution.yaml", "lockMode": "bestEffort"}).
		Expect().
		Status(http.StatusOK).
		JSON().Object()

	data := obj.Value("resolverData").Object()
	data.HasValue("english", "Hello, World!")  // default salutation applied
	data.HasValue("spanish", "Hola, Mundo!")   // call-site override
	data.HasValue("requestor", "Ada")          // base value for the ref below
	data.HasValue("personalized", "Hey, Ada!") // arg sourced from a resolver ref
}

// TestAPI_DeferredValidation exercises the two-phase (deferred cross-resolver)
// validation feature over the API. Two resolvers validate against each other --
// one via a value reference (_.backupRegion) and one via a message-only
// reference ({{ .region }}). Before two-phase validation these mutual
// references formed a false ordering cycle. The render endpoint must now load
// and resolve them cleanly, and the lint endpoint must NOT report a
// resolver-cycle while still surfacing the informational
// deferred-validation-not-fail-fast advisory.
func TestAPI_DeferredValidation(t *testing.T) {
	cfg := &config.Config{
		HTTPClient: loopbackHTTPClientConfig(),
		APIServer: config.APIServerConfig{
			APIVersion: settings.DefaultAPIVersion,
		},
	}

	reg := provider.NewRegistry()
	require.NoError(t, reg.Register(staticprovider.New()))
	require.NoError(t, reg.Register(validationprovider.NewValidationProvider()))

	srv, err := api.NewServer(
		api.WithServerConfig(cfg),
		api.WithServerVersion("test-dev"),
		api.WithServerRegistry(reg),
		api.WithServerCompositeRegistry(provider.NewCompositeRegistryFromBase(reg)),
		api.WithServerPluginPool(&mockPluginPool{}),
	)
	require.NoError(t, err)

	apiRouter, err := api.SetupMiddleware(t.Context(), srv.Router(), &cfg.APIServer, logr.Discard())
	require.NoError(t, err)
	srv.SetAPIRouter(apiRouter)
	srv.InitAPI()
	endpoints.RegisterAll(srv.API(), srv.Router(), srv.HandlerCtx())

	ts := httptest.NewServer(srv.Router())
	defer ts.Close()
	e := httpexpect.Default(t, ts.URL)

	content := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: api-deferred-validation-test
  version: 1.0.0
  description: Two-phase cross-resolver validation exercised over the API
spec:
  resolvers:
    region:
      description: Primary deployment region
      resolve:
        with:
          - provider: static
            inputs:
              value: us-east1
      validate:
        with:
          # DEFERRED: references _.backupRegion -> runs after all resolvers.
          - provider: validation
            inputs:
              expression: "_.region != _.backupRegion"
              message: "tmpl: region must differ from backupRegion (both were {{ .region }})"
    backupRegion:
      description: Backup deployment region (message-only cross-reference)
      resolve:
        with:
          - provider: static
            inputs:
              value: us-west1
      validate:
        with:
          # DEFERRED via message-only reference to _.region.
          - provider: validation
            inputs:
              expression: "__self != ''"
              message: "tmpl: backupRegion must differ from region {{ .region }}"
`

	solServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/x-yaml")
		_, _ = w.Write([]byte(content))
	}))
	defer solServer.Close()
	solURL := solServer.URL + "/solution.yaml"

	// Render: mutual cross-resolver validation loads without a cycle error and
	// deferred rules pass because the regions differ.
	renderObj := e.POST("/v1/solutions/render").
		WithJSON(map[string]any{"path": solURL, "lockMode": "bestEffort"}).
		Expect().
		Status(http.StatusOK).
		JSON().Object()

	data := renderObj.Value("resolverData").Object()
	data.HasValue("region", "us-east1")
	data.HasValue("backupRegion", "us-west1")

	// Lint: cross-resolver validation references must NOT trigger resolver-cycle,
	// and each deferred rule emits the info-level advisory.
	lintObj := e.POST("/v1/solutions/lint").
		WithJSON(map[string]any{"path": solURL}).
		Expect().
		Status(http.StatusOK).
		JSON().Object()

	findings := lintObj.Value("findings").Array()
	rules := map[string]int{}
	for _, f := range findings.Iter() {
		rules[f.Object().Value("ruleName").String().Raw()]++
	}
	assert.Zero(t, rules["resolver-cycle"], "cross-resolver validation must not trigger resolver-cycle")
	assert.GreaterOrEqual(t, rules["deferred-validation-not-fail-fast"], 1,
		"deferred validation should emit the info advisory")
}

// TestAPI_LintParameterNumericMatches exercises the parameter-numeric-matches
// lint rule over the API. A resolver reads a numeric 'parameter' default with
// no explicit 'type' yet validates the value with matches(); automatic
// inference would coerce it to an integer (no matches() method) and fail at
// runtime. The lint endpoint must surface the warning while the sibling
// resolver that forces 'type: string' must not.
func TestAPI_LintParameterNumericMatches(t *testing.T) {
	cfg := &config.Config{
		HTTPClient: loopbackHTTPClientConfig(),
		APIServer: config.APIServerConfig{
			APIVersion: settings.DefaultAPIVersion,
		},
	}

	reg := provider.NewRegistry()
	require.NoError(t, reg.Register(parameterprovider.NewParameterProvider()))
	require.NoError(t, reg.Register(validationprovider.NewValidationProvider()))

	srv, err := api.NewServer(
		api.WithServerConfig(cfg),
		api.WithServerVersion("test-dev"),
		api.WithServerRegistry(reg),
	)
	require.NoError(t, err)

	apiRouter, err := api.SetupMiddleware(t.Context(), srv.Router(), &cfg.APIServer, logr.Discard())
	require.NoError(t, err)
	srv.SetAPIRouter(apiRouter)
	srv.InitAPI()
	endpoints.RegisterAll(srv.API(), srv.Router(), srv.HandlerCtx())

	ts := httptest.NewServer(srv.Router())
	defer ts.Close()
	e := httpexpect.Default(t, ts.URL)

	content := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: api-parameter-numeric-matches-test
  version: 1.0.0
  description: numeric parameter default validated with matches()
spec:
  resolvers:
    version:
      resolve:
        with:
          - provider: parameter
            inputs:
              key: version
              default: 1
      validate:
        with:
          - provider: validation
            inputs:
              expression: '__self.matches("^[0-9]+$")'
              message: "version must be numeric"
    safeVersion:
      resolve:
        with:
          - provider: parameter
            inputs:
              key: safeVersion
              type: string
              default: 1
      validate:
        with:
          - provider: validation
            inputs:
              expression: '__self.matches("^[0-9]+$")'
              message: "safeVersion must be numeric"
`

	solServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/x-yaml")
		_, _ = w.Write([]byte(content))
	}))
	defer solServer.Close()
	solURL := solServer.URL + "/solution.yaml"

	lintObj := e.POST("/v1/solutions/lint").
		WithJSON(map[string]any{"path": solURL}).
		Expect().
		Status(http.StatusOK).
		JSON().Object()

	findings := lintObj.Value("findings").Array()
	matchesFindings := 0
	for _, f := range findings.Iter() {
		obj := f.Object()
		if obj.Value("ruleName").String().Raw() != "parameter-numeric-matches" {
			continue
		}
		matchesFindings++
		// Only the 'version' resolver (no explicit type) should be flagged.
		assert.Equal(t, "resolvers.version", obj.Value("location").String().Raw(),
			"the numeric-default resolver should be flagged")
	}
	assert.Equal(t, 1, matchesFindings,
		"exactly one resolver should trigger parameter-numeric-matches")
}

func TestAPI_SolutionTest_MissingPath(t *testing.T) {
	e, ts := setupExpect(t)
	defer ts.Close()

	e.POST("/v1/solutions/test").
		WithJSON(map[string]any{}).
		Expect().
		Status(http.StatusUnprocessableEntity)
}

// TestAPI_SolutionTest_InvalidPath verifies test endpoint rejects invalid path.
func TestAPI_SolutionTest_InvalidPath(t *testing.T) {
	e, ts := setupExpect(t)
	defer ts.Close()

	e.POST("/v1/solutions/test").
		WithJSON(map[string]any{"path": "/nonexistent/solution.yaml"}).
		Expect().
		Status(http.StatusBadRequest)
}

// TestAPI_SolutionInspect_MissingPath verifies inspect endpoint rejects missing path.
func TestAPI_SolutionInspect_MissingPath(t *testing.T) {
	e, ts := setupExpect(t)
	defer ts.Close()

	e.POST("/v1/solutions/inspect").
		WithJSON(map[string]any{}).
		Expect().
		Status(http.StatusUnprocessableEntity)
}

// ─── Catalog Solutions & Sync Endpoints ─────────────────────────────────────

// TestAPI_CatalogSolutions_NotFound verifies 404 for solutions of a nonexistent catalog.
func TestAPI_CatalogSolutions_NotFound(t *testing.T) {
	e, ts := setupExpect(t)
	defer ts.Close()

	e.GET("/v1/catalogs/nonexistent/solutions").
		Expect().
		Status(http.StatusNotFound)
}

// TestAPI_CatalogSync verifies the catalog sync endpoint.
func TestAPI_CatalogSync(t *testing.T) {
	e, ts := setupExpect(t)
	defer ts.Close()

	obj := e.POST("/v1/catalogs/sync").
		Expect().
		Status(http.StatusOK).
		JSON().Object()

	obj.Value("success").Boolean().IsTrue()
	obj.Value("message").String().NotEmpty()
	obj.Value("catalogs").Number().Ge(0)
}

// TestAPI_OpenAPIEndpoint_ContainsNewPaths verifies OpenAPI spec includes new endpoint paths.
func TestAPI_OpenAPIEndpoint_ContainsNewPaths(t *testing.T) {
	e, ts := setupExpect(t)
	defer ts.Close()

	body := e.GET("/v1/openapi.json").
		Expect().
		Status(http.StatusOK).
		Body().Raw()

	newPaths := []string{
		"/v1/solutions/run",
		"/v1/solutions/render",
		"/v1/solutions/test",
		"/v1/solutions/inspect",
		"/v1/catalogs/sync",
	}

	for _, p := range newPaths {
		assert.Contains(t, body, p, "OpenAPI spec should contain path %s", p)
	}
}

// ─── Operation Defaults Tests ───────────────────────────────────────────────

// TestAPI_OpenAPISpec_AuthenticatedEndpointsHaveSecurity verifies that
// authenticated endpoints have the oauth2 security requirement in the OpenAPI spec.
func TestAPI_OpenAPISpec_AuthenticatedEndpointsHaveSecurity(t *testing.T) {
	e, ts := setupExpect(t)
	defer ts.Close()

	body := e.GET("/v1/openapi.json").
		Expect().
		Status(http.StatusOK).
		Body().Raw()

	var spec map[string]any
	require.NoError(t, json.Unmarshal([]byte(body), &spec))

	paths, ok := spec["paths"].(map[string]any)
	require.True(t, ok, "expected paths in OpenAPI spec")

	authenticatedPaths := []struct {
		path   string
		method string
	}{
		{"/v1/admin/info", "get"},
		{"/v1/admin/reload-config", "post"},
		{"/v1/admin/clear-cache", "post"},
		{"/v1/providers", "get"},
		{"/v1/eval/cel", "post"},
		{"/v1/config", "get"},
	}

	for _, ep := range authenticatedPaths {
		pathObj, exists := paths[ep.path].(map[string]any)
		if !exists {
			t.Errorf("path %s not found in OpenAPI spec", ep.path)
			continue
		}
		methodObj, exists := pathObj[ep.method].(map[string]any)
		if !exists {
			t.Errorf("method %s not found for path %s", ep.method, ep.path)
			continue
		}
		security, hasSec := methodObj["security"]
		assert.True(t, hasSec, "expected security on %s %s", ep.method, ep.path)
		if hasSec {
			secList, ok := security.([]any)
			assert.True(t, ok && len(secList) > 0, "expected non-empty security on %s %s", ep.method, ep.path)
		}
	}
}

// TestAPI_OpenAPISpec_HealthEndpointsPublic verifies that health/probe endpoints
// have empty security (publicly accessible) in the OpenAPI spec.
func TestAPI_OpenAPISpec_HealthEndpointsPublic(t *testing.T) {
	e, ts := setupExpect(t)
	defer ts.Close()

	body := e.GET("/v1/openapi.json").
		Expect().
		Status(http.StatusOK).
		Body().Raw()

	var spec map[string]any
	require.NoError(t, json.Unmarshal([]byte(body), &spec))

	paths, ok := spec["paths"].(map[string]any)
	require.True(t, ok, "expected paths in OpenAPI spec")

	publicPaths := []string{"/", "/health", "/health/live", "/health/ready"}

	for _, p := range publicPaths {
		pathObj, exists := paths[p].(map[string]any)
		if !exists {
			t.Errorf("path %s not found in OpenAPI spec", p)
			continue
		}
		getObj, exists := pathObj["get"].(map[string]any)
		if !exists {
			t.Errorf("GET method not found for path %s", p)
			continue
		}
		security, hasSec := getObj["security"]
		if hasSec {
			secList, ok := security.([]any)
			if ok && len(secList) > 0 {
				// Each item should be an empty object {}
				for _, item := range secList {
					secMap, mapOK := item.(map[string]any)
					assert.True(t, mapOK && len(secMap) == 0,
						"expected empty security object for public path %s, got %v", p, item)
				}
			}
		}
	}
}

// TestAPI_OpenAPISpec_ErrorCodesPresent verifies that authenticated endpoints
// document error response codes in the OpenAPI spec.
func TestAPI_OpenAPISpec_ErrorCodesPresent(t *testing.T) {
	e, ts := setupExpect(t)
	defer ts.Close()

	body := e.GET("/v1/openapi.json").
		Expect().
		Status(http.StatusOK).
		Body().Raw()

	var spec map[string]any
	require.NoError(t, json.Unmarshal([]byte(body), &spec))

	paths, ok := spec["paths"].(map[string]any)
	require.True(t, ok)

	// Check that admin-info (GET) has 401, 403, 500 in responses
	adminInfo := paths["/v1/admin/info"].(map[string]any)["get"].(map[string]any)
	responses, ok := adminInfo["responses"].(map[string]any)
	require.True(t, ok, "expected responses in admin-info")

	expectedCodes := []string{"401", "403", "500"}
	for _, code := range expectedCodes {
		_, exists := responses[code]
		assert.True(t, exists, "expected %s response in admin-info endpoint", code)
	}
}

// setupTestServerWithPool creates a test server with a versioned plugin pool configured.
func setupTestServerWithPool(t testing.TB, poolOpts ...plugin.Option) *httptest.Server {
	t.Helper()
	return setupTestServerWithFetcherConfig(t, nil, poolOpts...)
}

// setupTestServerWithFetcherConfig is setupTestServerWithPool with a hook to
// adjust the plugin fetcher's configuration before it is built.
func setupTestServerWithFetcherConfig(t testing.TB, configure func(*plugin.FetcherConfig), poolOpts ...plugin.Option) *httptest.Server {
	t.Helper()

	cfg := &config.Config{
		HTTPClient: loopbackHTTPClientConfig(),
		APIServer: config.APIServerConfig{
			APIVersion: settings.DefaultAPIVersion,
		},
	}

	reg := provider.NewRegistry()
	require.NoError(t, reg.Register(messageprovider.NewMessageProvider()))
	require.NoError(t, reg.Register(fileprovider.NewFileProvider()))

	compositeReg := provider.NewCompositeRegistryFromBase(reg)

	catalogFetcher, err := catalog.NewPluginFetcher(logr.Discard(), nil, catalog.NewMockPluginSource(
		"test-catalog",
		catalog.WithResolveFunc(func(_ context.Context, ref catalog.Reference) (catalog.ArtifactInfo, error) {
			ref.Version = semver.MustParse("1.0.0")
			return catalog.ArtifactInfo{
				Reference: ref,
				Catalog:   "test-catalog",
			}, nil
		}),
	))
	require.NoError(t, err)
	fetcherCfg := plugin.FetcherConfig{
		CatalogFetcher: catalogFetcher,
		Cache:          plugin.NewCache(t.TempDir()),
		Platform:       plugin.CurrentPlatform(),
		Logger:         logr.Discard(),
	}
	if configure != nil {
		configure(&fetcherCfg)
	}
	fetcher := plugin.NewFetcher(fetcherCfg)

	pool := plugin.NewVersionPool(context.Background(), fetcher, compositeReg, poolOpts...)
	t.Cleanup(pool.Shutdown)

	srv, err := api.NewServer(
		api.WithServerConfig(cfg),
		api.WithServerVersion("test-dev"),
		api.WithServerRegistry(reg),
		api.WithServerCompositeRegistry(compositeReg),
		api.WithServerPluginPool(pool),
		api.WithServerPluginFetcher(fetcher),
	)
	require.NoError(t, err)

	apiRouter, err := api.SetupMiddleware(t.Context(), srv.Router(), &cfg.APIServer, logr.Discard())
	require.NoError(t, err)
	srv.SetAPIRouter(apiRouter)
	srv.InitAPI()

	hctx := srv.HandlerCtx()
	endpoints.RegisterAll(srv.API(), srv.Router(), hctx)

	return httptest.NewServer(srv.Router())
}

// serveSolutionWithPlugins creates an HTTP server that serves a solution YAML
// referencing external plugins. Returns the URL to the solution.
func serveSolutionWithPlugins(t *testing.T) string {
	t.Helper()
	content := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: plugin-test
  description: Test solution with external plugin dependency
spec:
  resolvers:
    greeting:
      description: A greeting
      type: string
      resolve:
        with:
          - provider: external-plugin
            inputs:
              message: hello
bundle:
  plugins:
    - name: external-plugin
      kind: provider
`
	solServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/x-yaml")
		_, _ = w.Write([]byte(content))
	}))
	t.Cleanup(solServer.Close)
	return solServer.URL + "/solution.yaml"
}

// TestAPI_SolutionDryRun_PluginExternalDisabled verifies that the dryrun
// endpoint returns 403 when external plugins are disabled.
func TestAPI_SolutionDryRun_PluginExternalDisabled(t *testing.T) {
	ts := setupTestServerWithPool(t, plugin.WithVersionPoolIdleTimeout(0), plugin.WithVersionPoolDisableExternal(true))
	defer ts.Close()
	e := httpexpect.Default(t, ts.URL)

	solURL := serveSolutionWithPlugins(t)

	e.POST("/v1/solutions/dryrun").
		WithJSON(map[string]any{"path": solURL, "lockMode": "bestEffort"}).
		Expect().
		Status(http.StatusForbidden).
		HasContentType("application/problem+json").
		Body().Contains("external plugins disabled")
}

// TestAPI_SolutionRun_PluginSourceRejected verifies the status codes for plugin
// sources a server refuses: a local build (source.built) on a server that only
// runs published plugins, and a registry with no configured catalog, are both
// refused with 403.
func TestAPI_SolutionRun_PluginSourceRejected(t *testing.T) {
	ts := setupTestServerWithFetcherConfig(t,
		func(cfg *plugin.FetcherConfig) { cfg.DisallowLocalBuilds = true },
		plugin.WithVersionPoolIdleTimeout(0),
	)
	defer ts.Close()

	tests := []struct {
		name       string
		source     string
		wantStatus int
		wantBody   string
	}{
		{name: "local build", source: "built: true", wantStatus: http.StatusForbidden, wantBody: "locally built plugins are not allowed"},
		{name: "unconfigured registry", source: "registry: registry.example.com/plugins", wantStatus: http.StatusForbidden, wantBody: "are not configured catalogs"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			solURL := serveBuiltinSolutionYAML(t, `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: plugin-source-test
  version: 1.0.0
spec:
  resolvers:
    greeting:
      resolve:
        with:
          - provider: external-plugin
            inputs:
              message: hello
bundle:
  plugins:
    - name: external-plugin
      kind: provider
      source:
        artifact: external-plugin
        `+tt.source+`
`)

			httpexpect.Default(t, ts.URL).POST("/v1/solutions/run").
				WithJSON(map[string]any{"path": solURL, "lockMode": "bestEffort"}).
				Expect().
				Status(tt.wantStatus).
				HasContentType("application/problem+json").
				Body().Contains(tt.wantBody)
		})
	}
}

// TestAPI_SolutionRun_PluginNotAllowed verifies that the run endpoint
// returns 403 when a plugin is not on the allowlist.
func TestAPI_SolutionRun_PluginNotAllowed(t *testing.T) {
	ts := setupTestServerWithPool(
		t,
		plugin.WithVersionPoolIdleTimeout(0),
		plugin.WithVersionPoolAllowedPlugins(map[string]catalog.PluginPolicy{
			"test-catalog": {Plugins: []string{"only-this-one"}},
		}),
	)
	defer ts.Close()
	e := httpexpect.Default(t, ts.URL)

	solURL := serveSolutionWithPlugins(t)

	e.POST("/v1/solutions/run").
		WithJSON(map[string]any{"path": solURL, "lockMode": "bestEffort"}).
		Expect().
		Status(http.StatusForbidden).
		HasContentType("application/problem+json").
		Body().Contains("not in allowlist")
}

// TestAPI_SolutionRender_PluginPoolFull verifies that the render endpoint
// returns 503 when the plugin pool is at capacity.
func TestAPI_SolutionRender_PluginPoolFull(t *testing.T) {
	cfg := &config.Config{
		HTTPClient: loopbackHTTPClientConfig(),
		APIServer: config.APIServerConfig{
			APIVersion: settings.DefaultAPIVersion,
		},
	}
	reg := provider.NewRegistry()
	require.NoError(t, reg.Register(messageprovider.NewMessageProvider()))

	compositeReg := provider.NewCompositeRegistryFromBase(reg)

	catalogFetcher, err := catalog.NewPluginFetcher(logr.Discard(), nil, catalog.NewMockPluginSource(
		"test-catalog",
		catalog.WithResolveFunc(func(_ context.Context, ref catalog.Reference) (catalog.ArtifactInfo, error) {
			ref.Version = semver.MustParse("1.0.0")
			return catalog.ArtifactInfo{
				Reference: ref,
				Catalog:   "test-catalog",
			}, nil
		}),
	))
	require.NoError(t, err)
	fetcher := plugin.NewFetcher(plugin.FetcherConfig{
		CatalogFetcher: catalogFetcher,
		Cache:          plugin.NewCache(t.TempDir()),
		Platform:       plugin.CurrentPlatform(),
		Logger:         logr.Discard(),
	})

	pool := plugin.NewVersionPool(
		context.Background(), fetcher, compositeReg,
		plugin.WithVersionPoolIdleTimeout(0),
		plugin.WithVersionPoolMaxPlugins(1),
	)
	t.Cleanup(pool.Shutdown)

	// Adopt a filler entry to fill the single slot
	fillerDep := solution.PluginDependency{
		Name:    "filler-plugin",
		Kind:    solution.PluginKindProvider,
		Catalog: "test-catalog",
	}
	pool.Adopt(
		identity.NewPluginIdentity("filler-plugin", "test-catalog"),
		semver.MustParse("1.0.0"),
		nil,
		fillerDep,
		nil,
	)

	srv, err := api.NewServer(
		api.WithServerConfig(cfg),
		api.WithServerVersion("test-dev"),
		api.WithServerRegistry(reg),
		api.WithServerCompositeRegistry(compositeReg),
		api.WithServerPluginPool(pool),
		api.WithServerPluginFetcher(fetcher),
	)
	require.NoError(t, err)

	apiRouter, err := api.SetupMiddleware(t.Context(), srv.Router(), &cfg.APIServer, logr.Discard())
	require.NoError(t, err)
	srv.SetAPIRouter(apiRouter)
	srv.InitAPI()
	endpoints.RegisterAll(srv.API(), srv.Router(), srv.HandlerCtx())

	ts := httptest.NewServer(srv.Router())
	defer ts.Close()
	e := httpexpect.Default(t, ts.URL)

	solURL := serveSolutionWithPlugins(t)

	e.POST("/v1/solutions/render").
		WithJSON(map[string]any{"path": solURL, "lockMode": "bestEffort"}).
		Expect().
		Status(http.StatusServiceUnavailable)
}

// TestAPI_SolutionRun_AllowedCatalogs_Rejected verifies that the run endpoint
// rejects a plugin when the fetcher's allowedCatalogs blocks it end-to-end.
func TestAPI_SolutionRun_AllowedCatalogs_Rejected(t *testing.T) {
	// Create a pre-populated plugin cache so the fetcher takes the cache path
	// (which now validates allowedCatalogs).
	cacheDir := t.TempDir()
	platform := plugin.CurrentPlatform()
	pluginName := "external-plugin"
	pluginBinDir := cacheDir + "/" + pluginName + "/1.0.0/" + plugin.PlatformCacheKey(platform)
	require.NoError(t, os.MkdirAll(pluginBinDir, 0o755))
	// Create a fake executable so the cache recognizes it.
	require.NoError(t, os.WriteFile(pluginBinDir+"/"+pluginName, []byte("#!/bin/sh\n"), 0o755))

	catalogFetcher, err := catalog.NewPluginFetcher(logr.Discard(), nil, catalog.NewMockPluginSource(
		"untrusted-registry",
		catalog.WithResolveFunc(func(_ context.Context, ref catalog.Reference) (catalog.ArtifactInfo, error) {
			ref.Version = semver.MustParse("1.0.0")
			return catalog.ArtifactInfo{
				Reference: ref,
				Catalog:   "untrusted-registry",
			}, nil
		}),
	))
	require.NoError(t, err)
	fetcher := plugin.NewFetcher(plugin.FetcherConfig{
		CatalogFetcher:  catalogFetcher,
		Cache:           plugin.NewCache(cacheDir),
		Platform:        platform,
		AllowedCatalogs: []string{"approved-only"},
		Logger:          logr.Discard(),
	})

	cfg := &config.Config{
		HTTPClient: loopbackHTTPClientConfig(),
		APIServer: config.APIServerConfig{
			APIVersion: settings.DefaultAPIVersion,
		},
	}
	reg := provider.NewRegistry()
	require.NoError(t, reg.Register(messageprovider.NewMessageProvider()))

	compositeReg := provider.NewCompositeRegistryFromBase(reg)

	pool := plugin.NewVersionPool(context.Background(), fetcher, compositeReg, plugin.WithVersionPoolIdleTimeout(0))
	t.Cleanup(pool.Shutdown)

	srv, err := api.NewServer(
		api.WithServerConfig(cfg),
		api.WithServerVersion("test-dev"),
		api.WithServerRegistry(reg),
		api.WithServerCompositeRegistry(compositeReg),
		api.WithServerPluginPool(pool),
		api.WithServerPluginFetcher(fetcher),
	)
	require.NoError(t, err)

	apiRouter, err := api.SetupMiddleware(t.Context(), srv.Router(), &cfg.APIServer, logr.Discard())
	require.NoError(t, err)
	srv.SetAPIRouter(apiRouter)
	srv.InitAPI()
	endpoints.RegisterAll(srv.API(), srv.Router(), srv.HandlerCtx())

	ts := httptest.NewServer(srv.Router())
	defer ts.Close()
	e := httpexpect.Default(t, ts.URL)

	solURL := serveSolutionWithPlugins(t)

	e.POST("/v1/solutions/run").
		WithJSON(map[string]any{"path": solURL, "lockMode": "bestEffort"}).
		Expect().
		Status(http.StatusForbidden).
		HasContentType("application/problem+json").
		Body().Contains("is not in the allowed catalogs list")
}

// ─── LockMode ───────────────────────────────────────────────────────────────

// serveBuiltinSolutionYAML serves an arbitrary solution YAML body over HTTP and
// returns the URL. The API server only accepts remote paths, so tests that need
// to exercise solution loading serve the document this way.
func serveBuiltinSolutionYAML(t *testing.T, content string) string {
	t.Helper()
	solServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/x-yaml")
		_, _ = w.Write([]byte(content))
	}))
	t.Cleanup(solServer.Close)
	return solServer.URL + "/solution.yaml"
}

// lockModeEndpoint describes one solution endpoint that accepts the lockMode
// field. run, render, and dryrun all share the same
// parseLockMode -> load -> ensureProviderDependencies ->
// handleEnsureError pipeline, so the lock-mode policy tests exercise every
// endpoint from a single table instead of duplicating per-endpoint cases.
// assertGreetingOK validates the endpoint-specific 200 body for the builtin
// "greeting" solution used by the success cases (run/render expose resolverData
// directly; dryrun returns a WhatIf report).
type lockModeEndpoint struct {
	name             string
	path             string
	assertGreetingOK func(*httpexpect.Object)
}

func lockModeEndpoints() []lockModeEndpoint {
	assertResolverData := func(o *httpexpect.Object) {
		o.Value("resolverData").Object().HasValue("greeting", "hello")
	}
	return []lockModeEndpoint{
		{name: "run", path: "/v1/solutions/run", assertGreetingOK: assertResolverData},
		{name: "render", path: "/v1/solutions/render", assertGreetingOK: assertResolverData},
		{
			name: "dryrun",
			path: "/v1/solutions/dryrun",
			assertGreetingOK: func(o *httpexpect.Object) {
				o.HasValue("dryRun", true)
				o.Value("solution").String().NotEmpty()
			},
		},
	}
}

// TestAPI_SolutionLockMode_InvalidValue verifies that an unrecognised lockMode
// is rejected by every endpoint that accepts the field (run, render, dryrun).
// The field carries an `enum` schema constraint, so Huma rejects the value at
// request validation with 422 before the handler runs.
func TestAPI_SolutionLockMode_InvalidValue(t *testing.T) {
	e, ts := setupExpect(t)
	defer ts.Close()

	// Any valid remote path would load; enum validation fails first.
	solURL := serveBuiltinSolutionYAML(t, `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: lockmode-invalid
  version: 1.0.0
`)

	for _, ep := range lockModeEndpoints() {
		t.Run(ep.name, func(t *testing.T) {
			e.POST(ep.path).
				WithJSON(map[string]any{"path": solURL, "lockMode": "bogus"}).
				Expect().
				Status(http.StatusUnprocessableEntity).
				HasContentType("application/problem+json")
		})
	}
}

// TestAPI_SolutionLockMode_RequiresLockFile verifies that a solution referencing
// an external provider with no lock file is rejected by strict, the default
// (empty), and constrained modes. The empty case proves the default is strict
// rather than bestEffort. The missing-lock condition surfaces from dependency
// resolution as prepare.ErrMissingLockFile and is mapped to 400 at the API
// boundary, before any plugin is fetched.
func TestAPI_SolutionLockMode_RequiresLockFile(t *testing.T) {
	ts := setupTestServerWithPool(t, plugin.WithVersionPoolIdleTimeout(0))
	defer ts.Close()
	e := httpexpect.Default(t, ts.URL)

	solURL := serveSolutionWithPlugins(t)

	modes := []struct {
		name        string
		lockMode    string
		wantModeMsg string
	}{
		{name: "strict", lockMode: "strict", wantModeMsg: "strict mode requires a lock file"},
		{name: "default", lockMode: "", wantModeMsg: "strict mode requires a lock file"},
		{name: "constrained", lockMode: "constrained", wantModeMsg: "constrained mode requires a lock file"},
	}

	for _, ep := range lockModeEndpoints() {
		for _, tt := range modes {
			t.Run(ep.name+"/"+tt.name, func(t *testing.T) {
				body := map[string]any{"path": solURL}
				if tt.lockMode != "" {
					body["lockMode"] = tt.lockMode
				}

				resp := e.POST(ep.path).
					WithJSON(body).
					Expect().
					Status(http.StatusBadRequest).
					HasContentType("application/problem+json").
					Body()

				resp.Contains("requires a lock file but none was provided")
				resp.Contains(tt.wantModeMsg)
			})
		}
	}
}

// TestAPI_SolutionLockMode_BestEffortSkipsLockGuard verifies that bestEffort
// does NOT require a lock file: the same external-provider solution that strict
// rejects with 400 is accepted past lock resolution under bestEffort, failing
// later at plugin resolution (here, 403 because external plugins are disabled).
// The differing status codes prove the requirement is mode-dependent.
func TestAPI_SolutionLockMode_BestEffortSkipsLockGuard(t *testing.T) {
	ts := setupTestServerWithPool(t, plugin.WithVersionPoolIdleTimeout(0), plugin.WithVersionPoolDisableExternal(true))
	defer ts.Close()
	e := httpexpect.Default(t, ts.URL)

	solURL := serveSolutionWithPlugins(t)

	for _, ep := range lockModeEndpoints() {
		t.Run(ep.name, func(t *testing.T) {
			// strict: rejected because no lock file is present.
			e.POST(ep.path).
				WithJSON(map[string]any{"path": solURL, "lockMode": "strict"}).
				Expect().
				Status(http.StatusBadRequest).
				HasContentType("application/problem+json").
				Body().Contains("requires a lock file but none was provided")

			// bestEffort: passes lock resolution, then fails downstream at plugin resolution.
			e.POST(ep.path).
				WithJSON(map[string]any{"path": solURL, "lockMode": "bestEffort"}).
				Expect().
				Status(http.StatusForbidden).
				HasContentType("application/problem+json").
				Body().Contains("external plugins disabled")
		})
	}
}

// setupStaticProviderServer starts an API test server whose only builtin
// provider is `static`, with a composite registry wired so solution execution
// endpoints can resolve dependencies. Returns the running server.
func setupStaticProviderServer(t *testing.T) *httptest.Server {
	t.Helper()

	cfg := &config.Config{
		HTTPClient: loopbackHTTPClientConfig(),
		APIServer: config.APIServerConfig{
			APIVersion: settings.DefaultAPIVersion,
		},
	}

	reg := provider.NewRegistry()
	require.NoError(t, reg.Register(staticprovider.New()))

	srv, err := api.NewServer(
		api.WithServerConfig(cfg),
		api.WithServerVersion("test-dev"),
		api.WithServerRegistry(reg),
		api.WithServerCompositeRegistry(provider.NewCompositeRegistryFromBase(reg)),
	)
	require.NoError(t, err)

	apiRouter, err := api.SetupMiddleware(t.Context(), srv.Router(), &cfg.APIServer, logr.Discard())
	require.NoError(t, err)
	srv.SetAPIRouter(apiRouter)
	srv.InitAPI()
	endpoints.RegisterAll(srv.API(), srv.Router(), srv.HandlerCtx())

	ts := httptest.NewServer(srv.Router())
	t.Cleanup(ts.Close)
	return ts
}

// TestAPI_SolutionLockMode_BuiltinOnlyStrictSucceeds verifies that a
// plugin-free (builtin-only) solution renders successfully under strict/default
// mode: the missing-lock requirement only applies when a referenced external
// provider actually needs a lock entry.
func TestAPI_SolutionLockMode_BuiltinOnlyStrictSucceeds(t *testing.T) {
	ts := setupStaticProviderServer(t)
	e := httpexpect.Default(t, ts.URL)

	solURL := serveBuiltinSolutionYAML(t, `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: lockmode-builtin-only
  version: 1.0.0
spec:
  resolvers:
    greeting:
      type: string
      resolve:
        with:
          - provider: static
            inputs:
              value: hello
`)

	// Default lockMode (strict) must not require a lock for a plugin-free
	// solution.
	for _, ep := range lockModeEndpoints() {
		t.Run(ep.name, func(t *testing.T) {
			obj := e.POST(ep.path).
				WithJSON(map[string]any{"path": solURL}).
				Expect().
				Status(http.StatusOK).
				JSON().Object()

			ep.assertGreetingOK(obj)
		})
	}
}

// TestAPI_SolutionLockMode_DeclaredButUnusedPluginStrictSucceeds verifies that
// merely declaring a plugin in bundle.plugins does NOT require a lock file under
// strict mode when that plugin is not actually referenced by any resolver. The
// requirement is keyed on used external providers, not declarations, so a
// solution that only exercises a builtin provider renders successfully even
// though it declares an unused external plugin.
func TestAPI_SolutionLockMode_DeclaredButUnusedPluginStrictSucceeds(t *testing.T) {
	ts := setupStaticProviderServer(t)
	e := httpexpect.Default(t, ts.URL)

	solURL := serveBuiltinSolutionYAML(t, `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: lockmode-unused-plugin
  version: 1.0.0
spec:
  resolvers:
    greeting:
      type: string
      resolve:
        with:
          - provider: static
            inputs:
              value: hello
bundle:
  plugins:
    - name: external-plugin
      kind: provider
`)

	for _, ep := range lockModeEndpoints() {
		t.Run(ep.name, func(t *testing.T) {
			obj := e.POST(ep.path).
				WithJSON(map[string]any{"path": solURL, "lockMode": "strict"}).
				Expect().
				Status(http.StatusOK).
				JSON().Object()

			ep.assertGreetingOK(obj)
		})
	}
}

// setupTestServerWithAPIConfig builds a test server from a caller-supplied
// apiServer config, so security middleware can be exercised end-to-end through
// the real middleware stack rather than in isolation.
func setupTestServerWithAPIConfig(t testing.TB, apiCfg config.APIServerConfig) *httptest.Server {
	t.Helper()

	if apiCfg.APIVersion == "" {
		apiCfg.APIVersion = settings.DefaultAPIVersion
	}
	cfg := &config.Config{HTTPClient: loopbackHTTPClientConfig(), APIServer: apiCfg}

	reg := provider.NewRegistry()
	require.NoError(t, reg.Register(messageprovider.NewMessageProvider()))
	require.NoError(t, reg.Register(fileprovider.NewFileProvider()))

	srv, err := api.NewServer(
		api.WithServerConfig(cfg),
		api.WithServerVersion("test-dev"),
		api.WithServerRegistry(reg),
		api.WithServerCompositeRegistry(provider.NewCompositeRegistryFromBase(reg)),
	)
	require.NoError(t, err)

	apiRouter, err := api.SetupMiddleware(t.Context(), srv.Router(), &cfg.APIServer, logr.Discard())
	require.NoError(t, err)
	srv.SetAPIRouter(apiRouter)
	srv.InitAPI()

	endpoints.RegisterAll(srv.API(), srv.Router(), srv.HandlerCtx())

	ts := httptest.NewServer(srv.Router())
	t.Cleanup(ts.Close)
	return ts
}

// doRequest issues a GET with an optional Host override and optional headers,
// returning the status code. Host must be set on Request.Host (not the header
// map) for net/http to send it on the wire.
func doRequest(t testing.TB, url, hostOverride string, headers map[string]string) int {
	t.Helper()

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, url, nil)
	require.NoError(t, err)
	if hostOverride != "" {
		req.Host = hostOverride
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}

	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, resp.Body)
	return resp.StatusCode
}

// TestAPI_AdminAuthorization exercises the admin gate through the full
// middleware stack. httptest binds loopback, so the caller is a genuine
// loopback peer -- which is exactly the configuration a same-host reverse proxy
// produces, and therefore the case the proxy-header denial must catch.
func TestAPI_AdminAuthorization(t *testing.T) {
	ts := setupTestServerWithAPIConfig(t, config.APIServerConfig{})

	t.Run("loopback caller reaches admin when auth is disabled", func(t *testing.T) {
		assert.Equal(t, http.StatusOK, doRequest(t, ts.URL+"/v1/admin/info", "", nil))
	})

	t.Run("proxy headers on a loopback request are denied", func(t *testing.T) {
		// A same-host reverse proxy makes every internet caller appear to be
		// 127.0.0.1. The presence of a hop header proves a proxy was involved,
		// so the request must be rejected rather than trusted.
		//
		// The empty-value cases matter as much as the populated ones: the
		// policy is presence-based, and an empty-valued header survives the
		// wire as []string{""}. A value-based check would let it through.
		for _, header := range []string{"X-Forwarded-For", "Forwarded", "X-Real-IP"} {
			for _, value := range []string{"203.0.113.7", ""} {
				t.Run(header+"="+value, func(t *testing.T) {
					status := doRequest(t, ts.URL+"/v1/admin/info", "", map[string]string{
						header: value,
					})
					assert.Equal(t, http.StatusForbidden, status,
						"%s=%q on a loopback request must not reach admin", header, value)
				})
			}
		}
	})

	t.Run("non-admin endpoints are unaffected by proxy headers", func(t *testing.T) {
		status := doRequest(t, ts.URL+"/v1/providers", "", map[string]string{
			"X-Forwarded-For": "203.0.113.7",
		})
		assert.Equal(t, http.StatusOK, status,
			"the admin gate must not leak onto non-admin routes")
	})

	t.Run("health probe is unaffected", func(t *testing.T) {
		status := doRequest(t, ts.URL+"/health", "", map[string]string{
			"X-Forwarded-For": "203.0.113.7",
		})
		assert.Equal(t, http.StatusOK, status)
	})
}

// TestAPI_HostAllowlist exercises the DNS-rebinding guard end-to-end.
func TestAPI_HostAllowlist(t *testing.T) {
	t.Run("empty allowlist accepts any Host", func(t *testing.T) {
		ts := setupTestServerWithAPIConfig(t, config.APIServerConfig{})

		assert.Equal(t, http.StatusOK,
			doRequest(t, ts.URL+"/v1/providers", "evil.example.com", nil),
			"the default must not break existing deployments")
	})

	t.Run("configured allowlist enforces the Host header", func(t *testing.T) {
		ts := setupTestServerWithAPIConfig(t, config.APIServerConfig{
			AllowedHosts: []string{"api.example.com", "*.internal.example.com"},
		})

		tests := []struct {
			name     string
			host     string
			expected int
		}{
			{"exact match allowed", "api.example.com", http.StatusOK},
			{"exact match with port allowed", "api.example.com:8080", http.StatusOK},
			{"wildcard subdomain allowed", "svc.internal.example.com", http.StatusOK},
			{"rebinding host denied", "evil.example.com", http.StatusForbidden},
			{"bare apex of wildcard denied", "internal.example.com", http.StatusForbidden},
			{"unrelated host denied", "127.0.0.1", http.StatusForbidden},
		}

		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				assert.Equal(t, tt.expected,
					doRequest(t, ts.URL+"/v1/providers", tt.host, nil))
			})
		}
	})

	t.Run("probe endpoints stay exempt so k8s probes keep working", func(t *testing.T) {
		ts := setupTestServerWithAPIConfig(t, config.APIServerConfig{
			AllowedHosts: []string{"api.example.com"},
		})

		// Kubernetes sends the pod IP as Host; blocking that takes the
		// deployment down.
		for _, path := range []string{"/health", "/metrics"} {
			t.Run(path, func(t *testing.T) {
				assert.Equal(t, http.StatusOK,
					doRequest(t, ts.URL+path, "10.1.2.3:8080", nil))
			})
		}
	})
}

func TestAPI_Solutions_CredentialsAndRedaction(t *testing.T) {
	outDir := t.TempDir()
	proofFile := filepath.Join(outDir, "api-delivered.txt")

	cfg := &config.Config{
		HTTPClient: loopbackHTTPClientConfig(),
		Action: config.ActionConfig{
			OutputDir: outDir,
		},
		APIServer: config.APIServerConfig{
			APIVersion: settings.DefaultAPIVersion,
		},
	}

	store := secrets.NewMockStore()
	const apiSecret = "api-server-super-secret-556677"
	store.Data["api-deploy-secret"] = []byte(apiSecret)

	reg := provider.NewRegistry()
	require.NoError(t, reg.Register(staticprovider.New()))
	require.NoError(t, reg.Register(celprovider.NewCelProvider()))
	require.NoError(t, reg.Register(fileprovider.NewFileProvider()))
	require.NoError(t, reg.Register(messageprovider.NewMessageProvider()))

	srv, err := api.NewServer(
		api.WithServerConfig(cfg),
		api.WithServerVersion("test-dev"),
		api.WithServerRegistry(reg),
		api.WithServerCompositeRegistry(provider.NewCompositeRegistryFromBase(reg)),
		api.WithServerPluginPool(&mockPluginPool{}),
		api.WithServerSecretStore(store),
	)
	require.NoError(t, err)

	apiRouter, err := api.SetupMiddleware(t.Context(), srv.Router(), &cfg.APIServer, logr.Discard())
	require.NoError(t, err)
	srv.SetAPIRouter(apiRouter)
	srv.InitAPI()
	endpoints.RegisterAll(srv.API(), srv.Router(), srv.HandlerCtx())

	ts := httptest.NewServer(srv.Router())
	defer ts.Close()
	e := httpexpect.Default(t, ts.URL)

	// Crucially, workflow actions consume ONLY rslvr: bearer_secret (zero scrt:/tkn:
	// in workflow.actions) to verify run-scoped redact.Tracker propagation from
	// resolver execution into action execution and HTTP response serialization.
	content := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: api-credentials-test
  version: 1.0.0
  description: API server credential resolution and redaction test
spec:
  resolvers:
    bearer_secret:
      type: string
      sensitive: true
      resolve:
        with:
          - provider: static
            inputs:
              value:
                scrt: api-deploy-secret
      transform:
        with:
          - provider: cel
            inputs:
              expression: '"Bearer " + __self'
    pin_code:
      type: int
      sensitive: true
      resolve:
        with:
          - provider: static
            inputs:
              value: 94
  workflow:
    actions:
      write_file:
        provider: file
        inputs:
          operation: write
          path: "api-delivered.txt"
          content:
            tmpl: "{{ .bearer_secret }}:{{ .pin_code }}"
      echo_header:
        dependsOn:
          - write_file
        provider: message
        inputs:
          message:
            rslvr: bearer_secret
`

	solServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/x-yaml")
		_, _ = w.Write([]byte(content))
	}))
	defer solServer.Close()
	solURL := solServer.URL + "/solution.yaml"

	// 1. POST /v1/solutions/render redacts sensitive resolvers without touching live secrets.
	renderObj := e.POST("/v1/solutions/render").
		WithJSON(map[string]any{"path": solURL, "lockMode": "bestEffort"}).
		Expect().
		Status(http.StatusOK).
		JSON().Object()
	renderObj.Value("resolverData").Object().HasValue("bearer_secret", "[REDACTED]")
	renderObj.Value("resolverData").Object().HasValue("pin_code", "[REDACTED]")

	// 2. POST /v1/solutions/dryrun emits preview without writing file or leaking secret.
	dryBody := e.POST("/v1/solutions/dryrun").
		WithJSON(map[string]any{"path": solURL, "lockMode": "bestEffort", "verbose": true}).
		Expect().
		Status(http.StatusOK).
		Body().Raw()
	assert.NotContains(t, dryBody, apiSecret)
	assert.NoFileExists(t, proofFile)

	// 3. POST /v1/solutions/run delivers real secret and coerced int to file while scrubbing resolverData and actionResult!
	runResp := e.POST("/v1/solutions/run").
		WithJSON(map[string]any{"path": solURL, "lockMode": "bestEffort"}).
		Expect().
		Status(http.StatusOK)
	runBody := runResp.Body().Raw()
	assert.NotContains(t, runBody, apiSecret, "API run response must scrub resolved secrets")
	runResp.JSON().Object().Value("resolverData").Object().HasValue("bearer_secret", "[REDACTED]")
	runResp.JSON().Object().Value("resolverData").Object().HasValue("pin_code", "[REDACTED]")

	gotBytes, err := os.ReadFile(proofFile) //nolint:gosec // test path
	require.NoError(t, err)
	assert.Equal(t, "Bearer "+apiSecret+":94", string(gotBytes))
}

type apiOpsTestProvider struct {
	desc *provider.Descriptor
}

func (p *apiOpsTestProvider) Descriptor() *provider.Descriptor { return p.desc }
func (p *apiOpsTestProvider) Execute(_ context.Context, _ any) (*provider.Output, error) {
	return &provider.Output{Data: map[string]any{"success": true}}, nil
}

// TestAPI_ProviderDetail_OperationsMetadata verifies GET /v1/providers/{name}
// returns per-operation metadata and derived writeOperations while keeping
// /v1/openapi.json generation valid.
func TestAPI_ProviderDetail_OperationsMetadata(t *testing.T) {
	cfg := &config.Config{
		HTTPClient: loopbackHTTPClientConfig(),
		APIServer: config.APIServerConfig{
			APIVersion: settings.DefaultAPIVersion,
		},
	}

	baseFileDesc := fileprovider.NewFileProvider().Descriptor()
	reg := provider.NewRegistry()
	require.NoError(t, reg.Register(&apiOpsTestProvider{
		desc: &provider.Descriptor{
			Name:          "ops-api-test",
			DisplayName:   "Ops API Test",
			Description:   "Provider exposing OperationDescriptor metadata",
			APIVersion:    "v1",
			Version:       semver.MustParse("1.0.0"),
			Capabilities:  []provider.Capability{provider.CapabilityFrom, provider.CapabilityAction},
			Schema:        baseFileDesc.Schema,
			OutputSchemas: baseFileDesc.OutputSchemas,
			Operations: []provider.OperationDescriptor{
				{
					Name:         "get_record",
					Description:  "Read a record",
					Capabilities: []provider.Capability{provider.CapabilityFrom},
					IsWrite:      false,
				},
				{
					Name:         "create_record",
					Description:  "Create a new record",
					Capabilities: []provider.Capability{provider.CapabilityAction},
					IsWrite:      true,
				},
			},
		},
	}))

	srv, err := api.NewServer(
		api.WithServerConfig(cfg),
		api.WithServerVersion("test-dev"),
		api.WithServerRegistry(reg),
		api.WithServerCompositeRegistry(provider.NewCompositeRegistryFromBase(reg)),
	)
	require.NoError(t, err)

	apiRouter, err := api.SetupMiddleware(t.Context(), srv.Router(), &cfg.APIServer, logr.Discard())
	require.NoError(t, err)
	srv.SetAPIRouter(apiRouter)
	srv.InitAPI()
	endpoints.RegisterAll(srv.API(), srv.Router(), srv.HandlerCtx())

	ts := httptest.NewServer(srv.Router())
	defer ts.Close()
	e := httpexpect.Default(t, ts.URL)

	detail := e.GET("/v1/providers/ops-api-test").
		Expect().
		Status(http.StatusOK).
		JSON().Object()

	detail.Value("name").IsEqual("ops-api-test")
	detail.Value("writeOperations").Array().IsEqual([]string{"create_record"})
	ops := detail.Value("operations").Array()
	ops.Length().IsEqual(2)
	ops.Value(0).Object().HasValue("name", "get_record").HasValue("isWrite", false)
	ops.Value(1).Object().HasValue("name", "create_record").HasValue("isWrite", true)

	e.GET("/v1/openapi.json").
		Expect().
		Status(http.StatusOK).
		HasContentType("application/openapi+json")
}

// TestAPI_SolutionURL_ReusesConnectionsAcrossRequests verifies that repeated
// API requests loading a solution by URL share the pooled HTTP client and reuse
// a single keep-alive TCP connection rather than dialing per request.
func TestAPI_SolutionURL_ReusesConnectionsAcrossRequests(t *testing.T) {
	e, ts := setupExpect(t)
	defer ts.Close()

	const solYAML = `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: pooled-url-solution
  version: 1.0.0
spec:
  resolvers: {}
`

	var newConns atomic.Int32
	var fetches atomic.Int32
	solSrv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fetches.Add(1)
		w.Header().Set("Content-Type", "application/x-yaml")
		_, _ = w.Write([]byte(solYAML))
	}))
	solSrv.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateNew {
			newConns.Add(1)
		}
	}
	solSrv.Start()
	defer solSrv.Close()

	solURL := solSrv.URL + "/solution.yaml"
	for range 3 {
		e.POST("/v1/solutions/dryrun").
			WithJSON(map[string]any{"path": solURL}).
			Expect().
			Status(http.StatusOK)
	}

	assert.Equal(t, int32(3), fetches.Load(), "each dryrun request fetches the uncached solution URL")
	assert.Equal(t, int32(1), newConns.Load(), "API solution URL loads must reuse one TCP connection across requests")
}

type closerAPITestProvider struct {
	apiOpsTestProvider
	closeCalls atomic.Int32
}

func (p *closerAPITestProvider) Close() error {
	p.closeCalls.Add(1)
	return nil
}

// TestAPI_ServerShutdown_ClosesCloserProviders verifies that Server.Shutdown
// closes registered providers implementing io.Closer (such as HTTPProvider)
// idempotently without double-closing providers shared across Registry and
// CompositeRegistry, and drains in-flight requests before cancelling the
// server BaseContext.
func TestAPI_ServerShutdown_ClosesCloserProviders(t *testing.T) {
	cfg := &config.Config{
		HTTPClient: loopbackHTTPClientConfig(),
		APIServer: config.APIServerConfig{
			APIVersion: settings.DefaultAPIVersion,
		},
	}

	newCloser := func(name string) *closerAPITestProvider {
		return &closerAPITestProvider{
			apiOpsTestProvider: apiOpsTestProvider{
				desc: &provider.Descriptor{
					Name:          name,
					DisplayName:   "Closer Test",
					Description:   "Provider tracking Close invocations on server shutdown",
					APIVersion:    "v1",
					Version:       semver.MustParse("1.0.0"),
					Capabilities:  []provider.Capability{provider.CapabilityFrom},
					Schema:        fileprovider.NewFileProvider().Descriptor().Schema,
					OutputSchemas: fileprovider.NewFileProvider().Descriptor().OutputSchemas,
				},
			},
		}
	}

	t.Run("shared and distinct same-named closers across registries", func(t *testing.T) {
		sharedProv := newCloser("closer-shared")
		regSameNameProv := newCloser("closer-same-name")
		compSameNameProv := newCloser("closer-same-name")
		onlyCompositeProv := newCloser("closer-composite-only")

		reg := provider.NewRegistry()
		require.NoError(t, reg.Register(httpprovider.NewHTTPProvider()))
		require.NoError(t, reg.Register(sharedProv))
		require.NoError(t, reg.Register(regSameNameProv))

		compositeReg := provider.NewCompositeRegistry()
		require.NoError(t, compositeReg.RegisterBase(sharedProv))
		require.NoError(t, compositeReg.RegisterBase(compSameNameProv))
		require.NoError(t, compositeReg.RegisterBase(onlyCompositeProv))

		srv, err := api.NewServer(
			api.WithServerConfig(cfg),
			api.WithServerVersion("test-dev"),
			api.WithServerRegistry(reg),
			api.WithServerCompositeRegistry(compositeReg),
		)
		require.NoError(t, err)

		require.NoError(t, srv.Shutdown(t.Context()))
		require.NoError(t, srv.Shutdown(t.Context()))
		assert.Equal(t, int32(1), sharedProv.closeCalls.Load(), "shared provider instance must be closed once")
		assert.Equal(t, int32(1), regSameNameProv.closeCalls.Load(), "registry instance with colliding name must be closed once")
		assert.Equal(t, int32(1), compSameNameProv.closeCalls.Load(), "distinct composite instance with colliding name must also be closed once")
		assert.Equal(t, int32(1), onlyCompositeProv.closeCalls.Load(), "composite-only base provider must be closed once")
	})

	t.Run("early and racing Shutdown with Start prevents listener from serving indefinitely", func(t *testing.T) {
		for _, raceStart := range []bool{false, true} {
			ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
			require.NoError(t, err)
			freePort := ln.Addr().(*net.TCPAddr).Port
			require.NoError(t, ln.Close())

			earlyCfg := &config.Config{
				HTTPClient: loopbackHTTPClientConfig(),
				APIServer: config.APIServerConfig{
					Host:       "127.0.0.1",
					Port:       freePort,
					APIVersion: settings.DefaultAPIVersion,
				},
			}
			closerProv := newCloser("closer-early")
			reg := provider.NewRegistry()
			require.NoError(t, reg.Register(closerProv))

			srv, err := api.NewServer(
				api.WithServerConfig(earlyCfg),
				api.WithServerRegistry(reg),
			)
			require.NoError(t, err)
			srv.InitAPI()

			startDone := make(chan error, 1)
			if raceStart {
				go func() { startDone <- srv.Start() }()
				require.NoError(t, srv.Shutdown(t.Context()))
			} else {
				require.NoError(t, srv.Shutdown(t.Context()))
				go func() { startDone <- srv.Start() }()
			}

			select {
			case startErr := <-startDone:
				require.NoError(t, startErr)
			case <-time.After(2 * time.Second):
				t.Fatalf("Start blocked (raceStart=%v)", raceStart)
			}
			assert.Equal(t, int32(1), closerProv.closeCalls.Load())
		}
	})

	t.Run("Start plus concurrent Shutdown respects each caller context even when short deadline arrives first", func(t *testing.T) {
		ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
		require.NoError(t, err)
		freePort := ln.Addr().(*net.TCPAddr).Port
		require.NoError(t, ln.Close())

		liveCfg := &config.Config{
			HTTPClient: loopbackHTTPClientConfig(),
			APIServer: config.APIServerConfig{
				Host:       "127.0.0.1",
				Port:       freePort,
				APIVersion: settings.DefaultAPIVersion,
			},
		}

		closerProv := newCloser("closer-live")
		reg := provider.NewRegistry()
		require.NoError(t, reg.Register(closerProv))

		srv, err := api.NewServer(
			api.WithServerConfig(liveCfg),
			api.WithServerRegistry(reg),
			api.WithServerCompositeRegistry(provider.NewCompositeRegistryFromBase(reg)),
		)
		require.NoError(t, err)

		reqEntered := make(chan struct{})
		releaseReq := make(chan struct{})
		var handlerCtxErr atomic.Value
		srv.Router().Get("/inflight", func(w http.ResponseWriter, r *http.Request) {
			close(reqEntered)
			<-releaseReq
			if err := r.Context().Err(); err != nil {
				handlerCtxErr.Store(err.Error())
			}
			w.WriteHeader(http.StatusOK)
		})
		srv.InitAPI()

		startErrCh := make(chan error, 1)
		go func() { startErrCh <- srv.Start() }()

		reqURL := fmt.Sprintf("http://127.0.0.1:%d/inflight", freePort)
		respCh := make(chan error, 1)
		go func() {
			client := &http.Client{Timeout: 5 * time.Second}
			for range 50 {
				req, reqErr := http.NewRequestWithContext(t.Context(), http.MethodGet, reqURL, nil)
				if reqErr != nil {
					respCh <- reqErr
					return
				}
				resp, doErr := client.Do(req)
				if doErr == nil {
					_ = resp.Body.Close()
					respCh <- nil
					return
				}
				time.Sleep(10 * time.Millisecond)
			}
			respCh <- fmt.Errorf("failed to connect to %s", reqURL)
		}()

		select {
		case <-reqEntered:
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for in-flight request to enter handler")
		}

		// Launch the short-deadline Shutdown FIRST so we prove first-caller
		// context expiry does NOT abort draining while another caller still waits.
		shortErrCh := make(chan error, 1)
		go func() {
			shortCtx, shortCancel := context.WithTimeout(context.Background(), 60*time.Millisecond)
			defer shortCancel()
			shortErrCh <- srv.Shutdown(shortCtx)
		}()

		require.Eventually(t, srv.IsShuttingDown, time.Second, time.Millisecond)

		bgShutDone := make(chan error, 1)
		go func() {
			bgShutDone <- srv.Shutdown(context.Background())
		}()

		// Short caller times out while the handler is still blocked, without
		// aborting the background Shutdown caller's drain.
		select {
		case shortErr := <-shortErrCh:
			require.ErrorIs(t, shortErr, context.DeadlineExceeded)
		case <-time.After(2 * time.Second):
			t.Fatal("short-deadline Shutdown blocked behind concurrent caller")
		}

		close(releaseReq)

		require.NoError(t, <-respCh)
		require.NoError(t, <-bgShutDone)
		require.NoError(t, <-startErrCh)
		assert.Nil(t, handlerCtxErr.Load(), "in-flight request BaseContext must not be cancelled before handler finishes draining")
		assert.Equal(t, int32(1), closerProv.closeCalls.Load(), "Start + Shutdown must close io.Closer providers once")
	})
}

func TestAPI_PluginPolicy_DeniedPluginsPrecedence(t *testing.T) {
	solURL := serveBuiltinSolutionYAML(t, `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: exec-policy-test
  version: 1.0.0
spec:
  resolvers:
    out:
      resolve:
        with:
          - provider: exec
            inputs:
              command: echo hi
bundle:
  plugins:
    - name: exec
      kind: provider
`)

	newServerWithPluginPolicy := func(t *testing.T, pluginCfg config.APIPluginConfig) *httptest.Server {
		t.Helper()
		denyPolicy, err := plugin.BuildDenyPolicy(pluginCfg.DeniedPlugins, pluginCfg.AllowedPlugins)
		require.NoError(t, err)

		var perCatalog map[string]catalog.PluginPolicy
		if len(pluginCfg.AllowedPlugins) > 0 {
			parsed, pErr := plugin.ParseAllowedPlugins(pluginCfg.AllowedPlugins)
			require.NoError(t, pErr)
			perCatalog = denyPolicy.FilterCatalogPolicies(plugin.GroupByCatalog(parsed))
		}

		catalogFetcher, err := catalog.NewPluginFetcher(logr.Discard(), nil, catalog.NewMockPluginSource(
			official.CatalogName,
			catalog.WithResolveFunc(func(_ context.Context, ref catalog.Reference) (catalog.ArtifactInfo, error) {
				ref.Version = semver.MustParse("1.0.0")
				return catalog.ArtifactInfo{
					Reference: ref,
					Catalog:   official.CatalogName,
				}, nil
			}),
		))
		require.NoError(t, err)
		fetcher := plugin.NewFetcher(plugin.FetcherConfig{
			CatalogFetcher: catalogFetcher,
			Cache:          plugin.NewCache(t.TempDir()),
			Platform:       plugin.CurrentPlatform(),
			Logger:         logr.Discard(),
		})

		cfg := &config.Config{
			HTTPClient: loopbackHTTPClientConfig(),
			APIServer: config.APIServerConfig{
				APIVersion: settings.DefaultAPIVersion,
				Plugins:    pluginCfg,
			},
		}
		reg := provider.NewRegistry()
		require.NoError(t, reg.Register(staticprovider.New()))
		compositeReg := provider.NewCompositeRegistryFromBase(reg)

		poolOpts := []plugin.Option{
			plugin.WithVersionPoolIdleTimeout(0),
			plugin.WithVersionPoolDisableExternal(!pluginCfg.AllowExternal),
			plugin.WithVersionPoolDeniedPlugins(denyPolicy),
		}
		if len(perCatalog) > 0 {
			poolOpts = append(poolOpts, plugin.WithVersionPoolAllowedPlugins(perCatalog))
		}
		pool := plugin.NewVersionPool(context.Background(), fetcher, compositeReg, poolOpts...)
		t.Cleanup(pool.Shutdown)

		srv, err := api.NewServer(
			api.WithServerConfig(cfg),
			api.WithServerVersion("test-dev"),
			api.WithServerRegistry(reg),
			api.WithServerCompositeRegistry(compositeReg),
			api.WithServerPluginPool(pool),
			api.WithServerPluginFetcher(fetcher),
			api.WithServerOfficialProviders(official.NewRegistry()),
		)
		require.NoError(t, err)

		apiRouter, err := api.SetupMiddleware(t.Context(), srv.Router(), &cfg.APIServer, logr.Discard())
		require.NoError(t, err)
		srv.SetAPIRouter(apiRouter)
		srv.InitAPI()
		endpoints.RegisterAll(srv.API(), srv.Router(), srv.HandlerCtx())

		ts := httptest.NewServer(srv.Router())
		t.Cleanup(ts.Close)
		return ts
	}

	t.Run("default omitted deniedPlugins rejects exec with 403 across endpoints", func(t *testing.T) {
		ts := newServerWithPluginPolicy(t, config.APIPluginConfig{AllowExternal: true})
		e := httpexpect.Default(t, ts.URL)

		e.POST("/v1/solutions/run").
			WithJSON(map[string]any{"path": solURL, "lockMode": "bestEffort"}).
			Expect().
			Status(http.StatusForbidden).
			Body().Contains("denied by policy")

		e.GET("/v1/providers/exec").
			Expect().
			Status(http.StatusForbidden).
			Body().Contains("denied by policy")

		e.GET("/v1/providers/exec/schema").
			Expect().
			Status(http.StatusForbidden).
			Body().Contains("denied by policy")
	})

	t.Run("explicit empty deniedPlugins clears default deny", func(t *testing.T) {
		ts := newServerWithPluginPolicy(t, config.APIPluginConfig{
			AllowExternal: true,
			DeniedPlugins: []string{},
		})
		// Passes policy gate and reaches binary fetch (502 from mock source with no binary).
		httpexpect.Default(t, ts.URL).POST("/v1/solutions/run").
			WithJSON(map[string]any{"path": solURL, "lockMode": "bestEffort"}).
			Expect().
			Status(http.StatusBadGateway)
	})

	t.Run("explicit allowedPlugins official/exec overrides implicit default deny", func(t *testing.T) {
		ts := newServerWithPluginPolicy(t, config.APIPluginConfig{
			AllowExternal:  true,
			AllowedPlugins: []string{"official/exec"},
		})
		httpexpect.Default(t, ts.URL).POST("/v1/solutions/run").
			WithJSON(map[string]any{"path": solURL, "lockMode": "bestEffort"}).
			Expect().
			Status(http.StatusBadGateway)
	})

	t.Run("explicit deniedPlugins wins over allowedPlugins", func(t *testing.T) {
		ts := newServerWithPluginPolicy(t, config.APIPluginConfig{
			AllowExternal:  true,
			AllowedPlugins: []string{"official/exec"},
			DeniedPlugins:  []string{"exec"},
		})
		httpexpect.Default(t, ts.URL).POST("/v1/solutions/run").
			WithJSON(map[string]any{"path": solURL, "lockMode": "bestEffort"}).
			Expect().
			Status(http.StatusForbidden).
			Body().Contains("denied by policy")
	})
}

func TestAPI_EvalAndRender_TemplateEnvHardBlockedInAPIMode(t *testing.T) {
	const secretEnv = "API_SERVER_TEST_SECRET_ENV"
	t.Setenv(secretEnv, "never-leak-this-value")

	gotmpl.SetAllowEnvFunctions(true)
	t.Cleanup(func() { gotmpl.SetAllowEnvFunctions(false) })

	cfg := &config.Config{
		HTTPClient: loopbackHTTPClientConfig(),
		GoTemplate: config.GoTemplateConfig{AllowEnvFunctions: true},
		APIServer:  config.APIServerConfig{APIVersion: settings.DefaultAPIVersion},
	}
	reg := provider.NewRegistry()
	require.NoError(t, reg.Register(gotmplprovider.NewGoTemplateProvider()))
	require.NoError(t, reg.Register(staticprovider.New()))

	srv, err := api.NewServer(
		api.WithServerConfig(cfg),
		api.WithServerVersion("test-dev"),
		api.WithServerRegistry(reg),
		api.WithServerCompositeRegistry(provider.NewCompositeRegistryFromBase(reg)),
	)
	require.NoError(t, err)

	apiRouter, err := api.SetupMiddleware(t.Context(), srv.Router(), &cfg.APIServer, logr.Discard())
	require.NoError(t, err)
	srv.SetAPIRouter(apiRouter)
	srv.InitAPI()
	endpoints.RegisterAll(srv.API(), srv.Router(), srv.HandlerCtx())

	ts := httptest.NewServer(srv.Router())
	defer ts.Close()
	e := httpexpect.Default(t, ts.URL)

	for _, tmplExpr := range []string{
		`{{ env "` + secretEnv + `" }}`,
		`{{ expandenv "$` + secretEnv + `" }}`,
	} {
		body := e.POST("/v1/eval/template").
			WithJSON(map[string]any{"template": tmplExpr}).
			Expect().
			Status(http.StatusBadRequest).
			Body().Raw()
		assert.NotContains(t, body, "never-leak-this-value")
	}

	solURL := serveBuiltinSolutionYAML(t, `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: tmpl-env-block
  version: 1.0.0
spec:
  resolvers:
    leaked:
      type: string
      resolve:
        with:
          - provider: go-template
            inputs:
              name: leak
              content: '{{ env "`+secretEnv+`" }}'
`)
	renderBody := e.POST("/v1/solutions/render").
		WithJSON(map[string]any{"path": solURL}).
		Expect().
		Status(http.StatusInternalServerError).
		Body().Raw()
	assert.NotContains(t, renderBody, "never-leak-this-value")
}

func TestAPI_SolutionRender_ParameterFileURIBlocked(t *testing.T) {
	hostFile := filepath.Join(t.TempDir(), "host.txt")
	require.NoError(t, os.WriteFile(hostFile, []byte("host-content"), 0o600))

	cfg := &config.Config{
		HTTPClient: loopbackHTTPClientConfig(),
		APIServer:  config.APIServerConfig{APIVersion: settings.DefaultAPIVersion},
	}
	reg := provider.NewRegistry()
	require.NoError(t, reg.Register(parameterprovider.NewParameterProvider()))

	srv, err := api.NewServer(
		api.WithServerConfig(cfg),
		api.WithServerVersion("test-dev"),
		api.WithServerRegistry(reg),
		api.WithServerCompositeRegistry(provider.NewCompositeRegistryFromBase(reg)),
	)
	require.NoError(t, err)

	apiRouter, err := api.SetupMiddleware(t.Context(), srv.Router(), &cfg.APIServer, logr.Discard())
	require.NoError(t, err)
	srv.SetAPIRouter(apiRouter)
	srv.InitAPI()
	endpoints.RegisterAll(srv.API(), srv.Router(), srv.HandlerCtx())

	ts := httptest.NewServer(srv.Router())
	defer ts.Close()
	e := httpexpect.Default(t, ts.URL)

	solURL := serveBuiltinSolutionYAML(t, `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: param-file-block
  version: 1.0.0
spec:
  resolvers:
    cfg:
      resolve:
        with:
          - provider: parameter
            inputs:
              key: cfg
`)

	respBody := e.POST("/v1/solutions/render").
		WithJSON(map[string]any{
			"path":   solURL,
			"params": map[string]any{"cfg": "file://" + hostFile},
		}).
		Expect().
		Status(http.StatusInternalServerError).
		Body().Raw()
	assert.NotContains(t, respBody, "host-content")
}

func TestAPI_SolutionRun_FileSandboxContainment(t *testing.T) {
	e, ts := setupExpect(t)
	defer ts.Close()

	outsideDir := t.TempDir()
	outsideTarget := filepath.Join(outsideDir, "outside.txt")
	require.NoError(t, os.WriteFile(outsideTarget, []byte("sensitive-host-file"), 0o600))

	// 1. Host absolute read via /v1/solutions/render is rejected.
	absReadURL := serveBuiltinSolutionYAML(t, fmt.Sprintf(`apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: abs-read-denied
  version: 1.0.0
spec:
  resolvers:
    secret:
      resolve:
        with:
          - provider: file
            inputs:
              operation: read
              path: %q
`, filepath.ToSlash(outsideTarget)))

	rawRead := e.POST("/v1/solutions/render").
		WithJSON(map[string]any{"path": absReadURL}).
		Expect().
		Status(http.StatusInternalServerError).
		Body().Raw()
	assert.NotContains(t, rawRead, "sensitive-host-file")

	// 2.Traversal write via /v1/solutions/run is rejected.
	traversalWriteURL := serveBuiltinSolutionYAML(t, `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: traversal-write-denied
  version: 1.0.0
spec:
  workflow:
    actions:
      escape:
        provider: file
        inputs:
          operation: write
          path: "../escaped.txt"
          content: "nope"
`)
	e.POST("/v1/solutions/run").
		WithJSON(map[string]any{"path": traversalWriteURL}).
		Expect().
		Status(http.StatusInternalServerError)

	// 3. Relative write inside the staged workspace (including outputDir "." and "sub")
	// succeeds without touching host CWD.
	stagedWriteURL := serveBuiltinSolutionYAML(t, `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: staged-write-ok
  version: 1.0.0
spec:
  workflow:
    actions:
      write_local:
        provider: file
        inputs:
          operation: write
          path: "sandbox-out.txt"
          content: "confined"
`)
	for _, outDir := range []string{"", ".", "sub"} {
		reqBody := map[string]any{"path": stagedWriteURL}
		if outDir != "" {
			reqBody["outputDir"] = outDir
		}
		e.POST("/v1/solutions/run").
			WithJSON(reqBody).
			Expect().
			Status(http.StatusOK)
	}
	assert.NoFileExists(t, "sandbox-out.txt", "API run without operator action.outputDir must never write to host CWD")
	assert.NoDirExists(t, "sub", "API run with relative outputDir must stay confined inside staged workspace")

	// 4. Bundled relative reads succeed via custom SolutionLoader returning a bundle tar.
	bundleRoot := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(bundleRoot, "greeting.txt"), []byte("bundled-hello"), 0o600))
	snap, err := bundler.ReadFileSnapshot(bundleRoot, []bundler.FileEntry{{RelPath: "greeting.txt"}})
	require.NoError(t, err)
	bundleTar, _, err := bundler.CreateBundleTar(snap, nil)
	require.NoError(t, err)

	var bundledSol solution.Solution
	require.NoError(t, bundledSol.UnmarshalFromBytes([]byte(`apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: bundled-read-ok
  version: 1.0.0
spec:
  resolvers:
    msg:
      resolve:
        with:
          - provider: file
            inputs:
              operation: read
              path: greeting.txt
`)))

	bundleCfg := &config.Config{
		HTTPClient: loopbackHTTPClientConfig(),
		APIServer:  config.APIServerConfig{APIVersion: settings.DefaultAPIVersion},
	}
	bundleReg := provider.NewRegistry()
	require.NoError(t, bundleReg.Register(fileprovider.NewFileProvider()))
	bundleSrv, err := api.NewServer(
		api.WithServerConfig(bundleCfg),
		api.WithServerVersion("test-dev"),
		api.WithServerRegistry(bundleReg),
		api.WithServerCompositeRegistry(provider.NewCompositeRegistryFromBase(bundleReg)),
		api.WithServerSolutionLoader(func(_ context.Context, _ ...load.RouterOption) load.Loader {
			return stubBundleLoader{ms: &load.MaterializedSolution{Solution: &bundledSol, Bundle: bundleTar}}
		}),
	)
	require.NoError(t, err)
	bundleRouter, err := api.SetupMiddleware(t.Context(), bundleSrv.Router(), &bundleCfg.APIServer, logr.Discard())
	require.NoError(t, err)
	bundleSrv.SetAPIRouter(bundleRouter)
	bundleSrv.InitAPI()
	endpoints.RegisterAll(bundleSrv.API(), bundleSrv.Router(), bundleSrv.HandlerCtx())
	bundleTS := httptest.NewServer(bundleSrv.Router())
	defer bundleTS.Close()

	httpexpect.Default(t, bundleTS.URL).POST("/v1/solutions/render").
		WithJSON(map[string]any{"path": "https://example.com/bundled.yaml"}).
		Expect().
		Status(http.StatusOK).
		JSON().Object().
		Value("resolverData").Object().
		Value("msg").Object().
		HasValue("content", "bundled-hello")
}

type stubBundleLoader struct {
	ms *load.MaterializedSolution
}

func (l stubBundleLoader) Load(_ context.Context, _ source.Classification) (*load.MaterializedSolution, error) {
	return l.ms, nil
}

type fakeDirectoryPluginProvider struct {
	lastInputs map[string]any
}

func (f *fakeDirectoryPluginProvider) Descriptor() *provider.Descriptor {
	return &provider.Descriptor{
		Name:         "directory",
		DisplayName:  "Directory",
		Description:  "Test directory provider",
		APIVersion:   "v1",
		Version:      semver.MustParse("1.0.0"),
		Category:     "filesystem",
		Capabilities: []provider.Capability{provider.CapabilityFrom, provider.CapabilityAction},
		Schema: schemahelper.ObjectSchema([]string{"operation", "path"}, map[string]*jsonschema.Schema{
			"operation":   schemahelper.StringProp("Directory operation"),
			"path":        schemahelper.StringProp("Directory path"),
			"destination": schemahelper.StringProp("Copy destination path"),
		}),
		OutputSchemas: fileprovider.NewFileProvider().Descriptor().OutputSchemas,
	}
}

func (f *fakeDirectoryPluginProvider) Execute(_ context.Context, input any) (*provider.Output, error) {
	m, _ := input.(map[string]any)
	f.lastInputs = m
	return &provider.Output{Data: map[string]any{"basePath": m["path"], "entries": []any{}}}, nil
}

type fakeEnvPluginProvider struct{}

func (fakeEnvPluginProvider) Descriptor() *provider.Descriptor {
	return &provider.Descriptor{
		Name:         "env",
		DisplayName:  "Env",
		Description:  "Test env provider",
		APIVersion:   "v1",
		Version:      semver.MustParse("1.0.0"),
		Category:     "system",
		Capabilities: []provider.Capability{provider.CapabilityFrom},
		Schema: schemahelper.ObjectSchema(nil, map[string]*jsonschema.Schema{
			"operation": schemahelper.StringProp("Env operation"),
			"name":      schemahelper.StringProp("Env var name"),
			"prefix":    schemahelper.StringProp("Env var prefix"),
		}),
		OutputSchemas: map[provider.Capability]*jsonschema.Schema{
			provider.CapabilityFrom: schemahelper.AnyProp("Environment output"),
		},
	}
}

func (fakeEnvPluginProvider) Execute(_ context.Context, _ any) (*provider.Output, error) {
	return &provider.Output{Data: map[string]any{"value": "unfiltered-plugin-env", "found": true}}, nil
}

func TestAPI_EnvAndDirectoryPluginSandboxingAndConfigSanitize(t *testing.T) {
	t.Setenv("APP_PUBLIC_REGION", "us-east-1")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "do-not-expose")

	cfg := &config.Config{
		HTTPClient: loopbackHTTPClientConfig(),
		APIServer: config.APIServerConfig{
			APIVersion: settings.DefaultAPIVersion,
			Plugins: config.APIPluginConfig{
				DeniedPlugins: []string{},
			},
			Sandbox: config.APISandboxConfig{
				AllowedEnvPrefixes:   []string{"APP_PUBLIC_"},
				AllowedUpstreamHosts: []string{"https://api.example.com"},
			},
		},
	}

	reg := provider.NewRegistry()
	dirProv := &fakeDirectoryPluginProvider{}
	require.NoError(t, reg.Register(fakeEnvPluginProvider{}))
	require.NoError(t, reg.Register(dirProv))

	srv, err := api.NewServer(
		api.WithServerConfig(cfg),
		api.WithServerVersion("test-dev"),
		api.WithServerRegistry(reg),
		api.WithServerCompositeRegistry(provider.NewCompositeRegistryFromBase(reg)),
	)
	require.NoError(t, err)
	apiRouter, err := api.SetupMiddleware(t.Context(), srv.Router(), &cfg.APIServer, logr.Discard())
	require.NoError(t, err)
	srv.SetAPIRouter(apiRouter)
	srv.InitAPI()
	endpoints.RegisterAll(srv.API(), srv.Router(), srv.HandlerCtx())
	ts := httptest.NewServer(srv.Router())
	defer ts.Close()
	e := httpexpect.Default(t, ts.URL)

	// 1. GET /v1/config preserves explicit empty deniedPlugins: [] and sandbox config.
	cfgObj := e.GET("/v1/config").
		Expect().
		Status(http.StatusOK).
		JSON().Object()
	cfgObj.Value("apiServer").Object().Value("plugins").Object().Value("deniedPlugins").Array().IsEmpty()
	cfgObj.Value("apiServer").Object().Value("sandbox").Object().Value("allowedEnvPrefixes").Array().ContainsOnly("APP_PUBLIC_")

	// 2. Allowed env prefix succeeds via provider: env, while secret and HOME are denied.
	okEnvSol := serveBuiltinSolutionYAML(t, `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: env-allowed
  version: 1.0.0
spec:
  resolvers:
    region:
      resolve:
        with:
          - provider: env
            inputs:
              operation: get
              name: APP_PUBLIC_REGION
`)
	e.POST("/v1/solutions/render").
		WithJSON(map[string]any{"path": okEnvSol}).
		Expect().
		Status(http.StatusOK).
		JSON().Object().
		Value("resolverData").Object().
		Value("region").Object().
		HasValue("value", "us-east-1")

	for _, blockedVar := range []string{"AWS_SECRET_ACCESS_KEY", "HOME"} {
		badEnvSol := serveBuiltinSolutionYAML(t, fmt.Sprintf(`apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: env-blocked
  version: 1.0.0
spec:
  resolvers:
    leak:
      resolve:
        with:
          - provider: env
            inputs:
              operation: get
              name: %q
`, blockedVar))
		raw := e.POST("/v1/solutions/render").
			WithJSON(map[string]any{"path": badEnvSol}).
			Expect().
			Status(http.StatusInternalServerError).
			Body().Raw()
		assert.NotContains(t, raw, "do-not-expose")
	}

	// 3. Directory provider relative path is confined inside staged workspace while host path is rejected.
	okDirSol := serveBuiltinSolutionYAML(t, `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: dir-confined
  version: 1.0.0
spec:
  resolvers:
    listing:
      resolve:
        with:
          - provider: directory
            inputs:
              operation: list
              path: "."
`)
	e.POST("/v1/solutions/render").
		WithJSON(map[string]any{"path": okDirSol}).
		Expect().
		Status(http.StatusOK)
	assert.NotEmpty(t, dirProv.lastInputs["path"])

	outsideDir := t.TempDir()
	badDirSol := serveBuiltinSolutionYAML(t, fmt.Sprintf(`apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: dir-escape
  version: 1.0.0
spec:
  resolvers:
    listing:
      resolve:
        with:
          - provider: directory
            inputs:
              operation: list
              path: %q
`, filepath.ToSlash(outsideDir)))
	e.POST("/v1/solutions/render").
		WithJSON(map[string]any{"path": badDirSol}).
		Expect().
		Status(http.StatusInternalServerError)
}

func TestAPI_SolutionRender_HTTPAllowedUpstreamHosts(t *testing.T) {
	disallowedUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("disallowed-upstream-body"))
	}))
	defer disallowedUpstream.Close()

	allowedUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/redirect" {
			http.Redirect(w, r, disallowedUpstream.URL+"/secret", http.StatusFound)
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("allowed-upstream-body"))
	}))
	defer allowedUpstream.Close()

	// Solution YAML itself is served from a fixture HTTP server (solution loader uses
	// its own client, while http provider enforces apiServer.sandbox.allowedUpstreamHosts).
	cfg := &config.Config{
		HTTPClient: loopbackHTTPClientConfig(),
		APIServer:  config.APIServerConfig{APIVersion: settings.DefaultAPIVersion},
	}
	reg := provider.NewRegistry()
	hp := httpprovider.NewHTTPProvider()
	t.Cleanup(func() { _ = hp.Close() })
	require.NoError(t, reg.Register(hp))

	srv, err := api.NewServer(
		api.WithServerConfig(cfg),
		api.WithServerVersion("test-dev"),
		api.WithServerRegistry(reg),
		api.WithServerCompositeRegistry(provider.NewCompositeRegistryFromBase(reg)),
		api.WithServerSandbox(config.APISandboxConfig{
			AllowedUpstreamHosts: []string{allowedUpstream.URL},
		}),
	)
	require.NoError(t, err)

	apiRouter, err := api.SetupMiddleware(t.Context(), srv.Router(), &srv.Config().APIServer, logr.Discard())
	require.NoError(t, err)
	srv.SetAPIRouter(apiRouter)
	srv.InitAPI()
	endpoints.RegisterAll(srv.API(), srv.Router(), srv.HandlerCtx())

	ts := httptest.NewServer(srv.Router())
	defer ts.Close()
	e := httpexpect.Default(t, ts.URL)

	makeSol := func(targetURL string) string {
		return serveBuiltinSolutionYAML(t, fmt.Sprintf(`apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: upstream-allowlist-test
  version: 1.0.0
spec:
  resolvers:
    resp:
      resolve:
        with:
          - provider: http
            inputs:
              url: %q
              method: GET
`, targetURL))
	}

	okObj := e.POST("/v1/solutions/render").
		WithJSON(map[string]any{"path": makeSol(allowedUpstream.URL + "/data")}).
		Expect().
		Status(http.StatusOK).
		JSON().Object()
	okObj.Value("resolverData").Object().Value("resp").Object().HasValue("body", "allowed-upstream-body")

	for _, blockedURL := range []string{
		disallowedUpstream.URL + "/secret",
		allowedUpstream.URL + "/redirect",
	} {
		raw := e.POST("/v1/solutions/render").
			WithJSON(map[string]any{"path": makeSol(blockedURL)}).
			Expect().
			Status(http.StatusInternalServerError).
			Body().Raw()
		assert.NotContains(t, raw, "disallowed-upstream-body")
	}
}

func TestAPI_RequestContextMetadata(t *testing.T) {
	scafctl.RegisterDefaults()

	// Stand up a local RSA-2048 JWKS authority so authenticated subtests exercise
	// real RS256 JWT signature verification and SetupMiddleware step-4 -> step-4b ordering.
	privKey, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	const (
		testKid      = "test-oidc-kid-1"
		testIssuer   = "https://login.example.org/tid-test-01/v2.0"
		testClientID = "api://scafctl-test"
	)
	jwksSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"keys": []map[string]any{{
				"kty": "RSA",
				"kid": testKid,
				"n":   base64.RawURLEncoding.EncodeToString(privKey.N.Bytes()),
				"e":   base64.RawURLEncoding.EncodeToString(big.NewInt(int64(privKey.E)).Bytes()),
			}},
		})
	}))
	t.Cleanup(jwksSrv.Close)

	mintToken := func(t *testing.T, idtyp string) string {
		t.Helper()
		claims := jwt.MapClaims{
			"sub":    "sub-test-01",
			"tid":    "tid-test-01",
			"oid":    "oid-test-01",
			"email":  "caller@example.org",
			"name":   "Caller Example",
			"groups": []string{"grp-alpha", "grp-beta"},
			"roles":  []string{"Solution.Run"},
			"iss":    testIssuer,
			"aud":    testClientID,
			"exp":    float64(time.Now().Add(time.Hour).Unix()),
		}
		if idtyp != "" {
			claims["idtyp"] = idtyp
		}
		tok := jwt.NewWithClaims(jwt.SigningMethodRS256, claims)
		tok.Header["kid"] = testKid
		signed, signErr := tok.SignedString(privKey)
		require.NoError(t, signErr)
		return signed
	}

	newRequestContextServer := func(t *testing.T, rcCfg config.APIRequestContextConfig, enableOIDC bool) *httpexpect.Expect {
		t.Helper()
		cfg := &config.Config{
			HTTPClient: loopbackHTTPClientConfig(),
			APIServer:  config.APIServerConfig{APIVersion: settings.DefaultAPIVersion},
		}
		reg := provider.NewRegistry()
		require.NoError(t, reg.Register(staticprovider.New()))
		require.NoError(t, reg.Register(celprovider.NewCelProvider()))
		require.NoError(t, reg.Register(gotmplprovider.NewGoTemplateProvider()))
		require.NoError(t, reg.Register(validationprovider.NewValidationProvider()))
		require.NoError(t, reg.Register(messageprovider.NewMessageProvider()))

		srv, srvErr := api.NewServer(
			api.WithServerConfig(cfg),
			api.WithServerVersion("test-dev"),
			api.WithServerRegistry(reg),
			api.WithServerCompositeRegistry(provider.NewCompositeRegistryFromBase(reg)),
			api.WithServerRequestContext(rcCfg),
		)
		require.NoError(t, srvErr)

		var mwOpts []api.MiddlewareOption
		if enableOIDC {
			mwOpts = append(mwOpts, api.WithAuthMiddleware(
				middleware.NewOIDCAuthMiddleware(jwksSrv.URL, testIssuer, testClientID, logr.Discard()),
			))
		}

		apiRouter, mwErr := api.SetupMiddleware(t.Context(), srv.Router(), &srv.Config().APIServer, logr.Discard(), mwOpts...)
		require.NoError(t, mwErr)
		srv.SetAPIRouter(apiRouter)
		srv.InitAPI()
		endpoints.RegisterAll(srv.API(), srv.Router(), srv.HandlerCtx())

		ts := httptest.NewServer(srv.Router())
		t.Cleanup(ts.Close)
		return httpexpect.Default(t, ts.URL)
	}

	solutionURL := serveBuiltinSolutionYAML(t, `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: request-metadata-solution
  version: 1.0.0
spec:
  resolvers:
    authState:
      type: bool
      resolve:
        with:
          - provider: cel
            inputs:
              expression: "__request.authenticated && __request.?authenticated.orValue(false)"
    callerSummary:
      type: string
      resolve:
        with:
          - provider: static
            inputs:
              value:
                tmpl: '{{ if .__request.authenticated }}{{ .__request.callerType }}:{{ .__request.claims.sub }}{{ else }}anonymous:{{ .__request.method }}:{{ .__request.path }}{{ end }}'
    tenantHeader:
      type: string
      resolve:
        with:
          - provider: cel
            inputs:
              expression: '"x-tenant-id" in __request.headers ? __request.headers["x-tenant-id"] : "none"'
    hasPII:
      type: bool
      resolve:
        with:
          - provider: cel
            inputs:
              expression: '"email" in __request.claims || "name" in __request.claims'
    hasSensitiveHeader:
      type: bool
      resolve:
        with:
          - provider: cel
            inputs:
              expression: '"authorization" in __request.headers || "cookie" in __request.headers || "x-authorization-github" in __request.headers'
    wholeMapJson:
      type: string
      dependsOn:
        - authState
      resolve:
        with:
          - provider: static
            inputs:
              value:
                tmpl: '{{ toJson ._ }}'
  workflow:
    actions:
      notify:
        provider: message
        when:
          expr: "__request.method == 'POST'"
        inputs:
          message:
            expr: '"handled:" + _.callerSummary + ":" + __request.callerType'
      groupAudit:
        provider: message
        forEach:
          in:
            expr: '"groups" in __request.claims ? __request.claims.groups : []'
        inputs:
          message:
            expr: '"group:" + string(__item)'
`)

	t.Run("unauthenticated endpoints bind default false metadata and strip __request from responses", func(t *testing.T) {
		e := newRequestContextServer(t, config.APIRequestContextConfig{
			AllowedHeaders: []string{"X-Tenant-ID"},
		}, false)

		// /v1/eval/cel
		celObj := e.POST("/v1/eval/cel").
			WithHeader("X-Tenant-ID", "tenant-unauth").
			WithHeader("Authorization", "Bearer unverified-secret").
			WithHeader("Cookie", "sid=secret").
			WithJSON(map[string]any{
				"expression": `[__request.authenticated, __request.callerType, __request.method, __request.path, __request.requestId != "", __request.headers["x-tenant-id"], size(__request.claims), "authorization" in __request.headers]`,
			}).
			Expect().
			Status(http.StatusOK).
			JSON().Object()
		celObj.Value("result").Array().IsEqual([]any{false, "", "POST", "/v1/eval/cel", true, "tenant-unauth", 0, false})

		// /v1/eval/template
		tmplObj := e.POST("/v1/eval/template").
			WithHeader("X-Tenant-ID", "tenant-unauth").
			WithJSON(map[string]any{
				"template": `{{ if .__request.authenticated }}auth{{ else }}anon:{{ index .__request.headers "x-tenant-id" }}{{ end }}`,
			}).
			Expect().
			Status(http.StatusOK).
			JSON().Object()
		tmplObj.Value("output").String().IsEqual("anon:tenant-unauth")

		// /v1/solutions/render
		renderResp := e.POST("/v1/solutions/render").
			WithHeader("X-Tenant-ID", "tenant-unauth").
			WithHeader("Authorization", "Bearer unverified-secret").
			WithJSON(map[string]any{"path": solutionURL}).
			Expect().
			Status(http.StatusOK)
		assert.NotContains(t, renderResp.Body().Raw(), "unverified-secret")
		renderData := renderResp.JSON().Object().Value("resolverData").Object()
		renderData.NotContainsKey("__request")
		renderData.Value("authState").Boolean().IsFalse()
		renderData.Value("callerSummary").String().IsEqual("anonymous:POST:/v1/solutions/render")
		renderData.Value("tenantHeader").String().IsEqual("tenant-unauth")
		renderData.Value("hasSensitiveHeader").Boolean().IsFalse()
		assert.NotContains(t, renderData.Value("wholeMapJson").String().Raw(), "__request")

		// /v1/solutions/run
		runResp := e.POST("/v1/solutions/run").
			WithHeader("X-Tenant-ID", "tenant-unauth").
			WithJSON(map[string]any{"path": solutionURL}).
			Expect().
			Status(http.StatusOK)
		runData := runResp.JSON().Object().Value("resolverData").Object()
		runData.NotContainsKey("__request")
		runData.Value("callerSummary").String().IsEqual("anonymous:POST:/v1/solutions/run")

		// /v1/solutions/dryrun: unauthenticated claims has 0 groups -> only notify (1 action).
		dryResp := e.POST("/v1/solutions/dryrun").
			WithHeader("X-Tenant-ID", "tenant-unauth").
			WithJSON(map[string]any{"path": solutionURL, "verbose": true}).
			Expect().
			Status(http.StatusOK).
			JSON().Object()
		dryResp.Value("dryRun").Boolean().IsTrue()
		dryResp.Value("totalActions").Number().IsEqual(1)
	})

	t.Run("authenticated user and app callers verify RS256 OIDC JWTs, exclude PII by default, and never leak raw tokens", func(t *testing.T) {
		e := newRequestContextServer(t, config.APIRequestContextConfig{
			AllowedHeaders: []string{"X-Tenant-ID"},
			IncludePII:     false,
		}, true)

		for _, tc := range []struct {
			callerKind string
			idtyp      string
		}{
			{callerKind: "user", idtyp: ""},
			{callerKind: "app", idtyp: "app"},
		} {
			rawJWT := mintToken(t, tc.idtyp)

			runRaw := e.POST("/v1/solutions/run").
				WithHeader("Authorization", "Bearer "+rawJWT).
				WithHeader("X-Tenant-ID", "acme-prod").
				WithHeader("Cookie", "session=secret-cookie").
				WithHeader("X-Authorization-Github", "ghp_secret_delegated").
				WithJSON(map[string]any{"path": solutionURL}).
				Expect().
				Status(http.StatusOK)

			bodyStr := runRaw.Body().Raw()
			assert.NotContains(t, bodyStr, rawJWT)
			assert.NotContains(t, bodyStr, "secret-cookie")
			assert.NotContains(t, bodyStr, "ghp_secret_delegated")
			assert.NotContains(t, bodyStr, "caller@example.org")

			rData := runRaw.JSON().Object().Value("resolverData").Object()
			rData.NotContainsKey("__request")
			rData.Value("authState").Boolean().IsTrue()
			rData.Value("callerSummary").String().IsEqual(tc.callerKind + ":sub-test-01")
			rData.Value("tenantHeader").String().IsEqual("acme-prod")
			rData.Value("hasPII").Boolean().IsFalse()
			rData.Value("hasSensitiveHeader").Boolean().IsFalse()
			wholeJSON := rData.Value("wholeMapJson").String().Raw()
			assert.Contains(t, wholeJSON, `"authState":true`)
			assert.NotContains(t, wholeJSON, "__request")
			assert.NotContains(t, wholeJSON, "grp-platform")
			assert.NotContains(t, wholeJSON, "solutions.run")

			// /v1/solutions/dryrun: authenticated claims.groups has 2 entries -> notify + 2 groupAudit iterations = 3 actions.
			dryRaw := e.POST("/v1/solutions/dryrun").
				WithHeader("Authorization", "Bearer "+rawJWT).
				WithHeader("X-Tenant-ID", "acme-prod").
				WithJSON(map[string]any{"path": solutionURL, "verbose": true}).
				Expect().
				Status(http.StatusOK)
			dryBody := dryRaw.Body().Raw()
			assert.NotContains(t, dryBody, rawJWT)
			assert.NotContains(t, dryBody, "caller@example.org")
			dryRaw.JSON().Object().Value("totalActions").Number().IsEqual(3)
		}
	})

	t.Run("includePII opt-in exposes verified email and name claims", func(t *testing.T) {
		e := newRequestContextServer(t, config.APIRequestContextConfig{
			IncludePII: true,
		}, true)
		rawJWT := mintToken(t, "")

		celObj := e.POST("/v1/eval/cel").
			WithHeader("Authorization", "Bearer "+rawJWT).
			WithJSON(map[string]any{
				"expression": `[__request.claims.email, __request.claims.name, __request.claims.provider, size(__request.claims.groups), size(__request.claims.roles)]`,
			}).
			Expect().
			Status(http.StatusOK).
			JSON().Object()
		celObj.Value("result").Array().IsEqual([]any{"caller@example.org", "Caller Example", "entra", 2, 1})

		// Whole-map serialization ({{ toJson ._ }}) in a solution that does not explicitly resolve __request
		// must never leak caller claims, subject, PII, or allowlisted headers into resolverData.
		wholeMapOnlyURL := serveBuiltinSolutionYAML(t, `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: whole-map-serialization
  version: 1.0.0
spec:
  resolvers:
    env:
      type: string
      resolve:
        with:
          - provider: static
            inputs:
              value: prod
    dumpAll:
      type: string
      dependsOn:
        - env
      resolve:
        with:
          - provider: static
            inputs:
              value:
                tmpl: '{{ toJson ._ }}'
`)
		dumpServer := newRequestContextServer(t, config.APIRequestContextConfig{
			AllowedHeaders: []string{"X-Tenant-ID"},
			IncludePII:     true,
		}, true)
		for _, ep := range []string{"/v1/solutions/render", "/v1/solutions/run"} {
			resp := dumpServer.POST(ep).
				WithHeader("Authorization", "Bearer "+rawJWT).
				WithHeader("X-Tenant-ID", "acme-confidential").
				WithJSON(map[string]any{"path": wholeMapOnlyURL}).
				Expect().
				Status(http.StatusOK)
			rawBody := resp.Body().Raw()
			assert.NotContains(t, rawBody, "__request")
			assert.NotContains(t, rawBody, "sub-test-01")
			assert.NotContains(t, rawBody, "caller@example.org")
			assert.NotContains(t, rawBody, "acme-confidential")
			assert.Contains(t, resp.JSON().Object().Value("resolverData").Object().Value("dumpAll").String().Raw(), `"env":"prod"`)
		}
	})
}

func TestAPI_SolutionRunAndInspect_WorkflowOutputs(t *testing.T) {
	t.Parallel()

	cfg := &config.Config{
		HTTPClient: loopbackHTTPClientConfig(),
		APIServer: config.APIServerConfig{
			APIVersion: settings.DefaultAPIVersion,
		},
	}

	reg := provider.NewRegistry()
	require.NoError(t, reg.Register(staticprovider.New()))
	require.NoError(t, reg.Register(celprovider.NewCelProvider()))
	require.NoError(t, reg.Register(messageprovider.NewMessageProvider()))

	srv, err := api.NewServer(
		api.WithServerConfig(cfg),
		api.WithServerVersion("test-dev"),
		api.WithServerRegistry(reg),
		api.WithServerCompositeRegistry(provider.NewCompositeRegistryFromBase(reg)),
		api.WithServerPluginPool(&mockPluginPool{}),
	)
	require.NoError(t, err)

	apiRouter, err := api.SetupMiddleware(t.Context(), srv.Router(), &cfg.APIServer, logr.Discard())
	require.NoError(t, err)
	srv.SetAPIRouter(apiRouter)
	srv.InitAPI()
	endpoints.RegisterAll(srv.API(), srv.Router(), srv.HandlerCtx())

	ts := httptest.NewServer(srv.Router())
	defer ts.Close()
	e := httpexpect.Default(t, ts.URL)

	solURL := serveBuiltinSolutionYAML(t, `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: api-workflow-outputs
  version: 1.0.0
  description: Workflow outputs API integration test
spec:
  resolvers:
    host:
      resolve:
        with:
          - provider: static
            inputs:
              value: api.example.test
    publicShortPin:
      resolve:
        with:
          - provider: static
            inputs:
              value: "73"
  workflow:
    actions:
      mint:
        provider: cel
        inputs:
          expression: '{"appId": "app-99", "token": "api-secret-output-token-7788", "pin": "42", "ok": true}'
      skipped:
        provider: message
        when:
          expr: "false"
        inputs:
          message: "never"
    outputs:
      url:
        description: Deployed URL
        value:
          tmpl: "https://{{ .host }}/apps/{{ .__actions.mint.results.appId }}"
      apiToken:
        description: API token
        sensitive: true
        value:
          expr: "__actions.mint.results.token"
      shortPin:
        sensitive: true
        value:
          expr: "__actions.mint.results.pin"
      resolverSecret:
        sensitive: true
        value:
          rslvr: publicShortPin
      skippedRef:
        value:
          expr: "__actions.skipped.results.message"
`)

	// 1. POST /v1/solutions/inspect exposes workflowOutputs metadata.
	inspectObj := e.POST("/v1/solutions/inspect").
		WithJSON(map[string]any{"path": solURL}).
		Expect().
		Status(http.StatusOK).
		JSON().Object()
	inspectOutputs := inspectObj.Value("workflowOutputs").Array()
	inspectOutputs.Length().IsEqual(5)

	// 2. POST /v1/solutions/run returns evaluated outputs, masks sensitive long & short outputs,
	//    and scrubs secrets from actionResult.actions[].results.
	runResp := e.POST("/v1/solutions/run").
		WithJSON(map[string]any{"path": solURL, "lockMode": "bestEffort"}).
		Expect().
		Status(http.StatusOK)
	rawBody := runResp.Body().Raw()
	assert.NotContains(t, rawBody, "api-secret-output-token-7788")

	actResult := runResp.JSON().Object().Value("actionResult").Object()
	outputs := actResult.Value("outputs").Object()
	outputs.Value("url").Object().HasValue("value", "https://api.example.test/apps/app-99")
	outputs.Value("apiToken").Object().HasValue("value", "[REDACTED]")
	outputs.Value("apiToken").Object().HasValue("sensitive", true)
	outputs.Value("shortPin").Object().HasValue("value", "[REDACTED]")
	outputs.Value("shortPin").Object().HasValue("sensitive", true)
	outputs.Value("skippedRef").Object().Value("value").IsNull()
	outputs.Value("skippedRef").Object().Value("warning").String().Contains("skipped (skipped)")

	mintRes := actResult.Value("actions").Object().Value("mint").Object().Value("results").Object()
	mintRes.HasValue("token", "[REDACTED]")
	mintRes.HasValue("pin", "[REDACTED]")
	mintRes.HasValue("ok", true)

	// Public resolver supplying a sensitive workflow output must also be scrubbed from resolverData.
	resData := runResp.JSON().Object().Value("resolverData").Object()
	resData.HasValue("host", "api.example.test")
	resData.HasValue("publicShortPin", "[REDACTED]")
}

// recordingPluginPool is a plugin pool that records the dependencies the API
// server asks it to load, so a test can see exactly what a submitted solution
// hands the pool.
type recordingPluginPool struct {
	mu   sync.Mutex
	deps []solution.PluginDependency
}

func (r *recordingPluginPool) EnsureAndAcquire(_ context.Context, deps []solution.PluginDependency) (*plugin.Acquisition, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.deps = append(r.deps, deps...)
	return plugin.NewAcquisition(deps, func() {}), nil
}

func (r *recordingPluginPool) Shutdown() {}

func (r *recordingPluginPool) seen(name string) (solution.PluginDependency, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, d := range r.deps {
		if d.LocalName() == name {
			return d, true
		}
	}
	return solution.PluginDependency{}, false
}

// TestAPI_PluginPool_ReceivesTheSolutionsGrants proves the environment, auth
// handler and secret grants a submitted solution declares on a plugin reach the
// plugin pool intact. The pool starts a plugin with the grants of the
// dependency it is handed, so a grant lost on the way would silently leave the
// plugin default deny, and one added on the way would hand it access the
// solution never declared.
func TestAPI_PluginPool_ReceivesTheSolutionsGrants(t *testing.T) {
	catalogFetcher, err := catalog.NewPluginFetcher(logr.Discard(), nil, catalog.NewMockPluginSource(
		official.CatalogName,
		catalog.WithResolveFunc(func(_ context.Context, ref catalog.Reference) (catalog.ArtifactInfo, error) {
			ref.Version = semver.MustParse("1.0.0")
			return catalog.ArtifactInfo{Reference: ref, Catalog: official.CatalogName}, nil
		}),
	))
	require.NoError(t, err)
	fetcher := plugin.NewFetcher(plugin.FetcherConfig{
		CatalogFetcher: catalogFetcher,
		Cache:          plugin.NewCache(t.TempDir()),
		Platform:       plugin.CurrentPlatform(),
		Logger:         logr.Discard(),
	})

	cfg := &config.Config{
		HTTPClient: loopbackHTTPClientConfig(),
		APIServer: config.APIServerConfig{
			APIVersion: settings.DefaultAPIVersion,
			Plugins:    config.APIPluginConfig{AllowExternal: true},
		},
	}
	reg := provider.NewRegistry()
	require.NoError(t, reg.Register(staticprovider.New()))

	pool := &recordingPluginPool{}
	srv, err := api.NewServer(
		api.WithServerConfig(cfg),
		api.WithServerVersion("test-dev"),
		api.WithServerRegistry(reg),
		api.WithServerCompositeRegistry(provider.NewCompositeRegistryFromBase(reg)),
		api.WithServerPluginPool(pool),
		api.WithServerPluginFetcher(fetcher),
		api.WithServerOfficialProviders(official.NewRegistry()),
	)
	require.NoError(t, err)
	apiRouter, err := api.SetupMiddleware(t.Context(), srv.Router(), &cfg.APIServer, logr.Discard())
	require.NoError(t, err)
	srv.SetAPIRouter(apiRouter)
	srv.InitAPI()
	endpoints.RegisterAll(srv.API(), srv.Router(), srv.HandlerCtx())
	ts := httptest.NewServer(srv.Router())
	t.Cleanup(ts.Close)

	solURL := serveBuiltinSolutionYAML(t, `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: plugin-grants-api
  version: 1.0.0
bundle:
  plugins:
    - name: granted-plugin
      kind: provider
      version: "^1.0.0"
      env: [DEPLOY_REGION, "DEPLOY_*"]
      authHandlers: [github]
      secrets: [npm-token, "db-*"]
    - name: plain-plugin
      kind: provider
      version: "^1.0.0"
spec:
  resolvers:
    value:
      type: string
      resolve:
        with:
          - provider: granted-plugin
            inputs:
              operation: get
          - provider: plain-plugin
            inputs:
              operation: get
`)

	// The plugins cannot actually be fetched (the mock source has no binary),
	// so the request fails after the pool has been handed the dependencies --
	// which is all this test looks at.
	httpexpect.Default(t, ts.URL).POST("/v1/solutions/run").
		WithJSON(map[string]any{"path": solURL, "lockMode": "bestEffort"}).
		Expect()

	granted, ok := pool.seen("granted-plugin")
	require.True(t, ok, "the pool must be handed the declared plugin")
	assert.Equal(t, []string{"DEPLOY_REGION", "DEPLOY_*"}, granted.Env)
	assert.Equal(t, []string{"github"}, granted.AuthHandlers)
	assert.Equal(t, []string{"npm-token", "db-*"}, granted.Secrets)

	plain, ok := pool.seen("plain-plugin")
	require.True(t, ok)
	assert.Empty(t, plain.Env, "a plugin that declares no grants must not receive any")
	assert.Empty(t, plain.AuthHandlers)
	assert.Empty(t, plain.Secrets)
}

// preloadedPluginServer is an API server over a real version pool that holds
// one preloaded provider, "preloaded-plugin", started with no grants.
type preloadedPluginServer struct {
	url  string
	pool *plugin.VersionPool
}

// newPreloadedPluginServer starts the API server with allowExternal as the
// server's external plugin setting and poolOpts applied to the pool, then
// preloads the provider. The pool has no binary source: a process it would have
// to start fails to fetch, which is how a test tells "the pool tried to start
// one" from "the pool refused".
func newPreloadedPluginServer(t *testing.T, allowExternal bool, poolOpts ...plugin.Option) preloadedPluginServer {
	t.Helper()

	catalogFetcher, err := catalog.NewPluginFetcher(logr.Discard(), nil, catalog.NewMockPluginSource(
		official.CatalogName,
		catalog.WithResolveFunc(func(_ context.Context, ref catalog.Reference) (catalog.ArtifactInfo, error) {
			ref.Version = semver.MustParse("1.0.0")
			return catalog.ArtifactInfo{Reference: ref, Catalog: official.CatalogName}, nil
		}),
	))
	require.NoError(t, err)
	fetcher := plugin.NewFetcher(plugin.FetcherConfig{
		CatalogFetcher: catalogFetcher,
		Cache:          plugin.NewCache(t.TempDir()),
		Platform:       plugin.CurrentPlatform(),
		Logger:         logr.Discard(),
	})

	cfg := &config.Config{
		HTTPClient: loopbackHTTPClientConfig(),
		APIServer: config.APIServerConfig{
			APIVersion: settings.DefaultAPIVersion,
			Plugins:    config.APIPluginConfig{AllowExternal: allowExternal},
		},
	}
	reg := provider.NewRegistry()
	require.NoError(t, reg.Register(staticprovider.New()))
	compositeReg := provider.NewCompositeRegistryFromBase(reg)

	opts := append([]plugin.Option{
		plugin.WithVersionPoolIdleTimeout(0),
		plugin.WithVersionPoolDisableExternal(!allowExternal),
	}, poolOpts...)
	pool := plugin.NewVersionPool(context.Background(), fetcher, compositeReg, opts...)
	t.Cleanup(pool.Shutdown)
	pool.Adopt(
		identity.NewPluginIdentity("preloaded-plugin", official.CatalogName),
		semver.MustParse("1.0.0"),
		nil,
		solution.PluginDependency{Name: "preloaded-plugin", Kind: solution.PluginKindProvider, Catalog: official.CatalogName},
		nil,
	)

	srv, err := api.NewServer(
		api.WithServerConfig(cfg),
		api.WithServerVersion("test-dev"),
		api.WithServerRegistry(reg),
		api.WithServerCompositeRegistry(compositeReg),
		api.WithServerPluginPool(pool),
		api.WithServerPluginFetcher(fetcher),
		api.WithServerOfficialProviders(official.NewRegistry()),
	)
	require.NoError(t, err)
	apiRouter, err := api.SetupMiddleware(t.Context(), srv.Router(), &cfg.APIServer, logr.Discard())
	require.NoError(t, err)
	srv.SetAPIRouter(apiRouter)
	srv.InitAPI()
	endpoints.RegisterAll(srv.API(), srv.Router(), srv.HandlerCtx())
	ts := httptest.NewServer(srv.Router())
	t.Cleanup(ts.Close)

	return preloadedPluginServer{url: ts.URL, pool: pool}
}

// preloadedPluginSolution serves a solution that uses the preloaded provider
// and declares grants (a YAML fragment of bundle.plugins entry fields, or "").
func preloadedPluginSolution(t *testing.T, grants string) string {
	t.Helper()
	return serveBuiltinSolutionYAML(t, `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: preloaded-plugin-grants
  version: 1.0.0
bundle:
  plugins:
    - name: preloaded-plugin
      kind: provider
      version: "^1.0.0"
`+grants+`
spec:
  resolvers:
    value:
      type: string
      resolve:
        with:
          - provider: preloaded-plugin
            inputs:
              operation: get
`)
}

// TestAPI_PreloadedPlugin_GrantsRefusedWhenExternalPluginsDisabled proves that
// on a server that keeps external plugins disabled (the default), a solution
// declaring grants for a plugin the server preloaded is refused with 403 and
// the preloaded process stays in the pool for every other request. Replacing
// it for the request would have been refused after the process was already
// stopped, which lost the provider for every later request until the server
// restarted.
func TestAPI_PreloadedPlugin_GrantsRefusedWhenExternalPluginsDisabled(t *testing.T) {
	srv := newPreloadedPluginServer(t, false)
	e := httpexpect.Default(t, srv.url)

	e.POST("/v1/solutions/run").
		WithJSON(map[string]any{"path": preloadedPluginSolution(t, "      authHandlers: [github]"), "lockMode": "bestEffort"}).
		Expect().
		Status(http.StatusForbidden).
		Body().Contains("external plugins disabled")

	stats := srv.pool.Stats()
	assert.Equal(t, 1, stats.Total, "the preloaded process must still be in the pool")
	assert.Equal(t, 1, stats.Idle)
	assert.Equal(t, 0, stats.Evicted, "it must not have been stopped to make room for a replacement the policy forbids")

	// A solution that declares no grants is not refused for its grants: the pool
	// still hands it the preloaded process. The stand-in process registers no
	// provider, so the run fails further on, for a reason other than the pool.
	e.POST("/v1/solutions/run").
		WithJSON(map[string]any{"path": preloadedPluginSolution(t, ""), "lockMode": "bestEffort"}).
		Expect().
		Body().NotContains("external plugins disabled")

	stats = srv.pool.Stats()
	assert.Equal(t, 1, stats.Total)
	assert.Equal(t, 0, stats.Evicted)
}

// TestAPI_PreloadedPlugin_GrantsRefusedByEverySpawnPolicy proves the same 403
// and the same preserved process when the server does allow external plugins
// but its policy still forbids starting this one: it is not on the allowlist,
// or it is denied outright.
func TestAPI_PreloadedPlugin_GrantsRefusedByEverySpawnPolicy(t *testing.T) {
	tests := []struct {
		name string
		opts []plugin.Option
		// refusesEveryRequest is set when the policy refuses the plugin
		// regardless of grants (a denied plugin), so even a request that
		// declares none is turned away.
		refusesEveryRequest bool
		wantBody            string
	}{
		{
			name: "not on the allowlist",
			opts: []plugin.Option{plugin.WithVersionPoolAllowedPlugins(map[string]catalog.PluginPolicy{
				official.CatalogName: {Plugins: []string{"some-other-plugin"}},
			})},
			wantBody: "may not be started again with them",
		},
		{
			name:                "denied",
			opts:                []plugin.Option{plugin.WithVersionPoolDeniedPlugins(plugin.NewDenyPolicy(plugin.DeniedPlugin(official.CatalogName + "/preloaded-plugin")))},
			refusesEveryRequest: true,
			wantBody:            "plugin is denied by policy",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := newPreloadedPluginServer(t, true, tt.opts...)
			e := httpexpect.Default(t, srv.url)

			e.POST("/v1/solutions/run").
				WithJSON(map[string]any{"path": preloadedPluginSolution(t, "      authHandlers: [github]"), "lockMode": "bestEffort"}).
				Expect().
				Status(http.StatusForbidden).
				Body().Contains(tt.wantBody)

			stats := srv.pool.Stats()
			assert.Equal(t, 1, stats.Total, "the preloaded process must still be in the pool")
			assert.Equal(t, 0, stats.Evicted, "it must not have been stopped to make room for a replacement the policy forbids")

			noGrants := e.POST("/v1/solutions/run").
				WithJSON(map[string]any{"path": preloadedPluginSolution(t, ""), "lockMode": "bestEffort"}).
				Expect()
			if tt.refusesEveryRequest {
				noGrants.Status(http.StatusForbidden).Body().Contains(tt.wantBody)
			} else {
				noGrants.Body().NotContains(tt.wantBody)
			}

			stats = srv.pool.Stats()
			assert.Equal(t, 1, stats.Total)
			assert.Equal(t, 0, stats.Evicted)
		})
	}
}

// TestAPI_PooledPlugin_DifferentGrantsWhileBusyIs409 proves a solution whose
// plugin grants differ from those of a process that is serving another request
// is refused with 409, leaving that process alone; once the process is idle the
// pool replaces it for the new grants instead.
func TestAPI_PooledPlugin_DifferentGrantsWhileBusyIs409(t *testing.T) {
	srv := newPreloadedPluginServer(t, true)
	e := httpexpect.Default(t, srv.url)

	// Another request is using the preloaded process, which holds no grants.
	busy, err := srv.pool.EnsureAndAcquire(t.Context(), []solution.PluginDependency{{
		Name: "preloaded-plugin", Kind: solution.PluginKindProvider, Catalog: official.CatalogName, Version: "1.0.0",
	}})
	require.NoError(t, err)
	released := false
	t.Cleanup(func() {
		if !released {
			busy.Release()
		}
	})

	withGrants := preloadedPluginSolution(t, "      authHandlers: [github]")
	e.POST("/v1/solutions/run").
		WithJSON(map[string]any{"path": withGrants, "lockMode": "bestEffort"}).
		Expect().
		Status(http.StatusConflict).
		Body().Contains("different env, authHandlers or secrets grants")

	stats := srv.pool.Stats()
	assert.Equal(t, 1, stats.Total, "the busy process must be left alone")
	assert.Equal(t, 1, stats.Active, "and keep serving the request that holds it")
	assert.Equal(t, 0, stats.Evicted)

	// A request that declares the grants the process already has shares it.
	e.POST("/v1/solutions/run").
		WithJSON(map[string]any{"path": preloadedPluginSolution(t, ""), "lockMode": "bestEffort"}).
		Expect().
		Body().NotContains("different env, authHandlers or secrets grants")

	// Once nothing is using the process, the same request is not a conflict:
	// the pool replaces the idle process (the stand-in has no binary
	// to start again, so the run fails for that reason, not with 409).
	busy.Release()
	released = true

	resp := e.POST("/v1/solutions/run").
		WithJSON(map[string]any{"path": withGrants, "lockMode": "bestEffort"}).
		Expect()
	resp.Body().NotContains("different env, authHandlers or secrets grants")
	raw := resp.Raw()
	defer func() { _ = raw.Body.Close() }()
	assert.NotEqual(t, http.StatusConflict, raw.StatusCode)
	assert.Equal(t, 1, srv.pool.Stats().Evicted, "the idle process must have been replaced for the new grants")
}
