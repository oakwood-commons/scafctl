// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package debugprovider

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/logger"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNewDebugProvider(t *testing.T) {
	p := NewDebugProvider()
	require.NotNil(t, p)
	assert.Equal(t, "debug", p.Descriptor().Name)
	assert.Equal(t, "Debug Provider", p.Descriptor().DisplayName)
}

// TestDebugProvider_ExpressionNoMaxLength verifies the expression input has no
// maxLength cap. CEL runtime cost limits are the real DoS guard, so a character
// cap only produces false rejections for large literal expressions.
func TestDebugProvider_ExpressionNoMaxLength(t *testing.T) {
	desc := NewDebugProvider().Descriptor()
	expr := desc.Schema.Properties[fieldExpression]
	require.NotNil(t, expr)
	assert.Nil(t, expr.MaxLength, "expression input must not cap maxLength")
}

func TestDebugProvider_Execute_AllResolverData(t *testing.T) {
	p := NewDebugProvider()
	ctx := logger.WithLogger(context.Background(), logger.Get(0))

	// Add resolver data to context
	resolverData := map[string]any{
		"user":   map[string]any{"name": "John", "age": 30},
		"config": map[string]any{"debug": true},
	}
	ctx = provider.WithResolverContext(ctx, resolverData)

	inputs := map[string]any{}

	output, err := p.Execute(ctx, inputs)
	require.NoError(t, err)
	require.NotNil(t, output)

	data, ok := output.Data.(map[string]any)
	require.True(t, ok)
	assert.True(t, data["success"].(bool))

	// Verify result contains all resolver data
	result, ok := data["result"].(map[string]any)
	require.True(t, ok)
	assert.Contains(t, result, "user")
	assert.Contains(t, result, "config")
}

func TestDebugProvider_Execute_WithExpression(t *testing.T) {
	p := NewDebugProvider()
	ctx := logger.WithLogger(context.Background(), logger.Get(0))

	// Add resolver data to context
	resolverData := map[string]any{
		"user":   map[string]any{"name": "John", "age": 30},
		"config": map[string]any{"debug": true},
	}
	ctx = provider.WithResolverContext(ctx, resolverData)

	inputs := map[string]any{
		"expression": "_.user.name",
	}

	output, err := p.Execute(ctx, inputs)
	require.NoError(t, err)
	require.NotNil(t, output)

	data, ok := output.Data.(map[string]any)
	require.True(t, ok)
	assert.True(t, data["success"].(bool))

	// Verify result is filtered by expression
	assert.Equal(t, "John", data["result"])
}

func TestDebugProvider_Execute_File(t *testing.T) {
	p := NewDebugProvider()
	ctx := logger.WithLogger(context.Background(), logger.Get(0))

	// Add resolver data to context
	resolverData := map[string]any{"test": "data"}
	ctx = provider.WithResolverContext(ctx, resolverData)

	tmpDir := t.TempDir()
	filePath := filepath.Join(tmpDir, "debug.log")

	inputs := map[string]any{
		"destination": "file",
		"file":        filePath,
	}

	output, err := p.Execute(ctx, inputs)
	require.NoError(t, err)
	require.NotNil(t, output)

	// Verify file was created and contains data
	content, err := os.ReadFile(filePath)
	require.NoError(t, err)
	assert.Contains(t, string(content), "test")
}

func TestDebugProvider_Execute_DryRun(t *testing.T) {
	p := NewDebugProvider()
	ctx := logger.WithLogger(context.Background(), logger.Get(0))
	ctx = provider.WithDryRun(ctx, true)

	inputs := map[string]any{
		"expression": "_.user.name",
	}

	output, err := p.Execute(ctx, inputs)
	require.NoError(t, err)
	require.NotNil(t, output)

	data, ok := output.Data.(map[string]any)
	require.True(t, ok)
	assert.True(t, data["_dryRun"].(bool))
}

func TestDebugProvider_Execute_CwdExpression(t *testing.T) {
	p := NewDebugProvider()
	ctx := logger.WithLogger(context.Background(), logger.Get(0))
	resolverData := map[string]any{
		"app":   "demo",
		"__cwd": "/caller/repo",
	}
	ctx = provider.WithResolverContext(ctx, resolverData)

	output, err := p.Execute(ctx, map[string]any{
		"expression": `__cwd + "/" + _.app`,
	})
	require.NoError(t, err)
	require.NotNil(t, output)

	data, ok := output.Data.(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "/caller/repo/demo", data["result"])
	assert.Equal(t, "/caller/repo", resolverData["__cwd"], "resolverData must not be mutated")

	for _, iter := range []*provider.IterationContext{
		{Item: "/spoof", Index: 0, ItemAlias: "__cwd"},
		{Item: "/spoof", Index: 0, IndexAlias: "__cwd"},
	} {
		_, err = p.Execute(provider.WithIterationContext(ctx, iter), map[string]any{"expression": `__cwd`})
		require.ErrorContains(t, err, "reserved")
	}
}

func TestDebugProvider_Execute_RequestExpression(t *testing.T) {
	p := NewDebugProvider()
	baseCtx := logger.WithLogger(context.Background(), logger.Get(0))

	outCLI, err := p.Execute(baseCtx, map[string]any{
		"expression": `__request.authenticated`,
	})
	require.NoError(t, err)
	assert.Equal(t, false, outCLI.Data.(map[string]any)["result"])

	reqMeta := provider.DefaultCLIRequestMap()
	reqMeta["authenticated"] = true
	reqMeta["callerType"] = "user"
	apiCtx := provider.WithRequestMetadata(baseCtx, reqMeta)

	outAPI, err := p.Execute(apiCtx, map[string]any{
		"expression": `__request.callerType`,
	})
	require.NoError(t, err)
	assert.Equal(t, "user", outAPI.Data.(map[string]any)["result"])
}

func TestDebugProvider_Execute_OutputDirExpression(t *testing.T) {
	p := NewDebugProvider()
	baseCtx := logger.WithLogger(context.Background(), logger.Get(0))
	resolverData := map[string]any{
		"env":         "prod",
		"__outputDir": "/tmp/out",
	}
	ctx := provider.WithResolverContext(baseCtx, resolverData)

	out, err := p.Execute(ctx, map[string]any{
		"expression": `__outputDir + ":" + _.env + ":" + string(!("__outputDir" in _))`,
	})
	require.NoError(t, err)
	assert.Equal(t, "/tmp/out:prod:true", out.Data.(map[string]any)["result"])
	assert.Contains(t, resolverData, "__outputDir", "resolverData must not be mutated")
}
