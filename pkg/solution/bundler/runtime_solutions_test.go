// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package bundler

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/catalog"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestLookupSubSolution(t *testing.T) {
	sol := &solution.Solution{}
	sol.Bundle.Solutions = []solution.SubSolution{{Name: "child", Version: "^1.0.0"}}

	tests := []struct {
		name    string
		sol     *solution.Solution
		source  string
		want    string
		wantErr []string
		kind    error
	}{
		{name: "declared alias", sol: sol, source: "child", want: "child"},
		{name: "undeclared alias suggests", sol: sol, source: "chlid", wantErr: []string{`source "chlid" is not declared`, `Did you mean "child"?`}, kind: ErrUndeclaredSolution},
		{name: "nil solution", source: "child", wantErr: []string{`source "child" is not declared`}, kind: ErrUndeclaredSolution},
		{name: "path", sol: sol, source: "./children/helper.yaml", wantErr: []string{"is a path, not an alias", "path: \"./children/helper.yaml\""}, kind: ErrInvalidSolutionSourceRef},
		{name: "versioned name", sol: sol, source: "child@1.2.0", wantErr: []string{"is a versioned name", `version: "1.2.0"`}, kind: ErrInvalidSolutionSourceRef},
		{name: "url", sol: sol, source: "https://example.com/child.yaml", wantErr: []string{"is a URL", "source.registry"}, kind: ErrInvalidSolutionSourceRef},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dep, err := LookupSubSolution(tt.sol, "", tt.source, "")
			if len(tt.wantErr) > 0 {
				require.Error(t, err)
				for _, want := range tt.wantErr {
					assert.Contains(t, err.Error(), want)
				}
				assert.ErrorIs(t, err, tt.kind)
				assert.False(t, strings.HasPrefix(err.Error(), ": "), "no empty path prefix")
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want, dep.Name)
		})
	}
}

func TestLockEntryMatches(t *testing.T) {
	path := solution.SubSolution{Name: "helper", Source: &solution.DependencySource{Path: "./helper.yaml"}}
	short := solution.SubSolution{Name: "child", Version: "^1.0.0"}
	locked := LockSolution{Name: "child", Constraint: "^1.0.0", Version: "1.2.0"}

	tests := []struct {
		name  string
		dep   solution.SubSolution
		entry LockSolution
		want  bool
	}{
		{name: "catalog match", dep: short, entry: locked, want: true},
		{name: "constraint changed", dep: solution.SubSolution{Name: "child", Version: "^2.0.0"}, entry: locked},
		{name: "artifact changed", dep: solution.SubSolution{Name: "child", Version: "^1.0.0", Source: &solution.DependencySource{Built: true, Artifact: "other"}}, entry: locked},
		{name: "no resolved version", dep: short, entry: LockSolution{Name: "child", Constraint: "^1.0.0"}},
		{name: "path match", dep: path, entry: LockSolution{Source: &solution.DependencySource{Path: "./helper.yaml"}}, want: true},
		{name: "path moved", dep: path, entry: LockSolution{Source: &solution.DependencySource{Path: "./other.yaml"}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, LockEntryMatches(tt.dep, tt.entry))
		})
	}
}

func TestFetchLockedSolution(t *testing.T) {
	entry := LockSolution{Name: "child", Version: "1.0.0", Digest: "sha256:a10", ResolvedCanonical: "reg.a/org"}

	tests := []struct {
		name    string
		entry   LockSolution
		noRes   bool
		remotes map[string]MockRemote
		wantErr string
	}{
		{name: "fetches the pinned artifact", entry: entry, remotes: testRemotes},
		{name: "no resolver", entry: entry, noRes: true, wantErr: "no catalog resolver configured"},
		{name: "local build", entry: LockSolution{Name: "child", Version: "1.0.0"}, remotes: testRemotes, wantErr: "has no registry to fetch it from"},
		{name: "catalog not configured", entry: entry, wantErr: "reg.a/org, which is not a configured catalog"},
		{name: "digest mismatch", entry: LockSolution{Name: "child", Version: "1.0.0", Digest: "sha256:zzz", ResolvedCanonical: "reg.a/org"}, remotes: testRemotes, wantErr: "fetching locked child@1.0.0"},
		{name: "bad version", entry: LockSolution{Name: "child", Version: "x", Digest: "sha256:a10", ResolvedCanonical: "reg.a/org"}, remotes: testRemotes, wantErr: `locked version "x"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var r SolutionResolver = &MockSolutionResolver{Artifacts: []MockSolution{artA10, artB10}, Remotes: tt.remotes}
			if tt.noRes {
				r = nil
			}
			parts, err := FetchLockedSolution(t.Context(), r, tt.entry)
			if tt.wantErr != "" {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tt.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, "sha256:a10", parts.Ref.Digest)
		})
	}
}

func TestResolveSubSolution(t *testing.T) {
	withPlugins := strings.Replace(childDoc, "spec: {}\n", "bundle:\n  plugins:\n    - name: exec\n      kind: provider\n      version: ^1.0.0\nspec: {}\n", 1)

	tests := []struct {
		name      string
		dep       solution.SubSolution
		artifacts []MockSolution
		noRes     bool
		wantErr   string
		want      string
	}{
		{name: "short name takes the highest version", dep: solution.SubSolution{Name: "child", Version: "^1.0.0"}, artifacts: []MockSolution{artA10, artB12}, want: "sha256:b12"},
		{name: "registry origin", dep: registryDep("child", "1.0.0", "reg.b/org").Dep, artifacts: []MockSolution{artB10}, want: "sha256:b10"},
		{name: "path is rejected", dep: solution.SubSolution{Name: "helper", Source: &solution.DependencySource{Path: "./h.yaml"}}, wantErr: "source.path dependencies are not resolved"},
		{name: "no resolver", dep: solution.SubSolution{Name: "child"}, noRes: true, wantErr: "no catalog resolver configured"},
		{name: "no match", dep: solution.SubSolution{Name: "child", Version: "^9.0.0"}, artifacts: []MockSolution{artA10}, wantErr: "no version of child"},
		{
			name:      "dependencies without a lock",
			dep:       solution.SubSolution{Name: "child", Version: "1.0.0"},
			artifacts: []MockSolution{{Name: "child", Version: "1.0.0", Digest: "sha256:p", Catalog: "cat-a", Canonical: "reg.a/org", Content: []byte(withPlugins)}},
			wantErr:   "published without a lock",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var r SolutionResolver = &MockSolutionResolver{Artifacts: tt.artifacts, Remotes: testRemotes}
			if tt.noRes {
				r = nil
			}
			parts, err := ResolveSubSolution(t.Context(), r, tt.dep)
			if tt.wantErr != "" {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tt.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want, parts.Ref.Digest)
		})
	}
}

func TestResolveSubSolution_NoVersion(t *testing.T) {
	m := &MockSolutionResolver{
		Artifacts: []MockSolution{artA10},
		FetchFunc: func(_ context.Context, _ catalog.Reference, _ ...catalog.FetchOption) (*FetchedParts, error) {
			return &FetchedParts{SolutionParts: &catalog.SolutionParts{Ref: catalog.Reference{Name: "child"}}}, nil
		},
	}
	_, err := ResolveSubSolution(t.Context(), m, solution.SubSolution{Name: "child", Version: "1.0.0"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "served no version")
}

func TestFetchedLock(t *testing.T) {
	raw, err := MarshalLockJSON(&LockFile{Version: LockFileVersion, Plugins: []LockPlugin{lockedExec("1.2.3", nil)}})
	require.NoError(t, err)

	tests := []struct {
		name    string
		parts   *FetchedParts
		wantNil bool
		wantErr string
	}{
		{name: "nil parts", wantNil: true},
		{name: "no lock", parts: &FetchedParts{SolutionParts: &catalog.SolutionParts{}}, wantNil: true},
		{name: "published lock", parts: &FetchedParts{SolutionParts: &catalog.SolutionParts{Lock: raw}}},
		{name: "bad lock", parts: &FetchedParts{SolutionParts: &catalog.SolutionParts{Lock: []byte("{"), Ref: catalog.Reference{Name: "child"}}}, wantErr: "reading lock of child"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			lf, err := FetchedLock(tt.parts)
			if tt.wantErr != "" {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tt.wantErr)
				return
			}
			require.NoError(t, err)
			if tt.wantNil {
				assert.Nil(t, lf)
				return
			}
			require.NotNil(t, lf)
			assert.Len(t, lf.Plugins, 1)
		})
	}
}

func TestResolvePathChild(t *testing.T) {
	root := t.TempDir()
	writeFile(t, root, "children/helper.yaml", childDoc)
	writeFile(t, root, "children/dir/solution.yaml", childDoc)
	writeFile(t, root, "children/nested.yaml", strings.Replace(childDoc, "spec: {}\n", "bundle:\n  solutions:\n    - name: leaf\nspec: {}\n", 1))

	tests := []struct {
		name    string
		rel     string
		want    string
		wantErr string
	}{
		{name: "file", rel: "./children/helper.yaml", want: "children/helper.yaml"},
		{name: "directory", rel: "children/dir", want: "children/dir/solution.yaml"},
		{name: "escape", rel: "../outside.yaml", wantErr: "escapes the bundle root"},
		{name: "missing", rel: "children/none.yaml", wantErr: "does not exist"},
		{name: "has sub-solutions", rel: "children/nested.yaml", wantErr: "declares bundle.solutions"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ResolvePathChild(root, root, tt.rel)
			if tt.wantErr != "" {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tt.wantErr)
				assert.True(t, errors.Is(err, ErrInvalidSolutionDependency))
				return
			}
			require.NoError(t, err)
			assert.Equal(t, filepath.Join(root, filepath.FromSlash(tt.want)), got)
			_, statErr := os.Stat(got)
			assert.NoError(t, statErr)
		})
	}
}
