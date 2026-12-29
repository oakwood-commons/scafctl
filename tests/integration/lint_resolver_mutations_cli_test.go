// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package integration

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/Masterminds/semver/v3"
	"github.com/google/jsonschema-go/jsonschema"
	"github.com/oakwood-commons/scafctl/pkg/paths"
	"github.com/oakwood-commons/scafctl/pkg/plugin"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/provider/schemahelper"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegration_Lint_ResolverMutations(t *testing.T) {
	t.Parallel()

	t.Run("write-operation-in-resolver errors in resolvers and passes in workflow actions", func(t *testing.T) {
		t.Parallel()
		tmpDir := t.TempDir()
		badFile := filepath.Join(tmpDir, "bad.yaml")
		require.NoError(t, os.WriteFile(badFile, []byte(`apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: resolver-write-op
  version: 1.0.0
spec:
  resolvers:
    delFile:
      description: delete in resolver
      resolve:
        with:
          - provider: file
            inputs:
              operation: delete
              path: ./tmp.txt
    writeTree:
      description: write-tree in resolver
      resolve:
        with:
          - provider: file
            inputs:
              operation: write-tree
              basePath: ./out
              entries: []
`), 0o600))

		stdout, _, exitCode := runScafctl(t, "validate", "solution", "-f", badFile, "-o", "json")
		assert.Equal(t, 2, exitCode)

		var lintOut struct {
			ErrorCount int `json:"errorCount"`
			Findings   []struct {
				RuleName string `json:"ruleName"`
				Severity string `json:"severity"`
				Location string `json:"location"`
			} `json:"findings"`
		}
		require.NoError(t, json.Unmarshal([]byte(stdout), &lintOut))
		assert.Equal(t, 2, lintOut.ErrorCount)

		var locs []string
		for _, f := range lintOut.Findings {
			if f.RuleName == "write-operation-in-resolver" {
				assert.Equal(t, "error", f.Severity)
				locs = append(locs, f.Location)
			}
		}
		assert.Equal(t, []string{
			"resolvers.delFile.resolve.with[0].inputs.operation",
			"resolvers.writeTree.resolve.with[0].inputs.operation",
		}, locs)

		goodFile := filepath.Join(tmpDir, "good.yaml")
		require.NoError(t, os.WriteFile(goodFile, []byte(`apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: action-write-op
  version: 1.0.0
spec:
  workflow:
    actions:
      cleanup:
        description: delete in workflow action
        provider: file
        inputs:
          operation: delete
          path: ./tmp.txt
`), 0o600))

		_, _, goodCode := runScafctl(t, "validate", "solution", "-f", goodFile, "-o", "quiet")
		assert.Equal(t, 0, goodCode)
	})

	t.Run("http-mutating-in-resolver warns on mutating methods and skips GraphQL queries and suppressions", func(t *testing.T) {
		t.Parallel()
		tmpDir := t.TempDir()
		solFile := filepath.Join(tmpDir, "http-mutations.yaml")
		require.NoError(t, os.WriteFile(solFile, []byte(`apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: resolver-http-mutations
  version: 1.0.0
spec:
  resolvers:
    delItem:
      description: HTTP DELETE in resolver
      resolve:
        with:
          - provider: http
            inputs:
              url: https://api.example.com/items/1
              method: DELETE
    gqlMutation:
      description: GraphQL mutation over POST
      resolve:
        with:
          - provider: http
            inputs:
              url: https://api.example.com/graphql
              method: POST
              body: '{"query":"mutation { deleteItem(id: 1) { ok } }"}'
    restPost:
      description: generic REST POST
      resolve:
        with:
          - provider: http
            inputs:
              url: https://api.example.com/items
              method: POST
              body: '{"name":"widget"}'
    gqlQuery:
      description: read-only GraphQL query over POST
      resolve:
        with:
          - provider: http
            inputs:
              url: https://api.example.com/graphql
              method: POST
              body:
                query: "{ viewer { login } }"
    # scafctl-lint-ignore: http-mutating-in-resolver
    suppressedPost:
      description: suppressed RPC POST
      resolve:
        with:
          - provider: http
            inputs:
              url: https://api.example.com/search
              method: POST
              body: '{"filter":"open"}'
`), 0o600))

		stdout, _, exitCode := runScafctl(t, "validate", "solution", "-f", solFile, "-o", "json")
		assert.Equal(t, 0, exitCode, "warning-only validation should exit 0 without --strict")

		var lintOut struct {
			ErrorCount int `json:"errorCount"`
			WarnCount  int `json:"warnCount"`
			Findings   []struct {
				RuleName string `json:"ruleName"`
				Severity string `json:"severity"`
				Location string `json:"location"`
			} `json:"findings"`
		}
		require.NoError(t, json.Unmarshal([]byte(stdout), &lintOut))
		assert.Equal(t, 0, lintOut.ErrorCount)

		var warnLocs []string
		for _, f := range lintOut.Findings {
			assert.NotEqual(t, "unused-suppression", f.RuleName)
			if f.RuleName == "http-mutating-in-resolver" {
				assert.Equal(t, "warning", f.Severity)
				warnLocs = append(warnLocs, f.Location)
			}
		}
		assert.Equal(t, []string{
			"resolvers.delItem.resolve.with[0].inputs.method",
			"resolvers.gqlMutation.resolve.with[0].inputs.method",
			"resolvers.restPost.resolve.with[0].inputs.method",
		}, warnLocs)

		_, _, strictCode := runScafctl(t, "validate", "solution", "-f", solFile, "--strict", "-o", "quiet")
		assert.Equal(t, 2, strictCode)

		cleanGQL := filepath.Join(tmpDir, "clean-gql.yaml")
		require.NoError(t, os.WriteFile(cleanGQL, []byte(`apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: clean-graphql-query
  version: 1.0.0
spec:
  resolvers:
    viewer:
      description: GraphQL query
      resolve:
        with:
          - provider: http
            inputs:
              url: https://api.example.com/graphql
              method: POST
              body:
                query: "query GetViewer { viewer { login } }"
`), 0o600))

		_, _, strictCleanCode := runScafctl(t, "validate", "solution", "-f", cleanGQL, "--strict", "-o", "quiet")
		assert.Equal(t, 0, strictCleanCode)
	})

	t.Run("validate rules explains new rules", func(t *testing.T) {
		t.Parallel()

		for _, tc := range []struct {
			rule     string
			severity string
		}{
			{rule: "write-operation-in-resolver", severity: "error"},
			{rule: "http-mutating-in-resolver", severity: "warning"},
		} {
			stdout, _, exitCode := runScafctl(t, "validate", "rules", tc.rule, "-o", "json")
			assert.Equal(t, 0, exitCode)
			var meta struct {
				Rule        string `json:"rule"`
				Severity    string `json:"severity"`
				Category    string `json:"category"`
				Description string `json:"description"`
				Why         string `json:"why"`
				Fix         string `json:"fix"`
			}
			require.NoError(t, json.Unmarshal([]byte(stdout), &meta))
			assert.Equal(t, tc.rule, meta.Rule)
			assert.Equal(t, tc.severity, meta.Severity)
			assert.Equal(t, "provider", meta.Category)
			assert.NotEmpty(t, meta.Description)
			assert.NotEmpty(t, meta.Why)
			assert.NotEmpty(t, meta.Fix)
		}
	})

	t.Run("validate solution and lsp reuse DescriptorCache offline without spawning plugin", func(t *testing.T) {
		t.Parallel()

		tmpRoot := t.TempDir()
		cacheHome := filepath.Join(tmpRoot, "xdg-cache")
		configHome := filepath.Join(tmpRoot, "xdg-config")
		dataHome := filepath.Join(tmpRoot, "xdg-data")
		require.NoError(t, os.MkdirAll(configHome, 0o700))

		pluginCacheDir := filepath.Join(cacheHome, "scafctl", paths.PluginCacheDirName)
		schemaCacheDir := filepath.Join(cacheHome, "scafctl", paths.ProviderSchemaCacheDirName)

		pCache := plugin.NewCache(pluginCacheDir)
		stubBin, err := pCache.Put("acme-cached", "1.0.0", plugin.CurrentPlatform(), []byte("not-a-valid-binary"))
		require.NoError(t, err)

		descCache := plugin.NewDescriptorCache(schemaCacheDir, 0)
		require.NoError(t, descCache.PutForBinary("acme-cached", stubBin, provider.Descriptor{
			Name:            "acme-cached",
			APIVersion:      "v1",
			Version:         semver.MustParse("1.0.0"),
			Description:     "Offline cached plugin",
			Capabilities:    []provider.Capability{provider.CapabilityFrom, provider.CapabilityAction},
			WriteOperations: []string{"apply"},
			Schema: schemahelper.ObjectSchema([]string{"operation"}, map[string]*jsonschema.Schema{
				"operation": schemahelper.StringProp("Operation", schemahelper.WithEnum("read", "apply")),
			}),
		}))

		solPath := filepath.Join(tmpRoot, "cached.yaml")
		solContent := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: offline-descriptor-cache
  version: 1.0.0
bundle:
  plugins:
    - name: acme-cached
      kind: provider
      version: "^1.0.0"
spec:
  resolvers:
    op:
      description: cached write op and unknown input
      resolve:
        with:
          - provider: acme-cached
            inputs:
              operation: apply
              bogusInput: nope
`
		require.NoError(t, os.WriteFile(solPath, []byte(solContent), 0o600))

		env := map[string]string{
			"XDG_CACHE_HOME":  cacheHome,
			"XDG_CONFIG_HOME": configHome,
			"XDG_DATA_HOME":   dataHome,
		}
		stdout, _, exitCode := runScafctlWithEnv(t, env, "validate", "solution", "-f", solPath, "-o", "json")
		assert.Equal(t, 2, exitCode)
		assert.Contains(t, stdout, "write-operation-in-resolver")
		assert.Contains(t, stdout, "unknown-provider-input")
		assert.NotContains(t, stdout, "missing-provider")

		// Verify version pin mismatch gracefully skips cached descriptor.
		mismatchPath := filepath.Join(tmpRoot, "mismatch.yaml")
		require.NoError(t, os.WriteFile(mismatchPath, []byte(`apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: offline-descriptor-mismatch
  version: 1.0.0
bundle:
  plugins:
    - name: acme-cached
      kind: provider
      version: "^2.0.0"
spec:
  resolvers:
    op:
      description: uncached version
      resolve:
        with:
          - provider: acme-cached
            inputs:
              operation: apply
              bogusInput: nope
`), 0o600))
		mismatchOut, _, mismatchCode := runScafctlWithEnv(t, env, "validate", "solution", "-f", mismatchPath, "-o", "json")
		assert.Equal(t, 0, mismatchCode)
		assert.NotContains(t, mismatchOut, "write-operation-in-resolver")
		assert.NotContains(t, mismatchOut, "unknown-provider-input")

		// Verify `scafctl lsp` publishes the same offline DescriptorCache diagnostics
		// and honors `--deny-providers` passed on the CLI root command context.
		lspOut := runLSPSessionWithEnv(t, env, solContent)
		assert.Contains(t, lspOut, "write-operation-in-resolver")
		assert.Contains(t, lspOut, "unknown-provider-input")

		deniedLspOut := runLSPSessionWithEnv(t, env, solContent, "--deny-providers", "acme-cached")
		assert.Contains(t, deniedLspOut, "textDocument/publishDiagnostics")
		assert.NotContains(t, deniedLspOut, "write-operation-in-resolver")
		assert.NotContains(t, deniedLspOut, "unknown-provider-input")
	})
}

func runLSPSessionWithEnv(t *testing.T, env map[string]string, docText string, extraArgs ...string) string {
	t.Helper()

	frames := [][]byte{
		lspFrame(t, map[string]any{"jsonrpc": "2.0", "id": 1, "method": "initialize", "params": map[string]any{"capabilities": map[string]any{}}}),
		lspFrame(t, map[string]any{"jsonrpc": "2.0", "method": "initialized", "params": map[string]any{}}),
		lspFrame(t, map[string]any{"jsonrpc": "2.0", "method": "textDocument/didOpen", "params": map[string]any{
			"textDocument": map[string]any{"uri": lspSessionURI, "languageId": "yaml", "version": 1, "text": docText},
		}}),
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	args := append([]string{"lsp"}, extraArgs...)
	cmd := exec.CommandContext(ctx, binaryPath, args...)
	cmd.Dir = findProjectRoot()
	cmdEnv := append([]string{}, os.Environ()...)
	for k, v := range env {
		cmdEnv = append(cmdEnv, k+"="+v)
	}
	cmd.Env = cmdEnv
	stdin, err := cmd.StdinPipe()
	require.NoError(t, err)
	out := &lockedBuffer{}
	cmd.Stdout = out
	require.NoError(t, cmd.Start())

	for _, m := range frames {
		_, werr := stdin.Write(m)
		require.NoError(t, werr)
	}

	const (
		quiet   = 400 * time.Millisecond
		maxWait = 8 * time.Second
		tick    = 20 * time.Millisecond
	)
	start := time.Now()
	lastLen := -1
	lastChange := time.Now()
	for time.Since(start) < maxWait {
		cur := len(out.String())
		if cur != lastLen {
			lastLen = cur
			lastChange = time.Now()
		} else if cur > 0 && time.Since(lastChange) >= quiet {
			break
		}
		time.Sleep(tick)
	}

	_ = stdin.Close()
	_ = cmd.Process.Kill()
	_ = cmd.Wait()
	return out.String()
}
