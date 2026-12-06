// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package auth

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	"github.com/oakwood-commons/kvx/pkg/tui"
	"github.com/oakwood-commons/scafctl/pkg/auth"
	"github.com/oakwood-commons/scafctl/pkg/auth/diagnose"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/kvx"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAuthStatus_QuietExpressionWhereAndTree_NoSectionHeaderLeak(t *testing.T) {
	reg := auth.NewRegistry()
	mock := auth.NewMockHandler("entra")
	mock.SetAuthenticated(&auth.Claims{Email: "dev@example.com"})
	require.NoError(t, reg.Register(mock))

	runStatus := func(t *testing.T, args ...string) (string, string) {
		t.Helper()
		var stdout, stderr bytes.Buffer
		ioStreams := terminal.NewIOStreams(nil, &stdout, &stderr, false)
		cliParams := &settings.Run{BinaryName: "mycli", NoColor: true}
		w := writer.New(ioStreams, cliParams)
		ctx := writer.WithWriter(auth.WithRegistry(context.Background(), reg), w)

		cmd := CommandStatus(cliParams, ioStreams, "mycli/auth")
		cmd.SetContext(ctx)
		cmd.SetArgs(args)
		require.NoError(t, cmd.Execute())
		return stdout.String(), stderr.String()
	}

	t.Run("quiet suppresses Auth Handlers header", func(t *testing.T) {
		out, _ := runStatus(t, "-o", "quiet")
		assert.Empty(t, out)
	})

	t.Run("expression evaluates once without Auth Handlers header", func(t *testing.T) {
		out, _ := runStatus(t, "-e", "_[0].handler")
		assert.Equal(t, "entra\n", out)
	})

	t.Run("where filter routes through unified dataset without leaking empty section header", func(t *testing.T) {
		out, _ := runStatus(t, "-w", `!_.authenticated`)
		assert.NotContains(t, out, "Auth Handlers")
	})

	t.Run("tree format omits section header", func(t *testing.T) {
		out, _ := runStatus(t, "-o", "tree")
		assert.NotContains(t, out, "Auth Handlers")
		assert.Contains(t, out, "entra")
	})
}

func TestAuthDiagnose_WhereQuietAndTreeRouting(t *testing.T) {
	origClockCheck := clockSkewCheckFunc
	clockSkewCheckFunc = func(_ context.Context) diagnose.Check {
		return diagnose.Check{Category: "clock", Name: "clock skew", Status: diagnose.StatusOK, Message: "in sync"}
	}
	t.Cleanup(func() { clockSkewCheckFunc = origClockCheck })
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_DATA_HOME", t.TempDir())

	reg := auth.NewRegistry()
	mock := auth.NewMockHandler("github")
	mock.SetAuthenticated(&auth.Claims{Username: "octocat"})
	require.NoError(t, reg.Register(mock))

	runDiag := func(t *testing.T, args ...string) string {
		t.Helper()
		var stdout, stderr bytes.Buffer
		ioStreams := terminal.NewIOStreams(nil, &stdout, &stderr, false)
		cliParams := &settings.Run{BinaryName: "mycli", NoColor: true}
		w := writer.New(ioStreams, cliParams)
		ctx := writer.WithWriter(auth.WithRegistry(context.Background(), reg), w)

		cmd := CommandDiagnose(cliParams, ioStreams, "mycli/auth")
		cmd.SetContext(ctx)
		cmd.SetArgs(args)
		_ = cmd.Execute()
		return stdout.String()
	}

	whereOut := runDiag(t, "-o", "json", "-w", `_.category == "clock"`)
	assert.Contains(t, whereOut, `"clock skew"`)
	assert.NotContains(t, whereOut, "[ok]", "where filter must suppress human diagnostic lines")

	quietOut := runDiag(t, "-o", "quiet")
	assert.Empty(t, quietOut)
}

func TestAuthTables_Fit100ColumnsWithoutKVCollapse(t *testing.T) {
	t.Parallel()

	t.Run("auth token list fits 100 columns", func(t *testing.T) {
		t.Parallel()
		rows := []map[string]any{
			{
				"handler":   "entra",
				"cluster":   "prod-east",
				"tokenKind": "access",
				"scope":     "https://management.azure.com/.default",
				"expiresIn": "45m",
				"isExpired": false,
			},
		}
		var out bytes.Buffer
		err := kvx.View(rows,
			kvx.WithIO(strings.NewReader(""), &out),
			kvx.WithNoColor(true),
			kvx.WithDimensions(100, 24),
			kvx.WithColumnOrder([]string{"handler", "cluster", "tokenKind", "scope", "expiresIn", "isExpired"}),
			kvx.WithSchemaJSON(authListSchema),
			kvx.WithColumnHints(tokenListColumnHints),
		)
		require.NoError(t, err)
		assertColumnarHeaderLine(t, out.String(), "Handler", "Cluster")
	})

	t.Run("auth alias list fits 100 columns", func(t *testing.T) {
		t.Parallel()
		rows := []map[string]any{
			{
				"selector": "prod-cluster",
				"url":      "https://api.prod-cluster.internal.example.com:6443",
			},
		}
		var out bytes.Buffer
		err := kvx.View(rows,
			kvx.WithIO(strings.NewReader(""), &out),
			kvx.WithNoColor(true),
			kvx.WithDimensions(100, 24),
			kvx.WithColumnOrder([]string{"selector", "url"}),
			kvx.WithColumnHints(aliasListColumnHints),
		)
		require.NoError(t, err)
		assertColumnarHeaderLine(t, out.String(), "Selector", "URL")
	})

	t.Run("auth diagnose fits 100 columns", func(t *testing.T) {
		t.Parallel()
		rows := []map[string]any{
			{
				"status":   "ok",
				"category": "clock",
				"check":    "clock skew",
				"message":  "system clock within acceptable skew threshold for token validation",
			},
		}
		var out bytes.Buffer
		err := kvx.View(rows,
			kvx.WithIO(strings.NewReader(""), &out),
			kvx.WithNoColor(true),
			kvx.WithDimensions(100, 24),
			kvx.WithDisplaySchemaJSON(authDiagnoseDisplaySchema),
			kvx.WithColumnOrder([]string{"status", "category", "check", "message"}),
			kvx.WithColumnHints(authDiagnoseColumnHints()),
		)
		require.NoError(t, err)
		assert.Contains(t, strings.ToLower(out.String()), "clock skew")
		assertColumnarHeaderLine(t, out.String(), "Status", "Check")
	})
}

func assertColumnarHeaderLine(t *testing.T, rendered string, headers ...string) {
	t.Helper()
	for line := range strings.SplitSeq(rendered, "\n") {
		matched := true
		for _, h := range headers {
			if !strings.Contains(line, h) {
				matched = false
				break
			}
		}
		if matched {
			return
		}
	}
	assert.Failf(t, "missing columnar header line", "expected a single header line containing all of %v in:\n%s", headers, rendered)
}

func TestAuthStatus_DetailCardAt80And120ColumnsAndResizeSnapshots(t *testing.T) {
	_, ds, err := tui.ParseSchemaWithDisplay(authStatusDetailSchema)
	require.NoError(t, err)
	require.NotNil(t, ds)
	require.NotNil(t, ds.Detail)

	handlers := []map[string]any{
		{
			"handler":       "entra",
			"profile":       "work (active)",
			"status":        "authenticated",
			"authenticated": true,
			"user":          "dev@example.com",
			"flow":          "interactive",
			"expiresIn":     "2h",
		},
		{
			"handler":       "openshift",
			"profile":       "prod (active)",
			"status":        "expired",
			"authenticated": true,
			"user":          "dev@example.com",
			"flow":          "token",
			"expiresIn":     "",
		},
		{
			"handler":       "github",
			"profile":       "built-in (active)",
			"status":        "not authenticated",
			"authenticated": false,
			"user":          "",
			"flow":          "",
			"expiresIn":     "",
		},
	}
	catalogs := []map[string]any{
		{"handler": "team-oci", "status": "authenticated"},
	}
	registries := []map[string]any{
		{"handler": "ghcr.io", "user": "octocat", "profile": "default"},
	}

	doc, fitsWide := buildAuthStatusDetailDocument(handlers, catalogs, registries, true, false, 120)
	assert.True(t, fitsWide)
	assert.Contains(t, doc["summary"], "1/3 authenticated", "expired sessions must not be counted as authenticated")

	for _, width := range []int{80, 120} {
		var out bytes.Buffer
		widthDoc, _ := buildAuthStatusDetailDocument(handlers, catalogs, registries, true, false, width)
		require.NoError(t, kvx.View(widthDoc,
			kvx.WithIO(strings.NewReader(""), &out),
			kvx.WithNoColor(true),
			kvx.WithDimensions(width, 24),
			kvx.WithDisplaySchemaJSON(authStatusDetailSchema),
			kvx.WithColumnHints(authHandlerColumnHints(false)),
		))
		got := out.String()
		assert.Contains(t, got, "Auth Status", "width=%d", width)
		assert.Contains(t, got, "Auth Handlers", "width=%d", width)
		assert.Contains(t, got, "Catalogs", "width=%d", width)
		assert.Contains(t, got, "Registry Credentials", "width=%d", width)
		assert.NotContains(t, got, "expiresIn:", "width=%d must not dump blank vertical fields", width)
	}

	// On an 80-col terminal with long distinct handler names and populated
	// optional columns, lower-priority optional columns drop before truncating
	// required handler identifiers or status text.
	longHandlers := []map[string]any{
		{
			"handler":       "custom-oauth2-production-alpha",
			"profile":       "work-profile (active)",
			"status":        "authenticated",
			"authenticated": true,
			"user":          "developer.user@example.com",
			"flow":          "interactive",
			"expiresIn":     "2h30m",
		},
		{
			"handler":       "custom-oauth2-production-beta",
			"profile":       "staging-profile (active)",
			"status":        "not authenticated",
			"authenticated": false,
			"user":          "another.user@example.com",
			"flow":          "device_code",
			"expiresIn":     "45m",
		},
	}
	var narrowOut bytes.Buffer
	narrowDoc, fitsNarrow := buildAuthStatusDetailDocument(longHandlers, nil, nil, false, false, 80)
	assert.True(t, fitsNarrow)
	require.NoError(t, kvx.View(narrowDoc,
		kvx.WithIO(strings.NewReader(""), &narrowOut),
		kvx.WithNoColor(true),
		kvx.WithDimensions(80, 24),
		kvx.WithDisplaySchemaJSON(authStatusDetailSchema),
		kvx.WithColumnHints(authHandlerColumnHints(false)),
	))
	narrowStr := narrowOut.String()
	assert.Contains(t, narrowStr, "custom-oauth2-production-alpha")
	assert.Contains(t, narrowStr, "custom-oauth2-production-beta")
	assert.Contains(t, narrowStr, "not authenticated")
	assert.Contains(t, narrowStr, "authenticated")

	// Repeated handler sessions (e.g. multiple openshift clusters) must never
	// drop profile even at 80 columns; if handler + profile + status exceed
	// card width, buildAuthStatusDetailDocument signals fitsCard=false so the
	// command falls back to a vertical list preserving full cluster identity.
	clusterHandlers := []map[string]any{
		{
			"handler":        "openshift",
			"profile":        "work / api.prod-us-east-1-cluster.internal.example.com:6443 (active)",
			"status":         "authenticated",
			"authenticated":  true,
			"user":           "dev@example.com",
			"flow":           "interactive",
			"expiresIn":      "1h",
			"_clusterScoped": true,
		},
		{
			"handler":        "openshift",
			"profile":        "work / api.staging-eu-west-1-cluster.internal.example.com:6443",
			"status":         "expired",
			"authenticated":  false,
			"user":           "dev@example.com",
			"flow":           "interactive",
			"expiresIn":      "",
			"_clusterScoped": true,
		},
	}
	clusterDoc, fitsCluster := buildAuthStatusDetailDocument(clusterHandlers, nil, nil, false, true, 80)
	assert.False(t, fitsCluster, "overlong cluster profiles must trigger vertical list fallback at 80 cols")
	clusterRows, ok := clusterDoc["handlers"].([]map[string]any)
	require.True(t, ok)
	require.Len(t, clusterRows, 2)
	assert.Contains(t, clusterRows[0], "profile", "distinguishing cluster profile must never be dropped")
	assert.Contains(t, clusterRows[1], "profile", "distinguishing cluster profile must never be dropped")

	// Verify interactive resize snapshots across narrow, standard, and wide dimensions.
	for _, dims := range [][2]int{{60, 20}, {80, 24}, {120, 30}} {
		snap, err := kvx.Snapshot(handlers,
			kvx.WithNoColor(true),
			kvx.WithDimensions(dims[0], dims[1]),
			kvx.WithDisplaySchemaJSON(authStatusDisplaySchema),
			kvx.WithColumnHints(authHandlerColumnHints(false)),
			kvx.WithAppName("mycli auth status"),
		)
		require.NoError(t, err, "dims=%dx%d", dims[0], dims[1])
		assert.Contains(t, snap, "entra", "dims=%dx%d", dims[0], dims[1])

		detailSnap, err := kvx.Snapshot(doc,
			kvx.WithNoColor(true),
			kvx.WithDimensions(dims[0], dims[1]),
			kvx.WithDisplaySchemaJSON(authStatusDetailSchema),
			kvx.WithColumnHints(authHandlerColumnHints(false)),
			kvx.WithAppName("mycli auth status"),
		)
		require.NoError(t, err, "detail dims=%dx%d", dims[0], dims[1])
		assert.Contains(t, detailSnap, "1/3 authenticated", "detail dims=%dx%d", dims[0], dims[1])
	}
}

func TestAuthStatus_PipedCommandUsesDetectedTerminalWidth(t *testing.T) {
	t.Setenv("COLUMNS", "80")
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())

	reg := auth.NewRegistry()
	h1 := auth.NewMockHandler("custom-oauth2-production-alpha")
	h1.SetAuthenticated(&auth.Claims{Email: "developer.user@example.com"})
	require.NoError(t, reg.Register(h1))

	h2 := auth.NewMockHandler("custom-oauth2-production-beta")
	require.NoError(t, reg.Register(h2))

	var stdout, stderr bytes.Buffer
	ioStreams := terminal.NewIOStreams(nil, &stdout, &stderr, false)
	cliParams := &settings.Run{BinaryName: "mycli", NoColor: true}
	w := writer.New(ioStreams, cliParams)
	ctx := writer.WithWriter(auth.WithRegistry(context.Background(), reg), w)

	cmd := CommandStatus(cliParams, ioStreams, "mycli/auth")
	cmd.SetContext(ctx)
	cmd.SetArgs(nil)
	require.NoError(t, cmd.Execute())

	got := stdout.String()
	assert.Contains(t, got, "custom-oauth2-production-alpha")
	assert.Contains(t, got, "custom-oauth2-production-beta")
	assert.Contains(t, got, "authenticated")
	assert.Contains(t, got, "not authenticated")

	// Piped CommandStatus with overlong cluster-scoped sessions under COLUMNS=80
	// triggers the vertical list fallback and preserves full cluster labels and status.
	clusterReg := auth.NewRegistry()
	osMock := auth.NewMockHandler("openshift")
	osMock.CapabilitiesValue = []auth.Capability{auth.CapInstanceHostname}
	osMock.SetAuthenticated(&auth.Claims{Email: "dev@example.com"})
	now := time.Now()
	osMock.ListCachedTokensResult = []*auth.CachedTokenInfo{
		{
			Handler:   "openshift",
			Hostname:  "https://api.prod-us-east-1-cluster.internal.example.com:6443",
			Flow:      auth.FlowInteractive,
			ExpiresAt: now.Add(2 * time.Hour),
			CachedAt:  now,
		},
		{
			Handler:   "openshift",
			Hostname:  "https://api.staging-eu-west-1-cluster.internal.example.com:6443",
			Flow:      auth.FlowInteractive,
			ExpiresAt: now.Add(-1 * time.Hour),
			CachedAt:  now.Add(-2 * time.Hour),
			IsExpired: true,
		},
	}
	require.NoError(t, clusterReg.Register(osMock))

	var clusterOut, clusterErr bytes.Buffer
	clusterIO := terminal.NewIOStreams(nil, &clusterOut, &clusterErr, false)
	clusterCtx := writer.WithWriter(auth.WithRegistry(context.Background(), clusterReg), writer.New(clusterIO, cliParams))
	clusterCmd := CommandStatus(cliParams, clusterIO, "mycli/auth")
	clusterCmd.SetContext(clusterCtx)
	clusterCmd.SetArgs(nil)
	require.NoError(t, clusterCmd.Execute())

	listStr := clusterOut.String()
	assert.Contains(t, listStr, "api.prod-us-east-1-cluster.internal.example.com (active)")
	assert.Contains(t, listStr, "api.staging-eu-west-1-cluster.internal.example.com")
	assert.Contains(t, listStr, "authenticated")
	assert.Contains(t, listStr, "expired")
	assert.NotContains(t, listStr, "---", "overlong cluster fallback must render vertical list, not a table")
	assert.NotContains(t, listStr, `[{"handler":`, "overlong cluster fallback must not dump nested rows as a JSON array")
}
