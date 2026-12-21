// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package plugin

import (
	"context"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/oakwood-commons/scafctl/pkg/auth"
	"github.com/oakwood-commons/scafctl/pkg/plugin/plugintestutil"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/secrets"
	"github.com/oakwood-commons/scafctl/pkg/solution"
)

func grantedProviderDep(name string, grants solution.PluginDependency) solution.PluginDependency {
	grants.Name = name
	grants.Kind = solution.PluginKindProvider
	grants.Version = "latest"
	return grants
}

func providerResult(name, path string) FetchResult {
	return FetchResult{Name: name, Kind: solution.PluginKindProvider, Path: path, Version: "1.0.0"}
}

func TestGrantDeclarations(t *testing.T) {
	t.Parallel()

	// The cases below rely on this name being compiled into the host: the
	// fetch skips it, so it never has a result.
	require.True(t, provider.IsBuiltinProvider("static"))

	builtin := grantedProviderDep("static", solution.PluginDependency{AuthHandlers: []string{"builtin-only"}})
	a := grantedProviderDep("alpha", solution.PluginDependency{AuthHandlers: []string{"github"}})
	b := grantedProviderDep("beta", solution.PluginDependency{AuthHandlers: []string{"entra"}})
	aliased := solution.PluginDependency{
		Name: "deploy-one", Kind: solution.PluginKindProvider, Version: "latest",
		Source: &solution.PluginSource{Registry: "registry.example.com/org", Artifact: "deployer"},
	}
	aliasedTwo := aliased
	aliasedTwo.Name = "deploy-two"
	aliasedTwo.Secrets = []string{"two-*"}
	authHandlerDep := solution.PluginDependency{Name: "alpha", Kind: solution.PluginKindAuthHandler, Version: "latest"}

	tests := []struct {
		name    string
		results []FetchResult
		deps    []solution.PluginDependency
		want    []string // declared local name paired to each result; "" for none
		wantNil bool
		wantErr bool
	}{
		{
			name:    "no declarations pairs nothing",
			results: []FetchResult{providerResult("alpha", "/p/alpha")},
			wantNil: true,
		},
		{
			name:    "same order",
			results: []FetchResult{providerResult("alpha", "/p/alpha"), providerResult("beta", "/p/beta")},
			deps:    []solution.PluginDependency{a, b},
			want:    []string{"alpha", "beta"},
		},
		{
			name:    "a provider compiled into the host leaves no result and shifts every later index",
			results: []FetchResult{providerResult("alpha", "/p/alpha"), providerResult("beta", "/p/beta")},
			deps:    []solution.PluginDependency{builtin, a, b},
			want:    []string{"alpha", "beta"},
		},
		{
			name:    "different order",
			results: []FetchResult{providerResult("alpha", "/p/alpha"), providerResult("beta", "/p/beta")},
			deps:    []solution.PluginDependency{b, a},
			want:    []string{"alpha", "beta"},
		},
		{
			name:    "an alias pairs through the artifact the result carries",
			results: []FetchResult{providerResult("deployer", "/p/deployer")},
			deps:    []solution.PluginDependency{a, aliased},
			want:    []string{"deploy-one"},
		},
		{
			name:    "one artifact declared twice pairs in list order",
			results: []FetchResult{providerResult("deployer", "/p/one"), providerResult("deployer", "/p/two")},
			deps:    []solution.PluginDependency{aliased, aliasedTwo},
			want:    []string{"deploy-one", "deploy-two"},
		},
		{
			name:    "a built-in sharing an artifact name never takes a fetched plugin's place",
			results: []FetchResult{providerResult("static", "/p/static")},
			deps: []solution.PluginDependency{
				builtin,
				{Name: "my-static", Kind: solution.PluginKindProvider, Version: "latest", Source: &solution.PluginSource{Artifact: "static"}},
			},
			want: []string{"my-static"},
		},
		{
			name:    "a result that is not a provider needs no declaration",
			results: []FetchResult{{Name: "other", Kind: solution.PluginKindAuthHandler, Path: "/p/other"}, providerResult("alpha", "/p/alpha")},
			deps:    []solution.PluginDependency{a},
			want:    []string{"", "alpha"},
		},
		{
			name:    "an undeclared provider result is refused",
			results: []FetchResult{providerResult("alpha", "/p/alpha"), providerResult("gamma", "/p/gamma")},
			deps:    []solution.PluginDependency{a, b},
			wantErr: true,
		},
		{
			name:    "a declaration of another kind does not pair",
			results: []FetchResult{providerResult("alpha", "/p/alpha")},
			deps:    []solution.PluginDependency{authHandlerDep},
			wantErr: true,
		},
		{
			name:    "more provider results than declarations is refused",
			results: []FetchResult{providerResult("alpha", "/p/one"), providerResult("alpha", "/p/two")},
			deps:    []solution.PluginDependency{a},
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			paired, err := grantDeclarations(tt.results, tt.deps)
			if tt.wantErr {
				require.ErrorIs(t, err, ErrPluginGrantsUnmatched)
				assert.Nil(t, paired)
				return
			}
			require.NoError(t, err)
			if tt.wantNil {
				assert.Nil(t, paired)
				return
			}
			require.Len(t, paired, len(tt.want))
			for i, name := range tt.want {
				if name == "" {
					assert.Nil(t, paired[i], "result %d needs no declaration", i)
					continue
				}
				require.NotNil(t, paired[i], "result %d must be paired", i)
				assert.Equal(t, name, paired[i].Name, "result %d is paired with the wrong declaration", i)
			}
		})
	}
}

func TestGrantDeclarations_UnmatchedErrorNamesThePlugin(t *testing.T) {
	t.Parallel()

	_, err := grantDeclarations(
		[]FetchResult{providerResult("gamma", "/p/gamma")},
		[]solution.PluginDependency{grantedProviderDep("alpha", solution.PluginDependency{})},
	)
	require.ErrorIs(t, err, ErrPluginGrantsUnmatched)
	assert.Contains(t, err.Error(), `"gamma"`)
	assert.Contains(t, err.Error(), "/p/gamma")
}

// grantCapture records the client options each fetched binary is started with.
type grantCapture struct {
	mu   sync.Mutex
	opts map[string][]ClientOption
}

func (g *grantCapture) factory(providers func(path string) []string) ClientFactory {
	return func(path string, opts ...ClientOption) (*Client, error) {
		g.mu.Lock()
		defer g.mu.Unlock()
		if g.opts == nil {
			g.opts = map[string][]ClientOption{}
		}
		g.opts[path] = opts
		return fakeProviderClient(path, providers(path)), nil
	}
}

func (g *grantCapture) grantsOf(t *testing.T, path string) (env, handlers, secretNames []string) {
	t.Helper()
	g.mu.Lock()
	defer g.mu.Unlock()
	opts, ok := g.opts[path]
	require.True(t, ok, "%s must have been started", path)
	deps := EffectiveProviderHostDeps(&HostServiceDeps{}, opts...)
	require.NotNil(t, deps)
	return resolveClientOptions(opts).envGrants, deps.AllowedAuthHandlers, deps.AllowedSecretPatterns
}

func TestRegisterFetchedVersionedPluginsDeps_DroppedBuiltinDoesNotShiftGrants(t *testing.T) {
	t.Parallel()
	require.True(t, provider.IsBuiltinProvider("static"), "the declaration without a result must be a built-in")

	// The built-in declaration carries grants nothing else does, so any shift
	// of the pairing shows up as a plugin holding them.
	deps := []solution.PluginDependency{
		grantedProviderDep("static", solution.PluginDependency{Env: []string{"BUILTIN_VAR"}, AuthHandlers: []string{"builtin-only"}, Secrets: []string{"builtin-secret"}}),
		grantedProviderDep("alpha", solution.PluginDependency{Env: []string{"ALPHA_VAR"}, AuthHandlers: []string{"github"}, Secrets: []string{"alpha-*"}}),
		grantedProviderDep("beta", solution.PluginDependency{Env: []string{"BETA_VAR"}, AuthHandlers: []string{"entra"}, Secrets: []string{"beta-token"}}),
		grantedProviderDep("gamma", solution.PluginDependency{}),
	}
	// What a batch fetch returns: no entry for the built-in.
	results := []FetchResult{
		providerResult("alpha", "/fake/alpha"),
		providerResult("beta", "/fake/beta"),
		providerResult("gamma", "/fake/gamma"),
	}

	var capture grantCapture
	newClient := capture.factory(func(path string) []string { return []string{"prov-" + filepath.Base(path)} })

	clients, err := RegisterFetchedVersionedPluginsDeps(context.Background(), provider.NewCompositeRegistry(), results, deps, nil, newClient, nil)
	require.NoError(t, err)
	require.Len(t, clients, 3)

	env, handlers, secretNames := capture.grantsOf(t, "/fake/alpha")
	assert.Equal(t, []string{"ALPHA_VAR"}, env)
	assert.Equal(t, []string{"github"}, handlers)
	assert.Equal(t, []string{"alpha-*"}, secretNames)

	env, handlers, secretNames = capture.grantsOf(t, "/fake/beta")
	assert.Equal(t, []string{"BETA_VAR"}, env)
	assert.Equal(t, []string{"entra"}, handlers)
	assert.Equal(t, []string{"beta-token"}, secretNames)

	env, handlers, secretNames = capture.grantsOf(t, "/fake/gamma")
	assert.Empty(t, env, "a plugin that declares nothing receives nothing")
	assert.NotNil(t, handlers)
	assert.Empty(t, handlers)
	assert.NotNil(t, secretNames)
	assert.Empty(t, secretNames)
}

func TestRegisterFetchedVersionedPluginsDeps_NoDeclarationsStartsDefaultDeny(t *testing.T) {
	t.Parallel()

	var capture grantCapture
	newClient := capture.factory(func(string) []string { return []string{"prov"} })

	_, err := RegisterFetchedVersionedPluginsDeps(context.Background(), provider.NewCompositeRegistry(),
		[]FetchResult{providerResult("alpha", "/fake/alpha")}, nil, nil, newClient, nil, DenyCredentialOptions()...)
	require.NoError(t, err)

	env, handlers, secretNames := capture.grantsOf(t, "/fake/alpha")
	assert.Empty(t, env)
	assert.NotNil(t, handlers)
	assert.Empty(t, handlers)
	assert.NotNil(t, secretNames)
	assert.Empty(t, secretNames)
}

func TestRegisterFetchedVersionedPluginsDeps_UnmatchedResultStartsNothing(t *testing.T) {
	t.Parallel()

	var capture grantCapture
	newClient := capture.factory(func(string) []string { return []string{"prov"} })

	clients, err := RegisterFetchedVersionedPluginsDeps(context.Background(), provider.NewCompositeRegistry(),
		[]FetchResult{providerResult("alpha", "/fake/alpha"), providerResult("gamma", "/fake/gamma")},
		[]solution.PluginDependency{grantedProviderDep("alpha", solution.PluginDependency{AuthHandlers: []string{"github"}})},
		nil, newClient, nil)
	require.ErrorIs(t, err, ErrPluginGrantsUnmatched)
	assert.Nil(t, clients)

	stage, ok := ErrorStage(err)
	require.True(t, ok)
	assert.Equal(t, StageSpawn, stage)

	capture.mu.Lock()
	defer capture.mu.Unlock()
	assert.Empty(t, capture.opts, "no process may start when any result cannot be paired")
}

func TestRegisterFetchedPluginsDeps_UnmatchedResultStartsNothing(t *testing.T) {
	t.Parallel()

	// The paths do not exist: reaching the spawn would fail with a different
	// error, so ErrPluginGrantsUnmatched proves the check ran first.
	clients, err := RegisterFetchedPluginsDeps(context.Background(), provider.NewRegistry(),
		[]FetchResult{providerResult("alpha", "/nonexistent/alpha"), providerResult("gamma", "/nonexistent/gamma")},
		[]solution.PluginDependency{grantedProviderDep("alpha", solution.PluginDependency{})},
		nil)
	require.ErrorIs(t, err, ErrPluginGrantsUnmatched)
	assert.Nil(t, clients)

	stage, ok := ErrorStage(err)
	require.True(t, ok)
	assert.Equal(t, StageSpawn, stage)
}

// TestRealBinary_RegisterFetchedPluginsDeps_DroppedBuiltinDoesNotShiftGrants
// proves, against real plugin processes, that each plugin started from a batch
// fetch holds the auth handlers its own declaration grants even though the
// built-in declaration ahead of it has no result.
func TestRealBinary_RegisterFetchedPluginsDeps_DroppedBuiltinDoesNotShiftGrants(t *testing.T) {
	if testing.Short() {
		t.Skip("requires go build + real process")
	}

	require.True(t, provider.IsBuiltinProvider("static"), "the declaration without a result must be a built-in")

	reg := auth.NewRegistry()
	require.NoError(t, reg.Register(auth.NewMockHandler("github")))
	require.NoError(t, reg.Register(auth.NewMockHandler("entra")))
	ctx := secrets.WithStore(auth.WithRegistry(context.Background(), reg), secrets.NewMockStore())
	base := AuthClientOptsFromContext(ctx)

	sandbox := plugintestutil.NewDetachedSandbox(t, plugintestutil.Config{})
	t.Setenv("TMPDIR", sandbox.Dir)

	// The built-in declaration holds every handler, so a shifted pairing would
	// hand its grants to the first plugin and the first plugin's to the second.
	deps := []solution.PluginDependency{
		grantedProviderDep("static", solution.PluginDependency{AuthHandlers: []string{"entra", "github"}}),
		grantedProviderDep("deployer", solution.PluginDependency{AuthHandlers: []string{"github"}}),
		grantedProviderDep("reporter", solution.PluginDependency{AuthHandlers: []string{"entra"}}),
	}
	results := []FetchResult{
		providerResult("deployer", sandbox.Binary),
		providerResult("reporter", sandbox.Binary),
	}

	clients, err := RegisterFetchedPluginsDeps(ctx, provider.NewRegistry(), results, deps, nil, base...)
	require.NoError(t, err)
	require.Len(t, clients, 2)
	t.Cleanup(func() {
		for _, c := range clients {
			c.Kill()
		}
	})

	handlersOf := func(c *Client) []any {
		require.NoError(t, c.ConfigureProvider(ctx, plugintestutil.ProviderName, ProviderConfig{}))
		out, execErr := c.ExecuteProvider(ctx, plugintestutil.ProviderName, map[string]any{"action": plugintestutil.ActionAuthHandlers})
		require.NoError(t, execErr)
		data, ok := out.Data.(map[string]any)
		require.True(t, ok, "fixture output should decode to a map, got %T", out.Data)
		require.Nil(t, data["error"])
		handlers, _ := data["handlers"].([]any)
		return handlers
	}

	assert.ElementsMatch(t, []any{"github"}, handlersOf(clients[0]), "the first plugin holds only its own grant")
	assert.ElementsMatch(t, []any{"entra"}, handlersOf(clients[1]), "the second plugin holds only its own grant")

	for _, c := range clients {
		c.Kill()
	}
	sandbox.RequireClean(t, 5*time.Second)
}
