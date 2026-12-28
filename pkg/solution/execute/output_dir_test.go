// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package execute

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/action"
	"github.com/oakwood-commons/scafctl/pkg/celexp"
	"github.com/oakwood-commons/scafctl/pkg/gotmpl"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/resolver"
	"github.com/oakwood-commons/scafctl/pkg/runmode"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/spec"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	zkeyring "github.com/zalando/go-keyring"
)

func TestResolveUserOutputDir(t *testing.T) {
	zkeyring.MockInit()
	t.Cleanup(zkeyring.MockRestore)

	t.Run("empty returns empty without creating dir", func(t *testing.T) {
		got, err := ResolveUserOutputDir(context.Background(), "", false)
		require.NoError(t, err)
		assert.Empty(t, got)
	})

	t.Run("expands leading tilde outside API mode", func(t *testing.T) {
		fakeHome := t.TempDir()
		t.Setenv("HOME", fakeHome)
		t.Setenv("USERPROFILE", fakeHome)

		got, err := ResolveUserOutputDir(context.Background(), "~/labs/tutorials", false)
		require.NoError(t, err)
		expected := filepath.Join(fakeHome, "labs", "tutorials")
		assert.Equal(t, expected, got)

		info, statErr := os.Stat(expected)
		require.NoError(t, statErr)
		assert.True(t, info.IsDir())
		assert.Equal(t, OutputDirPerm, info.Mode().Perm())
	})

	t.Run("dry run skips mkdir", func(t *testing.T) {
		base := t.TempDir()
		ctx := provider.WithWorkingDirectory(context.Background(), base)
		got, err := ResolveUserOutputDir(ctx, "preview-out", true)
		require.NoError(t, err)
		expected := filepath.Join(base, "preview-out")
		assert.Equal(t, expected, got)

		_, statErr := os.Stat(expected)
		assert.True(t, os.IsNotExist(statErr))
	})

	t.Run("ignores SolutionDirectory and resolves relative to WorkingDirectory", func(t *testing.T) {
		workDir := t.TempDir()
		solDir := t.TempDir()
		ctx := provider.WithWorkingDirectory(context.Background(), workDir)
		ctx = provider.WithSolutionDirectory(ctx, solDir)

		got, err := ResolveUserOutputDir(ctx, "./out", false)
		require.NoError(t, err)
		assert.Equal(t, filepath.Join(workDir, "out"), got)
	})

	t.Run("does not expand tilde in API mode", func(t *testing.T) {
		base := t.TempDir()
		ctx := runmode.WithMode(provider.WithWorkingDirectory(context.Background(), base), runmode.API)
		got, err := ResolveUserOutputDir(ctx, "~/literal-dir", true)
		require.NoError(t, err)
		assert.Equal(t, filepath.Join(base, "~", "literal-dir"), got)
	})
}

func TestEvaluateDefaultOutputDir(t *testing.T) {
	t.Run("nil workflow or unset DefaultOutputDir returns empty", func(t *testing.T) {
		base := t.TempDir()
		got, err := EvaluateDefaultOutputDir(context.Background(), &solution.Solution{}, nil, nil, base, true)
		require.NoError(t, err)
		assert.Empty(t, got)

		got, err = EvaluateDefaultOutputDir(context.Background(), &solution.Solution{}, &action.Workflow{}, nil, base, true)
		require.NoError(t, err)
		assert.Empty(t, got)
	})

	t.Run("literal relative subpath creates directory with 0750", func(t *testing.T) {
		base := t.TempDir()
		wf := &action.Workflow{
			DefaultOutputDir: &spec.ValueRef{Literal: "scafctl-tutorials"},
		}
		got, err := EvaluateDefaultOutputDir(context.Background(), &solution.Solution{}, wf, nil, base, false)
		require.NoError(t, err)
		expected := filepath.Join(base, "scafctl-tutorials")
		assert.Equal(t, expected, got)

		info, statErr := os.Stat(expected)
		require.NoError(t, statErr)
		assert.True(t, info.IsDir())
		assert.Equal(t, OutputDirPerm, info.Mode().Perm())
	})

	t.Run("dot resolves cleanly to base directory", func(t *testing.T) {
		base := t.TempDir()
		wf := &action.Workflow{
			DefaultOutputDir: &spec.ValueRef{Literal: "."},
		}
		got, err := EvaluateDefaultOutputDir(context.Background(), &solution.Solution{}, wf, nil, base, false)
		require.NoError(t, err)
		assert.Equal(t, filepath.Clean(base), got)
	})

	t.Run("supports rslvr, expr, and tmpl", func(t *testing.T) {
		base := t.TempDir()
		rslvr := "dirName"
		expr := celexp.Expression(`"out-" + _.dirName`)
		tmpl := gotmpl.GoTemplatingContent(`tmpl-{{ .dirName }}`)
		data := map[string]any{"dirName": "alpha"}

		got, err := EvaluateDefaultOutputDir(context.Background(), &solution.Solution{}, &action.Workflow{
			DefaultOutputDir: &spec.ValueRef{Resolver: &rslvr},
		}, data, base, true)
		require.NoError(t, err)
		assert.Equal(t, filepath.Join(base, "alpha"), got)

		got, err = EvaluateDefaultOutputDir(context.Background(), &solution.Solution{}, &action.Workflow{
			DefaultOutputDir: &spec.ValueRef{Expr: &expr},
		}, data, base, true)
		require.NoError(t, err)
		assert.Equal(t, filepath.Join(base, "out-alpha"), got)

		got, err = EvaluateDefaultOutputDir(context.Background(), &solution.Solution{}, &action.Workflow{
			DefaultOutputDir: &spec.ValueRef{Tmpl: &tmpl},
		}, data, base, true)
		require.NoError(t, err)
		assert.Equal(t, filepath.Join(base, "tmpl-alpha"), got)
	})

	t.Run("rejects unsafe defaultOutputDir values", func(t *testing.T) {
		base := t.TempDir()
		invalidCases := []struct {
			name string
			vr   *spec.ValueRef
		}{
			{name: "empty", vr: &spec.ValueRef{Literal: ""}},
			{name: "whitespace", vr: &spec.ValueRef{Literal: "   "}},
			{name: "tilde", vr: &spec.ValueRef{Literal: "~/labs"}},
			{name: "absolute", vr: &spec.ValueRef{Literal: "/tmp/escape"}},
			{name: "windows drive", vr: &spec.ValueRef{Literal: `C:\escape`}},
			{name: "parent traversal", vr: &spec.ValueRef{Literal: "../escape"}},
			{name: "nested traversal", vr: &spec.ValueRef{Literal: "sub/../../escape"}},
			{name: "non-string", vr: &spec.ValueRef{Literal: 42}},
		}
		for _, tc := range invalidCases {
			t.Run(tc.name, func(t *testing.T) {
				_, err := EvaluateDefaultOutputDir(context.Background(), &solution.Solution{}, &action.Workflow{
					DefaultOutputDir: tc.vr,
				}, nil, base, true)
				require.Error(t, err)
			})
		}
	})

	t.Run("rejects symlink escape inside baseDir", func(t *testing.T) {
		base := t.TempDir()
		outside := t.TempDir()
		require.NoError(t, os.Symlink(outside, filepath.Join(base, "link")))

		wf := &action.Workflow{
			DefaultOutputDir: &spec.ValueRef{Literal: "link/sub"},
		}
		_, err := EvaluateDefaultOutputDir(context.Background(), &solution.Solution{}, wf, nil, base, true)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "outside working directory")
	})

	t.Run("rejects secrets and sensitive resolvers before evaluation", func(t *testing.T) {
		base := t.TempDir()
		credSpy := &spyOutputDirCredResolver{}
		ctx := spec.WithCredentialResolver(context.Background(), credSpy)

		scrtName := "out-secret"
		tknRef := spec.TokenRef{Handler: "github"}
		for _, badCred := range []*spec.ValueRef{
			{Secret: &scrtName},
			{Token: &tknRef},
			{Literal: map[string]any{"scrt": scrtName}},
		} {
			_, err := EvaluateDefaultOutputDir(ctx, &solution.Solution{}, &action.Workflow{
				DefaultOutputDir: badCred,
			}, nil, base, false)
			require.Error(t, err)
			assert.ErrorContains(t, err, action.ErrMsgDefaultOutputDirSensitive)
		}
		assert.False(t, credSpy.called, "EvaluateDefaultOutputDir must reject credentials without resolving them")

		sensSol := &solution.Solution{
			Spec: solution.Spec{
				Resolvers: map[string]*resolver.Resolver{
					"key":    {Name: "key"},
					"pub":    {Name: "pub"},
					"secret": {Name: "secret", Sensitive: true},
					"derived": {
						Name: "derived",
						Resolve: &resolver.ResolvePhase{
							With: []resolver.ProviderSource{
								{
									Provider: "cel",
									Inputs: map[string]*spec.ValueRef{
										"expression": {Literal: `_.secret + "-dir"`},
									},
								},
							},
						},
					},
				},
			},
		}
		rslvrSens := "secret"
		rslvrDerived := "derived"
		celSens := celexp.Expression(`_.secret + "-dir"`)
		tmplSens := gotmpl.GoTemplatingContent(`{{ .secret }}-dir`)
		celWhole := celexp.Expression(`_[_.key]`)
		tmplWhole := gotmpl.GoTemplatingContent(`{{ index . .key }}`)
		data := map[string]any{"key": "pub", "pub": "public-out", "secret": "s3cr3t", "derived": "s3cr3t-dir"}

		for i, vr := range []*spec.ValueRef{
			{Resolver: &rslvrSens},
			{Resolver: &rslvrDerived},
			{Expr: &celSens},
			{Tmpl: &tmplSens},
			{Expr: &celWhole},
			{Tmpl: &tmplWhole},
		} {
			_, err := EvaluateDefaultOutputDir(ctx, sensSol, &action.Workflow{
				DefaultOutputDir: vr,
			}, data, base, true)
			require.Error(t, err, "case %d expected rejection", i)
			assert.ErrorContains(t, err, action.ErrMsgDefaultOutputDirSensitive)
		}

		// Runtime CredentialBacked resolvers passed via extraSensitiveNames are also rejected.
		_, extraErr := EvaluateDefaultOutputDir(ctx, &solution.Solution{}, &action.Workflow{
			DefaultOutputDir: &spec.ValueRef{Resolver: func() *string { s := "credRes"; return &s }()},
		}, map[string]any{"credRes": "tok"}, base, true, map[string]bool{"credRes": true})
		require.Error(t, extraErr)
		assert.ErrorContains(t, extraErr, action.ErrMsgDefaultOutputDirSensitive)

		// Non-sensitive whole-namespace lookup when no resolver is sensitive remains allowed.
		nonSensSol := &solution.Solution{
			Spec: solution.Spec{
				Resolvers: map[string]*resolver.Resolver{
					"key": {Name: "key"},
					"pub": {Name: "pub"},
				},
			},
		}
		got, err := EvaluateDefaultOutputDir(ctx, nonSensSol, &action.Workflow{
			DefaultOutputDir: &spec.ValueRef{Expr: &celWhole},
		}, map[string]any{"key": "pub", "pub": "public-out"}, base, true)
		require.NoError(t, err)
		assert.Equal(t, filepath.Join(base, "public-out"), got)

		// Authenticated external I/O resolver (e.g., http with tkn: header) chained to cel is allowed.
		tknRefVal := spec.TokenRef{Handler: "github"}
		authIOSol := &solution.Solution{
			Spec: solution.Spec{
				Resolvers: map[string]*resolver.Resolver{
					"repoMeta": {
						Name: "repoMeta",
						Resolve: &resolver.ResolvePhase{
							With: []resolver.ProviderSource{
								{
									Provider: "http",
									Inputs: map[string]*spec.ValueRef{
										"url":     {Literal: "https://api.example.invalid/repo"},
										"headers": {Token: &tknRefVal},
									},
								},
							},
						},
					},
					"projectDir": {
						Name: "projectDir",
						Resolve: &resolver.ResolvePhase{
							With: []resolver.ProviderSource{
								{
									Provider: "cel",
									Inputs: map[string]*spec.ValueRef{
										"expression": {Literal: `_.repoMeta.name`},
									},
								},
							},
						},
					},
				},
			},
		}
		ioOutDirRef := "projectDir"
		ioGot, ioErr := EvaluateDefaultOutputDir(ctx, authIOSol, &action.Workflow{
			DefaultOutputDir: &spec.ValueRef{Resolver: &ioOutDirRef},
		}, map[string]any{"repoMeta": map[string]any{"name": "demo-app"}, "projectDir": "demo-app"}, base, true)
		require.NoError(t, ioErr)
		assert.Equal(t, filepath.Join(base, "demo-app"), ioGot)

		// Non-sensitive: false value-shaping resolver using scrt: is rejected alongside its transitive dependents.
		shaperSol := &solution.Solution{
			Spec: solution.Spec{
				Resolvers: map[string]*resolver.Resolver{
					"rawSec": {
						Name: "rawSec",
						Resolve: &resolver.ResolvePhase{
							With: []resolver.ProviderSource{
								{
									Provider: "static",
									Inputs: map[string]*spec.ValueRef{
										"value": {Secret: &scrtName},
									},
								},
							},
						},
					},
					"derivedSec": {
						Name: "derivedSec",
						Resolve: &resolver.ResolvePhase{
							With: []resolver.ProviderSource{
								{
									Provider: "cel",
									Inputs: map[string]*spec.ValueRef{
										"expression": {Literal: `_.rawSec + "-out"`},
									},
								},
							},
						},
					},
					"paramSec": {
						Name: "paramSec",
						Resolve: &resolver.ResolvePhase{
							With: []resolver.ProviderSource{
								{
									Provider: "parameter",
									Inputs: map[string]*spec.ValueRef{
										"key":     {Literal: "folder"},
										"default": {Secret: &scrtName},
									},
								},
							},
						},
					},
				},
			},
		}
		badShapers := []string{"derivedSec", "paramSec"}
		for i := range badShapers {
			_, shaperErr := EvaluateDefaultOutputDir(ctx, shaperSol, &action.Workflow{
				DefaultOutputDir: &spec.ValueRef{Resolver: &badShapers[i]},
			}, map[string]any{"rawSec": "sec", "derivedSec": "sec-out", "paramSec": "xy"}, base, true)
			require.Error(t, shaperErr, "resolver=%s", badShapers[i])
			assert.ErrorContains(t, shaperErr, action.ErrMsgDefaultOutputDirSensitive)
		}
	})
}

func TestValidateSolution_DefaultOutputDir(t *testing.T) {
	solSens := &solution.Solution{
		Spec: solution.Spec{
			Resolvers: map[string]*resolver.Resolver{
				"secret": {Name: "secret", Sensitive: true},
			},
			Workflow: &action.Workflow{
				DefaultOutputDir: &spec.ValueRef{Resolver: func() *string { s := "secret"; return &s }()},
				Actions: map[string]*action.Action{
					"say": {Provider: "message", Inputs: map[string]*spec.ValueRef{"message": {Literal: "hi"}}},
				},
			},
		},
	}
	resSens := ValidateSolution(context.Background(), solSens, nil)
	assert.False(t, resSens.Valid)
	require.Len(t, resSens.Errors, 1)
	assert.Contains(t, resSens.Errors[0], action.ErrMsgDefaultOutputDirSensitive)

	scrtName := "out-secret"
	solScrt := &solution.Solution{
		Spec: solution.Spec{
			Workflow: &action.Workflow{
				DefaultOutputDir: &spec.ValueRef{Secret: &scrtName},
				Actions: map[string]*action.Action{
					"say": {Provider: "message", Inputs: map[string]*spec.ValueRef{"message": {Literal: "hi"}}},
				},
			},
		},
	}
	resScrt := ValidateSolution(context.Background(), solScrt, nil)
	assert.False(t, resScrt.Valid)
	require.Len(t, resScrt.Errors, 1, "scrt: error must not be duplicated")
	assert.Contains(t, resScrt.Errors[0], action.ErrMsgDefaultOutputDirSensitive)
}

type spyOutputDirCredResolver struct {
	called bool
}

func (s *spyOutputDirCredResolver) ResolveSecret(_ context.Context, _ string) (string, error) {
	s.called = true
	return "secret-dir", nil
}

func (s *spyOutputDirCredResolver) ResolveToken(_ context.Context, _ spec.TokenRef) (string, error) {
	s.called = true
	return "token-dir", nil
}

func TestResolveEffectiveOutputDir_Precedence(t *testing.T) {
	base := t.TempDir()
	wf := &action.Workflow{
		DefaultOutputDir: &spec.ValueRef{Literal: "scafctl-tutorials"},
	}

	// Explicit "." overrides defaultOutputDir.
	got, err := ResolveEffectiveOutputDir(context.Background(), ".", &solution.Solution{}, wf, nil, base, true)
	require.NoError(t, err)
	assert.Equal(t, filepath.Clean(base), got)

	// Unset userOutputDir falls back to workflow.DefaultOutputDir.
	got, err = ResolveEffectiveOutputDir(context.Background(), "", &solution.Solution{}, wf, nil, base, true)
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(base, "scafctl-tutorials"), got)

	// Neither set returns empty string (preserve unset context behavior).
	got, err = ResolveEffectiveOutputDir(context.Background(), "", &solution.Solution{}, &action.Workflow{}, nil, base, true)
	require.NoError(t, err)
	assert.Empty(t, got)
}

func BenchmarkResolveEffectiveOutputDir(b *testing.B) {
	base := b.TempDir()
	wf := &action.Workflow{
		DefaultOutputDir: &spec.ValueRef{Literal: "scafctl-tutorials"},
	}
	b.ReportAllocs()
	for b.Loop() {
		_, _ = ResolveEffectiveOutputDir(context.Background(), "", &solution.Solution{}, wf, nil, base, true)
	}
}
