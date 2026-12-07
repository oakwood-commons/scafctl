// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package action

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"text/template"
	"time"

	"github.com/oakwood-commons/scafctl/pkg/celexp"
	"github.com/oakwood-commons/scafctl/pkg/gotmpl"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/redact"
	"github.com/oakwood-commons/scafctl/pkg/spec"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func strPtr(s string) *string { return &s }

func exprPtr(s string) *celexp.Expression {
	e := celexp.Expression(s)
	return &e
}

func tmplPtr(s string) *gotmpl.GoTemplatingContent {
	t := gotmpl.GoTemplatingContent(s)
	return &t
}

func TestValidateWorkflow_Outputs(t *testing.T) {
	t.Parallel()

	reg := newExecMockRegistry()
	reg.register(&execMockProvider{name: "exec"})

	t.Run("valid outputs referencing actions, finally, and resolvers", func(t *testing.T) {
		t.Parallel()
		w := &Workflow{
			Actions: map[string]*Action{
				"deploy": {Provider: "exec"},
			},
			Finally: map[string]*Action{
				"notify": {Provider: "exec"},
			},
			Outputs: map[string]*WorkflowOutput{
				"appUrl": {
					Description: "Deployed URL",
					Value:       &spec.ValueRef{Expr: exprPtr("__actions.deploy.results.url")},
				},
				"notifyStatus": {
					Value: &spec.ValueRef{Expr: exprPtr("__actions.notify.status")},
				},
				"envName": {
					Value: &spec.ValueRef{Resolver: strPtr("env")},
				},
				"rendered": {
					Value: &spec.ValueRef{Tmpl: tmplPtr("https://{{ ._.host }}/app")},
				},
				"literalVal": {
					Value: &spec.ValueRef{Literal: "static-ok"},
				},
			},
		}

		require.NoError(t, ValidateWorkflow(w, reg))
	})

	t.Run("invalid output definitions are rejected", func(t *testing.T) {
		t.Parallel()
		w := &Workflow{
			Actions: map[string]*Action{
				"deploy": {Provider: "exec"},
			},
			Outputs: map[string]*WorkflowOutput{
				"__reserved": {
					Value: &spec.ValueRef{Literal: "x"},
				},
				"bad[0]": {
					Value: &spec.ValueRef{Literal: "x"},
				},
				"nilDef": nil,
				"missingValue": {
					Description: "no value",
				},
				"unknownAction": {
					Value: &spec.ValueRef{Expr: exprPtr("__actions.nope.results.x")},
				},
				"usesItem": {
					Value: &spec.ValueRef{Expr: exprPtr("__item")},
				},
				"usesIndex": {
					Value: &spec.ValueRef{Expr: exprPtr("__index")},
				},
			},
		}

		err := ValidateWorkflow(w, reg)
		require.Error(t, err)
		errStr := err.Error()
		assert.Contains(t, errStr, "starting with '__' are reserved")
		assert.Contains(t, errStr, "cannot contain '[' or ']'")
		assert.Contains(t, errStr, "output definition cannot be nil")
		assert.Contains(t, errStr, "output value is required")
		assert.Contains(t, errStr, `__actions reference to "nope": action not found`)
		assert.Contains(t, errStr, "cannot reference __item")
		assert.Contains(t, errStr, "cannot reference __index")
	})
}

func TestExecutor_WorkflowOutputs(t *testing.T) {
	t.Parallel()

	t.Run("evaluates literal, rslvr, expr, tmpl, alias, and finally references", func(t *testing.T) {
		t.Parallel()
		reg := newExecMockRegistry()
		reg.register(&execMockProvider{
			name: "exec",
			execute: func(_ context.Context, input any) (*provider.Output, error) {
				in := input.(map[string]any)
				return &provider.Output{Data: map[string]any{"out": in["name"]}}, nil
			},
		})

		w := &Workflow{
			Actions: map[string]*Action{
				"create-app": {
					Alias:    "app",
					Provider: "exec",
					Inputs:   map[string]*spec.ValueRef{"name": {Literal: "app-42"}},
				},
			},
			Finally: map[string]*Action{
				"audit": {
					Provider: "exec",
					Inputs:   map[string]*spec.ValueRef{"name": {Literal: "recorded"}},
				},
			},
			Outputs: map[string]*WorkflowOutput{
				"appId": {
					Description: "Created app ID",
					Value:       &spec.ValueRef{Expr: exprPtr("__actions['create-app'].results.out")},
				},
				"viaAlias": {
					Value: &spec.ValueRef{Expr: exprPtr("app.results.out + '-alias'")},
				},
				"fromFinally": {
					Value: &spec.ValueRef{Expr: exprPtr("__actions.audit.results.out")},
				},
				"url": {
					Value: &spec.ValueRef{Tmpl: tmplPtr("https://{{ ._.host }}/{{ .__actions.audit.results.out }}")},
				},
				"fromResolver": {
					Value: &spec.ValueRef{Resolver: strPtr("host")},
				},
				"constant": {
					Value: &spec.ValueRef{Literal: 200},
				},
			},
		}

		exec := NewExecutor(
			WithRegistry(reg),
			WithResolverData(map[string]any{"host": "example.test"}),
		)
		res, err := exec.Execute(context.Background(), w)
		require.NoError(t, err)
		assert.Equal(t, ExecutionSucceeded, res.FinalStatus)
		require.Len(t, res.Outputs, 6)

		assert.Equal(t, "app-42", res.Outputs["appId"].Value)
		assert.Equal(t, "Created app ID", res.Outputs["appId"].Description)
		assert.Empty(t, res.Outputs["appId"].Warning)
		assert.Equal(t, "app-42-alias", res.Outputs["viaAlias"].Value)
		assert.Equal(t, "recorded", res.Outputs["fromFinally"].Value)
		assert.Equal(t, "https://example.test/recorded", res.Outputs["url"].Value)
		assert.Equal(t, "example.test", res.Outputs["fromResolver"].Value)
		assert.Equal(t, 200, res.Outputs["constant"].Value)
	})

	t.Run("failed action reference yields nil plus warning while other outputs still evaluate", func(t *testing.T) {
		t.Parallel()
		reg := newExecMockRegistry()
		reg.register(&execMockProvider{
			name: "ok",
			execute: func(_ context.Context, _ any) (*provider.Output, error) {
				return &provider.Output{Data: map[string]any{"id": "good-1"}}, nil
			},
		})
		reg.register(&execMockProvider{
			name: "boom",
			execute: func(_ context.Context, _ any) (*provider.Output, error) {
				return nil, errors.New("boom failed")
			},
		})

		w := &Workflow{
			Actions: map[string]*Action{
				"first": {Provider: "ok"},
				"second": {
					Alias:     "sec",
					Provider:  "boom",
					DependsOn: []string{"first"},
				},
			},
			Outputs: map[string]*WorkflowOutput{
				"goodOut": {
					Value: &spec.ValueRef{Expr: exprPtr("__actions.first.results.id")},
				},
				"badOut": {
					Value: &spec.ValueRef{Expr: exprPtr("__actions.second.results.id")},
				},
				"badAliasOut": {
					Value: &spec.ValueRef{Expr: exprPtr("sec.results.id")},
				},
			},
		}

		exec := NewExecutor(WithRegistry(reg))
		res, err := exec.Execute(context.Background(), w)
		require.Error(t, err)
		require.NotNil(t, res)
		assert.Equal(t, ExecutionFailed, res.FinalStatus)

		assert.Equal(t, "good-1", res.Outputs["goodOut"].Value)
		assert.Empty(t, res.Outputs["goodOut"].Warning)

		assert.Nil(t, res.Outputs["badOut"].Value)
		assert.Contains(t, res.Outputs["badOut"].Warning, "second (failed)")

		assert.Nil(t, res.Outputs["badAliasOut"].Value)
		assert.Contains(t, res.Outputs["badAliasOut"].Warning, "second (failed)")
	})

	t.Run("skipped action reference yields nil plus warning without failing run", func(t *testing.T) {
		t.Parallel()
		reg := newExecMockRegistry()
		reg.register(&execMockProvider{
			name: "ok",
			execute: func(_ context.Context, _ any) (*provider.Output, error) {
				return &provider.Output{Data: map[string]any{"v": "ran"}}, nil
			},
		})

		falseExpr := celexp.Expression("false")
		w := &Workflow{
			Actions: map[string]*Action{
				"always": {Provider: "ok"},
				"opt": {
					Provider: "ok",
					When:     &spec.Condition{Expr: &falseExpr},
				},
			},
			Outputs: map[string]*WorkflowOutput{
				"ranOut": {
					Value: &spec.ValueRef{Expr: exprPtr("__actions.always.results.v")},
				},
				"optOut": {
					Value: &spec.ValueRef{Expr: exprPtr("__actions.opt.results.v")},
				},
			},
		}

		exec := NewExecutor(WithRegistry(reg))
		res, err := exec.Execute(context.Background(), w)
		require.NoError(t, err)
		assert.Equal(t, ExecutionSucceeded, res.FinalStatus)
		assert.Equal(t, "ran", res.Outputs["ranOut"].Value)
		assert.Nil(t, res.Outputs["optOut"].Value)
		assert.Contains(t, res.Outputs["optOut"].Warning, "opt (skipped)")
	})

	t.Run("timeout action reference yields nil plus warning", func(t *testing.T) {
		t.Parallel()
		reg := newExecMockRegistry()
		reg.register(&execMockProvider{
			name: "slow",
			execute: func(ctx context.Context, _ any) (*provider.Output, error) {
				select {
				case <-ctx.Done():
					return nil, ctx.Err()
				case <-time.After(5 * time.Second):
					return &provider.Output{Data: map[string]any{"v": "done"}}, nil
				}
			},
		})

		w := &Workflow{
			Actions: map[string]*Action{
				"slowStep": {
					Provider: "slow",
				},
			},
			Outputs: map[string]*WorkflowOutput{
				"slowOut": {
					Value: &spec.ValueRef{Expr: exprPtr("__actions.slowStep.results.v")},
				},
			},
		}

		exec := NewExecutor(WithRegistry(reg), WithDefaultTimeout(30*time.Millisecond))
		res, err := exec.Execute(context.Background(), w)
		require.Error(t, err)
		require.NotNil(t, res)
		assert.Nil(t, res.Outputs["slowOut"].Value)
		assert.Contains(t, res.Outputs["slowOut"].Warning, "slowStep (timeout)")
	})

	t.Run("genuine expression or template error fails the run", func(t *testing.T) {
		t.Parallel()
		reg := newExecMockRegistry()
		reg.register(&execMockProvider{
			name: "ok",
			execute: func(_ context.Context, _ any) (*provider.Output, error) {
				return &provider.Output{Data: map[string]any{"v": "ok"}}, nil
			},
		})

		w := &Workflow{
			Actions: map[string]*Action{
				"step": {Provider: "ok"},
			},
			Outputs: map[string]*WorkflowOutput{
				"brokenExpr": {
					Value: &spec.ValueRef{Expr: exprPtr("1 / 0")},
				},
				"brokenTmpl": {
					Value: &spec.ValueRef{Tmpl: tmplPtr("{{ .missingKey }}")},
				},
			},
		}

		exec := NewExecutor(WithRegistry(reg))
		res, err := exec.Execute(context.Background(), w)
		require.Error(t, err)
		require.NotNil(t, res)
		assert.Equal(t, ExecutionFailed, res.FinalStatus)
		assert.Contains(t, err.Error(), `workflow output "brokenExpr"`)
		assert.Contains(t, err.Error(), `workflow output "brokenTmpl"`)
	})

	t.Run("sensitive output is tracked on redact.Tracker and masked in BuildOutputData including short values", func(t *testing.T) {
		t.Parallel()
		reg := newExecMockRegistry()
		reg.register(&execMockProvider{
			name: "ok",
			execute: func(_ context.Context, _ any) (*provider.Output, error) {
				return &provider.Output{Data: map[string]any{
					"token": "top-secret-token-999",
					"pin":   "42",
					"pub":   "public-info",
				}}, nil
			},
		})

		w := &Workflow{
			Actions: map[string]*Action{
				"mint": {Provider: "ok"},
			},
			Outputs: map[string]*WorkflowOutput{
				"token": {
					Sensitive: true,
					Value:     &spec.ValueRef{Expr: exprPtr("__actions.mint.results.token")},
				},
				"pin": {
					Sensitive: true,
					Value:     &spec.ValueRef{Expr: exprPtr("__actions.mint.results.pin")},
				},
				"pub": {
					Value: &spec.ValueRef{Expr: exprPtr("__actions.mint.results.pub")},
				},
			},
		}

		tracker := redact.NewTracker()
		ctx := redact.WithTracker(context.Background(), tracker)

		exec := NewExecutor(WithRegistry(reg))
		res, err := exec.Execute(ctx, w)
		require.NoError(t, err)

		// In-memory ExecutionResult retains real values for parent consumers.
		assert.Equal(t, "top-secret-token-999", res.Outputs["token"].Value)
		assert.True(t, res.Outputs["token"].Sensitive)
		assert.Equal(t, "42", res.Outputs["pin"].Value)
		assert.True(t, res.Outputs["pin"].Sensitive)

		// Tracker registered the sensitive value for stream/log/error scrubbing.
		assert.Equal(t, "leaked "+redact.RedactedPlaceholder, tracker.RedactString("leaked top-secret-token-999"))

		// BuildOutputData explicitly masks all sensitive outputs (even short <4-byte values).
		outData := BuildOutputData(res, nil)
		outMap, ok := outData["outputs"].(map[string]any)
		require.True(t, ok)
		assert.Equal(t, redact.RedactedPlaceholder, outMap["token"])
		assert.Equal(t, redact.RedactedPlaceholder, outMap["pin"])
		assert.Equal(t, "public-info", outMap["pub"])
	})

	t.Run("FilterWorkflowActions preserves Outputs in bare and targeted modes", func(t *testing.T) {
		t.Parallel()
		outputs := map[string]*WorkflowOutput{
			"url": {Value: &spec.ValueRef{Literal: "https://example.test"}},
		}
		w := &Workflow{
			Actions: map[string]*Action{
				"main": {Provider: "exec"},
				"opt":  {Provider: "exec", Explicit: true},
			},
			Outputs: outputs,
		}

		bare, err := FilterWorkflowActions(w, nil)
		require.NoError(t, err)
		assert.Equal(t, outputs, bare.Outputs)

		targeted, err := FilterWorkflowActions(w, []string{"opt"})
		require.NoError(t, err)
		assert.Equal(t, outputs, targeted.Outputs)
	})
}

func BenchmarkExecutor_EvaluateOutputs(b *testing.B) {
	reg := newExecMockRegistry()
	reg.register(&execMockProvider{
		name: "ok",
		execute: func(_ context.Context, _ any) (*provider.Output, error) {
			return &provider.Output{Data: map[string]any{"id": "app-123", "host": "svc.local"}}, nil
		},
	})

	w := &Workflow{
		Actions: map[string]*Action{
			"deploy": {Provider: "ok"},
		},
		Outputs: map[string]*WorkflowOutput{
			"appId": {Value: &spec.ValueRef{Expr: exprPtr("__actions.deploy.results.id")}},
			"url":   {Value: &spec.ValueRef{Tmpl: tmplPtr("https://{{ ._.domain }}/{{ .__actions.deploy.results.id }}")}},
			"env":   {Value: &spec.ValueRef{Resolver: strPtr("env")}},
			"code":  {Value: &spec.ValueRef{Literal: 200}},
		},
	}

	exec := NewExecutor(
		WithRegistry(reg),
		WithResolverData(map[string]any{"domain": "example.test", "env": "prod"}),
	)
	ctx := context.Background()
	graph, err := BuildGraph(ctx, w, exec.resolverData, &BuildGraphOptions{Registry: reg})
	if err != nil {
		b.Fatalf("BuildGraph failed: %v", err)
	}
	exec.actionContext.MarkSucceeded("deploy", map[string]any{"id": "app-123", "host": "svc.local"})

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		res := &ExecutionResult{Actions: map[string]*ActionResult{}}
		if _, err := exec.evaluateOutputs(ctx, w, graph, res); err != nil {
			b.Fatalf("evaluateOutputs failed: %v", err)
		}
	}
}

func TestValidateWorkflow_Outputs_DisallowedPhaseVarsAndTemplateIndex(t *testing.T) {
	t.Parallel()

	for _, varName := range []string{"__error", "__self", "__result", "__plan", "__params"} {
		t.Run("disallows_"+varName, func(t *testing.T) {
			t.Parallel()
			w := &Workflow{
				Actions: map[string]*Action{
					"step": {Provider: "exec"},
				},
				Outputs: map[string]*WorkflowOutput{
					"bad": {Value: &spec.ValueRef{Expr: exprPtr(varName)}},
				},
			}
			err := ValidateWorkflow(w, nil)
			require.Error(t, err)
			assert.Contains(t, err.Error(), varName)
		})
	}

	t.Run("rejects unknown action in template index __actions", func(t *testing.T) {
		t.Parallel()
		w := &Workflow{
			Actions: map[string]*Action{
				"create-app": {Provider: "exec"},
			},
			Outputs: map[string]*WorkflowOutput{
				"bad": {Value: &spec.ValueRef{Tmpl: tmplPtr(`{{ (index .__actions "no-such-action").results.id }}`)}},
			},
		}
		err := ValidateWorkflow(w, nil)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "no-such-action")
	})

	t.Run("accepts known hyphenated action in template index __actions", func(t *testing.T) {
		t.Parallel()
		w := &Workflow{
			Actions: map[string]*Action{
				"create-app": {Provider: "exec"},
			},
			Outputs: map[string]*WorkflowOutput{
				"good": {Value: &spec.ValueRef{Tmpl: tmplPtr(`{{ (index .__actions "create-app").results.id }}`)}},
			},
		}
		assert.NoError(t, ValidateWorkflow(w, nil))
	})
}

func TestExecutor_WorkflowOutputs_ForEachBaseAndAlias(t *testing.T) {
	t.Parallel()

	reg := newExecMockRegistry()
	reg.register(&execMockProvider{
		name: "mock",
		execute: func(_ context.Context, input any) (*provider.Output, error) {
			in, _ := input.(map[string]any)
			name, _ := in["name"].(string)
			if name == "fail-item" {
				return nil, errors.New("boom")
			}
			return &provider.Output{Data: map[string]any{"deployed": name}}, nil
		},
	})

	t.Run("all iterations succeed including numeric order past index 9 and alias", func(t *testing.T) {
		t.Parallel()
		items := make([]any, 11)
		for i := range items {
			items[i] = fmt.Sprintf("svc-%d", i)
		}
		w := &Workflow{
			Actions: map[string]*Action{
				"deploy": {
					Alias:    "dep",
					Provider: "mock",
					ForEach:  &spec.ForEachClause{In: &spec.ValueRef{Literal: items}},
					Inputs:   map[string]*spec.ValueRef{"name": {Expr: exprPtr("__item")}},
				},
			},
			Outputs: map[string]*WorkflowOutput{
				"byBase":  {Value: &spec.ValueRef{Expr: exprPtr("__actions.deploy.results.map(r, r.deployed)")}},
				"byAlias": {Value: &spec.ValueRef{Expr: exprPtr("dep.results[10].deployed")}},
			},
		}

		exec := NewExecutor(WithRegistry(reg))
		res, err := exec.Execute(context.Background(), w)
		require.NoError(t, err)
		require.Equal(t, ExecutionSucceeded, res.FinalStatus)

		byBase, ok := res.Outputs["byBase"].Value.([]any)
		require.True(t, ok, "expected slice, got %T", res.Outputs["byBase"].Value)
		require.Len(t, byBase, 11)
		assert.Equal(t, "svc-2", byBase[2])
		assert.Equal(t, "svc-10", byBase[10])
		assert.Equal(t, "svc-10", res.Outputs["byAlias"].Value)
	})

	t.Run("empty forEach evaluates to empty results slice without not-run warning", func(t *testing.T) {
		t.Parallel()
		w := &Workflow{
			Actions: map[string]*Action{
				"deploy": {
					Alias:    "dep",
					Provider: "mock",
					ForEach:  &spec.ForEachClause{In: &spec.ValueRef{Literal: []any{}}},
					Inputs:   map[string]*spec.ValueRef{"name": {Expr: exprPtr("__item")}},
				},
			},
			Outputs: map[string]*WorkflowOutput{
				"count": {Value: &spec.ValueRef{Expr: exprPtr("size(__actions.deploy.results)")}},
			},
		}

		exec := NewExecutor(WithRegistry(reg))
		res, err := exec.Execute(context.Background(), w)
		require.NoError(t, err)
		assert.Empty(t, res.Outputs["count"].Warning)
		assert.Equal(t, int64(0), res.Outputs["count"].Value)
	})

	t.Run("failed forEach iteration sets base output to null with warning", func(t *testing.T) {
		t.Parallel()
		w := &Workflow{
			Actions: map[string]*Action{
				"deploy": {
					Provider: "mock",
					ForEach:  &spec.ForEachClause{In: &spec.ValueRef{Literal: []any{"ok-0", "fail-item"}}},
					Inputs:   map[string]*spec.ValueRef{"name": {Expr: exprPtr("__item")}},
				},
			},
			Outputs: map[string]*WorkflowOutput{
				"all": {Value: &spec.ValueRef{Expr: exprPtr("__actions.deploy.results")}},
			},
		}

		exec := NewExecutor(WithRegistry(reg))
		res, err := exec.Execute(context.Background(), w)
		require.Error(t, err)
		require.Contains(t, res.Outputs, "all")
		assert.Nil(t, res.Outputs["all"].Value)
		assert.Contains(t, res.Outputs["all"].Warning, "deploy[1] (failed)")
	})
}

func TestExecutor_WorkflowOutputs_TemplateIndexAndPrunedAlias(t *testing.T) {
	t.Parallel()

	reg := newExecMockRegistry()
	reg.register(&execMockProvider{
		name: "mock",
		execute: func(_ context.Context, input any) (*provider.Output, error) {
			in, _ := input.(map[string]any)
			return &provider.Output{Data: map[string]any{"appId": in["name"]}}, nil
		},
	})

	t.Run("skipped hyphenated action via template index yields null with warning", func(t *testing.T) {
		t.Parallel()
		w := &Workflow{
			Actions: map[string]*Action{
				"create-app": {
					Provider: "mock",
					When:     &spec.Condition{Expr: exprPtr("false")},
					Inputs:   map[string]*spec.ValueRef{"name": {Literal: "app-1"}},
				},
			},
			Outputs: map[string]*WorkflowOutput{
				"url": {Value: &spec.ValueRef{Tmpl: tmplPtr(`https://example.test/{{ (index .__actions "create-app").results.appId }}`)}},
			},
		}

		exec := NewExecutor(WithRegistry(reg))
		res, err := exec.Execute(context.Background(), w)
		require.NoError(t, err)
		assert.Nil(t, res.Outputs["url"].Value)
		assert.Contains(t, res.Outputs["url"].Warning, "create-app (skipped)")
	})

	t.Run("pruned aliased action after FilterWorkflowActions yields null with not-run warning", func(t *testing.T) {
		t.Parallel()
		w := &Workflow{
			Actions: map[string]*Action{
				"keep": {
					Provider: "mock",
					Inputs:   map[string]*spec.ValueRef{"name": {Literal: "kept"}},
				},
				"optional": {
					Alias:    "opt",
					Explicit: true,
					Provider: "mock",
					Inputs:   map[string]*spec.ValueRef{"name": {Literal: "skipped-explicit"}},
				},
			},
			Outputs: map[string]*WorkflowOutput{
				"keptId":     {Value: &spec.ValueRef{Expr: exprPtr("__actions.keep.results.appId")}},
				"optionalId": {Value: &spec.ValueRef{Expr: exprPtr("opt.results.appId")}},
			},
		}

		filtered, err := FilterWorkflowActions(w, nil)
		require.NoError(t, err)

		exec := NewExecutor(WithRegistry(reg))
		res, err := exec.Execute(context.Background(), filtered)
		require.NoError(t, err)
		assert.Equal(t, "kept", res.Outputs["keptId"].Value)
		assert.Nil(t, res.Outputs["optionalId"].Value)
		assert.Contains(t, res.Outputs["optionalId"].Warning, "optional (not-run)")
	})
}

type testTemplateFuncBinder func(context.Context) template.FuncMap

func (f testTemplateFuncBinder) Bind(ctx context.Context) template.FuncMap { return f(ctx) }
func (testTemplateFuncBinder) Fingerprint() string                         { return "test" }

func TestExecutor_WorkflowOutputs_TemplateFuncBinder(t *testing.T) {
	t.Parallel()

	reg := newExecMockRegistry()
	reg.register(&execMockProvider{
		name: "mock",
		execute: func(_ context.Context, _ any) (*provider.Output, error) {
			return &provider.Output{Data: map[string]any{"name": "alpha"}}, nil
		},
	})

	w := &Workflow{
		Actions: map[string]*Action{
			"build": {Provider: "mock"},
		},
		Outputs: map[string]*WorkflowOutput{
			"formatted": {
				Value: &spec.ValueRef{Tmpl: tmplPtr(`{{ shout .__actions.build.results.name }}`)},
			},
		},
	}

	exec := NewExecutor(
		WithRegistry(reg),
		WithTemplateFuncBinder(testTemplateFuncBinder(func(_ context.Context) template.FuncMap {
			return template.FuncMap{
				"shout": func(s string) string { return "SHOUT:" + s },
			}
		})),
	)
	res, err := exec.Execute(context.Background(), w)
	require.NoError(t, err)
	assert.Equal(t, "SHOUT:alpha", res.Outputs["formatted"].Value)
}

func TestExecutor_WorkflowOutputs_RedactionAndCancelledCtx(t *testing.T) {
	t.Parallel()

	t.Run("sensitive output scrubs actions results and short pin and unmarked sensitive resolver", func(t *testing.T) {
		t.Parallel()
		reg := newExecMockRegistry()
		reg.register(&execMockProvider{
			name: "mock",
			execute: func(_ context.Context, _ any) (*provider.Output, error) {
				return &provider.Output{Data: map[string]any{
					"token": "tok-super-secret-value-123",
					"pin":   "42",
					"ok":    true,
				}}, nil
			},
		})

		w := &Workflow{
			Actions: map[string]*Action{
				"mint": {Provider: "mock"},
			},
			Outputs: map[string]*WorkflowOutput{
				"zSecret":      {Sensitive: true, Value: &spec.ValueRef{Expr: exprPtr("__actions.mint.results.token")}},
				"shortPin":     {Sensitive: true, Value: &spec.ValueRef{Expr: exprPtr("__actions.mint.results.pin")}},
				"unmarkedRes":  {Value: &spec.ValueRef{Resolver: strPtr("secretCode")}},
				"publicStatus": {Value: &spec.ValueRef{Expr: exprPtr("__actions.mint.results.ok")}},
			},
		}

		tracker := redact.NewTracker()
		ctx := redact.WithTracker(context.Background(), tracker)
		exec := NewExecutor(
			WithRegistry(reg),
			WithResolverData(map[string]any{"secretCode": 99}),
			WithSensitiveResolvers(map[string]bool{"secretCode": true}),
		)
		res, err := exec.Execute(ctx, w)
		require.NoError(t, err)

		// In-memory OutputResult keeps real values for parent workflows.
		assert.Equal(t, "tok-super-secret-value-123", res.Outputs["zSecret"].Value)
		assert.Equal(t, "42", res.Outputs["shortPin"].Value)
		assert.True(t, res.Outputs["unmarkedRes"].Sensitive, "output backed by sensitive resolver must be marked sensitive")
		assert.Equal(t, true, res.Outputs["publicStatus"].Value)

		// ActionResult.Results is retroactively scrubbed (both long token and short pin) while keeping bool ok=true.
		actRes, ok := res.Actions["mint"].Results.(map[string]any)
		require.True(t, ok)
		assert.Equal(t, redact.RedactedPlaceholder, actRes["token"])
		assert.Equal(t, redact.RedactedPlaceholder, actRes["pin"])
		assert.Equal(t, true, actRes["ok"])
	})

	t.Run("cancelled context evaluates outputs under bounded grace period", func(t *testing.T) {
		t.Parallel()
		reg := newExecMockRegistry()
		ctx, cancel := context.WithCancel(context.Background())
		reg.register(&execMockProvider{
			name: "mock",
			execute: func(_ context.Context, input any) (*provider.Output, error) {
				in, _ := input.(map[string]any)
				if in["name"] == "first" {
					cancel()
					return &provider.Output{Data: map[string]any{"done": "yes"}}, nil
				}
				return &provider.Output{Data: map[string]any{"done": "second"}}, nil
			},
		})

		w := &Workflow{
			Actions: map[string]*Action{
				"first": {
					Provider: "mock",
					Inputs:   map[string]*spec.ValueRef{"name": {Literal: "first"}},
				},
				"second": {
					Provider:  "mock",
					DependsOn: []string{"first"},
					Inputs:    map[string]*spec.ValueRef{"name": {Literal: "second"}},
				},
			},
			Outputs: map[string]*WorkflowOutput{
				"firstOut":  {Value: &spec.ValueRef{Expr: exprPtr("__actions.first.results.done")}},
				"secondOut": {Value: &spec.ValueRef{Expr: exprPtr("__actions.second.results.done")}},
			},
		}

		exec := NewExecutor(WithRegistry(reg), WithGracePeriod(2*time.Second))
		res, _ := exec.Execute(ctx, w)
		require.NotNil(t, res)
		assert.Equal(t, "yes", res.Outputs["firstOut"].Value)
		assert.Nil(t, res.Outputs["secondOut"].Value)
		assert.Contains(t, res.Outputs["secondOut"].Warning, "second (cancelled)")
	})
}

func TestContext_NamespaceAndSensitiveOutputKeysLifecycle(t *testing.T) {
	t.Parallel()

	c := NewContext()
	c.MarkSucceededWithNamespace("child",
		map[string]any{"outputs": map[string]any{"tok": "[REDACTED]"}},
		map[string]any{"outputs": map[string]any{"tok": "raw-val"}},
		[]string{"tok"},
	)

	ns := c.GetNamespace()
	childNS := ns["child"].(map[string]any)
	assert.Equal(t, "raw-val", childNS["results"].(map[string]any)["outputs"].(map[string]any)["tok"])
	assert.Equal(t, map[string][]string{"child": {"tok"}}, c.GetSensitiveOutputKeys())

	cloned := c.Clone()
	assert.Equal(t, map[string][]string{"child": {"tok"}}, cloned.GetSensitiveOutputKeys())
	clonedNS := cloned.GetNamespace()["child"].(map[string]any)
	assert.Equal(t, "raw-val", clonedNS["results"].(map[string]any)["outputs"].(map[string]any)["tok"])

	// Status overwrite clears stale namespaceResults and sensitiveOutputKeys.
	c.MarkFailed("child", "later failure")
	assert.Nil(t, c.GetSensitiveOutputKeys())
	failedNS := c.GetNamespace()["child"].(map[string]any)
	assert.Equal(t, "[REDACTED]", failedNS["results"].(map[string]any)["outputs"].(map[string]any)["tok"])

	cloned.Reset()
	assert.Nil(t, cloned.GetSensitiveOutputKeys())
	assert.Empty(t, cloned.GetNamespace())
}

func TestExecutor_DownstreamActionMasksSensitiveChildOutputInputs(t *testing.T) {
	t.Parallel()

	reg := newExecMockRegistry()
	var mu sync.Mutex
	capturedValues := make(map[string]any)
	capturedSecretProps := make(map[string]map[string]bool)
	reg.register(&execMockProvider{
		name: "child-sim",
		execute: func(ctx context.Context, _ any) (*provider.Output, error) {
			RecordSensitiveOutputKeys(ctx, []string{"shortPin"})
			return &provider.Output{
				Data: map[string]any{
					"outputs": map[string]any{
						"url":      "https://app.example.test",
						"shortPin": "42",
					},
				},
			}, nil
		},
	})
	reg.register(&execMockProvider{
		name: "consume-url",
		execute: func(ctx context.Context, input any) (*provider.Output, error) {
			mu.Lock()
			capturedValues["url"] = input.(map[string]any)["name"]
			capturedSecretProps["url"] = provider.SecretPropertiesFromContext(ctx)
			mu.Unlock()
			return &provider.Output{Data: map[string]any{"ok": true}}, nil
		},
	})
	reg.register(&execMockProvider{
		name: "consume-pin",
		execute: func(ctx context.Context, input any) (*provider.Output, error) {
			mu.Lock()
			capturedValues["pin"] = input.(map[string]any)["name"]
			capturedSecretProps["pin"] = provider.SecretPropertiesFromContext(ctx)
			mu.Unlock()
			return &provider.Output{Data: map[string]any{"ok": true}}, nil
		},
	})
	reg.register(&execMockProvider{
		name: "consume-pin-alt",
		execute: func(ctx context.Context, input any) (*provider.Output, error) {
			mu.Lock()
			capturedValues["pinAlt"] = input.(map[string]any)["name"]
			capturedSecretProps["pinAlt"] = provider.SecretPropertiesFromContext(ctx)
			mu.Unlock()
			return &provider.Output{Data: map[string]any{"ok": true}}, nil
		},
	})

	w := &Workflow{
		Actions: map[string]*Action{
			"provision": {
				Alias:    "prov",
				Provider: "child-sim",
			},
			"useUrl": {
				Provider:  "consume-url",
				DependsOn: []string{"provision"},
				Inputs: map[string]*spec.ValueRef{
					"name": {Expr: exprPtr("__actions.provision.results.outputs.url")},
				},
			},
			"usePin": {
				Provider:  "consume-pin",
				DependsOn: []string{"provision"},
				Inputs: map[string]*spec.ValueRef{
					"name": {Expr: exprPtr("__actions.provision.results.outputs.shortPin")},
				},
			},
			"usePinAlt": {
				Provider:  "consume-pin-alt",
				DependsOn: []string{"provision"},
				Inputs: map[string]*spec.ValueRef{
					"name": {Expr: exprPtr("prov.results.outputs.shortPin")},
				},
			},
		},
	}

	exec := NewExecutor(WithRegistry(reg))
	res, err := exec.Execute(context.Background(), w)
	require.NoError(t, err)

	// Downstream providers received real shortPin in memory.
	assert.Equal(t, "https://app.example.test", capturedValues["url"])
	assert.Equal(t, "42", capturedValues["pin"])
	assert.Equal(t, "42", capturedValues["pinAlt"])

	// SecretPropertiesFromContext flagged sensitive child output props only.
	assert.False(t, capturedSecretProps["url"]["name"])
	assert.True(t, capturedSecretProps["pin"]["name"])
	assert.True(t, capturedSecretProps["pinAlt"]["name"])

	// ActionResult.Inputs structurally masked sensitive shortPin while keeping url visible.
	assert.Equal(t, "https://app.example.test", res.Actions["useUrl"].Inputs["name"])
	assert.Equal(t, redact.RedactedPlaceholder, res.Actions["usePin"].Inputs["name"])
	assert.Equal(t, redact.RedactedPlaceholder, res.Actions["usePinAlt"].Inputs["name"])
}

func TestExecutor_WorkflowOutputs_DynamicAndForEachChildSensitivity(t *testing.T) {
	t.Parallel()

	t.Run("dynamic and whole-namespace __actions access inherits child output sensitivity", func(t *testing.T) {
		t.Parallel()
		reg := newExecMockRegistry()
		reg.register(&execMockProvider{
			name: "child-sim",
			execute: func(ctx context.Context, _ any) (*provider.Output, error) {
				RecordSensitiveOutputKeys(ctx, []string{"token"})
				return &provider.Output{
					Data: map[string]any{
						"outputs": map[string]any{
							"token": "child-dyn-token-1234",
						},
					},
				}, nil
			},
		})

		w := &Workflow{
			Actions: map[string]*Action{
				"provision": {Provider: "child-sim"},
			},
			Outputs: map[string]*WorkflowOutput{
				"dynamicCEL": {
					Value: &spec.ValueRef{Expr: exprPtr("string(__actions[_.step].results.outputs.token) + '-derived'")},
				},
				"wholeCEL": {
					Value: &spec.ValueRef{Expr: exprPtr("size(__actions) > 0 ? __actions.provision.results.outputs.token : ''")},
				},
				"dynamicTmpl": {
					Value: &spec.ValueRef{Tmpl: tmplPtr(`{{ $k := "provision" }}{{ (index .__actions $k).results.outputs.token }}`)},
				},
			},
		}

		exec := NewExecutor(WithRegistry(reg), WithResolverData(map[string]any{"step": "provision"}))
		res, err := exec.Execute(context.Background(), w)
		require.NoError(t, err)
		assert.True(t, res.Outputs["dynamicCEL"].Sensitive, "dynamic CEL __actions[_.step] must inherit sensitivity")
		assert.True(t, res.Outputs["wholeCEL"].Sensitive, "whole-namespace __actions must inherit sensitivity")
		assert.True(t, res.Outputs["dynamicTmpl"].Sensitive, "dynamic template index .__actions $k must inherit sensitivity")
	})

	t.Run("forEach base and alias references inherit expanded iteration child sensitivity", func(t *testing.T) {
		t.Parallel()
		reg := newExecMockRegistry()
		reg.register(&execMockProvider{
			name: "child-sim",
			execute: func(ctx context.Context, input any) (*provider.Output, error) {
				in := input.(map[string]any)
				RecordSensitiveOutputKeys(ctx, []string{"token"})
				return &provider.Output{
					Data: map[string]any{
						"outputs": map[string]any{
							"token": "tok-" + in["name"].(string),
						},
					},
				}, nil
			},
		})

		w := &Workflow{
			Actions: map[string]*Action{
				"deploy": {
					Alias:    "dep",
					Provider: "child-sim",
					ForEach:  &spec.ForEachClause{In: &spec.ValueRef{Literal: []any{"a", "b"}}},
					Inputs:   map[string]*spec.ValueRef{"name": {Expr: exprPtr("__item")}},
				},
			},
			Outputs: map[string]*WorkflowOutput{
				"byBase":  {Value: &spec.ValueRef{Expr: exprPtr("__actions.deploy.results.map(r, r.outputs.token)")}},
				"byAlias": {Value: &spec.ValueRef{Expr: exprPtr("dep.results[0].outputs.token")}},
			},
		}

		exec := NewExecutor(WithRegistry(reg))
		res, err := exec.Execute(context.Background(), w)
		require.NoError(t, err)
		assert.True(t, res.Outputs["byBase"].Sensitive, "forEach base reference must inherit expanded child sensitivity")
		assert.True(t, res.Outputs["byAlias"].Sensitive, "forEach alias reference must inherit expanded child sensitivity")
	})
}

func TestExecutor_DynamicTemplateIndexDefersDuringGraphBuild(t *testing.T) {
	t.Parallel()

	reg := newExecMockRegistry()
	var gotDot, gotDollar any
	reg.register(&execMockProvider{
		name: "produce",
		execute: func(_ context.Context, _ any) (*provider.Output, error) {
			return &provider.Output{Data: map[string]any{"url": "https://dyn.example.test"}}, nil
		},
	})
	reg.register(&execMockProvider{
		name: "consume-dot",
		execute: func(_ context.Context, input any) (*provider.Output, error) {
			gotDot = input.(map[string]any)["name"]
			return &provider.Output{Data: map[string]any{"ok": true}}, nil
		},
	})
	reg.register(&execMockProvider{
		name: "consume-dollar",
		execute: func(_ context.Context, input any) (*provider.Output, error) {
			gotDollar = input.(map[string]any)["name"]
			return &provider.Output{Data: map[string]any{"ok": true}}, nil
		},
	})

	vr := &spec.ValueRef{Tmpl: tmplPtr(`{{ $k := "step" }}{{ (index .__actions $k).results.url }}`)}
	mat, err := Materialize(context.Background(), vr, map[string]any{})
	require.NoError(t, err)
	_, isDeferred := mat.(*DeferredValue)
	assert.True(t, isDeferred, "Materialize must defer dynamic index .__actions templates")

	w := &Workflow{
		Actions: map[string]*Action{
			"step": {Provider: "produce"},
			"useDot": {
				Provider:  "consume-dot",
				DependsOn: []string{"step"},
				Inputs: map[string]*spec.ValueRef{
					"name": {Tmpl: tmplPtr(`{{ $k := "step" }}{{ (index .__actions $k).results.url }}`)},
				},
			},
			"useDollar": {
				Provider:  "consume-dollar",
				DependsOn: []string{"step"},
				Inputs: map[string]*spec.ValueRef{
					"name": {Tmpl: tmplPtr(`{{ with .dummy }}{{ $k := "step" }}{{ (index $.__actions $k).results.url }}{{ end }}`)},
				},
			},
		},
	}

	exec := NewExecutor(WithRegistry(reg), WithResolverData(map[string]any{"dummy": "x"}))
	res, err := exec.Execute(context.Background(), w)
	require.NoError(t, err)
	assert.Equal(t, ExecutionSucceeded, res.FinalStatus)
	assert.Equal(t, "https://dyn.example.test", gotDot)
	assert.Equal(t, "https://dyn.example.test", gotDollar)
}

func TestExecutor_WorkflowOutputs_JoinsOutputErrWithActionFailureAndSupportsFinallyForEach(t *testing.T) {
	t.Parallel()

	t.Run("joins output evaluation error alongside action failure", func(t *testing.T) {
		t.Parallel()
		reg := newExecMockRegistry()
		reg.register(&execMockProvider{
			name: "fail",
			execute: func(_ context.Context, _ any) (*provider.Output, error) {
				return nil, errors.New("action boom")
			},
		})

		w := &Workflow{
			Actions: map[string]*Action{
				"broken": {Provider: "fail"},
			},
			Outputs: map[string]*WorkflowOutput{
				"badExpr": {Value: &spec.ValueRef{Expr: exprPtr("1 / 0")}},
			},
		}

		exec := NewExecutor(WithRegistry(reg))
		_, err := exec.Execute(context.Background(), w)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "action boom")
		assert.Contains(t, err.Error(), `workflow output "badExpr"`)
	})

	t.Run("finally forEach populated and empty loops resolve in workflow outputs", func(t *testing.T) {
		t.Parallel()
		reg := newExecMockRegistry()
		reg.register(&execMockProvider{
			name: "mock",
			execute: func(_ context.Context, input any) (*provider.Output, error) {
				in := input.(map[string]any)
				return &provider.Output{Data: map[string]any{"cleaned": in["name"]}}, nil
			},
		})

		w := &Workflow{
			Actions: map[string]*Action{
				"main": {Provider: "mock", Inputs: map[string]*spec.ValueRef{"name": {Literal: "app"}}},
			},
			Finally: map[string]*Action{
				"cleanup": {
					Alias:    "cln",
					Provider: "mock",
					ForEach:  &spec.ForEachClause{In: &spec.ValueRef{Literal: []any{"a", "b"}}},
					Inputs:   map[string]*spec.ValueRef{"name": {Expr: exprPtr("__item")}},
				},
				"emptyCleanup": {
					Provider: "mock",
					ForEach:  &spec.ForEachClause{In: &spec.ValueRef{Literal: []any{}}},
					Inputs:   map[string]*spec.ValueRef{"name": {Expr: exprPtr("__item")}},
				},
			},
			Outputs: map[string]*WorkflowOutput{
				"cleanedByBase":  {Value: &spec.ValueRef{Expr: exprPtr("__actions.cleanup.results.map(r, r.cleaned)")}},
				"cleanedByAlias": {Value: &spec.ValueRef{Expr: exprPtr("cln.results[1].cleaned")}},
				"emptyCount":     {Value: &spec.ValueRef{Expr: exprPtr("size(__actions.emptyCleanup.results)")}},
			},
		}

		exec := NewExecutor(WithRegistry(reg))
		res, err := exec.Execute(context.Background(), w)
		require.NoError(t, err)
		assert.Equal(t, []any{"a", "b"}, res.Outputs["cleanedByBase"].Value)
		assert.Equal(t, "b", res.Outputs["cleanedByAlias"].Value)
		assert.Equal(t, int64(0), res.Outputs["emptyCount"].Value)
		assert.Empty(t, res.Outputs["emptyCount"].Warning)
	})
}
