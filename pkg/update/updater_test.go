// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package update

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sigstore/sigstore-go/pkg/sign"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/encoding/protojson"

	"github.com/oakwood-commons/scafctl/pkg/paths"
)

func TestUpdater_FullLifecycle_SymlinkSwapBackupAndRollback(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX symlink replacement test; Windows PE swap covered separately")
	}

	t.Setenv("GH_TOKEN", "")
	t.Setenv("GITHUB_TOKEN", "")

	tmpRoot := t.TempDir()
	cacheHome := filepath.Join(tmpRoot, "cache")
	dataHome := filepath.Join(tmpRoot, "data")
	t.Setenv(paths.EnvCacheHome, cacheHome)
	t.Setenv(paths.EnvDataHome, dataHome)

	// Set up an installed target binary AND a symlink pointing to it.
	optDir := filepath.Join(tmpRoot, "opt")
	binDir := filepath.Join(tmpRoot, "bin")
	require.NoError(t, os.MkdirAll(optDir, 0o700))
	require.NoError(t, os.MkdirAll(binDir, 0o700))

	realBinPath := filepath.Join(optDir, "scafctl-real")
	require.NoError(t, os.WriteFile(realBinPath, []byte("binary-v1.0.0"), 0o600))

	symlinkPath := filepath.Join(binDir, "scafctl")
	require.NoError(t, os.Symlink(realBinPath, symlinkPath))

	// Hold an open file descriptor to the v1.0.0 inode so we prove Unix replacement
	// allocates a fresh inode rather than mutating v1.0.0 in place!
	openOldFD, err := os.Open(realBinPath)
	require.NoError(t, err)
	defer openOldFD.Close()

	// Build signed v1.1.0 and v1.2.0 release fixtures using real offline Sigstore PublicKeyPEM bundles!
	kp, err := sign.NewEphemeralKeypair(nil)
	require.NoError(t, err)
	pubPEM, err := kp.GetPublicKeyPem()
	require.NoError(t, err)

	buildReleaseFixture := func(ver string, binContent []byte) (archiveName string, archiveBytes, checksumBytes, bundleBytes []byte) {
		archiveName = ExpectedArchiveNames("scafctl", ver, "linux", "amd64")[0]
		archTmp := filepath.Join(t.TempDir(), archiveName)
		writeTestTarGz(t, archTmp, []tarSpec{
			{name: "scafctl", body: binContent, typeflag: 0}, // TypeReg == '0' or 0
		})
		var readErr error
		archiveBytes, readErr = os.ReadFile(archTmp)
		require.NoError(t, readErr)

		digest := sha256.Sum256(archiveBytes)
		checksumBytes = []byte(fmt.Sprintf("%s  %s\n", hex.EncodeToString(digest[:]), archiveName))

		pbBundle, signErr := sign.Bundle(&sign.PlainData{DataReader: bytes.NewReader(checksumBytes)}, kp, sign.BundleOptions{})
		require.NoError(t, signErr)
		bundleBytes, readErr = protojson.Marshal(pbBundle)
		require.NoError(t, readErr)
		return archiveName, archiveBytes, checksumBytes, bundleBytes
	}

	arch110, archBytes110, sumBytes110, bndlBytes110 := buildReleaseFixture("1.1.0", []byte("binary-v1.1.0"))
	arch120, archBytes120, sumBytes120, bndlBytes120 := buildReleaseFixture("1.2.0", []byte("binary-v1.2.0"))

	var downloadHits atomic.Int32
	var srvURL string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/oakwood-commons/scafctl/releases/latest":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(makeGitHubReleaseJSON(srvURL, "v1.2.0", arch120, archBytes120, sumBytes120, bndlBytes120))
		case "/repos/oakwood-commons/scafctl/releases/tags/v1.1.0":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(makeGitHubReleaseJSON(srvURL, "v1.1.0", arch110, archBytes110, sumBytes110, bndlBytes110))
		case "/repos/oakwood-commons/scafctl/releases":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode([]map[string]any{
				makeGitHubReleaseJSON(srvURL, "v1.2.0", arch120, archBytes120, sumBytes120, bndlBytes120),
				makeGitHubReleaseJSON(srvURL, "v1.1.0", arch110, archBytes110, sumBytes110, bndlBytes110),
			})
		case "/repos/oakwood-commons/scafctl/releases/assets/1101":
			downloadHits.Add(1)
			_, _ = w.Write(archBytes110)
		case "/repos/oakwood-commons/scafctl/releases/assets/1102":
			_, _ = w.Write(sumBytes110)
		case "/repos/oakwood-commons/scafctl/releases/assets/1103":
			_, _ = w.Write(bndlBytes110)
		case "/repos/oakwood-commons/scafctl/releases/assets/1201":
			downloadHits.Add(1)
			_, _ = w.Write(archBytes120)
		case "/repos/oakwood-commons/scafctl/releases/assets/1202":
			_, _ = w.Write(sumBytes120)
		case "/repos/oakwood-commons/scafctl/releases/assets/1203":
			_, _ = w.Write(bndlBytes120)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	srvURL = srv.URL

	ctx := allowLoopbackCtx(context.Background())

	makeUpdater := func(currentVer string, exeInfo ExecutableInfo, smoke SmokeCheckFunc) *Updater {
		cfg := &Config{
			BinaryName:     "scafctl",
			CurrentVersion: currentVer,
			MaxBackups:     2,
			GitHub: &GitHubConfig{
				Owner:                "oakwood-commons",
				Repo:                 "scafctl",
				ProjectName:          "scafctl",
				APIBaseURL:           srv.URL,
				DisableGHCLIFallback: true,
			},
			Sigstore: &SigstoreConfig{
				PublicKeyPEM: []byte(pubPEM),
				IgnoreTlog:   true,
			},
		}
		u, uErr := NewUpdater(
			cfg,
			WithPlatform("linux", "amd64"),
			WithExecutableInspector(func(_ string) (ExecutableInfo, error) { return exeInfo, nil }),
			WithSmokeCheck(smoke),
		)
		require.NoError(t, uErr)
		return u
	}

	resolvedExeInfo := InspectExecutablePath(symlinkPath, realBinPath, "scafctl")

	// 1. Homebrew guard refuses before any download unless Force is true.
	brewInfo := InspectExecutablePath("/opt/homebrew/bin/scafctl", "/opt/homebrew/Cellar/scafctl/1.0.0/bin/scafctl", "scafctl")
	brewUpdater := makeUpdater("1.0.0", brewInfo, nil)
	_, err = brewUpdater.Update(ctx, RunOptions{SkipConfirm: true})
	var extErr *ExternalManagerError
	require.ErrorAs(t, err, &extErr)
	assert.Equal(t, PackageManagerHomebrew, extErr.Manager)
	assert.Zero(t, downloadHits.Load(), "must reject package-manager install before downloading")

	// 2. Check & ListVersions work without modifying disk.
	u100 := makeUpdater("1.0.0", resolvedExeInfo, func(_ context.Context, _ string) error { return nil })
	chk, err := u100.Check(ctx, CheckOptions{})
	require.NoError(t, err)
	assert.True(t, chk.UpdateAvailable)
	assert.Equal(t, "1.2.0", chk.LatestVersion)

	list, err := u100.ListVersions(ctx, ListVersionsOptions{})
	require.NoError(t, err)
	require.Len(t, list, 2)
	assert.Equal(t, "1.2.0", list[0].Version)
	assert.Equal(t, "1.1.0", list[1].Version)

	// 3. DryRun resolves target and verifies permissions without touching binary.
	dryRes, err := u100.Update(ctx, RunOptions{DryRun: true, SkipConfirm: true})
	require.NoError(t, err)
	assert.Equal(t, StatusDryRun, dryRes.Status)
	assert.True(t, dryRes.DryRun)
	curBytes, _ := os.ReadFile(symlinkPath)
	assert.Equal(t, "binary-v1.0.0", string(curBytes))

	// 4. Smoke-check failure leaves existing binary untouched and removes unactivated backup.
	failingUpdater := makeUpdater("1.0.0", resolvedExeInfo, func(_ context.Context, _ string) error {
		return errors.New("simulated broken binary")
	})
	_, err = failingUpdater.Update(ctx, RunOptions{TargetVersion: "1.1.0", SkipConfirm: true})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "simulated broken binary")
	curBytes, _ = os.ReadFile(symlinkPath)
	assert.Equal(t, "binary-v1.0.0", string(curBytes))
	_, bkupErr := LoadLatestBackup("scafctl")
	assert.ErrorIs(t, bkupErr, ErrNoBackupAvailable)

	// 5. Update 1.0.0 -> 1.1.0 through symlink!
	res110, err := u100.Update(ctx, RunOptions{TargetVersion: "1.1.0", SkipConfirm: true})
	require.NoError(t, err)
	assert.Equal(t, StatusUpdated, res110.Status)
	assert.Equal(t, "1.1.0", res110.TargetVersion)
	assert.Equal(t, VerificationModeSigstoreKey, res110.VerificationMode)

	// Verify symlink was preserved (NOT overwritten with a regular file) and target updated!
	lstatInfo, err := os.Lstat(symlinkPath)
	require.NoError(t, err)
	assert.NotZero(t, lstatInfo.Mode()&os.ModeSymlink, "symlink must remain a symlink")
	curBytes, err = os.ReadFile(symlinkPath)
	require.NoError(t, err)
	assert.Equal(t, "binary-v1.1.0", string(curBytes))

	// Verify old open FD still reads "binary-v1.0.0" (proving fresh inode swap, never truncate-in-place!).
	oldFDBytes := make([]byte, 32)
	n, _ := openOldFD.ReadAt(oldFDBytes, 0)
	assert.Equal(t, "binary-v1.0.0", string(oldFDBytes[:n]))

	// 6. Downgrade 1.1.0 -> 1.0.0 refused without Force.
	u110 := makeUpdater("1.1.0", resolvedExeInfo, func(_ context.Context, _ string) error { return nil })
	// Update 1.1.0 -> 1.2.0.
	res120, err := u110.Update(ctx, RunOptions{SkipConfirm: true})
	require.NoError(t, err)
	assert.Equal(t, StatusUpdated, res120.Status)
	assert.Equal(t, "1.2.0", res120.TargetVersion)
	curBytes, _ = os.ReadFile(symlinkPath)
	assert.Equal(t, "binary-v1.2.0", string(curBytes))

	// Already up-to-date returns StatusUpToDate without downloading.
	u120 := makeUpdater("1.2.0", resolvedExeInfo, func(_ context.Context, _ string) error { return nil })
	hitsBefore := downloadHits.Load()
	noopRes, err := u120.Update(ctx, RunOptions{SkipConfirm: true})
	require.NoError(t, err)
	assert.Equal(t, StatusUpToDate, noopRes.Status)
	assert.Equal(t, hitsBefore, downloadHits.Load())

	// Implicit downgrade 1.3.0 -> 1.2.0 (no TargetVersion) without Force returns DowngradeError.
	u130 := makeUpdater("1.3.0", resolvedExeInfo, func(_ context.Context, _ string) error { return nil })
	_, err = u130.Update(ctx, RunOptions{SkipConfirm: true})
	var dgErr *DowngradeError
	require.ErrorAs(t, err, &dgErr)

	// Explicit --version downgrade 1.2.0 -> 1.1.0 succeeds in dry-run without Force.
	dgDryRes, err := u120.Update(ctx, RunOptions{TargetVersion: "1.1.0", DryRun: true, SkipConfirm: true})
	require.NoError(t, err)
	assert.Equal(t, StatusDryRun, dgDryRes.Status)
	assert.Contains(t, dgDryRes.Message, "Would downgrade scafctl from 1.2.0 to 1.1.0")

	// 7. Rollback 1.2.0 -> 1.1.0 restores backup from XDG_DATA_HOME/scafctl/backups!
	rbRes, err := u120.Rollback(ctx, RollbackOptions{SkipConfirm: true})
	require.NoError(t, err)
	assert.Equal(t, StatusRolledBack, rbRes.Status)
	assert.Equal(t, "1.1.0", rbRes.TargetVersion)
	curBytes, _ = os.ReadFile(symlinkPath)
	assert.Equal(t, "binary-v1.1.0", string(curBytes))

	// Second rollback 1.1.0 -> 1.0.0 restores the retained second backup!
	rbRes2, err := u110.Rollback(ctx, RollbackOptions{SkipConfirm: true})
	require.NoError(t, err)
	assert.Equal(t, StatusRolledBack, rbRes2.Status)
	assert.Equal(t, "1.0.0", rbRes2.TargetVersion)
	curBytes, _ = os.ReadFile(symlinkPath)
	assert.Equal(t, "binary-v1.0.0", string(curBytes))

	// Third rollback returns ErrNoBackupAvailable.
	_, err = u100.Rollback(ctx, RollbackOptions{SkipConfirm: true})
	assert.ErrorIs(t, err, ErrNoBackupAvailable)
}

func makeGitHubReleaseJSON(baseURL, tag, archName string, archBytes, sumBytes, bndlBytes []byte) map[string]any {
	ver := NormalizeVersion(tag)
	idBase := 1200
	if ver == "1.1.0" {
		idBase = 1100
	}
	sumName := fmt.Sprintf("scafctl_%s_SHA256SUMS", ver)
	return map[string]any{
		"tag_name":     tag,
		"name":         tag,
		"prerelease":   false,
		"draft":        false,
		"published_at": time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC).Format(time.RFC3339),
		"html_url":     baseURL + "/releases/tag/" + tag,
		"body":         "Release notes for " + tag,
		"assets": []map[string]any{
			{
				"id":   idBase + 1,
				"name": archName,
				"size": len(archBytes),
				"url":  fmt.Sprintf("%s/repos/oakwood-commons/scafctl/releases/assets/%d", baseURL, idBase+1),
			},
			{
				"id":   idBase + 2,
				"name": sumName,
				"size": len(sumBytes),
				"url":  fmt.Sprintf("%s/repos/oakwood-commons/scafctl/releases/assets/%d", baseURL, idBase+2),
			},
			{
				"id":   idBase + 3,
				"name": sumName + ".bundle",
				"size": len(bndlBytes),
				"url":  fmt.Sprintf("%s/repos/oakwood-commons/scafctl/releases/assets/%d", baseURL, idBase+3),
			},
		},
	}
}
