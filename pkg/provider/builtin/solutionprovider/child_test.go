// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package solutionprovider

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/Masterminds/semver/v3"
	"github.com/oakwood-commons/scafctl/pkg/catalog"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/solution/bundler"
	"github.com/oakwood-commons/scafctl/pkg/solution/execute"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func childYAML(name string) []byte {
	return []byte("apiVersion: scafctl.io/v1\nkind: Solution\nmetadata:\n  name: " + name + "\n  version: 1.0.0\nspec: {}\n")
}

// fakeSolutionResolver serves one fetched artifact.
type fakeSolutionResolver struct {
	parts    *bundler.FetchedParts
	err      error
	remoteOK bool
	fetched  []catalog.Reference
}

func (f *fakeSolutionResolver) ListSolutions(context.Context, string) ([]catalog.ArtifactInfo, error) {
	return nil, nil
}

func (f *fakeSolutionResolver) FetchParts(_ context.Context, ref catalog.Reference, _ ...catalog.FetchOption) (*bundler.FetchedParts, error) {
	f.fetched = append(f.fetched, ref)
	return f.parts, f.err
}

func (f *fakeSolutionResolver) ConfiguredRemote(string) (string, string, bool) {
	return "remote", "cat", f.remoteOK
}

func digestOf(b []byte) string {
	sum := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// fetchedParts returns parts serving content as c@1.0.0, with a bundle of
// files when files is non-empty.
func fetchedParts(t *testing.T, content []byte, files map[string]string) *bundler.FetchedParts {
	t.Helper()
	parts := &catalog.SolutionParts{
		Content: content,
		Ref: catalog.Reference{
			Kind:    catalog.ArtifactKindSolution,
			Name:    "c",
			Version: semver.MustParse("1.0.0"),
			Digest:  digestOf(content),
		},
	}
	if len(files) > 0 {
		snap := &bundler.FileSnapshot{}
		for rel, body := range files {
			snap.Files = append(snap.Files, bundler.SnapshotFile{RelPath: rel, Content: []byte(body), Digest: digestOf([]byte(body))})
			snap.TotalSize += int64(len(body))
		}
		tarData, _, err := bundler.CreateBundleTar(snap, nil)
		require.NoError(t, err)
		parts.Bundle = tarData
	}
	return &bundler.FetchedParts{SolutionParts: parts}
}

// catalogScope returns a scope whose solution declares the catalog child c at
// version 1.0.0, rooted in a temp dir.
func catalogScope(t *testing.T) *Scope {
	t.Helper()
	parent := &solution.Solution{Metadata: solution.Metadata{Name: "parent"}}
	parent.Bundle.Solutions = []solution.SubSolution{{Name: "c", Version: "1.0.0"}}
	return &Scope{Solution: parent, BundleRoot: t.TempDir()}
}

// lockedEntry is a usable lock entry for the catalog child declared by
// catalogScope.
func lockedEntry() bundler.LockSolution {
	return bundler.LockSolution{Name: "c", Constraint: "1.0.0", Version: "1.0.0", Digest: "sha256:abc"}
}

func withLock(s *Scope, entry bundler.LockSolution) *Scope {
	s.Lock = &bundler.LockFile{Version: 1, Solutions: map[string]bundler.LockSolution{"c": entry}}
	return s
}

func TestLocateChild_Errors(t *testing.T) {
	t.Parallel()

	p := New()
	tests := []struct {
		name    string
		ctx     func(t *testing.T) context.Context
		alias   string
		wantErr string
		wantIs  error
	}{
		{
			name:   "no scope",
			ctx:    func(*testing.T) context.Context { return testContext() },
			alias:  "child",
			wantIs: ErrNoScope,
		},
		{
			name: "undeclared alias",
			ctx: func(t *testing.T) context.Context {
				return newTestBundle(t, nil, "child").ctx(testContext(), nil)
			},
			alias:   "chld",
			wantErr: `is not declared in bundle.solutions`,
		},
		{
			name: "path source gives the migration error",
			ctx: func(t *testing.T) context.Context {
				return newTestBundle(t, nil, "child").ctx(testContext(), nil)
			},
			alias:   "./child.yaml",
			wantErr: "is a path, not an alias",
		},
		{
			name: "path escaping the bundle root",
			ctx: func(t *testing.T) context.Context {
				b := newTestBundle(t, nil)
				b.scope.Solution.Bundle.Solutions = []solution.SubSolution{{Name: "out", Source: &solution.DependencySource{Path: "../outside.yaml"}}}
				return b.ctx(testContext(), nil)
			},
			alias:   "out",
			wantErr: "escapes the bundle root",
		},
		{
			name: "path child declaring sub-solutions",
			ctx: func(t *testing.T) context.Context {
				b := newTestBundle(t, nil, "child")
				nested := append(childYAML("child"), []byte("bundle:\n  solutions:\n    - name: g\n      source:\n        path: ./g.yaml\n")...)
				require.NoError(t, os.WriteFile(b.file("child"), nested, 0o600))
				return b.ctx(testContext(), nil)
			},
			alias:   "child",
			wantErr: "declares bundle.solutions",
		},
		{
			name: "vendoredAt escaping the bundle root",
			ctx: func(t *testing.T) context.Context {
				e := lockedEntry()
				e.VendoredAt = "../elsewhere"
				return WithScope(testContext(), withLock(catalogScope(t), e))
			},
			alias:   "c",
			wantErr: `lock vendoredAt "../elsewhere" escapes the bundle root`,
		},
		{
			name: "missing vendored copy with no registry",
			ctx: func(t *testing.T) context.Context {
				e := lockedEntry()
				e.VendoredAt = ".scafctl/vendor/c@1.0.0"
				return WithScope(testContext(), withLock(catalogScope(t), e))
			},
			alias:   "c",
			wantErr: "vendored copy of c@1.0.0 is missing",
		},
		{
			name: "missing vendored copy with no catalog",
			ctx: func(t *testing.T) context.Context {
				e := lockedEntry()
				e.VendoredAt = ".scafctl/vendor/c@1.0.0"
				e.ResolvedCanonical = "ghcr.io/org/solutions"
				return WithScope(testContext(), withLock(catalogScope(t), e))
			},
			alias:   "c",
			wantErr: "no catalog is available to fetch it",
		},
		{
			name: "unlocked catalog child with no catalog",
			ctx: func(t *testing.T) context.Context {
				return WithScope(testContext(), catalogScope(t))
			},
			alias:   "c",
			wantErr: "no catalog is available to fetch it",
		},
		{
			name: "catalog that fails to open",
			ctx: func(t *testing.T) context.Context {
				s := catalogScope(t)
				s.Catalog = func(context.Context) (bundler.SolutionResolver, error) { return nil, errors.New("boom") }
				return WithScope(testContext(), s)
			},
			alias:   "c",
			wantErr: "opening catalog: boom",
		},
		{
			name: "unlocked child under RequireLock",
			ctx: func(t *testing.T) context.Context {
				s := catalogScope(t)
				s.RequireLock = true
				return WithScope(testContext(), s)
			},
			alias:   "c",
			wantErr: `sub-solution "c" has no lock entry; run build to update the lock`,
		},
		{
			name: "stale entry under RequireLock",
			ctx: func(t *testing.T) context.Context {
				e := lockedEntry()
				e.Constraint = "^1.0.0"
				s := withLock(catalogScope(t), e)
				s.RequireLock = true
				return WithScope(testContext(), s)
			},
			alias:   "c",
			wantErr: "has a stale lock entry",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			run, err := p.locateChild(tt.ctx(t), tt.alias)
			require.Error(t, err)
			assert.Nil(t, run)
			if tt.wantIs != nil {
				require.ErrorIs(t, err, tt.wantIs)
			}
			if tt.wantErr != "" {
				assert.Contains(t, err.Error(), tt.wantErr)
			}
		})
	}
}

func TestLocateChild_PathChildLockWarnings(t *testing.T) {
	t.Parallel()

	p := New()
	tests := []struct {
		name        string
		lock        func(b *testBundle) *bundler.LockFile
		wantWarning string
		wantLock    bool
	}{
		{
			name: "no lock file logs only",
			lock: func(*testBundle) *bundler.LockFile { return nil },
		},
		{
			name:        "lock without the entry warns",
			lock:        func(*testBundle) *bundler.LockFile { return &bundler.LockFile{Version: 1} },
			wantWarning: `sub-solution "child" has no lock entry`,
		},
		{
			name: "stale entry warns",
			lock: func(*testBundle) *bundler.LockFile {
				return &bundler.LockFile{Version: 1, Solutions: map[string]bundler.LockSolution{
					"child": {Source: &solution.DependencySource{Path: "./moved.yaml"}},
				}}
			},
			wantWarning: `sub-solution "child" has a stale lock entry`,
		},
		{
			name: "matching entry pins the child lock",
			lock: func(*testBundle) *bundler.LockFile {
				return &bundler.LockFile{Version: 1, Solutions: map[string]bundler.LockSolution{
					"child": {
						Source: &solution.DependencySource{Path: "./child.yaml"},
						Lock:   &bundler.DependencyLock{Plugins: []bundler.LockPlugin{{Name: "echo"}}},
					},
				}}
			},
			wantLock: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			b := newTestBundle(t, nil, "child")
			b.scope.Lock = tt.lock(b)

			run, err := p.locateChild(b.ctx(testContext(), nil), "child")
			require.NoError(t, err)
			t.Cleanup(run.cleanup)

			assert.Equal(t, "child", run.sol.Metadata.Name)
			assert.Equal(t, b.file("child"), run.key)
			assert.Equal(t, b.root, run.dir)
			assert.Equal(t, b.root, run.scope.BundleRoot, "a path child shares the parent's bundle root")
			if tt.wantWarning == "" {
				assert.Empty(t, run.warnings)
			} else {
				require.Len(t, run.warnings, 1)
				assert.Contains(t, run.warnings[0], tt.wantWarning)
			}
			if tt.wantLock {
				require.NotNil(t, run.scope.Lock)
				require.Len(t, run.scope.Lock.Plugins, 1)
				assert.Equal(t, "echo", run.scope.Lock.Plugins[0].Name)
			} else {
				assert.Nil(t, run.scope.Lock)
			}
		})
	}
}

func TestLocateChild_VendoredCatalogChild(t *testing.T) {
	t.Parallel()

	s := catalogScope(t)
	s.RequireLock = true
	e := lockedEntry()
	e.VendoredAt = ".scafctl/vendor/c@1.0.0"
	e.Lock = &bundler.DependencyLock{Solutions: map[string]bundler.LockSolution{"g": {Name: "g", Version: "2.0.0"}}}
	withLock(s, e)

	dir := filepath.Join(s.BundleRoot, ".scafctl", "vendor", "c@1.0.0")
	require.NoError(t, os.MkdirAll(dir, 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(dir, bundler.VendoredSolutionFileName), childYAML("c"), 0o600))

	run, err := New().locateChild(WithScope(testContext(), s), "c")
	require.NoError(t, err)
	t.Cleanup(run.cleanup)

	assert.Equal(t, "c", run.sol.Metadata.Name)
	assert.Equal(t, "c@1.0.0", run.key)
	assert.Equal(t, dir, run.dir)
	assert.Equal(t, dir, run.scope.BundleRoot, "nested vendoredAt paths resolve inside the vendored copy")
	assert.True(t, run.scope.RequireLock, "the child scope keeps the lock policy")
	assert.Empty(t, run.warnings)
	require.NotNil(t, run.scope.Lock)
	assert.Equal(t, "2.0.0", run.scope.Lock.Solutions["g"].Version)
	assert.Same(t, run.sol, run.scope.Solution)
}

func TestLocateChild_FetchesLockedChildWhenNotVendored(t *testing.T) {
	t.Parallel()

	content := childYAML("c")
	parts := fetchedParts(t, content, map[string]string{"templates/a.txt": "hello"})
	r := &fakeSolutionResolver{parts: parts, remoteOK: true}

	s := catalogScope(t)
	s.Catalog = func(context.Context) (bundler.SolutionResolver, error) { return r, nil }
	e := lockedEntry()
	e.VendoredAt = ".scafctl/vendor/c@1.0.0"
	e.ResolvedCanonical = "ghcr.io/org/solutions"
	e.Digest = digestOf(content)
	withLock(s, e)

	run, err := New().locateChild(WithScope(testContext(), s), "c")
	require.NoError(t, err)

	require.Len(t, r.fetched, 1)
	assert.Equal(t, e.Digest, r.fetched[0].Digest, "the fetch is pinned to the locked digest")
	assert.Equal(t, "remote", r.fetched[0].Remote)
	assert.Equal(t, "c", run.sol.Metadata.Name)
	assert.Equal(t, "c@1.0.0", run.key)
	assert.FileExists(t, filepath.Join(run.dir, "templates", "a.txt"))
	assert.FileExists(t, filepath.Join(run.dir, bundler.VendoredSolutionFileName))
	assert.Equal(t, run.dir, run.scope.BundleRoot)

	run.cleanup()
	assert.NoDirExists(t, run.dir, "cleanup removes the materialized copy")
}

func TestLocateChild_LockedFetchDigestMismatch(t *testing.T) {
	t.Parallel()

	r := &fakeSolutionResolver{parts: fetchedParts(t, childYAML("c"), nil), remoteOK: true}
	s := catalogScope(t)
	s.Catalog = func(context.Context) (bundler.SolutionResolver, error) { return r, nil }
	e := lockedEntry()
	e.ResolvedCanonical = "ghcr.io/org/solutions"
	withLock(s, e)

	_, err := New().locateChild(WithScope(testContext(), s), "c")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "does not match lock digest")
}

func TestLocateChild_ResolvesUnlockedCatalogChild(t *testing.T) {
	t.Parallel()

	r := &fakeSolutionResolver{parts: fetchedParts(t, childYAML("c"), nil)}
	s := catalogScope(t)
	s.Catalog = func(context.Context) (bundler.SolutionResolver, error) { return r, nil }

	run, err := New().locateChild(WithScope(testContext(), s), "c")
	require.NoError(t, err)

	require.Len(t, r.fetched, 1)
	assert.Equal(t, "1.0.0", r.fetched[0].Version.String(), "an exact declared version is fetched as is")
	assert.Equal(t, "c", run.sol.Metadata.Name)
	assert.Equal(t, "c@1.0.0", run.key)
	require.Len(t, run.warnings, 1)
	assert.Contains(t, run.warnings[0], `sub-solution "c" has no lock entry`)
	assert.Nil(t, run.scope.Lock, "an artifact published without a lock runs with none")

	run.cleanup()
	assert.NoDirExists(t, run.dir)
}

func TestLocateChild_MaterializeRejectsBundledSolutionFile(t *testing.T) {
	parts := fetchedParts(t, childYAML("c"), map[string]string{bundler.VendoredSolutionFileName: "shadow"})
	r := &fakeSolutionResolver{parts: parts}
	s := catalogScope(t)
	s.Catalog = func(context.Context) (bundler.SolutionResolver, error) { return r, nil }

	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)

	_, err := New().locateChild(WithScope(testContext(), s), "c")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "bundle already contains "+bundler.VendoredSolutionFileName)

	entries, readErr := os.ReadDir(tmp)
	require.NoError(t, readErr)
	assert.Empty(t, entries, "the failed materialization is cleaned up")
}

func TestBuildChildRegistry(t *testing.T) {
	t.Parallel()

	reg := provider.NewRegistry()
	lock := &bundler.LockFile{Version: 1}
	tests := []struct {
		name    string
		build   ChildRegistryBuilder
		wantErr string
	}{
		{name: "no builder", wantErr: "the solution scope has no child registry builder"},
		{
			name: "builder error",
			build: func(context.Context, *solution.Solution, *bundler.LockFile) (execute.ProviderLookup, func(), error) {
				return nil, nil, errors.New("plugin busy")
			},
			wantErr: "plugin busy",
		},
		{
			name: "nil release is replaced",
			build: func(_ context.Context, _ *solution.Solution, got *bundler.LockFile) (execute.ProviderLookup, func(), error) {
				if got != lock {
					return nil, nil, errors.New("builder did not receive the child lock")
				}
				return reg, nil, nil
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			run := &childRun{sol: &solution.Solution{}, scope: &Scope{Lock: lock, Build: tt.build}}
			got, release, err := buildChildRegistry(testContext(), run)
			require.NotNil(t, release)
			release()
			if tt.wantErr != "" {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tt.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Same(t, reg, got)
		})
	}
}

func TestChildContext_AttachesScopeAndSettings(t *testing.T) {
	t.Parallel()

	sol := &solution.Solution{Metadata: solution.Metadata{Name: "child"}}
	want := map[string]json.RawMessage{"echo": json.RawMessage(`{"k":"v"}`)}
	var settingsFor *solution.Solution
	scope := &Scope{Solution: sol, Settings: func(s *solution.Solution) map[string]json.RawMessage {
		settingsFor = s
		return want
	}}
	run := &childRun{sol: sol, dir: t.TempDir(), scope: scope}

	parent := provider.WithExecutionSettings(testContext(), map[string]json.RawMessage{"parent": json.RawMessage(`{}`)})
	ctx := childContext(WithScope(parent, &Scope{}), run, "child", nil)

	assert.Same(t, scope, ScopeFromContext(ctx), "the child runs inside its own scope")
	assert.Same(t, sol, settingsFor)
	got, ok := provider.ExecutionSettingsFromContext(ctx)
	require.True(t, ok)
	assert.Equal(t, want, got)

	t.Run("nil settings keeps the parent's", func(t *testing.T) {
		t.Parallel()
		run := &childRun{sol: sol, dir: t.TempDir(), scope: &Scope{Solution: sol}}
		got, ok := provider.ExecutionSettingsFromContext(childContext(parent, run, "child", nil))
		require.True(t, ok)
		assert.Contains(t, got, "parent")
	})
}

func TestExecute_ReleasesChildRegistry(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		input   map[string]any
		mode    provider.Capability
		wantErr bool
	}{
		{name: "successful child", input: map[string]any{"source": "child"}, mode: provider.CapabilityFrom},
		{name: "child that fails action filtering", input: map[string]any{"source": "child", "actions": []any{"missing"}}, mode: provider.CapabilityAction, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var builds, releases atomic.Int32
			b := newTestBundle(t, nil, "child")
			b.scope.Build = func(context.Context, *solution.Solution, *bundler.LockFile) (execute.ProviderLookup, func(), error) {
				builds.Add(1)
				return provider.NewRegistry(), func() { releases.Add(1) }, nil
			}
			ctx := provider.WithExecutionMode(b.ctx(testContext(), nil), tt.mode)

			out, err := New().Execute(ctx, tt.input)
			if tt.wantErr {
				failed := err != nil
				if !failed {
					data, ok := out.Data.(map[string]any)
					require.True(t, ok)
					failed = data["status"] == "failed"
				}
				assert.True(t, failed, "the child run fails")
			} else {
				require.NoError(t, err)
			}
			assert.Equal(t, int32(1), builds.Load())
			assert.Equal(t, int32(1), releases.Load(), "the child registry is released exactly once")
		})
	}
}

func BenchmarkLocateChild_Path(b *testing.B) {
	bundle := newTestBundle(b, nil, "child")
	ctx := bundle.ctx(testContext(), nil)
	p := New()
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		run, err := p.locateChild(ctx, "child")
		if err != nil {
			b.Fatal(err)
		}
		run.cleanup()
	}
}

func BenchmarkLocateChild_Vendored(b *testing.B) {
	parent := &solution.Solution{Metadata: solution.Metadata{Name: "parent"}}
	parent.Bundle.Solutions = []solution.SubSolution{{Name: "c", Version: "1.0.0"}}
	s := &Scope{Solution: parent, BundleRoot: b.TempDir()}
	e := lockedEntry()
	e.VendoredAt = ".scafctl/vendor/c@1.0.0"
	withLock(s, e)
	dir := filepath.Join(s.BundleRoot, ".scafctl", "vendor", "c@1.0.0")
	require.NoError(b, os.MkdirAll(dir, 0o750))
	require.NoError(b, os.WriteFile(filepath.Join(dir, bundler.VendoredSolutionFileName), childYAML("c"), 0o600))

	ctx := WithScope(testContext(), s)
	p := New()
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		run, err := p.locateChild(ctx, "c")
		if err != nil {
			b.Fatal(err)
		}
		run.cleanup()
	}
}

func TestVendoredDir(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	tests := []struct {
		name    string
		at      string
		want    string
		wantErr bool
	}{
		{name: "relative", at: ".scafctl/vendor/c@1.0.0", want: filepath.Join(root, ".scafctl", "vendor", "c@1.0.0")},
		{name: "parent escape", at: "../c", wantErr: true},
		{name: "absolute", at: filepath.ToSlash(filepath.Join(root, "c")), wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := vendoredDir(root, tt.at)
			if tt.wantErr {
				require.Error(t, err)
				assert.Contains(t, err.Error(), "escapes the bundle root")
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}
