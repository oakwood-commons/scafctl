// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package endpoints

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2/humatest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/oakwood-commons/scafctl/pkg/api"
	"github.com/oakwood-commons/scafctl/pkg/api/middleware"
	"github.com/oakwood-commons/scafctl/pkg/config"
)

func TestRegisterEvalEndpoints_CEL(t *testing.T) {
	_, testAPI := humatest.New(t)
	hctx := newTestHandlerContext(t)
	RegisterEvalEndpoints(testAPI, hctx, "/v1")

	resp := testAPI.Post("/v1/eval/cel", strings.NewReader(`{"expression": "1 + 2"}`), "Content-Type: application/json")
	require.Equal(t, http.StatusOK, resp.Code)
	assert.Contains(t, resp.Body.String(), "result")
}

func TestRegisterEvalEndpoints_CEL_EmptyExpression(t *testing.T) {
	_, testAPI := humatest.New(t)
	hctx := newTestHandlerContext(t)
	RegisterEvalEndpoints(testAPI, hctx, "/v1")

	resp := testAPI.Post("/v1/eval/cel", strings.NewReader(`{"expression": ""}`), "Content-Type: application/json")
	assert.Equal(t, http.StatusBadRequest, resp.Code)
}

func TestRegisterEvalEndpoints_CEL_WithData(t *testing.T) {
	_, testAPI := humatest.New(t)
	hctx := newTestHandlerContext(t)
	RegisterEvalEndpoints(testAPI, hctx, "/v1")

	resp := testAPI.Post("/v1/eval/cel", strings.NewReader(`{"expression": "_.x + _.y", "data": {"x": 1, "y": 2}}`), "Content-Type: application/json")
	require.Equal(t, http.StatusOK, resp.Code)
	assert.Contains(t, resp.Body.String(), "result")
}

func TestRegisterEvalEndpoints_CEL_InvalidExpression(t *testing.T) {
	_, testAPI := humatest.New(t)
	hctx := newTestHandlerContext(t)
	RegisterEvalEndpoints(testAPI, hctx, "/v1")

	resp := testAPI.Post("/v1/eval/cel", strings.NewReader(`{"expression": "???invalid"}`), "Content-Type: application/json")
	assert.Equal(t, http.StatusBadRequest, resp.Code)
}

func TestRegisterEvalEndpoints_Template(t *testing.T) {
	_, testAPI := humatest.New(t)
	hctx := newTestHandlerContext(t)
	RegisterEvalEndpoints(testAPI, hctx, "/v1")

	resp := testAPI.Post("/v1/eval/template", strings.NewReader(`{"template": "Hello {{ .name }}", "data": {"name": "World"}}`), "Content-Type: application/json")
	require.Equal(t, http.StatusOK, resp.Code)
	assert.Contains(t, resp.Body.String(), "Hello World")
}

func TestRegisterEvalEndpoints_Template_EmptyTemplate(t *testing.T) {
	_, testAPI := humatest.New(t)
	hctx := newTestHandlerContext(t)
	RegisterEvalEndpoints(testAPI, hctx, "/v1")

	resp := testAPI.Post("/v1/eval/template", strings.NewReader(`{"template": ""}`), "Content-Type: application/json")
	assert.Equal(t, http.StatusBadRequest, resp.Code)
}

func TestRegisterEvalEndpoints_Template_InvalidSyntax(t *testing.T) {
	_, testAPI := humatest.New(t)
	hctx := newTestHandlerContext(t)
	RegisterEvalEndpoints(testAPI, hctx, "/v1")

	resp := testAPI.Post("/v1/eval/template", strings.NewReader(`{"template": "{{ .bad }"}`), "Content-Type: application/json")
	assert.Equal(t, http.StatusBadRequest, resp.Code)
}

func TestRegisterEvalEndpoints_Template_MissingKeyDefault(t *testing.T) {
	_, testAPI := humatest.New(t)
	hctx := newTestHandlerContext(t)
	RegisterEvalEndpoints(testAPI, hctx, "/v1")

	// With missingKey=default, missing keys should print "<no value>" instead of erroring
	resp := testAPI.Post("/v1/eval/template", strings.NewReader(`{"template": "Hello {{ .missing }}", "missingKey": "default"}`), "Content-Type: application/json")
	require.Equal(t, http.StatusOK, resp.Code)
	assert.Contains(t, resp.Body.String(), "<no value>")
}

func TestRegisterEvalEndpoints_Template_MissingKeyError(t *testing.T) {
	_, testAPI := humatest.New(t)
	hctx := newTestHandlerContext(t)
	RegisterEvalEndpoints(testAPI, hctx, "/v1")

	// Default missingKey is error -- missing keys should return 400
	resp := testAPI.Post("/v1/eval/template", strings.NewReader(`{"template": "Hello {{ .missing }}", "data": {}}`), "Content-Type: application/json")
	assert.Equal(t, http.StatusBadRequest, resp.Code)
}

func TestRegisterEvalEndpoints_RequestMetadata(t *testing.T) {
	t.Run("unauthenticated default __request in CEL and template", func(t *testing.T) {
		_, testAPI := humatest.New(t)
		hctx := newTestHandlerContext(t)
		RegisterEvalEndpoints(testAPI, hctx, "/v1")

		celResp := testAPI.Post("/v1/eval/cel", strings.NewReader(`{"expression": "__request.authenticated ? __request.callerType : 'anon'"}`), "Content-Type: application/json")
		require.Equal(t, http.StatusOK, celResp.Code)
		assert.Contains(t, celResp.Body.String(), `"result":"anon"`)

		tmplResp := testAPI.Post("/v1/eval/template", strings.NewReader(`{"template": "{{ if .__request.authenticated }}auth{{ else }}anon{{ end }}"}`), "Content-Type: application/json")
		require.Equal(t, http.StatusOK, tmplResp.Code)
		assert.Contains(t, tmplResp.Body.String(), `"output":"anon"`)
	})

	t.Run("authenticated RequestContext middleware populates __request", func(t *testing.T) {
		router, testAPI := humatest.New(t)
		hctx := newTestHandlerContext(t)
		RegisterEvalEndpoints(testAPI, hctx, "/v1")

		reqMw := middleware.RequestContext(middleware.RequestContextOptions{
			AllowedHeaders: []string{"X-Tenant-ID"},
		})
		wrapped := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ctx := middleware.WithAuthClaims(r.Context(), &middleware.AuthClaims{
				Subject:  "sub-eval",
				TenantID: "tid-eval",
				Roles:    []string{"Eval.Run"},
			})
			reqMw(router).ServeHTTP(w, r.WithContext(ctx))
		})

		celReq := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/v1/eval/cel", strings.NewReader(`{"expression": "__request.callerType + ':' + __request.headers['x-tenant-id'] + ':' + string(__request.claims.sub)"}`))
		celReq.Header.Set("Content-Type", "application/json")
		celReq.Header.Set("X-Tenant-ID", "acme")
		celReq.Header.Set("Authorization", "Bearer top-secret")
		celRR := httptest.NewRecorder()
		wrapped.ServeHTTP(celRR, celReq)
		require.Equal(t, http.StatusOK, celRR.Code)
		assert.Contains(t, celRR.Body.String(), `"result":"user:acme:sub-eval"`)

		tmplReq := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/v1/eval/template", strings.NewReader(`{"template": "{{ if .__request.authenticated }}{{ .__request.method }} {{ .__request.path }} {{ index .__request.headers \"x-tenant-id\" }}{{ end }}"}`))
		tmplReq.Header.Set("Content-Type", "application/json")
		tmplReq.Header.Set("X-Tenant-ID", "acme")
		tmplRR := httptest.NewRecorder()
		wrapped.ServeHTTP(tmplRR, tmplReq)
		require.Equal(t, http.StatusOK, tmplRR.Code)
		assert.Contains(t, tmplRR.Body.String(), `"output":"POST /v1/eval/template acme"`)
	})
}

func BenchmarkCELEvalEndpoint(b *testing.B) {
	_, testAPI := humatest.New(b)
	var shutting int32
	hctx := &api.HandlerContext{
		Config:         &config.Config{},
		IsShuttingDown: &shutting,
		StartTime:      time.Now(),
	}
	RegisterEvalEndpoints(testAPI, hctx, "/v1")
	for b.Loop() {
		testAPI.Post("/v1/eval/cel", strings.NewReader(`{"expression": "1 + 2"}`), "Content-Type: application/json")
	}
}
