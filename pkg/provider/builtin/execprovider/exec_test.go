// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package execprovider

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	scafconfig "github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/redact"
	"github.com/oakwood-commons/scafctl/pkg/runmode"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/shellexec"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNewExecProviderDescriptor(t *testing.T) {
	t.Parallel()

	p := New()
	d := p.Descriptor()
	require.NotNil(t, d)
	assert.Equal(t, ProviderName, d.Name)
	assert.Equal(t, "Exec Provider", d.DisplayName)
	assert.Equal(t, "v1", d.APIVersion)
	assert.Equal(t, "3.0.0", d.Version.String())
	assert.Contains(t, d.Description, "Fallback provider")
	assert.Contains(t, d.Description, "disabled by default on the API server")
	assert.NotNil(t, d.Schema)
	assert.Contains(t, d.Capabilities, provider.CapabilityAction)
	assert.Contains(t, d.Capabilities, provider.CapabilityFrom)
	assert.Contains(t, d.Capabilities, provider.CapabilityTransform)
	assert.Contains(t, d.Schema.Required, "command")
	assert.NotEmpty(t, d.Examples)
	assert.NotNil(t, d.OutputSchemas[provider.CapabilityAction])

	failOnErrorProp := d.Schema.Properties["failOnError"]
	require.NotNil(t, failOnErrorProp)
	assert.Equal(t, json.RawMessage("true"), failOnErrorProp.Default)

	passthroughProp := d.Schema.Properties["passthrough"]
	require.NotNil(t, passthroughProp)
	assert.Empty(t, passthroughProp.Default)
	assert.Contains(t, passthroughProp.Description, "action")
}

func TestExecute_SimpleAndCoreCommands(t *testing.T) {
	t.Parallel()

	p := New()
	ctx := context.Background()

	t.Run("simple command with args", func(t *testing.T) {
		t.Parallel()
		output, err := p.Execute(ctx, map[string]any{
			"command": "echo",
			"args":    []any{"hello", "world"},
		})
		require.NoError(t, err)
		data := output.Data.(map[string]any)
		assert.Equal(t, "hello world\n", data["stdout"])
		assert.Equal(t, "", data["stderr"])
		assert.Equal(t, 0, data["exitCode"])
		assert.Equal(t, true, data["success"])
		assert.Equal(t, "echo 'hello' 'world'", data["command"])
		assert.NotEmpty(t, data["shell"])
	})

	t.Run("args with string slice", func(t *testing.T) {
		t.Parallel()
		output, err := p.Execute(ctx, map[string]any{
			"command": "echo",
			"args":    []string{"hello", "world"},
		})
		require.NoError(t, err)
		assert.Equal(t, "hello world\n", output.Data.(map[string]any)["stdout"])
	})

	t.Run("pwd with no args", func(t *testing.T) {
		t.Parallel()
		output, err := p.Execute(ctx, map[string]any{"command": "pwd"})
		require.NoError(t, err)
		data := output.Data.(map[string]any)
		assert.NotEmpty(t, data["stdout"])
		assert.Equal(t, 0, data["exitCode"])
		assert.Equal(t, true, data["success"])
	})

	t.Run("stdin", func(t *testing.T) {
		t.Parallel()
		output, err := p.Execute(ctx, map[string]any{
			"command": "cat",
			"stdin":   "test input",
		})
		require.NoError(t, err)
		assert.Equal(t, "test input", output.Data.(map[string]any)["stdout"])
	})

	t.Run("workingDir", func(t *testing.T) {
		t.Parallel()
		tmpDir := t.TempDir()
		output, err := p.Execute(ctx, map[string]any{
			"command":    "pwd",
			"workingDir": tmpDir,
		})
		require.NoError(t, err)
		assert.Contains(t, output.Data.(map[string]any)["stdout"], filepath.Base(tmpDir))
	})

	t.Run("stderr output", func(t *testing.T) {
		t.Parallel()
		output, err := p.Execute(ctx, map[string]any{
			"command": "echo error message >&2",
		})
		require.NoError(t, err)
		data := output.Data.(map[string]any)
		assert.Equal(t, "error message\n", data["stderr"])
		assert.Equal(t, "", data["stdout"])
	})

	t.Run("shell auto and sh", func(t *testing.T) {
		t.Parallel()
		for _, sh := range []string{"auto", "sh"} {
			output, err := p.Execute(ctx, map[string]any{
				"command": "echo hello",
				"shell":   sh,
			})
			require.NoError(t, err)
			data := output.Data.(map[string]any)
			assert.Equal(t, "hello\n", data["stdout"])
			assert.Equal(t, sh, data["shell"])
		}
	})

	t.Run("pipeline command substitution and conditionals", func(t *testing.T) {
		t.Parallel()
		outPipe, err := p.Execute(ctx, map[string]any{
			"command": "echo 'hello world' | tr a-z A-Z",
		})
		require.NoError(t, err)
		assert.Equal(t, "HELLO WORLD\n", outPipe.Data.(map[string]any)["stdout"])

		outSub, err := p.Execute(ctx, map[string]any{
			"command": "echo $(echo nested)",
		})
		require.NoError(t, err)
		assert.Equal(t, "nested\n", outSub.Data.(map[string]any)["stdout"])

		outCond, err := p.Execute(ctx, map[string]any{
			"command": "if true; then echo yes; else echo no; fi",
		})
		require.NoError(t, err)
		assert.Equal(t, "yes\n", outCond.Data.(map[string]any)["stdout"])
	})
}

func TestExecute_ValidationAndErrors(t *testing.T) {
	t.Parallel()

	p := New()
	ctx := context.Background()

	_, err := p.Execute(ctx, "not-a-map")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "expected map[string]any")

	_, err = p.Execute(ctx, map[string]any{})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "command is required")

	_, err = p.Execute(ctx, map[string]any{"command": ""})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "command is required")

	_, err = p.Execute(ctx, map[string]any{"command": "echo hello", "shell": "zsh"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "unsupported shell type")

	_, err = p.Execute(ctx, map[string]any{"command": "echo hello", "shell": true})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "shell must be a string")

	_, err = p.Execute(ctx, map[string]any{"command": "echo", "args": "not an array"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "args must be an array")

	_, err = p.Execute(ctx, map[string]any{"command": "echo", "env": "not an object"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "env must be an object")

	_, err = p.Execute(ctx, map[string]any{"command": "echo", "timeout": "not a number"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "timeout must be an integer")

	outExit, err := p.Execute(ctx, map[string]any{"command": "exit 42"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "command exited with code 42")
	require.NotNil(t, outExit)
	assert.Equal(t, 42, outExit.Data.(map[string]any)["exitCode"])

	outNotFound, err := p.Execute(ctx, map[string]any{"command": "nonexistentcommand12345"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "command exited with code 127")
	require.NotNil(t, outNotFound)
	assert.Equal(t, 127, outNotFound.Data.(map[string]any)["exitCode"])
}

func TestExecute_TimeoutAndCancellation(t *testing.T) {
	t.Parallel()

	p := New()

	t.Run("timeout fails even when failOnError is false and wraps DeadlineExceeded", func(t *testing.T) {
		t.Parallel()
		for _, failOnErr := range []bool{true, false} {
			_, err := p.Execute(context.Background(), map[string]any{
				"command":     "for i in 1 2 3 4 5 6 7 8 9 10; do echo $i; sleep 1; done",
				"timeout":     1,
				"failOnError": failOnErr,
			})
			require.Error(t, err)
			assert.ErrorIs(t, err, context.DeadlineExceeded)
		}
	})

	t.Run("context cancellation fails even when failOnError is false and wraps Canceled", func(t *testing.T) {
		t.Parallel()
		for _, failOnErr := range []bool{true, false} {
			ctx, cancel := context.WithCancel(context.Background())
			cancel()

			_, err := p.Execute(ctx, map[string]any{
				"command":     "sleep 10",
				"failOnError": failOnErr,
			})
			require.Error(t, err)
			assert.ErrorIs(t, err, context.Canceled)
		}
	})
}

func TestExecute_EnvAndNoColor(t *testing.T) {
	t.Parallel()

	p := New()
	ctx := context.Background()

	outDefault, err := p.Execute(ctx, map[string]any{
		"command": "echo NO_COLOR=$NO_COLOR TERM=$TERM",
	})
	require.NoError(t, err)
	assert.Contains(t, outDefault.Data.(map[string]any)["stdout"], "NO_COLOR=1")
	assert.Contains(t, outDefault.Data.(map[string]any)["stdout"], "TERM=dumb")

	outUser, err := p.Execute(ctx, map[string]any{
		"command": "echo NO_COLOR=$NO_COLOR TERM=$TERM MY_VAR=$MY_VAR",
		"env": map[string]any{
			"MY_VAR": "hello",
		},
	})
	require.NoError(t, err)
	assert.Contains(t, outUser.Data.(map[string]any)["stdout"], "NO_COLOR=1")
	assert.Contains(t, outUser.Data.(map[string]any)["stdout"], "TERM=dumb")
	assert.Contains(t, outUser.Data.(map[string]any)["stdout"], "MY_VAR=hello")

	outOverride, err := p.Execute(ctx, map[string]any{
		"command": "echo NO_COLOR=$NO_COLOR",
		"env": map[string]any{
			"NO_COLOR": "",
		},
	})
	require.NoError(t, err)
	assert.NotContains(t, outOverride.Data.(map[string]any)["stdout"], "NO_COLOR=1")
}

func TestExecute_DryRunAndWhatIf(t *testing.T) {
	t.Parallel()

	p := New()
	ctx := provider.WithDryRun(context.Background(), true)

	out, err := p.Execute(ctx, map[string]any{
		"command":    "pwd",
		"args":       []any{"arg1"},
		"workingDir": "/work",
	})
	require.NoError(t, err)
	data := out.Data.(map[string]any)
	assert.Equal(t, true, data["_dryRun"])
	assert.Contains(t, data["_message"], "Would execute via auto shell: pwd 'arg1'")
	assert.Contains(t, data["_message"], "in directory: /work")

	t.Run("raw true dry-run in from mode returns empty string Data and metadata", func(t *testing.T) {
		t.Parallel()
		dryFromCtx := provider.WithExecutionMode(ctx, provider.CapabilityFrom)
		rawOut, err := p.Execute(dryFromCtx, map[string]any{
			"command": "echo",
			"args":    []string{"hi"},
			"raw":     true,
		})
		require.NoError(t, err)
		assert.Equal(t, "", rawOut.Data)
		assert.Equal(t, true, rawOut.Metadata["_dryRun"])
		assert.Contains(t, rawOut.Metadata["_message"], "echo 'hi'")
	})

	whatIfFn := p.Descriptor().WhatIf
	require.NotNil(t, whatIfFn)
	desc, err := whatIfFn(context.Background(), map[string]any{
		"command":     "echo",
		"args":        []any{"hello"},
		"shell":       "bash",
		"workingDir":  "/work",
		"failOnError": false,
	})
	require.NoError(t, err)
	assert.Contains(t, desc, "Would execute via bash shell: echo 'hello'")
	assert.Contains(t, desc, "in directory: /work")
	assert.Contains(t, desc, "will NOT fail on non-zero exit code")

	descNonMap, err := whatIfFn(context.Background(), "not-a-map")
	require.NoError(t, err)
	assert.Empty(t, descNonMap)
}

func TestExecute_RawAndFailOnError(t *testing.T) {
	t.Parallel()

	p := New()

	t.Run("raw true in from mode returns trimmed stdout string", func(t *testing.T) {
		t.Parallel()
		ctx := provider.WithExecutionMode(context.Background(), provider.CapabilityFrom)
		out, err := p.Execute(ctx, map[string]any{
			"command": "echo",
			"args":    []any{"hello"},
			"raw":     true,
		})
		require.NoError(t, err)
		str, ok := out.Data.(string)
		require.True(t, ok)
		assert.Equal(t, "hello", str)
	})

	t.Run("raw true with failOnError false rejected in from and transform modes", func(t *testing.T) {
		t.Parallel()
		for _, mode := range []provider.Capability{provider.CapabilityFrom, provider.CapabilityTransform} {
			executed := false
			ctx := shellexec.WithRunFunc(
				provider.WithExecutionMode(context.Background(), mode),
				func(_ context.Context, _ *shellexec.RunOptions) (*shellexec.RunResult, error) {
					executed = true
					return &shellexec.RunResult{ExitCode: 0, Shell: shellexec.ShellAuto}, nil
				},
			)
			_, err := p.Execute(ctx, map[string]any{
				"command":     "echo hello",
				"raw":         true,
				"failOnError": false,
			})
			require.Error(t, err)
			assert.Contains(t, err.Error(), "raw: true cannot be combined with failOnError: false")
			assert.False(t, executed)
		}
	})

	t.Run("failOnError default true returns output and exitcode.ExitError", func(t *testing.T) {
		t.Parallel()
		ctx := provider.WithExecutionMode(context.Background(), provider.CapabilityFrom)
		out, err := p.Execute(ctx, map[string]any{
			"command": "echo fail-msg >&2; exit 3",
			"raw":     true,
		})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "command exited with code 3")
		assert.Contains(t, err.Error(), "fail-msg")
		require.NotNil(t, out)
		assert.Equal(t, 3, out.Metadata["exitCode"])
	})

	t.Run("failOnError false allows non-zero exit", func(t *testing.T) {
		t.Parallel()
		ctx := provider.WithExecutionMode(context.Background(), provider.CapabilityAction)
		out, err := p.Execute(ctx, map[string]any{
			"command":     "echo partial-out; exit 5",
			"failOnError": false,
		})
		require.NoError(t, err)
		data := out.Data.(map[string]any)
		assert.Equal(t, "partial-out\n", data["stdout"])
		assert.Equal(t, 5, data["exitCode"])
		assert.Equal(t, false, data["success"])
	})
}

func TestExecute_StreamingEchoAndFallbackStreams(t *testing.T) {
	t.Parallel()

	p := New()

	t.Run("echo writes sorted user env and command to ErrOut without polluting stderr data", func(t *testing.T) {
		t.Parallel()
		var termErr bytes.Buffer
		ctx := provider.WithIOStreams(context.Background(), &provider.IOStreams{ErrOut: &termErr})
		out, err := p.Execute(ctx, map[string]any{
			"command": "echo $MY_VAR",
			"echo":    true,
			"env":     map[string]any{"MY_VAR": "world"},
		})
		require.NoError(t, err)
		assert.Contains(t, termErr.String(), "> MY_VAR=world echo $MY_VAR\n")
		assert.NotContains(t, termErr.String(), "NO_COLOR")
		data := out.Data.(map[string]any)
		assert.Empty(t, data["stderr"])
		assert.Equal(t, "world\n", data["stdout"])
	})

	t.Run("action mode streams to live IOStreams and respects passthrough false", func(t *testing.T) {
		t.Parallel()
		var streamOut bytes.Buffer
		ctx := provider.WithExecutionMode(
			provider.WithIOStreams(context.Background(), &provider.IOStreams{Out: &streamOut}),
			provider.CapabilityAction,
		)

		out, err := p.Execute(ctx, map[string]any{"command": "echo multi-writer"})
		require.NoError(t, err)
		assert.True(t, out.Streamed)
		assert.Equal(t, "multi-writer\n", streamOut.String())
		assert.Equal(t, "multi-writer\n", out.Data.(map[string]any)["stdout"])

		streamOut.Reset()
		outBufOnly, err := p.Execute(ctx, map[string]any{
			"command":     "echo buffered-only",
			"passthrough": false,
		})
		require.NoError(t, err)
		assert.False(t, outBufOnly.Streamed)
		assert.Empty(t, streamOut.String())
		assert.Equal(t, "buffered-only\n", outBufOnly.Data.(map[string]any)["stdout"])
	})

	t.Run("synthesized fallback IOStreams do not trigger live streaming without explicit passthrough", func(t *testing.T) {
		t.Parallel()
		var fbOut, fbErr bytes.Buffer
		tracker := redact.NewTracker()
		tracker.Track("super-secret-value-1234")
		baseCtx := provider.WithFallbackWriters(context.Background(), &fbOut, &fbErr)
		execCtx, flush := provider.WrapDirectiveAlignedRedactingIOStreams(baseCtx, tracker, nil)
		defer flush()
		require.True(t, provider.IsFallbackIOStreams(execCtx))
		execCtx = provider.WithExecutionMode(execCtx, provider.CapabilityAction)

		out, err := p.Execute(execCtx, map[string]any{
			"command": "echo structured-only",
		})
		require.NoError(t, err)
		assert.False(t, out.Streamed, "fallback IOStreams alone must not cause live streaming")
		assert.Empty(t, fbOut.String())
		assert.Empty(t, fbErr.String())
	})

	t.Run("non-live, fallback, quiet, and nil IOStreams suppress passthrough and echo writes", func(t *testing.T) {
		t.Parallel()
		var fbOut, fbErr bytes.Buffer
		fallbackCtx := provider.WithFallbackWriters(context.Background(), &fbOut, &fbErr)
		fallbackCtx, flush := provider.WrapDirectiveAlignedRedactingIOStreams(fallbackCtx, nil, nil)
		defer flush()

		out, err := p.Execute(fallbackCtx, map[string]any{
			"command":     "echo out-msg; echo err-msg >&2",
			"passthrough": true,
			"echo":        true,
		})
		require.NoError(t, err)
		assert.False(t, out.Streamed)
		assert.Empty(t, fbOut.String())
		assert.Empty(t, fbErr.String())

		var quietOut, quietErr bytes.Buffer
		quietCtx := settings.IntoContext(
			provider.WithIOStreams(context.Background(), &provider.IOStreams{Out: &quietOut, ErrOut: &quietErr}),
			&settings.Run{IsQuiet: true},
		)
		outQuiet, err := p.Execute(quietCtx, map[string]any{
			"command":     "echo quiet-msg; echo quiet-err >&2",
			"passthrough": true,
			"echo":        true,
		})
		require.NoError(t, err)
		assert.False(t, outQuiet.Streamed)
		assert.Empty(t, quietOut.String())
		assert.Empty(t, quietErr.String())
	})

	t.Run("direct Execute redacts live IOStreams and echo output", func(t *testing.T) {
		t.Parallel()
		secret := "live-secret-token-4242"
		tracker := redact.NewTracker()
		tracker.Track(secret)
		var outBuf, errBuf bytes.Buffer
		ctx := redact.WithTracker(
			provider.WithExecutionMode(
				provider.WithIOStreams(context.Background(), &provider.IOStreams{Out: &outBuf, ErrOut: &errBuf}),
				provider.CapabilityAction,
			),
			tracker,
		)
		out, err := p.Execute(ctx, map[string]any{
			"command": "echo out-" + secret + "; echo err-" + secret + " >&2",
			"echo":    true,
			"env":     map[string]any{"MY_SECRET": secret},
		})
		require.NoError(t, err)
		assert.True(t, out.Streamed)
		assert.NotContains(t, outBuf.String(), secret)
		assert.Contains(t, outBuf.String(), "[REDACTED")
		assert.NotContains(t, errBuf.String(), secret)
		assert.Contains(t, errBuf.String(), "[REDACTED")
	})

	t.Run("ExecuteStream streams and redacts secrets when tracker present", func(t *testing.T) {
		t.Parallel()
		tracker := redact.NewTracker()
		secret := "secret-token-value-9999"
		tracker.Track(secret)
		ctx := redact.WithTracker(
			provider.WithExecutionMode(context.Background(), provider.CapabilityAction),
			tracker,
		)

		var outBuf, errBuf bytes.Buffer
		out, err := p.ExecuteStream(ctx, map[string]any{
			"command": "echo hello-" + secret + "; echo err-" + secret + " >&2",
		}, &outBuf, &errBuf)
		require.NoError(t, err)
		assert.True(t, out.Streamed)
		assert.NotContains(t, outBuf.String(), secret)
		assert.Contains(t, outBuf.String(), "[REDACTED")
		assert.NotContains(t, errBuf.String(), secret)
		assert.Contains(t, errBuf.String(), "[REDACTED")
	})

	t.Run("ExecuteStream buffered in from mode", func(t *testing.T) {
		t.Parallel()
		ctx := provider.WithExecutionMode(context.Background(), provider.CapabilityFrom)
		var outBuf, errBuf bytes.Buffer
		out, err := p.ExecuteStream(ctx, map[string]any{
			"command": "echo buffered-out; echo buffered-err >&2",
		}, &outBuf, &errBuf)
		require.NoError(t, err)
		assert.False(t, out.Streamed)
		assert.Empty(t, outBuf.String())
		assert.Empty(t, errBuf.String())
		assert.Equal(t, "buffered-out\n", out.Data.(map[string]any)["stdout"])
		assert.Equal(t, "buffered-err\n", out.Data.(map[string]any)["stderr"])
	})
}

func TestExecute_APISandboxConfinementAndEnv(t *testing.T) {
	t.Parallel()

	t.Run("API mode defaults empty workingDir to staged sandbox root and blocks escapes", func(t *testing.T) {
		t.Parallel()
		sandboxDir := t.TempDir()
		subDir := filepath.Join(sandboxDir, "sub")
		require.NoError(t, os.MkdirAll(subDir, 0o755))

		outsideDir := t.TempDir()
		symlinkEscape := filepath.Join(sandboxDir, "escape-link")
		require.NoError(t, os.Symlink(outsideDir, symlinkEscape))

		ctx := runmode.WithMode(context.Background(), runmode.API)
		ctx = provider.WithSolutionDirectory(ctx, sandboxDir)

		p := New()

		// Empty workingDir defaults to staged sandbox directory.
		outDefault, err := p.Execute(ctx, map[string]any{"command": "pwd"})
		require.NoError(t, err)
		assert.Contains(t, outDefault.Data.(map[string]any)["stdout"], filepath.Base(sandboxDir))

		// Relative subdir inside sandbox works.
		outSub, err := p.Execute(ctx, map[string]any{
			"command":    "pwd",
			"workingDir": "sub",
		})
		require.NoError(t, err)
		assert.Contains(t, outSub.Data.(map[string]any)["stdout"], filepath.Base(subDir))

		// Escaping paths (relative traversal, host absolute path, escaping symlink) fail in both live and dry-run modes.
		for _, escapeDir := range []string{"../outside", outsideDir, "escape-link"} {
			_, liveErr := p.Execute(ctx, map[string]any{"command": "pwd", "workingDir": escapeDir})
			require.Error(t, liveErr, "live mode should reject escaping workingDir %q", escapeDir)
			assert.Contains(t, liveErr.Error(), "escapes")

			dryCtx := provider.WithDryRun(ctx, true)
			_, dryErr := p.Execute(dryCtx, map[string]any{"command": "pwd", "workingDir": escapeDir})
			require.Error(t, dryErr, "dry-run should reject escaping workingDir %q", escapeDir)
			assert.Contains(t, dryErr.Error(), "escapes")
		}
	})

	t.Run("API mode strips secret host env vars unless explicitly allowed by APISandboxConfig", func(t *testing.T) {
		t.Parallel()
		sandboxDir := t.TempDir()
		ops := &MockExecOps{
			Env: []string{
				"PATH=/usr/bin",
				"HOME=/home/user",
				"AWS_SECRET_ACCESS_KEY=top-secret-aws",
				"ALLOWED_CUSTOM_VAR=permitted-value",
			},
		}

		p := New(WithOps(ops))
		cfg := &scafconfig.Config{}
		cfg.APIServer.Sandbox.AllowedEnvPrefixes = []string{"ALLOWED_CUSTOM_"}

		var capturedEnv []string
		ops.RunFn = func(_ context.Context, runOpts *shellexec.RunOptions) (*shellexec.RunResult, error) {
			capturedEnv = append([]string(nil), runOpts.Env...)
			return &shellexec.RunResult{ExitCode: 0, Shell: shellexec.ShellAuto}, nil
		}

		ctx := runmode.WithMode(context.Background(), runmode.API)
		ctx = provider.WithSolutionDirectory(ctx, sandboxDir)
		ctx = scafconfig.WithConfig(ctx, cfg)

		_, err := p.Execute(ctx, map[string]any{"command": "env"})
		require.NoError(t, err)

		joined := strings.Join(capturedEnv, "\n")
		assert.Contains(t, joined, "PATH=/usr/bin")
		assert.Contains(t, joined, "HOME=/home/user")
		assert.Contains(t, joined, "ALLOWED_CUSTOM_VAR=permitted-value")
		assert.NotContains(t, joined, "AWS_SECRET_ACCESS_KEY")
		assert.NotContains(t, joined, "top-secret-aws")
	})

	t.Run("shellexec WithRunFunc hook works directly with DefaultExecOps", func(t *testing.T) {
		t.Parallel()
		called := false
		ctx := shellexec.WithRunFunc(context.Background(), func(_ context.Context, opts *shellexec.RunOptions) (*shellexec.RunResult, error) {
			called = true
			assert.Equal(t, "hooked", opts.Command)
			_, _ = io.WriteString(opts.Stdout, "mocked output\n")
			return &shellexec.RunResult{ExitCode: 0, Shell: shellexec.ShellAuto}, nil
		})
		p := New()
		out, err := p.Execute(ctx, map[string]any{"command": "hooked"})
		require.NoError(t, err)
		assert.True(t, called)
		assert.Equal(t, "mocked output\n", out.Data.(map[string]any)["stdout"])
	})
}

func TestParallelSubshellJobs_NoDataRace(t *testing.T) {
	t.Parallel()

	p := New()
	const parallelPrintfCmd = `printf 'one\n' & printf 'two\n' & printf 'err-one\n' >&2 & printf 'err-two\n' >&2 & wait`
	wantStdout := []string{"one", "two"}
	wantStderr := []string{"err-one", "err-two"}

	splitLines := func(s string) []string {
		trimmed := strings.TrimSuffix(s, "\n")
		if trimmed == "" {
			return nil
		}
		return strings.Split(trimmed, "\n")
	}

	ctx := provider.WithExecutionMode(context.Background(), provider.CapabilityAction)
	for range 10 {
		var outBuf, errBuf bytes.Buffer
		out, err := p.ExecuteStream(ctx, map[string]any{
			"command": parallelPrintfCmd,
		}, &outBuf, &errBuf)
		require.NoError(t, err)
		require.NotNil(t, out)
		assert.True(t, out.Streamed)

		data := out.Data.(map[string]any)
		assert.ElementsMatch(t, wantStdout, splitLines(outBuf.String()))
		assert.ElementsMatch(t, wantStderr, splitLines(errBuf.String()))
		assert.ElementsMatch(t, wantStdout, splitLines(data["stdout"].(string)))
		assert.ElementsMatch(t, wantStderr, splitLines(data["stderr"].(string)))
	}
}

func TestCaptureWriter_ErrorsAndStopForward(t *testing.T) {
	t.Parallel()

	wantErr := errors.New("broken stream")
	cwErr := &captureWriter{forward: shortOrErrWriter{n: 2, err: wantErr}}
	n, err := cwErr.Write([]byte("hello"))
	require.ErrorIs(t, err, wantErr)
	assert.Equal(t, 2, n)
	assert.Equal(t, "hello", cwErr.String())

	cwShort := &captureWriter{forward: shortOrErrWriter{n: 2}}
	n, err = cwShort.Write([]byte("hello"))
	require.ErrorIs(t, err, io.ErrShortWrite)
	assert.Equal(t, 2, n)

	var live bytes.Buffer
	cw := &captureWriter{forward: &live}
	_, err = cw.Write([]byte("first\n"))
	require.NoError(t, err)
	cw.StopForward()
	n, err = cw.Write([]byte("second\n"))
	assert.Equal(t, 0, n)
	assert.ErrorIs(t, err, io.ErrClosedPipe)
	assert.Equal(t, "first\n", live.String())
	assert.Equal(t, "first\n", cw.String())
}

type shortOrErrWriter struct {
	n   int
	err error
}

func (w shortOrErrWriter) Write(_ []byte) (int, error) {
	return w.n, w.err
}

func TestHelpers_Coverage(t *testing.T) {
	t.Parallel()

	assert.Equal(t, "", formatStderrSuffix(""))
	assert.Equal(t, "", formatStderrSuffix("   "))
	assert.Equal(t, ": boom", formatStderrSuffix(" boom "))
	long := strings.Repeat("x", 600)
	suffixed := formatStderrSuffix(long)
	assert.True(t, strings.HasSuffix(suffixed, "..."))
	assert.LessOrEqual(t, len(suffixed), maxStderrInError+10)

	code, errStr := extractExitInfo(nil)
	assert.Equal(t, 0, code)
	assert.Equal(t, "", errStr)

	code, errStr = extractExitInfo(&provider.Output{Data: "raw", Metadata: map[string]any{"exitCode": 9, "stderr": "meta"}})
	assert.Equal(t, 9, code)
	assert.Equal(t, "meta", errStr)

	resolvedWDCwd, err := resolveExecWorkingDir(provider.WithWorkingDirectory(context.Background(), "/base"), map[string]any{"workingDir": "sub/dir"})
	require.NoError(t, err)
	assert.Equal(t, filepath.Clean("/base/sub/dir"), resolvedWDCwd)

	resolvedWDSol, err := resolveExecWorkingDir(provider.WithSolutionDirectory(context.Background(), "/sol"), map[string]any{"workingDir": "sub/dir"})
	require.NoError(t, err)
	assert.Equal(t, filepath.Clean("/sol/sub/dir"), resolvedWDSol)

	resolvedOmittedCwd, err := resolveExecWorkingDir(provider.WithWorkingDirectory(context.Background(), "/cwd-dir"), map[string]any{})
	require.NoError(t, err)
	assert.Equal(t, filepath.Clean("/cwd-dir"), resolvedOmittedCwd)

	resolvedOmittedSol, err := resolveExecWorkingDir(provider.WithSolutionDirectory(context.Background(), "/sol-dir"), map[string]any{})
	require.NoError(t, err)
	assert.Equal(t, filepath.Clean("/sol-dir"), resolvedOmittedSol)

	actionOutCtx := provider.WithExecutionMode(
		provider.WithOutputDirectory(
			provider.WithWorkingDirectory(context.Background(), "/cwd-dir"),
			"/action-out",
		),
		provider.CapabilityAction,
	)
	resolvedActionOut, err := resolveExecWorkingDir(actionOutCtx, map[string]any{})
	require.NoError(t, err)
	assert.Equal(t, "/action-out", resolvedActionOut)

	// parseTimeout accepts int, int64, json.Number, whole float64 and rejects invalid values.
	for _, valid := range []any{0, int64(30), json.Number("15"), float64(10)} {
		secs, tErr := parseTimeout(valid)
		require.NoError(t, tErr)
		assert.GreaterOrEqual(t, secs, 0)
	}
	for _, invalid := range []any{-1, int64(-5), 0.5, 4000, json.Number("bad"), "30"} {
		_, tErr := parseTimeout(invalid)
		require.Error(t, tErr)
	}

	// Non-string workingDir fails explicitly instead of silently ignoring.
	_, dirErr := resolveExecWorkingDir(context.Background(), map[string]any{"workingDir": 123})
	require.Error(t, dirErr)
	assert.Contains(t, dirErr.Error(), "workingDir must be a string")

	// failOnError wraps non-zero exit code with exitcode.ExitError.
	p := New()
	_, failErr := p.Execute(context.Background(), map[string]any{"command": "exit 7"})
	require.Error(t, failErr)
	var codeErr *exitcode.ExitError
	require.ErrorAs(t, failErr, &codeErr)
	assert.Equal(t, 7, codeErr.Code)
}

func TestExecute_RedactionEdgeCases(t *testing.T) {
	t.Parallel()

	t.Run("long stderr secret crossing 512-rune limit is redacted before truncation", func(t *testing.T) {
		t.Parallel()
		longSecret := "jwt-" + strings.Repeat("A", 550) + "-tail"
		tracker := redact.NewTracker()
		tracker.Track(longSecret)

		ops := &MockExecOps{
			RunFn: func(_ context.Context, opts *shellexec.RunOptions) (*shellexec.RunResult, error) {
				_, _ = io.WriteString(opts.Stderr, "prefix-"+longSecret+"-suffix\n")
				return &shellexec.RunResult{ExitCode: 2, Shell: shellexec.ShellAuto}, nil
			},
		}
		p := New(WithOps(ops))
		ctx := redact.WithTracker(context.Background(), tracker)

		_, err := p.Execute(ctx, map[string]any{"command": "fail-long-secret"})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "[REDACTED]")
		assert.NotContains(t, err.Error(), strings.Repeat("A", 32))
	})

	t.Run("secrets containing apostrophes or quotes are redacted before quoting in display outputs without mutating execution inputs", func(t *testing.T) {
		t.Parallel()
		argSecret := "example'credential"
		envSecret := `env"secret'value`
		tracker := redact.NewTracker()
		tracker.Track(argSecret)
		tracker.Track(envSecret)

		var capturedArgs []string
		var capturedEnv []string
		ops := &MockExecOps{
			RunFn: func(_ context.Context, opts *shellexec.RunOptions) (*shellexec.RunResult, error) {
				capturedArgs = append([]string(nil), opts.Args...)
				capturedEnv = append([]string(nil), opts.Env...)
				return &shellexec.RunResult{ExitCode: 0, Shell: shellexec.ShellAuto}, nil
			},
		}
		p := New(WithOps(ops))

		var errBuf bytes.Buffer
		ctx := redact.WithTracker(
			provider.WithIOStreams(context.Background(), &provider.IOStreams{ErrOut: &errBuf}),
			tracker,
		)
		inputs := map[string]any{
			"command": "echo",
			"args":    []string{argSecret},
			"env":     map[string]any{"MY_CRED": envSecret},
			"echo":    true,
		}

		out, err := p.Execute(ctx, inputs)
		require.NoError(t, err)
		assert.Equal(t, []string{argSecret}, capturedArgs)
		assert.Contains(t, capturedEnv, "MY_CRED="+envSecret)

		data := out.Data.(map[string]any)
		assert.Equal(t, "echo '[REDACTED]'", data["command"])
		assert.NotContains(t, data["command"], "example")
		assert.NotContains(t, data["command"], "credential")
		assert.NotContains(t, errBuf.String(), "example")
		assert.NotContains(t, errBuf.String(), "secret")
		assert.Contains(t, errBuf.String(), "MY_CRED=[REDACTED]")

		dryCtx := provider.WithDryRun(ctx, true)
		dryOut, err := p.Execute(dryCtx, inputs)
		require.NoError(t, err)
		dryData := dryOut.Data.(map[string]any)
		assert.Equal(t, "echo '[REDACTED]'", dryData["command"])
		assert.NotContains(t, dryData["_message"], "example")

		whatIfMsg, err := p.Descriptor().WhatIf(ctx, inputs)
		require.NoError(t, err)
		assert.Contains(t, whatIfMsg, "echo '[REDACTED]'")
		assert.NotContains(t, whatIfMsg, "example")
	})
}

func TestExecProvider_BackgroundShellJobDrained(t *testing.T) {
	t.Parallel()

	p := New()
	ctx := provider.WithExecutionMode(context.Background(), provider.CapabilityFrom)

	out, err := p.Execute(ctx, map[string]any{
		"command": "while true; do printf x; done & printf ok",
	})
	require.NoError(t, err)
	require.NotNil(t, out)

	data, ok := out.Data.(map[string]any)
	require.True(t, ok)
	assert.Equal(t, 0, data["exitCode"])
	assert.Equal(t, true, data["success"])
	assert.Contains(t, data["stdout"], "ok")
}
