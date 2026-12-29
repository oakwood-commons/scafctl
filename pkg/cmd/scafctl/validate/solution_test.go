// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package validate

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Masterminds/semver/v3"
	"github.com/adrg/xdg"
	"github.com/google/jsonschema-go/jsonschema"
	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/plugin"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/provider/official"
	"github.com/oakwood-commons/scafctl/pkg/provider/schemahelper"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const cleanSolution = `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: valid-solution
  version: 1.0.0
spec:
  resolvers:
    greeting:
      name: greeting
      description: a friendly greeting
      resolve:
        with:
          - provider: static
            inputs:
              value: hello
  workflow:
    actions:
      show:
        name: show
        description: print the greeting
        provider: message
        inputs:
          message: "{{ ._.greeting }}"
`

// unusedResolverSolution defines a resolver that is never referenced, which
// triggers the unused-resolver lint WARNING (fatal only under --strict).
const unusedResolverSolution = `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: bad-solution
  version: 1.0.0
spec:
  resolvers:
    orphan:
      name: orphan
      description: never referenced anywhere
      resolve:
        with:
          - provider: static
            inputs:
              value: hello
  workflow:
    actions:
      show:
        name: show
        description: print a constant
        provider: message
        inputs:
          message: "hi"
`

func TestCommandValidateSolution_Metadata(t *testing.T) {
	t.Parallel()
	streams, _, _ := terminal.NewTestIOStreams()
	cliParams := settings.NewCliParams()
	cliParams.BinaryName = "mycli"

	cmd := CommandValidateSolution(cliParams, streams, "mycli/validate")
	assert.Equal(t, "solution", cmd.Name())
	assert.Equal(t, []string{"sol", "s", "solutions"}, cmd.Aliases)
	assert.Contains(t, cmd.Short, "mycli")
	assert.NotNil(t, cmd.Flags().Lookup("file"))
	assert.NotNil(t, cmd.Flags().Lookup("strict"))
}

func TestCommandValidateSolution_Clean(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "solution.yaml")
	require.NoError(t, os.WriteFile(p, []byte(cleanSolution), 0o600))

	streams, _, _ := terminal.NewTestIOStreams()
	cliParams := settings.NewCliParams()

	cmd := CommandValidateSolution(cliParams, streams, "scafctl/validate")
	cmd.SetArgs([]string{"-f", p, "-o", "quiet"})
	require.NoError(t, cmd.Execute())
}

func TestCommandValidateSolution_WarningPassesNonStrict(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "solution.yaml")
	require.NoError(t, os.WriteFile(p, []byte(unusedResolverSolution), 0o600))

	streams, _, _ := terminal.NewTestIOStreams()
	cliParams := settings.NewCliParams()

	cmd := CommandValidateSolution(cliParams, streams, "scafctl/validate")
	cmd.SetArgs([]string{"-f", p, "-o", "quiet"})
	require.NoError(t, cmd.Execute(), "a lint warning must not fail without --strict")
}

func TestCommandValidateSolution_WarningFailsStrict(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "solution.yaml")
	require.NoError(t, os.WriteFile(p, []byte(unusedResolverSolution), 0o600))

	streams, _, _ := terminal.NewTestIOStreams()
	cliParams := settings.NewCliParams()

	cmd := CommandValidateSolution(cliParams, streams, "scafctl/validate")
	cmd.SetArgs([]string{"-f", p, "-o", "quiet", "--strict"})
	err := cmd.Execute()
	require.Error(t, err, "a lint warning must fail under --strict")
	assert.Equal(t, exitcode.ValidationFailed, exitcode.GetCode(err))
}

// undeclaredOfficialSolution references the official exec provider without
// declaring it in bundle.plugins: valid by default, an error under --strict.
const undeclaredOfficialSolution = `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: official-solution
  version: 1.0.0
spec:
  resolvers:
    host:
      name: host
      description: the host name
      resolve:
        with:
          - provider: exec
            inputs:
              command: hostname
  workflow:
    actions:
      show:
        name: show
        description: print the host name
        provider: message
        inputs:
          message: "{{ ._.host }}"
`

func TestCommandValidateSolution_StrictRequiresDeclaredOfficialProvider(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "solution.yaml")
	require.NoError(t, os.WriteFile(p, []byte(undeclaredOfficialSolution), 0o600))
	// The root command puts the official provider registry on ctx.
	ctx := official.WithRegistry(context.Background(), official.NewRegistry())

	t.Run("non-strict passes", func(t *testing.T) {
		streams, _, _ := terminal.NewTestIOStreams()
		cmd := CommandValidateSolution(settings.NewCliParams(), streams, "scafctl/validate")
		cmd.SetArgs([]string{"-f", p, "-o", "quiet"})
		require.NoError(t, cmd.ExecuteContext(ctx))
	})

	t.Run("strict fails with missing-provider", func(t *testing.T) {
		streams, out, _ := terminal.NewTestIOStreams()
		cmd := CommandValidateSolution(settings.NewCliParams(), streams, "scafctl/validate")
		cmd.SetArgs([]string{"-f", p, "-o", "json", "--strict"})
		err := cmd.ExecuteContext(ctx)
		require.Error(t, err)
		assert.Equal(t, exitcode.ValidationFailed, exitcode.GetCode(err))
		assert.Contains(t, out.String(), "missing-provider")
		assert.Contains(t, out.String(), "strict mode: official provider 'exec' must be declared in bundle.plugins")
	})
}

func TestCommandValidateSolution_MissingFile(t *testing.T) {
	streams, _, _ := terminal.NewTestIOStreams()
	cliParams := settings.NewCliParams()

	cmd := CommandValidateSolution(cliParams, streams, "scafctl/validate")
	cmd.SetArgs([]string{"-f", filepath.Join(t.TempDir(), "nope.yaml"), "-o", "quiet"})
	err := cmd.Execute()
	require.Error(t, err)
	assert.Equal(t, exitcode.FileNotFound, exitcode.GetCode(err))
}

// TestCommandValidateSolution_QuietEmptyStdout verifies that `-o quiet` on a
// clean solution produces NO stdout (quiet's exit-code-only contract).
func TestCommandValidateSolution_QuietEmptyStdout(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "solution.yaml")
	require.NoError(t, os.WriteFile(p, []byte(cleanSolution), 0o600))

	streams, out, errOut := terminal.NewTestIOStreams()
	cliParams := settings.NewCliParams()

	cmd := CommandValidateSolution(cliParams, streams, "scafctl/validate")
	cmd.SetArgs([]string{"-f", p, "-o", "quiet"})
	require.NoError(t, cmd.Execute())
	assert.Empty(t, out.String(), "quiet must produce no stdout on a clean solution")
	assert.Empty(t, errOut.String(), "quiet must produce no stderr on a clean solution")
}

// TestCommandValidateSolution_PositionalCatalogRef verifies a positional
// catalog reference is accepted (routed to opts.File) rather than being
// rejected as a local path.
func TestCommandValidateSolution_PositionalCatalogRef(t *testing.T) {
	streams, _, _ := terminal.NewTestIOStreams()
	cliParams := settings.NewCliParams()

	cmd := CommandValidateSolution(cliParams, streams, "scafctl/validate")
	// A bare catalog name (not a local path). It won't resolve to a real
	// solution here, but PreRunE must accept it (no "must use -f" error).
	cmd.SetArgs([]string{"nonexistent-catalog-ref", "-o", "quiet"})
	err := cmd.Execute()
	// Execution fails at load time (catalog miss), NOT at arg validation.
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "must use -f/--file")
	assert.NotContains(t, err.Error(), "cannot use both")
}

// TestCommandValidateSolution_PositionalConflictsWithFile verifies that
// supplying both a positional arg and -f is rejected clearly.
func TestCommandValidateSolution_PositionalConflictsWithFile(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "solution.yaml")
	require.NoError(t, os.WriteFile(p, []byte(cleanSolution), 0o600))

	streams, _, _ := terminal.NewTestIOStreams()
	cliParams := settings.NewCliParams()

	cmd := CommandValidateSolution(cliParams, streams, "scafctl/validate")
	cmd.SetArgs([]string{"some-ref", "-f", p})
	err := cmd.Execute()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "cannot use both")
}

// TestCommandValidateSolution_PositionalLocalPathRejected verifies that a
// positional local file path is rejected in favor of -f (mirroring lint).
func TestCommandValidateSolution_PositionalLocalPathRejected(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "solution.yaml")
	require.NoError(t, os.WriteFile(p, []byte(cleanSolution), 0o600))

	streams, _, _ := terminal.NewTestIOStreams()
	cliParams := settings.NewCliParams()

	cmd := CommandValidateSolution(cliParams, streams, "scafctl/validate")
	cmd.SetArgs([]string{"./" + filepath.Base(p)})
	err := cmd.Execute()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "-f/--file")
}

// TestCommandValidateSolution_Stdin verifies -f - reads the solution from stdin.
func TestCommandValidateSolution_Stdin(t *testing.T) {
	t.Parallel()
	streams := terminal.NewIOStreams(io.NopCloser(bytes.NewBufferString(cleanSolution)), &bytes.Buffer{}, &bytes.Buffer{}, false)
	cliParams := settings.NewCliParams()

	cmd := CommandValidateSolution(cliParams, streams, "scafctl/validate")
	fileFlag := cmd.Flags().Lookup("file")
	require.NotNil(t, fileFlag)
	assert.Contains(t, fileFlag.Usage, "stdin")

	cmd.SetArgs([]string{"-f", "-", "-o", "quiet"})
	require.NoError(t, cmd.Execute())
}

func TestCommandValidateSolution_FileFlagRejectsCatalogRef(t *testing.T) {
	t.Parallel()
	streams, _, _ := terminal.NewTestIOStreams()
	cliParams := settings.NewCliParams()
	cliParams.BinaryName = "mycli"

	cmd := CommandValidateSolution(cliParams, streams, "mycli/validate")
	cmd.SetArgs([]string{"-f", "my-app"})
	err := cmd.Execute()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "mycli validate solution my-app")
}

func TestCommandValidateSolution_UnreachableCatalogExitsCatalogError(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())

	unreachSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
	}))
	t.Cleanup(unreachSrv.Close)
	host := strings.TrimPrefix(unreachSrv.URL, "http://")

	appCfg := &config.Config{
		Settings: config.Settings{DisableOfficialCatalog: true, DefaultCatalog: "offline"},
		Catalogs: []config.CatalogConfig{
			{Name: "offline", Type: config.CatalogTypeOCI, URL: "oci://" + host + "/solutions", Insecure: true},
		},
	}

	streams, _, _ := terminal.NewTestIOStreams()
	cliParams := settings.NewCliParams()

	cmd := CommandValidateSolution(cliParams, streams, "scafctl/validate")
	cmd.SetContext(config.WithConfig(context.Background(), appCfg))
	cmd.SetArgs([]string{"my-app@1.0.0", "-o", "quiet"})
	err := cmd.Execute()
	require.Error(t, err)
	assert.Equal(t, exitcode.CatalogError, exitcode.GetCode(err))
}

func TestCommandValidateSolution_RepeatedExecuteResetsSliceFlags(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	p1 := filepath.Join(dir, "one.yaml")
	p2 := filepath.Join(dir, "two.yaml")
	require.NoError(t, os.WriteFile(p1, []byte(cleanSolution), 0o600))
	require.NoError(t, os.WriteFile(p2, []byte(cleanSolution), 0o600))

	streams, out, _ := terminal.NewTestIOStreams()
	cliParams := settings.NewCliParams()
	cmd := CommandValidate(cliParams, streams, "scafctl")

	cmd.SetArgs([]string{"-f", p1, "-o", "json"})
	require.NoError(t, cmd.Execute())
	assert.Contains(t, out.String(), `"file"`)
	assert.NotContains(t, out.String(), `"totalFiles"`)

	out.Reset()
	cmd.SetArgs([]string{"-f", p2, "-o", "json"})
	require.NoError(t, cmd.Execute())
	assert.Contains(t, out.String(), `"file"`, "second Execute on same command must stay single-file, not accumulate -f")
	assert.NotContains(t, out.String(), `"totalFiles"`)
}

func TestCommandValidateSolution_SeverityAndStrictValidation(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	p := filepath.Join(dir, "solution.yaml")
	require.NoError(t, os.WriteFile(p, []byte(unusedResolverSolution), 0o600))

	t.Run("invalid severity rejected with InvalidInput", func(t *testing.T) {
		t.Parallel()
		streams, _, _ := terminal.NewTestIOStreams()
		cmd := CommandValidateSolution(settings.NewCliParams(), streams, "scafctl/validate")
		cmd.SetArgs([]string{"-f", p, "--severity", "bogus"})
		err := cmd.Execute()
		require.Error(t, err)
		assert.Equal(t, exitcode.InvalidInput, exitcode.GetCode(err))
		assert.Contains(t, err.Error(), "invalid --severity")
	})

	t.Run("strict with severity error rejected with InvalidInput", func(t *testing.T) {
		t.Parallel()
		streams, _, _ := terminal.NewTestIOStreams()
		cmd := CommandValidateSolution(settings.NewCliParams(), streams, "scafctl/validate")
		cmd.SetArgs([]string{"-f", p, "--strict", "--severity", "error"})
		err := cmd.Execute()
		require.Error(t, err)
		assert.Equal(t, exitcode.InvalidInput, exitcode.GetCode(err))
		assert.Contains(t, err.Error(), "--strict cannot be combined with --severity error")
	})

	t.Run("mounted CommandPrefix appears in usage error hints", func(t *testing.T) {
		t.Parallel()
		streams, _, _ := terminal.NewTestIOStreams()
		params := settings.NewCliParams()
		params.BinaryName = "acme"
		params.CommandPrefix = []string{"platform"}
		cmd := CommandValidate(params, streams, "acme/platform")
		cmd.SetArgs([]string{"-f", "my-app"})
		err := cmd.Execute()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "acme platform validate my-app")
	})
}

func TestCommandValidateSolution_OfflineDescriptorCache(t *testing.T) {
	tmpRoot := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", filepath.Join(tmpRoot, "xdg-cache"))
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(tmpRoot, "xdg-config"))
	xdg.Reload()
	t.Cleanup(xdg.Reload)

	const bin = "mycli"
	cache := plugin.NewCache(settings.PluginCacheDirFor(bin))
	descCache := plugin.NewDescriptorCacheFor(bin, 0)

	binV1, err := cache.Put("acme-ops", "1.0.0", plugin.CurrentPlatform(), []byte("non-executable-stub"))
	require.NoError(t, err)
	require.NoError(t, descCache.PutForBinary("acme-ops", binV1, provider.Descriptor{
		Name:            "acme-ops",
		APIVersion:      "v1",
		Version:         semver.MustParse("1.0.0"),
		Description:     "Acme operations",
		Capabilities:    []provider.Capability{provider.CapabilityFrom, provider.CapabilityAction},
		WriteOperations: []string{"apply"},
		Schema: schemahelper.ObjectSchema([]string{"operation"}, map[string]*jsonschema.Schema{
			"operation": schemahelper.StringProp("Operation", schemahelper.WithEnum("read", "apply")),
		}),
	}))

	solDir := t.TempDir()
	solPath := filepath.Join(solDir, "solution.yaml")
	require.NoError(t, os.WriteFile(solPath, []byte(`apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: cached-plugin-validate
bundle:
  plugins:
    - name: acme-ops
      kind: provider
      version: "^1.0.0"
spec:
  resolvers:
    op:
      description: write op with bogus input
      resolve:
        with:
          - provider: acme-ops
            inputs:
              operation: apply
              bogus: true
`), 0o600))

	t.Run("catches write-operation-in-resolver and unknown-provider-input offline", func(t *testing.T) {
		streams, out, _ := terminal.NewTestIOStreams()
		params := settings.NewCliParams()
		params.BinaryName = bin
		cmd := CommandValidateSolution(params, streams, "mycli/validate")
		cmd.SetArgs([]string{"-f", solPath, "-o", "json"})

		ctx := config.WithConfig(context.Background(), &config.Config{})
		execErr := cmd.ExecuteContext(ctx)
		require.Error(t, execErr)
		assert.Equal(t, exitcode.ValidationFailed, exitcode.GetCode(execErr))
		assert.Contains(t, out.String(), "write-operation-in-resolver")
		assert.Contains(t, out.String(), "unknown-provider-input")
	})

	t.Run("skips descriptor checks when pinned version is not cached", func(t *testing.T) {
		v2Path := filepath.Join(solDir, "solution-v2.yaml")
		require.NoError(t, os.WriteFile(v2Path, []byte(`apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: cached-plugin-v2
bundle:
  plugins:
    - name: acme-ops
      kind: provider
      version: "^2.0.0"
spec:
  resolvers:
    op:
      description: uncached v2 version
      resolve:
        with:
          - provider: acme-ops
            inputs:
              operation: apply
              bogus: true
`), 0o600))

		streams, out, _ := terminal.NewTestIOStreams()
		params := settings.NewCliParams()
		params.BinaryName = bin
		cmd := CommandValidateSolution(params, streams, "mycli/validate")
		cmd.SetArgs([]string{"-f", v2Path, "-o", "json"})

		ctx := config.WithConfig(context.Background(), &config.Config{})
		require.NoError(t, cmd.ExecuteContext(ctx))
		assert.NotContains(t, out.String(), "write-operation-in-resolver")
		assert.NotContains(t, out.String(), "unknown-provider-input")
	})

	t.Run("respects signature enforce mode", func(t *testing.T) {
		streams, out, _ := terminal.NewTestIOStreams()
		params := settings.NewCliParams()
		params.BinaryName = bin
		cmd := CommandValidateSolution(params, streams, "mycli/validate")
		cmd.SetArgs([]string{"-f", solPath, "-o", "json"})

		ctx := config.WithConfig(context.Background(), &config.Config{
			Plugins: config.PluginsConfig{
				Signatures: config.PluginSignaturesConfig{Mode: "enforce"},
			},
		})
		require.NoError(t, cmd.ExecuteContext(ctx))
		assert.NotContains(t, out.String(), "write-operation-in-resolver")
		assert.NotContains(t, out.String(), "unknown-provider-input")
	})

	t.Run("strict mode still reports undeclared official provider as missing-provider", func(t *testing.T) {
		execBin, putErr := cache.Put("exec", "1.0.0", plugin.CurrentPlatform(), []byte("stub-exec"))
		require.NoError(t, putErr)
		require.NoError(t, descCache.PutForBinary("exec", execBin, provider.Descriptor{
			Name:         "exec",
			APIVersion:   "v1",
			Version:      semver.MustParse("1.0.0"),
			Description:  "Exec",
			Capabilities: []provider.Capability{provider.CapabilityFrom},
			Schema: schemahelper.ObjectSchema([]string{"command"}, map[string]*jsonschema.Schema{
				"command": schemahelper.StringProp("Command"),
			}),
		}))

		offPath := filepath.Join(solDir, "official.yaml")
		require.NoError(t, os.WriteFile(offPath, []byte(`apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: strict-official-cached
spec:
  resolvers:
    out:
      description: run cmd
      resolve:
        with:
          - provider: exec
            inputs:
              command: echo hi
`), 0o600))

		streams, out, _ := terminal.NewTestIOStreams()
		params := settings.NewCliParams()
		params.BinaryName = bin
		cmd := CommandValidateSolution(params, streams, "mycli/validate")
		cmd.SetArgs([]string{"-f", offPath, "-o", "json", "--strict"})

		ctx := official.WithRegistry(config.WithConfig(context.Background(), &config.Config{}), official.NewRegistry())
		execErr := cmd.ExecuteContext(ctx)
		require.Error(t, execErr)
		assert.Contains(t, out.String(), "missing-provider")
	})
}
