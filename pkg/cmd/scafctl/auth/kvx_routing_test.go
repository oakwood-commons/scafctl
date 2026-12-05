// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package auth

import (
	"bytes"
	"context"
	"strings"
	"testing"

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
			kvx.WithColumnarMode(tui.ColumnarModeAlways),
			kvx.WithColumnOrder([]string{"handler", "cluster", "tokenKind", "scope", "expiresIn", "isExpired"}),
			kvx.WithSchemaJSON(authListSchema),
			kvx.WithColumnHints(tokenListColumnHints),
		)
		require.NoError(t, err)
		assert.Contains(t, out.String(), "Handler")
		assert.NotContains(t, out.String(), "[0]", "auth token list must not collapse to KV blocks at 100 columns")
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
		assert.Contains(t, out.String(), "Selector")
		assert.NotContains(t, out.String(), "[0]", "auth alias list must not collapse to KV blocks at 100 columns")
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
			kvx.WithColumnHints(map[string]tui.ColumnHint{
				"status":   {MaxWidth: 8, Priority: 10},
				"category": {MaxWidth: 12, Priority: 8},
				"check":    {MaxWidth: 26, Priority: 9},
				"message":  {MaxWidth: 34, Priority: 7, Flex: true},
			}),
		)
		require.NoError(t, err)
		assert.Contains(t, strings.ToLower(out.String()), "clock skew")
		assert.NotContains(t, out.String(), "[0]", "auth diagnose must not collapse to KV blocks at 100 columns")
	})
}
