// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package prepare

import (
	"context"
	"errors"
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/auth"
	authofficial "github.com/oakwood-commons/scafctl/pkg/auth/official"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestEnsureAuthHandlers(t *testing.T) {
	t.Parallel()

	withAuthPlugin := func() *solution.Solution {
		sol := minimalSolution()
		sol.Bundle.Plugins = []solution.PluginDependency{
			{Name: "my-auth", Kind: solution.PluginKindAuthHandler, Version: "1.0.0"},
		}
		return sol
	}
	errNoFetcher := errors.New("catalog chain unavailable")

	tests := []struct {
		name        string
		sol         *solution.Solution
		opts        AuthHandlerOptions
		wantErrIs   error
		wantErrText string
	}{
		{
			name:      "nil solution",
			wantErrIs: errStageNilSolution,
		},
		{
			name: "no handlers needed",
			sol:  minimalSolution(),
			opts: AuthHandlerOptions{Registry: auth.NewRegistry(), Official: authofficial.NewRegistryFrom(nil)},
		},
		{
			name:        "bundle handler without fetcher",
			sol:         withAuthPlugin(),
			opts:        AuthHandlerOptions{Registry: auth.NewRegistry(), Official: authofficial.NewRegistryFrom(nil)},
			wantErrText: "no plugin fetcher is available",
		},
		{
			name:        "bundle handler without fetcher wraps fetcher error",
			sol:         withAuthPlugin(),
			opts:        AuthHandlerOptions{Registry: auth.NewRegistry(), FetcherErr: errNoFetcher, Official: authofficial.NewRegistryFrom(nil)},
			wantErrIs:   errNoFetcher,
			wantErrText: "no plugin fetcher is available",
		},
		{
			name: "bundle handler skipped without registry",
			sol:  withAuthPlugin(),
			opts: AuthHandlerOptions{Official: authofficial.NewRegistryFrom(nil)},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			err := EnsureAuthHandlers(context.Background(), tt.sol, tt.opts)
			if tt.wantErrIs == nil && tt.wantErrText == "" {
				require.NoError(t, err)
				return
			}
			require.Error(t, err)
			if tt.wantErrIs != nil {
				assert.ErrorIs(t, err, tt.wantErrIs)
			}
			if tt.wantErrText != "" {
				assert.Contains(t, err.Error(), tt.wantErrText)
			}
		})
	}
}
