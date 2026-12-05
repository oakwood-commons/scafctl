// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package formschema_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Masterminds/semver/v3"
	"github.com/oakwood-commons/scafctl/pkg/action"
	"github.com/oakwood-commons/scafctl/pkg/celexp"
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/resolver"
	"github.com/oakwood-commons/scafctl/pkg/schema"
	"github.com/oakwood-commons/scafctl/pkg/schema/formschema"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/solution/inspect"
	"github.com/oakwood-commons/scafctl/pkg/spec"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMapParamType(t *testing.T) {
	t.Parallel()

	tests := []struct {
		input      string
		wantType   string
		wantFormat string
	}{
		{input: "", wantType: "string", wantFormat: ""},
		{input: "string", wantType: "string", wantFormat: ""},
		{input: "STRING", wantType: "string", wantFormat: ""},
		{input: "int", wantType: "integer", wantFormat: ""},
		{input: "integer", wantType: "integer", wantFormat: ""},
		{input: "float", wantType: "number", wantFormat: ""},
		{input: "number", wantType: "number", wantFormat: ""},
		{input: "bool", wantType: "boolean", wantFormat: ""},
		{input: "boolean", wantType: "boolean", wantFormat: ""},
		{input: "array", wantType: "array", wantFormat: ""},
		{input: "object", wantType: "object", wantFormat: ""},
		{input: "map", wantType: "object", wantFormat: ""},
		{input: "time", wantType: "string", wantFormat: "date-time"},
		{input: "timestamp", wantType: "string", wantFormat: "date-time"},
		{input: "datetime", wantType: "string", wantFormat: "date-time"},
		{input: "duration", wantType: "string", wantFormat: ""},
		{input: "any", wantType: "string", wantFormat: ""},
		{input: "unknown-custom", wantType: "string", wantFormat: ""},
	}

	for _, tc := range tests {
		t.Run("type_"+tc.input, func(t *testing.T) {
			t.Parallel()
			gotType, gotFormat := formschema.MapParamType(tc.input)
			assert.Equal(t, tc.wantType, gotType)
			assert.Equal(t, tc.wantFormat, gotFormat)
		})
	}
}

func sampleFullSolution() *solution.Solution {
	ver := semver.MustParse("1.2.0")
	envExpr := celexp.Expression(`_.environment == "prod"`)
	deployExpr := celexp.Expression(`_.deployTarget + ":" + string(_.replicas)`)
	internalExpr := celexp.Expression(`_.internalToken`)

	return &solution.Solution{
		Metadata: solution.Metadata{
			Name:        "cloud-service",
			DisplayName: "Cloud Service Provisioner",
			Version:     ver,
			Description: "Provisions a managed service",
			Usage: &spec.Usage{
				Synopsis: "Create and deploy a managed cloud service",
			},
		},
		Spec: solution.Spec{
			Resolvers: map[string]*resolver.Resolver{
				"serviceName": {
					Type:        spec.TypeString,
					DisplayName: "Service Name",
					Description: "DNS-safe service identifier",
					Example:     "billing-api",
					Resolve: &resolver.ResolvePhase{
						With: []resolver.ProviderSource{
							{
								Provider: "parameter",
								Inputs:   map[string]*resolver.ValueRef{"key": {Literal: "serviceName"}},
							},
						},
					},
					Validate: &resolver.ValidatePhase{
						With: []resolver.ProviderValidation{
							{
								Provider: "validation",
								Inputs: map[string]*resolver.ValueRef{
									"match":      {Literal: "^[a-z][a-z0-9-]*$"},
									"notMatch":   {Literal: "--"},
									"expression": {Literal: "size(__self) >= 3 && size(__self) <= 63"},
								},
							},
						},
					},
				},
				"environment": {
					Type:        spec.TypeString,
					Description: "Target deployment environment",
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
					Validate: &resolver.ValidatePhase{
						With: []resolver.ProviderValidation{
							{
								Provider: "validation",
								Inputs: map[string]*resolver.ValueRef{
									"expression": {Literal: `__self in ["dev", "staging", "prod"]`},
								},
							},
						},
					},
				},
				"replicas": {
					Type:        spec.TypeInt,
					Description: "Desired replica count",
					Resolve: &resolver.ResolvePhase{
						With: []resolver.ProviderSource{
							{
								Provider: "parameter",
								Inputs: map[string]*resolver.ValueRef{
									"key":     {Literal: "replicas"},
									"default": {Literal: 2},
								},
							},
						},
					},
					Validate: &resolver.ValidatePhase{
						With: []resolver.ProviderValidation{
							{
								Provider: "validation",
								Inputs: map[string]*resolver.ValueRef{
									"expression": {Literal: "__self >= 1 && __self <= 20"},
								},
							},
						},
					},
				},
				"cpuLimit": {
					Type:        spec.TypeFloat,
					Description: "CPU core limit",
					Example:     1.5,
					Resolve: &resolver.ResolvePhase{
						With: []resolver.ProviderSource{
							{
								Provider: "parameter",
								Inputs: map[string]*resolver.ValueRef{
									"key":     {Literal: "cpuLimit"},
									"default": {Literal: 0.5},
								},
							},
						},
					},
					Validate: &resolver.ValidatePhase{
						With: []resolver.ProviderValidation{
							{
								Provider: "validation",
								Inputs: map[string]*resolver.ValueRef{
									"expression": {Literal: "__self > 0.1 && __self <= 8.0"},
								},
							},
						},
					},
				},
				"enableTLS": {
					Type:        spec.TypeBool,
					Description: "Enable mutual TLS",
					Resolve: &resolver.ResolvePhase{
						With: []resolver.ProviderSource{
							{
								Provider: "parameter",
								Inputs: map[string]*resolver.ValueRef{
									"key":     {Literal: "enableTLS"},
									"default": {Literal: true},
								},
							},
						},
					},
				},
				"regions": {
					Type:        spec.TypeArray,
					Description: "Target regions",
					Resolve: &resolver.ResolvePhase{
						With: []resolver.ProviderSource{
							{
								Provider: "parameter",
								Inputs: map[string]*resolver.ValueRef{
									"key":     {Literal: "regions"},
									"default": {Literal: []any{"us-east-1"}},
								},
							},
						},
					},
					Validate: &resolver.ValidatePhase{
						With: []resolver.ProviderValidation{
							{
								Provider: "validation",
								Inputs: map[string]*resolver.ValueRef{
									"expression": {Literal: "size(__self) >= 1 && size(__self) <= 5"},
								},
							},
						},
					},
				},
				"labels": {
					Type:        spec.TypeObject,
					Description: "Resource metadata labels",
					Resolve: &resolver.ResolvePhase{
						With: []resolver.ProviderSource{
							{
								Provider: "parameter",
								Inputs: map[string]*resolver.ValueRef{
									"key":     {Literal: "labels"},
									"default": {Literal: map[string]any{}},
								},
							},
						},
					},
					Validate: &resolver.ValidatePhase{
						With: []resolver.ProviderValidation{
							{
								Provider: "validation",
								Inputs: map[string]*resolver.ValueRef{
									"expression": {Literal: "size(__self) <= 10"},
								},
							},
						},
					},
				},
				"apiSecret": {
					Type:        spec.TypeString,
					Description: "Service API secret",
					Sensitive:   true,
					Example:     "secret-example",
					Resolve: &resolver.ResolvePhase{
						With: []resolver.ProviderSource{
							{
								Provider: "parameter",
								Inputs:   map[string]*resolver.ValueRef{"key": {Literal: "apiSecret"}},
							},
						},
					},
				},
				"deployTarget": {
					Type:        spec.TypeString,
					Description: "Cluster target for explicit deploy",
					Resolve: &resolver.ResolvePhase{
						With: []resolver.ProviderSource{
							{
								Provider: "parameter",
								Inputs: map[string]*resolver.ValueRef{
									"key":     {Literal: "deployTarget"},
									"default": {Literal: "cluster-a"},
								},
							},
						},
					},
				},
				"internalToken": {
					Type:        spec.TypeString,
					Internal:    true,
					Description: "Internal diagnostics token",
					Resolve: &resolver.ResolvePhase{
						With: []resolver.ProviderSource{
							{
								Provider: "parameter",
								Inputs: map[string]*resolver.ValueRef{
									"key":     {Literal: "internalToken"},
									"default": {Literal: "none"},
								},
							},
						},
					},
				},
			},
			Workflow: &action.Workflow{
				Actions: map[string]*action.Action{
					"provision": {
						Description: "Provision base resources",
						Inputs: map[string]*spec.ValueRef{
							"name":    {Resolver: new("serviceName")},
							"env":     {Resolver: new("environment")},
							"cpu":     {Resolver: new("cpuLimit")},
							"tls":     {Resolver: new("enableTLS")},
							"regions": {Resolver: new("regions")},
							"labels":  {Resolver: new("labels")},
							"secret":  {Resolver: new("apiSecret")},
							"tok":     {Expr: &internalExpr},
						},
					},
					"auditProd": {
						Description: "Emit production audit event",
						When:        &spec.Condition{Expr: &envExpr},
						Inputs: map[string]*spec.ValueRef{
							"name": {Resolver: new("serviceName")},
						},
					},
					"deploy": {
						Alias:       "d",
						Description: "Deploy service workload to target cluster",
						Explicit:    true,
						Inputs: map[string]*spec.ValueRef{
							"msg": {Expr: &deployExpr},
						},
					},
				},
			},
		},
	}
}

func TestFromSolution_DefaultAndActionScoping(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	sol := sampleFullSolution()

	doc, err := formschema.FromSolution(ctx, sol, formschema.WithSchemaID("https://example.com/schemas/cloud-service.json"))
	require.NoError(t, err)

	assert.Equal(t, formschema.Draft202012URI, doc["$schema"])
	assert.Equal(t, "https://example.com/schemas/cloud-service.json", doc["$id"])
	assert.Equal(t, "Cloud Service Provisioner", doc["title"])
	assert.Equal(t, "Create and deploy a managed cloud service", doc["description"])
	assert.Equal(t, "object", doc["type"])
	assert.Equal(t, []any{"apiSecret", "serviceName"}, doc["required"])

	props, ok := doc["properties"].(map[string]any)
	require.True(t, ok)

	// Optional explicit-only deployTarget and internalToken are excluded by default.
	assert.NotContains(t, props, "deployTarget")
	assert.NotContains(t, props, "internalToken")

	svcProp := props["serviceName"].(map[string]any)
	assert.Equal(t, "string", svcProp["type"])
	assert.Equal(t, "Service Name", svcProp["title"])
	assert.Equal(t, "DNS-safe service identifier", svcProp["description"])
	assert.Equal(t, []any{"billing-api"}, svcProp["examples"])
	assert.Equal(t, "^[a-z][a-z0-9-]*$", svcProp["pattern"])
	assert.Equal(t, map[string]any{"pattern": "--"}, svcProp["not"])
	assert.Equal(t, 3, svcProp["minLength"])
	assert.Equal(t, 63, svcProp["maxLength"])

	envProp := props["environment"].(map[string]any)
	assert.Equal(t, "string", envProp["type"])
	assert.Equal(t, "dev", envProp["default"])
	assert.Equal(t, []any{"dev", "prod", "staging"}, envProp["enum"])

	cpuProp := props["cpuLimit"].(map[string]any)
	assert.Equal(t, "number", cpuProp["type"])
	assert.Equal(t, 0.5, cpuProp["default"])
	assert.Equal(t, []any{1.5}, cpuProp["examples"])
	assert.Equal(t, 0.1, cpuProp["exclusiveMinimum"])
	assert.Equal(t, int64(8), cpuProp["maximum"])

	tlsProp := props["enableTLS"].(map[string]any)
	assert.Equal(t, "boolean", tlsProp["type"])
	assert.Equal(t, true, tlsProp["default"])

	regProp := props["regions"].(map[string]any)
	assert.Equal(t, "array", regProp["type"])
	assert.Equal(t, map[string]any{"type": "string"}, regProp["items"])
	assert.Equal(t, 1, regProp["minItems"])
	assert.Equal(t, 5, regProp["maxItems"])

	lblProp := props["labels"].(map[string]any)
	assert.Equal(t, "object", lblProp["type"])
	assert.Equal(t, 10, lblProp["maxProperties"])

	secProp := props["apiSecret"].(map[string]any)
	assert.Equal(t, "string", secProp["type"])
	assert.Equal(t, "password", secProp["format"])
	assert.Equal(t, true, secProp["writeOnly"])
	assert.NotContains(t, secProp, "default")
	assert.NotContains(t, secProp, "examples")
	assert.NotContains(t, secProp, "enum")

	// Generated schema must compile and validate payloads via schema.ValidateDataAgainstSchema.
	schemaBytes, err := json.Marshal(doc)
	require.NoError(t, err)

	validPayload := map[string]any{
		"serviceName": "orders-api",
		"apiSecret":   "s3cr3t",
		"environment": "staging",
		"cpuLimit":    2.0,
		"enableTLS":   false,
		"regions":     []any{"us-east-1", "eu-west-1"},
		"labels":      map[string]any{"team": "platform"},
	}
	violations, err := schema.ValidateDataAgainstSchema(schemaBytes, validPayload)
	require.NoError(t, err)
	assert.Empty(t, violations)

	invalidPayload := map[string]any{
		"serviceName": "a--b",
		"environment": "invalid-env",
	}
	violations, err = schema.ValidateDataAgainstSchema(schemaBytes, invalidPayload)
	require.NoError(t, err)
	assert.NotEmpty(t, violations)

	// Scoped to explicit action alias "d" -> only deployTarget and replicas!
	deployDoc, err := formschema.FromSolution(ctx, sol, formschema.WithAction("d"))
	require.NoError(t, err)
	assert.Equal(t, "Deploy service workload to target cluster", deployDoc["description"])
	assert.NotContains(t, deployDoc, "required")
	deployProps := deployDoc["properties"].(map[string]any)
	assert.Len(t, deployProps, 2)
	assert.Contains(t, deployProps, "deployTarget")
	assert.Contains(t, deployProps, "replicas")
	repProp := deployProps["replicas"].(map[string]any)
	assert.Equal(t, "integer", repProp["type"])
	assert.Equal(t, int64(1), repProp["minimum"])
	assert.Equal(t, int64(20), repProp["maximum"])

	// WithIncludeInternal(true) includes internalToken and explicit params.
	allDoc, err := formschema.FromSolution(ctx, sol, formschema.WithIncludeInternal(true))
	require.NoError(t, err)
	allProps := allDoc["properties"].(map[string]any)
	assert.Contains(t, allProps, "internalToken")
	assert.Contains(t, allProps, "deployTarget")
}

func TestFromSolution_DeterminismAndErrors(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	sol := sampleFullSolution()

	baseline, err := formschema.FromSolution(ctx, sol)
	require.NoError(t, err)
	baselineBytes, err := json.MarshalIndent(baseline, "", "  ")
	require.NoError(t, err)

	for range 50 {
		next, nErr := formschema.FromSolution(ctx, sol)
		require.NoError(t, nErr)
		nextBytes, mErr := json.MarshalIndent(next, "", "  ")
		require.NoError(t, mErr)
		assert.Equal(t, string(baselineBytes), string(nextBytes))
	}

	_, err = formschema.FromSolution(ctx, nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "solution cannot be nil")

	_, err = formschema.FromUsage(nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "usage info cannot be nil")

	canceledCtx, cancel := context.WithCancel(ctx)
	cancel()
	_, err = formschema.FromSolution(canceledCtx, sol)
	require.ErrorIs(t, err, context.Canceled)

	_, err = formschema.FromSolution(ctx, sol, formschema.WithAction("nonexistent"))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "not found in workflow")
}

func TestFromParams_EdgeCasesAndArrayInference(t *testing.T) {
	t.Parallel()

	params := []inspect.ParamUsage{
		{Name: ""},
		{
			Name:     "ports",
			Type:     "array",
			Default:  []any{80, 443},
			Required: true,
		},
		{
			Name:    "mixed",
			Type:    "array",
			Default: []any{"a", true},
		},
		{
			Name:    "numMix",
			Type:    "array",
			Example: []any{1, 2.5},
		},
		{
			Name:          "mode",
			Type:          "string",
			AllowedValues: []any{"advisory-only"},
			Validation: &inspect.ParamValidation{
				Enum:        []any{"fast", "safe", "fast"},
				Patterns:    []string{"^[a-z]+$", "^[a-z]{4}$"},
				NotPatterns: []string{"^bad$", "^worse$"},
			},
		},
		{
			Name:     "ports",
			Type:     "array",
			Required: true,
		},
	}

	doc, err := formschema.FromParams(
		params,
		formschema.WithTitle("Missing Parameters"),
		formschema.WithDescription("Provide required runtime parameters"),
	)
	require.NoError(t, err)
	assert.Equal(t, "Missing Parameters", doc["title"])
	assert.Equal(t, "Provide required runtime parameters", doc["description"])
	assert.Equal(t, []any{"ports"}, doc["required"])

	props := doc["properties"].(map[string]any)
	assert.Equal(t, map[string]any{"type": "integer"}, props["ports"].(map[string]any)["items"])
	assert.Equal(t, map[string]any{}, props["mixed"].(map[string]any)["items"])
	assert.Equal(t, map[string]any{"type": "number"}, props["numMix"].(map[string]any)["items"])

	modeProp := props["mode"].(map[string]any)
	assert.Equal(t, []any{"fast", "safe"}, modeProp["enum"])
	allOf, ok := modeProp["allOf"].([]any)
	require.True(t, ok)
	assert.Len(t, allOf, 4)

	// Cover slice element inference for booleans, objects, nested arrays, []string defaults, and struct fallback.
	type customMeta struct {
		Tag string `json:"tag"`
	}
	extraDoc, err := formschema.FromUsage(&inspect.UsageInfo{
		Name: "fallback-name",
		Actions: []inspect.ActionUsage{
			{Name: "run", Description: "Fallback action synopsis"},
		},
		Params: []inspect.ParamUsage{
			{Name: "flags", Type: "array", Default: []bool{true, false}},
			{Name: "objs", Type: "array", Default: []any{map[string]any{"k": "v"}}},
			{Name: "matrix", Type: "array", Default: []any{[]any{"x"}}},
			{Name: "strList", Type: "array", Default: []string{"one", "two"}},
			{Name: "meta", Type: "object", Default: customMeta{Tag: "v1"}},
			{Name: "createdAt", Type: "timestamp"},
		},
	}, formschema.WithOverrides(map[string]any{
		"properties": map[string]any{
			"flags": map[string]any{
				"ui:options": map[string]any{
					"presets": []any{map[string]any{"label": "default"}},
				},
			},
			"newVirtualField": map[string]any{
				"type":      "string",
				"ui:widget": "textarea",
			},
		},
	}))
	require.NoError(t, err)
	assert.Equal(t, "fallback-name", extraDoc["title"])
	assert.Equal(t, "Fallback action synopsis", extraDoc["description"])
	extraProps := extraDoc["properties"].(map[string]any)
	assert.Equal(t, map[string]any{"type": "boolean"}, extraProps["flags"].(map[string]any)["items"])
	assert.Equal(t, map[string]any{"type": "object"}, extraProps["objs"].(map[string]any)["items"])
	assert.Equal(t, map[string]any{"type": "array"}, extraProps["matrix"].(map[string]any)["items"])
	assert.Equal(t, []any{"one", "two"}, extraProps["strList"].(map[string]any)["default"])
	assert.Equal(t, map[string]any{"tag": "v1"}, extraProps["meta"].(map[string]any)["default"])
	assert.Equal(t, "date-time", extraProps["createdAt"].(map[string]any)["format"])
	assert.Contains(t, extraProps, "newVirtualField")
}

func TestFromSolution_ParameterTypesExampleAndUntypedInference(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	// Load the real examples/providers/parameter-types.yaml solution and verify
	// every generated default conforms to its inferred JSON Schema type.
	examplePath := filepath.Join("..", "..", "..", "examples", "providers", "parameter-types.yaml")
	sol, err := inspect.LoadSolution(ctx, examplePath)
	require.NoError(t, err)

	doc, err := formschema.FromSolution(ctx, sol)
	require.NoError(t, err)

	props := doc["properties"].(map[string]any)
	assert.Equal(t, "integer", props["port"].(map[string]any)["type"])
	assert.Equal(t, 8080, props["port"].(map[string]any)["default"])

	regProp := props["regions"].(map[string]any)
	assert.Equal(t, "array", regProp["type"])
	assert.Equal(t, []any{"us-east-1"}, regProp["default"])

	// Build an instance from all emitted defaults and validate against the schema itself.
	defaultInstance := make(map[string]any, len(props))
	for name, rawProp := range props {
		pMap := rawProp.(map[string]any)
		if def, hasDef := pMap["default"]; hasDef {
			defaultInstance[name] = def
		}
	}
	schemaBytes, err := json.Marshal(doc)
	require.NoError(t, err)
	violations, err := schema.ValidateDataAgainstSchema(schemaBytes, defaultInstance)
	require.NoError(t, err)
	assert.Empty(t, violations, "emitted defaults must conform to generated schema")

	// Also verify untyped inference from enum, numeric bounds, and disjoint validation enum.
	minVal := 1.0
	maxVal := 10.0
	untypedDoc, err := formschema.FromParams([]inspect.ParamUsage{
		{
			Name: "enumInt",
			Validation: &inspect.ParamValidation{
				Enum: []any{1, 2, 3},
			},
		},
		{
			Name: "boundedNum",
			Validation: &inspect.ParamValidation{
				Minimum: &minVal,
				Maximum: &maxVal,
			},
		},
		{
			Name:          "disjoint",
			Type:          "string",
			AllowedValues: []any{"should-not-use"},
			Validation: &inspect.ParamValidation{
				Enum: []any{},
			},
		},
	})
	require.NoError(t, err)
	uProps := untypedDoc["properties"].(map[string]any)
	assert.Equal(t, "integer", uProps["enumInt"].(map[string]any)["type"])
	assert.Equal(t, "number", uProps["boundedNum"].(map[string]any)["type"])
	assert.Equal(t, int64(1), uProps["boundedNum"].(map[string]any)["minimum"])
	assert.NotContains(t, uProps["disjoint"].(map[string]any), "enum")

	// Workflow when-clause AllowedValues remain advisory metadata and must not
	// emit a restrictive JSON Schema enum that rejects valid defaults.
	t.Run("workflow when-clause hints do not restrict schema enum", func(t *testing.T) {
		t.Parallel()
		ver := semver.MustParse("1.0.0")
		prodGate := celexp.Expression(`_.environment == "prod"`)
		baseRef := celexp.Expression(`_.environment`)
		solWithHint := &solution.Solution{
			Metadata: solution.Metadata{Name: "when-hint-demo", Version: ver},
			Spec: solution.Spec{
				Resolvers: map[string]*resolver.Resolver{
					"environment": {
						Type: spec.TypeString,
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
						"deploy": {
							Inputs: map[string]*spec.ValueRef{"env": {Expr: &baseRef}},
						},
						"notifyProd": {
							When:   &spec.Condition{Expr: &prodGate},
							Inputs: map[string]*spec.ValueRef{"env": {Expr: &baseRef}},
						},
					},
				},
			},
		}

		usage, uErr := inspect.BuildUsage(ctx, solWithHint, "", "scafctl")
		require.NoError(t, uErr)
		require.Len(t, usage.Params, 1)
		assert.Equal(t, []any{"prod"}, usage.Params[0].AllowedValues)

		hintDoc, sErr := formschema.FromSolution(ctx, solWithHint)
		require.NoError(t, sErr)
		envProp := hintDoc["properties"].(map[string]any)["environment"].(map[string]any)
		assert.Equal(t, "dev", envProp["default"])
		assert.NotContains(t, envProp, "enum")

		hintSchemaBytes, mErr := json.Marshal(hintDoc)
		require.NoError(t, mErr)
		v, vErr := schema.ValidateDataAgainstSchema(hintSchemaBytes, map[string]any{"environment": "dev"})
		require.NoError(t, vErr)
		assert.Empty(t, v)
	})

	// Duplicate CLI parameter names aggregate sensitivity and constraints across
	// every consumer regardless of resolver sort order.
	t.Run("duplicate parameter names aggregate sensitivity and suppress literal annotations", func(t *testing.T) {
		t.Parallel()
		ver := semver.MustParse("1.0.0")
		comboExpr := celexp.Expression(`_.alphaPublic + ":" + _.zetaCredential`)
		dupSol := &solution.Solution{
			Metadata: solution.Metadata{Name: "dup-param-demo", Version: ver},
			Spec: solution.Spec{
				Resolvers: map[string]*resolver.Resolver{
					"alphaPublic": {
						Type:        spec.TypeString,
						Example:     "leaked-example",
						Description: "Shared credential parameter",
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
										"expression": {Literal: `__self in ["leaked-default", "other"] && size(__self) >= 8`},
									},
								},
							},
						},
					},
					"zetaCredential": {
						Type:        spec.TypeString,
						DisplayName: "Shared Credential",
						Sensitive:   true,
						Resolve: &resolver.ResolvePhase{
							With: []resolver.ProviderSource{
								{
									Provider: "parameter",
									Inputs: map[string]*resolver.ValueRef{
										"key": {Literal: "sharedCredential"},
									},
								},
							},
						},
						Validate: &resolver.ValidatePhase{
							With: []resolver.ProviderValidation{
								{
									Provider: "validation",
									Inputs: map[string]*resolver.ValueRef{
										"expression": {Literal: `size(__self) <= 64`},
									},
								},
							},
						},
					},
				},
				Workflow: &action.Workflow{
					Actions: map[string]*action.Action{
						"run": {
							Inputs: map[string]*spec.ValueRef{"msg": {Expr: &comboExpr}},
						},
					},
				},
			},
		}

		dupDoc, dErr := formschema.FromSolution(ctx, dupSol)
		require.NoError(t, dErr)
		assert.Equal(t, []any{"sharedCredential"}, dupDoc["required"])
		credProp := dupDoc["properties"].(map[string]any)["sharedCredential"].(map[string]any)
		assert.Equal(t, "password", credProp["format"])
		assert.Equal(t, true, credProp["writeOnly"])
		assert.Equal(t, "Shared Credential", credProp["title"])
		assert.Equal(t, "Shared credential parameter", credProp["description"])
		assert.Equal(t, 8, credProp["minLength"])
		assert.Equal(t, 64, credProp["maxLength"])
		assert.NotContains(t, credProp, "default")
		assert.NotContains(t, credProp, "examples")
		assert.NotContains(t, credProp, "enum")
		assert.NotContains(t, credProp, "pattern")
		assert.NotContains(t, credProp, "not")

		// Caller-supplied ParamUsage metadata with Sensitive: true also strips
		// Patterns, NotPatterns, and numeric value bounds even when passed directly
		// to FromParams.
		minSecretLen := 12
		pinVal := 1234.0
		callerSensDoc, cErr := formschema.FromParams([]inspect.ParamUsage{
			{
				Name:    "callerSecret",
				Type:    "string",
				Default: "leaked",
				Example: "leaked-ex",
				Validation: &inspect.ParamValidation{
					Patterns:    []string{`^secret-prefix-`},
					NotPatterns: []string{`^old-secret-`},
					Enum:        []any{"secret-prefix-1"},
					MinSize:     &minSecretLen,
				},
			},
			{
				Name:      "callerSecret",
				Sensitive: true,
			},
			{
				Name:      "callerPin",
				Type:      "integer",
				Sensitive: true,
				Validation: &inspect.ParamValidation{
					Minimum:          &pinVal,
					Maximum:          &pinVal,
					ExclusiveMinimum: &pinVal,
					ExclusiveMaximum: &pinVal,
				},
			},
		})
		require.NoError(t, cErr)
		callerSecretProp := callerSensDoc["properties"].(map[string]any)["callerSecret"].(map[string]any)
		assert.Equal(t, "password", callerSecretProp["format"])
		assert.Equal(t, true, callerSecretProp["writeOnly"])
		assert.Equal(t, 12, callerSecretProp["minLength"])
		assert.NotContains(t, callerSecretProp, "pattern")
		assert.NotContains(t, callerSecretProp, "not")
		assert.NotContains(t, callerSecretProp, "allOf")
		assert.NotContains(t, callerSecretProp, "enum")
		assert.NotContains(t, callerSecretProp, "default")
		assert.NotContains(t, callerSecretProp, "examples")

		callerPinProp := callerSensDoc["properties"].(map[string]any)["callerPin"].(map[string]any)
		assert.Equal(t, "integer", callerPinProp["type"])
		assert.Equal(t, "password", callerPinProp["format"])
		assert.Equal(t, true, callerPinProp["writeOnly"])
		assert.NotContains(t, callerPinProp, "minimum")
		assert.NotContains(t, callerPinProp, "maximum")
		assert.NotContains(t, callerPinProp, "exclusiveMinimum")
		assert.NotContains(t, callerPinProp, "exclusiveMaximum")

		// Non-sensitive duplicate parameters intersect numeric enums without zero-stripping bugs
		// and tighten numeric/pattern bounds across consumers.
		minA, exMinA, maxA, exMaxA := 1.0, 0.0, 100.0, 200.0
		minB, exMinB, maxB, exMaxB := 5.0, 2.0, 50.0, 80.0
		numDupDoc, nErr := formschema.FromParams([]inspect.ParamUsage{
			{
				Name: "tier",
				Validation: &inspect.ParamValidation{
					Enum:             []any{uint(1), 10, 100},
					Minimum:          &minA,
					ExclusiveMinimum: &exMinA,
					Maximum:          &maxA,
					ExclusiveMaximum: &exMaxA,
				},
			},
			{
				Name:    "tier",
				Type:    "integer",
				Default: 10,
				Example: 10,
				Validation: &inspect.ParamValidation{
					Enum:             []any{10.0, 0.0, 1.5},
					Minimum:          &minB,
					ExclusiveMinimum: &exMinB,
					Maximum:          &maxB,
					ExclusiveMaximum: &exMaxB,
				},
			},
			{
				Name: "slug",
				Type: "string",
				Validation: &inspect.ParamValidation{
					Patterns:    []string{"^[a-z]+$"},
					NotPatterns: []string{"^bad$"},
				},
			},
			{
				Name: "slug",
				Type: "string",
				Validation: &inspect.ParamValidation{
					Patterns:    []string{"^[a-z]+$", "^[a-z]{3,}$"},
					NotPatterns: []string{"^worse$"},
				},
			},
		})
		require.NoError(t, nErr)
		tierProp := numDupDoc["properties"].(map[string]any)["tier"].(map[string]any)
		assert.Equal(t, "integer", tierProp["type"])
		assert.Equal(t, []any{10}, tierProp["enum"])
		assert.Equal(t, int64(5), tierProp["minimum"])
		assert.Equal(t, int64(2), tierProp["exclusiveMinimum"])
		assert.Equal(t, int64(50), tierProp["maximum"])
		assert.Equal(t, int64(80), tierProp["exclusiveMaximum"])
		slugProp := numDupDoc["properties"].(map[string]any)["slug"].(map[string]any)
		assert.Len(t, slugProp["allOf"].([]any), 4)
	})

	// Heterogeneous validation enums emit a JSON Schema type union rather than
	// defaulting to "string", and large integer bounds above 2^53 do not round
	// down and reject valid values.
	t.Run("heterogeneous validation enums and large integer bounds", func(t *testing.T) {
		t.Parallel()
		ver := semver.MustParse("1.0.0")
		comboExpr := celexp.Expression(`string(_.autoToggle) + ":" + string(_.quotaLimit)`)
		hetSol := &solution.Solution{
			Metadata: solution.Metadata{Name: "het-enum-demo", Version: ver},
			Spec: solution.Spec{
				Resolvers: map[string]*resolver.Resolver{
					"autoToggle": {
						Type: spec.TypeAny,
						Resolve: &resolver.ResolvePhase{
							With: []resolver.ProviderSource{
								{
									Provider: "parameter",
									Inputs: map[string]*resolver.ValueRef{
										"key":     {Literal: "autoToggle"},
										"default": {Literal: "auto"},
									},
								},
							},
						},
						Validate: &resolver.ValidatePhase{
							With: []resolver.ProviderValidation{
								{
									Provider: "validation",
									Inputs: map[string]*resolver.ValueRef{
										"expression": {Literal: `__self in [true, "auto"]`},
									},
								},
							},
						},
					},
					"quotaLimit": {
						Type: spec.TypeInt,
						Resolve: &resolver.ResolvePhase{
							With: []resolver.ProviderSource{
								{
									Provider: "parameter",
									Inputs: map[string]*resolver.ValueRef{
										"key": {Literal: "quotaLimit"},
									},
								},
							},
						},
						Validate: &resolver.ValidatePhase{
							With: []resolver.ProviderValidation{
								{
									Provider: "validation",
									Inputs: map[string]*resolver.ValueRef{
										"expression": {Literal: `__self >= 1 && __self <= 9007199254740993`},
									},
								},
							},
						},
					},
				},
				Workflow: &action.Workflow{
					Actions: map[string]*action.Action{
						"run": {
							Inputs: map[string]*spec.ValueRef{"msg": {Expr: &comboExpr}},
						},
					},
				},
			},
		}

		hetDoc, hErr := formschema.FromSolution(ctx, hetSol)
		require.NoError(t, hErr)
		hProps := hetDoc["properties"].(map[string]any)

		toggleProp := hProps["autoToggle"].(map[string]any)
		assert.Equal(t, []any{"boolean", "string"}, toggleProp["type"])
		assert.Equal(t, "auto", toggleProp["default"])
		assert.Equal(t, []any{"auto", true}, toggleProp["enum"])

		quotaProp := hProps["quotaLimit"].(map[string]any)
		assert.Equal(t, "integer", quotaProp["type"])
		assert.Equal(t, int64(1), quotaProp["minimum"])
		assert.NotContains(t, quotaProp, "maximum")

		hetBytes, mErr := json.Marshal(hetDoc)
		require.NoError(t, mErr)

		// Both boolean true and string "auto" validate cleanly, as does 9007199254740993.
		vBool, err := schema.ValidateDataAgainstSchema(hetBytes, map[string]any{
			"autoToggle": true,
			"quotaLimit": int64(9007199254740993),
		})
		require.NoError(t, err)
		assert.Empty(t, vBool)

		vStr, err := schema.ValidateDataAgainstSchema(hetBytes, map[string]any{
			"autoToggle": "auto",
			"quotaLimit": 42,
		})
		require.NoError(t, err)
		assert.Empty(t, vStr)

		vBad, err := schema.ValidateDataAgainstSchema(hetBytes, map[string]any{
			"autoToggle": "other",
			"quotaLimit": 42,
		})
		require.NoError(t, err)
		assert.NotEmpty(t, vBad)

		// Also cover numeric+string+null union collapsing integer into number.
		unionDoc, uErr := formschema.FromParams([]inspect.ParamUsage{
			{
				Name:    "limit",
				Type:    "any",
				Default: 5,
				Example: nil,
				Validation: &inspect.ParamValidation{
					Enum: []any{nil, 1, 2.5, "unlimited"},
				},
			},
		})
		require.NoError(t, uErr)
		limitProp := unionDoc["properties"].(map[string]any)["limit"].(map[string]any)
		assert.Equal(t, []any{"null", "number", "string"}, limitProp["type"])
		assert.Equal(t, 5, limitProp["default"])
	})
}

func TestApplyOverrides_DeepMergeAndValidation(t *testing.T) {
	t.Parallel()

	baseSchema := func() map[string]any {
		return map[string]any{
			"$schema": formschema.Draft202012URI,
			"title":   "Original Title",
			"type":    "object",
			"properties": map[string]any{
				"env": map[string]any{
					"type":        "string",
					"default":     "dev",
					"description": "Original desc",
					"ui:props": map[string]any{
						"placeholder": "Select env",
						"clearable":   false,
					},
				},
				"token": map[string]any{
					"type":      "string",
					"format":    "password",
					"writeOnly": true,
				},
			},
		}
	}

	t.Run("deep merges UI extensions, replaces slices, deletes nil keys, and isolates caller memory", func(t *testing.T) {
		t.Parallel()
		doc := baseSchema()
		overrides := map[string]any{
			"title":    "Custom Portal Form",
			"ui:order": []any{"env", "token", "*"},
			"properties": map[string]any{
				"env": map[string]any{
					"ui:widget":      "radio",
					"ui:description": "Pick target environment",
					"default":        nil,
					"ui:props": map[string]any{
						"clearable": true,
						"inline":    true,
					},
				},
				"token": map[string]any{
					"ui:hidden": true,
				},
			},
		}

		require.NoError(t, formschema.ApplyOverrides(doc, overrides))
		assert.Equal(t, "Custom Portal Form", doc["title"])
		assert.Equal(t, []any{"env", "token", "*"}, doc["ui:order"])

		props := doc["properties"].(map[string]any)
		envProp := props["env"].(map[string]any)
		assert.Equal(t, "string", envProp["type"])
		assert.Equal(t, "radio", envProp["ui:widget"])
		assert.Equal(t, "Pick target environment", envProp["ui:description"])
		assert.NotContains(t, envProp, "default")
		assert.Equal(t, map[string]any{
			"placeholder": "Select env",
			"clearable":   true,
			"inline":      true,
		}, envProp["ui:props"])

		tokProp := props["token"].(map[string]any)
		assert.Equal(t, true, tokProp["ui:hidden"])
		assert.Equal(t, "password", tokProp["format"])

		// Mutating overrides map afterwards must not mutate doc.
		overrides["ui:order"].([]any)[0] = "mutated"
		assert.Equal(t, "env", doc["ui:order"].([]any)[0])
	})

	t.Run("rejects invalid overrides atomically without mutating target schema", func(t *testing.T) {
		t.Parallel()

		invalidCases := []struct {
			name     string
			override map[string]any
			wantErr  string
		}{
			{
				name:     "non-string ui:widget",
				override: map[string]any{"properties": map[string]any{"env": map[string]any{"ui:widget": 42}}},
				wantErr:  `"properties.env.ui:widget" must be a non-empty string`,
			},
			{
				name:     "empty ui:widget",
				override: map[string]any{"properties": map[string]any{"env": map[string]any{"ui:widget": "   "}}},
				wantErr:  `"properties.env.ui:widget" must be a non-empty string`,
			},
			{
				name:     "non-bool ui:hidden",
				override: map[string]any{"properties": map[string]any{"env": map[string]any{"ui:hidden": "yes"}}},
				wantErr:  `"properties.env.ui:hidden" must be a boolean`,
			},
			{
				name:     "non-string ui:description",
				override: map[string]any{"properties": map[string]any{"env": map[string]any{"ui:description": true}}},
				wantErr:  `"properties.env.ui:description" must be a string`,
			},
			{
				name:     "non-object ui:props",
				override: map[string]any{"properties": map[string]any{"env": map[string]any{"ui:props": "inline"}}},
				wantErr:  `"properties.env.ui:props" must be an object`,
			},
			{
				name:     "non-string-list ui:order",
				override: map[string]any{"ui:order": []any{"env", 123}},
				wantErr:  `"ui:order"[1] must be a non-empty string`,
			},
			{
				name:     "non-object properties",
				override: map[string]any{"properties": "bad"},
				wantErr:  `"properties" must be an object`,
			},
			{
				name:     "non-object property entry",
				override: map[string]any{"properties": map[string]any{"env": "bad"}},
				wantErr:  `"properties.env" must be an object`,
			},
			{
				name:     "invalid required entry",
				override: map[string]any{"required": []string{""}},
				wantErr:  `"required"[0] must be a non-empty string`,
			},
		}

		for _, tc := range invalidCases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				doc := baseSchema()
				beforeBytes, err := json.Marshal(doc)
				require.NoError(t, err)

				applyErr := formschema.ApplyOverrides(doc, tc.override)
				require.Error(t, applyErr)
				assert.Contains(t, applyErr.Error(), tc.wantErr)

				afterBytes, err := json.Marshal(doc)
				require.NoError(t, err)
				assert.Equal(t, string(beforeBytes), string(afterBytes))
			})
		}
	})

	t.Run("nil target returns error and excessive depth is rejected", func(t *testing.T) {
		t.Parallel()
		require.Error(t, formschema.ApplyOverrides(nil, map[string]any{"title": "x"}))
		require.NoError(t, formschema.ApplyOverrides(map[string]any{}, nil))

		deep := map[string]any{"leaf": "val"}
		for range formschema.MaxOverrideDepth + 3 {
			deep = map[string]any{"nested": deep}
		}
		err := formschema.ApplyOverrides(map[string]any{}, map[string]any{"ui:props": deep})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "exceeds maximum depth")

		// Each properties/property-schema pair consumes 2 map levels in deepMergeInto:
		// 16 nested properties pairs reach MaxOverrideDepth (32) cleanly, whereas
		// 17 nested properties pairs (depth 34) must fail validation instead of
		// silently truncating during merge.
		buildNestedProperties := func(levels int) map[string]any {
			cur := map[string]any{"type": "string", "ui:widget": "textarea"}
			for range levels {
				cur = map[string]any{
					"properties": map[string]any{
						"child": cur,
					},
				}
			}
			return cur
		}

		okTarget := map[string]any{}
		require.NoError(t, formschema.ApplyOverrides(okTarget, buildNestedProperties(formschema.MaxOverrideDepth/2)))
		cursor := okTarget
		for range formschema.MaxOverrideDepth / 2 {
			cursor = cursor["properties"].(map[string]any)["child"].(map[string]any)
		}
		assert.Equal(t, "textarea", cursor["ui:widget"])

		tooDeepTarget := map[string]any{"title": "unchanged"}
		propDepthErr := formschema.ApplyOverrides(tooDeepTarget, buildNestedProperties(formschema.MaxOverrideDepth/2+1))
		require.Error(t, propDepthErr)
		assert.Contains(t, propDepthErr.Error(), "exceeds maximum depth")
		assert.Equal(t, map[string]any{"title": "unchanged"}, tooDeepTarget)
	})
}

func TestLoadOverrideFile_PathAndSizeValidation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	dir := t.TempDir()
	yamlPath := filepath.Join(dir, "overrides.yaml")
	require.NoError(t, os.WriteFile(yamlPath, []byte(`
ui:order:
  - serviceName
  - "*"
properties:
  serviceName:
    ui:widget: textarea
`), 0o600))

	got, err := formschema.LoadOverrideFile(ctx, yamlPath)
	require.NoError(t, err)
	assert.Equal(t, []any{"serviceName", "*"}, got["ui:order"])

	// Relative path via provider.WithWorkingDirectory.
	wdCtx := provider.WithWorkingDirectory(ctx, dir)
	relGot, err := formschema.LoadOverrideFile(wdCtx, "overrides.yaml")
	require.NoError(t, err)
	assert.Equal(t, got, relGot)

	// Empty / comment-only YAML returns empty map.
	emptyPath := filepath.Join(dir, "empty.yaml")
	require.NoError(t, os.WriteFile(emptyPath, []byte("# comment only\n"), 0o600))
	emptyGot, err := formschema.LoadOverrideFile(ctx, emptyPath)
	require.NoError(t, err)
	assert.Empty(t, emptyGot)

	// Missing file -> FileNotFound.
	_, err = formschema.LoadOverrideFile(ctx, filepath.Join(dir, "missing.yaml"))
	require.Error(t, err)
	assert.Equal(t, exitcode.FileNotFound, exitcode.GetCode(err))

	// Directory path -> InvalidInput.
	_, err = formschema.LoadOverrideFile(ctx, dir)
	require.Error(t, err)
	assert.Equal(t, exitcode.InvalidInput, exitcode.GetCode(err))

	// Empty path & NUL byte -> InvalidInput.
	_, err = formschema.LoadOverrideFile(ctx, "   ")
	require.Error(t, err)
	assert.Equal(t, exitcode.InvalidInput, exitcode.GetCode(err))

	_, err = formschema.LoadOverrideFile(ctx, "bad\x00path.yaml")
	require.Error(t, err)
	assert.Equal(t, exitcode.InvalidInput, exitcode.GetCode(err))

	// Non-object YAML (array) -> InvalidInput.
	arrPath := filepath.Join(dir, "array.json")
	require.NoError(t, os.WriteFile(arrPath, []byte(`["a", "b"]`), 0o600))
	_, err = formschema.LoadOverrideFile(ctx, arrPath)
	require.Error(t, err)
	assert.Equal(t, exitcode.InvalidInput, exitcode.GetCode(err))

	// Oversized file -> InvalidInput.
	bigPath := filepath.Join(dir, "big.json")
	bigPayload := `{"title":"` + strings.Repeat("a", formschema.MaxOverrideFileSize) + `"}`
	require.NoError(t, os.WriteFile(bigPath, []byte(bigPayload), 0o600))
	_, err = formschema.LoadOverrideFile(ctx, bigPath)
	require.Error(t, err)
	assert.Equal(t, exitcode.InvalidInput, exitcode.GetCode(err))
	assert.Contains(t, err.Error(), "exceeds maximum size")

	// Symlink escaping parent directory -> blocked by os.OpenRoot confinement.
	outsideDir := t.TempDir()
	outsideFile := filepath.Join(outsideDir, "secret.yaml")
	require.NoError(t, os.WriteFile(outsideFile, []byte("title: escaped\n"), 0o600))
	escapeLink := filepath.Join(dir, "escape.yaml")
	if symlinkErr := os.Symlink(outsideFile, escapeLink); symlinkErr == nil {
		_, err = formschema.LoadOverrideFile(ctx, escapeLink)
		require.Error(t, err)
		assert.Equal(t, exitcode.InvalidInput, exitcode.GetCode(err))
	}
}

func TestFromSolution_MapModeKeysExpandedWithoutAggregateObjectType(t *testing.T) {
	t.Parallel()

	// Verify the committed parameters example expands featureBag's map-mode keys
	// (tier, region, cluster) while preserving region's dedicated scalar metadata.
	exampleBytes, err := os.ReadFile(filepath.Join("..", "..", "..", "examples", "resolvers", "parameters.yaml"))
	require.NoError(t, err)

	var exampleSol solution.Solution
	require.NoError(t, exampleSol.FromYAML(exampleBytes))

	doc, err := formschema.FromSolution(t.Context(), &exampleSol)
	require.NoError(t, err)
	props := doc["properties"].(map[string]any)
	assert.Contains(t, props, "tier")
	assert.Contains(t, props, "region")
	assert.Contains(t, props, "cluster")
	assert.NotContains(t, props, "featureBag")

	regionProp := props["region"].(map[string]any)
	assert.Equal(t, "string", regionProp["type"])
	assert.Equal(t, "Deployment region from CLI or dynamic fallback chain", regionProp["description"])

	// Even when a map-mode resolver declares type: object and map-level validation,
	// its expanded individual keys must not inherit type: object or map constraints.
	const mapTypedYAML = `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: map-typed-params
  version: 1.0.0
spec:
  resolvers:
    featureBag:
      displayName: Feature Bag
      description: Aggregate map of optional feature flags
      type: object
      resolve:
        with:
          - provider: parameter
            inputs:
              keys: [tier, region, cluster]
              as: map
      validate:
        with:
          - provider: validation
            inputs:
              expression: "size(__self) >= 1"
`
	var typedSol solution.Solution
	require.NoError(t, typedSol.FromYAML([]byte(mapTypedYAML)))

	typedDoc, err := formschema.FromSolution(t.Context(), &typedSol)
	require.NoError(t, err)
	typedProps := typedDoc["properties"].(map[string]any)
	assert.Len(t, typedProps, 3)
	for _, key := range []string{"tier", "region", "cluster"} {
		prop, ok := typedProps[key].(map[string]any)
		require.True(t, ok, "expected property %q", key)
		assert.Equal(t, "string", prop["type"])
		assert.NotContains(t, prop, "title")
		assert.NotContains(t, prop, "description")
		assert.NotContains(t, prop, "minLength")
		assert.NotContains(t, prop, "minProperties")
	}
	assert.NotContains(t, typedDoc, "required")
}

func TestFromSolution_MutuallyExclusiveConditionalResolversSkipUnconditionalConstraints(t *testing.T) {
	t.Parallel()

	const solYAML = `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: conditional-validation
  version: 1.0.0
spec:
  resolvers:
    env:
      type: string
      resolve:
        with:
          - provider: parameter
            inputs:
              key: env
              default: dev
    devTarget:
      type: string
      when:
        expr: "_.env == 'dev'"
      resolve:
        with:
          - provider: parameter
            inputs:
              key: target
      validate:
        with:
          - provider: validation
            inputs:
              match: "^dev-[a-z]+$"
    prodTarget:
      type: string
      when:
        expr: "_.env == 'prod'"
      resolve:
        with:
          - provider: parameter
            inputs:
              key: target
      validate:
        with:
          - provider: validation
            inputs:
              match: "^prod-[a-z]+$"
`
	var sol solution.Solution
	require.NoError(t, sol.FromYAML([]byte(solYAML)))

	doc, err := formschema.FromSolution(t.Context(), &sol)
	require.NoError(t, err)
	props := doc["properties"].(map[string]any)
	targetProp := props["target"].(map[string]any)
	assert.Equal(t, "string", targetProp["type"])
	assert.NotContains(t, targetProp, "pattern")
	assert.NotContains(t, targetProp, "allOf")
}
