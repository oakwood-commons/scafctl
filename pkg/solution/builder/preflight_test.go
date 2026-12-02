// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package builder

import (
	"context"
	"strings"
	"testing"

	"github.com/go-logr/logr"
	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/lint"
	"github.com/oakwood-commons/scafctl/pkg/provider/builtin"
	"github.com/oakwood-commons/scafctl/pkg/provider/official"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRunPreflight_LintErrors_BlockBuild(t *testing.T) {
	t.Parallel()

	// A solution with no resolvers and no workflow triggers the
	// "empty-solution" lint error.
	sol := &solution.Solution{}
	sol.ApplyDefaults()

	result, err := RunPreflight(context.Background(), sol, "test.yaml", PreflightOptions{
		SkipTests: true,
		Logger:    logr.Discard(),
	})

	require.NoError(t, err)
	assert.True(t, result.Blocked, "build should be blocked when lint has errors")
	assert.NotNil(t, result.LintResult)
	assert.NotEmpty(t, result.LintResult.Findings, "lint should report at least one finding")
	assert.Contains(t, strings.Join(result.Messages, "\n"), "  empty-solution", "a blocked build lists each lint error by rule")
}

func TestRunPreflight_LintErrors_IgnorePreflight(t *testing.T) {
	t.Parallel()

	sol := &solution.Solution{}
	sol.ApplyDefaults()

	result, err := RunPreflight(context.Background(), sol, "test.yaml", PreflightOptions{
		SkipTests:       true,
		IgnorePreflight: true,
		Logger:          logr.Discard(),
	})

	require.NoError(t, err)
	assert.False(t, result.Blocked, "build should not be blocked when --ignore-preflight is set")
	assert.NotEmpty(t, result.LintResult.Findings,
		"lint errors should still be reported")
	assert.Contains(t, result.Messages[0], "ignored, preflight errors overridden")
}

func TestRunPreflight_SkipLint(t *testing.T) {
	t.Parallel()

	sol := &solution.Solution{}
	sol.ApplyDefaults()

	result, err := RunPreflight(context.Background(), sol, "test.yaml", PreflightOptions{
		SkipLint:  true,
		SkipTests: true,
		Logger:    logr.Discard(),
	})

	require.NoError(t, err)
	assert.False(t, result.Blocked)
	assert.Nil(t, result.LintResult)
	assert.Contains(t, result.Messages[0], "lint: skipped")
}

func TestRunPreflight_SkipTests(t *testing.T) {
	t.Parallel()

	sol := &solution.Solution{}
	sol.ApplyDefaults()

	result, err := RunPreflight(context.Background(), sol, "test.yaml", PreflightOptions{
		SkipLint:  true,
		SkipTests: true,
		Logger:    logr.Discard(),
	})

	require.NoError(t, err)
	assert.True(t, result.TestsPassed)
	assert.Contains(t, result.Messages[1], "tests: skipped")
}

func TestRunPreflight_NoTests_Defined(t *testing.T) {
	t.Parallel()

	sol := &solution.Solution{}
	sol.ApplyDefaults()

	result, err := RunPreflight(context.Background(), sol, "test.yaml", PreflightOptions{
		SkipLint: true,
		Logger:   logr.Discard(),
	})

	require.NoError(t, err)
	assert.True(t, result.TestsPassed)
	assert.Contains(t, result.Messages[1], "tests: no tests defined")
}

func TestRunPreflight_LintClean(t *testing.T) {
	t.Parallel()

	// Create a minimal valid solution to pass lint.
	sol := buildMinimalValidSolution(t)

	reg, regErr := builtin.DefaultRegistry(context.Background())
	require.NoError(t, regErr)
	result, err := RunPreflight(context.Background(), sol, "test.yaml", PreflightOptions{
		SkipTests: true,
		Registry:  reg,
		Logger:    logr.Discard(),
	})

	require.NoError(t, err)
	assert.False(t, result.Blocked)
	assert.NotNil(t, result.LintResult)
	assert.Equal(t, 0, result.LintResult.ErrorCount)
}

func TestRunPreflight_OfficialProvidersFromContext(t *testing.T) {
	t.Parallel()

	newSol := func(t *testing.T) *solution.Solution {
		t.Helper()
		sol := &solution.Solution{}
		require.NoError(t, sol.FromYAML([]byte(`apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: preflight-official
  version: 1.0.0
spec:
  resolvers:
    tf:
      resolve:
        with:
          - provider: terraform
`)))
		return sol
	}
	officialReg := official.NewRegistryFrom([]official.Provider{{Name: "terraform", DefaultVersion: ">=1.0.0"}})

	tests := []struct {
		name        string
		ctx         context.Context
		wantBlocked bool
	}{
		{name: "official registry on ctx resolves the short name", ctx: official.WithRegistry(context.Background(), officialReg)},
		{name: "no official registry on ctx reports missing-provider", ctx: context.Background(), wantBlocked: true},
		{
			// Lint ignores the machine setting; build's dependency step
			// (providerdeps.Effective) enforces it instead.
			name: "disabled official catalog does not affect lint",
			ctx: config.WithConfig(official.WithRegistry(context.Background(), officialReg),
				&config.Config{Settings: config.Settings{DisableOfficialCatalog: true}}),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			reg, err := builtin.DefaultRegistry(context.Background())
			require.NoError(t, err)

			result, err := RunPreflight(tt.ctx, newSol(t), "test.yaml", PreflightOptions{
				SkipTests: true,
				Registry:  reg,
				Logger:    logr.Discard(),
			})
			require.NoError(t, err)
			assert.Equal(t, tt.wantBlocked, result.Blocked, strings.Join(result.Messages, "\n"))
			hasMissing := false
			for _, f := range result.LintResult.Findings {
				if f.RuleName == "missing-provider" {
					hasMissing = true
				}
			}
			assert.Equal(t, tt.wantBlocked, hasMissing)
		})
	}
}

func TestRunPreflight_Strict(t *testing.T) {
	t.Parallel()

	const undeclared = `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: preflight-strict
  version: 1.0.0
spec:
  resolvers:
    tf:
      resolve:
        with:
          - provider: terraform
`
	const declared = `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: preflight-strict
  version: 1.0.0
bundle:
  plugins:
    - name: terraform
      kind: provider
      version: "^1.0.0"
spec:
  resolvers:
    tf:
      resolve:
        with:
          - provider: terraform
`
	officialReg := official.NewRegistryFrom([]official.Provider{{Name: "terraform", DefaultVersion: "latest"}})
	ctx := official.WithRegistry(context.Background(), officialReg)

	tests := []struct {
		name        string
		yaml        string
		strict      bool
		wantBlocked bool
	}{
		{name: "undeclared official provider passes without strict", yaml: undeclared},
		{name: "undeclared official provider blocks under strict", yaml: undeclared, strict: true, wantBlocked: true},
		{name: "declared official provider passes under strict", yaml: declared, strict: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			sol := &solution.Solution{}
			require.NoError(t, sol.FromYAML([]byte(tt.yaml)))
			reg, err := builtin.DefaultRegistry(context.Background())
			require.NoError(t, err)

			result, err := RunPreflight(ctx, sol, "test.yaml", PreflightOptions{
				SkipTests: true,
				Strict:    tt.strict,
				Registry:  reg,
				Logger:    logr.Discard(),
			})
			require.NoError(t, err)
			messages := strings.Join(result.Messages, "\n")
			assert.Equal(t, tt.wantBlocked, result.Blocked, messages)
			if tt.wantBlocked {
				assert.Contains(t, messages, "missing-provider")
				assert.Contains(t, messages, "strict mode: official provider 'terraform' must be declared")
			}
		})
	}
}

func TestRunPreflight_AllSkipped_NotBlocked(t *testing.T) {
	t.Parallel()

	sol := &solution.Solution{}
	sol.ApplyDefaults()

	result, err := RunPreflight(context.Background(), sol, "test.yaml", PreflightOptions{
		SkipLint:  true,
		SkipTests: true,
		Logger:    logr.Discard(),
	})

	require.NoError(t, err)
	assert.False(t, result.Blocked)
	assert.Len(t, result.Messages, 2)
}

func TestRunPreflight_LintWarnings_NotBlocked(t *testing.T) {
	t.Parallel()

	// Construct a result scenario: warnings only don't block.
	// We test the logic by running with a valid solution that may produce warnings.
	sol := buildMinimalValidSolution(t)

	reg, regErr := builtin.DefaultRegistry(context.Background())
	require.NoError(t, regErr)
	result, err := RunPreflight(context.Background(), sol, "test.yaml", PreflightOptions{
		SkipTests: true,
		Registry:  reg,
		Logger:    logr.Discard(),
	})

	require.NoError(t, err)
	assert.False(t, result.Blocked, "warnings should not block the build")
}

func TestRunPreflight_NilLogger(t *testing.T) {
	t.Parallel()

	sol := &solution.Solution{}
	sol.ApplyDefaults()

	// Zero-value logr.Logger (no sink) should not panic.
	result, err := RunPreflight(context.Background(), sol, "test.yaml", PreflightOptions{
		SkipTests: true,
	})

	require.NoError(t, err)
	assert.True(t, result.Blocked, "empty solution should still block")
}

func TestRunPreflight_EmptyBinaryPath_TestsDefined(t *testing.T) {
	t.Parallel()

	yaml := `
apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: test-solution
  version: 1.0.0
spec:
  resolvers:
    greeting:
      value: hello
  testing:
    cases:
      basic:
        resolvers:
          greeting: world
`
	var sol solution.Solution
	err := sol.LoadFromBytes([]byte(yaml))
	require.NoError(t, err)

	result, err := RunPreflight(context.Background(), &sol, "test.yaml", PreflightOptions{
		SkipLint:   true,
		BinaryPath: "", // Empty -- should report "skipped (no binary path)"
		Logger:     logr.Discard(),
	})

	require.NoError(t, err)
	assert.True(t, result.TestsPassed)
	assert.Contains(t, result.Messages[1], "tests: skipped (no binary path)")
}

func TestCountBySeverity_Empty(t *testing.T) {
	t.Parallel()

	assert.Equal(t, 0, countBySeverity(nil, lint.SeverityError))
	assert.Equal(t, 0, countBySeverity([]*lint.Finding{}, lint.SeverityWarning))
}

func TestCountBySeverity_Mixed(t *testing.T) {
	t.Parallel()

	findings := []*lint.Finding{
		{Severity: lint.SeverityError},
		{Severity: lint.SeverityWarning},
		{Severity: lint.SeverityError},
		{Severity: lint.SeverityWarning},
		{Severity: lint.SeverityWarning},
	}

	assert.Equal(t, 2, countBySeverity(findings, lint.SeverityError))
	assert.Equal(t, 3, countBySeverity(findings, lint.SeverityWarning))
}

func TestLintErrorLines(t *testing.T) {
	t.Parallel()

	assert.Empty(t, lintErrorLines(nil))
	assert.Equal(t, []string{
		"  missing-provider at resolvers.app: provider \"x\" is not declared",
		"  empty-solution: solution is empty",
	}, lintErrorLines([]*lint.Finding{
		{Severity: lint.SeverityError, RuleName: "missing-provider", Location: "resolvers.app", Message: `provider "x" is not declared`},
		{Severity: lint.SeverityWarning, RuleName: "unused-resolver", Location: "resolvers.b", Message: "unused"},
		{Severity: lint.SeverityError, RuleName: "empty-solution", Message: "solution is empty"},
	}))
}

// buildMinimalValidSolution creates a solution that passes lint with zero errors.
func buildMinimalValidSolution(t *testing.T) *solution.Solution {
	t.Helper()

	yaml := `
apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: test-solution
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
	var sol solution.Solution
	err := sol.LoadFromBytes([]byte(yaml))
	require.NoError(t, err)

	// Verify it passes lint (with the builtin registry so the 'static' provider
	// resolves) so the test is meaningful.
	reg, regErr := builtin.DefaultRegistry(context.Background())
	require.NoError(t, regErr)
	lintResult := lint.Solution(&sol, "test.yaml", reg)
	require.Equal(t, 0, lintResult.ErrorCount,
		"test fixture should pass lint; findings: %v", lintResult.Findings)

	return &sol
}

func BenchmarkRunPreflight(b *testing.B) {
	yaml := `
apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: bench-solution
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
	var sol solution.Solution
	if err := sol.LoadFromBytes([]byte(yaml)); err != nil {
		b.Fatal(err)
	}

	ctx := context.Background()
	opts := PreflightOptions{
		SkipTests: true,
		Logger:    logr.Discard(),
	}

	b.ReportAllocs()
	b.ResetTimer()

	for b.Loop() {
		_, _ = RunPreflight(ctx, &sol, "bench.yaml", opts)
	}
}
