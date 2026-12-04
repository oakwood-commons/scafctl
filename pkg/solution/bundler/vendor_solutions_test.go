// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package bundler

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/catalog"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const childDoc = "apiVersion: scafctl.io/v1\nkind: Solution\nmetadata:\n  name: child\n  version: 1.0.0\nspec: {}\n"

const childDir = ".scafctl/vendor/child@1.0.0/"

func shortDep(alias, version string) PlannedSolutionDep {
	return PlannedSolutionDep{Dep: solution.SubSolution{Name: alias, Version: version}, Origin: OriginShortName}
}

func registryDep(alias, version, registry string) PlannedSolutionDep {
	return PlannedSolutionDep{
		Dep:    solution.SubSolution{Name: alias, Version: version, Source: &solution.DependencySource{Registry: registry, Artifact: "child"}},
		Origin: OriginRegistry,
	}
}

func builtDep(alias string) PlannedSolutionDep {
	return PlannedSolutionDep{
		Dep:    solution.SubSolution{Name: alias, Source: &solution.DependencySource{Built: true, Artifact: "child"}},
		Origin: OriginBuilt,
	}
}

func depPlan(entries ...PlannedSolutionDep) *SolutionDepPlan {
	return &SolutionDepPlan{Entries: entries}
}

// childBundleTar builds a bundle tar holding files plus a manifest.
func childBundleTar(t testing.TB, files map[string]string) []byte {
	t.Helper()
	root := t.TempDir()
	entries := make([]FileEntry, 0, len(files))
	for rel, content := range files {
		abs := filepath.Join(root, filepath.FromSlash(rel))
		require.NoError(t, os.MkdirAll(filepath.Dir(abs), 0o755))
		require.NoError(t, os.WriteFile(abs, []byte(content), 0o600))
		entries = append(entries, FileEntry{RelPath: rel, Source: ExplicitInclude})
	}
	data, _, err := CreateBundleTar(snapshotOf(t, root, entries), nil)
	require.NoError(t, err)
	return data
}

func mockArtifact(version, digest, catalogName, canonical string) MockSolution {
	return MockSolution{Name: "child", Version: version, Digest: digest, Catalog: catalogName, Canonical: canonical, Content: []byte(childDoc)}
}

var (
	artA10 = mockArtifact("1.0.0", "sha256:a10", "cat-a", "reg.a/org")
	artA12 = mockArtifact("1.2.0", "sha256:a12", "cat-a", "reg.a/org")
	artB10 = mockArtifact("1.0.0", "sha256:b10", "cat-b", "reg.b/org")
	artB12 = mockArtifact("1.2.0", "sha256:b12", "cat-b", "reg.b/org")

	testRemotes = map[string]MockRemote{
		"reg.a/org": {ID: "reg.a/org", Catalog: "cat-a"},
		"reg.b/org": {ID: "reg.b/org", Catalog: "cat-b"},
	}
)

func lockWith(alias string, entry LockSolution) *LockFile {
	return &LockFile{Version: LockFileVersion, Solutions: map[string]LockSolution{alias: entry}}
}

func TestVendorSolutions(t *testing.T) {
	lockedA10 := LockSolution{Name: "child", Constraint: "^1.0.0", Version: "1.0.0", Digest: "sha256:a10", ResolvedCanonical: "reg.a/org"}
	wrongDigest := func(_ context.Context, ref catalog.Reference, _ ...catalog.FetchOption) (*FetchedParts, error) {
		return &FetchedParts{SolutionParts: &catalog.SolutionParts{Content: []byte(childDoc), Ref: catalog.Reference{Name: ref.Name, Version: ref.Version, Digest: "sha256:other"}}}, nil
	}

	tests := []struct {
		name      string
		plan      *SolutionDepPlan
		artifacts []MockSolution
		lock      *LockFile
		update    func(string) bool
		fetch     func(context.Context, catalog.Reference, ...catalog.FetchOption) (*FetchedParts, error)
		noRes     bool
		noDigests bool
		wantErr   []string
		check     func(t *testing.T, res *VendorResult, m *MockSolutionResolver)
	}{
		{
			name:      "nil plan",
			artifacts: []MockSolution{artA10},
			check: func(t *testing.T, res *VendorResult, m *MockSolutionResolver) {
				assert.Empty(t, res.Solutions)
				assert.Empty(t, res.Lock.Solutions)
				assert.Empty(t, m.Fetches())
			},
		},
		{
			name:      "short name exact version",
			plan:      depPlan(shortDep("child", "1.0.0")),
			artifacts: []MockSolution{artA12, artA10},
			check: func(t *testing.T, res *VendorResult, _ *MockSolutionResolver) {
				require.Len(t, res.Solutions, 1)
				assert.Equal(t, VendoredSolution{
					Alias: "child", Name: "child", Version: "1.0.0", Digest: "sha256:a10", ResolvedFrom: "cat-a",
					ResolvedCanonical: "reg.a/org", Origin: "short-name", VendoredAt: childDir, Files: 1,
				}, res.Solutions[0])
				assert.Equal(t, []byte(childDoc), res.Fetched[childDir+"solution.yaml"])
				assert.Equal(t, []string{childDir + "solution.yaml"}, res.VendoredFiles)
				assert.Equal(t, []string{childDir}, res.Dirs)
				entry := res.Lock.Solutions["child"]
				assert.Nil(t, entry.Source)
				assert.Equal(t, "1.0.0", entry.Constraint)
				assert.Equal(t, childDir, entry.VendoredAt)
				assert.Empty(t, res.Warnings)
			},
		},
		{
			name:      "short name picks highest version across catalogs",
			plan:      depPlan(shortDep("child", "^1.0.0")),
			artifacts: []MockSolution{artA10, artB12},
			check: func(t *testing.T, res *VendorResult, m *MockSolutionResolver) {
				assert.Equal(t, "sha256:b12", res.Solutions[0].Digest)
				fetches := m.Fetches()
				require.Len(t, fetches, 1)
				assert.Equal(t, "reg.b/org", fetches[0].Ref.Remote, "the winner is fetched pinned to its origin")
				assert.Equal(t, "sha256:b12", fetches[0].Ref.Digest)
			},
		},
		{
			name:      "short name from a listing without digests",
			plan:      depPlan(shortDep("child", "^1.0.0")),
			artifacts: []MockSolution{artA10, artB12},
			noDigests: true,
			check: func(t *testing.T, res *VendorResult, m *MockSolutionResolver) {
				assert.Equal(t, "sha256:b12", res.Lock.Solutions["child"].Digest, "the lock records the served digest")
				fetches := m.Fetches()
				require.Len(t, fetches, 1)
				assert.Equal(t, "reg.b/org", fetches[0].Ref.Remote)
				assert.Equal(t, "1.2.0", fetches[0].Ref.Version.String())
				assert.Empty(t, fetches[0].Ref.Digest)
			},
		},
		{
			name:      "short name tie goes to the first catalog",
			plan:      depPlan(shortDep("child", "^1.0.0")),
			artifacts: []MockSolution{artB12, artA12},
			check: func(t *testing.T, res *VendorResult, _ *MockSolutionResolver) {
				assert.Equal(t, "cat-b", res.Solutions[0].ResolvedFrom)
			},
		},
		{
			name:      "latest skips pre-releases",
			plan:      depPlan(shortDep("child", "latest")),
			artifacts: []MockSolution{artA10, mockArtifact("2.0.0-rc.1", "sha256:rc", "cat-a", "reg.a/org")},
			check: func(t *testing.T, res *VendorResult, _ *MockSolutionResolver) {
				assert.Equal(t, "1.0.0", res.Solutions[0].Version)
			},
		},
		{
			name:      "short name without a match",
			plan:      depPlan(shortDep("child", "^3.0.0")),
			artifacts: []MockSolution{artA10},
			wantErr:   []string{"child: no version of child matches \"^3.0.0\""},
		},
		{
			name:      "short name with an invalid constraint",
			plan:      depPlan(shortDep("child", "not-a-version")),
			artifacts: []MockSolution{artA10},
			wantErr:   []string{"invalid version constraint"},
		},
		{
			name:      "listed digest differs from served digest",
			plan:      depPlan(shortDep("child", "^1.0.0")),
			artifacts: []MockSolution{artA10},
			fetch:     wrongDigest,
			wantErr:   []string{"does not match listed digest sha256:a10"},
		},
		{
			name:      "registry",
			plan:      depPlan(registryDep("child", "^1.0.0", "reg.b/org")),
			artifacts: []MockSolution{artB12},
			check: func(t *testing.T, res *VendorResult, m *MockSolutionResolver) {
				assert.Equal(t, "registry", res.Solutions[0].Origin)
				assert.Equal(t, "cat-b", res.Solutions[0].ResolvedFrom)
				assert.Equal(t, &solution.DependencySource{Registry: "reg.b/org", Artifact: "child"}, res.Lock.Solutions["child"].Source)
				fetches := m.Fetches()
				require.Len(t, fetches, 1)
				assert.Nil(t, fetches[0].Ref.Version, "registry entries fetch by constraint")
				assert.Equal(t, 2, fetches[0].Opts, "search order and constraint")
			},
		},
		{
			name:    "registry not configured",
			plan:    depPlan(registryDep("child", "", "reg.x/org")),
			wantErr: []string{`source.registry "reg.x/org" is not a configured catalog`},
		},
		{
			name:      "built is never replayed and warns",
			plan:      depPlan(builtDep("child")),
			artifacts: []MockSolution{mockArtifact("1.1.0", "sha256:l11", "local", "")},
			lock:      lockWith("child", LockSolution{Name: "child", Version: "1.1.0", Digest: "sha256:l11", ResolvedCanonical: "reg.a/org", Source: &solution.DependencySource{Built: true, Artifact: "child"}}),
			check: func(t *testing.T, res *VendorResult, _ *MockSolutionResolver) {
				assert.False(t, res.Solutions[0].Replayed)
				require.Len(t, res.Warnings, 1)
				assert.Contains(t, res.Warnings[0], "uses the local build child@1.1.0")
			},
		},
		{
			name:      "replays a matching lock entry",
			plan:      depPlan(shortDep("child", "^1.0.0")),
			artifacts: []MockSolution{artA10, artA12, artB12},
			lock:      lockWith("child", lockedA10),
			check: func(t *testing.T, res *VendorResult, m *MockSolutionResolver) {
				assert.Equal(t, "1.0.0", res.Solutions[0].Version)
				assert.True(t, res.Solutions[0].Replayed)
				assert.Equal(t, []byte(childDoc), res.Fetched[childDir+"solution.yaml"], "replayed children are rewritten")
				fetches := m.Fetches()
				require.Len(t, fetches, 1)
				assert.Equal(t, "reg.a/org", fetches[0].Ref.Remote)
				assert.Equal(t, "sha256:a10", fetches[0].Ref.Digest)
			},
		},
		{
			name:      "constraint change re-resolves",
			plan:      depPlan(shortDep("child", ">=1.0.0")),
			artifacts: []MockSolution{artA10, artA12},
			lock:      lockWith("child", lockedA10),
			check: func(t *testing.T, res *VendorResult, _ *MockSolutionResolver) {
				assert.Equal(t, "1.2.0", res.Solutions[0].Version)
				assert.False(t, res.Solutions[0].Replayed)
			},
		},
		{
			name:      "selected for update re-resolves",
			plan:      depPlan(shortDep("child", "^1.0.0")),
			artifacts: []MockSolution{artA10, artA12},
			lock:      lockWith("child", lockedA10),
			update:    UpdateAll,
			check: func(t *testing.T, res *VendorResult, _ *MockSolutionResolver) {
				assert.Equal(t, "1.2.0", res.Solutions[0].Version)
			},
		},
		{
			name:      "locked catalog no longer configured re-resolves",
			plan:      depPlan(shortDep("child", "^1.0.0")),
			artifacts: []MockSolution{artA10, artA12},
			lock:      lockWith("child", LockSolution{Name: "child", Constraint: "^1.0.0", Version: "1.0.0", Digest: "sha256:a10", ResolvedCanonical: "reg.gone/org"}),
			check: func(t *testing.T, res *VendorResult, _ *MockSolutionResolver) {
				assert.Equal(t, "1.2.0", res.Solutions[0].Version)
			},
		},
		{
			name:      "locked digest differs from served digest",
			plan:      depPlan(shortDep("child", "^1.0.0")),
			artifacts: []MockSolution{artA10},
			lock:      lockWith("child", lockedA10),
			fetch:     wrongDigest,
			wantErr:   []string{"served digest sha256:other does not match lock digest sha256:a10"},
		},
		{
			name:      "invalid locked version",
			plan:      depPlan(shortDep("child", "^1.0.0")),
			artifacts: []MockSolution{artA10},
			lock:      lockWith("child", LockSolution{Name: "child", Constraint: "^1.0.0", Version: "bogus", Digest: "sha256:a10", ResolvedCanonical: "reg.a/org"}),
			wantErr:   []string{`locked version "bogus"`},
		},
		{
			name: "child bundle is unpacked under vendoredAt",
			plan: depPlan(shortDep("child", "1.0.0")),
			artifacts: []MockSolution{{
				Name: "child", Version: "1.0.0", Digest: "sha256:a10", Catalog: "cat-a", Canonical: "reg.a/org",
				Content: []byte(childDoc), Bundle: childBundleTar(t, map[string]string{"templates/a.txt": "a"}),
			}},
			check: func(t *testing.T, res *VendorResult, _ *MockSolutionResolver) {
				assert.Equal(t, 3, res.Solutions[0].Files)
				assert.Equal(t, []byte("a"), res.Fetched[childDir+"templates/a.txt"])
				assert.Contains(t, res.Fetched, childDir+BundleManifestPath)
			},
		},
		{
			name: "child bundle with solution.yaml collides",
			plan: depPlan(shortDep("child", "1.0.0")),
			artifacts: []MockSolution{{
				Name: "child", Version: "1.0.0", Digest: "sha256:a10", Catalog: "cat-a", Canonical: "reg.a/org",
				Content: []byte(childDoc), Bundle: childBundleTar(t, map[string]string{"solution.yaml": "x"}),
			}},
			wantErr: []string{"collides with the solution document"},
		},
		{
			name: "invalid child lock layer",
			plan: depPlan(shortDep("child", "1.0.0")),
			artifacts: []MockSolution{{
				Name: "child", Version: "1.0.0", Digest: "sha256:a10", Catalog: "cat-a", Canonical: "reg.a/org",
				Content: []byte(childDoc), Lock: []byte("not json"),
			}},
			wantErr: []string{"reading lock of child@1.0.0"},
		},
		{
			name: "two digests for one directory conflict",
			plan: depPlan(
				PlannedSolutionDep{Dep: solution.SubSolution{Name: "one", Version: "1.0.0", Source: &solution.DependencySource{Artifact: "child"}}, Origin: OriginShortName},
				PlannedSolutionDep{Dep: solution.SubSolution{Name: "two", Version: "1.0.0", Source: &solution.DependencySource{Artifact: "child"}}, Origin: OriginShortName},
			),
			artifacts: []MockSolution{artA10, artB10},
			lock: &LockFile{Version: LockFileVersion, Solutions: map[string]LockSolution{
				"two": {Name: "child", Constraint: "1.0.0", Version: "1.0.0", Digest: "sha256:b10", ResolvedCanonical: "reg.b/org", Source: &solution.DependencySource{Artifact: "child"}},
			}},
			wantErr: []string{"two: .scafctl/vendor/child@1.0.0/: digest sha256:b10 conflicts with sha256:a10"},
		},
		{
			name: "aliases sharing an artifact share its directory",
			plan: depPlan(
				PlannedSolutionDep{Dep: solution.SubSolution{Name: "one", Version: "1.0.0", Source: &solution.DependencySource{Artifact: "child"}}, Origin: OriginShortName},
				PlannedSolutionDep{Dep: solution.SubSolution{Name: "two", Version: "1.0.0", Source: &solution.DependencySource{Artifact: "child"}}, Origin: OriginShortName},
			),
			artifacts: []MockSolution{artA10},
			check: func(t *testing.T, res *VendorResult, _ *MockSolutionResolver) {
				assert.Equal(t, []string{childDir}, res.Dirs)
				assert.Equal(t, 1, res.Solutions[1].Files)
			},
		},
		{
			name:    "no resolver",
			plan:    depPlan(shortDep("child", "1.0.0")),
			noRes:   true,
			wantErr: []string{"no catalog resolver configured"},
		},
		{
			name: "served without a version",
			plan: depPlan(shortDep("child", "1.0.0")),
			fetch: func(context.Context, catalog.Reference, ...catalog.FetchOption) (*FetchedParts, error) {
				return &FetchedParts{SolutionParts: &catalog.SolutionParts{Ref: catalog.Reference{Name: "child"}}}, nil
			},
			wantErr: []string{"served no version"},
		},
		{
			name:    "errors are collected per alias",
			plan:    depPlan(shortDep("one", "^9.0.0"), registryDep("two", "", "reg.x/org")),
			wantErr: []string{"one: no version of one", `two: source.registry "reg.x/org"`},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := &MockSolutionResolver{Artifacts: tt.artifacts, Remotes: testRemotes, FetchFunc: tt.fetch, ListWithoutDigests: tt.noDigests}
			opts := SolutionVendorOptions{BundleRoot: t.TempDir(), ExistingLock: tt.lock, Resolver: m, Update: tt.update}
			if tt.noRes {
				opts.Resolver = nil
			}
			res, err := VendorSolutions(t.Context(), tt.plan, opts)
			if len(tt.wantErr) > 0 {
				require.Error(t, err)
				for _, want := range tt.wantErr {
					assert.Contains(t, err.Error(), want)
				}
				return
			}
			require.NoError(t, err)
			tt.check(t, res, m)
		})
	}
}

func TestVendorSolutions_ListError(t *testing.T) {
	m := &MockSolutionResolver{ListErr: errors.New("boom")}
	_, err := VendorSolutions(t.Context(), depPlan(shortDep("child", "^1.0.0")), SolutionVendorOptions{Resolver: m})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "listing versions of child: boom")
}

func TestVendorSolutions_PreReleaseContext(t *testing.T) {
	m := &MockSolutionResolver{Artifacts: []MockSolution{artA10, mockArtifact("2.0.0-rc.1", "sha256:rc", "cat-a", "reg.a/org")}}
	ctx := catalog.WithIncludePreRelease(t.Context())
	res, err := VendorSolutions(ctx, depPlan(shortDep("child", "")), SolutionVendorOptions{Resolver: m})
	require.NoError(t, err)
	assert.Equal(t, "2.0.0-rc.1", res.Solutions[0].Version)
}

func TestVendorSolutions_PathEntry(t *testing.T) {
	root := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(root, "children"), 0o755))
	childPath := filepath.Join(root, "children", "helper.yaml")
	require.NoError(t, os.WriteFile(childPath, []byte(childDoc), 0o600))

	plan := depPlan(PlannedSolutionDep{
		Dep:    solution.SubSolution{Name: "helper", Source: &solution.DependencySource{Path: "./children/helper.yaml"}},
		Origin: OriginPath,
		File:   "children/helper.yaml",
	})
	res, err := VendorSolutions(t.Context(), plan, SolutionVendorOptions{BundleRoot: root})
	require.NoError(t, err)

	want, err := PathChildDigest(root, []string{"children/helper.yaml"}, nil)
	require.NoError(t, err)
	require.Len(t, res.Solutions, 1)
	assert.Equal(t, VendoredSolution{Alias: "helper", Digest: want, Origin: "path", Files: 1}, res.Solutions[0])
	assert.Equal(t, LockSolution{Digest: want, Source: &solution.DependencySource{Path: "./children/helper.yaml"}}, res.Lock.Solutions["helper"])
	assert.Empty(t, res.Fetched, "path children are bundled by discovery, not vendored")

	require.NoError(t, os.WriteFile(childPath, []byte(childDoc+"# changed\n"), 0o600))
	changed, err := VendorSolutions(t.Context(), plan, SolutionVendorOptions{BundleRoot: root})
	require.NoError(t, err)
	assert.NotEqual(t, want, changed.Solutions[0].Digest)

	require.NoError(t, os.Remove(childPath))
	_, err = VendorSolutions(t.Context(), plan, SolutionVendorOptions{BundleRoot: root})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "helper: reading children/helper.yaml")
}

func TestVendorSolutions_ChildLock(t *testing.T) {
	leafPins := []LockPlugin{lockedExec("1.0.0", nil)}
	childLock := &LockFile{
		Version: LockFileVersion,
		Plugins: []LockPlugin{lockedExec("1.2.3", nil)},
		Solutions: map[string]LockSolution{
			"leaf": {
				Name: "leaf", Version: "2.0.0", Digest: "sha256:leaf", VendoredAt: ".scafctl/vendor/leaf@2.0.0/",
				Lock: &DependencyLock{Digest: "sha256:leaflock", Plugins: leafPins},
			},
		},
	}
	rawLock, err := MarshalLockJSON(childLock)
	require.NoError(t, err)
	withPlugins := strings.Replace(childDoc, "spec: {}\n", "bundle:\n  plugins:\n    - name: exec\n      kind: provider\n      version: ^1.0.0\nspec: {}\n", 1)
	withSolutions := strings.Replace(childDoc, "spec: {}\n", "bundle:\n  solutions:\n    - name: leaf\n      version: 2.0.0\nspec: {}\n", 1)

	tests := []struct {
		name    string
		content string
		lock    []byte
		wantErr string
		check   func(t *testing.T, dl *DependencyLock)
	}{
		{
			name:    "published lock is copied with nested locks",
			content: withSolutions,
			lock:    rawLock,
			check: func(t *testing.T, dl *DependencyLock) {
				require.NotNil(t, dl)
				assert.Equal(t, fmt.Sprintf("sha256:%x", sha256.Sum256(rawLock)), dl.Digest)
				assert.Equal(t, childLock.Plugins, dl.Plugins)
				require.Contains(t, dl.Solutions, "leaf")
				assert.Equal(t, ".scafctl/vendor/leaf@2.0.0/", dl.Solutions["leaf"].VendoredAt, "nested paths stay relative to the child")
				assert.Equal(t, leafPins, dl.Solutions["leaf"].Lock.Plugins, "grandchild pins carry through")
			},
		},
		{
			name:    "no dependencies and no lock",
			content: childDoc,
			check:   func(t *testing.T, dl *DependencyLock) { assert.Nil(t, dl) },
		},
		{name: "plugins without a lock", content: withPlugins, wantErr: "child@1.0.0 declares bundle.plugins or bundle.solutions but was published without a lock"},
		{name: "solutions without a lock", content: withSolutions, wantErr: "published without a lock; rebuild and republish it"},
		{name: "unparsable child", content: "metadata: [", wantErr: "parsing child@1.0.0"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := &MockSolutionResolver{Artifacts: []MockSolution{{
				Name: "child", Version: "1.0.0", Digest: "sha256:a10", Catalog: "cat-a", Canonical: "reg.a/org",
				Content: []byte(tt.content), Lock: tt.lock,
			}}}
			res, err := VendorSolutions(t.Context(), depPlan(shortDep("child", "1.0.0")), SolutionVendorOptions{BundleRoot: t.TempDir(), Resolver: m})
			if tt.wantErr != "" {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tt.wantErr)
				return
			}
			require.NoError(t, err)
			tt.check(t, res.Lock.Solutions["child"].Lock)
		})
	}
}

// pathPluginCall records one PathPluginResolver call.
type pathPluginCall struct {
	child    string
	existing []LockPlugin
	replay   bool
}

func writeFile(t *testing.T, root, rel, content string) {
	t.Helper()
	p := filepath.Join(root, filepath.FromSlash(rel))
	require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o755))
	require.NoError(t, os.WriteFile(p, []byte(content), 0o600))
}

func TestVendorSolutions_PathPlugins(t *testing.T) {
	helperSrc := &solution.DependencySource{Path: "./children/helper.yaml"}
	pinned := []LockPlugin{lockedExec("1.2.3", nil)}
	prevPins := []LockPlugin{lockedExec("1.0.0", nil)}
	prevEntry := func(src *solution.DependencySource) *LockFile {
		return lockWith("helper", LockSolution{Digest: "sha256:old", Source: src, Lock: &DependencyLock{Plugins: prevPins}})
	}
	pathEntry := func(alias, file string) PlannedSolutionDep {
		return PlannedSolutionDep{
			Dep:    solution.SubSolution{Name: alias, Source: &solution.DependencySource{Path: "./" + file}},
			Origin: OriginPath,
			File:   file,
		}
	}

	tests := []struct {
		name      string
		plan      *SolutionDepPlan
		lock      *LockFile
		update    func(string) bool
		noPlugins bool
		pins      func(child string) ([]LockPlugin, error)
		wantErr   string
		wantCalls []pathPluginCall
		check     func(t *testing.T, lock *LockFile)
	}{
		{
			name:      "first build pins into the scoped lock",
			plan:      depPlan(pathEntry("helper", "children/helper.yaml")),
			wantCalls: []pathPluginCall{{child: "helper"}},
			check: func(t *testing.T, lock *LockFile) {
				assert.Equal(t, &DependencyLock{Plugins: pinned}, lock.Solutions["helper"].Lock)
				assert.Empty(t, lock.Plugins, "scoped pins never reach the parent's plugins")
			},
		},
		{
			name:      "rebuild replays the previous pins",
			plan:      depPlan(pathEntry("helper", "children/helper.yaml")),
			lock:      prevEntry(helperSrc),
			wantCalls: []pathPluginCall{{child: "helper", existing: prevPins, replay: true}},
		},
		{
			name:      "update re-resolves the selected alias",
			plan:      depPlan(pathEntry("helper", "children/helper.yaml")),
			lock:      prevEntry(helperSrc),
			update:    func(alias string) bool { return alias == "helper" },
			wantCalls: []pathPluginCall{{child: "helper"}},
		},
		{
			name:      "update of another alias replays",
			plan:      depPlan(pathEntry("helper", "children/helper.yaml")),
			lock:      prevEntry(helperSrc),
			update:    func(alias string) bool { return alias == "other" },
			wantCalls: []pathPluginCall{{child: "helper", existing: prevPins, replay: true}},
		},
		{
			name:      "changed declaration re-resolves",
			plan:      depPlan(pathEntry("helper", "children/helper.yaml")),
			lock:      prevEntry(&solution.DependencySource{Path: "./elsewhere.yaml"}),
			wantCalls: []pathPluginCall{{child: "helper"}},
		},
		{
			name:      "nothing to pin leaves no scoped lock",
			plan:      depPlan(pathEntry("helper", "children/helper.yaml")),
			pins:      func(string) ([]LockPlugin, error) { return nil, nil },
			wantCalls: []pathPluginCall{{child: "helper"}},
			check:     func(t *testing.T, lock *LockFile) { assert.Nil(t, lock.Solutions["helper"].Lock) },
		},
		{
			name:    "resolver error",
			plan:    depPlan(pathEntry("helper", "children/helper.yaml")),
			pins:    func(string) ([]LockPlugin, error) { return nil, errors.New("no exec") },
			wantErr: "helper: no exec",
		},
		{
			name: "siblings pin independently",
			plan: depPlan(pathEntry("helper", "children/helper.yaml"), pathEntry("other", "children/other.yaml")),
			pins: func(child string) ([]LockPlugin, error) {
				if child == "other" {
					return []LockPlugin{lockedExec("2.0.0", nil)}, nil
				}
				return pinned, nil
			},
			wantCalls: []pathPluginCall{{child: "helper"}, {child: "other"}},
			check: func(t *testing.T, lock *LockFile) {
				assert.Equal(t, "1.2.3", lock.Solutions["helper"].Lock.Plugins[0].Version)
				assert.Equal(t, "2.0.0", lock.Solutions["other"].Lock.Plugins[0].Version)
			},
		},
		{
			name:      "without a resolver the previous scoped lock carries over",
			plan:      depPlan(pathEntry("helper", "children/helper.yaml")),
			lock:      prevEntry(helperSrc),
			noPlugins: true,
			check: func(t *testing.T, lock *LockFile) {
				assert.Equal(t, prevPins, lock.Solutions["helper"].Lock.Plugins)
			},
		},
		{
			name:      "without a resolver a changed declaration drops the scoped lock",
			plan:      depPlan(pathEntry("helper", "children/helper.yaml")),
			lock:      prevEntry(&solution.DependencySource{Path: "./elsewhere.yaml"}),
			noPlugins: true,
			check:     func(t *testing.T, lock *LockFile) { assert.Nil(t, lock.Solutions["helper"].Lock) },
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := t.TempDir()
			writeFile(t, root, "children/helper.yaml", strings.Replace(childDoc, "name: child", "name: helper", 1))
			writeFile(t, root, "children/other.yaml", strings.Replace(childDoc, "name: child", "name: other", 1))
			var calls []pathPluginCall
			opts := SolutionVendorOptions{BundleRoot: root, ExistingLock: tt.lock, Update: tt.update}
			if !tt.noPlugins {
				opts.PathPlugins = func(_ context.Context, child *solution.Solution, existing *LockFile) ([]LockPlugin, error) {
					call := pathPluginCall{child: child.Metadata.Name}
					if existing != nil {
						call.existing, call.replay = existing.Plugins, true
					}
					calls = append(calls, call)
					if tt.pins != nil {
						return tt.pins(child.Metadata.Name)
					}
					return pinned, nil
				}
			}
			res, err := VendorSolutions(t.Context(), tt.plan, opts)
			if tt.wantErr != "" {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tt.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.wantCalls, calls)
			if tt.check != nil {
				tt.check(t, res.Lock)
			}
		})
	}
}

func TestNewPathPluginResolver(t *testing.T) {
	pf := mustPluginFetcher(t,
		notFoundInCatalog(catalog.LocalCatalogName, "exec"),
		newFakeRemoteSource("official", "ghcr.io/oakwood-commons", "exec", "1.2.3"),
	)
	opts := VendorAllPluginsOptions{
		CatalogResolver: newTestAliasResolver("official", "oci://ghcr.io/oakwood-commons"),
		PluginFetcher:   pf,
		Platform:        "linux/amd64",
	}
	exec := func(context.Context, *solution.Solution) ([]solution.PluginDependency, error) {
		return []solution.PluginDependency{shortExecDep()}, nil
	}

	tests := []struct {
		name      string
		child     *solution.Solution
		deps      func(context.Context, *solution.Solution) ([]solution.PluginDependency, error)
		noCatalog bool
		wantErr   string
		want      func(t *testing.T, pins []LockPlugin)
	}{
		{
			name:  "pins the child's plugins",
			child: &solution.Solution{},
			deps:  exec,
			want: func(t *testing.T, pins []LockPlugin) {
				require.Len(t, pins, 1)
				assert.Equal(t, "exec", pins[0].Name)
				assert.Equal(t, "1.2.3", pins[0].Version)
			},
		},
		{
			name:  "no dependencies",
			child: &solution.Solution{},
			deps:  func(context.Context, *solution.Solution) ([]solution.PluginDependency, error) { return nil, nil },
			want:  func(t *testing.T, pins []LockPlugin) { assert.Nil(t, pins) },
		},
		{
			name:  "dependency error",
			child: &solution.Solution{},
			deps: func(context.Context, *solution.Solution) ([]solution.PluginDependency, error) {
				return nil, errors.New("boom")
			},
			wantErr: "boom",
		},
		{
			name:    "invalid bundle.plugins",
			child:   &solution.Solution{Bundle: solution.Bundle{Plugins: []solution.PluginDependency{{Name: "exec"}}}},
			deps:    exec,
			wantErr: "plugin validation failed",
		},
		{
			name:      "unresolvable plugin",
			deps:      exec,
			child:     &solution.Solution{},
			noCatalog: true,
			wantErr:   "pinning plugins",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resolverOpts := opts
			if tt.noCatalog {
				resolverOpts.PluginFetcher = mustPluginFetcher(t, notFoundInCatalog(catalog.LocalCatalogName, "exec"))
			}
			pins, err := NewPathPluginResolver(tt.deps, resolverOpts)(t.Context(), tt.child, nil)
			if tt.wantErr != "" {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tt.wantErr)
				return
			}
			require.NoError(t, err)
			tt.want(t, pins)
		})
	}
}

func TestPathChildFiles(t *testing.T) {
	root := t.TempDir()
	write := func(rel, content string) {
		abs := filepath.Join(root, filepath.FromSlash(rel))
		require.NoError(t, os.MkdirAll(filepath.Dir(abs), 0o755))
		require.NoError(t, os.WriteFile(abs, []byte(content), 0o600))
	}
	write("c/child.yaml", childDoc+"bundle:\n  include:\n    - data/*.txt\n")
	write("c/data/a.txt", "a")
	write("bad.yaml", "spec: [unclosed")

	files, err := PathChildFiles(root, "c/child.yaml")
	require.NoError(t, err)
	assert.Equal(t, []string{"c/child.yaml", "c/data/a.txt"}, files)

	_, err = PathChildFiles(root, "bad.yaml")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "parsing bad.yaml")

	_, err = PathChildFiles(root, "missing.yaml")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "reading missing.yaml")
}

func TestPathChildDigest(t *testing.T) {
	files := map[string][]byte{filepath.Join("r", "a"): []byte("1"), filepath.Join("r", "b"): []byte("2")}
	read := func(p string) ([]byte, error) {
		if c, ok := files[p]; ok {
			return c, nil
		}
		return nil, os.ErrNotExist
	}

	d1, err := PathChildDigest("r", []string{"a", "b"}, read)
	require.NoError(t, err)
	d2, err := PathChildDigest("r", []string{"b", "a"}, read)
	require.NoError(t, err)
	assert.Equal(t, d1, d2, "order does not matter")
	assert.Regexp(t, `^sha256:[0-9a-f]{64}$`, d1)

	files[filepath.Join("r", "b")] = []byte("3")
	d3, err := PathChildDigest("r", []string{"a", "b"}, read)
	require.NoError(t, err)
	assert.NotEqual(t, d1, d3, "content changes the digest")

	d4, err := PathChildDigest("r", []string{"a"}, read)
	require.NoError(t, err)
	assert.NotEqual(t, d1, d4, "the file set changes the digest")

	_, err = PathChildDigest("r", []string{"missing"}, read)
	require.ErrorIs(t, err, os.ErrNotExist)
}

type tarEntry struct {
	name     string
	typeflag byte
	content  string
	linkname string
}

func rawTar(t *testing.T, entries ...tarEntry) []byte {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, e := range entries {
		hdr := &tar.Header{Name: e.name, Typeflag: e.typeflag, Mode: 0o644, Size: int64(len(e.content)), Linkname: e.linkname}
		if e.typeflag != tar.TypeReg {
			hdr.Size = 0
		}
		require.NoError(t, tw.WriteHeader(hdr))
		if hdr.Size > 0 {
			_, err := tw.Write([]byte(e.content))
			require.NoError(t, err)
		}
	}
	require.NoError(t, tw.Close())
	return buf.Bytes()
}

func TestReadBundleTarFiles(t *testing.T) {
	manifest := tarEntry{name: BundleManifestPath, typeflag: tar.TypeReg, content: "{}"}

	tests := []struct {
		name    string
		data    []byte
		max     int64
		want    map[string][]byte
		wantErr string
		wantIs  error
	}{
		{
			name: "regular files and directories",
			data: rawTar(t, tarEntry{name: "templates/", typeflag: tar.TypeDir}, tarEntry{name: "templates/a.txt", typeflag: tar.TypeReg, content: "a"}, manifest),
			want: map[string][]byte{"templates/a.txt": []byte("a"), BundleManifestPath: []byte("{}")},
		},
		{name: "escaping entry", data: rawTar(t, tarEntry{name: "../x", typeflag: tar.TypeReg, content: "x"}, manifest), wantErr: "escapes the bundle"},
		{name: "absolute entry", data: rawTar(t, tarEntry{name: "/etc/x", typeflag: tar.TypeReg, content: "x"}, manifest), wantErr: "escapes the bundle"},
		{name: "symlink", data: rawTar(t, tarEntry{name: "link", typeflag: tar.TypeSymlink, linkname: "/etc/passwd"}, manifest), wantErr: "is not a regular file"},
		{name: "missing manifest", data: rawTar(t, tarEntry{name: "a.txt", typeflag: tar.TypeReg, content: "a"}), wantErr: "does not contain a manifest"},
		{name: "over budget", data: rawTar(t, tarEntry{name: "a.txt", typeflag: tar.TypeReg, content: "abcdef"}, manifest), max: 3, wantIs: ErrBundleTooLarge},
		{name: "corrupt", data: []byte("not a tar archive at all, but long enough to be read as a header block"), wantErr: "reading tar entry"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			limit := tt.max
			if limit == 0 {
				limit = DefaultMaxBundleSize
			}
			got, err := readBundleTarFiles(tt.data, &extractBudget{max: limit, remaining: limit})
			switch {
			case tt.wantIs != nil:
				require.ErrorIs(t, err, tt.wantIs)
			case tt.wantErr != "":
				require.Error(t, err)
				assert.Contains(t, err.Error(), tt.wantErr)
			default:
				require.NoError(t, err)
				assert.Equal(t, tt.want, got)
			}
		})
	}
}

func TestVendorResult_WriteFilesReplacesDirs(t *testing.T) {
	root := t.TempDir()
	stale := filepath.Join(root, filepath.FromSlash(childDir), "stale.txt")
	require.NoError(t, os.MkdirAll(filepath.Dir(stale), 0o755))
	require.NoError(t, os.WriteFile(stale, []byte("old"), 0o600))

	res := &VendorResult{Fetched: map[string][]byte{childDir + "solution.yaml": []byte(childDoc)}, Dirs: []string{childDir}}
	require.NoError(t, res.WriteFiles(root))

	assert.NoFileExists(t, stale)
	got, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(childDir), "solution.yaml"))
	require.NoError(t, err)
	assert.Equal(t, childDoc, string(got))

	bad := &VendorResult{Dirs: []string{"../outside/"}}
	require.Error(t, bad.WriteFiles(root))
}

func TestPruneVendored(t *testing.T) {
	root := t.TempDir()
	for _, dir := range []string{"old@1.0.0", "keep@1.0.0"} {
		p := filepath.Join(root, ".scafctl", "vendor", dir, "solution.yaml")
		require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o755))
		require.NoError(t, os.WriteFile(p, []byte(childDoc), 0o600))
	}
	oldSols := map[string]LockSolution{
		"old":  {VendoredAt: ".scafctl/vendor/old@1.0.0/"},
		"keep": {VendoredAt: ".scafctl/vendor/keep@1.0.0/"},
		"path": {Digest: "sha256:x"},
	}
	newSols := map[string]LockSolution{"keep": {VendoredAt: ".scafctl/vendor/keep@1.0.0/"}}

	require.NoError(t, PruneVendored(root, oldSols, newSols))
	assert.NoDirExists(t, filepath.Join(root, ".scafctl", "vendor", "old@1.0.0"))
	assert.DirExists(t, filepath.Join(root, ".scafctl", "vendor", "keep@1.0.0"))

	require.NoError(t, PruneVendored(t.TempDir(), oldSols, nil), "a missing vendor dir is not an error")
	require.NoError(t, PruneVendored(root, nil, newSols))
}

func TestUpdateVendoredDependencies_Declared(t *testing.T) {
	setup := func(t *testing.T) (string, string, *LockFile) {
		t.Helper()
		root := t.TempDir()
		writeFile(t, root, "children/helper.yaml", childDoc)
		writeFile(t, root, childDir+"solution.yaml", childDoc)
		helper, err := PathChildDigest(root, []string{"children/helper.yaml"}, nil)
		require.NoError(t, err)
		lock := &LockFile{Version: LockFileVersion, Solutions: map[string]LockSolution{
			"child":  {Name: "child", Constraint: "^1.0.0", Version: "1.0.0", Digest: "sha256:a10", ResolvedFrom: "cat-a", ResolvedCanonical: "reg.a/org", VendoredAt: childDir},
			"helper": {Digest: helper, Source: &solution.DependencySource{Path: "children/helper.yaml"}},
		}}
		lockPath := filepath.Join(root, DefaultLockFileName)
		require.NoError(t, WriteLockFile(lockPath, lock))
		return root, lockPath, lock
	}
	sol := parseSolDeps(t, strings.Replace(declaredParent, "version: 1.0.0", "version: ^1.0.0", 1))
	resolver := func() *MockSolutionResolver {
		return &MockSolutionResolver{Artifacts: []MockSolution{artA10, artA12}, Remotes: testRemotes}
	}

	t.Run("dry run reports without writing", func(t *testing.T) {
		root, lockPath, lock := setup(t)
		res, err := UpdateVendoredDependencies(t.Context(), sol, lock, VendorUpdateRunOptions{
			BundleRoot: root, LockPath: lockPath, DryRun: true, SolutionResolver: resolver(),
		})
		require.NoError(t, err)
		assert.Equal(t, 1, res.UpdateCount)
		require.Len(t, res.Entries, 2)
		assert.Equal(t, UpdateEntry{Alias: "child", Name: "child", Constraint: "^1.0.0", Status: UpdateStatusUpdated, LockedVersion: "1.0.0", LockedDigest: "sha256:a10", LatestVersion: "1.2.0", LatestDigest: "sha256:a12", NeedsUpdate: true}, res.Entries[0])
		assert.DirExists(t, filepath.Join(root, childDir))
		reloaded, err := LoadLockFile(lockPath)
		require.NoError(t, err)
		assert.Equal(t, "1.0.0", reloaded.Solutions["child"].Version)
	})

	t.Run("filter to an unchanged alias replays the rest", func(t *testing.T) {
		root, lockPath, lock := setup(t)
		m := resolver()
		res, err := UpdateVendoredDependencies(t.Context(), sol, lock, VendorUpdateRunOptions{
			BundleRoot: root, LockPath: lockPath, Dependencies: []string{"helper"}, SolutionResolver: m,
		})
		require.NoError(t, err)
		assert.Equal(t, 0, res.UpdateCount)
		require.Len(t, m.Fetches(), 1)
		assert.Equal(t, "sha256:a10", m.Fetches()[0].Ref.Digest, "child is replayed by its locked digest")
	})

	t.Run("full update vendors the new version and prunes the old", func(t *testing.T) {
		root, lockPath, lock := setup(t)
		res, err := UpdateVendoredDependencies(t.Context(), sol, lock, VendorUpdateRunOptions{
			BundleRoot: root, LockPath: lockPath, SolutionResolver: resolver(),
		})
		require.NoError(t, err)
		assert.Equal(t, 1, res.UpdateCount)
		reloaded, err := LoadLockFile(lockPath)
		require.NoError(t, err)
		child := reloaded.Solutions["child"]
		assert.Equal(t, "1.2.0", child.Version)
		assert.FileExists(t, filepath.Join(root, filepath.FromSlash(child.VendoredAt), "solution.yaml"))
		assert.NoDirExists(t, filepath.Join(root, childDir))
		assert.Equal(t, lock.Solutions["helper"], reloaded.Solutions["helper"])
	})

	t.Run("path child plugins re-resolve into its scoped lock", func(t *testing.T) {
		root, lockPath, lock := setup(t)
		writeFile(t, root, "children/helper.yaml", strings.Replace(childDoc, "spec: {}\n", "bundle:\n  plugins:\n    - name: exec\n      kind: provider\n      version: ^1.0.0\nspec: {}\n", 1))
		digest, err := PathChildDigest(root, []string{"children/helper.yaml"}, nil)
		require.NoError(t, err)
		helper := lock.Solutions["helper"]
		helper.Digest = digest
		helper.Lock = &DependencyLock{Plugins: []LockPlugin{lockedExec("1.0.0", nil)}}
		lock.Solutions["helper"] = helper
		require.NoError(t, WriteLockFile(lockPath, lock))

		pluginOpts := &VendorAllPluginsOptions{
			CatalogResolver: newTestAliasResolver("official", "oci://ghcr.io/oakwood-commons"),
			PluginFetcher: mustPluginFetcher(t,
				notFoundInCatalog(catalog.LocalCatalogName, "exec"),
				newFakeRemoteSource("official", "ghcr.io/oakwood-commons", "exec", "1.2.3"),
			),
			Platform: "linux/amd64",
		}
		res, err := UpdateVendoredDependencies(t.Context(), sol, lock, VendorUpdateRunOptions{
			BundleRoot: root, LockPath: lockPath, Dependencies: []string{"helper"},
			SolutionResolver: resolver(), PluginOptions: pluginOpts,
		})
		require.NoError(t, err)
		assert.Equal(t, 1, res.UpdateCount)
		reloaded, err := LoadLockFile(lockPath)
		require.NoError(t, err)
		require.NotNil(t, reloaded.Solutions["helper"].Lock)
		assert.Equal(t, "1.2.3", reloaded.Solutions["helper"].Lock.Plugins[0].Version)
		assert.Empty(t, reloaded.Solutions["helper"].Lock.Digest)
		assert.Empty(t, reloaded.Plugins, "scoped pins never reach the parent's plugins")
		assert.Equal(t, "1.0.0", reloaded.Solutions["child"].Version)
	})

	t.Run("unknown filter", func(t *testing.T) {
		root, lockPath, lock := setup(t)
		_, err := UpdateVendoredDependencies(t.Context(), sol, lock, VendorUpdateRunOptions{
			BundleRoot: root, LockPath: lockPath, Dependencies: []string{"nope"}, SolutionResolver: resolver(),
		})
		require.ErrorIs(t, err, ErrInvalidUpdateTarget)
	})

	t.Run("resolver comes from the fetcher", func(t *testing.T) {
		root, lockPath, lock := setup(t)
		_, err := UpdateVendoredDependencies(t.Context(), sol, lock, VendorUpdateRunOptions{
			BundleRoot: root, LockPath: lockPath, DryRun: true,
		})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "failed to vendor sub-solutions")
	})

	t.Run("invalid plan", func(t *testing.T) {
		root, lockPath, lock := setup(t)
		require.NoError(t, os.Remove(filepath.Join(root, "children", "helper.yaml")))
		_, err := UpdateVendoredDependencies(t.Context(), sol, lock, VendorUpdateRunOptions{
			BundleRoot: root, LockPath: lockPath, SolutionResolver: resolver(),
		})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "invalid sub-solution dependencies")
	})
}

func BenchmarkVendorSolutions_Replay(b *testing.B) {
	m := &MockSolutionResolver{Artifacts: []MockSolution{artA10, artA12, artB12}, Remotes: testRemotes}
	plan := depPlan(shortDep("child", "^1.0.0"))
	lock := lockWith("child", LockSolution{Name: "child", Constraint: "^1.0.0", Version: "1.0.0", Digest: "sha256:a10", ResolvedCanonical: "reg.a/org"})
	opts := SolutionVendorOptions{ExistingLock: lock, Resolver: m}
	ctx := b.Context()

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if _, err := VendorSolutions(ctx, plan, opts); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkVendorSolutions_ShortName(b *testing.B) {
	m := &MockSolutionResolver{Artifacts: []MockSolution{artA10, artA12, artB12}, Remotes: testRemotes}
	plan := depPlan(shortDep("child", "^1.0.0"))
	opts := SolutionVendorOptions{Resolver: m}
	ctx := b.Context()

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if _, err := VendorSolutions(ctx, plan, opts); err != nil {
			b.Fatal(err)
		}
	}
}
