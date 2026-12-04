// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package solutionprovider

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/solution/bundler"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// treeSolutionYAML is a solution named name declaring each child at 1.0.0.
func treeSolutionYAML(name string, children ...string) []byte {
	var b strings.Builder
	b.WriteString("apiVersion: scafctl.io/v1\nkind: Solution\nmetadata:\n  name: " + name + "\n  version: 1.0.0\n")
	if len(children) > 0 {
		b.WriteString("bundle:\n  solutions:\n")
		for _, c := range children {
			b.WriteString("    - name: " + c + "\n      version: 1.0.0\n")
		}
	}
	b.WriteString("spec: {}\n")
	return []byte(b.String())
}

// vendoredTree lays out vendored sub-solutions under a temp bundle root.
type vendoredTree struct {
	t    testing.TB
	root string
}

func newVendoredTree(t testing.TB) *vendoredTree {
	t.Helper()
	return &vendoredTree{t: t, root: t.TempDir()}
}

// vendor writes name, declaring children, as a vendored copy inside the
// bundle root dir (relative to the tree root; "" for the root bundle) and
// returns its lock entry, scoped to nested.
func (v *vendoredTree) vendor(dir, name string, nested map[string]bundler.LockSolution, children ...string) bundler.LockSolution {
	v.t.Helper()
	rel := "vendor/" + name
	abs := filepath.Join(v.root, filepath.FromSlash(dir), filepath.FromSlash(rel))
	require.NoError(v.t, os.MkdirAll(abs, 0o750))
	require.NoError(v.t, os.WriteFile(filepath.Join(abs, bundler.VendoredSolutionFileName), treeSolutionYAML(name, children...), 0o600))
	e := bundler.LockSolution{Name: name, Constraint: "1.0.0", Version: "1.0.0", Digest: "sha256:abc", VendoredAt: rel}
	if nested != nil {
		e.Lock = &bundler.DependencyLock{Solutions: nested}
	}
	return e
}

// scope returns the root scope declaring children, locked to entries.
func (v *vendoredTree) scope(entries map[string]bundler.LockSolution, children ...string) *Scope {
	root := &solution.Solution{Metadata: solution.Metadata{Name: "root"}}
	for _, c := range children {
		root.Bundle.Solutions = append(root.Bundle.Solutions, solution.SubSolution{Name: c, Version: "1.0.0"})
	}
	return &Scope{
		Solution:    root,
		Lock:        &bundler.LockFile{Version: bundler.LockFileVersion, Solutions: entries},
		BundleRoot:  v.root,
		RequireLock: true,
	}
}

// ensureRecorder is a ChildEnsurer recording the children it saw.
type ensureRecorder struct {
	mu    sync.Mutex
	names []string
	locks map[string]*bundler.LockFile
	fail  map[string]error
}

func (r *ensureRecorder) ensure(_ context.Context, child *solution.Solution, lock *bundler.LockFile) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.names = append(r.names, child.Metadata.Name)
	if r.locks == nil {
		r.locks = map[string]*bundler.LockFile{}
	}
	r.locks[child.Metadata.Name] = lock
	return r.fail[child.Metadata.Name]
}

func TestEnsureTree_NothingDeclared(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		scope *Scope
	}{
		{name: "nil scope"},
		{name: "nil solution", scope: &Scope{}},
		{name: "no sub-solutions", scope: &Scope{Solution: &solution.Solution{}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			rec := &ensureRecorder{}
			require.NoError(t, EnsureTree(testContext(), tt.scope, rec.ensure))
			assert.Empty(t, rec.names)
		})
	}
}

func TestEnsureTree_WalksTheWholeTree(t *testing.T) {
	t.Parallel()

	v := newVendoredTree(t)
	c := v.vendor("vendor/a/vendor/b", "c", nil)
	b := v.vendor("vendor/a", "b", map[string]bundler.LockSolution{"c": c}, "c")
	a := v.vendor("", "a", map[string]bundler.LockSolution{"b": b}, "b")
	rec := &ensureRecorder{}

	require.NoError(t, EnsureTree(testContext(), v.scope(map[string]bundler.LockSolution{"a": a}, "a"), rec.ensure))

	assert.Equal(t, []string{"a", "b", "c"}, rec.names, "every level is ensured, parents first")
	require.NotNil(t, rec.locks["a"])
	assert.Contains(t, rec.locks["a"].Solutions, "b", "each child is ensured against its own scoped lock")
	assert.Nil(t, rec.locks["c"], "a child with no scoped lock gets nil")
}

func TestEnsureTree_DefectThreeLevelsDown(t *testing.T) {
	t.Parallel()

	v := newVendoredTree(t)
	// b declares c but its scoped lock does not pin it.
	b := v.vendor("vendor/a", "b", map[string]bundler.LockSolution{}, "c")
	a := v.vendor("", "a", map[string]bundler.LockSolution{"b": b}, "b")

	tests := []struct {
		name   string
		ensure ChildEnsurer
	}{
		{name: "with ensurer", ensure: (&ensureRecorder{}).ensure},
		{name: "locate checks only", ensure: nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			err := EnsureTree(testContext(), v.scope(map[string]bundler.LockSolution{"a": a}, "a"), tt.ensure)
			require.Error(t, err)
			require.ErrorIs(t, err, ErrSubSolution)
			assert.True(t, strings.HasPrefix(err.Error(), "sub-solution a > b > c: "), err.Error())
			assert.Contains(t, err.Error(), `sub-solution "c" has no lock entry`)
		})
	}
}

func TestEnsureTree_EnsurerError(t *testing.T) {
	t.Parallel()

	v := newVendoredTree(t)
	b := v.vendor("vendor/a", "b", nil)
	a := v.vendor("", "a", map[string]bundler.LockSolution{"b": b}, "b")
	boom := errors.New("plugin busy")
	rec := &ensureRecorder{fail: map[string]error{"b": boom}}

	err := EnsureTree(testContext(), v.scope(map[string]bundler.LockSolution{"a": a}, "a"), rec.ensure)
	require.ErrorIs(t, err, boom)
	assert.NotErrorIs(t, err, ErrSubSolution, "ensurer errors keep their own classification")
	assert.Equal(t, "sub-solution a > b: plugin busy", err.Error(), "the error is wrapped once, at the failing child")
}

func TestEnsureTree_DiamondEnsuredOnce(t *testing.T) {
	t.Parallel()

	v := newVendoredTree(t)
	da := v.vendor("vendor/a", "d", nil)
	db := v.vendor("vendor/b", "d", nil)
	a := v.vendor("", "a", map[string]bundler.LockSolution{"d": da}, "d")
	b := v.vendor("", "b", map[string]bundler.LockSolution{"d": db}, "d")
	rec := &ensureRecorder{}

	require.NoError(t, EnsureTree(testContext(), v.scope(map[string]bundler.LockSolution{"a": a, "b": b}, "a", "b"), rec.ensure))
	assert.Equal(t, []string{"a", "d", "b"}, rec.names, "d@1.0.0 is ensured once")
}

func TestEnsureTree_Cycle(t *testing.T) {
	t.Parallel()

	v := newVendoredTree(t)
	// a -> b -> a, each vendored inside its parent.
	aAgain := v.vendor("vendor/a/vendor/b", "a", nil, "b")
	b := v.vendor("vendor/a", "b", map[string]bundler.LockSolution{"a": aAgain}, "a")
	a := v.vendor("", "a", map[string]bundler.LockSolution{"b": b}, "b")

	err := EnsureTree(testContext(), v.scope(map[string]bundler.LockSolution{"a": a}, "a"), nil)
	require.ErrorIs(t, err, ErrSubSolution)
	assert.Contains(t, err.Error(), "sub-solution a > b > a: ")
	assert.Contains(t, err.Error(), "circular reference detected: a@1.0.0 \u2192 b@1.0.0 \u2192 a@1.0.0")
}

// recordingLoader records the files it loads and loads them from disk.
type recordingLoader struct {
	mu    sync.Mutex
	files []string
}

func (l *recordingLoader) Get(ctx context.Context, path string) (*solution.Solution, error) {
	l.mu.Lock()
	l.files = append(l.files, path)
	l.mu.Unlock()
	return fileLoader{}.Get(ctx, path)
}

func TestEnsureTree_CleansUpFetchedChildren(t *testing.T) {
	t.Parallel()

	r := &fakeSolutionResolver{parts: fetchedParts(t, childYAML("c"), nil), remoteOK: true}
	s := catalogScope(t)
	s.Catalog = func(context.Context) (bundler.SolutionResolver, error) { return r, nil }
	loader := &recordingLoader{}
	rec := &ensureRecorder{}

	require.NoError(t, EnsureTree(WithLoaderCtx(testContext(), loader), s, rec.ensure))

	assert.Equal(t, []string{"c"}, rec.names)
	require.Len(t, loader.files, 1, "the configured loader loads the child")
	assert.NoDirExists(t, filepath.Dir(loader.files[0]), "the materialized copy is removed after the walk")
}

func BenchmarkEnsureTree(b *testing.B) {
	v := newVendoredTree(b)
	c := v.vendor("vendor/a/vendor/b", "c", nil)
	bb := v.vendor("vendor/a", "b", map[string]bundler.LockSolution{"c": c}, "c")
	a := v.vendor("", "a", map[string]bundler.LockSolution{"b": bb}, "b")
	scope := v.scope(map[string]bundler.LockSolution{"a": a}, "a")
	ctx := testContext()
	ensure := func(context.Context, *solution.Solution, *bundler.LockFile) error { return nil }

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if err := EnsureTree(ctx, scope, ensure); err != nil {
			b.Fatal(err)
		}
	}
}
