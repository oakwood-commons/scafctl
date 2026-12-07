// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package mcp

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Masterminds/semver/v3"
	"github.com/adrg/xdg"
	"github.com/go-logr/logr"
	"github.com/google/jsonschema-go/jsonschema"
	"github.com/mark3labs/mcp-go/mcp"
	"github.com/oakwood-commons/scafctl/pkg/action"
	"github.com/oakwood-commons/scafctl/pkg/auth"
	"github.com/oakwood-commons/scafctl/pkg/catalog"
	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/plugin"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/provider/official"
	"github.com/oakwood-commons/scafctl/pkg/redact"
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
				Status:          action.StatusSucceeded,
				Provider:        "file",
				ProviderVersion: "1.0.0",
				ProviderSource:  "builtin",
				StartTime:       &now,
				EndTime:         &later,
			},
		},
	}

	result := buildRunResult(sol, map[string]any{"key": "val"}, actionResult, true, nil)
	assert.Equal(t, "succeeded", result["status"])
	assert.Equal(t, "test-sol", result["solution"])
	assert.NotNil(t, result["duration"])
	assert.NotNil(t, result["resolverData"])
	assert.NotContains(t, result, "outputs")

	actions := result["actions"].([]map[string]any)
	assert.Len(t, actions, 1)
	assert.Equal(t, "step-1", actions[0]["name"])
	assert.Equal(t, "file", actions[0]["provider"])
	assert.Equal(t, "1.0.0", actions[0]["providerVersion"])
	assert.Equal(t, "builtin", actions[0]["providerSource"])
}

func TestBuildRunResult_WorkflowOutputsAndMasking(t *testing.T) {
	t.Parallel()

	sol := &solution.Solution{}
	sol.Metadata.Name = "outputs-sol"

	now := time.Now()
	tracker := redact.NewTracker()
	tracker.Track("leaked-secret-value")

	actionResult := &action.ExecutionResult{
		FinalStatus: action.ExecutionSucceeded,
		StartTime:   now,
		EndTime:     now.Add(10 * time.Millisecond),
		Actions: map[string]*action.ActionResult{
			"mint": {
				Status:  action.StatusSucceeded,
				Results: map[string]any{"secret": "leaked-secret-value", "pin": "ab", "code": 42, "ok": true},
				Error:   "failed with leaked-secret-value",
			},
		},
		Outputs: map[string]action.OutputResult{
			"url": {
				Value: "https://example.com",
			},
			"shortSecret": {
				Value:     "ab",
				Sensitive: true,
			},
			"numericSecret": {
				Value:     42,
				Sensitive: true,
			},
			"scrubbedPlain": {
				Value: "contains leaked-secret-value here",
			},
			"skippedRef": {
				Value:   nil,
				Warning: `output "skippedRef" set to null because referenced action(s) did not succeed: opt (skipped)`,
			},
		},
	}

	result := buildRunResult(sol, map[string]any{
		"public":       "ok",
		"shortFromRes": "ab",
		"numFromRes":   42,
	}, actionResult, true, tracker)
	outputs, ok := result["outputs"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "https://example.com", outputs["url"])
	assert.Equal(t, redact.RedactedPlaceholder, outputs["shortSecret"])
	assert.Equal(t, redact.RedactedPlaceholder, outputs["numericSecret"])
	assert.Equal(t, "contains "+redact.RedactedPlaceholder+" here", outputs["scrubbedPlain"])
	assert.Nil(t, outputs["skippedRef"])

	resData, ok := result["resolverData"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "ok", resData["public"])
	assert.Equal(t, redact.RedactedPlaceholder, resData["shortFromRes"])
	assert.Equal(t, redact.RedactedPlaceholder, resData["numFromRes"])

	actions, ok := result["actions"].([]map[string]any)
	require.True(t, ok)
	require.Len(t, actions, 1)
	actRes := actions[0]["results"].(map[string]any)
	assert.Equal(t, redact.RedactedPlaceholder, actRes["secret"])
	assert.Equal(t, redact.RedactedPlaceholder, actRes["pin"])
	assert.Equal(t, redact.RedactedPlaceholder, actRes["code"])
	assert.Equal(t, true, actRes["ok"])
	assert.NotContains(t, actions[0]["error"], "leaked-secret-value")

	warnings, ok := result["outputWarnings"].([]string)
	require.True(t, ok)
	require.Len(t, warnings, 1)
	assert.Contains(t, warnings[0], "skippedRef")
}

func TestHandleRunSolution_ShowExecutionProvenance(t *testing.T) {
	tmpDir := t.TempDir()
	t.Setenv("XDG_DATA_HOME", tmpDir)
	t.Setenv("XDG_CACHE_HOME", tmpDir)
	xdg.Reload()
	t.Cleanup(func() { xdg.Reload() })

	outputDir := filepath.Join(tmpDir, "out-prov")
	solContent := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: mcp-provenance-test
spec:
  resolvers:
    greeting:
      type: string
      resolve:
        with:
          - provider: static
            inputs:
              value: "hello"
  workflow:
    actions:
      write-greeting:
        provider: file
        inputs:
          operation: write
          path: greeting.txt
          content:
            rslvr: greeting
`
	solFile := filepath.Join(tmpDir, "solution.yaml")
	require.NoError(t, os.WriteFile(solFile, []byte(solContent), 0o600))

	srv, err := NewServer(WithServerVersion("test"))
	require.NoError(t, err)

	req := mcp.CallToolRequest{}
	req.Params.Name = "run_solution"
	req.Params.Arguments = map[string]any{
		"path":           solFile,
		"output_dir":     outputDir,
		"show_execution": true,
	}

	res, err := srv.handleRunSolution(context.Background(), req)
	require.NoError(t, err)
	require.False(t, res.IsError, "expected success, got: %+v", res.Content)

	var body map[string]any
	require.NoError(t, json.Unmarshal([]byte(res.Content[0].(mcp.TextContent).Text), &body))
	assert.Equal(t, "succeeded", body["status"])

	actionItems, ok := body["actions"].([]any)
	require.True(t, ok)
	require.Len(t, actionItems, 1)
	act0 := actionItems[0].(map[string]any)
	assert.Equal(t, "file", act0["provider"])
	assert.NotEmpty(t, act0["providerVersion"])
	assert.Equal(t, "builtin", act0["providerSource"])

	execMeta, ok := body["__execution"].(map[string]any)
	require.True(t, ok, "expected __execution when show_execution is true")
	resMeta := execMeta["resolvers"].(map[string]any)
	greetingMeta := resMeta["greeting"].(map[string]any)
	assert.Equal(t, "static", greetingMeta["provider"])
	assert.NotEmpty(t, greetingMeta["providerVersion"])
	assert.Equal(t, "builtin", greetingMeta["providerSource"])

	execActions := execMeta["actions"].(map[string]any)
	writeMeta := execActions["write-greeting"].(map[string]any)
	assert.Equal(t, "file", writeMeta["provider"])
	assert.NotEmpty(t, writeMeta["providerVersion"])
	assert.Equal(t, "builtin", writeMeta["providerSource"])
}

type pooledDualCapPlugin struct {
	name        string
	selfVersion string
	onExec      func(ctx context.Context) (*provider.Output, error)
}

func (p *pooledDualCapPlugin) GetProviders(_ context.Context) ([]string, error) {
	return []string{p.name}, nil
}

func (p *pooledDualCapPlugin) GetProviderDescriptor(_ context.Context, providerName string) (*provider.Descriptor, error) {
	return &provider.Descriptor{
		Name:         providerName,
		DisplayName:  providerName,
		Description:  "Dual-capability pooled test provider",
		APIVersion:   "scafctl.io/v1",
		Version:      semver.MustParse(p.selfVersion),
		Category:     "system",
		Capabilities: []provider.Capability{provider.CapabilityFrom, provider.CapabilityAction},
		Schema:       &jsonschema.Schema{Type: "object"},
		OutputSchemas: map[provider.Capability]*jsonschema.Schema{
			provider.CapabilityFrom:   {Type: "object"},
			provider.CapabilityAction: {Type: "object", Properties: map[string]*jsonschema.Schema{"success": {Type: "boolean"}}},
		},
	}, nil
}

func (p *pooledDualCapPlugin) ConfigureProvider(_ context.Context, _ string, _ plugin.ProviderConfig) error {
	return nil
}

func (p *pooledDualCapPlugin) ExecuteProvider(ctx context.Context, _ string, _ map[string]any) (*provider.Output, error) {
	if p.onExec != nil {
		return p.onExec(ctx)
	}
	return &provider.Output{Data: map[string]any{"success": true}}, nil
}

func (p *pooledDualCapPlugin) ExecuteProviderStream(_ context.Context, _ string, _ map[string]any, _ func(plugin.StreamChunk)) error {
	return plugin.ErrStreamingNotSupported
}

func (p *pooledDualCapPlugin) DescribeWhatIf(_ context.Context, providerName string, _ map[string]any) (string, error) {
	return "what-if " + providerName, nil
}

func (p *pooledDualCapPlugin) StopProvider(_ context.Context, _ string) error {
	return nil
}

func (p *pooledDualCapPlugin) ExtractDependencies(_ context.Context, _ string, _ map[string]any) ([]string, error) {
	return nil, nil
}

func TestHandleRunSolution_PooledPluginProvenance(t *testing.T) {
	tmpDir := t.TempDir()
	t.Setenv("XDG_DATA_HOME", tmpDir)
	t.Setenv("XDG_CACHE_HOME", tmpDir)
	xdg.Reload()
	t.Cleanup(func() { xdg.Reload() })

	cache := plugin.NewCache(filepath.Join(tmpDir, "plugin-cache"))
	platform := plugin.CurrentPlatform()
	cacheKey := plugin.PluginCacheKey("mockpoolprov", solution.PluginKindProvider)
	_, err := cache.Put(cacheKey, "1.4.2", platform, []byte("pooled-bin-142"))
	require.NoError(t, err)

	fetcher := plugin.NewFetcher(plugin.FetcherConfig{
		Cache:      cache,
		Platform:   platform,
		BinaryName: "mycli",
		Logger:     logr.Discard(),
	})

	reg := cloneBuiltinRegistry(t)
	pool := plugin.NewPool(
		context.Background(),
		fetcher,
		reg,
		logr.Discard(),
		plugin.WithIdleTimeout(0),
		plugin.WithClientSpawner(func(_ string, _ ...plugin.ClientOption) (*plugin.Client, error) {
			return plugin.NewClientFromPlugin(&pooledDualCapPlugin{
				name:        "mockpoolprov",
				selfVersion: "0.1.0",
			}, "mockpoolprov"), nil
		}),
	)
	defer pool.Shutdown()

	srv, err := NewServer(
		WithServerRegistry(reg),
		WithServerPluginPool(pool),
		WithServerVersion("test"),
	)
	require.NoError(t, err)

	solContent := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: mcp-pooled-provenance-test
  version: 1.0.0
bundle:
  plugins:
    - name: mockpoolprov
      kind: provider
      version: "1.4.2"
spec:
  resolvers:
    envName:
      type: string
      resolve:
        with:
          - provider: static
            inputs:
              value: "prod"
    fetched:
      type: any
      resolve:
        with:
          - provider: mockpoolprov
            inputs: {}
  workflow:
    actions:
      applyFetched:
        provider: mockpoolprov
        inputs: {}
`
	solFile := filepath.Join(tmpDir, "pooled-solution.yaml")
	require.NoError(t, os.WriteFile(solFile, []byte(solContent), 0o600))

	req := mcp.CallToolRequest{}
	req.Params.Name = "run_solution"
	req.Params.Arguments = map[string]any{
		"path":           solFile,
		"show_execution": true,
	}

	res, err := srv.handleRunSolution(context.Background(), req)
	require.NoError(t, err)
	require.False(t, res.IsError, "expected success, got: %+v", res.Content)

	var body map[string]any
	require.NoError(t, json.Unmarshal([]byte(res.Content[0].(mcp.TextContent).Text), &body))
	assert.Equal(t, "succeeded", body["status"])

	actionItems, ok := body["actions"].([]any)
	require.True(t, ok)
	require.Len(t, actionItems, 1)
	act0 := actionItems[0].(map[string]any)
	assert.Equal(t, "mockpoolprov", act0["provider"])
	assert.Equal(t, "1.4.2", act0["providerVersion"])
	assert.Equal(t, "plugin", act0["providerSource"])

	execMeta, ok := body["__execution"].(map[string]any)
	require.True(t, ok, "expected __execution when show_execution is true")

	resMeta := execMeta["resolvers"].(map[string]any)
	envMeta := resMeta["envName"].(map[string]any)
	assert.Equal(t, "static", envMeta["provider"])
	assert.NotEmpty(t, envMeta["providerVersion"])
	assert.Equal(t, "builtin", envMeta["providerSource"])

	fetchedMeta := resMeta["fetched"].(map[string]any)
	assert.Equal(t, "mockpoolprov", fetchedMeta["provider"])
	assert.Equal(t, "1.4.2", fetchedMeta["providerVersion"])
	assert.Equal(t, "plugin", fetchedMeta["providerSource"])

	execActions := execMeta["actions"].(map[string]any)
	applyMeta := execActions["applyFetched"].(map[string]any)
	assert.Equal(t, "mockpoolprov", applyMeta["provider"])
	assert.Equal(t, "1.4.2", applyMeta["providerVersion"])
	assert.Equal(t, "plugin", applyMeta["providerSource"])

	provSummary := execMeta["providerSummary"].(map[string]any)
	poolProvSummary := provSummary["mockpoolprov"].(map[string]any)
	assert.Equal(t, "1.4.2", poolProvSummary["version"])
	assert.Equal(t, "plugin", poolProvSummary["source"])
}

func TestHandleRunSolution_PooledNestedChildProvenance(t *testing.T) {
	tmpDir := t.TempDir()
	t.Setenv("XDG_DATA_HOME", tmpDir)
	t.Setenv("XDG_CACHE_HOME", tmpDir)
	xdg.Reload()
	t.Cleanup(func() { xdg.Reload() })

	provider.GlobalMetrics.Reset()
	provider.GlobalMetrics.Enable()
	t.Cleanup(func() {
		provider.GlobalMetrics.Reset()
		provider.GlobalMetrics.Disable()
	})

	cache := plugin.NewCache(filepath.Join(tmpDir, "plugin-cache"))
	platform := plugin.CurrentPlatform()
	cacheKey := plugin.PluginCacheKey("mockpoolprov", solution.PluginKindProvider)
	_, err := cache.Put(cacheKey, "1.4.2", platform, []byte("pooled-bin-142"))
	require.NoError(t, err)

	fetcher := plugin.NewFetcher(plugin.FetcherConfig{
		Cache:      cache,
		Platform:   platform,
		BinaryName: "mycli",
		Logger:     logr.Discard(),
	})

	reg := cloneBuiltinRegistry(t)
	pool := plugin.NewPool(
		context.Background(),
		fetcher,
		reg,
		logr.Discard(),
		plugin.WithIdleTimeout(0),
		plugin.WithClientSpawner(func(_ string, _ ...plugin.ClientOption) (*plugin.Client, error) {
			return plugin.NewClientFromPlugin(&pooledDualCapPlugin{
				name:        "mockpoolprov",
				selfVersion: "0.1.0",
			}, "mockpoolprov"), nil
		}),
	)
	defer pool.Shutdown()

	srv, err := NewServer(
		WithServerRegistry(reg),
		WithServerPluginPool(pool),
		WithServerVersion("test"),
	)
	require.NoError(t, err)

	outputDir := filepath.Join(tmpDir, "nested-out")
	childContent := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: child-pooled-provenance
  version: 1.0.0
spec:
  resolvers:
    childFetched:
      type: any
      resolve:
        with:
          - provider: mockpoolprov
            inputs: {}
  workflow:
    actions:
      childAct:
        provider: mockpoolprov
        inputs: {}
      recordChildProvenance:
        dependsOn: [childAct]
        provider: file
        inputs:
          operation: write
          path: child-provenance.json
          content:
            expr: 'json.marshal({"resolverVer": __execution.resolvers.childFetched.providerVersion, "resolverSrc": __execution.resolvers.childFetched.providerSource, "summaryVer": __execution.providerSummary.mockpoolprov.version, "actionVer": __actions.childAct.providerVersion, "actionSrc": __actions.childAct.providerSource})'
`
	childFile := filepath.Join(tmpDir, "child.yaml")
	require.NoError(t, os.WriteFile(childFile, []byte(childContent), 0o600))

	parentContent := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: parent-pooled-provenance
  version: 1.0.0
bundle:
  plugins:
    - name: mockpoolprov
      kind: provider
      version: "1.4.2"
spec:
  workflow:
    actions:
      invokeChild:
        provider: solution
        inputs:
          source: child.yaml
`
	parentFile := filepath.Join(tmpDir, "parent.yaml")
	require.NoError(t, os.WriteFile(parentFile, []byte(parentContent), 0o600))

	req := mcp.CallToolRequest{}
	req.Params.Name = "run_solution"
	req.Params.Arguments = map[string]any{
		"path":           parentFile,
		"output_dir":     outputDir,
		"show_execution": true,
	}

	res, err := srv.handleRunSolution(context.Background(), req)
	require.NoError(t, err)
	require.False(t, res.IsError, "expected success, got: %+v", res.Content)

	rawChildProv, err := os.ReadFile(filepath.Join(outputDir, "child-provenance.json"))
	require.NoError(t, err)
	var childProv map[string]any
	require.NoError(t, json.Unmarshal(rawChildProv, &childProv))
	assert.Equal(t, "1.4.2", childProv["resolverVer"])
	assert.Equal(t, "plugin", childProv["resolverSrc"])
	assert.Equal(t, "1.4.2", childProv["summaryVer"])
	assert.Equal(t, "1.4.2", childProv["actionVer"])
	assert.Equal(t, "plugin", childProv["actionSrc"])

	m142 := provider.GlobalMetrics.GetMetricsForVersion("mockpoolprov", "1.4.2")
	require.NotNil(t, m142)
	assert.Equal(t, uint64(2), m142.ExecutionCount)
	assert.Nil(t, provider.GlobalMetrics.GetMetricsForVersion("mockpoolprov", "0.1.0"))
}

type mockProvenanceCatalogArtifact struct {
	version string
	catalog string
}

type mockProvenanceCatalogFetcher struct {
	artifacts map[string][]mockProvenanceCatalogArtifact
}

func (m *mockProvenanceCatalogFetcher) selectArtifact(name, constraint string) (mockProvenanceCatalogArtifact, error) {
	candidates := m.artifacts[name]
	if len(candidates) == 0 {
		return mockProvenanceCatalogArtifact{}, fmt.Errorf("plugin %q not found in mock catalog", name)
	}
	if constraint == "" || constraint == "latest" {
		return candidates[len(candidates)-1], nil
	}
	if c, err := semver.NewConstraint(constraint); err == nil {
		for i := len(candidates) - 1; i >= 0; i-- {
			if v, vErr := semver.NewVersion(candidates[i].version); vErr == nil && c.Check(v) {
				return candidates[i], nil
			}
		}
	}
	for _, cand := range candidates {
		if cand.version == constraint {
			return cand, nil
		}
	}
	return mockProvenanceCatalogArtifact{}, fmt.Errorf("plugin %q has no version matching %q", name, constraint)
}

func (m *mockProvenanceCatalogFetcher) artifactInfoFor(name string, kind catalog.ArtifactKind, art mockProvenanceCatalogArtifact) ([]byte, catalog.ArtifactInfo) {
	v := semver.MustParse(art.version)
	payload := []byte("bin-" + name + "-" + art.version)
	digest := fmt.Sprintf("sha256:%x", sha256.Sum256(payload))
	return payload, catalog.ArtifactInfo{
		Reference: catalog.Reference{Kind: kind, Name: name, Version: v},
		Tag:       art.version,
		Digest:    digest,
		Catalog:   art.catalog,
	}
}

func (m *mockProvenanceCatalogFetcher) ResolvePlugin(_ context.Context, name string, kind catalog.ArtifactKind, versionConstraint string, _ ...catalog.Option) (catalog.ArtifactInfo, error) {
	art, err := m.selectArtifact(name, versionConstraint)
	if err != nil {
		return catalog.ArtifactInfo{}, err
	}
	_, info := m.artifactInfoFor(name, kind, art)
	return info, nil
}

func (m *mockProvenanceCatalogFetcher) FetchPlugin(_ context.Context, name string, kind catalog.ArtifactKind, version, _ string, _ ...catalog.Option) ([]byte, catalog.ArtifactInfo, error) {
	art, err := m.selectArtifact(name, version)
	if err != nil {
		return nil, catalog.ArtifactInfo{}, err
	}
	payload, info := m.artifactInfoFor(name, kind, art)
	return payload, info, nil
}

func (m *mockProvenanceCatalogFetcher) ResolveContentDigest(_ context.Context, name string, kind catalog.ArtifactKind, version, _, _ string, _ ...catalog.Option) (catalog.ContentDigestInfo, error) {
	art, err := m.selectArtifact(name, version)
	if err != nil {
		return catalog.ContentDigestInfo{}, err
	}
	_, info := m.artifactInfoFor(name, kind, art)
	return catalog.ContentDigestInfo{
		ArtifactInfo:  info,
		ContentDigest: info.Digest,
	}, nil
}

func TestHandleRunSolution_PooledChildOnlyOfficialProviderProvenance(t *testing.T) {
	tmpDir := t.TempDir()
	t.Setenv("XDG_DATA_HOME", tmpDir)
	t.Setenv("XDG_CACHE_HOME", tmpDir)
	xdg.Reload()
	t.Cleanup(func() { xdg.Reload() })

	provider.GlobalMetrics.Reset()
	provider.GlobalMetrics.Enable()
	t.Cleanup(func() {
		provider.GlobalMetrics.Reset()
		provider.GlobalMetrics.Disable()
	})

	catFetcher := &mockProvenanceCatalogFetcher{
		artifacts: map[string][]mockProvenanceCatalogArtifact{
			"childonlyprov": {{version: "2.3.1", catalog: "official"}},
		},
	}
	fetcher := plugin.NewFetcher(plugin.FetcherConfig{
		CatalogFetcher: catFetcher,
		Cache:          plugin.NewCache(filepath.Join(tmpDir, "plugin-cache")),
		Platform:       plugin.CurrentPlatform(),
		BinaryName:     "mycli",
		Logger:         logr.Discard(),
	})

	reg := cloneBuiltinRegistry(t)
	pool := plugin.NewPool(
		context.Background(),
		fetcher,
		reg,
		logr.Discard(),
		plugin.WithIdleTimeout(0),
		plugin.WithClientSpawner(func(_ string, _ ...plugin.ClientOption) (*plugin.Client, error) {
			return plugin.NewClientFromPlugin(&pooledDualCapPlugin{
				name:        "childonlyprov",
				selfVersion: "0.1.0",
			}, "childonlyprov"), nil
		}),
	)
	defer pool.Shutdown()

	srv, err := NewServer(
		WithServerRegistry(reg),
		WithServerPluginPool(pool),
		WithServerVersion("test"),
	)
	require.NoError(t, err)

	outputDir := filepath.Join(tmpDir, "child-only-out")
	childContent := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: child-only-official
  version: 1.0.0
spec:
  resolvers:
    childFetched:
      type: any
      resolve:
        with:
          - provider: childonlyprov
            inputs: {}
  workflow:
    actions:
      childAct:
        provider: childonlyprov
        inputs: {}
      recordChildOnly:
        dependsOn: [childAct]
        provider: file
        inputs:
          operation: write
          path: child-only-provenance.json
          content:
            expr: 'json.marshal({"resolverVer": __execution.resolvers.childFetched.providerVersion, "resolverSrc": __execution.resolvers.childFetched.providerSource, "summaryVer": __execution.providerSummary.childonlyprov.version, "summarySrc": __execution.providerSummary.childonlyprov.source, "actionVer": __actions.childAct.providerVersion, "actionSrc": __actions.childAct.providerSource})'
`
	require.NoError(t, os.WriteFile(filepath.Join(tmpDir, "child.yaml"), []byte(childContent), 0o600))

	parentContent := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: parent-without-plugin
  version: 1.0.0
spec:
  workflow:
    actions:
      invokeChild:
        provider: solution
        inputs:
          source: child.yaml
`
	parentFile := filepath.Join(tmpDir, "parent.yaml")
	require.NoError(t, os.WriteFile(parentFile, []byte(parentContent), 0o600))

	officialReg := official.NewRegistryFrom([]official.Provider{{
		Name:           "childonlyprov",
		DefaultVersion: "^2.0.0",
		Capabilities:   []string{"from", "action"},
	}})
	ctx := official.WithRegistry(context.Background(), officialReg)

	req := mcp.CallToolRequest{}
	req.Params.Name = "run_solution"
	req.Params.Arguments = map[string]any{
		"path":           parentFile,
		"output_dir":     outputDir,
		"show_execution": true,
	}

	res, err := srv.handleRunSolution(ctx, req)
	require.NoError(t, err)
	require.False(t, res.IsError, "expected success, got: %+v", res.Content)
	assert.True(t, pool.Has("childonlyprov"), "child-only official provider must be managed by the shared pool")

	raw, err := os.ReadFile(filepath.Join(outputDir, "child-only-provenance.json"))
	require.NoError(t, err)
	var got map[string]any
	require.NoError(t, json.Unmarshal(raw, &got))
	assert.Equal(t, "2.3.1", got["resolverVer"])
	assert.Equal(t, "official", got["resolverSrc"])
	assert.Equal(t, "2.3.1", got["summaryVer"])
	assert.Equal(t, "official", got["summarySrc"])
	assert.Equal(t, "2.3.1", got["actionVer"])
	assert.Equal(t, "official", got["actionSrc"])

	m231 := provider.GlobalMetrics.GetMetricsForVersion("childonlyprov", "2.3.1")
	require.NotNil(t, m231)
	assert.Equal(t, uint64(2), m231.ExecutionCount)
	assert.Nil(t, provider.GlobalMetrics.GetMetricsForVersion("childonlyprov", "0.1.0"))
}

func TestHandleRunSolution_PooledChildConcurrentReplacementBoundProvenance(t *testing.T) {
	tmpDir := t.TempDir()
	t.Setenv("XDG_DATA_HOME", tmpDir)
	t.Setenv("XDG_CACHE_HOME", tmpDir)
	xdg.Reload()
	t.Cleanup(func() { xdg.Reload() })

	provider.GlobalMetrics.Reset()
	provider.GlobalMetrics.Enable()
	t.Cleanup(func() {
		provider.GlobalMetrics.Reset()
		provider.GlobalMetrics.Disable()
	})

	catFetcher := &mockProvenanceCatalogFetcher{
		artifacts: map[string][]mockProvenanceCatalogArtifact{
			"idleprov": {
				{version: "1.4.2", catalog: "cat-a"},
				{version: "2.0.0", catalog: "cat-b"},
			},
		},
	}
	fetcher := plugin.NewFetcher(plugin.FetcherConfig{
		CatalogFetcher: catFetcher,
		Cache:          plugin.NewCache(filepath.Join(tmpDir, "plugin-cache")),
		Platform:       plugin.CurrentPlatform(),
		BinaryName:     "mycli",
		Logger:         logr.Discard(),
	})

	reg := cloneBuiltinRegistry(t)
	var pool *plugin.Pool
	var attemptedMidRunSwap atomic.Bool
	var midRunSwapErr error
	pool = plugin.NewPool(
		context.Background(),
		fetcher,
		reg,
		logr.Discard(),
		plugin.WithIdleTimeout(0),
		plugin.WithClientSpawner(func(path string, _ ...plugin.ClientOption) (*plugin.Client, error) {
			if filepath.Base(filepath.Dir(filepath.Dir(path))) == "1.4.2" {
				return plugin.NewClientFromPlugin(&pooledDualCapPlugin{
					name:        "idleprov",
					selfVersion: "0.1.0",
					onExec: func(_ context.Context) (*provider.Output, error) {
						if attemptedMidRunSwap.CompareAndSwap(false, true) {
							// Child run holds an acquired reference on idleprov@1.4.2, so a
							// concurrent replacement attempt to 2.0.0 must be rejected rather
							// than killing the in-flight plugin mid-run.
							midRunSwapErr = pool.Ensure(context.Background(), []solution.PluginDependency{{
								Name:    "idleprov",
								Kind:    solution.PluginKindProvider,
								Version: "2.0.0",
							}})
						}
						return &provider.Output{Data: map[string]any{"success": true, "actual": "1.4.2"}}, nil
					},
				}, "idleprov"), nil
			}
			return plugin.NewClientFromPlugin(&pooledDualCapPlugin{
				name:        "idleprov",
				selfVersion: "0.1.0",
				onExec: func(_ context.Context) (*provider.Output, error) {
					return &provider.Output{Data: map[string]any{"success": true, "actual": "2.0.0"}}, nil
				},
			}, "idleprov"), nil
		}),
	)
	defer pool.Shutdown()

	// Pre-warm idleprov at 1.4.2 without acquiring a reference so it starts idle
	// when the parent solution (which does not declare idleprov) executes.
	require.NoError(t, pool.Ensure(context.Background(), []solution.PluginDependency{{
		Name:    "idleprov",
		Kind:    solution.PluginKindProvider,
		Version: "1.4.2",
	}}))
	oldInst, oldVer, oldSrc, ok := provider.ResolveProvider(reg, "idleprov")
	require.True(t, ok)
	assert.Equal(t, "1.4.2", oldVer)
	assert.Equal(t, "cat-a", oldSrc)

	srv, err := NewServer(
		WithServerRegistry(reg),
		WithServerPluginPool(pool),
		WithServerVersion("test"),
	)
	require.NoError(t, err)

	outputDir := filepath.Join(tmpDir, "swap-out")
	childContent := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: child-idle-swap
  version: 1.0.0
spec:
  resolvers:
    beforeSwap:
      type: any
      resolve:
        with:
          - provider: idleprov
            inputs: {}
  workflow:
    actions:
      afterSwap:
        provider: idleprov
        inputs: {}
      recordSwap:
        dependsOn: [afterSwap]
        provider: file
        inputs:
          operation: write
          path: swap-provenance.json
          content:
            expr: 'json.marshal({"beforeVer": __execution.resolvers.beforeSwap.providerVersion, "beforeSrc": __execution.resolvers.beforeSwap.providerSource, "beforeActual": _.beforeSwap.actual, "afterVer": __actions.afterSwap.providerVersion, "afterSrc": __actions.afterSwap.providerSource, "afterActual": __actions.afterSwap.results.actual})'
`
	require.NoError(t, os.WriteFile(filepath.Join(tmpDir, "child-swap.yaml"), []byte(childContent), 0o600))

	parentContent := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: parent-unacquired-idle
  version: 1.0.0
spec:
  workflow:
    actions:
      invokeChild:
        provider: solution
        inputs:
          source: child-swap.yaml
`
	parentFile := filepath.Join(tmpDir, "parent-swap.yaml")
	require.NoError(t, os.WriteFile(parentFile, []byte(parentContent), 0o600))

	req := mcp.CallToolRequest{}
	req.Params.Name = "run_solution"
	req.Params.Arguments = map[string]any{
		"path":           parentFile,
		"output_dir":     outputDir,
		"show_execution": true,
	}

	res, err := srv.handleRunSolution(context.Background(), req)
	require.NoError(t, err)
	require.False(t, res.IsError, "expected success, got: %+v", res.Content)
	assert.ErrorIs(t, midRunSwapErr, plugin.ErrPluginBusyVersionConflict,
		"reused pool-managed child provider must stay acquired at inherited 1.4.2 pin during child run")

	raw, err := os.ReadFile(filepath.Join(outputDir, "swap-provenance.json"))
	require.NoError(t, err)
	var got map[string]any
	require.NoError(t, json.Unmarshal(raw, &got))
	assert.Equal(t, "1.4.2", got["beforeActual"])
	assert.Equal(t, "1.4.2", got["beforeVer"])
	assert.Equal(t, "cat-a", got["beforeSrc"])
	assert.Equal(t, "1.4.2", got["afterActual"])
	assert.Equal(t, "1.4.2", got["afterVer"])
	assert.Equal(t, "cat-a", got["afterSrc"])

	// Once the child run finishes and releases idleprov, replacing with 2.0.0
	// succeeds while the previously resolved 1.4.2 wrapper instance retains its
	// bound provenance.
	require.NoError(t, pool.Ensure(context.Background(), []solution.PluginDependency{{
		Name:    "idleprov",
		Kind:    solution.PluginKindProvider,
		Version: "2.0.0",
	}}))
	instVer, instSrc := provider.InfoFromInstance("idleprov", oldInst)
	assert.Equal(t, "1.4.2", instVer)
	assert.Equal(t, "cat-a", instSrc)

	outputDir2 := filepath.Join(tmpDir, "swap-out-2")
	req2 := mcp.CallToolRequest{}
	req2.Params.Name = "run_solution"
	req2.Params.Arguments = map[string]any{
		"path":           parentFile,
		"output_dir":     outputDir2,
		"show_execution": true,
	}
	res2, err := srv.handleRunSolution(context.Background(), req2)
	require.NoError(t, err)
	require.False(t, res2.IsError, "expected success, got: %+v", res2.Content)
	raw2, err := os.ReadFile(filepath.Join(outputDir2, "swap-provenance.json"))
	require.NoError(t, err)
	var got2 map[string]any
	require.NoError(t, json.Unmarshal(raw2, &got2))
	assert.Equal(t, "2.0.0", got2["beforeActual"])
	assert.Equal(t, "2.0.0", got2["beforeVer"])
	assert.Equal(t, "cat-b", got2["beforeSrc"])
	assert.Equal(t, "2.0.0", got2["afterActual"])
	assert.Equal(t, "2.0.0", got2["afterVer"])
	assert.Equal(t, "cat-b", got2["afterSrc"])

	m142 := provider.GlobalMetrics.GetMetricsForVersion("idleprov", "1.4.2")
	require.NotNil(t, m142)
	assert.Equal(t, uint64(2), m142.ExecutionCount)
	m200 := provider.GlobalMetrics.GetMetricsForVersion("idleprov", "2.0.0")
	require.NotNil(t, m200)
	assert.Equal(t, uint64(2), m200.ExecutionCount)
	assert.Nil(t, provider.GlobalMetrics.GetMetricsForVersion("idleprov", "0.1.0"))
}

func TestRegisterFetchedPlugins_BindsFetchedProvenance(t *testing.T) {
	echoBytes := buildMCPEchoPluginBytes(t)
	cache := plugin.NewCache(t.TempDir())
	binPath, err := cache.Put("echo", "3.4.5", plugin.CurrentPlatform(), echoBytes)
	require.NoError(t, err)

	reg := provider.NewRegistry()
	clients, err := plugin.RegisterFetchedPlugins(context.Background(), reg, []plugin.FetchResult{{
		Name:    "echo",
		Kind:    solution.PluginKindProvider,
		Version: "3.4.5",
		Catalog: "team-catalog",
		Path:    binPath,
	}}, nil)
	require.NoError(t, err)
	t.Cleanup(func() { plugin.KillAll(clients) })

	p, ver, src, ok := provider.ResolveProvider(reg, "echo")
	require.True(t, ok)
	require.NotNil(t, p)
	assert.Equal(t, "3.4.5", ver)
	assert.Equal(t, "team-catalog", src)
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
