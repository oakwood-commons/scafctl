// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package newcmd

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCommandNew(t *testing.T) {
	cliParams := settings.NewCliParams()
	ioStreams, _, _ := terminal.NewTestIOStreams()

	cmd := CommandNew(cliParams, ioStreams, "scafctl")

	require.NotNil(t, cmd)
	assert.Equal(t, "new", cmd.Use)
	assert.NotEmpty(t, cmd.Short)
	assert.NotEmpty(t, cmd.Long)
	assert.True(t, cmd.SilenceUsage)

	subCmds := cmd.Commands()
	require.Len(t, subCmds, 1, "should have 1 subcommand: solution")

	names := make([]string, len(subCmds))
	for i, c := range subCmds {
		names[i] = c.Name()
	}
	assert.Contains(t, names, "solution")
}

func TestCommandNew_HasHelpOnlyRunE(t *testing.T) {
	cliParams := settings.NewCliParams()
	ioStreams, _, _ := terminal.NewTestIOStreams()

	cmd := CommandNew(cliParams, ioStreams, "scafctl")
	assert.NotNil(t, cmd.RunE, "parent new command needs a help-only RunE so NoArgs rejects unknown subcommands")
	assert.NotNil(t, cmd.Args, "parent new command must reject unknown subcommands via Args")
}

func TestCommandSolution(t *testing.T) {
	cliParams := settings.NewCliParams()
	ioStreams, _, _ := terminal.NewTestIOStreams()

	cmd := CommandSolution(cliParams, ioStreams, "scafctl/new")

	require.NotNil(t, cmd)
	assert.Equal(t, "solution [name]", cmd.Use)
	assert.Equal(t, []string{"sol", "s", "solutions"}, cmd.Aliases)
	assert.NotEmpty(t, cmd.Short)
	assert.NotNil(t, cmd.RunE)
}

func TestCommandSolution_EmbedderBinaryName(t *testing.T) {
	cliParams := settings.NewCliParams()
	cliParams.BinaryName = "mycli"
	ioStreams, _, _ := terminal.NewTestIOStreams()

	cmd := CommandSolution(cliParams, ioStreams, "mycli/new")

	assert.Contains(t, cmd.Long, "mycli new solution")
	assert.NotContains(t, cmd.Long, "scafctl new solution")

	fromExampleFlag := cmd.Flags().Lookup("from-example")
	require.NotNil(t, fromExampleFlag)
	assert.Contains(t, fromExampleFlag.Usage, "mycli get examples")
	assert.NotContains(t, fromExampleFlag.Usage, "scafctl get examples")
}

func TestCommandSolution_Flags(t *testing.T) {
	cliParams := settings.NewCliParams()
	ioStreams, _, _ := terminal.NewTestIOStreams()

	cmd := CommandSolution(cliParams, ioStreams, "scafctl/new")

	tests := []struct {
		name     string
		flagName string
		defVal   string
	}{
		{"name flag", "name", ""},
		{"description flag", "description", ""},
		{"version flag", "version", ""},
		{"features flag", "features", ""},
		{"providers flag", "providers", ""},
		{"from-example flag", "from-example", ""},
		{"output-file flag", "output-file", ""},
		{"output format flag", "output", "auto"},
		{"interactive flag", "interactive", "false"},
		{"expression flag", "expression", ""},
		{"where flag", "where", ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := cmd.Flags().Lookup(tt.flagName)
			require.NotNil(t, f, "flag %q should exist", tt.flagName)
			assert.Equal(t, tt.defVal, f.DefValue, "flag %q default value", tt.flagName)
		})
	}
}

func TestCommandSolution_RequiredFlags(t *testing.T) {
	cliParams := settings.NewCliParams()
	ioStreams, _, _ := terminal.NewTestIOStreams()

	cmd := CommandSolution(cliParams, ioStreams, "scafctl/new")
	cmd.SetArgs([]string{})

	err := cmd.Execute()
	assert.Error(t, err, "should fail without required --description flag")
}

func TestCommandSolution_Shorthands(t *testing.T) {
	cliParams := settings.NewCliParams()
	ioStreams, _, _ := terminal.NewTestIOStreams()

	cmd := CommandSolution(cliParams, ioStreams, "scafctl/new")

	shorthands := map[string]string{
		"n": "name",
		"d": "description",
		"o": "output",
		"i": "interactive",
		"e": "expression",
		"w": "where",
	}

	for short, full := range shorthands {
		f := cmd.Flags().ShorthandLookup(short)
		require.NotNil(t, f, "shorthand -%s should exist", short)
		assert.Equal(t, full, f.Name, "shorthand -%s should map to --%s", short, full)
	}
}

func TestCommandSolution_Execution(t *testing.T) {
	t.Parallel()

	t.Run("positional name and -d shorthand", func(t *testing.T) {
		t.Parallel()
		cliParams := settings.NewCliParams()
		ioStreams, out, _ := terminal.NewTestIOStreams()

		cmd := CommandSolution(cliParams, ioStreams, "scafctl/new")
		cmd.SetArgs([]string{"my-deploy", "-d", "Deploy to Kubernetes"})

		require.NoError(t, cmd.Execute())
		assert.Contains(t, out.String(), "name: my-deploy")
		assert.Contains(t, out.String(), "Deploy to Kubernetes")
	})

	t.Run("flag -n and -d shorthand", func(t *testing.T) {
		t.Parallel()
		cliParams := settings.NewCliParams()
		ioStreams, out, _ := terminal.NewTestIOStreams()

		cmd := CommandSolution(cliParams, ioStreams, "scafctl/new")
		cmd.SetArgs([]string{"-n", "my-deploy", "-d", "Deploy to Kubernetes"})

		require.NoError(t, cmd.Execute())
		assert.Contains(t, out.String(), "name: my-deploy")
	})

	t.Run("matching positional and --name succeeds", func(t *testing.T) {
		t.Parallel()
		cliParams := settings.NewCliParams()
		ioStreams, out, _ := terminal.NewTestIOStreams()

		cmd := CommandSolution(cliParams, ioStreams, "scafctl/new")
		cmd.SetArgs([]string{"my-deploy", "-n", "my-deploy", "-d", "Deploy"})

		require.NoError(t, cmd.Execute())
		assert.Contains(t, out.String(), "name: my-deploy")
	})

	t.Run("missing both positional name and --name returns InvalidInput", func(t *testing.T) {
		t.Parallel()
		cliParams := settings.NewCliParams()
		ioStreams, _, errBuf := terminal.NewTestIOStreams()

		cmd := CommandSolution(cliParams, ioStreams, "scafctl/new")
		cmd.SetArgs([]string{"-d", "Deploy"})

		err := cmd.Execute()
		require.Error(t, err)
		assert.Equal(t, exitcode.InvalidInput, exitcode.GetCode(err))
		assert.Contains(t, errBuf.String(), "solution name is required")
	})

	t.Run("conflicting positional name and --name returns InvalidInput", func(t *testing.T) {
		t.Parallel()
		cliParams := settings.NewCliParams()
		ioStreams, _, errBuf := terminal.NewTestIOStreams()

		cmd := CommandSolution(cliParams, ioStreams, "scafctl/new")
		cmd.SetArgs([]string{"pos-app", "-n", "flag-app", "-d", "Deploy"})

		err := cmd.Execute()
		require.Error(t, err)
		assert.Equal(t, exitcode.InvalidInput, exitcode.GetCode(err))
		assert.Contains(t, errBuf.String(), "conflicting solution names")
	})

	t.Run("writes to --output-file", func(t *testing.T) {
		t.Parallel()
		cliParams := settings.NewCliParams()
		ioStreams, out, _ := terminal.NewTestIOStreams()
		outFile := filepath.Join(t.TempDir(), "solution.yaml")

		cmd := CommandSolution(cliParams, ioStreams, "scafctl/new")
		cmd.SetArgs([]string{"file-app", "-d", "Written to disk", "--output-file", outFile})

		require.NoError(t, cmd.Execute())
		got := out.String()
		assert.Contains(t, got, "Solution written to")
		assert.NotContains(t, got, outFile+"\n\n\n", "must not double trailing newlines before Next steps")
		assert.Contains(t, got, "\n\n")
		assert.Contains(t, got, "Next steps:\n")
		data, err := os.ReadFile(outFile)
		require.NoError(t, err)
		assert.Contains(t, string(data), "name: file-app")
	})

	t.Run("solutions alias resolves to solution subcommand", func(t *testing.T) {
		t.Parallel()
		cliParams := settings.NewCliParams()
		ioStreams, out, _ := terminal.NewTestIOStreams()

		parent := CommandNew(cliParams, ioStreams, "scafctl")
		parent.SetArgs([]string{"solutions", "alias-app", "-d", "Via plural alias"})

		require.NoError(t, parent.Execute())
		assert.Contains(t, out.String(), "name: alias-app")
	})

	t.Run("-o json emits structured scaffold envelope", func(t *testing.T) {
		t.Parallel()
		cliParams := settings.NewCliParams()
		ioStreams, out, _ := terminal.NewTestIOStreams()

		cmd := CommandSolution(cliParams, ioStreams, "scafctl/new")
		cmd.SetArgs([]string{"json-app", "-d", "Structured output", "-o", "json"})

		require.NoError(t, cmd.Execute())
		var got SolutionScaffoldOutput
		require.NoError(t, json.Unmarshal(out.Bytes(), &got))
		assert.Equal(t, "json-app", got.Name)
		assert.Equal(t, "./json-app.yaml", got.Filename)
		assert.Contains(t, got.YAML, "name: json-app")
	})

	t.Run("--output-file with -o json writes file and keeps stdout pure JSON", func(t *testing.T) {
		t.Parallel()
		cliParams := settings.NewCliParams()
		ioStreams, out, _ := terminal.NewTestIOStreams()
		outFile := filepath.Join(t.TempDir(), "scaffold.yaml")

		cmd := CommandSolution(cliParams, ioStreams, "scafctl/new")
		cmd.SetArgs([]string{"combo-app", "-d", "Combo", "--output-file", outFile, "-o", "json"})

		require.NoError(t, cmd.Execute())
		var got SolutionScaffoldOutput
		require.NoError(t, json.Unmarshal(out.Bytes(), &got))
		assert.Equal(t, outFile, got.OutputFile)

		raw, err := os.ReadFile(outFile)
		require.NoError(t, err)
		assert.Contains(t, string(raw), "name: combo-app")
	})

	t.Run("-e _.filename and -o quiet", func(t *testing.T) {
		t.Parallel()
		cliParams := settings.NewCliParams()
		ioStreams, out, _ := terminal.NewTestIOStreams()

		cmd := CommandSolution(cliParams, ioStreams, "scafctl/new")
		cmd.SetArgs([]string{"expr-app", "-d", "Expr", "-e", "_.filename"})
		require.NoError(t, cmd.Execute())
		assert.Equal(t, "./expr-app.yaml", strings.TrimSpace(out.String()))

		out.Reset()
		cmdQuiet := CommandSolution(cliParams, ioStreams, "scafctl/new")
		cmdQuiet.SetArgs([]string{"quiet-app", "-d", "Quiet", "-o", "quiet"})
		require.NoError(t, cmdQuiet.Execute())
		assert.Empty(t, out.String())
	})
}

func TestCommandSolution_FromExample(t *testing.T) {
	t.Parallel()

	t.Run("bootstraps starter example without name or description", func(t *testing.T) {
		t.Parallel()
		cliParams := settings.NewCliParams()
		ioStreams, out, _ := terminal.NewTestIOStreams()

		cmd := CommandSolution(cliParams, ioStreams, "scafctl/new")
		cmd.SetArgs([]string{"--from-example", "render-config"})

		require.NoError(t, cmd.Execute())
		assert.Contains(t, out.String(), "name: render-config")
		assert.Contains(t, out.String(), "# Starter Recipe: Render Typed Config")
	})

	t.Run("applies name, description, version overrides and writes output file", func(t *testing.T) {
		t.Parallel()
		cliParams := settings.NewCliParams()
		ioStreams, out, _ := terminal.NewTestIOStreams()
		outFile := filepath.Join(t.TempDir(), "custom-render.yaml")

		cmd := CommandSolution(cliParams, ioStreams, "scafctl/new")
		cmd.SetArgs([]string{
			"custom-render",
			"--from-example", "render-config",
			"-d", "Custom config generator",
			"--version", "2.0.0",
			"--output-file", outFile,
			"-o", "json",
		})

		require.NoError(t, cmd.Execute())
		var got SolutionScaffoldOutput
		require.NoError(t, json.Unmarshal(out.Bytes(), &got))
		assert.Equal(t, "custom-render", got.Name)
		assert.Equal(t, "./custom-render.yaml", got.Filename)
		assert.Equal(t, outFile, got.OutputFile)
		assert.Contains(t, got.Features, "parameters")
		assert.Contains(t, got.Features, "actions")
		assert.Contains(t, strings.Join(got.NextSteps, "\n"), outFile)

		data, err := os.ReadFile(outFile)
		require.NoError(t, err)
		assert.Contains(t, string(data), "name: custom-render")
		assert.Contains(t, string(data), "description: Custom config generator")
		assert.Contains(t, string(data), `version: "2.0.0"`)
	})

	t.Run("embedder binary name flows into nextSteps and not-found hint", func(t *testing.T) {
		t.Parallel()
		cliParams := settings.NewCliParams()
		cliParams.BinaryName = "mycli"

		ioStreams, out, _ := terminal.NewTestIOStreams()
		cmd := CommandSolution(cliParams, ioStreams, "mycli/new")
		cmd.SetArgs([]string{"--from-example", "parallel-repo-checks", "-o", "json"})
		require.NoError(t, cmd.Execute())

		var got SolutionScaffoldOutput
		require.NoError(t, json.Unmarshal(out.Bytes(), &got))
		assert.Equal(t, "./actions.yaml", got.Filename)
		require.NotEmpty(t, got.NextSteps)
		assert.Contains(t, strings.Join(got.NextSteps, "\n"), "mycli run action")
		assert.NotContains(t, strings.Join(got.NextSteps, "\n"), "scafctl")

		ioStreamsErr, _, errOut := terminal.NewTestIOStreams()
		cmdErr := CommandSolution(cliParams, ioStreamsErr, "mycli/new")
		cmdErr.SetArgs([]string{"--from-example", "does-not-exist-xyz"})
		err := cmdErr.Execute()
		require.Error(t, err)
		assert.Equal(t, exitcode.FileNotFound, exitcode.GetCode(err))
		assert.Contains(t, errOut.String(), "Run 'mycli get examples' to list available examples.")
		assert.NotContains(t, errOut.String(), "scafctl")

		// Mounted subtree CommandPrefix flows into --from-example flag usage, hints, and nextSteps.
		mountedParams := settings.NewCliParams()
		mountedParams.BinaryName = "acme"
		mountedParams.CommandPrefix = []string{"platform"}
		ioMounted, outMounted, _ := terminal.NewTestIOStreams()
		cmdMounted := CommandSolution(mountedParams, ioMounted, "acme/platform/new")
		assert.Contains(t, cmdMounted.Flags().Lookup("from-example").Usage, "acme platform get examples")
		cmdMounted.SetArgs([]string{"--from-example", "render-config", "-o", "json"})
		require.NoError(t, cmdMounted.Execute())
		var mountedGot SolutionScaffoldOutput
		require.NoError(t, json.Unmarshal(outMounted.Bytes(), &mountedGot))
		assert.Contains(t, strings.Join(mountedGot.NextSteps, "\n"), "acme platform validate -f ./render-config.yaml")

		ioMountedErr, _, errMountedBuf := terminal.NewTestIOStreams()
		cmdMountedNotFound := CommandSolution(mountedParams, ioMountedErr, "acme/platform/new")
		cmdMountedNotFound.SetArgs([]string{"--from-example", "   "})
		err = cmdMountedNotFound.Execute()
		require.Error(t, err)
		assert.Equal(t, exitcode.FileNotFound, exitcode.GetCode(err))
		assert.Contains(t, errMountedBuf.String(), "Run 'acme platform get examples' to list available examples.")
	})

	t.Run("rejects conflicting flags and invalid examples", func(t *testing.T) {
		t.Parallel()

		cases := []struct {
			name            string
			args            []string
			withTempOutFile bool
			wantCode        int
			wantErr         string
		}{
			{
				name:     "conflicts with --features",
				args:     []string{"--from-example", "render-config", "--features", "resolvers"},
				wantCode: exitcode.InvalidInput,
				wantErr:  "cannot be combined with --features",
			},
			{
				name:     "conflicts with --providers",
				args:     []string{"--from-example", "render-config", "--providers", "exec"},
				wantCode: exitcode.InvalidInput,
				wantErr:  "cannot be combined with --providers",
			},
			{
				name:     "conflicts with -i",
				args:     []string{"--from-example", "render-config", "-i"},
				wantCode: exitcode.InvalidInput,
				wantErr:  "cannot be combined with -i/--interactive",
			},
			{
				name:     "ambiguous example query",
				args:     []string{"--from-example", "hello-world"},
				wantCode: exitcode.InvalidInput,
				wantErr:  "ambiguous example query",
			},
			{
				name:     "path traversal rejected",
				args:     []string{"--from-example", "../../etc/passwd"},
				wantCode: exitcode.InvalidInput,
				wantErr:  "must not contain '..'",
			},
			{
				name:     "non-solution example rejected",
				args:     []string{"--from-example", "catalog/native-auth.yaml"},
				wantCode: exitcode.InvalidInput,
				wantErr:  "not a Solution document",
			},
			{
				name:     "multi-file example rejected",
				args:     []string{"--from-example", "compose-demo"},
				wantCode: exitcode.InvalidInput,
				wantErr:  "requires companion files",
			},
			{
				name:            "multi-file category-level template-render rejected without writing output file",
				args:            []string{"--from-example", "template-render"},
				withTempOutFile: true,
				wantCode:        exitcode.InvalidInput,
				wantErr:         "requires companion files",
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				cliParams := settings.NewCliParams()
				ioStreams, _, errOut := terminal.NewTestIOStreams()
				cmd := CommandSolution(cliParams, ioStreams, "scafctl/new")
				args := append([]string(nil), tc.args...)
				var outFile string
				if tc.withTempOutFile {
					outFile = filepath.Join(t.TempDir(), "local.yaml")
					args = append(args, "--output-file", outFile)
				}
				cmd.SetArgs(args)

				err := cmd.Execute()
				require.Error(t, err)
				assert.Equal(t, tc.wantCode, exitcode.GetCode(err))
				assert.Contains(t, errOut.String(), tc.wantErr)
				if outFile != "" {
					assert.NoFileExists(t, outFile)
				}
			})
		}
	})
}

func BenchmarkCommandNew(b *testing.B) {
	cliParams := settings.NewCliParams()
	ioStreams, _, _ := terminal.NewTestIOStreams()

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		CommandNew(cliParams, ioStreams, "scafctl")
	}
}

func BenchmarkCommandSolution(b *testing.B) {
	cliParams := settings.NewCliParams()
	ioStreams, _, _ := terminal.NewTestIOStreams()

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		CommandSolution(cliParams, ioStreams, "scafctl/new")
	}
}

// TestCommandNew_UnknownSubcommandErrors verifies that an unknown subcommand
// errors (non-zero) while a bare invocation shows help and exits 0.
func TestCommandNew_UnknownSubcommandErrors(t *testing.T) {
	cliParams := settings.NewCliParams()
	ioStreams, _, _ := terminal.NewTestIOStreams()

	cmd := CommandNew(cliParams, ioStreams, "scafctl")
	cmd.SetArgs([]string{"bogus-xyz"})
	cmd.SilenceErrors = true
	cmd.SilenceUsage = true
	err := cmd.Execute()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "unknown command")

	cmd2 := CommandNew(cliParams, ioStreams, "scafctl")
	cmd2.SetArgs([]string{})
	cmd2.SilenceErrors = true
	cmd2.SilenceUsage = true
	assert.NoError(t, cmd2.Execute())
}
