// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package solutionprovider

import (
	"context"
	"path/filepath"
	"testing"

	"errors"

	"github.com/Masterminds/semver/v3"
	"github.com/oakwood-commons/scafctl/pkg/action"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/provider/official"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/spec"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAncestorStackFromContext_Empty(t *testing.T) {
	ctx := context.Background()
	stack := AncestorStackFromContext(ctx)
	assert.Nil(t, stack)
}

func TestWithAncestorStack(t *testing.T) {
	ctx := context.Background()
	stack := []string{"solution-a", "solution-b"}

	ctx = WithAncestorStack(ctx, stack)

	got := AncestorStackFromContext(ctx)
	assert.Equal(t, stack, got)
}

func TestPushAncestor_EmptyContext(t *testing.T) {
	ctx := context.Background()

	ctx, err := PushAncestor(ctx, "solution-a")
	require.NoError(t, err)

	stack := AncestorStackFromContext(ctx)
	assert.Equal(t, []string{"solution-a"}, stack)
}

func TestPushAncestor_AppendsToExisting(t *testing.T) {
	ctx := context.Background()

	ctx, err := PushAncestor(ctx, "solution-a")
	require.NoError(t, err)

	ctx, err = PushAncestor(ctx, "solution-b")
	require.NoError(t, err)

	stack := AncestorStackFromContext(ctx)
	assert.Equal(t, []string{"solution-a", "solution-b"}, stack)
}

func TestPushAncestor_DirectCycle(t *testing.T) {
	ctx := context.Background()

	ctx, err := PushAncestor(ctx, "solution-a")
	require.NoError(t, err)

	_, err = PushAncestor(ctx, "solution-a")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "circular reference detected")
	assert.Contains(t, err.Error(), "solution-a")
}

func TestPushAncestor_IndirectCycle(t *testing.T) {
	ctx := context.Background()

	ctx, err := PushAncestor(ctx, "solution-a")
	require.NoError(t, err)

	ctx, err = PushAncestor(ctx, "solution-b")
	require.NoError(t, err)

	_, err = PushAncestor(ctx, "solution-a")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "circular reference detected")
	assert.Contains(t, err.Error(), "solution-a")
	assert.Contains(t, err.Error(), "solution-b")
}

func TestPushAncestor_DoesNotMutateOriginalStack(t *testing.T) {
	ctx := context.Background()

	ctx1, err := PushAncestor(ctx, "solution-a")
	require.NoError(t, err)

	ctx2, err := PushAncestor(ctx1, "solution-b")
	require.NoError(t, err)

	stack1 := AncestorStackFromContext(ctx1)
	stack2 := AncestorStackFromContext(ctx2)

	assert.Equal(t, []string{"solution-a"}, stack1)
	assert.Equal(t, []string{"solution-a", "solution-b"}, stack2)
}

func TestCheckDepth_UnderLimit(t *testing.T) {
	ctx := context.Background()

	ctx, err := PushAncestor(ctx, "solution-a")
	require.NoError(t, err)

	err = CheckDepth(ctx, 5)
	assert.NoError(t, err)
}

func TestCheckDepth_AtLimit(t *testing.T) {
	ctx := context.Background()

	names := []string{"a", "b", "c"}
	for _, name := range names {
		var err error
		ctx, err = PushAncestor(ctx, name)
		require.NoError(t, err)
	}

	err := CheckDepth(ctx, 3)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "max nesting depth 3 exceeded")
}

func TestCheckDepth_EmptyStack(t *testing.T) {
	ctx := context.Background()

	err := CheckDepth(ctx, 10)
	assert.NoError(t, err)
}

func TestCanonicalize_URL(t *testing.T) {
	tests := []struct {
		input string
		want  string
	}{
		{"https://example.com/solution.yaml", "https://example.com/solution.yaml"},
		{"http://internal.corp/path/to/sol.yaml", "http://internal.corp/path/to/sol.yaml"},
	}

	for _, tt := range tests {
		t.Run(tt.input, func(t *testing.T) {
			got := Canonicalize(context.Background(), tt.input)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestCanonicalize_CatalogReference(t *testing.T) {
	tests := []struct {
		input string
		want  string
	}{
		{"deploy-to-k8s", "deploy-to-k8s"},
		{"deploy-to-k8s@2.0.0", "deploy-to-k8s@2.0.0"},
		{"my-solution@sha256:abc123", "my-solution@sha256:abc123"},
		{"ghcr.io/example-org/deploy-to-k8s@2.0.0", "ghcr.io/example-org/deploy-to-k8s@2.0.0"},
		{"oci://ghcr.io/example-org/deploy-to-k8s:latest", "oci://ghcr.io/example-org/deploy-to-k8s:latest"},
	}

	for _, tt := range tests {
		t.Run(tt.input, func(t *testing.T) {
			got := Canonicalize(context.Background(), tt.input)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestCanonicalize_AbsolutePath(t *testing.T) {
	got := Canonicalize(context.Background(), "/home/user/infra.yaml")
	assert.Equal(t, filepath.FromSlash("/home/user/infra.yaml"), got)
}

func TestCanonicalize_RelativePath(t *testing.T) {
	for _, rel := range []string{"./child.yaml", "child.json", "sub/child"} {
		got := Canonicalize(context.Background(), rel)
		assert.True(t, len(got) > len(rel), "expected absolute path for %s, got: %s", rel, got)
		assert.NotEqual(t, rel, got)
	}
}

func TestIsolatedContext_MasksParentDirectories(t *testing.T) {
	ctx := context.Background()
	ctx = provider.WithWorkingDirectory(ctx, "/parent/work")
	ctx = provider.WithSolutionDirectory(ctx, "/parent/solution")
	ctx = provider.WithOutputDirectory(ctx, "/parent/output")

	isolated := &isolatedContext{Context: ctx}

	workDir, hasWork := provider.WorkingDirectoryFromContext(isolated)
	assert.False(t, hasWork)
	assert.Empty(t, workDir)

	solDir, hasSol := provider.SolutionDirectoryFromContext(isolated)
	assert.False(t, hasSol)
	assert.Empty(t, solDir)

	// Output directory remains visible for child action writes.
	outDir, hasOut := provider.OutputDirectoryFromContext(isolated)
	assert.True(t, hasOut)
	assert.Equal(t, "/parent/output", outDir)
}

func TestResolveChildProvidersWithPolicy_CompositeRegistryFallbackChecksDependency(t *testing.T) {
	baseReg := provider.NewRegistry()
	compReg := provider.NewCompositeRegistryFromBase(baseReg)
	extGit := &mockProviderWithDesc{
		desc: &provider.Descriptor{
			Name:    "git",
			Version: semver.MustParse("0.4.1"),
		},
	}
	require.NoError(t, compReg.RegisterExternal(extGit,
		provider.WithCatalogName("official"),
		provider.WithRegistrationVersion(semver.MustParse("0.4.1")),
	))

	child := &solution.Solution{
		Metadata: solution.Metadata{Name: "child-git"},
		Spec: solution.Spec{
			Workflow: &action.Workflow{
				Actions: map[string]*action.Action{
					"status": {
						Provider: "git",
						Inputs:   map[string]*spec.ValueRef{"operation": {Literal: "status"}},
					},
				},
			},
		},
	}

	sentinel := errors.New("denied by policy")
	var checkedArtifact string
	ctx := WithChildRuntimePolicy(context.Background(), &ChildRuntimePolicy{
		CompositeRegistry: compReg,
		CheckDependency: func(dep solution.PluginDependency, cached bool) error {
			checkedArtifact = dep.ArtifactName()
			if cached {
				return sentinel
			}
			return nil
		},
	})
	ctx = WithOfficialProvidersCtx(ctx, official.NewRegistry())

	solProv := New()
	_, _, err := solProv.resolveChildProvidersWithPolicy(ctx, child, baseReg)
	require.ErrorIs(t, err, sentinel)
	assert.Equal(t, "git", checkedArtifact)
}
