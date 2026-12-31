// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package gitprovider

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/runmode"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func runGitTestCmd(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=Test User",
		"GIT_AUTHOR_EMAIL=test@example.com",
		"GIT_COMMITTER_NAME=Test User",
		"GIT_COMMITTER_EMAIL=test@example.com",
	)
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "git %v failed: %s", args, string(out))
}

func TestValidateGitRef(t *testing.T) {
	tests := []struct {
		name    string
		ref     string
		wantErr string
	}{
		{name: "simple branch", ref: "main"},
		{name: "slash branch", ref: "feat/add-git"},
		{name: "relative ancestor", ref: "HEAD~1"},
		{name: "tree path expression", ref: "HEAD:subdir/file.go"},
		{name: "empty rejected", ref: "", wantErr: "must not be empty"},
		{name: "leading dash rejected", ref: "--upload-pack=evil", wantErr: "must not start with '-'"},
		{name: "leading caret rejected", ref: "^main", wantErr: "range operator"},
		{name: "two-dot range rejected", ref: "main..HEAD", wantErr: "range operator"},
		{name: "three-dot range rejected", ref: "main...HEAD", wantErr: "range operator"},
		{name: "caret-bang rejected", ref: "main^!", wantErr: "range operator"},
		{name: "caret-at rejected", ref: "main^@", wantErr: "range operator"},
		{name: "caret-dash rejected", ref: "main^-", wantErr: "range operator"},
		{name: "whitespace rejected", ref: "main feat", wantErr: "whitespace"},
		{name: "control byte rejected", ref: "main\x00", wantErr: "whitespace or control"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := validateGitRef("base", tt.ref)
			if tt.wantErr == "" {
				assert.NoError(t, err)
			} else {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tt.wantErr)
			}
		})
	}
}

func TestParseNumstatZ(t *testing.T) {
	t.Run("handles empty, regular, binary, and renamed paths", func(t *testing.T) {
		entries, formatted, add, del, err := parseNumstatZ(nil)
		require.NoError(t, err)
		assert.Empty(t, entries)
		assert.Empty(t, formatted)
		assert.Equal(t, 0, add)
		assert.Equal(t, 0, del)

		raw := []byte("10\t2\ta.go\x00-\t-\timg.png\x003\t1\t\x00old/name.go\x00new/name.go\x00")
		entries, formatted, add, del, err = parseNumstatZ(raw)
		require.NoError(t, err)
		require.Len(t, entries, 3)
		assert.Equal(t, diffFileEntry{Path: "a.go", Additions: 10, Deletions: 2}, entries[0])
		assert.Equal(t, diffFileEntry{Path: "img.png", Binary: true}, entries[1])
		assert.Equal(t, diffFileEntry{Path: "new/name.go", OldPath: "old/name.go", Additions: 3, Deletions: 1}, entries[2])
		assert.Equal(t, 13, add)
		assert.Equal(t, 3, del)
		assert.Contains(t, formatted, "10\t2\ta.go")
		assert.Contains(t, formatted, "old/name.go => new/name.go")
	})

	t.Run("rejects malformed line", func(t *testing.T) {
		_, _, _, _, err := parseNumstatZ([]byte("malformed\x00"))
		require.Error(t, err)
	})
}

func TestParseMergeTreeZ(t *testing.T) {
	t.Run("clean output", func(t *testing.T) {
		oid := strings.Repeat("a", 40)
		gotOID, conflicts, info, err := parseMergeTreeZ([]byte(oid+"\x00"), true)
		require.NoError(t, err)
		assert.Equal(t, oid, gotOID)
		assert.Empty(t, conflicts)
		assert.Equal(t, oid, info)
	})

	t.Run("conflicted output with messages", func(t *testing.T) {
		oid := strings.Repeat("b", 40)
		raw := []byte(oid + "\x00" +
			"100644 " + strings.Repeat("c", 40) + " 1\tconflict.txt\x00" +
			"100644 " + strings.Repeat("d", 40) + " 2\tconflict.txt\x00" +
			"\x00" +
			"1\tconflict.txt\x00" +
			"CONFLICT (content)\x00" +
			"Auto-merging conflict.txt\x00")
		gotOID, conflicts, info, err := parseMergeTreeZ(raw, false)
		require.NoError(t, err)
		assert.Empty(t, gotOID)
		assert.Equal(t, []string{"conflict.txt"}, conflicts)
		assert.Contains(t, info, "CONFLICT (content)")
		assert.Contains(t, info, "Auto-merging conflict.txt")
	})
}

func TestCheckMinimumGitVersion(t *testing.T) {
	assert.NoError(t, checkMinimumGitVersion("git version 2.38.0"))
	assert.NoError(t, checkMinimumGitVersion("git version 2.45.1 (Apple Git-152)"))
	assert.Error(t, checkMinimumGitVersion("git version 2.37.9"))
	assert.NoError(t, checkMinimumGitVersion("git version invalid"))
}

func TestExecute_DiffOperations(t *testing.T) {
	repoDir := t.TempDir()
	initTestRepo(t, repoDir)
	p := New()

	// Create branch changes relative to main.
	runGitTestCmd(t, repoDir, "checkout", "-b", "feat/diff")
	require.NoError(t, os.WriteFile(filepath.Join(repoDir, "README.md"), []byte("# Test\nline 2\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(repoDir, "added.txt"), []byte("one\ntwo\n"), 0o600))
	runGitTestCmd(t, repoDir, "add", "README.md", "added.txt")
	runGitTestCmd(t, repoDir, "commit", "-m", "feat commit")

	// 1. Committed two-dot and three-dot diff
	diffOut, err := p.Execute(t.Context(), map[string]any{
		"operation": "diff",
		"path":      repoDir,
		"base":      "main",
		"head":      "feat/diff",
	})
	require.NoError(t, err)
	data := diffOut.Data.(map[string]any)
	assert.Equal(t, true, data["success"])
	assert.Equal(t, 2, data["changedFiles"])
	assert.Equal(t, 3, data["totalAdditions"])
	assert.Equal(t, 0, data["totalDeletions"])

	// 2. Working tree (staged + tracked unstaged) diff against HEAD
	require.NoError(t, os.WriteFile(filepath.Join(repoDir, "README.md"), []byte("# Test\nline 2\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(repoDir, "staged.txt"), []byte("a\nb\n"), 0o600))
	runGitTestCmd(t, repoDir, "add", "staged.txt")
	require.NoError(t, os.WriteFile(filepath.Join(repoDir, "added.txt"), []byte("one\ntwo\nthree\n"), 0o600))
	wtOut, err := p.Execute(t.Context(), map[string]any{
		"operation": "diff",
		"path":      repoDir,
	})
	require.NoError(t, err)
	wtData := wtOut.Data.(map[string]any)
	assert.Equal(t, 2, wtData["changedFiles"])
	assert.Equal(t, 3, wtData["totalAdditions"])

	// 3. Respects WorkingDirectoryFromContext when path omitted
	wtCtx := provider.WithWorkingDirectory(t.Context(), repoDir)
	ctxOut, err := p.Execute(wtCtx, map[string]any{
		"operation": "diff",
		"base":      "main",
		"head":      "feat/diff",
	})
	require.NoError(t, err)
	assert.Equal(t, 2, ctxOut.Data.(map[string]any)["changedFiles"])

	// 4. Unborn HEAD working tree diff
	unbornDir := t.TempDir()
	runGitTestCmd(t, unbornDir, "init", "-b", "main")
	require.NoError(t, os.WriteFile(filepath.Join(unbornDir, "staged.txt"), []byte("line1\n"), 0o600))
	runGitTestCmd(t, unbornDir, "add", "staged.txt")
	unbornOut, err := p.Execute(t.Context(), map[string]any{
		"operation": "diff",
		"path":      unbornDir,
	})
	require.NoError(t, err)
	assert.Equal(t, 1, unbornOut.Data.(map[string]any)["changedFiles"])
}

func TestExecute_MergeCheckOperations(t *testing.T) {
	if err := verifyGitVersionForMergeCheck(t.Context(), DefaultGitOps{}); err != nil {
		t.Skipf("git version does not support merge-tree --write-tree: %v", err)
	}

	repoDir := t.TempDir()
	initTestRepo(t, repoDir)
	p := New()

	// Clean merge branch
	runGitTestCmd(t, repoDir, "checkout", "-b", "clean-branch")
	require.NoError(t, os.WriteFile(filepath.Join(repoDir, "new.txt"), []byte("clean\n"), 0o600))
	runGitTestCmd(t, repoDir, "add", "new.txt")
	runGitTestCmd(t, repoDir, "commit", "-m", "clean change")

	cleanOut, err := p.Execute(t.Context(), map[string]any{
		"operation": "merge-check",
		"path":      repoDir,
		"base":      "main",
		"head":      "clean-branch",
	})
	require.NoError(t, err)
	cleanData := cleanOut.Data.(map[string]any)
	assert.Equal(t, true, cleanData["success"])
	assert.Equal(t, true, cleanData["clean"])
	assert.NotEmpty(t, cleanData["treeOid"])

	// Conflicting branches
	runGitTestCmd(t, repoDir, "checkout", "main")
	require.NoError(t, os.WriteFile(filepath.Join(repoDir, "README.md"), []byte("main side\n"), 0o600))
	runGitTestCmd(t, repoDir, "add", "README.md")
	runGitTestCmd(t, repoDir, "commit", "-m", "main edit")

	runGitTestCmd(t, repoDir, "checkout", "-b", "conflict-branch", "HEAD~1")
	require.NoError(t, os.WriteFile(filepath.Join(repoDir, "README.md"), []byte("branch side\n"), 0o600))
	runGitTestCmd(t, repoDir, "add", "README.md")
	runGitTestCmd(t, repoDir, "commit", "-m", "branch edit")

	conflictOut, err := p.Execute(t.Context(), map[string]any{
		"operation": "merge-check",
		"path":      repoDir,
		"base":      "main",
		"head":      "conflict-branch",
	})
	require.NoError(t, err)
	conflictData := conflictOut.Data.(map[string]any)
	assert.Equal(t, true, conflictData["success"])
	assert.Equal(t, false, conflictData["clean"])
	assert.Equal(t, []string{"README.md"}, conflictData["conflictedFiles"])

	// Reftable backend clean check (if supported by git binary)
	reftableDir := t.TempDir()
	cmd := exec.CommandContext(t.Context(), "git", "init", "--ref-format=reftable", "-b", "main")
	cmd.Dir = reftableDir
	if initOut, initErr := cmd.CombinedOutput(); initErr == nil {
		runGitTestCmd(t, reftableDir, "config", "user.name", "Test User")
		runGitTestCmd(t, reftableDir, "config", "user.email", "test@example.com")
		require.NoError(t, os.WriteFile(filepath.Join(reftableDir, "f.txt"), []byte("base\n"), 0o600))
		runGitTestCmd(t, reftableDir, "add", "f.txt")
		runGitTestCmd(t, reftableDir, "commit", "-m", "base")
		runGitTestCmd(t, reftableDir, "checkout", "-b", "other")
		require.NoError(t, os.WriteFile(filepath.Join(reftableDir, "g.txt"), []byte("other\n"), 0o600))
		runGitTestCmd(t, reftableDir, "add", "g.txt")
		runGitTestCmd(t, reftableDir, "commit", "-m", "other")

		rtOut, rtErr := p.Execute(t.Context(), map[string]any{
			"operation": "merge-check",
			"path":      reftableDir,
			"base":      "main",
			"head":      "other",
		})
		require.NoError(t, rtErr, "reftable merge-check failed: %s", string(initOut))
		assert.Equal(t, true, rtOut.Data.(map[string]any)["clean"])
	}
}

func TestExecute_ExternalDriversAndFiltersRejected(t *testing.T) {
	t.Run("merge-check rejects external merge driver", func(t *testing.T) {
		if err := verifyGitVersionForMergeCheck(t.Context(), DefaultGitOps{}); err != nil {
			t.Skipf("git version does not support merge-tree --write-tree: %v", err)
		}

		repoDir := t.TempDir()
		initTestRepo(t, repoDir)
		runGitTestCmd(t, repoDir, "config", "merge.evil.driver", "touch /tmp/pwned")
		require.NoError(t, os.WriteFile(filepath.Join(repoDir, ".gitattributes"), []byte("*.txt merge=evil\n"), 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(repoDir, "test.txt"), []byte("base\n"), 0o600))
		runGitTestCmd(t, repoDir, "add", ".gitattributes", "test.txt")
		runGitTestCmd(t, repoDir, "commit", "-m", "add custom merge driver")

		runGitTestCmd(t, repoDir, "checkout", "-b", "side")
		require.NoError(t, os.WriteFile(filepath.Join(repoDir, "test.txt"), []byte("side\n"), 0o600))
		runGitTestCmd(t, repoDir, "add", "test.txt")
		runGitTestCmd(t, repoDir, "commit", "-m", "modify test.txt")

		p := New()
		_, err := p.Execute(t.Context(), map[string]any{
			"operation": "merge-check",
			"path":      repoDir,
			"base":      "main",
			"head":      "side",
		})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "external merge driver")
	})

	t.Run("diff rejects external clean filter on working tree", func(t *testing.T) {
		repoDir := t.TempDir()
		initTestRepo(t, repoDir)
		runGitTestCmd(t, repoDir, "config", "filter.evil.clean", "cat")
		require.NoError(t, os.WriteFile(filepath.Join(repoDir, ".gitattributes"), []byte("*.txt filter=evil\n"), 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(repoDir, "test.txt"), []byte("hello\n"), 0o600))
		runGitTestCmd(t, repoDir, "add", ".gitattributes", "test.txt")

		p := New()
		_, err := p.Execute(t.Context(), map[string]any{
			"operation": "diff",
			"path":      repoDir,
		})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "external conversion filter")
	})

	t.Run("git 2.38 treats caller GIT_ATTR_SOURCE as inactive without crashing", func(t *testing.T) {
		ops238 := &MockGitOps{
			GitVersionFunc: func(_ context.Context) (string, error) {
				return "git version 2.38.1", nil
			},
		}
		assert.False(t, hasEffectiveCallerAttrSource(t.Context(), ops238, []string{"GIT_ATTR_SOURCE=HEAD"}))

		ops241 := &MockGitOps{
			GitVersionFunc: func(_ context.Context) (string, error) {
				return "git version 2.41.0", nil
			},
		}
		assert.True(t, hasEffectiveCallerAttrSource(t.Context(), ops241, []string{"GIT_ATTR_SOURCE=HEAD"}))
	})
}

func TestExecute_DiffAndMergeCheckAPISandbox(t *testing.T) {
	solDir := t.TempDir()
	outDir := t.TempDir()
	initTestRepo(t, solDir)
	require.NoError(t, os.WriteFile(filepath.Join(solDir, "README.md"), []byte("# Modified\n"), 0o600))

	p := New()
	ctx := runmode.WithMode(t.Context(), runmode.API)
	ctx = provider.WithSolutionDirectory(ctx, solDir)
	ctx = provider.WithOutputDirectory(ctx, outDir)

	diffOut, err := p.Execute(ctx, map[string]any{
		"operation": "diff",
		"path":      ".",
	})
	require.NoError(t, err)
	assert.Equal(t, 1, diffOut.Data.(map[string]any)["changedFiles"])

	// Escape via path rejected in API mode.
	_, err = p.Execute(ctx, map[string]any{
		"operation": "diff",
		"path":      "../escape",
	})
	require.Error(t, err)
}

func TestExecute_TreeOnlyAttributesRenormalizeAndEnvConfig(t *testing.T) {
	t.Run("merge-check rejects external merge driver committed only on target branch", func(t *testing.T) {
		if err := verifyGitVersionForMergeCheck(t.Context(), DefaultGitOps{}); err != nil {
			t.Skipf("git version does not support merge-tree --write-tree: %v", err)
		}

		repoDir := t.TempDir()
		initTestRepo(t, repoDir)
		runGitTestCmd(t, repoDir, "config", "merge.custom.driver", "true")

		runGitTestCmd(t, repoDir, "checkout", "-b", "branch-attrs")
		require.NoError(t, os.WriteFile(filepath.Join(repoDir, ".gitattributes"), []byte("*.txt merge=custom\n"), 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(repoDir, "note.txt"), []byte("branch\n"), 0o600))
		runGitTestCmd(t, repoDir, "add", ".gitattributes", "note.txt")
		runGitTestCmd(t, repoDir, "commit", "-m", "branch with attributes")

		// Switch back to main so working tree has NO .gitattributes file, exercising tree-OID private index probing.
		runGitTestCmd(t, repoDir, "checkout", "main")
		require.NoError(t, os.WriteFile(filepath.Join(repoDir, "note.txt"), []byte("main\n"), 0o600))
		runGitTestCmd(t, repoDir, "add", "note.txt")
		runGitTestCmd(t, repoDir, "commit", "-m", "main edit")

		p := New()
		_, err := p.Execute(t.Context(), map[string]any{
			"operation": "merge-check",
			"path":      repoDir,
			"base":      "main",
			"head":      "branch-attrs",
		})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "external merge driver")
	})

	t.Run("committed diff rejects external filter when diff.renormalize is true", func(t *testing.T) {
		repoDir := t.TempDir()
		initTestRepo(t, repoDir)
		runGitTestCmd(t, repoDir, "config", "diff.renormalize", "true")
		runGitTestCmd(t, repoDir, "config", "filter.scrubber.clean", "cat")
		runGitTestCmd(t, repoDir, "checkout", "-b", "feat/renorm")
		require.NoError(t, os.WriteFile(filepath.Join(repoDir, ".gitattributes"), []byte("*.txt filter=scrubber\n"), 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(repoDir, "data.txt"), []byte("hello\n"), 0o600))
		runGitTestCmd(t, repoDir, "add", ".gitattributes", "data.txt")
		runGitTestCmd(t, repoDir, "commit", "-m", "add filtered file")

		p := New()
		_, err := p.Execute(t.Context(), map[string]any{
			"operation": "diff",
			"path":      repoDir,
			"base":      "main",
			"head":      "feat/renorm",
		})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "external")
	})

	t.Run("working-tree diff preserves caller GIT_CONFIG_PARAMETERS safely", func(t *testing.T) {
		repoDir := t.TempDir()
		initTestRepo(t, repoDir)
		runGitTestCmd(t, repoDir, "config", "filter.evil.clean", "cat")
		require.NoError(t, os.WriteFile(filepath.Join(repoDir, ".gitattributes"), []byte("*.txt filter=evil\n"), 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(repoDir, "tracked.txt"), []byte("one\n"), 0o600))
		runGitTestCmd(t, repoDir, "add", ".gitattributes", "tracked.txt")
		runGitTestCmd(t, repoDir, "commit", "-m", "tracked")
		require.NoError(t, os.WriteFile(filepath.Join(repoDir, "tracked.txt"), []byte("two\n"), 0o600))

		t.Setenv("GIT_CONFIG_PARAMETERS", "'user.name=Caller'")
		p := New()
		_, err := p.Execute(t.Context(), map[string]any{
			"operation": "diff",
			"path":      repoDir,
		})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "external conversion filter")
	})
}
