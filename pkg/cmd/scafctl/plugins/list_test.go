// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package plugins

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/oakwood-commons/kvx/pkg/core"
	"github.com/oakwood-commons/kvx/pkg/tui"
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/plugin"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/kvx"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestFormatBytes(t *testing.T) {
	tests := []struct {
		name string
		b    int64
		want string
	}{
		{"zero", 0, "0 B"},
		{"bytes", 512, "512 B"},
		{"kilobytes", 1536, "1.5 KB"},
		{"megabytes", 16792576, "16.0 MB"},
		{"gigabytes", 2147483648, "2.0 GB"},
		{"exact_1MB", 1048576, "1.0 MB"},
		{"exact_1KB", 1024, "1.0 KB"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := formatBytes(tt.b)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestPluginListColumnHints_PathHidden(t *testing.T) {
	hint, ok := pluginListColumnHints["path"]
	assert.True(t, ok, "path column hint should exist")
	assert.True(t, hint.Hidden, "path should be hidden in table view")
}

func TestPluginListColumnHints_SizeHidden(t *testing.T) {
	hint, ok := pluginListColumnHints["size"]
	assert.True(t, ok, "size column hint should exist")
	assert.True(t, hint.Hidden, "size (raw bytes) should be hidden in table view")
}

func TestPluginListColumnHints_RegistryHashHidden(t *testing.T) {
	hint, ok := pluginListColumnHints["registryHash"]
	assert.True(t, ok, "registryHash column hint should exist")
	assert.True(t, hint.Hidden, "registryHash should be hidden in table view")
}

func TestPluginListColumnHints_NameVisible(t *testing.T) {
	hint, ok := pluginListColumnHints["name"]
	assert.True(t, ok, "name column hint should exist")
	assert.False(t, hint.Hidden, "name should be visible")
	assert.False(t, hint.Flex, "name column should not stretch with Flex across wide terminals")
	assert.Equal(t, 40, hint.MaxWidth, "name column should allow compact names up to 40 chars")

	assert.False(t, updateColumnHints["name"].Flex, "update name column should not stretch with Flex")
	assert.Equal(t, 40, updateColumnHints["name"].MaxWidth)
	assert.False(t, pruneColumnHints["name"].Flex, "prune name column should not stretch with Flex")
	assert.Equal(t, 40, pruneColumnHints["name"].MaxWidth)

	rows := []pluginListItem{
		{
			Name:      "kubernetes-deployment-provider",
			Kind:      "provider",
			Version:   "1.2.3",
			Platform:  "darwin/arm64",
			Size:      16792576,
			SizeHuman: "16.0 MB",
			Path:      "/cache/plugins/provider-kubernetes-deployment-provider",
		},
	}
	var out strings.Builder
	err := kvx.View(rows,
		kvx.WithIO(strings.NewReader(""), &out),
		kvx.WithNoColor(true),
		kvx.WithDimensions(100, 24),
		kvx.WithDisplaySchemaJSON(pluginsListSchemaJSON),
		kvx.WithColumnHints(pluginListColumnHints),
		kvx.WithColumnOrder([]string{"name", "kind", "version", "platform", "sizeHuman"}),
	)
	require.NoError(t, err)
	rendered := out.String()
	assert.Contains(t, rendered, "kubernetes-deployment-provider")
	assert.NotContains(t, rendered, "SIZE", "headers must use consistent Title Case")
	hasHeaderRow := false
	for line := range strings.SplitSeq(rendered, "\n") {
		if strings.Contains(line, "Name") && strings.Contains(line, "Size") {
			hasHeaderRow = true
			break
		}
	}
	assert.True(t, hasHeaderRow, "plugins list must render columnar header row at 100 columns:\n%s", rendered)
}

func TestRunList_EmptyCache_EmitsEmptyJSON(t *testing.T) {
	t.Parallel()

	ioStreams, outBuf, _ := terminal.NewTestIOStreams()
	cliParams := settings.NewCliParams()
	w := writer.New(ioStreams, cliParams)
	ctx := writer.WithWriter(t.Context(), w)

	outputOpts := kvx.NewOutputOptions(ioStreams)
	outputOpts.Format = "json"

	opts := &ListOptions{
		BinaryName: "scafctl",
		CacheDir:   t.TempDir(),
	}

	err := runList(ctx, opts, outputOpts)
	require.NoError(t, err)
	// The empty-cache message goes to stderr via PlainStderrf;
	// structured output on stdout must include a valid empty JSON array.
	assert.Contains(t, outBuf.String(), "[]")
}

func TestRunList_EmptyCache_DefaultsBinaryName(t *testing.T) {
	t.Parallel()

	ioStreams, _, _ := terminal.NewTestIOStreams()
	cliParams := settings.NewCliParams()
	w := writer.New(ioStreams, cliParams)
	ctx := writer.WithWriter(t.Context(), w)

	outputOpts := kvx.NewOutputOptions(ioStreams)
	outputOpts.Format = "json"

	// CacheDir is set to a known-empty temp dir to keep the test hermetic.
	// BinaryName is left empty to exercise the defaulting logic.
	opts := &ListOptions{
		BinaryName: "",
		CacheDir:   t.TempDir(),
	}

	err := runList(ctx, opts, outputOpts)
	require.NoError(t, err)
	// BinaryName should have defaulted to settings.CliBinaryName.
	assert.Equal(t, settings.CliBinaryName, opts.BinaryName)
}

func TestRunList_PopulatedCache_ReturnsItems(t *testing.T) {
	t.Parallel()

	ioStreams, outBuf, _ := terminal.NewTestIOStreams()
	cliParams := settings.NewCliParams()
	w := writer.New(ioStreams, cliParams)
	ctx := writer.WithWriter(t.Context(), w)

	outputOpts := kvx.NewOutputOptions(ioStreams)
	outputOpts.Format = "json"

	// Seed the cache directory with a plugin binary.
	cacheDir := t.TempDir()
	platform := runtime.GOOS + "-" + runtime.GOARCH
	pluginDir := filepath.Join(cacheDir, "test-plugin", "1.2.3", platform)
	require.NoError(t, os.MkdirAll(pluginDir, 0o755))
	binName := "test-plugin"
	if runtime.GOOS == "windows" {
		binName += ".exe"
	}
	require.NoError(t, os.WriteFile(filepath.Join(pluginDir, binName), []byte("binary"), 0o755))

	opts := &ListOptions{
		BinaryName: "scafctl",
		CacheDir:   cacheDir,
	}

	err := runList(ctx, opts, outputOpts)
	require.NoError(t, err)

	out := outBuf.String()
	assert.Contains(t, out, "test-plugin")
	assert.Contains(t, out, "1.2.3")
	assert.Contains(t, out, "sizeHuman")
}

func TestRunList_MultipleVersions_DedupesToLatestByDefault(t *testing.T) {
	t.Parallel()

	ioStreams, outBuf, _ := terminal.NewTestIOStreams()
	cliParams := settings.NewCliParams()
	w := writer.New(ioStreams, cliParams)
	ctx := writer.WithWriter(t.Context(), w)

	outputOpts := kvx.NewOutputOptions(ioStreams)
	outputOpts.Format = "json"

	cacheDir := t.TempDir()
	platform := runtime.GOOS + "-" + runtime.GOARCH
	binName := "test-plugin"
	if runtime.GOOS == "windows" {
		binName += ".exe"
	}
	for _, version := range []string{"0.1.1", "0.2.0", "0.9.0", "0.10.0"} {
		pluginDir := filepath.Join(cacheDir, "test-plugin", version, platform)
		require.NoError(t, os.MkdirAll(pluginDir, 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(pluginDir, binName), []byte("binary"), 0o755))
	}

	opts := &ListOptions{
		BinaryName: "scafctl",
		CacheDir:   cacheDir,
	}

	err := runList(ctx, opts, outputOpts)
	require.NoError(t, err)

	var items []pluginListItem
	require.NoError(t, json.Unmarshal(outBuf.Bytes(), &items))
	require.Len(t, items, 1, "expected only the latest version to be returned by default")
	assert.Equal(t, "0.10.0", items[0].Version, "0.10.0 should sort above 0.9.0 via semver comparison")
}

func TestRunList_AllVersionsFlag_ShowsEveryCachedVersion(t *testing.T) {
	t.Parallel()

	ioStreams, outBuf, _ := terminal.NewTestIOStreams()
	cliParams := settings.NewCliParams()
	w := writer.New(ioStreams, cliParams)
	ctx := writer.WithWriter(t.Context(), w)

	outputOpts := kvx.NewOutputOptions(ioStreams)
	outputOpts.Format = "json"

	cacheDir := t.TempDir()
	platform := runtime.GOOS + "-" + runtime.GOARCH
	binName := "test-plugin"
	if runtime.GOOS == "windows" {
		binName += ".exe"
	}
	for _, version := range []string{"0.1.1", "0.2.0"} {
		pluginDir := filepath.Join(cacheDir, "test-plugin", version, platform)
		require.NoError(t, os.MkdirAll(pluginDir, 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(pluginDir, binName), []byte("binary"), 0o755))
	}

	opts := &ListOptions{
		BinaryName:  "scafctl",
		CacheDir:    cacheDir,
		AllVersions: true,
	}

	err := runList(ctx, opts, outputOpts)
	require.NoError(t, err)

	var items []pluginListItem
	require.NoError(t, json.Unmarshal(outBuf.Bytes(), &items))
	require.Len(t, items, 2, "--all-versions should show every cached version")
}

func TestRunList_MixedSemverAndNonSemverVersions_PicksLatestSemver(t *testing.T) {
	t.Parallel()

	ioStreams, outBuf, _ := terminal.NewTestIOStreams()
	cliParams := settings.NewCliParams()
	w := writer.New(ioStreams, cliParams)
	ctx := writer.WithWriter(t.Context(), w)

	outputOpts := kvx.NewOutputOptions(ioStreams)
	outputOpts.Format = "json"

	cacheDir := t.TempDir()
	platform := runtime.GOOS + "-" + runtime.GOARCH
	binName := "test-plugin"
	if runtime.GOOS == "windows" {
		binName += ".exe"
	}
	// "zzz-not-a-version" sorts lexically above any of the valid semver
	// strings but must never be picked as "latest" since it's not a valid
	// semver version -- a valid semver version always wins.
	for _, version := range []string{"1.0.0", "9.0.0", "zzz-not-a-version"} {
		pluginDir := filepath.Join(cacheDir, "test-plugin", version, platform)
		require.NoError(t, os.MkdirAll(pluginDir, 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(pluginDir, binName), []byte("binary"), 0o755))
	}

	opts := &ListOptions{
		BinaryName: "scafctl",
		CacheDir:   cacheDir,
	}

	err := runList(ctx, opts, outputOpts)
	require.NoError(t, err)

	var items []pluginListItem
	require.NoError(t, json.Unmarshal(outBuf.Bytes(), &items))
	require.Len(t, items, 1, "expected only the latest version to be returned by default")
	assert.Equal(t, "9.0.0", items[0].Version, "valid semver must win over a lexically-larger non-semver string")
}

func TestRunList_SameVersionDifferentPlatforms_BothRetained(t *testing.T) {
	t.Parallel()

	ioStreams, outBuf, _ := terminal.NewTestIOStreams()
	cliParams := settings.NewCliParams()
	w := writer.New(ioStreams, cliParams)
	ctx := writer.WithWriter(t.Context(), w)

	outputOpts := kvx.NewOutputOptions(ioStreams)
	outputOpts.Format = "json"

	cacheDir := t.TempDir()
	binName := "test-plugin"

	for _, platform := range []string{"linux-amd64", "darwin-arm64"} {
		pluginDir := filepath.Join(cacheDir, "test-plugin", "1.0.0", platform)
		require.NoError(t, os.MkdirAll(pluginDir, 0o755))
		bin := binName
		if strings.HasPrefix(platform, "windows") {
			bin += ".exe"
		}
		require.NoError(t, os.WriteFile(filepath.Join(pluginDir, bin), []byte("binary"), 0o755))
	}

	opts := &ListOptions{
		BinaryName: "scafctl",
		CacheDir:   cacheDir,
	}

	err := runList(ctx, opts, outputOpts)
	require.NoError(t, err)

	var items []pluginListItem
	require.NoError(t, json.Unmarshal(outBuf.Bytes(), &items))
	require.Len(t, items, 2, "the name+platform dedupe key must retain both platforms of the same version")
}

func TestCommandList_AllVersionsAndAllFlags(t *testing.T) {
	t.Parallel()

	ioStreams, _, _ := terminal.NewTestIOStreams()
	cliParams := settings.NewCliParams()
	cmd := CommandList(cliParams, ioStreams, "scafctl")

	f := cmd.Flags().Lookup("all-versions")
	require.NotNil(t, f, "all-versions flag should exist")
	assert.Equal(t, "false", f.DefValue)

	all := cmd.Flags().Lookup("all")
	require.NotNil(t, all, "all flag should exist as an alias for all-versions")
	assert.Equal(t, "false", all.DefValue)
}

func TestCommandList_AllFlag_IsAliasForAllVersions(t *testing.T) {
	t.Parallel()

	ioStreams, _, _ := terminal.NewTestIOStreams()
	cliParams := settings.NewCliParams()
	cmd := CommandList(cliParams, ioStreams, "scafctl")

	require.NoError(t, cmd.Flags().Set("all", "true"))

	f := cmd.Flags().Lookup("all-versions")
	require.NotNil(t, f)
	assert.Equal(t, "true", f.Value.String(), "--all should also flip --all-versions since they share the same backing variable")
}

func TestCommandList_LongReferencesPackagePlugin(t *testing.T) {
	t.Parallel()

	ioStreams, _, _ := terminal.NewTestIOStreams()
	cliParams := settings.NewCliParams()
	cliParams.BinaryName = "mycli"
	cmd := CommandList(cliParams, ioStreams, "mycli")

	assert.Contains(t, cmd.Long, "'mycli package plugin'")
	assert.NotContains(t, cmd.Long, "build plugin")
}

func TestRunList_NoWriterInContext_ReturnsError(t *testing.T) {
	t.Parallel()

	ioStreams, _, _ := terminal.NewTestIOStreams()
	outputOpts := kvx.NewOutputOptions(ioStreams)
	ctx := t.Context() // no writer

	opts := &ListOptions{
		BinaryName: "scafctl",
		CacheDir:   t.TempDir(),
	}

	err := runList(ctx, opts, outputOpts)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "writer not initialized")
}

func TestRunList_InvalidCacheDir_ReturnsError(t *testing.T) {
	t.Parallel()

	ioStreams, _, _ := terminal.NewTestIOStreams()
	cliParams := settings.NewCliParams()
	w := writer.New(ioStreams, cliParams)
	ctx := writer.WithWriter(t.Context(), w)

	outputOpts := kvx.NewOutputOptions(ioStreams)
	outputOpts.Format = "json"

	// Use a file (not directory) as the cache dir to trigger an error from List().
	tmpFile := filepath.Join(t.TempDir(), "not-a-dir")
	require.NoError(t, os.WriteFile(tmpFile, []byte("x"), 0o644))

	opts := &ListOptions{
		BinaryName: "scafctl",
		CacheDir:   tmpFile,
	}

	err := runList(ctx, opts, outputOpts)
	require.Error(t, err)
}

func TestRunList_AuthHandlerNormalizedAndKindFilter(t *testing.T) {
	t.Parallel()

	cacheDir := t.TempDir()
	cache := plugin.NewCache(cacheDir)
	plat := plugin.CurrentPlatform()

	for _, entry := range []struct {
		cacheKey string
		ver      string
	}{
		{"github", "0.5.0"},
		{"auth-handler-github", "0.4.0"},
		{"auth-handler-entra", "0.3.1"},
	} {
		_, err := cache.Put(entry.cacheKey, entry.ver, plat, []byte("binary"))
		require.NoError(t, err)
	}

	runWithKind := func(kind string) ([]pluginListItem, error) {
		ioStreams, outBuf, _ := terminal.NewTestIOStreams()
		cliParams := settings.NewCliParams()
		w := writer.New(ioStreams, cliParams)
		ctx := writer.WithWriter(t.Context(), w)
		outputOpts := kvx.NewOutputOptions(ioStreams)
		outputOpts.Format = "json"
		err := runList(ctx, &ListOptions{
			BinaryName: "mycli",
			CacheDir:   cacheDir,
			Kind:       kind,
		}, outputOpts)
		if err != nil {
			return nil, err
		}
		var items []pluginListItem
		require.NoError(t, json.Unmarshal(outBuf.Bytes(), &items))
		return items, nil
	}

	allItems, err := runWithKind("")
	require.NoError(t, err)
	require.Len(t, allItems, 3)
	assert.Equal(t, "entra", allItems[0].Name)
	assert.Equal(t, "auth-handler", allItems[0].Kind)
	assert.Equal(t, "github", allItems[1].Name)
	assert.Equal(t, "auth-handler", allItems[1].Kind)
	assert.Equal(t, "0.4.0", allItems[1].Version)
	assert.Equal(t, "github", allItems[2].Name)
	assert.Equal(t, "provider", allItems[2].Kind)
	assert.Equal(t, "0.5.0", allItems[2].Version)

	authItems, err := runWithKind("auth-handler")
	require.NoError(t, err)
	require.Len(t, authItems, 2)
	assert.Equal(t, "entra", authItems[0].Name)
	assert.Equal(t, "github", authItems[1].Name)

	provItems, err := runWithKind("provider")
	require.NoError(t, err)
	require.Len(t, provItems, 1)
	assert.Equal(t, "github", provItems[0].Name)
	assert.Equal(t, "provider", provItems[0].Kind)

	_, err = runWithKind("invalid-kind")
	require.Error(t, err)
	assert.Equal(t, exitcode.InvalidInput, exitcode.GetCode(err))
}

func TestRunList_EmptyHumanVsStructured(t *testing.T) {
	t.Parallel()
	emptyCache := t.TempDir()

	// Human output writes EmptyState to stderr and leaves stdout empty.
	ioHuman, outHuman, errHuman := terminal.NewTestIOStreams()
	wHuman := writer.New(ioHuman, settings.NewCliParams())
	ctxHuman := writer.WithWriter(t.Context(), wHuman)
	optsHuman := kvx.NewOutputOptions(ioHuman)
	require.NoError(t, runList(ctxHuman, &ListOptions{BinaryName: "mycli", CacheDir: emptyCache}, optsHuman))
	assert.Empty(t, outHuman.String())
	assert.Contains(t, errHuman.String(), "No plugins cached. Use 'mycli plugins install' to fetch plugins.")

	// Structured JSON output emits [] on stdout and zero stderr noise.
	ioJSON, outJSON, errJSON := terminal.NewTestIOStreams()
	wJSON := writer.New(ioJSON, settings.NewCliParams())
	ctxJSON := writer.WithWriter(t.Context(), wJSON)
	optsJSON := kvx.NewOutputOptions(ioJSON)
	optsJSON.Format = "json"
	require.NoError(t, runList(ctxJSON, &ListOptions{BinaryName: "mycli", CacheDir: emptyCache}, optsJSON))
	assert.Equal(t, "[]\n", outJSON.String())
	assert.Empty(t, errJSON.String())
}

func TestPluginsListDisplaySchema_ParsesAndRendersSnapshot(t *testing.T) {
	t.Parallel()

	schemaBytes := ListDisplaySchemaJSON()
	require.True(t, json.Valid(schemaBytes))

	hints, ds, err := tui.ParseSchemaWithDisplay(schemaBytes)
	require.NoError(t, err)
	require.NotNil(t, hints)
	require.NotNil(t, ds)
	assert.Equal(t, "name", ds.List.TitleField)
	assert.Equal(t, tui.SplitPreviewAuto, ds.List.SplitPreview)
	assert.Equal(t, "Registry Hash", hints["registryHash"].DisplayName)
	assert.Equal(t, "bytes", hints["size"].Format)

	items := []pluginListItem{
		{Name: "entra", Kind: "auth-handler", Version: "0.4.0", Platform: "darwin/arm64", Size: 4096, SizeHuman: "4.0 KB", Path: "/cache/plugins/auth-handler-entra"},
		{Name: "github", Kind: "provider", Version: "0.5.0", Platform: "darwin/arm64", Size: 8192, SizeHuman: "8.0 KB", Path: "/cache/plugins/github", RegistryHash: "0123456789abcdef"},
	}
	root, err := core.LoadObject(items)
	require.NoError(t, err)

	snapshot := tui.RenderSnapshot(root, tui.Config{
		AppName:       "mycli plugins list",
		Width:         110,
		Height:        24,
		NoColor:       true,
		DisplaySchema: ds,
	})
	assert.Contains(t, snapshot, "entra")
	assert.Contains(t, snapshot, "auth-handler")
	assert.Contains(t, snapshot, "github")

	rootItems, ok := root.([]any)
	require.True(t, ok)
	require.Len(t, rootItems, 2)

	flatDetail := tui.RenderDetailView(rootItems[0], tui.DetailViewOptions{
		Width:   100,
		Height:  30,
		Schema:  ds,
		NoColor: true,
	})
	assert.Contains(t, flatDetail, "auth-handler")
	assert.Contains(t, flatDetail, "Binary")
	assert.Contains(t, flatDetail, "/cache/plugins/auth-handler-entra")
	assert.NotContains(t, flatDetail, "Registry Hash")
	assert.NotContains(t, flatDetail, "<nil>")

	hashDetail := tui.RenderDetailView(rootItems[1], tui.DetailViewOptions{
		Width:   100,
		Height:  30,
		Schema:  ds,
		NoColor: true,
	})
	assert.Contains(t, hashDetail, "provider")
	assert.Contains(t, hashDetail, "Binary")
	assert.Contains(t, hashDetail, "Registry Hash")
	assert.Contains(t, hashDetail, "8.2 KB")
	assert.Contains(t, hashDetail, "0123456789abcdef")

	// Verify interactive snapshots render cleanly across narrow, standard, and wide resize dimensions,
	// and that table-only Hidden hints (path, registryHash) stay visible in the detail pane.
	for _, dims := range [][2]int{{60, 20}, {80, 24}, {120, 30}} {
		resized, snapErr := kvx.Snapshot(items,
			kvx.WithNoColor(true),
			kvx.WithDimensions(dims[0], dims[1]),
			kvx.WithDisplaySchemaJSON(pluginsListSchemaJSON),
			kvx.WithColumnHints(pluginListColumnHints),
			kvx.WithAppName("scafctl plugins list"),
		)
		require.NoError(t, snapErr, "dims=%dx%d", dims[0], dims[1])
		assert.Contains(t, resized, "entra", "dims=%dx%d", dims[0], dims[1])
		assert.Contains(t, resized, "github", "dims=%dx%d", dims[0], dims[1])
		if dims[0] >= 120 {
			assert.Contains(t, resized, "Binary", "split detail pane must retain Binary section despite table-only Hidden hints")
			assert.Contains(t, resized, "/cache/plugins/auth-handler-entra", "split detail pane must show plugin path")
		}
	}
}

func TestRunList_RegistryHash_JSONTableAndAllVersions(t *testing.T) {
	t.Parallel()

	cacheDir := t.TempDir()
	cache := plugin.NewCache(cacheDir)
	plat := plugin.CurrentPlatform()

	_, err := cache.Put("shared-prov", "1.0.0", plat, []byte("bin-z"), plugin.WithRegistryHash("fedcba9876543210"))
	require.NoError(t, err)
	_, err = cache.Put("shared-prov", "1.0.0", plat, []byte("bin-a"), plugin.WithRegistryHash("0123456789abcdef"))
	require.NoError(t, err)
	_, err = cache.Put("flat-prov", "1.0.0", plat, []byte("bin-flat"))
	require.NoError(t, err)

	execCmd := func(args ...string) string {
		ioStreams, outBuf, _ := terminal.NewTestIOStreams()
		cliParams := settings.NewCliParams()
		cliParams.NoColor = true
		w := writer.New(ioStreams, cliParams)
		ctx := writer.WithWriter(t.Context(), w)
		cmd := CommandList(cliParams, ioStreams, "scafctl/plugins")
		cmd.SetContext(ctx)
		cmd.SetArgs(args)
		require.NoError(t, cmd.Execute())
		return outBuf.String()
	}

	jsonOut := execCmd("--cache-dir", cacheDir, "--all-versions", "-o", "json")
	var items []pluginListItem
	require.NoError(t, json.Unmarshal([]byte(jsonOut), &items))
	require.Len(t, items, 3)

	assert.Equal(t, "flat-prov", items[0].Name)
	assert.Empty(t, items[0].RegistryHash)
	assert.Equal(t, "shared-prov", items[1].Name)
	assert.Equal(t, "0123456789abcdef", items[1].RegistryHash)
	assert.Equal(t, "shared-prov", items[2].Name)
	assert.Equal(t, "fedcba9876543210", items[2].RegistryHash)

	var rawMaps []map[string]any
	require.NoError(t, json.Unmarshal([]byte(jsonOut), &rawMaps))
	require.Len(t, rawMaps, 3)
	_, flatHasHash := rawMaps[0]["registryHash"]
	assert.False(t, flatHasHash, "flat layout entry should omit empty registryHash in JSON")
	assert.Equal(t, "0123456789abcdef", rawMaps[1]["registryHash"])
	assert.Equal(t, "fedcba9876543210", rawMaps[2]["registryHash"])

	filteredOut := execCmd("--cache-dir", cacheDir, "--all-versions", "-o", "json", "-w", `has(_.registryHash) && _.registryHash == "fedcba9876543210"`)
	var filtered []pluginListItem
	require.NoError(t, json.Unmarshal([]byte(filteredOut), &filtered))
	require.Len(t, filtered, 1)
	assert.Equal(t, "fedcba9876543210", filtered[0].RegistryHash)

	tableOut := execCmd("--cache-dir", cacheDir, "--all-versions", "-o", "table")
	headerLine := strings.SplitN(tableOut, "\n", 2)[0]
	assert.Contains(t, strings.ToUpper(headerLine), "NAME")
	assert.Contains(t, strings.ToUpper(headerLine), "KIND")
	assert.Contains(t, strings.ToUpper(headerLine), "VERSION")
	assert.Contains(t, strings.ToUpper(headerLine), "PLATFORM")
	assert.Contains(t, strings.ToUpper(headerLine), "SIZE")
	assert.NotContains(t, strings.ToLower(headerLine), "registryhash")
	assert.Contains(t, tableOut, "flat-prov")
	assert.Contains(t, tableOut, "shared-prov")
	assert.NotContains(t, tableOut, cacheDir)
	assert.NotContains(t, tableOut, "0123456789abcdef")
	assert.NotContains(t, tableOut, "fedcba9876543210")
	assert.NotContains(t, strings.ToLower(strings.ReplaceAll(tableOut, cacheDir, "")), "registryhash")
}
