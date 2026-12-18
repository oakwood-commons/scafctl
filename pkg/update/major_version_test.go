// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package update

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/oakwood-commons/scafctl/pkg/paths"
	"github.com/oakwood-commons/scafctl/pkg/settings"
)

type recordingBackend struct {
	mu       sync.Mutex
	releases []Release
	assets   map[string][]byte
	calls    []ResolveOptions
	errOnSeq map[int]error // 1-based call index -> error
}

func (b *recordingBackend) Latest(_ context.Context, opts ResolveOptions) (*Release, error) {
	b.mu.Lock()
	b.calls = append(b.calls, opts)
	seq := len(b.calls)
	err := b.errOnSeq[seq]
	b.mu.Unlock()
	if err != nil {
		return nil, err
	}

	if trimmed := strings.TrimSpace(opts.TargetVersion); trimmed != "" {
		norm := NormalizeVersion(trimmed)
		for i := range b.releases {
			if b.releases[i].Draft {
				continue
			}
			if NormalizeVersion(b.releases[i].Version) == norm || b.releases[i].Tag == trimmed {
				r := b.releases[i]
				return &r, nil
			}
		}
		return nil, fmt.Errorf("release %q not found", trimmed)
	}

	filtered, filterErr := FilterAndSortReleases(b.releases, opts.VersionConstraint, opts.IncludePreReleases)
	if filterErr != nil {
		return nil, filterErr
	}
	if len(filtered) == 0 {
		return nil, ErrNoMatchingRelease
	}
	return &filtered[0], nil
}

func (b *recordingBackend) ListReleases(_ context.Context, opts ListOptions) ([]Release, error) {
	return FilterAndSortReleases(b.releases, opts.VersionConstraint, opts.IncludePreReleases)
}

func (b *recordingBackend) Download(_ context.Context, asset Asset, dst io.Writer) error {
	if data, ok := b.assets[asset.Name]; ok {
		_, err := dst.Write(data)
		return err
	}
	return fmt.Errorf("asset %q not found", asset.Name)
}

func (b *recordingBackend) callSnapshot() []ResolveOptions {
	b.mu.Lock()
	defer b.mu.Unlock()
	cp := make([]ResolveOptions, len(b.calls))
	copy(cp, b.calls)
	return cp
}

func TestDefaultSameMajorConstraint(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		current string
		want    string
	}{
		{name: "zero minor release", current: "0.48.0", want: "< 1.0.0-0"},
		{name: "zero v-prefixed prerelease", current: "v0.1.0-alpha.2", want: "< 1.0.0-0"},
		{name: "major 1 stable", current: "1.2.0", want: ">= 1.0.0-0, < 2.0.0-0"},
		{name: "major 1 prerelease", current: "1.0.0-alpha.5", want: ">= 1.0.0-0, < 2.0.0-0"},
		{name: "major 2 v-prefixed", current: "v2.5.3", want: ">= 2.0.0-0, < 3.0.0-0"},
		{name: "dev placeholder", current: "dev", want: ""},
		{name: "unknown placeholder", current: "unknown", want: ""},
		{name: "nightly placeholder", current: "v0.0.0-nightly", want: ""},
		{name: "empty version", current: "", want: ""},
		{name: "unparseable version", current: "snapshot-abc123", want: ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.want, defaultSameMajorConstraint(tt.current))
		})
	}

	t.Run("Masterminds/semver FilterAndSortReleases semantics", func(t *testing.T) {
		t.Parallel()
		all := []Release{
			{Tag: "v2.0.0", Version: "2.0.0"},
			{Tag: "v2.0.0-alpha.1", Version: "2.0.0-alpha.1", Prerelease: true},
			{Tag: "v1.3.0-alpha.1", Version: "1.3.0-alpha.1", Prerelease: true},
			{Tag: "v1.2.0", Version: "1.2.0"},
			{Tag: "v1.0.0", Version: "1.0.0"},
			{Tag: "v1.0.0-rc.1", Version: "1.0.0-rc.1", Prerelease: true},
			{Tag: "v1.0.0-alpha.5", Version: "1.0.0-alpha.5", Prerelease: true},
			{Tag: "v0.49.0", Version: "0.49.0"},
			{Tag: "v0.49.0-rc.1", Version: "0.49.0-rc.1", Prerelease: true},
			{Tag: "v0.48.0", Version: "0.48.0"},
		}

		// 0.x stable stays on 0.x stable, never pulls 1.0.0-alpha.1 or 1.0.0.
		got0Stable, err := FilterAndSortReleases(all, defaultSameMajorConstraint("0.48.0"), false)
		require.NoError(t, err)
		require.Len(t, got0Stable, 2)
		assert.Equal(t, "0.49.0", got0Stable[0].Version)

		// 0.x with includePre stays below 1.0.0-0 (rejects 1.0.0-alpha.1).
		got0Pre, err := FilterAndSortReleases(all, defaultSameMajorConstraint("0.48.0"), true)
		require.NoError(t, err)
		require.Len(t, got0Pre, 3)
		assert.Equal(t, "0.49.0", got0Pre[0].Version)
		for _, r := range got0Pre {
			assert.False(t, strings.HasPrefix(r.Version, "1."), "0.x constraint must reject %s", r.Version)
		}

		// 1.x stable stays on stable 1.x (ignores 1.3.0-alpha.1, 2.0.0-alpha.1, 2.0.0).
		got1Stable, err := FilterAndSortReleases(all, defaultSameMajorConstraint("1.0.0"), false)
		require.NoError(t, err)
		require.Len(t, got1Stable, 2)
		assert.Equal(t, "1.2.0", got1Stable[0].Version)
		assert.Equal(t, "1.0.0", got1Stable[1].Version)

		// 1.0.0-alpha.5 sticky prerelease tracks 1.x prereleases and GA, never pulling 2.0.0-alpha.1.
		preOnly1x := []Release{
			{Tag: "v2.0.0-alpha.1", Version: "2.0.0-alpha.1", Prerelease: true},
			{Tag: "v1.0.0-rc.1", Version: "1.0.0-rc.1", Prerelease: true},
			{Tag: "v1.0.0-alpha.5", Version: "1.0.0-alpha.5", Prerelease: true},
			{Tag: "v0.49.0", Version: "0.49.0"},
		}
		got1Pre, err := FilterAndSortReleases(preOnly1x, defaultSameMajorConstraint("1.0.0-alpha.5"), true)
		require.NoError(t, err)
		require.Len(t, got1Pre, 2)
		assert.Equal(t, "1.0.0-rc.1", got1Pre[0].Version)
		assert.Equal(t, "1.0.0-alpha.5", got1Pre[1].Version)
	})
}

func TestUpdater_SameMajorDiscovery_FastPathAndBreakingNotice(t *testing.T) {
	t.Setenv("GH_TOKEN", "")
	t.Setenv("GITHUB_TOKEN", "")

	t.Run("fast 1-call /releases/latest path when latest is same major", func(t *testing.T) {
		var latestHits atomic.Int32
		var listHits atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/repos/oakwood-commons/scafctl/releases/latest":
				latestHits.Add(1)
				_ = json.NewEncoder(w).Encode(map[string]any{"tag_name": "v1.3.0"})
			case "/repos/oakwood-commons/scafctl/releases":
				listHits.Add(1)
				_ = json.NewEncoder(w).Encode([]map[string]any{{"tag_name": "v1.3.0"}})
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer srv.Close()

		ctx := allowLoopbackCtx(context.Background())
		u, err := NewUpdater(&Config{
			BinaryName:     "scafctl",
			CurrentVersion: "1.2.0",
			GitHub: &GitHubConfig{
				Owner:                "oakwood-commons",
				Repo:                 "scafctl",
				APIBaseURL:           srv.URL,
				DisableGHCLIFallback: true,
			},
		}, WithExecutableInspector(func(_ string) (ExecutableInfo, error) {
			return ExecutableInfo{ResolvedPath: "/usr/local/bin/scafctl"}, nil
		}))
		require.NoError(t, err)

		res, err := u.Check(ctx, CheckOptions{})
		require.NoError(t, err)
		assert.Equal(t, "1.3.0", res.LatestVersion)
		assert.True(t, res.UpdateAvailable)
		assert.Empty(t, res.NewerMajorVersion)
		assert.Equal(t, int32(1), latestHits.Load(), "must use single /releases/latest call")
		assert.Equal(t, int32(0), listHits.Load(), "must not fall back to /releases list on same-major match")
	})

	t.Run("2-call path surfaces NewerMajorVersion when newer major exists", func(t *testing.T) {
		var latestHits atomic.Int32
		var listHits atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/repos/oakwood-commons/scafctl/releases/latest":
				latestHits.Add(1)
				_ = json.NewEncoder(w).Encode(map[string]any{"tag_name": "v2.0.0"})
			case "/repos/oakwood-commons/scafctl/releases":
				listHits.Add(1)
				_ = json.NewEncoder(w).Encode([]map[string]any{
					{"tag_name": "v2.0.0"},
					{"tag_name": "v1.3.0"},
					{"tag_name": "v1.2.0"},
				})
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer srv.Close()

		ctx := allowLoopbackCtx(context.Background())
		cfg := &Config{
			BinaryName:     "scafctl",
			CurrentVersion: "1.2.0",
			GitHub: &GitHubConfig{
				Owner:                "oakwood-commons",
				Repo:                 "scafctl",
				APIBaseURL:           srv.URL,
				DisableGHCLIFallback: true,
			},
		}
		u, err := NewUpdater(cfg, WithExecutableInspector(func(_ string) (ExecutableInfo, error) {
			return ExecutableInfo{ResolvedPath: "/usr/local/bin/scafctl"}, nil
		}))
		require.NoError(t, err)

		res, err := u.Check(ctx, CheckOptions{})
		require.NoError(t, err)
		assert.Equal(t, "1.3.0", res.LatestVersion)
		assert.True(t, res.UpdateAvailable)
		assert.Equal(t, "2.0.0", res.NewerMajorVersion)
		assert.Equal(t, int32(1), latestHits.Load())
		assert.Equal(t, int32(1), listHits.Load())

		// LatestVersionNonInteractive also resolves same-major 1.3.0.
		latest, err := LatestVersionNonInteractive(ctx, cfg)
		require.NoError(t, err)
		assert.Equal(t, "1.3.0", latest)

		// ListVersions still includes next-major 2.0.0 when no explicit VersionConstraint is set.
		entries, err := u.ListVersions(ctx, ListVersionsOptions{})
		require.NoError(t, err)
		require.Len(t, entries, 3)
		assert.Equal(t, "2.0.0", entries[0].Version)
	})

	t.Run("0.x stays below 1.0.0-0 and reports 1.0.0 as NewerMajorVersion", func(t *testing.T) {
		fb := &recordingBackend{
			releases: []Release{
				{Tag: "v1.0.0", Version: "1.0.0"},
				{Tag: "v0.49.0", Version: "0.49.0"},
				{Tag: "v0.48.0", Version: "0.48.0"},
			},
		}
		u, err := NewUpdater(&Config{
			BinaryName:     "scafctl",
			CurrentVersion: "0.48.0",
			Backend:        fb,
		}, WithExecutableInspector(func(_ string) (ExecutableInfo, error) {
			return ExecutableInfo{ResolvedPath: "/usr/local/bin/scafctl"}, nil
		}))
		require.NoError(t, err)

		res, err := u.Check(context.Background(), CheckOptions{})
		require.NoError(t, err)
		assert.Equal(t, "0.49.0", res.LatestVersion)
		assert.True(t, res.UpdateAvailable)
		assert.Equal(t, "1.0.0", res.NewerMajorVersion)
		calls := fb.callSnapshot()
		require.Len(t, calls, 2)
		assert.Empty(t, calls[0].VersionConstraint)
		assert.Equal(t, "< 1.0.0-0", calls[1].VersionConstraint)
	})

	t.Run("prerelease stickiness tracks 1.0.0-alpha.5 -> 1.0.0-rc.1 -> 1.0.0 without jumping to 2.0.0-alpha.1", func(t *testing.T) {
		// Step 1: 1.0.0-rc.1 available alongside 2.0.0-alpha.1.
		fbPre := &recordingBackend{
			releases: []Release{
				{Tag: "v2.0.0-alpha.1", Version: "2.0.0-alpha.1", Prerelease: true},
				{Tag: "v1.0.0-rc.1", Version: "1.0.0-rc.1", Prerelease: true},
				{Tag: "v1.0.0-alpha.5", Version: "1.0.0-alpha.5", Prerelease: true},
			},
		}
		uPre, err := NewUpdater(&Config{
			BinaryName:     "scafctl",
			CurrentVersion: "1.0.0-alpha.5",
			Backend:        fbPre,
		}, WithExecutableInspector(func(_ string) (ExecutableInfo, error) {
			return ExecutableInfo{ResolvedPath: "/usr/local/bin/scafctl"}, nil
		}))
		require.NoError(t, err)

		resPre, err := uPre.Check(context.Background(), CheckOptions{})
		require.NoError(t, err)
		assert.Equal(t, "1.0.0-rc.1", resPre.LatestVersion)
		assert.True(t, resPre.UpdateAvailable)
		assert.Equal(t, "2.0.0-alpha.1", resPre.NewerMajorVersion)

		// Step 2: 1.0.0 GA published alongside 2.0.0-alpha.1.
		fbGA := &recordingBackend{
			releases: []Release{
				{Tag: "v2.0.0-alpha.1", Version: "2.0.0-alpha.1", Prerelease: true},
				{Tag: "v1.0.0", Version: "1.0.0"},
				{Tag: "v1.0.0-rc.1", Version: "1.0.0-rc.1", Prerelease: true},
			},
		}
		uGA, err := NewUpdater(&Config{
			BinaryName:     "scafctl",
			CurrentVersion: "1.0.0-alpha.5",
			Backend:        fbGA,
		}, WithExecutableInspector(func(_ string) (ExecutableInfo, error) {
			return ExecutableInfo{ResolvedPath: "/usr/local/bin/scafctl"}, nil
		}))
		require.NoError(t, err)

		resGA, err := uGA.Check(context.Background(), CheckOptions{})
		require.NoError(t, err)
		assert.Equal(t, "1.0.0", resGA.LatestVersion)
		assert.True(t, resGA.UpdateAvailable)
		assert.False(t, resGA.Prerelease)
		assert.Equal(t, "2.0.0-alpha.1", resGA.NewerMajorVersion)
	})

	t.Run("no same-major release online synthesizes up-to-date stub and surfaces NewerMajorVersion", func(t *testing.T) {
		fb := &recordingBackend{
			releases: []Release{
				{Tag: "v2.0.0", Version: "2.0.0"},
			},
		}
		exePath := filepath.Join(t.TempDir(), "scafctl")
		require.NoError(t, os.WriteFile(exePath, []byte("bin"), 0o600))
		cfg := &Config{
			BinaryName:     "scafctl",
			CurrentVersion: "1.3.0",
			Backend:        fb,
		}
		u, err := NewUpdater(cfg, WithExecutableInspector(func(_ string) (ExecutableInfo, error) {
			return InspectExecutablePath(exePath, exePath, "scafctl"), nil
		}))
		require.NoError(t, err)

		chk, err := u.Check(context.Background(), CheckOptions{})
		require.NoError(t, err)
		assert.Equal(t, "1.3.0", chk.LatestVersion)
		assert.False(t, chk.UpdateAvailable)
		assert.Equal(t, "2.0.0", chk.NewerMajorVersion)

		upRes, err := u.Update(context.Background(), RunOptions{SkipConfirm: true})
		require.NoError(t, err)
		assert.Equal(t, StatusUpToDate, upRes.Status)
		assert.Equal(t, "1.3.0", upRes.TargetVersion)
		assert.Equal(t, "2.0.0", upRes.NewerMajorVersion)

		// --force when no same-major release exists returns actionable error wrapping ErrNoMatchingRelease.
		_, forceErr := u.Update(context.Background(), RunOptions{Force: true, SkipConfirm: true})
		require.Error(t, forceErr)
		assert.ErrorIs(t, forceErr, ErrNoMatchingRelease)
		assert.Contains(t, forceErr.Error(), "--version 2.0.0")

		// LatestVersionNonInteractive reports current major as up to date.
		latest, err := LatestVersionNonInteractive(context.Background(), cfg)
		require.NoError(t, err)
		assert.Equal(t, "1.3.0", latest)
	})

	t.Run("transient error on second backend call is propagated", func(t *testing.T) {
		fb := &recordingBackend{
			releases: []Release{{Tag: "v2.0.0", Version: "2.0.0"}},
			errOnSeq: map[int]error{2: context.DeadlineExceeded},
		}
		u, err := NewUpdater(&Config{
			BinaryName:     "scafctl",
			CurrentVersion: "1.2.0",
			Backend:        fb,
		}, WithExecutableInspector(func(_ string) (ExecutableInfo, error) {
			return ExecutableInfo{ResolvedPath: "/usr/local/bin/scafctl"}, nil
		}))
		require.NoError(t, err)

		_, err = u.Check(context.Background(), CheckOptions{})
		require.ErrorIs(t, err, context.DeadlineExceeded)
	})

	t.Run("dev version is unconstrained and resolves latest in 1 call", func(t *testing.T) {
		fb := &recordingBackend{
			releases: []Release{
				{Tag: "v2.0.0", Version: "2.0.0"},
				{Tag: "v1.2.0", Version: "1.2.0"},
			},
		}
		u, err := NewUpdater(&Config{
			BinaryName:     "scafctl",
			CurrentVersion: "dev",
			Backend:        fb,
		}, WithExecutableInspector(func(_ string) (ExecutableInfo, error) {
			return ExecutableInfo{ResolvedPath: "/usr/local/bin/scafctl"}, nil
		}))
		require.NoError(t, err)

		chk, err := u.Check(context.Background(), CheckOptions{})
		require.NoError(t, err)
		assert.Equal(t, "2.0.0", chk.LatestVersion)
		assert.True(t, chk.UpdateAvailable)
		assert.Empty(t, chk.NewerMajorVersion)
		assert.Len(t, fb.callSnapshot(), 1)
	})

	t.Run("configured VersionConstraint is preserved for implicit discovery", func(t *testing.T) {
		fb := &recordingBackend{
			releases: []Release{
				{Tag: "v3.0.0", Version: "3.0.0"},
				{Tag: "v2.1.0", Version: "2.1.0"},
				{Tag: "v1.2.0", Version: "1.2.0"},
			},
		}
		u, err := NewUpdater(&Config{
			BinaryName:        "scafctl",
			CurrentVersion:    "1.2.0",
			VersionConstraint: ">= 1.0.0, < 3.0.0",
			Backend:           fb,
		}, WithExecutableInspector(func(_ string) (ExecutableInfo, error) {
			return ExecutableInfo{ResolvedPath: "/usr/local/bin/scafctl"}, nil
		}))
		require.NoError(t, err)

		chk, err := u.Check(context.Background(), CheckOptions{})
		require.NoError(t, err)
		assert.Equal(t, "2.1.0", chk.LatestVersion)
		assert.True(t, chk.UpdateAvailable)
		assert.Empty(t, chk.NewerMajorVersion)
		calls := fb.callSnapshot()
		require.Len(t, calls, 1)
		assert.Equal(t, ">= 1.0.0, < 3.0.0", calls[0].VersionConstraint)
	})

	t.Run("custom backend ignoring VersionConstraint still enforces same-major guard", func(t *testing.T) {
		var calls atomic.Int32
		ignoringBackend := &ignoringConstraintBackend{
			rel:   Release{Tag: "v2.0.0", Version: "2.0.0"},
			calls: &calls,
		}
		exePath := filepath.Join(t.TempDir(), "scafctl")
		require.NoError(t, os.WriteFile(exePath, []byte("bin"), 0o600))
		u, err := NewUpdater(&Config{
			BinaryName:     "scafctl",
			CurrentVersion: "1.2.0",
			Backend:        ignoringBackend,
		}, WithExecutableInspector(func(_ string) (ExecutableInfo, error) {
			return InspectExecutablePath(exePath, exePath, "scafctl"), nil
		}))
		require.NoError(t, err)

		chk, err := u.Check(context.Background(), CheckOptions{})
		require.NoError(t, err)
		assert.Equal(t, "1.2.0", chk.LatestVersion)
		assert.False(t, chk.UpdateAvailable)
		assert.Equal(t, "2.0.0", chk.NewerMajorVersion)
		assert.Equal(t, int32(2), calls.Load())

		upRes, err := u.Update(context.Background(), RunOptions{SkipConfirm: true})
		require.NoError(t, err)
		assert.Equal(t, StatusUpToDate, upRes.Status)
		assert.Equal(t, "1.2.0", upRes.TargetVersion)
		assert.Equal(t, "2.0.0", upRes.NewerMajorVersion)
	})

	t.Run("non-semver /releases/latest falls back to same-major discovery and rejects unparseable implicit update", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/repos/oakwood-commons/scafctl/releases/latest":
				_ = json.NewEncoder(w).Encode(map[string]any{"tag_name": "nightly"})
			case "/repos/oakwood-commons/scafctl/releases":
				_ = json.NewEncoder(w).Encode([]map[string]any{
					{"tag_name": "nightly"},
					{"tag_name": "v1.3.0"},
				})
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer srv.Close()

		ctx := allowLoopbackCtx(context.Background())
		u, err := NewUpdater(&Config{
			BinaryName:     "scafctl",
			CurrentVersion: "1.2.0",
			GitHub: &GitHubConfig{
				Owner:                "oakwood-commons",
				Repo:                 "scafctl",
				APIBaseURL:           srv.URL,
				DisableGHCLIFallback: true,
			},
		}, WithExecutableInspector(func(_ string) (ExecutableInfo, error) {
			return ExecutableInfo{ResolvedPath: "/usr/local/bin/scafctl"}, nil
		}))
		require.NoError(t, err)

		chk, err := u.Check(ctx, CheckOptions{})
		require.NoError(t, err)
		assert.Equal(t, "1.3.0", chk.LatestVersion)
		assert.True(t, chk.UpdateAvailable)
		assert.Empty(t, chk.NewerMajorVersion)

		// When only a non-semver release exists, implicit Update refuses to install it automatically.
		exePath := filepath.Join(t.TempDir(), "acme")
		require.NoError(t, os.WriteFile(exePath, []byte("bin"), 0o600))
		nonSemverBackend := &ignoringConstraintBackend{
			rel:   Release{Tag: "nightly", Version: "nightly"},
			calls: &atomic.Int32{},
		}
		uNonSV, err := NewUpdater(&Config{
			BinaryName:     "acme",
			CurrentVersion: "1.2.0",
			Backend:        nonSemverBackend,
		}, WithExecutableInspector(func(_ string) (ExecutableInfo, error) {
			return InspectExecutablePath(exePath, exePath, "acme"), nil
		}))
		require.NoError(t, err)

		mountedCtx := settings.IntoContext(context.Background(), &settings.Run{
			BinaryName:    "acme",
			CommandPrefix: []string{"platform"},
		})
		_, chkErr := uNonSV.Check(mountedCtx, CheckOptions{})
		require.Error(t, chkErr)
		assert.Contains(t, chkErr.Error(), "could not parse latest release version")
		assert.Contains(t, chkErr.Error(), "acme platform update --version nightly")

		_, upErr := uNonSV.Update(mountedCtx, RunOptions{SkipConfirm: true})
		require.Error(t, upErr)
		assert.Contains(t, upErr.Error(), "could not parse latest release version")
		assert.Contains(t, upErr.Error(), "acme platform update --version nightly")
	})

	t.Run("same-major discovery paginates past page 3 and rejects truncated scans", func(t *testing.T) {
		// Full page 4 contains v1.2.0 while page 5 contains a higher matching v1.5.0:
		// must continue scanning until pagination ends rather than stopping at page 4.
		var pageHits atomic.Int32
		srvPage5 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/repos/oakwood-commons/scafctl/releases/latest":
				_ = json.NewEncoder(w).Encode(map[string]any{"tag_name": "v2.300.0"})
			case "/repos/oakwood-commons/scafctl/releases":
				pageHits.Add(1)
				page := r.URL.Query().Get("page")
				switch page {
				case "1", "2", "3":
					items := make([]map[string]any, githubReleasesPerPage)
					for i := range items {
						items[i] = map[string]any{"tag_name": fmt.Sprintf("v2.%s.%d", page, githubReleasesPerPage-i)}
					}
					_ = json.NewEncoder(w).Encode(items)
				case "4":
					items := make([]map[string]any, githubReleasesPerPage)
					items[0] = map[string]any{"tag_name": "v1.2.0"}
					for i := 1; i < githubReleasesPerPage; i++ {
						items[i] = map[string]any{"tag_name": fmt.Sprintf("v2.4.%d", githubReleasesPerPage-i)}
					}
					_ = json.NewEncoder(w).Encode(items)
				case "5":
					_ = json.NewEncoder(w).Encode([]map[string]any{
						{"tag_name": "v1.5.0"},
					})
				default:
					_ = json.NewEncoder(w).Encode([]map[string]any{})
				}
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer srvPage5.Close()

		ctx := allowLoopbackCtx(context.Background())
		uPage5, err := NewUpdater(&Config{
			BinaryName:     "scafctl",
			CurrentVersion: "1.2.0",
			GitHub: &GitHubConfig{
				Owner:                "oakwood-commons",
				Repo:                 "scafctl",
				APIBaseURL:           srvPage5.URL,
				DisableGHCLIFallback: true,
			},
		}, WithExecutableInspector(func(_ string) (ExecutableInfo, error) {
			return ExecutableInfo{ResolvedPath: "/usr/local/bin/scafctl"}, nil
		}))
		require.NoError(t, err)

		chk, err := uPage5.Check(ctx, CheckOptions{})
		require.NoError(t, err)
		assert.Equal(t, "1.5.0", chk.LatestVersion)
		assert.True(t, chk.UpdateAvailable)
		assert.Equal(t, "2.300.0", chk.NewerMajorVersion)
		assert.Equal(t, int32(5), pageHits.Load())

		// If all maxLatestSearchPages are full (even when an older match like v1.2.0 appeared
		// on an earlier page), reject the incomplete scan for both stable and pre-release paths.
		var truncHits atomic.Int32
		srvTrunc := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/repos/oakwood-commons/scafctl/releases/latest":
				_ = json.NewEncoder(w).Encode(map[string]any{"tag_name": "v2.999.0"})
			case "/repos/oakwood-commons/scafctl/releases":
				truncHits.Add(1)
				items := make([]map[string]any, githubReleasesPerPage)
				items[0] = map[string]any{"tag_name": "v1.2.0"}
				for i := 1; i < githubReleasesPerPage; i++ {
					items[i] = map[string]any{"tag_name": fmt.Sprintf("v2.1.%d", githubReleasesPerPage-i)}
				}
				_ = json.NewEncoder(w).Encode(items)
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer srvTrunc.Close()

		uTrunc, err := NewUpdater(&Config{
			BinaryName:     "scafctl",
			CurrentVersion: "1.2.0",
			GitHub: &GitHubConfig{
				Owner:                "oakwood-commons",
				Repo:                 "scafctl",
				APIBaseURL:           srvTrunc.URL,
				DisableGHCLIFallback: true,
			},
		}, WithExecutableInspector(func(_ string) (ExecutableInfo, error) {
			return ExecutableInfo{ResolvedPath: "/usr/local/bin/scafctl"}, nil
		}))
		require.NoError(t, err)

		_, truncErr := uTrunc.Check(ctx, CheckOptions{})
		require.Error(t, truncErr)
		assert.Contains(t, truncErr.Error(), "pagination limit reached after scanning 1000 GitHub releases")
		assert.Equal(t, int32(maxLatestSearchPages), truncHits.Load())

		// Pre-release single-pass path also rejects truncated scans even when a match appeared.
		truncHits.Store(0)
		_, preTruncErr := uTrunc.Check(ctx, CheckOptions{IncludePreReleases: true})
		require.Error(t, preTruncErr)
		assert.Contains(t, preTruncErr.Error(), "pagination limit reached after scanning 1000 GitHub releases")
		assert.Equal(t, int32(maxLatestSearchPages), truncHits.Load())

		// Unconstrained IncludePreReleases truncation scans maxGitHubReleasePages (300) and omits empty constraint.
		var unconstHits atomic.Int32
		srvDraftOnly := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			if r.URL.Path == "/repos/oakwood-commons/scafctl/releases" {
				unconstHits.Add(1)
				items := make([]map[string]any, githubReleasesPerPage)
				for i := range items {
					items[i] = map[string]any{"tag_name": fmt.Sprintf("v1.0.%d", i), "draft": true}
				}
				_ = json.NewEncoder(w).Encode(items)
				return
			}
			w.WriteHeader(http.StatusNotFound)
		}))
		defer srvDraftOnly.Close()

		ghDraftOnly := NewGitHubBackend(GitHubConfig{
			Owner:                "oakwood-commons",
			Repo:                 "scafctl",
			APIBaseURL:           srvDraftOnly.URL,
			DisableGHCLIFallback: true,
		}, "scafctl")
		_, unconstErr := ghDraftOnly.Latest(ctx, ResolveOptions{IncludePreReleases: true})
		require.Error(t, unconstErr)
		assert.Contains(t, unconstErr.Error(), "pagination limit reached after scanning 300 GitHub releases")
		assert.NotContains(t, unconstErr.Error(), `for constraint ""`)
		assert.Equal(t, int32(maxGitHubReleasePages), unconstHits.Load())
	})

	t.Run("prerelease tracking on GitHubBackend fetches /releases once for both same-major and newer-major", func(t *testing.T) {
		var listHits atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			if r.URL.Path == "/repos/oakwood-commons/scafctl/releases" {
				listHits.Add(1)
				_ = json.NewEncoder(w).Encode([]map[string]any{
					{"tag_name": "v2.0.0-alpha.1", "prerelease": true},
					{"tag_name": "v1.0.0-rc.1", "prerelease": true},
					{"tag_name": "v1.0.0-alpha.5", "prerelease": true},
				})
				return
			}
			w.WriteHeader(http.StatusNotFound)
		}))
		defer srv.Close()

		ctx := allowLoopbackCtx(context.Background())
		u, err := NewUpdater(&Config{
			BinaryName:     "scafctl",
			CurrentVersion: "1.0.0-alpha.5",
			GitHub: &GitHubConfig{
				Owner:                "oakwood-commons",
				Repo:                 "scafctl",
				APIBaseURL:           srv.URL,
				DisableGHCLIFallback: true,
			},
		}, WithExecutableInspector(func(_ string) (ExecutableInfo, error) {
			return ExecutableInfo{ResolvedPath: "/usr/local/bin/scafctl"}, nil
		}))
		require.NoError(t, err)

		chk, err := u.Check(ctx, CheckOptions{})
		require.NoError(t, err)
		assert.Equal(t, "1.0.0-rc.1", chk.LatestVersion)
		assert.True(t, chk.UpdateAvailable)
		assert.Equal(t, "2.0.0-alpha.1", chk.NewerMajorVersion)
		assert.Equal(t, int32(1), listHits.Load(), "must reuse single /releases fetch when prerelease tracking is enabled")
	})

	t.Run("only older major online preserves DowngradeError on implicit update", func(t *testing.T) {
		fb := &recordingBackend{
			releases: []Release{{Tag: "v1.5.0", Version: "1.5.0"}},
		}
		exePath := filepath.Join(t.TempDir(), "scafctl")
		require.NoError(t, os.WriteFile(exePath, []byte("bin"), 0o600))
		u, err := NewUpdater(&Config{
			BinaryName:     "scafctl",
			CurrentVersion: "2.0.0",
			Backend:        fb,
		}, WithExecutableInspector(func(_ string) (ExecutableInfo, error) {
			return InspectExecutablePath(exePath, exePath, "scafctl"), nil
		}))
		require.NoError(t, err)

		chk, err := u.Check(context.Background(), CheckOptions{})
		require.NoError(t, err)
		assert.Equal(t, "1.5.0", chk.LatestVersion)
		assert.False(t, chk.UpdateAvailable)
		assert.Empty(t, chk.NewerMajorVersion)

		_, err = u.Update(context.Background(), RunOptions{SkipConfirm: true})
		var dgErr *DowngradeError
		require.ErrorAs(t, err, &dgErr)
	})
}

func TestUpdater_ExplicitTargetVersion_BypassesConstraintsAndDowngrade(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX binary replacement test")
	}

	tmpRoot := t.TempDir()
	t.Setenv(paths.EnvCacheHome, filepath.Join(tmpRoot, "cache"))
	t.Setenv(paths.EnvDataHome, filepath.Join(tmpRoot, "data"))

	binDir := filepath.Join(tmpRoot, "bin")
	require.NoError(t, os.MkdirAll(binDir, 0o700))
	installedPath := filepath.Join(binDir, "mycli")
	require.NoError(t, os.WriteFile(installedPath, []byte("mycli-v1.2.0"), 0o600))

	buildAssets := func(ver string) (Release, map[string][]byte) {
		archName := ExpectedArchiveNames("mycli", ver, "linux", "amd64")[0]
		archTmp := filepath.Join(t.TempDir(), archName)
		writeTestTarGz(t, archTmp, []tarSpec{
			{name: "mycli", body: []byte("mycli-v" + ver), typeflag: 0},
		})
		archBytes, err := os.ReadFile(archTmp)
		require.NoError(t, err)
		digest := sha256.Sum256(archBytes)
		sumName := fmt.Sprintf("mycli_%s_SHA256SUMS", ver)
		sumBytes := []byte(fmt.Sprintf("%s  %s\n", hex.EncodeToString(digest[:]), archName))
		rel := Release{
			Tag:         "v" + ver,
			Version:     ver,
			Prerelease:  IsPreReleaseVersion(ver),
			PublishedAt: time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC),
			Assets: []Asset{
				{Name: archName, Size: int64(len(archBytes))},
				{Name: sumName, Size: int64(len(sumBytes))},
			},
		}
		return rel, map[string][]byte{archName: archBytes, sumName: sumBytes}
	}

	assets := make(map[string][]byte)
	versions := []string{"2.0.0", "1.3.0-alpha.1", "1.2.0", "1.1.0"}
	releases := make([]Release, 0, len(versions))
	for _, ver := range versions {
		rel, relAssets := buildAssets(ver)
		releases = append(releases, rel)
		for k, v := range relAssets {
			assets[k] = v
		}
	}

	fb := &recordingBackend{releases: releases, assets: assets}
	exeInfo := InspectExecutablePath(installedPath, installedPath, "mycli")

	newTestUpdater := func(currentVer, constraint string, info ExecutableInfo, confirm ConfirmFunc) *Updater {
		u, err := NewUpdater(
			&Config{
				BinaryName:        "mycli",
				CurrentVersion:    currentVer,
				VersionConstraint: constraint,
				Backend:           fb,
			},
			WithPlatform("linux", "amd64"),
			WithExecutableInspector(func(_ string) (ExecutableInfo, error) { return info, nil }),
			WithSmokeCheck(func(_ context.Context, _ string) error { return nil }),
			WithConfirmFunc(confirm),
		)
		require.NoError(t, err)
		return u
	}

	// 1. Explicit --version 2.0.0 bypasses BOTH default same-major cap and configured VersionConstraint without --force.
	var gotCrossMajorPrompt string
	uCross := newTestUpdater("1.2.0", "< 2.0.0", exeInfo, func(_ context.Context, prompt string) (bool, error) {
		gotCrossMajorPrompt = prompt
		return true, nil
	})
	resCross, err := uCross.Update(context.Background(), RunOptions{TargetVersion: "2.0.0"})
	require.NoError(t, err)
	assert.Equal(t, StatusUpdated, resCross.Status)
	assert.Equal(t, "2.0.0", resCross.TargetVersion)
	assert.Equal(t, fmt.Sprintf("Upgrade mycli across major version from 1.2.0 to 2.0.0 (%s)?", installedPath), gotCrossMajorPrompt)
	content, err := os.ReadFile(installedPath)
	require.NoError(t, err)
	assert.Equal(t, "mycli-v2.0.0", string(content))

	// 2. Explicit --version 1.1.0 downgrades from 2.0.0 WITHOUT --force and shows downgrade prompt + message.
	var gotDowngradePrompt string
	uDown := newTestUpdater("2.0.0", "", exeInfo, func(_ context.Context, prompt string) (bool, error) {
		gotDowngradePrompt = prompt
		return true, nil
	})
	resDown, err := uDown.Update(context.Background(), RunOptions{TargetVersion: "1.1.0"})
	require.NoError(t, err)
	assert.Equal(t, StatusUpdated, resDown.Status)
	assert.Equal(t, "1.1.0", resDown.TargetVersion)
	assert.Equal(t, "Downgraded mycli from 2.0.0 to 1.1.0", resDown.Message)
	assert.Equal(t, fmt.Sprintf("Downgrade mycli from 2.0.0 to 1.1.0 (%s)?", installedPath), gotDowngradePrompt)
	content, err = os.ReadFile(installedPath)
	require.NoError(t, err)
	assert.Equal(t, "mycli-v1.1.0", string(content))

	// 3. Explicit --version 1.3.0-alpha.1 installs pre-release WITHOUT --pre-release or --force,
	// and passes IncludePreReleases=true + empty VersionConstraint to the backend.
	var gotNormalPrompt string
	uPre := newTestUpdater("1.1.0", "", exeInfo, func(_ context.Context, prompt string) (bool, error) {
		gotNormalPrompt = prompt
		return true, nil
	})
	resPre, err := uPre.Update(context.Background(), RunOptions{TargetVersion: "1.3.0-alpha.1"})
	require.NoError(t, err)
	assert.Equal(t, StatusUpdated, resPre.Status)
	assert.Equal(t, "1.3.0-alpha.1", resPre.TargetVersion)
	assert.Equal(t, fmt.Sprintf("Update mycli from 1.1.0 to 1.3.0-alpha.1 (%s)?", installedPath), gotNormalPrompt)
	lastCalls := fb.callSnapshot()
	require.NotEmpty(t, lastCalls)
	lastCall := lastCalls[len(lastCalls)-1]
	assert.Equal(t, "1.3.0-alpha.1", lastCall.TargetVersion)
	assert.Empty(t, lastCall.VersionConstraint)
	assert.True(t, lastCall.IncludePreReleases)

	// 4. Same-version reinstall still requires --force.
	uSame := newTestUpdater("1.2.0", "", exeInfo, nil)
	resNoop, err := uSame.Update(context.Background(), RunOptions{TargetVersion: "1.2.0", SkipConfirm: true})
	require.NoError(t, err)
	assert.Equal(t, StatusUpToDate, resNoop.Status)

	resReinstall, err := uSame.Update(context.Background(), RunOptions{TargetVersion: "1.2.0", Force: true, SkipConfirm: true})
	require.NoError(t, err)
	assert.Equal(t, StatusUpdated, resReinstall.Status)

	// 5. External package-manager guard still requires --force even with explicit --version.
	brewInfo := InspectExecutablePath("/opt/homebrew/bin/mycli", "/opt/homebrew/Cellar/mycli/1.2.0/bin/mycli", "mycli")
	uBrew := newTestUpdater("1.2.0", "", brewInfo, nil)
	_, err = uBrew.Update(context.Background(), RunOptions{TargetVersion: "2.0.0", SkipConfirm: true})
	var extErr *ExternalManagerError
	require.ErrorAs(t, err, &extErr)
	assert.Equal(t, PackageManagerHomebrew, extErr.Manager)

	// 6. Implicit update downgrade still returns DowngradeError without --force.
	uImplicitDown := newTestUpdater("1.5.0", "", exeInfo, nil)
	_, err = uImplicitDown.Update(context.Background(), RunOptions{SkipConfirm: true})
	var dgErr *DowngradeError
	require.ErrorAs(t, err, &dgErr)

	// 7. Dry-run and cancellation messages reflect downgrade vs cross-major vs normal upgrade.
	dryCross, err := newTestUpdater("0.48.0", "", exeInfo, nil).Update(context.Background(), RunOptions{
		TargetVersion: "2.0.0",
		DryRun:        true,
	})
	require.NoError(t, err)
	assert.Equal(t, fmt.Sprintf("[dry-run] Would upgrade mycli across major version from 0.48.0 to 2.0.0 at %s", installedPath), dryCross.Message)

	dryDown, err := newTestUpdater("2.0.0", "", exeInfo, nil).Update(context.Background(), RunOptions{
		TargetVersion: "1.1.0",
		DryRun:        true,
	})
	require.NoError(t, err)
	assert.Equal(t, fmt.Sprintf("[dry-run] Would downgrade mycli from 2.0.0 to 1.1.0 at %s", installedPath), dryDown.Message)

	cancelDown, err := newTestUpdater("2.0.0", "", exeInfo, func(_ context.Context, _ string) (bool, error) {
		return false, nil
	}).Update(context.Background(), RunOptions{TargetVersion: "1.1.0"})
	require.NoError(t, err)
	assert.Equal(t, StatusCancelled, cancelDown.Status)
	assert.Equal(t, "Downgrade cancelled", cancelDown.Message)

	// Confirm error is propagated cleanly.
	_, confirmErr := newTestUpdater("1.2.0", "", exeInfo, func(_ context.Context, _ string) (bool, error) {
		return false, errors.New("tty read failed")
	}).Update(context.Background(), RunOptions{TargetVersion: "2.0.0"})
	require.ErrorContains(t, confirmErr, "tty read failed")
}

type ignoringConstraintBackend struct {
	rel   Release
	calls *atomic.Int32
}

func (b *ignoringConstraintBackend) Latest(_ context.Context, _ ResolveOptions) (*Release, error) {
	b.calls.Add(1)
	r := b.rel
	return &r, nil
}

func (b *ignoringConstraintBackend) ListReleases(_ context.Context, _ ListOptions) ([]Release, error) {
	return []Release{b.rel}, nil
}

func (b *ignoringConstraintBackend) Download(_ context.Context, _ Asset, _ io.Writer) error {
	return errors.New("unexpected download")
}
