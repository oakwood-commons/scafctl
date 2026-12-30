// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package envprovider

import (
	"context"
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/runmode"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDescriptor(t *testing.T) {
	p := New()
	desc := p.Descriptor()
	require.NotNil(t, desc)
	require.NoError(t, provider.ValidateDescriptor(desc))

	assert.Equal(t, "env", desc.Name)
	assert.Equal(t, "1.0.0", desc.Version.String())
	assert.Equal(t, "system", desc.Category)
	assert.Equal(t, []provider.Capability{provider.CapabilityFrom}, desc.Capabilities)
	assert.Contains(t, desc.SensitiveFields, "value")
	assert.Equal(t, []string{"set", "unset"}, desc.WriteOperations)
	assert.NotNil(t, desc.Schema)
	assert.NotEmpty(t, desc.Schema.Properties)
	assert.NotNil(t, desc.OutputSchemas[provider.CapabilityFrom])
}

func TestExecute_Get(t *testing.T) {
	mockOps := NewMockEnvOps()
	p := New(WithOps(mockOps))

	testKey := "TEST_ENV_VAR_GET"
	testValue := "test-value-123"
	mockOps.Set(testKey, testValue)

	output, err := p.Execute(context.Background(), map[string]any{
		"operation": "get",
		"name":      testKey,
	})
	require.NoError(t, err)
	require.NotNil(t, output)

	data := output.Data.(map[string]any)
	assert.Equal(t, "get", data["operation"])
	assert.Equal(t, testKey, data["name"])
	assert.Equal(t, testValue, data["value"])
	assert.Equal(t, true, data["exists"])
}

func TestExecute_Get_NotExists(t *testing.T) {
	mockOps := NewMockEnvOps()
	p := New(WithOps(mockOps))

	output, err := p.Execute(context.Background(), map[string]any{
		"operation": "get",
		"name":      "TEST_ENV_VAR_NOT_EXISTS",
	})
	require.NoError(t, err)
	require.NotNil(t, output)

	data := output.Data.(map[string]any)
	assert.Equal(t, "get", data["operation"])
	assert.Equal(t, "", data["value"])
	assert.Equal(t, false, data["exists"])
}

func TestExecute_Get_WithDefault(t *testing.T) {
	mockOps := NewMockEnvOps()
	p := New(WithOps(mockOps))

	output, err := p.Execute(context.Background(), map[string]any{
		"operation": "get",
		"name":      "TEST_ENV_VAR_DEFAULT",
		"default":   "default-value",
	})
	require.NoError(t, err)
	require.NotNil(t, output)

	data := output.Data.(map[string]any)
	assert.Equal(t, "default-value", data["value"])
	assert.Equal(t, false, data["exists"])
}

func TestExecute_Get_Raw(t *testing.T) {
	mockOps := NewMockEnvOps()
	p := New(WithOps(mockOps))
	mockOps.Set("RAW_VAR", "raw-value")

	for _, mode := range []provider.Capability{provider.CapabilityFrom, provider.CapabilityTransform} {
		ctx := provider.WithExecutionMode(context.Background(), mode)
		output, err := p.Execute(ctx, map[string]any{
			"operation": "get",
			"name":      "RAW_VAR",
			"raw":       true,
		})
		require.NoError(t, err)
		require.NotNil(t, output)
		assert.Equal(t, "raw-value", output.Data)
	}

	// No execution mode in context: raw is ignored and the full map is returned.
	output, err := p.Execute(context.Background(), map[string]any{
		"operation": "get",
		"name":      "RAW_VAR",
		"raw":       true,
	})
	require.NoError(t, err)
	data := output.Data.(map[string]any)
	assert.Equal(t, "raw-value", data["value"])
}

func TestExecute_SetAndUnset(t *testing.T) {
	mockOps := NewMockEnvOps()
	p := New(WithOps(mockOps))

	output, err := p.Execute(context.Background(), map[string]any{
		"operation": "set",
		"name":      "TEST_ENV_VAR_SET",
		"value":     "new-value-456",
	})
	require.NoError(t, err)
	actual, exists := mockOps.Get("TEST_ENV_VAR_SET")
	assert.True(t, exists)
	assert.Equal(t, "new-value-456", actual)
	data := output.Data.(map[string]any)
	assert.Equal(t, "new-value-456", data["value"])
	assert.Contains(t, output.Metadata, "warning")

	unsetOut, err := p.Execute(context.Background(), map[string]any{
		"operation": "unset",
		"name":      "TEST_ENV_VAR_SET",
	})
	require.NoError(t, err)
	_, exists = mockOps.Get("TEST_ENV_VAR_SET")
	assert.False(t, exists)
	assert.Equal(t, "unset", unsetOut.Data.(map[string]any)["operation"])
}

func TestExecute_List(t *testing.T) {
	mockOps := NewMockEnvOps()
	p := New(WithOps(mockOps))

	mockOps.Set("TEST_PREFIX_VAR1", "value1")
	mockOps.Set("TEST_PREFIX_VAR2", "value2")
	mockOps.Set("OTHER_VAR", "should-not-appear")

	_, err := p.Execute(context.Background(), map[string]any{
		"operation": "list",
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "prefix is required")

	output, err := p.Execute(context.Background(), map[string]any{
		"operation": "list",
		"prefix":    "TEST_PREFIX_",
	})
	require.NoError(t, err)

	data := output.Data.(map[string]any)
	variables := data["variables"].(map[string]string)
	assert.Equal(t, 2, data["count"])
	assert.Equal(t, "value1", variables["TEST_PREFIX_VAR1"])
	assert.Equal(t, "value2", variables["TEST_PREFIX_VAR2"])
	assert.NotContains(t, variables, "OTHER_VAR")
}

func TestExecute_DryRun(t *testing.T) {
	mockOps := NewMockEnvOps()
	p := New(WithOps(mockOps))
	ctx := provider.WithDryRun(context.Background(), true)

	tests := []struct {
		name   string
		inputs map[string]any
		check  func(t *testing.T, out *provider.Output)
	}{
		{
			name:   "get",
			inputs: map[string]any{"operation": "get", "name": "TEST_VAR"},
			check: func(t *testing.T, out *provider.Output) {
				t.Helper()
				data := out.Data.(map[string]any)
				assert.Contains(t, data["value"], "DRY-RUN")
				assert.Equal(t, false, data["exists"])
			},
		},
		{
			name:   "set does not mutate or echo sensitive value",
			inputs: map[string]any{"operation": "set", "name": "DRY_SET", "value": "top-secret-val"},
			check: func(t *testing.T, out *provider.Output) {
				t.Helper()
				_, exists := mockOps.Get("DRY_SET")
				assert.False(t, exists)
				valStr, _ := out.Data.(map[string]any)["value"].(string)
				assert.NotContains(t, valStr, "top-secret-val")
				assert.Contains(t, valStr, "DRY-RUN")
			},
		},
		{
			name:   "list",
			inputs: map[string]any{"operation": "list"},
			check: func(t *testing.T, out *provider.Output) {
				t.Helper()
				assert.Empty(t, out.Data.(map[string]any)["variables"])
				assert.Equal(t, 0, out.Data.(map[string]any)["count"])
			},
		},
		{
			name:   "unset does not mutate",
			inputs: map[string]any{"operation": "unset", "name": "KEEP_ME"},
			check: func(t *testing.T, _ *provider.Output) {
				t.Helper()
				val, exists := mockOps.Get("KEEP_ME")
				assert.True(t, exists)
				assert.Equal(t, "keep", val)
			},
		},
	}

	mockOps.Set("KEEP_ME", "keep")
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			out, err := p.Execute(ctx, tc.inputs)
			require.NoError(t, err)
			assert.Equal(t, true, out.Metadata["dryRun"])
			tc.check(t, out)
		})
	}
}

func TestExecute_Errors(t *testing.T) {
	mockOps := NewMockEnvOps()
	mockOps.SetenvErr = true
	mockOps.UnsetenvErr = true
	p := New(WithOps(mockOps))

	tests := []struct {
		name  string
		input any
		want  string
	}{
		{"bad input type", "invalid", "expected map[string]any"},
		{"missing op", map[string]any{"name": "X"}, "operation is required"},
		{"unsupported op", map[string]any{"operation": "bogus"}, "unsupported operation"},
		{"get missing name", map[string]any{"operation": "get"}, "name is required"},
		{"set missing name", map[string]any{"operation": "set", "value": "v"}, "name is required"},
		{"set missing value", map[string]any{"operation": "set", "name": "K"}, "value is required"},
		{"unset missing name", map[string]any{"operation": "unset"}, "name is required"},
		{"set error", map[string]any{"operation": "set", "name": "K", "value": "V"}, "failed to set environment variable"},
		{"unset error", map[string]any{"operation": "unset", "name": "K"}, "failed to unset environment variable"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := p.Execute(context.Background(), tc.input)
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.want)
		})
	}
}

func TestExecute_APISandbox(t *testing.T) {
	mockOps := NewMockEnvOps()
	mockOps.Set("APP_REGION", "us-east-1")
	mockOps.Set("SECRET_TOKEN", "hidden")
	p := New(WithOps(mockOps))

	cfg := &config.Config{
		APIServer: config.APIServerConfig{
			Sandbox: config.APISandboxConfig{
				AllowedEnvPrefixes: []string{"APP_"},
			},
		},
	}
	ctx := runmode.WithMode(config.WithConfig(context.Background(), cfg), runmode.API)

	out, err := p.Execute(ctx, map[string]any{"operation": "get", "name": "APP_REGION"})
	require.NoError(t, err)
	assert.Equal(t, "us-east-1", out.Data.(map[string]any)["value"])

	_, err = p.Execute(ctx, map[string]any{"operation": "get", "name": "SECRET_TOKEN"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "not permitted in API server mode")

	listOut, err := p.Execute(ctx, map[string]any{"operation": "list", "prefix": "APP_"})
	require.NoError(t, err)
	assert.Equal(t, 1, listOut.Data.(map[string]any)["count"])

	_, err = p.Execute(ctx, map[string]any{"operation": "set", "name": "APP_REGION", "value": "x"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "not permitted in API server mode")
}

func TestDefaultEnvOps(t *testing.T) {
	d := &DefaultEnvOps{}
	t.Setenv("TEST_LOOKUP_KEY_BUILTIN", "test-value")
	val, ok := d.LookupEnv("TEST_LOOKUP_KEY_BUILTIN")
	assert.True(t, ok)
	assert.Equal(t, "test-value", val)

	_, ok = d.LookupEnv("NON_EXISTENT_KEY_XYZ123_BUILTIN")
	assert.False(t, ok)

	assert.NoError(t, d.Setenv("TEST_SET_KEY_BUILTIN", "set-value"))
	t.Cleanup(func() { _ = d.Unsetenv("TEST_SET_KEY_BUILTIN") })
	assert.NoError(t, d.Unsetenv("TEST_SET_KEY_BUILTIN"))
}

func TestWhatIf(t *testing.T) {
	p := New()
	whatIf := p.Descriptor().WhatIf
	require.NotNil(t, whatIf)

	tests := []struct {
		name     string
		inputs   any
		contains string
	}{
		{"get", map[string]any{"operation": "get", "name": "HOME"}, `Read environment variable "HOME"`},
		{"get with default", map[string]any{"operation": "get", "name": "HOME", "default": "/home/d"}, `default: "/home/d"`},
		{"set", map[string]any{"operation": "set", "name": "FOO", "value": "secret"}, `Set environment variable "FOO"`},
		{"list", map[string]any{"operation": "list", "prefix": "APP_"}, `prefix "APP_"`},
		{"unset", map[string]any{"operation": "unset", "name": "BAR"}, `Remove environment variable "BAR"`},
		{"unknown", map[string]any{"operation": "bogus"}, "Unknown env operation"},
		{"non-map", "bad", ""},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			msg, err := whatIf(context.Background(), tc.inputs)
			require.NoError(t, err)
			if tc.contains == "" {
				assert.Empty(t, msg)
			} else {
				assert.Contains(t, msg, tc.contains)
				assert.NotContains(t, msg, "secret")
			}
		})
	}
}
