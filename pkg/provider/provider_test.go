// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"context"
	"fmt"
	"testing"

	"github.com/Masterminds/semver/v3"
	"github.com/google/jsonschema-go/jsonschema"
	"github.com/oakwood-commons/scafctl/pkg/provider/schemahelper"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCapability_IsValid(t *testing.T) {
	tests := []struct {
		name       string
		capability Capability
		want       bool
	}{
		{"valid from", CapabilityFrom, true},
		{"valid transform", CapabilityTransform, true},
		{"valid validation", CapabilityValidation, true},
		{"valid authentication", CapabilityAuthentication, true},
		{"valid action", CapabilityAction, true},
		{"invalid capability", Capability("invalid"), false},
		{"empty capability", Capability(""), false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, tt.capability.IsValid())
		})
	}
}

func TestCapability_String(t *testing.T) {
	tests := []struct {
		name       string
		capability Capability
		want       string
	}{
		{"from capability", CapabilityFrom, "from"},
		{"validation capability", CapabilityValidation, "validation"},
		{"custom capability", Capability("custom"), "custom"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, tt.capability.String())
		})
	}
}

func TestDescriptor_Complete(t *testing.T) {
	version, err := semver.NewVersion("1.2.3")
	require.NoError(t, err)

	descriptor := &Descriptor{
		Name:        "test-provider",
		DisplayName: "Test Provider",
		APIVersion:  "v1",
		Version:     version,
		Description: "A test provider",
		Schema: schemahelper.ObjectSchema([]string{"name"}, map[string]*jsonschema.Schema{
			"name": schemahelper.StringProp("Resource name",
				schemahelper.WithMinLength(3),
				schemahelper.WithMaxLength(100),
				schemahelper.WithPattern("^[a-z0-9-]+$"),
				schemahelper.WithExample("test-resource"),
			),
			"count": schemahelper.IntProp("Number of resources",
				schemahelper.WithMinimum(0),
				schemahelper.WithMaximum(100),
				schemahelper.WithDefault(1),
				schemahelper.WithExample(5),
			),
			"tags": schemahelper.ArrayProp("Resource tags",
				schemahelper.WithMinItems(1),
				schemahelper.WithMaxItems(10),
			),
		}),
		OutputSchemas: map[Capability]*jsonschema.Schema{
			CapabilityFrom: schemahelper.ObjectSchema(nil, map[string]*jsonschema.Schema{
				"id": schemahelper.StringProp("Resource ID",
					schemahelper.WithExample("res-123"),
				),
				"status": schemahelper.StringProp("Resource status",
					schemahelper.WithEnum("pending", "active", "deleted"),
					schemahelper.WithExample("active"),
				),
			}),
		},
		Capabilities: []Capability{CapabilityFrom, CapabilityAction},
		Category:     "Testing",
		Tags:         []string{"test", "mock"},
		Icon:         "test-icon",
		Links: []Link{
			{Name: "Documentation", URL: "https://example.com/docs"},
		},
		Examples: []Example{
			{
				Name:        "Basic usage",
				Description: "Creates a test resource",
				YAML:        "provider: test-provider\ninputs:\n  name: my-resource",
			},
		},
		IsDeprecated: false,
		Beta:         true,
		Maintainers:  []Contact{{Name: "Test User", Email: "test@example.com"}},
	}

	assert.Equal(t, "test-provider", descriptor.Name)
	assert.Equal(t, "1.2.3", descriptor.Version.String())
	assert.Len(t, descriptor.Schema.Properties, 3)
	assert.Len(t, descriptor.Capabilities, 2)
	assert.Contains(t, descriptor.Capabilities, CapabilityFrom)
	assert.True(t, descriptor.Beta)
}

func TestOutput_Structure(t *testing.T) {
	output := &Output{
		Data: map[string]any{
			"result": "success",
			"value":  42,
		},
		Warnings: []string{
			"This feature is deprecated",
			"Consider using the new API",
		},
		Metadata: map[string]any{
			"duration":    "100ms",
			"cached":      true,
			"executionId": "exec-123",
		},
	}

	assert.NotNil(t, output.Data)
	assert.Len(t, output.Warnings, 2)
	assert.Len(t, output.Metadata, 3)
	assert.Equal(t, "success", output.Data.(map[string]any)["result"])
	assert.Equal(t, true, output.Metadata["cached"])
}

func TestJsonSchema_Empty(t *testing.T) {
	schema := &jsonschema.Schema{Type: "object", Properties: map[string]*jsonschema.Schema{}}
	assert.NotNil(t, schema.Properties)
	assert.Len(t, schema.Properties, 0)
}

func TestJsonSchema_Pointers(t *testing.T) {
	prop := schemahelper.StringProp("",
		schemahelper.WithMinLength(5),
		schemahelper.WithMaxLength(100),
		schemahelper.WithMinimum(0),
		schemahelper.WithMaximum(100),
		schemahelper.WithMinItems(1),
		schemahelper.WithMaxItems(10),
	)

	require.NotNil(t, prop.MinLength)
	assert.Equal(t, 5, *prop.MinLength)
	assert.Equal(t, 100.0, *prop.Maximum)
}

func TestDescriptor_DescribeWhatIf_WhatIfFunc(t *testing.T) {
	t.Parallel()
	d := &Descriptor{
		Name: "test",
		WhatIf: func(_ context.Context, input any) (string, error) {
			m := input.(map[string]string)
			return fmt.Sprintf("Would deploy %s", m["app"]), nil
		},
	}

	msg := d.DescribeWhatIf(context.Background(), map[string]string{"app": "myapp"})
	assert.Equal(t, "Would deploy myapp", msg)
}

func TestDescriptor_DescribeWhatIf_FallbackToGeneric(t *testing.T) {
	t.Parallel()
	d := &Descriptor{
		Name: "myexec",
	}

	msg := d.DescribeWhatIf(context.Background(), nil)
	assert.Equal(t, "Would execute myexec provider", msg)
}

func TestDescriptor_DescribeWhatIf_ErrorFallsThrough(t *testing.T) {
	t.Parallel()
	d := &Descriptor{
		Name: "test",
		WhatIf: func(_ context.Context, _ any) (string, error) {
			return "", fmt.Errorf("failed to describe")
		},
	}

	msg := d.DescribeWhatIf(context.Background(), nil)
	assert.Equal(t, "Would execute test provider", msg)
}

func TestDescriptor_DescribeWhatIf_EmptyResultFallsThrough(t *testing.T) {
	t.Parallel()
	d := &Descriptor{
		Name: "test",
		WhatIf: func(_ context.Context, _ any) (string, error) {
			return "", nil
		},
	}

	msg := d.DescribeWhatIf(context.Background(), nil)
	assert.Equal(t, "Would execute test provider", msg)
}

// Benchmarks

func BenchmarkCapability_IsValid(b *testing.B) {
	capability := CapabilityFrom
	for i := 0; i < b.N; i++ {
		_ = capability.IsValid()
	}
}

func BenchmarkDescriptor_Creation(b *testing.B) {
	version, _ := semver.NewVersion("1.0.0")
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = &Descriptor{
			Name:         "test",
			APIVersion:   "v1",
			Version:      version,
			Description:  "Test provider",
			Schema:       schemahelper.ObjectSchema(nil, map[string]*jsonschema.Schema{}),
			Capabilities: []Capability{CapabilityFrom},
		}
	}
}

func BenchmarkDescriptor_DescribeWhatIf_WithFunc(b *testing.B) {
	d := &Descriptor{
		Name: "test",
		WhatIf: func(_ context.Context, _ any) (string, error) {
			return "Would do something", nil
		},
	}
	ctx := context.Background()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = d.DescribeWhatIf(ctx, nil)
	}
}

func BenchmarkDescriptor_DescribeWhatIf_Fallback(b *testing.B) {
	d := &Descriptor{
		Name: "test",
	}
	ctx := context.Background()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = d.DescribeWhatIf(ctx, nil)
	}
}

func TestIsBuiltinProvider(t *testing.T) {
	t.Run("returns true for all builtin providers", func(t *testing.T) {
		builtins := []string{
			"http", "cel", "file", "validation", "debug",
			"go-template", "message", "static", "parameter", "solution", "state",
			"env", "metadata", "sleep", "directory", "git", "secret", "identity", "exec", "oci",
		}
		for _, name := range builtins {
			assert.True(t, IsBuiltinProvider(name), "expected %q to be builtin", name)
		}
	})

	t.Run("returns false for external providers", func(t *testing.T) {
		externals := []string{
			"aws-provider", "custom", "my-plugin", "", "HTTP", "CEL",
		}
		for _, name := range externals {
			assert.False(t, IsBuiltinProvider(name), "expected %q to NOT be builtin", name)
		}
	})
}

type sourceHookProvider struct {
	desc    *Descriptor
	version string
	source  string
}

func (p *sourceHookProvider) Descriptor() *Descriptor { return p.desc }
func (p *sourceHookProvider) Execute(_ context.Context, _ any) (*Output, error) {
	return &Output{}, nil
}
func (p *sourceHookProvider) ProviderVersion() string { return p.version }
func (p *sourceHookProvider) ProviderSource() string  { return p.source }

type dynStreamTestProvider struct {
	desc   *Descriptor
	useDyn bool
}

func (p *dynStreamTestProvider) Descriptor() *Descriptor { return p.desc }
func (p *dynStreamTestProvider) Execute(_ context.Context, _ any) (*Output, error) {
	return &Output{}, nil
}
func (p *dynStreamTestProvider) UsesDynamicHostCredentials() bool { return p.useDyn }

type getOnlyLookup struct {
	items map[string]Provider
}

func (g *getOnlyLookup) Get(name string) (Provider, bool) {
	p, ok := g.items[name]
	return p, ok
}

func TestDescriptorVersion(t *testing.T) {
	t.Parallel()

	assert.Empty(t, DescriptorVersion(nil))
	assert.Empty(t, DescriptorVersion(&sourceHookProvider{desc: nil}))
	assert.Empty(t, DescriptorVersion(&sourceHookProvider{desc: &Descriptor{Name: "noversion"}}))
	assert.Equal(t, "1.2.3", DescriptorVersion(&sourceHookProvider{
		desc: &Descriptor{Name: "ver", Version: semver.MustParse("1.2.3")},
	}))
}

func TestRegistry_ProviderInfo_And_ResolveProviderInfo(t *testing.T) {
	t.Parallel()

	validSchema := schemahelper.ObjectSchema(nil, map[string]*jsonschema.Schema{"x": {Type: "string"}})
	mkDesc := func(name, ver string) *Descriptor {
		return &Descriptor{
			Name:          name,
			APIVersion:    "v1",
			Version:       semver.MustParse(ver),
			Description:   "test provider",
			Capabilities:  []Capability{CapabilityFrom},
			OutputSchemas: map[Capability]*jsonschema.Schema{CapabilityFrom: validSchema},
		}
	}

	reg := NewRegistry()
	require.NoError(t, reg.Register(&sourceHookProvider{desc: mkDesc("static", "1.0.0")}))
	require.NoError(t, reg.Register(&dynStreamTestProvider{desc: mkDesc("ext-plugin", "0.4.2"), useDyn: true}))
	require.NoError(t, reg.Register(&sourceHookProvider{desc: mkDesc("catalog-prov", "2.1.0"), source: "team-catalog"}))
	require.NoError(t, reg.Register(&sourceHookProvider{desc: mkDesc("custom-inproc", "0.9.0")}))

	t.Run("builtin provider in plain registry", func(t *testing.T) {
		t.Parallel()
		ver, src, ok := ResolveProviderInfo(reg, "static")
		require.True(t, ok)
		assert.Equal(t, "1.0.0", ver)
		assert.Equal(t, SourceBuiltin, src)
	})

	t.Run("plugin wrapper in plain registry", func(t *testing.T) {
		t.Parallel()
		ver, src, ok := ResolveProviderInfo(reg, "ext-plugin")
		require.True(t, ok)
		assert.Equal(t, "0.4.2", ver)
		assert.Equal(t, SourcePlugin, src)
	})

	t.Run("explicit ProviderSource hook wins", func(t *testing.T) {
		t.Parallel()
		ver, src, ok := ResolveProviderInfo(reg, "catalog-prov")
		require.True(t, ok)
		assert.Equal(t, "2.1.0", ver)
		assert.Equal(t, "team-catalog", src)
	})

	t.Run("explicit ProviderVersion and ProviderSource hooks override descriptor", func(t *testing.T) {
		t.Parallel()
		hookReg := NewRegistry()
		require.NoError(t, hookReg.Register(&sourceHookProvider{
			desc: &Descriptor{
				Name:         "bound-plugin",
				APIVersion:   "v1",
				Version:      semver.MustParse("0.1.0"),
				Description:  "Self-reports 0.1.0 while fetched as 3.2.1",
				Capabilities: []Capability{CapabilityFrom},
				OutputSchemas: map[Capability]*jsonschema.Schema{
					CapabilityFrom: {Type: "object"},
				},
			},
			version: "3.2.1",
			source:  "official",
		}))
		p, ver, src, ok := ResolveProvider(hookReg, "bound-plugin")
		require.True(t, ok)
		require.NotNil(t, p)
		assert.Equal(t, "3.2.1", ver)
		assert.Equal(t, "official", src)
	})

	t.Run("non-builtin in-process provider reports version with empty source", func(t *testing.T) {
		t.Parallel()
		ver, src, ok := ResolveProviderInfo(reg, "custom-inproc")
		require.True(t, ok)
		assert.Equal(t, "0.9.0", ver)
		assert.Empty(t, src)
	})

	t.Run("unknown provider returns not found", func(t *testing.T) {
		t.Parallel()
		ver, src, ok := ResolveProviderInfo(reg, "missing")
		assert.False(t, ok)
		assert.Empty(t, ver)
		assert.Empty(t, src)
	})

	t.Run("nil and typed-nil registries are safe", func(t *testing.T) {
		t.Parallel()
		var nilReg *Registry
		ver, src, ok := nilReg.ProviderInfo("static")
		assert.False(t, ok)
		assert.Empty(t, ver)
		assert.Empty(t, src)

		ver, src, ok = ResolveProviderInfo(nil, "static")
		assert.False(t, ok)
		assert.Empty(t, ver)
		assert.Empty(t, src)

		ver, src, ok = ResolveProviderInfo(nilReg, "static")
		assert.False(t, ok)
		assert.Empty(t, ver)
		assert.Empty(t, src)

		var nilGetOnly *getOnlyLookup
		ver, src, ok = ResolveProviderInfo(nilGetOnly, "static")
		assert.False(t, ok)
		assert.Empty(t, ver)
		assert.Empty(t, src)
	})

	t.Run("fallback Get lookup supports builtin and plugin inference", func(t *testing.T) {
		t.Parallel()
		lookup := &getOnlyLookup{
			items: map[string]Provider{
				"cel":        &sourceHookProvider{desc: mkDesc("cel", "1.0.0")},
				"wrapped":    &dynStreamTestProvider{desc: mkDesc("wrapped", "3.0.0"), useDyn: true},
				"attributed": &sourceHookProvider{desc: mkDesc("attributed", "1.1.0"), source: "oci-reg"},
			},
		}

		ver, src, ok := ResolveProviderInfo(lookup, "cel")
		require.True(t, ok)
		assert.Equal(t, "1.0.0", ver)
		assert.Equal(t, SourceBuiltin, src)

		ver, src, ok = ResolveProviderInfo(lookup, "wrapped")
		require.True(t, ok)
		assert.Equal(t, "3.0.0", ver)
		assert.Equal(t, SourcePlugin, src)

		ver, src, ok = ResolveProviderInfo(lookup, "attributed")
		require.True(t, ok)
		assert.Equal(t, "1.1.0", ver)
		assert.Equal(t, "oci-reg", src)

		_, _, ok = ResolveProviderInfo(lookup, "unknown")
		assert.False(t, ok)

		p, ver, src, ok := ResolveProvider(lookup, "attributed")
		require.True(t, ok)
		require.NotNil(t, p)
		assert.Equal(t, "1.1.0", ver)
		assert.Equal(t, "oci-reg", src)

		p, ver, src, ok = ResolveProvider(reg, "catalog-prov")
		require.True(t, ok)
		require.NotNil(t, p)
		assert.Equal(t, "2.1.0", ver)
		assert.Equal(t, "team-catalog", src)

		var nilReg *Registry
		_, _, _, ok = ResolveProvider(nilReg, "static")
		assert.False(t, ok)
		_, _, _, ok = ResolveProvider(nil, "static")
		assert.False(t, ok)
		_, _, _, ok = ResolveProvider(reg, "")
		assert.False(t, ok)
	})
	assert.True(t, IsBuiltinProvider("exec"))
	assert.True(t, IsBuiltinProvider("identity"))
	assert.True(t, IsBuiltinProvider("oci"))
	assert.True(t, IsRepatriatedBuiltinProvider("exec"))
	assert.True(t, IsRepatriatedBuiltinProvider("identity"))
	assert.True(t, IsRepatriatedBuiltinProvider("git"))
	assert.True(t, IsRepatriatedBuiltinProvider("oci"))
	assert.False(t, IsRepatriatedBuiltinProvider("cosign"))
	assert.False(t, IsRepatriatedBuiltinProvider("cel"))
}

func BenchmarkResolveProviderInfo(b *testing.B) {
	reg := NewRegistry()
	_ = reg.Register(&sourceHookProvider{
		desc: &Descriptor{
			Name:          "static",
			APIVersion:    "v1",
			Version:       semver.MustParse("1.0.0"),
			Description:   "bench",
			Capabilities:  []Capability{CapabilityFrom},
			OutputSchemas: map[Capability]*jsonschema.Schema{CapabilityFrom: {Type: "object"}},
		},
	})
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		_, _, _ = ResolveProviderInfo(reg, "static")
	}
}
