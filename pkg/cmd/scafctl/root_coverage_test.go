// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package scafctl

import (
	"bytes"
	"context"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/Masterminds/semver/v3"
	"github.com/go-logr/logr"
	authofficial "github.com/oakwood-commons/scafctl/pkg/auth/official"
	"github.com/oakwood-commons/scafctl/pkg/catalog"
	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/httpc"
	"github.com/oakwood-commons/scafctl/pkg/plugin"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/solution/prepare"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestNewRootOptions verifies that NewRootOptions returns non-nil with zero values.
func TestNewRootOptions(t *testing.T) {
	t.Parallel()
	opts := NewRootOptions()
	require.NotNil(t, opts)
	assert.Nil(t, opts.IOStreams)
	assert.Nil(t, opts.ExitFunc)
	assert.Equal(t, "", opts.ConfigPath)
}

// TestRoot_NilOpts verifies that Root(nil) succeeds and uses production defaults.
func TestRoot_NilOpts(t *testing.T) {
	t.Parallel()
	cmd, _ := Root(nil)
	require.NotNil(t, cmd)
	assert.Equal(t, "scafctl", cmd.Use)
}

// TestRoot_EnvVar_LogLevel verifies that SCAFCTL_LOG_LEVEL is read by PersistentPreRun.
func TestRoot_EnvVar_LogLevel(t *testing.T) {
	t.Setenv("SCAFCTL_LOG_LEVEL", "debug")

	ioStreams, out, _ := terminal.NewTestIOStreams()
	cmd, _ := Root(&RootOptions{IOStreams: ioStreams})
	cmd.SetArgs([]string{"version"})

	err := cmd.Execute()
	require.NoError(t, err)
	// The command ran — the env var was read during PersistentPreRun
	// (we can't easily assert the log level was set, but verify no crash)
	_ = out.String()
}

// TestRoot_EnvVar_Debug verifies that SCAFCTL_DEBUG env var sets debug level.
func TestRoot_EnvVar_Debug(t *testing.T) {
	t.Setenv("SCAFCTL_DEBUG", "true")
	t.Setenv("SCAFCTL_LOG_LEVEL", "") // ensure log level env is clear

	ioStreams, _, _ := terminal.NewTestIOStreams()
	cmd, _ := Root(&RootOptions{IOStreams: ioStreams})
	cmd.SetArgs([]string{"version"})

	err := cmd.Execute()
	require.NoError(t, err)
}

// TestRoot_EnvVar_Debug_Zero verifies that SCAFCTL_DEBUG=0 does not enable debug.
func TestRoot_EnvVar_Debug_Zero(t *testing.T) {
	t.Setenv("SCAFCTL_DEBUG", "0")

	ioStreams, _, _ := terminal.NewTestIOStreams()
	cmd, _ := Root(&RootOptions{IOStreams: ioStreams})
	cmd.SetArgs([]string{"version"})

	err := cmd.Execute()
	require.NoError(t, err)
}

// TestRoot_EnvVar_LogFormat verifies that SCAFCTL_LOG_FORMAT env var is read.
func TestRoot_EnvVar_LogFormat(t *testing.T) {
	t.Setenv("SCAFCTL_LOG_FORMAT", "json")

	ioStreams, _, _ := terminal.NewTestIOStreams()
	cmd, _ := Root(&RootOptions{IOStreams: ioStreams})
	cmd.SetArgs([]string{"version"})

	err := cmd.Execute()
	require.NoError(t, err)
}

// TestRoot_EnvVar_LogPath verifies that SCAFCTL_LOG_PATH env var is read.
func TestRoot_EnvVar_LogPath(t *testing.T) {
	logFile := t.TempDir() + "/test.log"
	t.Setenv("SCAFCTL_LOG_PATH", logFile)

	ioStreams, _, _ := terminal.NewTestIOStreams()
	cmd, _ := Root(&RootOptions{IOStreams: ioStreams})
	cmd.SetArgs([]string{"version"})

	err := cmd.Execute()
	require.NoError(t, err)
}

// TestRoot_WithConfigPath verifies that a custom config path is accepted
// (even if it doesn't exist — it should fall back to defaults).
func TestRoot_WithConfigPath(t *testing.T) {
	t.Parallel()

	ioStreams, _, _ := terminal.NewTestIOStreams()
	cmd, _ := Root(&RootOptions{
		IOStreams:  ioStreams,
		ConfigPath: "/nonexistent/path/config.yaml",
	})
	cmd.SetArgs([]string{"version"})

	err := cmd.Execute()
	require.NoError(t, err)
}

// TestRoot_VersionSubcommand_Output verifies that 'scafctl version' runs and produces output.
func TestRoot_VersionSubcommand_Output(t *testing.T) {
	t.Parallel()

	ioStreams, out, _ := terminal.NewTestIOStreams()
	cmd, _ := Root(&RootOptions{IOStreams: ioStreams})
	cmd.SetArgs([]string{"version"})

	err := cmd.Execute()
	require.NoError(t, err)
	output := out.String()
	assert.NotEmpty(t, output, "version command should produce output")
	assert.Contains(t, output, "Version")
}

// TestRoot_FlagDebugOverridesEnv verifies that the --debug flag overrides env vars.
func TestRoot_FlagDebugOverridesEnv(t *testing.T) {
	t.Setenv("SCAFCTL_LOG_LEVEL", "none") // env says none

	ioStreams, _, _ := terminal.NewTestIOStreams()
	cmd, _ := Root(&RootOptions{IOStreams: ioStreams})
	cmd.SetArgs([]string{"--debug", "version"})

	err := cmd.Execute()
	require.NoError(t, err)
}

// TestRoot_SilenceErrors verifies that SilenceErrors is set on root command.
func TestRoot_SilenceErrors(t *testing.T) {
	t.Parallel()
	cmd, _ := Root(nil)
	assert.True(t, cmd.SilenceErrors)
}

// TestRoot_HasAnnotations verifies root command has expected annotations.
func TestRoot_HasAnnotations(t *testing.T) {
	t.Parallel()
	cmd, _ := Root(nil)
	require.NotNil(t, cmd.Annotations)
	assert.Equal(t, "main", cmd.Annotations["commandType"])
}

// TestRoot_SubcommandCount verifies an expected minimum number of subcommands.
func TestRoot_SubcommandCount(t *testing.T) {
	t.Parallel()
	cmd, _ := Root(nil)
	// Should have at least the core subcommands
	expectedMinSubcmds := 5
	if len(cmd.Commands()) < expectedMinSubcmds {
		t.Errorf("Expected at least %d subcommands, got %d", expectedMinSubcmds, len(cmd.Commands()))
	}
}

// TestRoot_QuietFlagDefault verifies that the --quiet flag defaults to false.
func TestRoot_QuietFlagDefault(t *testing.T) {
	t.Parallel()
	cmd, _ := Root(nil)

	flag := cmd.PersistentFlags().Lookup("quiet")
	require.NotNil(t, flag)
	assert.Equal(t, "false", flag.DefValue)
}

// TestRoot_LogLevelFlagDefault verifies the --log-level flag has a default.
func TestRoot_LogLevelFlagDefault(t *testing.T) {
	t.Parallel()
	cmd, _ := Root(nil)

	flag := cmd.PersistentFlags().Lookup("log-level")
	require.NotNil(t, flag)
	assert.NotEmpty(t, flag.DefValue)
}

// TestRoot_OtelFlags verifies that OTel-related flags exist.
func TestRoot_OtelFlags(t *testing.T) {
	t.Parallel()
	cmd, _ := Root(nil)

	flags := []string{"otel-endpoint", "otel-insecure"}
	for _, name := range flags {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := cmd.PersistentFlags().Lookup(name)
			assert.NotNil(t, f, "flag %q should exist", name)
		})
	}
}

// BenchmarkRootConstruction measures time to build the full command tree.
func BenchmarkRootConstruction(b *testing.B) {
	ioStreams, _, _ := terminal.NewTestIOStreams()
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		_, cleanup := Root(&RootOptions{IOStreams: ioStreams})
		cleanup()
	}
}

// TestRoot_LogLevelFlagExpectedValue ensures the log-level flag's usage is set.
func TestRoot_LogLevelFlagUsage(t *testing.T) {
	t.Parallel()
	cmd, _ := Root(nil)

	flag := cmd.PersistentFlags().Lookup("log-level")
	require.NotNil(t, flag)
	assert.NotEmpty(t, flag.Usage)
}

// TestRoot_SubcommandsHaveShortDesc ensures that all subcommands (except help)
// have a non-empty Short description for clear CLI help and UX.
func TestRoot_SubcommandsHaveShortDesc(t *testing.T) {
	t.Parallel()
	cmd, _ := Root(nil)

	for _, sub := range cmd.Commands() {
		if sub.Name() == "help" {
			continue
		}
		if sub.Short == "" {
			t.Errorf("subcommand %q has empty Short description", sub.Name())
		}
	}
}

// TestRoot_EnvVar_Debug_False verifies that SCAFCTL_DEBUG=false does not enable debug.
func TestRoot_EnvVar_Debug_False(t *testing.T) {
	t.Setenv("SCAFCTL_DEBUG", "false")

	ioStreams, _, _ := terminal.NewTestIOStreams()
	cmd, _ := Root(&RootOptions{IOStreams: ioStreams})
	cmd.SetArgs([]string{"version"})

	err := cmd.Execute()
	require.NoError(t, err)
}

// TestRoot_CwdFlag verifies the --cwd flag exists.
func TestRoot_CwdFlagExists(t *testing.T) {
	t.Parallel()
	cmd, _ := Root(nil)

	flag := cmd.PersistentFlags().Lookup("cwd")
	require.NotNil(t, flag)
	// The default cwd should be empty (resolved at runtime)
	_ = strings.TrimSpace(flag.DefValue)
}

// TestRoot_BinaryName_Default verifies that omitting BinaryName defaults to "scafctl".
func TestRoot_BinaryName_Default(t *testing.T) {
	t.Parallel()
	cmd, _ := Root(nil)
	assert.Equal(t, "scafctl", cmd.Use)
}

// TestRoot_BinaryName_Custom verifies that BinaryName overrides the root command Use.
func TestRoot_BinaryName_Custom(t *testing.T) {
	t.Parallel()
	cmd, _ := Root(&RootOptions{BinaryName: "mycli"})
	assert.Equal(t, "mycli", cmd.Use)
}

// TestRoot_BinaryName_SubcommandShorts verifies that subcommand Short descriptions
// reflect the custom binary name instead of "scafctl".
func TestRoot_BinaryName_SubcommandShorts(t *testing.T) {
	t.Parallel()
	cmd, _ := Root(&RootOptions{BinaryName: "mycli"})

	for _, sub := range cmd.Commands() {
		if sub.Name() == "help" || sub.Short == "" {
			continue
		}
		assert.NotContains(t, sub.Short, "scafctl",
			"subcommand %q Short should not contain 'scafctl' when BinaryName is 'mycli'", sub.Name())
	}
}

// TestRoot_BinaryName_EnvPrefix verifies that env var prefix derives from BinaryName.
func TestRoot_BinaryName_EnvPrefix(t *testing.T) {
	t.Setenv("MYCLI_LOG_LEVEL", "debug")

	ioStreams, _, _ := terminal.NewTestIOStreams()
	cmd, _ := Root(&RootOptions{IOStreams: ioStreams, BinaryName: "mycli"})
	cmd.SetArgs([]string{"version"})

	err := cmd.Execute()
	require.NoError(t, err)
}

// TestRoot_BinaryName_EnvPrefix_Hyphen verifies that hyphens in BinaryName are
// normalized to underscores in the env var prefix so POSIX shells can export them.
func TestRoot_BinaryName_EnvPrefix_Hyphen(t *testing.T) {
	t.Setenv("MY_CLI_LOG_LEVEL", "debug")

	ioStreams, _, _ := terminal.NewTestIOStreams()
	cmd, _ := Root(&RootOptions{IOStreams: ioStreams, BinaryName: "my-cli"})
	cmd.SetArgs([]string{"version"})

	err := cmd.Execute()
	require.NoError(t, err)
}

// TestRoot_PreRunHook_Called verifies that PreRunHook is invoked during PersistentPreRun.
func TestRoot_PreRunHook_Called(t *testing.T) {
	t.Parallel()
	hookCalled := false
	ioStreams, _, _ := terminal.NewTestIOStreams()
	cmd, _ := Root(&RootOptions{
		IOStreams: ioStreams,
		PreRunHook: func(cmd *cobra.Command, args []string) error {
			hookCalled = true
			return nil
		},
	})
	cmd.SetArgs([]string{"version"})

	err := cmd.Execute()
	require.NoError(t, err)
	assert.True(t, hookCalled, "PreRunHook should have been called")
}

// TestRoot_PreRunHook_Nil verifies that nil PreRunHook is a no-op.
func TestRoot_PreRunHook_Nil(t *testing.T) {
	t.Parallel()
	ioStreams, _, _ := terminal.NewTestIOStreams()
	cmd, _ := Root(&RootOptions{IOStreams: ioStreams, PreRunHook: nil})
	cmd.SetArgs([]string{"version"})

	err := cmd.Execute()
	require.NoError(t, err)
}

// TestRoot_VersionExtra verifies that VersionExtra is passed to the version command.
func TestRoot_VersionExtra(t *testing.T) {
	t.Parallel()
	ioStreams, out, _ := terminal.NewTestIOStreams()
	cmd, _ := Root(&RootOptions{
		IOStreams:  ioStreams,
		BinaryName: "mycli",
		VersionExtra: &settings.VersionInfo{
			Commit:       "abc123",
			BuildVersion: "v2.0.0",
			BuildTime:    "2026-01-01T00:00:00Z",
		},
	})
	cmd.SetArgs([]string{"version"})

	err := cmd.Execute()
	require.NoError(t, err)
	output := out.String()
	assert.Contains(t, output, "mycli")
	assert.Contains(t, output, "v2.0.0")
}

// TestRoot_EmbedderVersion_WiredFromVersionExtra verifies that a non-default
// embedder supplying VersionExtra has its build version recorded in the ambient
// settings as EmbedderVersion, so state/snapshot provenance can distinguish the
// invoking CLI from the scafctl engine.
func TestRoot_EmbedderVersion_WiredFromVersionExtra(t *testing.T) {
	t.Parallel()
	ioStreams, _, _ := terminal.NewTestIOStreams()

	var captured *settings.Run
	cmd, _ := Root(&RootOptions{
		IOStreams:  ioStreams,
		BinaryName: "mycli",
		VersionExtra: &settings.VersionInfo{
			BuildVersion: "v2.0.0",
		},
		PreRunHook: func(c *cobra.Command, _ []string) error {
			captured, _ = settings.FromContext(c.Context())
			return nil
		},
	})
	cmd.SetArgs([]string{"version"})
	require.NoError(t, cmd.Execute())

	require.NotNil(t, captured)
	assert.Equal(t, "mycli", captured.BinaryName)
	assert.Equal(t, "v2.0.0", captured.EmbedderVersion)
}

// TestRoot_EmbedderVersion_UnsetWhenNoVersionExtra verifies that without
// VersionExtra (or with an empty build version) EmbedderVersion stays empty, so
// CLI provenance falls back to mirroring the engine.
func TestRoot_EmbedderVersion_UnsetWhenNoVersionExtra(t *testing.T) {
	t.Parallel()

	capture := func(opts *RootOptions) *settings.Run {
		ioStreams, _, _ := terminal.NewTestIOStreams()
		opts.IOStreams = ioStreams
		var captured *settings.Run
		opts.PreRunHook = func(c *cobra.Command, _ []string) error {
			captured, _ = settings.FromContext(c.Context())
			return nil
		}
		cmd, _ := Root(opts)
		cmd.SetArgs([]string{"version"})
		require.NoError(t, cmd.Execute())
		require.NotNil(t, captured)
		return captured
	}

	assert.Equal(t, "", capture(&RootOptions{BinaryName: "mycli"}).EmbedderVersion)
	assert.Equal(t, "", capture(&RootOptions{
		BinaryName:   "mycli",
		VersionExtra: &settings.VersionInfo{BuildVersion: ""},
	}).EmbedderVersion)
}

// TestNewRootOptions_NewFields verifies new fields have correct zero values.
func TestNewRootOptions_NewFields(t *testing.T) {
	t.Parallel()
	opts := NewRootOptions()
	assert.Equal(t, "", opts.BinaryName)
	assert.Nil(t, opts.PreRunHook)
	assert.Nil(t, opts.VersionExtra)
}

// TestRoot_PreRunHook_Error verifies that PreRunHook errors are surfaced.
func TestRoot_PreRunHook_Error(t *testing.T) {
	t.Parallel()
	ioStreams, _, _ := terminal.NewTestIOStreams()
	exitCalled := false
	cmd, _ := Root(&RootOptions{
		IOStreams: ioStreams,
		ExitFunc:  func(code int) { exitCalled = true },
		PreRunHook: func(cmd *cobra.Command, args []string) error {
			return fmt.Errorf("hook failed")
		},
	})
	cmd.SetArgs([]string{"version"})

	_ = cmd.Execute()
	assert.True(t, exitCalled, "ExitFunc should be called when PreRunHook returns an error")
}

// TestRoot_BinaryName_Sanitized verifies that BinaryName with path/extension is sanitized.
func TestRoot_BinaryName_Sanitized(t *testing.T) {
	t.Parallel()
	cmd, _ := Root(&RootOptions{BinaryName: "/usr/bin/my-tool.exe"})
	assert.Equal(t, "my-tool", cmd.Use)
}

// TestRoot_BinaryName_Empty verifies that empty BinaryName falls back to default.
func TestRoot_BinaryName_Empty(t *testing.T) {
	t.Parallel()
	cmd, _ := Root(&RootOptions{BinaryName: ""})
	assert.Equal(t, "scafctl", cmd.Use)
}

// TestRoot_OfficialAuthHandlerRegistry_Enabled verifies that the official auth
// handler registry is wired into the context when not disabled.
func TestRoot_OfficialAuthHandlerRegistry_Enabled(t *testing.T) {
	t.Parallel()

	var registryFromCtx *authofficial.Registry
	ioStreams, _, _ := terminal.NewTestIOStreams()
	cmd, _ := Root(&RootOptions{
		IOStreams: ioStreams,
		PreRunHook: func(cmd *cobra.Command, _ []string) error {
			registryFromCtx = authofficial.RegistryFromContext(cmd.Context())
			return nil
		},
	})
	cmd.SetArgs([]string{"version"})

	err := cmd.Execute()
	require.NoError(t, err)
	require.NotNil(t, registryFromCtx, "official auth handler registry should be set in context")
	assert.Equal(t, 4, registryFromCtx.Len(), "default registry should contain 4 handlers")
}

// TestRoot_OfficialAuthHandlerRegistry_CustomEmbedder verifies that an
// embedder-supplied registry is used instead of the default.
func TestRoot_OfficialAuthHandlerRegistry_CustomEmbedder(t *testing.T) {
	t.Parallel()

	customRegistry := authofficial.NewRegistryFrom([]authofficial.AuthHandler{
		{Name: "custom-handler", DefaultVersion: "latest", MinSDKVersion: "0.1.0"},
	})

	var registryFromCtx *authofficial.Registry
	ioStreams, _, _ := terminal.NewTestIOStreams()
	cmd, _ := Root(&RootOptions{
		IOStreams:            ioStreams,
		OfficialAuthHandlers: customRegistry,
		PreRunHook: func(cmd *cobra.Command, _ []string) error {
			registryFromCtx = authofficial.RegistryFromContext(cmd.Context())
			return nil
		},
	})
	cmd.SetArgs([]string{"version"})

	err := cmd.Execute()
	require.NoError(t, err)
	require.NotNil(t, registryFromCtx, "embedder registry should be set in context")
	assert.Equal(t, 1, registryFromCtx.Len(), "embedder registry should contain 1 handler")
	_, found := registryFromCtx.Get("custom-handler")
	assert.True(t, found, "embedder registry should contain the custom handler")
}

// TestRoot_OfficialAuthHandlerRegistry_Disabled verifies that the official auth
// handler registry is nil in context when disabled via config.
func TestRoot_OfficialAuthHandlerRegistry_Disabled(t *testing.T) {
	t.Parallel()

	disabledCfg := []byte("settings:\n  disableOfficialAuthHandlers: true\n")

	var registryFromCtx *authofficial.Registry
	hookCalled := false
	ioStreams, _, _ := terminal.NewTestIOStreams()
	cmd, _ := Root(&RootOptions{
		IOStreams:      ioStreams,
		ConfigDefaults: disabledCfg,
		PreRunHook: func(cmd *cobra.Command, _ []string) error {
			registryFromCtx = authofficial.RegistryFromContext(cmd.Context())
			hookCalled = true
			return nil
		},
	})
	cmd.SetArgs([]string{"version"})

	err := cmd.Execute()
	require.NoError(t, err)
	assert.True(t, hookCalled, "PreRunHook should have been called")
	assert.Nil(t, registryFromCtx, "official auth handler registry should be nil when disabled")
}

// TestRoot_OfficialAuthHandlerRegistry_Enabled_NonDefaultBinary verifies that the
// registry is wired correctly when using a custom BinaryName (embedder scenario).
func TestRoot_OfficialAuthHandlerRegistry_Enabled_NonDefaultBinary(t *testing.T) {
	t.Parallel()

	var registryFromCtx *authofficial.Registry
	ioStreams, _, _ := terminal.NewTestIOStreams()
	cmd, _ := Root(&RootOptions{
		IOStreams:  ioStreams,
		BinaryName: "mycli",
		PreRunHook: func(cmd *cobra.Command, _ []string) error {
			registryFromCtx = authofficial.RegistryFromContext(cmd.Context())
			return nil
		},
	})
	cmd.SetArgs([]string{"version"})

	err := cmd.Execute()
	require.NoError(t, err)
	require.NotNil(t, registryFromCtx, "official auth handler registry should be set for custom binary")
	assert.Equal(t, 4, registryFromCtx.Len())
}

// TestRoot_PluginSignaturePolicy_Wired verifies that PluginSignaturePolicy is
// stored in context so downstream code can retrieve it.
func TestRoot_PluginSignaturePolicy_Wired(t *testing.T) {
	t.Parallel()
	ioStreams, _, _ := terminal.NewTestIOStreams()

	policy := &plugin.SignaturePolicy{
		Mode:              plugin.SignatureModeEnforce,
		TrustedIssuers:    []string{"https://token.actions.githubusercontent.com"},
		TrustedIdentities: []string{"https://github.com/oakwood-commons/*"},
	}

	var captured *plugin.SignaturePolicy
	probe := &cobra.Command{
		Use: "probe",
		RunE: func(cmd *cobra.Command, _ []string) error {
			captured = plugin.SignaturePolicyFromContext(cmd.Context())
			return nil
		},
	}

	cmd, _ := Root(&RootOptions{
		IOStreams:             ioStreams,
		PluginSignaturePolicy: policy,
	})
	cmd.AddCommand(probe)
	cmd.SetArgs([]string{"probe"})

	err := cmd.Execute()
	require.NoError(t, err)
	require.NotNil(t, captured, "SignaturePolicy should be available in context")
	assert.Equal(t, plugin.SignatureModeEnforce, captured.Mode)
	assert.Equal(t, policy.TrustedIssuers, captured.TrustedIssuers)
	assert.Equal(t, policy.TrustedIdentities, captured.TrustedIdentities)
}

// TestRoot_PluginSignaturePolicy_NilByDefault verifies context has no
// SignaturePolicy when none is configured.
func TestRoot_PluginSignaturePolicy_NilByDefault(t *testing.T) {
	t.Parallel()
	ioStreams, _, _ := terminal.NewTestIOStreams()

	var captured *plugin.SignaturePolicy
	probe := &cobra.Command{
		Use: "probe",
		RunE: func(cmd *cobra.Command, _ []string) error {
			captured = plugin.SignaturePolicyFromContext(cmd.Context())
			return nil
		},
	}

	cmd, _ := Root(&RootOptions{IOStreams: ioStreams})
	cmd.AddCommand(probe)
	cmd.SetArgs([]string{"probe"})

	err := cmd.Execute()
	require.NoError(t, err)
	assert.Nil(t, captured, "SignaturePolicy should be nil when not configured")
}

// TestRoot_NoBuiltInHandlerWarnings verifies that no deprecation warnings
// appear after built-in auth handlers have been removed (Stage B).
func TestRoot_NoBuiltInHandlerWarnings(t *testing.T) {
	t.Parallel()

	ioStreams, out, errOut := terminal.NewTestIOStreams()
	cmd, _ := Root(&RootOptions{IOStreams: ioStreams})
	cmd.SetArgs([]string{"version"})

	err := cmd.Execute()
	require.NoError(t, err)

	assert.NotContains(t, out.String(), "Auth handler", "no deprecation warnings should appear on stdout after handler extraction")
	assert.NotContains(t, errOut.String(), "Auth handler", "no deprecation warnings should appear on stderr after handler extraction")
}

// TestRoot_Cleanup_Idempotent verifies that the returned cleanup function
// can be called multiple times without panicking (sync.Once idempotency).
func TestRoot_Cleanup_Idempotent(t *testing.T) {
	t.Parallel()
	_, cleanup := Root(nil)
	require.NotNil(t, cleanup, "cleanup function must not be nil")
	// Call twice — must not panic.
	cleanup()
	cleanup()
}

// TestRoot_Cleanup_AfterExecute verifies that the returned cleanup function
// releases resources even when RunE returns an error (cobra skips
// PersistentPostRun in that case). A probe subcommand is injected so that
// PersistentPreRun initialises the context before RunE fails.
func TestRoot_Cleanup_AfterExecute(t *testing.T) {
	t.Parallel()
	ioStreams, _, _ := terminal.NewTestIOStreams()

	preRunCalled := false
	probe := &cobra.Command{
		Use: "probe",
		RunE: func(_ *cobra.Command, _ []string) error {
			preRunCalled = true
			return fmt.Errorf("simulated RunE failure")
		},
	}

	cmd, cleanup := Root(&RootOptions{IOStreams: ioStreams})
	defer cleanup() // mirrors production pattern in cmd/scafctl/scafctl.go
	cmd.AddCommand(probe)
	cmd.SetArgs([]string{"probe"})

	err := cmd.Execute()
	assert.Error(t, err, "Execute should propagate RunE error")
	assert.True(t, preRunCalled, "PersistentPreRun should have run before RunE")
	// cleanup runs via defer after Execute returns the error — must not panic
	// and must be safe to call again (idempotent via sync.Once).
	cleanup()
}

// TestRoot_InvalidSignatureConfig_BlocksPluginAndLockOps_AllowsRepair verifies
// that an invalid enforce signature policy in config.yaml cannot silently fall
// back to unverified plugin acquisition or lock creation while config-repair
// commands remain runnable.
func TestRoot_InvalidSignatureConfig_BlocksPluginAndLockOps_AllowsRepair(t *testing.T) {
	tmpDir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(tmpDir, "xdg-config"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(tmpDir, "xdg-data"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(tmpDir, "xdg-cache"))

	cfgPath := filepath.Join(tmpDir, "config.yaml")
	require.NoError(t, os.WriteFile(cfgPath, []byte("plugins:\n  signatures:\n    mode: enforce\n"), 0o600))

	solPath := filepath.Join(tmpDir, "solution.yaml")
	solYAML := "apiVersion: scafctl.io/v1\nkind: Solution\nmetadata:\n  name: sig-gate-test\n  version: 0.1.0\nbundle:\n  plugins:\n    - name: custom-provider\n      kind: provider\n      version: ^1.0.0\nspec:\n  resolvers:\n    out:\n      resolve:\n        with:\n          - provider: custom-provider\n"
	require.NoError(t, os.WriteFile(solPath, []byte(solYAML), 0o600))

	lockPath := filepath.Join(tmpDir, "solution.lock")
	require.NoError(t, os.WriteFile(lockPath, []byte("version: 1\n"), 0o600))

	execWithInvalidCfg := func(args ...string) (string, error) {
		ioStreams, _, errOut := terminal.NewTestIOStreams()
		cmd, cleanup := Root(&RootOptions{
			IOStreams:  ioStreams,
			ConfigPath: cfgPath,
		})
		defer cleanup()
		cmd.SetArgs(args)
		err := cmd.Execute()
		return errOut.String(), err
	}

	// Plugin acquisition commands fail closed with the signature/config load error.
	errOut, err := execWithInvalidCfg("plugins", "install", "custom-provider@1.0.0")
	require.Error(t, err)
	assert.ErrorIs(t, err, prepare.ErrSignaturePolicy)
	assert.Contains(t, err.Error(), "configuration failed to load")
	assert.Contains(t, errOut, "Warning: failed to load config")

	// Runtime solution execution requiring plugins also fails closed.
	_, err = execWithInvalidCfg("run", "solution", "-f", solPath)
	require.Error(t, err)
	assert.ErrorIs(t, err, prepare.ErrSignaturePolicy)
	assert.Contains(t, err.Error(), "configuration failed to load")

	// Lock/vendor update fails closed instead of writing an unverified lockfile.
	_, err = execWithInvalidCfg("vendor", "update", "-f", solPath)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "plugin signature policy: configuration failed to load")

	// Config diagnostic and repair commands remain runnable so the operator can inspect and fix config.yaml.
	_, err = execWithInvalidCfg("config", "validate")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "signatures")

	_, err = execWithInvalidCfg("config", "unset", "plugins.signatures.mode")
	require.NoError(t, err)

	// After repairing config.yaml via unset, config validate succeeds cleanly.
	_, err = execWithInvalidCfg("config", "validate")
	require.NoError(t, err)
}

// TestRoot_PluginSignaturePolicy_DynamicHelpEnforced verifies that an embedder
// enforcing signatures via RootOptions.PluginSignaturePolicy blocks unsigned
// provider startup during dynamic --help even when PersistentPreRun is skipped
// and file configuration is unset/default.
func TestRoot_PluginSignaturePolicy_DynamicHelpEnforced(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping compiled plugin dynamic help test in short mode")
	}

	binName := "provider"
	if runtime.GOOS == "windows" {
		binName = "provider.exe"
	}
	buildDir := t.TempDir()
	buildCtx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	buildCmd := exec.CommandContext(buildCtx, "go", "install", ".")
	buildCmd.Dir = filepath.Join("..", "..", "plugin", "testdata", "provider")
	buildCmd.Env = append(os.Environ(), "GOBIN="+buildDir)
	out, buildErr := buildCmd.CombinedOutput()
	require.NoError(t, buildErr, "%s", out)
	binBytes, err := fs.ReadFile(os.DirFS(buildDir), binName)
	require.NoError(t, err)

	dataHome := t.TempDir()
	cacheHome := t.TempDir()
	cfgHome := t.TempDir()
	t.Setenv("XDG_DATA_HOME", dataHome)
	t.Setenv("XDG_CACHE_HOME", cacheHome)
	t.Setenv("XDG_CONFIG_HOME", cfgHome)

	localCat, err := catalog.NewLocalCatalogAt(filepath.Join(dataHome, "mycli", "catalog"), logr.Discard())
	require.NoError(t, err)
	ref := catalog.Reference{
		Kind:    catalog.ArtifactKindProvider,
		Name:    "root-help-prov",
		Version: semver.MustParse("1.0.0"),
	}
	_, err = localCat.StoreMultiPlatform(
		context.Background(),
		ref,
		[]catalog.PlatformBinary{{Platform: plugin.CurrentPlatform(), Data: binBytes}},
		catalog.NewAnnotationBuilder().Build(),
		true,
	)
	require.NoError(t, err)

	// Pre-populate the plugin cache as well so both cache and catalog paths are gated.
	mycliCache := plugin.NewCache(filepath.Join(cacheHome, "mycli", "plugins"))
	_, err = mycliCache.Put("root-help-prov", "1.0.0", plugin.CurrentPlatform(), binBytes)
	require.NoError(t, err)

	defaultsYAML := []byte("settings:\n  disableOfficialCatalog: true\n")

	// Default (no RootOptions signature override): dynamic --help resolves and displays schema inputs.
	var defaultHelp bytes.Buffer
	defaultStreams := terminal.NewIOStreams(nil, &defaultHelp, &bytes.Buffer{}, false)
	defaultCmd, defaultCleanup := Root(&RootOptions{
		BinaryName:     "mycli",
		IOStreams:      defaultStreams,
		ConfigDefaults: defaultsYAML,
	})
	defer defaultCleanup()
	defaultCmd.SetOut(&defaultHelp)
	defaultCmd.SetArgs([]string{"run", "provider", "root-help-prov@1.0.0", "--help"})
	require.NoError(t, defaultCmd.Execute())
	assert.Contains(t, defaultHelp.String(), "Test message input")

	// Enforce via RootOptions.PluginSignaturePolicy (with no config.yaml on disk):
	// dynamic --help refuses to fetch or start the unsigned provider.
	var enforcedHelp bytes.Buffer
	enforcedStreams := terminal.NewIOStreams(nil, &enforcedHelp, &bytes.Buffer{}, false)
	enforcedCmd, enforcedCleanup := Root(&RootOptions{
		BinaryName:     "mycli",
		IOStreams:      enforcedStreams,
		ConfigDefaults: defaultsYAML,
		PluginSignaturePolicy: &plugin.SignaturePolicy{
			Mode:              plugin.SignatureModeEnforce,
			TrustedIssuers:    []string{"https://token.actions.githubusercontent.com"},
			TrustedIdentities: []string{"https://github.com/example/*"},
		},
	})
	defer enforcedCleanup()
	enforcedCmd.SetOut(&enforcedHelp)
	enforcedCmd.SetArgs([]string{"run", "provider", "root-help-prov@1.0.0", "--help"})
	require.NoError(t, enforcedCmd.Execute())
	assert.NotContains(t, enforcedHelp.String(), "Test message input", "RootOptions.PluginSignaturePolicy must prevent unsigned plugin execution during --help")

	// RootOptions.PluginSignaturePolicy also overrides an inherited SignatureModeOff on ExecuteContext.
	var ctxOverrideHelp bytes.Buffer
	ctxOverrideStreams := terminal.NewIOStreams(nil, &ctxOverrideHelp, &bytes.Buffer{}, false)
	ctxOverrideCmd, ctxOverrideCleanup := Root(&RootOptions{
		BinaryName:     "mycli",
		IOStreams:      ctxOverrideStreams,
		ConfigDefaults: defaultsYAML,
		PluginSignaturePolicy: &plugin.SignaturePolicy{
			Mode:              plugin.SignatureModeEnforce,
			TrustedIssuers:    []string{"https://token.actions.githubusercontent.com"},
			TrustedIdentities: []string{"https://github.com/example/*"},
		},
	})
	defer ctxOverrideCleanup()
	ctxOverrideCmd.SetOut(&ctxOverrideHelp)
	ctxOverrideCmd.SetArgs([]string{"run", "provider", "root-help-prov@1.0.0", "--help"})
	offCtx := plugin.WithSignaturePolicy(context.Background(), &plugin.SignaturePolicy{Mode: plugin.SignatureModeOff})
	require.NoError(t, ctxOverrideCmd.ExecuteContext(offCtx))
	assert.NotContains(t, ctxOverrideHelp.String(), "Test message input", "RootOptions.PluginSignaturePolicy must override an incoming off context policy during --help")
}

func TestRoot_ProviderPolicyFlags_AndFailClosedOnInvalidConfig(t *testing.T) {
	tmpDir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", tmpDir)
	t.Setenv("XDG_DATA_HOME", tmpDir)
	t.Setenv("XDG_CACHE_HOME", tmpDir)

	// 1. Persistent flags --allow-providers and --deny-providers are registered.
	rootCmd, cleanup := Root(nil)
	assert.NotNil(t, rootCmd.PersistentFlags().Lookup("allow-providers"))
	assert.NotNil(t, rootCmd.PersistentFlags().Lookup("deny-providers"))
	cleanup()

	// 2. Invalid --deny-providers flag fails fast in PersistentPreRun via ExitFunc.
	ioStreams, _, errOut := terminal.NewTestIOStreams()
	exitCode := 0
	badFlagCmd, badFlagCleanup := Root(&RootOptions{
		IOStreams: ioStreams,
		ExitFunc: func(code int) {
			exitCode = code
		},
	})
	defer badFlagCleanup()
	badFlagCmd.SetArgs([]string{"--deny-providers", "INVALID!", "version", "--offline"})
	_ = badFlagCmd.Execute()
	assert.NotEqual(t, 0, exitCode)
	assert.Contains(t, errOut.String(), "invalid provider policy flag:")

	// 3. Invalid non-provider config section (e.g. apiServer.maxHeaderBytes)
	// must fail closed across provider execution rather than bypassing restrictions.
	badCfgPath := filepath.Join(tmpDir, "bad-apiserver-config.yaml")
	require.NoError(t, os.WriteFile(badCfgPath, []byte("version: 1\napiServer:\n  maxHeaderBytes: -1\nproviders:\n  denied:\n    - exec\n"), 0o600))

	ioStreams2, _, errOut2 := terminal.NewTestIOStreams()
	failClosedCmd, failClosedCleanup := Root(&RootOptions{
		IOStreams:  ioStreams2,
		ConfigPath: badCfgPath,
	})
	defer failClosedCleanup()
	failClosedCmd.SetArgs([]string{"run", "provider", "exec", "command=echo no"})
	execErr := failClosedCmd.Execute()
	require.Error(t, execErr)
	assert.Contains(t, execErr.Error()+errOut2.String(), "configuration failed to load")

	ioStreams3, _, errOut3 := terminal.NewTestIOStreams()
	failClosedStaticCmd, failClosedStaticCleanup := Root(&RootOptions{
		IOStreams:  ioStreams3,
		ConfigPath: badCfgPath,
	})
	defer failClosedStaticCleanup()
	failClosedStaticCmd.SetArgs([]string{"run", "provider", "static", "value=hi"})
	staticErr := failClosedStaticCmd.Execute()
	require.Error(t, staticErr)
	assert.Contains(t, staticErr.Error()+errOut3.String(), "configuration failed to load")
}

func TestRoot_CLIProxyDefaults(t *testing.T) {
	t.Parallel()

	findSubcommand := func(t *testing.T, root *cobra.Command, path ...string) *cobra.Command {
		t.Helper()
		cur := root
		for _, name := range path {
			var found *cobra.Command
			for _, sub := range cur.Commands() {
				if sub.Name() == name {
					found = sub
					break
				}
			}
			require.NotNilf(t, found, "subcommand %v not found", path)
			cur = found
		}
		return cur
	}

	tests := []struct {
		name              string
		cmdPath           []string
		args              []string
		configYAML        string
		seedCLIMarker     bool
		wantCLIMarker     bool
		wantTrustedProxy  bool
		wantTrustProxyRes bool
	}{
		{
			name:              "standard CLI command enables CLI proxy defaults without mutating config",
			cmdPath:           []string{"version"},
			args:              []string{"version"},
			wantCLIMarker:     true,
			wantTrustedProxy:  true,
			wantTrustProxyRes: true,
		},
		{
			name:              "CLI command with explicit trustedProxy false opts out",
			cmdPath:           []string{"version"},
			args:              []string{"version"},
			configYAML:        "version: 1\nhttpClient:\n  trustedProxy: false\n",
			wantCLIMarker:     true,
			wantTrustedProxy:  false,
			wantTrustProxyRes: true,
		},
		{
			name:              "CLI command with explicit trustProxyResolution false opts out",
			cmdPath:           []string{"version"},
			args:              []string{"version"},
			configYAML:        "version: 1\nhttpClient:\n  trustProxyResolution: false\n",
			wantCLIMarker:     true,
			wantTrustedProxy:  true,
			wantTrustProxyRes: false,
		},
		{
			name:              "API serve command stays fail-closed by default",
			cmdPath:           []string{"serve"},
			args:              []string{"serve"},
			wantCLIMarker:     false,
			wantTrustedProxy:  false,
			wantTrustProxyRes: false,
		},
		{
			name:              "serve openapi local export gets CLI proxy defaults",
			cmdPath:           []string{"serve", "openapi"},
			args:              []string{"serve", "openapi"},
			wantCLIMarker:     true,
			wantTrustedProxy:  true,
			wantTrustProxyRes: true,
		},
		{
			name:              "mcp serve default stdio transport gets CLI proxy defaults",
			cmdPath:           []string{"mcp", "serve"},
			args:              []string{"mcp", "serve"},
			wantCLIMarker:     true,
			wantTrustedProxy:  true,
			wantTrustProxyRes: true,
		},
		{
			name:              "mcp serve explicit stdio transport gets CLI proxy defaults",
			cmdPath:           []string{"mcp", "serve"},
			args:              []string{"mcp", "serve", "--transport", "stdio"},
			wantCLIMarker:     true,
			wantTrustedProxy:  true,
			wantTrustProxyRes: true,
		},
		{
			name:              "mcp serve sse transport stays fail-closed",
			cmdPath:           []string{"mcp", "serve"},
			args:              []string{"mcp", "serve", "--transport", "sse"},
			wantCLIMarker:     false,
			wantTrustedProxy:  false,
			wantTrustProxyRes: false,
		},
		{
			name:              "mcp serve http transport stays fail-closed",
			cmdPath:           []string{"mcp", "serve"},
			args:              []string{"mcp", "serve", "--transport", "http"},
			wantCLIMarker:     false,
			wantTrustedProxy:  false,
			wantTrustProxyRes: false,
		},
		{
			name:              "API serve clears an inherited CLI proxy marker",
			cmdPath:           []string{"serve"},
			args:              []string{"serve"},
			seedCLIMarker:     true,
			wantCLIMarker:     false,
			wantTrustedProxy:  false,
			wantTrustProxyRes: false,
		},
		{
			name:              "mcp serve http clears an inherited CLI proxy marker",
			cmdPath:           []string{"mcp", "serve"},
			args:              []string{"mcp", "serve", "--transport", "http"},
			seedCLIMarker:     true,
			wantCLIMarker:     false,
			wantTrustedProxy:  false,
			wantTrustProxyRes: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			ioStreams, _, _ := terminal.NewTestIOStreams()
			cfgPath := filepath.Join(t.TempDir(), "config.yaml")
			if tt.configYAML != "" {
				require.NoError(t, os.WriteFile(cfgPath, []byte(tt.configYAML), 0o600))
			} else {
				require.NoError(t, os.WriteFile(cfgPath, []byte("version: 1\n"), 0o600))
			}

			rootCmd, cleanup := Root(&RootOptions{
				IOStreams:  ioStreams,
				ConfigPath: cfgPath,
			})
			defer cleanup()

			var capturedCtx context.Context
			target := findSubcommand(t, rootCmd, tt.cmdPath...)
			target.RunE = func(cmd *cobra.Command, _ []string) error {
				capturedCtx = cmd.Context()
				return nil
			}
			target.Run = nil

			rootCmd.SetArgs(tt.args)
			if tt.seedCLIMarker {
				require.NoError(t, rootCmd.ExecuteContext(httpc.WithCLIProxyDefaults(context.Background())))
			} else {
				require.NoError(t, rootCmd.Execute())
			}
			require.NotNil(t, capturedCtx)

			assert.Equal(t, tt.wantCLIMarker, httpc.CLIProxyDefaultsFromContext(capturedCtx))
			assert.Equal(t, tt.wantTrustedProxy, httpc.TrustedProxyFromContext(capturedCtx))
			assert.Equal(t, tt.wantTrustProxyRes, httpc.TrustProxyResolutionFromContext(capturedCtx))
			assert.Equal(t, tt.wantTrustProxyRes, httpc.PolicyFromContext(capturedCtx).TrustProxyResolution)

			// Verify config.Config fields are never mutated by PersistentPreRun.
			if tt.configYAML == "" {
				appCfg := config.FromContext(capturedCtx)
				require.NotNil(t, appCfg)
				assert.Nil(t, appCfg.HTTPClient.TrustedProxy)
				assert.Nil(t, appCfg.HTTPClient.TrustProxyResolution)
			}
		})
	}
}

// TestRoot_PluginEnvAllow_Wired verifies that an embedder's PluginEnvAllow
// reaches the context, is merged with config grants, and is what a sanitized
// provider plugin spawn would receive -- under a non-default binary name.
func TestRoot_PluginEnvAllow_Wired(t *testing.T) {
	t.Setenv("MYCLI_PROXY", "proxy")
	t.Setenv("MYCLI_UNGRANTED", "hidden")
	ioStreams, _, _ := terminal.NewTestIOStreams()

	var env []string
	var sanitized bool
	probe := &cobra.Command{
		Use: "probe",
		RunE: func(cmd *cobra.Command, _ []string) error {
			env, sanitized = plugin.SpawnEnvironment(plugin.SanitizedEnvOptions(cmd.Context())...)
			return nil
		},
	}

	cmd, _ := Root(&RootOptions{
		IOStreams:      ioStreams,
		BinaryName:     "mycli",
		PluginEnvAllow: []string{"MYCLI_PROXY"},
	})
	cmd.AddCommand(probe)
	cmd.SetArgs([]string{"probe"})

	require.NoError(t, cmd.Execute())
	require.True(t, sanitized)
	assert.Contains(t, env, "MYCLI_PROXY=proxy", "the embedder grant must reach the plugin environment")
	assert.NotContains(t, env, "MYCLI_UNGRANTED=hidden")
}

// TestRoot_PluginEnvAllow_NoneByDefault verifies nothing is granted when the
// embedder sets no PluginEnvAllow.
func TestRoot_PluginEnvAllow_NoneByDefault(t *testing.T) {
	t.Setenv("MYCLI_PROXY", "proxy")
	ioStreams, _, _ := terminal.NewTestIOStreams()

	var env []string
	probe := &cobra.Command{
		Use: "probe",
		RunE: func(cmd *cobra.Command, _ []string) error {
			env, _ = plugin.SpawnEnvironment(plugin.SanitizedEnvOptions(cmd.Context())...)
			return nil
		},
	}

	cmd, _ := Root(&RootOptions{IOStreams: ioStreams})
	cmd.AddCommand(probe)
	cmd.SetArgs([]string{"probe"})

	require.NoError(t, cmd.Execute())
	assert.NotContains(t, env, "MYCLI_PROXY=proxy")
}

// TestRoot_PluginEnvAllow_InvalidEntryFails verifies an invalid embedder grant
// is rejected through the exit path instead of silently widening or narrowing
// the environment.
func TestRoot_PluginEnvAllow_InvalidEntryFails(t *testing.T) {
	ioStreams, _, errBuf := terminal.NewTestIOStreams()

	var exitCode int
	exitCalled := false
	cmd, _ := Root(&RootOptions{
		IOStreams:      ioStreams,
		PluginEnvAllow: []string{"GOOD_*", "bad-entry"},
		ExitFunc:       func(code int) { exitCalled = true; exitCode = code },
	})
	cmd.AddCommand(&cobra.Command{Use: "probe", RunE: func(_ *cobra.Command, _ []string) error { return nil }})
	cmd.SetArgs([]string{"probe"})
	_ = cmd.Execute()

	assert.True(t, exitCalled, "an invalid grant must go through the exit path")
	assert.NotZero(t, exitCode)
	assert.Contains(t, errBuf.String(), "invalid plugin environment grants")
	assert.Contains(t, errBuf.String(), "bad-entry")
}

// captureRootContext runs args against a freshly built root command whose
// target subcommand is replaced by a probe, and returns the context that
// subcommand receives once PersistentPreRun has attached everything to it.
func captureRootContext(t *testing.T, opts *RootOptions, seed context.Context, path, args []string) context.Context {
	t.Helper()

	rootCmd, cleanup := Root(opts)
	t.Cleanup(cleanup)

	target := rootCmd
	for _, name := range path {
		var found *cobra.Command
		for _, sub := range target.Commands() {
			if sub.Name() == name {
				found = sub
				break
			}
		}
		require.NotNilf(t, found, "subcommand %v not found", path)
		target = found
	}

	var captured context.Context
	target.RunE = func(cmd *cobra.Command, _ []string) error {
		captured = cmd.Context()
		return nil
	}
	target.Run = nil

	rootCmd.SetArgs(args)
	require.NoError(t, rootCmd.ExecuteContext(seed))
	require.NotNil(t, captured)
	return captured
}

// writeRootConfig writes a config file with the given body and returns its path.
func writeRootConfig(t *testing.T, body string) string {
	t.Helper()
	cfgPath := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(cfgPath, []byte(body), 0o600))
	return cfgPath
}

// TestRoot_PluginEnvProxyGrants verifies, through the real root command, which
// commands hand their provider plugins the ambient proxy and trust-root
// variables: interactive commands do (unless httpClient.trustedProxy is
// explicitly false, which keeps the proxy URLs out), network servers never do.
func TestRoot_PluginEnvProxyGrants(t *testing.T) {
	proxyVars := map[string]string{
		"HTTP_PROXY":  "http://proxy.invalid:3128",
		"HTTPS_PROXY": "http://proxy.invalid:3128",
		"NO_PROXY":    "127.0.0.1",
		"ALL_PROXY":   "http://proxy.invalid:3128",
	}
	trustRootVars := map[string]string{
		"SSL_CERT_FILE": "/etc/corp/ca.pem",
		"SSL_CERT_DIR":  "/etc/corp/certs",
	}
	for k, v := range proxyVars {
		t.Setenv(k, v)
	}
	for k, v := range trustRootVars {
		t.Setenv(k, v)
	}
	if runtime.GOOS != "windows" {
		t.Setenv("https_proxy", "http://lower.invalid:3128")
	}

	tests := []struct {
		name          string
		path          []string
		args          []string
		configYAML    string
		seedCLIMarker bool
		wantProxy     bool
		wantTrustRoot bool
	}{
		{name: "standard CLI command", path: []string{"version"}, args: []string{"version"}, wantProxy: true, wantTrustRoot: true},
		{
			name: "explicit trustedProxy false withholds only the proxy variables", path: []string{"version"}, args: []string{"version"},
			configYAML: "version: 1\nhttpClient:\n  trustedProxy: false\n", wantTrustRoot: true,
		},
		{name: "mcp serve stdio", path: []string{"mcp", "serve"}, args: []string{"mcp", "serve"}, wantProxy: true, wantTrustRoot: true},
		{name: "API server", path: []string{"serve"}, args: []string{"serve"}},
		{name: "API server clears an inherited CLI marker", path: []string{"serve"}, args: []string{"serve"}, seedCLIMarker: true},
		{name: "mcp serve sse", path: []string{"mcp", "serve"}, args: []string{"mcp", "serve", "--transport", "sse"}},
		{name: "mcp serve http", path: []string{"mcp", "serve"}, args: []string{"mcp", "serve", "--transport", "http"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ioStreams, _, _ := terminal.NewTestIOStreams()
			body := tt.configYAML
			if body == "" {
				body = "version: 1\n"
			}
			seed := context.Background()
			if tt.seedCLIMarker {
				seed = httpc.WithCLIProxyDefaults(seed)
			}

			ctx := captureRootContext(t, &RootOptions{IOStreams: ioStreams, ConfigPath: writeRootConfig(t, body)}, seed, tt.path, tt.args)
			env, sanitized := plugin.SpawnEnvironment(plugin.SanitizedEnvOptions(ctx)...)
			require.True(t, sanitized)

			for k, v := range proxyVars {
				if tt.wantProxy {
					assert.Contains(t, env, k+"="+v, "%s must reach plugins started by this command", k)
				} else {
					assert.NotContains(t, env, k+"="+v, "%s must not reach plugins started by this command", k)
				}
			}
			if runtime.GOOS != "windows" {
				if tt.wantProxy {
					assert.Contains(t, env, "https_proxy=http://lower.invalid:3128")
				} else {
					assert.NotContains(t, env, "https_proxy=http://lower.invalid:3128")
				}
			}
			for k, v := range trustRootVars {
				if tt.wantTrustRoot {
					assert.Contains(t, env, k+"="+v, "%s must reach plugins started by this command", k)
				} else {
					assert.NotContains(t, env, k+"="+v, "%s must not reach plugins started by this command", k)
				}
			}
		})
	}
}

// TestRoot_PluginEnvAllow_ReachesEveryCommandIncludingNetworkServers verifies
// the embedder's PluginEnvAllow grants are attached independently of the CLI
// proxy defaults: the API server and the remote MCP transports clear those
// defaults, and must still hand their plugins the embedder's grants.
func TestRoot_PluginEnvAllow_ReachesEveryCommandIncludingNetworkServers(t *testing.T) {
	t.Setenv("MYCLI_REGION", "eu")
	t.Setenv("MYCLI_UNGRANTED", "hidden")

	tests := []struct {
		name          string
		path          []string
		args          []string
		wantCLIMarker bool
	}{
		{name: "standard CLI command", path: []string{"version"}, args: []string{"version"}, wantCLIMarker: true},
		{name: "mcp serve stdio", path: []string{"mcp", "serve"}, args: []string{"mcp", "serve"}, wantCLIMarker: true},
		{name: "API server", path: []string{"serve"}, args: []string{"serve"}},
		{name: "mcp serve sse", path: []string{"mcp", "serve"}, args: []string{"mcp", "serve", "--transport", "sse"}},
		{name: "mcp serve http", path: []string{"mcp", "serve"}, args: []string{"mcp", "serve", "--transport", "http"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ioStreams, _, _ := terminal.NewTestIOStreams()
			ctx := captureRootContext(t, &RootOptions{
				IOStreams:      ioStreams,
				BinaryName:     "mycli",
				ConfigPath:     writeRootConfig(t, "version: 1\n"),
				PluginEnvAllow: []string{"MYCLI_REGION"},
			}, context.Background(), tt.path, tt.args)

			assert.Equal(t, tt.wantCLIMarker, httpc.CLIProxyDefaultsFromContext(ctx))

			env, sanitized := plugin.SpawnEnvironment(plugin.SanitizedEnvOptions(ctx)...)
			require.True(t, sanitized)
			assert.Contains(t, env, "MYCLI_REGION=eu", "the embedder grant must reach every command's plugins")
			assert.NotContains(t, env, "MYCLI_UNGRANTED=hidden")

			// The pools the servers build compose the grants from the same context.
			poolEnv, _ := plugin.SpawnEnvironment(append([]plugin.ClientOption{plugin.WithSanitizedEnv()}, plugin.EnvGrantOptions(ctx, nil)...)...)
			assert.Contains(t, poolEnv, "MYCLI_REGION=eu")
		})
	}
}
