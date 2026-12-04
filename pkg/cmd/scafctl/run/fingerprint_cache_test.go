// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package run

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"text/template"
	"time"

	"github.com/Masterminds/semver/v3"
	"github.com/google/jsonschema-go/jsonschema"
	"github.com/oakwood-commons/scafctl/pkg/cmd/flags"
	"github.com/oakwood-commons/scafctl/pkg/fingerprint"
	"github.com/oakwood-commons/scafctl/pkg/gotmpl"
	"github.com/oakwood-commons/scafctl/pkg/logger"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/provider/builtin"
	"github.com/oakwood-commons/scafctl/pkg/provider/schemahelper"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newFingerprintTestCtx(t *testing.T, workDir, binaryName string, outBuf, errBuf *bytes.Buffer) (*settings.Run, *terminal.IOStreams, context.Context) {
	t.Helper()
	cliParams := settings.NewCliParams()
	cliParams.BinaryName = binaryName
	ioStreams := terminal.NewIOStreams(nil, outBuf, errBuf, false)
	w := writer.New(ioStreams, cliParams)

	ctx := settings.IntoContext(context.Background(), cliParams)
	ctx = writer.WithWriter(ctx, w)
	ctx = logger.WithLogger(ctx, logger.GetNoopLogger())
	ctx = provider.WithWorkingDirectory(ctx, workDir)
	return cliParams, ioStreams, ctx
}

func TestRunAction_AutomaticXDGFingerprintCache(t *testing.T) {
	cacheHome := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", cacheHome)

	workDir := t.TempDir()
	srcFile := filepath.Join(workDir, "input.txt")
	require.NoError(t, os.WriteFile(srcFile, []byte("v1"), 0o600))

	solFile := filepath.Join(workDir, "actions.yaml")
	solYAML := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: auto-fp-test
  version: 1.0.0
spec:
  workflow:
    actions:
      generate-out:
        provider: file
        sources:
          - input.txt
        generates:
          - output.txt
        inputs:
          operation: write
          path: output.txt
          content: built
      fail-after:
        provider: file
        explicit: true
        dependsOn:
          - generate-out
        inputs:
          operation: read
          path: missing-downstream-file.txt
`
	require.NoError(t, os.WriteFile(solFile, []byte(solYAML), 0o600))

	reg, err := builtin.DefaultRegistry(context.Background())
	require.NoError(t, err)

	runActionCmd := func(extra setupFn) (map[string]any, error) {
		var outBuf, errBuf bytes.Buffer
		cliParams, ioStreams, ctx := newFingerprintTestCtx(t, workDir, "mycli", &outBuf, &errBuf)
		opts := &ActionOptions{
			BinaryName:    "mycli",
			ActionTimeout: 5 * time.Second,
			sharedResolverOptions: sharedResolverOptions{
				IOStreams:      ioStreams,
				CliParams:      cliParams,
				File:           solFile,
				KvxOutputFlags: flags.KvxOutputFlags{Output: "json"},
				registry:       reg,
			},
		}
		if extra != nil {
			extra(opts)
		}
		runErr := opts.Run(ctx)
		var parsed map[string]any
		if outBuf.Len() > 0 {
			_ = json.Unmarshal(outBuf.Bytes(), &parsed)
		}
		return parsed, runErr
	}

	// 1. First run executes generate-out and persists fingerprint under mycli XDG cache, even when fail-after fails!
	env1, err1 := runActionCmd(func(o *ActionOptions) {
		o.Names = []string{"fail-after"}
	})
	require.Error(t, err1)
	acts1, _ := env1["actions"].(map[string]any)
	gen1, _ := acts1["generate-out"].(map[string]any)
	assert.Equal(t, "succeeded", gen1["status"])

	// Working tree has no .scafctl state file!
	_, dotScafctlErr := os.Stat(filepath.Join(workDir, ".scafctl"))
	assert.True(t, os.IsNotExist(dotScafctlErr), "working tree must stay clean without .scafctl/")

	expectedCacheFile := fingerprint.CacheFilePath(settings.FingerprintCacheDirFor("mycli"), solFile, workDir)
	assert.FileExists(t, expectedCacheFile, "completed upstream action fingerprint must be saved under mycli XDG cache")

	// 2. Dry-run reads the XDG fingerprint cache read-only and reports up-to-date.
	dryEnv, dryErr := runActionCmd(func(o *ActionOptions) {
		o.Names = []string{"generate-out"}
		o.DryRun = true
	})
	require.NoError(t, dryErr)
	plan, _ := dryEnv["actionPlan"].([]any)
	require.Len(t, plan, 1)
	planItem, _ := plan[0].(map[string]any)
	assert.Equal(t, "up-to-date", planItem["fingerprintStatus"])

	// 3. Second live run skips generate-out as up-to-date!
	env2, err2 := runActionCmd(func(o *ActionOptions) {
		o.Names = []string{"generate-out"}
	})
	require.NoError(t, err2)
	acts2, _ := env2["actions"].(map[string]any)
	gen2, _ := acts2["generate-out"].(map[string]any)
	assert.Equal(t, "skipped", gen2["status"])
	assert.Equal(t, "up-to-date", gen2["skipReason"])

	// 4. --no-state bypasses the XDG fingerprint cache and executes generate-out.
	env3, err3 := runActionCmd(func(o *ActionOptions) {
		o.Names = []string{"generate-out"}
		o.NoState = true
		o.OnConflict = "overwrite"
	})
	require.NoError(t, err3)
	acts3, _ := env3["actions"].(map[string]any)
	gen3, _ := acts3["generate-out"].(map[string]any)
	assert.Equal(t, "succeeded", gen3["status"])
}

func TestRunActionAndSolution_AutoDiscoveredXDGFingerprintCache(t *testing.T) {
	cacheHome := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", cacheHome)

	workDir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(workDir, "input.txt"), []byte("v1"), 0o600))

	solFile := filepath.Join(workDir, "solution.yaml")
	solYAML := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: auto-fp-solution-test
  version: 1.0.0
spec:
  workflow:
    actions:
      generate-out:
        provider: file
        sources:
          - input.txt
        generates:
          - output.txt
        inputs:
          operation: write
          path: output.txt
          content: built
`
	require.NoError(t, os.WriteFile(solFile, []byte(solYAML), 0o600))

	reg, err := builtin.DefaultRegistry(context.Background())
	require.NoError(t, err)

	// 1. Run via SolutionOptions with empty File (auto-discovery from workDir while os.Getwd() != workDir).
	runSolutionOnce := func(dryRun bool) map[string]any {
		var outBuf, errBuf bytes.Buffer
		cliParams, ioStreams, ctx := newFingerprintTestCtx(t, workDir, "mycli", &outBuf, &errBuf)
		opts := &SolutionOptions{
			BinaryName:    "mycli",
			ActionTimeout: 5 * time.Second,
			DryRun:        dryRun,
			sharedResolverOptions: sharedResolverOptions{
				IOStreams:      ioStreams,
				CliParams:      cliParams,
				File:           "",
				KvxOutputFlags: flags.KvxOutputFlags{Output: "json"},
				registry:       reg,
			},
		}
		require.NoError(t, opts.Run(ctx))
		var parsed map[string]any
		require.NoError(t, json.Unmarshal(outBuf.Bytes(), &parsed))
		return parsed
	}

	env1 := runSolutionOnce(false)
	acts1, _ := env1["actions"].(map[string]any)
	gen1, _ := acts1["generate-out"].(map[string]any)
	assert.Equal(t, "succeeded", gen1["status"])

	expectedCacheFile := fingerprint.CacheFilePath(settings.FingerprintCacheDirFor("mycli"), solFile, workDir)
	assert.FileExists(t, expectedCacheFile, "auto-discovered solution path must hash relative to workDir, not os.Getwd()")

	// 2. Dry-run via SolutionOptions reports up-to-date.
	dryEnv := runSolutionOnce(true)
	plan, _ := dryEnv["actionPlan"].([]any)
	require.Len(t, plan, 1)
	planItem, _ := plan[0].(map[string]any)
	assert.Equal(t, "up-to-date", planItem["fingerprintStatus"])

	// 3. Subsequent ActionOptions run with auto-discovered File == "" hits the exact same cache file!
	var outBuf, errBuf bytes.Buffer
	cliParams, ioStreams, ctx := newFingerprintTestCtx(t, workDir, "mycli", &outBuf, &errBuf)
	actOpts := &ActionOptions{
		BinaryName:    "mycli",
		ActionTimeout: 5 * time.Second,
		Names:         []string{"generate-out"},
		sharedResolverOptions: sharedResolverOptions{
			IOStreams:      ioStreams,
			CliParams:      cliParams,
			File:           "",
			KvxOutputFlags: flags.KvxOutputFlags{Output: "json"},
			registry:       reg,
		},
	}
	require.NoError(t, actOpts.Run(ctx))
	var actParsed map[string]any
	require.NoError(t, json.Unmarshal(outBuf.Bytes(), &actParsed))
	acts2, _ := actParsed["actions"].(map[string]any)
	gen2, _ := acts2["generate-out"].(map[string]any)
	assert.Equal(t, "skipped", gen2["status"])
	assert.Equal(t, "up-to-date", gen2["skipReason"])
}

type stubEnvActionProvider struct{}

func (stubEnvActionProvider) Descriptor() *provider.Descriptor {
	return &provider.Descriptor{
		Name:         "test-env-exec",
		APIVersion:   "v1",
		Version:      semver.MustParse("1.0.0"),
		Description:  "Stub action provider accepting env map",
		Capabilities: []provider.Capability{provider.CapabilityAction},
		Schema: schemahelper.ObjectSchema(nil, map[string]*jsonschema.Schema{
			"env": schemahelper.AnyProp("Environment map"),
		}),
		OutputSchemas: map[provider.Capability]*jsonschema.Schema{
			provider.CapabilityAction: schemahelper.ObjectSchema(nil, map[string]*jsonschema.Schema{
				"success": schemahelper.BoolProp("Action succeeded"),
				"env":     schemahelper.AnyProp("Environment map"),
			}),
		},
	}
}

func (stubEnvActionProvider) Execute(_ context.Context, input any) (*provider.Output, error) {
	inMap, _ := input.(map[string]any)
	return &provider.Output{Data: map[string]any{"success": true, "env": inMap["env"]}}, nil
}

func TestRunActionAndSolution_WorkflowEnvEvaluatedOncePerRun(t *testing.T) {
	cacheHome := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", cacheHome)

	var evals atomic.Int32
	require.NoError(t, gotmpl.RegisterFuncsOverride(template.FuncMap{
		"testRunEnvOnceCounter": func() string {
			return fmt.Sprintf("id-%d", evals.Add(1))
		},
	}))

	workDir := t.TempDir()
	solFile := filepath.Join(workDir, "solution.yaml")
	solYAML := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: single-eval-env-test
  version: 1.0.0
spec:
  workflow:
    env:
      SHARED_ID:
        tmpl: "{{ testRunEnvOnceCounter }}"
    actions:
      actOne:
        provider: test-env-exec
`
	require.NoError(t, os.WriteFile(solFile, []byte(solYAML), 0o600))

	reg, err := builtin.DefaultRegistry(context.Background())
	require.NoError(t, err)
	require.NoError(t, reg.Register(stubEnvActionProvider{}))

	var outBuf, errBuf bytes.Buffer
	cliParams, ioStreams, ctx := newFingerprintTestCtx(t, workDir, "scafctl", &outBuf, &errBuf)
	actOpts := &ActionOptions{
		BinaryName:    "scafctl",
		ActionTimeout: 5 * time.Second,
		sharedResolverOptions: sharedResolverOptions{
			IOStreams:      ioStreams,
			CliParams:      cliParams,
			File:           solFile,
			KvxOutputFlags: flags.KvxOutputFlags{Output: "json"},
			registry:       reg,
		},
	}
	require.NoError(t, actOpts.Run(ctx))
	assert.Equal(t, int32(1), evals.Load(), "run action must materialize static workflow.env once, not twice")

	outBuf.Reset()
	errBuf.Reset()
	solOpts := &SolutionOptions{
		BinaryName:    "scafctl",
		ActionTimeout: 5 * time.Second,
		sharedResolverOptions: sharedResolverOptions{
			IOStreams:      ioStreams,
			CliParams:      cliParams,
			File:           solFile,
			KvxOutputFlags: flags.KvxOutputFlags{Output: "json"},
			registry:       reg,
		},
	}
	require.NoError(t, solOpts.Run(ctx))
	assert.Equal(t, int32(2), evals.Load(), "run solution must materialize static workflow.env once, not twice")
}

type setupFn func(*ActionOptions)
