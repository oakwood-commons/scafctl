// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package config

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	appconfig "github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestGetOptions_ProvidersPolicy(t *testing.T) {
	t.Run("returns default unrestricted policy when providers section is omitted", func(t *testing.T) {
		tmpDir := t.TempDir()
		var stdout, stderr bytes.Buffer
		ioStreams := terminal.NewIOStreams(nil, &stdout, &stderr, false)
		cliParams := settings.NewCliParams()

		opts := &GetOptions{
			IOStreams:  ioStreams,
			CliParams:  cliParams,
			ConfigPath: filepath.Join(tmpDir, "missing.yaml"),
			Key:        "providers",
			hasKeyArg:  true,
		}
		opts.Output = "json"

		ctx := writer.WithWriter(context.Background(), writer.New(ioStreams, cliParams))
		require.NoError(t, opts.Run(ctx))

		var got appconfig.EffectiveProvidersView
		require.NoError(t, json.Unmarshal(stdout.Bytes(), &got))
		assert.Empty(t, got.Allowed)
		assert.Empty(t, got.Denied)
		assert.Empty(t, got.AllowedCatalogs)
		assert.True(t, got.AllowExternal)
	})

	t.Run("reflects ConfigDefaults, config.yaml, env vars, and CLI overrides", func(t *testing.T) {
		tmpDir := t.TempDir()
		cfgPath := filepath.Join(tmpDir, "config.yaml")
		require.NoError(t, os.WriteFile(cfgPath, []byte("version: 1\nproviders:\n  allowedCatalogs:\n    - official\n"), 0o600))

		t.Setenv("MYCLI_PROVIDERS_ALLOW_EXTERNAL", "false")

		mgrOpts := []appconfig.ManagerOption{
			appconfig.WithAppName("mycli"),
			appconfig.WithEnvPrefix("mycli"),
			appconfig.WithBaseConfig([]byte("providers:\n  denied:\n    - exec\n")),
			appconfig.WithCLIProviderPolicy(true, []string{"http", "file"}, false, nil),
		}

		var stdout, stderr bytes.Buffer
		ioStreams := terminal.NewIOStreams(nil, &stdout, &stderr, false)
		cliParams := settings.NewCliParams()
		cliParams.BinaryName = "mycli"

		opts := &GetOptions{
			BinaryName: "mycli",
			IOStreams:  ioStreams,
			CliParams:  cliParams,
			ConfigPath: cfgPath,
			Key:        "providers",
			hasKeyArg:  true,
		}
		opts.Output = "json"

		ctx := writer.WithWriter(context.Background(), writer.New(ioStreams, cliParams))
		ctx = appconfig.WithManagerOptions(ctx, mgrOpts)
		require.NoError(t, opts.Run(ctx))

		var got appconfig.EffectiveProvidersView
		require.NoError(t, json.Unmarshal(stdout.Bytes(), &got))
		assert.Equal(t, []string{"http", "file"}, got.Allowed)
		assert.Equal(t, []string{"exec"}, got.Denied)
		assert.Equal(t, []string{"official"}, got.AllowedCatalogs)
		assert.False(t, got.AllowExternal)
	})
}
