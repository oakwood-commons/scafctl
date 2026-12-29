// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package run

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/oakwood-commons/scafctl/pkg/cmd/flags"
	"github.com/oakwood-commons/scafctl/pkg/logger"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/provider/builtin/parameterprovider"
	"github.com/oakwood-commons/scafctl/pkg/resolver"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/solution/execute"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// solutionValidationFailWithWorkflow has a resolver that produces a usable value
// but fails a validation rule, plus a workflow action that echoes a produced
// value. It exercises the warn-vs-fatal branch in `run solution` / `run action`:
// under a fatal policy the workflow never runs; under warn it does.
const solutionValidationFailWithWorkflow = `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: validation-policy-workflow
  version: 1.0.0
spec:
  resolvers:
    good:
      type: string
      resolve:
        with:
          - provider: static
            inputs:
              value: "i-resolved"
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
      echo:
        provider: static
        inputs:
          value:
            expr: '_.good'
`

func testRegistryWithValidationAndWorkflow(t *testing.T) *provider.Registry {
	t.Helper()
	// The static + validation providers are sufficient for this fixture; reuse
	// the shared helper to avoid drift.
	return testRegistryWithValidation(t)
}

func newSolutionOptionsForPolicy(t *testing.T, solutionPath string, stdout, stderr *bytes.Buffer, format string) *SolutionOptions {
	t.Helper()
	streams := &terminal.IOStreams{In: nil, Out: stdout, ErrOut: stderr}
	cliParams := settings.NewCliParams()
	cliParams.ExitOnError = false

	return &SolutionOptions{
		sharedResolverOptions: sharedResolverOptions{
			IOStreams:               streams,
			CliParams:               cliParams,
			File:                    solutionPath,
			KvxOutputFlags:          flags.KvxOutputFlags{Output: format},
			ResolverTimeout:         30 * time.Second,
			PhaseTimeout:            5 * time.Minute,
			registry:                testRegistryWithValidationAndWorkflow(t),
			ValidationPolicyDefault: settings.ValidationError,
		},
		ActionTimeout: 30 * time.Second,
	}
}

// TestSolutionOptions_Run_ValidationPolicy_ErrorIsFatal verifies that the
// default fatal policy for `run solution` aborts before the workflow runs and
// emits a structured failure envelope that still carries the resolved values.
func TestSolutionOptions_Run_ValidationPolicy_ErrorIsFatal(t *testing.T) {
	t.Parallel()

	solutionPath := filepath.Join(t.TempDir(), "solution.yaml")
	require.NoError(t, os.WriteFile(solutionPath, []byte(solutionValidationFailWithWorkflow), 0o600))

	var stdout, stderr bytes.Buffer
	opts := newSolutionOptionsForPolicy(t, solutionPath, &stdout, &stderr, "json")

	ctx := logger.WithLogger(context.Background(), logger.Get(0))
	ctx = writer.WithWriter(ctx, writer.New(opts.IOStreams, opts.CliParams))
	err := opts.Run(ctx)

	require.Error(t, err, "fatal policy must exit non-zero on validation failure")

	decoded := decodeStructured(t, "json", stdout.Bytes())
	assert.Equal(t, execute.StatusFailed, decoded[execute.StatusFieldKey],
		"fatal envelope must carry the failed status")
	assert.NotEmpty(t, decoded[execute.DiagnosticsFieldKey],
		"fatal envelope must carry diagnostics")

	resolvers, ok := decoded[execute.ResolversFieldKey].(map[string]any)
	require.True(t, ok, "fatal envelope must embed the partial resolvers map")
	assert.Equal(t, "i-resolved", resolvers["good"],
		"successfully resolved values must be preserved in the failure envelope")
}

// TestSolutionOptions_Run_ValidationPolicy_WarnContinuesToWorkflow verifies that
// the warn policy softens a validation-only failure: the workflow still runs,
// the command exits zero, and the output carries diagnostics + resolvers.
func TestSolutionOptions_Run_ValidationPolicy_WarnContinuesToWorkflow(t *testing.T) {
	t.Parallel()

	solutionPath := filepath.Join(t.TempDir(), "solution.yaml")
	require.NoError(t, os.WriteFile(solutionPath, []byte(solutionValidationFailWithWorkflow), 0o600))

	var stdout, stderr bytes.Buffer
	opts := newSolutionOptionsForPolicy(t, solutionPath, &stdout, &stderr, "json")
	opts.OnValidationError = "warn"

	ctx := logger.WithLogger(context.Background(), logger.Get(0))
	ctx = writer.WithWriter(ctx, writer.New(opts.IOStreams, opts.CliParams))
	err := opts.Run(ctx)

	require.NoError(t, err, "warn policy must not abort on a validation-only failure")

	decoded := decodeStructured(t, "json", stdout.Bytes())
	assert.NotEmpty(t, decoded[execute.DiagnosticsFieldKey],
		"warn output must surface the validation diagnostics")
	resolvers, ok := decoded[execute.ResolversFieldKey].(map[string]any)
	require.True(t, ok, "warn output must embed the resolvers map")
	assert.Equal(t, "i-resolved", resolvers["good"])
	assert.Contains(t, stderr.String(), "bad must be longer",
		"the validation diagnostic must still be reported on stderr")
}

func newActionOptionsForPolicy(t *testing.T, solutionPath string, stdout, stderr *bytes.Buffer, format string) *ActionOptions {
	t.Helper()
	streams := &terminal.IOStreams{In: nil, Out: stdout, ErrOut: stderr}
	cliParams := settings.NewCliParams()
	cliParams.ExitOnError = false

	return &ActionOptions{
		sharedResolverOptions: sharedResolverOptions{
			IOStreams:               streams,
			CliParams:               cliParams,
			File:                    solutionPath,
			KvxOutputFlags:          flags.KvxOutputFlags{Output: format},
			ResolverTimeout:         30 * time.Second,
			PhaseTimeout:            5 * time.Minute,
			registry:                testRegistryWithValidationAndWorkflow(t),
			ValidationPolicyDefault: settings.ValidationError,
		},
		ActionTimeout: 30 * time.Second,
	}
}

// TestActionOptions_Run_ValidationPolicy_ErrorIsFatal verifies that `run action`
// defaults to a fatal validation policy: a validation-only failure aborts before
// any action runs and emits a structured failure envelope carrying the partial
// resolved values.
func TestActionOptions_Run_ValidationPolicy_ErrorIsFatal(t *testing.T) {
	t.Parallel()

	solutionPath := filepath.Join(t.TempDir(), "solution.yaml")
	require.NoError(t, os.WriteFile(solutionPath, []byte(solutionValidationFailWithWorkflow), 0o600))

	var stdout, stderr bytes.Buffer
	opts := newActionOptionsForPolicy(t, solutionPath, &stdout, &stderr, "json")

	ctx := logger.WithLogger(context.Background(), logger.Get(0))
	ctx = writer.WithWriter(ctx, writer.New(opts.IOStreams, opts.CliParams))
	err := opts.Run(ctx)

	require.Error(t, err, "run action must default to a fatal validation policy")

	decoded := decodeStructured(t, "json", stdout.Bytes())
	assert.Equal(t, execute.StatusFailed, decoded[execute.StatusFieldKey])
	resolvers, ok := decoded[execute.ResolversFieldKey].(map[string]any)
	require.True(t, ok, "fatal envelope must embed the partial resolvers map")
	assert.Equal(t, "i-resolved", resolvers["good"])
}

// TestActionOptions_Run_ValidationPolicy_WarnContinuesToWorkflow verifies parity
// with `run solution`: under warn, a validation-only failure is non-fatal, the
// action still runs, the command exits zero, and the output carries diagnostics
// plus the resolved values.
func TestActionOptions_Run_ValidationPolicy_WarnContinuesToWorkflow(t *testing.T) {
	t.Parallel()

	solutionPath := filepath.Join(t.TempDir(), "solution.yaml")
	require.NoError(t, os.WriteFile(solutionPath, []byte(solutionValidationFailWithWorkflow), 0o600))

	var stdout, stderr bytes.Buffer
	opts := newActionOptionsForPolicy(t, solutionPath, &stdout, &stderr, "json")
	opts.OnValidationError = "warn"

	ctx := logger.WithLogger(context.Background(), logger.Get(0))
	ctx = writer.WithWriter(ctx, writer.New(opts.IOStreams, opts.CliParams))
	err := opts.Run(ctx)

	require.NoError(t, err, "warn policy must not abort run action on a validation-only failure")

	decoded := decodeStructured(t, "json", stdout.Bytes())
	assert.NotEmpty(t, decoded[execute.DiagnosticsFieldKey],
		"warn output must surface the validation diagnostics")
	resolvers, ok := decoded[execute.ResolversFieldKey].(map[string]any)
	require.True(t, ok, "warn output must embed the resolvers map")
	assert.Equal(t, "i-resolved", resolvers["good"])
	assert.Contains(t, stderr.String(), "bad must be longer",
		"the validation diagnostic must still be reported on stderr")
}

// TestResolverOptions_Run_ValidationPolicy_IgnoreSkipsPhase verifies that
// `--on-validation-error ignore` skips the validation phase entirely for
// `run resolver`: values are emitted, the command exits zero, and NO validation
// diagnostics are produced (unlike warn, which reports them).
func TestResolverOptions_Run_ValidationPolicy_IgnoreSkipsPhase(t *testing.T) {
	t.Parallel()

	solutionPath := filepath.Join(t.TempDir(), "solution.yaml")
	require.NoError(t, os.WriteFile(solutionPath, []byte(failingValidationSolution), 0o600))

	var stdout, stderr bytes.Buffer
	opts := newResolverOptions(t, solutionPath, &stdout, &stderr)
	opts.OnValidationError = "ignore"

	ctx := logger.WithLogger(context.Background(), logger.Get(0))
	require.NoError(t, opts.Run(ctx), "ignore policy must not fail on a validation rule")

	decoded := decodeStructured(t, "json", stdout.Bytes())
	assert.Equal(t, "Bob", decoded["name"], "the resolved value must still be emitted")
	assert.NotContains(t, decoded, execute.StatusKey,
		"ignore must skip validation so no failure envelope is attached")
	assert.NotContains(t, stderr.String(), "name must be Alice",
		"ignore must not emit validation diagnostics")
}

// solutionCleanWithWorkflow resolves cleanly (no validation rule) and has a
// workflow action, used to prove that a prior warn run does not leak diagnostics
// into a later successful run on a reused options instance.
const solutionCleanWithWorkflow = `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: validation-policy-clean
  version: 1.0.0
spec:
  resolvers:
    good:
      type: string
      resolve:
        with:
          - provider: static
            inputs:
              value: "i-resolved"
  workflow:
    actions:
      echo:
        provider: static
        inputs:
          value:
            expr: '_.good'
`

// TestSolutionOptions_Run_ValidationPolicy_WarnStateResetBetweenRuns verifies
// that reusing a SolutionOptions instance does not leak warn diagnostics from an
// earlier non-fatal validation run into a later clean run's output envelope.
func TestSolutionOptions_Run_ValidationPolicy_WarnStateResetBetweenRuns(t *testing.T) {
	t.Parallel()

	warnPath := filepath.Join(t.TempDir(), "warn.yaml")
	require.NoError(t, os.WriteFile(warnPath, []byte(solutionValidationFailWithWorkflow), 0o600))
	cleanPath := filepath.Join(t.TempDir(), "clean.yaml")
	require.NoError(t, os.WriteFile(cleanPath, []byte(solutionCleanWithWorkflow), 0o600))

	var stdout, stderr bytes.Buffer
	opts := newSolutionOptionsForPolicy(t, warnPath, &stdout, &stderr, "json")
	opts.OnValidationError = "warn"

	ctx := logger.WithLogger(context.Background(), logger.Get(0))
	ctx = writer.WithWriter(ctx, writer.New(opts.IOStreams, opts.CliParams))

	// First run: validation-only failure captured as a warning.
	require.NoError(t, opts.Run(ctx))
	require.NotEmpty(t, decodeStructured(t, "json", stdout.Bytes())[execute.DiagnosticsFieldKey],
		"first (warn) run must carry diagnostics")

	// Second run on the SAME instance against a clean solution.
	stdout.Reset()
	stderr.Reset()
	opts.File = cleanPath
	require.NoError(t, opts.Run(ctx))

	decoded := decodeStructured(t, "json", stdout.Bytes())
	assert.NotContains(t, decoded, execute.DiagnosticsFieldKey,
		"clean re-run must not leak diagnostics from the prior warn run")
	assert.NotContains(t, decoded, execute.ResolversFieldKey,
		"clean re-run must not leak the prior run's resolvers map")
}

const multiRuleValidationSolution = `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: email-validator
  version: 1.0.0
spec:
  resolvers:
    email:
      type: string
      resolve:
        with:
          - provider: static
            inputs:
              value: "not-an-email.test"
      validate:
        with:
          - provider: validation
            inputs:
              match: "^[a-zA-Z0-9._%+-]+@[a-zA-Z0-9.-]+\\.[a-zA-Z]{2,}$"
              message: "Invalid email format"
          - provider: validation
            inputs:
              expression: "!__self.endsWith('.test')"
              message: "Test emails not allowed"
`

// TestResolverOptions_Run_UnwrapsMultiRuleValidationDiagnostics verifies that
// renderResolverDiagnostics unwraps AggregatedValidationError into a single
// resolver header with nested rule bullets, strips redundant "validation:"
// prefixes, and formats an embedder-aware remediation hint.
func TestResolverOptions_Run_UnwrapsMultiRuleValidationDiagnostics(t *testing.T) {
	t.Parallel()

	solutionPath := filepath.Join(t.TempDir(), "solution.yaml")
	require.NoError(t, os.WriteFile(solutionPath, []byte(multiRuleValidationSolution), 0o600))

	var stdout, stderr bytes.Buffer
	opts := newResolverOptions(t, solutionPath, &stdout, &stderr)
	opts.Output = "table"
	opts.CliParams.BinaryName = "mycli"
	opts.CliParams.NoColor = true

	ctx := logger.WithLogger(context.Background(), logger.Get(0))
	ctx = writer.WithWriter(ctx, writer.New(opts.IOStreams, opts.CliParams))
	require.NoError(t, opts.Run(ctx))

	errText := stderr.String()
	assert.Contains(t, errText, "[warn] 1 resolver(s) failed validation:")
	assert.Contains(t, errText, "  - email:\n")
	assert.Contains(t, errText, "    - Invalid email format\n")
	assert.Contains(t, errText, "    - Test emails not allowed\n")
	assert.NotContains(t, errText, `resolver "email" failed`)
	assert.NotContains(t, errText, "validation: Invalid email format")
	assert.NotContains(t, errText, "on stdout")
	assert.Contains(t, errText, "Hint: run 'mycli validate resolver' or pass --on-validation-error=error to exit non-zero")
	assert.NotContains(t, stdout.String(), "failed validation", "diagnostics must stay on stderr")
}

// TestResolverOptions_Run_InteractiveTTYDiagnosticsAfterTable verifies that
// when both stdout and stderr are interactive TTYs, diagnostics render after
// the table and still render if writeResolverOutput fails.
func TestResolverOptions_Run_InteractiveTTYDiagnosticsAfterTable(t *testing.T) {
	t.Parallel()

	solutionPath := filepath.Join(t.TempDir(), "solution.yaml")
	require.NoError(t, os.WriteFile(solutionPath, []byte(multiRuleValidationSolution), 0o600))

	t.Run("diagnostics render after table on interactive TTY", func(t *testing.T) {
		t.Parallel()
		var combined bytes.Buffer
		opts := newResolverOptions(t, solutionPath, &combined, &combined)
		opts.Output = "table"
		opts.CliParams.NoColor = true
		opts.isTTYStreamsFn = func(*terminal.IOStreams) bool { return true }

		ctx := logger.WithLogger(context.Background(), logger.Get(0))
		ctx = writer.WithWriter(ctx, writer.New(opts.IOStreams, opts.CliParams))
		require.NoError(t, opts.Run(ctx))

		out := combined.String()
		tableIdx := strings.Index(out, "not-an-email.test")
		diagIdx := strings.Index(out, "1 resolver(s) failed validation:")
		require.NotEqual(t, -1, tableIdx, "table must render value:\n%s", out)
		require.NotEqual(t, -1, diagIdx, "diagnostics must render:\n%s", out)
		assert.Greater(t, diagIdx, tableIdx, "TTY diagnostics must appear after the table:\n%s", out)
	})

	t.Run("diagnostics still render when writeResolverOutput errors", func(t *testing.T) {
		t.Parallel()
		var stdout, stderr bytes.Buffer
		streams := &terminal.IOStreams{In: nil, Out: &stdout, ErrOut: &stderr}
		cliParams := settings.NewCliParams()
		cliParams.ExitOnError = false
		cliParams.NoColor = true

		opts := &ResolverOptions{
			sharedResolverOptions: sharedResolverOptions{
				IOStreams:               streams,
				CliParams:               cliParams,
				File:                    solutionPath,
				KvxOutputFlags:          flags.KvxOutputFlags{Output: "table", Expression: "invalid("},
				ResolverTimeout:         30 * time.Second,
				PhaseTimeout:            5 * time.Minute,
				registry:                testRegistryWithValidation(t),
				ValidationPolicyDefault: settings.ValidationWarn,
				isTTYStreamsFn:          func(*terminal.IOStreams) bool { return true },
			},
		}

		ctx := logger.WithLogger(context.Background(), logger.Get(0))
		ctx = writer.WithWriter(ctx, writer.New(streams, cliParams))
		err := opts.Run(ctx)
		require.Error(t, err)
		assert.Contains(t, stderr.String(), "1 resolver(s) failed validation:")
		assert.Contains(t, stderr.String(), "Invalid email format")
	})
}

const conditionalSkippedSolution = `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: conditional-skipped
  version: 1.0.0
spec:
  resolvers:
    environment:
      type: string
      resolve:
        with:
          - provider: parameter
            inputs:
              key: env
              default: development
    prod_secrets:
      when:
        expr: "_.environment == 'production'"
      type: string
      resolve:
        with:
          - provider: static
            inputs:
              value: "prod-secret-value"
`

// TestResolverOptions_Run_ConditionalSkippedShowExecution verifies that
// --show-execution records status: "skipped" and the scheduled phase for
// condition-skipped resolvers while keeping them absent from the resolved values.
func TestResolverOptions_Run_ConditionalSkippedShowExecution(t *testing.T) {
	t.Parallel()

	solutionPath := filepath.Join(t.TempDir(), "solution.yaml")
	require.NoError(t, os.WriteFile(solutionPath, []byte(conditionalSkippedSolution), 0o600))

	reg := testRegistryWithValidation(t)
	require.NoError(t, reg.Register(parameterprovider.NewParameterProvider()))

	var stdout, stderr bytes.Buffer
	opts := newResolverOptions(t, solutionPath, &stdout, &stderr)
	opts.registry = reg
	opts.ShowExecution = true

	ctx := logger.WithLogger(context.Background(), logger.Get(0))
	require.NoError(t, opts.Run(ctx))

	decoded := decodeStructured(t, "json", stdout.Bytes())
	assert.Equal(t, "development", decoded["environment"])
	assert.NotContains(t, decoded, "prod_secrets", "skipped resolver must stay absent from _/output values")

	execMeta, ok := decoded["__execution"].(map[string]any)
	require.True(t, ok)
	resolversMeta, ok := execMeta["resolvers"].(map[string]any)
	require.True(t, ok)
	prodMeta, ok := resolversMeta["prod_secrets"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "skipped", prodMeta["status"])
	assert.Equal(t, float64(2), prodMeta["phase"])
}

func TestRenderResolverDiagnostics_EdgeCases(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		err      error
		wantSubs []string
		noSubs   []string
	}{
		{
			name: "AggregatedValidationError with CustomMessage",
			err: &resolver.AggregatedValidationError{
				ResolverName:  "port",
				CustomMessage: "port must be high",
				Failures:      []resolver.ValidationFailure{{Message: "validation: ignored"}},
			},
			wantSubs: []string{"[warn] 1 resolver(s) failed validation:", "  - port: port must be high", "Hint: run 'mycli workflow validate resolver' or pass --on-validation-error=error to exit non-zero"},
			noSubs:   []string{"ignored"},
		},
		{
			name: "bare AggregatedValidationError with zero failures",
			err: &resolver.AggregatedValidationError{
				ResolverName: "emptyVal",
			},
			wantSubs: []string{"  - emptyVal: validation failed"},
		},
		{
			name: "AggregatedDeferredValidationError single and multi-rule",
			err: &resolver.AggregatedDeferredValidationError{
				Failures: []resolver.DeferredValidationFailure{
					{
						ResolverName: "region",
						Failures:     []resolver.ValidationFailure{{Message: "validation: regions must differ"}},
					},
					{
						ResolverName: "cidr",
						Failures: []resolver.ValidationFailure{
							{Message: "validation: cidr too broad"},
							{Message: "validation: overlaps vpc"},
						},
					},
				},
			},
			wantSubs: []string{
				"[warn] 2 resolver(s) failed validation:",
				"  - region: regions must differ",
				"  - cidr:",
				"    - cidr too broad",
				"    - overlaps vpc",
			},
			noSubs: []string{"validation: regions", "validation: cidr", "validation: overlaps"},
		},
		{
			name: "stacked resolver prefixes stripped on hard failure",
			err: &resolver.AggregatedExecutionError{
				Errors: []*resolver.FailedResolver{
					{
						ResolverName: "bad",
						Phase:        1,
						Err:          errors.New(`resolver "bad" failed: resolver "bad" failed in resolve phase: boom`),
					},
				},
			},
			wantSubs: []string{"[warn] 1 resolver(s) failed:", "  - bad: failed in resolve phase: boom"},
			noSubs:   []string{`resolver "bad"`, "Hint:"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var stdout, stderr bytes.Buffer
			streams := &terminal.IOStreams{Out: &stdout, ErrOut: &stderr}
			cliParams := settings.NewCliParams()
			cliParams.BinaryName = "mycli"
			cliParams.CommandPrefix = []string{"workflow"}
			cliParams.NoColor = true

			opts := &ResolverOptions{
				sharedResolverOptions: sharedResolverOptions{
					IOStreams:        streams,
					CliParams:        cliParams,
					validationPolicy: settings.ValidationWarn,
				},
			}
			ctx := writer.WithWriter(context.Background(), writer.New(streams, cliParams))
			opts.renderResolverDiagnostics(ctx, tc.err)

			got := stderr.String()
			for _, sub := range tc.wantSubs {
				assert.Contains(t, got, sub)
			}
			for _, no := range tc.noSubs {
				assert.NotContains(t, got, no)
			}
			assert.Empty(t, stdout.String())
		})
	}
}
