// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package run

import (
	"bytes"
	"context"
	"os"
	"testing"
	"time"

	"github.com/Masterminds/semver/v3"
	"github.com/oakwood-commons/scafctl/pkg/logger"
	"github.com/oakwood-commons/scafctl/pkg/plugin"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/solution/prepare"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCommandProvider(t *testing.T) {
	t.Parallel()

	streams, _, _ := terminal.NewTestIOStreams()
	cliParams := settings.NewCliParams()

	cmd := CommandProvider(cliParams, streams, "")

	assert.Equal(t, "provider <name>", cmd.Use)
	assert.NotEmpty(t, cmd.Short)
	assert.Contains(t, cmd.Aliases, "prov")
	assert.Contains(t, cmd.Aliases, "p")

	// Verify conflict strategy flags exist
	flags := cmd.Flags()
	assert.NotNil(t, flags.Lookup("on-conflict"))
	assert.NotNil(t, flags.Lookup("backup"))

	// Verify defaults
	onConflict, err := flags.GetString("on-conflict")
	assert.NoError(t, err)
	assert.Empty(t, onConflict)

	backup, err := flags.GetBool("backup")
	assert.NoError(t, err)
	assert.False(t, backup)
}

func TestExtractProviderName(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		args     []string
		expected string
	}{
		{"empty args", nil, ""},
		{"single provider name", []string{"http"}, "http"},
		{"skips flags", []string{"--dry-run", "http"}, "http"},
		{"skips help", []string{"help", "http"}, "http"},
		{"first non-flag wins", []string{"http", "extra"}, "http"},
		{"flags only", []string{"--help", "--dry-run"}, ""},
		{"mixed flags and name", []string{"-i", "static", "--dry-run"}, "static"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			result := extractProviderName(tt.args)
			assert.Equal(t, tt.expected, result)
		})
	}
}

func TestExtractProviderNameFromOSArgs(t *testing.T) {
	tests := []struct {
		name     string
		osArgs   []string
		expected string
	}{
		{
			"standard invocation",
			[]string{"scafctl", "run", "provider", "http", "--help"},
			"http",
		},
		{
			"prov alias",
			[]string{"scafctl", "run", "prov", "static", "--help"},
			"static",
		},
		{
			"p alias",
			[]string{"scafctl", "run", "p", "env", "--help"},
			"env",
		},
		{
			"no provider name",
			[]string{"scafctl", "run", "provider", "--help"},
			"",
		},
		{
			"provider not in args",
			[]string{"scafctl", "run", "resolver", "--help"},
			"",
		},
		{
			"flag before name",
			[]string{"scafctl", "run", "provider", "--dry-run", "http"},
			"http",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Save and restore os.Args
			originalArgs := os.Args
			t.Cleanup(func() { os.Args = originalArgs })
			os.Args = tt.osArgs

			result := extractProviderNameFromOSArgs()
			assert.Equal(t, tt.expected, result)
		})
	}
}

func BenchmarkExtractProviderName(b *testing.B) {
	args := []string{"--dry-run", "-i", "http", "--capability", "from"}
	for b.Loop() {
		extractProviderName(args)
	}
}

func BenchmarkExtractProviderNameFromOSArgs(b *testing.B) {
	originalArgs := os.Args
	b.Cleanup(func() { os.Args = originalArgs })
	os.Args = []string{"scafctl", "run", "provider", "http", "--help"}

	b.ResetTimer()
	for b.Loop() {
		extractProviderNameFromOSArgs()
	}
}

func TestCommandProvider_PluginVersionFlag(t *testing.T) {
	t.Parallel()

	streams, _, _ := terminal.NewTestIOStreams()
	cliParams := settings.NewCliParams()
	cmd := CommandProvider(cliParams, streams, "")

	f := cmd.Flags().Lookup("plugin-version")
	assert.NotNil(t, f, "--plugin-version flag should exist")
	assert.Empty(t, f.DefValue)
}

func TestParseProviderAtVersion(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		input       string
		wantName    string
		wantVersion string
	}{
		{"plain name", "exec", "exec", ""},
		{"name@version", "exec@0.5.0", "exec", "0.5.0"},
		{"name@prerelease", "exec@1.0.0-beta.1", "exec", "1.0.0-beta.1"},
		{"@ at start ignored", "@exec", "@exec", ""},
		{"name with hyphen@version", "my-provider@2.1.0", "my-provider", "2.1.0"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			name, version := parseProviderNameVersion(tt.input)
			assert.Equal(t, tt.wantName, name)
			assert.Equal(t, tt.wantVersion, version)
		})
	}
}

type runProviderStub struct {
	name    string
	version string
	dyn     bool
}

func (s *runProviderStub) Descriptor() *provider.Descriptor {
	return &provider.Descriptor{
		Name:         s.name,
		APIVersion:   "v1",
		Version:      semver.MustParse(s.version),
		Description:  "stub",
		Capabilities: []provider.Capability{provider.CapabilityFrom},
	}
}

func (s *runProviderStub) Execute(_ context.Context, _ any) (*provider.Output, error) {
	return &provider.Output{Data: map[string]any{"ok": true}}, nil
}

func (s *runProviderStub) UsesDynamicHostCredentials() bool { return s.dyn }

func TestProviderOptions_BuildOutput_ShowMetricsProvenance(t *testing.T) {
	t.Parallel()

	opts := &ProviderOptions{ShowMetrics: true}

	builtinOut := opts.buildOutput(&provider.ExecutionResult{
		Provider: &runProviderStub{name: "static", version: "1.0.0"},
		Output:   provider.Output{Data: "v"},
	}, 12*time.Millisecond, "", "")
	execMeta, ok := builtinOut["__execution"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "static", execMeta["provider"])
	assert.Equal(t, "1.0.0", execMeta["providerVersion"])
	assert.Equal(t, provider.SourceBuiltin, execMeta["providerSource"])

	pluginOut := opts.buildOutput(&provider.ExecutionResult{
		Provider: &runProviderStub{name: "custom-exec", version: "0.7.1", dyn: true},
		Output:   provider.Output{Data: "v"},
	}, 8*time.Millisecond, "", "")
	pluginMeta, ok := pluginOut["__execution"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "custom-exec", pluginMeta["provider"])
	assert.Equal(t, "0.7.1", pluginMeta["providerVersion"])
	assert.Equal(t, provider.SourcePlugin, pluginMeta["providerSource"])

	catalogOut := opts.buildOutput(&provider.ExecutionResult{
		Provider: &runProviderStub{name: "custom-exec", version: "0.1.0", dyn: true},
		Output:   provider.Output{Data: "v"},
	}, 6*time.Millisecond, "1.4.2", "local")
	catalogMeta, ok := catalogOut["__execution"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "custom-exec", catalogMeta["provider"])
	assert.Equal(t, "1.4.2", catalogMeta["providerVersion"])
	assert.Equal(t, "local", catalogMeta["providerSource"])
}

func TestResolvedPluginProvenance(t *testing.T) {
	t.Parallel()

	ver, src := resolvedPluginProvenance(nil)
	assert.Empty(t, ver)
	assert.Empty(t, src)

	ver, src = resolvedPluginProvenance(&prepare.ResolveProviderResult{
		IsOfficial: true,
		Fetch: plugin.FetchResult{
			Version:   "1.2.3",
			FromCache: true,
		},
	})
	assert.Equal(t, "1.2.3", ver)
	assert.Equal(t, provider.SourcePlugin, src)

	ver, src = resolvedPluginProvenance(&prepare.ResolveProviderResult{
		IsOfficial: true,
		Fetch: plugin.FetchResult{
			Version: "1.2.3",
			Catalog: "official",
		},
	})
	assert.Equal(t, "1.2.3", ver)
	assert.Equal(t, "official", src)
}

func TestWriteMetrics_IncludesVersionColumn(t *testing.T) {
	provider.GlobalMetrics.Reset()
	provider.GlobalMetrics.Enable()
	t.Cleanup(func() {
		provider.GlobalMetrics.Reset()
		provider.GlobalMetrics.Disable()
	})

	provider.GlobalMetrics.RecordWithVersion(context.Background(), "static", "1.0.0", 5*time.Millisecond, true)
	provider.GlobalMetrics.RecordWithVersion(context.Background(), "ext-plugin", "2.1.0", 25*time.Millisecond, true)

	var outBuf, errBuf bytes.Buffer
	cliParams := settings.NewCliParams()
	cliParams.NoColor = true
	w := writer.New(&terminal.IOStreams{Out: &outBuf, ErrOut: &errBuf}, cliParams)
	ctx := writer.WithWriter(context.Background(), w)

	writeMetrics(ctx)

	stderr := errBuf.String()
	assert.Contains(t, stderr, "Provider Execution Metrics:")
	assert.Contains(t, stderr, "Version")
	assert.Contains(t, stderr, "static")
	assert.Contains(t, stderr, "1.0.0")
	assert.Contains(t, stderr, "ext-plugin")
	assert.Contains(t, stderr, "2.1.0")
}

func TestProviderOptions_OutputGraph_RedirectsStreamingProviderOutput(t *testing.T) {
	t.Parallel()

	var stdout, stderr bytes.Buffer
	ioStreams := &terminal.IOStreams{Out: &stdout, ErrOut: &stderr}
	cliParams := settings.NewCliParams()
	cliParams.NoColor = true

	cmd := CommandProvider(cliParams, ioStreams, "scafctl run")
	w := writer.New(ioStreams, cliParams)
	ctx := writer.WithWriter(context.Background(), w)
	ctx = logger.WithLogger(ctx, logger.Get(-1))
	cmd.SetContext(ctx)
	cmd.SetArgs([]string{
		"debug",
		"destination=stdout",
		"label=stream-marker",
		"colorize=true",
		"-o", "graph",
	})

	require.NoError(t, cmd.Execute())

	// Streaming debug output (including ANSI color escapes from colorize=true)
	// must be routed to stderr so stdout contains only clean kvx graph output.
	assert.Contains(t, stderr.String(), "stream-marker")
	assert.Contains(t, stderr.String(), "\x1b[")
	assert.NotContains(t, stdout.String(), "stream-marker")
	assert.NotContains(t, stdout.String(), "\x1b[")
}
