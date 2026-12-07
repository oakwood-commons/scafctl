// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package auth

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	"charm.land/lipgloss/v2"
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

	doc := buildAuthStatusDetailDocument(handlers, catalogs, registries, true, false, 120)
	assert.Contains(t, doc["summary"], "1/3 authenticated", "expired sessions must not be counted as authenticated")

	for _, width := range []int{80, 120} {
		var out bytes.Buffer
		widthDoc := buildAuthStatusDetailDocument(handlers, catalogs, registries, true, false, width)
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
	narrowDoc := buildAuthStatusDetailDocument(longHandlers, nil, nil, false, false, 80)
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

	// Long status message (e.g. 96-char gcloud ADC re-auth message) at 80 cols
	// stays inside the Auth Status card, wraps cleanly onto continuation lines,
	// and never overflows 80 columns.
	longStatusHandlers := []map[string]any{
		{
			"handler":       "entra",
			"profile":       "work (active)",
			"status":        "authenticated",
			"authenticated": true,
		},
		{
			"handler":       "gcp",
			"profile":       "default",
			"status":        "gcloud ADC credentials expired; run 'gcloud auth application-default login' to re-authenticate",
			"authenticated": false,
		},
	}
	longStatusDoc := buildAuthStatusDetailDocument(longStatusHandlers, nil, nil, false, false, 80)
	cardRendered, cardErr := kvx.RenderCard(longStatusDoc, tui.TableOptions{
		Width:       80,
		NoColor:     true,
		Bordered:    true,
		Schema:      ds,
		ColumnHints: authHandlerColumnHints(false),
	})
	require.NoError(t, cardErr)
	assert.Contains(t, cardRendered, "Auth Status")
	assert.Contains(t, cardRendered, "1/2 authenticated")
	assert.Contains(t, cardRendered, "gcloud ADC credentials expired")
	assert.Contains(t, cardRendered, "application-default login")
	assert.Contains(t, cardRendered, "re-authenticate")
	assert.NotContains(t, cardRendered, "[0]", "must stay inside detail card, not unboxed list")
	for ln := range strings.SplitSeq(strings.TrimRight(cardRendered, "\n"), "\n") {
		assert.LessOrEqual(t, lipgloss.Width(ln), 80, "card line overflows 80 cols: %q", ln)
	}

	// Multiline auth reasons are normalized before width measurement and wrapping
	// so every instruction line stays visible inside the 80-col card without clipping.
	multilineHandlers := []map[string]any{
		{
			"handler":       "gcp",
			"profile":       "default",
			"status":        "gcloud ADC token expired\nrun 'gcloud auth application-default login'\nto refresh credentials",
			"authenticated": false,
		},
	}
	multilineDoc := buildAuthStatusDetailDocument(multilineHandlers, nil, nil, false, false, 80)
	multilineCard, multilineErr := kvx.RenderCard(multilineDoc, tui.TableOptions{
		Width:       80,
		NoColor:     true,
		Bordered:    true,
		Schema:      ds,
		ColumnHints: authHandlerColumnHints(false),
	})
	require.NoError(t, multilineErr)
	assert.Contains(t, multilineCard, "gcloud ADC token expired")
	assert.Contains(t, multilineCard, "application-default")
	assert.Contains(t, multilineCard, "login'")
	assert.Contains(t, multilineCard, "to refresh credentials")
	assert.NotContains(t, multilineCard, `\n`, "multiline reason must not render literal newline escapes")
	for ln := range strings.SplitSeq(strings.TrimRight(multilineCard, "\n"), "\n") {
		assert.LessOrEqual(t, lipgloss.Width(ln), 80, "multiline card line overflows 80 cols: %q", ln)
	}

	// Repeated handler sessions (e.g. multiple openshift clusters) preserve
	// distinguishing profile columns inside the Auth Status card at 80 columns
	// by wrapping long profiles onto continuation rows with zero overflow.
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
	clusterDoc := buildAuthStatusDetailDocument(clusterHandlers, nil, nil, false, true, 80)
	clusterRows, ok := clusterDoc["handlers"].([]map[string]any)
	require.True(t, ok)
	require.GreaterOrEqual(t, len(clusterRows), 2)
	assert.Contains(t, clusterRows[0], "profile", "distinguishing cluster profile must never be dropped")
	clusterCard, clusterCardErr := kvx.RenderCard(clusterDoc, tui.TableOptions{
		Width:       80,
		NoColor:     true,
		Bordered:    true,
		Schema:      ds,
		ColumnHints: authHandlerColumnHints(true),
	})
	require.NoError(t, clusterCardErr)
	assert.Contains(t, clusterCard, "Auth Status")
	assert.Contains(t, clusterCard, "1/2 authenticated")
	assert.Contains(t, clusterCard, "authenticated")
	assert.Contains(t, clusterCard, "expired")
	for ln := range strings.SplitSeq(strings.TrimRight(clusterCard, "\n"), "\n") {
		assert.LessOrEqual(t, lipgloss.Width(ln), 80, "cluster card line overflows 80 cols: %q", ln)
	}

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
	// stays inside the cohesive Auth Status detail card while preserving
	// distinguishing cluster hostnames, statuses, and 80-col width bounds.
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

	cardStr := clusterOut.String()
	assert.Contains(t, cardStr, "Auth Status")
	assert.Contains(t, cardStr, "1/2 authenticated")
	assert.Contains(t, cardStr, "api.prod-us-east-1-cluster.internal.example.com")
	assert.Contains(t, cardStr, "(active)")
	assert.Contains(t, cardStr, "api.staging-eu-west-1-cluster.internal.example.com")
	assert.Contains(t, cardStr, "authenticated")
	assert.Contains(t, cardStr, "expired")
	assert.NotContains(t, cardStr, "[0]", "must stay inside Auth Status card rather than falling back to unboxed list")
	assert.NotContains(t, cardStr, `[{"handler":`, "card must not dump nested rows as a JSON array")
	for ln := range strings.SplitSeq(strings.TrimRight(cardStr, "\n"), "\n") {
		assert.LessOrEqual(t, lipgloss.Width(ln), 80, "piped card line overflows 80 cols: %q", ln)
	}

	// Under COLUMNS=120, piped CommandStatus renders at the full detected 120-col
	// card width rather than letting RenderDetailCard default to 80 cols and clip.
	t.Setenv("COLUMNS", "120")
	var wideOut, wideErr bytes.Buffer
	wideIO := terminal.NewIOStreams(nil, &wideOut, &wideErr, false)
	wideCtx := writer.WithWriter(auth.WithRegistry(context.Background(), clusterReg), writer.New(wideIO, cliParams))
	wideCmd := CommandStatus(cliParams, wideIO, "mycli/auth")
	wideCmd.SetContext(wideCtx)
	wideCmd.SetArgs(nil)
	require.NoError(t, wideCmd.Execute())

	wideStr := wideOut.String()
	assert.Contains(t, wideStr, "api.prod-us-east-1-cluster.internal.example.com (active)")
	assert.Contains(t, wideStr, "api.staging-eu-west-1-cluster.internal.example.com")
	assert.NotContains(t, wideStr, "...", "120-col piped card must not clip columns to an 80-col default")
}
