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
	"github.com/oakwood-commons/scafctl/pkg/provider/schemahelper"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tliron/glsp"
	protocol "github.com/tliron/glsp/protocol_3_16"
)

func testCliParams() *settings.Run {
	p := settings.NewCliParams()
	p.ExitOnError = false
	return p
}

func TestCommandLsp_Construction(t *testing.T) {
	ioStreams, _, _ := terminal.NewTestIOStreams()
	cmd := CommandLsp(testCliParams(), ioStreams, "scafctl")
	assert.Equal(t, "lsp", cmd.Name())
	require.NotNil(t, cmd.RunE)
	assert.NoError(t, cmd.Args(cmd, []string{}))
	assert.Error(t, cmd.Args(cmd, []string{"unexpected"}), "lsp takes no positional args")
}

func TestCommandLsp_StdioFlag(t *testing.T) {
	ioStreams, _, _ := terminal.NewTestIOStreams()
	cmd := CommandLsp(testCliParams(), ioStreams, "scafctl")

	// The --stdio flag must be registered (LSP clients pass it by convention) so
	// the server is not rejected with "unknown flag".
	flag := cmd.Flags().Lookup("stdio")
	require.NotNil(t, flag, "--stdio flag must be registered")
	assert.Equal(t, "false", flag.DefValue)

	// Parsing --stdio must succeed without error.
	require.NoError(t, cmd.ParseFlags([]string{"--stdio"}))
	v, err := cmd.Flags().GetBool("stdio")
	require.NoError(t, err)
	assert.True(t, v)
}

func TestCommandLsp_EmbedderBinaryName(t *testing.T) {
	p := settings.NewCliParams()
	p.ExitOnError = false
	p.BinaryName = "mycli"
	ioStreams, _, _ := terminal.NewTestIOStreams()
	cmd := CommandLsp(p, ioStreams, "mycli")
	assert.Contains(t, cmd.Long, "mycli language server")
	assert.NotContains(t, cmd.Long, "scafctl language server")
}

func TestCommandLsp_PropagatesContextProviderPolicy(t *testing.T) {
	tmpRoot := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", filepath.Join(tmpRoot, "xdg-cache"))
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(tmpRoot, "xdg-config"))
	xdg.Reload()
	t.Cleanup(xdg.Reload)

	const bin = "mycli"
	p := settings.NewCliParams()
	p.ExitOnError = false
	p.BinaryName = bin

	pCache := plugin.NewCache(settings.PluginCacheDirFor(bin))
	binPath, err := pCache.Put("acme-cmd-lsp", "1.0.0", plugin.CurrentPlatform(), []byte("non-executable-stub"))
	require.NoError(t, err)

	descCache := plugin.NewDescriptorCacheFor(bin, 0)
	require.NoError(t, descCache.PutForBinary("acme-cmd-lsp", binPath, provider.Descriptor{
		Name:            "acme-cmd-lsp",
		APIVersion:      "v1",
		Version:         semver.MustParse("1.0.0"),
		Description:     "Command LSP offline plugin",
		Capabilities:    []provider.Capability{provider.CapabilityFrom, provider.CapabilityAction},
		WriteOperations: []string{"apply"},
		Schema: schemahelper.ObjectSchema([]string{"operation"}, map[string]*jsonschema.Schema{
			"operation": schemahelper.StringProp("Operation", schemahelper.WithEnum("read", "apply")),
		}),
	}))

	const doc = `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: cmd-lsp-policy
bundle:
  plugins:
    - name: acme-cmd-lsp
      kind: provider
      version: "^1.0.0"
spec:
  resolvers:
    op:
      description: cached plugin op
      resolve:
        with:
          - provider: acme-cmd-lsp
            inputs:
              operation: apply
`

	openDoc := func(cmdCtx context.Context) map[string]bool {
		srv := newLSPServer(cmdCtx, p)
		handler := srv.Handler()
		var published protocol.PublishDiagnosticsParams
		glspCtx := &glsp.Context{
			Notify: func(method string, params any) {
				if method == protocol.ServerTextDocumentPublishDiagnostics {
					if diagParams, ok := params.(protocol.PublishDiagnosticsParams); ok {
						published = diagParams
					}
				}
			},
		}
		require.NoError(t, handler.TextDocumentDidOpen(glspCtx, &protocol.DidOpenTextDocumentParams{
			TextDocument: protocol.TextDocumentItem{
				URI:        "file:///cmd-lsp-policy.yaml",
				LanguageID: "yaml",
				Version:    1,
				Text:       doc,
			},
		}))
		codes := make(map[string]bool)
		for _, d := range published.Diagnostics {
			if d.Code != nil {
				if code, ok := d.Code.Value.(string); ok {
					codes[code] = true
				}
			}
		}
		return codes
	}

	allowedCodes := openDoc(config.WithConfig(context.Background(), &config.Config{}))
	assert.True(t, allowedCodes["write-operation-in-resolver"])

	deniedCtx := config.WithConfig(context.Background(), &config.Config{
		Providers: config.ProvidersPolicyConfig{Denied: []string{"acme-cmd-lsp"}},
	})
	deniedCodes := openDoc(deniedCtx)
	assert.False(t, deniedCodes["write-operation-in-resolver"])
}
