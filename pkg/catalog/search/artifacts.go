// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package search

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/Masterminds/semver/v3"
	"github.com/go-logr/logr"
	"github.com/oakwood-commons/scafctl/pkg/auth"
	"github.com/oakwood-commons/scafctl/pkg/catalog"
	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/solution"
)

// allSearchKinds lists the artifact kinds searched when Options.Kinds is empty.
var allSearchKinds = []catalog.ArtifactKind{
	catalog.ArtifactKindSolution,
	catalog.ArtifactKindProvider,
	catalog.ArtifactKindAuthHandler,
}

// Search discovers artifacts across local and remote catalogs matching opts.
//
// Scope selection:
//   - opts.Catalog == "local": searches the local catalog only.
//   - opts.Catalog != "": searches the named configured catalog or direct OCI URL
//     (plus local when opts.IncludeLocal is true and Catalog == "all").
//   - opts.Catalog == "": searches local (when opts.IncludeLocal is true) plus
//     DefaultListCatalogs (or all configured OCI catalogs when opts.AllCatalogs is true).
//
// Remote catalogs try RemoteCatalog.FetchIndex first for fast enriched discovery
// and fall back cleanly to ListAcrossKinds when no index is published.
//
// Results are deduplicated by (Kind, Name) by default, or by (Kind, Name, Version)
// when opts.AllVersions is true -- never by Name alone so dual-kind artifacts
// (such as provider/github and auth-handler/github) both appear.
func Search(ctx context.Context, lgr logr.Logger, opts Options) ([]Result, error) {
	kinds := opts.Kinds
	if len(kinds) == 0 {
		kinds = allSearchKinds
	} else {
		for _, k := range kinds {
			if !k.IsValid() {
				return nil, fmt.Errorf("invalid artifact kind %q", k)
			}
		}
	}

	if opts.IncludePreRelease {
		ctx = catalog.WithIncludePreRelease(ctx)
	}

	catFilter := strings.TrimSpace(opts.Catalog)
	isLocalOnly := strings.EqualFold(catFilter, config.CatalogNameLocal)
	isAllCatalogs := opts.AllCatalogs || strings.EqualFold(catFilter, "all")
	explicitSingleRemote := catFilter != "" && !isLocalOnly && !strings.EqualFold(catFilter, "all")

	var candidates []scoredCandidate

	// 1. Local catalog search.
	if isLocalOnly || (opts.IncludeLocal && !explicitSingleRemote) {
		localMatches, err := searchLocalArtifacts(ctx, lgr, opts, kinds)
		if err != nil {
			if isLocalOnly {
				return nil, err
			}
			lgr.V(1).Info("local catalog search failed, skipping", "error", err)
		} else {
			candidates = append(candidates, localMatches...)
		}
	}

	// 2. Remote catalog search.
	if !isLocalOnly {
		remoteMatches, err := searchRemoteArtifacts(ctx, lgr, opts, kinds, catFilter, isAllCatalogs, explicitSingleRemote)
		if err != nil {
			return nil, err
		}
		candidates = append(candidates, remoteMatches...)
	}

	return deduplicateMultiKind(candidates, opts.AllVersions), nil
}

type scoredCandidate struct {
	entry SolutionEntry
	score float64
}

func searchLocalArtifacts(ctx context.Context, lgr logr.Logger, opts Options, kinds []catalog.ArtifactKind) ([]scoredCandidate, error) {
	lc := opts.LocalCatalog
	if lc == nil {
		var err error
		lc, err = catalog.NewLocalCatalog(lgr)
		if err != nil {
			return nil, fmt.Errorf("failed to open local catalog: %w", err)
		}
	}

	infos, err := catalog.ListAcrossKinds(ctx, lc, kinds, "", lgr)
	if err != nil {
		return nil, fmt.Errorf("failed to list local catalog: %w", err)
	}

	var out []scoredCandidate
	for _, info := range infos {
		if !opts.IncludePreRelease && catalog.IsPreRelease(info.Reference.Version) {
			continue
		}
		entry := entryFromArtifactInfo(ctx, lgr, lc, info, catalog.LocalCatalogName)
		score := matchEntry(entry, opts)
		if score > 0 {
			out = append(out, scoredCandidate{entry: entry, score: score})
		}
	}
	return out, nil
}

func entryFromArtifactInfo(ctx context.Context, lgr logr.Logger, lc *catalog.LocalCatalog, info catalog.ArtifactInfo, defaultCatalog string) SolutionEntry {
	version := ""
	if info.Reference.Version != nil {
		version = info.Reference.Version.String()
	} else if info.Tag != "" {
		version = info.Tag
	}

	catName := info.Catalog
	if catName == "" {
		catName = defaultCatalog
	}

	entry := SolutionEntry{
		Name:        info.Reference.Name,
		Kind:        string(info.Reference.Kind),
		Version:     version,
		Description: info.Annotations[catalog.AnnotationDescription],
		Origin:      catalog.ArtifactOrigin(info),
		DisplayName: info.Annotations[catalog.AnnotationDisplayName],
		Category:    info.Annotations[catalog.AnnotationCategory],
		Tags:        catalog.GetTags(info.Annotations),
		Catalog:     catName,
	}
	if pRaw := info.Annotations[catalog.AnnotationProviders]; pRaw != "" {
		entry.Providers = ParseTags(pRaw)
	}

	// Enrich local solution metadata from YAML when annotations lack rich fields.
	if lc != nil && info.Reference.Kind == catalog.ArtifactKindSolution && entry.Description == "" {
		if content, _, err := lc.Fetch(ctx, info.Reference); err == nil {
			sol := &solution.Solution{}
			if err := sol.FromYAML(content); err == nil {
				if sol.Metadata.Description != "" {
					entry.Description = sol.Metadata.Description
				}
				if entry.DisplayName == "" {
					entry.DisplayName = sol.Metadata.DisplayName
				}
				if entry.Category == "" {
					entry.Category = sol.Metadata.Category
				}
				if len(entry.Tags) == 0 {
					entry.Tags = sol.Metadata.Tags
				}
				if len(entry.Providers) == 0 && sol.Spec.HasResolvers() {
					entry.Providers = extractProviderNames(sol)
				}
			} else {
				lgr.V(1).Info("skipping local solution YAML parse during search", "name", info.Reference.Name, "error", err)
			}
		}
	}

	if entry.Description == "" && entry.DisplayName != "" {
		entry.Description = entry.DisplayName
	}

	return entry
}

func searchRemoteArtifacts(
	ctx context.Context,
	lgr logr.Logger,
	opts Options,
	kinds []catalog.ArtifactKind,
	catFilter string,
	isAllCatalogs, explicitSingleRemote bool,
) ([]scoredCandidate, error) {
	cfg := config.FromContext(ctx)

	if explicitSingleRemote {
		if cfg != nil && catFilter == config.CatalogNameOfficial && cfg.Settings.DisableOfficialCatalog {
			return nil, fmt.Errorf("official catalog is disabled (settings.disableOfficialCatalog); unset it to search the official catalog")
		}
		if cfg != nil {
			if catCfg, ok := cfg.GetCatalog(catFilter); ok {
				if catCfg.Type != config.CatalogTypeOCI {
					return nil, nil
				}
				catKinds, serves := catalog.FilterCatalogKinds(*catCfg, kinds)
				if !serves {
					return []scoredCandidate{}, nil
				}
				rc, err := buildSearchRemoteCatalog(ctx, lgr, *catCfg, opts.Insecure)
				if err != nil {
					return nil, err
				}
				return querySingleRemote(ctx, lgr, rc, catCfg, catKinds, opts, true)
			}
		}

		// Direct URL or unconfigured catalog name: resolve via ResolveCatalogURL.
		catalogURL, err := catalog.ResolveCatalogURL(ctx, catFilter)
		if err != nil {
			return nil, err
		}
		registry, _ := catalog.ParseCatalogURL(catalogURL)
		if registry == "" {
			return nil, fmt.Errorf("invalid catalog URL: %s", catalogURL)
		}
		displayName := catalog.ResolveCatalogDisplayName(ctx, catFilter)
		catCfg := config.CatalogConfig{
			Name:     displayName,
			Type:     config.CatalogTypeOCI,
			URL:      catalogURL,
			Insecure: opts.Insecure,
		}
		rc, err := buildSearchRemoteCatalog(ctx, lgr, catCfg, opts.Insecure)
		if err != nil {
			return nil, err
		}
		return querySingleRemote(ctx, lgr, rc, &catCfg, kinds, opts, true)
	}

	if cfg == nil {
		return nil, nil
	}

	var remoteCatalogs []config.CatalogConfig
	if isAllCatalogs {
		for _, catCfg := range cfg.Catalogs {
			if catCfg.Name == config.CatalogNameLocal || catCfg.Type != config.CatalogTypeOCI {
				continue
			}
			if catCfg.Name == config.CatalogNameOfficial && cfg.Settings.DisableOfficialCatalog {
				continue
			}
			remoteCatalogs = append(remoteCatalogs, catCfg)
		}
	} else {
		remoteCatalogs = catalog.DefaultListCatalogs(cfg)
	}

	var out []scoredCandidate
	for i := range remoteCatalogs {
		catCfg := remoteCatalogs[i]
		catKinds, serves := catalog.FilterCatalogKinds(catCfg, kinds)
		if !serves {
			continue
		}
		rc, err := buildSearchRemoteCatalog(ctx, lgr, catCfg, opts.Insecure)
		if err != nil {
			lgr.V(1).Info("skipping remote catalog during search", "catalog", catCfg.Name, "error", err)
			continue
		}
		matches, err := querySingleRemote(ctx, lgr, rc, &catCfg, catKinds, opts, false)
		if err != nil {
			lgr.V(1).Info("remote catalog search failed, skipping", "catalog", catCfg.Name, "error", err)
			continue
		}
		out = append(out, matches...)
	}

	return out, nil
}

func buildSearchRemoteCatalog(ctx context.Context, lgr logr.Logger, catCfg config.CatalogConfig, insecureFlag bool) (*catalog.RemoteCatalog, error) {
	registry, repository := catalog.ParseCatalogURL(catCfg.URL)
	if registry == "" {
		return nil, fmt.Errorf("invalid catalog URL %q for catalog %q", catCfg.URL, catCfg.Name)
	}

	credStore, err := catalog.NewCredentialStoreFromContext(ctx, lgr)
	if err != nil {
		lgr.V(1).Info("credential store not available for catalog search", "error", err)
	}

	var handler auth.Handler
	providerName := catCfg.AuthProvider
	if providerName == "" {
		providerName = catalog.AuthProviderForRegistry(ctx, registry)
	}
	if providerName != "" {
		if h, hErr := auth.GetHandler(ctx, providerName); hErr == nil {
			handler = h
		}
	}

	authScope := catCfg.AuthScope
	if authScope == "" {
		authScope = catalog.AuthScopeForRegistry(ctx, registry)
	}

	return catalog.NewRemoteCatalog(catalog.RemoteCatalogConfig{
		Name:              catCfg.Name,
		Registry:          registry,
		Repository:        repository,
		CredentialStore:   credStore,
		AuthHandler:       handler,
		AuthScope:         authScope,
		DiscoveryStrategy: catCfg.DiscoveryStrategy,
		Insecure:          insecureFlag || catCfg.Insecure,
		Logger:            lgr,
	})
}

func querySingleRemote(
	ctx context.Context,
	lgr logr.Logger,
	rc *catalog.RemoteCatalog,
	catCfg *config.CatalogConfig,
	kinds []catalog.ArtifactKind,
	opts Options,
	strict bool,
) ([]scoredCandidate, error) {
	kindSet := make(map[catalog.ArtifactKind]bool, len(kinds))
	for _, k := range kinds {
		kindSet[k] = true
	}

	// Fast path: try published catalog index first.
	indexed, indexErr := rc.FetchIndex(ctx)
	if indexErr == nil {
		if !opts.AllVersions {
			return scoreDiscoveredIndex(ctx, rc, indexed, kindSet, rc.Name(), opts), nil
		}
		// When AllVersions is requested, expand matched index entries into their
		// published versions via tag listing while keeping rich index metadata.
		return expandIndexAllVersions(ctx, lgr, rc, indexed, kindSet, opts), nil
	}

	lgr.V(1).Info("catalog index unavailable, falling back to repository enumeration", "catalog", rc.Name(), "error", indexErr)

	var targetCat catalog.Catalog = rc
	if catCfg != nil && len(catCfg.ArtifactKinds) > 0 {
		targetCat = catalog.NewKindFilterCatalog(rc, catalog.ParseConfiguredArtifactKinds(catCfg.ArtifactKinds))
	}

	infos, listErr := catalog.ListAcrossKinds(ctx, targetCat, kinds, "", lgr)
	if listErr != nil {
		if catalog.IsEnumerationNotSupported(listErr) {
			lgr.V(1).Info("remote catalog does not support repository enumeration and has no index", "catalog", rc.Name())
			return nil, nil
		}
		if strict {
			return nil, fmt.Errorf("failed to search remote catalog %q: %w", rc.Name(), listErr)
		}
		return nil, listErr
	}

	var out []scoredCandidate
	for _, info := range infos {
		if !opts.IncludePreRelease && catalog.IsPreRelease(info.Reference.Version) {
			continue
		}
		entry := entryFromArtifactInfo(ctx, lgr, nil, info, rc.Name())
		score := matchEntry(entry, opts)
		if score > 0 {
			out = append(out, scoredCandidate{entry: entry, score: score})
		}
	}
	return out, nil
}

func isPreReleaseVersionString(ver string) bool {
	if ver == "" {
		return false
	}
	v, err := semver.NewVersion(ver)
	return err == nil && catalog.IsPreRelease(v)
}

func resolveLatestStableFromRemote(
	ctx context.Context,
	rc *catalog.RemoteCatalog,
	kind catalog.ArtifactKind,
	name string,
) (string, string, bool) {
	if rc == nil {
		return "", "", false
	}
	infos, err := rc.List(ctx, kind, name)
	if err != nil || len(infos) == 0 {
		return "", "", false
	}
	bestVer := ""
	bestDesc := ""
	for _, info := range infos {
		if catalog.IsPreRelease(info.Reference.Version) {
			continue
		}
		ver := ""
		if info.Reference.Version != nil {
			ver = info.Reference.Version.String()
		} else if info.Tag != "" {
			if isPreReleaseVersionString(info.Tag) {
				continue
			}
			ver = info.Tag
		}
		if ver == "" {
			continue
		}
		if bestVer == "" || compareVersionStrings(ver, bestVer) > 0 {
			bestVer = ver
			bestDesc = info.Annotations[catalog.AnnotationDescription]
		}
	}
	if bestVer == "" {
		return "", "", false
	}
	return bestVer, bestDesc, true
}

func buildIndexedEntry(a catalog.DiscoveredArtifact, catalogName string) SolutionEntry {
	desc := a.Description
	if desc == "" {
		desc = a.DisplayName
	}
	return SolutionEntry{
		Name:        a.Name,
		Kind:        string(a.Kind),
		Version:     a.LatestVersion,
		Description: desc,
		DisplayName: a.DisplayName,
		Category:    a.Category,
		Tags:        a.Tags,
		Parameters:  a.Parameters,
		Providers:   a.Providers,
		Maintainers: a.Maintainers,
		Catalog:     catalogName,
	}
}

func scoreDiscoveredIndex(
	ctx context.Context,
	rc *catalog.RemoteCatalog,
	artifacts []catalog.DiscoveredArtifact,
	kindSet map[catalog.ArtifactKind]bool,
	catalogName string,
	opts Options,
) []scoredCandidate {
	var out []scoredCandidate
	for _, a := range artifacts {
		if len(kindSet) > 0 && !kindSet[a.Kind] {
			continue
		}
		entry := buildIndexedEntry(a, catalogName)
		score := matchEntry(entry, opts)
		if score <= 0 {
			continue
		}
		if !opts.IncludePreRelease && isPreReleaseVersionString(entry.Version) {
			stableVer, stableDesc, ok := resolveLatestStableFromRemote(ctx, rc, a.Kind, a.Name)
			if !ok {
				continue
			}
			entry.Version = stableVer
			if entry.Description == "" && stableDesc != "" {
				entry.Description = stableDesc
			}
		}
		out = append(out, scoredCandidate{entry: entry, score: score})
	}
	return out
}

func expandIndexAllVersions(
	ctx context.Context,
	lgr logr.Logger,
	rc *catalog.RemoteCatalog,
	artifacts []catalog.DiscoveredArtifact,
	kindSet map[catalog.ArtifactKind]bool,
	opts Options,
) []scoredCandidate {
	var matched []scoredCandidate
	for _, a := range artifacts {
		if len(kindSet) > 0 && !kindSet[a.Kind] {
			continue
		}
		entry := buildIndexedEntry(a, rc.Name())
		if score := matchEntry(entry, opts); score > 0 {
			matched = append(matched, scoredCandidate{entry: entry, score: score})
		}
	}
	if len(matched) == 0 {
		return nil
	}

	var out []scoredCandidate
	for _, m := range matched {
		infos, err := rc.List(ctx, catalog.ArtifactKind(m.entry.Kind), m.entry.Name)
		if err != nil || len(infos) == 0 {
			lgr.V(1).Info("falling back to single indexed version", "kind", m.entry.Kind, "name", m.entry.Name, "error", err)
			if opts.IncludePreRelease || !isPreReleaseVersionString(m.entry.Version) {
				out = append(out, m)
			}
			continue
		}
		for _, info := range infos {
			if !opts.IncludePreRelease && catalog.IsPreRelease(info.Reference.Version) {
				continue
			}
			ver := m.entry.Version
			if info.Reference.Version != nil {
				ver = info.Reference.Version.String()
			} else if info.Tag != "" {
				if !opts.IncludePreRelease && isPreReleaseVersionString(info.Tag) {
					continue
				}
				ver = info.Tag
			}
			cloned := m.entry
			cloned.Version = ver
			if cloned.Description == "" {
				cloned.Description = info.Annotations[catalog.AnnotationDescription]
			}
			out = append(out, scoredCandidate{entry: cloned, score: m.score})
		}
	}
	return out
}

func deduplicateMultiKind(candidates []scoredCandidate, allVersions bool) []Result {
	if len(candidates) == 0 {
		return []Result{}
	}

	type dedupKey struct {
		kind    string
		name    string
		version string
	}

	keyOf := func(e SolutionEntry) dedupKey {
		if allVersions {
			return dedupKey{kind: e.Kind, name: e.Name, version: e.Version}
		}
		return dedupKey{kind: e.Kind, name: e.Name}
	}

	seen := make(map[dedupKey]int, len(candidates))
	merged := make([]scoredCandidate, 0, len(candidates))

	for _, c := range candidates {
		k := keyOf(c.entry)
		idx, exists := seen[k]
		if !exists {
			seen[k] = len(merged)
			merged = append(merged, c)
			continue
		}

		cur := &merged[idx]
		cmp := compareVersionStrings(c.entry.Version, cur.entry.Version)
		switch {
		case !allVersions && cmp > 0:
			// Newer version wins when collapsing to latest per (Kind, Name).
			prevDesc := cur.entry.Description
			*cur = c
			if cur.entry.Description == "" {
				cur.entry.Description = prevDesc
			}
		case allVersions || cmp == 0:
			// Identical version across catalogs: combine catalog provenance and fill metadata gaps.
			cur.entry.Catalog = appendCatalogName(cur.entry.Catalog, c.entry.Catalog)
			if cur.entry.Description == "" && c.entry.Description != "" {
				cur.entry.Description = c.entry.Description
			}
			if cur.entry.Origin == "" && c.entry.Origin != "" {
				cur.entry.Origin = c.entry.Origin
			}
			if c.score > cur.score {
				cur.score = c.score
			}
		default:
			// Older version seen later: still backfill missing description if needed.
			if cur.entry.Description == "" && c.entry.Description != "" {
				cur.entry.Description = c.entry.Description
			}
		}
	}

	sort.Slice(merged, func(i, j int) bool {
		if merged[i].score != merged[j].score {
			return merged[i].score > merged[j].score
		}
		if merged[i].entry.Name != merged[j].entry.Name {
			return merged[i].entry.Name < merged[j].entry.Name
		}
		if merged[i].entry.Kind != merged[j].entry.Kind {
			return merged[i].entry.Kind < merged[j].entry.Kind
		}
		return compareVersionStrings(merged[i].entry.Version, merged[j].entry.Version) > 0
	})

	results := make([]Result, len(merged))
	for i, m := range merged {
		results[i] = Result{
			SolutionEntry: m.entry,
			Score:         m.score,
		}
	}
	return results
}

func compareVersionStrings(a, b string) int {
	if a == b {
		return 0
	}
	if a == "" {
		return -1
	}
	if b == "" {
		return 1
	}
	va, errA := semver.NewVersion(a)
	vb, errB := semver.NewVersion(b)
	if errA == nil && errB == nil {
		return va.Compare(vb)
	}
	if errA == nil {
		return 1
	}
	if errB == nil {
		return -1
	}
	return strings.Compare(a, b)
}

func appendCatalogName(existingCSV, next string) string {
	if next == "" {
		return existingCSV
	}
	if existingCSV == "" {
		return next
	}
	for _, part := range strings.Split(existingCSV, ", ") {
		if part == next {
			return existingCSV
		}
	}
	return existingCSV + ", " + next
}
