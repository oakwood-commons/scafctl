// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package plugin

import (
	"context"
	"errors"
	"fmt"

	"github.com/Masterminds/semver/v3"
	"github.com/oakwood-commons/scafctl/pkg/catalog"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/solution"
)

// WithCacheFallback returns a batch resolver that resolves each dep with
// online and, whenever online produced no result for any reason (unreachable
// catalog, not found, auth failure, malformed data, policy error), falls back
// to cached (typically (*Fetcher).ResolveCached).
//
// A successful online result is never overridden by the cache. Otherwise the
// cache is consulted as a whole and its first hit in chain order is returned,
// even when that copy was recorded under a catalog that reported an error or
// not found. The request catalog policy is still enforced on the cached copy by
// cached itself. A cached copy with no recorded catalog (the legacy flat
// layout) cannot bind a dep and counts as a miss. When both fail, the online
// error is returned, joined with the cache error when the cache rejected the
// dep rather than missing it.
//
// limit caps how many deps are resolved in parallel; zero or negative uses
// settings.DefaultResolveConcurrency (pass (*Fetcher).ResolveConcurrency to
// honor the configured plugins.resolveConcurrency).
func WithCacheFallback(
	limit int,
	online func(context.Context, []solution.PluginDependency) ([]catalog.ArtifactInfo, error),
	cached func(context.Context, solution.PluginDependency) (FetchResult, bool, error),
) func(context.Context, []solution.PluginDependency) ([]catalog.ArtifactInfo, error) {
	if limit <= 0 {
		limit = settings.DefaultResolveConcurrency
	}
	return func(ctx context.Context, deps []solution.PluginDependency) ([]catalog.ArtifactInfo, error) {
		infos, err := mapConcurrent(ctx, limit, deps,
			func(ctx context.Context, dep solution.PluginDependency) (catalog.ArtifactInfo, error) {
				resolved, err := online(ctx, []solution.PluginDependency{dep})
				if err == nil {
					if len(resolved) != 1 {
						return catalog.ArtifactInfo{}, fmt.Errorf("plugin %s: resolver returned %d results for 1 dependency", dep.DisplayName(), len(resolved))
					}
					return resolved[0], nil
				}
				info, ok, cerr := cachedArtifactInfo(ctx, cached, dep)
				switch {
				case cerr != nil:
					return catalog.ArtifactInfo{}, errors.Join(err, cerr)
				case !ok:
					return catalog.ArtifactInfo{}, err
				default:
					return info, nil
				}
			})
		if err != nil {
			return nil, err
		}
		return infos, nil
	}
}

// cachedArtifactInfo resolves dep with cached and converts the hit into the
// catalog binding a resolver returns. The cache pin is released immediately:
// only the binding is needed here, and the later fetch re-reads the cache. A
// hit with no recorded catalog is reported as a miss.
func cachedArtifactInfo(
	ctx context.Context,
	cached func(context.Context, solution.PluginDependency) (FetchResult, bool, error),
	dep solution.PluginDependency,
) (catalog.ArtifactInfo, bool, error) {
	res, ok, err := cached(ctx, dep)
	if ok && res.Release != nil {
		res.Release() // release immediately: used in mcp server only so there is no eviction risk, and the later fetch re-reads the cache
	}
	if err != nil || !ok || res.Catalog == "" {
		return catalog.ArtifactInfo{}, false, err
	}
	v, err := semver.NewVersion(res.Version)
	if err != nil {
		return catalog.ArtifactInfo{}, false, fmt.Errorf("cached plugin %s version %q: %w", dep.DisplayName(), res.Version, err)
	}
	return catalog.ArtifactInfo{
		Reference: catalog.Reference{Kind: catalog.ArtifactKind(dep.PluginKind()), Name: dep.ArtifactName(), Version: v},
		Tag:       res.Version,
		Catalog:   res.Catalog,
	}, true, nil
}
