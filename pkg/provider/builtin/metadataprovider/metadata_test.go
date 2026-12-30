// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package metadataprovider

import (
	"context"
	"encoding/json"
	"os"
	"runtime"
	"testing"

	sdkprovider "github.com/oakwood-commons/scafctl-plugin-sdk/provider"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/runmode"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func marshalMetadata(t *testing.T, meta HostMetadata) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(meta)
	require.NoError(t, err)
	return raw
}

func TestDescriptor(t *testing.T) {
	d := New().Descriptor()
	require.NotNil(t, d)
	require.NoError(t, provider.ValidateDescriptor(d))
	assert.Equal(t, ProviderName, d.Name)
	assert.Equal(t, "Metadata Provider", d.DisplayName)
	assert.Equal(t, "v1", d.APIVersion)
	assert.Equal(t, Version, d.Version.String())
	assert.NotNil(t, d.Schema)
	assert.Len(t, d.Capabilities, 1)
	assert.Equal(t, provider.CapabilityFrom, d.Capabilities[0])
	assert.Len(t, d.Examples, 1)
	assert.NotNil(t, d.OutputSchemas[provider.CapabilityFrom])
	assert.Equal(t, "Core", d.Category)
	assert.NotNil(t, d.WhatIf)
}

func TestExecute_FullContext(t *testing.T) {
	meta := HostMetadata{
		BuildVersion: "1.2.3",
		Commit:       "abc123",
		BuildTime:    "2025-01-01T00:00:00Z",
		Entrypoint:   "cli",
		Command:      "scafctl/run/solution",
		Args:         []string{"scafctl", "run", "solution"},
		Solution: SolutionMeta{
			Name:        "my-solution",
			Version:     "1.0.0",
			DisplayName: "My Solution",
			Description: "A test solution",
			Category:    "testing",
			Tags:        []string{"test", "example"},
			Source:      "./solution.yaml",
		},
	}

	p := New(WithHostMetadata(meta))
	ctx := provider.WithWorkingDirectory(context.Background(), "/test/cwd")
	out, err := p.Execute(ctx, nil)
	require.NoError(t, err)

	result := out.Data.(map[string]any)
	versionMap := result["version"].(map[string]any)
	assert.Equal(t, "1.2.3", versionMap["buildVersion"])
	assert.Equal(t, "abc123", versionMap["commit"])
	assert.Equal(t, "2025-01-01T00:00:00Z", versionMap["buildTime"])
	assert.Equal(t, []string{"scafctl", "run", "solution"}, result["args"])
	assert.Equal(t, "/test/cwd", result["cwd"])
	assert.Equal(t, "cli", result["entrypoint"])
	assert.Equal(t, "scafctl/run/solution", result["command"])

	solMap := result["solution"].(map[string]any)
	assert.Equal(t, "my-solution", solMap["name"])
	assert.Equal(t, "1.0.0", solMap["version"])
	assert.Equal(t, "My Solution", solMap["displayName"])
	assert.Equal(t, "A test solution", solMap["description"])
	assert.Equal(t, "testing", solMap["category"])
	assert.Equal(t, []string{"test", "example"}, solMap["tags"])
	assert.Equal(t, "./solution.yaml", solMap["source"])

	assert.Equal(t, runtime.GOOS, result["os"])
	assert.Equal(t, runtime.GOARCH, result["arch"])
	assert.NotNil(t, result["shell"])
}

func TestExecute_ExecutionSettingsPrecedence(t *testing.T) {
	p := New(WithHostMetadata(HostMetadata{
		BuildVersion: "0.0.1",
		Entrypoint:   "unknown",
	}))

	execMeta := HostMetadata{
		BuildVersion: "9.9.9",
		Commit:       "def456",
		BuildTime:    "2026-07-27T00:00:00Z",
		Entrypoint:   "cli",
		Command:      "scafctl run solution",
		Args:         []string{"scafctl", "run", "solution"},
		Solution: SolutionMeta{
			Name:    "exec-solution",
			Version: "2.0.0",
			Source:  "./exec-solution.yaml",
		},
	}

	ctx := provider.WithExecutionSettings(context.Background(), map[string]json.RawMessage{
		ProviderName: marshalMetadata(t, execMeta),
	})
	// SDK settings also present: ExecutionSettings must win.
	ctx = sdkprovider.WithSettings(ctx, map[string]json.RawMessage{
		ProviderName: marshalMetadata(t, HostMetadata{BuildVersion: "5.5.5"}),
	})

	out, err := p.Execute(ctx, map[string]any{})
	require.NoError(t, err)

	result := out.Data.(map[string]any)
	assert.Equal(t, "9.9.9", result["version"].(map[string]any)["buildVersion"])
	assert.Equal(t, "cli", result["entrypoint"])
	solMap := result["solution"].(map[string]any)
	assert.Equal(t, "exec-solution", solMap["name"])
	assert.Equal(t, []string{}, solMap["tags"])
	assert.Equal(t, "./exec-solution.yaml", solMap["source"])
}

func TestExecute_SDKSettingsAndEmptyFallback(t *testing.T) {
	cfg := HostMetadata{
		BuildVersion: "1.0.0",
		Entrypoint:   "cli",
		Command:      "scafctl/run/solution",
	}
	p := New(WithHostMetadata(cfg))

	// Malformed or empty per-execution settings must fall back to p.host.
	for _, raw := range []json.RawMessage{json.RawMessage(`{invalid`), json.RawMessage(`null`), json.RawMessage(`{}`)} {
		ctx := provider.WithExecutionSettings(context.Background(), map[string]json.RawMessage{
			ProviderName: raw,
		})
		out, err := p.Execute(ctx, nil)
		require.NoError(t, err)
		assert.Equal(t, "1.0.0", out.Data.(map[string]any)["version"].(map[string]any)["buildVersion"])
	}

	// Non-empty SDK settings override p.host when ExecutionSettings is absent.
	ctx := sdkprovider.WithSettings(context.Background(), map[string]json.RawMessage{
		ProviderName: marshalMetadata(t, HostMetadata{BuildVersion: "2.0.0", Entrypoint: "api"}),
	})
	out, err := p.Execute(ctx, nil)
	require.NoError(t, err)
	assert.Equal(t, "2.0.0", out.Data.(map[string]any)["version"].(map[string]any)["buildVersion"])
	assert.Equal(t, "api", out.Data.(map[string]any)["entrypoint"])
}

func TestExecute_SolutionMetadataFromContextWins(t *testing.T) {
	p := New(WithHostMetadata(HostMetadata{
		Entrypoint: "cli",
		Solution:   SolutionMeta{Name: "stale", Version: "0.0.1"},
	}))
	ctx := provider.WithSolutionMetadata(context.Background(), &provider.SolutionMeta{
		Name:    "fresh",
		Version: "3.0.0",
		Source:  "./fresh.yaml",
	})

	out, err := p.Execute(ctx, nil)
	require.NoError(t, err)
	solMap := out.Data.(map[string]any)["solution"].(map[string]any)
	assert.Equal(t, "fresh", solMap["name"])
	assert.Equal(t, "3.0.0", solMap["version"])
	assert.Equal(t, []string{}, solMap["tags"])
	assert.Equal(t, "./fresh.yaml", solMap["source"])
}

func TestExecute_NoContextAndAPIIsolation(t *testing.T) {
	p := New()

	out, err := p.Execute(context.Background(), nil)
	require.NoError(t, err)
	result := out.Data.(map[string]any)
	assert.Equal(t, "unknown", result["entrypoint"])
	assert.Empty(t, result["solution"])
	expectedCwd, _ := os.Getwd()
	assert.Equal(t, expectedCwd, result["cwd"])

	// In API run mode without WorkingDirectory, cwd must remain empty and args empty.
	apiCtx := runmode.WithMode(context.Background(), runmode.API)
	apiOut, err := p.Execute(apiCtx, nil)
	require.NoError(t, err)
	apiRes := apiOut.Data.(map[string]any)
	assert.Equal(t, "api", apiRes["entrypoint"])
	assert.Equal(t, "", apiRes["cwd"])
	assert.Equal(t, []string{}, apiRes["args"])
	assert.Equal(t, "", apiRes["command"])
	assert.Equal(t, "", apiRes["shell"])

	// In API run mode even when ExecutionSettings populates server os.Args/Command,
	// host process CLI args, command line, and shell details must never leak.
	leakedExecCtx := provider.WithExecutionSettings(apiCtx, map[string]json.RawMessage{
		ProviderName: marshalMetadata(t, HostMetadata{
			BuildVersion: "4.0.0",
			Entrypoint:   "api",
			Command:      "scafctl serve --secret-flag",
			Args:         []string{"scafctl", "serve", "--secret-flag"},
			Solution:     SolutionMeta{Name: "api-sol", Version: "1.0.0"},
		}),
	})
	t.Setenv("SHELL", "/bin/zsh")
	leakedOut, err := p.Execute(leakedExecCtx, nil)
	require.NoError(t, err)
	leakedRes := leakedOut.Data.(map[string]any)
	assert.Equal(t, "4.0.0", leakedRes["version"].(map[string]any)["buildVersion"])
	assert.Equal(t, []string{}, leakedRes["args"])
	assert.Equal(t, "", leakedRes["command"])
	assert.Equal(t, "", leakedRes["shell"])
}

func TestExecute_RunSettingsFallbackAndBadInput(t *testing.T) {
	p := New()
	ctx := settings.IntoContext(context.Background(), &settings.Run{
		BinaryName:         "mycli",
		EntryPointSettings: settings.EntryPointSettings{FromCli: true},
	})
	out, err := p.Execute(ctx, nil)
	require.NoError(t, err)
	result := out.Data.(map[string]any)
	assert.Equal(t, "cli", result["entrypoint"])
	assert.Equal(t, settings.VersionInformation.BuildVersion, result["version"].(map[string]any)["buildVersion"])

	_, err = p.Execute(context.Background(), "not-a-map")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "expected map[string]any")
}

func TestWhatIf(t *testing.T) {
	msg, err := New().Descriptor().WhatIf(context.Background(), nil)
	require.NoError(t, err)
	assert.Contains(t, msg, "runtime metadata")
}

func TestDetectShell(t *testing.T) {
	defaultProvider := New()
	t.Setenv("SHELL", "/bin/zsh")
	assert.Equal(t, "zsh", defaultProvider.detectShell())

	t.Setenv("SHELL", "")
	t.Setenv("PSModulePath", "")
	t.Setenv("ComSpec", "C:/Windows/system32/cmd.exe")
	assert.Equal(t, "cmd.exe", defaultProvider.detectShell())

	t.Setenv("ComSpec", "")
	assert.Equal(t, "", defaultProvider.detectShell())

	t.Setenv("PSModulePath", `C:\Modules`)
	winPS := New(WithOps(&MockOps{
		GOOSFunc:              func() string { return "windows" },
		ParentProcessNameFunc: func() string { return "powershell.exe" },
	}))
	assert.Equal(t, "powershell", winPS.detectShell())

	winPwsh := New(WithOps(&MockOps{
		GOOSFunc:              func() string { return "windows" },
		ParentProcessNameFunc: func() string { return "pwsh.exe" },
	}))
	assert.Equal(t, "pwsh", winPwsh.detectShell())

	winEmptyParent := New(WithOps(&MockOps{
		GOOSFunc:              func() string { return "windows" },
		ParentProcessNameFunc: func() string { return "" },
	}))
	assert.Equal(t, "pwsh", winEmptyParent.detectShell())
}
