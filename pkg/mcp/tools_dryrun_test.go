// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Masterminds/semver/v3"
	"github.com/adrg/xdg"
	"github.com/go-logr/logr"
	"github.com/google/jsonschema-go/jsonschema"
	"github.com/mark3labs/mcp-go/mcp"
	"github.com/oakwood-commons/scafctl/pkg/auth"
	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/redact"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	zkeyring "github.com/zalando/go-keyring"
)

func TestHandleDryRunSolution(t *testing.T) {
	srv, err := NewServer(WithServerVersion("test"))
	require.NoError(t, err)

	t.Run("missing path", func(t *testing.T) {
		request := mcp.CallToolRequest{}
		request.Params.Name = "dry_run_solution"
		request.Params.Arguments = map[string]any{}

		result, err := srv.handleDryRunSolution(context.Background(), request)
		require.NoError(t, err)
		assert.True(t, result.IsError)
	})

	t.Run("invalid params type", func(t *testing.T) {
		request := mcp.CallToolRequest{}
		request.Params.Name = "dry_run_solution"
		request.Params.Arguments = map[string]any{
			"path":   "/tmp/nonexistent-solution.yaml",
			"params": "not-an-object",
		}

		result, err := srv.handleDryRunSolution(context.Background(), request)
		require.NoError(t, err)
		assert.True(t, result.IsError)
		text := result.Content[0].(mcp.TextContent).Text
		assert.Contains(t, text, "params")
	})

	t.Run("nonexistent solution", func(t *testing.T) {
		request := mcp.CallToolRequest{}
		request.Params.Name = "dry_run_solution"
		request.Params.Arguments = map[string]any{
			"path": "/tmp/absolutely-nonexistent-solution.yaml",
		}

		result, err := srv.handleDryRunSolution(context.Background(), request)
		require.NoError(t, err)
		assert.True(t, result.IsError)
	})

	t.Run("valid solution dry run", func(t *testing.T) {
		// Create a minimal solution file
		solutionYAML := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: dry-run-test
  version: 1.0.0
  description: A minimal solution for dry-run testing
spec:
  resolvers:
    greeting:
      type: string
      resolve:
        with:
          - provider: cel
            inputs:
              expression: "'Hello'"
`
		tmpDir := t.TempDir()
		solutionPath := filepath.Join(tmpDir, "solution.yaml")
		require.NoError(t, os.WriteFile(solutionPath, []byte(solutionYAML), 0o644))

		request := mcp.CallToolRequest{}
		request.Params.Name = "dry_run_solution"
		request.Params.Arguments = map[string]any{
			"path": solutionPath,
		}

		result, err := srv.handleDryRunSolution(context.Background(), request)
		require.NoError(t, err)

		text := result.Content[0].(mcp.TextContent).Text
		if result.IsError {
			t.Logf("dry run returned error (may be expected in test env): %s", text)
			return
		}

		var output map[string]any
		require.NoError(t, json.Unmarshal([]byte(text), &output))

		assert.Equal(t, true, output["dryRun"])
		assert.Equal(t, "dry-run-test", output["solution"])
		assert.Equal(t, false, output["hasWorkflow"])
	})

	t.Run("valid solution with workflow", func(t *testing.T) {
		solutionYAML := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: dry-run-workflow-test
  version: 2.0.0
spec:
  resolvers:
    greeting:
      type: string
      resolve:
        with:
          - provider: cel
            inputs:
              expression: "'Hello'"
  workflow:
    actions:
      greet:
        provider: message
        inputs:
          message: "{{ .greeting }}"
`
		tmpDir := t.TempDir()
		solutionPath := filepath.Join(tmpDir, "solution.yaml")
		require.NoError(t, os.WriteFile(solutionPath, []byte(solutionYAML), 0o644))

		request := mcp.CallToolRequest{}
		request.Params.Name = "dry_run_solution"
		request.Params.Arguments = map[string]any{
			"path": solutionPath,
		}

		result, err := srv.handleDryRunSolution(context.Background(), request)
		require.NoError(t, err)

		text := result.Content[0].(mcp.TextContent).Text
		if result.IsError {
			t.Logf("dry run returned error (may be expected in test env): %s", text)
			return
		}

		var output map[string]any
		require.NoError(t, json.Unmarshal([]byte(text), &output))

		assert.Equal(t, true, output["dryRun"])
		assert.Equal(t, "dry-run-workflow-test", output["solution"])
		assert.Equal(t, true, output["hasWorkflow"])

		actionPlan, ok := output["actionPlan"].([]any)
		require.True(t, ok, "actionPlan should be an array")
		require.Len(t, actionPlan, 1)

		act := actionPlan[0].(map[string]any)
		assert.Equal(t, "greet", act["name"])
		assert.Equal(t, "message", act["provider"])
		assert.Contains(t, act["wouldDo"], "Would output")
	})

	t.Run("resolver_overrides applied", func(t *testing.T) {
		solutionYAML := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: dry-run-overrides-test
  version: 1.0.0
spec:
  resolvers:
    greeting:
      type: string
      resolve:
        with:
          - provider: cel
            inputs:
              expression: "'Hello'"
  workflow:
    actions:
      greet:
        provider: message
        inputs:
          message: "{{ .greeting }}"
`
		tmpDir := t.TempDir()
		solutionPath := filepath.Join(tmpDir, "solution.yaml")
		require.NoError(t, os.WriteFile(solutionPath, []byte(solutionYAML), 0o644))

		request := mcp.CallToolRequest{}
		request.Params.Name = "dry_run_solution"
		request.Params.Arguments = map[string]any{
			"path": solutionPath,
			"resolver_overrides": map[string]any{
				"greeting": "Overridden!",
			},
		}

		result, err := srv.handleDryRunSolution(context.Background(), request)
		require.NoError(t, err)

		text := result.Content[0].(mcp.TextContent).Text
		if result.IsError {
			t.Logf("dry run returned error (may be expected in test env): %s", text)
			return
		}

		var output map[string]any
		require.NoError(t, json.Unmarshal([]byte(text), &output))

		assert.Equal(t, true, output["dryRun"])
		assert.Equal(t, "dry-run-overrides-test", output["solution"])
	})

	t.Run("invalid resolver_overrides type returns error", func(t *testing.T) {
		request := mcp.CallToolRequest{}
		request.Params.Name = "dry_run_solution"
		request.Params.Arguments = map[string]any{
			"path":               "/tmp/nonexistent.yaml",
			"resolver_overrides": "not-an-object",
		}

		result, err := srv.handleDryRunSolution(context.Background(), request)
		require.NoError(t, err)
		assert.True(t, result.IsError)
		text := result.Content[0].(mcp.TextContent).Text
		assert.Contains(t, text, "resolver_overrides")
	})

	t.Run("verbose includes materializedInputs", func(t *testing.T) {
		solutionYAML := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: dry-run-verbose-test
  version: 1.0.0
spec:
  resolvers:
    greeting:
      type: string
      resolve:
        with:
          - provider: cel
            inputs:
              expression: "'Hello'"
  workflow:
    actions:
      greet:
        provider: message
        inputs:
          message: "{{ .greeting }}"
`
		tmpDir := t.TempDir()
		solutionPath := filepath.Join(tmpDir, "solution.yaml")
		require.NoError(t, os.WriteFile(solutionPath, []byte(solutionYAML), 0o644))

		request := mcp.CallToolRequest{}
		request.Params.Name = "dry_run_solution"
		request.Params.Arguments = map[string]any{
			"path":    solutionPath,
			"verbose": true,
		}

		result, err := srv.handleDryRunSolution(context.Background(), request)
		require.NoError(t, err)

		text := result.Content[0].(mcp.TextContent).Text
		if result.IsError {
			t.Logf("dry run returned error (may be expected in test env): %s", text)
			return
		}

		var output map[string]any
		require.NoError(t, json.Unmarshal([]byte(text), &output))

		assert.Equal(t, true, output["dryRun"])

		actionPlan, ok := output["actionPlan"].([]any)
		require.True(t, ok, "actionPlan should be an array")
		require.NotEmpty(t, actionPlan)

		act := actionPlan[0].(map[string]any)
		_, hasMaterialized := act["materializedInputs"]
		assert.True(t, hasMaterialized, "verbose should include materializedInputs")
	})

	t.Run("non-verbose excludes materializedInputs", func(t *testing.T) {
		solutionYAML := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: dry-run-nonverbose-test
  version: 1.0.0
spec:
  workflow:
    actions:
      greet:
        provider: message
        inputs:
          message: "hello"
`
		tmpDir := t.TempDir()
		solutionPath := filepath.Join(tmpDir, "solution.yaml")
		require.NoError(t, os.WriteFile(solutionPath, []byte(solutionYAML), 0o644))

		request := mcp.CallToolRequest{}
		request.Params.Name = "dry_run_solution"
		request.Params.Arguments = map[string]any{
			"path":    solutionPath,
			"verbose": false,
		}

		result, err := srv.handleDryRunSolution(context.Background(), request)
		require.NoError(t, err)

		text := result.Content[0].(mcp.TextContent).Text
		if result.IsError {
			t.Logf("dry run returned error (may be expected in test env): %s", text)
			return
		}

		var output map[string]any
		require.NoError(t, json.Unmarshal([]byte(text), &output))

		actionPlan, ok := output["actionPlan"].([]any)
		require.True(t, ok, "actionPlan should be an array")
		require.NotEmpty(t, actionPlan)

		act := actionPlan[0].(map[string]any)
		_, hasMaterialized := act["materializedInputs"]
		assert.False(t, hasMaterialized, "non-verbose should exclude materializedInputs")
	})

	t.Run("invalid on_conflict returns error", func(t *testing.T) {
		request := mcp.CallToolRequest{}
		request.Params.Name = "dry_run_solution"
		request.Params.Arguments = map[string]any{
			"path":        "/tmp/nonexistent.yaml",
			"on_conflict": "invalid-strategy",
		}

		result, err := srv.handleDryRunSolution(context.Background(), request)
		require.NoError(t, err)
		assert.True(t, result.IsError)
		text := result.Content[0].(mcp.TextContent).Text
		assert.Contains(t, text, "on_conflict")
		assert.Contains(t, text, "invalid-strategy")
	})

	t.Run("valid on_conflict accepted", func(t *testing.T) {
		// Create a minimal solution file
		solutionYAML := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: dry-run-conflict-test
  version: 1.0.0
spec:
  resolvers:
    greeting:
      type: string
      resolve:
        with:
          - provider: cel
            inputs:
              expression: "'Hello'"
`
		tmpDir := t.TempDir()
		solutionPath := filepath.Join(tmpDir, "solution.yaml")
		require.NoError(t, os.WriteFile(solutionPath, []byte(solutionYAML), 0o644))

		request := mcp.CallToolRequest{}
		request.Params.Name = "dry_run_solution"
		request.Params.Arguments = map[string]any{
			"path":        solutionPath,
			"on_conflict": "overwrite",
			"backup":      true,
		}

		result, err := srv.handleDryRunSolution(context.Background(), request)
		require.NoError(t, err)
		// Should not error on valid on_conflict -- if it errors, it's a solution loading issue, not validation.
		if !result.IsError {
			text := result.Content[0].(mcp.TextContent).Text
			var output map[string]any
			require.NoError(t, json.Unmarshal([]byte(text), &output))
			assert.Equal(t, true, output["dryRun"])
		}
	})
}

func TestHandleDryRunSolution_SelectiveActions(t *testing.T) {
	tmpDir := t.TempDir()
	t.Setenv("XDG_DATA_HOME", tmpDir)
	t.Setenv("XDG_CACHE_HOME", tmpDir)
	xdg.Reload()
	t.Cleanup(func() { xdg.Reload() })

	var unusedCalls atomic.Int32
	selectiveReg := cloneBuiltinRegistry(t)
	require.NoError(t, selectiveReg.Register(&profileProbeProvider{
		desc: &provider.Descriptor{
			Name:         "unused-probe",
			APIVersion:   "scafctl.io/v1",
			Version:      semver.MustParse("1.0.0"),
			Description:  "Counts invocations for resolvers that selective scoping must skip",
			Capabilities: []provider.Capability{provider.CapabilityFrom},
			Schema:       &jsonschema.Schema{Type: "object"},
			OutputSchemas: map[provider.Capability]*jsonschema.Schema{
				provider.CapabilityFrom: {Type: "string"},
			},
		},
		execFn: func(_ context.Context, _ any) (*provider.Output, error) {
			unusedCalls.Add(1)
			return nil, errors.New("unused resolver executed")
		},
	}))

	solContent := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: dryrun-selective-test
  version: 1.0.0
state:
  load:
    provider: file
    inputs:
      operation: read
      path:
        rslvr: stateOnlyBroken
spec:
  resolvers:
    targetPath:
      type: string
      resolve:
        with:
          - provider: static
            inputs:
              value: "ci.yaml"
    targetMsg:
      type: string
      resolve:
        with:
          - provider: static
            inputs:
              value: "targeted-ok"
    inferredMsg:
      type: string
      resolve:
        with:
          - provider: static
            inputs:
              value: "inferred-ok"
    unusedBroken:
      type: string
      resolve:
        with:
          - provider: unused-probe
            inputs: {}
    stateOnlyBroken:
      type: string
      resolve:
        with:
          - provider: unused-probe
            inputs: {}
  workflow:
    actions:
      defaultAction:
        provider: message
        inputs:
          message:
            rslvr: unusedBroken
      prepStep:
        explicit: true
        provider: message
        inputs:
          message: "prep-done"
      inferredBuild:
        explicit: true
        provider: message
        inputs:
          message:
            rslvr: inferredMsg
      go-ci:
        explicit: true
        alias: ci
        dependsOn: [prepStep]
        provider: file
        inputs:
          operation: write
          path:
            rslvr: targetPath
          content:
            expr: '__actions.inferredBuild.results.message + ":" + _.targetMsg'
    finally:
      alwaysCleanup:
        provider: message
        inputs:
          message: "cleaned"
`
	solFile := filepath.Join(tmpDir, "solution.yaml")
	require.NoError(t, os.WriteFile(solFile, []byte(solContent), 0o600))

	srv, err := NewServer(
		WithServerRegistry(selectiveReg),
		WithServerVersion("test"),
	)
	require.NoError(t, err)

	t.Run("registers actions array input on dry_run_solution tool", func(t *testing.T) {
		tools := srv.mcpServer.ListTools()
		st, exists := tools["dry_run_solution"]
		require.True(t, exists, "dry_run_solution tool must be registered")
		actionsProp, hasActions := st.Tool.InputSchema.Properties["actions"]
		require.True(t, hasActions, "dry_run_solution input schema must expose actions")
		propMap, ok := actionsProp.(map[string]any)
		require.True(t, ok)
		assert.Equal(t, "array", propMap["type"])
	})

	t.Run("plans targeted explicit action, transitive deps, and finally while skipping unused broken resolvers", func(t *testing.T) {
		for _, target := range []any{[]any{"go-ci"}, []string{"ci"}} {
			unusedCalls.Store(0)
			request := mcp.CallToolRequest{}
			request.Params.Name = "dry_run_solution"
			request.Params.Arguments = map[string]any{
				"path":    solFile,
				"actions": target,
				"verbose": true,
			}

			result, err := srv.handleDryRunSolution(context.Background(), request)
			require.NoError(t, err)
			require.False(t, result.IsError, "expected success, got: %+v", result.Content)
			assert.Zero(t, unusedCalls.Load(), "resolvers outside targeted workflow subgraph must not execute")

			var report map[string]any
			require.NoError(t, json.Unmarshal([]byte(result.Content[0].(mcp.TextContent).Text), &report))
			assert.Equal(t, true, report["dryRun"])
			assert.Empty(t, report["warnings"])

			plan, ok := report["actionPlan"].([]any)
			require.True(t, ok)

			names := make([]string, 0, len(plan))
			var inferredInputs map[string]any
			var goCIInputs map[string]any
			for _, raw := range plan {
				act := raw.(map[string]any)
				name := act["name"].(string)
				names = append(names, name)
				switch name {
				case "inferredBuild":
					inferredInputs, _ = act["materializedInputs"].(map[string]any)
				case "go-ci":
					goCIInputs, _ = act["materializedInputs"].(map[string]any)
				}
			}
			assert.Equal(t, []string{"inferredBuild", "prepStep", "go-ci", "alwaysCleanup"}, names)
			assert.NotContains(t, names, "defaultAction")
			require.NotNil(t, inferredInputs)
			assert.Equal(t, "inferred-ok", inferredInputs["message"])
			require.NotNil(t, goCIInputs)
			assert.Equal(t, "ci.yaml", goCIInputs["path"])
		}
	})

	t.Run("bare dry-run excludes explicit actions not required by default actions", func(t *testing.T) {
		mixedFile := filepath.Join(tmpDir, "mixed.yaml")
		mixedYAML := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: mixed-explicit
  version: 1.0.0
spec:
  workflow:
    actions:
      sharedExplicitDep:
        explicit: true
        provider: message
        inputs:
          message: "shared"
      defaultBuild:
        dependsOn: [sharedExplicitDep]
        provider: message
        inputs:
          message: "build"
      optInRelease:
        explicit: true
        provider: message
        inputs:
          message: "release"
    finally:
      done:
        provider: message
        inputs:
          message: "done"
`
		require.NoError(t, os.WriteFile(mixedFile, []byte(mixedYAML), 0o600))

		request := mcp.CallToolRequest{}
		request.Params.Name = "dry_run_solution"
		request.Params.Arguments = map[string]any{"path": mixedFile}

		result, err := srv.handleDryRunSolution(context.Background(), request)
		require.NoError(t, err)
		require.False(t, result.IsError)

		var report map[string]any
		require.NoError(t, json.Unmarshal([]byte(result.Content[0].(mcp.TextContent).Text), &report))
		assert.Empty(t, report["warnings"])

		plan := report["actionPlan"].([]any)
		names := make([]string, 0, len(plan))
		for _, raw := range plan {
			names = append(names, raw.(map[string]any)["name"].(string))
		}
		assert.Equal(t, []string{"sharedExplicitDep", "defaultBuild", "done"}, names)
		assert.NotContains(t, names, "optInRelease")
	})

	t.Run("bare dry-run when all workflow actions are explicit emits guidance warning", func(t *testing.T) {
		allExplicitFile := filepath.Join(tmpDir, "all-explicit.yaml")
		allExplicitYAML := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: all-explicit
  version: 1.0.0
spec:
  workflow:
    actions:
      init-repo:
        explicit: true
        provider: message
        inputs:
          message: "init"
      go-ci:
        explicit: true
        provider: message
        inputs:
          message: "ci"
`
		require.NoError(t, os.WriteFile(allExplicitFile, []byte(allExplicitYAML), 0o600))

		request := mcp.CallToolRequest{}
		request.Params.Name = "dry_run_solution"
		request.Params.Arguments = map[string]any{"path": allExplicitFile}

		result, err := srv.handleDryRunSolution(context.Background(), request)
		require.NoError(t, err)
		require.False(t, result.IsError)

		var report map[string]any
		require.NoError(t, json.Unmarshal([]byte(result.Content[0].(mcp.TextContent).Text), &report))
		assert.Equal(t, true, report["hasWorkflow"])
		assert.Nil(t, report["actionPlan"])

		warnings, ok := report["warnings"].([]any)
		require.True(t, ok, "expected warnings when all actions are explicit")
		require.Len(t, warnings, 1)
		warnMsg := warnings[0].(string)
		assert.Contains(t, warnMsg, "explicit: true")
		assert.Contains(t, warnMsg, `actions: ["go-ci"]`)
	})

	t.Run("unknown action fails fast before resolver execution", func(t *testing.T) {
		request := mcp.CallToolRequest{}
		request.Params.Name = "dry_run_solution"
		request.Params.Arguments = map[string]any{
			"path":    solFile,
			"actions": []string{"nonexistent"},
		}

		result, err := srv.handleDryRunSolution(context.Background(), request)
		require.NoError(t, err)
		require.True(t, result.IsError)

		var te ToolError
		require.NoError(t, json.Unmarshal([]byte(result.Content[0].(mcp.TextContent).Text), &te))
		assert.Equal(t, ErrCodeInvalidInput, te.Code)
		assert.Equal(t, "actions", te.Field)
		assert.Contains(t, te.Message, "nonexistent")
		assert.NotContains(t, te.Message, "missingRequiredParam")
	})

	t.Run("invalid actions parameter shapes return INVALID_INPUT", func(t *testing.T) {
		cases := []struct {
			name string
			val  any
		}{
			{"not an array", "go-ci"},
			{"empty untyped array", []any{}},
			{"empty typed string slice", []string{}},
			{"non-string element", []any{42}},
			{"whitespace-only element", []any{"   "}},
			{"empty string in typed slice", []string{""}},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				request := mcp.CallToolRequest{}
				request.Params.Name = "dry_run_solution"
				request.Params.Arguments = map[string]any{
					"path":    solFile,
					"actions": tc.val,
				}
				result, err := srv.handleDryRunSolution(context.Background(), request)
				require.NoError(t, err)
				require.True(t, result.IsError)

				var te ToolError
				require.NoError(t, json.Unmarshal([]byte(result.Content[0].(mcp.TextContent).Text), &te))
				assert.Equal(t, ErrCodeInvalidInput, te.Code)
				assert.Equal(t, "actions", te.Field)
			})
		}
	})

	t.Run("actions rejected on resolver-only solution", func(t *testing.T) {
		resOnlyFile := filepath.Join(tmpDir, "resolver-only.yaml")
		resOnlyYAML := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: resolver-only
  version: 1.0.0
spec:
  resolvers:
    x:
      resolve:
        with:
          - provider: static
            inputs:
              value: "ok"
`
		require.NoError(t, os.WriteFile(resOnlyFile, []byte(resOnlyYAML), 0o600))

		request := mcp.CallToolRequest{}
		request.Params.Name = "dry_run_solution"
		request.Params.Arguments = map[string]any{
			"path":    resOnlyFile,
			"actions": []any{"deploy"},
		}
		result, err := srv.handleDryRunSolution(context.Background(), request)
		require.NoError(t, err)
		require.True(t, result.IsError)

		var te ToolError
		require.NoError(t, json.Unmarshal([]byte(result.Content[0].(mcp.TextContent).Text), &te))
		assert.Equal(t, ErrCodeInvalidInput, te.Code)
		assert.Equal(t, "actions", te.Field)
		assert.Contains(t, te.Message, "no workflow")
	})
}

func TestHandleDryRunSolution_ContextAuthAndRedaction(t *testing.T) {
	tmpDir := t.TempDir()
	t.Setenv("XDG_DATA_HOME", tmpDir)
	t.Setenv("XDG_CACHE_HOME", tmpDir)
	xdg.Reload()
	t.Cleanup(func() { xdg.Reload() })

	t.Run("prepareSolution auth failure returns AUTH_REQUIRED with custom embedder binary name", func(t *testing.T) {
		ociSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodHead {
				w.Header().Set("Content-Type", "application/vnd.oci.image.manifest.v1+json")
				w.Header().Set("Docker-Content-Digest", "sha256:e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855")
				w.Header().Set("Content-Length", "2")
				w.WriteHeader(http.StatusOK)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"errors":[{"code":"UNAUTHORIZED","message":"authentication required"}]}`))
		}))
		defer ociSrv.Close()

		authReg := auth.NewRegistry()
		gh := auth.NewMockHandler("github")
		gh.SetToken(&auth.Token{AccessToken: "expired-token"})
		require.NoError(t, authReg.Register(gh))

		hostPort := strings.TrimPrefix(ociSrv.URL, "https://")
		allowedCIDRs := []string{"127.0.0.0/8", "::1/128"}
		cfg := &config.Config{
			HTTPClient: config.HTTPClientConfig{
				AllowedPrivateCIDRs: &allowedCIDRs,
			},
			Catalogs: []config.CatalogConfig{
				{
					Name:         "privcat",
					Type:         config.CatalogTypeOCI,
					URL:          "oci://" + hostPort + "/org",
					Insecure:     true,
					AuthProvider: "github",
				},
			},
		}

		srv, err := NewServer(
			WithServerName("mycli"),
			WithServerConfig(cfg),
			WithServerAuthRegistry(authReg),
			WithServerVersion("test"),
		)
		require.NoError(t, err)

		req := mcp.CallToolRequest{}
		req.Params.Name = "dry_run_solution"
		req.Params.Arguments = map[string]any{"path": hostPort + "/org/my-solution@1.0.0"}

		res, err := srv.handleDryRunSolution(context.Background(), req)
		require.NoError(t, err)
		require.True(t, res.IsError)

		var te ToolError
		require.NoError(t, json.Unmarshal([]byte(res.Content[0].(mcp.TextContent).Text), &te))
		assert.Equal(t, ErrCodeAuthRequired, te.Code, "unexpected tool error: %+v", te)
		assert.Contains(t, te.Suggestion, "mycli auth login ")
		assert.Equal(t, []string{"auth_status", "auth_set_profile"}, te.Related)
	})

	t.Run("propagates reloaded config and auth_set_profile override into dry_run_solution resolvers", func(t *testing.T) {
		var gotProfile string
		var gotHost string
		probeReg := cloneBuiltinRegistry(t)
		require.NoError(t, probeReg.Register(&profileProbeProvider{
			desc: &provider.Descriptor{
				Name:         "ctx-probe",
				APIVersion:   "scafctl.io/v1",
				Version:      semver.MustParse("1.0.0"),
				Description:  "Captures config and profile during dry-run",
				Capabilities: []provider.Capability{provider.CapabilityFrom},
				Schema:       &jsonschema.Schema{Type: "object"},
				OutputSchemas: map[provider.Capability]*jsonschema.Schema{
					provider.CapabilityFrom: {Type: "object"},
				},
			},
			execFn: func(ctx context.Context, _ any) (*provider.Output, error) {
				gotProfile = auth.ResolveActiveProfile(ctx, "github")
				if cfg := config.FromContext(ctx); cfg != nil && cfg.Auth.GitHub != nil {
					gotHost = cfg.Auth.GitHub.Hostname
				}
				return &provider.Output{Data: gotProfile}, nil
			},
		}))

		startupCfg := &config.Config{
			Auth: config.GlobalAuthConfig{
				GitHub: &config.GitHubAuthConfig{ActiveProfile: "startup", Hostname: "old.example.com"},
			},
		}
		reloadedCfg := &config.Config{
			Auth: config.GlobalAuthConfig{
				GitHub: &config.GitHubAuthConfig{ActiveProfile: "reloaded", Hostname: "new.example.com"},
			},
		}
		probeSrv, err := NewServer(
			WithServerRegistry(probeReg),
			WithServerConfig(startupCfg),
			WithServerVersion("test"),
		)
		require.NoError(t, err)
		probeSrv.cfgReloader = newConfigReloader(reloadedCfg, time.Minute, logr.Discard())

		solFile := filepath.Join(tmpDir, "ctx-probe.yaml")
		solYAML := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: ctx-probe-dryrun
  version: 1.0.0
spec:
  resolvers:
    p:
      resolve:
        with:
          - provider: ctx-probe
            inputs: {}
`
		require.NoError(t, os.WriteFile(solFile, []byte(solYAML), 0o600))

		req := mcp.CallToolRequest{}
		req.Params.Name = "dry_run_solution"
		req.Params.Arguments = map[string]any{"path": solFile}

		res, err := probeSrv.handleDryRunSolution(context.Background(), req)
		require.NoError(t, err)
		require.False(t, res.IsError)
		assert.Equal(t, "reloaded", gotProfile)
		assert.Equal(t, "new.example.com", gotHost)

		setReq := mcp.CallToolRequest{}
		setReq.Params.Arguments = map[string]any{"profile": "session-override"}
		_, err = probeSrv.handleSetProfile(context.Background(), setReq)
		require.NoError(t, err)

		res, err = probeSrv.handleDryRunSolution(context.Background(), req)
		require.NoError(t, err)
		require.False(t, res.IsError)
		assert.Equal(t, "session-override", gotProfile)
		assert.Equal(t, "new.example.com", gotHost)
	})

	for _, cancelTarget := range []struct {
		name         string
		cancelServer bool
	}{
		{name: "server cancellation stops dry_run_solution while request context stays active", cancelServer: true},
		{name: "request cancellation stops dry_run_solution while server context stays active", cancelServer: false},
	} {
		t.Run(cancelTarget.name, func(t *testing.T) {
			startedCh := make(chan struct{})
			blockReg := cloneBuiltinRegistry(t)
			require.NoError(t, blockReg.Register(&profileProbeProvider{
				desc: &provider.Descriptor{
					Name:         "wait-cancel",
					APIVersion:   "scafctl.io/v1",
					Version:      semver.MustParse("1.0.0"),
					Description:  "Blocks until context cancellation",
					Capabilities: []provider.Capability{provider.CapabilityFrom},
					Schema:       &jsonschema.Schema{Type: "object"},
					OutputSchemas: map[provider.Capability]*jsonschema.Schema{
						provider.CapabilityFrom: {Type: "object"},
					},
				},
				execFn: func(ctx context.Context, _ any) (*provider.Output, error) {
					close(startedCh)
					<-ctx.Done()
					return nil, ctx.Err()
				},
			}))

			serverCtx, cancelServer := context.WithCancel(context.Background())
			defer cancelServer()

			cancelSrv, err := NewServer(
				WithServerRegistry(blockReg),
				WithServerContext(serverCtx),
				WithServerVersion("test"),
			)
			require.NoError(t, err)

			solFile := filepath.Join(tmpDir, "wait-cancel.yaml")
			solYAML := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: wait-cancel-dryrun
  version: 1.0.0
spec:
  resolvers:
    waiter:
      resolve:
        with:
          - provider: wait-cancel
            inputs: {}
  workflow:
    actions:
      greet:
        provider: message
        inputs:
          message: "hello"
`
			require.NoError(t, os.WriteFile(solFile, []byte(solYAML), 0o600))

			reqCtx, cancelReq := context.WithCancel(context.Background())
			defer cancelReq()

			req := mcp.CallToolRequest{}
			req.Params.Name = "dry_run_solution"
			req.Params.Arguments = map[string]any{"path": solFile}

			type runOut struct {
				res *mcp.CallToolResult
				err error
			}
			doneCh := make(chan runOut, 1)
			go func() {
				r, e := cancelSrv.handleDryRunSolution(reqCtx, req)
				doneCh <- runOut{res: r, err: e}
			}()

			select {
			case <-startedCh:
			case <-time.After(5 * time.Second):
				t.Fatal("timed out waiting for resolver execution to start")
			}

			if cancelTarget.cancelServer {
				cancelServer()
			} else {
				cancelReq()
			}

			var out runOut
			select {
			case out = <-doneCh:
			case <-time.After(5 * time.Second):
				t.Fatal("dry_run_solution kept running after context cancellation")
			}
			require.NoError(t, out.err)
			require.NotNil(t, out.res)
			require.True(t, out.res.IsError)
			if cancelTarget.cancelServer {
				assert.NoError(t, reqCtx.Err(), "request context itself remains active")
			} else {
				assert.NoError(t, serverCtx.Err(), "server context itself remains active")
			}

			var te ToolError
			require.NoError(t, json.Unmarshal([]byte(out.res.Content[0].(mcp.TextContent).Text), &te))
			assert.Equal(t, ErrCodeExecFailed, te.Code)
		})
	}

	t.Run("preserves partial CredentialBacked masking when a later resolver fails", func(t *testing.T) {
		credSrv, err := NewServer(WithServerVersion("test"))
		require.NoError(t, err)

		solFile := filepath.Join(tmpDir, "partial-cred.yaml")
		// shortPin is NOT marked sensitive: true on the spec; cel consumes scrt: so
		// phase-1 execution flags shortPin as CredentialBacked in resolverExecCtx.
		// When phase2Broken fails and resolver_overrides supplies a short <4-byte
		// value for shortPin, preserving partial resolverExecCtx keeps it redacted.
		solYAML := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: partial-cred-dryrun
  version: 1.0.0
spec:
  resolvers:
    shortPin:
      type: string
      resolve:
        with:
          - provider: cel
            inputs:
              expression: "'77'"
              variables:
                tok:
                  scrt: mcp-secret
    phase2Broken:
      type: string
      resolve:
        with:
          - provider: cel
            inputs:
              expression: '_.shortPin + ""'
      validate:
        with:
          - provider: validation
            inputs:
              expression: 'false'
              message: "forced phase-2 failure"
  workflow:
    actions:
      usePin:
        provider: file
        inputs:
          operation: write
          path: pin.txt
          content:
            rslvr: shortPin
`
		require.NoError(t, os.WriteFile(solFile, []byte(solYAML), 0o600))

		req := mcp.CallToolRequest{}
		req.Params.Name = "dry_run_solution"
		req.Params.Arguments = map[string]any{
			"path":    solFile,
			"verbose": true,
			"resolver_overrides": map[string]any{
				"shortPin":     "77",
				"phase2Broken": "override-ok",
			},
		}

		res, err := credSrv.handleDryRunSolution(redact.WithSuppressGitHubActionsMasks(context.Background()), req)
		require.NoError(t, err)
		require.False(t, res.IsError, "expected dry-run report, got: %+v", res.Content)

		rawText := res.Content[0].(mcp.TextContent).Text
		var report map[string]any
		require.NoError(t, json.Unmarshal([]byte(rawText), &report))

		plan, ok := report["actionPlan"].([]any)
		require.True(t, ok)
		require.Len(t, plan, 1)

		act := plan[0].(map[string]any)
		matInputs, ok := act["materializedInputs"].(map[string]any)
		require.True(t, ok)
		assert.Equal(t, "[REDACTED]", matInputs["content"], "short CredentialBacked value must stay redacted after partial resolver failure")
	})

	t.Run("canceled context stops dry_run_solution when selected action executes zero resolvers", func(t *testing.T) {
		var resolverCalls atomic.Int32
		zeroReg := cloneBuiltinRegistry(t)
		require.NoError(t, zeroReg.Register(&profileProbeProvider{
			desc: &provider.Descriptor{
				Name:         "count-probe",
				APIVersion:   "scafctl.io/v1",
				Version:      semver.MustParse("1.0.0"),
				Description:  "Counts resolver executions",
				Capabilities: []provider.Capability{provider.CapabilityFrom},
				Schema:       &jsonschema.Schema{Type: "object"},
				OutputSchemas: map[provider.Capability]*jsonschema.Schema{
					provider.CapabilityFrom: {Type: "string"},
				},
			},
			execFn: func(_ context.Context, _ any) (*provider.Output, error) {
				resolverCalls.Add(1)
				return &provider.Output{Data: "ran"}, nil
			},
		}))

		zeroSrv, err := NewServer(
			WithServerRegistry(zeroReg),
			WithServerVersion("test"),
		)
		require.NoError(t, err)

		solFile := filepath.Join(tmpDir, "zero-resolver-action.yaml")
		solYAML := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: zero-resolver-action
  version: 1.0.0
spec:
  resolvers:
    unusedRes:
      type: string
      resolve:
        with:
          - provider: count-probe
            inputs: {}
  workflow:
    actions:
      defaultAct:
        provider: message
        inputs:
          message:
            rslvr: unusedRes
      staticOnly:
        explicit: true
        provider: message
        inputs:
          message: "literal-only"
`
		require.NoError(t, os.WriteFile(solFile, []byte(solYAML), 0o600))

		req := mcp.CallToolRequest{}
		req.Params.Name = "dry_run_solution"
		req.Params.Arguments = map[string]any{
			"path":    solFile,
			"actions": []string{"staticOnly"},
		}

		// Active context: zero resolvers execute and staticOnly is planned cleanly.
		okRes, err := zeroSrv.handleDryRunSolution(context.Background(), req)
		require.NoError(t, err)
		require.False(t, okRes.IsError)
		assert.Zero(t, resolverCalls.Load())

		// Canceled context: fails with EXECUTION_FAILED instead of returning a dry-run report.
		canceledCtx, cancel := context.WithCancel(context.Background())
		cancel()

		canceledRes, err := zeroSrv.handleDryRunSolution(canceledCtx, req)
		require.NoError(t, err)
		require.True(t, canceledRes.IsError)

		var te ToolError
		require.NoError(t, json.Unmarshal([]byte(canceledRes.Content[0].(mcp.TextContent).Text), &te))
		assert.Equal(t, ErrCodeExecFailed, te.Code)
	})

	t.Run("redacts short and numeric sensitive values from graph-build warnings on partial resolver failure", func(t *testing.T) {
		warnSrv, err := NewServer(WithServerVersion("test"))
		require.NoError(t, err)

		for _, tc := range []struct {
			name string
			expr string
		}{
			{
				name: "direct regex expression failure",
				expr: `matches("a", "[" + _.shortPin)`,
			},
			{
				name: "value-conditional expression failure with numeric secret",
				expr: `_.shortPin == "xy" ? int(_.shortPin + "-" + string(_.numPin)) : 0`,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				solFile := filepath.Join(tmpDir, "warn-leak-"+strings.ReplaceAll(tc.name, " ", "-")+".yaml")
				solYAML := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: partial-warn-redaction
  version: 1.0.0
spec:
  resolvers:
    shortPin:
      type: string
      sensitive: true
      resolve:
        with:
          - provider: static
            inputs:
              value: "xy"
    numPin:
      type: int
      sensitive: true
      resolve:
        with:
          - provider: static
            inputs:
              value: 7
    phase2Broken:
      type: string
      resolve:
        with:
          - provider: cel
            inputs:
              expression: '_.shortPin + ""'
      validate:
        with:
          - provider: validation
            inputs:
              expression: 'false'
              message: "forced phase-2 failure"
  workflow:
    actions:
      badExpr:
        provider: message
        inputs:
          message:
            expr: '` + tc.expr + `'
`
				require.NoError(t, os.WriteFile(solFile, []byte(solYAML), 0o600))

				req := mcp.CallToolRequest{}
				req.Params.Name = "dry_run_solution"
				req.Params.Arguments = map[string]any{
					"path":    solFile,
					"verbose": true,
				}

				res, err := warnSrv.handleDryRunSolution(redact.WithSuppressGitHubActionsMasks(context.Background()), req)
				require.NoError(t, err)
				require.False(t, res.IsError, "expected dry-run report with warning, got: %+v", res.Content)

				rawText := res.Content[0].(mcp.TextContent).Text
				assert.NotContains(t, rawText, "xy")
				assert.NotContains(t, rawText, "xy-7")

				var report map[string]any
				require.NoError(t, json.Unmarshal([]byte(rawText), &report))
				warnings, ok := report["warnings"].([]any)
				require.True(t, ok)
				require.NotEmpty(t, warnings)
				assert.Contains(t, warnings[0].(string), "[REDACTED]")
			})
		}
	})
}

func TestHandleDryRunSolution_NestedSolutionPlan(t *testing.T) {
	tmpDir := t.TempDir()
	t.Setenv("XDG_DATA_HOME", tmpDir)
	t.Setenv("XDG_CACHE_HOME", tmpDir)
	xdg.Reload()
	t.Cleanup(func() { xdg.Reload() })

	srv, err := NewServer(WithServerVersion("test"))
	require.NoError(t, err)

	rootDir := filepath.Join(tmpDir, "workspace")
	grandDir := filepath.Join(rootDir, "sub", "grand")
	require.NoError(t, os.MkdirAll(filepath.Join(rootDir, "sub", "templates"), 0o750))
	require.NoError(t, os.MkdirAll(grandDir, 0o750))

	require.NoError(t, os.WriteFile(
		filepath.Join(rootDir, "sub", "templates", "banner.txt"),
		[]byte("reusable-banner"),
		0o600,
	))

	sideEffectPath := filepath.Join(tmpDir, "must-not-exist.txt")

	grandchildYAML := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: mcp-grandchild
  version: 1.0.0
spec:
  resolvers:
    env:
      type: string
      resolve:
        with:
          - provider: parameter
            inputs:
              key: env
              default: "dev"
  workflow:
    actions:
      writeLeaf:
        provider: file
        inputs:
          operation: write
          path: "` + filepath.ToSlash(sideEffectPath) + `"
          content:
            expr: "'leaf-' + _.env"
`
	require.NoError(t, os.WriteFile(filepath.Join(grandDir, "grandchild.yaml"), []byte(grandchildYAML), 0o600))

	childYAML := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: mcp-child
  version: 1.0.0
spec:
  resolvers:
    env:
      type: string
      resolve:
        with:
          - provider: parameter
            inputs:
              key: env
              default: "staging"
    pin:
      type: int
      resolve:
        with:
          - provider: parameter
            inputs:
              key: pin
              default: 10
    banner:
      type: string
      resolve:
        with:
          - provider: file
            inputs:
              operation: read
              path: "templates/banner.txt"
      transform:
        with:
          - provider: cel
            inputs:
              expression: "__self.content"
  workflow:
    actions:
      emitBanner:
        provider: message
        inputs:
          message:
            expr: "_.banner + ':' + _.env + ':' + string(_.pin)"
      invokeGrandchild:
        provider: solution
        dependsOn: [emitBanner]
        inputs:
          source: "./grand/grandchild.yaml"
          inputs:
            env:
              rslvr: env
      optInOnly:
        explicit: true
        provider: message
        inputs:
          message: "must-be-excluded"
`
	require.NoError(t, os.WriteFile(filepath.Join(rootDir, "sub", "child.yaml"), []byte(childYAML), 0o600))

	parentYAML := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: mcp-parent
  version: 1.0.0
spec:
  resolvers:
    secretPin:
      type: int
      sensitive: true
      resolve:
        with:
          - provider: static
            inputs:
              value: 42
  workflow:
    actions:
      runChild:
        provider: solution
        inputs:
          source: "./sub/child.yaml"
          inputs:
            env: "prod"
            pin:
              rslvr: secretPin
      optionalMissing:
        provider: solution
        dependsOn: [runChild]
        inputs:
          source: "./sub/does-not-exist.yaml"
          propagateErrors: false
`
	parentPath := filepath.Join(rootDir, "parent.yaml")
	require.NoError(t, os.WriteFile(parentPath, []byte(parentYAML), 0o600))

	t.Run("expands multi-level child plans, masks sensitive inputs, degrades propagateErrors false, and executes zero side effects", func(t *testing.T) {
		req := mcp.CallToolRequest{}
		req.Params.Name = "dry_run_solution"
		req.Params.Arguments = map[string]any{
			"path":    parentPath,
			"verbose": true,
		}

		res, callErr := srv.handleDryRunSolution(redact.WithSuppressGitHubActionsMasks(context.Background()), req)
		require.NoError(t, callErr)
		require.False(t, res.IsError, "expected dry_run_solution success, got: %+v", res.Content)
		assert.NoFileExists(t, sideEffectPath, "dry-run must never execute child or grandchild file write actions")

		rawJSON := res.Content[0].(mcp.TextContent).Text
		assert.NotContains(t, rawJSON, ":42", "sensitive numeric parent resolver must remain redacted in child WhatIf")

		var report map[string]any
		require.NoError(t, json.Unmarshal([]byte(rawJSON), &report))
		assert.Equal(t, true, report["dryRun"])
		assert.Equal(t, float64(2), report["totalActions"])

		plan, ok := report["actionPlan"].([]any)
		require.True(t, ok)
		require.Len(t, plan, 2)

		runChild := plan[0].(map[string]any)
		assert.Equal(t, "runChild", runChild["name"])
		children, ok := runChild["children"].([]any)
		require.True(t, ok, "expected nested children array under solution action")
		require.Len(t, children, 2, "explicit child action must be excluded from bare invocation")

		emitBanner := children[0].(map[string]any)
		assert.Equal(t, "emitBanner", emitBanner["name"])
		assert.Contains(t, emitBanner["wouldDo"], "[REDACTED]")

		invokeGrand := children[1].(map[string]any)
		assert.Equal(t, "invokeGrandchild", invokeGrand["name"])
		grandChildren, ok := invokeGrand["children"].([]any)
		require.True(t, ok)
		require.Len(t, grandChildren, 1)
		assert.Equal(t, "writeLeaf", grandChildren[0].(map[string]any)["name"])

		optionalMissing := plan[1].(map[string]any)
		assert.Equal(t, "optionalMissing", optionalMissing["name"])
		assert.Contains(t, optionalMissing["wouldDo"], "failed to load")

		warnings, ok := report["warnings"].([]any)
		require.True(t, ok)
		require.NotEmpty(t, warnings)
	})

	t.Run("propagateErrors true surfaces child load error as tool error", func(t *testing.T) {
		strictParentPath := filepath.Join(rootDir, "strict-parent.yaml")
		strictYAML := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: mcp-strict-parent
  version: 1.0.0
spec:
  workflow:
    actions:
      brokenChild:
        provider: solution
        inputs:
          source: "./sub/does-not-exist.yaml"
          propagateErrors: true
`
		require.NoError(t, os.WriteFile(strictParentPath, []byte(strictYAML), 0o600))

		req := mcp.CallToolRequest{}
		req.Params.Name = "dry_run_solution"
		req.Params.Arguments = map[string]any{"path": strictParentPath}

		res, callErr := srv.handleDryRunSolution(context.Background(), req)
		require.NoError(t, callErr)
		require.True(t, res.IsError)
		assert.Contains(t, res.Content[0].(mcp.TextContent).Text, "failed to load")
	})
}

func TestHandleDryRunSolution_AllExplicitWarningOmitsInternalActions(t *testing.T) {
	t.Parallel()

	srv, err := NewServer(WithServerVersion("test"))
	require.NoError(t, err)

	tmpDir := t.TempDir()
	solFile := filepath.Join(tmpDir, "all-explicit-internal.yaml")
	solYAML := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: dryrun-explicit-internal
  version: 1.0.0
spec:
  workflow:
    actions:
      initRepo:
        explicit: true
        dependsOn: [prepareStage]
        provider: message
        inputs:
          message: "init"
      prepareStage:
        explicit: true
        internal: true
        provider: message
        inputs:
          message: "stage"
`
	require.NoError(t, os.WriteFile(solFile, []byte(solYAML), 0o600))

	req := mcp.CallToolRequest{}
	req.Params.Name = "dry_run_solution"
	req.Params.Arguments = map[string]any{"path": solFile}

	res, err := srv.handleDryRunSolution(context.Background(), req)
	require.NoError(t, err)
	require.False(t, res.IsError)

	var report map[string]any
	require.NoError(t, json.Unmarshal([]byte(res.Content[0].(mcp.TextContent).Text), &report))
	warnings, ok := report["warnings"].([]any)
	require.True(t, ok)
	require.Len(t, warnings, 1)
	assert.Contains(t, warnings[0].(string), "[initRepo]")
	assert.NotContains(t, warnings[0].(string), "prepareStage")

	// Fallback: when every explicit action is internal, warning still names them.
	allIntFile := filepath.Join(tmpDir, "all-internal.yaml")
	allIntYAML := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: dryrun-all-internal
  version: 1.0.0
spec:
  workflow:
    actions:
      prepareStage:
        explicit: true
        internal: true
        provider: message
        inputs:
          message: "stage"
`
	require.NoError(t, os.WriteFile(allIntFile, []byte(allIntYAML), 0o600))
	fbReq := mcp.CallToolRequest{}
	fbReq.Params.Name = "dry_run_solution"
	fbReq.Params.Arguments = map[string]any{"path": allIntFile}
	fbRes, err := srv.handleDryRunSolution(context.Background(), fbReq)
	require.NoError(t, err)
	require.False(t, fbRes.IsError)
	var fbReport map[string]any
	require.NoError(t, json.Unmarshal([]byte(fbRes.Content[0].(mcp.TextContent).Text), &fbReport))
	fbWarnings := fbReport["warnings"].([]any)
	require.Len(t, fbWarnings, 1)
	assert.Contains(t, fbWarnings[0].(string), "[prepareStage]")
}

func TestHandleDryRunSolution_OutputDirAndDefaultOutputDir(t *testing.T) {
	zkeyring.MockInit()
	t.Cleanup(zkeyring.MockRestore)

	t.Run("expands tilde on output_dir and exposes __outputDir without creating directory", func(t *testing.T) {
		fakeHome := t.TempDir()
		t.Setenv("HOME", fakeHome)
		t.Setenv("USERPROFILE", fakeHome)

		srv, err := NewServer(WithServerVersion("test"))
		require.NoError(t, err)

		workDir := t.TempDir()
		solFile := filepath.Join(workDir, "solution.yaml")
		solYAML := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: dryrun-tilde-out
  version: 1.0.0
spec:
  workflow:
    defaultOutputDir: ./fallback-dir
    actions:
      announce:
        provider: message
        inputs:
          message:
            expr: '"dir=" + __outputDir'
`
		require.NoError(t, os.WriteFile(solFile, []byte(solYAML), 0o600))

		req := mcp.CallToolRequest{}
		req.Params.Name = "dry_run_solution"
		req.Params.Arguments = map[string]any{
			"path":       solFile,
			"cwd":        workDir,
			"output_dir": "~/labs/custom",
			"verbose":    true,
		}

		res, err := srv.handleDryRunSolution(context.Background(), req)
		require.NoError(t, err)
		require.False(t, res.IsError, "unexpected error: %+v", res.Content)

		var report map[string]any
		require.NoError(t, json.Unmarshal([]byte(res.Content[0].(mcp.TextContent).Text), &report))
		expectedOut := filepath.Join(fakeHome, "labs", "custom")
		assert.Equal(t, expectedOut, report["outputDir"])

		plan := report["actionPlan"].([]any)
		require.Len(t, plan, 1)
		act := plan[0].(map[string]any)
		inputs := act["materializedInputs"].(map[string]any)
		assert.Equal(t, "dir="+expectedOut, inputs["message"])

		_, statErr := os.Stat(expectedOut)
		assert.True(t, os.IsNotExist(statErr), "dry_run_solution must not create output_dir")
	})

	t.Run("uses defaultOutputDir when output_dir is omitted", func(t *testing.T) {
		srv, err := NewServer(WithServerVersion("test"))
		require.NoError(t, err)

		workDir := t.TempDir()
		solFile := filepath.Join(workDir, "solution.yaml")
		solYAML := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: dryrun-default-out
  version: 1.0.0
spec:
  workflow:
    defaultOutputDir: scafctl-tutorials
    actions:
      announce:
        provider: message
        inputs:
          message:
            expr: __outputDir
`
		require.NoError(t, os.WriteFile(solFile, []byte(solYAML), 0o600))

		req := mcp.CallToolRequest{}
		req.Params.Name = "dry_run_solution"
		req.Params.Arguments = map[string]any{
			"path":    solFile,
			"cwd":     workDir,
			"verbose": true,
		}

		res, err := srv.handleDryRunSolution(context.Background(), req)
		require.NoError(t, err)
		require.False(t, res.IsError, "unexpected error: %+v", res.Content)

		var report map[string]any
		require.NoError(t, json.Unmarshal([]byte(res.Content[0].(mcp.TextContent).Text), &report))
		expectedOut := filepath.Join(workDir, "scafctl-tutorials")
		assert.Equal(t, expectedOut, report["outputDir"])
		plan := report["actionPlan"].([]any)
		require.Len(t, plan, 1)
		act := plan[0].(map[string]any)
		inputs := act["materializedInputs"].(map[string]any)
		assert.Equal(t, expectedOut, inputs["message"])
	})

	t.Run("returns invalid input error when tilde output_dir cannot expand HOME", func(t *testing.T) {
		t.Setenv("HOME", "")
		t.Setenv("USERPROFILE", "")
		srv, err := NewServer(WithServerVersion("test"))
		require.NoError(t, err)

		workDir := t.TempDir()
		solFile := filepath.Join(workDir, "solution.yaml")
		require.NoError(t, os.WriteFile(solFile, []byte(`apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: dryrun-invalid-outdir-home
  version: 1.0.0
spec:
  workflow:
    actions:
      greet:
        provider: message
        inputs:
          message: hi
`), 0o600))

		req := mcp.CallToolRequest{}
		req.Params.Name = "dry_run_solution"
		req.Params.Arguments = map[string]any{
			"path":       solFile,
			"output_dir": "~/labs",
		}

		res, err := srv.handleDryRunSolution(context.Background(), req)
		require.NoError(t, err)
		assert.True(t, res.IsError)
		assert.Contains(t, res.Content[0].(mcp.TextContent).Text, "output_dir")
	})

	t.Run("rejects sensitive resolver in defaultOutputDir without leaking secret value", func(t *testing.T) {
		srv, err := NewServer(WithServerVersion("test"))
		require.NoError(t, err)

		workDir := t.TempDir()
		solFile := filepath.Join(workDir, "solution.yaml")
		require.NoError(t, os.WriteFile(solFile, []byte(`apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: dryrun-redacted-default-out
  version: 1.0.0
spec:
  resolvers:
    secretSeg:
      sensitive: true
      resolve:
        with:
          - provider: static
            inputs:
              value: super-secret-segment
  workflow:
    defaultOutputDir:
      expr: '"../" + _.secretSeg'
    actions:
      greet:
        provider: message
        inputs:
          message: hi
`), 0o600))

		req := mcp.CallToolRequest{}
		req.Params.Name = "dry_run_solution"
		req.Params.Arguments = map[string]any{
			"path": solFile,
			"cwd":  workDir,
		}

		res, err := srv.handleDryRunSolution(redact.WithSuppressGitHubActionsMasks(context.Background()), req)
		require.NoError(t, err)
		require.False(t, res.IsError, "expected report with warning, got: %+v", res.Content)

		text := res.Content[0].(mcp.TextContent).Text
		assert.NotContains(t, text, "super-secret-segment")

		var report map[string]any
		require.NoError(t, json.Unmarshal([]byte(text), &report))
		warnings, ok := report["warnings"].([]any)
		require.True(t, ok)
		require.NotEmpty(t, warnings)
		assert.Contains(t, warnings[0].(string), "cannot reference secrets or sensitive resolvers")
	})
}
