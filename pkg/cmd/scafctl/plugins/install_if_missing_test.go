// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package plugins

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"

	"github.com/Masterminds/semver/v3"
	"github.com/go-logr/logr"
	"github.com/oakwood-commons/scafctl/pkg/catalog"
	"github.com/oakwood-commons/scafctl/pkg/catalog/catalogindex"
	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/plugin"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/solution/bundler"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRunInstall_IfMissingRejectsNoCache(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer
	ioStreams := terminal.NewIOStreams(nil, &buf, &buf, false)
	cliParams := &settings.Run{BinaryName: "scafctl", NoColor: true}
	ctx := writer.WithWriter(context.Background(), writer.New(ioStreams, cliParams))

	err := runInstall(ctx, &InstallOptions{
		CliParams: cliParams,
		IOStreams: ioStreams,
		IfMissing: true,
		NoCache:   true,
	}, []string{"exec"})
	require.Error(t, err)
	assert.Equal(t, exitcode.InvalidInput, exitcode.GetCode(err))
	assert.Contains(t, err.Error(), "--if-missing and --no-cache are mutually exclusive")
}

func TestRunInstall_IfMissingStandaloneWarmOfflineAndSkipsProbes(t *testing.T) {
	xdgRoot := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", filepath.Join(xdgRoot, "cache"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(xdgRoot, "data"))

	const bin = "testcli"
	appCfg := &config.Config{
		Settings: config.Settings{DisableOfficialCatalog: true},
		Catalogs: []config.CatalogConfig{
			{
				Name: "offline-cat",
				Type: config.CatalogTypeOCI,
				URL:  "oci://127.0.0.1:1/scafctl",
			},
		},
	}

	remoteHash := catalogindex.FromConfig(appCfg).All()[0].RegistryHash()
	pCache := plugin.NewCache(settings.PluginCacheDirFor(bin))
	plat := plugin.CurrentPlatform()

	// Seed exec (provider), entra (auth-handler), and dual-kind github (provider + auth-handler).
	for _, entry := range []struct {
		key string
		ver string
	}{
		{plugin.PluginCacheKey("exec", solution.PluginKindProvider), "1.0.0"},
		{plugin.PluginCacheKey("entra", solution.PluginKindAuthHandler), "1.0.0"},
		{plugin.PluginCacheKey("github", solution.PluginKindProvider), "1.0.0"},
		{plugin.PluginCacheKey("github", solution.PluginKindAuthHandler), "1.0.0"},
	} {
		_, err := pCache.Put(entry.key, entry.ver, plat, []byte("cached-bin-"+entry.key), plugin.WithRegistryHash(remoteHash))
		require.NoError(t, err)
	}

	authProbes := 0
	provProbes := 0
	origAuthProbe := probeInstalledAuthHandlerInfo
	origProvProbe := probeInstalledProviderDescriptor
	probeInstalledAuthHandlerInfo = func(_ context.Context, _, _ string, _ ...plugin.ClientOption) (*plugin.AuthHandlerInfo, error) {
		authProbes++
		return nil, nil
	}
	probeInstalledProviderDescriptor = func(_ context.Context, _, _ string) (*provider.Descriptor, error) {
		provProbes++
		return nil, nil
	}
	t.Cleanup(func() {
		probeInstalledAuthHandlerInfo = origAuthProbe
		probeInstalledProviderDescriptor = origProvProbe
	})

	var buf bytes.Buffer
	ioStreams := terminal.NewIOStreams(nil, &buf, &buf, false)
	cliParams := &settings.Run{BinaryName: bin, NoColor: true}
	ctx := config.WithConfig(writer.WithWriter(context.Background(), writer.New(ioStreams, cliParams)), appCfg)

	err := runInstall(ctx, &InstallOptions{
		CliParams: cliParams,
		IOStreams: ioStreams,
		IfMissing: true,
	}, []string{"exec", "entra", "github"})
	require.NoError(t, err, "warm --if-missing install must succeed offline against unreachable catalog")
	assert.Equal(t, 0, authProbes, "pre-cached auth-handlers must not spawn host probe subprocesses")
	assert.Equal(t, 0, provProbes, "pre-cached providers must not spawn host probe subprocesses")
	assert.Contains(t, buf.String(), "Installed 4 plugin(s).")
}

func TestRunInstall_IfMissingLockedSolutionOffline(t *testing.T) {
	xdgRoot := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", filepath.Join(xdgRoot, "cache"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(xdgRoot, "data"))

	const bin = "testcli"
	appCfg := &config.Config{
		Settings: config.Settings{DisableOfficialCatalog: true},
		Catalogs: []config.CatalogConfig{
			{
				Name: "corp-cat",
				Type: config.CatalogTypeOCI,
				URL:  "oci://127.0.0.1:1/scafctl",
			},
		},
	}

	catID := catalogindex.FromConfig(appCfg).All()[0]
	remoteHash := catID.RegistryHash()
	plat := plugin.CurrentPlatform()
	binBytes := []byte("locked-exec-binary-payload")
	sum := sha256.Sum256(binBytes)
	digest := "sha256:" + hex.EncodeToString(sum[:])

	pCache := plugin.NewCache(settings.PluginCacheDirFor(bin))
	_, err := pCache.Put(
		plugin.PluginCacheKey("exec", solution.PluginKindProvider),
		"1.2.3",
		plat,
		binBytes,
		plugin.WithRegistryHash(remoteHash),
	)
	require.NoError(t, err)

	solDir := t.TempDir()
	solFile := filepath.Join(solDir, "solution.yaml")
	require.NoError(t, os.WriteFile(solFile, []byte(`apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: locked-sol
  version: 1.0.0
bundle:
  plugins:
    - name: exec
      kind: provider
      version: ^1.0.0
spec: {}
`), 0o600))

	lockFile := filepath.Join(solDir, "solution.lock")
	require.NoError(t, os.WriteFile(lockFile, []byte(`version: 1
plugins:
  - name: exec
    kind: provider
    version: 1.2.3
    constraint: ^1.0.0
    resolvedFrom: corp-cat
    resolvedCanonical: `+catID.Canonical+`
    digests:
      `+plat+`: `+digest+`
`), 0o600))

	var buf bytes.Buffer
	ioStreams := terminal.NewIOStreams(nil, &buf, &buf, false)
	cliParams := &settings.Run{BinaryName: bin, NoColor: true}
	ctx := config.WithConfig(writer.WithWriter(context.Background(), writer.New(ioStreams, cliParams)), appCfg)

	runErr := runInstall(ctx, &InstallOptions{
		CliParams: cliParams,
		IOStreams: ioStreams,
		File:      solFile,
		IfMissing: true,
	}, nil)
	require.NoError(t, runErr, "locked solution with matching cached binary digest must succeed offline")
	assert.Contains(t, buf.String(), "exec@1.2.3 (provider, cache (already installed))")
}

func TestRunInstall_IfMissingDualKindPartialWarmFetchesOnlyMissingHalf(t *testing.T) {
	xdgRoot := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", filepath.Join(xdgRoot, "cache"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(xdgRoot, "data"))

	const bin = "scafctl"
	plat := plugin.CurrentPlatform()

	// Seed ONLY the provider half of dual-kind github in the remote plugin cache,
	// and publish ONLY the auth-handler half in the local catalog.
	appCfg := &config.Config{
		Settings: config.Settings{DisableOfficialCatalog: true},
		Catalogs: []config.CatalogConfig{
			{
				Name: "corp-cat",
				Type: config.CatalogTypeOCI,
				URL:  "oci://127.0.0.1:1/scafctl",
			},
		},
	}
	remoteHash := catalogindex.FromConfig(appCfg).All()[0].RegistryHash()
	pCache := plugin.NewCache(settings.PluginCacheDirFor(bin))
	_, err := pCache.Put(plugin.PluginCacheKey("github", solution.PluginKindProvider), "1.0.0", plat, []byte("cached-gh-prov"), plugin.WithRegistryHash(remoteHash))
	require.NoError(t, err)

	localCat, err := catalog.NewLocalCatalog(logr.Discard())
	require.NoError(t, err)
	_, err = localCat.StoreMultiPlatform(context.Background(), catalog.Reference{
		Kind:    catalog.ArtifactKindAuthHandler,
		Name:    "github",
		Version: semver.MustParse("0.6.0"),
	}, []catalog.PlatformBinary{{Platform: plat, Data: []byte("local-gh-auth")}}, nil, true)
	require.NoError(t, err)

	authProbes := 0
	provProbes := 0
	origAuthProbe := probeInstalledAuthHandlerInfo
	origProvProbe := probeInstalledProviderDescriptor
	probeInstalledAuthHandlerInfo = func(_ context.Context, _, _ string, _ ...plugin.ClientOption) (*plugin.AuthHandlerInfo, error) {
		authProbes++
		return nil, nil
	}
	probeInstalledProviderDescriptor = func(_ context.Context, _, _ string) (*provider.Descriptor, error) {
		provProbes++
		return nil, nil
	}
	t.Cleanup(func() {
		probeInstalledAuthHandlerInfo = origAuthProbe
		probeInstalledProviderDescriptor = origProvProbe
	})

	var buf bytes.Buffer
	ioStreams := terminal.NewIOStreams(nil, &buf, &buf, false)
	cliParams := &settings.Run{BinaryName: bin, NoColor: true}
	ctx := config.WithConfig(writer.WithWriter(context.Background(), writer.New(ioStreams, cliParams)), appCfg)

	runErr := runInstall(ctx, &InstallOptions{
		CliParams: cliParams,
		IOStreams: ioStreams,
		IfMissing: true,
	}, []string{"github"})
	require.NoError(t, runErr)
	assert.Equal(t, 0, provProbes, "pre-cached provider half must not be probed")
	assert.Equal(t, 1, authProbes, "newly fetched auth-handler half must be probed")
	assert.Contains(t, buf.String(), "Installed 2 plugin(s).")
}

func TestRunInstall_IfMissing_SolutionStaleLockFailsWithInvalidInput(t *testing.T) {
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	t.Setenv("XDG_DATA_HOME", t.TempDir())

	const bin = "testcli"
	plat := plugin.CurrentPlatform()

	appCfg := &config.Config{
		Settings: config.Settings{DisableOfficialCatalog: true},
		Catalogs: []config.CatalogConfig{
			{
				Name: "corp-cat",
				Type: config.CatalogTypeOCI,
				URL:  "oci://127.0.0.1:1/scafctl",
			},
		},
	}
	catID := catalogindex.FromConfig(appCfg).All()[0]
	pCache := plugin.NewCache(settings.PluginCacheDirFor(bin))
	_, err := pCache.Put(plugin.PluginCacheKey("exec", solution.PluginKindProvider), "2.1.0", plat, []byte("cached-v2"), plugin.WithRegistryHash(catID.RegistryHash()))
	require.NoError(t, err)

	solDir := t.TempDir()
	solPath := filepath.Join(solDir, "solution.yaml")
	require.NoError(t, os.WriteFile(solPath, []byte(`apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: stale-lock-sol
  version: 1.0.0
bundle:
  plugins:
    - name: file
      kind: provider
      version: "^1.0.0"
    - name: exec
      kind: provider
      version: "^2.0.0"
spec: {}
`), 0o600))

	lf := &bundler.LockFile{
		Version: bundler.LockFileVersion,
		Plugins: []bundler.LockPlugin{
			{
				Name:         "exec",
				Kind:         string(solution.PluginKindProvider),
				Version:      "1.2.3",
				Constraint:   "^1.0.0",
				ResolvedFrom: catID.Canonical,
				Digests:      map[string]string{plat: "sha256:1111111111111111111111111111111111111111111111111111111111111111"},
			},
		},
	}
	require.NoError(t, bundler.WriteLockFile(filepath.Join(solDir, bundler.DefaultLockFileName), lf))

	var buf bytes.Buffer
	ioStreams := terminal.NewIOStreams(nil, &buf, &buf, false)
	cliParams := &settings.Run{BinaryName: bin, NoColor: true}
	ctx := config.WithConfig(writer.WithWriter(context.Background(), writer.New(ioStreams, cliParams)), appCfg)

	runErr := runInstall(ctx, &InstallOptions{
		CliParams: cliParams,
		IOStreams: ioStreams,
		File:      solPath,
		IfMissing: true,
	}, nil)
	require.Error(t, runErr)
	assert.Equal(t, exitcode.InvalidInput, exitcode.GetCode(runErr), "stale lock must fail closed with InvalidInput")
}
