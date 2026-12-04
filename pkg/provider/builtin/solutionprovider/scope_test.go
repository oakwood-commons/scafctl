// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package solutionprovider

import (
	"context"
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/solution/bundler"
	"github.com/oakwood-commons/scafctl/pkg/solution/execute"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestScopeContext(t *testing.T) {
	t.Parallel()

	root := &Scope{
		Solution:   &solution.Solution{Metadata: solution.Metadata{Name: "root"}},
		Lock:       &bundler.LockFile{Version: bundler.LockFileVersion},
		BundleRoot: "/bundle/root",
	}
	child := &Scope{Solution: &solution.Solution{Metadata: solution.Metadata{Name: "child"}}}

	tests := []struct {
		name string
		ctx  func() context.Context
		want *Scope
	}{
		{name: "none attached", ctx: context.Background, want: nil},
		{name: "root attached", ctx: func() context.Context { return WithScope(context.Background(), root) }, want: root},
		{name: "child replaces root", ctx: func() context.Context {
			return WithScope(WithScope(context.Background(), root), child)
		}, want: child},
		{name: "visible through isolated child context", ctx: func() context.Context {
			return &isolatedContext{Context: WithScope(context.Background(), root)}
		}, want: root},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert.Same(t, tt.want, ScopeFromContext(tt.ctx()))
		})
	}
}

func TestChildRegistryBuilderContext(t *testing.T) {
	t.Parallel()

	assert.Nil(t, ChildRegistryBuilderFromContext(context.Background()))

	reg := provider.NewRegistry()
	var gotLock *bundler.LockFile
	b := ChildRegistryBuilder(func(_ context.Context, _ *solution.Solution, lock *bundler.LockFile) (execute.ProviderLookup, func(), error) {
		gotLock = lock
		return reg, func() {}, nil
	})
	ctx := WithChildRegistryBuilder(context.Background(), b)

	got := ChildRegistryBuilderFromContext(ctx)
	require.NotNil(t, got)
	lock := &bundler.LockFile{Version: bundler.LockFileVersion}
	lookup, release, err := got(ctx, &solution.Solution{}, lock)
	require.NoError(t, err)
	require.NotNil(t, release)
	release()
	assert.Same(t, reg, lookup)
	assert.Same(t, lock, gotLock)
}
