// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package plugin

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Masterminds/semver/v3"
	"github.com/go-logr/logr"
	"github.com/oakwood-commons/scafctl-plugin-sdk/plugin/proto"
	"github.com/oakwood-commons/scafctl/pkg/plugin/plugintestutil"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/encoding/protowire"
)

// These tests run the host against a real plugin process, started from the
// lifecycle fixture, to pin down what the host does for each protocol version a
// plugin can report, and that a plugin the host refuses leaves nothing behind:
// no process, no socket and no socket directory.

// isolateWarnings gives client its own once-per-plugin warning set, so a test
// that asserts on a warning does not depend on what the rest of the process has
// already been warned about.
func isolateWarnings(t *testing.T, client *Client) {
	t.Helper()
	grpcClient, ok := client.plugin.(*GRPCClient)
	require.True(t, ok, "a started plugin is reached through *GRPCClient, got %T", client.plugin)
	grpcClient.peer.warned = &onceSet{}
}

// linkedFixture returns a directory that holds only a link to the fixture
// binary, under a path no other test uses. The path is what a plugin is warned
// about once per process by, so a test that loads the plugin by itself and
// asserts on the warning needs a path of its own.
func linkedFixture(t *testing.T, sb *plugintestutil.Sandbox) (dir, path string) {
	t.Helper()
	dir = t.TempDir()
	path = filepath.Join(dir, "linked-"+strings.NewReplacer("/", "-", " ", "-").Replace(t.Name()))
	if err := os.Symlink(sb.Binary, path); err != nil {
		t.Skipf("cannot link the fixture binary on this platform: %v", err)
	}
	return dir, path
}

func fixtureResult(path string) FetchResult {
	return FetchResult{Name: plugintestutil.ProviderName, Kind: solution.PluginKindProvider, Path: path, Version: "1.0.0", Catalog: "cat"}
}

func TestProtocolContract_VersionMatrix(t *testing.T) {
	type outcome int
	const (
		accepted outcome = iota
		acceptedNewer
		warned
		refused
		configureFailed
	)

	tests := map[string]struct {
		cfg  plugintestutil.Config
		want outcome
	}{
		"reports 0":                    {cfg: plugintestutil.Config{OmitProtocolVersion: true}, want: warned},
		"reports 1":                    {cfg: plugintestutil.Config{ProtocolVersion: 1}, want: refused},
		"reports 2":                    {cfg: plugintestutil.Config{ProtocolVersion: 2}, want: accepted},
		"reports 3":                    {cfg: plugintestutil.Config{ProtocolVersion: 3}, want: accepted},
		"reports 4":                    {cfg: plugintestutil.Config{ProtocolVersion: 4}, want: acceptedNewer},
		"reports 99":                   {cfg: plugintestutil.Config{ProtocolVersion: 99}, want: acceptedNewer},
		"reports what the SDK reports": {cfg: plugintestutil.Config{}, want: accepted},
		"configure is unimplemented":   {cfg: plugintestutil.Config{Configure: plugintestutil.ConfigureUnimplemented}, want: warned},
		"configure fails":              {cfg: plugintestutil.Config{Configure: plugintestutil.ConfigureError}, want: configureFailed},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			sb := plugintestutil.NewSandbox(t, tt.cfg)
			var out observedOutput
			ctx := out.context(true, false, 1)
			client, err := NewClient(sb.Binary)
			require.NoError(t, err)
			t.Cleanup(client.Kill)
			isolateWarnings(t, client)
			pid := sb.LivePIDs()[0]

			// A plugin is configured once per provider: the verdict, and the
			// warning, must not depend on how many times it is asked.
			cfgErr := client.ConfigureProvider(ctx, plugintestutil.ProviderName, ProviderConfig{})
			secondErr := client.ConfigureProvider(ctx, plugintestutil.ProviderName, ProviderConfig{})

			calls := sb.Calls(pid)
			require.NotEmpty(t, calls)
			assert.Equal(t, "ConfigureProvider", calls[0].RPC)
			assert.Contains(t, calls[0].Detail, "protocolVersion=3", "the host sends the provider version")

			warning := out.stderr.String()
			switch tt.want {
			case accepted, acceptedNewer:
				require.NoError(t, cfgErr)
				require.NoError(t, secondErr)
				assert.Empty(t, warning, "a supported plugin is not warned about")
				assert.Contains(t, sb.LivePIDs(), pid, "and keeps running")
				if tt.want == acceptedNewer {
					assert.Contains(t, out.logged(), "newer protocol version", "a newer plugin is noted at debug level")
				} else {
					assert.NotContains(t, out.logged(), "newer protocol version")
				}

			case warned:
				require.NoError(t, cfgErr, "a plugin that predates versioning still loads")
				require.NoError(t, secondErr)
				assert.Equal(t, 1, strings.Count(warning, "predates plugin protocol versioning"), "one warning however often it is configured: %q", warning)
				assert.Contains(t, warning, sb.Binary, "the warning names the plugin")
				assert.Contains(t, warning, "a future major release will reject it")
				assert.Contains(t, sb.LivePIDs(), pid)

			case configureFailed:
				require.Error(t, cfgErr)
				assert.Contains(t, cfgErr.Error(), "configure provider failed")
				assert.False(t, isProtocolRejection(cfgErr), "a plugin that fails to configure says nothing about its version")
				assert.Empty(t, warning)
				assert.Contains(t, sb.LivePIDs(), pid)

			case refused:
				var perr *ProtocolVersionError
				require.ErrorAs(t, cfgErr, &perr)
				assert.Equal(t, int32(1), perr.Reported)
				assert.Equal(t, int32(2), perr.Min)
				assert.Equal(t, int32(3), perr.Newest)
				assert.Equal(t, "lifecycleplugin", perr.Plugin)
				assert.Equal(t, sb.Binary, perr.Path)
				stage, ok := ErrorStage(cfgErr)
				require.True(t, ok)
				assert.Equal(t, StageHandshake, stage)
				for _, fragment := range []string{
					"protocol version 1 reported by plugin",
					sb.Binary,
					"provider plugins must report version 2 or later",
					"this application implements version 3",
					"upgrade the plugin by rebuilding it with a newer scafctl-plugin-sdk",
				} {
					assert.Contains(t, cfgErr.Error(), fragment)
				}
				assert.Empty(t, warning)

				// The call that refused the plugin also stopped it, before the
				// caller did anything: nothing is left to clean up.
				require.True(t, sb.WaitForExit(pid, lifecycleTimeout), "the refused plugin was stopped")
				sb.RequireClean(t, lifecycleTimeout)
				assert.Equal(t, plugintestutil.ExitGraceful, sb.ExitReason(pid), "it was asked to shut down, not force-killed")
				require.Error(t, secondErr, "a stopped plugin cannot be configured again")
			}

			client.Kill()
			sb.RequireClean(t, lifecycleTimeout)
		})
	}
}

// A plugin exposes several providers and the host configures each one, so a
// plugin that predates versioning is configured several times.
func TestProtocolContract_UnversionedPluginIsWarnedAboutOncePerProcess(t *testing.T) {
	sb := plugintestutil.NewSandbox(t, plugintestutil.Config{OmitProtocolVersion: true, Providers: []string{"alpha", "beta", "gamma"}})
	dir, path := linkedFixture(t, sb)
	var out observedOutput
	ctx := out.context(true, false, 0)
	reg := provider.NewRegistry()

	clients, err := RegisterPluginProviders(ctx, reg, []string{dir}, &ProviderConfig{BinaryName: "cli"})
	require.NoError(t, err)
	t.Cleanup(func() { KillAll(clients) })

	for _, name := range []string{"alpha", "beta", "gamma"} {
		assert.True(t, reg.Has(name), "%s is registered", name)
	}
	pid := sb.PIDs()[0]
	configures := 0
	for _, call := range sb.Calls(pid) {
		if call.RPC == "ConfigureProvider" {
			configures++
		}
	}
	require.Equal(t, 3, configures, "each provider was configured")
	assert.Equal(t, 1, strings.Count(out.stderr.String(), "predates plugin protocol versioning"), "got: %q", out.stderr.String())
	assert.Contains(t, out.stderr.String(), path)

	// Loading the same plugin again in this process does not warn again.
	var again observedOutput
	clients2, err := RegisterPluginProviders(again.context(true, false, 0), provider.NewRegistry(), []string{dir}, &ProviderConfig{BinaryName: "cli"})
	require.NoError(t, err)
	t.Cleanup(func() { KillAll(clients2) })
	assert.Empty(t, again.stderr.String())
}

func TestProtocolContract_OlderAndNewerPluginsServeTheSameResults(t *testing.T) {
	// Whatever protocol version the plugin reports, and however many fields it
	// sends that the host has never heard of, the host sees the same thing.
	scenarios := map[string]plugintestutil.Config{
		"current":                         {},
		"the oldest supported version":    {ProtocolVersion: 2},
		"a newer version":                 {ProtocolVersion: 4},
		"a much newer version":            {ProtocolVersion: 99},
		"a newer version with new fields": {ProtocolVersion: 4, UnknownFields: true},
		"unknown fields only":             {UnknownFields: true},
		"predating versioning":            {OmitProtocolVersion: true},
		"without configure":               {Configure: plugintestutil.ConfigureUnimplemented},
	}

	var baseline *hostTranscript
	var baselineName string
	for name, cfg := range scenarios {
		t.Run(name, func(t *testing.T) {
			sb := plugintestutil.NewSandbox(t, cfg)
			var out observedOutput
			client, err := NewClient(sb.Binary)
			require.NoError(t, err)
			t.Cleanup(client.Kill)
			isolateWarnings(t, client)

			got := exerciseProvider(t, out.context(true, false, 0), client)

			if cfg.UnknownFields {
				assert.NotContains(t, out.stderr.String(), "unknown", "unknown fields are tolerated silently")
			}
			if baseline == nil {
				baseline, baselineName = got, name
				return
			}
			assert.Equal(t, baseline, got, "%q must look the same to the host as %q", name, baselineName)
		})
	}
}

func TestProtocolContract_RefusedPluginIsStoppedByEveryWayOfLoadingIt(t *testing.T) {
	refusing := plugintestutil.Config{ProtocolVersion: 1}

	assertRefused := func(t *testing.T, sb *plugintestutil.Sandbox, err error) {
		t.Helper()
		var perr *ProtocolVersionError
		require.ErrorAs(t, err, &perr)
		assert.Equal(t, int32(1), perr.Reported)
		stage, ok := ErrorStage(err)
		require.True(t, ok, "a refused plugin reads as a handshake failure")
		assert.Equal(t, StageHandshake, stage)
		require.NotEmpty(t, sb.PIDs(), "the plugin was started")
		sb.RequireClean(t, lifecycleTimeout)
	}

	t.Run("RegisterFetchedPlugins", func(t *testing.T) {
		sb := plugintestutil.NewSandbox(t, refusing)
		reg := provider.NewRegistry()

		clients, err := RegisterFetchedPlugins(context.Background(), reg, []FetchResult{fixtureResult(sb.Binary)}, &ProviderConfig{BinaryName: "cli"})

		assertRefused(t, sb, err)
		assert.Nil(t, clients)
		assert.False(t, reg.Has(plugintestutil.ProviderName), "nothing is left registered against a stopped plugin")
	})

	t.Run("RegisterFetchedVersionedPlugins", func(t *testing.T) {
		sb := plugintestutil.NewSandbox(t, refusing)
		reg := provider.NewCompositeRegistry()

		clients, err := RegisterFetchedVersionedPlugins(context.Background(), reg, []FetchResult{fixtureResult(sb.Binary)}, &ProviderConfig{BinaryName: "cli"}, nil, nil)

		assertRefused(t, sb, err)
		assert.Nil(t, clients)
		assert.False(t, reg.HasExternal(plugintestutil.ProviderName, provider.WithCatalogName("cat")))
	})

	t.Run("RegisterPluginProviders skips it with a warning that names it", func(t *testing.T) {
		sb := plugintestutil.NewSandbox(t, refusing)
		reg := provider.NewRegistry()
		var out observedOutput

		clients, err := RegisterPluginProviders(out.context(true, false, 0), reg, []string{filepath.Dir(sb.Binary)}, &ProviderConfig{BinaryName: "cli"})
		require.NoError(t, err, "one plugin that cannot be loaded does not fail discovery")
		t.Cleanup(func() { KillAll(clients) })

		assert.Empty(t, clients, "a plugin that was stopped is not handed back")
		assert.False(t, reg.Has(plugintestutil.ProviderName))
		warning := out.stderr.String()
		assert.Contains(t, warning, "plugin skipped: protocol version 1 reported by plugin \"lifecycleplugin\"")
		assert.Contains(t, warning, sb.Binary)
		assert.Contains(t, warning, "upgrade the plugin by rebuilding it with a newer scafctl-plugin-sdk")
		require.NotEmpty(t, sb.PIDs())
		sb.RequireClean(t, lifecycleTimeout)
	})

	t.Run("Pool", func(t *testing.T) {
		sb := plugintestutil.NewSandbox(t, refusing)
		binary, err := os.ReadFile(sb.Binary)
		require.NoError(t, err)
		cache := NewCache(t.TempDir())
		_, err = cache.Put(PluginCacheKey(plugintestutil.ProviderName, solution.PluginKindProvider), "1.0.0", CurrentPlatform(), binary)
		require.NoError(t, err)
		reg := provider.NewRegistry()
		pool := NewPool(context.Background(), NewFetcher(FetcherConfig{Cache: cache, Platform: CurrentPlatform(), BinaryName: "mycli", Logger: logr.Discard()}),
			reg, logr.Discard(), WithIdleTimeout(0))
		t.Cleanup(pool.Shutdown)

		err = pool.Ensure(context.Background(), []solution.PluginDependency{
			{Name: plugintestutil.ProviderName, Kind: solution.PluginKindProvider, Version: "latest"},
		})

		assertRefused(t, sb, err)
		assert.False(t, reg.Has(plugintestutil.ProviderName))
		assert.False(t, pool.Has(plugintestutil.ProviderName))
	})

	t.Run("VersionPool", func(t *testing.T) {
		sb := plugintestutil.NewSandbox(t, refusing)
		reg := provider.NewCompositeRegistry()
		fetcher := &fakePluginFetcher{results: []FetchResult{fixtureResult(sb.Binary)}}
		pool := NewVersionPool(context.Background(), fetcher, reg)
		t.Cleanup(pool.Shutdown)

		acq, err := pool.EnsureAndAcquire(context.Background(), []solution.PluginDependency{
			{Name: plugintestutil.ProviderName, Kind: solution.PluginKindProvider, Catalog: "cat", Version: "1.0.0"},
		})

		assertRefused(t, sb, err)
		assert.Nil(t, acq)
		assert.False(t, reg.HasExternal(plugintestutil.ProviderName, provider.WithCatalogName("cat"), provider.WithRegistrationVersion(semver.MustParse("1.0.0"))))
		assert.Equal(t, 0, pool.Stats().Active+pool.Stats().Idle, "the failed entry is not kept")
	})
}

// The functions that register fetched plugins are all or nothing: when a later
// plugin fails the call, the plugins started before it are stopped and what they
// registered is taken back, so no provider is left backed by a stopped plugin.
func TestProtocolContract_AFailedFetchStopsEveryPluginItStarted(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping plugin test in short mode (requires go build)")
	}
	healthy := filepath.Join(t.TempDir(), "healthy-prov")
	require.NoError(t, os.WriteFile(healthy, buildCachedTestProviderBytes(t), 0o700)) //nolint:gosec // an executable plugin is the point of the test
	healthyResult := FetchResult{Name: "healthy-prov", Kind: solution.PluginKindProvider, Path: healthy, Version: "1.0.0", Catalog: "cat"}

	failures := map[string]struct {
		second  plugintestutil.Config
		refused bool
	}{
		"a plugin the host refuses":  {second: plugintestutil.Config{ProtocolVersion: 1}, refused: true},
		"a plugin that cannot start": {second: plugintestutil.Config{Startup: plugintestutil.StartupExit}},
	}
	for name, failure := range failures {
		t.Run(name, func(t *testing.T) {
			check := func(t *testing.T, sb *plugintestutil.Sandbox, err error) {
				t.Helper()
				require.Error(t, err)
				stage, ok := ErrorStage(err)
				require.True(t, ok)
				if failure.refused {
					assert.True(t, isProtocolRejection(err))
					assert.Equal(t, StageHandshake, stage)
				} else {
					assert.Equal(t, StageSpawn, stage)
				}
				require.NotEmpty(t, sb.PIDs(), "the second plugin was started")
				sb.RequireClean(t, lifecycleTimeout)
			}
			cfg := &ProviderConfig{BinaryName: "cli"}

			t.Run("RegisterFetchedPlugins", func(t *testing.T) {
				sb := plugintestutil.NewSandbox(t, failure.second)
				reg := provider.NewRegistry()

				clients, err := RegisterFetchedPlugins(context.Background(), reg, []FetchResult{healthyResult, fixtureResult(sb.Binary)}, cfg)

				check(t, sb, err)
				assert.Nil(t, clients)
				assert.False(t, reg.Has("healthy-prov"), "the first plugin's provider is taken back")
				assert.False(t, reg.Has(plugintestutil.ProviderName))
			})

			t.Run("RegisterFetchedVersionedPlugins", func(t *testing.T) {
				sb := plugintestutil.NewSandbox(t, failure.second)
				reg := provider.NewCompositeRegistry()

				clients, err := RegisterFetchedVersionedPlugins(context.Background(), reg, []FetchResult{healthyResult, fixtureResult(sb.Binary)}, cfg, nil, nil)

				check(t, sb, err)
				assert.Nil(t, clients)
				assert.False(t, reg.HasExternal("healthy-prov", provider.WithCatalogName("cat")), "the first plugin's provider is taken back")
				assert.False(t, reg.HasExternal(plugintestutil.ProviderName, provider.WithCatalogName("cat")))
			})
		})
	}
}

// The client that is refused stops the plugin itself, so a caller that does not
// look at the error leaves nothing running.
func TestProtocolContract_ClientStopsARefusedPluginByItself(t *testing.T) {
	sb := plugintestutil.NewSandbox(t, plugintestutil.Config{ProtocolVersion: 1})
	client, err := NewClient(sb.Binary)
	require.NoError(t, err)
	t.Cleanup(client.Kill)

	err = client.ConfigureProvider(context.Background(), plugintestutil.ProviderName, ProviderConfig{BinaryName: "cli"})

	var perr *ProtocolVersionError
	require.ErrorAs(t, err, &perr)
	require.NotEmpty(t, sb.PIDs(), "the plugin was started")
	sb.RequireClean(t, lifecycleTimeout)
}

func TestProtocolContract_HandshakeMismatch(t *testing.T) {
	cfg := plugintestutil.Config{HandshakeVersion: 99}

	assertMismatch := func(t *testing.T, sb *plugintestutil.Sandbox, err error) {
		t.Helper()
		var herr *HandshakeVersionError
		require.ErrorAs(t, err, &herr)
		assert.Equal(t, uint(99), herr.Reported)
		assert.Equal(t, uint(1), herr.Expected, "the host requires the provider handshake")
		assert.Equal(t, solution.PluginKindProvider, herr.Kind)
		assert.Equal(t, "lifecycleplugin", herr.Plugin)
		assert.Equal(t, sb.Binary, herr.Path)
		stage, ok := ErrorStage(err)
		require.True(t, ok)
		assert.Equal(t, StageHandshake, stage, "a handshake mismatch is a handshake failure, not a spawn failure")
		for _, fragment := range []string{
			"handshake version 99 announced by plugin \"lifecycleplugin\"",
			"does not match the version 1 this application requires of provider plugins",
			sb.Binary,
			"rebuild the plugin with a scafctl-plugin-sdk release that matches this application",
		} {
			assert.Contains(t, err.Error(), fragment)
		}
		require.NotEmpty(t, sb.PIDs(), "the plugin was started")
		sb.RequireClean(t, lifecycleTimeout)
	}

	t.Run("NewClient", func(t *testing.T) {
		sb := plugintestutil.NewSandbox(t, cfg)
		client, err := NewClient(sb.Binary)
		assert.Nil(t, client)
		assertMismatch(t, sb, err)
	})

	t.Run("RegisterFetchedPlugins keeps the handshake stage", func(t *testing.T) {
		sb := plugintestutil.NewSandbox(t, cfg)
		_, err := RegisterFetchedPlugins(context.Background(), provider.NewRegistry(), []FetchResult{fixtureResult(sb.Binary)}, nil)
		assertMismatch(t, sb, err)
		assert.Contains(t, err.Error(), "loading plugin", "the caller still says which load failed")
	})

	t.Run("discovery skips the plugin with a warning that names it", func(t *testing.T) {
		sb := plugintestutil.NewSandbox(t, cfg)
		var out observedOutput

		clients, err := RegisterPluginProviders(out.context(true, false, 0), provider.NewRegistry(), []string{filepath.Dir(sb.Binary)}, nil)

		require.NoError(t, err)
		assert.Empty(t, clients)
		warning := out.stderr.String()
		assert.Contains(t, warning, "plugin skipped: handshake version 99 announced by plugin \"lifecycleplugin\"")
		assert.Contains(t, warning, sb.Binary)
		sb.RequireClean(t, lifecycleTimeout)
	})
}

func TestProtocolContract_DiscoveryWarnsAboutAPluginThatFailsToStart(t *testing.T) {
	sb := plugintestutil.NewSandbox(t, plugintestutil.Config{Startup: plugintestutil.StartupExit, ExitCode: 7})
	var out observedOutput

	clients, err := DiscoverContext(out.context(true, false, 0), []string{filepath.Dir(sb.Binary)})

	// The writer prefixes warnings with "[warn] " when color is off and keeps
	// go-plugin's diagnosis after it, so only the part after that prefix is
	// asserted here.
	require.NoError(t, err, "a plugin that cannot start never fails discovery")
	assert.Empty(t, clients)
	warning := out.stderr.String()
	assert.True(t, strings.HasPrefix(warning, "[warn] skipping plugin "+sb.Binary+": failed to connect to plugin"), "the warning names the plugin and says why: %q", warning)
	assert.Equal(t, 1, strings.Count(warning, "skipping plugin"), "one warning for the one plugin")
}

// hostTranscript is everything the host learns from a plugin by using it, with
// the parts that differ from process to process left out.
type hostTranscript struct {
	Providers       []string
	DescriptorName  string
	DescriptorVer   string
	Capabilities    []string
	ConfigureFailed bool
	EchoInput       any
	StreamStdout    []string
	StreamStderr    []string
	StreamResult    any
	WhatIf          string
	Dependencies    []string
	StopFailed      bool
}

// exerciseProvider uses every RPC the host can make of a provider plugin.
func exerciseProvider(t *testing.T, ctx context.Context, client *Client) *hostTranscript {
	t.Helper()
	tr := &hostTranscript{}

	var err error
	tr.Providers, err = client.GetProviders(ctx)
	require.NoError(t, err)

	desc, err := client.GetProviderDescriptor(ctx, plugintestutil.ProviderName)
	require.NoError(t, err)
	tr.DescriptorName, tr.DescriptorVer = desc.Name, desc.Version.String()
	for _, c := range desc.Capabilities {
		tr.Capabilities = append(tr.Capabilities, string(c))
	}

	tr.ConfigureFailed = client.ConfigureProvider(ctx, plugintestutil.ProviderName, ProviderConfig{BinaryName: "cli"}) != nil

	out, err := client.ExecuteProvider(ctx, plugintestutil.ProviderName, map[string]any{"id": "unary"})
	require.NoError(t, err)
	tr.EchoInput = normalizeEcho(out.Data)["input"]

	err = client.ExecuteProviderStream(ctx, plugintestutil.ProviderName, map[string]any{"action": plugintestutil.ActionStream}, func(chunk StreamChunk) {
		switch {
		case chunk.Stdout != nil:
			tr.StreamStdout = append(tr.StreamStdout, string(chunk.Stdout))
		case chunk.Stderr != nil:
			tr.StreamStderr = append(tr.StreamStderr, string(chunk.Stderr))
		case chunk.Result != nil:
			tr.StreamResult = normalizeEcho(chunk.Result.Data)
		}
	})
	require.NoError(t, err)

	tr.WhatIf, err = client.DescribeWhatIf(ctx, plugintestutil.ProviderName, map[string]any{})
	require.NoError(t, err)

	tr.Dependencies, err = client.ExtractDependencies(ctx, plugintestutil.ProviderName, map[string]any{})
	require.NoError(t, err)

	tr.StopFailed = client.plugin.StopProvider(ctx, plugintestutil.ProviderName) != nil
	return tr
}

// normalizeEcho drops the fields of an echo that name the process and the call.
func normalizeEcho(data any) map[string]any {
	m, _ := data.(map[string]any)
	out := map[string]any{}
	for k, v := range m {
		if k == "pid" || k == "seq" {
			continue
		}
		out[k] = v
	}
	return out
}

// TestProtocolContract_UnknownFieldsInRequests sends a plugin requests that
// carry fields it has never heard of, as a newer host would. The plugin answers
// as it always does.
func TestProtocolContract_UnknownFieldsInRequests(t *testing.T) {
	sb := plugintestutil.NewSandbox(t, plugintestutil.Config{})
	raw := sb.Dial(t)
	ctx := context.Background()

	unknown := func() []byte {
		var b []byte
		b = protowire.AppendTag(b, 9100, protowire.VarintType)
		b = protowire.AppendVarint(b, 7)
		b = protowire.AppendTag(b, 9101, protowire.BytesType)
		return protowire.AppendString(b, "field-from-a-newer-host")
	}

	getProviders := &proto.GetProvidersRequest{}
	getProviders.ProtoReflect().SetUnknown(unknown())
	providers, err := raw.GetProviders(ctx, getProviders)
	require.NoError(t, err)
	assert.Equal(t, []string{plugintestutil.ProviderName}, providers.GetProviderNames())

	descriptorReq := &proto.GetProviderDescriptorRequest{ProviderName: plugintestutil.ProviderName}
	descriptorReq.ProtoReflect().SetUnknown(unknown())
	descriptor, err := raw.GetProviderDescriptor(ctx, descriptorReq)
	require.NoError(t, err)
	assert.Equal(t, plugintestutil.ProviderName, descriptor.GetDescriptor_().GetName())

	configureReq := &proto.ConfigureProviderRequest{ProviderName: plugintestutil.ProviderName, ProtocolVersion: 99}
	configureReq.ProtoReflect().SetUnknown(unknown())
	configured, err := raw.ConfigureProvider(ctx, configureReq)
	require.NoError(t, err)
	assert.Empty(t, configured.GetError())
	assert.Equal(t, PluginProtocolVersion, configured.GetProtocolVersion(), "the plugin does not mistake a newer host for an error")

	executeReq := &proto.ExecuteProviderRequest{ProviderName: plugintestutil.ProviderName, Input: []byte(`{"id":"unknown-fields"}`)}
	executeReq.ProtoReflect().SetUnknown(unknown())
	executed, err := raw.ExecuteProvider(ctx, executeReq)
	require.NoError(t, err)
	assert.Empty(t, executed.GetError())
	assert.Contains(t, string(executed.GetOutput()), "unknown-fields")

	streamed, err := raw.ExecuteProviderStream(ctx, executeReq)
	require.NoError(t, err)
	chunks := 0
	for {
		_, recvErr := streamed.Recv()
		if recvErr != nil {
			break
		}
		chunks++
	}
	assert.Positive(t, chunks, "the stream carries a result")

	whatIfReq := &proto.DescribeWhatIfRequest{ProviderName: plugintestutil.ProviderName}
	whatIfReq.ProtoReflect().SetUnknown(unknown())
	whatIf, err := raw.DescribeWhatIf(ctx, whatIfReq)
	require.NoError(t, err)
	assert.NotEmpty(t, whatIf.GetDescription())

	depsReq := &proto.ExtractDependenciesRequest{ProviderName: plugintestutil.ProviderName}
	depsReq.ProtoReflect().SetUnknown(unknown())
	_, err = raw.ExtractDependencies(ctx, depsReq)
	require.NoError(t, err)

	stopReq := &proto.StopProviderRequest{ProviderName: plugintestutil.ProviderName}
	stopReq.ProtoReflect().SetUnknown(unknown())
	stopped, err := raw.StopProvider(ctx, stopReq)
	require.NoError(t, err)
	assert.Empty(t, stopped.GetError())
}

// TestProtocolContract_UnknownFieldsInResponses reads what a plugin sends when
// every response carries fields outside the schema, and checks that the plugin
// really sent them and that the host reads the response as if it had not.
func TestProtocolContract_UnknownFieldsInResponses(t *testing.T) {
	sb := plugintestutil.NewSandbox(t, plugintestutil.Config{UnknownFields: true})
	raw := sb.Dial(t)
	ctx := context.Background()

	resp, err := raw.GetProviders(ctx, &proto.GetProvidersRequest{})
	require.NoError(t, err)
	unknown := resp.ProtoReflect().GetUnknown()
	require.NotEmpty(t, unknown, "the plugin sent fields outside the schema")
	fields := unknownFieldNumbers(t, unknown)
	assert.ElementsMatch(t, []protowire.Number{9000, 9001}, fields)

	stream, err := raw.ExecuteProviderStream(ctx, &proto.ExecuteProviderRequest{ProviderName: plugintestutil.ProviderName, Input: []byte(`{"action":"stream"}`)})
	require.NoError(t, err)
	for {
		chunk, recvErr := stream.Recv()
		if recvErr != nil {
			break
		}
		assert.NotEmpty(t, chunk.ProtoReflect().GetUnknown(), "every streamed chunk carries them too")
	}

	client, err := NewClient(sb.Binary)
	require.NoError(t, err)
	t.Cleanup(client.Kill)
	var out observedOutput
	transcript := exerciseProvider(t, out.context(true, false, 1), client)
	assert.Equal(t, []string{plugintestutil.ProviderName}, transcript.Providers)
	assert.Equal(t, []string{"chunk-1\n", "chunk-2\n"}, transcript.StreamStdout)
	assert.Empty(t, out.stderr.String(), "the host says nothing about fields it ignores")
	assert.NotContains(t, out.logged(), "9000")
}

func unknownFieldNumbers(t *testing.T, raw []byte) []protowire.Number {
	t.Helper()
	var numbers []protowire.Number
	for len(raw) > 0 {
		num, typ, n := protowire.ConsumeTag(raw)
		require.GreaterOrEqual(t, n, 0, "malformed tag")
		raw = raw[n:]
		n = protowire.ConsumeFieldValue(num, typ, raw)
		require.GreaterOrEqual(t, n, 0, "malformed value")
		raw = raw[n:]
		numbers = append(numbers, num)
	}
	return numbers
}

func TestProtocolContract_VersionPoolLoadsOlderAndNewerPlugins(t *testing.T) {
	for _, reported := range []int32{2, 3, 4, 99} {
		t.Run(fmt.Sprintf("reports %d", reported), func(t *testing.T) {
			sb := plugintestutil.NewSandbox(t, plugintestutil.Config{ProtocolVersion: reported})
			reg := provider.NewCompositeRegistry()
			fetcher := &fakePluginFetcher{results: []FetchResult{fixtureResult(sb.Binary)}}
			pool := NewVersionPool(context.Background(), fetcher, reg)
			t.Cleanup(pool.Shutdown)

			acq, err := pool.EnsureAndAcquire(context.Background(), []solution.PluginDependency{
				{Name: plugintestutil.ProviderName, Kind: solution.PluginKindProvider, Catalog: "cat", Version: "1.0.0"},
			})

			require.NoError(t, err)
			t.Cleanup(acq.Release)
			assert.True(t, reg.HasExternal(plugintestutil.ProviderName, provider.WithCatalogName("cat"), provider.WithRegistrationVersion(semver.MustParse("1.0.0"))))
			pool.Shutdown()
			sb.RequireClean(t, lifecycleTimeout)
		})
	}
}
