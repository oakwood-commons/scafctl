// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package integration

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/cmd/scafctl"
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/secrets"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	zkeyring "github.com/zalando/go-keyring"
	"gopkg.in/yaml.v3"
)

func TestIntegration_SecretsCLIConsistency(t *testing.T) {
	zkeyring.MockInitWithError(zkeyring.ErrUnsupportedPlatform)

	tmpDir := t.TempDir()
	cfgPath := filepath.Join(tmpDir, "config.yaml")
	cfgYAML := `settings:
  disableOfficialCatalog: true
  disableThirdPartyAuthHandlers: true
  requireSecureKeyring: false
  noColor: true
`
	require.NoError(t, os.WriteFile(cfgPath, []byte(cfgYAML), 0o600))

	dataHome := filepath.Join(tmpDir, "data")
	t.Setenv("XDG_DATA_HOME", dataHome)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(tmpDir, "cfg"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(tmpDir, "cache"))
	t.Setenv("SCAFCTL_SECRETS_DIR", filepath.Join(dataHome, "scafctl", "secrets"))
	t.Setenv("SCAFCTL_SECRET_KEY", base64.StdEncoding.EncodeToString(bytes.Repeat([]byte("s"), 32)))
	t.Setenv("SCAFCTL_REQUIRE_SECURE_KEYRING", "false")
	t.Setenv("GITHUB_ACTIONS", "false")
	t.Setenv("MYCLI_SECRET_KEY", "")
	t.Setenv("MYCLI_SECRETS_DIR", "")
	t.Setenv("MYCLI_REQUIRE_SECURE_KEYRING", "")

	runCLI := func(stdin string, args ...string) (string, string, int) {
		t.Helper()
		var outBuf, errBuf bytes.Buffer
		exitCode := 0
		rootCmd, cleanup := scafctl.Root(&scafctl.RootOptions{
			ConfigPath: cfgPath,
			ExitFunc:   func(c int) { exitCode = c },
			IOStreams: &terminal.IOStreams{
				In:     io.NopCloser(strings.NewReader(stdin)),
				Out:    &outBuf,
				ErrOut: &errBuf,
			},
		})
		defer cleanup()
		rootCmd.SetArgs(args)
		err := rootCmd.Execute()
		if err != nil && exitCode == 0 {
			exitCode = exitcode.GetCode(err)
		}
		return outBuf.String(), errBuf.String(), exitCode
	}

	// 1. Empty store: `secrets list -o json` and `secrets ls -o yaml` emit valid [] on stdout and nothing on stdout from human warnings.
	jsonOut, jsonErr, code := runCLI("", "secrets", "list", "-o", "json")
	require.Equal(t, 0, code, "stderr: %s", jsonErr)
	var emptyItems []secrets.SecretListItem
	require.NoError(t, json.Unmarshal([]byte(jsonOut), &emptyItems), "stdout: %q", jsonOut)
	assert.Empty(t, emptyItems)
	assert.Empty(t, jsonErr)

	yamlOut, yamlErr, code := runCLI("", "secrets", "ls", "-o", "yaml")
	require.Equal(t, 0, code, "stderr: %s", yamlErr)
	require.NoError(t, yaml.Unmarshal([]byte(yamlOut), &emptyItems))
	assert.Empty(t, emptyItems)

	humanOut, humanErr, code := runCLI("", "secrets", "list")
	require.Equal(t, 0, code)
	assert.NotContains(t, humanOut, "No secrets found")
	assert.Contains(t, humanErr, "No secrets found.")

	// 2. Set secret via non-TTY io.Reader stdin and via --value.
	_, setErr, code := runCLI("piped-val", "secrets", "set", "piped-secret")
	require.Equal(t, 0, code, "stderr: %s", setErr)

	_, setErr, code = runCLI("", "secrets", "set", "api-token", "--value", "tok-123")
	require.Equal(t, 0, code, "stderr: %s", setErr)

	// 3. `secrets get` validates -o before writing any secret bytes.
	badGetOut, _, badGetCode := runCLI("", "secrets", "get", "api-token", "-o", "table")
	assert.Equal(t, exitcode.InvalidInput, badGetCode)
	assert.Empty(t, badGetOut, "invalid -o must never print decrypted secret bytes")

	quietGetOut, _, quietGetCode := runCLI("", "secrets", "get", "api-token", "-o", "quiet")
	assert.Equal(t, 0, quietGetCode)
	assert.Empty(t, quietGetOut)

	rawGetOut, _, rawGetCode := runCLI("", "secrets", "get", "piped-secret", "--no-newline")
	assert.Equal(t, 0, rawGetCode)
	assert.Equal(t, "piped-val", rawGetOut)

	// 4. `secrets list` returns sorted items and supports -w and -e CEL filtering.
	listOut, listErr, code := runCLI("", "secrets", "ls", "-o", "json")
	require.Equal(t, 0, code, "stderr: %s", listErr)
	var listed []secrets.SecretListItem
	require.NoError(t, json.Unmarshal([]byte(listOut), &listed))
	assert.Equal(t, []secrets.SecretListItem{
		{Name: "api-token", Type: "user"},
		{Name: "piped-secret", Type: "user"},
	}, listed)

	filteredOut, _, code := runCLI("", "secrets", "list", "-w", `_.name == "api-token"`, "-o", "json")
	require.Equal(t, 0, code)
	require.NoError(t, json.Unmarshal([]byte(filteredOut), &listed))
	require.Len(t, listed, 1)
	assert.Equal(t, "api-token", listed[0].Name)

	exprOut, _, code := runCLI("", "secrets", "list", "-e", `_.map(x, x.name)`, "-o", "json")
	require.Equal(t, 0, code)
	var exprNames []string
	require.NoError(t, json.Unmarshal([]byte(exprOut), &exprNames))
	assert.Equal(t, []string{"api-token", "piped-secret"}, exprNames)

	// 5. `secrets exists` and `secrets delete` exit codes.
	_, _, existsCode := runCLI("", "secrets", "exists", "api-token")
	assert.Equal(t, 0, existsCode)

	_, _, missingExistsCode := runCLI("", "secrets", "exists", "does-not-exist")
	assert.Equal(t, exitcode.FileNotFound, missingExistsCode)

	_, _, missingDelCode := runCLI("", "secrets", "delete", "does-not-exist")
	assert.Equal(t, exitcode.FileNotFound, missingDelCode)

	_, _, ignoreDelCode := runCLI("", "secrets", "delete", "does-not-exist", "--ignore-not-found")
	assert.Equal(t, 0, ignoreDelCode)

	// 6. `secrets import -f <file>` and mutual-exclusion check.
	importFixture := filepath.Join(tmpDir, "import-fixture.yaml")
	fixtureYAML := `version: "1"
exportedAt: "2026-01-01T00:00:00Z"
secrets:
  - name: imported-secret
    value: imported-val
`
	require.NoError(t, os.WriteFile(importFixture, []byte(fixtureYAML), 0o600))

	_, _, bothCode := runCLI("", "secrets", "import", importFixture, "-f", importFixture)
	assert.Equal(t, exitcode.InvalidInput, bothCode)

	_, impErr, impCode := runCLI("", "secrets", "import", "-f", importFixture)
	require.Equal(t, 0, impCode, "stderr: %s", impErr)

	impVal, _, impGetCode := runCLI("", "secrets", "get", "imported-secret", "--no-newline")
	require.Equal(t, 0, impGetCode)
	assert.Equal(t, "imported-val", impVal)
}

func TestIntegration_SecretsEmbedderIsolation(t *testing.T) {
	zkeyring.MockInitWithError(zkeyring.ErrUnsupportedPlatform)
	// Anchor default application name via a default Root(nil) invocation first so
	// subsequent custom BinaryName Root() calls cannot alter process-wide XDG defaults
	// when tests run in shuffled order.
	_, anchorCleanup := scafctl.Root(nil)
	anchorCleanup()

	tmpDir := t.TempDir()
	cfgPath := filepath.Join(tmpDir, "config.yaml")
	cfgYAML := `settings:
  disableOfficialCatalog: true
  disableThirdPartyAuthHandlers: true
  requireSecureKeyring: false
  noColor: true
`
	require.NoError(t, os.WriteFile(cfgPath, []byte(cfgYAML), 0o600))

	dataHome := filepath.Join(tmpDir, "data")
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(tmpDir, "cfg"))
	t.Setenv("XDG_DATA_HOME", dataHome)
	t.Setenv("XDG_CACHE_HOME", filepath.Join(tmpDir, "cache"))
	t.Setenv("GITHUB_ACTIONS", "false")
	t.Setenv("SCAFCTL_SECRET_KEY", base64.StdEncoding.EncodeToString(bytes.Repeat([]byte("s"), 32)))
	t.Setenv("SCAFCTL_SECRETS_DIR", filepath.Join(dataHome, "scafctl", "secrets"))
	t.Setenv("SCAFCTL_REQUIRE_SECURE_KEYRING", "false")
	t.Setenv("MYCLI_SECRET_KEY", base64.StdEncoding.EncodeToString(bytes.Repeat([]byte("m"), 32)))
	t.Setenv("MYCLI_SECRETS_DIR", "")
	t.Setenv("MYCLI_REQUIRE_SECURE_KEYRING", "false")

	t.Run("honors RootOptions.SecretStore injection and classifies mycli.* as internal", func(t *testing.T) {
		injectedStore := secrets.NewMockStore()
		injectedStore.Data["mycli.auth.token"] = []byte("internal-tok")

		runEmbedder := func(stdin string, args ...string) (string, string, error) {
			var outBuf, errBuf bytes.Buffer
			var exitCode int
			rootCmd, cleanup := scafctl.Root(&scafctl.RootOptions{
				BinaryName:  "mycli",
				ConfigPath:  cfgPath,
				SecretStore: injectedStore,
				ExitFunc:    func(c int) { exitCode = c },
				IOStreams: &terminal.IOStreams{
					In:     io.NopCloser(strings.NewReader(stdin)),
					Out:    &outBuf,
					ErrOut: &errBuf,
				},
			})
			defer cleanup()
			rootCmd.SetArgs(args)
			err := rootCmd.Execute()
			if err == nil && exitCode != 0 {
				err = exitcode.WithCode(assert.AnError, exitCode)
			}
			return outBuf.String(), errBuf.String(), err
		}

		// Set via non-file io.Reader stdin into injected SecretStore.
		_, errOut, err := runEmbedder("injected-val", "secrets", "set", "svc-key")
		require.NoError(t, err, "stderr: %s", errOut)
		assert.Equal(t, []byte("injected-val"), injectedStore.Data["svc-key"])

		// Default list hides mycli.* internal secret; --all shows it as type: "internal".
		listOut, errOut, err := runEmbedder("", "secrets", "ls", "-o", "json")
		require.NoError(t, err, "stderr: %s", errOut)
		var items []secrets.SecretListItem
		require.NoError(t, json.Unmarshal([]byte(listOut), &items))
		assert.Equal(t, []secrets.SecretListItem{
			{Name: "svc-key", Type: "user"},
		}, items)

		allOut, errOut, err := runEmbedder("", "secrets", "ls", "--all", "-o", "json")
		require.NoError(t, err, "stderr: %s", errOut)
		require.NoError(t, json.Unmarshal([]byte(allOut), &items))
		assert.Equal(t, []secrets.SecretListItem{
			{Name: "mycli.auth.token", Type: "internal"},
			{Name: "svc-key", Type: "user"},
		}, items)

		// Also verify a built-in store constructed via secrets.New() without target options is preserved when injected.
		builtInStore, err := secrets.New()
		require.NoError(t, err)
		var outBuf, errBuf bytes.Buffer
		rootCmd, cleanup := scafctl.Root(&scafctl.RootOptions{
			BinaryName:  "mycli",
			ConfigPath:  cfgPath,
			SecretStore: builtInStore,
			ExitFunc:    func(int) {},
			IOStreams: &terminal.IOStreams{
				In:     io.NopCloser(strings.NewReader("")),
				Out:    &outBuf,
				ErrOut: &errBuf,
			},
		})
		defer cleanup()
		rootCmd.SetArgs([]string{"secrets", "set", "builtin-injected", "--value", "from-builtin"})
		require.NoError(t, rootCmd.Execute(), "stderr: %s", errBuf.String())
		gotBuiltIn, err := builtInStore.Get(t.Context(), "builtin-injected")
		require.NoError(t, err)
		assert.Equal(t, []byte("from-builtin"), gotBuiltIn)
	})

	t.Run("nil RootOptions.SecretStore scopes Root execution to mycli and enforces MYCLI_REQUIRE_SECURE_KEYRING", func(t *testing.T) {
		mycliSecretsDir := filepath.Join(dataHome, "mycli", "secrets")
		scafctlSecretsDir := filepath.Join(dataHome, "scafctl", "secrets")

		runRootWithoutInjectedStore := func(args ...string) (string, string, error) {
			var outBuf, errBuf bytes.Buffer
			var exitCode int
			rootCmd, cleanup := scafctl.Root(&scafctl.RootOptions{
				BinaryName: "mycli",
				ConfigPath: cfgPath,
				ExitFunc:   func(c int) { exitCode = c },
				IOStreams: &terminal.IOStreams{
					In:     io.NopCloser(strings.NewReader("")),
					Out:    &outBuf,
					ErrOut: &errBuf,
				},
			})
			defer cleanup()
			rootCmd.SetArgs(args)
			err := rootCmd.Execute()
			if err == nil && exitCode != 0 {
				err = exitcode.WithCode(assert.AnError, exitCode)
			}
			return outBuf.String(), errBuf.String(), err
		}

		// Execute full Root command with SecretStore == nil after Root(nil) anchored default paths.
		_, errOut, err := runRootWithoutInjectedStore("secrets", "set", "isolated-key", "--value", "v1")
		require.NoError(t, err, "stderr: %s", errOut)

		_, statErr := os.Stat(filepath.Join(mycliSecretsDir, "isolated-key.enc"))
		require.NoError(t, statErr, "secret file must be created under <XDG_DATA_HOME>/mycli/secrets")
		_, scafctlStatErr := os.Stat(filepath.Join(scafctlSecretsDir, "isolated-key.enc"))
		assert.True(t, os.IsNotExist(scafctlStatErr), "scafctl secrets dir must remain untouched")

		gotOut, errOut, err := runRootWithoutInjectedStore("secrets", "get", "isolated-key", "--no-newline")
		require.NoError(t, err, "stderr: %s", errOut)
		assert.Equal(t, "v1", gotOut)

		// Verify {scrt: isolated-key} ValueRefs inside mycli resolve from mycli's scoped shared store (not scafctl's).
		solFile := filepath.Join(t.TempDir(), "solution.yaml")
		solYAML := "apiVersion: scafctl.io/v1\nkind: Solution\nmetadata:\n  name: embedder-scrt-check\n  version: 0.1.0\nspec:\n  resolvers:\n    raw_secret:\n      sensitive: true\n      resolve:\n        with:\n          - provider: static\n            inputs:\n              value:\n                scrt: isolated-key\n      validate:\n        with:\n          - provider: validation\n            inputs:\n              expression: \"__self == 'v1'\"\n"
		require.NoError(t, os.WriteFile(solFile, []byte(solYAML), 0o600))
		_, errOut, err = runRootWithoutInjectedStore("run", "resolver", "raw_secret", "-f", solFile, "--on-validation-error", "error", "-o", "json")
		require.NoError(t, err, "stderr: %s", errOut)

		// Even when config.yaml sets requireSecureKeyring: false, MYCLI_REQUIRE_SECURE_KEYRING=true overrides it.
		t.Setenv("MYCLI_REQUIRE_SECURE_KEYRING", "true")
		_, _, secureErr := runRootWithoutInjectedStore("secrets", "get", "isolated-key")
		require.Error(t, secureErr)
		assert.Equal(t, exitcode.ConfigError, exitcode.GetCode(secureErr))
	})
}
