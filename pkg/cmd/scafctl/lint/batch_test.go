// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package lint

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/logger"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func execLintCmd(t *testing.T, workDir string, args ...string) (string, error) {
	t.Helper()
	var outBuf, errBuf bytes.Buffer
	cliParams := settings.NewCliParams()
	ioStreams := terminal.NewIOStreams(nil, &outBuf, &errBuf, false)
	w := writer.New(ioStreams, cliParams)

	ctx := settings.IntoContext(context.Background(), cliParams)
	ctx = writer.WithWriter(ctx, w)
	ctx = logger.WithLogger(ctx, logger.GetNoopLogger())
	ctx = provider.WithWorkingDirectory(ctx, workDir)

	cmd := CommandLint(cliParams, ioStreams, "scafctl")
	cmd.SetContext(ctx)
	cmd.SetArgs(args)
	err := cmd.Execute()
	return outBuf.String(), err
}

func TestLintCommand_MultiTargetDirectoryGlobAndExclude(t *testing.T) {
	t.Parallel()

	root := t.TempDir()

	cleanSol := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: clean-sol
  version: 1.0.0
  description: Clean test solution
spec:
  resolvers:
    greeting:
      description: Greeting output
      resolve:
        with:
          - provider: static
            inputs:
              value: hello
`
	customNamedSol := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: custom-named
  version: 1.0.0
  description: Custom-named solution discovered by header
spec:
  resolvers:
    envName:
      description: Environment name
      resolve:
        with:
          - provider: static
            inputs:
              value: dev
`
	composePartial := `spec:
  resolvers:
    partialOnly:
      resolve:
        with:
          - provider: static
            inputs:
              value: partial
`
	nonSolutionTaskfile := `version: "3"
tasks:
  build:
    cmds:
      - go build ./...
`
	badSol := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: bad-sol
  version: 1.0.0
  description: Intentionally broken solution
spec:
  resolvers:
    broken:
      description: Broken resolver
      dependsOn:
        - missingDep
      resolve:
        with:
          - provider: static
            inputs:
              value: bad
`

	require.NoError(t, os.MkdirAll(filepath.Join(root, "examples", "sub"), 0o755))
	require.NoError(t, os.MkdirAll(filepath.Join(root, "examples", "compose-demo"), 0o755))
	require.NoError(t, os.MkdirAll(filepath.Join(root, "fixtures", "bad-fixture"), 0o755))
	require.NoError(t, os.MkdirAll(filepath.Join(root, "fixtures", "good-fixture"), 0o755))

	require.NoError(t, os.WriteFile(filepath.Join(root, "actions.yaml"), []byte(cleanSol), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(root, "examples", "sub", "solution.yaml"), []byte(cleanSol), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(root, "examples", "custom.yaml"), []byte(customNamedSol), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(root, "examples", "compose-demo", "resolvers.yaml"), []byte(composePartial), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(root, "examples", "taskfile.yaml"), []byte(nonSolutionTaskfile), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(root, "fixtures", "bad-fixture", "solution.yaml"), []byte(badSol), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(root, "fixtures", "good-fixture", "solution.yaml"), []byte(cleanSol), 0o600))

	// 1. Single explicit file target preserves exact *Result JSON schema.
	singleOut, singleErr := execLintCmd(t, root, "-f", "actions.yaml", "-o", "json")
	require.NoError(t, singleErr)
	var singleMap map[string]any
	require.NoError(t, json.Unmarshal([]byte(singleOut), &singleMap))
	assert.Contains(t, singleMap, "file", "single-file JSON must emit *Result with top-level 'file'")
	assert.NotContains(t, singleMap, "totalFiles", "single-file JSON must not switch to BatchResult")

	// 2. Repeatable -f with file + directory + glob + --exclude lints all 4 valid solutions in-process and skips partial/non-solution/excluded files!
	batchOut, batchErr := execLintCmd(t, root,
		"-f", "actions.yaml",
		"-f", "examples",
		"-f", "fixtures/**/solution.yaml",
		"--exclude", "**/bad-fixture/**",
		"-o", "json",
	)
	require.NoError(t, batchErr)
	var batch BatchResult
	require.NoError(t, json.Unmarshal([]byte(batchOut), &batch))
	assert.Equal(t, 4, batch.TotalFiles)
	assert.Equal(t, 4, batch.CleanFiles)
	assert.Equal(t, 0, batch.FilesWithErrors)
	assert.Equal(t, 0, batch.ErrorCount)

	lintedFiles := make([]string, 0, len(batch.Files))
	for _, f := range batch.Files {
		lintedFiles = append(lintedFiles, f.File)
	}
	assert.ElementsMatch(t, []string{
		"actions.yaml",
		"examples/custom.yaml",
		"examples/sub/solution.yaml",
		"fixtures/good-fixture/solution.yaml",
	}, lintedFiles)

	// 3. Without --exclude, bad-fixture fails the batch with ValidationFailed while still linting all 5 files.
	failOut, failErr := execLintCmd(t, root,
		"-f", "fixtures/**/solution.yaml",
		"-o", "json",
	)
	require.Error(t, failErr)
	assert.Equal(t, exitcode.ValidationFailed, exitcode.GetCode(failErr))
	var failBatch BatchResult
	require.NoError(t, json.Unmarshal([]byte(failOut), &failBatch))
	assert.Equal(t, 2, failBatch.TotalFiles)
	assert.Equal(t, 1, failBatch.CleanFiles)
	assert.Equal(t, 1, failBatch.FilesWithErrors)
	assert.Greater(t, failBatch.ErrorCount, 0)

	// 4. Excluding everything yields FileNotFound.
	_, emptyErr := execLintCmd(t, root,
		"-f", "fixtures/**/solution.yaml",
		"--exclude", "**",
	)
	require.Error(t, emptyErr)
	assert.Equal(t, exitcode.FileNotFound, exitcode.GetCode(emptyErr))

	// 5. Remote URL in -f is still rejected with InvalidInput.
	_, urlErr := execLintCmd(t, root, "-f", "https://example.com/solution.yaml")
	require.Error(t, urlErr)
	assert.Equal(t, exitcode.InvalidInput, exitcode.GetCode(urlErr))

	// 6. --exclude with positional ref, bare invocation, or stdin fails with InvalidInput.
	for _, badArgs := range [][]string{
		{"my-app@1.0.0", "--exclude", "**/bad*"},
		{"--exclude", "**/bad*"},
		{"-f", "-", "--exclude", "**/bad*"},
	} {
		_, exErr := execLintCmd(t, root, badArgs...)
		require.Error(t, exErr, "args=%v", badArgs)
		assert.Equal(t, exitcode.InvalidInput, exitcode.GetCode(exErr), "args=%v", badArgs)
	}
}

func TestCommandLint_BatchFixModes(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	solA := filepath.Join(root, "a", "solution.yaml")
	solB := filepath.Join(root, "b", "solution.yaml")
	require.NoError(t, os.MkdirAll(filepath.Dir(solA), 0o755))
	require.NoError(t, os.MkdirAll(filepath.Dir(solB), 0o755))
	require.NoError(t, os.WriteFile(solA, []byte(hyphenatedFixSolution), 0o600))
	require.NoError(t, os.WriteFile(solB, []byte(hyphenatedFixSolution), 0o600))

	// 1. --fix-dry-run across directory reports pending fixes with ValidationFailed without mutating files.
	_, dryErr := execLintCmd(t, root, "-f", ".", "--fix-dry-run", "-o", "json")
	require.Error(t, dryErr)
	assert.Equal(t, exitcode.ValidationFailed, exitcode.GetCode(dryErr))
	gotA, err := os.ReadFile(solA)
	require.NoError(t, err)
	assert.Equal(t, hyphenatedFixSolution, string(gotA))

	// 2. --fix-dry-run --diff prints unified diffs and exits ValidationFailed.
	diffOut, diffErr := execLintCmd(t, root, "-f", ".", "--fix-dry-run", "--diff")
	require.Error(t, diffErr)
	assert.Equal(t, exitcode.ValidationFailed, exitcode.GetCode(diffErr))
	assert.Contains(t, diffOut, "myServiceName")

	// 3. --fix applies fixes across both files and exits 0.
	fixOut, fixErr := execLintCmd(t, root, "-f", ".", "--fix", "-o", "json")
	require.NoError(t, fixErr)
	var batch BatchResult
	require.NoError(t, json.Unmarshal([]byte(fixOut), &batch))
	assert.Equal(t, 2, batch.TotalFiles)
	assert.Equal(t, 0, batch.ErrorCount)

	fixedA, err := os.ReadFile(solA)
	require.NoError(t, err)
	assert.Contains(t, string(fixedA), "myServiceName:")

	// 4. Single explicit file with non-matching --exclude preserves single-file --fix Result shape.
	singleOut, singleErr := execLintCmd(t, root, "-f", "a/solution.yaml", "--exclude", "**/nomatch/**", "--fix-dry-run", "-o", "json")
	require.NoError(t, singleErr)
	var single Result
	require.NoError(t, json.Unmarshal([]byte(singleOut), &single))
	assert.Contains(t, filepath.ToSlash(single.File), "a/solution.yaml")

	// 5. Positional references with '?' or '*' (or matching a local directory name) bypass batch glob/dir expansion.
	_, posConstraintErr := execLintCmd(t, root, "my-app@1.*")
	require.Error(t, posConstraintErr)
	assert.NotContains(t, posConstraintErr.Error(), "failed to expand lint targets")

	_, posDirNameErr := execLintCmd(t, root, "a")
	require.Error(t, posDirNameErr, "positional bare name 'a' must resolve as catalog ref, not local directory 'a/'")
	assert.NotContains(t, posDirNameErr.Error(), "failed to expand lint targets")

	_, posFixErr := execLintCmd(t, root, "https://127.0.0.1:1/solution.yaml?ref=main", "--fix")
	require.Error(t, posFixErr)
	assert.Equal(t, exitcode.ValidationFailed, exitcode.GetCode(posFixErr))
	assert.Contains(t, posFixErr.Error(), "lint --fix requires a local solution file")

	// 6. Single explicit file with non-matching --exclude and custom working directory
	// preserves the absolute expanded path so external templates are scanned from the
	// solution directory rather than the process working directory.
	tmplSolDir := filepath.Join(root, "tmpl-sub")
	require.NoError(t, os.MkdirAll(filepath.Join(tmplSolDir, "templates"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(tmplSolDir, "templates", "greet.tmpl"), []byte("Hi {{ .tmplOnlyRef }}\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(tmplSolDir, "solution.yaml"), []byte(`apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: single-exclude-tmpl
  version: 1.0.0
  description: Single-file fallback template resolution check
bundle:
  include:
    - templates/*.tmpl
spec:
  resolvers:
    tmplOnlyRef:
      description: Used only by templates/greet.tmpl
      resolve:
        with:
          - provider: static
            inputs:
              value: ok
  workflow:
    actions:
      say:
        description: Emit message
        provider: message
        inputs:
          message: done
`), 0o600))

	tmplOut, tmplErr := execLintCmd(t, root, "-f", "tmpl-sub/solution.yaml", "--exclude", "**/nomatch/**", "-o", "json")
	require.NoError(t, tmplErr)
	var tmplRes Result
	require.NoError(t, json.Unmarshal([]byte(tmplOut), &tmplRes))
	for _, f := range tmplRes.Findings {
		assert.NotEqual(t, "unused-resolver", f.RuleName, "single-file --exclude fallback must preserve absolute path for template scanning")
	}
}
