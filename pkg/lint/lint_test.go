// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package lint

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Masterminds/semver/v3"
	"github.com/google/jsonschema-go/jsonschema"
	"github.com/oakwood-commons/scafctl/pkg/action"
	"github.com/oakwood-commons/scafctl/pkg/celexp"
	"github.com/oakwood-commons/scafctl/pkg/duration"
	"github.com/oakwood-commons/scafctl/pkg/gotmpl"
	gotmplext "github.com/oakwood-commons/scafctl/pkg/gotmpl/ext"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/resolver"
	"github.com/oakwood-commons/scafctl/pkg/scaffold"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/solution/bundler"
	"github.com/oakwood-commons/scafctl/pkg/solution/soltesting"
	"github.com/oakwood-commons/scafctl/pkg/spec"
	"github.com/oakwood-commons/scafctl/pkg/state"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// initExtensionFactory ensures sprig + custom Go template functions are
// registered for lint validation tests. In production this is done by
// RegisterDefaults(); in tests we call the factory directly.
//
// Note: SetExtensionFuncMapFactory is guarded by sync.Once so we call it
// in TestMain to guarantee deterministic setup before any test runs.
func TestMain(m *testing.M) {
	gotmpl.SetExtensionFuncMapFactory(gotmplext.AllFuncMap)
	os.Exit(m.Run())
}

// fakeProvider implements provider.Provider for testing.
type fakeProvider struct {
	desc *provider.Descriptor
}

func (f *fakeProvider) Descriptor() *provider.Descriptor { return f.desc }

func (f *fakeProvider) Execute(_ context.Context, _ any) (*provider.Output, error) {
	return nil, nil
}

func newFakeProvider(name string, props map[string]*jsonschema.Schema) *fakeProvider {
	return &fakeProvider{
		desc: &provider.Descriptor{
			Name:       name,
			APIVersion: "v1",
			Version:    semver.MustParse("1.0.0"),
			Schema: &jsonschema.Schema{
				Type:       "object",
				Properties: props,
			},
			OutputSchemas: map[provider.Capability]*jsonschema.Schema{
				provider.CapabilityFrom: {Type: "object"},
			},
			Description:  "Test provider",
			Capabilities: []provider.Capability{provider.CapabilityFrom},
		},
	}
}

func TestLintProviderInputs_UnknownInput(t *testing.T) {
	reg := provider.NewRegistry()
	fp := newFakeProvider("test-provider", map[string]*jsonschema.Schema{
		"name": {Type: "string"},
		"url":  {Type: "string"},
	})
	require.NoError(t, reg.Register(fp))

	expr := celexp.Expression("_.env")
	sol := &solution.Solution{
		Spec: solution.Spec{
			Resolvers: map[string]*resolver.Resolver{
				"data": {
					Name: "data",
					Resolve: &resolver.ResolvePhase{
						With: []resolver.ProviderSource{
							{
								Provider: "test-provider",
								Inputs: map[string]*spec.ValueRef{
									"name":          {Literal: "hello"},
									"unknown_field": {Literal: "oops"},
									"url":           {Expr: &expr},
								},
							},
						},
					},
				},
			},
		},
	}

	result := &Result{Findings: make([]*Finding, 0)}
	lintProviderInputs(sol, result, reg)

	var unknownFindings []*Finding
	for _, f := range result.Findings {
		if f.RuleName == "unknown-provider-input" {
			unknownFindings = append(unknownFindings, f)
		}
	}
	require.Len(t, unknownFindings, 1)
	assert.Contains(t, unknownFindings[0].Message, "unknown_field")
	assert.Contains(t, unknownFindings[0].Message, "test-provider")
	assert.Contains(t, unknownFindings[0].Suggestion, "get provider test-provider")
	assert.NotContains(t, unknownFindings[0].Suggestion, "explain provider")
}

func TestLintProviderInputs_InvalidLiteralType(t *testing.T) {
	reg := provider.NewRegistry()
	fp := newFakeProvider("test-provider", map[string]*jsonschema.Schema{
		"count": {Type: "integer"},
	})
	require.NoError(t, reg.Register(fp))

	sol := &solution.Solution{
		Spec: solution.Spec{
			Resolvers: map[string]*resolver.Resolver{
				"data": {
					Name: "data",
					Resolve: &resolver.ResolvePhase{
						With: []resolver.ProviderSource{
							{
								Provider: "test-provider",
								Inputs: map[string]*spec.ValueRef{
									"count": {Literal: "not-a-number"},
								},
							},
						},
					},
				},
			},
		},
	}

	result := &Result{Findings: make([]*Finding, 0)}
	lintProviderInputs(sol, result, reg)

	var typeFindings []*Finding
	for _, f := range result.Findings {
		if f.RuleName == "invalid-provider-input-type" {
			typeFindings = append(typeFindings, f)
		}
	}
	require.Len(t, typeFindings, 1)
	assert.Contains(t, typeFindings[0].Message, "count")
}

func TestLintProviderInputs_ValidLiteral(t *testing.T) {
	reg := provider.NewRegistry()
	fp := newFakeProvider("test-provider", map[string]*jsonschema.Schema{
		"name": {Type: "string"},
	})
	require.NoError(t, reg.Register(fp))

	sol := &solution.Solution{
		Spec: solution.Spec{
			Resolvers: map[string]*resolver.Resolver{
				"data": {
					Name: "data",
					Resolve: &resolver.ResolvePhase{
						With: []resolver.ProviderSource{
							{
								Provider: "test-provider",
								Inputs: map[string]*spec.ValueRef{
									"name": {Literal: "valid-string"},
								},
							},
						},
					},
				},
			},
		},
	}

	result := &Result{Findings: make([]*Finding, 0)}
	lintProviderInputs(sol, result, reg)

	for _, f := range result.Findings {
		assert.NotEqual(t, "unknown-provider-input", f.RuleName)
		assert.NotEqual(t, "invalid-provider-input-type", f.RuleName)
	}
}

func TestLintProviderInputs_SkipsDynamicValues(t *testing.T) {
	reg := provider.NewRegistry()
	fp := newFakeProvider("test-provider", map[string]*jsonschema.Schema{
		"count": {Type: "integer"},
	})
	require.NoError(t, reg.Register(fp))

	expr := celexp.Expression("1 + 2")
	sol := &solution.Solution{
		Spec: solution.Spec{
			Resolvers: map[string]*resolver.Resolver{
				"data": {
					Name: "data",
					Resolve: &resolver.ResolvePhase{
						With: []resolver.ProviderSource{
							{
								Provider: "test-provider",
								Inputs: map[string]*spec.ValueRef{
									"count": {Expr: &expr},
								},
							},
						},
					},
				},
			},
		},
	}

	result := &Result{Findings: make([]*Finding, 0)}
	lintProviderInputs(sol, result, reg)

	for _, f := range result.Findings {
		assert.NotEqual(t, "invalid-provider-input-type", f.RuleName)
	}
}

func TestLintProviderInputs_ActionInputs(t *testing.T) {
	reg := provider.NewRegistry()
	fp := newFakeProvider("shell", map[string]*jsonschema.Schema{
		"command": {Type: "string"},
	})
	fp.desc.Capabilities = []provider.Capability{provider.CapabilityAction}
	fp.desc.OutputSchemas = map[provider.Capability]*jsonschema.Schema{
		provider.CapabilityAction: {
			Type: "object",
			Properties: map[string]*jsonschema.Schema{
				"success": {Type: "boolean"},
			},
			Required: []string{"success"},
		},
	}
	require.NoError(t, reg.Register(fp))

	sol := &solution.Solution{
		Spec: solution.Spec{
			Workflow: &action.Workflow{
				Actions: map[string]*action.Action{
					"run": {
						Name:     "run",
						Provider: "shell",
						Inputs: map[string]*spec.ValueRef{
							"command":     {Literal: "echo hello"},
							"bogus_input": {Literal: "oops"},
						},
					},
				},
			},
		},
	}

	result := &Result{Findings: make([]*Finding, 0)}
	lintProviderInputs(sol, result, reg)

	var unknownFindings []*Finding
	for _, f := range result.Findings {
		if f.RuleName == "unknown-provider-input" {
			unknownFindings = append(unknownFindings, f)
		}
	}
	require.Len(t, unknownFindings, 1)
	assert.Contains(t, unknownFindings[0].Message, "bogus_input")
}

func TestLintProviderInputs_MissingProviderSkipped(t *testing.T) {
	reg := provider.NewRegistry()

	sol := &solution.Solution{
		Spec: solution.Spec{
			Resolvers: map[string]*resolver.Resolver{
				"data": {
					Name: "data",
					Resolve: &resolver.ResolvePhase{
						With: []resolver.ProviderSource{
							{
								Provider: "nonexistent",
								Inputs: map[string]*spec.ValueRef{
									"key": {Literal: "value"},
								},
							},
						},
					},
				},
			},
		},
	}

	result := &Result{Findings: make([]*Finding, 0)}
	lintProviderInputs(sol, result, reg)

	for _, f := range result.Findings {
		assert.NotEqual(t, "unknown-provider-input", f.RuleName)
	}
}

func TestCollectReferencedResolvers_DirectRslvr(t *testing.T) {
	resolverName := "myResolver"
	sol := &solution.Solution{
		Spec: solution.Spec{
			Resolvers: map[string]*resolver.Resolver{
				"source": {
					Name: "source",
					Resolve: &resolver.ResolvePhase{
						With: []resolver.ProviderSource{{
							Provider: "parameter",
							Inputs: map[string]*spec.ValueRef{
								"field": {Resolver: &resolverName},
							},
						}},
					},
				},
			},
		},
	}

	refs := collectReferencedResolvers(sol)
	assert.True(t, refs["myResolver"], "should detect direct rslvr reference")
}

func TestCollectReferencedResolvers_NestedRslvrInLiteral(t *testing.T) {
	sol := &solution.Solution{
		Spec: solution.Spec{
			Resolvers: map[string]*resolver.Resolver{
				"source": {
					Name: "source",
					Resolve: &resolver.ResolvePhase{
						With: []resolver.ProviderSource{{
							Provider: "parameter",
							Inputs: map[string]*spec.ValueRef{
								"value": {
									Literal: map[string]any{
										"body": map[string]any{
											"rslvr": "emailBody",
										},
										"subject": map[string]any{
											"rslvr": "emailSubject",
										},
									},
								},
							},
						}},
					},
				},
			},
		},
	}

	refs := collectReferencedResolvers(sol)
	assert.True(t, refs["emailBody"], "should detect nested rslvr in literal map")
	assert.True(t, refs["emailSubject"], "should detect nested rslvr in literal map")
}

func TestCollectReferencedResolvers_NestedExprInLiteral(t *testing.T) {
	sol := &solution.Solution{
		Spec: solution.Spec{
			Resolvers: map[string]*resolver.Resolver{
				"source": {
					Name: "source",
					Resolve: &resolver.ResolvePhase{
						With: []resolver.ProviderSource{{
							Provider: "parameter",
							Inputs: map[string]*spec.ValueRef{
								"value": {
									Literal: map[string]any{
										"ts": map[string]any{
											"expr": "string(_.timestamp)",
										},
									},
								},
							},
						}},
					},
				},
			},
		},
	}

	refs := collectReferencedResolvers(sol)
	assert.True(t, refs["timestamp"], "should detect resolver ref in nested expr")
}

func TestCollectReferencedResolvers_NestedInArray(t *testing.T) {
	sol := &solution.Solution{
		Spec: solution.Spec{
			Resolvers: map[string]*resolver.Resolver{
				"source": {
					Name: "source",
					Resolve: &resolver.ResolvePhase{
						With: []resolver.ProviderSource{{
							Provider: "parameter",
							Inputs: map[string]*spec.ValueRef{
								"args": {
									Literal: []any{
										map[string]any{"rslvr": "env"},
									},
								},
							},
						}},
					},
				},
			},
		},
	}

	refs := collectReferencedResolvers(sol)
	assert.True(t, refs["env"], "should detect rslvr inside array elements")
}

func TestCollectReferencedResolvers_StringLiteralWithResolverRef(t *testing.T) {
	// CEL provider's `expression` input is a plain string literal containing
	// _.resolverName and has(_.resolverName) patterns. These must be detected.
	sol := &solution.Solution{
		Spec: solution.Spec{
			Resolvers: map[string]*resolver.Resolver{
				"localIpWindows": {
					Resolve: &resolver.ResolvePhase{
						With: []resolver.ProviderSource{{Provider: "exec"}},
					},
				},
				"localIpUnix": {
					Resolve: &resolver.ResolvePhase{
						With: []resolver.ProviderSource{{Provider: "exec"}},
					},
				},
				"localIp": {
					Resolve: &resolver.ResolvePhase{
						With: []resolver.ProviderSource{{
							Provider: "cel",
							Inputs: map[string]*spec.ValueRef{
								"expression": {
									Literal: `has(_.localIpWindows) ? _.localIpWindows : has(_.localIpUnix) ? _.localIpUnix : ""`,
								},
							},
						}},
					},
				},
			},
		},
	}

	refs := collectReferencedResolvers(sol)
	assert.True(t, refs["localIpWindows"], "should detect resolver ref in string literal (has pattern)")
	assert.True(t, refs["localIpUnix"], "should detect resolver ref in string literal (has pattern)")
}

func TestLintResolverSelfReferences(t *testing.T) {
	validationProv := newFakeProvider("validation", map[string]*jsonschema.Schema{
		"expression": {Type: "string"},
	})
	celProv := newFakeProvider("cel", map[string]*jsonschema.Schema{
		"expression": {Type: "string"},
	})
	staticProv := newFakeProvider("static", map[string]*jsonschema.Schema{
		"value": {Type: "string"},
	})

	reg := provider.NewRegistry()
	_ = reg.Register(validationProv)
	_ = reg.Register(celProv)
	_ = reg.Register(staticProv)

	selfExpr := celexp.Expression("_.publicSiteCheck.statusCode == 200")
	correctExpr := celexp.Expression("__self.statusCode == 200")
	otherExpr := celexp.Expression("_.otherResolver.value == 'ok'")

	tests := []struct {
		name          string
		resolverName  string
		resolver      *resolver.Resolver
		expectFinding bool
		findingRule   string
	}{
		{
			name:         "validate self-reference via _.name triggers finding",
			resolverName: "publicSiteCheck",
			resolver: &resolver.Resolver{
				Type: "object",
				Resolve: &resolver.ResolvePhase{
					With: []resolver.ProviderSource{{Provider: "static", Inputs: map[string]*spec.ValueRef{"value": {Literal: "test"}}}},
				},
				Validate: &resolver.ValidatePhase{
					With: []resolver.ProviderValidation{{
						Provider: "validation",
						Inputs:   map[string]*spec.ValueRef{"expression": {Expr: &selfExpr}},
					}},
				},
			},
			expectFinding: true,
			findingRule:   "resolver-self-reference",
		},
		{
			name:         "validate using __self is clean",
			resolverName: "publicSiteCheck",
			resolver: &resolver.Resolver{
				Type: "object",
				Resolve: &resolver.ResolvePhase{
					With: []resolver.ProviderSource{{Provider: "static", Inputs: map[string]*spec.ValueRef{"value": {Literal: "test"}}}},
				},
				Validate: &resolver.ValidatePhase{
					With: []resolver.ProviderValidation{{
						Provider: "validation",
						Inputs:   map[string]*spec.ValueRef{"expression": {Expr: &correctExpr}},
					}},
				},
			},
			expectFinding: false,
		},
		{
			name:         "validate referencing other resolver is fine",
			resolverName: "publicSiteCheck",
			resolver: &resolver.Resolver{
				Type: "object",
				Resolve: &resolver.ResolvePhase{
					With: []resolver.ProviderSource{{Provider: "static", Inputs: map[string]*spec.ValueRef{"value": {Literal: "test"}}}},
				},
				Validate: &resolver.ValidatePhase{
					With: []resolver.ProviderValidation{{
						Provider: "validation",
						Inputs:   map[string]*spec.ValueRef{"expression": {Expr: &otherExpr}},
					}},
				},
			},
			expectFinding: false,
		},
		{
			name:         "transform self-reference via _.name triggers finding",
			resolverName: "myValue",
			resolver: &resolver.Resolver{
				Type: "string",
				Resolve: &resolver.ResolvePhase{
					With: []resolver.ProviderSource{{Provider: "static", Inputs: map[string]*spec.ValueRef{"value": {Literal: "test"}}}},
				},
				Transform: &resolver.TransformPhase{
					With: []resolver.ProviderTransform{{
						Provider: "cel",
						Inputs:   map[string]*spec.ValueRef{"expression": {Expr: exprPtr("_.myValue + '-suffix'")}},
					}},
				},
			},
			expectFinding: true,
			findingRule:   "resolver-self-reference",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sol := &solution.Solution{
				Spec: solution.Spec{
					Resolvers: map[string]*resolver.Resolver{
						tt.resolverName: tt.resolver,
					},
				},
			}

			result := Solution(sol, "test.yaml", reg)

			selfRefFindings := filterFindingsByRule(result, tt.findingRule)
			if tt.expectFinding {
				require.NotEmpty(t, selfRefFindings, "expected resolver-self-reference finding")
				assert.Contains(t, selfRefFindings[0].Message, tt.resolverName)
			} else {
				assert.Empty(t, selfRefFindings, "expected no resolver-self-reference finding")
			}
		})
	}
}

func exprPtr(s string) *celexp.Expression {
	e := celexp.Expression(s)
	return &e
}

func tmplPtr(s string) *gotmpl.GoTemplatingContent {
	t := gotmpl.GoTemplatingContent(s)
	return &t
}

func filterFindingsByRule(result *Result, rule string) []*Finding {
	if rule == "" {
		return nil
	}
	var out []*Finding
	for _, f := range result.Findings {
		if f.RuleName == rule {
			out = append(out, f)
		}
	}
	return out
}

func TestLintNilProviderInput(t *testing.T) {
	staticProv := newFakeProvider("static", map[string]*jsonschema.Schema{
		"value": {Type: "string"},
	})
	reg := provider.NewRegistry()
	_ = reg.Register(staticProv)

	sol := &solution.Solution{
		Spec: solution.Spec{
			Resolvers: map[string]*resolver.Resolver{
				"has-nil-input": {
					Type: "string",
					Resolve: &resolver.ResolvePhase{
						With: []resolver.ProviderSource{{
							Provider: "static",
							Inputs: map[string]*spec.ValueRef{
								"value":        {Literal: "ok"},
								"dangling-key": nil,
							},
						}},
					},
				},
			},
		},
	}

	result := Solution(sol, "test.yaml", reg)

	findings := filterFindingsByRule(result, "nil-provider-input")
	require.Len(t, findings, 1)
	assert.Contains(t, findings[0].Message, "dangling-key")
	assert.Contains(t, findings[0].Message, "no value")
}

func TestLintEmptyTransformWith(t *testing.T) {
	staticProv := newFakeProvider("static", map[string]*jsonschema.Schema{
		"value": {Type: "string"},
	})
	reg := provider.NewRegistry()
	_ = reg.Register(staticProv)

	sol := &solution.Solution{
		Spec: solution.Spec{
			Resolvers: map[string]*resolver.Resolver{
				"empty-transform": {
					Type: "string",
					Resolve: &resolver.ResolvePhase{
						With: []resolver.ProviderSource{{
							Provider: "static",
							Inputs:   map[string]*spec.ValueRef{"value": {Literal: "ok"}},
						}},
					},
					Transform: &resolver.TransformPhase{
						With: []resolver.ProviderTransform{},
					},
				},
			},
		},
	}

	result := Solution(sol, "test.yaml", reg)

	findings := filterFindingsByRule(result, "empty-transform-with")
	require.Len(t, findings, 1)
	assert.Contains(t, findings[0].Message, "empty")
}

func TestLintEmptyValidateWith(t *testing.T) {
	staticProv := newFakeProvider("static", map[string]*jsonschema.Schema{
		"value": {Type: "string"},
	})
	reg := provider.NewRegistry()
	_ = reg.Register(staticProv)

	sol := &solution.Solution{
		Spec: solution.Spec{
			Resolvers: map[string]*resolver.Resolver{
				"empty-validate": {
					Type: "string",
					Resolve: &resolver.ResolvePhase{
						With: []resolver.ProviderSource{{
							Provider: "static",
							Inputs:   map[string]*spec.ValueRef{"value": {Literal: "ok"}},
						}},
					},
					Validate: &resolver.ValidatePhase{
						With: []resolver.ProviderValidation{},
					},
				},
			},
		},
	}

	result := Solution(sol, "test.yaml", reg)

	findings := filterFindingsByRule(result, "empty-validate-with")
	require.Len(t, findings, 1)
	assert.Contains(t, findings[0].Message, "empty")
}

func TestLintUndefinedOptionalReference(t *testing.T) {
	staticProv := newFakeProvider("static", map[string]*jsonschema.Schema{
		"value": {Type: "string"},
	})
	celProv := newFakeProvider("cel", map[string]*jsonschema.Schema{
		"expression": {Type: "string"},
	})
	reg := provider.NewRegistry()
	_ = reg.Register(staticProv)
	_ = reg.Register(celProv)

	sol := &solution.Solution{
		Spec: solution.Spec{
			Resolvers: map[string]*resolver.Resolver{
				"profile": {
					Resolve: &resolver.ResolvePhase{
						With: []resolver.ProviderSource{{
							Provider: "static",
							Inputs:   map[string]*spec.ValueRef{"value": {Literal: "p"}},
						}},
					},
				},
				"app": {
					Resolve: &resolver.ResolvePhase{
						With: []resolver.ProviderSource{{
							Provider: "cel",
							// Optional reference to a defined resolver (profile) must not be
							// flagged; optional reference to an undefined resolver (missing)
							// must produce a single INFO finding.
							Inputs: map[string]*spec.ValueRef{
								"expression": {Expr: exprPtr(`_.?profile.orValue("") + _.?missing.orValue("")`)},
							},
						}},
					},
				},
			},
		},
	}

	result := Solution(sol, "test.yaml", reg)

	findings := filterFindingsByRule(result, "undefined-optional-reference")
	require.Len(t, findings, 1)
	assert.Equal(t, SeverityInfo, findings[0].Severity)
	assert.Contains(t, findings[0].Message, "missing")
	assert.NotContains(t, findings[0].Message, "profile")
}

func TestLintUndefinedOptionalReference_HardRefNotFlagged(t *testing.T) {
	// A hard reference to a defined resolver must never produce an
	// undefined-optional-reference finding.
	staticProv := newFakeProvider("static", map[string]*jsonschema.Schema{
		"value": {Type: "string"},
	})
	celProv := newFakeProvider("cel", map[string]*jsonschema.Schema{
		"expression": {Type: "string"},
	})
	reg := provider.NewRegistry()
	_ = reg.Register(staticProv)
	_ = reg.Register(celProv)

	sol := &solution.Solution{
		Spec: solution.Spec{
			Resolvers: map[string]*resolver.Resolver{
				"profile": {
					Resolve: &resolver.ResolvePhase{
						With: []resolver.ProviderSource{{
							Provider: "static",
							Inputs:   map[string]*spec.ValueRef{"value": {Literal: "p"}},
						}},
					},
				},
				"app": {
					Resolve: &resolver.ResolvePhase{
						With: []resolver.ProviderSource{{
							Provider: "cel",
							Inputs: map[string]*spec.ValueRef{
								"expression": {Expr: exprPtr(`_.profile`)},
							},
						}},
					},
				},
			},
		},
	}

	result := Solution(sol, "test.yaml", reg)

	findings := filterFindingsByRule(result, "undefined-optional-reference")
	assert.Empty(t, findings)
}

func TestLintUndefinedOptionalReference_InjectedKeyNotFlagged(t *testing.T) {
	// Optional access to an injected context key (e.g. __plan) reachable through
	// the `_` map must not be reported as an undefined resolver.
	staticProv := newFakeProvider("static", map[string]*jsonschema.Schema{
		"value": {Type: "string"},
	})
	celProv := newFakeProvider("cel", map[string]*jsonschema.Schema{
		"expression": {Type: "string"},
	})
	reg := provider.NewRegistry()
	_ = reg.Register(staticProv)
	_ = reg.Register(celProv)

	sol := &solution.Solution{
		Spec: solution.Spec{
			Resolvers: map[string]*resolver.Resolver{
				"app": {
					Resolve: &resolver.ResolvePhase{
						With: []resolver.ProviderSource{{
							Provider: "cel",
							Inputs: map[string]*spec.ValueRef{
								"expression": {Expr: exprPtr(`_[?"__plan"].orValue({})`)},
							},
						}},
					},
				},
			},
		},
	}

	result := Solution(sol, "test.yaml", reg)

	findings := filterFindingsByRule(result, "undefined-optional-reference")
	assert.Empty(t, findings)
}

// TestLintUnknownResolverRefs covers the unknown-resolver-reference rule: an
// unambiguous reference (hard CEL / rslvr: / {{ ._.name }}) to a resolver that
// is not defined is an ERROR, because building the dependency graph fails at run
// time. This is the rule that keeps a typo'd reference visible even when
// unused-resolver is down-ranked to INFO in workflow-less solutions.
func TestLintUnknownResolverRefs(t *testing.T) {
	newReg := func() *provider.Registry {
		staticProv := newFakeProvider("static", map[string]*jsonschema.Schema{
			"value": {Type: "string"},
		})
		celProv := newFakeProvider("cel", map[string]*jsonschema.Schema{
			"expression": {Type: "string"},
		})
		reg := provider.NewRegistry()
		_ = reg.Register(staticProv)
		_ = reg.Register(celProv)
		return reg
	}

	// Helper: a solution with a defined `greeting` resolver plus a consumer
	// whose CEL expression is supplied by the caller.
	solWithExpr := func(expr string) *solution.Solution {
		return &solution.Solution{
			Spec: solution.Spec{
				Resolvers: map[string]*resolver.Resolver{
					"greeting": {
						Resolve: &resolver.ResolvePhase{
							With: []resolver.ProviderSource{{
								Provider: "static",
								Inputs:   map[string]*spec.ValueRef{"value": {Literal: "hi"}},
							}},
						},
					},
					"consumer": {
						Resolve: &resolver.ResolvePhase{
							With: []resolver.ProviderSource{{
								Provider: "cel",
								Inputs: map[string]*spec.ValueRef{
									"expression": {Expr: exprPtr(expr)},
								},
							}},
						},
					},
				},
			},
		}
	}

	t.Run("typo'd hard reference is an error", func(t *testing.T) {
		result := Solution(solWithExpr(`_.greetng + "!"`), "test.yaml", newReg())

		findings := filterFindingsByRule(result, "unknown-resolver-reference")
		require.Len(t, findings, 1)
		assert.Equal(t, SeverityError, findings[0].Severity)
		assert.Contains(t, findings[0].Message, "greetng")
	})

	t.Run("defined hard reference is not flagged", func(t *testing.T) {
		result := Solution(solWithExpr(`_.greeting + "!"`), "test.yaml", newReg())
		assert.Empty(t, filterFindingsByRule(result, "unknown-resolver-reference"))
	})

	t.Run("optional reference to undefined resolver is not flagged here", func(t *testing.T) {
		// undefined-optional-reference owns that case; this rule must not
		// double-report it.
		result := Solution(solWithExpr(`_.?missing.orValue("")`), "test.yaml", newReg())
		assert.Empty(t, filterFindingsByRule(result, "unknown-resolver-reference"))
	})

	t.Run("reserved context variable is not flagged", func(t *testing.T) {
		// __actions and friends share the root namespace but are not resolvers.
		result := Solution(solWithExpr(`has(_.__actions)`), "test.yaml", newReg())
		assert.Empty(t, filterFindingsByRule(result, "unknown-resolver-reference"))
	})

	t.Run("bare go-template accessor is not flagged", func(t *testing.T) {
		// A bare {{ .field }} accessor may resolve against a step's data keys or
		// a forEach alias, so it is NOT an unambiguous resolver reference.
		// template-unknown-accessor handles those with full scope awareness.
		sol := &solution.Solution{
			Spec: solution.Spec{
				Resolvers: map[string]*resolver.Resolver{
					"rendered": {
						Resolve: &resolver.ResolvePhase{
							With: []resolver.ProviderSource{{
								Provider: "static",
								Inputs: map[string]*spec.ValueRef{
									"value": {Tmpl: tmplPtr("{{ .someDataKey }}")},
								},
							}},
						},
					},
				},
			},
		}

		result := Solution(sol, "test.yaml", newReg())
		assert.Empty(t, filterFindingsByRule(result, "unknown-resolver-reference"))
	})

	t.Run("dynamic index on ._ and $._ is not flagged as unknown resolver", func(t *testing.T) {
		sol := &solution.Solution{
			Spec: solution.Spec{
				Resolvers: map[string]*resolver.Resolver{
					"env": {
						Resolve: &resolver.ResolvePhase{
							With: []resolver.ProviderSource{{
								Provider: "static",
								Inputs:   map[string]*spec.ValueRef{"value": {Literal: "prod"}},
							}},
						},
					},
					"dynDotUnderscore": {
						DependsOn: []string{"env"},
						Resolve: &resolver.ResolvePhase{
							With: []resolver.ProviderSource{{
								Provider: "static",
								Inputs: map[string]*spec.ValueRef{
									"value": {Tmpl: tmplPtr(`{{$k := "env"}}{{ index ._ $k }}`)},
								},
							}},
						},
					},
					"dynDollarUnderscore": {
						DependsOn: []string{"env"},
						Resolve: &resolver.ResolvePhase{
							With: []resolver.ProviderSource{{
								Provider: "static",
								Inputs: map[string]*spec.ValueRef{
									"value": {Tmpl: tmplPtr(`{{$k := "env"}}{{ index $._ $k }} {{ index ($._) $k }}`)},
								},
							}},
						},
					},
				},
			},
		}

		result := Solution(sol, "test.yaml", newReg())
		assert.Empty(t, filterFindingsByRule(result, "unknown-resolver-reference"))
		assert.Empty(t, filterFindingsByRule(result, "tmpl-underscore-prefix"))
	})

	t.Run("explicit template resolver accessor is flagged", func(t *testing.T) {
		// {{ ._.name }} IS unambiguous, so a typo there is reported.
		sol := &solution.Solution{
			Spec: solution.Spec{
				Resolvers: map[string]*resolver.Resolver{
					"rendered": {
						Resolve: &resolver.ResolvePhase{
							With: []resolver.ProviderSource{{
								Provider: "static",
								Inputs: map[string]*spec.ValueRef{
									"value": {Tmpl: tmplPtr("{{ ._.greetng }}")},
								},
							}},
						},
					},
				},
			},
		}

		result := Solution(sol, "test.yaml", newReg())
		findings := filterFindingsByRule(result, "unknown-resolver-reference")
		require.Len(t, findings, 1)
		assert.Contains(t, findings[0].Message, "greetng")
	})

	t.Run("engine-injected __ keys are not flagged", func(t *testing.T) {
		// Hard access to an engine-injected context key must never be reported
		// as an undefined resolver. The engine injects keys beyond the ones
		// enumerated in reservedNames (notably __plan, injected by
		// resolver.Executor before any resolver runs), so the rule exempts the
		// whole `__` namespace rather than a hardcoded list -- matching
		// undefined-optional-reference.
		exprs := []string{
			`_["__plan"]["app"].phase`,
			`_.__plan`,
			`_["__actions"]`,
			`_.__item`,
		}
		for _, expr := range exprs {
			t.Run(expr, func(t *testing.T) {
				sol := &solution.Solution{
					Spec: solution.Spec{
						Resolvers: map[string]*resolver.Resolver{
							"app": {
								Resolve: &resolver.ResolvePhase{
									With: []resolver.ProviderSource{{
										Provider: "cel",
										Inputs: map[string]*spec.ValueRef{
											"expression": {Expr: exprPtr(expr)},
										},
									}},
								},
							},
						},
					},
				}

				result := Solution(sol, "test.yaml", newReg())
				assert.Empty(t, filterFindingsByRule(result, "unknown-resolver-reference"))
			})
		}
	})

	t.Run("suppressed messages.error reference does not hide unsuppressed step input reference", func(t *testing.T) {
		rawYAML := "apiVersion: scafctl.io/v1\n" + // 1
			"kind: Solution\n" + // 2
			"metadata:\n" + // 3
			"  name: dup-ref-suppress\n" + // 4
			"  version: 1.0.0\n" + // 5
			"spec:\n" + // 6
			"  resolvers:\n" + // 7
			"    consumer:\n" + // 8
			"      description: Consumer with suppressed error message ref and unsuppressed input ref\n" + // 9
			"      messages:\n" + // 10
			"        error:\n" + // 11
			"          expr: '_.missing' # scafctl-lint-ignore: unknown-resolver-reference\n" + // 12
			"      resolve:\n" + // 13
			"        with:\n" + // 14
			"          - provider: cel\n" + // 15
			"            inputs:\n" + // 16
			"              expression:\n" + // 17
			"                expr: '_.missing'\n" // 18

		sol := &solution.Solution{}
		sol.SetPath("solution.yaml")
		require.NoError(t, sol.UnmarshalFromBytes([]byte(rawYAML)))

		result := Solution(sol, "solution.yaml", newReg())
		findings := filterFindingsByRule(result, "unknown-resolver-reference")
		require.Len(t, findings, 1, "suppressed messages.error occurrence must not hide unsuppressed input occurrence")
		assert.Equal(t, "spec.resolvers.consumer.resolve.with[0].inputs.expression", findings[0].Location)
		assert.Equal(t, 17, findings[0].Line)
		assert.Empty(t, filterFindingsByRule(result, "unused-suppression"))
	})

	t.Run("suppressed optional reference and condition expression alias preserve unsuppressed site and dedupe remaining", func(t *testing.T) {
		rawYAML := "apiVersion: scafctl.io/v1\n" + // 1
			"kind: Solution\n" + // 2
			"metadata:\n" + // 3
			"  name: dup-opt-suppress\n" + // 4
			"  version: 1.0.0\n" + // 5
			"spec:\n" + // 6
			"  resolvers:\n" + // 7
			"    first:\n" + // 8
			"      description: Suppressed condition expression alias\n" + // 9
			"      when:\n" + // 10
			"        expression: '_.?missing.orValue(true)' # scafctl-lint-ignore: undefined-optional-reference\n" + // 11
			"      resolve:\n" + // 12
			"        with:\n" + // 13
			"          - provider: cel\n" + // 14
			"            inputs:\n" + // 15
			"              expression:\n" + // 16
			"                expr: '_.?missing.orValue(\"a\")'\n" + // 17
			"    second:\n" + // 18
			"      description: Third unsuppressed reference deduplicated after suppression\n" + // 19
			"      resolve:\n" + // 20
			"        with:\n" + // 21
			"          - provider: cel\n" + // 22
			"            inputs:\n" + // 23
			"              expression:\n" + // 24
			"                expr: '_.?missing.orValue(\"b\")'\n" // 25

		sol := &solution.Solution{}
		sol.SetPath("solution.yaml")
		require.NoError(t, sol.UnmarshalFromBytes([]byte(rawYAML)))

		result := Solution(sol, "solution.yaml", newReg())
		findings := filterFindingsByRule(result, "undefined-optional-reference")
		require.Len(t, findings, 1, "suppressed first site must reveal second site while deduplicating third")
		assert.Equal(t, "spec.resolvers.first.resolve.with[0].inputs.expression", findings[0].Location)
		assert.Equal(t, 16, findings[0].Line)
		assert.Empty(t, filterFindingsByRule(result, "unused-suppression"))
	})

	t.Run("composed multi-file suppression preserves unsuppressed cross-file resolver ref", func(t *testing.T) {
		primaryYAML := "apiVersion: scafctl.io/v1\n" +
			"kind: Solution\n" +
			"metadata:\n" +
			"  name: composed-dup-ref\n" +
			"  version: 1.0.0\n" +
			"compose:\n" +
			"  - part-a.yaml\n" +
			"  - part-b.yaml\n" +
			"spec:\n" +
			"  resolvers:\n" +
			"    base:\n" +
			"      description: Base\n" +
			"      resolve:\n" +
			"        with:\n" +
			"          - provider: static\n" +
			"            inputs:\n" +
			"              value: ok\n"
		partA := "spec:\n" + // 1
			"  resolvers:\n" + // 2
			"    alpha:\n" + // 3
			"      description: Suppressed missing ref in fragment A\n" + // 4
			"      resolve:\n" + // 5
			"        with:\n" + // 6
			"          - provider: cel\n" + // 7
			"            inputs:\n" + // 8
			"              expression:\n" + // 9
			"                expr: '_.missing' # scafctl-lint-ignore: unknown-resolver-reference\n" // 10
		partB := "spec:\n" + // 1
			"  resolvers:\n" + // 2
			"    beta:\n" + // 3
			"      description: Unsuppressed missing ref in fragment B\n" + // 4
			"      resolve:\n" + // 5
			"        with:\n" + // 6
			"          - provider: cel\n" + // 7
			"            inputs:\n" + // 8
			"              expression:\n" + // 9
			"                expr: '_.missing'\n" // 10

		sol, solPath := buildComposedSolutionForLintTest(t, primaryYAML, map[string]string{
			"part-a.yaml": partA,
			"part-b.yaml": partB,
		})
		result := Solution(sol, solPath, newReg())
		findings := filterFindingsByRule(result, "unknown-resolver-reference")
		require.Len(t, findings, 1)
		assert.Equal(t, filepath.Join(filepath.Dir(solPath), "part-b.yaml"), findings[0].SourceFile)
		assert.Equal(t, 9, findings[0].Line)
		assert.Empty(t, filterFindingsByRule(result, "unused-suppression"))
	})

	t.Run("function named expr does not suppress sibling invalid-function finding", func(t *testing.T) {
		rawYAML := "apiVersion: scafctl.io/v1\n" + // 1
			"kind: Solution\n" + // 2
			"metadata:\n" + // 3
			"  name: fn-expr-collision\n" + // 4
			"  version: 1.0.0\n" + // 5
			"spec:\n" + // 6
			"  functions:\n" + // 7
			"    # scafctl-lint-ignore: invalid-function\n" + // 8
			"    expr:\n" + // 9
			"      args:\n" + // 10
			"        - name: x\n" + // 11
			"          type: string\n" + // 12
			"      cel: 'x'\n" + // 13
			"    broken:\n" + // 14
			"      cel: ''\n" + // 15 (empty cel body triggers invalid-function on spec.functions)
			"  resolvers:\n" + // 16
			"    base:\n" + // 17
			"      description: Base\n" + // 18
			"      resolve:\n" + // 19
			"        with:\n" + // 20
			"          - provider: static\n" + // 21
			"            inputs:\n" + // 22
			"              value: ok\n" // 23

		sol := &solution.Solution{}
		sol.SetPath("solution.yaml")
		require.NoError(t, sol.LoadFromBytesLenient([]byte(rawYAML)))

		result := Solution(sol, "solution.yaml", newReg())
		assert.NotEmpty(t, filterFindingsByRule(result, "invalid-function"), "ignore on spec.functions.expr must not suppress spec.functions finding")
		assert.Len(t, filterFindingsByRule(result, "unused-suppression"), 1)
	})
}

func TestLintUndefinedOptionalReference_NoResolvers(t *testing.T) {
	// A solution with no spec.resolvers block must still have optional
	// references (here in a workflow action's `when` condition) checked
	// against the empty defined set, so an undefined optional reference is
	// reported instead of being silently skipped.
	reg := provider.NewRegistry()
	whenExpr := celexp.Expression(`_.?missing.orValue(false)`)

	sol := &solution.Solution{
		Spec: solution.Spec{
			Workflow: &action.Workflow{
				Actions: map[string]*action.Action{
					"main": {
						Name:        "main",
						Description: "main action",
						When:        &spec.Condition{Expr: &whenExpr},
					},
				},
			},
		},
	}

	result := Solution(sol, "test.yaml", reg)

	findings := filterFindingsByRule(result, "undefined-optional-reference")
	require.Len(t, findings, 1)
	assert.Equal(t, SeverityInfo, findings[0].Severity)
	assert.Contains(t, findings[0].Message, "missing")
}

func TestLintResolverUndefinedDependency(t *testing.T) {
	staticProv := newFakeProvider("static", map[string]*jsonschema.Schema{
		"value": {Type: "string"},
	})

	newSol := func(deps []string) *solution.Solution {
		return &solution.Solution{
			Spec: solution.Spec{
				Resolvers: map[string]*resolver.Resolver{
					"base": {
						Resolve: &resolver.ResolvePhase{
							With: []resolver.ProviderSource{{
								Provider: "static",
								Inputs:   map[string]*spec.ValueRef{"value": {Literal: "b"}},
							}},
						},
					},
					"app": {
						DependsOn: deps,
						Resolve: &resolver.ResolvePhase{
							With: []resolver.ProviderSource{{
								Provider: "static",
								Inputs:   map[string]*spec.ValueRef{"value": {Literal: "a"}},
							}},
						},
					},
				},
			},
		}
	}

	reg := provider.NewRegistry()
	_ = reg.Register(staticProv)

	tests := []struct {
		name          string
		deps          []string
		wantFindings  int
		wantSubstring string
	}{
		{name: "defined dependency is not flagged", deps: []string{"base"}, wantFindings: 0},
		{name: "undefined dependency is flagged", deps: []string{"doesNotExist"}, wantFindings: 1, wantSubstring: "doesNotExist"},
		{name: "empty dependency is flagged", deps: []string{""}, wantFindings: 1, wantSubstring: "empty"},
		{name: "self dependency is flagged", deps: []string{"app"}, wantFindings: 1, wantSubstring: "itself"},
		{name: "multiple undefined deps are all flagged", deps: []string{"missingA", "missingB"}, wantFindings: 2},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := Solution(newSol(tt.deps), "test.yaml", reg)
			findings := filterFindingsByRule(result, "resolver-undefined-dependency")
			require.Len(t, findings, tt.wantFindings)
			for _, f := range findings {
				assert.Equal(t, SeverityError, f.Severity)
			}
			if tt.wantSubstring != "" {
				require.Len(t, findings, 1)
				assert.Contains(t, findings[0].Message, tt.wantSubstring)
			}
		})
	}
}

func TestLintResolverUndefinedDependency_NilResolver(t *testing.T) {
	staticProv := newFakeProvider("static", map[string]*jsonschema.Schema{
		"value": {Type: "string"},
	})
	reg := provider.NewRegistry()
	_ = reg.Register(staticProv)

	// A nil resolver entry must be skipped without panicking and must not
	// produce a resolver-undefined-dependency finding.
	sol := &solution.Solution{
		Spec: solution.Spec{
			Resolvers: map[string]*resolver.Resolver{
				"nilResolver": nil,
				"app": {
					Resolve: &resolver.ResolvePhase{
						With: []resolver.ProviderSource{{
							Provider: "static",
							Inputs:   map[string]*spec.ValueRef{"value": {Literal: "a"}},
						}},
					},
				},
			},
		},
	}

	result := Solution(sol, "test.yaml", reg)
	findings := filterFindingsByRule(result, "resolver-undefined-dependency")
	assert.Empty(t, findings)
}

func TestLintResolverUndefinedDependency_NilTargetFlagged(t *testing.T) {
	staticProv := newFakeProvider("static", map[string]*jsonschema.Schema{
		"value": {Type: "string"},
	})
	reg := provider.NewRegistry()
	_ = reg.Register(staticProv)

	// A dependsOn reference to a resolver whose value is null must be flagged:
	// a null resolver is not a valid dependency target and execution fails.
	sol := &solution.Solution{
		Spec: solution.Spec{
			Resolvers: map[string]*resolver.Resolver{
				"nilResolver": nil,
				"app": {
					DependsOn: []string{"nilResolver"},
					Resolve: &resolver.ResolvePhase{
						With: []resolver.ProviderSource{{
							Provider: "static",
							Inputs:   map[string]*spec.ValueRef{"value": {Literal: "a"}},
						}},
					},
				},
			},
		},
	}

	result := Solution(sol, "test.yaml", reg)
	findings := filterFindingsByRule(result, "resolver-undefined-dependency")
	require.Len(t, findings, 1)
	assert.Equal(t, SeverityError, findings[0].Severity)
	assert.Contains(t, findings[0].Message, "nilResolver")
}

func TestLintNonValidationProvider(t *testing.T) {
	// "static" has CapabilityFrom, not CapabilityValidation
	staticProv := newFakeProvider("static", map[string]*jsonschema.Schema{
		"value": {Type: "string"},
	})
	validationProv := newFakeProvider("validation", map[string]*jsonschema.Schema{
		"expression": {Type: "string"},
	})
	validationProv.desc.Capabilities = []provider.Capability{provider.CapabilityValidation}

	reg := provider.NewRegistry()
	_ = reg.Register(staticProv)
	_ = reg.Register(validationProv)

	sol := &solution.Solution{
		Spec: solution.Spec{
			Resolvers: map[string]*resolver.Resolver{
				"test-resolver": {
					Type: "string",
					Resolve: &resolver.ResolvePhase{
						With: []resolver.ProviderSource{{
							Provider: "static",
							Inputs:   map[string]*spec.ValueRef{"value": {Literal: "ok"}},
						}},
					},
					Validate: &resolver.ValidatePhase{
						With: []resolver.ProviderValidation{
							{
								Provider: "static",
								Inputs:   map[string]*spec.ValueRef{"expression": {Literal: "true"}},
							},
							{
								Provider: "validation",
								Inputs:   map[string]*spec.ValueRef{"expression": {Literal: "true"}},
							},
						},
					},
				},
			},
		},
	}

	result := Solution(sol, "test.yaml", reg)

	findings := filterFindingsByRule(result, "non-validation-provider")
	require.Len(t, findings, 1)
	assert.Contains(t, findings[0].Message, "static")
	assert.Contains(t, findings[0].Message, "does not declare validation capability")
}

func TestLintNullResolverValue(t *testing.T) {
	reg := provider.NewRegistry()
	staticProv := newFakeProvider("static", map[string]*jsonschema.Schema{
		"value": {Type: "string"},
	})
	_ = reg.Register(staticProv)

	sol := &solution.Solution{
		Spec: solution.Spec{
			Resolvers: map[string]*resolver.Resolver{
				"map": nil,
				"hello": {
					Type: "string",
					Resolve: &resolver.ResolvePhase{
						With: []resolver.ProviderSource{{
							Provider: "static",
							Inputs:   map[string]*spec.ValueRef{"value": {Literal: "world"}},
						}},
					},
				},
			},
		},
	}

	result := Solution(sol, "test.yaml", reg)

	findings := filterFindingsByRule(result, "null-resolver")
	require.Len(t, findings, 1)
	assert.Equal(t, SeverityError, findings[0].Severity)
	assert.Contains(t, findings[0].Message, "null value")
	assert.Contains(t, findings[0].Location, "map")
}

func BenchmarkLintNullResolver(b *testing.B) {
	reg := provider.NewRegistry()
	staticProv := newFakeProvider("static", map[string]*jsonschema.Schema{
		"value": {Type: "string"},
	})
	_ = reg.Register(staticProv)

	sol := &solution.Solution{
		Spec: solution.Spec{
			Resolvers: map[string]*resolver.Resolver{
				"null_resolver": nil,
				"valid": {
					Type: "string",
					Resolve: &resolver.ResolvePhase{
						With: []resolver.ProviderSource{{
							Provider: "static",
							Inputs:   map[string]*spec.ValueRef{"value": {Literal: "ok"}},
						}},
					},
				},
			},
		},
	}

	b.ResetTimer()
	for b.Loop() {
		_ = Solution(sol, "bench.yaml", reg)
	}
}

func TestLintSchema_FileNotFound(t *testing.T) {
	result := &Result{Findings: make([]*Finding, 0)}
	lintSchema(nil, "/nonexistent/path/solution.yaml", result)
	// Should silently skip when there is no raw content and the file cannot be read.
	assert.Empty(t, result.Findings)
}

func TestLintSchema_ValidYAML(t *testing.T) {
	// Write a valid minimal YAML file (empty map)
	tmpFile := filepath.Join(t.TempDir(), "solution.yaml")
	require.NoError(t, os.WriteFile(tmpFile, []byte("name: test\nkind: Solution\napiVersion: v1\n"), 0o600))
	result := &Result{Findings: make([]*Finding, 0)}
	lintSchema(nil, tmpFile, result)
	// Might have findings or none, but should not panic
}

func TestLintSchema_InvalidYAML(t *testing.T) {
	// Write invalid YAML
	tmpFile := filepath.Join(t.TempDir(), "solution.yaml")
	require.NoError(t, os.WriteFile(tmpFile, []byte("{\ninvalid: [yaml\n"), 0o600))
	result := &Result{Findings: make([]*Finding, 0)}
	lintSchema(nil, tmpFile, result)
	// Should silently skip invalid YAML
	assert.Empty(t, result.Findings)
}

// TestLintSchema_RawContentPreferred verifies that when raw content is present,
// schema validation runs against it regardless of the (possibly bogus) file
// path -- so URL/catalog-sourced solutions with schema violations are caught
// instead of being silently skipped.
func TestLintSchema_RawContentPreferred(t *testing.T) {
	// Unknown top-level field "bogusField" violates the solution schema.
	raw := []byte("name: test\nkind: Solution\napiVersion: v1\nbogusField: nope\n")
	result := &Result{Findings: make([]*Finding, 0)}
	// A file path that does not exist on disk: the old behavior would read
	// this path, fail, and silently skip. With raw content preferred, the
	// violation must still be reported.
	lintSchema(raw, "/nonexistent/from-url/solution.yaml", result)

	found := false
	for _, f := range result.Findings {
		if f.RuleName == "schema-violation" {
			found = true
			break
		}
	}
	assert.True(t, found, "expected a schema-violation finding from raw content, got %+v", result.Findings)
}

// TestLintSchema_StateEnabledIsOptional verifies the schema matches the
// runtime contract that an absent state.enabled means enabled: a state block
// without it is not a schema violation.
func TestLintSchema_StateEnabledIsOptional(t *testing.T) {
	raw := []byte("apiVersion: scafctl.io/v1\nkind: Solution\nmetadata:\n  name: test\n  version: 1.0.0\nstate:\n  load:\n    provider: file\n    inputs:\n      path: state.json\n  save:\n    - extends: load\nspec:\n  resolvers:\n    r1:\n      resolve:\n        with:\n          - provider: static\n            inputs:\n              value: hello\n")
	result := &Result{Findings: make([]*Finding, 0)}
	lintSchema(raw, "/nonexistent/solution.yaml", result)

	for _, f := range result.Findings {
		assert.NotEqual(t, "schema-violation", f.RuleName, "unexpected schema violation: %+v", f)
	}
}

// TestLintSchema_RawContentFromNonFileSolution verifies the end-to-end path:
// a solution loaded from bytes (no file on disk) with an unknown top-level
// field still produces a schema-violation finding through lint.Solution.
func TestLintSchema_RawContentFromNonFileSolution(t *testing.T) {
	raw := []byte("apiVersion: scaffolding.oakwood-commons.io/v1\nkind: Solution\nmetadata:\n  name: test-sol\nspec:\n  resolvers:\n    r1:\n      value: hello\nbogusTopLevel: nope\n")
	sol := &solution.Solution{}
	require.NoError(t, sol.FromYAML(raw))

	// Path points at a non-existent file to simulate a URL/catalog source.
	result := Solution(sol, "https://example.com/solution.yaml", nil)

	found := false
	for _, f := range result.Findings {
		if f.RuleName == "schema-violation" {
			found = true
			break
		}
	}
	assert.True(t, found, "expected schema-violation from non-file source, got %+v", result.Findings)
}

func TestLintExpressions_AllPaths(t *testing.T) {
	tmplExpr := gotmpl.GoTemplatingContent("{{.InvalidTemplate")
	celExpr := celexp.Expression("invalid === CEL")
	celEmpty := celexp.Expression("")
	tmplEmpty := gotmpl.GoTemplatingContent("")

	inputs := map[string]*spec.ValueRef{
		"nilVal":      nil,
		"emptyExpr":   {Expr: &celEmpty},
		"emptyTmpl":   {Tmpl: &tmplEmpty},
		"invalidExpr": {Expr: &celExpr},
		"invalidTmpl": {Tmpl: &tmplExpr},
	}

	result := &Result{Findings: make([]*Finding, 0)}
	lintExpressions(inputs, "test.resolvers.myresolver", result, nil)

	// Should have findings for invalid CEL and invalid template
	findingRules := make([]string, 0, len(result.Findings))
	for _, f := range result.Findings {
		findingRules = append(findingRules, f.RuleName)
	}
	assert.Contains(t, findingRules, "invalid-expression")
	assert.Contains(t, findingRules, "invalid-template")
}

func TestLintExpressions_SprigFunctionsNotFalsePositive(t *testing.T) {
	// Sprig functions like replace, upper, lower, trim, default should not
	// trigger invalid-template findings.
	//
	// SetExtensionFuncMapFactory is called in TestMain.

	templates := []string{
		`{{ "hello.tpl" | replace ".tpl" "" }}`,
		`{{ "hello" | upper }}`,
		`{{ "HELLO" | lower }}`,
		`{{ " hello " | trim }}`,
		`{{ .value | default "fallback" }}`,
		`{{ list "a" "b" "c" | join "," }}`,
	}

	for _, tmpl := range templates {
		tmplContent := gotmpl.GoTemplatingContent(tmpl)
		inputs := map[string]*spec.ValueRef{
			"test": {Tmpl: &tmplContent},
		}
		result := &Result{Findings: make([]*Finding, 0)}
		lintExpressions(inputs, "test.resolvers.myresolver", result, nil)

		for _, f := range result.Findings {
			assert.NotEqual(t, "invalid-template", f.RuleName,
				"sprig template %q should not produce invalid-template finding, got: %s", tmpl, f.Message)
		}
	}
}

func TestLintSolution_NoResolversNoWorkflow(t *testing.T) {
	reg := provider.NewRegistry()
	sol := &solution.Solution{
		Spec: solution.Spec{},
	}
	result := Solution(sol, "test.yaml", reg)
	findings := filterFindingsByRule(result, "empty-solution")
	require.Len(t, findings, 1)
	assert.Equal(t, SeverityError, findings[0].Severity)
}

func TestLintResolverReservedName(t *testing.T) {
	reg := provider.NewRegistry()
	staticProv := newFakeProvider("static", map[string]*jsonschema.Schema{
		"value": {Type: "string"},
	})
	_ = reg.Register(staticProv)

	for _, reserved := range []string{"__actions", "__cwd", "__request"} {
		sol := &solution.Solution{
			Spec: solution.Spec{
				Resolvers: map[string]*resolver.Resolver{
					reserved: {
						Type: "string",
						Resolve: &resolver.ResolvePhase{
							With: []resolver.ProviderSource{{
								Provider: "static",
								Inputs:   map[string]*spec.ValueRef{"value": {Literal: "x"}},
							}},
						},
					},
				},
			},
		}

		result := Solution(sol, "test.yaml", reg)
		findings := filterFindingsByRule(result, "reserved-name")
		require.Len(t, findings, 1)
		assert.Contains(t, findings[0].Message, reserved)
	}

	// Referencing __cwd and __request in CEL and Go-template resolver expressions must lint cleanly.
	cwdExpr := celexp.Expression(`__cwd + "/go.mod"`)
	cwdTmpl := gotmpl.GoTemplatingContent(`{{ .__cwd }}/README.md`)
	reqExpr := celexp.Expression(`__request.authenticated ? __request.callerType : "cli"`)
	reqTmpl := gotmpl.GoTemplatingContent(`{{ if .__request.authenticated }}{{ .__request.callerType }}{{ else }}cli{{ end }}`)
	validSol := &solution.Solution{
		Spec: solution.Spec{
			Resolvers: map[string]*resolver.Resolver{
				"callerPath": {
					Description: "Caller path via CEL",
					Type:        "string",
					Resolve: &resolver.ResolvePhase{
						With: []resolver.ProviderSource{{
							Provider: "static",
							Inputs:   map[string]*spec.ValueRef{"value": {Expr: &cwdExpr}},
						}},
					},
				},
				"callerReadme": {
					Description: "Caller path via template",
					Type:        "string",
					Resolve: &resolver.ResolvePhase{
						With: []resolver.ProviderSource{{
							Provider: "static",
							Inputs:   map[string]*spec.ValueRef{"value": {Tmpl: &cwdTmpl}},
						}},
					},
				},
				"callerIdentity": {
					Description: "Caller identity via CEL",
					Type:        "string",
					Resolve: &resolver.ResolvePhase{
						With: []resolver.ProviderSource{{
							Provider: "static",
							Inputs:   map[string]*spec.ValueRef{"value": {Expr: &reqExpr}},
						}},
					},
				},
				"callerIdentityTmpl": {
					Description: "Caller identity via template",
					Type:        "string",
					Resolve: &resolver.ResolvePhase{
						With: []resolver.ProviderSource{{
							Provider: "static",
							Inputs:   map[string]*spec.ValueRef{"value": {Tmpl: &reqTmpl}},
						}},
					},
				},
			},
		},
	}
	validRes := Solution(validSol, "test.yaml", reg)
	assert.Equal(t, 0, validRes.ErrorCount)

	// Reserved __cwd and __request as forEach item or index alias must be flagged in lint.
	arrExpr := celexp.Expression(`["a"]`)
	for _, fe := range []*spec.ForEachClause{
		{Item: "__cwd", In: &spec.ValueRef{Expr: &arrExpr}},
		{Index: "__cwd", In: &spec.ValueRef{Expr: &arrExpr}},
		{Item: "__request", In: &spec.ValueRef{Expr: &arrExpr}},
		{Index: "__request", In: &spec.ValueRef{Expr: &arrExpr}},
	} {
		aliasSol := &solution.Solution{
			Spec: solution.Spec{
				Resolvers: map[string]*resolver.Resolver{
					"items": {
						Description: "Test forEach alias",
						Type:        "array",
						Resolve: &resolver.ResolvePhase{
							With: []resolver.ProviderSource{{
								Provider: "static",
								ForEach:  fe,
								Inputs:   map[string]*spec.ValueRef{"value": {Literal: "x"}},
							}},
						},
					},
				},
			},
		}
		aliasRes := Solution(aliasSol, "test.yaml", reg)
		findings := filterFindingsByRule(aliasRes, "reserved-name")
		require.Len(t, findings, 1)
		assert.Contains(t, findings[0].Message, "reserved")
	}

	// Non-engine __region alias must remain permitted in lint.
	regionSol := &solution.Solution{
		Spec: solution.Spec{
			Resolvers: map[string]*resolver.Resolver{
				"items": {
					Description: "Test custom __region alias",
					Type:        "array",
					Resolve: &resolver.ResolvePhase{
						With: []resolver.ProviderSource{{
							Provider: "static",
							ForEach:  &spec.ForEachClause{Item: "__region", In: &spec.ValueRef{Expr: &arrExpr}},
							Inputs:   map[string]*spec.ValueRef{"value": {Literal: "x"}},
						}},
					},
				},
			},
		},
	}
	assert.Empty(t, filterFindingsByRule(Solution(regionSol, "test.yaml", reg), "reserved-name"))
}

func TestLintResolvers_NilResolvers(t *testing.T) {
	reg := provider.NewRegistry()
	// lintResolvers should early-return when Resolvers is nil
	// Use a solution with a workflow only so we don't hit empty-solution
	sol := &solution.Solution{
		Spec: solution.Spec{
			Workflow: &action.Workflow{
				Actions: map[string]*action.Action{
					"my-action": {
						Name:        "my-action",
						Description: "does something",
						Provider:    "",
					},
				},
			},
		},
	}
	result := Solution(sol, "test.yaml", reg)
	// No reserved-name or null-resolver findings expected
	for _, f := range result.Findings {
		assert.NotEqual(t, "reserved-name", f.RuleName)
		assert.NotEqual(t, "null-resolver", f.RuleName)
	}
}

func TestLintResolvers_MissingProviderInResolveStep(t *testing.T) {
	reg := provider.NewRegistry()
	// The provider "nonexistent" is not registered
	sol := &solution.Solution{
		Spec: solution.Spec{
			Resolvers: map[string]*resolver.Resolver{
				"data": {
					Type:        "string",
					Description: "fetches data",
					Resolve: &resolver.ResolvePhase{
						With: []resolver.ProviderSource{{
							Provider: "nonexistent",
							Inputs:   map[string]*spec.ValueRef{},
						}},
					},
				},
			},
		},
	}
	result := Solution(sol, "test.yaml", reg)
	findings := filterFindingsByRule(result, "missing-provider")
	assert.NotEmpty(t, findings)
}

func TestLintResolverSelfReferences_MessageExprAndTmpl(t *testing.T) {
	reg := provider.NewRegistry()
	staticProv := newFakeProvider("static", map[string]*jsonschema.Schema{
		"value": {Type: "string"},
	})
	_ = reg.Register(staticProv)

	celExpr := celexp.Expression("_.myresolver.isValid()")
	tmplExpr := gotmpl.GoTemplatingContent("{{_.myresolver}}")

	sol := &solution.Solution{
		Spec: solution.Spec{
			Resolvers: map[string]*resolver.Resolver{
				"myresolver": {
					Type:        "string",
					Description: "with self-refs",
					Resolve: &resolver.ResolvePhase{
						With: []resolver.ProviderSource{{
							Provider: "static",
							Inputs:   map[string]*spec.ValueRef{"value": {Literal: "x"}},
						}},
					},
					Validate: &resolver.ValidatePhase{
						With: []resolver.ProviderValidation{
							{
								Provider: "static",
								Inputs:   map[string]*spec.ValueRef{"value": {Literal: "ok"}},
								Message: &spec.ValueRef{
									Expr: &celExpr,
								},
							},
							{
								Provider: "static",
								Inputs:   map[string]*spec.ValueRef{"value": {Literal: "ok"}},
								Message: &spec.ValueRef{
									Tmpl: &tmplExpr,
								},
							},
						},
					},
				},
			},
		},
	}

	result := Solution(sol, "test.yaml", reg)
	findings := filterFindingsByRule(result, "resolver-self-reference")
	assert.GreaterOrEqual(t, len(findings), 2)
}

func TestLintWorkflow_FinallyWithForEach(t *testing.T) {
	reg := provider.NewRegistry()
	celExpr := celexp.Expression("['a','b']")

	sol := &solution.Solution{
		Spec: solution.Spec{
			Workflow: &action.Workflow{
				Actions: map[string]*action.Action{
					"main": {
						Name:        "main",
						Description: "main action",
					},
				},
				Finally: map[string]*action.Action{
					"cleanup": {
						Name:        "cleanup",
						Description: "cleanup action",
						ForEach: &spec.ForEachClause{
							In: &spec.ValueRef{Expr: &celExpr},
						},
					},
				},
			},
		},
	}

	result := Solution(sol, "test.yaml", reg)
	findings := filterFindingsByRule(result, "finally-with-foreach")
	require.Len(t, findings, 1)
	assert.Contains(t, findings[0].Location, "cleanup")
}

func TestLintWorkflow_ExplicitOnFinally(t *testing.T) {
	reg := provider.NewRegistry()

	sol := &solution.Solution{
		Spec: solution.Spec{
			Workflow: &action.Workflow{
				Actions: map[string]*action.Action{
					"main": {
						Name:        "main",
						Description: "main action",
					},
				},
				Finally: map[string]*action.Action{
					"cleanup": {
						Name:        "cleanup",
						Description: "cleanup action",
						Explicit:    true,
					},
				},
			},
		},
	}

	result := Solution(sol, "test.yaml", reg)
	findings := filterFindingsByRule(result, "explicit-on-finally")
	require.Len(t, findings, 1)
	assert.Contains(t, findings[0].Location, "cleanup")
	assert.Equal(t, SeverityWarning, findings[0].Severity)
}

func TestLintAction_MissingProviderAndLongTimeout(t *testing.T) {
	reg := provider.NewRegistry()

	longTimeout := duration.New(15 * time.Minute)

	sol := &solution.Solution{
		Spec: solution.Spec{
			Workflow: &action.Workflow{
				Actions: map[string]*action.Action{
					"deploy": {
						Name:        "deploy",
						Description: "deploys",
						Provider:    "nonexistent-provider",
						Timeout:     &longTimeout,
					},
				},
			},
		},
	}

	result := Solution(sol, "test.yaml", reg)

	// Should have missing-provider finding
	mpFindings := filterFindingsByRule(result, "missing-provider")
	assert.NotEmpty(t, mpFindings)

	// Should have long-timeout finding
	ltFindings := filterFindingsByRule(result, "long-timeout")
	assert.NotEmpty(t, ltFindings)
}

func TestLintProviderInputsForStep_EmptyProviderName(t *testing.T) {
	reg := provider.NewRegistry()
	result := &Result{Findings: make([]*Finding, 0)}
	// providerName="" → early return → no findings
	lintProviderInputsForStep("", map[string]*spec.ValueRef{"key": {Literal: "val"}}, "loc", result, reg)
	assert.Empty(t, result.Findings)
}

func TestLintProviderInputsForStep_NilInputs(t *testing.T) {
	reg := provider.NewRegistry()
	result := &Result{Findings: make([]*Finding, 0)}
	// inputs=nil → early return → no findings
	lintProviderInputsForStep("static", nil, "loc", result, reg)
	assert.Empty(t, result.Findings)
}

func TestLintProviderInputsForStep_AdditionalProperties(t *testing.T) {
	// Provider schema allows additional properties → unknown keys are skipped
	prov := &fakeProvider{
		desc: &provider.Descriptor{
			Name:       "flexible",
			APIVersion: "v1",
			Version:    semver.MustParse("1.0.0"),
			Schema: &jsonschema.Schema{
				Type: "object",
				Properties: map[string]*jsonschema.Schema{
					"known": {Type: "string"},
				},
				AdditionalProperties: &jsonschema.Schema{},
			},
			OutputSchemas: map[provider.Capability]*jsonschema.Schema{
				provider.CapabilityFrom: {Type: "object"},
			},
			Description:  "flexible provider",
			Capabilities: []provider.Capability{provider.CapabilityFrom},
		},
	}
	reg := provider.NewRegistry()
	_ = reg.Register(prov)

	result := &Result{Findings: make([]*Finding, 0)}
	lintProviderInputsForStep("flexible", map[string]*spec.ValueRef{
		"unknown-key": {Literal: "value"},
	}, "loc", result, reg)

	// No unknown-provider-input should be reported because additionalProperties allows it
	for _, f := range result.Findings {
		assert.NotEqual(t, "unknown-provider-input", f.RuleName)
	}
}

func TestLintProviderInputsForStep_ExecCommandInjection(t *testing.T) {
	// Create an exec provider (or a provider named "exec")
	celExpr := celexp.Expression("_.myresolver")
	execProv := &fakeProvider{
		desc: &provider.Descriptor{
			Name:       "exec",
			APIVersion: "v1",
			Version:    semver.MustParse("1.0.0"),
			Schema: &jsonschema.Schema{
				Type: "object",
				Properties: map[string]*jsonschema.Schema{
					"command": {Type: "string"},
					"args":    {Type: "array"},
				},
			},
			OutputSchemas: map[provider.Capability]*jsonschema.Schema{
				provider.CapabilityFrom: {Type: "object"},
			},
			Description:  "exec provider",
			Capabilities: []provider.Capability{provider.CapabilityFrom},
		},
	}
	reg := provider.NewRegistry()
	_ = reg.Register(execProv)

	result := &Result{Findings: make([]*Finding, 0)}
	lintProviderInputsForStep("exec", map[string]*spec.ValueRef{
		"command": {Expr: &celExpr},
	}, "resolvers.myresolver.resolve.with[0]", result, reg)

	findings := filterFindingsByRule(result, "exec-command-injection")
	assert.Len(t, findings, 1)
}

func TestLintTemplateUnderscorePrefix(t *testing.T) {
	tests := []struct {
		name        string
		tmpl        string
		expectError bool
		errorCount  int
	}{
		{
			name:        "underscore prefix triggers info",
			tmpl:        "{{ ._.config.appName }}",
			expectError: true,
			errorCount:  1,
		},
		{
			name:        "multiple underscore refs same resolver",
			tmpl:        "{{ ._.config.appName }} {{ ._.config.version }}",
			expectError: true,
			errorCount:  1, // deduplicated per resolver name
		},
		{
			name:        "multiple different underscore refs",
			tmpl:        "{{ ._.config.appName }} {{ ._.env }}",
			expectError: true,
			errorCount:  2,
		},
		{
			name:        "direct access - no error",
			tmpl:        "{{ .config.appName }}",
			expectError: false,
		},
		{
			name:        "no dot-underscore - no error",
			tmpl:        "plain text with no templates",
			expectError: false,
		},
		{
			name:        "__self is not flagged",
			tmpl:        "{{ .__self }}",
			expectError: false,
		},
		{
			name:        "__actions is not flagged",
			tmpl:        "{{ .__actions.build.result }}",
			expectError: false,
		},
		{
			// Regression: an underscore ref inside a call to an author-defined
			// function must still be flagged. Before reference extraction
			// tolerated unknown functions, the template failed to parse and the
			// lint silently produced nothing.
			name:        "underscore ref inside author-function call is flagged",
			tmpl:        "{{ greet ._.config.appName }}",
			expectError: true,
			errorCount:  1,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := &Result{Findings: make([]*Finding, 0)}
			lintTemplateUnderscorePrefix(tt.tmpl, "resolvers.msg.resolve.with[0].inputs.message", result)
			findings := filterFindingsByRule(result, "tmpl-underscore-prefix")
			if tt.expectError {
				assert.Len(t, findings, tt.errorCount)
				if len(findings) > 0 {
					assert.Equal(t, SeverityInfo, findings[0].Severity)
				}
			} else {
				assert.Empty(t, findings)
			}
		})
	}
}

func TestLintTemplateAccessors(t *testing.T) {
	dataExpr := celexp.Expression(`{"appName": _.appName}`)

	tests := []struct {
		name      string
		resolvers map[string]*resolver.Resolver
		wantNames []string
	}{
		{
			name: "typo accessor with known data keys is flagged",
			resolvers: map[string]*resolver.Resolver{
				"appName": {Name: "appName"},
				"rendered": {
					Name: "rendered",
					Resolve: &resolver.ResolvePhase{With: []resolver.ProviderSource{{
						Provider: "go-template",
						Inputs: map[string]*spec.ValueRef{
							"template": {Literal: `app = "{{ .appNam }}"`},
							"data":     {Expr: &dataExpr},
						},
					}}},
				},
			},
			wantNames: []string{"appNam"},
		},
		{
			name: "valid resolver ref is not flagged",
			resolvers: map[string]*resolver.Resolver{
				"appName": {Name: "appName"},
				"rendered": {
					Name: "rendered",
					Resolve: &resolver.ResolvePhase{With: []resolver.ProviderSource{{
						Provider: "go-template",
						Inputs: map[string]*spec.ValueRef{
							"template": {Literal: `{{ .appName }}`},
						},
					}}},
				},
			},
			wantNames: nil,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sol := &solution.Solution{Spec: solution.Spec{Resolvers: tt.resolvers}}
			result := &Result{Findings: make([]*Finding, 0)}
			lintTemplateAccessors(sol, result)

			findings := filterFindingsByRule(result, "template-unknown-accessor")
			assert.Len(t, findings, len(tt.wantNames))
			for _, name := range tt.wantNames {
				found := false
				for _, f := range findings {
					assert.Equal(t, SeverityWarning, f.Severity)
					if strings.Contains(f.Message, name) {
						found = true
					}
				}
				assert.True(t, found, "expected a finding mentioning %q", name)
			}
		})
	}
}

//nolint:unparam // capability is parameterized for test flexibility
func newStateProvider(name string, capability provider.Capability) *fakeProvider {
	outputSchema := &jsonschema.Schema{Type: "object"}
	if capability == provider.CapabilityState {
		outputSchema = &jsonschema.Schema{
			Type: "object",
			Properties: map[string]*jsonschema.Schema{
				"success": {Type: "boolean"},
			},
		}
	}
	return &fakeProvider{
		desc: &provider.Descriptor{
			Name:        name,
			APIVersion:  "v1",
			Version:     semver.MustParse("1.0.0"),
			Description: "State provider",
			Capabilities: []provider.Capability{
				capability,
			},
			OutputSchemas: map[provider.Capability]*jsonschema.Schema{
				capability: outputSchema,
			},
		},
	}
}

func TestLintState_MissingLoadProvider(t *testing.T) {
	sol := &solution.Solution{
		APIVersion: "scafctl.io/v1",
		Kind:       "Solution",
		Metadata:   solution.Metadata{Name: "test"},
		Spec:       solution.Spec{Resolvers: map[string]*resolver.Resolver{"a": {Type: "string", Resolve: &resolver.ResolvePhase{With: []resolver.ProviderSource{{Provider: "static"}}}}}},
		State: &state.Config{
			Enabled: &spec.ValueRef{Literal: true},
			Load:    &state.LoadConfig{Provider: ""},
		},
	}
	reg := provider.NewRegistry()
	_ = reg.Register(newFakeProvider("static", nil))

	result := Solution(sol, "test.yaml", reg)
	findings := filterFindingsByRule(result, "missing-state-load-provider")
	assert.Len(t, findings, 1)
}

func TestLintState_InvalidLoadProvider(t *testing.T) {
	sol := &solution.Solution{
		APIVersion: "scafctl.io/v1",
		Kind:       "Solution",
		Metadata:   solution.Metadata{Name: "test"},
		Spec:       solution.Spec{Resolvers: map[string]*resolver.Resolver{"a": {Type: "string", Resolve: &resolver.ResolvePhase{With: []resolver.ProviderSource{{Provider: "static"}}}}}},
		State: &state.Config{
			Enabled: &spec.ValueRef{Literal: true},
			Load:    &state.LoadConfig{Provider: "nonexistent"},
		},
	}
	reg := provider.NewRegistry()
	_ = reg.Register(newFakeProvider("static", nil))

	result := Solution(sol, "test.yaml", reg)
	findings := filterFindingsByRule(result, "invalid-state-load-provider")
	assert.Len(t, findings, 1)
}

func TestLintState_BundlePluginSuppressesFinding(t *testing.T) {
	sol := &solution.Solution{
		APIVersion: "scafctl.io/v1",
		Kind:       "Solution",
		Metadata:   solution.Metadata{Name: "test"},
		Spec:       solution.Spec{Resolvers: map[string]*resolver.Resolver{"a": {Type: "string", Resolve: &resolver.ResolvePhase{With: []resolver.ProviderSource{{Provider: "static"}}}}}},
		Bundle: solution.Bundle{
			Plugins: []solution.PluginDependency{
				{Name: "github", Kind: solution.PluginKindProvider, Version: ">=0.1.0"},
			},
		},
		State: &state.Config{
			Enabled: &spec.ValueRef{Literal: true},
			Load: &state.LoadConfig{
				Provider: "github",
				Inputs:   map[string]*spec.ValueRef{"repo": {Literal: "my-org/my-repo"}},
			},
		},
	}
	reg := provider.NewRegistry()
	_ = reg.Register(newFakeProvider("static", nil))

	result := Solution(sol, "test.yaml", reg)
	findings := filterFindingsByRule(result, "invalid-state-load-provider")
	assert.Empty(t, findings, "bundle.plugins-declared provider should not trigger invalid-state-load-provider")
}

func TestLintBundlePlugins_BuiltinWarning(t *testing.T) {
	sol := &solution.Solution{
		APIVersion: "scafctl.io/v1",
		Kind:       "Solution",
		Metadata:   solution.Metadata{Name: "test"},
		Spec:       solution.Spec{Resolvers: map[string]*resolver.Resolver{"a": {Type: "string", Resolve: &resolver.ResolvePhase{With: []resolver.ProviderSource{{Provider: "cel"}}}}}},
		Bundle: solution.Bundle{
			Plugins: []solution.PluginDependency{
				{Name: "cel", Kind: solution.PluginKindProvider, Version: "1.0.0"},
			},
		},
	}
	reg := provider.NewRegistry()

	result := Solution(sol, "test.yaml", reg)
	findings := filterFindingsByRule(result, "builtin-in-bundle-plugins")
	require.Len(t, findings, 1)
	assert.Equal(t, SeverityWarning, findings[0].Severity)
	assert.Contains(t, findings[0].Message, "cel")
	assert.Contains(t, findings[0].Message, "builtin provider")
}

func TestLintBundlePlugins_ExternalNoWarning(t *testing.T) {
	sol := &solution.Solution{
		APIVersion: "scafctl.io/v1",
		Kind:       "Solution",
		Metadata:   solution.Metadata{Name: "test"},
		Spec:       solution.Spec{Resolvers: map[string]*resolver.Resolver{"a": {Type: "string", Resolve: &resolver.ResolvePhase{With: []resolver.ProviderSource{{Provider: "static"}}}}}},
		Bundle: solution.Bundle{
			Plugins: []solution.PluginDependency{
				{Name: "aws-provider", Kind: solution.PluginKindProvider, Version: ">=1.0.0"},
			},
		},
	}
	reg := provider.NewRegistry()
	_ = reg.Register(newFakeProvider("static", nil))

	result := Solution(sol, "test.yaml", reg)
	findings := filterFindingsByRule(result, "builtin-in-bundle-plugins")
	assert.Empty(t, findings, "external provider should not trigger builtin-in-bundle-plugins")
}

func TestLintBundlePlugins_MultipleBuiltins(t *testing.T) {
	sol := &solution.Solution{
		APIVersion: "scafctl.io/v1",
		Kind:       "Solution",
		Metadata:   solution.Metadata{Name: "test"},
		Spec:       solution.Spec{Resolvers: map[string]*resolver.Resolver{"a": {Type: "string", Resolve: &resolver.ResolvePhase{With: []resolver.ProviderSource{{Provider: "static"}}}}}},
		Bundle: solution.Bundle{
			Plugins: []solution.PluginDependency{
				{Name: "cel", Kind: solution.PluginKindProvider, Version: "1.0.0"},
				{Name: "aws-provider", Kind: solution.PluginKindProvider, Version: ">=1.0.0"},
				{Name: "file", Kind: solution.PluginKindProvider, Version: ">=0.1.0"},
			},
		},
	}
	reg := provider.NewRegistry()
	_ = reg.Register(newFakeProvider("static", nil))

	result := Solution(sol, "test.yaml", reg)
	findings := filterFindingsByRule(result, "builtin-in-bundle-plugins")
	assert.Len(t, findings, 2, "should warn for both cel and file, not aws-provider")
}

func TestLintBundlePlugins_AuthHandlerNotWarned(t *testing.T) {
	sol := &solution.Solution{
		APIVersion: "scafctl.io/v1",
		Kind:       "Solution",
		Metadata:   solution.Metadata{Name: "test"},
		Spec:       solution.Spec{Resolvers: map[string]*resolver.Resolver{"a": {Type: "string", Resolve: &resolver.ResolvePhase{With: []resolver.ProviderSource{{Provider: "static"}}}}}},
		Bundle: solution.Bundle{
			Plugins: []solution.PluginDependency{
				{Name: "cel", Kind: solution.PluginKindAuthHandler, Version: "1.0.0"},
			},
		},
	}
	reg := provider.NewRegistry()
	_ = reg.Register(newFakeProvider("static", nil))

	result := Solution(sol, "test.yaml", reg)
	findings := filterFindingsByRule(result, "builtin-in-bundle-plugins")
	assert.Empty(t, findings, "auth handler with builtin name should not trigger warning")
}

func TestLintBundlePlugins_RepatriatedLocalBuiltinsAreInfo(t *testing.T) {
	sol := &solution.Solution{
		APIVersion: "scafctl.io/v1",
		Kind:       "Solution",
		Metadata:   solution.Metadata{Name: "test"},
		Spec:       solution.Spec{Resolvers: map[string]*resolver.Resolver{"a": {Type: "string", Resolve: &resolver.ResolvePhase{With: []resolver.ProviderSource{{Provider: "static"}}}}}},
		Bundle: solution.Bundle{
			Plugins: []solution.PluginDependency{
				{Name: "env", Kind: solution.PluginKindProvider, Version: "latest"},
				{Name: "git", Kind: solution.PluginKindProvider, Version: "latest"},
				{Name: "metadata", Kind: solution.PluginKindProvider, Version: "latest"},
				{Name: "directory", Kind: solution.PluginKindProvider, Version: "latest"},
				{Name: "secret", Kind: solution.PluginKindProvider, Version: "latest"},
				{Name: "oci", Kind: solution.PluginKindProvider, Version: "latest"},
				{Name: "sleep", Kind: solution.PluginKindProvider, Version: "latest"},
			},
		},
	}
	reg := provider.NewRegistry()
	_ = reg.Register(newFakeProvider("static", nil))

	result := Solution(sol, "test.yaml", reg)
	findings := filterFindingsByRule(result, "builtin-in-bundle-plugins")
	require.Len(t, findings, 7)
	for _, f := range findings {
		assert.Equal(t, SeverityInfo, f.Severity)
	}
	assert.Equal(t, 0, result.WarnCount)
}

func TestLintState_ProviderWithoutCapabilityState(t *testing.T) {
	sol := &solution.Solution{
		APIVersion: "scafctl.io/v1",
		Kind:       "Solution",
		Metadata:   solution.Metadata{Name: "test"},
		Spec:       solution.Spec{Resolvers: map[string]*resolver.Resolver{"a": {Type: "string", Resolve: &resolver.ResolvePhase{With: []resolver.ProviderSource{{Provider: "static"}}}}}},
		State: &state.Config{
			Enabled: &spec.ValueRef{Literal: true},
			Load:    &state.LoadConfig{Provider: "static"},
		},
	}
	reg := provider.NewRegistry()
	_ = reg.Register(newFakeProvider("static", nil))

	result := Solution(sol, "test.yaml", reg)
	findings := filterFindingsByRule(result, "invalid-state-load-provider")
	assert.Len(t, findings, 1)
}

func TestLintState_ValidConfig(t *testing.T) {
	sol := &solution.Solution{
		APIVersion: "scafctl.io/v1",
		Kind:       "Solution",
		Metadata:   solution.Metadata{Name: "test"},
		Spec: solution.Spec{
			Resolvers: map[string]*resolver.Resolver{
				"greeting": {
					Type:    "string",
					Resolve: &resolver.ResolvePhase{With: []resolver.ProviderSource{{Provider: "static"}}},
				},
			},
		},
		State: &state.Config{
			Enabled: &spec.ValueRef{Literal: true},
			Load: &state.LoadConfig{
				Provider: "file",
				Inputs:   map[string]*spec.ValueRef{"path": {Literal: "test.json"}},
			},
			Save: []state.SaveTarget{{Extends: state.ExtendsLoad}},
		},
	}
	reg := provider.NewRegistry()
	_ = reg.Register(newFakeProvider("static", nil))
	_ = reg.Register(newStateProvider("file", provider.CapabilityState))

	result := Solution(sol, "test.yaml", reg)
	stateFindings := []*Finding{}
	for _, f := range result.Findings {
		if f.Category == "state" {
			stateFindings = append(stateFindings, f)
		}
	}
	assert.Empty(t, stateFindings)
}

func TestLintState_EnabledRefToStateIndependentResolverAllowed(t *testing.T) {
	rslvrName := "my_flag"
	sol := &solution.Solution{
		APIVersion: "scafctl.io/v1",
		Kind:       "Solution",
		Metadata:   solution.Metadata{Name: "test"},
		Spec: solution.Spec{
			Resolvers: map[string]*resolver.Resolver{
				"my_flag": {
					Type:    "bool",
					Resolve: &resolver.ResolvePhase{With: []resolver.ProviderSource{{Provider: "static"}}},
				},
			},
		},
		State: &state.Config{
			Enabled: &spec.ValueRef{Resolver: &rslvrName},
			Load: &state.LoadConfig{
				Provider: "file",
				Inputs:   map[string]*spec.ValueRef{"path": {Literal: "test.json"}},
			},
		},
	}
	reg := provider.NewRegistry()
	_ = reg.Register(newFakeProvider("static", nil))
	_ = reg.Register(newStateProvider("file", provider.CapabilityState))

	result := Solution(sol, "test.yaml", reg)
	// my_flag is state-independent (uses static), so referencing it at load time
	// is now allowed -- the engine resolves it in the two-phase pre-load.
	assert.Empty(t, filterFindingsByRule(result, "state-ref-state-dependent"))
	assert.Empty(t, filterFindingsByRule(result, "state-ref-unknown"))
}

func TestLintState_EnabledRefToStateDependentResolverRejected(t *testing.T) {
	rslvrName := "saved_flag"
	sol := &solution.Solution{
		APIVersion: "scafctl.io/v1",
		Kind:       "Solution",
		Metadata:   solution.Metadata{Name: "test"},
		Spec: solution.Spec{
			Resolvers: map[string]*resolver.Resolver{
				// saved_flag reads the state snapshot, so it cannot run before
				// state is loaded -- referencing it at load time is a cycle.
				"saved_flag": {
					Type:    "bool",
					Resolve: &resolver.ResolvePhase{With: []resolver.ProviderSource{{Provider: state.ReadProviderName}}},
				},
			},
		},
		State: &state.Config{
			Enabled: &spec.ValueRef{Resolver: &rslvrName},
			Load: &state.LoadConfig{
				Provider: "file",
				Inputs:   map[string]*spec.ValueRef{"path": {Literal: "test.json"}},
			},
		},
	}
	reg := provider.NewRegistry()
	_ = reg.Register(newStateProvider(state.ReadProviderName, provider.CapabilityState))
	_ = reg.Register(newStateProvider("file", provider.CapabilityState))

	result := Solution(sol, "test.yaml", reg)
	findings := filterFindingsByRule(result, "state-ref-state-dependent")
	assert.Len(t, findings, 1)
	assert.Contains(t, findings[0].Message, "state.enabled")
	assert.Contains(t, findings[0].Message, "saved_flag")
}

func TestLintState_EnabledRefToUnknownResolverRejected(t *testing.T) {
	rslvrName := "does_not_exist"
	sol := &solution.Solution{
		APIVersion: "scafctl.io/v1",
		Kind:       "Solution",
		Metadata:   solution.Metadata{Name: "test"},
		Spec: solution.Spec{
			Resolvers: map[string]*resolver.Resolver{
				"my_flag": {
					Type:    "bool",
					Resolve: &resolver.ResolvePhase{With: []resolver.ProviderSource{{Provider: "static"}}},
				},
			},
		},
		State: &state.Config{
			Enabled: &spec.ValueRef{Resolver: &rslvrName},
			Load: &state.LoadConfig{
				Provider: "file",
				Inputs:   map[string]*spec.ValueRef{"path": {Literal: "test.json"}},
			},
		},
	}
	reg := provider.NewRegistry()
	_ = reg.Register(newFakeProvider("static", nil))
	_ = reg.Register(newStateProvider("file", provider.CapabilityState))

	result := Solution(sol, "test.yaml", reg)
	findings := filterFindingsByRule(result, "state-ref-unknown")
	assert.Len(t, findings, 1)
	assert.Contains(t, findings[0].Message, "state.enabled")
	assert.Contains(t, findings[0].Message, "does_not_exist")
}

func TestLintState_LoadInputRefToStateIndependentResolverAllowed(t *testing.T) {
	rslvrName := "app_name"
	sol := &solution.Solution{
		APIVersion: "scafctl.io/v1",
		Kind:       "Solution",
		Metadata:   solution.Metadata{Name: "test"},
		Spec: solution.Spec{
			Resolvers: map[string]*resolver.Resolver{
				"app_name": {
					Type:    "string",
					Resolve: &resolver.ResolvePhase{With: []resolver.ProviderSource{{Provider: "static"}}},
				},
			},
		},
		State: &state.Config{
			Enabled: &spec.ValueRef{Literal: true},
			Load: &state.LoadConfig{
				Provider: "file",
				Inputs: map[string]*spec.ValueRef{
					"path": {Resolver: &rslvrName},
				},
			},
		},
	}
	reg := provider.NewRegistry()
	_ = reg.Register(newFakeProvider("static", nil))
	_ = reg.Register(newStateProvider("file", provider.CapabilityState))

	result := Solution(sol, "test.yaml", reg)
	// app_name is state-independent, so a load input may reference it.
	assert.Empty(t, filterFindingsByRule(result, "state-ref-state-dependent"))
	assert.Empty(t, filterFindingsByRule(result, "state-ref-unknown"))
}

func TestLintState_LoadInputRefToStateDependentResolverRejected(t *testing.T) {
	rslvrName := "saved_path"
	sol := &solution.Solution{
		APIVersion: "scafctl.io/v1",
		Kind:       "Solution",
		Metadata:   solution.Metadata{Name: "test"},
		Spec: solution.Spec{
			Resolvers: map[string]*resolver.Resolver{
				"saved_path": {
					Type:    "string",
					Resolve: &resolver.ResolvePhase{With: []resolver.ProviderSource{{Provider: state.ReadProviderName}}},
				},
			},
		},
		State: &state.Config{
			Enabled: &spec.ValueRef{Literal: true},
			Load: &state.LoadConfig{
				Provider: "file",
				Inputs: map[string]*spec.ValueRef{
					"path": {Resolver: &rslvrName},
				},
			},
		},
	}
	reg := provider.NewRegistry()
	_ = reg.Register(newStateProvider(state.ReadProviderName, provider.CapabilityState))
	_ = reg.Register(newStateProvider("file", provider.CapabilityState))

	result := Solution(sol, "test.yaml", reg)
	findings := filterFindingsByRule(result, "state-ref-state-dependent")
	assert.Len(t, findings, 1)
	assert.Contains(t, findings[0].Message, "path")
	assert.Contains(t, findings[0].Message, "saved_path")
}

func TestLintState_SaveTargetStateRef(t *testing.T) {
	expr := celexp.Expression("__state.branch")
	sol := &solution.Solution{
		APIVersion: "scafctl.io/v1",
		Kind:       "Solution",
		Metadata:   solution.Metadata{Name: "test"},
		Spec: solution.Spec{
			Resolvers: map[string]*resolver.Resolver{
				"env": {
					Type:    "string",
					Resolve: &resolver.ResolvePhase{With: []resolver.ProviderSource{{Provider: "static"}}},
				},
			},
		},
		State: &state.Config{
			Enabled: &spec.ValueRef{Literal: true},
			Load: &state.LoadConfig{
				Provider: "github",
				Inputs:   map[string]*spec.ValueRef{"path": {Literal: "state.json"}},
			},
			Save: []state.SaveTarget{
				{
					Extends: state.ExtendsLoad,
					Inputs: map[string]*spec.ValueRef{
						"branch": {Expr: &expr},
					},
				},
			},
		},
	}
	reg := provider.NewRegistry()
	_ = reg.Register(newFakeProvider("static", nil))
	_ = reg.Register(newStateProvider("github", provider.CapabilityState))

	result := Solution(sol, "test.yaml", reg)
	findings := filterFindingsByRule(result, "state-save-state-ref")
	assert.Len(t, findings, 1)
	assert.Contains(t, findings[0].Message, "branch")
}

func TestLintState_SaveTargetRslvrAllowed(t *testing.T) {
	rslvrName := "featureBranch"
	sol := &solution.Solution{
		APIVersion: "scafctl.io/v1",
		Kind:       "Solution",
		Metadata:   solution.Metadata{Name: "test"},
		Spec: solution.Spec{
			Resolvers: map[string]*resolver.Resolver{
				"featureBranch": {
					Type:    "string",
					Resolve: &resolver.ResolvePhase{With: []resolver.ProviderSource{{Provider: "static"}}},
				},
			},
		},
		State: &state.Config{
			Enabled: &spec.ValueRef{Literal: true},
			Load: &state.LoadConfig{
				Provider: "github",
				Inputs:   map[string]*spec.ValueRef{"path": {Literal: "state.json"}},
			},
			Save: []state.SaveTarget{
				{
					Extends: state.ExtendsLoad,
					Inputs: map[string]*spec.ValueRef{
						"branch": {Resolver: &rslvrName},
					},
				},
			},
		},
	}
	reg := provider.NewRegistry()
	_ = reg.Register(newFakeProvider("static", nil))
	_ = reg.Register(newStateProvider("github", provider.CapabilityState))

	result := Solution(sol, "test.yaml", reg)
	// rslvr: is allowed in save-target inputs (unlike load inputs)
	findings := filterFindingsByRule(result, "state-ref-state-dependent")
	assert.Empty(t, findings)
	findings = filterFindingsByRule(result, "state-save-state-ref")
	assert.Empty(t, findings)
}

func TestLintState_SaveTargetNoFalsePositive(t *testing.T) {
	// Expressions using 'state/' as a string prefix must NOT trigger the state-ref rule
	expr := celexp.Expression("'state/' + _.branch")
	sol := &solution.Solution{
		APIVersion: "scafctl.io/v1",
		Kind:       "Solution",
		Metadata:   solution.Metadata{Name: "test"},
		Spec: solution.Spec{
			Resolvers: map[string]*resolver.Resolver{
				"branch": {
					Type:    "string",
					Resolve: &resolver.ResolvePhase{With: []resolver.ProviderSource{{Provider: "static"}}},
				},
			},
		},
		State: &state.Config{
			Enabled: &spec.ValueRef{Literal: true},
			Load: &state.LoadConfig{
				Provider: "github",
				Inputs:   map[string]*spec.ValueRef{"path": {Literal: "state.json"}},
			},
			Save: []state.SaveTarget{
				{
					Extends: state.ExtendsLoad,
					Inputs: map[string]*spec.ValueRef{
						"path": {Expr: &expr},
					},
				},
			},
		},
	}
	reg := provider.NewRegistry()
	_ = reg.Register(newFakeProvider("static", nil))
	_ = reg.Register(newStateProvider("github", provider.CapabilityState))

	result := Solution(sol, "test.yaml", reg)
	findings := filterFindingsByRule(result, "state-save-state-ref")
	assert.Empty(t, findings, "expression using 'state/' string should not trigger false positive")
}

func TestLintState_GitHubNoSaveBranch(t *testing.T) {
	sol := &solution.Solution{
		APIVersion: "scafctl.io/v1",
		Kind:       "Solution",
		Metadata:   solution.Metadata{Name: "test"},
		Spec: solution.Spec{
			Resolvers: map[string]*resolver.Resolver{
				"env": {
					Type:    "string",
					Resolve: &resolver.ResolvePhase{With: []resolver.ProviderSource{{Provider: "static"}}},
				},
			},
		},
		State: &state.Config{
			Enabled: &spec.ValueRef{Literal: true},
			Load: &state.LoadConfig{
				Provider: "github",
				Inputs:   map[string]*spec.ValueRef{"path": {Literal: "state.json"}},
			},
			Save: []state.SaveTarget{{Extends: state.ExtendsLoad}},
		},
	}
	reg := provider.NewRegistry()
	_ = reg.Register(newFakeProvider("static", nil))
	_ = reg.Register(newStateProvider("github", provider.CapabilityState))

	result := Solution(sol, "test.yaml", reg)
	findings := filterFindingsByRule(result, "state-github-no-save-branch")
	require.Len(t, findings, 1)
	assert.Contains(t, findings[0].Location, "state.save[0]")
	assert.Contains(t, findings[0].Message, "no branch configured")
}

func TestLintState_GitHubWithBranchInSaveTargetInputs(t *testing.T) {
	rslvrName := "featureBranch"
	sol := &solution.Solution{
		APIVersion: "scafctl.io/v1",
		Kind:       "Solution",
		Metadata:   solution.Metadata{Name: "test"},
		Spec: solution.Spec{
			Resolvers: map[string]*resolver.Resolver{
				"featureBranch": {
					Type:    "string",
					Resolve: &resolver.ResolvePhase{With: []resolver.ProviderSource{{Provider: "static"}}},
				},
			},
		},
		State: &state.Config{
			Enabled: &spec.ValueRef{Literal: true},
			Load: &state.LoadConfig{
				Provider: "github",
				Inputs:   map[string]*spec.ValueRef{"path": {Literal: "state.json"}},
			},
			Save: []state.SaveTarget{
				{
					Extends: state.ExtendsLoad,
					Inputs: map[string]*spec.ValueRef{
						"branch": {Resolver: &rslvrName},
					},
				},
			},
		},
	}
	reg := provider.NewRegistry()
	_ = reg.Register(newFakeProvider("static", nil))
	_ = reg.Register(newStateProvider("github", provider.CapabilityState))

	result := Solution(sol, "test.yaml", reg)
	findings := filterFindingsByRule(result, "state-github-no-save-branch")
	assert.Empty(t, findings) // branch is configured on the save target
}

func TestLintState_GitHubWithBranchInLoadInputs(t *testing.T) {
	sol := &solution.Solution{
		APIVersion: "scafctl.io/v1",
		Kind:       "Solution",
		Metadata:   solution.Metadata{Name: "test"},
		Spec: solution.Spec{
			Resolvers: map[string]*resolver.Resolver{
				"env": {
					Type:    "string",
					Resolve: &resolver.ResolvePhase{With: []resolver.ProviderSource{{Provider: "static"}}},
				},
			},
		},
		State: &state.Config{
			Enabled: &spec.ValueRef{Literal: true},
			Load: &state.LoadConfig{
				Provider: "github",
				Inputs: map[string]*spec.ValueRef{
					"path":   {Literal: "state.json"},
					"branch": {Literal: "main"},
				},
			},
			Save: []state.SaveTarget{{Extends: state.ExtendsLoad}},
		},
	}
	reg := provider.NewRegistry()
	_ = reg.Register(newFakeProvider("static", nil))
	_ = reg.Register(newStateProvider("github", provider.CapabilityState))

	result := Solution(sol, "test.yaml", reg)
	findings := filterFindingsByRule(result, "state-github-no-save-branch")
	assert.Empty(t, findings) // an extends target inherits the branch from load inputs
}

func TestLintState_NonGitHubNoSaveBranchHint(t *testing.T) {
	sol := &solution.Solution{
		APIVersion: "scafctl.io/v1",
		Kind:       "Solution",
		Metadata:   solution.Metadata{Name: "test"},
		Spec: solution.Spec{
			Resolvers: map[string]*resolver.Resolver{
				"env": {
					Type:    "string",
					Resolve: &resolver.ResolvePhase{With: []resolver.ProviderSource{{Provider: "static"}}},
				},
			},
		},
		State: &state.Config{
			Enabled: &spec.ValueRef{Literal: true},
			Load: &state.LoadConfig{
				Provider: "file",
				Inputs:   map[string]*spec.ValueRef{"path": {Literal: "state.json"}},
			},
			Save: []state.SaveTarget{{Extends: state.ExtendsLoad}},
		},
	}
	reg := provider.NewRegistry()
	_ = reg.Register(newFakeProvider("static", nil))
	_ = reg.Register(newStateProvider("file", provider.CapabilityState))

	result := Solution(sol, "test.yaml", reg)
	findings := filterFindingsByRule(result, "state-github-no-save-branch")
	assert.Empty(t, findings) // hint only fires for github provider
}

func TestLintState_InvalidFormat_SaveTarget(t *testing.T) {
	sol := &solution.Solution{
		APIVersion: "scafctl.io/v1",
		Kind:       "Solution",
		Metadata:   solution.Metadata{Name: "test"},
		Spec: solution.Spec{
			Resolvers: map[string]*resolver.Resolver{
				"env": {Type: "string", Resolve: &resolver.ResolvePhase{With: []resolver.ProviderSource{{Provider: "static"}}}},
			},
		},
		State: &state.Config{
			Enabled: &spec.ValueRef{Literal: true},
			Load: &state.LoadConfig{
				Provider: "file",
				Inputs:   map[string]*spec.ValueRef{"path": {Literal: "state.json"}},
			},
			Save: []state.SaveTarget{
				{Extends: state.ExtendsLoad, Format: "bogus"},
			},
		},
	}
	reg := provider.NewRegistry()
	_ = reg.Register(newFakeProvider("static", nil))
	_ = reg.Register(newStateProvider("file", provider.CapabilityState))

	result := Solution(sol, "test.yaml", reg)
	findings := filterFindingsByRule(result, "invalid-state-format")
	require.Len(t, findings, 1)
	assert.Equal(t, SeverityError, findings[0].Severity)
	assert.Contains(t, findings[0].Location, "state.save[0]")
}

func TestLintState_ValidFormats_SaveTarget(t *testing.T) {
	for _, format := range []string{"", state.FormatFull, state.FormatIntent} {
		t.Run(format, func(t *testing.T) {
			sol := &solution.Solution{
				APIVersion: "scafctl.io/v1",
				Kind:       "Solution",
				Metadata:   solution.Metadata{Name: "test"},
				Spec: solution.Spec{
					Resolvers: map[string]*resolver.Resolver{
						"env": {Type: "string", Resolve: &resolver.ResolvePhase{With: []resolver.ProviderSource{{Provider: "static"}}}},
					},
				},
				State: &state.Config{
					Enabled: &spec.ValueRef{Literal: true},
					Load: &state.LoadConfig{
						Provider: "file",
						Inputs:   map[string]*spec.ValueRef{"path": {Literal: "state.json"}},
					},
					Save: []state.SaveTarget{
						{Extends: state.ExtendsLoad, Format: format},
					},
				},
			}
			reg := provider.NewRegistry()
			_ = reg.Register(newFakeProvider("static", nil))
			_ = reg.Register(newStateProvider("file", provider.CapabilityState))

			result := Solution(sol, "test.yaml", reg)
			assert.Empty(t, filterFindingsByRule(result, "invalid-state-format"))
		})
	}
}

func TestLintState_Save_MissingProvider(t *testing.T) {
	sol := &solution.Solution{
		APIVersion: "scafctl.io/v1",
		Kind:       "Solution",
		Metadata:   solution.Metadata{Name: "test"},
		Spec: solution.Spec{
			Resolvers: map[string]*resolver.Resolver{
				"env": {Type: "string", Resolve: &resolver.ResolvePhase{With: []resolver.ProviderSource{{Provider: "static"}}}},
			},
		},
		State: &state.Config{
			Enabled: &spec.ValueRef{Literal: true},
			Load: &state.LoadConfig{
				Provider: "file",
				Inputs:   map[string]*spec.ValueRef{"path": {Literal: "state.json"}},
			},
			Save: []state.SaveTarget{
				{Extends: state.ExtendsLoad},
				{Inputs: map[string]*spec.ValueRef{"path": {Literal: "intent.json"}}}, // missing provider
			},
		},
	}
	reg := provider.NewRegistry()
	_ = reg.Register(newFakeProvider("static", nil))
	_ = reg.Register(newStateProvider("file", provider.CapabilityState))

	result := Solution(sol, "test.yaml", reg)
	findings := filterFindingsByRule(result, "missing-state-save-provider")
	require.Len(t, findings, 1)
	assert.Contains(t, findings[0].Location, "state.save[1]")
}

func TestLintState_Save_InvalidProvider(t *testing.T) {
	sol := &solution.Solution{
		APIVersion: "scafctl.io/v1",
		Kind:       "Solution",
		Metadata:   solution.Metadata{Name: "test"},
		Spec: solution.Spec{
			Resolvers: map[string]*resolver.Resolver{
				"env": {Type: "string", Resolve: &resolver.ResolvePhase{With: []resolver.ProviderSource{{Provider: "static"}}}},
			},
		},
		State: &state.Config{
			Enabled: &spec.ValueRef{Literal: true},
			Load: &state.LoadConfig{
				Provider: "file",
				Inputs:   map[string]*spec.ValueRef{"path": {Literal: "state.json"}},
			},
			Save: []state.SaveTarget{
				{Provider: "static", Inputs: map[string]*spec.ValueRef{"path": {Literal: "intent.json"}}},
			},
		},
	}
	reg := provider.NewRegistry()
	_ = reg.Register(newFakeProvider("static", nil))
	_ = reg.Register(newStateProvider("file", provider.CapabilityState))

	result := Solution(sol, "test.yaml", reg)
	findings := filterFindingsByRule(result, "invalid-state-save-provider")
	require.Len(t, findings, 1)
}

func TestLintState_Save_ValidConfig(t *testing.T) {
	sol := &solution.Solution{
		APIVersion: "scafctl.io/v1",
		Kind:       "Solution",
		Metadata:   solution.Metadata{Name: "test"},
		Spec: solution.Spec{
			Resolvers: map[string]*resolver.Resolver{
				"env": {Type: "string", Resolve: &resolver.ResolvePhase{With: []resolver.ProviderSource{{Provider: "static"}}}},
			},
		},
		State: &state.Config{
			Enabled: &spec.ValueRef{Literal: true},
			Load: &state.LoadConfig{
				Provider: "file",
				Inputs:   map[string]*spec.ValueRef{"path": {Literal: ".scafctl/state.json"}},
			},
			Save: []state.SaveTarget{
				{Extends: state.ExtendsLoad},
				{
					Provider: "file",
					Format:   state.FormatIntent,
					Inputs:   map[string]*spec.ValueRef{"path": {Literal: "intent/sandbox.json"}},
				},
			},
		},
	}
	reg := provider.NewRegistry()
	_ = reg.Register(newFakeProvider("static", nil))
	_ = reg.Register(newStateProvider("file", provider.CapabilityState))

	result := Solution(sol, "test.yaml", reg)
	stateFindings := []*Finding{}
	for _, f := range result.Findings {
		if f.Category == "state" {
			stateFindings = append(stateFindings, f)
		}
	}
	assert.Empty(t, stateFindings)
}

func TestLintState_Save_InvalidTargetDoesNotBlockOthers(t *testing.T) {
	sol := &solution.Solution{
		APIVersion: "scafctl.io/v1",
		Kind:       "Solution",
		Metadata:   solution.Metadata{Name: "test"},
		Spec: solution.Spec{
			Resolvers: map[string]*resolver.Resolver{
				"env": {Type: "string", Resolve: &resolver.ResolvePhase{With: []resolver.ProviderSource{{Provider: "static"}}}},
			},
		},
		State: &state.Config{
			Enabled: &spec.ValueRef{Literal: true},
			Load: &state.LoadConfig{
				Provider: "file",
				Inputs:   map[string]*spec.ValueRef{"path": {Literal: "state.json"}},
			},
			Save: []state.SaveTarget{
				{Extends: state.ExtendsLoad},
				{Inputs: map[string]*spec.ValueRef{"path": {Literal: "a.json"}}}, // missing provider
				{Provider: "file", Format: "bogus", Inputs: map[string]*spec.ValueRef{"path": {Literal: "b.json"}}},
			},
		},
	}
	reg := provider.NewRegistry()
	_ = reg.Register(newFakeProvider("static", nil))
	_ = reg.Register(newStateProvider("file", provider.CapabilityState))

	result := Solution(sol, "test.yaml", reg)
	assert.Len(t, filterFindingsByRule(result, "missing-state-save-provider"), 1, "save[1] must still be reported")
	assert.Len(t, filterFindingsByRule(result, "invalid-state-format"), 1, "save[2]'s independent problem must still be reported")
}

func TestLintState_ParameterNarrowing_ValidOnIntentTarget(t *testing.T) {
	sol := &solution.Solution{
		APIVersion: "scafctl.io/v1",
		Kind:       "Solution",
		Metadata:   solution.Metadata{Name: "test"},
		Spec: solution.Spec{
			Resolvers: map[string]*resolver.Resolver{
				"appName": {Type: "string", Resolve: &resolver.ResolvePhase{With: []resolver.ProviderSource{{Provider: "static"}}}},
			},
		},
		State: &state.Config{
			Enabled: &spec.ValueRef{Literal: true},
			Load: &state.LoadConfig{
				Provider: "file",
				Inputs:   map[string]*spec.ValueRef{"path": {Literal: "state.json"}},
			},
			Save: []state.SaveTarget{
				{
					Extends:    state.ExtendsLoad,
					Format:     state.FormatIntent,
					Parameters: &state.ParameterProjection{Include: []string{"appName"}},
					Inputs:     map[string]*spec.ValueRef{"path": {Literal: "intent.json"}},
				},
			},
		},
	}
	reg := provider.NewRegistry()
	_ = reg.Register(newFakeProvider("static", nil))
	_ = reg.Register(newStateProvider("file", provider.CapabilityState))

	result := Solution(sol, "test.yaml", reg)
	assert.Empty(t, filterFindingsByRule(result, "invalid-state-parameter-narrowing"))
	assert.Empty(t, filterFindingsByRule(result, "conflicting-state-parameter-narrowing"))
}

func TestLintState_ParameterNarrowing_InvalidOnFullTarget(t *testing.T) {
	sol := &solution.Solution{
		APIVersion: "scafctl.io/v1",
		Kind:       "Solution",
		Metadata:   solution.Metadata{Name: "test"},
		Spec: solution.Spec{
			Resolvers: map[string]*resolver.Resolver{
				"appName": {Type: "string", Resolve: &resolver.ResolvePhase{With: []resolver.ProviderSource{{Provider: "static"}}}},
			},
		},
		State: &state.Config{
			Enabled: &spec.ValueRef{Literal: true},
			Load: &state.LoadConfig{
				Provider: "file",
				Inputs:   map[string]*spec.ValueRef{"path": {Literal: "state.json"}},
			},
			Save: []state.SaveTarget{
				{
					Extends:    state.ExtendsLoad,
					Format:     state.FormatFull,
					Parameters: &state.ParameterProjection{Include: []string{"appName"}},
				},
			},
		},
	}
	reg := provider.NewRegistry()
	_ = reg.Register(newFakeProvider("static", nil))
	_ = reg.Register(newStateProvider("file", provider.CapabilityState))

	result := Solution(sol, "test.yaml", reg)
	findings := filterFindingsByRule(result, "invalid-state-parameter-narrowing")
	require.Len(t, findings, 1)
	assert.Equal(t, SeverityError, findings[0].Severity)
}

func TestLintState_ParameterNarrowing_InvalidOnUnsetFormatTarget(t *testing.T) {
	// An unset Format defaults to full at runtime -- narrowing must be
	// rejected exactly as it is for an explicit format: full.
	sol := &solution.Solution{
		APIVersion: "scafctl.io/v1",
		Kind:       "Solution",
		Metadata:   solution.Metadata{Name: "test"},
		Spec: solution.Spec{
			Resolvers: map[string]*resolver.Resolver{
				"appName": {Type: "string", Resolve: &resolver.ResolvePhase{With: []resolver.ProviderSource{{Provider: "static"}}}},
			},
		},
		State: &state.Config{
			Enabled: &spec.ValueRef{Literal: true},
			Load: &state.LoadConfig{
				Provider: "file",
				Inputs:   map[string]*spec.ValueRef{"path": {Literal: "state.json"}},
			},
			Save: []state.SaveTarget{
				{
					Extends:    state.ExtendsLoad,
					Parameters: &state.ParameterProjection{Exclude: []string{"mode"}},
				},
			},
		},
	}
	reg := provider.NewRegistry()
	_ = reg.Register(newFakeProvider("static", nil))
	_ = reg.Register(newStateProvider("file", provider.CapabilityState))

	result := Solution(sol, "test.yaml", reg)
	require.Len(t, filterFindingsByRule(result, "invalid-state-parameter-narrowing"), 1)
}

func TestLintState_ParameterNarrowing_ConflictingIncludeAndExclude(t *testing.T) {
	sol := &solution.Solution{
		APIVersion: "scafctl.io/v1",
		Kind:       "Solution",
		Metadata:   solution.Metadata{Name: "test"},
		Spec: solution.Spec{
			Resolvers: map[string]*resolver.Resolver{
				"appName": {Type: "string", Resolve: &resolver.ResolvePhase{With: []resolver.ProviderSource{{Provider: "static"}}}},
			},
		},
		State: &state.Config{
			Enabled: &spec.ValueRef{Literal: true},
			Load: &state.LoadConfig{
				Provider: "file",
				Inputs:   map[string]*spec.ValueRef{"path": {Literal: "state.json"}},
			},
			Save: []state.SaveTarget{
				{
					Extends: state.ExtendsLoad,
					Format:  state.FormatIntent,
					Parameters: &state.ParameterProjection{
						Include: []string{"appName"},
						Exclude: []string{"mode"},
					},
				},
			},
		},
	}
	reg := provider.NewRegistry()
	_ = reg.Register(newFakeProvider("static", nil))
	_ = reg.Register(newStateProvider("file", provider.CapabilityState))

	result := Solution(sol, "test.yaml", reg)
	findings := filterFindingsByRule(result, "conflicting-state-parameter-narrowing")
	require.Len(t, findings, 1)
	assert.Equal(t, SeverityError, findings[0].Severity)
	// A valid format (intent) means the format-mismatch rule must not also fire.
	assert.Empty(t, filterFindingsByRule(result, "invalid-state-parameter-narrowing"))
}

func TestLintState_ParameterNarrowing_AppliesToExtendsTarget(t *testing.T) {
	sol := &solution.Solution{
		APIVersion: "scafctl.io/v1",
		Kind:       "Solution",
		Metadata:   solution.Metadata{Name: "test"},
		Spec: solution.Spec{
			Resolvers: map[string]*resolver.Resolver{
				"appName": {Type: "string", Resolve: &resolver.ResolvePhase{With: []resolver.ProviderSource{{Provider: "static"}}}},
			},
		},
		State: &state.Config{
			Enabled: &spec.ValueRef{Literal: true},
			Load: &state.LoadConfig{
				Provider: "file",
				Inputs:   map[string]*spec.ValueRef{"path": {Literal: ".scafctl/state.json"}},
			},
			Save: []state.SaveTarget{
				{
					Provider:   "file",
					Parameters: &state.ParameterProjection{Include: []string{"appName"}},
					Inputs:     map[string]*spec.ValueRef{"path": {Literal: "intent/sandbox.json"}},
				},
			},
		},
	}
	reg := provider.NewRegistry()
	_ = reg.Register(newFakeProvider("static", nil))
	_ = reg.Register(newStateProvider("file", provider.CapabilityState))

	result := Solution(sol, "test.yaml", reg)
	// The target's Format is unset (defaults to full at runtime), so
	// narrowing it is invalid exactly like the full-format case.
	findings := filterFindingsByRule(result, "invalid-state-parameter-narrowing")
	require.Len(t, findings, 1)
	assert.Contains(t, findings[0].Location, "state.save[0]")
}

func TestLintState_ParameterNarrowing_ReportedEvenWithoutProvider(t *testing.T) {
	// A save target with no provider at all still gets its own missing-provider
	// finding, but the narrowing problem must be reported in the SAME lint
	// pass -- not hidden until the user fixes the provider and re-runs lint.
	sol := &solution.Solution{
		APIVersion: "scafctl.io/v1",
		Kind:       "Solution",
		Metadata:   solution.Metadata{Name: "test"},
		Spec: solution.Spec{
			Resolvers: map[string]*resolver.Resolver{
				"appName": {Type: "string", Resolve: &resolver.ResolvePhase{With: []resolver.ProviderSource{{Provider: "static"}}}},
			},
		},
		State: &state.Config{
			Enabled: &spec.ValueRef{Literal: true},
			Save: []state.SaveTarget{
				{
					Provider:   "",
					Parameters: &state.ParameterProjection{Include: []string{"appName"}},
					Inputs:     map[string]*spec.ValueRef{"path": {Literal: "state.json"}},
				},
			},
		},
	}
	reg := provider.NewRegistry()
	_ = reg.Register(newFakeProvider("static", nil))

	result := Solution(sol, "test.yaml", reg)
	assert.Len(t, filterFindingsByRule(result, "missing-state-save-provider"), 1)
	assert.Len(t, filterFindingsByRule(result, "invalid-state-parameter-narrowing"), 1,
		"narrowing on a full/unset-format target must be reported even when the provider is also missing")
}

// newStateRuleSolution builds a minimal solution with the given state config
// for the new-rule tests. The registry must still be populated by the caller.
func newStateRuleSolution(st *state.Config) *solution.Solution {
	return &solution.Solution{
		APIVersion: "scafctl.io/v1",
		Kind:       "Solution",
		Metadata:   solution.Metadata{Name: "test"},
		Spec: solution.Spec{
			Resolvers: map[string]*resolver.Resolver{
				"env": {Type: "string", Resolve: &resolver.ResolvePhase{With: []resolver.ProviderSource{{Provider: "static"}}}},
			},
		},
		State: st,
	}
}

func newStateRegistry(t *testing.T) *provider.Registry {
	t.Helper()
	reg := provider.NewRegistry()
	require.NoError(t, reg.Register(newFakeProvider("static", nil)))
	require.NoError(t, reg.Register(newStateProvider("file", provider.CapabilityState)))
	require.NoError(t, reg.Register(newStateProvider("github", provider.CapabilityState)))
	return reg
}

func TestLintState_EmptyConfig(t *testing.T) {
	t.Run("neither load nor save", func(t *testing.T) {
		sol := newStateRuleSolution(&state.Config{Enabled: &spec.ValueRef{Literal: true}})
		result := Solution(sol, "test.yaml", newStateRegistry(t))

		findings := filterFindingsByRule(result, "empty-state-config")
		require.Len(t, findings, 1)
		assert.Equal(t, SeverityWarning, findings[0].Severity)
		assert.Contains(t, findings[0].Message, "neither load nor save")
	})

	t.Run("with load and save targets", func(t *testing.T) {
		sol := newStateRuleSolution(&state.Config{
			Load: &state.LoadConfig{Provider: "file"},
			Save: []state.SaveTarget{{Extends: state.ExtendsLoad}},
		})
		result := Solution(sol, "test.yaml", newStateRegistry(t))
		assert.Empty(t, filterFindingsByRule(result, "empty-state-config"))
	})

	t.Run("an empty block cannot honor an immutable resolver", func(t *testing.T) {
		sol := newStateRuleSolution(&state.Config{Enabled: &spec.ValueRef{Literal: true}})
		sol.Spec.Resolvers["id"] = &resolver.Resolver{Type: "string", Immutable: true, Resolve: &resolver.ResolvePhase{With: []resolver.ProviderSource{{Provider: "static"}}}}
		result := Solution(sol, "test.yaml", newStateRegistry(t))

		findings := filterFindingsByRule(result, "immutable-requires-state")
		require.Len(t, findings, 1, "an empty state block persists nothing, like no block at all")
		assert.Equal(t, SeverityError, findings[0].Severity)
		assert.Equal(t, "resolvers.id", findings[0].Location)
	})
}

func TestLintState_SaveExtends(t *testing.T) {
	tests := []struct {
		name      string
		state     *state.Config
		wantCount int
		wantLoc   string
	}{
		{
			name: "unsupported extends value",
			state: &state.Config{
				Load: &state.LoadConfig{Provider: "file"},
				Save: []state.SaveTarget{{Extends: "elsewhere"}},
			},
			wantCount: 1,
			wantLoc:   "state.save[0].extends",
		},
		{
			name: "extends combined with provider",
			state: &state.Config{
				Load: &state.LoadConfig{Provider: "file"},
				Save: []state.SaveTarget{{Extends: state.ExtendsLoad, Provider: "file"}},
			},
			wantCount: 1,
			wantLoc:   "state.save[0].extends",
		},
		{
			name: "extends without a load block",
			state: &state.Config{
				Save: []state.SaveTarget{{Extends: state.ExtendsLoad}},
			},
			wantCount: 1,
			wantLoc:   "state.save[0].extends",
		},
		{
			name: "valid extends load",
			state: &state.Config{
				Load: &state.LoadConfig{Provider: "file"},
				Save: []state.SaveTarget{{Extends: state.ExtendsLoad}},
			},
			wantCount: 0,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := Solution(newStateRuleSolution(tt.state), "test.yaml", newStateRegistry(t))
			findings := filterFindingsByRule(result, "invalid-state-save-extends")
			assert.Len(t, findings, tt.wantCount)
			if tt.wantCount > 0 {
				assert.Equal(t, SeverityError, findings[0].Severity)
				assert.Contains(t, findings[0].Location, tt.wantLoc)
			}
		})
	}
}

func TestLintState_SaveCheckpoint(t *testing.T) {
	t.Run("checkpoint on intent target", func(t *testing.T) {
		sol := newStateRuleSolution(&state.Config{
			Load: &state.LoadConfig{Provider: "file"},
			Save: []state.SaveTarget{{Extends: state.ExtendsLoad, Format: state.FormatIntent, Checkpoint: true}},
		})
		result := Solution(sol, "test.yaml", newStateRegistry(t))

		findings := filterFindingsByRule(result, "invalid-state-save-checkpoint")
		require.Len(t, findings, 1)
		assert.Equal(t, SeverityError, findings[0].Severity)
		assert.Contains(t, findings[0].Location, "state.save[0].checkpoint")
	})

	t.Run("checkpoint on full target", func(t *testing.T) {
		sol := newStateRuleSolution(&state.Config{
			Load: &state.LoadConfig{Provider: "file"},
			Save: []state.SaveTarget{{Extends: state.ExtendsLoad, Checkpoint: true}},
		})
		result := Solution(sol, "test.yaml", newStateRegistry(t))
		assert.Empty(t, filterFindingsByRule(result, "invalid-state-save-checkpoint"))
	})
}

func TestLintState_RequiresLoad(t *testing.T) {
	// A save-only config with an immutable resolver never reads state back.
	firing := newStateRuleSolution(&state.Config{
		Save: []state.SaveTarget{{Provider: "file", Format: state.FormatFull, Inputs: map[string]*spec.ValueRef{"path": {Literal: "state.json"}}}},
	})
	firing.Spec.Resolvers["cluster_id"] = &resolver.Resolver{
		Type:      "string",
		Immutable: true,
		Resolve:   &resolver.ResolvePhase{With: []resolver.ProviderSource{{Provider: "static"}}},
	}

	result := Solution(firing, "test.yaml", newStateRegistry(t))
	findings := filterFindingsByRule(result, "state-requires-load")
	require.Len(t, findings, 1)
	assert.Equal(t, SeverityWarning, findings[0].Severity)
	assert.Contains(t, findings[0].Message, "immutable resolvers")
	// A full-format save target exists, so the sibling rule must not also fire.
	assert.Empty(t, filterFindingsByRule(result, "state-requires-full-save"))

	// Adding a load block resolves the warning.
	nonFiring := newStateRuleSolution(&state.Config{
		Load: &state.LoadConfig{Provider: "file", Inputs: map[string]*spec.ValueRef{"path": {Literal: "state.json"}}},
		Save: []state.SaveTarget{{Extends: state.ExtendsLoad}},
	})
	nonFiring.Spec.Resolvers["cluster_id"] = &resolver.Resolver{
		Type:      "string",
		Immutable: true,
		Resolve:   &resolver.ResolvePhase{With: []resolver.ProviderSource{{Provider: "static"}}},
	}

	result = Solution(nonFiring, "test.yaml", newStateRegistry(t))
	assert.Empty(t, filterFindingsByRule(result, "state-requires-load"))
}

func TestLintState_RequiresFullSave(t *testing.T) {
	// An intent-only config with an immutable resolver never persists the lock.
	firing := newStateRuleSolution(&state.Config{
		Load: &state.LoadConfig{Provider: "file", Inputs: map[string]*spec.ValueRef{"path": {Literal: "state.json"}}},
		Save: []state.SaveTarget{{Provider: "file", Format: state.FormatIntent, Inputs: map[string]*spec.ValueRef{"path": {Literal: "intent.json"}}}},
	})
	firing.Spec.Resolvers["cluster_id"] = &resolver.Resolver{
		Type:      "string",
		Immutable: true,
		Resolve:   &resolver.ResolvePhase{With: []resolver.ProviderSource{{Provider: "static"}}},
	}

	result := Solution(firing, "test.yaml", newStateRegistry(t))
	findings := filterFindingsByRule(result, "state-requires-full-save")
	require.Len(t, findings, 1)
	assert.Equal(t, SeverityWarning, findings[0].Severity)
	// A load block exists, so the sibling rule must not also fire.
	assert.Empty(t, filterFindingsByRule(result, "state-requires-load"))

	// Adding a full-format target (extends: load defaults to full) resolves it.
	nonFiring := newStateRuleSolution(&state.Config{
		Load: &state.LoadConfig{Provider: "file", Inputs: map[string]*spec.ValueRef{"path": {Literal: "state.json"}}},
		Save: []state.SaveTarget{
			{Extends: state.ExtendsLoad},
			{Provider: "file", Format: state.FormatIntent, Inputs: map[string]*spec.ValueRef{"path": {Literal: "intent.json"}}},
		},
	})
	nonFiring.Spec.Resolvers["cluster_id"] = &resolver.Resolver{
		Type:      "string",
		Immutable: true,
		Resolve:   &resolver.ResolvePhase{With: []resolver.ProviderSource{{Provider: "static"}}},
	}

	result = Solution(nonFiring, "test.yaml", newStateRegistry(t))
	assert.Empty(t, filterFindingsByRule(result, "state-requires-full-save"))
}

func TestLintState_ImmutableWithoutCheckpoint(t *testing.T) {
	newImmutableSolution := func(st *state.Config) *solution.Solution {
		sol := newStateRuleSolution(st)
		sol.Spec.Resolvers["cluster_id"] = &resolver.Resolver{
			Type:      "string",
			Immutable: true,
			Resolve:   &resolver.ResolvePhase{With: []resolver.ProviderSource{{Provider: "static"}}},
		}
		sol.Spec.Workflow = &action.Workflow{
			Actions: map[string]*action.Action{
				"run": {Name: "run", Provider: "static"},
			},
		}
		return sol
	}

	t.Run("immutable with actions and no checkpoint", func(t *testing.T) {
		sol := newImmutableSolution(&state.Config{
			Load: &state.LoadConfig{Provider: "file", Inputs: map[string]*spec.ValueRef{"path": {Literal: "state.json"}}},
			Save: []state.SaveTarget{{Extends: state.ExtendsLoad}},
		})
		result := Solution(sol, "test.yaml", newStateRegistry(t))

		findings := filterFindingsByRule(result, "immutable-without-checkpoint")
		require.Len(t, findings, 1)
		assert.Equal(t, SeverityInfo, findings[0].Severity)
		assert.Contains(t, findings[0].Message, "saved only after every workflow action succeeds")
	})

	t.Run("checkpoint set", func(t *testing.T) {
		sol := newImmutableSolution(&state.Config{
			Load: &state.LoadConfig{Provider: "file", Inputs: map[string]*spec.ValueRef{"path": {Literal: "state.json"}}},
			Save: []state.SaveTarget{{Extends: state.ExtendsLoad, Checkpoint: true}},
		})
		result := Solution(sol, "test.yaml", newStateRegistry(t))
		assert.Empty(t, filterFindingsByRule(result, "immutable-without-checkpoint"))
	})

	t.Run("no workflow actions", func(t *testing.T) {
		sol := newImmutableSolution(&state.Config{
			Load: &state.LoadConfig{Provider: "file", Inputs: map[string]*spec.ValueRef{"path": {Literal: "state.json"}}},
			Save: []state.SaveTarget{{Extends: state.ExtendsLoad}},
		})
		sol.Spec.Workflow = nil // no actions: nothing can fail mid-run
		result := Solution(sol, "test.yaml", newStateRegistry(t))
		assert.Empty(t, filterFindingsByRule(result, "immutable-without-checkpoint"))
	})

	t.Run("an invalid checkpoint on an intent target does not count", func(t *testing.T) {
		sol := newImmutableSolution(&state.Config{
			Load: &state.LoadConfig{Provider: "file", Inputs: map[string]*spec.ValueRef{"path": {Literal: "state.json"}}},
			Save: []state.SaveTarget{
				{Extends: state.ExtendsLoad},
				{Provider: "file", Format: state.FormatIntent, Checkpoint: true, Inputs: map[string]*spec.ValueRef{"path": {Literal: "intent.json"}}},
			},
		})
		result := Solution(sol, "test.yaml", newStateRegistry(t))
		assert.Len(t, filterFindingsByRule(result, "invalid-state-save-checkpoint"), 1)
		assert.Len(t, filterFindingsByRule(result, "immutable-without-checkpoint"), 1,
			"an intent checkpoint locks nothing, so the full target still lacks one")
	})
}

// TestLintState_UnknownFormatReportedOnce verifies that a save target with an
// unrecognized format is reported once, not again by every format-dependent
// check (checkpoint, parameter narrowing) that would otherwise quote it.
func TestLintState_UnknownFormatReportedOnce(t *testing.T) {
	sol := newStateRuleSolution(&state.Config{
		Load: &state.LoadConfig{Provider: "file", Inputs: map[string]*spec.ValueRef{"path": {Literal: "state.json"}}},
		Save: []state.SaveTarget{{
			Extends:    state.ExtendsLoad,
			Format:     "bogus",
			Checkpoint: true,
			Parameters: &state.ParameterProjection{Include: []string{"env"}},
		}},
	})
	result := Solution(sol, "test.yaml", newStateRegistry(t))

	assert.Len(t, filterFindingsByRule(result, "invalid-state-format"), 1)
	assert.Empty(t, filterFindingsByRule(result, "invalid-state-save-checkpoint"))
	assert.Empty(t, filterFindingsByRule(result, "invalid-state-parameter-narrowing"))
}

func TestLintResolveForEach(t *testing.T) {
	prov := newFakeProvider("http", map[string]*jsonschema.Schema{
		"url": {Type: "string"},
	})
	reg := provider.NewRegistry()
	_ = reg.Register(prov)

	newResolveForEach := func(withIn bool) *resolver.ForEachClause {
		fe := &resolver.ForEachClause{Item: "item"}
		if withIn {
			expr := celexp.Expression("_.items")
			fe.In = &spec.ValueRef{Expr: &expr}
		}
		return fe
	}
	urlsResolver := "urls"

	tests := []struct {
		name         string
		sol          *solution.Solution
		wantFindings int
	}{
		{
			name: "resolve forEach with in is valid (no finding)",
			sol: &solution.Solution{Spec: solution.Spec{Resolvers: map[string]*resolver.Resolver{
				"testResolver": {Type: "array", Resolve: &resolver.ResolvePhase{With: []resolver.ProviderSource{{
					Provider: "http",
					Inputs:   map[string]*spec.ValueRef{"url": {Literal: "https://example.com"}},
					ForEach:  newResolveForEach(true),
				}}}},
			}}},
			wantFindings: 0,
		},
		{
			name: "resolve forEach missing in is an error",
			sol: &solution.Solution{Spec: solution.Spec{Resolvers: map[string]*resolver.Resolver{
				"testResolver": {Type: "array", Resolve: &resolver.ResolvePhase{With: []resolver.ProviderSource{{
					Provider: "http",
					Inputs:   map[string]*spec.ValueRef{"url": {Literal: "https://example.com"}},
					ForEach:  newResolveForEach(false),
				}}}},
			}}},
			wantFindings: 1,
		},
		{
			name: "transform forEach without in is fine (defaults to __self)",
			sol: &solution.Solution{Spec: solution.Spec{Resolvers: map[string]*resolver.Resolver{
				"testResolver": {Type: "array", Transform: &resolver.TransformPhase{With: []resolver.ProviderTransform{{
					Provider: "http",
					Inputs:   map[string]*spec.ValueRef{"url": {Literal: "https://example.com"}},
					ForEach:  &resolver.ForEachClause{Item: "item"},
				}}}},
			}}},
			wantFindings: 0,
		},
		{
			name: "resolve forEach with rslvr in is valid (no finding)",
			sol: &solution.Solution{Spec: solution.Spec{Resolvers: map[string]*resolver.Resolver{
				"testResolver": {Type: "array", Resolve: &resolver.ResolvePhase{With: []resolver.ProviderSource{{
					Provider: "http",
					Inputs:   map[string]*spec.ValueRef{"url": {Literal: "https://example.com"}},
					ForEach:  &resolver.ForEachClause{Item: "item", In: &spec.ValueRef{Resolver: &urlsResolver}},
				}}}},
			}}},
			wantFindings: 0,
		},
		{
			name: "only the resolve step missing in is flagged (mixed steps)",
			sol: &solution.Solution{Spec: solution.Spec{Resolvers: map[string]*resolver.Resolver{
				"testResolver": {Type: "array", Resolve: &resolver.ResolvePhase{With: []resolver.ProviderSource{
					{
						Provider: "http",
						Inputs:   map[string]*spec.ValueRef{"url": {Literal: "https://example.com"}},
						ForEach:  newResolveForEach(true), // has in -> ok
					},
					{
						Provider: "http",
						Inputs:   map[string]*spec.ValueRef{"url": {Literal: "https://example.com"}},
						ForEach:  newResolveForEach(false), // missing in -> flagged
					},
				}}},
			}}},
			wantFindings: 1,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := Solution(tt.sol, "test.yaml", reg)
			findings := filterFindingsByRule(result, "resolve-foreach-missing-in")
			require.Len(t, findings, tt.wantFindings)
			if tt.wantFindings > 0 {
				assert.Contains(t, findings[0].Message, "requires 'in'")
				assert.Equal(t, SeverityError, findings[0].Severity)
			}
		})
	}
}

func TestLintRedundantDependsOn(t *testing.T) {
	celProv := newFakeProvider("cel", map[string]*jsonschema.Schema{
		"expression": {Type: "string"},
	})
	staticProv := newFakeProvider("static", map[string]*jsonschema.Schema{
		"value": {Type: "string"},
	})
	reg := provider.NewRegistry()
	require.NoError(t, reg.Register(celProv))
	require.NoError(t, reg.Register(staticProv))

	tests := []struct {
		name          string
		resolvers     map[string]*resolver.Resolver
		expectFinding bool
		msgContains   string
	}{
		{
			name: "all dependsOn entries are redundant (inferred from expr)",
			resolvers: map[string]*resolver.Resolver{
				"registry":  {Type: "string", Resolve: &resolver.ResolvePhase{With: []resolver.ProviderSource{{Provider: "static", Inputs: map[string]*spec.ValueRef{"value": {Literal: "docker.io"}}}}}},
				"namespace": {Type: "string", Resolve: &resolver.ResolvePhase{With: []resolver.ProviderSource{{Provider: "static", Inputs: map[string]*spec.ValueRef{"value": {Literal: "myns"}}}}}},
				"imageRef": {
					Type:      "string",
					DependsOn: []string{"registry", "namespace"},
					Resolve: &resolver.ResolvePhase{
						With: []resolver.ProviderSource{{
							Provider: "cel",
							Inputs:   map[string]*spec.ValueRef{"expression": {Expr: exprPtr("_.registry + '/' + _.namespace")}},
						}},
					},
				},
			},
			expectFinding: true,
			msgContains:   "all listed dependencies are already inferred",
		},
		{
			name: "partial redundancy (some dependsOn are not inferred)",
			resolvers: map[string]*resolver.Resolver{
				"registry":  {Type: "string", Resolve: &resolver.ResolvePhase{With: []resolver.ProviderSource{{Provider: "static", Inputs: map[string]*spec.ValueRef{"value": {Literal: "docker.io"}}}}}},
				"namespace": {Type: "string", Resolve: &resolver.ResolvePhase{With: []resolver.ProviderSource{{Provider: "static", Inputs: map[string]*spec.ValueRef{"value": {Literal: "myns"}}}}}},
				"setup":     {Type: "string", Resolve: &resolver.ResolvePhase{With: []resolver.ProviderSource{{Provider: "static", Inputs: map[string]*spec.ValueRef{"value": {Literal: "done"}}}}}},
				"imageRef": {
					Type:      "string",
					DependsOn: []string{"registry", "setup"},
					Resolve: &resolver.ResolvePhase{
						With: []resolver.ProviderSource{{
							Provider: "cel",
							Inputs:   map[string]*spec.ValueRef{"expression": {Expr: exprPtr("_.registry + '/image'")}},
						}},
					},
				},
			},
			expectFinding: true,
			msgContains:   "redundant entries",
		},
		{
			name: "no redundancy (dependsOn not inferred)",
			resolvers: map[string]*resolver.Resolver{
				"setup": {Type: "string", Resolve: &resolver.ResolvePhase{With: []resolver.ProviderSource{{Provider: "static", Inputs: map[string]*spec.ValueRef{"value": {Literal: "done"}}}}}},
				"imageRef": {
					Type:      "string",
					DependsOn: []string{"setup"},
					Resolve: &resolver.ResolvePhase{
						With: []resolver.ProviderSource{{
							Provider: "static",
							Inputs:   map[string]*spec.ValueRef{"value": {Literal: "myimage"}},
						}},
					},
				},
			},
			expectFinding: false,
		},
		{
			name: "no dependsOn field at all",
			resolvers: map[string]*resolver.Resolver{
				"registry": {Type: "string", Resolve: &resolver.ResolvePhase{With: []resolver.ProviderSource{{Provider: "static", Inputs: map[string]*spec.ValueRef{"value": {Literal: "docker.io"}}}}}},
				"imageRef": {
					Type: "string",
					Resolve: &resolver.ResolvePhase{
						With: []resolver.ProviderSource{{
							Provider: "cel",
							Inputs:   map[string]*spec.ValueRef{"expression": {Expr: exprPtr("_.registry + '/image'")}},
						}},
					},
				},
			},
			expectFinding: false,
		},
		{
			name: "dependsOn inferred from rslvr reference",
			resolvers: map[string]*resolver.Resolver{
				"env": {Type: "string", Resolve: &resolver.ResolvePhase{With: []resolver.ProviderSource{{Provider: "static", Inputs: map[string]*spec.ValueRef{"value": {Literal: "prod"}}}}}},
				"config": {
					Type:      "string",
					DependsOn: []string{"env"},
					Resolve: &resolver.ResolvePhase{
						With: []resolver.ProviderSource{{
							Provider: "static",
							Inputs:   map[string]*spec.ValueRef{"value": {Resolver: strPtr("env")}},
						}},
					},
				},
			},
			expectFinding: true,
			msgContains:   "all listed dependencies are already inferred",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sol := &solution.Solution{
				Spec: solution.Spec{
					Resolvers: tt.resolvers,
				},
			}

			result := Solution(sol, "test.yaml", reg)

			findings := filterFindingsByRule(result, "redundant-depends-on")
			if tt.expectFinding {
				require.NotEmpty(t, findings, "expected redundant-depends-on finding")
				assert.Contains(t, findings[0].Message, tt.msgContains)
				assert.Equal(t, SeverityInfo, findings[0].Severity)
			} else {
				assert.Empty(t, findings, "expected no redundant-depends-on finding")
			}
		})
	}
}

func strPtr(s string) *string {
	return &s
}

func TestLintImmutableResolvers_NoStateBlock(t *testing.T) {
	sol := &solution.Solution{
		APIVersion: "scafctl.io/v1",
		Kind:       "Solution",
		Metadata:   solution.Metadata{Name: "test"},
		Spec: solution.Spec{
			Resolvers: map[string]*resolver.Resolver{
				"cluster_id": {
					Type:      "string",
					Immutable: true,
					Resolve: &resolver.ResolvePhase{
						With: []resolver.ProviderSource{
							{Provider: "exec"},
						},
					},
				},
			},
		},
		// No State block
	}
	reg := provider.NewRegistry()
	_ = reg.Register(newFakeProvider("exec", nil))

	result := Solution(sol, "test.yaml", reg)
	findings := filterFindingsByRule(result, "immutable-requires-state")
	require.Len(t, findings, 1)
	assert.Contains(t, findings[0].Message, "cluster_id")
	assert.Contains(t, findings[0].Message, "no state block")
	assert.Equal(t, SeverityError, findings[0].Severity)
}

func TestLintImmutableResolvers_WithStateBlock(t *testing.T) {
	sol := &solution.Solution{
		APIVersion: "scafctl.io/v1",
		Kind:       "Solution",
		Metadata:   solution.Metadata{Name: "test"},
		Spec: solution.Spec{
			Resolvers: map[string]*resolver.Resolver{
				"cluster_id": {
					Type:      "string",
					Immutable: true,
					Resolve: &resolver.ResolvePhase{
						With: []resolver.ProviderSource{
							{Provider: "parameter"},
							{Provider: "exec"},
						},
					},
				},
			},
		},
		State: &state.Config{
			Enabled: &spec.ValueRef{Literal: true},
			Load: &state.LoadConfig{
				Provider: "file",
				Inputs:   map[string]*spec.ValueRef{"path": {Literal: "state.json"}},
			},
			Save: []state.SaveTarget{{Extends: state.ExtendsLoad}},
		},
	}
	reg := provider.NewRegistry()
	_ = reg.Register(newFakeProvider("exec", nil))
	_ = reg.Register(newFakeProvider("parameter", nil))
	_ = reg.Register(newStateProvider("file", provider.CapabilityState))

	result := Solution(sol, "test.yaml", reg)
	findings := filterFindingsByRule(result, "immutable-requires-state")
	assert.Empty(t, findings)
}

func TestLintImmutableResolvers_NotImmutable(t *testing.T) {
	sol := &solution.Solution{
		APIVersion: "scafctl.io/v1",
		Kind:       "Solution",
		Metadata:   solution.Metadata{Name: "test"},
		Spec: solution.Spec{
			Resolvers: map[string]*resolver.Resolver{
				"cluster_id": {
					Type:      "string",
					Immutable: false,
					Resolve: &resolver.ResolvePhase{
						With: []resolver.ProviderSource{
							{Provider: "exec"},
						},
					},
				},
			},
		},
		// No State block, but resolver is not immutable so no finding expected
	}
	reg := provider.NewRegistry()
	_ = reg.Register(newFakeProvider("exec", nil))

	result := Solution(sol, "test.yaml", reg)
	findings := filterFindingsByRule(result, "immutable-requires-state")
	assert.Empty(t, findings)
}

func newHTTPFakeProvider() *fakeProvider {
	return &fakeProvider{
		desc: &provider.Descriptor{
			Name:       "http",
			APIVersion: "v1",
			Version:    semver.MustParse("1.0.0"),
			Schema: &jsonschema.Schema{
				Type:       "object",
				Properties: map[string]*jsonschema.Schema{},
			},
			OutputSchemas: map[provider.Capability]*jsonschema.Schema{
				provider.CapabilityFrom: {
					Type: "object",
					Properties: map[string]*jsonschema.Schema{
						"statusCode": {Type: "integer"},
						"body":       {Type: "string"},
						"headers":    {Type: "object"},
					},
				},
			},
			Description:  "HTTP provider",
			Capabilities: []provider.Capability{provider.CapabilityFrom},
		},
	}
}

func TestLintTransformShapeMismatch(t *testing.T) {
	bodyExpr := celexp.Expression("__self.body.items")
	guardExpr := celexp.Expression("type(__self) == map_type && has(__self.body)")
	credExpr := celexp.Expression("has(_.credentials)")
	statusExpr := celexp.Expression("__self.statusCode == 200")
	tmplContent := gotmpl.GoTemplatingContent("{{ .__self.body }}")
	safeExpr := celexp.Expression("size(__self) > 0")

	tests := []struct {
		name        string
		resolver    *resolver.Resolver
		expectRule  bool
		description string
	}{
		{
			name: "flagged: http + static, transform accesses __self.body without guard",
			resolver: &resolver.Resolver{
				Resolve: &resolver.ResolvePhase{
					With: []resolver.ProviderSource{
						{Provider: "http", When: &resolver.Condition{Expr: &credExpr}},
						{Provider: "static", Inputs: map[string]*spec.ValueRef{"value": {Literal: []any{}}}},
					},
				},
				Transform: &resolver.TransformPhase{
					With: []resolver.ProviderTransform{
						{Provider: "cel", Inputs: map[string]*spec.ValueRef{"expression": {Expr: &bodyExpr}}},
					},
				},
			},
			expectRule: true,
		},
		{
			name: "flagged: http + static, transform accesses __self.statusCode",
			resolver: &resolver.Resolver{
				Resolve: &resolver.ResolvePhase{
					With: []resolver.ProviderSource{
						{Provider: "http"},
						{Provider: "static", Inputs: map[string]*spec.ValueRef{"value": {Literal: ""}}},
					},
				},
				Transform: &resolver.TransformPhase{
					With: []resolver.ProviderTransform{
						{Provider: "cel", Inputs: map[string]*spec.ValueRef{"expression": {Expr: &statusExpr}}},
					},
				},
			},
			expectRule: true,
		},
		{
			name: "flagged: http + static, go template accesses __self.body",
			resolver: &resolver.Resolver{
				Resolve: &resolver.ResolvePhase{
					With: []resolver.ProviderSource{
						{Provider: "http"},
						{Provider: "static", Inputs: map[string]*spec.ValueRef{"value": {Literal: ""}}},
					},
				},
				Transform: &resolver.TransformPhase{
					With: []resolver.ProviderTransform{
						{Provider: "go-template", Inputs: map[string]*spec.ValueRef{"template": {Tmpl: &tmplContent}}},
					},
				},
			},
			expectRule: true,
		},
		{
			name: "flagged: http + static, transform accesses __self.body via literal string",
			resolver: &resolver.Resolver{
				Resolve: &resolver.ResolvePhase{
					With: []resolver.ProviderSource{
						{Provider: "http", When: &resolver.Condition{Expr: &credExpr}},
						{Provider: "static", Inputs: map[string]*spec.ValueRef{"value": {Literal: []any{}}}},
					},
				},
				Transform: &resolver.TransformPhase{
					With: []resolver.ProviderTransform{
						{Provider: "cel", Inputs: map[string]*spec.ValueRef{"expression": {Literal: "__self.body"}}},
					},
				},
			},
			expectRule: true,
		},
		{
			name: "not flagged: static fallback is a map with same shape",
			resolver: &resolver.Resolver{
				Resolve: &resolver.ResolvePhase{
					With: []resolver.ProviderSource{
						{Provider: "http", When: &resolver.Condition{Expr: &credExpr}},
						{Provider: "static", Inputs: map[string]*spec.ValueRef{"value": {Literal: map[string]any{"body": "", "statusCode": 0}}}},
					},
				},
				Transform: &resolver.TransformPhase{
					With: []resolver.ProviderTransform{
						{Provider: "cel", Inputs: map[string]*spec.ValueRef{"expression": {Expr: &bodyExpr}}},
					},
				},
			},
			expectRule: false,
		},
		{
			name: "not flagged: transform has a when guard",
			resolver: &resolver.Resolver{
				Resolve: &resolver.ResolvePhase{
					With: []resolver.ProviderSource{
						{Provider: "http", When: &resolver.Condition{Expr: &credExpr}},
						{Provider: "static", Inputs: map[string]*spec.ValueRef{"value": {Literal: []any{}}}},
					},
				},
				Transform: &resolver.TransformPhase{
					With: []resolver.ProviderTransform{
						{
							Provider: "cel",
							When:     &resolver.Condition{Expr: &guardExpr},
							Inputs:   map[string]*spec.ValueRef{"expression": {Expr: &bodyExpr}},
						},
					},
				},
			},
			expectRule: false,
		},
		{
			name: "not flagged: single resolve source",
			resolver: &resolver.Resolver{
				Resolve: &resolver.ResolvePhase{
					With: []resolver.ProviderSource{
						{Provider: "http"},
					},
				},
				Transform: &resolver.TransformPhase{
					With: []resolver.ProviderTransform{
						{Provider: "cel", Inputs: map[string]*spec.ValueRef{"expression": {Expr: &bodyExpr}}},
					},
				},
			},
			expectRule: false,
		},
		{
			name: "not flagged: both sources are same provider type",
			resolver: &resolver.Resolver{
				Resolve: &resolver.ResolvePhase{
					With: []resolver.ProviderSource{
						{Provider: "http", When: &resolver.Condition{Expr: &credExpr}},
						{Provider: "http"},
					},
				},
				Transform: &resolver.TransformPhase{
					With: []resolver.ProviderTransform{
						{Provider: "cel", Inputs: map[string]*spec.ValueRef{"expression": {Expr: &bodyExpr}}},
					},
				},
			},
			expectRule: false,
		},
		{
			name: "not flagged: phase-level when guard makes shape access valid",
			resolver: &resolver.Resolver{
				Resolve: &resolver.ResolvePhase{
					With: []resolver.ProviderSource{
						{Provider: "http", When: &resolver.Condition{Expr: &credExpr}},
						{Provider: "static", Inputs: map[string]*spec.ValueRef{"value": {Literal: []any{}}}},
					},
				},
				Transform: &resolver.TransformPhase{
					When: &resolver.Condition{Expr: &guardExpr},
					With: []resolver.ProviderTransform{
						{Provider: "cel", Inputs: map[string]*spec.ValueRef{"expression": {Expr: &bodyExpr}}},
					},
				},
			},
			expectRule: false,
		},
		{
			name: "not flagged: transform does not access structured fields",
			resolver: &resolver.Resolver{
				Resolve: &resolver.ResolvePhase{
					With: []resolver.ProviderSource{
						{Provider: "http"},
						{Provider: "static", Inputs: map[string]*spec.ValueRef{"value": {Literal: ""}}},
					},
				},
				Transform: &resolver.TransformPhase{
					With: []resolver.ProviderTransform{
						{Provider: "cel", Inputs: map[string]*spec.ValueRef{"expression": {Expr: &safeExpr}}},
					},
				},
			},
			expectRule: false,
		},
		{
			name: "not flagged: no transform phase",
			resolver: &resolver.Resolver{
				Resolve: &resolver.ResolvePhase{
					With: []resolver.ProviderSource{
						{Provider: "http"},
						{Provider: "static", Inputs: map[string]*spec.ValueRef{"value": {Literal: ""}}},
					},
				},
			},
			expectRule: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sol := &solution.Solution{
				APIVersion: "scafctl.io/v1",
				Kind:       "Solution",
				Metadata:   solution.Metadata{Name: "test"},
				Spec: solution.Spec{
					Resolvers: map[string]*resolver.Resolver{
						"api_data": tt.resolver,
					},
				},
			}

			reg := provider.NewRegistry()
			require.NoError(t, reg.Register(newHTTPFakeProvider()))
			require.NoError(t, reg.Register(newFakeProvider("static", map[string]*jsonschema.Schema{"value": {Type: "string"}})))
			require.NoError(t, reg.Register(newFakeProvider("cel", map[string]*jsonschema.Schema{"expression": {Type: "string"}})))
			require.NoError(t, reg.Register(newFakeProvider("go-template", map[string]*jsonschema.Schema{"template": {Type: "string"}})))

			result := Solution(sol, "test.yaml", reg)
			findings := filterFindingsByRule(result, "transform-shape-mismatch")

			if tt.expectRule {
				assert.NotEmpty(t, findings, "expected transform-shape-mismatch finding")
				assert.Equal(t, SeverityWarning, findings[0].Severity)
			} else {
				assert.Empty(t, findings, "expected no transform-shape-mismatch finding")
			}
		})
	}
}

func TestLintAction_FingerprintWithoutSources(t *testing.T) {
	t.Parallel()
	reg := provider.NewRegistry()

	tests := []struct {
		name       string
		action     *action.Action
		expectRule bool
	}{
		{
			name: "fingerprint with sources",
			action: &action.Action{
				Name:     "build",
				Provider: "test",
				Sources:  []string{"*.go"},
				Fingerprint: &action.FingerprintConfig{
					Scope: action.FingerprintScopeFiles,
				},
			},
			expectRule: false,
		},
		{
			name: "fingerprint without sources",
			action: &action.Action{
				Name:     "deploy",
				Provider: "test",
				Fingerprint: &action.FingerprintConfig{
					Scope: action.FingerprintScopeFiles,
				},
			},
			expectRule: true,
		},
		{
			name: "no fingerprint no sources",
			action: &action.Action{
				Name:     "deploy",
				Provider: "test",
			},
			expectRule: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			sol := &solution.Solution{
				Spec: solution.Spec{
					Workflow: &action.Workflow{
						Actions: map[string]*action.Action{
							tt.action.Name: tt.action,
						},
					},
				},
			}
			result := Solution(sol, "test.yaml", reg)
			findings := filterFindingsByRule(result, "fingerprint-without-sources")
			if tt.expectRule {
				require.NotEmpty(t, findings)
				assert.Equal(t, SeverityWarning, findings[0].Severity)
			} else {
				assert.Empty(t, findings)
			}
		})
	}
}

func TestLintAction_InvalidFingerprintScope(t *testing.T) {
	t.Parallel()
	reg := provider.NewRegistry()

	tests := []struct {
		name       string
		scope      action.FingerprintScope
		expectRule bool
	}{
		{"valid scope all", action.FingerprintScopeAll, false},
		{"valid scope files", action.FingerprintScopeFiles, false},
		{"valid scope empty", "", false},
		{"invalid scope", action.FingerprintScope("none"), true},
		{"invalid scope typo", action.FingerprintScope("file"), true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			sol := &solution.Solution{
				Spec: solution.Spec{
					Workflow: &action.Workflow{
						Actions: map[string]*action.Action{
							"build": {
								Name:     "build",
								Provider: "test",
								Sources:  []string{"*.go"},
								Fingerprint: &action.FingerprintConfig{
									Scope: tt.scope,
								},
							},
						},
					},
				},
			}
			result := Solution(sol, "test.yaml", reg)
			findings := filterFindingsByRule(result, "invalid-fingerprint-scope")
			if tt.expectRule {
				require.NotEmpty(t, findings)
				assert.Equal(t, SeverityError, findings[0].Severity)
				assert.Contains(t, findings[0].Message, string(tt.scope))
			} else {
				assert.Empty(t, findings)
			}
		})
	}
}

func buildComposedSolutionForLintTest(t *testing.T, primaryYAML string, parts map[string]string) (*solution.Solution, string) {
	t.Helper()
	dir := t.TempDir()
	solPath := filepath.Join(dir, "solution.yaml")
	require.NoError(t, os.WriteFile(solPath, []byte(primaryYAML), 0o600))

	for rel, content := range parts {
		partPath := filepath.Join(dir, rel)
		require.NoError(t, os.MkdirAll(filepath.Dir(partPath), 0o700))
		require.NoError(t, os.WriteFile(partPath, []byte(content), 0o600))
	}

	sol := &solution.Solution{}
	sol.SetPath(solPath)
	require.NoError(t, sol.LoadFromBytesLenient([]byte(primaryYAML)))

	composed, err := bundler.Compose(sol, dir)
	require.NoError(t, err)
	composed.SetPath(solPath)
	return composed, solPath
}

func TestLintSolution_ComposedFragmentSchemaValidation(t *testing.T) {
	t.Parallel()

	primary := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: frag-repro
  version: 1.0.0
compose:
  - tests/svc.yaml
spec:
  resolvers:
    hello:
      description: Greeting resolver
      resolve:
        with:
          - provider: static
            inputs:
              value: world
`

	t.Run("single service invalid pattern resolves exact array element line", func(t *testing.T) {
		t.Parallel()
		svcYAML := "spec:\n" + // 1
			"  testing:\n" + // 2
			"    config:\n" + // 3
			"      services:\n" + // 4
			"        - name: mocksvc\n" + // 5
			"          type: bogus\n" // 6

		sol, solPath := buildComposedSolutionForLintTest(t, primary, map[string]string{
			"tests/svc.yaml": svcYAML,
		})
		reg := provider.NewRegistry()
		_ = reg.Register(newFakeProvider("static", map[string]*jsonschema.Schema{"value": {Type: "string"}}))

		res := Solution(sol, solPath, reg)
		violations := filterFindingsByRule(res, "schema-violation")
		require.Len(t, violations, 1)
		assert.Equal(t, 1, res.ErrorCount)
		assert.Equal(t, "spec.testing.config.services.type", violations[0].Location)
		assert.Equal(t, filepath.Join(filepath.Dir(solPath), "tests/svc.yaml"), violations[0].SourceFile)
		assert.Equal(t, 6, violations[0].Line)
		assert.Equal(t, 11, violations[0].Column)
	})

	t.Run("multiple array elements fall back to longest prefix", func(t *testing.T) {
		t.Parallel()
		svcYAML := "spec:\n" + // 1
			"  testing:\n" + // 2
			"    config:\n" + // 3
			"      services:\n" + // 4
			"        - name: ok-svc\n" + // 5
			"          type: http\n" + // 6
			"        - name: bad-svc\n" + // 7
			"          type: bogus\n" // 8

		sol, solPath := buildComposedSolutionForLintTest(t, primary, map[string]string{
			"tests/svc.yaml": svcYAML,
		})
		reg := provider.NewRegistry()
		_ = reg.Register(newFakeProvider("static", map[string]*jsonschema.Schema{"value": {Type: "string"}}))

		res := Solution(sol, solPath, reg)
		violations := filterFindingsByRule(res, "schema-violation")
		require.Len(t, violations, 1)
		assert.Equal(t, filepath.Join(filepath.Dir(solPath), "tests/svc.yaml"), violations[0].SourceFile)
		assert.Equal(t, 4, violations[0].Line, "ambiguous unindexed array match must fall back to longest prefix")
	})

	t.Run("comment-only composed fragment is valid", func(t *testing.T) {
		t.Parallel()
		sol, solPath := buildComposedSolutionForLintTest(t, primary, map[string]string{
			"tests/svc.yaml": "# placeholder compose file\n",
		})
		reg := provider.NewRegistry()
		_ = reg.Register(newFakeProvider("static", map[string]*jsonschema.Schema{"value": {Type: "string"}}))

		res := Solution(sol, solPath, reg)
		assert.Empty(t, filterFindingsByRule(res, "schema-violation"))
		assert.Equal(t, 0, res.ErrorCount)
	})

	t.Run("disallowed root section in fragment reports exact key position", func(t *testing.T) {
		t.Parallel()
		badPart := "metadata:\n  name: wrong-place\nspec:\n  resolvers: {}\n"
		sol, solPath := buildComposedSolutionForLintTest(t, primary, map[string]string{
			"tests/svc.yaml": badPart,
		})
		reg := provider.NewRegistry()
		_ = reg.Register(newFakeProvider("static", map[string]*jsonschema.Schema{"value": {Type: "string"}}))

		res := Solution(sol, solPath, reg)
		violations := filterFindingsByRule(res, "schema-violation")
		require.Len(t, violations, 1)
		assert.Equal(t, "(root)", violations[0].Location)
		assert.Equal(t, filepath.Join(filepath.Dir(solPath), "tests/svc.yaml"), violations[0].SourceFile)
		assert.Equal(t, 1, violations[0].Line)
	})

	t.Run("suppression directives are scoped per file SourceMap", func(t *testing.T) {
		t.Parallel()
		suppressedPart := "spec:\n" + // 1
			"  testing:\n" + // 2
			"    config:\n" + // 3
			"      # scafctl-lint-ignore: schema-violation\n" + // 4
			"      services:\n" + // 5
			"        - name: mocksvc\n" + // 6
			"          type: bogus\n" // 7

		// Primary has its own schema violation; fragment suppresses only its own.
		primaryWithBug := primary + "unknownRootField: nope\n"
		sol, solPath := buildComposedSolutionForLintTest(t, primaryWithBug, map[string]string{
			"tests/svc.yaml": suppressedPart,
		})
		reg := provider.NewRegistry()
		_ = reg.Register(newFakeProvider("static", map[string]*jsonschema.Schema{"value": {Type: "string"}}))

		res := Solution(sol, solPath, reg)
		violations := filterFindingsByRule(res, "schema-violation")
		require.Len(t, violations, 1, "fragment violation should be suppressed while primary violation remains")
		assert.Equal(t, solPath, violations[0].SourceFile)
		assert.Empty(t, filterFindingsByRule(res, "unused-suppression"))
	})

	t.Run("disable-file in fragment does not suppress primary findings", func(t *testing.T) {
		t.Parallel()
		disablePart := "# scafctl-lint-disable-file\nspec:\n  testing:\n    config:\n      services:\n        - name: s\n          type: bogus\n"
		primaryWithBug := primary + "unknownRootField: nope\n"
		sol, solPath := buildComposedSolutionForLintTest(t, primaryWithBug, map[string]string{
			"tests/svc.yaml": disablePart,
		})
		reg := provider.NewRegistry()
		_ = reg.Register(newFakeProvider("static", map[string]*jsonschema.Schema{"value": {Type: "string"}}))

		res := Solution(sol, solPath, reg)
		violations := filterFindingsByRule(res, "schema-violation")
		require.Len(t, violations, 1, "fragment disable-file must not leak to primary solution")
		assert.Equal(t, solPath, violations[0].SourceFile)
	})

	t.Run("non-schema finding and unused suppression in composed fragment resolve fragment positions", func(t *testing.T) {
		t.Parallel()
		partWithHyphenAndUnusedIgnore := "# scafctl-lint-ignore: missing-provider\n" + // 1
			"spec:\n" + // 2
			"  resolvers:\n" + // 3
			"    child-resolver:\n" + // 4
			"      description: Composed hyphenated resolver\n" + // 5
			"      resolve:\n" + // 6
			"        with:\n" + // 7
			"          - provider: static\n" + // 8
			"            inputs:\n" + // 9
			"              value: child\n" // 10

		sol, solPath := buildComposedSolutionForLintTest(t, primary, map[string]string{
			"tests/svc.yaml": partWithHyphenAndUnusedIgnore,
		})
		reg := provider.NewRegistry()
		_ = reg.Register(newFakeProvider("static", map[string]*jsonschema.Schema{"value": {Type: "string"}}))

		res := Solution(sol, solPath, reg)
		expectedPartPath := filepath.Join(filepath.Dir(solPath), "tests/svc.yaml")

		hyphenFindings := filterFindingsByRule(res, "hyphenated-name")
		require.Len(t, hyphenFindings, 1)
		assert.Equal(t, expectedPartPath, hyphenFindings[0].SourceFile)
		assert.Equal(t, 4, hyphenFindings[0].Line)

		unusedSuppressions := filterFindingsByRule(res, "unused-suppression")
		require.Len(t, unusedSuppressions, 1)
		assert.Equal(t, expectedPartPath, unusedSuppressions[0].SourceFile)
		assert.Equal(t, 1, unusedSuppressions[0].Line)
	})

	t.Run("dynamic map-key wildcard and item-level block ignore work in fragments", func(t *testing.T) {
		t.Parallel()
		// Action violation in workflow.yaml resolves through dynamicMapContainers
		// ("spec.workflow.actions.<name>"), while a service violation in tests/svc.yaml
		// with # scafctl-lint-ignore on the list item is suppressed via resolvedPath.
		primaryTwoParts := "apiVersion: scafctl.io/v1\n" +
			"kind: Solution\n" +
			"metadata:\n" +
			"  name: frag-repro\n" +
			"  version: 1.0.0\n" +
			"compose:\n" +
			"  - workflow.yaml\n" +
			"  - tests/svc.yaml\n" +
			"spec:\n" +
			"  resolvers:\n" +
			"    hello:\n" +
			"      description: Greeting resolver\n" +
			"      resolve:\n" +
			"        with:\n" +
			"          - provider: static\n" +
			"            inputs:\n" +
			"              value: world\n"
		workflowYAML := "spec:\n" + // 1
			"  workflow:\n" + // 2
			"    actions:\n" + // 3
			"      deploy:\n" + // 4
			"        description: Deploy action\n" + // 5
			"        provider: static\n" + // 6
			"        alias: 1bad-alias\n" // 7 (violates Action.Alias pattern)
		svcYAML := "spec:\n" + // 1
			"  testing:\n" + // 2
			"    config:\n" + // 3
			"      services:\n" + // 4
			"        # scafctl-lint-ignore: schema-violation\n" + // 5
			"        - name: mocksvc\n" + // 6
			"          type: bogus\n" // 7

		sol, solPath := buildComposedSolutionForLintTest(t, primaryTwoParts, map[string]string{
			"workflow.yaml":  workflowYAML,
			"tests/svc.yaml": svcYAML,
		})
		reg := provider.NewRegistry()
		_ = reg.Register(newFakeProvider("static", map[string]*jsonschema.Schema{"value": {Type: "string"}}))

		res := Solution(sol, solPath, reg)
		violations := filterFindingsByRule(res, "schema-violation")
		require.Len(t, violations, 1, "list-item ignore should suppress service violation leaving only action alias violation")
		assert.Equal(t, "spec.workflow.actions.alias", violations[0].Location)
		assert.Equal(t, filepath.Join(filepath.Dir(solPath), "workflow.yaml"), violations[0].SourceFile)
		assert.Equal(t, 7, violations[0].Line)
		assert.Empty(t, filterFindingsByRule(res, "unused-suppression"))
	})

	t.Run("multiple unknown sibling keys split into independent findings so single-line ignore preserves siblings", func(t *testing.T) {
		t.Parallel()
		multiUnknown := "apiVersion: scafctl.io/v1 # scafctl-lint-ignore: schema-violation\n" + // 1 (suppressed)
			"kind: Solution\n" + // 2 (unsuppressed)
			"metadata:\n" + // 3 (unsuppressed)
			"  name: dup\n" + // 4
			"spec:\n" + // 5
			"  resolvers: {}\n" // 6
		primaryWithTwoUnknown := primary +
			"badA: 1 # scafctl-lint-ignore: schema-violation\n" + // suppressed on primary
			"badB: 2\n" // unsuppressed on primary

		sol, solPath := buildComposedSolutionForLintTest(t, primaryWithTwoUnknown, map[string]string{
			"tests/svc.yaml": multiUnknown,
		})
		reg := provider.NewRegistry()
		_ = reg.Register(newFakeProvider("static", map[string]*jsonschema.Schema{"value": {Type: "string"}}))

		for range 5 {
			res := Solution(sol, solPath, reg)
			violations := filterFindingsByRule(res, "schema-violation")
			require.Len(t, violations, 3, "suppressed badA and apiVersion must not hide unsuppressed badB, kind, or metadata")

			assert.Equal(t, solPath, violations[0].SourceFile)
			assert.Contains(t, violations[0].Message, `"badB"`)

			expectedPart := filepath.Join(filepath.Dir(solPath), "tests/svc.yaml")
			assert.Equal(t, expectedPart, violations[1].SourceFile)
			assert.Equal(t, 2, violations[1].Line)
			assert.Contains(t, violations[1].Message, `"kind"`)

			assert.Equal(t, expectedPart, violations[2].SourceFile)
			assert.Equal(t, 3, violations[2].Line)
			assert.Contains(t, violations[2].Message, `"metadata"`)
			assert.Empty(t, filterFindingsByRule(res, "unused-suppression"))
		}
	})

	t.Run("action named alias does not misattribute or suppress sibling invalid alias", func(t *testing.T) {
		t.Parallel()
		workflowCollisionYAML := "spec:\n" + // 1
			"  workflow:\n" + // 2
			"    actions:\n" + // 3
			"      # scafctl-lint-ignore: schema-violation\n" + // 4 (annotates valid 'alias' action, NOT 'deploy')
			"      alias:\n" + // 5
			"        description: Valid action named alias\n" + // 6
			"        provider: static\n" + // 7
			"      deploy:\n" + // 8
			"        description: Deploy action with invalid alias\n" + // 9
			"        provider: static\n" + // 10
			"        alias: 1bad-alias\n" // 11

		sol, solPath := buildComposedSolutionForLintTest(t, primary, map[string]string{
			"tests/svc.yaml": workflowCollisionYAML,
		})
		reg := provider.NewRegistry()
		_ = reg.Register(newFakeProvider("static", map[string]*jsonschema.Schema{"value": {Type: "string"}}))

		res := Solution(sol, solPath, reg)
		violations := filterFindingsByRule(res, "schema-violation")
		require.Len(t, violations, 1, "directive on valid 'alias' action must not suppress 'deploy.alias'")
		assert.Equal(t, 11, violations[0].Line)
		assert.Len(t, filterFindingsByRule(res, "unused-suppression"), 1)
	})

	t.Run("ambiguous alias across multiple actions falls back to actions map line", func(t *testing.T) {
		t.Parallel()
		workflowAmbiguousYAML := "spec:\n" + // 1
			"  workflow:\n" + // 2
			"    actions:\n" + // 3
			"      first:\n" + // 4
			"        provider: static\n" + // 5
			"        alias: validAlias\n" + // 6
			"      deploy:\n" + // 7
			"        provider: static\n" + // 8
			"        alias: 1bad-alias\n" // 9

		sol, solPath := buildComposedSolutionForLintTest(t, primary, map[string]string{
			"tests/svc.yaml": workflowAmbiguousYAML,
		})
		reg := provider.NewRegistry()
		_ = reg.Register(newFakeProvider("static", map[string]*jsonschema.Schema{"value": {Type: "string"}}))

		res := Solution(sol, solPath, reg)
		violations := filterFindingsByRule(res, "schema-violation")
		require.Len(t, violations, 1)
		assert.Equal(t, 3, violations[0].Line, "ambiguous dynamic map child must fall back to containing actions map")
	})

	t.Run("relative filePath under different cwd still matches primary suppressions via sol.GetPath", func(t *testing.T) {
		t.Parallel()
		primarySuppressed := "apiVersion: scafctl.io/v1\n" +
			"kind: Solution\n" +
			"metadata:\n" +
			"  name: cwd-test\n" +
			"  version: 1.0.0\n" +
			"compose:\n" +
			"  - tests/svc.yaml\n" +
			"spec:\n" +
			"  resolvers:\n" +
			"    # scafctl-lint-ignore: hyphenated-name\n" +
			"    my-hello:\n" +
			"      description: Greeting\n" +
			"      resolve:\n" +
			"        with:\n" +
			"          - provider: static\n" +
			"            inputs:\n" +
			"              value: world\n"
		sol, _ := buildComposedSolutionForLintTest(t, primarySuppressed, map[string]string{
			"tests/svc.yaml": "# empty partial\n",
		})
		reg := provider.NewRegistry()
		_ = reg.Register(newFakeProvider("static", map[string]*jsonschema.Schema{"value": {Type: "string"}}))

		// Pass bare relative "solution.yaml" while CWD is this package dir, not sol's temp dir.
		res := Solution(sol, "solution.yaml", reg)
		assert.Empty(t, filterFindingsByRule(res, "hyphenated-name"))
		assert.Empty(t, filterFindingsByRule(res, "unused-suppression"))
	})

	t.Run("empty-solution root finding is not misattributed to test-only composed fragment", func(t *testing.T) {
		t.Parallel()
		emptyPrimary := "apiVersion: scafctl.io/v1\nkind: Solution\nmetadata:\n  name: empty-composed\n  version: 1.0.0\ncompose:\n  - tests/svc.yaml\n"
		testsOnlyPart := "spec:\n  testing:\n    config:\n      skipBuiltins: true\n"

		sol, solPath := buildComposedSolutionForLintTest(t, emptyPrimary, map[string]string{
			"tests/svc.yaml": testsOnlyPart,
		})
		res := Solution(sol, solPath, provider.NewRegistry())
		emptyFindings := filterFindingsByRule(res, "empty-solution")
		require.Len(t, emptyFindings, 1)
		assert.Equal(t, 1, res.ErrorCount)
		assert.NotEqual(t, filepath.Join(filepath.Dir(solPath), "tests/svc.yaml"), emptyFindings[0].SourceFile)
	})
}

func TestLintWorkflow_NoDefaultAction(t *testing.T) {
	t.Parallel()
	reg := provider.NewRegistry()

	tests := []struct {
		name       string
		filePath   string
		solPath    string
		bundle     solution.Bundle
		actions    map[string]*action.Action
		expectRule bool
	}{
		{
			name:     "flagged on solution.yaml when all actions are explicit",
			filePath: "solution.yaml",
			actions: map[string]*action.Action{
				"deploy":   {Name: "deploy", Description: "Deploy", Explicit: true},
				"teardown": {Name: "teardown", Description: "Teardown", Explicit: true},
			},
			expectRule: true,
		},
		{
			name:     "flagged when bundle is non-empty even with empty filePath",
			filePath: "",
			bundle:   solution.Bundle{Include: []string{"templates/**"}},
			actions: map[string]*action.Action{
				"deploy": {Name: "deploy", Description: "Deploy", Explicit: true},
			},
			expectRule: true,
		},
		{
			name:     "flagged on bundled actions.yaml when bundle.include is non-empty",
			filePath: "actions.yaml",
			bundle:   solution.Bundle{Include: []string{"scripts/**"}},
			actions: map[string]*action.Action{
				"build": {Name: "build", Description: "Build", Explicit: true},
			},
			expectRule: true,
		},
		{
			name:     "flagged on solution.yaml when only bundle.plugins is declared and all actions are explicit",
			filePath: "solution.yaml",
			bundle: solution.Bundle{
				Plugins: []solution.PluginDependency{{Name: "github", Kind: solution.PluginKindProvider, Version: "^1.0.0"}},
			},
			actions: map[string]*action.Action{
				"build": {Name: "build", Description: "Build", Explicit: true},
			},
			expectRule: true,
		},
		{
			name:     "not flagged on actions.yaml when only bundle.plugins is declared",
			filePath: "actions.yaml",
			bundle: solution.Bundle{
				Plugins: []solution.PluginDependency{{Name: "github", Kind: solution.PluginKindProvider, Version: "^1.0.0"}},
			},
			actions: map[string]*action.Action{
				"build": {Name: "build", Description: "Build", Explicit: true},
			},
			expectRule: false,
		},
		{
			name:     "not flagged on taskfile.yaml when only bundle.plugins is declared",
			filePath: "taskfile.yaml",
			bundle: solution.Bundle{
				Plugins: []solution.PluginDependency{{Name: "github", Kind: solution.PluginKindProvider, Version: "^1.0.0"}},
			},
			actions: map[string]*action.Action{
				"check": {Name: "check", Description: "Check", Explicit: true},
			},
			expectRule: false,
		},
		{
			name:     "not flagged on backslash-separated path to actions.yaml",
			filePath: `C:\repo\actions.yaml`,
			actions: map[string]*action.Action{
				"build": {Name: "build", Description: "Build", Explicit: true},
			},
			expectRule: false,
		},
		{
			name:     "not flagged on actions.yaml task runner without bundle",
			filePath: "actions.yaml",
			actions: map[string]*action.Action{
				"build": {Name: "build", Description: "Build", Explicit: true},
				"test":  {Name: "test", Description: "Test", Explicit: true},
			},
			expectRule: false,
		},
		{
			name:     "not flagged on nested path/actions.yml task runner without bundle",
			filePath: "/repo/actions.yml",
			actions: map[string]*action.Action{
				"lint": {Name: "lint", Description: "Lint", Explicit: true},
			},
			expectRule: false,
		},
		{
			name:     "not flagged on taskfile.yaml without bundle",
			filePath: "taskfile.yaml",
			actions: map[string]*action.Action{
				"check": {Name: "check", Description: "Check", Explicit: true},
			},
			expectRule: false,
		},
		{
			name:     "not flagged when filePath is empty and bundle is empty",
			filePath: "",
			actions: map[string]*action.Action{
				"deploy": {Name: "deploy", Description: "Deploy", Explicit: true},
			},
			expectRule: false,
		},
		{
			name:     "not flagged when filePath is stdin and bundle is empty",
			filePath: "-",
			actions: map[string]*action.Action{
				"deploy": {Name: "deploy", Description: "Deploy", Explicit: true},
			},
			expectRule: false,
		},
		{
			name:     "flagged when sol.GetPath is solution.yaml and filePath is empty",
			filePath: "",
			solPath:  "solution.yaml",
			actions: map[string]*action.Action{
				"deploy": {Name: "deploy", Description: "Deploy", Explicit: true},
			},
			expectRule: true,
		},
		{
			name:     "not flagged when sol.GetPath is actions.yaml with bundle.plugins and filePath is empty",
			filePath: "",
			solPath:  "actions.yaml",
			bundle: solution.Bundle{
				Plugins: []solution.PluginDependency{{Name: "github", Kind: solution.PluginKindProvider, Version: "^1.0.0"}},
			},
			actions: map[string]*action.Action{
				"build": {Name: "build", Description: "Build", Explicit: true},
			},
			expectRule: false,
		},
		{
			name:     "not flagged when at least one action is default",
			filePath: "solution.yaml",
			bundle:   solution.Bundle{Include: []string{"templates/**"}},
			actions: map[string]*action.Action{
				"deploy":   {Name: "deploy", Description: "Deploy", Explicit: false},
				"teardown": {Name: "teardown", Description: "Teardown", Explicit: true},
			},
			expectRule: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			sol := &solution.Solution{
				Bundle: tt.bundle,
				Spec: solution.Spec{
					Workflow: &action.Workflow{
						Actions: tt.actions,
					},
				},
			}
			if tt.solPath != "" {
				sol.SetPath(tt.solPath)
			}
			res := Solution(sol, tt.filePath, reg)
			findings := filterFindingsByRule(res, "no-default-action")
			if tt.expectRule {
				require.Len(t, findings, 1)
				assert.Equal(t, SeverityWarning, findings[0].Severity)
				assert.Equal(t, "workflow.actions", findings[0].Location)
				assert.NotContains(t, findings[0].Message, "scafctl")
				assert.NotContains(t, findings[0].Suggestion, "scafctl")
			} else {
				assert.Empty(t, findings)
			}
		})
	}
}

func TestLintTests_UnbundledTestFile(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "testdata"), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "testdata", "fixture.json"), []byte(`{"ok":true}`), 0o600))

	tests := []struct {
		name       string
		fileName   string
		bundle     solution.Bundle
		cases      map[string]*soltesting.TestCase
		expectRule bool
	}{
		{
			name:     "not flagged on actions.yaml with bundle.plugins and no bundle.include",
			fileName: "actions.yaml",
			bundle: solution.Bundle{
				Plugins: []solution.PluginDependency{{Name: "github", Kind: solution.PluginKindProvider, Version: "^1.0.0"}},
			},
			cases: map[string]*soltesting.TestCase{
				"smoke-test": {Files: []string{"testdata/fixture.json"}},
			},
			expectRule: false,
		},
		{
			name:     "not flagged on solution.yaml with bundle.plugins and no bundle.include",
			fileName: "solution.yaml",
			bundle: solution.Bundle{
				Plugins: []solution.PluginDependency{{Name: "github", Kind: solution.PluginKindProvider, Version: "^1.0.0"}},
			},
			cases: map[string]*soltesting.TestCase{
				"smoke-test": {Files: []string{"testdata/fixture.json"}},
			},
			expectRule: false,
		},
		{
			name:     "not flagged when bundle is empty",
			fileName: "solution.yaml",
			cases: map[string]*soltesting.TestCase{
				"smoke-test": {Files: []string{"testdata/fixture.json"}},
			},
			expectRule: false,
		},
		{
			name:     "flagged when bundle.include is set and test file is not covered",
			fileName: "solution.yaml",
			bundle:   solution.Bundle{Include: []string{"templates/**"}},
			cases: map[string]*soltesting.TestCase{
				"smoke-test": {Files: []string{"testdata/fixture.json"}},
			},
			expectRule: true,
		},
		{
			name:     "not flagged when bundle.include covers test file",
			fileName: "solution.yaml",
			bundle: solution.Bundle{
				Include: []string{"templates/**", "testdata/**"},
				Plugins: []solution.PluginDependency{{Name: "github", Kind: solution.PluginKindProvider, Version: "^1.0.0"}},
			},
			cases: map[string]*soltesting.TestCase{
				"smoke-test": {Files: []string{"testdata/fixture.json"}},
			},
			expectRule: false,
		},
		{
			name:     "nil test case entry does not panic",
			fileName: "actions.yaml",
			bundle:   solution.Bundle{Include: []string{"templates/**"}},
			cases: map[string]*soltesting.TestCase{
				"empty-case": nil,
			},
			expectRule: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			sol := &solution.Solution{
				Bundle: tt.bundle,
				Spec: solution.Spec{
					Workflow: &action.Workflow{
						Actions: map[string]*action.Action{
							"run": {Name: "run", Description: "Run task"},
						},
					},
					Testing: &soltesting.TestSuite{
						Cases: tt.cases,
					},
				},
			}
			res := Solution(sol, filepath.Join(dir, tt.fileName), provider.NewRegistry())
			findings := filterFindingsByRule(res, "unbundled-test-file")
			if tt.expectRule {
				require.Len(t, findings, 1)
				assert.Equal(t, SeverityError, findings[0].Severity)
				assert.Equal(t, "testing.cases.smoke-test.files[0]", findings[0].Location)
			} else {
				assert.Empty(t, findings)
			}
		})
	}
}

func TestSolution_ToolboxActionsAndHybridResolvers(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "testdata"), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "testdata", "repo.json"), []byte(`{"number":1}`), 0o600))

	reg := provider.NewRegistry()
	require.NoError(t, reg.Register(newFakeProvider("static", map[string]*jsonschema.Schema{
		"value": {Type: "string"},
	})))

	t.Run("toolbox actions.yaml with bundle.plugins, test files, explicit actions, and public query resolvers has zero warnings or errors", func(t *testing.T) {
		t.Parallel()
		rawYAML := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: pr-toolbox
  version: 1.0.0
  description: Repo toolbox combining public query resolvers with opt-in actions
bundle:
  plugins:
    - name: github-helper
      kind: provider
      version: "^1.0.0"
spec:
  resolvers:
    repoSlug:
      description: Internal helper consumed by queries and actions
      internal: true
      resolve:
        with:
          - provider: static
            inputs:
              value: org/repo
    prSnapshot:
      description: Public read-only query resolver invoked via run resolver
      resolve:
        with:
          - provider: static
            inputs:
              value:
                expr: _.repoSlug
  workflow:
    actions:
      create-pr:
        description: Create pull request on demand
        explicit: true
        provider: github-helper
        inputs:
          repo:
            rslvr: repoSlug
      sync-pr:
        description: Synchronize pull request body on demand
        explicit: true
        provider: github-helper
        inputs:
          repo:
            rslvr: repoSlug
  testing:
    cases:
      snapshot-query:
        description: Exercises prSnapshot against local test fixture
        command: [run, resolver]
        files:
          - testdata/repo.json
        assertions:
          - expression: __exitCode == 0
`
		var sol solution.Solution
		require.NoError(t, sol.UnmarshalFromBytes([]byte(rawYAML)))

		actionsPath := filepath.Join(dir, "actions.yaml")
		res := Solution(&sol, actionsPath, reg)

		assert.Equal(t, 0, res.ErrorCount, "expected zero errors, got %+v", res.Findings)
		assert.Equal(t, 0, res.WarnCount, "expected zero warnings, got %+v", res.Findings)
		assert.Empty(t, filterFindingsByRule(res, "unbundled-test-file"))
		assert.Empty(t, filterFindingsByRule(res, "no-default-action"))

		unusedFindings := filterFindingsByRule(res, "unused-resolver")
		require.Len(t, unusedFindings, 1, "public terminal resolver should be recorded at info")
		assert.Equal(t, "resolvers.prSnapshot", unusedFindings[0].Location)
		assert.Equal(t, SeverityInfo, unusedFindings[0].Severity)
		assert.Contains(t, unusedFindings[0].Suggestion, "run resolver")
		assert.NotContains(t, unusedFindings[0].Suggestion, "scafctl")
	})

	t.Run("unreferenced internal resolver in toolbox actions.yaml still triggers warning", func(t *testing.T) {
		t.Parallel()
		rawYAML := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: pr-toolbox-dead-internal
  version: 1.0.0
bundle:
  plugins:
    - name: github-helper
      kind: provider
      version: "^1.0.0"
spec:
  resolvers:
    deadInternal:
      description: Dead internal plumbing referenced nowhere
      internal: true
      resolve:
        with:
          - provider: static
            inputs:
              value: unused
    publicQuery:
      description: Public query resolver
      resolve:
        with:
          - provider: static
            inputs:
              value: ok
  workflow:
    actions:
      create-pr:
        description: Create pull request on demand
        explicit: true
        provider: github-helper
`
		var sol solution.Solution
		require.NoError(t, sol.UnmarshalFromBytes([]byte(rawYAML)))

		res := Solution(&sol, filepath.Join(dir, "actions.yaml"), reg)
		assert.Equal(t, 0, res.ErrorCount)
		assert.Equal(t, 1, res.WarnCount)

		unusedFindings := filterFindingsByRule(res, "unused-resolver")
		require.Len(t, unusedFindings, 2)
		byLoc := make(map[string]*Finding, len(unusedFindings))
		for _, f := range unusedFindings {
			byLoc[f.Location] = f
		}
		require.Contains(t, byLoc, "resolvers.deadInternal")
		assert.Equal(t, SeverityWarning, byLoc["resolvers.deadInternal"].Severity)
		require.Contains(t, byLoc, "resolvers.publicQuery")
		assert.Equal(t, SeverityInfo, byLoc["resolvers.publicQuery"].Severity)
	})
}

func TestLint_DefaultOutputDirAndOutputDirVar(t *testing.T) {
	reg := provider.NewRegistry()
	_ = reg.Register(newFakeProvider("static", map[string]*jsonschema.Schema{
		"value": {Type: "string"},
	}))
	_ = reg.Register(newFakeProvider("message", map[string]*jsonschema.Schema{
		"message": {Type: "string"},
	}))
	_ = reg.Register(newFakeProvider("file", map[string]*jsonschema.Schema{
		"operation": {Type: "string"},
		"path":      {Type: "string"},
		"basePath":  {Type: "string"},
		"entries":   {Type: "array"},
	}))
	_ = reg.Register(newFakeProvider("directory", map[string]*jsonschema.Schema{
		"operation": {Type: "string"},
		"path":      {Type: "string"},
	}))

	t.Run("invalid-default-output-dir rejects unsafe literal values", func(t *testing.T) {
		invalidVals := []string{"", "   ", "~/labs", "/tmp/out", `C:\out`, "../escape", "sub/../../escape"}
		for _, val := range invalidVals {
			sol := &solution.Solution{
				Metadata: solution.Metadata{Name: "test-default-out"},
				Spec: solution.Spec{
					Workflow: &action.Workflow{
						DefaultOutputDir: &spec.ValueRef{Literal: val},
						Actions: map[string]*action.Action{
							"say": {
								Description: "Greet",
								Provider:    "message",
								Inputs:      map[string]*spec.ValueRef{"message": {Literal: "hi"}},
							},
						},
					},
				},
			}
			res := Solution(sol, "solution.yaml", reg)
			findings := filterFindingsByRule(res, "invalid-default-output-dir")
			require.Len(t, findings, 1, "expected invalid-default-output-dir for %q", val)
			assert.Equal(t, SeverityError, findings[0].Severity)
		}
	})

	t.Run("valid defaultOutputDir values pass lint", func(t *testing.T) {
		for _, val := range []string{".", "./output", "scafctl-tutorials", "nested/output"} {
			sol := &solution.Solution{
				Metadata: solution.Metadata{Name: "test-valid-out"},
				Spec: solution.Spec{
					Workflow: &action.Workflow{
						DefaultOutputDir: &spec.ValueRef{Literal: val},
						Actions: map[string]*action.Action{
							"say": {
								Description: "Greet",
								Provider:    "message",
								Inputs:      map[string]*spec.ValueRef{"message": {Literal: "hi"}},
							},
						},
					},
				},
			}
			res := Solution(sol, "solution.yaml", reg)
			assert.Empty(t, filterFindingsByRule(res, "invalid-default-output-dir"), "unexpected error for %q", val)
		}
	})

	t.Run("invalid-default-output-dir rejects secrets and sensitive resolvers", func(t *testing.T) {
		msgProv := newFakeProvider("message", map[string]*jsonschema.Schema{
			"message": {Type: "string"},
		})
		msgProv.desc.Capabilities = []provider.Capability{provider.CapabilityAction}
		msgProv.desc.OutputSchemas = map[provider.Capability]*jsonschema.Schema{
			provider.CapabilityAction: {
				Type:       "object",
				Required:   []string{"success"},
				Properties: map[string]*jsonschema.Schema{"success": {Type: "boolean"}},
			},
		}
		actionReg := provider.NewRegistry()
		require.NoError(t, actionReg.Register(msgProv))

		scrtName := "out-secret"
		tknHandler := spec.TokenRef{Handler: "github"}
		sensRslvr := "secret"
		sensExpr := celexp.Expression(`_.secret + "-out"`)
		sensTmpl := gotmpl.GoTemplatingContent(`{{ .secret }}-out`)
		wholeExpr := celexp.Expression(`_[_.key]`)

		for _, vr := range []*spec.ValueRef{
			{Secret: &scrtName},
			{Token: &tknHandler},
			{Resolver: &sensRslvr},
			{Expr: &sensExpr},
			{Tmpl: &sensTmpl},
			{Expr: &wholeExpr},
		} {
			sol := &solution.Solution{
				Metadata: solution.Metadata{Name: "test-sensitive-default-out"},
				Spec: solution.Spec{
					Resolvers: map[string]*resolver.Resolver{
						"key":    {Name: "key"},
						"pub":    {Name: "pub"},
						"secret": {Name: "secret", Sensitive: true},
					},
					Workflow: &action.Workflow{
						DefaultOutputDir: vr,
						Actions: map[string]*action.Action{
							"say": {
								Description: "Greet",
								Provider:    "message",
								Inputs:      map[string]*spec.ValueRef{"message": {Literal: "hi"}},
							},
						},
					},
				},
			}
			res := Solution(sol, "solution.yaml", actionReg)
			findings := filterFindingsByRule(res, "invalid-default-output-dir")
			require.Len(t, findings, 1, "expected invalid-default-output-dir finding")
			assert.Equal(t, SeverityError, findings[0].Severity)
			assert.Contains(t, findings[0].Message, "cannot reference secrets or sensitive resolvers")
			assert.Empty(t, filterFindingsByRule(res, "workflow-validation"), "must not emit duplicate workflow-validation finding")
		}

		// Authenticated external I/O resolver chained to CEL path stays allowed.
		tknHandlerAuth := spec.TokenRef{Handler: "github"}
		projectDirRef := "projectDir"
		authIOSol := &solution.Solution{
			Metadata: solution.Metadata{Name: "test-auth-io-default-out"},
			Spec: solution.Spec{
				Resolvers: map[string]*resolver.Resolver{
					"repoMeta": {
						Name: "repoMeta",
						Resolve: &resolver.ResolvePhase{
							With: []resolver.ProviderSource{
								{
									Provider: "http",
									Inputs: map[string]*spec.ValueRef{
										"url":     {Literal: "https://api.example.invalid/repo"},
										"headers": {Token: &tknHandlerAuth},
									},
								},
							},
						},
					},
					"projectDir": {
						Name: "projectDir",
						Resolve: &resolver.ResolvePhase{
							With: []resolver.ProviderSource{
								{
									Provider: "cel",
									Inputs: map[string]*spec.ValueRef{
										"expression": {Literal: `_.repoMeta.name`},
									},
								},
							},
						},
					},
				},
				Workflow: &action.Workflow{
					DefaultOutputDir: &spec.ValueRef{Resolver: &projectDirRef},
					Actions: map[string]*action.Action{
						"say": {
							Description: "Greet",
							Provider:    "message",
							Inputs:      map[string]*spec.ValueRef{"message": {Literal: "hi"}},
						},
					},
				},
			},
		}
		authRes := Solution(authIOSol, "solution.yaml", reg)
		assert.Empty(t, filterFindingsByRule(authRes, "invalid-default-output-dir"))

		// Parameter resolver with a credential-backed default is rejected by invalid-default-output-dir.
		paramRef := "paramFolder"
		paramCredSol := &solution.Solution{
			Metadata: solution.Metadata{Name: "test-param-cred-default-out"},
			Spec: solution.Spec{
				Resolvers: map[string]*resolver.Resolver{
					"paramFolder": {
						Name: "paramFolder",
						Resolve: &resolver.ResolvePhase{
							With: []resolver.ProviderSource{
								{
									Provider: "parameter",
									Inputs: map[string]*spec.ValueRef{
										"key":     {Literal: "folder"},
										"default": {Secret: &scrtName},
									},
								},
							},
						},
					},
				},
				Workflow: &action.Workflow{
					DefaultOutputDir: &spec.ValueRef{Resolver: &paramRef},
					Actions: map[string]*action.Action{
						"say": {
							Description: "Greet",
							Provider:    "message",
							Inputs:      map[string]*spec.ValueRef{"message": {Literal: "hi"}},
						},
					},
				},
			},
		}
		paramRes := Solution(paramCredSol, "solution.yaml", actionReg)
		paramFindings := filterFindingsByRule(paramRes, "invalid-default-output-dir")
		require.Len(t, paramFindings, 1)
		assert.Contains(t, paramFindings[0].Message, "cannot reference secrets or sensitive resolvers")
	})

	t.Run("missing-default-output-dir fires for solution.yaml with write-tree but not actions.yaml", func(t *testing.T) {
		rawYAML := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: write-tree-no-default
  version: 1.0.0
spec:
  workflow:
    actions:
      writeFiles:
        description: Write tree
        provider: file
        inputs:
          operation: write-tree
          basePath: .
          entries: []
`
		var sol solution.Solution
		require.NoError(t, sol.UnmarshalFromBytes([]byte(rawYAML)))

		solRes := Solution(&sol, "/repo/solution.yaml", reg)
		assert.Len(t, filterFindingsByRule(solRes, "missing-default-output-dir"), 1)

		for _, exemptFile := range []string{"/repo/actions.yaml", "/repo/actions.yml", "/repo/taskfile.yaml", "/repo/taskfile.yml"} {
			exemptRes := Solution(&sol, exemptFile, reg)
			assert.Empty(t, filterFindingsByRule(exemptRes, "missing-default-output-dir"), "expected %s to be exempt", exemptFile)
		}

		finallySol := &solution.Solution{
			Metadata: solution.Metadata{Name: "write-tree-finally"},
			Spec: solution.Spec{
				Workflow: &action.Workflow{
					Finally: map[string]*action.Action{
						"cleanup": {
							Description: "Write tree in finally",
							Provider:    "file",
							Inputs: map[string]*spec.ValueRef{
								"operation": {Literal: "write-tree"},
								"basePath":  {Literal: "."},
								"entries":   {Literal: []any{}},
							},
						},
					},
				},
			},
		}
		assert.Len(t, filterFindingsByRule(Solution(finallySol, "/repo/solution.yaml", reg), "missing-default-output-dir"), 1)

		callSol := &solution.Solution{
			Metadata: solution.Metadata{Name: "write-tree-call"},
			Spec: solution.Spec{
				Calls: map[string]*spec.Call{
					"writeCall": {
						Provider: "file",
						Inputs: map[string]*spec.ValueRef{
							"operation": {Literal: "write-tree"},
							"basePath":  {Literal: "."},
							"entries":   {Literal: []any{}},
						},
					},
				},
				Workflow: &action.Workflow{
					Actions: map[string]*action.Action{
						"emit": {
							Description: "Emit files via call",
							Call:        "writeCall",
						},
					},
				},
			},
		}
		assert.Len(t, filterFindingsByRule(Solution(callSol, "/repo/solution.yaml", reg), "missing-default-output-dir"), 1)
	})

	t.Run("redundant-output-dir-var flags file and directory inputs using __outputDir", func(t *testing.T) {
		fileExpr := celexp.Expression(`__outputDir + "/out.txt"`)
		dirTmpl := gotmpl.GoTemplatingContent(`{{ .__outputDir }}/sub`)
		callExpr := celexp.Expression(`__outputDir + "/call.txt"`)
		sol := &solution.Solution{
			Metadata: solution.Metadata{Name: "redundant-var"},
			Spec: solution.Spec{
				Calls: map[string]*spec.Call{
					"writeCall": {
						Provider: "file",
						Inputs: map[string]*spec.ValueRef{
							"operation": {Literal: "write"},
							"path":      {Expr: &callExpr},
						},
					},
				},
				Workflow: &action.Workflow{
					Actions: map[string]*action.Action{
						"writeFile": {
							Description: "Write file",
							Provider:    "file",
							Inputs: map[string]*spec.ValueRef{
								"operation": {Literal: "write-tree"},
								"basePath":  {Expr: &fileExpr},
							},
						},
						"makeDir": {
							Description: "Create dir",
							Provider:    "directory",
							Inputs: map[string]*spec.ValueRef{
								"operation": {Literal: "mkdir"},
								"path":      {Tmpl: &dirTmpl},
							},
						},
						"useCall": {
							Description: "Invoke file call",
							Call:        "writeCall",
						},
					},
				},
			},
		}
		res := Solution(sol, "actions.yaml", reg)
		findings := filterFindingsByRule(res, "redundant-output-dir-var")
		assert.Len(t, findings, 3)
		for _, f := range findings {
			assert.Equal(t, SeverityWarning, f.Severity)
		}
	})

	t.Run("redundant-output-dir-var ignores predicate-only __outputDir references", func(t *testing.T) {
		predExpr := celexp.Expression(`__outputDir.endsWith("/prod") ? "prod.txt" : "dev.txt"`)
		predTmpl := gotmpl.GoTemplatingContent(`{{ if hasSuffix "/prod" .__outputDir }}prod.txt{{ else }}dev.txt{{ end }}`)
		reassignedTmpl := gotmpl.GoTemplatingContent(`{{ $p := .__outputDir }}{{ $p = "sub" }}{{ $p }}`)
		pipedPredTmpl := gotmpl.GoTemplatingContent(`{{ eq .__outputDir "/prod" | printf "%t" }}.txt`)
		orTmpl := gotmpl.GoTemplatingContent(`{{ or .__outputDir "." }}/sub`)
		dollarTmpl := gotmpl.GoTemplatingContent(`{{ $.__outputDir }}/sub`)
		nestedCleanWithTmpl := gotmpl.GoTemplatingContent(`{{ with .__outputDir }}{{ with "sub" }}{{ . }}{{ end }}{{ end }}`)
		nestedPropagatedWithTmpl := gotmpl.GoTemplatingContent(`{{ with .__outputDir }}{{ with . }}{{ . }}{{ end }}{{ end }}`)
		branchExpr := celexp.Expression(`__outputDir != "" ? __outputDir + "/a.txt" : "a.txt"`)
		sol := &solution.Solution{
			Metadata: solution.Metadata{Name: "predicate-only-var"},
			Spec: solution.Spec{
				Workflow: &action.Workflow{
					Actions: map[string]*action.Action{
						"predFile": {
							Description: "Select filename from output dir suffix",
							Provider:    "file",
							Inputs: map[string]*spec.ValueRef{
								"operation": {Literal: "write"},
								"path":      {Expr: &predExpr},
							},
						},
						"predDir": {
							Description: "Select subdir from output dir suffix",
							Provider:    "directory",
							Inputs: map[string]*spec.ValueRef{
								"operation": {Literal: "mkdir"},
								"path":      {Tmpl: &predTmpl},
							},
						},
						"reassignedTmpl": {
							Description: "Reassign tainted variable to literal path",
							Provider:    "file",
							Inputs: map[string]*spec.ValueRef{
								"operation": {Literal: "write"},
								"path":      {Tmpl: &reassignedTmpl},
							},
						},
						"pipedPredTmpl": {
							Description: "Pipe boolean predicate result into printf",
							Provider:    "file",
							Inputs: map[string]*spec.ValueRef{
								"operation": {Literal: "write"},
								"path":      {Tmpl: &pipedPredTmpl},
							},
						},
						"orTmpl": {
							Description: "Fallback using operand-returning or",
							Provider:    "directory",
							Inputs: map[string]*spec.ValueRef{
								"operation": {Literal: "mkdir"},
								"path":      {Tmpl: &orTmpl},
							},
						},
						"dollarTmpl": {
							Description: "Embed output dir via root $ variable",
							Provider:    "file",
							Inputs: map[string]*spec.ValueRef{
								"operation": {Literal: "write"},
								"path":      {Tmpl: &dollarTmpl},
							},
						},
						"nestedCleanWith": {
							Description: "Rebind dot to a clean literal inside nested with",
							Provider:    "file",
							Inputs: map[string]*spec.ValueRef{
								"operation": {Literal: "write"},
								"path":      {Tmpl: &nestedCleanWithTmpl},
							},
						},
						"nestedPropagatedWith": {
							Description: "Propagate tainted dot through nested with",
							Provider:    "file",
							Inputs: map[string]*spec.ValueRef{
								"operation": {Literal: "write"},
								"path":      {Tmpl: &nestedPropagatedWithTmpl},
							},
						},
						"embedBranch": {
							Description: "Embed output dir in conditional branch",
							Provider:    "file",
							Inputs: map[string]*spec.ValueRef{
								"operation": {Literal: "write"},
								"path":      {Expr: &branchExpr},
							},
						},
					},
				},
			},
		}
		res := Solution(sol, "solution.yaml", reg)
		findings := filterFindingsByRule(res, "redundant-output-dir-var")
		require.Len(t, findings, 4)
		locs := strings.Join([]string{findings[0].Location, findings[1].Location, findings[2].Location, findings[3].Location}, ",")
		assert.Contains(t, locs, "embedBranch")
		assert.Contains(t, locs, "orTmpl")
		assert.Contains(t, locs, "dollarTmpl")
		assert.Contains(t, locs, "nestedPropagatedWith")
		assert.NotContains(t, locs, "nestedCleanWith")
	})

	t.Run("disallows __outputDir as resolver name, in resolvers, and in defaultOutputDir", func(t *testing.T) {
		badResExpr := celexp.Expression(`__outputDir + "/a"`)
		badDefaultExpr := celexp.Expression(`__outputDir + "/b"`)
		sol := &solution.Solution{
			Metadata: solution.Metadata{Name: "phase-violations"},
			Spec: solution.Spec{
				Resolvers: map[string]*resolver.Resolver{
					"__outputDir": {
						Description: "Reserved name",
						Type:        "string",
						Resolve: &resolver.ResolvePhase{
							With: []resolver.ProviderSource{{
								Provider: "static",
								Inputs:   map[string]*spec.ValueRef{"value": {Literal: "x"}},
							}},
						},
					},
					"badPath": {
						Description: "Uses __outputDir in resolver",
						Type:        "string",
						Resolve: &resolver.ResolvePhase{
							With: []resolver.ProviderSource{{
								Provider: "static",
								Inputs:   map[string]*spec.ValueRef{"value": {Expr: &badResExpr}},
							}},
						},
					},
				},
				Workflow: &action.Workflow{
					DefaultOutputDir: &spec.ValueRef{Expr: &badDefaultExpr},
					Actions: map[string]*action.Action{
						"say": {
							Description: "Consume badPath",
							Provider:    "message",
							Inputs:      map[string]*spec.ValueRef{"message": {Resolver: strPtr("badPath")}},
						},
					},
				},
			},
		}
		res := Solution(sol, "solution.yaml", reg)
		assert.Len(t, filterFindingsByRule(res, "reserved-name"), 1)
		invExpr := filterFindingsByRule(res, "invalid-expression")
		assert.Len(t, invExpr, 2)
	})

	t.Run("defaultOutputDir resolver references drive unused-resolver and unknown-resolver-reference", func(t *testing.T) {
		knownRef := "targetDir"
		unknownExpr := celexp.Expression(`_.missingDir`)
		sol := &solution.Solution{
			Metadata: solution.Metadata{Name: "dag-default-out"},
			Spec: solution.Spec{
				Resolvers: map[string]*resolver.Resolver{
					"targetDir": {
						Description: "Target dir name",
						Type:        "string",
						Resolve: &resolver.ResolvePhase{
							With: []resolver.ProviderSource{{
								Provider: "static",
								Inputs:   map[string]*spec.ValueRef{"value": {Literal: "out"}},
							}},
						},
					},
				},
				Workflow: &action.Workflow{
					DefaultOutputDir: &spec.ValueRef{Resolver: &knownRef},
					Actions: map[string]*action.Action{
						"say": {
							Description: "Say hi",
							Provider:    "message",
							Inputs:      map[string]*spec.ValueRef{"message": {Literal: "hi"}},
						},
					},
				},
			},
		}
		res := Solution(sol, "solution.yaml", reg)
		assert.Empty(t, filterFindingsByRule(res, "unused-resolver"))
		assert.Empty(t, filterFindingsByRule(res, "unknown-resolver-reference"))

		sol.Spec.Workflow.DefaultOutputDir = &spec.ValueRef{Expr: &unknownExpr}
		resUnknown := Solution(sol, "solution.yaml", reg)
		assert.Len(t, filterFindingsByRule(resUnknown, "unknown-resolver-reference"), 1)
	})

	t.Run("scaffolded solutions with file-writing providers pass lint cleanly", func(t *testing.T) {
		newFakeActionProvider := func(name string, props map[string]*jsonschema.Schema) *fakeProvider {
			fp := newFakeProvider(name, props)
			fp.desc.Capabilities = []provider.Capability{provider.CapabilityAction}
			fp.desc.OutputSchemas = map[provider.Capability]*jsonschema.Schema{
				provider.CapabilityAction: {
					Type: "object",
					Properties: map[string]*jsonschema.Schema{
						"success": {Type: "boolean"},
					},
					Required: []string{"success"},
				},
			}
			return fp
		}

		scaffoldReg := provider.NewRegistry()
		require.NoError(t, scaffoldReg.Register(newFakeActionProvider("directory", map[string]*jsonschema.Schema{
			"operation": {Type: "string"},
			"path":      {Type: "string"},
		})))
		require.NoError(t, scaffoldReg.Register(newFakeActionProvider("go-template", map[string]*jsonschema.Schema{
			"operation": {Type: "string"},
			"name":      {Type: "string"},
			"template":  {Type: "string"},
		})))
		require.NoError(t, scaffoldReg.Register(newFakeActionProvider("file", map[string]*jsonschema.Schema{
			"operation": {Type: "string"},
			"path":      {Type: "string"},
			"content":   {Type: "string"},
			"basePath":  {Type: "string"},
			"entries":   {Type: "array"},
		})))
		require.NoError(t, scaffoldReg.Register(newFakeActionProvider("message", map[string]*jsonschema.Schema{
			"message": {Type: "string"},
		})))

		for _, prov := range []string{"directory", "go-template", "file"} {
			gen := scaffold.Solution(scaffold.Options{
				Name:        prov + "-lint-check",
				Description: "Scaffolded solution lint check",
				Features:    map[string]bool{"actions": true},
				Providers:   []string{prov},
			})
			require.NotNil(t, gen)

			var sol solution.Solution
			require.NoError(t, sol.UnmarshalFromBytes([]byte(gen.YAML)))

			res := Solution(&sol, "solution.yaml", scaffoldReg)
			var errMsgs []string
			for _, f := range res.Findings {
				if f.Severity == SeverityError {
					errMsgs = append(errMsgs, f.RuleName+": "+f.Message)
				}
			}
			assert.Empty(t, errMsgs, "unexpected lint errors for provider %s", prov)
			assert.Empty(t, filterFindingsByRule(res, "invalid-default-output-dir"), "provider %s", prov)
			assert.Empty(t, filterFindingsByRule(res, "missing-default-output-dir"), "provider %s", prov)
		}
	})
}
