// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package cache

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/plugin"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal/format"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func seedTestPlugin(t testing.TB, cacheDir, name, version string, content []byte) string {
	t.Helper()
	pc := plugin.NewCache(cacheDir)
	p, err := pc.Put(name, version, plugin.CurrentPlatform(), content)
	require.NoError(t, err)
	return p
}

func TestFormatBytes(t *testing.T) {
	t.Parallel()

	tests := []struct {
		bytes    int64
		expected string
	}{
		{0, "0 B"},
		{100, "100 B"},
		{1023, "1023 B"},
		{1024, "1.0 KB"},
		{1536, "1.5 KB"},
		{1048576, "1.0 MB"},
		{1073741824, "1.0 GB"},
	}

	for _, tt := range tests {
		t.Run(tt.expected, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.expected, format.Bytes(tt.bytes))
		})
	}
}

func TestClearDirectory_NonExistent(t *testing.T) {
	t.Parallel()

	missingDir := filepath.Join(t.TempDir(), "does-not-exist")
	files, bytes, err := ClearDirectory(missingDir, "")
	require.NoError(t, err)
	assert.Equal(t, int64(0), files)
	assert.Equal(t, int64(0), bytes)
}

func TestClearDirectory_EmptyDir(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	files, bytes, err := ClearDirectory(dir, "")
	require.NoError(t, err)
	assert.Equal(t, int64(0), files)
	assert.Equal(t, int64(0), bytes)
}

func TestClearDirectory_WithFiles(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "file1.txt"), []byte("hello"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "file2.txt"), []byte("world!"), 0o600))

	files, bytes, err := ClearDirectory(dir, "")
	require.NoError(t, err)
	assert.Equal(t, int64(2), files)
	assert.Equal(t, int64(11), bytes)

	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	assert.Empty(t, entries)
}

func TestClearDirectory_WithPattern(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "cache1.json"), []byte("data1"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "cache2.json"), []byte("data2"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "keep.txt"), []byte("keep"), 0o600))

	files, _, err := ClearDirectory(dir, "*.json")
	require.NoError(t, err)
	assert.Equal(t, int64(2), files)

	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	assert.Len(t, entries, 1)
	assert.Equal(t, "keep.txt", entries[0].Name())
}

func TestGetCacheInfo_NonExistent(t *testing.T) {
	t.Parallel()

	missingDir := filepath.Join(t.TempDir(), "does-not-exist")
	info := GetCacheInfo("Test", missingDir, "test cache")
	assert.Equal(t, "Test", info.Name)
	assert.Equal(t, missingDir, info.Path)
	assert.Equal(t, "test cache", info.Description)
	assert.Equal(t, int64(0), info.Size)
	assert.Equal(t, int64(0), info.FileCount)
	assert.Equal(t, "0 B", info.SizeHuman)
}

func TestGetCacheInfo_WithFiles(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "f1"), []byte("hello"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "f2"), []byte("world"), 0o600))

	info := GetCacheInfo("Test", dir, "test cache")
	assert.Equal(t, "Test", info.Name)
	assert.Equal(t, int64(10), info.Size)
	assert.Equal(t, int64(2), info.FileCount)
	assert.Equal(t, "10 B", info.SizeHuman)
}

func TestValidKinds(t *testing.T) {
	t.Parallel()

	assert.Contains(t, ValidKinds, "all")
	assert.Contains(t, ValidKinds, "http")
	assert.Contains(t, ValidKinds, "build")
	assert.Contains(t, ValidKinds, "plugins")
	assert.Contains(t, ValidKinds, "fingerprints")
	assert.NotContains(t, ValidKinds, "artifact")
	assert.Len(t, ValidKinds, 5)
}

func TestParseKind(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		input   string
		want    Kind
		wantErr bool
	}{
		{name: "empty defaults to all", input: "", want: KindAll},
		{name: "all", input: "all", want: KindAll},
		{name: "http uppercase", input: "HTTP", want: KindHTTP},
		{name: "build trimmed", input: "  build ", want: KindBuild},
		{name: "plugins", input: "plugins", want: KindPlugins},
		{name: "fingerprints", input: "fingerprints", want: KindFingerprints},
		{name: "removed artifact kind rejected", input: "artifact", wantErr: true},
		{name: "unknown kind rejected", input: "unknown", wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := ParseKind(tt.input)
			if tt.wantErr {
				require.Error(t, err)
				assert.Contains(t, err.Error(), "valid kinds: all, http, build, plugins, fingerprints")
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestCollectInfoFor(t *testing.T) {
	cacheHome := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", cacheHome)

	seedTestPlugin(t, settings.PluginCacheDirFor("mycli"), "aws-provider", "1.0.0", []byte("plugin-bin"))

	infos := CollectInfoFor("mycli")
	require.Len(t, infos, 4)

	assert.Equal(t, "HTTP Cache", infos[0].Name)
	assert.Equal(t, filepath.Join(cacheHome, "mycli", "http-cache"), infos[0].Path)

	assert.Equal(t, "Build Cache", infos[1].Name)
	assert.Equal(t, filepath.Join(cacheHome, "mycli", "build-cache"), infos[1].Path)

	assert.Equal(t, "Plugin Cache", infos[2].Name)
	assert.Equal(t, filepath.Join(cacheHome, "mycli", "plugins"), infos[2].Path)

	assert.Equal(t, "Fingerprint Cache", infos[3].Name)
	assert.Equal(t, filepath.Join(cacheHome, "mycli", "fingerprints"), infos[3].Path)
	assert.Equal(t, "Downloaded provider and auth-handler plugins", infos[2].Description)
	assert.Equal(t, int64(1), infos[2].FileCount)
	assert.Equal(t, int64(len("plugin-bin")), infos[2].Size)
}

func TestClearPlugins(t *testing.T) {
	t.Parallel()

	t.Run("missing directory is a no-op", func(t *testing.T) {
		t.Parallel()
		files, bytes, skipped, err := ClearPlugins(filepath.Join(t.TempDir(), "missing"), "")
		require.NoError(t, err)
		assert.Zero(t, files)
		assert.Zero(t, bytes)
		assert.Empty(t, skipped)
	})

	t.Run("clears all cached plugins", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		seedTestPlugin(t, dir, "aws-provider", "1.0.0", []byte("aws-v1"))
		seedTestPlugin(t, dir, "aws-provider", "2.0.0", []byte("aws-v2"))
		seedTestPlugin(t, dir, "github", "0.5.0", []byte("gh-v05"))

		files, bytes, skipped, err := ClearPlugins(dir, "")
		require.NoError(t, err)
		assert.Equal(t, int64(3), files)
		assert.Equal(t, int64(len("aws-v1")+len("aws-v2")+len("gh-v05")), bytes)
		assert.Empty(t, skipped)

		remaining, err := plugin.NewCache(dir).List()
		require.NoError(t, err)
		assert.Empty(t, remaining)
	})

	t.Run("glob pattern evicts only matching plugins", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		_, err := plugin.NewCache(dir).Put("aws-provider", "1.0.0", plugin.CurrentPlatform(), []byte("aws1"), plugin.WithRegistryHash("a1b2c3d4e5f67890"))
		require.NoError(t, err)
		seedTestPlugin(t, dir, "azure-provider", "1.2.0", []byte("az12"))
		seedTestPlugin(t, dir, "github", "2.0.0", []byte("gh20"))

		files, bytes, skipped, err := ClearPlugins(dir, "*-provider")
		require.NoError(t, err)
		assert.Equal(t, int64(2), files)
		assert.Equal(t, int64(len("aws1")+len("az12")), bytes)
		assert.Empty(t, skipped)
		assert.NoDirExists(t, filepath.Join(dir, "aws-provider"), "empty registry-hash and plugin directories should be cleaned up")

		remaining, err := plugin.NewCache(dir).List()
		require.NoError(t, err)
		require.Len(t, remaining, 1)
		assert.Equal(t, "github", remaining[0].Name)
	})

	t.Run("non-matching glob pattern leaves all plugins untouched", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		seedTestPlugin(t, dir, "github", "1.0.0", []byte("gh1"))
		seedTestPlugin(t, dir, "github", "2.0.0", []byte("gh2"))

		files, bytes, skipped, err := ClearPlugins(dir, "nonexistent-*")
		require.NoError(t, err)
		assert.Zero(t, files)
		assert.Zero(t, bytes)
		assert.Empty(t, skipped)

		remaining, err := plugin.NewCache(dir).List()
		require.NoError(t, err)
		assert.Len(t, remaining, 2, "unmatched glob must not prune older versions of unrelated plugins")
	})
}

func TestClearByKind(t *testing.T) {
	cacheHome := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", cacheHome)

	httpDir := settings.HTTPCacheDirFor("mycli")
	buildDir := settings.BuildCacheDirFor("mycli")
	pluginDir := settings.PluginCacheDirFor("mycli")
	fpDir := settings.FingerprintCacheDirFor("mycli")
	schemaDir := filepath.Join(settings.CacheDirFor("mycli"), "provider-schemas")
	legacyArtifactDir := filepath.Join(settings.CacheDirFor("mycli"), "artifact")

	require.NoError(t, os.MkdirAll(httpDir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(httpDir, "resp1"), []byte("http"), 0o600))
	require.NoError(t, os.MkdirAll(buildDir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(buildDir, "fp1"), []byte("build"), 0o600))
	require.NoError(t, os.MkdirAll(fpDir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(fpDir, "actfp.json"), []byte("actfp"), 0o600))
	require.NoError(t, os.MkdirAll(schemaDir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(schemaDir, "aws.json"), []byte("schema"), 0o600))
	require.NoError(t, os.MkdirAll(legacyArtifactDir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(legacyArtifactDir, "old"), []byte("legacy"), 0o600))
	seedTestPlugin(t, pluginDir, "exec", "1.0.0", []byte("plugin"))

	// Clear only fingerprints first; HTTP, build, plugin, and schema caches stay intact.
	outFP, err := ClearByKind(KindFingerprints, "mycli", "")
	require.NoError(t, err)
	assert.Equal(t, int64(1), outFP.RemovedFiles)
	assert.Equal(t, "fingerprints", outFP.Kind)
	assert.NoFileExists(t, filepath.Join(fpDir, "actfp.json"))
	assert.FileExists(t, filepath.Join(httpDir, "resp1"))
	assert.FileExists(t, filepath.Join(buildDir, "fp1"))

	// Clear only plugins first; HTTP, build, and schema caches stay intact.
	outPlugins, err := ClearByKind(KindPlugins, "mycli", "")
	require.NoError(t, err)
	assert.Equal(t, int64(1), outPlugins.RemovedFiles)
	assert.Equal(t, "plugins", outPlugins.Kind)
	assert.FileExists(t, filepath.Join(httpDir, "resp1"))
	assert.FileExists(t, filepath.Join(buildDir, "fp1"))
	assert.FileExists(t, filepath.Join(schemaDir, "aws.json"))

	// Pattern-scoped KindAll removes matching non-plugin files and matching plugins only.
	seedTestPlugin(t, pluginDir, "aws", "1.0.0", []byte("awsbin"))
	seedTestPlugin(t, pluginDir, "exec", "1.0.0", []byte("plugin"))
	outPattern, err := ClearByKind(KindAll, "mycli", "aws*")
	require.NoError(t, err)
	assert.Equal(t, int64(2), outPattern.RemovedFiles)
	assert.NoFileExists(t, filepath.Join(schemaDir, "aws.json"))
	assert.FileExists(t, filepath.Join(legacyArtifactDir, "old"))

	// Clear all removes HTTP, build, remaining schema/legacy entries, and plugins.
	outAll, err := ClearByKind(KindAll, "mycli", "")
	require.NoError(t, err)
	assert.Equal(t, int64(4), outAll.RemovedFiles)
	assert.Equal(t, int64(len("http")+len("build")+len("legacy")+len("plugin")), outAll.RemovedBytes)
	assert.NoDirExists(t, legacyArtifactDir)
	schemaEntries, err := os.ReadDir(schemaDir)
	require.NoError(t, err)
	assert.Empty(t, schemaEntries)

	// Invalid kind returns an error.
	_, err = ClearByKind(Kind("artifact"), "mycli", "")
	require.Error(t, err)
}

func TestClearByKind_DottedBinaryNameNamespaceIsolation(t *testing.T) {
	cacheHome := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", cacheHome)

	// Simulate root.go normalizing "mycli.tools.exe" -> "mycli.tools", then
	// passing that normalized BinaryName into ClearByKind(KindAll, ...).
	normalizedDotted := settings.SanitizeBinaryName("mycli.tools.exe")
	require.Equal(t, "mycli.tools", normalizedDotted)

	dottedSchemaDir := filepath.Join(settings.CacheDirFor(normalizedDotted), "provider-schemas")
	siblingHTTPDir := settings.HTTPCacheDirFor("mycli")
	siblingSchemaDir := filepath.Join(settings.CacheDirFor("mycli"), "provider-schemas")

	require.NoError(t, os.MkdirAll(dottedSchemaDir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(dottedSchemaDir, "aws.json"), []byte("dotted-schema"), 0o600))
	seedTestPlugin(t, settings.PluginCacheDirFor(normalizedDotted), "aws", "1.0.0", []byte("dotted-plugin"))

	require.NoError(t, os.MkdirAll(siblingHTTPDir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(siblingHTTPDir, "keep-http"), []byte("sibling-http"), 0o600))
	require.NoError(t, os.MkdirAll(siblingSchemaDir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(siblingSchemaDir, "keep-schema.json"), []byte("sibling-schema"), 0o600))

	out, err := ClearByKind(KindAll, normalizedDotted, "")
	require.NoError(t, err)
	assert.Equal(t, int64(2), out.RemovedFiles)

	// Dotted binary's provider-schemas and plugins are cleared.
	assert.NoFileExists(t, filepath.Join(dottedSchemaDir, "aws.json"))
	dottedRemaining, err := plugin.NewCache(settings.PluginCacheDirFor(normalizedDotted)).List()
	require.NoError(t, err)
	assert.Empty(t, dottedRemaining)

	// Sibling "mycli" namespace remains completely untouched.
	assert.FileExists(t, filepath.Join(siblingHTTPDir, "keep-http"))
	assert.FileExists(t, filepath.Join(siblingSchemaDir, "keep-schema.json"))
}

func TestClearDirectory_PreservesHeldLockSidecarInode(t *testing.T) {
	t.Parallel()

	fpDir := t.TempDir()
	dataPath := filepath.Join(fpDir, "abc123.json")
	lockPath := filepath.Join(fpDir, ".abc123.json.lock")

	require.NoError(t, os.WriteFile(dataPath, []byte(`{"schemaVersion":1}`), 0o600))
	lockHandle, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600) //nolint:gosec // test-controlled temp path
	require.NoError(t, err)
	defer func() { _ = lockHandle.Close() }()

	beforeStat, err := lockHandle.Stat()
	require.NoError(t, err)

	removedFiles, removedBytes, err := ClearDirectory(fpDir, "")
	require.NoError(t, err)
	assert.Equal(t, int64(1), removedFiles, "only cached data files are removed and counted")
	assert.Equal(t, int64(len(`{"schemaVersion":1}`)), removedBytes)
	assert.NoFileExists(t, dataPath)

	afterStat, err := os.Stat(lockPath)
	require.NoError(t, err, "lock sidecar must remain on disk during unpatterned clear")
	assert.True(t, os.SameFile(beforeStat, afterStat), "lock sidecar inode must remain identical so held advisory locks stay exclusive")
}

func BenchmarkClearPlugins(b *testing.B) {
	dir := b.TempDir()
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		_, _, _, _ = ClearPlugins(dir, "")
	}
}
