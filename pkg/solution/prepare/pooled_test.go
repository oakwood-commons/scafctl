// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package prepare

import (
	"context"
	"errors"
	"fmt"
	"os"
	"testing"

	"github.com/Masterminds/semver/v3"
	"github.com/oakwood-commons/scafctl/pkg/action"
	"github.com/oakwood-commons/scafctl/pkg/catalog/catalogindex"
	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/plugin"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/provider/builtin/solutionprovider"
	"github.com/oakwood-commons/scafctl/pkg/provider/executionregistry"
	"github.com/oakwood-commons/scafctl/pkg/provider/official"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/solution/bundler"
	"github.com/oakwood-commons/scafctl/pkg/solution/load"
	"github.com/oakwood-commons/scafctl/pkg/solution/source"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// stagePooledTest stages a minimal solution from src (with a lock layer when
// withLock) and gives it a private workspace directory so tests can observe
// cleanup.
func stagePooledTest(t *testing.T, src source.Classification, withLock bool) *Staged {
	t.Helper()
	ms := &load.MaterializedSolution{Solution: minimalSolution(), Source: src}
	if withLock {
		ms.Lock = fmt.Appendf(nil, `{"version":%d}`, bundler.LockFileVersion)
	}
	staged, err := Stage(context.Background(), ms, StageOptions{Entrypoint: EntrypointMCP})
	require.NoError(t, err)
	_, err = staged.EnsureWorkspace()
	require.NoError(t, err)
	t.Cleanup(staged.Cleanup)
	return staged
}

func pooledTestOptions(mode LockMode) PooledOptions {
	return PooledOptions{
		Shared:   provider.NewCompositeRegistry(),
		Resolver: (*catalogindex.Index)(nil),
		LockMode: mode,
	}
}

func TestNewPooled_NilStaged(t *testing.T) {
	t.Parallel()

	p, err := NewPooled(context.Background(), nil, pooledTestOptions(LockModeStrict))
	require.ErrorIs(t, err, errStageNilSolution)
	assert.Nil(t, p)

	p, err = NewPooled(context.Background(), &Staged{}, pooledTestOptions(LockModeStrict))
	require.ErrorIs(t, err, errStageNilSolution)
	assert.Nil(t, p)
}

func TestNewPooled_ErrorCleansUpStaged(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		opts    PooledOptions
		wantErr error
	}{
		{
			name:    "nil composite registry",
			opts:    PooledOptions{Resolver: (*catalogindex.Index)(nil), LockMode: LockModeStrict},
			wantErr: errNilCompositeRegistry,
		},
		{
			name:    "nil alias resolver",
			opts:    PooledOptions{Shared: provider.NewCompositeRegistry(), LockMode: LockModeStrict},
			wantErr: errNilAliasResolver,
		},
		{
			name:    "invalid lock mode",
			opts:    pooledTestOptions(LockMode(99)),
			wantErr: errInvalidLockMode,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			staged := stagePooledTest(t, localFile("solution.yaml"), false)

			p, err := NewPooled(context.Background(), staged, tt.opts)
			require.ErrorIs(t, err, tt.wantErr)
			assert.Nil(t, p)
			assert.NoDirExists(t, staged.SolutionDir, "staged directory must be removed on error")
		})
	}
}

func TestNewPooled_LockMode(t *testing.T) {
	t.Parallel()

	catalogRef := source.Classification{Kind: source.KindBareName, Ref: "my-app"}
	tests := []struct {
		name     string
		src      source.Classification
		withLock bool
		mode     LockMode
		want     LockMode
	}{
		{name: "auto local without lock", src: localFile("solution.yaml"), mode: LockModeAuto, want: LockModeBestEffort},
		{name: "auto local with lock", src: localFile("solution.yaml"), withLock: true, mode: LockModeAuto, want: LockModeBestEffort},
		{name: "auto catalog with lock", src: catalogRef, withLock: true, mode: LockModeAuto, want: LockModeStrict},
		{name: "auto catalog without lock", src: catalogRef, mode: LockModeAuto, want: LockModeBestEffort},
		{name: "explicit mode wins", src: catalogRef, withLock: true, mode: LockModeConstrained, want: LockModeConstrained},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			staged := stagePooledTest(t, tt.src, tt.withLock)

			p, err := NewPooled(context.Background(), staged, pooledTestOptions(tt.mode))
			require.NoError(t, err)
			t.Cleanup(p.Release)
			assert.Equal(t, tt.want, p.LockMode)
		})
	}
}

func TestNewPooled_Success(t *testing.T) {
	t.Parallel()

	staged := stagePooledTest(t, localFile("solution.yaml"), false)
	p, err := NewPooled(context.Background(), staged, pooledTestOptions(LockModeAuto))
	require.NoError(t, err)
	require.NotNil(t, p.Registry)
	assert.Same(t, staged, p.Staged)

	dir, ok := provider.SolutionDirectoryFromContext(p.Context(context.Background()))
	require.True(t, ok)
	assert.Equal(t, staged.SolutionDir, dir)

	var order []string
	p.OnRelease(func() {
		order = append(order, "first")
		assert.DirExists(t, staged.SolutionDir, "OnRelease functions run before the staged directory is removed")
	})
	p.OnRelease(nil)
	p.OnRelease(func() { order = append(order, "second") })

	p.Release()
	p.Release()
	assert.Equal(t, []string{"second", "first"}, order, "OnRelease functions run once, in reverse order")
	_, statErr := os.Stat(staged.SolutionDir)
	assert.True(t, os.IsNotExist(statErr), "Release removes the staged directory")
}

func TestPooled_ReleaseNil(t *testing.T) {
	t.Parallel()

	var p *Pooled
	assert.NotPanics(t, p.Release)
}

func TestLockMode_Auto(t *testing.T) {
	t.Parallel()

	assert.Equal(t, LockModeAuto, LockMode(0), "zero value is auto")
	assert.False(t, LockModeAuto.IsValid())
	assert.Equal(t, "auto", LockModeAuto.String())
	assert.Equal(t, LockModeStrict, LockModeAuto.OrDefault())
}

// denyPolicy returns a runtime provider policy that denies the given
// provider patterns.
func denyPolicy(t *testing.T, denied ...string) *solutionprovider.RuntimeProviderPolicy {
	t.Helper()
	cfg := &config.Config{Providers: config.ProvidersPolicyConfig{Denied: denied}}
	policy, err := solutionprovider.ResolveRuntimeProviderPolicy(config.WithConfig(context.Background(), cfg), cfg, official.NewRegistryFrom(nil))
	require.NoError(t, err)
	require.True(t, policy.HasRestrictions())
	return policy
}

func TestNewPooled_PolicyDeniesProvider(t *testing.T) {
	t.Parallel()

	staged := stagePooledTest(t, localFile("solution.yaml"), false)
	staged.Solution.Spec.Workflow = &action.Workflow{
		Actions: map[string]*action.Action{"cmd": {Provider: "exec"}},
	}
	opts := pooledTestOptions(LockModeBestEffort)
	opts.Policy = denyPolicy(t, "exec")

	p, err := NewPooled(context.Background(), staged, opts)
	require.ErrorIs(t, err, solutionprovider.ErrProviderPolicy)
	assert.Nil(t, p)
	assert.NoDirExists(t, staged.SolutionDir, "staged directory must be removed on policy denial")
}

func TestPolicyCheckedAcquire(t *testing.T) {
	t.Parallel()

	dep := func(name string) solution.PluginDependency {
		return solution.PluginDependency{Name: name, Kind: solution.PluginKindProvider, Catalog: official.CatalogName, Version: "1.0.0"}
	}
	errAcquire := errors.New("spawn failed")

	tests := []struct {
		name        string
		deps        []solution.PluginDependency
		acquireErr  error
		wantErrIs   error
		wantCalled  bool
		wantRelease bool
	}{
		{
			name:       "allowed dependency is acquired",
			deps:       []solution.PluginDependency{dep("echo")},
			wantCalled: true,
		},
		{
			name:      "denied dependency is rejected before acquire",
			deps:      []solution.PluginDependency{dep("echo"), dep("blocked")},
			wantErrIs: solutionprovider.ErrProviderPolicy,
		},
		{
			name:       "acquire error is returned",
			deps:       []solution.PluginDependency{dep("echo")},
			acquireErr: errAcquire,
			wantErrIs:  errAcquire,
			wantCalled: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			called, released := false, false
			acquire := func(_ context.Context, deps []solution.PluginDependency) (*plugin.Acquisition, error) {
				called = true
				if tt.acquireErr != nil {
					return nil, tt.acquireErr
				}
				return plugin.NewAcquisition(deps, func() { released = true }), nil
			}

			acq, err := policyCheckedAcquire(acquire, denyPolicy(t, "blocked"))(context.Background(), tt.deps)
			assert.Equal(t, tt.wantCalled, called)
			if tt.wantErrIs != nil {
				require.ErrorIs(t, err, tt.wantErrIs)
				assert.Nil(t, acq)
				return
			}
			require.NoError(t, err)
			require.NotNil(t, acq)
			assert.Equal(t, tt.deps, acq.Deps)
			acq.Release()
			assert.True(t, released)
		})
	}
}

// taggedProvider is a mockProvider whose Execute output identifies the
// registered instance.
type taggedProvider struct {
	mockProvider
	tag string
}

func (p *taggedProvider) Execute(_ context.Context, _ any) (*provider.Output, error) {
	return &provider.Output{Data: p.tag}, nil
}

func tagOf(t *testing.T, p provider.Provider) string {
	t.Helper()
	out, err := p.Execute(context.Background(), nil)
	require.NoError(t, err)
	tag, _ := out.Data.(string)
	return tag
}

func TestPooled_ChildProviderRegistry(t *testing.T) {
	t.Parallel()

	shared := provider.NewCompositeRegistry()
	require.NoError(t, shared.RegisterBase(&taggedProvider{mockProvider{name: "cel"}, "builtin-cel"}))
	require.NoError(t, shared.RegisterBase(&taggedProvider{mockProvider{name: "shadow"}, "builtin-shadow"}))
	for _, name := range []string{"ext", "shadow"} {
		require.NoError(t, shared.RegisterExternal(
			&taggedProvider{mockProvider{name: name}, "external-" + name},
			provider.WithCatalogName(official.CatalogName),
			provider.WithRegistrationVersion(semver.MustParse("1.2.0")),
		))
	}
	dep := func(name string) solution.PluginDependency {
		return solution.PluginDependency{Name: name, Kind: solution.PluginKindProvider, Catalog: official.CatalogName, Version: "1.2.0"}
	}
	p := &Pooled{Registry: executionregistry.NewExecutionRegistry(shared, map[string]solution.PluginDependency{
		"myext":   dep("ext"),
		"shadow":  dep("shadow"),
		"missing": dep("missing"),
	})}

	t.Run("with base", func(t *testing.T) {
		t.Parallel()
		reg := p.ChildProviderRegistry(shared.Base())

		aliased, ok := reg.Get("myext")
		require.True(t, ok, "a resolved provider is registered under the solution's name for it")
		assert.Equal(t, "myext", aliased.Descriptor().Name)
		assert.Equal(t, "external-ext", tagOf(t, aliased))

		shadow, ok := reg.Get("shadow")
		require.True(t, ok)
		assert.Equal(t, "external-shadow", tagOf(t, shadow), "a resolved provider wins over a same-named base provider")

		cel, ok := reg.Get("cel")
		require.True(t, ok)
		assert.Equal(t, "builtin-cel", tagOf(t, cel))

		assert.False(t, reg.Has("missing"), "a resolved name that is not registered is omitted")
		assert.False(t, reg.Has("ext"), "external providers are only reachable by the solution's name")
	})

	t.Run("nil base", func(t *testing.T) {
		t.Parallel()
		reg := p.ChildProviderRegistry(nil)
		assert.ElementsMatch(t, []string{"myext", "shadow"}, reg.List())
	})
}
