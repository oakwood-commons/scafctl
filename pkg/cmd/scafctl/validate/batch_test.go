// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package validate

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	pkglint "github.com/oakwood-commons/scafctl/pkg/lint"
	"github.com/oakwood-commons/scafctl/pkg/logger"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func execValidateCmd(t *testing.T, workDir string, subcmd bool, args ...string) (string, string, error) {
	t.Helper()
	var outBuf, errBuf bytes.Buffer
	cliParams := settings.NewCliParams()
	cliParams.NoColor = true
	ioStreams := terminal.NewIOStreams(nil, &outBuf, &errBuf, false)
	w := writer.New(ioStreams, cliParams)

	ctx := settings.IntoContext(context.Background(), cliParams)
	ctx = writer.WithWriter(ctx, w)
	ctx = logger.WithLogger(ctx, logger.GetNoopLogger())
	ctx = provider.WithWorkingDirectory(ctx, workDir)

	cmd := CommandValidate(cliParams, ioStreams, "scafctl")
	if subcmd {
		args = append([]string{"solution"}, args...)
	}
	cmd.SetContext(ctx)
	cmd.SetArgs(args)
	err := cmd.Execute()
	return outBuf.String(), errBuf.String(), err
}

func TestValidate_MultiTargetDirectoryGlobAndExclude(t *testing.T) {
	t.Parallel()

	for _, useSubcmd := range []bool{false, true} {
		name := "bare-validate"
		if useSubcmd {
			name = "validate-solution"
		}
		t.Run(name, func(t *testing.T) {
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

			require.NoError(t, os.MkdirAll(filepath.Join(root, "examples", "sub"), 0o700))
			require.NoError(t, os.MkdirAll(filepath.Join(root, "examples", "compose-demo"), 0o700))
			require.NoError(t, os.MkdirAll(filepath.Join(root, "fixtures", "bad-fixture"), 0o700))
			require.NoError(t, os.MkdirAll(filepath.Join(root, "fixtures", "good-fixture"), 0o700))

			require.NoError(t, os.WriteFile(filepath.Join(root, "actions.yaml"), []byte(cleanSol), 0o600))
			require.NoError(t, os.WriteFile(filepath.Join(root, "examples", "sub", "solution.yaml"), []byte(cleanSol), 0o600))
			require.NoError(t, os.WriteFile(filepath.Join(root, "examples", "custom.yaml"), []byte(customNamedSol), 0o600))
			require.NoError(t, os.WriteFile(filepath.Join(root, "examples", "compose-demo", "resolvers.yaml"), []byte(composePartial), 0o600))
			require.NoError(t, os.WriteFile(filepath.Join(root, "examples", "taskfile.yaml"), []byte(nonSolutionTaskfile), 0o600))
			require.NoError(t, os.WriteFile(filepath.Join(root, "fixtures", "bad-fixture", "solution.yaml"), []byte(badSol), 0o600))
			require.NoError(t, os.WriteFile(filepath.Join(root, "fixtures", "good-fixture", "solution.yaml"), []byte(cleanSol), 0o600))

			// 1. Single explicit file target preserves exact *Result JSON schema.
			singleOut, _, singleErr := execValidateCmd(t, root, useSubcmd, "-f", "actions.yaml", "-o", "json")
			require.NoError(t, singleErr)
			var singleMap map[string]any
			require.NoError(t, json.Unmarshal([]byte(singleOut), &singleMap))
			assert.Contains(t, singleMap, "file", "single-file JSON must emit *Result with top-level 'file'")
			assert.NotContains(t, singleMap, "totalFiles", "single-file JSON must not switch to BatchResult")

			// 2. Repeatable -f with file + directory + glob + --exclude validates all 4 valid solutions in-process.
			batchOut, _, batchErr := execValidateCmd(t, root, useSubcmd,
				"-f", "actions.yaml",
				"-f", "examples",
				"-f", "fixtures/**/solution.yaml",
				"--exclude", "**/bad-fixture/**",
				"-o", "json",
			)
			require.NoError(t, batchErr)
			var batch pkglint.BatchResult
			require.NoError(t, json.Unmarshal([]byte(batchOut), &batch))
			assert.Equal(t, 4, batch.TotalFiles)
			assert.Equal(t, 4, batch.CleanFiles)
			assert.Equal(t, 0, batch.FilesWithErrors)
			assert.Equal(t, 0, batch.ErrorCount)

			validatedFiles := make([]string, 0, len(batch.Files))
			for _, f := range batch.Files {
				validatedFiles = append(validatedFiles, f.File)
			}
			assert.ElementsMatch(t, []string{
				"actions.yaml",
				"examples/custom.yaml",
				"examples/sub/solution.yaml",
				"fixtures/good-fixture/solution.yaml",
			}, validatedFiles)

			// Clean human batch summary uses validation-first wording.
			humanOut, _, humanErr := execValidateCmd(t, root, useSubcmd,
				"-f", "actions.yaml",
				"-f", "examples",
				"--severity", "error",
			)
			require.NoError(t, humanErr)
			assert.Contains(t, humanOut, "All 3 solution file(s) are valid.")
			assert.NotContains(t, humanOut, "No lint issues found")

			// 3. Without --exclude, bad-fixture fails the batch with ValidationFailed.
			failOut, _, failErr := execValidateCmd(t, root, useSubcmd,
				"-f", "fixtures/**/solution.yaml",
				"-o", "json",
			)
			require.Error(t, failErr)
			assert.Equal(t, exitcode.ValidationFailed, exitcode.GetCode(failErr))
			var failBatch pkglint.BatchResult
			require.NoError(t, json.Unmarshal([]byte(failOut), &failBatch))
			assert.Equal(t, 2, failBatch.TotalFiles)
			assert.Equal(t, 1, failBatch.CleanFiles)
			assert.Equal(t, 1, failBatch.FilesWithErrors)
			assert.Positive(t, failBatch.ErrorCount)

			// 4. Excluding everything yields FileNotFound.
			_, _, emptyErr := execValidateCmd(t, root, useSubcmd,
				"-f", "fixtures/**/solution.yaml",
				"--exclude", "**",
			)
			require.Error(t, emptyErr)
			assert.Equal(t, exitcode.FileNotFound, exitcode.GetCode(emptyErr))

			// 5. Remote URL in -f is rejected with InvalidInput.
			_, urlStderr, urlErr := execValidateCmd(t, root, useSubcmd, "-f", "https://example.com/solution.yaml")
			require.Error(t, urlErr)
			assert.Equal(t, exitcode.InvalidInput, exitcode.GetCode(urlErr))
			assert.Contains(t, urlStderr, "https://example.com/solution.yaml")

			// 6. --exclude with positional ref, bare invocation, or stdin fails with InvalidInput.
			for _, badArgs := range [][]string{
				{"my-app@1.0.0", "--exclude", "**/bad*"},
				{"--exclude", "**/bad*"},
				{"-f", "-", "--exclude", "**/bad*"},
			} {
				_, _, exErr := execValidateCmd(t, root, useSubcmd, badArgs...)
				require.Error(t, exErr, "args=%v", badArgs)
				assert.Equal(t, exitcode.InvalidInput, exitcode.GetCode(exErr), "args=%v", badArgs)
			}
		})
	}
}

func TestValidate_BatchFixAndStrictModes(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	solA := filepath.Join(root, "a", "solution.yaml")
	solB := filepath.Join(root, "b", "solution.yaml")
	require.NoError(t, os.MkdirAll(filepath.Dir(solA), 0o700))
	require.NoError(t, os.MkdirAll(filepath.Dir(solB), 0o700))
	require.NoError(t, os.WriteFile(solA, []byte(hyphenatedFixSolution), 0o600))
	require.NoError(t, os.WriteFile(solB, []byte(hyphenatedFixSolution), 0o600))
	rootHandle, err := os.OpenRoot(root)
	require.NoError(t, err)
	t.Cleanup(func() { _ = rootHandle.Close() })

	// 1. --strict on batch with warnings fails with ValidationFailed.
	_, _, strictBatchErr := execValidateCmd(t, root, false, "-f", ".", "--strict", "-o", "quiet")
	require.Error(t, strictBatchErr)
	assert.Equal(t, exitcode.ValidationFailed, exitcode.GetCode(strictBatchErr))

	// 2. --fix-dry-run across directory reports pending fixes with ValidationFailed without mutating files.
	_, _, dryErr := execValidateCmd(t, root, false, "-f", ".", "--fix-dry-run", "-o", "json")
	require.Error(t, dryErr)
	assert.Equal(t, exitcode.ValidationFailed, exitcode.GetCode(dryErr))
	gotA, err := rootHandle.ReadFile(filepath.Join("a", "solution.yaml"))
	require.NoError(t, err)
	assert.Equal(t, hyphenatedFixSolution, string(gotA))

	// 3. --fix-dry-run --diff prints unified diffs and exits ValidationFailed.
	diffOut, _, diffErr := execValidateCmd(t, root, false, "-f", ".", "--fix-dry-run", "--diff")
	require.Error(t, diffErr)
	assert.Equal(t, exitcode.ValidationFailed, exitcode.GetCode(diffErr))
	assert.Contains(t, diffOut, "myServiceName")

	// 4. --fix applies fixes across both files and exits 0.
	fixOut, _, fixErr := execValidateCmd(t, root, false, "-f", ".", "--fix", "-o", "json")
	require.NoError(t, fixErr)
	var batch pkglint.BatchResult
	require.NoError(t, json.Unmarshal([]byte(fixOut), &batch))
	assert.Equal(t, 2, batch.TotalFiles)
	assert.Equal(t, 0, batch.ErrorCount)

	fixedA, err := rootHandle.ReadFile(filepath.Join("a", "solution.yaml"))
	require.NoError(t, err)
	assert.Contains(t, string(fixedA), "myServiceName:")

	// 5. Single explicit file with non-matching --exclude preserves single-file --fix Result shape.
	singleOut, _, singleErr := execValidateCmd(t, root, false, "-f", "a/solution.yaml", "--exclude", "**/nomatch/**", "--fix-dry-run", "-o", "json")
	require.NoError(t, singleErr)
	var single pkglint.Result
	require.NoError(t, json.Unmarshal([]byte(singleOut), &single))
	assert.Contains(t, filepath.ToSlash(single.File), "a/solution.yaml")

	// 6. Positional references bypass batch glob/dir expansion.
	_, _, posConstraintErr := execValidateCmd(t, root, false, "my-app@1.*")
	require.Error(t, posConstraintErr)
	assert.NotContains(t, posConstraintErr.Error(), "failed to expand")

	_, _, posDirNameErr := execValidateCmd(t, root, false, "a")
	require.Error(t, posDirNameErr)
	assert.NotContains(t, posDirNameErr.Error(), "failed to expand")

	_, _, posFixErr := execValidateCmd(t, root, false, "https://127.0.0.1:1/solution.yaml?ref=main", "--fix")
	require.Error(t, posFixErr)
	assert.Equal(t, exitcode.ValidationFailed, exitcode.GetCode(posFixErr))
	assert.Contains(t, posFixErr.Error(), "validate --fix requires a local solution file")

	// 7. Single explicit file with non-matching --exclude preserves absolute path for external templates.
	tmplSolDir := filepath.Join(root, "tmpl-sub")
	require.NoError(t, os.MkdirAll(filepath.Join(tmplSolDir, "templates"), 0o700))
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

	tmplOut, _, tmplErr := execValidateCmd(t, root, false, "-f", "tmpl-sub/solution.yaml", "--exclude", "**/nomatch/**", "-o", "json")
	require.NoError(t, tmplErr)
	var tmplRes pkglint.Result
	require.NoError(t, json.Unmarshal([]byte(tmplOut), &tmplRes))
	for _, f := range tmplRes.Findings {
		assert.NotEqual(t, "unused-resolver", f.RuleName)
	}
}

func TestValidate_BatchDiffResidualFailuresWithoutPendingFixes(t *testing.T) {
	t.Parallel()

	t.Run("unfixable error with no pending fixes exits ValidationFailed and leaves files unchanged", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		unfixableSol := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: unfixable-batch
  version: 1.0.0
  description: Solution with unfixable missing dependency
spec:
  resolvers:
    brokenRef:
      description: References an undefined resolver
      dependsOn:
        - missingDep
      resolve:
        with:
          - provider: static
            inputs:
              value: bad
`
		require.NoError(t, os.MkdirAll(filepath.Join(root, "one"), 0o700))
		require.NoError(t, os.MkdirAll(filepath.Join(root, "two"), 0o700))
		require.NoError(t, os.WriteFile(filepath.Join(root, "one", "solution.yaml"), []byte(cleanSolution), 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(root, "two", "solution.yaml"), []byte(unfixableSol), 0o600))

		rootHandle, err := os.OpenRoot(root)
		require.NoError(t, err)
		t.Cleanup(func() { _ = rootHandle.Close() })

		diffOut, _, diffErr := execValidateCmd(t, root, false, "-f", ".", "--fix-dry-run", "--diff")
		require.Error(t, diffErr)
		assert.Equal(t, exitcode.ValidationFailed, exitcode.GetCode(diffErr))
		assert.Empty(t, diffOut)

		gotOne, err := rootHandle.ReadFile(filepath.Join("one", "solution.yaml"))
		require.NoError(t, err)
		assert.Equal(t, cleanSolution, string(gotOne))

		gotTwo, err := rootHandle.ReadFile(filepath.Join("two", "solution.yaml"))
		require.NoError(t, err)
		assert.Equal(t, unfixableSol, string(gotTwo))
	})

	t.Run("warning-only findings with no pending fixes fail under strict diff and leave files unchanged", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		require.NoError(t, os.MkdirAll(filepath.Join(root, "one"), 0o700))
		require.NoError(t, os.MkdirAll(filepath.Join(root, "two"), 0o700))
		require.NoError(t, os.WriteFile(filepath.Join(root, "one", "solution.yaml"), []byte(cleanSolution), 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(root, "two", "solution.yaml"), []byte(unusedResolverSolution), 0o600))

		rootHandle, err := os.OpenRoot(root)
		require.NoError(t, err)
		t.Cleanup(func() { _ = rootHandle.Close() })

		// Non-strict batch diff with warnings only and no pending fixes passes.
		nonStrictOut, _, nonStrictErr := execValidateCmd(t, root, false, "-f", ".", "--fix-dry-run", "--diff")
		require.NoError(t, nonStrictErr)
		assert.Empty(t, nonStrictOut)

		// Strict batch diff with warnings only and no pending fixes exits ValidationFailed.
		strictOut, _, strictErr := execValidateCmd(t, root, false, "-f", ".", "--fix-dry-run", "--diff", "--strict")
		require.Error(t, strictErr)
		assert.Equal(t, exitcode.ValidationFailed, exitcode.GetCode(strictErr))
		assert.Empty(t, strictOut)

		gotOne, err := rootHandle.ReadFile(filepath.Join("one", "solution.yaml"))
		require.NoError(t, err)
		assert.Equal(t, cleanSolution, string(gotOne))

		gotTwo, err := rootHandle.ReadFile(filepath.Join("two", "solution.yaml"))
		require.NoError(t, err)
		assert.Equal(t, unusedResolverSolution, string(gotTwo))
	})
}
