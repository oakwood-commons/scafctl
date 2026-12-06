// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package plugins

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Masterminds/semver/v3"
	"github.com/go-logr/logr"
	"github.com/oakwood-commons/kvx/pkg/core"
	"github.com/oakwood-commons/kvx/pkg/tui"
	"github.com/oakwood-commons/scafctl/pkg/catalog"
	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/logger"
	"github.com/oakwood-commons/scafctl/pkg/plugin"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/kvx"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCommandSearch_StructureFlagsAndEmbedder(t *testing.T) {
	t.Parallel()

	cliParams := settings.NewCliParams()
	cliParams.BinaryName = "mycli"
	ioStreams, _, _ := terminal.NewTestIOStreams()
	cmd := CommandSearch(cliParams, ioStreams, "mycli/plugins")

	require.NotNil(t, cmd)
	assert.Equal(t, "search [query]", cmd.Use)
	assert.Contains(t, cmd.Aliases, "find")
	assert.True(t, cmd.SilenceUsage)
	assert.Contains(t, cmd.Long, "mycli plugins search")
	assert.NotContains(t, cmd.Long, settings.CliBinaryName+" plugins search")

	cacheDirFlag := cmd.Flags().Lookup("cache-dir")
	require.NotNil(t, cacheDirFlag)
	assert.Contains(t, cacheDirFlag.Usage, "$XDG_CACHE_HOME/mycli/plugins/")
	assert.NotContains(t, cacheDirFlag.Usage, settings.CliBinaryName)

	k := cmd.Flags().ShorthandLookup("k")
	require.NotNil(t, k)
	assert.Equal(t, "kind", k.Name)

	c := cmd.Flags().ShorthandLookup("c")
	require.NotNil(t, c)
	assert.Equal(t, "catalog", c.Name)

	o := cmd.Flags().ShorthandLookup("o")
	require.NotNil(t, o)
	assert.Equal(t, "output", o.Name)

	assert.Nil(t, cmd.Flags().ShorthandLookup("f"), "reserved -f must not be claimed on plugins search")

	for _, flagName := range []string{"kind", "catalog", "cache-dir", "local", "all", "all-versions", "all-catalogs", "pre-release", "insecure", "output", "interactive", "expression", "where"} {
		assert.NotNilf(t, cmd.Flags().Lookup(flagName), "expected flag --%s", flagName)
	}

	require.NoError(t, cmd.Flags().Set("all-versions", "true"))
	assert.Equal(t, "true", cmd.Flags().Lookup("all").Value.String())
}

// TestPluginsSearchDisplaySchema_ParsesAndRendersSnapshotAndDetail runs without
// t.Parallel() because kvx v0.18's DefaultMenuConfig init is not goroutine-safe
// across concurrent tui.RenderSnapshot calls in the same test binary.
func TestPluginsSearchDisplaySchema_ParsesAndRendersSnapshotAndDetail(t *testing.T) {
	schemaBytes := SearchDisplaySchemaJSON()
	require.True(t, json.Valid(schemaBytes))

	hints, ds, err := tui.ParseSchemaWithDisplay(schemaBytes)
	require.NoError(t, err)
	require.NotNil(t, hints)
	require.NotNil(t, ds)
	require.NotNil(t, ds.List)
	assert.Equal(t, "name", ds.List.TitleField)
	assert.Equal(t, "description", ds.List.SubtitleField)
	assert.Equal(t, tui.SplitPreviewAuto, ds.List.SplitPreview)
	assert.Equal(t, "Installed Version", hints["installedVersion"].DisplayName)

	for _, col := range pluginSearchColumnOrder {
		hint, ok := pluginSearchColumnHints[col]
		require.Truef(t, ok, "visible column %q must have a ColumnHint", col)
		assert.Greaterf(t, hint.MaxWidth, 0, "visible column %q must cap MaxWidth", col)
	}

	items := []SearchItem{
		{
			Name:             "github",
			Kind:             "provider",
			Version:          "1.2.0",
			Installed:        true,
			InstalledVersion: "1.1.0",
			Catalog:          "local, official",
			Description:      "GitHub API provider plugin for issues, PRs, and actions",
			DisplayName:      "GitHub Provider",
			Category:         "scm",
			Origin:           "built",
		},
		{
			Name:        "entra",
			Kind:        "auth-handler",
			Version:     "0.4.0",
			Installed:   false,
			Catalog:     "official",
			Description: "Microsoft Entra ID authentication handler",
		},
	}

	root, err := core.LoadObject(items)
	require.NoError(t, err)

	for _, width := range []int{90, 120} {
		snapshot := tui.RenderSnapshot(root, tui.Config{
			AppName:       "mycli plugins search",
			Width:         width,
			Height:        24,
			NoColor:       true,
			DisplaySchema: ds,
		})
		assert.Contains(t, snapshot, "github", "width=%d", width)
		assert.Contains(t, snapshot, "provider", "width=%d", width)
		assert.Contains(t, snapshot, "entra", "width=%d", width)
		assert.Contains(t, snapshot, "auth-handler", "width=%d", width)
	}

	rootItems, ok := root.([]any)
	require.True(t, ok)
	require.Len(t, rootItems, 2)

	installedDetail := tui.RenderDetailView(rootItems[0], tui.DetailViewOptions{
		Width:   100,
		Height:  30,
		Schema:  ds,
		NoColor: true,
	})
	assert.Contains(t, installedDetail, "GitHub Provider")
	assert.Contains(t, installedDetail, "1.1.0")
	assert.Contains(t, installedDetail, "Local Cache")
	assert.Contains(t, installedDetail, "Provenance")
	assert.NotContains(t, installedDetail, "<nil>")

	uninstalledDetail := tui.RenderDetailView(rootItems[1], tui.DetailViewOptions{
		Width:   100,
		Height:  30,
		Schema:  ds,
		NoColor: true,
	})
	assert.Contains(t, uninstalledDetail, "auth-handler")
	assert.Contains(t, uninstalledDetail, "Microsoft Entra ID authentication handler")
	assert.Contains(t, uninstalledDetail, "false")
	assert.NotContains(t, uninstalledDetail, "installedVersion")
	assert.NotContains(t, uninstalledDetail, "Provenance")
	assert.NotContains(t, uninstalledDetail, "<nil>")
}

func TestCommandSearch_PluginFilterInstallEnrichmentAndEmptyOutput(t *testing.T) {
	tmpDir := t.TempDir()
	t.Setenv("XDG_DATA_HOME", tmpDir)
	t.Setenv("XDG_CACHE_HOME", tmpDir)
	t.Setenv("XDG_CONFIG_HOME", tmpDir)
	t.Setenv(settings.SafeEnvPrefix(settings.CliBinaryName)+"_SECRETS_KEY", "unit-test-key")

	lc, err := catalog.NewLocalCatalog(logr.Discard())
	require.NoError(t, err)

	v040 := semver.MustParse("0.4.0")
	v050 := semver.MustParse("0.5.0")
	v060 := semver.MustParse("0.6.0")
	v070Pre := semver.MustParse("0.7.0-rc.1")
	v100 := semver.MustParse("1.0.0")

	// Seed provider/github (0.5.0, 0.6.0, 0.7.0-rc.1), auth-handler/github (0.4.0),
	// auth-handler/entra (0.4.0), and solution/github-starter (1.0.0 -- must NEVER appear!).
	for _, seed := range []struct {
		kind catalog.ArtifactKind
		name string
		ver  *semver.Version
		desc string
	}{
		{catalog.ArtifactKindProvider, "github", v050, "GitHub provider 0.5"},
		{catalog.ArtifactKindProvider, "github", v060, "GitHub provider"},
		{catalog.ArtifactKindProvider, "github", v070Pre, "GitHub provider RC"},
		{catalog.ArtifactKindAuthHandler, "github", v040, "GitHub auth handler"},
		{catalog.ArtifactKindAuthHandler, "entra", v040, "Entra auth handler"},
	} {
		_, err = lc.Store(context.Background(), catalog.Reference{
			Kind:    seed.kind,
			Name:    seed.name,
			Version: seed.ver,
		}, []byte("bin"), nil, map[string]string{
			catalog.AnnotationDescription: seed.desc,
			catalog.AnnotationDisplayName: seed.name + "-display",
			catalog.AnnotationCategory:    "security",
		}, false)
		require.NoError(t, err)
	}

	solYAML := "apiVersion: scafctl.io/v1\nkind: Solution\nmetadata:\n  name: github-starter\n  version: 1.0.0\n  description: Starter solution\nspec:\n  resolvers: {}\n"
	_, err = lc.Store(context.Background(), catalog.Reference{
		Kind:    catalog.ArtifactKindSolution,
		Name:    "github-starter",
		Version: v100,
	}, []byte(solYAML), nil, nil, false)
	require.NoError(t, err)

	// Seed plugin cache: provider "github" @ 0.5.0 (older than 0.6.0 in catalog),
	// auth-handler "entra" @ 0.4.0, and cross-platform "github" @ 0.6.0 on another OS/arch.
	// Leave auth-handler "github" uncached to verify dual-kind cache key isolation.
	cacheDir := t.TempDir()
	cache := plugin.NewCache(cacheDir)
	hostPlat := plugin.CurrentPlatform()
	otherPlat := "plan9/386"
	if hostPlat == otherPlat {
		otherPlat = "aix/ppc64"
	}
	_, err = cache.Put("github", "0.5.0", hostPlat, []byte("prov-050"))
	require.NoError(t, err)
	_, err = cache.Put("github", "0.6.0", otherPlat, []byte("prov-other-plat"))
	require.NoError(t, err)
	_, err = cache.Put("auth-handler-entra", "0.4.0", hostPlat, []byte("auth-entra"))
	require.NoError(t, err)

	cfg := &config.Config{
		Settings: config.Settings{
			DisableOfficialCatalog: true,
			RequireSecureKeyring:   false,
		},
		Catalogs: []config.CatalogConfig{{Name: config.CatalogNameLocal, Type: config.CatalogTypeFilesystem}},
	}

	execSearch := func(args ...string) (string, string, error) {
		t.Helper()
		var outBuf, errBuf bytes.Buffer
		cliParams := settings.NewCliParams()
		cliParams.BinaryName = "mycli"
		cliParams.NoColor = true
		ioStreams := terminal.NewIOStreams(nil, &outBuf, &errBuf, false)
		w := writer.New(ioStreams, cliParams)
		lgr := logr.Discard()
		ctx := config.WithConfig(logger.WithLogger(writer.WithWriter(context.Background(), w), &lgr), cfg)

		cmd := CommandSearch(cliParams, ioStreams, "mycli/plugins")
		cmd.SetContext(ctx)
		cmd.SetArgs(append([]string{"--cache-dir", cacheDir}, args...))
		execErr := cmd.Execute()
		return outBuf.String(), errBuf.String(), execErr
	}

	// 1. Default search excludes solutions, keeps dual-kind github separate, and enriches install state.
	outAll, _, err := execSearch("-o", "json")
	require.NoError(t, err)
	var items []SearchItem
	require.NoError(t, json.Unmarshal([]byte(outAll), &items))
	require.Len(t, items, 3, "only the 3 plugin entries should appear (solution excluded)")

	byKey := make(map[string]SearchItem, len(items))
	for _, item := range items {
		assert.NotEqual(t, "solution", item.Kind)
		byKey[item.Kind+"/"+item.Name] = item
	}

	ghProv := byKey["provider/github"]
	assert.Equal(t, "0.6.0", ghProv.Version)
	assert.True(t, ghProv.Installed)
	assert.Equal(t, "0.5.0", ghProv.InstalledVersion, "only host-platform cached version should be reported")
	assert.Equal(t, "github-display", ghProv.DisplayName)
	assert.Equal(t, "security", ghProv.Category)

	ghAuth := byKey["auth-handler/github"]
	assert.Equal(t, "0.4.0", ghAuth.Version)
	assert.False(t, ghAuth.Installed, "provider cache entry must not mark auth-handler installed")
	assert.Empty(t, ghAuth.InstalledVersion)

	entraAuth := byKey["auth-handler/entra"]
	assert.True(t, entraAuth.Installed)
	assert.Equal(t, "0.4.0", entraAuth.InstalledVersion)

	// Verify uninstalled rows omit installedVersion in raw JSON.
	var rawMaps []map[string]any
	require.NoError(t, json.Unmarshal([]byte(outAll), &rawMaps))
	for _, m := range rawMaps {
		if m["kind"] == "auth-handler" && m["name"] == "github" {
			assert.Equal(t, false, m["installed"])
			_, hasInstVer := m["installedVersion"]
			assert.False(t, hasInstVer, "installedVersion must be omitted when not installed")
		}
	}

	// 2. --all and --pre-release match per-version cache status accurately.
	outVersions, _, err := execSearch("github", "--kind", "provider", "--all", "--pre-release", "-o", "json")
	require.NoError(t, err)
	var verItems []SearchItem
	require.NoError(t, json.Unmarshal([]byte(outVersions), &verItems))
	require.Len(t, verItems, 3)
	assert.Equal(t, "0.7.0-rc.1", verItems[0].Version)
	assert.False(t, verItems[0].Installed)
	assert.Equal(t, "0.6.0", verItems[1].Version)
	assert.False(t, verItems[1].Installed)
	assert.Equal(t, "0.5.0", verItems[2].Version)
	assert.True(t, verItems[2].Installed)
	assert.Equal(t, "0.5.0", verItems[2].InstalledVersion)

	// 3. Mixed installed + uninstalled rows render as a columnar table (not collapsed KV).
	tableOut, _, err := execSearch("-o", "table")
	require.NoError(t, err)
	headerLine := strings.SplitN(tableOut, "\n", 2)[0]
	assert.Contains(t, strings.ToUpper(headerLine), "NAME")
	assert.Contains(t, strings.ToUpper(headerLine), "KIND")
	assert.Contains(t, strings.ToUpper(headerLine), "VERSION")
	assert.Contains(t, strings.ToUpper(headerLine), "INSTALLED")
	assert.Contains(t, strings.ToUpper(headerLine), "CATALOG")
	assert.NotContains(t, tableOut, "[0]")

	// 4. CEL --where filtering works on enriched installed field.
	outWhere, _, err := execSearch("-w", "_.installed", "-o", "json")
	require.NoError(t, err)
	var installedOnly []SearchItem
	require.NoError(t, json.Unmarshal([]byte(outWhere), &installedOnly))
	require.Len(t, installedOnly, 2)

	// 5. Empty output discipline across json, quiet, and human modes.
	outEmptyJSON, errEmptyJSON, err := execSearch("no-such-plugin", "-o", "json")
	require.NoError(t, err)
	assert.Equal(t, "[]", strings.TrimSpace(outEmptyJSON))
	assert.Empty(t, errEmptyJSON)

	outEmptyQuiet, errEmptyQuiet, err := execSearch("no-such-plugin", "-o", "quiet")
	require.NoError(t, err)
	assert.Empty(t, outEmptyQuiet)
	assert.Empty(t, errEmptyQuiet)

	outEmptyHuman, errEmptyHuman, err := execSearch("no-such-plugin")
	require.NoError(t, err)
	assert.Empty(t, outEmptyHuman)
	assert.Contains(t, errEmptyHuman, `No plugins matching "no-such-plugin" found in catalog.`)

	// 6. Non-TTY interactive fails cleanly even on empty results.
	_, _, errInteractive := execSearch("no-such-plugin", "-i")
	require.Error(t, errInteractive)
}

func TestCommandSearch_RemoteCatalogAllCatalogsAndErrorValidation(t *testing.T) {
	tmpDir := t.TempDir()
	t.Setenv("XDG_DATA_HOME", tmpDir)
	t.Setenv("XDG_CACHE_HOME", tmpDir)
	t.Setenv("XDG_CONFIG_HOME", tmpDir)
	t.Setenv(settings.SafeEnvPrefix(settings.CliBinaryName)+"_SECRETS_KEY", "unit-test-key")

	lc, err := catalog.NewLocalCatalog(logr.Discard())
	require.NoError(t, err)
	_, err = lc.Store(context.Background(), catalog.Reference{
		Kind:    catalog.ArtifactKindAuthHandler,
		Name:    "local-sso",
		Version: semver.MustParse("0.2.0"),
	}, []byte("bin"), nil, map[string]string{catalog.AnnotationDescription: "Local SSO handler"}, false)
	require.NoError(t, err)

	indexPayload, err := json.Marshal(map[string]any{
		"artifacts": []catalog.DiscoveredArtifact{
			{
				Kind:          catalog.ArtifactKindProvider,
				Name:          "vault",
				LatestVersion: "1.3.0",
				Description:   "HashiCorp Vault secrets provider",
				DisplayName:   "Vault",
				Category:      "security",
			},
			{
				Kind:          catalog.ArtifactKindSolution,
				Name:          "vault-solution",
				LatestVersion: "2.0.0",
				Description:   "Solution that must be filtered out",
			},
		},
	})
	require.NoError(t, err)
	layerDigest := fmt.Sprintf("sha256:%x", sha256.Sum256(indexPayload))
	emptyCfg := []byte("{}")
	cfgDigest := fmt.Sprintf("sha256:%x", sha256.Sum256(emptyCfg))
	manifest := fmt.Sprintf(
		`{"schemaVersion":2,"mediaType":"application/vnd.oci.image.manifest.v1+json","config":{"mediaType":"application/vnd.oci.image.config.v1+json","digest":%q,"size":2},"layers":[{"mediaType":"application/vnd.scafctl.catalog-index.v1+json","digest":%q,"size":%d}]}`,
		cfgDigest, layerDigest, len(indexPayload),
	)
	manifestDigest := fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(manifest)))

	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v2", "/v2/":
			w.WriteHeader(http.StatusOK)
		case "/v2/org/catalog-index/manifests/latest", "/v2/org/catalog-index/manifests/" + manifestDigest:
			w.Header().Set("Content-Type", "application/vnd.oci.image.manifest.v1+json")
			w.Header().Set("Docker-Content-Digest", manifestDigest)
			w.Header().Set("Content-Length", fmt.Sprintf("%d", len(manifest)))
			_, _ = w.Write([]byte(manifest))
		case "/v2/org/catalog-index/blobs/" + layerDigest:
			w.Header().Set("Content-Length", fmt.Sprintf("%d", len(indexPayload)))
			_, _ = w.Write(indexPayload)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)

	host := strings.TrimPrefix(srv.URL, "https://")
	cfg := &config.Config{
		Settings: config.Settings{
			DisableOfficialCatalog: true,
			RequireSecureKeyring:   false,
		},
		Catalogs: []config.CatalogConfig{
			{
				Name: config.CatalogNameLocal,
				Type: config.CatalogTypeFilesystem,
			},
			{
				Name:     "team",
				Type:     config.CatalogTypeOCI,
				URL:      "oci://" + host + "/org",
				Insecure: true,
			},
		},
	}

	cacheDir := t.TempDir()
	execWithArgs := func(args ...string) (string, string, error) {
		t.Helper()
		var outBuf, errBuf bytes.Buffer
		cliParams := settings.NewCliParams()
		ioStreams := terminal.NewIOStreams(nil, &outBuf, &errBuf, false)
		w := writer.New(ioStreams, cliParams)
		lgr := logr.Discard()
		ctx := config.WithConfig(logger.WithLogger(writer.WithWriter(context.Background(), w), &lgr), cfg)

		cmd := CommandSearch(cliParams, ioStreams, "scafctl/plugins")
		cmd.SetContext(ctx)
		cmd.SetArgs(append([]string{"--cache-dir", cacheDir}, args...))
		execErr := cmd.Execute()
		return outBuf.String(), errBuf.String(), execErr
	}

	// Remote catalog search via -c team returns only plugin kinds (excluding local).
	outJSON, _, err := execWithArgs("vault", "-c", "team", "-o", "json")
	require.NoError(t, err)
	var items []SearchItem
	require.NoError(t, json.Unmarshal([]byte(outJSON), &items))
	require.Len(t, items, 1)
	assert.Equal(t, "vault", items[0].Name)
	assert.Equal(t, "provider", items[0].Kind)
	assert.Equal(t, "1.3.0", items[0].Version)
	assert.Equal(t, "team", items[0].Catalog)
	assert.False(t, items[0].Installed)

	// -c all includes BOTH local and configured remote catalogs, matching --all-catalogs.
	outAllCats, _, err := execWithArgs("-c", "all", "-o", "json")
	require.NoError(t, err)
	var allCatItems []SearchItem
	require.NoError(t, json.Unmarshal([]byte(outAllCats), &allCatItems))
	require.Len(t, allCatItems, 2, "-c all must include both local-sso (local) and vault (team)")
	names := []string{allCatItems[0].Name, allCatItems[1].Name}
	assert.Contains(t, names, "local-sso")
	assert.Contains(t, names, "vault")

	// Rejects non-plugin --kind values ("solution", "plugin", "bogus") with InvalidInput.
	for _, badKind := range []string{"solution", "plugin", "bogus"} {
		_, errOut, kErr := execWithArgs("--kind", badKind)
		require.Errorf(t, kErr, "expected error for --kind %q", badKind)
		assert.Equal(t, exitcode.InvalidInput, exitcode.GetCode(kErr))
		assert.Contains(t, errOut, "invalid plugin kind")
	}

	// Rejects conflicting catalog scope flags.
	for _, badArgs := range [][]string{
		{"--local", "-c", "team"},
		{"--local", "--all-catalogs"},
		{"-c", "team", "--all-catalogs"},
	} {
		_, _, cErr := execWithArgs(badArgs...)
		require.Errorf(t, cErr, "expected conflict error for %v", badArgs)
		assert.Equal(t, exitcode.InvalidInput, exitcode.GetCode(cErr))
	}

	// Explicit --cache-dir pointing at a file fails with InvalidInput.
	notADir := filepath.Join(t.TempDir(), "file-not-dir")
	require.NoError(t, os.WriteFile(notADir, []byte("x"), 0o600))
	var outBuf, errBuf bytes.Buffer
	cliParams := settings.NewCliParams()
	ioStreams := terminal.NewIOStreams(nil, &outBuf, &errBuf, false)
	w := writer.New(ioStreams, cliParams)
	ctx := config.WithConfig(writer.WithWriter(context.Background(), w), cfg)
	cmd := CommandSearch(cliParams, ioStreams, "scafctl/plugins")
	cmd.SetContext(ctx)
	cmd.SetArgs([]string{"--cache-dir", notADir, "-c", "team"})
	badCacheErr := cmd.Execute()
	require.Error(t, badCacheErr)
	assert.Equal(t, exitcode.InvalidInput, exitcode.GetCode(badCacheErr))

	// Disabled official catalog fails with CatalogError when explicitly requested.
	_, _, offErr := execWithArgs("-c", "official")
	require.Error(t, offErr)
	assert.Equal(t, exitcode.CatalogError, exitcode.GetCode(offErr))
}

func TestRunSearch_NoWriterAndBinaryNameFallbacks(t *testing.T) {
	t.Parallel()

	ioStreams, _, _ := terminal.NewTestIOStreams()
	kvxOpts := kvx.NewOutputOptions(ioStreams)
	err := runSearch(context.Background(), &SearchOptions{CacheDir: t.TempDir()}, kvxOpts)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "writer not initialized")

	// Verify resolveEffectiveBinaryName precedence without construction-time mutation.
	ctxWithBin := settings.IntoContext(context.Background(), &settings.Run{BinaryName: "embedcli"})
	assert.Equal(t, "optcli", resolveEffectiveBinaryName(ctxWithBin, &SearchOptions{BinaryName: "optcli"}))
	assert.Equal(t, "paramcli", resolveEffectiveBinaryName(ctxWithBin, &SearchOptions{
		CliParams: &settings.Run{BinaryName: "paramcli"},
	}))
	assert.Equal(t, "embedcli", resolveEffectiveBinaryName(ctxWithBin, &SearchOptions{}))
	assert.Equal(t, settings.CliBinaryName, resolveEffectiveBinaryName(context.Background(), nil))

	// Verify trimmed "v" fallback in resolveCachedPluginVersion for --all mode.
	parentDir := t.TempDir()
	cacheDir := filepath.Join(parentDir, "plugins")
	cache := plugin.NewCache(cacheDir)
	plat := plugin.CurrentPlatform()
	_, putErr := cache.Put("demo", "1.2.3", plat, []byte("bin"))
	require.NoError(t, putErr)
	installed, ver := plugin.ResolveCachedVersion(cache, "demo", "v1.2.3", plat, true)
	assert.True(t, installed)
	assert.Equal(t, "1.2.3", ver)

	// Plant a binary one directory above cacheDir to prove traversal segments
	// in remote names or versions (including v-trimmed versions like "v..")
	// never escape cacheDir.
	outsideCache := plugin.NewCache(parentDir)
	_, outsidePutErr := outsideCache.Put("outside", "1.0.0", plat, []byte("bin"))
	require.NoError(t, outsidePutErr)

	installedNil, verNil := plugin.ResolveCachedVersion(nil, "demo", "1.2.3", plat, false)
	assert.False(t, installedNil)
	assert.Empty(t, verNil)

	for _, badKey := range []string{
		"",
		".",
		"..",
		"../outside",
		`..\outside`,
		"demo/sub",
		"auth-handler-..",
		"auth-handler-../outside",
	} {
		for _, all := range []bool{false, true} {
			ok, gotVer := plugin.ResolveCachedVersion(cache, badKey, "1.0.0", plat, all)
			assert.Falsef(t, ok, "expected false for cacheKey=%q all=%v", badKey, all)
			assert.Empty(t, gotVer)
		}
	}

	for _, badVer := range []string{
		".",
		"..",
		"../../outside",
		`..\..\outside`,
		"1.2.3/../../outside",
		"v.",
		"v..",
		"v../outside",
		"v../../outside",
	} {
		ok, gotVer := plugin.ResolveCachedVersion(cache, "demo", badVer, plat, true)
		assert.Falsef(t, ok, "expected false for resultVersion=%q", badVer)
		assert.Empty(t, gotVer)
	}

	for _, badPlat := range []string{"", "darwin", "../arm64", "darwin/.."} {
		for _, all := range []bool{false, true} {
			ok, gotVer := plugin.ResolveCachedVersion(cache, "demo", "1.2.3", badPlat, all)
			assert.Falsef(t, ok, "expected false for hostPlatform=%q all=%v", badPlat, all)
			assert.Empty(t, gotVer)
		}
	}
}

func TestInspectPluginCacheRoot(t *testing.T) {
	t.Parallel()

	keys, err := plugin.InspectCacheRoot(nil)
	require.NoError(t, err)
	assert.Nil(t, keys)

	missingCache := plugin.NewCache(filepath.Join(t.TempDir(), "does-not-exist"))
	keys, err = plugin.InspectCacheRoot(missingCache)
	require.NoError(t, err)
	assert.Nil(t, keys)

	emptyDir := t.TempDir()
	keys, err = plugin.InspectCacheRoot(plugin.NewCache(emptyDir))
	require.NoError(t, err)
	assert.Nil(t, keys)

	populatedDir := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(populatedDir, "github"), 0o700))
	require.NoError(t, os.MkdirAll(filepath.Join(populatedDir, "auth-handler-entra"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(populatedDir, "README.txt"), []byte("ignore"), 0o600))
	symlinkTarget := t.TempDir()
	require.NoError(t, os.Symlink(symlinkTarget, filepath.Join(populatedDir, "linked-provider")))

	keys, err = plugin.InspectCacheRoot(plugin.NewCache(populatedDir))
	require.NoError(t, err)
	assert.Equal(t, map[string]struct{}{
		"github":             {},
		"auth-handler-entra": {},
		"linked-provider":    {},
	}, keys)
}

func TestCommandSearch_RemoteIndexUntrustedSegmentsDoNotEscapeCache(t *testing.T) {
	xdgDir := t.TempDir()
	t.Setenv("XDG_DATA_HOME", xdgDir)
	t.Setenv("XDG_CACHE_HOME", xdgDir)
	t.Setenv("XDG_CONFIG_HOME", xdgDir)
	t.Setenv(settings.SafeEnvPrefix(settings.CliBinaryName)+"_SECRETS_KEY", "unit-test-key")

	indexPayload, err := json.Marshal(map[string]any{
		"artifacts": []catalog.DiscoveredArtifact{
			{Kind: catalog.ArtifactKindProvider, Name: "../outside", LatestVersion: "1.0.0", Description: "Traversal name"},
			{Kind: catalog.ArtifactKindAuthHandler, Name: "..", LatestVersion: "1.0.0", Description: "Dotdot auth-handler"},
			{Kind: catalog.ArtifactKindProvider, Name: "safe-prov", LatestVersion: "../../outside", Description: "Traversal version"},
			{Kind: catalog.ArtifactKindProvider, Name: "safe-prov-v", LatestVersion: "v..", Description: "Trimmed dotdot version"},
		},
	})
	require.NoError(t, err)
	layerDigest := fmt.Sprintf("sha256:%x", sha256.Sum256(indexPayload))
	emptyCfg := []byte("{}")
	cfgDigest := fmt.Sprintf("sha256:%x", sha256.Sum256(emptyCfg))
	manifest := fmt.Sprintf(
		`{"schemaVersion":2,"mediaType":"application/vnd.oci.image.manifest.v1+json","config":{"mediaType":"application/vnd.oci.image.config.v1+json","digest":%q,"size":2},"layers":[{"mediaType":"application/vnd.scafctl.catalog-index.v1+json","digest":%q,"size":%d}]}`,
		cfgDigest, layerDigest, len(indexPayload),
	)
	manifestDigest := fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(manifest)))

	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v2", "/v2/":
			w.WriteHeader(http.StatusOK)
		case "/v2/org/catalog-index/manifests/latest", "/v2/org/catalog-index/manifests/" + manifestDigest:
			w.Header().Set("Content-Type", "application/vnd.oci.image.manifest.v1+json")
			w.Header().Set("Docker-Content-Digest", manifestDigest)
			w.Header().Set("Content-Length", fmt.Sprintf("%d", len(manifest)))
			_, _ = w.Write([]byte(manifest))
		case "/v2/org/catalog-index/blobs/" + layerDigest:
			w.Header().Set("Content-Length", fmt.Sprintf("%d", len(indexPayload)))
			_, _ = w.Write(indexPayload)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)

	host := strings.TrimPrefix(srv.URL, "https://")
	parentDir := t.TempDir()
	cacheDir := filepath.Join(parentDir, "plugins")
	plat := plugin.CurrentPlatform()

	// Seed valid cached plugins inside cacheDir and a decoy outside cacheDir.
	_, err = plugin.NewCache(cacheDir).Put("safe-prov", "1.0.0", plat, []byte("bin"))
	require.NoError(t, err)
	_, err = plugin.NewCache(cacheDir).Put("safe-prov-v", "1.0.0", plat, []byte("bin"))
	require.NoError(t, err)
	_, err = plugin.NewCache(parentDir).Put("outside", "1.0.0", plat, []byte("bin"))
	require.NoError(t, err)

	cfg := &config.Config{
		Settings: config.Settings{
			DisableOfficialCatalog: true,
			RequireSecureKeyring:   false,
		},
		Catalogs: []config.CatalogConfig{
			{
				Name:     "team",
				Type:     config.CatalogTypeOCI,
				URL:      "oci://" + host + "/org",
				Insecure: true,
			},
		},
	}

	var outBuf, errBuf bytes.Buffer
	cliParams := settings.NewCliParams()
	ioStreams := terminal.NewIOStreams(nil, &outBuf, &errBuf, false)
	w := writer.New(ioStreams, cliParams)
	lgr := logr.Discard()
	ctx := config.WithConfig(logger.WithLogger(writer.WithWriter(context.Background(), w), &lgr), cfg)

	cmd := CommandSearch(cliParams, ioStreams, "scafctl/plugins")
	cmd.SetContext(ctx)
	cmd.SetArgs([]string{"--cache-dir", cacheDir, "-c", "team", "--all", "--pre-release", "-o", "json"})
	require.NoError(t, cmd.Execute())

	var items []SearchItem
	require.NoError(t, json.Unmarshal(outBuf.Bytes(), &items))
	require.Len(t, items, 4)
	for _, item := range items {
		assert.Falsef(t, item.Installed, "untrusted segment item %+v must not resolve as installed", item)
		assert.Empty(t, item.InstalledVersion)
	}
}

func BenchmarkCommandSearch(b *testing.B) {
	cliParams := settings.NewCliParams()
	ioStreams, _, _ := terminal.NewTestIOStreams()
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		_ = CommandSearch(cliParams, ioStreams, "scafctl/plugins")
	}
}
