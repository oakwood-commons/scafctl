// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package kube

import (
	"bytes"
	"context"
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/cmd/flags"
	kubelogin "github.com/oakwood-commons/scafctl/pkg/kube/login"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	skvx "github.com/oakwood-commons/scafctl/pkg/terminal/kvx"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRenderLoginAndLogoutResults_KvxRouting(t *testing.T) {
	t.Parallel()

	loginRes := &kubelogin.Result{
		ContextName:    "prod-ctx",
		Server:         "https://api.prod.example.com:6443",
		KubeconfigPath: "/home/dev/.kube/config",
		Handler:        "entra",
		Username:       "dev@example.com",
	}

	t.Run("login quiet emits nothing", func(t *testing.T) {
		t.Parallel()
		var out, errBuf bytes.Buffer
		streams := terminal.NewIOStreams(nil, &out, &errBuf, false)
		w := writer.New(streams, settings.NewCliParams())
		f := &flags.KvxOutputFlags{Output: "quiet", FormatExplicit: true}
		require.NoError(t, renderLoginResult(context.Background(), true, streams, f, w, loginRes))
		assert.Empty(t, out.String())
	})

	t.Run("login expression evaluates CEL over result row", func(t *testing.T) {
		t.Parallel()
		var out, errBuf bytes.Buffer
		streams := terminal.NewIOStreams(nil, &out, &errBuf, false)
		w := writer.New(streams, settings.NewCliParams())
		f := &flags.KvxOutputFlags{Output: "auto", Expression: "_[0].context"}
		require.NoError(t, renderLoginResult(context.Background(), true, streams, f, w, loginRes))
		assert.Equal(t, "prod-ctx\n", out.String())
	})

	t.Run("logout quiet and expression route through kvx", func(t *testing.T) {
		t.Parallel()
		var quietOut, errBuf bytes.Buffer
		quietStreams := terminal.NewIOStreams(nil, &quietOut, &errBuf, false)
		w := writer.New(quietStreams, settings.NewCliParams())
		require.NoError(t, renderLogoutResult(
			context.Background(), true, quietStreams,
			&flags.KvxOutputFlags{Output: "quiet", FormatExplicit: true},
			w, "prod-ctx", &kubelogin.LogoutResult{Removed: true},
		))
		assert.Empty(t, quietOut.String())

		var exprOut bytes.Buffer
		exprStreams := terminal.NewIOStreams(nil, &exprOut, &errBuf, false)
		wExpr := writer.New(exprStreams, settings.NewCliParams())
		require.NoError(t, renderLogoutAllResult(
			context.Background(), true, exprStreams,
			&flags.KvxOutputFlags{Output: "auto", Expression: "size(_)"},
			wExpr, "mycli", &kubelogin.LogoutAllResult{Removed: []string{"a", "b"}},
		))
		assert.Equal(t, "2\n", exprOut.String())
	})
}

func TestKubeLoginAndLogoutDisplaySchemas_SnapshotListAndDetail(t *testing.T) {
	loginRows := []map[string]any{
		{
			"context":          "prod-ctx",
			"server":           "https://api.prod.example.com:6443",
			"kubeconfig":       "/home/dev/.kube/config",
			"authType":         "oidc",
			"handler":          "entra",
			"user":             "dev@example.com",
			"fallback":         false,
			"perClusterTokens": true,
		},
	}
	loginList, err := skvx.Snapshot(loginRows,
		skvx.WithNoColor(true),
		skvx.WithDimensions(90, 24),
		skvx.WithDisplaySchemaJSON(kubeLoginSchemaJSON),
	)
	require.NoError(t, err)
	assert.Contains(t, loginList, "prod-ctx")

	loginDetail, err := skvx.Snapshot(loginRows,
		skvx.WithNoColor(true),
		skvx.WithDimensions(90, 24),
		skvx.WithDisplaySchemaJSON(kubeLoginSchemaJSON),
		skvx.WithExpression("_[0]"),
	)
	require.NoError(t, err)
	assert.Contains(t, loginDetail, "https://api.prod.example.com:6443")
	assert.Contains(t, loginDetail, "dev@example.com")

	logoutRows := []map[string]any{
		{"context": "prod-ctx", "removed": true},
	}
	logoutList, err := skvx.Snapshot(logoutRows,
		skvx.WithNoColor(true),
		skvx.WithDimensions(90, 24),
		skvx.WithDisplaySchemaJSON(kubeLogoutAllSchemaJSON),
	)
	require.NoError(t, err)
	assert.Contains(t, logoutList, "prod-ctx")

	logoutDetail, err := skvx.Snapshot(logoutRows,
		skvx.WithNoColor(true),
		skvx.WithDimensions(90, 24),
		skvx.WithDisplaySchemaJSON(kubeLogoutAllSchemaJSON),
		skvx.WithExpression("_[0]"),
	)
	require.NoError(t, err)
	assert.Contains(t, logoutDetail, "prod-ctx")
}
