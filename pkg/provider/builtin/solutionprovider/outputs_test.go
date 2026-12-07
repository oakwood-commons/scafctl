// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package solutionprovider

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/Masterminds/semver/v3"
	"github.com/google/jsonschema-go/jsonschema"
	"github.com/oakwood-commons/scafctl/pkg/action"
	"github.com/oakwood-commons/scafctl/pkg/celexp"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/provider/schemahelper"
	"github.com/oakwood-commons/scafctl/pkg/redact"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/spec"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type captureActionProvider struct {
	name     string
	mu       sync.Mutex
	received []map[string]any
	fn       func(ctx context.Context, inputs map[string]any) (*provider.Output, error)
}

func (c *captureActionProvider) Descriptor() *provider.Descriptor {
	v, _ := semver.NewVersion("1.0.0")
	return &provider.Descriptor{
		Name:         c.name,
		APIVersion:   "v1",
		Version:      v,
		Description:  "Test capture action provider",
		Capabilities: []provider.Capability{provider.CapabilityAction},
		Schema: schemahelper.ObjectSchema(nil, map[string]*jsonschema.Schema{
			"url":   schemahelper.StringProp("URL"),
			"token": schemahelper.StringProp("Token"),
			"pin":   schemahelper.StringProp("PIN"),
		}),
		OutputSchemas: map[provider.Capability]*jsonschema.Schema{
			provider.CapabilityAction: schemahelper.ObjectSchema([]string{"success"}, map[string]*jsonschema.Schema{
				"success": schemahelper.BoolProp("Whether action succeeded"),
			}),
		},
	}
}

func (c *captureActionProvider) Execute(ctx context.Context, input any) (*provider.Output, error) {
	m, _ := input.(map[string]any)
	c.mu.Lock()
	c.received = append(c.received, m)
	c.mu.Unlock()
	if c.fn != nil {
		return c.fn(ctx, m)
	}
	return &provider.Output{Data: map[string]any{"ok": true}}, nil
}

func TestSolutionProvider_WorkflowOutputs_ParentChildContract(t *testing.T) {
	t.Parallel()

	exprPtr := func(s string) *celexp.Expression {
		e := celexp.Expression(s)
		return &e
	}

	t.Run("passes real sensitive and regular outputs to parent steps while masking ActionResult.Results and tracking secrets", func(t *testing.T) {
		t.Parallel()

		mintProv := &captureActionProvider{
			name: "mint",
			fn: func(_ context.Context, _ map[string]any) (*provider.Output, error) {
				return &provider.Output{Data: map[string]any{
					"url":      "https://child.example.test/api",
					"apiToken": "child-super-secret-token-9876",
					"shortPin": "99",
				}}, nil
			},
		}
		verifyProv := &captureActionProvider{name: "verify"}

		childSol := &solution.Solution{
			Metadata: solution.Metadata{Name: "child-deploy"},
			Spec: solution.Spec{
				Workflow: &action.Workflow{
					Actions: map[string]*action.Action{
						"deploy": {
							Name:     "deploy",
							Provider: "mint",
						},
					},
					Outputs: map[string]*action.WorkflowOutput{
						"appUrl": {
							Description: "Deployed app URL",
							Value:       &spec.ValueRef{Expr: exprPtr("__actions.deploy.results.url")},
						},
						"apiToken": {
							Description: "Minted API token",
							Sensitive:   true,
							Value:       &spec.ValueRef{Expr: exprPtr("__actions.deploy.results.apiToken")},
						},
						"shortPin": {
							Description: "Short numeric PIN",
							Sensitive:   true,
							Value:       &spec.ValueRef{Expr: exprPtr("__actions.deploy.results.shortPin")},
						},
					},
				},
			},
		}

		loader := &mockLoader{
			solutions: map[string]*solution.Solution{
				"child.yaml": childSol,
			},
		}

		reg := provider.NewRegistry()
		require.NoError(t, reg.Register(mintProv))
		require.NoError(t, reg.Register(verifyProv))
		solProv := New(WithLoader(loader), WithRegistry(reg))
		require.NoError(t, reg.Register(solProv))

		parentWorkflow := &action.Workflow{
			Actions: map[string]*action.Action{
				"runChild": {
					Name:     "runChild",
					Provider: ProviderName,
					Inputs: map[string]*spec.ValueRef{
						"source": {Literal: "child.yaml"},
					},
				},
				"consume": {
					Name:      "consume",
					Provider:  "verify",
					DependsOn: []string{"runChild"},
					Inputs: map[string]*spec.ValueRef{
						"url":   {Expr: exprPtr("__actions.runChild.results.outputs.appUrl")},
						"token": {Expr: exprPtr("__actions.runChild.results.outputs.apiToken")},
						"pin":   {Expr: exprPtr("__actions.runChild.results.outputs.shortPin")},
					},
				},
			},
		}

		tracker := redact.NewTracker()
		ctx := redact.WithTracker(context.Background(), tracker)

		exec := action.NewExecutor(action.WithRegistry(reg))
		res, err := exec.Execute(ctx, parentWorkflow)
		require.NoError(t, err)
		assert.Equal(t, action.ExecutionSucceeded, res.FinalStatus)

		// Downstream parent step received REAL in-memory values (including sensitive & short outputs).
		require.Len(t, verifyProv.received, 1)
		assert.Equal(t, "https://child.example.test/api", verifyProv.received[0]["url"])
		assert.Equal(t, "child-super-secret-token-9876", verifyProv.received[0]["token"])
		assert.Equal(t, "99", verifyProv.received[0]["pin"])

		// Parent ActionResult.Results masked sensitive child outputs (even short <4-byte values).
		childResMap, ok := res.Actions["runChild"].Results.(map[string]any)
		require.True(t, ok)
		childOutputs, ok := childResMap["outputs"].(map[string]any)
		require.True(t, ok)
		assert.Equal(t, "https://child.example.test/api", childOutputs["appUrl"])
		assert.Equal(t, redact.RedactedPlaceholder, childOutputs["apiToken"])
		assert.Equal(t, redact.RedactedPlaceholder, childOutputs["shortPin"])

		// Shared redaction tracker registered the child's sensitive token.
		assert.Equal(t, "auth="+redact.RedactedPlaceholder, tracker.RedactString("auth=child-super-secret-token-9876"))
	})

	t.Run("propagateErrors false preserves evaluated outputs when child workflow fails", func(t *testing.T) {
		t.Parallel()

		okProv := &captureActionProvider{
			name: "okstep",
			fn: func(_ context.Context, _ map[string]any) (*provider.Output, error) {
				return &provider.Output{Data: map[string]any{"id": "partial-1"}}, nil
			},
		}
		failProv := &captureActionProvider{
			name: "failstep",
			fn: func(_ context.Context, _ map[string]any) (*provider.Output, error) {
				return nil, errors.New("step failed")
			},
		}

		childSol := &solution.Solution{
			Metadata: solution.Metadata{Name: "child-partial"},
			Spec: solution.Spec{
				Workflow: &action.Workflow{
					Actions: map[string]*action.Action{
						"ok": {Name: "ok", Provider: "okstep"},
						"bad": {
							Name:      "bad",
							Provider:  "failstep",
							DependsOn: []string{"ok"},
						},
					},
					Outputs: map[string]*action.WorkflowOutput{
						"goodId": {Value: &spec.ValueRef{Expr: exprPtr("__actions.ok.results.id")}},
						"badId":  {Value: &spec.ValueRef{Expr: exprPtr("__actions.bad.results.id")}},
					},
				},
			},
		}

		loader := &mockLoader{
			solutions: map[string]*solution.Solution{
				"partial.yaml": childSol,
			},
		}
		reg := provider.NewRegistry()
		require.NoError(t, reg.Register(okProv))
		require.NoError(t, reg.Register(failProv))
		solProv := New(WithLoader(loader), WithRegistry(reg))

		ctx := provider.WithExecutionMode(context.Background(), provider.CapabilityAction)
		out, err := solProv.Execute(ctx, map[string]any{
			"source":          "partial.yaml",
			"propagateErrors": false,
		})
		require.NoError(t, err)
		data, ok := out.Data.(map[string]any)
		require.True(t, ok)
		assert.Equal(t, "failed", data["status"])
		assert.Equal(t, false, data["success"])

		outputs, ok := data["outputs"].(map[string]any)
		require.True(t, ok)
		assert.Equal(t, "partial-1", outputs["goodId"])
		assert.Nil(t, outputs["badId"])
	})

	t.Run("three-level parent child grandchild isolates non-forwarded grandchild sensitive keys", func(t *testing.T) {
		t.Parallel()

		mintProv := &captureActionProvider{
			name: "mint",
			fn: func(_ context.Context, _ map[string]any) (*provider.Output, error) {
				return &provider.Output{
					Data: map[string]any{
						"url":      "https://grandchild.example.test",
						"secret":   "grandchild-secret-9999",
						"internal": "77",
					},
				}, nil
			},
		}
		consumeProv := &captureActionProvider{
			name: "consume",
			fn: func(_ context.Context, _ map[string]any) (*provider.Output, error) {
				return &provider.Output{Data: map[string]any{"ok": true}}, nil
			},
		}

		grandchildSol := &solution.Solution{
			Metadata: solution.Metadata{Name: "grandchild"},
			Spec: solution.Spec{
				Workflow: &action.Workflow{
					Actions: map[string]*action.Action{
						"mint": {Name: "mint", Provider: "mint"},
					},
					Outputs: map[string]*action.WorkflowOutput{
						"url":          {Value: &spec.ValueRef{Expr: exprPtr("__actions.mint.results.url")}},
						"forwardedTok": {Sensitive: true, Value: &spec.ValueRef{Expr: exprPtr("__actions.mint.results.secret")}},
						"internalPin":  {Sensitive: true, Value: &spec.ValueRef{Expr: exprPtr("__actions.mint.results.internal")}},
					},
				},
			},
		}

		childSol := &solution.Solution{
			Metadata: solution.Metadata{Name: "child"},
			Spec: solution.Spec{
				Workflow: &action.Workflow{
					Actions: map[string]*action.Action{
						"runGrandchild": {
							Name:     "runGrandchild",
							Provider: "solution",
							Inputs: map[string]*spec.ValueRef{
								"source": {Literal: "grandchild@1.0.0"},
							},
						},
					},
					Outputs: map[string]*action.WorkflowOutput{
						"url":         {Value: &spec.ValueRef{Expr: exprPtr("__actions.runGrandchild.results.outputs.url")}},
						"token":       {Sensitive: true, Value: &spec.ValueRef{Expr: exprPtr("__actions.runGrandchild.results.outputs.forwardedTok")}},
						"internalPin": {Value: &spec.ValueRef{Literal: "public-not-secret"}},
					},
				},
			},
		}

		loader := &mockLoader{
			solutions: map[string]*solution.Solution{
				"grandchild@1.0.0": grandchildSol,
				"child.yaml":       childSol,
			},
		}

		reg := provider.NewRegistry()
		require.NoError(t, reg.Register(mintProv))
		require.NoError(t, reg.Register(consumeProv))
		solProv := New(WithLoader(loader), WithRegistry(reg))
		require.NoError(t, reg.Register(solProv))

		parentWorkflow := &action.Workflow{
			Actions: map[string]*action.Action{
				"runChild": {
					Name:     "runChild",
					Provider: "solution",
					Inputs: map[string]*spec.ValueRef{
						"source": {Literal: "child.yaml"},
					},
				},
				"consume": {
					Name:      "consume",
					Provider:  "consume",
					DependsOn: []string{"runChild"},
					Inputs: map[string]*spec.ValueRef{
						"url":   {Expr: exprPtr("__actions.runChild.results.outputs.url")},
						"token": {Expr: exprPtr("__actions.runChild.results.outputs.token")},
						"pin":   {Expr: exprPtr("__actions.runChild.results.outputs.internalPin")},
					},
				},
			},
		}

		tracker := redact.NewTracker()
		ctx := redact.WithTracker(context.Background(), tracker)
		exec := action.NewExecutor(action.WithRegistry(reg))
		res, err := exec.Execute(ctx, parentWorkflow)
		require.NoError(t, err)

		require.Len(t, consumeProv.received, 1)
		assert.Equal(t, "https://grandchild.example.test", consumeProv.received[0]["url"])
		assert.Equal(t, "grandchild-secret-9999", consumeProv.received[0]["token"])
		assert.Equal(t, "public-not-secret", consumeProv.received[0]["pin"])

		// Parent ActionResult masks child's sensitive "token" but does NOT falsely
		// mask child's non-sensitive "internalPin" from grandchild's isolated sink.
		childRes := res.Actions["runChild"].Results.(map[string]any)["outputs"].(map[string]any)
		assert.Equal(t, redact.RedactedPlaceholder, childRes["token"])
		assert.Equal(t, "public-not-secret", childRes["internalPin"])
	})

	t.Run("deduplicated spec.calls solution actions preserve sensitive masking and namespace values", func(t *testing.T) {
		t.Parallel()

		var execCount int
		mintProv := &captureActionProvider{
			name: "mint",
			fn: func(_ context.Context, _ map[string]any) (*provider.Output, error) {
				execCount++
				return &provider.Output{
					Data: map[string]any{
						"url":   "https://dedup.example.test",
						"token": "dedup-super-secret-token-5555",
						"pin":   "42",
					},
				}, nil
			},
		}
		consumeProv := &captureActionProvider{
			name: "consume",
			fn: func(_ context.Context, _ map[string]any) (*provider.Output, error) {
				return &provider.Output{Data: map[string]any{"ok": true}}, nil
			},
		}

		childSol := &solution.Solution{
			Metadata: solution.Metadata{Name: "child-dedup"},
			Spec: solution.Spec{
				Workflow: &action.Workflow{
					Actions: map[string]*action.Action{
						"mint": {Name: "mint", Provider: "mint"},
					},
					Outputs: map[string]*action.WorkflowOutput{
						"url":      {Value: &spec.ValueRef{Expr: exprPtr("__actions.mint.results.url")}},
						"apiToken": {Sensitive: true, Value: &spec.ValueRef{Expr: exprPtr("__actions.mint.results.token")}},
						"shortPin": {Sensitive: true, Value: &spec.ValueRef{Expr: exprPtr("__actions.mint.results.pin")}},
					},
				},
			},
		}

		loader := &mockLoader{
			solutions: map[string]*solution.Solution{
				"child-dedup.yaml": childSol,
			},
		}
		reg := provider.NewRegistry()
		require.NoError(t, reg.Register(mintProv))
		require.NoError(t, reg.Register(consumeProv))
		solProv := New(WithLoader(loader), WithRegistry(reg))
		require.NoError(t, reg.Register(solProv))

		calls := map[string]*spec.Call{
			"runChildDedup": {
				Provider: "solution",
				Dedup:    true,
				Inputs: map[string]*spec.ValueRef{
					"source": {Literal: "child-dedup.yaml"},
				},
			},
		}

		parentWorkflow := &action.Workflow{
			Actions: map[string]*action.Action{
				"first": {
					Name:    "first",
					CallRef: spec.CallRef{Call: "runChildDedup"},
				},
				"second": {
					Name:      "second",
					CallRef:   spec.CallRef{Call: "runChildDedup"},
					DependsOn: []string{"first"},
				},
				"consumeSecond": {
					Name:      "consumeSecond",
					Provider:  "consume",
					DependsOn: []string{"second"},
					Inputs: map[string]*spec.ValueRef{
						"url":   {Expr: exprPtr("__actions.second.results.outputs.url")},
						"token": {Expr: exprPtr("__actions.second.results.outputs.apiToken")},
						"pin":   {Expr: exprPtr("__actions.second.results.outputs.shortPin")},
					},
				},
			},
		}

		tracker := redact.NewTracker()
		ctx := redact.WithTracker(context.Background(), tracker)
		exec := action.NewExecutor(action.WithRegistry(reg), action.WithCalls(calls))
		res, err := exec.Execute(ctx, parentWorkflow)
		require.NoError(t, err)
		assert.Equal(t, 1, execCount, "dedup: true should execute child once")

		// Downstream step of the deduplicated second action still receives real values.
		require.Len(t, consumeProv.received, 1)
		assert.Equal(t, "dedup-super-secret-token-5555", consumeProv.received[0]["token"])
		assert.Equal(t, "42", consumeProv.received[0]["pin"])

		// Both first and second ActionResult.Results mask apiToken AND shortPin.
		for _, stepName := range []string{"first", "second"} {
			stepOut := res.Actions[stepName].Results.(map[string]any)["outputs"].(map[string]any)
			assert.Equal(t, "https://dedup.example.test", stepOut["url"])
			assert.Equal(t, redact.RedactedPlaceholder, stepOut["apiToken"])
			assert.Equal(t, redact.RedactedPlaceholder, stepOut["shortPin"])
		}
	})
}
