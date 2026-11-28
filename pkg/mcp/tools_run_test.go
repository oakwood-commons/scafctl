// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package mcp

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Masterminds/semver/v3"
	"github.com/adrg/xdg"
	"github.com/go-logr/logr"
	"github.com/google/jsonschema-go/jsonschema"
	"github.com/mark3labs/mcp-go/mcp"
	"github.com/oakwood-commons/scafctl/pkg/action"
	"github.com/oakwood-commons/scafctl/pkg/auth"
	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestHandleRunSolution_MissingPath(t *testing.T) {
	srv, err := NewServer(WithServerVersion("test"))
	require.NoError(t, err)

	request := mcp.CallToolRequest{}
	request.Params.Name = "run_solution"
	request.Params.Arguments = map[string]any{}

	result, err := srv.handleRunSolution(context.Background(), request)
	require.NoError(t, err)
	assert.True(t, result.IsError)
}

func TestHandleRunSolution_InvalidConflictStrategy(t *testing.T) {
	srv, err := NewServer(WithServerVersion("test"))
	require.NoError(t, err)

	request := mcp.CallToolRequest{}
	request.Params.Name = "run_solution"
	request.Params.Arguments = map[string]any{
		"path":        "some-solution",
		"on_conflict": "invalid",
	}

	result, err := srv.handleRunSolution(context.Background(), request)
	require.NoError(t, err)
	assert.True(t, result.IsError)
	text := result.Content[0].(mcp.TextContent).Text
	assert.Contains(t, text, "invalid on_conflict")
}

func TestHandleRunSolution_InvalidParams(t *testing.T) {
	srv, err := NewServer(WithServerVersion("test"))
	require.NoError(t, err)

	request := mcp.CallToolRequest{}
	request.Params.Name = "run_solution"
	request.Params.Arguments = map[string]any{
		"path":   "some-solution",
		"params": "not-an-object",
	}

	result, err := srv.handleRunSolution(context.Background(), request)
	require.NoError(t, err)
	assert.True(t, result.IsError)
	text := result.Content[0].(mcp.TextContent).Text
	assert.Contains(t, text, "must be an object")
}

func TestHandleRunSolution_NonexistentSolution(t *testing.T) {
	srv, err := NewServer(WithServerVersion("test"))
	require.NoError(t, err)

	request := mcp.CallToolRequest{}
	request.Params.Name = "run_solution"
	request.Params.Arguments = map[string]any{
		"path": "/nonexistent/solution.yaml",
	}

	result, err := srv.handleRunSolution(context.Background(), request)
	require.NoError(t, err)
	assert.True(t, result.IsError)
}

func TestHandleRunSolution_ResolverOnly(t *testing.T) {
	tmpDir := t.TempDir()
	t.Setenv("XDG_DATA_HOME", tmpDir)
	t.Setenv("XDG_CACHE_HOME", tmpDir)
	xdg.Reload()
	t.Cleanup(func() { xdg.Reload() })

	solContent := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: resolver-only-test
spec:
  resolvers:
    greeting:
      type: string
      resolve:
        with:
          - provider: cel
            inputs:
              expression: "'hello'"
`
	solFile := filepath.Join(tmpDir, "solution.yaml")
	require.NoError(t, os.WriteFile(solFile, []byte(solContent), 0o600))

	srv, err := NewServer(WithServerVersion("test"))
	require.NoError(t, err)

	request := mcp.CallToolRequest{}
	request.Params.Name = "run_solution"
	request.Params.Arguments = map[string]any{
		"path": solFile,
	}

	result, err := srv.handleRunSolution(context.Background(), request)
	require.NoError(t, err)
	require.False(t, result.IsError, "expected success, got: %+v", result.Content)

	var body map[string]any
	text := result.Content[0].(mcp.TextContent).Text
	require.NoError(t, json.Unmarshal([]byte(text), &body))
	assert.Equal(t, "success", body["status"])
	assert.Equal(t, "resolver-only", body["type"])
	assert.Equal(t, "resolver-only-test", body["solution"])
}

func TestHandleRunSolution_WithWorkflow(t *testing.T) {
	tmpDir := t.TempDir()
	t.Setenv("XDG_DATA_HOME", tmpDir)
	t.Setenv("XDG_CACHE_HOME", tmpDir)
	xdg.Reload()
	t.Cleanup(func() { xdg.Reload() })

	outputDir := filepath.Join(tmpDir, "output")

	solContent := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: workflow-test
spec:
  resolvers:
    filename:
      type: string
      resolve:
        with:
          - provider: cel
            inputs:
              expression: "'test.txt'"
  workflow:
    actions:
      write-file:
        provider: file
        inputs:
          operation: write
          path: "{{ ._.filename }}"
          content: "hello from MCP"
`
	solFile := filepath.Join(tmpDir, "solution.yaml")
	require.NoError(t, os.WriteFile(solFile, []byte(solContent), 0o600))

	srv, err := NewServer(WithServerVersion("test"))
	require.NoError(t, err)

	request := mcp.CallToolRequest{}
	request.Params.Name = "run_solution"
	request.Params.Arguments = map[string]any{
		"path":       solFile,
		"output_dir": outputDir,
	}

	result, err := srv.handleRunSolution(context.Background(), request)
	require.NoError(t, err)
	require.False(t, result.IsError, "expected success, got: %+v", result.Content)

	var body map[string]any
	text := result.Content[0].(mcp.TextContent).Text
	require.NoError(t, json.Unmarshal([]byte(text), &body))
	assert.Equal(t, "succeeded", body["status"])
	assert.Equal(t, "workflow-test", body["solution"])

	// Verify action results are present.
	actions, ok := body["actions"]
	assert.True(t, ok, "expected actions in response")
	actionList := actions.([]any)
	assert.Len(t, actionList, 1)
}

func TestBuildRunResult(t *testing.T) {
	t.Parallel()

	// Minimal smoke test for the result builder.
	sol := &solution.Solution{}
	sol.Metadata.Name = "test-sol"

	now := time.Now()
	later := now.Add(100 * time.Millisecond)
	actionResult := &action.ExecutionResult{
		FinalStatus: action.ExecutionSucceeded,
		StartTime:   now,
		EndTime:     later,
		Actions: map[string]*action.ActionResult{
			"step-1": {
				Status:    action.StatusSucceeded,
				StartTime: &now,
				EndTime:   &later,
			},
		},
	}

	result := buildRunResult(sol, map[string]any{"key": "val"}, actionResult, true)
	assert.Equal(t, "succeeded", result["status"])
	assert.Equal(t, "test-sol", result["solution"])
	assert.NotNil(t, result["duration"])
	assert.NotNil(t, result["resolverData"])

	actions := result["actions"].([]map[string]any)
	assert.Len(t, actions, 1)
	assert.Equal(t, "step-1", actions[0]["name"])
}

func TestHandleRunSolution_SelectiveActions(t *testing.T) {
	tmpDir := t.TempDir()
	t.Setenv("XDG_DATA_HOME", tmpDir)
	t.Setenv("XDG_CACHE_HOME", tmpDir)
	xdg.Reload()
	t.Cleanup(func() { xdg.Reload() })

	outputDir := filepath.Join(tmpDir, "out")
	solContent := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: selective-test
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
          - provider: parameter
            inputs:
              key: missingRequiredParam
    stateOnlyBroken:
      type: string
      resolve:
        with:
          - provider: parameter
            inputs:
              key: missingStateParam
  workflow:
    actions:
      defaultAction:
        provider: file
        inputs:
          operation: write
          path: default.txt
          content:
            rslvr: unusedBroken
      prepStep:
        explicit: true
        provider: file
        inputs:
          operation: write
          path: prep.txt
          content: "prep-done"
      inferredBuild:
        explicit: true
        provider: message
        inputs:
          message:
            rslvr: inferredMsg
      optInDeploy:
        explicit: true
        alias: d
        dependsOn: [prepStep]
        provider: file
        inputs:
          operation: write
          path: deploy.txt
          content:
            expr: '__actions.inferredBuild.results.message + ":" + _.targetMsg'
    finally:
      alwaysCleanup:
        provider: file
        inputs:
          operation: write
          path: cleanup.txt
          content: "cleaned"
`
	solFile := filepath.Join(tmpDir, "solution.yaml")
	require.NoError(t, os.WriteFile(solFile, []byte(solContent), 0o600))

	srv, err := NewServer(WithServerVersion("test"))
	require.NoError(t, err)

	t.Run("executes targeted alias, transitive dep, and finally while scoping resolvers", func(t *testing.T) {
		request := mcp.CallToolRequest{}
		request.Params.Name = "run_solution"
		request.Params.Arguments = map[string]any{
			"path":       solFile,
			"actions":    []any{"d"},
			"output_dir": outputDir,
		}

		result, err := srv.handleRunSolution(context.Background(), request)
		require.NoError(t, err)
		require.False(t, result.IsError, "expected success, got: %+v", result.Content)

		var body map[string]any
		require.NoError(t, json.Unmarshal([]byte(result.Content[0].(mcp.TextContent).Text), &body))
		assert.Equal(t, "succeeded", body["status"])

		assert.FileExists(t, filepath.Join(outputDir, "prep.txt"))
		assert.FileExists(t, filepath.Join(outputDir, "deploy.txt"))
		assert.FileExists(t, filepath.Join(outputDir, "cleanup.txt"))
		assert.NoFileExists(t, filepath.Join(outputDir, "default.txt"))
	})

	t.Run("unknown action fails fast before resolver execution", func(t *testing.T) {
		request := mcp.CallToolRequest{}
		request.Params.Name = "run_solution"
		request.Params.Arguments = map[string]any{
			"path":    solFile,
			"actions": []string{"nonexistent"},
		}

		result, err := srv.handleRunSolution(context.Background(), request)
		require.NoError(t, err)
		assert.True(t, result.IsError)
		text := result.Content[0].(mcp.TextContent).Text
		assert.Contains(t, text, "nonexistent")
		assert.NotContains(t, text, "missingRequiredParam")
	})

	t.Run("invalid actions parameter shapes rejected", func(t *testing.T) {
		cases := []struct {
			name string
			val  any
		}{
			{"not an array", "deploy"},
			{"empty untyped array", []any{}},
			{"empty typed string slice", []string{}},
			{"non-string element", []any{42}},
			{"empty string element", []any{"   "}},
			{"empty string in typed slice", []string{""}},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				request := mcp.CallToolRequest{}
				request.Params.Name = "run_solution"
				request.Params.Arguments = map[string]any{
					"path":    solFile,
					"actions": tc.val,
				}
				result, err := srv.handleRunSolution(context.Background(), request)
				require.NoError(t, err)
				assert.True(t, result.IsError)
				assert.Contains(t, result.Content[0].(mcp.TextContent).Text, "actions")
			})
		}
	})

	t.Run("actions rejected on resolver-only solution", func(t *testing.T) {
		resOnlyFile := filepath.Join(tmpDir, "resolver-only.yaml")
		resOnlyYAML := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: resolver-only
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
		request.Params.Name = "run_solution"
		request.Params.Arguments = map[string]any{
			"path":    resOnlyFile,
			"actions": []any{"deploy"},
		}
		result, err := srv.handleRunSolution(context.Background(), request)
		require.NoError(t, err)
		assert.True(t, result.IsError)
		assert.Contains(t, result.Content[0].(mcp.TextContent).Text, "no workflow")
	})
}

func TestHandleRunSolution_AuthRequiredError(t *testing.T) {
	tmpDir := t.TempDir()
	t.Setenv("XDG_DATA_HOME", tmpDir)
	t.Setenv("XDG_CACHE_HOME", tmpDir)
	xdg.Reload()
	t.Cleanup(func() { xdg.Reload() })

	reg := cloneBuiltinRegistry(t)
	require.NoError(t, reg.Register(&profileProbeProvider{
		desc: &provider.Descriptor{
			Name:         "auth-fail",
			APIVersion:   "scafctl.io/v1",
			Version:      semver.MustParse("1.0.0"),
			Description:  "Fails with unauthenticated error",
			Capabilities: []provider.Capability{provider.CapabilityFrom, provider.CapabilityAction},
			Schema:       &jsonschema.Schema{Type: "object"},
			OutputSchemas: map[provider.Capability]*jsonschema.Schema{
				provider.CapabilityFrom:   {Type: "object"},
				provider.CapabilityAction: {Type: "object", Properties: map[string]*jsonschema.Schema{"success": {Type: "boolean"}}},
			},
		},
		execFn: func(_ context.Context, _ any) (*provider.Output, error) {
			return nil, auth.NewError("github", "token", auth.ErrNotAuthenticated)
		},
	}))

	srv, err := NewServer(
		WithServerName("mycli"),
		WithServerRegistry(reg),
		WithServerVersion("test"),
	)
	require.NoError(t, err)

	t.Run("resolver auth failure returns AUTH_REQUIRED", func(t *testing.T) {
		solFile := filepath.Join(tmpDir, "resolver-auth.yaml")
		solYAML := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: resolver-auth-fail
spec:
  resolvers:
    user:
      resolve:
        with:
          - provider: auth-fail
            inputs: {}
`
		require.NoError(t, os.WriteFile(solFile, []byte(solYAML), 0o600))

		req := mcp.CallToolRequest{}
		req.Params.Name = "run_solution"
		req.Params.Arguments = map[string]any{"path": solFile}

		res, err := srv.handleRunSolution(context.Background(), req)
		require.NoError(t, err)
		require.True(t, res.IsError)

		var te ToolError
		require.NoError(t, json.Unmarshal([]byte(res.Content[0].(mcp.TextContent).Text), &te))
		assert.Equal(t, ErrCodeAuthRequired, te.Code)
		assert.Contains(t, te.Suggestion, "mycli auth login github")
		assert.Equal(t, []string{"auth_status", "auth_set_profile"}, te.Related)
	})

	t.Run("action auth failure returns AUTH_REQUIRED", func(t *testing.T) {
		solFile := filepath.Join(tmpDir, "action-auth.yaml")
		solYAML := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: action-auth-fail
spec:
  workflow:
    actions:
      publish:
        provider: auth-fail
        inputs: {}
`
		require.NoError(t, os.WriteFile(solFile, []byte(solYAML), 0o600))

		req := mcp.CallToolRequest{}
		req.Params.Name = "run_solution"
		req.Params.Arguments = map[string]any{"path": solFile}

		res, err := srv.handleRunSolution(context.Background(), req)
		require.NoError(t, err)
		require.True(t, res.IsError)

		var te ToolError
		require.NoError(t, json.Unmarshal([]byte(res.Content[0].(mcp.TextContent).Text), &te))
		assert.Equal(t, ErrCodeAuthRequired, te.Code)
		assert.Contains(t, te.Suggestion, "mycli auth login github")
		assert.Equal(t, []string{"auth_status", "auth_set_profile"}, te.Related)
	})

	t.Run("propagates reloaded config and auth_set_profile override into solution resolvers", func(t *testing.T) {
		var gotProfile string
		var gotHost string
		probeReg := cloneBuiltinRegistry(t)
		require.NoError(t, probeReg.Register(&profileProbeProvider{
			desc: &provider.Descriptor{
				Name:         "ctx-probe",
				APIVersion:   "scafctl.io/v1",
				Version:      semver.MustParse("1.0.0"),
				Description:  "Captures config and profile during solution run",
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
  name: ctx-probe-sol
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
		req.Params.Name = "run_solution"
		req.Params.Arguments = map[string]any{"path": solFile}

		res, err := probeSrv.handleRunSolution(context.Background(), req)
		require.NoError(t, err)
		require.False(t, res.IsError)
		assert.Equal(t, "reloaded", gotProfile)
		assert.Equal(t, "new.example.com", gotHost)

		setReq := mcp.CallToolRequest{}
		setReq.Params.Arguments = map[string]any{"profile": "session-override"}
		_, err = probeSrv.handleSetProfile(context.Background(), setReq)
		require.NoError(t, err)

		res, err = probeSrv.handleRunSolution(context.Background(), req)
		require.NoError(t, err)
		require.False(t, res.IsError)
		assert.Equal(t, "session-override", gotProfile)
		assert.Equal(t, "new.example.com", gotHost)
	})

	t.Run("server cancellation stops run_solution even when request context is separately cancellable", func(t *testing.T) {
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
  name: wait-cancel-sol
spec:
  resolvers:
    waiter:
      resolve:
        with:
          - provider: wait-cancel
            inputs: {}
`
		require.NoError(t, os.WriteFile(solFile, []byte(solYAML), 0o600))

		reqCtx, cancelReq := context.WithCancel(context.Background())
		defer cancelReq()

		req := mcp.CallToolRequest{}
		req.Params.Name = "run_solution"
		req.Params.Arguments = map[string]any{"path": solFile}

		type runOut struct {
			res *mcp.CallToolResult
			err error
		}
		doneCh := make(chan runOut, 1)
		go func() {
			r, e := cancelSrv.handleRunSolution(reqCtx, req)
			doneCh <- runOut{res: r, err: e}
		}()

		select {
		case <-startedCh:
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for resolver execution to start")
		}

		cancelServer()

		var out runOut
		select {
		case out = <-doneCh:
		case <-time.After(5 * time.Second):
			t.Fatal("run_solution kept running after server context cancellation")
		}
		require.NoError(t, out.err)
		require.NotNil(t, out.res)
		require.True(t, out.res.IsError)
		assert.NoError(t, reqCtx.Err(), "request context itself remains active")

		var te ToolError
		require.NoError(t, json.Unmarshal([]byte(out.res.Content[0].(mcp.TextContent).Text), &te))
		assert.Equal(t, ErrCodeExecFailed, te.Code)
	})
}
