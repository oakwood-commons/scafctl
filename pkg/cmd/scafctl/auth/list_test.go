// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package auth

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/oakwood-commons/kvx/pkg/tui"
	"github.com/oakwood-commons/scafctl/pkg/auth"
	authofficial "github.com/oakwood-commons/scafctl/pkg/auth/official"
	"github.com/oakwood-commons/scafctl/pkg/logger"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCachedTokenInfoToMap_ClusterLabel(t *testing.T) {
	t.Parallel()

	aliases := map[string]string{"cluster-a": "https://api.cluster-a.example.com:6443"}

	// Hostname matches an alias -> short selector.
	aliased := cachedTokenInfoToMap(&auth.CachedTokenInfo{
		Handler:   "openshift",
		TokenKind: "access",
		Hostname:  "https://api.cluster-a.example.com:6443",
	}, "scafctl", aliases)
	assert.Equal(t, "cluster-a", aliased["cluster"])

	// Hostname without an alias -> trimmed host.
	unaliased := cachedTokenInfoToMap(&auth.CachedTokenInfo{
		Handler:  "openshift",
		Hostname: "https://api.stg.example.com:6443",
	}, "scafctl", aliases)
	assert.Equal(t, "api.stg.example.com", unaliased["cluster"])

	// No hostname -> no cluster column.
	noHost := cachedTokenInfoToMap(&auth.CachedTokenInfo{Handler: "entra", TokenKind: "refresh"}, "scafctl", nil)
	_, ok := noHost["cluster"]
	assert.False(t, ok, "handlers without a per-instance hostname have no cluster column")
}

func TestCommandList_NoTokens(t *testing.T) {
	ctx, buf := newTestContext(t)

	mock := auth.NewMockHandler("entra")
	mock.ListCachedTokensResult = nil

	ctx = withTestHandler(ctx, mock)

	cliParams := settings.NewCliParams()
	ioStreams := terminal.NewIOStreams(nil, buf, buf, false)

	cmd := CommandTokenList(cliParams, ioStreams, "scafctl/auth/token")
	cmd.SetContext(ctx)
	cmd.SetArgs([]string{})

	err := cmd.Execute()
	require.NoError(t, err)
	assert.Contains(t, buf.String(), "No cached tokens found")
}

func TestCommandList_WithTokens(t *testing.T) {
	ctx, buf := newTestContext(t)

	now := time.Now()
	mock := auth.NewMockHandler("entra")
	mock.ListCachedTokensResult = []*auth.CachedTokenInfo{
		{
			Handler:   "entra",
			TokenKind: "refresh",
			Flow:      auth.FlowDeviceCode,
			ExpiresAt: now.Add(89 * 24 * time.Hour),
			CachedAt:  now.Add(-1 * time.Hour),
			IsExpired: false,
		},
		{
			Handler:   "entra",
			TokenKind: "access",
			Scope:     "https://graph.microsoft.com/.default",
			TokenType: "Bearer",
			Flow:      auth.FlowDeviceCode,
			ExpiresAt: now.Add(55 * time.Minute),
			CachedAt:  now.Add(-5 * time.Minute),
			IsExpired: false,
		},
	}

	ctx = withTestHandler(ctx, mock)

	cliParams := settings.NewCliParams()
	ioStreams := terminal.NewIOStreams(nil, buf, buf, false)

	cmd := CommandTokenList(cliParams, ioStreams, "scafctl/auth/token")
	cmd.SetContext(ctx)
	cmd.SetArgs([]string{"-o", "json"})

	err := cmd.Execute()
	require.NoError(t, err)

	output := buf.String()
	assert.Contains(t, output, "entra")
	assert.Contains(t, output, "refresh")
	assert.Contains(t, output, "access")
	assert.Contains(t, output, "device_code")
}

func TestCommandList_FilterByHandler(t *testing.T) {
	ctx, buf := newTestContext(t)

	mock := auth.NewMockHandler("entra")
	mock.ListCachedTokensResult = []*auth.CachedTokenInfo{
		{
			Handler:   "entra",
			TokenKind: "refresh",
			ExpiresAt: time.Now().Add(89 * 24 * time.Hour),
			IsExpired: false,
		},
	}

	ctx = withTestHandler(ctx, mock)

	cliParams := settings.NewCliParams()
	ioStreams := terminal.NewIOStreams(nil, buf, buf, false)

	cmd := CommandTokenList(cliParams, ioStreams, "scafctl/auth/token")
	cmd.SetContext(ctx)
	cmd.SetArgs([]string{"entra"})

	err := cmd.Execute()
	require.NoError(t, err)
	assert.Contains(t, buf.String(), "entra")
}

func TestCommandList_NoHandlers(t *testing.T) {
	ctx, _ := newTestContext(t)

	cliParams := settings.NewCliParams()
	ioStreams := terminal.NewIOStreams(nil, nil, nil, false)

	cmd := CommandTokenList(cliParams, ioStreams, "scafctl/auth/token")
	cmd.SetContext(ctx)
	cmd.SetArgs([]string{})

	err := cmd.Execute()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no auth handlers registered")
}

func TestCommandList_TooManyArgs(t *testing.T) {
	ctx, _ := newTestContext(t)

	mock := auth.NewMockHandler("entra")
	ctx = withTestHandler(ctx, mock)

	cliParams := settings.NewCliParams()
	ioStreams := terminal.NewIOStreams(nil, nil, nil, false)

	cmd := CommandTokenList(cliParams, ioStreams, "scafctl/auth/token")
	cmd.SetContext(ctx)
	cmd.SetArgs([]string{"entra", "github"})

	err := cmd.Execute()
	require.Error(t, err)
}

func TestCommandList_JSONOutput(t *testing.T) {
	ctx, buf := newTestContext(t)

	now := time.Now()
	mock := auth.NewMockHandler("github")
	mock.ListCachedTokensResult = []*auth.CachedTokenInfo{
		{
			Handler:   "github",
			TokenKind: "access",
			TokenType: "Bearer",
			ExpiresAt: now.Add(8 * time.Hour),
			CachedAt:  now.Add(-10 * time.Minute),
			IsExpired: false,
		},
	}

	ctx = withTestHandler(ctx, mock)

	cliParams := settings.NewCliParams()
	ioStreams := terminal.NewIOStreams(nil, buf, buf, false)

	cmd := CommandTokenList(cliParams, ioStreams, "scafctl/auth/token")
	cmd.SetContext(ctx)
	cmd.SetArgs([]string{"-o", "json"})

	err := cmd.Execute()
	require.NoError(t, err)

	output := buf.String()
	assert.Contains(t, output, `"handler"`)
	assert.Contains(t, output, `"github"`)
	assert.Contains(t, output, `"tokenKind"`)
	assert.Contains(t, output, `"access"`)
	assert.Contains(t, output, `"isExpired"`)
	assert.Contains(t, output, `"tokenType"`)
}

func TestCommandList_ExpiredToken(t *testing.T) {
	ctx, buf := newTestContext(t)

	mock := auth.NewMockHandler("gcp")
	mock.ListCachedTokensResult = []*auth.CachedTokenInfo{
		{
			Handler:   "gcp",
			TokenKind: "access",
			TokenType: "Bearer",
			Scope:     "https://www.googleapis.com/auth/cloud-platform",
			ExpiresAt: time.Now().Add(-1 * time.Hour),
			IsExpired: true,
		},
	}

	ctx = withTestHandler(ctx, mock)

	cliParams := settings.NewCliParams()
	ioStreams := terminal.NewIOStreams(nil, buf, buf, false)

	cmd := CommandTokenList(cliParams, ioStreams, "scafctl/auth/token")
	cmd.SetContext(ctx)
	cmd.SetArgs([]string{})

	err := cmd.Execute()
	require.NoError(t, err)
	assert.Contains(t, buf.String(), "gcp")
}

func TestHumanDuration(t *testing.T) {
	tests := []struct {
		name     string
		d        time.Duration
		expected string
	}{
		{"zero", 0, "expired"},
		{"negative", -5 * time.Second, "expired"},
		{"seconds", 45 * time.Second, "45s"},
		{"minutes", 5*time.Minute + 30*time.Second, "5m30s"},
		{"hours", 2*time.Hour + 15*time.Minute, "2h15m"},
		{"days", 3*24*time.Hour + 6*time.Hour, "3d6h"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.expected, humanDuration(tc.d))
		})
	}
}

func TestCommandList_NoEagerHandlers_ShowsOfficialHint(t *testing.T) {
	ctx, buf := newTestContext(t)

	// Add official registry to context (no eager handlers registered)
	officialReg := authofficial.NewRegistry()
	ctx = authofficial.WithRegistry(ctx, officialReg)

	// Also add an empty auth registry so the code path doesn't hit nil
	authReg := auth.NewRegistry()
	ctx = auth.WithRegistry(ctx, authReg)

	cliParams := settings.NewCliParams()
	ioStreams := terminal.NewIOStreams(nil, buf, buf, false)

	cmd := CommandTokenList(cliParams, ioStreams, "scafctl/auth/token")
	cmd.SetContext(ctx)
	cmd.SetArgs([]string{})

	err := cmd.Execute()
	require.NoError(t, err)
	output := buf.String()
	assert.Contains(t, output, "No active authentication sessions")
	assert.Contains(t, output, "Official auth handlers")
	assert.Contains(t, output, "entra")
	assert.Contains(t, output, "gcp")
	assert.Contains(t, output, "github")
	assert.Contains(t, output, "auth login <handler>")
	assert.Contains(t, output, "downloads automatically")
}

func TestCommandList_NoOfficialRegistry_StillErrors(t *testing.T) {
	ctx, _ := newTestContext(t)

	// No official registry, no eager handlers — should still error
	cliParams := settings.NewCliParams()
	ioStreams := terminal.NewIOStreams(nil, nil, nil, false)

	cmd := CommandTokenList(cliParams, ioStreams, "scafctl/auth/token")
	cmd.SetContext(ctx)
	cmd.SetArgs([]string{})

	err := cmd.Execute()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no auth handlers registered")
}

func TestCommandList_WithTokens_ShowsRemainingHint(t *testing.T) {
	ctx, buf := newTestContext(t)

	// Set up a handler with tokens
	now := time.Now()
	mock := auth.NewMockHandler("github")
	mock.ListCachedTokensResult = []*auth.CachedTokenInfo{
		{
			Handler:   "github",
			TokenKind: "access",
			Scope:     "repo",
			TokenType: "Bearer",
			Flow:      auth.FlowDeviceCode,
			ExpiresAt: now.Add(1 * time.Hour),
			CachedAt:  now.Add(-5 * time.Minute),
			IsExpired: false,
		},
	}
	ctx = withTestHandler(ctx, mock)

	// Add official registry so hint about remaining handlers can appear
	officialReg := authofficial.NewRegistry()
	ctx = authofficial.WithRegistry(ctx, officialReg)

	cliParams := settings.NewCliParams()
	ioStreams := terminal.NewIOStreams(nil, buf, buf, false)

	cmd := CommandTokenList(cliParams, ioStreams, "scafctl/auth/token")
	cmd.SetContext(ctx)
	cmd.SetArgs([]string{})

	err := cmd.Execute()
	require.NoError(t, err)
	// Token results are shown (this test verifies no crash with official registry present)
	output := buf.String()
	assert.Contains(t, output, "github")
}

func TestCommandList_ValidArgsFunction(t *testing.T) {
	ctx, _ := newTestContext(t)

	mock := auth.NewMockHandler("entra")
	ctx = withTestHandler(ctx, mock)

	cliParams := settings.NewCliParams()
	ioStreams := terminal.NewIOStreams(nil, nil, nil, false)

	cmd := CommandTokenList(cliParams, ioStreams, "scafctl/auth/token")
	cmd.SetContext(ctx)

	completions, directive := cmd.ValidArgsFunction(cmd, []string{}, "")
	assert.Contains(t, completions, "entra")
	assert.Equal(t, cobra.ShellCompDirectiveNoFileComp, directive)

	completions, directive = cmd.ValidArgsFunction(cmd, []string{"entra"}, "")
	assert.Empty(t, completions)
	assert.Equal(t, cobra.ShellCompDirectiveNoFileComp, directive)
}

func TestCommandList_WarningsGoToStderr(t *testing.T) {
	// Verify that when a handler doesn't support token listing,
	// the warning goes to stderr (not stdout) so it doesn't corrupt JSON output.
	var stdout, stderr bytes.Buffer
	ioStreams := terminal.NewIOStreams(nil, &stdout, &stderr, false)
	w := writer.New(ioStreams, settings.NewCliParams())
	ctx := writer.WithWriter(context.Background(), w)
	ctx = logger.WithLogger(ctx, logger.GetNoopLogger())

	// Register a handler that does NOT implement TokenLister.
	// Use a minimal mock that only implements auth.Handler (not TokenLister).
	reg := auth.NewRegistry()
	minimalMock := &minimalHandler{name: "minimal"}
	require.NoError(t, reg.Register(minimalMock))
	ctx = auth.WithRegistry(ctx, reg)

	cliParams := settings.NewCliParams()
	cmd := CommandTokenList(cliParams, ioStreams, "scafctl/auth/token")
	cmd.SetContext(ctx)
	cmd.SetArgs([]string{"-o", "json"})

	err := cmd.Execute()
	assert.NoError(t, err)

	// Warning should be in stderr, not stdout
	assert.Contains(t, stderr.String(), "does not support token listing")
	assert.NotContains(t, stdout.String(), "does not support token listing")
}

// minimalHandler implements only auth.Handler (not TokenLister or TokenPurger).
type minimalHandler struct {
	name string
}

func (m *minimalHandler) Name() string                    { return m.name }
func (m *minimalHandler) DisplayName() string             { return m.name }
func (m *minimalHandler) SupportedFlows() []auth.Flow     { return nil }
func (m *minimalHandler) Capabilities() []auth.Capability { return nil }
func (m *minimalHandler) Login(_ context.Context, _ auth.LoginOptions) (*auth.Result, error) {
	return nil, nil
}
func (m *minimalHandler) Logout(_ context.Context) error                 { return nil }
func (m *minimalHandler) Status(_ context.Context) (*auth.Status, error) { return &auth.Status{}, nil }

func (m *minimalHandler) GetToken(_ context.Context, _ auth.TokenOptions) (*auth.Token, error) {
	return nil, nil
}

func (m *minimalHandler) InjectAuth(_ context.Context, _ *http.Request, _ auth.TokenOptions) error {
	return nil
}

func TestCommandList_MultiHandler_ColumnarTable(t *testing.T) {
	// When multiple handlers are registered, 'auth token list -o text' must render
	// as a multi-column table (not a key/value array) even when handlers
	// produce heterogeneous key sets.
	var stdout bytes.Buffer
	ioStreams := terminal.NewIOStreams(nil, &stdout, &bytes.Buffer{}, false)
	w := writer.New(ioStreams, settings.NewCliParams())
	ctx := writer.WithWriter(context.Background(), w)
	ctx = logger.WithLogger(ctx, logger.GetNoopLogger())

	now := time.Now()
	mockGCP := auth.NewMockHandler("gcp")
	mockGCP.ListCachedTokensResult = []*auth.CachedTokenInfo{
		{
			Handler:   "gcp",
			Hostname:  "https://gcp.example.com",
			TokenKind: "access",
			Scope:     "https://www.googleapis.com/auth/cloud-platform",
			Flow:      auth.FlowInteractive,
			ExpiresAt: now.Add(50 * time.Minute),
			CachedAt:  now.Add(-10 * time.Minute),
			IsExpired: false,
		},
	}

	mockGitHub := auth.NewMockHandler("github")
	mockGitHub.ListCachedTokensResult = []*auth.CachedTokenInfo{
		{
			Handler:   "github",
			TokenKind: "access",
			Scope:     "repo,user",
			Flow:      auth.FlowDeviceCode,
			ExpiresAt: now.Add(7 * 24 * time.Hour),
			CachedAt:  now.Add(-1 * time.Hour),
			IsExpired: false,
		},
	}

	reg := auth.NewRegistry()
	require.NoError(t, reg.Register(mockGCP))
	require.NoError(t, reg.Register(mockGitHub))
	ctx = auth.WithRegistry(ctx, reg)

	cliParams := settings.NewCliParams()
	cmd := CommandTokenList(cliParams, ioStreams, "scafctl/auth/token")
	cmd.SetContext(ctx)
	cmd.SetArgs([]string{"-o", "text"})

	err := cmd.Execute()
	require.NoError(t, err)

	output := stdout.String()
	// Multi-column table renders column headers and both handler rows.
	assert.Contains(t, output, "gcp")
	assert.Contains(t, output, "github")
	// Must NOT render as a key/value array (index-based).
	assert.NotContains(t, output, "[0]")
	assert.NotContains(t, output, "[1]")
}

// ── Display schema tests ─────────────────────────────────────────────────────

func TestAuthListDisplaySchema_IsValidJSON(t *testing.T) {
	t.Parallel()
	assert.True(t, json.Valid(authListDisplaySchema), "auth_list_schema.json must be valid JSON")
}

func TestAuthListDisplaySchema_ParsesWithDisplay(t *testing.T) {
	t.Parallel()
	hints, ds, err := tui.ParseSchemaWithDisplay(authListDisplaySchema)
	require.NoError(t, err, "auth_list_schema.json must parse without error")
	assert.NotNil(t, hints, "should produce column hints")
	assert.NotNil(t, ds, "should produce display schema")
	require.NotNil(t, ds.List)
	assert.Equal(t, tui.SplitPreviewAuto, ds.List.SplitPreview)
	assert.Equal(t, "duration", hints["expiresIn"].Format)
	assert.Equal(t, "relative-time", hints["expiresAt"].Format)
	assert.Equal(t, "relative-time", hints["cachedAt"].Format)
}

func TestCommandTokenPurge_HumanAndJSON(t *testing.T) {
	t.Run("human output across multiple handlers", func(t *testing.T) {
		ctx, buf := newTestContext(t)
		mockEntra := auth.NewMockHandler("entra")
		mockEntra.PurgeExpiredResult = 2
		mockGitHub := auth.NewMockHandler("github")
		mockGitHub.PurgeExpiredResult = 0

		reg := auth.NewRegistry()
		require.NoError(t, reg.Register(mockEntra))
		require.NoError(t, reg.Register(mockGitHub))
		ctx = auth.WithRegistry(ctx, reg)

		cliParams := settings.NewCliParams()
		ioStreams := terminal.NewIOStreams(nil, buf, buf, false)

		cmd := CommandTokenPurge(cliParams, ioStreams, "scafctl/auth/token")
		cmd.SetContext(ctx)
		cmd.SetArgs([]string{})

		require.NoError(t, cmd.Execute())
		out := buf.String()
		assert.Contains(t, out, "Purged 2 expired access token(s) from entra.")
		assert.Contains(t, out, "No expired access tokens found in github.")
		assert.Contains(t, out, "Total: purged 2 expired access token(s).")
	})

	t.Run("json output for single handler with profile", func(t *testing.T) {
		ctx, buf := newTestContext(t)
		mockEntra := auth.NewMockHandler("entra")
		mockEntra.PurgeExpiredResult = 3

		reg := auth.NewRegistry()
		require.NoError(t, reg.Register(mockEntra))
		ctx = auth.WithRegistry(ctx, reg)

		cliParams := settings.NewCliParams()
		ioStreams := terminal.NewIOStreams(nil, buf, buf, false)

		cmd := CommandTokenPurge(cliParams, ioStreams, "scafctl/auth/token")
		cmd.SetContext(ctx)
		cmd.SetArgs([]string{"entra", "--profile", "work", "-o", "json"})

		require.NoError(t, cmd.Execute())
		assert.Equal(t, "work", mockEntra.LastContextProfile)

		var parsed struct {
			Handlers    []map[string]any `json:"handlers"`
			TotalPurged int              `json:"totalPurged"`
		}
		require.NoError(t, json.Unmarshal(buf.Bytes(), &parsed))
		assert.Equal(t, 3, parsed.TotalPurged)
		require.Len(t, parsed.Handlers, 1)
		assert.Equal(t, "entra", parsed.Handlers[0]["handler"])
	})

	t.Run("cold start json output with zero active handlers emits purge object schema", func(t *testing.T) {
		ctx, buf := newTestContext(t)
		ctx = authofficial.WithRegistry(ctx, authofficial.NewRegistry())
		ctx = auth.WithRegistry(ctx, auth.NewRegistry())

		cliParams := &settings.Run{BinaryName: "mycli", NoColor: true}
		ioStreams := terminal.NewIOStreams(nil, buf, buf, false)

		cmd := CommandTokenPurge(cliParams, ioStreams, "mycli/auth/token")
		cmd.SetContext(ctx)
		cmd.SetArgs([]string{"-o", "json"})

		require.NoError(t, cmd.Execute())
		var parsed struct {
			Handlers    []map[string]any `json:"handlers"`
			TotalPurged int              `json:"totalPurged"`
		}
		require.NoError(t, json.Unmarshal(buf.Bytes(), &parsed))
		assert.Equal(t, 0, parsed.TotalPurged)
		assert.Empty(t, parsed.Handlers)
	})

	t.Run("embedder binary name propagates to getTokenCommand and token get missing-arg hint", func(t *testing.T) {
		ctx, buf := newTestContext(t)
		mock := auth.NewMockHandler("github")
		mock.ListCachedTokensResult = []*auth.CachedTokenInfo{
			{
				Handler:   "github",
				TokenKind: "access",
				ExpiresAt: time.Now().Add(time.Hour),
			},
		}
		reg := auth.NewRegistry()
		require.NoError(t, reg.Register(mock))
		ctx = auth.WithRegistry(ctx, reg)

		cliParams := &settings.Run{BinaryName: "mycli", NoColor: true}
		ioStreams := terminal.NewIOStreams(nil, buf, buf, false)
		listCmd := CommandTokenList(cliParams, ioStreams, "mycli/auth/token")
		listCmd.SetContext(ctx)
		listCmd.SetArgs([]string{"-o", "json"})
		require.NoError(t, listCmd.Execute())
		assert.Contains(t, buf.String(), "mycli auth token github --raw")

		getCmd := commandTokenGet(cliParams, ioStreams)
		getCmd.SetContext(ctx)
		getCmd.SetArgs([]string{})
		err := getCmd.Execute()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "mycli auth token get gcp")
	})
}

func TestCommandAuth_TokenSubcommandRouting(t *testing.T) {
	ctx, buf := newTestContext(t)
	mock := auth.NewMockHandler("github")
	mock.ListCachedTokensResult = []*auth.CachedTokenInfo{
		{
			Handler:   "github",
			TokenKind: "access",
			ExpiresAt: time.Now().Add(time.Hour),
		},
	}
	mock.PurgeExpiredResult = 1
	mock.SetToken(&auth.Token{
		AccessToken: "gho_direct_token_value",
		TokenType:   "Bearer",
		ExpiresAt:   time.Now().Add(time.Hour),
	})

	reg := auth.NewRegistry()
	require.NoError(t, reg.Register(mock))
	ctx = auth.WithRegistry(ctx, reg)

	for _, argv := range [][]string{
		{"token", "list", "-o", "json"},
		{"token", "ls", "-o", "json"},
		{"tokens", "list", "-o", "json"},
	} {
		buf.Reset()
		cliParams := settings.NewCliParams()
		ioStreams := terminal.NewIOStreams(nil, buf, buf, false)
		cmd := CommandAuth(cliParams, ioStreams, "scafctl")
		cmd.SetContext(ctx)
		cmd.SetArgs(argv)
		require.NoError(t, cmd.Execute(), "args=%v", argv)
		assert.Contains(t, buf.String(), `"github"`)
	}

	// Verify 'auth token purge' and 'auth tokens purge'
	for _, argv := range [][]string{
		{"token", "purge", "-o", "json"},
		{"tokens", "purge", "-o", "json"},
	} {
		buf.Reset()
		cliParams := settings.NewCliParams()
		ioStreams := terminal.NewIOStreams(nil, buf, buf, false)
		cmd := CommandAuth(cliParams, ioStreams, "scafctl")
		cmd.SetContext(ctx)
		cmd.SetArgs(argv)
		require.NoError(t, cmd.Execute(), "args=%v", argv)
		assert.Contains(t, buf.String(), `"totalPurged": 1`)
	}

	// Verify 'auth token <handler>', 'auth tokens <handler>', and 'auth token get <handler>'
	for _, argv := range [][]string{
		{"token", "github"},
		{"tokens", "github"},
		{"token", "get", "github"},
		{"tokens", "get", "github"},
	} {
		buf.Reset()
		cliParams := settings.NewCliParams()
		ioStreams := terminal.NewIOStreams(nil, buf, buf, false)
		cmd := CommandAuth(cliParams, ioStreams, "scafctl")
		cmd.SetContext(ctx)
		cmd.SetArgs(argv)
		require.NoError(t, cmd.Execute(), "args=%v", argv)
		assert.Equal(t, "gho_direct_token_value\n", buf.String(), "args=%v", argv)
	}
}
