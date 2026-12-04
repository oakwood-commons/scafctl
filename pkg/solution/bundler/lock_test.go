// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package bundler

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/catalog"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func sourced_plugin(name, kind, registry string) solution.PluginDependency {
	return solution.PluginDependency{
		Name: name,
		Kind: solution.PluginKind(kind),
		Source: &solution.DependencySource{
			Registry: registry,
		},
	}
}

func built_plugin(name string) solution.PluginDependency {
	return solution.PluginDependency{
		Name:   name,
		Kind:   solution.PluginKindProvider,
		Source: &solution.DependencySource{Built: true},
	}
}

func TestLockPlugin_IsBuilt(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		lp   *LockPlugin
		want bool
	}{
		{
			name: "source.built entry",
			lp:   &LockPlugin{Source: &LockPluginSource{Built: true}, ResolvedFrom: catalog.LocalCatalogName},
			want: true,
		},
		{
			name: "source.built entry is built regardless of the stored alias",
			lp:   &LockPlugin{Source: &LockPluginSource{Built: true}},
			want: true,
		},
		{
			name: "short name locked from a built-only local copy",
			lp:   &LockPlugin{ResolvedFrom: catalog.LocalCatalogName},
			want: true,
		},
		{
			name: "local alias is matched case-insensitively",
			lp:   &LockPlugin{ResolvedFrom: "LOCAL"},
			want: true,
		},
		{
			name: "short name locked from a pulled copy keeps its remote origin",
			lp:   &LockPlugin{ResolvedFrom: catalog.LocalCatalogName, ResolvedCanonical: "ghcr.io/echo"},
			want: false,
		},
		{
			name: "registry entry",
			lp:   &LockPlugin{Source: &LockPluginSource{Registry: "ghcr.io/echo"}, ResolvedCanonical: "ghcr.io/echo"},
			want: false,
		},
		{
			name: "legacy entry without a canonical from another catalog",
			lp:   &LockPlugin{ResolvedFrom: "official"},
			want: false,
		},
		{
			name: "nil entry",
			lp:   nil,
			want: false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.want, tt.lp.IsBuilt())
		})
	}
}

func TestLockFile_FindSolution(t *testing.T) {
	lf := &LockFile{
		Version: 1,
		Solutions: map[string]LockSolution{
			"deploy-to-k8s": {Name: "deploy-to-k8s", Version: "2.0.0", Digest: "sha256:abc123", ResolvedFrom: "default", VendoredAt: ".scafctl/vendor/deploy-to-k8s@2.0.0.yaml"},
			"setup-env":     {Name: "setup-env", Version: "1.0.0", Digest: "sha256:def456", ResolvedFrom: "default", VendoredAt: ".scafctl/vendor/setup-env@1.0.0.yaml"},
		},
	}

	t.Run("found", func(t *testing.T) {
		dep, ok := lf.FindSolution("deploy-to-k8s")
		require.True(t, ok)
		assert.Equal(t, "sha256:abc123", dep.Digest)
		assert.Equal(t, "default", dep.ResolvedFrom)
	})

	t.Run("lookup is by alias, not ref", func(t *testing.T) {
		_, ok := lf.FindSolution("deploy-to-k8s@2.0.0")
		assert.False(t, ok)
	})

	t.Run("not found", func(t *testing.T) {
		_, ok := lf.FindSolution("nonexistent")
		assert.False(t, ok)
	})

	t.Run("nil lock file", func(t *testing.T) {
		var nilLf *LockFile
		_, ok := nilLf.FindSolution("anything")
		assert.False(t, ok)
	})
}

func TestLockFile_FindPlugin(t *testing.T) {
	lf := &LockFile{
		Version: 1,
		Plugins: []LockPlugin{
			{Name: "azure-provider", Kind: "provider", Version: "1.0.0", Digest: "sha256:aaa"},
			{Name: "entra-auth", Kind: "auth-handler", Version: "2.0.0", Digest: "sha256:bbb"},
		},
	}

	t.Run("found by name and kind", func(t *testing.T) {
		p := lf.FindPlugin("azure-provider", "provider")
		require.NotNil(t, p)
		assert.Equal(t, "1.0.0", p.Version)
	})

	t.Run("wrong kind", func(t *testing.T) {
		p := lf.FindPlugin("azure-provider", "auth-handler")
		assert.Nil(t, p)
	})

	t.Run("not found", func(t *testing.T) {
		p := lf.FindPlugin("nonexistent", "provider")
		assert.Nil(t, p)
	})

	t.Run("nil lock file", func(t *testing.T) {
		var nilLf *LockFile
		p := nilLf.FindPlugin("anything", "provider")
		assert.Nil(t, p)
	})
}

func TestLockFile_FindPluginByIdentity(t *testing.T) {
	lf := &LockFile{
		Version: 1,
		Plugins: []LockPlugin{
			// Same name/kind, two distinct canonical origins -- must NOT collapse.
			{Name: "github", Kind: "provider", Version: "1.5.0", ResolvedCanonical: "ghcr.io/orgA"},
			{Name: "github", Kind: "provider", Version: "2.3.0", ResolvedCanonical: "ghcr.io/orgB"},
			// Short-name/local plugin with no portable origin.
			{Name: "echo", Kind: "provider", Version: "1.0.0"},
		},
	}

	t.Run("scopes match to a single canonical origin", func(t *testing.T) {
		got := lf.FindPluginByIdentity("ghcr.io/orgB", "github", "provider")
		require.NotNil(t, got)
		assert.Equal(t, "2.3.0", got.Version)
	})

	t.Run("distinct origin resolves to its own entry", func(t *testing.T) {
		got := lf.FindPluginByIdentity("ghcr.io/orgA", "github", "provider")
		require.NotNil(t, got)
		assert.Equal(t, "1.5.0", got.Version)
	})

	t.Run("empty canonical matches only entries with no origin", func(t *testing.T) {
		got := lf.FindPluginByIdentity("", "echo", "provider")
		require.NotNil(t, got)
		assert.Equal(t, "1.0.0", got.Version)
	})

	t.Run("empty canonical does not match origin-bearing entries", func(t *testing.T) {
		assert.Nil(t, lf.FindPluginByIdentity("", "github", "provider"))
	})

	t.Run("kind mismatch does not match", func(t *testing.T) {
		assert.Nil(t, lf.FindPluginByIdentity("ghcr.io/orgA", "github", "auth-handler"))
	})

	t.Run("unknown canonical returns no match", func(t *testing.T) {
		assert.Nil(t, lf.FindPluginByIdentity("ghcr.io/orgC", "github", "provider"))
	})

	t.Run("nil lock file", func(t *testing.T) {
		var nilLf *LockFile
		assert.Nil(t, nilLf.FindPluginByIdentity("ghcr.io/orgA", "github", "provider"))
	})
}

func TestLockFile_FindPluginByDep(t *testing.T) {
	lf := &LockFile{
		Version: 1,
		Plugins: []LockPlugin{
			// Built entry listed first, sharing name+kind with the unsourced
			// entry below -- neither lookup may return the other.
			{Name: "echo", Kind: "provider", Version: "9.0.0", Source: &LockPluginSource{Built: true}},
			// Unsourced (local-catalog) entry: Source is nil.
			{Name: "echo", Kind: "provider", Version: "1.0.0"},
			// Unsourced entry with no built counterpart.
			{Name: "short-only", Kind: "provider", Version: "1.1.0"},
			// Sourced entries sharing a leaf name across distinct registries --
			// must be disambiguated by Source.Registry, not collapsed.
			{Name: "github", Kind: "provider", Version: "1.5.0", Source: &LockPluginSource{Registry: "ghcr.io/orgA"}},
			{Name: "github", Kind: "provider", Version: "2.3.0", Source: &LockPluginSource{Registry: "ghcr.io/orgB"}},
			// Sourced entry recorded under its RESOLVED remote leaf name.
			{Name: "scafctl-exec-provider", Kind: "provider", Version: "3.0.0", Source: &LockPluginSource{Registry: "ghcr.io/orgA"}},
		},
	}

	tests := []struct {
		name        string
		lf          *LockFile
		dep         solution.PluginDependency
		wantVersion string // empty means no match is expected
	}{
		{
			name:        "unsourced dep matches the unsourced entry",
			lf:          lf,
			dep:         solution.PluginDependency{Name: "echo", Kind: solution.PluginKindProvider},
			wantVersion: "1.0.0",
		},
		{
			name: "unsourced dep does not match a sourced entry of the same name",
			lf:   lf,
			dep:  solution.PluginDependency{Name: "github", Kind: solution.PluginKindProvider},
		},
		{
			name:        "sourced dep matches on registry, leaf, and kind",
			lf:          lf,
			dep:         sourced_plugin("github", "provider", "ghcr.io/orgB"),
			wantVersion: "2.3.0",
		},
		{
			name:        "sourced dep disambiguates a shared leaf by registry",
			lf:          lf,
			dep:         sourced_plugin("github", "provider", "ghcr.io/orgA"),
			wantVersion: "1.5.0",
		},
		{
			// Local handle "exec" aliases the remote artifact
			// "scafctl-exec-provider"; the lock is keyed by the resolved leaf, so
			// the registry travels in Source, not embedded in the Name.
			name:        "sourced dep matches on aliased remote leaf name",
			lf:          lf,
			dep:         sourced_plugin("scafctl-exec-provider", "provider", "ghcr.io/orgA"),
			wantVersion: "3.0.0",
		},
		{
			name: "sourced dep does not match an unsourced entry",
			lf:   lf,
			dep:  sourced_plugin("echo", "provider", "ghcr.io/orgA"),
		},
		{
			name: "registry mismatch returns no match",
			lf:   lf,
			dep:  sourced_plugin("github", "provider", "ghcr.io/orgC"),
		},
		{
			name: "kind mismatch returns no match",
			lf:   lf,
			dep:  sourced_plugin("github", "auth-handler", "ghcr.io/orgA"),
		},
		{
			name:        "built dep matches the built entry, not the unsourced one",
			lf:          lf,
			dep:         built_plugin("echo"),
			wantVersion: "9.0.0",
		},
		{
			name: "built dep does not match an unsourced entry",
			lf:   lf,
			dep:  built_plugin("short-only"),
		},
		{
			name: "built dep does not match a registry entry",
			lf:   lf,
			dep:  built_plugin("github"),
		},
		{
			name: "nil lock file",
			lf:   nil,
			dep:  solution.PluginDependency{Name: "echo", Kind: solution.PluginKindProvider},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := tt.lf.FindPluginByDep(tt.dep)
			if tt.wantVersion == "" {
				assert.Nil(t, got)
				return
			}
			require.NotNil(t, got)
			assert.Equal(t, tt.wantVersion, got.Version)
		})
	}
}

func TestLockFile_FindPluginByVersionConstraint(t *testing.T) {
	lf := &LockFile{
		Version: 1,
		Plugins: []LockPlugin{
			// Built entry listed first with the same name, kind, and constraint
			// as the unsourced entry below -- neither lookup may return the other.
			{Name: "echo", Kind: "provider", Version: "9.0.0", Constraint: "^1.0.0", Source: &LockPluginSource{Built: true}},
			// Unsourced entry with explicit constraint.
			{Name: "echo", Kind: "provider", Version: "1.0.0", Constraint: "^1.0.0"},
			// Unsourced entry with empty constraint.
			{Name: "local-auth", Kind: "auth-handler", Version: "0.9.0"},
			// Sourced entries sharing leaf+kind but differing by registry.
			{Name: "github", Kind: "provider", Version: "1.5.0", Constraint: "^1.5.0", Source: &LockPluginSource{Registry: "ghcr.io/orgA"}},
			{Name: "github", Kind: "provider", Version: "2.3.0", Constraint: "^2.0.0", Source: &LockPluginSource{Registry: "ghcr.io/orgB"}},
		},
	}

	tests := []struct {
		name        string
		lf          *LockFile
		dep         pluginDepWithConstraint
		wantVersion string // empty means no match is expected
	}{
		{
			name:        "unsourced dep matches by leaf kind and exact constraint",
			lf:          lf,
			dep:         pluginDepWithConstraint{dep: solution.PluginDependency{Name: "echo", Kind: solution.PluginKindProvider}, constraint: "^1.0.0"},
			wantVersion: "1.0.0",
		},
		{
			name: "unsourced dep does not match when constraint differs",
			lf:   lf,
			dep:  pluginDepWithConstraint{dep: solution.PluginDependency{Name: "echo", Kind: solution.PluginKindProvider}, constraint: "^2.0.0"},
		},
		{
			name:        "unsourced dep with empty constraint matches empty lock constraint",
			lf:          lf,
			dep:         pluginDepWithConstraint{dep: solution.PluginDependency{Name: "local-auth", Kind: solution.PluginKindAuthHandler}, constraint: ""},
			wantVersion: "0.9.0",
		},
		{
			// The registry travels in Source, not embedded in the Name.
			name:        "sourced dep matches by registry leaf kind and exact constraint",
			lf:          lf,
			dep:         pluginDepWithConstraint{dep: sourced_plugin("github", "provider", "ghcr.io/orgB"), constraint: "^2.0.0"},
			wantVersion: "2.3.0",
		},
		{
			name: "sourced dep does not match same leaf from another registry",
			lf:   lf,
			dep:  pluginDepWithConstraint{dep: sourced_plugin("github", "provider", "ghcr.io/orgA"), constraint: "^2.0.0"},
		},
		{
			name:        "built dep matches the built entry by leaf kind and exact constraint",
			lf:          lf,
			dep:         pluginDepWithConstraint{dep: built_plugin("echo"), constraint: "^1.0.0"},
			wantVersion: "9.0.0",
		},
		{
			name: "built dep does not match when constraint differs",
			lf:   lf,
			dep:  pluginDepWithConstraint{dep: built_plugin("echo"), constraint: "^2.0.0"},
		},
		{
			name: "built dep does not match a registry entry",
			lf:   lf,
			dep:  pluginDepWithConstraint{dep: built_plugin("github"), constraint: "^2.0.0"},
		},
		{
			name: "nil lock file",
			lf:   nil,
			dep:  pluginDepWithConstraint{dep: solution.PluginDependency{Name: "echo", Kind: solution.PluginKindProvider}, constraint: "^1.0.0"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := findPluginByVersionConstraint(tt.lf, tt.dep)
			if tt.wantVersion == "" {
				assert.Nil(t, got)
				return
			}
			require.NotNil(t, got)
			assert.Equal(t, tt.wantVersion, got.Version)
		})
	}
}

type pluginDepWithConstraint struct {
	dep        solution.PluginDependency
	constraint string
}

func (d pluginDepWithConstraint) HasRegistry() bool {
	return d.dep.HasRegistry()
}

func (d pluginDepWithConstraint) HasBuilt() bool {
	return d.dep.HasBuilt()
}

func (d pluginDepWithConstraint) Registry() string {
	return d.dep.Registry()
}

func (d pluginDepWithConstraint) ArtifactName() string {
	return d.dep.ArtifactName()
}

func (d pluginDepWithConstraint) PluginKind() solution.PluginKind {
	return d.dep.PluginKind()
}

func (d pluginDepWithConstraint) VersionConstraint() string {
	return d.constraint
}

func TestLoadLockFile_NonExistent(t *testing.T) {
	lf, err := LoadLockFile(filepath.Join(t.TempDir(), "nonexistent.lock"))
	assert.NoError(t, err)
	assert.Nil(t, lf)
}

func TestWriteAndLoadLockFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "solution.lock")

	original := &LockFile{
		Version: 1,
		Solutions: map[string]LockSolution{
			"deploy-to-k8s": {
				Name:         "deploy-to-k8s",
				Constraint:   "2.0.0",
				Version:      "2.0.0",
				Digest:       "sha256:e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855",
				ResolvedFrom: "company-catalog",
				VendoredAt:   ".scafctl/vendor/deploy-to-k8s@2.0.0.yaml",
			},
		},
		Plugins: []LockPlugin{
			{
				Name:              "azure-provider",
				Kind:              "provider",
				Version:           "1.2.3",
				Constraint:        "^1.0.0",
				Digest:            "sha256:abc",
				ResolvedFrom:      "plugins.example.com",
				ResolvedCanonical: "ghcr.io/org/plugins",
			},
		},
	}

	// Write
	err := WriteLockFile(path, original)
	require.NoError(t, err)

	// Verify the file has the canonical package header comment
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Contains(t, string(data), "# This file is auto-generated by scafctl package. Do not edit.")

	// Load back
	loaded, err := LoadLockFile(path)
	require.NoError(t, err)
	require.NotNil(t, loaded)

	assert.Equal(t, 1, loaded.Version)
	require.Len(t, loaded.Solutions, 1)
	assert.Equal(t, original.Solutions["deploy-to-k8s"], loaded.Solutions["deploy-to-k8s"])
	assert.Contains(t, string(data), "solutions:\n    deploy-to-k8s:\n")

	require.Len(t, loaded.Plugins, 1)
	assert.Equal(t, "azure-provider", loaded.Plugins[0].Name)
	assert.Equal(t, "provider", loaded.Plugins[0].Kind)
	assert.Equal(t, "1.2.3", loaded.Plugins[0].Version)
	assert.Equal(t, "^1.0.0", loaded.Plugins[0].Constraint)
	assert.Equal(t, "ghcr.io/org/plugins", loaded.Plugins[0].ResolvedCanonical)
}

func TestLoadLockFile_InvalidVersion(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "solution.lock")

	err := os.WriteFile(path, []byte("version: 99\n"), 0o600)
	require.NoError(t, err)

	lf, err := LoadLockFile(path)
	assert.Error(t, err)
	assert.ErrorIs(t, err, ErrInvalidLockFile)
	assert.Nil(t, lf)
	assert.Contains(t, err.Error(), "unsupported lock file version")
}

func TestLoadLockFile_InvalidYAML(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "solution.lock")

	err := os.WriteFile(path, []byte("{{invalid yaml"), 0o600)
	require.NoError(t, err)

	lf, err := LoadLockFile(path)
	assert.Error(t, err)
	assert.ErrorIs(t, err, ErrInvalidLockFile)
	assert.Nil(t, lf)
}

func TestWriteLockFile_NilLockFile(t *testing.T) {
	err := WriteLockFile(filepath.Join(t.TempDir(), "solution.lock"), nil)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "lock file is nil")
}

func TestWriteLockFile_SetsVersion(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "solution.lock")

	lf := &LockFile{
		Version:   0, // not set
		Solutions: map[string]LockSolution{"test": {Name: "test", Version: "1.0.0", Digest: "sha256:test"}},
	}

	err := WriteLockFile(path, lf)
	require.NoError(t, err)

	loaded, err := LoadLockFile(path)
	require.NoError(t, err)
	assert.Equal(t, LockFileVersion, loaded.Version)
}

func TestRefName(t *testing.T) {
	tests := []struct {
		ref, expected string
	}{
		{"deploy-to-k8s@2.0.0", "deploy-to-k8s"},
		{"deploy-to-k8s@^1.5.0", "deploy-to-k8s"},
		{"deploy-to-k8s", "deploy-to-k8s"},
		{"a@@2.0.0", "a@"},
	}
	for _, tt := range tests {
		t.Run(tt.ref, func(t *testing.T) {
			assert.Equal(t, tt.expected, refName(tt.ref))
		})
	}
}

func TestWriteAndLoadLockFile_WithConstraintFields(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "solution.lock")

	original := &LockFile{
		Version: 1,
		Solutions: map[string]LockSolution{
			"deploy-to-k8s": {
				Name:         "deploy-to-k8s",
				Version:      "1.5.2",
				Constraint:   "^1.5.0",
				Digest:       "sha256:e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855",
				ResolvedFrom: "company-catalog",
				VendoredAt:   ".scafctl/vendor/deploy-to-k8s@1.5.2.yaml",
			},
		},
	}

	err := WriteLockFile(path, original)
	require.NoError(t, err)

	loaded, err := LoadLockFile(path)
	require.NoError(t, err)
	require.Len(t, loaded.Solutions, 1)
	assert.Equal(t, "1.5.2", loaded.Solutions["deploy-to-k8s"].Version)
	assert.Equal(t, "^1.5.0", loaded.Solutions["deploy-to-k8s"].Constraint)
}

func TestMarshalAndParseLockJSON_RoundTrip(t *testing.T) {
	original := &LockFile{
		Version: 1,
		Solutions: map[string]LockSolution{
			"deploy-to-k8s": {
				Name:         "deploy-to-k8s",
				Version:      "2.0.0",
				Digest:       "sha256:abc",
				ResolvedFrom: "company-catalog",
				VendoredAt:   ".scafctl/vendor/deploy-to-k8s@2.0.0.yaml",
			},
		},
		Plugins: []LockPlugin{
			{
				Name:         "azure-provider",
				Kind:         "provider",
				Version:      "1.2.3",
				Digest:       "sha256:def",
				ResolvedFrom: "plugins.example.com",
				Signature: &LockPluginSignature{
					Issuer:   "https://token.actions.githubusercontent.com",
					Identity: "https://github.com/org/repo/.github/workflows/release.yaml@refs/tags/v1.0.0",
					SignedAt: "2026-01-15T10:30:00Z",
				},
			},
		},
	}

	data, err := MarshalLockJSON(original)
	require.NoError(t, err)
	assert.Contains(t, string(data), `"version":1`)

	loaded, err := ParseLockJSON(data)
	require.NoError(t, err)
	require.NotNil(t, loaded)

	assert.Equal(t, LockFileVersion, loaded.Version)
	require.Len(t, loaded.Solutions, 1)
	assert.Equal(t, "2.0.0", loaded.Solutions["deploy-to-k8s"].Version)
	assert.Contains(t, string(data), `"solutions":{"deploy-to-k8s":`)
	require.Len(t, loaded.Plugins, 1)
	assert.Equal(t, "azure-provider", loaded.Plugins[0].Name)
	require.NotNil(t, loaded.Plugins[0].Signature)
	assert.Equal(t, "2026-01-15T10:30:00Z", loaded.Plugins[0].Signature.SignedAt)
}

func TestMarshalLockJSON_ResolvedCanonical(t *testing.T) {
	withCanonical := &LockFile{
		Version: 1,
		Plugins: []LockPlugin{
			{
				Name:              "azure-provider",
				Kind:              "provider",
				Version:           "1.2.3",
				Constraint:        "^1.0.0",
				Digest:            "sha256:def",
				ResolvedFrom:      "prod-alias",
				ResolvedCanonical: "ghcr.io/org/plugins",
			},
		},
	}

	data, err := MarshalLockJSON(withCanonical)
	require.NoError(t, err)
	assert.Contains(t, string(data), `"resolvedCanonical":"ghcr.io/org/plugins"`)

	loaded, err := ParseLockJSON(data)
	require.NoError(t, err)
	require.Len(t, loaded.Plugins, 1)
	assert.Equal(t, "prod-alias", loaded.Plugins[0].ResolvedFrom)
	assert.Equal(t, "ghcr.io/org/plugins", loaded.Plugins[0].ResolvedCanonical)
	assert.Equal(t, "^1.0.0", loaded.Plugins[0].Constraint)

	// omitempty: an empty canonical must not appear in the serialized output.
	withoutCanonical := &LockFile{
		Version: 1,
		Plugins: []LockPlugin{
			{
				Name:         "local-provider",
				Kind:         "provider",
				Version:      "1.0.0",
				Digest:       "sha256:abc",
				ResolvedFrom: "local",
			},
		},
	}
	bareData, err := MarshalLockJSON(withoutCanonical)
	require.NoError(t, err)
	assert.NotContains(t, string(bareData), "resolvedCanonical")
}

func TestMarshalLockJSON_StampsVersion(t *testing.T) {
	lf := &LockFile{
		Version:   0, // not set
		Solutions: map[string]LockSolution{"test": {Name: "test", Version: "1.0.0", Digest: "sha256:test"}},
	}

	data, err := MarshalLockJSON(lf)
	require.NoError(t, err)
	assert.Equal(t, LockFileVersion, lf.Version)

	loaded, err := ParseLockJSON(data)
	require.NoError(t, err)
	assert.Equal(t, LockFileVersion, loaded.Version)
}

func TestMarshalLockJSON_NilLockFile(t *testing.T) {
	data, err := MarshalLockJSON(nil)
	assert.Error(t, err)
	assert.Nil(t, data)
	assert.Contains(t, err.Error(), "lock file is nil")
}

func TestParseLockJSON_InvalidVersion(t *testing.T) {
	lf, err := ParseLockJSON([]byte(`{"version":99}`))
	assert.Error(t, err)
	assert.Nil(t, lf)
	assert.Contains(t, err.Error(), "unsupported lock file version")
}

func TestParseLockJSON_InvalidJSON(t *testing.T) {
	lf, err := ParseLockJSON([]byte("{{not json"))
	assert.Error(t, err)
	assert.Nil(t, lf)
	assert.Contains(t, err.Error(), "parsing lock file")
}

func TestParseLockJSON_RejectsPreSolutionsLock(t *testing.T) {
	lf, err := ParseLockJSON([]byte(`{"version":1,"dependencies":[{"ref":"child@1.0.0"}]}`))
	require.ErrorIs(t, err, ErrInvalidLockFile)
	assert.Nil(t, lf)
	assert.Contains(t, err.Error(), "lock predates bundle.solutions")

	lf, err = ParseLockJSON([]byte(`{"version":1,"dependencies":null}`))
	require.NoError(t, err, "an explicit null carries no entries")
	assert.Empty(t, lf.Solutions)
}

// lockSolutionsYAML renders n minimal solutions-map entries at indent.
func lockSolutionsYAML(n int, indent string) string {
	var b strings.Builder
	for i := range n {
		fmt.Fprintf(&b, "%ss%d:\n%s  digest: sha256:x\n", indent, i, indent)
	}
	return b.String()
}

func TestParseLockYAML(t *testing.T) {
	tests := []struct {
		name    string
		data    string
		wantErr string
	}{
		{name: "valid", data: "version: 1\nplugins:\n  - name: p\n    kind: provider\n    version: 1.0.0\n"},
		{name: "legacy scafctl build header comment", data: "# This file is auto-generated by scafctl build. Do not edit.\nversion: 1\nplugins:\n  - name: p\n    kind: provider\n    version: 1.0.0\n"},
		{name: "canonical scafctl package header comment", data: "# This file is auto-generated by scafctl package. Do not edit.\nversion: 1\nplugins:\n  - name: p\n    kind: provider\n    version: 1.0.0\n"},
		{name: "unsupported version", data: "version: 99\n", wantErr: "unsupported lock file version"},
		{name: "invalid yaml", data: "version: [", wantErr: "parsing lock file"},
		{name: "pre-solutions lock", data: "version: 1\ndependencies:\n  - ref: child@1.0.0\n    digest: sha256:abc\n", wantErr: "lock predates bundle.solutions"},
		{name: "too many solutions", data: "version: 1\nsolutions:\n" + lockSolutionsYAML(MaxLockSolutions+1, "  "), wantErr: "more than 1000"},
		{name: "too many nested solutions", data: "version: 1\nsolutions:\n  child:\n    digest: sha256:abc\n    lock:\n      digest: sha256:def\n      solutions:\n" + lockSolutionsYAML(MaxLockSolutions+1, "        "), wantErr: "more than 1000"},
		{name: "cumulative nested solutions over cap", data: "version: 1\nsolutions:\n  a:\n    digest: sha256:abc\n    lock:\n      digest: sha256:def\n      solutions:\n" + lockSolutionsYAML(MaxLockSolutions/2, "        ") + "  b:\n    digest: sha256:abc\n    lock:\n      digest: sha256:def\n      solutions:\n" + lockSolutionsYAML(MaxLockSolutions/2, "        "), wantErr: "more than 1000"},
		{name: "cumulative nested solutions at cap", data: "version: 1\nplugins:\n  - name: p\n    kind: provider\n    version: 1.0.0\nsolutions:\n  a:\n    digest: sha256:abc\n    lock:\n      digest: sha256:def\n      solutions:\n" + lockSolutionsYAML(MaxLockSolutions/2-1, "        ") + "  b:\n    digest: sha256:abc\n    lock:\n      digest: sha256:def\n      solutions:\n" + lockSolutionsYAML(MaxLockSolutions/2-1, "        ")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			lf, err := ParseLockYAML([]byte(tt.data))
			if tt.wantErr != "" {
				require.ErrorIs(t, err, ErrInvalidLockFile)
				assert.Nil(t, lf)
				assert.Contains(t, err.Error(), tt.wantErr)
				return
			}
			require.NoError(t, err)
			require.Len(t, lf.Plugins, 1)
			assert.Equal(t, "p", lf.Plugins[0].Name)
		})
	}
}

func TestLoadAndWriteLockFile_ConfinementAndSymlinks(t *testing.T) {
	t.Parallel()

	t.Run("LoadLockFile returns nil when parent directory does not exist", func(t *testing.T) {
		t.Parallel()
		lf, err := LoadLockFile(filepath.Join(t.TempDir(), "missing-parent", DefaultLockFileName))
		require.NoError(t, err)
		assert.Nil(t, lf)
	})

	t.Run("LoadLockFile and WriteLockFile reject symlinked target", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		other := filepath.Join(dir, "other.yaml")
		require.NoError(t, os.WriteFile(other, []byte("version: 1\n"), 0o600))

		lockPath := filepath.Join(dir, DefaultLockFileName)
		require.NoError(t, os.Symlink("other.yaml", lockPath))

		lf, err := LoadLockFile(lockPath)
		require.ErrorContains(t, err, "symlink")
		assert.Nil(t, lf)

		writeErr := WriteLockFile(lockPath, &LockFile{Version: LockFileVersion})
		require.ErrorContains(t, writeErr, "symlink")
	})

	t.Run("LoadLockFile and WriteLockFile reject directory target", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		lockPath := filepath.Join(dir, DefaultLockFileName)
		require.NoError(t, os.Mkdir(lockPath, 0o700))

		lf, err := LoadLockFile(lockPath)
		require.ErrorContains(t, err, "directory")
		assert.Nil(t, lf)

		writeErr := WriteLockFile(lockPath, &LockFile{Version: LockFileVersion})
		require.ErrorContains(t, writeErr, "directory")
	})

	t.Run("WriteLockFile writes 0600 permissions atomically", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		lockPath := filepath.Join(dir, DefaultLockFileName)
		require.NoError(t, WriteLockFile(lockPath, &LockFile{Version: LockFileVersion}))

		if runtime.GOOS != "windows" {
			info, err := os.Stat(lockPath)
			require.NoError(t, err)
			assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
		}
	})
}
