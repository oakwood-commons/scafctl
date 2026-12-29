// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package mcp

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/Masterminds/semver/v3"
	"github.com/adrg/xdg"
	"github.com/go-logr/logr"
	"github.com/google/jsonschema-go/jsonschema"
	mcpclient "github.com/mark3labs/mcp-go/client"
	"github.com/mark3labs/mcp-go/mcp"
	"github.com/oakwood-commons/scafctl/pkg/catalog"
	"github.com/oakwood-commons/scafctl/pkg/config"
	pkglint "github.com/oakwood-commons/scafctl/pkg/lint"
	"github.com/oakwood-commons/scafctl/pkg/plugin"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/provider/schemahelper"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/solution/bundler"
	"github.com/oakwood-commons/scafctl/pkg/solution/inspect"
	"github.com/oakwood-commons/scafctl/pkg/solution/soltesting"
	"github.com/oakwood-commons/scafctl/pkg/spec"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	zkeyring "github.com/zalando/go-keyring"
)

func TestHandleListSolutions(t *testing.T) {
	t.Run("returns empty when no catalog", func(t *testing.T) {
		srv, err := NewServer(WithServerVersion("test"))
		require.NoError(t, err)

		request := mcp.CallToolRequest{}
		request.Params.Name = "list_solutions"
		request.Params.Arguments = map[string]any{}

		result, err := srv.handleListSolutions(context.Background(), request)
		require.NoError(t, err)
		// Either returns an empty list or an error about catalog — both are acceptable
		require.NotNil(t, result)
	})

	t.Run("accepts name filter", func(t *testing.T) {
		srv, err := NewServer(WithServerVersion("test"))
		require.NoError(t, err)

		request := mcp.CallToolRequest{}
		request.Params.Name = "list_solutions"
		request.Params.Arguments = map[string]any{
			"name": "nonexistent-solution",
		}

		result, err := srv.handleListSolutions(context.Background(), request)
		require.NoError(t, err)
		require.NotNil(t, result)
	})
}

func TestHandleInspectSolution(t *testing.T) {
	t.Run("returns error when path is missing", func(t *testing.T) {
		srv, err := NewServer(WithServerVersion("test"))
		require.NoError(t, err)

		request := mcp.CallToolRequest{}
		request.Params.Name = "inspect_solution"
		request.Params.Arguments = map[string]any{}

		result, err := srv.handleInspectSolution(context.Background(), request)
		require.NoError(t, err)
		assert.True(t, result.IsError)
	})

	t.Run("returns error for nonexistent solution", func(t *testing.T) {
		srv, err := NewServer(WithServerVersion("test"))
		require.NoError(t, err)

		request := mcp.CallToolRequest{}
		request.Params.Name = "inspect_solution"
		request.Params.Arguments = map[string]any{
			"path": "/nonexistent/solution.yaml",
		}

		result, err := srv.handleInspectSolution(context.Background(), request)
		require.NoError(t, err)
		assert.True(t, result.IsError)
		text := result.Content[0].(mcp.TextContent).Text
		assert.Contains(t, text, "loading solution")
	})

	t.Run("returns explanation for valid solution file", func(t *testing.T) {
		srv, err := NewServer(WithServerVersion("test"))
		require.NoError(t, err)

		// Create a valid solution file
		tmpDir := t.TempDir()
		solFile := filepath.Join(tmpDir, "valid-solution.yaml")
		solContent := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: test-inspect
  version: 1.0.0
  description: A solution for inspecting
spec:
  resolvers:
    greeting:
      type: string
      resolve:
        with:
          - provider: cel
            inputs:
              expression: "'Hello!'"
`
		require.NoError(t, os.WriteFile(solFile, []byte(solContent), 0o644))

		request := mcp.CallToolRequest{}
		request.Params.Name = "inspect_solution"
		request.Params.Arguments = map[string]any{
			"path": solFile,
		}

		result, err := srv.handleInspectSolution(context.Background(), request)
		require.NoError(t, err)
		assert.False(t, result.IsError)

		text := result.Content[0].(mcp.TextContent).Text
		var explanation map[string]any
		require.NoError(t, json.Unmarshal([]byte(text), &explanation))
		assert.Contains(t, explanation, "name")
		assert.Equal(t, "test-inspect", explanation["name"])

		// Verify resolvers include source positions
		resolvers := explanation["resolvers"].([]any)
		require.NotEmpty(t, resolvers)
		firstResolver := resolvers[0].(map[string]any)
		sourcePos := firstResolver["sourcePos"]
		require.NotNil(t, sourcePos, "sourcePos should be present in inspection resolvers")
		sp := sourcePos.(map[string]any)
		assert.Greater(t, sp["line"], float64(0), "line should be > 0")
	})
}

func TestHandleLintSolution(t *testing.T) {
	t.Run("returns error when file is missing", func(t *testing.T) {
		srv, err := NewServer(WithServerVersion("test"))
		require.NoError(t, err)

		request := mcp.CallToolRequest{}
		request.Params.Name = "lint_solution"
		request.Params.Arguments = map[string]any{}

		result, err := srv.handleLintSolution(context.Background(), request)
		require.NoError(t, err)
		assert.True(t, result.IsError)
	})

	t.Run("returns error for nonexistent file", func(t *testing.T) {
		srv, err := NewServer(WithServerVersion("test"))
		require.NoError(t, err)

		request := mcp.CallToolRequest{}
		request.Params.Name = "lint_solution"
		request.Params.Arguments = map[string]any{
			"file": "/nonexistent/solution.yaml",
		}

		result, err := srv.handleLintSolution(context.Background(), request)
		require.NoError(t, err)
		assert.True(t, result.IsError)
		text := result.Content[0].(mcp.TextContent).Text
		assert.Contains(t, text, "loading solution")
	})

	t.Run("lints a valid solution file", func(t *testing.T) {
		srv, err := NewServer(WithServerVersion("test"))
		require.NoError(t, err)

		// Use one of the example solution files in the repo
		request := mcp.CallToolRequest{}
		request.Params.Name = "lint_solution"
		request.Params.Arguments = map[string]any{
			"file": "../../examples/actions/conditional-execution.yaml",
		}

		result, err := srv.handleLintSolution(context.Background(), request)
		require.NoError(t, err)
		// Whether it has findings or not, it should return valid JSON
		require.NotNil(t, result)
		if !result.IsError {
			text := result.Content[0].(mcp.TextContent).Text
			var lintResult map[string]any
			require.NoError(t, json.Unmarshal([]byte(text), &lintResult))
			assert.Contains(t, lintResult, "file")
			assert.Contains(t, lintResult, "findings")
		}
	})

	t.Run("severity filter works", func(t *testing.T) {
		srv, err := NewServer(WithServerVersion("test"))
		require.NoError(t, err)

		request := mcp.CallToolRequest{}
		request.Params.Name = "lint_solution"
		request.Params.Arguments = map[string]any{
			"file":     "../../examples/actions/conditional-execution.yaml",
			"severity": "error",
		}

		result, err := srv.handleLintSolution(context.Background(), request)
		require.NoError(t, err)
		require.NotNil(t, result)
	})

	t.Run("reports missing-provider instead of a load error for an undeclared provider", func(t *testing.T) {
		srv, err := NewServer(WithServerVersion("test"))
		require.NoError(t, err)

		dir := t.TempDir()
		file := filepath.Join(dir, "solution.yaml")
		require.NoError(t, os.WriteFile(file, []byte(`apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: lint-unknown
spec:
  resolvers:
    thing:
      description: lookup
      resolve:
        with:
          - provider: does-not-exist
`), 0o600))

		request := mcp.CallToolRequest{}
		request.Params.Name = "lint_solution"
		request.Params.Arguments = map[string]any{"file": file, "severity": "error"}

		result, err := srv.handleLintSolution(context.Background(), request)
		require.NoError(t, err)
		require.False(t, result.IsError, "lint must not turn an undeclared provider into a load error")

		var lintResult struct {
			Findings []struct {
				RuleName string `json:"ruleName"`
			} `json:"findings"`
		}
		require.NoError(t, json.Unmarshal([]byte(result.Content[0].(mcp.TextContent).Text), &lintResult))
		rules := make([]string, 0, len(lintResult.Findings))
		for _, f := range lintResult.Findings {
			rules = append(rules, f.RuleName)
		}
		assert.Contains(t, rules, "missing-provider")
	})

	t.Run("reports spec validation problems as findings instead of a load error", func(t *testing.T) {
		srv, err := NewServer(WithServerVersion("test"))
		require.NoError(t, err)

		dir := t.TempDir()
		file := filepath.Join(dir, "solution.yaml")
		require.NoError(t, os.WriteFile(file, []byte(`apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: lint-lenient
  version: 1.0.0
spec:
  resolvers:
    app:
      dependsOn: [doesNotExist]
      resolve:
        with:
          - provider: static
            inputs:
              value: x
`), 0o600))

		request := mcp.CallToolRequest{}
		request.Params.Name = "lint_solution"
		request.Params.Arguments = map[string]any{"file": file}

		result, err := srv.handleLintSolution(context.Background(), request)
		require.NoError(t, err)
		text := result.Content[0].(mcp.TextContent).Text
		require.False(t, result.IsError, "lint must load leniently, got: %s", text)
		assert.NotContains(t, text, "LOAD_FAILED")
		assert.Contains(t, text, "findings")
		assert.Contains(t, text, "doesNotExist")
	})

	t.Run("lints official providers even when official settings are disabled", func(t *testing.T) {
		disabled := &config.Config{Settings: config.Settings{
			DisableOfficialProviders: true,
			DisableOfficialCatalog:   true,
		}}
		srv, err := NewServer(
			WithServerVersion("test"),
			WithServerContext(config.WithConfig(context.Background(), disabled)),
		)
		require.NoError(t, err)

		dir := t.TempDir()
		file := filepath.Join(dir, "solution.yaml")
		require.NoError(t, os.WriteFile(file, []byte(`apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: lint-official
spec:
  resolvers:
    home:
      description: home dir
      resolve:
        with:
          - provider: exec
            inputs:
              command: "echo hi"
`), 0o600))

		request := mcp.CallToolRequest{}
		request.Params.Name = "lint_solution"
		request.Params.Arguments = map[string]any{"file": file, "severity": "error"}

		result, err := srv.handleLintSolution(context.Background(), request)
		require.NoError(t, err)
		require.False(t, result.IsError, "disabled official settings must not block lint")

		var lintResult struct {
			Findings []struct {
				RuleName string `json:"ruleName"`
			} `json:"findings"`
		}
		require.NoError(t, json.Unmarshal([]byte(result.Content[0].(mcp.TextContent).Text), &lintResult))
		for _, f := range lintResult.Findings {
			assert.NotEqual(t, "missing-provider", f.RuleName)
		}
	})

	t.Run("flags write-operation-in-resolver and http-mutating-in-resolver while allowing GraphQL query POST", func(t *testing.T) {
		srv, err := NewServer(WithServerVersion("test"))
		require.NoError(t, err)

		dir := t.TempDir()
		file := filepath.Join(dir, "solution.yaml")
		require.NoError(t, os.WriteFile(file, []byte(`apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: lint-mutations
spec:
  resolvers:
    delFile:
      description: delete file
      resolve:
        with:
          - provider: file
            inputs:
              operation: delete
              path: ./tmp.txt
    delHttp:
      description: delete http
      resolve:
        with:
          - provider: http
            inputs:
              url: https://api.example.com/items/1
              method: DELETE
    gqlQuery:
      description: read-only GraphQL query
      resolve:
        with:
          - provider: http
            inputs:
              url: https://api.example.com/graphql
              method: POST
              body: '{"query":"{ viewer { login } }"}'
`), 0o600))

		request := mcp.CallToolRequest{}
		request.Params.Name = "lint_solution"
		request.Params.Arguments = map[string]any{"file": file}

		result, err := srv.handleLintSolution(context.Background(), request)
		require.NoError(t, err)
		require.False(t, result.IsError)

		var lintResult struct {
			Findings []struct {
				RuleName string `json:"ruleName"`
				Location string `json:"location"`
			} `json:"findings"`
		}
		require.NoError(t, json.Unmarshal([]byte(result.Content[0].(mcp.TextContent).Text), &lintResult))

		rulesByLoc := make(map[string]string)
		for _, f := range lintResult.Findings {
			rulesByLoc[f.Location] = f.RuleName
		}
		assert.Equal(t, "write-operation-in-resolver", rulesByLoc["resolvers.delFile.resolve.with[0].inputs.operation"])
		assert.Equal(t, "http-mutating-in-resolver", rulesByLoc["resolvers.delHttp.resolve.with[0].inputs.method"])
		assert.NotContains(t, rulesByLoc, "resolvers.gqlQuery.resolve.with[0].inputs.method")
	})

	t.Run("reuses DescriptorCache offline for cached plugins and honors signature enforce", func(t *testing.T) {
		tmpRoot := t.TempDir()
		t.Setenv("XDG_CACHE_HOME", filepath.Join(tmpRoot, "xdg-cache"))
		t.Setenv("XDG_CONFIG_HOME", filepath.Join(tmpRoot, "xdg-config"))
		xdg.Reload()
		t.Cleanup(xdg.Reload)

		const bin = "mcptest"
		pCache := plugin.NewCache(settings.PluginCacheDirFor(bin))
		binPath, putErr := pCache.Put("acme-mcp", "1.0.0", plugin.CurrentPlatform(), []byte("non-executable-stub"))
		require.NoError(t, putErr)

		srv, err := NewServer(WithServerName(bin), WithServerVersion("test"))
		require.NoError(t, err)
		require.NoError(t, srv.descriptorCache.PutForBinary("acme-mcp", binPath, provider.Descriptor{
			Name:            "acme-mcp",
			APIVersion:      "v1",
			Version:         semver.MustParse("1.0.0"),
			Description:     "Acme MCP test provider",
			Capabilities:    []provider.Capability{provider.CapabilityFrom, provider.CapabilityAction},
			WriteOperations: []string{"apply"},
			Schema: schemahelper.ObjectSchema([]string{"operation"}, map[string]*jsonschema.Schema{
				"operation": schemahelper.StringProp("Operation", schemahelper.WithEnum("read", "apply")),
			}),
		}))

		solDir := t.TempDir()
		file := filepath.Join(solDir, "solution.yaml")
		require.NoError(t, os.WriteFile(file, []byte(`apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: mcp-cached-plugin
bundle:
  plugins:
    - name: acme-mcp
      kind: provider
      version: "^1.0.0"
spec:
  resolvers:
    op:
      description: cached plugin op
      resolve:
        with:
          - provider: acme-mcp
            inputs:
              operation: apply
              unknownArg: 1
`), 0o600))

		request := mcp.CallToolRequest{}
		request.Params.Name = "lint_solution"
		request.Params.Arguments = map[string]any{"file": file}

		result, err := srv.handleLintSolution(context.Background(), request)
		require.NoError(t, err)
		require.False(t, result.IsError)

		var lintResult struct {
			Findings []struct {
				RuleName string `json:"ruleName"`
			} `json:"findings"`
		}
		require.NoError(t, json.Unmarshal([]byte(result.Content[0].(mcp.TextContent).Text), &lintResult))
		rules := make(map[string]bool)
		for _, f := range lintResult.Findings {
			rules[f.RuleName] = true
		}
		assert.True(t, rules["write-operation-in-resolver"])
		assert.True(t, rules["unknown-provider-input"])
		assert.False(t, rules["missing-provider"])

		// Signature enforce disables offline descriptor fallback.
		enforcedCfg := &config.Config{
			Plugins: config.PluginsConfig{
				Signatures: config.PluginSignaturesConfig{Mode: "enforce"},
			},
		}
		enforcedSrv, err := NewServer(
			WithServerName(bin),
			WithServerVersion("test"),
			WithServerContext(config.WithConfig(context.Background(), enforcedCfg)),
		)
		require.NoError(t, err)

		enforcedResult, err := enforcedSrv.handleLintSolution(context.Background(), request)
		require.NoError(t, err)
		require.False(t, enforcedResult.IsError)

		var enforcedLint struct {
			Findings []struct {
				RuleName string `json:"ruleName"`
			} `json:"findings"`
		}
		require.NoError(t, json.Unmarshal([]byte(enforcedResult.Content[0].(mcp.TextContent).Text), &enforcedLint))
		for _, f := range enforcedLint.Findings {
			assert.NotEqual(t, "write-operation-in-resolver", f.RuleName)
			assert.NotEqual(t, "unknown-provider-input", f.RuleName)
		}

		// Restricted provider policy skips offline DescriptorCache lookup for denied providers.
		deniedCfg := &config.Config{
			Providers: config.ProvidersPolicyConfig{Denied: []string{"acme-mcp"}},
		}
		deniedSrv, err := NewServer(
			WithServerName(bin),
			WithServerVersion("test"),
			WithServerContext(config.WithConfig(context.Background(), deniedCfg)),
		)
		require.NoError(t, err)

		deniedResult, err := deniedSrv.handleLintSolution(context.Background(), request)
		require.NoError(t, err)
		require.False(t, deniedResult.IsError)

		var deniedLint struct {
			Findings []struct {
				RuleName string `json:"ruleName"`
			} `json:"findings"`
		}
		require.NoError(t, json.Unmarshal([]byte(deniedResult.Content[0].(mcp.TextContent).Text), &deniedLint))
		for _, f := range deniedLint.Findings {
			assert.NotEqual(t, "write-operation-in-resolver", f.RuleName)
			assert.NotEqual(t, "unknown-provider-input", f.RuleName)
		}

		// Denying an unrelated provider preserves offline DescriptorCache lookup for allowed providers.
		otherDeniedCfg := &config.Config{
			Providers: config.ProvidersPolicyConfig{Denied: []string{"unrelated-plugin"}},
		}
		otherDeniedSrv, err := NewServer(
			WithServerName(bin),
			WithServerVersion("test"),
			WithServerContext(config.WithConfig(context.Background(), otherDeniedCfg)),
		)
		require.NoError(t, err)

		otherDeniedResult, err := otherDeniedSrv.handleLintSolution(context.Background(), request)
		require.NoError(t, err)
		require.False(t, otherDeniedResult.IsError)

		var otherDeniedLint struct {
			Findings []struct {
				RuleName string `json:"ruleName"`
			} `json:"findings"`
		}
		require.NoError(t, json.Unmarshal([]byte(otherDeniedResult.Content[0].(mcp.TextContent).Text), &otherDeniedLint))
		otherRules := make(map[string]bool)
		for _, f := range otherDeniedLint.Findings {
			otherRules[f.RuleName] = true
		}
		assert.True(t, otherRules["write-operation-in-resolver"])
		assert.True(t, otherRules["unknown-provider-input"])
	})
}

func TestHandleRenderSolution(t *testing.T) {
	t.Parallel()
	t.Run("missing path returns error", func(t *testing.T) {
		t.Parallel()
		srv, err := NewServer(WithServerVersion("test"))
		require.NoError(t, err)

		request := mcp.CallToolRequest{}
		request.Params.Name = "render_solution"
		request.Params.Arguments = map[string]any{}

		result, err := srv.handleRenderSolution(context.Background(), request)
		require.NoError(t, err)
		assert.True(t, result.IsError)
	})

	t.Run("nonexistent path returns error", func(t *testing.T) {
		srv, err := NewServer(WithServerVersion("test"))
		require.NoError(t, err)

		request := mcp.CallToolRequest{}
		request.Params.Name = "render_solution"
		request.Params.Arguments = map[string]any{
			"path": "/nonexistent/solution.yaml",
		}

		result, err := srv.handleRenderSolution(context.Background(), request)
		require.NoError(t, err)
		assert.True(t, result.IsError)
		text := result.Content[0].(mcp.TextContent).Text
		assert.Contains(t, text, "loading solution")
	})

	t.Run("render action graph from example", func(t *testing.T) {
		srv, err := NewServer(WithServerVersion("test"))
		require.NoError(t, err)

		request := mcp.CallToolRequest{}
		request.Params.Name = "render_solution"
		request.Params.Arguments = map[string]any{
			"path": "../../examples/actions/hello-world.yaml",
		}

		result, err := srv.handleRenderSolution(context.Background(), request)
		require.NoError(t, err)
		require.NotNil(t, result)
		if !result.IsError {
			text := result.Content[0].(mcp.TextContent).Text
			assert.NotEmpty(t, text)
			// Action graph is rendered as JSON text
			assert.Contains(t, text, "actions")
		}
	})

	t.Run("render resolver graph from example", func(t *testing.T) {
		srv, err := NewServer(WithServerVersion("test"))
		require.NoError(t, err)

		request := mcp.CallToolRequest{}
		request.Params.Name = "render_solution"
		request.Params.Arguments = map[string]any{
			"path":       "../../examples/actions/hello-world.yaml",
			"graph_type": "resolver",
		}

		result, err := srv.handleRenderSolution(context.Background(), request)
		require.NoError(t, err)
		require.NotNil(t, result)
		if !result.IsError {
			text := result.Content[0].(mcp.TextContent).Text
			var parsed map[string]any
			require.NoError(t, json.Unmarshal([]byte(text), &parsed))
			assert.Contains(t, parsed, "nodes")
			assert.Contains(t, parsed, "phases")
		}
	})

	t.Run("render action-deps graph from example", func(t *testing.T) {
		srv, err := NewServer(WithServerVersion("test"))
		require.NoError(t, err)

		request := mcp.CallToolRequest{}
		request.Params.Name = "render_solution"
		request.Params.Arguments = map[string]any{
			"path":       "../../examples/actions/hello-world.yaml",
			"graph_type": "action-deps",
		}

		result, err := srv.handleRenderSolution(context.Background(), request)
		require.NoError(t, err)
		require.NotNil(t, result)
		if !result.IsError {
			text := result.Content[0].(mcp.TextContent).Text
			var parsed map[string]any
			require.NoError(t, json.Unmarshal([]byte(text), &parsed))
			assert.Contains(t, parsed, "phases")
			assert.Contains(t, parsed, "stats")
		}
	})

	t.Run("solution without workflow auto-falls back to resolver graph", func(t *testing.T) {
		// Create a solution with only resolvers, no workflow
		tmpDir := t.TempDir()
		solFile := filepath.Join(tmpDir, "resolvers-only.yaml")
		solContent := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: resolvers-only
  version: 1.0.0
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
		require.NoError(t, os.WriteFile(solFile, []byte(solContent), 0o644))

		srv, err := NewServer(WithServerVersion("test"))
		require.NoError(t, err)

		request := mcp.CallToolRequest{}
		request.Params.Name = "render_solution"
		request.Params.Arguments = map[string]any{
			"path": solFile,
		}

		result, err := srv.handleRenderSolution(context.Background(), request)
		require.NoError(t, err)
		// Should auto-fallback to resolver graph instead of erroring
		assert.False(t, result.IsError, "resolver-only solution should auto-fallback to resolver graph")
		text := result.Content[0].(mcp.TextContent).Text
		var parsed map[string]any
		require.NoError(t, json.Unmarshal([]byte(text), &parsed))
		assert.Contains(t, parsed, "nodes")
	})

	t.Run("solution without resolvers returns error for resolver graph", func(t *testing.T) {
		// Create a solution with workflow but no resolvers
		tmpDir := t.TempDir()
		solFile := filepath.Join(tmpDir, "workflow-only.yaml")
		solContent := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: workflow-only
  version: 1.0.0
spec:
  workflow:
    actions:
      greet:
        provider: message
        inputs:
          message: "hello"
`
		require.NoError(t, os.WriteFile(solFile, []byte(solContent), 0o644))

		srv, err := NewServer(WithServerVersion("test"))
		require.NoError(t, err)

		request := mcp.CallToolRequest{}
		request.Params.Name = "render_solution"
		request.Params.Arguments = map[string]any{
			"path":       solFile,
			"graph_type": "resolver",
		}

		result, err := srv.handleRenderSolution(context.Background(), request)
		require.NoError(t, err)
		assert.True(t, result.IsError)
		text := result.Content[0].(mcp.TextContent).Text
		assert.Contains(t, text, "resolvers")
	})

	t.Run("invalid graph_type defaults to action", func(t *testing.T) {
		srv, err := NewServer(WithServerVersion("test"))
		require.NoError(t, err)

		request := mcp.CallToolRequest{}
		request.Params.Name = "render_solution"
		request.Params.Arguments = map[string]any{
			"path":       "../../examples/actions/hello-world.yaml",
			"graph_type": "unknown-type",
		}

		result, err := srv.handleRenderSolution(context.Background(), request)
		require.NoError(t, err)
		// Default case falls through to action graph rendering
		require.NotNil(t, result)
	})

	t.Run("invalid params type returns error", func(t *testing.T) {
		srv, err := NewServer(WithServerVersion("test"))
		require.NoError(t, err)

		request := mcp.CallToolRequest{}
		request.Params.Name = "render_solution"
		request.Params.Arguments = map[string]any{
			"path":   "../../examples/actions/hello-world.yaml",
			"params": "not-an-object",
		}

		result, err := srv.handleRenderSolution(context.Background(), request)
		require.NoError(t, err)
		assert.True(t, result.IsError)
		text := result.Content[0].(mcp.TextContent).Text
		assert.Contains(t, text, "params")
	})
}

func TestHandleRenderEffectiveSolution(t *testing.T) {
	t.Parallel()

	t.Run("missing path returns error", func(t *testing.T) {
		t.Parallel()
		srv, err := NewServer(WithServerVersion("test"))
		require.NoError(t, err)

		request := mcp.CallToolRequest{}
		request.Params.Name = "render_effective_solution"
		request.Params.Arguments = map[string]any{}

		result, err := srv.handleRenderEffectiveSolution(context.Background(), request)
		require.NoError(t, err)
		assert.True(t, result.IsError)
	})

	t.Run("nonexistent path returns error", func(t *testing.T) {
		t.Parallel()
		srv, err := NewServer(WithServerVersion("test"))
		require.NoError(t, err)

		request := mcp.CallToolRequest{}
		request.Params.Name = "render_effective_solution"
		request.Params.Arguments = map[string]any{
			"path": "/nonexistent/solution.yaml",
		}

		result, err := srv.handleRenderEffectiveSolution(context.Background(), request)
		require.NoError(t, err)
		assert.True(t, result.IsError)
		text := result.Content[0].(mcp.TextContent).Text
		assert.Contains(t, text, "loading solution")
	})

	t.Run("renders effective document as yaml by default", func(t *testing.T) {
		t.Parallel()
		srv, err := NewServer(WithServerVersion("test"))
		require.NoError(t, err)

		request := mcp.CallToolRequest{}
		request.Params.Name = "render_effective_solution"
		request.Params.Arguments = map[string]any{
			"path": "../../examples/actions/hello-world.yaml",
		}

		result, err := srv.handleRenderEffectiveSolution(context.Background(), request)
		require.NoError(t, err)
		require.NotNil(t, result)
		require.False(t, result.IsError)
		text := result.Content[0].(mcp.TextContent).Text
		assert.Contains(t, text, "apiVersion:")
		assert.Contains(t, text, "kind: Solution")
	})

	t.Run("renders workflow section as json", func(t *testing.T) {
		t.Parallel()
		srv, err := NewServer(WithServerVersion("test"))
		require.NoError(t, err)

		request := mcp.CallToolRequest{}
		request.Params.Name = "render_effective_solution"
		request.Params.Arguments = map[string]any{
			"path":    "../../examples/actions/hello-world.yaml",
			"section": "workflow",
			"format":  "json",
		}

		result, err := srv.handleRenderEffectiveSolution(context.Background(), request)
		require.NoError(t, err)
		require.NotNil(t, result)
		require.False(t, result.IsError)
		text := result.Content[0].(mcp.TextContent).Text
		var parsed map[string]any
		require.NoError(t, json.Unmarshal([]byte(text), &parsed))
		assert.Contains(t, parsed, "actions")
	})

	t.Run("invalid section returns error", func(t *testing.T) {
		t.Parallel()
		srv, err := NewServer(WithServerVersion("test"))
		require.NoError(t, err)

		request := mcp.CallToolRequest{}
		request.Params.Name = "render_effective_solution"
		request.Params.Arguments = map[string]any{
			"path":    "../../examples/actions/hello-world.yaml",
			"section": "bogus",
		}

		result, err := srv.handleRenderEffectiveSolution(context.Background(), request)
		require.NoError(t, err)
		require.NotNil(t, result)
		assert.True(t, result.IsError)
		text := result.Content[0].(mcp.TextContent).Text
		assert.Contains(t, text, "rendering effective solution")
	})
}

func TestHandlePreviewResolvers(t *testing.T) {
	t.Run("missing path returns error", func(t *testing.T) {
		srv, err := NewServer(WithServerVersion("test"))
		require.NoError(t, err)

		request := mcp.CallToolRequest{}
		request.Params.Name = "preview_resolvers"
		request.Params.Arguments = map[string]any{}

		result, err := srv.handlePreviewResolvers(context.Background(), request)
		require.NoError(t, err)
		assert.True(t, result.IsError)
	})

	t.Run("nonexistent path returns error", func(t *testing.T) {
		srv, err := NewServer(WithServerVersion("test"))
		require.NoError(t, err)

		request := mcp.CallToolRequest{}
		request.Params.Name = "preview_resolvers"
		request.Params.Arguments = map[string]any{
			"path": "/nonexistent/solution.yaml",
		}

		result, err := srv.handlePreviewResolvers(context.Background(), request)
		require.NoError(t, err)
		assert.True(t, result.IsError)
	})

	t.Run("solution without resolvers returns empty", func(t *testing.T) {
		tmpDir := t.TempDir()
		solFile := filepath.Join(tmpDir, "no-resolvers.yaml")
		solContent := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: no-resolvers
  version: 1.0.0
spec:
  workflow:
    actions:
      greet:
        provider: message
        inputs:
          message: "hello"
`
		require.NoError(t, os.WriteFile(solFile, []byte(solContent), 0o644))

		srv, err := NewServer(WithServerVersion("test"))
		require.NoError(t, err)

		request := mcp.CallToolRequest{}
		request.Params.Name = "preview_resolvers"
		request.Params.Arguments = map[string]any{
			"path": solFile,
		}

		result, err := srv.handlePreviewResolvers(context.Background(), request)
		require.NoError(t, err)
		assert.False(t, result.IsError)

		text := result.Content[0].(mcp.TextContent).Text
		var parsed map[string]any
		require.NoError(t, json.Unmarshal([]byte(text), &parsed))
		assert.Contains(t, parsed, "message")
	})

	t.Run("previews static resolvers", func(t *testing.T) {
		tmpDir := t.TempDir()
		solFile := filepath.Join(tmpDir, "static-resolvers.yaml")
		solContent := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: static-resolvers
  version: 1.0.0
spec:
  resolvers:
    greeting:
      type: string
      resolve:
        with:
          - provider: cel
            inputs:
              expression: "'Hello World'"
    count:
      type: int
      resolve:
        with:
          - provider: cel
            inputs:
              expression: "42"
`
		require.NoError(t, os.WriteFile(solFile, []byte(solContent), 0o644))

		srv, err := NewServer(WithServerVersion("test"))
		require.NoError(t, err)

		request := mcp.CallToolRequest{}
		request.Params.Name = "preview_resolvers"
		request.Params.Arguments = map[string]any{
			"path": solFile,
		}

		result, err := srv.handlePreviewResolvers(context.Background(), request)
		require.NoError(t, err)
		assert.False(t, result.IsError)

		text := result.Content[0].(mcp.TextContent).Text
		var parsed map[string]any
		require.NoError(t, json.Unmarshal([]byte(text), &parsed))
		assert.Equal(t, float64(2), parsed["total"])
		assert.Equal(t, float64(2), parsed["resolved"])

		resolvers := parsed["resolvers"].(map[string]any)
		greeting := resolvers["greeting"].(map[string]any)
		assert.Equal(t, "Hello World", greeting["value"])
		assert.Equal(t, "resolved", greeting["status"])
		assert.Equal(t, "cel", greeting["provider"])

		// Verify source position is included
		sourcePos := greeting["sourcePos"]
		require.NotNil(t, sourcePos, "sourcePos should be present for resolvers")
		sp := sourcePos.(map[string]any)
		assert.Greater(t, sp["line"], float64(0), "line should be > 0")
		assert.Greater(t, sp["column"], float64(0), "column should be > 0")
	})

	t.Run("invalid params type returns error", func(t *testing.T) {
		tmpDir := t.TempDir()
		solFile := filepath.Join(tmpDir, "sol.yaml")
		solContent := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: test
  version: 1.0.0
spec:
  resolvers:
    x:
      resolve:
        with:
          - provider: cel
            inputs:
              expression: "'ok'"
`
		require.NoError(t, os.WriteFile(solFile, []byte(solContent), 0o644))

		srv, err := NewServer(WithServerVersion("test"))
		require.NoError(t, err)

		request := mcp.CallToolRequest{}
		request.Params.Name = "preview_resolvers"
		request.Params.Arguments = map[string]any{
			"path":   solFile,
			"params": "not-an-object",
		}

		result, err := srv.handlePreviewResolvers(context.Background(), request)
		require.NoError(t, err)
		assert.True(t, result.IsError)
	})

	t.Run("response includes __plan topology", func(t *testing.T) {
		tmpDir := t.TempDir()
		solFile := filepath.Join(tmpDir, "plan-preview.yaml")
		solContent := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: plan-preview
  version: 1.0.0
spec:
  resolvers:
    base:
      type: string
      resolve:
        with:
          - provider: cel
            inputs:
              expression: "'root'"
    derived:
      type: string
      resolve:
        with:
          - provider: cel
            inputs:
              expression: "_.base + '-derived'"
`
		require.NoError(t, os.WriteFile(solFile, []byte(solContent), 0o644))

		srv, err := NewServer(WithServerVersion("test"))
		require.NoError(t, err)

		request := mcp.CallToolRequest{}
		request.Params.Name = "preview_resolvers"
		request.Params.Arguments = map[string]any{
			"path": solFile,
		}

		result, err := srv.handlePreviewResolvers(context.Background(), request)
		require.NoError(t, err)
		assert.False(t, result.IsError)

		text := result.Content[0].(mcp.TextContent).Text
		var parsed map[string]any
		require.NoError(t, json.Unmarshal([]byte(text), &parsed))

		// __plan topology should be present in the response
		plan, ok := parsed["plan"]
		assert.True(t, ok, "plan should be present in preview_resolvers response")
		require.NotNil(t, plan)

		planMap, ok := plan.(map[string]any)
		require.True(t, ok, "plan should be map[string]any")
		assert.Contains(t, planMap, "base", "plan should contain base resolver")
		assert.Contains(t, planMap, "derived", "plan should contain derived resolver")

		basePlan, ok := planMap["base"].(map[string]any)
		require.True(t, ok, "base plan entry should be map[string]any")
		assert.Equal(t, float64(1), basePlan["phase"], "base should be in phase 1")
		assert.Equal(t, float64(0), basePlan["dependencyCount"], "base should have no dependencies")

		derivedPlan, ok := planMap["derived"].(map[string]any)
		require.True(t, ok, "derived plan entry should be map[string]any")
		assert.Equal(t, float64(2), derivedPlan["phase"], "derived should be in phase 2")
		assert.Equal(t, float64(1), derivedPlan["dependencyCount"], "derived should have 1 dependency")
	})

	t.Run("validation failure is non-fatal by default and includes values plus diagnostics", func(t *testing.T) {
		tmpDir := t.TempDir()
		solFile := filepath.Join(tmpDir, "badval.yaml")
		solContent := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: badval
  version: 1.0.0
spec:
  resolvers:
    name:
      type: string
      resolve:
        with:
          - provider: static
            inputs:
              value: "Bob"
      validate:
        with:
          - provider: validation
            inputs:
              match: "^Alice$"
              message: "name must be Alice"
`
		require.NoError(t, os.WriteFile(solFile, []byte(solContent), 0o644))

		srv, err := NewServer(WithServerVersion("test"))
		require.NoError(t, err)

		request := mcp.CallToolRequest{}
		request.Params.Name = "preview_resolvers"
		request.Params.Arguments = map[string]any{
			"path": solFile,
		}

		result, err := srv.handlePreviewResolvers(context.Background(), request)
		require.NoError(t, err)
		assert.False(t, result.IsError, "validation failure must be non-fatal by default")

		text := result.Content[0].(mcp.TextContent).Text
		var parsed map[string]any
		require.NoError(t, json.Unmarshal([]byte(text), &parsed))

		assert.Equal(t, false, parsed["valid"], "valid should be false when validation fails")
		diagnostics, ok := parsed["diagnostics"].([]any)
		require.True(t, ok, "diagnostics should be present")
		assert.NotEmpty(t, diagnostics)

		resolvers := parsed["resolvers"].(map[string]any)
		name := resolvers["name"].(map[string]any)
		assert.Equal(t, "Bob", name["value"], "partial value must still be returned")
		assert.Equal(t, "failed", name["status"])
	})

	t.Run("strict mode reports error but still includes values", func(t *testing.T) {
		tmpDir := t.TempDir()
		solFile := filepath.Join(tmpDir, "badval-strict.yaml")
		solContent := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: badval-strict
  version: 1.0.0
spec:
  resolvers:
    name:
      type: string
      resolve:
        with:
          - provider: static
            inputs:
              value: "Bob"
      validate:
        with:
          - provider: validation
            inputs:
              match: "^Alice$"
              message: "name must be Alice"
`
		require.NoError(t, os.WriteFile(solFile, []byte(solContent), 0o644))

		srv, err := NewServer(WithServerVersion("test"))
		require.NoError(t, err)

		request := mcp.CallToolRequest{}
		request.Params.Name = "preview_resolvers"
		request.Params.Arguments = map[string]any{
			"path":   solFile,
			"strict": true,
		}

		result, err := srv.handlePreviewResolvers(context.Background(), request)
		require.NoError(t, err)
		assert.True(t, result.IsError, "strict mode must report an error on validation failure")

		text := result.Content[0].(mcp.TextContent).Text
		var parsed map[string]any
		require.NoError(t, json.Unmarshal([]byte(text), &parsed))

		assert.Equal(t, false, parsed["valid"])
		resolvers := parsed["resolvers"].(map[string]any)
		name := resolvers["name"].(map[string]any)
		assert.Equal(t, "Bob", name["value"], "values must still be included in strict mode")
	})

	t.Run("resolve-phase failure preserves successfully-resolved values plus diagnostics", func(t *testing.T) {
		tmpDir := t.TempDir()
		solFile := filepath.Join(tmpDir, "resolve-fail.yaml")
		// "good" resolves to a plain string; "bad" hard-fails in the resolve
		// phase (an undefined Go-template function fails to parse, so the source
		// produces no value). The successful value must survive.
		solContent := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: resolve-fail
  version: 1.0.0
spec:
  resolvers:
    good:
      resolve:
        with:
          - provider: static
            inputs:
              value: i-resolved
    bad:
      resolve:
        with:
          - provider: go-template
            inputs:
              template: "{{ undefinedFunc .x }}"
              data:
                x: hello
`
		require.NoError(t, os.WriteFile(solFile, []byte(solContent), 0o644))

		srv, err := NewServer(WithServerVersion("test"))
		require.NoError(t, err)

		request := mcp.CallToolRequest{}
		request.Params.Name = "preview_resolvers"
		request.Params.Arguments = map[string]any{
			"path": solFile,
		}

		result, err := srv.handlePreviewResolvers(context.Background(), request)
		require.NoError(t, err)
		assert.False(t, result.IsError,
			"a resolve-phase failure must be non-fatal by default (values preserved)")

		text := result.Content[0].(mcp.TextContent).Text
		var parsed map[string]any
		require.NoError(t, json.Unmarshal([]byte(text), &parsed))

		assert.Equal(t, false, parsed["valid"], "valid should be false on a resolve-phase failure")
		diagnostics, ok := parsed["diagnostics"].([]any)
		require.True(t, ok, "diagnostics should be present on a resolve-phase failure")
		assert.NotEmpty(t, diagnostics)

		resolvers := parsed["resolvers"].(map[string]any)
		good := resolvers["good"].(map[string]any)
		assert.Equal(t, "i-resolved", good["value"],
			"a successfully-resolved value must survive a sibling resolve-phase failure")
		assert.Equal(t, "resolved", good["status"])

		bad := resolvers["bad"].(map[string]any)
		assert.Equal(t, "failed", bad["status"], "the failed resolver must be reported as failed")
	})
}

type recordingElicitationHandler struct {
	calls     int
	requests  []mcp.ElicitationRequest
	responses map[string]any
}

func (h *recordingElicitationHandler) Elicit(_ context.Context, req mcp.ElicitationRequest) (*mcp.ElicitationResult, error) {
	h.calls++
	h.requests = append(h.requests, req)
	return &mcp.ElicitationResult{
		ElicitationResponse: mcp.ElicitationResponse{
			Action:  mcp.ElicitationResponseActionAccept,
			Content: h.responses,
		},
	}, nil
}

func TestHandlePreviewResolvers_SubgraphScoping(t *testing.T) {
	t.Parallel()

	tmpDir := t.TempDir()
	solFile := filepath.Join(tmpDir, "subgraph.yaml")
	solContent := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: subgraph-test
  version: 1.0.0
spec:
  resolvers:
    orgBase:
      type: string
      resolve:
        with:
          - provider: static
            inputs:
              value: acme
    owner:
      type: string
      resolve:
        with:
          - provider: cel
            inputs:
              expression: "_.orgBase + '-platform'"
    allowedPrefix:
      type: string
      resolve:
        with:
          - provider: static
            inputs:
              value: acme-
    validatedTarget:
      type: string
      resolve:
        with:
          - provider: cel
            inputs:
              expression: "_.owner"
      validate:
        with:
          - provider: cel
            inputs:
              expression: "__self.startsWith(_.allowedPrefix)"
              message: "must start with allowedPrefix"
    brokenOther:
      type: int
      resolve:
        with:
          - provider: cel
            inputs:
              expression: "1 / 0"
    unrelatedRequiredParam:
      type: string
      resolve:
        with:
          - provider: parameter
            inputs:
              key: unused_secret_key
    neededParam:
      type: string
      description: Required target input
      resolve:
        with:
          - provider: parameter
            inputs:
              key: needed_key
    paramConsumer:
      type: string
      resolve:
        with:
          - provider: cel
            inputs:
              expression: "_.neededParam + '-ready'"
`
	require.NoError(t, os.WriteFile(solFile, []byte(solContent), 0o600))

	t.Run("executes only target resolver and inferred dependencies while skipping unrelated failing resolver", func(t *testing.T) {
		t.Parallel()

		srv, err := NewServer(WithServerName("mycli"), WithServerVersion("test"))
		require.NoError(t, err)

		elicitHandler := &recordingElicitationHandler{}
		c, err := mcpclient.NewInProcessClientWithOptions(
			srv.mcpServer,
			mcpclient.WithElicitationHandler(elicitHandler),
		)
		require.NoError(t, err)
		t.Cleanup(func() { _ = c.Close() })

		require.NoError(t, c.Start(t.Context()))
		_, err = c.Initialize(t.Context(), mcp.InitializeRequest{
			Params: mcp.InitializeParams{
				ProtocolVersion: mcp.LATEST_PROTOCOL_VERSION,
				ClientInfo:      mcp.Implementation{Name: "test-client", Version: "1.0.0"},
			},
		})
		require.NoError(t, err)

		req := mcp.CallToolRequest{}
		req.Params.Name = "preview_resolvers"
		req.Params.Arguments = map[string]any{
			"path":     solFile,
			"resolver": "owner",
			"strict":   true,
		}

		result, err := c.CallTool(t.Context(), req)
		require.NoError(t, err)
		require.False(t, result.IsError, "unrelated failing resolver must not fail targeted preview")
		assert.Equal(t, 0, elicitHandler.calls, "unrelated missing parameter outside subgraph must not be elicited")

		text := result.Content[0].(mcp.TextContent).Text
		var parsed map[string]any
		require.NoError(t, json.Unmarshal([]byte(text), &parsed))

		assert.Equal(t, true, parsed["valid"])
		assert.NotContains(t, parsed, "diagnostics")
		assert.Equal(t, "owner", parsed["filter"])
		assert.Equal(t, float64(2), parsed["total"])
		assert.Equal(t, float64(2), parsed["resolved"])

		resolvers := parsed["resolvers"].(map[string]any)
		assert.Len(t, resolvers, 2)
		assert.Contains(t, resolvers, "orgBase")
		assert.Contains(t, resolvers, "owner")
		assert.NotContains(t, resolvers, "brokenOther")
		assert.NotContains(t, resolvers, "unrelatedRequiredParam")

		owner := resolvers["owner"].(map[string]any)
		assert.Equal(t, "acme-platform", owner["value"])
		assert.Equal(t, "resolved", owner["status"])
	})

	t.Run("includes cross-resolver validation dependencies in subgraph", func(t *testing.T) {
		t.Parallel()

		srv, err := NewServer(WithServerVersion("test"))
		require.NoError(t, err)

		request := mcp.CallToolRequest{}
		request.Params.Name = "preview_resolvers"
		request.Params.Arguments = map[string]any{
			"path":     solFile,
			"resolver": "validatedTarget",
			"strict":   true,
		}

		result, err := srv.handlePreviewResolvers(t.Context(), request)
		require.NoError(t, err)
		require.False(t, result.IsError)

		text := result.Content[0].(mcp.TextContent).Text
		var parsed map[string]any
		require.NoError(t, json.Unmarshal([]byte(text), &parsed))

		assert.Equal(t, true, parsed["valid"])
		assert.Equal(t, float64(4), parsed["total"])
		assert.Equal(t, float64(4), parsed["resolved"])

		resolvers := parsed["resolvers"].(map[string]any)
		assert.Contains(t, resolvers, "orgBase")
		assert.Contains(t, resolvers, "owner")
		assert.Contains(t, resolvers, "allowedPrefix")
		assert.Contains(t, resolvers, "validatedTarget")
		assert.NotContains(t, resolvers, "brokenOther")
	})

	t.Run("elicits in-subgraph missing parameter while skipping out-of-subgraph missing parameter", func(t *testing.T) {
		t.Parallel()

		srv, err := NewServer(WithServerName("mycli"), WithServerVersion("test"))
		require.NoError(t, err)

		elicitHandler := &recordingElicitationHandler{
			responses: map[string]any{"needed_key": "supplied"},
		}
		c, err := mcpclient.NewInProcessClientWithOptions(
			srv.mcpServer,
			mcpclient.WithElicitationHandler(elicitHandler),
		)
		require.NoError(t, err)
		t.Cleanup(func() { _ = c.Close() })

		require.NoError(t, c.Start(t.Context()))
		_, err = c.Initialize(t.Context(), mcp.InitializeRequest{
			Params: mcp.InitializeParams{
				ProtocolVersion: mcp.LATEST_PROTOCOL_VERSION,
				ClientInfo:      mcp.Implementation{Name: "test-client", Version: "1.0.0"},
			},
		})
		require.NoError(t, err)

		req := mcp.CallToolRequest{}
		req.Params.Name = "preview_resolvers"
		req.Params.Arguments = map[string]any{
			"path":     solFile,
			"resolver": "paramConsumer",
			"strict":   true,
		}

		result, err := c.CallTool(t.Context(), req)
		require.NoError(t, err)
		require.False(t, result.IsError)
		require.Equal(t, 1, elicitHandler.calls)

		schemaJSON, err := json.Marshal(elicitHandler.requests[0].Params.RequestedSchema)
		require.NoError(t, err)
		var decodedSchema struct {
			Required   []string                     `json:"required"`
			Properties map[string]map[string]string `json:"properties"`
		}
		require.NoError(t, json.Unmarshal(schemaJSON, &decodedSchema))
		assert.Equal(t, []string{"needed_key"}, decodedSchema.Required)
		assert.Equal(t, "Required target input", decodedSchema.Properties["needed_key"]["description"])
		assert.NotContains(t, decodedSchema.Properties, "unused_secret_key")

		var parsed map[string]any
		require.NoError(t, json.Unmarshal([]byte(result.Content[0].(mcp.TextContent).Text), &parsed))
		assert.Equal(t, true, parsed["valid"])
		assert.Equal(t, float64(2), parsed["total"])
		assert.Equal(t, float64(2), parsed["resolved"])

		resolvers := parsed["resolvers"].(map[string]any)
		assert.Equal(t, "supplied-ready", resolvers["paramConsumer"].(map[string]any)["value"])
	})

	t.Run("unknown resolver returns ErrCodeInvalidInput upfront without executing broken resolvers", func(t *testing.T) {
		t.Parallel()

		srv, err := NewServer(WithServerVersion("test"))
		require.NoError(t, err)

		request := mcp.CallToolRequest{}
		request.Params.Name = "preview_resolvers"
		request.Params.Arguments = map[string]any{
			"path":     solFile,
			"resolver": "nonexistentResolver",
		}

		result, err := srv.handlePreviewResolvers(t.Context(), request)
		require.NoError(t, err)
		require.True(t, result.IsError)

		text := result.Content[0].(mcp.TextContent).Text
		var parsed map[string]any
		require.NoError(t, json.Unmarshal([]byte(text), &parsed))
		assert.Equal(t, ErrCodeInvalidInput, parsed["code"])
		assert.Equal(t, "resolver", parsed["field"])
		assert.Contains(t, parsed["message"], "nonexistentResolver")
		assert.NotEmpty(t, parsed["suggestion"])
	})

	t.Run("workflow-only solution with explicit resolver filter returns ErrCodeInvalidInput", func(t *testing.T) {
		t.Parallel()

		wfDir := t.TempDir()
		wfFile := filepath.Join(wfDir, "workflow-only.yaml")
		wfContent := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: workflow-only
  version: 1.0.0
spec:
  workflow:
    actions:
      greet:
        provider: message
        inputs:
          message: "hello"
`
		require.NoError(t, os.WriteFile(wfFile, []byte(wfContent), 0o600))

		srv, err := NewServer(WithServerVersion("test"))
		require.NoError(t, err)

		request := mcp.CallToolRequest{}
		request.Params.Name = "preview_resolvers"
		request.Params.Arguments = map[string]any{
			"path":     wfFile,
			"resolver": "missingTarget",
		}

		result, err := srv.handlePreviewResolvers(t.Context(), request)
		require.NoError(t, err)
		require.True(t, result.IsError)

		text := result.Content[0].(mcp.TextContent).Text
		var parsed map[string]any
		require.NoError(t, json.Unmarshal([]byte(text), &parsed))
		assert.Equal(t, ErrCodeInvalidInput, parsed["code"])
		assert.Equal(t, "resolver", parsed["field"])
		assert.Contains(t, parsed["message"], "missingTarget")
	})
}

func TestHandlePreviewResolvers_ParameterKeyAndDefaultElicitation(t *testing.T) {
	t.Parallel()

	t.Run("falsy default is honored without elicitation and inputs.key matches provided params", func(t *testing.T) {
		t.Parallel()

		tmpDir := t.TempDir()
		solFile := filepath.Join(tmpDir, "param-default.yaml")
		solContent := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: param-default
  version: 1.0.0
spec:
  resolvers:
    pr_number:
      type: int
      description: Pull request number
      resolve:
        with:
          - provider: parameter
            inputs:
              key: pr
              default: 0
    label:
      type: string
      resolve:
        with:
          - provider: cel
            inputs:
              expression: "'item-' + string(_.pr_number)"
`
		require.NoError(t, os.WriteFile(solFile, []byte(solContent), 0o600))

		srv, err := NewServer(WithServerName("mycli"), WithServerVersion("test"))
		require.NoError(t, err)

		elicitHandler := &recordingElicitationHandler{
			responses: map[string]any{"pr_number": "999", "pr": "999"},
		}
		c, err := mcpclient.NewInProcessClientWithOptions(
			srv.mcpServer,
			mcpclient.WithElicitationHandler(elicitHandler),
		)
		require.NoError(t, err)
		t.Cleanup(func() { _ = c.Close() })

		require.NoError(t, c.Start(t.Context()))
		_, err = c.Initialize(t.Context(), mcp.InitializeRequest{
			Params: mcp.InitializeParams{
				ProtocolVersion: mcp.LATEST_PROTOCOL_VERSION,
				ClientInfo:      mcp.Implementation{Name: "test-client", Version: "1.0.0"},
			},
		})
		require.NoError(t, err)

		// Omitted parameter uses default: 0 and never triggers elicitation.
		resDefault, err := c.CallTool(t.Context(), mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Name:      "preview_resolvers",
				Arguments: map[string]any{"path": solFile},
			},
		})
		require.NoError(t, err)
		require.False(t, resDefault.IsError)
		assert.Equal(t, 0, elicitHandler.calls, "default: 0 must skip elicitation")

		var parsedDefault map[string]any
		require.NoError(t, json.Unmarshal([]byte(resDefault.Content[0].(mcp.TextContent).Text), &parsedDefault))
		resolversDefault := parsedDefault["resolvers"].(map[string]any)
		assert.Equal(t, float64(0), resolversDefault["pr_number"].(map[string]any)["value"])
		assert.Equal(t, "item-0", resolversDefault["label"].(map[string]any)["value"])

		// Provided via inputs.key ("pr": 5) resolves cleanly without elicitation.
		resProvided, err := c.CallTool(t.Context(), mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Name: "preview_resolvers",
				Arguments: map[string]any{
					"path":   solFile,
					"params": map[string]any{"pr": 5},
				},
			},
		})
		require.NoError(t, err)
		require.False(t, resProvided.IsError)
		assert.Equal(t, 0, elicitHandler.calls)

		var parsedProvided map[string]any
		require.NoError(t, json.Unmarshal([]byte(resProvided.Content[0].(mcp.TextContent).Text), &parsedProvided))
		resolversProvided := parsedProvided["resolvers"].(map[string]any)
		assert.Equal(t, float64(5), resolversProvided["pr_number"].(map[string]any)["value"])
		assert.Equal(t, "item-5", resolversProvided["label"].(map[string]any)["value"])
	})

	t.Run("elicits missing parameter under inputs.key rather than resolver name and respects aliases and fallbacks", func(t *testing.T) {
		t.Parallel()

		tmpDir := t.TempDir()
		solFile := filepath.Join(tmpDir, "param-elicit.yaml")
		solContent := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: param-elicit
  version: 1.0.0
spec:
  resolvers:
    pr_number:
      type: int
      description: Pull request number
      resolve:
        with:
          - provider: parameter
            inputs:
              key: pr
    target_env:
      type: string
      resolve:
        with:
          - provider: parameter
            inputs:
              keys: [environment, env]
    region_with_fallback:
      type: string
      resolve:
        with:
          - provider: parameter
            inputs:
              key: region
          - provider: static
            inputs:
              value: us-east-1
`
		require.NoError(t, os.WriteFile(solFile, []byte(solContent), 0o600))

		srv, err := NewServer(WithServerVersion("test"))
		require.NoError(t, err)

		elicitHandler := &recordingElicitationHandler{
			responses: map[string]any{"pr": "42"},
		}
		c, err := mcpclient.NewInProcessClientWithOptions(
			srv.mcpServer,
			mcpclient.WithElicitationHandler(elicitHandler),
		)
		require.NoError(t, err)
		t.Cleanup(func() { _ = c.Close() })

		require.NoError(t, c.Start(t.Context()))
		_, err = c.Initialize(t.Context(), mcp.InitializeRequest{
			Params: mcp.InitializeParams{
				ProtocolVersion: mcp.LATEST_PROTOCOL_VERSION,
				ClientInfo:      mcp.Implementation{Name: "test-client", Version: "1.0.0"},
			},
		})
		require.NoError(t, err)

		res, err := c.CallTool(t.Context(), mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Name: "preview_resolvers",
				Arguments: map[string]any{
					"path":   solFile,
					"params": map[string]any{"env": "staging"},
				},
			},
		})
		require.NoError(t, err)
		require.False(t, res.IsError)
		require.Equal(t, 1, elicitHandler.calls, "exactly one elicitation round expected for missing pr key")

		schemaJSON, err := json.Marshal(elicitHandler.requests[0].Params.RequestedSchema)
		require.NoError(t, err)
		var decodedSchema struct {
			Required   []string                     `json:"required"`
			Properties map[string]map[string]string `json:"properties"`
		}
		require.NoError(t, json.Unmarshal(schemaJSON, &decodedSchema))
		assert.Equal(t, []string{"pr"}, decodedSchema.Required)
		assert.Equal(t, "Pull request number", decodedSchema.Properties["pr"]["description"])

		var parsed map[string]any
		require.NoError(t, json.Unmarshal([]byte(res.Content[0].(mcp.TextContent).Text), &parsed))
		resolvers := parsed["resolvers"].(map[string]any)
		assert.Equal(t, float64(42), resolvers["pr_number"].(map[string]any)["value"])
		assert.Equal(t, "staging", resolvers["target_env"].(map[string]any)["value"])
		assert.Equal(t, "us-east-1", resolvers["region_with_fallback"].(map[string]any)["value"])
	})

	t.Run("applies solution CEL cost limit and skips resolver-dependent dynamic selectors during elicitation", func(t *testing.T) {
		t.Parallel()

		tmpDir := t.TempDir()
		costSolFile := filepath.Join(tmpDir, "cost-limit.yaml")
		costSolContent := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: cost-limit-elicit
  version: 1.0.0
spec:
  options:
    cel:
      costLimit: 1
  resolvers:
    expensive_param:
      type: string
      resolve:
        with:
          - provider: parameter
            inputs:
              key:
                expr: "[1, 2, 3, 4, 5].map(x, 'dynKey')[0]"
`
		require.NoError(t, os.WriteFile(costSolFile, []byte(costSolContent), 0o600))

		depSolFile := filepath.Join(tmpDir, "resolver-dep-selector.yaml")
		depSolContent := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: resolver-dep-selector
  version: 1.0.0
spec:
  resolvers:
    selector:
      type: string
      resolve:
        with:
          - provider: static
            inputs:
              value: actual
    chosen:
      type: string
      resolve:
        with:
          - provider: parameter
            inputs:
              key:
                expr: "has(_.selector) ? _.selector : 'primary'"
`
		require.NoError(t, os.WriteFile(depSolFile, []byte(depSolContent), 0o600))

		srv, err := NewServer(WithServerVersion("test"))
		require.NoError(t, err)

		elicitHandler := &recordingElicitationHandler{
			responses: map[string]any{"dynKey": "val", "primary": "wrong"},
		}
		c, err := mcpclient.NewInProcessClientWithOptions(
			srv.mcpServer,
			mcpclient.WithElicitationHandler(elicitHandler),
		)
		require.NoError(t, err)
		t.Cleanup(func() { _ = c.Close() })

		require.NoError(t, c.Start(t.Context()))
		_, err = c.Initialize(t.Context(), mcp.InitializeRequest{
			Params: mcp.InitializeParams{
				ProtocolVersion: mcp.LATEST_PROTOCOL_VERSION,
				ClientInfo:      mcp.Implementation{Name: "test-client", Version: "1.0.0"},
			},
		})
		require.NoError(t, err)

		// Selector exceeding spec.options.cel.costLimit must not bypass the solution limit during inspection.
		_, err = c.CallTool(t.Context(), mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Name:      "preview_resolvers",
				Arguments: map[string]any{"path": costSolFile},
			},
		})
		require.NoError(t, err)
		assert.Equal(t, 0, elicitHandler.calls, "cost-limited selector must not elicit under global limit")

		// Resolver-dependent selector must not falsely elicit "primary" before _.selector runs.
		resDep, err := c.CallTool(t.Context(), mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Name: "preview_resolvers",
				Arguments: map[string]any{
					"path":   depSolFile,
					"params": map[string]any{"actual": "resolved-val", "selector": "collidingParam"},
				},
			},
		})
		require.NoError(t, err)
		require.False(t, resDep.IsError)
		assert.Equal(t, 0, elicitHandler.calls, "resolver-dependent selector must not trigger bogus elicitation")

		var parsedDep map[string]any
		require.NoError(t, json.Unmarshal([]byte(resDep.Content[0].(mcp.TextContent).Text), &parsedDep))
		resolversDep := parsedDep["resolvers"].(map[string]any)
		assert.Equal(t, "resolved-val", resolversDep["chosen"].(map[string]any)["value"])
	})
}

// TestHandlePreviewResolvers_RelativeToSolution verifies that resolver file
// reads using relativeTo: solution resolve against the solution file's
// directory rather than the MCP server's process CWD (issue #607). The server
// process CWD (the test package directory) intentionally differs from the
// solution's temp directory, so a read that succeeds proves the solution
// directory is anchored on the context.
func TestHandlePreviewResolvers_RelativeToSolution(t *testing.T) {
	const fileContent = "hello from solution dir"

	newSolution := func(t *testing.T) string {
		t.Helper()
		tmpDir := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(tmpDir, "data.txt"), []byte(fileContent), 0o644))
		solFile := filepath.Join(tmpDir, "reads-relative.yaml")
		solContent := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: reads-relative
  version: 1.0.0
spec:
  resolvers:
    fileData:
      resolve:
        with:
          - provider: file
            inputs:
              operation: read
              path: data.txt
              relativeTo: solution
`
		require.NoError(t, os.WriteFile(solFile, []byte(solContent), 0o644))
		return solFile
	}

	assertResolved := func(t *testing.T, result *mcp.CallToolResult) {
		t.Helper()
		require.False(t, result.IsError, "read with relativeTo: solution should succeed regardless of server CWD")

		require.NotEmpty(t, result.Content, "tool result should include content")
		textContent, ok := result.Content[0].(mcp.TextContent)
		require.True(t, ok, "first content item should be text, got %T", result.Content[0])
		text := textContent.Text
		var parsed map[string]any
		require.NoError(t, json.Unmarshal([]byte(text), &parsed))

		resolvers := parsed["resolvers"].(map[string]any)
		fileData := resolvers["fileData"].(map[string]any)
		assert.Equal(t, "resolved", fileData["status"])
		value := fileData["value"].(map[string]any)
		assert.Equal(t, fileContent, value["content"])
	}

	t.Run("without cwd anchors to solution dir", func(t *testing.T) {
		solFile := newSolution(t)

		srv, err := NewServer(WithServerVersion("test"))
		require.NoError(t, err)

		request := mcp.CallToolRequest{}
		request.Params.Name = "preview_resolvers"
		request.Params.Arguments = map[string]any{
			"path": solFile,
		}

		result, err := srv.handlePreviewResolvers(context.Background(), request)
		require.NoError(t, err)
		assertResolved(t, result)
	})

	t.Run("cwd override does not affect relativeTo solution", func(t *testing.T) {
		solFile := newSolution(t)
		// An unrelated working directory that does NOT contain data.txt.
		otherDir := t.TempDir()

		srv, err := NewServer(WithServerVersion("test"))
		require.NoError(t, err)

		request := mcp.CallToolRequest{}
		request.Params.Name = "preview_resolvers"
		request.Params.Arguments = map[string]any{
			"path": solFile,
			"cwd":  otherDir,
		}

		result, err := srv.handlePreviewResolvers(context.Background(), request)
		require.NoError(t, err)
		assertResolved(t, result)
	})
}

// TestHandleSolutionExecutors_RelativeToSolution verifies that the remaining
// solution-executing tools (render_solution, run_solution, dry_run_solution,
// preview_action) anchor resolver file reads using relativeTo: solution to the
// solution file's directory rather than the MCP server's process CWD
// (issue #607). Each solution reads data.txt via relativeTo: solution and
// surfaces the content through a message action, so the resolved value appears
// in every tool's output. The server process CWD (the test package directory)
// intentionally differs from the solution's temp directory, so the content
// only appears when the solution directory is anchored on the context.
func TestHandleSolutionExecutors_RelativeToSolution(t *testing.T) {
	const fileContent = "hello from solution dir"

	newSolution := func(t *testing.T) string {
		t.Helper()
		tmpDir := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(tmpDir, "data.txt"), []byte(fileContent), 0o644))
		solFile := filepath.Join(tmpDir, "reads-relative.yaml")
		solContent := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: reads-relative
  version: 1.0.0
spec:
  resolvers:
    fileData:
      resolve:
        with:
          - provider: file
            inputs:
              operation: read
              path: data.txt
              relativeTo: solution
  workflow:
    actions:
      showData:
        provider: message
        inputs:
          message:
            expr: _.fileData.content
`
		require.NoError(t, os.WriteFile(solFile, []byte(solContent), 0o644))
		return solFile
	}

	type handlerFn func(*Server, context.Context, mcp.CallToolRequest) (*mcp.CallToolResult, error)

	tools := []struct {
		tool    string
		handler handlerFn
	}{
		{"render_solution", (*Server).handleRenderSolution},
		{"run_solution", (*Server).handleRunSolution},
		{"dry_run_solution", (*Server).handleDryRunSolution},
		{"preview_action", (*Server).handlePreviewAction},
	}

	scenarios := []struct {
		name    string
		withCwd bool
	}{
		{"without cwd anchors to solution dir", false},
		{"cwd override does not affect relativeTo solution", true},
	}

	for _, tc := range tools {
		for _, sc := range scenarios {
			t.Run(tc.tool+"/"+sc.name, func(t *testing.T) {
				solFile := newSolution(t)

				srv, err := NewServer(WithServerVersion("test"))
				require.NoError(t, err)

				args := map[string]any{"path": solFile}
				if sc.withCwd {
					// An unrelated working directory that does NOT contain data.txt.
					args["cwd"] = t.TempDir()
				}

				request := mcp.CallToolRequest{}
				request.Params.Name = tc.tool
				request.Params.Arguments = args

				result, err := tc.handler(srv, context.Background(), request)
				require.NoError(t, err)
				require.False(t, result.IsError, "read with relativeTo: solution should succeed regardless of server CWD")

				require.NotEmpty(t, result.Content, "tool result should include content")
				textContent, ok := result.Content[0].(mcp.TextContent)
				require.True(t, ok, "first content item should be text, got %T", result.Content[0])
				text := textContent.Text
				assert.Contains(t, text, fileContent, "resolved file content should appear in the %s output", tc.tool)
			})
		}
	}
}

func TestHandleGetRunCommand(t *testing.T) {
	t.Run("missing path returns error", func(t *testing.T) {
		srv, err := NewServer(WithServerVersion("test"))
		require.NoError(t, err)

		request := mcp.CallToolRequest{}
		request.Params.Name = "get_run_command"
		request.Params.Arguments = map[string]any{}

		result, err := srv.handleGetRunCommand(context.Background(), request)
		require.NoError(t, err)
		assert.True(t, result.IsError)
	})

	t.Run("solution with workflow returns run solution", func(t *testing.T) {
		tmpDir := t.TempDir()
		solFile := filepath.Join(tmpDir, "with-workflow.yaml")
		solContent := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: with-workflow
  version: 1.0.0
spec:
  resolvers:
    greeting:
      type: string
      resolve:
        with:
          - provider: cel
            inputs:
              expression: "'hello'"
  workflow:
    actions:
      greet:
        provider: message
        inputs:
          message: "hello"
`
		require.NoError(t, os.WriteFile(solFile, []byte(solContent), 0o644))

		srv, err := NewServer(WithServerVersion("test"))
		require.NoError(t, err)

		request := mcp.CallToolRequest{}
		request.Params.Name = "get_run_command"
		request.Params.Arguments = map[string]any{
			"path": solFile,
		}

		result, err := srv.handleGetRunCommand(context.Background(), request)
		require.NoError(t, err)
		assert.False(t, result.IsError)

		text := result.Content[0].(mcp.TextContent).Text
		var parsed map[string]any
		require.NoError(t, json.Unmarshal([]byte(text), &parsed))
		assert.Equal(t, "scafctl run solution", parsed["subcommand"])
		assert.Equal(t, true, parsed["hasWorkflow"])
		assert.Equal(t, true, parsed["hasResolvers"])
		assert.Contains(t, parsed["command"], "run solution")
	})

	t.Run("solution without workflow returns run resolver", func(t *testing.T) {
		tmpDir := t.TempDir()
		solFile := filepath.Join(tmpDir, "resolvers-only.yaml")
		solContent := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: resolvers-only
  version: 1.0.0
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
		require.NoError(t, os.WriteFile(solFile, []byte(solContent), 0o644))

		srv, err := NewServer(WithServerVersion("test"))
		require.NoError(t, err)

		request := mcp.CallToolRequest{}
		request.Params.Name = "get_run_command"
		request.Params.Arguments = map[string]any{
			"path": solFile,
		}

		result, err := srv.handleGetRunCommand(context.Background(), request)
		require.NoError(t, err)
		assert.False(t, result.IsError)

		text := result.Content[0].(mcp.TextContent).Text
		var parsed map[string]any
		require.NoError(t, json.Unmarshal([]byte(text), &parsed))
		assert.Equal(t, "scafctl run resolver", parsed["subcommand"])
		assert.Equal(t, false, parsed["hasWorkflow"])
		assert.Contains(t, parsed["command"], "run resolver")
	})

	t.Run("solution with parameter resolvers includes flags", func(t *testing.T) {
		tmpDir := t.TempDir()
		solFile := filepath.Join(tmpDir, "with-params.yaml")
		solContent := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: with-params
  version: 1.0.0
spec:
  resolvers:
    env:
      type: string
      description: "Target environment"
      resolve:
        with:
          - provider: parameter
            inputs:
              prompt: "Enter environment"
    region:
      type: string
      description: "AWS region"
      example: "us-east-1"
      resolve:
        with:
          - provider: parameter
            inputs:
              prompt: "Enter region"
`
		require.NoError(t, os.WriteFile(solFile, []byte(solContent), 0o644))

		srv, err := NewServer(WithServerVersion("test"))
		require.NoError(t, err)

		request := mcp.CallToolRequest{}
		request.Params.Name = "get_run_command"
		request.Params.Arguments = map[string]any{
			"path": solFile,
		}

		result, err := srv.handleGetRunCommand(context.Background(), request)
		require.NoError(t, err)
		assert.False(t, result.IsError)

		text := result.Content[0].(mcp.TextContent).Text
		var parsed map[string]any
		require.NoError(t, json.Unmarshal([]byte(text), &parsed))

		// Check parameters are detected
		params := parsed["parameters"].([]any)
		assert.Len(t, params, 2)

		// Check command includes positional key=value (resolver-only uses positional syntax)
		cmd := parsed["command"].(string)
		assert.Contains(t, cmd, "env=")
		assert.Contains(t, cmd, "region=us-east-1")
		assert.NotContains(t, cmd, "-r env=")
		assert.NotContains(t, cmd, "-r region=")
	})

	t.Run("empty solution returns error", func(t *testing.T) {
		tmpDir := t.TempDir()
		solFile := filepath.Join(tmpDir, "empty.yaml")
		solContent := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: empty
  version: 1.0.0
spec: {}
`
		require.NoError(t, os.WriteFile(solFile, []byte(solContent), 0o644))

		srv, err := NewServer(WithServerVersion("test"))
		require.NoError(t, err)

		request := mcp.CallToolRequest{}
		request.Params.Name = "get_run_command"
		request.Params.Arguments = map[string]any{
			"path": solFile,
		}

		result, err := srv.handleGetRunCommand(context.Background(), request)
		require.NoError(t, err)
		// Should return a result with error info (not IsError, but contains 'error' key)
		assert.False(t, result.IsError)
		text := result.Content[0].(mcp.TextContent).Text
		assert.Contains(t, text, "error")
	})

	t.Run("bare filename gets ./ prefix in command", func(t *testing.T) {
		tmpDir := t.TempDir()
		solFile := filepath.Join(tmpDir, "my-solution.yaml")
		solContent := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: my-solution
  version: 1.0.0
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
		require.NoError(t, os.WriteFile(solFile, []byte(solContent), 0o644))

		// Change to tmpDir so bare filename resolves
		origDir, _ := os.Getwd()
		require.NoError(t, os.Chdir(tmpDir))
		t.Cleanup(func() { os.Chdir(origDir) })

		srv, err := NewServer(WithServerVersion("test"))
		require.NoError(t, err)

		request := mcp.CallToolRequest{}
		request.Params.Name = "get_run_command"
		request.Params.Arguments = map[string]any{
			"path": "my-solution.yaml", // bare filename, no ./
		}

		result, err := srv.handleGetRunCommand(context.Background(), request)
		require.NoError(t, err)
		assert.False(t, result.IsError)

		text := result.Content[0].(mcp.TextContent).Text
		var parsed map[string]any
		require.NoError(t, json.Unmarshal([]byte(text), &parsed))
		cmd := parsed["command"].(string)
		assert.Contains(t, cmd, "-f ./my-solution.yaml", "bare filenames should get ./ prefix")
	})

	t.Run("on_conflict flag appended to command", func(t *testing.T) {
		tmpDir := t.TempDir()
		solFile := filepath.Join(tmpDir, "conflict-test.yaml")
		solContent := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: conflict-test
  version: 1.0.0
spec:
  resolvers:
    greeting:
      type: string
      resolve:
        with:
          - provider: cel
            inputs:
              expression: "'hello'"
  workflow:
    actions:
      write-file:
        provider: file
        inputs:
          operation: write
          path: out.txt
          content:
            rslvr: greeting
`
		require.NoError(t, os.WriteFile(solFile, []byte(solContent), 0o644))

		srv, err := NewServer(WithServerVersion("test"))
		require.NoError(t, err)

		request := mcp.CallToolRequest{}
		request.Params.Name = "get_run_command"
		request.Params.Arguments = map[string]any{
			"path":        solFile,
			"on_conflict": "overwrite",
		}

		result, err := srv.handleGetRunCommand(context.Background(), request)
		require.NoError(t, err)
		assert.False(t, result.IsError)

		text := result.Content[0].(mcp.TextContent).Text
		var parsed map[string]any
		require.NoError(t, json.Unmarshal([]byte(text), &parsed))
		cmd := parsed["command"].(string)
		assert.Contains(t, cmd, "--on-conflict overwrite")
	})

	t.Run("backup flag appended to command", func(t *testing.T) {
		tmpDir := t.TempDir()
		solFile := filepath.Join(tmpDir, "backup-test.yaml")
		solContent := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: backup-test
  version: 1.0.0
spec:
  resolvers:
    greeting:
      type: string
      resolve:
        with:
          - provider: cel
            inputs:
              expression: "'hello'"
  workflow:
    actions:
      write-file:
        provider: file
        inputs:
          operation: write
          path: out.txt
          content:
            rslvr: greeting
`
		require.NoError(t, os.WriteFile(solFile, []byte(solContent), 0o644))

		srv, err := NewServer(WithServerVersion("test"))
		require.NoError(t, err)

		request := mcp.CallToolRequest{}
		request.Params.Name = "get_run_command"
		request.Params.Arguments = map[string]any{
			"path":        solFile,
			"on_conflict": "skip",
			"backup":      true,
		}

		result, err := srv.handleGetRunCommand(context.Background(), request)
		require.NoError(t, err)
		assert.False(t, result.IsError)

		text := result.Content[0].(mcp.TextContent).Text
		var parsed map[string]any
		require.NoError(t, json.Unmarshal([]byte(text), &parsed))
		cmd := parsed["command"].(string)
		assert.Contains(t, cmd, "--on-conflict skip")
		assert.Contains(t, cmd, "--backup")
	})

	t.Run("on_conflict rejected for resolver-only solution", func(t *testing.T) {
		tmpDir := t.TempDir()
		solFile := filepath.Join(tmpDir, "resolvers-only.yaml")
		solContent := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: resolvers-only
  version: 1.0.0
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
		require.NoError(t, os.WriteFile(solFile, []byte(solContent), 0o644))

		srv, err := NewServer(WithServerVersion("test"))
		require.NoError(t, err)

		request := mcp.CallToolRequest{}
		request.Params.Name = "get_run_command"
		request.Params.Arguments = map[string]any{
			"path":        solFile,
			"on_conflict": "overwrite",
		}

		result, err := srv.handleGetRunCommand(context.Background(), request)
		require.NoError(t, err)
		assert.True(t, result.IsError, "should return error for on_conflict with resolver-only solution")
	})

	t.Run("backup rejected for resolver-only solution", func(t *testing.T) {
		tmpDir := t.TempDir()
		solFile := filepath.Join(tmpDir, "resolvers-only.yaml")
		solContent := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: resolvers-only
  version: 1.0.0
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
		require.NoError(t, os.WriteFile(solFile, []byte(solContent), 0o644))

		srv, err := NewServer(WithServerVersion("test"))
		require.NoError(t, err)

		request := mcp.CallToolRequest{}
		request.Params.Name = "get_run_command"
		request.Params.Arguments = map[string]any{
			"path":   solFile,
			"backup": true,
		}

		result, err := srv.handleGetRunCommand(context.Background(), request)
		require.NoError(t, err)
		assert.True(t, result.IsError, "should return error for backup with resolver-only solution")
	})

	t.Run("show_execution flag appended to command", func(t *testing.T) {
		tmpDir := t.TempDir()
		solFile := filepath.Join(tmpDir, "show-execution-test.yaml")
		solContent := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: show-execution-test
  version: 1.0.0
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
		require.NoError(t, os.WriteFile(solFile, []byte(solContent), 0o644))

		srv, err := NewServer(WithServerVersion("test"))
		require.NoError(t, err)

		request := mcp.CallToolRequest{}
		request.Params.Name = "get_run_command"
		request.Params.Arguments = map[string]any{
			"path":           solFile,
			"show_execution": true,
		}

		result, err := srv.handleGetRunCommand(context.Background(), request)
		require.NoError(t, err)
		assert.False(t, result.IsError)

		text := result.Content[0].(mcp.TextContent).Text
		var parsed map[string]any
		require.NoError(t, json.Unmarshal([]byte(text), &parsed))
		cmd, ok := parsed["command"].(string)
		require.True(t, ok, "command should be a string")
		assert.Contains(t, cmd, "--show-execution", "show_execution=true should add --show-execution flag")
	})

	t.Run("show_execution false omits flag", func(t *testing.T) {
		tmpDir := t.TempDir()
		solFile := filepath.Join(tmpDir, "no-show-execution.yaml")
		solContent := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: no-show-execution
  version: 1.0.0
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
		require.NoError(t, os.WriteFile(solFile, []byte(solContent), 0o644))

		srv, err := NewServer(WithServerVersion("test"))
		require.NoError(t, err)

		request := mcp.CallToolRequest{}
		request.Params.Name = "get_run_command"
		request.Params.Arguments = map[string]any{
			"path":           solFile,
			"show_execution": false,
		}

		result, err := srv.handleGetRunCommand(context.Background(), request)
		require.NoError(t, err)
		assert.False(t, result.IsError)

		text := result.Content[0].(mcp.TextContent).Text
		var parsed map[string]any
		require.NoError(t, json.Unmarshal([]byte(text), &parsed))
		cmd, ok := parsed["command"].(string)
		require.True(t, ok, "command should be a string")
		assert.NotContains(t, cmd, "--show-execution", "show_execution=false should not add --show-execution flag")
	})

	t.Run("returns catalogCommand, explicitActions, fallback defaults, and embedder binary name", func(t *testing.T) {
		tmpDir := t.TempDir()
		solFile := filepath.Join(tmpDir, "solution.yaml")
		solContent := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: demo-catalog-app
  version: 1.0.0
spec:
  resolvers:
    appName:
      type: string
      example: billing
      resolve:
        with:
          - provider: parameter
            inputs:
              key: appName
    region:
      type: string
      resolve:
        with:
          - provider: parameter
            inputs:
              key: region
          - provider: static
            inputs:
              value: us-west-2
  workflow:
    actions:
      deploy:
        description: Default deploy action
        provider: message
        inputs:
          message: "deploying"
      teardown:
        description: Opt-in teardown action
        explicit: true
        alias: td
        provider: message
        inputs:
          message: "tearing down"
`
		require.NoError(t, os.WriteFile(solFile, []byte(solContent), 0o600))

		srv, err := NewServer(WithServerName("mycli"), WithServerVersion("test"))
		require.NoError(t, err)

		request := mcp.CallToolRequest{}
		request.Params.Name = "get_run_command"
		request.Params.Arguments = map[string]any{
			"path":        solFile,
			"on_conflict": "overwrite",
		}

		result, err := srv.handleGetRunCommand(context.Background(), request)
		require.NoError(t, err)
		require.False(t, result.IsError)

		text := result.Content[0].(mcp.TextContent).Text
		var parsed map[string]any
		require.NoError(t, json.Unmarshal([]byte(text), &parsed))

		cmd := parsed["command"].(string)
		assert.Contains(t, cmd, "mycli run solution")
		assert.Contains(t, cmd, "-r appName=billing")
		assert.NotContains(t, cmd, "-r region=")
		assert.Contains(t, cmd, "--on-conflict overwrite")

		assert.Equal(t, "mycli run solution demo-catalog-app -r appName=billing --on-conflict overwrite", parsed["catalogCommand"])

		explicitActions, ok := parsed["explicitActions"].([]any)
		require.True(t, ok)
		require.Len(t, explicitActions, 1)
		ea := explicitActions[0].(map[string]any)
		assert.Equal(t, "teardown", ea["name"])
		assert.Equal(t, "td", ea["alias"])
		assert.Contains(t, ea["command"].(string), "mycli run solution")
		assert.Contains(t, ea["command"].(string), "--action teardown")
		assert.Contains(t, ea["command"].(string), "--on-conflict overwrite")
	})
}

func TestHandleRunSolutionTests(t *testing.T) {
	t.Run("missing path returns error", func(t *testing.T) {
		srv, err := NewServer(WithServerVersion("test"))
		require.NoError(t, err)

		request := mcp.CallToolRequest{}
		request.Params.Name = "run_solution_tests"
		request.Params.Arguments = map[string]any{}

		result, err := srv.handleRunSolutionTests(context.Background(), request)
		require.NoError(t, err)
		assert.True(t, result.IsError)
	})

	t.Run("nonexistent path returns error", func(t *testing.T) {
		srv, err := NewServer(WithServerVersion("test"))
		require.NoError(t, err)
		missingPath := filepath.Join(t.TempDir(), "does-not-exist")

		request := mcp.CallToolRequest{}
		request.Params.Name = "run_solution_tests"
		request.Params.Arguments = map[string]any{
			"path": missingPath,
		}

		result, err := srv.handleRunSolutionTests(context.Background(), request)
		require.NoError(t, err)
		assert.True(t, result.IsError)
	})

	t.Run("directory with no tests returns empty results", func(t *testing.T) {
		tmpDir := t.TempDir()
		solFile := filepath.Join(tmpDir, "no-tests.yaml")
		solContent := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: no-tests
  version: 1.0.0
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
		require.NoError(t, os.WriteFile(solFile, []byte(solContent), 0o644))

		srv, err := NewServer(WithServerVersion("test"))
		require.NoError(t, err)

		request := mcp.CallToolRequest{}
		request.Params.Name = "run_solution_tests"
		request.Params.Arguments = map[string]any{
			"path":          solFile,
			"skip_builtins": true,
		}

		result, err := srv.handleRunSolutionTests(context.Background(), request)
		require.NoError(t, err)
		assert.False(t, result.IsError)

		text := result.Content[0].(mcp.TextContent).Text
		var parsed map[string]any
		require.NoError(t, json.Unmarshal([]byte(text), &parsed))
		summary := parsed["summary"].(map[string]any)
		assert.Equal(t, float64(0), summary["total"])
	})
}

func TestBuildTestResultItems(t *testing.T) {
	relaxed := soltesting.TestResult{
		Solution:    "sol",
		Test:        "golden",
		Status:      soltesting.StatusPass,
		Relaxed:     true,
		MaskMatches: map[string]int{"greeting": 1, "uuid": 2},
	}
	plain := soltesting.TestResult{
		Solution: "sol",
		Test:     "plain",
		Status:   soltesting.StatusPass,
		Assertions: []soltesting.AssertionResult{
			{Type: "contains", Input: "x", Passed: true},
		},
	}
	failed := soltesting.TestResult{
		Solution: "sol",
		Test:     "broken",
		Status:   soltesting.StatusFail,
		Message:  "assertion failed",
		Assertions: []soltesting.AssertionResult{
			{Type: "contains", Input: "y", Passed: false, Message: "missing"},
		},
	}

	t.Run("surfaces relaxed and mask matches", func(t *testing.T) {
		items := buildTestResultItems([]soltesting.TestResult{relaxed}, false)
		require.Len(t, items, 1)
		assert.True(t, items[0].Relaxed)
		assert.Equal(t, map[string]int{"greeting": 1, "uuid": 2}, items[0].MaskMatches)
	})

	t.Run("omits relaxed fields for non-relaxed results", func(t *testing.T) {
		items := buildTestResultItems([]soltesting.TestResult{plain}, false)
		require.Len(t, items, 1)
		assert.False(t, items[0].Relaxed)
		assert.Nil(t, items[0].MaskMatches)
	})

	t.Run("includes assertions only for failures when not verbose", func(t *testing.T) {
		items := buildTestResultItems([]soltesting.TestResult{plain, failed}, false)
		require.Len(t, items, 2)
		assert.Empty(t, items[0].Assertions, "passing test should omit assertions when not verbose")
		assert.Len(t, items[1].Assertions, 1, "failed test should include assertions")
	})

	t.Run("includes assertions for all tests when verbose", func(t *testing.T) {
		items := buildTestResultItems([]soltesting.TestResult{plain, failed}, true)
		require.Len(t, items, 2)
		assert.Len(t, items[0].Assertions, 1)
		assert.Len(t, items[1].Assertions, 1)
	})

	t.Run("serializes relaxed fields to JSON and omits when empty", func(t *testing.T) {
		items := buildTestResultItems([]soltesting.TestResult{relaxed, plain}, false)
		data, err := json.Marshal(items)
		require.NoError(t, err)
		var decoded []map[string]any
		require.NoError(t, json.Unmarshal(data, &decoded))
		require.Len(t, decoded, 2)
		assert.Equal(t, true, decoded[0]["relaxed"])
		assert.Contains(t, decoded[0], "maskMatches")
		assert.NotContains(t, decoded[1], "relaxed")
		assert.NotContains(t, decoded[1], "maskMatches")
	})
}

func TestHandleGetSolutionUsage(t *testing.T) {
	t.Parallel()

	const usageSol = `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: usage-mcp
  version: 1.0.0
  description: Fallback description
  usage:
    synopsis: Consume via the action parameter
spec:
  resolvers:
    action:
      type: string
      resolve:
        with:
          - provider: parameter
            inputs:
              key: action
              default: show
  workflow:
    actions:
      show:
        description: Show summary
        when: '_.action == "show"'
        provider: message
        inputs:
          message: showing
      refresh:
        description: Refresh data
        when: '_.action == "refresh"'
        provider: message
        inputs:
          message: refreshing
`

	t.Run("returns structured usage view", func(t *testing.T) {
		t.Parallel()
		tmpDir := t.TempDir()
		solFile := filepath.Join(tmpDir, "usage.yaml")
		require.NoError(t, os.WriteFile(solFile, []byte(usageSol), 0o644))

		srv, err := NewServer(WithServerVersion("test"))
		require.NoError(t, err)

		request := mcp.CallToolRequest{}
		request.Params.Name = "get_solution_usage"
		request.Params.Arguments = map[string]any{"path": solFile}

		result, err := srv.handleGetSolutionUsage(context.Background(), request)
		require.NoError(t, err)
		require.False(t, result.IsError)

		text := result.Content[0].(mcp.TextContent).Text
		var usage map[string]any
		require.NoError(t, json.Unmarshal([]byte(text), &usage))

		assert.Equal(t, "usage-mcp", usage["name"])
		assert.Equal(t, "Consume via the action parameter", usage["synopsis"])
		params := usage["parameters"].([]any)
		require.Len(t, params, 1)
		p0 := params[0].(map[string]any)
		assert.Equal(t, "show", p0["default"])
		allowed := p0["allowedValues"].([]any)
		assert.ElementsMatch(t, []any{"refresh", "show"}, allowed)
		assert.Len(t, usage["actions"].([]any), 2)
	})

	t.Run("missing path returns error", func(t *testing.T) {
		srv, err := NewServer(WithServerVersion("test"))
		require.NoError(t, err)

		request := mcp.CallToolRequest{}
		request.Params.Name = "get_solution_usage"
		request.Params.Arguments = map[string]any{}

		result, err := srv.handleGetSolutionUsage(context.Background(), request)
		require.NoError(t, err)
		assert.True(t, result.IsError)
	})

	t.Run("nonexistent solution returns load error", func(t *testing.T) {
		t.Parallel()
		srv, err := NewServer(WithServerVersion("test"))
		require.NoError(t, err)

		request := mcp.CallToolRequest{}
		request.Params.Name = "get_solution_usage"
		request.Params.Arguments = map[string]any{"path": "/nonexistent/solution.yaml"}

		result, err := srv.handleGetSolutionUsage(context.Background(), request)
		require.NoError(t, err)
		assert.True(t, result.IsError)
	})

	t.Run("supports action drilldown and all flag for internal steps", func(t *testing.T) {
		t.Parallel()
		const scopedUsageSol = `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: usage-scoped
  version: 1.0.0
  description: Scoped usage test
spec:
  resolvers:
    env:
      type: string
      resolve:
        with:
          - provider: parameter
            inputs:
              key: env
              default: dev
    imageTag:
      type: string
      resolve:
        with:
          - provider: parameter
            inputs:
              key: imageTag
    registry:
      type: string
      resolve:
        with:
          - provider: parameter
            inputs:
              key: registry
              default: ghcr.io/example
    debugToken:
      type: string
      internal: true
      resolve:
        with:
          - provider: parameter
            inputs:
              key: debugToken
              default: off
  workflow:
    actions:
      deploy:
        description: Deploy service
        provider: message
        inputs:
          message:
            expr: "_.env"
      bake:
        description: Bake image
        explicit: true
        dependsOn: [prepareBake]
        provider: message
        inputs:
          message: "baking"
      prepareBake:
        description: Internal bake helper
        explicit: true
        internal: true
        provider: message
        inputs:
          message:
            expr: "_.registry + '/' + _.imageTag + ':' + _.debugToken"
`
		tmpDir := t.TempDir()
		solFile := filepath.Join(tmpDir, "scoped.yaml")
		require.NoError(t, os.WriteFile(solFile, []byte(scopedUsageSol), 0o600))

		srv, err := NewServer(WithServerVersion("test"))
		require.NoError(t, err)

		// Default: internal action and optional explicit-only param excluded; required param retained for bare runs.
		defReq := mcp.CallToolRequest{}
		defReq.Params.Name = "get_solution_usage"
		defReq.Params.Arguments = map[string]any{"path": solFile}
		defRes, err := srv.handleGetSolutionUsage(context.Background(), defReq)
		require.NoError(t, err)
		require.False(t, defRes.IsError)
		var defUsage inspect.UsageInfo
		require.NoError(t, json.Unmarshal([]byte(defRes.Content[0].(mcp.TextContent).Text), &defUsage))
		require.Len(t, defUsage.Params, 2)
		assert.Equal(t, "env", defUsage.Params[0].Name)
		assert.Equal(t, "imageTag", defUsage.Params[1].Name)
		require.Len(t, defUsage.Actions, 2)

		// Action drilldown on explicit action: scopes to bake -> prepareBake -> imageTag, registry.
		actReq := mcp.CallToolRequest{}
		actReq.Params.Name = "get_solution_usage"
		actReq.Params.Arguments = map[string]any{"path": solFile, "action": "bake"}
		actRes, err := srv.handleGetSolutionUsage(context.Background(), actReq)
		require.NoError(t, err)
		require.False(t, actRes.IsError)
		var actUsage inspect.UsageInfo
		require.NoError(t, json.Unmarshal([]byte(actRes.Content[0].(mcp.TextContent).Text), &actUsage))
		require.Len(t, actUsage.Params, 2)
		assert.Equal(t, "imageTag", actUsage.Params[0].Name)
		assert.Equal(t, "registry", actUsage.Params[1].Name)
		require.Len(t, actUsage.Actions, 1)
		assert.Equal(t, "bake", actUsage.Actions[0].Name)

		// Action drilldown on non-explicit action: selects --action deploy and scopes to env only.
		deployReq := mcp.CallToolRequest{}
		deployReq.Params.Name = "get_solution_usage"
		deployReq.Params.Arguments = map[string]any{"path": solFile, "action": "deploy"}
		deployRes, err := srv.handleGetSolutionUsage(context.Background(), deployReq)
		require.NoError(t, err)
		require.False(t, deployRes.IsError)
		var deployUsage inspect.UsageInfo
		require.NoError(t, json.Unmarshal([]byte(deployRes.Content[0].(mcp.TextContent).Text), &deployUsage))
		require.Len(t, deployUsage.Params, 1)
		assert.Equal(t, "env", deployUsage.Params[0].Name)
		assert.Contains(t, deployUsage.Run, "--action deploy")

		// All: includes prepareBake and debugToken.
		allReq := mcp.CallToolRequest{}
		allReq.Params.Name = "get_solution_usage"
		allReq.Params.Arguments = map[string]any{"path": solFile, "all": true}
		allRes, err := srv.handleGetSolutionUsage(context.Background(), allReq)
		require.NoError(t, err)
		require.False(t, allRes.IsError)
		var allUsage inspect.UsageInfo
		require.NoError(t, json.Unmarshal([]byte(allRes.Content[0].(mcp.TextContent).Text), &allUsage))
		assert.Len(t, allUsage.Params, 4)
		assert.Len(t, allUsage.Actions, 3)

		// Unknown action returns structured error on "action" field.
		badReq := mcp.CallToolRequest{}
		badReq.Params.Name = "get_solution_usage"
		badReq.Params.Arguments = map[string]any{"path": solFile, "action": "missing"}
		badRes, err := srv.handleGetSolutionUsage(context.Background(), badReq)
		require.NoError(t, err)
		assert.True(t, badRes.IsError)
		assert.Contains(t, badRes.Content[0].(mcp.TextContent).Text, `"field":"action"`)

		// Canceled request context propagates cleanly.
		canceledCtx, cancel := context.WithCancel(context.Background())
		cancel()
		cancelRes, err := srv.handleGetSolutionUsage(canceledCtx, defReq)
		require.NoError(t, err)
		assert.True(t, cancelRes.IsError)
	})
}

func TestHandleLintSolution_BundledCatalogLintsBundleFiles(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	xdg.Reload()
	t.Cleanup(xdg.Reload)

	bundleSrc := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(bundleSrc, "fixtures"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(bundleSrc, "fixtures", "data.json"), []byte(`{}`), 0o600))
	snap, err := bundler.ReadFileSnapshot(bundleSrc, []bundler.FileEntry{{RelPath: "fixtures/data.json"}})
	require.NoError(t, err)
	bundleTar, _, err := bundler.CreateBundleTar(snap, nil)
	require.NoError(t, err)

	const ref = "lint-bundle@1.0.0"
	const solYAML = `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: lint-bundle
  version: 1.0.0
spec:
  resolvers:
    greeting:
      resolve:
        with:
          - provider: static
            inputs:
              value: hello
  testing:
    cases:
      bundled-fixture:
        description: uses a bundled fixture
        command: [render, solution]
        files: [fixtures/data.json]
      missing-fixture:
        description: uses a fixture absent from the bundle
        command: [render, solution]
        files: [fixtures/missing.json]
`
	localCat, err := catalog.NewLocalCatalog(logr.Discard())
	require.NoError(t, err)
	_, err = localCat.Store(context.Background(), catalog.Reference{
		Kind:    catalog.ArtifactKindSolution,
		Name:    "lint-bundle",
		Version: semver.MustParse("1.0.0"),
	}, []byte(solYAML), bundleTar, nil, true)
	require.NoError(t, err)

	srv, err := NewServer(WithServerVersion("test"))
	require.NoError(t, err)

	request := mcp.CallToolRequest{}
	request.Params.Name = "lint_solution"
	request.Params.Arguments = map[string]any{"file": ref, "cwd": t.TempDir()}

	result, err := srv.handleLintSolution(context.Background(), request)
	require.NoError(t, err)
	require.False(t, result.IsError, "unexpected tool error: %+v", result.Content)

	var parsed pkglint.Result
	require.NoError(t, json.Unmarshal([]byte(result.Content[0].(mcp.TextContent).Text), &parsed))
	assert.Equal(t, ref, parsed.File, "result should name the linted reference, not the temp copy")

	var unreachable []string
	for _, f := range parsed.Findings {
		if f.RuleName == "unreachable-test-path" {
			unreachable = append(unreachable, f.Location)
		}
	}
	assert.Equal(t, []string{"testing.cases.missing-fixture.files[0]"}, unreachable,
		"bundled fixtures must resolve against the extracted bundle")
}

func TestHandlePreviewResolvers_BundledCatalogExposesInvokingCwd(t *testing.T) {
	xdgData := t.TempDir()
	t.Setenv("XDG_DATA_HOME", xdgData)
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	xdg.Reload()
	t.Cleanup(xdg.Reload)

	callerDir := t.TempDir()
	realCallerDir, evalErr := filepath.EvalSymlinks(callerDir)
	if evalErr != nil {
		realCallerDir = callerDir
	}
	require.NoError(t, os.WriteFile(filepath.Join(realCallerDir, "caller.txt"), []byte("from-caller-dir"), 0o600))

	bundleSrc := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(bundleSrc, "templates"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(bundleSrc, "templates", "foo.tmpl"), []byte("from-bundle-template"), 0o600))

	snap, err := bundler.ReadFileSnapshot(bundleSrc, []bundler.FileEntry{{RelPath: "templates/foo.tmpl"}})
	require.NoError(t, err)
	bundleTar, _, err := bundler.CreateBundleTar(snap, nil)
	require.NoError(t, err)

	const solYAML = `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: preview-cwd-bundle
  version: 1.0.0
spec:
  resolvers:
    callerCwd:
      type: string
      resolve:
        with:
          - provider: static
            inputs:
              value:
                expr: "__cwd"
    callerFile:
      type: any
      resolve:
        with:
          - provider: file
            inputs:
              operation: read
              path:
                expr: '__cwd + "/caller.txt"'
    bundledTemplate:
      type: any
      resolve:
        with:
          - provider: file
            inputs:
              operation: read
              path: ./templates/foo.tmpl
`

	localCat, err := catalog.NewLocalCatalog(logr.Discard())
	require.NoError(t, err)
	_, err = localCat.Store(context.Background(), catalog.Reference{
		Kind:    catalog.ArtifactKindSolution,
		Name:    "preview-cwd-bundle",
		Version: semver.MustParse("1.0.0"),
	}, []byte(solYAML), bundleTar, nil, true)
	require.NoError(t, err)

	origWd, err := os.Getwd()
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.Chdir(origWd) })

	srv, err := NewServer(WithServerVersion("test"))
	require.NoError(t, err)

	request := mcp.CallToolRequest{}
	request.Params.Name = "preview_resolvers"
	request.Params.Arguments = map[string]any{
		"path": "preview-cwd-bundle@1.0.0",
		"cwd":  realCallerDir,
	}

	result, err := srv.handlePreviewResolvers(context.Background(), request)
	require.NoError(t, err)
	require.False(t, result.IsError, "unexpected tool error: %+v", result.Content)

	text := result.Content[0].(mcp.TextContent).Text
	var parsed map[string]any
	require.NoError(t, json.Unmarshal([]byte(text), &parsed))

	resolversMap := parsed["resolvers"].(map[string]any)
	assert.Equal(t, realCallerDir, resolversMap["callerCwd"].(map[string]any)["value"])
	assert.Equal(t, "from-caller-dir", resolversMap["callerFile"].(map[string]any)["value"].(map[string]any)["content"])
	assert.Equal(t, "from-bundle-template", resolversMap["bundledTemplate"].(map[string]any)["value"].(map[string]any)["content"])

	// Unbundled local solution with cwd != os.Getwd() must keep cwd for both
	// __cwd and default CWD-relative file reads.
	localSolDir := t.TempDir()
	localSolPath := filepath.Join(localSolDir, "solution.yaml")
	const localSolYAML = `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: preview-cwd-local
  version: 1.0.0
spec:
  resolvers:
    callerCwd:
      type: string
      resolve:
        with:
          - provider: static
            inputs:
              value:
                expr: "__cwd"
    relativeCallerFile:
      type: any
      resolve:
        with:
          - provider: file
            inputs:
              operation: read
              path: caller.txt
`
	require.NoError(t, os.WriteFile(localSolPath, []byte(localSolYAML), 0o600))

	localReq := mcp.CallToolRequest{}
	localReq.Params.Name = "preview_resolvers"
	localReq.Params.Arguments = map[string]any{
		"path": localSolPath,
		"cwd":  realCallerDir,
	}

	localRes, err := srv.handlePreviewResolvers(context.Background(), localReq)
	require.NoError(t, err)
	require.False(t, localRes.IsError, "unexpected tool error: %+v", localRes.Content)

	var localParsed map[string]any
	require.NoError(t, json.Unmarshal([]byte(localRes.Content[0].(mcp.TextContent).Text), &localParsed))
	localResolvers := localParsed["resolvers"].(map[string]any)
	assert.Equal(t, realCallerDir, localResolvers["callerCwd"].(map[string]any)["value"])
	assert.Equal(t, "from-caller-dir", localResolvers["relativeCallerFile"].(map[string]any)["value"].(map[string]any)["content"])
}

func TestHandleRenderSolution_OutputDirAndDefaultOutputDir(t *testing.T) {
	zkeyring.MockInit()
	t.Cleanup(zkeyring.MockRestore)

	srv, err := NewServer(WithServerVersion("test"))
	require.NoError(t, err)

	workDir := t.TempDir()
	solFile := filepath.Join(workDir, "solution.yaml")
	solYAML := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: render-outdir-test
  version: 1.0.0
spec:
  workflow:
    defaultOutputDir: rendered-default
    actions:
      announce:
        provider: message
        inputs:
          message:
            expr: '"out=" + __outputDir'
`
	require.NoError(t, os.WriteFile(solFile, []byte(solYAML), 0o600))

	t.Run("action graph uses defaultOutputDir when output_dir omitted", func(t *testing.T) {
		req := mcp.CallToolRequest{}
		req.Params.Name = "render_solution"
		req.Params.Arguments = map[string]any{
			"path":       solFile,
			"cwd":        workDir,
			"graph_type": "action",
		}
		res, callErr := srv.handleRenderSolution(context.Background(), req)
		require.NoError(t, callErr)
		require.False(t, res.IsError, "unexpected error: %+v", res.Content)

		text := res.Content[0].(mcp.TextContent).Text
		assert.Contains(t, text, filepath.Join(workDir, "rendered-default"))
		_, statErr := os.Stat(filepath.Join(workDir, "rendered-default"))
		assert.True(t, os.IsNotExist(statErr), "render_solution must not create defaultOutputDir")
	})

	t.Run("action-deps graph honors explicit output_dir", func(t *testing.T) {
		explicitDir := filepath.Join(workDir, "explicit-render")
		req := mcp.CallToolRequest{}
		req.Params.Name = "render_solution"
		req.Params.Arguments = map[string]any{
			"path":       solFile,
			"cwd":        workDir,
			"output_dir": explicitDir,
			"graph_type": "action-deps",
		}
		res, callErr := srv.handleRenderSolution(context.Background(), req)
		require.NoError(t, callErr)
		require.False(t, res.IsError, "unexpected error: %+v", res.Content)
	})

	t.Run("returns invalid input error when tilde output_dir cannot expand HOME", func(t *testing.T) {
		t.Setenv("HOME", "")
		t.Setenv("USERPROFILE", "")
		req := mcp.CallToolRequest{}
		req.Params.Name = "render_solution"
		req.Params.Arguments = map[string]any{
			"path":       solFile,
			"output_dir": "~/labs",
		}
		res, callErr := srv.handleRenderSolution(context.Background(), req)
		require.NoError(t, callErr)
		assert.True(t, res.IsError)
		assert.Contains(t, res.Content[0].(mcp.TextContent).Text, "output_dir")
	})

	t.Run("rejects sensitive resolver and scrt in defaultOutputDir without invoking real credential resolver", func(t *testing.T) {
		called := false
		failingCredCtx := spec.WithCredentialResolver(context.Background(), &mockMCPCredResolver{
			onSecret: func(_ string) { called = true },
		})

		sensSol := filepath.Join(workDir, "sensitive-outdir.yaml")
		sensYAML := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: sensitive-outdir-test
  version: 1.0.0
spec:
  resolvers:
    folder:
      type: string
      sensitive: true
      resolve:
        with:
          - provider: static
            inputs:
              value: secret-folder
  workflow:
    defaultOutputDir:
      rslvr: folder
    actions:
      announce:
        provider: message
        inputs:
          message:
            literal: hi
`
		require.NoError(t, os.WriteFile(sensSol, []byte(sensYAML), 0o600))

		scrtSol := filepath.Join(workDir, "scrt-outdir.yaml")
		scrtYAML := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: scrt-outdir-test
  version: 1.0.0
spec:
  workflow:
    defaultOutputDir:
      scrt: output-folder
    actions:
      announce:
        provider: message
        inputs:
          message:
            literal: hi
`
		require.NoError(t, os.WriteFile(scrtSol, []byte(scrtYAML), 0o600))

		for _, targetPath := range []string{sensSol, scrtSol} {
			for _, graphType := range []string{"action", "action-deps"} {
				req := mcp.CallToolRequest{}
				req.Params.Name = "render_solution"
				req.Params.Arguments = map[string]any{
					"path":       targetPath,
					"cwd":        workDir,
					"graph_type": graphType,
				}
				res, callErr := srv.handleRenderSolution(failingCredCtx, req)
				require.NoError(t, callErr)
				assert.True(t, res.IsError, "expected error for %s (%s)", targetPath, graphType)
				errText := res.Content[0].(mcp.TextContent).Text
				assert.Contains(t, errText, "cannot reference secrets or sensitive resolvers")
				assert.NotContains(t, errText, "secret-folder")
			}
		}
		assert.False(t, called, "render_solution must not invoke real credential resolver")

		// Explicit caller output_dir bypasses defaultOutputDir and succeeds cleanly.
		explicitDir := filepath.Join(workDir, "caller-explicit")
		overrideReq := mcp.CallToolRequest{}
		overrideReq.Params.Name = "render_solution"
		overrideReq.Params.Arguments = map[string]any{
			"path":       sensSol,
			"cwd":        workDir,
			"output_dir": explicitDir,
			"graph_type": "action",
		}
		overrideRes, overrideErr := srv.handleRenderSolution(failingCredCtx, overrideReq)
		require.NoError(t, overrideErr)
		require.False(t, overrideRes.IsError)
		assert.Contains(t, overrideRes.Content[0].(mcp.TextContent).Text, explicitDir)
	})
}

type mockMCPCredResolver struct {
	onSecret func(name string)
}

func (m *mockMCPCredResolver) ResolveSecret(_ context.Context, name string) (string, error) {
	if m.onSecret != nil {
		m.onSecret(name)
	}
	return "", os.ErrPermission
}

func (m *mockMCPCredResolver) ResolveToken(_ context.Context, _ spec.TokenRef) (string, error) {
	return "", os.ErrPermission
}
