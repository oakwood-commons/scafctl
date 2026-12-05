// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package run

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/oakwood-commons/scafctl/pkg/cmd/flags"
	"github.com/oakwood-commons/scafctl/pkg/logger"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const kvxRoutingSolutionYAML = `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: kvx-routing-sol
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
  workflow:
    actions:
      say:
        provider: message
        inputs:
          message:
            rslvr: greeting
`

func TestCommandProvider_RegistersWhereFlagAndFilters(t *testing.T) {
	t.Parallel()

	var stdout, stderr bytes.Buffer
	streams := &terminal.IOStreams{Out: &stdout, ErrOut: &stderr}
	cliParams := &settings.Run{BinaryName: "mycli", NoColor: true}

	cmd := CommandProvider(cliParams, streams, "mycli/run")
	whereFlag := cmd.Flags().Lookup("where")
	require.NotNil(t, whereFlag, "run provider must expose -w/--where")
	assert.Equal(t, "w", whereFlag.Shorthand)

	outputFlag := cmd.Flags().Lookup("output")
	require.NotNil(t, outputFlag)
	assert.Equal(t, "json", outputFlag.DefValue, "run provider must keep json as the default output format")

	ctx := logger.WithLogger(context.Background(), logger.Get(0))
	ctx = writer.WithWriter(ctx, writer.New(streams, cliParams))
	cmd.SetContext(ctx)
	cmd.SetArgs([]string{
		"static",
		"--input", `value=hello`,
		"-e", "_.data",
	})
	require.NoError(t, cmd.Execute())

	var got any
	require.NoError(t, json.Unmarshal(stdout.Bytes(), &got))
	assert.Equal(t, "hello", got)
}

func TestSharedResolverOptions_ShouldRedactSensitive_Interactive(t *testing.T) {
	t.Parallel()

	opts := &sharedResolverOptions{
		KvxOutputFlags: flags.KvxOutputFlags{
			Output:      "json",
			Interactive: true,
		},
	}
	assert.True(t, opts.shouldRedactSensitive(), "interactive TUI must redact sensitive values even when -o defaults to json")

	opts.ShowSensitive = true
	assert.False(t, opts.shouldRedactSensitive(), "--show-sensitive must override interactive redaction")
}

func TestSolutionOptions_KvxRoutingForActionsAndDryRun(t *testing.T) {
	t.Parallel()

	solPath := filepath.Join(t.TempDir(), "solution.yaml")
	require.NoError(t, os.WriteFile(solPath, []byte(kvxRoutingSolutionYAML), 0o600))

	t.Run("default run solution streams human output", func(t *testing.T) {
		t.Parallel()
		var stdout, stderr bytes.Buffer
		streams := &terminal.IOStreams{Out: &stdout, ErrOut: &stderr}
		cliParams := settings.NewCliParams()
		cliParams.ExitOnError = false

		cmd := CommandSolution(cliParams, streams, "scafctl/run")
		ctx := logger.WithLogger(context.Background(), logger.Get(0))
		ctx = writer.WithWriter(ctx, writer.New(streams, cliParams))
		cmd.SetContext(ctx)
		cmd.SetArgs([]string{"-f", solPath})

		require.NoError(t, cmd.Execute())
		assert.Contains(t, stdout.String(), "hello")
	})

	t.Run("expression flag routes action envelope through kvx", func(t *testing.T) {
		t.Parallel()
		var stdout, stderr bytes.Buffer
		streams := &terminal.IOStreams{Out: &stdout, ErrOut: &stderr}
		cliParams := settings.NewCliParams()
		cliParams.ExitOnError = false

		cmd := CommandSolution(cliParams, streams, "scafctl/run")
		ctx := logger.WithLogger(context.Background(), logger.Get(0))
		ctx = writer.WithWriter(ctx, writer.New(streams, cliParams))
		cmd.SetContext(ctx)
		cmd.SetArgs([]string{"-f", solPath, "-e", "_.status"})

		require.NoError(t, cmd.Execute())
		assert.Equal(t, "succeeded\n", stdout.String())
	})

	t.Run("json with expression evaluates CEL instead of dumping full envelope", func(t *testing.T) {
		t.Parallel()
		var stdout, stderr bytes.Buffer
		streams := &terminal.IOStreams{Out: &stdout, ErrOut: &stderr}
		cliParams := settings.NewCliParams()
		cliParams.ExitOnError = false

		cmd := CommandSolution(cliParams, streams, "scafctl/run")
		ctx := logger.WithLogger(context.Background(), logger.Get(0))
		ctx = writer.WithWriter(ctx, writer.New(streams, cliParams))
		cmd.SetContext(ctx)
		cmd.SetArgs([]string{"-f", solPath, "-o", "json", "-e", "_.status"})

		require.NoError(t, cmd.Execute())
		assert.Equal(t, "\"succeeded\"\n", stdout.String())
	})

	t.Run("interactive flag fails cleanly on non-TTY instead of falling back to human output", func(t *testing.T) {
		t.Parallel()
		var stdout, stderr bytes.Buffer
		streams := &terminal.IOStreams{Out: &stdout, ErrOut: &stderr}
		cliParams := settings.NewCliParams()
		cliParams.ExitOnError = false

		opts := &SolutionOptions{
			ActionTimeout: 30 * time.Second,
		}
		opts.IOStreams = streams
		opts.CliParams = cliParams
		opts.File = solPath
		opts.Interactive = true
		opts.ResolverTimeout = 30 * time.Second
		opts.PhaseTimeout = time.Minute

		ctx := logger.WithLogger(context.Background(), logger.Get(0))
		ctx = writer.WithWriter(ctx, writer.New(streams, cliParams))
		err := opts.Run(ctx)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "interactive mode requires a terminal")
	})

	t.Run("dry-run with expression routes report through kvx", func(t *testing.T) {
		t.Parallel()
		var stdout, stderr bytes.Buffer
		streams := &terminal.IOStreams{Out: &stdout, ErrOut: &stderr}
		cliParams := settings.NewCliParams()
		cliParams.ExitOnError = false

		cmd := CommandSolution(cliParams, streams, "scafctl/run")
		ctx := logger.WithLogger(context.Background(), logger.Get(0))
		ctx = writer.WithWriter(ctx, writer.New(streams, cliParams))
		cmd.SetContext(ctx)
		cmd.SetArgs([]string{"-f", solPath, "--dry-run", "-e", "_.solution"})

		require.NoError(t, cmd.Execute())
		assert.Equal(t, "kvx-routing-sol\n", stdout.String())
	})

	t.Run("dry-run interactive fails cleanly on non-TTY", func(t *testing.T) {
		t.Parallel()
		var stdout, stderr bytes.Buffer
		streams := &terminal.IOStreams{Out: &stdout, ErrOut: &stderr}
		cliParams := settings.NewCliParams()
		cliParams.ExitOnError = false

		cmd := CommandSolution(cliParams, streams, "scafctl/run")
		ctx := logger.WithLogger(context.Background(), logger.Get(0))
		ctx = writer.WithWriter(ctx, writer.New(streams, cliParams))
		cmd.SetContext(ctx)
		cmd.SetArgs([]string{"-f", solPath, "--dry-run", "-i"})

		err := cmd.Execute()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "interactive mode requires a terminal")
	})
}
