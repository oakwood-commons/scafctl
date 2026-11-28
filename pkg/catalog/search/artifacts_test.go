// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package search

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Masterminds/semver/v3"
	"github.com/go-logr/logr"
	"github.com/oakwood-commons/scafctl/pkg/catalog"
	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSearch_MultiKindDeduplicationAndIndexFallback(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	localCat, err := catalog.NewLocalCatalogAt(t.TempDir(), logr.Discard())
	require.NoError(t, err)

	v1 := semver.MustParse("1.0.0")
	v2 := semver.MustParse("2.0.0")
	vPre := semver.MustParse("3.0.0-beta.1")

	// Seed dual-kind "github" (provider + auth-handler) and multi-version solution in local catalog.
	_, err = localCat.Store(ctx, catalog.Reference{
		Kind:    catalog.ArtifactKindProvider,
		Name:    "github",
		Version: v1,
	}, []byte("prov-bin"), nil, map[string]string{
		catalog.AnnotationDescription: "GitHub API provider plugin",
	}, false)
	require.NoError(t, err)

	_, err = localCat.Store(ctx, catalog.Reference{
		Kind:    catalog.ArtifactKindAuthHandler,
		Name:    "github",
		Version: v1,
	}, []byte("auth-bin"), nil, map[string]string{
		catalog.AnnotationDescription: "GitHub OAuth auth handler",
	}, false)
	require.NoError(t, err)

	solYAML := "apiVersion: scafctl.io/v1\nkind: Solution\nmetadata:\n  name: deploy-app\n  version: 1.0.0\n  description: Deploy application to cluster\nspec:\n  resolvers: {}\n"
	_, err = localCat.Store(ctx, catalog.Reference{Kind: catalog.ArtifactKindSolution, Name: "deploy-app", Version: v1}, []byte(solYAML), nil, nil, false)
	require.NoError(t, err)
	_, err = localCat.Store(ctx, catalog.Reference{Kind: catalog.ArtifactKindSolution, Name: "deploy-app", Version: v2}, []byte(solYAML), nil, nil, false)
	require.NoError(t, err)
	_, err = localCat.Store(ctx, catalog.Reference{Kind: catalog.ArtifactKindSolution, Name: "deploy-app", Version: vPre}, []byte(solYAML), nil, nil, false)
	require.NoError(t, err)

	// Start two mock OCI registries:
	//   1. indexedSrv: serves a published catalog-index
	//   2. enumSrv: returns 404 for catalog-index and serves OCI _catalog + tags/manifests
	indexPayload, err := json.Marshal(map[string]any{
		"artifacts": []catalog.DiscoveredArtifact{
			{
				Kind:          catalog.ArtifactKindProvider,
				Name:          "github",
				LatestVersion: "1.0.0",
				Description:   "GitHub API provider plugin",
			},
			{
				Kind:          catalog.ArtifactKindSolution,
				Name:          "remote-starter",
				LatestVersion: "1.4.0",
				Description:   "Remote starter kit from index",
			},
			{
				Kind:          catalog.ArtifactKindSolution,
				Name:          "beta-head",
				LatestVersion: "2.0.0-beta.1",
				Description:   "Has stable 1.0.0 behind beta head",
			},
			{
				Kind:          catalog.ArtifactKindSolution,
				Name:          "alpha-only",
				LatestVersion: "0.1.0-alpha.1",
				Description:   "Pre-release only",
			},
		},
	})
	require.NoError(t, err)
	indexLayerDigest := fmt.Sprintf("sha256:%x", sha256.Sum256(indexPayload))
	emptyCfg := []byte("{}")
	emptyCfgDigest := fmt.Sprintf("sha256:%x", sha256.Sum256(emptyCfg))
	indexManifest := fmt.Sprintf(
		`{"schemaVersion":2,"mediaType":"application/vnd.oci.image.manifest.v1+json","config":{"mediaType":"application/vnd.oci.image.config.v1+json","digest":%q,"size":2},"layers":[{"mediaType":"application/vnd.scafctl.catalog-index.v1+json","digest":%q,"size":%d}]}`,
		emptyCfgDigest, indexLayerDigest, len(indexPayload),
	)
	indexManifestDigest := fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(indexManifest)))

	indexedSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v2", "/v2/":
			w.WriteHeader(http.StatusOK)
		case "/v2/org/catalog-index/manifests/latest", "/v2/org/catalog-index/manifests/" + indexManifestDigest:
			w.Header().Set("Content-Type", "application/vnd.oci.image.manifest.v1+json")
			w.Header().Set("Docker-Content-Digest", indexManifestDigest)
			w.Header().Set("Content-Length", fmt.Sprintf("%d", len(indexManifest)))
			_, _ = w.Write([]byte(indexManifest))
		case "/v2/org/catalog-index/blobs/" + indexLayerDigest:
			w.Header().Set("Content-Length", fmt.Sprintf("%d", len(indexPayload)))
			_, _ = w.Write(indexPayload)
		case "/v2/org/solutions/remote-starter/tags/list":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"name":"org/solutions/remote-starter","tags":["1.2.0","1.4.0"]}`))
		case "/v2/org/solutions/remote-starter/manifests/1.2.0", "/v2/org/solutions/remote-starter/manifests/1.4.0", "/v2/org/solutions/remote-starter/manifests/" + indexManifestDigest:
			w.Header().Set("Content-Type", "application/vnd.oci.image.manifest.v1+json")
			w.Header().Set("Docker-Content-Digest", indexManifestDigest)
			w.Header().Set("Content-Length", fmt.Sprintf("%d", len(indexManifest)))
			_, _ = w.Write([]byte(indexManifest))
		case "/v2/org/solutions/beta-head/tags/list":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"name":"org/solutions/beta-head","tags":["1.0.0","2.0.0-beta.1"]}`))
		case "/v2/org/solutions/beta-head/manifests/1.0.0", "/v2/org/solutions/beta-head/manifests/2.0.0-beta.1":
			w.Header().Set("Content-Type", "application/vnd.oci.image.manifest.v1+json")
			w.Header().Set("Docker-Content-Digest", indexManifestDigest)
			w.Header().Set("Content-Length", fmt.Sprintf("%d", len(indexManifest)))
			_, _ = w.Write([]byte(indexManifest))
		case "/v2/org/solutions/alpha-only/tags/list":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"name":"org/solutions/alpha-only","tags":["0.1.0-alpha.1"]}`))
		case "/v2/org/solutions/alpha-only/manifests/0.1.0-alpha.1":
			w.Header().Set("Content-Type", "application/vnd.oci.image.manifest.v1+json")
			w.Header().Set("Docker-Content-Digest", indexManifestDigest)
			w.Header().Set("Content-Length", fmt.Sprintf("%d", len(indexManifest)))
			_, _ = w.Write([]byte(indexManifest))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(indexedSrv.Close)

	enumManifest := fmt.Sprintf(
		`{"schemaVersion":2,"mediaType":"application/vnd.oci.image.manifest.v1+json","config":{"mediaType":"application/vnd.oci.image.config.v1+json","digest":%q,"size":2},"layers":[{"mediaType":"application/vnd.scafctl.provider.v1+binary","digest":%q,"size":2}],"annotations":{"org.opencontainers.image.description":"Enumerated exec provider","dev.scafctl.artifact.type":"provider","dev.scafctl.artifact.name":"exec-remote","org.opencontainers.image.version":"0.9.0"}}`,
		emptyCfgDigest, emptyCfgDigest,
	)
	enumManifestDigest := fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(enumManifest)))

	enumSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v2", "/v2/":
			w.WriteHeader(http.StatusOK)
		case "/v2/_catalog":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"repositories":["org/providers/exec-remote","org/solutions/unrelated"]}`))
		case "/v2/org/providers/exec-remote/tags/list":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"name":"org/providers/exec-remote","tags":["0.9.0"]}`))
		case "/v2/org/providers/exec-remote/manifests/0.9.0", "/v2/org/providers/exec-remote/manifests/" + enumManifestDigest:
			w.Header().Set("Content-Type", "application/vnd.oci.image.manifest.v1+json")
			w.Header().Set("Docker-Content-Digest", enumManifestDigest)
			w.Header().Set("Content-Length", fmt.Sprintf("%d", len(enumManifest)))
			_, _ = w.Write([]byte(enumManifest))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(enumSrv.Close)

	indexedHost := strings.TrimPrefix(indexedSrv.URL, "https://")
	enumHost := strings.TrimPrefix(enumSrv.URL, "https://")

	cfg := &config.Config{
		Settings: config.Settings{
			DefaultCatalog: "team",
		},
		Catalogs: []config.CatalogConfig{
			{
				Name:     "team",
				Type:     config.CatalogTypeOCI,
				URL:      "oci://" + enumHost + "/org",
				Insecure: true,
			},
			{
				Name:     config.CatalogNameOfficial,
				Type:     config.CatalogTypeOCI,
				URL:      "oci://" + indexedHost + "/org",
				Insecure: true,
			},
		},
	}
	cfgCtx := config.WithConfig(ctx, cfg)

	t.Run("dual-kind github keeps both provider and auth-handler and merges catalogs", func(t *testing.T) {
		t.Parallel()
		results, sErr := Search(cfgCtx, logr.Discard(), Options{
			Query:        "github",
			IncludeLocal: true,
			LocalCatalog: localCat,
		})
		require.NoError(t, sErr)
		require.Len(t, results, 2, "provider/github and auth-handler/github must never collapse into one row")

		byKind := map[string]Result{}
		for _, r := range results {
			byKind[r.Kind] = r
		}
		assert.Equal(t, "local, official", byKind["provider"].Catalog)
		assert.Equal(t, "built", byKind["provider"].Origin)
		assert.Greater(t, byKind["provider"].Score, 0.0)
		assert.Equal(t, "local", byKind["auth-handler"].Catalog)
		assert.Greater(t, byKind["auth-handler"].Score, 0.0)
	})

	t.Run("remote without index preserves kind and metadata matches during enumeration fallback", func(t *testing.T) {
		t.Parallel()
		byName, sErr := Search(cfgCtx, logr.Discard(), Options{
			Query:   "exec-remote",
			Catalog: "team",
		})
		require.NoError(t, sErr)
		require.Len(t, byName, 1)
		assert.Equal(t, "exec-remote", byName[0].Name)
		assert.Equal(t, "provider", byName[0].Kind)
		assert.Equal(t, "0.9.0", byName[0].Version)
		assert.Equal(t, "team", byName[0].Catalog)

		byKind, sErr := Search(cfgCtx, logr.Discard(), Options{
			Query:   "provider",
			Catalog: "team",
		})
		require.NoError(t, sErr)
		require.Len(t, byKind, 1)
		assert.Equal(t, "exec-remote", byKind[0].Name)

		byMultiWord, sErr := Search(cfgCtx, logr.Discard(), Options{
			Query:   "exec provider",
			Catalog: "team",
		})
		require.NoError(t, sErr)
		require.Len(t, byMultiWord, 1)
		assert.Equal(t, "exec-remote", byMultiWord[0].Name)
	})

	t.Run("indexed prerelease head resolves stable fallback and enforces hard filters on kind queries", func(t *testing.T) {
		t.Parallel()
		stableFallback, sErr := Search(cfgCtx, logr.Discard(), Options{
			Query:   "beta-head",
			Catalog: config.CatalogNameOfficial,
		})
		require.NoError(t, sErr)
		require.Len(t, stableFallback, 1)
		assert.Equal(t, "1.0.0", stableFallback[0].Version)

		allStable, sErr := Search(cfgCtx, logr.Discard(), Options{
			Query:       "beta-head",
			Catalog:     config.CatalogNameOfficial,
			AllVersions: true,
		})
		require.NoError(t, sErr)
		require.Len(t, allStable, 1)
		assert.Equal(t, "1.0.0", allStable[0].Version)

		alphaExcluded, sErr := Search(cfgCtx, logr.Discard(), Options{
			Query:   "alpha-only",
			Catalog: config.CatalogNameOfficial,
		})
		require.NoError(t, sErr)
		assert.Empty(t, alphaExcluded)

		hardFiltered, sErr := Search(cfgCtx, logr.Discard(), Options{
			Query:        "provider",
			Category:     "deployment",
			Catalog:      "local",
			LocalCatalog: localCat,
		})
		require.NoError(t, sErr)
		assert.Empty(t, hardFiltered, "Category hard filter must reject kind-matched entries outside the category")
	})

	t.Run("default collapses to latest stable while AllVersions and IncludePreRelease expand", func(t *testing.T) {
		t.Parallel()
		latestOnly, sErr := Search(cfgCtx, logr.Discard(), Options{
			Query:        "deploy-app",
			Catalog:      "local",
			LocalCatalog: localCat,
		})
		require.NoError(t, sErr)
		require.Len(t, latestOnly, 1)
		assert.Equal(t, "2.0.0", latestOnly[0].Version)
		assert.Equal(t, "Deploy application to cluster", latestOnly[0].Description)

		allStable, sErr := Search(cfgCtx, logr.Discard(), Options{
			Query:        "deploy-app",
			Catalog:      "local",
			AllVersions:  true,
			LocalCatalog: localCat,
		})
		require.NoError(t, sErr)
		require.Len(t, allStable, 2)
		assert.Equal(t, "2.0.0", allStable[0].Version)
		assert.Equal(t, "1.0.0", allStable[1].Version)

		allWithPre, sErr := Search(cfgCtx, logr.Discard(), Options{
			Query:             "deploy-app",
			Catalog:           "local",
			AllVersions:       true,
			IncludePreRelease: true,
			LocalCatalog:      localCat,
		})
		require.NoError(t, sErr)
		require.Len(t, allWithPre, 3)
		assert.Equal(t, "3.0.0-beta.1", allWithPre[0].Version)
	})

	t.Run("disabled official catalog errors when explicitly requested", func(t *testing.T) {
		t.Parallel()
		disabledCfg := *cfg
		disabledCfg.Settings.DisableOfficialCatalog = true
		_, sErr := Search(config.WithConfig(ctx, &disabledCfg), logr.Discard(), Options{
			Query:   "starter",
			Catalog: config.CatalogNameOfficial,
		})
		require.Error(t, sErr)
		assert.Contains(t, sErr.Error(), "official catalog is disabled")
	})

	t.Run("all-catalogs, direct URL, index AllVersions expansion, kind query, and invalid kind", func(t *testing.T) {
		t.Parallel()

		allCats, sErr := Search(cfgCtx, logr.Discard(), Options{
			Query:        "",
			IncludeLocal: true,
			AllCatalogs:  true,
			LocalCatalog: localCat,
		})
		require.NoError(t, sErr)
		assert.GreaterOrEqual(t, len(allCats), 4)

		expandedIdx, sErr := Search(cfgCtx, logr.Discard(), Options{
			Query:       "remote-starter",
			Catalog:     config.CatalogNameOfficial,
			AllVersions: true,
		})
		require.NoError(t, sErr)
		require.Len(t, expandedIdx, 2)

		directURL, sErr := Search(cfgCtx, logr.Discard(), Options{
			Query:    "remote-starter",
			Catalog:  "oci://" + indexedHost + "/org",
			Insecure: true,
		})
		require.NoError(t, sErr)
		require.Len(t, directURL, 1)

		kindQuery, sErr := Search(cfgCtx, logr.Discard(), Options{
			Query:        "auth-handler",
			Catalog:      "local",
			LocalCatalog: localCat,
		})
		require.NoError(t, sErr)
		require.Len(t, kindQuery, 1)
		assert.Equal(t, "auth-handler", kindQuery[0].Kind)

		filteredCfg := &config.Config{
			Settings: config.Settings{DefaultCatalog: "sol-only", DisableOfficialCatalog: true},
			Catalogs: []config.CatalogConfig{
				{
					Name:          "sol-only",
					Type:          config.CatalogTypeOCI,
					URL:           "oci://" + enumHost + "/org",
					ArtifactKinds: []string{"solution"},
					Insecure:      true,
				},
			},
		}
		skippedByKind, sErr := Search(config.WithConfig(ctx, filteredCfg), logr.Discard(), Options{
			Query: "exec-remote",
			Kinds: []catalog.ArtifactKind{catalog.ArtifactKindProvider},
		})
		require.NoError(t, sErr)
		assert.Empty(t, skippedByKind)

		_, badKindErr := Search(cfgCtx, logr.Discard(), Options{
			Kinds: []catalog.ArtifactKind{"bogus"},
		})
		require.Error(t, badKindErr)
	})
}

func BenchmarkSearch(b *testing.B) {
	ctx := context.Background()
	localCat, err := NewLocalCatalogForBench(b)
	if err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		_, _ = Search(ctx, logr.Discard(), Options{
			Query:        "github",
			Catalog:      "local",
			LocalCatalog: localCat,
		})
	}
}

func NewLocalCatalogForBench(b *testing.B) (*catalog.LocalCatalog, error) {
	b.Helper()
	lc, err := catalog.NewLocalCatalogAt(b.TempDir(), logr.Discard())
	if err != nil {
		return nil, err
	}
	v1 := semver.MustParse("1.0.0")
	_, _ = lc.Store(context.Background(), catalog.Reference{Kind: catalog.ArtifactKindProvider, Name: "github", Version: v1}, []byte("p"), nil, nil, false)
	_, _ = lc.Store(context.Background(), catalog.Reference{Kind: catalog.ArtifactKindAuthHandler, Name: "github", Version: v1}, []byte("a"), nil, nil, false)
	return lc, nil
}
