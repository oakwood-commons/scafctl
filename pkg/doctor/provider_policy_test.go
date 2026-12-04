// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRun_ProviderPolicyDiagnosticCheck(t *testing.T) {
	t.Run("omits provider policy check when no restrictions are configured", func(t *testing.T) {
		isolatedXDG(t)
		results, err := Run(context.Background(), Options{
			Categories: []string{CategoryConfig},
			Offline:    true,
		})
		require.NoError(t, err)
		for _, res := range results {
			assert.NotEqual(t, "provider policy", res.Check)
		}
	})

	t.Run("surfaces active provider restrictions and policy sources as info check", func(t *testing.T) {
		isolatedXDG(t)
		tmpDir := t.TempDir()
		cfgPath := filepath.Join(tmpDir, "config.yaml")
		require.NoError(t, os.WriteFile(cfgPath, []byte(`version: 1
providers:
  allowed:
    - http
    - file
  denied:
    - exec
  allowedCatalogs:
    - official
  allowExternal: false
`), 0o600))

		mgr := config.NewManager(cfgPath)
		cfg, err := mgr.Load()
		require.NoError(t, err)
		ctx := config.WithConfig(context.Background(), cfg)

		results, err := Run(ctx, Options{
			ConfigPath: cfgPath,
			Categories: []string{CategoryConfig},
			Offline:    true,
		})
		require.NoError(t, err)

		var found *CheckResult
		for i := range results {
			if results[i].Check == "provider policy" {
				found = &results[i]
				break
			}
		}
		require.NotNil(t, found, "expected provider policy check in config diagnostics")
		assert.Equal(t, StatusInfo, found.Status)
		assert.Equal(t, CategoryConfig, found.Category)
		assert.Contains(t, found.Message, "denied=[exec]")
		assert.Contains(t, found.Message, "allowed=[http, file]")
		assert.Contains(t, found.Message, "allowedCatalogs=[official]")
		assert.Contains(t, found.Message, "allowExternal=false")
		assert.Contains(t, found.Message, cfgPath)
	})
}
