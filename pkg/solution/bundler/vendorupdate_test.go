// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package bundler

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/Masterminds/semver/v3"
	"github.com/go-logr/logr"
	"github.com/oakwood-commons/scafctl/pkg/catalog"
	"github.com/oakwood-commons/scafctl/pkg/resolver"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func digestOf(b []byte) string {
	return fmt.Sprintf("sha256:%x", sha256.Sum256(b))
}

func TestVendorUpdateHelpers(t *testing.T) {
	t.Parallel()

	long := "sha256:abcdefghijklmnopqrstuvwxyz"
	assert.Equal(t, long[:19]+"...", TruncateDigest(long))
	assert.Equal(t, "short", TruncateDigest("short"))

	assert.Equal(t, "exec", (PluginUpdateEntry{Name: "exec"}).DisplayName())
	assert.Equal(t, "custom (exec)", (PluginUpdateEntry{Name: "exec", Alias: "custom"}).DisplayName())

	assert.Nil(t, CheckPluginUpdates(nil))
	msgs := CheckPluginUpdates(&LockFile{
		Plugins: []LockPlugin{{Name: "my-plugin", Kind: "provider", Version: "1.0.0", Digest: long}},
	})
	require.Len(t, msgs, 1)
	assert.Contains(t, msgs[0], "my-plugin")

	_, err := matchUpdateFilters(nil, nil, &LockFile{Solutions: map[string]LockSolution{"sol-a": {Name: "sol-a", Version: "1.0.0"}}}, []string{"missing", "also-missing"})
	require.ErrorIs(t, err, ErrInvalidUpdateTarget)
	assert.Contains(t, err.Error(), "missing, also-missing")

	_, err = matchUpdateFilters(nil, nil, &LockFile{Solutions: map[string]LockSolution{"sol-a": {Name: "sol-a", Version: "1.0.0"}}}, []string{"sol-a"})
	require.ErrorIs(t, err, ErrInvalidUpdateTarget, "lock-only (transitive or stale) aliases are not targetable")
	assert.Contains(t, err.Error(), "not a direct sub-solution dependency")

	sel, err := matchUpdateFilters([]string{"child"}, nil, &LockFile{}, []string{"child"})
	require.NoError(t, err)
	assert.Equal(t, map[string]bool{"child": true}, sel.deps)
}

const childOnlyParent = `
bundle:
  solutions:
    - name: child
      version: ^1.0.0
spec:
  workflow:
    actions:
      a:
        provider: solution
        inputs:
          source: child
`

func TestUpdateVendoredDependencies_PruneLockOnlyAndAtomicity(t *testing.T) {
	t.Parallel()

	const staleDir = ".scafctl/vendor/stale-dep@0.9.0/"
	lockedChild := LockSolution{Name: "child", Constraint: "^1.0.0", Version: "1.0.0", Digest: "sha256:a10", ResolvedFrom: "cat-a", ResolvedCanonical: "reg.a/org", VendoredAt: childDir}
	setup := func(t *testing.T, solutions map[string]LockSolution) (string, string, *LockFile) {
		t.Helper()
		root := t.TempDir()
		writeFile(t, root, "solution.yaml", childDoc)
		writeFile(t, root, childDir+"solution.yaml", childDoc)
		writeFile(t, root, staleDir+"solution.yaml", childDoc)
		lock := &LockFile{Version: LockFileVersion, Solutions: solutions}
		lockPath := filepath.Join(root, DefaultLockFileName)
		require.NoError(t, WriteLockFile(lockPath, lock))
		return root, lockPath, lock
	}
	withStale := func() map[string]LockSolution {
		return map[string]LockSolution{
			"child":     lockedChild,
			"stale-dep": {Name: "stale-dep", Constraint: "0.9.0", Version: "0.9.0", Digest: "sha256:stale", VendoredAt: staleDir},
		}
	}
	resolver := func() *MockSolutionResolver {
		return &MockSolutionResolver{Artifacts: []MockSolution{artA10, artA12}, Remotes: testRemotes}
	}
	sol := parseSolDeps(t, childOnlyParent)

	t.Run("full update prunes undeclared entries and a rerun is a no-op", func(t *testing.T) {
		t.Parallel()
		root, lockPath, lock := setup(t, withStale())
		res, err := UpdateVendoredDependencies(t.Context(), sol, lock, VendorUpdateRunOptions{
			BundleRoot: root, LockPath: lockPath, SolutionResolver: resolver(),
		})
		require.NoError(t, err)
		assert.Equal(t, 2, res.UpdateCount)
		require.Len(t, res.Entries, 2)
		assert.Equal(t, UpdateStatusUpdated, res.Entries[0].Status)
		assert.Equal(t, UpdateEntry{Alias: "stale-dep", Name: "stale-dep", Constraint: "0.9.0", Status: UpdateStatusPruned, LockedVersion: "0.9.0", LockedDigest: "sha256:stale", NeedsUpdate: true}, res.Entries[1])
		assert.NoDirExists(t, filepath.Join(root, staleDir))
		assert.NoDirExists(t, filepath.Join(root, childDir))

		reloaded, err := LoadLockFile(lockPath)
		require.NoError(t, err)
		require.Len(t, reloaded.Solutions, 1)
		assert.Equal(t, "1.2.0", reloaded.Solutions["child"].Version)
		assert.DirExists(t, filepath.Join(root, filepath.FromSlash(reloaded.Solutions["child"].VendoredAt)))

		noop, err := UpdateVendoredDependencies(t.Context(), sol, reloaded, VendorUpdateRunOptions{
			BundleRoot: root, LockPath: lockPath, SolutionResolver: resolver(),
		})
		require.NoError(t, err)
		assert.Equal(t, 0, noop.UpdateCount)
	})

	t.Run("empty bundle.solutions prunes every entry", func(t *testing.T) {
		t.Parallel()
		root, lockPath, lock := setup(t, withStale())
		res, err := UpdateVendoredDependencies(t.Context(), parseSolDeps(t, "spec: {}\n"), lock, VendorUpdateRunOptions{
			BundleRoot: root, LockPath: lockPath, SolutionResolver: resolver(),
		})
		require.NoError(t, err)
		assert.Equal(t, 2, res.UpdateCount)
		for _, e := range res.Entries {
			assert.Equal(t, UpdateStatusPruned, e.Status, e.Alias)
		}
		assert.NoDirExists(t, filepath.Join(root, childDir))
		assert.NoDirExists(t, filepath.Join(root, staleDir))
		reloaded, err := LoadLockFile(lockPath)
		require.NoError(t, err)
		assert.Empty(t, reloaded.Solutions)
	})

	t.Run("pruning ignores a vendoredAt outside the vendor dir", func(t *testing.T) {
		t.Parallel()
		root, lockPath, lock := setup(t, map[string]LockSolution{
			"child": lockedChild,
			"evil":  {Name: "evil", Version: "1.0.0", Digest: "sha256:x", VendoredAt: "solution.yaml"},
		})
		_, err := UpdateVendoredDependencies(t.Context(), sol, lock, VendorUpdateRunOptions{
			BundleRoot: root, LockPath: lockPath, SolutionResolver: resolver(),
		})
		require.NoError(t, err)
		assert.FileExists(t, filepath.Join(root, "solution.yaml"))
	})

	t.Run("lock-only writes the lock but no vendor files", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		lockPath := filepath.Join(root, DefaultLockFileName)
		res, err := UpdateVendoredDependencies(t.Context(), sol, nil, VendorUpdateRunOptions{
			BundleRoot: root, LockPath: lockPath, LockOnly: true, SolutionResolver: resolver(),
		})
		require.NoError(t, err)
		assert.Equal(t, 1, res.UpdateCount)
		assert.Equal(t, UpdateStatusAdded, res.Entries[0].Status)
		assert.NoDirExists(t, filepath.Join(root, VendorDirName))
		reloaded, err := LoadLockFile(lockPath)
		require.NoError(t, err)
		assert.Equal(t, "1.2.0", reloaded.Solutions["child"].Version)
	})

	t.Run("a pre-release pinned by an update replays without the pre-release flag", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		lockPath := filepath.Join(root, DefaultLockFileName)
		m := &MockSolutionResolver{Artifacts: []MockSolution{artA10, mockArtifact("1.2.0-rc.1", "sha256:rc", "cat-a", "reg.a/org")}, Remotes: testRemotes}
		_, err := UpdateVendoredDependencies(catalog.WithIncludePreRelease(t.Context()), sol, nil, VendorUpdateRunOptions{
			BundleRoot: root, LockPath: lockPath, LockOnly: true, SolutionResolver: m,
		})
		require.NoError(t, err)
		locked, err := LoadLockFile(lockPath)
		require.NoError(t, err)
		require.Equal(t, "1.2.0-rc.1", locked.Solutions["child"].Version)

		plan, err := PlanSolutionDeps(sol, root, root)
		require.NoError(t, err)
		replay, err := VendorSolutions(t.Context(), plan, SolutionVendorOptions{BundleRoot: root, ExistingLock: locked, Resolver: m})
		require.NoError(t, err)
		assert.Equal(t, "1.2.0-rc.1", replay.Solutions[0].Version)
	})

	t.Run("a stale lock-only alias is not targetable", func(t *testing.T) {
		t.Parallel()
		root, lockPath, lock := setup(t, withStale())
		_, err := UpdateVendoredDependencies(t.Context(), sol, lock, VendorUpdateRunOptions{
			BundleRoot: root, LockPath: lockPath, Dependencies: []string{"stale-dep"}, SolutionResolver: resolver(),
		})
		require.ErrorIs(t, err, ErrInvalidUpdateTarget)
		assert.ErrorContains(t, err, `"stale-dep" is not a direct sub-solution dependency`)
		reloaded, err := LoadLockFile(lockPath)
		require.NoError(t, err)
		assert.Equal(t, lock, reloaded)
	})

	t.Run("a failed resolution leaves the lock and vendor dir untouched", func(t *testing.T) {
		t.Parallel()
		root, lockPath, lock := setup(t, withStale())
		_, err := UpdateVendoredDependencies(t.Context(), sol, lock, VendorUpdateRunOptions{
			BundleRoot: root, LockPath: lockPath, SolutionResolver: &MockSolutionResolver{ListErr: errors.New("boom")},
		})
		require.ErrorContains(t, err, "boom")
		reloaded, err := LoadLockFile(lockPath)
		require.NoError(t, err)
		assert.Equal(t, lock, reloaded)
		assert.DirExists(t, filepath.Join(root, childDir))
		assert.DirExists(t, filepath.Join(root, staleDir))
	})
}

func TestUpdateVendoredDependencies_PluginsAndAdapters(t *testing.T) {
	t.Parallel()

	t.Run("resolves targeted plugins, preserves cross-OS digest and signature when unchanged, and prunes on full update", func(t *testing.T) {
		t.Parallel()
		// my-tool is not an official name, so the declared short name resolves
		// through the catalog chain (an official name would bind to official).
		src := newFakeRemoteSource("myorg", "ghcr.io/myorg", "my-tool", "1.2.3")
		pf, err := catalog.NewPluginFetcher(logr.Discard(), nil, src)
		require.NoError(t, err)
		aliasResolver := newTestAliasResolver("myorg", "oci://ghcr.io/myorg")

		linuxDigest := src.digestByPlat["linux/amd64"]
		darwinDigest := src.digestByPlat["darwin/arm64"]

		existingLock := &LockFile{
			Version: LockFileVersion,
			Plugins: []LockPlugin{
				{
					Name:              "my-tool",
					Kind:              "provider",
					Version:           "1.2.3",
					Constraint:        "^1.0.0",
					Digest:            linuxDigest,
					Digests:           map[string]string{"linux/amd64": linuxDigest, "darwin/arm64": darwinDigest},
					ResolvedFrom:      "myorg",
					ResolvedCanonical: "ghcr.io/myorg",
					Signature:         &LockPluginSignature{Issuer: "https://issuer.example", Identity: "ci", SignedAt: "2026-01-01T00:00:00Z"},
				},
				{
					Name:         "stale-plugin",
					Kind:         "provider",
					Version:      "0.1.0",
					Digest:       "sha256:stale",
					ResolvedFrom: "myorg",
				},
			},
		}

		myTool := shortExecDep()
		myTool.Name = "my-tool"
		sol := &solution.Solution{Bundle: solution.Bundle{Plugins: []solution.PluginDependency{myTool}}}
		dir := t.TempDir()
		lockPath := filepath.Join(dir, DefaultLockFileName)

		// Running on darwin/arm64 when my-tool@1.2.3 is unchanged preserves linuxDigest + Signature, while pruning stale-plugin!
		res, err := UpdateVendoredDependencies(t.Context(), sol, existingLock, VendorUpdateRunOptions{
			BundleRoot: dir,
			LockPath:   lockPath,
			PluginOptions: &VendorAllPluginsOptions{
				CatalogResolver: aliasResolver,
				PluginFetcher:   pf,
				Platform:        "darwin/arm64",
			},
		})
		require.NoError(t, err)
		assert.Equal(t, 1, res.UpdateCount, "only stale-plugin should be pruned; my-tool stays unchanged across OS/arch")
		require.Len(t, res.PluginEntries, 2)
		assert.Equal(t, UpdateStatusUnchanged, res.PluginEntries[0].Status)
		assert.Equal(t, UpdateStatusPruned, res.PluginEntries[1].Status)

		savedLock, err := LoadLockFile(lockPath)
		require.NoError(t, err)
		require.Len(t, savedLock.Plugins, 1)
		assert.Equal(t, linuxDigest, savedLock.Plugins[0].Digest)
		require.NotNil(t, savedLock.Plugins[0].Signature)
		assert.NotEmpty(t, res.PluginMessages, "UpdateVendoredDependencies populates PluginMessages directly")

		// Selective --dependency stale-plugin prunes targeted orphan plugin even when updateAll is false.
		selOrphan, err := UpdateVendoredDependencies(t.Context(), sol, existingLock, VendorUpdateRunOptions{
			BundleRoot:   dir,
			LockPath:     lockPath,
			Dependencies: []string{"stale-plugin"},
			PluginOptions: &VendorAllPluginsOptions{
				CatalogResolver: aliasResolver,
				PluginFetcher:   pf,
				Platform:        "darwin/arm64",
			},
		})
		require.NoError(t, err)
		assert.Equal(t, 1, selOrphan.UpdateCount)
		assert.Equal(t, UpdateStatusPruned, selOrphan.PluginEntries[1].Status)

		// Selective --dependency with aliased duplicate plugins + edited incompatible constraint on untargeted plugin:
		v130Entry := fakeVersionEntry{
			info:         catalog.ArtifactInfo{Reference: catalog.Reference{Kind: catalog.ArtifactKindProvider, Name: "exec", Version: semver.MustParse("1.3.0")}, Catalog: "myorg", Canonical: "ghcr.io/myorg"},
			platforms:    []string{"linux/amd64"},
			digestByPlat: map[string]string{"linux/amd64": "sha256:v130"},
		}
		v210Entry := fakeVersionEntry{
			info:         catalog.ArtifactInfo{Reference: catalog.Reference{Kind: catalog.ArtifactKindProvider, Name: "exec", Version: semver.MustParse("2.1.0")}, Catalog: "myorg", Canonical: "ghcr.io/myorg"},
			platforms:    []string{"linux/amd64"},
			digestByPlat: map[string]string{"linux/amd64": "sha256:v210"},
		}
		multiSrc := newFakeRemoteSource("myorg", "ghcr.io/myorg", "exec", "2.1.0")
		multiSrc.byVersion = map[string]fakeVersionEntry{
			"^1.0.0": v130Entry,
			"1.3.0":  v130Entry,
			"^2.0.0": v210Entry,
			"2.1.0":  v210Entry,
		}
		multiPF, err := catalog.NewPluginFetcher(logr.Discard(), nil, multiSrc)
		require.NoError(t, err)
		alias1 := solution.PluginDependency{Name: "exec-a", Kind: solution.PluginKindProvider, Version: "^1.0.0", Source: &solution.DependencySource{Registry: "ghcr.io/myorg", Artifact: "exec"}}
		alias2 := solution.PluginDependency{Name: "exec-b", Kind: solution.PluginKindProvider, Version: "^2.0.0", Source: &solution.DependencySource{Registry: "ghcr.io/myorg", Artifact: "exec"}}
		alias3 := solution.PluginDependency{Name: "exec-c", Kind: solution.PluginKindProvider, Version: "^3.0.0", Source: &solution.DependencySource{Registry: "ghcr.io/myorg", Artifact: "exec"}}
		multiLock := &LockFile{
			Version: LockFileVersion,
			Plugins: []LockPlugin{
				{Name: "exec", Kind: "provider", Version: "1.2.3", Constraint: "^1.0.0", Digest: "sha256:v123", Digests: map[string]string{"linux/amd64": "sha256:v123"}, ResolvedFrom: "myorg", ResolvedCanonical: "ghcr.io/myorg", Source: &LockPluginSource{Registry: "ghcr.io/myorg"}},
				{Name: "exec", Kind: "provider", Version: "1.5.0", Constraint: "^1.5.0", Digest: "sha256:v150", Digests: map[string]string{"linux/amd64": "sha256:v150"}, ResolvedFrom: "myorg", ResolvedCanonical: "ghcr.io/myorg", Source: &LockPluginSource{Registry: "ghcr.io/myorg"}},
				{Name: "exec", Kind: "provider", Version: "3.0.1", Constraint: "^3.0.0", Digest: "sha256:v301", Digests: map[string]string{"linux/amd64": "sha256:v301"}, ResolvedFrom: "myorg", ResolvedCanonical: "ghcr.io/myorg", Source: &LockPluginSource{Registry: "ghcr.io/myorg"}},
			},
		}
		multiRes, err := UpdateVendoredDependencies(t.Context(), &solution.Solution{Bundle: solution.Bundle{Plugins: []solution.PluginDependency{alias1, alias2, alias3}}}, multiLock, VendorUpdateRunOptions{
			BundleRoot:   dir,
			Dependencies: []string{"exec-a"},
			PluginOptions: &VendorAllPluginsOptions{
				CatalogResolver: aliasResolver,
				PluginFetcher:   multiPF,
				Platform:        "linux/amd64",
			},
		})
		require.NoError(t, err)
		require.Len(t, multiRes.PluginEntries, 3)
		assert.Equal(t, "1.3.0", multiRes.PluginEntries[0].LatestVersion)
		assert.Equal(t, "2.1.0", multiRes.PluginEntries[1].LatestVersion, "untargeted plugin whose locked 1.5.0 violates ^2.0.0 must re-resolve to 2.1.0")
		assert.Equal(t, "3.0.1", multiRes.PluginEntries[2].LatestVersion, "untargeted plugin whose locked 3.0.1 satisfies ^3.0.0 replays unchanged")
		assert.Equal(t, UpdateStatusUnchanged, multiRes.PluginEntries[2].Status)
	})

	t.Run("LoadComposedSolution handles # compose: comments and rejects malicious vendoredAt", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		commentSol := "# compose: note in comment\napiVersion: scafctl.io/v1\nkind: Solution\nmetadata:\n  name: plain\n  version: 1.0.0\nbundle:\n  plugins:\n    - name: exec\n      kind: provider\n      version: ^1.0.0\nspec: {}\n"
		require.NoError(t, os.WriteFile(filepath.Join(dir, "plain.yaml"), []byte(commentSol), 0o600))
		loaded, _, err := LoadComposedSolution(filepath.Join(dir, "plain.yaml"))
		require.NoError(t, err)
		assert.Len(t, loaded.Bundle.Plugins, 1)
	})

	t.Run("LoadComposedSolution and CatalogChainAdapter auto-cache", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		rootYAML := "apiVersion: scafctl.io/v1\nkind: Solution\nmetadata:\n  name: comp\n  version: 1.0.0\ncompose:\n  - part.yaml\nspec: {}\n"
		partYAML := "spec:\n  resolvers:\n    sub:\n      resolve:\n        with:\n          - provider: solution\n            inputs:\n              source: child@1.0.0\n"
		require.NoError(t, os.WriteFile(filepath.Join(dir, "solution.yaml"), []byte(rootYAML), 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "part.yaml"), []byte(partYAML), 0o600))

		composed, bundleRoot, err := LoadComposedSolution(filepath.Join(dir, "solution.yaml"))
		require.NoError(t, err)
		assert.Equal(t, dir, bundleRoot)
		assert.Contains(t, composed.Spec.Resolvers, "sub")

		localCat, err := catalog.NewLocalCatalogAt(t.TempDir(), logr.Discard())
		require.NoError(t, err)
		ref := catalog.Reference{Kind: catalog.ArtifactKindSolution, Name: "shared", Version: semver.MustParse("1.0.0")}
		_, err = localCat.Store(t.Context(), ref, []byte(childDoc), nil, nil, false)
		require.NoError(t, err)

		chain, err := catalog.NewChainCatalog(logr.Discard(), localCat)
		require.NoError(t, err)
		chainAdapter, err := NewCatalogChainAdapter(chain, localCat)
		require.NoError(t, err)
		listed, err := chainAdapter.ListSolutions(t.Context(), "shared")
		require.NoError(t, err)
		assert.Len(t, listed, 1)

		var nilChain *CatalogChainAdapter
		_, err = nilChain.ListSolutions(t.Context(), "shared")
		require.Error(t, err)
	})
}

// TestUpdateVendoredDependencies_ImplicitOfficialNotPruned pins that a full
// vendor update updates a packaging-created implicit official provider pin
// instead of pruning it as undeclared (bundle.plugins has no entry for it).
func TestUpdateVendoredDependencies_ImplicitOfficialNotPruned(t *testing.T) {
	t.Parallel()

	officialSrc := newFakeRemoteSource("official", "ghcr.io/oakwood-commons", "exec", "1.2.3")
	pf, err := catalog.NewPluginFetcher(logr.Discard(), nil, officialSrc)
	require.NoError(t, err)
	aliasResolver := newTestAliasResolver("official", "oci://ghcr.io/oakwood-commons")

	// The solution only references exec; it is not declared in bundle.plugins.
	sol := &solution.Solution{Spec: solution.Spec{
		Resolvers: map[string]*resolver.Resolver{
			"r": {Resolve: &resolver.ResolvePhase{With: []resolver.ProviderSource{{Provider: "exec"}}}},
		},
	}}
	require.Empty(t, sol.Bundle.Plugins)

	digest := officialSrc.digestByPlat["linux/amd64"]
	existingLock := &LockFile{
		Version: LockFileVersion,
		Plugins: []LockPlugin{{
			Name: "exec", Kind: "provider", Version: "1.2.3", Constraint: "latest",
			Digest: digest, Digests: map[string]string{"linux/amd64": digest},
			ResolvedFrom: "official", ResolvedCanonical: "ghcr.io/oakwood-commons",
		}},
	}
	dir := t.TempDir()
	lockPath := filepath.Join(dir, DefaultLockFileName)

	res, err := UpdateVendoredDependencies(t.Context(), sol, existingLock, VendorUpdateRunOptions{
		BundleRoot: dir,
		LockPath:   lockPath,
		PluginOptions: &VendorAllPluginsOptions{
			CatalogResolver: aliasResolver,
			PluginFetcher:   pf,
			Platform:        "linux/amd64",
		},
	})
	require.NoError(t, err)

	for _, e := range res.PluginEntries {
		assert.NotEqual(t, UpdateStatusPruned, e.Status, "implicit official plugin %q must not be pruned", e.Name)
	}
	savedLock, err := LoadLockFile(lockPath)
	require.NoError(t, err)
	require.Len(t, savedLock.Plugins, 1)
	assert.Equal(t, "exec", savedLock.Plugins[0].Name)
	assert.Equal(t, "official", savedLock.Plugins[0].ResolvedFrom)
}

// TestUpdateVendoredDependencies_DeclaredOfficialStaysBound pins that a full
// vendor update keeps a declared official short name (no source) bound to the
// official catalog, the same way packaging does: a same-name artifact in an
// earlier catalog of the chain must not replace the official pin.
func TestUpdateVendoredDependencies_DeclaredOfficialStaysBound(t *testing.T) {
	t.Parallel()

	corp := newFakeRemoteSource("corp", "ghcr.io/corp", "exec", "1.9.0")
	officialSrc := newFakeRemoteSource("official", "ghcr.io/oakwood-commons", "exec", "1.2.3")
	pf, err := catalog.NewPluginFetcher(logr.Discard(), nil, corp, officialSrc)
	require.NoError(t, err)
	aliasResolver := newMultiAliasResolver("corp", "oci://ghcr.io/corp", "official", "oci://ghcr.io/oakwood-commons")

	sol := &solution.Solution{Bundle: solution.Bundle{Plugins: []solution.PluginDependency{shortExecDep()}}}
	digest := officialSrc.digestByPlat["linux/amd64"]
	existingLock := &LockFile{
		Version: LockFileVersion,
		Plugins: []LockPlugin{{
			Name: "exec", Kind: "provider", Version: "1.2.3", Constraint: "^1.0.0",
			Digest: digest, Digests: map[string]string{"linux/amd64": digest},
			ResolvedFrom: "official", ResolvedCanonical: "ghcr.io/oakwood-commons",
		}},
	}
	dir := t.TempDir()
	lockPath := filepath.Join(dir, DefaultLockFileName)

	_, err = UpdateVendoredDependencies(t.Context(), sol, existingLock, VendorUpdateRunOptions{
		BundleRoot: dir,
		LockPath:   lockPath,
		PluginOptions: &VendorAllPluginsOptions{
			CatalogResolver: aliasResolver,
			PluginFetcher:   pf,
			Platform:        "linux/amd64",
		},
	})
	require.NoError(t, err)
	assert.Zero(t, corp.findCalls, "a declared official short name must not search other catalogs")

	savedLock, err := LoadLockFile(lockPath)
	require.NoError(t, err)
	require.Len(t, savedLock.Plugins, 1)
	assert.Equal(t, "1.2.3", savedLock.Plugins[0].Version)
	assert.Equal(t, "official", savedLock.Plugins[0].ResolvedFrom)
	assert.Equal(t, "ghcr.io/oakwood-commons", savedLock.Plugins[0].ResolvedCanonical)
}

func TestHasPluginDependencies(t *testing.T) {
	t.Parallel()

	referencing := func(name string) *solution.Solution {
		return &solution.Solution{Spec: solution.Spec{
			Resolvers: map[string]*resolver.Resolver{
				"r": {Resolve: &resolver.ResolvePhase{With: []resolver.ProviderSource{{Provider: name}}}},
			},
		}}
	}
	tests := []struct {
		name string
		sol  *solution.Solution
		lock *LockFile
		want bool
	}{
		{name: "nil solution and lock", want: false},
		{name: "no plugins anywhere", sol: &solution.Solution{}, lock: &LockFile{}, want: false},
		{name: "lock pins plugins", sol: &solution.Solution{}, lock: &LockFile{Plugins: []LockPlugin{{Name: "exec"}}}, want: true},
		{
			name: "path child pins plugins", sol: &solution.Solution{},
			lock: &LockFile{Solutions: map[string]LockSolution{"helper": {Lock: &DependencyLock{Plugins: []LockPlugin{{Name: "exec"}}}}}},
			want: true,
		},
		{
			name: "published child lock pins plugins", sol: &solution.Solution{},
			lock: &LockFile{Solutions: map[string]LockSolution{"child": {Lock: &DependencyLock{Digest: "sha256:l", Plugins: []LockPlugin{{Name: "exec"}}}}}},
			want: false,
		},
		{name: "declared plugins", sol: &solution.Solution{Bundle: solution.Bundle{Plugins: []solution.PluginDependency{shortExecDep()}}}, want: true},
		{name: "implicit official provider", sol: referencing("exec"), want: true},
		{name: "builtin provider only", sol: referencing("static"), want: false},
		{name: "unknown provider only", sol: referencing("does-not-exist"), want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.want, HasPluginDependencies(t.Context(), tt.sol, tt.lock))
		})
	}
}

func TestDiffLockSolutions(t *testing.T) {
	t.Parallel()
	src := &solution.DependencySource{Registry: "ghcr.io/acme"}
	oldSols := map[string]LockSolution{
		"same":    {Name: "same", Version: "1.0.0", Digest: "sha256:a", ResolvedFrom: "x", Source: src},
		"bumped":  {Name: "bumped", Version: "1.0.0", Digest: "sha256:b"},
		"dropped": {Name: "dropped", Version: "0.9.0", Digest: "sha256:c"},
	}
	newSols := map[string]LockSolution{
		"same":   {Name: "same", Version: "1.0.0", Digest: "sha256:a", ResolvedFrom: "y", Source: &solution.DependencySource{Registry: "ghcr.io/acme"}},
		"bumped": {Name: "bumped", Version: "1.1.0", Digest: "sha256:d", Constraint: "^1.0.0"},
		"added":  {Name: "added", Version: "2.0.0", Digest: "sha256:e"},
	}

	got := diffLockSolutions(oldSols, newSols)
	require.Len(t, got, 4)
	assert.Equal(t, UpdateEntry{Alias: "added", Name: "added", Status: UpdateStatusAdded, LatestVersion: "2.0.0", LatestDigest: "sha256:e", NeedsUpdate: true}, got[0])
	assert.Equal(t, "bumped", got[1].Alias)
	assert.True(t, got[1].NeedsUpdate)
	assert.Equal(t, "1.0.0", got[1].LockedVersion)
	assert.Equal(t, "1.1.0", got[1].LatestVersion)
	assert.Equal(t, "same", got[2].Alias)
	assert.False(t, got[2].NeedsUpdate, "ResolvedFrom is informational and Source compares by value")
	assert.Equal(t, UpdateEntry{Alias: "dropped", Name: "dropped", Status: UpdateStatusPruned, LockedVersion: "0.9.0", LockedDigest: "sha256:c", NeedsUpdate: true}, got[3])

	assert.Empty(t, diffLockSolutions(nil, nil))
}

func TestLockSolutionsEqual(t *testing.T) {
	t.Parallel()
	base := LockSolution{Name: "a", Version: "1.0.0", Digest: "sha256:a"}
	assert.True(t, lockSolutionsEqual(base, base))

	withSource := base
	withSource.Source = &solution.DependencySource{Registry: "r"}
	assert.False(t, lockSolutionsEqual(base, withSource))

	withLock := base
	withLock.Lock = &DependencyLock{Digest: "sha256:l"}
	assert.False(t, lockSolutionsEqual(base, withLock))

	constraint := base
	constraint.Constraint = "^1.0.0"
	assert.False(t, lockSolutionsEqual(base, constraint))

	pathPins := func(version string) LockSolution {
		return LockSolution{Digest: "sha256:p", Lock: &DependencyLock{Plugins: []LockPlugin{lockedExec(version, nil)}}}
	}
	assert.True(t, lockSolutionsEqual(pathPins("1.0.0"), pathPins("1.0.0")))
	assert.False(t, lockSolutionsEqual(pathPins("1.0.0"), pathPins("1.1.0")), "a path child's scoped pins have no digest and compare directly")

	published := func(version string) LockSolution {
		return LockSolution{Digest: "sha256:a", Lock: &DependencyLock{Digest: "sha256:l", Plugins: []LockPlugin{lockedExec(version, nil)}}}
	}
	assert.True(t, lockSolutionsEqual(published("1.0.0"), published("1.1.0")), "a published lock compares by its digest")
}
