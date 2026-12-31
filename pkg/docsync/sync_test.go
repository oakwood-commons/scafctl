// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package docsync

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestValidateMarkerPath(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		raw     string
		want    string
		wantErr bool
	}{
		{name: "simple nested path", raw: "getting-started/01-getting-started/hello.yaml", want: "getting-started/01-getting-started/hello.yaml"},
		{name: "single file", raw: "hello.yaml", want: "hello.yaml"},
		{name: "double dots inside filename allowed", raw: "foo..bar.yaml", want: "foo..bar.yaml"},
		{name: "empty rejected", raw: "", wantErr: true},
		{name: "whitespace only rejected", raw: "   ", wantErr: true},
		{name: "internal space rejected", raw: "dir/my file.yaml", wantErr: true},
		{name: "tab rejected", raw: "dir/\tfile.yaml", wantErr: true},
		{name: "backslash rejected", raw: `getting-started\hello.yaml`, wantErr: true},
		{name: "leading slash rejected", raw: "/etc/passwd", wantErr: true},
		{name: "windows drive rejected", raw: "C:/foo/bar.yaml", wantErr: true},
		{name: "dot segment rejected", raw: "./hello.yaml", wantErr: true},
		{name: "dotdot segment rejected", raw: "../secret.yaml", wantErr: true},
		{name: "embedded dotdot segment rejected before clean", raw: "a/../b.yaml", wantErr: true},
		{name: "empty segment rejected", raw: "a//b.yaml", wantErr: true},
		{name: "trailing slash rejected", raw: "a/b/", wantErr: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := ValidateMarkerPath(tc.raw)
			if tc.wantErr {
				require.Error(t, err)
				assert.ErrorIs(t, err, ErrInvalidMarkerPath)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}
}

func TestSyncContent_TopLevelAndIdempotent(t *testing.T) {
	t.Parallel()

	files := map[string][]byte{
		"getting-started/01-getting-started/hello.yaml": []byte("apiVersion: scafctl.io/v1\nkind: Solution\n\nmetadata:\n  name: hello-world\n"),
	}
	readSource := func(rel string) ([]byte, error) {
		b, ok := files[rel]
		if !ok {
			return nil, os.ErrNotExist
		}
		return b, nil
	}

	doc := "# Getting Started\n\n<!-- tutorial-file: getting-started/01-getting-started/hello.yaml -->\n```yaml\nstale: true\n```\n<!-- /tutorial-file -->\n\nDone.\n"
	synced, count, err := SyncContent(doc, "getting-started.md", readSource)
	require.NoError(t, err)
	assert.Equal(t, 1, count)

	want := "# Getting Started\n\n<!-- tutorial-file: getting-started/01-getting-started/hello.yaml -->\n```yaml\napiVersion: scafctl.io/v1\nkind: Solution\n\nmetadata:\n  name: hello-world\n```\n<!-- /tutorial-file -->\n\nDone.\n"
	assert.Equal(t, want, synced)

	// Re-running on its own output must be byte-identical.
	resynced, count2, err := SyncContent(synced, "getting-started.md", readSource)
	require.NoError(t, err)
	assert.Equal(t, 1, count2)
	assert.Equal(t, synced, resynced)
}

func TestSyncContent_IndentedStepsAndBlankLines(t *testing.T) {
	t.Parallel()

	files := map[string][]byte{
		"core/demo/app.yaml": []byte("apiVersion: scafctl.io/v1\r\n\r\nkind: Solution\r\n"),
	}
	readSource := func(rel string) ([]byte, error) {
		return files[rel], nil
	}

	doc := "1. **Step 1**\n\n   <!-- tutorial-file: core/demo/app.yaml -->\n   ```yaml\n   old: true\n   ```\n   <!-- /tutorial-file -->\n"
	synced, count, err := SyncContent(doc, "demo.md", readSource)
	require.NoError(t, err)
	assert.Equal(t, 1, count)

	want := "1. **Step 1**\n\n   <!-- tutorial-file: core/demo/app.yaml -->\n   ```yaml\n   apiVersion: scafctl.io/v1\n\n   kind: Solution\n   ```\n   <!-- /tutorial-file -->\n"
	assert.Equal(t, want, synced)
}

func TestSyncContent_BootstrapsEmptyMarkerPairAndUpgradesBacktickFence(t *testing.T) {
	t.Parallel()

	files := map[string][]byte{
		"core/demo/script.md":         []byte("Example:\n\n```yaml\nkey: val\n```\n"),
		"core/demo/template.yaml.tpl": []byte("name: {{ .name }}\n"),
		"core/demo/data.json":         []byte("{\"ok\": true}\n"),
		"core/demo/infra.hcl":         []byte("resource \"x\" \"y\" {}\n"),
		"core/demo/run.sh":            []byte("echo ok\n"),
		"core/demo/win.ps1":           []byte("Write-Output ok\n"),
		"core/demo/plain.tmpl":        []byte("{{ .val }}\n"),
	}
	readSource := func(rel string) ([]byte, error) {
		return files[rel], nil
	}

	doc := strings.Join([]string{
		"<!-- tutorial-file: core/demo/script.md -->",
		"<!-- /tutorial-file -->",
		"<!-- tutorial-file: core/demo/template.yaml.tpl -->",
		"<!-- /tutorial-file -->",
		"<!-- tutorial-file: core/demo/data.json -->",
		"<!-- /tutorial-file -->",
		"<!-- tutorial-file: core/demo/infra.hcl -->",
		"<!-- /tutorial-file -->",
		"<!-- tutorial-file: core/demo/run.sh -->",
		"<!-- /tutorial-file -->",
		"<!-- tutorial-file: core/demo/win.ps1 -->",
		"<!-- /tutorial-file -->",
		"<!-- tutorial-file: core/demo/plain.tmpl -->",
		"<!-- /tutorial-file -->",
	}, "\n")

	synced, count, err := SyncContent(doc, "bootstrap.md", readSource)
	require.NoError(t, err)
	assert.Equal(t, 7, count)
	assert.Contains(t, synced, "~~~markdown\nExample:\n\n```yaml\nkey: val\n```\n~~~")
	assert.Contains(t, synced, "```yaml\nname: {{ .name }}\n```")
	assert.Contains(t, synced, "```json\n{\"ok\": true}\n```")
	assert.Contains(t, synced, "```hcl\nresource \"x\" \"y\" {}\n```")
	assert.Contains(t, synced, "```bash\necho ok\n```")
	assert.Contains(t, synced, "```powershell\nWrite-Output ok\n```")
	assert.Contains(t, synced, "```gotmpl\n{{ .val }}\n```")
}

func TestSyncContent_Errors(t *testing.T) {
	t.Parallel()

	readSource := func(rel string) ([]byte, error) {
		if rel == "exists.yaml" {
			return []byte("ok: true\n"), nil
		}
		return nil, os.ErrNotExist
	}

	tests := []struct {
		name    string
		doc     string
		wantErr error
	}{
		{
			name:    "unclosed marker at EOF",
			doc:     "<!-- tutorial-file: exists.yaml -->\n```yaml\n```",
			wantErr: ErrMalformedMarker,
		},
		{
			name:    "nested open marker",
			doc:     "<!-- tutorial-file: exists.yaml -->\n<!-- tutorial-file: exists.yaml -->\n<!-- /tutorial-file -->",
			wantErr: ErrMalformedMarker,
		},
		{
			name:    "orphan closing marker",
			doc:     "hello\n<!-- /tutorial-file -->\n",
			wantErr: ErrMalformedMarker,
		},
		{
			name:    "inline marker with prose",
			doc:     "See <!-- tutorial-file: exists.yaml --> inline\n",
			wantErr: ErrMalformedMarker,
		},
		{
			name:    "multiple markers on one line",
			doc:     "<!-- tutorial-file: exists.yaml --><!-- tutorial-file: exists.yaml -->\n<!-- /tutorial-file -->\n",
			wantErr: ErrMalformedMarker,
		},
		{
			name:    "path traversal in marker",
			doc:     "<!-- tutorial-file: ../secret.yaml -->\n<!-- /tutorial-file -->\n",
			wantErr: ErrInvalidMarkerPath,
		},
		{
			name:    "missing source file",
			doc:     "<!-- tutorial-file: missing.yaml -->\n<!-- /tutorial-file -->\n",
			wantErr: os.ErrNotExist,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, _, err := SyncContent(tc.doc, "test.md", readSource)
			require.Error(t, err)
			assert.ErrorIs(t, err, tc.wantErr)
		})
	}

	_, _, err := SyncContent("hello", "test.md", nil)
	require.Error(t, err)
}

func TestSyncContent_EdgeCases(t *testing.T) {
	t.Parallel()

	files := map[string][]byte{
		"demo/empty.yaml":    {},
		"demo/backticks.md":  []byte("Text\n\n```yaml\na: 1\n```\n"),
		"demo/tildes.md":     []byte("Text\n\n```yaml\na: 1\n```\n\n~~~text\nhi\n~~~\n"),
		"demo/nested-doc.md": []byte("# Doc\n\n<!-- tutorial-file: demo/empty.yaml -->\n<!-- /tutorial-file -->\n"),
		"demo/run.sh.tpl":    []byte("echo {{ .x }}\n"),
		"demo/win.ps1.tpl":   []byte("Write-Output {{ .x }}\n"),
	}
	readSource := func(rel string) ([]byte, error) {
		b, ok := files[rel]
		if !ok {
			return nil, os.ErrNotExist
		}
		return b, nil
	}

	// Empty document.
	out, count, err := SyncContent("", "empty.md", readSource)
	require.NoError(t, err)
	assert.Equal(t, 0, count)
	assert.Equal(t, "", out)

	// Empty payload.
	out, count, err = SyncContent("<!-- tutorial-file: demo/empty.yaml -->\n```yaml\nold: 1\n```\n<!-- /tutorial-file -->\n", "a.md", readSource)
	require.NoError(t, err)
	assert.Equal(t, 1, count)
	assert.Equal(t, "<!-- tutorial-file: demo/empty.yaml -->\n```yaml\n```\n<!-- /tutorial-file -->\n", out)

	// Upgrading an existing backtick fence to ~~~ and to ~~~~ when both appear.
	out, _, err = SyncContent("<!-- tutorial-file: demo/backticks.md -->\n```markdown\nold\n```\n<!-- /tutorial-file -->\n", "a.md", readSource)
	require.NoError(t, err)
	assert.Contains(t, out, "~~~markdown\nText\n\n```yaml\na: 1\n```\n~~~")

	out, _, err = SyncContent("<!-- tutorial-file: demo/tildes.md -->\n```markdown\nold\n```\n<!-- /tutorial-file -->\n", "a.md", readSource)
	require.NoError(t, err)
	assert.Contains(t, out, "~~~~markdown\nText\n")
	assert.Contains(t, out, "\n~~~~\n<!-- /tutorial-file -->")

	// Markdown payload containing literal tutorial-file comments remains idempotent,
	// including when a blank line separates the opening marker from its code fence.
	docWithNested := "<!-- tutorial-file: demo/nested-doc.md -->\n<!-- /tutorial-file -->\n"
	pass1, _, err := SyncContent(docWithNested, "a.md", readSource)
	require.NoError(t, err)
	pass2, _, err := SyncContent(pass1, "a.md", readSource)
	require.NoError(t, err)
	assert.Equal(t, pass1, pass2)

	docWithBlankBeforeFence := "<!-- tutorial-file: demo/nested-doc.md -->\n\n```markdown\n# Doc\n\n<!-- tutorial-file: demo/empty.yaml -->\n<!-- /tutorial-file -->\n```\n<!-- /tutorial-file -->\n"
	blankOut, blankCount, err := SyncContent(docWithBlankBeforeFence, "a.md", readSource)
	require.NoError(t, err)
	assert.Equal(t, 1, blankCount)
	assert.Equal(t, pass1, blankOut)

	// Literal tutorial markers inside ordinary Markdown code fences are left untouched,
	// while directives outside fences still synchronize normally.
	fencedExampleDoc := strings.Join([]string{
		"# Authoring Guide",
		"",
		"~~~markdown",
		"<!-- tutorial-file: does/not/exist.yaml -->",
		"```yaml",
		"example: true",
		"```",
		"<!-- /tutorial-file -->",
		"~~~",
		"",
		"````markdown",
		"<!-- tutorial-file: ../invalid/path.yaml -->",
		"<!-- /tutorial-file -->",
		"````",
		"",
		"<!-- tutorial-file: demo/empty.yaml -->",
		"<!-- /tutorial-file -->",
	}, "\n")
	fencedOut, fencedCount, err := SyncContent(fencedExampleDoc, "guide.md", readSource)
	require.NoError(t, err)
	assert.Equal(t, 1, fencedCount)
	assert.Contains(t, fencedOut, "<!-- tutorial-file: does/not/exist.yaml -->")
	assert.Contains(t, fencedOut, "<!-- tutorial-file: ../invalid/path.yaml -->")
	assert.Contains(t, fencedOut, "<!-- tutorial-file: demo/empty.yaml -->\n```yaml\n```\n<!-- /tutorial-file -->")

	// Deeply indented closing-looking fences inside an outer fence do not close the outer fence prematurely,
	// and fenced marker examples inside blockquotes remain literal without error.
	nestedIndentAndBlockquoteDoc := strings.Join([]string{
		"# Container & Indent Safety",
		"",
		"```yaml",
		"template: |",
		"                ```bash",
		"                echo hi",
		"                ```",
		"```",
		"",
		"> ```markdown",
		"> <!-- tutorial-file: ../still-literal.yaml -->",
		"> <!-- /tutorial-file -->",
		"> ```",
		"",
		"> ```markdown",
		"> <!-- tutorial-file: ../implicit-bq-end.yaml -->",
		"",
		"<!-- tutorial-file: demo/empty.yaml -->",
		"<!-- /tutorial-file -->",
	}, "\n")
	nestedOut, nestedCount, err := SyncContent(nestedIndentAndBlockquoteDoc, "nested.md", readSource)
	require.NoError(t, err)
	assert.Equal(t, 1, nestedCount)
	assert.Contains(t, nestedOut, "<!-- tutorial-file: ../still-literal.yaml -->")
	assert.Contains(t, nestedOut, "<!-- tutorial-file: ../implicit-bq-end.yaml -->")
	assert.Contains(t, nestedOut, "<!-- tutorial-file: demo/empty.yaml -->\n```yaml\n```\n<!-- /tutorial-file -->")

	// .sh.tpl and .ps1.tpl stem inference.
	scriptsDoc := "<!-- tutorial-file: demo/run.sh.tpl -->\n<!-- /tutorial-file -->\n<!-- tutorial-file: demo/win.ps1.tpl -->\n<!-- /tutorial-file -->\n"
	scriptsOut, scCount, err := SyncContent(scriptsDoc, "scripts.md", readSource)
	require.NoError(t, err)
	assert.Equal(t, 2, scCount)
	assert.Contains(t, scriptsOut, "```bash\necho {{ .x }}\n```")
	assert.Contains(t, scriptsOut, "```powershell\nWrite-Output {{ .x }}\n```")
}

func TestSyncDirAndCheckDir(t *testing.T) {
	t.Parallel()

	tmp := t.TempDir()
	filesDir := filepath.Join(tmp, "files")
	docsDir := filepath.Join(tmp, "docs")
	require.NoError(t, os.MkdirAll(filepath.Join(filesDir, "track"), 0o755))
	require.NoError(t, os.MkdirAll(filepath.Join(docsDir, "guides", "sub"), 0o755))
	require.NoError(t, os.MkdirAll(filepath.Join(docsDir, ".hidden"), 0o755))

	require.NoError(t, os.WriteFile(filepath.Join(filesDir, "track", "demo.yaml"), []byte("apiVersion: scafctl.io/v1\nkind: Solution\n"), 0o600))

	docPath := filepath.Join(docsDir, "guides", "sub", "demo.md")
	require.NoError(t, os.WriteFile(docPath, []byte("# Demo\r\n\r\n<!-- tutorial-file: track/demo.yaml -->\r\n```yaml\r\nstale: true\r\n```\r\n<!-- /tutorial-file -->\r\n"), 0o600))

	// Hidden dir and symlinked .md files in docsDir must be skipped.
	require.NoError(t, os.WriteFile(filepath.Join(docsDir, ".hidden", "ignored.md"), []byte("<!-- tutorial-file: missing.yaml -->\n<!-- /tutorial-file -->\n"), 0o600))
	require.NoError(t, os.Symlink(docPath, filepath.Join(docsDir, "link.md")))

	// CheckDir fails with ErrDriftDetected and leaves file untouched.
	checkSum, err := CheckDir(filesDir, docsDir)
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrDriftDetected)
	require.NotNil(t, checkSum)
	assert.Equal(t, []string{"guides/sub/demo.md"}, checkSum.DriftedFiles)

	rawBefore, err := os.ReadFile(docPath)
	require.NoError(t, err)
	assert.Contains(t, string(rawBefore), "stale: true")

	// SyncDir updates guides/sub/demo.md and preserves 0o600 permissions.
	syncSum, err := SyncDir(filesDir, docsDir)
	require.NoError(t, err)
	assert.Equal(t, 1, syncSum.CheckedFiles)
	assert.Equal(t, 1, syncSum.SyncedMarkers)
	assert.Equal(t, []string{"guides/sub/demo.md"}, syncSum.UpdatedFiles)

	info, err := os.Stat(docPath)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())

	// Second SyncDir is a clean no-op.
	syncSum2, err := SyncDir(filesDir, docsDir)
	require.NoError(t, err)
	assert.Empty(t, syncSum2.UpdatedFiles)

	// CheckDir now passes cleanly even with CRLF line endings on disk.
	syncedLF, err := os.ReadFile(docPath)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(docPath, []byte(strings.ReplaceAll(string(syncedLF), "\n", "\r\n")), 0o600))
	checkSum2, err := CheckDir(filesDir, docsDir)
	require.NoError(t, err)
	assert.Empty(t, checkSum2.DriftedFiles)
	assert.Equal(t, 1, checkSum2.SyncedMarkers)
}

func TestSyncDir_EmptyDocsAndSymlinkEscapeAndReadOnlyError(t *testing.T) {
	t.Parallel()

	tmp := t.TempDir()
	filesDir := filepath.Join(tmp, "files")
	docsDir := filepath.Join(tmp, "docs")
	require.NoError(t, os.MkdirAll(filesDir, 0o755))
	require.NoError(t, os.MkdirAll(docsDir, 0o755))

	// Empty docsDir succeeds cleanly.
	sum, err := CheckDir(filesDir, docsDir)
	require.NoError(t, err)
	assert.Equal(t, 0, sum.CheckedFiles)

	// Escaping symlink in filesDir is rejected by os.OpenRoot.
	outside := filepath.Join(tmp, "secret.yaml")
	require.NoError(t, os.WriteFile(outside, []byte("secret: 1\n"), 0o600))
	require.NoError(t, os.Symlink(outside, filepath.Join(filesDir, "escape.yaml")))
	docPath := filepath.Join(docsDir, "escape.md")
	require.NoError(t, os.WriteFile(docPath, []byte("<!-- tutorial-file: escape.yaml -->\n<!-- /tutorial-file -->\n"), 0o600))

	_, err = SyncDir(filesDir, docsDir)
	require.Error(t, err)

	// writeConfinedFile fails cleanly with zero temp leftovers when the target path is a directory.
	roDocs := filepath.Join(tmp, "ro-docs")
	roSub := filepath.Join(roDocs, "sub")
	require.NoError(t, os.MkdirAll(filepath.Join(roSub, "dir.md"), 0o700))

	docsRoot, openErr := os.OpenRoot(roDocs)
	require.NoError(t, openErr)
	t.Cleanup(func() { _ = docsRoot.Close() })

	err = writeConfinedFile(docsRoot, filepath.Join("sub", "dir.md"), []byte("ok\n"), 0o600)
	require.Error(t, err)

	entries, readDirErr := os.ReadDir(roSub)
	require.NoError(t, readDirErr)
	for _, e := range entries {
		assert.False(t, strings.Contains(e.Name(), ".tmp-"), "temp file leaked: %s", e.Name())
	}
}

func TestSyncDir_MissingRootsReturnError(t *testing.T) {
	t.Parallel()

	tmp := t.TempDir()
	_, err := SyncDir(filepath.Join(tmp, "missing-files"), tmp)
	require.Error(t, err)
	assert.False(t, errors.Is(err, ErrDriftDetected))

	_, err = CheckDir(tmp, filepath.Join(tmp, "missing-docs"))
	require.Error(t, err)
}

func TestSyncContent_HighlightSelectors(t *testing.T) {
	t.Parallel()

	sampleYAML := strings.Join([]string{
		"apiVersion: scafctl.io/v1",
		"kind: Solution",
		"spec:",
		"  resolvers:",
		"    # header comment",
		"    appName:",
		"      type: string",
		"      resolve:",
		"        with:",
		"          - provider: static",
		"            inputs:",
		"              value: demo",
		"",
		"    greeting:",
		"      type: string",
		"      resolve:",
		"        with:",
		"          - provider: cel",
		"            inputs:",
		"              expression: \"'hi ' + _.appName\"",
		"",
	}, "\n")

	readSource := func(rel string) ([]byte, error) {
		if rel == "demo/app.yaml" {
			return []byte(sampleYAML), nil
		}
		return nil, os.ErrNotExist
	}

	t.Run("substring, block, and range selectors compute sorted hl_lines and stay idempotent", func(t *testing.T) {
		t.Parallel()

		doc := strings.Join([]string{
			"1. Step one",
			"",
			"   <!-- tutorial-file: demo/app.yaml hl=\"block:appName:\" hl='range:greeting:..expression:' hl=\"_.appName\" -->",
			"   ```yaml {hl_lines=[1,2]}",
			"   stale: true",
			"   ```",
			"   <!-- /tutorial-file -->",
			"",
		}, "\n")

		synced, count, err := SyncContent(doc, "guide.md", readSource)
		require.NoError(t, err)
		assert.Equal(t, 1, count)
		// appName: is line 6; block spans 6..12 (blank line 13 skipped); greeting..expression is 14..20; _.appName also line 20.
		assert.Contains(t, synced, "   <!-- tutorial-file: demo/app.yaml hl=\"block:appName:\" hl='range:greeting:..expression:' hl=\"_.appName\" -->\n   ```yaml {hl_lines=[6,7,8,9,10,11,12,14,15,16,17,18,19,20]}")

		resynced, count2, err := SyncContent(synced, "guide.md", readSource)
		require.NoError(t, err)
		assert.Equal(t, 1, count2)
		assert.Equal(t, synced, resynced)
	})

	t.Run("un-annotated marker preserves existing hl_lines for backwards compatibility", func(t *testing.T) {
		t.Parallel()

		doc := "<!-- tutorial-file: demo/app.yaml -->\n```yaml {hl_lines=[2,3]}\nstale: true\n```\n<!-- /tutorial-file -->\n"
		synced, count, err := SyncContent(doc, "legacy.md", readSource)
		require.NoError(t, err)
		assert.Equal(t, 1, count)
		assert.Contains(t, synced, "```yaml {hl_lines=[2,3]}\n")
	})

	t.Run("unmatched selector fails closed", func(t *testing.T) {
		t.Parallel()

		for _, attr := range []string{
			`hl="does-not-exist"`,
			`hl="block:missingKey:"`,
			`hl="range:appName:..neverAppears"`,
			`hl="range:neverAppears..appName:"`,
		} {
			doc := "<!-- tutorial-file: demo/app.yaml " + attr + " -->\n<!-- /tutorial-file -->\n"
			_, _, err := SyncContent(doc, "bad.md", readSource)
			require.Error(t, err)
			assert.ErrorIs(t, err, ErrUnmatchedHighlightSelector)
		}
	})

	t.Run("malformed hl attributes fail with ErrMalformedMarker", func(t *testing.T) {
		t.Parallel()

		for _, marker := range []string{
			`<!-- tutorial-file: demo/app.yaml foo="bar" -->`,
			`<!-- tutorial-file: demo/app.yaml hl=unquoted -->`,
			`<!-- tutorial-file: demo/app.yaml hl="unclosed -->`,
			`<!-- tutorial-file: demo/app.yaml hl="" -->`,
			`<!-- tutorial-file: demo/app.yaml hl="block:" -->`,
			`<!-- tutorial-file: demo/app.yaml hl="range:onlyone" -->`,
			`<!-- tutorial-file: demo/app.yaml hl="a"extra -->`,
		} {
			doc := marker + "\n<!-- /tutorial-file -->\n"
			_, _, err := SyncContent(doc, "malformed.md", readSource)
			require.Error(t, err)
			assert.ErrorIs(t, err, ErrMalformedMarker)
		}
	})
}
