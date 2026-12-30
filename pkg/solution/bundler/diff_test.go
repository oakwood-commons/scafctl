// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package bundler

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Masterminds/semver/v3"
	"github.com/google/jsonschema-go/jsonschema"
	"github.com/oakwood-commons/scafctl/pkg/action"
	"github.com/oakwood-commons/scafctl/pkg/catalog"
	"github.com/oakwood-commons/scafctl/pkg/logger"
	"github.com/oakwood-commons/scafctl/pkg/resolver"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/spec"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMapKeys(t *testing.T) {
	m := map[string]int{"a": 1, "b": 2, "c": 3}
	result := MapKeys(m)
	assert.Equal(t, map[string]bool{"a": true, "b": true, "c": true}, result)
}

func TestMapKeys_Empty(t *testing.T) {
	m := map[string]int{}
	result := MapKeys(m)
	assert.Empty(t, result)
}

func TestComputeDiffSets(t *testing.T) {
	a := map[string]bool{"x": true, "y": true}
	b := map[string]bool{"y": true, "z": true}

	ds := ComputeDiffSets(a, b)
	assert.Equal(t, []string{"z"}, ds.Added)
	assert.Equal(t, []string{"x"}, ds.Removed)
	assert.Equal(t, []string{"y"}, ds.Modified)
}

func TestComputeDiffSetsFromBool_Empty(t *testing.T) {
	ds := ComputeDiffSetsFromBool(nil, nil)
	assert.Empty(t, ds.Added)
	assert.Empty(t, ds.Removed)
	assert.Empty(t, ds.Modified)
}

func TestSplitNameVersion(t *testing.T) {
	name, ver := SplitNameVersion("my-plugin@1.2.3")
	assert.Equal(t, "my-plugin", name)
	assert.Equal(t, "1.2.3", ver)
}

func TestSplitNameVersion_NoVersion(t *testing.T) {
	name, ver := SplitNameVersion("my-plugin")
	assert.Equal(t, "my-plugin", name)
	assert.Equal(t, "", ver)
}

func TestShouldIgnore(t *testing.T) {
	patterns := []string{"*.tmp", "vendor/**"}
	assert.True(t, ShouldIgnore("file.tmp", patterns))
	assert.False(t, ShouldIgnore("file.go", patterns))
}

func TestFormatSize(t *testing.T) {
	assert.Equal(t, "100 B", FormatSize(100))
	assert.Equal(t, "2.0 KB", FormatSize(2048))
	assert.Equal(t, "1.0 MB", FormatSize(1024*1024))
}

func TestMatchGlob(t *testing.T) {
	assert.True(t, MatchGlob("*.go", "main.go"))
	assert.False(t, MatchGlob("*.go", "main.txt"))
}

func TestCountChanges_NoChanges(t *testing.T) {
	result := &DiffResult{}
	assert.Equal(t, "no changes", CountChanges(result))
}

func TestCountChanges_WithChanges(t *testing.T) {
	result := &DiffResult{
		Solution: &SolutionDiff{
			Resolvers: DiffSets{Added: []string{"r1"}},
			Actions:   DiffSets{Added: []string{"a1"}, Removed: []string{"a2"}},
		},
		Files: &FilesDiff{
			Added: []FileDiffEntry{{Path: "file.yaml"}},
		},
		Vendored: &VendoredDiff{
			Added: []VendoredEntry{{Name: "dep@1.0"}},
		},
		Plugins: &PluginsDiff{
			Added: []PluginDiffEntry{{Name: "plugin"}},
		},
	}
	summary := CountChanges(result)
	assert.Contains(t, summary, "resolver")
	assert.Contains(t, summary, "action")
	assert.Contains(t, summary, "file")
	assert.Contains(t, summary, "dependency")
	assert.Contains(t, summary, "plugin")
}

func TestDiffSolutions_NoChanges(t *testing.T) {
	solA := &solution.Solution{}
	solB := &solution.Solution{}
	result := DiffSolutions(solA, solB)
	assert.Nil(t, result)
}

func TestDiffSolutions_ResolverAdded(t *testing.T) {
	solA := &solution.Solution{}
	solB := &solution.Solution{Spec: solution.Spec{Resolvers: map[string]*resolver.Resolver{"r1": {}}}}
	result := DiffSolutions(solA, solB)
	assert.NotNil(t, result)
	assert.Equal(t, []string{"r1"}, result.Resolvers.Added)
}

func TestDiffSolutions_WithWorkflow(t *testing.T) {
	solA := &solution.Solution{Spec: solution.Spec{
		Workflow: &action.Workflow{Actions: map[string]*action.Action{"a1": {}}},
	}}
	solB := &solution.Solution{Spec: solution.Spec{
		Workflow: &action.Workflow{Actions: map[string]*action.Action{"a2": {}}},
	}}
	result := DiffSolutions(solA, solB)
	assert.NotNil(t, result)
	assert.Equal(t, []string{"a2"}, result.Actions.Added)
	assert.Equal(t, []string{"a1"}, result.Actions.Removed)
}

func TestDiffFiles_Added(t *testing.T) {
	a := &BundleManifest{Files: []BundleFileEntry{{Path: "old.yaml", Digest: "abc"}}}
	b := &BundleManifest{Files: []BundleFileEntry{{Path: "old.yaml", Digest: "abc"}, {Path: "new.yaml", Digest: "def"}}}
	result := DiffFiles(a, b, nil)
	assert.NotNil(t, result)
	assert.Len(t, result.Added, 1)
	assert.Equal(t, "new.yaml", result.Added[0].Path)
}

func TestDiffFiles_Removed(t *testing.T) {
	a := &BundleManifest{Files: []BundleFileEntry{{Path: "gone.yaml", Digest: "abc"}, {Path: "keep.yaml", Digest: "xyz"}}}
	b := &BundleManifest{Files: []BundleFileEntry{{Path: "keep.yaml", Digest: "xyz"}}}
	result := DiffFiles(a, b, nil)
	assert.NotNil(t, result)
	assert.Len(t, result.Removed, 1)
	assert.Equal(t, "gone.yaml", result.Removed[0].Path)
}

func TestDiffFiles_Modified(t *testing.T) {
	a := &BundleManifest{Files: []BundleFileEntry{{Path: "same.yaml", Digest: "old"}}}
	b := &BundleManifest{Files: []BundleFileEntry{{Path: "same.yaml", Digest: "new"}}}
	result := DiffFiles(a, b, nil)
	assert.NotNil(t, result)
	assert.Len(t, result.Modified, 1)
}

func TestDiffFiles_NoChanges(t *testing.T) {
	a := &BundleManifest{Files: []BundleFileEntry{{Path: "same.yaml", Digest: "abc"}}}
	result := DiffFiles(a, a, nil)
	assert.Nil(t, result)
}

func TestDiffVendored_Added(t *testing.T) {
	a := &BundleManifest{}
	b := &BundleManifest{Files: []BundleFileEntry{{Path: ".scafctl/vendor/dep@1.0.yaml", Digest: "abc"}}}
	result := DiffVendored(a, b)
	assert.NotNil(t, result)
	assert.Len(t, result.Added, 1)
	assert.Equal(t, "dep", result.Added[0].Name)
}

func TestDiffVendored_Removed(t *testing.T) {
	a := &BundleManifest{Files: []BundleFileEntry{{Path: ".scafctl/vendor/dep@1.0.yaml", Digest: "abc"}}}
	b := &BundleManifest{}
	result := DiffVendored(a, b)
	assert.NotNil(t, result)
	assert.Len(t, result.Removed, 1)
}

func TestDiffVendored_NoChanges(t *testing.T) {
	entry := BundleFileEntry{Path: ".scafctl/vendor/dep@1.0.yaml", Digest: "abc"}
	m := &BundleManifest{Files: []BundleFileEntry{entry}}
	result := DiffVendored(m, m)
	assert.Nil(t, result)
}

func TestDiffPlugins_Added(t *testing.T) {
	a := &BundleManifest{}
	b := &BundleManifest{Plugins: []BundlePluginEntry{{Name: "my-plugin", Version: "1.0"}}}
	result := DiffPlugins(a, b)
	assert.NotNil(t, result)
	assert.Len(t, result.Added, 1)
	assert.Equal(t, "my-plugin", result.Added[0].Name)
}

func TestDiffPlugins_Removed(t *testing.T) {
	a := &BundleManifest{Plugins: []BundlePluginEntry{{Name: "old-plugin", Version: "1.0"}}}
	b := &BundleManifest{}
	result := DiffPlugins(a, b)
	assert.NotNil(t, result)
	assert.Len(t, result.Removed, 1)
}

func TestDiffPlugins_Modified(t *testing.T) {
	a := &BundleManifest{Plugins: []BundlePluginEntry{{Name: "plug", Version: "1.0", Kind: "provider"}}}
	b := &BundleManifest{Plugins: []BundlePluginEntry{{Name: "plug", Version: "2.0", Kind: "provider"}}}
	result := DiffPlugins(a, b)
	assert.NotNil(t, result)
	assert.Len(t, result.Modified, 1)
	assert.Equal(t, "1.0", result.Modified[0].VersionFrom)
	assert.Equal(t, "2.0", result.Modified[0].VersionTo)
}

func TestDiffPlugins_NoChanges(t *testing.T) {
	m := &BundleManifest{Plugins: []BundlePluginEntry{{Name: "plug", Version: "1.0", Kind: "provider"}}}
	result := DiffPlugins(m, m)
	assert.Nil(t, result)
}

func TestDiffSolutions_ModifiedDetection(t *testing.T) {
	solA := &solution.Solution{
		Spec: solution.Spec{
			Resolvers: map[string]*resolver.Resolver{
				"unchanged": {
					Type: resolver.TypeString,
					Resolve: &resolver.ResolvePhase{
						With: []resolver.ProviderSource{{Provider: "static", Inputs: map[string]*spec.ValueRef{"value": {Literal: "same"}}}},
					},
				},
				"changed": {
					Type: resolver.TypeString,
					Resolve: &resolver.ResolvePhase{
						With: []resolver.ProviderSource{{Provider: "static", Inputs: map[string]*spec.ValueRef{"value": {Literal: "v1"}}}},
					},
				},
			},
			Workflow: &action.Workflow{
				Actions: map[string]*action.Action{
					"sameAct":    {Provider: "exec", Description: "same"},
					"changedAct": {Provider: "exec", Description: "old"},
				},
			},
		},
	}
	solB := &solution.Solution{
		Spec: solution.Spec{
			Resolvers: map[string]*resolver.Resolver{
				"unchanged": {
					Type: resolver.TypeString,
					Resolve: &resolver.ResolvePhase{
						With: []resolver.ProviderSource{{Provider: "static", Inputs: map[string]*spec.ValueRef{"value": {Literal: "same"}}}},
					},
				},
				"changed": {
					Type: resolver.TypeString,
					Resolve: &resolver.ResolvePhase{
						With: []resolver.ProviderSource{{Provider: "static", Inputs: map[string]*spec.ValueRef{"value": {Literal: "v2"}}}},
					},
				},
			},
			Workflow: &action.Workflow{
				Actions: map[string]*action.Action{
					"sameAct":    {Provider: "exec", Description: "same"},
					"changedAct": {Provider: "exec", Description: "new"},
				},
			},
		},
	}

	diff := DiffSolutions(solA, solB)
	require.NotNil(t, diff)
	assert.Equal(t, []string{"changed"}, diff.Resolvers.Modified)
	assert.Equal(t, []string{"changedAct"}, diff.Actions.Modified)

	// Same resolver/action sets + resultSchema diff on action triggers Modified.
	solC := &solution.Solution{
		Spec: solution.Spec{
			Workflow: &action.Workflow{
				Actions: map[string]*action.Action{
					"changedAct": {Provider: "shell", ResultSchema: &jsonschema.Schema{Type: "object"}},
				},
			},
		},
	}
	solD := &solution.Solution{
		Spec: solution.Spec{
			Workflow: &action.Workflow{
				Actions: map[string]*action.Action{
					"changedAct": {Provider: "shell", ResultSchema: &jsonschema.Schema{Type: "string"}},
				},
			},
		},
	}
	schemaDiff := DiffSolutions(solC, solD)
	require.NotNil(t, schemaDiff)
	assert.Equal(t, []string{"changedAct"}, schemaDiff.Actions.Modified)

	// Identical solutions return nil even when resolvers and actions are present.
	assert.Nil(t, DiffSolutions(solA, solA))
}

func TestExtractedArtifact_CleanupNilSafe(t *testing.T) {
	var nilArt *ExtractedArtifact
	assert.NotPanics(t, func() { nilArt.Cleanup() })

	tmp := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(tmp, "f.txt"), []byte("x"), 0o600))
	art := &ExtractedArtifact{TmpDir: tmp}
	art.Cleanup()
	_, err := os.Stat(tmp)
	assert.True(t, os.IsNotExist(err))
}

func TestFetchAndExtract(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	t.Setenv("XDG_CACHE_HOME", t.TempDir())

	lgr := logger.Get(-1)
	cat, err := catalog.NewLocalCatalog(*lgr)
	require.NoError(t, err)
	ctx := context.Background()

	t.Run("invalid ref", func(t *testing.T) {
		_, _, err := FetchAndExtract(ctx, cat, "bad://invalid@")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "invalid reference")
	})

	t.Run("missing catalog artifact", func(t *testing.T) {
		_, _, err := FetchAndExtract(ctx, cat, "missing-sol@1.0.0")
		require.Error(t, err)
	})

	t.Run("invalid solution yaml", func(t *testing.T) {
		ref, rerr := catalog.ParseReference(catalog.ArtifactKindSolution, "broken-sol@1.0.0")
		require.NoError(t, rerr)
		_, serr := cat.Store(ctx, ref, []byte(":::not-yaml"), nil, nil, true)
		require.NoError(t, serr)

		_, _, err := FetchAndExtract(ctx, cat, "broken-sol@1.0.0")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "failed to parse solution")
	})

	t.Run("corrupt bundle tar cleans up temp dir", func(t *testing.T) {
		ref, rerr := catalog.ParseReference(catalog.ArtifactKindSolution, "bad-tar@1.0.0")
		require.NoError(t, rerr)
		solYAML := []byte("apiVersion: scafctl.io/v1\nkind: Solution\nmetadata:\n  name: bad-tar\n  version: 1.0.0\n")
		_, serr := cat.Store(ctx, ref, solYAML, []byte("not-a-tar-archive"), nil, true)
		require.NoError(t, serr)

		art, _, err := FetchAndExtract(ctx, cat, "bad-tar@1.0.0")
		require.Error(t, err)
		assert.Nil(t, art)
	})

	t.Run("no bundle tar synthesizes manifest plugins from solution", func(t *testing.T) {
		ref, rerr := catalog.ParseReference(catalog.ArtifactKindSolution, "plugin-only@1.0.0")
		require.NoError(t, rerr)
		solYAML := []byte("apiVersion: scafctl.io/v1\nkind: Solution\nmetadata:\n  name: plugin-only\n  version: 1.0.0\nbundle:\n  plugins:\n    - name: my-plugin\n      kind: provider\n      version: ^1.0.0\n")
		_, serr := cat.Store(ctx, ref, solYAML, nil, nil, true)
		require.NoError(t, serr)

		art, manifest, err := FetchAndExtract(ctx, cat, "plugin-only@1.0.0")
		require.NoError(t, err)
		defer art.Cleanup()
		require.NotNil(t, manifest)
		require.Len(t, manifest.Plugins, 1)
		assert.Equal(t, "my-plugin", manifest.Plugins[0].Name)
		assert.Equal(t, "^1.0.0", manifest.Plugins[0].Version)
	})
}

func TestPopulateFilesDiffContent(t *testing.T) {
	// Nil diff and empty dirs are no-ops.
	PopulateFilesDiffContent(nil, "", "")

	dirA := t.TempDir()
	dirB := t.TempDir()
	outsideFile := filepath.Join(t.TempDir(), "secret.txt")
	require.NoError(t, os.WriteFile(outsideFile, []byte("outside-secret"), 0o600))

	require.NoError(t, os.MkdirAll(filepath.Join(dirA, "templates"), 0o755))
	require.NoError(t, os.MkdirAll(filepath.Join(dirB, "templates"), 0o755))

	require.NoError(t, os.WriteFile(filepath.Join(dirA, "templates/old.txt"), []byte("removed-text\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dirA, "templates/shared.txt"), []byte("line1\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dirB, "templates/shared.txt"), []byte("line2\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dirB, "templates/new.txt"), []byte("added-text\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dirB, "empty.txt"), nil, 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dirB, "asset.bin"), []byte{0x00, 0xff, 0x10, 0x20}, 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dirB, "nonnul.bin"), []byte{0xff, 0xfe, 0xfa}, 0o600))
	require.NoError(t, os.Symlink(outsideFile, filepath.Join(dirB, "escape-link.txt")))

	exactBoundary := strings.Repeat("b", int(MaxDiffFilePreviewBytes))
	require.NoError(t, os.WriteFile(filepath.Join(dirB, "exact.txt"), []byte(exactBoundary), 0o600))

	// Split a 3-byte UTF-8 rune ("€" = E2 82 AC) across MaxDiffFilePreviewBytes.
	splitUTF8 := strings.Repeat("a", int(MaxDiffFilePreviewBytes)-1) + "€z"
	require.NoError(t, os.WriteFile(filepath.Join(dirB, "utf8split.txt"), []byte(splitUTF8), 0o600))

	// Non-NUL invalid bytes > MaxDiffFilePreviewBytes ending in 0xff must still report binary.
	largeNonNUL := append(bytes.Repeat([]byte("a"), int(MaxDiffFilePreviewBytes)-1), 0xff, 'x')
	require.NoError(t, os.WriteFile(filepath.Join(dirB, "largenonnul.bin"), largeNonNUL, 0o600))

	diff := &FilesDiff{
		Added: []FileDiffEntry{
			{Path: "templates/new.txt", Size: 11},
			{Path: "asset.bin", Size: 4},
			{Path: "nonnul.bin", Size: 3},
			{Path: "empty.txt", Size: 0},
			{Path: "exact.txt", Size: int64(len(exactBoundary))},
			{Path: "utf8split.txt", Size: int64(len(splitUTF8))},
			{Path: "largenonnul.bin", Size: int64(len(largeNonNUL))},
			{Path: "../escape.txt", Size: 10},
			{Path: "/abs/secret.txt", Size: 10},
			{Path: "escape-link.txt", Size: 14},
		},
		Removed: []FileDiffEntry{
			{Path: "templates/old.txt", Size: 13},
		},
		Modified: []FileDiffEntry{
			{Path: "templates/shared.txt", Size: 6, SizeBefore: 6},
		},
	}

	PopulateFilesDiffContent(diff, dirA, dirB)

	assert.Equal(t, "added-text\n", diff.Added[0].After)
	assert.Equal(t, "(binary file, 4 B)", diff.Added[1].After)
	assert.Equal(t, "(binary file, 3 B)", diff.Added[2].After)
	assert.Equal(t, "", diff.Added[3].After)
	assert.Equal(t, exactBoundary, diff.Added[4].After)

	utf8Preview, ok := diff.Added[5].After.(string)
	require.True(t, ok)
	assert.Contains(t, utf8Preview, "... (truncated,")
	assert.True(t, strings.HasPrefix(utf8Preview, strings.Repeat("a", int(MaxDiffFilePreviewBytes)-1)+"\n"))

	assert.Equal(t, fmt.Sprintf("(binary file, %s)", FormatSize(int64(len(largeNonNUL)))), diff.Added[6].After)
	assert.Nil(t, diff.Added[7].After)
	assert.Nil(t, diff.Added[8].After)
	assert.Nil(t, diff.Added[9].After)

	assert.Equal(t, "removed-text\n", diff.Removed[0].Before)
	assert.Equal(t, "line1\n", diff.Modified[0].Before)
	assert.Equal(t, "line2\n", diff.Modified[0].After)

	// Empty tmpDir produces nil payloads without panicking.
	emptyDirDiff := &FilesDiff{Added: []FileDiffEntry{{Path: "templates/new.txt"}}}
	PopulateFilesDiffContent(emptyDirDiff, "", "")
	assert.Nil(t, emptyDirDiff.Added[0].After)
}

func TestDiffPlugins_CrossRegistryAndKindChange(t *testing.T) {
	a := &BundleManifest{
		Plugins: []BundlePluginEntry{
			{Name: "auth", Registry: "reg-a.example.com", Kind: "provider", Version: "1.0.0"},
			{Name: "auth", Registry: "reg-b.example.com", Kind: "auth-handler", Version: "2.0.0"},
		},
	}
	b := &BundleManifest{
		Plugins: []BundlePluginEntry{
			{Name: "auth", Registry: "reg-a.example.com", Kind: "auth-handler", Version: "1.0.0"},
			{Name: "auth", Registry: "reg-b.example.com", Kind: "auth-handler", Version: "2.1.0"},
		},
	}

	diff := DiffPlugins(a, b)
	require.NotNil(t, diff)
	assert.Empty(t, diff.Added)
	assert.Empty(t, diff.Removed)
	require.Len(t, diff.Modified, 2)
	assert.Equal(t, []PluginDiffEntry{
		{Name: "auth", VersionFrom: "1.0.0", VersionTo: "1.0.0"},
		{Name: "auth", VersionFrom: "2.0.0", VersionTo: "2.1.0"},
	}, diff.Modified)
}

func TestDiffPlugins_MultipleKindsSameNameAndRegistry(t *testing.T) {
	multi := &BundleManifest{
		Plugins: []BundlePluginEntry{
			{Name: "auth", Registry: "reg.example.com", Kind: "provider", Version: "1.0.0"},
			{Name: "auth", Registry: "reg.example.com", Kind: "auth-handler", Version: "2.0.0"},
		},
	}

	addedDiff := DiffPlugins(&BundleManifest{}, multi)
	require.NotNil(t, addedDiff)
	assert.Empty(t, addedDiff.Removed)
	assert.Empty(t, addedDiff.Modified)
	assert.Equal(t, []PluginDiffEntry{
		{Name: "auth", VersionTo: "1.0.0"},
		{Name: "auth", VersionTo: "2.0.0"},
	}, addedDiff.Added)

	removedDiff := DiffPlugins(multi, &BundleManifest{})
	require.NotNil(t, removedDiff)
	assert.Empty(t, removedDiff.Added)
	assert.Empty(t, removedDiff.Modified)
	assert.Equal(t, []PluginDiffEntry{
		{Name: "auth", VersionFrom: "1.0.0"},
		{Name: "auth", VersionFrom: "2.0.0"},
	}, removedDiff.Removed)

	updatedProvider := &BundleManifest{
		Plugins: []BundlePluginEntry{
			{Name: "auth", Registry: "reg.example.com", Kind: "provider", Version: "1.1.0"},
			{Name: "auth", Registry: "reg.example.com", Kind: "auth-handler", Version: "2.0.0"},
		},
	}
	modDiff := DiffPlugins(multi, updatedProvider)
	require.NotNil(t, modDiff)
	assert.Empty(t, modDiff.Added)
	assert.Empty(t, modDiff.Removed)
	assert.Equal(t, []PluginDiffEntry{
		{Name: "auth", VersionFrom: "1.0.0", VersionTo: "1.1.0"},
	}, modDiff.Modified)
}

func TestCountChanges_SolutionChangesFallback(t *testing.T) {
	result := &DiffResult{
		Solution: &SolutionDiff{
			Changes: []SolutionFieldChange{
				{Field: "metadata.version", Type: "changed", OldValue: "1.0.0", NewValue: "2.0.0"},
			},
		},
	}
	assert.Equal(t, "1 solution change(s)", CountChanges(result))
}

func TestDiffVendored_UpgradedAcrossVersions(t *testing.T) {
	a := &BundleManifest{
		Files: []BundleFileEntry{
			{Path: ".scafctl/vendor/dep@1.0.0.yaml", Digest: "sha256:aaa"},
			{Path: ".scafctl/vendor/same@1.0.0.yaml", Digest: "sha256:same"},
			{Path: ".scafctl/vendor/gone@0.5.0.yaml", Digest: "sha256:gone"},
		},
	}
	b := &BundleManifest{
		Files: []BundleFileEntry{
			{Path: ".scafctl/vendor/dep@2.0.0.yaml", Digest: "sha256:bbb"},
			{Path: ".scafctl/vendor/same@1.0.0.yaml", Digest: "sha256:same"},
			{Path: ".scafctl/vendor/added@3.0.0.yaml", Digest: "sha256:new"},
		},
	}

	diff := DiffVendored(a, b)
	require.NotNil(t, diff)
	assert.Equal(t, []VendoredEntry{{Name: "added", Version: "3.0.0"}}, diff.Added)
	assert.Equal(t, []VendoredEntry{{Name: "gone", Version: "0.5.0"}}, diff.Removed)
	assert.Equal(t, []VendoredUpgrade{{Name: "dep", From: "1.0.0", To: "2.0.0"}}, diff.Upgraded)

	// Same name@version with different digest reports in Upgraded, even when multiple versions change.
	sameVerDiff := DiffVendored(
		&BundleManifest{Files: []BundleFileEntry{{Path: ".scafctl/vendor/dep@1.0.0.yaml", Digest: "sha256:aaa"}}},
		&BundleManifest{Files: []BundleFileEntry{{Path: ".scafctl/vendor/dep@1.0.0.yaml", Digest: "sha256:bbb"}}},
	)
	require.NotNil(t, sameVerDiff)
	assert.Equal(t, []VendoredUpgrade{{Name: "dep", From: "1.0.0", To: "1.0.0"}}, sameVerDiff.Upgraded)

	multiSameVerDiff := DiffVendored(
		&BundleManifest{Files: []BundleFileEntry{
			{Path: ".scafctl/vendor/dep@1.0.0.yaml", Digest: "sha256:aaa1"},
			{Path: ".scafctl/vendor/dep@2.0.0.yaml", Digest: "sha256:bbb1"},
		}},
		&BundleManifest{Files: []BundleFileEntry{
			{Path: ".scafctl/vendor/dep@1.0.0.yaml", Digest: "sha256:aaa2"},
			{Path: ".scafctl/vendor/dep@2.0.0.yaml", Digest: "sha256:bbb2"},
		}},
	)
	require.NotNil(t, multiSameVerDiff)
	assert.Empty(t, multiSameVerDiff.Added)
	assert.Empty(t, multiSameVerDiff.Removed)
	assert.Equal(t, []VendoredUpgrade{
		{Name: "dep", From: "1.0.0", To: "1.0.0"},
		{Name: "dep", From: "2.0.0", To: "2.0.0"},
	}, multiSameVerDiff.Upgraded)

	// Multiple versions of the same dependency fall back to Added/Removed.
	multiDiff := DiffVendored(
		&BundleManifest{Files: []BundleFileEntry{
			{Path: ".scafctl/vendor/dep@1.0.0.yaml", Digest: "sha256:1"},
			{Path: ".scafctl/vendor/dep@1.1.0.yaml", Digest: "sha256:2"},
		}},
		&BundleManifest{Files: []BundleFileEntry{
			{Path: ".scafctl/vendor/dep@2.0.0.yaml", Digest: "sha256:3"},
		}},
	)
	require.NotNil(t, multiDiff)
	assert.Equal(t, []VendoredEntry{{Name: "dep", Version: "2.0.0"}}, multiDiff.Added)
	assert.Len(t, multiDiff.Removed, 2)
}

func BenchmarkDiffSolutions(b *testing.B) {
	solA := &solution.Solution{
		Metadata: solution.Metadata{Name: "app", Version: semver.MustParse("1.0.0")},
		Spec: solution.Spec{
			Resolvers: map[string]*resolver.Resolver{
				"r1": {Type: resolver.TypeString, Description: "old"},
			},
		},
	}
	solB := &solution.Solution{
		Metadata: solution.Metadata{Name: "app", Version: semver.MustParse("2.0.0")},
		Spec: solution.Spec{
			Resolvers: map[string]*resolver.Resolver{
				"r1": {Type: resolver.TypeString, Description: "new"},
			},
		},
	}

	b.ReportAllocs()
	for b.Loop() {
		DiffSolutions(solA, solB)
	}
}

func BenchmarkPopulateFilesDiffContent(b *testing.B) {
	dirA := b.TempDir()
	dirB := b.TempDir()
	require.NoError(b, os.WriteFile(filepath.Join(dirA, "a.txt"), []byte("before\n"), 0o600))
	require.NoError(b, os.WriteFile(filepath.Join(dirB, "a.txt"), []byte("after\n"), 0o600))

	b.ReportAllocs()
	for b.Loop() {
		diff := &FilesDiff{Modified: []FileDiffEntry{{Path: "a.txt", Size: 6, SizeBefore: 7}}}
		PopulateFilesDiffContent(diff, dirA, dirB)
	}
}
