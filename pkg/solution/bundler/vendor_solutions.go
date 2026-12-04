// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package bundler

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/Masterminds/semver/v3"
	"github.com/oakwood-commons/scafctl/pkg/catalog"
	"github.com/oakwood-commons/scafctl/pkg/logger"
	"github.com/oakwood-commons/scafctl/pkg/solution"
)

// vendoredSolutionFile is the file a vendored child's stored document is
// written to, relative to its vendoredAt directory.
const vendoredSolutionFile = "solution.yaml"

// latestVersion is the version keyword meaning "newest stable".
const latestVersion = "latest"

// stableConstraint selects the newest stable version when no constraint is
// declared.
const stableConstraint = ">=0.0.0"

// FetchedParts is a fetched solution and the name of the catalog that served
// it.
type FetchedParts struct {
	*catalog.SolutionParts
	Catalog string
}

// SolutionResolver lists and fetches the solutions declared in
// bundle.solutions. CatalogChainAdapter implements it.
type SolutionResolver interface {
	// ListSolutions lists every version of name across the catalog chain,
	// in priority order (best-effort).
	ListSolutions(ctx context.Context, name string) ([]catalog.ArtifactInfo, error)
	// FetchParts fetches ref. A ref naming no origin searches the chain in
	// priority order unless opts set a search order.
	FetchParts(ctx context.Context, ref catalog.Reference, opts ...catalog.FetchOption) (*FetchedParts, error)
	// ConfiguredRemote maps a registry to a configured remote catalog.
	ConfiguredRemote(origin string) (remoteID, catalogName string, ok bool)
}

// VendoredSolution describes one declared sub-solution after vendoring.
type VendoredSolution struct {
	Alias             string `json:"alias" yaml:"alias" doc:"bundle.solutions name" maxLength:"128" example:"child"`
	Name              string `json:"name,omitempty" yaml:"name,omitempty" doc:"Catalog artifact name (empty for path entries)" maxLength:"255" example:"deploy-to-k8s"`
	Version           string `json:"version,omitempty" yaml:"version,omitempty" doc:"Resolved version" maxLength:"128" example:"1.2.3"`
	Digest            string `json:"digest" yaml:"digest" doc:"Manifest digest, or file-set digest for path entries" maxLength:"100" example:"sha256:abc123"`
	ResolvedFrom      string `json:"resolvedFrom,omitempty" yaml:"resolvedFrom,omitempty" doc:"Catalog that served the artifact" maxLength:"255" example:"default"`
	ResolvedCanonical string `json:"resolvedCanonical,omitempty" yaml:"resolvedCanonical,omitempty" doc:"Canonical registry of the serving catalog" maxLength:"512" example:"ghcr.io/org"`
	Origin            string `json:"origin" yaml:"origin" doc:"Declared origin" maxLength:"16" example:"registry" pattern:"^(registry|short-name|built|path)$" patternDescription:"one of registry, short-name, built, path"`
	VendoredAt        string `json:"vendoredAt,omitempty" yaml:"vendoredAt,omitempty" doc:"Vendored directory (empty for path entries)" maxLength:"512" example:".scafctl/vendor/child@1.2.3/"`
	Files             int    `json:"files" yaml:"files" doc:"Files bundled for this child" maximum:"1000000" example:"2"`
	Replayed          bool   `json:"replayed,omitempty" yaml:"replayed,omitempty" doc:"Served from the existing lock"`
}

// SolutionVendorOptions configures VendorSolutions.
type SolutionVendorOptions struct {
	// BundleRoot is the parent's bundle root.
	BundleRoot string
	// ExistingLock is the current lock; its entries are replayed (2a).
	ExistingLock *LockFile
	// Resolver lists and fetches catalog entries. Required when the plan
	// has non-path entries.
	Resolver SolutionResolver
	// Update re-resolves the selected aliases instead of replaying them.
	// Nil re-resolves none; UpdateAll re-resolves every alias.
	Update func(alias string) bool
	// DiscoverOptions configure discovery of path children.
	DiscoverOptions []DiscoverOption
	// MaxSize caps the total bytes unpacked from child bundles. Zero means
	// DefaultMaxBundleSize.
	MaxSize int64
	// PathPlugins pins the plugins of each source.path child into its scoped
	// lock. When nil, a path child keeps the scoped lock of its existing lock
	// entry (if the declaration is unchanged).
	PathPlugins PathPluginResolver
}

// PathPluginResolver pins a source.path child's plugins. existing holds the
// child's previously scoped pins to replay; it is nil when they must be
// re-resolved.
type PathPluginResolver func(ctx context.Context, child *solution.Solution, existing *LockFile) ([]LockPlugin, error)

// NewPathPluginResolver returns a PathPluginResolver that validates the
// child's bundle.plugins, applies their defaults, lists its plugin
// dependencies with deps, and pins them with VendorAllPlugins, exactly as a
// root solution's plugins are pinned.
func NewPathPluginResolver(deps func(context.Context, *solution.Solution) ([]solution.PluginDependency, error), opts VendorAllPluginsOptions) PathPluginResolver {
	return func(ctx context.Context, child *solution.Solution, existing *LockFile) ([]LockPlugin, error) {
		if len(child.Bundle.Plugins) > 0 {
			if err := ValidatePlugins(child); err != nil {
				return nil, fmt.Errorf("plugin validation failed: %w", err)
			}
			MergePluginDefaults(child)
		}
		pluginDeps, err := deps(ctx, child)
		if err != nil {
			return nil, err
		}
		if len(pluginDeps) == 0 {
			return nil, nil
		}
		res, err := VendorAllPlugins(ctx, pluginDeps, existing, opts)
		if err != nil {
			return nil, fmt.Errorf("pinning plugins: %w", err)
		}
		return res.ResolvedPlugins, nil
	}
}

// UpdateAll selects every alias for re-resolution.
func UpdateAll(string) bool { return true }

// VendorSolutions resolves every bundle.solutions entry of plan. Catalog
// entries are replayed from the lock when possible, otherwise resolved by
// origin; each child's document and bundle layer are unpacked in memory under
// its vendoredAt directory, and its published lock is copied, unchanged, into
// its entry's nested lock. Path entries record a digest of their file set and
// their plugins pinned by opts.PathPlugins.
// It writes nothing to disk; see VendorResult.WriteFiles. Errors are
// collected per alias.
func VendorSolutions(ctx context.Context, plan *SolutionDepPlan, opts SolutionVendorOptions) (*VendorResult, error) {
	res := &VendorResult{
		Fetched:  map[string][]byte{},
		Replayed: map[string][]byte{},
		Lock:     &LockFile{Version: LockFileVersion, Solutions: map[string]LockSolution{}},
	}
	if plan == nil || len(plan.Entries) == 0 {
		return res, nil
	}
	maxSize := opts.MaxSize
	if maxSize <= 0 {
		maxSize = DefaultMaxBundleSize
	}
	v := &solutionVendor{
		opts:   opts,
		res:    res,
		budget: &extractBudget{max: maxSize, remaining: maxSize},
		dirs:   map[string]string{},
	}

	var errs []error
	for _, e := range plan.Entries {
		if err := v.vendor(ctx, e); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", e.Dep.Name, err))
		}
	}
	if len(errs) > 0 {
		return nil, errors.Join(errs...)
	}
	res.VendoredFiles = slices.Sorted(func(yield func(string) bool) {
		for p := range res.Contents() {
			if !yield(p) {
				return
			}
		}
	})
	return res, nil
}

type solutionVendor struct {
	opts   SolutionVendorOptions
	res    *VendorResult
	budget *extractBudget
	// dirs maps a vendoredAt directory to the digest unpacked into it.
	dirs map[string]string
}

func (v *solutionVendor) vendor(ctx context.Context, e PlannedSolutionDep) error {
	alias := e.Dep.Name
	if e.Origin == OriginPath {
		return v.vendorPath(ctx, e)
	}
	if v.opts.Resolver == nil {
		return fmt.Errorf("no catalog resolver configured")
	}

	parts, replayed, err := v.replay(ctx, e)
	if err != nil {
		return err
	}
	if parts == nil {
		if parts, err = v.resolve(ctx, e); err != nil {
			return err
		}
	}
	if parts.Ref.Version == nil {
		return fmt.Errorf("%s served no version", e.Dep.ArtifactName())
	}

	name := e.Dep.ArtifactName()
	version := parts.Ref.Version.String()
	if err := checkChildLock(name, version, parts); err != nil {
		return err
	}
	vendoredAt := VendorDirName + "/" + name + "@" + version + "/"
	files, err := v.unpack(vendoredAt, parts)
	if err != nil {
		return err
	}
	depLock, err := newDependencyLock(parts.Lock)
	if err != nil {
		return fmt.Errorf("reading lock of %s@%s: %w", name, version, err)
	}

	v.res.Lock.Solutions[alias] = LockSolution{
		Name:              name,
		Constraint:        e.Dep.Version,
		Version:           version,
		Digest:            parts.Ref.Digest,
		ResolvedFrom:      parts.Catalog,
		ResolvedCanonical: parts.Ref.Remote,
		Source:            recordedSource(e.Dep),
		VendoredAt:        vendoredAt,
		Lock:              depLock,
	}
	v.res.Solutions = append(v.res.Solutions, VendoredSolution{
		Alias:             alias,
		Name:              name,
		Version:           version,
		Digest:            parts.Ref.Digest,
		ResolvedFrom:      parts.Catalog,
		ResolvedCanonical: parts.Ref.Remote,
		Origin:            e.Origin.String(),
		VendoredAt:        vendoredAt,
		Files:             files,
		Replayed:          replayed,
	})
	if parts.Ref.Remote == "" {
		v.res.Warnings = append(v.res.Warnings, fmt.Sprintf(
			"%s: uses the local build %s@%s; rebuilding this solution elsewhere needs that build in the local catalog",
			alias, name, version,
		))
	}
	return nil
}

// replay fetches the locked artifact when the lock entry still matches the
// declaration (2a). It returns nil parts when the entry must be resolved.
func (v *solutionVendor) replay(ctx context.Context, e PlannedSolutionDep) (*FetchedParts, bool, error) {
	alias := e.Dep.Name
	if e.Origin == OriginBuilt || (v.opts.Update != nil && v.opts.Update(alias)) || v.opts.ExistingLock == nil {
		return nil, false, nil
	}
	entry, ok := v.opts.ExistingLock.FindSolution(alias)
	if !ok || entry.Digest == "" || entry.ResolvedCanonical == "" || !LockEntryMatches(e.Dep, entry) {
		return nil, false, nil
	}
	parts, configured, err := fetchLocked(ctx, v.opts.Resolver, entry)
	if err != nil {
		return nil, false, err
	}
	if !configured {
		logger.FromContext(ctx).V(1).Info("locked catalog no longer configured; re-resolving",
			"alias", alias, "resolvedCanonical", entry.ResolvedCanonical)
		return nil, false, nil
	}
	return parts, true, nil
}

// resolve picks and fetches the artifact for e by origin (2b, 2c).
func (v *solutionVendor) resolve(ctx context.Context, e PlannedSolutionDep) (*FetchedParts, error) {
	name := e.Dep.ArtifactName()
	ref := catalog.Reference{Kind: catalog.ArtifactKindSolution, Name: name}
	constraint := fetchConstraint(ctx, e.Dep.Version)

	switch e.Origin {
	case OriginBuilt:
		return v.opts.Resolver.FetchParts(ctx, ref, catalog.WithSearchOrder(catalog.SearchBuilt()), catalog.WithVersionConstraint(constraint))
	case OriginRegistry:
		remoteID, _, ok := v.opts.Resolver.ConfiguredRemote(e.Dep.Source.Registry)
		if !ok {
			return nil, fmt.Errorf("source.registry %q is not a configured catalog", e.Dep.Source.Registry)
		}
		return v.opts.Resolver.FetchParts(ctx, ref, catalog.WithSearchOrder(catalog.SearchRemote(remoteID)), catalog.WithVersionConstraint(constraint))
	case OriginShortName, OriginPath:
	}

	if exact, err := semver.StrictNewVersion(strings.TrimPrefix(e.Dep.Version, "v")); err == nil {
		ref.Version = exact
		return v.opts.Resolver.FetchParts(ctx, ref)
	}
	return v.resolveShortName(ctx, name, e.Dep.Version)
}

// resolveShortName applies option A: the highest matching version across the
// chain wins, ties go to the higher-priority catalog, and the winner is
// fetched pinned to its digest and origin.
func (v *solutionVendor) resolveShortName(ctx context.Context, name, version string) (*FetchedParts, error) {
	var constraint *semver.Constraints
	if version != "" && !strings.EqualFold(version, latestVersion) {
		c, err := semver.NewConstraint(version)
		if err != nil {
			return nil, fmt.Errorf("invalid version constraint %q: %w", version, err)
		}
		c.IncludePrerelease = catalog.IncludePreReleaseFromContext(ctx)
		constraint = c
	}
	infos, err := v.opts.Resolver.ListSolutions(ctx, name)
	if err != nil {
		return nil, fmt.Errorf("listing versions of %s: %w", name, err)
	}
	best, ok := pickBestArtifact(ctx, infos, constraint)
	if !ok {
		return nil, fmt.Errorf("no version of %s matches %q (available: %s)", name, version, formatAvailableVersions(infos))
	}
	ref := catalog.Reference{
		Kind:    catalog.ArtifactKindSolution,
		Name:    name,
		Version: best.Reference.Version,
		Digest:  best.Digest,
		Remote:  best.Canonical,
		Built:   best.Canonical == "",
	}
	parts, err := v.opts.Resolver.FetchParts(ctx, ref)
	if err != nil {
		return nil, err
	}
	// Remote listings carry no digest (tags only); the pinned version and
	// origin are the guarantee there, and the lock records the served digest.
	if best.Digest != "" && parts.Ref.Digest != best.Digest {
		return nil, fmt.Errorf("%s@%s: served digest %s does not match listed digest %s",
			name, best.Reference.Version, parts.Ref.Digest, best.Digest)
	}
	return parts, nil
}

// pickBestArtifact returns the highest version satisfying constraint; the
// first entry wins a tie. Pre-releases need a constraint naming one or the
// pre-release context flag.
func pickBestArtifact(ctx context.Context, infos []catalog.ArtifactInfo, constraint *semver.Constraints) (catalog.ArtifactInfo, bool) {
	includePre := catalog.IncludePreReleaseFromContext(ctx)
	var best catalog.ArtifactInfo
	found := false
	for _, a := range infos {
		ver := a.Reference.Version
		if ver == nil {
			continue
		}
		if constraint == nil {
			if catalog.IsPreRelease(ver) && !includePre {
				continue
			}
		} else if !constraint.Check(ver) {
			continue
		}
		if !found || ver.GreaterThan(best.Reference.Version) {
			best, found = a, true
		}
	}
	return best, found
}

// fetchConstraint is the fetcher constraint for a declared version: empty and
// latest mean the newest stable version.
func fetchConstraint(ctx context.Context, version string) string {
	if version == "" || strings.EqualFold(version, latestVersion) {
		if catalog.IncludePreReleaseFromContext(ctx) {
			return ""
		}
		return stableConstraint
	}
	return version
}

// unpack adds the child's document and bundle files under vendoredAt and
// returns the file count. Aliases resolving to the same directory share it.
func (v *solutionVendor) unpack(vendoredAt string, parts *FetchedParts) (int, error) {
	if prev, ok := v.dirs[vendoredAt]; ok {
		if prev != parts.Ref.Digest {
			return 0, fmt.Errorf("%s: digest %s conflicts with %s already vendored there", vendoredAt, parts.Ref.Digest, prev)
		}
		return v.countFiles(vendoredAt), nil
	}
	files := map[string][]byte{vendoredSolutionFile: parts.Content}
	if len(parts.Bundle) > 0 {
		bundled, err := readBundleTarFiles(parts.Bundle, v.budget)
		if err != nil {
			return 0, fmt.Errorf("unpacking bundle of %s: %w", vendoredAt, err)
		}
		for rel, content := range bundled {
			if rel == vendoredSolutionFile {
				return 0, fmt.Errorf("unpacking bundle of %s: bundle contains %s, which collides with the solution document", vendoredAt, vendoredSolutionFile)
			}
			files[rel] = content
		}
	}
	// Replayed children are re-fetched too, so their directory is rewritten
	// from the fetched parts like any other.
	for rel, content := range files {
		v.res.Fetched[vendoredAt+rel] = content
	}
	v.dirs[vendoredAt] = parts.Ref.Digest
	v.res.Dirs = append(v.res.Dirs, vendoredAt)
	return len(files), nil
}

func (v *solutionVendor) countFiles(vendoredAt string) int {
	n := 0
	for p := range v.res.Contents() {
		if strings.HasPrefix(p, vendoredAt) {
			n++
		}
	}
	return n
}

// vendorPath records a path entry: the digest of its file set and its pinned
// plugins, scoped to the entry (3a).
func (v *solutionVendor) vendorPath(ctx context.Context, e PlannedSolutionDep) error {
	child, files, err := pathChild(v.opts.BundleRoot, e.File, v.opts.DiscoverOptions...)
	if err != nil {
		return err
	}
	digest, err := PathChildDigest(v.opts.BundleRoot, files, nil)
	if err != nil {
		return err
	}
	entry := LockSolution{
		Digest: digest,
		Source: recordedSource(e.Dep),
	}
	prev := v.previousPathEntry(e)
	switch {
	case v.opts.PathPlugins != nil:
		var existing *LockFile
		if prev != nil && prev.Lock != nil && (v.opts.Update == nil || !v.opts.Update(e.Dep.Name)) {
			existing = &LockFile{Version: LockFileVersion, Plugins: prev.Lock.Plugins}
		}
		pins, err := v.opts.PathPlugins(ctx, child, existing)
		if err != nil {
			return err
		}
		if len(pins) > 0 {
			entry.Lock = &DependencyLock{Plugins: pins}
		}
	case prev != nil:
		entry.Lock = prev.Lock
	}
	v.res.Lock.Solutions[e.Dep.Name] = entry
	v.res.Solutions = append(v.res.Solutions, VendoredSolution{
		Alias:  e.Dep.Name,
		Digest: digest,
		Origin: OriginPath.String(),
		Files:  len(files),
	})
	return nil
}

// previousPathEntry returns the existing lock entry of a path child when it
// was locked from the same declaration.
func (v *solutionVendor) previousPathEntry(e PlannedSolutionDep) *LockSolution {
	if v.opts.ExistingLock == nil {
		return nil
	}
	entry, ok := v.opts.ExistingLock.FindSolution(e.Dep.Name)
	if !ok || !LockEntryMatches(e.Dep, entry) {
		return nil
	}
	return &entry
}

// checkChildLock fails when a catalog child declares bundle.plugins or
// bundle.solutions but was published without a lock layer: the parent could
// not run it with the pins it was built with (3a).
func checkChildLock(name, version string, parts *FetchedParts) error {
	if len(parts.Lock) > 0 {
		return nil
	}
	var child solution.Solution
	if err := child.UnmarshalFromBytes(parts.Content); err != nil {
		return fmt.Errorf("parsing %s@%s: %w", name, version, err)
	}
	if len(child.Bundle.Plugins) == 0 && len(child.Bundle.Solutions) == 0 {
		return nil
	}
	return fmt.Errorf("%s@%s declares bundle.plugins or bundle.solutions but was published without a lock; rebuild and republish it", name, version)
}

// PathChildFiles returns the file set of a source.path child: its solution
// file plus every file its own discovery finds, as sorted slash paths
// relative to bundleRoot.
func PathChildFiles(bundleRoot, file string, opts ...DiscoverOption) ([]string, error) {
	_, files, err := pathChild(bundleRoot, file, opts...)
	return files, err
}

// pathChild parses a source.path child and returns it with its file set.
func pathChild(bundleRoot, file string, opts ...DiscoverOption) (*solution.Solution, []string, error) {
	d := newDiscoverer(bundleRoot, opts...)
	abs := filepath.Join(bundleRoot, filepath.FromSlash(file))
	content, err := d.cfg.readFile(abs)
	if err != nil {
		return nil, nil, fmt.Errorf("reading %s: %w", file, err)
	}
	var child solution.Solution
	if err := child.UnmarshalFromBytes(content); err != nil {
		return nil, nil, fmt.Errorf("parsing %s: %w", file, err)
	}
	if err := d.discover(&child, filepath.Dir(abs), file, nil); err != nil {
		return nil, nil, fmt.Errorf("discovering files of %s: %w", file, err)
	}
	set := map[string]bool{path.Clean(file): true}
	for _, f := range d.result.LocalFiles {
		set[f.RelPath] = true
	}
	out := make([]string, 0, len(set))
	for f := range set {
		out = append(out, f)
	}
	slices.Sort(out)
	return &child, out, nil
}

// PathChildDigest hashes a path child's file set: sha256 over the sorted
// lines "<relpath>\x00sha256:<hex>\n". readFile defaults to os.ReadFile and
// receives paths joined to bundleRoot.
func PathChildDigest(bundleRoot string, files []string, readFile func(string) ([]byte, error)) (string, error) {
	if readFile == nil {
		readFile = os.ReadFile
	}
	sorted := slices.Clone(files)
	slices.Sort(sorted)
	h := sha256.New()
	for _, f := range sorted {
		content, err := readFile(filepath.Join(bundleRoot, filepath.FromSlash(f)))
		if err != nil {
			return "", fmt.Errorf("reading %s: %w", f, err)
		}
		sum := sha256.Sum256(content)
		fmt.Fprintf(h, "%s\x00sha256:%s\n", f, hex.EncodeToString(sum[:]))
	}
	return "sha256:" + hex.EncodeToString(h.Sum(nil)), nil
}

// recordedSource is the source a lock entry records for dep: nil for short
// names, otherwise a copy of the declaration.
func recordedSource(dep solution.SubSolution) *solution.DependencySource {
	if dep.Source == nil || *dep.Source == (solution.DependencySource{}) {
		return nil
	}
	s := *dep.Source
	return &s
}

func sourcesEqual(a, b *solution.DependencySource) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

// readBundleTarFiles reads a bundle tar's regular files into memory, keyed by
// slash path. Nested bundle tars are kept as files. Links and non-local
// names are rejected; the bundle manifest is required.
func readBundleTarFiles(data []byte, budget *extractBudget) (map[string][]byte, error) {
	tr := tar.NewReader(bytes.NewReader(data))
	files := map[string][]byte{}
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("reading tar entry: %w", err)
		}
		name := path.Clean(strings.ReplaceAll(hdr.Name, "\\", "/"))
		if !filepath.IsLocal(filepath.FromSlash(name)) {
			return nil, fmt.Errorf("tar entry %q escapes the bundle", hdr.Name)
		}
		switch hdr.Typeflag {
		case tar.TypeDir:
			continue
		case tar.TypeReg:
		default:
			return nil, fmt.Errorf("tar entry %q is not a regular file", hdr.Name)
		}
		if err := budget.take(name, hdr.Size); err != nil {
			return nil, err
		}
		content, err := io.ReadAll(tr)
		if err != nil {
			return nil, fmt.Errorf("reading %s: %w", name, err)
		}
		files[name] = content
	}
	if _, ok := files[BundleManifestPath]; !ok {
		return nil, fmt.Errorf("bundle tar does not contain a manifest at %s", BundleManifestPath)
	}
	return files, nil
}
