// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package plugin

import (
	"context"
	"errors"
	"os"
	"testing"

	"github.com/Masterminds/semver/v3"
	"github.com/go-logr/logr"
	"github.com/oakwood-commons/scafctl/pkg/auth"
	"github.com/oakwood-commons/scafctl/pkg/plugin/identity"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// These tests cover what every way of starting a plugin does with a plugin the
// host refuses because of the protocol version it reports. They run against
// in-process plugins; protocol_contract_test.go repeats the important ones
// against a real plugin process, where a refused plugin must also leave no
// process, socket or directory behind.

// rejectionFor returns the error the version check produces for a provider
// plugin that reports version 1.
func rejectionFor(t *testing.T, name string) error {
	t.Helper()
	err := isolatedPeer(name, "/plugins/"+name).verifyProtocol(context.Background(), solution.PluginKindProvider, 1)
	require.Error(t, err)
	return err
}

// refusingPlugin is a pooled stub whose ConfigureProvider answers with err.
type refusingPlugin struct {
	*stubPoolProviderPlugin

	err error
}

func (p *refusingPlugin) ConfigureProvider(context.Context, string, ProviderConfig) error {
	return p.err
}

// refusingHandlerPlugin is an auth handler plugin that configures every handler
// but the one named by refuse, which it answers with err.
type refusingHandlerPlugin struct {
	*MockAuthHandlerPlugin

	refuse string
	err    error
}

func (p *refusingHandlerPlugin) ConfigureAuthHandler(ctx context.Context, name string, cfg ProviderConfig) error {
	if name == p.refuse {
		return p.err
	}
	return p.MockAuthHandlerPlugin.ConfigureAuthHandler(ctx, name, cfg)
}

func requireRefused(t *testing.T, err error, plugin string) {
	t.Helper()
	require.Error(t, err)
	var perr *ProtocolVersionError
	require.ErrorAs(t, err, &perr)
	assert.Equal(t, plugin, perr.Plugin)
	stage, ok := ErrorStage(err)
	require.True(t, ok, "a refused plugin reads as a handshake failure")
	assert.Equal(t, StageHandshake, stage)
}

func TestClient_ConfigureProvider_StopsARefusedPlugin(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		configureErr error
		wantRemoved  bool
	}{
		"refused":                             {configureErr: rejectionFor(t, "old"), wantRemoved: true},
		"configure failed for another reason": {configureErr: errors.New("bad settings")},
		"configured":                          {},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			socketDir := t.TempDir()
			client := &Client{plugin: &MockProviderPlugin{configureErr: tt.configureErr}, name: "old", socketDir: socketDir}

			err := client.ConfigureProvider(context.Background(), "old", ProviderConfig{})

			if tt.configureErr == nil {
				require.NoError(t, err)
			} else {
				require.ErrorIs(t, err, tt.configureErr)
			}
			_, statErr := os.Stat(socketDir)
			if tt.wantRemoved {
				assert.True(t, os.IsNotExist(statErr), "the refused plugin's socket directory is removed by the call itself")
			} else {
				assert.NoError(t, statErr, "any other outcome leaves the plugin running")
			}
		})
	}
}

func TestAuthHandlerClient_ConfigureAuthHandler_StopsARefusedPlugin(t *testing.T) {
	t.Parallel()

	refusal := withStage(StageHandshake, &ProtocolVersionError{Plugin: "entra", Kind: solution.PluginKindAuthHandler, Reported: 1, Min: 2, Newest: 3})
	tests := map[string]struct {
		configureErr error
		wantRemoved  bool
	}{
		"refused":                             {configureErr: refusal, wantRemoved: true},
		"configure failed for another reason": {configureErr: errors.New("bad settings")},
		"configured":                          {},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			socketDir := t.TempDir()
			client := &AuthHandlerClient{plugin: &MockAuthHandlerPlugin{configureErr: tt.configureErr}, name: "entra", socketDir: socketDir}

			err := client.ConfigureAuthHandler(context.Background(), "entra", ProviderConfig{})

			if tt.configureErr == nil {
				require.NoError(t, err)
			} else {
				require.ErrorIs(t, err, tt.configureErr)
			}
			_, statErr := os.Stat(socketDir)
			if tt.wantRemoved {
				assert.True(t, os.IsNotExist(statErr), "the refused plugin's socket directory is removed by the call itself")
			} else {
				assert.NoError(t, statErr)
			}
		})
	}
}

func TestPool_Spawn_RefusesAPluginTheHostDoesNotSupport(t *testing.T) {
	t.Parallel()

	setup := func(t *testing.T, configureErr error) (*Pool, *provider.Registry) {
		t.Helper()
		cache := NewCache(t.TempDir())
		platform := CurrentPlatform()
		_, err := cache.Put(PluginCacheKey("exec", solution.PluginKindProvider), "1.0.0", platform, []byte("bin"))
		require.NoError(t, err)
		fetcher := NewFetcher(FetcherConfig{Cache: cache, Platform: platform, BinaryName: "mycli", Logger: logr.Discard()})

		reg := provider.NewRegistry()
		pool := NewPool(context.Background(), fetcher, reg, logr.Discard(), WithIdleTimeout(0),
			WithClientSpawner(func(string, ...ClientOption) (*Client, error) {
				refusing := &refusingPlugin{
					stubPoolProviderPlugin: &stubPoolProviderPlugin{name: "exec", providers: []string{"git", "exec"}, version: "1.0.0"},
					err:                    configureErr,
				}
				return NewClientFromPlugin(refusing, "exec"), nil
			}))
		t.Cleanup(pool.Shutdown)
		return pool, reg
	}
	dep := solution.PluginDependency{Name: "exec", Kind: solution.PluginKindProvider, Version: "latest"}

	t.Run("a refused plugin fails the load and leaves nothing registered", func(t *testing.T) {
		t.Parallel()
		pool, reg := setup(t, rejectionFor(t, "exec"))

		err := pool.Ensure(context.Background(), []solution.PluginDependency{dep})

		requireRefused(t, err, "exec")
		assert.False(t, reg.Has("git"), "the provider registered before the refusal is taken back")
		assert.False(t, reg.Has("exec"))
		assert.False(t, pool.Has("exec"), "the failed entry is not kept")
	})

	t.Run("a plugin that fails to configure for another reason still loads", func(t *testing.T) {
		t.Parallel()
		pool, reg := setup(t, errors.New("bad settings"))

		require.NoError(t, pool.Ensure(context.Background(), []solution.PluginDependency{dep}))

		assert.True(t, reg.Has("git"))
		assert.True(t, reg.Has("exec"))
	})
}

func TestPool_EnsureProvider_CacheOnly_RefusesAPluginTheHostDoesNotSupport(t *testing.T) {
	t.Parallel()

	cacheDir := t.TempDir()
	_, err := NewCache(cacheDir).Put("acme-echo", "1.0.0", CurrentPlatform(), []byte("bin"))
	require.NoError(t, err)

	reg := provider.NewRegistry()
	pool := NewPool(context.Background(), nil, reg, logr.Discard(), WithIdleTimeout(0),
		WithClientSpawner(func(string, ...ClientOption) (*Client, error) {
			refusing := &refusingPlugin{
				stubPoolProviderPlugin: &stubPoolProviderPlugin{name: "acme-echo", providers: []string{"acme-echo", "acme-extra"}, version: "1.0.0"},
				err:                    rejectionFor(t, "acme-echo"),
			}
			return NewClientFromPlugin(refusing, "acme-echo"), nil
		}))
	defer pool.Shutdown()

	_, _, err = pool.EnsureProvider(context.Background(), PoolProviderOptions{Name: "acme-echo", CacheDir: cacheDir})

	requireRefused(t, err, "acme-echo")
	assert.False(t, reg.Has("acme-echo"))
	assert.False(t, reg.Has("acme-extra"))
	assert.False(t, pool.Has("acme-echo"))
}

func TestVersionPool_StartAndRegister_RefusesAPluginTheHostDoesNotSupport(t *testing.T) {
	t.Parallel()

	dep := solution.PluginDependency{Name: "plugin", Catalog: "official"}
	result := FetchResult{Path: "/fake/plugin", Version: "1.2.3"}
	newEntry := func() *poolEntry {
		return &poolEntry{
			dep:     dep,
			id:      identity.NewPluginIdentity("plugin", "official"),
			version: semver.MustParse("1.2.3"),
		}
	}
	// wrappers yields a distinct fake per provider; only "exec" fails to configure.
	wrappers := func(execErr error) wrapperFactory {
		return func(_ pluginClient, name string, _ ...WrapperOption) (registrableProvider, error) {
			w := &fakeRegistrableProvider{name: name}
			if name == "exec" {
				w.configErr = execErr
			}
			return w, nil
		}
	}

	t.Run("the entry dies, the client is killed and the registrations are retracted", func(t *testing.T) {
		t.Parallel()
		reg := &fakeProviderRegistry{}
		fc := &fakePluginClient{providers: []string{"git", "exec", "never-reached"}}
		vp := NewVersionPool(context.Background(), nil, reg)
		vp.opts.newClient = func(string, ...ClientOption) (pluginClient, error) { return fc, nil }
		vp.opts.newWrapper = wrappers(rejectionFor(t, "plugin"))
		entry := newEntry()

		vp.startAndRegister(context.Background(), entry, result)

		assert.Equal(t, entryDead, entry.state)
		requireRefused(t, entry.err, "plugin")
		assert.Equal(t, 1, fc.killCount(), "the refused plugin is stopped")
		assert.Nil(t, entry.client)
		assert.Empty(t, entry.registeredProviders)
		assert.Equal(t, []string{"git", "exec"}, reg.unregisteredNames(), "both registered providers are taken back, the one never reached is not touched")
		assert.Len(t, reg.registered, 2, "providers after the refusal are never registered")
	})

	t.Run("a plugin that fails to configure for another reason still loads", func(t *testing.T) {
		t.Parallel()
		reg := &fakeProviderRegistry{}
		fc := &fakePluginClient{providers: []string{"git", "exec"}}
		vp := NewVersionPool(context.Background(), nil, reg)
		vp.opts.newClient = func(string, ...ClientOption) (pluginClient, error) { return fc, nil }
		vp.opts.newWrapper = wrappers(errors.New("bad settings"))
		entry := newEntry()

		vp.startAndRegister(context.Background(), entry, result)

		assert.Equal(t, entryReady, entry.state)
		assert.Equal(t, []string{"git"}, entry.registeredProviders)
		assert.Equal(t, 0, fc.killCount())
		assert.Empty(t, reg.unregisteredNames())
	})
}

func TestRegisterFetchedVersionedPlugins_RefusesAPluginTheHostDoesNotSupport(t *testing.T) {
	t.Parallel()

	registry := provider.NewCompositeRegistry()
	results := []FetchResult{{Name: "acme", Kind: solution.PluginKindProvider, Path: "/fake/acme", Version: "1.0.0", Catalog: "cat"}}
	refusing := &refusingPlugin{
		stubPoolProviderPlugin: &stubPoolProviderPlugin{name: "acme", providers: []string{"acme", "acme-extra"}, version: "1.0.0"},
		err:                    rejectionFor(t, "acme"),
	}

	clients, err := RegisterFetchedVersionedPlugins(context.Background(), registry, results, &ProviderConfig{},
		func(string, ...ClientOption) (*Client, error) { return NewClientFromPlugin(refusing, "acme"), nil }, nil)

	requireRefused(t, err, "acme")
	assert.Nil(t, clients)
	for _, name := range []string{"acme", "acme-extra"} {
		assert.False(t, registry.HasExternal(name, provider.WithCatalogName("cat")), "%s is not left registered against a stopped plugin", name)
	}
}

func TestConfigureAndRegisterAuthHandlers_RefusesAPluginTheHostDoesNotSupport(t *testing.T) {
	t.Parallel()

	refused := func(reported int32) error {
		return isolatedPeer("entra", "/plugins/entra").verifyProtocol(context.Background(), solution.PluginKindAuthHandler, reported)
	}
	handlers := []AuthHandlerInfo{{Name: "handler-a", DisplayName: "A"}, {Name: "handler-b", DisplayName: "B"}}

	t.Run("every handler of the plugin is taken back and the call fails", func(t *testing.T) {
		t.Parallel()
		reg := auth.NewRegistry()
		client := &AuthHandlerClient{plugin: &MockAuthHandlerPlugin{configureErr: refused(1)}, name: "entra"}

		registered, err := configureAndRegisterAuthHandlers(context.Background(), reg, client, handlers, &ProviderConfig{BinaryName: "cli"})

		var perr *ProtocolVersionError
		require.ErrorAs(t, err, &perr)
		assert.Equal(t, solution.PluginKindAuthHandler, perr.Kind)
		stage, ok := ErrorStage(err)
		require.True(t, ok)
		assert.Equal(t, StageHandshake, stage)
		assert.Nil(t, registered)
		assert.False(t, reg.Has("handler-a"))
		assert.False(t, reg.Has("handler-b"))
		assert.Empty(t, client.ensureAndSnapshotWrappers(nil), "no handler of the refused plugin stays attached to its client")
	})

	t.Run("a handler registered before the refusal is taken back from the registry and the client", func(t *testing.T) {
		t.Parallel()
		reg := auth.NewRegistry()
		mock := &refusingHandlerPlugin{MockAuthHandlerPlugin: &MockAuthHandlerPlugin{}, refuse: "handler-b", err: refused(1)}
		client := &AuthHandlerClient{plugin: mock, name: "entra"}

		registered, err := configureAndRegisterAuthHandlers(context.Background(), reg, client, handlers, &ProviderConfig{BinaryName: "cli"})

		require.Error(t, err)
		assert.True(t, isProtocolRejection(err))
		assert.Nil(t, registered)
		assert.False(t, reg.Has("handler-a"), "the handler configured before the refusal is taken back")
		assert.False(t, reg.Has("handler-b"))
		assert.Empty(t, client.ensureAndSnapshotWrappers(nil), "neither handler stays attached to the client")
	})

	t.Run("a plugin that fails to configure for another reason still registers", func(t *testing.T) {
		t.Parallel()
		reg := auth.NewRegistry()
		client := &AuthHandlerClient{plugin: &MockAuthHandlerPlugin{configureErr: errors.New("bad settings")}, name: "entra"}

		registered, err := configureAndRegisterAuthHandlers(context.Background(), reg, client, handlers, &ProviderConfig{BinaryName: "cli"})

		require.NoError(t, err)
		assert.Equal(t, []string{"handler-a", "handler-b"}, registered)
	})

	t.Run("a plugin configured with no config is never asked, so never refused", func(t *testing.T) {
		t.Parallel()
		reg := auth.NewRegistry()
		client := &AuthHandlerClient{plugin: &MockAuthHandlerPlugin{configureErr: refused(1)}, name: "entra"}

		registered, err := configureAndRegisterAuthHandlers(context.Background(), reg, client, handlers, nil)

		require.NoError(t, err)
		assert.Len(t, registered, 2)
	})
}

func TestConfigureLazyWrapper_RefusesAPluginTheHostDoesNotSupport(t *testing.T) {
	t.Parallel()

	refusal := isolatedPeer("entra", "/plugins/entra").verifyProtocol(context.Background(), solution.PluginKindAuthHandler, 1)
	cfg := LazyAuthHandlerConfig{Name: "entra", PluginCfg: &ProviderConfig{BinaryName: "cli"}}

	t.Run("refused", func(t *testing.T) {
		t.Parallel()
		client := &AuthHandlerClient{plugin: &MockAuthHandlerPlugin{configureErr: refusal}}

		wrapper, err := configureLazyWrapper(context.Background(), client, AuthHandlerInfo{Name: "entra"}, cfg)

		require.Error(t, err)
		assert.True(t, isProtocolRejection(err))
		assert.Nil(t, wrapper)
	})

	t.Run("configure failed for another reason", func(t *testing.T) {
		t.Parallel()
		client := &AuthHandlerClient{plugin: &MockAuthHandlerPlugin{configureErr: errors.New("bad settings")}}

		wrapper, err := configureLazyWrapper(context.Background(), client, AuthHandlerInfo{Name: "entra"}, cfg)

		require.NoError(t, err)
		assert.NotNil(t, wrapper, "the wrapper is returned unconfigured, as before")
	})
}
