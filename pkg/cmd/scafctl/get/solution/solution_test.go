// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package solution

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Masterminds/semver/v3"
	"github.com/go-logr/logr"
	"github.com/oakwood-commons/kvx/pkg/core"
	"github.com/oakwood-commons/kvx/pkg/tui"
	"github.com/oakwood-commons/scafctl/pkg/catalog"
	"github.com/oakwood-commons/scafctl/pkg/cmd/cmdutil"
	"github.com/oakwood-commons/scafctl/pkg/cmd/flags"
	appconfig "github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/redact"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/shellquote"
	solutionpkg "github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/solution/inspect"
	"github.com/oakwood-commons/scafctl/pkg/solution/load"
	"github.com/oakwood-commons/scafctl/pkg/solution/source"
	"github.com/oakwood-commons/scafctl/pkg/spec"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// mockLoader implements load.Loader for testing. It records the
// classification it was asked to load.
type mockLoader struct {
	sol *solutionpkg.Solution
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

func testSolution(name, description string) *solutionpkg.Solution {
	return &solutionpkg.Solution{
		APIVersion: "scafctl.io/v1",
		Kind:       "Solution",
		Metadata:   solutionpkg.Metadata{Name: name, Description: description},
	}
}

func TestCmdOptionsVersion_GetSolution_Loader(t *testing.T) {
	tests := []struct {
		name     string
		file     string
		output   string
		sol      *solutionpkg.Solution
		wantKind source.Kind
		wantOut  []string
	}{
		{
			name:     "local file with json output",
			file:     "/path/to/solution.yaml",
			output:   "json",
			sol:      testSolution("test-solution", ""),
			wantKind: source.KindLocalFile,
			wantOut:  []string{"test-solution", "{", "}"},
		},
		{
			name:     "URL with yaml output",
			file:     "https://example.com/solution.yaml",
			output:   "yaml",
			sol:      testSolution("url-solution", ""),
			wantKind: source.KindURL,
			wantOut:  []string{"url-solution"},
		},
		{
			name:     "empty path auto-discovers",
			file:     "",
			output:   "json",
			sol:      testSolution("auto-discovered-solution", ""),
			wantKind: source.KindAutoDiscover,
			wantOut:  []string{"auto-discovered-solution"},
		},
		{
			name:     "catalog name",
			file:     "my-solution@1.0.0",
			output:   "json",
			sol:      testSolution("my-solution", ""),
			wantKind: source.KindBareName,
			wantOut:  []string{"my-solution"},
		},
		{
			name:     "remote reference",
			file:     "ghcr.io/org/my-solution@1.0.0",
			output:   "json",
			sol:      testSolution("my-solution", ""),
			wantKind: source.KindRemoteRef,
			wantOut:  []string{"my-solution"},
		},
		{
			name:     "default output",
			file:     "/path/to/solution.yaml",
			output:   "",
			sol:      testSolution("default-output-solution", ""),
			wantKind: source.KindLocalFile,
			wantOut:  []string{"default-output-solution"},
		},
		{
			name:     "table output",
			file:     "/path/to/solution.yaml",
			output:   "table",
			sol:      testSolution("table-output-solution", ""),
			wantKind: source.KindLocalFile,
			wantOut:  []string{"table-output-solution"},
		},
		{
			name:     "solution with description",
			file:     "/path/to/complex.yaml",
			output:   "yaml",
			sol:      testSolution("complex-solution", "A solution with detailed metadata"),
			wantKind: source.KindLocalFile,
			wantOut:  []string{"complex-solution", "A solution with detailed metadata"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			outBuf := &bytes.Buffer{}
			ioStreams := &terminal.IOStreams{Out: outBuf, ErrOut: &bytes.Buffer{}}
			cliParams := &settings.Run{NoColor: true, BinaryName: "scafctl"}
			ml := &mockLoader{sol: tc.sol}

			options := &CmdOptionsVersion{
				IOStreams:      ioStreams,
				CliParams:      cliParams,
				KvxOutputFlags: flags.KvxOutputFlags{Output: tc.output},
				File:           tc.file,
				loader:         ml,
			}

			err := options.GetSolution(settings.IntoContext(context.Background(), cliParams))
			require.NoError(t, err)
			assert.Equal(t, tc.wantKind, ml.got.Kind)
			assert.Equal(t, tc.file, ml.got.Ref)
			for _, want := range tc.wantOut {
				assert.Contains(t, outBuf.String(), want)
			}
		})
	}
}

func TestCmdOptionsVersion_GetSolution_LoaderErrors(t *testing.T) {
	t.Parallel()

	loadErr := errors.New("failed to get solution")
	tests := []struct {
		name     string
		file     string
		loadErr  error
		wantIs   error
		wantCode int
		wantMsg  string
	}{
		{
			name:     "load error",
			file:     "/invalid/path",
			loadErr:  loadErr,
			wantIs:   loadErr,
			wantCode: exitcode.FileNotFound,
			wantMsg:  "failed to get solution",
		},
		{
			name:     "invalid reference",
			file:     "ftp://example.com/solution",
			wantIs:   source.ErrInvalidRef,
			wantCode: exitcode.InvalidInput,
			wantMsg:  "invalid solution reference",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			outBuf := &bytes.Buffer{}
			errBuf := &bytes.Buffer{}
			ioStreams := &terminal.IOStreams{Out: outBuf, ErrOut: errBuf}
			cliParams := &settings.Run{NoColor: true}
			options := &CmdOptionsVersion{
				IOStreams:      ioStreams,
				CliParams:      cliParams,
				KvxOutputFlags: flags.KvxOutputFlags{Output: "json"},
				File:           tc.file,
				loader:         &mockLoader{err: tc.loadErr},
			}
			ctx := writer.WithWriter(context.Background(), writer.New(ioStreams, cliParams))

			err := options.GetSolution(ctx)
			require.ErrorIs(t, err, tc.wantIs)
			assert.Equal(t, tc.wantCode, exitcode.GetCode(err))
			assert.Empty(t, outBuf.String())
			assert.Contains(t, errBuf.String(), tc.wantMsg, "error should be written to stderr")
		})
	}
}

const discoverySolutionYAML = `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: discovered
  version: 1.0.0
`

const fullInspectSolutionYAML = `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: inspect-test
  version: 1.0.0
  description: A solution for get solution testing
  tags:
    - test
    - example
spec:
  resolvers:
    app_name:
      description: Application name
      type: string
      resolve:
        with:
          - provider: parameter
            inputs:
              prompt: "Enter app name"
    region:
      description: Deployment region
      type: string
      resolve:
        with:
          - provider: static
            inputs:
              value: "us-east-1"
  workflow:
    actions:
      deploy:
        provider: shell
        inputs:
          command: "echo deploying"
`

const usageSolutionYAML = `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: usage-test
  displayName: Usage Test Solution
  version: 2.0.0
  description: Fallback description
  tags: [demo, usage]
  links:
    - name: Docs
      url: https://example.com/docs
    - url: https://example.com/nameless
  usage:
    synopsis: Do useful things with this solution
    details: |
      Extended prose describing the solution.
    examples:
      - description: Refresh
        command: scafctl run solution -r action=refresh
spec:
  resolvers:
    action:
      type: string
      example: refresh
      resolve:
        with:
          - provider: parameter
            inputs:
              key: action
              default: show
  workflow:
    actions:
      show:
        description: Show summary
        when: '_.action == "show"'
        provider: shell
        inputs:
          command: "echo show"
      refresh:
        description: Refresh data
        when: '_.action == "refresh"'
        provider: shell
        inputs:
          command: "echo refresh"
`

func TestCmdOptionsVersion_GetSolution(t *testing.T) {
	t.Parallel()

	t.Run("nonexistent file", func(t *testing.T) {
		t.Parallel()

		ioStreams := &terminal.IOStreams{Out: &bytes.Buffer{}, ErrOut: &bytes.Buffer{}}
		options := &CmdOptionsVersion{
			IOStreams:      ioStreams,
			CliParams:      &settings.Run{NoColor: true},
			KvxOutputFlags: flags.KvxOutputFlags{Output: "json"},
			File:           "/nonexistent/solution.yaml",
		}

		err := options.GetSolution(context.Background())
		require.Error(t, err)
		assert.Equal(t, exitcode.FileNotFound, exitcode.GetCode(err))
	})

	t.Run("local file", func(t *testing.T) {
		t.Parallel()

		file := filepath.Join(t.TempDir(), "solution.yaml")
		require.NoError(t, os.WriteFile(file, []byte(discoverySolutionYAML), 0o600))

		outBuf := &bytes.Buffer{}
		options := &CmdOptionsVersion{
			IOStreams:      &terminal.IOStreams{Out: outBuf, ErrOut: &bytes.Buffer{}},
			CliParams:      &settings.Run{NoColor: true},
			KvxOutputFlags: flags.KvxOutputFlags{Output: "json"},
			File:           file,
		}

		require.NoError(t, options.GetSolution(t.Context()))
		assert.Contains(t, outBuf.String(), "discovered")
	})

	t.Run("auto-discovers from working directory", func(t *testing.T) {
		t.Parallel()

		dir := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(dir, "solution.yaml"), []byte(discoverySolutionYAML), 0o600))

		outBuf := &bytes.Buffer{}
		errBuf := &bytes.Buffer{}
		ioStreams := &terminal.IOStreams{Out: outBuf, ErrOut: errBuf}
		cliParams := &settings.Run{NoColor: true, BinaryName: "mycli", Verbose: true}
		options := &CmdOptionsVersion{
			IOStreams:      ioStreams,
			CliParams:      cliParams,
			KvxOutputFlags: flags.KvxOutputFlags{Output: "json"},
			Local:          true,
		}
		ctx := provider.WithWorkingDirectory(settings.IntoContext(t.Context(), cliParams), dir)
		ctx = writer.WithWriter(ctx, writer.New(ioStreams, cliParams))

		require.NoError(t, options.GetSolution(ctx))
		assert.Contains(t, outBuf.String(), "discovered")
		assert.Contains(t, errBuf.String(), filepath.Join(dir, "solution.yaml"))
	})

	t.Run("auto-discovery finds nothing", func(t *testing.T) {
		t.Parallel()

		errBuf := &bytes.Buffer{}
		ioStreams := &terminal.IOStreams{Out: &bytes.Buffer{}, ErrOut: errBuf}
		cliParams := &settings.Run{NoColor: true}
		options := &CmdOptionsVersion{
			IOStreams:      ioStreams,
			CliParams:      cliParams,
			KvxOutputFlags: flags.KvxOutputFlags{Output: "json"},
			Local:          true,
		}
		ctx := provider.WithWorkingDirectory(t.Context(), t.TempDir())
		ctx = writer.WithWriter(ctx, writer.New(ioStreams, cliParams))

		err := options.GetSolution(ctx)
		require.ErrorIs(t, err, load.ErrNoSolutionFound)
		assert.Equal(t, exitcode.FileNotFound, exitcode.GetCode(err))
		assert.Contains(t, errBuf.String(), "no solution file found")
	})
}

func TestCommandSolution_InspectAndUsage(t *testing.T) {
	t.Parallel()

	t.Run("dot directory target inspects local solution without ./. runCommand", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(dir, "solution.yaml"), []byte(fullInspectSolutionYAML), 0o600))

		outBuf := &bytes.Buffer{}
		errBuf := &bytes.Buffer{}
		ioStreams := &terminal.IOStreams{Out: outBuf, ErrOut: errBuf}
		cliParams := &settings.Run{NoColor: true, BinaryName: "mycli"}

		cmd := CommandSolution(cliParams, ioStreams, "mycli/get")
		cmd.SetArgs([]string{".", "-o", "json"})
		ctx := provider.WithWorkingDirectory(context.Background(), dir)
		ctx = writer.WithWriter(ctx, writer.New(ioStreams, cliParams))
		cmd.SetContext(ctx)

		require.NoError(t, cmd.Execute())

		var result Result
		require.NoError(t, json.Unmarshal(outBuf.Bytes(), &result))
		assert.Equal(t, "inspect-test", result.Name)
		assert.Equal(t, "1.0.0", result.Version)
		assert.True(t, result.HasWorkflow)
		assert.True(t, result.HasResolvers)
		assert.Len(t, result.Resolvers, 2)
		assert.Len(t, result.Actions, 1)
		assert.Contains(t, result.RunCommand, "mycli run solution")
		assert.NotContains(t, result.RunCommand, "-f ./.")
		assert.Len(t, result.Parameters, 1)
		assert.Equal(t, "app_name", result.Parameters[0].Name)
	})

	t.Run("subdirectory target inspects solution in subdirectory", func(t *testing.T) {
		t.Parallel()
		parent := t.TempDir()
		subDir := filepath.Join(parent, "child-app")
		require.NoError(t, os.MkdirAll(subDir, 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(subDir, "solution.yaml"), []byte(fullInspectSolutionYAML), 0o600))

		outBuf := &bytes.Buffer{}
		ioStreams := &terminal.IOStreams{Out: outBuf, ErrOut: &bytes.Buffer{}}
		cliParams := &settings.Run{NoColor: true, BinaryName: "scafctl"}

		cmd := CommandSolution(cliParams, ioStreams, "get")
		cmd.SetArgs([]string{"./child-app", "-o", "json"})
		ctx := provider.WithWorkingDirectory(context.Background(), parent)
		ctx = writer.WithWriter(ctx, writer.New(ioStreams, cliParams))
		cmd.SetContext(ctx)

		require.NoError(t, cmd.Execute())
		var result Result
		require.NoError(t, json.Unmarshal(outBuf.Bytes(), &result))
		assert.Equal(t, "inspect-test", result.Name)
	})

	t.Run("stdin -f - parity", func(t *testing.T) {
		t.Parallel()
		outBuf := &bytes.Buffer{}
		ioStreams := &terminal.IOStreams{
			In:     io.NopCloser(strings.NewReader(fullInspectSolutionYAML)),
			Out:    outBuf,
			ErrOut: &bytes.Buffer{},
		}
		cliParams := &settings.Run{NoColor: true, BinaryName: "scafctl"}

		cmd := CommandSolution(cliParams, ioStreams, "get")
		cmd.SetArgs([]string{"-f", "-", "-o", "json"})
		cmd.SetContext(writer.WithWriter(context.Background(), writer.New(ioStreams, cliParams)))

		require.NoError(t, cmd.Execute())
		var result Result
		require.NoError(t, json.Unmarshal(outBuf.Bytes(), &result))
		assert.Equal(t, "inspect-test", result.Name)
		assert.Contains(t, result.RunCommand, "-f -")
	})

	t.Run("bare --usage auto-discovers and renders text and JSON", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(dir, "solution.yaml"), []byte(usageSolutionYAML), 0o600))

		outBuf := &bytes.Buffer{}
		ioStreams := &terminal.IOStreams{Out: outBuf, ErrOut: &bytes.Buffer{}}
		cliParams := &settings.Run{NoColor: true, BinaryName: "mycli"}

		cmd := CommandSolution(cliParams, ioStreams, "get")
		cmd.SetArgs([]string{"--usage"})
		ctx := provider.WithWorkingDirectory(context.Background(), dir)
		ctx = writer.WithWriter(ctx, writer.New(ioStreams, cliParams))
		cmd.SetContext(ctx)

		require.NoError(t, cmd.Execute())
		got := outBuf.String()
		assert.Contains(t, got, "Usage Test Solution (2.0.0)")
		assert.Contains(t, got, "Parameters")
		assert.Contains(t, got, "values: refresh, show")
		assert.Contains(t, got, "Actions")
		assert.Contains(t, got, "mycli run solution")
		assert.Contains(t, got, "Links")
		assert.Contains(t, got, "Type")
		assert.Contains(t, got, "Status")
		assert.Contains(t, got, "Description")
		assert.Contains(t, got, "Command")
		assert.Contains(t, got, "URL")
		assert.NotContains(t, got, "Name  type")
		assert.NotContains(t, got, "Name  description")
		assert.NotContains(t, got, "Name  url")

		jsonBuf := &bytes.Buffer{}
		jsonStreams := &terminal.IOStreams{Out: jsonBuf, ErrOut: &bytes.Buffer{}}
		cmdJSON := CommandSolution(cliParams, jsonStreams, "get")
		cmdJSON.SetArgs([]string{"--usage", "-o", "json"})
		jsonCtx := provider.WithWorkingDirectory(context.Background(), dir)
		jsonCtx = writer.WithWriter(jsonCtx, writer.New(jsonStreams, cliParams))
		cmdJSON.SetContext(jsonCtx)

		require.NoError(t, cmdJSON.Execute())
		var usage inspect.UsageInfo
		require.NoError(t, json.Unmarshal(jsonBuf.Bytes(), &usage))
		assert.Equal(t, "usage-test", usage.Name)
		assert.ElementsMatch(t, []any{"refresh", "show"}, usage.Params[0].AllowedValues)
	})

	t.Run("tree mermaid expression and where flags work", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		solFile := filepath.Join(dir, "solution.yaml")
		require.NoError(t, os.WriteFile(solFile, []byte(usageSolutionYAML), 0o600))

		for _, format := range []string{"tree", "mermaid"} {
			outBuf := &bytes.Buffer{}
			ioStreams := &terminal.IOStreams{Out: outBuf, ErrOut: &bytes.Buffer{}}
			cliParams := &settings.Run{NoColor: true, BinaryName: "scafctl"}
			cmd := CommandSolution(cliParams, ioStreams, "get")
			cmd.SetArgs([]string{"-f", solFile, "-o", format})
			cmd.SetContext(writer.WithWriter(context.Background(), writer.New(ioStreams, cliParams)))
			require.NoError(t, cmd.Execute())
			assert.NotEmpty(t, outBuf.String())
		}

		filterBuf := &bytes.Buffer{}
		filterStreams := &terminal.IOStreams{Out: filterBuf, ErrOut: &bytes.Buffer{}}
		cliParams := &settings.Run{NoColor: true, BinaryName: "scafctl"}
		cmdFilter := CommandSolution(cliParams, filterStreams, "get")
		cmdFilter.SetArgs([]string{"-f", solFile, "-o", "json", "-e", "_.actions", "-w", "_.conditional"})
		cmdFilter.SetContext(writer.WithWriter(context.Background(), writer.New(filterStreams, cliParams)))
		require.NoError(t, cmdFilter.Execute())
		assert.Contains(t, filterBuf.String(), "refresh")
	})
}

// TestCommandSolution_Validation tests the RunE validation branches in CommandSolution:
// positional path rejection, -f+positional conflict, and invalid output type.
func TestCommandSolution_Validation(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		args    []string
		wantErr string
	}{
		{
			name:    "rejects relative path as positional arg",
			args:    []string{"./solution.yaml"},
			wantErr: "local file paths must use -f/--file flag",
		},
		{
			name:    "rejects yaml extension as positional arg",
			args:    []string{"solution.yaml"},
			wantErr: "local file paths must use -f/--file flag",
		},
		{
			name:    "rejects absolute path as positional arg",
			args:    []string{"/tmp/my-solution.yaml"},
			wantErr: "local file paths must use -f/--file flag",
		},
		{
			name:    "rejects both -f and positional arg",
			args:    []string{"-f", "solution.yaml", "my-catalog"},
			wantErr: "cannot use both -f/--file",
		},
		{
			name:    "rejects both -f and dot directory arg",
			args:    []string{"-f", "solution.yaml", "."},
			wantErr: "cannot use both -f/--file",
		},
		{
			name:    "rejects dot directory with --catalog",
			args:    []string{".", "-c", "official"},
			wantErr: "--catalog cannot be used with local directory target",
		},
		{
			name:    "rejects invalid output type",
			args:    []string{"-f", "solution.yaml", "-o", "xml"},
			wantErr: "xml",
		},
		{
			name:    "rejects catalog ref in -f",
			args:    []string{"-f", "my-catalog"},
			wantErr: "mycli get solution my-catalog",
		},
		{
			name:    "rejects url in -f",
			args:    []string{"-f", "https://example.com/solution.yaml"},
			wantErr: "mycli get solution https://example.com/solution.yaml",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			outBuf := &bytes.Buffer{}
			errBuf := &bytes.Buffer{}
			ioStreams := &terminal.IOStreams{Out: outBuf, ErrOut: errBuf}
			cliParams := &settings.Run{NoColor: true, BinaryName: "mycli"}
			cmd := CommandSolution(cliParams, ioStreams, "get")
			cmd.SilenceErrors = true
			assert.Equal(t, []string{"solutions", "sol", "sols", "s"}, cmd.Aliases)
			cmd.SetArgs(tc.args)

			err := cmd.Execute()
			require.Error(t, err)
			combinedOutput := err.Error() + errBuf.String()
			assert.Contains(t, combinedOutput, tc.wantErr)
		})
	}
}

func BenchmarkCommandSolution_Structure(b *testing.B) {
	cliParams := settings.NewCliParams()
	ioStreams, _, _ := terminal.NewTestIOStreams()
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		CommandSolution(cliParams, ioStreams, "get")
	}
}

func TestCommandSolution_LocalFlag(t *testing.T) {
	t.Run("all flags are registered on local Flags and none on PersistentFlags", func(t *testing.T) {
		cliParams := &settings.Run{NoColor: true, BinaryName: "testcli"}
		ioStreams, _, _ := terminal.NewTestIOStreams()
		cmd := CommandSolution(cliParams, ioStreams, "get")

		for _, name := range []string{"local", "usage", "action", "all", "file", "catalog", "no-cache", "output", "interactive", "expression", "where"} {
			f := cmd.Flags().Lookup(name)
			require.NotNilf(t, f, "--%s flag should be registered on local Flags()", name)
			assert.Nilf(t, cmd.PersistentFlags().Lookup(name), "--%s must not be registered on PersistentFlags()", name)
		}
		assert.Equal(t, "false", cmd.Flags().Lookup("local").DefValue)
	})
}

func TestCommandSolution_HelpText(t *testing.T) {
	t.Run("short description mentions listing", func(t *testing.T) {
		cliParams := &settings.Run{NoColor: true, BinaryName: "testcli"}
		ioStreams, _, _ := terminal.NewTestIOStreams()
		cmd := CommandSolution(cliParams, ioStreams, "get")

		assert.Contains(t, cmd.Short, "List or get")
	})

	t.Run("long description mentions --local and --usage", func(t *testing.T) {
		cliParams := &settings.Run{NoColor: true, BinaryName: "testcli"}
		ioStreams, _, _ := terminal.NewTestIOStreams()
		cmd := CommandSolution(cliParams, ioStreams, "get")

		assert.Contains(t, cmd.Long, "--local")
		assert.Contains(t, cmd.Long, "--usage")
	})

	t.Run("embedder binary name in example and short description", func(t *testing.T) {
		cliParams := &settings.Run{NoColor: true, BinaryName: "mycli"}
		ioStreams, _, _ := terminal.NewTestIOStreams()
		cmd := CommandSolution(cliParams, ioStreams, "get")

		assert.Contains(t, cmd.Short, "mycli")
		assert.Contains(t, cmd.Example, "mycli get solution")
	})
}

func TestSolutionSchema_KvxSnapshot(t *testing.T) {
	t.Parallel()

	_, ds, err := tui.ParseSchemaWithDisplay(solutionSchemaJSON)
	require.NoError(t, err)
	require.NotNil(t, ds)
	assert.Equal(t, "name", ds.List.TitleField)

	items := []catalogItem{
		{
			Name:        "starter-kit",
			Version:     "1.2.0",
			DisplayName: "Starter Kit",
			Description: "Scaffolds a starter service repository",
			Category:    "scaffolding",
			Kind:        "solution",
			Catalog:     "official",
		},
	}
	root, err := core.LoadObject(items)
	require.NoError(t, err)

	snap := tui.RenderSnapshot(root, tui.Config{
		AppName:       "scafctl get solution",
		Width:         100,
		Height:        24,
		NoColor:       true,
		DisplaySchema: ds,
	})
	assert.Contains(t, snap, "starter-kit")
}

func TestListSolutions_EmptyOutputDiscipline(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())

	t.Run("empty json emits [] on stdout and nothing on stderr", func(t *testing.T) {
		outBuf := &bytes.Buffer{}
		errBuf := &bytes.Buffer{}
		ioStreams := &terminal.IOStreams{Out: outBuf, ErrOut: errBuf}
		cliParams := &settings.Run{NoColor: true, BinaryName: "testcli"}

		options := &CmdOptionsVersion{
			IOStreams:      ioStreams,
			CliParams:      cliParams,
			BinaryName:     "testcli",
			KvxOutputFlags: flags.KvxOutputFlags{Output: "json"},
		}
		ctx := writer.WithWriter(context.Background(), writer.New(ioStreams, cliParams))

		require.NoError(t, options.ListSolutions(ctx))
		assert.Equal(t, "[]", strings.TrimSpace(outBuf.String()))
		assert.Empty(t, errBuf.String())
	})

	t.Run("empty yaml emits [] on stdout", func(t *testing.T) {
		outBuf := &bytes.Buffer{}
		errBuf := &bytes.Buffer{}
		ioStreams := &terminal.IOStreams{Out: outBuf, ErrOut: errBuf}
		cliParams := &settings.Run{NoColor: true, BinaryName: "testcli"}

		options := &CmdOptionsVersion{
			IOStreams:      ioStreams,
			CliParams:      cliParams,
			BinaryName:     "testcli",
			KvxOutputFlags: flags.KvxOutputFlags{Output: "yaml"},
		}
		ctx := writer.WithWriter(context.Background(), writer.New(ioStreams, cliParams))

		require.NoError(t, options.ListSolutions(ctx))
		assert.Equal(t, "[]", strings.TrimSpace(outBuf.String()))
		assert.Empty(t, errBuf.String())
	})

	t.Run("empty quiet emits nothing on stdout or stderr", func(t *testing.T) {
		outBuf := &bytes.Buffer{}
		errBuf := &bytes.Buffer{}
		ioStreams := &terminal.IOStreams{Out: outBuf, ErrOut: errBuf}
		cliParams := &settings.Run{NoColor: true, BinaryName: "testcli"}

		options := &CmdOptionsVersion{
			IOStreams:      ioStreams,
			CliParams:      cliParams,
			BinaryName:     "testcli",
			KvxOutputFlags: flags.KvxOutputFlags{Output: "quiet"},
		}
		ctx := writer.WithWriter(context.Background(), writer.New(ioStreams, cliParams))

		require.NoError(t, options.ListSolutions(ctx))
		assert.Empty(t, outBuf.String())
		assert.Empty(t, errBuf.String())
	})

	t.Run("empty human format writes hint to stderr and nothing to stdout", func(t *testing.T) {
		outBuf := &bytes.Buffer{}
		errBuf := &bytes.Buffer{}
		ioStreams := &terminal.IOStreams{Out: outBuf, ErrOut: errBuf}
		cliParams := &settings.Run{NoColor: true, BinaryName: "mycli"}

		options := &CmdOptionsVersion{
			IOStreams:  ioStreams,
			CliParams:  cliParams,
			BinaryName: "mycli",
		}
		ctx := writer.WithWriter(context.Background(), writer.New(ioStreams, cliParams))

		require.NoError(t, options.ListSolutions(ctx))
		assert.Empty(t, outBuf.String(), "human hint must never pollute stdout")
		assert.Contains(t, errBuf.String(), "No solutions found in catalog. Try 'mycli get solution .' to inspect a solution in the current directory.")
	})
}

func TestListSolutions_CatalogFlagErrors(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())

	t.Run("unknown catalog name fails with ConfigError", func(t *testing.T) {
		outBuf := &bytes.Buffer{}
		errBuf := &bytes.Buffer{}
		ioStreams := &terminal.IOStreams{Out: outBuf, ErrOut: errBuf}
		cliParams := &settings.Run{NoColor: true, BinaryName: "mycli"}
		cfg := &appconfig.Config{}

		options := &CmdOptionsVersion{
			IOStreams:      ioStreams,
			CliParams:      cliParams,
			BinaryName:     "mycli",
			Catalog:        "nonexistent-cat",
			KvxOutputFlags: flags.KvxOutputFlags{Output: "json"},
		}
		ctx := appconfig.WithConfig(context.Background(), cfg)
		ctx = writer.WithWriter(ctx, writer.New(ioStreams, cliParams))

		err := options.ListSolutions(ctx)
		require.Error(t, err)
		assert.Equal(t, exitcode.ConfigError, exitcode.GetCode(err))
		assert.Contains(t, errBuf.String(), "nonexistent-cat")
	})

	t.Run("disabled official catalog fails when explicitly requested via -c official", func(t *testing.T) {
		outBuf := &bytes.Buffer{}
		errBuf := &bytes.Buffer{}
		ioStreams := &terminal.IOStreams{Out: outBuf, ErrOut: errBuf}
		cliParams := &settings.Run{NoColor: true, BinaryName: "mycli"}
		cfg := &appconfig.Config{
			Settings: appconfig.Settings{DisableOfficialCatalog: true},
		}

		options := &CmdOptionsVersion{
			IOStreams:      ioStreams,
			CliParams:      cliParams,
			BinaryName:     "mycli",
			Catalog:        appconfig.CatalogNameOfficial,
			KvxOutputFlags: flags.KvxOutputFlags{Output: "json"},
		}
		ctx := appconfig.WithConfig(context.Background(), cfg)
		ctx = writer.WithWriter(ctx, writer.New(ioStreams, cliParams))

		err := options.ListSolutions(ctx)
		require.Error(t, err)
		assert.Equal(t, exitcode.InvalidInput, exitcode.GetCode(err))
		assert.Contains(t, errBuf.String(), "official catalog is disabled")
	})
}

func TestListSolutions_WithLocalArtifacts(t *testing.T) {
	tmpDir := t.TempDir()
	t.Setenv("XDG_DATA_HOME", tmpDir)

	lgr := logr.Discard()
	localCat, err := catalog.NewLocalCatalogAt(
		filepath.Join(tmpDir, "scafctl", "catalog"), lgr,
	)
	require.NoError(t, err)

	solYAML := []byte("apiVersion: scafctl.io/v1\nkind: Solution\nmetadata:\n  name: list-test\n  version: 1.0.0\nspec: {}\n")
	ref := catalog.Reference{
		Kind:    catalog.ArtifactKindSolution,
		Name:    "list-test",
		Version: semver.MustParse("1.0.0"),
	}
	_, err = localCat.Store(context.Background(), ref, solYAML, nil, nil, false)
	require.NoError(t, err)

	outBuf := &bytes.Buffer{}
	errBuf := &bytes.Buffer{}
	ioStreams := &terminal.IOStreams{Out: outBuf, ErrOut: errBuf}

	options := &CmdOptionsVersion{
		IOStreams: ioStreams,
		CliParams: &settings.Run{
			NoColor:    true,
			BinaryName: "testcli",
		},
		Catalog:        "local",
		KvxOutputFlags: flags.KvxOutputFlags{Output: "json"},
	}

	w := writer.New(ioStreams, options.CliParams)
	ctx := writer.WithWriter(context.Background(), w)

	err = options.ListSolutions(ctx)
	require.NoError(t, err)

	output := outBuf.String()
	assert.Contains(t, output, "list-test")
	assert.Contains(t, output, "1.0.0")
}

func TestListSolutions_WithMultipleArtifacts(t *testing.T) {
	tmpDir := t.TempDir()
	t.Setenv("XDG_DATA_HOME", tmpDir)

	lgr := logr.Discard()
	localCat, err := catalog.NewLocalCatalogAt(
		filepath.Join(tmpDir, "scafctl", "catalog"), lgr,
	)
	require.NoError(t, err)

	for _, item := range []struct{ name, ver string }{
		{"alpha-sol", "1.0.0"},
		{"alpha-sol", "2.0.0"},
		{"beta-sol", "0.5.0"},
	} {
		ref := catalog.Reference{
			Kind:    catalog.ArtifactKindSolution,
			Name:    item.name,
			Version: semver.MustParse(item.ver),
		}
		_, storeErr := localCat.Store(context.Background(), ref,
			[]byte("apiVersion: scafctl.io/v1\nkind: Solution\nmetadata:\n  name: "+item.name+"\n  version: "+item.ver+"\nspec: {}\n"),
			nil, nil, false)
		require.NoError(t, storeErr)
	}

	outBuf := &bytes.Buffer{}
	ioStreams := &terminal.IOStreams{Out: outBuf, ErrOut: &bytes.Buffer{}}

	options := &CmdOptionsVersion{
		IOStreams: ioStreams,
		CliParams: &settings.Run{
			NoColor:    true,
			BinaryName: "testcli",
		},
		KvxOutputFlags: flags.KvxOutputFlags{Output: "json", Where: `_.name == "alpha-sol"`},
	}

	w := writer.New(ioStreams, options.CliParams)
	ctx := writer.WithWriter(context.Background(), w)

	err = options.ListSolutions(ctx)
	require.NoError(t, err)

	output := outBuf.String()
	assert.Contains(t, output, "alpha-sol")
	assert.Contains(t, output, "2.0.0")
	assert.NotContains(t, output, "beta-sol")
}

func TestDeduplicateAndFormatSolutions(t *testing.T) {
	t.Parallel()

	t.Run("deduplicates by name keeping highest version in same catalog", func(t *testing.T) {
		t.Parallel()
		artifacts := []catalog.ArtifactInfo{
			{Reference: catalog.Reference{Name: "app-a", Kind: catalog.ArtifactKindSolution, Version: semver.MustParse("1.0.0")}, Catalog: "local"},
			{Reference: catalog.Reference{Name: "app-a", Kind: catalog.ArtifactKindSolution, Version: semver.MustParse("2.0.0")}, Catalog: "local"},
			{Reference: catalog.Reference{Name: "app-b", Kind: catalog.ArtifactKindSolution, Version: semver.MustParse("0.1.0")}, Catalog: "remote"},
		}
		items := deduplicateAndFormatSolutions(artifacts)
		require.Len(t, items, 2)
		assert.Equal(t, "app-a", items[0].Name)
		assert.Equal(t, "2.0.0", items[0].Version)
		assert.Equal(t, "app-b", items[1].Name)
		assert.Equal(t, "0.1.0", items[1].Version)
	})

	t.Run("preserves chain order across distinct catalogs", func(t *testing.T) {
		t.Parallel()
		artifacts := []catalog.ArtifactInfo{
			{Reference: catalog.Reference{Name: "app-chain", Kind: catalog.ArtifactKindSolution, Version: semver.MustParse("1.0.0")}, Catalog: "local"},
			{Reference: catalog.Reference{Name: "app-chain", Kind: catalog.ArtifactKindSolution, Version: semver.MustParse("2.0.0")}, Catalog: "official"},
		}
		items := deduplicateAndFormatSolutions(artifacts)
		require.Len(t, items, 1)
		assert.Equal(t, "1.0.0", items[0].Version)
		assert.Equal(t, "local", items[0].Catalog)
	})

	t.Run("sorted alphabetically by name", func(t *testing.T) {
		t.Parallel()
		artifacts := []catalog.ArtifactInfo{
			{Reference: catalog.Reference{Name: "zebra", Kind: catalog.ArtifactKindSolution, Version: semver.MustParse("1.0.0")}, Catalog: "local"},
			{Reference: catalog.Reference{Name: "alpha", Kind: catalog.ArtifactKindSolution, Version: semver.MustParse("1.0.0")}, Catalog: "local"},
			{Reference: catalog.Reference{Name: "mid", Kind: catalog.ArtifactKindSolution, Version: semver.MustParse("1.0.0")}, Catalog: "remote"},
		}
		items := deduplicateAndFormatSolutions(artifacts)
		require.Len(t, items, 3)
		assert.Equal(t, "alpha", items[0].Name)
		assert.Equal(t, "mid", items[1].Name)
		assert.Equal(t, "zebra", items[2].Name)
	})

	t.Run("nil version kept when no versioned duplicate", func(t *testing.T) {
		t.Parallel()
		artifacts := []catalog.ArtifactInfo{
			{Reference: catalog.Reference{Name: "app-c", Kind: catalog.ArtifactKindSolution}, Catalog: "local"},
		}
		items := deduplicateAndFormatSolutions(artifacts)
		require.Len(t, items, 1)
		assert.Equal(t, "app-c", items[0].Name)
		assert.Equal(t, "", items[0].Version)
	})

	t.Run("versioned beats nil version", func(t *testing.T) {
		t.Parallel()
		artifacts := []catalog.ArtifactInfo{
			{Reference: catalog.Reference{Name: "app-d", Kind: catalog.ArtifactKindSolution}, Catalog: "local"},
			{Reference: catalog.Reference{Name: "app-d", Kind: catalog.ArtifactKindSolution, Version: semver.MustParse("1.0.0")}, Catalog: "remote"},
		}
		items := deduplicateAndFormatSolutions(artifacts)
		require.Len(t, items, 1)
		assert.Equal(t, "1.0.0", items[0].Version)
		assert.Equal(t, "remote", items[0].Catalog)
	})

	t.Run("empty input returns non-nil empty slice", func(t *testing.T) {
		t.Parallel()
		items := deduplicateAndFormatSolutions(nil)
		assert.NotNil(t, items)
		assert.Empty(t, items)
	})
}

func TestCommandSolution_NoArgsCallsListSolutions(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())

	outBuf := &bytes.Buffer{}
	errBuf := &bytes.Buffer{}
	ioStreams := &terminal.IOStreams{Out: outBuf, ErrOut: errBuf}
	cliParams := &settings.Run{NoColor: true, BinaryName: "testcli"}

	w := writer.New(ioStreams, cliParams)
	cmd := CommandSolution(cliParams, ioStreams, "get")
	cmd.SetArgs([]string{})
	ctx := writer.WithWriter(context.Background(), w)
	cmd.SetContext(ctx)

	err := cmd.Execute()
	require.NoError(t, err)

	assert.Empty(t, outBuf.String())
	assert.Contains(t, errBuf.String(), "No solutions found in catalog")
}

func TestResolveDirectoryTarget_BareNameNotHijackedByCWDFolder(t *testing.T) {
	t.Parallel()

	cwd := t.TempDir()
	// Create an empty directory in CWD with the same name as a bare catalog solution.
	require.NoError(t, os.MkdirAll(filepath.Join(cwd, "my-solution"), 0o755))

	ctx := provider.WithWorkingDirectory(context.Background(), cwd)

	// Bare single-segment name must remain a catalog reference (isDir == false).
	isDir, absTarget, err := cmdutil.ResolveDirectoryTarget(ctx, "my-solution", "")
	require.NoError(t, err)
	assert.False(t, isDir, "bare catalog name must not be hijacked by a same-named CWD folder")
	assert.Empty(t, absTarget)

	// Explicit './my-solution' path IS treated as a directory target.
	isDirRel, absRel, errRel := cmdutil.ResolveDirectoryTarget(ctx, "./my-solution", "")
	require.NoError(t, errRel)
	assert.True(t, isDirRel)
	assert.Equal(t, filepath.Join(cwd, "my-solution"), absRel)

	// Explicit trailing-slash directory that does not exist returns FileNotFound.
	_, _, errMissing := cmdutil.ResolveDirectoryTarget(ctx, "./missing-dir/", "")
	require.Error(t, errMissing)
	assert.Equal(t, exitcode.FileNotFound, exitcode.GetCode(errMissing))
}

func TestCommandSolution_LocalFlagConflicts(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name    string
		args    []string
		wantErr string
	}{
		{
			name:    "--local with -f",
			args:    []string{"--local", "-f", "./solution.yaml"},
			wantErr: "cannot use both --local and -f/--file",
		},
		{
			name:    "--local with positional",
			args:    []string{"--local", "my-app"},
			wantErr: "cannot use both --local and a positional argument",
		},
		{
			name:    "--local with -c",
			args:    []string{"--local", "-c", "official"},
			wantErr: "cannot use both --local and -c/--catalog",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			outBuf := &bytes.Buffer{}
			errBuf := &bytes.Buffer{}
			ioStreams := &terminal.IOStreams{Out: outBuf, ErrOut: errBuf}
			cliParams := &settings.Run{NoColor: true, BinaryName: "mycli"}
			cmd := CommandSolution(cliParams, ioStreams, "get")
			cmd.SilenceErrors = true
			cmd.SetArgs(tc.args)

			err := cmd.Execute()
			require.Error(t, err)
			assert.Equal(t, exitcode.InvalidInput, exitcode.GetCode(err))
			assert.Contains(t, errBuf.String(), tc.wantErr)
		})
	}
}

func TestListSolutions_PreReleaseAndCatalogBranches(t *testing.T) {
	tmpDir := t.TempDir()
	t.Setenv("XDG_DATA_HOME", tmpDir)

	localCat, err := catalog.NewLocalCatalogAt(
		filepath.Join(tmpDir, "scafctl", "catalog"), logr.Discard(),
	)
	require.NoError(t, err)

	for _, item := range []struct{ name, ver string }{
		{"stable-app", "1.0.0"},
		{"stable-app", "2.0.0-alpha.1"},
		{"prerelease-only", "0.1.0-beta.1"},
	} {
		ref := catalog.Reference{
			Kind:    catalog.ArtifactKindSolution,
			Name:    item.name,
			Version: semver.MustParse(item.ver),
		}
		_, storeErr := localCat.Store(context.Background(), ref,
			[]byte("apiVersion: scafctl.io/v1\nkind: Solution\nmetadata:\n  name: "+item.name+"\n  version: "+item.ver+"\nspec: {}\n"),
			nil, nil, false)
		require.NoError(t, storeErr)
	}

	t.Run("filters pre-release versions by default so 2.0.0-alpha.1 does not beat 1.0.0", func(t *testing.T) {
		outBuf := &bytes.Buffer{}
		errBuf := &bytes.Buffer{}
		ioStreams := &terminal.IOStreams{Out: outBuf, ErrOut: errBuf}
		cliParams := &settings.Run{NoColor: true, BinaryName: "mycli", Verbose: true}

		cfg := &appconfig.Config{
			Settings: appconfig.Settings{
				DefaultCatalog:         "unreachable-default",
				DisableOfficialCatalog: true,
			},
			Catalogs: []appconfig.CatalogConfig{
				{
					Name: "unreachable-default",
					Type: appconfig.CatalogTypeOCI,
					URL:  "oci://127.0.0.1:1/scafctl",
				},
			},
		}

		options := &CmdOptionsVersion{
			IOStreams:      ioStreams,
			CliParams:      cliParams,
			BinaryName:     "mycli",
			KvxOutputFlags: flags.KvxOutputFlags{Output: "json"},
		}
		ctx := appconfig.WithConfig(context.Background(), cfg)
		ctx = writer.WithWriter(ctx, writer.New(ioStreams, cliParams))

		require.NoError(t, options.ListSolutions(ctx))

		var rows []catalogItem
		require.NoError(t, json.Unmarshal(outBuf.Bytes(), &rows))
		require.Len(t, rows, 1)
		assert.Equal(t, "stable-app", rows[0].Name)
		assert.Equal(t, "1.0.0", rows[0].Version)
	})

	t.Run("configured plugin-only catalog returns empty [] without contacting registry", func(t *testing.T) {
		outBuf := &bytes.Buffer{}
		ioStreams := &terminal.IOStreams{Out: outBuf, ErrOut: &bytes.Buffer{}}
		cliParams := &settings.Run{NoColor: true, BinaryName: "mycli"}
		cfg := &appconfig.Config{
			Catalogs: []appconfig.CatalogConfig{
				{
					Name:          "plugins-only",
					Type:          appconfig.CatalogTypeOCI,
					URL:           "oci://127.0.0.1:1/plugins",
					ArtifactKinds: []string{appconfig.CatalogArtifactKindProvider},
				},
			},
		}

		options := &CmdOptionsVersion{
			IOStreams:      ioStreams,
			CliParams:      cliParams,
			BinaryName:     "mycli",
			Catalog:        "plugins-only",
			KvxOutputFlags: flags.KvxOutputFlags{Output: "json"},
		}
		ctx := appconfig.WithConfig(context.Background(), cfg)
		ctx = writer.WithWriter(ctx, writer.New(ioStreams, cliParams))

		require.NoError(t, options.ListSolutions(ctx))
		assert.Equal(t, "[]", strings.TrimSpace(outBuf.String()))
	})

	t.Run("configured catalog without OCI URL returns ConfigError", func(t *testing.T) {
		errBuf := &bytes.Buffer{}
		ioStreams := &terminal.IOStreams{Out: &bytes.Buffer{}, ErrOut: errBuf}
		cliParams := &settings.Run{NoColor: true, BinaryName: "mycli"}
		cfg := &appconfig.Config{
			Catalogs: []appconfig.CatalogConfig{
				{
					Name: "broken-cat",
					Type: appconfig.CatalogTypeOCI,
				},
			},
		}

		options := &CmdOptionsVersion{
			IOStreams:      ioStreams,
			CliParams:      cliParams,
			BinaryName:     "mycli",
			Catalog:        "broken-cat",
			KvxOutputFlags: flags.KvxOutputFlags{Output: "json"},
		}
		ctx := appconfig.WithConfig(context.Background(), cfg)
		ctx = writer.WithWriter(ctx, writer.New(ioStreams, cliParams))

		err := options.ListSolutions(ctx)
		require.Error(t, err)
		assert.Equal(t, exitcode.ConfigError, exitcode.GetCode(err))
		assert.Contains(t, errBuf.String(), "no OCI URL configured")
	})

	t.Run("invalid output format in ListSolutions returns InvalidInput", func(t *testing.T) {
		errBuf := &bytes.Buffer{}
		ioStreams := &terminal.IOStreams{Out: &bytes.Buffer{}, ErrOut: errBuf}
		cliParams := &settings.Run{NoColor: true, BinaryName: "mycli"}

		options := &CmdOptionsVersion{
			IOStreams:      ioStreams,
			CliParams:      cliParams,
			BinaryName:     "mycli",
			KvxOutputFlags: flags.KvxOutputFlags{Output: "xml"},
		}
		ctx := writer.WithWriter(context.Background(), writer.New(ioStreams, cliParams))

		err := options.ListSolutions(ctx)
		require.Error(t, err)
		assert.Equal(t, exitcode.InvalidInput, exitcode.GetCode(err))
	})
}

func BenchmarkDeduplicateAndFormatSolutions(b *testing.B) {
	artifacts := []catalog.ArtifactInfo{
		{Reference: catalog.Reference{Name: "service-c", Kind: catalog.ArtifactKindSolution, Version: semver.MustParse("1.0.0")}, Catalog: "local"},
		{Reference: catalog.Reference{Name: "service-a", Kind: catalog.ArtifactKindSolution, Version: semver.MustParse("1.1.0")}, Catalog: "local"},
		{Reference: catalog.Reference{Name: "service-a", Kind: catalog.ArtifactKindSolution, Version: semver.MustParse("1.2.0")}, Catalog: "local"},
		{Reference: catalog.Reference{Name: "service-b", Kind: catalog.ArtifactKindSolution, Version: semver.MustParse("2.0.0")}, Catalog: "official"},
	}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		_ = deduplicateAndFormatSolutions(artifacts)
	}
}

func TestListSolutions_ExcludesCachedRemoteFromLocalTier(t *testing.T) {
	tmpDir := t.TempDir()
	t.Setenv("XDG_DATA_HOME", tmpDir)

	localCat, err := catalog.NewLocalCatalogAt(
		filepath.Join(tmpDir, "scafctl", "catalog"), logr.Discard(),
	)
	require.NoError(t, err)

	storeYAML := func(ref catalog.Reference) {
		var anns map[string]string
		if ref.Remote != "" {
			anns = map[string]string{
				catalog.AnnotationSourceCanonical: ref.Remote,
				catalog.AnnotationOrigin:          "pulled from default-remote",
			}
		}
		_, storeErr := localCat.Store(context.Background(), ref,
			[]byte("apiVersion: scafctl.io/v1\nkind: Solution\nmetadata:\n  name: "+ref.Name+"\n  version: "+ref.Version.String()+"\nspec: {}\n"),
			nil, anns, false)
		require.NoError(t, storeErr)
	}

	// Local build 1.0.0 vs cached remote 2.0.0: local build must win in the local tier.
	storeYAML(catalog.Reference{
		Kind:    catalog.ArtifactKindSolution,
		Name:    "app",
		Version: semver.MustParse("1.0.0"),
	})
	storeYAML(catalog.Reference{
		Kind:    catalog.ArtifactKindSolution,
		Name:    "app",
		Version: semver.MustParse("2.0.0"),
		Remote:  "ghcr.io/example-org/scafctl",
	})

	// Stale cached remote 1.0.0 must not shadow default remote's 2.0.0.
	storeYAML(catalog.Reference{
		Kind:    catalog.ArtifactKindSolution,
		Name:    "remote-only",
		Version: semver.MustParse("1.0.0"),
		Remote:  "ghcr.io/example-org/scafctl",
	})

	const emptyConfigDigest = "sha256:44136fa355b3678a1146ad16f7e8649e94fb4fc21fe77e8310c060f61caaff8a"
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v2/":
			w.WriteHeader(http.StatusOK)
		case "/v2/_catalog":
			_, _ = w.Write([]byte(`{"repositories":["scafctl/solutions/remote-only"]}`))
		case "/v2/scafctl/solutions/remote-only/tags/list":
			_, _ = w.Write([]byte(`{"name":"scafctl/solutions/remote-only","tags":["2.0.0"]}`))
		case "/v2/scafctl/solutions/remote-only/manifests/2.0.0":
			w.Header().Set("Content-Type", "application/vnd.oci.image.manifest.v1+json")
			_, _ = w.Write([]byte(`{"schemaVersion":2,"mediaType":"application/vnd.oci.image.manifest.v1+json","config":{"mediaType":"application/vnd.scafctl.solution.config.v1+json","digest":"` + emptyConfigDigest + `","size":2},"layers":[],"annotations":{"dev.scafctl.artifact.type":"solution","dev.scafctl.artifact.name":"remote-only","org.opencontainers.image.version":"2.0.0"}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	regHost := strings.TrimPrefix(srv.URL, "https://")
	cfg := &appconfig.Config{
		Settings: appconfig.Settings{
			DefaultCatalog:         "default-remote",
			DisableOfficialCatalog: true,
		},
		Catalogs: []appconfig.CatalogConfig{
			{
				Name:     "default-remote",
				Type:     appconfig.CatalogTypeOCI,
				URL:      "oci://" + regHost + "/scafctl",
				Insecure: true,
			},
		},
	}

	outBuf := &bytes.Buffer{}
	errBuf := &bytes.Buffer{}
	ioStreams := &terminal.IOStreams{Out: outBuf, ErrOut: errBuf}
	cliParams := &settings.Run{NoColor: true, BinaryName: "mycli"}

	options := &CmdOptionsVersion{
		IOStreams:      ioStreams,
		CliParams:      cliParams,
		BinaryName:     "mycli",
		KvxOutputFlags: flags.KvxOutputFlags{Output: "json"},
	}
	ctx := redact.WithSuppressGitHubActionsMasks(context.Background())
	ctx = appconfig.WithConfig(ctx, cfg)
	ctx = writer.WithWriter(ctx, writer.New(ioStreams, cliParams))

	require.NoError(t, options.ListSolutions(ctx))

	var rows []catalogItem
	require.NoError(t, json.Unmarshal(outBuf.Bytes(), &rows))
	require.Len(t, rows, 2)

	assert.Equal(t, "app", rows[0].Name)
	assert.Equal(t, "1.0.0", rows[0].Version, "local build 1.0.0 must not be shadowed by cached remote 2.0.0")
	assert.Equal(t, "local", rows[0].Catalog)

	assert.Equal(t, "remote-only", rows[1].Name)
	assert.Equal(t, "2.0.0", rows[1].Version, "stale cached remote 1.0.0 must not hide default remote's 2.0.0")
	assert.Equal(t, "default-remote", rows[1].Catalog)

	// Explicit -c local must also exclude cached remote entries so listed versions
	// match what 'get solution <name> -c local' can inspect.
	localOutBuf := &bytes.Buffer{}
	localStreams := &terminal.IOStreams{Out: localOutBuf, ErrOut: &bytes.Buffer{}}
	localOpts := &CmdOptionsVersion{
		IOStreams:      localStreams,
		CliParams:      cliParams,
		BinaryName:     "mycli",
		Catalog:        "local",
		KvxOutputFlags: flags.KvxOutputFlags{Output: "json"},
	}
	localCtx := writer.WithWriter(ctx, writer.New(localStreams, cliParams))
	require.NoError(t, localOpts.ListSolutions(localCtx))

	var localRows []catalogItem
	require.NoError(t, json.Unmarshal(localOutBuf.Bytes(), &localRows))
	require.Len(t, localRows, 1)
	assert.Equal(t, "app", localRows[0].Name)
	assert.Equal(t, "1.0.0", localRows[0].Version, "-c local must only list locally built artifacts")
	assert.Equal(t, "local", localRows[0].Catalog)
}

func TestGetSolution_RegistryURLCatalogScope(t *testing.T) {
	tmpDir := t.TempDir()
	t.Setenv("XDG_DATA_HOME", tmpDir)

	solContent := []byte("apiVersion: scafctl.io/v1\nkind: Solution\nmetadata:\n  name: url-app\n  version: 1.0.0\n  description: Loaded via URL catalog scope\nspec:\n  resolvers:\n    env:\n      resolve:\n        with:\n          - provider: static\n            inputs:\n              value: dev\n")
	solDigest := fmt.Sprintf("sha256:%x", sha256.Sum256(solContent))
	cfgBlob := []byte(`{"kind":"solution","name":"url-app","version":"1.0.0"}`)
	cfgDigest := fmt.Sprintf("sha256:%x", sha256.Sum256(cfgBlob))
	manifestJSON := []byte(fmt.Sprintf(
		`{"schemaVersion":2,"mediaType":"application/vnd.oci.image.manifest.v1+json","config":{"mediaType":"application/vnd.scafctl.solution.config.v1+json","digest":%q,"size":%d},"layers":[{"mediaType":"application/vnd.scafctl.solution.v1+yaml","digest":%q,"size":%d}],"annotations":{"dev.scafctl.artifact.type":"solution","dev.scafctl.artifact.name":"url-app","org.opencontainers.image.version":"1.0.0"}}`,
		cfgDigest, len(cfgBlob), solDigest, len(solContent),
	))
	manifestDigest := fmt.Sprintf("sha256:%x", sha256.Sum256(manifestJSON))

	// Repository path intentionally ends in "solutions" (oci://<host>/solutions)
	// so the full OCI repository path is /v2/solutions/solutions/url-app.
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v2/":
			w.WriteHeader(http.StatusOK)
		case "/v2/solutions/solutions/url-app/tags/list":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"name":"solutions/solutions/url-app","tags":["1.0.0"]}`))
		case "/v2/solutions/solutions/url-app/manifests/1.0.0", "/v2/solutions/solutions/url-app/manifests/" + manifestDigest:
			w.Header().Set("Content-Type", "application/vnd.oci.image.manifest.v1+json")
			w.Header().Set("Docker-Content-Digest", manifestDigest)
			w.Header().Set("Content-Length", strconv.Itoa(len(manifestJSON)))
			if r.Method == http.MethodHead {
				w.WriteHeader(http.StatusOK)
				return
			}
			_, _ = w.Write(manifestJSON)
		case "/v2/solutions/solutions/url-app/blobs/" + cfgDigest:
			w.Header().Set("Content-Type", "application/vnd.scafctl.solution.config.v1+json")
			w.Header().Set("Docker-Content-Digest", cfgDigest)
			w.Header().Set("Content-Length", strconv.Itoa(len(cfgBlob)))
			_, _ = w.Write(cfgBlob)
		case "/v2/solutions/solutions/url-app/blobs/" + solDigest:
			w.Header().Set("Content-Type", "application/vnd.scafctl.solution.v1+yaml")
			w.Header().Set("Docker-Content-Digest", solDigest)
			w.Header().Set("Content-Length", strconv.Itoa(len(solContent)))
			_, _ = w.Write(solContent)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	regHost := strings.TrimPrefix(srv.URL, "https://")
	catalogURL := "oci://" + regHost + "/solutions"

	// Register the TLS test server under a different alias name ("mirror-alias")
	// so -c <catalogURL> is NOT a configured catalog alias, while SolutionFetcher
	// still reuses the Insecure TLS transport for that canonical remote ID.
	cfg := &appconfig.Config{
		Settings: appconfig.Settings{DisableOfficialCatalog: true},
		Catalogs: []appconfig.CatalogConfig{
			{
				Name:     "mirror-alias",
				Type:     appconfig.CatalogTypeOCI,
				URL:      catalogURL,
				Insecure: true,
			},
		},
	}

	outBuf := &bytes.Buffer{}
	errBuf := &bytes.Buffer{}
	ioStreams := &terminal.IOStreams{Out: outBuf, ErrOut: errBuf}
	cliParams := &settings.Run{NoColor: true, BinaryName: "mycli"}

	cmd := CommandSolution(cliParams, ioStreams, "get")
	cmd.SetArgs([]string{"url-app", "-c", catalogURL, "-o", "json"})
	ctx := redact.WithSuppressGitHubActionsMasks(context.Background())
	ctx = appconfig.WithConfig(ctx, cfg)
	ctx = writer.WithWriter(ctx, writer.New(ioStreams, cliParams))
	cmd.SetContext(ctx)

	require.NoError(t, cmd.Execute())

	var result Result
	require.NoError(t, json.Unmarshal(outBuf.Bytes(), &result))
	assert.Equal(t, "url-app", result.Name)
	assert.Equal(t, "1.0.0", result.Version)
	assert.Contains(t, result.RunCommand, "--catalog "+catalogURL)

	// Unit-check urlFallbackCatalogAliases edge cases directly.
	aliases := cmdutil.NewURLFallbackCatalogAliases(nil)
	reg, ok := aliases.RegistryForAlias("oci://registry.example.com/solutions")
	assert.True(t, ok)
	assert.Equal(t, "registry.example.com/solutions", reg)

	regHostOnly, okHost := aliases.RegistryForAlias("localhost:5000")
	assert.True(t, okHost)
	assert.Equal(t, "localhost:5000", regHostOnly)

	_, okBadScheme := aliases.RegistryForAlias("s3://bucket.example.com/solutions")
	assert.False(t, okBadScheme)

	_, okUnknown := aliases.RegistryForAlias("unknown-alias")
	assert.False(t, okUnknown)
}

func TestListSolutions_CredentialRejectionDegraded(t *testing.T) {
	t.Setenv("SCAFCTL_REGISTRY_USERNAME", "test-user")
	t.Setenv("SCAFCTL_REGISTRY_PASSWORD", "expired-secret")

	newDegradedServer := func(t *testing.T) (string, *atomic.Bool, *httptest.Server) {
		t.Helper()
		var sawCreds atomic.Bool
		indexLayer := []byte(`{"artifacts":[]}`)
		indexLayerDigest := fmt.Sprintf("sha256:%x", sha256.Sum256(indexLayer))
		emptyCfg := []byte(`{}`)
		emptyCfgDigest := fmt.Sprintf("sha256:%x", sha256.Sum256(emptyCfg))
		indexManifest := []byte(fmt.Sprintf(
			`{"schemaVersion":2,"mediaType":"application/vnd.oci.image.manifest.v1+json","config":{"mediaType":"application/vnd.oci.empty.v1+json","digest":%q,"size":%d},"layers":[{"mediaType":"application/vnd.scafctl.catalog-index.v1+json","digest":%q,"size":%d}]}`,
			emptyCfgDigest, len(emptyCfg), indexLayerDigest, len(indexLayer),
		))
		indexManifestDigest := fmt.Sprintf("sha256:%x", sha256.Sum256(indexManifest))

		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "" {
				sawCreds.Store(true)
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte(`{"errors":[{"code":"UNAUTHORIZED","message":"rejected"}]}`))
				return
			}
			if !sawCreds.Load() {
				w.Header().Set("WWW-Authenticate", `Basic realm="test"`)
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte(`{"errors":[{"code":"UNAUTHORIZED","message":"auth required"}]}`))
				return
			}
			switch r.URL.Path {
			case "/v2/":
				w.WriteHeader(http.StatusOK)
			case "/v2/scafctl/catalog-index/manifests/latest", "/v2/scafctl/catalog-index/manifests/" + indexManifestDigest:
				w.Header().Set("Content-Type", "application/vnd.oci.image.manifest.v1+json")
				w.Header().Set("Docker-Content-Digest", indexManifestDigest)
				w.Header().Set("Content-Length", strconv.Itoa(len(indexManifest)))
				if r.Method == http.MethodHead {
					w.WriteHeader(http.StatusOK)
					return
				}
				_, _ = w.Write(indexManifest)
			case "/v2/scafctl/catalog-index/blobs/" + indexLayerDigest:
				w.Header().Set("Content-Type", "application/vnd.scafctl.catalog-index.v1+json")
				w.Header().Set("Docker-Content-Digest", indexLayerDigest)
				w.Header().Set("Content-Length", strconv.Itoa(len(indexLayer)))
				_, _ = w.Write(indexLayer)
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		return strings.TrimPrefix(srv.URL, "https://"), &sawCreds, srv
	}

	t.Run("empty raw listing after rejected credentials returns CatalogError and emits [] on stdout", func(t *testing.T) {
		tmpDir := t.TempDir()
		t.Setenv("XDG_DATA_HOME", tmpDir)

		regHost, sawCreds, srv := newDegradedServer(t)
		defer srv.Close()

		cfg := &appconfig.Config{
			Settings: appconfig.Settings{
				DefaultCatalog:         "corp-remote",
				DisableOfficialCatalog: true,
			},
			Catalogs: []appconfig.CatalogConfig{
				{
					Name:     "corp-remote",
					Type:     appconfig.CatalogTypeOCI,
					URL:      "oci://" + regHost + "/scafctl",
					Insecure: true,
				},
			},
		}

		for _, explicitCat := range []string{"", "corp-remote"} {
			sawCreds.Store(false)
			outBuf := &bytes.Buffer{}
			errBuf := &bytes.Buffer{}
			ioStreams := &terminal.IOStreams{Out: outBuf, ErrOut: errBuf}
			cliParams := &settings.Run{NoColor: true, BinaryName: "mycli"}

			options := &CmdOptionsVersion{
				IOStreams:      ioStreams,
				CliParams:      cliParams,
				BinaryName:     "mycli",
				Catalog:        explicitCat,
				KvxOutputFlags: flags.KvxOutputFlags{Output: "json"},
			}
			ctx := redact.WithSuppressGitHubActionsMasks(context.Background())
			ctx = appconfig.WithConfig(ctx, cfg)
			ctx = writer.WithWriter(ctx, writer.New(ioStreams, cliParams))

			err := options.ListSolutions(ctx)
			require.Error(t, err)
			assert.Equal(t, exitcode.CatalogError, exitcode.GetCode(err))
			assert.Equal(t, "[]", strings.TrimSpace(outBuf.String()))
			assert.Contains(t, errBuf.String(), `"degraded":true`)
			assert.Contains(t, errBuf.String(), "mycli catalog login")
		}
	})

	t.Run("partial non-empty listing after rejected credentials warns on stderr and exits zero", func(t *testing.T) {
		tmpDir := t.TempDir()
		t.Setenv("XDG_DATA_HOME", tmpDir)

		localCat, err := catalog.NewLocalCatalogAt(
			filepath.Join(tmpDir, "scafctl", "catalog"), logr.Discard(),
		)
		require.NoError(t, err)
		_, err = localCat.Store(context.Background(), catalog.Reference{
			Kind:    catalog.ArtifactKindSolution,
			Name:    "local-built",
			Version: semver.MustParse("1.0.0"),
		}, []byte("apiVersion: scafctl.io/v1\nkind: Solution\nmetadata:\n  name: local-built\n  version: 1.0.0\nspec: {}\n"), nil, nil, false)
		require.NoError(t, err)

		regHost, _, srv := newDegradedServer(t)
		defer srv.Close()

		cfg := &appconfig.Config{
			Settings: appconfig.Settings{
				DefaultCatalog:         "corp-remote",
				DisableOfficialCatalog: true,
			},
			Catalogs: []appconfig.CatalogConfig{
				{
					Name:     "corp-remote",
					Type:     appconfig.CatalogTypeOCI,
					URL:      "oci://" + regHost + "/scafctl",
					Insecure: true,
				},
			},
		}

		outBuf := &bytes.Buffer{}
		errBuf := &bytes.Buffer{}
		ioStreams := &terminal.IOStreams{Out: outBuf, ErrOut: errBuf}
		cliParams := &settings.Run{NoColor: true, BinaryName: "mycli"}

		options := &CmdOptionsVersion{
			IOStreams:      ioStreams,
			CliParams:      cliParams,
			BinaryName:     "mycli",
			KvxOutputFlags: flags.KvxOutputFlags{Output: "json"},
		}
		ctx := redact.WithSuppressGitHubActionsMasks(context.Background())
		ctx = appconfig.WithConfig(ctx, cfg)
		ctx = writer.WithWriter(ctx, writer.New(ioStreams, cliParams))

		require.NoError(t, options.ListSolutions(ctx))
		assert.Contains(t, outBuf.String(), "local-built")
		assert.Contains(t, errBuf.String(), "Catalog listing is incomplete")
		assert.Contains(t, errBuf.String(), `"degraded":true`)
	})
}

func TestCommandSolution_UsageScopedActionsEmptyDefaultsAndAll(t *testing.T) {
	t.Parallel()

	const multiEntryYAML = `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: starter-suite
  displayName: Starter Suite
  version: 1.0.0
  description: Multi-entrypoint starter workflow
  usage:
    synopsis: Bootstrap and maintain repositories
    examples:
      - description: Run default bootstrap
        command: mycli run solution starter-suite --action bootstrap
      - description: Initialize repo settings
        command: mycli run action init-repo -s starter-suite -r repoName=demo
spec:
  resolvers:
    projectName:
      type: string
      description: Project identifier
      resolve:
        with:
          - provider: parameter
            inputs:
              key: projectName
              default: ""
    extraLabels:
      type: object
      description: Optional key-value labels
      resolve:
        with:
          - provider: parameter
            inputs:
              key: extraLabels
              default: {}
    extraTags:
      type: array
      description: Optional tag list
      resolve:
        with:
          - provider: parameter
            inputs:
              key: extraTags
              default: []
    repoName:
      type: string
      description: Target repository slug
      resolve:
        with:
          - provider: parameter
            inputs:
              key: repoName
    internalToken:
      type: string
      internal: true
      description: Internal override token
      resolve:
        with:
          - provider: parameter
            inputs:
              key: internalToken
              default: "none"
  workflow:
    actions:
      bootstrap:
        description: Generate base files
        dependsOn: [writeChecksum]
        provider: message
        inputs:
          message:
            expr: "_.projectName"
      writeChecksum:
        description: Write internal checksum file
        internal: true
        provider: message
        inputs:
          message:
            expr: "string(size(_.extraLabels)) + ':' + string(size(_.extraTags))"
      init-repo:
        alias: ir
        description: Configure repository settings
        explicit: true
        dependsOn: [prepareStage]
        provider: message
        inputs:
          message: "init"
      prepareStage:
        description: Prepare internal staging directory
        explicit: true
        internal: true
        provider: message
        inputs:
          message:
            expr: "_.repoName + ':' + _.internalToken"
`

	dir := t.TempDir()
	solFile := filepath.Join(dir, "solution.yaml")
	require.NoError(t, os.WriteFile(solFile, []byte(multiEntryYAML), 0o600))

	runCmd := func(args ...string) (string, string, error) {
		outBuf := &bytes.Buffer{}
		errBuf := &bytes.Buffer{}
		ioStreams := &terminal.IOStreams{Out: outBuf, ErrOut: errBuf}
		cliParams := &settings.Run{NoColor: true, BinaryName: "mycli"}
		cmd := CommandSolution(cliParams, ioStreams, "mycli/get")
		cmd.SetArgs(args)
		ctx := provider.WithWorkingDirectory(context.Background(), dir)
		ctx = writer.WithWriter(ctx, writer.New(ioStreams, cliParams))
		cmd.SetContext(ctx)
		err := cmd.Execute()
		return outBuf.String(), errBuf.String(), err
	}

	// 1. Default --usage: renders kvx static detail card; Run includes source, Examples is above Parameters/Actions,
	// empty defaults ("", {}, []) are omitted, internal steps hidden, required param retained, redundant default command omitted.
	stdout, _, err := runCmd("-f", solFile, "--usage")
	require.NoError(t, err)
	assert.Contains(t, stdout, "mycli run solution -f")
	assert.Contains(t, stdout, "repoName")
	assert.Contains(t, stdout, "required")
	assert.NotContains(t, stdout, "default: ]")
	assert.NotContains(t, stdout, "map[]")
	assert.NotContains(t, stdout, "writeChecksum")
	assert.NotContains(t, stdout, "prepareStage")
	assert.NotContains(t, stdout, "internalToken")
	assert.Contains(t, stdout, "extraLabels")
	assert.Contains(t, stdout, "projectName")

	runIdx := strings.Index(stdout, "\nRun\n")
	examplesIdx := strings.Index(stdout, "\nExamples\n")
	paramsIdx := strings.Index(stdout, "\nParameters\n")
	actionsIdx := strings.Index(stdout, "\nActions\n")
	require.Greater(t, examplesIdx, runIdx, "Examples must appear after Run")
	require.Less(t, examplesIdx, paramsIdx, "Examples must appear before Parameters")
	require.Less(t, paramsIdx, actionsIdx, "Parameters must appear before Actions")

	// 2. -a init-repo: drills into full parameter details scoped to init-repo + prepareStage.
	drillOut, _, err := runCmd("-f", solFile, "--usage", "-a", "init-repo")
	require.NoError(t, err)
	assert.Contains(t, drillOut, "mycli run action init-repo -f")
	assert.Contains(t, drillOut, "repoName")
	assert.Contains(t, drillOut, "required")
	assert.Contains(t, drillOut, "Target repository slug")
	assert.NotContains(t, drillOut, "projectName")
	assert.NotContains(t, drillOut, "internalToken")

	// 2b. -a bootstrap (non-explicit action): appends --action bootstrap and omits explicit-only repoName from Parameters.
	bootstrapDrillOut, _, err := runCmd("-f", solFile, "--usage", "-a", "bootstrap")
	require.NoError(t, err)
	assert.Contains(t, bootstrapDrillOut, "--action bootstrap")
	assert.Contains(t, bootstrapDrillOut, "projectName")
	bootstrapParamsIdx := strings.Index(bootstrapDrillOut, "\nParameters\n")
	require.Greater(t, bootstrapParamsIdx, 0)
	assert.NotContains(t, bootstrapDrillOut[bootstrapParamsIdx:], "repoName")

	// 3. --usage --all: reveals internal actions and internal parameters.
	allOut, _, err := runCmd("-f", solFile, "--usage", "--all")
	require.NoError(t, err)
	assert.Contains(t, allOut, "writeChecksum")
	assert.Contains(t, allOut, "prepareStage")
	assert.Contains(t, allOut, "[internal]")
	assert.Contains(t, allOut, "internalToken")
	assert.Contains(t, allOut, "default: none")

	// 4. -a without --usage or -i returns InvalidInput.
	_, errOut, err := runCmd("-f", solFile, "-a", "init-repo")
	require.Error(t, err)
	assert.Equal(t, exitcode.InvalidInput, exitcode.GetCode(err))
	assert.Contains(t, errOut, "cannot use -a/--action without --usage")

	// 5. Unknown -a target with --usage returns InvalidInput and omits internal actions from hint.
	_, badActErr, err := runCmd("-f", solFile, "--usage", "-a", "nonexistent")
	require.Error(t, err)
	assert.Equal(t, exitcode.InvalidInput, exitcode.GetCode(err))
	assert.Contains(t, badActErr, "bootstrap")
	assert.NotContains(t, badActErr, "prepareStage")

	// 6. Non-usage inspect mode with --all includes internal parameters in Result.Parameters.
	inspectAllJSON, _, err := runCmd("-f", solFile, "--all", "-o", "json")
	require.NoError(t, err)
	var inspectRes Result
	require.NoError(t, json.Unmarshal([]byte(inspectAllJSON), &inspectRes))
	paramNames := make([]string, 0, len(inspectRes.Parameters))
	for _, p := range inspectRes.Parameters {
		paramNames = append(paramNames, p.Name)
	}
	assert.Contains(t, paramNames, "internalToken")

	// 7. renderUsageCard strips ANSI escapes, prevents multi-line breakouts, and preserves quoted argument whitespace.
	sanBuf := &bytes.Buffer{}
	sanStreams := &terminal.IOStreams{Out: sanBuf, ErrOut: &bytes.Buffer{}}
	sanWriter := writer.New(sanStreams, &settings.Run{NoColor: true})
	require.NoError(t, renderUsageCard(sanWriter, &inspect.UsageInfo{
		Name:     "unsafe\x1b[31m-name\x1b[0m",
		Synopsis: "line1\r\ninjected",
		Run:      "mycli run solution -f '/work/my  project/solution.yaml '",
		Examples: []spec.UsageExample{
			{
				Description: "first line\nrm -rf /",
				Command:     "mycli run solution -f '/work/my  project/solution.yaml'\x1b]52;c;dGVzdA==\x07 -r msg='two  spaces'",
			},
		},
		Params: []inspect.ParamUsage{
			{
				Name:          "msg",
				Type:          "string",
				Default:       "two  spaces",
				Example:       "three   spaces",
				AllowedValues: []any{"dry  run"},
			},
		},
		Actions: []inspect.ActionUsage{
			{
				Name:    "deploy",
				Command: "mycli run solution -f '/work/my  project/solution.yaml ' -r msg='dry  run'",
			},
		},
	}))
	sanitized := sanBuf.String()
	assert.NotContains(t, sanitized, "\x1b")
	assert.Contains(t, sanitized, "unsafe-name")
	assert.Contains(t, sanitized, "msg")
	assert.Contains(t, sanitized, "deploy")
	assert.Contains(t, sanitized, "# first line rm -rf /")
	assert.NotContains(t, sanitized, "\nrm -rf /")
	assert.Contains(t, sanitized, "mycli run solution -f '/work/my  project/solution.yaml '")
	assert.Contains(t, sanitized, "mycli run solution -f '/work/my  project/solution.yaml' -r msg='two  spaces'")
	assert.Contains(t, sanitized, "default: two  spaces")
	assert.Contains(t, sanitized, "values: dry  run")

	// 8. Source path ending in ESC combined with a shell-metacharacter gate value
	// preserves balanced quoting through BuildUsage -> renderUsageCard.
	const escSolYAML = `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: esc-sol
spec:
  resolvers:
    mode:
      type: string
      resolve:
        with:
          - provider: parameter
            inputs:
              key: mode
              default: safe
  workflow:
    actions:
      probe:
        description: Probe
        when: '_.mode == "; printf CHECK; #"'
        provider: message
        inputs:
          message: ok
`
	var escSol solutionpkg.Solution
	require.NoError(t, escSol.FromYAML([]byte(escSolYAML)))
	escUsage, err := inspect.BuildUsage(context.Background(), &escSol, "/work/sol\x1b", "mycli")
	require.NoError(t, err)
	escBuf := &bytes.Buffer{}
	escWriter := writer.New(&terminal.IOStreams{Out: escBuf, ErrOut: &bytes.Buffer{}}, &settings.Run{NoColor: true})
	require.NoError(t, renderUsageCard(escWriter, escUsage))
	assert.NotContains(t, escBuf.String(), "\x1b")
	assert.NotContains(t, escBuf.String(), "$'")
	assert.Contains(t, escBuf.String(), "mycli run solution -f /work/sol")
	assert.Contains(t, escBuf.String(), shellquote.QuoteKeyValue("mode", "; printf CHECK; #"))
}

func TestBuildInspectResult_IncludesWorkflowOutputs(t *testing.T) {
	t.Parallel()

	solYAML := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: outputs-inspect
  version: 1.0.0
spec:
  workflow:
    actions:
      deploy:
        provider: message
        inputs:
          message: ok
    outputs:
      url:
        description: Deployed URL
        value:
          expr: __actions.deploy.results.message
      token:
        description: API token
        sensitive: true
        value:
          literal: secret
`
	var sol solutionpkg.Solution
	require.NoError(t, sol.FromYAML([]byte(solYAML)))

	exp := inspect.BuildSolutionExplanation(&sol)
	res := buildInspectResult(exp, &sol, "solution.yaml", "mycli")
	require.Len(t, res.WorkflowOutputs, 2)
	assert.Equal(t, "token", res.WorkflowOutputs[0].Name)
	assert.True(t, res.WorkflowOutputs[0].Sensitive)
	assert.Equal(t, "url", res.WorkflowOutputs[1].Name)
	assert.Equal(t, "Deployed URL", res.WorkflowOutputs[1].Description)
}
