// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package inspect

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/Masterminds/semver/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"

	"github.com/oakwood-commons/scafctl/pkg/action"
	"github.com/oakwood-commons/scafctl/pkg/celexp"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	provdetail "github.com/oakwood-commons/scafctl/pkg/provider/detail"
	"github.com/oakwood-commons/scafctl/pkg/resolver"
	"github.com/oakwood-commons/scafctl/pkg/shellquote"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/spec"
)

// paramResolver builds a parameter-provider resolver with an optional literal default.
func paramResolver(key string, def any) *resolver.Resolver {
	inputs := map[string]*resolver.ValueRef{
		"key": {Literal: key},
	}
	if def != nil {
		inputs["default"] = &resolver.ValueRef{Literal: def}
	}
	return &resolver.Resolver{
		Type: "string",
		Resolve: &resolver.ResolvePhase{
			With: []resolver.ProviderSource{
				{Provider: "parameter", Inputs: inputs},
			},
		},
	}
}

func whenCondition(expr string) *spec.Condition {
	e := celexp.Expression(expr)
	return &spec.Condition{Expr: &e}
}

func TestBuildUsage(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	ver := semver.MustParse("1.2.3")
	sol := &solution.Solution{
		Metadata: solution.Metadata{
			Name:        "tf-registry",
			Version:     ver,
			Description: "Discovers Terraform modules and providers",
			Source:      "./solution.yaml",
			Usage: &spec.Usage{
				Synopsis: "Registry index for Terraform modules",
				Examples: []spec.UsageExample{
					{Description: "Refresh", Command: "scafctl run solution -r action=refresh"},
				},
			},
		},
		Spec: solution.Spec{
			Resolvers: map[string]*resolver.Resolver{
				"action": paramResolver("action", "show"),
			},
			Workflow: &action.Workflow{
				Actions: map[string]*action.Action{
					"show": {
						Description: "Display registry summary",
						When:        whenCondition(`_.action == "show"`),
					},
					"refresh": {
						Description: "Fetch fresh data",
						When:        whenCondition(`_.action == "refresh"`),
					},
					"cleanup": {
						Description: "Explicit cleanup",
						Explicit:    true,
					},
				},
			},
		},
	}

	usage, err := BuildUsage(ctx, sol, "solution.yaml", "scafctl")
	require.NoError(t, err)

	// Synopsis prefers metadata.usage.synopsis.
	assert.Equal(t, "Registry index for Terraform modules", usage.Synopsis)
	assert.Equal(t, "tf-registry", usage.Name)
	assert.Equal(t, "1.2.3", usage.Version)
	assert.Equal(t, "scafctl run solution -f ./solution.yaml", usage.Run)
	require.Len(t, usage.Examples, 1)

	// Parameter 'action' has default "show" and discovered allowed values.
	require.Len(t, usage.Params, 1)
	p := usage.Params[0]
	assert.Equal(t, "action", p.Name)
	assert.Equal(t, "show", p.Default)
	assert.False(t, p.Required)
	assert.Equal(t, []any{"refresh", "show"}, p.AllowedValues)

	// Actions: sorted, with commands. cleanup is explicit -> run action; when-gated
	// actions get -r commands; none are "default" here (all gated or explicit).
	byName := map[string]ActionUsage{}
	for _, a := range usage.Actions {
		byName[a.Name] = a
	}
	assert.Equal(t, "scafctl run solution -f ./solution.yaml -r action=refresh", byName["refresh"].Command)
	assert.Equal(t, "scafctl run solution -f ./solution.yaml -r action=show", byName["show"].Command)
	assert.Equal(t, "scafctl run action cleanup -f ./solution.yaml", byName["cleanup"].Command)
	assert.False(t, byName["show"].Default)
	assert.False(t, byName["cleanup"].Default)
}

func TestBuildUsage_SynopsisFallsBackToDescription(t *testing.T) {
	t.Parallel()
	sol := &solution.Solution{
		Metadata: solution.Metadata{
			Name:        "app",
			Description: "A plain description",
		},
		Spec: solution.Spec{
			Resolvers: map[string]*resolver.Resolver{
				"x": paramResolver("x", nil),
			},
		},
	}
	usage, err := BuildUsage(context.Background(), sol, "solution.yaml", "scafctl")
	require.NoError(t, err)
	assert.Equal(t, "A plain description", usage.Synopsis)
	// No default -> required.
	require.Len(t, usage.Params, 1)
	assert.True(t, usage.Params[0].Required)
}

func TestBuildUsage_EmbedderBinaryName(t *testing.T) {
	t.Parallel()
	sol := &solution.Solution{
		Metadata: solution.Metadata{Name: "app"},
		Spec: solution.Spec{
			Workflow: &action.Workflow{
				Actions: map[string]*action.Action{
					"build": {Description: "Build it"},
				},
			},
		},
	}
	usage, err := BuildUsage(context.Background(), sol, "solution.yaml", "mycli")
	require.NoError(t, err)
	assert.Equal(t, "mycli run solution -f ./solution.yaml", usage.Run)
	require.Len(t, usage.Actions, 1)
	// Default action (not explicit, no when) -> base run command (with source)
	// and the embedder binary name.
	assert.True(t, usage.Actions[0].Default)
	assert.Equal(t, "mycli run solution -f ./solution.yaml", usage.Actions[0].Command)
}

func TestBuildUsage_NoRunnableErrors(t *testing.T) {
	t.Parallel()
	sol := &solution.Solution{Metadata: solution.Metadata{Name: "empty"}}
	_, err := BuildUsage(context.Background(), sol, "solution.yaml", "scafctl")
	require.Error(t, err)
}

// Finally actions also contribute discovered allowed values from their when-clauses.
func TestBuildUsage_FinallyActionsDiscovered(t *testing.T) {
	t.Parallel()
	sol := &solution.Solution{
		Metadata: solution.Metadata{Name: "app"},
		Spec: solution.Spec{
			Resolvers: map[string]*resolver.Resolver{
				"mode": paramResolver("mode", "normal"),
			},
			Workflow: &action.Workflow{
				Actions: map[string]*action.Action{
					"build": {Description: "Build"},
				},
				Finally: map[string]*action.Action{
					"cleanup": {
						Description: "Cleanup on teardown",
						When:        whenCondition(`_.mode == "teardown"`),
					},
				},
			},
		},
	}
	usage, err := BuildUsage(context.Background(), sol, "solution.yaml", "scafctl")
	require.NoError(t, err)
	require.Len(t, usage.Params, 1)
	// "teardown" is discovered from the finally action's when-clause.
	assert.Contains(t, usage.Params[0].AllowedValues, "teardown")
}

// A resolver-only solution (no workflow) yields no actions and no discovered values.
func TestBuildUsage_ResolverOnly(t *testing.T) {
	t.Parallel()
	sol := &solution.Solution{
		Metadata: solution.Metadata{Name: "app", Description: "desc"},
		Spec: solution.Spec{
			Resolvers: map[string]*resolver.Resolver{
				"x": paramResolver("x", "default-x"),
			},
		},
	}
	usage, err := BuildUsage(context.Background(), sol, "solution.yaml", "scafctl")
	require.NoError(t, err)
	assert.Equal(t, "scafctl run resolver -f ./solution.yaml", usage.Run)
	assert.Empty(t, usage.Actions)
	require.Len(t, usage.Params, 1)
	assert.Empty(t, usage.Params[0].AllowedValues)
}

func BenchmarkBuildUsage(b *testing.B) {
	sol := &solution.Solution{
		Metadata: solution.Metadata{Name: "app"},
		Spec: solution.Spec{
			Resolvers: map[string]*resolver.Resolver{
				"action": paramResolver("action", "show"),
			},
			Workflow: &action.Workflow{
				Actions: map[string]*action.Action{
					"show":    {Description: "Show", When: whenCondition(`_.action == "show"`)},
					"refresh": {Description: "Refresh", When: whenCondition(`_.action == "refresh"`)},
				},
			},
		},
	}
	ctx := context.Background()
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		_, _ = BuildUsage(ctx, sol, "solution.yaml", "scafctl")
	}
}

// C: when the parameter provider's inputs.key differs from the resolver name,
// allowed values (discovered by resolver name via when-clauses) must attach to
// the CLI key, and the -r command must use the CLI key.
func TestBuildUsage_ParamKeyDiffersFromResolverName(t *testing.T) {
	t.Parallel()
	// Resolver named "environment" but CLI key is "env".
	envResolver := &resolver.Resolver{
		Type: "string",
		Resolve: &resolver.ResolvePhase{
			With: []resolver.ProviderSource{
				{Provider: "parameter", Inputs: map[string]*resolver.ValueRef{
					"key":     {Literal: "env"},
					"default": {Literal: "dev"},
				}},
			},
		},
	}
	sol := &solution.Solution{
		Metadata: solution.Metadata{Name: "app"},
		Spec: solution.Spec{
			Resolvers: map[string]*resolver.Resolver{"environment": envResolver},
			Workflow: &action.Workflow{
				Actions: map[string]*action.Action{
					"deploy": {
						Description: "Deploy",
						// when references the RESOLVER name, not the CLI key.
						When: whenCondition(`_.environment == "prod"`),
					},
				},
			},
		},
	}
	usage, err := BuildUsage(context.Background(), sol, "solution.yaml", "scafctl")
	require.NoError(t, err)

	// Parameter is displayed by its CLI key.
	require.Len(t, usage.Params, 1)
	assert.Equal(t, "env", usage.Params[0].Name)
	// Allowed value discovered from the resolver-name when-clause attaches to it.
	assert.Contains(t, usage.Params[0].AllowedValues, "prod")

	// The action command uses the CLI key (-r env=prod), not the resolver name.
	require.Len(t, usage.Actions, 1)
	assert.Equal(t, "scafctl run solution -f ./solution.yaml -r env=prod", usage.Actions[0].Command)
}

// D: a compound when-clause that is not fully reducible must NOT produce a
// misleading -r command (it would not actually satisfy the whole gate).
func TestBuildUsage_CompoundWhenNoMisleadingCommand(t *testing.T) {
	t.Parallel()
	sol := &solution.Solution{
		Metadata: solution.Metadata{Name: "app"},
		Spec: solution.Spec{
			Resolvers: map[string]*resolver.Resolver{
				"mode": paramResolver("mode", "normal"),
			},
			Workflow: &action.Workflow{
				Actions: map[string]*action.Action{
					"go": {
						Description: "Go",
						When:        whenCondition(`_.mode == "prod" && _.enabled`),
					},
				},
			},
		},
	}
	usage, err := BuildUsage(context.Background(), sol, "solution.yaml", "scafctl")
	require.NoError(t, err)
	require.Len(t, usage.Actions, 1)
	// Falls back to the base command (no misleading -r mode=prod).
	assert.Equal(t, "scafctl run solution -f ./solution.yaml", usage.Actions[0].Command)
}

// E: generated -r values with spaces/metacharacters are shell-quoted.
func TestBuildUsage_ShellQuotesValues(t *testing.T) {
	t.Parallel()
	sol := &solution.Solution{
		Metadata: solution.Metadata{Name: "app"},
		Spec: solution.Spec{
			Resolvers: map[string]*resolver.Resolver{
				"mode": paramResolver("mode", "normal"),
			},
			Workflow: &action.Workflow{
				Actions: map[string]*action.Action{
					"run": {
						Description: "Run",
						When:        whenCondition(`_.mode == "dry run"`),
					},
				},
			},
		},
	}
	usage, err := BuildUsage(context.Background(), sol, "solution.yaml", "scafctl")
	require.NoError(t, err)
	require.Len(t, usage.Actions, 1)
	assert.Equal(t, "scafctl run solution -f ./solution.yaml -r "+shellquote.QuoteKeyValue("mode", "dry run"), usage.Actions[0].Command)
}

// #345 completeness: the usage view surfaces displayName, tags, links, and
// per-parameter example.
func TestBuildUsage_MetadataFields(t *testing.T) {
	t.Parallel()

	// parameter resolver with an example.
	actionResolver := &resolver.Resolver{
		Type:        "string",
		Description: "What to do",
		Example:     "refresh",
		Resolve: &resolver.ResolvePhase{
			With: []resolver.ProviderSource{
				{Provider: "parameter", Inputs: map[string]*resolver.ValueRef{
					"key":     {Literal: "action"},
					"default": {Literal: "show"},
				}},
			},
		},
	}
	sol := &solution.Solution{
		Metadata: solution.Metadata{
			Name:        "tf-registry",
			DisplayName: "Terraform Registry",
			Description: "Discovers modules",
			Tags:        []string{"terraform", "registry"},
			Links: []solution.Link{
				{Name: "Docs", URL: "https://example.com/docs"},
				{Name: "Source", URL: "https://github.com/example/tf"},
				{URL: "https://example.com/nameless"}, // nameless link
			},
			Usage: &spec.Usage{
				Details: "Long-form prose about how this works.",
			},
		},
		Spec: solution.Spec{
			Resolvers: map[string]*resolver.Resolver{"action": actionResolver},
			Workflow: &action.Workflow{
				Actions: map[string]*action.Action{
					"go": {Description: "Go", When: whenCondition(`_.action == "go"`)},
				},
			},
		},
	}

	usage, err := BuildUsage(context.Background(), sol, "solution.yaml", "scafctl")
	require.NoError(t, err)

	assert.Equal(t, "Terraform Registry", usage.DisplayName)
	assert.Equal(t, []string{"terraform", "registry"}, usage.Tags)
	require.Len(t, usage.Links, 3)
	assert.Equal(t, "Docs", usage.Links[0].Name)
	assert.Equal(t, "https://example.com/docs", usage.Links[0].URL)
	// Nameless link is preserved with an empty name.
	assert.Empty(t, usage.Links[2].Name)
	assert.Equal(t, "https://example.com/nameless", usage.Links[2].URL)

	require.Len(t, usage.Params, 1)
	assert.Equal(t, "refresh", usage.Params[0].Example)

	assert.Equal(t, "Long-form prose about how this works.", usage.Details)
}

func TestAllActionsExplicit(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		workflow *action.Workflow
		want     bool
	}{
		{
			name:     "nil workflow",
			workflow: nil,
			want:     false,
		},
		{
			name:     "empty actions",
			workflow: &action.Workflow{},
			want:     false,
		},
		{
			name: "finally-only workflow",
			workflow: &action.Workflow{
				Finally: map[string]*action.Action{
					"cleanup": {Explicit: true},
				},
			},
			want: false,
		},
		{
			name: "only nil action entries",
			workflow: &action.Workflow{
				Actions: map[string]*action.Action{
					"ghost": nil,
				},
			},
			want: false,
		},
		{
			name: "mixed explicit and default",
			workflow: &action.Workflow{
				Actions: map[string]*action.Action{
					"build":   {Explicit: false},
					"release": {Explicit: true},
				},
			},
			want: false,
		},
		{
			name: "when-gated non-explicit action",
			workflow: &action.Workflow{
				Actions: map[string]*action.Action{
					"show":    {When: whenCondition(`_.action == "show"`)},
					"cleanup": {Explicit: true},
				},
			},
			want: false,
		},
		{
			name: "all non-nil actions explicit",
			workflow: &action.Workflow{
				Actions: map[string]*action.Action{
					"build": {Explicit: true},
					"lint":  {Explicit: true},
					"nil":   nil,
				},
			},
			want: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.want, AllActionsExplicit(tc.workflow))
		})
	}
}

func TestBuildUsage_AllActionsExplicitAndAlias(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	sol := &solution.Solution{
		Metadata: solution.Metadata{Name: "ci-tasks"},
		Spec: solution.Spec{
			Workflow: &action.Workflow{
				Actions: map[string]*action.Action{
					"build": {
						Alias:       "b",
						Description: "Compile binary",
						Explicit:    true,
					},
					"lint": {
						Description: "Run linters",
						Explicit:    true,
					},
				},
			},
		},
	}

	// BuildRunCommand keeps "run solution" for non-usage callers (inspect solution, get_run_command).
	runCmd, err := BuildRunCommand(sol, "actions.yaml", "scafctl")
	require.NoError(t, err)
	assert.Equal(t, "scafctl run solution", runCmd.Subcommand)

	usage, err := BuildUsage(ctx, sol, "actions.yaml", "scafctl")
	require.NoError(t, err)
	assert.Equal(t, "scafctl run action <name>", usage.Run)
	require.Len(t, usage.Actions, 2)
	assert.Equal(t, "build", usage.Actions[0].Name)
	assert.Equal(t, "b", usage.Actions[0].Alias)
	assert.False(t, usage.Actions[0].Default)
	assert.Equal(t, "scafctl run action build -f ./actions.yaml", usage.Actions[0].Command)
	assert.Equal(t, "lint", usage.Actions[1].Name)
	assert.Empty(t, usage.Actions[1].Alias)
	assert.Equal(t, "scafctl run action lint -f ./actions.yaml", usage.Actions[1].Command)

	// Embedder binary name and stdin (-f -) source preservation.
	stdinUsage, err := BuildUsage(ctx, sol, "-", "mycli")
	require.NoError(t, err)
	assert.Equal(t, "mycli run action <name>", stdinUsage.Run)
	assert.Equal(t, "mycli run action build -f -", stdinUsage.Actions[0].Command)

	// URL, catalog, and remote OCI references convert to "-s <ref>" for explicit actions.
	for _, tc := range []struct {
		resolvedPath string
		rawPath      string
		wantCmd      string
	}{
		{
			resolvedPath: "https://example.com/actions.yaml",
			rawPath:      "https://example.com/actions.yaml",
			wantCmd:      "scafctl run action build -s https://example.com/actions.yaml",
		},
		{
			resolvedPath: "catalog:my-app@1.0.0",
			rawPath:      "my-app@1.0.0",
			wantCmd:      "scafctl run action build -s my-app@1.0.0",
		},
		{
			resolvedPath: "remote:ghcr.io/org/app@1.0.0",
			rawPath:      "ghcr.io/org/app@1.0.0",
			wantCmd:      "scafctl run action build -s ghcr.io/org/app@1.0.0",
		},
	} {
		refSol := *sol
		refSol.SetPath(tc.resolvedPath)
		refUsage, refErr := BuildUsage(ctx, &refSol, tc.rawPath, "scafctl")
		require.NoError(t, refErr)
		assert.Equal(t, tc.wantCmd, refUsage.Actions[0].Command)
	}

	// Catalog, version constraint, and pre-release selectors are preserved on both
	// default ("run solution ...") and explicit ("run action <name> -s ...") commands.
	scopedSol := &solution.Solution{
		Metadata: solution.Metadata{Name: "scoped-app"},
		Spec: solution.Spec{
			Workflow: &action.Workflow{
				Actions: map[string]*action.Action{
					"check":   {Description: "Default check"},
					"release": {Description: "Explicit release", Explicit: true},
				},
			},
		},
	}
	scopedSol.SetPath("catalog:official:scoped-app")
	scopedEntries := BuildActionList(
		ctx,
		scopedSol,
		"scoped-app",
		"scafctl",
		WithCatalog("official"),
		WithVersionConstraint("^1.0.0"),
		WithPreRelease(true),
	)
	require.Len(t, scopedEntries, 2)
	assert.Equal(t, `scafctl run solution scoped-app --catalog official --version "^1.0.0" --pre-release`, scopedEntries[0].Command)
	assert.Equal(t, `scafctl run action release -s scoped-app --catalog official --version "^1.0.0" --pre-release`, scopedEntries[1].Command)

	// Paths containing spaces, trailing whitespace, and URL query metacharacters
	// are shell-quoted consistently across default, when-gated, and explicit actions.
	mixedSol := &solution.Solution{
		Metadata: solution.Metadata{Name: "mixed-tasks"},
		Spec: solution.Spec{
			Resolvers: map[string]*resolver.Resolver{
				"mode": paramResolver("mode", "dev"),
			},
			Workflow: &action.Workflow{
				Actions: map[string]*action.Action{
					"check":   {Description: "Default check"},
					"deploy":  {Description: "Gated deploy", When: whenCondition(`_.mode == "prod"`)},
					"release": {Description: "Explicit release", Explicit: true},
				},
			},
		},
	}
	for _, tc := range []struct {
		name        string
		resolved    string
		rawPath     string
		wantCheck   string
		wantDeploy  string
		wantRelease string
	}{
		{
			name:        "relative path with spaces",
			resolved:    "/workspace/task files/actions.yaml",
			rawPath:     "task files/actions.yaml",
			wantCheck:   `scafctl run solution -f "./task files/actions.yaml"`,
			wantDeploy:  `scafctl run solution -f "./task files/actions.yaml" -r mode=prod`,
			wantRelease: `scafctl run action release -f "./task files/actions.yaml"`,
		},
		{
			name:        "filename with trailing whitespace",
			resolved:    "/tmp/actions.yaml ",
			rawPath:     "/tmp/actions.yaml ",
			wantCheck:   `scafctl run solution -f "/tmp/actions.yaml "`,
			wantDeploy:  `scafctl run solution -f "/tmp/actions.yaml " -r mode=prod`,
			wantRelease: `scafctl run action release -f "/tmp/actions.yaml "`,
		},
		{
			name:        "URL with query metacharacters",
			resolved:    "https://example.com/actions.yaml?a=1&b=2",
			rawPath:     "https://example.com/actions.yaml?a=1&b=2",
			wantCheck:   `scafctl run solution "https://example.com/actions.yaml?a=1&b=2"`,
			wantDeploy:  `scafctl run solution "https://example.com/actions.yaml?a=1&b=2" -r mode=prod`,
			wantRelease: `scafctl run action release -s "https://example.com/actions.yaml?a=1&b=2"`,
		},
	} {
		s := *mixedSol
		s.SetPath(tc.resolved)
		entries := BuildActionList(ctx, &s, tc.rawPath, "scafctl")
		require.Len(t, entries, 3, tc.name)
		assert.Equal(t, tc.wantCheck, entries[0].Command, tc.name)
		assert.Equal(t, tc.wantDeploy, entries[1].Command, tc.name)
		assert.Equal(t, tc.wantRelease, entries[2].Command, tc.name)
	}
}

func TestBuildActionList(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("empty and non-workflow solutions return non-nil empty slice", func(t *testing.T) {
		t.Parallel()
		for _, sol := range []*solution.Solution{
			nil,
			{Metadata: solution.Metadata{Name: "empty"}},
			{
				Metadata: solution.Metadata{Name: "resolver-only"},
				Spec: solution.Spec{
					Resolvers: map[string]*resolver.Resolver{"x": paramResolver("x", "val")},
				},
			},
			{
				Metadata: solution.Metadata{Name: "finally-only"},
				Spec: solution.Spec{
					Workflow: &action.Workflow{
						Finally: map[string]*action.Action{"cleanup": {Description: "Clean"}},
					},
				},
			},
		} {
			entries := BuildActionList(ctx, sol, "solution.yaml", "scafctl")
			require.NotNil(t, entries)
			assert.Empty(t, entries)
			raw, err := json.Marshal(entries)
			require.NoError(t, err)
			assert.Equal(t, "[]", string(raw))
		}
	})

	t.Run("entries carry all keys without omitempty in JSON and YAML", func(t *testing.T) {
		t.Parallel()
		sol := &solution.Solution{
			Metadata: solution.Metadata{Name: "tasks"},
			Spec: solution.Spec{
				Workflow: &action.Workflow{
					Actions: map[string]*action.Action{
						"build": {
							Alias:       "b",
							Description: "Build project",
						},
						"release": {
							Explicit: true,
						},
					},
				},
			},
		}

		entries := BuildActionList(ctx, sol, "actions.yaml", "mycli")
		require.Len(t, entries, 2)

		assert.Equal(t, ActionListEntry{
			Name:        "build",
			Alias:       "b",
			Default:     true,
			Description: "Build project",
			Command:     "mycli run solution -f ./actions.yaml",
		}, entries[0])
		assert.Equal(t, ActionListEntry{
			Name:        "release",
			Alias:       "",
			Default:     false,
			Description: "",
			Command:     "mycli run action release -f ./actions.yaml",
		}, entries[1])

		rawJSON, err := json.Marshal(entries)
		require.NoError(t, err)
		var decodedJSON []map[string]any
		require.NoError(t, json.Unmarshal(rawJSON, &decodedJSON))
		for _, item := range decodedJSON {
			assert.Contains(t, item, "name")
			assert.Contains(t, item, "alias")
			assert.Contains(t, item, "default")
			assert.Contains(t, item, "description")
			assert.Contains(t, item, "command")
		}

		rawYAML, err := yaml.Marshal(entries)
		require.NoError(t, err)
		var decodedYAML []map[string]any
		require.NoError(t, yaml.Unmarshal(rawYAML, &decodedYAML))
		for _, item := range decodedYAML {
			assert.Contains(t, item, "name")
			assert.Contains(t, item, "alias")
			assert.Contains(t, item, "default")
			assert.Contains(t, item, "description")
			assert.Contains(t, item, "command")
		}
	})
}

func TestFormatAvailableActions(t *testing.T) {
	t.Parallel()

	assert.Empty(t, FormatAvailableActions(nil))

	lines := FormatAvailableActions([]ActionUsage{
		{Name: "build", Alias: "b", Description: "Compile\n\tthe \x1b[31mbinary\x1b[0m"},
		{Name: "check", Default: true, Description: "Run checks"},
		{Name: "clean"},
	})
	assert.Equal(t, []string{
		"  build (b)        Compile the binary",
		"  check (default)  Run checks",
		"  clean",
	}, lines)
}

func BenchmarkBuildActionList(b *testing.B) {
	sol := &solution.Solution{
		Metadata: solution.Metadata{Name: "tasks"},
		Spec: solution.Spec{
			Workflow: &action.Workflow{
				Actions: map[string]*action.Action{
					"build":   {Alias: "b", Description: "Build binary", Explicit: true},
					"lint":    {Alias: "l", Description: "Run linters", Explicit: true},
					"test":    {Alias: "t", Description: "Run tests", Explicit: true},
					"release": {Description: "Publish release", Explicit: true},
				},
			},
		},
	}
	ctx := context.Background()
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		_ = BuildActionList(ctx, sol, "actions.yaml", "scafctl")
	}
}

func TestFormatParamDefault(t *testing.T) {
	t.Parallel()

	var nilSlice []string
	var nilPtr *string
	strVal := "hello"

	omitted := []any{
		nil,
		"",
		[]any{},
		[]string{},
		nilSlice,
		map[string]any{},
		map[string]string{},
		nilPtr,
	}
	for _, v := range omitted {
		got, ok := FormatParamDefault(v)
		assert.False(t, ok, "expected empty/nil default %#v to be omitted", v)
		assert.Empty(t, got)
	}

	valStr, ok := FormatParamDefault("prod")
	require.True(t, ok)
	assert.Equal(t, "prod", valStr)

	ptrStr, ok := FormatParamDefault(&strVal)
	require.True(t, ok)
	assert.Equal(t, "hello", ptrStr)

	boolStr, ok := FormatParamDefault(false)
	require.True(t, ok)
	assert.Equal(t, "false", boolStr)

	intStr, ok := FormatParamDefault(0)
	require.True(t, ok)
	assert.Equal(t, "0", intStr)

	sliceStr, ok := FormatParamDefault([]any{"amd64", "arm64"})
	require.True(t, ok)
	assert.Equal(t, `["amd64","arm64"]`, sliceStr)

	mapStr, ok := FormatParamDefault(map[string]any{"env": "dev"})
	require.True(t, ok)
	assert.Equal(t, `{"env":"dev"}`, mapStr)
}

func TestBuildUsage_ScopedParamsInternalActionsAndActionDrilldown(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	// Build a multi-entrypoint solution with:
	// - default workflow action "scaffold" -> internal step "writeFiles" -> param "projectName"
	// - explicit action "initRepo" (alias "ir") -> dependsOn internal explicit "prepareRepo" -> internal resolver "repoEndpoint" -> param "repoName"
	// - explicit action "bakeImage" -> param "baseImage"
	// - internal parameter "internalDebug" (hidden unless --all)
	// - finally action referencing "auditTag" (excluded from per-action rows, included in -a drill-down)
	projectExpr := celexp.Expression("_.projectName")
	endpointExpr := celexp.Expression("'https://git.example.com/' + _.repoName")
	prepInputExpr := celexp.Expression("_.repoEndpoint + ':' + _.internalDebug")
	bakeInputExpr := celexp.Expression("_.baseImage")
	auditExpr := celexp.Expression("_.auditTag")

	internalParam := paramResolver("internalDebug", "off")
	internalParam.Internal = true

	sol := &solution.Solution{
		Metadata: solution.Metadata{
			Name:        "starter-kit",
			Description: "Starter kit workflow",
		},
		Spec: solution.Spec{
			Resolvers: map[string]*resolver.Resolver{
				"projectName":   paramResolver("projectName", "demo"),
				"repoName":      paramResolver("repoName", nil),
				"baseImage":     paramResolver("baseImage", "registry.access.redhat.com/ubi9/ubi-minimal"),
				"auditTag":      paramResolver("auditTag", "ci"),
				"internalDebug": internalParam,
				"repoEndpoint": {
					Name:     "repoEndpoint",
					Type:     "string",
					Internal: true,
					Resolve: &resolver.ResolvePhase{
						With: []resolver.ProviderSource{
							{
								Provider: "cel",
								Inputs: map[string]*resolver.ValueRef{
									"expression": {Literal: string(endpointExpr)},
								},
							},
						},
					},
				},
			},
			Workflow: &action.Workflow{
				Actions: map[string]*action.Action{
					"scaffold": {
						Name:        "scaffold",
						Alias:       "sc",
						Description: "Generate starter files",
						DependsOn:   []string{"writeFiles"},
					},
					"writeFiles": {
						Name:        "writeFiles",
						Description: "Internal file writer",
						Internal:    true,
						Inputs:      map[string]*spec.ValueRef{"msg": {Expr: &projectExpr}},
					},
					"initRepo": {
						Name:        "initRepo",
						Alias:       "ir",
						Description: "Initialize repository",
						Explicit:    true,
						DependsOn:   []string{"prepareRepo"},
					},
					"prepareRepo": {
						Name:        "prepareRepo",
						Description: "Internal repo prep",
						Explicit:    true,
						Internal:    true,
						Inputs:      map[string]*spec.ValueRef{"msg": {Expr: &prepInputExpr}},
					},
					"bakeImage": {
						Name:        "bakeImage",
						Description: "Build container image",
						Explicit:    true,
						Inputs:      map[string]*spec.ValueRef{"msg": {Expr: &bakeInputExpr}},
					},
				},
				Finally: map[string]*action.Action{
					"audit": {
						Name:        "audit",
						Description: "Emit audit log",
						Inputs:      map[string]*spec.ValueRef{"msg": {Expr: &auditExpr}},
					},
				},
			},
		},
	}
	sol.SetPath("catalog:starter-kit")

	// 1. Default top-level usage:
	// - Run includes catalog target ("starter-kit")
	// - Internal steps (writeFiles, prepareRepo) are hidden
	// - Top-level Params retain default-workflow + finally params (projectName, auditTag) AND required parameters (repoName) that bare 'run solution' resolves, while omitting optional explicit-only (baseImage) and internal (internalDebug) parameters
	// - Each entrypoint lists its own transitive parameters (without repeating global finally auditTag)
	usage, err := BuildUsage(ctx, sol, "starter-kit", "mycli")
	require.NoError(t, err)
	assert.Equal(t, "mycli run solution starter-kit", usage.Run)

	topParamNames := make([]string, 0, len(usage.Params))
	for _, p := range usage.Params {
		topParamNames = append(topParamNames, p.Name)
	}
	assert.Equal(t, []string{"auditTag", "projectName", "repoName"}, topParamNames)

	actByName := make(map[string]ActionUsage, len(usage.Actions))
	for _, a := range usage.Actions {
		actByName[a.Name] = a
	}
	require.Len(t, usage.Actions, 3)
	assert.NotContains(t, actByName, "writeFiles")
	assert.NotContains(t, actByName, "prepareRepo")
	assert.Equal(t, []string{"projectName"}, actByName["scaffold"].Parameters)
	// initRepo -> prepareRepo (internal action) -> repoEndpoint (internal resolver) -> repoName (public param); internalDebug hidden!
	assert.Equal(t, []string{"repoName"}, actByName["initRepo"].Parameters)
	assert.Equal(t, []string{"baseImage"}, actByName["bakeImage"].Parameters)

	// BuildActionList also excludes internal actions by default and includes them with WithIncludeInternal(true).
	listDefault := BuildActionList(ctx, sol, "starter-kit", "mycli")
	assert.Len(t, listDefault, 3)
	listAll := BuildActionList(ctx, sol, "starter-kit", "mycli", WithIncludeInternal(true))
	assert.Len(t, listAll, 5)

	// 2. Drill-down by alias (-a ir): scopes Params to initRepo + prepareRepo + finally (auditTag, repoName), sets Run to action command.
	drillUsage, err := BuildUsage(ctx, sol, "starter-kit", "mycli", WithAction("ir"))
	require.NoError(t, err)
	assert.Equal(t, "mycli run action initRepo -s starter-kit", drillUsage.Run)
	require.Len(t, drillUsage.Actions, 1)
	assert.Equal(t, "initRepo", drillUsage.Actions[0].Name)
	drillParams := make([]string, 0, len(drillUsage.Params))
	for _, p := range drillUsage.Params {
		drillParams = append(drillParams, p.Name)
	}
	assert.Equal(t, []string{"auditTag", "repoName"}, drillParams)

	// 2b. Drill-down on non-explicit action by alias (-a sc): appends canonical --action scaffold and excludes explicit-only required repoName.
	scaffoldDrill, err := BuildUsage(ctx, sol, "starter-kit", "mycli", WithAction("sc"))
	require.NoError(t, err)
	assert.Equal(t, "mycli run solution starter-kit --action scaffold", scaffoldDrill.Run)
	require.Len(t, scaffoldDrill.Actions, 1)
	assert.Equal(t, "mycli run solution starter-kit --action scaffold", scaffoldDrill.Actions[0].Command)
	scaffoldDrillParams := make([]string, 0, len(scaffoldDrill.Params))
	for _, p := range scaffoldDrill.Params {
		scaffoldDrillParams = append(scaffoldDrillParams, p.Name)
	}
	assert.Equal(t, []string{"auditTag", "projectName"}, scaffoldDrillParams)

	// 2c. When every action is explicit (Run is 'run action <name>'), action-specific required params are not promoted to top-level.
	allExplicitSol := &solution.Solution{
		Metadata: solution.Metadata{Name: "all-exp"},
		Spec: solution.Spec{
			Resolvers: map[string]*resolver.Resolver{
				"repoName": paramResolver("repoName", nil),
			},
			Workflow: &action.Workflow{
				Actions: map[string]*action.Action{
					"initRepo": {
						Name:     "initRepo",
						Explicit: true,
						Inputs:   map[string]*spec.ValueRef{"msg": {Expr: &endpointExpr}},
					},
				},
			},
		},
	}
	allExplicitUsage, err := BuildUsage(ctx, allExplicitSol, "actions.yaml", "mycli")
	require.NoError(t, err)
	assert.Equal(t, "mycli run action <name>", allExplicitUsage.Run)
	assert.Empty(t, allExplicitUsage.Params)

	// 2d. Default action with zero resolver refs still retains required explicit-action params for bare 'run solution'.
	zeroDefaultRefsSol := &solution.Solution{
		Metadata: solution.Metadata{Name: "zero-default-refs"},
		Spec: solution.Spec{
			Resolvers: map[string]*resolver.Resolver{
				"repoName":  paramResolver("repoName", nil),
				"baseImage": paramResolver("baseImage", "registry.access.redhat.com/ubi9/ubi-minimal"),
			},
			Workflow: &action.Workflow{
				Actions: map[string]*action.Action{
					"check": {Name: "check", Description: "Zero-ref default check"},
					"initRepo": {
						Name:     "initRepo",
						Explicit: true,
						Inputs:   map[string]*spec.ValueRef{"msg": {Expr: &endpointExpr}},
					},
					"bakeImage": {
						Name:     "bakeImage",
						Explicit: true,
						Inputs:   map[string]*spec.ValueRef{"msg": {Expr: &bakeInputExpr}},
					},
				},
			},
		},
	}
	zeroDefaultUsage, err := BuildUsage(ctx, zeroDefaultRefsSol, "solution.yaml", "mycli")
	require.NoError(t, err)
	require.Len(t, zeroDefaultUsage.Params, 1)
	assert.Equal(t, "repoName", zeroDefaultUsage.Params[0].Name)

	// 3. Drill-down on internal action directly succeeds; adding WithIncludeInternal(true) also reveals internalDebug.
	internalDrill, err := BuildUsage(ctx, sol, "starter-kit", "mycli", WithAction("prepareRepo"), WithIncludeInternal(true))
	require.NoError(t, err)
	require.Len(t, internalDrill.Actions, 1)
	assert.True(t, internalDrill.Actions[0].Internal)
	internalDrillParams := make([]string, 0, len(internalDrill.Params))
	for _, p := range internalDrill.Params {
		internalDrillParams = append(internalDrillParams, p.Name)
	}
	assert.Equal(t, []string{"auditTag", "internalDebug", "repoName"}, internalDrillParams)

	// 4. Unknown action error hides internal actions by default, reveals them with WithIncludeInternal(true).
	_, err = BuildUsage(ctx, sol, "starter-kit", "mycli", WithAction("unknown"))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "available: bakeImage, initRepo, scaffold")
	assert.NotContains(t, err.Error(), "prepareRepo")

	_, err = BuildUsage(ctx, sol, "starter-kit", "mycli", WithAction("unknown"), WithIncludeInternal(true))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "prepareRepo")

	// 5. WithAction on resolver-only solution fails cleanly.
	resolverOnly := &solution.Solution{
		Metadata: solution.Metadata{Name: "res-only"},
		Spec:     solution.Spec{Resolvers: map[string]*resolver.Resolver{"x": paramResolver("x", "1")}},
	}
	_, err = BuildUsage(ctx, resolverOnly, "solution.yaml", "scafctl", WithAction("deploy"))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no workflow actions defined")
}

func TestBuildUsage_ConcurrentRaceSafeAndContextAndLookup(t *testing.T) {
	t.Parallel()

	const rawYAML = `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: race-test
  version: 1.0.0
spec:
  resolvers:
    env:
      type: string
      resolve:
        with:
          - provider: parameter
            inputs:
              key: env
              default: dev
    imageTag:
      type: string
      resolve:
        with:
          - provider: parameter
            inputs:
              key: imageTag
              default: latest
    internalGate:
      type: string
      internal: true
      resolve:
        with:
          - provider: parameter
            inputs:
              key: hiddenGateKey
              default: open
  workflow:
    actions:
      deploy:
        description: Deploy service
        when: '_.internalGate == "closed"'
        provider: custom-act
        inputs:
          payload: "static"
      bake:
        description: Bake image
        explicit: true
        provider: message
        inputs:
          message:
            expr: "_.imageTag"
`
	var sol solution.Solution
	require.NoError(t, sol.FromYAML([]byte(rawYAML)))
	assert.Empty(t, sol.Spec.Resolvers["env"].Name, "FromYAML leaves Resolver.Name empty on map entries")

	// Custom descriptor lookup extracts synthetic dependency on "env" from custom-act.
	lookup := func(name string) *provider.Descriptor {
		if name == "custom-act" {
			return &provider.Descriptor{
				ExtractDependencies: func(_ map[string]any) []string {
					return []string{"env"}
				},
			}
		}
		return nil
	}

	// Nil context defaults cleanly; canceled context fails fast.
	//nolint:staticcheck // Intentionally testing nil context guard.
	nilCtxUsage, err := BuildUsage(nil, &sol, "solution.yaml", "scafctl", WithDescriptorLookup(lookup))
	require.NoError(t, err)
	require.Len(t, nilCtxUsage.Actions, 2)
	// Internal parameter referenced in when-clause does not synthesize -r hiddenGateKey=closed without --all.
	assert.Equal(t, "scafctl run solution -f ./solution.yaml", nilCtxUsage.Actions[1].Command)
	// WithDescriptorLookup extracted "env" for custom-act.
	assert.Equal(t, []string{"env"}, nilCtxUsage.Actions[1].Parameters)

	withInternalUsage, err := BuildUsage(context.Background(), &sol, "solution.yaml", "scafctl", WithIncludeInternal(true))
	require.NoError(t, err)
	assert.Equal(t, "scafctl run solution -f ./solution.yaml -r hiddenGateKey=closed", withInternalUsage.Actions[1].Command)

	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = BuildUsage(canceledCtx, &sol, "solution.yaml", "scafctl")
	require.ErrorIs(t, err, context.Canceled)

	// Concurrent BuildUsage and BuildActionList calls on the same shared FromYAML
	// solution must not race or mutate sol.Spec.Resolvers[*].Name.
	done := make(chan struct{})
	for range 12 {
		go func() {
			defer func() { done <- struct{}{} }()
			u, uErr := BuildUsage(context.Background(), &sol, "solution.yaml", "scafctl", WithDescriptorLookup(lookup))
			assert.NoError(t, uErr)
			assert.NotNil(t, u)
			uAct, uActErr := BuildUsage(context.Background(), &sol, "solution.yaml", "scafctl", WithAction("bake"))
			assert.NoError(t, uActErr)
			assert.NotNil(t, uAct)
			list := BuildActionList(context.Background(), &sol, "solution.yaml", "scafctl")
			assert.Len(t, list, 2)
		}()
	}
	for range 12 {
		<-done
	}
	assert.Empty(t, sol.Spec.Resolvers["env"].Name, "BuildUsage must not mutate caller's Resolver structs")

	// Control characters are stripped before quoting so generated commands never
	// contain raw ESC/control bytes or ANSI-C bash-only $'...' escapes.
	assert.Equal(t, "helloworld", shellQuote("hello\x1bworld"))
	assert.Equal(t, shellquote.Quote("line\rbreak\nnext\ttab\\quote'"), shellQuote("line\rbreak\nnext\ttab\\quote'"))
	assert.NotContains(t, shellQuote("hello\x1bworld"), "\x1b")

	// Source path ending in ESC combined with a shell-metacharacter gate value
	// preserves balanced quoting on every generated command.
	escGateSol := &solution.Solution{
		Metadata: solution.Metadata{Name: "esc-gate"},
		Spec: solution.Spec{
			Resolvers: map[string]*resolver.Resolver{
				"mode": paramResolver("mode", "safe"),
			},
			Workflow: &action.Workflow{
				Actions: map[string]*action.Action{
					"probe": {
						Description: "Gated probe",
						When:        whenCondition(`_.mode == "; printf CHECK; #"`),
					},
				},
			},
		},
	}
	escUsage, err := BuildUsage(context.Background(), escGateSol, "/tmp/sol\x1b", "scafctl")
	require.NoError(t, err)
	assert.Equal(t, "scafctl run solution -f /tmp/sol", escUsage.Run)
	require.Len(t, escUsage.Actions, 1)
	assert.Equal(t, "scafctl run solution -f /tmp/sol -r "+shellquote.QuoteKeyValue("mode", "; printf CHECK; #"), escUsage.Actions[0].Command)
	assert.Equal(
		t,
		escUsage.Actions[0].Command,
		provdetail.SanitizeCommandText(escUsage.Actions[0].Command),
	)
}

func TestBuildUsage_WorkflowEnvActionScopedParameters(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	envRef := "targetEnv"
	msgText := "hello"
	cmdText := "deploy.sh"
	sol := &solution.Solution{
		Metadata: solution.Metadata{Name: "wf-env-usage"},
		Spec: solution.Spec{
			Resolvers: map[string]*resolver.Resolver{
				"targetEnv": paramResolver("env", "staging"),
			},
			Workflow: &action.Workflow{
				Env: map[string]*spec.ValueRef{
					"DEPLOY_ENV": {Resolver: &envRef},
				},
				Actions: map[string]*action.Action{
					"deploy": {
						Provider:    "exec",
						Description: "Deploy app",
						Explicit:    true,
						Inputs:      map[string]*spec.ValueRef{"command": {Literal: cmdText}},
					},
					"announce": {
						Provider:    "message",
						Description: "Print banner",
						Explicit:    true,
						Inputs:      map[string]*spec.ValueRef{"message": {Literal: msgText}},
					},
				},
			},
		},
	}

	usage, err := BuildUsage(ctx, sol, "actions.yaml", "scafctl")
	require.NoError(t, err)
	require.Len(t, usage.Actions, 2)

	byName := make(map[string]ActionUsage, len(usage.Actions))
	for _, a := range usage.Actions {
		byName[a.Name] = a
	}
	assert.Empty(t, byName["announce"].Parameters, "message action does not accept workflow.env")
	assert.Equal(t, []string{"env"}, byName["deploy"].Parameters, "exec action inherits workflow.env parameter in overview")
}

func TestBuildUsage_DefaultOutputDirScopedParameters(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	outRef := "outFolder"
	sol := &solution.Solution{
		Metadata: solution.Metadata{Name: "default-out-usage"},
		Spec: solution.Spec{
			Resolvers: map[string]*resolver.Resolver{
				"outFolder": paramResolver("outDir", "dist"),
			},
			Workflow: &action.Workflow{
				DefaultOutputDir: &spec.ValueRef{Resolver: &outRef},
				Actions: map[string]*action.Action{
					"deploy": {
						Provider:    "message",
						Description: "Say hi",
						Explicit:    true,
						Inputs:      map[string]*spec.ValueRef{"message": {Literal: "hi"}},
					},
				},
			},
		},
	}

	usage, err := BuildUsage(ctx, sol, "solution.yaml", "scafctl")
	require.NoError(t, err)
	require.Len(t, usage.Actions, 1)
	assert.Equal(t, []string{"outDir"}, usage.Actions[0].Parameters)
}

func BenchmarkBuildUsage_ScopedAction(b *testing.B) {
	tagExpr := celexp.Expression("_.imageTag")
	sol := &solution.Solution{
		Metadata: solution.Metadata{Name: "bench-scoped"},
		Spec: solution.Spec{
			Resolvers: map[string]*resolver.Resolver{
				"env":      paramResolver("env", "dev"),
				"imageTag": paramResolver("imageTag", "latest"),
			},
			Workflow: &action.Workflow{
				Actions: map[string]*action.Action{
					"deploy": {Description: "Deploy"},
					"bake": {
						Description: "Bake",
						Explicit:    true,
						DependsOn:   []string{"prep"},
					},
					"prep": {
						Description: "Prep",
						Explicit:    true,
						Internal:    true,
						Inputs:      map[string]*spec.ValueRef{"msg": {Expr: &tagExpr}},
					},
				},
			},
		},
	}
	ctx := context.Background()
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		_, _ = BuildUsage(ctx, sol, "solution.yaml", "scafctl", WithAction("bake"))
	}
}

func BenchmarkFormatParamDefault(b *testing.B) {
	vals := []any{"", "prod", []any{}, []any{"amd64", "arm64"}, map[string]any{}, map[string]any{"env": "dev"}}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		for _, v := range vals {
			_, _ = FormatParamDefault(v)
		}
	}
}

func TestBuildUsageCardData_OmitsStandaloneNameAndVersion(t *testing.T) {
	t.Parallel()

	u := &UsageInfo{
		Name:    "demo-app",
		Version: "1.2.3",
		Run:     "scafctl run solution demo-app",
		Params: []ParamUsage{
			{Name: "env", Type: "string", Required: true},
		},
		Actions: []ActionUsage{
			{Name: "deploy", Description: "Deploy app", Command: "scafctl run solution demo-app"},
		},
	}

	card := BuildUsageCardData(u)
	assert.Equal(t, "demo-app (1.2.3)", card["title"])
	_, hasName := card["name"]
	_, hasVersion := card["version"]
	assert.False(t, hasName, "standalone name key should be omitted so nested table Name columns stay visible")
	assert.False(t, hasVersion, "standalone version key should be omitted because version is in title")
	assert.NotEmpty(t, card["params"])
	assert.NotEmpty(t, card["actions"])
}

func TestBuildUsageCardData_SummarizesComplexDefaultsAndExamples(t *testing.T) {
	t.Parallel()

	u := &UsageInfo{
		Name: "complex-defaults",
		Params: []ParamUsage{
			{
				Name:    "items",
				Type:    "array",
				Default: []any{map[string]any{"port": 80}, map[string]any{"port": 443}},
				Example: []map[string]any{{"host": "a.internal"}},
			},
			{
				Name:    "tags",
				Type:    "object",
				Default: map[string]any{"a": "1", "b": "2", "c": "3", "d": "4"},
			},
			{
				Name:    "arches",
				Type:    "array",
				Default: []any{"amd64", "arm64"},
			},
			{
				Name:    "env",
				Type:    "string",
				Default: "dev",
			},
		},
	}

	card := BuildUsageCardData(u)
	params, ok := card["params"].([]map[string]any)
	require.True(t, ok)
	require.Len(t, params, 4)

	assert.Equal(t, "default: [2 items]", params[0]["status"])
	assert.Contains(t, params[0]["description"], "example: [1 item]")
	assert.Equal(t, "default: {4 keys}", params[1]["status"])
	assert.Equal(t, `default: ["amd64","arm64"]`, params[2]["status"])
	assert.Equal(t, "default: dev", params[3]["status"])
}
