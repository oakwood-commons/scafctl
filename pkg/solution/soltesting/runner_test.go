// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package soltesting

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/format"
	"github.com/oakwood-commons/scafctl/pkg/terminal/kvx"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// mockCommandBuilder creates a mock root command for testing.
// It returns a command that echoes stdout/stderr and sets an exit code.
func mockCommandBuilder(stdout, stderr string, exitCode int) CommandBuilder {
	return func(ioStreams *terminal.IOStreams, exitFunc func(code int)) *cobra.Command {
		cmd := &cobra.Command{
			Use:          "scafctl",
			SilenceUsage: true,
		}

		// Add a catch-all subcommand that accepts any args
		runCmd := &cobra.Command{
			Use:                "run",
			DisableFlagParsing: true,
			RunE: func(_ *cobra.Command, _ []string) error {
				if stdout != "" {
					ioStreams.Out.Write([]byte(stdout))
				}
				if stderr != "" {
					ioStreams.ErrOut.Write([]byte(stderr))
				}
				if exitCode != 0 {
					exitFunc(exitCode)
				}
				return nil
			},
		}
		lintCmd := &cobra.Command{
			Use:                "lint",
			DisableFlagParsing: true,
			RunE: func(_ *cobra.Command, _ []string) error {
				if stdout != "" {
					ioStreams.Out.Write([]byte(stdout))
				}
				if stderr != "" {
					ioStreams.ErrOut.Write([]byte(stderr))
				}
				if exitCode != 0 {
					exitFunc(exitCode)
				}
				return nil
			},
		}
		validateCmd := &cobra.Command{
			Use:                "validate",
			DisableFlagParsing: true,
			RunE: func(_ *cobra.Command, _ []string) error {
				if stdout != "" {
					ioStreams.Out.Write([]byte(stdout))
				}
				if stderr != "" {
					ioStreams.ErrOut.Write([]byte(stderr))
				}
				if exitCode != 0 {
					exitFunc(exitCode)
				}
				return nil
			},
		}
		renderCmd := &cobra.Command{
			Use:                "render",
			DisableFlagParsing: true,
			RunE: func(_ *cobra.Command, _ []string) error {
				if stdout != "" {
					ioStreams.Out.Write([]byte(stdout))
				}
				if stderr != "" {
					ioStreams.ErrOut.Write([]byte(stderr))
				}
				if exitCode != 0 {
					exitFunc(exitCode)
				}
				return nil
			},
		}

		cmd.AddCommand(runCmd, lintCmd, validateCmd, renderCmd)
		return cmd
	}
}

// createTestSolution creates a minimal solution YAML file for testing.
func createTestSolution(t *testing.T, dir, name string) string {
	t.Helper()
	content := `metadata:
  name: ` + name + `
spec:
  testing:
    cases:
      basic-test:
        command: ["run"]
        assertions:
          - expression: "__exitCode == 0"
`
	path := filepath.Join(dir, "solution.yaml")
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
	return path
}

func TestRunnerDryRun(t *testing.T) {
	ctx := context.Background()
	exitCodeZero := 0
	runner := &Runner{
		DryRun:     true,
		IOStreams:  &terminal.IOStreams{Out: os.Stdout, ErrOut: os.Stderr},
		NewCommand: mockCommandBuilder("", "", 0),
	}

	solutions := []SolutionTests{
		{
			SolutionName: "test-solution",
			FilePath:     "/tmp/solution.yaml",
			Config:       &TestConfig{SkipBuiltins: SkipBuiltinsValue{All: true}},
			Cases: map[string]*TestCase{
				"my-test": {
					Name:     "my-test",
					Command:  []string{"run"},
					ExitCode: &exitCodeZero,
					Assertions: []Assertion{
						{Expression: "__exitCode == 0"},
					},
				},
			},
		},
	}

	results, err := runner.Run(ctx, solutions)
	require.NoError(t, err)

	// dry-run should produce skip results
	require.Len(t, results, 1)
	assert.Equal(t, StatusSkip, results[0].Status)
	assert.Equal(t, "dry run", results[0].Message)
}

func TestRunnerSkipTest(t *testing.T) {
	ctx := context.Background()
	runner := &Runner{
		IOStreams:  &terminal.IOStreams{Out: os.Stdout, ErrOut: os.Stderr},
		NewCommand: mockCommandBuilder("", "", 0),
	}

	solutions := []SolutionTests{
		{
			SolutionName: "test-solution",
			FilePath:     "/tmp/solution.yaml",
			Config:       &TestConfig{SkipBuiltins: SkipBuiltinsValue{All: true}},
			Cases: map[string]*TestCase{
				"skipped-test": {
					Name:       "skipped-test",
					Command:    []string{"run"},
					Skip:       SkipValue{Static: true},
					SkipReason: "not ready yet",
					Assertions: []Assertion{
						{Expression: "__exitCode == 0"},
					},
				},
			},
		},
	}

	results, err := runner.Run(ctx, solutions)
	require.NoError(t, err)
	require.Len(t, results, 1)
	assert.Equal(t, StatusSkip, results[0].Status)
	assert.Equal(t, "not ready yet", results[0].Message)
}

func TestRunnerPassingTest(t *testing.T) {
	tmpDir := t.TempDir()
	solutionPath := createTestSolution(t, tmpDir, "passing-sol")

	ctx := context.Background()
	runner := &Runner{
		IOStreams:  &terminal.IOStreams{Out: os.Stdout, ErrOut: os.Stderr},
		NewCommand: mockCommandBuilder("hello world", "", 0),
	}

	solutions := []SolutionTests{
		{
			SolutionName: "passing-sol",
			FilePath:     solutionPath,
			Config:       &TestConfig{SkipBuiltins: SkipBuiltinsValue{All: true}},
			Cases: map[string]*TestCase{
				"pass-test": {
					Name:    "pass-test",
					Command: []string{"run"},
					Assertions: []Assertion{
						{Expression: `__exitCode == 0`},
					},
				},
			},
		},
	}

	results, err := runner.Run(ctx, solutions)
	require.NoError(t, err)
	require.Len(t, results, 1)
	assert.Equal(t, StatusPass, results[0].Status)
}

func TestRunnerSnapshotMasksRelaxed(t *testing.T) {
	tmpDir := t.TempDir()
	solutionPath := createTestSolution(t, tmpDir, "masked-sol")

	ctx := context.Background()
	// Command output contains a volatile greeting that the mask normalizes.
	newRunner := func(update bool) *Runner {
		return &Runner{
			IOStreams:       &terminal.IOStreams{Out: os.Stdout, ErrOut: os.Stderr},
			NewCommand:      mockCommandBuilder("Hello from ci-42", "", 0),
			UpdateSnapshots: update,
		}
	}

	solutions := func() []SolutionTests {
		return []SolutionTests{
			{
				SolutionName: "masked-sol",
				FilePath:     solutionPath,
				Config:       &TestConfig{SkipBuiltins: SkipBuiltinsValue{All: true}},
				Cases: map[string]*TestCase{
					"masked-test": {
						Name:     "masked-test",
						Command:  []string{"run"},
						Snapshot: "testdata/snapshots/masked.txt",
						Masks: []Mask{
							{Name: "greeting", Pattern: `Hello from \S+`, Placeholder: "<GREETING>"},
						},
					},
				},
			},
		}
	}

	// First run writes the golden file and reports the relaxed status.
	updateResults, err := newRunner(true).Run(ctx, solutions())
	require.NoError(t, err)
	require.Len(t, updateResults, 1)
	assert.Equal(t, StatusPass, updateResults[0].Status)
	assert.True(t, updateResults[0].Relaxed, "declaring masks must mark the result relaxed")
	assert.Equal(t, 1, updateResults[0].MaskMatches["greeting"])

	// Second run compares against the golden and stays relaxed.
	compareResults, err := newRunner(false).Run(ctx, solutions())
	require.NoError(t, err)
	require.Len(t, compareResults, 1)
	assert.Equal(t, StatusPass, compareResults[0].Status)
	assert.True(t, compareResults[0].Relaxed)
	assert.Equal(t, 1, compareResults[0].MaskMatches["greeting"])

	// The golden file holds the normalized placeholder, not the volatile value.
	golden, err := os.ReadFile(filepath.Join(tmpDir, "testdata", "snapshots", "masked.txt"))
	require.NoError(t, err)
	assert.Contains(t, string(golden), "<GREETING>")
	assert.NotContains(t, string(golden), "ci-42")
}

func TestRunnerFailingTest(t *testing.T) {
	tmpDir := t.TempDir()
	solutionPath := createTestSolution(t, tmpDir, "failing-sol")

	ctx := context.Background()
	exitCodeOne := 1
	runner := &Runner{
		IOStreams:  &terminal.IOStreams{Out: os.Stdout, ErrOut: os.Stderr},
		NewCommand: mockCommandBuilder("", "error happened", 1),
	}

	solutions := []SolutionTests{
		{
			SolutionName: "failing-sol",
			FilePath:     solutionPath,
			Config:       &TestConfig{SkipBuiltins: SkipBuiltinsValue{All: true}},
			Cases: map[string]*TestCase{
				"fail-test": {
					Name:     "fail-test",
					Command:  []string{"run"},
					ExitCode: &exitCodeOne,
					Assertions: []Assertion{
						{Contains: "success"},
					},
				},
			},
		},
	}

	results, err := runner.Run(ctx, solutions)
	require.NoError(t, err)
	require.Len(t, results, 1)
	assert.Equal(t, StatusFail, results[0].Status)
}

func TestRunnerExpectFailure(t *testing.T) {
	tmpDir := t.TempDir()
	solutionPath := createTestSolution(t, tmpDir, "expect-fail-sol")

	ctx := context.Background()
	runner := &Runner{
		IOStreams:  &terminal.IOStreams{Out: os.Stdout, ErrOut: os.Stderr},
		NewCommand: mockCommandBuilder("", "error", 1),
	}

	solutions := []SolutionTests{
		{
			SolutionName: "expect-fail-sol",
			FilePath:     solutionPath,
			Config:       &TestConfig{SkipBuiltins: SkipBuiltinsValue{All: true}},
			Cases: map[string]*TestCase{
				"expect-fail": {
					Name:          "expect-fail",
					Command:       []string{"run"},
					ExpectFailure: true,
					Assertions: []Assertion{
						{Expression: "__exitCode != 0"},
					},
				},
			},
		},
	}

	results, err := runner.Run(ctx, solutions)
	require.NoError(t, err)
	require.Len(t, results, 1)
	assert.Equal(t, StatusPass, results[0].Status)
}

func TestRunnerRetry(t *testing.T) {
	tmpDir := t.TempDir()
	solutionPath := createTestSolution(t, tmpDir, "retry-sol")

	// Track call count to succeed on retry
	callCount := 0
	builder := func(ioStreams *terminal.IOStreams, exitFunc func(code int)) *cobra.Command {
		cmd := &cobra.Command{Use: "scafctl", SilenceUsage: true}
		runCmd := &cobra.Command{
			Use:                "run",
			DisableFlagParsing: true,
			RunE: func(_ *cobra.Command, _ []string) error {
				callCount++
				if callCount < 3 {
					exitFunc(1)
				}
				return nil
			},
		}
		cmd.AddCommand(runCmd)
		return cmd
	}

	ctx := context.Background()
	runner := &Runner{
		IOStreams:  &terminal.IOStreams{Out: os.Stdout, ErrOut: os.Stderr},
		NewCommand: builder,
	}

	exitCodeZero := 0
	solutions := []SolutionTests{
		{
			SolutionName: "retry-sol",
			FilePath:     solutionPath,
			Config:       &TestConfig{SkipBuiltins: SkipBuiltinsValue{All: true}},
			Cases: map[string]*TestCase{
				"retry-test": {
					Name:     "retry-test",
					Command:  []string{"run"},
					ExitCode: &exitCodeZero,
					Retries:  3,
					Assertions: []Assertion{
						{Expression: "__exitCode == 0"},
					},
				},
			},
		},
	}

	results, err := runner.Run(ctx, solutions)
	require.NoError(t, err)
	require.Len(t, results, 1)
	assert.Equal(t, StatusPass, results[0].Status)
	assert.Equal(t, 2, results[0].RetryAttempt) // 3rd attempt (0-indexed: 2)
}

func TestRunnerFailFast(t *testing.T) {
	tmpDir := t.TempDir()
	solutionPath := createTestSolution(t, tmpDir, "failfast-sol")

	ctx := context.Background()
	runner := &Runner{
		FailFast:   true,
		IOStreams:  &terminal.IOStreams{Out: os.Stdout, ErrOut: os.Stderr},
		NewCommand: mockCommandBuilder("", "", 1),
	}

	exitCodeZero := 0
	solutions := []SolutionTests{
		{
			SolutionName: "failfast-sol",
			FilePath:     solutionPath,
			Config:       &TestConfig{SkipBuiltins: SkipBuiltinsValue{All: true}},
			Cases: map[string]*TestCase{
				"aaa-first": {
					Name:     "aaa-first",
					Command:  []string{"run"},
					ExitCode: &exitCodeZero,
					Assertions: []Assertion{
						{Expression: "__exitCode == 0"},
					},
				},
				"bbb-second": {
					Name:     "bbb-second",
					Command:  []string{"run"},
					ExitCode: &exitCodeZero,
					Assertions: []Assertion{
						{Expression: "__exitCode == 0"},
					},
				},
			},
		},
	}

	results, err := runner.Run(ctx, solutions)
	require.NoError(t, err)
	require.Len(t, results, 2)

	// First should fail, second should be skipped due to fail-fast
	assert.Equal(t, StatusFail, results[0].Status)
	assert.Equal(t, StatusSkip, results[1].Status)
	assert.Contains(t, results[1].Message, "fail-fast")
}

func TestRunnerConcurrency(t *testing.T) {
	tmpDir := t.TempDir()
	solutionPath := createTestSolution(t, tmpDir, "concurrent-sol")

	ctx := context.Background()
	runner := &Runner{
		Concurrency: 4,
		IOStreams:   &terminal.IOStreams{Out: os.Stdout, ErrOut: os.Stderr},
		NewCommand:  mockCommandBuilder("ok", "", 0),
	}

	exitCodeZero := 0
	tests := make(map[string]*TestCase)
	for i := range 8 {
		name := "test-" + string(rune('a'+i))
		tests[name] = &TestCase{
			Name:     name,
			Command:  []string{"run"},
			ExitCode: &exitCodeZero,
			Assertions: []Assertion{
				{Expression: "__exitCode == 0"},
			},
		}
	}

	solutions := []SolutionTests{
		{
			SolutionName: "concurrent-sol",
			FilePath:     solutionPath,
			Config:       &TestConfig{SkipBuiltins: SkipBuiltinsValue{All: true}},
			Cases:        tests,
		},
	}

	results, err := runner.Run(ctx, solutions)
	require.NoError(t, err)
	assert.Len(t, results, 8)

	for _, r := range results {
		assert.Equal(t, StatusPass, r.Status, "test %s should pass", r.Test)
	}
}

func TestRunnerNoCommand(t *testing.T) {
	tmpDir := t.TempDir()
	solutionPath := createTestSolution(t, tmpDir, "nocmd-sol")

	ctx := context.Background()
	runner := &Runner{
		IOStreams:  &terminal.IOStreams{Out: os.Stdout, ErrOut: os.Stderr},
		NewCommand: mockCommandBuilder("", "", 0),
	}

	solutions := []SolutionTests{
		{
			SolutionName: "nocmd-sol",
			FilePath:     solutionPath,
			Config:       &TestConfig{SkipBuiltins: SkipBuiltinsValue{All: true}},
			Cases: map[string]*TestCase{
				"no-command": {
					Name: "no-command",
					// No Command field — fails validation
				},
			},
		},
	}

	results, err := runner.Run(ctx, solutions)
	require.NoError(t, err)
	require.Len(t, results, 1)
	assert.Equal(t, StatusError, results[0].Status)
	assert.Contains(t, results[0].Message, "command is required")
}

func TestRunnerBuiltinParse(t *testing.T) {
	tmpDir := t.TempDir()
	solutionPath := createTestSolution(t, tmpDir, "parse-sol")

	ctx := context.Background()
	runner := &Runner{
		IOStreams:  &terminal.IOStreams{Out: os.Stdout, ErrOut: os.Stderr},
		NewCommand: mockCommandBuilder("", "", 0),
	}

	solutions := []SolutionTests{
		{
			SolutionName: "parse-sol",
			FilePath:     solutionPath,
			Config:       &TestConfig{SkipBuiltins: SkipBuiltinsValue{Names: []string{"lint", "resolve-defaults"}}},
			Cases:        map[string]*TestCase{},
		},
	}

	results, err := runner.Run(ctx, solutions)
	require.NoError(t, err)

	// Should have only the parse builtin
	var parseResult *TestResult
	for i, r := range results {
		if r.Test == BuiltinName(BuiltinParse) {
			parseResult = &results[i]
		}
	}
	require.NotNil(t, parseResult, "should have builtin:parse result")
	assert.Equal(t, StatusPass, parseResult.Status)
}

func TestRunnerKeepSandbox(t *testing.T) {
	tmpDir := t.TempDir()
	solutionPath := createTestSolution(t, tmpDir, "sandbox-sol")

	ctx := context.Background()
	runner := &Runner{
		KeepSandbox: true,
		IOStreams:   &terminal.IOStreams{Out: os.Stdout, ErrOut: os.Stderr},
		NewCommand:  mockCommandBuilder("ok", "", 0),
	}

	exitCodeZero := 0
	solutions := []SolutionTests{
		{
			SolutionName: "sandbox-sol",
			FilePath:     solutionPath,
			Config:       &TestConfig{SkipBuiltins: SkipBuiltinsValue{All: true}},
			Cases: map[string]*TestCase{
				"keep-test": {
					Name:     "keep-test",
					Command:  []string{"run"},
					ExitCode: &exitCodeZero,
					Assertions: []Assertion{
						{Expression: "__exitCode == 0"},
					},
				},
			},
		},
	}

	results, err := runner.Run(ctx, solutions)
	require.NoError(t, err)
	require.Len(t, results, 1)
	assert.NotEmpty(t, results[0].SandboxPath)

	// Sandbox should still exist
	_, err = os.Stat(results[0].SandboxPath)
	assert.NoError(t, err, "sandbox directory should still exist")

	// Cleanup
	os.RemoveAll(results[0].SandboxPath)
}

func TestCheckExitCode(t *testing.T) {
	r := &Runner{}
	exitCodeZero := 0
	exitCodeTwo := 2

	tests := []struct {
		name     string
		tc       *TestCase
		output   *CommandOutput
		expected bool
	}{
		{
			name:     "default success",
			tc:       &TestCase{},
			output:   &CommandOutput{ExitCode: 0},
			expected: true,
		},
		{
			name:     "default failure",
			tc:       &TestCase{},
			output:   &CommandOutput{ExitCode: 1},
			expected: false,
		},
		{
			name:     "expect failure with non-zero",
			tc:       &TestCase{ExpectFailure: true},
			output:   &CommandOutput{ExitCode: 1},
			expected: true,
		},
		{
			name:     "expect failure with zero",
			tc:       &TestCase{ExpectFailure: true},
			output:   &CommandOutput{ExitCode: 0},
			expected: false,
		},
		{
			name:     "explicit exit code match",
			tc:       &TestCase{ExitCode: &exitCodeTwo},
			output:   &CommandOutput{ExitCode: 2},
			expected: true,
		},
		{
			name:     "explicit exit code mismatch",
			tc:       &TestCase{ExitCode: &exitCodeZero},
			output:   &CommandOutput{ExitCode: 1},
			expected: false,
		},
		{
			name:     "assertions present bypass default check",
			tc:       &TestCase{Assertions: []Assertion{{Expression: "true"}}},
			output:   &CommandOutput{ExitCode: 42},
			expected: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := r.checkExitCode(tt.tc, tt.output)
			assert.Equal(t, tt.expected, got)
		})
	}
}

func TestBuildEnvMap(t *testing.T) {
	r := &Runner{}

	tc := &TestCase{
		Env: map[string]string{
			"TEST_VAR": "test-value",
			"OVERRIDE": "from-test",
		},
	}
	config := &TestConfig{
		Env: map[string]string{
			"CONFIG_VAR": "config-value",
			"OVERRIDE":   "from-config",
		},
	}

	env := r.buildEnvMap(tc, config, "/tmp/sandbox", nil)

	assert.Equal(t, "test-value", env["TEST_VAR"])
	assert.Equal(t, "config-value", env["CONFIG_VAR"])
	assert.Equal(t, "from-test", env["OVERRIDE"]) // test overrides config
	assert.Equal(t, "/tmp/sandbox", env["SCAFCTL_SANDBOX_DIR"])
}

func TestBuildEnvMap_WithExtraEnv(t *testing.T) {
	r := &Runner{}

	tc := &TestCase{
		Env: map[string]string{
			"TC_VAR":  "from-tc",
			"OVERLAP": "from-tc",
		},
	}
	extraEnv := map[string]string{
		"SVC_URL": "http://localhost:9999",
		"OVERLAP": "from-extra",
	}

	env := r.buildEnvMap(tc, nil, "/tmp/sandbox", extraEnv)

	assert.Equal(t, "from-tc", env["TC_VAR"])
	assert.Equal(t, "http://localhost:9999", env["SVC_URL"])
	assert.Equal(t, "from-extra", env["OVERLAP"], "extraEnv should override tc.Env")
}

func TestBuildEnvMap_ExpandsSandboxDir(t *testing.T) {
	r := &Runner{}

	tc := &TestCase{
		Env: map[string]string{
			"XDG_STATE_HOME": "${SCAFCTL_SANDBOX_DIR}/state-home",
			"PLAIN_VAR":      "no-expansion",
		},
	}

	sandboxPath := filepath.Join(os.TempDir(), "scafctl-test-12345")
	env := r.buildEnvMap(tc, nil, sandboxPath, nil)

	assert.Equal(t, sandboxPath+"/state-home", env["XDG_STATE_HOME"],
		"${SCAFCTL_SANDBOX_DIR} should be expanded to the sandbox path")
	assert.Equal(t, "no-expansion", env["PLAIN_VAR"],
		"values without the placeholder should not be modified")
	assert.Equal(t, sandboxPath, env["SCAFCTL_SANDBOX_DIR"])
}

func TestMergeEnvForStep(t *testing.T) {
	envMap := map[string]any{
		"A": "1",
		"B": "2",
	}
	stepEnv := map[string]string{
		"B": "overridden",
		"C": "3",
	}

	result := mergeEnvForStep(envMap, stepEnv)
	assert.NotEmpty(t, result)

	// Check that all vars are present in KEY=VALUE format
	found := make(map[string]bool)
	for _, v := range result {
		if strings.HasPrefix(v, "B=overridden") {
			found["B"] = true
		}
		if strings.HasPrefix(v, "C=3") {
			found["C"] = true
		}
	}
	assert.True(t, found["B"], "should have overridden B")
	assert.True(t, found["C"], "should have C")
}

func TestMergeEnvForStepEmpty(t *testing.T) {
	result := mergeEnvForStep(nil, nil)
	assert.Nil(t, result)
}

// Reporter tests

func TestSummarize(t *testing.T) {
	results := []TestResult{
		{Status: StatusPass, Duration: 100 * time.Millisecond},
		{Status: StatusPass, Duration: 200 * time.Millisecond},
		{Status: StatusFail, Duration: 150 * time.Millisecond},
		{Status: StatusError, Duration: 50 * time.Millisecond},
		{Status: StatusSkip, Duration: 10 * time.Millisecond},
	}

	s := Summarize(results)
	assert.Equal(t, 5, s.Total)
	assert.Equal(t, 2, s.Passed)
	assert.Equal(t, 1, s.Failed)
	assert.Equal(t, 1, s.Errors)
	assert.Equal(t, 1, s.Skipped)
	assert.Equal(t, 510*time.Millisecond, s.Duration)
}

func TestApplyMaskReport(t *testing.T) {
	t.Run("no masks declared leaves result untouched", func(t *testing.T) {
		result := TestResult{}
		applyMaskReport(&result, map[string]int{"greeting": 1}, false)
		assert.False(t, result.Relaxed, "result must not be relaxed when no masks are declared")
		assert.Nil(t, result.MaskMatches, "mask counts must not be attached when no masks are declared")
	})

	t.Run("declared masks mark relaxed and attach counts", func(t *testing.T) {
		result := TestResult{}
		counts := map[string]int{"greeting": 1, "email": 2}
		applyMaskReport(&result, counts, true)
		assert.True(t, result.Relaxed, "declaring masks must mark the result relaxed")
		assert.Equal(t, counts, result.MaskMatches)
	})

	t.Run("declared masks with no matches stay relaxed without counts", func(t *testing.T) {
		result := TestResult{}
		applyMaskReport(&result, map[string]int{}, true)
		assert.True(t, result.Relaxed, "declaring masks must mark the result relaxed even when nothing matched")
		assert.Nil(t, result.MaskMatches, "empty counts must not be attached")
	})
}

func TestReportTableEmpty(t *testing.T) {
	var buf bytes.Buffer
	err := reportTable(nil, newTestOutputOpts(&buf, kvx.OutputFormatTable), false, 0, false)
	require.NoError(t, err)
	assert.Contains(t, buf.String(), "No tests found")
}

func TestReportTableBasic(t *testing.T) {
	results := []TestResult{
		{Solution: "my-solution", Test: "pass-test", Status: StatusPass, Duration: 150 * time.Millisecond},
		{Solution: "my-solution", Test: "fail-test", Status: StatusFail, Duration: 200 * time.Millisecond, Message: "exit code mismatch"},
	}

	var buf bytes.Buffer
	err := reportTable(results, newTestOutputOpts(&buf, kvx.OutputFormatTable), false, 0, false)
	require.NoError(t, err)

	output := buf.String()
	assert.Contains(t, output, "my-solution")
	assert.Contains(t, output, "Test")
	assert.Contains(t, output, "Status")
	assert.Contains(t, output, "PASS")
	assert.Contains(t, output, "FAIL")
	assert.Contains(t, output, "1 passed, 1 failed")
	assert.Contains(t, output, "Failures:")
	assert.Contains(t, output, "exit code mismatch")
}

func TestReportTableVerbose(t *testing.T) {
	results := []TestResult{
		{
			Solution: "sol",
			Test:     "test1",
			Status:   StatusPass,
			Duration: 100 * time.Millisecond,
			Assertions: []AssertionResult{
				{Passed: true},
				{Passed: true},
			},
		},
	}

	var buf bytes.Buffer
	err := reportTable(results, newTestOutputOpts(&buf, kvx.OutputFormatTable), true, 0, false)
	require.NoError(t, err)

	output := buf.String()
	assert.Contains(t, output, "Assertions")
	assert.Contains(t, output, "(2/2)")
}

func TestStatusIcon(t *testing.T) {
	assert.Equal(t, "PASS", statusIcon(StatusPass))
	assert.Equal(t, "FAIL", statusIcon(StatusFail))
	assert.Equal(t, "SKIP", statusIcon(StatusSkip))
	assert.Equal(t, "ERROR", statusIcon(StatusError))
}

func TestFormatDuration(t *testing.T) {
	assert.Equal(t, "500µs", format.Duration(500*time.Microsecond))
	assert.Equal(t, "150ms", format.Duration(150*time.Millisecond))
	assert.Equal(t, "1.50s", format.Duration(1500*time.Millisecond))
}

func TestFormatAssertionCounts(t *testing.T) {
	assert.Equal(t, "", formatAssertionCounts(nil))
	assert.Equal(t, "(2/3)", formatAssertionCounts([]AssertionResult{
		{Passed: true},
		{Passed: false},
		{Passed: true},
	}))
}

func TestReportListTable(t *testing.T) {
	sols := []SolutionTests{
		{
			SolutionName: "sol1",
			Cases: map[string]*TestCase{
				"test-a": {Name: "test-a", Command: []string{"run"}, Tags: []string{"smoke"}},
				"test-b": {Name: "test-b", Command: []string{"lint"}, Skip: SkipValue{Static: true}},
			},
		},
	}

	var buf bytes.Buffer
	err := ReportList(sols, newTestOutputOpts(&buf, kvx.OutputFormatTable), false)
	require.NoError(t, err)

	output := buf.String()
	assert.Contains(t, output, "sol1")
	assert.Contains(t, output, "Test")
	assert.Contains(t, output, "Command")
	assert.Contains(t, output, "Tags")
	assert.Contains(t, output, "Skip")
	assert.Contains(t, output, "test-a")
	assert.Contains(t, output, "2 test(s) across 1 solution(s)")
}

func TestReportListTableEmpty(t *testing.T) {
	var buf bytes.Buffer
	err := ReportList(nil, newTestOutputOpts(&buf, kvx.OutputFormatTable), false)
	require.NoError(t, err)
	assert.Contains(t, buf.String(), "No tests found")
}

// JUnit tests

func TestWriteJUnitReport(t *testing.T) {
	tmpDir := t.TempDir()
	reportPath := filepath.Join(tmpDir, "report.xml")

	results := []TestResult{
		{Solution: "sol1", Test: "pass-test", Status: StatusPass, Duration: 100 * time.Millisecond},
		{
			Solution: "sol1", Test: "fail-test", Status: StatusFail, Duration: 200 * time.Millisecond, Message: "assertion failed",
			Assertions: []AssertionResult{
				{Type: "expression", Input: "__exitCode == 0", Passed: false, Message: "got 1"},
			},
		},
		{Solution: "sol1", Test: "error-test", Status: StatusError, Duration: 50 * time.Millisecond, Message: "init failed"},
		{Solution: "sol2", Test: "skip-test", Status: StatusSkip, Duration: 0, Message: "not ready"},
	}

	err := WriteJUnitReport(results, reportPath)
	require.NoError(t, err)

	// Read and parse XML
	data, err := os.ReadFile(reportPath)
	require.NoError(t, err)

	assert.Contains(t, string(data), "<?xml")

	var suites junitTestSuites
	err = xml.Unmarshal(data, &suites)
	require.NoError(t, err)

	assert.Equal(t, 4, suites.Tests)
	assert.Equal(t, 1, suites.Failures)
	assert.Equal(t, 1, suites.Errors)
	assert.Equal(t, 1, suites.Skipped)
	assert.Len(t, suites.TestSuites, 2)

	// First suite (sol1)
	sol1 := suites.TestSuites[0]
	assert.Equal(t, "sol1", sol1.Name)
	assert.Equal(t, 3, sol1.Tests)
	assert.Len(t, sol1.TestCases, 3)

	// Check failure element
	var failCase *junitTestCase
	for i, tc := range sol1.TestCases {
		if tc.Name == "fail-test" {
			failCase = &sol1.TestCases[i]
		}
	}
	require.NotNil(t, failCase)
	require.NotNil(t, failCase.Failure)
	assert.Equal(t, "assertion failed", failCase.Failure.Message)
	assert.Contains(t, failCase.Failure.Body, "__exitCode == 0")

	// Check error element
	var errCase *junitTestCase
	for i, tc := range sol1.TestCases {
		if tc.Name == "error-test" {
			errCase = &sol1.TestCases[i]
		}
	}
	require.NotNil(t, errCase)
	require.NotNil(t, errCase.Error)
	assert.Equal(t, "init failed", errCase.Error.Message)

	// Second suite (sol2)
	sol2 := suites.TestSuites[1]
	assert.Equal(t, "sol2", sol2.Name)
	assert.Len(t, sol2.TestCases, 1)
	require.NotNil(t, sol2.TestCases[0].Skipped)
	assert.Equal(t, "not ready", sol2.TestCases[0].Skipped.Message)
}

func TestWriteJUnitReportCreatesDirectory(t *testing.T) {
	tmpDir := t.TempDir()
	deepPath := filepath.Join(tmpDir, "a", "b", "c", "report.xml")

	results := []TestResult{
		{Solution: "sol", Test: "t1", Status: StatusPass, Duration: 10 * time.Millisecond},
	}

	err := WriteJUnitReport(results, deepPath)
	require.NoError(t, err)

	_, err = os.Stat(deepPath)
	assert.NoError(t, err)
}

func TestBuildReportData(t *testing.T) {
	results := []TestResult{
		{Solution: "sol", Test: "t1", Status: StatusPass, Duration: 100 * time.Millisecond},
		{Solution: "sol", Test: "t2", Status: StatusFail, Duration: 200 * time.Millisecond, Message: "failed"},
	}

	data := buildReportData(results, 0)
	assert.Len(t, data.Results, 2)
	assert.Equal(t, 2, data.Summary.Total)
	assert.Equal(t, 1, data.Summary.Passed)
	assert.Equal(t, 1, data.Summary.Failed)

	// Verify it serializes to valid JSON
	jsonBytes, err := json.Marshal(data)
	require.NoError(t, err)
	assert.Contains(t, string(jsonBytes), `"status":"pass"`)
	assert.Contains(t, string(jsonBytes), `"status":"fail"`)
}

func TestBuildFailureBody(t *testing.T) {
	r := TestResult{
		Message: "one or more assertions failed",
		Assertions: []AssertionResult{
			{Type: "expression", Input: "__exitCode == 0", Passed: true},
			{Type: "contains", Input: "hello", Passed: false, Message: "not found in stdout"},
		},
	}

	body := buildFailureBody(r)
	assert.Contains(t, body, "one or more assertions failed")
	assert.Contains(t, body, "Failed assertions:")
	assert.Contains(t, body, "[contains] hello: not found in stdout")
	// Passing assertion should not appear in failure body
	assert.NotContains(t, body, "__exitCode == 0")
}

func TestRunnerGlobalTimeout(t *testing.T) {
	tmpDir := t.TempDir()
	solutionPath := createTestSolution(t, tmpDir, "timeout-sol")

	// Create a builder that blocks until context is cancelled
	builder := func(ioStreams *terminal.IOStreams, exitFunc func(code int)) *cobra.Command {
		cmd := &cobra.Command{Use: "scafctl", SilenceUsage: true}
		runCmd := &cobra.Command{
			Use:                "run",
			DisableFlagParsing: true,
			RunE: func(cmd *cobra.Command, _ []string) error {
				<-cmd.Context().Done()
				return cmd.Context().Err()
			},
		}
		cmd.AddCommand(runCmd)
		return cmd
	}

	ctx := context.Background()
	runner := &Runner{
		GlobalTimeout: 100 * time.Millisecond,
		TestTimeout:   50 * time.Millisecond,
		IOStreams:     &terminal.IOStreams{Out: os.Stdout, ErrOut: os.Stderr},
		NewCommand:    builder,
	}

	exitCodeZero := 0
	solutions := []SolutionTests{
		{
			SolutionName: "timeout-sol",
			FilePath:     solutionPath,
			Config:       &TestConfig{SkipBuiltins: SkipBuiltinsValue{All: true}},
			Cases: map[string]*TestCase{
				"slow-test": {
					Name:     "slow-test",
					Command:  []string{"run"},
					ExitCode: &exitCodeZero,
					Assertions: []Assertion{
						{Expression: "__exitCode == 0"},
					},
				},
			},
		},
	}

	results, err := runner.Run(ctx, solutions)
	require.NoError(t, err)
	require.Len(t, results, 1)
	// Test should fail or error due to timeout
	assert.NotEqual(t, StatusPass, results[0].Status)
}

// ── reportTable with progressShown tests ─────────────────────────────────────

func TestReportTable_ProgressShown_SkipsTableRows(t *testing.T) {
	results := []TestResult{
		{Solution: "sol", Test: "test-a", Status: StatusPass, Duration: 50 * time.Millisecond},
		{Solution: "sol", Test: "test-b", Status: StatusPass, Duration: 60 * time.Millisecond},
	}

	var buf bytes.Buffer
	err := reportTable(results, newTestOutputOpts(&buf, kvx.OutputFormatTable), false, 0, true)
	require.NoError(t, err)

	output := buf.String()
	// Should NOT contain the table header or per-test rows
	assert.NotContains(t, output, "Status")
	assert.NotContains(t, output, "Duration")
	assert.NotContains(t, output, "test-a")
	assert.NotContains(t, output, "test-b")
	// Should contain the summary line
	assert.Contains(t, output, "2 passed, 0 failed")
}

func TestReportTable_ProgressShown_ShowsFailures(t *testing.T) {
	results := []TestResult{
		{Solution: "sol", Test: "pass", Status: StatusPass, Duration: 50 * time.Millisecond},
		{
			Solution: "sol", Test: "fail", Status: StatusFail, Duration: 60 * time.Millisecond, Message: "exit code mismatch",
			Assertions: []AssertionResult{
				{Type: "exitCode", Input: "expected 1 got 0", Passed: false, Message: "exit code assertion failed"},
			},
		},
	}

	var buf bytes.Buffer
	err := reportTable(results, newTestOutputOpts(&buf, kvx.OutputFormatTable), false, 0, true)
	require.NoError(t, err)

	output := buf.String()
	assert.Contains(t, output, "Failures:")
	assert.Contains(t, output, "sol/fail: exit code mismatch")
	assert.Contains(t, output, "[exitCode] expected 1 got 0: exit code assertion failed")
	assert.Contains(t, output, "1 passed, 1 failed")
}

func TestReportTable_ProgressShown_ShowsSummary(t *testing.T) {
	results := []TestResult{
		{Solution: "sol", Test: "t1", Status: StatusPass, Duration: 10 * time.Millisecond},
		{Solution: "sol", Test: "t2", Status: StatusSkip},
	}

	var buf bytes.Buffer
	err := reportTable(results, newTestOutputOpts(&buf, kvx.OutputFormatTable), false, 500*time.Millisecond, true)
	require.NoError(t, err)

	output := buf.String()
	assert.Contains(t, output, "1 passed, 0 failed, 0 errors, 1 skipped (500ms)")
}

func TestReportTable_ProgressShown_VerboseAssertionCounts(t *testing.T) {
	results := []TestResult{
		{
			Solution: "sol", Test: "fail-test", Status: StatusFail, Duration: 50 * time.Millisecond,
			Message: "assertion failed",
			Assertions: []AssertionResult{
				{Passed: true},
				{Passed: false, Type: "expr", Input: "__exitCode == 0", Message: "got 1"},
				{Passed: true},
			},
		},
	}

	var buf bytes.Buffer
	err := reportTable(results, newTestOutputOpts(&buf, kvx.OutputFormatTable), true, 0, true)
	require.NoError(t, err)

	output := buf.String()
	assert.Contains(t, output, "Failures:")
	assert.Contains(t, output, "(2/3)")
}

func TestReportTable_NoProgress_FullTable(t *testing.T) {
	results := []TestResult{
		{Solution: "sol", Test: "test-x", Status: StatusPass, Duration: 100 * time.Millisecond},
	}

	var buf bytes.Buffer
	err := reportTable(results, newTestOutputOpts(&buf, kvx.OutputFormatTable), false, 0, false)
	require.NoError(t, err)

	output := buf.String()
	assert.Contains(t, output, "sol")
	assert.Contains(t, output, "test-x")
	assert.Contains(t, output, "PASS")
	assert.Contains(t, output, "1 passed")
}

// ── reportFailures tests ─────────────────────────────────────────────────────

func TestReportFailures_NoFailures(t *testing.T) {
	results := []TestResult{
		{Solution: "sol", Test: "pass", Status: StatusPass},
	}

	var buf strings.Builder
	reportFailures(results, &buf, false)
	assert.Empty(t, buf.String(), "no output expected when all tests pass")
}

func TestReportFailures_WithVerboseAssertionCounts(t *testing.T) {
	results := []TestResult{
		{
			Solution: "sol", Test: "fail", Status: StatusFail, Message: "boom",
			Assertions: []AssertionResult{
				{Passed: true},
				{Passed: false, Type: "regex", Input: "expected.*", Message: "no match"},
			},
		},
	}

	var buf strings.Builder
	reportFailures(results, &buf, true)

	output := buf.String()
	assert.Contains(t, output, "Failures:")
	assert.Contains(t, output, "sol/fail: boom (1/2)")
	assert.Contains(t, output, "[regex] expected.*: no match")
}

// ── reportSummaryLine tests ──────────────────────────────────────────────────

func TestReportSummaryLine(t *testing.T) {
	results := []TestResult{
		{Solution: "s", Test: "a", Status: StatusPass, Duration: 50 * time.Millisecond},
		{Solution: "s", Test: "b", Status: StatusFail, Duration: 30 * time.Millisecond},
		{Solution: "s", Test: "c", Status: StatusError, Duration: 10 * time.Millisecond},
		{Solution: "s", Test: "d", Status: StatusSkip},
	}

	output := formatSummaryText(results, 200*time.Millisecond)
	assert.Contains(t, output, "1 passed, 1 failed, 1 errors, 1 skipped (200ms)")
}

func TestReportSummaryLine_WallDurationOverride(t *testing.T) {
	results := []TestResult{
		{Solution: "s", Test: "a", Status: StatusPass, Duration: 50 * time.Millisecond},
	}

	output := formatSummaryText(results, 1*time.Second)
	// Wall duration (1s) should override summed duration (50ms)
	assert.Contains(t, output, "1.00s")
}

// ── Benchmarks ───────────────────────────────────────────────────────────────

func BenchmarkReportTable_Full(b *testing.B) {
	results := make([]TestResult, 20)
	for i := range results {
		results[i] = TestResult{
			Solution: "bench-sol",
			Test:     fmt.Sprintf("test-%d", i),
			Status:   StatusPass,
			Duration: time.Duration(i+1) * time.Millisecond,
		}
	}
	var buf bytes.Buffer
	opts := newTestOutputOpts(&buf, kvx.OutputFormatTable)
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		buf.Reset()
		_ = reportTable(results, opts, false, 500*time.Millisecond, false)
	}
}

func BenchmarkReportTable_ProgressShown(b *testing.B) {
	results := make([]TestResult, 20)
	for i := range results {
		results[i] = TestResult{
			Solution: "bench-sol",
			Test:     fmt.Sprintf("test-%d", i),
			Status:   StatusPass,
			Duration: time.Duration(i+1) * time.Millisecond,
		}
	}
	var buf bytes.Buffer
	opts := newTestOutputOpts(&buf, kvx.OutputFormatTable)
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		buf.Reset()
		_ = reportTable(results, opts, false, 500*time.Millisecond, true)
	}
}

// ── writeMocksFile tests ──────────────────────────────────────────────────────

func TestWriteMocksFile_RoundTrip(t *testing.T) {
	mocks := map[string]any{
		"api-data":  []any{"item1", "item2"},
		"api-count": float64(42),
	}

	path, err := writeMocksFile(mocks)
	require.NoError(t, err)
	defer os.Remove(path)

	// Read back and verify
	data, err := os.ReadFile(path)
	require.NoError(t, err)

	var loaded map[string]any
	require.NoError(t, json.Unmarshal(data, &loaded))

	assert.Equal(t, float64(42), loaded["api-count"])
	items, ok := loaded["api-data"].([]any)
	require.True(t, ok)
	assert.Len(t, items, 2)
}

func TestWriteMocksFile_EmptyMocks(t *testing.T) {
	path, err := writeMocksFile(map[string]any{})
	require.NoError(t, err)
	defer os.Remove(path)

	data, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, "{}", string(data))
}

func TestInputsToArgs_Nil(t *testing.T) {
	assert.Nil(t, inputsToArgs(nil))
}

func TestInputsToArgs_Empty(t *testing.T) {
	assert.Nil(t, inputsToArgs(map[string]string{}))
}

func TestInputsToArgs_Single(t *testing.T) {
	result := inputsToArgs(map[string]string{"env": "prod"})
	assert.Equal(t, []string{"-r", "env=prod"}, result)
}

func TestInputsToArgs_Multiple_Sorted(t *testing.T) {
	result := inputsToArgs(map[string]string{
		"region": "us-east-1",
		"env":    "staging",
		"app":    "myservice",
	})
	// Keys should be sorted alphabetically for deterministic output
	assert.Equal(t, []string{
		"-r", "app=myservice",
		"-r", "env=staging",
		"-r", "region=us-east-1",
	}, result)
}

func TestStartPerTestServices_HTTP(t *testing.T) {
	r := &Runner{}
	services := []ServiceConfig{
		{
			Name:       "test-api",
			Type:       "http",
			PortEnv:    "TEST_PORT",
			BaseURLEnv: "TEST_URL",
			Routes:     nil, // no routes needed for startup test
		},
	}

	env, stopFn, err := r.startPerTestServices(services)
	require.NoError(t, err)
	defer stopFn()

	assert.NotEmpty(t, env["TEST_PORT"])
	assert.Contains(t, env["TEST_URL"], "http://127.0.0.1:")
}

func TestStartPerTestServices_UnsupportedType(t *testing.T) {
	r := &Runner{}
	services := []ServiceConfig{
		{Name: "bad", Type: "grpc"},
	}

	_, _, err := r.startPerTestServices(services)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "unsupported type")
}

func TestStartPerTestServices_Empty(t *testing.T) {
	r := &Runner{}
	env, stopFn, err := r.startPerTestServices(nil)
	require.NoError(t, err)
	assert.Empty(t, env)
	assert.NotNil(t, stopFn) // no-op stop function is still returned
}
