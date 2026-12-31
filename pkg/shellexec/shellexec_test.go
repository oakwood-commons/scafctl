// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package shellexec

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestShellType_IsValid(t *testing.T) {
	tests := []struct {
		shell ShellType
		valid bool
	}{
		{ShellAuto, true},
		{ShellSh, true},
		{ShellBash, true},
		{ShellPwsh, true},
		{ShellCmd, true},
		{"invalid", false},
		{"", false},
		{"zsh", false},
	}
	for _, tt := range tests {
		t.Run(string(tt.shell), func(t *testing.T) {
			assert.Equal(t, tt.valid, tt.shell.IsValid())
		})
	}
}

func TestValidShellTypes(t *testing.T) {
	types := ValidShellTypes()
	assert.Contains(t, types, "auto")
	assert.Contains(t, types, "sh")
	assert.Contains(t, types, "bash")
	assert.Contains(t, types, "pwsh")
	assert.Contains(t, types, "cmd")
}

func TestRun_EmbeddedShell_Echo(t *testing.T) {
	var stdout, stderr bytes.Buffer
	result, err := Run(context.Background(), &RunOptions{
		Command: "echo hello world",
		Shell:   ShellAuto,
		Stdout:  &stdout,
		Stderr:  &stderr,
	})
	require.NoError(t, err)
	assert.Equal(t, 0, result.ExitCode)
	assert.Equal(t, ShellAuto, result.Shell)
	assert.Equal(t, "hello world\n", stdout.String())
	assert.Equal(t, "", stderr.String())
}

func TestRun_EmbeddedShell_WithArgs(t *testing.T) {
	var stdout bytes.Buffer
	result, err := Run(context.Background(), &RunOptions{
		Command: "echo",
		Args:    []string{"hello", "world"},
		Shell:   ShellAuto,
		Stdout:  &stdout,
	})
	require.NoError(t, err)
	assert.Equal(t, 0, result.ExitCode)
	assert.Equal(t, "hello world\n", stdout.String())
}

func TestRun_EmbeddedShell_Pipes(t *testing.T) {
	var stdout bytes.Buffer
	result, err := Run(context.Background(), &RunOptions{
		Command: "echo 'hello world' | tr a-z A-Z",
		Shell:   ShellAuto,
		Stdout:  &stdout,
	})
	require.NoError(t, err)
	assert.Equal(t, 0, result.ExitCode)
	assert.Equal(t, "HELLO WORLD\n", stdout.String())
}

func TestRun_EmbeddedShell_VariableExpansion(t *testing.T) {
	var stdout bytes.Buffer
	result, err := Run(context.Background(), &RunOptions{
		Command: "echo $MY_VAR",
		Shell:   ShellAuto,
		Stdout:  &stdout,
		Env:     MergeEnv(map[string]any{"MY_VAR": "test_value"}),
	})
	require.NoError(t, err)
	assert.Equal(t, 0, result.ExitCode)
	assert.Equal(t, "test_value\n", stdout.String())
}

func TestRun_EmbeddedShell_Redirect(t *testing.T) {
	var stderr bytes.Buffer
	result, err := Run(context.Background(), &RunOptions{
		Command: "echo error_msg >&2",
		Shell:   ShellAuto,
		Stderr:  &stderr,
	})
	require.NoError(t, err)
	assert.Equal(t, 0, result.ExitCode)
	assert.Equal(t, "error_msg\n", stderr.String())
}

func TestRun_EmbeddedShell_NonZeroExit(t *testing.T) {
	result, err := Run(context.Background(), &RunOptions{
		Command: "exit 42",
		Shell:   ShellAuto,
	})
	require.NoError(t, err)
	assert.Equal(t, 42, result.ExitCode)
}

func TestRun_EmbeddedShell_DevNull(t *testing.T) {
	var stdout bytes.Buffer
	result, err := Run(context.Background(), &RunOptions{
		Command: "echo 'discarded' > /dev/null && echo 'kept'",
		Shell:   ShellAuto,
		Stdout:  &stdout,
	})
	require.NoError(t, err)
	assert.Equal(t, 0, result.ExitCode)
	assert.Equal(t, "kept\n", stdout.String())
}

func TestRun_EmbeddedShell_WorkingDir(t *testing.T) {
	var stdout bytes.Buffer
	tmpDir := t.TempDir()
	result, err := Run(context.Background(), &RunOptions{
		Command: "pwd",
		Shell:   ShellAuto,
		Dir:     tmpDir,
		Stdout:  &stdout,
	})
	require.NoError(t, err)
	assert.Equal(t, 0, result.ExitCode)
	assert.Contains(t, stdout.String(), tmpDir)
}

func TestRun_EmbeddedShell_Stdin(t *testing.T) {
	var stdout bytes.Buffer
	result, err := Run(context.Background(), &RunOptions{
		Command: "cat",
		Shell:   ShellAuto,
		Stdin:   strings.NewReader("stdin_input"),
		Stdout:  &stdout,
	})
	require.NoError(t, err)
	assert.Equal(t, 0, result.ExitCode)
	assert.Equal(t, "stdin_input", stdout.String())
}

func TestRun_EmbeddedShell_Errexit(t *testing.T) {
	var stdout bytes.Buffer
	result, err := Run(context.Background(), &RunOptions{
		Command: "false; echo 'should not print'",
		Shell:   ShellAuto,
		Stdout:  &stdout,
	})
	require.NoError(t, err)
	assert.NotEqual(t, 0, result.ExitCode)
	assert.Equal(t, "", stdout.String())
}

func TestRun_EmbeddedShell_ContextCancellation(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := Run(ctx, &RunOptions{
		Command: "sleep 30",
		Shell:   ShellAuto,
	})
	elapsed := time.Since(start)
	assert.Less(t, elapsed, 10*time.Second)
	if err != nil {
		assert.Contains(t, err.Error(), "interrupt")
	}
}

func TestRun_ShellSh_IsAliasForAuto(t *testing.T) {
	var stdout bytes.Buffer
	result, err := Run(context.Background(), &RunOptions{
		Command: "echo 'sh mode'",
		Shell:   ShellSh,
		Stdout:  &stdout,
	})
	require.NoError(t, err)
	assert.Equal(t, 0, result.ExitCode)
	assert.Equal(t, ShellSh, result.Shell)
	assert.Equal(t, "sh mode\n", stdout.String())
}

func TestRun_ExternalBash(t *testing.T) {
	if _, err := os.Stat("/bin/bash"); err != nil {
		t.Skip("bash not available")
	}
	var stdout bytes.Buffer
	result, err := Run(context.Background(), &RunOptions{
		Command: "echo 'bash mode'",
		Shell:   ShellBash,
		Stdout:  &stdout,
	})
	require.NoError(t, err)
	assert.Equal(t, 0, result.ExitCode)
	assert.Equal(t, ShellBash, result.Shell)
	assert.Equal(t, "bash mode\n", stdout.String())
}

func TestRun_ExternalBash_WithArgs(t *testing.T) {
	if _, err := os.Stat("/bin/bash"); err != nil {
		t.Skip("bash not available")
	}
	var stdout bytes.Buffer
	result, err := Run(context.Background(), &RunOptions{
		Command: "echo",
		Args:    []string{"arg1", "arg2"},
		Shell:   ShellBash,
		Stdout:  &stdout,
	})
	require.NoError(t, err)
	assert.Equal(t, 0, result.ExitCode)
	assert.Equal(t, "arg1 arg2\n", stdout.String())
}

func TestRun_CmdOnNonWindows(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("This test verifies cmd is rejected on non-Windows")
	}
	_, err := Run(context.Background(), &RunOptions{
		Command: "echo hello",
		Shell:   ShellCmd,
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "only available on Windows")
}

func TestRun_InvalidShellType(t *testing.T) {
	_, err := Run(context.Background(), &RunOptions{
		Command: "echo hello",
		Shell:   "invalid",
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "unsupported shell type")
}

func TestRun_NilOptions(t *testing.T) {
	_, err := Run(context.Background(), nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "nil options")
}

func TestRun_EmptyCommand(t *testing.T) {
	_, err := Run(context.Background(), &RunOptions{})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "empty command")
}

func TestRun_DefaultShell(t *testing.T) {
	var stdout bytes.Buffer
	result, err := Run(context.Background(), &RunOptions{
		Command: "echo 'default'",
		Stdout:  &stdout,
	})
	require.NoError(t, err)
	assert.Equal(t, 0, result.ExitCode)
	assert.Equal(t, ShellAuto, result.Shell)
	assert.Equal(t, "default\n", stdout.String())
}

func TestMergeEnv(t *testing.T) {
	env := MergeEnv(map[string]any{
		"FOO": "bar",
		"NUM": 42,
	})
	assert.True(t, len(env) > 2)
	found := 0
	for _, e := range env {
		if e == "FOO=bar" {
			found++
		}
		if e == "NUM=42" {
			found++
		}
	}
	assert.Equal(t, 2, found, "Expected to find both FOO=bar and NUM=42")
}

func TestRunSimple(t *testing.T) {
	stdout, stderr, exitCode, err := RunSimple(context.Background(), ShellAuto, "echo hello", nil)
	require.NoError(t, err)
	assert.Equal(t, 0, exitCode)
	assert.Equal(t, "hello\n", stdout)
	assert.Equal(t, "", stderr)
}

func TestBuildFullCommand(t *testing.T) {
	tests := []struct {
		name    string
		command string
		args    []string
		want    string
	}{
		{"no args", "echo", nil, "echo"},
		{"empty args", "echo", []string{}, "echo"},
		{"simple args", "echo", []string{"hello", "world"}, "echo 'hello' 'world'"},
		{"args with spaces", "echo", []string{"hello world"}, "echo 'hello world'"},
		{"args with quotes", "echo", []string{"it's"}, "echo 'it'\\''s'"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := BuildFullCommand(tt.command, tt.args)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestShellQuote(t *testing.T) {
	tests := []struct {
		input string
		want  string
	}{
		{"hello", "'hello'"},
		{"hello world", "'hello world'"},
		{"it's", "'it'\\''s'"},
		{"", "''"},
		{"$HOME", "'$HOME'"},
		{"; rm -rf /", "'; rm -rf /'"},
	}
	for _, tt := range tests {
		t.Run(tt.input, func(t *testing.T) {
			assert.Equal(t, tt.want, ShellQuote(tt.input))
		})
	}
}

func TestRun_EmbeddedShell_CommandNotFound(t *testing.T) {
	var stderr bytes.Buffer
	result, err := Run(context.Background(), &RunOptions{
		Command: "nonexistentcommand12345",
		Shell:   ShellAuto,
		Stderr:  &stderr,
	})
	if err != nil {
		assert.Contains(t, err.Error(), "execute")
	} else {
		assert.NotEqual(t, 0, result.ExitCode)
	}
}

func TestRun_EmbeddedShell_MultilineCommand(t *testing.T) {
	var stdout bytes.Buffer
	result, err := Run(context.Background(), &RunOptions{
		Command: "first=\"hello\"\nsecond=\"world\"\necho \"$first $second\"",
		Shell:   ShellAuto,
		Stdout:  &stdout,
	})
	require.NoError(t, err)
	assert.Equal(t, 0, result.ExitCode)
	assert.Equal(t, "hello world\n", stdout.String())
}

func TestRun_EmbeddedShell_CommandSubstitution(t *testing.T) {
	var stdout bytes.Buffer
	result, err := Run(context.Background(), &RunOptions{
		Command: "echo $(echo nested)",
		Shell:   ShellAuto,
		Stdout:  &stdout,
	})
	require.NoError(t, err)
	assert.Equal(t, 0, result.ExitCode)
	assert.Equal(t, "nested\n", stdout.String())
}

func TestRun_EmbeddedShell_Conditionals(t *testing.T) {
	var stdout bytes.Buffer
	result, err := Run(context.Background(), &RunOptions{
		Command: "if true; then echo \"yes\"; else echo \"no\"; fi",
		Shell:   ShellAuto,
		Stdout:  &stdout,
	})
	require.NoError(t, err)
	assert.Equal(t, 0, result.ExitCode)
	assert.Equal(t, "yes\n", stdout.String())
}

func TestWithRunFunc_AndRunFuncFromContext(t *testing.T) {
	ctx := context.Background()
	called := false
	mockFn := RunFunc(func(ctx context.Context, opts *RunOptions) (*RunResult, error) {
		called = true
		return &RunResult{ExitCode: 0}, nil
	})

	ctx = WithRunFunc(ctx, mockFn)
	fn, ok := RunFuncFromContext(ctx)
	assert.True(t, ok)
	assert.NotNil(t, fn)

	result, err := fn(ctx, &RunOptions{})
	assert.NoError(t, err)
	assert.True(t, called)
	assert.Equal(t, 0, result.ExitCode)
}

func TestRunFuncFromContext_NotSet(t *testing.T) {
	ctx := context.Background()
	fn, ok := RunFuncFromContext(ctx)
	assert.False(t, ok)
	assert.Nil(t, fn)
}

func TestRunWithContext_UsesMock(t *testing.T) {
	ctx := context.Background()
	mockFn := RunFunc(func(ctx context.Context, opts *RunOptions) (*RunResult, error) {
		return &RunResult{ExitCode: 42}, nil
	})
	ctx = WithRunFunc(ctx, mockFn)

	result, err := RunWithContext(ctx, &RunOptions{Command: "echo hello"})
	assert.NoError(t, err)
	assert.Equal(t, 42, result.ExitCode)
}

func TestDevNull_Read(t *testing.T) {
	d := devNull{}
	buf := make([]byte, 10)
	n, err := d.Read(buf)
	assert.Equal(t, 0, n)
	assert.Equal(t, io.EOF, err)
}

func TestDevNull_Write(t *testing.T) {
	d := devNull{}
	data := []byte("hello")
	n, err := d.Write(data)
	assert.Equal(t, len(data), n)
	assert.NoError(t, err)
}

func TestDevNull_Close(t *testing.T) {
	d := devNull{}
	assert.NoError(t, d.Close())
}

func TestOpenHandler_DevNull(t *testing.T) {
	ctx := context.Background()
	rwc, err := openHandler(ctx, "/dev/null", 0, 0)
	require.NoError(t, err)
	assert.NotNil(t, rwc)
	_, ok := rwc.(devNull)
	assert.True(t, ok)
}

func TestRunWithContext_FallsBackToRealRun(t *testing.T) {
	var stdout bytes.Buffer
	result, err := RunWithContext(context.Background(), &RunOptions{
		Command: "echo real_run",
		Stdout:  &stdout,
	})
	require.NoError(t, err)
	assert.Equal(t, 0, result.ExitCode)
	assert.Equal(t, "real_run\n", stdout.String())
}

func TestRun_EmbeddedShell_FileRedirectAndNonExistentDir(t *testing.T) {
	baseDir := t.TempDir()
	outFile := filepath.Join(baseDir, "out.txt")

	result, err := Run(context.Background(), &RunOptions{
		Command: "echo redirected > " + ShellQuote(outFile),
		Dir:     filepath.Join(baseDir, "not-yet-created"),
	})
	require.NoError(t, err)
	assert.Equal(t, 0, result.ExitCode)

	data, err := os.ReadFile(outFile)
	require.NoError(t, err)
	assert.Equal(t, "redirected\n", string(data))
}

func TestRun_EmbeddedShell_NilStdinCatDoesNotPanic(t *testing.T) {
	var stdout bytes.Buffer
	result, err := Run(context.Background(), &RunOptions{
		Command: "cat",
		Shell:   ShellAuto,
		Stdin:   nil,
		Stdout:  &stdout,
	})
	require.NoError(t, err)
	assert.Equal(t, 0, result.ExitCode)
	assert.Empty(t, stdout.String())
}

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.String()
}

func TestRun_EmbeddedShell_CancelsAndWaitsBackgroundJobs(t *testing.T) {
	tests := []struct {
		name         string
		command      string
		wantExitCode int
		wantContains string
	}{
		{
			name:         "zero exit status preserves output and halts background loop",
			command:      "while true; do printf x; done & echo done",
			wantExitCode: 0,
			wantContains: "done",
		},
		{
			name:         "non-zero foreground exit status preserved",
			command:      "while true; do printf x; done & (exit 7)",
			wantExitCode: 7,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var stdout syncBuffer
			done := make(chan struct{})
			var result *RunResult
			var err error

			go func() {
				defer close(done)
				result, err = Run(context.Background(), &RunOptions{
					Command: tt.command,
					Shell:   ShellAuto,
					Stdout:  &stdout,
				})
			}()

			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Fatal("Run did not return promptly when background shell job was running")
			}

			require.NoError(t, err)
			require.NotNil(t, result)
			assert.Equal(t, tt.wantExitCode, result.ExitCode)
			if tt.wantContains != "" {
				assert.Contains(t, stdout.String(), tt.wantContains)
			}

			snapshot := stdout.String()
			time.Sleep(50 * time.Millisecond)
			assert.Equal(t, snapshot, stdout.String(), "background job kept writing after Run returned")
		})
	}
}

func TestRun_EmbeddedShell_CallerCancellationInterruptsAndDrainsBackgroundJobs(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	var stdout syncBuffer

	go func() {
		time.Sleep(50 * time.Millisecond)
		cancel()
	}()

	result, err := Run(ctx, &RunOptions{
		Command: "while true; do printf x; done & wait",
		Shell:   ShellAuto,
		Stdout:  &stdout,
	})
	require.Error(t, err)
	assert.Nil(t, result)
	assert.ErrorIs(t, err, context.Canceled)
	assert.Contains(t, err.Error(), "command interrupted")

	snapshot := stdout.String()
	time.Sleep(50 * time.Millisecond)
	assert.Equal(t, snapshot, stdout.String(), "background job kept writing after canceled Run returned")
}
