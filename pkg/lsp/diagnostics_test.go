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
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/sourcepos"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	protocol "github.com/tliron/glsp/protocol_3_16"
)

func TestDiagnostics_ParseError(t *testing.T) {
	diags := Diagnostics([]byte(":\n  :\n    :"), "bad.yaml", "scafctl", nil)
	require.Len(t, diags, 1)
	assert.Equal(t, protocol.DiagnosticSeverityError, *diags[0].Severity)
	assert.Contains(t, diags[0].Message, "failed to parse solution")
	assert.Equal(t, "scafctl", *diags[0].Source)
}

func TestDiagnostics_CleanReturnsNonNil(t *testing.T) {
	reg, err := builtin.DefaultRegistry(context.Background())
	require.NoError(t, err)
	content := []byte(`apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: clean
spec:
  resolvers:
    appName:
      resolve:
        with:
          - provider: parameter
            inputs:
              value: hello
`)
	diags := Diagnostics(content, "clean.yaml", "scafctl", reg)
	assert.NotNil(t, diags, "must be non-nil so publishing clears stale diagnostics")
}

func TestDiagnostics_UndefinedResolverProducesPositioned(t *testing.T) {
	reg, err := builtin.DefaultRegistry(context.Background())
	require.NoError(t, err)
	content := []byte(`apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: bad
spec:
  resolvers:
    appName:
      resolve:
        with:
          - provider: parameter
            inputs:
              value:
                expr: _.doesNotExist
`)
	diags := Diagnostics(content, "bad.yaml", "scafctl", reg)
	require.NotEmpty(t, diags, "an unknown resolver reference should produce a finding")
	// Every diagnostic has a source, a rule code, and a valid range.
	for _, d := range diags {
		require.NotNil(t, d.Severity)
		assert.Equal(t, "scafctl", *d.Source)
		require.NotNil(t, d.Code)
		assert.GreaterOrEqual(t, d.Range.End.Character, d.Range.Start.Character)
	}
}

func TestDiagnostics_SkipsForeignSourceFileFindings(t *testing.T) {
	reg, err := builtin.DefaultRegistry(context.Background())
	require.NoError(t, err)

	primary := []byte(`apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: composed-lsp
  version: 1.0.0
spec:
  resolvers:
    appName:
      description: App name
      resolve:
        with:
          - provider: static
            inputs:
              value:
                expr: _.missingResolver
`)
	partContent := []byte("spec:\n  testing:\n    config:\n      services:\n        - name: svc\n          type: bogus\n")
	partSM, err := sourcepos.BuildSourceMap(partContent, "/workspace/tests/svc.yaml")
	require.NoError(t, err)

	sol := &solution.Solution{}
	sol.SetPath("/workspace/solution.yaml")
	require.NoError(t, sol.UnmarshalFromBytes(primary))
	sol.SetComposedParts([]solution.ComposedPart{{
		Path:       "/workspace/tests/svc.yaml",
		RawContent: partContent,
		SourceMap:  partSM,
	}})

	diags := diagnosticsFromSolution(sol, primary, "/workspace/solution.yaml", "scafctl", reg)
	require.NotEmpty(t, diags)
	for _, d := range diags {
		require.NotNil(t, d.Code)
		assert.NotEqual(t, "schema-violation", d.Code.Value,
			"foreign composed-fragment finding must not be published on primary document")
	}

	assert.False(t, sameDiagPath("", "."))
	assert.False(t, sameDiagPath(".", ""))
}

func TestDiagnostics_ResolverMutationsAndOfflineDescriptorCache(t *testing.T) {
	tmpRoot := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", filepath.Join(tmpRoot, "xdg-cache"))
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(tmpRoot, "xdg-config"))
	xdg.Reload()
	t.Cleanup(xdg.Reload)

	const bin = "lsptest"
	pCache := plugin.NewCache(settings.PluginCacheDirFor(bin))
	binPath, err := pCache.Put("acme-lsp", "1.0.0", plugin.CurrentPlatform(), []byte("non-executable-stub"))
	require.NoError(t, err)

	descCache := plugin.NewDescriptorCacheFor(bin, 0)
	require.NoError(t, descCache.PutForBinary("acme-lsp", binPath, provider.Descriptor{
		Name:            "acme-lsp",
		APIVersion:      "v1",
		Version:         semver.MustParse("1.0.0"),
		Description:     "Acme LSP provider",
		Capabilities:    []provider.Capability{provider.CapabilityFrom, provider.CapabilityAction},
		WriteOperations: []string{"apply"},
		Schema: schemahelper.ObjectSchema([]string{"operation"}, map[string]*jsonschema.Schema{
			"operation": schemahelper.StringProp("Operation", schemahelper.WithEnum("read", "apply")),
		}),
	}))

	reg, err := builtin.DefaultRegistry(context.Background())
	require.NoError(t, err)

	content := []byte(`apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: lsp-mutations
bundle:
  plugins:
    - name: acme-lsp
      kind: provider
      version: "^1.0.0"
spec:
  resolvers:
    delFile:
      description: file delete
      resolve:
        with:
          - provider: file
            inputs:
              operation: delete
              path: ./x.txt
    delHttp:
      description: http delete
      resolve:
        with:
          - provider: http
            inputs:
              url: https://api.example.com/items/1
              method: DELETE
    extWrite:
      description: cached plugin write
      resolve:
        with:
          - provider: acme-lsp
            inputs:
              operation: apply
              bogusInput: nope
`)

	ctx := config.WithConfig(context.Background(), &config.Config{})
	diags := DiagnosticsWithContext(ctx, content, "solution.yaml", bin, reg)
	codes := make(map[string]bool)
	for _, d := range diags {
		if d.Code != nil {
			if s, ok := d.Code.Value.(string); ok {
				codes[s] = true
			}
		}
	}
	assert.True(t, codes["write-operation-in-resolver"])
	assert.True(t, codes["http-mutating-in-resolver"])
	assert.True(t, codes["unknown-provider-input"])
}

func TestDiagnostics_UnsupportedAPIVersionReportedAlongsideOtherFindings(t *testing.T) {
	t.Parallel()

	reg, err := builtin.DefaultRegistry(context.Background())
	require.NoError(t, err)

	content := []byte(`# Editor header check
apiVersion: scafctl.io/v2
kind: Solution
metadata:
  name: bad-header-lsp
spec:
  resolvers:
    appName:
      description: Resolver with undefined reference
      resolve:
        with:
          - provider: static
            inputs:
              value:
                expr: _.missingRef
`)

	diags := Diagnostics(content, "solution.yaml", "scafctl", reg)
	require.GreaterOrEqual(t, len(diags), 2)

	var (
		sawAPIVersionDiag bool
		sawMissingRefDiag bool
	)
	for _, d := range diags {
		if d.Code != nil && d.Code.Value == "schema-violation" && d.Range.Start.Line == 1 {
			sawAPIVersionDiag = true
			assert.Contains(t, d.Message, "scafctl.io/v1")
			assert.Contains(t, d.Message, "scafctl.io/v2")
		}
		if d.Code != nil && d.Code.Value == "unknown-resolver-reference" {
			sawMissingRefDiag = true
		}
	}

	assert.True(t, sawAPIVersionDiag, "expected LSP diagnostic on line 1 (0-based) naming scafctl.io/v1: %+v", diags)
	assert.True(t, sawMissingRefDiag, "expected sibling resolver diagnostic alongside apiVersion error: %+v", diags)
}
