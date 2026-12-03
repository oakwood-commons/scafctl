// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package scafctl

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/state"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestExecute_SuccessAndEmbedderBinaryName(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(cfgPath, []byte("{}\n"), 0o600))

	ioStreams, outBuf, errBuf := terminal.NewTestIOStreams()
	opts := &RootOptions{
		BinaryName: "mycli",
		IOStreams:  ioStreams,
		ConfigPath: cfgPath,
	}

	// Pass args via PreRunHook? Cobra uses os.Args when SetArgs is not called,
	// so verify Execute works with Root() customization via PreRunHook or os.Args.
	origArgs := os.Args
	t.Cleanup(func() { os.Args = origArgs })
	os.Args = []string{"mycli", "version", "-o", "json"}

	code := Execute(context.Background(), opts)
	assert.Equal(t, exitcode.Success, code, "stderr: %s", errBuf.String())

	var parsed map[string]any
	require.NoError(t, json.Unmarshal(outBuf.Bytes(), &parsed))
}

func TestExecute_ContextCancellationReturnsInterruptedAndPropagatesThroughPersistentPreRun(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(cfgPath, []byte("{}\n"), 0o600))

	ioStreams, _, errBuf := terminal.NewTestIOStreams()
	ctx, cancel := context.WithCancel(context.Background())

	var sawCanceled atomic.Bool
	opts := &RootOptions{
		BinaryName: "mycli",
		IOStreams:  ioStreams,
		ConfigPath: cfgPath,
		PreRunHook: func(cmd *cobra.Command, _ []string) error {
			// Cancel the parent context and verify cmd.Context() observes it
			// rather than being reset to context.Background() in PersistentPreRun.
			cancel()
			<-cmd.Context().Done()
			sawCanceled.Store(true)
			cmd.RunE = func(c *cobra.Command, _ []string) error {
				return c.Context().Err()
			}
			return nil
		},
	}

	origArgs := os.Args
	t.Cleanup(func() { os.Args = origArgs })
	os.Args = []string{"mycli", "version"}

	code := Execute(ctx, opts)
	assert.True(t, sawCanceled.Load(), "subcommand context must inherit Execute context cancellation")
	assert.Equal(t, exitcode.Interrupted, code)
	assert.NotContains(t, errBuf.String(), "Error: context canceled")
}

func TestExecute_ContextCancellationReturnsInterruptedWhenCommandReturnsNil(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(cfgPath, []byte("{}\n"), 0o600))

	ioStreams, _, _ := terminal.NewTestIOStreams()
	ctx, cancel := context.WithCancel(context.Background())

	opts := &RootOptions{
		BinaryName: "mycli",
		IOStreams:  ioStreams,
		ConfigPath: cfgPath,
		PreRunHook: func(cmd *cobra.Command, _ []string) error {
			cmd.RunE = func(c *cobra.Command, _ []string) error {
				cancel()
				<-c.Context().Done()
				// Watch-style commands catch context cancellation and return nil.
				return nil
			}
			return nil
		},
	}

	origArgs := os.Args
	t.Cleanup(func() { os.Args = origArgs })
	os.Args = []string{"mycli", "version"}

	code := Execute(ctx, opts)
	assert.Equal(t, exitcode.Interrupted, code)
}

func TestRoot_OutputOnlyEmbedderIOStreamsFailsClosedOnStateClearWithoutYes(t *testing.T) {
	t.Parallel()

	tmpDir := t.TempDir()
	cfgPath := filepath.Join(tmpDir, "config.yaml")
	require.NoError(t, os.WriteFile(cfgPath, []byte("{}\n"), 0o600))
	statePath := filepath.Join(tmpDir, "state.json")
	sd := state.NewData()
	sd.Parameters["env"] = "prod"
	require.NoError(t, state.SaveToFile(statePath, "", sd))

	var outBuf, errBuf bytes.Buffer
	cmd, cleanup := Root(&RootOptions{
		BinaryName: "mycli",
		ConfigPath: cfgPath,
		IOStreams:  &terminal.IOStreams{Out: &outBuf, ErrOut: &errBuf},
	})
	defer cleanup()

	cmd.SetArgs([]string{"state", "clear", "-f", statePath})
	err := cmd.Execute()
	require.Error(t, err, "output-only embedder IOStreams via Root must fail closed without --yes")
	assert.Contains(t, errBuf.String(), "pass --yes (-y) to confirm")
}

func TestExecute_UnhandledCobraErrorWritesToErrOut(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(cfgPath, []byte("{}\n"), 0o600))

	ioStreams, outBuf, errBuf := terminal.NewTestIOStreams()
	origArgs := os.Args
	t.Cleanup(func() { os.Args = origArgs })
	os.Args = []string{"scafctl", "nonexistent-subcommand-xyz"}

	code := Execute(context.Background(), &RootOptions{
		IOStreams:  ioStreams,
		ConfigPath: cfgPath,
	})
	assert.Equal(t, exitcode.GeneralError, code)
	assert.Empty(t, outBuf.String())
	assert.Contains(t, errBuf.String(), "Error:")
}

func TestRoot_StructuredOutputRoutesHumanAndWarningsToStderr(t *testing.T) {
	// Config with an invalid auth profile name triggers a startup warning in
	// PersistentPreRun; PreRunHook also emits w.Info and w.Warning.
	cfgPath := filepath.Join(t.TempDir(), "config.yaml")
	cfgYAML := "auth:\n  entra:\n    profiles:\n      bad/profile:\n        clientId: test\n"
	require.NoError(t, os.WriteFile(cfgPath, []byte(cfgYAML), 0o600))

	ioStreams, outBuf, errBuf := terminal.NewTestIOStreams()
	cmd, cleanup := Root(&RootOptions{
		IOStreams:  ioStreams,
		ConfigPath: cfgPath,
		PreRunHook: func(c *cobra.Command, _ []string) error {
			w := writer.FromContext(c.Context())
			require.NotNil(t, w)
			w.Info("human status note")
			w.Warning("diagnostic warning")
			return nil
		},
	})
	defer cleanup()

	cmd.SetArgs([]string{"version", "-o", "json"})
	require.NoError(t, cmd.Execute())

	var parsed map[string]any
	require.NoError(t, json.Unmarshal(outBuf.Bytes(), &parsed), "stdout must remain pure JSON: %q", outBuf.String())
	assert.Contains(t, errBuf.String(), "human status note")
	assert.Contains(t, errBuf.String(), "diagnostic warning")
}

func TestExecute_NilContextAndTypedExitErrorPrecedence(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(cfgPath, []byte("{}\n"), 0o600))

	ioStreams, _, errBuf := terminal.NewTestIOStreams()
	origArgs := os.Args
	t.Cleanup(func() { os.Args = origArgs })
	os.Args = []string{"scafctl", "version"}

	opts := &RootOptions{
		IOStreams:  ioStreams,
		ConfigPath: cfgPath,
		PreRunHook: func(cmd *cobra.Command, _ []string) error {
			cmd.RunE = func(_ *cobra.Command, _ []string) error {
				// Even if the underlying error wraps context.Canceled, an explicit
				// ExitError code must win when sigCtx itself was not canceled.
				return exitcode.WithCode(context.Canceled, exitcode.InvalidInput)
			}
			return nil
		},
	}

	//nolint:staticcheck // SA1012: intentionally exercising Execute's nil-context defensive guard
	code := Execute(nil, opts)
	assert.Equal(t, exitcode.InvalidInput, code)
	assert.NotContains(t, errBuf.String(), "Error:", "typed ExitError must not print a duplicate Error: line")
}

func TestShouldRouteHumanToStderr(t *testing.T) {
	t.Parallel()

	assert.False(t, shouldRouteHumanToStderr(nil))

	noOutCmd := &cobra.Command{Use: "noop"}
	assert.False(t, shouldRouteHumanToStderr(noOutCmd))

	newCmd := func(outputVal, outputFileVal string, snapshot bool) *cobra.Command {
		c := &cobra.Command{Use: "sample"}
		c.Flags().String("output", outputVal, "")
		c.Flags().String("output-file", outputFileVal, "")
		c.Flags().Bool("snapshot", snapshot, "")
		return c
	}

	for _, machineFmt := range []string{"json", "JSON", "yaml", "csv", "toml", "quiet", "test", "mermaid", "raw"} {
		assert.True(t, shouldRouteHumanToStderr(newCmd(machineFmt, "", false)), "format %q should route human output to stderr", machineFmt)
	}
	for _, humanFmt := range []string{"", "auto", "table", "list", "tree", "text"} {
		assert.False(t, shouldRouteHumanToStderr(newCmd(humanFmt, "", false)), "format %q should keep human output on stdout", humanFmt)
	}
	assert.False(t, shouldRouteHumanToStderr(newCmd("json", "/tmp/out.json", false)), "--output-file keeps stdout free for human confirmation")
	assert.False(t, shouldRouteHumanToStderr(newCmd("json", "", true)), "--snapshot keeps stdout free for human confirmation")
}
