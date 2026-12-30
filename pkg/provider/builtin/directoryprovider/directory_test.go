// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package directoryprovider

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/runmode"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDescriptor(t *testing.T) {
	desc := New().Descriptor()
	require.NotNil(t, desc)
	require.NoError(t, provider.ValidateDescriptor(desc))

	assert.Equal(t, "directory", desc.Name)
	assert.Equal(t, "Directory Provider", desc.DisplayName)
	assert.Equal(t, "v1", desc.APIVersion)
	assert.Equal(t, "filesystem", desc.Category)
	assert.Contains(t, desc.Capabilities, provider.CapabilityFrom)
	assert.Contains(t, desc.Capabilities, provider.CapabilityAction)
	assert.Equal(t, []string{"mkdir", "rmdir", "copy", "move"}, desc.WriteOperations)
	assert.Equal(t, []any{"auto", "solution", "cwd"}, desc.Schema.Properties["relativeTo"].Enum)
	assert.NotNil(t, desc.OutputSchemas[provider.CapabilityFrom])
	assert.NotNil(t, desc.OutputSchemas[provider.CapabilityAction])
	assert.NotNil(t, desc.WhatIf)
}

func TestExecute_InvalidInput(t *testing.T) {
	p := New()
	ctx := context.Background()

	_, err := p.Execute(ctx, "bad")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "expected map[string]any")

	_, err = p.Execute(ctx, map[string]any{"path": "."})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "operation is required")

	_, err = p.Execute(ctx, map[string]any{"operation": "list"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "path is required")

	_, err = p.Execute(ctx, map[string]any{"operation": "invalid", "path": "."})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "unsupported operation")
}

func TestList_Operations(t *testing.T) {
	p := New()
	dir := t.TempDir()

	require.NoError(t, os.MkdirAll(filepath.Join(dir, "sub", "deep"), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(dir, ".hidden"), []byte("h"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "main.go"), []byte("package main"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "sub", "test_mod.py"), []byte("pass"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "sub", "deep", "img.png"), []byte{0x89, 0x00, 0x01}, 0o600))

	out, err := p.Execute(context.Background(), map[string]any{
		"operation":      "list",
		"path":           dir,
		"recursive":      true,
		"excludeHidden":  true,
		"includeContent": true,
		"checksum":       "sha256",
	})
	require.NoError(t, err)
	data := out.Data.(map[string]any)
	assert.Equal(t, 5, data["totalCount"])
	assert.Equal(t, 2, data["dirCount"])
	assert.Equal(t, 3, data["fileCount"])

	entries := data["entries"].([]map[string]any)
	byName := make(map[string]map[string]any, len(entries))
	for _, e := range entries {
		byName[e["name"].(string)] = e
	}
	assert.NotContains(t, byName, ".hidden")
	assert.Equal(t, "text", byName["main.go"]["contentEncoding"])
	assert.Equal(t, "sha256", byName["main.go"]["checksumAlgorithm"])
	assert.NotEmpty(t, byName["main.go"]["checksum"])
	assert.Equal(t, "base64", byName["img.png"]["contentEncoding"])
	decoded, err := base64.StdEncoding.DecodeString(byName["img.png"]["content"].(string))
	require.NoError(t, err)
	assert.Equal(t, []byte{0x89, 0x00, 0x01}, decoded)

	// filesOnly + filterGlob + maxDepth.
	globOut, err := p.Execute(context.Background(), map[string]any{
		"operation":  "list",
		"path":       dir,
		"recursive":  true,
		"filesOnly":  true,
		"filterGlob": "*.go",
	})
	require.NoError(t, err)
	assert.Equal(t, 1, globOut.Data.(map[string]any)["fileCount"])

	regexOut, err := p.Execute(context.Background(), map[string]any{
		"operation":   "list",
		"path":        dir,
		"recursive":   true,
		"filterRegex": `^test_.*\.py$`,
	})
	require.NoError(t, err)
	assert.Equal(t, 1, regexOut.Data.(map[string]any)["fileCount"])

	maxSizeOut, err := p.Execute(context.Background(), map[string]any{
		"operation":      "list",
		"path":           dir,
		"includeContent": true,
		"maxFileSize":    1,
	})
	require.NoError(t, err)
	assert.NotEmpty(t, maxSizeOut.Warnings)
}

func TestList_SymlinksAndErrors(t *testing.T) {
	p := New()
	dir := t.TempDir()

	target := filepath.Join(dir, "real.txt")
	require.NoError(t, os.WriteFile(target, []byte("real"), 0o600))
	require.NoError(t, os.Symlink(target, filepath.Join(dir, "link.txt")))

	out, err := p.Execute(context.Background(), map[string]any{
		"operation": "list",
		"path":      dir,
	})
	require.NoError(t, err)
	assert.Equal(t, 1, out.Data.(map[string]any)["fileCount"])

	_, err = p.Execute(context.Background(), map[string]any{
		"operation":   "list",
		"path":        dir,
		"filterGlob":  "*.go",
		"filterRegex": ".*",
	})
	require.Error(t, err)

	_, err = p.Execute(context.Background(), map[string]any{
		"operation":   "list",
		"path":        dir,
		"filterRegex": "[invalid",
	})
	require.Error(t, err)

	_, err = p.Execute(context.Background(), map[string]any{
		"operation": "list",
		"path":      dir,
		"maxDepth":  0,
	})
	require.Error(t, err)

	_, err = p.Execute(context.Background(), map[string]any{
		"operation": "list",
		"path":      dir,
		"checksum":  "md5",
	})
	require.Error(t, err)

	_, err = p.Execute(context.Background(), map[string]any{
		"operation": "list",
		"path":      filepath.Join(dir, "missing"),
	})
	require.Error(t, err)

	_, err = p.Execute(context.Background(), map[string]any{
		"operation": "list",
		"path":      target,
	})
	require.Error(t, err)
}

func TestMkdirRmdirCopyMove(t *testing.T) {
	p := New()
	dir := t.TempDir()

	nested := filepath.Join(dir, "a", "b")
	_, err := p.Execute(context.Background(), map[string]any{
		"operation": "mkdir",
		"path":      nested,
	})
	require.Error(t, err)

	_, err = p.Execute(context.Background(), map[string]any{
		"operation":  "mkdir",
		"path":       nested,
		"createDirs": true,
	})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(nested, "data.txt"), []byte("hello"), 0o600))

	// Copy skipping symlinks.
	require.NoError(t, os.Symlink(filepath.Join(nested, "data.txt"), filepath.Join(nested, "link.txt")))
	copied := filepath.Join(dir, "copied")
	copyOut, err := p.Execute(context.Background(), map[string]any{
		"operation":   "copy",
		"path":        filepath.Join(dir, "a"),
		"destination": copied,
	})
	require.NoError(t, err)
	assert.Equal(t, copied, copyOut.Data.(map[string]any)["destination"])
	_, lerr := os.Lstat(filepath.Join(copied, "b", "link.txt"))
	assert.True(t, os.IsNotExist(lerr))

	// Move copied directory.
	moved := filepath.Join(dir, "moved")
	moveOut, err := p.Execute(context.Background(), map[string]any{
		"operation":   "move",
		"path":        copied,
		"destination": moved,
	})
	require.NoError(t, err)
	assert.Equal(t, moved, moveOut.Data.(map[string]any)["destination"])
	_, err = os.Stat(copied)
	assert.True(t, os.IsNotExist(err))

	// rmdir without force fails when non-empty; with force succeeds.
	_, err = p.Execute(context.Background(), map[string]any{
		"operation": "rmdir",
		"path":      moved,
	})
	require.Error(t, err)

	_, err = p.Execute(context.Background(), map[string]any{
		"operation": "rmdir",
		"path":      moved,
		"force":     true,
	})
	require.NoError(t, err)
	_, err = os.Stat(moved)
	assert.True(t, os.IsNotExist(err))
}

func TestDryRun(t *testing.T) {
	p := New()
	dir := t.TempDir()
	ctx := provider.WithDryRun(context.Background(), true)

	newDir := filepath.Join(dir, "newdir")
	out, err := p.Execute(ctx, map[string]any{
		"operation":  "mkdir",
		"path":       newDir,
		"createDirs": true,
	})
	require.NoError(t, err)
	assert.True(t, out.Data.(map[string]any)["_dryRun"].(bool))
	_, err = os.Stat(newDir)
	assert.True(t, os.IsNotExist(err))

	out, err = p.Execute(ctx, map[string]any{
		"operation": "rmdir",
		"path":      dir,
		"force":     true,
	})
	require.NoError(t, err)
	assert.True(t, out.Data.(map[string]any)["_dryRun"].(bool))

	out, err = p.Execute(ctx, map[string]any{
		"operation":   "copy",
		"path":        dir,
		"destination": filepath.Join(dir, "dst"),
	})
	require.NoError(t, err)
	assert.True(t, out.Data.(map[string]any)["_dryRun"].(bool))

	out, err = p.Execute(ctx, map[string]any{
		"operation":   "move",
		"path":        dir,
		"destination": filepath.Join(dir, "movedst"),
	})
	require.NoError(t, err)
	assert.True(t, out.Data.(map[string]any)["_dryRun"].(bool))

	// Traversal rejection during dry-run.
	actCtx := provider.WithExecutionMode(ctx, provider.CapabilityAction)
	actCtx = provider.WithOutputDirectory(actCtx, dir)
	_, err = p.Execute(actCtx, map[string]any{
		"operation":   "copy",
		"path":        dir,
		"destination": "../../../etc/escape",
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "resolving copy destination")
}

func TestRelativeTo_And_APISandbox(t *testing.T) {
	solDir := t.TempDir()
	outDir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(solDir, "in-sol.txt"), []byte("sol"), 0o600))

	ctx := provider.WithSolutionDirectory(context.Background(), solDir)
	ctx = provider.WithExecutionMode(ctx, provider.CapabilityAction)
	ctx = provider.WithOutputDirectory(ctx, outDir)

	resolved, err := resolvePathRel(ctx, "sub", "auto", "mkdir", false)
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(outDir, "sub"), resolved)

	_, err = resolvePathRel(ctx, "../../../escape", "solution", "mkdir", false)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "resolves outside output directory")

	_, err = resolvePathRel(ctx, ".", "unknown-anchor", "list", true)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "unsupported relativeTo")

	// API sandbox rejects host escape and root rmdir.
	apiCtx := runmode.WithMode(provider.WithSolutionDirectory(context.Background(), solDir), runmode.API)
	p := New()
	_, err = p.Execute(apiCtx, map[string]any{
		"operation": "list",
		"path":      "../outside",
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "API server workspace sandbox")

	_, err = p.Execute(apiCtx, map[string]any{
		"operation": "rmdir",
		"path":      solDir,
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "cannot remove workspace root")

	// Symlinked root path (real path) must still be blocked by forbidRoot.
	realSolDir, err := filepath.EvalSymlinks(solDir)
	require.NoError(t, err)
	_, err = p.Execute(apiCtx, map[string]any{
		"operation": "rmdir",
		"path":      realSolDir,
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "cannot remove workspace root")

	// Dangling symlink inside staged workspace pointing outside must be rejected.
	dangling := filepath.Join(solDir, "escape")
	require.NoError(t, os.Symlink(filepath.Join(t.TempDir(), "nonexistent"), dangling))
	_, err = p.Execute(apiCtx, map[string]any{
		"operation": "mkdir",
		"path":      filepath.Join(dangling, "child"),
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "API server workspace sandbox")

	// API copy reads from solDir while writing into outDir when action OutputDirectory is active.
	apiActCtx := provider.WithExecutionMode(apiCtx, provider.CapabilityAction)
	apiActCtx = provider.WithOutputDirectory(apiActCtx, outDir)
	require.NoError(t, os.MkdirAll(filepath.Join(solDir, "src"), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(solDir, "src", "file.txt"), []byte("sol-copy"), 0o600))
	copyRes, err := p.Execute(apiActCtx, map[string]any{
		"operation":   "copy",
		"path":        "src",
		"destination": "dst",
		"relativeTo":  "solution",
	})
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(outDir, "dst"), copyRes.Data.(map[string]any)["destination"])

	// Non-API read-only list with relativeTo: solution succeeds under active outDir;
	// relativeTo: cwd honors WorkingDirectoryFromContext and blocks traversal.
	listOut, err := p.Execute(ctx, map[string]any{
		"operation":  "list",
		"path":       "src",
		"relativeTo": "solution",
	})
	require.NoError(t, err)
	assert.Equal(t, 1, listOut.Data.(map[string]any)["fileCount"])

	cwdDir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(cwdDir, "cwd.txt"), []byte("c"), 0o600))
	cwdCtx := provider.WithWorkingDirectory(context.Background(), cwdDir)
	cwdList, err := p.Execute(cwdCtx, map[string]any{
		"operation":  "list",
		"path":       ".",
		"relativeTo": "cwd",
	})
	require.NoError(t, err)
	assert.Equal(t, 1, cwdList.Data.(map[string]any)["fileCount"])

	_, err = p.Execute(cwdCtx, map[string]any{
		"operation":  "list",
		"path":       "../outside",
		"relativeTo": "cwd",
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "outside working directory")
}

func TestSafety_ZeroByteSelfCopyReadOnlyCancelAndSymlinkDst(t *testing.T) {
	p := New()
	dir := t.TempDir()

	// Zero-byte file still populates content, contentEncoding, and checksum.
	emptyFile := filepath.Join(dir, "empty.txt")
	require.NoError(t, os.WriteFile(emptyFile, nil, 0o600))
	listOut, err := p.Execute(context.Background(), map[string]any{
		"operation":      "list",
		"path":           dir,
		"includeContent": true,
		"checksum":       "sha256",
	})
	require.NoError(t, err)
	entries := listOut.Data.(map[string]any)["entries"].([]map[string]any)
	require.Len(t, entries, 1)
	assert.Equal(t, "", entries[0]["content"])
	assert.Equal(t, "text", entries[0]["contentEncoding"])
	assert.Equal(t, "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855", entries[0]["checksum"])
	assert.Equal(t, "sha256", entries[0]["checksumAlgorithm"])

	// Self-copy and descendant-copy are rejected cleanly instead of recursing infinitely.
	srcDir := filepath.Join(dir, "src")
	require.NoError(t, os.MkdirAll(srcDir, 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(srcDir, "a.txt"), []byte("a"), 0o600))
	_, err = p.Execute(context.Background(), map[string]any{
		"operation":   "copy",
		"path":        srcDir,
		"destination": srcDir,
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "same as or inside source")

	_, err = p.Execute(context.Background(), map[string]any{
		"operation":   "copy",
		"path":        srcDir,
		"destination": filepath.Join(srcDir, "nested"),
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "same as or inside source")

	// Read-only source directory (0500) copies children cleanly and restores permissions.
	roSrc := filepath.Join(dir, "ro-src")
	require.NoError(t, os.MkdirAll(roSrc, 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(roSrc, "item.txt"), []byte("ok"), 0o600))
	require.NoError(t, os.Chmod(roSrc, 0o500))
	t.Cleanup(func() {
		_ = os.Chmod(roSrc, 0o300)
		_ = os.Remove(filepath.Join(roSrc, "item.txt"))
		_ = os.Remove(roSrc)
	})

	roDst := filepath.Join(dir, "ro-dst")
	_, err = p.Execute(context.Background(), map[string]any{
		"operation":   "copy",
		"path":        roSrc,
		"destination": roDst,
	})
	require.NoError(t, err)
	t.Cleanup(func() {
		_ = os.Chmod(roDst, 0o300)
		_ = os.Remove(filepath.Join(roDst, "item.txt"))
		_ = os.Remove(roDst)
	})
	gotBytes, err := os.ReadFile(filepath.Join(roDst, "item.txt"))
	require.NoError(t, err)
	assert.Equal(t, "ok", string(gotBytes))

	// Existing symlink destination is rejected by copyFile.
	victim := filepath.Join(dir, "victim.txt")
	require.NoError(t, os.WriteFile(victim, []byte("untouched"), 0o600))
	dstSymlink := filepath.Join(dir, "dst-link.txt")
	require.NoError(t, os.Symlink(victim, dstSymlink))
	err = copyFile(context.Background(), emptyFile, dstSymlink)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "destination is a symlink")
	victimBytes, err := os.ReadFile(victim)
	require.NoError(t, err)
	assert.Equal(t, "untouched", string(victimBytes))

	// Cancelled context aborts list and copy.
	cancelledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = p.Execute(cancelledCtx, map[string]any{
		"operation": "list",
		"path":      dir,
	})
	require.ErrorIs(t, err, context.Canceled)
	_, err = p.Execute(cancelledCtx, map[string]any{
		"operation":   "copy",
		"path":        srcDir,
		"destination": filepath.Join(dir, "never-created"),
	})
	require.ErrorIs(t, err, context.Canceled)
}

func TestHelpers_CopyFileAndConversions(t *testing.T) {
	dir := t.TempDir()
	realFile := filepath.Join(dir, "real.txt")
	require.NoError(t, os.WriteFile(realFile, []byte("x"), 0o600))
	linkFile := filepath.Join(dir, "link.txt")
	require.NoError(t, os.Symlink(realFile, linkFile))

	err := copyFile(context.Background(), linkFile, filepath.Join(dir, "out.txt"))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "not a regular file")

	assert.True(t, matchesFilter("a.go", &listOptions{filterGlob: "*.go"}))
	assert.False(t, matchesFilter("a.txt", &listOptions{filterRegex: regexp.MustCompile(`\.go$`)}))

	iv, err := toInt(json.Number("12"))
	require.NoError(t, err)
	assert.Equal(t, 12, iv)

	i64, err := toInt64(json.Number("24"))
	require.NoError(t, err)
	assert.Equal(t, int64(24), i64)

	whatIf := New().Descriptor().WhatIf
	msg, err := whatIf(context.Background(), map[string]any{"operation": "move", "path": "a", "destination": "b"})
	require.NoError(t, err)
	assert.Contains(t, msg, "Would move directory")
}

func TestSafety_CopyRejectsDestinationSubdirSymlink(t *testing.T) {
	dir := t.TempDir()
	outside := t.TempDir()

	srcDir := filepath.Join(dir, "src")
	require.NoError(t, os.MkdirAll(filepath.Join(srcDir, "nested"), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(srcDir, "nested", "item.txt"), []byte("payload"), 0o600))

	dstDir := filepath.Join(dir, "dst")
	require.NoError(t, os.MkdirAll(dstDir, 0o750))
	require.NoError(t, os.Symlink(outside, filepath.Join(dstDir, "nested")))

	p := New()
	_, err := p.Execute(context.Background(), map[string]any{
		"operation":   "copy",
		"path":        srcDir,
		"destination": dstDir,
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "symlink")
	_, statErr := os.Stat(filepath.Join(outside, "item.txt"))
	assert.True(t, os.IsNotExist(statErr), "copy must not write through destination subdir symlink")
}

func TestSafety_MoveCrossDeviceSymlinkGuard(t *testing.T) {
	dir := t.TempDir()

	srcWithLink := filepath.Join(dir, "src-with-link")
	require.NoError(t, os.MkdirAll(filepath.Join(srcWithLink, "sub"), 0o750))
	target := filepath.Join(dir, "target.txt")
	require.NoError(t, os.WriteFile(target, []byte("keep"), 0o600))
	linkPath := filepath.Join(srcWithLink, "sub", "link.txt")
	require.NoError(t, os.Symlink(target, linkPath))

	dstRejected := filepath.Join(dir, "dst-rejected")
	err := moveDirCrossDevice(context.Background(), srcWithLink, dstRejected)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "symlink")
	_, lstatErr := os.Lstat(linkPath)
	assert.NoError(t, lstatErr, "source symlink must remain intact when cross-device move rejects it")
	_, dstStatErr := os.Stat(dstRejected)
	assert.True(t, os.IsNotExist(dstStatErr), "destination must not be created when pre-check rejects symlink")

	srcClean := filepath.Join(dir, "src-clean")
	require.NoError(t, os.MkdirAll(filepath.Join(srcClean, "nested"), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(srcClean, "nested", "a.txt"), []byte("ok"), 0o600))
	dstClean := filepath.Join(dir, "dst-clean")
	require.NoError(t, moveDirCrossDevice(context.Background(), srcClean, dstClean))
	got, err := os.ReadFile(filepath.Join(dstClean, "nested", "a.txt"))
	require.NoError(t, err)
	assert.Equal(t, "ok", string(got))
	_, srcGone := os.Stat(srcClean)
	assert.True(t, os.IsNotExist(srcGone))
}

func TestSafety_CopyRejectsHardLinkToSource(t *testing.T) {
	dir := t.TempDir()
	srcDir := filepath.Join(dir, "src")
	dstDir := filepath.Join(dir, "dst")
	require.NoError(t, os.MkdirAll(srcDir, 0o750))
	require.NoError(t, os.MkdirAll(dstDir, 0o750))

	srcFile := filepath.Join(srcDir, "shared.txt")
	dstFile := filepath.Join(dstDir, "shared.txt")
	require.NoError(t, os.WriteFile(srcFile, []byte("keep-intact"), 0o600))
	require.NoError(t, os.Link(srcFile, dstFile))

	_, err := New().Execute(context.Background(), map[string]any{
		"operation":   "copy",
		"path":        srcDir,
		"destination": dstDir,
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "same file as source")

	got, readErr := os.ReadFile(srcFile)
	require.NoError(t, readErr)
	assert.Equal(t, "keep-intact", string(got), "source must not be truncated when destination hard-links to source")
}

func TestSafety_CopyPinsDestinationInAPISandbox(t *testing.T) {
	solDir := t.TempDir()
	outDir := t.TempDir()
	outside := t.TempDir()

	require.NoError(t, os.MkdirAll(filepath.Join(solDir, "src"), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(solDir, "src", "item.txt"), []byte("sandboxed"), 0o600))

	ctx := runmode.WithMode(provider.WithSolutionDirectory(context.Background(), solDir), runmode.API)
	ctx = provider.WithExecutionMode(ctx, provider.CapabilityAction)
	ctx = provider.WithOutputDirectory(ctx, outDir)

	out, err := New().Execute(ctx, map[string]any{
		"operation":   "copy",
		"path":        "src",
		"destination": "nested/copied",
		"relativeTo":  "solution",
	})
	require.NoError(t, err)
	assert.True(t, out.Data.(map[string]any)["success"].(bool))
	got, err := os.ReadFile(filepath.Join(outDir, "nested", "copied", "item.txt"))
	require.NoError(t, err)
	assert.Equal(t, "sandboxed", string(got))

	// Escaping symlink directly under pinned outDir is rejected by pinRoot.OpenRoot.
	require.NoError(t, os.Symlink(outside, filepath.Join(outDir, "escape-link")))
	_, err = New().Execute(ctx, map[string]any{
		"operation":   "copy",
		"path":        "src",
		"destination": "escape-link/sub",
		"relativeTo":  "solution",
	})
	require.Error(t, err)
	_, outsideErr := os.Stat(filepath.Join(outside, "sub", "item.txt"))
	assert.True(t, os.IsNotExist(outsideErr))

	// Pinned source copy, list, mkdir, rmdir, and move all stay confined inside API sandbox roots.
	_, err = New().Execute(ctx, map[string]any{
		"operation":  "mkdir",
		"path":       "created/sub",
		"createDirs": true,
	})
	require.NoError(t, err)

	_, err = New().Execute(ctx, map[string]any{
		"operation":   "move",
		"path":        "nested/copied",
		"destination": "created/moved",
	})
	require.NoError(t, err)
	movedData, err := os.ReadFile(filepath.Join(outDir, "created", "moved", "item.txt"))
	require.NoError(t, err)
	assert.Equal(t, "sandboxed", string(movedData))

	listOut, err := New().Execute(ctx, map[string]any{
		"operation":      "list",
		"path":           "src",
		"relativeTo":     "solution",
		"includeContent": true,
	})
	require.NoError(t, err)
	assert.Equal(t, 1, listOut.Data.(map[string]any)["fileCount"])

	_, err = New().Execute(ctx, map[string]any{
		"operation": "rmdir",
		"path":      "created/moved",
		"force":     true,
	})
	require.NoError(t, err)
	_, movedErr := os.Stat(filepath.Join(outDir, "created", "moved"))
	assert.True(t, os.IsNotExist(movedErr))

	// Symlink escape under outDir for mkdir/move/rmdir must be rejected.
	_, err = New().Execute(ctx, map[string]any{
		"operation":  "mkdir",
		"path":       "escape-link/created",
		"createDirs": true,
	})
	require.Error(t, err)
	_, outCreatedErr := os.Stat(filepath.Join(outside, "created"))
	assert.True(t, os.IsNotExist(outCreatedErr))
}

func TestReadFileWithChecksumInRoot_MaxFileSizeLimit(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "growing.log"), []byte("12345"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "exact.log"), []byte("1234"), 0o600))

	root, err := os.OpenRoot(dir)
	require.NoError(t, err)
	defer func() { _ = root.Close() }()

	content, encoding, _, err := readFileWithChecksumInRoot(context.Background(), root, "exact.log", "exact.log", "", 4)
	require.NoError(t, err)
	assert.Equal(t, "1234", content)
	assert.Equal(t, "text", encoding)

	bigContent, bigEnc, bigCS, err := readFileWithChecksumInRoot(context.Background(), root, "growing.log", "growing.log", "", 4)
	require.ErrorIs(t, err, errFileExceedsMaxSize)
	assert.Empty(t, bigContent)
	assert.Empty(t, bigEnc)
	assert.Empty(t, bigCS)
}
