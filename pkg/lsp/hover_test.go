// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package lsp

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/Masterminds/semver/v3"
	"github.com/adrg/xdg"
	"github.com/google/jsonschema-go/jsonschema"
	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/plugin"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/provider/builtin"
	"github.com/oakwood-commons/scafctl/pkg/provider/schemahelper"
	"github.com/oakwood-commons/scafctl/pkg/refindex"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	protocol "github.com/tliron/glsp/protocol_3_16"
)

const hoverFixture = `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: hover
spec:
  resolvers:
    environment:
      description: The target deployment environment
      resolve:
        with:
          - provider: parameter
            inputs:
              value: dev
    greeting:
      resolve:
        with:
          - provider: go-template
            inputs:
              value:
                tmpl: "{{ upper .name }}"
        when: _.environment == "dev"
`

// hoverAt opens the fixture and returns the hover markdown at the position of
// token (offset by within) on the first line containing lineHint. Empty string
// means no hover.
func hoverAt(t *testing.T, lineHint, token string, within int) string {
	t.Helper()
	s := newTestServer(t)
	uri := protocol.DocumentUri("file:///hover.yaml")
	s.setDoc(uri, 1, hoverFixture)
	pos := posAt(t, hoverFixture, lineHint, token, within)
	h, err := s.hover(nil, &protocol.HoverParams{
		TextDocumentPositionParams: protocol.TextDocumentPositionParams{
			TextDocument: protocol.TextDocumentIdentifier{URI: uri},
			Position:     pos,
		},
	})
	require.NoError(t, err)
	if h == nil {
		return ""
	}
	mc, ok := h.Contents.(protocol.MarkupContent)
	require.True(t, ok, "hover contents should be MarkupContent")
	assert.Equal(t, protocol.MarkupKindMarkdown, mc.Kind)
	return mc.Value
}

func TestHover_SymbolRef(t *testing.T) {
	md := hoverAt(t, `when: _.environment`, "environment ==", 1)
	assert.Contains(t, md, "resolver")
	assert.Contains(t, md, "environment")
	assert.Contains(t, md, "The target deployment environment", "shows the symbol description")
}

func TestHover_ProviderName(t *testing.T) {
	md := hoverAt(t, "provider: parameter", "parameter", 2)
	assert.Contains(t, md, "provider")
	assert.Contains(t, md, "`parameter`", "leads with the canonical name the user typed")
	assert.Contains(t, md, "CLI Parameters", "folds in the friendly display name")
	assert.Contains(t, md, "**Inputs:**", "provider hover lists inputs")
}

func TestHover_TemplateFunction(t *testing.T) {
	md := hoverAt(t, `tmpl: "{{ upper .name }}"`, "upper", 2)
	assert.Contains(t, md, "template function")
	assert.Contains(t, md, "upper")
}

func TestHover_YAMLKey(t *testing.T) {
	md := hoverAt(t, "      description: The target", "description", 2)
	assert.Contains(t, md, "field")
	assert.Contains(t, md, "description")
	assert.Contains(t, md, "Human-readable", "shows the schema field doc")
}

func TestHover_None(t *testing.T) {
	// Whitespace in indentation yields no hover.
	md := hoverAt(t, "provider: parameter", "provider", -4)
	assert.Empty(t, md)
}

func TestHover_UnknownDocument(t *testing.T) {
	s := newTestServer(t)
	h, err := s.hover(nil, &protocol.HoverParams{
		TextDocumentPositionParams: protocol.TextDocumentPositionParams{
			TextDocument: protocol.TextDocumentIdentifier{URI: "file:///missing.yaml"},
			Position:     protocol.Position{},
		},
	})
	require.NoError(t, err)
	assert.Nil(t, h)
}

func TestHover_ParseErrorNoPanic(t *testing.T) {
	s := newTestServer(t)
	uri := protocol.DocumentUri("file:///bad.yaml")
	s.setDoc(uri, 1, "spec: {resolvers:\n  provider: parameter")
	require.NotPanics(t, func() {
		_, err := s.hover(nil, &protocol.HoverParams{
			TextDocumentPositionParams: protocol.TextDocumentPositionParams{
				TextDocument: protocol.TextDocumentIdentifier{URI: uri},
				Position:     protocol.Position{Line: 1, Character: 4},
			},
		})
		require.NoError(t, err)
	})
}

func TestHover_CELFunctionDirect(t *testing.T) {
	// Namespaced CEL function names are captured whole.
	md := funcHover("arrays.groupBy")
	assert.Contains(t, md, "CEL function")
	assert.Contains(t, md, "arrays.groupBy")
	assert.Contains(t, md, "Example")
}

func TestHover_FeatureRegisteredAndAdvertised(t *testing.T) {
	s := newTestServer(t)
	h := s.Handler()
	assert.NotNil(t, h.TextDocumentHover, "hover handler wired")

	res, err := h.Initialize(nil, &protocol.InitializeParams{})
	require.NoError(t, err)
	init := res.(protocol.InitializeResult)
	assert.Equal(t, true, init.Capabilities.HoverProvider, "HoverProvider advertised")
}

func TestSchemaPath(t *testing.T) {
	cases := map[string]string{
		"spec.resolvers.environment.description":             "spec.resolvers.description",
		"spec.resolvers.a.resolve.with[0].provider":          "spec.resolvers.resolve.with.provider",
		"spec.resolvers.a.resolve.with[0].inputs.value.expr": "spec.resolvers.resolve.with.inputs.expr",
		"spec.workflow.actions.deploy.provider":              "spec.workflow.actions.provider",
		"metadata.name":                                      "metadata.name",
	}
	for in, want := range cases {
		assert.Equal(t, want, schemaPath(in), "schemaPath(%q)", in)
	}
}

func TestStripIndices(t *testing.T) {
	assert.Equal(t, "a.b.c", stripIndices("a.b[0].c"))
	assert.Equal(t, "a.b.c", stripIndices("a.b[10].c[2]"))
	assert.Equal(t, "a", stripIndices("a"))
}

func TestFullIdentAt(t *testing.T) {
	raw := []byte("  value: arrays.groupBy(x)\n")
	// cursor inside "groupBy"
	got := fullIdentAt(raw, protocol.Position{Line: 0, Character: 18})
	assert.Equal(t, "arrays.groupBy", got)
}

func TestSymbolDescription_AllKinds(t *testing.T) {
	content := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: t
spec:
  resolvers:
    myResolver:
      description: A resolver desc
      resolve:
        with:
          - provider: parameter
            inputs:
              value: x
  calls:
    myCall:
      description: A reusable call
      provider: parameter
  functions:
    myFunc:
      description: A helper function
      cel: "1 + 1"
  workflow:
    actions:
      myAction:
        description: An action desc
        provider: debug
    finally:
      cleanup:
        description: A finally action
        provider: debug
`
	sol := &solution.Solution{}
	require.NoError(t, sol.UnmarshalFromBytes([]byte(content)))

	assert.Equal(t, "A resolver desc", symbolDescription(sol, refindex.SymbolResolver, "myResolver"))
	assert.Equal(t, "A reusable call", symbolDescription(sol, refindex.SymbolCall, "myCall"))
	assert.Equal(t, "A helper function", symbolDescription(sol, refindex.SymbolFunction, "myFunc"))
	assert.Equal(t, "An action desc", symbolDescription(sol, refindex.SymbolAction, "myAction"))
	assert.Equal(t, "A finally action", symbolDescription(sol, refindex.SymbolAction, "cleanup"))

	// Unknown name and nil solution yield empty.
	assert.Empty(t, symbolDescription(sol, refindex.SymbolResolver, "nope"))
	assert.Empty(t, symbolDescription(nil, refindex.SymbolResolver, "myResolver"))
}

func TestHoverMarkdown_PrefixedCELTokenIsNotAFunction(t *testing.T) {
	// A reference-prefixed CEL/template token (e.g. "_.foo") has no function
	// metadata; hover must return "".
	s := newTestServer(t)
	e := &DocEntry{Raw: []byte("expr: _.foo\n")}
	md := s.hoverMarkdown(e, CursorContext{Kind: CursorCEL, ExprPrefix: "_.", PartialToken: "foo"}, protocol.Position{})
	assert.Empty(t, md)
}

func TestKeyHover_Concept(t *testing.T) {
	// The "workflow" key matches a concept, so its hover includes the concept
	// summary alongside the schema field doc.
	md := keyHover("spec.workflow")
	assert.Contains(t, md, "concept")
	assert.Contains(t, md, "Workflow")
}

func TestKeyHover_DynamicMapKeyUsesNormalizedLabel(t *testing.T) {
	// Hovering a dynamic map-key segment (a resolver instance name under
	// resolvers:) must label the hover with the normalized container field
	// ("resolvers") whose doc is actually shown -- not the raw instance name,
	// which would mislabel the container field's doc.
	md := keyHover("spec.resolvers.myResolver")
	assert.Contains(t, md, "**field** `resolvers`", "labels with the normalized field, not the instance name")
	assert.Contains(t, md, "Resolver definitions keyed by name", "shows the resolvers field doc")
	assert.NotContains(t, md, "myResolver", "must not label the container doc with the dynamic key name")
}

func TestHover_CachedPluginProviderOffline(t *testing.T) {
	tmpRoot := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", filepath.Join(tmpRoot, "xdg-cache"))
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(tmpRoot, "xdg-config"))
	xdg.Reload()
	t.Cleanup(xdg.Reload)

	const bin = "lsphover"
	pCache := plugin.NewCache(settings.PluginCacheDirFor(bin))
	binPath, err := pCache.Put("acme-hover", "1.0.0", plugin.CurrentPlatform(), []byte("non-executable-stub"))
	require.NoError(t, err)

	descCache := plugin.NewDescriptorCache(t.TempDir(), 0)
	require.NoError(t, descCache.PutForBinary("acme-hover", binPath, provider.Descriptor{
		Name:         "acme-hover",
		DisplayName:  "Acme Hover Provider",
		APIVersion:   "v1",
		Version:      semver.MustParse("1.0.0"),
		Description:  "Offline cached plugin hover",
		Capabilities: []provider.Capability{provider.CapabilityFrom},
		Schema: schemahelper.ObjectSchema([]string{"endpoint"}, map[string]*jsonschema.Schema{
			"endpoint": schemahelper.StringProp("Target endpoint URL"),
		}),
	}))

	reg, err := builtin.DefaultRegistry(context.Background())
	require.NoError(t, err)
	s := NewServer(
		bin,
		"test",
		reg,
		WithServerContext(config.WithConfig(context.Background(), &config.Config{})),
		WithDescriptorCache(descCache),
	)

	const doc = `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: hover-cached
bundle:
  plugins:
    - name: acme-hover
      kind: provider
      version: "^1.0.0"
spec:
  resolvers:
    data:
      resolve:
        with:
          - provider: acme-hover
            inputs:
              endpoint: https://example.com
`
	uri := protocol.DocumentUri("file:///hover-cached.yaml")
	s.setDoc(uri, 1, doc)
	pos := posAt(t, doc, "provider: acme-hover", "acme-hover", 2)

	h, err := s.hover(nil, &protocol.HoverParams{
		TextDocumentPositionParams: protocol.TextDocumentPositionParams{
			TextDocument: protocol.TextDocumentIdentifier{URI: uri},
			Position:     pos,
		},
	})
	require.NoError(t, err)
	require.NotNil(t, h)
	mc, ok := h.Contents.(protocol.MarkupContent)
	require.True(t, ok)
	assert.Contains(t, mc.Value, "`acme-hover`")
	assert.Contains(t, mc.Value, "Acme Hover Provider")
	assert.Contains(t, mc.Value, "Target endpoint URL")

	// Default 3-arg NewServer (nil WithServerContext) must not panic hovering
	// official or unknown providers, and omitted plugin kind must resolve.
	defaultSrv := NewServer(bin, "test", reg, WithDescriptorCache(descCache))
	const noKindDoc = `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: hover-default
bundle:
  plugins:
    - name: acme-hover
      version: "^1.0.0"
spec:
  resolvers:
    officialProv:
      resolve:
        with:
          - provider: exec
            inputs:
              command: echo hi
    unknownProv:
      resolve:
        with:
          - provider: unknown-xyz
    omittedKind:
      resolve:
        with:
          - provider: acme-hover
            inputs:
              endpoint: https://example.com
`
	defaultURI := protocol.DocumentUri("file:///hover-default.yaml")
	defaultSrv.setDoc(defaultURI, 1, noKindDoc)

	hOfficial, err := defaultSrv.hover(nil, &protocol.HoverParams{
		TextDocumentPositionParams: protocol.TextDocumentPositionParams{
			TextDocument: protocol.TextDocumentIdentifier{URI: defaultURI},
			Position:     posAt(t, noKindDoc, "provider: exec", "exec", 2),
		},
	})
	require.NoError(t, err)
	_ = hOfficial

	hUnknown, err := defaultSrv.hover(nil, &protocol.HoverParams{
		TextDocumentPositionParams: protocol.TextDocumentPositionParams{
			TextDocument: protocol.TextDocumentIdentifier{URI: defaultURI},
			Position:     posAt(t, noKindDoc, "provider: unknown-xyz", "unknown-xyz", 2),
		},
	})
	require.NoError(t, err)
	assert.Nil(t, hUnknown)

	hOmitted, err := defaultSrv.hover(nil, &protocol.HoverParams{
		TextDocumentPositionParams: protocol.TextDocumentPositionParams{
			TextDocument: protocol.TextDocumentIdentifier{URI: defaultURI},
			Position:     posAt(t, noKindDoc, "provider: acme-hover", "acme-hover", 2),
		},
	})
	require.NoError(t, err)
	require.NotNil(t, hOmitted)
	mcOmitted, ok := hOmitted.Contents.(protocol.MarkupContent)
	require.True(t, ok)
	assert.Contains(t, mcOmitted.Value, "`acme-hover`")
}
