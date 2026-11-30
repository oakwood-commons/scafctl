// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package fileprovider

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/runmode"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestFileProvider_APISandboxContainment(t *testing.T) {
	t.Parallel()

	p := NewFileProvider()

	t.Run("rejects operations when no staged workspace directory is in context", func(t *testing.T) {
		t.Parallel()
		ctx := runmode.WithMode(context.Background(), runmode.API)

		_, err := p.Execute(ctx, map[string]any{
			"operation": "read",
			"path":      "README.md",
		})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "staged workspace directory")
	})

	t.Run("allows staged bundle operations and rejects absolute, traversal, and symlink escapes", func(t *testing.T) {
		t.Parallel()
		wsDir := t.TempDir()
		outsideDir := t.TempDir()
		outsideFile := filepath.Join(outsideDir, "host-secret.txt")
		require.NoError(t, os.WriteFile(outsideFile, []byte("do-not-read"), 0o600))

		bundledFile := filepath.Join(wsDir, "data", "hello.txt")
		require.NoError(t, os.MkdirAll(filepath.Dir(bundledFile), 0o700))
		require.NoError(t, os.WriteFile(bundledFile, []byte("from-bundle"), 0o600))

		// Symlink file and symlink directory inside workspace pointing outside.
		escapeLink := filepath.Join(wsDir, "escape-file.txt")
		require.NoError(t, os.Symlink(outsideFile, escapeLink))
		escapeDirLink := filepath.Join(wsDir, "escape-dir")
		require.NoError(t, os.Symlink(outsideDir, escapeDirLink))

		ctx := provider.WithSolutionDirectory(runmode.WithMode(context.Background(), runmode.API), wsDir)

		// 1. Valid read, exists, write, merge, write-tree, delete, and state ops inside workspace.
		readOut, err := p.Execute(ctx, map[string]any{"operation": "read", "path": "data/hello.txt"})
		require.NoError(t, err)
		assert.Equal(t, "from-bundle", readOut.Data.(map[string]any)["content"])

		_, err = p.Execute(ctx, map[string]any{
			"operation": "write",
			"path":      "out/generated.txt",
			"content":   "hello",
		})
		require.NoError(t, err)
		assert.FileExists(t, filepath.Join(wsDir, "out", "generated.txt"))

		_, err = p.Execute(ctx, map[string]any{
			"operation": "merge",
			"path":      "out/merged.json",
			"content":   `{"a":1}`,
		})
		require.NoError(t, err)

		_, err = p.Execute(ctx, map[string]any{
			"operation": "write-tree",
			"basePath":  "tree",
			"entries": []any{
				map[string]any{"path": "nested/item.txt", "content": "tree-item"},
			},
		})
		require.NoError(t, err)
		assert.FileExists(t, filepath.Join(wsDir, "tree", "nested", "item.txt"))

		_, err = p.Execute(ctx, map[string]any{
			"operation": "state_save",
			"path":      "state/run.json",
			"data":      map[string]any{"version": 1},
		})
		require.NoError(t, err)

		_, err = p.Execute(ctx, map[string]any{"operation": "delete", "path": "out/generated.txt"})
		require.NoError(t, err)

		// 2. Host absolute paths outside workspace are rejected across operations.
		for _, op := range []string{"read", "exists", "write", "merge", "delete", "state_load", "state_save"} {
			inputs := map[string]any{
				"operation": op,
				"path":      outsideFile,
				"content":   "x",
				"data":      map[string]any{},
			}
			_, opErr := p.Execute(ctx, inputs)
			require.Errorf(t, opErr, "operation %s must reject outside absolute path", op)
			assert.Contains(t, opErr.Error(), "escapes the API server workspace sandbox")
		}

		// 3. Relative '..' traversal is rejected.
		_, err = p.Execute(ctx, map[string]any{"operation": "read", "path": "../outside.txt"})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "escapes the API server workspace sandbox")

		// 4. Symlink file escape and symlink directory escape (including write-tree) are rejected.
		_, err = p.Execute(ctx, map[string]any{"operation": "read", "path": "escape-file.txt"})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "escapes the API server workspace sandbox")

		_, err = p.Execute(ctx, map[string]any{
			"operation": "write",
			"path":      "escape-dir/pwned.txt",
			"content":   "nope",
		})
		require.Error(t, err)
		assert.NoFileExists(t, filepath.Join(outsideDir, "pwned.txt"))

		_, err = p.Execute(ctx, map[string]any{
			"operation": "write-tree",
			"basePath":  ".",
			"entries": []any{
				map[string]any{"path": "escape-dir/tree-pwned.txt", "content": "nope"},
			},
		})
		require.Error(t, err)
		assert.NoFileExists(t, filepath.Join(outsideDir, "tree-pwned.txt"))
	})

	t.Run("action mode separates read roots from outputDir write root and covers dry-run", func(t *testing.T) {
		t.Parallel()
		solDir := t.TempDir()
		outDir := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(solDir, "template.txt"), []byte("bundle-src"), 0o600))

		ctx := runmode.WithMode(context.Background(), runmode.API)
		ctx = provider.WithSolutionDirectory(ctx, solDir)
		ctx = provider.WithOutputDirectory(ctx, outDir)
		ctx = provider.WithWorkingDirectory(ctx, outDir)
		ctx = provider.WithExecutionMode(ctx, provider.CapabilityAction)

		// Action read with relativeTo: solution succeeds on solDir.
		readOut, err := p.Execute(ctx, map[string]any{
			"operation":  "read",
			"path":       "template.txt",
			"relativeTo": "solution",
		})
		require.NoError(t, err)
		assert.Equal(t, "bundle-src", readOut.Data.(map[string]any)["content"])

		// Action write with relativeTo: cwd writes to outDir, while attempting to
		// mutate solDir is rejected because writes are confined to outDir.
		_, err = p.Execute(ctx, map[string]any{
			"operation":  "write",
			"path":       "rendered.txt",
			"relativeTo": "cwd",
			"content":    "ok",
		})
		require.NoError(t, err)
		assert.FileExists(t, filepath.Join(outDir, "rendered.txt"))

		_, err = p.Execute(ctx, map[string]any{
			"operation":  "write",
			"path":       "overwrite.txt",
			"relativeTo": "solution",
			"content":    "blocked",
		})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "escapes the API server workspace sandbox")

		// Dry-run state and write-tree operations still enforce sandbox containment.
		dryCtx := provider.WithDryRun(ctx, true)
		_, err = p.Execute(dryCtx, map[string]any{
			"operation": "state_save",
			"path":      "../escape-state.json",
			"data":      map[string]any{},
		})
		require.Error(t, err)

		_, err = p.Execute(dryCtx, map[string]any{
			"operation": "write-tree",
			"basePath":  "../escape-tree",
			"entries":   []any{map[string]any{"path": "a.txt", "content": "x"}},
		})
		require.Error(t, err)
	})

	t.Run("API mode rejects dangling symlinks to nonexistent outside targets for write and write-tree", func(t *testing.T) {
		t.Parallel()

		wsDir := t.TempDir()
		outsideDir := t.TempDir()
		missingOutsideFile := filepath.Join(outsideDir, "created-via-dangling-link.txt")
		missingOutsideDir := filepath.Join(outsideDir, "created-via-dangling-dir")

		danglingLeaf := filepath.Join(wsDir, "dangling-leaf.txt")
		require.NoError(t, os.Symlink(missingOutsideFile, danglingLeaf))

		danglingSubdir := filepath.Join(wsDir, "dangling-dir")
		require.NoError(t, os.Symlink(missingOutsideDir, danglingSubdir))

		ctx := provider.WithSolutionDirectory(runmode.WithMode(context.Background(), runmode.API), wsDir)
		ctx = provider.WithWorkingDirectory(ctx, wsDir)

		_, err := p.Execute(ctx, map[string]any{
			"operation": "write",
			"path":      "dangling-leaf.txt",
			"content":   "escaped-write",
		})
		require.Error(t, err)
		assert.NoFileExists(t, missingOutsideFile)

		_, err = p.Execute(ctx, map[string]any{
			"operation": "write-tree",
			"basePath":  ".",
			"entries": []any{
				map[string]any{"path": "dangling-leaf.txt", "content": "escaped-tree-leaf"},
			},
		})
		require.Error(t, err)
		assert.NoFileExists(t, missingOutsideFile)

		_, err = p.Execute(ctx, map[string]any{
			"operation": "write-tree",
			"basePath":  ".",
			"entries": []any{
				map[string]any{"path": "dangling-dir/nested.txt", "content": "escaped-tree-dir"},
			},
		})
		require.Error(t, err)
		assert.NoDirExists(t, missingOutsideDir)
	})

	t.Run("root-confined reads and writes block symlink swaps after path preflight", func(t *testing.T) {
		t.Parallel()

		wsDir := t.TempDir()
		outsideDir := t.TempDir()
		outsideSecret := filepath.Join(outsideDir, "secret.txt")
		outsidePwned := filepath.Join(outsideDir, "pwned.txt")
		require.NoError(t, os.WriteFile(outsideSecret, []byte("outside-secret-data"), 0o600))

		subDir := filepath.Join(wsDir, "shared")
		require.NoError(t, os.MkdirAll(subDir, 0o700))
		inFile := filepath.Join(subDir, "data.txt")
		require.NoError(t, os.WriteFile(inFile, []byte("inside"), 0o600))

		ctx := provider.WithSolutionDirectory(runmode.WithMode(context.Background(), runmode.API), wsDir)
		ctx = provider.WithWorkingDirectory(ctx, wsDir)

		// Resolve path while shared/data.txt is a normal file inside wsDir, then
		// simulate a concurrent writer swapping shared -> outsideDir before I/O.
		absRead, err := resolveAPISandboxPath(ctx, "shared/secret.txt", "", "read")
		require.NoError(t, err)
		absWrite, err := resolveAPISandboxPath(ctx, "shared/pwned.txt", "", "write")
		require.NoError(t, err)

		root, relRead, err := openAPISandboxTarget(ctx, absRead, "read", false)
		require.NoError(t, err)
		require.NotNil(t, root)
		t.Cleanup(func() { _ = root.Close() })

		_, relWrite, err := openAPISandboxTarget(ctx, absWrite, "write", true)
		require.NoError(t, err)

		// Swap shared directory with an escaping symlink after preflight!
		require.NoError(t, os.RemoveAll(subDir))
		require.NoError(t, os.Symlink(outsideDir, subDir))

		_, readErr := root.ReadFile(relRead)
		require.Error(t, readErr, "os.Root must reject concurrent ancestor symlink swap on read")

		_, _, writeErr := writeEntryInRoot(
			root, relWrite, absWrite, "shared/pwned.txt", []byte("escaped"), 0o600, ConflictOverwrite, false, false,
		)
		require.Error(t, writeErr, "os.Root must reject concurrent ancestor symlink swap on write")
		assert.NoFileExists(t, outsidePwned)

		_, treeErr := openAPISandboxTreeRoot(ctx, filepath.Join(wsDir, "shared", "tree"), true)
		require.Error(t, treeErr, "openAPISandboxTreeRoot must reject symlinked ancestor relative to parentRoot")
		assert.NoDirExists(t, filepath.Join(outsideDir, "tree"))
	})

	t.Run("write-tree and exists allow workspace root '.' while file ops reject root directory", func(t *testing.T) {
		t.Parallel()
		wsDir := t.TempDir()
		p := NewFileProvider()
		ctx := provider.WithSolutionDirectory(runmode.WithMode(t.Context(), runmode.API), wsDir)

		outExists, err := p.Execute(ctx, map[string]any{
			"operation": "exists",
			"path":      ".",
		})
		require.NoError(t, err)
		assert.Equal(t, true, outExists.Data.(map[string]any)["exists"])

		dryCtx := provider.WithDryRun(ctx, true)
		_, err = p.Execute(dryCtx, map[string]any{
			"operation": "write-tree",
			"basePath":  ".",
			"entries": []any{
				map[string]any{"path": "sub/item.txt", "content": "preview"},
			},
		})
		require.NoError(t, err)
		assert.NoFileExists(t, filepath.Join(wsDir, "sub", "item.txt"))

		_, err = p.Execute(ctx, map[string]any{
			"operation": "write-tree",
			"basePath":  ".",
			"entries": []any{
				map[string]any{"path": "sub/item.txt", "content": "written"},
			},
		})
		require.NoError(t, err)
		content, readErr := os.ReadFile(filepath.Join(wsDir, "sub", "item.txt"))
		require.NoError(t, readErr)
		assert.Equal(t, "written", string(content))

		_, writeRootErr := p.Execute(ctx, map[string]any{
			"operation": "write",
			"path":      ".",
			"content":   "bad",
		})
		require.Error(t, writeRootErr)
	})
}

func BenchmarkFileProvider_Execute_APISandbox(b *testing.B) {
	wsDir := b.TempDir()
	target := filepath.Join(wsDir, "sample.txt")
	require.NoError(b, os.WriteFile(target, []byte("hello"), 0o600))

	p := NewFileProvider()
	ctx := provider.WithSolutionDirectory(runmode.WithMode(context.Background(), runmode.API), wsDir)
	input := map[string]any{"operation": "exists", "path": "sample.txt"}

	for b.Loop() {
		_, err := p.Execute(ctx, input)
		if err != nil {
			b.Fatal(err)
		}
	}
}
