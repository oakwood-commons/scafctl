// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package integration

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/docsync"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTutorialsDrift(t *testing.T) {
	t.Parallel()

	root := findProjectRoot()
	tutorialsDir := filepath.Join(root, "examples", "solutions", "tutorials")
	filesDir := filepath.Join(tutorialsDir, "files")
	docsDir := filepath.Join(root, "docs", "tutorials")
	solPath := filepath.Join(tutorialsDir, "solution.yaml")
	lockPath := filepath.Join(tutorialsDir, "solution.lock")

	summary, err := docsync.CheckDir(filesDir, docsDir)
	require.NoError(t, err, "tutorial documentation blocks must match canonical files under examples/solutions/tutorials/files")
	assert.Empty(t, summary.DriftedFiles)
	assert.GreaterOrEqual(t, summary.SyncedMarkers, 4)

	rawSol, err := os.ReadFile(solPath)
	require.NoError(t, err)
	var sol solution.Solution
	require.NoError(t, sol.UnmarshalFromBytes(rawSol), "tutorials solution.yaml must unmarshal cleanly")
	assert.Equal(t, "tutorials", sol.Metadata.Name)
	require.FileExists(t, lockPath, "tutorials solution.lock must be committed")

	// Isolate data/config state per test while keeping the host plugin cache and
	// official catalog resolution intact for locked tutorial plugins.
	tmpState := t.TempDir()
	env := map[string]string{
		"XDG_DATA_HOME":   tmpState,
		"XDG_CONFIG_HOME": tmpState,
	}

	valOut, valErr, valCode := runScafctlWithEnv(t, env, "validate", "--strict", "-f", solPath)
	require.Equal(t, 0, valCode, "tutorials solution validate --strict failed:\n%s\n%s", valOut, valErr)

	testOut, testErr, testCode := runScafctlWithTimeout(t, 180_000_000_000, root, nil, env, "test", "-f", solPath)
	require.Equal(t, 0, testCode, "tutorials solution functional tests failed:\n%s\n%s", testOut, testErr)

	// 1. Default run writes to ./scafctl-tutorials/ and renders .md.tpl -> .md without leaking .tpl files.
	defaultWork := t.TempDir()
	out, errOut, code := runScafctlWithEnvInDir(t, defaultWork, env, "run", "solution", "-f", solPath)
	require.Equal(t, 0, code, "default tutorials run failed:\n%s\n%s", out, errOut)

	wsDir := filepath.Join(defaultWork, "scafctl-tutorials")
	require.FileExists(t, filepath.Join(wsDir, "README.md"))
	require.FileExists(t, filepath.Join(wsDir, "getting-started", "01-getting-started", "README.md"))
	require.FileExists(t, filepath.Join(wsDir, "getting-started", "01-getting-started", "hello.yaml"))
	require.FileExists(t, filepath.Join(wsDir, "getting-started", "01-getting-started", "action-deps.yaml"))
	require.FileExists(t, filepath.Join(wsDir, "getting-started", "02-scaffolding", "README.md"))
	require.FileExists(t, filepath.Join(wsDir, "getting-started", "02-scaffolding", "my-app.yaml"))
	require.FileExists(t, filepath.Join(wsDir, "getting-started", "02-scaffolding", "project-generator.yaml"))
	assert.NoFileExists(t, filepath.Join(wsDir, "README.md.tpl"))
	assert.NoFileExists(t, filepath.Join(wsDir, "getting-started", "01-getting-started", "README.md.tpl"))

	// 2. Single-track and category-track runs with --output-dir write only selected tracks.
	singleOut := filepath.Join(t.TempDir(), "single-track")
	out, errOut, code = runScafctlWithEnv(t, env, "run", "solution", "-f", solPath, "track=getting-started/01-getting-started", "--output-dir", singleOut)
	require.Equal(t, 0, code, "single-track tutorials run failed:\n%s\n%s", out, errOut)
	require.FileExists(t, filepath.Join(singleOut, "getting-started", "01-getting-started", "hello.yaml"))
	assert.NoFileExists(t, filepath.Join(singleOut, "README.md"))
	assert.NoDirExists(t, filepath.Join(singleOut, "getting-started", "02-scaffolding"))

	catOut := filepath.Join(t.TempDir(), "category-track")
	out, errOut, code = runScafctlWithEnv(t, env, "run", "solution", "-f", solPath, "track=getting-started", "--output-dir", catOut)
	require.Equal(t, 0, code, "category-track tutorials run failed:\n%s\n%s", out, errOut)
	require.FileExists(t, filepath.Join(catOut, "getting-started", "01-getting-started", "hello.yaml"))
	require.FileExists(t, filepath.Join(catOut, "getting-started", "02-scaffolding", "my-app.yaml"))
	assert.NoFileExists(t, filepath.Join(catOut, "README.md"))

	// 3. Clean action refuses --output-dir . and directories containing .git.
	keepWork := t.TempDir()
	keepFile := filepath.Join(keepWork, "keep.txt")
	require.NoError(t, os.WriteFile(keepFile, []byte("keep\n"), 0o600))
	_, cleanErr, cleanCode := runScafctlWithEnvInDir(t, keepWork, env, "run", "solution", "-f", solPath, "-a", "clean", "--output-dir", ".")
	require.NotEqual(t, 0, cleanCode, "clean --output-dir . must refuse to run")
	assert.Contains(t, cleanErr, "refusing to clean")
	require.FileExists(t, keepFile)

	gitDirOut := filepath.Join(t.TempDir(), "git-repo")
	require.NoError(t, os.MkdirAll(filepath.Join(gitDirOut, ".git"), 0o755))
	_, gitCleanErr, gitCleanCode := runScafctlWithEnv(t, env, "run", "solution", "-f", solPath, "-a", "clean", "--output-dir", gitDirOut)
	require.NotEqual(t, 0, gitCleanCode, "clean on directory containing .git must refuse to run")
	assert.Contains(t, gitCleanErr, "refusing to clean")
	require.DirExists(t, filepath.Join(gitDirOut, ".git"))

	// 4. Clean action removes the generated default workspace directory cleanly and is idempotent.
	out, errOut, code = runScafctlWithEnvInDir(t, defaultWork, env, "run", "solution", "-f", solPath, "-a", "clean")
	require.Equal(t, 0, code, "clean tutorials workspace failed:\n%s\n%s", out, errOut)
	assert.NoDirExists(t, wsDir)

	out, errOut, code = runScafctlWithEnvInDir(t, defaultWork, env, "run", "solution", "-f", solPath, "-a", "clean")
	require.Equal(t, 0, code, "idempotent second clean tutorials workspace failed:\n%s\n%s", out, errOut)
	assert.NoDirExists(t, wsDir)

	// 5. Embedded lab solutions with inline functional test suites pass scafctl test.
	for _, labSol := range []string{
		filepath.Join(filesDir, "getting-started", "02-scaffolding", "my-app.yaml"),
		filepath.Join(filesDir, "getting-started", "02-scaffolding", "project-generator.yaml"),
	} {
		labOut, labErr, labCode := runScafctlWithTimeout(t, 120_000_000_000, root, nil, env, "test", "-f", labSol)
		require.Equal(t, 0, labCode, "lab solution tests failed for %s:\n%s\n%s", labSol, labOut, labErr)
	}
}
