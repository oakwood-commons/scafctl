// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package run

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Masterminds/semver/v3"
	"github.com/adrg/xdg"
	"github.com/go-logr/logr"
	"github.com/google/jsonschema-go/jsonschema"
	"github.com/oakwood-commons/scafctl/pkg/action"
	"github.com/oakwood-commons/scafctl/pkg/catalog"
	"github.com/oakwood-commons/scafctl/pkg/cmd/flags"
	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/logger"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/provider/builtin/messageprovider"
	"github.com/oakwood-commons/scafctl/pkg/provider/builtin/parameterprovider"
	"github.com/oakwood-commons/scafctl/pkg/provider/builtin/staticprovider"
	"github.com/oakwood-commons/scafctl/pkg/redact"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/solution/bundler"
	"github.com/oakwood-commons/scafctl/pkg/solution/execute"
	"github.com/oakwood-commons/scafctl/pkg/solution/soltesting"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	zkeyring "github.com/zalando/go-keyring"
)

// testRegistry creates a registry with built-in static provider for CLI tests
func testRegistry(providers ...provider.Provider) *provider.Registry {
	reg := provider.NewRegistry()
	_ = reg.Register(staticprovider.New())
	for _, p := range providers {
		err := reg.Register(p)
		if err != nil {
			panic(err)
		}
	}
	return reg
}

func newMockProvider(name string) provider.Provider {
	return &provider.MockProvider{
		Name: name,
	}
}

func TestCommandSolution(t *testing.T) {
	t.Parallel()

	streams, _, _ := terminal.NewTestIOStreams()
	cliParams := settings.NewCliParams()

	cmd := CommandSolution(cliParams, streams, "")

	assert.Equal(t, "solution [name[@version]] [key=value...]", cmd.Use)
	assert.NotEmpty(t, cmd.Short)

	// Verify flags exist
	flags := cmd.Flags()
	assert.NotNil(t, flags.Lookup("file"))
	assert.NotNil(t, flags.ShorthandLookup("a"))
	assert.Equal(t, "action", flags.ShorthandLookup("a").Name)
	assert.NotNil(t, flags.Lookup("resolver"))
	assert.NotNil(t, flags.Lookup("output"))
	assert.NotNil(t, flags.Lookup("resolve-all"))
	assert.NotNil(t, flags.Lookup("progress"))
	assert.NotNil(t, flags.Lookup("warn-value-size"))
	assert.NotNil(t, flags.Lookup("max-value-size"))
	assert.NotNil(t, flags.Lookup("resolver-timeout"))
	assert.NotNil(t, flags.Lookup("phase-timeout"))
	assert.NotNil(t, flags.Lookup("show-execution"))
	assert.NotNil(t, flags.Lookup("on-conflict"))
	assert.NotNil(t, flags.Lookup("backup"))
	assert.NotNil(t, flags.Lookup("detailed-exit-code"))
	assert.NotNil(t, flags.Lookup("ci-output"))
}

func TestCommandSolution_FlagDefaults(t *testing.T) {
	t.Parallel()

	streams, _, _ := terminal.NewTestIOStreams()
	cliParams := settings.NewCliParams()

	cmd := CommandSolution(cliParams, streams, "")
	flags := cmd.Flags()

	// Check defaults
	file, err := flags.GetString("file")
	require.NoError(t, err)
	assert.Empty(t, file)

	output, err := flags.GetString("output")
	require.NoError(t, err)
	assert.Equal(t, "auto", output) // Changed from "json" to "auto" for kvx integration

	interactive, err := flags.GetBool("interactive")
	require.NoError(t, err)
	assert.False(t, interactive)

	expression, err := flags.GetString("expression")
	require.NoError(t, err)
	assert.Empty(t, expression)

	progress, err := flags.GetString("progress")
	require.NoError(t, err)
	assert.Equal(t, settings.DefaultProgressMode, progress)
	require.NotNil(t, flags.Lookup("progress"))
	assert.Equal(t, "tty", flags.Lookup("progress").NoOptDefVal)

	resolveAll, err := flags.GetBool("resolve-all")
	require.NoError(t, err)
	assert.False(t, resolveAll)

	resolverTimeout, err := flags.GetDuration("resolver-timeout")
	require.NoError(t, err)
	assert.Equal(t, 30*time.Second, resolverTimeout)

	phaseTimeout, err := flags.GetDuration("phase-timeout")
	require.NoError(t, err)
	assert.Equal(t, 5*time.Minute, phaseTimeout)

	showExecution, err := flags.GetBool("show-execution")
	require.NoError(t, err)
	assert.False(t, showExecution)

	onConflict, err := flags.GetString("on-conflict")
	require.NoError(t, err)
	assert.Empty(t, onConflict)

	ciOutput, err := flags.GetString("ci-output")
	require.NoError(t, err)
	assert.Equal(t, settings.DefaultActionCIOutput, ciOutput)

	backup, err := flags.GetBool("backup")
	require.NoError(t, err)
	assert.False(t, backup)

	outputDir, err := flags.GetString("output-dir")
	require.NoError(t, err)
	assert.Empty(t, outputDir)

	noState, err := flags.GetBool("no-state")
	require.NoError(t, err)
	assert.False(t, noState)
}

func TestCommandSolution_DetailedExitCodeFlag(t *testing.T) {
	t.Parallel()

	streams, _, _ := terminal.NewTestIOStreams()

	t.Run("defaults to false when embedder default unset", func(t *testing.T) {
		t.Parallel()
		cliParams := settings.NewCliParams()
		cmd := CommandSolution(cliParams, streams, "")
		v, err := cmd.Flags().GetBool("detailed-exit-code")
		require.NoError(t, err)
		assert.False(t, v)
	})

	t.Run("flag default reflects embedder default", func(t *testing.T) {
		t.Parallel()
		cliParams := settings.NewCliParams()
		cliParams.DetailedExitCode = true
		cmd := CommandSolution(cliParams, streams, "")
		v, err := cmd.Flags().GetBool("detailed-exit-code")
		require.NoError(t, err)
		assert.True(t, v, "embedder default should seed the flag default")
	})
}

func TestSolutionOptions_getEffectiveActionConfig_OutputDir(t *testing.T) {
	t.Parallel()

	t.Run("config OutputDir used when flag not set", func(t *testing.T) {
		t.Parallel()
		appCfg := &config.Config{
			Action: config.ActionConfig{
				OutputDir: "/from/config",
			},
		}
		ctx := config.WithConfig(context.Background(), appCfg)

		opts := &SolutionOptions{}
		opts.flagsChanged = map[string]bool{}

		result := opts.getEffectiveActionConfig(ctx)
		assert.Equal(t, "/from/config", result.OutputDir)
	})

	t.Run("CLI flag set skips config OutputDir", func(t *testing.T) {
		t.Parallel()
		appCfg := &config.Config{
			Action: config.ActionConfig{
				OutputDir: "/from/config",
			},
		}
		ctx := config.WithConfig(context.Background(), appCfg)

		opts := &SolutionOptions{}
		opts.OutputDir = "/from/flag"
		opts.flagsChanged = map[string]bool{"output-dir": true}

		result := opts.getEffectiveActionConfig(ctx)
		// When flag is explicitly set, getEffectiveActionConfig does NOT
		// override with config — OutputDir stays at zero value because:
		// - result is initialized without OutputDir
		// - config override is skipped for changed flags
		// The actual CLI value (o.OutputDir) is used directly in Run().
		assert.Empty(t, result.OutputDir)
	})

	t.Run("empty config OutputDir returns empty", func(t *testing.T) {
		t.Parallel()
		appCfg := &config.Config{}
		ctx := config.WithConfig(context.Background(), appCfg)

		opts := &SolutionOptions{}
		opts.flagsChanged = map[string]bool{}

		result := opts.getEffectiveActionConfig(ctx)
		assert.Empty(t, result.OutputDir)
	})
}

func TestSolutionOptions_Run_InvalidOnConflict(t *testing.T) {
	t.Parallel()

	var stdout, stderr bytes.Buffer
	streams := &terminal.IOStreams{
		In:     nil,
		Out:    &stdout,
		ErrOut: &stderr,
	}
	cliParams := settings.NewCliParams()
	cliParams.ExitOnError = false

	opts := &SolutionOptions{
		sharedResolverOptions: sharedResolverOptions{
			IOStreams: streams,
			CliParams: cliParams,
			File:      "./testdata/basic.yaml",
		},
		OnConflict: "invalid-strategy",
	}

	lgr := logger.Get(0)
	ctx := logger.WithLogger(context.Background(), lgr)

	err := opts.Run(ctx)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "invalid --on-conflict value")
}

func TestSolutionOptions_Run_InvalidLockMode(t *testing.T) {
	t.Parallel()

	var stdout, stderr bytes.Buffer
	streams := &terminal.IOStreams{
		In:     nil,
		Out:    &stdout,
		ErrOut: &stderr,
	}
	cliParams := settings.NewCliParams()
	cliParams.ExitOnError = false

	opts := &SolutionOptions{
		sharedResolverOptions: sharedResolverOptions{
			IOStreams: streams,
			CliParams: cliParams,
			File:      "./testdata/basic.yaml",
			LockMode:  "bogus",
		},
	}

	lgr := logger.Get(0)
	ctx := logger.WithLogger(context.Background(), lgr)

	err := opts.Run(ctx)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "must be one of: strict, constrained, bestEffort")
	assert.Equal(t, exitcode.InvalidInput, exitcode.GetCode(err))
}

func TestSolutionOptions_Run_NoFile(t *testing.T) {
	t.Parallel()

	var stdout, stderr bytes.Buffer
	streams := &terminal.IOStreams{
		In:     nil,
		Out:    &stdout,
		ErrOut: &stderr,
	}
	cliParams := settings.NewCliParams()
	cliParams.ExitOnError = false // Don't exit on error in tests

	opts := &SolutionOptions{
		sharedResolverOptions: sharedResolverOptions{
			IOStreams: streams,
			CliParams: cliParams,
			File:      "", // No file specified
		},
	}

	lgr := logger.Get(0)
	ctx := logger.WithLogger(context.Background(), lgr)

	err := opts.Run(ctx)
	assert.Error(t, err)
}

func TestSolutionOptions_Run_FileNotFound(t *testing.T) {
	t.Parallel()

	var stdout, stderr bytes.Buffer
	streams := &terminal.IOStreams{
		In:     nil,
		Out:    &stdout,
		ErrOut: &stderr,
	}
	cliParams := settings.NewCliParams()
	cliParams.ExitOnError = false // Don't exit on error in tests

	opts := &SolutionOptions{
		sharedResolverOptions: sharedResolverOptions{
			IOStreams: streams,
			CliParams: cliParams,
			File:      "/nonexistent/solution.yaml",
		},
	}

	lgr := logger.Get(0)
	ctx := logger.WithLogger(context.Background(), lgr)

	err := opts.Run(ctx)
	assert.Error(t, err)
}

func TestSolutionOptions_Run_EmptySolution(t *testing.T) {
	t.Parallel()

	// Create a solution file with no resolvers and no workflow
	tmpDir := t.TempDir()
	solutionPath := filepath.Join(tmpDir, "solution.yaml")
	solutionContent := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: empty-solution
  version: 1.0.0
spec:
  resolvers: {}
`
	err := os.WriteFile(solutionPath, []byte(solutionContent), 0o600)
	require.NoError(t, err)

	var stdout, stderr bytes.Buffer
	streams := &terminal.IOStreams{
		In:     nil,
		Out:    &stdout,
		ErrOut: &stderr,
	}
	cliParams := settings.NewCliParams()
	cliParams.ExitOnError = false // Don't exit on error in tests

	opts := &SolutionOptions{
		sharedResolverOptions: sharedResolverOptions{
			IOStreams:      streams,
			CliParams:      cliParams,
			File:           solutionPath,
			KvxOutputFlags: flags.KvxOutputFlags{Output: "json"},
			registry:       testRegistry(),
		},
	}

	lgr := logger.Get(0)
	ctx := logger.WithLogger(context.Background(), lgr)

	err = opts.Run(ctx)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "no workflow defined")
	assert.Contains(t, err.Error(), "scafctl run resolver")
}

func TestCalculateValueSize(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		value   any
		minSize int64
		maxSize int64
	}{
		{
			name:    "string",
			value:   "hello",
			minSize: 5,
			maxSize: 10,
		},
		{
			name:    "number",
			value:   42,
			minSize: 1,
			maxSize: 5,
		},
		{
			name:    "empty map",
			value:   map[string]any{},
			minSize: 1,
			maxSize: 5,
		},
		{
			name:    "map with values",
			value:   map[string]any{"key": "value"},
			minSize: 10,
			maxSize: 30,
		},
		{
			name:    "array",
			value:   []any{1, 2, 3},
			minSize: 3,
			maxSize: 15,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			size := execute.CalculateValueSize(tt.value)
			assert.GreaterOrEqual(t, size, tt.minSize)
			assert.LessOrEqual(t, size, tt.maxSize)
		})
	}
}

func TestValidOutputTypes(t *testing.T) {
	t.Parallel()

	assert.Contains(t, ValidOutputTypes, "tree")
	assert.Contains(t, ValidOutputTypes, "json")
	assert.Contains(t, ValidOutputTypes, "yaml")
	assert.Contains(t, ValidOutputTypes, "quiet")
}

func TestExitCodes(t *testing.T) {
	t.Parallel()

	assert.Equal(t, 0, exitcode.Success)
	assert.Equal(t, 1, exitcode.GeneralError)
	assert.Equal(t, 2, exitcode.ValidationFailed)
	assert.Equal(t, 3, exitcode.InvalidInput)
	assert.Equal(t, 4, exitcode.FileNotFound)
	assert.Equal(t, 6, exitcode.ActionFailed)
}

// CLI Scenario Tests - Phase 6 Testing & Validation

func TestSolutionOptions_Run_StdinInput_NoWorkflow(t *testing.T) {
	t.Parallel()

	solutionContent := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: stdin-solution
  version: 1.0.0
spec:
  resolvers:
    greeting:
      resolve:
        with:
          - provider: static
            inputs:
              value: hello-from-stdin
`
	var stdout, stderr bytes.Buffer
	streams := &terminal.IOStreams{
		In:     io.NopCloser(bytes.NewBufferString(solutionContent)),
		Out:    &stdout,
		ErrOut: &stderr,
	}
	cliParams := settings.NewCliParams()
	cliParams.ExitOnError = false

	opts := &SolutionOptions{
		sharedResolverOptions: sharedResolverOptions{
			IOStreams:       streams,
			CliParams:       cliParams,
			File:            "-", // stdin indicator
			KvxOutputFlags:  flags.KvxOutputFlags{Output: "json"},
			ResolverTimeout: 30 * time.Second,
			PhaseTimeout:    5 * time.Minute,
			registry:        testRegistry(),
		},
	}

	lgr := logger.Get(0)
	ctx := logger.WithLogger(context.Background(), lgr)

	err := opts.Run(ctx)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "no workflow defined")
	assert.Contains(t, err.Error(), "scafctl run resolver")
}

func TestSolutionOptions_Run_YAMLOutput_NoWorkflow(t *testing.T) {
	t.Parallel()

	tmpDir := t.TempDir()
	solutionPath := filepath.Join(tmpDir, "solution.yaml")
	solutionContent := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: yaml-output-test
  version: 1.0.0
spec:
  resolvers:
    test:
      resolve:
        with:
          - provider: static
            inputs:
              value: yaml-test-value
`
	err := os.WriteFile(solutionPath, []byte(solutionContent), 0o600)
	require.NoError(t, err)

	var stdout, stderr bytes.Buffer
	streams := &terminal.IOStreams{
		In:     nil,
		Out:    &stdout,
		ErrOut: &stderr,
	}
	cliParams := settings.NewCliParams()
	cliParams.ExitOnError = false

	opts := &SolutionOptions{
		sharedResolverOptions: sharedResolverOptions{
			IOStreams:       streams,
			CliParams:       cliParams,
			File:            solutionPath,
			KvxOutputFlags:  flags.KvxOutputFlags{Output: "yaml"},
			ResolverTimeout: 30 * time.Second,
			PhaseTimeout:    5 * time.Minute,
			registry:        testRegistry(),
		},
	}

	lgr := logger.Get(0)
	ctx := logger.WithLogger(context.Background(), lgr)

	err = opts.Run(ctx)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "no workflow defined")
}

func TestSolutionOptions_Run_QuietOutput_NoWorkflow(t *testing.T) {
	t.Parallel()

	tmpDir := t.TempDir()
	solutionPath := filepath.Join(tmpDir, "solution.yaml")
	solutionContent := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: quiet-output-test
  version: 1.0.0
spec:
  resolvers:
    test:
      resolve:
        with:
          - provider: static
            inputs:
              value: quiet-test-value
`
	err := os.WriteFile(solutionPath, []byte(solutionContent), 0o600)
	require.NoError(t, err)

	var stdout, stderr bytes.Buffer
	streams := &terminal.IOStreams{
		In:     nil,
		Out:    &stdout,
		ErrOut: &stderr,
	}
	cliParams := settings.NewCliParams()
	cliParams.ExitOnError = false

	opts := &SolutionOptions{
		sharedResolverOptions: sharedResolverOptions{
			IOStreams:       streams,
			CliParams:       cliParams,
			File:            solutionPath,
			KvxOutputFlags:  flags.KvxOutputFlags{Output: "quiet"},
			ResolverTimeout: 30 * time.Second,
			PhaseTimeout:    5 * time.Minute,
			registry:        testRegistry(),
		},
	}

	lgr := logger.Get(0)
	ctx := logger.WithLogger(context.Background(), lgr)

	err = opts.Run(ctx)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "no workflow defined")
}

// testRegistryWithParameters creates a registry with static and parameter providers
func testRegistryWithParameters() *provider.Registry {
	reg := provider.NewRegistry()
	_ = reg.Register(staticprovider.New())
	_ = reg.Register(parameterprovider.NewParameterProvider())
	return reg
}

func TestSolutionOptions_Run_ParameterFromFile_NoWorkflow(t *testing.T) {
	t.Parallel()

	tmpDir := t.TempDir()

	// Create parameter file
	paramsPath := filepath.Join(tmpDir, "params.yaml")
	paramsContent := `environment: production
region: us-west-2
`
	err := os.WriteFile(paramsPath, []byte(paramsContent), 0o600)
	require.NoError(t, err)

	// Create solution that uses parameter provider to access CLI params but has no workflow
	solutionPath := filepath.Join(tmpDir, "solution.yaml")
	solutionContent := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: params-file-test
  version: 1.0.0
spec:
  resolvers:
    env:
      resolve:
        with:
          - provider: parameter
            inputs:
              key: environment
    region:
      resolve:
        with:
          - provider: parameter
            inputs:
              key: region
`
	err = os.WriteFile(solutionPath, []byte(solutionContent), 0o600)
	require.NoError(t, err)

	var stdout, stderr bytes.Buffer
	streams := &terminal.IOStreams{
		In:     nil,
		Out:    &stdout,
		ErrOut: &stderr,
	}
	cliParams := settings.NewCliParams()
	cliParams.ExitOnError = false

	opts := &SolutionOptions{
		sharedResolverOptions: sharedResolverOptions{
			IOStreams:       streams,
			CliParams:       cliParams,
			File:            solutionPath,
			KvxOutputFlags:  flags.KvxOutputFlags{Output: "json"},
			ResolverParams:  []string{"@" + paramsPath},
			ResolverTimeout: 30 * time.Second,
			PhaseTimeout:    5 * time.Minute,
			registry:        testRegistryWithParameters(),
		},
	}

	lgr := logger.Get(0)
	ctx := logger.WithLogger(context.Background(), lgr)

	err = opts.Run(ctx)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "no workflow defined")
}

func TestSolutionOptions_Run_ParameterKeyValue_NoWorkflow(t *testing.T) {
	t.Parallel()

	tmpDir := t.TempDir()
	solutionPath := filepath.Join(tmpDir, "solution.yaml")
	solutionContent := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: params-kv-test
  version: 1.0.0
spec:
  resolvers:
    app:
      resolve:
        with:
          - provider: parameter
            inputs:
              key: app_name
`
	err := os.WriteFile(solutionPath, []byte(solutionContent), 0o600)
	require.NoError(t, err)

	var stdout, stderr bytes.Buffer
	streams := &terminal.IOStreams{
		In:     nil,
		Out:    &stdout,
		ErrOut: &stderr,
	}
	cliParams := settings.NewCliParams()
	cliParams.ExitOnError = false

	opts := &SolutionOptions{
		sharedResolverOptions: sharedResolverOptions{
			IOStreams:       streams,
			CliParams:       cliParams,
			File:            solutionPath,
			KvxOutputFlags:  flags.KvxOutputFlags{Output: "json"},
			ResolverParams:  []string{"app_name=my-application"},
			ResolverTimeout: 30 * time.Second,
			PhaseTimeout:    5 * time.Minute,
			registry:        testRegistryWithParameters(),
		},
	}

	lgr := logger.Get(0)
	ctx := logger.WithLogger(context.Background(), lgr)

	err = opts.Run(ctx)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "no workflow defined")
}

func TestSolutionOptions_Run_SensitiveRedaction_NoWorkflow(t *testing.T) {
	t.Parallel()

	tmpDir := t.TempDir()
	solutionPath := filepath.Join(tmpDir, "solution.yaml")
	solutionContent := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: sensitive-test
  version: 1.0.0
spec:
  resolvers:
    secret:
      sensitive: true
      resolve:
        with:
          - provider: static
            inputs:
              value: super-secret-password
    public:
      resolve:
        with:
          - provider: static
            inputs:
              value: public-data
`
	err := os.WriteFile(solutionPath, []byte(solutionContent), 0o600)
	require.NoError(t, err)

	var stdout, stderr bytes.Buffer
	streams := &terminal.IOStreams{
		In:     nil,
		Out:    &stdout,
		ErrOut: &stderr,
	}
	cliParams := settings.NewCliParams()
	cliParams.ExitOnError = false

	opts := &SolutionOptions{
		sharedResolverOptions: sharedResolverOptions{
			IOStreams:       streams,
			CliParams:       cliParams,
			File:            solutionPath,
			KvxOutputFlags:  flags.KvxOutputFlags{Output: "json"},
			ResolverTimeout: 30 * time.Second,
			PhaseTimeout:    5 * time.Minute,
			registry:        testRegistry(),
		},
	}

	lgr := logger.Get(0)
	ctx := logger.WithLogger(context.Background(), lgr)

	err = opts.Run(ctx)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "no workflow defined")
}

func TestSolutionOptions_Run_MaxValueSizeExceeded_NoWorkflow(t *testing.T) {
	t.Parallel()

	tmpDir := t.TempDir()
	solutionPath := filepath.Join(tmpDir, "solution.yaml")
	solutionContent := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: max-size-test
  version: 1.0.0
spec:
  resolvers:
    large:
      resolve:
        with:
          - provider: static
            inputs:
              value: "this-is-a-very-long-value"
`
	err := os.WriteFile(solutionPath, []byte(solutionContent), 0o600)
	require.NoError(t, err)

	var stdout, stderr bytes.Buffer
	streams := &terminal.IOStreams{
		In:     nil,
		Out:    &stdout,
		ErrOut: &stderr,
	}
	cliParams := settings.NewCliParams()
	cliParams.ExitOnError = false

	opts := &SolutionOptions{
		sharedResolverOptions: sharedResolverOptions{
			IOStreams:       streams,
			CliParams:       cliParams,
			File:            solutionPath,
			KvxOutputFlags:  flags.KvxOutputFlags{Output: "json"},
			MaxValueSize:    10, // Very small limit to trigger error
			ResolverTimeout: 30 * time.Second,
			PhaseTimeout:    5 * time.Minute,
			registry:        testRegistry(),
		},
	}

	lgr := logger.Get(0)
	ctx := logger.WithLogger(context.Background(), lgr)

	// Should error about no workflow, not about max value size
	err = opts.Run(ctx)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "no workflow defined")
}

func TestSolutionOptions_Run_InvalidOutputFormat(t *testing.T) {
	t.Parallel()

	// Use a solution with a workflow so we don't hit "no workflow" error first
	tmpDir := t.TempDir()
	solutionPath := filepath.Join(tmpDir, "solution.yaml")
	solutionContent := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: invalid-output-test
  version: 1.0.0
spec:
  resolvers: {}
  workflow:
    actions:
      greet:
        use: static
        inputs:
          value: hello
`
	err := os.WriteFile(solutionPath, []byte(solutionContent), 0o600)
	require.NoError(t, err)

	streams, _, _ := terminal.NewTestIOStreams()
	cliParams := settings.NewCliParams()
	cliParams.ExitOnError = false

	cmd := CommandSolution(cliParams, streams, "")
	cmd.SetArgs([]string{"-f", solutionPath, "-o", "invalid"})

	// Invalid output format should produce an error
	err = cmd.Execute()
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "invalid")
}

func TestSolutionOptions_Run_ShowExecution_NoWorkflow(t *testing.T) {
	// Solutions without workflows should error even with --show-execution
	t.Parallel()

	tmpDir := t.TempDir()
	solutionPath := filepath.Join(tmpDir, "solution.yaml")
	solutionContent := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: show-execution-test
  version: 1.0.0
spec:
  resolvers:
    greeting:
      resolve:
        with:
          - provider: static
            inputs:
              value: hello
`
	err := os.WriteFile(solutionPath, []byte(solutionContent), 0o600)
	require.NoError(t, err)

	var stdout bytes.Buffer
	streams := &terminal.IOStreams{
		In:     nil,
		Out:    &stdout,
		ErrOut: &bytes.Buffer{},
	}
	cliParams := settings.NewCliParams()
	cliParams.ExitOnError = false

	opts := &SolutionOptions{
		sharedResolverOptions: sharedResolverOptions{
			IOStreams:       streams,
			CliParams:       cliParams,
			File:            solutionPath,
			KvxOutputFlags:  flags.KvxOutputFlags{Output: "json"},
			ResolverTimeout: 30 * time.Second,
			PhaseTimeout:    5 * time.Minute,
			registry:        testRegistry(),
		},
		ShowExecution: true,
	}

	lgr := logger.Get(0)
	ctx := logger.WithLogger(context.Background(), lgr)

	err = opts.Run(ctx)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "no workflow defined")
	assert.Contains(t, err.Error(), "scafctl run resolver")
}

func TestSolutionOptions_Run_NoShowExecution_NoWorkflow(t *testing.T) {
	t.Parallel()

	tmpDir := t.TempDir()
	solutionPath := filepath.Join(tmpDir, "solution.yaml")
	solutionContent := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: no-show-execution-test
  version: 1.0.0
spec:
  resolvers:
    greeting:
      resolve:
        with:
          - provider: static
            inputs:
              value: hello
`
	err := os.WriteFile(solutionPath, []byte(solutionContent), 0o600)
	require.NoError(t, err)

	var stdout bytes.Buffer
	streams := &terminal.IOStreams{
		In:     nil,
		Out:    &stdout,
		ErrOut: &bytes.Buffer{},
	}
	cliParams := settings.NewCliParams()
	cliParams.ExitOnError = false

	opts := &SolutionOptions{
		sharedResolverOptions: sharedResolverOptions{
			IOStreams:       streams,
			CliParams:       cliParams,
			File:            solutionPath,
			KvxOutputFlags:  flags.KvxOutputFlags{Output: "json"},
			ResolverTimeout: 30 * time.Second,
			PhaseTimeout:    5 * time.Minute,
			registry:        testRegistry(),
		},
		ShowExecution: false,
	}

	lgr := logger.Get(0)
	ctx := logger.WithLogger(context.Background(), lgr)

	err = opts.Run(ctx)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "no workflow defined")
}

func TestSolutionOptions_resolveOutputDir(t *testing.T) {
	t.Parallel()

	t.Run("empty output dir returns empty string", func(t *testing.T) {
		t.Parallel()
		opts := &SolutionOptions{}
		result, err := opts.resolveOutputDir(context.Background(), false)
		require.NoError(t, err)
		assert.Empty(t, result)
	})

	t.Run("resolves to absolute path and creates directory", func(t *testing.T) {
		t.Parallel()
		tmpDir := t.TempDir()
		target := filepath.Join(tmpDir, "new-output")

		opts := &SolutionOptions{}
		opts.OutputDir = target
		result, err := opts.resolveOutputDir(context.Background(), false)
		require.NoError(t, err)
		assert.Equal(t, target, result)

		info, statErr := os.Stat(target)
		require.NoError(t, statErr)
		assert.True(t, info.IsDir())
	})

	t.Run("dry run resolves path without creating directory", func(t *testing.T) {
		t.Parallel()
		tmpDir := t.TempDir()
		target := filepath.Join(tmpDir, "dryrun-no-create")

		opts := &SolutionOptions{}
		opts.OutputDir = target
		result, err := opts.resolveOutputDir(context.Background(), true)
		require.NoError(t, err)
		assert.Equal(t, target, result)

		_, statErr := os.Stat(target)
		assert.True(t, os.IsNotExist(statErr), "directory should not be created in dry-run mode")
	})
}

func TestSolutionOptions_resolveOutputDir_HomeExpansion(t *testing.T) {
	zkeyring.MockInit()
	t.Cleanup(zkeyring.MockRestore)

	fakeHome := t.TempDir()
	t.Setenv("HOME", fakeHome)
	t.Setenv("USERPROFILE", fakeHome)

	opts := &SolutionOptions{}
	opts.OutputDir = "~/labs"
	result, err := opts.resolveOutputDir(context.Background(), false)
	require.NoError(t, err)
	expected := filepath.Join(fakeHome, "labs")
	assert.Equal(t, expected, result)

	info, statErr := os.Stat(expected)
	require.NoError(t, statErr)
	assert.True(t, info.IsDir())
	assert.Equal(t, os.FileMode(0o750), info.Mode().Perm())
}

func TestSolutionOptions_Run_VerboseWithoutDryRun(t *testing.T) {
	t.Parallel()

	tmpDir := t.TempDir()
	solutionPath := filepath.Join(tmpDir, "solution.yaml")
	solutionContent := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: verbose-test
  version: 1.0.0
spec:
  resolvers:
    val:
      type: string
      resolve:
        with:
          - provider: static
            inputs:
              value: hello
  workflow:
    actions:
      greet:
        provider: static
        inputs:
          value: world
`
	err := os.WriteFile(solutionPath, []byte(solutionContent), 0o600)
	require.NoError(t, err)

	var stdout bytes.Buffer
	streams := &terminal.IOStreams{
		In:     nil,
		Out:    &stdout,
		ErrOut: &bytes.Buffer{},
	}
	cliParams := settings.NewCliParams()
	cliParams.ExitOnError = false

	opts := &SolutionOptions{
		sharedResolverOptions: sharedResolverOptions{
			IOStreams:       streams,
			CliParams:       cliParams,
			File:            solutionPath,
			KvxOutputFlags:  flags.KvxOutputFlags{Output: "json"},
			ResolverTimeout: 30 * time.Second,
			PhaseTimeout:    5 * time.Minute,
			registry:        testRegistry(),
		},
		Verbose: true, // --verbose without --dry-run should not warn
	}

	lgr := logger.Get(0)
	ctx := logger.WithLogger(context.Background(), lgr)
	w := writer.New(streams, cliParams)
	ctx = writer.WithWriter(ctx, w)

	// Run may error (action timeout etc) — we care that no warning is emitted
	_ = opts.Run(ctx)

	output := stdout.String()
	assert.NotContains(t, output, "--verbose has no effect")
}

func BenchmarkSolutionOptions_resolveOutputDir(b *testing.B) {
	tmpDir := b.TempDir()
	target := filepath.Join(tmpDir, "bench-output")
	opts := &SolutionOptions{}
	opts.OutputDir = target

	// Create once so the benchmark measures the resolve path, not mkdir
	_ = os.MkdirAll(target, 0o700)
	b.ResetTimer()
	for b.Loop() {
		_, _ = opts.resolveOutputDir(context.Background(), false)
	}
}

func TestWriteVerboseActionStatus(t *testing.T) {
	t.Parallel()

	now := time.Now()
	end := now.Add(1 * time.Second)

	tests := []struct {
		name     string
		result   *action.ActionResult
		contains string
	}{
		{
			name: "succeeded",
			result: &action.ActionResult{
				Status:    action.StatusSucceeded,
				StartTime: &now,
				EndTime:   &end,
			},
			contains: "✓ test-action",
		},
		{
			name: "skipped",
			result: &action.ActionResult{
				Status:     action.StatusSkipped,
				SkipReason: action.SkipReasonCondition,
			},
			contains: "○ test-action (skipped: condition)",
		},
		{
			name: "failed",
			result: &action.ActionResult{
				Status: action.StatusFailed,
				Error:  "something broke",
			},
			contains: "✗ test-action (failed: something broke)",
		},
		{
			name: "timeout",
			result: &action.ActionResult{
				Status: action.StatusTimeout,
			},
			contains: "✗ test-action (timeout)",
		},
		{
			name: "cancelled",
			result: &action.ActionResult{
				Status: action.StatusCancelled,
			},
			contains: "○ test-action (cancelled)",
		},
		{
			name: "pending ignored",
			result: &action.ActionResult{
				Status: action.StatusPending,
			},
			contains: "",
		},
		{
			name: "running ignored",
			result: &action.ActionResult{
				Status: action.StatusRunning,
			},
			contains: "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			var stderr bytes.Buffer
			streams := &terminal.IOStreams{
				In:     nil,
				Out:    &bytes.Buffer{},
				ErrOut: &stderr,
			}
			cliParams := settings.NewCliParams()
			w := writer.New(streams, cliParams)
			opts := &SolutionOptions{}

			opts.writeVerboseActionStatus(w, "test-action", tt.result)

			if tt.contains == "" {
				assert.Empty(t, stderr.String())
			} else {
				assert.Contains(t, stderr.String(), tt.contains)
			}
		})
	}
}

func BenchmarkWriteVerboseActionStatus(b *testing.B) {
	now := time.Now()
	end := now.Add(1 * time.Second)
	ar := &action.ActionResult{
		Status:    action.StatusSucceeded,
		StartTime: &now,
		EndTime:   &end,
	}

	streams := &terminal.IOStreams{
		In:     nil,
		Out:    io.Discard,
		ErrOut: io.Discard,
	}
	cliParams := settings.NewCliParams()
	w := writer.New(streams, cliParams)
	opts := &SolutionOptions{}

	b.ResetTimer()
	for b.Loop() {
		opts.writeVerboseActionStatus(w, "bench-action", ar)
	}
}

func TestSolutionOptions_Run_ForceOverridesOnConflict(t *testing.T) {
	t.Parallel()

	var stdout, stderr bytes.Buffer
	streams := &terminal.IOStreams{
		In:     nil,
		Out:    &stdout,
		ErrOut: &stderr,
	}
	cliParams := settings.NewCliParams()
	cliParams.ExitOnError = false

	opts := &SolutionOptions{
		sharedResolverOptions: sharedResolverOptions{
			IOStreams: streams,
			CliParams: cliParams,
			File:      "/nonexistent/solution.yaml",
		},
		Force: true,
	}

	lgr := logger.Get(0)
	ctx := logger.WithLogger(context.Background(), lgr)

	// Will fail for missing file, but Force should have set OnConflict
	_ = opts.Run(ctx)
	assert.Equal(t, "skip-unchanged", opts.OnConflict)
}

func TestCommandSolution_ForceAndActionFlags(t *testing.T) {
	t.Parallel()

	streams, _, _ := terminal.NewTestIOStreams()
	cliParams := settings.NewCliParams()

	cmd := CommandSolution(cliParams, streams, "")
	flags := cmd.Flags()

	// Verify --force flag exists with correct default
	forceFlag := flags.Lookup("force")
	require.NotNil(t, forceFlag)
	assert.Equal(t, "false", forceFlag.DefValue)

	// Verify --action flag exists
	actionFlag := flags.Lookup("action")
	require.NotNil(t, actionFlag)
}

func TestSolutionOptions_Run_ActionFlagScopesResolversAndResolveAll(t *testing.T) {
	t.Parallel()

	solYAML := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: solution-action-scoped
  version: 1.0.0
spec:
  resolvers:
    broken:
      resolve:
        with:
          - provider: broken-from
  workflow:
    actions:
      clean:
        provider: message
        inputs:
          message: "echo clean"
      deploy:
        provider: message
        inputs:
          message:
            rslvr: broken
`

	t.Run("--action clean executes 0 resolvers and skips broken resolver", func(t *testing.T) {
		t.Parallel()
		tmpDir := t.TempDir()
		solPath := filepath.Join(tmpDir, "solution.yaml")
		require.NoError(t, os.WriteFile(solPath, []byte(solYAML), 0o600))

		var brokenCalls atomic.Int32
		var stdout, stderr bytes.Buffer
		cliParams := settings.NewCliParams()
		cliParams.ExitOnError = false
		streams := &terminal.IOStreams{Out: &stdout, ErrOut: &stderr}

		opts := &SolutionOptions{
			ActionNames:   []string{"clean"},
			ActionTimeout: 10 * time.Second,
			ShowExecution: true,
			sharedResolverOptions: sharedResolverOptions{
				IOStreams:       streams,
				CliParams:       cliParams,
				File:            solPath,
				KvxOutputFlags:  flags.KvxOutputFlags{Output: "json"},
				ResolverTimeout: 10 * time.Second,
				PhaseTimeout:    30 * time.Second,
				registry: actionScopedTestRegistry(
					newCountingFailResolverProvider(&brokenCalls),
				),
			},
		}

		w := writer.New(streams, cliParams)
		ctx := writer.WithWriter(logger.WithLogger(context.Background(), logger.Get(0)), w)
		require.NoError(t, opts.Run(ctx))
		assert.Zero(t, brokenCalls.Load())
		assert.Contains(t, stdout.String(), `"resolverCount": 0`)
	})

	t.Run("--action clean --resolve-all executes all resolvers and fails on broken", func(t *testing.T) {
		t.Parallel()
		tmpDir := t.TempDir()
		solPath := filepath.Join(tmpDir, "solution.yaml")
		require.NoError(t, os.WriteFile(solPath, []byte(solYAML), 0o600))

		var brokenCalls atomic.Int32
		var stdout, stderr bytes.Buffer
		cliParams := settings.NewCliParams()
		cliParams.ExitOnError = false
		streams := &terminal.IOStreams{Out: &stdout, ErrOut: &stderr}

		opts := &SolutionOptions{
			ActionNames:   []string{"clean"},
			ActionTimeout: 10 * time.Second,
			sharedResolverOptions: sharedResolverOptions{
				IOStreams:       streams,
				CliParams:       cliParams,
				File:            solPath,
				ResolveAll:      true,
				KvxOutputFlags:  flags.KvxOutputFlags{Output: "json"},
				ResolverTimeout: 10 * time.Second,
				PhaseTimeout:    30 * time.Second,
				registry: actionScopedTestRegistry(
					newCountingFailResolverProvider(&brokenCalls),
				),
			},
		}

		w := writer.New(streams, cliParams)
		ctx := writer.WithWriter(logger.WithLogger(context.Background(), logger.Get(0)), w)
		err := opts.Run(ctx)
		require.Error(t, err)
		assert.Equal(t, int32(1), brokenCalls.Load())
	})

	t.Run("--action clean --dry-run skips broken resolver", func(t *testing.T) {
		t.Parallel()
		tmpDir := t.TempDir()
		solPath := filepath.Join(tmpDir, "solution.yaml")
		require.NoError(t, os.WriteFile(solPath, []byte(solYAML), 0o600))

		var brokenCalls atomic.Int32
		var stdout, stderr bytes.Buffer
		cliParams := settings.NewCliParams()
		cliParams.ExitOnError = false
		streams := &terminal.IOStreams{Out: &stdout, ErrOut: &stderr}

		opts := &SolutionOptions{
			ActionNames:   []string{"clean"},
			ActionTimeout: 10 * time.Second,
			DryRun:        true,
			sharedResolverOptions: sharedResolverOptions{
				IOStreams:       streams,
				CliParams:       cliParams,
				File:            solPath,
				KvxOutputFlags:  flags.KvxOutputFlags{Output: "json"},
				ResolverTimeout: 10 * time.Second,
				PhaseTimeout:    30 * time.Second,
				registry: actionScopedTestRegistry(
					newCountingFailResolverProvider(&brokenCalls),
				),
			},
		}

		w := writer.New(streams, cliParams)
		ctx := writer.WithWriter(logger.WithLogger(context.Background(), logger.Get(0)), w)
		require.NoError(t, opts.Run(ctx))
		assert.Zero(t, brokenCalls.Load())
	})
}

func TestSolutionOptions_Run_InvalidCIOutput(t *testing.T) {
	t.Parallel()

	var stdout, stderr bytes.Buffer
	streams := &terminal.IOStreams{Out: &stdout, ErrOut: &stderr}
	cliParams := settings.NewCliParams()
	cliParams.ExitOnError = false

	opts := &SolutionOptions{
		CIOutput: "invalid-ci",
		sharedResolverOptions: sharedResolverOptions{
			IOStreams: streams,
			CliParams: cliParams,
			File:      "./testdata/basic.yaml",
		},
	}

	lgr := logger.Get(0)
	ctx := writer.WithWriter(logger.WithLogger(context.Background(), lgr), writer.New(streams, cliParams))
	err := opts.Run(ctx)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "invalid CI output mode")
	assert.Equal(t, exitcode.InvalidInput, exitcode.GetCode(err))
}

func TestSolutionOptions_getEffectiveActionConfig_CIOutputPrecedence(t *testing.T) {
	t.Parallel()

	appCfg := &config.Config{
		Action: config.ActionConfig{
			CIOutput: "none",
		},
	}
	ctx := config.WithConfig(context.Background(), appCfg)

	opts := &SolutionOptions{CIOutput: "auto"}
	opts.flagsChanged = map[string]bool{}
	assert.Equal(t, "none", opts.getEffectiveActionConfig(ctx).CIOutput)

	optsFlag := &SolutionOptions{CIOutput: "github-actions"}
	optsFlag.flagsChanged = map[string]bool{"ci-output": true}
	assert.Equal(t, "github-actions", optsFlag.getEffectiveActionConfig(ctx).CIOutput)

	badCfgCtx := config.WithConfig(context.Background(), &config.Config{
		Action: config.ActionConfig{
			DefaultTimeout: "bad-duration",
			CIOutput:       "none",
		},
	})
	optsFallback := &SolutionOptions{CIOutput: "auto"}
	optsFallback.flagsChanged = map[string]bool{}
	assert.Equal(t, "auto", optsFallback.getEffectiveActionConfig(badCfgCtx).CIOutput)
}

func TestCommandSolution_PositionalParamsActionShorthandAndValidation(t *testing.T) {
	t.Parallel()

	t.Run("executes with positional key=value and -a shorthand", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		solPath := filepath.Join(dir, "solution.yaml")
		solYAML := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: param-sol
  version: 1.0.0
spec:
  resolvers:
    env:
      type: string
      resolve:
        with:
          - provider: parameter
            inputs:
              key: env
              default: dev
  workflow:
    actions:
      greet:
        provider: static
        inputs:
          value:
            rslvr: env
      other:
        provider: static
        inputs:
          value: skipped
`
		require.NoError(t, os.WriteFile(solPath, []byte(solYAML), 0o600))

		var stdout, stderr bytes.Buffer
		streams := &terminal.IOStreams{Out: &stdout, ErrOut: &stderr}
		cliParams := settings.NewCliParams()
		cliParams.ExitOnError = false

		cmd := CommandSolution(cliParams, streams, "scafctl/run")
		cmd.SetArgs([]string{"-f", solPath, "-a", "greet", "env=production", "-o", "json"})
		ctx := writer.WithWriter(logger.WithLogger(context.Background(), logger.Get(0)), writer.New(streams, cliParams))
		cmd.SetContext(ctx)

		require.NoError(t, cmd.Execute(), stderr.String())
		assert.Contains(t, stdout.String(), "greet")
		assert.NotContains(t, stdout.String(), `"other"`)
	})

	t.Run("rejects multiple positional bare names with -a hint and embedder name", func(t *testing.T) {
		t.Parallel()
		streams, _, errBuf := terminal.NewTestIOStreams()
		cliParams := settings.NewCliParams()
		cliParams.BinaryName = "mycli"
		cliParams.ExitOnError = false

		cmd := CommandSolution(cliParams, streams, "mycli/run")
		cmd.SetArgs([]string{"my-app", "init-repo"})
		err := cmd.Execute()
		require.Error(t, err)
		assert.Equal(t, exitcode.InvalidInput, exitcode.GetCode(err))
		assert.Contains(t, err.Error()+errBuf.String(), "mycli run solution my-app -a init-repo")
	})

	t.Run("rejects -f with multiple bare positional words without bogus catalog hint", func(t *testing.T) {
		t.Parallel()
		streams, _, errBuf := terminal.NewTestIOStreams()
		cliParams := settings.NewCliParams()
		cliParams.BinaryName = "mycli"
		cliParams.ExitOnError = false

		cmd := CommandSolution(cliParams, streams, "mycli/run")
		cmd.SetArgs([]string{"-f", "./solution.yaml", "lint", "test"})
		err := cmd.Execute()
		require.Error(t, err)
		assert.Equal(t, exitcode.InvalidInput, exitcode.GetCode(err))
		assert.Contains(t, err.Error()+errBuf.String(), "cannot use both -f/--file and a positional argument")
		assert.NotContains(t, err.Error()+errBuf.String(), "run solution lint -a test")
	})

	t.Run("rejects local path positional before -a hint", func(t *testing.T) {
		t.Parallel()
		streams, _, errBuf := terminal.NewTestIOStreams()
		cliParams := settings.NewCliParams()
		cliParams.BinaryName = "mycli"
		cliParams.ExitOnError = false

		cmd := CommandSolution(cliParams, streams, "mycli/run")
		cmd.SetArgs([]string{"./solution.yaml", "deploy"})
		err := cmd.Execute()
		require.Error(t, err)
		assert.Equal(t, exitcode.InvalidInput, exitcode.GetCode(err))
		assert.Contains(t, err.Error()+errBuf.String(), "mycli run solution -f ./solution.yaml")
		assert.NotContains(t, err.Error()+errBuf.String(), "./solution.yaml -a deploy")
	})

	t.Run("rejects catalog ref passed via -f", func(t *testing.T) {
		t.Parallel()
		streams, _, errBuf := terminal.NewTestIOStreams()
		cliParams := settings.NewCliParams()
		cliParams.BinaryName = "mycli"
		cliParams.ExitOnError = false

		cmd := CommandSolution(cliParams, streams, "mycli/run")
		cmd.SetArgs([]string{"-f", "my-app"})
		err := cmd.Execute()
		require.Error(t, err)
		assert.Equal(t, exitcode.InvalidInput, exitcode.GetCode(err))
		assert.Contains(t, err.Error()+errBuf.String(), "mycli run solution my-app")
	})

	t.Run("rejects -f - combined with positional @-", func(t *testing.T) {
		t.Parallel()
		streams, _, _ := terminal.NewTestIOStreams()
		cliParams := settings.NewCliParams()
		cliParams.ExitOnError = false

		cmd := CommandSolution(cliParams, streams, "scafctl/run")
		cmd.SetArgs([]string{"-f", "-", "@-"})
		err := cmd.Execute()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "cannot use both -f - and @-")
	})

	t.Run("writeActionTestOutput includes DynamicArgs", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		solPath := filepath.Join(dir, "solution.yaml")
		require.NoError(t, os.WriteFile(solPath, []byte("apiVersion: scafctl.io/v1\n"), 0o600))

		var stdout, stderr bytes.Buffer
		streams := &terminal.IOStreams{Out: &stdout, ErrOut: &stderr}
		cliParams := settings.NewCliParams()
		opts := &SolutionOptions{
			sharedResolverOptions: sharedResolverOptions{
				IOStreams:      streams,
				CliParams:      cliParams,
				File:           solPath,
				ResolverParams: []string{"region=us-east1"},
			},
			DynamicArgs: []string{"--env=prod"},
		}
		ctx := writer.WithWriter(context.Background(), writer.New(streams, cliParams))
		res := &action.ExecutionResult{
			Actions: map[string]*action.ActionResult{
				"greet": {Status: action.StatusSucceeded},
			},
			FinalStatus: action.ExecutionSucceeded,
		}
		require.NoError(t, opts.writeActionTestOutput(ctx, res, nil))
		assert.Contains(t, stdout.String(), "region=us-east1")
		assert.Contains(t, stdout.String(), "env=prod")
		assert.NotContains(t, stdout.String(), "--env=prod")
	})
}

func TestCommandSolution_HelpAndCompletion_TreeOutput(t *testing.T) {
	t.Parallel()

	streams, _, _ := terminal.NewTestIOStreams()
	cliParams := settings.NewCliParams()
	cliParams.BinaryName = "mycli"

	cmd := CommandSolution(cliParams, streams, "mycli/run")
	assert.Contains(t, cmd.Long, "OUTPUT FORMATS:")
	assert.Contains(t, cmd.Long, "tree")
	assert.Contains(t, cmd.Long, "mycli run solution -f ./my-solution.yaml -o tree")
	assert.NotContains(t, cmd.Long, settings.CliBinaryName)

	outFlag := cmd.Flags().Lookup("output")
	require.NotNil(t, outFlag)
	assert.Contains(t, outFlag.Usage, "tree")

	compFn, ok := cmd.GetFlagCompletionFunc("output")
	require.True(t, ok, "output flag should register a shell completion function")

	allMatches, directive := compFn(cmd, nil, "")
	assert.Equal(t, cobra.ShellCompDirectiveNoFileComp, directive)
	assert.Equal(t, solutionOutputFormats, allMatches)

	prefixMatches, prefixDirective := compFn(cmd, nil, "tr")
	assert.Equal(t, cobra.ShellCompDirectiveNoFileComp, prefixDirective)
	assert.Equal(t, []string{"tree"}, prefixMatches)

	// Verify default outputCompletionFn fallback when unset (e.g. CommandResolver).
	resCmd := CommandResolver(cliParams, streams, "mycli/run")
	resCompFn, resOK := resCmd.GetFlagCompletionFunc("output")
	require.True(t, resOK)
	resMatches, resDir := resCompFn(resCmd, nil, "")
	assert.Equal(t, cobra.ShellCompDirectiveNoFileComp, resDir)
	assert.Equal(t, ValidOutputTypes, resMatches)
}

func TestSolutionOptions_Run_TreeOutput(t *testing.T) {
	t.Parallel()

	const treeSolYAML = `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: tree-sol
  version: 1.0.0
spec:
  resolvers:
    files:
      resolve:
        with:
          - provider: static
            inputs:
              value:
                src:
                  - main.go
                  - helper.go
                docs:
                  - README.md
  workflow:
    actions:
      announce:
        provider: message
        inputs:
          message: "STREAMED_BANNER"
          type: info
      list-files:
        dependsOn: [announce]
        provider: static
        inputs:
          value:
            rslvr: files
`

	t.Run("renders nested action results as tree with --no-color and suppresses direct stdout streaming", func(t *testing.T) {
		t.Parallel()
		solPath := filepath.Join(t.TempDir(), "solution.yaml")
		require.NoError(t, os.WriteFile(solPath, []byte(treeSolYAML), 0o600))

		var stdout, stderr bytes.Buffer
		streams := &terminal.IOStreams{Out: &stdout, ErrOut: &stderr}
		cliParams := settings.NewCliParams()
		cliParams.NoColor = true
		cliParams.ExitOnError = false

		cmd := CommandSolution(cliParams, streams, "scafctl/run")
		cmd.SetArgs([]string{"-f", solPath, "-a", "list-files", "-o", "tree"})
		ctx := writer.WithWriter(logger.WithLogger(context.Background(), logger.Get(0)), writer.New(streams, cliParams))
		cmd.SetContext(ctx)

		require.NoError(t, cmd.Execute(), stderr.String())
		out := stdout.String()
		assert.NotContains(t, out, "\x1b[", "tree output with --no-color must not contain ANSI escape codes")
		assert.Contains(t, out, "actions")
		assert.Contains(t, out, "list-files")
		assert.Contains(t, out, "main.go")
		assert.Contains(t, out, "README.md")
		assert.Contains(t, out, "succeeded")
		assert.True(t, bytes.Contains(stdout.Bytes(), []byte("├──")) || bytes.Contains(stdout.Bytes(), []byte("└──")),
			"expected ASCII/UTF-8 tree branch connectors in output:\n%s", out)
		assert.NotContains(t, stderr.String(), "==> list-files", "scrolling ==> banners must be gated behind --verbose")
		assert.NotContains(t, out, "==> list-files", "progress banners must not corrupt tree stdout")
	})

	t.Run("filters tree output with -e expression", func(t *testing.T) {
		t.Parallel()
		solPath := filepath.Join(t.TempDir(), "solution.yaml")
		require.NoError(t, os.WriteFile(solPath, []byte(treeSolYAML), 0o600))

		var stdout, stderr bytes.Buffer
		streams := &terminal.IOStreams{Out: &stdout, ErrOut: &stderr}
		cliParams := settings.NewCliParams()
		cliParams.NoColor = true
		cliParams.ExitOnError = false

		cmd := CommandSolution(cliParams, streams, "scafctl/run")
		cmd.SetArgs([]string{"-f", solPath, "-a", "list-files", "-o", "tree", "-e", `_.actions["list-files"].results`})
		ctx := writer.WithWriter(logger.WithLogger(context.Background(), logger.Get(0)), writer.New(streams, cliParams))
		cmd.SetContext(ctx)

		require.NoError(t, cmd.Execute(), stderr.String())
		out := stdout.String()
		assert.Contains(t, out, "src")
		assert.Contains(t, out, "main.go")
		assert.NotContains(t, out, "startTime", "expression filter should project only the selected subtree")
	})

	t.Run("renders dry-run report as tree with --dry-run -o tree", func(t *testing.T) {
		t.Parallel()
		solPath := filepath.Join(t.TempDir(), "solution.yaml")
		require.NoError(t, os.WriteFile(solPath, []byte(treeSolYAML), 0o600))

		var stdout, stderr bytes.Buffer
		streams := &terminal.IOStreams{Out: &stdout, ErrOut: &stderr}
		cliParams := settings.NewCliParams()
		cliParams.BinaryName = "mycli"
		cliParams.NoColor = true
		cliParams.ExitOnError = false

		cmd := CommandSolution(cliParams, streams, "mycli/run")
		cmd.SetArgs([]string{"-f", solPath, "--dry-run", "-o", "tree"})
		ctx := writer.WithWriter(logger.WithLogger(context.Background(), logger.Get(0)), writer.New(streams, cliParams))
		cmd.SetContext(ctx)

		require.NoError(t, cmd.Execute(), stderr.String())
		out := stdout.String()
		assert.NotContains(t, out, "\x1b[")
		assert.Contains(t, out, "tree-sol")
		assert.Contains(t, out, "actionPlan")
		assert.Contains(t, out, "list-files")
	})

	t.Run("writeTreeData handles nil streams without panicking", func(t *testing.T) {
		t.Parallel()
		opts := &SolutionOptions{}
		opts.Output = "tree"
		require.NoError(t, opts.writeActionOutput(context.Background(), &action.ExecutionResult{}, nil))
	})

	t.Run("redirects resolver streaming provider stdout to stderr and injects validation warnings under -o tree", func(t *testing.T) {
		t.Parallel()
		const resolverStreamWarnYAML = `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: tree-warn-sol
  version: 1.0.0
spec:
  resolvers:
    notice:
      resolve:
        with:
          - provider: message
            inputs:
              message: "RESOLVER_STREAM_TEXT"
              type: info
    bad:
      type: string
      resolve:
        with:
          - provider: static
            inputs:
              value: "x"
      validate:
        with:
          - provider: validation
            inputs:
              match: "^longer-than-one$"
              message: "bad must be longer"
  workflow:
    actions:
      done:
        provider: static
        inputs:
          value:
            ok: true
`
		solPath := filepath.Join(t.TempDir(), "solution.yaml")
		require.NoError(t, os.WriteFile(solPath, []byte(resolverStreamWarnYAML), 0o600))

		var stdout, stderr bytes.Buffer
		streams := &terminal.IOStreams{Out: &stdout, ErrOut: &stderr}
		cliParams := settings.NewCliParams()
		cliParams.NoColor = true
		cliParams.ExitOnError = false

		reg := testRegistryWithValidation(t)
		require.NoError(t, reg.Register(messageprovider.NewMessageProvider()))

		opts := &SolutionOptions{
			ActionTimeout: 10 * time.Second,
			sharedResolverOptions: sharedResolverOptions{
				IOStreams:         streams,
				CliParams:         cliParams,
				File:              solPath,
				OnValidationError: "warn",
				KvxOutputFlags:    flags.KvxOutputFlags{Output: "tree"},
				ResolverTimeout:   10 * time.Second,
				PhaseTimeout:      30 * time.Second,
				registry:          reg,
			},
		}
		ctx := writer.WithWriter(logger.WithLogger(context.Background(), logger.Get(0)), writer.New(streams, cliParams))

		require.NoError(t, opts.Run(ctx), stderr.String())
		out := stdout.String()
		assert.True(t, bytes.HasPrefix(stdout.Bytes(), []byte(".\n")),
			"resolver streaming output must be routed to stderr so stdout starts cleanly with the tree root:\n%s", out)
		assert.Contains(t, stderr.String(), "RESOLVER_STREAM_TEXT")
		assert.Contains(t, out, "diagnostics", "validation warning diagnostics must be included in tree output")
		assert.Contains(t, out, "bad must be longer")
	})

	t.Run("resolver failure is stderr-only while action failure renders failed action tree", func(t *testing.T) {
		t.Parallel()
		const resolverFailYAML = `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: tree-res-fail
  version: 1.0.0
spec:
  resolvers:
    bad:
      resolve:
        with:
          - provider: cel
            inputs:
              expression:
                expr: "1 / 0"
  workflow:
    actions:
      noop:
        provider: static
        inputs:
          value: ok
`
		resSolPath := filepath.Join(t.TempDir(), "res-fail.yaml")
		require.NoError(t, os.WriteFile(resSolPath, []byte(resolverFailYAML), 0o600))

		var resOut, resErr bytes.Buffer
		resStreams := &terminal.IOStreams{Out: &resOut, ErrOut: &resErr}
		cliParams := settings.NewCliParams()
		cliParams.NoColor = true
		cliParams.ExitOnError = false

		resCmd := CommandSolution(cliParams, resStreams, "scafctl/run")
		resCmd.SetArgs([]string{"-f", resSolPath, "-o", "tree"})
		resCmd.SetContext(writer.WithWriter(logger.WithLogger(context.Background(), logger.Get(0)), writer.New(resStreams, cliParams)))
		err := resCmd.Execute()
		require.Error(t, err)
		assert.Empty(t, resOut.String(), "resolver-phase failure under -o tree must keep stdout empty")
		assert.NotEmpty(t, resErr.String())

		const actionFailYAML = `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: tree-act-fail
  version: 1.0.0
spec:
  resolvers: {}
  workflow:
    actions:
      explode:
        provider: go-template
        inputs:
          template: "{{ undefinedFunc .x }}"
          data:
            x: val
`
		actSolPath := filepath.Join(t.TempDir(), "act-fail.yaml")
		require.NoError(t, os.WriteFile(actSolPath, []byte(actionFailYAML), 0o600))

		var actOut, actErr bytes.Buffer
		actStreams := &terminal.IOStreams{Out: &actOut, ErrOut: &actErr}
		actCmd := CommandSolution(cliParams, actStreams, "scafctl/run")
		actCmd.SetArgs([]string{"-f", actSolPath, "-o", "tree"})
		actCmd.SetContext(writer.WithWriter(logger.WithLogger(context.Background(), logger.Get(0)), writer.New(actStreams, cliParams)))
		actExecErr := actCmd.Execute()
		require.Error(t, actExecErr)
		assert.Equal(t, exitcode.ActionFailed, exitcode.GetCode(actExecErr))
		assert.Contains(t, actOut.String(), "failed")
		assert.Contains(t, actOut.String(), "explode")
	})

	t.Run("invalid -e expression with -o tree returns error", func(t *testing.T) {
		t.Parallel()
		solPath := filepath.Join(t.TempDir(), "solution.yaml")
		require.NoError(t, os.WriteFile(solPath, []byte(treeSolYAML), 0o600))

		var stdout, stderr bytes.Buffer
		streams := &terminal.IOStreams{Out: &stdout, ErrOut: &stderr}
		cliParams := settings.NewCliParams()
		cliParams.NoColor = true
		cliParams.ExitOnError = false

		cmd := CommandSolution(cliParams, streams, "scafctl/run")
		cmd.SetArgs([]string{"-f", solPath, "-a", "list-files", "-o", "tree", "-e", "_.nonexistent_key"})
		cmd.SetContext(writer.WithWriter(logger.WithLogger(context.Background(), logger.Get(0)), writer.New(streams, cliParams)))

		err := cmd.Execute()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "expression evaluation failed")
	})
}

func TestRunTree_SensitiveResolverAndQuiet(t *testing.T) {
	t.Parallel()

	const sensitiveSolYAML = `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: sensitive-tree-test
  version: 1.0.0
spec:
  resolvers:
    secretToken:
      sensitive: true
      resolve:
        with:
          - provider: static
            inputs:
              value: super-secret-resolver-token
    shortPin:
      sensitive: true
      resolve:
        with:
          - provider: static
            inputs:
              value: xy
  workflow:
    actions:
      echoSecret:
        provider: static
        inputs:
          value:
            token:
              rslvr: secretToken
            pin:
              rslvr: shortPin
            public: visible-value
`

	t.Run("run solution and run action mask sensitive resolver values in -o tree unless --show-sensitive or json", func(t *testing.T) {
		t.Parallel()
		solPath := filepath.Join(t.TempDir(), "solution.yaml")
		require.NoError(t, os.WriteFile(solPath, []byte(sensitiveSolYAML), 0o600))

		// 1. run solution -o tree masks both long and short sensitive resolver outputs
		var solOut, solErr bytes.Buffer
		solStreams := &terminal.IOStreams{Out: &solOut, ErrOut: &solErr}
		cliParams := settings.NewCliParams()
		cliParams.NoColor = true
		cliParams.ExitOnError = false
		solCmd := CommandSolution(cliParams, solStreams, "scafctl/run")
		solCmd.SetArgs([]string{"-f", solPath, "-o", "tree"})
		solCmd.SetContext(writer.WithWriter(logger.WithLogger(context.Background(), logger.Get(0)), writer.New(solStreams, cliParams)))
		require.NoError(t, solCmd.Execute())
		assert.NotContains(t, solOut.String(), "super-secret-resolver-token")
		assert.NotContains(t, solOut.String(), ": xy")
		assert.Contains(t, solOut.String(), redact.RedactedPlaceholder)
		assert.Contains(t, solOut.String(), "visible-value")

		// 2. run action echoSecret -o tree also masks sensitive resolver outputs
		var actOut, actErr bytes.Buffer
		actStreams := &terminal.IOStreams{Out: &actOut, ErrOut: &actErr}
		actCmd := CommandAction(cliParams, actStreams, "scafctl/run")
		actCmd.SetArgs([]string{"echoSecret", "-f", solPath, "-o", "tree"})
		actCmd.SetContext(writer.WithWriter(logger.WithLogger(context.Background(), logger.Get(0)), writer.New(actStreams, cliParams)))
		require.NoError(t, actCmd.Execute())
		assert.NotContains(t, actOut.String(), "super-secret-resolver-token")
		assert.Contains(t, actOut.String(), redact.RedactedPlaceholder)

		// 3. --show-sensitive reveals in -o tree, and -o json preserves raw values
		var revealOut bytes.Buffer
		revealStreams := &terminal.IOStreams{Out: &revealOut, ErrOut: &solErr}
		revealCmd := CommandSolution(cliParams, revealStreams, "scafctl/run")
		revealCmd.SetArgs([]string{"-f", solPath, "-o", "tree", "--show-sensitive"})
		revealCmd.SetContext(writer.WithWriter(logger.WithLogger(context.Background(), logger.Get(0)), writer.New(revealStreams, cliParams)))
		require.NoError(t, revealCmd.Execute())
		assert.Contains(t, revealOut.String(), "super-secret-resolver-token")

		var jsonOut bytes.Buffer
		jsonStreams := &terminal.IOStreams{Out: &jsonOut, ErrOut: &solErr}
		jsonCmd := CommandSolution(cliParams, jsonStreams, "scafctl/run")
		jsonCmd.SetArgs([]string{"-f", solPath, "-o", "json"})
		jsonCmd.SetContext(writer.WithWriter(logger.WithLogger(context.Background(), logger.Get(0)), writer.New(jsonStreams, cliParams)))
		require.NoError(t, jsonCmd.Execute())
		assert.Contains(t, jsonOut.String(), "super-secret-resolver-token")
	})

	t.Run("global --quiet suppresses tree stdout", func(t *testing.T) {
		t.Parallel()
		var stdout, stderr bytes.Buffer
		streams := &terminal.IOStreams{Out: &stdout, ErrOut: &stderr}
		cliParams := settings.NewCliParams()
		cliParams.IsQuiet = true
		ctx := writer.WithWriter(context.Background(), writer.New(streams, cliParams))

		opts := &SolutionOptions{}
		opts.IOStreams = streams
		opts.CliParams = cliParams
		opts.Output = "tree"

		require.NoError(t, opts.writeTreeData(ctx, map[string]any{"status": "succeeded"}))
		assert.Empty(t, stdout.String())
	})
}

func TestBundledCatalogSolution_InvokingCwdAcrossRunCommands(t *testing.T) {
	xdgData := t.TempDir()
	t.Setenv("XDG_DATA_HOME", xdgData)
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	xdg.Reload()
	t.Cleanup(xdg.Reload)

	origWd, err := os.Getwd()
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.Chdir(origWd) })

	callerDir := t.TempDir()
	realCallerDir, evalErr := filepath.EvalSymlinks(callerDir)
	if evalErr != nil {
		realCallerDir = callerDir
	}
	require.NoError(t, os.WriteFile(filepath.Join(realCallerDir, "caller-marker.txt"), []byte("caller-marker-ok"), 0o600))

	bundleSrc := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(bundleSrc, "templates"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(bundleSrc, "templates", "foo.tmpl"), []byte("bundled-template-ok"), 0o600))
	snap, err := bundler.ReadFileSnapshot(bundleSrc, []bundler.FileEntry{{RelPath: "templates/foo.tmpl"}})
	require.NoError(t, err)
	bundleTar, _, err := bundler.CreateBundleTar(snap, nil)
	require.NoError(t, err)

	const solYAML = `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: bundled-cwd-sln
  version: 1.0.0
spec:
  resolvers:
    info:
      type: string
      resolve:
        with:
          - provider: static
            inputs:
              value:
                expr: "__cwd"
      transform:
        with:
          - provider: cel
            inputs:
              expression: "__self == __cwd ? __self : ''"
      validate:
        with:
          - provider: validation
            inputs:
              expression: "__self != '' && __self == __cwd"
    callerMarker:
      type: any
      resolve:
        with:
          - provider: file
            inputs:
              operation: read
              path:
                expr: '__cwd + "/caller-marker.txt"'
    bundledAsset:
      type: any
      resolve:
        with:
          - provider: file
            inputs:
              operation: read
              path: ./templates/foo.tmpl
  workflow:
    actions:
      emit:
        provider: file
        inputs:
          operation: write
          path: summary.txt
          content:
            expr: '_.info + "\n" + __cwd + "\n" + _.callerMarker.content + "\n" + _.bundledAsset.content'
`

	localCat, err := catalog.NewLocalCatalog(logr.Discard())
	require.NoError(t, err)
	_, err = localCat.Store(context.Background(), catalog.Reference{
		Kind:    catalog.ArtifactKindSolution,
		Name:    "bundled-cwd-sln",
		Version: semver.MustParse("1.0.0"),
	}, []byte(solYAML), bundleTar, nil, true)
	require.NoError(t, err)

	makeCtx := func(streams *terminal.IOStreams, cliParams *settings.Run, workDir string) context.Context {
		ctx := redact.WithSuppressGitHubActionsMasks(context.Background())
		ctx = settings.IntoContext(ctx, cliParams)
		ctx = logger.WithLogger(ctx, logger.Get(0))
		ctx = writer.WithWriter(ctx, writer.New(streams, cliParams))
		return provider.WithWorkingDirectory(ctx, workDir)
	}

	// 1. mycli run resolver info bundledAsset callerMarker -s bundled-cwd-sln
	{
		var outBuf, errBuf bytes.Buffer
		streams := &terminal.IOStreams{Out: &outBuf, ErrOut: &errBuf}
		cliParams := settings.NewCliParams()
		cliParams.BinaryName = "mycli"

		cmd := CommandResolver(cliParams, streams, "mycli/run")
		cmd.SetArgs([]string{"info", "callerMarker", "bundledAsset", "-s", "bundled-cwd-sln", "-o", "json"})
		cmd.SetContext(makeCtx(streams, cliParams, realCallerDir))
		require.NoError(t, cmd.Execute(), "stderr: %s", errBuf.String())

		var got map[string]any
		require.NoError(t, json.Unmarshal(outBuf.Bytes(), &got))
		assert.Equal(t, realCallerDir, got["info"])
		assert.Equal(t, "caller-marker-ok", got["callerMarker"].(map[string]any)["content"])
		assert.Equal(t, "bundled-template-ok", got["bundledAsset"].(map[string]any)["content"])
	}

	// 2. mycli run solution bundled-cwd-sln
	{
		var outBuf, errBuf bytes.Buffer
		streams := &terminal.IOStreams{Out: &outBuf, ErrOut: &errBuf}
		cliParams := settings.NewCliParams()
		cliParams.BinaryName = "mycli"

		cmd := CommandSolution(cliParams, streams, "mycli/run")
		cmd.SetArgs([]string{"bundled-cwd-sln", "-o", "json"})
		cmd.SetContext(makeCtx(streams, cliParams, realCallerDir))
		require.NoError(t, cmd.Execute(), "stderr: %s", errBuf.String())

		rawSummary, readErr := os.ReadFile(filepath.Join(realCallerDir, "summary.txt"))
		require.NoError(t, readErr)
		lines := strings.Split(string(rawSummary), "\n")
		require.Len(t, lines, 4)
		assert.Equal(t, realCallerDir, lines[0])
		assert.Equal(t, realCallerDir, lines[1])
		assert.Equal(t, "caller-marker-ok", lines[2])
		assert.Equal(t, "bundled-template-ok", lines[3])
		require.NoError(t, os.Remove(filepath.Join(realCallerDir, "summary.txt")))
	}

	// 3. mycli run action emit -s bundled-cwd-sln
	{
		var outBuf, errBuf bytes.Buffer
		streams := &terminal.IOStreams{Out: &outBuf, ErrOut: &errBuf}
		cliParams := settings.NewCliParams()
		cliParams.BinaryName = "mycli"

		cmd := CommandAction(cliParams, streams, "mycli/run")
		cmd.SetArgs([]string{"emit", "-s", "bundled-cwd-sln", "-o", "json"})
		cmd.SetContext(makeCtx(streams, cliParams, realCallerDir))
		require.NoError(t, cmd.Execute(), "stderr: %s", errBuf.String())

		rawSummary, readErr := os.ReadFile(filepath.Join(realCallerDir, "summary.txt"))
		require.NoError(t, readErr)
		lines := strings.Split(string(rawSummary), "\n")
		require.Len(t, lines, 4)
		assert.Equal(t, realCallerDir, lines[0])
		assert.Equal(t, realCallerDir, lines[1])
		assert.Equal(t, "caller-marker-ok", lines[2])
		assert.Equal(t, "bundled-template-ok", lines[3])
	}

	// 4. Unbundled solution preserves --cwd (WorkingDirectory) for relative resolver reads
	const unbundledSolYAML = `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: unbundled-cwd-sln
  version: 1.0.0
spec:
  resolvers:
    info:
      type: string
      resolve:
        with:
          - provider: static
            inputs:
              value:
                expr: "__cwd"
    relativeCallerMarker:
      type: any
      resolve:
        with:
          - provider: file
            inputs:
              operation: read
              path: caller-marker.txt
`
	_, err = localCat.Store(context.Background(), catalog.Reference{
		Kind:    catalog.ArtifactKindSolution,
		Name:    "unbundled-cwd-sln",
		Version: semver.MustParse("1.0.0"),
	}, []byte(unbundledSolYAML), nil, nil, true)
	require.NoError(t, err)

	{
		var outBuf, errBuf bytes.Buffer
		streams := &terminal.IOStreams{Out: &outBuf, ErrOut: &errBuf}
		cliParams := settings.NewCliParams()
		cliParams.BinaryName = "mycli"

		cmd := CommandResolver(cliParams, streams, "mycli/run")
		cmd.SetArgs([]string{"info", "relativeCallerMarker", "-s", "unbundled-cwd-sln", "-o", "json"})
		cmd.SetContext(makeCtx(streams, cliParams, realCallerDir))
		require.NoError(t, cmd.Execute(), "stderr: %s", errBuf.String())

		var got map[string]any
		require.NoError(t, json.Unmarshal(outBuf.Bytes(), &got))
		assert.Equal(t, realCallerDir, got["info"])
		assert.Equal(t, "caller-marker-ok", got["relativeCallerMarker"].(map[string]any)["content"])
	}
}

type bufferedOrStreamExecTestProvider struct {
	name string
}

func newBufferedOrStreamExecTestProvider(t *testing.T, name string) provider.Provider {
	t.Helper()
	return &bufferedOrStreamExecTestProvider{name: name}
}

func (p *bufferedOrStreamExecTestProvider) Descriptor() *provider.Descriptor {
	return &provider.Descriptor{
		Name:         p.name,
		DisplayName:  "Test Exec Provider",
		APIVersion:   "v1",
		Version:      semver.MustParse("0.1.0"),
		Category:     "system",
		Description:  "Test action provider for buffered and streamed failure output",
		Capabilities: []provider.Capability{provider.CapabilityAction},
		Schema: &jsonschema.Schema{
			Type: "object",
			Properties: map[string]*jsonschema.Schema{
				"stdout":      {Type: "string"},
				"stderr":      {Type: "string"},
				"error":       {Type: "string"},
				"passthrough": {Type: "boolean"},
			},
		},
		OutputSchemas: map[provider.Capability]*jsonschema.Schema{
			provider.CapabilityAction: {
				Type: "object",
				Properties: map[string]*jsonschema.Schema{
					"stdout":   {Type: "string"},
					"stderr":   {Type: "string"},
					"exitCode": {Type: "integer"},
					"success":  {Type: "boolean"},
				},
			},
		},
	}
}

func (p *bufferedOrStreamExecTestProvider) Execute(ctx context.Context, input any) (*provider.Output, error) {
	inMap, _ := input.(map[string]any)
	stdoutStr, _ := inMap["stdout"].(string)
	stderrStr, _ := inMap["stderr"].(string)
	errMsg, _ := inMap["error"].(string)
	passthrough, _ := inMap["passthrough"].(bool)

	if passthrough {
		if streams, ok := provider.IOStreamsFromContext(ctx); ok && streams != nil && !provider.IsFallbackIOStreams(ctx) {
			if stdoutStr != "" && streams.Out != nil {
				_, _ = io.WriteString(streams.Out, stdoutStr)
			}
			if stderrStr != "" && streams.ErrOut != nil {
				_, _ = io.WriteString(streams.ErrOut, stderrStr)
			}
			out := &provider.Output{
				Streamed: true,
				Data: map[string]any{
					"stdout":   stdoutStr,
					"stderr":   stderrStr,
					"exitCode": 1,
					"success":  errMsg == "",
				},
			}
			if errMsg != "" {
				return out, &customActionError{msg: errMsg}
			}
			return out, nil
		}
	}

	exitVal := 0
	if errMsg != "" {
		exitVal = 1
	}
	out := &provider.Output{
		Streamed: false,
		Data: map[string]any{
			"stdout":   stdoutStr,
			"stderr":   stderrStr,
			"exitCode": exitVal,
			"success":  errMsg == "",
		},
	}
	if errMsg != "" {
		return out, &customActionError{msg: errMsg}
	}
	return out, nil
}

type customActionError struct {
	msg string
}

func (e *customActionError) Error() string { return e.msg }

func TestSolutionOptions_Run_BufferedActionFailureOutput(t *testing.T) {
	t.Parallel()

	const bufferedFailSolYAML = `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: buffered-failure-unit
  version: 1.0.0
spec:
  resolvers:
    apiSecret:
      sensitive: true
      resolve:
        with:
          - provider: static
            inputs:
              value: sensitive-resolver-secret-token
  workflow:
    actions:
      compile:
        provider: testexec
        inputs:
          stdout: "compile step ok\n"
      test:
        dependsOn: [compile]
        provider: testexec
        inputs:
          stdout:
            expr: '"--- FAIL: TestAuth (token=" + _.apiSecret + ", cred=tracked-cred-value-9999)\n"'
          stderr:
            expr: '"FAIL\tpkg/auth\t(token=" + _.apiSecret + ", cred=tracked-cred-value-9999)\n"'
          error: "exit status 1: cred=tracked-cred-value-9999"
`

	runCase := func(t *testing.T, solYAML, format string, quiet, showSensitive bool, binName string) (string, string, error) {
		t.Helper()
		solPath := filepath.Join(t.TempDir(), "solution.yaml")
		require.NoError(t, os.WriteFile(solPath, []byte(solYAML), 0o600))

		var stdout, stderr bytes.Buffer
		streams := &terminal.IOStreams{Out: &stdout, ErrOut: &stderr}
		cliParams := settings.NewCliParams()
		cliParams.NoColor = true
		cliParams.ExitOnError = false
		cliParams.IsQuiet = quiet
		if binName != "" {
			cliParams.BinaryName = binName
		}

		reg := testRegistry(newBufferedOrStreamExecTestProvider(t, "testexec"))
		opts := &SolutionOptions{
			BinaryName:    binName,
			ActionTimeout: 10 * time.Second,
			sharedResolverOptions: sharedResolverOptions{
				IOStreams:       streams,
				CliParams:       cliParams,
				File:            solPath,
				ShowSensitive:   showSensitive,
				KvxOutputFlags:  flags.KvxOutputFlags{Output: format},
				ResolverTimeout: 10 * time.Second,
				PhaseTimeout:    30 * time.Second,
				registry:        reg,
			},
		}

		tracker := redact.NewTracker()
		tracker.Track("tracked-cred-value-9999")
		ctx := redact.WithSuppressGitHubActionsMasks(context.Background())
		ctx = redact.WithTracker(ctx, tracker)
		ctx = settings.IntoContext(ctx, cliParams)
		ctx = logger.WithLogger(ctx, logger.Get(0))
		ctx = writer.WithWriter(ctx, writer.New(streams, cliParams))

		err := opts.Run(ctx)
		return stdout.String(), stderr.String(), err
	}

	t.Run("human default mode prints completed and failed buffered stdout and stderr with secrets redacted", func(t *testing.T) {
		t.Parallel()
		stdout, stderr, err := runCase(t, bufferedFailSolYAML, "auto", false, false, "")
		require.Error(t, err)
		assert.Equal(t, exitcode.ActionFailed, exitcode.GetCode(err))

		assert.Contains(t, stdout, "compile step ok\n")
		assert.Contains(t, stdout, "--- FAIL: TestAuth (token=[REDACTED], cred=[REDACTED])\n")
		assert.NotContains(t, stdout, "sensitive-resolver-secret-token")
		assert.NotContains(t, stdout, "tracked-cred-value-9999")

		assert.Contains(t, stderr, "FAIL\tpkg/auth\t(token=[REDACTED], cred=[REDACTED])\n")
		assert.Contains(t, stderr, "cred=[REDACTED]")
		assert.NotContains(t, stderr, "sensitive-resolver-secret-token")
		assert.NotContains(t, stderr, "tracked-cred-value-9999")
		assert.NotContains(t, err.Error(), "tracked-cred-value-9999")
	})

	t.Run("show-sensitive reveals sensitive resolver value in human output while keeping tracked credentials redacted", func(t *testing.T) {
		t.Parallel()
		stdout, stderr, err := runCase(t, bufferedFailSolYAML, "table", false, true, "")
		require.Error(t, err)
		assert.Contains(t, stdout, "sensitive-resolver-secret-token")
		assert.NotContains(t, stdout, "tracked-cred-value-9999")
		assert.NotContains(t, stderr, "tracked-cred-value-9999")
	})

	t.Run("streamed passthrough action is not printed twice on failure and scrubs sensitive directives", func(t *testing.T) {
		t.Parallel()
		const passthroughFailYAML = `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: passthrough-failure-unit
  version: 1.0.0
spec:
  resolvers:
    streamSecret:
      sensitive: true
      resolve:
        with:
          - provider: static
            inputs:
              value: live-stream-secret-xyz
  workflow:
    actions:
      test:
        provider: testexec
        inputs:
          passthrough: true
          stdout:
            expr: '"streamed-line-once " + _.streamSecret + "\n"'
          stderr:
            expr: '"streamed-err-once " + _.streamSecret + "\n"'
          error:
            expr: '"exit status 1: " + _.streamSecret'
`
		solPath := filepath.Join(t.TempDir(), "solution.yaml")
		require.NoError(t, os.WriteFile(solPath, []byte(passthroughFailYAML), 0o600))

		var stdout, stderr bytes.Buffer
		streams := &terminal.IOStreams{Out: &stdout, ErrOut: &stderr}
		cliParams := settings.NewCliParams()
		cliParams.NoColor = true
		cliParams.ExitOnError = false

		opts := &SolutionOptions{
			ActionTimeout: 10 * time.Second,
			CIOutput:      "github-actions",
			sharedResolverOptions: sharedResolverOptions{
				IOStreams:       streams,
				CliParams:       cliParams,
				File:            solPath,
				KvxOutputFlags:  flags.KvxOutputFlags{Output: "auto"},
				ResolverTimeout: 10 * time.Second,
				PhaseTimeout:    30 * time.Second,
				registry:        testRegistry(newBufferedOrStreamExecTestProvider(t, "testexec")),
			},
		}
		opts.flagsChanged = map[string]bool{"ci-output": true}

		ctx := redact.WithSuppressGitHubActionsMasks(context.Background())
		ctx = settings.IntoContext(ctx, cliParams)
		ctx = logger.WithLogger(ctx, logger.Get(0))
		ctx = writer.WithWriter(ctx, writer.New(streams, cliParams))

		err := opts.Run(ctx)
		require.Error(t, err)
		assert.Equal(t, exitcode.ActionFailed, exitcode.GetCode(err))
		assert.Equal(t, 1, strings.Count(stdout.String(), "streamed-line-once"), "stdout:\n%s", stdout.String())
		assert.Equal(t, 1, strings.Count(stderr.String(), "streamed-err-once"), "stderr:\n%s", stderr.String())
		assert.Contains(t, stdout.String(), "streamed-line-once [REDACTED]\n")
		assert.Contains(t, stderr.String(), "streamed-err-once [REDACTED]\n")
		assert.Contains(t, stderr.String(), "::error title=test::")
		assert.NotContains(t, stdout.String(), "live-stream-secret-xyz")
		assert.NotContains(t, stderr.String(), "live-stream-secret-xyz")
	})

	t.Run("json and yaml output modes stay clean and parseable on buffered action failure", func(t *testing.T) {
		t.Parallel()
		for _, format := range []string{"json", "yaml"} {
			t.Run(format, func(t *testing.T) {
				t.Parallel()
				stdout, _, err := runCase(t, bufferedFailSolYAML, format, false, false, "")
				require.Error(t, err)
				assert.Equal(t, exitcode.ActionFailed, exitcode.GetCode(err))
				assert.NotContains(t, stdout, "tracked-cred-value-9999")

				decoded := decodeStructured(t, format, []byte(stdout))
				assert.Equal(t, "failed", decoded["status"])
				actionsMap, ok := decoded["actions"].(map[string]any)
				require.True(t, ok)
				testEntry, ok := actionsMap["test"].(map[string]any)
				require.True(t, ok)
				resultsMap, ok := testEntry["results"].(map[string]any)
				require.True(t, ok)
				assert.Contains(t, resultsMap["stdout"], "--- FAIL: TestAuth")
				assert.Contains(t, resultsMap["stdout"], "[REDACTED]")
			})
		}
	})

	t.Run("-o quiet and global --quiet keep stdout completely empty on failure", func(t *testing.T) {
		t.Parallel()
		stdoutFmt, stderrFmt, errFmt := runCase(t, bufferedFailSolYAML, "quiet", false, false, "")
		require.Error(t, errFmt)
		assert.Equal(t, exitcode.ActionFailed, exitcode.GetCode(errFmt))
		assert.Empty(t, stdoutFmt)
		assert.NotEmpty(t, stderrFmt)
		assert.NotContains(t, stderrFmt, "tracked-cred-value-9999")

		stdoutFlag, stderrFlag, errFlag := runCase(t, bufferedFailSolYAML, "auto", true, false, "")
		require.Error(t, errFlag)
		assert.Equal(t, exitcode.ActionFailed, exitcode.GetCode(errFlag))
		assert.Empty(t, stdoutFlag)
		assert.NotEmpty(t, stderrFlag)
		assert.NotContains(t, stderrFlag, "tracked-cred-value-9999")
	})

	t.Run("embedder binary name mycli preserves failure output and help contract", func(t *testing.T) {
		t.Parallel()
		stdout, stderr, err := runCase(t, bufferedFailSolYAML, "auto", false, false, "mycli")
		require.Error(t, err)
		assert.Equal(t, exitcode.ActionFailed, exitcode.GetCode(err))
		assert.Contains(t, stdout, "compile step ok\n")
		assert.Contains(t, stdout, "--- FAIL: TestAuth")
		assert.Contains(t, stderr, "FAIL\tpkg/auth")

		// Zero-value and nil settings.Run fall back cleanly to settings.CliBinaryName.
		streams, _, _ := terminal.NewTestIOStreams()
		zeroCmd := CommandSolution(&settings.Run{}, streams, "")
		assert.Contains(t, zeroCmd.Long, settings.CliBinaryName+" run resolver")
		assert.Contains(t, zeroCmd.Long, "buffered stdout/stderr from a failing action")

		nilCmd := CommandSolution(nil, streams, "")
		assert.Contains(t, nilCmd.Long, settings.CliBinaryName+" run resolver")
	})
}

func BenchmarkWriteActionOutputDefault(b *testing.B) {
	streams := &terminal.IOStreams{Out: io.Discard, ErrOut: io.Discard}
	cliParams := settings.NewCliParams()
	cliParams.NoColor = true
	tracker := redact.NewTracker()
	tracker.Track("bench-tracked-secret")
	ctx := writer.WithWriter(redact.WithTracker(context.Background(), tracker), writer.New(streams, cliParams))

	opts := &SolutionOptions{
		progressPrintedFailure: true,
		sharedResolverOptions: sharedResolverOptions{
			IOStreams:       streams,
			CliParams:       cliParams,
			KvxOutputFlags:  flags.KvxOutputFlags{Output: "auto"},
			sensitiveValues: []any{"bench-sensitive-value"},
		},
	}
	res := &action.ExecutionResult{
		FinalStatus: action.ExecutionFailed,
		Actions: map[string]*action.ActionResult{
			"compile": {
				Status:  action.StatusSucceeded,
				Results: map[string]any{"stdout": "compile ok\n"},
			},
			"test": {
				Status:  action.StatusFailed,
				Error:   "exit status 1",
				Results: map[string]any{"stdout": "FAIL pkg/foo bench-sensitive-value\n", "stderr": "err bench-tracked-secret\n"},
			},
		},
	}

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		_ = opts.writeActionOutputDefault(ctx, res)
	}
}

func TestWriteActionOutputDefault_RedactsSecretsAndHandlesUnstreamedFallback(t *testing.T) {
	t.Parallel()

	var stdout, stderr bytes.Buffer
	streams := &terminal.IOStreams{Out: &stdout, ErrOut: &stderr}
	cliParams := settings.NewCliParams()
	cliParams.NoColor = true
	cliParams.Verbose = true

	tracker := redact.NewTracker()
	tracker.Track("super-secret-jwt-token")
	ctx := redact.WithTracker(context.Background(), tracker)
	ctx = writer.WithWriter(ctx, writer.New(streams, cliParams))

	opts := &SolutionOptions{
		Verbose: true,
		sharedResolverOptions: sharedResolverOptions{
			IOStreams:       streams,
			CliParams:       cliParams,
			KvxOutputFlags:  flags.KvxOutputFlags{Output: "auto"},
			sensitiveValues: []any{"pin-secret-1234", "sensitive-db-password"},
		},
	}

	result := &action.ExecutionResult{
		FinalStatus: action.ExecutionFailed,
		Actions: map[string]*action.ActionResult{
			"a-ok": {
				Status:   action.StatusSucceeded,
				Streamed: false,
				Results: map[string]string{
					"stdout": "built with sensitive-db-password\n",
					"stderr": "warn: super-secret-jwt-token\n",
				},
			},
			"b-pin": {
				Status:   action.StatusFailed,
				Streamed: false,
				Error:    "pin leaked super-secret-jwt-token",
				Results: []any{
					map[string]any{
						"stdout": "pin-secret-1234\n",
						"stderr": "err with sensitive-db-password and super-secret-jwt-token\n",
					},
				},
			},
			"c-streamed": {
				Status:   action.StatusFailed,
				Streamed: true,
				Error:    "stream error super-secret-jwt-token",
				Results: map[string]any{
					"stdout": "MUST_NOT_REPEAT_STDOUT\n",
					"stderr": "MUST_NOT_REPEAT_STDERR\n",
				},
			},
		},
	}

	require.NoError(t, opts.writeActionOutputDefault(ctx, result))

	outStr := stdout.String()
	errStr := stderr.String()

	assert.Contains(t, outStr, "built with [REDACTED]\n")
	assert.Contains(t, outStr, "[REDACTED]\n")
	assert.NotContains(t, outStr, "MUST_NOT_REPEAT_STDOUT")
	assert.NotContains(t, outStr, "sensitive-db-password")
	assert.NotContains(t, outStr, "super-secret-jwt-token")
	assert.NotContains(t, outStr, "pin-secret-1234")

	assert.Contains(t, errStr, "warn: [REDACTED]")
	assert.Contains(t, errStr, "err with [REDACTED] and [REDACTED]")
	assert.NotContains(t, errStr, "MUST_NOT_REPEAT_STDERR")
	assert.NotContains(t, errStr, "sensitive-db-password")
	assert.NotContains(t, errStr, "super-secret-jwt-token")
}

func TestActionRetryAndPerProducerDisplayFlush(t *testing.T) {
	t.Parallel()

	const retryAndFlushYAML = `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: retry-and-flush-unit
  version: 1.0.0
spec:
  resolvers:
    longSecret:
      sensitive: true
      resolve:
        with:
          - provider: static
            inputs:
              value: very-long-sensitive-resolver-secret-token-value-exceeding-short-output
  workflow:
    actions:
      stepA:
        provider: retryexec
        retry:
          maxAttempts: 2
          initialDelay: 1ms
        inputs:
          passthrough: true
          stdout: "visible-output"
          error:
            expr: '"transient failure: " + _.longSecret'
      stepB:
        provider: retryexec
        inputs:
          passthrough: true
          stdout: "parallel-visible"
`
	solPath := filepath.Join(t.TempDir(), "solution.yaml")
	require.NoError(t, os.WriteFile(solPath, []byte(retryAndFlushYAML), 0o600))

	// 1. Shared sink (Out == ErrOut) under SolutionOptions.Run: race-free lock sharing,
	// OnRetryAttempt redaction, and unterminated stdout flushed before failure callback.
	var combined bytes.Buffer
	sameStreams := &terminal.IOStreams{Out: &combined, ErrOut: &combined}
	cliParams := settings.NewCliParams()
	cliParams.NoColor = true
	cliParams.ExitOnError = false

	solOpts := &SolutionOptions{
		ActionTimeout: 10 * time.Second,
		CIOutput:      "github-actions",
		sharedResolverOptions: sharedResolverOptions{
			IOStreams:       sameStreams,
			CliParams:       cliParams,
			File:            solPath,
			KvxOutputFlags:  flags.KvxOutputFlags{Output: "auto"},
			ResolverTimeout: 10 * time.Second,
			PhaseTimeout:    30 * time.Second,
			registry:        testRegistry(newBufferedOrStreamExecTestProvider(t, "retryexec")),
		},
	}
	solOpts.flagsChanged = map[string]bool{"ci-output": true}

	ctx := redact.WithSuppressGitHubActionsMasks(context.Background())
	ctx = settings.IntoContext(ctx, cliParams)
	ctx = logger.WithLogger(ctx, logger.Get(0))
	ctx = writer.WithWriter(ctx, writer.New(sameStreams, cliParams))

	err := solOpts.Run(ctx)
	require.Error(t, err)
	out := combined.String()
	assert.Contains(t, out, "retry 2/2: stepA: provider execution failed: transient failure: [REDACTED]\n")
	assert.Contains(t, out, "visible-output")
	assert.Contains(t, out, "parallel-visible")
	assert.NotContains(t, out, "very-long-sensitive-resolver-secret-token-value-exceeding-short-output")
	assert.NotContains(t, err.Error(), "very-long-sensitive-resolver-secret-token-value-exceeding-short-output")
	assert.Less(t, strings.Index(out, "visible-output"), strings.Index(out, "stepA ("),
		"unterminated producer output must flush before OnActionFailed:\n%s", out)

	// 2. ActionOptions.Run (run action) drains unterminated streamed output before OnActionFailed.
	var actOut, actErr bytes.Buffer
	actStreams := &terminal.IOStreams{Out: &actOut, ErrOut: &actErr}
	actOpts := &ActionOptions{
		Names:         []string{"stepA"},
		ActionTimeout: 10 * time.Second,
		CIOutput:      "none",
		sharedResolverOptions: sharedResolverOptions{
			IOStreams:       actStreams,
			CliParams:       cliParams,
			File:            solPath,
			KvxOutputFlags:  flags.KvxOutputFlags{Output: "auto"},
			ResolverTimeout: 10 * time.Second,
			PhaseTimeout:    30 * time.Second,
			registry:        testRegistry(newBufferedOrStreamExecTestProvider(t, "retryexec")),
		},
	}
	actOpts.flagsChanged = map[string]bool{"ci-output": true}
	actCtx := redact.WithSuppressGitHubActionsMasks(context.Background())
	actCtx = settings.IntoContext(actCtx, cliParams)
	actCtx = logger.WithLogger(actCtx, logger.Get(0))
	actCtx = writer.WithWriter(actCtx, writer.New(actStreams, cliParams))

	runActErr := actOpts.Run(actCtx)
	require.Error(t, runActErr)
	assert.Contains(t, actOut.String(), "visible-output")
	assert.Contains(t, actErr.String(), "retry 2/2: stepA: provider execution failed: transient failure: [REDACTED]")
	assert.NotContains(t, actErr.String(), "very-long-sensitive-resolver-secret-token-value-exceeding-short-output")
	assert.NotContains(t, runActErr.Error(), "very-long-sensitive-resolver-secret-token-value-exceeding-short-output")
}

func TestShouldRenderActionFailureOutput_IncludesTestFormat(t *testing.T) {
	t.Parallel()
	assert.True(t, (&SolutionOptions{Output: "test"}).shouldRenderActionFailureOutput())
	assert.True(t, (&SolutionOptions{Output: "tree"}).shouldRenderActionFailureOutput())
	assert.False(t, (&SolutionOptions{Output: "json"}).shouldRenderActionFailureOutput())
	assert.False(t, (&SolutionOptions{Output: "test", CliParams: &settings.Run{IsQuiet: true}}).shouldRenderActionFailureOutput())
}

func TestSolutionOptions_Run_TestOutputRedactsSensitiveOnFailedWorkflow(t *testing.T) {
	t.Parallel()

	const failingSensitiveSolYAML = `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: failing-sensitive-test-output
  version: 1.0.0
spec:
  resolvers:
    apiSecret:
      sensitive: true
      resolve:
        with:
          - provider: static
            inputs:
              value: top-secret-resolver-token-987654
  workflow:
    actions:
      echo-and-fail:
        provider: retryexec
        inputs:
          passthrough: true
          stdout:
            expr: '"token=" + _.apiSecret + " bearer=tracked-bearer-credential-xyz"'
          error:
            expr: '"deploy failed with " + _.apiSecret + " and tracked-bearer-credential-xyz"'
`

	t.Run("redacts sensitive resolver and tracked credentials in snapshot and YAML by default", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		solPath := filepath.Join(dir, "solution.yaml")
		require.NoError(t, os.WriteFile(solPath, []byte(failingSensitiveSolYAML), 0o600))

		var stdout, stderr bytes.Buffer
		streams := &terminal.IOStreams{Out: &stdout, ErrOut: &stderr}
		cliParams := settings.NewCliParams()
		cliParams.NoColor = true
		cliParams.ExitOnError = false

		tracker := redact.NewTracker()
		tracker.Track("tracked-bearer-credential-xyz")
		ctx := redact.WithTracker(context.Background(), tracker)
		ctx = settings.IntoContext(ctx, cliParams)
		ctx = logger.WithLogger(ctx, logger.Get(0))
		ctx = writer.WithWriter(ctx, writer.New(streams, cliParams))

		opts := &SolutionOptions{
			ActionTimeout: 10 * time.Second,
			CIOutput:      "none",
			sharedResolverOptions: sharedResolverOptions{
				IOStreams:       streams,
				CliParams:       cliParams,
				File:            solPath,
				TestName:        "failed-run",
				KvxOutputFlags:  flags.KvxOutputFlags{Output: "test"},
				ResolverTimeout: 10 * time.Second,
				PhaseTimeout:    30 * time.Second,
				registry:        testRegistry(newBufferedOrStreamExecTestProvider(t, "retryexec")),
			},
		}
		opts.flagsChanged = map[string]bool{"ci-output": true}

		err := opts.Run(ctx)
		require.Error(t, err)
		assert.Contains(t, stdout.String(), "failed-run:")
		assert.Contains(t, stdout.String(), "status")
		assert.NotContains(t, stdout.String(), "top-secret-resolver-token-987654")
		assert.NotContains(t, stdout.String(), "tracked-bearer-credential-xyz")
		assert.NotContains(t, stderr.String(), "top-secret-resolver-token-987654")
		assert.NotContains(t, stderr.String(), "tracked-bearer-credential-xyz")

		entries, readErr := os.ReadDir(filepath.Join(dir, "testdata"))
		require.NoError(t, readErr)
		require.NotEmpty(t, entries)
		for _, entry := range entries {
			snapBytes, fErr := os.ReadFile(filepath.Join(dir, "testdata", entry.Name()))
			require.NoError(t, fErr)
			snapStr := string(snapBytes)
			assert.NotContains(t, snapStr, "top-secret-resolver-token-987654")
			assert.NotContains(t, snapStr, "tracked-bearer-credential-xyz")
			assert.Contains(t, snapStr, redact.RedactedPlaceholder)
		}
	})

	t.Run("reveals sensitive resolver when --show-sensitive is set while keeping tracked credentials redacted", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		solPath := filepath.Join(dir, "solution.yaml")
		require.NoError(t, os.WriteFile(solPath, []byte(failingSensitiveSolYAML), 0o600))

		var stdout, stderr bytes.Buffer
		streams := &terminal.IOStreams{Out: &stdout, ErrOut: &stderr}
		cliParams := settings.NewCliParams()
		cliParams.NoColor = true

		tracker := redact.NewTracker()
		tracker.Track("tracked-bearer-credential-xyz")
		ctx := redact.WithTracker(context.Background(), tracker)
		ctx = writer.WithWriter(ctx, writer.New(streams, cliParams))

		opts := &SolutionOptions{
			sharedResolverOptions: sharedResolverOptions{
				IOStreams:       streams,
				CliParams:       cliParams,
				File:            solPath,
				TestName:        "show-sensitive-run",
				ShowSensitive:   true,
				KvxOutputFlags:  flags.KvxOutputFlags{Output: "test"},
				sensitiveValues: []any{"top-secret-resolver-token-987654"},
			},
		}
		res := &action.ExecutionResult{
			FinalStatus: action.ExecutionFailed,
			Actions: map[string]*action.ActionResult{
				"echo-and-fail": {
					Status:  action.StatusFailed,
					Error:   "auth failed: tracked-bearer-credential-xyz",
					Results: map[string]string{"stdout": "token=top-secret-resolver-token-987654"},
				},
			},
		}
		require.NoError(t, opts.writeActionTestOutput(ctx, res, nil))
		assert.Contains(t, stdout.String(), "show-sensitive-run:")
		assert.NotContains(t, stdout.String(), "tracked-bearer-credential-xyz")

		entries, readErr := os.ReadDir(filepath.Join(dir, "testdata"))
		require.NoError(t, readErr)
		require.NotEmpty(t, entries)
		for _, entry := range entries {
			snapBytes, fErr := os.ReadFile(filepath.Join(dir, "testdata", entry.Name()))
			require.NoError(t, fErr)
			snapStr := string(snapBytes)
			assert.Contains(t, snapStr, "top-secret-resolver-token-987654")
			assert.NotContains(t, snapStr, "tracked-bearer-credential-xyz")
			assert.Contains(t, snapStr, redact.RedactedPlaceholder)
		}
	})

	t.Run("rejects secret-bearing CLI arguments before writing testdata", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		solPath := filepath.Join(dir, "solution.yaml")
		require.NoError(t, os.WriteFile(solPath, []byte(failingSensitiveSolYAML), 0o600))

		var stdout, stderr bytes.Buffer
		streams := &terminal.IOStreams{Out: &stdout, ErrOut: &stderr}
		cliParams := settings.NewCliParams()
		cliParams.NoColor = true

		tracker := redact.NewTracker()
		tracker.Track("tracked-cli-secret-999")
		ctx := redact.WithTracker(context.Background(), tracker)
		ctx = writer.WithWriter(ctx, writer.New(streams, cliParams))

		actOpts := &ActionOptions{
			Names:       []string{"echo-and-fail"},
			DynamicArgs: []string{"apiSecret=tracked-cli-secret-999"},
			sharedResolverOptions: sharedResolverOptions{
				IOStreams:       streams,
				CliParams:       cliParams,
				File:            solPath,
				KvxOutputFlags:  flags.KvxOutputFlags{Output: "test"},
				sensitiveValues: []any{"top-secret-resolver-token-987654"},
			},
		}
		res := &action.ExecutionResult{
			FinalStatus: action.ExecutionFailed,
			Actions:     map[string]*action.ActionResult{"echo-and-fail": {Status: action.StatusFailed}},
		}
		err := actOpts.writeActionOutput(ctx, res, nil)
		require.Error(t, err)
		assert.Contains(t, stderr.String(), "cannot generate test (-o test)")
		_, statErr := os.Stat(filepath.Join(dir, "testdata"))
		assert.True(t, os.IsNotExist(statErr), "testdata must not be created when CLI args contain secrets")
	})
}

func TestWriteActionTestOutput_ShortAndNumericSensitiveArguments(t *testing.T) {
	t.Parallel()

	const shortNumericSolYAML = `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: short-numeric-sensitive-args
  version: 1.0.0
spec:
  resolvers:
    shortPin:
      type: string
      sensitive: true
      resolve:
        with:
          - provider: parameter
            inputs:
              key: shortPin
          - provider: static
            inputs:
              value: xy
    numericCode:
      type: int
      sensitive: true
      resolve:
        with:
          - provider: parameter
            inputs:
              key: numericCode
          - provider: static
            inputs:
              value: 12345
    env:
      type: string
      resolve:
        with:
          - provider: parameter
            inputs:
              key: env
          - provider: static
            inputs:
              value: dev
  workflow:
    actions:
      echo:
        provider: static
        inputs:
          value:
            env:
              rslvr: env
            pin:
              rslvr: shortPin
            code:
              rslvr: numericCode
`

	rejectedCases := []struct {
		name        string
		dynamicArgs []string
		flagParams  []string
		testName    string
	}{
		{name: "positional short string", dynamicArgs: []string{"shortPin=xy"}},
		{name: "double-dash short string", dynamicArgs: []string{"--shortPin=xy"}},
		{name: "-r short string", flagParams: []string{"shortPin=xy"}},
		{name: "quoted short string", flagParams: []string{`shortPin="xy"`}},
		{name: "csv containing short string", flagParams: []string{"env=dev,xy"}},
		{name: "quoted csv containing short string", flagParams: []string{`env="dev,xy"`}},
		{name: "csv with second key=val short string", flagParams: []string{"env=dev,other=xy"}},
		{name: "csv with apostrophe and short string", flagParams: []string{"env=don't,xy"}},
		{name: "--test-name short string", testName: "xy"},
		{name: "positional numeric", dynamicArgs: []string{"numericCode=12345"}},
		{name: "leading-zero numeric", dynamicArgs: []string{"numericCode=012345"}},
		{name: "float-formatted numeric", flagParams: []string{"numericCode=12345.0"}},
		{name: "json-structured numeric", flagParams: []string{`env=json://{"pin":12345}`}},
		{name: "quote-wrapped json numeric", flagParams: []string{`env="{\"pin\":12345}"`}},
		{name: "--test-name numeric", testName: "12345"},
	}

	for _, tc := range rejectedCases {
		t.Run("rejects "+tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			solPath := filepath.Join(dir, "solution.yaml")
			require.NoError(t, os.WriteFile(solPath, []byte(shortNumericSolYAML), 0o600))

			var stdout, stderr bytes.Buffer
			streams := &terminal.IOStreams{Out: &stdout, ErrOut: &stderr}
			cliParams := settings.NewCliParams()
			cliParams.NoColor = true
			cliParams.ExitOnError = false

			ctx := redact.WithSuppressGitHubActionsMasks(context.Background())
			ctx = settings.IntoContext(ctx, cliParams)
			ctx = logger.WithLogger(ctx, logger.Get(0))
			ctx = writer.WithWriter(ctx, writer.New(streams, cliParams))

			opts := &SolutionOptions{
				ActionTimeout: 10 * time.Second,
				CIOutput:      "none",
				DynamicArgs:   tc.dynamicArgs,
				sharedResolverOptions: sharedResolverOptions{
					IOStreams:       streams,
					CliParams:       cliParams,
					File:            solPath,
					ResolverParams:  tc.flagParams,
					TestName:        tc.testName,
					KvxOutputFlags:  flags.KvxOutputFlags{Output: "test"},
					ResolverTimeout: 10 * time.Second,
					PhaseTimeout:    30 * time.Second,
				},
			}
			opts.flagsChanged = map[string]bool{"ci-output": true}

			err := opts.Run(ctx)
			require.Error(t, err)
			assert.Equal(t, exitcode.InvalidInput, exitcode.GetCode(err))
			assert.Empty(t, stdout.String())
			assert.NotContains(t, stderr.String(), "12345")
			_, statErr := os.Stat(filepath.Join(dir, "testdata"))
			assert.True(t, os.IsNotExist(statErr), "testdata must not be created on rejected argument")
		})
	}

	t.Run("allows non-secret substring overlap and @file parameter references", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		solPath := filepath.Join(dir, "solution.yaml")
		require.NoError(t, os.WriteFile(solPath, []byte(shortNumericSolYAML), 0o600))
		paramsPath := filepath.Join(dir, "params.yaml")
		require.NoError(t, os.WriteFile(paramsPath, []byte("shortPin: xy\nnumericCode: 12345\n"), 0o600))

		var stdout, stderr bytes.Buffer
		streams := &terminal.IOStreams{Out: &stdout, ErrOut: &stderr}
		cliParams := settings.NewCliParams()
		cliParams.NoColor = true
		cliParams.ExitOnError = false

		ctx := redact.WithSuppressGitHubActionsMasks(context.Background())
		ctx = settings.IntoContext(ctx, cliParams)
		ctx = logger.WithLogger(ctx, logger.Get(0))
		ctx = writer.WithWriter(ctx, writer.New(streams, cliParams))

		// "proxy" contains "xy" as a 2-byte substring, which must not trigger a false positive.
		opts := &SolutionOptions{
			ActionTimeout: 10 * time.Second,
			CIOutput:      "none",
			DynamicArgs:   []string{"env=proxy", "@" + paramsPath},
			sharedResolverOptions: sharedResolverOptions{
				IOStreams:       streams,
				CliParams:       cliParams,
				File:            solPath,
				TestName:        "safe-file-ref",
				KvxOutputFlags:  flags.KvxOutputFlags{Output: "test"},
				ResolverTimeout: 10 * time.Second,
				PhaseTimeout:    30 * time.Second,
			},
		}
		opts.flagsChanged = map[string]bool{"ci-output": true}

		require.NoError(t, opts.Run(ctx), "stderr: %s", stderr.String())
		assert.Contains(t, stdout.String(), "env=proxy")
		assert.Contains(t, stdout.String(), "@"+paramsPath)
		assert.NotContains(t, stdout.String(), "12345")

		snapBytes, err := os.ReadFile(filepath.Join(dir, "testdata", "safe-file-ref.json"))
		require.NoError(t, err)
		assert.NotContains(t, string(snapBytes), `"xy"`)
		assert.NotContains(t, string(snapBytes), "12345")
		assert.Contains(t, string(snapBytes), redact.RedactedPlaceholder)
	})
}

func TestWriteActionTestOutput_RenderTreeTypedMapSliceRedaction(t *testing.T) {
	t.Parallel()

	t.Run("redacts both display-sensitive and tracked credentials in []map[string]any snapshots", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		solPath := filepath.Join(dir, "solution.yaml")
		require.NoError(t, os.WriteFile(solPath, []byte("apiVersion: scafctl.io/v1\n"), 0o600))

		var stdout, stderr bytes.Buffer
		streams := &terminal.IOStreams{Out: &stdout, ErrOut: &stderr}
		cliParams := settings.NewCliParams()
		cliParams.NoColor = true

		tracker := redact.NewTracker()
		tracker.Track("tracked-tree-credential-7777")
		ctx := redact.WithTracker(context.Background(), tracker)
		ctx = writer.WithWriter(ctx, writer.New(streams, cliParams))

		opts := &SolutionOptions{
			sharedResolverOptions: sharedResolverOptions{
				IOStreams:        streams,
				CliParams:        cliParams,
				File:             solPath,
				TestName:         "render-tree-default",
				KvxOutputFlags:   flags.KvxOutputFlags{Output: "test"},
				sensitiveValues:  []any{"display-sensitive-token-8888", "xy", int(98765)},
				credentialValues: []any{"zq"},
			},
		}
		res := &action.ExecutionResult{
			FinalStatus: action.ExecutionSucceeded,
			Actions: map[string]*action.ActionResult{
				"render": {
					Status: action.StatusSucceeded,
					Results: []map[string]any{
						{
							"path":    "app.yaml",
							"content": "token=display-sensitive-token-8888 bearer=tracked-tree-credential-7777",
							"short":   "xy",
							"pin":     float64(98765),
							"cred":    "zq",
						},
					},
				},
			},
		}

		require.NoError(t, opts.writeActionTestOutput(ctx, res, nil))
		snapBytes, err := os.ReadFile(filepath.Join(dir, "testdata", "render-tree-default.json"))
		require.NoError(t, err)
		snapStr := string(snapBytes)
		assert.NotContains(t, snapStr, "display-sensitive-token-8888")
		assert.NotContains(t, snapStr, "tracked-tree-credential-7777")
		assert.NotContains(t, snapStr, `"xy"`)
		assert.NotContains(t, snapStr, "98765")
		assert.NotContains(t, snapStr, `"zq"`)
		assert.Contains(t, snapStr, `"token=[REDACTED] bearer=[REDACTED]"`)
	})

	t.Run("credential-only path under --show-sensitive redacts tracked credentials in []map[string]any", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		solPath := filepath.Join(dir, "solution.yaml")
		require.NoError(t, os.WriteFile(solPath, []byte("apiVersion: scafctl.io/v1\n"), 0o600))

		var stdout, stderr bytes.Buffer
		streams := &terminal.IOStreams{Out: &stdout, ErrOut: &stderr}
		cliParams := settings.NewCliParams()
		cliParams.NoColor = true

		tracker := redact.NewTracker()
		tracker.Track("tracked-tree-credential-7777")
		ctx := redact.WithTracker(context.Background(), tracker)
		ctx = writer.WithWriter(ctx, writer.New(streams, cliParams))

		opts := &SolutionOptions{
			sharedResolverOptions: sharedResolverOptions{
				IOStreams:        streams,
				CliParams:        cliParams,
				File:             solPath,
				TestName:         "render-tree-show-sensitive",
				ShowSensitive:    true,
				KvxOutputFlags:   flags.KvxOutputFlags{Output: "test"},
				sensitiveValues:  []any{"display-sensitive-token-8888", "zq"},
				credentialValues: []any{"zq"},
			},
		}
		res := &action.ExecutionResult{
			FinalStatus: action.ExecutionSucceeded,
			Actions: map[string]*action.ActionResult{
				"render": {
					Status: action.StatusSucceeded,
					Results: []map[string]any{
						{
							"path":    "app.yaml",
							"content": "token=display-sensitive-token-8888 bearer=tracked-tree-credential-7777",
							"cred":    "zq",
						},
					},
				},
			},
		}

		require.NoError(t, opts.writeActionTestOutput(ctx, res, nil))
		assert.Contains(t, stdout.String(), "--show-sensitive")
		assert.NotContains(t, stdout.String(), "tracked-tree-credential-7777")

		snapBytes, err := os.ReadFile(filepath.Join(dir, "testdata", "render-tree-show-sensitive.json"))
		require.NoError(t, err)
		snapStr := string(snapBytes)
		assert.Contains(t, snapStr, "display-sensitive-token-8888")
		assert.NotContains(t, snapStr, "tracked-tree-credential-7777")
		assert.NotContains(t, snapStr, `"zq"`)
		assert.Contains(t, snapStr, `"token=display-sensitive-token-8888 bearer=[REDACTED]"`)
	})
}

func TestActionTestGeneration_StripsPositionalSolutionRefAndReplaysEndToEnd(t *testing.T) {
	xdgData := t.TempDir()
	t.Setenv("XDG_DATA_HOME", xdgData)
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	xdg.Reload()
	t.Cleanup(xdg.Reload)

	const replaySolYAML = `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: sensitive-replay-app
  version: 1.2.3
spec:
  resolvers:
    apiSecret:
      type: string
      sensitive: true
      resolve:
        with:
          - provider: static
            inputs:
              value: sensitive-replay-secret-token
    shortPin:
      type: string
      sensitive: true
      resolve:
        with:
          - provider: static
            inputs:
              value: xy
    envName:
      type: string
      resolve:
        with:
          - provider: parameter
            inputs:
              key: env
          - provider: static
            inputs:
              value: staging
  workflow:
    actions:
      renderTree:
        provider: go-template
        inputs:
          operation: render-tree
          entries:
            - path: config.yaml
              content: "env={{ .envName }} secret={{ .apiSecret }}"
      deploy:
        dependsOn: [renderTree]
        provider: static
        inputs:
          value:
            env:
              rslvr: envName
            secret:
              rslvr: apiSecret
            pin:
              rslvr: shortPin
`

	localCat, err := catalog.NewLocalCatalog(logr.Discard())
	require.NoError(t, err)
	_, err = localCat.Store(context.Background(), catalog.Reference{
		Kind:    catalog.ArtifactKindSolution,
		Name:    "sensitive-replay-app",
		Version: semver.MustParse("1.2.3"),
	}, []byte(replaySolYAML), nil, nil, true)
	require.NoError(t, err)

	workDir := t.TempDir()
	solFile := filepath.Join(workDir, "solution.yaml")
	require.NoError(t, os.WriteFile(solFile, []byte(replaySolYAML), 0o600))

	makeCtx := func(streams *terminal.IOStreams, cliParams *settings.Run) context.Context {
		ctx := redact.WithSuppressGitHubActionsMasks(context.Background())
		ctx = settings.IntoContext(ctx, cliParams)
		ctx = logger.WithLogger(ctx, logger.Get(0))
		ctx = writer.WithWriter(ctx, writer.New(streams, cliParams))
		return provider.WithWorkingDirectory(ctx, workDir)
	}

	// 1. Standalone -o json outside functional test replay preserves sensitive resolver values.
	{
		var jsonOut, jsonErr bytes.Buffer
		streams := &terminal.IOStreams{Out: &jsonOut, ErrOut: &jsonErr}
		cliParams := settings.NewCliParams()
		cliParams.NoColor = true
		cliParams.ExitOnError = false

		cmd := CommandSolution(cliParams, streams, "scafctl/run")
		cmd.SetArgs([]string{"-f", solFile, "-o", "json"})
		cmd.SetContext(makeCtx(streams, cliParams))
		require.NoError(t, cmd.Execute(), "stderr: %s", jsonErr.String())
		assert.Contains(t, jsonOut.String(), "sensitive-replay-secret-token")
	}

	// 2. Generate three functional tests:
	//    a) mycli run action sensitive-replay-app@1.2.3 deploy env=prod -o test (positional ref must be stripped!)
	//    b) mycli run solution -f solution.yaml -o test (default redacted sensitive values)
	//    c) mycli run solution -f solution.yaml --show-sensitive -o test (--show-sensitive preserved on replay)
	var genActionOut, genActionErr bytes.Buffer
	{
		streams := &terminal.IOStreams{Out: &genActionOut, ErrOut: &genActionErr}
		cliParams := settings.NewCliParams()
		cliParams.BinaryName = "mycli"
		cliParams.NoColor = true
		cliParams.ExitOnError = false

		origWd, wdErr := os.Getwd()
		require.NoError(t, wdErr)
		require.NoError(t, os.Chdir(workDir))
		defer func() { _ = os.Chdir(origWd) }()

		actCmd := CommandAction(cliParams, streams, "mycli/run")
		actCmd.SetArgs([]string{"sensitive-replay-app@1.2.3", "deploy", "env=prod", "-o", "test", "--test-name", "gen-action-deploy"})
		actCmd.SetContext(makeCtx(streams, cliParams))
		require.NoError(t, actCmd.Execute(), "stderr: %s", genActionErr.String())

		assert.NotContains(t, genActionOut.String(), "sensitive-replay-app@1.2.3", "positional solution ref must be stripped from generated test args")
		assert.Contains(t, genActionOut.String(), "- deploy")
		assert.Contains(t, genActionOut.String(), "env=prod")
		assert.NotContains(t, genActionOut.String(), "sensitive-replay-secret-token")
	}

	var genSolOut, genSolErr bytes.Buffer
	{
		streams := &terminal.IOStreams{Out: &genSolOut, ErrOut: &genSolErr}
		cliParams := settings.NewCliParams()
		cliParams.BinaryName = "mycli"
		cliParams.NoColor = true
		cliParams.ExitOnError = false

		solCmd := CommandSolution(cliParams, streams, "mycli/run")
		solCmd.SetArgs([]string{"-f", solFile, "-o", "test", "--test-name", "gen-solution-redacted"})
		solCmd.SetContext(makeCtx(streams, cliParams))
		require.NoError(t, solCmd.Execute(), "stderr: %s", genSolErr.String())
		assert.NotContains(t, genSolOut.String(), "sensitive-replay-secret-token")

		snapBytes, readErr := os.ReadFile(filepath.Join(workDir, "testdata", "gen-solution-redacted.json"))
		require.NoError(t, readErr)
		assert.NotContains(t, string(snapBytes), "sensitive-replay-secret-token")
		assert.NotContains(t, string(snapBytes), `"xy"`)
		assert.Contains(t, string(snapBytes), redact.RedactedPlaceholder)
	}

	var genShowOut, genShowErr bytes.Buffer
	{
		streams := &terminal.IOStreams{Out: &genShowOut, ErrOut: &genShowErr}
		cliParams := settings.NewCliParams()
		cliParams.BinaryName = "mycli"
		cliParams.NoColor = true
		cliParams.ExitOnError = false

		showCmd := CommandSolution(cliParams, streams, "mycli/run")
		showCmd.SetArgs([]string{"-f", solFile, "--show-sensitive", "-o", "test", "--test-name", "gen-solution-revealed"})
		showCmd.SetContext(makeCtx(streams, cliParams))
		require.NoError(t, showCmd.Execute(), "stderr: %s", genShowErr.String())
		assert.Contains(t, genShowOut.String(), "--show-sensitive")
	}

	// 3. Append all three generated YAML cases verbatim into solution.yaml and execute soltesting.Runner!
	var suiteBuf strings.Builder
	suiteBuf.WriteString(replaySolYAML)
	suiteBuf.WriteString("  testing:\n    config:\n      skipBuiltins: true\n    cases:\n")
	for _, block := range []string{genActionOut.String(), genSolOut.String(), genShowOut.String()} {
		for _, line := range strings.Split(strings.TrimRight(block, "\n"), "\n") {
			suiteBuf.WriteString("      " + line + "\n")
		}
	}
	require.NoError(t, os.WriteFile(solFile, []byte(suiteBuf.String()), 0o600))

	discovered, err := soltesting.DiscoverSolutions(solFile)
	require.NoError(t, err)
	require.Len(t, discovered, 1)

	runner := &soltesting.Runner{
		BinaryName: "mycli",
		NewCommand: func(ios *terminal.IOStreams, _ func(int)) *cobra.Command {
			cp := settings.NewCliParams()
			cp.BinaryName = "mycli"
			cp.NoColor = true
			cp.ExitOnError = false
			root := &cobra.Command{
				Use:          "mycli",
				SilenceUsage: true,
				PersistentPreRun: func(c *cobra.Command, _ []string) {
					ctx := c.Context()
					ctx = settings.IntoContext(ctx, cp)
					ctx = logger.WithLogger(ctx, logger.Get(0))
					ctx = writer.WithWriter(ctx, writer.New(ios, cp))
					c.SetContext(ctx)
				},
			}
			root.AddCommand(CommandRun(cp, ios, "mycli"))
			return root
		},
	}

	results, runErr := runner.Run(context.Background(), discovered)
	require.NoError(t, runErr)
	require.Len(t, results, 3)
	for _, r := range results {
		assert.Equal(t, soltesting.StatusPass, r.Status, "test %q failed: %s\nstdout:\n%s\nstderr:\n%s", r.Test, r.Message, r.Stdout, r.Stderr)
	}
}

func TestWriteActionTestOutput_WarnValidationDiagnosticsMapKeysAndCwdReplay(t *testing.T) {
	t.Parallel()

	outerDir := t.TempDir()
	subDir := filepath.Join(outerDir, "sub")
	require.NoError(t, os.MkdirAll(subDir, 0o700))
	solFile := filepath.Join(subDir, "solution.yaml")

	warnSolYAML := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: warn-cwd-replay
  version: 1.0.0
spec:
  resolvers:
    apiToken:
      type: string
      sensitive: true
      resolve:
        with:
          - provider: static
            inputs:
              value: "sensitive-warn-secret-4321"
      validate:
        with:
          - provider: validation
            inputs:
              match: "^prod-"
              message:
                tmpl: "token {{ .__self }} must start with prod-"
    shortKey:
      type: string
      sensitive: true
      resolve:
        with:
          - provider: static
            inputs:
              value: "xy"
    unusedCheck:
      type: string
      resolve:
        with:
          - provider: static
            inputs:
              value: "draft"
      validate:
        with:
          - provider: validation
            inputs:
              match: "^published$"
  workflow:
    actions:
      emit:
        provider: static
        inputs:
          value:
            expr: '{"leaked": {_.shortKey: "public"}, "banner": "using " + _.apiToken, "duration": "30s"}'
`
	require.NoError(t, os.WriteFile(solFile, []byte(warnSolYAML), 0o600))

	makeCwdCtx := func(streams *terminal.IOStreams, cliParams *settings.Run) context.Context {
		ctx := provider.WithWorkingDirectory(context.Background(), subDir)
		ctx = settings.IntoContext(ctx, cliParams)
		ctx = logger.WithLogger(ctx, logger.Get(0))
		ctx = redact.WithSuppressGitHubActionsMasks(ctx)
		return writer.WithWriter(ctx, writer.New(streams, cliParams))
	}

	// 1. Auto-discover subDir/solution.yaml via logical --cwd (without os.Chdir) on 'run solution --on-validation-error warn -o test'
	var genSolOut, genSolErr bytes.Buffer
	{
		streams := &terminal.IOStreams{Out: &genSolOut, ErrOut: &genSolErr}
		cliParams := settings.NewCliParams()
		cliParams.BinaryName = "mycli"
		cliParams.NoColor = true
		cliParams.ExitOnError = false

		solCmd := CommandSolution(cliParams, streams, "mycli/run")
		solCmd.SetArgs([]string{"--on-validation-error", "warn", "-o", "test", "--test-name", "warn-sol-case"})
		solCmd.SetContext(makeCwdCtx(streams, cliParams))
		require.NoError(t, solCmd.Execute(), "stderr: %s", genSolErr.String())
		assert.Contains(t, genSolOut.String(), "--on-validation-error")
		assert.Contains(t, genSolOut.String(), "warn")
		assert.NotContains(t, genSolOut.String(), "sensitive-warn-secret-4321")
		assert.NotContains(t, genSolOut.String(), `"xy"`)
		assert.NotContains(t, genSolErr.String(), "sensitive-warn-secret-4321")

		snapPath := filepath.Join(subDir, "testdata", "warn-sol-case.json")
		snapBytes, err := os.ReadFile(snapPath)
		require.NoError(t, err, "snapshot must be written under logical --cwd subDir/testdata")
		snapStr := string(snapBytes)
		assert.NotContains(t, snapStr, "sensitive-warn-secret-4321")
		assert.NotContains(t, snapStr, `"xy"`)
		assert.Contains(t, snapStr, `"diagnostics"`)
		assert.Contains(t, snapStr, redact.RedactedPlaceholder)
		assert.Contains(t, snapStr, `"duration": "<DURATION>"`)
		assert.Contains(t, snapStr, `"duration": "30s"`, "provider result duration must not be masked by top-level envelope duration mask")
	}

	// Verify fatal validation error under '-o test' scrubs numeric sensitive resolver from stderr.
	{
		numSolFile := filepath.Join(outerDir, "num-fail.yaml")
		numSolYAML := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: num-fail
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
              value: 12345
      validate:
        with:
          - provider: validation
            inputs:
              expression: "__self > 99999"
              message:
                tmpl: "pin {{ .__self }} rejected"
  workflow:
    actions:
      noop:
        provider: static
        inputs:
          value: "ok"
`
		require.NoError(t, os.WriteFile(numSolFile, []byte(numSolYAML), 0o600))

		var failOut, failErr bytes.Buffer
		streams := &terminal.IOStreams{Out: &failOut, ErrOut: &failErr}
		cliParams := settings.NewCliParams()
		cliParams.NoColor = true
		cliParams.ExitOnError = false

		failCmd := CommandSolution(cliParams, streams, "mycli/run")
		failCmd.SetArgs([]string{"-f", numSolFile, "-o", "test"})
		failCmd.SetContext(makeCwdCtx(streams, cliParams))
		err := failCmd.Execute()
		require.Error(t, err)
		assert.Equal(t, exitcode.ValidationFailed, exitcode.GetCode(err))
		assert.NotContains(t, failErr.String(), "12345")
		assert.Contains(t, failErr.String(), redact.RedactedPlaceholder)
	}

	// 2. Same via 'run action emit --on-validation-error warn -o test'
	var genActOut, genActErr bytes.Buffer
	{
		streams := &terminal.IOStreams{Out: &genActOut, ErrOut: &genActErr}
		cliParams := settings.NewCliParams()
		cliParams.BinaryName = "mycli"
		cliParams.NoColor = true
		cliParams.ExitOnError = false

		actCmd := CommandAction(cliParams, streams, "mycli/run")
		actCmd.SetArgs([]string{"emit", "--resolve-all", "--on-validation-error", "warn", "-o", "test", "--test-name", "warn-act-case"})
		actCmd.SetContext(makeCwdCtx(streams, cliParams))
		require.NoError(t, actCmd.Execute(), "stderr: %s", genActErr.String())
		assert.Contains(t, genActOut.String(), "--resolve-all")
		assert.Contains(t, genActOut.String(), "--on-validation-error")
		assert.Contains(t, genActOut.String(), "warn")
		assert.NotContains(t, genActOut.String(), "sensitive-warn-secret-4321")
		assert.NotContains(t, genActOut.String(), `"xy"`)
		assert.NotContains(t, genActErr.String(), "sensitive-warn-secret-4321")

		snapPath := filepath.Join(subDir, "testdata", "warn-act-case.json")
		snapBytes, err := os.ReadFile(snapPath)
		require.NoError(t, err)
		assert.NotContains(t, string(snapBytes), "sensitive-warn-secret-4321")
		assert.NotContains(t, string(snapBytes), `"xy"`)
	}

	// 2b. Also generate 'run resolver apiToken -o test' under default warn validation so __status/__diagnostics replay cleanly.
	var genResOut, genResErr bytes.Buffer
	{
		streams := &terminal.IOStreams{Out: &genResOut, ErrOut: &genResErr}
		cliParams := settings.NewCliParams()
		cliParams.BinaryName = "mycli"
		cliParams.NoColor = true
		cliParams.ExitOnError = false

		resCmd := CommandResolver(cliParams, streams, "mycli/run")
		resCmd.SetArgs([]string{"apiToken", "-o", "test", "--test-name", "warn-res-case"})
		resCmd.SetContext(makeCwdCtx(streams, cliParams))
		require.NoError(t, resCmd.Execute(), "stderr: %s", genResErr.String())

		snapPath := filepath.Join(subDir, "testdata", "warn-res-case.json")
		snapBytes, err := os.ReadFile(snapPath)
		require.NoError(t, err)
		assert.Contains(t, string(snapBytes), `"__status": "failed"`)
		assert.Contains(t, string(snapBytes), `"__diagnostics"`)
	}

	// 3. Replay all three generated test cases end-to-end with soltesting.Runner.
	var suiteBuf strings.Builder
	suiteBuf.WriteString(warnSolYAML)
	suiteBuf.WriteString("  testing:\n    config:\n      skipBuiltins: true\n    cases:\n")
	for _, block := range []string{genSolOut.String(), genActOut.String(), genResOut.String()} {
		for _, line := range strings.Split(strings.TrimRight(block, "\n"), "\n") {
			suiteBuf.WriteString("      " + line + "\n")
		}
	}
	require.NoError(t, os.WriteFile(solFile, []byte(suiteBuf.String()), 0o600))

	discovered, err := soltesting.DiscoverSolutions(solFile)
	require.NoError(t, err)
	require.Len(t, discovered, 1)

	runner := &soltesting.Runner{
		BinaryName: "mycli",
		NewCommand: func(ios *terminal.IOStreams, _ func(int)) *cobra.Command {
			cp := settings.NewCliParams()
			cp.BinaryName = "mycli"
			cp.NoColor = true
			cp.ExitOnError = false
			root := &cobra.Command{
				Use:          "mycli",
				SilenceUsage: true,
				PersistentPreRun: func(c *cobra.Command, _ []string) {
					ctx := c.Context()
					ctx = settings.IntoContext(ctx, cp)
					ctx = logger.WithLogger(ctx, logger.Get(0))
					ctx = writer.WithWriter(ctx, writer.New(ios, cp))
					c.SetContext(ctx)
				},
			}
			root.AddCommand(CommandRun(cp, ios, "mycli"))
			return root
		},
	}

	results, runErr := runner.Run(context.Background(), discovered)
	require.NoError(t, runErr)
	require.Len(t, results, 3)
	for _, r := range results {
		assert.Equal(t, soltesting.StatusPass, r.Status, "test %q failed: %s\nstdout:\n%s\nstderr:\n%s", r.Test, r.Message, r.Stdout, r.Stderr)
	}
}

func TestCommandSolution_EmbedderDefaultOutputDirAndConfigPrecedence(t *testing.T) {
	const solYAML = `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: embedder-out-test
  version: 1.0.0
spec:
  workflow:
    defaultOutputDir: mycli-default
    actions:
      announce:
        provider: message
        inputs:
          message:
            expr: '"dir=" + __outputDir'
    outputs:
      dir:
        value:
          expr: __outputDir
`
	workDir := t.TempDir()
	solFile := filepath.Join(workDir, "solution.yaml")
	require.NoError(t, os.WriteFile(solFile, []byte(solYAML), 0o600))

	cfgDir := filepath.Join(t.TempDir(), "cfg-out")

	runEmbedder := func(args []string, appCfg *config.Config) string {
		var stdout, stderr bytes.Buffer
		streams := &terminal.IOStreams{Out: &stdout, ErrOut: &stderr}
		cliParams := settings.NewCliParams()
		cliParams.BinaryName = "mycli"
		cliParams.NoColor = true
		cliParams.ExitOnError = false

		cmd := CommandSolution(cliParams, streams, "mycli/run")
		cmd.SetArgs(append([]string{"-f", solFile, "-o", "json"}, args...))
		ctx := provider.WithWorkingDirectory(context.Background(), workDir)
		ctx = settings.IntoContext(ctx, cliParams)
		ctx = logger.WithLogger(ctx, logger.Get(0))
		ctx = writer.WithWriter(ctx, writer.New(streams, cliParams))
		if appCfg != nil {
			ctx = config.WithConfig(ctx, appCfg)
		}
		cmd.SetContext(ctx)
		require.NoError(t, cmd.Execute(), "stderr: %s", stderr.String())
		return stdout.String()
	}

	// 1. Default: falls back to spec.workflow.defaultOutputDir under non-default binary name.
	outDefault := runEmbedder(nil, nil)
	assert.Contains(t, outDefault, filepath.Join(workDir, "mycli-default"))

	// 2. Config action.outputDir overrides spec.workflow.defaultOutputDir.
	outConfig := runEmbedder(nil, &config.Config{Action: config.ActionConfig{OutputDir: cfgDir}})
	assert.Contains(t, outConfig, cfgDir)

	// 3. Explicit --output-dir . overrides both config action.outputDir and defaultOutputDir.
	outFlag := runEmbedder([]string{"--output-dir", "."}, &config.Config{Action: config.ActionConfig{OutputDir: cfgDir}})
	assert.Contains(t, outFlag, filepath.Clean(workDir))
	assert.NotContains(t, outFlag, cfgDir)
}

func TestSolutionOptions_Run_InvalidDynamicDefaultOutputDirRedactsSecret(t *testing.T) {
	const solYAML = `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: redact-default-out
  version: 1.0.0
spec:
  resolvers:
    secretPart:
      sensitive: true
      resolve:
        with:
          - provider: static
            inputs:
              value: super-secret-segment
  workflow:
    defaultOutputDir:
      expr: '"../" + _.secretPart'
    actions:
      announce:
        provider: message
        inputs:
          message: hi
`
	workDir := t.TempDir()
	solFile := filepath.Join(workDir, "solution.yaml")
	require.NoError(t, os.WriteFile(solFile, []byte(solYAML), 0o600))

	var stdout, stderr bytes.Buffer
	streams := &terminal.IOStreams{Out: &stdout, ErrOut: &stderr}
	cliParams := settings.NewCliParams()
	cliParams.NoColor = true
	cliParams.ExitOnError = false

	cmd := CommandSolution(cliParams, streams, "scafctl/run")
	cmd.SetArgs([]string{"-f", solFile})
	ctx := redact.WithSuppressGitHubActionsMasks(provider.WithWorkingDirectory(context.Background(), workDir))
	ctx = settings.IntoContext(ctx, cliParams)
	ctx = logger.WithLogger(ctx, logger.Get(0))
	ctx = writer.WithWriter(ctx, writer.New(streams, cliParams))
	cmd.SetContext(ctx)

	err := cmd.Execute()
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "super-secret-segment")
	assert.Contains(t, err.Error(), "cannot reference secrets or sensitive resolvers")
}
