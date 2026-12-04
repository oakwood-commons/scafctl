// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package resolver

import (
	"encoding/json"
	"reflect"
	"strconv"
	"testing"
	"time"

	"github.com/oakwood-commons/scafctl/pkg/celexp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

// TestPhaseStepCaps_TagsMatchConstants guards against drift between the phase
// step-count constants and the maxItems struct tags they document. The tags
// must be literals (Go struct tags cannot reference constants), so this test
// is the single source of truth keeping the two in sync.
func TestPhaseStepCaps_TagsMatchConstants(t *testing.T) {
	tests := []struct {
		name     string
		typ      reflect.Type
		field    string
		expected int
	}{
		{"resolve phase", reflect.TypeOf(ResolvePhase{}), "With", maxResolveSteps},
		{"transform phase", reflect.TypeOf(TransformPhase{}), "With", maxTransformSteps},
		{"validate phase", reflect.TypeOf(ValidatePhase{}), "With", maxValidateSteps},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			field, ok := tt.typ.FieldByName(tt.field)
			require.True(t, ok, "field %s not found on %s", tt.field, tt.typ.Name())
			tag := field.Tag.Get("maxItems")
			require.NotEmpty(t, tag, "maxItems tag missing on %s.%s", tt.typ.Name(), tt.field)
			assert.Equal(t, tt.expected, mustAtoi(t, tag),
				"maxItems tag on %s.%s must match the documented constant", tt.typ.Name(), tt.field)
		})
	}
}

func mustAtoi(t *testing.T, s string) int {
	t.Helper()
	n, err := strconv.Atoi(s)
	require.NoError(t, err, "maxItems tag %q is not an integer", s)
	return n
}

func TestResolverType_Constants(t *testing.T) {
	tests := []struct {
		name     string
		value    Type
		expected string
	}{
		{"string type", TypeString, "string"},
		{"int type", TypeInt, "int"},
		{"float type", TypeFloat, "float"},
		{"bool type", TypeBool, "bool"},
		{"array type", TypeArray, "array"},
		{"any type", TypeAny, "any"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.expected, string(tt.value))
		})
	}
}

func TestErrorBehavior_Constants(t *testing.T) {
	tests := []struct {
		name     string
		value    ErrorBehavior
		expected string
	}{
		{"fail behavior", ErrorBehaviorFail, "fail"},
		{"continue behavior", ErrorBehaviorContinue, "continue"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.expected, string(tt.value))
		})
	}
}

func TestResolver_Structure(t *testing.T) {
	timeout := 30 * time.Second
	expr := celexp.Expression("_.env == 'prod'")

	resolver := Resolver{
		Name:        "test-resolver",
		Description: "A test resolver",
		DisplayName: "Test Resolver",
		Sensitive:   true,
		Internal:    true,
		Example:     "example-value",
		Type:        TypeString,
		When: &Condition{
			Expr: &expr,
		},
		Timeout: &timeout,
		Resolve: &ResolvePhase{
			With: []ProviderSource{
				{
					Provider: "parameter",
					Inputs: map[string]*ValueRef{
						"key": {Literal: "test-key"},
					},
				},
			},
		},
		Transform: &TransformPhase{
			With: []ProviderTransform{
				{
					Provider: "cel",
					Inputs: map[string]*ValueRef{
						"expr": {Literal: "value.toUpper()"},
					},
				},
			},
		},
		Validate: &ValidatePhase{
			With: []ProviderValidation{
				{
					Provider: "validation",
					Inputs: map[string]*ValueRef{
						"rule": {Literal: "len(value) > 0"},
					},
				},
			},
		},
	}

	assert.Equal(t, "test-resolver", resolver.Name)
	assert.Equal(t, "A test resolver", resolver.Description)
	assert.Equal(t, "Test Resolver", resolver.DisplayName)
	assert.True(t, resolver.Sensitive)
	assert.True(t, resolver.Internal)
	assert.Equal(t, "example-value", resolver.Example)
	assert.Equal(t, TypeString, resolver.Type)
	require.NotNil(t, resolver.When)
	require.NotNil(t, resolver.When.Expr)
	assert.Equal(t, "_.env == 'prod'", string(*resolver.When.Expr))
	require.NotNil(t, resolver.Timeout)
	assert.Equal(t, 30*time.Second, *resolver.Timeout)
	require.NotNil(t, resolver.Resolve)
	assert.Len(t, resolver.Resolve.With, 1)
	require.NotNil(t, resolver.Transform)
	assert.Len(t, resolver.Transform.With, 1)
	require.NotNil(t, resolver.Validate)
	assert.Len(t, resolver.Validate.With, 1)
}

func TestResolverConfig_Defaults(t *testing.T) {
	config := Config{
		MaxValueSizeBytes:  10 * 1024 * 1024, // 10MB
		WarnValueSizeBytes: 1 * 1024 * 1024,  // 1MB
		MaxConcurrency:     10,
		PhaseTimeout:       5 * time.Minute,
	}

	assert.Equal(t, int64(10*1024*1024), config.MaxValueSizeBytes)
	assert.Equal(t, int64(1*1024*1024), config.WarnValueSizeBytes)
	assert.Equal(t, 10, config.MaxConcurrency)
	assert.Equal(t, 5*time.Minute, config.PhaseTimeout)
}

func TestProviderSource_OnError(t *testing.T) {
	tests := []struct {
		name            string
		source          ProviderSource
		expectedOnError ErrorBehavior
	}{
		{
			name: "default error behavior",
			source: ProviderSource{
				Provider: "parameter",
				Inputs:   map[string]*ValueRef{},
			},
			expectedOnError: "", // Empty string for default
		},
		{
			name: "explicit fail behavior",
			source: ProviderSource{
				Provider: "parameter",
				Inputs:   map[string]*ValueRef{},
				OnError:  ErrorBehaviorFail,
			},
			expectedOnError: ErrorBehaviorFail,
		},
		{
			name: "continue behavior",
			source: ProviderSource{
				Provider: "parameter",
				Inputs:   map[string]*ValueRef{},
				OnError:  ErrorBehaviorContinue,
			},
			expectedOnError: ErrorBehaviorContinue,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.expectedOnError, tt.source.OnError)
		})
	}
}

func TestCondition_Structure(t *testing.T) {
	expr := celexp.Expression("_.env == 'prod'")
	condition := Condition{
		Expr: &expr,
	}

	require.NotNil(t, condition.Expr)
	assert.Equal(t, "_.env == 'prod'", string(*condition.Expr))
}

func TestResolvePhase_Structure(t *testing.T) {
	expr := celexp.Expression("value != null")
	phase := ResolvePhase{
		With: []ProviderSource{
			{
				Provider: "parameter",
				Inputs: map[string]*ValueRef{
					"key": {Literal: "test-key"},
				},
			},
		},
		Until: &Condition{
			Expr: &expr,
		},
	}

	assert.Len(t, phase.With, 1)
	assert.Equal(t, "parameter", phase.With[0].Provider)
	require.NotNil(t, phase.Until)
	require.NotNil(t, phase.Until.Expr)
	assert.Equal(t, "value != null", string(*phase.Until.Expr))
}

func TestTransformPhase_Structure(t *testing.T) {
	phase := TransformPhase{
		With: []ProviderTransform{
			{
				Provider: "cel",
				Inputs: map[string]*ValueRef{
					"expr": {Literal: "value.toUpper()"},
				},
			},
		},
	}

	assert.Len(t, phase.With, 1)
	assert.Equal(t, "cel", phase.With[0].Provider)
}

func TestValidatePhase_Structure(t *testing.T) {
	phase := ValidatePhase{
		With: []ProviderValidation{
			{
				Provider: "validation",
				Inputs: map[string]*ValueRef{
					"rule": {Literal: "len(value) > 0"},
				},
				Message: &ValueRef{
					Literal: "Value must not be empty",
				},
			},
		},
	}

	assert.Len(t, phase.With, 1)
	assert.Equal(t, "validation", phase.With[0].Provider)
	require.NotNil(t, phase.With[0].Message)
	assert.Equal(t, "Value must not be empty", phase.With[0].Message.Literal)
}

func TestProviderValidation_WithMessage(t *testing.T) {
	validation := ProviderValidation{
		Provider: "validation",
		Inputs: map[string]*ValueRef{
			"rule": {Literal: "len(value) > 5"},
		},
		Message: &ValueRef{
			Literal: "Value must be at least 6 characters",
		},
	}

	assert.Equal(t, "validation", validation.Provider)
	require.NotNil(t, validation.Message)
	assert.Equal(t, "Value must be at least 6 characters", validation.Message.Literal)
}

func TestCondition_UnmarshalYAML(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		input    string
		wantExpr string
		wantErr  bool
	}{
		{
			name:     "string shorthand",
			input:    `"_.environment == 'prod'"`,
			wantExpr: "_.environment == 'prod'",
		},
		{
			name:     "bool true",
			input:    `true`,
			wantExpr: "true",
		},
		{
			name:     "bool false",
			input:    `false`,
			wantExpr: "false",
		},
		{
			name:     "object form",
			input:    "expr: \"_.environment == 'prod'\"",
			wantExpr: "_.environment == 'prod'",
		},
		{
			name:    "invalid type (number)",
			input:   `42`,
			wantErr: true,
		},
		{
			name:    "invalid type (array)",
			input:   `[1, 2, 3]`,
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			var cond Condition
			err := yaml.Unmarshal([]byte(tt.input), &cond)

			if tt.wantErr {
				require.Error(t, err)
				assert.Contains(t, err.Error(), "invalid condition")
				return
			}

			require.NoError(t, err)
			require.NotNil(t, cond.Expr)
			assert.Equal(t, tt.wantExpr, string(*cond.Expr))
		})
	}
}

func TestCondition_UnmarshalJSON(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		input    string
		wantExpr string
		wantErr  bool
	}{
		{
			name:     "string shorthand",
			input:    `"_.environment == 'prod'"`,
			wantExpr: "_.environment == 'prod'",
		},
		{
			name:     "bool true",
			input:    `true`,
			wantExpr: "true",
		},
		{
			name:     "bool false",
			input:    `false`,
			wantExpr: "false",
		},
		{
			name:     "object form",
			input:    `{"expr": "_.environment == 'prod'"}`,
			wantExpr: "_.environment == 'prod'",
		},
		{
			name:    "invalid type (number)",
			input:   `42`,
			wantErr: true,
		},
		{
			name:    "empty object (missing expr)",
			input:   `{}`,
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			var cond Condition
			err := json.Unmarshal([]byte(tt.input), &cond)

			if tt.wantErr {
				require.Error(t, err)
				assert.Contains(t, err.Error(), "invalid condition")
				return
			}

			require.NoError(t, err)
			require.NotNil(t, cond.Expr)
			assert.Equal(t, tt.wantExpr, string(*cond.Expr))
		})
	}
}

func TestCondition_UnmarshalYAML_ExpressionAlias(t *testing.T) {
	t.Parallel()

	t.Run("expression alias", func(t *testing.T) {
		t.Parallel()
		var cond Condition
		err := yaml.Unmarshal([]byte("expression: \"_.env == 'prod'\""), &cond)
		require.NoError(t, err)
		require.NotNil(t, cond.Expr)
		assert.Equal(t, "_.env == 'prod'", string(*cond.Expr))
	})

	t.Run("both expr and expression rejected", func(t *testing.T) {
		t.Parallel()
		var cond Condition
		err := yaml.Unmarshal([]byte("expr: \"a\"\nexpression: \"b\""), &cond)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "not both")
	})

	t.Run("null is unset", func(t *testing.T) {
		t.Parallel()
		var cond Condition
		err := yaml.Unmarshal([]byte("null"), &cond)
		require.NoError(t, err)
		assert.Nil(t, cond.Expr)
	})

	t.Run("empty object missing expr and expression", func(t *testing.T) {
		t.Parallel()
		var cond Condition
		err := yaml.Unmarshal([]byte("{}"), &cond)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "expected object with 'expr' or 'expression'")
	})

	t.Run("object unknown key rejected", func(t *testing.T) {
		t.Parallel()
		var cond Condition
		err := yaml.Unmarshal([]byte("other: value"), &cond)
		require.Error(t, err)
		assert.Contains(t, err.Error(), `unknown key "other"`)
	})
}

func TestCondition_UnmarshalJSON_ExpressionAlias(t *testing.T) {
	t.Parallel()

	t.Run("expression alias", func(t *testing.T) {
		t.Parallel()
		var cond Condition
		err := json.Unmarshal([]byte(`{"expression": "_.env == 'prod'"}`), &cond)
		require.NoError(t, err)
		require.NotNil(t, cond.Expr)
		assert.Equal(t, "_.env == 'prod'", string(*cond.Expr))
	})

	t.Run("both expr and expression rejected", func(t *testing.T) {
		t.Parallel()
		var cond Condition
		err := json.Unmarshal([]byte(`{"expr": "a", "expression": "b"}`), &cond)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "not both")
	})

	t.Run("null is unset", func(t *testing.T) {
		t.Parallel()
		var cond Condition
		err := json.Unmarshal([]byte(`null`), &cond)
		require.NoError(t, err)
		assert.Nil(t, cond.Expr)
	})

	t.Run("unknown key rejected", func(t *testing.T) {
		t.Parallel()
		var cond Condition
		err := json.Unmarshal([]byte(`{"other": "value"}`), &cond)
		require.Error(t, err)
		assert.Contains(t, err.Error(), `unknown key "other"`)
	})
}

func TestCondition_UnmarshalYAML_InResolver(t *testing.T) {
	t.Parallel()

	yamlInput := `
name: myResolver
when: "_.env == 'prod'"
`
	var r Resolver
	err := yaml.Unmarshal([]byte(yamlInput), &r)
	require.NoError(t, err)
	require.NotNil(t, r.When)
	require.NotNil(t, r.When.Expr)
	assert.Equal(t, "_.env == 'prod'", string(*r.When.Expr))

	var nullWhen Resolver
	err = yaml.Unmarshal([]byte("name: nullWhenResolver\nwhen: null\n"), &nullWhen)
	require.NoError(t, err)
	if nullWhen.When != nil {
		assert.Nil(t, nullWhen.When.Expr)
	}
}

func TestResolver_ImmutableField_YAML(t *testing.T) {
	t.Parallel()

	t.Run("unmarshal immutable true", func(t *testing.T) {
		t.Parallel()
		input := `
name: cluster_id
type: string
immutable: true
`
		var r Resolver
		err := yaml.Unmarshal([]byte(input), &r)
		require.NoError(t, err)
		assert.True(t, r.Immutable)
	})

	t.Run("unmarshal immutable defaults to false", func(t *testing.T) {
		t.Parallel()
		input := `
name: regular
type: string
`
		var r Resolver
		err := yaml.Unmarshal([]byte(input), &r)
		require.NoError(t, err)
		assert.False(t, r.Immutable)
	})

	t.Run("marshal omits immutable when false", func(t *testing.T) {
		t.Parallel()
		r := Resolver{Name: "test"}
		data, err := yaml.Marshal(&r)
		require.NoError(t, err)
		assert.NotContains(t, string(data), "immutable")
	})

	t.Run("marshal includes immutable when true", func(t *testing.T) {
		t.Parallel()
		r := Resolver{Name: "test", Immutable: true}
		data, err := yaml.Marshal(&r)
		require.NoError(t, err)
		assert.Contains(t, string(data), "immutable: true")
	})
}

func TestResolver_ImmutableField_JSON(t *testing.T) {
	t.Parallel()

	t.Run("roundtrip", func(t *testing.T) {
		t.Parallel()
		r := Resolver{Name: "cluster_id", Immutable: true, Type: "string"}
		data, err := json.Marshal(&r)
		require.NoError(t, err)
		assert.Contains(t, string(data), `"immutable":true`)

		var decoded Resolver
		err = json.Unmarshal(data, &decoded)
		require.NoError(t, err)
		assert.True(t, decoded.Immutable)
	})

	t.Run("omits immutable when false", func(t *testing.T) {
		t.Parallel()
		r := Resolver{Name: "test"}
		data, err := json.Marshal(&r)
		require.NoError(t, err)
		assert.NotContains(t, string(data), "immutable")
	})
}
