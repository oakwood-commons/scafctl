// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package prepare

import (
	"context"
	"errors"
	"fmt"

	"github.com/oakwood-commons/scafctl/pkg/auth"
	authofficial "github.com/oakwood-commons/scafctl/pkg/auth/official"
	"github.com/oakwood-commons/scafctl/pkg/plugin"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/solution/bundler"
)

// AuthHandlerOptions configures EnsureAuthHandlers.
type AuthHandlerOptions struct {
	// Registry is the host's long-lived auth registry handlers are registered
	// into. Nil skips bundle-declared handlers and fetches but does not
	// register referenced official handlers.
	Registry *auth.Registry
	// Fetcher fetches auth handler plugins. Nil is an error only when the
	// solution needs a handler fetched.
	Fetcher *plugin.Fetcher
	// FetcherErr explains why Fetcher is nil; it is wrapped into the error
	// returned when a handler cannot be fetched.
	FetcherErr error
	// Official is the official auth handler list. Nil uses the list on ctx.
	Official *authofficial.Registry
	// PluginConfig is passed to the auth handler plugins at load time.
	PluginConfig *plugin.ProviderConfig
	// ClientOptions are applied to the auth handler plugin clients.
	ClientOptions []plugin.ClientOption
	// Lock is the solution lock; nil when the solution has none.
	Lock *bundler.LockFile
	// LockMode selects how Lock pins handler versions. It must already be
	// resolved (see Pooled.LockMode); LockModeAuto is treated as best-effort.
	LockMode LockMode
	// Strict refuses to auto-resolve official handlers the bundle does not
	// declare.
	Strict bool
}

// EnsureAuthHandlers fetches and registers into opts.Registry the auth handler
// plugins sol declares in its bundle and the official auth handlers its
// resolvers reference but the registry lacks. It is the long-lived host
// counterpart of the per-call registration SolutionFromLoader performs: the
// registered clients belong to the host for the life of the registry and are
// never killed per request, since killing them would break the shared registry
// for later requests.
func EnsureAuthHandlers(ctx context.Context, sol *solution.Solution, opts AuthHandlerOptions) error {
	if sol == nil {
		return errStageNilSolution
	}
	mode := opts.LockMode
	if mode == LockModeAuto {
		mode = LockModeBestEffort
	}
	cfg := &prepareConfig{
		authRegistry:         opts.Registry,
		pluginFetcher:        opts.Fetcher,
		pluginFetcherErr:     opts.FetcherErr,
		officialAuthHandlers: opts.Official,
		pluginCfg:            opts.PluginConfig,
		clientOpts:           opts.ClientOptions,
		lockFile:             opts.Lock,
		lockMode:             mode,
		strict:               opts.Strict,
	}
	if opts.Lock != nil {
		cfg.lockPlugins = opts.Lock.Plugins
	}

	if cfg.authRegistry != nil && bundleHasAuthHandlers(sol) {
		if cfg.pluginFetcher == nil {
			if cfg.pluginFetcherErr != nil {
				return fmt.Errorf("bundle declares auth handler plugins but no plugin fetcher is available: %w", cfg.pluginFetcherErr)
			}
			return errors.New("bundle declares auth handler plugins but no plugin fetcher is available")
		}
		if _, err := registerBundleAuthHandlers(ctx, sol, cfg); err != nil {
			return err
		}
	}
	_, err := autoResolveOfficialAuthHandlers(ctx, sol, cfg.authRegistry, cfg)
	return err
}
