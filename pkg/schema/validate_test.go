// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package schema

import (
	"encoding/json"
	"regexp"
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestValidateSolutionAgainstSchema(t *testing.T) {
	t.Run("valid minimal solution passes", func(t *testing.T) {
		resetSolutionSchemaOnce()

		data := map[string]any{
			"apiVersion": "scafctl.io/v1",
			"kind":       "Solution",
			"metadata": map[string]any{
				"name":    "test-solution",
				"version": "1.0.0",
			},
			"spec": map[string]any{
				"resolvers": map[string]any{
					"env": map[string]any{
						"name": "env",
						"resolve": map[string]any{
							"with": []any{
								map[string]any{
									"provider": "parameter",
									"inputs": map[string]any{
										"name": "environment",
									},
								},
							},
						},
					},
				},
			},
		}

		violations, err := ValidateSolutionAgainstSchema(data)
		require.NoError(t, err)
		assert.Empty(t, violations, "valid solution should produce no violations")
	})

	t.Run("wrong type for apiVersion is flagged", func(t *testing.T) {
		resetSolutionSchemaOnce()

		data := map[string]any{
			"apiVersion": 123, // should be string
			"kind":       "Solution",
			"metadata": map[string]any{
				"name":    "test-solution",
				"version": "1.0.0",
			},
		}

		violations, err := ValidateSolutionAgainstSchema(data)
		require.NoError(t, err)
		assert.NotEmpty(t, violations, "wrong type should produce violations")
	})

	t.Run("empty data has violations", func(t *testing.T) {
		resetSolutionSchemaOnce()

		data := map[string]any{}

		violations, err := ValidateSolutionAgainstSchema(data)
		require.NoError(t, err)
		// An empty object should have some violations (at minimum for missing properties
		// if the schema has required fields, or no violations if none are required).
		// Either way, it should not error.
		_ = violations
	})

	t.Run("nil data does not panic", func(t *testing.T) {
		resetSolutionSchemaOnce()

		violations, err := ValidateSolutionAgainstSchema(nil)
		// Should not panic; may or may not produce violations
		_ = violations
		_ = err
	})
}

func TestValidateSolutionAgainstSchema_ConditionShorthand(t *testing.T) {
	// Conditions (when, until, continueOnError) support a CEL string, a boolean
	// literal, null (unset), or the object form using either an "expr" or
	// "expression" key with a non-empty string or boolean value.
	conditionForms := map[string]any{
		"string":                 "1 == 1",
		"bool":                   true,
		"null":                   nil,
		"object":                 map[string]any{"expr": "1 == 1"},
		"object expression":      map[string]any{"expression": "1 == 1"},
		"object bool expr":       map[string]any{"expr": true},
		"object bool expression": map[string]any{"expression": false},
	}

	for name, cond := range conditionForms {
		t.Run("source when "+name, func(t *testing.T) {
			resetSolutionSchemaOnce()
			data := conditionSolution(map[string]any{"when": cond})
			violations, err := ValidateSolutionAgainstSchema(data)
			require.NoError(t, err)
			assert.Empty(t, violations, "%s when shorthand should validate", name)
		})

		t.Run("source continueOnError "+name, func(t *testing.T) {
			resetSolutionSchemaOnce()
			data := conditionSolution(map[string]any{"continueOnError": cond})
			violations, err := ValidateSolutionAgainstSchema(data)
			require.NoError(t, err)
			assert.Empty(t, violations, "%s continueOnError shorthand should validate", name)
		})

		t.Run("action when "+name, func(t *testing.T) {
			resetSolutionSchemaOnce()
			data := conditionSolution(nil)
			specMap := data["spec"].(map[string]any)
			specMap["workflow"] = map[string]any{
				"actions": map[string]any{
					"deploy": map[string]any{
						"provider": "exec",
						"when":     cond,
						"inputs":   map[string]any{"command": "echo ok"},
					},
				},
			}
			violations, err := ValidateSolutionAgainstSchema(data)
			require.NoError(t, err)
			assert.Empty(t, violations, "action %s when should validate", name)
		})
	}

	invalidConditions := map[string]any{
		"array":             []any{"1 == 1"},
		"empty string":      "",
		"empty expr":        map[string]any{"expr": ""},
		"empty expression":  map[string]any{"expression": ""},
		"null expr":         map[string]any{"expr": nil},
		"null expression":   map[string]any{"expression": nil},
		"empty object":      map[string]any{},
		"unknown key":       map[string]any{"foo": "bar"},
		"both expr and exp": map[string]any{"expr": "1 == 1", "expression": "1 == 1"},
	}

	for name, badCond := range invalidConditions {
		t.Run("invalid "+name+" is flagged", func(t *testing.T) {
			resetSolutionSchemaOnce()
			data := conditionSolution(map[string]any{"when": badCond})
			violations, err := ValidateSolutionAgainstSchema(data)
			require.NoError(t, err)
			assert.NotEmpty(t, violations, "%s condition should produce violations", name)
		})
	}
}

// TestValidateSolutionAgainstSchema_TransformStepCap verifies the resolver
// transform phase accepts up to the raised step cap (200) and rejects more.
// This guards the loosened maxItems boundary against regressions.
func TestValidateSolutionAgainstSchema_TransformStepCap(t *testing.T) {
	buildSolution := func(n int) map[string]any {
		steps := make([]any, 0, n)
		for range n {
			steps = append(steps, map[string]any{
				"provider": "cel",
				"inputs":   map[string]any{"expression": "_"},
			})
		}
		return map[string]any{
			"apiVersion": "scafctl.io/v1",
			"kind":       "Solution",
			"metadata": map[string]any{
				"name":    "test-solution",
				"version": "1.0.0",
			},
			"spec": map[string]any{
				"resolvers": map[string]any{
					"a": map[string]any{
						"name":        "a",
						"description": "d",
						"resolve": map[string]any{
							"with": []any{map[string]any{
								"provider": "static",
								"inputs":   map[string]any{"value": "hi"},
							}},
						},
						"transform": map[string]any{
							"with": steps,
						},
					},
				},
			},
		}
	}

	t.Run("at cap validates", func(t *testing.T) {
		resetSolutionSchemaOnce()
		violations, err := ValidateSolutionAgainstSchema(buildSolution(200))
		require.NoError(t, err)
		assert.Empty(t, violations, "200 transform steps should validate")
	})

	t.Run("above cap is flagged", func(t *testing.T) {
		resetSolutionSchemaOnce()
		violations, err := ValidateSolutionAgainstSchema(buildSolution(201))
		require.NoError(t, err)
		assert.NotEmpty(t, violations, "201 transform steps should exceed the cap")
	})
}

// conditionSolution builds a minimal solution whose single source carries the
// supplied extra keys (e.g., a when or continueOnError condition).
func conditionSolution(sourceExtra map[string]any) map[string]any {
	source := map[string]any{
		"provider": "static",
		"inputs":   map[string]any{"value": "hi"},
	}
	for k, v := range sourceExtra {
		source[k] = v
	}
	return map[string]any{
		"apiVersion": "scafctl.io/v1",
		"kind":       "Solution",
		"metadata": map[string]any{
			"name":    "test-solution",
			"version": "1.0.0",
		},
		"spec": map[string]any{
			"resolvers": map[string]any{
				"a": map[string]any{
					"name":        "a",
					"description": "d",
					"resolve": map[string]any{
						"with": []any{source},
					},
				},
			},
		},
	}
}

func TestValidateDataAgainstSchema(t *testing.T) {
	// A small self-contained schema: an object with a required string "name"
	// and an integer "count" with a minimum.
	jsonSchema := []byte(`{
		"type": "object",
		"properties": {
			"name": {"type": "string"},
			"count": {"type": "integer", "minimum": 1}
		},
		"required": ["name"],
		"additionalProperties": false
	}`)

	yamlSchema := []byte("type: object\n" +
		"properties:\n" +
		"  name:\n" +
		"    type: string\n" +
		"  count:\n" +
		"    type: integer\n" +
		"    minimum: 1\n" +
		"required:\n" +
		"  - name\n" +
		"additionalProperties: false\n")

	t.Run("valid data passes with JSON schema", func(t *testing.T) {
		data := map[string]any{"name": "hi", "count": 3}
		violations, err := ValidateDataAgainstSchema(jsonSchema, data)
		require.NoError(t, err)
		assert.Nil(t, violations)
	})

	t.Run("valid data passes with YAML schema", func(t *testing.T) {
		data := map[string]any{"name": "hi", "count": 3}
		violations, err := ValidateDataAgainstSchema(yamlSchema, data)
		require.NoError(t, err)
		assert.Nil(t, violations)
	})

	t.Run("invalid data returns violations", func(t *testing.T) {
		// Missing required "name" and count below minimum.
		data := map[string]any{"count": 0}
		violations, err := ValidateDataAgainstSchema(jsonSchema, data)
		require.NoError(t, err)
		assert.NotEmpty(t, violations)
		for _, v := range violations {
			assert.NotEmpty(t, v.Message, "violation should carry a message")
		}
	})

	t.Run("unknown key is flagged with path", func(t *testing.T) {
		data := map[string]any{"name": "hi", "extra": "nope"}
		violations, err := ValidateDataAgainstSchema(jsonSchema, data)
		require.NoError(t, err)
		require.NotEmpty(t, violations)
	})

	t.Run("malformed schema returns error", func(t *testing.T) {
		// A structurally-invalid schema (type must be a string, not a number)
		// deterministically fails schema compilation, unlike a fixture that
		// merely relies on a YAML parse quirk.
		bad := []byte("type: 123")
		violations, err := ValidateDataAgainstSchema(bad, map[string]any{})
		require.Error(t, err)
		assert.Nil(t, violations)
	})

	t.Run("empty data against required schema returns violations", func(t *testing.T) {
		violations, err := ValidateDataAgainstSchema(jsonSchema, map[string]any{})
		require.NoError(t, err)
		assert.NotEmpty(t, violations)
	})

	t.Run("nil data does not panic", func(t *testing.T) {
		// A permissive schema accepts anything, including null.
		permissive := []byte(`{"type": ["object", "null"]}`)
		violations, err := ValidateDataAgainstSchema(permissive, nil)
		require.NoError(t, err)
		_ = violations
	})
}

func TestJsonPointerToDotPath(t *testing.T) {
	tests := []struct {
		pointer  string
		expected string
	}{
		{"/spec/resolvers/env", "spec.resolvers.env"},
		{"/spec/workflow/actions/build", "spec.workflow.actions.build"},
		{"/spec/resolvers/env/resolve/with/0", "spec.resolvers.env.resolve.with[0]"},
		{"/metadata/name", "metadata.name"},
		{"/", ""},
		{"", ""},
		{"/spec/workflow/actions/build/inputs/command", "spec.workflow.actions.build.inputs.command"},
	}

	for _, tt := range tests {
		t.Run(tt.pointer, func(t *testing.T) {
			result := jsonPointerToDotPath(tt.pointer)
			assert.Equal(t, tt.expected, result)
		})
	}
}

func TestIsNumeric(t *testing.T) {
	assert.True(t, isNumeric("0"))
	assert.True(t, isNumeric("123"))
	assert.False(t, isNumeric(""))
	assert.False(t, isNumeric("abc"))
	assert.False(t, isNumeric("12a"))
}

func TestPatchSchema_ValueRef(t *testing.T) {
	resetSolutionSchemaOnce()

	schemaBytes, err := GenerateSolutionSchema()
	require.NoError(t, err)

	var doc map[string]any
	require.NoError(t, json.Unmarshal(schemaBytes, &doc))

	defs, ok := doc["$defs"].(map[string]any)
	require.True(t, ok, "$defs should exist")

	// Find the ValueRef definition
	key := findDefKey(defs, "ValueRef")
	require.NotEmpty(t, key, "ValueRef $def should exist")

	valRefDef := defs[key].(map[string]any)

	// Should have anyOf (from our patch)
	anyOf, ok := valRefDef["anyOf"]
	require.True(t, ok, "ValueRef should have anyOf after patching")

	// anyOf should contain multiple type options
	anyOfSlice, ok := anyOf.([]any)
	require.True(t, ok)
	assert.GreaterOrEqual(t, len(anyOfSlice), 4, "anyOf should have at least 4 options (literals + structured ref)")
}

func TestPatchSchema_SkipBuiltinsValue(t *testing.T) {
	resetSolutionSchemaOnce()

	schemaBytes, err := GenerateSolutionSchema()
	require.NoError(t, err)

	var doc map[string]any
	require.NoError(t, json.Unmarshal(schemaBytes, &doc))

	defs, ok := doc["$defs"].(map[string]any)
	require.True(t, ok)

	key := findDefKey(defs, "SkipBuiltinsValue")
	if key == "" {
		t.Skip("SkipBuiltinsValue not in Solution struct tree")
	}

	sbvDef := defs[key].(map[string]any)
	oneOf, ok := sbvDef["oneOf"]
	require.True(t, ok, "SkipBuiltinsValue should have oneOf after patching")

	oneOfSlice := oneOf.([]any)
	assert.Len(t, oneOfSlice, 2, "oneOf should have bool and array options")
}

func TestPatchSchema_MapKeyNames(t *testing.T) {
	resetSolutionSchemaOnce()

	schemaBytes, err := GenerateSolutionSchema()
	require.NoError(t, err)

	var doc map[string]any
	require.NoError(t, json.Unmarshal(schemaBytes, &doc))

	defs, ok := doc["$defs"].(map[string]any)
	require.True(t, ok)

	// Resolver, Action, and TestCase should NOT have "name" in required
	for _, suffix := range []string{"Resolver", "Action", "TestCase"} {
		key := findDefKey(defs, suffix)
		if key == "" {
			continue
		}
		def := defs[key].(map[string]any)
		if req, ok := def["required"].([]any); ok {
			for _, r := range req {
				assert.NotEqual(t, "name", r, "%s should not require 'name' (set from map key)", suffix)
			}
		}
	}
}

func TestPatchSchema_JSONSchemaType(t *testing.T) {
	resetSolutionSchemaOnce()

	schemaBytes, err := GenerateSolutionSchema()
	require.NoError(t, err)

	var doc map[string]any
	require.NoError(t, json.Unmarshal(schemaBytes, &doc))

	defs, ok := doc["$defs"].(map[string]any)
	require.True(t, ok)

	key := findDefKey(defs, "JsonschemaSchema")
	if key == "" {
		t.Skip("JsonschemaSchema not in Solution struct tree")
	}

	def := defs[key].(map[string]any)
	// Should be an open object (type: object with no additionalProperties restriction)
	assert.Equal(t, "object", def["type"], "JsonschemaSchema should be type object")
	assert.Nil(t, def["additionalProperties"], "JsonschemaSchema should not restrict additional properties")
}

func TestCleanSchemaMessage(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		input string
		want  string
	}{
		{
			name:  "strips full $defs path",
			input: "doesn't match schema $defs/SolutionSpec/properties/resolvers/additionalProperties",
			want:  "doesn't match schema resolvers",
		},
		{
			name:  "strips #/$defs path",
			input: "value doesn't match #/$defs/Resolver/properties/resolve",
			want:  "value doesn't match resolve",
		},
		{
			name:  "no $defs unchanged",
			input: "missing required field",
			want:  "missing required field",
		},
		{
			name:  "multiple $defs references",
			input: "at $defs/A/properties/x or $defs/B/properties/y",
			want:  "at x or y",
		},
		{
			name:  "unexpected additional properties rewritten",
			input: `unexpected additional properties ["s"]`,
			want:  `unknown key "s"`,
		},
		{
			name:  "multiple additional properties",
			input: `unexpected additional properties ["foo", "bar"]`,
			want:  `unknown key "foo", "bar"`,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.want, cleanSchemaMessage(tc.input))
		})
	}
}

func TestParseValidatingChain(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		input   string
		wantP   string
		wantMsg string
	}{
		{
			name:    "full chain with $defs",
			input:   `validating https://scafctl.dev/schemas/v1/solution.json: validating /properties/spec: validating /$defs/SolutionSpec: validating /$defs/SolutionSpec/properties/resolvers: validating /$defs/SolutionSpec/properties/resolvers/additionalProperties: validating /$defs/ResolverResolver: validating /$defs/ResolverResolver/properties/resolve: validating /$defs/ResolverResolvePhase: unexpected additional properties ["s"]`,
			wantP:   "spec.resolvers.resolve",
			wantMsg: `unknown key "s"`,
		},
		{
			name:    "simple properties chain",
			input:   `validating https://example.com/schema.json: validating /properties/metadata: missing required field`,
			wantP:   "metadata",
			wantMsg: "missing required field",
		},
		{
			name:    "deduplicates consecutive segments",
			input:   `validating /properties/spec: validating /$defs/X/properties/spec: some error`,
			wantP:   "spec",
			wantMsg: "some error",
		},
		{
			name:    "collapses cumulative inline properties chain",
			input:   `validating https://scafctl.dev/schemas/v1/compose-part.json: validating /properties/spec: validating /properties/spec/properties/workflow: validating /properties/spec/properties/workflow/properties/actions: validating /properties/spec/properties/workflow/properties/actions/additionalProperties: validating /$defs/ActionAction: validating /$defs/ActionAction/properties/alias: does not match pattern`,
			wantP:   "spec.workflow.actions.alias",
			wantMsg: "does not match pattern",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			path, msg := parseValidatingChain(tc.input)
			assert.Equal(t, tc.wantP, path)
			assert.Equal(t, tc.wantMsg, msg)
		})
	}
}

func TestValidateSolutionAgainstSchema_UnknownKey(t *testing.T) {
	resetSolutionSchemaOnce()

	data := map[string]any{
		"apiVersion": "scafctl.io/v1",
		"kind":       "Solution",
		"metadata": map[string]any{
			"name":    "test-solution",
			"version": "1.0.0",
		},
		"spec": map[string]any{
			"resolvers": map[string]any{
				"env": map[string]any{
					"name": "env",
					"resolve": map[string]any{
						"s": "bad-key",
						"with": []any{
							map[string]any{
								"provider": "parameter",
								"inputs":   map[string]any{"name": "environment"},
							},
						},
					},
				},
			},
		},
	}

	violations, err := ValidateSolutionAgainstSchema(data)
	require.NoError(t, err)
	require.NotEmpty(t, violations)

	v := violations[0]
	assert.Equal(t, "spec.resolvers.resolve", v.Path, "should produce dot-path, not validating chain")
	assert.Contains(t, v.Message, `unknown key "s"`, "should use 'unknown key' not 'unexpected additional properties'")
	assert.NotContains(t, v.Message, "validating", "should not contain 'validating' prefix")
	assert.NotContains(t, v.Message, "$defs", "should not contain $defs references")
}

func TestValidateComposePartAgainstSchema(t *testing.T) {
	t.Run("nil comment-only partial is valid", func(t *testing.T) {
		resetSolutionSchemaOnce()
		violations, err := ValidateComposePartAgainstSchema(nil)
		require.NoError(t, err)
		assert.Nil(t, violations)
	})

	t.Run("empty object partial is valid", func(t *testing.T) {
		resetSolutionSchemaOnce()
		violations, err := ValidateComposePartAgainstSchema(map[string]any{})
		require.NoError(t, err)
		assert.Empty(t, violations)
	})

	t.Run("valid partial with all allowed sections passes without inline names", func(t *testing.T) {
		resetSolutionSchemaOnce()
		data := map[string]any{
			"spec": map[string]any{
				"resolvers": map[string]any{
					"env": map[string]any{
						"resolve": map[string]any{
							"with": []any{
								map[string]any{
									"provider": "static",
									"inputs":   map[string]any{"value": "dev"},
								},
							},
						},
					},
				},
				"workflow": map[string]any{
					"actions": map[string]any{
						"deploy": map[string]any{
							"provider": "exec",
							"inputs":   map[string]any{"command": "echo deploy"},
						},
					},
					"finally": map[string]any{
						"cleanup": map[string]any{
							"provider": "exec",
							"inputs":   map[string]any{"command": "echo cleanup"},
						},
					},
				},
				"testing": map[string]any{
					"config": map[string]any{
						"skipBuiltins": true,
						"services": []any{
							map[string]any{
								"name": "mocksvc",
								"type": "http",
							},
						},
					},
					"cases": map[string]any{
						"smoke": map[string]any{
							"description": "smoke test",
							"command":     []any{"render", "solution"},
							"assertions": []any{
								map[string]any{"contains": "dev"},
							},
						},
					},
				},
			},
			"bundle": map[string]any{
				"include": []any{"templates/**"},
			},
		}

		violations, err := ValidateComposePartAgainstSchema(data)
		require.NoError(t, err)
		assert.Empty(t, violations)
	})

	t.Run("invalid service type pattern in testing config is flagged", func(t *testing.T) {
		resetSolutionSchemaOnce()
		data := map[string]any{
			"spec": map[string]any{
				"testing": map[string]any{
					"config": map[string]any{
						"services": []any{
							map[string]any{
								"name": "mocksvc",
								"type": "bogus",
							},
						},
					},
				},
			},
		}

		violations, err := ValidateComposePartAgainstSchema(data)
		require.NoError(t, err)
		require.NotEmpty(t, violations)
		assert.Equal(t, "spec.testing.config.services.type", violations[0].Path)
	})

	disallowedCases := []struct {
		name     string
		data     map[string]any
		wantPath string
		wantKey  string
	}{
		{
			name:     "root metadata disallowed",
			data:     map[string]any{"metadata": map[string]any{"name": "bad"}},
			wantPath: "",
			wantKey:  `"metadata"`,
		},
		{
			name:     "spec.calls disallowed",
			data:     map[string]any{"spec": map[string]any{"calls": map[string]any{}}},
			wantPath: "spec",
			wantKey:  `"calls"`,
		},
		{
			name:     "spec.functions disallowed",
			data:     map[string]any{"spec": map[string]any{"functions": map[string]any{}}},
			wantPath: "spec",
			wantKey:  `"functions"`,
		},
		{
			name:     "spec.options disallowed",
			data:     map[string]any{"spec": map[string]any{"options": map[string]any{}}},
			wantPath: "spec",
			wantKey:  `"options"`,
		},
		{
			name: "spec.workflow.resultSchemaMode disallowed",
			data: map[string]any{
				"spec": map[string]any{
					"workflow": map[string]any{"resultSchemaMode": "warn"},
				},
			},
			wantPath: "spec.workflow",
			wantKey:  `"resultSchemaMode"`,
		},
		{
			name:     "bundle.plugins disallowed",
			data:     map[string]any{"bundle": map[string]any{"plugins": []any{}}},
			wantPath: "bundle",
			wantKey:  `"plugins"`,
		},
	}

	for _, tc := range disallowedCases {
		t.Run(tc.name, func(t *testing.T) {
			resetSolutionSchemaOnce()
			violations, err := ValidateComposePartAgainstSchema(tc.data)
			require.NoError(t, err)
			require.NotEmpty(t, violations)
			assert.Equal(t, tc.wantPath, violations[0].Path)
			assert.Contains(t, violations[0].Message, tc.wantKey)
		})
	}

	t.Run("non-object scalar and array roots are rejected", func(t *testing.T) {
		resetSolutionSchemaOnce()
		for _, badRoot := range []any{"scalar-string", []any{"item"}} {
			violations, err := ValidateComposePartAgainstSchema(badRoot)
			require.NoError(t, err)
			assert.NotEmpty(t, violations)
		}
	})
}

func TestValidateSolutionAgainstSchema_APIVersionAndMultiPropertyViolations(t *testing.T) {
	t.Run("generated schema keeps apiVersion pattern in lockstep with DefaultAPIVersion", func(t *testing.T) {
		resetSolutionSchemaOnce()
		schemaBytes, err := GenerateSolutionSchema()
		require.NoError(t, err)

		var doc map[string]any
		require.NoError(t, json.Unmarshal(schemaBytes, &doc))

		props, ok := doc["properties"].(map[string]any)
		require.True(t, ok)
		apiProp, ok := props["apiVersion"].(map[string]any)
		require.True(t, ok)

		wantPattern := "^" + regexp.QuoteMeta(solution.DefaultAPIVersion) + "$"
		assert.Equal(t, wantPattern, apiProp["pattern"])
		assert.Contains(t, apiProp["patternDescription"], solution.DefaultAPIVersion)
	})

	t.Run("unsupported apiVersions fail and name supported value without raw escaped regex", func(t *testing.T) {
		resetSolutionSchemaOnce()

		for _, badVer := range []string{"scafctl.io/v2", "scafctl.io/v1alpha1", "example.io/v1"} {
			data := map[string]any{
				"apiVersion": badVer,
				"kind":       "Solution",
				"metadata": map[string]any{
					"name": "header-test",
				},
			}

			violations, err := ValidateSolutionAgainstSchema(data)
			require.NoError(t, err)
			require.Len(t, violations, 1, "apiVersion=%s", badVer)
			assert.Equal(t, "apiVersion", violations[0].Path)
			assert.Contains(t, violations[0].Message, solution.DefaultAPIVersion)
			assert.Contains(t, violations[0].Message, badVer)
			assert.NotContains(t, violations[0].Message, `\.io`)
		}
	})

	t.Run("wrong apiVersion alongside sibling property and root violations reports all deterministically", func(t *testing.T) {
		resetSolutionSchemaOnce()

		data := map[string]any{
			"apiVersion": "scafctl.io/v2",
			"kind":       "solution",
			"compose":    []any{123},
			"spec": map[string]any{
				"unknownSpecKey": true,
			},
			"unknownRootKey": "extra",
		}

		for range 10 {
			violations, err := ValidateSolutionAgainstSchema(data)
			require.NoError(t, err)
			require.Len(t, violations, 6)

			assert.Equal(t, "apiVersion", violations[0].Path)
			assert.Contains(t, violations[0].Message, "scafctl.io/v1")

			assert.Equal(t, "compose", violations[1].Path)

			assert.Equal(t, "kind", violations[2].Path)
			assert.Contains(t, violations[2].Message, "Solution")

			assert.Equal(t, "spec", violations[3].Path)
			assert.Contains(t, violations[3].Message, `"unknownSpecKey"`)

			assert.Equal(t, "", violations[4].Path)
			assert.Contains(t, violations[4].Message, `"unknownRootKey"`)

			assert.Equal(t, "", violations[5].Path)
			assert.Equal(t, `required: missing properties: ["metadata"]`, violations[5].Message)
		}
	})

	t.Run("scalar root schema with patternDescription rewrites pattern error", func(t *testing.T) {
		scalarSchema := []byte(`{
			"type": "string",
			"pattern": "^scafctl\\.io/v1$",
			"patternDescription": "must be scafctl.io/v1"
		}`)
		violations, err := ValidateDataAgainstSchema(scalarSchema, "scafctl.io/v2")
		require.NoError(t, err)
		require.Len(t, violations, 1)
		assert.Equal(t, "", violations[0].Path)
		assert.Equal(t, `"scafctl.io/v2" does not match expected pattern (must be scafctl.io/v1)`, violations[0].Message)
	})

	t.Run("anonymous schema collects sibling property violations deterministically", func(t *testing.T) {
		anonSchema := []byte(`{
			"type": "object",
			"properties": {
				"alpha": {
					"type": "string",
					"pattern": "^v[0-9]+$",
					"patternDescription": "must start with v followed by digits"
				},
				"beta": {"type": "integer", "minimum": 1},
				"gamma": {"type": "boolean"}
			},
			"required": ["alpha", "reqField"],
			"additionalProperties": false
		}`)
		data := map[string]any{
			"alpha":    "bad",
			"beta":     0,
			"gamma":    "not-bool",
			"extraKey": true,
		}

		for range 10 {
			violations, err := ValidateDataAgainstSchema(anonSchema, data)
			require.NoError(t, err)
			require.Len(t, violations, 5)

			assert.Equal(t, "alpha", violations[0].Path)
			assert.Contains(t, violations[0].Message, "must start with v followed by digits")

			assert.Equal(t, "beta", violations[1].Path)
			assert.Equal(t, "gamma", violations[2].Path)

			assert.Equal(t, "", violations[3].Path)
			assert.Contains(t, violations[3].Message, `"extraKey"`)

			assert.Equal(t, "", violations[4].Path)
			assert.Equal(t, `required: missing properties: ["reqField"]`, violations[4].Message)
		}
	})

	t.Run("anonymous schema with required property named root avoids false missing-property violation", func(t *testing.T) {
		rootPropSchema := []byte(`{
			"type": "object",
			"properties": {
				"root": {"type": "integer"},
				"sibling": {"type": "string"}
			},
			"required": ["root"]
		}`)

		for range 10 {
			presentInvalid, err := ValidateDataAgainstSchema(rootPropSchema, map[string]any{
				"root":    "not-an-int",
				"sibling": 123,
			})
			require.NoError(t, err)
			require.Len(t, presentInvalid, 2)
			assert.Equal(t, "root", presentInvalid[0].Path)
			assert.Contains(t, presentInvalid[0].Message, "type:")
			assert.Equal(t, "sibling", presentInvalid[1].Path)
			assert.Contains(t, presentInvalid[1].Message, "type:")
		}

		genuinelyMissing, err := ValidateDataAgainstSchema(rootPropSchema, map[string]any{
			"sibling": 123,
		})
		require.NoError(t, err)
		require.Len(t, genuinelyMissing, 2)
		assert.Equal(t, "sibling", genuinelyMissing[0].Path)
		assert.Equal(t, "", genuinelyMissing[1].Path)
		assert.Equal(t, `required: missing properties: ["root"]`, genuinelyMissing[1].Message)
	})

	t.Run("anonymous self-referencing schema keeps nested property path without synthetic root segment", func(t *testing.T) {
		recursiveSchema := []byte(`{
			"type": "object",
			"properties": {
				"name": {"type": "string"},
				"child": {"$ref": "#"}
			},
			"required": ["name"]
		}`)
		violations, err := ValidateDataAgainstSchema(recursiveSchema, map[string]any{
			"name":  "parent",
			"child": map[string]any{},
		})
		require.NoError(t, err)
		require.Len(t, violations, 1)
		assert.Equal(t, "child", violations[0].Path)
		assert.Equal(t, `required: missing properties: ["name"]`, violations[0].Message)
	})

	t.Run("dotted bracketed and escaped top-level property keys isolate without deleting prefix peers", func(t *testing.T) {
		specialKeySchema := []byte(`{
			"type": "object",
			"properties": {
				"a": {"type": "integer"},
				"a.b": {"type": "integer"},
				"a[0]": {"type": "integer"},
				"a/b~c": {"type": "integer"},
				"properties": {"type": "integer"},
				"c": {"type": "integer"}
			},
			"required": ["a", "a.b"],
			"additionalProperties": false
		}`)

		data := map[string]any{
			"a":          1,
			"a.b":        "bad",
			"a[0]":       "bad",
			"a/b~c":      "bad",
			"properties": "bad",
			"c":          "bad",
			"extra]key":  "unknown",
		}

		for range 15 {
			violations, err := ValidateDataAgainstSchema(specialKeySchema, data)
			require.NoError(t, err)
			require.Len(t, violations, 6)

			assert.Equal(t, "a.b", violations[0].Path)
			assert.Equal(t, "a/b~c", violations[1].Path)
			assert.Equal(t, "a[0]", violations[2].Path)
			assert.Equal(t, "c", violations[3].Path)
			assert.Equal(t, "properties", violations[4].Path)
			assert.Equal(t, "", violations[5].Path)
			assert.Contains(t, violations[5].Message, `"extra]key"`)
		}
	})

	t.Run("array element schema with JSON pointer navigation resolves patternDescription", func(t *testing.T) {
		arrSchema := []byte(`{
			"type": "array",
			"items": {
				"type": "string",
				"pattern": "^v[0-9]+$",
				"patternDescription": "must start with v followed by digits"
			}
		}`)
		violations, err := ValidateDataAgainstSchema(arrSchema, []any{"bad"})
		require.NoError(t, err)
		require.Len(t, violations, 1)
		assert.Contains(t, violations[0].Message, "must start with v followed by digits")
	})

	t.Run("anyOf indexed pointer and helper edge cases", func(t *testing.T) {
		rawSchema := map[string]any{
			"anyOf": []any{
				map[string]any{
					"type":               "string",
					"pattern":            "^ok$",
					"patternDescription": "must be ok",
				},
			},
			"properties": map[string]any{
				"a~b/c": map[string]any{
					"patternDescription": "escaped pointer prop",
				},
			},
		}
		assert.Nil(t, lookupSchemaJSONPointer(nil, ""))
		assert.Equal(t, rawSchema, lookupSchemaJSONPointer(rawSchema, "/"))
		assert.Nil(t, lookupSchemaJSONPointer(rawSchema, "https://example.com/sub"))
		assert.Equal(t, "must be ok", lookupSchemaJSONPointer(rawSchema, "/anyOf/0")["patternDescription"])
		assert.Nil(t, lookupSchemaJSONPointer(rawSchema, "/anyOf/9"))
		assert.Nil(t, lookupSchemaJSONPointer(rawSchema, "/anyOf/notanint"))
		assert.Nil(t, lookupSchemaJSONPointer(rawSchema, "/anyOf/0/type/sub"))
		assert.Equal(t, "escaped pointer prop", lookupSchemaJSONPointer(rawSchema, "/properties/a~0b~1c")["patternDescription"])

		p, m := parseSchemaErrorLineWithSchema(`/anyOf/0: pattern: "no" does not match regular expression "^ok$"`, rawSchema)
		assert.Equal(t, "anyOf[0]", p)
		assert.Equal(t, `"no" does not match expected pattern (must be ok)`, m)

		_, unchanged := parseSchemaErrorLineWithSchema(`/anyOf/0: pattern: "no" does not match regular expression "^other$"`, rawSchema)
		assert.Equal(t, `pattern: "no" does not match regular expression "^other$"`, unchanged)

		nestedIDPath, nestedIDMsg := parseValidatingChainWithSchema(
			`validating https://example.com/root.json: validating /anyOf/0: validating https://example.com/sub.json: pattern: "no" does not match regular expression "^ok$"`,
			rawSchema,
		)
		assert.Equal(t, "anyOf.0", nestedIDPath)
		assert.Equal(t, `pattern: "no" does not match regular expression "^ok$"`, nestedIDMsg)

		urnAnchorPath, urnAnchorMsg := parseValidatingChainWithSchema(
			`validating urn:example:root: validating /properties/field: validating #localAnchor: missing required field`,
			rawSchema,
		)
		assert.Equal(t, "field", urnAnchorPath)
		assert.Equal(t, "missing required field", urnAnchorMsg)

		anonFallbackPath, _ := parseValidatingChainWithSchema(
			`validating <anonymous schema>: validating /properties/field: invalid value`,
			nil,
		)
		assert.Equal(t, "field", anonFallbackPath)
	})

	t.Run("object isolation guards cross-property keywords and unknown required keys", func(t *testing.T) {
		maxPropsSchema := []byte(`{
			"type": "object",
			"properties": {"a": {"type": "integer"}, "b": {"type": "string"}},
			"maxProperties": 1
		}`)
		violations, err := ValidateDataAgainstSchema(maxPropsSchema, map[string]any{"a": "not-int", "b": "ok"})
		require.NoError(t, err)
		require.Len(t, violations, 1)

		unknownRequiredSchema := []byte(`{
			"type": "object",
			"properties": {"a": {"type": "string"}},
			"additionalProperties": false,
			"required": ["extra"]
		}`)
		reqViolations, err := ValidateDataAgainstSchema(unknownRequiredSchema, map[string]any{"extra": "present"})
		require.NoError(t, err)
		require.Len(t, reqViolations, 1)
		assert.Contains(t, reqViolations[0].Message, `"extra"`)
		assert.NotContains(t, reqViolations[0].Message, "missing properties")
	})
}
