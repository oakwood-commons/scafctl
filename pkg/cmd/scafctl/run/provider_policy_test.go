// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package run

import (
	"bytes"
	"context"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-logr/logr"
	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/logger"
	"github.com/oakwood-commons/scafctl/pkg/provider/official"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestProviderOptions_Run_EnforcesRuntimeProviderPolicy(t *testing.T) {
	t.Parallel()

	t.Run("blocks denied builtin provider with ConfigError and policy source", func(t *testing.T) {
		t.Parallel()
		var stdout, stderr bytes.Buffer
		ioStreams := terminal.NewIOStreams(nil, &stdout, &stderr, false)
		cliParams := settings.NewCliParams()

		cfg := &config.Config{
			Providers: config.ProvidersPolicyConfig{
				Denied: []string{"static"},
				PolicySources: config.ProvidersPolicySources{
					Denied: "--deny-providers",
				},
			},
		}
		lgr := logr.Discard()
		ctx := logger.WithLogger(context.Background(), &lgr)
		ctx = config.WithConfig(ctx, cfg)
		ctx = writer.WithWriter(ctx, writer.New(ioStreams, cliParams))

		opts := &ProviderOptions{
			BinaryName:   "scafctl",
			IOStreams:    ioStreams,
			CliParams:    cliParams,
			ProviderName: "static",
			DynamicArgs:  []string{"value=hello"},
		}
		opts.Output = "json"

		err := opts.Run(ctx)
		require.Error(t, err)
		assert.Equal(t, exitcode.ConfigError, exitcode.GetCode(err))
		assert.Contains(t, err.Error(), `provider "static" is denied by provider policy (--deny-providers)`)
	})

	t.Run("blocks denied official plugin provider before catalog fetch and allows permitted builtin", func(t *testing.T) {
		t.Parallel()
		var stdout, stderr bytes.Buffer
		ioStreams := terminal.NewIOStreams(nil, &stdout, &stderr, false)
		cliParams := settings.NewCliParams()

		cfg := &config.Config{
			Providers: config.ProvidersPolicyConfig{
				Allowed: []string{"static", "exec"},
				Denied:  []string{"exec"},
				PolicySources: config.ProvidersPolicySources{
					Allowed: "SCAFCTL_PROVIDERS_ALLOWED",
					Denied:  "SCAFCTL_PROVIDERS_DENIED",
				},
			},
		}
		lgr := logr.Discard()
		ctx := logger.WithLogger(context.Background(), &lgr)
		ctx = config.WithConfig(ctx, cfg)
		ctx = official.WithRegistry(ctx, official.NewRegistry())
		ctx = writer.WithWriter(ctx, writer.New(ioStreams, cliParams))

		execOpts := &ProviderOptions{
			BinaryName:   "scafctl",
			IOStreams:    ioStreams,
			CliParams:    cliParams,
			ProviderName: "exec",
			DynamicArgs:  []string{"command=echo blocked"},
		}
		execOpts.Output = "json"

		err := execOpts.Run(ctx)
		require.Error(t, err)
		assert.Equal(t, exitcode.ConfigError, exitcode.GetCode(err))
		assert.Contains(t, err.Error(), "SCAFCTL_PROVIDERS_DENIED")

		staticOpts := &ProviderOptions{
			BinaryName:   "scafctl",
			IOStreams:    ioStreams,
			CliParams:    cliParams,
			ProviderName: "static",
			DynamicArgs:  []string{"value=permitted"},
		}
		staticOpts.Output = "json"
		stdout.Reset()
		require.NoError(t, staticOpts.Run(ctx))
		assert.Contains(t, stdout.String(), "permitted")
	})

	t.Run("propagates provider policy into run provider solution sub-execution", func(t *testing.T) {
		t.Parallel()
		tmpDir := t.TempDir()
		childPath := filepath.Join(tmpDir, "child.yaml")
		childYAML := "apiVersion: scafctl.io/v1\nkind: Solution\nmetadata:\n  name: child\n  version: 1.0.0\nspec:\n  workflow:\n    actions:\n      cmd:\n        provider: exec\n        inputs:\n          command: echo blocked\n"
		require.NoError(t, os.WriteFile(childPath, []byte(childYAML), 0o600))

		var stdout, stderr bytes.Buffer
		ioStreams := terminal.NewIOStreams(nil, &stdout, &stderr, false)
		cliParams := settings.NewCliParams()

		cfg := &config.Config{
			Providers: config.ProvidersPolicyConfig{
				Denied: []string{"exec"},
				PolicySources: config.ProvidersPolicySources{
					Denied: "--deny-providers",
				},
			},
		}
		lgr := logr.Discard()
		ctx := logger.WithLogger(context.Background(), &lgr)
		ctx = config.WithConfig(ctx, cfg)
		ctx = official.WithRegistry(ctx, official.NewRegistry())
		ctx = writer.WithWriter(ctx, writer.New(ioStreams, cliParams))

		solOpts := &ProviderOptions{
			BinaryName:   "scafctl",
			IOStreams:    ioStreams,
			CliParams:    cliParams,
			ProviderName: "solution",
			Capability:   "action",
			DynamicArgs:  []string{"source=" + childPath},
		}
		solOpts.Output = "json"

		err := solOpts.Run(ctx)
		require.Error(t, err)
		assert.Equal(t, exitcode.ConfigError, exitcode.GetCode(err))
		assert.Contains(t, err.Error(), `provider "exec" is denied by provider policy (--deny-providers)`)
	})

	t.Run("preserves disableOfficialProviders in nested solution calls without runtime restrictions", func(t *testing.T) {
		t.Parallel()
		tmpDir := t.TempDir()
		childPath := filepath.Join(tmpDir, "child-official.yaml")
		childYAML := "apiVersion: scafctl.io/v1\nkind: Solution\nmetadata:\n  name: child-official\n  version: 1.0.0\nspec:\n  workflow:\n    actions:\n      cmd:\n        provider: exec\n        inputs:\n          command: echo disabled\n"
		require.NoError(t, os.WriteFile(childPath, []byte(childYAML), 0o600))

		var stdout, stderr bytes.Buffer
		ioStreams := terminal.NewIOStreams(nil, &stdout, &stderr, false)
		cliParams := settings.NewCliParams()

		cfg := &config.Config{
			Settings: config.Settings{
				DisableOfficialProviders: true,
			},
		}
		lgr := logr.Discard()
		ctx := logger.WithLogger(context.Background(), &lgr)
		ctx = config.WithConfig(ctx, cfg)
		ctx = writer.WithWriter(ctx, writer.New(ioStreams, cliParams))

		solOpts := &ProviderOptions{
			BinaryName:   "scafctl",
			IOStreams:    ioStreams,
			CliParams:    cliParams,
			ProviderName: "solution",
			Capability:   "action",
			DynamicArgs:  []string{"source=" + childPath},
		}
		solOpts.Output = "json"

		err := solOpts.Run(ctx)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "exec")
	})
}

func TestMain(m *testing.M) {
	if addr := os.Getenv("SCAFCTL_TEST_PLUGIN_CALLBACK_ADDR"); addr != "" && filepath.Base(os.Args[0]) == "scafctl-plugin-sideeffect" {
		dialer := &net.Dialer{Timeout: time.Second}
		if conn, err := dialer.DialContext(context.Background(), "tcp", addr); err == nil {
			_ = conn.Close()
		}
		os.Exit(1)
	}
	os.Exit(m.Run())
}

func TestProviderOptions_Run_RejectsPluginDirBeforeStartupUnderPolicy(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX executable symlink fixture")
	}

	var lc net.ListenConfig
	ln, err := lc.Listen(context.Background(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() {
		_ = ln.Close()
	})

	var spawned atomic.Bool
	go func() {
		if conn, acceptErr := ln.Accept(); acceptErr == nil {
			spawned.Store(true)
			_ = conn.Close()
		}
	}()

	t.Setenv("SCAFCTL_TEST_PLUGIN_CALLBACK_ADDR", ln.Addr().String())

	exePath, err := os.Executable()
	require.NoError(t, err)

	pluginDir := t.TempDir()
	pluginBin := filepath.Join(pluginDir, "scafctl-plugin-sideeffect")
	require.NoError(t, os.Symlink(exePath, pluginBin))

	var stdout, stderr bytes.Buffer
	ioStreams := terminal.NewIOStreams(nil, &stdout, &stderr, false)
	cliParams := settings.NewCliParams()

	cfg := &config.Config{
		Providers: config.ProvidersPolicyConfig{
			Allowed: []string{"static"},
			PolicySources: config.ProvidersPolicySources{
				Allowed: "--allow-providers",
			},
		},
	}
	lgr := logr.Discard()
	ctx := logger.WithLogger(context.Background(), &lgr)
	ctx = config.WithConfig(ctx, cfg)
	ctx = writer.WithWriter(ctx, writer.New(ioStreams, cliParams))

	opts := &ProviderOptions{
		BinaryName:   "scafctl",
		IOStreams:    ioStreams,
		CliParams:    cliParams,
		ProviderName: "static",
		PluginDirs:   []string{pluginDir},
		DynamicArgs:  []string{"value=hello"},
	}
	opts.Output = "json"

	runErr := opts.Run(ctx)
	require.Error(t, runErr)
	assert.Equal(t, exitcode.ConfigError, exitcode.GetCode(runErr))
	assert.Contains(t, runErr.Error(), "--plugin-dir")
	assert.Contains(t, runErr.Error(), "--allow-providers")
	assert.False(t, spawned.Load(), "directory plugin binary must not be started when policy restrictions are active")

	// Confirm the symlinked helper fixture actually spawns when no restrictions are active.
	// Provider plugin processes get a sanitized environment by default (see
	// plugin-isolation.md), so the fixture's callback address must be granted
	// explicitly, the same way a real deployment would grant it via
	// plugins.env.allow.
	unrestrictedCtx := logger.WithLogger(context.Background(), &lgr)
	unrestrictedCtx = config.WithConfig(unrestrictedCtx, &config.Config{
		Plugins: config.PluginsConfig{Env: config.PluginEnvConfig{Allow: []string{"SCAFCTL_TEST_PLUGIN_CALLBACK_ADDR"}}},
	})
	unrestrictedCtx = writer.WithWriter(unrestrictedCtx, writer.New(ioStreams, cliParams))
	require.NoError(t, opts.Run(unrestrictedCtx))
	assert.Eventually(t, spawned.Load, time.Second, 10*time.Millisecond, "unrestricted --plugin-dir should attempt to start the symlinked plugin fixture")
}
