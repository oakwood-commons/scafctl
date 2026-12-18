// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package update

import (
	"context"
	"fmt"
	"io"
	"sort"
	"strings"
	"time"

	"github.com/Masterminds/semver/v3"
)

// Backend abstracts release metadata lookup and asset downloading so embedders
// can supply custom release backends (such as internal artifact stores or OCI
// registries) via Config.Backend while sharing verification, extraction,
// backup, and atomic binary replacement.
type Backend interface {
	// Latest resolves a single target release: either opts.TargetVersion when
	// non-empty (bypassing VersionConstraint and IncludePreReleases), or the
	// highest release satisfying opts.VersionConstraint and
	// opts.IncludePreReleases.
	Latest(ctx context.Context, opts ResolveOptions) (*Release, error)

	// ListReleases returns available releases filtered by opts.VersionConstraint
	// and opts.IncludePreReleases, sorted newest-first.
	ListReleases(ctx context.Context, opts ListOptions) ([]Release, error)

	// Download streams the raw contents of asset into dest.
	Download(ctx context.Context, asset Asset, dest io.Writer) error
}

// ResolveOptions configures release resolution in Backend.Latest.
type ResolveOptions struct {
	// TargetVersion requests an exact version or tag (for example "1.2.0" or
	// "v1.2.0"). When empty, the highest matching version is selected.
	TargetVersion string

	// VersionConstraint is an optional semver range filter.
	VersionConstraint string

	// IncludePreReleases includes pre-release versions when resolving latest.
	IncludePreReleases bool

	// AllowInteractiveAuth allows prompting on TTY stderr to authenticate when
	// credentials are required and missing. Must be false on background checks
	// such as 'scafctl version'.
	AllowInteractiveAuth bool
}

// ListOptions configures release enumeration in Backend.ListReleases.
type ListOptions struct {
	// VersionConstraint is an optional semver range filter.
	VersionConstraint string

	// IncludePreReleases includes pre-release versions in the returned list.
	IncludePreReleases bool

	// AllowInteractiveAuth allows prompting on TTY stderr to authenticate when
	// credentials are required and missing.
	AllowInteractiveAuth bool
}

// Release describes a single published release and its downloadable assets.
type Release struct {
	Tag         string    `json:"tag" yaml:"tag" doc:"Git tag name for the release" maxLength:"128" example:"v1.2.0"`
	Version     string    `json:"version" yaml:"version" doc:"Normalized semantic version without leading v" maxLength:"128" example:"1.2.0"`
	Name        string    `json:"name,omitempty" yaml:"name,omitempty" doc:"Release display title" maxLength:"256" example:"v1.2.0"`
	Prerelease  bool      `json:"prerelease" yaml:"prerelease" doc:"Whether the release is marked as a pre-release"`
	Draft       bool      `json:"draft,omitempty" yaml:"draft,omitempty" doc:"Whether the release is an unpublished draft"`
	PublishedAt time.Time `json:"publishedAt,omitempty" yaml:"publishedAt,omitempty" doc:"Release publication timestamp"`
	HTMLURL     string    `json:"url,omitempty" yaml:"url,omitempty" doc:"Browser URL for the release page" maxLength:"1024" example:"https://github.com/oakwood-commons/scafctl/releases/tag/v1.2.0"`
	Body        string    `json:"notes,omitempty" yaml:"notes,omitempty" doc:"Release changelog notes" maxLength:"65536" example:"Bug fixes and improvements"`
	Assets      []Asset   `json:"assets,omitempty" yaml:"assets,omitempty" doc:"Downloadable release assets" maxItems:"200"`
}

// Asset describes a downloadable file attached to a Release.
type Asset struct {
	ID                 int64  `json:"id,omitempty" yaml:"id,omitempty" doc:"Backend asset identifier" maximum:"9223372036854775807" example:"123456"`
	Name               string `json:"name" yaml:"name" doc:"Asset filename" maxLength:"256" example:"scafctl_1.2.0_Darwin_arm64.tar.gz"`
	Size               int64  `json:"size" yaml:"size" doc:"Asset size in bytes" maximum:"10737418240" example:"24576000"`
	APIURL             string `json:"apiUrl,omitempty" yaml:"apiUrl,omitempty" doc:"API endpoint URL for authenticated octet-stream download" maxLength:"2048" example:"https://api.github.com/repos/oakwood-commons/scafctl/releases/assets/123456"`
	BrowserDownloadURL string `json:"browserDownloadUrl,omitempty" yaml:"browserDownloadUrl,omitempty" doc:"Direct browser download URL" maxLength:"2048" example:"https://github.com/oakwood-commons/scafctl/releases/download/v1.2.0/scafctl_1.2.0_Darwin_arm64.tar.gz"`
}

// ExpectedArchiveNames returns candidate GoReleaser archive filenames for the
// given project, version, target OS, and target architecture in priority order.
//
// Primary naming matches .goreleaser.yaml:
//   - <project>_<version>_<TitleOS>_<arch>.<ext>
//     (where amd64 -> x86_64, 386 -> i386, windows -> .zip, unix -> .tar.gz / .tgz)
func ExpectedArchiveNames(projectName, version, goos, goarch string) []string {
	normVer := NormalizeVersion(version)
	titleOS := titleCaseASCII(goos)
	lowerOS := strings.ToLower(goos)

	archCandidates := []string{goarch}
	switch goarch {
	case "amd64":
		archCandidates = []string{"x86_64", "amd64"}
	case "386":
		archCandidates = []string{"i386", "386"}
	}

	exts := []string{".tar.gz", ".tgz"}
	if lowerOS == "windows" {
		exts = []string{".zip"}
	}

	verCandidates := []string{normVer}
	if !strings.HasPrefix(version, "v") {
		verCandidates = append(verCandidates, "v"+normVer)
	} else if version != normVer {
		verCandidates = append(verCandidates, version)
	}

	seen := make(map[string]struct{}, 8)
	out := make([]string, 0, 8)
	add := func(name string) {
		if _, ok := seen[name]; !ok {
			seen[name] = struct{}{}
			out = append(out, name)
		}
	}

	for _, v := range verCandidates {
		for _, osLabel := range []string{titleOS, lowerOS} {
			for _, archLabel := range archCandidates {
				for _, ext := range exts {
					add(fmt.Sprintf("%s_%s_%s_%s%s", projectName, v, osLabel, archLabel, ext))
				}
			}
		}
	}
	return out
}

// ExpectedChecksumNames returns candidate checksum manifest filenames for the
// given project and version, matching GoReleaser's "{{ .ProjectName }}_{{ .Version }}_SHA256SUMS".
func ExpectedChecksumNames(projectName, version string) []string {
	normVer := NormalizeVersion(version)
	out := []string{
		fmt.Sprintf("%s_%s_SHA256SUMS", projectName, normVer),
		fmt.Sprintf("%s_v%s_SHA256SUMS", projectName, normVer),
		"SHA256SUMS",
		"checksums.txt",
	}
	return out
}

// ExpectedBundleNames returns candidate Sigstore bundle filenames corresponding
// to checksumAssetName.
func ExpectedBundleNames(checksumAssetName string) []string {
	return []string{
		checksumAssetName + ".bundle",
		checksumAssetName + ".sigstore.json",
	}
}

// FindAsset searches assets for the first candidate filename match (exact match
// first, then case-insensitive fallback).
func FindAsset(assets []Asset, candidates []string) (*Asset, bool) {
	for _, candidate := range candidates {
		for i := range assets {
			if assets[i].Name == candidate {
				return &assets[i], true
			}
		}
	}
	for _, candidate := range candidates {
		for i := range assets {
			if strings.EqualFold(assets[i].Name, candidate) {
				return &assets[i], true
			}
		}
	}
	return nil, false
}

// FilterAndSortReleases filters drafts, optionally excludes pre-releases,
// evaluates an optional semver constraint, and sorts matching releases in
// descending semantic version order (newest first).
func FilterAndSortReleases(releases []Release, constraintStr string, includePre bool) ([]Release, error) {
	var constraint *semver.Constraints
	if trimmed := strings.TrimSpace(constraintStr); trimmed != "" && !strings.EqualFold(trimmed, "latest") {
		c, err := semver.NewConstraint(trimmed)
		if err != nil {
			return nil, fmt.Errorf("invalid version constraint %q: %w", constraintStr, err)
		}
		c.IncludePrerelease = includePre
		constraint = c
	}

	type parsedRelease struct {
		rel Release
		ver *semver.Version
	}

	matched := make([]parsedRelease, 0, len(releases))
	for _, r := range releases {
		if r.Draft {
			continue
		}
		norm := NormalizeVersion(r.Version)
		if norm == "" {
			norm = NormalizeVersion(r.Tag)
		}
		sv, err := semver.NewVersion(norm)
		if err != nil {
			continue
		}
		isPre := r.Prerelease || sv.Prerelease() != ""
		if isPre && !includePre {
			continue
		}
		if constraint != nil && !constraint.Check(sv) {
			continue
		}
		r.Version = norm
		r.Prerelease = isPre
		matched = append(matched, parsedRelease{rel: r, ver: sv})
	}

	sort.SliceStable(matched, func(i, j int) bool {
		return matched[j].ver.LessThan(matched[i].ver)
	})

	out := make([]Release, len(matched))
	for i := range matched {
		out[i] = matched[i].rel
	}
	return out, nil
}

func titleCaseASCII(s string) string {
	if s == "" {
		return ""
	}
	lower := strings.ToLower(s)
	first := lower[0]
	if first >= 'a' && first <= 'z' {
		first -= 'a' - 'A'
	}
	return string(first) + lower[1:]
}
