// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"bytes"
	"context"
	"crypto/sha256"
	"debug/elf"
	"debug/macho"
	"debug/pe"
	"encoding/binary"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/oakwood-commons/scafctl/pkg/auth"
	"github.com/oakwood-commons/scafctl/pkg/auth/diagnose"
	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/httpc"
	"github.com/oakwood-commons/scafctl/pkg/plugin"
	"github.com/oakwood-commons/scafctl/pkg/redact"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/solution/bundler"
	"github.com/oakwood-commons/scafctl/pkg/update"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type countingHTTPDoer struct {
	calls atomic.Int32
	fn    func(req *http.Request) (*http.Response, error)
}

func (c *countingHTTPDoer) Do(req *http.Request) (*http.Response, error) {
	c.calls.Add(1)
	if c.fn != nil {
		return c.fn(req)
	}
	return nil, errors.New("unexpected network call")
}

// writeExecutableFixture creates a regular executable file at destPath using
// plugin.Cache.Put + os.Link so tests verify real POSIX execute bits without
// calling os.Chmod or os.WriteFile with executable mode literals.
func writeExecutableFixture(t *testing.T, destPath string, content []byte) {
	t.Helper()
	seedCache := plugin.NewCache(filepath.Join(t.TempDir(), "exec-seed"))
	seededPath, err := seedCache.Put("fixture", "1.0.0", "linux/amd64", content)
	require.NoError(t, err)
	require.NoError(t, os.Link(seededPath, destPath))
}

func isolatedXDG(t *testing.T) string {
	t.Helper()
	cfgHome := t.TempDir()
	dataHome := t.TempDir()
	cacheHome := t.TempDir()
	fakeHome := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", cfgHome)
	t.Setenv("XDG_CONFIG_DIRS", "")
	t.Setenv("XDG_DATA_HOME", dataHome)
	t.Setenv("XDG_CACHE_HOME", cacheHome)
	t.Setenv("HOME", fakeHome)
	t.Setenv("USERPROFILE", fakeHome)
	t.Setenv("APPDATA", filepath.Join(fakeHome, "AppData", "Roaming"))
	t.Setenv("LOCALAPPDATA", filepath.Join(fakeHome, "AppData", "Local"))
	t.Setenv("SCAFCTL_REQUIRE_SECURE_KEYRING", "false")
	t.Setenv("MYCLI_REQUIRE_SECURE_KEYRING", "false")
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", "")
	t.Setenv("GOOGLE_EXTERNAL_ACCOUNT", "")
	t.Setenv("AZURE_CLIENT_ID", "")
	t.Setenv("AZURE_TENANT_ID", "")
	t.Setenv("AZURE_CLIENT_SECRET", "")
	t.Setenv("AZURE_FEDERATED_TOKEN_FILE", "")
	t.Setenv("GITHUB_TOKEN", "")
	t.Setenv("GH_TOKEN", "")
	return dataHome
}

func findCheck(results []CheckResult, category, checkSubstr string) (CheckResult, bool) {
	for _, r := range results {
		if (category == "" || r.Category == category) && (checkSubstr == "" || r.Check == checkSubstr) {
			return r, true
		}
	}
	return CheckResult{}, false
}

func TestNormalizeCategory(t *testing.T) {
	t.Parallel()

	custom := []Check{{Name: "vpn", Category: "network"}}

	cat, err := NormalizeCategory("", custom)
	require.NoError(t, err)
	assert.Equal(t, "", cat)

	for input, want := range map[string]string{
		"CLI":      CategoryCLI,
		"config":   CategoryConfig,
		"secrets":  CategorySecrets,
		"secret":   CategorySecrets,
		"auth":     CategoryAuth,
		"catalog":  CategoryCatalog,
		"catalogs": CategoryCatalog,
		"plugins":  CategoryPlugins,
		"plugin":   CategoryPlugins,
		"mcp":      CategoryMCP,
		"NETWORK":  "network",
	} {
		got, nErr := NormalizeCategory(input, custom)
		require.NoError(t, nErr)
		assert.Equal(t, want, got)
	}

	_, err = NormalizeCategory("unknown", custom)
	require.ErrorIs(t, err, ErrUnknownCategory)
}

func TestRun_OfflineZeroNetworkRequests(t *testing.T) {
	isolatedXDG(t)
	homeDir := t.TempDir()
	workDir := t.TempDir()

	cfg := &config.Config{
		Catalogs: []config.CatalogConfig{
			{
				Name: "acme-oci",
				Type: config.CatalogTypeOCI,
				URL:  "oci://registry.example.com/acme/solutions",
			},
		},
	}
	ctx := config.WithConfig(context.Background(), cfg)

	httpDoer := &countingHTTPDoer{}
	onlineCustomCalled := false

	results, err := Run(ctx, Options{
		BinaryName: "scafctl",
		WorkDir:    workDir,
		HomeDir:    homeDir,
		Offline:    true,
		HTTPClient: httpDoer,
		InspectExecutable: func(_ string) (update.ExecutableInfo, error) {
			return update.ExecutableInfo{
				ExecPath:     "/usr/local/bin/scafctl",
				ResolvedPath: "/usr/local/bin/scafctl",
				TargetDir:    "/usr/local/bin",
			}, nil
		},
		SecretsStoreCheck: func(_ string, _ bool) diagnose.Check {
			return diagnose.Check{Category: "secrets", Name: "secrets store", Status: diagnose.StatusOK, Message: "ok"}
		},
		CustomChecks: []Check{
			{
				Name:       "online-only-check",
				Category:   "custom",
				OnlineOnly: true,
				Run: func(_ context.Context, _ RunOptions) []CheckResult {
					onlineCustomCalled = true
					return []CheckResult{{Status: StatusPass, Message: "ran"}}
				},
			},
			{
				Name:     "offline-safe-check",
				Category: "custom",
				Run: func(_ context.Context, opts RunOptions) []CheckResult {
					assert.True(t, opts.Offline)
					return []CheckResult{{Status: StatusPass, Message: "offline custom ok"}}
				},
			},
		},
	})
	require.NoError(t, err)
	assert.Equal(t, int32(0), httpDoer.calls.Load(), "offline mode must make zero HTTP requests")
	assert.False(t, onlineCustomCalled, "OnlineOnly custom check must be skipped when Offline is true")

	_, hasClockSkew := findCheck(results, CategoryAuth, "clock skew")
	assert.False(t, hasClockSkew, "clock skew check must not run in offline mode")

	catCheck, ok := findCheck(results, CategoryCatalog, "catalog: acme-oci")
	require.True(t, ok)
	assert.Equal(t, StatusPass, catCheck.Status)
	assert.Contains(t, catCheck.Message, "offline mode")

	customCheck, ok := findCheck(results, "custom", "offline-safe-check")
	require.True(t, ok)
	assert.Equal(t, StatusPass, customCheck.Status)
}

func TestRun_CLIAndCredentialShims(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	binDir := filepath.Join(homeDir, ".local", "bin")
	require.NoError(t, os.MkdirAll(binDir, 0o700))

	currentBin := filepath.Join(t.TempDir(), "mycli")
	writeExecutableFixture(t, currentBin, []byte("binary"))

	otherBin := filepath.Join(t.TempDir(), "mycli-old")
	writeExecutableFixture(t, otherBin, []byte("old-binary"))

	// Broken symlink for git-credential-mycli
	require.NoError(t, os.Symlink(filepath.Join(t.TempDir(), "missing-bin"), filepath.Join(binDir, "git-credential-mycli")))

	// Managed forwarding shim pointing to outdated binary for docker-credential-mycli
	shimBody := fmt.Sprintf("#!/bin/sh\n# mycli-managed forwarding shim\nexec %q credential-helper \"$@\"\n", otherBin)
	writeExecutableFixture(t, filepath.Join(binDir, "docker-credential-mycli"), []byte(shimBody))

	results, err := Run(context.Background(), Options{
		BinaryName:      "mycli",
		EmbedderVersion: "v2.1.0",
		HomeDir:         homeDir,
		Category:        CategoryCLI,
		GOOS:            "linux",
		GOARCH:          "amd64",
		InspectExecutable: func(_ string) (update.ExecutableInfo, error) {
			return update.ExecutableInfo{
				ExecPath:       "/opt/homebrew/bin/mycli",
				ResolvedPath:   currentBin,
				IsSymlink:      true,
				PackageManager: update.PackageManagerHomebrew,
			}, nil
		},
	})
	require.NoError(t, err)

	binCheck, ok := findCheck(results, CategoryCLI, "cli binary")
	require.True(t, ok)
	assert.Equal(t, StatusPass, binCheck.Status)
	assert.Contains(t, binCheck.Message, "v2.1.0")
	assert.Contains(t, binCheck.Message, "managed by homebrew")

	gitShim, ok := findCheck(results, CategoryCLI, "git credential shim")
	require.True(t, ok)
	assert.Equal(t, StatusFail, gitShim.Status)
	assert.Equal(t, "mycli git-credential install --shim --force", gitShim.Remediation)

	dockerShim, ok := findCheck(results, CategoryCLI, "container credential shim")
	require.True(t, ok)
	assert.Equal(t, StatusWarn, dockerShim.Status)
	assert.Equal(t, "mycli credential-helper install", dockerShim.Remediation)
}

func TestRun_ConfigAndSecretsChecks(t *testing.T) {
	dataHome := isolatedXDG(t)

	// Block XDG cache dir with a regular file collision.
	blockingFile := filepath.Join(t.TempDir(), "not-a-dir")
	require.NoError(t, os.WriteFile(blockingFile, []byte("x"), 0o600))
	t.Setenv("XDG_CACHE_HOME", blockingFile)

	// Seed master.key with 0600 permissions under dataHome/mycli/master.key.
	mycliDataDir := filepath.Join(dataHome, "mycli")
	require.NoError(t, os.MkdirAll(mycliDataDir, 0o700))
	masterKeyPath := filepath.Join(mycliDataDir, "master.key")
	require.NoError(t, os.WriteFile(masterKeyPath, []byte("keydata"), 0o600))

	ctx := config.WithLoadError(context.Background(), errors.New("line 3: unknown field 'bogus'"))

	cfgResults, err := Run(ctx, Options{
		BinaryName: "mycli",
		Category:   CategoryConfig,
	})
	require.NoError(t, err)

	cfgCheck, ok := findCheck(cfgResults, CategoryConfig, "config file")
	require.True(t, ok)
	assert.Equal(t, StatusFail, cfgCheck.Status)
	assert.Equal(t, "mycli config validate", cfgCheck.Remediation)

	cacheCheck, ok := findCheck(cfgResults, CategoryConfig, "xdg cache dir")
	require.True(t, ok)
	assert.Equal(t, StatusFail, cacheCheck.Status)
	assert.Contains(t, cacheCheck.Message, "non-directory file")

	secResults, err := Run(context.Background(), Options{
		BinaryName: "mycli",
		Category:   CategorySecrets,
		GOOS:       "linux",
		SecretsStoreCheck: func(bin string, _ bool) diagnose.Check {
			assert.Equal(t, "mycli", bin)
			return diagnose.Check{
				Category: "secrets",
				Name:     "secrets store",
				Status:   diagnose.StatusWarn,
				Message:  "master key present (backend: file) -- insecure backend",
			}
		},
	})
	require.NoError(t, err)

	storeCheck, ok := findCheck(secResults, CategorySecrets, "secrets store")
	require.True(t, ok)
	assert.Equal(t, StatusWarn, storeCheck.Status)
	assert.Contains(t, storeCheck.Remediation, "mycli secrets rotate")

	mkCheck, ok := findCheck(secResults, CategorySecrets, "master.key permissions")
	require.True(t, ok)
	assert.Equal(t, StatusPass, mkCheck.Status)

	// Verify evaluateMasterKeyMode edge cases directly.
	warnMode := evaluateMasterKeyMode(fs.FileMode(0o644), "/data/mycli/master.key", "linux")
	assert.Equal(t, StatusWarn, warnMode.Status)
	assert.Equal(t, "chmod 0600 '/data/mycli/master.key'", warnMode.Remediation)

	unreadableMode := evaluateMasterKeyMode(fs.FileMode(0o000), "/data/mycli/master.key", "linux")
	assert.Equal(t, StatusFail, unreadableMode.Status)

	winMode := evaluateMasterKeyMode(fs.FileMode(0o666), `C:\data\mycli\master.key`, "windows")
	assert.Equal(t, StatusPass, winMode.Status)
}

func TestRun_AuthAndOnlineCatalogChecks(t *testing.T) {
	isolatedXDG(t)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Date", time.Now().UTC().Format(http.TimeFormat))
		if r.URL.Path == "/v2/" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	regHost := srv.Listener.Addr().String()

	authReg := auth.NewRegistry()
	unauthMock := auth.NewMockHandler("github")
	unauthMock.SetNotAuthenticated()
	require.NoError(t, authReg.Register(unauthMock))

	expiredMock := auth.NewMockHandler("entra")
	expiredMock.SetAuthenticated(&auth.Claims{Username: "user@example.com"})
	expiredMock.StatusResult.ExpiresAt = time.Now().Add(-5 * time.Minute)
	require.NoError(t, authReg.Register(expiredMock))

	cfg := &config.Config{
		Settings: config.Settings{
			DefaultCatalog: "missing-default",
		},
		Catalogs: []config.CatalogConfig{
			{
				Name:     "acme-oci",
				Type:     config.CatalogTypeOCI,
				URL:      "http://" + regHost + "/acme",
				Insecure: true,
			},
		},
		Plugins: config.PluginsConfig{
			Signatures: config.PluginSignaturesConfig{
				Mode: "enforce", // invalid without trustedIssuers/trustedIdentities
			},
		},
	}

	ctx := auth.WithRegistry(config.WithConfig(context.Background(), cfg), authReg)

	authResults, err := Run(ctx, Options{
		BinaryName: "mycli",
		Category:   CategoryAuth,
		HTTPClient: srv.Client(),
	})
	require.NoError(t, err)

	notLoggedInCheck, ok := findCheck(authResults, CategoryAuth, "not logged in")
	require.True(t, ok)
	assert.Equal(t, StatusInfo, notLoggedInCheck.Status)
	assert.Empty(t, notLoggedInCheck.Remediation)
	assert.Equal(t, "github (run 'mycli auth login <handler>' when needed)", notLoggedInCheck.Message)

	entraCheck, ok := findCheck(authResults, CategoryAuth, "auth: entra")
	require.True(t, ok)
	assert.Equal(t, StatusWarn, entraCheck.Status)
	assert.Equal(t, "mycli auth login entra", entraCheck.Remediation)

	catResults, err := Run(ctx, Options{
		BinaryName: "mycli",
		Category:   CategoryCatalog,
		HTTPClient: srv.Client(),
	})
	require.NoError(t, err)

	sigCheck, ok := findCheck(catResults, CategoryCatalog, "signature policy")
	require.True(t, ok)
	assert.Equal(t, StatusFail, sigCheck.Status)
	assert.Equal(t, "mycli config validate", sigCheck.Remediation)

	defCatCheck, ok := findCheck(catResults, CategoryCatalog, "default catalog")
	require.True(t, ok)
	assert.Equal(t, StatusWarn, defCatCheck.Status)

	ociCheck, ok := findCheck(catResults, CategoryCatalog, "catalog: acme-oci")
	require.True(t, ok)
	assert.Equal(t, StatusPass, ociCheck.Status)
	assert.Contains(t, ociCheck.Message, "HTTP 401")
}

// buildMinimalELF64 constructs a minimal 64-bit little-endian ELF header with the given machine architecture.
func buildMinimalELF64(machine uint16) []byte {
	var hdr [64]byte
	copy(hdr[0:4], []byte{0x7f, 'E', 'L', 'F'})
	hdr[4] = 2                                         // ELFCLASS64
	hdr[5] = 1                                         // ELFDATA2LSB
	hdr[6] = 1                                         // EV_CURRENT
	binary.LittleEndian.PutUint16(hdr[16:18], 2)       // ET_EXEC
	binary.LittleEndian.PutUint16(hdr[18:20], machine) // e_machine
	binary.LittleEndian.PutUint32(hdr[20:24], 1)       // EV_CURRENT
	binary.LittleEndian.PutUint16(hdr[52:54], 64)      // e_ehsize
	return hdr[:]
}

func TestRun_PluginsAndSolutionLockChecks(t *testing.T) {
	t.Parallel()

	cacheDir := t.TempDir()
	pc := plugin.NewCache(cacheDir)

	// 1. Plugin cached only for foreign platform (windows/amd64 while host is linux/arm64)
	_, err := pc.Put("aws-only-win", "1.0.0", "windows/amd64", []byte("#!/bin/sh\n"))
	require.NoError(t, err)

	// 2. Plugin cached in linux/arm64 slot, but containing an x86_64 (EM_X86_64 = 62) ELF binary!
	_, err = pc.Put("arch-mismatch", "1.2.0", "linux/arm64", buildMinimalELF64(62))
	require.NoError(t, err)

	// 3. Valid ARM64 (EM_AARCH64 = 183) ELF binary in linux/arm64 slot
	_, err = pc.Put("healthy-plugin", "1.0.0", "linux/arm64", buildMinimalELF64(183))
	require.NoError(t, err)

	// Set up workDir with a solution.yaml and mismatched solution.lock
	workDir := t.TempDir()
	solYAML := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: demo-app
  version: 1.0.0
bundle:
  plugins:
    - name: healthy-plugin
      kind: provider
      version: "^2.0.0"
spec:
  resolvers:
    greeting:
      type: string
      resolve:
        with:
          - provider: parameter
            inputs:
              key: greeting
              default: hi
`
	require.NoError(t, os.WriteFile(filepath.Join(workDir, "solution.yaml"), []byte(solYAML), 0o600))

	// Write a file where the vendored sub-solution directory belongs.
	vendorDir := filepath.Join(workDir, ".scafctl", "vendor")
	require.NoError(t, os.MkdirAll(vendorDir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(vendorDir, "sub@1.0.0"), []byte("not a dir"), 0o600))

	lf := &bundler.LockFile{
		Version: bundler.LockFileVersion,
		Plugins: []bundler.LockPlugin{
			{
				Name:       "healthy-plugin",
				Kind:       "provider",
				Version:    "1.0.0",
				Constraint: "^1.0.0",
				Digest:     "sha256:1111",
			},
		},
		Solutions: map[string]bundler.LockSolution{
			"sub": {
				Name:       "sub",
				VendoredAt: ".scafctl/vendor/sub@1.0.0/",
				Digest:     "sha256:2222",
			},
		},
	}
	require.NoError(t, bundler.WriteLockFile(filepath.Join(workDir, bundler.DefaultLockFileName), lf))

	results, err := Run(context.Background(), Options{
		BinaryName:     "mycli",
		WorkDir:        workDir,
		PluginCacheDir: cacheDir,
		Category:       CategoryPlugins,
		GOOS:           "linux",
		GOARCH:         "arm64",
	})
	require.NoError(t, err)

	foreignCheck, ok := findCheck(results, CategoryPlugins, "plugin: aws-only-win")
	require.True(t, ok)
	assert.Equal(t, StatusWarn, foreignCheck.Status)
	assert.Equal(t, "mycli plugins install aws-only-win --kind provider", foreignCheck.Remediation)

	mismatchCheck, ok := findCheck(results, CategoryPlugins, "plugin: arch-mismatch@1.2.0")
	require.True(t, ok)
	assert.Equal(t, StatusWarn, mismatchCheck.Status)
	assert.Contains(t, mismatchCheck.Message, "ELF architecture amd64 does not match host linux/arm64")

	healthySummary, ok := findCheck(results, CategoryPlugins, "plugin cache")
	require.True(t, ok)
	assert.Equal(t, StatusPass, healthySummary.Status)
	assert.Contains(t, healthySummary.Message, "1 cached plugin(s) verified")

	lockCheck, ok := findCheck(results, CategoryPlugins, bundler.DefaultLockFileName)
	require.True(t, ok)
	assert.Equal(t, StatusFail, lockCheck.Status)
	assert.Contains(t, lockCheck.Message, "constraint changed")
	assert.Contains(t, lockCheck.Message, "not a directory")
	assert.Equal(t, "mycli lock update", lockCheck.Remediation)
}

func TestRun_MCPChecks(t *testing.T) {
	t.Parallel()

	workDir := t.TempDir()
	homeDir := t.TempDir()
	currentBin := filepath.Join(t.TempDir(), "mycli")
	writeExecutableFixture(t, currentBin, []byte("current"))
	staleBin := filepath.Join(t.TempDir(), "mycli-stale")
	writeExecutableFixture(t, staleBin, []byte("stale"))

	// VS Code points to missing binary
	require.NoError(t, os.MkdirAll(filepath.Join(workDir, ".vscode"), 0o700))
	vscodeJSON := fmt.Sprintf(`{"servers":{"mycli":{"type":"stdio","command":%q,"args":["mcp","serve"]}}}`, filepath.Join(t.TempDir(), "missing"))
	require.NoError(t, os.WriteFile(filepath.Join(workDir, ".vscode", "mcp.json"), []byte(vscodeJSON), 0o600))

	// Cursor points to stale binary
	require.NoError(t, os.MkdirAll(filepath.Join(workDir, ".cursor"), 0o700))
	cursorJSON := fmt.Sprintf(`{"mcpServers":{"mycli":{"command":%q,"args":["mcp","serve"]}}}`, staleBin)
	require.NoError(t, os.WriteFile(filepath.Join(workDir, ".cursor", "mcp.json"), []byte(cursorJSON), 0o600))

	// OpenCode points to current binary cleanly
	openCodeJSON := fmt.Sprintf(`{"mcp":{"mycli":{"type":"local","command":[%q,"mcp","serve"],"enabled":true}}}`, currentBin)
	require.NoError(t, os.WriteFile(filepath.Join(workDir, "opencode.jsonc"), []byte(openCodeJSON), 0o600))

	results, err := Run(context.Background(), Options{
		BinaryName: "mycli",
		WorkDir:    workDir,
		HomeDir:    homeDir,
		Category:   CategoryMCP,
		GOOS:       "darwin",
		InspectExecutable: func(_ string) (update.ExecutableInfo, error) {
			return update.ExecutableInfo{
				ExecPath:     currentBin,
				ResolvedPath: currentBin,
			}, nil
		},
	})
	require.NoError(t, err)

	vsCheck, ok := findCheck(results, CategoryMCP, "mcp: vscode (project)")
	require.True(t, ok)
	assert.Equal(t, StatusWarn, vsCheck.Status)
	assert.Contains(t, vsCheck.Message, "missing binary")
	assert.Equal(t, "mycli mcp init --target vscode --scope project", vsCheck.Remediation)

	curCheck, ok := findCheck(results, CategoryMCP, "mcp: cursor (project)")
	require.True(t, ok)
	assert.Equal(t, StatusWarn, curCheck.Status)
	assert.Contains(t, curCheck.Message, "outdated binary")
	assert.Equal(t, "mycli mcp init --target cursor --scope project", curCheck.Remediation)

	ocCheck, ok := findCheck(results, CategoryMCP, "mcp: opencode (project)")
	require.True(t, ok)
	assert.Equal(t, StatusPass, ocCheck.Status)
	assert.Empty(t, ocCheck.Remediation)
}

func TestSummarize(t *testing.T) {
	t.Parallel()

	s := Summarize([]CheckResult{
		{Status: StatusPass},
		{Status: StatusPass},
		{Status: StatusWarn},
		{Status: StatusFail},
	})
	assert.Equal(t, Summary{Passed: 2, Warnings: 1, Failed: 1, Total: 4}, s)
	assert.False(t, bytes.Contains([]byte(fmt.Sprintf("%+v", s)), []byte("nil")))
}

func TestRun_AdditionalCoveragePaths(t *testing.T) {
	isolatedXDG(t)

	t.Run("healthy symlink shim, unmanaged helper, and windows naming", func(t *testing.T) {
		assert.Equal(t, "docker-credential-mycli.cmd", dockerCredHelperFileName("mycli", "windows"))
		assert.Equal(t, "docker-credential-mycli", dockerCredHelperFileName("mycli", "linux"))

		homeDir := t.TempDir()
		binDir := filepath.Join(homeDir, ".local", "bin")
		require.NoError(t, os.MkdirAll(binDir, 0o700))

		currentBin := filepath.Join(t.TempDir(), "mycli")
		writeExecutableFixture(t, currentBin, []byte("bin"))

		// Valid symlink pointing to current binary
		require.NoError(t, os.Symlink(currentBin, filepath.Join(binDir, "git-credential-mycli")))
		// Unmanaged custom helper script
		writeExecutableFixture(t, filepath.Join(binDir, "docker-credential-mycli"), []byte("#!/bin/sh\necho custom\n"))

		res, err := Run(context.Background(), Options{
			BinaryName: "mycli",
			HomeDir:    homeDir,
			Category:   CategoryCLI,
			GOOS:       "darwin",
			InspectExecutable: func(_ string) (update.ExecutableInfo, error) {
				return update.ExecutableInfo{ExecPath: currentBin, ResolvedPath: currentBin}, nil
			},
		})
		require.NoError(t, err)
		gitRes, ok := findCheck(res, CategoryCLI, "git credential shim")
		require.True(t, ok)
		assert.Equal(t, StatusPass, gitRes.Status)

		dockRes, ok := findCheck(res, CategoryCLI, "container credential shim")
		require.True(t, ok)
		assert.Equal(t, StatusPass, dockRes.Status)
		assert.Contains(t, dockRes.Message, "custom credential helper")
	})

	t.Run("filesystem catalog, active signature policy, and consistent solution.lock", func(t *testing.T) {
		fsCatDir := filepath.Join(t.TempDir(), "local-cat")
		require.NoError(t, os.MkdirAll(fsCatDir, 0o700))

		cfg := &config.Config{
			Catalogs: []config.CatalogConfig{
				{Name: "fs-cat", Type: config.CatalogTypeFilesystem, Path: fsCatDir},
			},
			Plugins: config.PluginsConfig{
				Signatures: config.PluginSignaturesConfig{
					Mode:              "warn",
					TrustedIssuers:    []string{"https://token.actions.githubusercontent.com"},
					TrustedIdentities: []string{"https://github.com/acme/*"},
				},
			},
		}
		ctx := config.WithConfig(context.Background(), cfg)

		catRes, err := Run(ctx, Options{
			BinaryName: "mycli",
			Category:   CategoryCatalog,
			Offline:    true,
		})
		require.NoError(t, err)
		sigRes, ok := findCheck(catRes, CategoryCatalog, "signature policy")
		require.True(t, ok)
		assert.Equal(t, StatusPass, sigRes.Status)
		assert.Contains(t, sigRes.Message, "warn")

		fsRes, ok := findCheck(catRes, CategoryCatalog, "catalog: fs-cat")
		require.True(t, ok)
		assert.Equal(t, StatusPass, fsRes.Status)

		// Consistent solution.lock + corrupt solution.lock
		workDir := t.TempDir()
		solYAML := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: clean-app
  version: 1.0.0
bundle:
  plugins:
    - name: my-prov
      kind: provider
      version: "^1.0.0"
spec:
  resolvers:
    x:
      type: string
      resolve:
        with:
          - provider: parameter
            inputs:
              key: x
              default: val
`
		require.NoError(t, os.WriteFile(filepath.Join(workDir, "solution.yaml"), []byte(solYAML), 0o600))
		cleanLock := &bundler.LockFile{
			Version: bundler.LockFileVersion,
			Plugins: []bundler.LockPlugin{
				{Name: "my-prov", Kind: "provider", Version: "1.2.0", Constraint: "^1.0.0", Digest: "sha256:abcd"},
			},
		}
		require.NoError(t, bundler.WriteLockFile(filepath.Join(workDir, bundler.DefaultLockFileName), cleanLock))

		plugRes, err := Run(ctx, Options{
			BinaryName:     "mycli",
			WorkDir:        workDir,
			PluginCacheDir: t.TempDir(),
			Category:       CategoryPlugins,
		})
		require.NoError(t, err)
		lockCheck, ok := findCheck(plugRes, CategoryPlugins, bundler.DefaultLockFileName)
		require.True(t, ok)
		assert.Equal(t, StatusPass, lockCheck.Status)

		// Corrupt lock YAML
		require.NoError(t, os.WriteFile(filepath.Join(workDir, bundler.DefaultLockFileName), []byte("version: 999\n"), 0o600))
		plugResBad, err := Run(ctx, Options{
			BinaryName:     "mycli",
			WorkDir:        workDir,
			PluginCacheDir: t.TempDir(),
			Category:       CategoryPlugins,
		})
		require.NoError(t, err)
		badLockCheck, ok := findCheck(plugResBad, CategoryPlugins, bundler.DefaultLockFileName)
		require.True(t, ok)
		assert.Equal(t, StatusFail, badLockCheck.Status)
	})

	t.Run("MCP bare command LookPath missing vs shadowed and bad args", func(t *testing.T) {
		workDir := t.TempDir()
		homeDir := t.TempDir()
		currentBin := filepath.Join(t.TempDir(), "mycli")
		writeExecutableFixture(t, currentBin, []byte("bin"))
		shadowBin := filepath.Join(t.TempDir(), "shadow-mycli")
		writeExecutableFixture(t, shadowBin, []byte("shadow"))

		require.NoError(t, os.MkdirAll(filepath.Join(workDir, ".vscode"), 0o700))
		require.NoError(t, os.WriteFile(filepath.Join(workDir, ".vscode", "mcp.json"), []byte(`{"servers":{"mycli":{"command":"mycli","args":["mcp","serve"]}}}`), 0o600))

		require.NoError(t, os.WriteFile(filepath.Join(workDir, ".mcp.json"), []byte(`{"mcpServers":{"mycli":{"command":"missing-cli","args":["mcp","serve"]}}}`), 0o600))

		require.NoError(t, os.MkdirAll(filepath.Join(workDir, ".cursor"), 0o700))
		require.NoError(t, os.WriteFile(filepath.Join(workDir, ".cursor", "mcp.json"), []byte(fmt.Sprintf(`{"mcpServers":{"mycli":{"command":%q,"args":["version"]}}}`, currentBin)), 0o600))

		res, err := Run(context.Background(), Options{
			BinaryName: "mycli",
			WorkDir:    workDir,
			HomeDir:    homeDir,
			Category:   CategoryMCP,
			GOOS:       "linux",
			InspectExecutable: func(_ string) (update.ExecutableInfo, error) {
				return update.ExecutableInfo{ExecPath: currentBin, ResolvedPath: currentBin}, nil
			},
			LookPath: func(file string) (string, error) {
				if file == "mycli" {
					return shadowBin, nil
				}
				return "", errors.New("executable file not found in $PATH")
			},
		})
		require.NoError(t, err)

		vsRes, ok := findCheck(res, CategoryMCP, "mcp: vscode (project)")
		require.True(t, ok)
		assert.Equal(t, StatusWarn, vsRes.Status)
		assert.Contains(t, vsRes.Message, "resolves")

		clRes, ok := findCheck(res, CategoryMCP, "mcp: claude (project)")
		require.True(t, ok)
		assert.Equal(t, StatusWarn, clRes.Status)
		assert.Contains(t, clRes.Message, "not found on PATH")

		curRes, ok := findCheck(res, CategoryMCP, "mcp: cursor (project)")
		require.True(t, ok)
		assert.Equal(t, StatusWarn, curRes.Status)
		assert.Contains(t, curRes.Message, "do not invoke 'mcp serve'")
	})

	t.Run("Mach-O and PE binary header cross-OS mismatch", func(t *testing.T) {
		fMachO := filepath.Join(t.TempDir(), "macho-bin")
		require.NoError(t, os.WriteFile(fMachO, []byte{0xcf, 0xfa, 0xed, 0xfe, 0, 0, 0, 0}, 0o600))
		fh1, err := os.Open(fMachO)
		require.NoError(t, err)
		defer fh1.Close()
		issue1, fatal1 := inspectBinaryHeader(fh1, "linux", "amd64")
		assert.False(t, fatal1)
		assert.Contains(t, issue1, "Mach-O binary does not match host OS")

		fPE := filepath.Join(t.TempDir(), "pe-bin")
		require.NoError(t, os.WriteFile(fPE, []byte{'M', 'Z', 0, 0}, 0o600))
		fh2, err := os.Open(fPE)
		require.NoError(t, err)
		defer fh2.Close()
		issue2, fatal2 := inspectBinaryHeader(fh2, "darwin", "arm64")
		assert.False(t, fatal2)
		assert.Contains(t, issue2, "Windows PE binary does not match host OS")

		// Direct CPU/Machine mapping helpers and real test binary inspection
		assert.Equal(t, "amd64", machoCPUToGOARCH(macho.CpuAmd64))
		assert.Equal(t, "arm64", machoCPUToGOARCH(macho.CpuArm64))
		assert.Equal(t, "386", machoCPUToGOARCH(macho.Cpu386))
		assert.Empty(t, machoCPUToGOARCH(0))

		assert.Equal(t, "amd64", peMachineToGOARCH(pe.IMAGE_FILE_MACHINE_AMD64))
		assert.Equal(t, "arm64", peMachineToGOARCH(pe.IMAGE_FILE_MACHINE_ARM64))
		assert.Equal(t, "386", peMachineToGOARCH(pe.IMAGE_FILE_MACHINE_I386))
		assert.Empty(t, peMachineToGOARCH(0))

		assert.Equal(t, "386", elfMachineToGOARCH(elf.EM_386))
		assert.Equal(t, "arm", elfMachineToGOARCH(elf.EM_ARM))
		assert.Empty(t, elfMachineToGOARCH(0))

		if selfExe, exeErr := os.Executable(); exeErr == nil {
			selfF, openErr := os.Open(selfExe)
			require.NoError(t, openErr)
			defer selfF.Close()
			_, _ = inspectBinaryHeader(selfF, "darwin", "amd64")
		}
	})

	t.Run("authenticated handler with expired cached tokens, Status error, explicit ConfigPath, and context SignaturePolicy", func(t *testing.T) {
		authReg := auth.NewRegistry()

		okHandler := auth.NewMockHandler("corp-sso")
		okHandler.SetAuthenticated(&auth.Claims{Username: "dev@example.com"})
		okHandler.StatusResult.ExpiresAt = time.Now().Add(time.Hour)
		okHandler.ListCachedTokensResult = []*auth.CachedTokenInfo{
			{Scope: "read", IsExpired: false},
			{Scope: "admin", IsExpired: true},
		}
		require.NoError(t, authReg.Register(okHandler))

		errHandler := auth.NewMockHandler("broken-sso")
		errHandler.StatusErr = errors.New("ipc timeout")
		require.NoError(t, authReg.Register(errHandler))

		authCtx := auth.WithRegistry(context.Background(), authReg)
		authRes, err := Run(authCtx, Options{
			BinaryName: "mycli",
			Category:   CategoryAuth,
			Offline:    true,
		})
		require.NoError(t, err)

		ssoCheck, ok := findCheck(authRes, CategoryAuth, "auth: corp-sso")
		require.True(t, ok)
		assert.Equal(t, StatusWarn, ssoCheck.Status)
		assert.Equal(t, "mycli auth token purge corp-sso", ssoCheck.Remediation)

		brokenCheck, ok := findCheck(authRes, CategoryAuth, "auth: broken-sso")
		require.True(t, ok)
		assert.Equal(t, StatusFail, brokenCheck.Status)
		assert.Equal(t, "mycli auth diagnose broken-sso", brokenCheck.Remediation)

		// Standalone ConfigPath load (nil config in ctx)
		cfgFile := filepath.Join(t.TempDir(), "custom-config.yaml")
		require.NoError(t, os.WriteFile(cfgFile, []byte("version: 1\n"), 0o600))
		cfgRes, err := Run(context.Background(), Options{
			BinaryName: "mycli",
			ConfigPath: cfgFile,
			Category:   CategoryConfig,
		})
		require.NoError(t, err)
		loadedCfgCheck, ok := findCheck(cfgRes, CategoryConfig, "config file")
		require.True(t, ok)
		assert.Equal(t, StatusPass, loadedCfgCheck.Status)
		assert.Contains(t, loadedCfgCheck.Message, cfgFile)

		// Unknown key in config file -> StatusWarn
		require.NoError(t, os.WriteFile(cfgFile, []byte("version: 1\ntypoTopLevelKey: true\n"), 0o600))
		warnCfgRes, err := Run(config.WithConfig(context.Background(), &config.Config{Version: 1}), Options{
			BinaryName: "mycli",
			ConfigPath: cfgFile,
			Category:   CategoryConfig,
		})
		require.NoError(t, err)
		warnCfgCheck, ok := findCheck(warnCfgRes, CategoryConfig, "config file")
		require.True(t, ok)
		assert.Equal(t, StatusWarn, warnCfgCheck.Status)
		assert.Contains(t, warnCfgCheck.Message, "unrecognized keys")

		// Missing explicit ConfigPath -> StatusFail
		missingCfgRes, err := Run(context.Background(), Options{
			BinaryName: "mycli",
			ConfigPath: filepath.Join(t.TempDir(), "missing.yaml"),
			Category:   CategoryConfig,
		})
		require.NoError(t, err)
		missingCfgCheck, ok := findCheck(missingCfgRes, CategoryConfig, "config file")
		require.True(t, ok)
		assert.Equal(t, StatusFail, missingCfgCheck.Status)

		// Embedder SignaturePolicy in context (both valid and invalid)
		validPolCtx := plugin.WithSignaturePolicy(context.Background(), &plugin.SignaturePolicy{
			Mode:              plugin.SignatureModeEnforce,
			TrustedIssuers:    []string{"https://token.actions.githubusercontent.com"},
			TrustedIdentities: []string{"https://github.com/acme/*"},
		})
		polRes, err := Run(validPolCtx, Options{BinaryName: "mycli", Category: CategoryCatalog, Offline: true})
		require.NoError(t, err)
		polCheck, ok := findCheck(polRes, CategoryCatalog, "signature policy")
		require.True(t, ok)
		assert.Equal(t, StatusPass, polCheck.Status)
		assert.Contains(t, polCheck.Message, "enforce")

		invalidPolCtx := plugin.WithSignaturePolicy(context.Background(), &plugin.SignaturePolicy{
			Mode: plugin.SignatureModeEnforce,
		})
		badPolRes, err := Run(invalidPolCtx, Options{BinaryName: "mycli", Category: CategoryCatalog, Offline: true})
		require.NoError(t, err)
		badPolCheck, ok := findCheck(badPolRes, CategoryCatalog, "signature policy")
		require.True(t, ok)
		assert.Equal(t, StatusFail, badPolCheck.Status)

		// POSIX single-quoted git-credential shim and Windows %% .cmd shim target extraction
		posixShim := "#!/bin/sh\n# mycli-managed forwarding shim\nexec '/usr/local/o'\\''reilly/mycli' git-credential \"$@\"\n"
		assert.Equal(t, "/usr/local/o'reilly/mycli", extractShimTargetPath(posixShim))
		winShim := "@echo off\r\nREM mycli-managed forwarding shim\r\n\"C:\\Tools\\100%%\\mycli.exe\" git-credential %*\r\n"
		assert.Equal(t, `C:\Tools\100%\mycli.exe`, extractShimTargetPath(winShim))

		// Truncated or unrecognized plugin binary fails inspectBinaryHeader
		garbagePath := filepath.Join(t.TempDir(), "garbage-plugin")
		require.NoError(t, os.WriteFile(garbagePath, []byte("<html>not a binary</html>"), 0o600))
		gf, gErr := os.Open(garbagePath)
		require.NoError(t, gErr)
		gIssue, gFatal := inspectBinaryHeader(gf, "linux", "amd64")
		_ = gf.Close()
		assert.True(t, gFatal)
		assert.Contains(t, gIssue, "unrecognized or truncated executable format")

		// Catalog URL credential redaction & CustomOAuth2 SecretRef username masking
		credCatalogURL := (&url.URL{
			Scheme:   "https",
			User:     url.UserPassword("registry-user", "redacted-userinfo-marker"),
			Host:     "ghcr.io",
			Path:     "/acme/cat",
			RawQuery: "param=redacted-query-marker",
			Fragment: "redacted-frag-marker",
		}).String()
		credCfg := &config.Config{
			Catalogs: []config.CatalogConfig{
				{Name: "priv", Type: config.CatalogTypeOCI, URL: credCatalogURL},
			},
			Auth: config.GlobalAuthConfig{
				CustomOAuth2: []config.CustomOAuth2Config{
					{Name: "pat-handler", Username: "secret://api-key"},
				},
			},
		}
		patHandler := auth.NewMockHandler("pat-handler")
		patHandler.SetAuthenticated(&auth.Claims{Username: "resolved-secret-value"})
		patReg := auth.NewRegistry()
		require.NoError(t, patReg.Register(patHandler))
		redactCtx := config.WithConfig(auth.WithRegistry(context.Background(), patReg), credCfg)

		redactRes, err := Run(redactCtx, Options{BinaryName: "mycli", Offline: true})
		require.NoError(t, err)
		for _, r := range redactRes {
			assert.NotContains(t, r.Message, "redacted-userinfo-marker")
			assert.NotContains(t, r.Message, "redacted-query-marker")
			assert.NotContains(t, r.Message, "redacted-frag-marker")
			assert.NotContains(t, r.Message, "resolved-secret-value")
		}

		// Schemeless URL sanitization, Windows path comparison, tracker redaction, SSRF probe remediation, symlink lock guard, and cancelled context
		schemelessURL := url.UserPassword("u", "p").String() + "@ghcr.io/acme/cat?tok=1#f"
		assert.Equal(t, "ghcr.io/acme/cat", sanitizeCatalogURLForDisplay(schemelessURL))
		assert.Empty(t, sanitizeCatalogURLForDisplay("   "))
		assert.True(t, sameExecutablePath(`c:\Tools\MyCLI.exe`, `C:\tools\mycli.exe`, "windows"))

		symBundle := t.TempDir()
		realTarget := filepath.Join(symBundle, "real")
		require.NoError(t, os.Mkdir(realTarget, 0o700))
		require.NoError(t, os.Symlink(realTarget, filepath.Join(symBundle, "link")))
		symRoot, rootErr := os.OpenRoot(symBundle)
		require.NoError(t, rootErr)
		_, linkErr := lstatNoSymlinks(symRoot, "link")
		assert.Error(t, linkErr)
		realInfo, realErr := lstatNoSymlinks(symRoot, "real")
		require.NoError(t, realErr)
		assert.True(t, realInfo.IsDir())
		_ = symRoot.Close()

		tracker := redact.NewTracker()
		tracker.Track("sensitive-marker-12345")
		trackedCtx := redact.WithTracker(context.Background(), tracker)
		trackedRes, err := Run(trackedCtx, Options{
			BinaryName: "mycli",
			Category:   "custom",
			CustomChecks: []Check{{
				Name: "leak-test",
				Run: func(_ context.Context, _ RunOptions) []CheckResult {
					return []CheckResult{{Status: "unexpected", Category: "CUSTOM", Message: "saw sensitive-marker-12345"}}
				},
			}},
		})
		require.NoError(t, err)
		require.Len(t, trackedRes, 1)
		assert.Equal(t, StatusWarn, trackedRes[0].Status)
		assert.NotContains(t, trackedRes[0].Message, "sensitive-marker-12345")

		ssrfDoer := &countingHTTPDoer{fn: func(_ *http.Request) (*http.Response, error) {
			return nil, httpc.ErrBlockedByPolicy
		}}
		ssrfCfg := config.WithConfig(context.Background(), &config.Config{
			Catalogs: []config.CatalogConfig{{Name: "internal", Type: config.CatalogTypeOCI, URL: "oci://registry.example.com/org"}},
		})
		ssrfRes, err := Run(ssrfCfg, Options{BinaryName: "mycli", Category: CategoryCatalog, HTTPClient: ssrfDoer})
		require.NoError(t, err)
		ssrfCat, ok := findCheck(ssrfRes, CategoryCatalog, "catalog: internal")
		require.True(t, ok)
		assert.Contains(t, ssrfCat.Remediation, "allowedPrivateCIDRs")

		cancelCtx, cancel := context.WithCancel(context.Background())
		cancel()
		_, cancelErr := Run(cancelCtx, Options{BinaryName: "mycli"})
		assert.ErrorIs(t, cancelErr, context.Canceled)
	})
}

func TestRun_EdgeCasesAndInvariants(t *testing.T) {
	dataHome := isolatedXDG(t)

	t.Run("ListCachedTokens error with partial expired tokens warns instead of passing", func(t *testing.T) {
		reg := auth.NewRegistry()
		h := auth.NewMockHandler("corp-oauth")
		h.SetAuthenticated(&auth.Claims{Username: "alice@example.com"})
		h.StatusResult.ExpiresAt = time.Now().Add(time.Hour)
		h.ListCachedTokensResult = []*auth.CachedTokenInfo{
			{Scope: "api", IsExpired: true},
		}
		h.ListCachedTokensErr = errors.New("partial read failure: corrupted token")
		require.NoError(t, reg.Register(h))

		res, err := Run(auth.WithRegistry(context.Background(), reg), Options{
			BinaryName: "mycli",
			Category:   CategoryAuth,
			Offline:    true,
		})
		require.NoError(t, err)
		chk, ok := findCheck(res, CategoryAuth, "auth: corp-oauth")
		require.True(t, ok)
		assert.Equal(t, StatusWarn, chk.Status)
		assert.Contains(t, chk.Message, "1/1 readable cached token(s) expired")
		assert.Contains(t, chk.Message, "scan incomplete")
	})

	t.Run("non-authentication 4xx OCI registry responses warn while 200 passes", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusNotFound)
		}))
		defer srv.Close()

		host := srv.Listener.Addr().String()
		cfg := &config.Config{
			Catalogs: []config.CatalogConfig{
				{Name: "notfound-reg", Type: config.CatalogTypeOCI, URL: "http://" + host + "/org/cat", Insecure: true},
			},
		}
		res, err := Run(config.WithConfig(context.Background(), cfg), Options{
			BinaryName: "mycli",
			Category:   CategoryCatalog,
			HTTPClient: srv.Client(),
		})
		require.NoError(t, err)
		chk, ok := findCheck(res, CategoryCatalog, "catalog: notfound-reg")
		require.True(t, ok)
		assert.Equal(t, StatusWarn, chk.Status)
		assert.Contains(t, chk.Message, "HTTP 404")
	})

	t.Run("non-executable credential shims, targets, and explicit MCP commands report permission remediation", func(t *testing.T) {
		homeDir := t.TempDir()
		binDir := filepath.Join(homeDir, ".local", "bin")
		require.NoError(t, os.MkdirAll(binDir, 0o700))

		nonExecTarget := filepath.Join(t.TempDir(), "mycli-nonexec")
		require.NoError(t, os.WriteFile(nonExecTarget, []byte("not-exec"), 0o600))

		// Symlink shim pointing to 0600 target
		require.NoError(t, os.Symlink(nonExecTarget, filepath.Join(binDir, "git-credential-mycli")))

		// Regular 0600 custom credential helper
		require.NoError(t, os.WriteFile(filepath.Join(binDir, "docker-credential-mycli"), []byte("#!/bin/sh\necho custom\n"), 0o600))

		cliRes, err := Run(context.Background(), Options{
			BinaryName: "mycli",
			HomeDir:    homeDir,
			Category:   CategoryCLI,
			GOOS:       "linux",
			InspectExecutable: func(_ string) (update.ExecutableInfo, error) {
				return update.ExecutableInfo{ExecPath: nonExecTarget, ResolvedPath: nonExecTarget}, nil
			},
		})
		require.NoError(t, err)

		gitChk, ok := findCheck(cliRes, CategoryCLI, "git credential shim")
		require.True(t, ok)
		assert.Equal(t, StatusFail, gitChk.Status)
		assert.Contains(t, gitChk.Remediation, "chmod +x")

		dockChk, ok := findCheck(cliRes, CategoryCLI, "container credential shim")
		require.True(t, ok)
		assert.Equal(t, StatusFail, dockChk.Status)
		assert.Contains(t, dockChk.Remediation, "chmod +x")

		// Managed executable shim pointing to 0600 target
		homeDir2 := t.TempDir()
		binDir2 := filepath.Join(homeDir2, ".local", "bin")
		require.NoError(t, os.MkdirAll(binDir2, 0o700))
		shimBody := fmt.Sprintf("#!/bin/sh\n# mycli-managed forwarding shim\nexec %q git-credential \"$@\"\n", nonExecTarget)
		writeExecutableFixture(t, filepath.Join(binDir2, "git-credential-mycli"), []byte(shimBody))

		cliRes2, err := Run(context.Background(), Options{
			BinaryName: "mycli",
			HomeDir:    homeDir2,
			Category:   CategoryCLI,
			GOOS:       "linux",
		})
		require.NoError(t, err)
		gitChk2, ok := findCheck(cliRes2, CategoryCLI, "git credential shim")
		require.True(t, ok)
		assert.Equal(t, StatusFail, gitChk2.Status)
		assert.Contains(t, gitChk2.Message, "target")
		assert.Contains(t, gitChk2.Remediation, "chmod +x")

		// Explicit MCP command pointing to 0600 binary
		mcpWork := t.TempDir()
		require.NoError(t, os.MkdirAll(filepath.Join(mcpWork, ".vscode"), 0o700))
		mcpCfg := fmt.Sprintf(`{"servers":{"mycli":{"command":%q,"args":["mcp","serve"]}}}`, nonExecTarget)
		require.NoError(t, os.WriteFile(filepath.Join(mcpWork, ".vscode", "mcp.json"), []byte(mcpCfg), 0o600))

		mcpRes, err := Run(context.Background(), Options{
			BinaryName: "mycli",
			WorkDir:    mcpWork,
			HomeDir:    t.TempDir(),
			Category:   CategoryMCP,
			GOOS:       "linux",
		})
		require.NoError(t, err)
		vsChk, ok := findCheck(mcpRes, CategoryMCP, "mcp: vscode (project)")
		require.True(t, ok)
		assert.Equal(t, StatusWarn, vsChk.Status)
		assert.Contains(t, vsChk.Message, "not executable")
		assert.Contains(t, vsChk.Remediation, "chmod +x")
	})

	t.Run("orphaned encrypted secrets fail secrets check without deleting files", func(t *testing.T) {
		orphanSecretsDir := filepath.Join(dataHome, "orphancli", "secrets")
		require.NoError(t, os.MkdirAll(orphanSecretsDir, 0o700))
		orphanFile := filepath.Join(orphanSecretsDir, "token.enc")
		require.NoError(t, os.WriteFile(orphanFile, []byte("ciphertext"), 0o600))

		secRes, err := Run(context.Background(), Options{
			BinaryName: "orphancli",
			Category:   CategorySecrets,
			SecretsStoreCheck: func(_ string, _ bool) diagnose.Check {
				return diagnose.Check{
					Category: "secrets",
					Name:     "secrets store",
					Status:   diagnose.StatusOK,
					Message:  "no master key stored yet; it will be created on first use",
				}
			},
		})
		require.NoError(t, err)
		chk, ok := findCheck(secRes, CategorySecrets, "secrets store")
		require.True(t, ok)
		assert.Equal(t, StatusFail, chk.Status)
		assert.Contains(t, chk.Message, "without a master key")
		assert.Contains(t, chk.Remediation, "ORPHANCLI_SECRET_KEY")

		_, statErr := os.Stat(orphanFile)
		assert.NoError(t, statErr)
	})

	t.Run("all cached plugin versions are inspected and lock reconciles sub-solution refs and plugin sources", func(t *testing.T) {
		cacheDir := t.TempDir()
		pc := plugin.NewCache(cacheDir)
		// Older 1.0.0 is corrupted while newer 2.0.0 is valid for linux/arm64.
		_, err := pc.Put("multi-ver", "1.0.0", "linux/arm64", []byte("bad"))
		require.NoError(t, err)
		_, err = pc.Put("multi-ver", "2.0.0", "linux/arm64", buildMinimalELF64(183))
		require.NoError(t, err)

		workDir := t.TempDir()
		solYAML := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: app
  version: 1.0.0
bundle:
  plugins:
    - name: my-prov
      kind: provider
      version: "^1.0.0"
      source:
        registry: registry.example.com/new
        artifact: my-prov
  solutions:
    - name: deploy-k8s
      version: "^2.0.0"
spec:
  resolvers:
    sub:
      type: any
      resolve:
        with:
          - provider: solution
            inputs:
              source: deploy-k8s
`
		require.NoError(t, os.WriteFile(filepath.Join(workDir, "solution.yaml"), []byte(solYAML), 0o600))

		vendorDir := filepath.Join(workDir, ".scafctl", "vendor")
		require.NoError(t, os.MkdirAll(filepath.Join(vendorDir, "deploy-k8s@1.2.0"), 0o700))

		driftLock := &bundler.LockFile{
			Version: bundler.LockFileVersion,
			Plugins: []bundler.LockPlugin{
				{
					Name:       "my-prov",
					Kind:       "provider",
					Version:    "1.2.0",
					Constraint: "^1.0.0",
					Digest:     "sha256:abcd",
					Source:     &bundler.LockPluginSource{Registry: "registry.example.com/old"},
				},
			},
			Solutions: map[string]bundler.LockSolution{
				"deploy-k8s": {
					Name:       "deploy-k8s",
					Version:    "1.2.0",
					Constraint: "^1.0.0",
					VendoredAt: ".scafctl/vendor/deploy-k8s@1.2.0/",
					Digest:     "sha256:1111",
				},
			},
		}
		require.NoError(t, bundler.WriteLockFile(filepath.Join(workDir, bundler.DefaultLockFileName), driftLock))

		res, err := Run(context.Background(), Options{
			BinaryName:     "mycli",
			WorkDir:        workDir,
			PluginCacheDir: cacheDir,
			Category:       CategoryPlugins,
			GOOS:           "linux",
			GOARCH:         "arm64",
		})
		require.NoError(t, err)

		oldPlugChk, ok := findCheck(res, CategoryPlugins, "plugin: multi-ver@1.0.0")
		require.True(t, ok, "older corrupted cached version must not be hidden by newer healthy version")
		assert.Equal(t, StatusFail, oldPlugChk.Status)

		lockChk, ok := findCheck(res, CategoryPlugins, bundler.DefaultLockFileName)
		require.True(t, ok)
		assert.Equal(t, StatusWarn, lockChk.Status)
		assert.Contains(t, lockChk.Message, "declared plugin my-prov (provider) missing from lock")
		assert.Contains(t, lockChk.Message, "stale plugin my-prov (provider) in lock")
		assert.Contains(t, lockChk.Message, "sub-solution deploy-k8s changed since it was locked")

		// Now align lock source and dependency constraint and verify StatusPass.
		require.NoError(t, os.MkdirAll(filepath.Join(vendorDir, "deploy-k8s@2.1.0"), 0o700))

		alignedLock := &bundler.LockFile{
			Version: bundler.LockFileVersion,
			Plugins: []bundler.LockPlugin{
				{
					Name:       "my-prov",
					Kind:       "provider",
					Version:    "1.2.0",
					Constraint: "^1.0.0",
					Digest:     "sha256:abcd",
					Source:     &bundler.LockPluginSource{Registry: "registry.example.com/new"},
				},
			},
			Solutions: map[string]bundler.LockSolution{
				"deploy-k8s": {
					Name:       "deploy-k8s",
					Version:    "2.1.0",
					Constraint: "^2.0.0",
					VendoredAt: ".scafctl/vendor/deploy-k8s@2.1.0/",
					Digest:     "sha256:2222",
				},
			},
		}
		require.NoError(t, bundler.WriteLockFile(filepath.Join(workDir, bundler.DefaultLockFileName), alignedLock))

		resAligned, err := Run(context.Background(), Options{
			BinaryName:     "mycli",
			WorkDir:        workDir,
			PluginCacheDir: t.TempDir(),
			Category:       CategoryPlugins,
			GOOS:           "linux",
			GOARCH:         "arm64",
		})
		require.NoError(t, err)
		lockAlignedChk, ok := findCheck(resAligned, CategoryPlugins, bundler.DefaultLockFileName)
		require.True(t, ok)
		assert.Equal(t, StatusPass, lockAlignedChk.Status, "message: %s", lockAlignedChk.Message)
	})

	t.Run("malformed schemed URL redaction, symlinked config, compatible secondary dep refs, relative project MCP cmd, and read-only legacy Windows cache", func(t *testing.T) {
		malformed := strings.Join([]string{"https://", "reguser", ":", "pa%ss-secret", "@registry.example.com/repo"}, "")
		sanitized := sanitizeCatalogURLForDisplay(malformed)
		assert.Equal(t, "<malformed-catalog-url>", sanitized)
		assert.NotContains(t, sanitized, "pa%ss-secret")

		// Symlinked explicit config file targeting another directory
		realCfgDir := t.TempDir()
		realCfgFile := filepath.Join(realCfgDir, "real-config.yaml")
		require.NoError(t, os.WriteFile(realCfgFile, []byte("version: 1\n"), 0o600))
		symlinkCfgFile := filepath.Join(t.TempDir(), "config.yaml")
		require.NoError(t, os.Symlink(realCfgFile, symlinkCfgFile))

		cfgRes, err := Run(context.Background(), Options{
			BinaryName: "mycli",
			ConfigPath: symlinkCfgFile,
			Category:   CategoryConfig,
		})
		require.NoError(t, err)
		cfgChk, ok := findCheck(cfgRes, CategoryConfig, "config file")
		require.True(t, ok)
		assert.Equal(t, StatusPass, cfgChk.Status)

		// Two references to one declared sub-solution share a single lock entry
		dedupDir := t.TempDir()
		dedupSol := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: dedup-app
  version: 1.0.0
bundle:
  solutions:
    - name: shared-sub
      version: "^1.5.0"
spec:
  resolvers:
    first:
      type: any
      resolve:
        with:
          - provider: solution
            inputs:
              source: shared-sub
    second:
      type: any
      resolve:
        with:
          - provider: solution
            inputs:
              source: shared-sub
`
		require.NoError(t, os.WriteFile(filepath.Join(dedupDir, "solution.yaml"), []byte(dedupSol), 0o600))
		require.NoError(t, os.MkdirAll(filepath.Join(dedupDir, ".scafctl", "vendor", "shared-sub@1.5.2"), 0o700))

		dedupLock := &bundler.LockFile{
			Version: bundler.LockFileVersion,
			Solutions: map[string]bundler.LockSolution{"shared-sub": {
				Name:       "shared-sub",
				Version:    "1.5.2",
				Constraint: "^1.5.0",
				VendoredAt: ".scafctl/vendor/shared-sub@1.5.2/",
				Digest:     "sha256:3333",
			}},
		}
		require.NoError(t, bundler.WriteLockFile(filepath.Join(dedupDir, bundler.DefaultLockFileName), dedupLock))

		dedupRes, err := Run(context.Background(), Options{
			BinaryName:     "mycli",
			WorkDir:        dedupDir,
			PluginCacheDir: t.TempDir(),
			Category:       CategoryPlugins,
		})
		require.NoError(t, err)
		dedupLockChk, ok := findCheck(dedupRes, CategoryPlugins, bundler.DefaultLockFileName)
		require.True(t, ok)
		assert.Equal(t, StatusPass, dedupLockChk.Status, "message: %s", dedupLockChk.Message)

		// Relative project-scope MCP command resolved against WorkDir rather than process CWD
		projDir := t.TempDir()
		require.NoError(t, os.MkdirAll(filepath.Join(projDir, "bin"), 0o700))
		relBin := filepath.Join(projDir, "bin", "mycli")
		writeExecutableFixture(t, relBin, []byte("bin"))
		require.NoError(t, os.MkdirAll(filepath.Join(projDir, ".vscode"), 0o700))
		require.NoError(t, os.WriteFile(filepath.Join(projDir, ".vscode", "mcp.json"), []byte(`{"servers":{"mycli":{"command":"./bin/mycli","args":["mcp","serve"]}}}`), 0o600))

		mcpRelRes, err := Run(context.Background(), Options{
			BinaryName: "mycli",
			WorkDir:    projDir,
			HomeDir:    t.TempDir(),
			Category:   CategoryMCP,
			GOOS:       "linux",
			InspectExecutable: func(_ string) (update.ExecutableInfo, error) {
				resolvedRel, _ := filepath.EvalSymlinks(relBin)
				return update.ExecutableInfo{ExecPath: relBin, ResolvedPath: resolvedRel}, nil
			},
		})
		require.NoError(t, err)
		relMcpChk, ok := findCheck(mcpRelRes, CategoryMCP, "mcp: vscode (project)")
		require.True(t, ok)
		assert.Equal(t, StatusPass, relMcpChk.Status, "message: %s", relMcpChk.Message)

		// Read-only plugin cache lookup does not rename legacy extensionless Windows binaries
		winCacheRoot := t.TempDir()
		legacyWinDir := filepath.Join(winCacheRoot, "legacy-auth", "1.0.0", "windows-amd64")
		require.NoError(t, os.MkdirAll(legacyWinDir, 0o700))
		legacyWinBin := filepath.Join(legacyWinDir, "legacy-auth")
		require.NoError(t, os.WriteFile(legacyWinBin, []byte{'M', 'Z', 0, 0}, 0o600))

		roRes, found, roErr := plugin.ResolveCachedPlugin(
			context.Background(),
			solution.PluginDependency{Name: "legacy-auth", Kind: solution.PluginKindProvider},
			plugin.CachedResolveConfig{
				CacheDir: winCacheRoot,
				Platform: "windows/amd64",
				ReadOnly: true,
			},
		)
		require.NoError(t, roErr)
		require.True(t, found)
		assert.Equal(t, legacyWinBin, roRes.Path)

		_, legacyStillExistsErr := os.Stat(legacyWinBin)
		assert.NoError(t, legacyStillExistsErr, "legacy extensionless Windows binary must not be renamed in ReadOnly mode")
		_, migratedExeErr := os.Stat(legacyWinBin + ".exe")
		assert.True(t, os.IsNotExist(migratedExeErr), ".exe file must not be created in ReadOnly mode")

		// Non-executable cached plugin binary fails and includes @version --no-cache in remediation
		nonExecCacheRoot := t.TempDir()
		nonExecDir := filepath.Join(nonExecCacheRoot, "broken-exec", "1.4.2", "linux-amd64")
		require.NoError(t, os.MkdirAll(nonExecDir, 0o700))
		require.NoError(t, os.WriteFile(filepath.Join(nonExecDir, "broken-exec"), []byte("#!/bin/sh\nexit 0\n"), 0o600))
		nonExecRes, err := Run(context.Background(), Options{
			BinaryName:     "mycli",
			PluginCacheDir: nonExecCacheRoot,
			Category:       CategoryPlugins,
			GOOS:           "linux",
			GOARCH:         "amd64",
		})
		require.NoError(t, err)
		nonExecChk, ok := findCheck(nonExecRes, CategoryPlugins, "plugin: broken-exec@1.4.2")
		require.True(t, ok)
		assert.Equal(t, StatusFail, nonExecChk.Status)
		assert.Equal(t, "mycli plugins install broken-exec@1.4.2 --kind provider --no-cache", nonExecChk.Remediation)

		// VendoredAt outside .scafctl/vendor/ fails lock consistency check
		outsideDir := t.TempDir()
		require.NoError(t, os.MkdirAll(filepath.Join(outsideDir, "copies"), 0o700))
		outsideBytes := []byte("apiVersion: scafctl.io/v1\nkind: Solution\nmetadata:\n  name: child\n  version: 1.0.0\n")
		require.NoError(t, os.WriteFile(filepath.Join(outsideDir, "copies", "child@1.0.0.yaml"), outsideBytes, 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(outsideDir, "solution.yaml"), []byte("apiVersion: scafctl.io/v1\nkind: Solution\nmetadata:\n  name: root\n  version: 1.0.0\nspec:\n  resolvers:\n    sub:\n      resolve:\n        with:\n          - provider: solution\n            inputs:\n              source: child@1.0.0\n"), 0o600))
		outsideSum := sha256.Sum256(outsideBytes)
		outsideLock := &bundler.LockFile{
			Version: bundler.LockFileVersion,
			Solutions: map[string]bundler.LockSolution{"child": {
				Name:       "child",
				Version:    "1.0.0",
				VendoredAt: "copies/child@1.0.0.yaml",
				Digest:     fmt.Sprintf("sha256:%x", outsideSum),
			}},
		}
		require.NoError(t, bundler.WriteLockFile(filepath.Join(outsideDir, bundler.DefaultLockFileName), outsideLock))
		outsideRes, err := Run(context.Background(), Options{
			BinaryName:     "mycli",
			WorkDir:        outsideDir,
			PluginCacheDir: t.TempDir(),
			Category:       CategoryPlugins,
		})
		require.NoError(t, err)
		outsideChk, ok := findCheck(outsideRes, CategoryPlugins, bundler.DefaultLockFileName)
		require.True(t, ok)
		assert.Equal(t, StatusFail, outsideChk.Status)
		assert.Contains(t, outsideChk.Message, "must be within .scafctl/vendor")

		// Shell-safe remediation quoting
		assert.Equal(t, "chmod +x '/opt/o'\\''reilly/mycli' # or: mycli mcp init", execPermissionRemediation("/opt/o'reilly/mycli", "linux", "mycli mcp init"))
	})
}

func TestRun_MultiCategoryWorkspaceVarsShellMCPAndAuthInfo(t *testing.T) {
	t.Parallel()

	t.Run("NormalizeCategories and Summarize handle multi-category filters and StatusInfo", func(t *testing.T) {
		t.Parallel()
		cats, err := NormalizeCategories("", []string{"cli,mcp", "secrets"}, nil)
		require.NoError(t, err)
		assert.Equal(t, []string{CategoryCLI, CategoryMCP, CategorySecrets}, cats)

		cats2, err := NormalizeCategories("config,catalogs", []string{"plugin"}, nil)
		require.NoError(t, err)
		assert.Equal(t, []string{CategoryConfig, CategoryCatalog, CategoryPlugins}, cats2)

		_, err = NormalizeCategories("", []string{"cli,bogus"}, nil)
		require.ErrorIs(t, err, ErrUnknownCategory)

		_, err = NormalizeCategories("", []string{"", ""}, nil)
		require.ErrorIs(t, err, ErrUnknownCategory)

		_, err = NormalizeCategories("", []string{"   "}, nil)
		require.ErrorIs(t, err, ErrUnknownCategory)

		none, err := NormalizeCategories("", nil, nil)
		require.NoError(t, err)
		assert.Nil(t, none)

		sum := Summarize([]CheckResult{
			{Status: StatusPass},
			{Status: StatusInfo},
			{Status: StatusWarn},
			{Status: StatusFail},
			{Status: Status("custom-unknown")},
		})
		assert.Equal(t, 1, sum.Passed)
		assert.Equal(t, 1, sum.Info)
		assert.Equal(t, 2, sum.Warnings)
		assert.Equal(t, 1, sum.Failed)
		assert.Equal(t, 5, sum.Total)
	})

	t.Run("unauthenticated auth handlers keep expired-token warnings while collapsing clean ones to StatusInfo", func(t *testing.T) {
		t.Parallel()
		authReg := auth.NewRegistry()

		cleanEntra := auth.NewMockHandler("entra")
		cleanGitHub := auth.NewMockHandler("github")

		expiredGCP := auth.NewMockHandler("gcp")
		expiredGCP.ListCachedTokensResult = []*auth.CachedTokenInfo{
			{Scope: "cloud-platform", IsExpired: true},
		}

		brokenCache := auth.NewMockHandler("openshift")
		brokenCache.ListCachedTokensErr = errors.New("corrupt token metadata")

		expiredSession := auth.NewMockHandler("oauth-expired")
		expiredSession.StatusResult = &auth.Status{Authenticated: false, Reason: "session expired"}

		corruptMeta := auth.NewMockHandler("oauth-corrupt")
		corruptMeta.StatusResult = &auth.Status{Authenticated: false, Reason: "metadata corrupt or unreadable"}

		require.NoError(t, authReg.Register(cleanEntra))
		require.NoError(t, authReg.Register(cleanGitHub))
		require.NoError(t, authReg.Register(expiredGCP))
		require.NoError(t, authReg.Register(brokenCache))
		require.NoError(t, authReg.Register(expiredSession))
		require.NoError(t, authReg.Register(corruptMeta))

		ctx := auth.WithRegistry(context.Background(), authReg)
		res, err := Run(ctx, Options{
			BinaryName: "mycli",
			Categories: []string{CategoryAuth},
			Offline:    true,
		})
		require.NoError(t, err)

		gcpChk, ok := findCheck(res, CategoryAuth, "auth: gcp")
		require.True(t, ok)
		assert.Equal(t, StatusWarn, gcpChk.Status)
		assert.Equal(t, "mycli auth token purge gcp", gcpChk.Remediation)

		ocpChk, ok := findCheck(res, CategoryAuth, "auth: openshift")
		require.True(t, ok)
		assert.Equal(t, StatusWarn, ocpChk.Status)
		assert.Equal(t, "mycli auth login openshift", ocpChk.Remediation)

		expSessChk, ok := findCheck(res, CategoryAuth, "auth: oauth-expired")
		require.True(t, ok)
		assert.Equal(t, StatusWarn, expSessChk.Status)
		assert.Contains(t, expSessChk.Message, "session expired")
		assert.Equal(t, "mycli auth login oauth-expired", expSessChk.Remediation)

		corruptChk, ok := findCheck(res, CategoryAuth, "auth: oauth-corrupt")
		require.True(t, ok)
		assert.Equal(t, StatusWarn, corruptChk.Status)
		assert.Contains(t, corruptChk.Message, "metadata corrupt or unreadable")
		assert.Equal(t, "mycli auth diagnose oauth-corrupt", corruptChk.Remediation)

		infoChk, ok := findCheck(res, CategoryAuth, "not logged in")
		require.True(t, ok)
		assert.Equal(t, StatusInfo, infoChk.Status)
		assert.Empty(t, infoChk.Remediation)
		assert.Equal(t, "entra, github (run 'mycli auth login <handler>' when needed)", infoChk.Message)
	})

	t.Run("expands VS Code workspace variables and evaluates shell-wrapped MCP commands safely", func(t *testing.T) {
		t.Parallel()
		workDir := t.TempDir()
		homeDir := t.TempDir()

		distDir := filepath.Join(workDir, "dist")
		require.NoError(t, os.MkdirAll(distDir, 0o700))
		currentBin := filepath.Join(distDir, "mycli")
		writeExecutableFixture(t, currentBin, []byte("current"))
		resolvedCurrent, _ := filepath.EvalSymlinks(currentBin)

		oldDir := filepath.Join(t.TempDir(), "old")
		require.NoError(t, os.MkdirAll(oldDir, 0o700))
		oldBin := filepath.Join(oldDir, "mycli")
		writeExecutableFixture(t, oldBin, []byte("old"))

		shellBin := filepath.Join(t.TempDir(), "sh")
		writeExecutableFixture(t, shellBin, []byte("sh"))

		// 1. Project-scope .vscode/mcp.json with ${workspaceFolder}/dist/mycli -> StatusPass
		require.NoError(t, os.MkdirAll(filepath.Join(workDir, ".vscode"), 0o700))
		vscodeJSON := `{"servers":{"mycli":{"type":"stdio","command":"${workspaceFolder}/dist/mycli","args":["mcp","serve"]}}}`
		require.NoError(t, os.WriteFile(filepath.Join(workDir, ".vscode", "mcp.json"), []byte(vscodeJSON), 0o600))

		// 2. Project-scope .cursor/mcp.json with custom PATH= shell wrapper -> StatusInfo (not statically simulated)
		require.NoError(t, os.MkdirAll(filepath.Join(workDir, ".cursor"), 0o700))
		cursorJSON := fmt.Sprintf(`{"mcpServers":{"mycli-dev":{"command":%q,"args":["-ce","API_TOKEN=topsecret-value PATH=%s:$PATH mycli mcp serve"]}}}`, shellBin, distDir)
		require.NoError(t, os.WriteFile(filepath.Join(workDir, ".cursor", "mcp.json"), []byte(cursorJSON), 0o600))

		// 3. Project-scope .mcp.json with simple single-command shell wrapper pointing at outdated binary -> StatusWarn
		claudeJSON := fmt.Sprintf(`{"mcpServers":{"mycli":{"command":%q,"args":["-lc","exec '%s' mcp serve"]}}}`, shellBin, oldBin)
		require.NoError(t, os.WriteFile(filepath.Join(workDir, ".mcp.json"), []byte(claudeJSON), 0o600))

		// 4. User-scope opencode config with missing shell binary -> StatusWarn
		ocUserDir := filepath.Join(homeDir, ".config", "opencode")
		require.NoError(t, os.MkdirAll(ocUserDir, 0o700))
		require.NoError(t, os.WriteFile(
			filepath.Join(ocUserDir, "opencode.json"),
			[]byte(`{"mcp":{"mycli":{"type":"local","command":["/nonexistent/zsh","-c","mycli mcp serve"]}}}`),
			0o600,
		))

		res, err := Run(context.Background(), Options{
			BinaryName: "mycli",
			WorkDir:    workDir,
			HomeDir:    homeDir,
			Categories: []string{"mcp"},
			GOOS:       "linux",
			InspectExecutable: func(_ string) (update.ExecutableInfo, error) {
				return update.ExecutableInfo{ExecPath: currentBin, ResolvedPath: resolvedCurrent}, nil
			},
			LookPath: func(file string) (string, error) {
				if file == "sh" {
					return shellBin, nil
				}
				return "", os.ErrNotExist
			},
		})
		require.NoError(t, err)

		vsChk, ok := findCheck(res, CategoryMCP, "mcp: vscode (project)")
		require.True(t, ok)
		assert.Equal(t, StatusPass, vsChk.Status, "message: %s", vsChk.Message)

		curChk, ok := findCheck(res, CategoryMCP, "mcp: cursor (project)")
		require.True(t, ok)
		assert.Equal(t, StatusInfo, curChk.Status, "message: %s", curChk.Message)
		assert.Contains(t, curChk.Message, "custom shell wrapper")
		assert.NotContains(t, curChk.Message, "topsecret-value", "inline shell env values must never leak in messages")

		clChk, ok := findCheck(res, CategoryMCP, "mcp: claude (project)")
		require.True(t, ok)
		assert.Equal(t, StatusWarn, clChk.Status)
		assert.Contains(t, clChk.Message, "outdated binary")

		ocChk, ok := findCheck(res, CategoryMCP, "mcp: opencode (user)")
		require.True(t, ok)
		assert.Equal(t, StatusWarn, ocChk.Status)
		assert.Contains(t, ocChk.Message, "points to missing shell")

		// 5. Windows cmd /c (custom multi-statement -> StatusInfo) and pwsh -Command (simple -> StatusPass)
		winWork := t.TempDir()
		winBin := filepath.Join(winWork, "mycli.exe")
		require.NoError(t, os.WriteFile(winBin, []byte("MZ"), 0o600))
		require.NoError(t, os.MkdirAll(filepath.Join(winWork, ".vscode"), 0o700))
		require.NoError(t, os.WriteFile(
			filepath.Join(winWork, ".vscode", "mcp.json"),
			[]byte(`{"servers":{"mycli":{"command":"pwsh","args":["-NoProfile","-Command","${workspaceRoot}/mycli.exe mcp serve"]}}}`),
			0o600,
		))
		require.NoError(t, os.MkdirAll(filepath.Join(winWork, ".cursor"), 0o700))
		require.NoError(t, os.WriteFile(
			filepath.Join(winWork, ".cursor", "mcp.json"),
			[]byte(fmt.Sprintf(`{"mcpServers":{"mycli":{"command":"cmd.exe","args":["/d","/s","/c","set PATH=C:\\first;%s& mycli mcp serve"]}}}`, winWork)),
			0o600,
		))

		winRes, err := Run(context.Background(), Options{
			BinaryName: "mycli",
			WorkDir:    winWork,
			HomeDir:    t.TempDir(),
			Categories: []string{"mcp"},
			GOOS:       "windows",
			InspectExecutable: func(_ string) (update.ExecutableInfo, error) {
				resolvedWin, _ := filepath.EvalSymlinks(winBin)
				return update.ExecutableInfo{ExecPath: winBin, ResolvedPath: resolvedWin}, nil
			},
			LookPath: func(file string) (string, error) {
				switch strings.ToLower(file) {
				case "pwsh", "cmd.exe":
					return `C:\Windows\System32\` + file, nil
				case "mycli", "mycli.exe":
					return `C:\stale\mycli.exe`, nil
				default:
					return "", os.ErrNotExist
				}
			},
		})
		require.NoError(t, err)
		winVS, ok := findCheck(winRes, CategoryMCP, "mcp: vscode (project)")
		require.True(t, ok)
		assert.Equal(t, StatusPass, winVS.Status, "message: %s", winVS.Message)

		winCur, ok := findCheck(winRes, CategoryMCP, "mcp: cursor (project)")
		require.True(t, ok)
		assert.Equal(t, StatusInfo, winCur.Status, "message: %s", winCur.Message)

		// 6. Single-quoted literal '$HOME/...' warns missing binary; unterminated quote and empty-command warn invalid
		litDir := t.TempDir()
		require.NoError(t, os.MkdirAll(filepath.Join(litDir, ".vscode"), 0o700))
		require.NoError(t, os.WriteFile(
			filepath.Join(litDir, ".vscode", "mcp.json"),
			[]byte(fmt.Sprintf(`{"servers":{"mycli":{"command":%q,"args":["-c","'$HOME/.local/bin/mycli' mcp serve"]}}}`, shellBin)),
			0o600,
		))
		require.NoError(t, os.MkdirAll(filepath.Join(litDir, ".cursor"), 0o700))
		require.NoError(t, os.WriteFile(
			filepath.Join(litDir, ".cursor", "mcp.json"),
			[]byte(fmt.Sprintf(`{"mcpServers":{"mycli":{"command":%q,"args":["-c","\"\" '%s' mcp serve"]}}}`, shellBin, currentBin)),
			0o600,
		))
		require.NoError(t, os.WriteFile(
			filepath.Join(litDir, ".mcp.json"),
			[]byte(fmt.Sprintf(`{"mcpServers":{"mycli":{"command":%q,"args":["-c","'%s mcp serve"]}}}`, shellBin, currentBin)),
			0o600,
		))
		litRes, err := Run(context.Background(), Options{
			BinaryName: "mycli",
			WorkDir:    litDir,
			HomeDir:    homeDir,
			Categories: []string{"mcp"},
			GOOS:       "linux",
			InspectExecutable: func(_ string) (update.ExecutableInfo, error) {
				return update.ExecutableInfo{ExecPath: currentBin, ResolvedPath: resolvedCurrent}, nil
			},
			LookPath: func(_ string) (string, error) {
				return "", os.ErrNotExist
			},
		})
		require.NoError(t, err)
		vsLit, found := findCheck(litRes, CategoryMCP, "mcp: vscode (project)")
		require.True(t, found)
		assert.Equal(t, StatusWarn, vsLit.Status)
		assert.Contains(t, vsLit.Message, "missing binary")
		for _, badChkName := range []string{"mcp: cursor (project)", "mcp: claude (project)"} {
			chk, ok := findCheck(litRes, CategoryMCP, badChkName)
			require.True(t, ok)
			assert.Equal(t, StatusWarn, chk.Status)
			assert.Contains(t, chk.Message, "does not invoke")
		}
	})
}

func TestRun_RelocatedXDGConfigHomeUserMCP(t *testing.T) {
	relocCfg := t.TempDir()
	fakeHome := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", relocCfg)
	t.Setenv("HOME", fakeHome)
	t.Setenv("USERPROFILE", fakeHome)

	binPath := filepath.Join(fakeHome, ".local", "bin", "mycli")
	require.NoError(t, os.MkdirAll(filepath.Dir(binPath), 0o700))
	writeExecutableFixture(t, binPath, []byte("bin"))
	resolvedBin, _ := filepath.EvalSymlinks(binPath)

	ocDir := filepath.Join(relocCfg, "opencode")
	require.NoError(t, os.MkdirAll(ocDir, 0o700))
	require.NoError(t, os.WriteFile(
		filepath.Join(ocDir, "opencode.json"),
		[]byte(fmt.Sprintf(`{"mcp":{"mycli":{"type":"local","command":["/bin/sh","-ce","'%s' mcp serve"]}}}`, binPath)),
		0o600,
	))

	res, err := Run(context.Background(), Options{
		BinaryName: "mycli",
		WorkDir:    t.TempDir(),
		Categories: []string{"mcp"},
		GOOS:       "linux",
		InspectExecutable: func(_ string) (update.ExecutableInfo, error) {
			return update.ExecutableInfo{ExecPath: binPath, ResolvedPath: resolvedBin}, nil
		},
	})
	require.NoError(t, err)
	ocUserChk, ok := findCheck(res, CategoryMCP, "mcp: opencode (user)")
	require.True(t, ok, "expected opencode user config from relocated XDG_CONFIG_HOME")
	assert.Equal(t, StatusPass, ocUserChk.Status, "message: %s", ocUserChk.Message)

	// config.d fragment with unknown key warns even when main config.yaml does not exist
	cfgD := filepath.Join(relocCfg, "mycli", "config.d")
	require.NoError(t, os.MkdirAll(cfgD, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(cfgD, "10-typo.yaml"), []byte("htpClient:\n  timeout: 5s\n"), 0o600))
	cfgRes, err := Run(config.WithConfig(context.Background(), &config.Config{Version: 1}), Options{
		BinaryName: "mycli",
		Categories: []string{"config"},
	})
	require.NoError(t, err)
	cfgChk, ok := findCheck(cfgRes, CategoryConfig, "config file")
	require.True(t, ok)
	assert.Equal(t, StatusWarn, cfgChk.Status)
	assert.Contains(t, cfgChk.Message, "unrecognized keys")
}

func TestRun_AuthHandler_ResolvesActiveProfileForTokenScan(t *testing.T) {
	reg := auth.NewRegistry()
	h := auth.NewMockHandler("entra")
	h.SetAuthenticated(&auth.Claims{Email: "dev@example.com"})
	h.ListCachedTokensResult = []*auth.CachedTokenInfo{
		{Handler: "entra", TokenKind: "access", IsExpired: false},
	}
	require.NoError(t, reg.Register(h))

	ctx := auth.WithRegistry(context.Background(), reg)
	ctx = auth.WithGlobalProfile(ctx, "work")

	results, err := Run(ctx, Options{
		BinaryName: "scafctl",
		Category:   CategoryAuth,
		Offline:    true,
	})
	require.NoError(t, err)
	assert.Equal(t, "work", h.LastContextProfile)
	require.NotEmpty(t, results)
	assert.Equal(t, StatusPass, results[0].Status)
}

func TestReconcileLockSolutions(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		lock     map[string]bundler.LockSolution
		declared []solution.SubSolution
		want     []string
	}{
		{
			name: "consistent",
			lock: map[string]bundler.LockSolution{
				"a":    {Name: "a", Version: "1.2.0", Constraint: "^1.0.0"},
				"util": {Source: &solution.DependencySource{Path: "./util.yaml"}},
			},
			declared: []solution.SubSolution{
				{Name: "a", Version: "^1.0.0"},
				{Name: "util", Source: &solution.DependencySource{Path: "./util.yaml"}},
			},
		},
		{
			name: "missing, changed, and stale",
			lock: map[string]bundler.LockSolution{
				"old": {Name: "old", Version: "0.1.0"},
				"a":   {Name: "a", Version: "1.0.0", Constraint: "^1.0.0"},
			},
			declared: []solution.SubSolution{
				{Name: "new", Version: "1.0.0"},
				{Name: "a", Version: "^2.0.0"},
			},
			want: []string{
				"declared sub-solution new missing from lock",
				"sub-solution a changed since it was locked",
				"stale sub-solution old in lock not declared in bundle.solutions",
			},
		},
		{
			name: "source changed",
			lock: map[string]bundler.LockSolution{"a": {Name: "a", Version: "1.0.0", Constraint: "^1.0.0"}},
			declared: []solution.SubSolution{
				{Name: "a", Version: "^1.0.0", Source: &solution.DependencySource{Registry: "ghcr.io/acme"}},
			},
			want: []string{"sub-solution a changed since it was locked"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := reconcileLockSolutions(&bundler.LockFile{Solutions: tt.lock}, tt.declared)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestCheckVendoredDirs(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(root, bundler.VendorDirName, "ok@1.0.0"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(root, bundler.VendorDirName, "file@1.0.0"), []byte("x"), 0o600))

	lf := &bundler.LockFile{Solutions: map[string]bundler.LockSolution{
		"ok":      {VendoredAt: bundler.VendorDirName + "/ok@1.0.0/"},
		"path":    {},
		"missing": {VendoredAt: bundler.VendorDirName + "/missing@1.0.0/"},
		"escape":  {VendoredAt: "../outside/"},
		"file":    {VendoredAt: bundler.VendorDirName + "/file@1.0.0"},
	}}
	reasons, fatal := checkVendoredDirs(root, lf)
	assert.True(t, fatal)
	assert.Equal(t, []string{
		`vendored sub-solution escape has invalid path "../outside/" (must be within ` + bundler.VendorDirName + ")",
		"invalid vendored directory " + bundler.VendorDirName + "/file@1.0.0: not a directory",
		"missing vendored directory " + bundler.VendorDirName + "/missing@1.0.0/ for missing",
	}, reasons)

	reasons, fatal = checkVendoredDirs(root, &bundler.LockFile{Solutions: map[string]bundler.LockSolution{
		"missing": {VendoredAt: bundler.VendorDirName + "/missing@1.0.0/"},
	}})
	assert.False(t, fatal, "a missing directory is repairable")
	assert.Len(t, reasons, 1)

	reasons, fatal = checkVendoredDirs(root, &bundler.LockFile{})
	assert.False(t, fatal)
	assert.Empty(t, reasons)
}
