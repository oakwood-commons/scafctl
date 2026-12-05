// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package inspect

import (
	"bytes"
	"context"
	"encoding/json"
	"math"
	"os/exec"
	"reflect"
	"regexp"
	"testing"

	"github.com/danielgtaylor/huma/v2"
	"github.com/oakwood-commons/scafctl/pkg/action"
	"github.com/oakwood-commons/scafctl/pkg/celexp"
	"github.com/oakwood-commons/scafctl/pkg/resolver"
	"github.com/oakwood-commons/scafctl/pkg/schema"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestExtractResolverValidation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	selfExpr := celexp.Expression("__self")
	otherExpr := celexp.Expression("_.other")
	falseCond := whenCondition("false")
	dynCond := whenCondition("_.env == 'prod'")

	tests := []struct {
		name  string
		rslvr *resolver.Resolver
		check func(t *testing.T, got *ParamValidation)
	}{
		{
			name:  "nil resolver or no validate phase returns nil",
			rslvr: paramResolver("name", nil),
			check: func(t *testing.T, got *ParamValidation) {
				assert.Nil(t, got)
			},
		},
		{
			name: "conditional resolver-level when is skipped",
			rslvr: &resolver.Resolver{
				Type: "string",
				When: dynCond,
				Validate: &resolver.ValidatePhase{
					With: []resolver.ProviderValidation{
						{
							Provider: "validation",
							Inputs: map[string]*resolver.ValueRef{
								"match": {Literal: "^prod-[a-z]+$"},
							},
						},
					},
				},
			},
			check: func(t *testing.T, got *ParamValidation) {
				assert.Nil(t, got)
			},
		},
		{
			name: "conditional resolve phase when is skipped",
			rslvr: &resolver.Resolver{
				Type: "string",
				Resolve: &resolver.ResolvePhase{
					When: dynCond,
				},
				Validate: &resolver.ValidatePhase{
					With: []resolver.ProviderValidation{
						{
							Provider: "validation",
							Inputs: map[string]*resolver.ValueRef{
								"match": {Literal: "^dev-[a-z]+$"},
							},
						},
					},
				},
			},
			check: func(t *testing.T, got *ParamValidation) {
				assert.Nil(t, got)
			},
		},
		{
			name: "conditional validate phase is skipped",
			rslvr: &resolver.Resolver{
				Type: "string",
				Validate: &resolver.ValidatePhase{
					When: dynCond,
					With: []resolver.ProviderValidation{
						{
							Provider: "validation",
							Inputs: map[string]*resolver.ValueRef{
								"match": {Literal: "^[a-z]+$"},
							},
						},
					},
				},
			},
			check: func(t *testing.T, got *ParamValidation) {
				assert.Nil(t, got)
			},
		},
		{
			name: "conditional step and non-self value target are skipped while self expr is accepted",
			rslvr: &resolver.Resolver{
				Type: "string",
				Validate: &resolver.ValidatePhase{
					With: []resolver.ProviderValidation{
						{
							Provider: "validation",
							When:     falseCond,
							Inputs: map[string]*resolver.ValueRef{
								"match": {Literal: "^ignored$"},
							},
						},
						{
							Provider: "validation",
							Inputs: map[string]*resolver.ValueRef{
								"value": {Expr: &otherExpr},
								"match": {Literal: "^also-ignored$"},
							},
						},
						{
							Provider: "validation",
							Inputs: map[string]*resolver.ValueRef{
								"value": {Expr: &selfExpr},
								"match": {Literal: "^[a-z0-9-]+$"},
							},
						},
					},
				},
			},
			check: func(t *testing.T, got *ParamValidation) {
				require.NotNil(t, got)
				assert.Equal(t, []string{"^[a-z0-9-]+$"}, got.Patterns)
			},
		},
		{
			name: "match, notMatch, invalid regex ignored, and deduplicated",
			rslvr: &resolver.Resolver{
				Type: "string",
				Validate: &resolver.ValidatePhase{
					With: []resolver.ProviderValidation{
						{
							Provider: "validation",
							Inputs: map[string]*resolver.ValueRef{
								"match":    {Literal: "^[a-z]+"},
								"notMatch": {Literal: "^test-"},
							},
						},
						{
							Provider: "validation",
							Inputs: map[string]*resolver.ValueRef{
								"match":    {Literal: "[unclosed"},
								"notMatch": {Literal: "^test-"},
							},
						},
					},
				},
			},
			check: func(t *testing.T, got *ParamValidation) {
				require.NotNil(t, got)
				assert.Equal(t, []string{"^[a-z]+"}, got.Patterns)
				assert.Equal(t, []string{"^test-"}, got.NotPatterns)
			},
		},
		{
			name: "numeric bounds with reversed operands, negative constants, and tightening",
			rslvr: &resolver.Resolver{
				Type: "int",
				Validate: &resolver.ValidatePhase{
					With: []resolver.ProviderValidation{
						{
							Provider: "validation",
							Inputs: map[string]*resolver.ValueRef{
								"expression": {Literal: "__self >= -10 && 100 >= __self"},
							},
						},
						{
							Provider: "validation",
							Inputs: map[string]*resolver.ValueRef{
								"expression": {Literal: "1 <= __self && __self < 50 && __self > 0"},
							},
						},
					},
				},
			},
			check: func(t *testing.T, got *ParamValidation) {
				require.NotNil(t, got)
				require.NotNil(t, got.Minimum)
				assert.InDelta(t, 1.0, *got.Minimum, 1e-9)
				require.NotNil(t, got.ExclusiveMinimum)
				assert.InDelta(t, 0.0, *got.ExclusiveMinimum, 1e-9)
				require.NotNil(t, got.Maximum)
				assert.InDelta(t, 100.0, *got.Maximum, 1e-9)
				require.NotNil(t, got.ExclusiveMaximum)
				assert.InDelta(t, 50.0, *got.ExclusiveMaximum, 1e-9)
			},
		},
		{
			name: "size bounds from global size(__self), receiver __self.size(), and exact size",
			rslvr: &resolver.Resolver{
				Type: "string",
				Validate: &resolver.ValidatePhase{
					With: []resolver.ProviderValidation{
						{
							Provider: "validation",
							Inputs: map[string]*resolver.ValueRef{
								"expression": {Literal: "size(__self) > 2 && __self.size() < 64"},
							},
						},
					},
				},
			},
			check: func(t *testing.T, got *ParamValidation) {
				require.NotNil(t, got)
				require.NotNil(t, got.MinSize)
				assert.Equal(t, 3, *got.MinSize)
				require.NotNil(t, got.MaxSize)
				assert.Equal(t, 63, *got.MaxSize)
			},
		},
		{
			name: "failWhen De Morgan disjunction extracts minLength while ignoring non-reducible method call",
			rslvr: &resolver.Resolver{
				Type: "string",
				Validate: &resolver.ValidatePhase{
					With: []resolver.ProviderValidation{
						{
							Provider: "validation",
							Inputs: map[string]*resolver.ValueRef{
								"failWhen": {Literal: `__self == "" || __self.startsWith("-")`},
							},
						},
					},
				},
			},
			check: func(t *testing.T, got *ParamValidation) {
				require.NotNil(t, got)
				require.NotNil(t, got.MinSize)
				assert.Equal(t, 1, *got.MinSize)
			},
		},
		{
			name: "enum membership and disjunctive equality with intersection across rules",
			rslvr: &resolver.Resolver{
				Type: "string",
				Validate: &resolver.ValidatePhase{
					With: []resolver.ProviderValidation{
						{
							Provider: "validation",
							Inputs: map[string]*resolver.ValueRef{
								"expression": {Literal: `__self in ["dev", "staging", "prod"]`},
							},
						},
						{
							Provider: "validation",
							Inputs: map[string]*resolver.ValueRef{
								"expression": {Literal: `__self == "staging" || "prod" == __self`},
							},
						},
					},
				},
			},
			check: func(t *testing.T, got *ParamValidation) {
				require.NotNil(t, got)
				assert.Equal(t, []any{"prod", "staging"}, got.Enum)
			},
		},
		{
			name: "numeric enum intersection preserves significant integer zeroes and matches integral floats",
			rslvr: &resolver.Resolver{
				Type: "int",
				Validate: &resolver.ValidatePhase{
					With: []resolver.ProviderValidation{
						{
							Provider: "validation",
							Inputs: map[string]*resolver.ValueRef{
								"expression": {Literal: `__self in [1, 10, 100]`},
							},
						},
						{
							Provider: "validation",
							Inputs: map[string]*resolver.ValueRef{
								"expression": {Literal: `__self in [10]`},
							},
						},
					},
				},
			},
			check: func(t *testing.T, got *ParamValidation) {
				require.NotNil(t, got)
				assert.Equal(t, []any{int64(10)}, got.Enum)
			},
		},
		{
			name: "inline case-insensitive regex translates to ECMA-262 while multiline regex is omitted",
			rslvr: &resolver.Resolver{
				Type: "string",
				Validate: &resolver.ValidatePhase{
					With: []resolver.ProviderValidation{
						{
							Provider: "validation",
							Inputs: map[string]*resolver.ValueRef{
								"match":    {Literal: `(?i)^prod$`},
								"notMatch": {Literal: `(?m)^line$`},
							},
						},
					},
				},
			},
			check: func(t *testing.T, got *ParamValidation) {
				require.NotNil(t, got)
				assert.Equal(t, []string{`^[Pp][Rr][Oo][Dd]$`}, got.Patterns)
				assert.Empty(t, got.NotPatterns)
			},
		},
		{
			name: "integer bounds exceeding exact float64 precision are conservatively omitted while exact 2^53 is retained",
			rslvr: &resolver.Resolver{
				Type: "int",
				Validate: &resolver.ValidatePhase{
					With: []resolver.ProviderValidation{
						{
							Provider: "validation",
							Inputs: map[string]*resolver.ValueRef{
								"expression": {Literal: `__self >= 9007199254740992 && __self <= 9007199254740993`},
							},
						},
					},
				},
			},
			check: func(t *testing.T, got *ParamValidation) {
				require.NotNil(t, got)
				require.NotNil(t, got.Minimum)
				assert.Equal(t, float64(int64(1)<<53), *got.Minimum)
				assert.Nil(t, got.Maximum)
			},
		},
		{
			name: "sensitive resolver omits enum, match, and notMatch literals while keeping length bounds",
			rslvr: &resolver.Resolver{
				Type:      "string",
				Sensitive: true,
				Validate: &resolver.ValidatePhase{
					With: []resolver.ProviderValidation{
						{
							Provider: "validation",
							Inputs: map[string]*resolver.ValueRef{
								"match":      {Literal: `^example-secret$`},
								"notMatch":   {Literal: `^revoked-secret$`},
								"expression": {Literal: `__self in ["secret-a", "secret-b"] && size(__self) >= 12`},
							},
						},
					},
				},
			},
			check: func(t *testing.T, got *ParamValidation) {
				require.NotNil(t, got)
				assert.Empty(t, got.Enum)
				assert.Empty(t, got.Patterns)
				assert.Empty(t, got.NotPatterns)
				require.NotNil(t, got.MinSize)
				assert.Equal(t, 12, *got.MinSize)
			},
		},
		{
			name: "sensitive integer resolver omits value-comparison bounds so PIN values are not leaked",
			rslvr: &resolver.Resolver{
				Type:      "int",
				Sensitive: true,
				Validate: &resolver.ValidatePhase{
					With: []resolver.ProviderValidation{
						{
							Provider: "validation",
							Inputs: map[string]*resolver.ValueRef{
								"expression": {Literal: `__self >= 1234 && __self <= 1234`},
							},
						},
					},
				},
			},
			check: func(t *testing.T, got *ParamValidation) {
				assert.Nil(t, got)
			},
		},
		{
			name: "sensitive resolver with only match pattern returns nil validation",
			rslvr: &resolver.Resolver{
				Type:      "string",
				Sensitive: true,
				Validate: &resolver.ValidatePhase{
					With: []resolver.ProviderValidation{
						{
							Provider: "validation",
							Inputs: map[string]*resolver.ValueRef{
								"match": {Literal: `^example-secret$`},
							},
						},
					},
				},
			},
			check: func(t *testing.T, got *ParamValidation) {
				assert.Nil(t, got)
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := extractResolverValidation(ctx, tc.rslvr)
			tc.check(t, got)
		})
	}
}

func TestBuildUsage_SensitiveRedactionAndEffectiveType(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	sol := &solution.Solution{
		Metadata: solution.Metadata{Name: "sec-demo"},
		Spec: solution.Spec{
			Resolvers: map[string]*resolver.Resolver{
				"apiToken": {
					DisplayName: "API Token",
					Description: "Registry token",
					Sensitive:   true,
					Example:     "tok-should-not-leak",
					Resolve: &resolver.ResolvePhase{
						With: []resolver.ProviderSource{
							{
								Provider: "parameter",
								Inputs: map[string]*resolver.ValueRef{
									"key":     {Literal: "apiToken"},
									"default": {Literal: "default-should-not-leak"},
								},
							},
						},
					},
				},
				"tags": {
					Description: "Comma-separated tags",
					Resolve: &resolver.ResolvePhase{
						With: []resolver.ProviderSource{
							{
								Provider: "parameter",
								Inputs: map[string]*resolver.ValueRef{
									"key":  {Literal: "tags"},
									"type": {Literal: "csv"},
								},
							},
						},
					},
				},
			},
			Workflow: &action.Workflow{
				Actions: map[string]*action.Action{
					"rotate": {
						Description: "Rotate token",
						When:        whenCondition(`_.apiToken == "tok-should-not-leak"`),
					},
				},
			},
		},
	}

	usage, err := BuildUsage(ctx, sol, "solution.yaml", "mycli")
	require.NoError(t, err)
	require.Len(t, usage.Params, 2)

	byName := make(map[string]ParamUsage, len(usage.Params))
	for _, p := range usage.Params {
		byName[p.Name] = p
	}

	tok := byName["apiToken"]
	assert.True(t, tok.Sensitive)
	assert.False(t, tok.Required)
	assert.Equal(t, "API Token", tok.DisplayName)
	assert.Nil(t, tok.Default)
	assert.Nil(t, tok.Example)
	assert.Empty(t, tok.AllowedValues)

	tags := byName["tags"]
	assert.Equal(t, "array", tags.Type)
	assert.True(t, tags.Required)

	// Action command must not inline a sensitive resolver's when-clause literal.
	require.Len(t, usage.Actions, 1)
	assert.NotContains(t, usage.Actions[0].Command, "tok-should-not-leak")

	// Shared CLI parameter keys propagate sensitivity across every consumer
	// (including when the sensitive consumer is internal), redacting defaults,
	// examples, allowed values, enums, patterns, and action when-clause hints.
	sharedSol := &solution.Solution{
		Metadata: solution.Metadata{Name: "shared-sec-demo"},
		Spec: solution.Spec{
			Resolvers: map[string]*resolver.Resolver{
				"alphaPublic": {
					Type:    "string",
					Example: "leaked-example",
					Resolve: &resolver.ResolvePhase{
						With: []resolver.ProviderSource{
							{
								Provider: "parameter",
								Inputs: map[string]*resolver.ValueRef{
									"key":     {Literal: "sharedCredential"},
									"default": {Literal: "leaked-default"},
								},
							},
						},
					},
					Validate: &resolver.ValidatePhase{
						With: []resolver.ProviderValidation{
							{
								Provider: "validation",
								Inputs: map[string]*resolver.ValueRef{
									"match":      {Literal: `^leaked-pattern$`},
									"notMatch":   {Literal: `^leaked-not-pattern$`},
									"expression": {Literal: `__self in ["leaked-default", "leaked-enum"] && size(__self) >= 8`},
								},
							},
						},
					},
				},
				"zetaInternalSecret": {
					Type:      "string",
					Internal:  true,
					Sensitive: true,
					Resolve: &resolver.ResolvePhase{
						With: []resolver.ProviderSource{
							{
								Provider: "parameter",
								Inputs: map[string]*resolver.ValueRef{
									"keys": {Literal: []any{"primaryToken", "sharedCredential"}},
								},
							},
						},
					},
				},
				"fallbackConsumer": {
					Type:    "string",
					Example: "leaked-fallback-example",
					Resolve: &resolver.ResolvePhase{
						With: []resolver.ProviderSource{
							{
								Provider: "parameter",
								Inputs: map[string]*resolver.ValueRef{
									"keys":    {Literal: []any{"aliasCredential", "sharedCredential"}},
									"default": {Literal: "leaked-fallback-default"},
								},
							},
						},
					},
				},
			},
			Workflow: &action.Workflow{
				Actions: map[string]*action.Action{
					"gateOnPublicSibling": {
						Description: "Triggered by shared credential",
						When:        whenCondition(`_.alphaPublic == "leaked-when-hint"`),
					},
					"gateOnTransitiveSibling": {
						Description: "Triggered by transitive overlapping credential",
						When:        whenCondition(`_.fallbackConsumer == "leaked-alias-hint"`),
					},
				},
			},
		},
	}

	runInfo, err := BuildRunCommand(sharedSol, "solution.yaml", "mycli")
	require.NoError(t, err)
	require.Len(t, runInfo.Parameters, 2)
	for _, p := range runInfo.Parameters {
		assert.True(t, p.Sensitive, "expected %s to be marked sensitive", p.Name)
		assert.Nil(t, p.Default)
		assert.Nil(t, p.Example)
	}
	assert.NotContains(t, runInfo.Command, "leaked")

	sharedUsage, err := BuildUsage(ctx, sharedSol, "solution.yaml", "mycli")
	require.NoError(t, err)
	require.Len(t, sharedUsage.Params, 2)
	for _, sp := range sharedUsage.Params {
		assert.True(t, sp.Sensitive, "expected %s to be marked sensitive", sp.Name)
		assert.Nil(t, sp.Default)
		assert.Nil(t, sp.Example)
		assert.Empty(t, sp.AllowedValues)
		if sp.Validation != nil {
			assert.Empty(t, sp.Validation.Enum)
			assert.Empty(t, sp.Validation.Patterns)
			assert.Empty(t, sp.Validation.NotPatterns)
		}
	}
	require.Len(t, sharedUsage.Actions, 2)
	for _, act := range sharedUsage.Actions {
		assert.NotContains(t, act.Command, "leaked")
	}

	// A public resolver falling back to `all: true` also consumes sibling
	// sensitive keys and becomes sensitive, while unrelated public parameters
	// remain unmasked.
	allFallbackSol := &solution.Solution{
		Metadata: solution.Metadata{Name: "all-fallback-sec-demo"},
		Spec: solution.Spec{
			Resolvers: map[string]*resolver.Resolver{
				"primarySecret": {
					Type:      "string",
					Sensitive: true,
					Resolve: &resolver.ResolvePhase{
						With: []resolver.ProviderSource{
							{
								Provider: "parameter",
								Inputs:   map[string]*resolver.ValueRef{"key": {Literal: "token"}},
							},
						},
					},
				},
				"backupReader": {
					Type:    "string",
					Example: "leaked-backup-example",
					Resolve: &resolver.ResolvePhase{
						With: []resolver.ProviderSource{
							{
								Provider: "parameter",
								Inputs:   map[string]*resolver.ValueRef{"key": {Literal: "backupToken"}},
							},
							{
								Provider: "parameter",
								Inputs:   map[string]*resolver.ValueRef{"all": {Literal: true}},
							},
						},
					},
				},
				"environment": {
					Type: "string",
					Resolve: &resolver.ResolvePhase{
						With: []resolver.ProviderSource{
							{
								Provider: "parameter",
								Inputs: map[string]*resolver.ValueRef{
									"key":     {Literal: "environment"},
									"default": {Literal: "dev"},
								},
							},
						},
					},
				},
			},
			Workflow: &action.Workflow{
				Actions: map[string]*action.Action{
					"gateBackup": {
						When: whenCondition(`_.backupReader == "leaked-backup-hint"`),
					},
				},
			},
		},
	}

	allUsage, err := BuildUsage(ctx, allFallbackSol, "solution.yaml", "mycli")
	require.NoError(t, err)
	allByName := make(map[string]ParamUsage, len(allUsage.Params))
	for _, p := range allUsage.Params {
		allByName[p.Name] = p
	}
	assert.True(t, allByName["backupToken"].Sensitive)
	assert.Nil(t, allByName["backupToken"].Example)
	assert.Empty(t, allByName["backupToken"].AllowedValues)
	assert.False(t, allByName["environment"].Sensitive)
	assert.Equal(t, "dev", allByName["environment"].Default)
	require.Len(t, allUsage.Actions, 1)
	assert.NotContains(t, allUsage.Actions[0].Command, "leaked-backup-hint")

	// A sensitive resolver with static `all: {expr: "true"}` or unresolved dynamic
	// `all: {expr: "_.captureAll"}` acts as a wildcard read and propagates
	// sensitivity across all parameter consumers.
	trueExpr := celexp.Expression("true")
	dynAllExpr := celexp.Expression("_.captureFlag")
	for _, allRef := range []*resolver.ValueRef{{Expr: &trueExpr}, {Expr: &dynAllExpr}} {
		exprAllSol := &solution.Solution{
			Metadata: solution.Metadata{Name: "expr-all-sec-demo"},
			Spec: solution.Spec{
				Resolvers: map[string]*resolver.Resolver{
					"captureFlag": {
						Type: "bool",
						Resolve: &resolver.ResolvePhase{
							With: []resolver.ProviderSource{
								{
									Provider: "static",
									Inputs:   map[string]*resolver.ValueRef{"value": {Literal: true}},
								},
							},
						},
					},
					"allSecrets": {
						Sensitive: true,
						Resolve: &resolver.ResolvePhase{
							With: []resolver.ProviderSource{
								{
									Provider: "parameter",
									Inputs:   map[string]*resolver.ValueRef{"all": allRef},
								},
							},
						},
					},
					"publicConsumer": {
						Type:    "string",
						Example: "leaked-expr-all-example",
						Resolve: &resolver.ResolvePhase{
							With: []resolver.ProviderSource{
								{
									Provider: "parameter",
									Inputs: map[string]*resolver.ValueRef{
										"key":     {Literal: "serviceToken"},
										"default": {Literal: "leaked-expr-all-default"},
									},
								},
							},
						},
						Validate: &resolver.ValidatePhase{
							With: []resolver.ProviderValidation{
								{
									Provider: "validation",
									Inputs: map[string]*resolver.ValueRef{
										"expression": {Literal: `__self in ["leaked-expr-all-default", "other"]`},
									},
								},
							},
						},
					},
				},
				Workflow: &action.Workflow{
					Actions: map[string]*action.Action{
						"gate": {
							When: whenCondition(`_.publicConsumer == "leaked-expr-all-hint"`),
						},
					},
				},
			},
		}

		exprUsage, exprErr := BuildUsage(ctx, exprAllSol, "solution.yaml", "mycli")
		require.NoError(t, exprErr)
		require.NotEmpty(t, exprUsage.Params)
		for _, p := range exprUsage.Params {
			assert.True(t, p.Sensitive, "expected %s to be marked sensitive", p.Name)
			assert.Nil(t, p.Default)
			assert.Nil(t, p.Example)
			assert.Empty(t, p.AllowedValues)
			assert.Nil(t, p.Validation)
		}
		require.Len(t, exprUsage.Actions, 1)
		assert.NotContains(t, exprUsage.Actions[0].Command, "leaked")
	}
}

func TestBuildUsage_TransformedResolverAndDisjointEnum(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	sol := &solution.Solution{
		Metadata: solution.Metadata{Name: "transform-demo"},
		Spec: solution.Spec{
			Resolvers: map[string]*resolver.Resolver{
				"rawRegions": {
					// Output is array after transform, while raw input is string!
					Type: "array",
					Resolve: &resolver.ResolvePhase{
						With: []resolver.ProviderSource{
							{
								Provider: "parameter",
								Inputs: map[string]*resolver.ValueRef{
									"key":  {Literal: "rawRegions"},
									"type": {Literal: "string"},
								},
							},
						},
					},
					Transform: &resolver.TransformPhase{
						With: []resolver.ProviderTransform{
							{Provider: "cel"},
						},
					},
					Validate: &resolver.ValidatePhase{
						With: []resolver.ProviderValidation{
							{
								Provider: "validation",
								Inputs: map[string]*resolver.ValueRef{
									"expression": {Literal: "size(__self) == 2"},
								},
							},
						},
					},
				},
				"disjointEnum": {
					Type: "string",
					Resolve: &resolver.ResolvePhase{
						With: []resolver.ProviderSource{
							{
								Provider: "parameter",
								Inputs:   map[string]*resolver.ValueRef{"key": {Literal: "disjointEnum"}},
							},
						},
					},
					Validate: &resolver.ValidatePhase{
						With: []resolver.ProviderValidation{
							{
								Provider: "validation",
								Inputs:   map[string]*resolver.ValueRef{"expression": {Literal: `__self in ["a", "b"]`}},
							},
							{
								Provider: "validation",
								Inputs:   map[string]*resolver.ValueRef{"expression": {Literal: `__self in ["c", "d"]`}},
							},
							{
								Provider: "validation",
								Inputs:   map[string]*resolver.ValueRef{"expression": {Literal: `__self in ["c"]`}},
							},
						},
					},
				},
			},
			Workflow: &action.Workflow{
				Actions: map[string]*action.Action{
					"run": {
						When: whenCondition(`_.rawRegions == "post-transform" || _.disjointEnum == "fallback"`),
					},
				},
			},
		},
	}

	usage, err := BuildUsage(ctx, sol, "solution.yaml", "scafctl")
	require.NoError(t, err)
	require.Len(t, usage.Params, 2)

	byName := make(map[string]ParamUsage, len(usage.Params))
	for _, p := range usage.Params {
		byName[p.Name] = p
	}

	// Transformed resolver uses pre-transform step type ("string"), skips post-transform validation and when-clause allowedValues.
	raw := byName["rawRegions"]
	assert.Equal(t, "string", raw.Type)
	assert.Nil(t, raw.Validation)
	assert.Empty(t, raw.AllowedValues)

	// Disjoint enum rules retain non-nil empty Enum slice rather than getting overwritten by the 3rd rule.
	disj := byName["disjointEnum"]
	require.NotNil(t, disj.Validation)
	assert.NotNil(t, disj.Validation.Enum)
	assert.Empty(t, disj.Validation.Enum)
}

func TestNormalizeECMA262Pattern(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		raw       string
		want      string
		wantOK    bool
		mustMatch []string
		mustFail  []string
	}{
		{
			name:      "portable pattern preserved verbatim",
			raw:       `^[a-z][a-z0-9-]{2,62}$`,
			want:      `^[a-z][a-z0-9-]{2,62}$`,
			wantOK:    true,
			mustMatch: []string{"orders-api", "abc"},
			mustFail:  []string{"ab", "Orders-Api"},
		},
		{
			name:      "shorthand escapes and non-capturing group preserved verbatim",
			raw:       `^v\d+\.\d+\.\d+(?:-[a-z0-9.]+)?$`,
			want:      `^v\d+\.\d+\.\d+(?:-[a-z0-9.]+)?$`,
			wantOK:    true,
			mustMatch: []string{"v1.2.3", "v0.1.0-rc.1"},
			mustFail:  []string{"1.2.3"},
		},
		{
			name:      "inline case-insensitive flag translated to character classes",
			raw:       `(?i)^prod$`,
			want:      `^[Pp][Rr][Oo][Dd]$`,
			wantOK:    true,
			mustMatch: []string{"prod", "PROD", "Prod"},
			mustFail:  []string{"dev", "prod2"},
		},
		{
			name:      "quantified multi-rune fold-case wrapped in non-capturing group",
			raw:       `^(?:(?i)ab)+$`,
			want:      `^(?:[Aa][Bb])+$`,
			wantOK:    true,
			mustMatch: []string{"ab", "ABab", "aBaB"},
			mustFail:  []string{"abb", "a"},
		},
		{
			name:      "RE2 text anchors translated to caret and dollar",
			raw:       `\A[a-z0-9]+\z`,
			want:      `^[0-9a-z]+$`,
			wantOK:    true,
			mustMatch: []string{"abc123"},
			mustFail:  []string{"abc\n"},
		},
		{
			name:      "dot-all flag translated to [\\s\\S]",
			raw:       `(?s)^header.*footer$`,
			want:      `^header[\s\S]*footer$`,
			wantOK:    true,
			mustMatch: []string{"header\nbody\nfooter"},
			mustFail:  []string{"header-only"},
		},
		{
			name:      "Python named capture translated to standard capture",
			raw:       `^(?P<env>dev|prod)$`,
			want:      `^(dev|prod)$`,
			wantOK:    true,
			mustMatch: []string{"dev", "prod"},
			mustFail:  []string{"staging"},
		},
		{
			name:      "POSIX character classes translated to portable ranges",
			raw:       `^[[:lower:]][[:digit:]]+$`,
			want:      `^[a-z][0-9]+$`,
			wantOK:    true,
			mustMatch: []string{"a1", "z99"},
			mustFail:  []string{"A1", "a"},
		},
		{
			name:      "invalid Unicode-mode identity escape and lone braces normalized",
			raw:       `^foo\_bar{tag}$`,
			want:      `^foo_bar\{tag\}$`,
			wantOK:    true,
			mustMatch: []string{"foo_bar{tag}"},
			mustFail:  []string{"foo-bar{tag}"},
		},
		{
			name:      "RE2 whitespace shorthand expanded to exact ASCII whitespace class",
			raw:       `^\s$`,
			want:      `^[\t\n\f\r ]$`,
			wantOK:    true,
			mustMatch: []string{" ", "\t", "\n", "\r", "\f"},
			mustFail:  []string{"\u00a0", "\v", "a"},
		},
		{
			name:      "RE2 negated whitespace shorthand accepts non-breaking space and vertical tab",
			raw:       `^\S+$`,
			want:      `^[^\t\n\f\r ]+$`,
			wantOK:    true,
			mustMatch: []string{"\u00a0", "\v", "token"},
			mustFail:  []string{" ", "\t", "a b"},
		},
		{
			name:      "RE2 dot normalized to match carriage return and Unicode line separators",
			raw:       `^.$`,
			want:      `^[^\n]$`,
			wantOK:    true,
			mustMatch: []string{"a", "\r", "\u2028", "\u2029"},
			mustFail:  []string{"\n", ""},
		},
		{
			name:   "multiline anchors omitted",
			raw:    `(?m)^line$`,
			wantOK: false,
		},
		{
			name:   "astral character class omitted",
			raw:    `^[\x{1F600}]$`,
			wantOK: false,
		},
		{
			name:   "empty flag-only pattern omitted",
			raw:    `(?i)`,
			wantOK: false,
		},
		{
			name:   "invalid Go regex omitted",
			raw:    `[unclosed`,
			wantOK: false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, ok := normalizeECMA262Pattern(tc.raw)
			assert.Equal(t, tc.wantOK, ok)
			if !tc.wantOK {
				assert.Empty(t, got)
				return
			}
			assert.Equal(t, tc.want, got)

			origRE, err := regexp.Compile(tc.raw)
			require.NoError(t, err)
			gotRE, err := regexp.Compile(got)
			require.NoError(t, err)

			for _, sample := range tc.mustMatch {
				assert.True(t, origRE.MatchString(sample), "orig should match %q", sample)
				assert.True(t, gotRE.MatchString(sample), "translated should match %q", sample)
			}
			for _, sample := range tc.mustFail {
				assert.False(t, origRE.MatchString(sample), "orig should reject %q", sample)
				assert.False(t, gotRE.MatchString(sample), "translated should reject %q", sample)
			}
		})
	}

	t.Run("ECMAScript RegExp engine parity", func(t *testing.T) {
		t.Parallel()
		if _, err := exec.LookPath("node"); err != nil {
			t.Skip("node not found on PATH; skipping ECMAScript engine check")
		}

		type jsVector struct {
			Name      string   `json:"name"`
			Pattern   string   `json:"pattern"`
			MustMatch []string `json:"mustMatch"`
			MustFail  []string `json:"mustFail"`
		}

		vectors := make([]jsVector, 0, len(tests))
		for _, tc := range tests {
			if !tc.wantOK {
				continue
			}
			got, ok := normalizeECMA262Pattern(tc.raw)
			require.True(t, ok)
			vectors = append(vectors, jsVector{
				Name:      tc.name,
				Pattern:   got,
				MustMatch: tc.mustMatch,
				MustFail:  tc.mustFail,
			})
		}

		payload, err := json.Marshal(vectors)
		require.NoError(t, err)

		const jsHarness = `
const fs = require("fs");
const vectors = JSON.parse(fs.readFileSync(0, "utf8"));
const failures = [];
for (const v of vectors) {
  for (const flags of ["", "u"]) {
    let re;
    try {
      re = new RegExp(v.pattern, flags);
    } catch (err) {
      failures.push(v.name + " [flags=" + flags + "] compile failed: " + err.message);
      continue;
    }
    for (const s of v.mustMatch || []) {
      if (!re.test(s)) {
        failures.push(v.name + " [flags=" + flags + "] failed to match " + JSON.stringify(s));
      }
    }
    for (const s of v.mustFail || []) {
      if (re.test(s)) {
        failures.push(v.name + " [flags=" + flags + "] unexpectedly matched " + JSON.stringify(s));
      }
    }
  }
}
if (failures.length > 0) {
  process.stderr.write(failures.join("\n") + "\n");
  process.exit(1);
}
`
		cmd := exec.CommandContext(t.Context(), "node", "-e", jsHarness)
		cmd.Stdin = bytes.NewReader(payload)
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		require.NoError(t, cmd.Run(), "ECMAScript RegExp mismatches:\n%s", stderr.String())
	})
}

func TestCanonicalNumericKey(t *testing.T) {
	t.Parallel()

	assert.NotEqual(t, enumValueKey(int64(1)), enumValueKey(int64(10)))
	assert.NotEqual(t, enumValueKey(int64(10)), enumValueKey(int64(100)))
	assert.Equal(t, enumValueKey(int64(10)), enumValueKey(float64(10.0)))
	assert.Equal(t, enumValueKey(int64(0)), enumValueKey(math.Copysign(0, -1)))
	assert.NotEqual(t, enumValueKey(int64(9007199254740992)), enumValueKey(int64(9007199254740993)))
}

func TestUsageInfo_SchemaIntrospectionAndHumaDoNotPanic(t *testing.T) {
	t.Parallel()

	info, err := schema.IntrospectType(UsageInfo{})
	require.NoError(t, err)
	require.NotNil(t, info)

	reg := huma.NewMapRegistry("#/components/schemas/", huma.DefaultSchemaNamer)
	require.NotPanics(t, func() {
		s := reg.Schema(reflect.TypeOf(UsageInfo{}), false, "UsageInfo")
		require.NotNil(t, s)
	})
}
