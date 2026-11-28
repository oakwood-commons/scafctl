// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package integration

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func writeCatalogConfig(t *testing.T, env map[string]string, registryAddr string) {
	t.Helper()
	cfgBase := env["XDG_CONFIG_HOME"]
	require.NotEmpty(t, cfgBase)
	cfgDir := filepath.Join(cfgBase, "scafctl")
	require.NoError(t, os.MkdirAll(cfgDir, 0o755))

	cfgYAML := "settings:\n" +
		"  defaultCatalog: team\n" +
		"  disableOfficialCatalog: true\n" +
		"catalogs:\n" +
		"  - name: team\n" +
		"    type: oci\n" +
		"    url: oci://" + registryAddr + "/scafctl\n" +
		"    insecure: true\n"
	require.NoError(t, os.WriteFile(filepath.Join(cfgDir, "config.yaml"), []byte(cfgYAML), 0o600))
}

func TestIntegration_CatalogConsistency_ListInspectPullSearchDelete(t *testing.T) {
	t.Parallel()

	registryAddr, _ := startOCIRegistry(t)

	// 1. Author environment: build solution, push to remote registry, and publish index.
	authorEnv := isolatedCatalogEnv(t)
	writeCatalogConfig(t, authorEnv, registryAddr)

	_, stderr, code := runScafctlWithEnv(t, authorEnv, "package", "solution", "-f", "examples/resolver-demo.yaml", "--version", "1.0.0")
	require.Equal(t, 0, code, "package failed: %s", stderr)

	_, stderr, code = runScafctlWithEnv(t, authorEnv, "catalog", "push", "resolver-demo@1.0.0", "-k", "solution", "--insecure")
	require.Equal(t, 0, code, "push with -k failed: %s", stderr)

	// 2. Consumer environment (empty local catalog, remote configured as default):
	//    catalog list -> catalog inspect <name> resolves from remote chain without -c!
	consumerEnv := isolatedCatalogEnv(t)
	writeCatalogConfig(t, consumerEnv, registryAddr)

	listOut, stderr, code := runScafctlWithEnv(t, consumerEnv, "catalog", "list", "-o", "json")
	require.Equal(t, 0, code, "list failed: %s", stderr)
	assert.Contains(t, listOut, `"name": "resolver-demo"`)
	assert.Contains(t, listOut, `"catalog": "team"`)

	// Positional [name] on catalog list works and conflicts cleanly when combined with --name.
	posListOut, stderr, code := runScafctlWithEnv(t, consumerEnv, "catalog", "list", "resolver-demo", "-o", "json")
	require.Equal(t, 0, code, "positional list failed: %s", stderr)
	assert.Contains(t, posListOut, `"name": "resolver-demo"`)

	_, conflictErr, code := runScafctlWithEnv(t, consumerEnv, "catalog", "list", "resolver-demo", "--name", "other")
	assert.Equal(t, exitcode.InvalidInput, code)
	assert.Contains(t, conflictErr, "cannot specify both positional artifact name")

	// catalog inspect <name> finds the remote artifact via the default catalog chain,
	// whereas --local restricts lookup to the empty local catalog.
	inspectOut, stderr, code := runScafctlWithEnv(t, consumerEnv, "catalog", "inspect", "resolver-demo", "-o", "json")
	require.Equal(t, 0, code, "chain inspect failed: %s", stderr)
	assert.Contains(t, inspectOut, `"name": "resolver-demo"`)
	assert.Contains(t, inspectOut, `"catalog": "team"`)

	_, localErr, code := runScafctlWithEnv(t, consumerEnv, "catalog", "inspect", "resolver-demo", "--local")
	assert.Equal(t, exitcode.FileNotFound, code)
	assert.Contains(t, localErr, "not found")

	// 3. catalog search works against remote without published index (fallback enumeration),
	//    and also after pushing catalog index, across json/yaml/quiet formats.
	searchOut, stderr, code := runScafctlWithEnv(t, consumerEnv, "catalog", "search", "resolver", "-o", "json")
	require.Equal(t, 0, code, "search fallback failed: %s", stderr)
	var searchRows []map[string]any
	require.NoError(t, json.Unmarshal([]byte(searchOut), &searchRows))
	require.Len(t, searchRows, 1)
	assert.Equal(t, "resolver-demo", searchRows[0]["name"])
	assert.Equal(t, "solution", searchRows[0]["kind"])

	_, stderr, code = runScafctlWithEnv(t, authorEnv, "catalog", "index", "push", "--insecure")
	require.Equal(t, 0, code, "index push failed: %s", stderr)

	findYAML, stderr, code := runScafctlWithEnv(t, consumerEnv, "catalog", "find", "resolver", "-k", "solution", "-o", "yaml")
	require.Equal(t, 0, code, "catalog find yaml failed: %s", stderr)
	assert.Contains(t, findYAML, "name: resolver-demo")

	quietOut, _, code := runScafctlWithEnv(t, consumerEnv, "catalog", "search", "no-match-xyz", "-o", "quiet")
	assert.Equal(t, 0, code)
	assert.Empty(t, strings.TrimSpace(quietOut))

	// 4. Short-ref catalog pull resolves across default catalog chain into local catalog.
	pullOut, stderr, code := runScafctlWithEnv(t, consumerEnv, "catalog", "pull", "resolver-demo@1.0.0", "--insecure")
	require.Equal(t, 0, code, "short-ref pull failed: %s", stderr)
	assert.Contains(t, pullOut+stderr, "Pulled resolver-demo@1.0.0")

	// Verify --origin filter on catalog list distinguishes pulled (and pulled:<catalog>) vs built.
	pulledListOut, stderr, code := runScafctlWithEnv(t, consumerEnv, "catalog", "list", "--origin", "pulled", "-o", "json")
	require.Equal(t, 0, code, "list --origin pulled failed: %s", stderr)
	assert.Contains(t, pulledListOut, "resolver-demo")

	pulledTeamOut, stderr, code := runScafctlWithEnv(t, consumerEnv, "catalog", "list", "--origin", "pulled:team", "-o", "json")
	require.Equal(t, 0, code, "list --origin pulled:team failed: %s", stderr)
	assert.Contains(t, pulledTeamOut, "resolver-demo")

	builtListOut, stderr, code := runScafctlWithEnv(t, consumerEnv, "catalog", "list", "--origin", "built", "-o", "json")
	require.Equal(t, 0, code, "list --origin built failed: %s", stderr)
	assert.Equal(t, "[]", strings.TrimSpace(builtListOut))

	// 5. catalog save with -k works on local catalog.
	tarFile := filepath.Join(t.TempDir(), "resolver-demo.tar")
	saveOut, stderr, code := runScafctlWithEnv(t, consumerEnv, "catalog", "save", "resolver-demo@1.0.0", "-k", "solution", "--output-file", tarFile, "-o", "json")
	require.Equal(t, 0, code, "save -k failed: %s", stderr)
	assert.Contains(t, saveOut, `"kind": "solution"`)
	assert.FileExists(t, tarFile)

	// 6. SAFETY GUARDRAIL: short-ref catalog delete without -c deletes ONLY from local catalog
	//    and leaves the remote registry artifact intact!
	delOut, stderr, code := runScafctlWithEnv(t, consumerEnv, "catalog", "delete", "resolver-demo@1.0.0")
	require.Equal(t, 0, code, "local short-ref delete failed: %s", stderr)
	assert.Contains(t, delOut+stderr, "Deleted resolver-demo@1.0.0 from local catalog")

	// Local is now gone (--local returns FileNotFound), while remote still has it!
	_, _, code = runScafctlWithEnv(t, consumerEnv, "catalog", "inspect", "resolver-demo@1.0.0", "--local")
	assert.Equal(t, exitcode.FileNotFound, code)

	remoteStillThere, stderr, code := runScafctlWithEnv(t, consumerEnv, "catalog", "inspect", "resolver-demo@1.0.0", "-c", "team", "-o", "json")
	require.Equal(t, 0, code, "remote artifact must remain untouched after local short-ref delete: %s", stderr)
	assert.Contains(t, remoteStillThere, `"name": "resolver-demo"`)

	// 7. catalog attach auto-resolves kind on remote when -k is omitted.
	sbomPath := filepath.Join(t.TempDir(), "sbom.spdx.json")
	require.NoError(t, os.WriteFile(sbomPath, []byte(`{"spdxVersion":"SPDX-2.3"}`), 0o600))
	attachOut, stderr, code := runScafctlWithEnv(t, consumerEnv, "catalog", "attach", "resolver-demo@1.0.0", "-f", sbomPath, "-t", "application/spdx+json", "-c", "team", "--insecure")
	require.Equal(t, 0, code, "attach without -k failed: %s", stderr)
	assert.Contains(t, attachOut+stderr, "Attached application/spdx+json")

	// 8. catalog --help clearly distinguishes local and remote operations.
	helpOut, _, code := runScafctl(t, "catalog", "--help")
	assert.Equal(t, 0, code)
	assert.Contains(t, helpOut, "local and remote")
	assert.Contains(t, helpOut, "search")
}
