// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package bundler

import (
	"context"
	"fmt"
	"sync"

	"github.com/Masterminds/semver/v3"
	"github.com/oakwood-commons/scafctl/pkg/catalog"
)

// MockSolution is one artifact served by MockSolutionResolver.
type MockSolution struct {
	Name    string
	Version string
	Digest  string
	// Catalog is the name of the serving catalog.
	Catalog string
	// Canonical is the serving catalog's canonical identity; empty for a
	// local build.
	Canonical string
	Content   []byte
	Bundle    []byte
	Lock      []byte
}

// MockRemote is a configured remote catalog of MockSolutionResolver.
type MockRemote struct {
	ID      string
	Catalog string
}

// MockFetch records one FetchParts call.
type MockFetch struct {
	Ref  catalog.Reference
	Opts int
}

// MockSolutionResolver is an in-memory SolutionResolver for tests.
//
// FetchParts serves the first artifact (in Artifacts order) matching the
// reference's name and its version, digest, remote, and built fields when
// set; an unversioned reference gets the highest matching version.
type MockSolutionResolver struct {
	// Artifacts are the served artifacts, in catalog priority order.
	Artifacts []MockSolution
	// Remotes maps a registry or canonical identity to a configured remote.
	Remotes map[string]MockRemote
	// ListErr is returned by ListSolutions when set.
	ListErr error
	// ListWithoutDigests omits digests from ListSolutions, like a remote
	// catalog's tag listing.
	ListWithoutDigests bool
	// FetchFunc replaces the default FetchParts behavior when set.
	FetchFunc func(ctx context.Context, ref catalog.Reference, opts ...catalog.FetchOption) (*FetchedParts, error)

	mu      sync.Mutex
	fetches []MockFetch
}

// Fetches returns the recorded FetchParts calls.
func (m *MockSolutionResolver) Fetches() []MockFetch {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]MockFetch(nil), m.fetches...)
}

// ListSolutions lists every artifact named name.
func (m *MockSolutionResolver) ListSolutions(_ context.Context, name string) ([]catalog.ArtifactInfo, error) {
	if m.ListErr != nil {
		return nil, m.ListErr
	}
	var out []catalog.ArtifactInfo
	for _, a := range m.Artifacts {
		if a.Name != name {
			continue
		}
		ver, err := semver.NewVersion(a.Version)
		if err != nil {
			return nil, fmt.Errorf("mock artifact %s@%s: %w", a.Name, a.Version, err)
		}
		info := catalog.ArtifactInfo{
			Reference: catalog.Reference{Kind: catalog.ArtifactKindSolution, Name: a.Name, Version: ver},
			Digest:    a.Digest,
			Catalog:   a.Catalog,
			Canonical: a.Canonical,
		}
		if m.ListWithoutDigests {
			info.Digest = ""
		}
		out = append(out, info)
	}
	return out, nil
}

// FetchParts serves ref from Artifacts, or delegates to FetchFunc.
func (m *MockSolutionResolver) FetchParts(ctx context.Context, ref catalog.Reference, opts ...catalog.FetchOption) (*FetchedParts, error) {
	m.mu.Lock()
	m.fetches = append(m.fetches, MockFetch{Ref: ref, Opts: len(opts)})
	m.mu.Unlock()
	if m.FetchFunc != nil {
		return m.FetchFunc(ctx, ref, opts...)
	}

	var best *MockSolution
	var bestVer *semver.Version
	for i := range m.Artifacts {
		a := &m.Artifacts[i]
		if a.Name != ref.Name || (ref.Digest != "" && a.Digest != ref.Digest) ||
			(ref.Remote != "" && a.Canonical != ref.Remote) || (ref.Built && a.Canonical != "") {
			continue
		}
		ver, err := semver.NewVersion(a.Version)
		if err != nil {
			return nil, fmt.Errorf("mock artifact %s@%s: %w", a.Name, a.Version, err)
		}
		if ref.Version != nil && !ver.Equal(ref.Version) {
			continue
		}
		if best == nil || ver.GreaterThan(bestVer) {
			best, bestVer = a, ver
		}
	}
	if best == nil {
		return nil, fmt.Errorf("%w: %s", catalog.ErrArtifactNotFound, ref.String())
	}
	return &FetchedParts{
		SolutionParts: &catalog.SolutionParts{
			Content: best.Content,
			Bundle:  best.Bundle,
			Lock:    best.Lock,
			Ref: catalog.Reference{
				Kind:    catalog.ArtifactKindSolution,
				Name:    best.Name,
				Version: bestVer,
				Digest:  best.Digest,
				Remote:  best.Canonical,
			},
		},
		Catalog: best.Catalog,
	}, nil
}

// ConfiguredRemote looks origin up in Remotes.
func (m *MockSolutionResolver) ConfiguredRemote(origin string) (remoteID, catalogName string, ok bool) {
	r, ok := m.Remotes[origin]
	return r.ID, r.Catalog, ok
}
