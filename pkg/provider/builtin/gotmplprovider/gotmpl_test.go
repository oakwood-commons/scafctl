// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package gotmplprovider

import (
	"context"
	"strings"
	"testing"
	"text/template"

	"github.com/Masterminds/sprig/v3"
	"github.com/oakwood-commons/scafctl/pkg/gotmpl"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNewGoTemplateProvider(t *testing.T) {
	p := NewGoTemplateProvider()
	require.NotNil(t, p)

	desc := p.Descriptor()
	require.NotNil(t, desc)

	assert.Equal(t, ProviderName, desc.Name)
	assert.Equal(t, "Go Template Provider", desc.DisplayName)
	assert.Equal(t, "v1", desc.APIVersion)
	assert.NotNil(t, desc.Version)
	assert.Contains(t, desc.Capabilities, provider.CapabilityTransform)
	assert.Contains(t, desc.Capabilities, provider.CapabilityAction)
}

func TestGoTemplateProvider_Execute_SimpleTemplate(t *testing.T) {
	p := NewGoTemplateProvider()
	ctx := context.Background()

	// Set resolver context with test data
	ctx = provider.WithResolverContext(ctx, map[string]any{
		"name": "World",
	})

	inputs := map[string]any{
		"name":     "simple-test",
		"template": "Hello, {{.name}}!",
	}

	output, err := p.Execute(ctx, inputs)
	require.NoError(t, err)
	require.NotNil(t, output)

	assert.Equal(t, "Hello, World!", output.Data)
}

// TestGoTemplateProvider_Execute_EmbedderRegisteredFunc proves that a function
// registered by an embedder via gotmpl.RegisterFuncs is available through the
// go-template provider (i.e. the single-choke-point merge reaches the provider
// service). The function name is unique to avoid collisions in the shared,
// process-global registry.
func TestGoTemplateProvider_Execute_EmbedderRegisteredFunc(t *testing.T) {
	// The gotmpl registry is process-global; reset it so this test does not leak
	// the embedder function into other tests in this binary (register-once means
	// a later duplicate registration would otherwise collide).
	gotmpl.ResetRegistryForTesting()
	t.Cleanup(gotmpl.ResetRegistryForTesting)
	require.NoError(t, gotmpl.RegisterFuncs(template.FuncMap{
		"providerTestEmbedderShout": func(s string) string { return s + "!!!" },
	}))

	// Provider must be constructed AFTER registration so its service captures
	// the merged func map.
	p := NewGoTemplateProvider()
	ctx := context.Background()

	inputs := map[string]any{
		"name":     "embedder-func-test",
		"template": `{{ providerTestEmbedderShout "hi" }}`,
	}

	output, err := p.Execute(ctx, inputs)
	require.NoError(t, err)
	require.NotNil(t, output)
	assert.Equal(t, "hi!!!", output.Data)
}

func TestGoTemplateProvider_Execute_WithName(t *testing.T) {
	p := NewGoTemplateProvider()
	ctx := context.Background()

	ctx = provider.WithResolverContext(ctx, map[string]any{
		"value": "test",
	})

	inputs := map[string]any{
		"template": "Value: {{.value}}",
		"name":     "my-template",
	}

	output, err := p.Execute(ctx, inputs)
	require.NoError(t, err)
	require.NotNil(t, output)

	assert.Equal(t, "Value: test", output.Data)
	assert.Equal(t, "my-template", output.Metadata["templateName"])
}

func TestGoTemplateProvider_Execute_DefaultName(t *testing.T) {
	p := NewGoTemplateProvider()
	ctx := context.Background()

	ctx = provider.WithResolverContext(ctx, map[string]any{
		"greeting": "Hi",
	})

	inputs := map[string]any{
		"template": "{{.greeting}}, world!",
	}

	output, err := p.Execute(ctx, inputs)
	require.NoError(t, err)
	require.NotNil(t, output)

	assert.Equal(t, "Hi, world!", output.Data)
	assert.Equal(t, "template", output.Metadata["templateName"])
}

func TestGoTemplateProvider_Execute_Conditional(t *testing.T) {
	p := NewGoTemplateProvider()
	ctx := context.Background()

	tests := []struct {
		name     string
		env      string
		expected string
	}{
		{
			name:     "production",
			env:      "production",
			expected: "PROD",
		},
		{
			name:     "development",
			env:      "development",
			expected: "DEV",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx = provider.WithResolverContext(ctx, map[string]any{
				"environment": tt.env,
			})

			inputs := map[string]any{
				"name":     "conditional-test",
				"template": `{{if eq .environment "production"}}PROD{{else}}DEV{{end}}`,
			}

			output, err := p.Execute(ctx, inputs)
			require.NoError(t, err)
			assert.Equal(t, tt.expected, output.Data)
		})
	}
}

func TestGoTemplateProvider_Execute_Range(t *testing.T) {
	p := NewGoTemplateProvider()
	ctx := context.Background()

	ctx = provider.WithResolverContext(ctx, map[string]any{
		"items": []string{"a", "b", "c"},
	})

	inputs := map[string]any{
		"name":     "range-test",
		"template": "{{range .items}}[{{.}}]{{end}}",
	}

	output, err := p.Execute(ctx, inputs)
	require.NoError(t, err)
	assert.Equal(t, "[a][b][c]", output.Data)
}

func TestGoTemplateProvider_Execute_CustomDelimiters(t *testing.T) {
	p := NewGoTemplateProvider()
	ctx := context.Background()

	ctx = provider.WithResolverContext(ctx, map[string]any{
		"name": "test",
	})

	inputs := map[string]any{
		"name":       "custom-delim-test",
		"template":   `{"name": "<%.name%>", "brackets": "{{literal}}"}`,
		"leftDelim":  "<%",
		"rightDelim": "%>",
	}

	output, err := p.Execute(ctx, inputs)
	require.NoError(t, err)
	assert.Equal(t, `{"name": "test", "brackets": "{{literal}}"}`, output.Data)
}

func TestGoTemplateProvider_Execute_MissingKeyDefault(t *testing.T) {
	p := NewGoTemplateProvider()
	ctx := context.Background()

	ctx = provider.WithResolverContext(ctx, map[string]any{})

	inputs := map[string]any{
		"name":       "missing-key-default-test",
		"template":   "Value: {{.missing}}",
		"missingKey": "default",
	}

	output, err := p.Execute(ctx, inputs)
	require.NoError(t, err)
	assert.Equal(t, "Value: <no value>", output.Data)
}

func TestGoTemplateProvider_Execute_MissingKeyZero(t *testing.T) {
	p := NewGoTemplateProvider()
	ctx := context.Background()

	// With missingKey=zero, a missing key in a map returns the zero value for the map's value type
	// Since our map is map[string]any, the zero value is nil, which still prints "<no value>"
	// This behavior is consistent with Go's text/template package
	ctx = provider.WithResolverContext(ctx, map[string]any{})

	inputs := map[string]any{
		"name":       "missing-key-zero-test",
		"template":   "Value: {{.missing}}",
		"missingKey": "zero",
	}

	output, err := p.Execute(ctx, inputs)
	require.NoError(t, err)
	// For map[string]any, zero value of any is nil, which prints "<no value>"
	assert.Equal(t, "Value: <no value>", output.Data)
}

func TestGoTemplateProvider_Execute_MissingKeyError(t *testing.T) {
	p := NewGoTemplateProvider()
	ctx := context.Background()

	ctx = provider.WithResolverContext(ctx, map[string]any{})

	inputs := map[string]any{
		"name":       "missing-key-error-test",
		"template":   "Value: {{.missing}}",
		"missingKey": "error",
	}

	_, err := p.Execute(ctx, inputs)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "missing")
}

func TestGoTemplateProvider_Execute_InvalidMissingKey(t *testing.T) {
	p := NewGoTemplateProvider()
	ctx := context.Background()

	inputs := map[string]any{
		"name":       "invalid-missing-key-test",
		"template":   "test",
		"missingKey": "invalid",
	}

	_, err := p.Execute(ctx, inputs)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "invalid missingKey")
}

func TestGoTemplateProvider_Execute_WithAdditionalData(t *testing.T) {
	p := NewGoTemplateProvider()
	ctx := context.Background()

	ctx = provider.WithResolverContext(ctx, map[string]any{
		"name": "World",
	})

	inputs := map[string]any{
		"name":     "additional-data-test",
		"template": "{{.prefix}}{{.name}}{{.suffix}}",
		"data": map[string]any{
			"prefix": "Hello, ",
			"suffix": "!",
		},
	}

	output, err := p.Execute(ctx, inputs)
	require.NoError(t, err)
	assert.Equal(t, "Hello, World!", output.Data)
}

func TestGoTemplateProvider_Execute_DataOverridesResolverContext(t *testing.T) {
	p := NewGoTemplateProvider()
	ctx := context.Background()

	ctx = provider.WithResolverContext(ctx, map[string]any{
		"value": "original",
	})

	inputs := map[string]any{
		"name":     "override-test",
		"template": "Value: {{.value}}",
		"data": map[string]any{
			"value": "overridden",
		},
	}

	output, err := p.Execute(ctx, inputs)
	require.NoError(t, err)
	assert.Equal(t, "Value: overridden", output.Data)
}

func TestGoTemplateProvider_Execute_InvalidInput(t *testing.T) {
	p := NewGoTemplateProvider()
	ctx := context.Background()

	_, err := p.Execute(ctx, "not a map")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "expected map[string]any")
}

func TestGoTemplateProvider_Execute_MissingTemplate(t *testing.T) {
	p := NewGoTemplateProvider()
	ctx := context.Background()

	_, err := p.Execute(ctx, map[string]any{
		"name": "test",
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "template is required")
}

func TestGoTemplateProvider_Execute_MissingName(t *testing.T) {
	p := NewGoTemplateProvider()
	ctx := context.Background()

	output, err := p.Execute(ctx, map[string]any{
		"template": "Hello",
	})
	require.NoError(t, err)
	assert.Equal(t, "Hello", output.Data)
	assert.Equal(t, "template", output.Metadata["templateName"])
}

func TestGoTemplateProvider_Execute_EmptyTemplate(t *testing.T) {
	p := NewGoTemplateProvider()
	ctx := context.Background()

	_, err := p.Execute(ctx, map[string]any{
		"name":     "empty-test",
		"template": "",
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "template is required")
}

func TestGoTemplateProvider_Execute_InvalidTemplate(t *testing.T) {
	p := NewGoTemplateProvider()
	ctx := context.Background()

	inputs := map[string]any{
		"name":     "invalid-template-test",
		"template": "{{.unclosed",
	}

	_, err := p.Execute(ctx, inputs)
	require.Error(t, err)
}

func TestGoTemplateProvider_Execute_DryRun(t *testing.T) {
	p := NewGoTemplateProvider()
	ctx := context.Background()
	ctx = provider.WithDryRun(ctx, true)

	inputs := map[string]any{
		"template": "Hello, {{.name}}!",
		"name":     "test-template",
	}

	output, err := p.Execute(ctx, inputs)
	require.NoError(t, err)
	require.NotNil(t, output)

	// Should return dry-run placeholder
	result, ok := output.Data.(string)
	require.True(t, ok)
	assert.Contains(t, result, "[DRY-RUN]")
	assert.Contains(t, result, "Template not rendered")

	// Metadata should indicate dry-run
	assert.True(t, output.Metadata["dryRun"].(bool))
	assert.Equal(t, "test-template", output.Metadata["templateName"])
}

func TestGoTemplateProvider_Execute_DryRunLongTemplate(t *testing.T) {
	p := NewGoTemplateProvider()
	ctx := context.Background()
	ctx = provider.WithDryRun(ctx, true)

	// Create a template longer than 100 characters
	longTemplate := strings.Repeat("x", 150)

	inputs := map[string]any{
		"template": longTemplate,
	}

	output, err := p.Execute(ctx, inputs)
	require.NoError(t, err)

	result, ok := output.Data.(string)
	require.True(t, ok)
	// Should be truncated with "..."
	assert.Contains(t, result, "...")
}

func TestGoTemplateProvider_Execute_NestedData(t *testing.T) {
	p := NewGoTemplateProvider()
	ctx := context.Background()

	ctx = provider.WithResolverContext(ctx, map[string]any{
		"config": map[string]any{
			"server": map[string]any{
				"host": "localhost",
				"port": 8080,
			},
		},
	})

	inputs := map[string]any{
		"name":     "nested-data-test",
		"template": "{{.config.server.host}}:{{.config.server.port}}",
	}

	output, err := p.Execute(ctx, inputs)
	require.NoError(t, err)
	assert.Equal(t, "localhost:8080", output.Data)
}

func TestGoTemplateProvider_Execute_WithIterationContext(t *testing.T) {
	p := NewGoTemplateProvider()
	ctx := context.Background()

	ctx = provider.WithResolverContext(ctx, map[string]any{
		"prefix": "Item",
	})

	ctx = provider.WithIterationContext(ctx, &provider.IterationContext{
		Item:       "test-item",
		Index:      5,
		ItemAlias:  "current",
		IndexAlias: "idx",
	})

	inputs := map[string]any{
		"name":     "iteration-test",
		"template": "{{.prefix}} {{.idx}}: {{.current}}",
	}

	output, err := p.Execute(ctx, inputs)
	require.NoError(t, err)
	assert.Equal(t, "Item 5: test-item", output.Data)
}

func TestGoTemplateProvider_Descriptor_Validation(t *testing.T) {
	p := NewGoTemplateProvider()
	desc := p.Descriptor()

	// Validate the descriptor meets requirements
	err := provider.ValidateDescriptor(desc)
	require.NoError(t, err)
}

func TestGoTemplateProvider_Descriptor_Schema(t *testing.T) {
	p := NewGoTemplateProvider()
	desc := p.Descriptor()

	// Check required properties exist
	props := desc.Schema.Properties
	require.Contains(t, props, "operation")
	require.Contains(t, props, "template")
	require.Contains(t, props, "name")
	require.Contains(t, props, "missingKey")
	require.Contains(t, props, "leftDelim")
	require.Contains(t, props, "rightDelim")
	require.Contains(t, props, "data")
	require.Contains(t, props, "ignoredBlocks")
	require.Contains(t, props, "entries")

	// Check required fields - name is no longer globally required (optional for render-tree)
	// No fields are globally required (template or entries depend on operation, name defaults for render-tree)
	assert.Empty(t, desc.Schema.Required)

	// template is no longer globally required (only for render operation)
	assert.NotContains(t, desc.Schema.Required, "template")

	// Check optional fields are not required
	assert.NotContains(t, desc.Schema.Required, "missingKey")
	assert.NotContains(t, desc.Schema.Required, "data")
	assert.NotContains(t, desc.Schema.Required, "ignoredBlocks")
}

// TestGoTemplateProvider_OutputSchema_NoEntriesWrapper guards against the
// render-tree schema-vs-runtime mismatch: the runtime resolver value for
// render-tree auto-unwraps to a bare []{path, content} list, so the output
// schema must NOT advertise a top-level "entries" property (which would lead
// authors to write _.<resolver>.entries and hit a runtime indexing error).
func TestGoTemplateProvider_OutputSchema_NoEntriesWrapper(t *testing.T) {
	p := NewGoTemplateProvider()
	desc := p.Descriptor()

	for _, capability := range []provider.Capability{provider.CapabilityTransform, provider.CapabilityAction} {
		schema, ok := desc.OutputSchemas[capability]
		require.True(t, ok, "output schema should exist for capability %q", capability)
		require.NotNil(t, schema)

		assert.NotContains(t, schema.Properties, "entries",
			"capability %q output schema must not advertise an 'entries' wrapper (render-tree value is a bare list)", capability)
		assert.Contains(t, schema.Properties, "result",
			"capability %q output schema should document the unwrapped value under 'result'", capability)
	}
}

func TestGoTemplateProvider_Execute_IgnoredBlocks(t *testing.T) {
	p := NewGoTemplateProvider()
	ctx := context.Background()

	ctx = provider.WithResolverContext(ctx, map[string]any{
		"name":     "my-resource",
		"location": "eastus",
	})

	inputs := map[string]any{
		"name": "ignored-blocks-test",
		"template": `resource "azurerm_resource_group" "rg" {
  name     = "{{.name}}"
  location = "{{.location}}"
  /*scafctl:ignore:start*/
  for_each = { for k, v in var.items : k => v }
  /*scafctl:ignore:end*/
}`,
		"ignoredBlocks": []any{
			map[string]any{
				"start": "/*scafctl:ignore:start*/",
				"end":   "/*scafctl:ignore:end*/",
			},
		},
	}

	output, err := p.Execute(ctx, inputs)
	require.NoError(t, err)
	require.NotNil(t, output)

	result, ok := output.Data.(string)
	require.True(t, ok)

	// Verify template variables were rendered
	assert.Contains(t, result, `name     = "my-resource"`)
	assert.Contains(t, result, `location = "eastus"`)

	// Verify ignored block markers and content were preserved literally
	assert.Contains(t, result, "/*scafctl:ignore:start*/")
	assert.Contains(t, result, "/*scafctl:ignore:end*/")
	assert.Contains(t, result, "for_each = { for k, v in var.items : k => v }")
}

func TestGoTemplateProvider_Execute_IgnoredBlocks_Multiple(t *testing.T) {
	p := NewGoTemplateProvider()
	ctx := context.Background()

	ctx = provider.WithResolverContext(ctx, map[string]any{
		"value": "rendered",
	})

	inputs := map[string]any{
		"name":     "multi-blocks-test",
		"template": `before-{{.value}}-<!--preserve-->{{ .broken }}<!--/preserve-->-after-{{.value}}`,
		"ignoredBlocks": []any{
			map[string]any{
				"start": "<!--preserve-->",
				"end":   "<!--/preserve-->",
			},
		},
	}

	output, err := p.Execute(ctx, inputs)
	require.NoError(t, err)

	result, ok := output.Data.(string)
	require.True(t, ok)

	assert.Contains(t, result, "before-rendered-")
	assert.Contains(t, result, "<!--preserve-->{{ .broken }}<!--/preserve-->")
	assert.Contains(t, result, "-after-rendered")
}

func TestGoTemplateProvider_Execute_IgnoredBlocks_Empty(t *testing.T) {
	p := NewGoTemplateProvider()
	ctx := context.Background()

	ctx = provider.WithResolverContext(ctx, map[string]any{
		"name": "test",
	})

	// Empty/invalid blocks are rejected: an entry must declare exactly one mode,
	// and start/end must be set as a pair.
	tests := []struct {
		name    string
		block   map[string]any
		wantErr string
	}{
		{
			name:    "no mode set",
			block:   map[string]any{"start": "", "end": ""},
			wantErr: "no mode set",
		},
		{
			name:    "start without end",
			block:   map[string]any{"start": "something", "end": ""},
			wantErr: "'start' and 'end' must both be set",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			inputs := map[string]any{
				"name":          "empty-blocks-test",
				"template":      "Hello, {{.name}}!",
				"ignoredBlocks": []any{tt.block},
			}

			_, err := p.Execute(ctx, inputs)
			require.Error(t, err)
			assert.Contains(t, err.Error(), tt.wantErr)
		})
	}
}

func TestGoTemplateProvider_Execute_IgnoredBlocks_Line(t *testing.T) {
	p := NewGoTemplateProvider()
	ctx := context.Background()

	ctx = provider.WithResolverContext(ctx, map[string]any{
		"appName": "my-app",
	})

	inputs := map[string]any{
		"name": "line-ignore-test",
		"template": `name: {{.appName}}
steps:
  - run: echo ${{ secrets.TOKEN }}  # scafctl:ignore
  - run: echo "deployed"`,
		"ignoredBlocks": []any{
			map[string]any{
				"line": "# scafctl:ignore",
			},
		},
	}

	output, err := p.Execute(ctx, inputs)
	require.NoError(t, err)
	require.NotNil(t, output)

	result, ok := output.Data.(string)
	require.True(t, ok)

	// Template variable should be rendered
	assert.Contains(t, result, "name: my-app")
	// The ignored line should be preserved literally (including the ${{ }} syntax)
	assert.Contains(t, result, "${{ secrets.TOKEN }}")
	assert.Contains(t, result, "# scafctl:ignore")
	// Non-ignored line should still be present
	assert.Contains(t, result, `echo "deployed"`)
}

func TestGoTemplateProvider_Execute_IgnoredBlocks_Line_Multiple(t *testing.T) {
	p := NewGoTemplateProvider()
	ctx := context.Background()

	ctx = provider.WithResolverContext(ctx, map[string]any{
		"env": "prod",
	})

	inputs := map[string]any{
		"name": "multi-line-ignore-test",
		"template": `env: {{.env}}
line1: ${{ secrets.A }}  # scafctl:ignore
line2: normal content
line3: ${{ secrets.B }}  # scafctl:ignore`,
		"ignoredBlocks": []any{
			map[string]any{
				"line": "# scafctl:ignore",
			},
		},
	}

	output, err := p.Execute(ctx, inputs)
	require.NoError(t, err)
	require.NotNil(t, output)

	result, ok := output.Data.(string)
	require.True(t, ok)

	assert.Contains(t, result, "env: prod")
	assert.Contains(t, result, "${{ secrets.A }}")
	assert.Contains(t, result, "${{ secrets.B }}")
	assert.Contains(t, result, "normal content")
}

func TestGoTemplateProvider_Execute_IgnoredBlocks_Line_MutualExclusion(t *testing.T) {
	p := NewGoTemplateProvider()
	ctx := context.Background()

	ctx = provider.WithResolverContext(ctx, map[string]any{
		"name": "test",
	})

	// Using both line and start/end should produce an error
	inputs := map[string]any{
		"name":     "mutual-exclusion-test",
		"template": "Hello, {{.name}}!",
		"ignoredBlocks": []any{
			map[string]any{
				"line":  "# scafctl:ignore",
				"start": "/*start*/",
				"end":   "/*end*/",
			},
		},
	}

	_, err := p.Execute(ctx, inputs)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "mutually exclusive")
}

func TestGoTemplateProvider_Execute_IgnoredBlocks_Line_MixedEntries(t *testing.T) {
	p := NewGoTemplateProvider()
	ctx := context.Background()

	ctx = provider.WithResolverContext(ctx, map[string]any{
		"name": "my-resource",
	})

	// Different entries can use different modes
	inputs := map[string]any{
		"name": "mixed-entries-test",
		"template": `resource "aws_instance" "main" {
  name = "{{.name}}"
  secret = ${{ secrets.KEY }}  # scafctl:ignore
  /*preserve:start*/
  tags = { for k, v in var.x : k => v }
  /*preserve:end*/
}`,
		"ignoredBlocks": []any{
			map[string]any{
				"line": "# scafctl:ignore",
			},
			map[string]any{
				"start": "/*preserve:start*/",
				"end":   "/*preserve:end*/",
			},
		},
	}

	output, err := p.Execute(ctx, inputs)
	require.NoError(t, err)
	require.NotNil(t, output)

	result, ok := output.Data.(string)
	require.True(t, ok)

	// Template variable rendered
	assert.Contains(t, result, `name = "my-resource"`)
	// Line-ignored content preserved
	assert.Contains(t, result, "${{ secrets.KEY }}")
	// Block-ignored content preserved
	assert.Contains(t, result, "for k, v in var.x : k => v")
}

func TestGoTemplateProvider_Execute_BuiltinFence_StripsMarkers(t *testing.T) {
	p := NewGoTemplateProvider()
	ctx := context.Background()

	ctx = provider.WithResolverContext(ctx, map[string]any{
		"name": "my-app",
	})

	// The built-in fence requires NO ignoredBlocks declaration and strips markers.
	inputs := map[string]any{
		"name": "builtin-fence-test",
		"template": `name: {{.name}}
{{/* scafctl:ignore:start */}}
raw: {{ this.is.not.parsed }}
{{/* scafctl:ignore:end */}}
done: {{.name}}`,
	}

	output, err := p.Execute(ctx, inputs)
	require.NoError(t, err)
	require.NotNil(t, output)

	result, ok := output.Data.(string)
	require.True(t, ok)

	// Template variables rendered
	assert.Contains(t, result, "name: my-app")
	assert.Contains(t, result, "done: my-app")
	// Inner content preserved verbatim
	assert.Contains(t, result, "raw: {{ this.is.not.parsed }}")
	// Fence markers stripped from output
	assert.NotContains(t, result, "scafctl:ignore:start")
	assert.NotContains(t, result, "scafctl:ignore:end")
}

func TestGoTemplateProvider_Execute_BuiltinFence_NotShadowedByUserConfig(t *testing.T) {
	p := NewGoTemplateProvider()
	ctx := context.Background()

	ctx = provider.WithResolverContext(ctx, map[string]any{
		"name": "my-app",
	})

	// A user declares the SAME markers as the built-in fence. Because built-in
	// configs take priority, the built-in marker stripping must still win -- the
	// user's start/end entry (which preserves markers) cannot shadow it.
	inputs := map[string]any{
		"name": "builtin-fence-shadow-test",
		"template": `name: {{.name}}
{{/* scafctl:ignore:start */}}
raw: {{ this.is.not.parsed }}
{{/* scafctl:ignore:end */}}
done: {{.name}}`,
		"ignoredBlocks": []any{
			map[string]any{
				"start": "{{/* scafctl:ignore:start */}}",
				"end":   "{{/* scafctl:ignore:end */}}",
			},
		},
	}

	output, err := p.Execute(ctx, inputs)
	require.NoError(t, err)
	require.NotNil(t, output)

	result, ok := output.Data.(string)
	require.True(t, ok)

	// Template variables rendered
	assert.Contains(t, result, "name: my-app")
	assert.Contains(t, result, "done: my-app")
	// Inner content preserved verbatim
	assert.Contains(t, result, "raw: {{ this.is.not.parsed }}")
	// Built-in stripping still wins: markers removed despite the user config.
	assert.NotContains(t, result, "scafctl:ignore:start")
	assert.NotContains(t, result, "scafctl:ignore:end")
}

func TestGoTemplateProvider_Execute_BuiltinLineMarker(t *testing.T) {
	p := NewGoTemplateProvider()
	ctx := context.Background()

	ctx = provider.WithResolverContext(ctx, map[string]any{
		"appName": "my-app",
	})

	// The built-in '# scafctl:ignore' line marker works with no declaration.
	inputs := map[string]any{
		"name": "builtin-line-test",
		"template": `name: {{.appName}}
token: ${{ secrets.TOKEN }}  # scafctl:ignore
tail: {{.appName}}`,
	}

	output, err := p.Execute(ctx, inputs)
	require.NoError(t, err)

	result, ok := output.Data.(string)
	require.True(t, ok)

	assert.Contains(t, result, "name: my-app")
	assert.Contains(t, result, "${{ secrets.TOKEN }}")
	assert.Contains(t, result, "tail: my-app")
}

func TestGoTemplateProvider_Execute_IgnoredBlocks_Token(t *testing.T) {
	p := NewGoTemplateProvider()
	ctx := context.Background()

	ctx = provider.WithResolverContext(ctx, map[string]any{
		"name": "svc",
	})

	inputs := map[string]any{
		"name": "token-test",
		"template": `service: {{.name}}
a: ${LITERAL}
b: ${LITERAL}`,
		"ignoredBlocks": []any{
			map[string]any{
				"token": "${LITERAL}",
			},
		},
	}

	output, err := p.Execute(ctx, inputs)
	require.NoError(t, err)

	result, ok := output.Data.(string)
	require.True(t, ok)

	assert.Contains(t, result, "service: svc")
	// Every occurrence of the token is preserved literally
	assert.Equal(t, 2, strings.Count(result, "${LITERAL}"))
}

func TestGoTemplateProvider_Execute_IgnoredBlocks_Token_MutualExclusion(t *testing.T) {
	p := NewGoTemplateProvider()
	ctx := context.Background()

	ctx = provider.WithResolverContext(ctx, map[string]any{
		"name": "test",
	})

	inputs := map[string]any{
		"name":     "token-mutual-exclusion-test",
		"template": "Hello, {{.name}}!",
		"ignoredBlocks": []any{
			map[string]any{
				"token": "${LITERAL}",
				"line":  "# scafctl:ignore",
			},
		},
	}

	_, err := p.Execute(ctx, inputs)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "mutually exclusive")
}

func TestGoTemplateProvider_Execute_IgnoredBlocks_EmptyEntry_Errors(t *testing.T) {
	p := NewGoTemplateProvider()
	ctx := context.Background()

	ctx = provider.WithResolverContext(ctx, map[string]any{
		"name": "test",
	})

	inputs := map[string]any{
		"name":     "empty-entry-test",
		"template": "Hello, {{.name}}!",
		"ignoredBlocks": []any{
			map[string]any{},
		},
	}

	_, err := p.Execute(ctx, inputs)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no mode set")
}

func TestGoTemplateProvider_Execute_IgnoredBlocks_StartWithoutEnd_Errors(t *testing.T) {
	p := NewGoTemplateProvider()
	ctx := context.Background()

	ctx = provider.WithResolverContext(ctx, map[string]any{
		"name": "test",
	})

	inputs := map[string]any{
		"name":     "start-without-end-test",
		"template": "Hello, {{.name}}!",
		"ignoredBlocks": []any{
			map[string]any{
				"start": "<<<",
			},
		},
	}

	_, err := p.Execute(ctx, inputs)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "'start' and 'end' must both be set")
}

func TestGoTemplateProvider_Execute_TokenInsideFence_FenceTakesPrecedence(t *testing.T) {
	p := NewGoTemplateProvider()
	ctx := context.Background()

	ctx = provider.WithResolverContext(ctx, map[string]any{
		"name": "svc",
	})

	// A user-declared token overlaps a built-in fenced region. The fence must
	// still be recognized (markers stripped, inner content preserved verbatim)
	// regardless of the token entry's ordering.
	inputs := map[string]any{
		"name": "token-in-fence-test",
		"template": `service: {{.name}}
{{/* scafctl:ignore:start */}}
url: ${LITERAL}/api
{{/* scafctl:ignore:end */}}
tail: ${LITERAL}`,
		"ignoredBlocks": []any{
			map[string]any{
				"token": "${LITERAL}",
			},
		},
	}

	output, err := p.Execute(ctx, inputs)
	require.NoError(t, err)

	result, ok := output.Data.(string)
	require.True(t, ok)

	assert.Contains(t, result, "service: svc")
	// Fence markers are stripped, inner content preserved.
	assert.NotContains(t, result, "scafctl:ignore:start")
	assert.NotContains(t, result, "scafctl:ignore:end")
	// The literal token is preserved both inside the fence and outside it.
	assert.Equal(t, 2, strings.Count(result, "${LITERAL}"))
}

func TestExtractDependencies_ExcludesIgnoredRegions(t *testing.T) {
	// References inside built-in fenced regions must not be treated as deps.
	inputs := map[string]any{
		"template": `real: {{ .realDep }}
{{/* scafctl:ignore:start */}}
phantom: {{ .phantomDep }}
{{/* scafctl:ignore:end */}}
line: {{ .lineDep }}  # scafctl:ignore`,
	}

	deps := extractDependencies(inputs)

	assert.Contains(t, deps, "realDep")
	assert.NotContains(t, deps, "phantomDep")
	assert.NotContains(t, deps, "lineDep")
}

// --- render-tree tests ---

func TestGoTemplateProvider_RenderTree_BasicMultipleEntries(t *testing.T) {
	p := NewGoTemplateProvider()
	ctx := context.Background()

	ctx = provider.WithResolverContext(ctx, map[string]any{})

	inputs := map[string]any{
		"operation": "render-tree",
		"name":      "test-tree",
		"entries": []any{
			map[string]any{
				"path":    "app/deployment.yaml.tpl",
				"content": "name: {{ .appName }}\nreplicas: {{ .replicas }}",
			},
			map[string]any{
				"path":    "app/service.yaml.tpl",
				"content": "service: {{ .appName }}-svc\nport: {{ .port }}",
			},
		},
		"data": map[string]any{
			"appName":  "my-app",
			"replicas": 3,
			"port":     8080,
		},
	}

	output, err := p.Execute(ctx, inputs)
	require.NoError(t, err)
	require.NotNil(t, output)

	results, ok := output.Data.([]map[string]any)
	require.True(t, ok)
	require.Len(t, results, 2)

	// First entry
	assert.Equal(t, "app/deployment.yaml.tpl", results[0]["path"])
	assert.Equal(t, "name: my-app\nreplicas: 3", results[0]["content"])

	// Second entry
	assert.Equal(t, "app/service.yaml.tpl", results[1]["path"])
	assert.Equal(t, "service: my-app-svc\nport: 8080", results[1]["content"])

	// Metadata
	assert.Equal(t, "test-tree", output.Metadata["templateName"])
	assert.Equal(t, 2, output.Metadata["entryCount"])
}

func TestGoTemplateProvider_RenderTree_EmptyEntries(t *testing.T) {
	p := NewGoTemplateProvider()
	ctx := context.Background()

	inputs := map[string]any{
		"operation": "render-tree",
		"name":      "empty-tree",
		"entries":   []any{},
	}

	output, err := p.Execute(ctx, inputs)
	require.NoError(t, err)
	require.NotNil(t, output)

	results, ok := output.Data.([]map[string]any)
	require.True(t, ok)
	assert.Empty(t, results)
	assert.Equal(t, 0, output.Metadata["entryCount"])
}

func TestGoTemplateProvider_RenderTree_MissingEntries(t *testing.T) {
	p := NewGoTemplateProvider()
	ctx := context.Background()

	inputs := map[string]any{
		"operation": "render-tree",
		"name":      "missing-entries",
	}

	_, err := p.Execute(ctx, inputs)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "entries is required")
}

func TestGoTemplateProvider_RenderTree_InvalidEntryType(t *testing.T) {
	p := NewGoTemplateProvider()
	ctx := context.Background()

	inputs := map[string]any{
		"operation": "render-tree",
		"name":      "invalid-entries",
		"entries":   []any{"not-a-map"},
	}

	_, err := p.Execute(ctx, inputs)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "entries[0] must be a map")
}

func TestGoTemplateProvider_RenderTree_MissingEntryPath(t *testing.T) {
	p := NewGoTemplateProvider()
	ctx := context.Background()

	inputs := map[string]any{
		"operation": "render-tree",
		"name":      "no-path",
		"entries": []any{
			map[string]any{
				"content": "hello",
			},
		},
	}

	_, err := p.Execute(ctx, inputs)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "entries[0].path is required")
}

func TestGoTemplateProvider_RenderTree_SkipsEntriesWithoutContent(t *testing.T) {
	p := NewGoTemplateProvider()
	ctx := context.Background()

	inputs := map[string]any{
		"operation": "render-tree",
		"name":      "skip-no-content",
		"entries": []any{
			map[string]any{
				"path":    "good.txt",
				"content": "Hello {{ .name }}",
			},
			map[string]any{
				"path": "no-content.bin",
				// no content field
			},
		},
		"data": map[string]any{"name": "World"},
	}

	output, err := p.Execute(ctx, inputs)
	require.NoError(t, err)

	results, ok := output.Data.([]map[string]any)
	require.True(t, ok)
	assert.Len(t, results, 1)
	assert.Equal(t, "good.txt", results[0]["path"])
	assert.Equal(t, "Hello World", results[0]["content"])

	// Should have a warning for the skipped entry
	assert.Len(t, output.Warnings, 1)
	assert.Contains(t, output.Warnings[0], "no-content.bin")
}

func TestGoTemplateProvider_RenderTree_ErrorIncludesPath(t *testing.T) {
	p := NewGoTemplateProvider()
	ctx := context.Background()

	inputs := map[string]any{
		"operation":  "render-tree",
		"name":       "error-path",
		"missingKey": "error",
		"entries": []any{
			map[string]any{
				"path":    "broken/template.tpl",
				"content": "{{ .nonExistentVar }}",
			},
		},
	}

	_, err := p.Execute(ctx, inputs)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "broken/template.tpl")
}

func TestGoTemplateProvider_RenderTree_WithResolverContext(t *testing.T) {
	p := NewGoTemplateProvider()
	ctx := context.Background()

	ctx = provider.WithResolverContext(ctx, map[string]any{
		"env": "production",
	})

	inputs := map[string]any{
		"operation": "render-tree",
		"name":      "resolver-ctx",
		"entries": []any{
			map[string]any{
				"path":    "config.yaml",
				"content": "environment: {{ .env }}",
			},
		},
	}

	output, err := p.Execute(ctx, inputs)
	require.NoError(t, err)

	results, ok := output.Data.([]map[string]any)
	require.True(t, ok)
	require.Len(t, results, 1)
	assert.Equal(t, "environment: production", results[0]["content"])
}

func TestGoTemplateProvider_RenderTree_DataOverridesResolverContext(t *testing.T) {
	p := NewGoTemplateProvider()
	ctx := context.Background()

	ctx = provider.WithResolverContext(ctx, map[string]any{
		"env": "staging",
	})

	inputs := map[string]any{
		"operation": "render-tree",
		"name":      "data-override",
		"entries": []any{
			map[string]any{
				"path":    "config.yaml",
				"content": "environment: {{ .env }}",
			},
		},
		"data": map[string]any{
			"env": "production",
		},
	}

	output, err := p.Execute(ctx, inputs)
	require.NoError(t, err)

	results, ok := output.Data.([]map[string]any)
	require.True(t, ok)
	require.Len(t, results, 1)
	assert.Equal(t, "environment: production", results[0]["content"])
}

func TestGoTemplateProvider_RenderTree_PerEntryDataFanOut(t *testing.T) {
	p := NewGoTemplateProvider()
	ctx := context.Background()

	// A single shared template rendered once per entry, each with its own data
	// and its own output path -- the fan-out use case.
	inputs := map[string]any{
		"operation": "render-tree",
		"name":      "fan-out",
		"data": map[string]any{
			"shared": "S",
		},
		"entries": []any{
			map[string]any{
				"path":    "envs/dev/backend.tf",
				"content": "env={{ .env }} shared={{ .shared }}",
				"data":    map[string]any{"env": "dev"},
			},
			map[string]any{
				"path":    "envs/prod/backend.tf",
				"content": "env={{ .env }} shared={{ .shared }}",
				"data":    map[string]any{"env": "prod"},
			},
		},
	}

	output, err := p.Execute(ctx, inputs)
	require.NoError(t, err)

	results, ok := output.Data.([]map[string]any)
	require.True(t, ok)
	require.Len(t, results, 2)

	assert.Equal(t, "envs/dev/backend.tf", results[0]["path"])
	assert.Equal(t, "env=dev shared=S", results[0]["content"])

	assert.Equal(t, "envs/prod/backend.tf", results[1]["path"])
	assert.Equal(t, "env=prod shared=S", results[1]["content"])
}

func TestGoTemplateProvider_RenderTree_PerEntryDataOverridesShared(t *testing.T) {
	p := NewGoTemplateProvider()
	ctx := context.Background()

	inputs := map[string]any{
		"operation": "render-tree",
		"name":      "entry-override",
		"data": map[string]any{
			"env": "FALLBACK",
		},
		"entries": []any{
			map[string]any{
				"path":    "a.txt",
				"content": "env={{ .env }}",
				"data":    map[string]any{"env": "dev"},
			},
			map[string]any{
				// No per-entry data: falls back to shared data.
				"path":    "b.txt",
				"content": "env={{ .env }}",
			},
		},
	}

	output, err := p.Execute(ctx, inputs)
	require.NoError(t, err)

	results, ok := output.Data.([]map[string]any)
	require.True(t, ok)
	require.Len(t, results, 2)
	assert.Equal(t, "env=dev", results[0]["content"])
	assert.Equal(t, "env=FALLBACK", results[1]["content"])
}

func TestGoTemplateProvider_RenderTree_PerEntryDataOverridesResolverContext(t *testing.T) {
	p := NewGoTemplateProvider()
	ctx := context.Background()

	ctx = provider.WithResolverContext(ctx, map[string]any{
		"env": "staging",
	})

	inputs := map[string]any{
		"operation": "render-tree",
		"name":      "entry-over-resolver",
		"entries": []any{
			map[string]any{
				"path":    "config.yaml",
				"content": "environment: {{ .env }}",
				"data":    map[string]any{"env": "production"},
			},
		},
	}

	output, err := p.Execute(ctx, inputs)
	require.NoError(t, err)

	results, ok := output.Data.([]map[string]any)
	require.True(t, ok)
	require.Len(t, results, 1)
	assert.Equal(t, "environment: production", results[0]["content"])
}

func TestGoTemplateProvider_RenderTree_PerEntryDataDoesNotLeakBetweenEntries(t *testing.T) {
	p := NewGoTemplateProvider()
	ctx := context.Background()

	// The first entry sets a key via per-entry data; the second entry (with no
	// per-entry data) must not see it -- baseData must remain untouched.
	inputs := map[string]any{
		"operation":  "render-tree",
		"name":       "no-leak",
		"missingKey": "zero",
		"entries": []any{
			map[string]any{
				"path":    "first.txt",
				"content": "value={{ .only }}",
				"data":    map[string]any{"only": "first"},
			},
			map[string]any{
				"path":    "second.txt",
				"content": "value={{ .only }}",
			},
		},
	}

	output, err := p.Execute(ctx, inputs)
	require.NoError(t, err)

	results, ok := output.Data.([]map[string]any)
	require.True(t, ok)
	require.Len(t, results, 2)
	assert.Equal(t, "value=first", results[0]["content"])
	// Second entry never received the first entry's "only" key.
	assert.NotContains(t, results[1]["content"], "first")
}

func TestGoTemplateProvider_RenderTree_PerEntryDataInvalidType(t *testing.T) {
	p := NewGoTemplateProvider()
	ctx := context.Background()

	inputs := map[string]any{
		"operation": "render-tree",
		"name":      "bad-data",
		"entries": []any{
			map[string]any{
				"path":    "ok.txt",
				"content": "hello",
			},
			map[string]any{
				"path":    "bad.txt",
				"content": "{{ .x }}",
				"data":    "not-a-map",
			},
		},
	}

	_, err := p.Execute(ctx, inputs)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "entries[1].data must be a map")
	assert.Contains(t, err.Error(), "bad.txt")
}

func TestGoTemplateProvider_RenderTree_DryRun(t *testing.T) {
	p := NewGoTemplateProvider()
	ctx := context.Background()
	ctx = provider.WithDryRun(ctx, true)

	inputs := map[string]any{
		"operation": "render-tree",
		"name":      "dry-run-tree",
		"entries": []any{
			map[string]any{
				"path":    "a.tpl",
				"content": "{{ .val }}",
			},
			map[string]any{
				"path":    "b/c.tpl",
				"content": "{{ .val }}",
			},
		},
	}

	output, err := p.Execute(ctx, inputs)
	require.NoError(t, err)
	require.NotNil(t, output)

	results, ok := output.Data.([]map[string]any)
	require.True(t, ok)
	assert.Len(t, results, 2)
	assert.Equal(t, "a.tpl", results[0]["path"])
	assert.Equal(t, "[dry-run rendered]", results[0]["content"])
	assert.Equal(t, "b/c.tpl", results[1]["path"])
	assert.Equal(t, "[dry-run rendered]", results[1]["content"])

	assert.True(t, output.Metadata["dryRun"].(bool))
}

func TestGoTemplateProvider_RenderTree_PathsPassThrough(t *testing.T) {
	p := NewGoTemplateProvider()
	ctx := context.Background()

	inputs := map[string]any{
		"operation": "render-tree",
		"name":      "path-passthrough",
		"entries": []any{
			map[string]any{
				"path":    "child1/grandchild1/app.deployment.tpl",
				"content": "name: {{ .appName }}",
			},
			map[string]any{
				"path":    "child2/service.yaml.tpl",
				"content": "svc: {{ .appName }}",
			},
		},
		"data": map[string]any{
			"appName": "test",
		},
	}

	output, err := p.Execute(ctx, inputs)
	require.NoError(t, err)

	results, ok := output.Data.([]map[string]any)
	require.True(t, ok)
	require.Len(t, results, 2)

	// Paths are preserved exactly as provided
	assert.Equal(t, "child1/grandchild1/app.deployment.tpl", results[0]["path"])
	assert.Equal(t, "child2/service.yaml.tpl", results[1]["path"])
}

func TestGoTemplateProvider_RenderTree_DefaultOperationIsRender(t *testing.T) {
	p := NewGoTemplateProvider()
	ctx := context.Background()

	ctx = provider.WithResolverContext(ctx, map[string]any{
		"name": "World",
	})

	// No operation specified - should default to render
	inputs := map[string]any{
		"name":     "default-op",
		"template": "Hello, {{.name}}!",
	}

	output, err := p.Execute(ctx, inputs)
	require.NoError(t, err)
	assert.Equal(t, "Hello, World!", output.Data)
}

func TestGoTemplateProvider_RenderTree_UnsupportedOperation(t *testing.T) {
	p := NewGoTemplateProvider()
	ctx := context.Background()

	inputs := map[string]any{
		"operation": "invalid-op",
		"name":      "bad-op",
	}

	_, err := p.Execute(ctx, inputs)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "unsupported operation")
}

// --- render-tree verbatim (raw) passthrough ---

func TestGoTemplateProvider_RenderTree_RawGlobsCopiesVerbatim(t *testing.T) {
	p := NewGoTemplateProvider()
	ctx := context.Background()

	inputs := map[string]any{
		"operation": "render-tree",
		"name":      "raw-globs",
		"rawGlobs":  []any{"**/*.raw"},
		"entries": []any{
			map[string]any{
				"path":    "config.yaml",
				"content": "app: {{ .appName }}",
			},
			map[string]any{
				// Content is deliberately invalid Go-template syntax; it must be
				// copied byte-for-byte because the path matches a rawGlob.
				"path":    "fixtures/verbatim.raw",
				"content": "{{ this is not valid go template }}{{",
			},
		},
		"data": map[string]any{"appName": "svc"},
	}

	output, err := p.Execute(ctx, inputs)
	require.NoError(t, err)

	results, ok := output.Data.([]map[string]any)
	require.True(t, ok)
	require.Len(t, results, 2)
	assert.Equal(t, "app: svc", results[0]["content"])
	assert.Equal(t, "{{ this is not valid go template }}{{", results[1]["content"])
	assert.Empty(t, output.Warnings)
}

func TestGoTemplateProvider_RenderTree_RawGlobsTopLevelOnly(t *testing.T) {
	p := NewGoTemplateProvider()
	ctx := context.Background()

	// A single-star pattern matches only the top-level path segment; the nested
	// entry must still be rendered.
	inputs := map[string]any{
		"operation": "render-tree",
		"name":      "raw-top-level",
		"rawGlobs":  []any{"*.tf"},
		"entries": []any{
			map[string]any{"path": "main.tf", "content": "x={{ .v }}"},
			map[string]any{"path": "sub/main.tf", "content": "y={{ .v }}"},
		},
		"data": map[string]any{"v": "1"},
	}

	output, err := p.Execute(ctx, inputs)
	require.NoError(t, err)

	results, ok := output.Data.([]map[string]any)
	require.True(t, ok)
	require.Len(t, results, 2)
	assert.Equal(t, "x={{ .v }}", results[0]["content"], "top-level match copied verbatim")
	assert.Equal(t, "y=1", results[1]["content"], "nested path not matched by *.tf, rendered")
}

func TestGoTemplateProvider_RenderTree_RawGlobsRecursive(t *testing.T) {
	p := NewGoTemplateProvider()
	ctx := context.Background()

	inputs := map[string]any{
		"operation": "render-tree",
		"name":      "raw-recursive",
		"rawGlobs":  []any{"**/*.tf"},
		"entries": []any{
			map[string]any{"path": "main.tf", "content": "x={{ .v }}"},
			map[string]any{"path": "sub/main.tf", "content": "y={{ .v }}"},
		},
		"data": map[string]any{"v": "1"},
	}

	output, err := p.Execute(ctx, inputs)
	require.NoError(t, err)

	results, ok := output.Data.([]map[string]any)
	require.True(t, ok)
	require.Len(t, results, 2)
	assert.Equal(t, "x={{ .v }}", results[0]["content"])
	assert.Equal(t, "y={{ .v }}", results[1]["content"])
}

func TestGoTemplateProvider_RenderTree_PerEntryRawTrue(t *testing.T) {
	p := NewGoTemplateProvider()
	ctx := context.Background()

	inputs := map[string]any{
		"operation": "render-tree",
		"name":      "per-entry-raw",
		"entries": []any{
			map[string]any{
				"path":    "verbatim.gotmpl",
				"content": "{{ literally copied }}",
				"raw":     true,
			},
			map[string]any{
				"path":    "rendered.txt",
				"content": "hello {{ .who }}",
			},
		},
		"data": map[string]any{"who": "world"},
	}

	output, err := p.Execute(ctx, inputs)
	require.NoError(t, err)

	results, ok := output.Data.([]map[string]any)
	require.True(t, ok)
	require.Len(t, results, 2)
	assert.Equal(t, "{{ literally copied }}", results[0]["content"])
	assert.Equal(t, "hello world", results[1]["content"])
}

func TestGoTemplateProvider_RenderTree_PerEntryRawFalseForcesRender(t *testing.T) {
	p := NewGoTemplateProvider()
	ctx := context.Background()

	// The path matches rawGlobs, but an explicit raw:false forces rendering.
	inputs := map[string]any{
		"operation": "render-tree",
		"name":      "raw-false-override",
		"rawGlobs":  []any{"**/*.txt"},
		"entries": []any{
			map[string]any{
				"path":    "note.txt",
				"content": "hi {{ .who }}",
				"raw":     false,
			},
		},
		"data": map[string]any{"who": "there"},
	}

	output, err := p.Execute(ctx, inputs)
	require.NoError(t, err)

	results, ok := output.Data.([]map[string]any)
	require.True(t, ok)
	require.Len(t, results, 1)
	assert.Equal(t, "hi there", results[0]["content"])
}

func TestGoTemplateProvider_RenderTree_RawEntryIgnoresDataWithWarning(t *testing.T) {
	p := NewGoTemplateProvider()
	ctx := context.Background()

	inputs := map[string]any{
		"operation": "render-tree",
		"name":      "raw-data-warn",
		"entries": []any{
			map[string]any{
				"path":    "verbatim.txt",
				"content": "{{ .env }}",
				"raw":     true,
				"data":    map[string]any{"env": "prod"},
			},
		},
	}

	output, err := p.Execute(ctx, inputs)
	require.NoError(t, err)

	results, ok := output.Data.([]map[string]any)
	require.True(t, ok)
	require.Len(t, results, 1)
	assert.Equal(t, "{{ .env }}", results[0]["content"], "data must not be applied to raw entry")
	require.Len(t, output.Warnings, 1)
	assert.Contains(t, output.Warnings[0], "per-entry data ignored")
}

func TestGoTemplateProvider_RenderTree_RawEntryWithoutContentSkipped(t *testing.T) {
	p := NewGoTemplateProvider()
	ctx := context.Background()

	inputs := map[string]any{
		"operation": "render-tree",
		"name":      "raw-no-content",
		"rawGlobs":  []any{"**/*"},
		"entries": []any{
			map[string]any{"path": "binary.bin"}, // no string content
			map[string]any{"path": "keep.txt", "content": "verbatim {{"},
		},
	}

	output, err := p.Execute(ctx, inputs)
	require.NoError(t, err)

	results, ok := output.Data.([]map[string]any)
	require.True(t, ok)
	require.Len(t, results, 1)
	assert.Equal(t, "keep.txt", results[0]["path"])
	require.Len(t, output.Warnings, 1)
	assert.Contains(t, output.Warnings[0], "binary.bin")
}

func TestGoTemplateProvider_RenderTree_RawGlobsInvalidPattern(t *testing.T) {
	p := NewGoTemplateProvider()
	ctx := context.Background()

	inputs := map[string]any{
		"operation": "render-tree",
		"name":      "raw-bad-pattern",
		"rawGlobs":  []any{"[unterminated"},
		"entries": []any{
			map[string]any{"path": "a.txt", "content": "x"},
		},
	}

	_, err := p.Execute(ctx, inputs)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "not a valid glob pattern")
}

func TestGoTemplateProvider_RenderTree_RawGlobsNotArray(t *testing.T) {
	p := NewGoTemplateProvider()
	ctx := context.Background()

	inputs := map[string]any{
		"operation": "render-tree",
		"name":      "raw-not-array",
		"rawGlobs":  "**/*.txt",
		"entries": []any{
			map[string]any{"path": "a.txt", "content": "x"},
		},
	}

	_, err := p.Execute(ctx, inputs)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "rawGlobs must be an array")
}

func TestGoTemplateProvider_RenderTree_RawGlobsNonStringElement(t *testing.T) {
	p := NewGoTemplateProvider()
	ctx := context.Background()

	inputs := map[string]any{
		"operation": "render-tree",
		"name":      "raw-non-string",
		"rawGlobs":  []any{123},
		"entries": []any{
			map[string]any{"path": "a.txt", "content": "x"},
		},
	}

	_, err := p.Execute(ctx, inputs)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "rawGlobs[0] must be a string")
}

func TestGoTemplateProvider_RenderTree_RawGlobsEmptyElement(t *testing.T) {
	p := NewGoTemplateProvider()
	ctx := context.Background()

	inputs := map[string]any{
		"operation": "render-tree",
		"name":      "raw-empty",
		"rawGlobs":  []any{""},
		"entries": []any{
			map[string]any{"path": "a.txt", "content": "x"},
		},
	}

	_, err := p.Execute(ctx, inputs)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "must not be empty")
}

func TestGoTemplateProvider_RenderTree_RawGlobsExceedsMax(t *testing.T) {
	p := NewGoTemplateProvider()
	ctx := context.Background()

	globs := make([]any, MaxRawGlobs+1)
	for i := range globs {
		globs[i] = "*.txt"
	}
	inputs := map[string]any{
		"operation": "render-tree",
		"name":      "raw-too-many",
		"rawGlobs":  globs,
		"entries": []any{
			map[string]any{"path": "a.txt", "content": "x"},
		},
	}

	_, err := p.Execute(ctx, inputs)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "exceeding the maximum")
}

func TestGoTemplateProvider_RenderTree_EntryRawNonBool(t *testing.T) {
	p := NewGoTemplateProvider()
	ctx := context.Background()

	inputs := map[string]any{
		"operation": "render-tree",
		"name":      "raw-non-bool",
		"entries": []any{
			map[string]any{"path": "a.txt", "content": "x", "raw": "yes"},
		},
	}

	_, err := p.Execute(ctx, inputs)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "entries[0].raw must be a bool")
}

func TestGoTemplateProvider_RenderTree_DryRunRawCopy(t *testing.T) {
	p := NewGoTemplateProvider()
	ctx := context.Background()
	ctx = provider.WithDryRun(ctx, true)

	inputs := map[string]any{
		"operation": "render-tree",
		"name":      "dry-run-raw",
		"rawGlobs":  []any{"**/*.raw"},
		"entries": []any{
			map[string]any{"path": "a.tpl", "content": "{{ .v }}"},
			map[string]any{"path": "b.raw", "content": "{{ verbatim }}"},
			map[string]any{"path": "c.txt", "content": "x", "raw": true},
		},
	}

	output, err := p.Execute(ctx, inputs)
	require.NoError(t, err)

	results, ok := output.Data.([]map[string]any)
	require.True(t, ok)
	require.Len(t, results, 3)
	assert.Equal(t, "[dry-run rendered]", results[0]["content"])
	assert.Equal(t, "[dry-run raw copy]", results[1]["content"])
	assert.Equal(t, "[dry-run raw copy]", results[2]["content"])
}

func TestGoTemplateProvider_WhatIf_Operations(t *testing.T) {
	p := NewGoTemplateProvider()
	ctx := context.Background()
	desc := p.Descriptor()
	require.NotNil(t, desc.WhatIf)

	tests := []struct {
		name     string
		input    any
		contains string
	}{
		{
			name:     "render with name",
			input:    map[string]any{"operation": "render", "name": "my-template"},
			contains: "my-template",
		},
		{
			name:     "render without name",
			input:    map[string]any{"operation": "render"},
			contains: "Go template",
		},
		{
			name:     "render-tree with name",
			input:    map[string]any{"operation": "render-tree", "name": "my-tree"},
			contains: "my-tree",
		},
		{
			name:     "render-tree without name",
			input:    map[string]any{"operation": "render-tree"},
			contains: "template tree",
		},
		{
			name:     "default operation (empty string defaults to render)",
			input:    map[string]any{"operation": "", "name": ""},
			contains: "Go template",
		},
		{
			name:     "non-map input returns empty",
			input:    "not-a-map",
			contains: "",
		},
		{
			name:     "unknown operation",
			input:    map[string]any{"operation": "generate"},
			contains: "generate",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			msg, err := desc.WhatIf(ctx, tt.input)
			require.NoError(t, err)
			if tt.contains != "" {
				assert.Contains(t, msg, tt.contains)
			}
		})
	}
}

func TestExtractDependencies(t *testing.T) {
	t.Run("empty inputs", func(t *testing.T) {
		deps := extractDependencies(map[string]any{})
		assert.Empty(t, deps)
	})

	t.Run("rslvr in data with dot path", func(t *testing.T) {
		deps := extractDependencies(map[string]any{
			"data": map[string]any{
				"rslvr": "myresolver.field",
			},
		})
		assert.Equal(t, []string{"myresolver"}, deps)
	})

	t.Run("rslvr in entries without dot", func(t *testing.T) {
		deps := extractDependencies(map[string]any{
			"entries": map[string]any{
				"rslvr": "simpleresolver",
			},
		})
		assert.Equal(t, []string{"simpleresolver"}, deps)
	})

	t.Run("expr in data with CEL reference", func(t *testing.T) {
		deps := extractDependencies(map[string]any{
			"data": map[string]any{
				"expr": "_.myresolver + _.other",
			},
		})
		assert.Contains(t, deps, "myresolver")
		assert.Contains(t, deps, "other")
	})

	t.Run("template string with resolver references", func(t *testing.T) {
		deps := extractDependencies(map[string]any{
			"template": "Hello {{ ._.config }}!",
		})
		assert.Contains(t, deps, "config")
	})

	t.Run("template key is non-string map (rslvr)", func(t *testing.T) {
		deps := extractDependencies(map[string]any{
			"template": map[string]any{
				"rslvr": "tplresolver",
			},
		})
		assert.Contains(t, deps, "tplresolver")
	})

	t.Run("template string with custom delimiters", func(t *testing.T) {
		deps := extractDependencies(map[string]any{
			"template":   "Hello [[ ._.mydata ]]!",
			"leftDelim":  "[[",
			"rightDelim": "]]",
		})
		assert.Contains(t, deps, "mydata")
	})

	t.Run("non-map value for entries key skipped", func(t *testing.T) {
		deps := extractDependencies(map[string]any{
			"entries": "not-a-map",
		})
		assert.Empty(t, deps)
	})

	t.Run("deduplication", func(t *testing.T) {
		deps := extractDependencies(map[string]any{
			"data": map[string]any{
				"rslvr": "myresolver",
			},
			"template": "{{ ._.myresolver.field }}",
		})
		count := 0
		for _, d := range deps {
			if d == "myresolver" {
				count++
			}
		}
		assert.Equal(t, 1, count, "should deduplicate myresolver")
	})
}

func TestExtractCELDeps(t *testing.T) {
	t.Run("basic reference", func(t *testing.T) {
		var found []string
		extractCELDeps("_.config.host", func(name string) {
			found = append(found, name)
		})
		assert.Equal(t, []string{"config"}, found)
	})

	t.Run("multiple references", func(t *testing.T) {
		var found []string
		extractCELDeps("_.alpha + _.beta", func(name string) {
			found = append(found, name)
		})
		assert.Contains(t, found, "alpha")
		assert.Contains(t, found, "beta")
	})

	t.Run("no references", func(t *testing.T) {
		var found []string
		extractCELDeps("someValue == 42", func(name string) {
			found = append(found, name)
		})
		assert.Empty(t, found)
	})

	t.Run("short string no panic", func(t *testing.T) {
		var found []string
		extractCELDeps("_.", func(name string) {
			found = append(found, name)
		})
		assert.Empty(t, found)
	})
}

func TestExtractDependencies_DataKeyExclusion(t *testing.T) {
	t.Run("data keys excluded from template refs", func(t *testing.T) {
		deps := extractDependencies(map[string]any{
			"template": "{{ toYaml .config }}",
			"data": map[string]any{
				"config": map[string]any{"port": 8080},
			},
		})
		for _, d := range deps {
			assert.NotEqual(t, "config", d, "config should be excluded (provided by data)")
		}
	})

	t.Run("resolver ref in template not excluded", func(t *testing.T) {
		deps := extractDependencies(map[string]any{
			"template": "{{ ._.environment }} {{ .config }}",
			"data": map[string]any{
				"config": map[string]any{"port": 8080},
			},
		})
		assert.Contains(t, deps, "environment", "resolver ref should be extracted")
		for _, d := range deps {
			assert.NotEqual(t, "config", d, "config should be excluded")
		}
	})

	t.Run("no data input does not exclude", func(t *testing.T) {
		deps := extractDependencies(map[string]any{
			"template": "{{ .config }}",
		})
		assert.Contains(t, deps, "config")
	})

	t.Run("multiple data keys all excluded", func(t *testing.T) {
		deps := extractDependencies(map[string]any{
			"template": "{{ .config }} {{ .labels }} {{ ._.resolver1 }}",
			"data": map[string]any{
				"config": map[string]any{"port": 8080},
				"labels": map[string]any{"app": "test"},
			},
		})
		assert.Contains(t, deps, "resolver1")
		for _, d := range deps {
			assert.NotEqual(t, "config", d)
			assert.NotEqual(t, "labels", d)
		}
	})
}

func TestExtractDependencies_DepScanContext(t *testing.T) {
	t.Run("injected context with known data keys excludes them", func(t *testing.T) {
		deps := extractDependencies(map[string]any{
			"template": "{{ .appName }} {{ .other }} {{ ._.token }}",
			gotmpl.DepScanContextKey: gotmpl.DepScanContext{
				HasDataInput:     true,
				DataKeys:         map[string]bool{"appName": true},
				DataKeysComplete: true,
			},
		})
		assert.Contains(t, deps, "token", "explicit resolver ref is always a dep")
		assert.Contains(t, deps, "other", "non-data-key field resolves against resolver data")
		for _, d := range deps {
			assert.NotEqual(t, "appName", d, "known data key should be excluded")
		}
	})

	t.Run("injected context with forEach aliases excludes them", func(t *testing.T) {
		deps := extractDependencies(map[string]any{
			"template": "{{ .proj.name }} {{ .env }}",
			gotmpl.DepScanContextKey: gotmpl.DepScanContext{
				Aliases: map[string]bool{"proj": true},
			},
		})
		assert.Contains(t, deps, "env")
		for _, d := range deps {
			assert.NotEqual(t, "proj", d, "forEach alias should be excluded")
		}
	})

	t.Run("injected context with dynamic data keys skips bare fields", func(t *testing.T) {
		deps := extractDependencies(map[string]any{
			"template": "{{ .anything }} {{ ._.token }}",
			gotmpl.DepScanContextKey: gotmpl.DepScanContext{
				HasDataInput:     true,
				DataKeysComplete: false,
			},
		})
		assert.Contains(t, deps, "token")
		for _, d := range deps {
			assert.NotEqual(t, "anything", d, "bare field skipped when data keys are dynamic")
		}
	})

	t.Run("falls back to literal data map when context absent", func(t *testing.T) {
		deps := extractDependencies(map[string]any{
			"template": "{{ .config }} {{ .other }}",
			"data": map[string]any{
				"config": map[string]any{"port": 8080},
			},
		})
		assert.Contains(t, deps, "other")
		for _, d := range deps {
			assert.NotEqual(t, "config", d, "literal data key should be excluded via fallback")
		}
	})

	t.Run("valueref-shaped data map is treated as dynamic in fallback", func(t *testing.T) {
		for _, controlKey := range []string{"expr", "rslvr", "tmpl"} {
			deps := extractDependencies(map[string]any{
				"template":               "{{ .appName }} {{ ._.token }}",
				"data":                   map[string]any{controlKey: "someValue"},
				gotmpl.DepScanContextKey: nil,
			})
			assert.Contains(t, deps, "token", "explicit resolver ref is always a dep (%s)", controlKey)
			for _, d := range deps {
				assert.NotEqual(t, controlKey, d, "%s control key must not be a data key", controlKey)
				assert.NotEqual(t, "appName", d, "bare field skipped for dynamic valueref data (%s)", controlKey)
			}
		}
	})
}

func TestExtractDependencies_ScopedReferences(t *testing.T) {
	t.Run("with block scopes inner references", func(t *testing.T) {
		deps := extractDependencies(map[string]any{
			"template": `{{ with .platformAssets.body.data }}{{ .kubeNamespaces }}{{ end }}`,
		})
		assert.Contains(t, deps, "platformAssets")
		for _, d := range deps {
			assert.NotEqual(t, "kubeNamespaces", d, "scoped ref should not be a dependency")
		}
	})

	t.Run("range block scopes inner references", func(t *testing.T) {
		deps := extractDependencies(map[string]any{
			"template": `{{ range .servers }}{{ .name }}{{ end }}`,
		})
		assert.Contains(t, deps, "servers")
		for _, d := range deps {
			assert.NotEqual(t, "name", d, "scoped ref should not be a dependency")
		}
	})

	t.Run("if block does not scope references", func(t *testing.T) {
		deps := extractDependencies(map[string]any{
			"template": `{{ if .enabled }}{{ .value }}{{ end }}`,
		})
		assert.Contains(t, deps, "enabled")
		assert.Contains(t, deps, "value")
	})
}

func TestGoTemplateProvider_UnderscoreAlias(t *testing.T) {
	p := NewGoTemplateProvider()

	t.Run("underscore alias accesses resolver data", func(t *testing.T) {
		ctx := context.Background()
		ctx = provider.WithResolverContext(ctx, map[string]any{
			"greeting": "hello",
		})

		output, err := p.Execute(ctx, map[string]any{
			"template":   "{{._.greeting}}",
			"missingKey": "error",
		})
		require.NoError(t, err)
		assert.Equal(t, "hello", output.Data)
	})

	t.Run("both direct and underscore access work", func(t *testing.T) {
		ctx := context.Background()
		ctx = provider.WithResolverContext(ctx, map[string]any{
			"name": "world",
		})

		output, err := p.Execute(ctx, map[string]any{
			"template":   "{{.name}} {{._.name}}",
			"missingKey": "error",
		})
		require.NoError(t, err)
		assert.Equal(t, "world world", output.Data)
	})

	t.Run("missing key with error default", func(t *testing.T) {
		ctx := context.Background()
		ctx = provider.WithResolverContext(ctx, map[string]any{
			"name": "world",
		})

		_, err := p.Execute(ctx, map[string]any{
			"template": "{{.nonexistent}}",
		})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "nonexistent")
	})

	t.Run("shallow copy prevents infinite recursion in serialization", func(t *testing.T) {
		ctx := context.Background()
		ctx = provider.WithResolverContext(ctx, map[string]any{
			"name": "world",
		})

		// Build template data the same way the provider does internally.
		// Then verify json.Marshal doesn't stack overflow -- proving the
		// shallow copy breaks the cycle that a self-reference would create.
		output, err := p.Execute(ctx, map[string]any{
			"template":   "{{._.name}}",
			"missingKey": "error",
		})
		require.NoError(t, err)
		assert.Equal(t, "world", output.Data)

		// Verify that _._ does NOT exist (proving shallow copy, not self-ref).
		// With missingKey=default, {{._._.name}} would print "<no value>" if
		// _._ doesn't exist, vs "world" if it were a self-reference.
		output2, err := p.Execute(ctx, map[string]any{
			"template":   `{{._._.name}}`,
			"missingKey": "default",
		})
		require.NoError(t, err)
		assert.Equal(t, "<no value>", output2.Data)
	})

	t.Run("underscore alias is shallow copy not self-reference", func(t *testing.T) {
		ctx := context.Background()
		ctx = provider.WithResolverContext(ctx, map[string]any{
			"greeting": "hello",
		})

		// Verify _._ does NOT exist, proving _ is a shallow copy.
		// If _ were a self-reference, _._.greeting would return "hello".
		// With a shallow copy, _._ doesn't exist so it renders <no value>.
		output, err := p.Execute(ctx, map[string]any{
			"template":   `{{._._.greeting}}`,
			"missingKey": "default",
		})
		require.NoError(t, err)
		assert.Equal(t, "<no value>", output.Data)
	})
}

// --- render-tree fan-out (forEach + pathTemplate) ---

func TestGoTemplateProvider_RenderTree_FanOut_LiteralItems(t *testing.T) {
	p := NewGoTemplateProvider()
	ctx := provider.WithResolverContext(context.Background(), map[string]any{})

	inputs := map[string]any{
		"operation": "render-tree",
		"name":      "fanout",
		"entries": []any{
			map[string]any{"path": "deployment.yaml", "content": "app: {{ .appName }}\nenv: {{ .env }}"},
			map[string]any{"path": "service.yaml", "content": "svc: {{ .appName }}-{{ .env }}"},
		},
		"data": map[string]any{"appName": "web"},
		"forEach": map[string]any{
			"item": "env",
			"in":   []any{"dev", "prod"},
		},
		"pathTemplate": "envs/{{ .env }}/{{ if .__fileDir }}{{ .__fileDir }}/{{ end }}{{ .__fileName }}",
	}

	output, err := p.Execute(ctx, inputs)
	require.NoError(t, err)

	results, ok := output.Data.([]map[string]any)
	require.True(t, ok)
	require.Len(t, results, 4, "2 items x 2 entries")

	got := map[string]string{}
	for _, r := range results {
		got[r["path"].(string)] = r["content"].(string)
	}
	assert.Equal(t, "app: web\nenv: dev", got["envs/dev/deployment.yaml"])
	assert.Equal(t, "svc: web-dev", got["envs/dev/service.yaml"])
	assert.Equal(t, "app: web\nenv: prod", got["envs/prod/deployment.yaml"])
	assert.Equal(t, "svc: web-prod", got["envs/prod/service.yaml"])
	assert.Equal(t, 4, output.Metadata["entryCount"])
}

func TestGoTemplateProvider_RenderTree_FanOut_IndexAlias(t *testing.T) {
	p := NewGoTemplateProvider()
	// forEach.in arrives pre-resolved (the spec layer resolves nested rslvr/expr
	// before the provider runs), so the provider is given a concrete array.
	ctx := provider.WithResolverContext(context.Background(), map[string]any{})

	inputs := map[string]any{
		"operation": "render-tree",
		"entries": []any{
			map[string]any{"path": "region.txt", "content": "region={{ .region }} idx={{ .i }}"},
		},
		"forEach": map[string]any{
			"item":  "region",
			"index": "i",
			"in":    []any{"us-east", "eu-west"},
		},
		"pathTemplate": "{{ .region }}/{{ .__fileName }}",
	}

	output, err := p.Execute(ctx, inputs)
	require.NoError(t, err)

	results, ok := output.Data.([]map[string]any)
	require.True(t, ok)
	require.Len(t, results, 2)

	got := map[string]string{}
	for _, r := range results {
		got[r["path"].(string)] = r["content"].(string)
	}
	assert.Equal(t, "region=us-east idx=0", got["us-east/region.txt"])
	assert.Equal(t, "region=eu-west idx=1", got["eu-west/region.txt"])
}

// TestGoTemplateProvider_RenderTree_FanOut_TypedSliceIn covers the toAnySlice
// reflect path: resolver bindings can carry a typed slice (e.g.
// []map[string]any) rather than the []any that CEL/literal inputs produce, and
// the provider must still fan out over it.
func TestGoTemplateProvider_RenderTree_FanOut_TypedSliceIn(t *testing.T) {
	p := NewGoTemplateProvider()
	ctx := provider.WithResolverContext(context.Background(), map[string]any{})

	inputs := map[string]any{
		"operation": "render-tree",
		"entries": []any{
			map[string]any{"path": "app.yaml", "content": "name: {{ .env.name }}\nregion: {{ .env.region }}"},
		},
		"forEach": map[string]any{
			"item": "env",
			// A concrete typed slice, not []any -- exercises the reflect branch.
			"in": []map[string]any{
				{"name": "dev", "region": "us-east1"},
				{"name": "prod", "region": "us-central1"},
			},
		},
		"pathTemplate": "envs/{{ .env.name }}/{{ .__fileName }}",
	}

	output, err := p.Execute(ctx, inputs)
	require.NoError(t, err)

	results, ok := output.Data.([]map[string]any)
	require.True(t, ok)
	require.Len(t, results, 2)

	got := map[string]string{}
	for _, r := range results {
		got[r["path"].(string)] = r["content"].(string)
	}
	assert.Equal(t, "name: dev\nregion: us-east1", got["envs/dev/app.yaml"])
	assert.Equal(t, "name: prod\nregion: us-central1", got["envs/prod/app.yaml"])
}

// TestGoTemplateProvider_RenderTree_FanOut_PathCanonicalization asserts that a
// pathTemplate emitting a non-canonical path (leading "./", doubled slashes) is
// cleaned, so distinct-but-equivalent paths collapse to one key and the
// duplicate-path guard stays meaningful.
func TestGoTemplateProvider_RenderTree_FanOut_PathCanonicalization(t *testing.T) {
	p := NewGoTemplateProvider()
	ctx := provider.WithResolverContext(context.Background(), map[string]any{})

	inputs := map[string]any{
		"operation": "render-tree",
		"entries": []any{
			map[string]any{"path": "app.yaml", "content": "env={{ .env }}"},
		},
		"forEach": map[string]any{
			"item": "env",
			"in":   []any{"dev"},
		},
		// Deliberately non-canonical: leading "./" and a doubled slash.
		"pathTemplate": "./envs//{{ .env }}/{{ .__fileName }}",
	}

	output, err := p.Execute(ctx, inputs)
	require.NoError(t, err)

	results, ok := output.Data.([]map[string]any)
	require.True(t, ok)
	require.Len(t, results, 1)
	assert.Equal(t, "envs/dev/app.yaml", results[0]["path"])
}

func TestGoTemplateProvider_RenderTree_FanOut_UnresolvedInErrors(t *testing.T) {
	p := NewGoTemplateProvider()
	ctx := provider.WithResolverContext(context.Background(), map[string]any{})

	// A ValueRef-shaped forEach.in that was never resolved to an array (e.g. a
	// direct `run provider` invocation) yields a clear array-required error
	// rather than silently collapsing.
	inputs := map[string]any{
		"operation": "render-tree",
		"entries": []any{
			map[string]any{"path": "f.txt", "content": "{{ .e }}"},
		},
		"forEach": map[string]any{
			"item": "e",
			"in":   map[string]any{"expr": "_.cfg.envs"},
		},
		"pathTemplate": "{{ .e }}/{{ .__fileName }}",
	}

	_, err := p.Execute(ctx, inputs)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "must resolve to an array")
}

func TestGoTemplateProvider_RenderTree_FanOut_ObjectItemsAndFileVars(t *testing.T) {
	p := NewGoTemplateProvider()
	ctx := provider.WithResolverContext(context.Background(), map[string]any{})

	inputs := map[string]any{
		"operation": "render-tree",
		"entries": []any{
			map[string]any{"path": "sub/app.yaml.tpl", "content": "name: {{ .svc.name }}"},
		},
		"forEach": map[string]any{
			"item": "svc",
			"in": []any{
				map[string]any{"name": "api"},
				map[string]any{"name": "worker"},
			},
		},
		// Use __fileDir + __fileStem (strip .tpl) with the item field.
		"pathTemplate": "{{ .svc.name }}/{{ if .__fileDir }}{{ .__fileDir }}/{{ end }}{{ .__fileStem }}",
	}

	output, err := p.Execute(ctx, inputs)
	require.NoError(t, err)

	results, ok := output.Data.([]map[string]any)
	require.True(t, ok)
	require.Len(t, results, 2)

	got := map[string]string{}
	for _, r := range results {
		got[r["path"].(string)] = r["content"].(string)
	}
	assert.Equal(t, "name: api", got["api/sub/app.yaml"])
	assert.Equal(t, "name: worker", got["worker/sub/app.yaml"])
}

func TestGoTemplateProvider_RenderTree_FanOut_DuplicatePathErrors(t *testing.T) {
	p := NewGoTemplateProvider()
	ctx := provider.WithResolverContext(context.Background(), map[string]any{})

	inputs := map[string]any{
		"operation": "render-tree",
		"entries": []any{
			map[string]any{"path": "f.txt", "content": "{{ .env }}"},
		},
		"forEach": map[string]any{
			"item": "env",
			"in":   []any{"dev", "prod"},
		},
		// pathTemplate ignores the item -> both items collide on the same path.
		"pathTemplate": "static/{{ .__fileName }}",
	}

	_, err := p.Execute(ctx, inputs)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "duplicate output path")
}

func TestGoTemplateProvider_RenderTree_FanOut_MissingPathTemplateErrors(t *testing.T) {
	p := NewGoTemplateProvider()
	ctx := provider.WithResolverContext(context.Background(), map[string]any{})

	inputs := map[string]any{
		"operation": "render-tree",
		"entries": []any{
			map[string]any{"path": "f.txt", "content": "{{ .env }}"},
		},
		"forEach": map[string]any{
			"item": "env",
			"in":   []any{"dev"},
		},
	}

	_, err := p.Execute(ctx, inputs)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "pathTemplate is required")
}

func TestGoTemplateProvider_RenderTree_FanOut_NonArrayItemsErrors(t *testing.T) {
	p := NewGoTemplateProvider()
	ctx := provider.WithResolverContext(context.Background(), map[string]any{})

	inputs := map[string]any{
		"operation": "render-tree",
		"entries": []any{
			map[string]any{"path": "f.txt", "content": "x"},
		},
		"forEach": map[string]any{
			"item": "env",
			"in":   "not-an-array",
		},
		"pathTemplate": "{{ .env }}/{{ .__fileName }}",
	}

	_, err := p.Execute(ctx, inputs)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "must resolve to an array")
}

func TestGoTemplateProvider_RenderTree_FanOut_MissingInErrors(t *testing.T) {
	p := NewGoTemplateProvider()
	ctx := provider.WithResolverContext(context.Background(), map[string]any{})

	inputs := map[string]any{
		"operation": "render-tree",
		"entries": []any{
			map[string]any{"path": "f.txt", "content": "x"},
		},
		"forEach":      map[string]any{"item": "env"},
		"pathTemplate": "{{ .env }}/{{ .__fileName }}",
	}

	_, err := p.Execute(ctx, inputs)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "forEach.in is required")
}

func TestGoTemplateProvider_RenderTree_FanOut_EmptyItems(t *testing.T) {
	p := NewGoTemplateProvider()
	ctx := provider.WithResolverContext(context.Background(), map[string]any{})

	inputs := map[string]any{
		"operation": "render-tree",
		"entries": []any{
			map[string]any{"path": "f.txt", "content": "{{ .env }}"},
		},
		"forEach": map[string]any{
			"item": "env",
			"in":   []any{},
		},
		"pathTemplate": "{{ .env }}/{{ .__fileName }}",
	}

	output, err := p.Execute(ctx, inputs)
	require.NoError(t, err)
	results, ok := output.Data.([]map[string]any)
	require.True(t, ok)
	assert.Empty(t, results)
}

func TestGoTemplateProvider_RenderTree_FanOut_PerEntryDataWins(t *testing.T) {
	p := NewGoTemplateProvider()
	ctx := provider.WithResolverContext(context.Background(), map[string]any{})

	inputs := map[string]any{
		"operation": "render-tree",
		"entries": []any{
			map[string]any{
				"path":    "f.txt",
				"content": "{{ .tier }}-{{ .env }}",
				"data":    map[string]any{"tier": "gold"},
			},
		},
		"data": map[string]any{"tier": "bronze"},
		"forEach": map[string]any{
			"item": "env",
			"in":   []any{"dev"},
		},
		"pathTemplate": "{{ .env }}/{{ .__fileName }}",
	}

	output, err := p.Execute(ctx, inputs)
	require.NoError(t, err)
	results, ok := output.Data.([]map[string]any)
	require.True(t, ok)
	require.Len(t, results, 1)
	assert.Equal(t, "gold-dev", results[0]["content"], "per-entry data wins over shared data")
}

func TestGoTemplateProvider_RenderTree_FanOut_RawEntryVerbatim(t *testing.T) {
	p := NewGoTemplateProvider()
	ctx := provider.WithResolverContext(context.Background(), map[string]any{})

	inputs := map[string]any{
		"operation": "render-tree",
		"entries": []any{
			map[string]any{"path": "raw.txt", "content": "{{ literal }}", "raw": true},
		},
		"forEach": map[string]any{
			"item": "env",
			"in":   []any{"dev", "prod"},
		},
		"pathTemplate": "{{ .env }}/{{ .__fileName }}",
	}

	output, err := p.Execute(ctx, inputs)
	require.NoError(t, err)
	results, ok := output.Data.([]map[string]any)
	require.True(t, ok)
	require.Len(t, results, 2)
	got := map[string]string{}
	for _, r := range results {
		got[r["path"].(string)] = r["content"].(string)
	}
	assert.Equal(t, "{{ literal }}", got["dev/raw.txt"], "raw content copied verbatim, still routed by pathTemplate")
	assert.Equal(t, "{{ literal }}", got["prod/raw.txt"])
}

func TestGoTemplateProvider_RenderTree_FanOut_DryRunPreview(t *testing.T) {
	p := NewGoTemplateProvider()
	ctx := provider.WithDryRun(provider.WithResolverContext(context.Background(), map[string]any{}), true)

	inputs := map[string]any{
		"operation": "render-tree",
		"entries": []any{
			map[string]any{"path": "a.txt", "content": "{{ .env }}"},
			map[string]any{"path": "b.txt", "content": "{{ .env }}"},
		},
		"forEach": map[string]any{
			"item": "env",
			"in":   []any{"dev", "prod"},
		},
		"pathTemplate": "{{ .env }}/{{ .__fileName }}",
	}

	output, err := p.Execute(ctx, inputs)
	require.NoError(t, err)
	results, ok := output.Data.([]map[string]any)
	require.True(t, ok)
	require.Len(t, results, 4, "dry-run previews one entry per (item, entry)")

	paths := map[string]bool{}
	for _, r := range results {
		paths[r["path"].(string)] = true
		assert.Equal(t, "[dry-run rendered]", r["content"])
	}
	assert.True(t, paths["dev/a.txt"])
	assert.True(t, paths["prod/b.txt"])
	assert.Equal(t, 2, output.Metadata["fanOutItems"])
}

func TestExtractDependencies_FanOut(t *testing.T) {
	t.Run("forEach.in rslvr is a dependency", func(t *testing.T) {
		deps := extractDependencies(map[string]any{
			"operation": "render-tree",
			"forEach": map[string]any{
				"item": "env",
				"in":   map[string]any{"rslvr": "envs.list"},
			},
			"pathTemplate": "{{ .env }}/{{ .__fileName }}",
		})
		assert.Contains(t, deps, "envs")
		assert.NotContains(t, deps, "env", "fan-out alias is not a dependency")
	})

	t.Run("forEach.in expr references are dependencies", func(t *testing.T) {
		deps := extractDependencies(map[string]any{
			"operation": "render-tree",
			"forEach": map[string]any{
				"item": "e",
				"in":   map[string]any{"expr": "_.cfg.envs"},
			},
			"pathTemplate": "{{ .e }}/{{ .__fileName }}",
		})
		assert.Contains(t, deps, "cfg")
	})

	t.Run("pathTemplate resolver refs are dependencies, aliases excluded", func(t *testing.T) {
		deps := extractDependencies(map[string]any{
			"operation": "render-tree",
			"forEach": map[string]any{
				"item": "env",
				"in":   []any{"dev"},
			},
			"pathTemplate": "{{ ._.prefix }}/{{ .env }}/{{ .__fileName }}",
		})
		assert.Contains(t, deps, "prefix")
		assert.NotContains(t, deps, "env")
	})

	t.Run("no forEach yields no fan-out deps and ignores unused pathTemplate", func(t *testing.T) {
		deps := extractDependencies(map[string]any{
			"operation":    "render-tree",
			"entries":      map[string]any{"rslvr": "files"},
			"pathTemplate": "{{ ._.unusedNoForEach }}",
		})
		assert.Equal(t, []string{"files"}, deps)

		renderIgnored := extractDependencies(map[string]any{
			"template":     "ok",
			"forEach":      map[string]any{"item": "e", "in": []any{"dev"}},
			"pathTemplate": "{{ ._.unusedOnRender }}",
		})
		assert.Empty(t, renderIgnored)
	})

	t.Run("render-tree entries scan non-raw content with data scope, aliases, delimiters, rawGlobs, and ignoredBlocks", func(t *testing.T) {
		deps := extractDependencies(map[string]any{
			"operation":  "render-tree",
			"leftDelim":  "[[",
			"rightDelim": "]]",
			"rawGlobs":   []any{"*.bin"},
			"ignoredBlocks": []any{
				map[string]any{"line": "# raw-line"},
			},
			"data": map[string]any{"rslvr": "config"},
			"forEach": map[string]any{
				"item": "env",
				"in":   []any{"dev"},
			},
			"pathTemplate": "[[ .env ]]/[[ .__fileName ]]",
			"entries": []any{
				map[string]any{
					"path":    "a.txt",
					"content": "host=[[ ._.host ]] local=[[ .ambiguous ]] alias=[[ .env ]]\n[[ ._.ignoredRef ]] # raw-line",
				},
				map[string]any{
					"path":    "skip.bin",
					"content": "[[ ._.rawGlobSkipped ]]",
				},
				map[string]any{
					"path":    "verbatim.txt",
					"raw":     true,
					"content": "[[ ._.explicitRawSkipped ]]",
				},
				map[string]any{
					"path":    "override.bin",
					"raw":     false,
					"data":    map[string]any{"rslvr": "entryCfg"},
					"content": "[[ ._.forcedRenderDep ]]",
				},
			},
		})
		assert.ElementsMatch(t, []string{"config", "host", "entryCfg", "forcedRenderDep"}, deps)
	})

	t.Run("render-tree entry CEL map-literal data preserves known keys and AST CEL parsing ignores quoted underscore text", func(t *testing.T) {
		rawInputs := map[string]any{
			"operation": "render-tree",
			"data":      map[string]any{"expr": `{"sharedKey": "literal _.notADep", "fromBracket": _["hyphen-dep"], "opt": _.?optDep.orValue("x")}`},
			"entries": []any{
				map[string]any{
					"path":    "cfg.yaml",
					"data":    map[string]any{"expr": `{"entryKey": _.entrySrc}`},
					"content": "{{ .sharedKey }} {{ .entryKey }} {{ .bareResolverDep }}",
				},
			},
		}
		assert.ElementsMatch(t, []string{"hyphen-dep", "optDep", "entrySrc", "bareResolverDep"}, ExtractDependencies(rawInputs))
		assert.Equal(t, []string{"bareResolverDep"}, ExtractRawTemplateDependencies(rawInputs))
	})

	t.Run("render operation skips unused entries while dynamic operation scans conservatively", func(t *testing.T) {
		defaultRenderDeps := ExtractDependencies(map[string]any{
			"template": "ok",
			"entries": []any{
				map[string]any{"path": "unused.txt", "content": "{{ ._.broken }}"},
			},
		})
		assert.NotNil(t, defaultRenderDeps)
		assert.Empty(t, defaultRenderDeps)

		explicitRenderDeps := ExtractDependencies(map[string]any{
			"operation": "render",
			"template":  "ok",
			"entries": []any{
				map[string]any{"path": "unused.txt", "content": "{{ ._.broken }}"},
			},
		})
		assert.NotNil(t, explicitRenderDeps)
		assert.Empty(t, explicitRenderDeps)

		dynamicOpDeps := ExtractDependencies(map[string]any{
			"operation": map[string]any{"rslvr": "chosenOp"},
			"template":  "ok",
			"entries": []any{
				map[string]any{"path": "used.txt", "content": "{{ ._.needed }}"},
			},
		})
		assert.ElementsMatch(t, []string{"chosenOp", "needed"}, dynamicOpDeps)
	})

	t.Run("raw-only render-tree returns non-nil empty slice and pathTemplate respects per-entry data scope", func(t *testing.T) {
		rawOnly := ExtractDependencies(map[string]any{
			"operation": "render-tree",
			"entries": []any{
				map[string]any{"path": "raw.txt", "raw": true, "content": "{{ .broken }}"},
			},
		})
		assert.NotNil(t, rawOnly, "must return non-nil empty slice so graph builder does not fall back to generic literal scan")
		assert.Empty(t, rawOnly)

		perEntryRoute := ExtractDependencies(map[string]any{
			"operation":    "render-tree",
			"forEach":      map[string]any{"item": "env", "in": []any{"dev"}},
			"pathTemplate": "{{ .route }}/{{ .env }}/{{ .__fileName }}",
			"entries": []any{
				map[string]any{
					"path":    "app.yaml",
					"content": "ok",
					"data":    map[string]any{"route": "local"},
				},
			},
		})
		assert.NotNil(t, perEntryRoute)
		assert.Empty(t, perEntryRoute, "per-entry data key route should not be reported as a resolver dependency")

		assert.True(t, ReferencesWholeNamespace(map[string]any{
			"template": `{{ printf "%v" ._ }}`,
		}))
		assert.False(t, ReferencesWholeNamespace(map[string]any{
			"template": `{{ ._.specific }}`,
		}))
		assert.True(t, ReferencesWholeNamespace(map[string]any{
			"template": map[string]any{"rslvr": "dynamicTemplate"},
		}))
		assert.True(t, ReferencesWholeNamespace(map[string]any{
			"operation": "render-tree",
			"entries":   map[string]any{"rslvr": "dynamicEntries"},
		}))
		assert.False(t, ReferencesWholeNamespace(map[string]any{
			"template": "ok",
			"entries":  map[string]any{"rslvr": "unusedOnRender"},
		}))
		assert.False(t, ReferencesWholeNamespace(map[string]any{
			"operation": "render-tree",
			"rawGlobs":  []any{"*.bin"},
			"entries": []any{
				map[string]any{"path": "blob.bin", "content": "{{ ._ }}"},
			},
		}))
		assert.True(t, ReferencesWholeNamespace(map[string]any{
			"operation": "render-tree",
			"rawGlobs":  []any{"*"},
			"entries": []any{
				map[string]any{"path": map[string]any{"rslvr": "dynPath"}, "content": "{{ ._ }}"},
			},
		}))
		assert.False(t, ReferencesWholeNamespace(map[string]any{
			"template": "{{/* scafctl:ignore:start */}}{{ ._ }}{{/* scafctl:ignore:end */}}",
		}))

		hardDeps, candidateDeps := ExtractRawTemplateDependenciesWithCandidates(map[string]any{
			"operation": OperationRenderTree,
			"entries": []any{
				map[string]any{
					"path":    "first.txt",
					"data":    map[string]any{"rslvr": "config"},
					"content": "{{ .host }} {{ .fallbackOnly }}",
				},
				map[string]any{
					"path":    "second.txt",
					"content": "{{ ._.host }}",
				},
			},
		})
		assert.Equal(t, []string{"host"}, hardDeps)
		assert.Equal(t, []string{"fallbackOnly"}, candidateDeps)

		dynSharedHard, dynSharedCandidates := ExtractRawTemplateDependenciesWithCandidates(map[string]any{
			"operation":    OperationRenderTree,
			"data":         map[string]any{"rslvr": "config"},
			"forEach":      map[string]any{"item": "env", "in": []any{"dev"}},
			"pathTemplate": "{{ .host }}/{{ .routeFallback }}/{{ .env }}/{{ .__fileName }}",
			"entries": []any{
				map[string]any{
					"path":    "app.yaml",
					"data":    map[string]any{"host": "local"},
					"content": "{{ .host }} {{ .contentFallback }}",
				},
			},
		})
		assert.Empty(t, dynSharedHard)
		assert.Equal(t, []string{"routeFallback", "contentFallback"}, dynSharedCandidates)

		staticSharedHard, staticSharedCandidates := ExtractRawTemplateDependenciesWithCandidates(map[string]any{
			"operation":    OperationRenderTree,
			"data":         map[string]any{"host": "local"},
			"forEach":      map[string]any{"item": "env", "in": []any{"dev"}},
			"pathTemplate": "{{ .host }}/{{ .routeFallback }}/{{ .env }}/{{ .__fileName }}",
			"entries": []any{
				map[string]any{
					"path":    "app.yaml",
					"data":    map[string]any{"rslvr": "entryCfg"},
					"content": "{{ .host }} {{ .contentFallback }}",
				},
			},
		})
		assert.Empty(t, staticSharedHard)
		assert.Equal(t, []string{"routeFallback", "contentFallback"}, staticSharedCandidates)

		dynSharedCelEntryHard, dynSharedCelEntryCandidates := ExtractRawTemplateDependenciesWithCandidates(map[string]any{
			"operation": OperationRenderTree,
			"data":      map[string]any{"rslvr": "config"},
			"entries": []any{
				map[string]any{
					"path":    "app.yaml",
					"data":    map[string]any{"expr": `{"host": "local"}`},
					"content": "{{ .host }} {{ .contentFallback }}",
				},
			},
		})
		assert.Empty(t, dynSharedCelEntryHard)
		assert.Equal(t, []string{"contentFallback"}, dynSharedCelEntryCandidates)

		multiKeyEntryHard, multiKeyEntryCandidates := ExtractRawTemplateDependenciesWithCandidates(map[string]any{
			"operation":    OperationRenderTree,
			"forEach":      map[string]any{"item": "env", "in": []any{"dev"}},
			"pathTemplate": "{{ .host }}/{{ .expr }}/{{ .env }}/{{ .__fileName }}",
			"entries": []any{
				map[string]any{
					"path":    "app.yaml",
					"data":    map[string]any{"expr": "text", "host": "local"},
					"content": "{{ .host }} {{ .expr }} {{ .neededDep }}",
				},
			},
		})
		assert.Equal(t, []string{"neededDep"}, multiKeyEntryHard)
		assert.Empty(t, multiKeyEntryCandidates)

		multiKeySharedInputs := map[string]any{
			"data":     map[string]any{"rslvr": "fakeRslvr", "expr": "_.fakeExpr", "host": "local"},
			"template": "{{ .host }} {{ .rslvr }} {{ .expr }} {{ .neededDep }}",
		}
		assert.Equal(t, []string{"neededDep"}, ExtractDependencies(multiKeySharedInputs))
		multiKeySharedHard, multiKeySharedCandidates := ExtractRawTemplateDependenciesWithCandidates(multiKeySharedInputs)
		assert.Equal(t, []string{"neededDep"}, multiKeySharedHard)
		assert.Empty(t, multiKeySharedCandidates)
	})
}

func TestGoTemplateProvider_RequestContextMetadata(t *testing.T) {
	gotmpl.SetExtensionFuncMapFactory(sprig.TxtFuncMap)
	p := NewGoTemplateProvider()

	t.Run("binds default CLI __request under missingKey error", func(t *testing.T) {
		out, err := p.Execute(context.Background(), map[string]any{
			"template":   `{{ if .__request.authenticated }}auth{{ else }}cli{{ end }}`,
			"missingKey": "error",
		})
		require.NoError(t, err)
		assert.Equal(t, "cli", out.Data)
	})

	t.Run("renders populated __request in render and render-tree without dependency false-positives", func(t *testing.T) {
		deps := ExtractDependencies(map[string]any{
			"template": `{{ if .__request.authenticated }}{{ .__request.callerType }}:{{ ._.env }}{{ end }}`,
		})
		assert.Equal(t, []string{"env"}, deps)

		ctx := provider.WithRequestMetadata(context.Background(), map[string]any{
			"authenticated": true,
			"callerType":    "user",
			"headers":       map[string]string{"x-tenant": "acme"},
			"claims":        map[string]any{"sub": "u-9"},
		})
		ctx = provider.WithResolverContext(ctx, map[string]any{"env": "prod"})

		out, err := p.Execute(ctx, map[string]any{
			"template":   `{{ .__request.callerType }}:{{ index .__request.headers "x-tenant" }}:{{ .__request.claims.sub }}:{{ ._.env }}`,
			"missingKey": "error",
		})
		require.NoError(t, err)
		assert.Equal(t, "user:acme:u-9:prod", out.Data)

		treeOut, err := p.Execute(ctx, map[string]any{
			"operation": OperationRenderTree,
			"entries": []any{
				map[string]any{
					"path":    "caller.txt",
					"content": `{{ .__request.callerType }}/{{ ._.env }}`,
				},
			},
			"missingKey": "error",
		})
		require.NoError(t, err)
		renderedEntries := treeOut.Data.([]map[string]any)
		require.Len(t, renderedEntries, 1)
		assert.Equal(t, "user/prod", renderedEntries[0]["content"])
	})

	t.Run("excludes __request and __outputDir from whole-map ._ serialization and blocks caller data spoofing", func(t *testing.T) {
		ctx := provider.WithRequestMetadata(context.Background(), map[string]any{
			"authenticated": true,
			"callerType":    "user",
			"headers":       map[string]string{"x-tenant": "acme-secret"},
			"claims":        map[string]any{"sub": "u-99"},
		})
		ctx = provider.WithResolverContext(ctx, map[string]any{
			"env":         "prod",
			"__outputDir": "/tmp/rendered-out",
		})

		forged := map[string]any{
			"authenticated": true,
			"callerType":    "forged",
			"claims":        map[string]any{"sub": "attacker"},
		}

		// render: inputs.data.__request cannot override verified caller metadata, and {{ toJson ._ }} omits __request and __outputDir.
		renderOut, err := p.Execute(ctx, map[string]any{
			"template":   `{{ .__request.callerType }}:{{ .__request.claims.sub }}:{{ .__outputDir }}|{{ toJson ._ }}`,
			"data":       map[string]any{"__request": forged, "region": "us-east"},
			"missingKey": "error",
		})
		require.NoError(t, err)
		renderedStr := renderOut.Data.(string)
		assert.True(t, strings.HasPrefix(renderedStr, "user:u-99:/tmp/rendered-out|"), renderedStr)
		assert.NotContains(t, renderedStr, "__request")
		assert.NotContains(t, renderedStr, `"__outputDir"`)
		assert.NotContains(t, renderedStr, "u-99\"}")
		assert.NotContains(t, renderedStr, "acme-secret")
		assert.NotContains(t, renderedStr, "attacker")

		// render-tree: per-entry data.__request cannot override verified caller metadata, and reserved forEach aliases fail.
		for _, badFE := range []map[string]any{
			{"in": []any{"a"}, "item": "__request"},
			{"in": []any{"a"}, "index": "__request"},
		} {
			_, feErr := p.Execute(ctx, map[string]any{
				"operation":    OperationRenderTree,
				"pathTemplate": "{{ .__fileName }}",
				"forEach":      badFE,
				"entries":      []any{map[string]any{"path": "a.txt", "content": "ok"}},
			})
			require.ErrorContains(t, feErr, "reserved")
		}

		treeSpoofOut, err := p.Execute(ctx, map[string]any{
			"operation": OperationRenderTree,
			"data":      map[string]any{"__request": forged},
			"entries": []any{
				map[string]any{
					"path":    "entry.txt",
					"content": `{{ .__request.callerType }}:{{ .__request.claims.sub }}|{{ toJson ._ }}`,
					"data":    map[string]any{"__request": forged},
				},
			},
			"missingKey": "error",
		})
		require.NoError(t, err)
		spoofEntries := treeSpoofOut.Data.([]map[string]any)
		require.Len(t, spoofEntries, 1)
		entryBody := spoofEntries[0]["content"].(string)
		assert.True(t, strings.HasPrefix(entryBody, "user:u-99|"), entryBody)
		assert.NotContains(t, entryBody, "__request")
		assert.NotContains(t, entryBody, "acme-secret")
		assert.NotContains(t, entryBody, "attacker")
	})

	t.Run("render-tree isolates __request clones across mutating entries, fan-out paths, and dry-run paths", func(t *testing.T) {
		ctx := provider.WithRequestMetadata(context.Background(), map[string]any{
			"authenticated": true,
			"callerType":    "user",
			"claims":        map[string]any{"sub": "u-clean"},
		})

		// Mutating entry 0 via Sprig set/unset must not affect entry 1 or subsequent fan-out items.
		fanOutRes, err := p.Execute(ctx, map[string]any{
			"operation":    OperationRenderTree,
			"pathTemplate": `{{- if and (eq .__index 0) (eq .__fileName "mutator.txt") -}}{{- $_ := set .__request "callerType" "mutated-path" -}}{{- $_ := set .__request.claims "sub" "bad-path" -}}{{- end -}}{{ .__item }}/{{ .__request.callerType }}-{{ .__request.claims.sub }}-{{ .__fileName }}`,
			"forEach": map[string]any{
				"in": []any{"first", "second"},
			},
			"entries": []any{
				map[string]any{
					"path":    "mutator.txt",
					"content": `{{- $_ := set .__request "callerType" "mutated-body" -}}{{- $_ := set .__request.claims "sub" "bad-body" -}}{{- $_ := unset .__request "authenticated" -}}mutated`,
				},
				map[string]any{
					"path":    "reader.txt",
					"content": `{{ .__request.authenticated }}:{{ .__request.callerType }}:{{ .__request.claims.sub }}`,
				},
			},
			"missingKey": "error",
		})
		require.NoError(t, err)
		rendered := fanOutRes.Data.([]map[string]any)
		require.Len(t, rendered, 4)
		// Item 0 entry 0 path mutated its own transient clone; entry 1 and item 1 see pristine caller metadata.
		assert.Equal(t, "first/mutated-path-bad-path-mutator.txt", rendered[0]["path"])
		assert.Equal(t, "first/user-u-clean-reader.txt", rendered[1]["path"])
		assert.Equal(t, "true:user:u-clean", rendered[1]["content"])
		assert.Equal(t, "second/user-u-clean-mutator.txt", rendered[2]["path"])
		assert.Equal(t, "second/user-u-clean-reader.txt", rendered[3]["path"])
		assert.Equal(t, "true:user:u-clean", rendered[3]["content"])

		// Dry-run fan-out pathTemplate rendering also isolates __request per entry.
		dryCtx := provider.WithDryRun(ctx, true)
		dryRes, err := p.Execute(dryCtx, map[string]any{
			"operation":    OperationRenderTree,
			"pathTemplate": `{{- if and (eq .__index 0) (eq .__fileName "mutator.yaml") -}}{{- $_ := set .__request "callerType" "dry-mutated" -}}{{- end -}}{{ .__item }}/{{ .__request.callerType }}-{{ .__fileName }}`,
			"forEach": map[string]any{
				"in": []any{"one", "two"},
			},
			"entries": []any{
				map[string]any{"path": "mutator.yaml", "content": "ignored"},
				map[string]any{"path": "reader.yaml", "content": "ignored"},
			},
		})
		require.NoError(t, err)
		dryEntries := dryRes.Data.([]map[string]any)
		require.Len(t, dryEntries, 4)
		assert.Equal(t, "one/dry-mutated-mutator.yaml", dryEntries[0]["path"])
		assert.Equal(t, "one/user-reader.yaml", dryEntries[1]["path"])
		assert.Equal(t, "two/user-mutator.yaml", dryEntries[2]["path"])
		assert.Equal(t, "two/user-reader.yaml", dryEntries[3]["path"])
	})
}
