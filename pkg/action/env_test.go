// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package action

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/Masterminds/semver/v3"
	"github.com/google/jsonschema-go/jsonschema"
	"github.com/oakwood-commons/scafctl/pkg/celexp"
	"github.com/oakwood-commons/scafctl/pkg/fingerprint"
	"github.com/oakwood-commons/scafctl/pkg/gotmpl"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/provider/builtin/ociprovider"
	"github.com/oakwood-commons/scafctl/pkg/provider/schemahelper"
	"github.com/oakwood-commons/scafctl/pkg/redact"
	"github.com/oakwood-commons/scafctl/pkg/spec"
	"github.com/oakwood-commons/scafctl/pkg/state"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type envCaptureProvider struct {
	name       string
	acceptsEnv bool
	onExec     func(inputs map[string]any) (*provider.Output, error)
}

func (p *envCaptureProvider) Descriptor() *provider.Descriptor {
	props := map[string]*jsonschema.Schema{
		"command": schemahelper.StringProp("Command to run"),
	}
	if p.acceptsEnv {
		props["env"] = schemahelper.AnyProp("Environment variables")
	}
	return &provider.Descriptor{
		Name:         p.name,
		APIVersion:   "v1",
		Version:      semver.MustParse("1.0.0"),
		Description:  "Test provider for workflow.env inheritance",
		Capabilities: []provider.Capability{provider.CapabilityAction},
		Schema:       schemahelper.ObjectSchema(nil, props),
	}
}

func (p *envCaptureProvider) Execute(_ context.Context, input any) (*provider.Output, error) {
	inMap, _ := input.(map[string]any)
	if p.onExec != nil {
		return p.onExec(inMap)
	}
	return &provider.Output{Data: map[string]any{"receivedEnv": inMap["env"]}}, nil
}

func strLiteralRef(v any) *spec.ValueRef {
	return &spec.ValueRef{Literal: v}
}

func celExprRef(expr string) *spec.ValueRef {
	e := celexp.Expression(expr)
	return &spec.ValueRef{Expr: &e}
}

func tmplRef(t string) *spec.ValueRef {
	gt := gotmpl.GoTemplatingContent(t)
	return &spec.ValueRef{Tmpl: &gt}
}

type mockCredResolver struct {
	token   string
	mints   *atomic.Int32
	onToken func(ctx context.Context, req spec.TokenRef) (string, error)
}

func (m *mockCredResolver) ResolveSecret(_ context.Context, _ string) (string, error) {
	return "", nil
}

func (m *mockCredResolver) ResolveToken(ctx context.Context, req spec.TokenRef) (string, error) {
	if m.onToken != nil {
		return m.onToken(ctx, req)
	}
	m.mints.Add(1)
	return m.token, nil
}

func TestValidateWorkflow_Env(t *testing.T) {
	t.Parallel()

	newBaseActions := func() map[string]*Action {
		return map[string]*Action{
			"prep": {
				Provider: "exec",
				Alias:    "prepOut",
				Inputs:   map[string]*spec.ValueRef{"command": strLiteralRef("echo prep")},
			},
		}
	}

	tests := []struct {
		name        string
		env         map[string]*spec.ValueRef
		wantErrPart string
	}{
		{
			name: "valid literal, resolver, cwd, execution, and credential refs",
			env: map[string]*spec.ValueRef{
				"CGO_ENABLED": strLiteralRef("0"),
				"_PRIVATE_1":  rslvrRef("myResolver"),
				"WORK_DIR":    celExprRef(`__cwd + "/dist"`),
				"EXEC_INFO":   celExprRef(`string(__execution.resolvers)`),
				"SAME_NAME":   celExprRef(`_.prepOut`),
			},
		},
		{
			name: "invalid hyphenated env var name",
			env: map[string]*spec.ValueRef{
				"BAD-NAME": strLiteralRef("1"),
			},
			wantErrPart: `env.BAD-NAME: environment variable name "BAD-NAME" must match`,
		},
		{
			name: "invalid leading digit env var name",
			env: map[string]*spec.ValueRef{
				"1BAD": strLiteralRef("1"),
			},
			wantErrPart: `env.1BAD: environment variable name "1BAD" must match`,
		},
		{
			name: "disallows __actions reference",
			env: map[string]*spec.ValueRef{
				"OUT": celExprRef(`__actions.prep.results.stdout`),
			},
			wantErrPart: "env.OUT: workflow.env cannot reference __actions",
		},
		{
			name: "disallows __item reference",
			env: map[string]*spec.ValueRef{
				"ITEM": celExprRef(`string(__item)`),
			},
			wantErrPart: "env.ITEM: workflow.env cannot reference __item",
		},
		{
			name: "disallows __index reference",
			env: map[string]*spec.ValueRef{
				"IDX": tmplRef(`{{ .__index }}`),
			},
			wantErrPart: "env.IDX: workflow.env cannot reference __index",
		},
		{
			name: "disallows action alias reference in CEL",
			env: map[string]*spec.ValueRef{
				"ALIAS_VAL": celExprRef(`prepOut.results.stdout`),
			},
			wantErrPart: `env.ALIAS_VAL: workflow.env cannot reference action alias "prepOut"`,
		},
		{
			name: "disallows action alias reference in template",
			env: map[string]*spec.ValueRef{
				"ALIAS_TMPL": tmplRef(`{{ .prepOut.results }}`),
			},
			wantErrPart: `env.ALIAS_TMPL: workflow.env cannot reference action alias "prepOut"`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			w := &Workflow{
				Env:     tt.env,
				Actions: newBaseActions(),
			}
			err := ValidateWorkflow(w, nil)
			if tt.wantErrPart == "" {
				require.NoError(t, err)
			} else {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tt.wantErrPart)
			}
		})
	}
}

func TestSchemaAndProviderAcceptsWorkflowEnv(t *testing.T) {
	t.Parallel()

	assert.False(t, SchemaAcceptsWorkflowEnv(nil))
	assert.True(t, SchemaAcceptsWorkflowEnv(schemahelper.AnyProp("unconstrained")))
	assert.True(t, SchemaAcceptsWorkflowEnv(&jsonschema.Schema{Type: "object"}))
	assert.True(t, SchemaAcceptsWorkflowEnv(&jsonschema.Schema{Types: []string{"null", "object"}}))
	assert.True(t, SchemaAcceptsWorkflowEnv(&jsonschema.Schema{
		AnyOf: []*jsonschema.Schema{{Type: "string"}, {Type: "object"}},
	}))
	assert.False(t, SchemaAcceptsWorkflowEnv(schemahelper.StringProp("string only")))

	assert.True(t, ProviderAcceptsWorkflowEnv("exec", nil, nil))
	assert.False(t, ProviderAcceptsWorkflowEnv("file", nil, nil))
	assert.False(t, ProviderAcceptsWorkflowEnv("message", nil, nil))
	assert.False(t, ProviderAcceptsWorkflowEnv("directory", nil, nil))
	assert.False(t, ProviderAcceptsWorkflowEnv("local-dir", nil, map[string]string{"local-dir": "directory"}))
	assert.True(t, ProviderAcceptsWorkflowEnv("local-exec", nil, map[string]string{"local-exec": "scafctl-exec-provider"}))

	calls := map[string]*spec.Call{
		"runShell": {Provider: "exec"},
		"mkDirs":   {Provider: "directory"},
	}
	assert.True(t, AcceptsWorkflowEnv(&Action{CallRef: spec.CallRef{Call: "runShell"}}, calls, nil, nil))
	assert.False(t, AcceptsWorkflowEnv(&Action{CallRef: spec.CallRef{Call: "mkDirs"}}, calls, nil, nil))
}

func TestFilterWorkflowActions_PreservesEnv(t *testing.T) {
	t.Parallel()

	w := &Workflow{
		Env: map[string]*spec.ValueRef{"CGO_ENABLED": strLiteralRef("0")},
		Actions: map[string]*Action{
			"defaultAct":  {Provider: "exec"},
			"explicitAct": {Provider: "exec", Explicit: true},
		},
	}

	bare, err := FilterWorkflowActions(w, nil)
	require.NoError(t, err)
	assert.Equal(t, w.Env, bare.Env)

	targeted, err := FilterWorkflowActions(w, []string{"explicitAct"})
	require.NoError(t, err)
	assert.Equal(t, w.Env, targeted.Env)
}

func TestExecutor_WorkflowEnvInheritancePrecedenceAndEligibility(t *testing.T) {
	t.Parallel()

	reg := newExecMockRegistry()
	reg.register(&envCaptureProvider{name: "exec", acceptsEnv: true})
	reg.register(&envCaptureProvider{name: "directory", acceptsEnv: false})

	calls := map[string]*spec.Call{
		"runCmd": {
			Provider: "exec",
			Inputs: map[string]*spec.ValueRef{
				"command": strLiteralRef("echo call"),
				"env": strLiteralRef(map[string]any{
					"SHARED":    "from-call",
					"CALL_ONLY": "1",
				}),
			},
		},
	}

	w := &Workflow{
		Env: map[string]*spec.ValueRef{
			"CGO_ENABLED": strLiteralRef("0"),
			"SHARED":      rslvrRef("sharedVal"),
			"WORK_DIR":    celExprRef(`__cwd`),
		},
		Actions: map[string]*Action{
			"inheritOnly": {
				Provider: "exec",
				Inputs:   map[string]*spec.ValueRef{"command": strLiteralRef("go build")},
			},
			"overrideStatic": {
				Provider: "exec",
				Inputs: map[string]*spec.ValueRef{
					"command": strLiteralRef("go test -race"),
					"env": strLiteralRef(map[string]any{
						"CGO_ENABLED": "1",
						"ACTION_ONLY": "yes",
					}),
				},
			},
			"overrideDeferred": {
				Provider:  "exec",
				DependsOn: []string{"inheritOnly"},
				Inputs: map[string]*spec.ValueRef{
					"command": strLiteralRef("echo after"),
					"env": strLiteralRef(map[string]any{
						"PREV_STATUS": map[string]any{"expr": `__actions.inheritOnly.status`},
					}),
				},
			},
			"forEachAct": {
				Provider: "exec",
				ForEach: &spec.ForEachClause{
					In: strLiteralRef([]any{"a", "b"}),
				},
				Inputs: map[string]*spec.ValueRef{
					"command": strLiteralRef("echo iter"),
					"env": strLiteralRef(map[string]any{
						"ITEM": map[string]any{"expr": `__item`},
					}),
				},
			},
			"callAct": {
				CallRef: spec.CallRef{Call: "runCmd"},
				Inputs: map[string]*spec.ValueRef{
					"env": strLiteralRef(map[string]any{
						"ACTION_CALL_OVERRIDE": "top",
					}),
				},
			},
			"nonEnvProvider": {
				Provider: "directory",
				Inputs:   map[string]*spec.ValueRef{"command": strLiteralRef("mkdir")},
			},
		},
		Finally: map[string]*Action{
			"cleanup": {
				Provider: "exec",
				Inputs:   map[string]*spec.ValueRef{"command": strLiteralRef("rm -rf tmp")},
			},
		},
	}

	exec := NewExecutor(
		WithRegistry(reg),
		WithCalls(calls),
		WithCwd("/repo/root"),
		WithResolverData(map[string]any{"sharedVal": "from-workflow"}),
	)

	res, err := exec.Execute(context.Background(), w)
	require.NoError(t, err)
	require.Equal(t, ExecutionSucceeded, res.FinalStatus)

	getEnv := func(actionName string) map[string]any {
		t.Helper()
		ar, ok := res.Actions[actionName]
		require.True(t, ok, "missing result for %s", actionName)
		outMap, _ := ar.Results.(map[string]any)
		envMap, _ := outMap["receivedEnv"].(map[string]any)
		return envMap
	}

	assert.Equal(t, map[string]any{
		"CGO_ENABLED": "0",
		"SHARED":      "from-workflow",
		"WORK_DIR":    "/repo/root",
	}, getEnv("inheritOnly"))

	assert.Equal(t, map[string]any{
		"CGO_ENABLED": "1",
		"SHARED":      "from-workflow",
		"WORK_DIR":    "/repo/root",
		"ACTION_ONLY": "yes",
	}, getEnv("overrideStatic"))

	assert.Equal(t, map[string]any{
		"CGO_ENABLED": "0",
		"SHARED":      "from-workflow",
		"WORK_DIR":    "/repo/root",
		"PREV_STATUS": "succeeded",
	}, getEnv("overrideDeferred"))

	assert.Equal(t, map[string]any{
		"CGO_ENABLED": "0",
		"SHARED":      "from-workflow",
		"WORK_DIR":    "/repo/root",
		"ITEM":        "a",
	}, getEnv("forEachAct[0]"))

	assert.Equal(t, map[string]any{
		"CGO_ENABLED":          "0",
		"SHARED":               "from-call",
		"WORK_DIR":             "/repo/root",
		"CALL_ONLY":            "1",
		"ACTION_CALL_OVERRIDE": "top",
	}, getEnv("callAct"))

	assert.Equal(t, map[string]any{
		"CGO_ENABLED": "0",
		"SHARED":      "from-workflow",
		"WORK_DIR":    "/repo/root",
	}, getEnv("cleanup"))

	dirOut, _ := res.Actions["nonEnvProvider"].Results.(map[string]any)
	assert.Nil(t, dirOut["receivedEnv"], "provider without env schema property must not receive workflow.env")
}

func TestBuildGraph_WorkflowEnvLazyWhenNoActionAcceptsEnv(t *testing.T) {
	t.Parallel()

	reg := newExecMockRegistry()
	reg.register(&envCaptureProvider{name: "directory", acceptsEnv: false})

	w := &Workflow{
		Env: map[string]*spec.ValueRef{
			"UNRESOLVED": rslvrRef("missingResolver"),
		},
		Actions: map[string]*Action{
			"clean": {
				Provider: "directory",
				Inputs:   map[string]*spec.ValueRef{"command": strLiteralRef("rm")},
			},
		},
	}

	graph, err := BuildGraph(context.Background(), w, map[string]any{}, &BuildGraphOptions{Registry: reg})
	require.NoError(t, err, "workflow.env must not be evaluated when no selected action accepts env")
	assert.NotContains(t, graph.Actions["clean"].MaterializedInputs, "env")
}

func TestExecutor_WorkflowEnvCredentialCachingAndMasking(t *testing.T) {
	t.Parallel()

	tmpDir := t.TempDir()
	srcFile := filepath.Join(tmpDir, "main.go")
	require.NoError(t, os.WriteFile(srcFile, []byte("package main\n"), 0o600))

	var tokenMints atomic.Int32
	var execRuns atomic.Int32

	reg := newExecMockRegistry()
	reg.register(&envCaptureProvider{
		name:       "exec",
		acceptsEnv: true,
		onExec: func(inputs map[string]any) (*provider.Output, error) {
			execRuns.Add(1)
			return &provider.Output{Data: map[string]any{"ok": true, "envSeen": inputs["env"]}}, nil
		},
	})

	tokReq := &spec.TokenRef{Handler: "entra"}
	w := &Workflow{
		Env: map[string]*spec.ValueRef{
			"PIN":   rslvrRef("shortPin"),
			"TOKEN": {Token: tokReq},
		},
		Actions: map[string]*Action{
			"build": {
				Provider: "exec",
				Sources:  []string{"*.go"},
				Inputs:   map[string]*spec.ValueRef{"command": strLiteralRef("go build")},
			},
			"publicOverride": {
				Provider: "exec",
				Inputs: map[string]*spec.ValueRef{
					"command": strLiteralRef("echo override"),
					"env": strLiteralRef(map[string]any{
						"PIN": "public-value",
					}),
				},
			},
		},
	}

	stateData := state.NewData()
	checker := fingerprint.NewChecker(stateData)

	makeCtx := func(liveToken string) context.Context {
		ctx := redact.WithTracker(context.Background(), redact.NewTracker())
		return spec.WithCredentialResolver(ctx, &mockCredResolver{
			token: liveToken,
			mints: &tokenMints,
		})
	}

	exec1 := NewExecutor(
		WithRegistry(reg),
		WithCwd(tmpDir),
		WithFingerprintChecker(checker),
		WithResolverData(map[string]any{"shortPin": "7"}),
		WithSensitiveResolvers(map[string]bool{"shortPin": true}),
	)
	res1, err := exec1.Execute(makeCtx("jwt-round-1"), w)
	require.NoError(t, err)
	assert.Equal(t, int32(2), execRuns.Load())
	assert.Equal(t, int32(1), tokenMints.Load(), "workflow.env token should be minted once across actions in one run")

	buildInputsEnv, _ := res1.Actions["build"].Inputs["env"].(map[string]any)
	assert.Equal(t, redact.RedactedPlaceholder, buildInputsEnv["PIN"], "<4-byte sensitive resolver in workflow.env must be structurally masked")
	assert.Equal(t, redact.RedactedPlaceholder, buildInputsEnv["TOKEN"])

	overrideInputsEnv, _ := res1.Actions["publicOverride"].Inputs["env"].(map[string]any)
	assert.Equal(t, "public-value", overrideInputsEnv["PIN"], "non-secret per-action literal override must not be masked")

	// Second run with rotated JWT: build has unchanged sources + symbolic credential identity so it must be skipped!
	exec2 := NewExecutor(
		WithRegistry(reg),
		WithCwd(tmpDir),
		WithFingerprintChecker(checker),
		WithResolverData(map[string]any{"shortPin": "7"}),
		WithSensitiveResolvers(map[string]bool{"shortPin": true}),
	)
	res2, err := exec2.Execute(makeCtx("jwt-round-2-rotated"), w)
	require.NoError(t, err)
	assert.Equal(t, StatusSkipped, res2.Actions["build"].Status)
	assert.Equal(t, SkipReasonUpToDate, res2.Actions["build"].SkipReason)

	// Graph-level redaction also masks <4-byte sensitive resolver values in workflow.env.
	graphOnlyW := &Workflow{
		Env: map[string]*spec.ValueRef{"PIN": rslvrRef("shortPin")},
		Actions: map[string]*Action{
			"a": {Provider: "exec", Inputs: map[string]*spec.ValueRef{"command": strLiteralRef("echo")}},
		},
	}
	g, err := BuildGraph(context.Background(), graphOnlyW, map[string]any{"shortPin": "7"}, &BuildGraphOptions{Registry: reg})
	require.NoError(t, err)
	RedactGraphInputs(g, redact.NewTracker(), map[string]bool{"shortPin": true})
	gEnv, _ := g.Actions["a"].MaterializedInputs["env"].(map[string]any)
	assert.Equal(t, redact.RedactedPlaceholder, gEnv["PIN"])
}

func TestExecutor_WorkflowEnv_CancelledMainRetriesInFinally(t *testing.T) {
	t.Parallel()

	var sawLiveCleanupToken atomic.Value
	reg := newExecMockRegistry()
	reg.register(&envCaptureProvider{
		name:       "exec",
		acceptsEnv: true,
		onExec: func(inputs map[string]any) (*provider.Output, error) {
			if envMap, ok := inputs["env"].(map[string]any); ok {
				sawLiveCleanupToken.Store(envMap["CLEANUP_TOKEN"])
			}
			return &provider.Output{Data: map[string]any{"receivedEnv": inputs["env"]}}, nil
		},
	})

	runCtx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var tokenCalls atomic.Int32
	credResolver := &mockCredResolver{
		onToken: func(ctx context.Context, _ spec.TokenRef) (string, error) {
			if tokenCalls.Add(1) == 1 {
				cancel()
				return "", ctx.Err()
			}
			if ctx.Err() != nil {
				return "", ctx.Err()
			}
			return "cleanup-token-value", nil
		},
	}

	w := &Workflow{
		Env: map[string]*spec.ValueRef{
			"CLEANUP_TOKEN": {Token: &spec.TokenRef{Handler: "entra"}},
		},
		Actions: map[string]*Action{
			"mainAct": {
				Provider: "exec",
				Inputs:   map[string]*spec.ValueRef{"command": strLiteralRef("echo main")},
			},
		},
		Finally: map[string]*Action{
			"cleanup": {
				Provider: "exec",
				Inputs:   map[string]*spec.ValueRef{"command": strLiteralRef("echo cleanup")},
			},
		},
	}

	exec := NewExecutor(WithRegistry(reg))
	ctx := spec.WithCredentialResolver(redact.WithTracker(runCtx, redact.NewTracker()), credResolver)
	res, err := exec.Execute(ctx, w)
	require.NoError(t, err)
	assert.Equal(t, ExecutionCancelled, res.FinalStatus)
	assert.Equal(t, int32(2), tokenCalls.Load(), "finally must retry workflow.env after main-phase cancellation")
	require.Contains(t, res.Actions, "cleanup")
	assert.Equal(t, StatusSucceeded, res.Actions["cleanup"].Status)
	assert.Equal(t, "cleanup-token-value", sawLiveCleanupToken.Load(), "finally provider execution must receive the live unredacted token")
	outMap, _ := res.Actions["cleanup"].Results.(map[string]any)
	envMap, _ := outMap["receivedEnv"].(map[string]any)
	assert.Equal(t, redact.RedactedPlaceholder, envMap["CLEANUP_TOKEN"], "run-scoped redaction tracker must still redact token in recorded results")
}

func TestExecutor_WorkflowEnv_CallDedupDistinguishesEnvOverrides(t *testing.T) {
	t.Parallel()

	var execCount atomic.Int32
	reg := newExecMockRegistry()
	reg.register(&envCaptureProvider{
		name:       "exec",
		acceptsEnv: true,
		onExec: func(inputs map[string]any) (*provider.Output, error) {
			execCount.Add(1)
			return &provider.Output{Data: map[string]any{"receivedEnv": inputs["env"]}}, nil
		},
	})

	calls := map[string]*spec.Call{
		"compile": {
			Provider: "exec",
			Dedup:    true,
			Inputs: map[string]*spec.ValueRef{
				"command": strLiteralRef("go build"),
			},
		},
	}

	w := &Workflow{
		Env: map[string]*spec.ValueRef{
			"CGO_ENABLED": strLiteralRef("0"),
		},
		Actions: map[string]*Action{
			"buildStaticA": {
				CallRef: spec.CallRef{Call: "compile"},
				Inputs: map[string]*spec.ValueRef{
					"env": strLiteralRef(map[string]any{"MODE": "a"}),
				},
			},
			"buildStaticB": {
				CallRef:   spec.CallRef{Call: "compile"},
				DependsOn: []string{"buildStaticA"},
				Inputs: map[string]*spec.ValueRef{
					"env": strLiteralRef(map[string]any{"MODE": "b"}),
				},
			},
			"buildStaticADup": {
				CallRef:   spec.CallRef{Call: "compile"},
				DependsOn: []string{"buildStaticB"},
				Inputs: map[string]*spec.ValueRef{
					"env": strLiteralRef(map[string]any{"MODE": "a"}),
				},
			},
		},
	}

	exec := NewExecutor(WithRegistry(reg), WithCalls(calls))
	res, err := exec.Execute(context.Background(), w)
	require.NoError(t, err)
	assert.Equal(t, ExecutionSucceeded, res.FinalStatus)
	assert.Equal(t, int32(2), execCount.Load(), "distinct per-action inputs.env overrides must not collide in call dedup")

	getMode := func(act string) any {
		outMap, _ := res.Actions[act].Results.(map[string]any)
		envMap, _ := outMap["receivedEnv"].(map[string]any)
		return envMap["MODE"]
	}
	assert.Equal(t, "a", getMode("buildStaticA"))
	assert.Equal(t, "b", getMode("buildStaticB"))
	assert.Equal(t, "a", getMode("buildStaticADup"))
}

func TestExecute_WorkflowEnv_SharedStaticSnapshotAndActionOverrideSeparation(t *testing.T) {
	t.Parallel()

	reg := newExecMockRegistry()
	reg.register(&envCaptureProvider{name: "exec", acceptsEnv: true})

	calls := map[string]*spec.Call{
		"runTask": {
			Provider: "exec",
			Inputs: map[string]*spec.ValueRef{
				"command": strLiteralRef("echo call"),
				"env":     strLiteralRef(map[string]any{"CALL_ONLY": "yes"}),
			},
		},
	}

	workDir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(workDir, "src.txt"), []byte("hello"), 0o600))

	var staticEvalCount atomic.Int32
	var callOverrideEvalCount atomic.Int32
	resolverData := map[string]any{
		"nextRunID": func() string {
			return fmt.Sprintf("run-%d", staticEvalCount.Add(1))
		},
		"nextCallOverrideID": func() string {
			return fmt.Sprintf("ovr-%d", callOverrideEvalCount.Add(1))
		},
	}

	w := &Workflow{
		Env: map[string]*spec.ValueRef{
			"RUN_ID":   tmplRef("{{ call .nextRunID }}"),
			"WORK_DIR": celExprRef("__cwd"),
		},
		Actions: map[string]*Action{
			"directWithOverride": {
				Provider: "exec",
				Sources:  []string{"src.txt"},
				Inputs: map[string]*spec.ValueRef{
					"command": strLiteralRef("echo direct"),
					"env":     strLiteralRef(map[string]any{"CUSTOM": "override"}),
				},
			},
			"callAction": {
				CallRef:   spec.CallRef{Call: "runTask"},
				DependsOn: []string{"directWithOverride"},
				Sources:   []string{"src.txt"},
				Inputs: map[string]*spec.ValueRef{
					"env": strLiteralRef(map[string]any{
						"CALL_OVR": map[string]any{"tmpl": "{{ call .nextCallOverrideID }}"},
					}),
				},
			},
		},
		Finally: map[string]*Action{
			"cleanup": {
				Provider: "exec",
				Inputs: map[string]*spec.ValueRef{
					"command": strLiteralRef("echo cleanup"),
				},
			},
		},
	}

	fpChecker := fingerprint.NewChecker(state.NewData())
	exec := NewExecutor(
		WithRegistry(reg),
		WithCalls(calls),
		WithCwd(workDir),
		WithResolverData(resolverData),
		WithFingerprintChecker(fpChecker),
	)
	res, err := exec.Execute(context.Background(), w)
	require.NoError(t, err)
	assert.Equal(t, ExecutionSucceeded, res.FinalStatus)
	assert.Equal(t, int32(1), staticEvalCount.Load(), "static workflow.env entries must evaluate once per run across BuildGraph, runtime, and fingerprinting")
	assert.Equal(t, int32(1), callOverrideEvalCount.Load(), "static call action inputs.env override must reuse MaterializedInputs across execution and fingerprinting")

	getEnv := func(act string) map[string]any {
		outMap, _ := res.Actions[act].Results.(map[string]any)
		envMap, _ := outMap["receivedEnv"].(map[string]any)
		return envMap
	}

	directEnv := getEnv("directWithOverride")
	callEnv := getEnv("callAction")
	finallyEnv := getEnv("cleanup")

	runID, _ := directEnv["RUN_ID"].(string)
	require.NotEmpty(t, runID)
	assert.Equal(t, runID, callEnv["RUN_ID"], "direct and call actions must share the same evaluated static workflow.env snapshot")
	assert.Equal(t, runID, finallyEnv["RUN_ID"], "finally actions must share the same evaluated static workflow.env snapshot")

	assert.Equal(t, workDir, directEnv["WORK_DIR"])
	assert.Equal(t, "override", directEnv["CUSTOM"])
	assert.Equal(t, workDir, callEnv["WORK_DIR"])
	assert.Equal(t, "yes", callEnv["CALL_ONLY"])

	// Second execution against recorded fingerprints sees matching RUN_ID/inputs when only static resolver values exist;
	// here guid.new() changes across separate runs, so verify fingerprint check sees the new run's single RUN_ID consistently.
	fpCheckRes, fpErr := fpChecker.Check(context.Background(), "directWithOverride", []string{"src.txt"}, nil, workDir, map[string]any{
		"command": "echo direct",
		"env": map[string]any{
			"RUN_ID":   runID,
			"WORK_DIR": workDir,
			"CUSTOM":   "override",
		},
	})
	require.NoError(t, fpErr)
	assert.False(t, fpCheckRes.Stale, "fingerprint inputs must use the same static workflow.env snapshot as live execution")
}

func BenchmarkBuildGraph_WorkflowEnv(b *testing.B) {
	reg := newExecMockRegistry()
	reg.register(&envCaptureProvider{name: "exec", acceptsEnv: true})
	reg.register(&envCaptureProvider{name: "message", acceptsEnv: false})

	w := &Workflow{
		Env: map[string]*spec.ValueRef{
			"CGO_ENABLED": strLiteralRef("0"),
			"GOWORK":      strLiteralRef("off"),
			"APP_VER":     rslvrRef("version"),
		},
		Actions: map[string]*Action{
			"build": {
				Provider: "exec",
				Inputs:   map[string]*spec.ValueRef{"command": strLiteralRef("go build ./...")},
			},
			"testRace": {
				Provider:  "exec",
				DependsOn: []string{"build"},
				Inputs: map[string]*spec.ValueRef{
					"command": strLiteralRef("go test -race ./..."),
					"env":     strLiteralRef(map[string]any{"CGO_ENABLED": "1"}),
				},
			},
			"notify": {
				Provider:  "message",
				DependsOn: []string{"testRace"},
				Inputs:    map[string]*spec.ValueRef{"command": strLiteralRef("done")},
			},
		},
	}
	resolverData := map[string]any{"version": "1.0.0"}
	opts := &BuildGraphOptions{Registry: reg}
	ctx := context.Background()

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		_, _ = BuildGraph(ctx, w, resolverData, opts)
	}
}

func TestBuildGraph_DeferredWorkflowEnvRecordedInDeferredInputs(t *testing.T) {
	t.Parallel()

	wf := &Workflow{
		Env: map[string]*spec.ValueRef{
			"STATIC_VAR": strLiteralRef("1"),
			"WORK_DIR":   celExprRef("__cwd"),
			"CUSTOM_DIR": celExprRef("__cwd + '/ignored'"),
		},
		Actions: map[string]*Action{
			"build": {
				Provider: "exec",
				Inputs: map[string]*spec.ValueRef{
					"command": strLiteralRef("go build"),
					"env": strLiteralRef(map[string]any{
						"CUSTOM_DIR": "/explicit",
					}),
				},
			},
		},
	}

	g, err := BuildGraph(context.Background(), wf, map[string]any{}, nil)
	require.NoError(t, err)
	ea := g.Actions["build"]
	require.NotNil(t, ea)

	// Static workflow.env + explicit override materialized at plan time.
	assert.Equal(t, map[string]any{
		"STATIC_VAR": "1",
		"CUSTOM_DIR": "/explicit",
	}, ea.MaterializedInputs["env"])

	// Non-overridden deferred workflow.env entry is surfaced in DeferredInputs for dry-run / graph previews.
	require.Contains(t, ea.DeferredInputs, "env.WORK_DIR")
	assert.Equal(t, "__cwd", ea.DeferredInputs["env.WORK_DIR"].Summary())
	assert.True(t, ea.DeferredInputs["env.WORK_DIR"].Deferred)
	assert.NotContains(t, ea.DeferredInputs, "env.CUSTOM_DIR")

	// Runtime Executor resolves WORK_DIR into inputs["env"] without injecting a top-level "env.WORK_DIR" input.
	var capturedInputs map[string]any
	reg := newMockRegistry()
	reg.Register("exec", &envCaptureProvider{
		name:       "exec",
		acceptsEnv: true,
		onExec: func(inputs map[string]any) (*provider.Output, error) {
			capturedInputs = inputs
			return &provider.Output{Data: map[string]any{"exitCode": 0}}, nil
		},
	})
	exec := NewExecutor(
		WithRegistry(reg),
		WithCwd("/repo/work"),
		WithResolverData(map[string]any{}),
	)
	res, runErr := exec.Execute(context.Background(), wf)
	require.NoError(t, runErr)
	require.Equal(t, ExecutionSucceeded, res.FinalStatus)
	assert.NotContains(t, capturedInputs, "env.WORK_DIR")
	assert.Equal(t, map[string]any{
		"STATIC_VAR": "1",
		"WORK_DIR":   "/repo/work",
		"CUSTOM_DIR": "/explicit",
	}, capturedInputs["env"])
}

func TestDescriptorAcceptsWorkflowEnv_BuiltinOCIExcluded(t *testing.T) {
	t.Parallel()

	assert.False(t, DescriptorAcceptsWorkflowEnv(ociprovider.New().Descriptor()),
		"oci inputs.env configures container image Config.Env and must not inherit workflow.env")
}
