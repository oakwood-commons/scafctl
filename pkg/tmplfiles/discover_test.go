// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package tmplfiles

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/action"
	"github.com/oakwood-commons/scafctl/pkg/celexp"
	"github.com/oakwood-commons/scafctl/pkg/resolver"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/spec"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func strPtr(s string) *string               { return &s }
func exprPtr(s string) *celexp.Expression   { e := celexp.Expression(s); return &e }
func litRef(v any) *spec.ValueRef           { return &spec.ValueRef{Literal: v} }
func rslvrRef(name string) *spec.ValueRef   { return &spec.ValueRef{Resolver: strPtr(name)} }
func exprValRef(expr string) *spec.ValueRef { return &spec.ValueRef{Expr: exprPtr(expr)} }

func TestOrigin_String(t *testing.T) {
	t.Parallel()
	assert.Equal(t, "bundle.include", OriginBundleInclude.String())
	assert.Equal(t, "directory", OriginDirectoryProvider.String())
	assert.Equal(t, "unknown", Origin(99).String())
}

func TestDiscover_NilAndEmpty(t *testing.T) {
	t.Parallel()
	assert.Empty(t, Discover(nil, "/tmp").Files)
	assert.Empty(t, Discover(&solution.Solution{}, "").Files)
}

func TestDiscover_BundleIncludeAndDedupe(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	tplDir := filepath.Join(dir, "templates")
	require.NoError(t, os.MkdirAll(tplDir, 0o750))
	mainTF := filepath.Join(tplDir, "main.tf")
	extraYAML := filepath.Join(tplDir, "extra.yaml")
	require.NoError(t, os.WriteFile(mainTF, []byte("{{ ._.env }}"), 0o600))
	require.NoError(t, os.WriteFile(extraYAML, []byte("{{ ._.env }}"), 0o600))

	sol := &solution.Solution{}
	sol.Bundle.Include = []string{"templates/**"}
	sol.Spec.Resolvers = map[string]*resolver.Resolver{
		"dirSrc": {
			Resolve: &resolver.ResolvePhase{
				With: []resolver.ProviderSource{{
					Provider: "directory",
					Inputs: map[string]*spec.ValueRef{
						"path":       litRef("templates"),
						"filterGlob": litRef("*.tf"),
					},
				}},
			},
		},
	}

	disc := Discover(sol, dir)
	assert.False(t, disc.Incomplete)
	assert.Empty(t, disc.Reasons)
	require.Len(t, disc.Files, 2)

	// Sorted deterministically by path; main.tf deduped (kept from directory provider).
	assert.Equal(t, extraYAML, disc.Files[0].Path)
	assert.Equal(t, OriginBundleInclude, disc.Files[0].Source)
	assert.False(t, disc.Files[0].OutOfTree)

	assert.Equal(t, mainTF, disc.Files[1].Path)
	assert.Equal(t, OriginDirectoryProvider, disc.Files[1].Source)
	assert.False(t, disc.Files[1].OutOfTree)
}

func TestDiscover_DirectoryOptions(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	tplDir := filepath.Join(dir, "templates")
	subDir := filepath.Join(tplDir, "nested")
	require.NoError(t, os.MkdirAll(subDir, 0o750))
	topTF := filepath.Join(tplDir, "top.tf")
	topTXT := filepath.Join(tplDir, "notes.txt")
	deepTF := filepath.Join(subDir, "deep.tf")
	require.NoError(t, os.WriteFile(topTF, []byte("a"), 0o600))
	require.NoError(t, os.WriteFile(topTXT, []byte("b"), 0o600))
	require.NoError(t, os.WriteFile(deepTF, []byte("c"), 0o600))

	tests := []struct {
		name      string
		inputs    map[string]*spec.ValueRef
		wantPaths []string
	}{
		{
			name:      "default non-recursive",
			inputs:    map[string]*spec.ValueRef{"path": litRef("templates")},
			wantPaths: []string{topTXT, topTF},
		},
		{
			name: "recursive true with filterGlob",
			inputs: map[string]*spec.ValueRef{
				"path":       litRef("templates"),
				"recursive":  litRef(true),
				"filterGlob": litRef("*.tf"),
			},
			wantPaths: []string{deepTF, topTF},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			sol := &solution.Solution{}
			sol.Spec.Resolvers = map[string]*resolver.Resolver{
				"files": {
					Resolve: &resolver.ResolvePhase{
						With: []resolver.ProviderSource{{
							Provider: "directory",
							Inputs:   tt.inputs,
						}},
					},
				},
			}
			disc := Discover(sol, dir)
			assert.False(t, disc.Incomplete)
			got := make([]string, len(disc.Files))
			for i, f := range disc.Files {
				got[i] = f.Path
			}
			assert.Equal(t, tt.wantPaths, got)
		})
	}
}

func TestDiscover_RenderTreeRawGlobsAndCustomDelims(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	tplDir := filepath.Join(dir, "templates")
	require.NoError(t, os.MkdirAll(tplDir, 0o750))
	tmplFile := filepath.Join(tplDir, "app.tf")
	rawFile := filepath.Join(tplDir, "verbatim.raw")
	require.NoError(t, os.WriteFile(tmplFile, []byte("<% ._.env %>"), 0o600))
	require.NoError(t, os.WriteFile(rawFile, []byte("{{ stray braces"), 0o600))

	sol := &solution.Solution{}
	// Even with bundle.include matching everything, rawGlobs must exclude verbatim.raw.
	sol.Bundle.Include = []string{"templates/**"}
	sol.Spec.Resolvers = map[string]*resolver.Resolver{
		"src": {
			Resolve: &resolver.ResolvePhase{
				With: []resolver.ProviderSource{{
					Provider: "directory",
					Inputs: map[string]*spec.ValueRef{
						"path": litRef("templates"),
					},
				}},
			},
		},
		"rendered": {
			Resolve: &resolver.ResolvePhase{
				With: []resolver.ProviderSource{{
					Provider: "go-template",
					Inputs: map[string]*spec.ValueRef{
						"operation":  litRef("render-tree"),
						"entries":    rslvrRef("src"),
						"rawGlobs":   litRef([]any{"*.raw"}),
						"leftDelim":  litRef("<%"),
						"rightDelim": litRef("%>"),
					},
				}},
			},
		},
	}

	disc := Discover(sol, dir)
	assert.False(t, disc.Incomplete)
	assert.Empty(t, disc.Reasons)
	require.Len(t, disc.Files, 1)
	assert.Equal(t, tmplFile, disc.Files[0].Path)
	assert.Equal(t, "<%", disc.Files[0].LeftDelim)
	assert.Equal(t, "%>", disc.Files[0].RightDelim)
	assert.False(t, disc.Files[0].OutOfTree)
}

func TestDiscover_OutOfTreeDirectoryAndSymlink(t *testing.T) {
	t.Parallel()

	outer := t.TempDir()
	solDir := filepath.Join(outer, "sol")
	sharedDir := filepath.Join(outer, "shared")
	tplDir := filepath.Join(solDir, "templates")
	require.NoError(t, os.MkdirAll(tplDir, 0o750))
	require.NoError(t, os.MkdirAll(sharedDir, 0o750))

	inTreeFile := filepath.Join(tplDir, "in.tf")
	outFile := filepath.Join(sharedDir, "out.tf")
	require.NoError(t, os.WriteFile(inTreeFile, []byte("{{ ._.env }}"), 0o600))
	require.NoError(t, os.WriteFile(outFile, []byte("{{ ._.env }}"), 0o600))

	// Create a symlink inside templates pointing outside solDir.
	symlinkPath := filepath.Join(tplDir, "escape.tf")
	require.NoError(t, os.Symlink(outFile, symlinkPath))

	sol := &solution.Solution{}
	sol.Spec.Resolvers = map[string]*resolver.Resolver{
		"local": {
			Resolve: &resolver.ResolvePhase{
				With: []resolver.ProviderSource{{
					Provider: "directory",
					Inputs:   map[string]*spec.ValueRef{"path": litRef("templates")},
				}},
			},
		},
		"external": {
			Resolve: &resolver.ResolvePhase{
				With: []resolver.ProviderSource{{
					Provider: "directory",
					Inputs:   map[string]*spec.ValueRef{"path": litRef("../shared")},
				}},
			},
		},
	}

	disc := Discover(sol, solDir)
	assert.False(t, disc.Incomplete)
	require.NotEmpty(t, disc.Reasons)
	assert.Contains(t, disc.Reasons[0], "outside the solution directory")

	byPath := make(map[string]DiscoveredFile, len(disc.Files))
	for _, f := range disc.Files {
		byPath[f.Path] = f
	}
	require.Contains(t, byPath, inTreeFile)
	assert.False(t, byPath[inTreeFile].OutOfTree)

	// Both symlinkPath and outFile resolve to the same canonical out-of-tree target;
	// dedupe keeps one and marks it OutOfTree.
	outCount := 0
	for _, f := range disc.Files {
		if f.OutOfTree {
			outCount++
		}
	}
	assert.Equal(t, 1, outCount)
}

func TestDiscover_IncompleteTriggers(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	tplDir := filepath.Join(dir, "templates")
	require.NoError(t, os.MkdirAll(tplDir, 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(tplDir, "a.tf"), []byte("x"), 0o600))

	tests := []struct {
		name       string
		sol        *solution.Solution
		wantReason string
	}{
		{
			name: "dynamic directory path",
			sol: &solution.Solution{
				Spec: solution.Spec{
					Resolvers: map[string]*resolver.Resolver{
						"dyn": {
							Resolve: &resolver.ResolvePhase{
								With: []resolver.ProviderSource{{
									Provider: "directory",
									Inputs:   map[string]*spec.ValueRef{"path": exprValRef("_.dir")},
								}},
							},
						},
					},
				},
			},
			wantReason: "dynamic path input",
		},
		{
			name: "missing directory path",
			sol: &solution.Solution{
				Spec: solution.Spec{
					Resolvers: map[string]*resolver.Resolver{
						"nopath": {
							Resolve: &resolver.ResolvePhase{
								With: []resolver.ProviderSource{{
									Provider: "directory",
									Inputs:   map[string]*spec.ValueRef{},
								}},
							},
						},
					},
				},
			},
			wantReason: "has no path input",
		},
		{
			name: "dynamic recursive and filterGlob",
			sol: &solution.Solution{
				Spec: solution.Spec{
					Resolvers: map[string]*resolver.Resolver{
						"dynOpts": {
							Resolve: &resolver.ResolvePhase{
								With: []resolver.ProviderSource{{
									Provider: "directory",
									Inputs: map[string]*spec.ValueRef{
										"path":       litRef("templates"),
										"recursive":  exprValRef("_.isRec"),
										"filterGlob": exprValRef("_.glob"),
									},
								}},
							},
						},
					},
				},
			},
			wantReason: "non-literal recursive",
		},
		{
			name: "invalid filterGlob",
			sol: &solution.Solution{
				Spec: solution.Spec{
					Resolvers: map[string]*resolver.Resolver{
						"badGlob": {
							Resolve: &resolver.ResolvePhase{
								With: []resolver.ProviderSource{{
									Provider: "directory",
									Inputs: map[string]*spec.ValueRef{
										"path":       litRef("templates"),
										"filterGlob": litRef("[invalid"),
									},
								}},
							},
						},
					},
				},
			},
			wantReason: "invalid filterGlob",
		},
		{
			name: "missing directory on disk",
			sol: &solution.Solution{
				Spec: solution.Spec{
					Resolvers: map[string]*resolver.Resolver{
						"missing": {
							Resolve: &resolver.ResolvePhase{
								With: []resolver.ProviderSource{{
									Provider: "directory",
									Inputs:   map[string]*spec.ValueRef{"path": litRef("does-not-exist")},
								}},
							},
						},
					},
				},
			},
			wantReason: "could not walk",
		},
		{
			name: "dynamic render-tree entries",
			sol: &solution.Solution{
				Spec: solution.Spec{
					Resolvers: map[string]*resolver.Resolver{
						"rt": {
							Resolve: &resolver.ResolvePhase{
								With: []resolver.ProviderSource{{
									Provider: "go-template",
									Inputs: map[string]*spec.ValueRef{
										"operation": litRef("render-tree"),
										"entries":   exprValRef("customFunc()"),
									},
								}},
							},
						},
					},
				},
			},
			wantReason: "dynamic or unresolved entries",
		},
		{
			name: "non-literal rawGlobs and delims",
			sol: &solution.Solution{
				Spec: solution.Spec{
					Resolvers: map[string]*resolver.Resolver{
						"src": {
							Resolve: &resolver.ResolvePhase{
								With: []resolver.ProviderSource{{
									Provider: "directory",
									Inputs:   map[string]*spec.ValueRef{"path": litRef("templates")},
								}},
							},
						},
						"rt": {
							Resolve: &resolver.ResolvePhase{
								With: []resolver.ProviderSource{{
									Provider: "go-template",
									Inputs: map[string]*spec.ValueRef{
										"operation":  litRef("render-tree"),
										"entries":    rslvrRef("src"),
										"rawGlobs":   exprValRef("_.globs"),
										"leftDelim":  exprValRef("_.ld"),
										"rightDelim": exprValRef("_.rd"),
									},
								}},
							},
						},
					},
				},
			},
			wantReason: "non-literal rawGlobs",
		},
		{
			name: "absolute bundle.include pattern",
			sol: &solution.Solution{
				Bundle: solution.Bundle{Include: []string{"/etc/passwd"}},
			},
			wantReason: "is absolute and was skipped",
		},
		{
			name: "dynamic go-template operation",
			sol: &solution.Solution{
				Spec: solution.Spec{
					Resolvers: map[string]*resolver.Resolver{
						"dynOp": {
							Resolve: &resolver.ResolvePhase{
								With: []resolver.ProviderSource{{
									Provider: "go-template",
									Inputs: map[string]*spec.ValueRef{
										"operation": exprValRef("_.mode"),
									},
								}},
							},
						},
					},
				},
			},
			wantReason: "non-literal operation input",
		},
		{
			name: "conflicting render-tree delimiters",
			sol: &solution.Solution{
				Spec: solution.Spec{
					Resolvers: map[string]*resolver.Resolver{
						"src": {
							Resolve: &resolver.ResolvePhase{
								With: []resolver.ProviderSource{{
									Provider: "directory",
									Inputs:   map[string]*spec.ValueRef{"path": litRef("templates")},
								}},
							},
						},
						"rt1": {
							Resolve: &resolver.ResolvePhase{
								With: []resolver.ProviderSource{{
									Provider: "go-template",
									Inputs: map[string]*spec.ValueRef{
										"operation":  litRef("render-tree"),
										"entries":    rslvrRef("src"),
										"leftDelim":  litRef("<%"),
										"rightDelim": litRef("%>"),
									},
								}},
							},
						},
						"rt2": {
							Resolve: &resolver.ResolvePhase{
								With: []resolver.ProviderSource{{
									Provider: "go-template",
									Inputs: map[string]*spec.ValueRef{
										"operation":  litRef("render-tree"),
										"entries":    rslvrRef("src"),
										"leftDelim":  litRef("[["),
										"rightDelim": litRef("]]"),
									},
								}},
							},
						},
					},
				},
			},
			wantReason: "conflicting delimiters",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			disc := Discover(tt.sol, dir)
			assert.True(t, disc.Incomplete, "expected Incomplete=true")
			found := false
			for _, r := range disc.Reasons {
				if assert.ObjectsAreEqual(true, len(r) > 0) && containsSubstr(r, tt.wantReason) {
					found = true
					break
				}
			}
			assert.True(t, found, "expected reason containing %q, got %v", tt.wantReason, disc.Reasons)
		})
	}
}

func TestHelpers(t *testing.T) {
	t.Parallel()

	assert.Equal(t, "a", FindEntriesSourceResolver(resolver.ProviderSource{
		Inputs: map[string]*spec.ValueRef{"entries": rslvrRef("a")},
	}))
	assert.Equal(t, "b", FindEntriesSourceResolver(resolver.ProviderSource{
		Inputs: map[string]*spec.ValueRef{"entries": exprValRef("_.b.entries")},
	}))
	assert.Equal(t, "my-res", FindEntriesSourceResolver(resolver.ProviderSource{
		Inputs: map[string]*spec.ValueRef{"entries": exprValRef(`_["my-res"].entries`)},
	}))
	assert.Empty(t, FindEntriesSourceResolver(resolver.ProviderSource{}))
	// Compound/dynamic expressions must NOT return partial resolver names.
	assert.Empty(t, FindEntriesSourceResolver(resolver.ProviderSource{
		Inputs: map[string]*spec.ValueRef{"entries": exprValRef("_.cond ? _.a.entries : _.b.entries")},
	}))
	assert.Empty(t, FindEntriesSourceResolver(resolver.ProviderSource{
		Inputs: map[string]*spec.ValueRef{"entries": exprValRef("_.a.entries + _.b.entries")},
	}))

	assert.Equal(t, []string{"*.raw"}, RawGlobsFromStep(resolver.ProviderSource{
		Inputs: map[string]*spec.ValueRef{"rawGlobs": litRef([]string{"*.raw"})},
	}))
	assert.Equal(t, "<%", StringInput(resolver.ProviderSource{
		Inputs: map[string]*spec.ValueRef{"leftDelim": litRef("<%")},
	}, "leftDelim"))
	assert.Empty(t, StringInput(resolver.ProviderSource{}, "leftDelim"))

	assert.Nil(t, DiscoverFromResolver(nil, "x", ""))
	assert.Empty(t, DirectoryProviderRoot(nil, "x", ""))
}

func TestMaskIgnoredBlocks(t *testing.T) {
	t.Parallel()

	input := "line1 {{ ._.env }}\n${{ secrets.TOKEN }} # scafctl:ignore\n{{/* scafctl:ignore:start */}}\n{{ ._.env }}\n{{/* scafctl:ignore:end */}}\nline6 {{ ._.env }}\n[[RAW]]\n"
	got := MaskIgnoredBlocks([]byte(input), []IgnoredBlock{{Token: "[[RAW]]"}})
	assert.Len(t, got, len(input), "masked output must preserve exact byte length")

	s := string(got)
	assert.Contains(t, s, "line1 {{ ._.env }}")
	assert.Contains(t, s, "line6 {{ ._.env }}")
	assert.NotContains(t, s, "secrets.TOKEN")
	assert.NotContains(t, s, "[[RAW]]")
	// Count occurrences of {{ ._.env }}: only line1 and line6 survive (ignored fence masked).
	assert.Equal(t, 2, countSubstr(s, "{{ ._.env }}"))

	// Fence pass must run BEFORE line/token masks so a per-line marker on the
	// opening fence line does not erase the fence and expose inner content.
	fenceOnIgnoredLine := "BEGIN # scafctl:ignore\n{{ ._.secret }}\nEND\n{{ ._.keep }}\n"
	maskedFence := string(MaskIgnoredBlocks([]byte(fenceOnIgnoredLine), []IgnoredBlock{
		{Line: "# scafctl:ignore"},
		{Start: "BEGIN", End: "END"},
	}))
	assert.NotContains(t, maskedFence, "secret", "fence must protect inner content even when opening line also matches a line mask")
	assert.Contains(t, maskedFence, "keep")

	// Unmatched opening fence must be left unmasked (matching runtime behavior).
	unclosed := "{{/* scafctl:ignore:start */}}\n{{ ._.env }}\n"
	maskedUnclosed := string(MaskIgnoredBlocks([]byte(unclosed), nil))
	assert.Contains(t, maskedUnclosed, "{{ ._.env }}", "unmatched fence must remain unmasked")

	// Same-line overlap: runtime replaces the fence first so the subsequent
	// exact-original-line replacement no longer matches, leaving the trailing
	// reference evaluated. MaskIgnoredBlocks must preserve that live reference.
	sameLineOverlap := "{{/* scafctl:ignore:start */}}raw{{/* scafctl:ignore:end */}} {{ ._.environment }} # scafctl:ignore\n"
	maskedOverlap := string(MaskIgnoredBlocks([]byte(sameLineOverlap), nil))
	assert.Len(t, maskedOverlap, len(sameLineOverlap))
	assert.NotContains(t, maskedOverlap, "raw")
	assert.Contains(t, maskedOverlap, "{{ ._.environment }}", "same-line fence+line overlap must keep trailing live reference visible")

	// Two-line space-collision regression: masking the built-in fence on line 1
	// with spaces must NOT make line 2's leading-spaces ignored line match line 1
	// and hide line 1's live trailing reference.
	twoLine := "{{/* scafctl:ignore:start */}}raw{{/* scafctl:ignore:end */}} {{ ._.environment }} # scafctl:ignore\n    {{ ._.environment }} # scafctl:ignore\n"
	maskedTwoLine := string(MaskIgnoredBlocks([]byte(twoLine), nil))
	assert.Len(t, maskedTwoLine, len(twoLine))
	assert.Equal(t, 1, countSubstr(maskedTwoLine, "{{ ._.environment }}"), "line 1 trailing live reference must survive while line 2 is masked")
}

func TestDiscover_CrossResolverDedupePreservesConflictingConfig(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	tplDir := filepath.Join(dir, "templates")
	require.NoError(t, os.MkdirAll(tplDir, 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(tplDir, "app.tf"), []byte("{{ ._.env }} <% ._.env %>"), 0o600))

	// dirA (sorted first) has a single default-delimiter consumer.
	// dirB (sorted second) reads the same folder and has BOTH a default-delimiter
	// consumer and a custom <% %> consumer (so its incoming DiscoveredFile has
	// ConflictingConfig=true with LeftDelim="" matching dirA). Deduplication
	// must OR ConflictingConfig into the retained entry.
	sol := &solution.Solution{}
	sol.Spec.Resolvers = map[string]*resolver.Resolver{
		"dirA": {
			Resolve: &resolver.ResolvePhase{
				With: []resolver.ProviderSource{{
					Provider: "directory",
					Inputs:   map[string]*spec.ValueRef{"path": litRef("templates")},
				}},
			},
		},
		"dirB": {
			Resolve: &resolver.ResolvePhase{
				With: []resolver.ProviderSource{{
					Provider: "directory",
					Inputs:   map[string]*spec.ValueRef{"path": litRef("templates")},
				}},
			},
		},
		"rtA": {
			Resolve: &resolver.ResolvePhase{
				With: []resolver.ProviderSource{{
					Provider: "go-template",
					Inputs: map[string]*spec.ValueRef{
						"operation": litRef("render-tree"),
						"entries":   rslvrRef("dirA"),
					},
				}},
			},
		},
		"rtB1": {
			Resolve: &resolver.ResolvePhase{
				With: []resolver.ProviderSource{{
					Provider: "go-template",
					Inputs: map[string]*spec.ValueRef{
						"operation": litRef("render-tree"),
						"entries":   rslvrRef("dirB"),
					},
				}},
			},
		},
		"rtB2": {
			Resolve: &resolver.ResolvePhase{
				With: []resolver.ProviderSource{{
					Provider: "go-template",
					Inputs: map[string]*spec.ValueRef{
						"operation":  litRef("render-tree"),
						"entries":    rslvrRef("dirB"),
						"leftDelim":  litRef("<%"),
						"rightDelim": litRef("%>"),
					},
				}},
			},
		},
	}

	disc := Discover(sol, dir)
	assert.True(t, disc.Incomplete)
	require.Len(t, disc.Files, 1)
	assert.True(t, disc.Files[0].ConflictingConfig, "deduplication must preserve incoming ConflictingConfig flag")
}

func TestDiscover_TransformWorkflowCallAndSymlinks(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	tplDir := filepath.Join(dir, "templates")
	commonDir := filepath.Join(dir, "common")
	wfDir := filepath.Join(dir, "wf-templates")
	require.NoError(t, os.MkdirAll(tplDir, 0o750))
	require.NoError(t, os.MkdirAll(commonDir, 0o750))
	require.NoError(t, os.MkdirAll(wfDir, 0o750))

	realFile := filepath.Join(commonDir, "real.tf")
	require.NoError(t, os.WriteFile(realFile, []byte("<% ._.env %>"), 0o600))
	inTreeLink := filepath.Join(tplDir, "link.tf")
	require.NoError(t, os.Symlink(realFile, inTreeLink))
	brokenLink := filepath.Join(tplDir, "dangling.tf")
	require.NoError(t, os.Symlink(filepath.Join(dir, "nonexistent.tf"), brokenLink))
	wfFile := filepath.Join(wfDir, "deploy.tpl")
	require.NoError(t, os.WriteFile(wfFile, []byte("{{ ._.env }}"), 0o600))

	sol := &solution.Solution{}
	sol.Spec.Calls = map[string]*spec.Call{
		"readDir": {
			Provider: "directory",
			Inputs:   map[string]*spec.ValueRef{"path": litRef("templates")},
		},
	}
	sol.Spec.Resolvers = map[string]*resolver.Resolver{
		"tree": {
			Resolve: &resolver.ResolvePhase{
				With: []resolver.ProviderSource{{
					Call: "readDir",
				}},
			},
			Transform: &resolver.TransformPhase{
				With: []resolver.ProviderTransform{{
					Provider: "go-template",
					Inputs: map[string]*spec.ValueRef{
						"operation":  litRef("render-tree"),
						"entries":    exprValRef("__self.entries"),
						"leftDelim":  litRef("<%"),
						"rightDelim": litRef("%>"),
					},
				}},
			},
		},
	}
	sol.Spec.Workflow = &action.Workflow{
		Actions: map[string]*action.Action{
			"scan": {
				Provider: "directory",
				Inputs:   map[string]*spec.ValueRef{"path": litRef("wf-templates")},
			},
		},
	}

	disc := Discover(sol, dir)
	// Broken symlink marks Incomplete with a reason, without blocking valid files.
	assert.True(t, disc.Incomplete)
	require.Len(t, disc.Files, 2)

	byPath := map[string]DiscoveredFile{}
	for _, f := range disc.Files {
		byPath[f.Path] = f
	}
	// Valid in-tree symlink is normalized to common/real.tf and inherits transform render-tree delims.
	require.Contains(t, byPath, realFile)
	assert.False(t, byPath[realFile].OutOfTree)
	assert.Equal(t, "<%", byPath[realFile].LeftDelim)
	assert.Equal(t, "%>", byPath[realFile].RightDelim)
	// Workflow action directory step is also discovered.
	require.Contains(t, byPath, wfFile)
	assert.False(t, byPath[wfFile].OutOfTree)
}

func TestDiscover_BundleIncludeAbsoluteInTreeSymlink(t *testing.T) {
	t.Parallel()

	solDir := t.TempDir()
	commonDir := filepath.Join(solDir, "common")
	tplDir := filepath.Join(solDir, "templates")
	require.NoError(t, os.MkdirAll(commonDir, 0o750))
	require.NoError(t, os.MkdirAll(tplDir, 0o750))

	actualPath := filepath.Join(commonDir, "actual.tf")
	require.NoError(t, os.WriteFile(actualPath, []byte(`env = "{{ ._.environment }}"`), 0o600))
	linkPath := filepath.Join(tplDir, "link.tf")
	if err := os.Symlink(actualPath, linkPath); err != nil {
		t.Skipf("symlink creation not supported: %v", err)
	}

	sol := &solution.Solution{}
	sol.Bundle.Include = []string{"templates/*.tf"}

	disc := Discover(sol, solDir)
	assert.False(t, disc.Incomplete, "in-tree absolute symlink should not mark incomplete; reasons=%v", disc.Reasons)
	assert.Empty(t, disc.Reasons)

	require.Len(t, disc.Files, 1)
	assert.Equal(t, actualPath, disc.Files[0].Path)
	assert.False(t, disc.Files[0].OutOfTree)
	assert.Equal(t, OriginBundleInclude, disc.Files[0].Source)
}

func countSubstr(s, sub string) int {
	n := 0
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			n++
		}
	}
	return n
}

func containsSubstr(s, sub string) bool {
	return len(sub) == 0 || (len(s) >= len(sub) && indexOf(s, sub) >= 0)
}

func indexOf(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}
