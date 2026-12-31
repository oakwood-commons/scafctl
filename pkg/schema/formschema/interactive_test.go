// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package formschema_test

import (
	"bytes"
	"encoding/json"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/oakwood-commons/kvx/pkg/tui"
	"github.com/oakwood-commons/scafctl/pkg/resolver"
	"github.com/oakwood-commons/scafctl/pkg/schema/formschema"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/solution/inspect"
	"github.com/oakwood-commons/scafctl/pkg/spec"
	skvx "github.com/oakwood-commons/scafctl/pkg/terminal/kvx"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMissingRequiredParamsAndMergeFormValues(t *testing.T) {
	t.Parallel()

	params := []inspect.ParamUsage{
		{Name: "env", Type: "string", Required: true, AllowedValues: []any{"dev", "staging", "prod"}},
		{Name: "apiKey", Type: "string", Required: true, Sensitive: true},
		{Name: "region", Type: "string", Required: false},
		{Name: "dryRun", Type: "bool", Required: false},
		{Name: "config", Type: "object", Required: false},
		{Name: "replicas", Type: "integer", Required: false, Default: 2},
	}

	missing := formschema.MissingRequiredParams(params, map[string]any{"env": "dev"})
	require.Len(t, missing, 1)
	assert.Equal(t, "apiKey", missing[0].Name)

	initial := formschema.PrepareInitialFormValues(map[string]any{
		"env":    "dev",
		"config": map[string]any{"k": "v", "bigInt": int64(9007199254740993)},
	}, params)
	assert.Contains(t, initial["config"], `"bigInt":9007199254740993`)

	merged := formschema.MergeFormValues(
		map[string]any{"env": "dev", "config": map[string]any{"k": "v", "bigInt": int64(9007199254740993)}},
		map[string]any{
			"env":      "prod",
			"apiKey":   "secret-123",
			"region":   "",                                          // explicit empty string submitted -> preserved
			"dryRun":   "",                                          // tri-state optional bool left unset -> omitted
			"config":   `{"k":"updated","bigInt":9007199254740993}`, // large int64 preserved losslessly
			"replicas": 3,
		},
		params,
	)
	assert.Equal(t, "prod", merged["env"])
	assert.Equal(t, "secret-123", merged["apiKey"])
	assert.Equal(t, 3, merged["replicas"])
	assert.Equal(t, "", merged["region"], "explicitly submitted empty string must be preserved")
	_, hasDryRun := merged["dryRun"]
	assert.False(t, hasDryRun, "unset tri-state optional bool must be omitted")
	cfgMap, ok := merged["config"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "updated", cfgMap["k"])
	assert.Equal(t, int64(9007199254740993), cfgMap["bigInt"], "large int64 must preserve full precision")

	// Explicit false on tri-state optional bool (string "false" or bool false) must be preserved.
	mergedFalseStr := formschema.MergeFormValues(nil, map[string]any{"dryRun": "false"}, params)
	assert.Equal(t, false, mergedFalseStr["dryRun"])
	mergedFalseBool := formschema.MergeFormValues(nil, map[string]any{"dryRun": false}, params)
	assert.Equal(t, false, mergedFalseBool["dryRun"])
	mergedEmptyArr := formschema.MergeFormValues(nil, map[string]any{"tags": []string{}}, []inspect.ParamUsage{{Name: "tags", Type: "array"}})
	assert.Equal(t, []string{}, mergedEmptyArr["tags"])
}

func TestPrepareAndMergeFormValuesWithAliases(t *testing.T) {
	t.Parallel()

	params := []inspect.ParamUsage{
		{Name: "environment", Type: "string", Required: true},
	}
	aliases := map[string][]string{
		"environment": {"environment", "e", "env"},
	}

	existing := map[string]any{"e": "prod"}
	initial, aliasUsed := formschema.PrepareInitialFormValuesWithAliases(existing, params, aliases)
	assert.Equal(t, "prod", initial["environment"])
	assert.Equal(t, "e", aliasUsed["environment"])

	// Unchanged alias submission keeps original alias key without adding a duplicate canonical key.
	unchanged := formschema.MergeFormValuesWithAliases(existing, map[string]any{"environment": "prod"}, params, aliasUsed)
	assert.Equal(t, "prod", unchanged["e"])
	_, hasCanonical := unchanged["environment"]
	assert.False(t, hasCanonical)

	// Edited alias submission updates canonical key and removes shadowed alias key.
	edited := formschema.MergeFormValuesWithAliases(existing, map[string]any{"environment": "staging"}, params, aliasUsed)
	assert.Equal(t, "staging", edited["environment"])
	_, hasOldAlias := edited["e"]
	assert.False(t, hasOldAlias)
}

func TestBuildRunFormSchema_OptionalBoolTriState(t *testing.T) {
	t.Parallel()

	schemaJSON, err := formschema.BuildRunFormSchema([]inspect.ParamUsage{
		{Name: "enableFeature", Type: "boolean", Required: false},
		{Name: "mustBeTrueIfSet", Type: "boolean", Required: false, Validation: &inspect.ParamValidation{Enum: []any{true}}},
		{Name: "withDefault", Type: "boolean", Required: false, Default: true},
	}, formschema.RunFormOptions{
		Title:         "Bool Form",
		CommandPrefix: "mycli run solution",
	})
	require.NoError(t, err)

	_, ds, err := tui.ParseSchemaWithDisplay(schemaJSON)
	require.NoError(t, err)
	require.NotNil(t, ds)
	require.NotNil(t, ds.Form)
	require.Len(t, ds.Form.Fields, 3)

	assert.Equal(t, "enableFeature", ds.Form.Fields[0].Name)
	assert.Equal(t, []string{"", "true", "false"}, ds.Form.Fields[0].Enum)
	assert.Equal(t, "mustBeTrueIfSet", ds.Form.Fields[1].Name)
	assert.Equal(t, []string{"", "true"}, ds.Form.Fields[1].Enum, "strict boolean validation enum must not offer disallowed values")
	assert.Equal(t, "withDefault", ds.Form.Fields[2].Name)
	assert.Equal(t, "boolean", ds.Form.Fields[2].Type)
}

func TestBuildRunFormSchema_SensitiveBoolObjectDefaultsAndRuntimeRequired(t *testing.T) {
	t.Parallel()

	params := []inspect.ParamUsage{
		{Name: "secretFlag", Type: "boolean", Sensitive: true},
		{Name: "objCfg", Type: "object", Default: map[string]any{"k": "v", "count": 2}},
		{Name: "runtimeReq", Type: "string", Required: false},
	}

	schemaJSON, err := formschema.BuildRunFormSchema(params, formschema.RunFormOptions{
		Title:           "Edge Cases",
		CommandPrefix:   "mycli run solution",
		MissingRequired: []string{"runtimeReq"},
	})
	require.NoError(t, err)

	_, ds, err := tui.ParseSchemaWithDisplay(schemaJSON)
	require.NoError(t, err)
	require.NotNil(t, ds)
	require.NotNil(t, ds.Form)

	byName := make(map[string]tui.FormFieldSchema, len(ds.Form.Fields))
	for _, f := range ds.Form.Fields {
		byName[f.Name] = f
	}

	// Runtime-required parameter in MissingRequired must be enforced as required in schema.
	assert.True(t, byName["runtimeReq"].Required)

	// Sensitive boolean must render as a masked password string field, not a visible checkbox.
	secField := byName["secretFlag"]
	assert.Equal(t, "string", secField.Type)
	assert.True(t, secField.IsSecret())
	assert.Equal(t, "^(true|false)$", secField.Pattern)

	snap, snapErr := skvx.RenderFormSnapshot(
		map[string]any{"secretFlag": true, "runtimeReq": "ok"},
		schemaJSON,
		tui.Config{AppName: "mycli run solution", Width: 90, Height: 24, NoColor: true},
	)
	require.NoError(t, snapErr)
	assert.NotContains(t, snap, "true", "sensitive boolean value must be masked in snapshots")

	// Untouched object default must JSON-encode in InitialValues and round-trip as map[string]any.
	initDefault := formschema.PrepareInitialFormValues(nil, params)
	assert.JSONEq(t, `{"count":2,"k":"v"}`, initDefault["objCfg"].(string))

	// Supplied value overrides object default.
	initOverride := formschema.PrepareInitialFormValues(map[string]any{"objCfg": map[string]any{"k": "custom"}}, params)
	assert.JSONEq(t, `{"k":"custom"}`, initOverride["objCfg"].(string))

	res, runErr := skvx.RunForm(
		map[string]any{"runtimeReq": "provided", "secretFlag": "true"},
		schemaJSON,
		skvx.WithDimensions(90, 24),
		skvx.WithNoColor(true),
		skvx.WithStartKeys([]string{"<Ctrl+s>"}),
		skvx.WithProgramOptions(
			tea.WithoutRenderer(),
			tea.WithInput(bytes.NewReader(nil)),
			tea.WithWindowSize(90, 24),
		),
	)
	require.NoError(t, runErr)
	require.True(t, res.Submitted)
	assert.NotContains(t, res.Command, "secretFlag=true")

	merged := formschema.MergeFormValues(nil, res.Values, params)
	assert.Equal(t, true, merged["secretFlag"])
	objVal, ok := merged["objCfg"].(map[string]any)
	require.True(t, ok, "untouched object default must decode back to map[string]any, not string")
	assert.Equal(t, "v", objVal["k"])
	assert.Equal(t, int64(2), objVal["count"])

	// Numeric representation equivalence preserves original float64 from JSON state.
	assert.True(t, formschema.ValuesJSONEqual(float64(5), int(5)))
	assert.False(t, formschema.ValuesJSONEqual(int64(9007199254740993), float64(9007199254740992)))
	preserved := formschema.MergeFormValues(
		map[string]any{"replicas": float64(5)},
		map[string]any{"replicas": int(5)},
		[]inspect.ParamUsage{{Name: "replicas", Type: "integer"}},
	)
	assert.Equal(t, float64(5), preserved["replicas"])
}

func TestFilterParamsForResolvers(t *testing.T) {
	t.Parallel()

	rEnv := &resolver.Resolver{
		Name: "targetEnv",
		Resolve: &resolver.ResolvePhase{
			With: []resolver.ProviderSource{
				{
					Provider: "parameter",
					Inputs: map[string]*spec.ValueRef{
						"key": {Literal: "env"},
					},
				},
			},
		},
	}
	rUnused := &resolver.Resolver{
		Name: "other",
		Resolve: &resolver.ResolvePhase{
			With: []resolver.ProviderSource{
				{
					Provider: "parameter",
					Inputs: map[string]*spec.ValueRef{
						"key": {Literal: "other"},
					},
				},
			},
		},
	}

	sol := &solution.Solution{
		Spec: solution.Spec{
			Resolvers: map[string]*resolver.Resolver{
				"targetEnv": rEnv,
				"other":     rUnused,
			},
		},
	}
	params := []inspect.ParamUsage{
		{Name: "env", Required: true},
		{Name: "other", Required: true},
	}

	filtered := formschema.FilterParamsForResolvers(sol, params, []*resolver.Resolver{rEnv})
	require.Len(t, filtered, 1)
	assert.Equal(t, "env", filtered[0].Name)
}

func TestBuildRunFormSchema_AndResizeSnapshots(t *testing.T) {
	minLen := 3
	params := []inspect.ParamUsage{
		{
			Name:        "env",
			Type:        "string",
			DisplayName: "Environment",
			Description: "Target environment",
			Required:    true,
			Validation:  &inspect.ParamValidation{Enum: []any{"dev", "staging", "prod"}},
		},
		{
			Name:          "region",
			Type:          "string",
			DisplayName:   "Region",
			Description:   "Deployment region",
			AllowedValues: []any{"us-east", "eu-west"},
		},
		{
			Name:        "apiToken",
			Type:        "string",
			DisplayName: "API Token",
			Description: "Secret token",
			Required:    true,
			Sensitive:   true,
			Validation:  &inspect.ParamValidation{MinSize: &minLen},
		},
		{
			Name:        "replicas",
			Type:        "integer",
			DisplayName: "Replicas",
			Default:     2,
		},
	}

	schemaJSON, err := formschema.BuildRunFormSchema(params, formschema.RunFormOptions{
		Title:           "Deploy App Parameters",
		Description:     "Fill missing parameters",
		Target:          "deploy-app",
		CommandPrefix:   "mycli run solution -f deploy.yaml",
		ShellDialect:    "powershell",
		MissingRequired: []string{"apiToken"},
	})
	require.NoError(t, err)

	_, ds, err := tui.ParseSchemaWithDisplay(schemaJSON)
	require.NoError(t, err)
	require.NotNil(t, ds)
	require.NotNil(t, ds.Form)
	assert.Equal(t, "mycli run solution -f deploy.yaml", ds.Form.CommandPrefix)
	assert.Equal(t, tui.ShellDialectPowerShell, ds.Form.ShellDialect)
	assert.Equal(t, tui.FormArgStylePositionalKV, ds.Form.ArgStyle)
	require.Len(t, ds.Form.Fields, 4)
	// Missing required parameter comes first.
	assert.Equal(t, "apiToken", ds.Form.Fields[0].Name)
	assert.True(t, ds.Form.Fields[0].IsSecret())
	assert.Equal(t, "env", ds.Form.Fields[1].Name)
	assert.Equal(t, []string{"dev", "staging", "prod"}, ds.Form.Fields[1].Enum)
	// Advisory AllowedValues must remain a non-constraining description hint (not a strict enum).
	assert.Equal(t, "region", ds.Form.Fields[2].Name)
	assert.Empty(t, ds.Form.Fields[2].Enum)
	assert.Contains(t, ds.Form.Fields[2].Description, "Suggested values: us-east, eu-west")

	for _, dims := range [][2]int{{120, 30}, {80, 24}, {48, 14}, {36, 10}} {
		snap, snapErr := skvx.RenderFormSnapshot(
			map[string]any{"env": "staging", "apiToken": "super-secret-value"},
			schemaJSON,
			tui.Config{
				AppName: "mycli run solution",
				Width:   dims[0],
				Height:  dims[1],
				NoColor: true,
			},
		)
		require.NoError(t, snapErr)
		assert.Contains(t, snap, "Deploy App Parameters")
		assert.NotContains(t, snap, "super-secret-value", "sensitive value must be masked at %dx%d", dims[0], dims[1])

		cfg := tui.DefaultConfig()
		cfg.Width = dims[0]
		cfg.Height = dims[1]
		cfg.NoColor = true
		cfg.StartKeys = []string{"<Ctrl+s>"}
		res, runErr := tui.RunForm(
			map[string]any{"env": "prod", "apiToken": "super-secret-value"},
			schemaJSON,
			cfg,
			tea.WithoutRenderer(),
			tea.WithInput(bytes.NewReader(nil)),
			tea.WithWindowSize(dims[0], dims[1]),
		)
		require.NoError(t, runErr)
		require.NotNil(t, res)
		assert.True(t, res.Submitted)
		assert.Equal(t, "prod", res.Values["env"])
		assert.Equal(t, "super-secret-value", res.Values["apiToken"])
		assert.Contains(t, res.Command, "mycli run solution -f deploy.yaml")
		assert.NotContains(t, res.Command, "super-secret-value")
	}

	_, err = formschema.BuildRunFormSchema(nil, formschema.RunFormOptions{})
	require.Error(t, err)
}

func BenchmarkBuildRunFormSchema(b *testing.B) {
	params := []inspect.ParamUsage{
		{Name: "env", Type: "string", Required: true, AllowedValues: []any{"dev", "prod"}},
		{Name: "token", Type: "string", Required: true, Sensitive: true},
		{Name: "replicas", Type: "integer", Default: 2},
	}
	opts := formschema.RunFormOptions{
		Title:           "Deploy Parameters",
		CommandPrefix:   "scafctl run solution -f sol.yaml",
		MissingRequired: []string{"env", "token"},
	}

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		_, _ = formschema.BuildRunFormSchema(params, opts)
	}
}

func TestApplyFormParamDiff(t *testing.T) {
	t.Parallel()

	baseCLI := map[string]any{"env": "dev", "keep": "cli"}
	beforeForm := map[string]any{"env": "dev", "keep": "cli", "fromState": "oldStateVal", "removed": "bye"}
	afterForm := map[string]any{"env": "prod", "keep": "cli", "fromState": "oldStateVal", "added": "new"}

	diff := formschema.ApplyFormParamDiff(baseCLI, beforeForm, afterForm)
	assert.Equal(t, map[string]any{
		"env":   "prod",
		"keep":  "cli",
		"added": "new",
	}, diff)
	assert.NotContains(t, diff, "fromState", "unchanged state-replayed key must not leak into CLI base")
	assert.NotContains(t, diff, "removed")
}

func TestEnrichAndMergeExtraRequiredParams(t *testing.T) {
	t.Parallel()

	scoped := []inspect.ParamUsage{{Name: "a", Type: "string"}}
	full := []inspect.ParamUsage{{Name: "secret_token", Type: "string", Sensitive: true}}
	aliases := map[string][]string{"secret_token": {"secret_token", "token"}}

	enriched := formschema.EnrichMissingParamMetadata(scoped, full, []string{"token"}, aliases)
	require.Len(t, enriched, 2)
	assert.Equal(t, "token", enriched[1].Name)
	assert.True(t, enriched[1].Sensitive)
	assert.True(t, enriched[1].Required)

	missing, params := formschema.MergeExtraRequiredParams(
		[]string{"z"},
		map[string]string{"z": "Z desc"},
		enriched,
		[]string{"token", "already"},
		map[string]any{"already": "yes"},
	)
	assert.Equal(t, []string{"token", "z"}, missing)
	require.Len(t, params, 3)
	assert.Equal(t, "z", params[2].Name)
	assert.Equal(t, "Z desc", params[2].Description)
}

func TestBuildRunFormSchema_StructuredArrayJSONEncoding(t *testing.T) {
	t.Parallel()

	params := []inspect.ParamUsage{
		{
			Name: "targets",
			Type: "array",
			Default: []any{
				map[string]any{"host": "api-1.example.com", "port": 8443},
				map[string]any{"host": "api-2.example.com", "port": 9443},
			},
			Example: []map[string]any{
				{"host": "staging.example.com", "port": 443},
			},
		},
		{
			Name:    "arches",
			Type:    "array",
			Default: []any{"amd64", "arm64"},
		},
	}

	schemaJSON, err := formschema.BuildRunFormSchema(params, formschema.RunFormOptions{
		Title:         "Targets",
		CommandPrefix: "mycli run solution",
	})
	require.NoError(t, err)

	_, ds, err := tui.ParseSchemaWithDisplay(schemaJSON)
	require.NoError(t, err)
	require.NotNil(t, ds)
	require.NotNil(t, ds.Form)

	byName := make(map[string]tui.FormFieldSchema, len(ds.Form.Fields))
	for _, f := range ds.Form.Fields {
		byName[f.Name] = f
	}
	assert.Equal(t, "string", byName["targets"].Type)
	assert.Equal(t, "array", byName["arches"].Type)

	snap, snapErr := skvx.RenderFormSnapshot(
		nil,
		schemaJSON,
		tui.Config{AppName: "mycli run solution", Width: 110, Height: 24, NoColor: true},
	)
	require.NoError(t, snapErr)
	assert.Contains(t, snap, "api-1.example.com")
	assert.NotContains(t, snap, "map[", "structured array defaults must render as JSON instead of Go map syntax")

	initVals := formschema.PrepareInitialFormValues(nil, params)
	assert.JSONEq(t, `[{"host":"api-1.example.com","port":8443},{"host":"api-2.example.com","port":9443}]`, initVals["targets"].(string))

	initTyped := formschema.PrepareInitialFormValues(map[string]any{
		"targets": []map[string]any{{"host": "custom.example.com", "port": 443}},
	}, params)
	assert.JSONEq(t, `[{"host":"custom.example.com","port":443}]`, initTyped["targets"].(string))

	merged := formschema.MergeFormValues(nil, map[string]any{
		"targets": `[{"host":"edited.example.com","port":8080}]`,
	}, params)
	assert.Equal(t, []any{
		map[string]any{"host": "edited.example.com", "port": int64(8080)},
	}, merged["targets"])

	// Omitted/any param type infers structured array/object decoding from Default/Example,
	// while literal JSON "null" stays un-decoded instead of becoming an empty object.
	untypedParams := []inspect.ParamUsage{
		{Name: "untypedArr", Default: []any{map[string]any{"id": 1}}},
		{Name: "untypedObj", Type: "any", Example: map[string]any{"k": "v"}},
		{Name: "nullObj", Type: "object"},
	}
	mergedUntyped := formschema.MergeFormValues(nil, map[string]any{
		"untypedArr": `[{"id":2}]`,
		"untypedObj": `{"k":"updated"}`,
		"nullObj":    `null`,
	}, untypedParams)
	assert.Equal(t, []any{map[string]any{"id": int64(2)}}, mergedUntyped["untypedArr"])
	assert.Equal(t, map[string]any{"k": "updated"}, mergedUntyped["untypedObj"])
	assert.Equal(t, "null", mergedUntyped["nullObj"])

	// MergeFormValuesValidated rejects null, malformed JSON, and non-array JSON for structured arrays.
	for _, invalid := range []string{"null", "[bad", "{}"} {
		_, vErr := formschema.MergeFormValuesValidated(nil, map[string]any{"targets": invalid}, params, nil)
		require.Error(t, vErr, "expected error for invalid structured array %q", invalid)
		assert.Contains(t, vErr.Error(), "targets")
	}
	validMerged, vErr := formschema.MergeFormValuesValidated(nil, map[string]any{"targets": "[]"}, params, nil)
	require.NoError(t, vErr)
	assert.Equal(t, []any{}, validMerged["targets"])

	// For an "any" parameter with a string default ("auto") and a structured-array
	// example, schema inference follows default-before-example precedence (string),
	// so untouched "auto" passes validation instead of being rejected as invalid JSON.
	autoStrParams := []inspect.ParamUsage{
		{
			Name:    "mode",
			Type:    "any",
			Default: "auto",
			Example: []any{map[string]any{"id": 1}},
		},
	}
	autoMerged, autoErr := formschema.MergeFormValuesValidated(nil, map[string]any{"mode": "auto"}, autoStrParams, nil)
	require.NoError(t, autoErr)
	assert.Equal(t, "auto", autoMerged["mode"])

	// BuildRunFormSchema sanitizes ANSI escapes in metadata and advisory AllowedValues.
	sanSchema, sanErr := formschema.BuildRunFormSchema([]inspect.ParamUsage{
		{Name: "env", Type: "string", AllowedValues: []any{"dev\x1b[31m", "prod"}},
	}, formschema.RunFormOptions{
		Title:         "Bad\x1b[31mTitle",
		Description:   "Line1\nLine2",
		CommandPrefix: "mycli\x1b[31m run",
	})
	require.NoError(t, sanErr)
	assert.NotContains(t, string(sanSchema), `\u001b`)
}

func TestBuildRunFormSchema_MixedPrimitiveAndStructuredArrayJSONEncoding(t *testing.T) {
	t.Parallel()

	mixedParams := []inspect.ParamUsage{
		{
			Name:    "targets",
			Type:    "array",
			Default: []any{"dev", "prod"},
			Example: []any{map[string]any{"name": "prod"}},
		},
	}

	raw, err := formschema.BuildRunFormSchema(mixedParams, formschema.RunFormOptions{Title: "Mixed"})
	require.NoError(t, err)

	var doc map[string]any
	require.NoError(t, json.Unmarshal(raw, &doc))
	props := doc["properties"].(map[string]any)
	targetProp := props["targets"].(map[string]any)
	assert.Equal(t, "string", targetProp["type"])
	assert.Equal(t, `["dev","prod"]`, targetProp["default"])
	assert.Equal(t, []any{`[{"name":"prod"}]`}, targetProp["examples"])

	initVals := formschema.PrepareInitialFormValues(nil, mixedParams)
	assert.Equal(t, `["dev","prod"]`, initVals["targets"])

	merged, mergeErr := formschema.MergeFormValuesValidated(nil, initVals, mixedParams, nil)
	require.NoError(t, mergeErr)
	assert.Equal(t, []any{"dev", "prod"}, merged["targets"])

	structDefParams := []inspect.ParamUsage{
		{
			Name:    "targets",
			Type:    "array",
			Default: []any{map[string]any{"name": "prod"}},
		},
	}
	initExisting, aliasUsed := formschema.PrepareInitialFormValuesWithAliases(
		map[string]any{"t": []any{"a", "b"}},
		structDefParams,
		map[string][]string{"targets": {"targets", "t"}},
	)
	assert.Equal(t, `["a","b"]`, initExisting["targets"])
	assert.Equal(t, `["a","b"]`, initExisting["t"])
	assert.Equal(t, map[string]string{"targets": "t"}, aliasUsed)
}
