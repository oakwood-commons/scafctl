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
	"sync/atomic"
	"testing"
	"time"

	"github.com/Masterminds/semver/v3"
	"github.com/go-logr/logr"
	"github.com/oakwood-commons/scafctl/pkg/catalog"
	"github.com/oakwood-commons/scafctl/pkg/celexp"
	"github.com/oakwood-commons/scafctl/pkg/cmd/flags"
	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/logger"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/provider/builtin/debugprovider"
	"github.com/oakwood-commons/scafctl/pkg/redact"
	"github.com/oakwood-commons/scafctl/pkg/resolver"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/solution/execute"
	"github.com/oakwood-commons/scafctl/pkg/solution/load"
	"github.com/oakwood-commons/scafctl/pkg/solution/source"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCommandResolver(t *testing.T) {
	t.Parallel()

	streams, _, _ := terminal.NewTestIOStreams()
	cliParams := settings.NewCliParams()

	cmd := CommandResolver(cliParams, streams, "")

	assert.Equal(t, "resolver [resolver-name...] [key=value...]", cmd.Use)
	assert.NotEmpty(t, cmd.Short)
	assert.Contains(t, cmd.Aliases, "res")
	assert.Contains(t, cmd.Aliases, "resolvers")

	// Verify shared resolver flags exist
	ff := cmd.Flags()
	assert.NotNil(t, ff.Lookup("file"))
	assert.NotNil(t, ff.Lookup("resolver"))
	assert.NotNil(t, ff.Lookup("output"))
	assert.NotNil(t, ff.Lookup("resolve-all"))
	assert.NotNil(t, ff.Lookup("progress"))
	assert.NotNil(t, ff.Lookup("warn-value-size"))
	assert.NotNil(t, ff.Lookup("max-value-size"))
	assert.NotNil(t, ff.Lookup("resolver-timeout"))
	assert.NotNil(t, ff.Lookup("phase-timeout"))

	// Verify resolver-specific flags
	assert.NotNil(t, ff.Lookup("include-deps"))
	assert.NotNil(t, ff.Lookup("skip-transform"))

	// Should NOT have solution-specific flags
	assert.Nil(t, ff.Lookup("action-timeout"))
}

func TestCommandResolver_FlagDefaults(t *testing.T) {
	t.Parallel()

	streams, _, _ := terminal.NewTestIOStreams()
	cliParams := settings.NewCliParams()

	cmd := CommandResolver(cliParams, streams, "")
	ff := cmd.Flags()

	file, err := ff.GetString("file")
	require.NoError(t, err)
	assert.Empty(t, file)

	output, err := ff.GetString("output")
	require.NoError(t, err)
	assert.Equal(t, "auto", output)

	includeDeps, err := ff.GetBool("include-deps")
	require.NoError(t, err)
	assert.False(t, includeDeps)

	skipTransform, err := ff.GetBool("skip-transform")
	require.NoError(t, err)
	assert.False(t, skipTransform)

	progress, err := ff.GetString("progress")
	require.NoError(t, err)
	assert.Equal(t, settings.DefaultProgressMode, progress)
	require.NotNil(t, ff.Lookup("progress"))
	assert.Equal(t, "tty", ff.Lookup("progress").NoOptDefVal)

	resolveAll, err := ff.GetBool("resolve-all")
	require.NoError(t, err)
	assert.False(t, resolveAll)

	resolverTimeout, err := ff.GetDuration("resolver-timeout")
	require.NoError(t, err)
	assert.Equal(t, 30*time.Second, resolverTimeout)

	phaseTimeout, err := ff.GetDuration("phase-timeout")
	require.NoError(t, err)
	assert.Equal(t, 5*time.Minute, phaseTimeout)

	noState, err := ff.GetBool("no-state")
	require.NoError(t, err)
	assert.False(t, noState)
}

func TestResolverOptions_Run_NoFile(t *testing.T) {
	t.Parallel()

	var stdout, stderr bytes.Buffer
	streams := &terminal.IOStreams{
		In:     nil,
		Out:    &stdout,
		ErrOut: &stderr,
	}
	cliParams := settings.NewCliParams()
	cliParams.ExitOnError = false

	opts := &ResolverOptions{
		sharedResolverOptions: sharedResolverOptions{
			IOStreams: streams,
			CliParams: cliParams,
			File:      "",
		},
	}

	lgr := logger.Get(0)
	ctx := logger.WithLogger(context.Background(), lgr)

	err := opts.Run(ctx)
	assert.Error(t, err)
}

func TestResolverOptions_Run_FileNotFound(t *testing.T) {
	t.Parallel()

	var stdout, stderr bytes.Buffer
	streams := &terminal.IOStreams{
		In:     nil,
		Out:    &stdout,
		ErrOut: &stderr,
	}
	cliParams := settings.NewCliParams()
	cliParams.ExitOnError = false

	opts := &ResolverOptions{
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

func TestResolverOptions_Run_AllResolvers(t *testing.T) {
	t.Parallel()

	tmpDir := t.TempDir()
	solutionPath := filepath.Join(tmpDir, "solution.yaml")
	solutionContent := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: resolver-all-test
  version: 1.0.0
spec:
  resolvers:
    greeting:
      resolve:
        with:
          - provider: static
            inputs:
              value: hello
    farewell:
      resolve:
        with:
          - provider: static
            inputs:
              value: goodbye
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

	opts := &ResolverOptions{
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
	require.NoError(t, err)

	output := stdout.String()
	assert.Contains(t, output, "hello")
	assert.Contains(t, output, "goodbye")
}

func TestResolverOptions_Run_NamedResolvers(t *testing.T) {
	t.Parallel()

	tmpDir := t.TempDir()
	solutionPath := filepath.Join(tmpDir, "solution.yaml")
	solutionContent := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: named-resolver-test
  version: 1.0.0
spec:
  resolvers:
    base:
      resolve:
        with:
          - provider: static
            inputs:
              value: base-value
    dependent:
      resolve:
        with:
          - provider: static
            inputs:
              value:
                rslvr: base
    independent:
      resolve:
        with:
          - provider: static
            inputs:
              value: independent-value
`
	err := os.WriteFile(solutionPath, []byte(solutionContent), 0o600)
	require.NoError(t, err)

	t.Run("default omits transitive dependencies from output", func(t *testing.T) {
		t.Parallel()

		var stdout, stderr bytes.Buffer
		streams := &terminal.IOStreams{
			In:     nil,
			Out:    &stdout,
			ErrOut: &stderr,
		}
		cliParams := settings.NewCliParams()
		cliParams.ExitOnError = false

		opts := &ResolverOptions{
			sharedResolverOptions: sharedResolverOptions{
				IOStreams:       streams,
				CliParams:       cliParams,
				File:            solutionPath,
				KvxOutputFlags:  flags.KvxOutputFlags{Output: "json"},
				ResolverTimeout: 30 * time.Second,
				PhaseTimeout:    5 * time.Minute,
				registry:        testRegistry(),
			},
			Names: []string{"dependent"},
		}

		lgr := logger.Get(0)
		ctx := logger.WithLogger(context.Background(), lgr)

		runErr := opts.Run(ctx)
		require.NoError(t, runErr)

		var result map[string]any
		require.NoError(t, json.Unmarshal(stdout.Bytes(), &result))
		assert.Equal(t, map[string]any{"dependent": "base-value"}, result)
	})

	t.Run("include-deps emits transitive dependencies alongside requested resolver", func(t *testing.T) {
		t.Parallel()

		var stdout, stderr bytes.Buffer
		streams := &terminal.IOStreams{
			In:     nil,
			Out:    &stdout,
			ErrOut: &stderr,
		}
		cliParams := settings.NewCliParams()
		cliParams.ExitOnError = false

		opts := &ResolverOptions{
			sharedResolverOptions: sharedResolverOptions{
				IOStreams:       streams,
				CliParams:       cliParams,
				File:            solutionPath,
				KvxOutputFlags:  flags.KvxOutputFlags{Output: "json"},
				ResolverTimeout: 30 * time.Second,
				PhaseTimeout:    5 * time.Minute,
				registry:        testRegistry(),
			},
			Names:       []string{"dependent"},
			IncludeDeps: true,
		}

		lgr := logger.Get(0)
		ctx := logger.WithLogger(context.Background(), lgr)

		runErr := opts.Run(ctx)
		require.NoError(t, runErr)

		var result map[string]any
		require.NoError(t, json.Unmarshal(stdout.Bytes(), &result))
		assert.Equal(t, map[string]any{
			"base":      "base-value",
			"dependent": "base-value",
		}, result)
	})
}

func TestResolverOptions_Run_MultipleNamedResolvers(t *testing.T) {
	t.Parallel()

	tmpDir := t.TempDir()
	solutionPath := filepath.Join(tmpDir, "solution.yaml")
	solutionContent := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: multi-named-resolver-test
  version: 1.0.0
spec:
  resolvers:
    env:
      type: string
      resolve:
        with:
          - provider: static
            inputs:
              value: production
    region:
      type: string
      resolve:
        with:
          - provider: static
            inputs:
              value: us-west-2
    host:
      type: string
      resolve:
        with:
          - provider: static
            inputs:
              value:
                rslvr: env
    port:
      type: int
      resolve:
        with:
          - provider: static
            inputs:
              value: 8080
    url:
      type: string
      resolve:
        with:
          - provider: static
            inputs:
              value:
                rslvr: host
    unrelated:
      type: string
      resolve:
        with:
          - provider: static
            inputs:
              value: should-not-appear
`
	err := os.WriteFile(solutionPath, []byte(solutionContent), 0o600)
	require.NoError(t, err)

	t.Run("default scopes output to requested resolver names", func(t *testing.T) {
		t.Parallel()

		var stdout, stderr bytes.Buffer
		streams := &terminal.IOStreams{
			In:     nil,
			Out:    &stdout,
			ErrOut: &stderr,
		}
		cliParams := settings.NewCliParams()
		cliParams.ExitOnError = false

		opts := &ResolverOptions{
			sharedResolverOptions: sharedResolverOptions{
				IOStreams:       streams,
				CliParams:       cliParams,
				File:            solutionPath,
				KvxOutputFlags:  flags.KvxOutputFlags{Output: "json"},
				ResolverTimeout: 30 * time.Second,
				PhaseTimeout:    5 * time.Minute,
				registry:        testRegistry(),
			},
			Names: []string{"host", "port"},
		}

		lgr := logger.Get(0)
		ctx := logger.WithLogger(context.Background(), lgr)

		runErr := opts.Run(ctx)
		require.NoError(t, runErr)

		var result map[string]any
		require.NoError(t, json.Unmarshal(stdout.Bytes(), &result))

		assert.Equal(t, "production", result["host"])
		assert.Equal(t, float64(8080), result["port"])
		assert.NotContains(t, result, "env")
		assert.NotContains(t, result, "url")
		assert.NotContains(t, result, "unrelated")
		assert.NotContains(t, result, "region")
	})

	t.Run("include-deps includes transitive dependency env", func(t *testing.T) {
		t.Parallel()

		var stdout, stderr bytes.Buffer
		streams := &terminal.IOStreams{
			In:     nil,
			Out:    &stdout,
			ErrOut: &stderr,
		}
		cliParams := settings.NewCliParams()
		cliParams.ExitOnError = false

		opts := &ResolverOptions{
			sharedResolverOptions: sharedResolverOptions{
				IOStreams:       streams,
				CliParams:       cliParams,
				File:            solutionPath,
				KvxOutputFlags:  flags.KvxOutputFlags{Output: "json"},
				ResolverTimeout: 30 * time.Second,
				PhaseTimeout:    5 * time.Minute,
				registry:        testRegistry(),
			},
			Names:       []string{"host", "port"},
			IncludeDeps: true,
		}

		lgr := logger.Get(0)
		ctx := logger.WithLogger(context.Background(), lgr)

		runErr := opts.Run(ctx)
		require.NoError(t, runErr)

		var result map[string]any
		require.NoError(t, json.Unmarshal(stdout.Bytes(), &result))

		assert.Contains(t, result, "host")
		assert.Contains(t, result, "port")
		assert.Contains(t, result, "env")
		assert.NotContains(t, result, "url")
		assert.NotContains(t, result, "unrelated")
		assert.NotContains(t, result, "region")
	})
}

func TestResolverOptions_Run_UnknownName(t *testing.T) {
	t.Parallel()

	tmpDir := t.TempDir()
	solutionPath := filepath.Join(tmpDir, "solution.yaml")
	solutionContent := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: unknown-resolver-test
  version: 1.0.0
spec:
  resolvers:
    existing:
      resolve:
        with:
          - provider: static
            inputs:
              value: existing-value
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

	opts := &ResolverOptions{
		sharedResolverOptions: sharedResolverOptions{
			IOStreams:       streams,
			CliParams:       cliParams,
			File:            solutionPath,
			KvxOutputFlags:  flags.KvxOutputFlags{Output: "json"},
			ResolverTimeout: 30 * time.Second,
			PhaseTimeout:    5 * time.Minute,
			registry:        testRegistry(),
		},
		Names: []string{"nonexistent"},
	}

	lgr := logger.Get(0)
	ctx := logger.WithLogger(context.Background(), lgr)

	err = opts.Run(ctx)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "unknown resolver(s): nonexistent")
	assert.Contains(t, err.Error(), "existing")
}

func TestResolverOptions_Run_ExecutionMetadataAlwaysIncluded(t *testing.T) {
	t.Parallel()

	tmpDir := t.TempDir()
	solutionPath := filepath.Join(tmpDir, "solution.yaml")
	solutionContent := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: verbose-resolver-test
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

	var stdout, stderr bytes.Buffer
	streams := &terminal.IOStreams{
		In:     nil,
		Out:    &stdout,
		ErrOut: &stderr,
	}
	cliParams := settings.NewCliParams()
	cliParams.ExitOnError = false

	opts := &ResolverOptions{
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
	require.NoError(t, err)

	// Verbose metadata is included in stdout output, not stderr
	output := stdout.String()
	assert.Contains(t, output, "hello")
	assert.Contains(t, output, "__execution")
	assert.Contains(t, output, "resolvers")
	assert.Contains(t, output, "summary")

	// Parse JSON to validate structure
	var result map[string]any
	err = json.Unmarshal([]byte(output), &result)
	require.NoError(t, err)

	// Verify __execution exists and has expected sections
	execution, ok := result["__execution"].(map[string]any)
	require.True(t, ok, "__execution should be a map")

	// Check resolvers section
	resolversMeta, ok := execution["resolvers"].(map[string]any)
	require.True(t, ok, "resolvers section should be a map")

	greetingMeta, ok := resolversMeta["greeting"].(map[string]any)
	require.True(t, ok, "greeting resolver metadata should exist")
	assert.Equal(t, "static", greetingMeta["provider"])
	assert.Equal(t, "success", greetingMeta["status"])
	assert.Contains(t, greetingMeta, "phase")
	assert.Contains(t, greetingMeta, "duration")
	assert.Contains(t, greetingMeta, "dependencies")

	// Check summary section
	summary, ok := execution["summary"].(map[string]any)
	require.True(t, ok, "summary section should be a map")
	assert.Contains(t, summary, "totalDuration")
	assert.Contains(t, summary, "resolverCount")
	assert.Contains(t, summary, "phaseCount")
	assert.Equal(t, float64(1), summary["resolverCount"])
}

func TestResolverOptions_Run_ShowExecution(t *testing.T) {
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

	var stdout, stderr bytes.Buffer
	streams := &terminal.IOStreams{
		In:     nil,
		Out:    &stdout,
		ErrOut: &stderr,
	}
	cliParams := settings.NewCliParams()
	cliParams.ExitOnError = false

	opts := &ResolverOptions{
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
	require.NoError(t, err)

	output := stdout.String()
	assert.Contains(t, output, "hello")
	assert.Contains(t, output, "__execution", "__execution should be present when --show-execution is set")

	// Parse JSON to validate structure
	var result map[string]any
	err = json.Unmarshal([]byte(output), &result)
	require.NoError(t, err)

	_, hasExecution := result["__execution"]
	assert.True(t, hasExecution, "__execution key should exist in output when --show-execution is set")

	// Resolver values should still be present
	assert.Equal(t, "hello", result["greeting"])
}

func TestResolverOptions_Run_EmptySolution(t *testing.T) {
	t.Parallel()

	tmpDir := t.TempDir()
	solutionPath := filepath.Join(tmpDir, "solution.yaml")
	solutionContent := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: empty-resolver-test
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
	cliParams.ExitOnError = false

	opts := &ResolverOptions{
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
	require.NoError(t, err)

	assert.Contains(t, stdout.String(), "{}")
}

func TestResolverOptions_Run_SensitiveRedaction_TableRedacts(t *testing.T) {
	t.Parallel()

	tmpDir := t.TempDir()
	solutionPath := filepath.Join(tmpDir, "solution.yaml")
	solutionContent := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: sensitive-resolver-test
  version: 1.0.0
spec:
  resolvers:
    secret:
      sensitive: true
      resolve:
        with:
          - provider: static
            inputs:
              value: super-secret
    public:
      resolve:
        with:
          - provider: static
            inputs:
              value: public-data
`
	err := os.WriteFile(solutionPath, []byte(solutionContent), 0o600)
	require.NoError(t, err)

	// Table format should redact sensitive values (human-facing)
	var stdout, stderr bytes.Buffer
	streams := &terminal.IOStreams{
		In:     nil,
		Out:    &stdout,
		ErrOut: &stderr,
	}
	cliParams := settings.NewCliParams()
	cliParams.ExitOnError = false

	opts := &ResolverOptions{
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

	// Table output (using json since table requires TTY, but test the redaction logic directly)
	// Test buildResolverOutputMap with table format
	sol := &solution.Solution{}
	sol.Spec.Resolvers = map[string]*resolver.Resolver{
		"secret": {Name: "secret", Sensitive: true},
		"public": {Name: "public", Sensitive: false},
	}

	tableOpts := &sharedResolverOptions{
		KvxOutputFlags: flags.KvxOutputFlags{Output: "table"},
	}
	results := tableOpts.buildResolverOutputMap(
		map[string]any{"secret": "super-secret", "public": "public-data"},
		sol,
	)
	assert.Equal(t, "[REDACTED]", results["secret"])
	assert.Equal(t, "public-data", results["public"])

	// Also verify full Run path with json format reveals values
	err = opts.Run(ctx)
	require.NoError(t, err)

	output := stdout.String()
	assert.Contains(t, output, "super-secret", "JSON output should reveal sensitive values")
	assert.Contains(t, output, "public-data")
}

func TestResolverOptions_Run_SensitiveRedaction_JSONReveals(t *testing.T) {
	t.Parallel()

	tmpDir := t.TempDir()
	solutionPath := filepath.Join(tmpDir, "solution.yaml")
	solutionContent := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: sensitive-json-test
  version: 1.0.0
spec:
  resolvers:
    secret:
      sensitive: true
      resolve:
        with:
          - provider: static
            inputs:
              value: super-secret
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

	opts := &ResolverOptions{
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
	require.NoError(t, err)

	output := stdout.String()
	// JSON output should reveal sensitive values (machine-facing, Terraform model)
	assert.Contains(t, output, "super-secret", "JSON output should reveal sensitive values")
	assert.NotContains(t, output, "[REDACTED]", "JSON output should not redact")
	assert.Contains(t, output, "public-data")
}

func TestResolverOptions_Run_SensitiveRedaction_YAMLReveals(t *testing.T) {
	t.Parallel()

	tmpDir := t.TempDir()
	solutionPath := filepath.Join(tmpDir, "solution.yaml")
	solutionContent := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: sensitive-yaml-test
  version: 1.0.0
spec:
  resolvers:
    secret:
      sensitive: true
      resolve:
        with:
          - provider: static
            inputs:
              value: super-secret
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

	opts := &ResolverOptions{
		sharedResolverOptions: sharedResolverOptions{
			IOStreams:       streams,
			CliParams:       cliParams,
			File:            solutionPath,
			KvxOutputFlags:  flags.KvxOutputFlags{Output: "yaml"},
			ResolverTimeout: 30 * time.Second,
			PhaseTimeout:    5 * time.Minute,
			registry:        testRegistry(),
		},
		ShowExecution: true,
	}

	lgr := logger.Get(0)
	ctx := logger.WithLogger(context.Background(), lgr)

	err = opts.Run(ctx)
	require.NoError(t, err)

	output := stdout.String()
	// YAML output should also reveal sensitive values (machine-facing)
	assert.Contains(t, output, "super-secret", "YAML output should reveal sensitive values")
	assert.NotContains(t, output, "[REDACTED]", "YAML output should not redact")
	assert.Contains(t, output, "public-data")
}

func TestResolverOptions_Run_SensitiveRedaction_ShowSensitiveFlag(t *testing.T) {
	t.Parallel()

	// Test that --show-sensitive reveals values even in table format
	sol := &solution.Solution{}
	sol.Spec.Resolvers = map[string]*resolver.Resolver{
		"secret": {Name: "secret", Sensitive: true},
		"public": {Name: "public", Sensitive: false},
	}

	resolverData := map[string]any{
		"secret": "super-secret",
		"public": "public-data",
	}

	// Table format with --show-sensitive should reveal values
	opts := &sharedResolverOptions{
		KvxOutputFlags: flags.KvxOutputFlags{Output: "table"},
		ShowSensitive:  true,
	}
	results := opts.buildResolverOutputMap(resolverData, sol)
	assert.Equal(t, "super-secret", results["secret"], "--show-sensitive should reveal in table format")
	assert.Equal(t, "public-data", results["public"])
}

func TestShouldRedactSensitive(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name          string
		format        string
		showSensitive bool
		wantRedact    bool
	}{
		{name: "table redacts", format: "table", showSensitive: false, wantRedact: true},
		{name: "empty format redacts (defaults to table)", format: "", showSensitive: false, wantRedact: true},
		{name: "json reveals", format: "json", showSensitive: false, wantRedact: false},
		{name: "yaml reveals", format: "yaml", showSensitive: false, wantRedact: false},
		{name: "quiet reveals", format: "quiet", showSensitive: false, wantRedact: false},
		{name: "csv reveals", format: "csv", showSensitive: false, wantRedact: false},
		{name: "toml reveals", format: "toml", showSensitive: false, wantRedact: false},
		{name: "mermaid reveals", format: "mermaid", showSensitive: false, wantRedact: false},
		{name: "table with show-sensitive reveals", format: "table", showSensitive: true, wantRedact: false},
		{name: "json with show-sensitive reveals", format: "json", showSensitive: true, wantRedact: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			opts := &sharedResolverOptions{
				KvxOutputFlags: flags.KvxOutputFlags{Output: tt.format},
				ShowSensitive:  tt.showSensitive,
			}
			assert.Equal(t, tt.wantRedact, opts.shouldRedactSensitive())
		})
	}
}

func TestResolverOptions_Run_MaxValueSizeExceeded(t *testing.T) {
	t.Parallel()

	tmpDir := t.TempDir()
	solutionPath := filepath.Join(tmpDir, "solution.yaml")
	solutionContent := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: max-size-resolver-test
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

	opts := &ResolverOptions{
		sharedResolverOptions: sharedResolverOptions{
			IOStreams:       streams,
			CliParams:       cliParams,
			File:            solutionPath,
			KvxOutputFlags:  flags.KvxOutputFlags{Output: "json"},
			MaxValueSize:    10,
			ResolverTimeout: 30 * time.Second,
			PhaseTimeout:    5 * time.Minute,
			registry:        testRegistry(),
		},
	}

	lgr := logger.Get(0)
	ctx := logger.WithLogger(context.Background(), lgr)

	err = opts.Run(ctx)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "exceeds maximum")
}

func TestResolverProviderName(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		resolver *resolver.Resolver
		expected string
	}{
		{
			name: "with provider",
			resolver: &resolver.Resolver{
				Resolve: &resolver.ResolvePhase{
					With: []resolver.ProviderSource{{Provider: "static"}},
				},
			},
			expected: "static",
		},
		{
			name:     "nil resolve",
			resolver: &resolver.Resolver{},
			expected: "unknown",
		},
		{
			name: "empty with",
			resolver: &resolver.Resolver{
				Resolve: &resolver.ResolvePhase{
					With: []resolver.ProviderSource{},
				},
			},
			expected: "unknown",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.expected, execute.ResolverProviderName(tt.resolver))
		})
	}
}

func TestResolverNamesString(t *testing.T) {
	t.Parallel()

	resolvers := []*resolver.Resolver{
		{Name: "alpha"},
		{Name: "beta"},
		{Name: "gamma"},
	}

	result := resolverNamesString(resolvers)
	assert.Equal(t, "alpha, beta, gamma", result)
}

func TestResolverNamesString_Empty(t *testing.T) {
	t.Parallel()

	result := resolverNamesString(nil)
	assert.Equal(t, "", result)
}

func TestBuildExecutionData(t *testing.T) {
	t.Parallel()

	resolverCtx := resolver.NewContext()
	resolverCtx.SetResult("db", &resolver.ExecutionResult{
		Value:             "conn-string",
		Status:            resolver.ExecutionStatusSuccess,
		Phase:             2,
		TotalDuration:     250 * time.Millisecond,
		ProviderCallCount: 1,
		ValueSizeBytes:    42,
		DependencyCount:   1,
		PhaseMetrics: []resolver.PhaseMetrics{
			{Phase: "resolve", Duration: 200 * time.Millisecond},
			{Phase: "validate", Duration: 50 * time.Millisecond},
		},
	})
	resolverCtx.SetResult("env", &resolver.ExecutionResult{
		Value:             "prod",
		Status:            resolver.ExecutionStatusSuccess,
		Phase:             1,
		TotalDuration:     5 * time.Millisecond,
		ProviderCallCount: 1,
		ValueSizeBytes:    4,
		DependencyCount:   0,
	})

	resolvers := []*resolver.Resolver{
		{
			Name: "env",
			Resolve: &resolver.ResolvePhase{
				With: []resolver.ProviderSource{{Provider: "static"}},
			},
		},
		{
			Name: "db",
			Resolve: &resolver.ResolvePhase{
				With: []resolver.ProviderSource{{Provider: "cel"}},
			},
		},
	}

	opts := &ResolverOptions{}
	_ = opts // verify type exists
	data := execute.BuildExecutionData(resolverCtx, resolvers, 300*time.Millisecond)

	// Check top-level sections
	assert.Contains(t, data, "resolvers")
	assert.Contains(t, data, "summary")

	// Check resolvers section
	resolversMeta, ok := data["resolvers"].(map[string]any)
	require.True(t, ok)
	assert.Len(t, resolversMeta, 2)

	// Check env resolver
	envMeta, ok := resolversMeta["env"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, 1, envMeta["phase"])
	assert.Equal(t, "success", envMeta["status"])
	assert.Equal(t, "static", envMeta["provider"])
	assert.Equal(t, 0, envMeta["dependencyCount"])

	// Check db resolver
	dbMeta, ok := resolversMeta["db"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, 2, dbMeta["phase"])
	assert.Equal(t, "success", dbMeta["status"])
	assert.Equal(t, "cel", dbMeta["provider"])
	assert.Equal(t, "250ms", dbMeta["duration"])
	assert.Equal(t, 1, dbMeta["dependencyCount"])

	// Check phaseMetrics present for db
	phaseMetrics, ok := dbMeta["phaseMetrics"].([]map[string]any)
	require.True(t, ok)
	assert.Len(t, phaseMetrics, 2)
	assert.Equal(t, "resolve", phaseMetrics[0]["phase"])
	assert.Equal(t, "validate", phaseMetrics[1]["phase"])

	// Check summary
	summary, ok := data["summary"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "300ms", summary["totalDuration"])
	assert.Equal(t, 2, summary["resolverCount"])
	assert.Equal(t, 2, summary["phaseCount"])
}

func TestBuildExecutionData_MissingResult(t *testing.T) {
	t.Parallel()

	// Resolver exists but has no result in context
	resolverCtx := resolver.NewContext()
	resolvers := []*resolver.Resolver{
		{
			Name: "missing",
			Resolve: &resolver.ResolvePhase{
				With: []resolver.ProviderSource{{Provider: "http"}},
			},
		},
	}

	data := execute.BuildExecutionData(resolverCtx, resolvers, 100*time.Millisecond)

	resolversMeta := data["resolvers"].(map[string]any)
	missingMeta, ok := resolversMeta["missing"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, 0, missingMeta["phase"])
	assert.Equal(t, "0s", missingMeta["duration"])
	assert.Equal(t, "unknown", missingMeta["status"])
	assert.Equal(t, "http", missingMeta["provider"])
}

func TestBuildExecutionData_WithFailedAttempts(t *testing.T) {
	t.Parallel()

	resolverCtx := resolver.NewContext()
	resolverCtx.SetResult("fallback", &resolver.ExecutionResult{
		Value:         "final-value",
		Status:        resolver.ExecutionStatusSuccess,
		Phase:         1,
		TotalDuration: 100 * time.Millisecond,
		FailedAttempts: []resolver.ProviderAttempt{
			{
				Provider:   "http",
				Phase:      "resolve",
				Error:      "connection refused",
				Duration:   50 * time.Millisecond,
				OnError:    "continue",
				SourceStep: 0,
			},
		},
	})

	resolvers := []*resolver.Resolver{
		{
			Name: "fallback",
			Resolve: &resolver.ResolvePhase{
				With: []resolver.ProviderSource{{Provider: "static"}},
			},
		},
	}

	opts := &ResolverOptions{}
	_ = opts // verify type exists
	data := execute.BuildExecutionData(resolverCtx, resolvers, 100*time.Millisecond)

	resolversMeta := data["resolvers"].(map[string]any)
	fbMeta := resolversMeta["fallback"].(map[string]any)

	attempts, ok := fbMeta["failedAttempts"].([]map[string]any)
	require.True(t, ok)
	assert.Len(t, attempts, 1)
	assert.Equal(t, "http", attempts[0]["provider"])
	assert.Equal(t, "connection refused", attempts[0]["error"])
	assert.Equal(t, "continue", attempts[0]["onError"])
}

func TestBuildExecutionData_CELDependencies(t *testing.T) {
	t.Parallel()

	resolverCtx := resolver.NewContext()
	resolverCtx.SetResult("env", &resolver.ExecutionResult{
		Status:        resolver.ExecutionStatusSuccess,
		Phase:         1,
		TotalDuration: 5 * time.Millisecond,
	})
	resolverCtx.SetResult("region", &resolver.ExecutionResult{
		Status:        resolver.ExecutionStatusSuccess,
		Phase:         1,
		TotalDuration: 5 * time.Millisecond,
	})

	celExpr := celexp.Expression("'api.' + _.env + '.' + _.region + '.example.com'")
	resolverCtx.SetResult("hostname", &resolver.ExecutionResult{
		Status:          resolver.ExecutionStatusSuccess,
		Phase:           2,
		TotalDuration:   10 * time.Millisecond,
		DependencyCount: 2,
	})

	resolvers := []*resolver.Resolver{
		{
			Name: "env",
			Resolve: &resolver.ResolvePhase{
				With: []resolver.ProviderSource{{Provider: "static"}},
			},
		},
		{
			Name: "region",
			Resolve: &resolver.ResolvePhase{
				With: []resolver.ProviderSource{{Provider: "static"}},
			},
		},
		{
			Name: "hostname",
			Resolve: &resolver.ResolvePhase{
				With: []resolver.ProviderSource{
					{
						Provider: "cel",
						Inputs: map[string]*resolver.ValueRef{
							"expression": {Expr: &celExpr},
						},
					},
				},
			},
		},
	}

	opts := &ResolverOptions{}
	_ = opts // verify type exists
	data := execute.BuildExecutionData(resolverCtx, resolvers, 20*time.Millisecond)

	resolversMeta := data["resolvers"].(map[string]any)
	hostnameMeta := resolversMeta["hostname"].(map[string]any)

	// dependencies should now contain the CEL-extracted deps
	deps, ok := hostnameMeta["dependencies"].([]string)
	require.True(t, ok)
	assert.Len(t, deps, 2)
	assert.Contains(t, deps, "env")
	assert.Contains(t, deps, "region")
	assert.Equal(t, 2, hostnameMeta["dependencyCount"])
}

func TestResolverOptions_Run_SkipTransform(t *testing.T) {
	t.Parallel()

	tmpDir := t.TempDir()
	solutionPath := filepath.Join(tmpDir, "solution.yaml")
	solutionContent := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: skip-transform-test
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
      transform:
        with:
          - provider: cel
            inputs:
              expression: "'TRANSFORMED: ' + __self"
      validate:
        with:
          - provider: cel
            inputs:
              expression: "size(__self) > 0"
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

	opts := &ResolverOptions{
		sharedResolverOptions: sharedResolverOptions{
			IOStreams:       streams,
			CliParams:       cliParams,
			File:            solutionPath,
			KvxOutputFlags:  flags.KvxOutputFlags{Output: "json"},
			ResolverTimeout: 30 * time.Second,
			PhaseTimeout:    5 * time.Minute,
			registry:        testRegistry(newMockProvider("cel")),
		},
		SkipTransform: true,
		ShowExecution: true,
	}

	lgr := logger.Get(0)
	ctx := logger.WithLogger(context.Background(), lgr)

	err = opts.Run(ctx)
	require.NoError(t, err)

	output := stdout.String()

	// Should have the raw resolved value, not the transformed one
	assert.Contains(t, output, "hello")
	assert.NotContains(t, output, "TRANSFORMED")

	// Should still have __execution metadata
	assert.Contains(t, output, "__execution")

	// Parse and verify __execution has only resolve phase in metrics
	var result map[string]any
	err = json.Unmarshal([]byte(output), &result)
	require.NoError(t, err)

	execution := result["__execution"].(map[string]any)
	resolversMeta := execution["resolvers"].(map[string]any)
	greetingMeta := resolversMeta["greeting"].(map[string]any)

	// Should have only the resolve phase metric (transform and validate skipped)
	if phaseMetrics, ok := greetingMeta["phaseMetrics"].([]any); ok {
		for _, pm := range phaseMetrics {
			pmMap := pm.(map[string]any)
			assert.NotEqual(t, "transform", pmMap["phase"], "transform phase should be skipped")
			assert.NotEqual(t, "validate", pmMap["phase"], "validate phase should be skipped")
		}
	}
}

func TestCommandResolver_GraphSnapshotFlagDefaults(t *testing.T) {
	t.Parallel()

	streams, _, _ := terminal.NewTestIOStreams()
	cliParams := settings.NewCliParams()

	cmd := CommandResolver(cliParams, streams, "")
	ff := cmd.Flags()

	graph, err := ff.GetBool("graph")
	require.NoError(t, err)
	assert.False(t, graph)

	graphFormat, err := ff.GetString("graph-format")
	require.NoError(t, err)
	assert.Equal(t, "ascii", graphFormat)

	snapshot, err := ff.GetBool("snapshot")
	require.NoError(t, err)
	assert.False(t, snapshot)

	snapshotFile, err := ff.GetString("snapshot-file")
	require.NoError(t, err)
	assert.Empty(t, snapshotFile)

	redact, err := ff.GetBool("redact")
	require.NoError(t, err)
	assert.False(t, redact)
}

func TestResolverOptions_Run_MutualExclusivity(t *testing.T) {
	t.Parallel()

	tmpDir := t.TempDir()
	solutionPath := filepath.Join(tmpDir, "solution.yaml")
	solutionContent := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: mutex-test
  version: 1.0.0
spec:
  resolvers:
    a:
      resolve:
        with:
          - provider: static
            inputs:
              value: x
`
	err := os.WriteFile(solutionPath, []byte(solutionContent), 0o600)
	require.NoError(t, err)

	makeOpts := func(graph, snapshot bool) *ResolverOptions {
		return &ResolverOptions{
			sharedResolverOptions: sharedResolverOptions{
				IOStreams:       &terminal.IOStreams{In: nil, Out: &bytes.Buffer{}, ErrOut: &bytes.Buffer{}},
				CliParams:       func() *settings.Run { p := settings.NewCliParams(); p.ExitOnError = false; return p }(),
				File:            solutionPath,
				KvxOutputFlags:  flags.KvxOutputFlags{Output: "json"},
				ResolverTimeout: 30 * time.Second,
				PhaseTimeout:    5 * time.Minute,
				registry:        testRegistry(),
			},
			Graph:    graph,
			Snapshot: snapshot,
		}
	}

	lgr := logger.Get(0)
	ctx := logger.WithLogger(context.Background(), lgr)

	t.Run("graph and snapshot", func(t *testing.T) {
		t.Parallel()
		err := makeOpts(true, true).Run(ctx)
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "mutually exclusive")
	})

	t.Run("snapshot without file", func(t *testing.T) {
		t.Parallel()
		err := makeOpts(false, true).Run(ctx)
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "--snapshot-file")
	})
}

func TestResolverOptions_Run_ExecutionIncludesGraph(t *testing.T) {
	t.Parallel()

	tmpDir := t.TempDir()
	solutionPath := filepath.Join(tmpDir, "solution.yaml")
	solutionContent := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: graph-embed-test
  version: 1.0.0
spec:
  resolvers:
    base:
      type: string
      resolve:
        with:
          - provider: static
            inputs:
              value: base-val
    dependent:
      type: string
      resolve:
        with:
          - provider: static
            inputs:
              value: dep-val
      dependsOn:
        - base
`
	err := os.WriteFile(solutionPath, []byte(solutionContent), 0o600)
	require.NoError(t, err)

	var stdout bytes.Buffer
	streams := &terminal.IOStreams{In: nil, Out: &stdout, ErrOut: &bytes.Buffer{}}
	cliParams := settings.NewCliParams()
	cliParams.ExitOnError = false

	opts := &ResolverOptions{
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
	require.NoError(t, err)

	var result map[string]any
	err = json.Unmarshal(stdout.Bytes(), &result)
	require.NoError(t, err)

	execution, ok := result["__execution"].(map[string]any)
	require.True(t, ok)

	// Verify dependencyGraph embedded
	graphData, ok := execution["dependencyGraph"].(map[string]any)
	require.True(t, ok, "__execution.dependencyGraph should be present")
	assert.Contains(t, graphData, "nodes")
	assert.Contains(t, graphData, "edges")
	assert.Contains(t, graphData, "stats")

	stats := graphData["stats"].(map[string]any)
	assert.Equal(t, float64(2), stats["totalResolvers"])
	assert.Contains(t, stats, "criticalPath")
	assert.Contains(t, stats, "criticalDepth")

	// Verify diagrams embedded
	diagrams, ok := graphData["diagrams"].(map[string]any)
	require.True(t, ok, "__execution.dependencyGraph.diagrams should be present")
	assert.NotEmpty(t, diagrams["ascii"])
	assert.Contains(t, diagrams["dot"].(string), "digraph")
	assert.Contains(t, diagrams["mermaid"].(string), "graph")

	// Verify providerSummary embedded
	providerSummary, ok := execution["providerSummary"].(map[string]any)
	require.True(t, ok, "__execution.providerSummary should be present")
	assert.Contains(t, providerSummary, "static")
}

func TestResolverOptions_Run_GraphMode(t *testing.T) {
	t.Parallel()

	tmpDir := t.TempDir()
	solutionPath := filepath.Join(tmpDir, "solution.yaml")
	solutionContent := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: graph-mode-test
  version: 1.0.0
spec:
  resolvers:
    a:
      type: string
      resolve:
        with:
          - provider: static
            inputs:
              value: val-a
    b:
      type: string
      resolve:
        with:
          - provider: static
            inputs:
              value: val-b
      dependsOn:
        - a
`
	err := os.WriteFile(solutionPath, []byte(solutionContent), 0o600)
	require.NoError(t, err)

	formats := []struct {
		format   string
		contains string
	}{
		{"ascii", "Phase 1"},
		{"graph", "Phase 2"},
		{"dot", "digraph"},
		{"mermaid", "graph"},
	}

	for _, f := range formats {
		t.Run(f.format, func(t *testing.T) {
			t.Parallel()
			var stdout bytes.Buffer
			streams := &terminal.IOStreams{In: nil, Out: &stdout, ErrOut: &bytes.Buffer{}}
			cliParams := settings.NewCliParams()
			cliParams.ExitOnError = false

			opts := &ResolverOptions{
				sharedResolverOptions: sharedResolverOptions{
					IOStreams:       streams,
					CliParams:       cliParams,
					File:            solutionPath,
					KvxOutputFlags:  flags.KvxOutputFlags{Output: "json"},
					ResolverTimeout: 30 * time.Second,
					PhaseTimeout:    5 * time.Minute,
					registry:        testRegistry(),
				},
				Graph:       true,
				GraphFormat: f.format,
			}

			lgr := logger.Get(0)
			ctx := logger.WithLogger(context.Background(), lgr)

			err := opts.Run(ctx)
			require.NoError(t, err)
			assert.Contains(t, stdout.String(), f.contains)
		})
	}

	t.Run("json format", func(t *testing.T) {
		t.Parallel()
		var stdout bytes.Buffer
		streams := &terminal.IOStreams{In: nil, Out: &stdout, ErrOut: &bytes.Buffer{}}
		cliParams := settings.NewCliParams()
		cliParams.ExitOnError = false

		opts := &ResolverOptions{
			sharedResolverOptions: sharedResolverOptions{
				IOStreams:       streams,
				CliParams:       cliParams,
				File:            solutionPath,
				KvxOutputFlags:  flags.KvxOutputFlags{Output: "json"},
				ResolverTimeout: 30 * time.Second,
				PhaseTimeout:    5 * time.Minute,
				registry:        testRegistry(),
			},
			Graph:       true,
			GraphFormat: "json",
		}

		lgr := logger.Get(0)
		ctx := logger.WithLogger(context.Background(), lgr)

		err := opts.Run(ctx)
		require.NoError(t, err)

		var graphData map[string]any
		err = json.Unmarshal(stdout.Bytes(), &graphData)
		require.NoError(t, err)
		assert.Contains(t, graphData, "nodes")
		assert.Contains(t, graphData, "edges")
		assert.Contains(t, graphData, "stats")
	})

	t.Run("output format graph executes and renders phased DAG", func(t *testing.T) {
		t.Parallel()
		var stdout bytes.Buffer
		streams := &terminal.IOStreams{In: nil, Out: &stdout, ErrOut: &bytes.Buffer{}}
		cliParams := settings.NewCliParams()
		cliParams.ExitOnError = false
		cliParams.NoColor = true

		opts := &ResolverOptions{
			sharedResolverOptions: sharedResolverOptions{
				IOStreams:       streams,
				CliParams:       cliParams,
				File:            solutionPath,
				KvxOutputFlags:  flags.KvxOutputFlags{Output: "graph"},
				ResolverTimeout: 30 * time.Second,
				PhaseTimeout:    5 * time.Minute,
				registry:        testRegistry(),
			},
		}

		ctx := logger.WithLogger(context.Background(), logger.Get(0))
		require.NoError(t, opts.Run(ctx))
		out := stdout.String()
		assert.Contains(t, out, "Phase 1")
		assert.Contains(t, out, "Phase 2")
		assert.Contains(t, out, "a")
		assert.Contains(t, out, "b")
		assert.Contains(t, out, "dependsOn: a")
	})

	t.Run("graph interactive rejects dot format", func(t *testing.T) {
		t.Parallel()
		var stdout, stderr bytes.Buffer
		streams := &terminal.IOStreams{In: nil, Out: &stdout, ErrOut: &stderr}
		cliParams := settings.NewCliParams()
		cliParams.ExitOnError = false

		opts := &ResolverOptions{
			sharedResolverOptions: sharedResolverOptions{
				IOStreams:       streams,
				CliParams:       cliParams,
				File:            solutionPath,
				KvxOutputFlags:  flags.KvxOutputFlags{Interactive: true},
				ResolverTimeout: 30 * time.Second,
				PhaseTimeout:    5 * time.Minute,
				registry:        testRegistry(),
			},
			Graph:       true,
			GraphFormat: "dot",
		}

		ctx := logger.WithLogger(context.Background(), logger.Get(0))
		err := opts.Run(ctx)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "--interactive is not supported with --graph-format=dot")
	})

	t.Run("graph interactive requires terminal", func(t *testing.T) {
		t.Parallel()
		var stdout, stderr bytes.Buffer
		streams := &terminal.IOStreams{In: nil, Out: &stdout, ErrOut: &stderr}
		cliParams := settings.NewCliParams()
		cliParams.ExitOnError = false

		opts := &ResolverOptions{
			sharedResolverOptions: sharedResolverOptions{
				IOStreams:       streams,
				CliParams:       cliParams,
				File:            solutionPath,
				KvxOutputFlags:  flags.KvxOutputFlags{Interactive: true},
				ResolverTimeout: 30 * time.Second,
				PhaseTimeout:    5 * time.Minute,
				registry:        testRegistry(),
			},
			Graph:       true,
			GraphFormat: "ascii",
		}

		ctx := logger.WithLogger(context.Background(), logger.Get(0))
		err := opts.Run(ctx)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "interactive mode requires a terminal")
	})

	t.Run("output format graph supports --where filtering", func(t *testing.T) {
		t.Parallel()
		var stdout bytes.Buffer
		streams := &terminal.IOStreams{In: nil, Out: &stdout, ErrOut: &bytes.Buffer{}}
		cliParams := settings.NewCliParams()
		cliParams.ExitOnError = false
		cliParams.NoColor = true

		opts := &ResolverOptions{
			sharedResolverOptions: sharedResolverOptions{
				IOStreams:       streams,
				CliParams:       cliParams,
				File:            solutionPath,
				KvxOutputFlags:  flags.KvxOutputFlags{Output: "graph", Where: `_.id == "b"`},
				ResolverTimeout: 30 * time.Second,
				PhaseTimeout:    5 * time.Minute,
				registry:        testRegistry(),
			},
		}

		ctx := logger.WithLogger(context.Background(), logger.Get(0))
		require.NoError(t, opts.Run(ctx))
		out := stdout.String()
		assert.Contains(t, out, "b")
		assert.Contains(t, out, "dependsOn: a")
	})

	t.Run("output format graph redirects streaming provider stdout to stderr", func(t *testing.T) {
		t.Parallel()
		debugSolPath := filepath.Join(t.TempDir(), "debug-sol.yaml")
		debugSol := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: debug-graph-test
  version: 1.0.0
spec:
  resolvers:
    msg:
      type: any
      resolve:
        with:
          - provider: debug
            inputs:
              expression: "'streamed-diagnostic-line'"
              colorize: true
`
		require.NoError(t, os.WriteFile(debugSolPath, []byte(debugSol), 0o600))

		var stdout, stderr bytes.Buffer
		streams := &terminal.IOStreams{In: nil, Out: &stdout, ErrOut: &stderr}
		cliParams := settings.NewCliParams()
		cliParams.ExitOnError = false
		cliParams.NoColor = true

		opts := &ResolverOptions{
			sharedResolverOptions: sharedResolverOptions{
				IOStreams:       streams,
				CliParams:       cliParams,
				File:            debugSolPath,
				KvxOutputFlags:  flags.KvxOutputFlags{Output: "graph"},
				ResolverTimeout: 30 * time.Second,
				PhaseTimeout:    5 * time.Minute,
				registry:        testRegistry(debugprovider.NewDebugProvider()),
			},
		}

		ctx := logger.WithLogger(context.Background(), logger.Get(0))
		require.NoError(t, opts.Run(ctx))
		assert.Contains(t, stdout.String(), "Phase 1")
		assert.Contains(t, stdout.String(), "msg")
		assert.NotContains(t, stdout.String(), "streamed-diagnostic-line", "provider stream must not contaminate graph stdout")
		assert.NotContains(t, stdout.String(), "\x1b[", "piped graph stdout must not contain ANSI escapes")
		assert.Contains(t, stderr.String(), "streamed-diagnostic-line")
	})

	t.Run("shouldRenderActionFailureOutput allows interactive graph failure inspection", func(t *testing.T) {
		t.Parallel()
		graphInteractive := &SolutionOptions{
			sharedResolverOptions: sharedResolverOptions{
				KvxOutputFlags: flags.KvxOutputFlags{Output: "graph", Interactive: true},
			},
		}
		assert.True(t, graphInteractive.shouldRenderActionFailureOutput())

		tableInteractive := &SolutionOptions{
			sharedResolverOptions: sharedResolverOptions{
				KvxOutputFlags: flags.KvxOutputFlags{Output: "table", Interactive: true},
			},
		}
		assert.False(t, tableInteractive.shouldRenderActionFailureOutput())
	})
}

func TestResolverOptions_Run_SnapshotMode(t *testing.T) {
	t.Parallel()

	tmpDir := t.TempDir()
	solutionPath := filepath.Join(tmpDir, "solution.yaml")
	solutionContent := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: snapshot-test
  version: 2.0.0
spec:
  resolvers:
    greeting:
      type: string
      resolve:
        with:
          - provider: static
            inputs:
              value: hello
    secret:
      type: string
      sensitive: true
      resolve:
        with:
          - provider: static
            inputs:
              value: s3cr3t
`
	err := os.WriteFile(solutionPath, []byte(solutionContent), 0o600)
	require.NoError(t, err)

	lgr := logger.Get(0)
	ctx := logger.WithLogger(context.Background(), lgr)

	t.Run("basic snapshot", func(t *testing.T) {
		t.Parallel()
		snapshotFile := filepath.Join(t.TempDir(), "snap.json")
		var stdout bytes.Buffer
		streams := &terminal.IOStreams{In: nil, Out: &stdout, ErrOut: &bytes.Buffer{}}
		cliParams := settings.NewCliParams()
		cliParams.ExitOnError = false

		w := writer.New(streams, cliParams)
		testCtx := writer.WithWriter(ctx, w)

		opts := &ResolverOptions{
			sharedResolverOptions: sharedResolverOptions{
				IOStreams:       streams,
				CliParams:       cliParams,
				File:            solutionPath,
				KvxOutputFlags:  flags.KvxOutputFlags{Output: "json"},
				ResolverTimeout: 30 * time.Second,
				PhaseTimeout:    5 * time.Minute,
				registry:        testRegistry(),
			},
			Snapshot:     true,
			SnapshotFile: snapshotFile,
		}

		err := opts.Run(testCtx)
		require.NoError(t, err)

		// Verify file was created
		_, statErr := os.Stat(snapshotFile)
		assert.NoError(t, statErr)

		// Verify output mentions snapshot
		assert.Contains(t, stdout.String(), "Snapshot saved to")
		assert.Contains(t, stdout.String(), "snapshot-test")

		// Read and parse snapshot
		data, err := os.ReadFile(snapshotFile)
		require.NoError(t, err)
		var snapshot map[string]any
		err = json.Unmarshal(data, &snapshot)
		require.NoError(t, err)

		meta := snapshot["metadata"].(map[string]any)
		assert.Equal(t, "snapshot-test", meta["solution"])
		assert.Equal(t, "2.0.0", meta["version"])
		assert.Equal(t, "success", meta["status"])
	})

	t.Run("snapshot with redact", func(t *testing.T) {
		t.Parallel()
		snapshotFile := filepath.Join(t.TempDir(), "snap-redacted.json")
		var stdout bytes.Buffer
		streams := &terminal.IOStreams{In: nil, Out: &stdout, ErrOut: &bytes.Buffer{}}
		cliParams := settings.NewCliParams()
		cliParams.ExitOnError = false

		opts := &ResolverOptions{
			sharedResolverOptions: sharedResolverOptions{
				IOStreams:       streams,
				CliParams:       cliParams,
				File:            solutionPath,
				KvxOutputFlags:  flags.KvxOutputFlags{Output: "json"},
				ResolverTimeout: 30 * time.Second,
				PhaseTimeout:    5 * time.Minute,
				registry:        testRegistry(),
			},
			Snapshot:     true,
			SnapshotFile: snapshotFile,
			Redact:       true,
		}

		err := opts.Run(ctx)
		require.NoError(t, err)

		// Read and parse snapshot
		data, err := os.ReadFile(snapshotFile)
		require.NoError(t, err)
		var snapshot map[string]any
		err = json.Unmarshal(data, &snapshot)
		require.NoError(t, err)

		// The sensitive resolver's value should be redacted
		resolversMap := snapshot["resolvers"].(map[string]any)
		secretResolver := resolversMap["secret"].(map[string]any)
		// Redacted values use "<redacted>"
		assert.Equal(t, "<redacted>", secretResolver["value"])
	})
}

func TestResolverAdapter(t *testing.T) {
	t.Parallel()

	a := &resolverAdapter{name: "test", sensitive: true}
	assert.Equal(t, "test", a.GetName())
	assert.True(t, a.GetSensitive())

	b := &resolverAdapter{name: "other", sensitive: false}
	assert.Equal(t, "other", b.GetName())
	assert.False(t, b.GetSensitive())
}

func TestResolverOptions_PositionalKeyValue_SeparatesNamesFromParams(t *testing.T) {
	t.Parallel()

	streams, _, _ := terminal.NewTestIOStreams()
	cliParams := settings.NewCliParams()

	cmd := CommandResolver(cliParams, streams, "")

	// When -f is set, bare words are resolver names
	err := cmd.Flags().Set("file", "./sol.yaml")
	require.NoError(t, err)

	// Simulate cobra passing args: "db env=prod region=us-east-1"
	args := []string{"db", "env=prod", "region=us-east-1"}
	cmd.PreRun(cmd, args)

	// Test the logic directly by simulating arg splitting (with -f set).
	var names, dynamicArgs []string
	for _, arg := range args {
		if containsEqualsOrAtPrefix(arg) {
			dynamicArgs = append(dynamicArgs, arg)
		} else {
			names = append(names, arg)
		}
	}

	assert.Equal(t, []string{"db"}, names)
	assert.Equal(t, []string{"env=prod", "region=us-east-1"}, dynamicArgs)
}

func TestResolverOptions_PositionalKeyValue_FileReference(t *testing.T) {
	t.Parallel()

	args := []string{"myresolver", "@params.yaml", "key=value"}
	var names, dynamicArgs []string
	for _, arg := range args {
		if containsEqualsOrAtPrefix(arg) {
			dynamicArgs = append(dynamicArgs, arg)
		} else {
			names = append(names, arg)
		}
	}

	assert.Equal(t, []string{"myresolver"}, names)
	assert.Equal(t, []string{"@params.yaml", "key=value"}, dynamicArgs)
}

func TestResolverOptions_PositionalKeyValue_OnlyParams(t *testing.T) {
	t.Parallel()

	args := []string{"env=prod", "region=us-east-1"}
	var names, dynamicArgs []string
	for _, arg := range args {
		if containsEqualsOrAtPrefix(arg) {
			dynamicArgs = append(dynamicArgs, arg)
		} else {
			names = append(names, arg)
		}
	}

	assert.Empty(t, names)
	assert.Equal(t, []string{"env=prod", "region=us-east-1"}, dynamicArgs)
}

func TestResolverOptions_PositionalKeyValue_OnlyNames(t *testing.T) {
	t.Parallel()

	// All bare words are resolver names (no positional solution ref)
	args := []string{"db", "config", "auth"}
	var names, dynamicArgs []string
	for _, arg := range args {
		if containsEqualsOrAtPrefix(arg) {
			dynamicArgs = append(dynamicArgs, arg)
		} else {
			names = append(names, arg)
		}
	}

	assert.Equal(t, []string{"db", "config", "auth"}, names)
	assert.Empty(t, dynamicArgs)
}

func TestResolverOptions_Run_PositionalParams(t *testing.T) {
	t.Parallel()

	tmpDir := t.TempDir()
	solutionPath := filepath.Join(tmpDir, "solution.yaml")
	solutionContent := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: positional-params-test
  version: 1.0.0
spec:
  resolvers:
    greeting:
      type: string
      resolve:
        with:
          - provider: parameter
            inputs:
              key: greeting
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

	opts := &ResolverOptions{
		sharedResolverOptions: sharedResolverOptions{
			IOStreams:       streams,
			CliParams:       cliParams,
			File:            solutionPath,
			KvxOutputFlags:  flags.KvxOutputFlags{Output: "json"},
			ResolverTimeout: 30 * time.Second,
			PhaseTimeout:    5 * time.Minute,
			registry:        testRegistryWithParameters(),
		},
		// Simulate positional dynamic args (what PreRun would set)
		DynamicArgs: []string{"greeting=hello"},
	}

	lgr := logger.Get(0)
	ctx := logger.WithLogger(context.Background(), lgr)

	err = opts.Run(ctx)
	require.NoError(t, err)

	output := stdout.String()
	assert.Contains(t, output, "hello")
}

func TestResolverOptions_Run_PositionalParamsMergeWithFlags(t *testing.T) {
	t.Parallel()

	tmpDir := t.TempDir()
	solutionPath := filepath.Join(tmpDir, "solution.yaml")
	solutionContent := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: merge-test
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
    region:
      type: string
      resolve:
        with:
          - provider: parameter
            inputs:
              key: region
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

	opts := &ResolverOptions{
		sharedResolverOptions: sharedResolverOptions{
			IOStreams:       streams,
			CliParams:       cliParams,
			File:            solutionPath,
			KvxOutputFlags:  flags.KvxOutputFlags{Output: "json"},
			ResolverTimeout: 30 * time.Second,
			PhaseTimeout:    5 * time.Minute,
			registry:        testRegistryWithParameters(),
			// -r flag provides one param
			ResolverParams: []string{"env=prod"},
		},
		// Positional arg provides a different param
		DynamicArgs: []string{"region=us-east-1"},
	}

	lgr := logger.Get(0)
	ctx := logger.WithLogger(context.Background(), lgr)

	err = opts.Run(ctx)
	require.NoError(t, err)

	output := stdout.String()
	// Both sources should be merged
	assert.Contains(t, output, "prod")
	assert.Contains(t, output, "us-east-1")
}

func TestExtractSolutionPath_FromFlag(t *testing.T) {
	t.Parallel()

	streams, _, _ := terminal.NewTestIOStreams()
	cliParams := settings.NewCliParams()

	cmd := CommandResolver(cliParams, streams, "")
	err := cmd.Flags().Set("file", "/tmp/my-solution.yaml")
	require.NoError(t, err)

	path := extractSolutionPath(cmd)
	assert.Equal(t, "/tmp/my-solution.yaml", path)
}

func TestExtractSolutionPath_EmptyFlag(t *testing.T) {
	t.Parallel()

	streams, _, _ := terminal.NewTestIOStreams()
	cliParams := settings.NewCliParams()

	cmd := CommandResolver(cliParams, streams, "")
	path := extractSolutionPath(cmd)
	assert.Empty(t, path)
}

func TestExtractSolutionPath_AutoDiscover(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	solPath := filepath.Join(dir, "solution.yaml")
	require.NoError(t, os.WriteFile(solPath, []byte("apiVersion: scafctl.io/v1\n"), 0o600))

	streams, _, _ := terminal.NewTestIOStreams()
	cmd := CommandResolver(settings.NewCliParams(), streams, "")
	cmd.SetContext(provider.WithWorkingDirectory(t.Context(), dir))

	assert.Equal(t, solPath, extractSolutionPath(cmd))

	cmd.SetContext(provider.WithWorkingDirectory(t.Context(), t.TempDir()))
	assert.Empty(t, extractSolutionPath(cmd), "nothing discovered")
}

func TestExtractSolutionPath_ActionsFallbackAndActionFlag(t *testing.T) {
	t.Parallel()

	t.Run("falls back to actions.yaml when no solution file exists", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		actPath := filepath.Join(dir, "actions.yaml")
		require.NoError(t, os.WriteFile(actPath, []byte("apiVersion: scafctl.io/v1\n"), 0o600))

		streams, _, _ := terminal.NewTestIOStreams()
		cmd := CommandResolver(settings.NewCliParams(), streams, "")
		cmd.SetContext(provider.WithWorkingDirectory(t.Context(), dir))

		assert.Equal(t, actPath, extractSolutionPath(cmd))
	})

	t.Run("prefers solution.yaml over actions.yaml without --action", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		solPath := filepath.Join(dir, "solution.yaml")
		actPath := filepath.Join(dir, "actions.yaml")
		require.NoError(t, os.WriteFile(solPath, []byte("apiVersion: scafctl.io/v1\n"), 0o600))
		require.NoError(t, os.WriteFile(actPath, []byte("apiVersion: scafctl.io/v1\n"), 0o600))

		streams, _, _ := terminal.NewTestIOStreams()
		cmd := CommandResolver(settings.NewCliParams(), streams, "")
		cmd.SetContext(provider.WithWorkingDirectory(t.Context(), dir))

		assert.Equal(t, solPath, extractSolutionPath(cmd))
	})

	t.Run("prefers actions.yaml when --action is set", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		solPath := filepath.Join(dir, "solution.yaml")
		actPath := filepath.Join(dir, "actions.yaml")
		require.NoError(t, os.WriteFile(solPath, []byte("apiVersion: scafctl.io/v1\n"), 0o600))
		require.NoError(t, os.WriteFile(actPath, []byte("apiVersion: scafctl.io/v1\n"), 0o600))

		streams, _, _ := terminal.NewTestIOStreams()
		cmd := CommandResolver(settings.NewCliParams(), streams, "")
		cmd.SetContext(provider.WithWorkingDirectory(t.Context(), dir))
		require.NoError(t, cmd.Flags().Set("action", "release"))

		assert.Equal(t, actPath, extractSolutionPath(cmd))
	})

	t.Run("help func seeds embedder cliParams and appends parameter table from custom action file", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		deployYAML := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: mycli-help-test
  version: 1.0.0
spec:
  resolvers:
    targetEnv:
      type: string
      description: target deployment environment
      resolve:
        with:
          - provider: parameter
            inputs:
              key: env
`
		require.NoError(t, os.WriteFile(filepath.Join(dir, "deploy.yaml"), []byte(deployYAML), 0o600))

		var helpOut bytes.Buffer
		streams, _, _ := terminal.NewTestIOStreams()
		cliParams := settings.NewCliParams()
		cliParams.BinaryName = "mycli"
		cliParams.ActionDiscoveryFileNames = []string{"deploy.yaml"}

		cmd := CommandResolver(cliParams, streams, "")
		cmd.SetOut(&helpOut)
		cmd.SetContext(provider.WithWorkingDirectory(t.Context(), dir))

		require.NoError(t, cmd.Help())
		assert.Contains(t, helpOut.String(), "env")
		assert.Contains(t, helpOut.String(), "target deployment environment")

		// Context-supplied config also populates ActionDiscoveryFileNames when unset,
		// while existing settings in context take precedence over cliParams.
		var helpOut2 bytes.Buffer
		cmd2 := CommandValidateResolver(settings.NewCliParams(), streams, "")
		cmd2.SetOut(&helpOut2)
		ctxWithCfg := config.WithConfig(
			settings.IntoContext(provider.WithWorkingDirectory(t.Context(), dir), settings.NewCliParams()),
			&config.Config{Discovery: config.DiscoveryConfig{ActionFiles: []string{"deploy.yaml"}}},
		)
		cmd2.SetContext(ctxWithCfg)
		require.NoError(t, cmd2.Help())
		assert.Contains(t, helpOut2.String(), "env")
		assert.Contains(t, helpOut2.String(), "target deployment environment")

		// Root --config flag and configDefaults annotation load discovery.actionFiles when cfg is absent from context.
		cfgPath := filepath.Join(t.TempDir(), "missing.yaml")
		parent := &cobra.Command{
			Use:         "mycli",
			Annotations: map[string]string{"configDefaults": "discovery:\n  actionFiles:\n    - deploy.yaml\n"},
		}
		parent.PersistentFlags().String("config", cfgPath, "")
		child := CommandResolver(&settings.Run{}, streams, "")
		parent.AddCommand(child)
		var helpOut3 bytes.Buffer
		parent.SetOut(&helpOut3)
		parent.SetArgs([]string{"resolver", "--help"})
		require.NoError(t, parent.ExecuteContext(provider.WithWorkingDirectory(t.Context(), dir)))
		assert.Contains(t, helpOut3.String(), "env")
		assert.Contains(t, helpOut3.String(), "target deployment environment")
	})

	t.Run("help func discovers additional solution file names from cliParams and config", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		pipelineYAML := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: mycli-pipeline-help
  version: 1.0.0
spec:
  resolvers:
    pipelineTarget:
      type: string
      description: target pipeline stage
      resolve:
        with:
          - provider: parameter
            inputs:
              key: stage
`
		require.NoError(t, os.MkdirAll(filepath.Join(dir, "mycli"), 0o750))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "mycli", "pipeline.yaml"), []byte(pipelineYAML), 0o600))

		// Embedder cliParams.SolutionDiscoveryFileNames.
		var helpOut1 bytes.Buffer
		streams, _, _ := terminal.NewTestIOStreams()
		cliParams := settings.NewCliParams()
		cliParams.BinaryName = "mycli"
		cliParams.SolutionDiscoveryFileNames = []string{"pipeline.yaml"}

		cmd1 := CommandResolver(cliParams, streams, "")
		cmd1.SetOut(&helpOut1)
		cmd1.SetContext(provider.WithWorkingDirectory(t.Context(), dir))
		require.NoError(t, cmd1.Help())
		assert.Contains(t, helpOut1.String(), "stage")
		assert.Contains(t, helpOut1.String(), "target pipeline stage")

		// Context-supplied config.Discovery.AdditionalFileNames fallback.
		var helpOut2 bytes.Buffer
		baseParams := settings.NewCliParams()
		baseParams.BinaryName = "mycli"
		cmd2 := CommandValidateResolver(baseParams, streams, "")
		cmd2.SetOut(&helpOut2)
		ctxWithCfg := config.WithConfig(
			settings.IntoContext(provider.WithWorkingDirectory(t.Context(), dir), baseParams),
			&config.Config{Discovery: config.DiscoveryConfig{AdditionalFileNames: []string{"pipeline.yaml"}}},
		)
		cmd2.SetContext(ctxWithCfg)
		require.NoError(t, cmd2.Help())
		assert.Contains(t, helpOut2.String(), "stage")
		assert.Contains(t, helpOut2.String(), "target pipeline stage")
	})

	t.Run("extractSolutionPathWithArgs respects raw helpArgs for --action and -f", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		solPath := filepath.Join(dir, "solution.yaml")
		actPath := filepath.Join(dir, "actions.yaml")
		require.NoError(t, os.WriteFile(solPath, []byte("apiVersion: scafctl.io/v1\n"), 0o600))
		require.NoError(t, os.WriteFile(actPath, []byte("apiVersion: scafctl.io/v1\n"), 0o600))

		streams, _, _ := terminal.NewTestIOStreams()
		cmd := CommandResolver(settings.NewCliParams(), streams, "")
		cmd.SetContext(provider.WithWorkingDirectory(t.Context(), dir))

		assert.Equal(t, actPath, extractSolutionPathWithArgs(cmd, []string{"--action", "release"}))
		assert.Equal(t, actPath, extractSolutionPathWithArgs(cmd, []string{"--action=release"}))
		assert.Equal(t, solPath, extractSolutionPathWithArgs(cmd, []string{"--", "--action", "release"}))
		assert.Equal(t, "/custom.yaml", extractSolutionPathWithArgs(cmd, []string{"-f", "/custom.yaml"}))
		assert.Equal(t, "/custom.yaml", extractSolutionPathWithArgs(cmd, []string{"-f=/custom.yaml"}))
		assert.Equal(t, "/custom.yaml", extractSolutionPathWithArgs(cmd, []string{"--file=/custom.yaml"}))
		assert.Equal(t, "my-app@1.0.0", extractSolutionPathWithArgs(cmd, []string{"-s", "my-app@1.0.0"}))
		assert.Equal(t, "my-app", extractSolutionPathWithArgs(cmd, []string{"-s=my-app"}))
		assert.Equal(t, "https://example.com/sol.yaml", extractSolutionPathWithArgs(cmd, []string{"--solution=https://example.com/sol.yaml"}))
		// Invalid/conflicting explicit flags do not fall back to local solution.yaml
		assert.Equal(t, "", extractSolutionPathWithArgs(cmd, []string{"-f", "my-app"}))
		assert.Equal(t, "", extractSolutionPathWithArgs(cmd, []string{"-s", "./local.yaml"}))
		assert.Equal(t, "", extractSolutionPathWithArgs(cmd, []string{"-f", "/custom.yaml", "-s", "my-app"}))
	})
}

func TestHasActionFlagInArgs(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		args []string
		want bool
	}{
		{name: "empty", args: nil, want: false},
		{name: "separate value", args: []string{"run", "resolver", "--action", "release"}, want: true},
		{name: "equals value", args: []string{"run", "resolver", "--action=release"}, want: true},
		{name: "short separate value", args: []string{"run", "resolver", "-a", "release"}, want: true},
		{name: "short equals value", args: []string{"run", "resolver", "-a=release"}, want: true},
		{name: "trailing flag without value", args: []string{"run", "resolver", "--action"}, want: false},
		{name: "trailing short flag without value", args: []string{"run", "resolver", "-a"}, want: false},
		{name: "empty separate value", args: []string{"run", "resolver", "--action", ""}, want: false},
		{name: "empty equals value", args: []string{"run", "resolver", "--action="}, want: false},
		{name: "empty short equals value", args: []string{"run", "resolver", "-a="}, want: false},
		{name: "after double dash terminator", args: []string{"run", "resolver", "--", "--action", "release"}, want: false},
		{name: "short after double dash terminator", args: []string{"run", "resolver", "--", "-a", "release"}, want: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.want, hasActionFlagInArgs(tt.args))
		})
	}
}

func TestResolverArgs_AllBareWordsAreNames(t *testing.T) {
	t.Parallel()

	// All bare words are resolver names, not solution refs
	names, dynamicArgs := splitResolverArgs(
		[]string{"my-app", "db", "config", "env=prod"},
		false, // -f not set
	)
	assert.Equal(t, []string{"my-app", "db", "config"}, names)
	assert.Equal(t, []string{"env=prod"}, dynamicArgs)
}

func TestResolverArgs_AtPrefixIsDynamicArg(t *testing.T) {
	t.Parallel()

	// Args starting with @ are dynamic args
	names, dynamicArgs := splitResolverArgs(
		[]string{"@override", "db"},
		false,
	)
	assert.Equal(t, []string{"db"}, names)
	assert.Equal(t, []string{"@override"}, dynamicArgs)
}

func TestResolverArgs_WithFileFlagAllBareWordsAreNames(t *testing.T) {
	t.Parallel()

	// With -f set, all bare words are resolver names
	names, dynamicArgs := splitResolverArgs(
		[]string{"db", "config", "auth"},
		true, // -f was set
	)
	assert.Equal(t, []string{"db", "config", "auth"}, names)
	assert.Empty(t, dynamicArgs)
}

func TestResolverArgs_SingleBareWordIsName(t *testing.T) {
	t.Parallel()

	// Single bare word is a resolver name, not a solution ref
	names, dynamicArgs := splitResolverArgs(
		[]string{"sln-starter-kit"},
		false,
	)
	assert.Equal(t, []string{"sln-starter-kit"}, names)
	assert.Empty(t, dynamicArgs)
}

func TestResolverArgs_BareWordWithParams(t *testing.T) {
	t.Parallel()

	// Bare word is a resolver name, key=value args are dynamic
	names, dynamicArgs := splitResolverArgs(
		[]string{"sln-starter-kit", "env=prod", "region=us-east-1"},
		false,
	)
	assert.Equal(t, []string{"sln-starter-kit"}, names)
	assert.Equal(t, []string{"env=prod", "region=us-east-1"}, dynamicArgs)
}

func TestResolverArgs_OnlyParamsNoFile(t *testing.T) {
	t.Parallel()

	// Only key=value params — no names (auto-discovery)
	names, dynamicArgs := splitResolverArgs(
		[]string{"env=prod"},
		false,
	)
	assert.Empty(t, names)
	assert.Equal(t, []string{"env=prod"}, dynamicArgs)
}

func TestResolverArgs_NoArgs(t *testing.T) {
	t.Parallel()

	// No args at all (auto-discovery)
	names, dynamicArgs := splitResolverArgs(
		[]string{},
		false,
	)
	assert.Empty(t, names)
	assert.Empty(t, dynamicArgs)
}

func TestResolverArgs_PreRun_BareWordsAreResolverNames(t *testing.T) {
	t.Parallel()

	streams, _, _ := terminal.NewTestIOStreams()
	cliParams := settings.NewCliParams()

	cmd := CommandResolver(cliParams, streams, "")

	// Simulate: scafctl run resolver sln-starter-kit db config
	// All bare words are resolver names, not catalog refs
	args := []string{"sln-starter-kit", "db", "config"}
	cmd.PreRun(cmd, args)

	// Bare words should not be set as the solution file
	path := extractSolutionPath(cmd)
	assert.Empty(t, path)
}

func TestResolverArgs_PreRun_AtPrefixIsDynamicArg(t *testing.T) {
	t.Parallel()

	streams, _, _ := terminal.NewTestIOStreams()
	cliParams := settings.NewCliParams()

	cmd := CommandResolver(cliParams, streams, "")

	// Simulate: scafctl run resolver db @override
	// "db" is a resolver name, @override is a dynamic arg
	args := []string{"db", "@override"}
	cmd.PreRun(cmd, args)

	path := extractSolutionPath(cmd)
	assert.Empty(t, path)
}

func TestResolverArgs_PreRun_FileFlagTakesPrecedence(t *testing.T) {
	t.Parallel()

	streams, _, _ := terminal.NewTestIOStreams()
	cliParams := settings.NewCliParams()

	cmd := CommandResolver(cliParams, streams, "")

	// Set -f explicitly
	err := cmd.Flags().Set("file", "./my-solution.yaml")
	require.NoError(t, err)

	// Simulate: scafctl run resolver -f ./my-solution.yaml db config
	args := []string{"db", "config"}
	cmd.PreRun(cmd, args)

	// -f should take precedence, bare words are resolver names
	path := extractSolutionPath(cmd)
	assert.Equal(t, "./my-solution.yaml", path)
}

// splitResolverArgs mirrors the new PreRun logic: all bare words are resolver
// names, args with '=' or '@' prefix are dynamic params.
func splitResolverArgs(args []string, _ bool) (names, dynamicArgs []string) {
	for _, arg := range args {
		if containsEqualsOrAtPrefix(arg) {
			dynamicArgs = append(dynamicArgs, arg)
		} else {
			names = append(names, arg)
		}
	}
	return names, dynamicArgs
}

// containsEqualsOrAtPrefix mirrors the logic used in PreRun to split args.
func containsEqualsOrAtPrefix(arg string) bool {
	return len(arg) > 0 && (arg[0] == '@' || containsEquals(arg))
}

func containsEquals(s string) bool {
	for _, c := range s {
		if c == '=' {
			return true
		}
	}
	return false
}

func TestParseResolverArgs(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		args        []string
		wantNames   []string
		wantDynamic []string
	}{
		{
			name:      "bare name treated as resolver name not catalog ref",
			args:      []string{"hello-world"},
			wantNames: []string{"hello-world"},
		},
		{
			name:      "multiple bare names are resolver names",
			args:      []string{"hello-world", "greeting", "farewell"},
			wantNames: []string{"hello-world", "greeting", "farewell"},
		},
		{
			name:      "versioned catalog ref stays a name",
			args:      []string{"my-app@1.2.3", "greeting"},
			wantNames: []string{"my-app@1.2.3", "greeting"},
		},
		{
			name:      "URL stays a name",
			args:      []string{"https://example.com/solution.yaml", "greeting"},
			wantNames: []string{"https://example.com/solution.yaml", "greeting"},
		},
		{
			name:      "URL with query string is not a param",
			args:      []string{"https://example.com/s.yaml?ref=main"},
			wantNames: []string{"https://example.com/s.yaml?ref=main"},
		},
		{
			name:        "key=value are dynamic args",
			args:        []string{"greeting", "env=prod"},
			wantNames:   []string{"greeting"},
			wantDynamic: []string{"env=prod"},
		},
		{
			name:        "@file args are dynamic args",
			args:        []string{"greeting", "@params.yaml"},
			wantNames:   []string{"greeting"},
			wantDynamic: []string{"@params.yaml"},
		},
		{
			name:      "registry ref stays a name",
			args:      []string{"ghcr.io/myorg/solutions/app:2.0", "greeting"},
			wantNames: []string{"ghcr.io/myorg/solutions/app:2.0", "greeting"},
		},
		{
			name: "no args",
			args: []string{},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			opts := &ResolverOptions{}
			parseResolverArgs(tc.args, opts)

			assert.Equal(t, tc.wantNames, opts.Names)
			assert.Equal(t, tc.wantDynamic, opts.DynamicArgs)
			assert.Empty(t, opts.File)
		})
	}
}

func TestResolverOptions_Run_CatalogFallback(t *testing.T) {
	t.Parallel()

	// When File is empty and no solution file is discovered, Run() selects the
	// first positional arg as a catalog reference. Loading it fails (no such
	// catalog entry), and the error names the selected ref. Options are not
	// mutated.
	var stdout, stderr bytes.Buffer
	streams := &terminal.IOStreams{
		In:     nil,
		Out:    &stdout,
		ErrOut: &stderr,
	}
	cliParams := settings.NewCliParams()
	cliParams.ExitOnError = false

	opts := &ResolverOptions{
		sharedResolverOptions: sharedResolverOptions{
			IOStreams: streams,
			CliParams: cliParams,
			File:      "",
		},
		Names: []string{"my-solution"},
	}

	lgr := logger.Get(0)
	ctx := logger.WithLogger(context.Background(), lgr)
	ctx = provider.WithWorkingDirectory(ctx, t.TempDir())

	err := opts.Run(ctx)
	require.Error(t, err)
	assert.NotErrorIs(t, err, load.ErrNoSolutionFound)
	assert.Contains(t, err.Error(), `"my-solution"`)
	assert.Empty(t, opts.File, "selection should not mutate File")
	assert.Equal(t, []string{"my-solution"}, opts.Names, "selection should not mutate Names")
}

func TestResolverOptions_Run_CatalogFallbackAfterAutoDiscoveryFailure(t *testing.T) {
	// NOTE: no t.Parallel() — os.Chdir mutates process-global state.

	// A go-task taskfile.yaml is not a solution, so discovery skips it and
	// the first positional arg is selected as a catalog reference.
	tmpDir := t.TempDir()

	// Create a non-solution YAML file that will be auto-discovered
	taskfilePath := filepath.Join(tmpDir, "taskfile.yaml")
	err := os.WriteFile(taskfilePath, []byte("version: '3'\ntasks:\n  build:\n    cmds:\n      - echo hi\n"), 0o600)
	require.NoError(t, err)

	var stdout, stderr bytes.Buffer
	streams := &terminal.IOStreams{
		In:     nil,
		Out:    &stdout,
		ErrOut: &stderr,
	}
	cliParams := settings.NewCliParams()
	cliParams.ExitOnError = false

	opts := &ResolverOptions{
		sharedResolverOptions: sharedResolverOptions{
			IOStreams:       streams,
			CliParams:       cliParams,
			ResolverTimeout: 30 * time.Second,
			PhaseTimeout:    5 * time.Minute,
			registry:        testRegistry(),
		},
		Names: []string{"my-proxy"},
	}

	lgr := logger.Get(0)
	ctx := logger.WithLogger(context.Background(), lgr)

	// Change to tmpDir so auto-discovery finds taskfile.yaml
	origDir, _ := os.Getwd()
	require.NoError(t, os.Chdir(tmpDir))
	t.Cleanup(func() { _ = os.Chdir(origDir) })

	err = opts.Run(ctx)
	// Loading the catalog ref fails (no such entry); the error names it.
	require.Error(t, err)
	assert.NotErrorIs(t, err, load.ErrNoSolutionFound)
	assert.Contains(t, err.Error(), `"my-proxy"`)
	assert.Empty(t, opts.File, "selection should not mutate File")
	assert.Equal(t, []string{"my-proxy"}, opts.Names, "selection should not mutate Names")
}

func TestResolverOptions_Run_ActionFlag(t *testing.T) {
	t.Parallel()

	tmpDir := t.TempDir()
	solutionPath := filepath.Join(tmpDir, "solution.yaml")
	solutionContent := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: action-flag-test
  version: 1.0.0
spec:
  resolvers:
    repoUrl:
      resolve:
        with:
          - provider: static
            inputs:
              value: "https://github.com/example/repo"
    version:
      resolve:
        with:
          - provider: static
            inputs:
              value: "1.2.3"
    tagName:
      resolve:
        with:
          - provider: static
            inputs:
              value:
                expr: "'v' + _.version"
    unrelated:
      resolve:
        with:
          - provider: static
            inputs:
              value: "should-not-appear"
  workflow:
    actions:
      tag:
        provider: shell
        inputs:
          command:
            tmpl: "git tag {{ ._.tagName }} {{ ._.repoUrl }}"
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

	opts := &ResolverOptions{
		sharedResolverOptions: sharedResolverOptions{
			IOStreams:       streams,
			CliParams:       cliParams,
			File:            solutionPath,
			KvxOutputFlags:  flags.KvxOutputFlags{Output: "json"},
			ResolverTimeout: 30 * time.Second,
			PhaseTimeout:    5 * time.Minute,
			registry:        testRegistry(newMockProvider("shell")),
		},
		Actions: []string{"tag"},
	}

	lgr := logger.Get(0)
	ctx := logger.WithLogger(context.Background(), lgr)

	err = opts.Run(ctx)
	require.NoError(t, err)

	var result map[string]any
	err = json.Unmarshal(stdout.Bytes(), &result)
	require.NoError(t, err)

	// Should include resolvers consumed by the "tag" action (tagName, repoUrl)
	// and their transitive deps (version, since tagName depends on it)
	assert.Contains(t, result, "repoUrl")
	assert.Contains(t, result, "tagName")
	assert.Contains(t, result, "version") // transitive dep of tagName
	// Should NOT include unrelated resolver
	assert.NotContains(t, result, "unrelated")
}

func TestResolverOptions_Run_ActionFlag_NotFound(t *testing.T) {
	t.Parallel()

	tmpDir := t.TempDir()
	solutionPath := filepath.Join(tmpDir, "solution.yaml")
	solutionContent := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: action-not-found-test
  version: 1.0.0
spec:
  resolvers:
    greeting:
      resolve:
        with:
          - provider: static
            inputs:
              value: hello
  workflow:
    actions:
      deploy:
        provider: shell
        inputs:
          command:
            rslvr: greeting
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

	opts := &ResolverOptions{
		sharedResolverOptions: sharedResolverOptions{
			IOStreams:       streams,
			CliParams:       cliParams,
			File:            solutionPath,
			ResolverTimeout: 30 * time.Second,
			PhaseTimeout:    5 * time.Minute,
			registry:        testRegistry(newMockProvider("shell")),
		},
		Actions: []string{"nonexistent"},
	}

	lgr := logger.Get(0)
	ctx := logger.WithLogger(context.Background(), lgr)

	err = opts.Run(ctx)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "action \"nonexistent\" not found")
}

func TestResolverOptions_Run_ActionFlag_NoWorkflow(t *testing.T) {
	t.Parallel()

	tmpDir := t.TempDir()
	solutionPath := filepath.Join(tmpDir, "solution.yaml")
	solutionContent := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: no-workflow-test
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

	var stdout, stderr bytes.Buffer
	streams := &terminal.IOStreams{
		In:     nil,
		Out:    &stdout,
		ErrOut: &stderr,
	}
	cliParams := settings.NewCliParams()
	cliParams.ExitOnError = false

	opts := &ResolverOptions{
		sharedResolverOptions: sharedResolverOptions{
			IOStreams:       streams,
			CliParams:       cliParams,
			File:            solutionPath,
			ResolverTimeout: 30 * time.Second,
			PhaseTimeout:    5 * time.Minute,
			registry:        testRegistry(),
		},
		Actions: []string{"deploy"},
	}

	lgr := logger.Get(0)
	ctx := logger.WithLogger(context.Background(), lgr)

	err = opts.Run(ctx)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "--action requires a solution with a workflow section")
}

func TestResolverOptions_Run_ActionFlagMutuallyExclusiveWithNames(t *testing.T) {
	t.Parallel()

	tmpDir := t.TempDir()
	solutionPath := filepath.Join(tmpDir, "solution.yaml")
	solutionContent := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: mutual-exclusion-test
  version: 1.0.0
spec:
  resolvers:
    greeting:
      resolve:
        with:
          - provider: static
            inputs:
              value: hello
  workflow:
    actions:
      tag:
        provider: shell
        inputs:
          command:
            rslvr: greeting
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

	opts := &ResolverOptions{
		sharedResolverOptions: sharedResolverOptions{
			IOStreams:       streams,
			CliParams:       cliParams,
			File:            solutionPath,
			ResolverTimeout: 30 * time.Second,
			PhaseTimeout:    5 * time.Minute,
			registry:        testRegistry(newMockProvider("shell")),
		},
		Actions: []string{"tag"},
		Names:   []string{"repoUrl"},
	}

	lgr := logger.Get(0)
	ctx := logger.WithLogger(context.Background(), lgr)

	err = opts.Run(ctx)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "--action and positional resolver names are mutually exclusive")
}

func TestResolverOptions_Run_ActionFlag_WhenCondition(t *testing.T) {
	t.Parallel()

	tmpDir := t.TempDir()
	solutionPath := filepath.Join(tmpDir, "solution.yaml")
	solutionContent := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: when-condition-test
  version: 1.0.0
spec:
  resolvers:
    enabled:
      resolve:
        with:
          - provider: static
            inputs:
              value: true
    config:
      resolve:
        with:
          - provider: static
            inputs:
              value: "prod-config"
    unrelated:
      resolve:
        with:
          - provider: static
            inputs:
              value: "skip-me"
  workflow:
    actions:
      deploy:
        provider: shell
        when:
          expr: "_.enabled == true"
        inputs:
          command:
            rslvr: config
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

	opts := &ResolverOptions{
		sharedResolverOptions: sharedResolverOptions{
			IOStreams:       streams,
			CliParams:       cliParams,
			File:            solutionPath,
			KvxOutputFlags:  flags.KvxOutputFlags{Output: "json"},
			ResolverTimeout: 30 * time.Second,
			PhaseTimeout:    5 * time.Minute,
			registry:        testRegistry(newMockProvider("shell")),
		},
		Actions: []string{"deploy"},
	}

	lgr := logger.Get(0)
	ctx := logger.WithLogger(context.Background(), lgr)

	err = opts.Run(ctx)
	require.NoError(t, err)

	var result map[string]any
	err = json.Unmarshal(stdout.Bytes(), &result)
	require.NoError(t, err)

	// Should include "config" from inputs and "enabled" from when condition
	assert.Contains(t, result, "config")
	assert.Contains(t, result, "enabled")
	// Should NOT include unrelated resolver
	assert.NotContains(t, result, "unrelated")
}

func TestResolverOptions_Run_ActionFlag_LiteralOnlyInputs(t *testing.T) {
	t.Parallel()

	tmpDir := t.TempDir()
	solutionPath := filepath.Join(tmpDir, "solution.yaml")
	solutionContent := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: literal-only-test
  version: 1.0.0
spec:
  resolvers:
    greeting:
      resolve:
        with:
          - provider: static
            inputs:
              value: hello
  workflow:
    actions:
      echo:
        provider: shell
        inputs:
          command: "echo hello"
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

	opts := &ResolverOptions{
		sharedResolverOptions: sharedResolverOptions{
			IOStreams:       streams,
			CliParams:       cliParams,
			File:            solutionPath,
			ResolverTimeout: 30 * time.Second,
			PhaseTimeout:    5 * time.Minute,
			registry:        testRegistry(newMockProvider("shell")),
		},
		Actions: []string{"echo"},
	}

	lgr := logger.Get(0)
	ctx := logger.WithLogger(context.Background(), lgr)

	err = opts.Run(ctx)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "action \"echo\" does not reference any resolvers in its inputs or conditions")
}

func TestResolverOptions_Run_ActionFlag_FinallyAction(t *testing.T) {
	t.Parallel()

	tmpDir := t.TempDir()
	solutionPath := filepath.Join(tmpDir, "solution.yaml")
	solutionContent := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: finally-action-test
  version: 1.0.0
spec:
  resolvers:
    slackUrl:
      resolve:
        with:
          - provider: static
            inputs:
              value: "https://hooks.slack.com/xxx"
    unrelated:
      resolve:
        with:
          - provider: static
            inputs:
              value: "skip-me"
  workflow:
    actions:
      deploy:
        provider: shell
        inputs:
          command: "echo deploy"
    finally:
      notify:
        provider: shell
        inputs:
          command:
            tmpl: "curl {{ ._.slackUrl }}"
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

	opts := &ResolverOptions{
		sharedResolverOptions: sharedResolverOptions{
			IOStreams:       streams,
			CliParams:       cliParams,
			File:            solutionPath,
			KvxOutputFlags:  flags.KvxOutputFlags{Output: "json"},
			ResolverTimeout: 30 * time.Second,
			PhaseTimeout:    5 * time.Minute,
			registry:        testRegistry(newMockProvider("shell")),
		},
		Actions: []string{"notify"},
	}

	lgr := logger.Get(0)
	ctx := logger.WithLogger(context.Background(), lgr)

	err = opts.Run(ctx)
	require.NoError(t, err)

	var result map[string]any
	err = json.Unmarshal(stdout.Bytes(), &result)
	require.NoError(t, err)

	// Should include slackUrl from finally action's template input
	assert.Contains(t, result, "slackUrl")
	// Should NOT include unrelated resolver
	assert.NotContains(t, result, "unrelated")
}

func TestResolverOptions_Run_ActionFlag_ForEachIn(t *testing.T) {
	t.Parallel()

	tmpDir := t.TempDir()
	solutionPath := filepath.Join(tmpDir, "solution.yaml")
	solutionContent := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: foreach-test
  version: 1.0.0
spec:
  resolvers:
    regions:
      resolve:
        with:
          - provider: static
            inputs:
              value:
                - us-east-1
                - eu-west-1
    config:
      resolve:
        with:
          - provider: static
            inputs:
              value: "base-config"
    unrelated:
      resolve:
        with:
          - provider: static
            inputs:
              value: "skip-me"
  workflow:
    actions:
      deploy:
        provider: shell
        forEach:
          in:
            rslvr: regions
          item: region
        inputs:
          command:
            rslvr: config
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

	opts := &ResolverOptions{
		sharedResolverOptions: sharedResolverOptions{
			IOStreams:       streams,
			CliParams:       cliParams,
			File:            solutionPath,
			KvxOutputFlags:  flags.KvxOutputFlags{Output: "json"},
			ResolverTimeout: 30 * time.Second,
			PhaseTimeout:    5 * time.Minute,
			registry:        testRegistry(newMockProvider("shell")),
		},
		Actions: []string{"deploy"},
	}

	lgr := logger.Get(0)
	ctx := logger.WithLogger(context.Background(), lgr)

	err = opts.Run(ctx)
	require.NoError(t, err)

	var result map[string]any
	err = json.Unmarshal(stdout.Bytes(), &result)
	require.NoError(t, err)

	// Should include both "regions" (from forEach.in) and "config" (from inputs template)
	assert.Contains(t, result, "regions")
	assert.Contains(t, result, "config")
	// Should NOT include unrelated resolver
	assert.NotContains(t, result, "unrelated")
}

func TestResolverOptions_Run_ActionFlag_MultiAction(t *testing.T) {
	t.Parallel()

	tmpDir := t.TempDir()
	solutionPath := filepath.Join(tmpDir, "solution.yaml")
	solutionContent := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: multi-action-test
  version: 1.0.0
spec:
  resolvers:
    repoUrl:
      resolve:
        with:
          - provider: static
            inputs:
              value: "https://github.com/example/repo"
    version:
      resolve:
        with:
          - provider: static
            inputs:
              value: "1.2.3"
    slackUrl:
      resolve:
        with:
          - provider: static
            inputs:
              value: "https://hooks.slack.com/xxx"
    unrelated:
      resolve:
        with:
          - provider: static
            inputs:
              value: "skip-me"
  workflow:
    actions:
      tag:
        provider: shell
        inputs:
          command:
            rslvr: repoUrl
      notify:
        provider: shell
        inputs:
          url:
            rslvr: slackUrl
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

	opts := &ResolverOptions{
		sharedResolverOptions: sharedResolverOptions{
			IOStreams:       streams,
			CliParams:       cliParams,
			File:            solutionPath,
			KvxOutputFlags:  flags.KvxOutputFlags{Output: "json"},
			ResolverTimeout: 30 * time.Second,
			PhaseTimeout:    5 * time.Minute,
			registry:        testRegistry(newMockProvider("shell")),
		},
		Actions: []string{"tag", "notify"},
	}

	lgr := logger.Get(0)
	ctx := logger.WithLogger(context.Background(), lgr)

	err = opts.Run(ctx)
	require.NoError(t, err)

	var result map[string]any
	err = json.Unmarshal(stdout.Bytes(), &result)
	require.NoError(t, err)

	// Should include resolvers from both actions
	assert.Contains(t, result, "repoUrl")
	assert.Contains(t, result, "slackUrl")
	// Should NOT include unrelated resolver
	assert.NotContains(t, result, "unrelated")
}

func TestResolverOptions_Run_ActionFlag_ForEachAliasExcluded(t *testing.T) {
	t.Parallel()

	tmpDir := t.TempDir()
	solutionPath := filepath.Join(tmpDir, "solution.yaml")
	solutionContent := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: foreach-alias-test
  version: 1.0.0
spec:
  resolvers:
    regions:
      resolve:
        with:
          - provider: static
            inputs:
              value:
                - us-east-1
                - eu-west-1
    config:
      resolve:
        with:
          - provider: static
            inputs:
              value: "base-config"
  workflow:
    actions:
      deploy:
        provider: shell
        forEach:
          in:
            rslvr: regions
          item: region
          index: idx
        inputs:
          command:
            tmpl: "deploy {{ ._.config }} to {{ .region }} ({{ .idx }})"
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

	opts := &ResolverOptions{
		sharedResolverOptions: sharedResolverOptions{
			IOStreams:       streams,
			CliParams:       cliParams,
			File:            solutionPath,
			KvxOutputFlags:  flags.KvxOutputFlags{Output: "json"},
			ResolverTimeout: 30 * time.Second,
			PhaseTimeout:    5 * time.Minute,
			registry:        testRegistry(newMockProvider("shell")),
		},
		Actions: []string{"deploy"},
	}

	lgr := logger.Get(0)
	ctx := logger.WithLogger(context.Background(), lgr)

	err = opts.Run(ctx)
	require.NoError(t, err)

	var result map[string]any
	err = json.Unmarshal(stdout.Bytes(), &result)
	require.NoError(t, err)

	// Should include "regions" (from forEach.in) and "config" (from template)
	assert.Contains(t, result, "regions")
	assert.Contains(t, result, "config")
	// "region" and "idx" are forEach aliases, NOT resolvers
	assert.NotContains(t, result, "region")
	assert.NotContains(t, result, "idx")
}

func TestResolverOptions_Run_ActionFlag_CELParseError(t *testing.T) {
	t.Parallel()

	tmpDir := t.TempDir()
	solutionPath := filepath.Join(tmpDir, "solution.yaml")
	solutionContent := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: cel-error-test
  version: 1.0.0
spec:
  resolvers:
    config:
      resolve:
        with:
          - provider: static
            inputs:
              value: "hello"
  workflow:
    actions:
      deploy:
        provider: shell
        when:
          expr: "_.config == true &&& invalid"
        inputs:
          command:
            rslvr: config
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

	opts := &ResolverOptions{
		sharedResolverOptions: sharedResolverOptions{
			IOStreams:       streams,
			CliParams:       cliParams,
			File:            solutionPath,
			ResolverTimeout: 30 * time.Second,
			PhaseTimeout:    5 * time.Minute,
			registry:        testRegistry(newMockProvider("shell")),
		},
		Actions: []string{"deploy"},
	}

	lgr := logger.Get(0)
	ctx := logger.WithLogger(context.Background(), lgr)

	err = opts.Run(ctx)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "failed to parse when condition for action \"deploy\"")
}

func TestResolverOptions_Run_CatalogFallbackNotFiredForMalformedSolution(t *testing.T) {
	// NOTE: no t.Parallel() — os.Chdir mutates process-global state.

	// When auto-discovery finds a real solution.yaml that is malformed,
	// the catalog fallback should NOT fire — the user should see the real
	// validation error instead of a confusing catalog lookup failure.
	tmpDir := t.TempDir()

	// Create a malformed solution.yaml (invalid apiVersion)
	solutionPath := filepath.Join(tmpDir, "solution.yaml")
	err := os.WriteFile(solutionPath, []byte("apiVersion: invalid/v99\nkind: Solution\nmetadata:\n  name: broken\n"), 0o600)
	require.NoError(t, err)

	var stdout, stderr bytes.Buffer
	streams := &terminal.IOStreams{
		In:     nil,
		Out:    &stdout,
		ErrOut: &stderr,
	}
	cliParams := settings.NewCliParams()
	cliParams.ExitOnError = false

	opts := &ResolverOptions{
		sharedResolverOptions: sharedResolverOptions{
			IOStreams:       streams,
			CliParams:       cliParams,
			ResolverTimeout: 30 * time.Second,
			PhaseTimeout:    5 * time.Minute,
			registry:        testRegistry(),
		},
		Names: []string{"my-proxy"},
	}

	lgr := logger.Get(0)
	ctx := logger.WithLogger(context.Background(), lgr)

	// Change to tmpDir so auto-discovery finds solution.yaml
	origDir, _ := os.Getwd()
	require.NoError(t, os.Chdir(tmpDir))
	t.Cleanup(func() { _ = os.Chdir(origDir) })

	err = opts.Run(ctx)
	assert.Error(t, err)
	// Should get the validation error, NOT a catalog lookup error.
	assert.NotContains(t, err.Error(), `"my-proxy"`, "fallback should NOT fire for a malformed solution.yaml")
	assert.Empty(t, opts.File)
}

func TestLocalSolutionFile(t *testing.T) {
	t.Parallel()

	cwd := filepath.Join(t.TempDir(), "work")
	discovered := func(p string) []load.Discovery { return []load.Discovery{{Path: p}} }
	tests := []struct {
		name string
		sel  load.Selection
		want string
	}{
		{
			name: "explicit file as given",
			sel:  load.Selection{Source: source.Classification{Kind: source.KindLocalFile, Ref: "./sub/app.yaml"}},
			want: "./sub/app.yaml",
		},
		{
			name: "discovered file relative to cwd",
			sel: load.Selection{
				Source:     source.Classification{Kind: source.KindAutoDiscover},
				Discovered: discovered(filepath.Join(cwd, "scafctl", "solution.yaml")),
			},
			want: filepath.Join("scafctl", "solution.yaml"),
		},
		{
			name: "discovered path that cannot be made relative is unchanged",
			sel: load.Selection{
				Source:     source.Classification{Kind: source.KindAutoDiscover},
				Discovered: discovered("relative.yaml"),
			},
			want: "relative.yaml",
		},
		{name: "stdin", sel: load.Selection{Source: source.Classification{Kind: source.KindStdin, Ref: "-"}}},
		{name: "url", sel: load.Selection{Source: source.Classification{Kind: source.KindURL, Ref: "https://example.com/s.yaml"}}},
		{name: "catalog", sel: load.Selection{Source: source.Classification{Kind: source.KindBareName, Ref: "my-app"}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.want, localSolutionFile(tt.sel, cwd))
		})
	}
}

func TestResolverOptions_renderResolverDiagnostics_NilCliParamsNoPanic(t *testing.T) {
	t.Parallel()

	var stdout, stderr bytes.Buffer
	streams := &terminal.IOStreams{
		In:     nil,
		Out:    &stdout,
		ErrOut: &stderr,
	}

	// CliParams is intentionally nil to mirror direct ResolverOptions.Run()
	// invocations outside the cobra wiring. The fallback writer must default
	// cli params so Writer methods do not panic on a nil dereference.
	opts := &ResolverOptions{
		sharedResolverOptions: sharedResolverOptions{
			IOStreams: streams,
			CliParams: nil,
		},
	}

	// No writer seeded into the context forces the IOStreams fallback path.
	ctx := context.Background()

	// A generic error is not validation-only, so it renders as a plain
	// "resolver(s) failed" summary rather than a validation failure.
	assert.NotPanics(t, func() {
		opts.renderResolverDiagnostics(ctx, assert.AnError)
	})
	assert.Contains(t, stderr.String(), "resolver(s) failed")
}

func TestResolverOptions_renderResolverDiagnostics_NoIOStreamsNoPanic(t *testing.T) {
	t.Parallel()

	// Without a context writer and without IOStreams there is nowhere to write,
	// so the function must return without panicking.
	opts := &ResolverOptions{}

	assert.NotPanics(t, func() {
		opts.renderResolverDiagnostics(context.Background(), assert.AnError)
	})
}

func TestResolverOptions_Run_CamelCaseAndDiscoveryModes(t *testing.T) {
	t.Parallel()

	t.Run("camelCase resolver in empty dir returns FileNotFound instead of invalid catalog ref", func(t *testing.T) {
		t.Parallel()
		var stdout, stderr bytes.Buffer
		cliParams := settings.NewCliParams()
		cliParams.ExitOnError = false

		opts := &ResolverOptions{
			sharedResolverOptions: sharedResolverOptions{
				IOStreams: &terminal.IOStreams{Out: &stdout, ErrOut: &stderr},
				CliParams: cliParams,
			},
			Names: []string{"wifToken"},
		}

		ctx := logger.WithLogger(provider.WithWorkingDirectory(t.Context(), t.TempDir()), logger.Get(0))
		err := opts.Run(ctx)
		require.Error(t, err)
		assert.ErrorIs(t, err, load.ErrNoSolutionFound)
		assert.Equal(t, exitcode.FileNotFound, exitcode.GetCode(err))
		assert.NotContains(t, err.Error(), "invalid solution reference")
	})

	t.Run("malformed ref arg returns InvalidInput even when solution.yaml exists", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		solYAML := "apiVersion: scafctl.io/v1\nkind: Solution\nmetadata:\n  name: local\n  version: 1.0.0\nspec:\n  resolvers: {}\n"
		require.NoError(t, os.WriteFile(filepath.Join(dir, "solution.yaml"), []byte(solYAML), 0o600))

		var stdout, stderr bytes.Buffer
		cliParams := settings.NewCliParams()
		cliParams.ExitOnError = false

		opts := &ResolverOptions{
			sharedResolverOptions: sharedResolverOptions{
				IOStreams: &terminal.IOStreams{Out: &stdout, ErrOut: &stderr},
				CliParams: cliParams,
			},
			Names: []string{"my-app@"},
		}

		ctx := logger.WithLogger(provider.WithWorkingDirectory(t.Context(), dir), logger.Get(0))
		err := opts.Run(ctx)
		require.Error(t, err)
		assert.ErrorIs(t, err, source.ErrInvalidRef)
		assert.Equal(t, exitcode.InvalidInput, exitcode.GetCode(err))
	})

	t.Run("actions.yaml-only repo resolves camelCase resolver", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		actionsYAML := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: actions-only
  version: 1.0.0
spec:
  resolvers:
    wifToken:
      type: string
      resolve:
        with:
          - provider: static
            inputs:
              value: token-from-actions
`
		require.NoError(t, os.WriteFile(filepath.Join(dir, "actions.yaml"), []byte(actionsYAML), 0o600))

		var stdout, stderr bytes.Buffer
		cliParams := settings.NewCliParams()
		cliParams.ExitOnError = false

		opts := &ResolverOptions{
			sharedResolverOptions: sharedResolverOptions{
				IOStreams:       &terminal.IOStreams{Out: &stdout, ErrOut: &stderr},
				CliParams:       cliParams,
				KvxOutputFlags:  flags.KvxOutputFlags{Output: "json"},
				ResolverTimeout: 30 * time.Second,
				PhaseTimeout:    5 * time.Minute,
				registry:        testRegistry(),
			},
			Names: []string{"wifToken"},
		}

		ctx := logger.WithLogger(provider.WithWorkingDirectory(t.Context(), dir), logger.Get(0))
		require.NoError(t, opts.Run(ctx))
		assert.Contains(t, stdout.String(), "token-from-actions")
	})

	t.Run("coexisting solution.yaml and actions.yaml chooses solution without ambiguity, and --action chooses actions.yaml", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		solutionYAML := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: dual-solution
  version: 1.0.0
spec:
  resolvers:
    wifToken:
      type: string
      resolve:
        with:
          - provider: static
            inputs:
              value: from-solution-yaml
`
		actionsYAML := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: dual-actions
  version: 1.0.0
spec:
  resolvers:
    wifToken:
      type: string
      resolve:
        with:
          - provider: static
            inputs:
              value: from-actions-yaml
  workflow:
    actions:
      release:
        provider: static
        inputs:
          value:
            rslvr: wifToken
`
		require.NoError(t, os.WriteFile(filepath.Join(dir, "solution.yaml"), []byte(solutionYAML), 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "actions.yaml"), []byte(actionsYAML), 0o600))

		// Without --action: picks solution.yaml and prints no multi-match warning even under --verbose.
		var so1, se1 bytes.Buffer
		cli1 := settings.NewCliParams()
		cli1.ExitOnError = false
		cli1.Verbose = true
		cli1.NoColor = true
		ios1 := &terminal.IOStreams{Out: &so1, ErrOut: &se1}
		ctx1 := writer.WithWriter(
			settings.IntoContext(logger.WithLogger(provider.WithWorkingDirectory(t.Context(), dir), logger.Get(0)), cli1),
			writer.New(ios1, cli1),
		)

		opts1 := &ResolverOptions{
			sharedResolverOptions: sharedResolverOptions{
				IOStreams:       ios1,
				CliParams:       cli1,
				KvxOutputFlags:  flags.KvxOutputFlags{Output: "json"},
				ResolverTimeout: 30 * time.Second,
				PhaseTimeout:    5 * time.Minute,
				registry:        testRegistry(),
			},
			Names: []string{"wifToken"},
		}
		require.NoError(t, opts1.Run(ctx1))
		assert.Contains(t, so1.String(), "from-solution-yaml")
		assert.NotContains(t, se1.String(), "Multiple solution files found")

		// With --action release: switches to DiscoveryModeAction and picks actions.yaml.
		var so2, se2 bytes.Buffer
		cli2 := settings.NewCliParams()
		cli2.ExitOnError = false
		ios2 := &terminal.IOStreams{Out: &so2, ErrOut: &se2}
		ctx2 := settings.IntoContext(logger.WithLogger(provider.WithWorkingDirectory(t.Context(), dir), logger.Get(0)), cli2)

		opts2 := &ResolverOptions{
			sharedResolverOptions: sharedResolverOptions{
				IOStreams:       ios2,
				CliParams:       cli2,
				KvxOutputFlags:  flags.KvxOutputFlags{Output: "json"},
				ResolverTimeout: 30 * time.Second,
				PhaseTimeout:    5 * time.Minute,
				registry:        testRegistry(),
			},
			Actions: []string{"release"},
		}
		require.NoError(t, opts2.Run(ctx2))
		assert.Contains(t, so2.String(), "from-actions-yaml")
	})

	t.Run("embedder binaryName mycli and ActionDiscoveryFileNames fallback", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		deployYAML := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: mycli-deploy
  version: 1.0.0
spec:
  resolvers:
    wifToken:
      type: string
      resolve:
        with:
          - provider: static
            inputs:
              value: from-mycli-deploy
`
		require.NoError(t, os.WriteFile(filepath.Join(dir, "deploy.yaml"), []byte(deployYAML), 0o600))

		var stdout, stderr bytes.Buffer
		cliParams := settings.NewCliParams()
		cliParams.ExitOnError = false
		cliParams.BinaryName = "mycli"
		cliParams.ActionDiscoveryFileNames = []string{"deploy.yaml"}

		opts := &ResolverOptions{
			BinaryName: "mycli",
			sharedResolverOptions: sharedResolverOptions{
				IOStreams:       &terminal.IOStreams{Out: &stdout, ErrOut: &stderr},
				CliParams:       cliParams,
				KvxOutputFlags:  flags.KvxOutputFlags{Output: "json"},
				ResolverTimeout: 30 * time.Second,
				PhaseTimeout:    5 * time.Minute,
				registry:        testRegistry(),
			},
			Names: []string{"wifToken"},
		}

		ctx := settings.IntoContext(
			logger.WithLogger(provider.WithWorkingDirectory(t.Context(), dir), logger.Get(0)),
			cliParams,
		)
		require.NoError(t, opts.Run(ctx))
		assert.Contains(t, stdout.String(), "from-mycli-deploy")
	})
}

func TestResolverOptions_Run_ActionFlag_ResolveAllAndExtendedLocations(t *testing.T) {
	t.Parallel()

	t.Run("--action on 0-ref action succeeds when --resolve-all is set", func(t *testing.T) {
		t.Parallel()
		tmpDir := t.TempDir()
		solPath := filepath.Join(tmpDir, "solution.yaml")
		solYAML := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: resolve-all-zero-ref
  version: 1.0.0
spec:
  resolvers:
    greeting:
      resolve:
        with:
          - provider: static
            inputs:
              value: hello
    debugOnly:
      explicit: true
      resolve:
        with:
          - provider: static
            inputs:
              value: explicit-val
  workflow:
    actions:
      clean:
        provider: shell
        inputs:
          command: "echo clean"
`
		require.NoError(t, os.WriteFile(solPath, []byte(solYAML), 0o600))

		var stdout, stderr bytes.Buffer
		cliParams := settings.NewCliParams()
		cliParams.ExitOnError = false

		opts := &ResolverOptions{
			sharedResolverOptions: sharedResolverOptions{
				IOStreams:       &terminal.IOStreams{Out: &stdout, ErrOut: &stderr},
				CliParams:       cliParams,
				File:            solPath,
				ResolveAll:      true,
				KvxOutputFlags:  flags.KvxOutputFlags{Output: "json"},
				ResolverTimeout: 10 * time.Second,
				PhaseTimeout:    30 * time.Second,
				registry:        testRegistry(newMockProvider("shell")),
			},
			Actions: []string{"clean"},
		}

		ctx := logger.WithLogger(context.Background(), logger.Get(0))
		require.NoError(t, opts.Run(ctx))

		var result map[string]any
		require.NoError(t, json.Unmarshal(stdout.Bytes(), &result))
		assert.Equal(t, "hello", result["greeting"])
		assert.Equal(t, "explicit-val", result["debugOnly"])
	})

	t.Run("--action extracts from continueOnError, retry.retryIf, spec.calls args, and spec.functions call sites", func(t *testing.T) {
		t.Parallel()
		tmpDir := t.TempDir()
		solPath := filepath.Join(tmpDir, "solution.yaml")
		solYAML := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: extended-action-refs
  version: 1.0.0
spec:
  functions:
    banner:
      params:
        - name: msg
          type: string
      cel: "'[' + _.args.msg + ']'"
  calls:
    invokeShell:
      args:
        cmd:
          type: string
      provider: shell
      inputs:
        command:
          expr: "_.args.cmd"
  resolvers:
    callTarget:
      resolve:
        with:
          - provider: static
            inputs:
              value: "deploy-cmd"
    fnInput:
      resolve:
        with:
          - provider: static
            inputs:
              value: "ready"
    errGate:
      resolve:
        with:
          - provider: static
            inputs:
              value: true
    retryGate:
      resolve:
        with:
          - provider: static
            inputs:
              value: false
    unused:
      resolve:
        with:
          - provider: static
            inputs:
              value: "skip"
  workflow:
    actions:
      runCall:
        call: invokeShell
        args:
          cmd:
            tmpl: "{{ banner .fnInput }} {{ ._.callTarget }}"
        continueOnError:
          expr: "_.errGate == true"
        retry:
          maxAttempts: 2
          retryIf: "_.retryGate == true"
`
		require.NoError(t, os.WriteFile(solPath, []byte(solYAML), 0o600))

		var stdout, stderr bytes.Buffer
		cliParams := settings.NewCliParams()
		cliParams.ExitOnError = false

		opts := &ResolverOptions{
			sharedResolverOptions: sharedResolverOptions{
				IOStreams:       &terminal.IOStreams{Out: &stdout, ErrOut: &stderr},
				CliParams:       cliParams,
				File:            solPath,
				KvxOutputFlags:  flags.KvxOutputFlags{Output: "json"},
				ResolverTimeout: 10 * time.Second,
				PhaseTimeout:    30 * time.Second,
				registry:        testRegistry(newMockProvider("shell")),
			},
			Actions: []string{"runCall"},
		}

		ctx := logger.WithLogger(context.Background(), logger.Get(0))
		require.NoError(t, opts.Run(ctx))

		var result map[string]any
		require.NoError(t, json.Unmarshal(stdout.Bytes(), &result))
		assert.Contains(t, result, "callTarget")
		assert.Contains(t, result, "fnInput")
		assert.Contains(t, result, "errGate")
		assert.Contains(t, result, "retryGate")
		assert.NotContains(t, result, "unused")
	})

	t.Run("skip-transform and on-validation-error ignore omit validation-only dependencies", func(t *testing.T) {
		t.Parallel()
		solPath := filepath.Join(t.TempDir(), "solution.yaml")
		solYAML := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: skip-val-deps
  version: 1.0.0
spec:
  resolvers:
    brokenValOnly:
      resolve:
        with:
          - provider: broken-from
    target:
      resolve:
        with:
          - provider: static
            inputs:
              value: "clean"
      validate:
        with:
          - provider: cel
            inputs:
              expression:
                expr: "__self != string(_.brokenValOnly)"
`
		require.NoError(t, os.WriteFile(solPath, []byte(solYAML), 0o600))

		for _, tc := range []struct {
			name          string
			skipTransform bool
			onValErr      string
		}{
			{name: "skip-transform", skipTransform: true},
			{name: "on-validation-error ignore", onValErr: "ignore"},
		} {
			var brokenCalls atomic.Int32
			var stdout, stderr bytes.Buffer
			cliParams := settings.NewCliParams()
			cliParams.ExitOnError = false
			opts := &ResolverOptions{
				sharedResolverOptions: sharedResolverOptions{
					IOStreams:         &terminal.IOStreams{Out: &stdout, ErrOut: &stderr},
					CliParams:         cliParams,
					File:              solPath,
					OnValidationError: tc.onValErr,
					KvxOutputFlags:    flags.KvxOutputFlags{Output: "json"},
					ResolverTimeout:   10 * time.Second,
					PhaseTimeout:      30 * time.Second,
					registry:          actionScopedTestRegistry(newCountingFailResolverProvider(&brokenCalls)),
				},
				Names:         []string{"target"},
				SkipTransform: tc.skipTransform,
			}
			ctx := logger.WithLogger(context.Background(), logger.Get(0))
			require.NoError(t, opts.Run(ctx), "%s: %s", tc.name, stderr.String())
			assert.Zero(t, brokenCalls.Load())
			var out map[string]any
			require.NoError(t, json.Unmarshal(stdout.Bytes(), &out))
			assert.Equal(t, map[string]any{"target": "clean"}, out)
		}
	})
}

func TestCommandResolver_SolutionAndActionShorthand(t *testing.T) {
	t.Parallel()

	t.Run("run resolver registers -s and -a and rejects -f catalog ref", func(t *testing.T) {
		t.Parallel()
		cliParams := settings.NewCliParams()
		cliParams.BinaryName = "mycli"
		cliParams.ExitOnError = false
		streams, _, errBuf := terminal.NewTestIOStreams()
		cmd := CommandResolver(cliParams, streams, "mycli/run")

		require.NotNil(t, cmd.Flags().ShorthandLookup("s"))
		assert.Equal(t, "solution", cmd.Flags().ShorthandLookup("s").Name)
		require.NotNil(t, cmd.Flags().ShorthandLookup("a"))
		assert.Equal(t, "action", cmd.Flags().ShorthandLookup("a").Name)

		cmd.SetArgs([]string{"db", "-f", "my-app"})
		err := cmd.Execute()
		require.Error(t, err)
		assert.Contains(t, err.Error()+errBuf.String(), "mycli run resolver -s my-app")
	})

	t.Run("validate resolver registers -s and -a and rejects -f catalog ref", func(t *testing.T) {
		t.Parallel()
		cliParams := settings.NewCliParams()
		cliParams.BinaryName = "mycli"
		cliParams.ExitOnError = false
		streams, _, errBuf := terminal.NewTestIOStreams()
		cmd := CommandValidateResolver(cliParams, streams, "mycli/validate")

		require.NotNil(t, cmd.Flags().ShorthandLookup("s"))
		assert.Equal(t, "solution", cmd.Flags().ShorthandLookup("s").Name)
		require.NotNil(t, cmd.Flags().ShorthandLookup("a"))
		assert.Equal(t, "action", cmd.Flags().ShorthandLookup("a").Name)

		cmd.SetArgs([]string{"-f", "my-app"})
		err := cmd.Execute()
		require.Error(t, err)
		assert.Contains(t, err.Error()+errBuf.String(), "mycli validate resolver -s my-app")
	})
}

func TestCommandResolver_DynamicHelp_CatalogAndVersionSelectors(t *testing.T) {
	tmpDir := t.TempDir()
	t.Setenv("XDG_DATA_HOME", tmpDir)

	localCat, err := catalog.NewLocalCatalogAt(filepath.Join(tmpDir, "scafctl", "catalog"), logr.Discard())
	require.NoError(t, err)

	storeVersion := func(ver, paramKey, desc string) {
		solYAML := []byte("apiVersion: scafctl.io/v1\nkind: Solution\nmetadata:\n  name: versioned-help\n  version: " + ver + "\nspec:\n  resolvers:\n    " + paramKey + ":\n      description: " + desc + "\n      type: string\n      resolve:\n        with:\n          - provider: parameter\n            inputs:\n              key: " + paramKey + "\n")
		ref := catalog.Reference{
			Kind:    catalog.ArtifactKindSolution,
			Name:    "versioned-help",
			Version: semver.MustParse(ver),
		}
		_, storeErr := localCat.Store(context.Background(), ref, solYAML, nil, nil, false)
		require.NoError(t, storeErr)
	}

	storeVersion("1.0.0", "v1_param", "version one parameter")
	storeVersion("2.0.0", "v2_param", "version two parameter")
	storeVersion("3.0.0-beta.1", "v3_pre_param", "prerelease three parameter")

	emptyDir := t.TempDir()

	// 1. -s with --catalog local and --version '^1.0.0' selects 1.0.0 (not 2.0.0)
	streams1, _, _ := terminal.NewTestIOStreams()
	var out1 bytes.Buffer
	cmd1 := CommandResolver(settings.NewCliParams(), streams1, "scafctl/run")
	cmd1.SetOut(&out1)
	cmd1.SetArgs([]string{"-s", "versioned-help", "--catalog", "local", "--version", "^1.0.0", "--help"})
	require.NoError(t, cmd1.ExecuteContext(provider.WithWorkingDirectory(t.Context(), emptyDir)))
	assert.Contains(t, out1.String(), "v1_param")
	assert.Contains(t, out1.String(), "version one parameter")
	assert.NotContains(t, out1.String(), "v2_param")
	assert.NotContains(t, out1.String(), "v3_pre_param")

	// 2. -s with --pre-release selects 3.0.0-beta.1 when unconstrained
	streams2, _, _ := terminal.NewTestIOStreams()
	var out2 bytes.Buffer
	cmd2 := CommandResolver(settings.NewCliParams(), streams2, "scafctl/run")
	cmd2.SetOut(&out2)
	cmd2.SetArgs([]string{"-s", "versioned-help", "-c", "local", "--pre-release", "--help"})
	require.NoError(t, cmd2.ExecuteContext(provider.WithWorkingDirectory(t.Context(), emptyDir)))
	assert.Contains(t, out2.String(), "v3_pre_param")
	assert.NotContains(t, out2.String(), "v2_param")

	// 3. validate resolver also honors -s, -c, and --version at help time
	streams3, _, _ := terminal.NewTestIOStreams()
	var out3 bytes.Buffer
	cmd3 := CommandValidateResolver(settings.NewCliParams(), streams3, "scafctl/validate")
	cmd3.SetOut(&out3)
	cmd3.SetArgs([]string{"-s", "versioned-help", "-c", "local", "--version", "^1.0.0", "--help"})
	require.NoError(t, cmd3.ExecuteContext(provider.WithWorkingDirectory(t.Context(), emptyDir)))
	assert.Contains(t, out3.String(), "v1_param")
	assert.NotContains(t, out3.String(), "v2_param")

	// 4. Positional catalog name with -c and --version selects 1.0.0 at help time
	streams4, _, _ := terminal.NewTestIOStreams()
	var out4 bytes.Buffer
	cmd4 := CommandResolver(settings.NewCliParams(), streams4, "scafctl/run")
	cmd4.SetOut(&out4)
	cmd4.SetArgs([]string{"versioned-help", "-c", "local", "--version", "^1.0.0", "--help"})
	require.NoError(t, cmd4.ExecuteContext(provider.WithWorkingDirectory(t.Context(), emptyDir)))
	assert.Contains(t, out4.String(), "v1_param")
	assert.NotContains(t, out4.String(), "v2_param")

	// 5. -f - --help reads solution from IOStreams.In
	stdinSol := []byte("apiVersion: scafctl.io/v1\nkind: Solution\nmetadata:\n  name: stdin-help\n  version: 1.0.0\nspec:\n  resolvers:\n    stdin_only_param:\n      description: parameter from stdin\n      type: string\n      resolve:\n        with:\n          - provider: parameter\n            inputs:\n              key: stdin_only_param\n")
	var out5 bytes.Buffer
	streams5 := &terminal.IOStreams{
		In:     io.NopCloser(bytes.NewReader(stdinSol)),
		Out:    &out5,
		ErrOut: &bytes.Buffer{},
	}
	cmd5 := CommandResolver(settings.NewCliParams(), streams5, "scafctl/run")
	cmd5.SetOut(&out5)
	cmd5.SetArgs([]string{"-f", "-", "--help"})
	require.NoError(t, cmd5.ExecuteContext(provider.WithWorkingDirectory(t.Context(), emptyDir)))
	assert.Contains(t, out5.String(), "stdin_only_param")
	assert.Contains(t, out5.String(), "parameter from stdin")
}

func TestResolverOptions_Run_PositionalScopeMatrix(t *testing.T) {
	t.Parallel()

	solutionYAML := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: positional-scope-matrix
  version: 1.0.0
spec:
  resolvers:
    owner:
      type: string
      resolve:
        with:
          - provider: static
            inputs:
              value: platform-team
    rawData:
      type: string
      internal: true
      resolve:
        with:
          - provider: static
            inputs:
              value: internal-payload
    secretInternal:
      type: string
      internal: true
      sensitive: true
      resolve:
        with:
          - provider: static
            inputs:
              value: secret-internal-val
    publicSecret:
      type: string
      sensitive: true
      resolve:
        with:
          - provider: static
            inputs:
              value: top-secret-val
    summary:
      type: string
      resolve:
        with:
          - provider: cel
            inputs:
              expression: "_.owner + ':' + _.rawData"
    port:
      type: int
      resolve:
        with:
          - provider: static
            inputs:
              value: 9090
    unrelated:
      type: string
      resolve:
        with:
          - provider: static
            inputs:
              value: unused-value
`

	writeSolution := func(t *testing.T) string {
		t.Helper()
		p := filepath.Join(t.TempDir(), "solution.yaml")
		require.NoError(t, os.WriteFile(p, []byte(solutionYAML), 0o600))
		return p
	}

	t.Run("single target json omits internal and normal dependencies unless --include-deps", func(t *testing.T) {
		t.Parallel()
		solPath := writeSolution(t)

		var stdout, stderr bytes.Buffer
		cliParams := settings.NewCliParams()
		cliParams.ExitOnError = false

		opts := &ResolverOptions{
			sharedResolverOptions: sharedResolverOptions{
				IOStreams:       &terminal.IOStreams{Out: &stdout, ErrOut: &stderr},
				CliParams:       cliParams,
				File:            solPath,
				KvxOutputFlags:  flags.KvxOutputFlags{Output: "json"},
				ResolverTimeout: 10 * time.Second,
				PhaseTimeout:    30 * time.Second,
				registry:        actionScopedTestRegistry(),
			},
			Names: []string{"summary"},
		}

		ctx := redact.WithSuppressGitHubActionsMasks(logger.WithLogger(context.Background(), logger.Get(0)))
		require.NoError(t, opts.Run(ctx))

		var got map[string]any
		require.NoError(t, json.Unmarshal(stdout.Bytes(), &got))
		assert.Equal(t, map[string]any{"summary": "platform-team:internal-payload"}, got)
	})

	t.Run("single target with --include-deps json includes executed dependencies", func(t *testing.T) {
		t.Parallel()
		solPath := writeSolution(t)

		var stdout, stderr bytes.Buffer
		cliParams := settings.NewCliParams()
		cliParams.ExitOnError = false

		opts := &ResolverOptions{
			sharedResolverOptions: sharedResolverOptions{
				IOStreams:       &terminal.IOStreams{Out: &stdout, ErrOut: &stderr},
				CliParams:       cliParams,
				File:            solPath,
				KvxOutputFlags:  flags.KvxOutputFlags{Output: "json"},
				ResolverTimeout: 10 * time.Second,
				PhaseTimeout:    30 * time.Second,
				registry:        actionScopedTestRegistry(),
			},
			Names:       []string{"summary"},
			IncludeDeps: true,
		}

		ctx := redact.WithSuppressGitHubActionsMasks(logger.WithLogger(context.Background(), logger.Get(0)))
		require.NoError(t, opts.Run(ctx))

		var got map[string]any
		require.NoError(t, json.Unmarshal(stdout.Bytes(), &got))
		assert.Equal(t, map[string]any{
			"owner":   "platform-team",
			"rawData": "internal-payload",
			"summary": "platform-team:internal-payload",
		}, got)
	})

	t.Run("single target with --resolve-all json includes all resolvers", func(t *testing.T) {
		t.Parallel()
		solPath := writeSolution(t)

		var stdout, stderr bytes.Buffer
		cliParams := settings.NewCliParams()
		cliParams.ExitOnError = false

		opts := &ResolverOptions{
			sharedResolverOptions: sharedResolverOptions{
				IOStreams:       &terminal.IOStreams{Out: &stdout, ErrOut: &stderr},
				CliParams:       cliParams,
				File:            solPath,
				ResolveAll:      true,
				KvxOutputFlags:  flags.KvxOutputFlags{Output: "json"},
				ResolverTimeout: 10 * time.Second,
				PhaseTimeout:    30 * time.Second,
				registry:        actionScopedTestRegistry(),
			},
			Names: []string{"summary"},
		}

		ctx := redact.WithSuppressGitHubActionsMasks(logger.WithLogger(context.Background(), logger.Get(0)))
		require.NoError(t, opts.Run(ctx))

		var got map[string]any
		require.NoError(t, json.Unmarshal(stdout.Bytes(), &got))
		assert.Contains(t, got, "summary")
		assert.Contains(t, got, "owner")
		assert.Contains(t, got, "rawData")
		assert.Contains(t, got, "unrelated")
	})

	t.Run("yaml table and quiet output formats honor positional scoping", func(t *testing.T) {
		t.Parallel()
		solPath := writeSolution(t)

		for _, format := range []string{"yaml", "table", "quiet"} {
			var stdout, stderr bytes.Buffer
			cliParams := settings.NewCliParams()
			cliParams.ExitOnError = false
			cliParams.NoColor = true

			opts := &ResolverOptions{
				sharedResolverOptions: sharedResolverOptions{
					IOStreams:       &terminal.IOStreams{Out: &stdout, ErrOut: &stderr},
					CliParams:       cliParams,
					File:            solPath,
					KvxOutputFlags:  flags.KvxOutputFlags{Output: format},
					ResolverTimeout: 10 * time.Second,
					PhaseTimeout:    30 * time.Second,
					registry:        actionScopedTestRegistry(),
				},
				Names: []string{"summary", "port"},
			}

			ctx := redact.WithSuppressGitHubActionsMasks(logger.WithLogger(context.Background(), logger.Get(0)))
			require.NoError(t, opts.Run(ctx), "format=%s", format)

			out := stdout.String()
			if format == "quiet" {
				assert.Empty(t, out)
				continue
			}
			assert.Contains(t, out, "summary", "format=%s", format)
			assert.Contains(t, out, "platform-team:internal-payload", "format=%s", format)
			assert.Contains(t, out, "port", "format=%s", format)
			assert.Contains(t, out, "9090", "format=%s", format)
			assert.NotContains(t, out, "rawData", "format=%s", format)
			assert.NotContains(t, out, "owner", "format=%s", format)
			assert.NotContains(t, out, "unrelated", "format=%s", format)
		}
	})

	t.Run("explicit internal target renders in json and table while preserving sensitive redaction", func(t *testing.T) {
		t.Parallel()
		solPath := writeSolution(t)

		// Explicit non-sensitive internal target in table mode is shown.
		var tableOut, tableErr bytes.Buffer
		cliParams := settings.NewCliParams()
		cliParams.ExitOnError = false
		cliParams.NoColor = true

		optsTable := &ResolverOptions{
			sharedResolverOptions: sharedResolverOptions{
				IOStreams:       &terminal.IOStreams{Out: &tableOut, ErrOut: &tableErr},
				CliParams:       cliParams,
				File:            solPath,
				KvxOutputFlags:  flags.KvxOutputFlags{Output: "table"},
				ResolverTimeout: 10 * time.Second,
				PhaseTimeout:    30 * time.Second,
				registry:        actionScopedTestRegistry(),
			},
			Names: []string{"rawData"},
		}
		ctx := redact.WithSuppressGitHubActionsMasks(logger.WithLogger(context.Background(), logger.Get(0)))
		require.NoError(t, optsTable.Run(ctx))
		assert.Contains(t, tableOut.String(), "rawData")
		assert.Contains(t, tableOut.String(), "internal-payload")

		// Explicit internal + sensitive target in table mode still redacts value.
		var secOut, secErr bytes.Buffer
		optsSec := &ResolverOptions{
			sharedResolverOptions: sharedResolverOptions{
				IOStreams:       &terminal.IOStreams{Out: &secOut, ErrOut: &secErr},
				CliParams:       cliParams,
				File:            solPath,
				KvxOutputFlags:  flags.KvxOutputFlags{Output: "table"},
				ResolverTimeout: 10 * time.Second,
				PhaseTimeout:    30 * time.Second,
				registry:        actionScopedTestRegistry(),
			},
			Names: []string{"secretInternal"},
		}
		require.NoError(t, optsSec.Run(ctx))
		assert.Contains(t, secOut.String(), "secretInternal")
		assert.Contains(t, secOut.String(), "[REDACTED]")
		assert.NotContains(t, secOut.String(), "secret-internal-val")

		// Non-targeted internal dependency stays omitted in table mode even with --include-deps.
		var depsTableOut, depsTableErr bytes.Buffer
		optsDepsTable := &ResolverOptions{
			sharedResolverOptions: sharedResolverOptions{
				IOStreams:       &terminal.IOStreams{Out: &depsTableOut, ErrOut: &depsTableErr},
				CliParams:       cliParams,
				File:            solPath,
				KvxOutputFlags:  flags.KvxOutputFlags{Output: "table"},
				ResolverTimeout: 10 * time.Second,
				PhaseTimeout:    30 * time.Second,
				registry:        actionScopedTestRegistry(),
			},
			Names:       []string{"summary"},
			IncludeDeps: true,
		}
		require.NoError(t, optsDepsTable.Run(ctx))
		assert.Contains(t, depsTableOut.String(), "summary")
		assert.Contains(t, depsTableOut.String(), "owner")
		assert.NotContains(t, depsTableOut.String(), "rawData")
	})

	t.Run("show-execution and snapshot retain full dependency metadata when target is scoped", func(t *testing.T) {
		t.Parallel()
		solPath := writeSolution(t)

		var execOut, execErr bytes.Buffer
		cliParams := settings.NewCliParams()
		cliParams.ExitOnError = false

		optsExec := &ResolverOptions{
			sharedResolverOptions: sharedResolverOptions{
				IOStreams:       &terminal.IOStreams{Out: &execOut, ErrOut: &execErr},
				CliParams:       cliParams,
				File:            solPath,
				KvxOutputFlags:  flags.KvxOutputFlags{Output: "json"},
				ResolverTimeout: 10 * time.Second,
				PhaseTimeout:    30 * time.Second,
				registry:        actionScopedTestRegistry(),
			},
			Names:         []string{"summary"},
			ShowExecution: true,
		}
		ctx := redact.WithSuppressGitHubActionsMasks(logger.WithLogger(context.Background(), logger.Get(0)))
		require.NoError(t, optsExec.Run(ctx))

		var execResult map[string]any
		require.NoError(t, json.Unmarshal(execOut.Bytes(), &execResult))
		assert.Equal(t, "platform-team:internal-payload", execResult["summary"])
		assert.NotContains(t, execResult, "owner")
		assert.NotContains(t, execResult, "rawData")
		execMeta, ok := execResult["__execution"].(map[string]any)
		require.True(t, ok)
		resolversMeta, ok := execMeta["resolvers"].(map[string]any)
		require.True(t, ok)
		assert.Contains(t, resolversMeta, "summary")
		assert.Contains(t, resolversMeta, "owner")
		assert.Contains(t, resolversMeta, "rawData")

		snapFile := filepath.Join(t.TempDir(), "snapshot.json")
		var snapOut, snapErr bytes.Buffer
		optsSnap := &ResolverOptions{
			sharedResolverOptions: sharedResolverOptions{
				IOStreams:       &terminal.IOStreams{Out: &snapOut, ErrOut: &snapErr},
				CliParams:       cliParams,
				File:            solPath,
				ResolverTimeout: 10 * time.Second,
				PhaseTimeout:    30 * time.Second,
				registry:        actionScopedTestRegistry(),
			},
			Names:        []string{"summary"},
			Snapshot:     true,
			SnapshotFile: snapFile,
		}
		require.NoError(t, optsSnap.Run(ctx))
		snapBytes, readErr := os.ReadFile(snapFile)
		require.NoError(t, readErr)
		var snapDoc map[string]any
		require.NoError(t, json.Unmarshal(snapBytes, &snapDoc))
		snapResolvers, ok := snapDoc["resolvers"].(map[string]any)
		require.True(t, ok)
		assert.Contains(t, snapResolvers, "summary")
		assert.Contains(t, snapResolvers, "owner")
		assert.Contains(t, snapResolvers, "rawData")
	})

	t.Run("failing transitive dependency preserves diagnostics in structured failure output", func(t *testing.T) {
		t.Parallel()
		brokenSolPath := filepath.Join(t.TempDir(), "broken.yaml")
		brokenYAML := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: broken-dep-scope
  version: 1.0.0
spec:
  resolvers:
    brokenDep:
      internal: true
      resolve:
        with:
          - provider: broken-from
    summary:
      resolve:
        with:
          - provider: cel
            inputs:
              expression: "string(_.brokenDep)"
`
		require.NoError(t, os.WriteFile(brokenSolPath, []byte(brokenYAML), 0o600))

		var brokenCalls atomic.Int32
		var stdout, stderr bytes.Buffer
		cliParams := settings.NewCliParams()
		cliParams.ExitOnError = false

		opts := &ResolverOptions{
			sharedResolverOptions: sharedResolverOptions{
				IOStreams:       &terminal.IOStreams{Out: &stdout, ErrOut: &stderr},
				CliParams:       cliParams,
				File:            brokenSolPath,
				KvxOutputFlags:  flags.KvxOutputFlags{Output: "json"},
				ResolverTimeout: 10 * time.Second,
				PhaseTimeout:    30 * time.Second,
				registry:        actionScopedTestRegistry(newCountingFailResolverProvider(&brokenCalls)),
			},
			Names: []string{"summary"},
		}

		ctx := redact.WithSuppressGitHubActionsMasks(logger.WithLogger(context.Background(), logger.Get(0)))
		runErr := opts.Run(ctx)
		require.Error(t, runErr)
		assert.Equal(t, int32(1), brokenCalls.Load())

		var failureDoc map[string]any
		require.NoError(t, json.Unmarshal(stdout.Bytes(), &failureDoc))
		assert.Equal(t, "failed", failureDoc["__status"])
		diagsJSON, marshalErr := json.Marshal(failureDoc["__diagnostics"])
		require.NoError(t, marshalErr)
		assert.Contains(t, string(diagsJSON), "brokenDep")
	})

	t.Run("embedder custom binary name mycli wires --include-deps help and scoped execution", func(t *testing.T) {
		t.Parallel()
		solPath := writeSolution(t)

		cliParams := settings.NewCliParams()
		cliParams.BinaryName = "mycli"
		cliParams.ExitOnError = false

		helpStreams, _, _ := terminal.NewTestIOStreams()
		var helpOut bytes.Buffer
		cmd := CommandResolver(cliParams, helpStreams, "mycli/run")
		cmd.SetOut(&helpOut)
		cmd.SetArgs([]string{"--help"})
		require.NoError(t, cmd.ExecuteContext(provider.WithWorkingDirectory(t.Context(), t.TempDir())))
		assert.Contains(t, helpOut.String(), "mycli run resolver db config --include-deps")
		assert.Contains(t, helpOut.String(), "--include-deps")

		valCmd := CommandValidateResolver(cliParams, helpStreams, "mycli/validate")
		require.NotNil(t, valCmd.Flags().Lookup("include-deps"))

		var runOut, runErr bytes.Buffer
		runStreams := &terminal.IOStreams{Out: &runOut, ErrOut: &runErr}
		execCmd := CommandResolver(cliParams, runStreams, "mycli/run")
		execCmd.SetArgs([]string{"summary", "-f", solPath, "-o", "json"})
		ctx := redact.WithSuppressGitHubActionsMasks(logger.WithLogger(context.Background(), logger.Get(0)))
		require.NoError(t, execCmd.ExecuteContext(ctx))

		var got map[string]any
		require.NoError(t, json.Unmarshal(runOut.Bytes(), &got))
		assert.Equal(t, map[string]any{"summary": "platform-team:internal-payload"}, got)
	})

	t.Run("explicit internal target with tracked credential stays scrubbed in json --show-sensitive", func(t *testing.T) {
		t.Parallel()
		solPath := writeSolution(t)

		var stdout, stderr bytes.Buffer
		cliParams := settings.NewCliParams()
		cliParams.ExitOnError = false

		opts := &ResolverOptions{
			sharedResolverOptions: sharedResolverOptions{
				IOStreams:       &terminal.IOStreams{Out: &stdout, ErrOut: &stderr},
				CliParams:       cliParams,
				File:            solPath,
				ShowSensitive:   true,
				KvxOutputFlags:  flags.KvxOutputFlags{Output: "json"},
				ResolverTimeout: 10 * time.Second,
				PhaseTimeout:    30 * time.Second,
				registry:        actionScopedTestRegistry(),
			},
			Names: []string{"secretInternal"},
		}

		tracker := redact.NewTracker()
		ctx := redact.WithSuppressGitHubActionsMasks(
			redact.WithTracker(logger.WithLogger(context.Background(), logger.Get(0)), tracker),
		)
		tracker.Track("secret-internal-val")

		require.NoError(t, opts.Run(ctx))

		var got map[string]any
		require.NoError(t, json.Unmarshal(stdout.Bytes(), &got))
		assert.Equal(t, map[string]any{"secretInternal": redact.RedactedPlaceholder}, got)
		assert.NotContains(t, stdout.String(), "secret-internal-val")
	})

	t.Run("-o test reconstructs positional target --include-deps and --action args", func(t *testing.T) {
		t.Parallel()

		withActionYAML := solutionYAML + `  workflow:
    actions:
      announce:
        provider: static
        inputs:
          value:
            rslvr: summary
`
		solPath := filepath.Join(t.TempDir(), "solution.yaml")
		require.NoError(t, os.WriteFile(solPath, []byte(withActionYAML), 0o600))

		ctx := redact.WithSuppressGitHubActionsMasks(logger.WithLogger(context.Background(), logger.Get(0)))

		// 1. Scoped positional target (-o test)
		var outScoped, errScoped bytes.Buffer
		cliScoped := settings.NewCliParams()
		cliScoped.ExitOnError = false
		iosScoped := &terminal.IOStreams{Out: &outScoped, ErrOut: &errScoped}
		optsScoped := &ResolverOptions{
			sharedResolverOptions: sharedResolverOptions{
				IOStreams:       iosScoped,
				CliParams:       cliScoped,
				File:            solPath,
				KvxOutputFlags:  flags.KvxOutputFlags{Output: "test"},
				ResolverTimeout: 10 * time.Second,
				PhaseTimeout:    30 * time.Second,
				registry:        actionScopedTestRegistry(),
			},
			Names: []string{"summary"},
		}
		require.NoError(t, optsScoped.Run(writer.WithWriter(ctx, writer.New(iosScoped, cliScoped))))
		assert.Contains(t, outScoped.String(), "- summary")
		assert.NotContains(t, outScoped.String(), "--include-deps")
		assert.Contains(t, outScoped.String(), `__output["summary"]`)
		assert.NotContains(t, outScoped.String(), `__output["owner"]`)

		// 2. Positional target with --include-deps (-o test) matches -o json policy (includes internal rawData)
		var outDeps, errDeps bytes.Buffer
		iosDeps := &terminal.IOStreams{Out: &outDeps, ErrOut: &errDeps}
		optsDeps := &ResolverOptions{
			sharedResolverOptions: sharedResolverOptions{
				IOStreams:       iosDeps,
				CliParams:       cliScoped,
				File:            solPath,
				TestName:        "summary-with-deps",
				KvxOutputFlags:  flags.KvxOutputFlags{Output: "test"},
				ResolverTimeout: 10 * time.Second,
				PhaseTimeout:    30 * time.Second,
				registry:        actionScopedTestRegistry(),
			},
			Names:       []string{"summary"},
			IncludeDeps: true,
		}
		require.NoError(t, optsDeps.Run(writer.WithWriter(ctx, writer.New(iosDeps, cliScoped))))
		assert.Contains(t, outDeps.String(), "- summary")
		assert.Contains(t, outDeps.String(), "- --include-deps")
		assert.Contains(t, outDeps.String(), `__output["summary"]`)
		assert.Contains(t, outDeps.String(), `__output["owner"]`)
		assert.Contains(t, outDeps.String(), `__output["rawData"]`)

		// 3. --action (-o test) preserves --action flag and includes internal transitive deps matching -o json
		var outAct, errAct bytes.Buffer
		iosAct := &terminal.IOStreams{Out: &outAct, ErrOut: &errAct}
		optsAct := &ResolverOptions{
			sharedResolverOptions: sharedResolverOptions{
				IOStreams:       iosAct,
				CliParams:       cliScoped,
				File:            solPath,
				KvxOutputFlags:  flags.KvxOutputFlags{Output: "test"},
				ResolverTimeout: 10 * time.Second,
				PhaseTimeout:    30 * time.Second,
				registry:        actionScopedTestRegistry(),
			},
			Actions: []string{"announce"},
		}
		require.NoError(t, optsAct.Run(writer.WithWriter(ctx, writer.New(iosAct, cliScoped))))
		assert.Contains(t, outAct.String(), "- --action")
		assert.Contains(t, outAct.String(), "- announce")
		assert.Contains(t, outAct.String(), `__output["owner"]`)
		assert.Contains(t, outAct.String(), `__output["rawData"]`)

		// 4. --resolve-all (-o test) includes internal and non-credential sensitive values matching -o json
		var outAll, errAll bytes.Buffer
		iosAll := &terminal.IOStreams{Out: &outAll, ErrOut: &errAll}
		optsAll := &ResolverOptions{
			sharedResolverOptions: sharedResolverOptions{
				IOStreams:       iosAll,
				CliParams:       cliScoped,
				File:            solPath,
				ResolveAll:      true,
				TestName:        "summary-resolve-all",
				KvxOutputFlags:  flags.KvxOutputFlags{Output: "test"},
				ResolverTimeout: 10 * time.Second,
				PhaseTimeout:    30 * time.Second,
				registry:        actionScopedTestRegistry(),
			},
			Names: []string{"summary"},
		}
		require.NoError(t, optsAll.Run(writer.WithWriter(ctx, writer.New(iosAll, cliScoped))))
		assert.Contains(t, outAll.String(), "- --resolve-all")
		assert.Contains(t, outAll.String(), `__output["rawData"]`)
		assert.Contains(t, outAll.String(), `__output["publicSecret"] == "top-secret-val"`)

		// 5. Explicit sensitive target (-o test) matches -o json when non-credential, while tracked credentials stay scrubbed
		var outSens, errSens bytes.Buffer
		iosSens := &terminal.IOStreams{Out: &outSens, ErrOut: &errSens}
		optsSens := &ResolverOptions{
			sharedResolverOptions: sharedResolverOptions{
				IOStreams:       iosSens,
				CliParams:       cliScoped,
				File:            solPath,
				TestName:        "public-secret-target",
				KvxOutputFlags:  flags.KvxOutputFlags{Output: "test"},
				ResolverTimeout: 10 * time.Second,
				PhaseTimeout:    30 * time.Second,
				registry:        actionScopedTestRegistry(),
			},
			Names: []string{"publicSecret"},
		}
		require.NoError(t, optsSens.Run(writer.WithWriter(ctx, writer.New(iosSens, cliScoped))))
		assert.Contains(t, outSens.String(), `__output["publicSecret"] == "top-secret-val"`)

		var outCred, errCred bytes.Buffer
		iosCred := &terminal.IOStreams{Out: &outCred, ErrOut: &errCred}
		optsCred := &ResolverOptions{
			sharedResolverOptions: sharedResolverOptions{
				IOStreams:       iosCred,
				CliParams:       cliScoped,
				File:            solPath,
				TestName:        "tracked-cred-target",
				KvxOutputFlags:  flags.KvxOutputFlags{Output: "test"},
				ResolverTimeout: 10 * time.Second,
				PhaseTimeout:    30 * time.Second,
				registry:        actionScopedTestRegistry(),
			},
			Names: []string{"secretInternal"},
		}
		credTracker := redact.NewTracker()
		credTracker.Track("secret-internal-val")
		credCtx := redact.WithSuppressGitHubActionsMasks(
			redact.WithTracker(logger.WithLogger(context.Background(), logger.Get(0)), credTracker),
		)
		require.NoError(t, optsCred.Run(writer.WithWriter(credCtx, writer.New(iosCred, cliScoped))))
		assert.Contains(t, outCred.String(), redact.RedactedPlaceholder)
		assert.NotContains(t, outCred.String(), "secret-internal-val")
		snapBytes, snapReadErr := os.ReadFile(filepath.Join(filepath.Dir(solPath), "testdata", "tracked-cred-target.json"))
		require.NoError(t, snapReadErr)
		assert.Contains(t, string(snapBytes), redact.RedactedPlaceholder)
		assert.NotContains(t, string(snapBytes), "secret-internal-val")

		// 6. -o test with --show-execution excludes volatile __execution from both YAML assertions and golden snapshot
		var outShowExec, errShowExec bytes.Buffer
		iosShowExec := &terminal.IOStreams{Out: &outShowExec, ErrOut: &errShowExec}
		optsShowExec := &ResolverOptions{
			sharedResolverOptions: sharedResolverOptions{
				IOStreams:       iosShowExec,
				CliParams:       cliScoped,
				File:            solPath,
				TestName:        "summary-show-exec",
				KvxOutputFlags:  flags.KvxOutputFlags{Output: "test"},
				ResolverTimeout: 10 * time.Second,
				PhaseTimeout:    30 * time.Second,
				registry:        actionScopedTestRegistry(),
			},
			Names:         []string{"summary"},
			ShowExecution: true,
		}
		require.NoError(t, optsShowExec.Run(writer.WithWriter(ctx, writer.New(iosShowExec, cliScoped))))
		assert.NotContains(t, outShowExec.String(), "__execution")
		showExecSnap, showExecErr := os.ReadFile(filepath.Join(filepath.Dir(solPath), "testdata", "summary-show-exec.json"))
		require.NoError(t, showExecErr)
		assert.NotContains(t, string(showExecSnap), "__execution")
		assert.Contains(t, string(showExecSnap), `"summary": "platform-team:internal-payload"`)

		// 7. -o test rejects credential-bearing literals in positional DynamicArgs, -r ResolverParams, and --test-name
		paramSolYAML := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: param-cred-test
  version: 1.0.0
spec:
  resolvers:
    apiKey:
      type: string
      sensitive: true
      resolve:
        with:
          - provider: parameter
            inputs:
              key: apiKey
`
		paramSolDir := t.TempDir()
		paramSolPath := filepath.Join(paramSolDir, "solution.yaml")
		require.NoError(t, os.WriteFile(paramSolPath, []byte(paramSolYAML), 0o600))

		argTracker := redact.NewTracker()
		argTracker.Track("cli-tracked-secret-999")
		argCtx := redact.WithSuppressGitHubActionsMasks(
			redact.WithTracker(logger.WithLogger(context.Background(), logger.Get(0)), argTracker),
		)

		for _, tc := range []struct {
			name        string
			dynamicArgs []string
			flagParams  []string
			testName    string
		}{
			{name: "positional key=value", dynamicArgs: []string{"apiKey=cli-tracked-secret-999"}},
			{name: "-r key=value", flagParams: []string{"apiKey=cli-tracked-secret-999"}},
			{name: "--test-name", flagParams: []string{"apiKey=safe-value"}, testName: "cli-tracked-secret-999"},
		} {
			var rejOut, rejErr bytes.Buffer
			iosRej := &terminal.IOStreams{Out: &rejOut, ErrOut: &rejErr}
			optsRej := &ResolverOptions{
				sharedResolverOptions: sharedResolverOptions{
					IOStreams:         iosRej,
					CliParams:         cliScoped,
					File:              paramSolPath,
					ResolverParams:    tc.flagParams,
					OnUnknownResolver: "ignore",
					TestName:          tc.testName,
					KvxOutputFlags:    flags.KvxOutputFlags{Output: "test"},
					ResolverTimeout:   10 * time.Second,
					PhaseTimeout:      30 * time.Second,
					registry:          actionScopedTestRegistry(),
				},
				Names:       []string{"apiKey"},
				DynamicArgs: tc.dynamicArgs,
			}
			err := optsRej.Run(writer.WithWriter(argCtx, writer.New(iosRej, cliScoped)))
			require.Error(t, err, "case=%s", tc.name)
			assert.Equal(t, exitcode.InvalidInput, exitcode.GetCode(err), "case=%s", tc.name)
			assert.Empty(t, rejOut.String(), "case=%s must not emit YAML on stdout", tc.name)
			assert.NotContains(t, rejErr.String(), "cli-tracked-secret-999", "case=%s must not leak secret on stderr", tc.name)
		}
		_, statErr := os.Stat(filepath.Join(paramSolDir, "testdata"))
		assert.True(t, os.IsNotExist(statErr), "rejected -o test runs must not create snapshot files")

		// @file reference keeps only the file reference in args while scrubbing the resolved value in assertions and snapshot.
		secretFile := filepath.Join(paramSolDir, "params.yaml")
		require.NoError(t, os.WriteFile(secretFile, []byte("apiKey: cli-tracked-secret-999\n"), 0o600))
		var fileOut, fileErr bytes.Buffer
		iosFile := &terminal.IOStreams{Out: &fileOut, ErrOut: &fileErr}
		optsFile := &ResolverOptions{
			sharedResolverOptions: sharedResolverOptions{
				IOStreams:         iosFile,
				CliParams:         cliScoped,
				File:              paramSolPath,
				OnUnknownResolver: "ignore",
				TestName:          "file-ref-param",
				KvxOutputFlags:    flags.KvxOutputFlags{Output: "test"},
				ResolverTimeout:   10 * time.Second,
				PhaseTimeout:      30 * time.Second,
				registry:          actionScopedTestRegistry(),
			},
			Names:       []string{"apiKey"},
			DynamicArgs: []string{"@" + secretFile},
		}
		require.NoError(t, optsFile.Run(writer.WithWriter(argCtx, writer.New(iosFile, cliScoped))))
		assert.NotContains(t, fileOut.String(), "cli-tracked-secret-999")
		assert.Contains(t, fileOut.String(), redact.RedactedPlaceholder)
		fileSnap, fileSnapErr := os.ReadFile(filepath.Join(paramSolDir, "testdata", "file-ref-param.json"))
		require.NoError(t, fileSnapErr)
		assert.NotContains(t, string(fileSnap), "cli-tracked-secret-999")

		// 8. -o test rejects stdin parameter references (@- and key=@-) in both positional DynamicArgs and -r ResolverParams
		stdinDir := t.TempDir()
		stdinSolPath := filepath.Join(stdinDir, "solution.yaml")
		require.NoError(t, os.WriteFile(stdinSolPath, []byte(paramSolYAML), 0o600))

		for _, tc := range []struct {
			name        string
			dynamicArgs []string
			flagParams  []string
			stdinBody   string
		}{
			{name: "positional @-", dynamicArgs: []string{"@-"}, stdinBody: "apiKey: from-stdin\n"},
			{name: "positional key=@-", dynamicArgs: []string{"apiKey=@-"}, stdinBody: "from-stdin"},
			{name: "-r @-", flagParams: []string{"@-"}, stdinBody: "apiKey: from-stdin\n"},
			{name: "-r key=@-", flagParams: []string{"apiKey=@-"}, stdinBody: "from-stdin"},
		} {
			var stdinOut, stdinErr bytes.Buffer
			iosStdin := &terminal.IOStreams{
				In:     io.NopCloser(bytes.NewBufferString(tc.stdinBody)),
				Out:    &stdinOut,
				ErrOut: &stdinErr,
			}
			optsStdin := &ResolverOptions{
				sharedResolverOptions: sharedResolverOptions{
					IOStreams:         iosStdin,
					CliParams:         cliScoped,
					File:              stdinSolPath,
					ResolverParams:    tc.flagParams,
					OnUnknownResolver: "ignore",
					KvxOutputFlags:    flags.KvxOutputFlags{Output: "test"},
					ResolverTimeout:   10 * time.Second,
					PhaseTimeout:      30 * time.Second,
					registry:          actionScopedTestRegistry(),
				},
				Names:       []string{"apiKey"},
				DynamicArgs: tc.dynamicArgs,
			}
			err := optsStdin.Run(writer.WithWriter(ctx, writer.New(iosStdin, cliScoped)))
			require.Error(t, err, "case=%s", tc.name)
			assert.Equal(t, exitcode.InvalidInput, exitcode.GetCode(err), "case=%s", tc.name)
			assert.Contains(t, err.Error(), "stdin parameter references", "case=%s", tc.name)
			assert.Empty(t, stdinOut.String(), "case=%s must not emit YAML on stdout", tc.name)
		}
		_, stdinStatErr := os.Stat(filepath.Join(stdinDir, "testdata"))
		assert.True(t, os.IsNotExist(stdinStatErr), "rejected stdin -o test runs must not create snapshot files")
	})
}

func TestScopePositionalResolverOutput_Helpers(t *testing.T) {
	t.Parallel()

	raw := map[string]any{
		"a":       "val-a",
		"b":       nil,
		"dep":     "val-dep",
		"skipped": "val-skipped",
	}

	assert.Equal(t, raw, scopePositionalResolverOutput(raw, nil, false))
	assert.Equal(t, raw, scopePositionalResolverOutput(raw, []string{"a"}, true))
	assert.Equal(t, map[string]any{"a": "val-a", "b": nil}, scopePositionalResolverOutput(raw, []string{"a", "b", "missing"}, false))

	assert.Nil(t, solutionWithVisibleTargets(nil, []string{"a"}))

	origInternal := &resolver.Resolver{Name: "helper", Internal: true, Sensitive: true}
	origPublic := &resolver.Resolver{Name: "pub", Internal: false}
	sol := &solution.Solution{}
	sol.Spec.Resolvers = map[string]*resolver.Resolver{
		"helper": origInternal,
		"pub":    origPublic,
	}

	// Non-internal target returns the original pointer untouched.
	assert.Same(t, sol, solutionWithVisibleTargets(sol, []string{"pub"}))

	// Internal target returns a shallow copy without mutating the original resolver struct.
	adjusted := solutionWithVisibleTargets(sol, []string{"helper"})
	require.NotSame(t, sol, adjusted)
	assert.True(t, origInternal.Internal)
	assert.False(t, adjusted.Spec.Resolvers["helper"].Internal)
	assert.True(t, adjusted.Spec.Resolvers["helper"].Sensitive)
}
