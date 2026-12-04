// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package bundler

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/oakwood-commons/scafctl/pkg/celexp"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/spec"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const solDepsHeader = `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: parent
  version: 1.0.0
`

func parseSolDeps(t *testing.T, body string) *solution.Solution {
	t.Helper()
	sol := &solution.Solution{}
	require.NoError(t, sol.UnmarshalFromBytes([]byte(solDepsHeader+body)))
	return sol
}

func depErrors(t *testing.T, err error) []*SolutionDepError {
	t.Helper()
	require.Error(t, err)
	joined, ok := err.(interface{ Unwrap() []error })
	require.True(t, ok, "expected a joined error, got %T", err)
	errs := joined.Unwrap()
	out := make([]*SolutionDepError, 0, len(errs))
	for _, e := range errs {
		var de *SolutionDepError
		require.ErrorAs(t, e, &de)
		out = append(out, de)
	}
	return out
}

func TestCollectSolutionRefs_Locations(t *testing.T) {
	sol := parseSolDeps(t, `
spec:
  calls:
    run-child:
      provider: solution
      inputs:
        source: from-call
    other:
      provider: static
      inputs:
        value: x
  resolvers:
    a:
      resolve:
        with:
          - provider: static
            inputs:
              value: x
          - provider: solution
            inputs:
              source: from-resolve
      transform:
        with:
          - provider: solution
            inputs:
              source: from-transform
      validate:
        with:
          - provider: solution
            inputs:
              source: from-validate
            message: bad
  workflow:
    actions:
      each:
        provider: solution
        forEach:
          in:
            expr: "[1, 2, 3]"
        inputs:
          source: from-foreach
      via-call:
        call: run-child
    finally:
      cleanup:
        provider: solution
        inputs:
          source: from-finally
`)

	refs := CollectSolutionRefs(sol)
	got := make(map[string]string, len(refs))
	for _, r := range refs {
		require.Nil(t, r.Err, r.Path)
		got[r.Path] = r.Alias
	}
	assert.Equal(t, map[string]string{
		"spec.calls.run-child":               "from-call",
		"spec.resolvers.a.resolve.with[1]":   "from-resolve",
		"spec.resolvers.a.transform.with[0]": "from-transform",
		"spec.resolvers.a.validate.with[0]":  "from-validate",
		"spec.workflow.actions.each":         "from-foreach",
		"spec.workflow.finally.cleanup":      "from-finally",
	}, got)
	assert.Equal(t, "spec.calls.run-child", refs[0].Path, "calls are walked first")
}

func TestCollectSolutionRefs_SourceValues(t *testing.T) {
	secret := "s"
	celExpr := celexp.Expression("'a'")
	expr := spec.ValueRef{Expr: &celExpr}

	tests := []struct {
		name       string
		value      *spec.ValueRef
		wantRef    bool
		wantAlias  string
		wantDyn    bool
		wantErrMsg string
		wantHint   []string
	}{
		{name: "missing", value: nil},
		{name: "null literal", value: &spec.ValueRef{}},
		{name: "alias", value: &spec.ValueRef{Literal: "greeter"}, wantRef: true, wantAlias: "greeter"},
		{name: "expr is dynamic", value: &expr, wantRef: true, wantDyn: true},
		{name: "rslvr is dynamic", value: &spec.ValueRef{Resolver: &secret}, wantRef: true, wantDyn: true},
		{name: "secret", value: &spec.ValueRef{Secret: &secret}, wantRef: true, wantErrMsg: "not a secret or token"},
		{name: "token", value: &spec.ValueRef{Token: &spec.TokenRef{}}, wantRef: true, wantErrMsg: "not a secret or token"},
		{name: "non-string", value: &spec.ValueRef{Literal: 42}, wantRef: true, wantErrMsg: "source must be a string alias"},
		{name: "empty string", value: &spec.ValueRef{Literal: ""}, wantRef: true, wantErrMsg: "must not be empty"},
		{name: "invalid alias", value: &spec.ValueRef{Literal: "My_Child"}, wantRef: true, wantErrMsg: `"My_Child" is not a valid alias`},
		{name: "malformed ref", value: &spec.ValueRef{Literal: "a@"}, wantRef: true, wantErrMsg: `"a@" is not an alias`},
		{
			name: "local file", value: &spec.ValueRef{Literal: "./children/helper.yaml"}, wantRef: true,
			wantErrMsg: `"./children/helper.yaml" is a path, not an alias`,
			wantHint:   []string{"- name: helper", `path: "./children/helper.yaml"`, "source: helper"},
		},
		{
			name: "discovery file name uses directory", value: &spec.ValueRef{Literal: "./children/My Helper/solution.yaml"}, wantRef: true,
			wantErrMsg: "is a path",
			wantHint:   []string{"- name: my-helper", "source: my-helper"},
		},
		{
			name: "root discovery file falls back", value: &spec.ValueRef{Literal: "./solution.yaml"}, wantRef: true,
			wantErrMsg: "is a path",
			wantHint:   []string{"- name: child"},
		},
		{
			name: "versioned name", value: &spec.ValueRef{Literal: "greeter@^1.0.0"}, wantRef: true,
			wantErrMsg: "is a versioned name",
			wantHint:   []string{"- name: greeter", `version: "^1.0.0"`, "source: greeter"},
		},
		{
			name: "oci ref", value: &spec.ValueRef{Literal: "oci://ghcr.io/org/solutions/Child_Greeter@1.2.0"}, wantRef: true,
			wantErrMsg: "is a registry reference",
			wantHint:   []string{"- name: child-greeter", `version: "1.2.0"`, `registry: "ghcr.io/org/solutions"`, `artifact: "Child_Greeter"`},
		},
		{
			name: "registry ref with tag", value: &spec.ValueRef{Literal: "localhost:5000/team/greeter:2.0.0"}, wantRef: true,
			wantErrMsg: "is a registry reference",
			wantHint:   []string{"- name: greeter", `version: "2.0.0"`, `registry: "localhost:5000/team"`},
		},
		{
			name: "url", value: &spec.ValueRef{Literal: "https://example.com/child.yaml"}, wantRef: true,
			wantErrMsg: "is a URL",
			wantHint:   []string{"URLs are not supported"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ref, ok := readSolutionSource("p", tt.value, "mycli")
			assert.Equal(t, tt.wantRef, ok)
			if !ok {
				return
			}
			assert.Equal(t, tt.wantAlias, ref.Alias)
			assert.Equal(t, tt.wantDyn, ref.Dynamic)
			if tt.wantErrMsg == "" {
				assert.Nil(t, ref.Err)
				return
			}
			require.NotNil(t, ref.Err)
			assert.ErrorIs(t, ref.Err, ErrInvalidSolutionSourceRef)
			assert.Contains(t, ref.Err.Msg, tt.wantErrMsg)
			for _, h := range tt.wantHint {
				assert.Contains(t, ref.Err.Hint, h)
			}
		})
	}
}

func TestCollectSolutionRefs_RegistryHintOmitsMatchingArtifact(t *testing.T) {
	ref, ok := readSolutionSource("p", &spec.ValueRef{Literal: "ghcr.io/org/greeter@sha256:abc"}, "mycli")
	require.True(t, ok)
	require.NotNil(t, ref.Err)
	assert.NotContains(t, ref.Err.Hint, "artifact:")
	assert.NotContains(t, ref.Err.Hint, "version:", "a digest has no declared equivalent")
}

func TestCollectSolutionRefs_EmbedderDiscoveryName(t *testing.T) {
	ref, ok := readSolutionSource("p", &spec.ValueRef{Literal: "./kids/helper/mycli.yaml"}, "mycli")
	require.True(t, ok)
	require.NotNil(t, ref.Err)
	assert.Contains(t, ref.Err.Hint, "- name: helper")
}

func TestSolutionDepError_Error(t *testing.T) {
	e := &SolutionDepError{Path: "p", Kind: ErrUndeclaredSolution, Msg: "m"}
	assert.Equal(t, "p: m", e.Error())
	e.Hint = "h"
	assert.Equal(t, "p: m\nh", e.Error())
	assert.ErrorIs(t, e, ErrUndeclaredSolution)
}

func TestSolutionDepErrors_Error(t *testing.T) {
	err := joinSolutionDepErrors([]error{
		&SolutionDepError{Path: "a", Kind: ErrUndeclaredSolution, Msg: "m1"},
		&SolutionDepError{Path: "b", Kind: ErrUndeclaredSolution, Msg: "m2", Hint: "h2"},
		&SolutionDepError{Path: "c", Kind: ErrInvalidSolutionDependency, Msg: "m3"},
	})
	assert.Equal(t, "a: m1\nb: m2\nh2\n\nc: m3", err.Error())
	assert.ErrorIs(t, err, ErrInvalidSolutionDependency)
	assert.NoError(t, joinSolutionDepErrors(nil))
}

func TestSolutionDepOrigin_String(t *testing.T) {
	assert.Equal(t, "short-name", OriginShortName.String())
	assert.Equal(t, "registry", OriginRegistry.String())
	assert.Equal(t, "built", OriginBuilt.String())
	assert.Equal(t, "path", OriginPath.String())
}

func TestMatchSolutionDeps_Declarations(t *testing.T) {
	tests := []struct {
		name    string
		deps    []solution.SubSolution
		wantErr []string
	}{
		{name: "short name", deps: []solution.SubSolution{{Name: "greeter", Version: "^1.0.0"}}},
		{name: "latest version", deps: []solution.SubSolution{{Name: "greeter", Version: "Latest"}}},
		{name: "registry with artifact", deps: []solution.SubSolution{{Name: "greeter", Source: &solution.DependencySource{Registry: "ghcr.io/org", Artifact: "x"}}}},
		{name: "built", deps: []solution.SubSolution{{Name: "greeter", Version: "1.0.0", Source: &solution.DependencySource{Built: true}}}},
		{name: "path", deps: []solution.SubSolution{{Name: "greeter", Source: &solution.DependencySource{Path: "./c.yaml"}}}},
		{name: "name required", deps: []solution.SubSolution{{}}, wantErr: []string{"name is required"}},
		{name: "invalid name", deps: []solution.SubSolution{{Name: "Greeter"}}, wantErr: []string{`name "Greeter" is not a valid alias`}},
		{
			name:    "duplicate name",
			deps:    []solution.SubSolution{{Name: "a"}, {Name: "a"}},
			wantErr: []string{`bundle.solutions[1]: name "a" is already declared at bundle.solutions[0]`},
		},
		{name: "empty source", deps: []solution.SubSolution{{Name: "a", Source: &solution.DependencySource{}}}, wantErr: []string{"exactly one of registry, built, or path"}},
		{
			name:    "two origins",
			deps:    []solution.SubSolution{{Name: "a", Source: &solution.DependencySource{Registry: "r", Built: true}}},
			wantErr: []string{"source sets registry and built"},
		},
		{
			name:    "artifact without registry",
			deps:    []solution.SubSolution{{Name: "a", Source: &solution.DependencySource{Built: true, Artifact: "x"}}},
			wantErr: []string{"source.artifact is only valid with source.registry"},
		},
		{
			name:    "version with path",
			deps:    []solution.SubSolution{{Name: "a", Version: "1.0.0", Source: &solution.DependencySource{Path: "c.yaml"}}},
			wantErr: []string{"version is not allowed with source.path"},
		},
		{name: "bad version", deps: []solution.SubSolution{{Name: "a", Version: "nope"}}, wantErr: []string{`version "nope" is not a valid version or constraint`}},
		{
			name:    "absolute path",
			deps:    []solution.SubSolution{{Name: "a", Source: &solution.DependencySource{Path: "/abs/c.yaml"}}},
			wantErr: []string{`source.path "/abs/c.yaml" must be relative`},
		},
		{
			name:    "windows drive path",
			deps:    []solution.SubSolution{{Name: "a", Source: &solution.DependencySource{Path: `C:\c.yaml`}}},
			wantErr: []string{"must be relative"},
		},
		{
			name: "errors in declaration order",
			deps: []solution.SubSolution{
				{Name: "a", Version: "nope"},
				{Name: "B"},
			},
			wantErr: []string{"bundle.solutions[0]: version", "bundle.solutions[1]: name"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sol := &solution.Solution{Bundle: solution.Bundle{Solutions: tt.deps}}
			plan, err := MatchSolutionDeps(sol, nil)
			require.NotNil(t, plan)
			assert.Len(t, plan.Entries, len(tt.deps))
			if len(tt.wantErr) == 0 {
				assert.NoError(t, err)
				return
			}
			assert.ErrorIs(t, err, ErrInvalidSolutionDependency)
			errs := depErrors(t, err)
			require.Len(t, errs, len(tt.wantErr))
			for i, want := range tt.wantErr {
				assert.Contains(t, errs[i].Error(), want)
			}
		})
	}
}

func TestMatchSolutionDeps_Matching(t *testing.T) {
	deps := []solution.SubSolution{
		{Name: "greeter"},
		{Name: "deployer", Source: &solution.DependencySource{Registry: "ghcr.io/org"}},
		{Name: "scratch", Source: &solution.DependencySource{Built: true}},
	}

	t.Run("used entries record paths and unused warn", func(t *testing.T) {
		sol := &solution.Solution{Bundle: solution.Bundle{Solutions: deps}}
		plan, err := MatchSolutionDeps(sol, []SolutionRef{
			{Path: "a", Alias: "greeter"},
			{Path: "b", Alias: "greeter"},
			{Path: "c", Alias: "deployer"},
		})
		require.NoError(t, err)
		assert.Equal(t, []string{"a", "b"}, plan.Entries[0].UsedBy)
		assert.Equal(t, OriginShortName, plan.Entries[0].Origin)
		assert.Equal(t, OriginRegistry, plan.Entries[1].Origin)
		assert.Equal(t, OriginBuilt, plan.Entries[2].Origin)
		assert.Equal(t, []string{`bundle.solutions[2] "scratch" is declared but never referenced`}, plan.Warnings)
	})

	t.Run("dynamic reference suppresses unused warning", func(t *testing.T) {
		sol := &solution.Solution{Bundle: solution.Bundle{Solutions: deps}}
		plan, err := MatchSolutionDeps(sol, []SolutionRef{{Path: "d", Dynamic: true}})
		require.NoError(t, err)
		assert.Empty(t, plan.Warnings)
		assert.Len(t, plan.Dynamic, 1)
	})

	t.Run("undeclared with suggestion", func(t *testing.T) {
		sol := &solution.Solution{Bundle: solution.Bundle{Solutions: deps}}
		_, err := MatchSolutionDeps(sol, []SolutionRef{{Path: "x", Alias: "greetr"}})
		require.ErrorIs(t, err, ErrUndeclaredSolution)
		assert.Contains(t, err.Error(), `x: source "greetr" is not declared in bundle.solutions`)
		assert.Contains(t, err.Error(), `Did you mean "greeter"?`)
		assert.Contains(t, err.Error(), "- name: greetr")
	})

	t.Run("undeclared without suggestion", func(t *testing.T) {
		sol := &solution.Solution{}
		_, err := MatchSolutionDeps(sol, []SolutionRef{{Path: "x", Alias: "unrelated-thing"}})
		require.ErrorIs(t, err, ErrUndeclaredSolution)
		assert.NotContains(t, err.Error(), "Did you mean")
		assert.Contains(t, err.Error(), "Declare it:")
	})

	t.Run("aggregated in order", func(t *testing.T) {
		sol := &solution.Solution{Bundle: solution.Bundle{Solutions: []solution.SubSolution{{Name: "ok"}, {Name: "Bad"}}}}
		refErr := &SolutionDepError{Path: "r1", Kind: ErrInvalidSolutionSourceRef, Msg: "bad source"}
		_, err := MatchSolutionDeps(sol, []SolutionRef{
			{Path: "r1", Err: refErr},
			{Path: "r2", Alias: "missing"},
			{Path: "r3", Alias: "ok"},
		})
		errs := depErrors(t, err)
		require.Len(t, errs, 3)
		assert.Equal(t, "bundle.solutions[1]", errs[0].Path)
		assert.Equal(t, "r1", errs[1].Path)
		assert.Equal(t, "r2", errs[2].Path)
	})

	t.Run("nil solution", func(t *testing.T) {
		plan, err := MatchSolutionDeps(nil, nil)
		require.NoError(t, err)
		assert.Empty(t, plan.Entries)
	})
}

func TestPlanSolutionDeps_PathChildren(t *testing.T) {
	const leaf = solDepsHeader + "spec: {}\n"
	const nested = solDepsHeader + "bundle:\n  solutions:\n    - name: x\n"
	const runner = solDepsHeader + "spec:\n  workflow:\n    actions:\n      go:\n        provider: solution\n        inputs:\n          source: other\n"

	tests := []struct {
		name     string
		files    map[string]string
		path     string
		wantFile string
		wantErr  string
		wantHint string
	}{
		{name: "file", files: map[string]string{"children/helper.yaml": leaf}, path: "./children/helper.yaml", wantFile: "children/helper.yaml"},
		{name: "directory", files: map[string]string{"children/helper/solution.yaml": leaf}, path: "children/helper", wantFile: "children/helper/solution.yaml"},
		{name: "directory in binary folder", files: map[string]string{"children/helper/mycli/mycli.yaml": leaf}, path: "children/helper", wantFile: "children/helper/mycli/mycli.yaml"},
		{name: "missing", path: "nope.yaml", wantErr: `source.path "nope.yaml" does not exist`},
		{name: "empty directory", files: map[string]string{"children/empty/readme.md": "x"}, path: "children/empty", wantErr: "directory with no solution file"},
		{name: "escapes root", path: "../outside.yaml", wantErr: "escapes the bundle root"},
		{name: "not a solution", files: map[string]string{"bad.yaml": "spec: [unclosed"}, path: "bad.yaml", wantErr: "is not a valid solution"},
		{name: "nested solutions", files: map[string]string{"c.yaml": nested}, path: "c.yaml", wantErr: "declares bundle.solutions", wantHint: "source: { built: true }"},
		{name: "runs sub-solutions", files: map[string]string{"c.yaml": runner}, path: "c.yaml", wantErr: `source.path "c.yaml" runs sub-solutions (spec.workflow.actions.go)`, wantHint: "source: { built: true }"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := t.TempDir()
			for rel, content := range tt.files {
				abs := filepath.Join(root, filepath.FromSlash(rel))
				require.NoError(t, os.MkdirAll(filepath.Dir(abs), 0o755))
				require.NoError(t, os.WriteFile(abs, []byte(content), 0o600))
			}
			sol := parseSolDeps(t, `
bundle:
  solutions:
    - name: helper
      source:
        path: `+tt.path+`
spec:
  workflow:
    actions:
      run:
        provider: solution
        inputs:
          source: helper
`)
			plan, err := PlanSolutionDeps(sol, root, root, WithSolutionPlanBinaryName("mycli"))
			if tt.wantErr == "" {
				require.NoError(t, err)
				require.Len(t, plan.Entries, 1)
				assert.Equal(t, tt.wantFile, plan.Entries[0].File)
				assert.Equal(t, []string{"spec.workflow.actions.run"}, plan.Entries[0].UsedBy)
				return
			}
			require.ErrorIs(t, err, ErrInvalidSolutionDependency)
			assert.Contains(t, err.Error(), tt.wantErr)
			if tt.wantHint != "" {
				assert.Contains(t, err.Error(), tt.wantHint)
			}
		})
	}
}

func TestPlanSolutionDeps_SubdirSolution(t *testing.T) {
	// The parent lives below the bundle root; source.path is relative to it.
	root := t.TempDir()
	parentDir := filepath.Join(root, "app")
	require.NoError(t, os.MkdirAll(filepath.Join(root, "shared"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(root, "shared", "c.yaml"), []byte(solDepsHeader+"spec: {}\n"), 0o600))

	sol := &solution.Solution{Bundle: solution.Bundle{Solutions: []solution.SubSolution{
		{Name: "c", Source: &solution.DependencySource{Path: "../shared/c.yaml"}},
	}}}
	plan, err := PlanSolutionDeps(sol, parentDir, root)
	require.NoError(t, err)
	assert.Equal(t, "shared/c.yaml", plan.Entries[0].File)
}

func TestPlanSolutionDeps_InjectedIO(t *testing.T) {
	readErr := errors.New("boom")
	sol := &solution.Solution{Bundle: solution.Bundle{Solutions: []solution.SubSolution{
		{Name: "c", Source: &solution.DependencySource{Path: "c.yaml"}},
	}}}
	_, err := PlanSolutionDeps(sol, "/root", "/root",
		WithSolutionPlanStat(func(string) (os.FileInfo, error) { return fakeFileInfo{}, nil }),
		WithSolutionPlanReadFile(func(string) ([]byte, error) { return nil, readErr }),
	)
	require.ErrorIs(t, err, ErrInvalidSolutionDependency)
	assert.Contains(t, err.Error(), "boom")
}

func TestPlanSolutionDeps_SkipsFileChecksOnShapeErrors(t *testing.T) {
	var statCalls int
	sol := &solution.Solution{Bundle: solution.Bundle{Solutions: []solution.SubSolution{
		{Name: "c", Version: "1.0.0", Source: &solution.DependencySource{Path: "c.yaml"}},
	}}}
	_, err := PlanSolutionDeps(sol, "/root", "/root",
		WithSolutionPlanStat(func(string) (os.FileInfo, error) { statCalls++; return nil, fs.ErrNotExist }),
	)
	errs := depErrors(t, err)
	require.Len(t, errs, 1)
	assert.True(t, strings.Contains(errs[0].Msg, "version is not allowed"))
	assert.Zero(t, statCalls)
}

func TestSanitizeAlias(t *testing.T) {
	tests := map[string]string{
		"helper":                 "helper",
		"My Helper":              "my-helper",
		"__x__y__":               "x-y",
		"9lives":                 "lives",
		"":                       fallbackChildAlias,
		"---":                    fallbackChildAlias,
		strings.Repeat("a", 200): strings.Repeat("a", maxAliasLength),
	}
	for in, want := range tests {
		assert.Equal(t, want, sanitizeAlias(in), in)
	}
}

type fakeFileInfo struct{ dir bool }

func (f fakeFileInfo) Name() string       { return "f" }
func (f fakeFileInfo) Size() int64        { return 0 }
func (f fakeFileInfo) Mode() fs.FileMode  { return 0 }
func (f fakeFileInfo) ModTime() time.Time { return time.Time{} }
func (f fakeFileInfo) IsDir() bool        { return f.dir }
func (f fakeFileInfo) Sys() any           { return nil }
