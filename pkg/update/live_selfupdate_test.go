// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package update

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sigstore/sigstore-go/pkg/sign"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/encoding/protojson"

	"github.com/oakwood-commons/scafctl/pkg/paths"
)

// TestLiveRunningExecutableSelfUpdateAndRollback compiles two native CLI
// binaries (1.0.0 and 1.1.0) on all platforms (Linux, macOS, and Windows),
// runs the installed 1.0.0 binary as a live child process so it overwrites its
// own kernel-mapped executable image using the real InspectExecutable and
// DefaultSmokeCheck paths, verifies immediate 0ms post-update execution and
// stale .old.exe cleanup, and then runs a live self-rollback back to 1.0.0.
func TestLiveRunningExecutableSelfUpdateAndRollback(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping live binary compilation and self-update test in short mode")
	}

	ext := ""
	if runtime.GOOS == "windows" {
		ext = ".exe"
	}

	pkgDir, err := os.Getwd()
	require.NoError(t, err)

	workDir := t.TempDir()
	installDir := filepath.Join(workDir, "bin")
	buildStageDir := filepath.Join(workDir, "stage")
	xdgDir := filepath.Join(workDir, "xdg")
	require.NoError(t, os.MkdirAll(installDir, 0o700))
	require.NoError(t, os.MkdirAll(buildStageDir, 0o700))

	installedExe := filepath.Join(installDir, "selfupdateapp"+ext)
	builtV110Exe := filepath.Join(buildStageDir, "selfupdateapp"+ext)

	goBin, err := exec.LookPath("go")
	require.NoError(t, err)

	buildBinary := func(version, outPath string) {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		stdout, stderr, buildErr := runNativeProcess(
			ctx,
			goBin,
			[]string{"build", "-ldflags", fmt.Sprintf("-w -X main.appVersion=%s", version), "-o", outPath, "./testdata/selfupdateapp"},
			append(os.Environ(), "CGO_ENABLED=0"),
			pkgDir,
		)
		require.NoError(t, buildErr, "go build selfupdateapp %s failed: %s %s", version, stderr, stdout)
	}

	buildBinary("1.0.0", installedExe)
	buildBinary("1.1.0", builtV110Exe)

	v110Bytes, err := os.ReadFile(builtV110Exe)
	require.NoError(t, err)

	archiveNames := ExpectedArchiveNames("selfupdateapp", "1.1.0", runtime.GOOS, runtime.GOARCH)
	require.NotEmpty(t, archiveNames)
	archiveName := archiveNames[0]
	archiveBytes := packageExecutableArchive(t, archiveName, "selfupdateapp"+ext, v110Bytes)

	sumDigest := sha256.Sum256(archiveBytes)
	checksumName := "selfupdateapp_1.1.0_SHA256SUMS"
	checksumBytes := []byte(fmt.Sprintf("%s  %s\n", hex.EncodeToString(sumDigest[:]), archiveName))

	kp, err := sign.NewEphemeralKeypair(nil)
	require.NoError(t, err)
	pubKeyPEM, err := kp.GetPublicKeyPem()
	require.NoError(t, err)
	pbBundle, err := sign.Bundle(&sign.PlainData{DataReader: bytes.NewReader(checksumBytes)}, kp, sign.BundleOptions{})
	require.NoError(t, err)
	bundleBytes, err := protojson.Marshal(pbBundle)
	require.NoError(t, err)
	bundleName := checksumName + ".bundle"

	// Storage server simulates cross-origin S3/blob asset redirect target.
	storageSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Empty(t, r.Header.Get("Authorization"), "redirect target must not receive Authorization header")
		switch r.URL.Path {
		case "/blob/archive":
			_, _ = w.Write(archiveBytes)
		case "/blob/checksums":
			_, _ = w.Write(checksumBytes)
		case "/blob/bundle":
			_, _ = w.Write(bundleBytes)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer storageSrv.Close()

	apiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reqOrigin := "http://" + r.Host
		switch r.URL.Path {
		case "/repos/oakwood-commons/selfupdateapp/releases/latest":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"tag_name":     "v1.1.0",
				"name":         "v1.1.0",
				"prerelease":   false,
				"draft":        false,
				"published_at": time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC).Format(time.RFC3339),
				"html_url":     reqOrigin + "/releases/tag/v1.1.0",
				"assets": []map[string]any{
					{"id": 1, "name": archiveName, "size": len(archiveBytes), "url": reqOrigin + "/repos/oakwood-commons/selfupdateapp/releases/assets/1"},
					{"id": 2, "name": checksumName, "size": len(checksumBytes), "url": reqOrigin + "/repos/oakwood-commons/selfupdateapp/releases/assets/2"},
					{"id": 3, "name": bundleName, "size": len(bundleBytes), "url": reqOrigin + "/repos/oakwood-commons/selfupdateapp/releases/assets/3"},
				},
			})
		case "/repos/oakwood-commons/selfupdateapp/releases/assets/1":
			http.Redirect(w, r, storageSrv.URL+"/blob/archive", http.StatusFound)
		case "/repos/oakwood-commons/selfupdateapp/releases/assets/2":
			http.Redirect(w, r, storageSrv.URL+"/blob/checksums", http.StatusFound)
		case "/repos/oakwood-commons/selfupdateapp/releases/assets/3":
			http.Redirect(w, r, storageSrv.URL+"/blob/bundle", http.StatusFound)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer apiSrv.Close()

	childEnv := buildIsolatedChildEnv(map[string]string{
		paths.EnvCacheHome:         filepath.Join(xdgDir, "cache"),
		paths.EnvDataHome:          filepath.Join(xdgDir, "data"),
		paths.EnvConfigHome:        filepath.Join(xdgDir, "config"),
		"GH_TOKEN":                 "",
		"GITHUB_TOKEN":             "",
		"TEST_GITHUB_API_URL":      apiSrv.URL,
		"TEST_SIGSTORE_PUBKEY_PEM": pubKeyPEM,
	})

	runInstalled := func(args ...string) string {
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		stdout, stderr, runErr := runNativeProcess(ctx, installedExe, args, childEnv, "")
		require.NoError(t, runErr, "running %v failed (stderr=%s, stdout=%s)", args, stderr, stdout)
		return stdout
	}

	// Verify initial installed version is 1.0.0.
	verOut0 := runInstalled("version", "--offline", "-o", "json")
	var ver0 map[string]any
	require.NoError(t, json.Unmarshal([]byte(verOut0), &ver0))
	assert.Equal(t, "1.0.0", ver0["buildVersion"])

	// 1. Live self-update while 1.0.0 is mapped and executing as an OS process.
	upOut := runInstalled("update")
	var upRes Result
	require.NoError(t, json.Unmarshal([]byte(upOut), &upRes))
	assert.Equal(t, StatusUpdated, upRes.Status)
	assert.Equal(t, "1.0.0", upRes.PreviousVersion)
	assert.Equal(t, "1.1.0", upRes.TargetVersion)
	assert.Equal(t, VerificationModeSigstoreKey, upRes.VerificationMode)

	// 2. Immediately (0ms delay after Wait()) execute installedExe version --offline -o json.
	verOut1 := runInstalled("version", "--offline", "-o", "json")
	var ver1 map[string]any
	require.NoError(t, json.Unmarshal([]byte(verOut1), &ver1))
	assert.Equal(t, "1.1.0", ver1["buildVersion"])

	if runtime.GOOS == "windows" {
		_, statErr := os.Stat(filepath.Join(installDir, "selfupdateapp.old.exe"))
		assert.ErrorIs(t, statErr, os.ErrNotExist, "expected Windows startup cleanup to remove stale .old.exe")
	}

	// 3. Live self-rollback while 1.1.0 is mapped and executing as an OS process.
	rbOut := runInstalled("rollback")
	var rbRes Result
	require.NoError(t, json.Unmarshal([]byte(rbOut), &rbRes))
	assert.Equal(t, StatusRolledBack, rbRes.Status)
	assert.Equal(t, "1.1.0", rbRes.PreviousVersion)
	assert.Equal(t, "1.0.0", rbRes.TargetVersion)

	// 4. Immediately (0ms delay after Wait()) execute installedExe version --offline -o json.
	verOut2 := runInstalled("version", "--offline", "-o", "json")
	var ver2 map[string]any
	require.NoError(t, json.Unmarshal([]byte(verOut2), &ver2))
	assert.Equal(t, "1.0.0", ver2["buildVersion"])

	if runtime.GOOS == "windows" {
		_, statErr := os.Stat(filepath.Join(installDir, "selfupdateapp.old.exe"))
		assert.ErrorIs(t, statErr, os.ErrNotExist, "expected Windows startup cleanup after rollback to remove stale .old.exe")
	}
}

func runNativeProcess(ctx context.Context, exePath string, args, env []string, dir string) (string, string, error) {
	devNull, err := os.Open(os.DevNull)
	if err != nil {
		return "", "", err
	}
	defer devNull.Close()

	outR, outW, err := os.Pipe()
	if err != nil {
		return "", "", err
	}
	errR, errW, err := os.Pipe()
	if err != nil {
		_ = outR.Close()
		_ = outW.Close()
		return "", "", err
	}

	argv := append([]string{exePath}, args...)
	proc, startErr := os.StartProcess(exePath, argv, &os.ProcAttr{
		Dir:   dir,
		Env:   env,
		Files: []*os.File{devNull, outW, errW},
	})
	_ = outW.Close()
	_ = errW.Close()
	if startErr != nil {
		_ = outR.Close()
		_ = errR.Close()
		return "", "", startErr
	}

	stopKill := context.AfterFunc(ctx, func() {
		_ = proc.Kill()
	})
	defer stopKill()

	var stdoutBytes, stderrBytes []byte
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		stdoutBytes, _ = io.ReadAll(outR)
		_ = outR.Close()
	}()
	go func() {
		defer wg.Done()
		stderrBytes, _ = io.ReadAll(errR)
		_ = errR.Close()
	}()

	state, waitErr := proc.Wait()
	wg.Wait()

	stdoutStr := string(stdoutBytes)
	stderrStr := strings.TrimSpace(string(stderrBytes))
	if waitErr != nil {
		return stdoutStr, stderrStr, waitErr
	}
	if !state.Success() {
		return stdoutStr, stderrStr, fmt.Errorf("exit status %d", state.ExitCode())
	}
	return stdoutStr, stderrStr, nil
}

func buildIsolatedChildEnv(overrides map[string]string) []string {
	base := os.Environ()
	out := make([]string, 0, len(base)+len(overrides))
	for _, kv := range base {
		key, _, _ := strings.Cut(kv, "=")
		skip := false
		for k := range overrides {
			if strings.EqualFold(key, k) {
				skip = true
				break
			}
		}
		if !skip {
			out = append(out, kv)
		}
	}
	for k, v := range overrides {
		if v != "" {
			out = append(out, k+"="+v)
		}
	}
	return out
}

func packageExecutableArchive(t *testing.T, archiveName, binaryEntryName string, binaryBytes []byte) []byte {
	t.Helper()

	var buf bytes.Buffer
	if filepath.Ext(archiveName) == ".zip" {
		zw := zip.NewWriter(&buf)
		fw, err := zw.Create(binaryEntryName)
		require.NoError(t, err)
		_, err = fw.Write(binaryBytes)
		require.NoError(t, err)
		require.NoError(t, zw.Close())
		return buf.Bytes()
	}

	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	require.NoError(t, tw.WriteHeader(&tar.Header{
		Name:     binaryEntryName,
		Mode:     0o600,
		Size:     int64(len(binaryBytes)),
		Typeflag: tar.TypeReg,
	}))
	_, err := tw.Write(binaryBytes)
	require.NoError(t, err)
	require.NoError(t, tw.Close())
	require.NoError(t, gz.Close())
	return buf.Bytes()
}

func TestStageBackup_ExclusiveUniquePathsAndConcurrentBinaryChangeAbort(t *testing.T) {
	tmpRoot := t.TempDir()
	t.Setenv(paths.EnvCacheHome, filepath.Join(tmpRoot, "cache"))
	t.Setenv(paths.EnvDataHome, filepath.Join(tmpRoot, "data"))

	// 1. Concurrent StageBackup calls in the same millisecond never collide on filename or truncate payloads.
	const workers = 12
	srcPaths := make([]string, workers)
	for i := range workers {
		p := filepath.Join(tmpRoot, fmt.Sprintf("install-%d", i), "scafctl")
		require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o700))
		require.NoError(t, os.WriteFile(p, []byte(fmt.Sprintf("payload-%d", i)), 0o600))
		srcPaths[i] = p
	}

	entries := make([]BackupEntry, workers)
	errs := make([]error, workers)
	var wg sync.WaitGroup
	wg.Add(workers)
	for i := range workers {
		go func(idx int) {
			defer wg.Done()
			entries[idx], errs[idx] = StageBackup("scafctl", srcPaths[idx], "1.0.0", "1.1.0")
		}(i)
	}
	wg.Wait()

	seenPaths := make(map[string]struct{}, workers)
	for i := range workers {
		require.NoError(t, errs[i])
		_, dup := seenPaths[entries[i].BackupPath]
		assert.False(t, dup, "duplicate backup path generated: %s", entries[i].BackupPath)
		seenPaths[entries[i].BackupPath] = struct{}{}
		gotBytes, readErr := os.ReadFile(entries[i].BackupPath)
		require.NoError(t, readErr)
		assert.Equal(t, fmt.Sprintf("payload-%d", i), string(gotBytes))
	}

	// 2. Concurrent modification of installed executable while downloading aborts cleanly under lock.
	binDir := filepath.Join(tmpRoot, "race-bin")
	require.NoError(t, os.MkdirAll(binDir, 0o700))
	installedBin := filepath.Join(binDir, "scafctl")
	require.NoError(t, os.WriteFile(installedBin, []byte("v1.0.0-original"), 0o600))

	archName := ExpectedArchiveNames("scafctl", "1.1.0", "linux", "amd64")[0]
	archBytes := packageExecutableArchive(t, archName, "scafctl", []byte("v1.1.0-new"))
	sum := sha256.Sum256(archBytes)
	sumName := "scafctl_1.1.0_SHA256SUMS"
	sumBytes := []byte(fmt.Sprintf("%s  %s\n", hex.EncodeToString(sum[:]), archName))

	fb := &mutatingDownloadBackend{
		release: Release{
			Tag:     "v1.1.0",
			Version: "1.1.0",
			Assets: []Asset{
				{Name: archName, Size: int64(len(archBytes))},
				{Name: sumName, Size: int64(len(sumBytes))},
			},
		},
		assets: map[string][]byte{
			archName: archBytes,
			sumName:  sumBytes,
		},
		onDownloadArchive: func() {
			// Simulate another updater replacing installedBin with v1.2.0 mid-download!
			replacementTmp := filepath.Join(binDir, "scafctl.concurrent")
			_ = os.WriteFile(replacementTmp, []byte("v1.2.0-concurrently-installed"), 0o600)
			_ = os.Rename(replacementTmp, installedBin)
		},
		archiveName: archName,
	}

	u, err := NewUpdater(
		&Config{
			BinaryName:     "scafctl",
			CurrentVersion: "1.0.0",
			Backend:        fb,
		},
		WithPlatform("linux", "amd64"),
		WithExecutableInspector(func(_ string) (ExecutableInfo, error) {
			return InspectExecutablePath(installedBin, installedBin, "scafctl"), nil
		}),
		WithSmokeCheck(func(_ context.Context, _ string) error { return nil }),
	)
	require.NoError(t, err)

	_, upErr := u.Update(context.Background(), RunOptions{SkipConfirm: true})
	require.Error(t, upErr)
	assert.Contains(t, upErr.Error(), "changed while downloading")

	// Verify the concurrent v1.2.0 binary on disk was NOT overwritten!
	afterBytes, err := os.ReadFile(installedBin)
	require.NoError(t, err)
	assert.Equal(t, "v1.2.0-concurrently-installed", string(afterBytes))
}

type mutatingDownloadBackend struct {
	release           Release
	assets            map[string][]byte
	archiveName       string
	onDownloadArchive func()
}

func (m *mutatingDownloadBackend) Latest(_ context.Context, _ ResolveOptions) (*Release, error) {
	r := m.release
	return &r, nil
}

func (m *mutatingDownloadBackend) ListReleases(_ context.Context, _ ListOptions) ([]Release, error) {
	return []Release{m.release}, nil
}

func (m *mutatingDownloadBackend) Download(_ context.Context, asset Asset, dst io.Writer) error {
	if asset.Name == m.archiveName && m.onDownloadArchive != nil {
		m.onDownloadArchive()
	}
	_, err := dst.Write(m.assets[asset.Name])
	return err
}
