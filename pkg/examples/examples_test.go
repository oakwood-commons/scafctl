// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package examples

import (
	"embed"
	"errors"
	"io/fs"
	"path"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// ── Scan tests ────────────────────────────────────────────────────────────────

func TestScan_AllCategories(t *testing.T) {
	t.Parallel()
	items, err := Scan("")
	require.NoError(t, err)
	assert.NotEmpty(t, items, "should find at least one example")

	for _, item := range items {
		assert.NotEmpty(t, item.Path, "example path should not be empty")
	}
}

func TestScan_SpecificCategory(t *testing.T) {
	t.Parallel()
	items, err := Scan("providers")
	require.NoError(t, err)

	for _, item := range items {
		assert.Equal(t, "providers", item.Category, "all items should be in 'providers' category")
	}
}

func TestScan_NonexistentCategory(t *testing.T) {
	t.Parallel()
	items, err := Scan("this-category-does-not-exist")
	require.NoError(t, err)
	assert.Empty(t, items)
}

func TestScan_ResultsAreSorted(t *testing.T) {
	t.Parallel()
	items, err := Scan("")
	require.NoError(t, err)
	require.True(t, len(items) > 1, "need multiple items to test sorting")

	for i := 1; i < len(items); i++ {
		prev := items[i-1]
		curr := items[i]
		if prev.Category == curr.Category {
			assert.LessOrEqual(t, prev.DisplayName, curr.DisplayName, "items should be sorted by displayName within category")
		} else {
			assert.Less(t, prev.Category, curr.Category, "items should be sorted by category")
		}
	}
}

func TestScan_ExcludesBadSolution(t *testing.T) {
	t.Parallel()
	items, err := Scan("")
	require.NoError(t, err)

	for _, item := range items {
		assert.NotContains(t, item.Path, "bad-solution", "bad-solution examples should be excluded")
	}
}

func TestScan_OnlyYAMLFiles(t *testing.T) {
	t.Parallel()
	items, err := Scan("")
	require.NoError(t, err)

	for _, item := range items {
		isYAML := strings.HasSuffix(item.Path, ".yaml") || strings.HasSuffix(item.Path, ".yml")
		assert.True(t, isYAML, "should only include YAML files, got %q", item.Path)
	}
}

// ── Read tests ────────────────────────────────────────────────────────────────

func TestRead_ValidExample(t *testing.T) {
	t.Parallel()
	items, err := Scan("")
	require.NoError(t, err)
	require.NotEmpty(t, items)

	content, err := Read(items[0].Path)
	require.NoError(t, err)
	assert.NotEmpty(t, content, "example content should not be empty")
}

func TestRead_BackslashPathNormalized(t *testing.T) {
	t.Parallel()
	items, err := Scan("")
	require.NoError(t, err)
	require.NotEmpty(t, items)

	// Simulate a Windows-style backslash path
	backslashPath := strings.ReplaceAll(items[0].Path, "/", "\\")
	content, err := Read(backslashPath)
	require.NoError(t, err)
	assert.NotEmpty(t, content, "should read example with backslash path")
}

func TestScan_PathsUseForwardSlashes(t *testing.T) {
	t.Parallel()
	items, err := Scan("")
	require.NoError(t, err)
	require.NotEmpty(t, items)

	for _, item := range items {
		assert.NotContains(t, item.Path, "\\", "example paths should use forward slashes, got %q", item.Path)
	}
}

func TestRead_NonexistentFile(t *testing.T) {
	t.Parallel()
	_, err := Read("nonexistent/file.yaml")
	require.Error(t, err)
}

func TestRead_PathTraversalBlocked(t *testing.T) {
	t.Parallel()
	_, err := Read("../../../etc/passwd")
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrPathTraversal)
}

func TestRead_PathTraversalVariants(t *testing.T) {
	t.Parallel()
	tests := []string{
		"../../secret.yaml",
		"foo/../../bar.yaml",
		"../solution.yaml",
		// Tricky: path.Clean would resolve these ".." components away if the
		// check ran after cleaning; they must still be rejected.
		"foo/../bar.yaml",
		"foo/..",
		"actions/../secret.yaml",
		"/etc/passwd",
		"C:\\Windows\\system32",
	}

	for _, path := range tests {
		t.Run(path, func(t *testing.T) {
			t.Parallel()
			_, err := Read(path)
			require.Error(t, err, "path traversal should be rejected: %s", path)
			assert.True(t, errors.Is(err, ErrPathTraversal), "expected ErrPathTraversal for path %q", path)
		})
	}
}

// ── Categories tests ──────────────────────────────────────────────────────────

func TestCategories(t *testing.T) {
	t.Parallel()
	cats, err := Categories()
	require.NoError(t, err)
	assert.NotEmpty(t, cats, "should return at least one category")

	for i := 1; i < len(cats); i++ {
		assert.Less(t, cats[i-1], cats[i], "categories should be sorted")
	}
}

func TestCategories_ContainsExpectedCategories(t *testing.T) {
	t.Parallel()
	cats, err := Categories()
	require.NoError(t, err)
	expected := []string{"providers", "resolvers", "solutions"}

	for _, exp := range expected {
		assert.Contains(t, cats, exp, "should contain %q category", exp)
	}
}

// ── Metadata-driven Scan tests ────────────────────────────────────────────────

func TestScan_OnlyListsSolutions(t *testing.T) {
	t.Parallel()
	items, err := Scan("")
	require.NoError(t, err)
	require.NotEmpty(t, items)

	for _, item := range items {
		// Names come from metadata.name, never the filename, so no ".yaml".
		assert.NotContains(t, item.Name, ".yaml", "name must come from metadata, not filename")
		assert.NotContains(t, item.Name, ".yml")
		// Non-solution files and intentional bad/stress demos must be excluded.
		assert.NotContains(t, item.Path, "bad-solution")
		assert.NotContains(t, item.Path, "lint-stress-test")
	}
}

func TestScan_PopulatesMetadata(t *testing.T) {
	t.Parallel()
	items, err := Scan("")
	require.NoError(t, err)

	var hello *Example
	for i := range items {
		if items[i].Path == "actions/hello-world.yaml" {
			hello = &items[i]
			break
		}
	}
	require.NotNil(t, hello, "actions/hello-world.yaml should be listed")
	assert.Equal(t, "hello-world-action", hello.Name)
	assert.Equal(t, "Hello World Action", hello.DisplayName)
	assert.Equal(t, "actions", hello.Category)
	assert.NotEmpty(t, hello.Description)
	assert.Contains(t, hello.Tags, "action")
}

func TestResolveExample_ExactPath(t *testing.T) {
	t.Parallel()
	got, err := ResolveExample("actions/hello-world.yaml")
	require.NoError(t, err)
	assert.Equal(t, "actions/hello-world.yaml", got)
}

func TestResolveExample_ByName(t *testing.T) {
	t.Parallel()
	// cel-basics is a unique metadata.name.
	got, err := ResolveExample("cel-basics")
	require.NoError(t, err)
	assert.Equal(t, "resolvers/cel-basics.yaml", got)
}

func TestResolveExample_ExactPathToNonSolutionFile(t *testing.T) {
	t.Parallel()
	// The listing is solution-only, but exact-path fetch must still resolve any
	// embedded example file -- including non-solution kinds (e.g. kind: Config).
	// Regression guard: catalog/native-auth.yaml is not listed by Scan but must
	// remain fetchable by exact path.
	got, err := ResolveExample("catalog/native-auth.yaml")
	require.NoError(t, err)
	assert.Equal(t, "catalog/native-auth.yaml", got)

	// And it must NOT appear in the (solution-only) listing.
	items, err := Scan("")
	require.NoError(t, err)
	for _, it := range items {
		assert.NotEqual(t, "catalog/native-auth.yaml", it.Path,
			"non-solution files must not be listed")
	}
}

func TestResolveExample_Ambiguous(t *testing.T) {
	t.Parallel()
	// "hello-world" is a basename shared by several examples.
	_, err := ResolveExample("hello-world")
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrAmbiguousExample)
	assert.Contains(t, err.Error(), "actions/hello-world.yaml")
}

func TestMatchExamples_UniqueName(t *testing.T) {
	t.Parallel()
	got, err := MatchExamples("hello-world-resolver")
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.Equal(t, "hello-world-resolver", got[0].Name)
	assert.Equal(t, "resolvers/hello-world.yaml", got[0].Path)
}

func TestMatchExamples_MultipleReturnsAll(t *testing.T) {
	t.Parallel()
	// "hello-world" matches all four hello-world examples across file basenames
	// and <dir>/solution.yaml directory slugs.
	got, err := MatchExamples("hello-world")
	require.NoError(t, err)
	paths := make([]string, len(got))
	for i, m := range got {
		paths[i] = m.Path
	}
	assert.Equal(t, []string{
		"actions/hello-world.yaml",
		"catalog/hello-world/solution.yaml",
		"resolvers/hello-world.yaml",
		"solutions/hello-world/solution.yaml",
	}, paths)
}

func TestMatchExamples_Tiers(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		query     string
		wantPaths []string
		wantErr   error
	}{
		// Tier 1: exact embedded path
		{
			name:      "tier 1 exact solution path",
			query:     "resolvers/cel-basics.yaml",
			wantPaths: []string{"resolvers/cel-basics.yaml"},
		},
		{
			name:      "tier 1 exact non-solution path",
			query:     "catalog/native-auth.yaml",
			wantPaths: []string{"catalog/native-auth.yaml"},
		},
		{
			name:      "tier 1 backslash path normalized",
			query:     `solutions\state-fingerprint\solution.yaml`,
			wantPaths: []string{"solutions/state-fingerprint/solution.yaml"},
		},
		// Tier 2: exact metadata.name (case-insensitive), wins over substring
		{
			name:      "tier 2 exact metadata.name case-insensitive",
			query:     "CEL-BASICS",
			wantPaths: []string{"resolvers/cel-basics.yaml"},
		},
		{
			name:      "tier 2 exact metadata.name state-example beats github-state-example",
			query:     "state-example",
			wantPaths: []string{"solutions/state/solution.yaml"},
		},
		{
			name:      "tier 2 exact metadata.name dryrun-demo beats conditional-dryrun-demo",
			query:     "dryrun-demo",
			wantPaths: []string{"dryrun/basic-dryrun.yaml"},
		},
		{
			name:      "tier 2 exact metadata.name snapshot-demo beats redacted-snapshot-demo",
			query:     "snapshot-demo",
			wantPaths: []string{"snapshots/basic-snapshot.yaml"},
		},
		{
			name:      "tier 2 exact metadata.name validation-example beats split-resolver-validation-example",
			query:     "validation-example",
			wantPaths: []string{"resolvers/validation.yaml"},
		},
		// Tier 3: exact folder/file slug (case-insensitive), wins over substring
		{
			name:      "tier 3 directory slug state-fingerprint",
			query:     "state-fingerprint",
			wantPaths: []string{"solutions/state-fingerprint/solution.yaml"},
		},
		{
			name:      "tier 3 directory slug case-insensitive",
			query:     "STATE-FINGERPRINT",
			wantPaths: []string{"solutions/state-fingerprint/solution.yaml"},
		},
		{
			name:      "tier 3 slug state beats state-* substrings",
			query:     "state",
			wantPaths: []string{"solutions/state/solution.yaml"},
		},
		{
			name:      "tier 3 file slug validation beats *validation* substrings",
			query:     "validation",
			wantPaths: []string{"resolvers/validation.yaml"},
		},
		{
			name:      "tier 3 category and slug without extension",
			query:     "solutions/hello-world",
			wantPaths: []string{"solutions/hello-world/solution.yaml"},
		},
		{
			name:  "tier 3 hello-world returns all four examples",
			query: "hello-world",
			wantPaths: []string{
				"actions/hello-world.yaml",
				"catalog/hello-world/solution.yaml",
				"resolvers/hello-world.yaml",
				"solutions/hello-world/solution.yaml",
			},
		},
		// Tier 4: case-insensitive substring over Name and extension-stripped Path
		{
			name:      "tier 4 substring fingerprint",
			query:     "fingerprint",
			wantPaths: []string{"solutions/state-fingerprint/solution.yaml"},
		},
		{
			name:      "tier 4 substring case-insensitive",
			query:     "FINGERPRINT",
			wantPaths: []string{"solutions/state-fingerprint/solution.yaml"},
		},
		{
			name:      "tier 4 path substring with slash",
			query:     "state-fingerprint/solution",
			wantPaths: []string{"solutions/state-fingerprint/solution.yaml"},
		},
		// Rejections: extensions, empty/dot, not found, path traversal
		{
			name:    "reject .yaml extension",
			query:   ".yaml",
			wantErr: ErrExampleNotFound,
		},
		{
			name:    "reject .yml extension",
			query:   ".yml",
			wantErr: ErrExampleNotFound,
		},
		{
			name:    "reject dot query",
			query:   ".",
			wantErr: ErrExampleNotFound,
		},
		{
			name:    "reject dot-slash query",
			query:   "./",
			wantErr: ErrExampleNotFound,
		},
		{
			name:    "reject empty query",
			query:   "   ",
			wantErr: ErrExampleNotFound,
		},
		{
			name:    "reject path traversal",
			query:   "../../etc/passwd",
			wantErr: ErrPathTraversal,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := MatchExamples(tc.query)
			if tc.wantErr != nil {
				require.Error(t, err)
				assert.ErrorIs(t, err, tc.wantErr)
				return
			}
			require.NoError(t, err)
			paths := make([]string, len(got))
			for i, m := range got {
				paths[i] = m.Path
			}
			assert.Equal(t, tc.wantPaths, paths)
		})
	}
}

func TestMatchExamples_PriorityAndYMLSynthetic(t *testing.T) {
	t.Parallel()

	items := []Example{
		{Name: "alpha", Path: "cat/alpha-full.yml"},
		{Name: "alpha-other", Path: "cat/alpha/solution.yml"},
		{Name: "top-sol", Path: "solution.yml"},
		{Name: "bundled", Path: "catalog/bundling/solution.yaml"},
		{Name: "state-main", Path: "solutions/state/solution.yaml"},
		{Name: "state-alt", Path: "my-solutions/state/solution.yaml"},
	}

	// Tier 2 (metadata.name == "alpha") beats Tier 3 (folder slug "alpha").
	got, err := matchExamples(items, "alpha", "alpha", nil)
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.Equal(t, "cat/alpha-full.yml", got[0].Path)

	// Root-level solution.yml keeps "solution" as its slug, while nested
	// catalog/bundling/solution.yaml uses "bundling".
	got, err = matchExamples(items, "solution", "solution", nil)
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.Equal(t, "solution.yml", got[0].Path)

	// Querying "bundling" matches catalog/bundling/solution.yaml via Tier 3.
	got, err = matchExamples(items, "bundling", "bundling", nil)
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.Equal(t, "catalog/bundling/solution.yaml", got[0].Path)

	// Extension-stripped or case-variant <dir>/solution paths match Tier 3
	// directly rather than falling into Tier 4 substring matching against
	// superstrings like my-solutions/state/solution.yaml.
	for _, q := range []string{"solutions/state/solution", "SOLUTIONS/state/solution.yaml"} {
		got, err = matchExamples(items, q, q, nil)
		require.NoError(t, err, "query %q", q)
		require.Len(t, got, 1, "query %q", q)
		assert.Equal(t, "solutions/state/solution.yaml", got[0].Path, "query %q", q)
	}

	// Bare "yaml" and "yml" never match file extensions after stripping.
	for _, q := range []string{"yaml", "yml"} {
		_, err = matchExamples(items, q, q, nil)
		require.ErrorIs(t, err, ErrExampleNotFound, "query %q", q)
	}
}

func TestMatchExamples_ExtensionNeverMatchedFromSuffix(t *testing.T) {
	t.Parallel()

	items, err := Scan("")
	require.NoError(t, err)

	for _, extWord := range []string{"yaml", "yml"} {
		wantAny := false
		for _, it := range items {
			normPath := canonicalExamplePath(it.Path)
			if strings.Contains(strings.ToLower(it.Name), extWord) ||
				strings.Contains(strings.ToLower(normPath), extWord) {
				wantAny = true
				break
			}
		}
		got, matchErr := MatchExamples(extWord)
		if !wantAny {
			assert.ErrorIs(t, matchErr, ErrExampleNotFound, "query %q should not match file extensions", extWord)
		} else {
			require.NoError(t, matchErr)
			assert.NotEmpty(t, got)
		}
	}
}

func TestMatchExamples_ExactPath(t *testing.T) {
	t.Parallel()
	got, err := MatchExamples("resolvers/cel-basics.yaml")
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.Equal(t, "resolvers/cel-basics.yaml", got[0].Path)
}

func TestMatchExamples_NotFoundAndTraversal(t *testing.T) {
	t.Parallel()
	_, err := MatchExamples("does-not-exist-xyz")
	assert.ErrorIs(t, err, ErrExampleNotFound)

	_, err = MatchExamples("../../etc/passwd")
	assert.ErrorIs(t, err, ErrPathTraversal)
}

func TestScan_PopulatesContent(t *testing.T) {
	t.Parallel()
	// Content carries the full example file so the interactive (-i) detail view
	// can show the solution without a second command.
	items, err := Scan("")
	require.NoError(t, err)
	require.NotEmpty(t, items)
	for _, it := range items[:min(5, len(items))] {
		assert.Contains(t, it.Content, "apiVersion:", "%s: content should be the full solution", it.Path)
		assert.Contains(t, it.Content, "kind: Solution", it.Path)
	}
}

func TestExampleNamesAreUnique(t *testing.T) {
	t.Parallel()
	// Regression guard: every listed example must have a unique metadata.name so
	// `get examples <name>` is unambiguous by name.
	items, err := Scan("")
	require.NoError(t, err)
	seen := make(map[string]string, len(items))
	for _, it := range items {
		if prev, dup := seen[it.Name]; dup {
			t.Errorf("duplicate example name %q: %s and %s", it.Name, prev, it.Path)
		}
		seen[it.Name] = it.Path
	}
}

func TestScanSkipsEffectiveGoldenArtifacts(t *testing.T) {
	t.Parallel()
	// Rendered `.effective.yaml` golden artifacts are kind: Solution documents
	// but must not be listed as runnable examples (they collide by name with
	// their source solution).
	items, err := Scan("")
	require.NoError(t, err)
	for _, it := range items {
		assert.False(t,
			strings.HasSuffix(it.Path, ".effective.yaml") || strings.HasSuffix(it.Path, ".effective.yml"),
			"effective golden artifact must not be listed as an example: %s", it.Path)
	}
}

func TestResolveExample_NotFound(t *testing.T) {
	t.Parallel()
	_, err := ResolveExample("this-does-not-exist-anywhere")
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrExampleNotFound)
}

func TestResolveExample_Empty(t *testing.T) {
	t.Parallel()
	_, err := ResolveExample("   ")
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrExampleNotFound)
}

func TestResolveExample_RejectsPathTraversal(t *testing.T) {
	t.Parallel()
	for _, q := range []string{
		"../../etc/passwd",
		"foo/../../bar.yaml",
		"..\\..\\windows\\system32",
		"actions/../../secret",
		// Tricky: a ".." that path.Clean would resolve away if checked after
		// cleaning. These must still be rejected.
		"foo/../bar.yaml",
		"foo/..",
		"actions/../secret.yaml",
		// Absolute / UNC paths never name an embedded example and are rejected.
		"/etc/passwd",
		"\\\\server\\share",
		"C:\\Windows\\system32",
	} {
		_, err := ResolveExample(q)
		require.Error(t, err, "query %q must be rejected", q)
		assert.ErrorIs(t, err, ErrPathTraversal, "query %q must return ErrPathTraversal", q)
	}
}

func TestHasDotDotSegment(t *testing.T) {
	t.Parallel()
	// Only a ".." path *segment* is traversal; ".." inside a filename is safe.
	traversal := []string{"..", "../x", "a/../../b", "foo/.."}
	for _, p := range traversal {
		assert.True(t, hasDotDotSegment(p), "%q should be flagged as traversal", p)
	}
	safe := []string{"foo..bar.yaml", "a/foo..bar/c.yaml", "resolvers/hello-world.yaml", "..bar", "bar..", ""}
	for _, p := range safe {
		assert.False(t, hasDotDotSegment(p), "%q should NOT be flagged as traversal", p)
	}
}

func TestIsUnsafeExamplePath(t *testing.T) {
	t.Parallel()
	unsafe := []string{
		"..", "../x", "a/../../b", "foo/..", // traversal
		"/etc/passwd", "//server/share", "C:/Windows", // absolute / UNC / drive
	}
	for _, p := range unsafe {
		assert.True(t, isUnsafeExamplePath(p), "%q should be unsafe", p)
	}
	safe := []string{"resolvers/hello-world.yaml", "foo..bar.yaml", "a/b/c.yaml", "..bar"}
	for _, p := range safe {
		assert.False(t, isUnsafeExamplePath(p), "%q should be safe", p)
	}
}

func TestResolveExample_DotDotInFilenameIsNotTraversal(t *testing.T) {
	t.Parallel()
	// A query containing ".." in a segment name (not as a component) must not be
	// rejected as traversal -- it should simply be "not found".
	_, err := ResolveExample("foo..bar")
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrExampleNotFound)
	assert.NotErrorIs(t, err, ErrPathTraversal)
}

// ── Example struct tests ──────────────────────────────────────────────────────

func TestExample_Fields(t *testing.T) {
	t.Parallel()
	items, err := Scan("")
	require.NoError(t, err)
	require.NotEmpty(t, items)

	for _, item := range items[:min(5, len(items))] {
		assert.NotEmpty(t, item.Path, "Path should be set")
		assert.NotEmpty(t, item.Name, "Name should be set")
	}
}

// ── Benchmark tests ───────────────────────────────────────────────────────────

func BenchmarkScan_All(b *testing.B) {
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		_, _ = Scan("")
	}
}

func BenchmarkScan_Category(b *testing.B) {
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		_, _ = Scan("providers")
	}
}

func BenchmarkResolveExample(b *testing.B) {
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		_, _ = ResolveExample("cel-basics")
	}
}

func BenchmarkMatchExamples(b *testing.B) {
	for _, tc := range []struct {
		name  string
		query string
	}{
		{name: "ExactPath", query: "resolvers/cel-basics.yaml"},
		{name: "ExactName", query: "cel-basics"},
		{name: "Slug", query: "state-fingerprint"},
		{name: "Substring", query: "fingerprint"},
	} {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				_, _ = MatchExamples(tc.query)
			}
		})
	}
}

func BenchmarkRead(b *testing.B) {
	items, err := Scan("")
	if err != nil || len(items) == 0 {
		b.Skip("no examples available")
	}
	path := items[0].Path
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		_, _ = Read(path)
	}
}

func BenchmarkCategories(b *testing.B) {
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		_, _ = Categories()
	}
}

// TestEmbeddedExamplesAreWorkingDirectoryIndependent is the core regression
// guard for issue #819. Before the in-place embed, examples were copied into a
// gitignored directory at build time and, failing that, located by walking up
// from the current working directory -- so a library consumer (or the release
// binary) whose CWD contained no examples/ tree got zero examples and an
// invalid "enum": null MCP schema. With the embed rooted at the examples/
// directory itself, the source of truth is the compiled-in embed.FS, never the
// filesystem.
//
// Discriminating power matters here: simply t.Chdir-ing into an empty directory
// is NOT enough to catch the old bug, because the deleted findExamplesDir()
// located the tree via runtime.Caller (a compile-time source path) that no
// working-directory change could defeat during `go test`. So this test asserts
// the two invariants that actually distinguish the fix from the bug:
//
//  1. getExamplesFS() returns the embedded FS (an embed.FS), NOT an os.DirFS
//     read from the source tree.
//  2. The embed contains real example content (a floor of .yaml files), not the
//     lone .gitkeep the old gitignored directory shipped to consumers.
//
// It also exercises Scan/Categories/Read from a foreign CWD as a belt-and-braces
// end-to-end check.
func TestEmbeddedExamplesAreWorkingDirectoryIndependent(t *testing.T) {
	// Not parallel: t.Chdir changes process-wide state and disallows parallel.
	// Move to a throwaway directory that has no examples/ subtree, mimicking a
	// downstream module consumer running from an arbitrary location.
	t.Chdir(t.TempDir())

	// Invariant 1: the FS backing the examples must be the compiled-in embed,
	// not a filesystem directory. This is what fails on the old code, whose
	// getExamplesFS() returned an os.DirFS located via the source path.
	fsys, root, err := getExamplesFS()
	require.NoError(t, err)
	assert.Equal(t, ".", root)
	_, isEmbed := fsys.(embed.FS)
	assert.True(t, isEmbed, "examples must be served from the embedded FS, not the filesystem")

	// Invariant 2: the embed must actually contain examples -- not just a
	// placeholder. The old gitignored pkg/examples/files/ shipped only a
	// .gitkeep to consumers, so a content floor fails there and passes here.
	const minYAMLFiles = 50
	yamlCount := 0
	require.NoError(t, fs.WalkDir(fsys, ".", func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if !d.IsDir() {
			if ext := path.Ext(p); ext == ".yaml" || ext == ".yml" {
				yamlCount++
			}
		}
		return nil
	}))
	assert.GreaterOrEqual(t, yamlCount, minYAMLFiles,
		"embedded tree must contain the real example content, got %d YAML files", yamlCount)

	// Belt-and-braces: the public API works from a foreign CWD.
	items, err := Scan("")
	require.NoError(t, err, "Scan must succeed from a directory with no examples/ tree")
	require.NotEmpty(t, items, "embedded examples must be present regardless of CWD")

	cats, err := Categories()
	require.NoError(t, err)
	assert.NotEmpty(t, cats, "categories must be derivable regardless of CWD")

	// A known example must be readable by its embedded path.
	content, err := Read(items[0].Path)
	require.NoError(t, err)
	assert.NotEmpty(t, content)
}

// TestExamplesFSFromRejectsEmptyEmbed asserts the build-defect guard fires when
// the embedded tree is empty. A zero-value embed.FS reads as an empty directory
// with a nil error, so without the guard the empty-examples condition (the #819
// failure mode) would collapse to a silent empty list rather than a diagnosable
// error. This keeps Categories()/Scan()'s error path reachable and meaningful.
func TestExamplesFSFromRejectsEmptyEmbed(t *testing.T) {
	t.Parallel()

	var empty embed.FS // zero value: reads as an empty directory, no error
	_, _, err := examplesFSFrom(empty)
	require.Error(t, err, "an empty embed must be reported as a build defect")
	assert.Contains(t, err.Error(), "no example files")
}

// TestExamplesFSFromRejectsNonExampleRootFilesOnly guards the hole Copilot
// flagged: the embedding package lives at the root of the tree and //go:embed *
// captures its own Go source, so a broken embed that matched only that inert
// file (or any non-example root file) would be non-empty yet contain no
// examples. The guard must reject it rather than silently degrading to an empty
// example list -- the same #819 failure mode as a fully empty embed.
func TestExamplesFSFromRejectsNonExampleRootFilesOnly(t *testing.T) {
	t.Parallel()

	_, _, err := examplesFSFrom(fstest.MapFS{
		"embed.go":   {Data: []byte("package examplefiles\n")},
		"README.txt": {Data: []byte("not an example\n")},
	})
	require.Error(t, err, "an embed of only non-example root files must be reported as a build defect")
	assert.Contains(t, err.Error(), "no example files")
}

// TestExamplesFSFromAcceptsTopLevelYAML asserts a top-level .yaml/.yml file
// counts as a real example source even when no category subdirectory is present.
func TestExamplesFSFromAcceptsTopLevelYAML(t *testing.T) {
	t.Parallel()

	fsys, root, err := examplesFSFrom(fstest.MapFS{
		"embed.go":     {Data: []byte("package examplefiles\n")},
		"solution.yml": {Data: []byte("kind: Solution\n")},
	})
	require.NoError(t, err)
	assert.Equal(t, ".", root)
	assert.NotNil(t, fsys)
}

// TestExamplesFSFromAcceptsPopulatedFS is the positive counterpart: a non-empty
// FS with a category subdirectory is accepted and returned rooted at ".".
func TestExamplesFSFromAcceptsPopulatedFS(t *testing.T) {
	t.Parallel()

	fsys, root, err := examplesFSFrom(fstest.MapFS{
		"actions/x.yaml": {Data: []byte("kind: Solution\n")},
	})
	require.NoError(t, err)
	assert.Equal(t, ".", root)
	assert.NotNil(t, fsys)
}

func TestScan_ExcludesTutorialsAndCookbooksSubtreesWhileKeepingExactPathRead(t *testing.T) {
	t.Parallel()

	allItems, err := Scan("")
	require.NoError(t, err)

	movedFixtures := []string{
		"bad-solution-yaml",
		"catalog-cwd",
		"compose-fidelity",
		"lint-stress-test",
		"load-tolerant-compose",
	}

	for _, it := range allItems {
		assert.False(t, it.Path == tutorialsDir || strings.HasPrefix(it.Path, tutorialsDir+"/"),
			"tutorial subtree must not be listed by Scan: %s", it.Path)
		assert.False(t, it.Path == cookbooksDir || strings.HasPrefix(it.Path, cookbooksDir+"/"),
			"cookbook subtree must not be listed by Scan: %s", it.Path)
		for _, moved := range movedFixtures {
			assert.NotContains(t, it.Path, moved,
				"moved test fixture must not appear in examples listing: %s", it.Path)
		}
	}

	catItems, err := Scan("tutorials")
	require.NoError(t, err)
	assert.Empty(t, catItems, "tutorials category must not be returned by Scan")

	cats, err := Categories()
	require.NoError(t, err)
	assert.NotContains(t, cats, "tutorials", "tutorials must not appear in Categories")

	// Synthetic FS verification covering both excluded subtrees and directory-backed actions.yaml.
	synItems, err := scanFromFS(fstest.MapFS{
		"solutions/tutorials/solution.yaml":         {Data: []byte("kind: Solution\nmetadata:\n  name: tutorials\n")},
		"solutions/tutorials/files/hello.yaml":      {Data: []byte("kind: Solution\nmetadata:\n  name: hello-tut\n")},
		"solutions/cookbooks/starter/solution.yaml": {Data: []byte("kind: Solution\nmetadata:\n  name: starter-cb\n")},
		"solutions/render-config/solution.yaml":     {Data: []byte("kind: Solution\nmetadata:\n  name: render-config\n  description: Render config\n")},
		"solutions/parallel-checks/actions.yaml":    {Data: []byte("kind: Solution\nmetadata:\n  name: parallel-checks\n  description: Parallel checks\n")},
	}, ".", "")
	require.NoError(t, err)
	require.Len(t, synItems, 2)
	assert.Equal(t, "parallel-checks", synItems[0].Name)
	assert.Equal(t, "render-config", synItems[1].Name)

	// Canonical slug for directory-backed actions.yaml resolves by folder name.
	assert.Equal(t, "solutions/parallel-checks", canonicalExamplePath("solutions/parallel-checks/actions.yaml"))
	matchedActions, err := matchExamples(synItems, "parallel-checks", "parallel-checks", nil)
	require.NoError(t, err)
	require.Len(t, matchedActions, 1)
	assert.Equal(t, "solutions/parallel-checks/actions.yaml", matchedActions[0].Path)

	// Exact-path Read and MatchExamples remain backward-compatible for tutorials files.
	for _, exactPath := range []string{
		"solutions/tutorials/solution.yaml",
		"solutions/tutorials/files/getting-started/01-getting-started/hello.yaml",
	} {
		content, readErr := Read(exactPath)
		require.NoError(t, readErr, "Read(%q) must remain accessible", exactPath)
		assert.Contains(t, content, "kind: Solution")

		resolved, resolveErr := ResolveExample(exactPath)
		require.NoError(t, resolveErr, "ResolveExample(%q) must remain accessible", exactPath)
		assert.Equal(t, exactPath, resolved)
	}
}

func TestCompanionFiles(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		exPath  string
		want    []string
		wantErr error
	}{
		{
			name:   "category-level multi-file template-render",
			exPath: "actions/template-render.yaml",
			want:   []string{"template-render/"},
		},
		{
			name:   "category-level standalone hello-world",
			exPath: "actions/hello-world.yaml",
		},
		{
			name:   "category-level standalone cel-basics",
			exPath: "resolvers/cel-basics.yaml",
		},
		{
			name:   "category-level ignores sibling filename in metadata description",
			exPath: "soldiff/solution-v1.yaml",
		},
		{
			name:   "category-level ignores sibling dir name in bundle.plugins and provider",
			exPath: "plugins/auto-fetch-solution.yaml",
		},
		{
			name:   "category-level ignores bare command word matching sibling dir",
			exPath: "plugins/strict-mode-solution.yaml",
		},
		{
			name:   "category-level ignores metadata and static literals matching sibling dir",
			exPath: "solutions/taskfile-discovery.yaml",
		},
		{
			name:   "root-level standalone resolver-demo",
			exPath: "resolver-demo.yaml",
		},
		{
			name:   "nested standalone render-config",
			exPath: "solutions/render-config/solution.yaml",
		},
		{
			name:   "nested ignores README.md",
			exPath: "solutions/scaffold-demo/solution.yaml",
		},
		{
			name:   "nested ignores unreferenced sibling solution",
			exPath: "solutions/state/solution.yaml",
		},
		{
			name:   "nested compose-demo includes referenced sibling files",
			exPath: "solutions/compose-demo/solution.yaml",
			want:   []string{"resolvers.yaml", "workflow.yaml"},
		},
		{
			name:   "nested template-mixed-tree includes referenced templates dir",
			exPath: "solutions/template-mixed-tree/solution.yaml",
			want:   []string{"templates/"},
		},
		{
			name:   "nested catalog bundling-example includes configs and templates dirs",
			exPath: "catalog/bundling-example/solution.yaml",
			want:   []string{"configs/", "templates/"},
		},
		{
			name:    "rejects path traversal",
			exPath:  "../etc/passwd",
			wantErr: ErrPathTraversal,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := CompanionFiles(tc.exPath)
			if tc.wantErr != nil {
				require.Error(t, err)
				assert.ErrorIs(t, err, tc.wantErr)
				return
			}
			require.NoError(t, err)
			if len(tc.want) == 0 {
				assert.Empty(t, got)
			} else {
				assert.Equal(t, tc.want, got)
			}
		})
	}
}

func TestCompanionFilesFromFS(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		fs      fstest.MapFS
		exPath  string
		want    []string
		wantErr error
	}{
		{
			name: "category-level references examples/ path in subdirectory",
			fs: fstest.MapFS{
				"actions/render.yaml": {Data: []byte(`apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: render
spec:
  resolvers:
    tpl:
      resolve:
        with:
          - provider: file
            inputs:
              operation: read
              path: examples/actions/render/config.tmpl
`)},
				"actions/render/config.tmpl": {Data: []byte("hello")},
			},
			exPath: "actions/render.yaml",
			want:   []string{"render/"},
		},
		{
			name: "category-level references relative subdirectory file",
			fs: fstest.MapFS{
				"actions/render.yaml": {Data: []byte(`apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: render
spec:
  resolvers:
    tpl:
      resolve:
        with:
          - provider: file
            inputs:
              operation: read
              path: render/config.tmpl
`)},
				"actions/render/config.tmpl": {Data: []byte("hello")},
			},
			exPath: "actions/render.yaml",
			want:   []string{"render/"},
		},
		{
			name: "category-level references compose sibling file",
			fs: fstest.MapFS{
				"actions/composed.yaml": {Data: []byte(`apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: composed
compose:
  - ./partials.yaml
`)},
				"actions/partials.yaml": {Data: []byte("spec: {}\n")},
			},
			exPath: "actions/composed.yaml",
			want:   []string{"partials.yaml"},
		},
		{
			name: "category-level references cross-category examples file",
			fs: fstest.MapFS{
				"actions/cross.yaml": {Data: []byte(`apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: cross
spec:
  resolvers:
    data:
      resolve:
        with:
          - provider: file
            inputs:
              operation: read
              path: examples/shared/data.json
`)},
				"shared/data.json": {Data: []byte("{}\n")},
			},
			exPath: "actions/cross.yaml",
			want:   []string{"shared/data.json"},
		},
		{
			name: "root-level ignores embed.go and command tokens matching category dirs",
			fs: fstest.MapFS{
				"embed.go": {Data: []byte("package examplefiles\n")},
				"demo.yaml": {Data: []byte(`apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: demo
  description: Mentions actions/ and embed.go in prose
spec:
  testing:
    cases:
      lint-clean:
        command: [lint]
      self-ref:
        command: [run, solution, -f, examples/demo.yaml]
`)},
				"lint/rule.yaml": {Data: []byte("kind: Solution\n")},
			},
			exPath: "demo.yaml",
		},
		{
			name: "self-reference in spec.testing does not treat entry file as companion",
			fs: fstest.MapFS{
				"actions/app.yaml": {Data: []byte(`apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: app
spec:
  testing:
    cases:
      run-it:
        command: [run, solution, -f, examples/actions/app.yaml]
`)},
			},
			exPath: "actions/app.yaml",
		},
		{
			name:    "rejects dot path",
			fs:      fstest.MapFS{"actions/app.yaml": {Data: []byte("kind: Solution\n")}},
			exPath:  ".",
			wantErr: fs.ErrNotExist,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := companionFilesFromFS(tc.fs, ".", tc.exPath)
			if tc.wantErr != nil {
				require.Error(t, err)
				assert.ErrorIs(t, err, tc.wantErr)
				return
			}
			require.NoError(t, err)
			if len(tc.want) == 0 {
				assert.Empty(t, got)
			} else {
				assert.Equal(t, tc.want, got)
			}
		})
	}
}
