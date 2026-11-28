// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package catalog

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

// AmbiguousKindError reports that a kindless artifact lookup matched local
// catalog entries under more than one artifact kind.
type AmbiguousKindError struct {
	Reference Reference
	Kinds     []ArtifactKind
}

// Error implements the error interface.
func (e *AmbiguousKindError) Error() string {
	names := make([]string, len(e.Kinds))
	for i, k := range e.Kinds {
		names[i] = k.String()
	}
	return fmt.Sprintf("artifact %q matches multiple kinds (%s)", e.Reference.String(), strings.Join(names, ", "))
}

// Unwrap returns ErrAmbiguousArtifact for errors.Is support.
func (e *AmbiguousKindError) Unwrap() error {
	return ErrAmbiguousArtifact
}

// ResolveAnyKind resolves ref in the local catalog across solution, provider,
// and auth-handler kinds when ref.Kind is empty.
//
// When ref.Kind is already set, ResolveAnyKind behaves identically to Resolve.
// When ref.Kind is empty:
//   - 0 matching kinds returns *ArtifactNotFoundError;
//   - 1 matching kind returns its ArtifactInfo, or its single-kind
//     *AmbiguousArtifactError when multiple origins hold that artifact;
//   - 2+ matching kinds returns *AmbiguousKindError listing the matched kinds.
func (c *LocalCatalog) ResolveAnyKind(ctx context.Context, ref Reference) (ArtifactInfo, error) {
	c.mu.RLock()
	defer c.mu.RUnlock()

	return c.resolveAnyKindLocked(ctx, ref)
}

// ResolveKinds resolves ref in the local catalog restricted to the given kinds
// when ref.Kind is empty. An empty kinds slice searches all artifact kinds.
func (c *LocalCatalog) ResolveKinds(ctx context.Context, ref Reference, kinds []ArtifactKind) (ArtifactInfo, error) {
	c.mu.RLock()
	defer c.mu.RUnlock()

	return c.resolveKindsLocked(ctx, ref, kinds)
}

// resolveAnyKindLocked resolves ref across all artifact kinds without acquiring c.mu.
// Caller must hold c.mu (read or write lock).
func (c *LocalCatalog) resolveAnyKindLocked(ctx context.Context, ref Reference) (ArtifactInfo, error) {
	return c.resolveKindsLocked(ctx, ref, allArtifactKinds)
}

// resolveKindsLocked resolves ref across kinds without acquiring c.mu.
// Caller must hold c.mu (read or write lock).
func (c *LocalCatalog) resolveKindsLocked(ctx context.Context, ref Reference, kinds []ArtifactKind) (ArtifactInfo, error) {
	if ref.Kind != "" {
		return c.resolveLocked(ctx, ref)
	}
	if len(kinds) == 0 {
		kinds = allArtifactKinds
	}
	if len(kinds) == 1 {
		candidate := ref
		candidate.Kind = kinds[0]
		return c.resolveLocked(ctx, candidate)
	}

	var (
		matchedInfos []ArtifactInfo
		matchedKinds []ArtifactKind
		singleAmbErr *AmbiguousArtifactError
		lastNotFound error
	)

	for _, kind := range kinds {
		candidate := ref
		candidate.Kind = kind

		info, err := c.resolveLocked(ctx, candidate)
		if err == nil {
			matchedInfos = append(matchedInfos, info)
			matchedKinds = append(matchedKinds, kind)
			continue
		}
		if IsNotFound(err) {
			lastNotFound = err
			continue
		}
		var ambErr *AmbiguousArtifactError
		if errors.As(err, &ambErr) {
			matchedKinds = append(matchedKinds, kind)
			singleAmbErr = ambErr
			continue
		}
		return ArtifactInfo{}, err
	}

	switch len(matchedKinds) {
	case 0:
		if noMatch, ok := IsNoMatchingVersion(lastNotFound); ok {
			return ArtifactInfo{}, noMatch
		}
		return ArtifactInfo{}, &ArtifactNotFoundError{Reference: ref, Catalog: LocalCatalogName}
	case 1:
		if singleAmbErr != nil {
			return ArtifactInfo{}, singleAmbErr
		}
		return matchedInfos[0], nil
	default:
		return ArtifactInfo{}, &AmbiguousKindError{
			Reference: ref,
			Kinds:     matchedKinds,
		}
	}
}

// FindStrictKinds resolves a single artifact by annotation identity across kinds,
// failing closed with AmbiguousKindError when multiple kinds match and with
// AmbiguousArtifactError when multiple origins match within a single kind.
func (c *LocalCatalog) FindStrictKinds(ctx context.Context, query ArtifactQuery, kinds []ArtifactKind) (ArtifactInfo, error) {
	c.mu.RLock()
	defer c.mu.RUnlock()

	if query.Kind != "" {
		return c.findLocked(ctx, query, true)
	}
	if len(kinds) == 0 {
		kinds = allArtifactKinds
	}
	if len(kinds) == 1 {
		q := query
		q.Kind = kinds[0]
		return c.findLocked(ctx, q, true)
	}

	var (
		matchedInfos []ArtifactInfo
		matchedKinds []ArtifactKind
		singleAmbErr *AmbiguousArtifactError
		lastNotFound error
	)

	for _, kind := range kinds {
		q := query
		q.Kind = kind
		info, err := c.findLocked(ctx, q, true)
		if err == nil {
			matchedInfos = append(matchedInfos, info)
			matchedKinds = append(matchedKinds, kind)
			continue
		}
		if IsNotFound(err) {
			lastNotFound = err
			continue
		}
		var ambErr *AmbiguousArtifactError
		if errors.As(err, &ambErr) {
			matchedKinds = append(matchedKinds, kind)
			singleAmbErr = ambErr
			continue
		}
		return ArtifactInfo{}, err
	}

	ref := Reference{Name: query.Name, Digest: query.Digest}
	if len(matchedKinds) == 0 {
		if lastNotFound != nil {
			return ArtifactInfo{}, lastNotFound
		}
		return ArtifactInfo{}, &ArtifactNotFoundError{Reference: ref, Catalog: LocalCatalogName}
	}
	if len(matchedKinds) == 1 {
		if singleAmbErr != nil {
			return ArtifactInfo{}, singleAmbErr
		}
		return matchedInfos[0], nil
	}
	if len(matchedInfos) > 0 && matchedInfos[0].Reference.Version != nil {
		ref.Version = matchedInfos[0].Reference.Version
	}
	return ArtifactInfo{}, &AmbiguousKindError{
		Reference: ref,
		Kinds:     matchedKinds,
	}
}

// ResolveCatalogKinds resolves ref against cat across the given kinds when
// ref.Kind is empty, returning AmbiguousKindError if more than one kind matches.
func ResolveCatalogKinds(ctx context.Context, cat Catalog, ref Reference, kinds []ArtifactKind) (ArtifactInfo, error) {
	if ref.Kind != "" {
		return cat.Resolve(ctx, ref)
	}
	if len(kinds) == 0 {
		kinds = allArtifactKinds
	}
	if len(kinds) == 1 {
		candidate := ref
		candidate.Kind = kinds[0]
		return cat.Resolve(ctx, candidate)
	}

	var (
		matchedInfos []ArtifactInfo
		matchedKinds []ArtifactKind
		lastNotFound error
	)

	for _, kind := range kinds {
		candidate := ref
		candidate.Kind = kind
		info, err := cat.Resolve(ctx, candidate)
		if err != nil {
			if IsNotFound(err) {
				lastNotFound = err
				continue
			}
			return ArtifactInfo{}, err
		}
		matchedInfos = append(matchedInfos, info)
		matchedKinds = append(matchedKinds, kind)
	}

	switch len(matchedKinds) {
	case 0:
		if lastNotFound != nil {
			return ArtifactInfo{}, lastNotFound
		}
		return ArtifactInfo{}, &ArtifactNotFoundError{Reference: ref, Catalog: cat.Name()}
	case 1:
		return matchedInfos[0], nil
	default:
		return ArtifactInfo{}, &AmbiguousKindError{
			Reference: ref,
			Kinds:     matchedKinds,
		}
	}
}
