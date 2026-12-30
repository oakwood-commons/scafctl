// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package run

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/oakwood-commons/kvx/pkg/tui"
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/logger"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/shellquote"
	"github.com/oakwood-commons/scafctl/pkg/solution/source"
	"github.com/oakwood-commons/scafctl/pkg/state"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/kvx"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const requiredParamSolutionYAML = `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: param-demo
  version: 1.0.0
spec:
  resolvers:
    env:
      type: string
      description: Target environment
      resolve:
        with:
          - provider: parameter
            inputs:
              key: env
    apiToken:
      type: string
      sensitive: true
      description: Secret API token
      resolve:
        with:
          - provider: parameter
            inputs:
              key: apiToken
  workflow:
    actions:
      greet:
        provider: message
        inputs:
          message:
            expr: "'Deploying to ' + _.env"
`

func writeParamDemoSolution(t *testing.T) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "solution.yaml")
	require.NoError(t, os.WriteFile(p, []byte(requiredParamSolutionYAML), 0o600))
	return p
}

func newParamFormTestCtx(t *testing.T, cliParams *settings.Run, ioStreams *terminal.IOStreams, hooks *kvx.PromptHooks) context.Context {
	t.Helper()
	ctx := t.Context()
	ctx = logger.WithLogger(ctx, logger.GetNoopLogger())
	ctx = settings.IntoContext(ctx, cliParams)
	ctx = writer.WithWriter(ctx, writer.New(ioStreams, cliParams))
	if hooks != nil {
		ctx = kvx.WithPromptHooks(ctx, hooks)
	}
	return ctx
}

func TestRunSolution_InteractiveMissingParams(t *testing.T) {
	t.Parallel()

	solPath := writeParamDemoSolution(t)

	t.Run("prompts on interactive terminal when required params are missing and runs with submitted values", func(t *testing.T) {
		t.Parallel()
		cliParams := settings.NewCliParams()
		cliParams.BinaryName = "mycli"
		ioStreams, outBuf, _ := terminal.NewTestIOStreams()

		var capturedForm kvx.FormRunOptions
		ctx := newParamFormTestCtx(t, cliParams, ioStreams, &kvx.PromptHooks{
			BypassTTY: true,
			RunForm: func(_ context.Context, opts kvx.FormRunOptions) (*tui.FormResult, error) {
				capturedForm = opts
				return &tui.FormResult{
					Submitted: true,
					Values: map[string]any{
						"env":      "prod",
						"apiToken": "secret-val",
					},
				}, nil
			},
		})

		cmd := CommandSolution(cliParams, ioStreams, "mycli/run")
		cmd.SetContext(ctx)
		cmd.SetArgs([]string{"-f", solPath, "-r", "env=staging"})
		require.NoError(t, cmd.Execute())

		assert.Equal(t, "mycli run solution", capturedForm.AppName)
		assert.Equal(t, shellquote.DetectDialect(), capturedForm.ShellDialect)
		assert.Equal(t, "staging", capturedForm.InitialValues["env"])
		assert.Contains(t, string(capturedForm.SchemaJSON), `"format":"password"`)
		assert.Contains(t, outBuf.String(), "Deploying to prod")
	})

	t.Run("cancel returns Interrupted exit code", func(t *testing.T) {
		t.Parallel()
		cliParams := settings.NewCliParams()
		ioStreams, _, _ := terminal.NewTestIOStreams()
		ctx := newParamFormTestCtx(t, cliParams, ioStreams, &kvx.PromptHooks{
			BypassTTY: true,
			RunForm: func(_ context.Context, _ kvx.FormRunOptions) (*tui.FormResult, error) {
				return &tui.FormResult{Submitted: false}, nil
			},
		})

		cmd := CommandSolution(cliParams, ioStreams, "scafctl/run")
		cmd.SetContext(ctx)
		cmd.SetArgs([]string{"-f", solPath})
		err := cmd.Execute()
		require.Error(t, err)
		assert.Equal(t, exitcode.Interrupted, exitcode.GetCode(err))
	})

	t.Run("never prompts when --no-input, --quiet, or -o json is set", func(t *testing.T) {
		t.Parallel()

		for _, tc := range []struct {
			name    string
			noInput bool
			quiet   bool
			args    []string
		}{
			{name: "no-input", noInput: true, args: []string{"-f", solPath}},
			{name: "quiet", quiet: true, args: []string{"-f", solPath}},
			{name: "json output", args: []string{"-f", solPath, "-o", "json"}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				cliParams := settings.NewCliParams()
				cliParams.NoInput = tc.noInput
				cliParams.IsQuiet = tc.quiet
				ioStreams, _, _ := terminal.NewTestIOStreams()

				prompted := false
				ctx := newParamFormTestCtx(t, cliParams, ioStreams, &kvx.PromptHooks{
					BypassTTY: true,
					RunForm: func(_ context.Context, _ kvx.FormRunOptions) (*tui.FormResult, error) {
						prompted = true
						return &tui.FormResult{Submitted: true}, nil
					},
				})

				cmd := CommandSolution(cliParams, ioStreams, "scafctl/run")
				cmd.SetContext(ctx)
				cmd.SetArgs(tc.args)
				err := cmd.Execute()
				require.Error(t, err)
				assert.False(t, prompted, "must never prompt under %s", tc.name)
			})
		}
	})

	t.Run("--interactive-params rejects non-TTY and opens form even when all params are supplied", func(t *testing.T) {
		t.Parallel()

		// Non-TTY fails with InvalidInput.
		cliParams := settings.NewCliParams()
		ioStreams, _, _ := terminal.NewTestIOStreams()
		ctxNoTTY := newParamFormTestCtx(t, cliParams, ioStreams, nil)
		cmdFail := CommandSolution(cliParams, ioStreams, "scafctl/run")
		cmdFail.SetContext(ctxNoTTY)
		cmdFail.SetArgs([]string{"-f", solPath, "--interactive-params"})
		err := cmdFail.Execute()
		require.Error(t, err)
		assert.Equal(t, exitcode.InvalidInput, exitcode.GetCode(err))

		// Interactive terminal opens form even when required params are already present.
		prompted := false
		ioStreams2, outBuf2, _ := terminal.NewTestIOStreams()
		ctxTTY := newParamFormTestCtx(t, cliParams, ioStreams2, &kvx.PromptHooks{
			BypassTTY: true,
			RunForm: func(_ context.Context, _ kvx.FormRunOptions) (*tui.FormResult, error) {
				prompted = true
				return &tui.FormResult{
					Submitted: true,
					Values:    map[string]any{"env": "qa", "apiToken": "tok"},
				}, nil
			},
		})
		cmdOK := CommandSolution(cliParams, ioStreams2, "scafctl/run")
		cmdOK.SetContext(ctxTTY)
		cmdOK.SetArgs([]string{"-f", solPath, "-r", "env=dev", "-r", "apiToken=tok", "--interactive-params"})
		require.NoError(t, cmdOK.Execute())
		assert.True(t, prompted)
		assert.Contains(t, outBuf2.String(), "Deploying to qa")
	})
}

func TestRunResolver_InteractiveMissingParamsAndValidateGate(t *testing.T) {
	t.Parallel()

	solPath := writeParamDemoSolution(t)

	t.Run("run resolver prompts for missing required params on interactive terminal", func(t *testing.T) {
		t.Parallel()
		cliParams := settings.NewCliParams()
		ioStreams, outBuf, _ := terminal.NewTestIOStreams()
		ctx := newParamFormTestCtx(t, cliParams, ioStreams, &kvx.PromptHooks{
			BypassTTY: true,
			RunForm: func(_ context.Context, _ kvx.FormRunOptions) (*tui.FormResult, error) {
				return &tui.FormResult{
					Submitted: true,
					Values:    map[string]any{"env": "dev", "apiToken": "sec"},
				}, nil
			},
		})

		cmd := CommandResolver(cliParams, ioStreams, "scafctl/run")
		cmd.SetContext(ctx)
		cmd.SetArgs([]string{"-f", solPath})
		require.NoError(t, cmd.Execute())
		assert.Contains(t, outBuf.String(), "dev")
	})

	t.Run("validate resolver never auto-prompts on TTY", func(t *testing.T) {
		t.Parallel()
		cliParams := settings.NewCliParams()
		ioStreams, _, _ := terminal.NewTestIOStreams()
		prompted := false
		ctx := newParamFormTestCtx(t, cliParams, ioStreams, &kvx.PromptHooks{
			BypassTTY: true,
			RunForm: func(_ context.Context, _ kvx.FormRunOptions) (*tui.FormResult, error) {
				prompted = true
				return &tui.FormResult{Submitted: true}, nil
			},
		})

		cmd := CommandValidateResolver(cliParams, ioStreams, "scafctl/validate")
		cmd.SetContext(ctx)
		cmd.SetArgs([]string{"-f", solPath})
		err := cmd.Execute()
		require.Error(t, err)
		assert.False(t, prompted, "validate resolver must never auto-prompt")
	})

	t.Run("run action prompts for missing required params on interactive terminal", func(t *testing.T) {
		t.Parallel()
		explicitSol := filepath.Join(t.TempDir(), "actions.yaml")
		require.NoError(t, os.WriteFile(explicitSol, []byte(`apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: explicit-demo
  version: 1.0.0
spec:
  resolvers:
    target:
      type: string
      resolve:
        with:
          - provider: parameter
            inputs:
              key: target
  workflow:
    actions:
      deploy:
        explicit: true
        provider: message
        inputs:
          message:
            expr: "'Deployed ' + _.target"
`), 0o600))

		cliParams := settings.NewCliParams()
		ioStreams, outBuf, _ := terminal.NewTestIOStreams()
		ctx := newParamFormTestCtx(t, cliParams, ioStreams, &kvx.PromptHooks{
			BypassTTY: true,
			RunForm: func(_ context.Context, opts kvx.FormRunOptions) (*tui.FormResult, error) {
				assert.Contains(t, string(opts.SchemaJSON), `"target"`)
				return &tui.FormResult{
					Submitted: true,
					Values:    map[string]any{"target": "prod-cluster"},
				}, nil
			},
		})

		cmd := CommandAction(cliParams, ioStreams, "scafctl/run")
		cmd.SetContext(ctx)
		cmd.SetArgs([]string{"deploy", "-f", explicitSol})
		require.NoError(t, cmd.Execute())
		assert.Contains(t, outBuf.String(), "Deployed prod-cluster")
	})
}

func TestBuildRunCommandPrefix_PreservesExecutionOptions(t *testing.T) {
	t.Parallel()

	solPrefix := buildRunCommandPrefix("mycli", runParamPromptRequest{
		subcommand: "run solution",
		source: source.Classification{
			Kind:    source.KindCatalogQualified,
			Ref:     "my-app",
			Catalog: "official",
			Version: "^1.2.0",
		},
		actionNames: []string{"deploy"},
		dryRun:      true,
		resolveAll:  true,
	})
	assert.Equal(t, `mycli run solution my-app --catalog official --version "^1.2.0" --dry-run --resolve-all -a deploy`, solPrefix)

	rslvrPrefix := buildRunCommandPrefix("mycli", runParamPromptRequest{
		subcommand: "run resolver",
		source: source.Classification{
			Kind:    source.KindBareName,
			Ref:     "my-app",
			Version: "2.0.0",
		},
		resolverNames: []string{"env", "region"},
		snapshot:      true,
		snapshotFile:  "snap.json",
		redact:        true,
	})
	assert.Equal(t, "mycli run resolver -s my-app --version 2.0.0 --snapshot --snapshot-file snap.json --redact env region", rslvrPrefix)

	posixPrefix := buildRunCommandPrefixWithDialect("mycli", runParamPromptRequest{
		subcommand: "run solution",
		source: source.Classification{
			Kind: source.KindLocalFile,
			Ref:  "my world is 'cool'/solution.yaml",
		},
		actionNames: []string{"it's $HOME"},
	}, shellquote.DialectPOSIX)
	assert.Equal(t, `mycli run solution -f "my world is 'cool'/solution.yaml" -a 'it'\''s $HOME'`, posixPrefix)

	pwshPrefix := buildRunCommandPrefixWithDialect("mycli", runParamPromptRequest{
		subcommand: "run solution",
		source: source.Classification{
			Kind: source.KindLocalFile,
			Ref:  "my world is 'cool'/solution.yaml",
		},
		actionNames: []string{"it's $HOME"},
	}, shellquote.DialectPowerShell)
	assert.Equal(t, `mycli run solution -f "my world is 'cool'/solution.yaml" -a 'it''s $HOME'`, pwshPrefix)
}

func TestRunResolver_AliasesAndStaticallyDisabledResolvers(t *testing.T) {
	t.Parallel()

	solPath := filepath.Join(t.TempDir(), "alias.yaml")
	require.NoError(t, os.WriteFile(solPath, []byte(`apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: alias-demo
  version: 1.0.0
spec:
  resolvers:
    environment:
      type: string
      resolve:
        with:
          - provider: parameter
            inputs:
              keys: [environment, e, env]
    disabledParam:
      type: string
      when:
        expr: "false"
      resolve:
        with:
          - provider: parameter
            inputs:
              key: disabledParam
`), 0o600))

	t.Run("supplied alias satisfies required parameter and disabled resolver never prompts", func(t *testing.T) {
		t.Parallel()
		cliParams := settings.NewCliParams()
		ioStreams, outBuf, _ := terminal.NewTestIOStreams()
		prompted := false
		ctx := newParamFormTestCtx(t, cliParams, ioStreams, &kvx.PromptHooks{
			BypassTTY: true,
			RunForm: func(_ context.Context, _ kvx.FormRunOptions) (*tui.FormResult, error) {
				prompted = true
				return &tui.FormResult{Submitted: true}, nil
			},
		})

		cmd := CommandResolver(cliParams, ioStreams, "scafctl/run")
		cmd.SetContext(ctx)
		cmd.SetArgs([]string{"-f", solPath, "-r", "e=prod"})
		require.NoError(t, cmd.Execute())
		assert.False(t, prompted, "supplied alias -r e=prod and disabled resolver must not trigger auto-prompt")
		assert.Contains(t, outBuf.String(), "prod")
	})

	t.Run("interactive-params pre-fills canonical field from alias and excludes disabled resolver", func(t *testing.T) {
		t.Parallel()
		cliParams := settings.NewCliParams()
		ioStreams, outBuf, _ := terminal.NewTestIOStreams()
		var captured kvx.FormRunOptions
		ctx := newParamFormTestCtx(t, cliParams, ioStreams, &kvx.PromptHooks{
			BypassTTY: true,
			RunForm: func(_ context.Context, opts kvx.FormRunOptions) (*tui.FormResult, error) {
				captured = opts
				return &tui.FormResult{
					Submitted: true,
					Values:    map[string]any{"environment": "staging"},
				}, nil
			},
		})

		cmd := CommandResolver(cliParams, ioStreams, "scafctl/run")
		cmd.SetContext(ctx)
		cmd.SetArgs([]string{"-f", solPath, "-r", "e=prod", "--interactive-params"})
		require.NoError(t, cmd.Execute())
		assert.Equal(t, "prod", captured.InitialValues["environment"])
		assert.NotContains(t, string(captured.SchemaJSON), "disabledParam")
		assert.Contains(t, outBuf.String(), "staging")
	})
}

func TestRunResolver_StateLoadParamsPromptBeforeLoadAndRebuildOnEdit(t *testing.T) {
	t.Parallel()

	tmpDir := t.TempDir()
	solPath := filepath.Join(tmpDir, "state-demo.yaml")
	require.NoError(t, os.WriteFile(solPath, []byte(`apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: state-demo
  version: 1.0.0
state:
  load:
    provider: file
    inputs:
      path:
        expr: "_.stateFile"
  save:
    - provider: file
      inputs:
        path:
          expr: "_.stateFile"
spec:
  resolvers:
    env:
      type: string
      resolve:
        with:
          - provider: parameter
            inputs:
              key: env
    stateFile:
      type: string
      resolve:
        with:
          - provider: cel
            inputs:
              expression: "'`+filepath.ToSlash(tmpDir)+`/' + _.env + '.state.json'"
`), 0o600))

	t.Run("prompts for missing Phase-A state-load parameter before LoadTwoPhase", func(t *testing.T) {
		t.Parallel()
		cliParams := settings.NewCliParams()
		ioStreams, outBuf, _ := terminal.NewTestIOStreams()
		prompted := false
		ctx := newParamFormTestCtx(t, cliParams, ioStreams, &kvx.PromptHooks{
			BypassTTY: true,
			RunForm: func(_ context.Context, _ kvx.FormRunOptions) (*tui.FormResult, error) {
				prompted = true
				return &tui.FormResult{
					Submitted: true,
					Values:    map[string]any{"env": "alpha"},
				}, nil
			},
		})

		cmd := CommandResolver(cliParams, ioStreams, "scafctl/run")
		cmd.SetContext(ctx)
		cmd.SetArgs([]string{"-f", solPath})
		require.NoError(t, cmd.Execute())
		assert.True(t, prompted)
		assert.Contains(t, outBuf.String(), "alpha")
		_, statErr := os.Stat(filepath.Join(tmpDir, "alpha.state.json"))
		require.NoError(t, statErr, "state must be saved to path derived from prompted load-time param")
	})

	t.Run("editing load-time param via --interactive-params rebuilds Phase-A seeds and state path", func(t *testing.T) {
		t.Parallel()
		cliParams := settings.NewCliParams()
		ioStreams, outBuf, _ := terminal.NewTestIOStreams()
		ctx := newParamFormTestCtx(t, cliParams, ioStreams, &kvx.PromptHooks{
			BypassTTY: true,
			RunForm: func(_ context.Context, opts kvx.FormRunOptions) (*tui.FormResult, error) {
				assert.Equal(t, "beta", opts.InitialValues["env"])
				return &tui.FormResult{
					Submitted: true,
					Values:    map[string]any{"env": "gamma"},
				}, nil
			},
		})

		cmd := CommandResolver(cliParams, ioStreams, "scafctl/run")
		cmd.SetContext(ctx)
		cmd.SetArgs([]string{"-f", solPath, "-r", "env=beta", "--interactive-params"})
		require.NoError(t, cmd.Execute())
		assert.Contains(t, outBuf.String(), "gamma")
		_, statErr := os.Stat(filepath.Join(tmpDir, "gamma.state.json"))
		require.NoError(t, statErr, "edited load-time param must rebuild state and Phase-A seeds")
	})
}

func TestRunResolver_InternalSensitiveParamPreservesMasking(t *testing.T) {
	t.Parallel()

	solPath := filepath.Join(t.TempDir(), "internal-secret.yaml")
	require.NoError(t, os.WriteFile(solPath, []byte(`apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: internal-secret-demo
  version: 1.0.0
spec:
  resolvers:
    internalToken:
      type: string
      internal: true
      sensitive: true
      resolve:
        with:
          - provider: parameter
            inputs:
              key: internalToken
    summary:
      type: string
      resolve:
        with:
          - provider: cel
            inputs:
              expression: "size(_.internalToken) > 0 ? 'ok' : 'empty'"
`), 0o600))

	cliParams := settings.NewCliParams()
	ioStreams, outBuf, _ := terminal.NewTestIOStreams()
	var capturedSchema string
	ctx := newParamFormTestCtx(t, cliParams, ioStreams, &kvx.PromptHooks{
		BypassTTY: true,
		RunForm: func(_ context.Context, opts kvx.FormRunOptions) (*tui.FormResult, error) {
			capturedSchema = string(opts.SchemaJSON)
			return &tui.FormResult{
				Submitted: true,
				Values:    map[string]any{"internalToken": "super-secret"},
			}, nil
		},
	})

	cmd := CommandResolver(cliParams, ioStreams, "scafctl/run")
	cmd.SetContext(ctx)
	cmd.SetArgs([]string{"-f", solPath})
	require.NoError(t, cmd.Execute())
	assert.Contains(t, capturedSchema, `"format":"password"`, "internal sensitive parameter must remain masked")
	assert.Contains(t, capturedSchema, `"writeOnly":true`, "internal sensitive parameter must remain writeOnly")
	assert.Contains(t, outBuf.String(), "ok")
}

func TestRunResolver_StateSwitchingAndLoadTimeScoping(t *testing.T) {
	t.Parallel()

	tmpDir := t.TempDir()
	solPath := filepath.Join(tmpDir, "state-switch.yaml")
	require.NoError(t, os.WriteFile(solPath, []byte(`apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: state-switch
  version: 1.0.0
state:
  load:
    provider: file
    inputs:
      path:
        expr: "_.stateFile"
  save:
    - provider: file
      inputs:
        path:
          expr: "_.stateFile"
spec:
  resolvers:
    env:
      type: string
      resolve:
        with:
          - provider: parameter
            inputs:
              key: env
    stateFile:
      type: string
      resolve:
        with:
          - provider: cel
            inputs:
              expression: "'`+filepath.ToSlash(tmpDir)+`/' + _.env + '.state.json'"
    replicas:
      type: integer
      resolve:
        with:
          - provider: parameter
            inputs:
              key: replicas
              default: 2
    region:
      type: string
      resolve:
        with:
          - provider: parameter
            inputs:
              key: region
              default: default-region
    extraNote:
      type: string
      resolve:
        with:
          - provider: state
            inputs:
              key: extraNote
          - provider: static
            inputs:
              value: none
`), 0o600))

	// Seed two existing state documents (alpha and beta) with distinct saved parameters and resolver values.
	alphaData := state.NewMockData("state-switch", "1.0.0", map[string]any{
		"env":        "alpha",
		"replicas":   5,
		"region":     "us-east",
		"outsideKey": "alpha-outside",
	})
	alphaData.Resolvers["extraNote"] = &state.PersistedEntry{Value: "alpha-only"}
	alphaBytes, err := json.Marshal(alphaData)
	require.NoError(t, err)

	betaData := state.NewMockData("state-switch", "1.0.0", map[string]any{
		"env":        "beta",
		"replicas":   9,
		"region":     "eu-west",
		"outsideKey": "beta-outside",
	})
	betaData.Resolvers["extraNote"] = &state.PersistedEntry{Value: "beta-only"}
	betaBytes, err := json.Marshal(betaData)
	require.NoError(t, err)

	require.NoError(t, os.WriteFile(filepath.Join(tmpDir, "alpha.state.json"), alphaBytes, 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(tmpDir, "beta.state.json"), betaBytes, 0o600))

	t.Run("missing load-time key prompts only for load-time inputs and preserves saved state defaults", func(t *testing.T) {
		t.Parallel()
		cliParams := settings.NewCliParams()
		ioStreams, outBuf, _ := terminal.NewTestIOStreams()
		formCalls := 0
		ctx := newParamFormTestCtx(t, cliParams, ioStreams, &kvx.PromptHooks{
			BypassTTY: true,
			RunForm: func(_ context.Context, opts kvx.FormRunOptions) (*tui.FormResult, error) {
				formCalls++
				// Pre-load form must contain ONLY the load-time param (env), not replicas/region.
				assert.Contains(t, string(opts.SchemaJSON), `"env"`)
				assert.NotContains(t, string(opts.SchemaJSON), `"replicas"`)
				return &tui.FormResult{
					Submitted: true,
					Values:    map[string]any{"env": "alpha"},
				}, nil
			},
		})

		cmd := CommandResolver(cliParams, ioStreams, "scafctl/run")
		cmd.SetContext(ctx)
		cmd.SetArgs([]string{"-f", solPath})
		require.NoError(t, cmd.Execute())
		assert.Equal(t, 1, formCalls, "saved state satisfies remaining params so no second form opens")
		assert.Contains(t, outBuf.String(), "5", "saved replicas=5 from alpha.state.json must not be overwritten by default 2")
		assert.Contains(t, outBuf.String(), "us-east")
	})

	t.Run("switching state path via --interactive-params loads new state without leaking first state values", func(t *testing.T) {
		t.Parallel()
		cliParams := settings.NewCliParams()
		ioStreams, outBuf, _ := terminal.NewTestIOStreams()
		ctx := newParamFormTestCtx(t, cliParams, ioStreams, &kvx.PromptHooks{
			BypassTTY: true,
			RunForm: func(_ context.Context, opts kvx.FormRunOptions) (*tui.FormResult, error) {
				// Initially loaded from alpha.state.json.
				assert.Equal(t, "alpha", opts.InitialValues["env"])
				assert.Equal(t, "us-east", opts.InitialValues["region"])
				// User switches ONLY env from alpha -> beta, leaving region/replicas untouched.
				// Return replicas as int(5) (matching kvx's integer widget output when initial
				// state JSON decoded float64(5)) so diffing proves numeric conversion is not
				// mistaken for an edit.
				return &tui.FormResult{
					Submitted: true,
					Values: map[string]any{
						"env":      "beta",
						"replicas": 5,
						"region":   opts.InitialValues["region"],
					},
				}, nil
			},
		})

		cmd := CommandResolver(cliParams, ioStreams, "scafctl/run")
		cmd.SetContext(ctx)
		cmd.SetArgs([]string{"-f", solPath, "-r", "env=alpha", "--interactive-params"})
		require.NoError(t, cmd.Execute())
		out := outBuf.String()
		assert.Contains(t, out, "beta")
		assert.Contains(t, out, "eu-west", "region must come from beta.state.json, not leaked from alpha.state.json")
		assert.Contains(t, out, "9", "replicas must come from beta.state.json, not leaked from alpha.state.json")
		assert.Contains(t, out, "beta-only", "out-of-form state data must come from beta.state.json")

		savedBeta, readErr := os.ReadFile(filepath.Join(tmpDir, "beta.state.json"))
		require.NoError(t, readErr)
		assert.Contains(t, string(savedBeta), "beta-outside", "out-of-form saved parameters must not be overwritten by the first state document")
		assert.NotContains(t, string(savedBeta), "alpha-outside")
	})

	t.Run("load-time __params key outside Phase-A preserves sensitive metadata from full enabled resolver set", func(t *testing.T) {
		t.Parallel()
		sensSolPath := filepath.Join(tmpDir, "state-sensitive-param.yaml")
		require.NoError(t, os.WriteFile(sensSolPath, []byte(`apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: state-sensitive-param
  version: 1.0.0
state:
  enabled:
    expr: "size(__params.apiToken) > 0"
  load:
    provider: file
    inputs:
      path:
        expr: "_.stateFile"
  save:
    - provider: file
      inputs:
        path:
          expr: "_.stateFile"
spec:
  resolvers:
    env:
      type: string
      resolve:
        with:
          - provider: parameter
            inputs:
              key: env
    stateFile:
      type: string
      resolve:
        with:
          - provider: cel
            inputs:
              expression: "'`+filepath.ToSlash(tmpDir)+`/' + _.env + '-sens.state.json'"
    apiToken:
      type: string
      sensitive: true
      resolve:
        with:
          - provider: parameter
            inputs:
              key: apiToken
    replicas:
      type: integer
      resolve:
        with:
          - provider: parameter
            inputs:
              key: replicas
              default: 2
`), 0o600))

		cliParams := settings.NewCliParams()
		ioStreams, _, _ := terminal.NewTestIOStreams()
		var capturedSchema string
		ctx := newParamFormTestCtx(t, cliParams, ioStreams, &kvx.PromptHooks{
			BypassTTY: true,
			RunForm: func(_ context.Context, opts kvx.FormRunOptions) (*tui.FormResult, error) {
				capturedSchema = string(opts.SchemaJSON)
				return &tui.FormResult{
					Submitted: true,
					Values:    map[string]any{"env": "prod", "apiToken": "top-secret"},
				}, nil
			},
		})

		cmd := CommandResolver(cliParams, ioStreams, "scafctl/run")
		cmd.SetContext(ctx)
		cmd.SetArgs([]string{"-f", sensSolPath})
		require.NoError(t, cmd.Execute())
		assert.Contains(t, capturedSchema, `"apiToken"`)
		assert.Contains(t, capturedSchema, `"format":"password"`, "load-time __params.apiToken must preserve sensitive masking from non-Phase-A resolver")
		assert.Contains(t, capturedSchema, `"writeOnly":true`)
		assert.NotContains(t, capturedSchema, `"replicas"`, "pre-load form must remain restricted to load-time keys")
	})

	t.Run("disabling state.enabled in --interactive-params resets replayed params from first load", func(t *testing.T) {
		t.Parallel()
		toggleSolPath := filepath.Join(tmpDir, "state-toggle.yaml")
		toggleStateFile := filepath.Join(tmpDir, "toggle.state.json")
		toggleData := state.NewMockData("state-toggle", "1.0.0", map[string]any{
			"enableState": true,
			"region":      "saved-from-state",
		})
		toggleBytes, mErr := json.Marshal(toggleData)
		require.NoError(t, mErr)
		require.NoError(t, os.WriteFile(toggleStateFile, toggleBytes, 0o600))

		require.NoError(t, os.WriteFile(toggleSolPath, []byte(`apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: state-toggle
  version: 1.0.0
state:
  enabled:
    expr: "string(__params.enableState) == 'true'"
  load:
    provider: file
    inputs:
      path: `+filepath.ToSlash(toggleStateFile)+`
spec:
  resolvers:
    enableState:
      type: boolean
      resolve:
        with:
          - provider: parameter
            inputs:
              key: enableState
              default: true
    region:
      type: string
      resolve:
        with:
          - provider: parameter
            inputs:
              key: region
              default: default-region
`), 0o600))

		cliParams := settings.NewCliParams()
		ioStreams, outBuf, _ := terminal.NewTestIOStreams()
		ctx := newParamFormTestCtx(t, cliParams, ioStreams, &kvx.PromptHooks{
			BypassTTY: true,
			RunForm: func(_ context.Context, opts kvx.FormRunOptions) (*tui.FormResult, error) {
				assert.Equal(t, "saved-from-state", opts.InitialValues["region"])
				// User disables state without editing region.
				return &tui.FormResult{
					Submitted: true,
					Values: map[string]any{
						"enableState": false,
						"region":      opts.InitialValues["region"],
					},
				}, nil
			},
		})

		cmd := CommandResolver(cliParams, ioStreams, "scafctl/run")
		cmd.SetContext(ctx)
		cmd.SetArgs([]string{"-f", toggleSolPath, "-r", "enableState=true", "--interactive-params"})
		require.NoError(t, cmd.Execute())
		assert.Contains(t, outBuf.String(), "default-region", "disabling state must discard replayed saved params so resolver defaults apply")
		assert.NotContains(t, outBuf.String(), "saved-from-state")
	})

	t.Run("save-only state with action-scoped resolvers preserves sensitive metadata for state.enabled __params key", func(t *testing.T) {
		t.Parallel()
		saveOnlySol := filepath.Join(tmpDir, "save-only-sensitive.yaml")
		require.NoError(t, os.WriteFile(saveOnlySol, []byte(`apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: save-only-sensitive
  version: 1.0.0
state:
  enabled:
    expr: "size(__params.apiToken) > 0"
  save:
    - provider: file
      inputs:
        path: `+filepath.ToSlash(filepath.Join(tmpDir, "save-only.state.json"))+`
spec:
  resolvers:
    apiToken:
      type: string
      sensitive: true
      resolve:
        with:
          - provider: parameter
            inputs:
              key: apiToken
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
            expr: "_.greeting"
`), 0o600))

		cliParams := settings.NewCliParams()
		ioStreams, outBuf, _ := terminal.NewTestIOStreams()
		var capturedSchema string
		ctx := newParamFormTestCtx(t, cliParams, ioStreams, &kvx.PromptHooks{
			BypassTTY: true,
			RunForm: func(_ context.Context, opts kvx.FormRunOptions) (*tui.FormResult, error) {
				capturedSchema = string(opts.SchemaJSON)
				return &tui.FormResult{
					Submitted: true,
					Values:    map[string]any{"apiToken": "secret-tok"},
				}, nil
			},
		})

		cmd := CommandSolution(cliParams, ioStreams, "scafctl/run")
		cmd.SetContext(ctx)
		cmd.SetArgs([]string{"-f", saveOnlySol, "-a", "say"})
		require.NoError(t, cmd.Execute())
		assert.Contains(t, capturedSchema, `"apiToken"`)
		assert.Contains(t, capturedSchema, `"format":"password"`, "save-only state.enabled __params.apiToken must remain masked even when unselected by action")
		assert.Contains(t, capturedSchema, `"writeOnly":true`)
		assert.Contains(t, outBuf.String(), "hello")
	})

	t.Run("switching to state lacking a required parameter prompts for the newly missing input", func(t *testing.T) {
		t.Parallel()
		reqSwitchSol := filepath.Join(tmpDir, "req-switch.yaml")
		require.NoError(t, os.WriteFile(reqSwitchSol, []byte(`apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: req-switch
  version: 1.0.0
state:
  load:
    provider: file
    inputs:
      path:
        expr: "_.stateFile"
  save:
    - provider: file
      inputs:
        path:
          expr: "_.stateFile"
spec:
  resolvers:
    env:
      type: string
      resolve:
        with:
          - provider: parameter
            inputs:
              key: env
    stateFile:
      type: string
      resolve:
        with:
          - provider: cel
            inputs:
              expression: "'`+filepath.ToSlash(tmpDir)+`/' + _.env + '-req.state.json'"
    target:
      type: string
      resolve:
        with:
          - provider: parameter
            inputs:
              key: target
`), 0o600))

		// State A has required 'target'; State B lacks 'target'.
		stateA := state.NewMockData("req-switch", "1.0.0", map[string]any{"env": "a", "target": "from-a"})
		stateABytes, err := json.Marshal(stateA)
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(filepath.Join(tmpDir, "a-req.state.json"), stateABytes, 0o600))

		stateB := state.NewMockData("req-switch", "1.0.0", map[string]any{"env": "b"})
		stateBBytes, err := json.Marshal(stateB)
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(filepath.Join(tmpDir, "b-req.state.json"), stateBBytes, 0o600))

		cliParams := settings.NewCliParams()
		ioStreams, outBuf, _ := terminal.NewTestIOStreams()
		calls := 0
		ctx := newParamFormTestCtx(t, cliParams, ioStreams, &kvx.PromptHooks{
			BypassTTY: true,
			RunForm: func(_ context.Context, opts kvx.FormRunOptions) (*tui.FormResult, error) {
				calls++
				if calls == 1 {
					// First form: user switches env from a -> b without editing target.
					assert.Equal(t, "a", opts.InitialValues["env"])
					assert.Equal(t, "from-a", opts.InitialValues["target"])
					return &tui.FormResult{
						Submitted: true,
						Values:    map[string]any{"env": "b", "target": "from-a"},
					}, nil
				}
				// Second form: state B lacks target, so target is now missing and re-prompted.
				assert.Equal(t, "b", opts.InitialValues["env"])
				_, hasTarget := opts.InitialValues["target"]
				assert.False(t, hasTarget, "discarded target from state A must not pre-fill state B")
				return &tui.FormResult{
					Submitted: true,
					Values:    map[string]any{"env": "b", "target": "supplied-for-b"},
				}, nil
			},
		})

		cmd := CommandResolver(cliParams, ioStreams, "scafctl/run")
		cmd.SetContext(ctx)
		cmd.SetArgs([]string{"-f", reqSwitchSol, "-r", "env=a", "--interactive-params"})
		require.NoError(t, cmd.Execute())
		assert.Equal(t, 2, calls, "reload into state B lacking required target must trigger follow-up prompt")
		assert.Contains(t, outBuf.String(), "supplied-for-b")
	})

	t.Run("state.enabled referencing an alias of a sensitive parameter preserves password masking", func(t *testing.T) {
		t.Parallel()
		aliasSensSol := filepath.Join(tmpDir, "state-alias-sensitive.yaml")
		require.NoError(t, os.WriteFile(aliasSensSol, []byte(`apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: state-alias-sensitive
  version: 1.0.0
state:
  enabled:
    expr: "size(__params.tokenAlias) > 0"
  save:
    - provider: file
      inputs:
        path: `+filepath.ToSlash(filepath.Join(tmpDir, "alias-sens.state.json"))+`
spec:
  resolvers:
    apiToken:
      type: string
      sensitive: true
      resolve:
        with:
          - provider: parameter
            inputs:
              keys: [apiToken, tokenAlias]
    greeting:
      type: string
      resolve:
        with:
          - provider: static
            inputs:
              value: hi
  workflow:
    actions:
      say:
        provider: message
        inputs:
          message:
            expr: "_.greeting"
`), 0o600))

		cliParams := settings.NewCliParams()
		ioStreams, outBuf, _ := terminal.NewTestIOStreams()
		var capturedSchema string
		ctx := newParamFormTestCtx(t, cliParams, ioStreams, &kvx.PromptHooks{
			BypassTTY: true,
			RunForm: func(_ context.Context, opts kvx.FormRunOptions) (*tui.FormResult, error) {
				capturedSchema = string(opts.SchemaJSON)
				return &tui.FormResult{
					Submitted: true,
					Values:    map[string]any{"tokenAlias": "secret-alias-val"},
				}, nil
			},
		})

		cmd := CommandSolution(cliParams, ioStreams, "scafctl/run")
		cmd.SetContext(ctx)
		cmd.SetArgs([]string{"-f", aliasSensSol, "-a", "say"})
		require.NoError(t, cmd.Execute())

		_, ds, parseErr := tui.ParseSchemaWithDisplay([]byte(capturedSchema))
		require.NoError(t, parseErr)
		require.NotNil(t, ds)
		require.NotNil(t, ds.Form)
		var found bool
		for _, f := range ds.Form.Fields {
			if f.Name == "tokenAlias" {
				found = true
				assert.True(t, f.IsSecret(), "alias tokenAlias of sensitive parameter apiToken must be masked")
				assert.True(t, f.Required, "load-time required alias tokenAlias must be marked required")
			}
		}
		assert.True(t, found, "expected tokenAlias field in form schema")
		assert.Contains(t, outBuf.String(), "hi")
	})
}
