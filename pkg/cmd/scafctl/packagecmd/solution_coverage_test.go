// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package packagecmd

import (
	"bytes"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/adrg/xdg"
	"github.com/oakwood-commons/scafctl/pkg/action"
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/gotmpl"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/solution/builder"
	"github.com/oakwood-commons/scafctl/pkg/solution/bundler"
	"github.com/oakwood-commons/scafctl/pkg/solution/load"
	"github.com/oakwood-commons/scafctl/pkg/spec"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCommandPackageSolution_Structure(t *testing.T) {
	t.Parallel()

	ioStreams, _, _ := terminal.NewTestIOStreams()
	cliParams := &settings.Run{}

	cmd := CommandPackageSolution(cliParams, ioStreams, "build")

	assert.Equal(t, "solution", cmd.Use)
	assert.Equal(t, []string{"sol", "s", "solutions"}, cmd.Aliases)
	assert.Contains(t, cmd.Short, "Package a solution")
}

func TestPreflightOptions_Strict(t *testing.T) {
	t.Parallel()

	for _, strict := range []bool{false, true} {
		pf := preflightOptions(t.Context(), &SolutionOptions{Strict: strict, SkipLint: true, SkipTests: true})
		assert.Equal(t, strict, pf.Strict)
	}
}

func TestCommandPackageSolution_Flags(t *testing.T) {
	t.Parallel()

	ioStreams, _, _ := terminal.NewTestIOStreams()
	cliParams := &settings.Run{}
	cmd := CommandPackageSolution(cliParams, ioStreams, "build")

	flagTests := []struct {
		name     string
		defValue string
	}{
		{"name", ""},
		{"version", ""},
		{"tag", ""},
		{"force", "false"},
		{"no-bundle", "false"},
		{"no-vendor", "false"},
		{"bundle-max-size", "50MB"},
		{"dry-run", "false"},
		{"dedupe", "true"},
		{"dedupe-threshold", "4KB"},
		{"no-cache", "false"},
		{"skip-lint", "false"},
		{"skip-tests", "false"},
		{"ignore-preflight", "false"},
		{"allow-dev-version", "false"},
		{"allow-dirty", "false"},
		{"no-git-metadata", "false"},
		{"base-dir", ""},
	}

	for _, tc := range flagTests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			flag := cmd.Flags().Lookup(tc.name)
			require.NotNil(t, flag, "flag %q should exist", tc.name)
			assert.Equal(t, tc.defValue, flag.DefValue)
		})
	}
}

func TestCommandPackageSolution_RequiresArgs(t *testing.T) {
	t.Parallel()

	ioStreams, _, _ := terminal.NewTestIOStreams()
	cliParams := &settings.Run{}
	cmd := CommandPackageSolution(cliParams, ioStreams, "build")
	cmd.SetArgs([]string{}) // no args

	err := cmd.Execute()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no solution path provided")
}

func TestCommandPackageSolution_AmbiguousDiscovery(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	for _, name := range []string{"solution.yaml", "scafctl.yaml"} {
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte("apiVersion: scafctl.io/v1\n"), 0o600))
	}

	ioStreams, _, errOut := terminal.NewTestIOStreams()
	cliParams := settings.NewCliParams()
	cmd := CommandPackageSolution(cliParams, ioStreams, "build")
	ctx := writer.WithWriter(t.Context(), writer.New(ioStreams, cliParams))
	cmd.SetContext(provider.WithWorkingDirectory(ctx, dir))
	cmd.SetArgs([]string{})

	err := cmd.Execute()
	require.ErrorIs(t, err, load.ErrAmbiguousSolution)
	assert.Equal(t, exitcode.InvalidInput, exitcode.GetCode(err))
	assert.Contains(t, errOut.String(), "use -f/--file")
}

func TestCommandPackageSolution_TagConflictsWithName(t *testing.T) {
	t.Parallel()

	ioStreams, _, _ := terminal.NewTestIOStreams()
	cliParams := settings.NewCliParams()
	cmd := CommandPackageSolution(cliParams, ioStreams, "build")
	w := writer.New(ioStreams, cliParams)
	cmd.SetContext(writer.WithWriter(t.Context(), w))
	cmd.SetArgs([]string{"-f", "solution.yaml", "--tag", "my-sol@1.0.0", "--name", "other"})

	err := cmd.Execute()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "--tag cannot be used together")
}

func TestCommandPackageSolution_TagConflictsWithVersion(t *testing.T) {
	t.Parallel()

	ioStreams, _, _ := terminal.NewTestIOStreams()
	cliParams := settings.NewCliParams()
	cmd := CommandPackageSolution(cliParams, ioStreams, "build")
	w := writer.New(ioStreams, cliParams)
	cmd.SetContext(writer.WithWriter(t.Context(), w))
	cmd.SetArgs([]string{"-f", "solution.yaml", "--tag", "my-sol@1.0.0", "--version", "2.0.0"})

	err := cmd.Execute()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "--tag cannot be used together")
}

func TestCommandPackageSolution_TagShorthand(t *testing.T) {
	t.Parallel()

	ioStreams, _, _ := terminal.NewTestIOStreams()
	cliParams := &settings.Run{}
	cmd := CommandPackageSolution(cliParams, ioStreams, "build")

	f := cmd.Flags().ShorthandLookup("t")
	require.NotNil(t, f, "shorthand -t should exist")
	assert.Equal(t, "tag", f.Name)
}

func TestRunPackageSolution_FileNotFound(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer
	ioStreams := terminal.NewIOStreams(nil, &buf, &buf, false)
	w := writer.New(ioStreams, settings.NewCliParams())
	ctx := writer.WithWriter(t.Context(), w)

	opts := &SolutionOptions{
		File:      "/nonexistent/path/solution.yaml",
		IOStreams: ioStreams,
		CliParams: settings.NewCliParams(),
	}

	err := runPackageSolution(ctx, opts)
	require.Error(t, err)
}

func TestRunPackageSolution_InvalidSolution(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	solFile := filepath.Join(dir, "bad-solution.yaml")
	require.NoError(t, os.WriteFile(solFile, []byte("this is not valid yaml: [[["), 0o600))

	var buf bytes.Buffer
	ioStreams := terminal.NewIOStreams(nil, &buf, &buf, false)
	w := writer.New(ioStreams, settings.NewCliParams())
	ctx := writer.WithWriter(t.Context(), w)

	opts := &SolutionOptions{
		File:      solFile,
		IOStreams: ioStreams,
		CliParams: settings.NewCliParams(),
	}

	err := runPackageSolution(ctx, opts)
	require.Error(t, err)
}

func TestRunPackageSolution_NoVersion(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	solFile := filepath.Join(dir, "solution.yaml")
	content := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: test-solution
spec: {}
`
	require.NoError(t, os.WriteFile(solFile, []byte(content), 0o600))

	var buf bytes.Buffer
	ioStreams := terminal.NewIOStreams(nil, &buf, &buf, false)
	w := writer.New(ioStreams, settings.NewCliParams())
	ctx := writer.WithWriter(t.Context(), w)

	opts := &SolutionOptions{
		File:      solFile,
		Version:   "0.0.0-dev",
		IOStreams: ioStreams,
		CliParams: settings.NewCliParams(),
	}

	err := runPackageSolution(ctx, opts)
	require.ErrorIs(t, err, builder.ErrDevVersion)
	assert.Equal(t, exitcode.InvalidInput, exitcode.GetCode(err))
}

func TestRunPackageSolution_NoVersion_AllowDevVersion(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	solFile := filepath.Join(dir, "solution.yaml")
	content := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: test-solution
spec: {}
`
	require.NoError(t, os.WriteFile(solFile, []byte(content), 0o600))

	var buf bytes.Buffer
	ioStreams := terminal.NewIOStreams(nil, &buf, &buf, false)
	w := writer.New(ioStreams, settings.NewCliParams())
	ctx := writer.WithWriter(t.Context(), w)

	opts := &SolutionOptions{
		File:            solFile,
		IOStreams:       ioStreams,
		CliParams:       settings.NewCliParams(),
		AllowDevVersion: true,
		DryRun:          true, BundleMaxSize: "50MB",
	}

	// A solution without a version is auto-incremented, so the dry run
	// proceeds without --allow-dev-version.
	err := runPackageSolution(ctx, opts)
	require.NoError(t, err)
	assert.Contains(t, buf.String(), "Auto-incremented version to 0.1.0")
	assert.Contains(t, buf.String(), "Dry run: would build test-solution@0.1.0")
}

func TestRunPackageSolution_PreflightBlocked(t *testing.T) {
	t.Parallel()

	// Create a solution with a version but an empty spec so lint blocks it.
	dir := t.TempDir()
	solFile := filepath.Join(dir, "solution.yaml")
	content := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: test-solution
  version: 1.0.0
spec: {}
`
	require.NoError(t, os.WriteFile(solFile, []byte(content), 0o600))

	var buf bytes.Buffer
	ioStreams := terminal.NewIOStreams(nil, &buf, &buf, false)
	w := writer.New(ioStreams, settings.NewCliParams())
	ctx := writer.WithWriter(t.Context(), w)

	opts := &SolutionOptions{
		File:          solFile,
		IOStreams:     ioStreams,
		CliParams:     settings.NewCliParams(),
		SkipTests:     true,
		BundleMaxSize: "50MB",
	}

	err := runPackageSolution(ctx, opts)
	require.ErrorIs(t, err, builder.ErrPreflightBlocked)
	assert.Contains(t, buf.String(), "--ignore-preflight to override")
}

func TestRunPackageSolution_PreflightSkipLint(t *testing.T) {
	tmpDir := t.TempDir()
	t.Setenv("XDG_DATA_HOME", tmpDir)
	t.Setenv("XDG_CACHE_HOME", tmpDir)
	xdg.Reload()
	t.Cleanup(xdg.Reload)

	dir := t.TempDir()
	solFile := filepath.Join(dir, "solution.yaml")
	content := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: test-solution
  version: 1.0.0
spec: {}
`
	require.NoError(t, os.WriteFile(solFile, []byte(content), 0o600))

	var buf bytes.Buffer
	ioStreams := terminal.NewIOStreams(nil, &buf, &buf, false)
	w := writer.New(ioStreams, settings.NewCliParams())
	ctx := writer.WithWriter(t.Context(), w)

	opts := &SolutionOptions{
		File:          solFile,
		IOStreams:     ioStreams,
		CliParams:     settings.NewCliParams(),
		SkipLint:      true,
		SkipTests:     true,
		BundleMaxSize: "50MB",
	}

	// With lint and tests skipped, preflight runs but skips both checks.
	// Subsequent pipeline steps may fail; we only care about the preflight path.
	_ = runPackageSolution(ctx, opts)
	output := buf.String()
	assert.Contains(t, output, "lint: skipped")
	assert.Contains(t, output, "tests: skipped")
}

func TestRunPackageSolution_PreflightIgnored(t *testing.T) {
	tmpDir := t.TempDir()
	t.Setenv("XDG_DATA_HOME", tmpDir)
	t.Setenv("XDG_CACHE_HOME", tmpDir)
	xdg.Reload()
	t.Cleanup(xdg.Reload)

	dir := t.TempDir()
	solFile := filepath.Join(dir, "solution.yaml")
	content := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: test-solution
  version: 1.0.0
spec: {}
`
	require.NoError(t, os.WriteFile(solFile, []byte(content), 0o600))

	var buf bytes.Buffer
	ioStreams := terminal.NewIOStreams(nil, &buf, &buf, false)
	w := writer.New(ioStreams, settings.NewCliParams())
	ctx := writer.WithWriter(t.Context(), w)

	opts := &SolutionOptions{
		File:            solFile,
		IOStreams:       ioStreams,
		CliParams:       settings.NewCliParams(),
		SkipTests:       true,
		IgnorePreflight: true,
		BundleMaxSize:   "50MB",
	}

	// With IgnorePreflight, lint errors become warnings and the build is not blocked.
	// Subsequent pipeline steps may fail; we only care about the preflight path.
	_ = runPackageSolution(ctx, opts)
	output := buf.String()
	assert.Contains(t, output, "lint:")
	assert.NotContains(t, output, "build blocked")
}

func TestRunPackageSolution_DryRunSkipsPreflight(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	solFile := filepath.Join(dir, "solution.yaml")
	content := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: test-solution
  version: 1.0.0
spec: {}
`
	require.NoError(t, os.WriteFile(solFile, []byte(content), 0o600))

	var buf bytes.Buffer
	ioStreams := terminal.NewIOStreams(nil, &buf, &buf, false)
	w := writer.New(ioStreams, settings.NewCliParams())
	ctx := writer.WithWriter(t.Context(), w)

	opts := &SolutionOptions{
		File:          solFile,
		IOStreams:     ioStreams,
		CliParams:     settings.NewCliParams(),
		DryRun:        true,
		BundleMaxSize: "50MB",
	}

	// Dry-run should skip preflight entirely — no lint/tests messages in output.
	err := runPackageSolution(ctx, opts)
	require.NoError(t, err)
	output := buf.String()
	assert.NotContains(t, output, "lint:")
	assert.NotContains(t, output, "tests:")
	assert.Contains(t, output, "Dry run:")
}

func TestRunPackageSolution_DevVersionErrorMessage(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	solFile := filepath.Join(dir, "solution.yaml")
	content := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: test-solution
spec: {}
`
	require.NoError(t, os.WriteFile(solFile, []byte(content), 0o600))

	var buf bytes.Buffer
	ioStreams := terminal.NewIOStreams(nil, &buf, &buf, false)
	cliParams := settings.NewCliParams()
	cliParams.BinaryName = "mycli"
	w := writer.New(ioStreams, cliParams)
	ctx := writer.WithWriter(t.Context(), w)

	opts := &SolutionOptions{
		File:      solFile,
		Version:   "0.0.0-dev",
		IOStreams: ioStreams,
		CliParams: cliParams,
	}

	err := runPackageSolution(ctx, opts)
	require.Error(t, err)
	// The error message should use the configured binary name, not "scafctl"
	assert.Contains(t, buf.String(), "mycli package solution --allow-dev-version")
}

func TestPrintDryRunOutput_StaticFiles(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer
	ioStreams := terminal.NewIOStreams(nil, &buf, &buf, false)
	w := writer.New(ioStreams, settings.NewCliParams())

	discovery := &bundler.DiscoveryResult{
		LocalFiles: []bundler.FileEntry{
			{RelPath: "scripts/deploy.sh", Source: bundler.StaticAnalysis},
			{RelPath: "data/config.json", Source: bundler.ExplicitInclude},
			{RelPath: "tests/test.yaml", Source: bundler.TestInclude},
		},
	}

	printDryRunOutput(w, dryRunView{file: "solution.yaml", solution: &solution.Solution{}, discovery: discovery})

	output := buf.String()
	assert.Contains(t, output, "scripts/deploy.sh")
	assert.Contains(t, output, "data/config.json")
	assert.Contains(t, output, "tests/test.yaml")
	assert.Contains(t, output, "Static analysis discovered")
	assert.Contains(t, output, "Explicit includes")
	assert.Contains(t, output, "Test file includes")
	assert.Contains(t, output, "3 bundled file(s)")
}

func TestPrintDryRunOutput_CatalogRefs(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer
	ioStreams := terminal.NewIOStreams(nil, &buf, &buf, false)
	w := writer.New(ioStreams, settings.NewCliParams())

	discovery := &bundler.DiscoveryResult{
		CatalogRefs: []bundler.CatalogRefEntry{
			{Ref: "my-dep@1.0.0", VendorPath: ".vendor/my-dep"},
		},
	}

	printDryRunOutput(w, dryRunView{file: "solution.yaml", solution: &solution.Solution{}, discovery: discovery})

	output := buf.String()
	assert.Contains(t, output, "my-dep@1.0.0")
	assert.Contains(t, output, ".vendor/my-dep")
	assert.Contains(t, output, "1 vendored dependency")
}

func TestPrintDryRunOutput_CatalogRefsNotVendored(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer
	ioStreams := terminal.NewIOStreams(nil, &buf, &buf, false)
	w := writer.New(ioStreams, settings.NewCliParams())

	discovery := &bundler.DiscoveryResult{
		CatalogRefs: []bundler.CatalogRefEntry{
			{Ref: "dep@2.0.0", VendorPath: ".vendor/dep"},
		},
	}

	printDryRunOutput(w, dryRunView{file: "solution.yaml", solution: &solution.Solution{}, discovery: discovery, noVendor: true})

	output := buf.String()
	assert.Contains(t, output, "not vendored")
}

func TestPrintDryRunOutput_ComposedFiles(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer
	ioStreams := terminal.NewIOStreams(nil, &buf, &buf, false)
	w := writer.New(ioStreams, settings.NewCliParams())

	printDryRunOutput(w, dryRunView{
		file:      "solution.yaml",
		solution:  &solution.Solution{},
		compose:   []string{"resolvers.yaml", "actions.yaml"},
		discovery: &bundler.DiscoveryResult{},
	})

	output := buf.String()
	assert.Contains(t, output, "Composed files")
	assert.Contains(t, output, "resolvers.yaml")
	assert.Contains(t, output, "actions.yaml")
	assert.Contains(t, output, "merged into solution")
}

func TestPrintDryRunOutput_Plugins(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer
	ioStreams := terminal.NewIOStreams(nil, &buf, &buf, false)
	w := writer.New(ioStreams, settings.NewCliParams())

	discovery := &bundler.DiscoveryResult{}
	sol := &solution.Solution{}
	sol.Bundle.Plugins = []solution.PluginDependency{
		{Name: "my-plugin", Kind: "provider", Version: "1.0.0"},
	}

	printDryRunOutput(w, dryRunView{file: "solution.yaml", solution: sol, discovery: discovery})

	output := buf.String()
	assert.Contains(t, output, "Plugin dependencies")
	assert.Contains(t, output, "my-plugin")
	assert.Contains(t, output, "provider")
	assert.Contains(t, output, "1 plugin(s)")
}

func TestPrintDryRunOutput_Empty(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer
	ioStreams := terminal.NewIOStreams(nil, &buf, &buf, false)
	w := writer.New(ioStreams, settings.NewCliParams())

	printDryRunOutput(w, dryRunView{file: "solution.yaml", solution: &solution.Solution{}, discovery: &bundler.DiscoveryResult{}})

	output := buf.String()
	assert.Contains(t, output, "0 bundled file(s)")
	assert.NotContains(t, output, "\x1b[", "NoColor dry-run card must not emit raw ANSI escapes")
}

func TestPrintDryRunOutput_NoColorAndSchemaAndSortedDefaults(t *testing.T) {
	t.Parallel()

	ds, err := parsedDryRunDisplaySchema()
	require.NoError(t, err)
	require.NotNil(t, ds)
	require.NotNil(t, ds.Detail)

	// Nil writer is a safe no-op.
	printDryRunOutput(nil, dryRunView{file: "solution.yaml"})

	var buf bytes.Buffer
	ioStreams := terminal.NewIOStreams(nil, &buf, &buf, false)
	params := settings.NewCliParams()
	params.NoColor = true
	w := writer.New(ioStreams, params)

	sol := &solution.Solution{}
	sol.Bundle.Plugins = []solution.PluginDependency{
		{
			Name:    "my-plugin",
			Kind:    "provider",
			Version: "1.2.0",
			Defaults: map[string]*spec.ValueRef{
				"zeta":  {Literal: 1},
				"alpha": {Literal: 2},
			},
		},
	}

	printDryRunOutput(w, dryRunView{
		file:      "solution.yaml",
		solution:  sol,
		discovery: &bundler.DiscoveryResult{},
	})

	output := buf.String()
	assert.Contains(t, output, "Bundle analysis for solution.yaml")
	assert.Contains(t, output, "defaults: alpha, zeta")
	assert.NotContains(t, output, "╭")
	assert.NotContains(t, output, "\x1b[")
}

func TestPrintDryRunOutput_BorderedAndDynamicPathCoverage(t *testing.T) {
	t.Parallel()

	tmplVal := gotmpl.GoTemplatingContent("configs/{{ .env }}.yaml")
	solCovered := &solution.Solution{}
	solCovered.Bundle.Include = []string{"configs/**/*.yaml"}
	solCovered.Spec.Workflow = &action.Workflow{
		Actions: map[string]*action.Action{
			"load": {
				Provider: "file",
				Inputs: map[string]*spec.ValueRef{
					"path": {Tmpl: &tmplVal},
				},
			},
		},
	}

	var outBuf, errBuf bytes.Buffer
	ioStreams := terminal.NewIOStreams(nil, &outBuf, &errBuf, false)
	params := settings.NewCliParams()
	params.NoColor = true
	w := writer.New(ioStreams, params)

	printDryRunOutputWithBorder(w, dryRunView{
		file:      "solution.yaml",
		solution:  solCovered,
		discovery: &bundler.DiscoveryResult{},
	}, false)

	assert.Contains(t, outBuf.String(), "Dynamic paths detected")
	assert.Contains(t, outBuf.String(), "configs/{{ .env }}.yaml")
	assert.NotContains(t, outBuf.String(), "╭")
	assert.Empty(t, errBuf.String(), "covered dynamic path must not emit stderr warning")

	var outUncovered, errUncovered bytes.Buffer
	ioUncovered := terminal.NewIOStreams(nil, &outUncovered, &errUncovered, false)
	wUncovered := writer.New(ioUncovered, params)
	solUncovered := &solution.Solution{}
	solUncovered.Spec.Workflow = solCovered.Spec.Workflow

	printDryRunOutputWithBorder(wUncovered, dryRunView{
		file:      "solution.yaml",
		solution:  solUncovered,
		discovery: &bundler.DiscoveryResult{},
	}, true)

	assert.Contains(t, outUncovered.String(), "╭")
	assert.Contains(t, outUncovered.String(), "Dynamic paths detected")
	assert.Contains(t, errUncovered.String(), "Dynamic paths detected")

	var outSingleStar, errSingleStar bytes.Buffer
	wSingleStar := writer.New(terminal.NewIOStreams(nil, &outSingleStar, &errSingleStar, false), params)
	solSingleStar := &solution.Solution{
		Bundle: solution.Bundle{Include: []string{"configs/*.yaml"}},
		Spec:   solCovered.Spec,
	}
	printDryRunOutputWithBorder(wSingleStar, dryRunView{
		file:      "solution.yaml",
		solution:  solSingleStar,
		discovery: &bundler.DiscoveryResult{},
	}, false)
	assert.Contains(t, errSingleStar.String(), "Dynamic paths detected", "single-segment include must retain warning for unconstrained dynamic segment")
}

func TestRunPackageSolution_DryRunCardStdoutAndSanitizedWarning(t *testing.T) {
	t.Parallel()

	tmpDir := t.TempDir()
	solFile := filepath.Join(tmpDir, "solution.yaml")
	const solYAML = `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: card-stream-test
  version: 1.0.0
spec:
  resolvers:
    env:
      type: string
      resolve:
        with:
          - provider: static
            inputs:
              value: dev
  workflow:
    actions:
      load:
        provider: file
        inputs:
          operation: read
          path:
            tmpl: "configs/{{ .env }}.yaml"
`
	require.NoError(t, os.WriteFile(solFile, []byte(solYAML), 0o600))

	opts, outBuf, errBuf := dryRunOpts(t, solFile, "card")
	opts.CliParams.NoColor = true
	w := writer.New(opts.IOStreams, opts.CliParams)
	ctx := writer.WithWriter(t.Context(), w)
	require.NoError(t, runPackageSolution(ctx, opts))

	assert.Contains(t, outBuf.String(), "╭", "-o card must write card to stdout")
	assert.Contains(t, outBuf.String(), "Bundle analysis")
	assert.Contains(t, errBuf.String(), "Dry run:")
	assert.NotContains(t, errBuf.String(), "╭", "stderr must not receive the primary bordered card")

	// Control characters inside dynamic expressions must be sanitized in stderr warnings.
	var sanitizeOut, sanitizeErr bytes.Buffer
	sw := writer.New(terminal.NewIOStreams(nil, &sanitizeOut, &sanitizeErr, false), settings.NewCliParams())
	warnUncoveredDynamicPaths(sw, &solution.Solution{
		Spec: solution.Spec{
			Workflow: &action.Workflow{
				Actions: map[string]*action.Action{
					"bad": {
						Provider: "file",
						Inputs: map[string]*spec.ValueRef{
							"path": {Tmpl: func() *gotmpl.GoTemplatingContent {
								v := gotmpl.GoTemplatingContent("evil\x1b[31m\nfake/{{ .x }}")
								return &v
							}()},
						},
					},
				},
			},
		},
	})
	assert.NotContains(t, sanitizeErr.String(), "\x1b")
	assert.NotContains(t, sanitizeErr.String(), "\nfake/")

	// Interactive dry-run configures dryRunSchemaJSON and hits terminal requirement in non-TTY tests.
	iOpts, _, _ := dryRunOpts(t, solFile, "auto")
	iOpts.Interactive = true
	iOpts.CliParams.NoColor = true
	iw := writer.New(iOpts.IOStreams, iOpts.CliParams)
	iErr := runPackageSolution(writer.WithWriter(t.Context(), iw), iOpts)
	require.Error(t, iErr)
	assert.Contains(t, iErr.Error(), "interactive mode requires a terminal")
}

// Benchmarks

func BenchmarkPrintDryRunOutput(b *testing.B) {
	var buf bytes.Buffer
	ioStreams := terminal.NewIOStreams(nil, &buf, &buf, false)
	w := writer.New(ioStreams, settings.NewCliParams())

	discovery := &bundler.DiscoveryResult{
		LocalFiles: []bundler.FileEntry{
			{RelPath: "scripts/deploy.sh", Source: bundler.StaticAnalysis},
			{RelPath: "data/config.json", Source: bundler.ExplicitInclude},
		},
	}
	view := dryRunView{file: "solution.yaml", solution: &solution.Solution{}, discovery: discovery}

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		buf.Reset()
		printDryRunOutput(w, view)
	}
}

func BenchmarkCommandPackageSolution(b *testing.B) {
	ioStreams, _, _ := terminal.NewTestIOStreams()
	cliParams := &settings.Run{}

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		CommandPackageSolution(cliParams, ioStreams, "build")
	}
}

func TestRunPackageSolution_StdinDryRun(t *testing.T) {
	t.Parallel()

	content := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: stdin-solution
  version: 1.0.0
spec: {}
`
	stdinBuf := io.NopCloser(bytes.NewBufferString(content))
	var outBuf bytes.Buffer
	ioStreams := terminal.NewIOStreams(stdinBuf, &outBuf, &outBuf, false)
	w := writer.New(ioStreams, settings.NewCliParams())
	ctx := writer.WithWriter(t.Context(), w)

	opts := &SolutionOptions{
		File:          "-",
		IOStreams:     ioStreams,
		CliParams:     settings.NewCliParams(),
		DryRun:        true,
		NoBundle:      true,
		NoGitMetadata: true,
		BundleMaxSize: "50MB",
	}

	err := runPackageSolution(ctx, opts)
	require.NoError(t, err)
	assert.Contains(t, outBuf.String(), "Dry run:")
	assert.Contains(t, outBuf.String(), "stdin-solution@1.0.0")
}

func TestRunPackageSolution_BaseDirOverridesBundleRoot(t *testing.T) {
	t.Parallel()

	// Create solution file in one directory and a separate base-dir
	solDir := t.TempDir()
	baseDir := t.TempDir()
	solFile := filepath.Join(solDir, "solution.yaml")
	content := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: basedir-test
  version: 1.0.0
spec: {}
`
	require.NoError(t, os.WriteFile(solFile, []byte(content), 0o600))

	var buf bytes.Buffer
	ioStreams := terminal.NewIOStreams(nil, &buf, &buf, false)
	w := writer.New(ioStreams, settings.NewCliParams())
	ctx := writer.WithWriter(t.Context(), w)

	opts := &SolutionOptions{
		File:          solFile,
		BaseDir:       baseDir,
		IOStreams:     ioStreams,
		CliParams:     settings.NewCliParams(),
		DryRun:        true,
		BundleMaxSize: "50MB",
	}

	err := runPackageSolution(ctx, opts)
	require.NoError(t, err)
	assert.Contains(t, buf.String(), "Dry run:")
	assert.Contains(t, buf.String(), "basedir-test@1.0.0")
}

func TestRunPackageSolution_StdinImpliesNoBundle(t *testing.T) {
	t.Parallel()

	ioStreams, _, _ := terminal.NewTestIOStreams()
	cliParams := settings.NewCliParams()
	cmd := CommandPackageSolution(cliParams, ioStreams, "build")
	w := writer.New(ioStreams, cliParams)
	ctx := writer.WithWriter(t.Context(), w)
	cmd.SetContext(ctx)
	cmd.SetArgs([]string{"-f", "-"})

	// We can't easily test the full RunE (stdin would be empty),
	// but we can verify that the command creates correctly and the
	// flag description mentions stdin.
	f := cmd.Flags().Lookup("file")
	require.NotNil(t, f)
	assert.Contains(t, f.Usage, "stdin")
}

func TestRunBuildSolution_DirtyTreeWarns(t *testing.T) {
	t.Parallel()

	// Create a git repo with a dirty file.
	dir := t.TempDir()
	runGit := func(args ...string) {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), "git", append([]string{"-C", dir}, args...)...)
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=test", "GIT_AUTHOR_EMAIL=test@test.com",
			"GIT_COMMITTER_NAME=test", "GIT_COMMITTER_EMAIL=test@test.com",
		)
		out, err := cmd.CombinedOutput()
		require.NoError(t, err, "git %v: %s", args, string(out))
	}
	runGit("init", "-b", "main")
	runGit("config", "user.email", "test@test.com")
	runGit("config", "user.name", "test")
	runGit("config", "commit.gpgsign", "false")

	solFile := filepath.Join(dir, "solution.yaml")
	content := "apiVersion: scafctl.io/v1\nkind: Solution\nmetadata:\n  name: dirty-test\n  version: 1.0.0\nspec: {}\n"
	require.NoError(t, os.WriteFile(solFile, []byte(content), 0o600))
	runGit("add", ".")
	runGit("commit", "-m", "initial")

	// Make it dirty.
	require.NoError(t, os.WriteFile(filepath.Join(dir, "extra.txt"), []byte("dirty"), 0o644))

	var buf bytes.Buffer
	ioStreams := terminal.NewIOStreams(nil, &buf, &buf, false)
	w := writer.New(ioStreams, settings.NewCliParams())
	ctx := writer.WithWriter(t.Context(), w)

	opts := &SolutionOptions{
		File:          solFile,
		IOStreams:     ioStreams,
		CliParams:     settings.NewCliParams(),
		DryRun:        true,
		BundleMaxSize: "50MB",
	}

	err := runPackageSolution(ctx, opts)
	require.NoError(t, err)
	assert.Contains(t, buf.String(), "dirty")
}

func TestRunBuildSolution_AllowDirtyProceeds(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	runGit := func(args ...string) {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), "git", append([]string{"-C", dir}, args...)...)
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=test", "GIT_AUTHOR_EMAIL=test@test.com",
			"GIT_COMMITTER_NAME=test", "GIT_COMMITTER_EMAIL=test@test.com",
		)
		out, err := cmd.CombinedOutput()
		require.NoError(t, err, "git %v: %s", args, string(out))
	}
	runGit("init", "-b", "main")
	runGit("config", "user.email", "test@test.com")
	runGit("config", "user.name", "test")
	runGit("config", "commit.gpgsign", "false")

	solFile := filepath.Join(dir, "solution.yaml")
	content := "apiVersion: scafctl.io/v1\nkind: Solution\nmetadata:\n  name: dirty-ok\n  version: 1.0.0\nspec: {}\n"
	require.NoError(t, os.WriteFile(solFile, []byte(content), 0o600))
	runGit("add", ".")
	runGit("commit", "-m", "initial")

	// Make dirty.
	require.NoError(t, os.WriteFile(filepath.Join(dir, "extra.txt"), []byte("dirty"), 0o644))

	var buf bytes.Buffer
	ioStreams := terminal.NewIOStreams(nil, &buf, &buf, false)
	w := writer.New(ioStreams, settings.NewCliParams())
	ctx := writer.WithWriter(t.Context(), w)

	opts := &SolutionOptions{
		File:          solFile,
		IOStreams:     ioStreams,
		CliParams:     settings.NewCliParams(),
		DryRun:        true,
		AllowDirty:    true,
		BundleMaxSize: "50MB",
	}

	err := runPackageSolution(ctx, opts)
	require.NoError(t, err)
	assert.Contains(t, buf.String(), "dirty-ok@1.0.0")
}
