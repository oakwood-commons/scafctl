// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package validate

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/lint"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/provider/builtin"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/solution/load"
	"github.com/oakwood-commons/scafctl/pkg/solution/source"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSolutionResult_Passed(t *testing.T) {
	tests := []struct {
		name       string
		result     *SolutionResult
		strict     bool
		wantPassed bool
	}{
		{
			name:       "nil result fails",
			result:     nil,
			wantPassed: false,
		},
		{
			name:       "nil lint fails",
			result:     &SolutionResult{},
			wantPassed: false,
		},
		{
			name:       "clean passes",
			result:     &SolutionResult{Lint: &lint.Result{}},
			wantPassed: true,
		},
		{
			name:       "errors fail",
			result:     &SolutionResult{Lint: &lint.Result{ErrorCount: 1}},
			wantPassed: false,
		},
		{
			name:       "warnings pass in non-strict",
			result:     &SolutionResult{Lint: &lint.Result{WarnCount: 2}},
			strict:     false,
			wantPassed: true,
		},
		{
			name:       "warnings fail in strict",
			result:     &SolutionResult{Lint: &lint.Result{WarnCount: 2}},
			strict:     true,
			wantPassed: false,
		},
		{
			name:       "errors fail in strict even with no warnings",
			result:     &SolutionResult{Lint: &lint.Result{ErrorCount: 1}},
			strict:     true,
			wantPassed: false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.wantPassed, tc.result.Passed(tc.strict))
		})
	}
}

func TestValidateSolution_LoadsAndLints(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "solution.yaml")
	content := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: valid-solution
  version: 1.0.0
spec:
  resolvers:
    greeting:
      name: greeting
      description: a friendly greeting
      resolve:
        with:
          - provider: static
            inputs:
              value: hello
  workflow:
    actions:
      show:
        name: show
        description: print the greeting
        provider: message
        inputs:
          message: "{{ ._.greeting }}"
`
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))

	reg, err := builtin.DefaultRegistry(context.Background())
	require.NoError(t, err)

	res, err := Solution(context.Background(), path, reg, nil)
	require.NoError(t, err)
	require.NotNil(t, res)
	assert.Equal(t, path, res.File)
	require.NotNil(t, res.Lint)
	assert.Equal(t, 0, res.Lint.ErrorCount, "clean solution should have no lint errors: %+v", res.Lint.Findings)
	assert.True(t, res.Passed(false))
}

func TestValidateSolution_MissingFile(t *testing.T) {
	res, err := Solution(context.Background(), filepath.Join(t.TempDir(), "nope.yaml"), nil, nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "loading solution")
	assert.Nil(t, res)
}

func TestValidateSolution_InvalidRef(t *testing.T) {
	res, err := Solution(context.Background(), "ftp://example.com/sol.yaml", nil, nil)
	require.ErrorIs(t, err, source.ErrInvalidRef)
	assert.Contains(t, err.Error(), "resolving solution path")
	assert.Nil(t, res)
}

func TestValidateSolution_AutoDiscover(t *testing.T) {
	dir := t.TempDir()
	content := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: discovered
  version: 1.0.0
spec:
  resolvers: {}
`
	for _, name := range []string{"solution.yaml", "scafctl.yaml"} {
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600))
	}

	errOut := &bytes.Buffer{}
	cliParams := settings.NewCliParams()
	cliParams.Verbose = true
	cliParams.NoColor = true
	w := writer.New(&terminal.IOStreams{Out: &bytes.Buffer{}, ErrOut: errOut}, cliParams)
	ctx := writer.WithWriter(provider.WithWorkingDirectory(context.Background(), dir), w)

	res, err := Solution(ctx, "", nil, nil)
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(dir, "solution.yaml"), res.File, "lint reports the discovered path")
	assert.Contains(t, errOut.String(), "Multiple solution files found")
	assert.Contains(t, errOut.String(), "Using "+filepath.Join(dir, "solution.yaml"))
}

func TestValidateSolution_UndefinedDependencyAggregates(t *testing.T) {
	// An undefined dependsOn target used to abort the strict load and hide every
	// other finding behind it. validate now loads leniently, so it reports the
	// undefined dependency AND an unrelated finding in the same pass, while still
	// failing (error-severity finding).
	dir := t.TempDir()
	path := filepath.Join(dir, "solution.yaml")
	content := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: undefined-dep
  version: 1.0.0
spec:
  resolvers:
    app:
      dependsOn: [doesNotExist]
      resolve:
        with:
          - provider: static
            inputs:
              value: hello
    my-service-name:
      resolve:
        with:
          - provider: static
            inputs:
              value: world
`
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))

	reg, err := builtin.DefaultRegistry(context.Background())
	require.NoError(t, err)

	res, err := Solution(context.Background(), path, reg, nil)
	require.NoError(t, err, "lenient load must not abort on an undefined dependsOn")
	require.NotNil(t, res)
	require.NotNil(t, res.Lint)

	var undefinedDep, hyphenated bool
	for _, f := range res.Lint.Findings {
		switch f.RuleName {
		case "resolver-undefined-dependency":
			undefinedDep = true
			assert.Equal(t, lint.SeverityError, f.Severity)
			assert.Contains(t, f.Message, "doesNotExist")
		case "hyphenated-name":
			hyphenated = true
		}
	}
	assert.True(t, undefinedDep, "should report the undefined dependency as a finding")
	assert.True(t, hyphenated, "an unrelated finding must also surface in the same pass")
	assert.Positive(t, res.Lint.ErrorCount, "error-severity finding drives a non-zero result")
	assert.False(t, res.Passed(false), "validate must still fail")
}

func TestValidateSolution_Stdin(t *testing.T) {
	t.Parallel()

	content := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: stdin-valid
  version: 1.0.0
  description: loaded from stdin
spec:
  resolvers:
    greeting:
      description: a greeting
      resolve:
        with:
          - provider: static
            inputs:
              value: hello
`
	reg, err := builtin.DefaultRegistry(context.Background())
	require.NoError(t, err)

	res, err := Solution(context.Background(), "-", reg, nil, load.WithStdin(strings.NewReader(content)))
	require.NoError(t, err)
	require.NotNil(t, res)
	assert.Equal(t, "-", res.File)
	assert.True(t, res.Passed(false))
}

func TestValidateSolution_ActionsFallbackAndParentWalk(t *testing.T) {
	raw := t.TempDir()
	rootDir, err := filepath.EvalSymlinks(raw)
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(filepath.Join(rootDir, ".git"), 0o750))
	subDir := filepath.Join(rootDir, "pkg", "sub")
	require.NoError(t, os.MkdirAll(subDir, 0o750))

	content := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: actions-only
  version: 1.0.0
  description: Validated from actions.yaml
spec:
  workflow:
    actions:
      check:
        description: Check action
        provider: message
        inputs:
          message: ok
`
	actPath := filepath.Join(rootDir, "actions.yaml")
	require.NoError(t, os.WriteFile(actPath, []byte(content), 0o600))

	reg, err := builtin.DefaultRegistry(context.Background())
	require.NoError(t, err)

	// Explicit working directory at rootDir discovers actions.yaml via resolver mode.
	rootCtx := provider.WithWorkingDirectory(context.Background(), rootDir)
	resRoot, err := Solution(rootCtx, "", reg, nil)
	require.NoError(t, err)
	assert.Equal(t, actPath, resRoot.File)
	assert.True(t, resRoot.Passed(false))

	// Explicit working directory at subDir disables parent walk.
	subExplicitCtx := provider.WithWorkingDirectory(context.Background(), subDir)
	_, err = Solution(subExplicitCtx, "", reg, nil)
	require.ErrorIs(t, err, load.ErrNoSolutionFound)

	// Implicit working directory from subDir walks up to rootDir/actions.yaml.
	t.Chdir(subDir)
	resWalk, err := Solution(context.Background(), "", reg, nil)
	require.NoError(t, err)
	assert.Equal(t, actPath, resWalk.File)
	assert.True(t, resWalk.Passed(false))
}
