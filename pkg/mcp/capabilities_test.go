// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package mcp

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/settings"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestListCapabilities(t *testing.T) {
	t.Run("returns tools and prompts", func(t *testing.T) {
		srv, err := NewServer()
		require.NoError(t, err)

		caps := srv.ListCapabilities()
		require.NotEmpty(t, caps)

		var tools, prompts int
		for _, c := range caps {
			switch c.Kind {
			case CapabilityTool:
				tools++
			case CapabilityPrompt:
				prompts++
			}
		}

		assert.Greater(t, tools, 0, "should have at least one tool")
		assert.Greater(t, prompts, 0, "should have at least one prompt")
	})

	t.Run("all capabilities have source core", func(t *testing.T) {
		srv, err := NewServer()
		require.NoError(t, err)

		for _, c := range srv.ListCapabilities() {
			assert.Equal(t, SourceCore, c.Source, "capability %s should be core", c.Name)
		}
	})

	t.Run("sorted by kind then name", func(t *testing.T) {
		srv, err := NewServer()
		require.NoError(t, err)

		caps := srv.ListCapabilities()
		for i := 1; i < len(caps); i++ {
			if caps[i].Kind == caps[i-1].Kind {
				assert.LessOrEqual(t, caps[i-1].Name, caps[i].Name,
					"capabilities should be sorted by name within kind")
			} else {
				assert.Less(t, string(caps[i-1].Kind), string(caps[i].Kind),
					"tool kind should sort before prompt kind")
			}
		}
	})

	t.Run("prompts are tracked via addPrompt", func(t *testing.T) {
		srv, err := NewServer()
		require.NoError(t, err)

		caps := srv.ListCapabilities()
		var promptNames []string
		for _, c := range caps {
			if c.Kind == CapabilityPrompt {
				promptNames = append(promptNames, c.Name)
			}
		}

		assert.Contains(t, promptNames, "create_solution")
		assert.Contains(t, promptNames, "debug_solution")
		assert.Contains(t, promptNames, "add_resolver")
	})

	t.Run("tool annotations are populated", func(t *testing.T) {
		srv, err := NewServer()
		require.NoError(t, err)

		caps := srv.ListCapabilities()
		// Find a known read-only tool
		for _, c := range caps {
			if c.Kind == CapabilityTool && c.Name == "evaluate_cel" {
				assert.True(t, c.ReadOnly, "evaluate_cel should be read-only")
				assert.False(t, c.Destructive, "evaluate_cel should not be destructive")
				return
			}
		}
		t.Fatal("evaluate_cel tool not found")
	})

	t.Run("non-default binary name", func(t *testing.T) {
		srv, err := NewServer(WithServerName("mycli"))
		require.NoError(t, err)

		caps := srv.ListCapabilities()
		require.NotEmpty(t, caps, "should still list capabilities with custom binary name")
	})
}

func TestListCapabilities_EmbedderTools(t *testing.T) {
	t.Run("embedder tools via MCPServer are tagged as plugin", func(t *testing.T) {
		srv, err := NewServer()
		require.NoError(t, err)

		// Simulate an embedder adding a tool directly via MCPServer()
		srv.MCPServer().AddTool(mcp.NewTool("mycli_deploy",
			mcp.WithDescription("Deploy the application"),
		), func(_ context.Context, _ mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return mcp.NewToolResultText("ok"), nil
		})

		caps := srv.ListCapabilities()

		var found bool
		for _, c := range caps {
			if c.Name == "mycli_deploy" {
				found = true
				assert.Equal(t, SourcePlugin, c.Source, "embedder tool should be plugin")
				assert.Equal(t, CapabilityTool, c.Kind)
				break
			}
		}
		assert.True(t, found, "embedder tool should appear in capabilities")
	})

	t.Run("core tools remain tagged as core alongside embedder tools", func(t *testing.T) {
		srv, err := NewServer()
		require.NoError(t, err)

		srv.MCPServer().AddTool(mcp.NewTool("mycli_custom",
			mcp.WithDescription("Custom embedder tool"),
		), func(_ context.Context, _ mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return mcp.NewToolResultText("ok"), nil
		})

		caps := srv.ListCapabilities()

		var coreCount, pluginCount int
		for _, c := range caps {
			if c.Kind == CapabilityTool {
				switch c.Source {
				case SourceCore:
					coreCount++
				case SourcePlugin:
					pluginCount++
				}
			}
		}
		assert.Greater(t, coreCount, 0, "should still have core tools")
		assert.Equal(t, 1, pluginCount, "should have exactly one plugin tool")
	})
}

func TestListCapabilities_EmbedderPrompts(t *testing.T) {
	t.Run("embedder prompts via AddPrompt are tagged as plugin", func(t *testing.T) {
		srv, err := NewServer()
		require.NoError(t, err)

		// Simulate an embedder adding a prompt via the public API
		srv.AddPrompt(mcp.NewPrompt("mycli_onboard",
			mcp.WithPromptDescription("Onboard a new user"),
		), func(_ context.Context, _ mcp.GetPromptRequest) (*mcp.GetPromptResult, error) {
			return &mcp.GetPromptResult{}, nil
		})

		caps := srv.ListCapabilities()

		var found bool
		for _, c := range caps {
			if c.Name == "mycli_onboard" {
				found = true
				assert.Equal(t, SourcePlugin, c.Source, "embedder prompt should be plugin")
				assert.Equal(t, CapabilityPrompt, c.Kind)
				break
			}
		}
		assert.True(t, found, "embedder prompt should appear in capabilities")
	})

	t.Run("core prompts remain tagged as core alongside embedder prompts", func(t *testing.T) {
		srv, err := NewServer()
		require.NoError(t, err)

		srv.AddPrompt(mcp.NewPrompt("mycli_custom_prompt",
			mcp.WithPromptDescription("Custom embedder prompt"),
		), func(_ context.Context, _ mcp.GetPromptRequest) (*mcp.GetPromptResult, error) {
			return &mcp.GetPromptResult{}, nil
		})

		caps := srv.ListCapabilities()

		var corePrompts, pluginPrompts int
		for _, c := range caps {
			if c.Kind == CapabilityPrompt {
				switch c.Source {
				case SourceCore:
					corePrompts++
				case SourcePlugin:
					pluginPrompts++
				}
			}
		}
		assert.Greater(t, corePrompts, 0, "should still have core prompts")
		assert.Equal(t, 1, pluginPrompts, "should have exactly one plugin prompt")
	})
}

func TestFindSolutionFiles_CustomDiscoveryAndEmbedder(t *testing.T) {
	t.Parallel()

	const solYAML = "apiVersion: scafctl.io/v1\nkind: Solution\nmetadata:\n  name: demo\n  version: 1.0.0\n"

	write := func(t *testing.T, path, content string) {
		t.Helper()
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o750))
		require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
	}

	cwd := t.TempDir()
	actionRoot := t.TempDir()

	builtinSol := filepath.Join(cwd, "solution.yaml")
	embedderPipeline := filepath.Join(cwd, "mycli", "pipeline.yaml")
	rootWorkflow := filepath.Join(cwd, "workflow.yaml")
	customAction := filepath.Join(actionRoot, "deploy.yaml")

	write(t, builtinSol, solYAML)
	write(t, embedderPipeline, solYAML)
	write(t, rootWorkflow, solYAML)
	write(t, customAction, solYAML)
	// Unconfigured scafctl folder must be ignored for mycli.
	write(t, filepath.Join(cwd, "scafctl", "solution.yaml"), solYAML)

	ctx := settings.IntoContext(
		provider.WithWorkingDirectory(context.Background(), cwd),
		&settings.Run{
			BinaryName:                 "mycli",
			ActionDiscoveryFileNames:   []string{"deploy.yaml"},
			SolutionDiscoveryFileNames: []string{"pipeline.yaml", "solution.yaml", "workflow.yaml"},
		},
	)

	files := findSolutionFiles(ctx, "mycli", []string{actionRoot})
	assert.Equal(t, []string{embedderPipeline, builtinSol, rootWorkflow, customAction}, files)
}

func TestHandleListSolutions_CustomDiscoveryAndEmbedder(t *testing.T) {
	const solYAML = "apiVersion: scafctl.io/v1\nkind: Solution\nmetadata:\n  name: demo\n  version: 1.0.0\n"

	write := func(t *testing.T, path, content string) {
		t.Helper()
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o750))
		require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
	}

	// Isolate XDG_DATA_HOME so the local catalog is empty and list_solutions
	// exercises workspace auto-discovery end-to-end.
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())

	workDir := t.TempDir()
	pipelinePath := filepath.Join(workDir, ".mycli", "pipeline.yaml")
	write(t, pipelinePath, solYAML)

	appCfg := &config.Config{
		Settings: config.Settings{
			DisableOfficialCatalog:      true,
			DisableOfficialProviders:    true,
			DisableOfficialAuthHandlers: true,
		},
		Discovery: config.DiscoveryConfig{
			AdditionalFileNames: []string{"pipeline.yaml"},
			ActionFiles:         []string{"deploy.yaml"},
		},
	}

	baseCtx := provider.WithWorkingDirectory(context.Background(), workDir)
	srv, err := NewServer(
		WithServerName("mycli"),
		WithServerConfig(appCfg),
		WithServerContext(baseCtx),
	)
	require.NoError(t, err)
	defer srv.Close()

	req := mcp.CallToolRequest{}
	req.Params.Name = "list_solutions"
	req.Params.Arguments = map[string]any{}

	res, err := srv.handleListSolutions(context.Background(), req)
	require.NoError(t, err)
	require.NotNil(t, res)
	assert.False(t, res.IsError)
	require.NotEmpty(t, res.Content)

	textContent, ok := res.Content[0].(mcp.TextContent)
	require.True(t, ok, "expected TextContent, got %T", res.Content[0])

	var payload struct {
		Source    string `json:"source"`
		Solutions []struct {
			Path   string `json:"path"`
			Source string `json:"source"`
		} `json:"solutions"`
	}
	require.NoError(t, json.Unmarshal([]byte(textContent.Text), &payload))
	assert.Equal(t, "workspace_roots", payload.Source)
	require.Len(t, payload.Solutions, 1)
	assert.Equal(t, pipelinePath, payload.Solutions[0].Path)
	assert.Equal(t, "workspace", payload.Solutions[0].Source)

	// Also verify parent embedder settings.Run discovery slices flow through NewServer.
	actionDir := t.TempDir()
	deployPath := filepath.Join(actionDir, "deploy.yaml")
	customSolPath := filepath.Join(actionDir, "release.yaml")
	write(t, deployPath, solYAML)
	write(t, customSolPath, solYAML)

	embedderCtx := settings.IntoContext(
		provider.WithWorkingDirectory(context.Background(), actionDir),
		&settings.Run{
			BinaryName:                 "mycli",
			ActionDiscoveryFileNames:   []string{"deploy.yaml"},
			SolutionDiscoveryFileNames: []string{"release.yaml"},
		},
	)
	embedSrv, err := NewServer(
		WithServerName("mycli"),
		WithServerContext(embedderCtx),
	)
	require.NoError(t, err)
	defer embedSrv.Close()

	// Solution mode in Resolver discovery finds release.yaml before falling back to deploy.yaml.
	assert.Equal(t, []string{customSolPath}, embedSrv.discoverSolutionFiles(embedSrv.ctx))

	// Config-derived parent settings do not shadow updated server configuration.
	reloadDir := t.TempDir()
	updatedSolPath := filepath.Join(reloadDir, "workflow.yaml")
	write(t, updatedSolPath, solYAML)
	startupConfigCtx := settings.IntoContext(
		provider.WithWorkingDirectory(context.Background(), reloadDir),
		&settings.Run{
			BinaryName:                  "mycli",
			SolutionDiscoveryFileNames:  []string{"stale.yaml"},
			SolutionDiscoveryFromConfig: true,
		},
	)
	reloadedSrv, err := NewServer(
		WithServerName("mycli"),
		WithServerConfig(&config.Config{
			Settings: config.Settings{
				DisableOfficialCatalog:      true,
				DisableOfficialProviders:    true,
				DisableOfficialAuthHandlers: true,
			},
			Discovery: config.DiscoveryConfig{
				AdditionalFileNames: []string{"workflow.yaml"},
			},
		}),
		WithServerContext(startupConfigCtx),
	)
	require.NoError(t, err)
	defer reloadedSrv.Close()

	assert.Equal(t, []string{updatedSolPath}, reloadedSrv.discoverSolutionFiles(context.Background()))

	// Request-scoped configuration on ctx is preserved over server-level config
	// in both discoverSolutionFiles and handleListSolutions.
	reqDir := t.TempDir()
	reqCustomPath := filepath.Join(reqDir, "request-only.yaml")
	write(t, reqCustomPath, solYAML)
	reqCfg := &config.Config{
		Settings: config.Settings{
			DisableOfficialCatalog:      true,
			DisableOfficialProviders:    true,
			DisableOfficialAuthHandlers: true,
		},
		Discovery: config.DiscoveryConfig{
			AdditionalFileNames: []string{"request-only.yaml"},
		},
	}
	callerCtx := config.WithConfig(
		provider.WithWorkingDirectory(context.Background(), reqDir),
		reqCfg,
	)
	assert.Equal(t, []string{reqCustomPath}, srv.discoverSolutionFiles(callerCtx))

	reqRes, err := srv.handleListSolutions(callerCtx, req)
	require.NoError(t, err)
	require.NotNil(t, reqRes)
	assert.False(t, reqRes.IsError)
	reqText, ok := reqRes.Content[0].(mcp.TextContent)
	require.True(t, ok)
	require.NoError(t, json.Unmarshal([]byte(reqText.Text), &payload))
	require.Len(t, payload.Solutions, 1)
	assert.Equal(t, reqCustomPath, payload.Solutions[0].Path)
}
