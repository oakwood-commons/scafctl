// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"debug/elf"
	"debug/macho"
	"debug/pe"
	"encoding/base64"
	"encoding/binary"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Masterminds/semver/v3"
	"github.com/oakwood-commons/scafctl/pkg/auth"
	"github.com/oakwood-commons/scafctl/pkg/auth/diagnose"
	"github.com/oakwood-commons/scafctl/pkg/catalog"
	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/httpc"
	"github.com/oakwood-commons/scafctl/pkg/plugin"
	"github.com/oakwood-commons/scafctl/pkg/redact"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/solution/bundler"
	"github.com/oakwood-commons/scafctl/pkg/update"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	zkeyring "github.com/zalando/go-keyring"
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

type countingPluginCatalogFetcher struct {
	calls     atomic.Int32
	resolveFn func(ctx context.Context, name string, kind catalog.ArtifactKind, constraint string) (catalog.ArtifactInfo, error)
}

func (c *countingPluginCatalogFetcher) ResolvePlugin(ctx context.Context, name string, kind catalog.ArtifactKind, constraint string, _ ...catalog.Option) (catalog.ArtifactInfo, error) {
	c.calls.Add(1)
	if c.resolveFn != nil {
		return c.resolveFn(ctx, name, kind, constraint)
	}
	return catalog.ArtifactInfo{}, errors.New("unexpected plugin catalog call")
}

func (c *countingPluginCatalogFetcher) FetchPlugin(_ context.Context, _ string, _ catalog.ArtifactKind, _, _ string, _ ...catalog.Option) ([]byte, catalog.ArtifactInfo, error) {
	c.calls.Add(1)
	return nil, catalog.ArtifactInfo{}, errors.New("unexpected plugin fetch call")
}

func (c *countingPluginCatalogFetcher) ResolveContentDigest(_ context.Context, _ string, _ catalog.ArtifactKind, _, _, _ string, _ ...catalog.Option) (catalog.ContentDigestInfo, error) {
	c.calls.Add(1)
	return catalog.ContentDigestInfo{}, errors.New("unexpected content digest call")
}

type countingUpdateBackend struct {
	calls    atomic.Int32
	latestFn func(ctx context.Context, opts update.ResolveOptions) (*update.Release, error)
}

func (c *countingUpdateBackend) Latest(ctx context.Context, opts update.ResolveOptions) (*update.Release, error) {
	c.calls.Add(1)
	if c.latestFn != nil {
		return c.latestFn(ctx, opts)
	}
	return nil, errors.New("unexpected release lookup")
}

func (c *countingUpdateBackend) ListReleases(_ context.Context, _ update.ListOptions) ([]update.Release, error) {
	c.calls.Add(1)
	return nil, errors.New("unexpected release list call")
}

func (c *countingUpdateBackend) Download(_ context.Context, _ update.Asset, _ io.Writer) error {
	c.calls.Add(1)
	return errors.New("unexpected download call")
}

func writeTestSelfSignedCertPEM(t *testing.T, destPath string) {
	t.Helper()
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "test-ca.local"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		IsCA:         true,
		KeyUsage:     x509.KeyUsageCertSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &priv.PublicKey, priv)
	require.NoError(t, err)
	pemBytes := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	require.NoError(t, os.WriteFile(destPath, pemBytes, 0o600))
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
	zkeyring.MockInit()
	t.Cleanup(zkeyring.MockRestore)
	cfgHome := t.TempDir()
	dataHome := t.TempDir()
	cacheHome := t.TempDir()
	fakeHome := t.TempDir()
	kcDir := filepath.Join(fakeHome, "Library", "Keychains")
	require.NoError(t, os.MkdirAll(kcDir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(kcDir, "login.keychain-db"), []byte{}, 0o600))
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
	t.Setenv("HTTP_PROXY", "")
	t.Setenv("http_proxy", "")
	t.Setenv("HTTPS_PROXY", "")
	t.Setenv("https_proxy", "")
	t.Setenv("NO_PROXY", "")
	t.Setenv("no_proxy", "")
	t.Setenv("SSL_CERT_FILE", "")
	t.Setenv("SSL_CERT_DIR", "")
	dockerDir := filepath.Join(fakeHome, ".isolated-docker")
	require.NoError(t, os.MkdirAll(dockerDir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(dockerDir, "config.json"), []byte(`{}`), 0o600))
	t.Setenv("DOCKER_CONFIG", dockerDir)
	t.Setenv("XDG_RUNTIME_DIR", filepath.Join(fakeHome, ".isolated-runtime"))
	t.Setenv("SCAFCTL_REGISTRY_USERNAME", "")
	t.Setenv("SCAFCTL_REGISTRY_PASSWORD", "")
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
	pluginFetcher := &countingPluginCatalogFetcher{}
	updateBackend := &countingUpdateBackend{}
	onlineCustomCalled := false

	pluginCacheDir := t.TempDir()
	seedCache := plugin.NewCache(pluginCacheDir)
	_, putErr := seedCache.Put("demo-prov", "1.0.0", "linux/amd64", []byte("#!/bin/sh\n"), plugin.WithRegistryHash("0123456789abcdef"))
	require.NoError(t, putErr)

	results, err := Run(ctx, Options{
		BinaryName:           "scafctl",
		WorkDir:              workDir,
		HomeDir:              homeDir,
		PluginCacheDir:       pluginCacheDir,
		GOOS:                 "linux",
		GOARCH:               "amd64",
		Offline:              true,
		HTTPClient:           httpDoer,
		PluginCatalogFetcher: pluginFetcher,
		UpdateConfig: &update.Config{
			BinaryName:     "scafctl",
			CurrentVersion: "1.0.0",
			Backend:        updateBackend,
		},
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
	assert.Equal(t, int32(0), pluginFetcher.calls.Load(), "offline mode must make zero plugin catalog requests")
	assert.Equal(t, int32(0), updateBackend.calls.Load(), "offline mode must make zero release backend requests")
	assert.False(t, onlineCustomCalled, "OnlineOnly custom check must be skipped when Offline is true")

	_, hasClockSkew := findCheck(results, CategoryAuth, "clock skew")
	assert.False(t, hasClockSkew, "clock skew check must not run in offline mode")

	_, hasCLIVersion := findCheck(results, CategoryCLI, "cli version")
	assert.False(t, hasCLIVersion, "cli version check must not run in offline mode")

	_, hasPluginUpdates := findCheck(results, CategoryPlugins, "plugin updates")
	assert.False(t, hasPluginUpdates, "plugin updates check must not run in offline mode")

	catCheck, ok := findCheck(results, CategoryCatalog, "acme-oci")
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

	entraCheck, ok := findCheck(authResults, CategoryAuth, "entra")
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

	ociCheck, ok := findCheck(catResults, CategoryCatalog, "acme-oci")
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

	// Write vendored file with tampered content so digest check fails.
	vendorDir := filepath.Join(workDir, ".scafctl", "vendor")
	require.NoError(t, os.MkdirAll(vendorDir, 0o700))
	vendoredFile := filepath.Join(vendorDir, "sub@1.0.0.yaml")
	require.NoError(t, os.WriteFile(vendoredFile, []byte("tampered"), 0o600))
	expectedSum := sha256.Sum256([]byte("original"))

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
		Dependencies: []bundler.LockDependency{
			{
				Ref:        "sub@1.0.0",
				VendoredAt: ".scafctl/vendor/sub@1.0.0.yaml",
				Digest:     fmt.Sprintf("sha256:%x", expectedSum),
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

	foreignCheck, ok := findCheck(results, CategoryPlugins, "aws-only-win")
	require.True(t, ok)
	assert.Equal(t, StatusWarn, foreignCheck.Status)
	assert.Equal(t, "mycli plugins install aws-only-win --kind provider", foreignCheck.Remediation)

	mismatchCheck, ok := findCheck(results, CategoryPlugins, "arch-mismatch@1.2.0")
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
	assert.Contains(t, lockCheck.Message, "digest mismatch")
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

	vsCheck, ok := findCheck(results, CategoryMCP, "vscode (project)")
	require.True(t, ok)
	assert.Equal(t, StatusWarn, vsCheck.Status)
	assert.Contains(t, vsCheck.Message, "missing binary")
	assert.Equal(t, "mycli mcp init --target vscode --scope project", vsCheck.Remediation)

	curCheck, ok := findCheck(results, CategoryMCP, "cursor (project)")
	require.True(t, ok)
	assert.Equal(t, StatusWarn, curCheck.Status)
	assert.Contains(t, curCheck.Message, "outdated binary")
	assert.Equal(t, "mycli mcp init --target cursor --scope project", curCheck.Remediation)

	ocCheck, ok := findCheck(results, CategoryMCP, "opencode (project)")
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

		fsRes, ok := findCheck(catRes, CategoryCatalog, "fs-cat")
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

		vsRes, ok := findCheck(res, CategoryMCP, "vscode (project)")
		require.True(t, ok)
		assert.Equal(t, StatusWarn, vsRes.Status)
		assert.Contains(t, vsRes.Message, "resolves")

		clRes, ok := findCheck(res, CategoryMCP, "claude (project)")
		require.True(t, ok)
		assert.Equal(t, StatusWarn, clRes.Status)
		assert.Contains(t, clRes.Message, "not found on PATH")

		curRes, ok := findCheck(res, CategoryMCP, "cursor (project)")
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

		ssoCheck, ok := findCheck(authRes, CategoryAuth, "corp-sso")
		require.True(t, ok)
		assert.Equal(t, StatusWarn, ssoCheck.Status)
		assert.Equal(t, "mycli auth token purge corp-sso", ssoCheck.Remediation)

		brokenCheck, ok := findCheck(authRes, CategoryAuth, "broken-sso")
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
		realTarget := filepath.Join(symBundle, "real.yaml")
		require.NoError(t, os.WriteFile(realTarget, []byte("ok"), 0o600))
		require.NoError(t, os.Symlink(realTarget, filepath.Join(symBundle, "link.yaml")))
		symRoot, rootErr := os.OpenRoot(symBundle)
		require.NoError(t, rootErr)
		assert.Error(t, verifyRegularNoSymlinksInRoot(symRoot, "link.yaml"))
		assert.NoError(t, verifyRegularNoSymlinksInRoot(symRoot, "real.yaml"))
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
		ssrfCat, ok := findCheck(ssrfRes, CategoryCatalog, "internal")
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
		chk, ok := findCheck(res, CategoryAuth, "corp-oauth")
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
		chk, ok := findCheck(res, CategoryCatalog, "notfound-reg")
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
		vsChk, ok := findCheck(mcpRes, CategoryMCP, "vscode (project)")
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
spec:
  resolvers:
    sub:
      type: any
      resolve:
        with:
          - provider: solution
            inputs:
              source: deploy-k8s@^2.0.0
`
		require.NoError(t, os.WriteFile(filepath.Join(workDir, "solution.yaml"), []byte(solYAML), 0o600))

		vendorDir := filepath.Join(workDir, ".scafctl", "vendor")
		require.NoError(t, os.MkdirAll(vendorDir, 0o700))
		vendoredContent := []byte("apiVersion: scafctl.io/v1\nkind: Solution\nmetadata:\n  name: deploy-k8s\n  version: 1.2.0\n")
		require.NoError(t, os.WriteFile(filepath.Join(vendorDir, "deploy-k8s@1.2.0.yaml"), vendoredContent, 0o600))
		sum := sha256.Sum256(vendoredContent)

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
			Dependencies: []bundler.LockDependency{
				{
					Ref:             "deploy-k8s@^1.0.0",
					ResolvedVersion: "1.2.0",
					Constraint:      "^1.0.0",
					VendoredAt:      ".scafctl/vendor/deploy-k8s@1.2.0.yaml",
					Digest:          fmt.Sprintf("sha256:%x", sum),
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

		oldPlugChk, ok := findCheck(res, CategoryPlugins, "multi-ver@1.0.0")
		require.True(t, ok, "older corrupted cached version must not be hidden by newer healthy version")
		assert.Equal(t, StatusFail, oldPlugChk.Status)

		lockChk, ok := findCheck(res, CategoryPlugins, bundler.DefaultLockFileName)
		require.True(t, ok)
		assert.Equal(t, StatusWarn, lockChk.Status)
		assert.Contains(t, lockChk.Message, "declared plugin my-prov (provider) missing from lock")
		assert.Contains(t, lockChk.Message, "stale plugin my-prov (provider) in lock")
		assert.Contains(t, lockChk.Message, "dependency deploy-k8s@^2.0.0 does not match locked entry deploy-k8s@^1.0.0")

		// Now align lock source and dependency constraint (including transitive vendored sub-solution) and verify StatusPass.
		childBytes := []byte("apiVersion: scafctl.io/v1\nkind: Solution\nmetadata:\n  name: child-sub\n  version: 1.0.0\n")
		require.NoError(t, os.WriteFile(filepath.Join(vendorDir, "child-sub@1.0.0.yaml"), childBytes, 0o600))
		childSum := sha256.Sum256(childBytes)

		parentWithChild := []byte(`apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: deploy-k8s
  version: 2.1.0
spec:
  resolvers:
    nested:
      type: any
      resolve:
        with:
          - provider: solution
            inputs:
              source: child-sub@1.0.0
`)
		require.NoError(t, os.WriteFile(filepath.Join(vendorDir, "deploy-k8s@2.1.0.yaml"), parentWithChild, 0o600))
		parentSum := sha256.Sum256(parentWithChild)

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
			Dependencies: []bundler.LockDependency{
				{
					Ref:             "deploy-k8s@^2.0.0",
					ResolvedVersion: "2.1.0",
					Constraint:      "^2.0.0",
					VendoredAt:      ".scafctl/vendor/deploy-k8s@2.1.0.yaml",
					Digest:          fmt.Sprintf("sha256:%x", parentSum),
				},
				{
					Ref:             "child-sub@1.0.0",
					ResolvedVersion: "1.0.0",
					VendoredAt:      ".scafctl/vendor/child-sub@1.0.0.yaml",
					Digest:          fmt.Sprintf("sha256:%x", childSum),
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

		// Compatible secondary dependency reference sharing a single lock entry (child@1.5.2 and child@^1.5.0)
		dedupDir := t.TempDir()
		dedupSol := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: dedup-app
  version: 1.0.0
spec:
  resolvers:
    first:
      type: any
      resolve:
        with:
          - provider: solution
            inputs:
              source: shared-sub@^1.5.0
    second:
      type: any
      resolve:
        with:
          - provider: solution
            inputs:
              source: shared-sub@1.5.2
`
		require.NoError(t, os.WriteFile(filepath.Join(dedupDir, "solution.yaml"), []byte(dedupSol), 0o600))
		dedupVendor := filepath.Join(dedupDir, ".scafctl", "vendor")
		require.NoError(t, os.MkdirAll(dedupVendor, 0o700))
		sharedBody := []byte("apiVersion: scafctl.io/v1\nkind: Solution\nmetadata:\n  name: shared-sub\n  version: 1.5.2\n")
		require.NoError(t, os.WriteFile(filepath.Join(dedupVendor, "shared-sub@1.5.2.yaml"), sharedBody, 0o600))
		sharedSum := sha256.Sum256(sharedBody)

		dedupLock := &bundler.LockFile{
			Version: bundler.LockFileVersion,
			Dependencies: []bundler.LockDependency{{
				Ref:             "shared-sub@^1.5.0",
				ResolvedVersion: "1.5.2",
				Constraint:      "^1.5.0",
				VendoredAt:      ".scafctl/vendor/shared-sub@1.5.2.yaml",
				Digest:          fmt.Sprintf("sha256:%x", sharedSum),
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
		relMcpChk, ok := findCheck(mcpRelRes, CategoryMCP, "vscode (project)")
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
		nonExecChk, ok := findCheck(nonExecRes, CategoryPlugins, "broken-exec@1.4.2")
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
			Dependencies: []bundler.LockDependency{{
				Ref:             "child@1.0.0",
				ResolvedVersion: "1.0.0",
				VendoredAt:      "copies/child@1.0.0.yaml",
				Digest:          fmt.Sprintf("sha256:%x", outsideSum),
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

		gcpChk, ok := findCheck(res, CategoryAuth, "gcp")
		require.True(t, ok)
		assert.Equal(t, StatusWarn, gcpChk.Status)
		assert.Equal(t, "mycli auth token purge gcp", gcpChk.Remediation)

		ocpChk, ok := findCheck(res, CategoryAuth, "openshift")
		require.True(t, ok)
		assert.Equal(t, StatusWarn, ocpChk.Status)
		assert.Equal(t, "mycli auth login openshift", ocpChk.Remediation)

		expSessChk, ok := findCheck(res, CategoryAuth, "oauth-expired")
		require.True(t, ok)
		assert.Equal(t, StatusWarn, expSessChk.Status)
		assert.Contains(t, expSessChk.Message, "session expired")
		assert.Equal(t, "mycli auth login oauth-expired", expSessChk.Remediation)

		corruptChk, ok := findCheck(res, CategoryAuth, "oauth-corrupt")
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

		vsChk, ok := findCheck(res, CategoryMCP, "vscode (project)")
		require.True(t, ok)
		assert.Equal(t, StatusPass, vsChk.Status, "message: %s", vsChk.Message)

		curChk, ok := findCheck(res, CategoryMCP, "cursor (project)")
		require.True(t, ok)
		assert.Equal(t, StatusInfo, curChk.Status, "message: %s", curChk.Message)
		assert.Contains(t, curChk.Message, "custom shell wrapper")
		assert.NotContains(t, curChk.Message, "topsecret-value", "inline shell env values must never leak in messages")

		clChk, ok := findCheck(res, CategoryMCP, "claude (project)")
		require.True(t, ok)
		assert.Equal(t, StatusWarn, clChk.Status)
		assert.Contains(t, clChk.Message, "outdated binary")

		ocChk, ok := findCheck(res, CategoryMCP, "opencode (user)")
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
		winVS, ok := findCheck(winRes, CategoryMCP, "vscode (project)")
		require.True(t, ok)
		assert.Equal(t, StatusPass, winVS.Status, "message: %s", winVS.Message)

		winCur, ok := findCheck(winRes, CategoryMCP, "cursor (project)")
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
		vsLit, found := findCheck(litRes, CategoryMCP, "vscode (project)")
		require.True(t, found)
		assert.Equal(t, StatusWarn, vsLit.Status)
		assert.Contains(t, vsLit.Message, "missing binary")
		for _, badChkName := range []string{"cursor (project)", "claude (project)"} {
			chk, ok := findCheck(litRes, CategoryMCP, badChkName)
			require.True(t, ok)
			assert.Equal(t, StatusWarn, chk.Status)
			assert.Contains(t, chk.Message, "does not invoke")
		}
	})
}

func TestRun_RelocatedXDGConfigHomeUserMCP(t *testing.T) {
	zkeyring.MockInit()
	t.Cleanup(zkeyring.MockRestore)
	relocCfg := t.TempDir()
	fakeHome := t.TempDir()
	kcDir := filepath.Join(fakeHome, "Library", "Keychains")
	require.NoError(t, os.MkdirAll(kcDir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(kcDir, "login.keychain-db"), []byte{}, 0o600))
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
	ocUserChk, ok := findCheck(res, CategoryMCP, "opencode (user)")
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

func TestRun_CLIPathShadowing(t *testing.T) {
	t.Parallel()

	t.Run("0 binaries on PATH emits StatusInfo", func(t *testing.T) {
		t.Parallel()
		emptyDir := t.TempDir()
		results, err := Run(context.Background(), Options{
			BinaryName: "mycli",
			Category:   CategoryCLI,
			HomeDir:    t.TempDir(),
			GOOS:       "linux",
			LookupEnv: func(k string) (string, bool) {
				if k == "PATH" {
					return emptyDir, true
				}
				return "", false
			},
			InspectExecutable: func(_ string) (update.ExecutableInfo, error) {
				return update.ExecutableInfo{ExecPath: "/opt/mycli", ResolvedPath: "/opt/mycli"}, nil
			},
		})
		require.NoError(t, err)
		chk, ok := findCheck(results, CategoryCLI, "PATH")
		require.True(t, ok)
		assert.Equal(t, StatusInfo, chk.Status)
		assert.Contains(t, chk.Message, "not found on PATH")
	})

	t.Run("1 binary matching current or symlinked across two PATH dirs deduplicates to StatusPass", func(t *testing.T) {
		t.Parallel()
		dir1 := t.TempDir()
		dir2 := t.TempDir()
		binPath := filepath.Join(dir1, "mycli")
		writeExecutableFixture(t, binPath, []byte("#!/bin/sh\n"))
		require.NoError(t, os.Symlink(binPath, filepath.Join(dir2, "mycli")))

		results, err := Run(context.Background(), Options{
			BinaryName: "mycli",
			Category:   CategoryCLI,
			HomeDir:    t.TempDir(),
			GOOS:       "linux",
			LookupEnv: func(k string) (string, bool) {
				if k == "PATH" {
					return dir1 + ":" + dir2, true
				}
				return "", false
			},
			InspectExecutable: func(_ string) (update.ExecutableInfo, error) {
				return update.ExecutableInfo{ExecPath: binPath, ResolvedPath: binPath}, nil
			},
		})
		require.NoError(t, err)
		chk, ok := findCheck(results, CategoryCLI, "PATH")
		require.True(t, ok)
		assert.Equal(t, StatusPass, chk.Status)
		assert.Contains(t, chk.Message, binPath)
	})

	t.Run("1 binary on PATH differing from explicit running binary emits StatusInfo not StatusWarn", func(t *testing.T) {
		t.Parallel()
		pathDir := t.TempDir()
		otherDir := t.TempDir()
		pathBin := filepath.Join(pathDir, "mycli")
		runningBin := filepath.Join(otherDir, "mycli")
		writeExecutableFixture(t, pathBin, []byte("#!/bin/sh\n# path"))
		writeExecutableFixture(t, runningBin, []byte("#!/bin/sh\n# running"))

		results, err := Run(context.Background(), Options{
			BinaryName: "mycli",
			Category:   CategoryCLI,
			HomeDir:    t.TempDir(),
			GOOS:       "linux",
			LookupEnv: func(k string) (string, bool) {
				if k == "PATH" {
					return pathDir, true
				}
				return "", false
			},
			InspectExecutable: func(_ string) (update.ExecutableInfo, error) {
				return update.ExecutableInfo{ExecPath: runningBin, ResolvedPath: runningBin}, nil
			},
		})
		require.NoError(t, err)
		chk, ok := findCheck(results, CategoryCLI, "PATH")
		require.True(t, ok)
		assert.Equal(t, StatusInfo, chk.Status)
		assert.Contains(t, chk.Message, pathBin)
		assert.Contains(t, chk.Message, runningBin)
	})

	t.Run("2 distinct binaries on PATH emits StatusWarn with remediation", func(t *testing.T) {
		t.Parallel()
		dir1 := t.TempDir()
		dir2 := t.TempDir()
		bin1 := filepath.Join(dir1, "mycli")
		bin2 := filepath.Join(dir2, "mycli")
		writeExecutableFixture(t, bin1, []byte("#!/bin/sh\n# v1"))
		writeExecutableFixture(t, bin2, []byte("#!/bin/sh\n# v2"))

		results, err := Run(context.Background(), Options{
			BinaryName: "mycli",
			Category:   CategoryCLI,
			HomeDir:    t.TempDir(),
			GOOS:       "linux",
			LookupEnv: func(k string) (string, bool) {
				if k == "PATH" {
					return dir1 + ":" + dir2, true
				}
				return "", false
			},
			InspectExecutable: func(_ string) (update.ExecutableInfo, error) {
				return update.ExecutableInfo{ExecPath: bin1, ResolvedPath: bin1}, nil
			},
		})
		require.NoError(t, err)
		chk, ok := findCheck(results, CategoryCLI, "PATH")
		require.True(t, ok)
		assert.Equal(t, StatusWarn, chk.Status)
		assert.Contains(t, chk.Message, bin1)
		assert.Contains(t, chk.Message, bin2)
		assert.NotEmpty(t, chk.Remediation)
	})

	t.Run("unix empty PATH entry denotes current working directory and detects shadowing", func(t *testing.T) {
		t.Parallel()
		workDir := t.TempDir()
		optDir := t.TempDir()
		cwdBin := filepath.Join(workDir, "mycli")
		optBin := filepath.Join(optDir, "mycli")
		writeExecutableFixture(t, cwdBin, []byte("#!/bin/sh\n# cwd"))
		writeExecutableFixture(t, optBin, []byte("#!/bin/sh\n# opt"))

		results, err := Run(context.Background(), Options{
			BinaryName: "mycli",
			Category:   CategoryCLI,
			WorkDir:    workDir,
			HomeDir:    t.TempDir(),
			GOOS:       "linux",
			LookupEnv: func(k string) (string, bool) {
				if k == "PATH" {
					return ":" + optDir, true
				}
				return "", false
			},
			InspectExecutable: func(_ string) (update.ExecutableInfo, error) {
				return update.ExecutableInfo{ExecPath: optBin, ResolvedPath: optBin}, nil
			},
		})
		require.NoError(t, err)
		chk, ok := findCheck(results, CategoryCLI, "PATH")
		require.True(t, ok)
		assert.Equal(t, StatusWarn, chk.Status)
		assert.Contains(t, chk.Message, cwdBin)
		assert.Contains(t, chk.Message, optBin)
	})

	t.Run("non-empty relative PATH entry resolves against configured WorkDir", func(t *testing.T) {
		t.Parallel()
		workDir := t.TempDir()
		relBinDir := filepath.Join(workDir, "bin")
		require.NoError(t, os.MkdirAll(relBinDir, 0o700))
		optDir := t.TempDir()
		relBin := filepath.Join(relBinDir, "mycli")
		optBin := filepath.Join(optDir, "mycli")
		writeExecutableFixture(t, relBin, []byte("#!/bin/sh\n# rel"))
		writeExecutableFixture(t, optBin, []byte("#!/bin/sh\n# opt"))

		results, err := Run(context.Background(), Options{
			BinaryName: "mycli",
			Category:   CategoryCLI,
			WorkDir:    workDir,
			HomeDir:    t.TempDir(),
			GOOS:       "linux",
			LookupEnv: func(k string) (string, bool) {
				if k == "PATH" {
					return "bin:" + optDir, true
				}
				return "", false
			},
			InspectExecutable: func(_ string) (update.ExecutableInfo, error) {
				return update.ExecutableInfo{ExecPath: optBin, ResolvedPath: optBin}, nil
			},
		})
		require.NoError(t, err)
		chk, ok := findCheck(results, CategoryCLI, "PATH")
		require.True(t, ok)
		assert.Equal(t, StatusWarn, chk.Status)
		assert.Contains(t, chk.Message, relBin)
		assert.Contains(t, chk.Message, optBin)
	})

	t.Run("windows PATH uses semicolon separator and PATHEXT extensions", func(t *testing.T) {
		t.Parallel()
		dir1 := t.TempDir()
		dir2 := t.TempDir()
		bin1 := filepath.Join(dir1, "mycli.exe")
		bin2 := filepath.Join(dir2, "mycli.cmd")
		require.NoError(t, os.WriteFile(bin1, []byte("MZ"), 0o600))
		require.NoError(t, os.WriteFile(bin2, []byte("@echo off\r\n"), 0o600))

		results, err := Run(context.Background(), Options{
			BinaryName: "mycli",
			Category:   CategoryCLI,
			HomeDir:    t.TempDir(),
			GOOS:       "windows",
			LookupEnv: func(k string) (string, bool) {
				switch k {
				case "PATH":
					return dir1 + ";" + dir2, true
				case "PATHEXT":
					return ".EXE;.CMD", true
				default:
					return "", false
				}
			},
			InspectExecutable: func(_ string) (update.ExecutableInfo, error) {
				return update.ExecutableInfo{ExecPath: bin1, ResolvedPath: bin1}, nil
			},
		})
		require.NoError(t, err)
		chk, ok := findCheck(results, CategoryCLI, "PATH")
		require.True(t, ok)
		assert.Equal(t, StatusWarn, chk.Status)
		assert.Contains(t, chk.Message, "mycli.exe")
		assert.Contains(t, chk.Message, "mycli.cmd")
	})
}

func TestRun_CLIVersionFreshnessAndEmptyBuildVersion(t *testing.T) {
	origBuildVer := settings.VersionInformation.BuildVersion
	t.Cleanup(func() {
		settings.VersionInformation.BuildVersion = origBuildVer
	})

	t.Run("empty BuildVersion avoids double space in cli binary message", func(t *testing.T) {
		settings.VersionInformation.BuildVersion = ""
		results, err := Run(context.Background(), Options{
			BinaryName: "scafctl",
			Category:   CategoryCLI,
			HomeDir:    t.TempDir(),
			Offline:    true,
			LookupEnv:  func(string) (string, bool) { return "", false },
			InspectExecutable: func(_ string) (update.ExecutableInfo, error) {
				return update.ExecutableInfo{ExecPath: "/usr/local/bin/scafctl", ResolvedPath: "/usr/local/bin/scafctl"}, nil
			},
		})
		require.NoError(t, err)
		chk, ok := findCheck(results, CategoryCLI, "cli binary")
		require.True(t, ok)
		assert.NotContains(t, chk.Message, "scafctl  at")
	})

	t.Run("outdated standalone binary warns with binary update remediation", func(t *testing.T) {
		backend := &countingUpdateBackend{
			latestFn: func(_ context.Context, _ update.ResolveOptions) (*update.Release, error) {
				return &update.Release{Version: "v1.5.0"}, nil
			},
		}
		results, err := Run(context.Background(), Options{
			BinaryName: "mycli",
			Category:   CategoryCLI,
			HomeDir:    t.TempDir(),
			LookupEnv:  func(string) (string, bool) { return "", false },
			UpdateConfig: &update.Config{
				BinaryName:     "mycli",
				CurrentVersion: "v1.2.0",
				Backend:        backend,
			},
			InspectExecutable: func(_ string) (update.ExecutableInfo, error) {
				return update.ExecutableInfo{
					ExecPath:       "/usr/local/bin/mycli",
					ResolvedPath:   "/usr/local/bin/mycli",
					PackageManager: update.PackageManagerNone,
				}, nil
			},
		})
		require.NoError(t, err)
		assert.Equal(t, int32(1), backend.calls.Load())
		chk, ok := findCheck(results, CategoryCLI, "cli version")
		require.True(t, ok)
		assert.Equal(t, StatusWarn, chk.Status)
		assert.Contains(t, chk.Message, "1.2.0")
		assert.Contains(t, chk.Message, "1.5.0")
		assert.Equal(t, "mycli update", chk.Remediation)
	})

	t.Run("same-major discovery stays within current major when newer major exists", func(t *testing.T) {
		releases := []update.Release{
			{Tag: "v2.0.0", Version: "2.0.0"},
			{Tag: "v1.4.0", Version: "1.4.0"},
			{Tag: "v1.2.0", Version: "1.2.0"},
		}
		backend := &countingUpdateBackend{
			latestFn: func(_ context.Context, opts update.ResolveOptions) (*update.Release, error) {
				filtered, err := update.FilterAndSortReleases(releases, opts.VersionConstraint, opts.IncludePreReleases)
				if err != nil {
					return nil, err
				}
				if len(filtered) == 0 {
					return nil, update.ErrNoMatchingRelease
				}
				return &filtered[0], nil
			},
		}

		// On v1.2.0: reports v1.4.0 (same major), not v2.0.0.
		results, err := Run(context.Background(), Options{
			BinaryName: "mycli",
			Category:   CategoryCLI,
			HomeDir:    t.TempDir(),
			LookupEnv:  func(string) (string, bool) { return "", false },
			UpdateConfig: &update.Config{
				BinaryName:     "mycli",
				CurrentVersion: "v1.2.0",
				Backend:        backend,
			},
			InspectExecutable: func(_ string) (update.ExecutableInfo, error) {
				return update.ExecutableInfo{ExecPath: "/usr/local/bin/mycli", ResolvedPath: "/usr/local/bin/mycli"}, nil
			},
		})
		require.NoError(t, err)
		chk, ok := findCheck(results, CategoryCLI, "cli version")
		require.True(t, ok)
		assert.Equal(t, StatusWarn, chk.Status)
		assert.Contains(t, chk.Message, "1.4.0")
		assert.NotContains(t, chk.Message, "2.0.0")

		// On v1.4.0: passes as up to date within major 1 even though v2.0.0 exists.
		resultsUpToDate, err := Run(context.Background(), Options{
			BinaryName: "mycli",
			Category:   CategoryCLI,
			HomeDir:    t.TempDir(),
			LookupEnv:  func(string) (string, bool) { return "", false },
			UpdateConfig: &update.Config{
				BinaryName:     "mycli",
				CurrentVersion: "v1.4.0",
				Backend:        backend,
			},
			InspectExecutable: func(_ string) (update.ExecutableInfo, error) {
				return update.ExecutableInfo{ExecPath: "/usr/local/bin/mycli", ResolvedPath: "/usr/local/bin/mycli"}, nil
			},
		})
		require.NoError(t, err)
		chkUp, ok := findCheck(resultsUpToDate, CategoryCLI, "cli version")
		require.True(t, ok)
		assert.Equal(t, StatusPass, chkUp.Status)
		assert.Contains(t, chkUp.Message, "up to date")
	})

	t.Run("outdated homebrew binary uses clean package manager upgrade command", func(t *testing.T) {
		backend := &countingUpdateBackend{
			latestFn: func(_ context.Context, _ update.ResolveOptions) (*update.Release, error) {
				return &update.Release{Version: "2.1.0"}, nil
			},
		}
		results, err := Run(context.Background(), Options{
			BinaryName: "mycli",
			Category:   CategoryCLI,
			HomeDir:    t.TempDir(),
			LookupEnv:  func(string) (string, bool) { return "", false },
			UpdateConfig: &update.Config{
				BinaryName:     "mycli",
				CurrentVersion: "2.0.0",
				Backend:        backend,
			},
			InspectExecutable: func(bin string) (update.ExecutableInfo, error) {
				return update.InspectExecutablePath("/opt/homebrew/bin/mycli", "/opt/homebrew/Cellar/mycli/2.0.0/bin/mycli", bin), nil
			},
		})
		require.NoError(t, err)
		chk, ok := findCheck(results, CategoryCLI, "cli version")
		require.True(t, ok)
		assert.Equal(t, StatusWarn, chk.Status)
		assert.Equal(t, "brew upgrade mycli", chk.Remediation)
	})

	t.Run("fallback EmbedderVersion preserves prerelease detection and non-semver latest emits StatusInfo", func(t *testing.T) {
		var sawPreRelease bool
		backend := &countingUpdateBackend{
			latestFn: func(_ context.Context, opts update.ResolveOptions) (*update.Release, error) {
				sawPreRelease = opts.IncludePreReleases
				return &update.Release{Version: "not-a-semver"}, nil
			},
		}
		results, err := Run(context.Background(), Options{
			BinaryName:      "mycli",
			EmbedderVersion: "1.0.0-alpha.2",
			Category:        CategoryCLI,
			HomeDir:         t.TempDir(),
			LookupEnv:       func(string) (string, bool) { return "", false },
			UpdateConfig: &update.Config{
				BinaryName: "mycli",
				Backend:    backend,
			},
			InspectExecutable: func(_ string) (update.ExecutableInfo, error) {
				return update.ExecutableInfo{ExecPath: "/usr/local/bin/mycli", ResolvedPath: "/usr/local/bin/mycli"}, nil
			},
		})
		require.NoError(t, err)
		assert.True(t, sawPreRelease, "prerelease EmbedderVersion must propagate CurrentVersion to LatestVersionNonInteractive")
		chk, ok := findCheck(results, CategoryCLI, "cli version")
		require.True(t, ok)
		assert.Equal(t, StatusInfo, chk.Status)
		assert.Contains(t, chk.Message, "could not parse latest release version")
	})

	t.Run("up to date version passes and backend error emits StatusInfo", func(t *testing.T) {
		upToDateBackend := &countingUpdateBackend{
			latestFn: func(_ context.Context, _ update.ResolveOptions) (*update.Release, error) {
				return &update.Release{Version: "v1.5.0"}, nil
			},
		}
		results, err := Run(context.Background(), Options{
			BinaryName: "mycli",
			Category:   CategoryCLI,
			HomeDir:    t.TempDir(),
			LookupEnv:  func(string) (string, bool) { return "", false },
			UpdateConfig: &update.Config{
				BinaryName:     "mycli",
				CurrentVersion: "1.5.0",
				Backend:        upToDateBackend,
			},
			InspectExecutable: func(_ string) (update.ExecutableInfo, error) {
				return update.ExecutableInfo{ExecPath: "/usr/local/bin/mycli", ResolvedPath: "/usr/local/bin/mycli"}, nil
			},
		})
		require.NoError(t, err)
		chk, ok := findCheck(results, CategoryCLI, "cli version")
		require.True(t, ok)
		assert.Equal(t, StatusPass, chk.Status)

		errBackend := &countingUpdateBackend{
			latestFn: func(_ context.Context, _ update.ResolveOptions) (*update.Release, error) {
				return nil, errors.New("network timeout")
			},
		}
		errResults, err := Run(context.Background(), Options{
			BinaryName: "mycli",
			Category:   CategoryCLI,
			HomeDir:    t.TempDir(),
			LookupEnv:  func(string) (string, bool) { return "", false },
			UpdateConfig: &update.Config{
				BinaryName:     "mycli",
				CurrentVersion: "1.5.0",
				Backend:        errBackend,
			},
			InspectExecutable: func(_ string) (update.ExecutableInfo, error) {
				return update.ExecutableInfo{ExecPath: "/usr/local/bin/mycli", ResolvedPath: "/usr/local/bin/mycli"}, nil
			},
		})
		require.NoError(t, err)
		errChk, ok := findCheck(errResults, CategoryCLI, "cli version")
		require.True(t, ok)
		assert.Equal(t, StatusInfo, errChk.Status)
		assert.Contains(t, errChk.Message, "network timeout")
	})

	t.Run("skipped for dev, unknown, nightly, non-semver, or disabled update config", func(t *testing.T) {
		for _, tc := range []struct {
			name     string
			ver      string
			disabled bool
		}{
			{name: "dev", ver: "dev"},
			{name: "unknown", ver: "unknown"},
			{name: "nightly", ver: "v0.0.0-nightly"},
			{name: "non-semver", ver: "snapshot-abc"},
			{name: "disabled", ver: "1.0.0", disabled: true},
		} {
			backend := &countingUpdateBackend{}
			results, err := Run(context.Background(), Options{
				BinaryName: "mycli",
				Category:   CategoryCLI,
				HomeDir:    t.TempDir(),
				LookupEnv:  func(string) (string, bool) { return "", false },
				UpdateConfig: &update.Config{
					BinaryName:     "mycli",
					CurrentVersion: tc.ver,
					Disabled:       tc.disabled,
					Backend:        backend,
				},
				InspectExecutable: func(_ string) (update.ExecutableInfo, error) {
					return update.ExecutableInfo{ExecPath: "/usr/local/bin/mycli", ResolvedPath: "/usr/local/bin/mycli"}, nil
				},
			})
			require.NoError(t, err, tc.name)
			assert.Equal(t, int32(0), backend.calls.Load(), tc.name)
			_, found := findCheck(results, CategoryCLI, "cli version")
			assert.False(t, found, tc.name)
		}
	})
}

func TestRun_ProxyAndCAEnv(t *testing.T) {
	isolatedXDG(t)

	t.Run("emits zero proxy or CA rows when unset", func(t *testing.T) {
		results, err := Run(config.WithConfig(context.Background(), &config.Config{Version: 1}), Options{
			BinaryName: "scafctl",
			Category:   CategoryConfig,
			LookupEnv:  func(string) (string, bool) { return "", false },
		})
		require.NoError(t, err)
		for _, name := range []string{"proxy environment", "SSL_CERT_FILE", "SSL_CERT_DIR", "telemetry.caFile"} {
			_, found := findCheck(results, CategoryConfig, name)
			assert.False(t, found, "unexpected %q check when unset", name)
		}
	})

	t.Run("valid proxy redacts credentials and reports trustedProxy=false as Info and true as Pass", func(t *testing.T) {
		testUser := "testuser"
		testCred := "redacted-placeholder-val"
		proxyWithAuth := (&url.URL{
			Scheme:   "http",
			User:     url.UserPassword(testUser, testCred),
			Host:     "proxy.example.com:8080",
			RawQuery: "q=redacted-query",
			Fragment: "frag",
		}).String()

		envLookup := func(k string) (string, bool) {
			switch k {
			case "HTTPS_PROXY":
				return proxyWithAuth, true
			case "HTTP_PROXY":
				return "proxy.internal.local:3128", true
			case "NO_PROXY":
				return "localhost,127.0.0.1", true
			default:
				return "", false
			}
		}

		untrustedRes, err := Run(config.WithConfig(context.Background(), &config.Config{Version: 1}), Options{
			BinaryName: "mycli",
			Category:   CategoryConfig,
			LookupEnv:  envLookup,
		})
		require.NoError(t, err)
		chk, ok := findCheck(untrustedRes, CategoryConfig, "proxy environment")
		require.True(t, ok)
		assert.Equal(t, StatusInfo, chk.Status)
		assert.Contains(t, chk.Message, "http://proxy.example.com:8080")
		assert.Contains(t, chk.Message, "http://proxy.internal.local:3128")
		assert.NotContains(t, chk.Message, testCred)
		assert.NotContains(t, chk.Message, testUser)
		assert.NotContains(t, chk.Message, "redacted-query")
		assert.Equal(t, "mycli config set httpClient.trustedProxy true; mycli config set httpClient.trustProxyResolution true", chk.Remediation)

		trustedVal := true
		trustedOnlyCfg := &config.Config{
			Version:    1,
			HTTPClient: config.HTTPClientConfig{TrustedProxy: &trustedVal},
		}
		trustedOnlyRes, err := Run(config.WithConfig(context.Background(), trustedOnlyCfg), Options{
			BinaryName: "mycli",
			Category:   CategoryConfig,
			LookupEnv:  envLookup,
		})
		require.NoError(t, err)
		tOnlyChk, ok := findCheck(trustedOnlyRes, CategoryConfig, "proxy environment")
		require.True(t, ok)
		assert.Equal(t, StatusInfo, tOnlyChk.Status)
		assert.Contains(t, tOnlyChk.Message, "httpClient.trustedProxy=true (explicit)")
		assert.Contains(t, tOnlyChk.Message, "httpClient.trustProxyResolution=false (default)")
		assert.NotContains(t, tOnlyChk.Message, testCred)
		assert.Equal(t, "mycli config set httpClient.trustedProxy true; mycli config set httpClient.trustProxyResolution true", tOnlyChk.Remediation)

		trustedCfg := &config.Config{
			Version: 1,
			HTTPClient: config.HTTPClientConfig{
				TrustedProxy:         &trustedVal,
				TrustProxyResolution: &trustedVal,
			},
		}
		trustedRes, err := Run(config.WithConfig(context.Background(), trustedCfg), Options{
			BinaryName: "mycli",
			Category:   CategoryConfig,
			LookupEnv:  envLookup,
		})
		require.NoError(t, err)
		tChk, ok := findCheck(trustedRes, CategoryConfig, "proxy environment")
		require.True(t, ok)
		assert.Equal(t, StatusPass, tChk.Status)
		assert.Contains(t, tChk.Message, "httpClient.trustedProxy=true (explicit)")
		assert.Contains(t, tChk.Message, "httpClient.trustProxyResolution=true (explicit)")
		assert.NotContains(t, tChk.Message, testCred)
		assert.Empty(t, tChk.Remediation)
	})

	t.Run("CLI defaults vs explicit true vs explicit false for both proxy settings", func(t *testing.T) {
		proxyEnv := func(k string) (string, bool) {
			if k == "HTTPS_PROXY" {
				return "http://proxy.example.com:8080", true
			}
			return "", false
		}
		trueVal := true
		falseVal := false

		t.Run("CLI mode with both unset passes and reports CLI defaults", func(t *testing.T) {
			ctx := httpc.WithCLIProxyDefaults(config.WithConfig(context.Background(), &config.Config{Version: 1}))
			res, err := Run(ctx, Options{BinaryName: "mycli", Category: CategoryConfig, LookupEnv: proxyEnv})
			require.NoError(t, err)
			chk, ok := findCheck(res, CategoryConfig, "proxy environment")
			require.True(t, ok)
			assert.Equal(t, StatusPass, chk.Status)
			assert.Contains(t, chk.Message, "httpClient.trustedProxy=true (CLI default)")
			assert.Contains(t, chk.Message, "httpClient.trustProxyResolution=true (CLI default)")
			assert.Empty(t, chk.Remediation)
		})

		t.Run("CLI mode with explicit trustedProxy=false reports Info and hints both keys", func(t *testing.T) {
			cfg := &config.Config{
				Version:    1,
				HTTPClient: config.HTTPClientConfig{TrustedProxy: &falseVal},
			}
			ctx := httpc.WithCLIProxyDefaults(config.WithConfig(context.Background(), cfg))
			res, err := Run(ctx, Options{BinaryName: "mycli", Category: CategoryConfig, LookupEnv: proxyEnv})
			require.NoError(t, err)
			chk, ok := findCheck(res, CategoryConfig, "proxy environment")
			require.True(t, ok)
			assert.Equal(t, StatusInfo, chk.Status)
			assert.Contains(t, chk.Message, "httpClient.trustedProxy=false (explicit)")
			assert.Contains(t, chk.Message, "httpClient.trustProxyResolution=true (CLI default)")
			assert.Contains(t, chk.Remediation, "httpClient.trustedProxy")
			assert.Contains(t, chk.Remediation, "httpClient.trustProxyResolution")
		})

		t.Run("CLI mode with explicit trustProxyResolution=false reports Info and hints both keys", func(t *testing.T) {
			cfg := &config.Config{
				Version:    1,
				HTTPClient: config.HTTPClientConfig{TrustProxyResolution: &falseVal},
			}
			ctx := httpc.WithCLIProxyDefaults(config.WithConfig(context.Background(), cfg))
			res, err := Run(ctx, Options{BinaryName: "mycli", Category: CategoryConfig, LookupEnv: proxyEnv})
			require.NoError(t, err)
			chk, ok := findCheck(res, CategoryConfig, "proxy environment")
			require.True(t, ok)
			assert.Equal(t, StatusInfo, chk.Status)
			assert.Contains(t, chk.Message, "httpClient.trustedProxy=true (CLI default)")
			assert.Contains(t, chk.Message, "httpClient.trustProxyResolution=false (explicit)")
			assert.Contains(t, chk.Remediation, "httpClient.trustedProxy")
			assert.Contains(t, chk.Remediation, "httpClient.trustProxyResolution")
		})

		t.Run("CLI mode with both explicit true passes and reports explicit", func(t *testing.T) {
			cfg := &config.Config{
				Version: 1,
				HTTPClient: config.HTTPClientConfig{
					TrustedProxy:         &trueVal,
					TrustProxyResolution: &trueVal,
				},
			}
			ctx := httpc.WithCLIProxyDefaults(config.WithConfig(context.Background(), cfg))
			res, err := Run(ctx, Options{BinaryName: "mycli", Category: CategoryConfig, LookupEnv: proxyEnv})
			require.NoError(t, err)
			chk, ok := findCheck(res, CategoryConfig, "proxy environment")
			require.True(t, ok)
			assert.Equal(t, StatusPass, chk.Status)
			assert.Contains(t, chk.Message, "httpClient.trustedProxy=true (explicit)")
			assert.Contains(t, chk.Message, "httpClient.trustProxyResolution=true (explicit)")
			assert.Empty(t, chk.Remediation)
		})

		t.Run("non-CLI mode with explicit trustedProxy=true and explicit trustProxyResolution=false hints both keys", func(t *testing.T) {
			cfg := &config.Config{
				Version: 1,
				HTTPClient: config.HTTPClientConfig{
					TrustedProxy:         &trueVal,
					TrustProxyResolution: &falseVal,
				},
			}
			ctx := config.WithConfig(context.Background(), cfg)
			res, err := Run(ctx, Options{BinaryName: "mycli", Category: CategoryConfig, LookupEnv: proxyEnv})
			require.NoError(t, err)
			chk, ok := findCheck(res, CategoryConfig, "proxy environment")
			require.True(t, ok)
			assert.Equal(t, StatusInfo, chk.Status)
			assert.Contains(t, chk.Message, "httpClient.trustedProxy=true (explicit)")
			assert.Contains(t, chk.Message, "httpClient.trustProxyResolution=false (explicit)")
			assert.Contains(t, chk.Remediation, "httpClient.trustedProxy")
			assert.Contains(t, chk.Remediation, "httpClient.trustProxyResolution")
		})
	})

	t.Run("malformed proxy URL warns without echoing credentials", func(t *testing.T) {
		testUser := "testuser"
		testCred := "redacted-placeholder-val"
		for _, tc := range []struct {
			name     string
			rawURL   string
			redacted string
		}{
			{
				name:     "invalid port",
				rawURL:   fmt.Sprintf("http://%s:%s@proxy.local:notaport", testUser, testCred),
				redacted: testCred,
			},
			{
				name:     "unescaped slash in userinfo",
				rawURL:   fmt.Sprintf("http://%s:1234/%s@proxy.example.com:8080", testUser, testCred),
				redacted: testCred,
			},
			{
				name:     "unescaped query delimiter in userinfo",
				rawURL:   fmt.Sprintf("http://%s:1234?%s@proxy.example.com:8080", testUser, testCred),
				redacted: testCred,
			},
			{
				name:     "unescaped fragment delimiter in userinfo",
				rawURL:   fmt.Sprintf("http://%s:1234#%s@proxy.example.com:8080", testUser, testCred),
				redacted: testCred,
			},
			{
				name:     "unexpected path segment",
				rawURL:   "http://proxy.example.com:8080/internal-path",
				redacted: "internal-path",
			},
		} {
			results, err := Run(config.WithConfig(context.Background(), &config.Config{Version: 1}), Options{
				BinaryName: "scafctl",
				Category:   CategoryConfig,
				LookupEnv: func(k string) (string, bool) {
					if k == "HTTPS_PROXY" {
						return tc.rawURL, true
					}
					return "", false
				},
			})
			require.NoError(t, err, tc.name)
			chk, ok := findCheck(results, CategoryConfig, "proxy environment")
			require.True(t, ok, tc.name)
			assert.Equal(t, StatusWarn, chk.Status, tc.name)
			assert.Contains(t, chk.Message, "HTTPS_PROXY", tc.name)
			assert.NotContains(t, chk.Message, tc.redacted, tc.name)
			assert.NotContains(t, chk.Message, testUser, tc.name)
			assert.NotContains(t, chk.Message, "1234", tc.name)
		}

		// Catalog display URL sanitization must also reject unescaped /, ?, and # in userinfo.
		for _, delim := range []string{"/", "?", "#"} {
			malformedCatalogURL := fmt.Sprintf("oci://%s:1234%s%s@registry.example.com/org", testUser, delim, testCred)
			assert.Equal(t, "<malformed-catalog-url>", sanitizeCatalogURLForDisplay(malformedCatalogURL), "delimiter %q", delim)
		}
	})

	t.Run("windows case-insensitive LookupEnv deduplicates proxy and NO_PROXY entries", func(t *testing.T) {
		trustedVal := true
		trustedCfg := &config.Config{
			Version: 1,
			HTTPClient: config.HTTPClientConfig{
				TrustedProxy:         &trustedVal,
				TrustProxyResolution: &trustedVal,
			},
		}
		results, err := Run(config.WithConfig(context.Background(), trustedCfg), Options{
			BinaryName: "scafctl",
			Category:   CategoryConfig,
			GOOS:       "windows",
			LookupEnv: func(k string) (string, bool) {
				switch strings.ToUpper(k) {
				case "HTTPS_PROXY":
					return "http://proxy.example.com:8080", true
				case "NO_PROXY":
					return "localhost", true
				default:
					return "", false
				}
			},
		})
		require.NoError(t, err)
		chk, ok := findCheck(results, CategoryConfig, "proxy environment")
		require.True(t, ok)
		assert.Equal(t, StatusPass, chk.Status)
		assert.Equal(t, 1, strings.Count(chk.Message, "proxy.example.com:8080"))
		assert.Equal(t, 1, strings.Count(chk.Message, "NO_PROXY"))
		assert.NotContains(t, chk.Message, "localhost", "NO_PROXY value must not be printed verbatim")
	})

	t.Run("NO_PROXY alone never echoes verbatim values containing credentials", func(t *testing.T) {
		misconfiguredNoProxy := fmt.Sprintf("http://%s:%s@proxy.example.com", "testuser", "redacted-noproxy-val")
		results, err := Run(config.WithConfig(context.Background(), &config.Config{Version: 1}), Options{
			BinaryName: "scafctl",
			Category:   CategoryConfig,
			LookupEnv: func(k string) (string, bool) {
				if k == "NO_PROXY" {
					return misconfiguredNoProxy, true
				}
				return "", false
			},
		})
		require.NoError(t, err)
		chk, ok := findCheck(results, CategoryConfig, "proxy environment")
		require.True(t, ok)
		assert.Equal(t, StatusPass, chk.Status)
		assert.Contains(t, chk.Message, "NO_PROXY")
		assert.NotContains(t, chk.Message, "redacted-noproxy-val")
		assert.NotContains(t, chk.Message, "testuser")
	})

	t.Run("tilde expansion applies to telemetry.caFile but not SSL_CERT_FILE", func(t *testing.T) {
		fakeHome := t.TempDir()
		homeCert := filepath.Join(fakeHome, "ca.pem")
		writeTestSelfSignedCertPEM(t, homeCert)

		cfg := &config.Config{
			Version:   1,
			Telemetry: config.TelemetryConfig{CAFile: "~/ca.pem"},
		}
		results, err := Run(config.WithConfig(context.Background(), cfg), Options{
			BinaryName: "scafctl",
			Category:   CategoryConfig,
			HomeDir:    fakeHome,
			LookupEnv: func(k string) (string, bool) {
				if k == "SSL_CERT_FILE" {
					return "~/ca.pem", true
				}
				return "", false
			},
		})
		require.NoError(t, err)

		telChk, ok := findCheck(results, CategoryConfig, "telemetry.caFile")
		require.True(t, ok)
		assert.Equal(t, StatusPass, telChk.Status)

		sslChk, ok := findCheck(results, CategoryConfig, "SSL_CERT_FILE")
		require.True(t, ok)
		assert.Equal(t, StatusWarn, sslChk.Status)
	})

	t.Run("validates SSL_CERT_FILE, telemetry.caFile, and SSL_CERT_DIR", func(t *testing.T) {
		tmpDir := t.TempDir()
		validPEM := filepath.Join(tmpDir, "ca.pem")
		writeTestSelfSignedCertPEM(t, validPEM)

		badPEM := filepath.Join(tmpDir, "bad.pem")
		require.NoError(t, os.WriteFile(badPEM, []byte("not a certificate"), 0o600))

		oversizedPEM := filepath.Join(tmpDir, "oversized.pem")
		require.NoError(t, os.WriteFile(oversizedPEM, bytes.Repeat([]byte("A"), int(MaxCAFileBytes)+16), 0o600))

		certDir := filepath.Join(tmpDir, "certs")
		require.NoError(t, os.MkdirAll(certDir, 0o700))

		validCfg := &config.Config{
			Version:   1,
			Telemetry: config.TelemetryConfig{CAFile: validPEM},
		}
		passRes, err := Run(config.WithConfig(context.Background(), validCfg), Options{
			BinaryName: "scafctl",
			Category:   CategoryConfig,
			GOOS:       "linux",
			LookupEnv: func(k string) (string, bool) {
				switch k {
				case "SSL_CERT_FILE":
					return validPEM, true
				case "SSL_CERT_DIR":
					return certDir, true
				default:
					return "", false
				}
			},
		})
		require.NoError(t, err)
		sslFileChk, ok := findCheck(passRes, CategoryConfig, "SSL_CERT_FILE")
		require.True(t, ok)
		assert.Equal(t, StatusPass, sslFileChk.Status)
		telCAChk, ok := findCheck(passRes, CategoryConfig, "telemetry.caFile")
		require.True(t, ok)
		assert.Equal(t, StatusPass, telCAChk.Status)
		sslDirChk, ok := findCheck(passRes, CategoryConfig, "SSL_CERT_DIR")
		require.True(t, ok)
		assert.Equal(t, StatusPass, sslDirChk.Status)

		badCfg := &config.Config{
			Version:   1,
			Telemetry: config.TelemetryConfig{CAFile: oversizedPEM},
		}
		warnRes, err := Run(config.WithConfig(context.Background(), badCfg), Options{
			BinaryName: "scafctl",
			Category:   CategoryConfig,
			GOOS:       "linux",
			LookupEnv: func(k string) (string, bool) {
				switch k {
				case "SSL_CERT_FILE":
					return certDir, true
				case "SSL_CERT_DIR":
					return certDir + ":" + filepath.Join(tmpDir, "no-such-dir"), true
				default:
					return "", false
				}
			},
		})
		require.NoError(t, err)
		badSSLFile, ok := findCheck(warnRes, CategoryConfig, "SSL_CERT_FILE")
		require.True(t, ok)
		assert.Equal(t, StatusWarn, badSSLFile.Status)
		assert.Contains(t, badSSLFile.Message, "not a regular file")

		badTelCA, ok := findCheck(warnRes, CategoryConfig, "telemetry.caFile")
		require.True(t, ok)
		assert.Equal(t, StatusWarn, badTelCA.Status)
		assert.Contains(t, badTelCA.Message, "exceeds maximum")

		badSSLDir, ok := findCheck(warnRes, CategoryConfig, "SSL_CERT_DIR")
		require.True(t, ok)
		assert.Equal(t, StatusWarn, badSSLDir.Status)
		assert.Contains(t, badSSLDir.Message, "no-such-dir")

		invalidPEMRes, err := Run(config.WithConfig(context.Background(), &config.Config{Version: 1}), Options{
			BinaryName: "scafctl",
			Category:   CategoryConfig,
			LookupEnv: func(k string) (string, bool) {
				if k == "SSL_CERT_FILE" {
					return badPEM, true
				}
				return "", false
			},
		})
		require.NoError(t, err)
		invalidPEMChk, ok := findCheck(invalidPEMRes, CategoryConfig, "SSL_CERT_FILE")
		require.True(t, ok)
		assert.Equal(t, StatusWarn, invalidPEMChk.Status)
		assert.Contains(t, invalidPEMChk.Message, "no valid PEM")
	})
}

func TestRun_PluginCacheHygieneAndOutdatedUpdates(t *testing.T) {
	isolatedXDG(t)

	t.Run("offline cache hygiene reports reclaimable versions and legacy flat layout as StatusInfo", func(t *testing.T) {
		cacheDir := t.TempDir()
		cache := plugin.NewCache(cacheDir)
		const plat = "linux/amd64"
		const regHash = "0123456789abcdef"

		_, err := cache.Put("exec", "1.0.0", plat, []byte("#!/bin/sh\necho old\n"), plugin.WithRegistryHash(regHash))
		require.NoError(t, err)
		_, err = cache.Put("exec", "1.1.0", plat, []byte("#!/bin/sh\necho new\n"), plugin.WithRegistryHash(regHash))
		require.NoError(t, err)
		// Legacy flat entry without registry hash.
		_, err = cache.Put("auth-handler-entra", "0.5.0", plat, []byte("#!/bin/sh\necho legacy\n"))
		require.NoError(t, err)

		results, err := Run(context.Background(), Options{
			BinaryName:     "mycli",
			Category:       CategoryPlugins,
			PluginCacheDir: cacheDir,
			GOOS:           "linux",
			GOARCH:         "amd64",
			Offline:        true,
		})
		require.NoError(t, err)

		verChk, ok := findCheck(results, CategoryPlugins, "plugin cache versions")
		require.True(t, ok)
		assert.Equal(t, StatusInfo, verChk.Status)
		assert.Contains(t, verChk.Message, "1 older cached version(s)")
		assert.Contains(t, verChk.Message, "1 plugin(s)")
		assert.Equal(t, "mycli plugins prune", verChk.Remediation)

		layoutChk, ok := findCheck(results, CategoryPlugins, "plugin cache layout")
		require.True(t, ok)
		assert.Equal(t, StatusInfo, layoutChk.Status)
		assert.Contains(t, layoutChk.Message, "entra (auth-handler)")
		assert.Equal(t, "mycli plugins prune", layoutChk.Remediation)
	})

	t.Run("online outdated plugins emit StatusWarn with update remediation and StatusInfo on failure", func(t *testing.T) {
		cacheDir := t.TempDir()
		cache := plugin.NewCache(cacheDir)
		const plat = "linux/amd64"
		const regHash = "0123456789abcdef"

		_, err := cache.Put("exec", "1.0.0", plat, []byte("#!/bin/sh\n"), plugin.WithRegistryHash(regHash))
		require.NoError(t, err)
		_, err = cache.Put("auth-handler-entra", "0.5.0", plat, []byte("#!/bin/sh\n"), plugin.WithRegistryHash(regHash))
		require.NoError(t, err)

		fetcher := &countingPluginCatalogFetcher{
			resolveFn: func(_ context.Context, name string, kind catalog.ArtifactKind, _ string) (catalog.ArtifactInfo, error) {
				if kind == catalog.ArtifactKindProvider && name == "exec" {
					return catalog.ArtifactInfo{
						Reference: catalog.Reference{Kind: kind, Name: name, Version: semver.MustParse("1.2.0")},
					}, nil
				}
				return catalog.ArtifactInfo{}, errors.New("registry unavailable")
			},
		}

		results, err := Run(context.Background(), Options{
			BinaryName:           "mycli",
			Category:             CategoryPlugins,
			PluginCacheDir:       cacheDir,
			GOOS:                 "linux",
			GOARCH:               "amd64",
			PluginCatalogFetcher: fetcher,
		})
		require.NoError(t, err)
		assert.GreaterOrEqual(t, fetcher.calls.Load(), int32(2))

		execChk, ok := findCheck(results, CategoryPlugins, "exec (provider)")
		require.True(t, ok)
		assert.Equal(t, StatusWarn, execChk.Status)
		assert.Equal(t, "cached 1.0.0; 1.2.0 available", execChk.Message)
		assert.Equal(t, "mycli plugins update exec --kind provider", execChk.Remediation)

		failChk, ok := findCheck(results, CategoryPlugins, "plugin updates")
		require.True(t, ok)
		assert.Equal(t, StatusInfo, failChk.Status)
		assert.Contains(t, failChk.Message, "entra")
	})

	t.Run("online up to date plugins emit single StatusPass and nil context config skips network", func(t *testing.T) {
		cacheDir := t.TempDir()
		cache := plugin.NewCache(cacheDir)
		const plat = "linux/amd64"
		const regHash = "0123456789abcdef"

		_, err := cache.Put("exec", "1.2.0", plat, []byte("#!/bin/sh\n"), plugin.WithRegistryHash(regHash))
		require.NoError(t, err)

		upToDateFetcher := &countingPluginCatalogFetcher{
			resolveFn: func(_ context.Context, name string, kind catalog.ArtifactKind, _ string) (catalog.ArtifactInfo, error) {
				return catalog.ArtifactInfo{
					Reference: catalog.Reference{Kind: kind, Name: name, Version: semver.MustParse("1.2.0")},
				}, nil
			},
		}

		results, err := Run(context.Background(), Options{
			BinaryName:           "mycli",
			Category:             CategoryPlugins,
			PluginCacheDir:       cacheDir,
			GOOS:                 "linux",
			GOARCH:               "amd64",
			PluginCatalogFetcher: upToDateFetcher,
		})
		require.NoError(t, err)
		updChk, ok := findCheck(results, CategoryPlugins, "plugin updates")
		require.True(t, ok)
		assert.Equal(t, StatusPass, updChk.Status)
		assert.Contains(t, updChk.Message, "up to date")

		// Without config in context and without PluginCatalogFetcher, no update check runs.
		noCfgResults, err := Run(context.Background(), Options{
			BinaryName:     "mycli",
			Category:       CategoryPlugins,
			PluginCacheDir: cacheDir,
			GOOS:           "linux",
			GOARCH:         "amd64",
		})
		require.NoError(t, err)
		_, hasUpd := findCheck(noCfgResults, CategoryPlugins, "plugin updates")
		assert.False(t, hasUpd)
	})
}

func TestRun_CatalogCredentialSourcePrecedence(t *testing.T) {
	t.Run("offline and online report effective credential source across auth handler, env, docker/podman, native, and anonymous", func(t *testing.T) {
		isolatedXDG(t)

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/v2/" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			w.WriteHeader(http.StatusOK)
		}))
		defer srv.Close()
		liveHost := srv.Listener.Addr().String()

		const (
			dockerSecret = "doctor-docker-secret-pw"
			nativeSecret = "doctor-native-secret-pw"
			envSecret    = "doctor-env-secret-pw"
		)
		encoded := base64.StdEncoding.EncodeToString([]byte("alice:" + dockerSecret))

		dockerDir := t.TempDir()
		dockerPath := filepath.Join(dockerDir, "config.json")
		require.NoError(t, os.WriteFile(dockerPath, []byte(`{
			"credHelpers": { "helper.example.com": "nonexistent-helper" },
			"auths": {
				"ghcr.io": { "auth": "`+encoded+`" },
				"`+liveHost+`": { "auth": "`+encoded+`" }
			}
		}`), 0o600))
		t.Setenv("DOCKER_CONFIG", dockerDir)

		ns := catalog.NewNativeCredentialStoreFor("mycli", nil)
		require.NoError(t, ns.SetCredential("native.example.com", "nativeuser", nativeSecret, ""))

		gh := auth.NewMockHandler("github")
		gh.SetAuthenticated(&auth.Claims{Username: "octocat"})
		customAuth := auth.NewMockHandler("custom-auth")
		customAuth.SetAuthenticated(&auth.Claims{Username: "customuser"})
		unauthHandler := auth.NewMockHandler("unauth-handler")
		unauthHandler.SetNotAuthenticated()

		reg := auth.NewRegistry()
		require.NoError(t, reg.Register(gh))
		require.NoError(t, reg.Register(customAuth))
		require.NoError(t, reg.Register(unauthHandler))

		cfg := &config.Config{
			Settings: config.Settings{DisableOfficialCatalog: true},
			Catalogs: []config.CatalogConfig{
				{Name: "explicit-handler", Type: config.CatalogTypeOCI, URL: "oci://helper.example.com/org", AuthProvider: "custom-auth"},
				{Name: "no-auth-provider-ghcr", Type: config.CatalogTypeOCI, URL: "oci://ghcr.io/org/cat"},
				{Name: "cred-helper", Type: config.CatalogTypeOCI, URL: "oci://helper.example.com/org", AuthProvider: "unauth-handler"},
				{Name: "docker-live", Type: config.CatalogTypeOCI, URL: "http://" + liveHost + "/org/cat", Insecure: true},
				{Name: "native-cat", Type: config.CatalogTypeOCI, URL: "oci://native.example.com/org"},
				{Name: "anon-cat", Type: config.CatalogTypeOCI, URL: "oci://anon.example.com/org"},
			},
		}

		ctx := config.WithConfig(auth.WithRegistry(context.Background(), reg), cfg)

		// Offline mode: reports credential source for every OCI catalog with zero network calls.
		offlineDoer := &countingHTTPDoer{}
		offlineRes, err := Run(ctx, Options{
			BinaryName: "mycli",
			Category:   CategoryCatalog,
			Offline:    true,
			HTTPClient: offlineDoer,
		})
		require.NoError(t, err)
		assert.Equal(t, int32(0), offlineDoer.calls.Load())

		checkMsg := func(results []CheckResult, name string) string {
			chk, ok := findCheck(results, CategoryCatalog, name)
			require.True(t, ok, "missing check %q", name)
			for _, secret := range []string{dockerSecret, nativeSecret, envSecret, encoded} {
				assert.NotContains(t, chk.Message, secret)
				assert.NotContains(t, chk.Remediation, secret)
			}
			return chk.Message
		}

		assert.Contains(t, checkMsg(offlineRes, "explicit-handler"), "credentials: auth handler (custom-auth)")
		ghcrMsg := checkMsg(offlineRes, "no-auth-provider-ghcr")
		assert.NotContains(t, ghcrMsg, "auth handler")
		assert.Contains(t, ghcrMsg, "credentials: docker auths ("+dockerPath+")")
		assert.Contains(t, checkMsg(offlineRes, "cred-helper"), "credentials: docker credHelper: nonexistent-helper ("+dockerPath+") (unverified)")
		assert.Contains(t, checkMsg(offlineRes, "docker-live"), "credentials: docker auths ("+dockerPath+")")
		assert.Contains(t, checkMsg(offlineRes, "native-cat"), "credentials: native store")
		assert.Contains(t, checkMsg(offlineRes, "anon-cat"), "credentials: anonymous")

		// Online mode: probe runs and message still includes effective credential source.
		liveCfg := &config.Config{
			Settings: config.Settings{DisableOfficialCatalog: true},
			Catalogs: []config.CatalogConfig{
				{Name: "docker-live", Type: config.CatalogTypeOCI, URL: "http://" + liveHost + "/org/cat", Insecure: true},
			},
		}
		liveCtx := config.WithConfig(auth.WithRegistry(context.Background(), reg), liveCfg)
		onlineRes, err := Run(liveCtx, Options{
			BinaryName: "mycli",
			Category:   CategoryCatalog,
			HTTPClient: srv.Client(),
		})
		require.NoError(t, err)
		liveMsg := checkMsg(onlineRes, "docker-live")
		assert.Contains(t, liveMsg, "HTTP 401")
		assert.Contains(t, liveMsg, "credentials: docker auths ("+dockerPath+")")

		// Environment variables override Docker/Podman/native, while authenticated auth handler still takes precedence.
		t.Setenv("SCAFCTL_REGISTRY_USERNAME", "envuser")
		t.Setenv("SCAFCTL_REGISTRY_PASSWORD", envSecret)
		envRes, err := Run(ctx, Options{
			BinaryName: "mycli",
			Category:   CategoryCatalog,
			Offline:    true,
		})
		require.NoError(t, err)
		assert.Contains(t, checkMsg(envRes, "explicit-handler"), "credentials: auth handler (custom-auth)")
		assert.Contains(t, checkMsg(envRes, "no-auth-provider-ghcr"), "credentials: environment variable (SCAFCTL_REGISTRY_*)")
		assert.Contains(t, checkMsg(envRes, "docker-live"), "credentials: environment variable (SCAFCTL_REGISTRY_*)")
		assert.Contains(t, checkMsg(envRes, "anon-cat"), "credentials: environment variable (SCAFCTL_REGISTRY_*)")
	})

	t.Run("empty authProvider on known registry host uses CredentialStore instead of host inference", func(t *testing.T) {
		isolatedXDG(t)

		gh := auth.NewMockHandler("github")
		gh.SetAuthenticated(&auth.Claims{Username: "octocat"})
		reg := auth.NewRegistry()
		require.NoError(t, reg.Register(gh))

		cfg := &config.Config{
			Settings: config.Settings{DisableOfficialCatalog: true},
			Catalogs: []config.CatalogConfig{
				{Name: "ghcr-empty", Type: config.CatalogTypeOCI, URL: "oci://ghcr.io/org/repo"},
				{Name: "ghcr-explicit", Type: config.CatalogTypeOCI, URL: "oci://ghcr.io/org/repo", AuthProvider: "github"},
			},
		}
		ctx := config.WithConfig(auth.WithRegistry(context.Background(), reg), cfg)

		// 1. Docker config present: empty authProvider reports Docker auths, not github handler.
		dockerDir := t.TempDir()
		dockerPath := filepath.Join(dockerDir, "config.json")
		encoded := base64.StdEncoding.EncodeToString([]byte("alice:docker-secret-token"))
		require.NoError(t, os.WriteFile(dockerPath, []byte(`{"auths":{"ghcr.io":{"auth":"`+encoded+`"}}}`), 0o600))
		t.Setenv("DOCKER_CONFIG", dockerDir)

		dockerRes, err := Run(ctx, Options{
			BinaryName: "mycli",
			Category:   CategoryCatalog,
			Offline:    true,
		})
		require.NoError(t, err)
		dockerEmptyChk, ok := findCheck(dockerRes, CategoryCatalog, "ghcr-empty")
		require.True(t, ok)
		assert.NotContains(t, dockerEmptyChk.Message, "auth handler")
		assert.Contains(t, dockerEmptyChk.Message, "credentials: docker auths ("+dockerPath+")")
		dockerExplicitChk, ok := findCheck(dockerRes, CategoryCatalog, "ghcr-explicit")
		require.True(t, ok)
		assert.Contains(t, dockerExplicitChk.Message, "credentials: auth handler (github)")

		// 2. No Docker config, native credential stored: empty authProvider reports native store.
		t.Setenv("DOCKER_CONFIG", t.TempDir())
		ns := catalog.NewNativeCredentialStoreFor("mycli", nil)
		require.NoError(t, ns.SetCredential("ghcr.io", "nativeuser", "native-secret-token", ""))

		nativeRes, err := Run(ctx, Options{
			BinaryName: "mycli",
			Category:   CategoryCatalog,
			Offline:    true,
		})
		require.NoError(t, err)
		nativeEmptyChk, ok := findCheck(nativeRes, CategoryCatalog, "ghcr-empty")
		require.True(t, ok)
		assert.NotContains(t, nativeEmptyChk.Message, "auth handler")
		assert.Contains(t, nativeEmptyChk.Message, "credentials: native store")

		// 3. No Docker config and no native credential: empty authProvider reports anonymous.
		require.NoError(t, ns.DeleteCredential("ghcr.io"))

		anonRes, err := Run(ctx, Options{
			BinaryName: "mycli",
			Category:   CategoryCatalog,
			Offline:    true,
		})
		require.NoError(t, err)
		anonEmptyChk, ok := findCheck(anonRes, CategoryCatalog, "ghcr-empty")
		require.True(t, ok)
		assert.NotContains(t, anonEmptyChk.Message, "auth handler")
		assert.Contains(t, anonEmptyChk.Message, "credentials: anonymous")
	})

	t.Run("reports credsStore even when auths is empty and reports Podman auth.json", func(t *testing.T) {
		isolatedXDG(t)

		dockerDir := t.TempDir()
		dockerPath := filepath.Join(dockerDir, "config.json")
		require.NoError(t, os.WriteFile(dockerPath, []byte(`{"credsStore":"osxkeychain"}`), 0o600))
		t.Setenv("DOCKER_CONFIG", dockerDir)

		cfg := &config.Config{
			Settings: config.Settings{DisableOfficialCatalog: true},
			Catalogs: []config.CatalogConfig{
				{Name: "keychain-cat", Type: config.CatalogTypeOCI, URL: "oci://quay.io/org/cat"},
			},
		}
		ctx := config.WithConfig(context.Background(), cfg)

		res, err := Run(ctx, Options{
			BinaryName: "mycli",
			Category:   CategoryCatalog,
			Offline:    true,
		})
		require.NoError(t, err)
		chk, ok := findCheck(res, CategoryCatalog, "keychain-cat")
		require.True(t, ok)
		assert.Contains(t, chk.Message, "credentials: docker credsStore: osxkeychain ("+dockerPath+") (unverified)")

		// Switch to Podman auth.json under XDG_RUNTIME_DIR.
		runtimeDir := t.TempDir()
		podmanDir := filepath.Join(runtimeDir, "containers")
		require.NoError(t, os.MkdirAll(podmanDir, 0o700))
		podmanAuth := filepath.Join(podmanDir, "auth.json")
		encoded := base64.StdEncoding.EncodeToString([]byte("poduser:pod-secret"))
		require.NoError(t, os.WriteFile(podmanAuth, []byte(`{"auths":{"quay.io":{"auth":"`+encoded+`"}}}`), 0o600))
		t.Setenv("DOCKER_CONFIG", "")
		t.Setenv("XDG_RUNTIME_DIR", runtimeDir)

		podRes, err := Run(ctx, Options{
			BinaryName: "mycli",
			Category:   CategoryCatalog,
			Offline:    true,
		})
		require.NoError(t, err)
		podChk, ok := findCheck(podRes, CategoryCatalog, "keychain-cat")
		require.True(t, ok)
		assert.Contains(t, podChk.Message, "credentials: podman auths ("+podmanAuth+")")
		assert.NotContains(t, podChk.Message, "pod-secret")
	})

	t.Run("supports profile-qualified AuthProvider, read-only token context, discovery, and expired handler fallback", func(t *testing.T) {
		isolatedXDG(t)

		var sawProfile string
		var sawReadOnly bool
		profileHandler := &profileInspectHandler{
			MockHandler: auth.NewMockHandler("github"),
			onStatus: func(ctx context.Context) (*auth.Status, error) {
				sawProfile = auth.ProfileFromContext(ctx)
				sawReadOnly = auth.ReadOnlyTokensFromContext(ctx)
				return &auth.Status{
					Authenticated: true,
					ExpiresAt:     time.Now().Add(time.Hour),
				}, nil
			},
		}

		expiredHandler := auth.NewMockHandler("expired-auth")
		expiredHandler.SetAuthenticated(&auth.Claims{Username: "olduser"})
		expiredHandler.StatusResult.ExpiresAt = time.Now().Add(-time.Hour)

		reg := auth.NewRegistry()
		discovered := false
		reg.SetDiscoveryFunc(func(_ context.Context) error {
			if discovered {
				return nil
			}
			discovered = true
			_ = reg.Register(profileHandler)
			_ = reg.Register(expiredHandler)
			return nil
		})

		ns := catalog.NewNativeCredentialStoreFor("mycli", nil)
		require.NoError(t, ns.SetCredential("expired.example.com", "fallbackuser", "fallbackpass", ""))

		cfg := &config.Config{
			Settings: config.Settings{DisableOfficialCatalog: true},
			Catalogs: []config.CatalogConfig{
				{Name: "profile-cat", Type: config.CatalogTypeOCI, URL: "oci://ghcr.io/org/cat", AuthProvider: "github@work"},
				{Name: "expired-cat", Type: config.CatalogTypeOCI, URL: "oci://expired.example.com/org/cat", AuthProvider: "expired-auth"},
			},
		}
		ctx := config.WithConfig(auth.WithRegistry(context.Background(), reg), cfg)

		res, err := Run(ctx, Options{
			BinaryName: "mycli",
			Category:   CategoryCatalog,
			Offline:    true,
		})
		require.NoError(t, err)
		assert.True(t, discovered, "CategoryCatalog run must trigger auth registry discovery")
		assert.Equal(t, "work", sawProfile)
		assert.True(t, sawReadOnly, "doctor must inspect handler status with WithReadOnlyTokens")

		profChk, ok := findCheck(res, CategoryCatalog, "profile-cat")
		require.True(t, ok)
		assert.Contains(t, profChk.Message, "credentials: auth handler (github@work)")

		expChk, ok := findCheck(res, CategoryCatalog, "expired-cat")
		require.True(t, ok)
		assert.Contains(t, expChk.Message, "credentials: native store")
	})
}

type profileInspectHandler struct {
	*auth.MockHandler
	onStatus func(ctx context.Context) (*auth.Status, error)
}

func (h *profileInspectHandler) Status(ctx context.Context) (*auth.Status, error) {
	if h.onStatus != nil {
		return h.onStatus(ctx)
	}
	return h.MockHandler.Status(ctx)
}
