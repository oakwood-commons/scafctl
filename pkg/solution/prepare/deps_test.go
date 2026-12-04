package prepare

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"testing"

	"github.com/Masterminds/semver/v3"
	"github.com/oakwood-commons/scafctl/pkg/catalog"
	"github.com/oakwood-commons/scafctl/pkg/provider/official"
	"github.com/oakwood-commons/scafctl/pkg/resolver"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/solution/bundler"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeAliasResolver maps a lowercased OCI origin to a catalog alias, standing in
// for a *catalogindex.Index in tests that only exercise AliasForRegistry.
type fakeAliasResolver map[string]string

func (f fakeAliasResolver) AliasForRegistry(origin string) (string, bool) {
	alias, ok := f[strings.ToLower(origin)]
	return alias, ok
}

// resolvedInfo builds an ArtifactInfo carrying the catalog and version a
// successful ResolvePlugin would return.
func resolvedInfo(cat, version string) catalog.ArtifactInfo {
	return catalog.ArtifactInfo{
		Catalog:   cat,
		Reference: catalog.Reference{Version: semver.MustParse(version)},
	}
}

// solReferencing builds a solution whose resolvers reference refs and whose
// bundle.plugins holds plugins.
func solReferencing(refs []string, plugins ...solution.PluginDependency) *solution.Solution {
	sol := &solution.Solution{}
	if len(refs) > 0 {
		sol.Spec.Resolvers = make(map[string]*resolver.Resolver, len(refs))
		for _, ref := range refs {
			sol.Spec.Resolvers["r-"+ref] = &resolver.Resolver{
				Name:    "r-" + ref,
				Resolve: &resolver.ResolvePhase{With: []resolver.ProviderSource{{Provider: ref}}},
			}
		}
	}
	sol.Bundle.Plugins = plugins
	return sol
}

// testOfficialRegistry lists "terraform" as the only official provider.
func testOfficialRegistry() *official.Registry {
	return official.NewRegistryFrom([]official.Provider{{Name: "terraform", DefaultVersion: ">=1.0.0"}})
}

func TestEffectiveProviderDependencies(t *testing.T) {
	t.Parallel()

	echo := solution.PluginDependency{Name: "echo", Kind: solution.PluginKindProvider, Version: "^1.0.0"}
	strategy := executionRegistryStrategy{
		isHostProvided: func(name string) bool { return name == "cel" },
		official:       official.NewView(testOfficialRegistry(), nil),
	}

	t.Run("nil solution has no dependencies", func(t *testing.T) {
		t.Parallel()
		got, err := effectiveProviderDependencies(nil, strategy)
		require.NoError(t, err)
		assert.Nil(t, got)
	})

	t.Run("declared non-official short name stays catalogless for the chain", func(t *testing.T) {
		t.Parallel()
		got, err := effectiveProviderDependencies(solReferencing([]string{"echo"}, echo), strategy)
		require.NoError(t, err)
		require.Len(t, got, 1)
		assert.Equal(t, "echo", got[0].reference)
		assert.Equal(t, echo, got[0].PluginDependency)
	})

	t.Run("builtin references and unreferenced declarations are dropped", func(t *testing.T) {
		t.Parallel()
		got, err := effectiveProviderDependencies(solReferencing([]string{"cel"}, echo), strategy)
		require.NoError(t, err)
		assert.Empty(t, got)
	})

	t.Run("undeclared official provider is bound implicitly to the official catalog", func(t *testing.T) {
		t.Parallel()
		got, err := effectiveProviderDependencies(solReferencing([]string{"terraform"}), strategy)
		require.NoError(t, err)
		require.Len(t, got, 1)
		assert.Equal(t, official.CatalogName, got[0].Catalog)
		assert.Equal(t, ">=1.0.0", got[0].Version)
	})

	t.Run("declared official short name is bound to the official catalog", func(t *testing.T) {
		t.Parallel()
		tf := solution.PluginDependency{Name: "terraform", Kind: solution.PluginKindProvider, Version: "1.2.0"}
		got, err := effectiveProviderDependencies(solReferencing([]string{"terraform"}, tf), strategy)
		require.NoError(t, err)
		require.Len(t, got, 1)
		assert.Equal(t, official.CatalogName, got[0].Catalog)
		assert.Equal(t, "1.2.0", got[0].Version)
	})

	t.Run("undeclared non-official reference is rejected", func(t *testing.T) {
		t.Parallel()
		_, err := effectiveProviderDependencies(solReferencing([]string{"echo", "missing"}, echo), strategy)
		require.ErrorIs(t, err, ErrUndeclaredProvider)
		var undeclared *UndeclaredProviderError
		require.ErrorAs(t, err, &undeclared)
		assert.Equal(t, []string{"missing"}, undeclared.Providers)
	})

	t.Run("strict rejects an undeclared official provider", func(t *testing.T) {
		t.Parallel()
		strict := strategy
		strict.strict = true
		_, err := effectiveProviderDependencies(solReferencing([]string{"terraform"}), strict)
		require.ErrorIs(t, err, ErrUndeclaredProvider)
	})
}

func TestNeedsRegistryResolution(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		dep  solution.PluginDependency
		want bool
	}{
		{name: "catalogless", dep: solution.PluginDependency{Name: "echo", Version: "1.0.0"}, want: true},
		{name: "official constraint", dep: solution.PluginDependency{Name: "terraform", Version: ">=1.0.0", Catalog: official.CatalogName}, want: true},
		{name: "official latest", dep: solution.PluginDependency{Name: "terraform", Version: "latest", Catalog: official.CatalogName}, want: true},
		{name: "official exact", dep: solution.PluginDependency{Name: "terraform", Version: "v1.2.0", Catalog: official.CatalogName}, want: false},
		{name: "other catalog constraint", dep: solution.PluginDependency{Name: "echo", Version: "^1.0.0", Catalog: "prod"}, want: false},
		{
			name: "sourced dep bound to the official catalog",
			dep:  solution.PluginDependency{Name: "x", Version: "^1.0.0", Catalog: official.CatalogName, Source: &solution.DependencySource{Registry: "ghcr.io/x"}},
			want: false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.want, needsRegistryResolution(tt.dep))
		})
	}
}

func TestResolveLockModeOfficialShortName(t *testing.T) {
	t.Parallel()

	officialDep := func() []providerDependency {
		return []providerDependency{{
			reference:        "echo",
			PluginDependency: solution.PluginDependency{Name: "echo", Kind: solution.PluginKindProvider, Version: "^1.0.0", Catalog: official.CatalogName},
		}}
	}
	// The lock entry resolved echo from ghcr.io/echo, which maps to "prod".
	shadowing := fakeAliasResolver{"ghcr.io/echo": "prod"}
	officialRes := fakeAliasResolver{"ghcr.io/echo": official.CatalogName}

	for _, mode := range []LockMode{LockModeStrict, LockModeConstrained} {
		t.Run(mode.String()+" requires an entry for an implicit official provider", func(t *testing.T) {
			t.Parallel()
			lock := providerLock("^1.0.0", "1.4.2")
			lock.Plugins[0].Name = "other"
			_, _, err := resolveLockMode(context.Background(), officialDep(), lock, mode, officialRes)
			require.Error(t, err)
			assert.Contains(t, err.Error(), "no lock entry matches constraint")
		})

		t.Run(mode.String()+" rejects a lock entry from a non-official catalog", func(t *testing.T) {
			t.Parallel()
			_, _, err := resolveLockMode(context.Background(), officialDep(), providerLock("^1.0.0", "1.4.2"), mode, shadowing)
			require.Error(t, err)
			assert.Contains(t, err.Error(), `lock entry resolved from catalog "prod", but bundle.plugins binds it to catalog "official"`)
		})
	}

	t.Run("best-effort ignores a lock entry from a non-official catalog and withholds it", func(t *testing.T) {
		t.Parallel()
		got, lockPlugins, err := resolveLockMode(context.Background(), officialDep(), providerLock("^1.0.0", "1.4.2"), LockModeBestEffort, shadowing)
		require.NoError(t, err)
		require.Len(t, got, 1)
		assert.Equal(t, official.CatalogName, got[0].Catalog)
		assert.Equal(t, "^1.0.0", got[0].Version)
		assert.Empty(t, lockPlugins, "the ignored entry must not reach the fetcher")
	})

	t.Run("strict pins a lock entry from the official catalog", func(t *testing.T) {
		t.Parallel()
		got, lockPlugins, err := resolveLockMode(context.Background(), officialDep(), providerLock("^1.0.0", "1.4.2"), LockModeStrict, officialRes)
		require.NoError(t, err)
		require.Len(t, got, 1)
		assert.Equal(t, official.CatalogName, got[0].Catalog)
		assert.Equal(t, "1.4.2", got[0].Version)
		assert.Len(t, lockPlugins, 1)
	})

	t.Run("best-effort pins a lock entry from the official catalog", func(t *testing.T) {
		t.Parallel()
		got, lockPlugins, err := resolveLockMode(context.Background(), officialDep(), providerLock("^1.0.0", "1.4.2"), LockModeBestEffort, officialRes)
		require.NoError(t, err)
		require.Len(t, got, 1)
		assert.Equal(t, official.CatalogName, got[0].Catalog)
		assert.Equal(t, "1.4.2", got[0].Version)
		assert.Len(t, lockPlugins, 1)
	})
}

// TestResolveLockModeMatrix covers every lock mode against a chain dep (a
// non-official short name with no source) and a bound dep (source.registry)
// for each shape of lock entry.
func TestResolveLockModeMatrix(t *testing.T) {
	t.Parallel()

	chain := func() solution.PluginDependency {
		return solution.PluginDependency{Name: "echo", Kind: solution.PluginKindProvider, Version: "^1.0.0"}
	}
	// A bound dep, already bound to "prod" by resolveRemoteRegistry.
	bound := func() solution.PluginDependency {
		return solution.PluginDependency{
			Name: "echo", Kind: solution.PluginKindProvider, Version: "^1.0.0", Catalog: "prod",
			Source: &solution.DependencySource{Registry: "ghcr.io/prod"},
		}
	}
	resolver := fakeAliasResolver{"ghcr.io/prod": "prod", "ghcr.io/echo": "prod", "ghcr.io/dev": "dev"}
	lockFrom := func(constraint, version, canonical string) *bundler.LockFile {
		lock := providerLock(constraint, version)
		lock.Plugins[0].ResolvedCanonical = canonical
		return lock
	}
	// boundLockFrom is the entry a source.registry dep records: it carries the
	// declared registry, which is how the lock matches it.
	boundLockFrom := func(constraint, version, canonical string) *bundler.LockFile {
		lock := lockFrom(constraint, version, canonical)
		lock.Plugins[0].Source = &bundler.LockPluginSource{Registry: "ghcr.io/prod"}
		return lock
	}

	type want struct {
		err     string
		catalog string
		version string
		ignored bool
	}
	tests := []struct {
		name string
		dep  solution.PluginDependency
		lock *bundler.LockFile
		want map[LockMode]want
	}{
		{
			name: "chain dep with a matching entry adopts the locked catalog",
			dep:  chain(),
			lock: lockFrom("^1.0.0", "1.4.2", "ghcr.io/dev"),
			want: map[LockMode]want{
				LockModeStrict:      {catalog: "dev", version: "1.4.2"},
				LockModeConstrained: {catalog: "dev", version: "^1.0.0"},
				LockModeBestEffort:  {catalog: "dev", version: "1.4.2"},
			},
		},
		{
			name: "bound dep with a matching entry keeps its binding",
			dep:  bound(),
			lock: boundLockFrom("^1.0.0", "1.4.2", "ghcr.io/prod"),
			want: map[LockMode]want{
				LockModeStrict:      {catalog: "prod", version: "1.4.2"},
				LockModeConstrained: {catalog: "prod", version: "^1.0.0"},
				LockModeBestEffort:  {catalog: "prod", version: "1.4.2"},
			},
		},
		{
			name: "missing lock",
			dep:  chain(),
			lock: nil,
			want: map[LockMode]want{
				LockModeStrict:      {err: "requires a lock file"},
				LockModeConstrained: {err: "requires a lock file"},
				LockModeBestEffort:  {version: "^1.0.0"},
			},
		},
		{
			name: "stale entry recorded for another constraint",
			dep:  chain(),
			lock: lockFrom("^0.9.0", "0.9.3", "ghcr.io/dev"),
			want: map[LockMode]want{
				LockModeStrict:      {err: "no lock entry matches constraint"},
				LockModeConstrained: {err: "no lock entry matches constraint"},
				LockModeBestEffort:  {version: "^1.0.0", ignored: true},
			},
		},
		{
			name: "entry from an unconfigured catalog",
			dep:  chain(),
			lock: lockFrom("^1.0.0", "1.4.2", "ghcr.io/gone"),
			want: map[LockMode]want{
				LockModeStrict:      {err: "not a configured catalog"},
				LockModeConstrained: {err: "not a configured catalog"},
				LockModeBestEffort:  {version: "^1.0.0", ignored: true},
			},
		},
		{
			name: "bound dep with an entry from another catalog",
			dep:  bound(),
			lock: boundLockFrom("^1.0.0", "1.4.2", "ghcr.io/dev"),
			want: map[LockMode]want{
				LockModeStrict:      {err: "the solution lock is out of sync with bundle.plugins"},
				LockModeConstrained: {err: "the solution lock is out of sync with bundle.plugins"},
				LockModeBestEffort:  {catalog: "prod", version: "^1.0.0", ignored: true},
			},
		},
		{
			name: "locked version outside the declared constraint",
			dep:  chain(),
			lock: lockFrom("^1.0.0", "2.0.0", "ghcr.io/dev"),
			want: map[LockMode]want{
				LockModeStrict:      {catalog: "dev", version: "2.0.0"},
				LockModeConstrained: {catalog: "dev", version: "^1.0.0"},
				LockModeBestEffort:  {version: "^1.0.0", ignored: true},
			},
		},
	}
	for _, tt := range tests {
		for mode, w := range tt.want {
			t.Run(tt.name+"/"+mode.String(), func(t *testing.T) {
				t.Parallel()
				deps := []providerDependency{{reference: "echo", PluginDependency: tt.dep}}
				got, lockPlugins, err := resolveLockMode(context.Background(), deps, tt.lock, mode, resolver)
				if w.err != "" {
					require.Error(t, err)
					assert.Contains(t, err.Error(), w.err)
					return
				}
				require.NoError(t, err)
				require.Len(t, got, 1)
				assert.Equal(t, w.catalog, got[0].Catalog)
				assert.Equal(t, w.version, got[0].Version)
				switch {
				case tt.lock == nil:
					assert.Nil(t, lockPlugins)
				case w.ignored:
					assert.Empty(t, lockPlugins, "an ignored entry must not reach the fetcher")
				default:
					assert.Equal(t, tt.lock.Plugins, lockPlugins)
				}
			})
		}
	}
}

func TestUsableLockPlugins(t *testing.T) {
	t.Parallel()

	lock := &bundler.LockFile{Version: 1, Plugins: []bundler.LockPlugin{
		{Name: "a", Kind: string(solution.PluginKindProvider)},
		{Name: "b", Kind: string(solution.PluginKindProvider)},
		{Name: "c", Kind: string(solution.PluginKindAuthHandler)},
	}}

	assert.Nil(t, usableLockPlugins(nil, nil))
	assert.Equal(t, lock.Plugins, usableLockPlugins(lock, nil))

	got := usableLockPlugins(lock, []*bundler.LockPlugin{&lock.Plugins[1]})
	require.Len(t, got, 2)
	assert.Equal(t, "a", got[0].Name)
	assert.Equal(t, "c", got[1].Name)

	// A copy with identical content is a different entry and is not removed.
	other := lock.Plugins[0]
	assert.Len(t, usableLockPlugins(lock, []*bundler.LockPlugin{&other}), 3)
}

func TestLockedVersionSatisfies(t *testing.T) {
	t.Parallel()

	tests := []struct {
		constraint, version string
		want                bool
	}{
		{constraint: "^1.0.0", version: "1.4.2", want: true},
		{constraint: "^1.0.0", version: "2.0.0", want: false},
		{constraint: "", version: "1.4.2", want: true},
		{constraint: "latest", version: "1.4.2", want: true},
		{constraint: "^1.0.0", version: "", want: false},
		{constraint: "^1.0.0", version: "not-a-version", want: false},
	}
	for _, tt := range tests {
		t.Run(tt.constraint+"/"+tt.version, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.want, lockedVersionSatisfies(tt.constraint, tt.version))
		})
	}
}

func TestBindingCatalog(t *testing.T) {
	t.Parallel()

	resolver := fakeAliasResolver{"ghcr.io/prod": "Prod"}
	tests := []struct {
		name string
		dep  solution.PluginDependency
		want string
	}{
		{name: "chain dep", dep: solution.PluginDependency{Name: "echo"}, want: ""},
		{name: "official short name", dep: solution.PluginDependency{Name: "echo", Catalog: official.CatalogName}, want: official.CatalogName},
		{name: "built", dep: builtDep(), want: catalog.LocalCatalogName},
		{name: "registry", dep: solution.PluginDependency{Name: "echo", Source: &solution.DependencySource{Registry: "ghcr.io/prod"}}, want: "prod"},
		{
			name: "unconfigured registry falls back to the dep catalog",
			dep:  solution.PluginDependency{Name: "echo", Catalog: "x", Source: &solution.DependencySource{Registry: "ghcr.io/gone"}},
			want: "x",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.want, bindingCatalog(tt.dep, resolver))
		})
	}
}

func TestResolveCatalogs(t *testing.T) {
	t.Parallel()

	resolver := fakeAliasResolver{"ghcr.io/other": "Prod"}

	sourced := func() providerDependency {
		return providerDependency{
			reference: "thing",
			PluginDependency: solution.PluginDependency{Name: "thing", Kind: solution.PluginKindProvider, Version: "^2.0.0", Source: &solution.DependencySource{
				Registry: "ghcr.io/other",
			}},
		}
	}

	t.Run("sourced dependency is bound to its configured catalog (lowercased)", func(t *testing.T) {
		t.Parallel()
		got, err := resolveRemoteRegistry([]providerDependency{sourced()}, resolver)
		require.NoError(t, err)
		require.Len(t, got, 1)
		assert.Equal(t, "prod", got[0].Catalog)
	})

	t.Run("short-name dependency without a registry is left untouched", func(t *testing.T) {
		t.Parallel()
		short := providerDependency{
			reference:        "echo",
			PluginDependency: solution.PluginDependency{Name: "echo", Kind: solution.PluginKindProvider, Version: "^1.0.0"},
		}
		got, err := resolveRemoteRegistry([]providerDependency{short}, resolver)
		require.NoError(t, err)
		require.Len(t, got, 1)
		assert.Empty(t, got[0].Catalog)
	})

	t.Run("unconfigured registry is reported", func(t *testing.T) {
		t.Parallel()
		got, err := resolveRemoteRegistry([]providerDependency{sourced()}, fakeAliasResolver{})
		require.Error(t, err)
		assert.ErrorIs(t, err, ErrUnconfiguredCatalog)
		var unconfigured *UnconfiguredCatalogError
		require.ErrorAs(t, err, &unconfigured)
		assert.Equal(t, []string{"ghcr.io/other"}, unconfigured.Registries)
		assert.Empty(t, got[0].Catalog, "an unconfigured dep keeps its empty catalog")
	})
}

// providerLock builds a single-entry lock file for an unsourced provider
// dependency, matched by name + kind + constraint (see FindPluginByVersionConstraint).
func providerLock(constraint, version string) *bundler.LockFile {
	return &bundler.LockFile{Version: 1, Plugins: []bundler.LockPlugin{{
		Name:              "echo",
		Kind:              string(solution.PluginKindProvider),
		Constraint:        constraint,
		Version:           version,
		ResolvedCanonical: "ghcr.io/echo",
	}}}
}

func TestFindLockEntry(t *testing.T) {
	t.Parallel()

	// A resolved dep: catalog already bound, version is the requested constraint.
	dep := solution.PluginDependency{Name: "echo", Kind: solution.PluginKindProvider, Version: "^1.0.0", Catalog: "prod"}

	t.Run("nil lock is rejected", func(t *testing.T) {
		t.Parallel()
		lp, err := findLockEntry(dep, nil, LockModeStrict)
		require.Error(t, err)
		assert.Nil(t, lp)
		assert.Contains(t, err.Error(), "requires a lock file")
		assert.ErrorIs(t, err, ErrMissingLockFile)
	})

	t.Run("no matching lock entry is rejected", func(t *testing.T) {
		t.Parallel()
		lp, err := findLockEntry(dep, providerLock("^9.9.9", "1.4.2"), LockModeStrict)
		require.Error(t, err)
		assert.Nil(t, lp)
		assert.Contains(t, err.Error(), "no lock entry matches constraint")
	})

	t.Run("a catalogless dep is accepted; the catalog is derived later", func(t *testing.T) {
		t.Parallel()
		unbound := solution.PluginDependency{Name: "echo", Kind: solution.PluginKindProvider, Version: "^1.0.0"}
		lp, err := findLockEntry(unbound, providerLock("^1.0.0", "1.4.2"), LockModeStrict)
		require.NoError(t, err)
		require.NotNil(t, lp)
		assert.Equal(t, "1.4.2", lp.Version)
	})

	t.Run("matching entry with a resolved catalog is returned", func(t *testing.T) {
		t.Parallel()
		lp, err := findLockEntry(dep, providerLock("^1.0.0", "1.4.2"), LockModeStrict)
		require.NoError(t, err)
		require.NotNil(t, lp)
		assert.Equal(t, "1.4.2", lp.Version)
	})
}

func TestResolveStrict(t *testing.T) {
	t.Parallel()

	dep := solution.PluginDependency{Name: "echo", Kind: solution.PluginKindProvider, Version: "^1.0.0", Catalog: "prod"}
	resolver := fakeAliasResolver{"ghcr.io/echo": "prod"}

	t.Run("pins the dep version to the lock entry's resolved version", func(t *testing.T) {
		t.Parallel()
		got, err := resolveStrict(dep, providerLock("^1.0.0", "1.4.2"), resolver)
		require.NoError(t, err)
		assert.Equal(t, "1.4.2", got.Version)
		assert.Equal(t, "prod", got.Catalog)
	})

	t.Run("a lock entry without a resolved version cannot be pinned", func(t *testing.T) {
		t.Parallel()
		got, err := resolveStrict(dep, providerLock("^1.0.0", ""), resolver)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "cannot pin in strict mode")
		assert.Empty(t, got.Name)
	})

	t.Run("propagates findLockEntry errors", func(t *testing.T) {
		t.Parallel()
		_, err := resolveStrict(dep, nil, resolver)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "requires a lock file")
	})
}

func TestResolveConstrained(t *testing.T) {
	t.Parallel()

	dep := solution.PluginDependency{Name: "echo", Kind: solution.PluginKindProvider, Version: "^1.0.0", Catalog: "prod"}
	resolver := fakeAliasResolver{"ghcr.io/echo": "prod"}

	t.Run("keeps the constraint rather than pinning the resolved version", func(t *testing.T) {
		t.Parallel()
		got, err := resolveConstrained(dep, providerLock("^1.0.0", "1.4.2"), resolver)
		require.NoError(t, err)
		assert.Equal(t, "^1.0.0", got.Version)
		assert.Equal(t, "prod", got.Catalog)
	})

	t.Run("propagates findLockEntry errors", func(t *testing.T) {
		t.Parallel()
		_, err := resolveConstrained(dep, nil, resolver)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "requires a lock file")
	})
}

func TestResolveBestEffort(t *testing.T) {
	t.Parallel()

	resolver := fakeAliasResolver{}

	t.Run("nil lock is tolerated and leaves the dep unchanged", func(t *testing.T) {
		t.Parallel()
		dep := solution.PluginDependency{Name: "echo", Kind: solution.PluginKindProvider, Version: "^1.0.0"}
		got, ignored := resolveBestEffort(context.Background(), dep, nil, resolver)
		assert.Nil(t, ignored)
		assert.Equal(t, "^1.0.0", got.Version)
	})

	t.Run("an entry for another constraint is ignored and returned", func(t *testing.T) {
		t.Parallel()
		dep := solution.PluginDependency{Name: "echo", Kind: solution.PluginKindProvider, Version: "^1.0.0"}
		lock := providerLock("^9.9.9", "1.4.2")
		got, ignored := resolveBestEffort(context.Background(), dep, lock, resolver)
		assert.Same(t, &lock.Plugins[0], ignored)
		assert.Equal(t, "^1.0.0", got.Version)
	})

	t.Run("no entry for the dep ignores nothing", func(t *testing.T) {
		t.Parallel()
		dep := solution.PluginDependency{Name: "other", Kind: solution.PluginKindProvider, Version: "^1.0.0"}
		got, ignored := resolveBestEffort(context.Background(), dep, providerLock("^1.0.0", "1.4.2"), resolver)
		assert.Nil(t, ignored)
		assert.Equal(t, dep, got)
	})

	t.Run("an entry from an unconfigured catalog is ignored", func(t *testing.T) {
		t.Parallel()
		dep := solution.PluginDependency{Name: "echo", Kind: solution.PluginKindProvider, Version: "^1.0.0"}
		lock := providerLock("^1.0.0", "1.4.2")
		got, ignored := resolveBestEffort(context.Background(), dep, lock, resolver)
		assert.Same(t, &lock.Plugins[0], ignored)
		assert.Equal(t, "^1.0.0", got.Version)
		assert.Empty(t, got.Catalog)
	})
}

// countingBatchResolver is a ResolvePluginsFunc test double. It records the
// name of every dep it is asked to resolve and returns exactly one
// ArtifactInfo per input dep, in the same order, each bound to the same
// catalog + version. A batch resolver is invoked once per call, so no locking
// is needed.
type countingBatchResolver struct {
	calls int
	names []string
}

func (c *countingBatchResolver) resolve(_ context.Context, deps []solution.PluginDependency) ([]catalog.ArtifactInfo, error) {
	c.calls++
	out := make([]catalog.ArtifactInfo, len(deps))
	for i, dep := range deps {
		c.names = append(c.names, dep.Name)
		out[i] = resolvedInfo("prod", "1.4.2")
	}
	return out, nil
}

func shortDep(name string) providerDependency {
	return providerDependency{
		reference:        name,
		PluginDependency: solution.PluginDependency{Name: name, Kind: solution.PluginKindProvider, Version: "^1.0.0"},
	}
}

func TestRegistryCatalogBinder(t *testing.T) {
	t.Parallel()

	t.Run("resolves every empty-catalog dep to a concrete catalog and version", func(t *testing.T) {
		t.Parallel()
		res := &countingBatchResolver{}
		got, err := registryCatalogBinder(res.resolve)(context.Background(), []providerDependency{shortDep("echo"), shortDep("http")})
		require.NoError(t, err)
		require.Len(t, got, 2)
		for _, dep := range got {
			assert.Equal(t, "prod", dep.Catalog)
			assert.Equal(t, "1.4.2", dep.Version)
		}
		assert.Equal(t, 1, res.calls, "all empty-catalog deps resolve in a single batch call")
		assert.Equal(t, []string{"echo", "http"}, res.names)
	})

	t.Run("returns the input unchanged when no dep needs resolving", func(t *testing.T) {
		t.Parallel()
		res := &countingBatchResolver{}
		bound := providerDependency{
			reference:        "ghcr.io/other/thing",
			PluginDependency: solution.PluginDependency{Name: "thing", Kind: solution.PluginKindProvider, Version: "^2.0.0", Catalog: "prod"},
		}
		got, err := registryCatalogBinder(res.resolve)(context.Background(), []providerDependency{bound})
		require.NoError(t, err)
		require.Len(t, got, 1)
		assert.Equal(t, "prod", got[0].Catalog)
		assert.Equal(t, "^2.0.0", got[0].Version)
		assert.Equal(t, 0, res.calls, "a fully-bound input must not invoke the resolver")
	})

	t.Run("skips deps that already name a catalog", func(t *testing.T) {
		t.Parallel()
		res := &countingBatchResolver{}
		bound := providerDependency{
			reference:        "ghcr.io/other/thing",
			PluginDependency: solution.PluginDependency{Name: "thing", Kind: solution.PluginKindProvider, Version: "^2.0.0", Catalog: "prod"},
		}
		got, err := registryCatalogBinder(res.resolve)(context.Background(), []providerDependency{bound, shortDep("echo")})
		require.NoError(t, err)
		require.Len(t, got, 2)
		assert.Equal(t, "prod", got[0].Catalog)
		assert.Equal(t, "^2.0.0", got[0].Version, "an already-bound dep is left untouched")
		assert.Equal(t, "1.4.2", got[1].Version)
		assert.Equal(t, []string{"echo"}, res.names, "only the empty-catalog dep is resolved")
	})

	t.Run("scatters results back to the correct deps by position", func(t *testing.T) {
		t.Parallel()
		// Bind each dep to a name-derived catalog so a mis-scatter would surface
		// as the wrong catalog landing on the wrong dep.
		resolve := func(_ context.Context, deps []solution.PluginDependency) ([]catalog.ArtifactInfo, error) {
			out := make([]catalog.ArtifactInfo, len(deps))
			for i, dep := range deps {
				out[i] = resolvedInfo("cat-"+dep.Name, "1.0.0")
			}
			return out, nil
		}
		bound := providerDependency{
			reference:        "ghcr.io/other/thing",
			PluginDependency: solution.PluginDependency{Name: "thing", Kind: solution.PluginKindProvider, Version: "^2.0.0", Catalog: "prod"},
		}
		got, err := registryCatalogBinder(resolve)(context.Background(), []providerDependency{shortDep("echo"), bound, shortDep("http")})
		require.NoError(t, err)
		require.Len(t, got, 3)
		assert.Equal(t, "cat-echo", got[0].Catalog)
		assert.Equal(t, "prod", got[1].Catalog, "the bound middle dep is left untouched")
		assert.Equal(t, "cat-http", got[2].Catalog)
	})

	t.Run("propagates the resolver error", func(t *testing.T) {
		t.Parallel()
		boom := func(context.Context, []solution.PluginDependency) ([]catalog.ArtifactInfo, error) {
			return nil, errors.New("boom")
		}
		got, err := registryCatalogBinder(boom)(context.Background(), []providerDependency{shortDep("echo")})
		require.Error(t, err)
		assert.Nil(t, got)
		assert.Contains(t, err.Error(), "boom")
	})

	t.Run("errors when the resolver returns the wrong artifact count", func(t *testing.T) {
		t.Parallel()
		// Two deps need resolving but the resolver returns a single artifact: the
		// length guard must reject this rather than silently mis-scatter.
		undercount := func(context.Context, []solution.PluginDependency) ([]catalog.ArtifactInfo, error) {
			return []catalog.ArtifactInfo{resolvedInfo("prod", "1.4.2")}, nil
		}
		got, err := registryCatalogBinder(undercount)(context.Background(), []providerDependency{shortDep("echo"), shortDep("http")})
		require.Error(t, err)
		assert.Nil(t, got)
		assert.Contains(t, err.Error(), "resolver returned 1 artifacts for 2 dependencies")
	})

	t.Run("resolves many deps in one batch", func(t *testing.T) {
		t.Parallel()
		const n = 64
		deps := make([]providerDependency, n)
		for i := range deps {
			deps[i] = shortDep("provider-" + strconv.Itoa(i))
		}
		res := &countingBatchResolver{}
		got, err := registryCatalogBinder(res.resolve)(context.Background(), deps)
		require.NoError(t, err)
		require.Len(t, got, n)
		for _, dep := range got {
			assert.Equal(t, "prod", dep.Catalog)
			assert.Equal(t, "1.4.2", dep.Version)
		}
		assert.Equal(t, 1, res.calls)
	})
}
