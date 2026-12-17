// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package update

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	tufmetadata "github.com/theupdateframework/go-tuf/v2/metadata"

	"github.com/oakwood-commons/scafctl/pkg/auth"
	"github.com/oakwood-commons/scafctl/pkg/paths"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/input"
)

type staticTestBackend struct {
	rel Release
}

func (s *staticTestBackend) Latest(_ context.Context, _ ResolveOptions) (*Release, error) {
	cp := s.rel
	return &cp, nil
}

func (s *staticTestBackend) ListReleases(_ context.Context, _ ListOptions) ([]Release, error) {
	return []Release{s.rel}, nil
}

func (s *staticTestBackend) Download(_ context.Context, _ Asset, _ io.Writer) error {
	return nil
}

func TestMain(m *testing.M) {
	switch os.Getenv("SCAFCTL_UPDATE_SMOKE_MODE") {
	case "good":
		_, _ = os.Stdout.WriteString(`{"version":"1.2.0"}`)
		os.Exit(0)
	case "badjson":
		_, _ = os.Stdout.WriteString("not-json")
		os.Exit(0)
	case "fail":
		_, _ = os.Stderr.WriteString("boom\n")
		os.Exit(1)
	case "legacy":
		quiet := false
		for _, a := range os.Args[1:] {
			if a == "--offline" {
				_, _ = os.Stderr.WriteString("Error: unknown flag: --offline\n")
				os.Exit(1)
			}
			if a == "--quiet" || a == "-q" {
				quiet = true
			}
		}
		if !quiet {
			_, _ = os.Stdout.WriteString("WARNING: unable to query latest version\n")
		}
		_, _ = os.Stdout.WriteString(`{"version":"0.18.0"}`)
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func TestCoverageExtra_SmokeCheckSessionsAndHelpers(t *testing.T) {
	t.Run("DefaultSmokeCheck succeeds on valid JSON emitter and fails on bad exit or invalid JSON", func(t *testing.T) {
		testExe, err := os.Executable()
		require.NoError(t, err)

		t.Setenv("SCAFCTL_UPDATE_SMOKE_MODE", "good")
		require.NoError(t, DefaultSmokeCheck(context.Background(), testExe))

		t.Setenv("SCAFCTL_UPDATE_SMOKE_MODE", "badjson")
		err = DefaultSmokeCheck(context.Background(), testExe)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "invalid version JSON")

		t.Setenv("SCAFCTL_UPDATE_SMOKE_MODE", "fail")
		err = DefaultSmokeCheck(context.Background(), testExe)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "boom")
	})

	t.Run("pruneStaleSessions removes directories older than cutoff", func(t *testing.T) {
		t.Setenv(paths.EnvCacheHome, t.TempDir())
		base := SessionsBaseDirFor("scafctl")
		staleDir := filepath.Join(base, "20200101T000000Z-aaaa")
		require.NoError(t, os.MkdirAll(staleDir, 0o700))
		oldTime := time.Now().Add(-48 * time.Hour)
		require.NoError(t, os.Chtimes(staleDir, oldTime, oldTime))

		newSession, err := createUpdateSessionDir("scafctl")
		require.NoError(t, err)
		assert.DirExists(t, newSession)
		_, statErr := os.Stat(staleDir)
		assert.ErrorIs(t, statErr, os.ErrNotExist, "stale session dir must be pruned")
	})

	t.Run("githubHostFromAPIBase normalizes public, enterprise, and loopback hosts", func(t *testing.T) {
		assert.Equal(t, "github.com", githubHostFromAPIBase("https://api.github.com"))
		assert.Equal(t, "git.example.com", githubHostFromAPIBase("https://git.example.com/api/v3"))
		assert.Equal(t, "git.example.com", githubHostFromAPIBase("https://api.git.example.com"))
		assert.Empty(t, githubHostFromAPIBase("http://127.0.0.1:8080"))
		assert.Empty(t, githubHostFromAPIBase("http://localhost:8080"))
		assert.Empty(t, githubHostFromAPIBase("://bad-url"))
	})

	t.Run("LatestVersionNonInteractive and rate-limit error formatting", func(t *testing.T) {
		t.Setenv("GH_TOKEN", "")
		t.Setenv("GITHUB_TOKEN", "ci-env-token")

		var gotAuth string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotAuth = r.Header.Get("Authorization")
			if r.URL.Path == "/repos/oakwood-commons/scafctl/releases" {
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode([]map[string]any{
					{"tag_name": "v1.0.0-alpha.20", "prerelease": true},
					{"tag_name": "v0.19.0", "prerelease": false},
				})
				return
			}
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"message":"API rate limit exceeded"}`))
		}))
		defer srv.Close()

		ctx := allowLoopbackCtx(context.Background())

		// Installed pre-release 1.0.0-alpha.19 automatically tracks pre-releases via /releases!
		ver, err := LatestVersionNonInteractive(ctx, &Config{
			BinaryName:     "scafctl",
			CurrentVersion: "1.0.0-alpha.19",
			GitHub: &GitHubConfig{
				Owner:                "oakwood-commons",
				Repo:                 "scafctl",
				APIBaseURL:           srv.URL,
				DisableGHCLIFallback: true,
			},
		})
		require.NoError(t, err)
		assert.Equal(t, "1.0.0-alpha.20", ver)
		assert.Equal(t, "Bearer ci-env-token", gotAuth)

		// Stable version hits /releases/latest -> gets 403 rate limit message with remediation.
		_, rlErr := LatestVersionNonInteractive(ctx, &Config{
			BinaryName:     "scafctl",
			CurrentVersion: "0.19.0",
			GitHub: &GitHubConfig{
				Owner:                "oakwood-commons",
				Repo:                 "scafctl",
				APIBaseURL:           srv.URL,
				DisableGHCLIFallback: true,
			},
		})
		require.Error(t, rlErr)
		assert.Contains(t, rlErr.Error(), "rate limit exceeded")
		assert.Contains(t, rlErr.Error(), "scafctl auth login github")
	})

	t.Run("ghTokenFallback is used when env vars and auth registry are empty", func(t *testing.T) {
		t.Setenv("GH_TOKEN", "")
		t.Setenv("GITHUB_TOKEN", "")

		var gotAuth string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotAuth = r.Header.Get("Authorization")
			_, _ = w.Write([]byte(`{"tag_name":"v1.5.0"}`))
		}))
		defer srv.Close()

		backend := NewGitHubBackend(
			GitHubConfig{
				Owner:      "oakwood-commons",
				Repo:       "scafctl",
				APIBaseURL: srv.URL,
			},
			"scafctl",
			WithGHTokenFallback(func(_ context.Context, _ string) (string, error) {
				return "gh-cli-fallback-token", nil
			}),
		)

		rel, err := backend.Latest(allowLoopbackCtx(context.Background()), ResolveOptions{})
		require.NoError(t, err)
		assert.Equal(t, "1.5.0", rel.Version)
		assert.Equal(t, "Bearer gh-cli-fallback-token", gotAuth)
	})

	t.Run("InspectExecutable and CleanupStaleOldExecutable run safely on current process", func(t *testing.T) {
		info, err := InspectExecutable("scafctl")
		require.NoError(t, err)
		assert.NotEmpty(t, info.ResolvedPath)
		CleanupStaleOldExecutable([]string{"scafctl", "version"})
		CleanupStaleOldExecutable([]string{"docker-credential-scafctl", "get"})
	})

	t.Run("structured error messages, prompter option, tag fallback, and TUF fetcher", func(t *testing.T) {
		extDefault := &ExternalManagerError{Manager: PackageManagerHomebrew, BinaryName: "scafctl", ResolvedExe: "/opt/homebrew/bin/scafctl"}
		assert.Contains(t, extDefault.Error(), "managed by homebrew")
		extRem := &ExternalManagerError{Remediation: "brew upgrade scafctl"}
		assert.Equal(t, "brew upgrade scafctl", extRem.Error())

		dgErr := &DowngradeError{BinaryName: "scafctl", CurrentVersion: "1.2.0", TargetVersion: "1.1.0"}
		assert.Contains(t, dgErr.Error(), "pass --force to downgrade")

		// Tag lookup falls back from 'v1.2.0' (404) to bare '1.2.0' (200), covering isNotFoundError.
		t.Setenv("GH_TOKEN", "")
		t.Setenv("GITHUB_TOKEN", "")
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/repos/example/cli/releases/tags/v1.2.0":
				w.WriteHeader(http.StatusNotFound)
			case "/repos/example/cli/releases/tags/1.2.0":
				_, _ = w.Write([]byte(`{"tag_name":"1.2.0"}`))
			case "/tuf/root.json":
				w.Header().Set("Content-Length", "15")
				_, _ = w.Write([]byte(`{"signed":"ok"}`))
			case "/tuf/chunked-oversized":
				// Force chunked transfer encoding without Content-Length header.
				if fl, ok := w.(http.Flusher); ok {
					fl.Flush()
				}
				_, _ = w.Write([]byte("0123456789abcdef"))
				if fl, ok := w.(http.Flusher); ok {
					fl.Flush()
				}
			case "/tuf/17.root.json":
				w.WriteHeader(http.StatusNotFound)
			default:
				w.WriteHeader(http.StatusInternalServerError)
			}
		}))
		defer srv.Close()

		ctx := allowLoopbackCtx(context.Background())

		// Exercise defaultGHCLIToken safely against loopback (returns empty without spawning).
		tok, ghErr := defaultGHCLIToken(ctx, srv.URL)
		require.NoError(t, ghErr)
		assert.Empty(t, tok)

		var prompterCalled bool
		backend := NewGitHubBackend(
			GitHubConfig{
				Owner:                "example",
				Repo:                 "cli",
				APIBaseURL:           srv.URL,
				DisableGHCLIFallback: true,
			},
			"cli",
			WithGitHubAuthPrompter(func(_ context.Context, _ auth.Handler, _, _ string) (string, error) {
				prompterCalled = true
				return "custom-tok", nil
			}),
		)
		assert.False(t, backend.defaultIsInteractiveTTY())
		assert.False(t, prompterCalled)

		rel, err := backend.Latest(ctx, ResolveOptions{TargetVersion: "1.2.0"})
		require.NoError(t, err)
		assert.Equal(t, "1.2.0", rel.Version)

		// Exercise httpcTUFFetcher.DownloadFile typed go-tuf/v2 errors (404, 500, Content-Length, and chunked body overflow).
		fetcher := &httpcTUFFetcher{ctx: ctx}
		data, err := fetcher.DownloadFile(srv.URL+"/tuf/root.json", 1024, time.Second)
		require.NoError(t, err)
		assert.Contains(t, string(data), "signed")

		// 404 root rotation probe returns *tufmetadata.ErrDownloadHTTP with StatusCode 404.
		_, err = fetcher.DownloadFile(srv.URL+"/tuf/17.root.json", 1024, time.Second)
		var dlHTTPErr *tufmetadata.ErrDownloadHTTP
		require.ErrorAs(t, err, &dlHTTPErr)
		assert.Equal(t, http.StatusNotFound, dlHTTPErr.StatusCode)
		assert.Equal(t, srv.URL+"/tuf/17.root.json", dlHTTPErr.URL)

		// 500 error returns *tufmetadata.ErrDownloadHTTP with StatusCode 500.
		_, err = fetcher.DownloadFile(srv.URL+"/tuf/server-err", 1024, time.Second)
		require.ErrorAs(t, err, &dlHTTPErr)
		assert.Equal(t, http.StatusInternalServerError, dlHTTPErr.StatusCode)

		// Oversized Content-Length header returns *tufmetadata.ErrDownloadLengthMismatch.
		_, err = fetcher.DownloadFile(srv.URL+"/tuf/root.json", 4, time.Second)
		var dlLenErr *tufmetadata.ErrDownloadLengthMismatch
		require.ErrorAs(t, err, &dlLenErr)
		assert.Contains(t, dlLenErr.Msg, "is larger than expected")

		// Oversized chunked body without Content-Length returns *tufmetadata.ErrDownloadLengthMismatch.
		_, err = fetcher.DownloadFile(srv.URL+"/tuf/chunked-oversized", 4, time.Second)
		dlLenErr = nil
		require.ErrorAs(t, err, &dlLenErr)
		assert.Contains(t, dlLenErr.Msg, "is larger than expected")

		// Invalid TrustedRootJSON returns clear parse error.
		_, err = resolveKeylessTrustedMaterial(ctx, &SigstoreConfig{TrustedRootJSON: []byte("{bad")}, "scafctl")
		require.Error(t, err)
	})

	t.Run("Updater confirm cancellation, progress callback, Rollback dry-run, and restoreUnixBackup", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("POSIX restoreUnixBackup helper test")
		}
		tmpRoot := t.TempDir()
		t.Setenv(paths.EnvCacheHome, filepath.Join(tmpRoot, "cache"))
		t.Setenv(paths.EnvDataHome, filepath.Join(tmpRoot, "data"))

		binPath := filepath.Join(tmpRoot, "scafctl")
		require.NoError(t, os.WriteFile(binPath, []byte("v1.0.0"), 0o600))

		backupPath := filepath.Join(tmpRoot, "backup-bin")
		require.NoError(t, os.WriteFile(backupPath, []byte("restored"), 0o600))
		restoredTarget := filepath.Join(tmpRoot, "restored-target")
		require.NoError(t, restoreUnixBackup(backupPath, restoredTarget, 0o600))
		restoredBytes, err := os.ReadFile(restoredTarget)
		require.NoError(t, err)
		assert.Equal(t, "restored", string(restoredBytes))

		var progressMsgs, statusMsgs, verboseMsgs []string
		statusStops := 0
		exeInfo := InspectExecutablePath(binPath, binPath, "scafctl")
		u, err := NewUpdater(
			&Config{
				BinaryName:     "scafctl",
				CurrentVersion: "1.0.0",
				Backend: &staticTestBackend{
					rel: Release{
						Tag:     "v1.1.0",
						Version: "1.1.0",
						Assets: []Asset{
							{Name: "scafctl_1.1.0_Linux_x86_64.tar.gz", Size: 512},
							{Name: "scafctl_1.1.0_SHA256SUMS", Size: 64},
						},
					},
				},
			},
			WithPlatform("linux", "amd64"),
			WithExecutableInspector(func(_ string) (ExecutableInfo, error) { return exeInfo, nil }),
			WithProgressFunc(func(msg string) { progressMsgs = append(progressMsgs, msg) }),
			WithStatusFunc(func(msg string) func() {
				statusMsgs = append(statusMsgs, msg)
				return func() { statusStops++ }
			}),
			WithVerboseFunc(func(msg string) { verboseMsgs = append(verboseMsgs, msg) }),
			WithConfirmFunc(func(_ context.Context, _ string) (bool, error) { return false, nil }),
		)
		require.NoError(t, err)

		// Check and ListVersions emit transient status and invoke stop, without mutation progress.
		_, err = u.Check(context.Background(), CheckOptions{})
		require.NoError(t, err)
		_, err = u.ListVersions(context.Background(), ListVersionsOptions{})
		require.NoError(t, err)

		// Update cancelled when ConfirmFunc returns false: transient status runs, mutation progress stays empty.
		cancelRes, err := u.Update(context.Background(), RunOptions{SkipConfirm: false})
		require.NoError(t, err)
		assert.Equal(t, StatusCancelled, cancelRes.Status)
		assert.Len(t, statusMsgs, 3)
		assert.Equal(t, 3, statusStops)
		assert.Empty(t, progressMsgs)
		assert.Empty(t, verboseMsgs)

		// Seed a backup and verify Rollback DryRun and Rollback cancellation.
		_, err = SaveBackup("scafctl", binPath, "0.9.0", "1.0.0", 2)
		require.NoError(t, err)

		rbDry, err := u.Rollback(context.Background(), RollbackOptions{DryRun: true})
		require.NoError(t, err)
		assert.Equal(t, StatusDryRun, rbDry.Status)
		assert.Equal(t, "0.9.0", rbDry.TargetVersion)

		rbCancel, err := u.Rollback(context.Background(), RollbackOptions{SkipConfirm: false})
		require.NoError(t, err)
		assert.Equal(t, StatusCancelled, rbCancel.Status)

		// StageBackup + CommitBackup: with MaxBackups=1, an uncommitted staged backup must not prune prior history.
		max1Dir := t.TempDir()
		t.Setenv(paths.EnvDataHome, filepath.Join(max1Dir, "data"))
		priorEntry, err := SaveBackup("scafctl", binPath, "0.8.0", "0.9.0", 1)
		require.NoError(t, err)
		stagedUnactivated, err := StageBackup("scafctl", binPath, "0.9.0", "1.0.0")
		require.NoError(t, err)
		_ = os.Remove(stagedUnactivated.BackupPath)
		latestAfterFail, err := LoadLatestBackup("scafctl")
		require.NoError(t, err)
		assert.Equal(t, priorEntry.BackupPath, latestAfterFail.BackupPath)
		assert.Equal(t, "0.8.0", latestAfterFail.PreviousVersion)

		// Exclusive install lock blocks non-blocking and cancelled callers until released.
		unlock, err := acquireInstallLock(context.Background(), binPath, false)
		require.NoError(t, err)
		_, busyErr := acquireInstallLock(context.Background(), binPath, true)
		require.Error(t, busyErr, "expected second non-blocking lock acquisition to fail while held")
		cancelCtx, cancelFn := context.WithCancel(context.Background())
		cancelFn()
		_, cancelErr := acquireInstallLock(cancelCtx, binPath, false)
		require.ErrorIs(t, cancelErr, context.Canceled)
		unlock()
		unlock2, err := acquireInstallLock(context.Background(), binPath, true)
		require.NoError(t, err)
		unlock2()

		// CommitBackup persists index before pruning: if index.json is obstructed by a directory,
		// existing backup files must remain untouched on disk.
		obstructRoot := t.TempDir()
		t.Setenv(paths.EnvDataHome, filepath.Join(obstructRoot, "data"))
		b1, err := SaveBackup("scafctl", binPath, "0.7.0", "0.8.0", 1)
		require.NoError(t, err)
		stagedB2, err := StageBackup("scafctl", binPath, "0.8.0", "0.9.0")
		require.NoError(t, err)
		idxPath := filepath.Join(BackupsDirFor("scafctl"), backupIndexFileName)
		require.NoError(t, os.Remove(idxPath))
		require.NoError(t, os.MkdirAll(filepath.Join(idxPath, "non-empty"), 0o700))
		require.Error(t, CommitBackup("scafctl", stagedB2, 1))
		assert.FileExists(t, b1.BackupPath, "existing backup must not be pruned when index write fails")
		assert.FileExists(t, stagedB2.BackupPath)

		// Corrupt index.json is surfaced (not overwritten as empty history), and separate install paths
		// sharing a BinaryName isolate their backup retention and rollback selection.
		corruptRoot := t.TempDir()
		t.Setenv(paths.EnvDataHome, filepath.Join(corruptRoot, "data"))
		binA := filepath.Join(corruptRoot, "dirA", "scafctl")
		binB := filepath.Join(corruptRoot, "dirB", "scafctl")
		require.NoError(t, os.MkdirAll(filepath.Dir(binA), 0o700))
		require.NoError(t, os.MkdirAll(filepath.Dir(binB), 0o700))
		require.NoError(t, os.WriteFile(binA, []byte("binA-v1.0.0"), 0o600))
		require.NoError(t, os.WriteFile(binB, []byte("binB-v2.0.0"), 0o600))

		entryA, err := SaveBackup("scafctl", binA, "1.0.0", "1.1.0", 1)
		require.NoError(t, err)
		entryB, err := SaveBackup("scafctl", binB, "2.0.0", "2.1.0", 1)
		require.NoError(t, err)
		assert.FileExists(t, entryA.BackupPath, "saving backup for dirB must not prune dirA's backup when MaxBackups=1")
		assert.FileExists(t, entryB.BackupPath)
		gotA, err := LoadLatestBackupForTarget("scafctl", binA)
		require.NoError(t, err)
		assert.Equal(t, "1.0.0", gotA.PreviousVersion)
		gotB, err := LoadLatestBackupForTarget("scafctl", binB)
		require.NoError(t, err)
		assert.Equal(t, "2.0.0", gotB.PreviousVersion)

		// Interleaving rollback during confirmation: if another rollback removes the approved
		// 2.0.0 backup while ConfirmFunc is open, Rollback aborts rather than installing 1.0.0 unapproved.
		interleaveRoot := t.TempDir()
		t.Setenv(paths.EnvDataHome, filepath.Join(interleaveRoot, "data"))
		targetBin := filepath.Join(interleaveRoot, "scafctl")
		require.NoError(t, os.WriteFile(targetBin, []byte("v1.0.0"), 0o600))
		_, err = SaveBackup("scafctl", targetBin, "1.0.0", "2.0.0", 2)
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(targetBin, []byte("v2.0.0"), 0o600))
		bk200, err := SaveBackup("scafctl", targetBin, "2.0.0", "3.0.0", 2)
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(targetBin, []byte("v3.0.0"), 0o600))

		interleaveExe := InspectExecutablePath(targetBin, targetBin, "scafctl")
		interleaveUpdater, err := NewUpdater(
			&Config{
				BinaryName:     "scafctl",
				CurrentVersion: "3.0.0",
				Backend:        &staticTestBackend{},
			},
			WithExecutableInspector(func(_ string) (ExecutableInfo, error) { return interleaveExe, nil }),
			WithSmokeCheck(func(_ context.Context, _ string) error { return nil }),
			WithConfirmFunc(func(_ context.Context, _ string) (bool, error) {
				// Simulate a concurrent rollback consuming bk200 while prompt was open.
				require.NoError(t, RemoveBackupEntryContext(context.Background(), "scafctl", bk200.BackupPath))
				return true, nil
			}),
		)
		require.NoError(t, err)
		_, rbInterleaveErr := interleaveUpdater.Rollback(context.Background(), RollbackOptions{SkipConfirm: false})
		require.Error(t, rbInterleaveErr)
		assert.Contains(t, rbInterleaveErr.Error(), "rollback target changed while awaiting confirmation")
		stillBytes, err := os.ReadFile(targetBin)
		require.NoError(t, err)
		assert.Equal(t, "v3.0.0", string(stillBytes), "target binary must remain untouched when approved backup changed")

		// Corrupt index.json surfaces read error instead of overwriting history.
		corruptIdx := filepath.Join(BackupsDirFor("scafctl"), backupIndexFileName)
		require.NoError(t, os.WriteFile(corruptIdx, []byte("{corrupt-json"), 0o600))
		stagedC, err := StageBackup("scafctl", targetBin, "3.0.0", "3.1.0")
		require.NoError(t, err)
		require.Error(t, CommitBackup("scafctl", stagedC, 2))
		_, loadCorruptErr := LoadLatestBackup("scafctl")
		require.Error(t, loadCorruptErr)
		assert.NotErrorIs(t, loadCorruptErr, ErrNoBackupAvailable)
	})

	t.Run("FindAsset case-insensitive fallback, backup pruning, and GitHub edge cases", func(t *testing.T) {
		t.Setenv("GH_TOKEN", "")
		t.Setenv("GITHUB_TOKEN", "")

		rel := Release{
			Assets: []Asset{
				{Name: "Scafctl_1.2.0_Linux_x86_64.tar.gz", BrowserDownloadURL: "https://example.invalid/bin"},
			},
		}
		found, ok := FindAsset(rel.Assets, []string{"missing.tar.gz", "scafctl_1.2.0_linux_x86_64.tar.gz"})
		require.True(t, ok)
		assert.Equal(t, "Scafctl_1.2.0_Linux_x86_64.tar.gz", found.Name)
		_, ok = FindAsset(rel.Assets, []string{"absent.zip"})
		assert.False(t, ok)

		// Live InspectExecutable and CleanupStaleOldExecutable normal path.
		liveInfo, err := InspectExecutable("scafctl")
		require.NoError(t, err)
		assert.NotEmpty(t, liveInfo.ResolvedPath)
		CleanupStaleOldExecutable([]string{"scafctl", "version"})

		// Backup retention pruning (> maxBackups removes oldest backup file).
		tmpRoot := t.TempDir()
		t.Setenv(paths.EnvDataHome, filepath.Join(tmpRoot, "data"))
		srcBin := filepath.Join(tmpRoot, "scafctl")
		require.NoError(t, os.WriteFile(srcBin, []byte("bin"), 0o600))
		e1, err := SaveBackup("scafctl", srcBin, "1.0.0", "1.1.0", 2)
		require.NoError(t, err)
		_, err = SaveBackup("scafctl", srcBin, "1.1.0", "1.2.0", 2)
		require.NoError(t, err)
		_, err = SaveBackup("scafctl", srcBin, "1.2.0", "1.3.0", 2)
		require.NoError(t, err)
		_, statErr := os.Stat(e1.BackupPath)
		assert.ErrorIs(t, statErr, os.ErrNotExist)

		// GitHub fetchReleaseByVersion tag fallback, draft, constraint mismatch, and Download branches.
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/repos/org/cli/releases/tags/1.4.0":
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, `{"tag_name":"1.4.0","draft":false,"prerelease":false}`)
			case "/repos/org/cli/releases/tags/v2.0.0":
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, `{"tag_name":"v2.0.0","draft":false,"prerelease":false}`)
			case "/repos/org/cli/releases/tags/vdraft":
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, `{"tag_name":"vdraft","draft":true,"prerelease":false}`)
			case "/browser-dl":
				_, _ = io.WriteString(w, "browser-bytes")
			case "/auth-dl":
				if r.Header.Get("Authorization") != "Bearer prompted-dl-tok" {
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				_, _ = io.WriteString(w, "authed-bytes")
			case "/err-dl":
				w.WriteHeader(http.StatusInternalServerError)
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer srv.Close()

		loopCtx := allowLoopbackCtx(context.Background())

		b := NewGitHubBackend(GitHubConfig{
			Owner:       "org",
			Repo:        "cli",
			APIBaseURL:  srv.URL,
			RequireAuth: false,
		}, "cli", WithGHTokenFallback(func(context.Context, string) (string, error) { return "", nil }))

		// Bare tag fallback (v1.4.0 -> 404, 1.4.0 -> 200).
		gotRel, err := b.Latest(loopCtx, ResolveOptions{TargetVersion: "1.4.0"})
		require.NoError(t, err)
		assert.Equal(t, "1.4.0", gotRel.Version)

		// Explicit target version bypasses VersionConstraint.
		gotConstrained, err := b.Latest(loopCtx, ResolveOptions{TargetVersion: "v2.0.0", VersionConstraint: "<2.0.0"})
		require.NoError(t, err)
		assert.Equal(t, "2.0.0", gotConstrained.Version)

		// Draft tag rejected.
		_, err = b.Latest(loopCtx, ResolveOptions{TargetVersion: "vdraft"})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "unpublished draft")

		// Not-found tag rejected.
		_, err = b.Latest(loopCtx, ResolveOptions{TargetVersion: "9.9.9"})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "not found")

		// BrowserDownloadURL fallback, empty URL error, and HTTP 500 error.
		var buf bytes.Buffer
		require.NoError(t, b.Download(loopCtx, Asset{Name: "a", BrowserDownloadURL: srv.URL + "/browser-dl"}, &buf))
		assert.Equal(t, "browser-bytes", buf.String())
		require.Error(t, b.Download(loopCtx, Asset{Name: "empty"}, &buf))
		require.Error(t, b.Download(loopCtx, Asset{Name: "err", APIURL: srv.URL + "/err-dl"}, &buf))

		// RequireAuth Download 401 -> interactive login retry -> 200.
		reg := auth.NewRegistry()
		mockH := auth.NewMockHandler("github")
		require.NoError(t, reg.Register(mockH))
		authCtx := auth.WithRegistry(loopCtx, reg)
		authB := NewGitHubBackend(GitHubConfig{
			Owner:       "org",
			Repo:        "cli",
			APIBaseURL:  srv.URL,
			RequireAuth: true,
			AuthHandler: "github",
		}, "cli",
			WithGHTokenFallback(func(context.Context, string) (string, error) { return "", nil }),
			WithGitHubTTYDetector(func() bool { return true }),
			WithGitHubAuthPrompter(func(_ context.Context, _ auth.Handler, _, _ string) (string, error) {
				return "prompted-dl-tok", nil
			}),
		)
		buf.Reset()
		require.NoError(t, authB.Download(authCtx, Asset{Name: "authed", APIURL: srv.URL + "/auth-dl"}, &buf))
		assert.Equal(t, "authed-bytes", buf.String())

		// DefaultSmokeCheck fallback when older binary lacks --offline.
		testExe, exeErr := os.Executable()
		require.NoError(t, exeErr)
		t.Setenv("SCAFCTL_UPDATE_SMOKE_MODE", "legacy")
		require.NoError(t, DefaultSmokeCheck(context.Background(), testExe))
	})

	t.Run("Archive boundary guards and defaultAuthPrompt stderr isolation", func(t *testing.T) {
		tmpRoot := t.TempDir()

		// safeRelArchiveEntry boundary rejections.
		_, err := safeRelArchiveEntry(tmpRoot, "")
		require.ErrorIs(t, err, ErrUnsafeArchivePath)
		_, err = safeRelArchiveEntry(tmpRoot, "/etc/passwd")
		require.ErrorIs(t, err, ErrUnsafeArchivePath)
		_, err = safeRelArchiveEntry(tmpRoot, `C:\Windows\System32\cmd.exe`)
		require.ErrorIs(t, err, ErrUnsafeArchivePath)

		// writeBoundedRegularFile overflow cleans up partial file.
		destRoot, err := os.OpenRoot(tmpRoot)
		require.NoError(t, err)
		defer func() { _ = destRoot.Close() }()
		overflowRel := filepath.Join("sub", "overflow.bin")
		_, err = writeBoundedRegularFile(destRoot, overflowRel, strings.NewReader("0123456789"), 4)
		require.ErrorIs(t, err, ErrDecompressionBomb)
		_, statErr := os.Stat(filepath.Join(tmpRoot, overflowRel))
		assert.ErrorIs(t, statErr, os.ErrNotExist)

		// extractZipSafe directory creation + entry count limit + size bomb limit.
		zipPath := filepath.Join(tmpRoot, "test.zip")
		zfOut, err := os.Create(zipPath)
		require.NoError(t, err)
		zw := zip.NewWriter(zfOut)
		_, err = zw.Create("nested/")
		require.NoError(t, err)
		fw, err := zw.Create("nested/scafctl.exe")
		require.NoError(t, err)
		_, err = fw.Write([]byte("0123456789abcdef"))
		require.NoError(t, err)
		require.NoError(t, zw.Close())
		require.NoError(t, zfOut.Close())

		err = extractZipSafe(zipPath, filepath.Join(tmpRoot, "out1"), 1024, 1)
		require.ErrorIs(t, err, ErrDecompressionBomb)
		err = extractZipSafe(zipPath, filepath.Join(tmpRoot, "out2"), 4, 10)
		require.ErrorIs(t, err, ErrDecompressionBomb)
		require.NoError(t, extractZipSafe(zipPath, filepath.Join(tmpRoot, "out3"), 1024, 10))

		// defaultAuthPrompt writes exclusively to stderr (Out stays empty) on both decline and login.
		var stdoutBuf, stderrBuf bytes.Buffer
		streams := &terminal.IOStreams{
			In:     io.NopCloser(strings.NewReader("")),
			Out:    &stdoutBuf,
			ErrOut: &stderrBuf,
		}
		params := settings.NewCliParams()
		b := NewGitHubBackend(GitHubConfig{
			Owner:       "org",
			Repo:        "cli",
			RequireAuth: true,
			AuthHandler: "github",
		}, "cli", WithGitHubIOStreams(streams, params))

		mockH := auth.NewMockHandler("github")
		mockH.LoginResult = &auth.Result{}
		mockH.SetToken(&auth.Token{AccessToken: "logged-in-tok"})

		declineCtx := input.WithInput(context.Background(), input.NewWithTestResponses(streams, params, "n"))
		_, err = b.defaultAuthPrompt(declineCtx, mockH, "org", "cli")
		require.ErrorIs(t, err, ErrAuthRequired)
		assert.Empty(t, stdoutBuf.String())

		acceptCtx := input.WithInput(context.Background(), input.NewWithTestResponses(streams, params, "y"))
		tok, err := b.defaultAuthPrompt(acceptCtx, mockH, "org", "cli")
		require.NoError(t, err)
		assert.Equal(t, "logged-in-tok", tok)
		assert.Empty(t, stdoutBuf.String(), "defaultAuthPrompt and RunLogin must never write to stdout")
		assert.NotEmpty(t, stderrBuf.String())

		// PE validation error branches, Sigstore invalid PEM, non-semver compareVersions, and read-only CheckWritableAndSpace.
		require.Error(t, ValidatePEHeader(bytes.NewReader([]byte("x")), "amd64"))
		require.Error(t, ValidatePEHeader(bytes.NewReader([]byte("MZ0123456789")), "amd64"))
		_, sigErr := VerifySigstoreBundle(context.Background(), &SigstoreConfig{PublicKeyPEM: []byte("not-pem")}, "cli", "v1.0.0", "1.0.0", []byte("abc"), []byte(`{}`))
		require.Error(t, sigErr)
		assert.Equal(t, 0, compareVersions("dev", "dev"))
		assert.Equal(t, 1, compareVersions("snapshot-build", "1.0.0"))
		assert.Equal(t, -1, compareVersions("1.2.0", "1.0.0"))
		assert.Equal(t, 1, compareVersions("1.0.0", "1.2.0"))
		require.Error(t, copyFileExact(filepath.Join(tmpRoot, "missing-src"), filepath.Join(tmpRoot, "dst"), 0o600))
		require.Error(t, ValidatePEFile(filepath.Join(tmpRoot, "missing-pe.exe"), "amd64"))
		_, shaErr := VerifyFileSHA256(filepath.Join(tmpRoot, "missing.tar.gz"), "a.tar.gz", []byte("e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855  a.tar.gz\n"))
		require.Error(t, shaErr)
		require.Error(t, extractTarGzSafe(filepath.Join(tmpRoot, "missing.tar.gz"), tmpRoot, 1024, 10))
		require.Error(t, extractZipSafe(filepath.Join(tmpRoot, "missing.zip"), tmpRoot, 1024, 10))
		_, parseErr := ParseChecksums([]byte("not-a-valid-sha256  file.tar.gz\n"))
		require.Error(t, parseErr)
		defCfg := DefaultScafctlConfig("", "")
		assert.Equal(t, "scafctl", defCfg.BinaryName)
		assert.NotEmpty(t, defCfg.CurrentVersion)
		clonedNil := (*Config)(nil).Clone()
		assert.Nil(t, clonedNil)
		assert.False(t, IsPreReleaseVersion(""))
		assert.False(t, IsPreReleaseVersion("dev"))
		assert.True(t, IsPreReleaseVersion("v1.0.0-alpha.19"))
		_, nonTTYAuthErr := b.promptLoginOrFail(context.Background(), false)
		require.ErrorIs(t, nonTTYAuthErr, ErrAuthRequired)

		// Stale update session pruning (> 24h removed, recent preserved).
		sessBase := SessionsBaseDirFor("cli")
		oldSess := filepath.Join(sessBase, "stale-session")
		require.NoError(t, os.MkdirAll(oldSess, 0o700))
		oldTime := time.Now().Add(-48 * time.Hour)
		require.NoError(t, os.Chtimes(oldSess, oldTime, oldTime))
		newSess, sessErr := createUpdateSessionDir("cli")
		require.NoError(t, sessErr)
		assert.DirExists(t, newSess)
		_, oldStatErr := os.Stat(oldSess)
		assert.ErrorIs(t, oldStatErr, os.ErrNotExist)
		if runtime.GOOS != "windows" && os.Geteuid() != 0 {
			roDir := filepath.Join(tmpRoot, "readonly-bin")
			require.NoError(t, os.MkdirAll(roDir, 0o500))
			defer func() { _ = os.Remove(roDir) }()
			require.ErrorIs(t, CheckWritableAndSpace(roDir, filepath.Join(tmpRoot, "sess"), filepath.Join(tmpRoot, "bk"), "cli", 1024, true), os.ErrPermission)
			require.ErrorIs(t, CheckWritableAndSpace(roDir, filepath.Join(tmpRoot, "sess"), filepath.Join(tmpRoot, "bk"), "cli", 1024, false), os.ErrPermission)
		}
	})
}
