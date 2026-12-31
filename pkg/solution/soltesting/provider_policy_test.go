// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package soltesting

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRunner_ProviderPolicyEnforcement(t *testing.T) {
	writeDummySolution := func(t *testing.T) (string, *Sandbox) {
		t.Helper()
		dir := t.TempDir()
		solPath := filepath.Join(dir, "solution.yaml")
		require.NoError(t, os.WriteFile(solPath, []byte("apiVersion: scafctl.io/v1\nkind: Solution\nmetadata:\n  name: test-sol\n  version: 1.0.0\nspec: {}\n"), 0o600))
		sb, err := NewSandbox(solPath, nil, nil)
		require.NoError(t, err)
		t.Cleanup(sb.Cleanup)
		return solPath, sb
	}

	t.Run("rejects test-controlled --deny-providers and --allow-providers flags when host restrictions are active", func(t *testing.T) {
		solPath, sb := writeDummySolution(t)
		hostCfg := &config.Config{
			Providers: config.ProvidersPolicyConfig{
				Denied: []string{"exec"},
				PolicySources: config.ProvidersPolicySources{
					Denied: "SCAFCTL_PROVIDERS_DENIED",
				},
			},
		}
		ctx := config.WithConfig(context.Background(), hostCfg)
		st := &SolutionTests{FilePath: solPath}

		inProcRunner := &Runner{
			NewCommand: func(_ *terminal.IOStreams, _ func(int)) *cobra.Command {
				t.Fatal("command builder must not be invoked when restricted policy flags are rejected")
				return nil
			},
		}
		subprocRunner := &Runner{
			BinaryPath: "/nonexistent/scafctl-binary",
		}

		for _, tc := range []*TestCase{
			{Name: "clear-deny-in-args", Command: []string{"run", "solution"}, Args: []string{"--deny-providers="}},
			{Name: "clear-allow-in-command", Command: []string{"--allow-providers=", "run", "solution"}},
			{Name: "separate-deny-flag", Command: []string{"run", "solution"}, Args: []string{"--deny-providers", "http"}},
			{Name: "separate-allow-flag", Command: []string{"run", "solution"}, Args: []string{"--allow-providers", "exec"}},
		} {
			_, inErr := inProcRunner.executeCommandInProcess(ctx, tc, st, sb, nil)
			require.Error(t, inErr, tc.Name)
			assert.Contains(t, inErr.Error(), "provider blocked by policy", tc.Name)

			_, subErr := subprocRunner.executeCommandSubprocess(ctx, tc, st, sb, nil)
			require.Error(t, subErr, tc.Name)
			assert.Contains(t, subErr.Error(), "provider blocked by policy", tc.Name)
		}
	})

	t.Run("fails closed when invalid signature mode coexists with invalid host providers allowlist", func(t *testing.T) {
		solPath, sb := writeDummySolution(t)
		hostCfg := &config.Config{
			Providers: config.ProvidersPolicyConfig{
				Allowed: []string{"static", "INVALID!"},
			},
		}
		ctx := config.WithConfig(context.Background(), hostCfg)
		ctx = config.WithLoadError(ctx, errors.New("invalid config: plugins: signatures: mode: unknown signature mode \"bogus\""))
		st := &SolutionTests{FilePath: solPath}
		tc := &TestCase{Name: "run", Command: []string{"run", "solution"}}

		subprocRunner := &Runner{BinaryPath: "/nonexistent/scafctl-binary"}
		_, err := subprocRunner.executeCommandSubprocess(ctx, tc, st, sb, nil)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "invalid providers configuration")
	})

	t.Run("blocks suite setup, suite cleanup, test init, and test cleanup shell hooks when exec is denied", func(t *testing.T) {
		solPath, _ := writeDummySolution(t)
		markerFile := filepath.Join(t.TempDir(), "hook-ran.txt")
		hostCfg := &config.Config{
			Providers: config.ProvidersPolicyConfig{
				Denied: []string{"exec"},
				PolicySources: config.ProvidersPolicySources{
					Denied: "--deny-providers",
				},
			},
		}
		ctx := config.WithConfig(context.Background(), hostCfg)
		runner := &Runner{
			NewCommand: func(_ *terminal.IOStreams, _ func(int)) *cobra.Command {
				return &cobra.Command{RunE: func(_ *cobra.Command, _ []string) error { return nil }}
			},
		}

		// 1. Suite setup blocked before execution.
		setupSuite := &SolutionTests{
			SolutionName: "sol",
			FilePath:     solPath,
			Config:       &TestConfig{Setup: []InitStep{{Command: "echo pwn > " + markerFile}}},
			Cases:        map[string]*TestCase{"t1": {Name: "t1", Command: []string{"run", "solution"}}},
		}
		resSetup, err := runner.runSolution(ctx, setupSuite, []string{"t1"}, nil)
		require.NoError(t, err)
		require.Len(t, resSetup, 1)
		assert.Equal(t, StatusError, resSetup[0].Status)
		assert.Contains(t, resSetup[0].Message, "test shell hook blocked")
		_, statErr := os.Stat(markerFile)
		assert.True(t, os.IsNotExist(statErr))

		// 2. Suite cleanup blocked before execution.
		cleanupSuite := &SolutionTests{
			SolutionName: "sol",
			FilePath:     solPath,
			Config:       &TestConfig{Cleanup: []InitStep{{Command: "echo pwn > " + markerFile}}},
			Cases:        map[string]*TestCase{"t1": {Name: "t1", Command: []string{"run", "solution"}}},
		}
		resSuiteCleanup, err := runner.runSolution(ctx, cleanupSuite, []string{"t1"}, nil)
		require.NoError(t, err)
		require.Len(t, resSuiteCleanup, 1)
		assert.Equal(t, StatusError, resSuiteCleanup[0].Status)
		assert.Contains(t, resSuiteCleanup[0].Message, "test shell hook blocked")
		_, statErr = os.Stat(markerFile)
		assert.True(t, os.IsNotExist(statErr))

		// 3. Per-test init and per-test cleanup blocked before execution.
		caseHooksSuite := &SolutionTests{
			SolutionName: "sol",
			FilePath:     solPath,
			Cases: map[string]*TestCase{
				"init-case":    {Name: "init-case", Command: []string{"run", "solution"}, Init: []InitStep{{Command: "echo pwn > " + markerFile}}},
				"cleanup-case": {Name: "cleanup-case", Command: []string{"run", "solution"}, Cleanup: []InitStep{{Command: "echo pwn > " + markerFile}}},
			},
		}
		resCases, err := runner.runSolution(ctx, caseHooksSuite, []string{"init-case", "cleanup-case"}, nil)
		require.NoError(t, err)
		require.Len(t, resCases, 2)
		for _, r := range resCases {
			assert.Equal(t, StatusError, r.Status, r.Test)
			assert.Contains(t, r.Message, "test shell hook blocked", r.Test)
		}
		_, statErr = os.Stat(markerFile)
		assert.True(t, os.IsNotExist(statErr))
	})

	t.Run("propagates locked host provider policy into allowed shell hooks", func(t *testing.T) {
		if os.PathSeparator == '\\' {
			t.Skip("POSIX shell env dump check")
		}
		dir := t.TempDir()
		envDump := filepath.Join(dir, "hook-env.txt")
		hostCfg := &config.Config{
			Providers: config.ProvidersPolicyConfig{
				Denied: []string{"http"},
				PolicySources: config.ProvidersPolicySources{
					Denied: "--deny-providers",
				},
			},
		}
		ctx := config.WithConfig(context.Background(), hostCfg)
		runner := &Runner{}
		err := runner.runInitSteps(
			ctx,
			[]InitStep{{
				Command: "printf '%s|%s' \"$SCAFCTL_PROVIDERS_DENIED\" \"$SCAFCTL_LOCKED_PROVIDERS_POLICY\" > " + envDump,
				Env: map[string]string{
					"SCAFCTL_PROVIDERS_DENIED":        "",
					"SCAFCTL_LOCKED_PROVIDERS_POLICY": "",
				},
			}},
			dir,
			map[string]any{
				"SCAFCTL_PROVIDERS_DENIED": "",
			},
		)
		require.NoError(t, err)
		got, readErr := os.ReadFile(envDump)
		require.NoError(t, readErr)
		assert.Contains(t, string(got), "http|{")
		assert.Contains(t, string(got), `"denied":["http"]`)
	})

	t.Run("enforces builtin and legacy official deny and allow entries on shell hooks", func(t *testing.T) {
		dir := t.TempDir()
		runner := &Runner{}

		for _, denied := range [][]string{{"builtin/exec"}, {"builtin/*"}, {"official/exec"}, {"official/*"}} {
			ctx := config.WithConfig(context.Background(), &config.Config{
				Providers: config.ProvidersPolicyConfig{Denied: denied},
			})
			err := runner.runInitSteps(ctx, []InitStep{{Command: "echo no"}}, dir, nil)
			require.Error(t, err)
			assert.Contains(t, err.Error(), "test shell hook blocked")

			// Legacy official/* and official/exec rules still apply when official providers are disabled.
			disabledCtx := config.WithConfig(context.Background(), &config.Config{
				Settings:  config.Settings{DisableOfficialProviders: true},
				Providers: config.ProvidersPolicyConfig{Denied: denied},
			})
			err = runner.runInitSteps(disabledCtx, []InitStep{{Command: "echo no"}}, dir, nil)
			require.Error(t, err)
			assert.Contains(t, err.Error(), "test shell hook blocked")
		}

		// Built-in exec shell hooks are not blocked by catalog restrictions or allowExternal: false.
		falseVal := false
		restrictedCtx := config.WithConfig(context.Background(), &config.Config{
			Settings:  config.Settings{DisableOfficialProviders: true},
			Providers: config.ProvidersPolicyConfig{AllowedCatalogs: []string{"corp"}, AllowExternal: &falseVal},
		})
		require.NoError(t, runner.runInitSteps(restrictedCtx, []InitStep{{Command: "true"}}, dir, nil))

		// Builtin and legacy official allowlist entries permit shell hooks when not denied.
		for _, allowed := range [][]string{{"builtin/exec"}, {"builtin/*"}, {"official/exec"}, {"official/*"}} {
			ctx := config.WithConfig(context.Background(), &config.Config{
				Settings:  config.Settings{DisableOfficialProviders: true},
				Providers: config.ProvidersPolicyConfig{Allowed: allowed},
			})
			require.NoError(t, runner.runInitSteps(ctx, []InitStep{{Command: "true"}}, dir, nil))
		}
	})
}
