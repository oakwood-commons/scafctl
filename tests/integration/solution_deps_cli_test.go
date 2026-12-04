// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package integration

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/oakwood-commons/scafctl/pkg/solution/builder"
	"github.com/oakwood-commons/scafctl/pkg/solution/bundler"
)

const solutionDepsChildDoc = `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: helper
  version: 1.0.0
spec: {}
`

func solutionDepsParentDoc(alias string) string {
	return `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: parent
  version: 1.0.0
bundle:
  solutions:
    - name: helper
      source:
        path: ./children/helper.yaml
spec:
  workflow:
    actions:
      run:
        provider: solution
        inputs:
          source: ` + alias + "\n"
}

func TestIntegration_BuildSolution_SolutionDependencies(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name         string
		alias        string
		wantExitZero bool
		wantStderr   []string
	}{
		{name: "declared path child", alias: "helper", wantExitZero: true},
		{
			name:       "undeclared alias fails",
			alias:      "helpr",
			wantStderr: []string{`source "helpr" is not declared in bundle.solutions`, `Did you mean "helper"?`},
		},
		{
			name:       "old path source fails with hint",
			alias:      "./children/helper.yaml",
			wantStderr: []string{"is a path, not an alias", "source: helper"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			require.NoError(t, os.MkdirAll(filepath.Join(dir, "children"), 0o755))
			require.NoError(t, os.WriteFile(filepath.Join(dir, "children", "helper.yaml"), []byte(solutionDepsChildDoc), 0o600))
			solPath := filepath.Join(dir, "solution.yaml")
			require.NoError(t, os.WriteFile(solPath, []byte(solutionDepsParentDoc(tt.alias)), 0o600))

			env := isolatedSubprocessEnv(t, t.TempDir(), t.TempDir())
			_, stderr, exitCode := runScafctlWithEnvInDir(t, dir, env,
				"build", "solution", "-f", solPath, "--no-bundle", "--dry-run")
			if tt.wantExitZero {
				assert.Equalf(t, 0, exitCode, "stderr: %s", stderr)
				return
			}
			assert.NotEqual(t, 0, exitCode)
			for _, want := range tt.wantStderr {
				assert.Contains(t, stderr, want)
			}
		})
	}
}

// TestIntegration_RunSolution_SolutionDependencies covers the solution
// provider resolving its source as a bundle.solutions alias at run time.
func TestIntegration_RunSolution_SolutionDependencies(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name         string
		alias        string
		wantExitZero bool
		wantOutput   []string
	}{
		{name: "declared path child runs", alias: "helper", wantExitZero: true},
		{
			name:       "undeclared alias fails",
			alias:      "helpr",
			wantOutput: []string{`source "helpr" is not declared in bundle.solutions`, `Did you mean "helper"?`},
		},
		{
			name:       "old path source fails with migration hint",
			alias:      "./children/helper.yaml",
			wantOutput: []string{"is a path, not an alias", "source: helper"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			require.NoError(t, os.MkdirAll(filepath.Join(dir, "children"), 0o755))
			require.NoError(t, os.WriteFile(filepath.Join(dir, "children", "helper.yaml"), []byte(solutionDepsChildDoc), 0o600))
			solPath := filepath.Join(dir, "solution.yaml")
			require.NoError(t, os.WriteFile(solPath, []byte(solutionDepsParentDoc(tt.alias)), 0o600))

			env := isolatedSubprocessEnv(t, t.TempDir(), t.TempDir())
			stdout, stderr, exitCode := runScafctlWithEnvInDir(t, dir, env,
				"run", "solution", "-f", solPath, "-o", "json")
			if tt.wantExitZero {
				assert.Equalf(t, 0, exitCode, "stderr: %s", stderr)
				return
			}
			assert.NotEqual(t, 0, exitCode)
			for _, want := range tt.wantOutput {
				assert.Contains(t, stdout+stderr, want)
			}
		})
	}
}

// TestIntegration_BuildSolution_VendorsDeclaredSolutions covers declared
// sub-solution vendoring end to end: a short-name child resolved from a remote
// registry is unpacked into its vendored directory, replayed from the lock on
// the next build after a newer version is published, and moved forward (with
// the old directory pruned) by vendor update.
func TestIntegration_BuildSolution_VendorsDeclaredSolutions(t *testing.T) {
	t.Parallel()

	registryAddr, _ := startOCIRegistry(t)
	catalogURL := registryAddr + "/scafctl"

	pubEnv := isolatedCatalogEnv(t)
	pubDir := t.TempDir()
	publish := func(t *testing.T, version string) {
		t.Helper()
		doc := strings.ReplaceAll(solutionDepsChildDoc, "name: helper\n  version: 1.0.0", "name: child-sol\n  version: "+version)
		require.NoError(t, os.WriteFile(filepath.Join(pubDir, "solution.yaml"), []byte(doc), 0o600))
		_, stderr, exitCode := runScafctlWithEnvInDir(t, pubDir, pubEnv,
			"package", "solution", "-f", "solution.yaml", "--skip-tests", "--skip-lint")
		require.Equal(t, 0, exitCode, "package child %s: %s", version, stderr)
		_, stderr, exitCode = runScafctlWithEnv(t, pubEnv,
			"catalog", "push", "solution", "child-sol@"+version, "--catalog", catalogURL, "--insecure")
		require.Equal(t, 0, exitCode, "push child %s: %s", version, stderr)
	}
	publish(t, "1.0.0")

	env := registryCatalogEnv(t, catalogURL)

	solDir := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(solDir, "children"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(solDir, "children", "helper.yaml"), []byte(solutionDepsChildDoc), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(solDir, "solution.yaml"), []byte(`apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: parent
  version: 1.0.0
bundle:
  solutions:
    - name: child-sol
      version: ^1.0.0
    - name: helper
      source:
        path: ./children/helper.yaml
spec:
  workflow:
    actions:
      child:
        provider: solution
        inputs:
          source: child-sol
      help:
        provider: solution
        inputs:
          source: helper
`), 0o600))
	lockPath := filepath.Join(solDir, "solution.lock")
	v100Dir := filepath.Join(solDir, ".scafctl", "vendor", "child-sol@1.0.0")
	v110Dir := filepath.Join(solDir, ".scafctl", "vendor", "child-sol@1.1.0")

	// 1. The first build resolves child-sol from the registry and vendors it.
	stdout, stderr, exitCode := runScafctlWithEnvInDir(t, solDir, env,
		"package", "solution", "-f", "solution.yaml", "--skip-tests", "-o", "json")
	require.Equal(t, 0, exitCode, "package parent: out=%s err=%s", stdout, stderr)
	assert.Contains(t, stderr, "Vendored 2 sub-solution(s)")
	assert.FileExists(t, filepath.Join(v100Dir, "solution.yaml"))
	var report builder.PackageReport
	require.NoError(t, json.Unmarshal([]byte(stdout), &report))
	require.NotNil(t, report.Bundle)
	require.Len(t, report.Bundle.VendoredSolutions, 2)

	lock, err := bundler.LoadLockFile(lockPath)
	require.NoError(t, err)
	child := lock.Solutions["child-sol"]
	assert.Equal(t, "1.0.0", child.Version)
	assert.Equal(t, "solutions-remote", child.ResolvedFrom)
	assert.Equal(t, ".scafctl/vendor/child-sol@1.0.0/", child.VendoredAt)
	assert.NotEmpty(t, lock.Solutions["helper"].Digest)

	// 2. A newer published version does not move a locked build.
	publish(t, "1.1.0")
	stdout, stderr, exitCode = runScafctlWithEnvInDir(t, solDir, env,
		"package", "solution", "-f", "solution.yaml", "--skip-tests", "--version", "1.0.1")
	require.Equal(t, 0, exitCode, "rebuild parent: %s", stderr)
	assert.Contains(t, stdout+stderr, "from lock")
	lock, err = bundler.LoadLockFile(lockPath)
	require.NoError(t, err)
	assert.Equal(t, "1.0.0", lock.Solutions["child-sol"].Version)

	// 3. vendor update previews, then moves child-sol forward and prunes 1.0.0.
	stdout, stderr, exitCode = runScafctlWithEnvInDir(t, solDir, env, "vendor", "update", "--dry-run", "-o", "json")
	require.Equal(t, 0, exitCode, "vendor update dry run: out=%s err=%s", stdout, stderr)
	var dry bundler.VendorUpdateResult
	require.NoError(t, json.Unmarshal([]byte(stdout), &dry))
	assert.Equal(t, 1, dry.UpdateCount)
	assert.DirExists(t, v100Dir)

	_, stderr, exitCode = runScafctlWithEnvInDir(t, solDir, env, "vendor", "update")
	require.Equal(t, 0, exitCode, "vendor update: %s", stderr)
	lock, err = bundler.LoadLockFile(lockPath)
	require.NoError(t, err)
	assert.Equal(t, "1.1.0", lock.Solutions["child-sol"].Version)
	assert.FileExists(t, filepath.Join(v110Dir, "solution.yaml"))
	assert.NoDirExists(t, v100Dir)
}

// registryCatalogEnv returns an isolated XDG environment whose config adds
// the OCI catalog at catalogURL as the solutions-remote catalog.
func registryCatalogEnv(t *testing.T, catalogURL string) map[string]string {
	t.Helper()
	xdgRoot := t.TempDir()
	cfgDir := filepath.Join(xdgRoot, "config", "scafctl")
	require.NoError(t, os.MkdirAll(cfgDir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(cfgDir, "config.yaml"), []byte(fmt.Sprintf(`catalogs:
  - name: local
    type: filesystem
  - name: solutions-remote
    type: oci
    url: oci://%s
    insecure: true
    artifactKinds:
      - solution
settings:
  disableOfficialCatalog: true
`, catalogURL)), 0o600))
	return map[string]string{
		"XDG_CONFIG_HOME": filepath.Join(xdgRoot, "config"),
		"XDG_DATA_HOME":   filepath.Join(xdgRoot, "data"),
		"XDG_CACHE_HOME":  filepath.Join(xdgRoot, "cache"),
	}
}

// TestIntegration_BuildSolution_NestedChildLocks builds parent -> mid-sol ->
// leaf-sol, each from the registry, and checks the parent lock carries
// mid-sol's published lock (with its own leaf-sol pin) unchanged.
func TestIntegration_BuildSolution_NestedChildLocks(t *testing.T) {
	t.Parallel()

	registryAddr, _ := startOCIRegistry(t)
	catalogURL := registryAddr + "/scafctl"
	pubEnv := registryCatalogEnv(t, catalogURL)

	publish := func(t *testing.T, name, doc string) {
		t.Helper()
		dir := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(dir, "solution.yaml"), []byte(doc), 0o600))
		_, stderr, exitCode := runScafctlWithEnvInDir(t, dir, pubEnv,
			"package", "solution", "-f", "solution.yaml", "--skip-tests", "--skip-lint")
		require.Equal(t, 0, exitCode, "package %s: %s", name, stderr)
		_, stderr, exitCode = runScafctlWithEnv(t, pubEnv,
			"catalog", "push", "solution", name+"@1.0.0", "--catalog", catalogURL, "--insecure")
		require.Equal(t, 0, exitCode, "push %s: %s", name, stderr)
	}
	dependsOn := func(name, dep string) string {
		return `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: ` + name + `
  version: 1.0.0
bundle:
  solutions:
    - name: ` + dep + `
      version: ^1.0.0
spec:
  workflow:
    actions:
      run:
        provider: solution
        inputs:
          source: ` + dep + "\n"
	}
	publish(t, "leaf-sol", strings.ReplaceAll(solutionDepsChildDoc, "name: helper", "name: leaf-sol"))
	publish(t, "mid-sol", dependsOn("mid-sol", "leaf-sol"))

	solDir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(solDir, "solution.yaml"), []byte(dependsOn("parent", "mid-sol")), 0o600))
	_, stderr, exitCode := runScafctlWithEnvInDir(t, solDir, registryCatalogEnv(t, catalogURL),
		"package", "solution", "-f", "solution.yaml", "--skip-tests")
	require.Equal(t, 0, exitCode, "package parent: %s", stderr)

	lock, err := bundler.LoadLockFile(filepath.Join(solDir, "solution.lock"))
	require.NoError(t, err)
	mid := lock.Solutions["mid-sol"]
	assert.Equal(t, "1.0.0", mid.Version)
	assert.Equal(t, "solutions-remote", mid.ResolvedFrom)
	require.NotNil(t, mid.Lock, "mid-sol's published lock is copied")
	assert.NotEmpty(t, mid.Lock.Digest)
	leaf, ok := mid.Lock.Solutions["leaf-sol"]
	require.True(t, ok, "mid-sol's lock pins leaf-sol")
	assert.Equal(t, "1.0.0", leaf.Version)
	assert.Equal(t, ".scafctl/vendor/leaf-sol@1.0.0/", leaf.VendoredAt, "nested paths stay relative to mid-sol")
	assert.NotContains(t, lock.Solutions, "leaf-sol", "grandchildren are not flattened into the parent")
	assert.FileExists(t, filepath.Join(solDir, ".scafctl", "vendor", "mid-sol@1.0.0", ".scafctl", "vendor", "leaf-sol@1.0.0", "solution.yaml"))
}

// TestIntegration_RunSolution_EnsuresSubSolutionsUpFront covers the up-front
// ensure: an invalid sub-solution (here a path child declaring its own
// sub-solutions) fails the run before the root's first action writes
// anything.
func TestIntegration_RunSolution_EnsuresSubSolutionsUpFront(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "children"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "children", "helper.yaml"), []byte(`apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: helper
  version: 1.0.0
bundle:
  solutions:
    - name: grand
      source:
        path: ./missing.yaml
spec:
  workflow:
    actions:
      run:
        provider: solution
        inputs:
          source: grand
`), 0o600))
	marker := filepath.Join(dir, "marker.txt")
	solPath := filepath.Join(dir, "solution.yaml")
	require.NoError(t, os.WriteFile(solPath, []byte(`apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: parent
  version: 1.0.0
bundle:
  solutions:
    - name: helper
      source:
        path: ./children/helper.yaml
spec:
  workflow:
    actions:
      mark:
        provider: file
        inputs:
          operation: write
          path: `+marker+`
          content: ran
      run:
        provider: solution
        dependsOn: [mark]
        inputs:
          source: helper
`), 0o600))

	env := isolatedSubprocessEnv(t, t.TempDir(), t.TempDir())
	stdout, stderr, exitCode := runScafctlWithEnvInDir(t, dir, env, "run", "solution", "-f", solPath, "-o", "json")
	assert.NotEqual(t, 0, exitCode)
	assert.Contains(t, stdout+stderr, "sub-solution helper: ")
	assert.Contains(t, stdout+stderr, "A path child cannot have sub-solutions")
	assert.NoFileExists(t, marker, "the root must not run when a sub-solution is invalid")
}

func TestIntegration_BuildSolution_DeclaredRegistryNotConfigured(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	solPath := filepath.Join(dir, "solution.yaml")
	require.NoError(t, os.WriteFile(solPath, []byte(`apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: parent
  version: 1.0.0
bundle:
  solutions:
    - name: child
      version: ^1.0.0
      source:
        registry: registry.invalid/acme
spec:
  workflow:
    actions:
      run:
        provider: solution
        inputs:
          source: child
`), 0o600))

	env := isolatedSubprocessEnv(t, t.TempDir(), t.TempDir())
	_, stderr, exitCode := runScafctlWithEnvInDir(t, dir, env, "package", "solution", "-f", solPath, "--skip-tests", "--dry-run")
	assert.NotEqual(t, 0, exitCode)
	assert.Contains(t, stderr, `source.registry "registry.invalid/acme" is not a configured catalog`)
}
