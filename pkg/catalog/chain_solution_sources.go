// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package catalog

import (
	"fmt"
)

// ChainSolutionSource is one catalog of a ChainCatalog that can serve
// solutions, described as a SolutionFetcher search source.
type ChainSolutionSource struct {
	// Name is the catalog's name (e.g. "local", "official").
	Name string
	// Search is the source a SolutionFetcher searches for this catalog.
	Search SearchSource
	// Remote is the catalog to register with the fetcher; nil for the local
	// catalog.
	Remote SolutionRemote
}

// ChainSolutionSources lists the catalogs of chain that can serve solutions,
// in the chain's priority order, so a SolutionFetcher can search the same
// catalogs a chain lookup would: the local catalog becomes SearchBuilt and
// each remote catalog SearchRemote. Catalogs restricted to other artifact
// kinds are left out, and a remote listed twice is kept at its first
// position. It returns an error for a catalog it cannot turn into a search
// source (e.g. one wrapped with an artifact allowlist), so no catalog is
// silently dropped from the search.
func ChainSolutionSources(chain *ChainCatalog) ([]ChainSolutionSource, error) {
	if chain == nil {
		return nil, fmt.Errorf("catalog chain is nil")
	}
	var sources []ChainSolutionSource
	seen := make(map[string]bool)
	for _, cat := range chain.Catalogs() {
		src, ok, err := chainSolutionSource(cat)
		if err != nil {
			return nil, err
		}
		if !ok {
			continue
		}
		key := src.Search.String()
		if seen[key] {
			continue
		}
		seen[key] = true
		sources = append(sources, src)
	}
	return sources, nil
}

// chainSolutionSource maps one chain catalog to a search source. ok is false
// when the catalog does not serve solutions.
func chainSolutionSource(cat Catalog) (ChainSolutionSource, bool, error) {
	switch c := cat.(type) {
	case *LocalCatalog, *builtOnlyLocalCatalog:
		return ChainSolutionSource{Name: c.Name(), Search: SearchBuilt()}, true, nil
	case *RemoteCatalog:
		return ChainSolutionSource{Name: c.Name(), Search: SearchRemote(c.CanonicalID()), Remote: c}, true, nil
	case *KindFilterCatalog:
		if !c.isAllowed(ArtifactKindSolution) {
			return ChainSolutionSource{}, false, nil
		}
		return chainSolutionSource(c.Inner())
	default:
		return ChainSolutionSource{}, false, fmt.Errorf("catalog %q (%T) cannot be searched for solutions", cat.Name(), cat)
	}
}
