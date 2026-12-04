// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package catalog

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sort"
	"testing"
	"time"

	"github.com/Masterminds/semver/v3"
	"github.com/go-logr/logr"
	"github.com/oakwood-commons/scafctl/pkg/auth"
	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	orasauth "oras.land/oras-go/v2/registry/remote/auth"
	"oras.land/oras-go/v2/registry/remote/errcode"
	"oras.land/oras-go/v2/registry/remote/retry"
)

// configureAuthRegistry registers the given mock handler in an
// auth.Registry, then attaches it to ctx.
// Use this when tests call code paths that invoke BridgeAuthToRegistry
// (which needs the auth registry to resolve tokens and usernames).
func configureAuthRegistry(t *testing.T, ctx context.Context, h *auth.MockHandler) context.Context {
	t.Helper()
	registry := auth.NewRegistry()
	require.NoError(t, registry.Register(h))
	ctx = auth.WithRegistry(ctx, registry)
	return ctx
}

func TestNewRemoteCatalog(t *testing.T) {
	t.Parallel()

	t.Run("defaults name to registry when empty", func(t *testing.T) {
		t.Parallel()
		cat, err := NewRemoteCatalog(RemoteCatalogConfig{
			Registry:   "ghcr.io",
			Repository: "myorg/scafctl",
			Logger:     logr.Discard(),
		})
		require.NoError(t, err)
		assert.Equal(t, "ghcr.io", cat.Name())
	})

	t.Run("uses explicit name", func(t *testing.T) {
		t.Parallel()
		cat, err := NewRemoteCatalog(RemoteCatalogConfig{
			Name:       "company-registry",
			Registry:   "ghcr.io",
			Repository: "myorg/scafctl",
			Logger:     logr.Discard(),
		})
		require.NoError(t, err)
		assert.Equal(t, "company-registry", cat.Name())
	})

	t.Run("insecure flag configures transport", func(t *testing.T) {
		t.Parallel()
		cat, err := NewRemoteCatalog(RemoteCatalogConfig{
			Name:       "test",
			Registry:   "localhost:5000",
			Repository: "test",
			Insecure:   true,
			Logger:     logr.Discard(),
		})
		require.NoError(t, err)
		assert.NotNil(t, cat)
		assert.Equal(t, "localhost:5000", cat.Registry())
	})

	t.Run("with auth handler only", func(t *testing.T) {
		t.Parallel()
		cat, err := NewRemoteCatalog(RemoteCatalogConfig{
			Name:        "test",
			Registry:    "ghcr.io",
			Repository:  "org/repo",
			AuthHandler: auth.NewMockHandler("test-handler"),
			AuthScope:   "repo:read",
			Logger:      logr.Discard(),
		})
		require.NoError(t, err)
		assert.NotNil(t, cat)
		assert.NotNil(t, cat.client.Credential)
	})

	t.Run("with credential store and auth handler", func(t *testing.T) {
		t.Parallel()
		credStore := &CredentialStore{}
		cat, err := NewRemoteCatalog(RemoteCatalogConfig{
			Name:            "test",
			Registry:        "ghcr.io",
			Repository:      "org/repo",
			CredentialStore: credStore,
			AuthHandler:     auth.NewMockHandler("test-handler"),
			Logger:          logr.Discard(),
		})
		require.NoError(t, err)
		assert.NotNil(t, cat)
		assert.NotNil(t, cat.client.Credential)
	})

	t.Run("with credential store only", func(t *testing.T) {
		t.Parallel()
		credStore := &CredentialStore{}
		cat, err := NewRemoteCatalog(RemoteCatalogConfig{
			Name:            "test",
			Registry:        "ghcr.io",
			Repository:      "org/repo",
			CredentialStore: credStore,
			Logger:          logr.Discard(),
		})
		require.NoError(t, err)
		assert.NotNil(t, cat)
		assert.NotNil(t, cat.client.Credential)
	})
}

func TestRemoteCatalog_Name(t *testing.T) {
	t.Parallel()
	cat, err := NewRemoteCatalog(RemoteCatalogConfig{
		Name:       "my-catalog",
		Registry:   "ghcr.io",
		Repository: "org/repo",
		Logger:     logr.Discard(),
	})
	require.NoError(t, err)
	assert.Equal(t, "my-catalog", cat.Name())
}

func TestRemoteCatalog_Registry(t *testing.T) {
	t.Parallel()
	cat, err := NewRemoteCatalog(RemoteCatalogConfig{
		Name:       "test",
		Registry:   "ghcr.io",
		Repository: "org/repo",
		Logger:     logr.Discard(),
	})
	require.NoError(t, err)
	assert.Equal(t, "ghcr.io", cat.Registry())
}

func TestRemoteCatalog_Repository(t *testing.T) {
	t.Parallel()
	cat, err := NewRemoteCatalog(RemoteCatalogConfig{
		Name:       "test",
		Registry:   "ghcr.io",
		Repository: "org/repo",
		Logger:     logr.Discard(),
	})
	require.NoError(t, err)
	assert.Equal(t, "org/repo", cat.Repository())
}

func TestRemoteCatalog_canonicalID(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		registry   string
		repository string
		expected   string
	}{
		{
			name:       "registry with repository",
			registry:   "ghcr.io",
			repository: "org/plugins",
			expected:   "ghcr.io/org/plugins",
		},
		{
			name:       "registry without repository",
			registry:   "ghcr.io",
			repository: "",
			expected:   "ghcr.io",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			cat, err := NewRemoteCatalog(RemoteCatalogConfig{
				Name:       "alias-can-change",
				Registry:   tt.registry,
				Repository: tt.repository,
				Logger:     logr.Discard(),
			})
			require.NoError(t, err)
			// canonicalID is independent of the (mutable) config alias.
			assert.Equal(t, tt.expected, cat.canonicalID())
		})
	}
}

func TestRemoteCatalog_RepositoryPath(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		registry   string
		repository string
		ref        Reference
		expected   string
	}{
		{
			name:       "solution with repository",
			registry:   "ghcr.io",
			repository: "myorg/scafctl",
			ref:        Reference{Kind: ArtifactKindSolution, Name: "my-sol"},
			expected:   "ghcr.io/myorg/scafctl/solutions/my-sol",
		},
		{
			name:       "provider without repository",
			registry:   "ghcr.io",
			repository: "",
			ref:        Reference{Kind: ArtifactKindProvider, Name: "my-prov"},
			expected:   "ghcr.io/providers/my-prov",
		},
		{
			name:       "kindless ref",
			registry:   "ghcr.io",
			repository: "myorg",
			ref:        Reference{Name: "starter-kit"},
			expected:   "ghcr.io/myorg/starter-kit",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cat, err := NewRemoteCatalog(RemoteCatalogConfig{
				Name:       "test",
				Registry:   tc.registry,
				Repository: tc.repository,
				Logger:     logr.Discard(),
			})
			require.NoError(t, err)
			assert.Equal(t, tc.expected, cat.RepositoryPath(tc.ref))
		})
	}
}

func TestRemoteCatalog_buildRepositoryPath(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		registry   string
		repository string
		ref        Reference
		expected   string
	}{
		{
			name:       "full path with repository",
			registry:   "ghcr.io",
			repository: "myorg/scafctl",
			ref:        Reference{Kind: ArtifactKindSolution, Name: "my-solution"},
			expected:   "ghcr.io/myorg/scafctl/solutions/my-solution",
		},
		{
			name:       "path without repository",
			registry:   "ghcr.io",
			repository: "",
			ref:        Reference{Kind: ArtifactKindSolution, Name: "my-solution"},
			expected:   "ghcr.io/solutions/my-solution",
		},
		{
			name:       "provider artifact",
			registry:   "registry.example.com",
			repository: "team/artifacts",
			ref:        Reference{Kind: ArtifactKindProvider, Name: "my-provider"},
			expected:   "registry.example.com/team/artifacts/providers/my-provider",
		},
		{
			name:       "auth-handler artifact",
			registry:   "ghcr.io",
			repository: "org/repo",
			ref:        Reference{Kind: ArtifactKindAuthHandler, Name: "my-auth"},
			expected:   "ghcr.io/org/repo/auth-handlers/my-auth",
		},
		{
			name:       "kindless Docker-style with repository",
			registry:   "ghcr.io",
			repository: "myorg",
			ref:        Reference{Name: "starter-kit"},
			expected:   "ghcr.io/myorg/starter-kit",
		},
		{
			name:       "kindless Docker-style without repository",
			registry:   "ghcr.io",
			repository: "",
			ref:        Reference{Name: "starter-kit"},
			expected:   "ghcr.io/starter-kit",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cat, err := NewRemoteCatalog(RemoteCatalogConfig{
				Name:       "test",
				Registry:   tc.registry,
				Repository: tc.repository,
				Logger:     logr.Discard(),
			})
			require.NoError(t, err)
			assert.Equal(t, tc.expected, cat.buildRepositoryPath(tc.ref))
		})
	}
}

func TestRemoteCatalog_tagForRef(t *testing.T) {
	t.Parallel()

	cat, err := NewRemoteCatalog(RemoteCatalogConfig{
		Name:       "test",
		Registry:   "ghcr.io",
		Repository: "org/repo",
		Logger:     logr.Discard(),
	})
	require.NoError(t, err)

	tests := []struct {
		name     string
		ref      Reference
		expected string
	}{
		{
			name:     "with version",
			ref:      Reference{Kind: ArtifactKindSolution, Name: "sol", Version: semver.MustParse("1.2.3")},
			expected: "1.2.3",
		},
		{
			name:     "with digest",
			ref:      Reference{Kind: ArtifactKindSolution, Name: "sol", Digest: "sha256:abc123"},
			expected: "sha256:abc123",
		},
		{
			name:     "digest takes precedence over version",
			ref:      Reference{Kind: ArtifactKindSolution, Name: "sol", Version: semver.MustParse("1.0.0"), Digest: "sha256:abc123"},
			expected: "sha256:abc123",
		},
		{
			name:     "no version or digest returns sentinel",
			ref:      Reference{Kind: ArtifactKindSolution, Name: "sol"},
			expected: "__unresolved__",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.expected, cat.tagForRef(tc.ref))
		})
	}
}

func TestRemoteCatalog_getRepository(t *testing.T) {
	t.Parallel()

	cat, err := NewRemoteCatalog(RemoteCatalogConfig{
		Name:       "test",
		Registry:   "ghcr.io",
		Repository: "org/repo",
		Logger:     logr.Discard(),
	})
	require.NoError(t, err)

	ref := Reference{Kind: ArtifactKindSolution, Name: "my-solution"}
	repo, err := cat.getRepository(ref)
	require.NoError(t, err)
	require.NotNil(t, repo)
}

func TestTagInfo_sorting(t *testing.T) {
	t.Parallel()

	tags := []TagInfo{
		{Tag: "stable", IsSemver: false},
		{Tag: "1.0.0", IsSemver: true, Version: "1.0.0"},
		{Tag: "latest", IsSemver: false},
		{Tag: "2.0.0", IsSemver: true, Version: "2.0.0"},
		{Tag: "1.5.0", IsSemver: true, Version: "1.5.0"},
	}

	// Apply the same sort as ListTags
	sort.Slice(tags, func(i, j int) bool {
		if tags[i].IsSemver != tags[j].IsSemver {
			return tags[i].IsSemver
		}
		if tags[i].IsSemver {
			vi, _ := semver.NewVersion(tags[i].Version)
			vj, _ := semver.NewVersion(tags[j].Version)
			return vi.GreaterThan(vj)
		}
		return tags[i].Tag < tags[j].Tag
	})

	// Semver first (descending), then aliases (alphabetical)
	assert.Equal(t, "2.0.0", tags[0].Tag)
	assert.Equal(t, "1.5.0", tags[1].Tag)
	assert.Equal(t, "1.0.0", tags[2].Tag)
	assert.Equal(t, "latest", tags[3].Tag)
	assert.Equal(t, "stable", tags[4].Tag)
}

// Benchmarks

func BenchmarkNewRemoteCatalog(b *testing.B) {
	cfg := RemoteCatalogConfig{
		Name:       "bench",
		Registry:   "ghcr.io",
		Repository: "org/repo",
		Logger:     logr.Discard(),
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_, err := NewRemoteCatalog(cfg)
		require.NoError(b, err)
	}
}

func BenchmarkRemoteCatalog_buildRepositoryPath(b *testing.B) {
	cat, err := NewRemoteCatalog(RemoteCatalogConfig{
		Name:       "bench",
		Registry:   "ghcr.io",
		Repository: "org/repo",
		Logger:     logr.Discard(),
	})
	require.NoError(b, err)
	ref := Reference{Kind: ArtifactKindSolution, Name: "my-solution"}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		cat.buildRepositoryPath(ref)
	}
}

func BenchmarkRemoteCatalog_tagForRef(b *testing.B) {
	cat, err := NewRemoteCatalog(RemoteCatalogConfig{
		Name:       "bench",
		Registry:   "ghcr.io",
		Repository: "org/repo",
		Logger:     logr.Discard(),
	})
	require.NoError(b, err)
	ref := Reference{Kind: ArtifactKindSolution, Name: "sol", Version: semver.MustParse("1.2.3")}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		cat.tagForRef(ref)
	}
}

func TestRemoteCatalog_parseRepositoryPath(t *testing.T) {
	t.Parallel()

	cat, err := NewRemoteCatalog(RemoteCatalogConfig{
		Name:       "test",
		Registry:   "ghcr.io",
		Repository: "myorg/scafctl",
		Logger:     logr.Discard(),
	})
	require.NoError(t, err)

	tests := []struct {
		name     string
		path     string
		wantOK   bool
		wantKind ArtifactKind
		wantName string
	}{
		{
			name:     "solution",
			path:     "myorg/scafctl/solutions/my-app",
			wantOK:   true,
			wantKind: ArtifactKindSolution,
			wantName: "my-app",
		},
		{
			name:     "provider",
			path:     "myorg/scafctl/providers/terraform",
			wantOK:   true,
			wantKind: ArtifactKindProvider,
			wantName: "terraform",
		},
		{
			name:     "auth handler",
			path:     "myorg/scafctl/auth-handlers/github",
			wantOK:   true,
			wantKind: ArtifactKindAuthHandler,
			wantName: "github",
		},
		{
			name:   "wrong prefix",
			path:   "other/repo/solutions/my-app",
			wantOK: false,
		},
		{
			name:   "no kind segment",
			path:   "myorg/scafctl/my-app",
			wantOK: false,
		},
		{
			name:   "unknown kind",
			path:   "myorg/scafctl/widgets/foo",
			wantOK: false,
		},
		{
			name:   "empty name after kind",
			path:   "myorg/scafctl/solutions/",
			wantOK: false,
		},
		{
			name:   "unrelated repo",
			path:   "completely/different/path",
			wantOK: false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d, ok := cat.parseRepositoryPath(tc.path)
			assert.Equal(t, tc.wantOK, ok)
			if tc.wantOK {
				assert.Equal(t, tc.wantKind, d.Kind)
				assert.Equal(t, tc.wantName, d.Name)
			}
		})
	}
}

func TestRemoteCatalog_parseRepositoryPath_EmptyRepository(t *testing.T) {
	t.Parallel()

	// When repository is empty, paths are just "kind-plural/name"
	cat, err := NewRemoteCatalog(RemoteCatalogConfig{
		Name:     "test",
		Registry: "localhost:5000",
		Logger:   logr.Discard(),
	})
	require.NoError(t, err)

	d, ok := cat.parseRepositoryPath("solutions/my-app")
	assert.True(t, ok)
	assert.Equal(t, ArtifactKindSolution, d.Kind)
	assert.Equal(t, "my-app", d.Name)

	_, ok = cat.parseRepositoryPath("just-name")
	assert.False(t, ok)
}

func BenchmarkRemoteCatalog_parseRepositoryPath(b *testing.B) {
	cat, err := NewRemoteCatalog(RemoteCatalogConfig{
		Name:       "bench",
		Registry:   "ghcr.io",
		Repository: "myorg/scafctl",
		Logger:     logr.Discard(),
	})
	require.NoError(b, err)

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		cat.parseRepositoryPath("myorg/scafctl/solutions/my-app")
	}
}

func TestListRepositories_ContextTimeout(t *testing.T) {
	t.Parallel()

	// Use an already-cancelled context so the timeout fires immediately
	// rather than waiting for the full DefaultHTTPTimeout.
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	cat := &RemoteCatalog{
		name:     "slow-registry",
		registry: "localhost:0",
		insecure: true,
		logger:   logr.Discard(),
		client:   &orasauth.Client{},
		enumerator: newOCICatalogEnumerator(enumeratorConfig{
			registry: "localhost:0",
			client:   &orasauth.Client{},
			logger:   logr.Discard(),
		}),
	}

	_, err := cat.ListRepositories(ctx)
	require.Error(t, err)
	assert.True(t, IsEnumerationNotSupported(err), "timeout should be reported as enumeration not supported, got: %v", err)
	assert.Contains(t, err.Error(), "timed out")
}

func TestListRepositories_EmptyAutoFallsBackToIndex(t *testing.T) {
	t.Parallel()

	// When API enumeration returns zero repos with "auto" strategy,
	// ListRepositories should try FetchIndex as a fallback.
	// Since there's no real registry, FetchIndex fails and we get an empty
	// result (not an error).
	cat := &RemoteCatalog{
		name:              "test-fallback",
		registry:          "localhost:0",
		repository:        "myorg",
		discoveryStrategy: config.DiscoveryStrategyAuto,
		insecure:          true,
		logger:            logr.Discard(),
		client:            &orasauth.Client{},
		enumerator:        &mockEnumerator{repos: []string{}},
	}

	result, err := cat.ListRepositories(t.Context())
	require.NoError(t, err)
	assert.Empty(t, result, "should return empty when both enumeration and index fallback yield nothing")
}

func TestListRepositories_EmptyAPINoFallback(t *testing.T) {
	t.Parallel()

	// With "api" strategy, empty enumeration should NOT fall back to index.
	cat := &RemoteCatalog{
		name:              "test-api-only",
		registry:          "localhost:0",
		repository:        "myorg",
		discoveryStrategy: config.DiscoveryStrategyAPI,
		insecure:          true,
		logger:            logr.Discard(),
		client:            &orasauth.Client{},
		enumerator:        &mockEnumerator{repos: []string{}},
	}

	result, err := cat.ListRepositories(t.Context())
	require.NoError(t, err)
	assert.Empty(t, result, "api-only should return empty without fallback")
}

// mockEnumerator returns a fixed set of repository paths.
type mockEnumerator struct {
	repos []string
	err   error
}

func (m *mockEnumerator) enumerate(_ context.Context) ([]string, error) {
	return m.repos, m.err
}

func TestListAllArtifacts_SearchFilter(t *testing.T) {
	t.Parallel()

	cat := &RemoteCatalog{
		name:       "test",
		registry:   "registry.example.com",
		repository: "myorg",
		logger:     logr.Discard(),
		client:     &orasauth.Client{},
		enumerator: &mockEnumerator{
			repos: []string{
				"myorg/solutions/starter-kit",
				"myorg/solutions/hello-world",
				"myorg/solutions/foo",
				"myorg/providers/terraform",
			},
		},
	}

	t.Run("no search returns all", func(t *testing.T) {
		t.Parallel()
		// listAllArtifacts will fail on tag fetch (no real registry),
		// but the discovered list will be filtered. We test the filter
		// by checking that it attempts all repos (errors are logged, not returned).
		infos, err := cat.listAllArtifacts(t.Context(), "")
		require.NoError(t, err)
		// All tag fetches fail silently, so we get empty results.
		assert.Empty(t, infos)
	})

	t.Run("search pattern filters before tag fetch", func(t *testing.T) {
		t.Parallel()
		ctx := WithSearchPattern(t.Context(), "starter*")
		infos, err := cat.listAllArtifacts(ctx, "")
		require.NoError(t, err)
		// Tags fail silently, but we can verify the method doesn't error.
		assert.Empty(t, infos)
	})

	t.Run("kind filter applied", func(t *testing.T) {
		t.Parallel()
		infos, err := cat.listAllArtifacts(t.Context(), ArtifactKindProvider)
		require.NoError(t, err)
		assert.Empty(t, infos)
	})

	t.Run("search with no matches returns nil", func(t *testing.T) {
		t.Parallel()
		ctx := WithSearchPattern(t.Context(), "nonexistent*")
		infos, err := cat.listAllArtifacts(ctx, "")
		require.NoError(t, err)
		assert.Nil(t, infos)
	})
}

func TestListAllArtifacts_ConcurrencyRespected(t *testing.T) {
	t.Parallel()

	// Create enough repos to exercise the worker pool.
	repos := make([]string, 20)
	for i := range repos {
		repos[i] = fmt.Sprintf("myorg/solutions/app-%d", i)
	}

	cat := &RemoteCatalog{
		name:       "test",
		registry:   "registry.example.com",
		repository: "myorg",
		logger:     logr.Discard(),
		client:     &orasauth.Client{},
		enumerator: &mockEnumerator{repos: repos},
	}

	// With 20 repos and no real registry, all tag fetches fail silently.
	// The test verifies no deadlock/panic with concurrent goroutines.
	infos, err := cat.listAllArtifacts(t.Context(), "")
	require.NoError(t, err)
	assert.Empty(t, infos) // all tag fetches fail
}

// mockClientUpdatableEnumerator implements both registryEnumerator and clientUpdatable.
type mockClientUpdatableEnumerator struct {
	repos  []string
	client *orasauth.Client
}

func (m *mockClientUpdatableEnumerator) enumerate(_ context.Context) ([]string, error) {
	return m.repos, nil
}

func (m *mockClientUpdatableEnumerator) setClient(client *orasauth.Client) {
	m.client = client
}

func TestSetClient_PropagatesClient(t *testing.T) {
	t.Parallel()

	originalClient := &orasauth.Client{}
	newClient := &orasauth.Client{}
	mockEnum := &mockClientUpdatableEnumerator{client: originalClient}

	cat := &RemoteCatalog{
		name:       "test",
		registry:   "registry.example.com",
		repository: "myorg",
		logger:     logr.Discard(),
		client:     originalClient,
		enumerator: mockEnum,
	}

	cat.SetClient(newClient)

	assert.Same(t, newClient, cat.client, "catalog client should be updated")
	assert.Same(t, newClient, mockEnum.client, "enumerator client should be propagated")
}

func TestSetClient_NonUpdatableEnumerator(t *testing.T) {
	t.Parallel()

	originalClient := &orasauth.Client{}
	newClient := &orasauth.Client{}

	cat := &RemoteCatalog{
		name:       "test",
		registry:   "registry.example.com",
		repository: "myorg",
		logger:     logr.Discard(),
		client:     originalClient,
		enumerator: &mockEnumerator{repos: nil},
	}

	// Should not panic when enumerator doesn't implement clientUpdatable.
	cat.SetClient(newClient)

	assert.Same(t, newClient, cat.client, "catalog client should be updated")
}

func TestLatestVersion(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		versions []string
		expected string
	}{
		{
			name:     "multiple versions",
			versions: []string{"0.1.0", "1.0.0", "0.9.0", "1.2.0", "1.1.0"},
			expected: "1.2.0",
		},
		{
			name:     "single version",
			versions: []string{"2.0.0"},
			expected: "2.0.0",
		},
		{
			name:     "empty",
			versions: nil,
			expected: "",
		},
		{
			name:     "prerelease lower than release",
			versions: []string{"1.0.0-rc.1", "1.0.0"},
			expected: "1.0.0",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var versions []*semver.Version
			for _, v := range tt.versions {
				versions = append(versions, semver.MustParse(v))
			}
			got := latestVersion(versions)
			if tt.expected == "" {
				assert.Nil(t, got)
			} else {
				require.NotNil(t, got)
				assert.Equal(t, tt.expected, got.String())
			}
		})
	}
}

func TestIsOCIAuthError(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		err      error
		expected bool
	}{
		{"nil error", nil, false},
		{"generic error", fmt.Errorf("network timeout"), false},
		{"401 status", fmt.Errorf("response status code 401: Unauthorized"), true},
		{"403 status", fmt.Errorf("response status code 403: denied"), true},
		{"nested 403", fmt.Errorf("failed to fetch: %w", fmt.Errorf("GET /token: response status code 403: denied: denied")), true},
		{"structured 401", &errcode.ErrorResponse{StatusCode: http.StatusUnauthorized}, true},
		{"wrapped structured 403", fmt.Errorf("listing: %w", &errcode.ErrorResponse{StatusCode: http.StatusForbidden}), true},
		{"structured 404", &errcode.ErrorResponse{StatusCode: http.StatusNotFound}, false},
		{"404 on port 56403", fmt.Errorf(`HEAD "https://127.0.0.1:56403/v2/p/manifests/1.0.0": response status code 404: Not Found`), false},
		{"404 on port 40100", fmt.Errorf(`HEAD "https://127.0.0.1:40100/v2/p/manifests/1.0.0": response status code 404: Not Found`), false},
		{"artifact named denied", fmt.Errorf(`HEAD "https://r/v2/providers/denied/manifests/1.0.0": response status code 404: Not Found`), false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.expected, isOCIAuthError(tt.err))
		})
	}

	assert.False(t, IsAuthError(nil))
	assert.True(t, IsAuthError(ErrCredentialsRejected))
	assert.True(t, IsAuthError(&AuthDegradedError{Registry: "ghcr.io"}))
	assert.True(t, IsAuthError(&errcode.ErrorResponse{StatusCode: http.StatusUnauthorized}))
	assert.False(t, IsAuthError(fmt.Errorf(`HEAD "https://127.0.0.1:56403/v2/p/manifests/1.0.0": response status code 404: Not Found`)))
}

func TestAnonymousClient_Insecure(t *testing.T) {
	t.Parallel()

	cat := &RemoteCatalog{
		name:     "test",
		registry: "localhost:5000",
		logger:   logr.Discard(),
		client:   &orasauth.Client{},
		insecure: true,
	}

	anonClient, release := cat.anonymousClient()
	require.NotNil(t, anonClient)
	require.NotNil(t, release)
	// The anonymous client should have a private transport for insecure mode.
	require.NotNil(t, anonClient.Client)
	assert.NotSame(t, retry.DefaultClient, anonClient.Client)
	assert.IsType(t, &http.Transport{}, anonClient.Client.Transport)
	assert.Nil(t, anonClient.Credential, "the anonymous client must not carry credentials")
	release()
}

// TestAnonymousClient_InsecureReleaseClosesIdleConnections verifies that the
// release func closes the keep-alive connections of the private insecure
// transport, so repeated fallbacks do not accumulate idle sockets.
func TestAnonymousClient_InsecureReleaseClosesIdleConnections(t *testing.T) {
	t.Parallel()

	closed := make(chan struct{}, 1)
	ts := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	ts.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateClosed {
			select {
			case closed <- struct{}{}:
			default:
			}
		}
	}
	ts.StartTLS()
	t.Cleanup(ts.Close)

	cat := &RemoteCatalog{name: "test", registry: "localhost", logger: logr.Discard(), client: &orasauth.Client{}, insecure: true}
	anonClient, release := cat.anonymousClient()

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, ts.URL, nil)
	require.NoError(t, err)
	resp, err := anonClient.Client.Do(req)
	require.NoError(t, err)
	_, _ = io.Copy(io.Discard, resp.Body)
	require.NoError(t, resp.Body.Close())

	select {
	case <-closed:
		t.Fatal("connection closed before release; keep-alive was not in effect")
	default:
	}

	release()

	select {
	case <-closed:
	case <-time.After(5 * time.Second):
		t.Fatal("release did not close the idle connection")
	}
}

func TestAnonymousClient_Secure(t *testing.T) {
	t.Parallel()

	cat := &RemoteCatalog{
		name:     "test",
		registry: "ghcr.io",
		logger:   logr.Discard(),
		client:   &orasauth.Client{},
		insecure: false,
	}

	anonClient, release := cat.anonymousClient()
	require.NotNil(t, anonClient)
	require.NotNil(t, release)
	assert.Same(t, retry.DefaultClient, anonClient.Client, "the secure client shares the process-wide retry client")
	// Releasing must be a no-op: the shared client's connections belong to
	// every other caller in the process.
	release()
}

func TestAuthHandlerUsed(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		handler  string
		expected string
	}{
		{name: "github handler", handler: "github", expected: "github"},
		{name: "empty handler", handler: "", expected: ""},
		{name: "custom handler", handler: "entra", expected: "entra"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			cat := &RemoteCatalog{
				name:            "test",
				registry:        "ghcr.io",
				logger:          logr.Discard(),
				client:          &orasauth.Client{},
				authHandlerUsed: tt.handler,
			}
			assert.Equal(t, tt.expected, cat.AuthHandlerUsed())
		})
	}
}

func TestCredentialSource(t *testing.T) {
	t.Parallel()

	t.Run("returns set value", func(t *testing.T) {
		t.Parallel()
		cat := &RemoteCatalog{
			logger: logr.Discard(),
			client: &orasauth.Client{},
		}
		cat.credentialSource.Store("docker credential helper (desktop)")
		assert.Equal(t, "docker credential helper (desktop)", cat.CredentialSource())
	})

	t.Run("returns empty when unset", func(t *testing.T) {
		t.Parallel()
		cat := &RemoteCatalog{
			logger: logr.Discard(),
			client: &orasauth.Client{},
		}
		assert.Empty(t, cat.CredentialSource())
	})
}

func TestDiscoveredArtifact_ToAnnotations(t *testing.T) {
	t.Parallel()

	t.Run("populates all non-empty fields", func(t *testing.T) {
		t.Parallel()
		d := DiscoveredArtifact{
			Name:        "my-app",
			DisplayName: "My Application",
			Description: "A test app",
			Category:    "deployment",
			Tags:        []string{"go", "cloud"},
			Source:      "https://github.com/example/my-app",
			Annotations: map[string]string{"team": "platform"},
		}
		ann := d.ToAnnotations()
		assert.Equal(t, "My Application", ann[AnnotationDisplayName])
		assert.Equal(t, "A test app", ann[AnnotationDescription])
		assert.Equal(t, "deployment", ann[AnnotationCategory])
		assert.Equal(t, "go,cloud", ann[AnnotationTags])
		assert.Equal(t, "https://github.com/example/my-app", ann[AnnotationSource])
		assert.Equal(t, "platform", ann["team"])
	})

	t.Run("omits empty fields", func(t *testing.T) {
		t.Parallel()
		d := DiscoveredArtifact{
			Name:        "bare",
			DisplayName: "Bare App",
		}
		ann := d.ToAnnotations()
		assert.Equal(t, "Bare App", ann[AnnotationDisplayName])
		assert.NotContains(t, ann, AnnotationDescription)
		assert.NotContains(t, ann, AnnotationCategory)
		assert.NotContains(t, ann, AnnotationTags)
	})

	t.Run("user annotations do not override engine keys", func(t *testing.T) {
		t.Parallel()
		d := DiscoveredArtifact{
			Name:        "conflict",
			DisplayName: "Engine Name",
			Annotations: map[string]string{AnnotationDisplayName: "User Name", "custom": "value"},
		}
		ann := d.ToAnnotations()
		assert.Equal(t, "Engine Name", ann[AnnotationDisplayName], "engine-set key must win")
		assert.Equal(t, "value", ann["custom"])
	})

	t.Run("returns empty map when no metadata", func(t *testing.T) {
		t.Parallel()
		d := DiscoveredArtifact{Name: "empty"}
		ann := d.ToAnnotations()
		assert.Empty(t, ann)
	})
}

func TestIsOCIServerError(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		err      error
		expected bool
	}{
		{"nil error", nil, false},
		{"generic error", fmt.Errorf("network timeout"), false},
		{"401 is not server error", fmt.Errorf("response status code 401"), false},
		{"500 status", fmt.Errorf("response status code 500"), true},
		{"INTERNAL_SERVER_ERROR keyword", fmt.Errorf("INTERNAL_SERVER_ERROR"), true},
		{"nested 500", fmt.Errorf("failed: %w", fmt.Errorf("response status code 500: error")), true},
		{"port 5000 is not server error", fmt.Errorf("connect to localhost:5000 failed"), false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.expected, isOCIServerError(tt.err))
		})
	}
}

func TestWrapWithCredentialHint(t *testing.T) {
	t.Parallel()

	t.Run("nil error returns nil", func(t *testing.T) {
		t.Parallel()
		cat := &RemoteCatalog{logger: logr.Discard()}
		assert.NoError(t, cat.wrapWithCredentialHint(nil))
	})

	t.Run("non-500 error passes through", func(t *testing.T) {
		t.Parallel()
		cat := &RemoteCatalog{logger: logr.Discard()}
		cat.credentialSource.Store("docker config static auth")
		original := fmt.Errorf("network timeout")
		result := cat.wrapWithCredentialHint(original)
		assert.Equal(t, original, result)
	})

	t.Run("500 with anonymous creds passes through", func(t *testing.T) {
		t.Parallel()
		cat := &RemoteCatalog{logger: logr.Discard()}
		// no credential source stored → anonymous
		original := fmt.Errorf("response status code 500")
		result := cat.wrapWithCredentialHint(original)
		assert.Equal(t, original, result)
	})

	t.Run("500 with credentials adds hint", func(t *testing.T) {
		t.Parallel()
		cat := &RemoteCatalog{logger: logr.Discard()}
		cat.credentialSource.Store("docker config static auth")
		original := fmt.Errorf("response status code 500")
		result := cat.wrapWithCredentialHint(original)
		assert.ErrorIs(t, result, original)
		assert.Contains(t, result.Error(), "hint:")
		assert.Contains(t, result.Error(), "docker config static auth")
		assert.Contains(t, result.Error(), "expired")
	})
}

func TestAuthHandlerPrecedenceOverDockerConfig(t *testing.T) {
	t.Parallel()

	// Set up a credential store with static Docker config creds for the same host.
	credStore := &CredentialStore{
		config: &dockerConfig{
			Auths: map[string]dockerAuthEntry{
				"myregistry.azurecr.io": {
					Username: "stale-user",
					Password: "stale-password",
				},
			},
		},
		logger: logr.Discard(),
	}

	// Set up auth registry so BridgeAuthToRegistry can resolve the username in CLI mode.
	mockHandler := auth.NewMockHandler("entra")
	mockHandler.StatusResult = &auth.Status{Authenticated: true}
	mockHandler.GetTokenResult = &auth.Token{AccessToken: "fresh-entra-token", TokenType: "Bearer"}

	cat, err := NewRemoteCatalog(RemoteCatalogConfig{
		Name:            "test",
		Registry:        "myregistry.azurecr.io",
		Repository:      "org/repo",
		CredentialStore: credStore,
		AuthHandler:     mockHandler,
		Logger:          logr.Discard(),
	})
	require.NoError(t, err)
	require.NotNil(t, cat.client.Credential)

	ctx := configureAuthRegistry(t, context.Background(), mockHandler)
	// Call the credential function and verify the auth handler is used, not Docker config.
	cred, err := cat.client.Credential(ctx, "myregistry.azurecr.io")
	require.NoError(t, err)
	assert.Equal(t, "fresh-entra-token", cred.Password, "auth handler token should take precedence over Docker config")
	assert.Equal(t, "entra auth handler token", cat.CredentialSource(), "credential source should indicate auth handler")
}

func TestAuthHandlerFallsBackToCredentialStore(t *testing.T) {
	t.Parallel()

	// Set up a credential store with valid static Docker config creds.
	credStore := &CredentialStore{
		config: &dockerConfig{
			Auths: map[string]dockerAuthEntry{
				"myregistry.azurecr.io": {
					Username: "docker-user",
					Password: "docker-password",
				},
			},
		},
		logger: logr.Discard(),
	}

	mockHandler := auth.NewMockHandler("entra")
	mockHandler.GetTokenResult = &auth.Token{AccessToken: "", TokenType: "Bearer"}
	mockHandler.GetTokenErr = fmt.Errorf("token expired")

	cat, err := NewRemoteCatalog(RemoteCatalogConfig{
		Name:            "test",
		Registry:        "myregistry.azurecr.io",
		Repository:      "org/repo",
		CredentialStore: credStore,
		AuthHandler:     mockHandler,
		Logger:          logr.Discard(),
	})
	require.NoError(t, err)
	ctx := configureAuthRegistry(t, context.Background(), mockHandler)
	// When auth handler fails, credential store should be used.
	cred, err := cat.client.Credential(ctx, "myregistry.azurecr.io")
	require.NoError(t, err)
	assert.Equal(t, "docker-user", cred.Username, "should fall back to Docker config when auth handler fails")
	assert.Equal(t, "docker-password", cred.Password)
	assert.Equal(t, "docker config static auth", cat.CredentialSource())
}

func TestIsNetworkError(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want bool
	}{
		{
			name: "nil error",
			err:  nil,
			want: false,
		},
		{
			name: "context canceled is not a network error",
			err:  context.Canceled,
			want: false,
		},
		{
			name: "wrapped context canceled is not a network error",
			err:  fmt.Errorf("resolving: %w", context.Canceled),
			want: false,
		},
		{
			name: "context deadline exceeded is a network error",
			err:  context.DeadlineExceeded,
			want: true,
		},
		{
			name: "dns error",
			err:  &net.DNSError{Err: "no such host", Name: "ghcr.io", IsNotFound: true},
			want: true,
		},
		{
			name: "wrapped dns error",
			err:  fmt.Errorf("resolving manifest: %w", &net.DNSError{Err: "no such host", Name: "ghcr.io"}),
			want: true,
		},
		{
			name: "op error",
			err:  &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connection refused")},
			want: true,
		},
		{
			name: "url error wrapping op error",
			err: &url.Error{
				Op:  "Get",
				URL: "https://ghcr.io/v2/",
				Err: &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connection refused")},
			},
			want: true,
		},
		{
			name: "timeout net.Error",
			err:  fakeTimeoutError{},
			want: true,
		},
		{
			name: "opaque dial tcp string",
			err:  errors.New("Get \"https://ghcr.io/v2/\": dial tcp: lookup ghcr.io: no such host"),
			want: true,
		},
		{
			name: "opaque connection refused string",
			err:  errors.New("connection refused"),
			want: true,
		},
		{
			name: "unrelated error",
			err:  errors.New("unexpected status code 404"),
			want: false,
		},
		{
			name: "ArtifactNotFoundError is not a network error",
			err:  &ArtifactNotFoundError{Reference: Reference{Name: "test"}},
			want: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, isNetworkError(tt.err))
		})
	}
}

// fakeTimeoutError implements net.Error with Timeout() == true, simulating an
// opaque transport error that only reveals itself as network-related via the
// net.Error interface rather than a concrete DNSError/OpError/url.Error type.
type fakeTimeoutError struct{}

func (fakeTimeoutError) Error() string   { return "fake: i/o timeout" }
func (fakeTimeoutError) Timeout() bool   { return true }
func (fakeTimeoutError) Temporary() bool { return true }

func TestRemoteCatalog_remoteRefToLocalRef(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		registry   string
		repository string
		wantRemote string // Remote is the base catalog origin, not the full repo path
	}{
		{name: "base with repository", registry: "ghcr.io", repository: "myorg/scafctl", wantRemote: "ghcr.io/myorg/scafctl"},
		{name: "no repository", registry: "ghcr.io", repository: "", wantRemote: "ghcr.io"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			cat, err := NewRemoteCatalog(RemoteCatalogConfig{
				Registry:   tt.registry,
				Repository: tt.repository,
				Logger:     logr.Discard(),
			})
			require.NoError(t, err)

			got := cat.remoteRefToLocalRef(Reference{Kind: ArtifactKindSolution, Name: "demo", Version: semver.MustParse("1.0.0")})
			assert.Equal(t, tt.wantRemote, got.Remote)
			assert.False(t, got.Built, "a copied local ref must never be marked built")
		})
	}
}

func TestRemoteCatalog_remoteRefToLocalRefPreservesIdentity(t *testing.T) {
	t.Parallel()

	cat, err := NewRemoteCatalog(RemoteCatalogConfig{
		Registry:   "ghcr.io",
		Repository: "myorg/scafctl",
		Logger:     logr.Discard(),
	})
	require.NoError(t, err)

	version := semver.MustParse("1.2.3")
	ref := Reference{
		Kind:    ArtifactKindSolution,
		Name:    "demo",
		Version: version,
		Digest:  "sha256:abc123",
		Built:   true, // must be cleared; the copy is a cached remote artifact
	}

	got := cat.remoteRefToLocalRef(ref)

	// Identity fields are carried over unchanged.
	assert.Equal(t, ArtifactKindSolution, got.Kind)
	assert.Equal(t, "demo", got.Name)
	assert.Equal(t, version, got.Version)
	assert.Equal(t, "sha256:abc123", got.Digest)

	// Provenance fields are rewritten.
	assert.Equal(t, "ghcr.io/myorg/scafctl", got.Remote)
	assert.False(t, got.Built)

	// The input reference is not mutated.
	assert.Equal(t, true, ref.Built)
	assert.Equal(t, "", ref.Remote)
}

func TestResolveLocalTarget(t *testing.T) {
	t.Parallel()

	source := Reference{
		Kind:    ArtifactKindSolution,
		Name:    "src",
		Version: semver.MustParse("1.0.0"),
		Remote:  "ghcr.io/myorg/solutions/src",
	}

	t.Run("empty target returns the source unchanged", func(t *testing.T) {
		t.Parallel()
		got, err := ResolveLocalTarget(source, "")
		require.NoError(t, err)
		assert.Equal(t, source, got)
	})

	t.Run("name@version derives a versioned target inheriting the kind", func(t *testing.T) {
		t.Parallel()
		got, err := ResolveLocalTarget(source, "demo@2.1.0")
		require.NoError(t, err)
		assert.Equal(t, ArtifactKindSolution, got.Kind)
		assert.Equal(t, "demo", got.Name)
		require.NotNil(t, got.Version)
		assert.Equal(t, "2.1.0", got.Version.String())
		assert.False(t, got.HasDigest())
	})

	t.Run("does not mutate the source", func(t *testing.T) {
		t.Parallel()
		orig := source
		_, err := ResolveLocalTarget(source, "demo@2.1.0")
		require.NoError(t, err)
		assert.Equal(t, orig, source)
	})

	t.Run("bare name is rejected", func(t *testing.T) {
		t.Parallel()
		_, err := ResolveLocalTarget(source, "demo")
		require.Error(t, err)
		var e *InvalidReferenceError
		require.ErrorAs(t, err, &e)
	})

	t.Run("digest pin is rejected", func(t *testing.T) {
		_, err := ResolveLocalTarget(source, "demo@sha256:abc")
		require.Error(t, err)
		var e *InvalidReferenceError
		require.ErrorAs(t, err, &e)
	})

	t.Run("latest alias is rejected as a bare name", func(t *testing.T) {
		_, err := ResolveLocalTarget(source, "demo@latest")
		require.Error(t, err)
		var e *InvalidReferenceError
		require.ErrorAs(t, err, &e)
	})

	t.Run("missing version after @ is rejected", func(t *testing.T) {
		_, err := ResolveLocalTarget(source, "demo@")
		require.Error(t, err)
		var e *InvalidReferenceError
		require.ErrorAs(t, err, &e)
	})

	t.Run("invalid version is rejected", func(t *testing.T) {
		_, err := ResolveLocalTarget(source, "demo@not-a-version")
		require.Error(t, err)
		var e *InvalidReferenceError
		require.ErrorAs(t, err, &e)
	})

	t.Run("empty name is rejected", func(t *testing.T) {
		_, err := ResolveLocalTarget(source, "@1.0.0")
		require.Error(t, err)
		var e *InvalidReferenceError
		require.ErrorAs(t, err, &e)
	})

	t.Run("source digest is preserved when no rename", func(t *testing.T) {
		digSource := Reference{Kind: ArtifactKindProvider, Name: "p", Digest: "sha256:abc", Remote: "ghcr.io/x"}
		got, err := ResolveLocalTarget(digSource, "")
		require.NoError(t, err)
		assert.Equal(t, digSource, got)
	})
}

func TestResolveHintAuthProvider(t *testing.T) {
	t.Parallel()

	cfg := &config.Config{
		Auth: config.GlobalAuthConfig{
			CustomOAuth2: []config.CustomOAuth2Config{
				{Name: "custom-idp", Registry: "registry.example.com"},
			},
		},
		Catalogs: []config.CatalogConfig{
			{Name: "team-a", URL: "oci://ghcr.io/team-a", AuthProvider: "github@team-a"},
			{Name: "team-b", URL: "oci://ghcr.io/team-b", AuthProvider: "github@team-b"},
			{Name: "team-b-sub", URL: "oci://ghcr.io/team-b/sub", AuthProvider: "github@sub"},
			{Name: "team-default", URL: "oci://ghcr.io/team-default", AuthProvider: "github"},
			{Name: "anon-cat", URL: "oci://registry.example.com/public"},
			{Name: "single-host", URL: "oci://artifacts.example.com/org", AuthProvider: "entra"},
		},
	}

	var nilCatalog *RemoteCatalog
	assert.Empty(t, nilCatalog.AuthHandlerName())

	authCtx := configureAuthRegistry(t, context.Background(), auth.NewMockHandler("github"))
	resolvedHandler, err := auth.GetHandler(authCtx, "github@team-b")
	require.NoError(t, err)
	rc, err := NewRemoteCatalog(RemoteCatalogConfig{
		Name:        "team-b",
		Registry:    "ghcr.io",
		Repository:  "team-b",
		AuthHandler: resolvedHandler,
		Logger:      logr.Discard(),
	})
	require.NoError(t, err)
	assert.Equal(t, "github", rc.AuthHandlerName())

	assert.Equal(t, "explicit-h", ResolveHintAuthProvider(cfg, "ghcr.io", "", "team-a", "explicit-h", ""))
	assert.Equal(t, "github@override", ResolveHintAuthProvider(cfg, "ghcr.io", "/v2/_catalog", "team-a", "github@override", ""))
	assert.Equal(t, "github@default", ResolveHintAuthProvider(cfg, "ghcr.io", "/v2/_catalog", "team-a", "github@default", ""))
	assert.Equal(t, "github@default", ResolveHintAuthProvider(cfg, "ghcr.io", "/v2/_catalog", "team-a", "github@built-in", ""))
	assert.Equal(t, "github@team-b", ResolveHintAuthProvider(cfg, "ghcr.io", "/v2/_catalog", "team-b", rc.AuthHandlerName(), ""))
	assert.Equal(t, "github@ci", ResolveHintAuthProvider(cfg, "ghcr.io", "/v2/_catalog", "team-b", rc.AuthHandlerName(), "ci"))
	assert.Equal(t, "github@default", ResolveHintAuthProvider(cfg, "ghcr.io", "/v2/_catalog", "team-b", rc.AuthHandlerName(), "default"))
	assert.Equal(t, "github@default", ResolveHintAuthProvider(cfg, "ghcr.io", "/v2/_catalog", "team-b", rc.AuthHandlerName(), "built-in"))
	assert.Equal(t, "github@team-b", ResolveHintAuthProvider(cfg, "ghcr.io", "/v2/team-b/solutions/app/manifests/1.0.0", "", rc.AuthHandlerName(), ""))
	assert.Equal(t, "github", ResolveHintAuthProvider(cfg, "ghcr.io", "/v2/_catalog", "", rc.AuthHandlerName(), ""))
	assert.Equal(t, "github", ResolveHintAuthProvider(cfg, "ghcr.io", "/v2/_catalog", "team-default", rc.AuthHandlerName(), ""))
	assert.Equal(t, "github@team-b", ResolveHintAuthProvider(cfg, "ghcr.io", "/v2/_catalog", "team-b", "", ""))
	assert.Equal(t, "github@ci", ResolveHintAuthProvider(cfg, "ghcr.io", "/v2/_catalog", "team-b", "", "ci"))
	assert.Equal(t, "github@default", ResolveHintAuthProvider(cfg, "ghcr.io", "/v2/_catalog", "team-b", "", "default"))
	assert.Equal(t, "github@team-b", ResolveHintAuthProvider(cfg, "ghcr.io", "", "oci://ghcr.io/team-b", "", ""))
	assert.Equal(t, "github@sub", ResolveHintAuthProvider(cfg, "ghcr.io", "/v2/team-b/sub/solutions/app/manifests/1.0.0", "", "", ""))
	assert.Equal(t, "github@team-b", ResolveHintAuthProvider(cfg, "ghcr.io", "/v2/team-b/solutions/app/manifests/1.0.0", "", "", ""))
	assert.Equal(t, "github", ResolveHintAuthProvider(cfg, "ghcr.io", "/v2/_catalog", "", "", ""))
	assert.Equal(t, "custom-idp", ResolveHintAuthProvider(cfg, "registry.example.com", "/v2/_catalog", "anon-cat", "", ""))
	assert.Equal(t, "entra", ResolveHintAuthProvider(cfg, "artifacts.example.com", "/v2/_catalog", "", "", ""))
	assert.Equal(t, "github", ResolveHintAuthProvider(nil, "ghcr.io", "/v2/_catalog", "team-b", "", ""))
	assert.Equal(t, "github", ResolveHintAuthProvider(nil, "ghcr.io", "/v2/_catalog", "team-b", rc.AuthHandlerName(), ""))
	assert.Equal(t, "github@ci", ResolveHintAuthProvider(nil, "ghcr.io", "/v2/_catalog", "team-b", rc.AuthHandlerName(), "ci"))

	// Request context extraction and handler activeProfile interactions.
	assert.Empty(t, RequestAuthProfileFromContext(context.Background()))
	assert.Equal(t, "ci", RequestAuthProfileFromContext(auth.WithGlobalProfile(context.Background(), "ci")))
	assert.Equal(t, "default", RequestAuthProfileFromContext(auth.WithGlobalProfile(context.Background(), "default")))
	assert.Equal(t, "default", RequestAuthProfileFromContext(auth.WithProfileResolved(context.Background())))
	assert.Equal(t, "per-call", RequestAuthProfileFromContext(auth.WithProfile(auth.WithGlobalProfile(context.Background(), "ci"), "per-call")))

	cfgWithActive := &config.Config{
		Auth: config.GlobalAuthConfig{
			GitHub: &config.GitHubAuthConfig{ActiveProfile: "work"},
		},
		Catalogs: append(append([]config.CatalogConfig{}, cfg.Catalogs...), config.CatalogConfig{
			Name: "team-builtin", URL: "oci://ghcr.io/team-builtin", AuthProvider: "github@default",
		}),
	}
	assert.Equal(t, "github@default", ResolveHintAuthProvider(cfgWithActive, "ghcr.io", "/v2/_catalog", "team-b", rc.AuthHandlerName(), "default"))
	assert.Equal(t, "github@default", ResolveHintAuthProvider(cfgWithActive, "ghcr.io", "/v2/_catalog", "team-builtin", rc.AuthHandlerName(), ""))
	assert.Equal(t, "github@default", ResolveHintAuthProvider(cfgWithActive, "ghcr.io", "/v2/_catalog", "team-builtin", "", ""))
	assert.Equal(t, "scafctl auth login github --auth-profile default", FormatAuthLoginCommand("scafctl", "github@default"))
	assert.Equal(t, "scafctl auth login github --auth-profile default", FormatAuthLoginCommand("scafctl", "github@built-in"))
	assert.Equal(t, "scafctl auth login github --auth-profile ci", FormatAuthLoginCommand("scafctl", "github@ci"))
	assert.Equal(t, "scafctl auth login github", FormatAuthLoginCommand("scafctl", "github"))
}
