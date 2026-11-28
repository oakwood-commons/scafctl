// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package catalog

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Masterminds/semver/v3"
	"github.com/adrg/xdg"
	"github.com/go-logr/logr"
	"github.com/oakwood-commons/scafctl/pkg/catalog"
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

func TestCommandSave(t *testing.T) {
	t.Parallel()

	cliParams := settings.NewCliParams()
	cliParams.BinaryName = "mycli"
	ioStreams, _, _ := terminal.NewTestIOStreams()
	cmd := CommandSave(cliParams, ioStreams, "mycli/catalog")

	require.NotNil(t, cmd)
	assert.Equal(t, "save <name[@version]> --output-file <file.tar>", cmd.Use)
	assert.NotEmpty(t, cmd.Short)
	assert.NotNil(t, cmd.RunE)
	assert.Contains(t, cmd.Long, "'mycli catalog load'")
	assert.Contains(t, cmd.Long, "mycli catalog save my-solution --output-file my-solution.tar")
	assert.NotContains(t, cmd.Long, "scafctl catalog")

	outFileFlag := cmd.Flags().Lookup("output-file")
	require.NotNil(t, outFileFlag, "--output-file flag must exist")
	assert.Empty(t, outFileFlag.Shorthand, "--output-file must not claim -o shorthand")

	outFormatFlag := cmd.Flags().Lookup("output")
	require.NotNil(t, outFormatFlag, "--output format flag must exist")
	assert.Equal(t, "o", outFormatFlag.Shorthand, "-o must bind to --output format")
	assert.Equal(t, "auto", outFormatFlag.DefValue)

	assert.Nil(t, cmd.Flags().ShorthandLookup("f"), "-f shorthand must not exist on catalog save")

	kindFlag := cmd.Flags().Lookup("kind")
	require.NotNil(t, kindFlag, "--kind flag must exist on catalog save")
	assert.Equal(t, "k", kindFlag.Shorthand)
}

func TestCommandLoad_ForceFlagHasNoShorthand(t *testing.T) {
	t.Parallel()

	cliParams := settings.NewCliParams()
	ioStreams, _, _ := terminal.NewTestIOStreams()
	cmd := CommandLoad(cliParams, ioStreams, "scafctl/catalog")

	forceFlag := cmd.Flags().Lookup("force")
	require.NotNil(t, forceFlag, "--force flag must exist on catalog load")
	assert.Empty(t, forceFlag.Shorthand, "--force must not bind -f on catalog load")
	assert.Nil(t, cmd.Flags().ShorthandLookup("f"), "-f shorthand must not exist on catalog load")

	outFlag := cmd.Flags().Lookup("output")
	require.NotNil(t, outFlag)
	assert.Equal(t, "o", outFlag.Shorthand)
}

func TestCommandSave_FlagAndArgValidation(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		args    []string
		wantErr string
	}{
		{
			name:    "missing reference and output-file",
			args:    []string{},
			wantErr: "accepts 1 arg(s)",
		},
		{
			name:    "missing required output-file flag",
			args:    []string{"my-solution"},
			wantErr: `required flag(s) "output-file" not set`,
		},
		{
			name:    "misusing -o with tar path rejected by format validator",
			args:    []string{"my-solution", "-o", "archive.tar"},
			wantErr: "invalid output format",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			cliParams := settings.NewCliParams()
			ioStreams, _, _ := terminal.NewTestIOStreams()
			cmd := CommandSave(cliParams, ioStreams, "scafctl/catalog")
			cmd.SetContext(newCatalogTestCtx(t))
			cmd.SetArgs(tt.args)

			err := cmd.Execute()
			require.Error(t, err)
			assert.Contains(t, err.Error(), tt.wantErr)
		})
	}
}

func setupSaveTestCatalog(t *testing.T, versions ...string) string {
	t.Helper()
	tmpDir := t.TempDir()
	t.Setenv("XDG_DATA_HOME", tmpDir)
	xdg.Reload()
	t.Cleanup(xdg.Reload)

	cat, err := catalog.NewLocalCatalog(logr.Discard())
	require.NoError(t, err)

	for _, ver := range versions {
		ref := catalog.Reference{
			Kind:    catalog.ArtifactKindSolution,
			Name:    "demo-sol",
			Version: semver.MustParse(ver),
		}
		_, err := cat.Store(context.Background(), ref, []byte("name: demo-sol\nversion: "+ver+"\n"), nil, nil, false)
		require.NoError(t, err)
	}

	return tmpDir
}

func TestCommandSave_NotFound(t *testing.T) {
	tmpDir := setupSaveTestCatalog(t)
	tarPath := filepath.Join(tmpDir, "missing.tar")

	cliParams := settings.NewCliParams()
	ioStreams, _, errBuf := terminal.NewTestIOStreams()
	w := writer.New(ioStreams, cliParams)
	ctx := writer.WithWriter(context.Background(), w)

	cmd := CommandSave(cliParams, ioStreams, "scafctl/catalog")
	cmd.SetContext(ctx)
	cmd.SetArgs([]string{"does-not-exist", "--output-file", tarPath})

	err := cmd.Execute()
	require.Error(t, err)
	assert.Equal(t, exitcode.FileNotFound, exitcode.GetCode(err))
	assert.Contains(t, errBuf.String(), "not found in catalog")
}

func TestCommandSave_InvalidOutputDestination(t *testing.T) {
	tmpDir := setupSaveTestCatalog(t, "1.0.0")
	badTarPath := filepath.Join(tmpDir, "missing-dir", "nested", "out.tar")

	cliParams := settings.NewCliParams()
	ioStreams, _, errBuf := terminal.NewTestIOStreams()
	w := writer.New(ioStreams, cliParams)
	ctx := writer.WithWriter(context.Background(), w)

	cmd := CommandSave(cliParams, ioStreams, "scafctl/catalog")
	cmd.SetContext(ctx)
	cmd.SetArgs([]string{"demo-sol@1.0.0", "--output-file", badTarPath})

	err := cmd.Execute()
	require.Error(t, err)
	assert.Equal(t, exitcode.CatalogError, exitcode.GetCode(err))
	assert.Contains(t, errBuf.String(), "failed to save artifact")
}

func TestCommandSave_UnsupportedTestFormatPreservesExistingDestination(t *testing.T) {
	_ = setupSaveTestCatalog(t, "1.0.0")
	t.Chdir(t.TempDir())
	const existingArchiveName = "existing.tar"
	sentinel := []byte("existing-archive-bytes-do-not-truncate")
	require.NoError(t, os.WriteFile(existingArchiveName, sentinel, 0o600))

	cliParams := settings.NewCliParams()
	ioStreams, _, errBuf := terminal.NewTestIOStreams()
	w := writer.New(ioStreams, cliParams)
	ctx := writer.WithWriter(context.Background(), w)

	cmd := CommandSave(cliParams, ioStreams, "scafctl/catalog")
	cmd.SetContext(ctx)
	cmd.SetArgs([]string{"demo-sol@1.0.0", "--output-file", existingArchiveName, "-o", "test"})

	err := cmd.Execute()
	require.Error(t, err)
	assert.Equal(t, exitcode.InvalidInput, exitcode.GetCode(err))
	assert.Contains(t, errBuf.String(), `output format "test" is not supported`)

	info, statErr := os.Stat(existingArchiveName)
	require.NoError(t, statErr)
	assert.Equal(t, int64(len(sentinel)), info.Size(), "unsupported -o test must not truncate an existing archive")
}

func TestCommandSave_OutputModes(t *testing.T) {
	tmpDir := setupSaveTestCatalog(t, "1.0.0", "2.0.0")

	t.Run("default human output saves latest version without kvx table", func(t *testing.T) {
		tarPath := filepath.Join(tmpDir, "default.tar")
		cliParams := settings.NewCliParams()
		ioStreams, outBuf, _ := terminal.NewTestIOStreams()
		w := writer.New(ioStreams, cliParams)
		ctx := writer.WithWriter(context.Background(), w)

		cmd := CommandSave(cliParams, ioStreams, "scafctl/catalog")
		cmd.SetContext(ctx)
		cmd.SetArgs([]string{"demo-sol", "--output-file", tarPath})

		require.NoError(t, cmd.Execute())
		assert.FileExists(t, tarPath)
		out := outBuf.String()
		assert.Contains(t, out, "Saved demo-sol@2.0.0")
		assert.Contains(t, out, tarPath)
		assert.NotContains(t, out, "outputPath", "default human mode must not append kvx table")
	})

	t.Run("explicit table output routes through kvx without human banner", func(t *testing.T) {
		tarPath := filepath.Join(tmpDir, "table.tar")
		cliParams := settings.NewCliParams()
		ioStreams, outBuf, _ := terminal.NewTestIOStreams()
		w := writer.New(ioStreams, cliParams)
		ctx := writer.WithWriter(context.Background(), w)

		cmd := CommandSave(cliParams, ioStreams, "scafctl/catalog")
		cmd.SetContext(ctx)
		cmd.SetArgs([]string{"demo-sol@1.0.0", "--output-file", tarPath, "-o", "table"})

		require.NoError(t, cmd.Execute())
		assert.FileExists(t, tarPath)
		out := outBuf.String()
		assert.NotContains(t, out, "Saved demo-sol")
		assert.Contains(t, out, "demo-sol")
		assert.Contains(t, out, "1.0.0")
	})

	t.Run("json output emits structured SaveOutput without human banner", func(t *testing.T) {
		tarPath := filepath.Join(tmpDir, "json.tar")
		cliParams := settings.NewCliParams()
		ioStreams, outBuf, _ := terminal.NewTestIOStreams()
		w := writer.New(ioStreams, cliParams)
		ctx := writer.WithWriter(context.Background(), w)

		cmd := CommandSave(cliParams, ioStreams, "scafctl/catalog")
		cmd.SetContext(ctx)
		cmd.SetArgs([]string{"demo-sol@1.0.0", "--output-file", tarPath, "-o", "json"})

		require.NoError(t, cmd.Execute())
		assert.FileExists(t, tarPath)

		var got SaveOutput
		require.NoError(t, json.Unmarshal(outBuf.Bytes(), &got), "stdout must be valid JSON: %s", outBuf.String())
		assert.Equal(t, "demo-sol", got.Name)
		assert.Equal(t, "1.0.0", got.Version)
		assert.Equal(t, "solution", got.Kind)
		assert.True(t, strings.HasPrefix(got.Digest, "sha256:"))
		info, statErr := os.Stat(tarPath)
		require.NoError(t, statErr)
		assert.Equal(t, info.Size(), got.Size, "reported size must match finalized archive size on disk")
		assert.Equal(t, tarPath, got.OutputPath)
	})

	t.Run("yaml output emits structured SaveOutput", func(t *testing.T) {
		tarPath := filepath.Join(tmpDir, "yaml.tar")
		cliParams := settings.NewCliParams()
		ioStreams, outBuf, _ := terminal.NewTestIOStreams()
		w := writer.New(ioStreams, cliParams)
		ctx := writer.WithWriter(context.Background(), w)

		cmd := CommandSave(cliParams, ioStreams, "scafctl/catalog")
		cmd.SetContext(ctx)
		cmd.SetArgs([]string{"demo-sol@1.0.0", "--output-file", tarPath, "-o", "yaml"})

		require.NoError(t, cmd.Execute())
		var got SaveOutput
		require.NoError(t, yaml.Unmarshal(outBuf.Bytes(), &got), "stdout must be valid YAML: %s", outBuf.String())
		assert.Equal(t, "demo-sol", got.Name)
		assert.Equal(t, "1.0.0", got.Version)
		assert.Equal(t, tarPath, got.OutputPath)
	})

	t.Run("quiet format suppresses stdout", func(t *testing.T) {
		tarPath := filepath.Join(tmpDir, "quiet-fmt.tar")
		cliParams := settings.NewCliParams()
		ioStreams, outBuf, _ := terminal.NewTestIOStreams()
		w := writer.New(ioStreams, cliParams)
		ctx := writer.WithWriter(context.Background(), w)

		cmd := CommandSave(cliParams, ioStreams, "scafctl/catalog")
		cmd.SetContext(ctx)
		cmd.SetArgs([]string{"demo-sol@1.0.0", "--output-file", tarPath, "-o", "quiet"})

		require.NoError(t, cmd.Execute())
		assert.FileExists(t, tarPath)
		assert.Empty(t, strings.TrimSpace(outBuf.String()))
	})

	t.Run("global quiet flag suppresses default human output", func(t *testing.T) {
		tarPath := filepath.Join(tmpDir, "global-quiet.tar")
		cliParams := settings.NewCliParams()
		cliParams.IsQuiet = true
		ioStreams, outBuf, _ := terminal.NewTestIOStreams()
		w := writer.New(ioStreams, cliParams)
		ctx := writer.WithWriter(context.Background(), w)

		cmd := CommandSave(cliParams, ioStreams, "scafctl/catalog")
		cmd.SetContext(ctx)
		cmd.SetArgs([]string{"demo-sol@1.0.0", "--output-file", tarPath})

		require.NoError(t, cmd.Execute())
		assert.FileExists(t, tarPath)
		assert.Empty(t, strings.TrimSpace(outBuf.String()))
	})

	t.Run("expression filter emits projected field cleanly", func(t *testing.T) {
		tarPath := filepath.Join(tmpDir, "expr.tar")
		cliParams := settings.NewCliParams()
		ioStreams, outBuf, _ := terminal.NewTestIOStreams()
		w := writer.New(ioStreams, cliParams)
		ctx := writer.WithWriter(context.Background(), w)

		cmd := CommandSave(cliParams, ioStreams, "scafctl/catalog")
		cmd.SetContext(ctx)
		cmd.SetArgs([]string{"demo-sol@1.0.0", "--output-file", tarPath, "-e", "_.digest"})

		require.NoError(t, cmd.Execute())
		assert.True(t, strings.HasPrefix(strings.TrimSpace(outBuf.String()), "sha256:"), "out=%q", outBuf.String())
	})
}

func TestCommandSave_KindDisambiguationAndInvalidKind(t *testing.T) {
	tmpDir := t.TempDir()
	t.Setenv("XDG_DATA_HOME", tmpDir)

	cat, err := catalog.NewLocalCatalog(logr.Discard())
	require.NoError(t, err)
	v1 := semver.MustParse("1.0.0")
	_, err = cat.Store(context.Background(), catalog.Reference{Kind: catalog.ArtifactKindProvider, Name: "github", Version: v1}, []byte("prov"), nil, nil, false)
	require.NoError(t, err)
	_, err = cat.Store(context.Background(), catalog.Reference{Kind: catalog.ArtifactKindAuthHandler, Name: "github", Version: v1}, []byte("auth"), nil, nil, false)
	require.NoError(t, err)

	// Invalid --kind fails with InvalidInput.
	cliParams := settings.NewCliParams()
	ioStreams, _, _ := terminal.NewTestIOStreams()
	cmdBadKind := CommandSave(cliParams, ioStreams, "scafctl/catalog")
	cmdBadKind.SetContext(newCatalogTestCtx(t))
	cmdBadKind.SetArgs([]string{"github@1.0.0", "-k", "bogus", "--output-file", filepath.Join(tmpDir, "bad.tar")})
	errBad := cmdBadKind.Execute()
	require.Error(t, errBad)
	assert.Equal(t, exitcode.InvalidInput, exitcode.GetCode(errBad))

	// Dual-kind without --kind fails closed with AmbiguousKindError.
	ioAmb, _, errBufAmb := terminal.NewTestIOStreams()
	ctxAmb := writer.WithWriter(context.Background(), writer.New(ioAmb, cliParams))
	cmdAmb := CommandSave(cliParams, ioAmb, "scafctl/catalog")
	cmdAmb.SetContext(ctxAmb)
	cmdAmb.SetArgs([]string{"github@1.0.0", "--output-file", filepath.Join(tmpDir, "amb.tar")})
	errAmb := cmdAmb.Execute()
	require.Error(t, errAmb)
	assert.Equal(t, exitcode.InvalidInput, exitcode.GetCode(errAmb))
	assert.Contains(t, errBufAmb.String(), "matches multiple kinds (provider, auth-handler)")

	// Passing -k provider saves the provider artifact cleanly.
	outPath := filepath.Join(tmpDir, "github-provider.tar")
	ioOK, outBufOK, _ := terminal.NewTestIOStreams()
	ctxOK := writer.WithWriter(context.Background(), writer.New(ioOK, cliParams))
	cmdOK := CommandSave(cliParams, ioOK, "scafctl/catalog")
	cmdOK.SetContext(ctxOK)
	cmdOK.SetArgs([]string{"github@1.0.0", "-k", "provider", "--output-file", outPath, "-o", "json"})
	require.NoError(t, cmdOK.Execute())
	assert.Contains(t, outBufOK.String(), `"kind": "provider"`)
	assert.FileExists(t, outPath)
}

func BenchmarkCommandSave_Construction(b *testing.B) {
	cliParams := settings.NewCliParams()
	ioStreams, _, _ := terminal.NewTestIOStreams()
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		_ = CommandSave(cliParams, ioStreams, "scafctl/catalog")
	}
}
