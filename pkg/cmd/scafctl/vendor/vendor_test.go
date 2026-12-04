// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package vendor

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Masterminds/semver/v3"
	"github.com/go-logr/logr"
	"github.com/oakwood-commons/scafctl/pkg/catalog"
	"github.com/oakwood-commons/scafctl/pkg/catalog/catalogindex"
	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/solution/bundler"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCommandVendor(t *testing.T) {
	cliParams := settings.NewCliParams()
	ioStreams, _, _ := terminal.NewTestIOStreams()
	cmd := CommandVendor(cliParams, ioStreams, "scafctl")
	require.NotNil(t, cmd)
	assert.Equal(t, "vendor", cmd.Use)
	assert.NotEmpty(t, cmd.Short)
	assert.True(t, cmd.SilenceUsage)
	assert.NotNil(t, cmd.RunE, "parent vendor command needs a help-only RunE so NoArgs rejects unknown subcommands")
	subCmds := cmd.Commands()
	require.Len(t, subCmds, 1, "should have 1 subcommand: update")
	assert.Equal(t, "update", subCmds[0].Name())
}

func TestCommandUpdate(t *testing.T) {
	cliParams := settings.NewCliParams()
	ioStreams, _, _ := terminal.NewTestIOStreams()
	cmd := CommandUpdate(cliParams, ioStreams, "scafctl/vendor")
	require.NotNil(t, cmd)
	assert.Equal(t, "update", cmd.Use)
	assert.NotEmpty(t, cmd.Short)
	assert.NotNil(t, cmd.RunE)
}

func TestCommandUpdate_EmbedderBinaryName(t *testing.T) {
	t.Parallel()
	cliParams := settings.NewCliParams()
	cliParams.BinaryName = "mycli"
	ioStreams, _, _ := terminal.NewTestIOStreams()
	cmd := CommandUpdate(cliParams, ioStreams, "mycli/vendor")
	assert.Contains(t, cmd.Long, "mycli lock update")
	assert.NotContains(t, cmd.Long, "scafctl lock update")
}

func TestCommandUpdate_Flags(t *testing.T) {
	cliParams := settings.NewCliParams()
	ioStreams, _, _ := terminal.NewTestIOStreams()
	cmd := CommandUpdate(cliParams, ioStreams, "scafctl/vendor")
	tests := []struct {
		name     string
		flagName string
		defVal   string
	}{
		{"dependency", "dependency", "[]"},
		{"dry-run", "dry-run", "false"},
		{"lock-only", "lock-only", "false"},
		{"pre-release", "pre-release", "false"},
		{"output", "output", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := cmd.Flags().Lookup(tt.flagName)
			require.NotNil(t, f, "flag %q should exist", tt.flagName)
			assert.Equal(t, tt.defVal, f.DefValue, "flag %q default value", tt.flagName)
		})
	}
}

func TestCommandUpdate_FileFlag(t *testing.T) {
	cliParams := settings.NewCliParams()
	ioStreams, _, _ := terminal.NewTestIOStreams()
	cmd := CommandUpdate(cliParams, ioStreams, "scafctl/vendor")

	f := cmd.Flags().Lookup("file")
	require.NotNil(t, f, "file flag should exist")
	assert.Equal(t, "f", f.Shorthand)
	assert.Equal(t, "", f.DefValue)

	outFlag := cmd.Flags().Lookup("output")
	require.NotNil(t, outFlag)
	assert.Equal(t, "o", outFlag.Shorthand)
}

func TestCommandUpdate_RejectsPositionalArgs(t *testing.T) {
	cliParams := settings.NewCliParams()
	ioStreams, _, _ := terminal.NewTestIOStreams()
	cmd := CommandUpdate(cliParams, ioStreams, "scafctl/vendor")
	cmd.SetArgs([]string{"solution.yaml"})

	err := cmd.Execute()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "unknown command")
}

func TestCommandUpdate_FileNotFound(t *testing.T) {
	t.Parallel()
	cliParams := settings.NewCliParams()
	ioStreams, _, _ := terminal.NewTestIOStreams()
	cmd := CommandUpdate(cliParams, ioStreams, "scafctl/vendor")
	cmd.SetArgs([]string{"-f", "/nonexistent/solution.yaml"})
	cmd.SetContext(writer.WithWriter(context.Background(), writer.New(ioStreams, cliParams)))

	err := cmd.Execute()
	require.Error(t, err)
}

func TestCommandUpdate_InvalidYAML(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()

	solPath := dir + "/solution.yaml"
	require.NoError(t, writeTestFile(solPath, "not: valid: solution: yaml: ["))

	cliParams := settings.NewCliParams()
	ioStreams, _, _ := terminal.NewTestIOStreams()
	cmd := CommandUpdate(cliParams, ioStreams, "scafctl/vendor")
	cmd.SetArgs([]string{"-f", solPath})
	cmd.SetContext(writer.WithWriter(context.Background(), writer.New(ioStreams, cliParams)))

	err := cmd.Execute()
	require.Error(t, err)
}

func TestCommandUpdate_ValidSolutionNoLock_PackageSolutionHint(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	solPath := filepath.Join(dir, "solution.yaml")
	require.NoError(t, writeTestFile(solPath, minimalSolutionYAML))

	cliParams := settings.NewCliParams()
	cliParams.BinaryName = "mycli"
	ioStreams, _, errOut := terminal.NewTestIOStreams()
	ctx := writer.WithWriter(context.Background(), writer.New(ioStreams, cliParams))
	opts := &UpdateOptions{
		SolutionPath: solPath,
		CliParams:    cliParams,
		IOStreams:    ioStreams,
	}

	err := runVendorUpdateWithResolver(ctx, opts, newTestResolver())
	require.Error(t, err)
	assert.Contains(t, errOut.String(), "run 'mycli package solution' first")
	assert.NotContains(t, errOut.String(), "build solution")
}

// writeTestFile is a helper that writes content to a file path.
func writeTestFile(path, content string) error {
	return os.WriteFile(path, []byte(content), 0o600)
}

func TestCommandUpdate_AutoDiscover(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name         string
		withSolution bool
		wantReadErr  bool
	}{
		{name: "discovered solution is read", withSolution: true},
		{name: "nothing discovered falls back to the default path", wantReadErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			if tt.withSolution {
				require.NoError(t, writeTestFile(filepath.Join(dir, "solution.yaml"), minimalSolutionYAML))
			}

			cliParams := settings.NewCliParams()
			ioStreams, _, errOut := terminal.NewTestIOStreams()
			cmd := CommandUpdate(cliParams, ioStreams, "scafctl/vendor")
			cmd.SetArgs([]string{})
			ctx := writer.WithWriter(context.Background(), writer.New(ioStreams, cliParams))
			cmd.SetContext(provider.WithWorkingDirectory(ctx, dir))

			_ = cmd.Execute()
			if tt.wantReadErr {
				assert.Contains(t, errOut.String(), "failed to read solution file")
				assert.Contains(t, errOut.String(), defaultSolutionPath)
				return
			}
			assert.NotContains(t, errOut.String(), "failed to read solution file")
			assert.NotContains(t, errOut.String(), "failed to parse solution")
		})
	}
}

// --- resolver and helpers for runVendorUpdateWithResolver / runVendorUpdateWithDeps tests ---

const (
	testCatalogName      = "acme"
	testCatalogCanonical = "ghcr.io/acme"
)

// childDoc is the stored document of a published child solution.
func childDoc(name, version string) string {
	return fmt.Sprintf("apiVersion: scafctl.io/v1\nkind: Solution\nmetadata:\n  name: %s\n  version: %s\nspec: {}\n", name, version)
}

// childArtifact is a child solution published to the test remote catalog.
func childArtifact(name, version, digest string) bundler.MockSolution {
	return bundler.MockSolution{
		Name:      name,
		Version:   version,
		Digest:    digest,
		Catalog:   testCatalogName,
		Canonical: testCatalogCanonical,
		Content:   []byte(childDoc(name, version)),
	}
}

// newTestResolver serves artifacts from the test remote catalog.
func newTestResolver(artifacts ...bundler.MockSolution) *bundler.MockSolutionResolver {
	return &bundler.MockSolutionResolver{
		Artifacts: artifacts,
		Remotes:   map[string]bundler.MockRemote{testCatalogCanonical: {ID: testCatalogCanonical, Catalog: testCatalogName}},
	}
}

// vendorDir is the directory a registry child is vendored into.
func vendorDir(name, version string) string {
	return bundler.VendorDirName + "/" + name + "@" + version + "/"
}

// lockedChild is the lock entry of a short-name child resolved from the test
// remote catalog.
func lockedChild(name, constraint, version, digest string) bundler.LockSolution {
	return bundler.LockSolution{
		Name:              name,
		Constraint:        constraint,
		Version:           version,
		Digest:            digest,
		ResolvedFrom:      testCatalogName,
		ResolvedCanonical: testCatalogCanonical,
		VendoredAt:        vendorDir(name, version),
	}
}

type fakePluginSource struct {
	name    string
	version string
	digest  string
}

func (f *fakePluginSource) Name() string { return f.name }

func (f *fakePluginSource) FetchByPlatform(_ context.Context, _ catalog.Reference, _ string) ([]byte, catalog.ArtifactInfo, error) {
	return nil, catalog.ArtifactInfo{}, fmt.Errorf("unexpected binary download")
}

func (f *fakePluginSource) ListPlatforms(_ context.Context, _ catalog.Reference) ([]string, error) {
	return []string{"linux/amd64", "darwin/arm64"}, nil
}

func (f *fakePluginSource) ResolveContentDigest(_ context.Context, ref catalog.Reference, _, _ string) (catalog.ContentDigestInfo, error) {
	return catalog.ContentDigestInfo{
		ArtifactInfo: catalog.ArtifactInfo{
			Reference: catalog.Reference{Kind: ref.Kind, Name: ref.Name, Version: semver.MustParse(f.version)},
			Catalog:   f.name,
			Canonical: "ghcr.io/acme",
		},
		ContentDigest: f.digest,
	}, nil
}

func (f *fakePluginSource) Find(_ context.Context, q catalog.ArtifactQuery) (catalog.ArtifactInfo, error) {
	return catalog.ArtifactInfo{
		Reference: catalog.Reference{Kind: q.Kind, Name: q.Name, Version: semver.MustParse(f.version)},
		Catalog:   f.name,
		Canonical: "ghcr.io/acme",
	}, nil
}

const minimalSolutionYAML = `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: test-solution
  version: 1.0.0
spec: {}
`

const depASolutionYAML = `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: test-solution
  version: 1.0.0
bundle:
  solutions:
    - name: dep-a
      version: ^1.0.0
spec:
  resolvers:
    child:
      resolve:
        with:
          - provider: solution
            inputs:
              source: dep-a
`

const depABSolutionYAML = `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: test-solution
  version: 1.0.0
bundle:
  solutions:
    - name: dep-a
      version: ^1.0.0
    - name: dep-b
      version: ^2.0.0
spec:
  resolvers:
    childA:
      resolve:
        with:
          - provider: solution
            inputs:
              source: dep-a
    childB:
      resolve:
        with:
          - provider: solution
            inputs:
              source: dep-b
`

func makeTestCtx(t *testing.T) context.Context {
	t.Helper()
	ctx, _ := makeTestCtxWithOutput(t)
	return ctx
}

// makeTestCtxWithOutput returns a context whose writer records stdout.
func makeTestCtxWithOutput(t *testing.T) (context.Context, *bytes.Buffer) {
	t.Helper()
	cliParams := settings.NewCliParams()
	ioStreams, out, _ := terminal.NewTestIOStreams()
	return writer.WithWriter(context.Background(), writer.New(ioStreams, cliParams)), out
}

func makeTestOpts(solPath string) *UpdateOptions {
	ioStreams, _, _ := terminal.NewTestIOStreams()
	return &UpdateOptions{
		SolutionPath: solPath,
		CliParams:    settings.NewCliParams(),
		IOStreams:    ioStreams,
	}
}

func writeTestLockFile(t *testing.T, dir string, lf *bundler.LockFile) {
	t.Helper()
	require.NoError(t, bundler.WriteLockFile(filepath.Join(dir, bundler.DefaultLockFileName), lf))
}

// --- runVendorUpdateWithResolver tests ---

func TestRunVendorUpdateWithResolver_FileNotFound(t *testing.T) {
	t.Parallel()
	ctx := makeTestCtx(t)
	opts := makeTestOpts("/nonexistent/solution.yaml")
	err := runVendorUpdateWithResolver(ctx, opts, newTestResolver())
	require.Error(t, err)
}

func TestRunVendorUpdateWithResolver_InvalidYAML(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	solPath := filepath.Join(dir, "solution.yaml")
	require.NoError(t, writeTestFile(solPath, "not: valid: ["))

	ctx := makeTestCtx(t)
	err := runVendorUpdateWithResolver(ctx, makeTestOpts(solPath), newTestResolver())
	require.Error(t, err)
}

func TestRunVendorUpdateWithResolver_InvalidOutputFlag(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	solPath := filepath.Join(dir, "solution.yaml")
	require.NoError(t, writeTestFile(solPath, minimalSolutionYAML))

	opts := makeTestOpts(solPath)
	opts.Output = "xml"
	err := runVendorUpdateWithResolver(makeTestCtx(t), opts, newTestResolver())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "invalid output type")
}

func TestRunVendorUpdateWithResolver_NoLockFile_EmptyBinaryNameFallback(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	solPath := filepath.Join(dir, "solution.yaml")
	require.NoError(t, writeTestFile(solPath, minimalSolutionYAML))

	cliParams := settings.NewCliParams()
	cliParams.BinaryName = ""
	ioStreams, _, errOut := terminal.NewTestIOStreams()
	ctx := writer.WithWriter(context.Background(), writer.New(ioStreams, cliParams))
	opts := &UpdateOptions{
		SolutionPath: solPath,
		CliParams:    cliParams,
		IOStreams:    ioStreams,
	}

	err := runVendorUpdateWithResolver(ctx, opts, newTestResolver())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no lock file")
	assert.Contains(t, errOut.String(), "run 'scafctl package solution' first")
}

func TestRunVendorUpdateWithResolver_InvalidLockFile(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	solPath := filepath.Join(dir, "solution.yaml")
	require.NoError(t, writeTestFile(solPath, minimalSolutionYAML))
	require.NoError(t, writeTestFile(filepath.Join(dir, bundler.DefaultLockFileName), "version: 2\n"))

	ctx := makeTestCtx(t)
	err := runVendorUpdateWithResolver(ctx, makeTestOpts(solPath), newTestResolver())
	require.Error(t, err)
}

func TestRunVendorUpdateWithResolver_FilterDependencyNotFound(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	solPath := filepath.Join(dir, "solution.yaml")
	require.NoError(t, writeTestFile(solPath, depASolutionYAML))
	writeTestLockFile(t, dir, &bundler.LockFile{
		Solutions: map[string]bundler.LockSolution{
			"dep-a": lockedChild("dep-a", "^1.0.0", "1.0.0", "sha256:a10"),
		},
	})

	ctx := makeTestCtx(t)
	opts := makeTestOpts(solPath)
	opts.Dependencies = []string{"unknown-dep@9.9.9"}
	resolver := newTestResolver(childArtifact("dep-a", "1.0.0", "sha256:a10"))
	err := runVendorUpdateWithResolver(ctx, opts, resolver)
	require.Error(t, err)
	assert.ErrorIs(t, err, bundler.ErrInvalidUpdateTarget)
	assert.Contains(t, err.Error(), "unknown-dep@9.9.9")
	assert.Empty(t, resolver.Fetches(), "an invalid target must fail before any fetch")
}

func TestRunVendorUpdateWithResolver_DryRun_AllUpToDate(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	solPath := filepath.Join(dir, "solution.yaml")
	require.NoError(t, writeTestFile(solPath, depASolutionYAML))

	lockPath := filepath.Join(dir, bundler.DefaultLockFileName)
	initialLock := &bundler.LockFile{
		Version: bundler.LockFileVersion,
		Solutions: map[string]bundler.LockSolution{
			"dep-a": lockedChild("dep-a", "^1.0.0", "1.0.0", "sha256:a10"),
		},
	}
	writeTestLockFile(t, dir, initialLock)

	resolver := newTestResolver(childArtifact("dep-a", "1.0.0", "sha256:a10"))
	ctx, out := makeTestCtxWithOutput(t)
	opts := makeTestOpts(solPath)
	opts.DryRun = true
	require.NoError(t, runVendorUpdateWithResolver(ctx, opts, resolver))

	assert.Contains(t, out.String(), "dep-a: up to date (1.0.0)")
	assert.Contains(t, out.String(), "All dependencies are up to date")
	assert.NotEmpty(t, resolver.Fetches(), "dry run still re-resolves declared sub-solutions")
	assert.NoDirExists(t, filepath.Join(dir, ".scafctl", "vendor"))
	afterLock, err := bundler.LoadLockFile(lockPath)
	require.NoError(t, err)
	assert.Equal(t, initialLock, afterLock)
}

func TestRunVendorUpdateWithResolver_NoOpSkipsLockRewrite(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	solPath := filepath.Join(dir, "solution.yaml")
	require.NoError(t, writeTestFile(solPath, depASolutionYAML))

	lockPath := filepath.Join(dir, bundler.DefaultLockFileName)
	writeTestLockFile(t, dir, &bundler.LockFile{
		Solutions: map[string]bundler.LockSolution{
			"dep-a": lockedChild("dep-a", "^1.0.0", "1.0.0", "sha256:a10"),
		},
	})

	past := time.Now().Add(-10 * time.Minute).Truncate(time.Second)
	require.NoError(t, os.Chtimes(lockPath, past, past))
	beforeInfo, err := os.Stat(lockPath)
	require.NoError(t, err)

	resolver := newTestResolver(childArtifact("dep-a", "1.0.0", "sha256:a10"))
	require.NoError(t, runVendorUpdateWithResolver(makeTestCtx(t), makeTestOpts(solPath), resolver))

	afterInfo, err := os.Stat(lockPath)
	require.NoError(t, err)
	assert.Equal(t, beforeInfo.ModTime(), afterInfo.ModTime(), "solution.lock must not be rewritten when 0 updates apply")
	assert.NoDirExists(t, filepath.Join(dir, ".scafctl", "vendor"), "no-op update must not write vendored files")
}

func TestRunVendorUpdateWithResolver_PrunesUnmatchedLockAndVendorFiles(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	solPath := filepath.Join(dir, "solution.yaml")
	require.NoError(t, writeTestFile(solPath, minimalSolutionYAML))
	staleDir := filepath.Join(dir, filepath.FromSlash(vendorDir("dep-a", "1.0.0")))
	require.NoError(t, os.MkdirAll(staleDir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(staleDir, "solution.yaml"), []byte(childDoc("dep-a", "1.0.0")), 0o600))

	writeTestLockFile(t, dir, &bundler.LockFile{
		Solutions: map[string]bundler.LockSolution{
			"dep-a": lockedChild("dep-a", "^1.0.0", "1.0.0", "sha256:a10"),
		},
	})

	resolver := newTestResolver()
	require.NoError(t, runVendorUpdateWithResolver(makeTestCtx(t), makeTestOpts(solPath), resolver))

	newLock, err := bundler.LoadLockFile(filepath.Join(dir, bundler.DefaultLockFileName))
	require.NoError(t, err)
	assert.Empty(t, newLock.Solutions, "unused lock entries must be pruned")
	assert.NoDirExists(t, staleDir)
	assert.Empty(t, resolver.Fetches(), "pruning needs no catalog access")
}

func TestRunVendorUpdateWithResolver_ComposeAndStructuredJSONOutput(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()

	rootYAML := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: composed-solution
  version: 1.0.0
compose:
  - resolvers.yaml
bundle:
  solutions:
    - name: dep-a
      version: ^1.0.0
  plugins:
    - name: my-tool
      kind: provider
      version: ^1.0.0
spec:
  workflow:
    actions:
      runChild:
        provider: static
        dependsOn:
          - child
        inputs:
          value: ok
`
	partialYAML := `spec:
  resolvers:
    child:
      resolve:
        with:
          - provider: solution
            inputs:
              source: dep-a
`
	solPath := filepath.Join(dir, "solution.yaml")
	require.NoError(t, writeTestFile(solPath, rootYAML))
	require.NoError(t, writeTestFile(filepath.Join(dir, "resolvers.yaml"), partialYAML))

	writeTestLockFile(t, dir, &bundler.LockFile{
		Solutions: map[string]bundler.LockSolution{
			"dep-a": lockedChild("dep-a", "^1.0.0", "1.0.0", "sha256:a10"),
		},
		Plugins: []bundler.LockPlugin{
			{
				Name:              "my-tool",
				Kind:              "provider",
				Version:           "1.1.0",
				Constraint:        "^1.0.0",
				Digest:            "sha256:old-plugin",
				ResolvedFrom:      "acme",
				ResolvedCanonical: "ghcr.io/acme",
			},
		},
	})

	src := &fakePluginSource{name: "acme", version: "1.2.0", digest: "sha256:new-plugin"}
	pf, err := catalog.NewPluginFetcher(logr.Discard(), nil, src)
	require.NoError(t, err)
	aliasIdx := catalogindex.FromConfig(&config.Config{
		Catalogs: []config.CatalogConfig{{Name: "acme", URL: "oci://ghcr.io/acme"}},
	})

	cliParams := settings.NewCliParams()
	ioStreams, outBuf, errBuf := terminal.NewTestIOStreams()
	ctx := writer.WithWriter(context.Background(), writer.New(ioStreams, cliParams))

	opts := &UpdateOptions{
		SolutionPath: solPath,
		DryRun:       true,
		Output:       "json",
		CliParams:    cliParams,
		IOStreams:    ioStreams,
	}

	deps := vendorUpdateDeps{
		solutionResolver: newTestResolver(
			childArtifact("dep-a", "1.0.0", "sha256:a10"),
			childArtifact("dep-a", "1.1.0", "sha256:a11"),
		),
		buildPluginOpts: func(_ context.Context, _ *writer.Writer) (bundler.VendorAllPluginsOptions, error) {
			return bundler.VendorAllPluginsOptions{
				CatalogResolver: aliasIdx,
				PluginFetcher:   pf,
				Platform:        "linux/amd64",
			}, nil
		},
	}

	require.NoError(t, runVendorUpdateWithDeps(ctx, opts, deps))

	// Human output goes to stderr with proper line breaks; stdout contains ONLY valid JSON.
	assert.Contains(t, errBuf.String(), "Checking vendored dependencies")
	assert.Contains(t, errBuf.String(), "\n  dep-a:\n")
	assert.Contains(t, errBuf.String(), "\n  my-tool (provider):\n")
	trimmed := strings.TrimSpace(outBuf.String())
	require.True(t, json.Valid([]byte(trimmed)), "stdout must be valid JSON, got: %s", outBuf.String())

	var report bundler.VendorUpdateResult
	require.NoError(t, json.Unmarshal([]byte(trimmed), &report))
	assert.True(t, report.DryRun)
	assert.Equal(t, 2, report.UpdateCount)
	require.Len(t, report.Entries, 1)
	assert.Equal(t, "dep-a", report.Entries[0].Alias)
	assert.Equal(t, bundler.UpdateStatusUpdated, report.Entries[0].Status)
	assert.Equal(t, "1.0.0", report.Entries[0].LockedVersion)
	assert.Equal(t, "1.1.0", report.Entries[0].LatestVersion)
	assert.Equal(t, "sha256:a11", report.Entries[0].LatestDigest)
	require.Len(t, report.PluginEntries, 1)
	assert.Equal(t, "my-tool", report.PluginEntries[0].Name)
	assert.Equal(t, "1.2.0", report.PluginEntries[0].LatestVersion)
	assert.NoDirExists(t, filepath.Join(dir, ".scafctl", "vendor"), "dry run must not vendor files")
}

func TestRunVendorUpdateWithDeps_NonDryRunPluginApplyAndErrorPaths(t *testing.T) {
	t.Parallel()

	t.Run("applies plugin update to solution.lock and emits YAML report", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		solYAML := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: plugin-apply
  version: 1.0.0
bundle:
  plugins:
    - name: my-tool
      kind: provider
      version: ^1.0.0
spec: {}
`
		solPath := filepath.Join(dir, "solution.yaml")
		require.NoError(t, writeTestFile(solPath, solYAML))
		writeTestLockFile(t, dir, &bundler.LockFile{
			Plugins: []bundler.LockPlugin{
				{
					Name:              "my-tool",
					Kind:              "provider",
					Version:           "1.1.0",
					Constraint:        "^1.0.0",
					Digest:            "sha256:old-plugin",
					ResolvedFrom:      "acme",
					ResolvedCanonical: "ghcr.io/acme",
				},
				{
					Name:         "orphan",
					Kind:         "provider",
					Version:      "0.1.0",
					Digest:       "sha256:orphan",
					ResolvedFrom: "acme",
				},
			},
		})

		src := &fakePluginSource{name: "acme", version: "1.2.0", digest: "sha256:new-plugin"}
		pf, err := catalog.NewPluginFetcher(logr.Discard(), nil, src)
		require.NoError(t, err)
		aliasIdx := catalogindex.FromConfig(&config.Config{
			Catalogs: []config.CatalogConfig{{Name: "acme", URL: "oci://ghcr.io/acme"}},
		})

		cliParams := settings.NewCliParams()
		ioStreams, outBuf, errBuf := terminal.NewTestIOStreams()
		ctx := writer.WithWriter(context.Background(), writer.New(ioStreams, cliParams))

		opts := &UpdateOptions{
			SolutionPath: solPath,
			Output:       "yaml",
			CliParams:    cliParams,
			IOStreams:    ioStreams,
		}
		deps := vendorUpdateDeps{
			solutionResolver: newTestResolver(),
			buildPluginOpts: func(_ context.Context, _ *writer.Writer) (bundler.VendorAllPluginsOptions, error) {
				return bundler.VendorAllPluginsOptions{
					CatalogResolver: aliasIdx,
					PluginFetcher:   pf,
					Platform:        "linux/amd64",
				}, nil
			},
		}

		require.NoError(t, runVendorUpdateWithDeps(ctx, opts, deps))
		assert.Contains(t, errBuf.String(), "Updated solution.lock")
		assert.Contains(t, outBuf.String(), "latestVersion: 1.2.0")

		updatedLock, err := bundler.LoadLockFile(filepath.Join(dir, bundler.DefaultLockFileName))
		require.NoError(t, err)
		require.Len(t, updatedLock.Plugins, 1, "my-tool upgraded and unused orphan plugin pruned on full update")
		assert.Equal(t, "1.2.0", updatedLock.Plugins[0].Version)
	})

	t.Run("implicit official provider activates plugin updates", func(t *testing.T) {
		t.Parallel()
		tests := []struct {
			name     string
			provider string
			wantRun  bool
		}{
			{name: "referenced official provider", provider: "exec", wantRun: true},
			{name: "builtin provider only", provider: "static", wantRun: false},
		}
		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				t.Parallel()
				dir := t.TempDir()
				solYAML := fmt.Sprintf(`apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: implicit-plugin
  version: 1.0.0
spec:
  resolvers:
    r:
      resolve:
        with:
          - provider: %s
            inputs:
              value: x
`, tt.provider)
				solPath := filepath.Join(dir, "solution.yaml")
				require.NoError(t, writeTestFile(solPath, solYAML))
				writeTestLockFile(t, dir, &bundler.LockFile{})

				ran := false
				deps := vendorUpdateDeps{
					solutionResolver: newTestResolver(),
					buildPluginOpts: func(_ context.Context, _ *writer.Writer) (bundler.VendorAllPluginsOptions, error) {
						ran = true
						return bundler.VendorAllPluginsOptions{}, fmt.Errorf("plugin opts requested")
					},
				}
				err := runVendorUpdateWithDeps(makeTestCtx(t), makeTestOpts(solPath), deps)
				assert.Equal(t, tt.wantRun, ran)
				if tt.wantRun {
					require.ErrorContains(t, err, "plugin opts requested")
				}
			})
		}
	})

	t.Run("plugin resolver initialization error returns CatalogError", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		solYAML := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: plugin-err
  version: 1.0.0
bundle:
  plugins:
    - name: exec
      kind: provider
      version: ^1.0.0
spec: {}
`
		solPath := filepath.Join(dir, "solution.yaml")
		require.NoError(t, writeTestFile(solPath, solYAML))
		writeTestLockFile(t, dir, &bundler.LockFile{
			Plugins: []bundler.LockPlugin{{Name: "exec", Kind: "provider", Version: "1.0.0", Digest: "sha256:old"}},
		})

		deps := vendorUpdateDeps{
			solutionResolver: newTestResolver(),
			buildPluginOpts: func(_ context.Context, _ *writer.Writer) (bundler.VendorAllPluginsOptions, error) {
				return bundler.VendorAllPluginsOptions{}, fmt.Errorf("catalog init boom")
			},
		}
		err := runVendorUpdateWithDeps(makeTestCtx(t), makeTestOpts(solPath), deps)
		require.ErrorContains(t, err, "catalog init boom")
	})

	t.Run("symlinked solution.lock is rejected", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		solPath := filepath.Join(dir, "solution.yaml")
		require.NoError(t, writeTestFile(solPath, minimalSolutionYAML))
		target := filepath.Join(dir, "other.yaml")
		require.NoError(t, writeTestFile(target, "version: 1\n"))
		require.NoError(t, os.Symlink("other.yaml", filepath.Join(dir, bundler.DefaultLockFileName)))

		err := runVendorUpdateWithResolver(makeTestCtx(t), makeTestOpts(solPath), newTestResolver())
		require.ErrorContains(t, err, "symlink")
	})
}

func TestRunVendorUpdateWithResolver_DryRun_NeedsUpdate(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	solPath := filepath.Join(dir, "solution.yaml")
	require.NoError(t, writeTestFile(solPath, depASolutionYAML))
	initialLock := &bundler.LockFile{
		Version: bundler.LockFileVersion,
		Solutions: map[string]bundler.LockSolution{
			"dep-a": lockedChild("dep-a", "^1.0.0", "1.0.0", "sha256:a10"),
		},
	}
	writeTestLockFile(t, dir, initialLock)

	resolver := newTestResolver(
		childArtifact("dep-a", "1.0.0", "sha256:a10"),
		childArtifact("dep-a", "1.2.0", "sha256:a12"),
	)
	ctx, out := makeTestCtxWithOutput(t)
	opts := makeTestOpts(solPath)
	opts.DryRun = true
	require.NoError(t, runVendorUpdateWithResolver(ctx, opts, resolver))

	assert.Contains(t, out.String(), "latest:   1.2.0")
	assert.Contains(t, out.String(), "would update")
	assert.Contains(t, out.String(), "Summary: 1 dependency(ies) would be updated")
	assert.NoDirExists(t, filepath.Join(dir, ".scafctl", "vendor"), "dry run must not vendor files")
	afterLock, err := bundler.LoadLockFile(filepath.Join(dir, bundler.DefaultLockFileName))
	require.NoError(t, err)
	assert.Equal(t, initialLock, afterLock, "dry run must not rewrite solution.lock")
}

func TestRunVendorUpdateWithResolver_ApplyUpdates_Success(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	solPath := filepath.Join(dir, "solution.yaml")
	require.NoError(t, writeTestFile(solPath, depASolutionYAML))
	oldDir := filepath.Join(dir, filepath.FromSlash(vendorDir("dep-a", "1.0.0")))
	require.NoError(t, os.MkdirAll(oldDir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(oldDir, "solution.yaml"), []byte(childDoc("dep-a", "1.0.0")), 0o600))
	writeTestLockFile(t, dir, &bundler.LockFile{
		Solutions: map[string]bundler.LockSolution{
			"dep-a": lockedChild("dep-a", "^1.0.0", "1.0.0", "sha256:a10"),
		},
	})

	resolver := newTestResolver(
		childArtifact("dep-a", "1.0.0", "sha256:a10"),
		childArtifact("dep-a", "1.2.0", "sha256:a12"),
	)
	require.NoError(t, runVendorUpdateWithResolver(makeTestCtx(t), makeTestOpts(solPath), resolver))

	newLock, err := bundler.LoadLockFile(filepath.Join(dir, bundler.DefaultLockFileName))
	require.NoError(t, err)
	require.NotNil(t, newLock)
	require.Len(t, newLock.Solutions, 1)
	assert.Equal(t, lockedChild("dep-a", "^1.0.0", "1.2.0", "sha256:a12"), newLock.Solutions["dep-a"])

	newDir := filepath.Join(dir, filepath.FromSlash(vendorDir("dep-a", "1.2.0")))
	assert.DirExists(t, newDir)
	vendored, err := os.ReadFile(filepath.Join(newDir, "solution.yaml"))
	require.NoError(t, err)
	assert.Equal(t, childDoc("dep-a", "1.2.0"), string(vendored))
	assert.NoDirExists(t, oldDir, "the superseded vendored directory must be pruned")
}

func TestRunVendorUpdateWithResolver_LockOnly(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	solPath := filepath.Join(dir, "solution.yaml")
	require.NoError(t, writeTestFile(solPath, depASolutionYAML))
	writeTestLockFile(t, dir, &bundler.LockFile{
		Solutions: map[string]bundler.LockSolution{
			"dep-a": lockedChild("dep-a", "^1.0.0", "1.0.0", "sha256:a10"),
		},
	})

	resolver := newTestResolver(
		childArtifact("dep-a", "1.0.0", "sha256:a10"),
		childArtifact("dep-a", "1.2.0", "sha256:a12"),
	)
	opts := makeTestOpts(solPath)
	opts.LockOnly = true
	require.NoError(t, runVendorUpdateWithResolver(makeTestCtx(t), opts, resolver))

	newLock, err := bundler.LoadLockFile(filepath.Join(dir, bundler.DefaultLockFileName))
	require.NoError(t, err)
	assert.Equal(t, lockedChild("dep-a", "^1.0.0", "1.2.0", "sha256:a12"), newLock.Solutions["dep-a"])
	assert.NoDirExists(t, filepath.Join(dir, ".scafctl", "vendor"), "vendor dir should not be created in lock-only mode")
}

func TestRunVendorUpdateWithResolver_WithPlugins(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	solPath := filepath.Join(dir, "solution.yaml")
	require.NoError(t, writeTestFile(solPath, minimalSolutionYAML))
	writeTestLockFile(t, dir, &bundler.LockFile{
		Plugins: []bundler.LockPlugin{
			{Name: "azure", Kind: "provider", Version: "1.2.3", Digest: "sha256:pluginhash"},
		},
	})

	opts := makeTestOpts(solPath)
	opts.DryRun = true
	require.NoError(t, runVendorUpdateWithResolver(makeTestCtx(t), opts, newTestResolver()))
}

func TestRunVendorUpdateWithResolver_FetchError_FailsAtomicallyBeforeDiskWrites(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	solPath := filepath.Join(dir, "solution.yaml")
	require.NoError(t, writeTestFile(solPath, depASolutionYAML))
	initialLock := &bundler.LockFile{
		Version: bundler.LockFileVersion,
		Solutions: map[string]bundler.LockSolution{
			"dep-a": lockedChild("dep-a", "^1.0.0", "1.0.0", "sha256:a10"),
		},
	}
	writeTestLockFile(t, dir, initialLock)

	resolver := newTestResolver(childArtifact("dep-a", "1.2.0", "sha256:a12"))
	resolver.FetchFunc = func(_ context.Context, _ catalog.Reference, _ ...catalog.FetchOption) (*bundler.FetchedParts, error) {
		return nil, fmt.Errorf("catalog unavailable")
	}
	err := runVendorUpdateWithResolver(makeTestCtx(t), makeTestOpts(solPath), resolver)
	require.ErrorContains(t, err, "catalog unavailable")

	afterErrLock, loadErr := bundler.LoadLockFile(filepath.Join(dir, bundler.DefaultLockFileName))
	require.NoError(t, loadErr)
	assert.Equal(t, initialLock, afterErrLock, "lock file must remain untouched on resolution error")
	assert.NoDirExists(t, filepath.Join(dir, ".scafctl", "vendor"), "no vendored files may be written on resolution error")
}

func TestRunVendorUpdateWithResolver_FilteredDependency(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	solPath := filepath.Join(dir, "solution.yaml")
	require.NoError(t, writeTestFile(solPath, depABSolutionYAML))

	writeTestLockFile(t, dir, &bundler.LockFile{
		Solutions: map[string]bundler.LockSolution{
			"dep-a": lockedChild("dep-a", "^1.0.0", "1.0.0", "sha256:a10"),
			"dep-b": lockedChild("dep-b", "^2.0.0", "2.0.0", "sha256:b20"),
		},
	})

	resolver := newTestResolver(
		childArtifact("dep-a", "1.0.0", "sha256:a10"),
		childArtifact("dep-a", "1.2.0", "sha256:a12"),
		childArtifact("dep-b", "2.0.0", "sha256:b20"),
		childArtifact("dep-b", "2.1.0", "sha256:b21"),
	)
	cliParams := settings.NewCliParams()
	ioStreams, outBuf, _ := terminal.NewTestIOStreams()
	ctx := writer.WithWriter(context.Background(), writer.New(ioStreams, cliParams))
	opts := &UpdateOptions{
		SolutionPath: solPath,
		DryRun:       true,
		Dependencies: []string{"dep-a"},
		Output:       "json",
		CliParams:    cliParams,
		IOStreams:    ioStreams,
	}
	require.NoError(t, runVendorUpdateWithResolver(ctx, opts, resolver))

	var report bundler.VendorUpdateResult
	require.NoError(t, json.Unmarshal(outBuf.Bytes(), &report))
	assert.Equal(t, 1, report.UpdateCount, "only the targeted alias may change")
	require.Len(t, report.Entries, 2)
	statuses := map[string]bundler.UpdateEntry{}
	for _, e := range report.Entries {
		statuses[e.Alias] = e
	}
	assert.Equal(t, bundler.UpdateStatusUpdated, statuses["dep-a"].Status)
	assert.Equal(t, "1.2.0", statuses["dep-a"].LatestVersion)
	assert.Equal(t, bundler.UpdateStatusUnchanged, statuses["dep-b"].Status, "untargeted alias is replayed from the lock")
	assert.Equal(t, "2.0.0", statuses["dep-b"].LatestVersion)
}

func BenchmarkRunVendorUpdateWithResolver(b *testing.B) {
	dir := b.TempDir()
	solPath := filepath.Join(dir, "solution.yaml")
	if err := writeTestFile(solPath, depASolutionYAML); err != nil {
		b.Fatal(err)
	}
	if err := bundler.WriteLockFile(filepath.Join(dir, bundler.DefaultLockFileName), &bundler.LockFile{
		Solutions: map[string]bundler.LockSolution{
			"dep-a": lockedChild("dep-a", "^1.0.0", "1.0.0", "sha256:a10"),
		},
	}); err != nil {
		b.Fatal(err)
	}
	resolver := newTestResolver(childArtifact("dep-a", "1.0.0", "sha256:a10"))
	cliParams := settings.NewCliParams()
	ioStreams, _, _ := terminal.NewTestIOStreams()
	ctx := writer.WithWriter(context.Background(), writer.New(ioStreams, cliParams))
	opts := &UpdateOptions{SolutionPath: solPath, DryRun: true, CliParams: cliParams, IOStreams: ioStreams}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		_ = runVendorUpdateWithResolver(ctx, opts, resolver)
	}
}

func BenchmarkCommandVendor(b *testing.B) {
	cliParams := settings.NewCliParams()
	ioStreams, _, _ := terminal.NewTestIOStreams()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		CommandVendor(cliParams, ioStreams, "scafctl")
	}
}

// TestCommandVendor_UnknownSubcommandErrors verifies that an unknown
// subcommand errors (non-zero) while a bare invocation shows help and exits 0.
func TestCommandVendor_UnknownSubcommandErrors(t *testing.T) {
	t.Parallel()
	cliParams := settings.NewCliParams()
	ioStreams, _, _ := terminal.NewTestIOStreams()

	cmd := CommandVendor(cliParams, ioStreams, "scafctl")
	cmd.SetArgs([]string{"bogus-xyz"})
	cmd.SilenceErrors = true
	cmd.SilenceUsage = true
	err := cmd.Execute()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "unknown command")

	cmd2 := CommandVendor(cliParams, ioStreams, "scafctl")
	cmd2.SetArgs([]string{})
	cmd2.SilenceErrors = true
	cmd2.SilenceUsage = true
	assert.NoError(t, cmd2.Execute())
}
