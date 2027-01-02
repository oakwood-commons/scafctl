// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package render

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/logger"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/solution/load"
	"github.com/oakwood-commons/scafctl/pkg/solution/source"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/kvx"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	zkeyring "github.com/zalando/go-keyring"
)

func TestCommandSolution(t *testing.T) {
	tests := []struct {
		name     string
		validate func(t *testing.T)
	}{
		{
			name: "creates_command_with_correct_usage",
			validate: func(t *testing.T) {
				ioStreams, _, _ := terminal.NewTestIOStreams()
				cliParams := &settings.Run{}
				cmd := CommandSolution(cliParams, ioStreams, "render")

				assert.Equal(t, "solution [name[@version]]", cmd.Use)
				assert.Contains(t, cmd.Aliases, "sol")
				assert.Contains(t, cmd.Aliases, "s")
				assert.Contains(t, cmd.Aliases, "solutions")
				assert.Contains(t, cmd.Short, "Render a solution")
			},
		},
		{
			name: "has_file_flag",
			validate: func(t *testing.T) {
				ioStreams, _, _ := terminal.NewTestIOStreams()
				cliParams := &settings.Run{}
				cmd := CommandSolution(cliParams, ioStreams, "render")

				flag := cmd.Flags().Lookup("file")
				require.NotNil(t, flag)
				assert.Equal(t, "f", flag.Shorthand)
			},
		},
		{
			name: "has_output_flag",
			validate: func(t *testing.T) {
				ioStreams, _, _ := terminal.NewTestIOStreams()
				cliParams := &settings.Run{}
				cmd := CommandSolution(cliParams, ioStreams, "render")

				flag := cmd.Flags().Lookup("output")
				require.NotNil(t, flag)
				assert.Equal(t, "o", flag.Shorthand)
				assert.Equal(t, "json", flag.DefValue)
			},
		},
		{
			name: "has_action_graph_flag",
			validate: func(t *testing.T) {
				ioStreams, _, _ := terminal.NewTestIOStreams()
				cliParams := &settings.Run{}
				cmd := CommandSolution(cliParams, ioStreams, "render")

				flag := cmd.Flags().Lookup("action-graph")
				require.NotNil(t, flag)
				assert.Equal(t, "false", flag.DefValue)
			},
		},
		{
			name: "has_graph_format_flag",
			validate: func(t *testing.T) {
				ioStreams, _, _ := terminal.NewTestIOStreams()
				cliParams := &settings.Run{}
				cmd := CommandSolution(cliParams, ioStreams, "render")

				flag := cmd.Flags().Lookup("graph-format")
				require.NotNil(t, flag)
				assert.Equal(t, "ascii", flag.DefValue)
			},
		},
		{
			name: "has_snapshot_flag",
			validate: func(t *testing.T) {
				ioStreams, _, _ := terminal.NewTestIOStreams()
				cliParams := &settings.Run{}
				cmd := CommandSolution(cliParams, ioStreams, "render")

				flag := cmd.Flags().Lookup("snapshot")
				require.NotNil(t, flag)
				assert.Equal(t, "false", flag.DefValue)
			},
		},
		{
			name: "has_resolver_flag",
			validate: func(t *testing.T) {
				ioStreams, _, _ := terminal.NewTestIOStreams()
				cliParams := &settings.Run{}
				cmd := CommandSolution(cliParams, ioStreams, "render")

				flag := cmd.Flags().Lookup("resolver")
				require.NotNil(t, flag)
				assert.Equal(t, "r", flag.Shorthand)
			},
		},
		{
			name: "has_compact_flag",
			validate: func(t *testing.T) {
				ioStreams, _, _ := terminal.NewTestIOStreams()
				cliParams := &settings.Run{}
				cmd := CommandSolution(cliParams, ioStreams, "render")

				flag := cmd.Flags().Lookup("compact")
				require.NotNil(t, flag)
			},
		},
		{
			name: "has_redact_flag",
			validate: func(t *testing.T) {
				ioStreams, _, _ := terminal.NewTestIOStreams()
				cliParams := &settings.Run{}
				cmd := CommandSolution(cliParams, ioStreams, "render")

				flag := cmd.Flags().Lookup("redact")
				require.NotNil(t, flag)
			},
		},
		{
			name: "has_no_state_flag",
			validate: func(t *testing.T) {
				ioStreams, _, _ := terminal.NewTestIOStreams()
				cliParams := &settings.Run{}
				cmd := CommandSolution(cliParams, ioStreams, "render")

				flag := cmd.Flags().Lookup("no-state")
				require.NotNil(t, flag)
				assert.Equal(t, "false", flag.DefValue)
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, tc.validate)
	}
}

// mockLoader implements load.Loader for testing. It records the
// classification it was asked to load.
type mockLoader struct {
	sol *solution.Solution
	err error
	got source.Classification
}

var _ load.Loader = (*mockLoader)(nil)

func (m *mockLoader) Load(_ context.Context, c source.Classification) (*load.MaterializedSolution, error) {
	m.got = c
	if m.err != nil {
		return nil, m.err
	}
	return &load.MaterializedSolution{Solution: m.sol, Source: c}, nil
}

// nopCloser wraps an io.Reader to add a Close method for io.ReadCloser
type nopCloser struct {
	io.Reader
}

func (nopCloser) Close() error { return nil }

func TestSolutionOptions_loadSolution(t *testing.T) {
	tests := []struct {
		name        string
		options     *SolutionOptions
		wantErr     bool
		errContains string
		checkResult func(t *testing.T, sol *solution.Solution)
	}{
		{
			name: "loads_solution_from_loader",
			options: func() *SolutionOptions {
				ioStreams, _, _ := terminal.NewTestIOStreams()
				return &SolutionOptions{
					IOStreams: ioStreams,
					File:      "test.yaml",
					loader: &mockLoader{
						sol: &solution.Solution{
							Metadata: solution.Metadata{
								Name: "test-solution",
							},
						},
					},
				}
			}(),
			wantErr: false,
			checkResult: func(t *testing.T, sol *solution.Solution) {
				assert.Equal(t, "test-solution", sol.Metadata.Name)
			},
		},
		{
			name: "returns_error_when_loader_fails",
			options: func() *SolutionOptions {
				ioStreams, _, _ := terminal.NewTestIOStreams()
				return &SolutionOptions{
					IOStreams: ioStreams,
					File:      "nonexistent.yaml",
					loader: &mockLoader{
						err: fmt.Errorf("file not found"),
					},
				}
			}(),
			wantErr:     true,
			errContains: "file not found",
		},
		{
			name: "reads_from_stdin",
			options: func() *SolutionOptions {
				stdin := bytes.NewBufferString(`apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: stdin-solution
  version: 1.0.0
spec: {}
`)
				ioStreams := &terminal.IOStreams{
					In:     nopCloser{stdin},
					Out:    &bytes.Buffer{},
					ErrOut: &bytes.Buffer{},
				}
				return &SolutionOptions{
					IOStreams: ioStreams,
					File:      "-",
				}
			}(),
			wantErr: false,
			checkResult: func(t *testing.T, sol *solution.Solution) {
				assert.Equal(t, "stdin-solution", sol.Metadata.Name)
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			sol, err := tc.options.loadSolution(context.Background())

			if tc.wantErr {
				require.Error(t, err)
				if tc.errContains != "" {
					assert.Contains(t, err.Error(), tc.errContains)
				}
			} else {
				require.NoError(t, err)
				if tc.checkResult != nil {
					tc.checkResult(t, sol)
				}
			}
		})
	}
}

func TestSolutionOptions_writeOutput(t *testing.T) {
	t.Run("writes_to_stdout_when_no_file_specified", func(t *testing.T) {
		var outBuf bytes.Buffer
		ioStreams := &terminal.IOStreams{
			Out: &outBuf,
		}
		options := &SolutionOptions{
			IOStreams: ioStreams,
		}
		cliParams := &settings.Run{}
		w := writer.New(ioStreams, cliParams)
		ctx := writer.WithWriter(context.Background(), w)

		err := options.writeOutput(ctx, []byte("test output"))
		require.NoError(t, err)
		assert.Equal(t, "test output\n", outBuf.String())
	})
}

func TestSolutionOptions_writeToFile(t *testing.T) {
	t.Run("appends_json_extension_when_missing", func(t *testing.T) {
		dir := t.TempDir()
		options := &SolutionOptions{
			OutputFile: dir + "/output",
			Output:     "json",
		}

		err := options.writeToFile([]byte(`{"test": true}`))
		require.NoError(t, err)
		assert.Equal(t, dir+"/output.json", options.OutputFile)
	})

	t.Run("appends_yaml_extension_when_missing", func(t *testing.T) {
		dir := t.TempDir()
		options := &SolutionOptions{
			OutputFile: dir + "/output",
			Output:     "yaml",
		}

		err := options.writeToFile([]byte("test: true"))
		require.NoError(t, err)
		assert.Equal(t, dir+"/output.yaml", options.OutputFile)
	})

	t.Run("preserves_existing_extension", func(t *testing.T) {
		dir := t.TempDir()
		options := &SolutionOptions{
			OutputFile: dir + "/output.txt",
			Output:     "json",
		}

		err := options.writeToFile([]byte(`{"test": true}`))
		require.NoError(t, err)
		assert.Equal(t, dir+"/output.txt", options.OutputFile)
	})
}

func TestSolutionOptions_exitWithCode(t *testing.T) {
	t.Run("returns_original_error", func(t *testing.T) {
		var outBuf, errBuf bytes.Buffer
		options := &SolutionOptions{
			IOStreams: &terminal.IOStreams{
				Out:    &outBuf,
				ErrOut: &errBuf,
			},
			CliParams: &settings.Run{},
		}

		originalErr := fmt.Errorf("test error")
		err := options.exitWithCode(originalErr, exitcode.ValidationFailed)

		// Error should wrap the original error
		assert.True(t, errors.Is(err, originalErr))
		// Exit code should be extracted correctly
		assert.Equal(t, exitcode.ValidationFailed, exitcode.GetCode(err))
	})
}

func TestWriteSolutionErr(t *testing.T) {
	t.Run("formats error and hints to stderr via writer", func(t *testing.T) {
		var outBuf, errBuf bytes.Buffer
		ioStreams := &terminal.IOStreams{
			Out:    &outBuf,
			ErrOut: &errBuf,
		}
		cliParams := &settings.Run{NoColor: true}
		w := writer.New(ioStreams, cliParams, writer.WithErrorFormatter(func(err error, _ string, _ bool) writer.FormattedError {
			return writer.FormattedError{
				Message: "formatted: " + err.Error(),
				Hints:   []string{"pass -f ./solution.yaml"},
			}
		}))
		options := &SolutionOptions{
			IOStreams: ioStreams,
			CliParams: cliParams,
			writer:    w,
		}

		writeSolutionErr(options, fmt.Errorf("test error message"))
		assert.Empty(t, outBuf.String())
		assert.Equal(t, "[fail] formatted: test error message\n  Hint: pass -f ./solution.yaml\n", errBuf.String())
	})

	t.Run("honors ExitOnError and nil guards", func(t *testing.T) {
		writeSolutionErr(nil, fmt.Errorf("ignored"))

		var exitCode int
		var errBuf bytes.Buffer
		ioStreams := &terminal.IOStreams{Out: &bytes.Buffer{}, ErrOut: &errBuf}
		cliParams := &settings.Run{NoColor: true, ExitOnError: true}
		options := &SolutionOptions{
			IOStreams: ioStreams,
			CliParams: cliParams,
			writer:    writer.New(ioStreams, cliParams, writer.WithExitFunc(func(code int) { exitCode = code })),
		}

		writeSolutionErr(options, nil)
		assert.Empty(t, errBuf.String())

		writeSolutionErr(options, fmt.Errorf("fatal render failure"))
		assert.Equal(t, 1, exitCode)
		assert.Contains(t, errBuf.String(), "fatal render failure")
	})
}

func TestValidOutputTypes(t *testing.T) {
	assert.Contains(t, ValidOutputTypes, "json")
	assert.Contains(t, ValidOutputTypes, "yaml")
	assert.Contains(t, ValidOutputTypes, "graph")
	assert.Contains(t, ValidOutputTypes, "test")
	assert.Len(t, ValidOutputTypes, 4)
}

func TestExitCodes(t *testing.T) {
	assert.Equal(t, 2, exitcode.ValidationFailed)
	assert.Equal(t, 3, exitcode.InvalidInput)
	assert.Equal(t, 4, exitcode.FileNotFound)
	assert.Equal(t, 5, exitcode.RenderFailed)
}

func TestSolutionOptions_TimeoutDefaults(t *testing.T) {
	ioStreams, _, _ := terminal.NewTestIOStreams()
	cliParams := &settings.Run{}
	cmd := CommandSolution(cliParams, ioStreams, "render")

	// Get resolver-timeout flag
	resolverTimeout := cmd.Flags().Lookup("resolver-timeout")
	require.NotNil(t, resolverTimeout)
	assert.Equal(t, "30s", resolverTimeout.DefValue)

	// Get phase-timeout flag
	phaseTimeout := cmd.Flags().Lookup("phase-timeout")
	require.NotNil(t, phaseTimeout)
	assert.Equal(t, "5m0s", phaseTimeout.DefValue)
}

// TestSolutionOptions_ModeValidation exercises the three validation error paths
// in the RunE callback: mutual exclusion, snapshot-file requirement, and
// --output incompatibility with --action-graph.
func TestSolutionOptions_ModeValidation(t *testing.T) {
	// Path to a small real solution file so the command has a valid -f value.
	// The validation errors are returned before solution loading occurs.
	solutionFile := "../../../../tests/integration/solutions/actions/auto-deps/solution.yaml"
	if _, err := os.Stat(solutionFile); err != nil {
		t.Fatalf("test fixture not found at %s: %v", solutionFile, err)
	}

	tests := []struct {
		name    string
		args    []string
		wantErr string
	}{
		{
			name:    "action-graph and snapshot are mutually exclusive",
			args:    []string{"-f", solutionFile, "--action-graph", "--snapshot", "--snapshot-file=" + filepath.Join(t.TempDir(), "snap.json")},
			wantErr: "--action-graph, --snapshot, and --effective are mutually exclusive",
		},
		{
			name:    "snapshot without snapshot-file is rejected",
			args:    []string{"-f", solutionFile, "--snapshot"},
			wantErr: "--snapshot-file is required when using --snapshot",
		},
		{
			name:    "output flag incompatible with action-graph",
			args:    []string{"-f", solutionFile, "--action-graph", "--output=yaml"},
			wantErr: "--output is not applicable with --action-graph",
		},
		{
			name:    "output-file flag incompatible with action-graph",
			args:    []string{"-f", solutionFile, "--action-graph", "--output-file=out.json"},
			wantErr: "--output-file is not applicable with --action-graph",
		},
		{
			name:    "effective and snapshot are mutually exclusive",
			args:    []string{"-f", solutionFile, "--effective", "--snapshot", "--snapshot-file=" + filepath.Join(t.TempDir(), "snap.json")},
			wantErr: "--action-graph, --snapshot, and --effective are mutually exclusive",
		},
		{
			name:    "section requires effective",
			args:    []string{"-f", solutionFile, "--section", "workflow"},
			wantErr: "--section is only applicable with --effective",
		},
		{
			name:    "effective rejects output test",
			args:    []string{"-f", solutionFile, "--effective", "-o", "test"},
			wantErr: "--output test is not applicable with --effective",
		},
		{
			name:    "effective rejects output graph",
			args:    []string{"-f", solutionFile, "--effective", "-o", "graph"},
			wantErr: "--output graph is not applicable with --effective",
		},
		{
			name:    "interactive rejects snapshot",
			args:    []string{"-f", solutionFile, "--snapshot", "--snapshot-file=" + filepath.Join(t.TempDir(), "snap.json"), "-i"},
			wantErr: "--interactive is not applicable with --snapshot or --effective",
		},
		{
			name:    "interactive rejects dot graph format",
			args:    []string{"-f", solutionFile, "--action-graph", "--graph-format=dot", "-i"},
			wantErr: "--interactive is not supported with --graph-format=dot",
		},
		{
			name:    "interactive rejects explicit yaml output",
			args:    []string{"-f", solutionFile, "-o", "yaml", "-i"},
			wantErr: "--interactive requires --action-graph or -o graph",
		},
		{
			name:    "interactive action-graph requires terminal",
			args:    []string{"-f", solutionFile, "--action-graph", "-i"},
			wantErr: "interactive mode requires a terminal",
		},
		{
			name:    "output-file rejected upfront with output graph",
			args:    []string{"-f", solutionFile, "-o", "graph", "--output-file=out.txt"},
			wantErr: "--output-file is not applicable with -o graph",
		},
		{
			name:    "effective rejects invalid section",
			args:    []string{"-f", solutionFile, "--effective", "--section", "bogus"},
			wantErr: "invalid --section",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ioStreams, _, _ := terminal.NewTestIOStreams()
			cliParams := &settings.Run{}
			cmd := CommandSolution(cliParams, ioStreams, "render")
			cmd.SetArgs(tc.args)

			err := cmd.Execute()
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.wantErr)
			if tc.name == "interactive action-graph requires terminal" {
				require.ErrorIs(t, err, kvx.ErrNonInteractive)
			}
		})
	}
}

// TestCommandSolution_PositionalArgValidation covers the ValidatePositionalRef
// branches added by the -f/--file standardisation work.
func TestCommandSolution_PositionalArgValidation(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		args    []string
		wantErr string
	}{
		{
			name:    "relative path rejected",
			args:    []string{"./solution.yaml"},
			wantErr: "local file paths must use -f/--file flag",
		},
		{
			name:    "yaml extension rejected",
			args:    []string{"solution.yaml"},
			wantErr: "local file paths must use -f/--file flag",
		},
		{
			name:    "absolute path rejected",
			args:    []string{"/tmp/solution.yaml"},
			wantErr: "local file paths must use -f/--file flag",
		},
		{
			name:    "both -f and positional arg rejected",
			args:    []string{"-f", "solution.yaml", "my-catalog-app"},
			wantErr: "cannot use both -f/--file",
		},
		{
			name:    "catalog ref in -f rejected",
			args:    []string{"-f", "my-catalog-app"},
			wantErr: "mycli render solution my-catalog-app",
		},
		{
			name:    "url in -f rejected",
			args:    []string{"-f", "https://example.com/solution.yaml"},
			wantErr: "mycli render solution https://example.com/solution.yaml",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ioStreams, _, _ := terminal.NewTestIOStreams()
			cliParams := &settings.Run{BinaryName: "mycli"}
			cmd := CommandSolution(cliParams, ioStreams, "render")
			cmd.SetArgs(tc.args)

			err := cmd.Execute()
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.wantErr)
			if tc.name == "interactive action-graph requires terminal" {
				require.ErrorIs(t, err, kvx.ErrNonInteractive)
			}
		})
	}
}

func TestCommandSolution_InvalidOutputFormat(t *testing.T) {
	t.Parallel()
	solutionFile := "../../../../tests/integration/solutions/actions/auto-deps/solution.yaml"
	if _, err := os.Stat(solutionFile); err != nil {
		t.Skip("test fixture not available")
	}

	ioStreams, _, _ := terminal.NewTestIOStreams()
	cliParams := &settings.Run{}
	cmd := CommandSolution(cliParams, ioStreams, "render")
	cmd.SetArgs([]string{"-f", solutionFile, "-o", "invalid-format"})

	err := cmd.Execute()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "invalid-format")
}

const loaderTestSolution = `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: discovered
  version: 1.0.0
spec:
  resolvers:
    greeting:
      type: string
      resolve:
        with:
          - provider: static
            inputs:
              value: hello
`

// verboseRenderContext returns a context with a verbose, colorless writer
// over errBuf, a discard logger, and dir as the working directory.
func verboseRenderContext(dir string, ioStreams *terminal.IOStreams) context.Context {
	cliParams := &settings.Run{Verbose: true, NoColor: true}
	ctx := writer.WithWriter(context.Background(), writer.New(ioStreams, cliParams))
	ctx = logger.WithLogger(ctx, logger.GetNoopLogger())
	if dir != "" {
		ctx = provider.WithWorkingDirectory(ctx, dir)
	}
	return ctx
}

func TestSolutionOptions_CatalogFlag(t *testing.T) {
	t.Parallel()

	t.Run("scopes a bare name", func(t *testing.T) {
		t.Parallel()
		ml := &mockLoader{sol: effectiveTestSolution(t)}
		opts, _, ctx := newEffectiveOptions(nil, nil, "yaml", "all")
		opts.loader = ml
		opts.File = "my-app"
		opts.Catalog = "corp"

		require.NoError(t, opts.Run(ctx))
		assert.Equal(t, source.KindCatalogQualified, ml.got.Kind)
		assert.Equal(t, "corp", ml.got.Catalog)
	})

	t.Run("rejected for a local file", func(t *testing.T) {
		t.Parallel()
		opts, _, ctx := newEffectiveOptions(effectiveTestSolution(t), nil, "yaml", "all")
		opts.File = "./solution.yaml"
		opts.Catalog = "corp"

		err := opts.Run(ctx)
		require.ErrorIs(t, err, source.ErrInvalidRef)
		assert.Equal(t, exitcode.InvalidInput, exitcode.GetCode(err))
	})
}

func TestSolutionOptions_loadSolution_AutoDiscover(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	for _, name := range []string{"solution.yaml", "scafctl.yaml"} {
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(loaderTestSolution), 0o600))
	}
	ioStreams, _, errBuf := terminal.NewTestIOStreams()
	opts := &SolutionOptions{IOStreams: ioStreams, CliParams: &settings.Run{}}

	sol, err := opts.loadSolution(verboseRenderContext(dir, ioStreams))
	require.NoError(t, err)
	assert.Equal(t, "discovered", sol.Metadata.Name)
	want := filepath.Join(dir, "solution.yaml")
	assert.Equal(t, want, opts.File, "discovered path is recorded for -o test")
	assert.Contains(t, errBuf.String(), "Multiple solution files found")
	assert.Contains(t, errBuf.String(), "Using "+want)
}

func TestSolutionOptions_Run_LoadErrorCodes(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		file string
		want int
	}{
		{name: "missing file", file: filepath.Join(t.TempDir(), "missing.yaml"), want: exitcode.FileNotFound},
		{name: "invalid reference", file: "ftp://example.com/sol.yaml", want: exitcode.InvalidInput},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ioStreams, _, _ := terminal.NewTestIOStreams()
			opts := &SolutionOptions{IOStreams: ioStreams, CliParams: &settings.Run{}, File: tc.file}

			err := opts.Run(verboseRenderContext("", ioStreams))
			require.Error(t, err)
			assert.Equal(t, tc.want, exitcode.GetCode(err))
		})
	}
}

func TestSolutionOptions_prepareForExecution_Verbose(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	path := filepath.Join(dir, "solution.yaml")
	require.NoError(t, os.WriteFile(path, []byte(loaderTestSolution), 0o600))
	ioStreams, _, errBuf := terminal.NewTestIOStreams()
	opts := &SolutionOptions{IOStreams: ioStreams, CliParams: &settings.Run{}, File: path}

	_, sol, _, cleanup, err := opts.prepareForExecution(verboseRenderContext(dir, ioStreams))
	require.NoError(t, err)
	defer cleanup()
	assert.Equal(t, "discovered", sol.Metadata.Name)
	assert.Contains(t, errBuf.String(), "Loading solution from: "+path)
	assert.Contains(t, errBuf.String(), "Solution loaded: discovered (version=1.0.0")
}

func TestSolutionOptions_RenderRedactsSensitiveMaterializedInputs(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	path := filepath.Join(dir, "solution.yaml")
	solYAML := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: render-sensitive-test
  version: 1.0.0
spec:
  resolvers:
    secretPin:
      type: int
      sensitive: true
      resolve:
        with:
          - provider: static
            inputs:
              value: 9876
    secretList:
      type: array
      sensitive: true
      resolve:
        with:
          - provider: static
            inputs:
              value:
                - 9494
                - 9595
  workflow:
    actions:
      deploy:
        provider: message
        inputs:
          message:
            expr: "'deploy --pin=' + string(_.secretPin)"
      fanout:
        forEach:
          in:
            rslvr: secretList
        provider: message
        inputs:
          message:
            tkn: github
`
	require.NoError(t, os.WriteFile(path, []byte(solYAML), 0o600))
	ioStreams, outBuf, _ := terminal.NewTestIOStreams()
	cmd := CommandSolution(&settings.Run{}, ioStreams, "render")
	cmd.SetArgs([]string{"-f", path, "-o", "json"})
	cmd.SetContext(verboseRenderContext(dir, ioStreams))

	require.NoError(t, cmd.Execute())
	assert.NotContains(t, outBuf.String(), "9876")
	assert.NotContains(t, outBuf.String(), "9494")
	assert.NotContains(t, outBuf.String(), "9595")
	assert.Contains(t, outBuf.String(), "[REDACTED]")
}

func TestSolutionOptions_ActionGraphAndOutputGraph_KvxDAG(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	path := filepath.Join(dir, "solution.yaml")
	solYAML := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: action-graph-kvx
  version: 1.0.0
spec:
  workflow:
    actions:
      step1:
        provider: message
        inputs:
          message: "first"
      step2:
        provider: message
        dependsOn:
          - step1
        inputs:
          message: "second"
    finally:
      cleanup:
        provider: message
        inputs:
          message: "done"
`
	require.NoError(t, os.WriteFile(path, []byte(solYAML), 0o600))

	t.Run("action-graph default renders kvx phased DAG", func(t *testing.T) {
		t.Parallel()
		ioStreams, outBuf, _ := terminal.NewTestIOStreams()
		cmd := CommandSolution(&settings.Run{BinaryName: "mycli", NoColor: true}, ioStreams, "render")
		cmd.SetArgs([]string{"-f", path, "--action-graph"})
		cmd.SetContext(verboseRenderContext(dir, ioStreams))

		require.NoError(t, cmd.Execute())
		out := outBuf.String()
		assert.Contains(t, out, "Action Phase 1")
		assert.Contains(t, out, "Action Phase 2")
		assert.Contains(t, out, "Finally")
		assert.Contains(t, out, "step1")
		assert.Contains(t, out, "step2")
		assert.Contains(t, out, "cleanup")
		assert.Contains(t, out, "dependsOn: step1")
	})

	t.Run("output graph renders kvx phased DAG", func(t *testing.T) {
		t.Parallel()
		ioStreams, outBuf, _ := terminal.NewTestIOStreams()
		cmd := CommandSolution(&settings.Run{BinaryName: "mycli", NoColor: true}, ioStreams, "render")
		cmd.SetArgs([]string{"-f", path, "-o", "graph"})
		cmd.SetContext(verboseRenderContext(dir, ioStreams))

		require.NoError(t, cmd.Execute())
		out := outBuf.String()
		assert.Contains(t, out, "Action Phase 1")
		assert.Contains(t, out, "Finally")
		assert.Contains(t, out, "step1")
		assert.Contains(t, out, "step2")
		assert.Contains(t, out, "cleanup")
	})

	t.Run("action-graph dot format preserved for pipelines", func(t *testing.T) {
		t.Parallel()
		ioStreams, outBuf, _ := terminal.NewTestIOStreams()
		cmd := CommandSolution(&settings.Run{BinaryName: "mycli", NoColor: true}, ioStreams, "render")
		cmd.SetArgs([]string{"-f", path, "--action-graph", "--graph-format=dot"})
		cmd.SetContext(verboseRenderContext(dir, ioStreams))

		require.NoError(t, cmd.Execute())
		assert.Contains(t, outBuf.String(), "digraph Actions")
	})

	t.Run("rejects sensitive resolver in defaultOutputDir", func(t *testing.T) {
		t.Parallel()
		sensDir := t.TempDir()
		sensSolPath := filepath.Join(sensDir, "solution.yaml")
		require.NoError(t, os.WriteFile(sensSolPath, []byte(`apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: render-sens-outdir
  version: 1.0.0
spec:
  resolvers:
    secretFolder:
      sensitive: true
      resolve:
        with:
          - provider: static
            inputs:
              value: secret-folder
  workflow:
    defaultOutputDir:
      rslvr: secretFolder
    actions:
      say:
        provider: message
        inputs:
          message: hi
`), 0o600))

		for _, args := range [][]string{
			{"-f", sensSolPath},
			{"-f", sensSolPath, "--action-graph"},
		} {
			ioStreams, _, _ := terminal.NewTestIOStreams()
			cmd := CommandSolution(&settings.Run{NoColor: true}, ioStreams, "render")
			cmd.SetArgs(args)
			cmd.SetContext(verboseRenderContext(sensDir, ioStreams))

			err := cmd.Execute()
			require.Error(t, err, "args=%v", args)
			assert.Contains(t, err.Error(), "cannot reference secrets or sensitive resolvers")
			assert.NotContains(t, err.Error(), "secret-folder")
		}
	})

	t.Run("configured action.outputDir overrides escaping defaultOutputDir and applies without defaultOutputDir", func(t *testing.T) {
		t.Parallel()
		workDir := t.TempDir()
		cfgDir := filepath.Join(workDir, "cfg-out")
		escapeSol := filepath.Join(workDir, "escape.yaml")
		require.NoError(t, os.WriteFile(escapeSol, []byte(`apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: render-cfg-override
  version: 1.0.0
spec:
  workflow:
    defaultOutputDir: ../escape
    actions:
      say:
        provider: message
        inputs:
          message:
            expr: '"dir=" + __outputDir'
`), 0o600))

		noDefaultSol := filepath.Join(workDir, "no-default.yaml")
		require.NoError(t, os.WriteFile(noDefaultSol, []byte(`apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: render-cfg-nodefault
  version: 1.0.0
spec:
  workflow:
    actions:
      say:
        provider: message
        inputs:
          message:
            expr: '"dir=" + __outputDir'
`), 0o600))

		// Without configured action.outputDir, escapeSol fails containment in render.
		noCfgIO, _, _ := terminal.NewTestIOStreams()
		noCfgCmd := CommandSolution(&settings.Run{NoColor: true}, noCfgIO, "render")
		noCfgCmd.SetArgs([]string{"-f", escapeSol})
		noCfgCtx := writer.WithWriter(context.Background(), writer.New(noCfgIO, &settings.Run{NoColor: true}))
		noCfgCtx = logger.WithLogger(noCfgCtx, logger.GetNoopLogger())
		noCfgCtx = provider.WithWorkingDirectory(noCfgCtx, workDir)
		noCfgCmd.SetContext(noCfgCtx)
		require.Error(t, noCfgCmd.Execute())

		cfgCtx := config.WithConfig(context.Background(), &config.Config{
			Action: config.ActionConfig{OutputDir: cfgDir},
		})
		for _, solPath := range []string{escapeSol, noDefaultSol} {
			for _, args := range [][]string{
				{"-f", solPath},
				{"-f", solPath, "--action-graph", "--graph-format=json"},
			} {
				ioStreams, outBuf, _ := terminal.NewTestIOStreams()
				cmd := CommandSolution(&settings.Run{NoColor: true}, ioStreams, "render")
				cmd.SetArgs(args)
				runCtx := writer.WithWriter(cfgCtx, writer.New(ioStreams, &settings.Run{NoColor: true}))
				runCtx = logger.WithLogger(runCtx, logger.GetNoopLogger())
				runCtx = provider.WithWorkingDirectory(runCtx, workDir)
				cmd.SetContext(runCtx)

				require.NoError(t, cmd.Execute(), "sol=%s args=%v", solPath, args)
				assert.Contains(t, outBuf.String(), "say")
				assert.NoDirExists(t, cfgDir, "render must not create configured output directory")
			}
		}
	})
}

func TestCommandSolution_Render_ConfiguredOutputDirTildeError(t *testing.T) {
	zkeyring.MockInit()
	t.Cleanup(zkeyring.MockRestore)

	t.Setenv("HOME", "")
	t.Setenv("USERPROFILE", "")
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("SCAFCTL_SECRET_KEY", "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY=")

	workDir := t.TempDir()
	noDefaultSol := filepath.Join(workDir, "no-default.yaml")
	require.NoError(t, os.WriteFile(noDefaultSol, []byte(`apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: render-cfg-tilde
  version: 1.0.0
spec:
  workflow:
    actions:
      say:
        provider: message
        inputs:
          message: hi
`), 0o600))

	ioStreams, _, _ := terminal.NewTestIOStreams()
	cmd := CommandSolution(&settings.Run{NoColor: true}, ioStreams, "render")
	cmd.SetArgs([]string{"-f", noDefaultSol})
	ctx := config.WithConfig(context.Background(), &config.Config{
		Action: config.ActionConfig{OutputDir: "~/out"},
	})
	ctx = writer.WithWriter(ctx, writer.New(ioStreams, &settings.Run{NoColor: true}))
	ctx = logger.WithLogger(ctx, logger.GetNoopLogger())
	ctx = provider.WithWorkingDirectory(ctx, workDir)
	cmd.SetContext(ctx)

	err := cmd.Execute()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "~/out")
}

func TestCommandSolution_ActionsDiscoveryAndOptionIsolation(t *testing.T) {
	zkeyring.MockInit()
	t.Cleanup(zkeyring.MockRestore)
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())

	rawRoot := t.TempDir()
	rootDir, err := filepath.EvalSymlinks(rawRoot)
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(filepath.Join(rootDir, ".git"), 0o750))
	subDir := filepath.Join(rootDir, "sub")
	require.NoError(t, os.MkdirAll(subDir, 0o750))

	require.NoError(t, os.MkdirAll(filepath.Join(rootDir, ".scafctl"), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(rootDir, "marker.txt"), []byte("root-data"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(rootDir, ".scafctl", "marker.txt"), []byte("wrong-nested-marker"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(rootDir, ".scafctl", "local-asset.txt"), []byte("solution-dir-data"), 0o600))
	nestedSolutionBody := []byte(`apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: parent-render-tasks
  version: 1.0.0
spec:
  resolvers:
    info:
      type: any
      resolve:
        with:
          - provider: file
            inputs:
              operation: read
              path: marker.txt
    solAsset:
      type: any
      resolve:
        with:
          - provider: file
            inputs:
              operation: read
              path: local-asset.txt
              relativeTo: solution
  workflow:
    actions:
      emit:
        provider: message
        inputs:
          message:
            expr: '_.info.content + "|" + _.solAsset.content'
`)
	require.NoError(t, os.WriteFile(filepath.Join(rootDir, ".scafctl", "actions.yaml"), nestedSolutionBody, 0o600))

	otherSol := filepath.Join(subDir, "explicit.yaml")
	require.NoError(t, os.WriteFile(otherSol, []byte(`apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: explicit-sol
  version: 1.0.0
spec:
  workflow:
    actions:
      say:
        provider: message
        inputs:
          message: explicit-msg
`), 0o600))

	t.Chdir(subDir)
	ioStreams, outBuf, errBuf := terminal.NewTestIOStreams()
	cliParams := &settings.Run{NoColor: true}
	cmd := CommandSolution(cliParams, ioStreams, "render")

	baseCtx := logger.WithLogger(context.Background(), logger.GetNoopLogger())

	// First execution from subDir: auto-discovers ../.scafctl/actions.yaml, resolves marker.txt at rootDir
	// and local-asset.txt via relativeTo: solution without a state block, and writes output-file in subDir.
	cmd.SetContext(writer.WithWriter(baseCtx, writer.New(ioStreams, cliParams)))
	cmd.SetArgs([]string{"--output-file", "sub-out.json"})
	require.NoError(t, cmd.Execute())
	assert.Contains(t, errBuf.String(), "Using ../.scafctl/actions.yaml")
	subRoot, err := os.OpenRoot(subDir)
	require.NoError(t, err)
	defer func() { _ = subRoot.Close() }()
	written, err := subRoot.ReadFile("sub-out.json")
	require.NoError(t, err)
	assert.Contains(t, string(written), "root-data|solution-dir-data")

	// Execution from rootDir with .scafctl/actions.yaml also reads rootDir/marker.txt (relativeTo: auto)
	// and .scafctl/local-asset.txt (relativeTo: solution).
	t.Chdir(rootDir)
	outBuf.Reset()
	errBuf.Reset()
	require.NoError(t, cmd.Flags().Set("output-file", ""))
	cmd.SetContext(writer.WithWriter(baseCtx, writer.New(ioStreams, cliParams)))
	cmd.SetArgs([]string{})
	require.NoError(t, cmd.Execute())
	assert.Contains(t, errBuf.String(), "Using .scafctl/actions.yaml")
	assert.Contains(t, outBuf.String(), "root-data|solution-dir-data")

	// With .scafctl/solution.yaml present, both rootDir and subDir resolve marker.txt at rootDir
	// and local-asset.txt at .scafctl/ identically.
	require.NoError(t, os.WriteFile(filepath.Join(rootDir, ".scafctl", "solution.yaml"), nestedSolutionBody, 0o600))
	for _, invokeDir := range []string{rootDir, subDir} {
		t.Chdir(invokeDir)
		outBuf.Reset()
		errBuf.Reset()
		cmd.SetContext(writer.WithWriter(baseCtx, writer.New(ioStreams, cliParams)))
		cmd.SetArgs([]string{})
		require.NoError(t, cmd.Execute(), "invokeDir=%s", invokeDir)
		assert.Contains(t, outBuf.String(), "root-data|solution-dir-data", "invokeDir=%s", invokeDir)
	}
	require.NoError(t, os.Remove(filepath.Join(rootDir, ".scafctl", "solution.yaml")))

	// Snapshot execution from subDir also resolves relativeTo: solution without a state block.
	t.Chdir(subDir)
	outBuf.Reset()
	errBuf.Reset()
	require.NoError(t, cmd.Flags().Set("output-file", ""))
	cmd.SetContext(writer.WithWriter(baseCtx, writer.New(ioStreams, cliParams)))
	cmd.SetArgs([]string{"--snapshot", "--snapshot-file", "sub-snap.json"})
	require.NoError(t, cmd.Execute())
	snapWritten, err := subRoot.ReadFile("sub-snap.json")
	require.NoError(t, err)
	assert.Contains(t, string(snapWritten), "solution-dir-data")
	require.NoError(t, cmd.Flags().Set("snapshot", "false"))
	require.NoError(t, cmd.Flags().Set("snapshot-file", ""))

	// Repeated execution on the same command with explicit -f does not inherit mutated OutputFile or File.
	outBuf.Reset()
	errBuf.Reset()
	require.NoError(t, cmd.Flags().Set("output-file", ""))
	cmd.SetContext(writer.WithWriter(baseCtx, writer.New(ioStreams, cliParams)))
	cmd.SetArgs([]string{"-f", otherSol})
	require.NoError(t, cmd.Execute())
	assert.Contains(t, outBuf.String(), "explicit-msg")
	assert.NotContains(t, errBuf.String(), "Using ../actions.yaml")
}
