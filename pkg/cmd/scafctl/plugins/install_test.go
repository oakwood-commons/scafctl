// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package plugins

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Masterminds/semver/v3"
	"github.com/go-logr/logr"
	authpkg "github.com/oakwood-commons/scafctl/pkg/auth"
	authofficial "github.com/oakwood-commons/scafctl/pkg/auth/official"
	"github.com/oakwood-commons/scafctl/pkg/catalog"
	"github.com/oakwood-commons/scafctl/pkg/catalog/catalogindex"
	"github.com/oakwood-commons/scafctl/pkg/cmd/flags"
	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/logger"
	"github.com/oakwood-commons/scafctl/pkg/plugin"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/provider/official"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/solution/bundler"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newInstallTestCtx(t testing.TB) context.Context {
	t.Helper()
	var buf bytes.Buffer
	ioStreams := terminal.NewIOStreams(nil, &buf, &buf, false)
	cliParams := settings.NewCliParams()
	w := writer.New(ioStreams, cliParams)
	ctx := writer.WithWriter(context.Background(), w)
	lgr := logr.Discard()
	ctx = logger.WithLogger(ctx, &lgr)
	return ctx
}

func TestRunInstall_NoFileProvided_NoAutoDiscover(t *testing.T) {
	t.Parallel()

	// Use a temp dir with no solution files so auto-discovery fails
	ctx := provider.WithWorkingDirectory(newInstallTestCtx(t), t.TempDir())

	opts := &InstallOptions{
		CliParams: settings.NewCliParams(),
		IOStreams: &terminal.IOStreams{Out: &bytes.Buffer{}, ErrOut: &bytes.Buffer{}},
		File:      "",
	}

	err := runInstall(ctx, opts, nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no plugin names or solution file provided")
	assert.Equal(t, exitcode.InvalidInput, exitcode.GetCode(err))
}

func TestLoadPluginsFromSolution_AutoDiscover(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	sol := "apiVersion: scafctl.io/v1\nkind: Solution\nmetadata:\n  name: no-plugins\n  version: 1.0.0\nspec: {}\n"
	require.NoError(t, os.WriteFile(filepath.Join(dir, "solution.yaml"), []byte(sol), 0o600))
	ctx := provider.WithWorkingDirectory(newInstallTestCtx(t), dir)

	plugins, lockPlugins, err := loadPluginsFromSolution(ctx, &InstallOptions{CliParams: settings.NewCliParams()}, false)
	require.NoError(t, err)
	assert.Empty(t, plugins)
	assert.Empty(t, lockPlugins)
}

func TestRunInstall_FileNotFound(t *testing.T) {
	t.Parallel()
	ctx := newInstallTestCtx(t)

	opts := &InstallOptions{
		CliParams: settings.NewCliParams(),
		IOStreams: &terminal.IOStreams{Out: &bytes.Buffer{}, ErrOut: &bytes.Buffer{}},
		File:      "/nonexistent/path/solution.yaml",
	}

	err := runInstall(ctx, opts, nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "reading solution")
	assert.Equal(t, exitcode.FileNotFound, exitcode.GetCode(err))
}

func TestRunInstall_InvalidYAML(t *testing.T) {
	t.Parallel()
	ctx := newInstallTestCtx(t)

	dir := t.TempDir()
	solFile := filepath.Join(dir, "solution.yaml")
	err := os.WriteFile(solFile, []byte("not: [valid: yaml: {{{{"), 0o644)
	require.NoError(t, err)

	opts := &InstallOptions{
		CliParams: settings.NewCliParams(),
		IOStreams: &terminal.IOStreams{Out: &bytes.Buffer{}, ErrOut: &bytes.Buffer{}},
		File:      solFile,
	}

	err = runInstall(ctx, opts, nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "parsing solution")
	assert.Equal(t, exitcode.InvalidInput, exitcode.GetCode(err))
}

func TestRunInstall_NoPluginsDeclared(t *testing.T) {
	t.Parallel()
	ctx := newInstallTestCtx(t)

	dir := t.TempDir()
	solFile := filepath.Join(dir, "solution.yaml")
	content := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: test-solution
spec:
  resolvers: {}
`
	err := os.WriteFile(solFile, []byte(content), 0o644)
	require.NoError(t, err)

	opts := &InstallOptions{
		CliParams: settings.NewCliParams(),
		IOStreams: &terminal.IOStreams{Out: &bytes.Buffer{}, ErrOut: &bytes.Buffer{}},
		File:      solFile,
	}

	err = runInstall(ctx, opts, nil)
	require.NoError(t, err, "no plugins declared should succeed with no-op")
}

func TestLoadSolution_Success(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	solFile := filepath.Join(dir, "solution.yaml")
	content := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: test-sol
spec:
  resolvers: {}
`
	err := os.WriteFile(solFile, []byte(content), 0o644)
	require.NoError(t, err)

	sol, err := loadSolution(solFile)
	require.NoError(t, err)
	assert.Equal(t, "test-sol", sol.Metadata.Name)
}

func TestLoadSolution_FileNotFound(t *testing.T) {
	t.Parallel()
	_, err := loadSolution("/nonexistent/solution.yaml")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "reading solution")
}

func TestLoadSolution_InvalidContent(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	solFile := filepath.Join(dir, "bad.yaml")
	err := os.WriteFile(solFile, []byte("{{{{not yaml"), 0o644)
	require.NoError(t, err)

	_, err = loadSolution(solFile)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "parsing solution")
}

func TestResolveStandalonePlugins_OfficialProvider(t *testing.T) {
	t.Parallel()

	deps, err := plugin.ResolveStandalonePlugins(t.Context(), []string{"github"}, "provider", "")
	require.NoError(t, err)
	require.Len(t, deps, 1)
	assert.Equal(t, "provider", string(deps[0].Kind))
	assert.NotEmpty(t, deps[0].Name)
}

func TestResolveStandalonePlugins_MultiplePlugins(t *testing.T) {
	t.Parallel()

	deps, err := plugin.ResolveStandalonePlugins(t.Context(), []string{"github", "exec", "env"}, "provider", "")
	require.NoError(t, err)
	assert.Len(t, deps, 3)
}

func TestResolveStandalonePlugins_VersionOverride(t *testing.T) {
	t.Parallel()

	deps, err := plugin.ResolveStandalonePlugins(t.Context(), []string{"github"}, "provider", ">=0.3.0")
	require.NoError(t, err)
	require.Len(t, deps, 1)
	assert.Equal(t, ">=0.3.0", deps[0].Version)
}

func TestResolveStandalonePlugins_InlineVersion(t *testing.T) {
	t.Parallel()

	deps, err := plugin.ResolveStandalonePlugins(t.Context(), []string{"github@0.2.0"}, "provider", "")
	require.NoError(t, err)
	require.Len(t, deps, 1)
	assert.Equal(t, "0.2.0", deps[0].Version)
}

func TestResolveStandalonePlugins_UnknownPlugin(t *testing.T) {
	t.Parallel()

	// Unknown names should still produce a dependency (catalog will resolve or fail)
	deps, err := plugin.ResolveStandalonePlugins(t.Context(), []string{"my-custom-plugin"}, "provider", "")
	require.NoError(t, err)
	require.Len(t, deps, 1)
	assert.Equal(t, "my-custom-plugin", deps[0].Name)
	assert.Equal(t, "provider", string(deps[0].Kind))
}

func TestResolveStandalonePlugins_AuthHandler(t *testing.T) {
	t.Parallel()

	deps, err := plugin.ResolveStandalonePlugins(t.Context(), []string{"github"}, "auth-handler", "")
	require.NoError(t, err)
	require.Len(t, deps, 1)
	assert.Equal(t, "auth-handler", string(deps[0].Kind))
}

func TestResolveStandalonePlugins_InvalidKind(t *testing.T) {
	t.Parallel()

	_, err := plugin.ResolveStandalonePlugins(t.Context(), []string{"github"}, "invalid-kind", "")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "invalid plugin kind")
}

func TestParseNameVersion(t *testing.T) {
	t.Parallel()

	tests := []struct {
		input   string
		name    string
		version string
	}{
		{"github", "github", ""},
		{"github@0.2.0", "github", "0.2.0"},
		{"github@>=0.3.0", "github", ">=0.3.0"},
		{"my-plugin@latest", "my-plugin", "latest"},
		{"@invalid", "@invalid", ""}, // edge: no name before @
	}

	for _, tt := range tests {
		t.Run(tt.input, func(t *testing.T) {
			t.Parallel()
			name, version := plugin.ParseNameVersion(tt.input)
			assert.Equal(t, tt.name, name)
			assert.Equal(t, tt.version, version)
		})
	}
}

func TestRunInstall_DryRun(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer
	ioStreams := terminal.NewIOStreams(nil, &buf, &buf, false)
	w := writer.New(ioStreams, settings.NewCliParams())
	ctx := writer.WithWriter(t.Context(), w)

	opts := &InstallOptions{
		CliParams: settings.NewCliParams(),
		IOStreams: ioStreams,
		DryRun:    true, Kind: "provider",
	}

	err := runInstall(ctx, opts, []string{"github", "hcl"})
	require.NoError(t, err)

	output := buf.String()
	assert.Contains(t, output, "Dry run")
	assert.Contains(t, output, "github")
	assert.Contains(t, output, "hcl")
}

func TestRunInstall_FallbackWarningAndLockedSolutionFailsClosed(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())

	unreachSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
	}))
	t.Cleanup(unreachSrv.Close)
	host := strings.TrimPrefix(unreachSrv.URL, "http://")

	appCfg := &config.Config{
		Settings: config.Settings{DisableOfficialCatalog: true},
		Catalogs: []config.CatalogConfig{
			{Name: "broken-corp", Type: config.CatalogTypeOCI, URL: "oci://" + host + "/corp", Insecure: true},
			{Name: "second", Type: config.CatalogTypeOCI, URL: "oci://" + host + "/second", Insecure: true},
		},
	}

	// 1. Standalone unpinned install emits fallback warning on stderr and leaves stdout clean.
	var stdout, stderr bytes.Buffer
	ioStreams := terminal.NewIOStreams(nil, &stdout, &stderr, false)
	cliParams := settings.NewCliParams()
	w := writer.New(ioStreams, cliParams)
	lgr := logr.Discard()
	ctx := config.WithConfig(logger.WithLogger(writer.WithWriter(context.Background(), w), &lgr), appCfg)

	err := runInstall(ctx, &InstallOptions{
		CliParams: cliParams,
		IOStreams: ioStreams,
		CacheDir:  t.TempDir(),
		NoCache:   true,
		Kind:      "provider",
	}, []string{"hcl"})
	require.Error(t, err)
	assert.Contains(t, stderr.String(), `catalog "broken-corp" unavailable, trying next catalog...`)

	// 2. Solution install with solution.lock pins locked version+catalog and fails closed without fallback warning.
	stderr.Reset()
	dir := t.TempDir()
	solFile := filepath.Join(dir, "solution.yaml")
	solYAML := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: locked-sol
  version: 1.0.0
bundle:
  plugins:
    - name: hcl
      kind: provider
      version: ^1.0.0
spec: {}
`
	require.NoError(t, os.WriteFile(solFile, []byte(solYAML), 0o600))
	require.NoError(t, bundler.WriteLockFile(filepath.Join(dir, bundler.DefaultLockFileName), &bundler.LockFile{
		Version: bundler.LockFileVersion,
		Plugins: []bundler.LockPlugin{
			{
				Name:              "hcl",
				Kind:              "provider",
				Version:           "1.2.3",
				Constraint:        "^1.0.0",
				ResolvedFrom:      "broken-corp",
				ResolvedCanonical: host + "/corp",
				Digests:           map[string]string{"linux/amd64": "sha256:deadbeef", "darwin/arm64": "sha256:deadbeef"},
			},
		},
	}))

	err = runInstall(ctx, &InstallOptions{
		CliParams: cliParams,
		IOStreams: ioStreams,
		File:      solFile,
		CacheDir:  t.TempDir(),
		NoCache:   true,
	}, nil)
	require.Error(t, err)
	assert.NotContains(t, stderr.String(), "trying next catalog", "locked solution install must fail closed without falling through")
}

func TestCommandInstall_PreReleaseFlagAndEmbedder(t *testing.T) {
	t.Parallel()

	cliParams := settings.NewCliParams()
	cliParams.BinaryName = "mycli"
	ioStreams, _, _ := terminal.NewTestIOStreams()
	cmd := CommandInstall(cliParams, ioStreams, "mycli")

	f := cmd.Flags().Lookup("pre-release")
	require.NotNil(t, f)
	assert.Equal(t, "false", f.DefValue)
	assert.Contains(t, cmd.Long, "mycli plugins install")
	assert.Contains(t, cmd.Long, "--pre-release")
}

func TestRunInstall_PreReleaseAndLockPinning(t *testing.T) {
	dataDir := t.TempDir()
	t.Setenv("XDG_DATA_HOME", dataDir)

	localCat, err := catalog.NewLocalCatalog(logr.Discard())
	require.NoError(t, err)

	plat := plugin.CurrentPlatform()
	bin040 := []byte("provider-bin-0.4.0")
	bin050Dev := []byte("provider-bin-0.5.0-dev")

	info040, err := localCat.StoreMultiPlatform(context.Background(), catalog.Reference{
		Kind:    catalog.ArtifactKindProvider,
		Name:    "custom-prov",
		Version: semver.MustParse("0.4.0"),
	}, []catalog.PlatformBinary{{Platform: plat, Data: bin040}}, nil, false)
	require.NoError(t, err)
	require.NotEmpty(t, info040.Digest)

	_, err = localCat.StoreMultiPlatform(context.Background(), catalog.Reference{
		Kind:    catalog.ArtifactKindProvider,
		Name:    "custom-prov",
		Version: semver.MustParse("0.5.0-dev"),
	}, []catalog.PlatformBinary{{Platform: plat, Data: bin050Dev}}, nil, false)
	require.NoError(t, err)

	appCfg := &config.Config{
		Settings: config.Settings{DisableOfficialCatalog: true},
		Catalogs: []config.CatalogConfig{
			{Name: "local", Type: config.CatalogTypeFilesystem},
		},
	}

	run := func(opts *InstallOptions, args []string) string {
		t.Helper()
		var outBuf, errBuf bytes.Buffer
		ioStreams := terminal.NewIOStreams(nil, &outBuf, &errBuf, false)
		cliParams := settings.NewCliParams()
		w := writer.New(ioStreams, cliParams)
		lgr := logr.Discard()
		ctx := config.WithConfig(logger.WithLogger(writer.WithWriter(context.Background(), w), &lgr), appCfg)

		opts.CliParams = cliParams
		opts.IOStreams = ioStreams
		opts.Platform = plat
		require.NoError(t, runInstall(ctx, opts, args))
		return outBuf.String()
	}

	// 1. Standalone unpinned and range without --pre-release install 0.4.0.
	outUnpinnedStable := run(&InstallOptions{
		CacheDir: t.TempDir(),
		Kind:     "provider",
	}, []string{"custom-prov"})
	assert.Contains(t, outUnpinnedStable, "custom-prov@0.4.0")

	outStable := run(&InstallOptions{
		CacheDir: t.TempDir(),
		Kind:     "provider",
		Version:  ">=0.4.0",
	}, []string{"custom-prov"})
	assert.Contains(t, outStable, "custom-prov@0.4.0")

	// 2. Standalone unpinned and range with --pre-release install 0.5.0-dev.
	outUnpinnedPre := run(&InstallOptions{
		CacheDir:   t.TempDir(),
		Kind:       "provider",
		PreRelease: true,
	}, []string{"custom-prov"})
	assert.Contains(t, outUnpinnedPre, "custom-prov@0.5.0-dev")

	outPre := run(&InstallOptions{
		CacheDir:   t.TempDir(),
		Kind:       "provider",
		Version:    ">=0.4.0",
		PreRelease: true,
	}, []string{"custom-prov"})
	assert.Contains(t, outPre, "custom-prov@0.5.0-dev")

	// 3. Solution with solution.lock stays pinned to locked 0.4.0 even when --pre-release is set.
	cd040, err := localCat.ResolveContentDigest(context.Background(), catalog.Reference{
		Kind:    catalog.ArtifactKindProvider,
		Name:    "custom-prov",
		Version: semver.MustParse("0.4.0"),
	}, plat, catalog.MediaTypeProviderBinary)
	require.NoError(t, err)

	solDir := t.TempDir()
	solFile := filepath.Join(solDir, "solution.yaml")
	solYAML := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: locked-pre-test
  version: 1.0.0
bundle:
  plugins:
    - name: custom-prov
      kind: provider
      version: ">=0.4.0"
spec: {}
`
	require.NoError(t, os.WriteFile(solFile, []byte(solYAML), 0o600))
	require.NoError(t, bundler.WriteLockFile(filepath.Join(solDir, bundler.DefaultLockFileName), &bundler.LockFile{
		Version: bundler.LockFileVersion,
		Plugins: []bundler.LockPlugin{
			{
				Name:         "custom-prov",
				Kind:         "provider",
				Version:      "0.4.0",
				Constraint:   ">=0.4.0",
				ResolvedFrom: "local",
				Digests:      map[string]string{plat: cd040.ContentDigest},
			},
		},
	}))

	outLocked := run(&InstallOptions{
		File:       solFile,
		CacheDir:   t.TempDir(),
		PreRelease: true,
	}, nil)
	assert.Contains(t, outLocked, "custom-prov@0.4.0", "locked solution must stay pinned to 0.4.0 despite --pre-release")
}

func TestRunInstall_ExitCodes(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())

	t.Run("unconfigured source registry exits ConfigError", func(t *testing.T) {
		dir := t.TempDir()
		solFile := filepath.Join(dir, "solution.yaml")
		solYAML := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: unconfigured-reg
  version: 1.0.0
bundle:
  plugins:
    - name: custom
      kind: provider
      version: ^1.0.0
      source:
        registry: registry.unconfigured.invalid/plugins
spec: {}
`
		require.NoError(t, os.WriteFile(solFile, []byte(solYAML), 0o600))

		appCfg := &config.Config{
			Settings: config.Settings{DisableOfficialCatalog: true},
		}
		ctx := config.WithConfig(newInstallTestCtx(t), appCfg)
		err := runInstall(ctx, &InstallOptions{
			CliParams: settings.NewCliParams(),
			IOStreams: &terminal.IOStreams{Out: &bytes.Buffer{}, ErrOut: &bytes.Buffer{}},
			File:      solFile,
			CacheDir:  t.TempDir(),
		}, nil)
		require.Error(t, err)
		assert.Equal(t, exitcode.ConfigError, exitcode.GetCode(err))
	})

	t.Run("invalid signature policy exits ConfigError", func(t *testing.T) {
		appCfg := &config.Config{
			Settings: config.Settings{DisableOfficialCatalog: true},
			Plugins: config.PluginsConfig{
				Signatures: config.PluginSignaturesConfig{
					Mode: "invalid-mode",
				},
			},
		}
		ctx := config.WithConfig(newInstallTestCtx(t), appCfg)
		err := runInstall(ctx, &InstallOptions{
			CliParams: settings.NewCliParams(),
			IOStreams: &terminal.IOStreams{Out: &bytes.Buffer{}, ErrOut: &bytes.Buffer{}},
			CacheDir:  t.TempDir(),
			Kind:      "provider",
		}, []string{"hcl"})
		require.Error(t, err)
		assert.Equal(t, exitcode.ConfigError, exitcode.GetCode(err))
	})

	t.Run("unreachable catalog exits CatalogError with offline hint", func(t *testing.T) {
		unreachSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusServiceUnavailable)
		}))
		t.Cleanup(unreachSrv.Close)
		host := strings.TrimPrefix(unreachSrv.URL, "http://")

		appCfg := &config.Config{
			Settings: config.Settings{DisableOfficialCatalog: true},
			Catalogs: []config.CatalogConfig{
				{Name: "offline-cat", Type: config.CatalogTypeOCI, URL: "oci://" + host + "/plugins", Insecure: true},
			},
		}
		ctx := config.WithConfig(newInstallTestCtx(t), appCfg)
		err := runInstall(ctx, &InstallOptions{
			CliParams: settings.NewCliParams(),
			IOStreams: &terminal.IOStreams{Out: &bytes.Buffer{}, ErrOut: &bytes.Buffer{}},
			CacheDir:  t.TempDir(),
			NoCache:   true,
			Kind:      "provider",
		}, []string{"hcl"})
		require.Error(t, err)
		assert.Equal(t, exitcode.CatalogError, exitcode.GetCode(err))
		assert.Contains(t, err.Error(), "plugins install")
	})

	t.Run("permission denied on solution load exits PermissionDenied", func(t *testing.T) {
		wrapped := exitcode.WithCode(fmt.Errorf("reading solution: %w", fs.ErrPermission), exitcode.InvalidInput)
		got := reclassifyLoadError(wrapped)
		require.Error(t, got)
		assert.Equal(t, exitcode.PermissionDenied, exitcode.GetCode(got))
	})

	t.Run("malformed plugin version selector exits InvalidInput", func(t *testing.T) {
		appCfg := &config.Config{
			Settings: config.Settings{DisableOfficialCatalog: true},
		}
		ctx := config.WithConfig(newInstallTestCtx(t), appCfg)
		for _, badArg := range []string{"hcl@not-a-version", "hcl@", "@1.0.0"} {
			err := runInstall(ctx, &InstallOptions{
				CliParams: settings.NewCliParams(),
				IOStreams: &terminal.IOStreams{Out: &bytes.Buffer{}, ErrOut: &bytes.Buffer{}},
				CacheDir:  t.TempDir(),
				NoCache:   true,
				Kind:      "provider",
			}, []string{badArg})
			require.Error(t, err, "arg=%s", badArg)
			assert.Equal(t, exitcode.InvalidInput, exitcode.GetCode(err), "arg=%s", badArg)
		}
	})

	t.Run("malformed adjacent solution.lock exits InvalidInput", func(t *testing.T) {
		dir := t.TempDir()
		solFile := filepath.Join(dir, "solution.yaml")
		lockFile := filepath.Join(dir, bundler.DefaultLockFileName)
		solYAML := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: bad-lock-install
  version: 1.0.0
bundle:
  plugins:
    - name: hcl
      kind: provider
      version: "^1.0.0"
spec: {}
`
		require.NoError(t, os.WriteFile(solFile, []byte(solYAML), 0o600))
		require.NoError(t, os.WriteFile(lockFile, []byte("version: ["), 0o600))

		err := runInstall(newInstallTestCtx(t), &InstallOptions{
			CliParams: settings.NewCliParams(),
			IOStreams: &terminal.IOStreams{Out: &bytes.Buffer{}, ErrOut: &bytes.Buffer{}},
			File:      solFile,
			CacheDir:  t.TempDir(),
		}, nil)
		require.Error(t, err)
		assert.Equal(t, exitcode.InvalidInput, exitcode.GetCode(err))
	})
}

func TestResolveStandalonePlugins_SmartKindDetection(t *testing.T) {
	t.Parallel()

	// 1. Official auth-handler only ("entra") -> auth-handler without --kind.
	deps, err := plugin.ResolveStandalonePlugins(t.Context(), []string{"entra"}, "", "")
	require.NoError(t, err)
	require.Len(t, deps, 1)
	assert.Equal(t, solution.PluginKindAuthHandler, deps[0].Kind)
	assert.Equal(t, "entra", deps[0].Name)

	// 2. Official provider only ("exec") -> provider without --kind.
	deps, err = plugin.ResolveStandalonePlugins(t.Context(), []string{"exec@0.5.0"}, "", "")
	require.NoError(t, err)
	require.Len(t, deps, 1)
	assert.Equal(t, solution.PluginKindProvider, deps[0].Kind)
	assert.Equal(t, "0.5.0", deps[0].Version)

	// 3. Dual-kind ("github") unversioned -> returns both provider and auth-handler.
	deps, err = plugin.ResolveStandalonePlugins(t.Context(), []string{"github"}, "", "")
	require.NoError(t, err)
	require.Len(t, deps, 2)
	assert.Equal(t, solution.PluginKindProvider, deps[0].Kind)
	assert.Equal(t, solution.PluginKindAuthHandler, deps[1].Kind)

	// 4. Dual-kind ("github" and dual-registered "gcp") versioned without --kind -> InvalidInput error.
	dualCtx := official.WithRegistry(
		authofficial.WithRegistry(t.Context(), authofficial.NewRegistryFrom([]authofficial.AuthHandler{
			{Name: "github", DefaultVersion: "latest"},
			{Name: "gcp", DefaultVersion: "latest"},
		})),
		official.NewRegistryFrom([]official.Provider{
			{Name: "github", DefaultVersion: "latest"},
			{Name: "gcp", DefaultVersion: "latest"},
		}),
	)
	for _, args := range []struct {
		names   []string
		version string
	}{
		{[]string{"github@0.5.0"}, ""},
		{[]string{"github"}, ">=0.3.0"},
		{[]string{"gcp@0.2.0"}, ""},
	} {
		_, err = plugin.ResolveStandalonePlugins(dualCtx, args.names, "", args.version)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "--kind provider or --kind auth-handler")
	}

	// 5. DisableOfficialProviders -> dual-kind "github" resolves only auth-handler.
	provDisabledCtx := config.WithConfig(t.Context(), &config.Config{
		Settings: config.Settings{DisableOfficialProviders: true},
	})
	deps, err = plugin.ResolveStandalonePlugins(provDisabledCtx, []string{"github"}, "", "")
	require.NoError(t, err)
	require.Len(t, deps, 1)
	assert.Equal(t, solution.PluginKindAuthHandler, deps[0].Kind)

	// 6. DisableOfficialAuthHandlers -> dual-kind "github" resolves only provider.
	authDisabledCtx := config.WithConfig(t.Context(), &config.Config{
		Settings: config.Settings{DisableOfficialAuthHandlers: true},
	})
	deps, err = plugin.ResolveStandalonePlugins(authDisabledCtx, []string{"github"}, "", "")
	require.NoError(t, err)
	require.Len(t, deps, 1)
	assert.Equal(t, solution.PluginKindProvider, deps[0].Kind)

	// 7. Config-pinned auth handler ("pinned-vault" -> ref "vault-auth") resolves as auth-handler.
	pinCtx := config.WithConfig(t.Context(), &config.Config{
		Auth: config.GlobalAuthConfig{
			Handlers: map[string]config.HandlerConfig{
				"pinned-vault": {Plugin: &config.HandlerPluginConfig{Ref: "vault-auth", Version: "^1.0.0"}},
			},
		},
	})
	deps, err = plugin.ResolveStandalonePlugins(pinCtx, []string{"pinned-vault"}, "", "")
	require.NoError(t, err)
	require.Len(t, deps, 1)
	assert.Equal(t, solution.PluginKindAuthHandler, deps[0].Kind)
	assert.Equal(t, "vault-auth", deps[0].Name)
	assert.Equal(t, "^1.0.0", deps[0].Version)
}

func TestRunInstall_DualKindPartialCustomCatalogAndAuthProbeCache(t *testing.T) {
	xdgRoot := t.TempDir()
	t.Setenv("XDG_DATA_HOME", filepath.Join(xdgRoot, "data"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(xdgRoot, "cache"))

	const bin = "mycli"
	localCat, err := catalog.NewLocalCatalog(logr.Discard())
	require.NoError(t, err)
	plat := plugin.CurrentPlatform()

	// Store ONLY provider "github" (no auth-handler "github") and auth-handler "entra" in custom catalog.
	_, err = localCat.StoreMultiPlatform(context.Background(), catalog.Reference{
		Kind:    catalog.ArtifactKindProvider,
		Name:    "github",
		Version: semver.MustParse("0.5.0"),
	}, []catalog.PlatformBinary{{Platform: plat, Data: []byte("github-prov-bin")}}, nil, false)
	require.NoError(t, err)

	_, err = localCat.StoreMultiPlatform(context.Background(), catalog.Reference{
		Kind:    catalog.ArtifactKindAuthHandler,
		Name:    "entra",
		Version: semver.MustParse("0.4.0"),
	}, []catalog.PlatformBinary{{Platform: plat, Data: []byte("entra-auth-bin")}}, nil, false)
	require.NoError(t, err)

	var probedHandler string
	origProbe := probeInstalledAuthHandlerInfo
	probeInstalledAuthHandlerInfo = func(_ context.Context, _, handlerName string, _ ...plugin.ClientOption) (*plugin.AuthHandlerInfo, error) {
		probedHandler = handlerName
		return &plugin.AuthHandlerInfo{
			Name:         handlerName,
			DisplayName:  "Entra OAuth",
			Flows:        []authpkg.Flow{authpkg.FlowDeviceCode},
			Capabilities: []authpkg.Capability{authpkg.CapScopesOnLogin},
		}, nil
	}
	t.Cleanup(func() { probeInstalledAuthHandlerInfo = origProbe })

	appCfg := &config.Config{
		Settings: config.Settings{DisableOfficialCatalog: true},
		Catalogs: []config.CatalogConfig{{Name: "local", Type: config.CatalogTypeFilesystem}},
	}

	var outBuf, errBuf bytes.Buffer
	ioStreams := terminal.NewIOStreams(nil, &outBuf, &errBuf, false)
	cliParams := &settings.Run{BinaryName: bin, NoColor: true}
	w := writer.New(ioStreams, cliParams)
	lgr := logr.Discard()
	ctx := config.WithConfig(logger.WithLogger(writer.WithWriter(context.Background(), w), &lgr), appCfg)

	err = runInstall(ctx, &InstallOptions{
		CliParams: cliParams,
		IOStreams: ioStreams,
		Platform:  plat,
	}, []string{"github", "entra"})
	require.NoError(t, err)
	assert.Contains(t, outBuf.String(), "github@0.5.0 (provider")
	assert.Contains(t, outBuf.String(), "entra@0.4.0 (auth-handler")
	assert.Contains(t, outBuf.String(), "Installed 2 plugin(s).")
	assert.NotContains(t, outBuf.String(), "@ (")
	assert.Equal(t, "entra", probedHandler)

	info := authHandlerInfoCacheFor(bin).Get("entra")
	require.NotNil(t, info)
	assert.Equal(t, "Entra OAuth", info.DisplayName)
}

func TestRunInstall_DualBothAuthOnlyUnknownFallbackAndGuards(t *testing.T) {
	xdgRoot := t.TempDir()
	t.Setenv("XDG_DATA_HOME", filepath.Join(xdgRoot, "data"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(xdgRoot, "cache"))

	const bin = "mycli"
	localCat, err := catalog.NewLocalCatalog(logr.Discard())
	require.NoError(t, err)
	plat := plugin.CurrentPlatform()

	// Seed auth-only "github" (no provider "github"), third-party auth-handler "custom-sso",
	// and custom provider "custom-prov" across host and cross-platform targets.
	crossPlat := "linux/arm64"
	if plat == crossPlat {
		crossPlat = "darwin/amd64"
	}
	for _, item := range []struct {
		kind  catalog.ArtifactKind
		name  string
		ver   string
		plats []string
	}{
		{catalog.ArtifactKindAuthHandler, "github", "0.6.0", []string{plat}},
		{catalog.ArtifactKindAuthHandler, "custom-sso", "0.2.0", []string{plat}},
		{catalog.ArtifactKindProvider, "custom-prov", "1.1.0", []string{plat, crossPlat}},
		{catalog.ArtifactKindAuthHandler, "entra", "0.4.0", []string{crossPlat}},
	} {
		bins := make([]catalog.PlatformBinary, 0, len(item.plats))
		for _, p := range item.plats {
			bins = append(bins, catalog.PlatformBinary{Platform: p, Data: []byte("bin-" + item.name)})
		}
		_, storeErr := localCat.StoreMultiPlatform(context.Background(), catalog.Reference{
			Kind:    item.kind,
			Name:    item.name,
			Version: semver.MustParse(item.ver),
		}, bins, nil, true)
		require.NoError(t, storeErr)
	}

	origAuthProbe := probeInstalledAuthHandlerInfo
	probeInstalledAuthHandlerInfo = func(_ context.Context, _, handlerName string, _ ...plugin.ClientOption) (*plugin.AuthHandlerInfo, error) {
		return &plugin.AuthHandlerInfo{
			Name:        handlerName,
			DisplayName: "Handler " + handlerName,
			Flows:       []authpkg.Flow{authpkg.FlowDeviceCode},
		}, nil
	}
	t.Cleanup(func() { probeInstalledAuthHandlerInfo = origAuthProbe })

	origProvProbe := probeInstalledProviderDescriptor
	probeInstalledProviderDescriptor = func(_ context.Context, _, provName string) (*provider.Descriptor, error) {
		return &provider.Descriptor{
			Name:         provName,
			DisplayName:  "Provider " + provName,
			APIVersion:   "v1",
			Version:      semver.MustParse("1.1.0"),
			Category:     "custom",
			Capabilities: []provider.Capability{provider.CapabilityFrom},
		}, nil
	}
	t.Cleanup(func() { probeInstalledProviderDescriptor = origProvProbe })

	baseCfg := &config.Config{
		Settings: config.Settings{DisableOfficialCatalog: true},
		Catalogs: []config.CatalogConfig{{Name: "local", Type: config.CatalogTypeFilesystem}},
	}

	runWithCfg := func(cfg *config.Config, opts *InstallOptions, args ...string) (string, error) {
		var outBuf bytes.Buffer
		ioStreams := terminal.NewIOStreams(nil, &outBuf, &outBuf, false)
		cliParams := &settings.Run{BinaryName: bin, NoColor: true}
		opts.CliParams = cliParams
		opts.IOStreams = ioStreams
		lgr := logr.Discard()
		ctx := config.WithConfig(logger.WithLogger(writer.WithWriter(context.Background(), writer.New(ioStreams, cliParams)), &lgr), cfg)
		runErr := runInstall(ctx, opts, args)
		return outBuf.String(), runErr
	}

	// Seed an untouched binary-bound descriptor entry to prove targeted invalidation keeps it intact.
	untouchedBinPath, err := plugin.NewCache(settings.PluginCacheDirFor(bin)).Put("untouched-prov", "0.9.0", plat, []byte("untouched-bin"))
	require.NoError(t, err)
	descCache := descriptorCacheFor(bin)
	require.NoError(t, descCache.PutForBinary("untouched-prov", untouchedBinPath, provider.Descriptor{
		Name:         "untouched-prov",
		APIVersion:   "v1",
		Version:      semver.MustParse("0.9.0"),
		Capabilities: []provider.Capability{provider.CapabilityFrom},
	}))

	// 1. Dual-kind auth-only ("github") + unknown fallback auth-handler ("custom-sso") + unknown fallback provider ("custom-prov").
	out, err := runWithCfg(baseCfg, &InstallOptions{Platform: plat}, "github", "custom-sso", "custom-prov")
	require.NoError(t, err)
	assert.Contains(t, out, "github@0.6.0 (auth-handler")
	assert.Contains(t, out, "custom-sso@0.2.0 (auth-handler")
	assert.Contains(t, out, "custom-prov@1.1.0 (provider")
	assert.Contains(t, out, "Installed 3 plugin(s).")
	assert.NotContains(t, out, "@ (")
	assert.NotNil(t, descCache.Get("custom-prov"))
	assert.NotNil(t, descCache.Get("untouched-prov"), "targeted descriptor invalidation must preserve untouched providers")
	assert.NotNil(t, authHandlerInfoCacheFor(bin).Get("custom-sso"))

	// 2. Unknown fallback when third-party auth handlers are disabled returns ConfigError.
	disabledThirdPartyCfg := &config.Config{
		Settings: config.Settings{
			DisableOfficialCatalog:        true,
			DisableThirdPartyAuthHandlers: true,
		},
		Catalogs: []config.CatalogConfig{{Name: "local", Type: config.CatalogTypeFilesystem}},
	}
	_, err = runWithCfg(disabledThirdPartyCfg, &InstallOptions{Platform: plat}, "missing-third-party")
	require.Error(t, err)
	assert.Equal(t, exitcode.ConfigError, exitcode.GetCode(err))

	// 3. Unknown fallback when neither provider nor auth-handler exists in any catalog returns CatalogError.
	_, err = runWithCfg(baseCfg, &InstallOptions{Platform: plat}, "completely-missing")
	require.Error(t, err)
	assert.Equal(t, exitcode.CatalogError, exitcode.GetCode(err))

	// 4. Dual-kind when neither provider nor auth-handler exists in catalog returns CatalogError.
	dualMissingCtx := official.WithRegistry(
		authofficial.WithRegistry(context.Background(), authofficial.NewRegistryFrom([]authofficial.AuthHandler{
			{Name: "gcp", DefaultVersion: "latest"},
		})),
		official.NewRegistryFrom([]official.Provider{
			{Name: "gcp", DefaultVersion: "latest"},
		}),
	)
	var dualBuf bytes.Buffer
	dualStreams := terminal.NewIOStreams(nil, &dualBuf, &dualBuf, false)
	dualParams := &settings.Run{BinaryName: bin, NoColor: true}
	lgr := logr.Discard()
	dualRunCtx := config.WithConfig(logger.WithLogger(writer.WithWriter(dualMissingCtx, writer.New(dualStreams, dualParams)), &lgr), baseCfg)
	err = runInstall(dualRunCtx, &InstallOptions{CliParams: dualParams, IOStreams: dualStreams, Platform: plat}, []string{"gcp"})
	require.Error(t, err)
	assert.Equal(t, exitcode.CatalogError, exitcode.GetCode(err))

	// 5. Cross-platform install invalidates metadata caches without executing host probe.
	require.NoError(t, authHandlerInfoCacheFor(bin).Put("entra", plugin.AuthHandlerInfo{Name: "entra", Flows: []authpkg.Flow{authpkg.FlowDeviceCode}}))
	_, err = runWithCfg(baseCfg, &InstallOptions{Platform: crossPlat}, "entra")
	require.NoError(t, err)
	assert.Nil(t, authHandlerInfoCacheFor(bin).Get("entra"), "cross-platform install must invalidate stale host auth-handler metadata")

	// 5b. Multi-plugin install that refreshes the first plugin (--no-cache) and fails on a later plugin
	// still invalidates stale metadata for the mutated first plugin immediately.
	require.NoError(t, authHandlerInfoCacheFor(bin).Put("custom-sso", plugin.AuthHandlerInfo{Name: "custom-sso", Flows: []authpkg.Flow{authpkg.FlowDeviceCode}}))
	_, err = runWithCfg(baseCfg, &InstallOptions{Platform: plat, NoCache: true}, "custom-sso", "completely-missing")
	require.Error(t, err)
	assert.Nil(t, authHandlerInfoCacheFor(bin).Get("custom-sso"), "stale metadata must be invalidated when earlier fetch succeeds before later failure")

	// 6. Invalid --platform, standalone path traversal, and solution.yaml path traversal are rejected.
	_, err = runWithCfg(baseCfg, &InstallOptions{Platform: "../evil"}, "entra")
	require.Error(t, err)
	assert.Equal(t, exitcode.InvalidInput, exitcode.GetCode(err))

	for _, bad := range []string{"../pwn", "auth-handler-", "exec@../1.0.0"} {
		_, err = runWithCfg(baseCfg, &InstallOptions{Platform: plat}, bad)
		require.Error(t, err, "arg=%q", bad)
		assert.Equal(t, exitcode.InvalidInput, exitcode.GetCode(err))
	}

	badSolPath := filepath.Join(t.TempDir(), "solution.yaml")
	require.NoError(t, os.WriteFile(badSolPath, []byte("apiVersion: scafctl.io/v1\nkind: Solution\nmetadata:\n  name: bad\n  version: 0.1.0\nbundle:\n  plugins:\n    - name: ../../../pwn\n      kind: provider\n      version: 1.0.0\n"), 0o600))
	_, err = runWithCfg(baseCfg, &InstallOptions{File: badSolPath})
	require.Error(t, err)
	assert.Equal(t, exitcode.InvalidInput, exitcode.GetCode(err))
}

func TestRunInstall_VerifiesCatalogBackedCacheHitBeforeProbing(t *testing.T) {
	xdgRoot := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", filepath.Join(xdgRoot, "cache"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(xdgRoot, "data"))

	const bin = "testcli"
	appCfg := &config.Config{
		Settings: config.Settings{DisableOfficialCatalog: true},
		Catalogs: []config.CatalogConfig{
			{
				Name: "corp-remote",
				Type: config.CatalogTypeOCI,
				URL:  "oci://127.0.0.1:1/scafctl",
			},
		},
		Auth: config.GlobalAuthConfig{
			Handlers: map[string]config.HandlerConfig{
				"corp-vault": {
					Plugin: &config.HandlerPluginConfig{Ref: "vault-auth", Version: "^1.0.0"},
				},
			},
		},
	}

	remoteHash := catalogindex.FromConfig(appCfg).All()[0].RegistryHash()
	pCache := plugin.NewCache(settings.PluginCacheDirFor(bin))
	_, err := pCache.Put(
		plugin.PluginCacheKey("vault-auth", solution.PluginKindAuthHandler),
		"1.0.0",
		plugin.CurrentPlatform(),
		[]byte("unverified-cached-vault-binary"),
		plugin.WithRegistryHash(remoteHash),
	)
	require.NoError(t, err)

	probeCalled := false
	origProbe := probeInstalledAuthHandlerInfo
	probeInstalledAuthHandlerInfo = func(_ context.Context, _, _ string, _ ...plugin.ClientOption) (*plugin.AuthHandlerInfo, error) {
		probeCalled = true
		return nil, nil
	}
	t.Cleanup(func() { probeInstalledAuthHandlerInfo = origProbe })

	var buf bytes.Buffer
	ioStreams := terminal.NewIOStreams(nil, &buf, &buf, false)
	cliParams := &settings.Run{BinaryName: bin, NoColor: true}
	ctx := config.WithConfig(writer.WithWriter(context.Background(), writer.New(ioStreams, cliParams)), appCfg)

	execErr := runInstall(ctx, &InstallOptions{CliParams: cliParams, IOStreams: ioStreams}, []string{"corp-vault"})
	require.Error(t, execErr)
	assert.False(t, probeCalled, "unverified catalog-backed cache hit must never be executed by metadata probe")
}

func TestCommandInstall_ValidArgsFunction(t *testing.T) {
	t.Parallel()

	cliParams := settings.NewCliParams()
	ioStreams, _, _ := terminal.NewTestIOStreams()
	cmd := CommandInstall(cliParams, ioStreams, "scafctl")
	cmd.SetContext(t.Context())

	completions, directive := cmd.ValidArgsFunction(cmd, nil, "")
	assert.Equal(t, cobra.ShellCompDirectiveNoFileComp, directive)
	assert.Contains(t, completions, "entra")
	assert.Contains(t, completions, "hcl")
	assert.Contains(t, completions, "github")

	require.NoError(t, cmd.Flags().Set("kind", "auth-handler"))
	authOnly, _ := cmd.ValidArgsFunction(cmd, nil, "")
	assert.Contains(t, authOnly, "entra")
	assert.NotContains(t, authOnly, "hcl")
}

func TestRunInstall_MultiHandlerSharedArtifact_DoesNotCopySiblingMetadata(t *testing.T) {
	xdgRoot := t.TempDir()
	t.Setenv("XDG_DATA_HOME", filepath.Join(xdgRoot, "data"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(xdgRoot, "cache"))

	const bin = "mycli"
	localCat, err := catalog.NewLocalCatalog(logr.Discard())
	require.NoError(t, err)
	plat := plugin.CurrentPlatform()

	_, err = localCat.StoreMultiPlatform(context.Background(), catalog.Reference{
		Kind:    catalog.ArtifactKindAuthHandler,
		Name:    "multi-sso",
		Version: semver.MustParse("1.0.0"),
	}, []catalog.PlatformBinary{{Platform: plat, Data: []byte("multi-sso-bin")}}, nil, false)
	require.NoError(t, err)

	origProbe := probeInstalledAuthHandlerInfo
	probeInstalledAuthHandlerInfo = func(_ context.Context, _, handlerName string, _ ...plugin.ClientOption) (*plugin.AuthHandlerInfo, error) {
		switch handlerName {
		case "alpha-sso":
			return &plugin.AuthHandlerInfo{
				Name:         "alpha-sso",
				DisplayName:  "Alpha Interactive SSO",
				Flows:        []authpkg.Flow{authpkg.FlowDeviceCode},
				Capabilities: []authpkg.Capability{authpkg.CapScopesOnLogin},
			}, nil
		case "beta-sso":
			return &plugin.AuthHandlerInfo{
				Name:         "beta-sso",
				DisplayName:  "Beta Machine SSO",
				Flows:        []authpkg.Flow{authpkg.FlowServicePrincipal},
				Capabilities: []authpkg.Capability{authpkg.CapTenantID},
			}, nil
		default:
			return nil, fmt.Errorf("handler %q not exported by binary", handlerName)
		}
	}
	t.Cleanup(func() { probeInstalledAuthHandlerInfo = origProbe })

	infoCache := authHandlerInfoCacheFor(bin)
	require.NoError(t, infoCache.Put("missing-sso", plugin.AuthHandlerInfo{
		Name:  "missing-sso",
		Flows: []authpkg.Flow{authpkg.FlowDeviceCode},
	}))

	appCfg := &config.Config{
		Settings: config.Settings{DisableOfficialCatalog: true},
		Catalogs: []config.CatalogConfig{{Name: "local", Type: config.CatalogTypeFilesystem}},
		Auth: config.GlobalAuthConfig{
			Handlers: map[string]config.HandlerConfig{
				"alpha-sso":   {Plugin: &config.HandlerPluginConfig{Ref: "multi-sso", Version: "^1.0.0"}},
				"beta-sso":    {Plugin: &config.HandlerPluginConfig{Ref: "multi-sso", Version: "^1.0.0"}},
				"missing-sso": {Plugin: &config.HandlerPluginConfig{Ref: "multi-sso", Version: "^1.0.0"}},
			},
		},
	}

	var outBuf, errBuf bytes.Buffer
	ioStreams := terminal.NewIOStreams(nil, &outBuf, &errBuf, false)
	cliParams := &settings.Run{BinaryName: bin, NoColor: true}
	w := writer.New(ioStreams, cliParams)
	lgr := logr.Discard()
	ctx := config.WithConfig(logger.WithLogger(writer.WithWriter(context.Background(), w), &lgr), appCfg)

	require.NoError(t, runInstall(ctx, &InstallOptions{
		CliParams: cliParams,
		IOStreams: ioStreams,
		Platform:  plat,
	}, []string{"alpha-sso"}))

	alphaInfo := infoCache.Get("alpha-sso")
	require.NotNil(t, alphaInfo)
	assert.Equal(t, []authpkg.Flow{authpkg.FlowDeviceCode}, alphaInfo.Flows)

	betaInfo := infoCache.Get("beta-sso")
	require.NotNil(t, betaInfo)
	assert.Equal(t, []authpkg.Flow{authpkg.FlowServicePrincipal}, betaInfo.Flows, "sibling handler must not inherit alpha-sso's flows")
	assert.Equal(t, "Beta Machine SSO", betaInfo.DisplayName)

	assert.Nil(t, infoCache.Get("missing-sso"), "sibling handler failing probe must be invalidated rather than inheriting alpha-sso metadata")
}

func TestRunInstall_OfficialFlagAndBuiltinSkipping(t *testing.T) {
	t.Run("official dry-run JSON includes official providers and auth handlers", func(t *testing.T) {
		var outBuf, errBuf bytes.Buffer
		ioStreams := terminal.NewIOStreams(nil, &outBuf, &errBuf, false)
		cliParams := settings.NewCliParams()
		ctx := newInstallTestCtx(t)

		opts := &InstallOptions{
			CliParams: cliParams,
			IOStreams: ioStreams,
			Official:  true,
			DryRun:    true,
			KvxOutputFlags: flags.KvxOutputFlags{
				Output:         "json",
				FormatExplicit: true,
			},
		}
		require.NoError(t, runInstall(ctx, opts, nil))

		var env InstallResult
		require.NoError(t, json.Unmarshal(outBuf.Bytes(), &env))
		assert.True(t, env.DryRun)
		wantAll := len(official.DefaultProviders()) + len(authofficial.DefaultAuthHandlers())
		assert.Equal(t, wantAll, env.Count)
		assert.Len(t, env.Plugins, wantAll)
	})

	t.Run("official kind filter and mutual exclusivity", func(t *testing.T) {
		var outBuf, errBuf bytes.Buffer
		ioStreams := terminal.NewIOStreams(nil, &outBuf, &errBuf, false)
		cliParams := settings.NewCliParams()
		ctx := newInstallTestCtx(t)

		opts := &InstallOptions{
			CliParams: cliParams,
			IOStreams: ioStreams,
			Official:  true,
			Kind:      "provider",
			DryRun:    true,
			KvxOutputFlags: flags.KvxOutputFlags{
				Output:         "json",
				FormatExplicit: true,
			},
		}
		require.NoError(t, runInstall(ctx, opts, nil))
		var env InstallResult
		require.NoError(t, json.Unmarshal(outBuf.Bytes(), &env))
		assert.Equal(t, len(official.DefaultProviders()), env.Count)

		// Positional args + --official fails with InvalidInput.
		err := runInstall(ctx, &InstallOptions{CliParams: cliParams, IOStreams: ioStreams, Official: true}, []string{"hcl"})
		require.Error(t, err)
		assert.Equal(t, exitcode.InvalidInput, exitcode.GetCode(err))

		// --file + --official fails with InvalidInput.
		err = runInstall(ctx, &InstallOptions{CliParams: cliParams, IOStreams: ioStreams, Official: true, File: "solution.yaml"}, nil)
		require.Error(t, err)
		assert.Equal(t, exitcode.InvalidInput, exitcode.GetCode(err))
	})

	t.Run("standalone and solution modes skip built-in providers cleanly", func(t *testing.T) {
		var outBuf, errBuf bytes.Buffer
		ioStreams := terminal.NewIOStreams(nil, &outBuf, &errBuf, false)
		cliParams := settings.NewCliParams()
		w := writer.New(ioStreams, cliParams)
		lgr := logr.Discard()
		ctx := logger.WithLogger(writer.WithWriter(context.Background(), w), &lgr)

		opts := &InstallOptions{
			CliParams: cliParams,
			IOStreams: ioStreams,
			DryRun:    true,
			KvxOutputFlags: flags.KvxOutputFlags{
				Output:         "json",
				FormatExplicit: true,
			},
		}
		require.NoError(t, runInstall(ctx, opts, []string{"env", "metadata"}))
		var envRes InstallResult
		require.NoError(t, json.Unmarshal(outBuf.Bytes(), &envRes))
		assert.Equal(t, 0, envRes.Count)
		assert.Empty(t, envRes.Plugins)

		// Solution declaring only newly built-in providers installs 0 plugins without error.
		solPath := filepath.Join(t.TempDir(), "solution.yaml")
		require.NoError(t, os.WriteFile(solPath, []byte(`apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: legacy-local
  version: 1.0.0
bundle:
  plugins:
    - name: env
      kind: provider
      version: latest
    - name: directory
      kind: provider
      version: latest
spec: {}
`), 0o600))
		outBuf.Reset()
		require.NoError(t, runInstall(ctx, &InstallOptions{
			CliParams: cliParams,
			IOStreams: ioStreams,
			File:      solPath,
			KvxOutputFlags: flags.KvxOutputFlags{
				Output:         "json",
				FormatExplicit: true,
			},
		}, nil))
		require.NoError(t, json.Unmarshal(outBuf.Bytes(), &envRes))
		assert.Equal(t, 0, envRes.Count)
	})

	t.Run("official installs with --if-missing and honors embedder mycli customization", func(t *testing.T) {
		xdgRoot := t.TempDir()
		t.Setenv("XDG_DATA_HOME", filepath.Join(xdgRoot, "data"))
		t.Setenv("XDG_CACHE_HOME", filepath.Join(xdgRoot, "cache"))

		localCat, err := catalog.NewLocalCatalog(logr.Discard())
		require.NoError(t, err)
		plat := plugin.CurrentPlatform()
		_, err = localCat.StoreMultiPlatform(context.Background(), catalog.Reference{
			Kind:    catalog.ArtifactKindProvider,
			Name:    "my-ext-prov",
			Version: semver.MustParse("1.2.3"),
		}, []catalog.PlatformBinary{{Platform: plat, Data: []byte("prov-bin")}}, nil, false)
		require.NoError(t, err)
		_, err = localCat.StoreMultiPlatform(context.Background(), catalog.Reference{
			Kind:    catalog.ArtifactKindAuthHandler,
			Name:    "my-ext-auth",
			Version: semver.MustParse("0.9.0"),
		}, []catalog.PlatformBinary{{Platform: plat, Data: []byte("auth-bin")}}, nil, false)
		require.NoError(t, err)

		var outBuf, errBuf bytes.Buffer
		ioStreams := terminal.NewIOStreams(nil, &outBuf, &errBuf, false)
		cliParams := &settings.Run{BinaryName: "mycli", NoColor: true}
		w := writer.New(ioStreams, cliParams)
		lgr := logr.Discard()

		embedCtx := official.WithRegistry(
			authofficial.WithRegistry(context.Background(), authofficial.NewRegistryFrom([]authofficial.AuthHandler{
				{Name: "my-ext-auth", DefaultVersion: "latest"},
			})),
			official.NewRegistryFrom([]official.Provider{
				{Name: "my-ext-prov", DefaultVersion: "latest"},
			}),
		)
		appCfg := &config.Config{
			Settings: config.Settings{DisableOfficialCatalog: true},
			Catalogs: []config.CatalogConfig{{Name: "local", Type: config.CatalogTypeFilesystem}},
		}
		embedCtx = config.WithConfig(logger.WithLogger(writer.WithWriter(embedCtx, w), &lgr), appCfg)

		// Help text uses embedder binary name cleanly.
		cmd := CommandInstall(cliParams, ioStreams, "mycli")
		assert.NotContains(t, cmd.Long, "scafctl ")
		assert.Contains(t, cmd.Long, "mycli plugins install --official")

		// Install all official embedder plugins.
		require.NoError(t, runInstall(embedCtx, &InstallOptions{
			CliParams: cliParams,
			IOStreams: ioStreams,
			Official:  true,
			IfMissing: true,
			KvxOutputFlags: flags.KvxOutputFlags{
				Output:         "json",
				FormatExplicit: true,
			},
		}, nil))

		var res InstallResult
		require.NoError(t, json.Unmarshal(outBuf.Bytes(), &res))
		assert.Equal(t, 2, res.Count)
		assert.Equal(t, "my-ext-prov", res.Plugins[0].Name)
		assert.Equal(t, "my-ext-auth", res.Plugins[1].Name)
		assert.Contains(t, res.Plugins[0].Path, "mycli")
	})

	t.Run("official preserves ConfigError exit code when official plugins are disabled", func(t *testing.T) {
		var outBuf, errBuf bytes.Buffer
		ioStreams := terminal.NewIOStreams(nil, &outBuf, &errBuf, false)
		cliParams := settings.NewCliParams()
		w := writer.New(ioStreams, cliParams)
		lgr := logr.Discard()

		cfgCtx := config.WithConfig(
			logger.WithLogger(writer.WithWriter(context.Background(), w), &lgr),
			&config.Config{
				Settings: config.Settings{
					DisableOfficialProviders:    true,
					DisableOfficialAuthHandlers: true,
				},
			},
		)

		err := runInstall(cfgCtx, &InstallOptions{
			CliParams: cliParams,
			IOStreams: ioStreams,
			Official:  true,
		}, nil)
		require.Error(t, err)
		assert.Equal(t, exitcode.ConfigError, exitcode.GetCode(err))
	})
}

func TestRunInstall_ActionsYAMLAndParentLock(t *testing.T) {
	const pluginActionsYAML = `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: repo-tasks
  version: 1.0.0
bundle:
  plugins:
    - name: custom-ext
      kind: provider
      version: "^1.0.0"
spec: {}
`

	t.Run("walks parent directory to actions.yaml and checks adjacent solution.lock", func(t *testing.T) {
		rawRoot := t.TempDir()
		rootDir, err := filepath.EvalSymlinks(rawRoot)
		require.NoError(t, err)
		require.NoError(t, os.MkdirAll(filepath.Join(rootDir, ".git"), 0o750))
		subDir := filepath.Join(rootDir, "pkg", "sub")
		require.NoError(t, os.MkdirAll(subDir, 0o750))
		require.NoError(t, os.WriteFile(filepath.Join(rootDir, "actions.yaml"), []byte(pluginActionsYAML), 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(rootDir, bundler.DefaultLockFileName), []byte("version: [\n"), 0o600))

		t.Chdir(subDir)
		var outBuf, errBuf bytes.Buffer
		ioStreams := terminal.NewIOStreams(nil, &outBuf, &errBuf, false)
		cliParams := &settings.Run{NoColor: true}
		lgr := logr.Discard()
		ctx := logger.WithLogger(writer.WithWriter(context.Background(), writer.New(ioStreams, cliParams)), &lgr)

		// Corrupt lock next to parent actions.yaml fails.
		err = runInstall(ctx, &InstallOptions{
			CliParams: cliParams,
			IOStreams: ioStreams,
			DryRun:    true,
		}, nil)
		require.Error(t, err)
		assert.Contains(t, errBuf.String(), "Using ../../actions.yaml")
		assert.Contains(t, errBuf.String(), "failed to load lock file")

		// Valid lock next to parent actions.yaml succeeds in dry-run.
		require.NoError(t, bundler.WriteLockFile(filepath.Join(rootDir, bundler.DefaultLockFileName), &bundler.LockFile{
			Version: bundler.LockFileVersion,
			Plugins: []bundler.LockPlugin{{
				Name:       "custom-ext",
				Kind:       "provider",
				Version:    "1.2.0",
				Constraint: "^1.0.0",
			}},
		}))
		outBuf.Reset()
		errBuf.Reset()
		require.NoError(t, runInstall(ctx, &InstallOptions{
			CliParams: cliParams,
			IOStreams: ioStreams,
			DryRun:    true,
		}, nil))
		assert.Contains(t, errBuf.String(), "Using ../../actions.yaml")
		assert.Contains(t, outBuf.String(), "custom-ext")
	})

	t.Run("skipped unrelated actions.yaml returns FileNotFound naming skipped file", func(t *testing.T) {
		dir := t.TempDir()
		foreign := "apiVersion: example.io/v1\nkind: Pipeline\nspec:\n  steps: []\n"
		require.NoError(t, os.WriteFile(filepath.Join(dir, "actions.yaml"), []byte(foreign), 0o600))

		var outBuf, errBuf bytes.Buffer
		ioStreams := terminal.NewIOStreams(nil, &outBuf, &errBuf, false)
		cliParams := &settings.Run{NoColor: true}
		lgr := logr.Discard()
		ctx := provider.WithWorkingDirectory(
			logger.WithLogger(writer.WithWriter(context.Background(), writer.New(ioStreams, cliParams)), &lgr),
			dir,
		)

		err := runInstall(ctx, &InstallOptions{
			CliParams: cliParams,
			IOStreams: ioStreams,
		}, nil)
		require.Error(t, err)
		assert.Equal(t, exitcode.FileNotFound, exitcode.GetCode(err))
		assert.Contains(t, errBuf.String(), "skipped actions.yaml (not a scafctl file)")
	})
}
