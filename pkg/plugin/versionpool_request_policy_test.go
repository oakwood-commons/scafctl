// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package plugin

import (
	"context"
	"errors"
	"testing"

	"github.com/Masterminds/semver/v3"
	"github.com/oakwood-commons/scafctl/pkg/catalog"
	"github.com/oakwood-commons/scafctl/pkg/catalog/catalogindex"
	"github.com/oakwood-commons/scafctl/pkg/plugin/identity"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestVersionPool_RequestPolicyOnReuse verifies that request-scoped catalog
// policy (carried on the context) is re-evaluated when an already pooled or
// adopted plugin is reused, not only when it is fetched.
func TestVersionPool_RequestPolicyOnReuse(t *testing.T) {
	t.Parallel()

	dep := solution.PluginDependency{Name: "echo", Catalog: "official", Version: "1.0.0", Kind: solution.PluginKindProvider}
	errRequestRejected := errors.New("request rejects plugin")

	allowOnly := func(names ...string) context.Context {
		idx := catalogindex.FromConfig(nil).WithAllowed(names)
		return catalogindex.WithIndex(context.Background(), idx)
	}
	pluginPolicy := func(policies map[string]catalog.PluginPolicy) context.Context {
		idx := catalogindex.FromConfig(nil).WithPluginPolicies(policies)
		return catalogindex.WithIndex(context.Background(), idx)
	}

	tests := []struct {
		name    string
		reqCtx  context.Context
		wantErr error
	}{
		{name: "permissive request reuses the pooled plugin", reqCtx: context.Background()},
		{name: "request allowlist containing the catalog reuses it", reqCtx: allowOnly("official")},
		{name: "request allowlist excluding the catalog is rejected", reqCtx: allowOnly("corp"), wantErr: ErrPluginNotAllowed},
		{
			name:    "request per-catalog policy excluding the plugin is rejected",
			reqCtx:  pluginPolicy(map[string]catalog.PluginPolicy{"official": {Plugins: []string{"other"}}}),
			wantErr: ErrPluginNotAllowed,
		},
		{
			name:    "request plugin check rejection is surfaced",
			reqCtx:  WithFetchedPluginCheck(context.Background(), func(solution.PluginDependency, FetchResult) error { return errRequestRejected }),
			wantErr: errRequestRejected,
		},
	}

	for _, tt := range tests {
		t.Run("pooled/"+tt.name, func(t *testing.T) {
			t.Parallel()
			ff := &fakePluginFetcher{results: []FetchResult{{Version: "1.0.0", Path: "/fake/echo"}}}
			vp := NewVersionPool(context.Background(), ff, provider.NewCompositeRegistry(),
				WithVersionPoolClientSpawner(func(string, ...ClientOption) (*Client, error) {
					return NewClientFromPlugin(&stubPoolProviderPlugin{name: "echo", version: "1.0.0"}, "echo"), nil
				}))
			t.Cleanup(vp.Shutdown)

			// First request pools the plugin with no restrictions.
			first, err := vp.EnsureAndAcquire(context.Background(), []solution.PluginDependency{dep})
			require.NoError(t, err)
			first.Release()
			require.Equal(t, int32(1), ff.callCount())

			acq, err := vp.EnsureAndAcquire(tt.reqCtx, []solution.PluginDependency{dep})
			if tt.wantErr != nil {
				require.ErrorIs(t, err, tt.wantErr)
				assert.Nil(t, acq)
				assert.Equal(t, int32(1), ff.callCount(), "a rejected reuse must not fetch")
				assert.Equal(t, 403, PoolErrorHTTPStatus(err))
				return
			}
			require.NoError(t, err)
			acq.Release()
			assert.Equal(t, int32(1), ff.callCount(), "an allowed reuse must not fetch")
		})

		t.Run("adopted/"+tt.name, func(t *testing.T) {
			t.Parallel()
			ff := &fakePluginFetcher{}
			vp := NewVersionPool(context.Background(), ff, &fakeProviderRegistry{})
			t.Cleanup(vp.Shutdown)
			id := identity.NewPluginIdentity("echo", "official")
			vp.Adopt(id, semver.MustParse("1.0.0"), &Client{name: "echo", path: "/fake/echo"}, dep, []string{"echo"})

			acq, err := vp.EnsureAndAcquire(tt.reqCtx, []solution.PluginDependency{dep})
			if tt.wantErr != nil {
				require.ErrorIs(t, err, tt.wantErr)
				assert.Nil(t, acq)
				return
			}
			require.NoError(t, err)
			acq.Release()
		})
	}
}

func TestVersionPool_RequestPolicyOnReuse_PoolAllowlistStillBypassedForPinned(t *testing.T) {
	t.Parallel()

	dep := solution.PluginDependency{Name: "echo", Catalog: "official", Version: "1.0.0", Kind: solution.PluginKindProvider}
	// The pool-level allowlist excludes echo, yet a startup-adopted entry stays
	// usable because only the request policy (not pool allowlists) gates pinned
	// reuse.
	vp := NewVersionPool(context.Background(), &fakePluginFetcher{}, &fakeProviderRegistry{},
		WithVersionPoolAllowedPlugins(map[string]catalog.PluginPolicy{"official": {Plugins: []string{"other"}}}))
	t.Cleanup(vp.Shutdown)
	id := identity.NewPluginIdentity("echo", "official")
	vp.Adopt(id, semver.MustParse("1.0.0"), &Client{name: "echo", path: "/fake/echo"}, dep, []string{"echo"})

	acq, err := vp.EnsureAndAcquire(context.Background(), []solution.PluginDependency{dep})
	require.NoError(t, err)
	acq.Release()
}

func TestRequestPolicyError(t *testing.T) {
	t.Parallel()

	dep := solution.PluginDependency{Name: "echo", Catalog: "official", Kind: solution.PluginKindProvider}

	t.Run("catalog policy errors are tagged ErrPluginNotAllowed", func(t *testing.T) {
		t.Parallel()
		err := requestPolicyError(dep, &catalog.PolicyError{Message: "nope"})
		require.ErrorIs(t, err, ErrPluginNotAllowed)
		var pe *catalog.PolicyError
		require.ErrorAs(t, err, &pe)
	})

	for _, sentinel := range []error{ErrPluginDenied, ErrPluginNotAllowed, ErrExternalDisabled} {
		t.Run("existing sentinel is preserved: "+sentinel.Error(), func(t *testing.T) {
			t.Parallel()
			err := requestPolicyError(dep, sentinel)
			require.ErrorIs(t, err, sentinel)
			if !errors.Is(sentinel, ErrPluginNotAllowed) {
				assert.NotErrorIs(t, err, ErrPluginNotAllowed)
			}
		})
	}
}

func TestCheckIndexPolicy(t *testing.T) {
	t.Parallel()

	t.Run("nil index permits everything", func(t *testing.T) {
		t.Parallel()
		assert.NoError(t, checkIndexPolicy(nil, "official", "echo"))
	})
	t.Run("allowlist rejects an excluded catalog", func(t *testing.T) {
		t.Parallel()
		idx := catalogindex.FromConfig(nil).WithAllowed([]string{"corp"})
		var pe *catalog.PolicyError
		require.ErrorAs(t, checkIndexPolicy(idx, "official", "echo"), &pe)
		assert.NoError(t, checkIndexPolicy(idx, "corp", "echo"))
	})
	t.Run("per-catalog policy rejects an excluded plugin", func(t *testing.T) {
		t.Parallel()
		idx := catalogindex.FromConfig(nil).WithPluginPolicies(map[string]catalog.PluginPolicy{"official": {Plugins: []string{"git"}}})
		var pe *catalog.PolicyError
		require.ErrorAs(t, checkIndexPolicy(idx, "official", "echo"), &pe)
		assert.NoError(t, checkIndexPolicy(idx, "official", "git"))
	})
}
