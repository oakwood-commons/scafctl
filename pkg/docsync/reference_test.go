// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package docsync

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"
	authofficial "github.com/oakwood-commons/scafctl/pkg/auth/official"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/provider/builtin"
	"github.com/oakwood-commons/scafctl/pkg/provider/official"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRenderReferencePages_DeterministicAndComplete(t *testing.T) {
	t.Parallel()

	pages1, err := RenderReferencePages()
	require.NoError(t, err)
	pages2, err := RenderReferencePages()
	require.NoError(t, err)

	expectedFiles := ReferenceFilenames()
	require.Len(t, pages1, len(expectedFiles))
	assert.Equal(t, expectedFiles, []string{
		"builtin-providers-reference.md",
		"cel-reference.md",
		"cli-reference.md",
		"go-template-reference.md",
		"lint-rules-reference.md",
		"solution-schema-reference.md",
	})

	for _, name := range expectedFiles {
		content1 := pages1[name]
		content2 := pages2[name]
		assert.Equal(t, content1, content2, "generated page %s must be deterministic", name)
		assert.Contains(t, content1, GeneratedReferenceHeader)
		assert.True(t, strings.HasSuffix(content1, "\n"), "page %s must end with newline", name)

		// Enforce pure ASCII across all generated reference pages.
		for i, r := range content1 {
			if r > 0x7f {
				t.Fatalf("page %s contains non-ASCII rune %q at byte offset %d", name, r, i)
			}
		}
	}

	// Verify CLI page does not advertise deprecated aliases.
	cliMD := pages1["cli-reference.md"]
	assert.Contains(t, cliMD, "### `scafctl run solution`")
	assert.Contains(t, cliMD, "### `scafctl validate solution`")
	assert.NotContains(t, cliMD, "### `scafctl lint`")
	assert.NotContains(t, cliMD, "### `scafctl build`")

	// Verify Schema page covers primary kinds and derives authoritative requiredness.
	schemaMD := pages1["solution-schema-reference.md"]
	for _, kind := range []string{"`solution`", "`spec`", "`resolver`", "`workflow`", "`action`", "`valueref`"} {
		assert.Contains(t, schemaMD, kind)
	}
	assert.Contains(t, schemaMD, "| `apiVersion` | `string` | Yes |")
	assert.Contains(t, schemaMD, "| `kind` | `string` | Yes |")
	assert.Contains(t, schemaMD, "| `metadata` | `Metadata` | Yes |")
	assert.Contains(t, schemaMD, "| `metadata.name` | `string` | Yes |")
	assert.Contains(t, schemaMD, "| `metadata.version` | `Version` | No |")
	assert.Contains(t, schemaMD, "| `spec.resolvers.name` | `string` | No |")
	assert.Contains(t, schemaMD, "| `spec.resolvers.resolve` | `ResolvePhase` | Yes |")
	assert.Contains(t, schemaMD, "| `maxAttempts` | `int` | Yes |")
	assert.Contains(t, schemaMD, "| `tkn.handler` | `string` | Yes |")
	assert.Contains(t, schemaMD, "| `inputs.tkn.handler` | `string` | Yes |")
	assert.Contains(t, schemaMD, "| `params.name` | `string` | Yes |")
	assert.Contains(t, schemaMD, "| `functions.params.name` | `string` | Yes |")

	// Verify Providers page covers all 11 built-ins, 13 official providers, and 4 official auth handlers,
	// including nested object/array item schemas and item-count constraints.
	provMD := pages1["builtin-providers-reference.md"]
	for _, name := range builtin.ProviderNames() {
		assert.Contains(t, provMD, "### `"+name+"`")
	}
	for _, p := range official.DefaultProviders() {
		assert.Contains(t, provMD, "[`"+p.Name+"`](provider-reference.md#"+markdownAnchor(p.Name)+")")
	}
	for _, h := range authofficial.DefaultAuthHandlers() {
		assert.Contains(t, provMD, "| `"+h.Name+"` |")
	}
	assert.Contains(t, provMD, "| `ignoredBlocks` | `array` | No | -- | maxItems: 20 |")
	assert.Contains(t, provMD, "| `ignoredBlocks[].start` | `string` |")
	assert.Contains(t, provMD, "| `forEach.in` | `any` | Yes |")

	// Verify CEL and Go template reference pages.
	celMD := pages1["cel-reference.md"]
	assert.Contains(t, celMD, "Phase Availability Matrix")
	assert.Contains(t, celMD, "`__self`")
	assert.Contains(t, celMD, "`map.merge`")

	gotmplMD := pages1["go-template-reference.md"]
	assert.Contains(t, gotmplMD, "`toHcl`")
	assert.Contains(t, gotmplMD, "`toYaml`")
	assert.Contains(t, gotmplMD, "`upper`")
	assert.Contains(t, gotmplMD, "goTemplate.allowEnvFunctions")
	assert.Contains(t, gotmplMD, "scafctl serve")

	// Verify Lint Rules page includes resolver mutation rules.
	lintMD := pages1["lint-rules-reference.md"]
	assert.Contains(t, lintMD, "### `write-operation-in-resolver`")
	assert.Contains(t, lintMD, "### `http-mutating-in-resolver`")
}

func TestSyncAndCheckReferenceDir(t *testing.T) {
	t.Parallel()

	refDir := t.TempDir()

	// Missing files trigger ErrDriftDetected on CheckReferenceDir.
	checkSum, err := CheckReferenceDir(refDir)
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrDriftDetected)
	assert.Equal(t, ReferenceFilenames(), checkSum.DriftedFiles)

	// SyncReferenceDir writes all 6 pages cleanly.
	syncSum, err := SyncReferenceDir(refDir)
	require.NoError(t, err)
	assert.Equal(t, 6, syncSum.CheckedFiles)
	assert.Equal(t, ReferenceFilenames(), syncSum.UpdatedFiles)

	// Re-running SyncReferenceDir is a no-op.
	syncSum2, err := SyncReferenceDir(refDir)
	require.NoError(t, err)
	assert.Empty(t, syncSum2.UpdatedFiles)

	// CheckReferenceDir passes cleanly (even with CRLF normalization).
	checkSum2, err := CheckReferenceDir(refDir)
	require.NoError(t, err)
	assert.Empty(t, checkSum2.DriftedFiles)

	lintPath := filepath.Join(refDir, "lint-rules-reference.md")
	raw, err := os.ReadFile(lintPath)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(lintPath, []byte(strings.ReplaceAll(string(raw), "\n", "\r\n")), 0o600))
	checkSum3, err := CheckReferenceDir(refDir)
	require.NoError(t, err)
	assert.Empty(t, checkSum3.DriftedFiles)

	// Manual edit is detected as drift.
	require.NoError(t, os.WriteFile(lintPath, []byte("drifted\n"), 0o600))
	checkSum4, err := CheckReferenceDir(refDir)
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrDriftDetected)
	assert.Equal(t, []string{"lint-rules-reference.md"}, checkSum4.DriftedFiles)
}

func TestSyncReferenceDir_MissingRootReturnsError(t *testing.T) {
	t.Parallel()

	missing := filepath.Join(t.TempDir(), "does-not-exist")
	_, err := SyncReferenceDir(missing)
	require.Error(t, err)
	assert.NotErrorIs(t, err, ErrDriftDetected)
}

func TestMarkdownAnchorAndReferenceSelfLinks(t *testing.T) {
	t.Parallel()

	assert.Equal(t, "arraysgroupby", markdownAnchor("arrays.groupBy"))
	assert.Equal(t, "scafctl-run-solution", markdownAnchor("scafctl run solution"))
	assert.Equal(t, "__self", markdownAnchor("__self"))

	pages, err := RenderReferencePages()
	require.NoError(t, err)

	for name, content := range pages {
		headings := make(map[string]struct{})
		for _, line := range strings.Split(content, "\n") {
			if !strings.HasPrefix(line, "#") {
				continue
			}
			title := strings.TrimSpace(strings.TrimLeft(line, "#"))
			if title != "" {
				headings[markdownAnchor(title)] = struct{}{}
			}
		}

		idx := 0
		for {
			start := strings.Index(content[idx:], "](#")
			if start == -1 {
				break
			}
			anchorStart := idx + start + len("](#")
			end := strings.IndexByte(content[anchorStart:], ')')
			require.NotEqual(t, -1, end, "unclosed anchor link in %s", name)
			anchor := content[anchorStart : anchorStart+end]
			assert.Contains(t, headings, anchor, "broken self-link #%s in %s", anchor, name)
			idx = anchorStart + end + 1
		}
	}
}

func TestSanitizeCommandExamples_Rewrites(t *testing.T) {
	in := "cat template.tmpl | scafctl eval template\nSCAFCTL_MCP_AUTH_TOKEN=<secret> scafctl mcp serve --log-file /tmp/scafctl-mcp.log\n"
	out := sanitizeCommandExamples(in)
	assert.Contains(t, out, "echo '{{ ._.config.host }}' | scafctl eval template")
	assert.Contains(t, out, "./scafctl-mcp.log")
	assert.NotContains(t, out, "/tmp/scafctl-mcp.log")
	assert.Contains(t, out, "# Set SCAFCTL_MCP_AUTH_TOKEN in your environment first")
	assert.NotContains(t, out, "SCAFCTL_MCP_AUTH_TOKEN=<secret> scafctl")
}

func TestBuildSafeProviderCLIExamples_SingleQuoteFallback(t *testing.T) {
	desc := &provider.Descriptor{
		Name: "demo",
		Schema: &jsonschema.Schema{
			Required: []string{"query"},
			Properties: map[string]*jsonschema.Schema{
				"query": {Type: "string", Examples: []any{"it's $(printf SUBSTITUTED)"}},
			},
		},
	}
	examples := buildSafeProviderCLIExamples(desc)
	assert.Equal(t, []string{
		`scafctl run provider demo '@inputs.yaml'`,
	}, examples)
}
