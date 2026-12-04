// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package cache

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/oakwood-commons/kvx/pkg/tui"
	cachelib "github.com/oakwood-commons/scafctl/pkg/cache"
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/plugin"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/input"
	"github.com/oakwood-commons/scafctl/pkg/terminal/kvx"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

func TestCommandCache(t *testing.T) {
	cliParams := settings.NewCliParams()
	ioStreams, _, _ := terminal.NewTestIOStreams()
	cmd := CommandCache(cliParams, ioStreams, "scafctl")
	require.NotNil(t, cmd)
	assert.Equal(t, "cache", cmd.Use)
	assert.NotEmpty(t, cmd.Short)
	assert.True(t, cmd.SilenceUsage)
	assert.NotNil(t, cmd.RunE, "parent cache command needs a help-only RunE so NoArgs rejects unknown subcommands")
	subCmds := cmd.Commands()
	require.Len(t, subCmds, 2, "should have 2 subcommands: clear, info")
	cmdNames := make([]string, len(subCmds))
	for i, c := range subCmds {
		cmdNames[i] = c.Name()
	}
	assert.Contains(t, cmdNames, "clear")
	assert.Contains(t, cmdNames, "info")
}

func TestCommandClear(t *testing.T) {
	cliParams := settings.NewCliParams()
	ioStreams, _, _ := terminal.NewTestIOStreams()
	cmd := CommandClear(cliParams, ioStreams, "scafctl/cache")
	require.NotNil(t, cmd)
	assert.Equal(t, "clear", cmd.Use)
	assert.Contains(t, cmd.Aliases, "clean")
	assert.Contains(t, cmd.Aliases, "rm")
	assert.NotEmpty(t, cmd.Short)
	assert.NotNil(t, cmd.RunE)
	assert.Contains(t, cmd.Long, "plugins")
	assert.NotContains(t, cmd.Long, "artifact")
}

func TestCommandClear_Flags(t *testing.T) {
	cliParams := settings.NewCliParams()
	ioStreams, _, _ := terminal.NewTestIOStreams()
	cmd := CommandClear(cliParams, ioStreams, "scafctl/cache")
	tests := []struct {
		name      string
		flagName  string
		defVal    string
		shorthand string
	}{
		{"kind", "kind", "", "k"},
		{"name", "name", "", "n"},
		{"yes", "yes", "false", "y"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := cmd.Flags().Lookup(tt.flagName)
			require.NotNil(t, f, "flag %q should exist", tt.flagName)
			assert.Equal(t, tt.defVal, f.DefValue, "flag %q default value", tt.flagName)
			assert.Equal(t, tt.shorthand, f.Shorthand)
		})
	}

	assert.Nil(t, cmd.Flags().Lookup("force"), "--force must be removed from cache clear")
	assert.Nil(t, cmd.Flags().ShorthandLookup("f"), "shorthand -f must not be bound on cache clear")
}

func TestCommandClear_PluginsAndEmbedderIsolation(t *testing.T) {
	cacheHome := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", cacheHome)

	// Populate mycli HTTP, build, and plugin caches plus scafctl plugin cache.
	mycliHTTP := settings.HTTPCacheDirFor("mycli")
	mycliBuild := settings.BuildCacheDirFor("mycli")
	mycliPlugins := settings.PluginCacheDirFor("mycli")
	scafctlPlugins := settings.PluginCacheDirFor(settings.CliBinaryName)

	require.NoError(t, os.MkdirAll(mycliHTTP, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(mycliHTTP, "entry1"), []byte("http"), 0o600))
	require.NoError(t, os.MkdirAll(mycliBuild, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(mycliBuild, "fp1"), []byte("build"), 0o600))

	_, err := plugin.NewCache(mycliPlugins).Put("aws-provider", "1.0.0", plugin.CurrentPlatform(), []byte("aws"))
	require.NoError(t, err)
	_, err = plugin.NewCache(mycliPlugins).Put("github", "2.0.0", plugin.CurrentPlatform(), []byte("gh"))
	require.NoError(t, err)
	_, err = plugin.NewCache(scafctlPlugins).Put("keep-scafctl", "1.0.0", plugin.CurrentPlatform(), []byte("keep"))
	require.NoError(t, err)

	execClear := func(binaryName string, args ...string) (string, string, error) {
		cliParams := settings.NewCliParams()
		cliParams.BinaryName = binaryName
		ioStreams, outBuf, errBuf := terminal.NewTestIOStreams()
		w := writer.New(ioStreams, cliParams)
		in := input.New(ioStreams, cliParams)
		ctx := input.WithInput(writer.WithWriter(t.Context(), w), in)
		cmd := CommandClear(cliParams, ioStreams, binaryName+"/cache")
		cmd.SetContext(ctx)
		cmd.SetArgs(args)
		execErr := cmd.Execute()
		return outBuf.String(), errBuf.String(), execErr
	}

	// 1. Clear matching plugin via --kind plugins --name "aws*" in JSON mode.
	outJSON, _, err := execClear("mycli", "--kind", "plugins", "--name", "aws*", "--yes", "-o", "json")
	require.NoError(t, err)
	var parsed cachelib.ClearOutput
	require.NoError(t, json.Unmarshal([]byte(outJSON), &parsed))
	assert.Equal(t, int64(1), parsed.RemovedFiles)
	assert.Equal(t, "plugins", parsed.Kind)
	assert.Equal(t, "aws*", parsed.Name)

	// github in mycli and keep-scafctl in scafctl remain intact; HTTP and build caches untouched.
	mycliRemaining, err := plugin.NewCache(mycliPlugins).List()
	require.NoError(t, err)
	require.Len(t, mycliRemaining, 1)
	assert.Equal(t, "github", mycliRemaining[0].Name)
	assert.FileExists(t, filepath.Join(mycliHTTP, "entry1"))
	assert.FileExists(t, filepath.Join(mycliBuild, "fp1"))

	// 2. Clear all caches for mycli; scafctl plugin cache stays untouched.
	outHuman, _, err := execClear("mycli", "-y")
	require.NoError(t, err)
	assert.Contains(t, outHuman, "Cleared cache")
	assert.Contains(t, outHuman, "Removed files: 3")

	scafctlRemaining, err := plugin.NewCache(scafctlPlugins).List()
	require.NoError(t, err)
	assert.Len(t, scafctlRemaining, 1, "clearing mycli cache must not touch scafctl cache")

	// 3. Reject removed artifact kind with InvalidInput.
	_, errOut, err := execClear("mycli", "--kind", "artifact", "--yes")
	require.Error(t, err)
	assert.Equal(t, exitcode.InvalidInput, exitcode.GetCode(err))
	assert.Contains(t, errOut, `invalid cache kind "artifact"`)

	// 4. -o quiet without --yes refuses on non-TTY, while -o quiet --yes suppresses all output and clears.
	require.NoError(t, os.WriteFile(filepath.Join(mycliHTTP, "entry2"), []byte("http2"), 0o600))
	_, errDenied, err := execClear("mycli", "-o", "quiet")
	require.Error(t, err)
	assert.Contains(t, errDenied, "pass --yes (-y) to confirm")
	assert.FileExists(t, filepath.Join(mycliHTTP, "entry2"))

	outQuiet, errQuiet, err := execClear("mycli", "-o", "quiet", "--yes")
	require.NoError(t, err)
	assert.Empty(t, outQuiet, "-o quiet must produce zero stdout")
	assert.Empty(t, errQuiet, "-o quiet must produce zero stderr")
	assert.NoFileExists(t, filepath.Join(mycliHTTP, "entry2"))
}

func TestCommandClear_ConfirmationAndSkippedBranches(t *testing.T) {
	cacheHome := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", cacheHome)

	t.Run("missing writer in context returns error", func(t *testing.T) {
		cliParams := settings.NewCliParams()
		ioStreams, _, _ := terminal.NewTestIOStreams()
		cmd := CommandClear(cliParams, ioStreams, "scafctl/cache")
		cmd.SetContext(t.Context())
		cmd.SetArgs([]string{"--yes"})
		err := cmd.Execute()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "writer not initialized")
	})

	t.Run("missing input in context without --yes returns error", func(t *testing.T) {
		cliParams := settings.NewCliParams()
		ioStreams, _, _ := terminal.NewTestIOStreams()
		w := writer.New(ioStreams, cliParams)
		cmd := CommandClear(cliParams, ioStreams, "scafctl/cache")
		cmd.SetContext(writer.WithWriter(t.Context(), w))
		cmd.SetArgs([]string{})
		err := cmd.Execute()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "input not initialized")
	})

	t.Run("non-TTY confirmation error returns GeneralError", func(t *testing.T) {
		cliParams := settings.NewCliParams()
		ioStreams, _, errBuf := terminal.NewTestIOStreams()
		w := writer.New(ioStreams, cliParams)
		in := input.New(ioStreams, cliParams)
		ctx := input.WithInput(writer.WithWriter(t.Context(), w), in)
		cmd := CommandClear(cliParams, ioStreams, "scafctl/cache")
		cmd.SetContext(ctx)
		cmd.SetArgs([]string{"--kind", "plugins", "--name", "aws*"})
		err := cmd.Execute()
		require.Error(t, err)
		assert.Equal(t, exitcode.GeneralError, exitcode.GetCode(err))
		assert.Contains(t, errBuf.String(), "failed to read confirmation")
	})

	t.Run("human mode skipped locked plugin reports skipped count and stderr warning", func(t *testing.T) {
		cliParams := settings.NewCliParams()
		cliParams.BinaryName = "mycli"
		ioStreams, outBuf, errBuf := terminal.NewTestIOStreams()
		w := writer.New(ioStreams, cliParams)
		ctx := writer.WithWriter(t.Context(), w)

		opts := &ClearOptions{
			CliParams: cliParams,
			IOStreams: ioStreams,
			Kind:      "plugins",
			Yes:       true,
			clearFn: func(_ cachelib.Kind, _, _ string) (cachelib.ClearOutput, error) {
				return cachelib.ClearOutput{
					Kind: "plugins",
					Skipped: []plugin.PruneSkipped{
						{Name: "locked-only", Reason: "in use"},
						{Name: "aws-provider", Version: "1.2.0", Platform: "linux/amd64", Reason: "busy"},
					},
				}, nil
			},
		}
		require.NoError(t, runClear(ctx, opts, &kvx.OutputOptions{IOStreams: ioStreams}))
		assert.Contains(t, errBuf.String(), "Skipped locked-only: in use")
		assert.Contains(t, errBuf.String(), "Skipped aws-provider@1.2.0 (linux/amd64): busy")
		assert.Contains(t, outBuf.String(), "No cached content removed (2 entry(s) skipped)")
	})

	t.Run("clear failure returns GeneralError", func(t *testing.T) {
		cliParams := settings.NewCliParams()
		ioStreams, _, errBuf := terminal.NewTestIOStreams()
		w := writer.New(ioStreams, cliParams)
		ctx := writer.WithWriter(t.Context(), w)

		opts := &ClearOptions{
			CliParams: cliParams,
			IOStreams: ioStreams,
			Yes:       true,
			clearFn: func(_ cachelib.Kind, _, _ string) (cachelib.ClearOutput, error) {
				return cachelib.ClearOutput{}, assert.AnError
			},
		}
		err := runClear(ctx, opts, &kvx.OutputOptions{IOStreams: ioStreams})
		require.Error(t, err)
		assert.Equal(t, exitcode.GeneralError, exitcode.GetCode(err))
		assert.Contains(t, errBuf.String(), assert.AnError.Error())
	})
}

func TestCommandInfo(t *testing.T) {
	cliParams := settings.NewCliParams()
	ioStreams, _, _ := terminal.NewTestIOStreams()
	cmd := CommandInfo(cliParams, ioStreams, "scafctl/cache")
	require.NotNil(t, cmd)
	assert.Equal(t, "info", cmd.Use)
	assert.Contains(t, cmd.Aliases, "status")
	assert.Contains(t, cmd.Aliases, "show")
	assert.NotEmpty(t, cmd.Short)
	assert.NotNil(t, cmd.RunE)
}

func BenchmarkCommandCache(b *testing.B) {
	cliParams := settings.NewCliParams()
	ioStreams, _, _ := terminal.NewTestIOStreams()
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		CommandCache(cliParams, ioStreams, "scafctl")
	}
}

func TestCommandCache_UnknownSubcommandErrors(t *testing.T) {
	cliParams := settings.NewCliParams()
	ioStreams, _, _ := terminal.NewTestIOStreams()

	cmd := CommandCache(cliParams, ioStreams, "scafctl")
	cmd.SetArgs([]string{"bogus-xyz"})
	cmd.SilenceErrors = true
	cmd.SilenceUsage = true
	err := cmd.Execute()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "unknown command")

	cmd2 := CommandCache(cliParams, ioStreams, "scafctl")
	cmd2.SetArgs([]string{})
	cmd2.SilenceErrors = true
	cmd2.SilenceUsage = true
	assert.NoError(t, cmd2.Execute())
}

func TestCommandInfo_JSON(t *testing.T) {
	t.Parallel()
	cliParams := settings.NewCliParams()
	ioStreams, out, _ := terminal.NewTestIOStreams()
	cmd := CommandInfo(cliParams, ioStreams, "scafctl/cache")
	cmd.SetArgs([]string{"-o", "json"})

	require.NoError(t, cmd.Execute())

	var output cachelib.InfoOutput
	require.NoError(t, json.Unmarshal(out.Bytes(), &output), "output must be valid JSON InfoOutput")
	require.Len(t, output.Caches, 4, "should have 4 cache entries")
	assert.Equal(t, "HTTP Cache", output.Caches[0].Name)
	assert.Equal(t, "Build Cache", output.Caches[1].Name)
	assert.Equal(t, "Plugin Cache", output.Caches[2].Name)
	assert.Equal(t, "Fingerprint Cache", output.Caches[3].Name)
	for _, item := range output.Caches {
		assert.NotEmpty(t, item.Name, "each cache must have a name")
		assert.NotEmpty(t, item.Path, "each cache must have a path")
		assert.NotEmpty(t, item.Description, "each cache must have a description")
		assert.NotEqual(t, "Artifact Cache", item.Name)
	}
	assert.NotEmpty(t, output.TotalHuman, "totalHuman should be set")
}

func TestCommandInfo_YAML(t *testing.T) {
	t.Parallel()
	cliParams := settings.NewCliParams()
	ioStreams, out, _ := terminal.NewTestIOStreams()
	cmd := CommandInfo(cliParams, ioStreams, "scafctl/cache")
	cmd.SetArgs([]string{"-o", "yaml"})

	require.NoError(t, cmd.Execute())

	var output cachelib.InfoOutput
	require.NoError(t, yaml.Unmarshal(out.Bytes(), &output), "output must be valid YAML InfoOutput")
	assert.Len(t, output.Caches, 4, "should have 4 cache entries")
	assert.NotEmpty(t, output.TotalHuman, "totalHuman should be set")
}

func TestCommandInfo_Quiet(t *testing.T) {
	t.Parallel()
	cliParams := settings.NewCliParams()
	ioStreams, out, _ := terminal.NewTestIOStreams()
	cmd := CommandInfo(cliParams, ioStreams, "scafctl/cache")
	cmd.SetArgs([]string{"-o", "quiet"})

	require.NoError(t, cmd.Execute())
	assert.Empty(t, out.String(), "quiet mode should produce no stdout output")
}

func TestCommandInfo_DefaultFormat(t *testing.T) {
	t.Parallel()
	cliParams := settings.NewCliParams()
	ioStreams, out, _ := terminal.NewTestIOStreams()
	cmd := CommandInfo(cliParams, ioStreams, "scafctl/cache")
	cmd.SetArgs([]string{})

	require.NoError(t, cmd.Execute())
	output := out.String()
	assert.Contains(t, output, "HTTP Cache", "default output should contain cache names")
	assert.Contains(t, output, "Build Cache")
	assert.Contains(t, output, "Plugin Cache")
	assert.NotContains(t, output, "Artifact Cache")
}

func TestCommandInfo_TotalsSummaryOnStderr(t *testing.T) {
	t.Parallel()
	cliParams := settings.NewCliParams()
	ioStreams, _, errBuf := terminal.NewTestIOStreams()
	w := writer.New(ioStreams, cliParams)
	ctx := writer.WithWriter(t.Context(), w)

	cmd := CommandInfo(cliParams, ioStreams, "scafctl/cache")
	cmd.SetContext(ctx)
	cmd.SetArgs([]string{})

	require.NoError(t, cmd.Execute())
	stderr := errBuf.String()
	assert.Contains(t, stderr, "Total:", "stderr should contain totals summary")
	assert.Contains(t, stderr, "files)", "stderr should contain file count")
}

func TestCommandInfo_NoTotalsForStructuredFormats(t *testing.T) {
	t.Parallel()
	for _, format := range []string{"json", "yaml", "csv"} {
		t.Run(format, func(t *testing.T) {
			t.Parallel()
			cliParams := settings.NewCliParams()
			ioStreams, _, errBuf := terminal.NewTestIOStreams()
			w := writer.New(ioStreams, cliParams)
			ctx := writer.WithWriter(t.Context(), w)

			cmd := CommandInfo(cliParams, ioStreams, "scafctl/cache")
			cmd.SetContext(ctx)
			cmd.SetArgs([]string{"-o", format})

			require.NoError(t, cmd.Execute())
			assert.NotContains(t, errBuf.String(), "Total:", "structured format %q should not print totals on stderr", format)
		})
	}
}

func TestCommandInfo_CSV(t *testing.T) {
	t.Parallel()
	cliParams := settings.NewCliParams()
	ioStreams, out, _ := terminal.NewTestIOStreams()
	cmd := CommandInfo(cliParams, ioStreams, "scafctl/cache")
	cmd.SetArgs([]string{"-o", "csv"})

	require.NoError(t, cmd.Execute())
	output := out.String()
	assert.NotEmpty(t, output, "CSV output should not be empty")
	assert.Contains(t, output, "HTTP Cache", "CSV output should contain cache data")
	assert.Contains(t, output, "Build Cache", "CSV output should contain all cache entries")
	assert.Contains(t, output, "Plugin Cache", "CSV output should contain all cache entries")
	assert.NotContains(t, output, "Artifact Cache")
}

func TestCommandInfo_EmbedderBinaryName(t *testing.T) {
	cacheHome := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", cacheHome)

	cliParams := settings.NewCliParams()
	cliParams.BinaryName = "mycli"
	ioStreams, out, _ := terminal.NewTestIOStreams()
	cmd := CommandInfo(cliParams, ioStreams, "mycli/cache")
	cmd.SetArgs([]string{"-o", "json"})

	require.NoError(t, cmd.Execute())

	var output cachelib.InfoOutput
	require.NoError(t, json.Unmarshal(out.Bytes(), &output))
	require.Len(t, output.Caches, 4)
	for _, item := range output.Caches {
		parts := strings.Split(item.Path, string(filepath.Separator))
		assert.Contains(t, parts, "mycli")
		assert.NotContains(t, parts, settings.CliBinaryName)
	}
}

func TestCacheInfoDisplaySchema_IsValidJSON(t *testing.T) {
	t.Parallel()
	assert.True(t, json.Valid(cacheInfoSchemaJSON), "cache_info_schema.json must be valid JSON")
}

func TestCacheInfoDisplaySchema_ParsesWithDisplay(t *testing.T) {
	t.Parallel()
	hints, ds, err := tui.ParseSchemaWithDisplay(cacheInfoSchemaJSON)
	require.NoError(t, err, "cache_info_schema.json must parse without error")
	assert.NotNil(t, hints, "should produce column hints")
	assert.NotNil(t, ds, "should produce display schema")
	assert.Equal(t, "name", ds.List.TitleField, "list titleField should be name")
}
