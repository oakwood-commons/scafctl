// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package sleepprovider

import (
	"context"
	"testing"
	"time"

	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDescriptor(t *testing.T) {
	desc := New().Descriptor()
	require.NotNil(t, desc)
	require.NoError(t, provider.ValidateDescriptor(desc))
	assert.Equal(t, "sleep", desc.Name)
	assert.Equal(t, "Sleep Provider", desc.DisplayName)
	assert.Equal(t, "v1", desc.APIVersion)
	assert.Equal(t, "1.0.0", desc.Version.String())
	assert.Len(t, desc.Capabilities, 5)
	assert.NotNil(t, desc.Schema)
	assert.Len(t, desc.OutputSchemas, 5)
	assert.Len(t, desc.Examples, 4)
}

func TestExecute_Success(t *testing.T) {
	mock := &MockSleepOps{}
	p := New(WithOps(mock))

	output, err := p.Execute(context.Background(), map[string]any{
		"duration": "250ms",
	})
	require.NoError(t, err)
	require.NotNil(t, output)

	data := output.Data.(map[string]any)
	assert.True(t, data["success"].(bool))
	assert.Equal(t, "250ms", data["duration"])
	assert.NotEmpty(t, data["elapsed"])
	assert.Equal(t, []time.Duration{250 * time.Millisecond}, mock.Durations)
}

func TestExecute_DefaultOps(t *testing.T) {
	p := New()
	start := time.Now()
	output, err := p.Execute(context.Background(), map[string]any{
		"duration": "20ms",
	})
	elapsed := time.Since(start)

	require.NoError(t, err)
	data := output.Data.(map[string]any)
	assert.True(t, data["success"].(bool))
	assert.GreaterOrEqual(t, elapsed, 15*time.Millisecond)
}

func TestExecute_Errors(t *testing.T) {
	p := New()
	tests := []struct {
		name  string
		input any
		want  string
	}{
		{"invalid input type", "1s", "expected map[string]any"},
		{"missing duration", map[string]any{}, "duration is required"},
		{"invalid duration", map[string]any{"duration": "invalid"}, "invalid duration format"},
		{"negative duration", map[string]any{"duration": "-5s"}, "duration cannot be negative"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			output, err := p.Execute(context.Background(), tc.input)
			require.Error(t, err)
			assert.Nil(t, output)
			assert.Contains(t, err.Error(), tc.want)
		})
	}
}

func TestExecute_ContextCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(25 * time.Millisecond)
		cancel()
	}()

	start := time.Now()
	output, err := New().Execute(ctx, map[string]any{"duration": "5s"})
	elapsed := time.Since(start)

	require.Error(t, err)
	assert.Nil(t, output)
	assert.Contains(t, err.Error(), "sleep interrupted")
	assert.Less(t, elapsed, 2*time.Second)
}

func TestExecute_DryRun(t *testing.T) {
	mock := &MockSleepOps{}
	p := New(WithOps(mock))
	ctx := provider.WithDryRun(context.Background(), true)

	output, err := p.Execute(ctx, map[string]any{"duration": "5s"})
	require.NoError(t, err)
	assert.Empty(t, mock.Durations)

	data := output.Data.(map[string]any)
	assert.Equal(t, true, data["_dryRun"])
	assert.Equal(t, "5s", data["duration"])
	assert.Equal(t, "0s", data["elapsed"])

	_, err = p.Execute(ctx, map[string]any{"duration": "bad"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "invalid duration format")

	_, err = p.Execute(ctx, map[string]any{"duration": "-1s"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "duration cannot be negative")
}

func TestWhatIf(t *testing.T) {
	whatIf := New().Descriptor().WhatIf
	require.NotNil(t, whatIf)

	msg, err := whatIf(context.Background(), map[string]any{"duration": "5s"})
	require.NoError(t, err)
	assert.Equal(t, "Would sleep for 5s", msg)

	msg, err = whatIf(context.Background(), map[string]any{})
	require.NoError(t, err)
	assert.Equal(t, "Would sleep for configured duration", msg)
}

func TestExecute_CapabilityOutputShapes(t *testing.T) {
	for _, dryRun := range []bool{false, true} {
		for _, tc := range []struct {
			cap      provider.Capability
			wantKeys []string
		}{
			{cap: provider.CapabilityFrom, wantKeys: []string{"duration", "elapsed"}},
			{cap: provider.CapabilityTransform, wantKeys: []string{"duration", "elapsed"}},
			{cap: provider.CapabilityValidation, wantKeys: []string{"valid", "errors", "duration", "elapsed"}},
			{cap: provider.CapabilityAuthentication, wantKeys: []string{"authenticated", "token", "duration", "elapsed"}},
			{cap: provider.CapabilityAction, wantKeys: []string{"success", "duration", "elapsed"}},
		} {
			p := New(WithOps(&MockSleepOps{}))
			ctx := provider.WithExecutionMode(context.Background(), tc.cap)
			ctx = provider.WithDryRun(ctx, dryRun)
			out, err := p.Execute(ctx, map[string]any{"duration": "10ms"})
			require.NoError(t, err)
			data, ok := out.Data.(map[string]any)
			require.True(t, ok)
			for _, k := range tc.wantKeys {
				assert.Contains(t, data, k)
			}
			if dryRun {
				assert.Equal(t, true, data["_dryRun"])
			}
		}
	}
}
