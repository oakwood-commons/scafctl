// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package bundler

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/action"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/spec"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func baseSolution() *solution.Solution {
	sol := &solution.Solution{}
	err := sol.UnmarshalFromBytes([]byte(`
apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: test-solution
  version: 1.0.0
spec:
  resolvers:
    rootResolver:
      resolve:
        with:
          - provider: parameter
            inputs:
              key: "env"
`))
	if err != nil {
		panic(fmt.Sprintf("failed to create base solution: %v", err))
	}
	return sol
}

func TestCompose_NoComposeFiles(t *testing.T) {
	sol := baseSolution()
	result, err := Compose(sol, "/tmp/bundle")
	require.NoError(t, err)
	assert.Same(t, sol, result, "should return the same solution when no compose files")
}

func TestCompose_NilSolution(t *testing.T) {
	_, err := Compose(nil, "/tmp/bundle")
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "solution is nil")
}

func TestCompose_MergesResolvers(t *testing.T) {
	sol := baseSolution()
	sol.Compose = []string{"resolvers.yaml"}
	readFile := func(path string) ([]byte, error) {
		if filepath.ToSlash(path) == "/tmp/bundle/resolvers.yaml" {
			return []byte(`
spec:
  resolvers:
    childResolver:
      resolve:
        with:
          - provider: cel
            inputs:
              expression: "'hello'"
`), nil
		}
		return nil, fmt.Errorf("file not found: %s", path)
	}
	result, err := Compose(sol, "/tmp/bundle", WithReadFileFunc(readFile))
	require.NoError(t, err)
	assert.Nil(t, result.Compose, "compose should be cleared after merging")
	assert.Contains(t, result.Spec.Resolvers, "rootResolver")
	assert.Contains(t, result.Spec.Resolvers, "childResolver")
}

func TestCompose_MergesActions(t *testing.T) {
	sol := baseSolution()
	sol.Compose = []string{"workflow.yaml"}
	readFile := func(path string) ([]byte, error) {
		if filepath.ToSlash(path) == "/tmp/bundle/workflow.yaml" {
			return []byte(`
spec:
  workflow:
    actions:
      deploy:
        provider: shell
        inputs:
          command: "echo deploy"
`), nil
		}
		return nil, fmt.Errorf("file not found: %s", path)
	}
	result, err := Compose(sol, "/tmp/bundle", WithReadFileFunc(readFile))
	require.NoError(t, err)
	require.NotNil(t, result.Spec.Workflow)
	assert.Contains(t, result.Spec.Workflow.Actions, "deploy")
}

func TestCompose_RejectsDuplicateResolvers(t *testing.T) {
	sol := baseSolution()
	sol.Compose = []string{"resolvers.yaml"}
	readFile := func(path string) ([]byte, error) {
		if filepath.ToSlash(path) == "/tmp/bundle/resolvers.yaml" {
			return []byte(`
spec:
  resolvers:
    rootResolver:
      resolve:
        with:
          - provider: cel
            inputs:
              expression: "'duplicate'"
`), nil
		}
		return nil, fmt.Errorf("file not found: %s", path)
	}
	_, err := Compose(sol, "/tmp/bundle", WithReadFileFunc(readFile))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "duplicate resolver")
	assert.Contains(t, err.Error(), "rootResolver")
}

func TestCompose_RejectsDuplicateActions(t *testing.T) {
	sol := baseSolution()
	sol.Compose = []string{"a.yaml", "b.yaml"}
	readFile := func(path string) ([]byte, error) {
		switch filepath.ToSlash(path) {
		case "/tmp/bundle/a.yaml":
			return []byte(`
spec:
  workflow:
    actions:
      deploy:
        provider: shell
        inputs:
          command: "echo a"
`), nil
		case "/tmp/bundle/b.yaml":
			return []byte(`
spec:
  workflow:
    actions:
      deploy:
        provider: shell
        inputs:
          command: "echo b"
`), nil
		}
		return nil, fmt.Errorf("file not found: %s", path)
	}
	_, err := Compose(sol, "/tmp/bundle", WithReadFileFunc(readFile))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "duplicate action")
	assert.Contains(t, err.Error(), "deploy")
}

func TestCompose_MergesIncludePatterns(t *testing.T) {
	sol := baseSolution()
	sol.Bundle.Include = []string{"templates/*.tmpl"}
	sol.Compose = []string{"extra.yaml"}
	readFile := func(path string) ([]byte, error) {
		if filepath.ToSlash(path) == "/tmp/bundle/extra.yaml" {
			return []byte(`
bundle:
  include:
    - configs/*.yaml
    - templates/*.tmpl
`), nil
		}
		return nil, fmt.Errorf("file not found: %s", path)
	}
	result, err := Compose(sol, "/tmp/bundle", WithReadFileFunc(readFile))
	require.NoError(t, err)
	assert.Equal(t, []string{"templates/*.tmpl", "configs/*.yaml"}, result.Bundle.Include)
}

func TestCompose_CircularReferenceDetection(t *testing.T) {
	sol := baseSolution()
	sol.SetPath("/tmp/bundle/solution.yaml")
	sol.Compose = []string{"solution.yaml"}
	readFile := func(_ string) ([]byte, error) {
		return []byte(`
spec:
  resolvers: {}
`), nil
	}
	_, err := Compose(sol, "/tmp/bundle", WithReadFileFunc(readFile))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "circular compose reference")
}

func TestCompose_FileReadError(t *testing.T) {
	sol := baseSolution()
	sol.Compose = []string{"missing.yaml"}
	readFile := func(_ string) ([]byte, error) {
		return nil, fmt.Errorf("file not found")
	}
	_, err := Compose(sol, "/tmp/bundle", WithReadFileFunc(readFile))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to read composed file")
}

func TestCompose_InvalidYAML(t *testing.T) {
	sol := baseSolution()
	sol.Compose = []string{"bad.yaml"}
	readFile := func(_ string) ([]byte, error) {
		return []byte("{{{{invalid yaml"), nil
	}
	_, err := Compose(sol, "/tmp/bundle", WithReadFileFunc(readFile))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to parse composed file")
}

func TestCompose_MultipleFiles(t *testing.T) {
	sol := baseSolution()
	sol.Compose = []string{"resolvers.yaml", "workflow.yaml"}
	readFile := func(path string) ([]byte, error) {
		switch filepath.ToSlash(path) {
		case "/tmp/bundle/resolvers.yaml":
			return []byte(`
spec:
  resolvers:
    extraResolver:
      resolve:
        with:
          - provider: cel
            inputs:
              expression: "'value'"
`), nil
		case "/tmp/bundle/workflow.yaml":
			return []byte(`
spec:
  workflow:
    actions:
      build:
        provider: shell
        inputs:
          command: "make build"
`), nil
		}
		return nil, fmt.Errorf("file not found: %s", path)
	}
	result, err := Compose(sol, "/tmp/bundle", WithReadFileFunc(readFile))
	require.NoError(t, err)
	assert.Contains(t, result.Spec.Resolvers, "rootResolver")
	assert.Contains(t, result.Spec.Resolvers, "extraResolver")
	assert.Contains(t, result.Spec.Workflow.Actions, "build")
}

func TestCompose_MergesAndDetectsDefaultOutputDirConflict(t *testing.T) {
	t.Run("merges defaultOutputDir from composed file", func(t *testing.T) {
		sol := baseSolution()
		sol.Compose = []string{"wf.yaml"}
		readFile := func(path string) ([]byte, error) {
			if filepath.ToSlash(path) == "/tmp/bundle/wf.yaml" {
				return []byte(`
spec:
  workflow:
    defaultOutputDir: ./generated
    actions:
      build:
        provider: message
        inputs:
          message: ok
`), nil
			}
			return nil, fmt.Errorf("file not found: %s", path)
		}
		result, err := Compose(sol, "/tmp/bundle", WithReadFileFunc(readFile))
		require.NoError(t, err)
		require.NotNil(t, result.Spec.Workflow.DefaultOutputDir)
		assert.Equal(t, "./generated", result.Spec.Workflow.DefaultOutputDir.Literal)
	})

	t.Run("rejects duplicate defaultOutputDir across root and composed file", func(t *testing.T) {
		sol := baseSolution()
		sol.Spec.Workflow = &action.Workflow{
			DefaultOutputDir: &spec.ValueRef{Literal: "./root-out"},
		}
		sol.Compose = []string{"wf.yaml"}
		readFile := func(path string) ([]byte, error) {
			if filepath.ToSlash(path) == "/tmp/bundle/wf.yaml" {
				return []byte(`
spec:
  workflow:
    defaultOutputDir: ./part-out
`), nil
			}
			return nil, fmt.Errorf("file not found: %s", path)
		}
		_, err := Compose(sol, "/tmp/bundle", WithReadFileFunc(readFile))
		require.Error(t, err)
		assert.Contains(t, err.Error(), "duplicate workflow.defaultOutputDir")
	})
}

func TestCompose_DoesNotModifyOriginal(t *testing.T) {
	sol := baseSolution()
	sol.Compose = []string{"resolvers.yaml"}
	originalResolverCount := len(sol.Spec.Resolvers)
	readFile := func(path string) ([]byte, error) {
		if filepath.ToSlash(path) == "/tmp/bundle/resolvers.yaml" {
			return []byte(`
spec:
  resolvers:
    newResolver:
      resolve:
        with:
          - provider: cel
            inputs:
              expression: "'new'"
`), nil
		}
		return nil, fmt.Errorf("file not found: %s", path)
	}
	result, err := Compose(sol, "/tmp/bundle", WithReadFileFunc(readFile))
	require.NoError(t, err)
	// Original should be unchanged
	assert.Len(t, sol.Spec.Resolvers, originalResolverCount)
	assert.NotNil(t, sol.Compose, "original compose should be preserved")
	// Result should have both
	assert.Len(t, result.Spec.Resolvers, originalResolverCount+1)
	assert.Nil(t, result.Compose, "result compose should be cleared")
}

// TestCompose_PreservesRawContent verifies that composing preserves the
// source's original authored bytes in the result's RawContent, rather than
// regenerating them from the typed struct. The struct round-trip in
// deepCopySolution would otherwise materialize zero-value fields (e.g. an
// action's empty name) that were never in the user's file, poisoning
// schema-lint with false positives like the spec.workflow.actions.name
// pattern violation. Regression test for the compose lint false positive.
func TestCompose_PreservesRawContent(t *testing.T) {
	// A solution whose action name is only a map key (never authored inline),
	// so a struct->YAML round-trip would emit `name: ""`.
	src := []byte(`apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: test-solution
spec:
  workflow:
    actions:
      greet:
        description: Say hello
        provider: message
        inputs:
          message: hello
`)
	sol := &solution.Solution{}
	require.NoError(t, sol.UnmarshalFromBytes(src))
	sol.Compose = []string{"tests.yaml"}

	readFile := func(path string) ([]byte, error) {
		if filepath.ToSlash(path) == "/tmp/bundle/tests.yaml" {
			return []byte(`
spec:
  testing:
    cases:
      basic:
        description: basic test
        command: [run, resolver]
        exitCode: 0
`), nil
		}
		return nil, fmt.Errorf("file not found: %s", path)
	}

	result, err := Compose(sol, "/tmp/bundle", WithReadFileFunc(readFile))
	require.NoError(t, err)

	raw := string(result.RawContent())
	// The authored bytes must be preserved verbatim -- no injected empty name.
	assert.NotContains(t, raw, `name: ""`,
		"compose must not inject an empty action name into RawContent")
	assert.Equal(t, string(src), raw,
		"composed RawContent must equal the source's authored bytes")
	// The merge itself must still have happened on the typed struct.
	assert.NotNil(t, result.Spec.Testing, "composed tests should be merged into the struct")

	// rawContent and the source map must stay consistent: the composed result's
	// source map must be the source's map (built from the authored bytes), not
	// one derived from the round-tripped struct. Both non-nil here since the
	// source was parsed from bytes.
	require.NotNil(t, sol.SourceMap(), "source solution should have a source map")
	assert.Same(t, sol.SourceMap(), result.SourceMap(),
		"composed result must reuse the source's source map to stay consistent with restored rawContent")
}

// TestCompose_PreservesRawContent_ComposedAction verifies the exact contract the
// fix depends on when the COMPOSED part (not the primary) contributes a workflow
// action: the result's RawContent stays byte-identical to the primary's authored
// source (so it carries no injected empty name and none of the composed action),
// while the composed action is nonetheless merged into the typed struct.
func TestCompose_PreservesRawContent_ComposedAction(t *testing.T) {
	src := []byte(`apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: test-solution
spec:
  workflow:
    actions:
      greet:
        description: Say hello
        provider: message
        inputs:
          message: hello
`)
	sol := &solution.Solution{}
	require.NoError(t, sol.UnmarshalFromBytes(src))
	sol.Compose = []string{"more-actions.yaml"}

	readFile := func(path string) ([]byte, error) {
		if filepath.ToSlash(path) == "/tmp/bundle/more-actions.yaml" {
			return []byte(`
spec:
  workflow:
    actions:
      farewell:
        description: Say goodbye
        provider: message
        inputs:
          message: bye
`), nil
		}
		return nil, fmt.Errorf("file not found: %s", path)
	}

	result, err := Compose(sol, "/tmp/bundle", WithReadFileFunc(readFile))
	require.NoError(t, err)

	raw := string(result.RawContent())
	// RawContent is the primary's authored bytes verbatim: no injected empty
	// name, and no trace of the composed action.
	assert.Equal(t, string(src), raw,
		"composed RawContent must equal the primary source, not the merged struct")
	assert.NotContains(t, raw, `name: ""`, "no injected empty action name")
	assert.NotContains(t, raw, "farewell",
		"composed-in action must not appear in the primary's RawContent")
	// But the merge landed on the typed struct: both actions present.
	require.NotNil(t, result.Spec.Workflow)
	assert.Contains(t, result.Spec.Workflow.Actions, "greet")
	assert.Contains(t, result.Spec.Workflow.Actions, "farewell",
		"composed action must be merged into the typed struct")
}

func TestCompose_MergesTests(t *testing.T) {
	sol := baseSolution()
	sol.Compose = []string{"tests.yaml"}
	readFile := func(path string) ([]byte, error) {
		if filepath.ToSlash(path) == "/tmp/bundle/tests.yaml" {
			return []byte(`
spec:
  testing:
    cases:
      render-test:
        description: "Test rendering"
        command:
          - render
          - solution
        assertions:
          - contains: "hello"
`), nil
		}
		return nil, fmt.Errorf("file not found: %s", path)
	}
	result, err := Compose(sol, "/tmp/bundle", WithReadFileFunc(readFile))
	require.NoError(t, err)
	require.Contains(t, result.Spec.Testing.Cases, "render-test")
	assert.Equal(t, "Test rendering", result.Spec.Testing.Cases["render-test"].Description)
	assert.Equal(t, "render-test", result.Spec.Testing.Cases["render-test"].Name)
}

func TestCompose_MergesTestsFromMultipleFiles(t *testing.T) {
	sol := baseSolution()
	sol.Compose = []string{"tests-a.yaml", "tests-b.yaml"}
	readFile := func(path string) ([]byte, error) {
		switch filepath.ToSlash(path) {
		case "/tmp/bundle/tests-a.yaml":
			return []byte(`
spec:
  testing:
    cases:
      test-a:
        description: "Test A"
        command: [render, solution]
        assertions:
          - contains: "a"
`), nil
		case "/tmp/bundle/tests-b.yaml":
			return []byte(`
spec:
  testing:
    cases:
      test-b:
        description: "Test B"
        command: [render, solution]
        assertions:
          - contains: "b"
`), nil
		}
		return nil, fmt.Errorf("file not found: %s", path)
	}
	result, err := Compose(sol, "/tmp/bundle", WithReadFileFunc(readFile))
	require.NoError(t, err)
	assert.Contains(t, result.Spec.Testing.Cases, "test-a")
	assert.Contains(t, result.Spec.Testing.Cases, "test-b")
}

func TestCompose_RejectsDuplicateTests(t *testing.T) {
	sol := baseSolution()
	sol.Compose = []string{"tests-a.yaml", "tests-b.yaml"}
	readFile := func(path string) ([]byte, error) {
		switch filepath.ToSlash(path) {
		case "/tmp/bundle/tests-a.yaml":
			return []byte(`
spec:
  testing:
    cases:
      same-test:
        description: "First"
        command: [render, solution]
        assertions:
          - contains: "a"
`), nil
		case "/tmp/bundle/tests-b.yaml":
			return []byte(`
spec:
  testing:
    cases:
      same-test:
        description: "Second"
        command: [render, solution]
        assertions:
          - contains: "b"
`), nil
		}
		return nil, fmt.Errorf("file not found: %s", path)
	}
	_, err := Compose(sol, "/tmp/bundle", WithReadFileFunc(readFile))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "duplicate test")
	assert.Contains(t, err.Error(), "same-test")
}

func TestCompose_MergesTestConfig_SkipBuiltins_TrueWins(t *testing.T) {
	sol := baseSolution()
	sol.Compose = []string{"a.yaml", "b.yaml"}
	readFile := func(path string) ([]byte, error) {
		switch filepath.ToSlash(path) {
		case "/tmp/bundle/a.yaml":
			return []byte(`
spec:
  testing:
    config:
      skipBuiltins: false
`), nil
		case "/tmp/bundle/b.yaml":
			return []byte(`
spec:
  testing:
    config:
      skipBuiltins: true
`), nil
		}
		return nil, fmt.Errorf("file not found: %s", path)
	}
	result, err := Compose(sol, "/tmp/bundle", WithReadFileFunc(readFile))
	require.NoError(t, err)
	require.NotNil(t, result.Spec.Testing)
	require.NotNil(t, result.Spec.Testing.Config)
	assert.True(t, result.Spec.Testing.Config.SkipBuiltins.All)
}

func TestCompose_MergesTestConfig_SkipBuiltins_UnionNames(t *testing.T) {
	sol := baseSolution()
	sol.Compose = []string{"a.yaml", "b.yaml"}
	readFile := func(path string) ([]byte, error) {
		switch filepath.ToSlash(path) {
		case "/tmp/bundle/a.yaml":
			return []byte(`
spec:
  testing:
    config:
      skipBuiltins:
        - lint
`), nil
		case "/tmp/bundle/b.yaml":
			return []byte(`
spec:
  testing:
    config:
      skipBuiltins:
        - parse
        - lint
`), nil
		}
		return nil, fmt.Errorf("file not found: %s", path)
	}
	result, err := Compose(sol, "/tmp/bundle", WithReadFileFunc(readFile))
	require.NoError(t, err)
	require.NotNil(t, result.Spec.Testing)
	require.NotNil(t, result.Spec.Testing.Config)
	assert.False(t, result.Spec.Testing.Config.SkipBuiltins.All)
	assert.ElementsMatch(t, []string{"lint", "parse"}, result.Spec.Testing.Config.SkipBuiltins.Names)
}

func TestCompose_MergesTestConfig_Setup_Appended(t *testing.T) {
	sol := baseSolution()
	sol.Compose = []string{"a.yaml", "b.yaml"}
	readFile := func(path string) ([]byte, error) {
		switch filepath.ToSlash(path) {
		case "/tmp/bundle/a.yaml":
			return []byte(`
spec:
  testing:
    config:
      setup:
        - command: "echo first"
`), nil
		case "/tmp/bundle/b.yaml":
			return []byte(`
spec:
  testing:
    config:
      setup:
        - command: "echo second"
`), nil
		}
		return nil, fmt.Errorf("file not found: %s", path)
	}
	result, err := Compose(sol, "/tmp/bundle", WithReadFileFunc(readFile))
	require.NoError(t, err)
	require.NotNil(t, result.Spec.Testing)
	require.NotNil(t, result.Spec.Testing.Config)
	require.Len(t, result.Spec.Testing.Config.Setup, 2)
	assert.Equal(t, "echo first", result.Spec.Testing.Config.Setup[0].Command)
	assert.Equal(t, "echo second", result.Spec.Testing.Config.Setup[1].Command)
}

func TestCompose_MergesTestConfig_Cleanup_Appended(t *testing.T) {
	sol := baseSolution()
	sol.Compose = []string{"a.yaml", "b.yaml"}
	readFile := func(path string) ([]byte, error) {
		switch filepath.ToSlash(path) {
		case "/tmp/bundle/a.yaml":
			return []byte(`
spec:
  testing:
    config:
      cleanup:
        - command: "echo cleanup-first"
`), nil
		case "/tmp/bundle/b.yaml":
			return []byte(`
spec:
  testing:
    config:
      cleanup:
        - command: "echo cleanup-second"
`), nil
		}
		return nil, fmt.Errorf("file not found: %s", path)
	}
	result, err := Compose(sol, "/tmp/bundle", WithReadFileFunc(readFile))
	require.NoError(t, err)
	require.NotNil(t, result.Spec.Testing)
	require.NotNil(t, result.Spec.Testing.Config)
	require.Len(t, result.Spec.Testing.Config.Cleanup, 2)
	assert.Equal(t, "echo cleanup-first", result.Spec.Testing.Config.Cleanup[0].Command)
	assert.Equal(t, "echo cleanup-second", result.Spec.Testing.Config.Cleanup[1].Command)
}

func TestCompose_MergesTestConfig_Env_LastWins(t *testing.T) {
	sol := baseSolution()
	sol.Compose = []string{"a.yaml", "b.yaml"}
	readFile := func(path string) ([]byte, error) {
		switch filepath.ToSlash(path) {
		case "/tmp/bundle/a.yaml":
			return []byte(`
spec:
  testing:
    config:
      env:
        KEY1: "from-a"
        SHARED: "from-a"
`), nil
		case "/tmp/bundle/b.yaml":
			return []byte(`
spec:
  testing:
    config:
      env:
        KEY2: "from-b"
        SHARED: "from-b"
`), nil
		}
		return nil, fmt.Errorf("file not found: %s", path)
	}
	result, err := Compose(sol, "/tmp/bundle", WithReadFileFunc(readFile))
	require.NoError(t, err)
	require.NotNil(t, result.Spec.Testing)
	require.NotNil(t, result.Spec.Testing.Config)
	assert.Equal(t, "from-a", result.Spec.Testing.Config.Env["KEY1"])
	assert.Equal(t, "from-b", result.Spec.Testing.Config.Env["KEY2"])
	assert.Equal(t, "from-b", result.Spec.Testing.Config.Env["SHARED"])
}

func TestCompose_MergesTestConfig_Files_DedupFirstSeen(t *testing.T) {
	sol := baseSolution()
	sol.Compose = []string{"a.yaml", "b.yaml"}
	readFile := func(path string) ([]byte, error) {
		switch filepath.ToSlash(path) {
		case "/tmp/bundle/a.yaml":
			return []byte(`
spec:
  testing:
    config:
      files:
        - shared/a.txt
`), nil
		case "/tmp/bundle/b.yaml":
			return []byte(`
spec:
  testing:
    config:
      files:
        - shared/b.txt
        - shared/a.txt
`), nil
		}
		return nil, fmt.Errorf("file not found: %s", path)
	}
	result, err := Compose(sol, "/tmp/bundle", WithReadFileFunc(readFile))
	require.NoError(t, err)
	require.NotNil(t, result.Spec.Testing)
	require.NotNil(t, result.Spec.Testing.Config)
	assert.Equal(t, []string{"shared/a.txt", "shared/b.txt"}, result.Spec.Testing.Config.Files)
}

func TestCompose_MergesTestConfig_Services_Appended(t *testing.T) {
	sol := baseSolution()
	sol.Compose = []string{"a.yaml", "b.yaml"}
	readFile := func(path string) ([]byte, error) {
		switch filepath.ToSlash(path) {
		case "/tmp/bundle/a.yaml":
			return []byte(`
spec:
  testing:
    config:
      services:
        - name: svc-a
          type: http
`), nil
		case "/tmp/bundle/b.yaml":
			return []byte(`
spec:
  testing:
    config:
      services:
        - name: svc-b
          type: http
`), nil
		}
		return nil, fmt.Errorf("file not found: %s", path)
	}
	result, err := Compose(sol, "/tmp/bundle", WithReadFileFunc(readFile))
	require.NoError(t, err)
	require.NotNil(t, result.Spec.Testing)
	require.NotNil(t, result.Spec.Testing.Config)
	names := make([]string, len(result.Spec.Testing.Config.Services))
	for i, s := range result.Spec.Testing.Config.Services {
		names[i] = s.Name
	}
	assert.Equal(t, []string{"svc-a", "svc-b"}, names)
}

func TestCompose_MergesTestConfig_Services_RejectsDuplicateName(t *testing.T) {
	sol := baseSolution()
	sol.Compose = []string{"a.yaml", "b.yaml"}
	readFile := func(path string) ([]byte, error) {
		switch filepath.ToSlash(path) {
		case "/tmp/bundle/a.yaml":
			return []byte(`
spec:
  testing:
    config:
      services:
        - name: svc-shared
          type: http
`), nil
		case "/tmp/bundle/b.yaml":
			return []byte(`
spec:
  testing:
    config:
      services:
        - name: svc-shared
          type: http
`), nil
		}
		return nil, fmt.Errorf("file not found: %s", path)
	}
	_, err := Compose(sol, "/tmp/bundle", WithReadFileFunc(readFile))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "duplicate test service")
	assert.Contains(t, err.Error(), "svc-shared")
}

func TestCompose_SolutionWithInlineTests_PreservedAfterCompose(t *testing.T) {
	sol := baseSolution()
	sol.Compose = []string{"extra.yaml"}
	// Manually set some inline tests on the root solution
	// This verifies backward compat — solutions without tests still work
	readFile := func(path string) ([]byte, error) {
		if filepath.ToSlash(path) == "/tmp/bundle/extra.yaml" {
			return []byte(`
spec:
  resolvers:
    newResolver:
      resolve:
        with:
          - provider: cel
            inputs:
              expression: "'value'"
`), nil
		}
		return nil, fmt.Errorf("file not found: %s", path)
	}
	result, err := Compose(sol, "/tmp/bundle", WithReadFileFunc(readFile))
	require.NoError(t, err)
	// Tests should remain nil since nothing defined them
	assert.Nil(t, result.Spec.Testing)
}

func TestCompose_TestConfigNil_WhenNoTestConfigDefined(t *testing.T) {
	sol := baseSolution()
	sol.Compose = []string{"resolvers.yaml"}
	readFile := func(path string) ([]byte, error) {
		if filepath.ToSlash(path) == "/tmp/bundle/resolvers.yaml" {
			return []byte(`
spec:
  resolvers:
    newResolver:
      resolve:
        with:
          - provider: cel
            inputs:
              expression: "'value'"
`), nil
		}
		return nil, fmt.Errorf("file not found: %s", path)
	}
	result, err := Compose(sol, "/tmp/bundle", WithReadFileFunc(readFile))
	require.NoError(t, err)
	assert.Nil(t, result.Spec.Testing)
}

func TestIsLocalFilePath(t *testing.T) {
	assert.True(t, IsLocalFilePath("./templates/file.txt"))
	assert.True(t, IsLocalFilePath("relative/path"))
	assert.False(t, IsLocalFilePath(""))
	assert.False(t, IsLocalFilePath("https://example.com/file"))
	assert.False(t, IsLocalFilePath("oci://registry/repo@sha256:abc"))
	assert.False(t, IsLocalFilePath("name@1.2.3"))
	assert.False(t, IsLocalFilePath("/absolute/path"))
	assert.False(t, IsLocalFilePath("C:foo"), "Windows drive-relative path should not be local")
	assert.False(t, IsLocalFilePath("D:dir/file"), "Windows drive-relative path should not be local")
}

func TestExtractResolverName(t *testing.T) {
	assert.Equal(t, "myResolver", ExtractResolverName("myResolver.result"))
	assert.Equal(t, "myResolver", ExtractResolverName("myResolver.nested.field"))
	assert.Equal(t, "standalone", ExtractResolverName("standalone"))
}

func TestCompose_AttachesComposedPartsAndPreservesPrimaryInvariants(t *testing.T) {
	primaryBytes := []byte(`apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: test-solution
  version: 1.0.0
compose:
  - parts/resolvers.yaml
  - parts/empty-comments.yaml
spec:
  resolvers:
    rootResolver:
      resolve:
        with:
          - provider: static
            inputs:
              value: root
`)
	sol := &solution.Solution{}
	sol.SetPath("/tmp/bundle/solution.yaml")
	require.NoError(t, sol.UnmarshalFromBytes(primaryBytes))
	origSM := sol.SourceMap()
	require.NotNil(t, origSM)

	resolversPart := []byte(`spec:
  resolvers:
    childResolver:
      resolve:
        with:
          - provider: static
            inputs:
              value: child
`)
	commentsPart := []byte("# comment-only partial\n")

	readFile := func(path string) ([]byte, error) {
		switch filepath.ToSlash(path) {
		case "/tmp/bundle/parts/resolvers.yaml":
			return resolversPart, nil
		case "/tmp/bundle/parts/empty-comments.yaml":
			return commentsPart, nil
		default:
			return nil, fmt.Errorf("file not found: %s", path)
		}
	}

	result, err := Compose(sol, "/tmp/bundle", WithReadFileFunc(readFile))
	require.NoError(t, err)

	// Original solution is untouched.
	assert.Nil(t, sol.ComposedParts())

	// Primary RawContent and SourceMap pointer are preserved untouched on result.
	assert.Equal(t, string(primaryBytes), string(result.RawContent()))
	assert.Same(t, origSM, result.SourceMap())
	_, inPrimarySM := result.SourceMap().Get("spec.resolvers.childResolver")
	assert.False(t, inPrimarySM, "composed resolver must not pollute primary SourceMap")

	// ComposedParts carry each fragment's cleaned path, raw bytes, and SourceMap.
	parts := result.ComposedParts()
	require.Len(t, parts, 2)

	assert.Equal(t, filepath.Clean("/tmp/bundle/parts/resolvers.yaml"), parts[0].Path)
	assert.Equal(t, string(resolversPart), string(parts[0].RawContent))
	require.NotNil(t, parts[0].SourceMap)
	pos, ok := parts[0].SourceMap.Get("spec.resolvers.childResolver")
	require.True(t, ok)
	assert.Equal(t, 3, pos.Line)
	assert.Equal(t, filepath.Clean("/tmp/bundle/parts/resolvers.yaml"), pos.File)

	assert.Equal(t, filepath.Clean("/tmp/bundle/parts/empty-comments.yaml"), parts[1].Path)
	assert.Equal(t, string(commentsPart), string(parts[1].RawContent))

	// deepCopySolution preserves existing ComposedParts.
	cp, err := deepCopySolution(result)
	require.NoError(t, err)
	require.Len(t, cp.ComposedParts(), 2)
	assert.Equal(t, parts[0].Path, cp.ComposedParts()[0].Path)
}

func TestCompose_RejectsPathTraversalAndOutsideSymlinks(t *testing.T) {
	t.Run("rejects absolute and parent-escaping paths", func(t *testing.T) {
		for _, bad := range []string{"../secret.yaml", "/etc/passwd", "parts/../../outside.yaml", "   "} {
			sol := baseSolution()
			sol.Compose = []string{bad}
			_, err := Compose(sol, "/tmp/bundle")
			require.Error(t, err, "expected error for compose path %q", bad)
		}
	})

	t.Run("rejects symlink escaping solution directory", func(t *testing.T) {
		outer := t.TempDir()
		bundleDir := filepath.Join(outer, "bundle")
		require.NoError(t, os.MkdirAll(bundleDir, 0o700))

		outsideFile := filepath.Join(outer, "outside.yaml")
		require.NoError(t, os.WriteFile(outsideFile, []byte("spec:\n  resolvers: {}\n"), 0o600))

		escapeLink := filepath.Join(bundleDir, "escape.yaml")
		if err := os.Symlink(outsideFile, escapeLink); err != nil {
			t.Skipf("symlinks unsupported: %v", err)
		}

		sol := baseSolution()
		sol.SetPath(filepath.Join(bundleDir, "solution.yaml"))
		sol.Compose = []string{"escape.yaml"}

		_, err := Compose(sol, bundleDir)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "escapes solution directory")
	})

	t.Run("allows composed target when bundleRoot is filesystem root", func(t *testing.T) {
		rootPath := string(filepath.Separator)
		if vol := filepath.VolumeName(t.TempDir()); vol != "" {
			rootPath = vol + string(filepath.Separator)
		}

		// Exercise the live EvalSymlinks branch against a real file beneath rootPath.
		tmpDir := t.TempDir()
		existingFile := filepath.Join(tmpDir, "part.yaml")
		require.NoError(t, os.WriteFile(existingFile, []byte("spec:\n  resolvers: {}\n"), 0o600))

		relFromRoot, err := filepath.Rel(rootPath, existingFile)
		require.NoError(t, err)
		require.NoError(t, verifyComposeTargetWithinRoot(rootPath, existingFile, relFromRoot))
	})
}
