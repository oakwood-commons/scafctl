// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package secrets

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/adrg/xdg"
	"github.com/oakwood-commons/kvx/pkg/core"
	"github.com/oakwood-commons/kvx/pkg/tui"
	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/redact"
	"github.com/oakwood-commons/scafctl/pkg/secrets"
	"github.com/oakwood-commons/scafctl/pkg/secrets/secretcrypto"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/input"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	zkeyring "github.com/zalando/go-keyring"
	"gopkg.in/yaml.v3"
)

func newTestCommandContext(t *testing.T, cliParams *settings.Run) (*terminal.IOStreams, *bytes.Buffer, *bytes.Buffer, context.Context) {
	t.Helper()
	ioStreams, outBuf, errBuf := terminal.NewTestIOStreams()
	w := writer.New(ioStreams, cliParams)
	in := input.New(ioStreams, cliParams)
	ctx := redact.WithSuppressGitHubActionsMasks(t.Context())
	ctx = writer.WithWriter(ctx, w)
	ctx = input.WithInput(ctx, in)
	return ioStreams, outBuf, errBuf, ctx
}

func TestCommandSecrets(t *testing.T) {
	cliParams := settings.NewCliParams()
	ioStreams, _, _ := terminal.NewTestIOStreams()
	cmd := CommandSecrets(cliParams, ioStreams, "scafctl")
	require.NotNil(t, cmd)
	assert.Equal(t, "secrets", cmd.Use)
	assert.Contains(t, cmd.Aliases, "secret")
	assert.NotEmpty(t, cmd.Short)
	assert.True(t, cmd.SilenceUsage)
	assert.Contains(t, cmd.Long, "macOS")
	assert.NotNil(t, cmd.RunE, "parent secrets command needs a help-only RunE so NoArgs rejects unknown subcommands")
	subCmds := cmd.Commands()
	require.Len(t, subCmds, 8, "should have 8 subcommands")
	cmdNames := make([]string, len(subCmds))
	for i, c := range subCmds {
		cmdNames[i] = c.Name()
	}
	assert.Contains(t, cmdNames, "list")
	assert.Contains(t, cmdNames, "get")
	assert.Contains(t, cmdNames, "set")
	assert.Contains(t, cmdNames, "delete")
	assert.Contains(t, cmdNames, "exists")
	assert.Contains(t, cmdNames, "export")
	assert.Contains(t, cmdNames, "import")
	assert.Contains(t, cmdNames, "rotate")

	embedderParams := settings.NewCliParams()
	embedderParams.BinaryName = "mycli"
	embedderCmd := CommandSecrets(embedderParams, ioStreams, "mycli")
	assert.Contains(t, embedderCmd.Long, "MYCLI_SECRET_KEY")
	assert.Contains(t, embedderCmd.Long, "MYCLI_REQUIRE_SECURE_KEYRING")
	assert.Contains(t, embedderCmd.Long, "macOS")
	assert.NotContains(t, embedderCmd.Long, "SCAFCTL_")
}

func TestCommandDelete(t *testing.T) {
	cliParams := settings.NewCliParams()
	ioStreams, _, _ := terminal.NewTestIOStreams()
	cmd := CommandDelete(cliParams, ioStreams, "scafctl/secrets")
	require.NotNil(t, cmd)
	assert.Equal(t, "delete <name>", cmd.Use)
	assert.Contains(t, cmd.Aliases, "rm")
	assert.Contains(t, cmd.Aliases, "remove")
	assert.NotEmpty(t, cmd.Short)
	assert.NotNil(t, cmd.RunE)
	assert.Nil(t, cmd.Flags().Lookup("force"), "--force flag must be removed in favor of --yes (-y)")
	y := cmd.Flags().Lookup("yes")
	require.NotNil(t, y, "--yes flag should exist")
	assert.Equal(t, "y", y.Shorthand, "--yes must bind -y")
	inf := cmd.Flags().Lookup("ignore-not-found")
	require.NotNil(t, inf, "--ignore-not-found flag should exist")
	assert.Empty(t, inf.Shorthand)
	af := cmd.Flags().Lookup("all")
	require.NotNil(t, af, "--all flag should exist")
}

func TestCommandDelete_Execution(t *testing.T) {
	t.Parallel()

	t.Run("missing secret returns FileNotFound unless ignore-not-found", func(t *testing.T) {
		t.Parallel()
		cliParams := settings.NewCliParams()
		mockStore := secrets.NewMockStore()
		ioStreams, outBuf, errBuf, ctx := newTestCommandContext(t, cliParams)
		ctx = secrets.WithStore(ctx, mockStore)

		cmd := CommandDelete(cliParams, ioStreams, "scafctl/secrets")
		cmd.SetContext(ctx)
		cmd.SetArgs([]string{"missing-secret"})
		err := cmd.Execute()
		require.Error(t, err)
		assert.Equal(t, exitcode.FileNotFound, exitcode.GetCode(err))
		assert.Empty(t, outBuf.String())
		assert.Contains(t, errBuf.String(), "does not exist")

		outBuf.Reset()
		errBuf.Reset()
		cmd2 := CommandDelete(cliParams, ioStreams, "scafctl/secrets")
		cmd2.SetContext(ctx)
		cmd2.SetArgs([]string{"missing-secret", "--ignore-not-found"})
		require.NoError(t, cmd2.Execute())
		assert.Empty(t, outBuf.String())
		assert.Contains(t, errBuf.String(), "does not exist")
	})

	t.Run("quiet without --yes never auto-confirms on non-TTY, while --yes confirms", func(t *testing.T) {
		t.Parallel()
		cliParams := settings.NewCliParams()
		cliParams.IsQuiet = true
		mockStore := secrets.NewMockStore()
		mockStore.Data["api-key"] = []byte("v1")

		ioStreams, outBuf, errBuf, ctx := newTestCommandContext(t, cliParams)
		ctx = secrets.WithStore(ctx, mockStore)

		cmd := CommandDelete(cliParams, ioStreams, "scafctl/secrets")
		cmd.SetContext(ctx)
		cmd.SetArgs([]string{"api-key"})
		err := cmd.Execute()
		require.Error(t, err)
		assert.Contains(t, errBuf.String(), "pass --yes (-y) to confirm")
		assert.Contains(t, mockStore.Data, "api-key", "-q must not auto-confirm secret deletion")

		outBuf.Reset()
		errBuf.Reset()
		cmdYes := CommandDelete(cliParams, ioStreams, "scafctl/secrets")
		cmdYes.SetContext(ctx)
		cmdYes.SetArgs([]string{"api-key", "-y"})
		require.NoError(t, cmdYes.Execute())
		assert.Empty(t, outBuf.String())
		assert.Empty(t, errBuf.String())
		assert.NotContains(t, mockStore.Data, "api-key")
	})
}

func TestCommandDelete_RequiresArg(t *testing.T) {
	cliParams := settings.NewCliParams()
	ioStreams, _, _ := terminal.NewTestIOStreams()
	cmd := CommandDelete(cliParams, ioStreams, "scafctl/secrets")
	cmd.SetArgs([]string{})
	err := cmd.Execute()
	assert.Error(t, err, "should fail without name argument")
}

func TestCommandExists(t *testing.T) {
	t.Parallel()

	cliParams := settings.NewCliParams()
	mockStore := secrets.NewMockStore()
	mockStore.Data["present"] = []byte("v")

	ioStreams, outBuf, _, ctx := newTestCommandContext(t, cliParams)
	ctx = secrets.WithStore(ctx, mockStore)

	cmd := CommandExists(cliParams, ioStreams, "scafctl/secrets")
	require.NotNil(t, cmd)
	assert.Equal(t, "exists <name>", cmd.Use)
	assert.NotEmpty(t, cmd.Short)
	assert.NotNil(t, cmd.RunE)
	af := cmd.Flags().Lookup("all")
	require.NotNil(t, af, "--all flag should exist")

	cmd.SetContext(ctx)
	cmd.SetArgs([]string{"present"})
	require.NoError(t, cmd.Execute())
	assert.Equal(t, "true\n", outBuf.String())

	outBuf.Reset()
	cmdMissing := CommandExists(cliParams, ioStreams, "scafctl/secrets")
	cmdMissing.SetContext(ctx)
	cmdMissing.SetArgs([]string{"missing"})
	err := cmdMissing.Execute()
	require.Error(t, err)
	assert.Equal(t, exitcode.FileNotFound, exitcode.GetCode(err))
	assert.Equal(t, "false\n", outBuf.String())
}

func TestCommandExport(t *testing.T) {
	cliParams := settings.NewCliParams()
	cliParams.BinaryName = "mycli"
	ioStreams, _, _ := terminal.NewTestIOStreams()
	cmd := CommandExport(cliParams, ioStreams, "mycli/secrets")
	require.NotNil(t, cmd)
	assert.Equal(t, "export", cmd.Use)
	assert.NotEmpty(t, cmd.Short)
	assert.NotNil(t, cmd.RunE)
	assert.Contains(t, cmd.Long, "mycli secrets export --output-file")

	outputFileFlag := cmd.Flags().Lookup("output-file")
	require.NotNil(t, outputFileFlag, "--output-file flag should exist")
	assert.Empty(t, outputFileFlag.Shorthand, "--output-file must not claim -o shorthand")

	outputFlag := cmd.Flags().Lookup("output")
	require.NotNil(t, outputFlag, "--output format flag should exist")
	assert.Equal(t, "yaml", outputFlag.DefValue)
	assert.Equal(t, "o", outputFlag.Shorthand)

	assert.Nil(t, cmd.Flags().Lookup("format"), "--format should be replaced by -o/--output")
	assert.Nil(t, cmd.Flags().ShorthandLookup("f"), "-f shorthand should not exist on secrets export")
	yesFlag := cmd.Flags().Lookup("yes")
	require.NotNil(t, yesFlag, "--yes flag should exist on secrets export")
	assert.Equal(t, "y", yesFlag.Shorthand)

	cmd.SetArgs([]string{})
	err := cmd.Execute()
	require.Error(t, err)
	assert.Contains(t, err.Error(), `required flag(s) "output-file" not set`)
}

func TestRunExport_ExecutionAndValidation(t *testing.T) {
	zkeyring.MockInitWithError(zkeyring.ErrUnsupportedPlatform)
	t.Cleanup(zkeyring.MockRestore)

	tmpDir := t.TempDir()
	t.Cleanup(func() { xdg.Reload() })
	t.Setenv("HOME", tmpDir)
	t.Setenv("USERPROFILE", tmpDir)
	t.Setenv("XDG_DATA_HOME", tmpDir)
	t.Setenv("XDG_CONFIG_HOME", tmpDir)
	t.Setenv("SCAFCTL_SECRETS_DIR", "")
	t.Setenv("SCAFCTL_SECRET_KEY", "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY=")
	t.Setenv("SCAFCTL_REQUIRE_SECURE_KEYRING", "false")
	xdg.Reload()

	cliParams := settings.NewCliParams()
	ioStreams, outBuf, errBuf := terminal.NewTestIOStreams()
	w := writer.New(ioStreams, cliParams)
	ctx := redact.WithSuppressGitHubActionsMasks(t.Context())
	ctx = writer.WithWriter(ctx, w)

	// Seed a user secret via CommandSet -f <file>.
	secretIn := filepath.Join(tmpDir, "token.txt")
	require.NoError(t, os.WriteFile(secretIn, []byte("s3cr3t-value"), 0o600))
	setCmd := CommandSet(cliParams, ioStreams, "scafctl/secrets")
	setCmd.SetContext(ctx)
	setCmd.SetArgs([]string{"api-token", "-f", secretIn})
	require.NoError(t, setCmd.Execute())

	// Seed default-namespace and custom-embedder internal secrets directly in the shared store.
	store, err := newStoreFromContext(ctx, cliParams)
	require.NoError(t, err)
	require.NoError(t, store.Set(ctx, "scafctl.auth.token", []byte("default-internal-tok")))
	require.NoError(t, store.Set(ctx, "mycli.auth.token", []byte("embedder-internal-tok")))
	ctx = secrets.WithStore(ctx, store)

	t.Run("empty output-file returns InvalidInput", func(t *testing.T) {
		err := runExport(ctx, cliParams, exportRunOptions{
			outputFile: "",
			format:     "yaml",
		})
		require.Error(t, err)
		assert.Equal(t, exitcode.InvalidInput, exitcode.GetCode(err))
		assert.Contains(t, err.Error(), "--output-file")
	})

	t.Run("invalid output format returns InvalidInput before confirmation", func(t *testing.T) {
		calledConfirm := false
		err := runExport(ctx, cliParams, exportRunOptions{
			outputFile: filepath.Join(tmpDir, "bad.txt"),
			format:     "table",
			confirmPlaintext: func(context.Context, bool) (bool, error) {
				calledConfirm = true
				return true, nil
			},
		})
		require.Error(t, err)
		assert.Equal(t, exitcode.InvalidInput, exitcode.GetCode(err))
		assert.Contains(t, err.Error(), "unsupported output format")
		assert.False(t, calledConfirm, "invalid -o format must fail before prompting")
	})

	t.Run("exports JSON and YAML files with 0600 permissions and excludes embedder internal secrets", func(t *testing.T) {
		embedderParams := settings.NewCliParams()
		embedderParams.BinaryName = "mycli"

		for _, format := range []string{"json", "yaml"} {
			outBuf.Reset()
			errBuf.Reset()
			outPath := filepath.Join(tmpDir, "exported."+format)
			// Seed a pre-existing default-umask file via os.Create to verify overwrite tightens permissions to 0600.
			seedFile, createErr := os.Create(outPath) //nolint:gosec // test temp path inside t.TempDir()
			require.NoError(t, createErr)
			_, writeErr := seedFile.WriteString("stale")
			require.NoError(t, writeErr)
			require.NoError(t, seedFile.Close())

			err := runExport(ctx, embedderParams, exportRunOptions{
				outputFile: outPath,
				format:     format,
				confirmPlaintext: func(context.Context, bool) (bool, error) {
					return true, nil
				},
			})
			require.NoError(t, err)

			if runtime.GOOS != "windows" {
				info, statErr := os.Stat(outPath)
				require.NoError(t, statErr)
				assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
			}

			data, readErr := os.ReadFile(outPath)
			require.NoError(t, readErr)
			assert.Contains(t, string(data), "api-token")
			assert.Contains(t, string(data), "s3cr3t-value")
			assert.NotContains(t, string(data), "mycli.auth.token")
			assert.NotContains(t, string(data), "embedder-internal-tok")
			assert.NotContains(t, string(data), "scafctl.auth.token")
			assert.NotContains(t, string(data), "default-internal-tok")
			if format == "json" {
				assert.Contains(t, string(data), `"secrets"`)
			} else {
				assert.Contains(t, string(data), "secrets:")
			}
		}

		// With --all, both embedder and default internal secrets are included.
		allPath := filepath.Join(tmpDir, "exported-all.json")
		err := runExport(ctx, embedderParams, exportRunOptions{
			outputFile: allPath,
			format:     "json",
			all:        true,
			confirmPlaintext: func(context.Context, bool) (bool, error) {
				return true, nil
			},
		})
		require.NoError(t, err)
		allData, readErr := os.ReadFile(allPath)
		require.NoError(t, readErr)
		assert.Contains(t, string(allData), "api-token")
		// Quiet without --yes on non-TTY fails with --yes hint instead of auto-confirming plaintext export.
		quietParams := settings.NewCliParams()
		quietParams.BinaryName = "mycli"
		quietParams.IsQuiet = true
		_, _, _, quietCtx := newTestCommandContext(t, quietParams)
		quietCtx = secrets.WithStore(quietCtx, store)
		quietOut := filepath.Join(tmpDir, "quiet-denied.yaml")
		quietErr := runExport(quietCtx, quietParams, exportRunOptions{
			outputFile: quietOut,
			format:     "yaml",
		})
		require.Error(t, quietErr)
		assert.Contains(t, quietErr.Error(), "pass --yes (-y) to confirm")
		assert.NoFileExists(t, quietOut)

		// With --yes, plaintext export succeeds without prompting.
		yesOut := filepath.Join(tmpDir, "yes-confirmed.yaml")
		require.NoError(t, runExport(quietCtx, quietParams, exportRunOptions{
			outputFile: yesOut,
			format:     "yaml",
			yes:        true,
		}))
		assert.FileExists(t, yesOut)
	})
}

func TestCommandGet(t *testing.T) {
	t.Parallel()

	cliParams := settings.NewCliParams()
	mockStore := secrets.NewMockStore()
	mockStore.Data["api-key"] = []byte("top-secret-val")

	t.Run("rejects invalid output format with InvalidInput without reading secret", func(t *testing.T) {
		t.Parallel()
		store := secrets.NewMockStore()
		store.Data["api-key"] = []byte("top-secret-val")
		ioStreams, outBuf, errBuf, ctx := newTestCommandContext(t, cliParams)
		ctx = secrets.WithStore(ctx, store)

		for _, badFmt := range []string{"table", "bogus", "list"} {
			outBuf.Reset()
			errBuf.Reset()
			cmd := CommandGet(cliParams, ioStreams, "scafctl/secrets")
			cmd.SetContext(ctx)
			cmd.SetArgs([]string{"api-key", "-o", badFmt})
			err := cmd.Execute()
			require.Error(t, err)
			assert.Equal(t, exitcode.InvalidInput, exitcode.GetCode(err))
			assert.Empty(t, outBuf.String(), "must not leak secret value on invalid format %q", badFmt)
			assert.NotContains(t, errBuf.String(), "top-secret-val")
		}
		assert.Empty(t, store.GetCalls, "store.Get must not be called when -o format is invalid")
	})

	t.Run("supports raw, text, json, yaml, quiet, and no-newline", func(t *testing.T) {
		t.Parallel()
		ioStreams, outBuf, _, ctx := newTestCommandContext(t, cliParams)
		ctx = secrets.WithStore(ctx, mockStore)

		// Default raw
		cmd := CommandGet(cliParams, ioStreams, "scafctl/secrets")
		cmd.SetContext(ctx)
		cmd.SetArgs([]string{"api-key"})
		require.NoError(t, cmd.Execute())
		assert.Equal(t, "top-secret-val\n", outBuf.String())

		// --no-newline
		outBuf.Reset()
		cmdNoNL := CommandGet(cliParams, ioStreams, "scafctl/secrets")
		cmdNoNL.SetContext(ctx)
		cmdNoNL.SetArgs([]string{"api-key", "--no-newline"})
		require.NoError(t, cmdNoNL.Execute())
		assert.Equal(t, "top-secret-val", outBuf.String())

		// -o json
		outBuf.Reset()
		cmdJSON := CommandGet(cliParams, ioStreams, "scafctl/secrets")
		cmdJSON.SetContext(ctx)
		cmdJSON.SetArgs([]string{"api-key", "-o", "json"})
		require.NoError(t, cmdJSON.Execute())
		var jsonObj map[string]string
		require.NoError(t, json.Unmarshal(outBuf.Bytes(), &jsonObj))
		assert.Equal(t, "api-key", jsonObj["name"])
		assert.Equal(t, "top-secret-val", jsonObj["value"])

		// -o yaml
		outBuf.Reset()
		cmdYAML := CommandGet(cliParams, ioStreams, "scafctl/secrets")
		cmdYAML.SetContext(ctx)
		cmdYAML.SetArgs([]string{"api-key", "-o", "yaml"})
		require.NoError(t, cmdYAML.Execute())
		var yamlObj map[string]string
		require.NoError(t, yaml.Unmarshal(outBuf.Bytes(), &yamlObj))
		assert.Equal(t, "api-key", yamlObj["name"])
		assert.Equal(t, "top-secret-val", yamlObj["value"])

		// -o quiet
		outBuf.Reset()
		cmdQuiet := CommandGet(cliParams, ioStreams, "scafctl/secrets")
		cmdQuiet.SetContext(ctx)
		cmdQuiet.SetArgs([]string{"api-key", "-o", "quiet"})
		require.NoError(t, cmdQuiet.Execute())
		assert.Empty(t, outBuf.String())
	})
}

func TestCommandImport(t *testing.T) {
	t.Parallel()

	cliParams := settings.NewCliParams()
	cliParams.BinaryName = "mycli"
	ioStreams, _, _ := terminal.NewTestIOStreams()
	cmd := CommandImport(cliParams, ioStreams, "mycli/secrets")
	require.NotNil(t, cmd)
	assert.Equal(t, "import [file]", cmd.Use)
	assert.NotEmpty(t, cmd.Short)
	assert.NotNil(t, cmd.RunE)
	assert.Contains(t, cmd.Long, "mycli.*")
	assert.NotContains(t, cmd.Long, "scafctl.*")

	fileFlag := cmd.Flags().ShorthandLookup("f")
	require.NotNil(t, fileFlag, "-f shorthand should exist on secrets import")
	assert.Equal(t, "file", fileFlag.Name)

	t.Run("rejects missing file and both positional and -f", func(t *testing.T) {
		t.Parallel()
		streams, _, _, ctx := newTestCommandContext(t, cliParams)
		ctx = secrets.WithStore(ctx, secrets.NewMockStore())

		c1 := CommandImport(cliParams, streams, "mycli/secrets")
		c1.SetContext(ctx)
		c1.SetArgs([]string{})
		err := c1.Execute()
		require.Error(t, err)
		assert.Equal(t, exitcode.InvalidInput, exitcode.GetCode(err))

		c2 := CommandImport(cliParams, streams, "mycli/secrets")
		c2.SetContext(ctx)
		c2.SetArgs([]string{"a.yaml", "-f", "b.yaml"})
		err = c2.Execute()
		require.Error(t, err)
		assert.Equal(t, exitcode.InvalidInput, exitcode.GetCode(err))
	})

	t.Run("imports plaintext via -f and skips embedder internal secrets", func(t *testing.T) {
		t.Parallel()
		mockStore := secrets.NewMockStore()
		streams, _, _, ctx := newTestCommandContext(t, cliParams)
		ctx = secrets.WithStore(ctx, mockStore)

		inPath := filepath.Join(t.TempDir(), "import.yaml")
		payload := `version: "1"
exportedAt: "2026-01-01T00:00:00Z"
secrets:
  - name: api-key
    value: val-1
  - name: mycli.auth.token
    value: internal-1
  - name: scafctl.auth.token
    value: internal-2
`
		require.NoError(t, os.WriteFile(inPath, []byte(payload), 0o600))

		impCmd := CommandImport(cliParams, streams, "mycli/secrets")
		impCmd.SetContext(ctx)
		impCmd.SetArgs([]string{"-f", inPath})
		require.NoError(t, impCmd.Execute())

		assert.Equal(t, []byte("val-1"), mockStore.Data["api-key"])
		assert.NotContains(t, mockStore.Data, "mycli.auth.token")
		assert.NotContains(t, mockStore.Data, "scafctl.auth.token")
	})

	t.Run("imports encrypted export via password callback and exercises input.FromContext on non-TTY", func(t *testing.T) {
		t.Parallel()
		mockStore := secrets.NewMockStore()
		streams, outBuf, _, ctx := newTestCommandContext(t, cliParams)
		ctx = secrets.WithStore(ctx, mockStore)

		encBytes, err := secrets.Export(&secretcrypto.ExportFormat{
			Version:    secretcrypto.ExportVersion,
			ExportedAt: "2026-01-01T00:00:00Z",
			Secrets: []secretcrypto.ExportedSecret{
				{Name: "enc-key", Value: "enc-secret"},
			},
		}, secrets.ExportOptions{
			Format:   "json",
			Encrypt:  true,
			Password: "correct-horse-battery",
		})
		require.NoError(t, err)

		encPath := filepath.Join(t.TempDir(), "secrets.enc")
		require.NoError(t, os.WriteFile(encPath, encBytes, 0o600))

		// Direct CLI invocation on non-TTY routes through input.FromContext(ctx).ReadPassword and fails cleanly without writing to stdout.
		nonTTYCmd := CommandImport(cliParams, streams, "mycli/secrets")
		nonTTYCmd.SetContext(ctx)
		nonTTYCmd.SetArgs([]string{"-f", encPath})
		err = nonTTYCmd.Execute()
		require.Error(t, err)
		assert.Equal(t, exitcode.GeneralError, exitcode.GetCode(err))
		assert.Empty(t, outBuf.String(), "password prompt failure must not write trailing newline to stdout")

		// Decrypts cleanly when password reader supplies password.
		err = runImport(ctx, cliParams, importRunOptions{
			inputFile: encPath,
			readPassword: func(context.Context) (string, error) {
				return "correct-horse-battery", nil
			},
		})
		require.NoError(t, err)
		assert.Equal(t, []byte("enc-secret"), mockStore.Data["enc-key"])
	})

	t.Run("covers dry-run, skip-existing, overwrite, version mismatch, and empty user secrets", func(t *testing.T) {
		t.Parallel()
		mockStore := secrets.NewMockStore()
		mockStore.Data["existing-key"] = []byte("old-val")
		_, outBuf, errBuf, ctx := newTestCommandContext(t, cliParams)
		ctx = secrets.WithStore(ctx, mockStore)

		mismatchPath := filepath.Join(t.TempDir(), "mismatch.yaml")
		mismatchYAML := `version: "0"
exportedAt: "2026-01-01T00:00:00Z"
secrets:
  - name: existing-key
    value: new-val
  - name: fresh-key
    value: fresh-val
  - name: mycli.auth.token
    value: internal-val
`
		require.NoError(t, os.WriteFile(mismatchPath, []byte(mismatchYAML), 0o600))

		// Dry run does not mutate store.
		require.NoError(t, runImport(ctx, cliParams, importRunOptions{
			inputFile: mismatchPath,
			dryRun:    true,
		}))
		assert.NotContains(t, mockStore.Data, "fresh-key")
		assert.Contains(t, outBuf.String(), "Dry run")

		// Without overwrite: skips existing-key, creates fresh-key.
		outBuf.Reset()
		require.NoError(t, runImport(ctx, cliParams, importRunOptions{
			inputFile: mismatchPath,
			overwrite: false,
		}))
		assert.Equal(t, []byte("old-val"), mockStore.Data["existing-key"])
		assert.Equal(t, []byte("fresh-val"), mockStore.Data["fresh-key"])

		// With overwrite: updates existing-key.
		outBuf.Reset()
		require.NoError(t, runImport(ctx, cliParams, importRunOptions{
			inputFile: mismatchPath,
			overwrite: true,
		}))
		assert.Equal(t, []byte("new-val"), mockStore.Data["existing-key"])

		// Only internal secrets -> warning "No user secrets found in import file" on stderr.
		emptyPath := filepath.Join(t.TempDir(), "internal-only.yaml")
		require.NoError(t, os.WriteFile(emptyPath, []byte("version: \"1\"\nsecrets:\n  - name: mycli.auth.token\n    value: tok\n"), 0o600))
		outBuf.Reset()
		errBuf.Reset()
		require.NoError(t, runImport(ctx, cliParams, importRunOptions{inputFile: emptyPath}))
		assert.Empty(t, outBuf.String(), "warning must not write to stdout")
		assert.Contains(t, errBuf.String(), "No user secrets found")
	})
}

func TestCommandList(t *testing.T) {
	t.Parallel()

	cliParams := settings.NewCliParams()
	cliParams.BinaryName = "mycli"
	ioStreams, _, _ := terminal.NewTestIOStreams()
	cmd := CommandList(cliParams, ioStreams, "mycli/secrets")
	require.NotNil(t, cmd)
	assert.Equal(t, "list", cmd.Use)
	assert.Contains(t, cmd.Aliases, "ls")
	assert.NotEmpty(t, cmd.Short)
	assert.NotNil(t, cmd.RunE)
	assert.Contains(t, cmd.Long, "mycli.*")

	t.Run("display schema parses and renders card list and table snapshots", func(t *testing.T) {
		t.Parallel()
		_, ds, err := tui.ParseSchemaWithDisplay(secretsListSchemaJSON)
		require.NoError(t, err)
		require.NotNil(t, ds)
		assert.Equal(t, "name", ds.List.TitleField)

		items := []secrets.SecretListItem{
			{Name: "api-token", Type: "user"},
			{Name: "mycli.auth.token", Type: "internal"},
		}
		root, err := core.LoadObject(items)
		require.NoError(t, err)

		for _, width := range []int{80, 100, 120} {
			snap := tui.RenderSnapshot(root, tui.Config{
				AppName:       "mycli secrets list",
				Width:         width,
				Height:        24,
				NoColor:       true,
				DisplaySchema: ds,
			})
			assert.Contains(t, snap, "api-token")
		}
	})

	t.Run("empty store emits valid JSON array on stdout and human notice on stderr only", func(t *testing.T) {
		t.Parallel()
		mockStore := secrets.NewMockStore()

		// -o json: valid [] on stdout, nothing on stderr
		streams, outBuf, errBuf, ctx := newTestCommandContext(t, cliParams)
		ctx = secrets.WithStore(ctx, mockStore)
		jsonCmd := CommandList(cliParams, streams, "mycli/secrets")
		jsonCmd.SetContext(ctx)
		jsonCmd.SetArgs([]string{"-o", "json"})
		require.NoError(t, jsonCmd.Execute())

		var parsed []secrets.SecretListItem
		require.NoError(t, json.Unmarshal(outBuf.Bytes(), &parsed), "stdout was: %q", outBuf.String())
		assert.Empty(t, parsed)
		assert.Empty(t, errBuf.String())

		// -o yaml: valid [] on stdout, nothing on stderr
		outBuf.Reset()
		errBuf.Reset()
		yamlCmd := CommandList(cliParams, streams, "mycli/secrets")
		yamlCmd.SetContext(ctx)
		yamlCmd.SetArgs([]string{"-o", "yaml"})
		require.NoError(t, yamlCmd.Execute())
		require.NoError(t, yaml.Unmarshal(outBuf.Bytes(), &parsed))
		assert.Empty(t, parsed)
		assert.Empty(t, errBuf.String())

		// Default human mode: empty-state notice + next command goes to stderr and stdout stays empty (no empty table)
		outBuf.Reset()
		errBuf.Reset()
		autoCmd := CommandList(cliParams, streams, "mycli/secrets")
		autoCmd.SetContext(ctx)
		autoCmd.SetArgs([]string{})
		require.NoError(t, autoCmd.Execute())
		assert.Empty(t, outBuf.String(), "empty human mode must not render an empty table underneath")
		assert.Contains(t, errBuf.String(), "No secrets found. Run 'mycli secrets set <name>' to add one.")

		// Quiet mode on empty store suppresses both stderr notice and stdout empty table.
		quietParams := &settings.Run{BinaryName: "mycli", IsQuiet: true}
		qStreams, qOut, qErr, qCtx := newTestCommandContext(t, quietParams)
		qCtx = secrets.WithStore(qCtx, mockStore)
		quietCmd := CommandList(quietParams, qStreams, "mycli/secrets")
		quietCmd.SetContext(qCtx)
		quietCmd.SetArgs([]string{})
		require.NoError(t, quietCmd.Execute())
		assert.Empty(t, qOut.String(), "--quiet on empty store must not render an empty table")
		assert.Empty(t, qErr.String(), "--quiet must suppress empty-state stderr notice")

		// Unsupported -o test must still fail validation even on an empty store.
		tStreams, _, _, tCtx := newTestCommandContext(t, cliParams)
		tCtx = secrets.WithStore(tCtx, mockStore)
		testFmtCmd := CommandList(cliParams, tStreams, "mycli/secrets")
		testFmtCmd.SetContext(tCtx)
		testFmtCmd.SetArgs([]string{"-o", "test"})
		require.Error(t, testFmtCmd.Execute(), "-o test must not be silently accepted on an empty store")
	})

	t.Run("sorts items, classifies mycli.* as internal, and supports -w CEL filtering", func(t *testing.T) {
		t.Parallel()
		mockStore := secrets.NewMockStore()
		mockStore.Data["zeta"] = []byte("1")
		mockStore.Data["alpha"] = []byte("2")
		mockStore.Data["mycli.auth.token"] = []byte("3")

		streams, outBuf, _, ctx := newTestCommandContext(t, cliParams)
		ctx = secrets.WithStore(ctx, mockStore)

		allCmd := CommandList(cliParams, streams, "mycli/secrets")
		allCmd.SetContext(ctx)
		allCmd.SetArgs([]string{"--all", "-o", "json"})
		require.NoError(t, allCmd.Execute())

		var items []secrets.SecretListItem
		require.NoError(t, json.Unmarshal(outBuf.Bytes(), &items))
		assert.Equal(t, []secrets.SecretListItem{
			{Name: "alpha", Type: "user"},
			{Name: "mycli.auth.token", Type: "internal"},
			{Name: "zeta", Type: "user"},
		}, items)

		// Filter via -w and transform via -e
		outBuf.Reset()
		whereCmd := CommandList(cliParams, streams, "mycli/secrets")
		whereCmd.SetContext(ctx)
		whereCmd.SetArgs([]string{"--all", "-w", `_.type == "internal"`, "-o", "json"})
		require.NoError(t, whereCmd.Execute())
		require.NoError(t, json.Unmarshal(outBuf.Bytes(), &items))
		assert.Equal(t, []secrets.SecretListItem{
			{Name: "mycli.auth.token", Type: "internal"},
		}, items)

		outBuf.Reset()
		exprCmd := CommandList(cliParams, streams, "mycli/secrets")
		exprCmd.SetContext(ctx)
		exprCmd.SetArgs([]string{"-e", `_.map(x, x.name)`, "-o", "json"})
		require.NoError(t, exprCmd.Execute())
		var namesOnly []string
		require.NoError(t, json.Unmarshal(outBuf.Bytes(), &namesOnly))
		assert.Equal(t, []string{"alpha", "zeta"}, namesOnly)

		// Invalid -i without TTY surfaces error via writer and non-zero exit code
		noTTYInteractive := CommandList(cliParams, streams, "mycli/secrets")
		noTTYInteractive.SetContext(ctx)
		noTTYInteractive.SetArgs([]string{"-i"})
		err := noTTYInteractive.Execute()
		require.Error(t, err)
		assert.Equal(t, exitcode.GeneralError, exitcode.GetCode(err))

		// Invalid -o returns InvalidInput
		badCmd := CommandList(cliParams, streams, "mycli/secrets")
		badCmd.SetContext(ctx)
		badCmd.SetArgs([]string{"-o", "bogus"})
		err = badCmd.Execute()
		require.Error(t, err)
		assert.Equal(t, exitcode.InvalidInput, exitcode.GetCode(err))
	})
}

func TestCommandRotate(t *testing.T) {
	t.Parallel()

	t.Run("quiet without --yes refuses on non-TTY", func(t *testing.T) {
		t.Parallel()
		cliParams := settings.NewCliParams()
		cliParams.BinaryName = "mycli"
		cliParams.IsQuiet = true
		mockStore := secrets.NewMockStore()
		mockStore.Data["api-key"] = []byte("v1")

		ioStreams, _, errBuf, ctx := newTestCommandContext(t, cliParams)
		ctx = secrets.WithStore(ctx, mockStore)

		cmd := CommandRotate(cliParams, ioStreams, "mycli/secrets")
		require.NotNil(t, cmd)
		assert.Equal(t, "rotate", cmd.Use)
		assert.Contains(t, cmd.Long, "mycli.*")
		assert.NotContains(t, cmd.Long, "scafctl.*")
		y := cmd.Flags().Lookup("yes")
		require.NotNil(t, y)
		assert.Equal(t, "y", y.Shorthand)

		cmd.SetContext(ctx)
		cmd.SetArgs([]string{})
		err := cmd.Execute()
		require.Error(t, err)
		assert.Contains(t, errBuf.String(), "pass --yes (-y) to confirm")
		assert.Equal(t, 0, mockStore.RotateCalls)
	})

	t.Run("--yes rotates and routes progress step to stderr", func(t *testing.T) {
		t.Parallel()
		cliParams := settings.NewCliParams()
		cliParams.BinaryName = "mycli"
		cliParams.NoColor = true
		mockStore := secrets.NewMockStore()
		mockStore.Data["api-key"] = []byte("v1")

		ioStreams, outBuf, errBuf, ctx := newTestCommandContext(t, cliParams)
		ctx = secrets.WithStore(ctx, mockStore)

		cmd := CommandRotate(cliParams, ioStreams, "mycli/secrets")
		cmd.SetContext(ctx)
		cmd.SetArgs([]string{"--yes"})
		require.NoError(t, cmd.Execute())
		assert.Equal(t, 1, mockStore.RotateCalls)
		assert.Contains(t, outBuf.String(), "  - api-key\n")
		assert.NotContains(t, outBuf.String(), "Rotating master key...")
		assert.Contains(t, errBuf.String(), "Rotating master key...")
	})
}

func TestCommandSet(t *testing.T) {
	t.Parallel()

	cliParams := settings.NewCliParams()
	cliParams.BinaryName = "mycli"
	ioStreams, _, _ := terminal.NewTestIOStreams()
	cmd := CommandSet(cliParams, ioStreams, "mycli/secrets")
	require.NotNil(t, cmd)
	assert.Equal(t, "set [name] [value]", cmd.Use)
	assert.NotEmpty(t, cmd.Short)
	assert.NotNil(t, cmd.RunE)
	assert.Contains(t, cmd.Long, "mycli secrets set name -f /path/to/file")
	assert.NotContains(t, cmd.Long, "scafctl secrets set")

	fileFlag := cmd.Flags().ShorthandLookup("f")
	require.NotNil(t, fileFlag, "-f shorthand should exist on secrets set")
	assert.Equal(t, "file", fileFlag.Name)

	t.Run("accepts non-os.File io.Reader stdin and rejects missing value or internal prefix", func(t *testing.T) {
		t.Parallel()
		mockStore := secrets.NewMockStore()
		streams, outBuf, errBuf, ctx := newTestCommandContext(t, cliParams)
		ctx = secrets.WithStore(ctx, mockStore)

		// Piped bytes.Buffer / strings.Reader stdin
		streams.In = io.NopCloser(strings.NewReader("piped-secret-bytes"))
		setCmd := CommandSet(cliParams, streams, "mycli/secrets")
		setCmd.SetContext(ctx)
		setCmd.SetArgs([]string{"from-reader"})
		require.NoError(t, setCmd.Execute())
		assert.Equal(t, []byte("piped-secret-bytes"), mockStore.Data["from-reader"])
		assert.Contains(t, outBuf.String(), "Created secret")

		// Empty non-file reader with no args/flags -> InvalidInput
		emptyStreams, _, _, ctx2 := newTestCommandContext(t, cliParams)
		ctx2 = secrets.WithStore(ctx2, mockStore)
		missingCmd := CommandSet(cliParams, emptyStreams, "mycli/secrets")
		missingCmd.SetContext(ctx2)
		missingCmd.SetArgs([]string{"no-val"})
		err := missingCmd.Execute()
		require.Error(t, err)
		assert.Equal(t, exitcode.InvalidInput, exitcode.GetCode(err))

		// Rejects mycli.* and scafctl.* internal secret names
		errBuf.Reset()
		internalCmd := CommandSet(cliParams, emptyStreams, "mycli/secrets")
		internalCmd.SetContext(ctx2)
		internalCmd.SetArgs([]string{"mycli.auth.token", "val"})
		err = internalCmd.Execute()
		require.Error(t, err)
		assert.Equal(t, exitcode.InvalidInput, exitcode.GetCode(err))

		// Accepts OS pipe (*os.File non-char-device) and explicit --value ""
		rPipe, wPipe, pipeErr := os.Pipe()
		require.NoError(t, pipeErr)
		_, err = wPipe.WriteString("os-pipe-secret")
		require.NoError(t, err)
		require.NoError(t, wPipe.Close())
		t.Cleanup(func() { _ = rPipe.Close() })

		pipeStreams, _, _, ctx3 := newTestCommandContext(t, cliParams)
		ctx3 = secrets.WithStore(ctx3, mockStore)
		pipeStreams.In = rPipe
		pipeCmd := CommandSet(cliParams, pipeStreams, "mycli/secrets")
		pipeCmd.SetContext(ctx3)
		pipeCmd.SetArgs([]string{"from-os-pipe"})
		require.NoError(t, pipeCmd.Execute())
		assert.Equal(t, []byte("os-pipe-secret"), mockStore.Data["from-os-pipe"])

		emptyValStreams, _, _, ctx4 := newTestCommandContext(t, cliParams)
		ctx4 = secrets.WithStore(ctx4, mockStore)
		emptyValCmd := CommandSet(cliParams, emptyValStreams, "mycli/secrets")
		emptyValCmd.SetContext(ctx4)
		emptyValCmd.SetArgs([]string{"empty-explicit", "--value", ""})
		require.NoError(t, emptyValCmd.Execute())
		assert.Empty(t, mockStore.Data["empty-explicit"])
	})

	t.Run("surfaces stdin read error", func(t *testing.T) {
		t.Parallel()
		mockStore := secrets.NewMockStore()
		streams, _, _, ctx := newTestCommandContext(t, cliParams)
		ctx = secrets.WithStore(ctx, mockStore)
		streams.In = io.NopCloser(&failingReader{err: errors.New("broken pipe")})

		setCmd := CommandSet(cliParams, streams, "mycli/secrets")
		setCmd.SetContext(ctx)
		setCmd.SetArgs([]string{"bad-stdin"})
		err := setCmd.Execute()
		require.Error(t, err)
		assert.Equal(t, exitcode.GeneralError, exitcode.GetCode(err))
	})
}

type failingReader struct {
	err error
}

func (f *failingReader) Read([]byte) (int, error) {
	return 0, f.err
}

func BenchmarkCommandSecrets(b *testing.B) {
	cliParams := settings.NewCliParams()
	ioStreams, _, _ := terminal.NewTestIOStreams()
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		CommandSecrets(cliParams, ioStreams, "scafctl")
	}
}

// TestCommandSecrets_UnknownSubcommandErrors verifies that an unknown
// subcommand errors (non-zero) while a bare invocation shows help and exits 0.
func TestCommandSecrets_UnknownSubcommandErrors(t *testing.T) {
	cliParams := settings.NewCliParams()
	ioStreams, _, _ := terminal.NewTestIOStreams()

	cmd := CommandSecrets(cliParams, ioStreams, "scafctl")
	cmd.SetArgs([]string{"bogus-xyz"})
	cmd.SilenceErrors = true
	cmd.SilenceUsage = true
	err := cmd.Execute()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "unknown command")

	cmd2 := CommandSecrets(cliParams, ioStreams, "scafctl")
	cmd2.SetArgs([]string{})
	cmd2.SilenceErrors = true
	cmd2.SilenceUsage = true
	assert.NoError(t, cmd2.Execute())
}

func TestNewStoreFromContext_EmbedderEnvAndConfig(t *testing.T) {
	zkeyring.MockInitWithError(zkeyring.ErrUnsupportedPlatform)
	t.Cleanup(zkeyring.MockRestore)

	fakeHome := t.TempDir()
	dataHome := t.TempDir()
	t.Setenv("HOME", fakeHome)
	t.Setenv("USERPROFILE", fakeHome)
	t.Setenv("XDG_DATA_HOME", dataHome)
	t.Setenv("MYCLI_SECRET_KEY", "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY=")
	t.Setenv("MYCLI_SECRETS_DIR", "")

	cliParams := settings.NewCliParams()
	cliParams.BinaryName = "mycli"

	// Config RequireSecureKeyring=true rejects env keyring fallback when env var is unset.
	t.Setenv("MYCLI_REQUIRE_SECURE_KEYRING", "")
	cfg := &config.Config{}
	cfg.Settings.RequireSecureKeyring = true
	ctxWithCfg := config.WithConfig(t.Context(), cfg)
	_, err := newStoreFromContext(ctxWithCfg, cliParams)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "requireSecureKeyring")

	// MYCLI_REQUIRE_SECURE_KEYRING=false overrides config and scopes store to <XDG_DATA_HOME>/mycli/secrets.
	t.Setenv("MYCLI_REQUIRE_SECURE_KEYRING", "false")
	store, err := newStoreFromContext(ctxWithCfg, cliParams)
	require.NoError(t, err)
	dp, ok := store.(interface{ SecretsDir() string })
	require.True(t, ok)
	assert.Equal(t, filepath.Join(dataHome, "mycli", "secrets"), dp.SecretsDir())
}
