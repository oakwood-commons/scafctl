// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package bundler

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/oakwood-commons/scafctl/pkg/action"
	"github.com/oakwood-commons/scafctl/pkg/catalog"
	"github.com/oakwood-commons/scafctl/pkg/paths"
	"github.com/oakwood-commons/scafctl/pkg/resolver"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"gopkg.in/yaml.v3"
)

// MaxDiffFilePreviewBytes caps per-file UTF-8 content loaded into bundle diff
// previews (256 KB). Larger files are truncated with a byte-size summary.
const MaxDiffFilePreviewBytes int64 = 256 * 1024

// DiffResult is the structured output of a bundle diff, describing all changes
// between two bundled solution versions including solution YAML, files,
// vendored dependencies, and plugin changes.
type DiffResult struct {
	RefA     string        `json:"refA" yaml:"refA"`
	RefB     string        `json:"refB" yaml:"refB"`
	Solution *SolutionDiff `json:"solution,omitempty" yaml:"solution,omitempty"`
	Files    *FilesDiff    `json:"files,omitempty" yaml:"files,omitempty"`
	Vendored *VendoredDiff `json:"vendoredDependencies,omitempty" yaml:"vendoredDependencies,omitempty"`
	Plugins  *PluginsDiff  `json:"plugins,omitempty" yaml:"plugins,omitempty"`
}

// SolutionDiff holds changes to the solution structure.
type SolutionDiff struct {
	Resolvers DiffSets              `json:"resolvers,omitempty" yaml:"resolvers,omitempty" doc:"Resolver name sets added, removed, or modified"`
	Actions   DiffSets              `json:"actions,omitempty" yaml:"actions,omitempty" doc:"Action name sets added, removed, or modified"`
	Changes   []SolutionFieldChange `json:"changes,omitempty" yaml:"changes,omitempty" doc:"Structural field-level differences between the compared solutions" maxItems:"1000"`
}

// SolutionFieldChange describes a single structural field change in a solution.
type SolutionFieldChange struct {
	Field    string `json:"field" yaml:"field" doc:"Dot-separated path of the changed field" maxLength:"512" example:"spec.resolvers.appName"`
	Type     string `json:"type" yaml:"type" doc:"Change type (added, removed, changed)" maxLength:"16" example:"changed"`
	OldValue any    `json:"oldValue,omitempty" yaml:"oldValue,omitempty" doc:"Value before the change"`
	NewValue any    `json:"newValue,omitempty" yaml:"newValue,omitempty" doc:"Value after the change"`
}

// DiffSets contains added/removed/modified name lists.
type DiffSets struct {
	Added    []string `json:"added,omitempty" yaml:"added,omitempty"`
	Removed  []string `json:"removed,omitempty" yaml:"removed,omitempty"`
	Modified []string `json:"modified,omitempty" yaml:"modified,omitempty"`
}

// FilesDiff holds changes to bundled files.
type FilesDiff struct {
	Added    []FileDiffEntry `json:"added,omitempty" yaml:"added,omitempty"`
	Removed  []FileDiffEntry `json:"removed,omitempty" yaml:"removed,omitempty"`
	Modified []FileDiffEntry `json:"modified,omitempty" yaml:"modified,omitempty"`
}

// FileDiffEntry describes a changed file.
type FileDiffEntry struct {
	Path       string `json:"path" yaml:"path" doc:"Relative path of the bundled file" maxLength:"512" example:"templates/config.yaml"`
	Size       int64  `json:"size,omitempty" yaml:"size,omitempty" doc:"Current or removed file size in bytes" maximum:"1073741824" example:"1024"`
	SizeBefore int64  `json:"sizeBefore,omitempty" yaml:"sizeBefore,omitempty" doc:"Previous file size in bytes for modified files" maximum:"1073741824" example:"512"`
	Before     any    `json:"before,omitempty" yaml:"before,omitempty" doc:"Previous UTF-8 file content or binary/truncation summary"`
	After      any    `json:"after,omitempty" yaml:"after,omitempty" doc:"New UTF-8 file content or binary/truncation summary"`
}

// VendoredDiff lists vendored dependency changes.
type VendoredDiff struct {
	Added    []VendoredEntry   `json:"added,omitempty" yaml:"added,omitempty"`
	Removed  []VendoredEntry   `json:"removed,omitempty" yaml:"removed,omitempty"`
	Upgraded []VendoredUpgrade `json:"upgraded,omitempty" yaml:"upgraded,omitempty"`
}

// VendoredEntry describes a vendored dependency.
type VendoredEntry struct {
	Name    string `json:"name" yaml:"name"`
	Version string `json:"version,omitempty" yaml:"version,omitempty"`
}

// VendoredUpgrade describes a vendored dependency version change.
type VendoredUpgrade struct {
	Name string `json:"name" yaml:"name"`
	From string `json:"from" yaml:"from"`
	To   string `json:"to" yaml:"to"`
}

// PluginsDiff lists plugin dependency changes.
type PluginsDiff struct {
	Added    []PluginDiffEntry `json:"added,omitempty" yaml:"added,omitempty"`
	Removed  []PluginDiffEntry `json:"removed,omitempty" yaml:"removed,omitempty"`
	Modified []PluginDiffEntry `json:"modified,omitempty" yaml:"modified,omitempty"`
}

// PluginDiffEntry describes a plugin change.
type PluginDiffEntry struct {
	Name        string `json:"name" yaml:"name"`
	VersionFrom string `json:"versionFrom,omitempty" yaml:"versionFrom,omitempty"`
	VersionTo   string `json:"versionTo,omitempty" yaml:"versionTo,omitempty"`
}

// ExtractedArtifact holds a fetched and parsed solution with its temporary directory.
type ExtractedArtifact struct {
	Sol    *solution.Solution
	TmpDir string
}

// Cleanup removes the temporary directory if one was created.
func (e *ExtractedArtifact) Cleanup() {
	if e != nil && e.TmpDir != "" {
		os.RemoveAll(e.TmpDir)
	}
}

// FetchAndExtract fetches a solution artifact from the catalog, parses it, and
// extracts any bundle data into a temporary directory.
func FetchAndExtract(ctx context.Context, cat *catalog.LocalCatalog, refStr string) (*ExtractedArtifact, *BundleManifest, error) {
	ref, err := catalog.ParseReference(catalog.ArtifactKindSolution, refStr)
	if err != nil {
		return nil, nil, fmt.Errorf("invalid reference %q: %w", refStr, err)
	}

	content, bundleData, _, err := cat.FetchWithBundle(ctx, ref)
	if err != nil {
		return nil, nil, err
	}

	var sol solution.Solution
	if err := sol.LoadFromBytes(content); err != nil {
		return nil, nil, fmt.Errorf("failed to parse solution: %w", err)
	}

	result := &ExtractedArtifact{Sol: &sol}
	var manifest *BundleManifest

	if len(bundleData) > 0 {
		tmpDir, err := os.MkdirTemp("", paths.AppName()+"-diff-*")
		if err != nil {
			return nil, nil, err
		}
		result.TmpDir = tmpDir

		manifest, err = ExtractBundleTar(bundleData, tmpDir)
		if err != nil {
			os.RemoveAll(tmpDir)
			return nil, nil, err
		}
	}

	if manifest == nil {
		manifest = &BundleManifest{Version: 1, Root: "."}
	}
	if len(manifest.Plugins) == 0 && len(sol.Bundle.Plugins) > 0 {
		manifest.Plugins = make([]BundlePluginEntry, 0, len(sol.Bundle.Plugins))
		for _, p := range sol.Bundle.Plugins {
			manifest.Plugins = append(manifest.Plugins, BundlePluginEntry{
				Name:     p.ArtifactName(),
				Kind:     string(p.Kind),
				Version:  p.Version,
				Registry: p.Registry(),
			})
		}
	}

	return result, manifest, nil
}

// DiffSolutions compares two solution structures and returns the differences.
func DiffSolutions(a, b *solution.Solution) *SolutionDiff {
	if a == nil {
		a = &solution.Solution{}
	}
	if b == nil {
		b = &solution.Solution{}
	}

	diff := &SolutionDiff{}

	// Compare resolvers
	diff.Resolvers = diffNamedMap(a.Spec.Resolvers, b.Spec.Resolvers, resolverEqual)

	// Compare actions
	var actionsA, actionsB map[string]*action.Action
	if a.Spec.Workflow != nil {
		actionsA = a.Spec.Workflow.Actions
	}
	if b.Spec.Workflow != nil {
		actionsB = b.Spec.Workflow.Actions
	}
	diff.Actions = diffNamedMap(actionsA, actionsB, actionEqual)

	if len(diff.Resolvers.Added) == 0 && len(diff.Resolvers.Removed) == 0 &&
		len(diff.Resolvers.Modified) == 0 && len(diff.Actions.Added) == 0 &&
		len(diff.Actions.Removed) == 0 && len(diff.Actions.Modified) == 0 {
		return nil
	}

	return diff
}

func diffNamedMap[T any](a, b map[string]T, equalFn func(T, T) bool) DiffSets {
	var ds DiffSets
	for name := range b {
		if _, exists := a[name]; !exists {
			ds.Added = append(ds.Added, name)
		}
	}
	for name := range a {
		if _, exists := b[name]; !exists {
			ds.Removed = append(ds.Removed, name)
		}
	}
	for name, va := range a {
		if vb, exists := b[name]; exists && !equalFn(va, vb) {
			ds.Modified = append(ds.Modified, name)
		}
	}
	sort.Strings(ds.Added)
	sort.Strings(ds.Removed)
	sort.Strings(ds.Modified)
	return ds
}

func resolverEqual(a, b *resolver.Resolver) bool {
	if a == nil && b == nil {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	aCopy := *a
	bCopy := *b
	aCopy.Name = ""
	bCopy.Name = ""
	return yamlEqual(&aCopy, &bCopy)
}

func actionEqual(a, b *action.Action) bool {
	if a == nil && b == nil {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	aCopy := *a
	bCopy := *b
	aCopy.Name = ""
	bCopy.Name = ""
	if aCopy.ResultSchema != nil || bCopy.ResultSchema != nil {
		if !jsonEqual(aCopy.ResultSchema, bCopy.ResultSchema) {
			return false
		}
		aCopy.ResultSchema = nil
		bCopy.ResultSchema = nil
	}
	return yamlEqual(&aCopy, &bCopy)
}

func yamlEqual(a, b any) bool {
	bytesA, errA := yaml.Marshal(a)
	bytesB, errB := yaml.Marshal(b)
	if errA != nil || errB != nil {
		return reflect.DeepEqual(a, b)
	}
	return bytes.Equal(bytesA, bytesB)
}

func jsonEqual(a, b any) bool {
	bytesA, errA := json.Marshal(a)
	bytesB, errB := json.Marshal(b)
	if errA != nil || errB != nil {
		return reflect.DeepEqual(a, b)
	}
	return bytes.Equal(bytesA, bytesB)
}

// DiffFiles compares two bundle manifests and returns the file differences.
func DiffFiles(a, b *BundleManifest, ignore []string) *FilesDiff {
	diff := &FilesDiff{}

	filesA := make(map[string]BundleFileEntry)
	if a != nil {
		for _, f := range a.Files {
			filesA[f.Path] = f
		}
	}
	filesB := make(map[string]BundleFileEntry)
	if b != nil {
		for _, f := range b.Files {
			filesB[f.Path] = f
		}
	}

	// Ignore vendor and manifest paths for files diff
	isInternal := func(path string) bool {
		return strings.HasPrefix(path, ".scafctl/")
	}

	for path, fb := range filesB {
		if isInternal(path) {
			continue
		}
		if ShouldIgnore(path, ignore) {
			continue
		}
		if _, exists := filesA[path]; !exists {
			diff.Added = append(diff.Added, FileDiffEntry{Path: path, Size: fb.Size})
		}
	}

	for path, fa := range filesA {
		if isInternal(path) {
			continue
		}
		if ShouldIgnore(path, ignore) {
			continue
		}
		if _, exists := filesB[path]; !exists {
			diff.Removed = append(diff.Removed, FileDiffEntry{Path: path, Size: fa.Size})
		}
	}

	for path, fb := range filesB {
		if isInternal(path) {
			continue
		}
		if ShouldIgnore(path, ignore) {
			continue
		}
		fa, exists := filesA[path]
		if exists && fa.Digest != fb.Digest {
			diff.Modified = append(diff.Modified, FileDiffEntry{Path: path, Size: fb.Size, SizeBefore: fa.Size})
		}
	}

	sort.Slice(diff.Added, func(i, j int) bool { return diff.Added[i].Path < diff.Added[j].Path })
	sort.Slice(diff.Removed, func(i, j int) bool { return diff.Removed[i].Path < diff.Removed[j].Path })
	sort.Slice(diff.Modified, func(i, j int) bool { return diff.Modified[i].Path < diff.Modified[j].Path })

	if len(diff.Added) == 0 && len(diff.Removed) == 0 && len(diff.Modified) == 0 {
		return nil
	}
	return diff
}

// PopulateFilesDiffContent reads UTF-8 text (or binary/size summaries) from
// extracted bundle directories into each FileDiffEntry's Before and After
// fields, bounded by MaxDiffFilePreviewBytes and confined within tmpDirA/tmpDirB.
func PopulateFilesDiffContent(diff *FilesDiff, tmpDirA, tmpDirB string) {
	if diff == nil {
		return
	}
	var rootA, rootB *os.Root
	if tmpDirA != "" {
		if r, err := os.OpenRoot(tmpDirA); err == nil {
			rootA = r
			defer rootA.Close()
		}
	}
	if tmpDirB != "" {
		if r, err := os.OpenRoot(tmpDirB); err == nil {
			rootB = r
			defer rootB.Close()
		}
	}
	for i := range diff.Added {
		diff.Added[i].After = readConfinedDiffPreview(rootB, diff.Added[i].Path)
	}
	for i := range diff.Removed {
		diff.Removed[i].Before = readConfinedDiffPreview(rootA, diff.Removed[i].Path)
	}
	for i := range diff.Modified {
		diff.Modified[i].Before = readConfinedDiffPreview(rootA, diff.Modified[i].Path)
		diff.Modified[i].After = readConfinedDiffPreview(rootB, diff.Modified[i].Path)
	}
}

func readConfinedDiffPreview(root *os.Root, entryPath string) any {
	if root == nil || entryPath == "" {
		return nil
	}
	localPath := filepath.FromSlash(entryPath)
	if !filepath.IsLocal(localPath) {
		return nil
	}

	f, err := root.Open(localPath)
	if err != nil {
		return nil
	}
	defer f.Close()

	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() {
		return nil
	}

	data, err := io.ReadAll(io.LimitReader(f, MaxDiffFilePreviewBytes+1))
	if err != nil {
		return nil
	}

	if bytes.IndexByte(data, 0) >= 0 {
		return fmt.Sprintf("(binary file, %s)", FormatSize(fi.Size()))
	}

	if int64(len(data)) > MaxDiffFilePreviewBytes {
		chunk := trimIncompleteUTF8Suffix(data[:MaxDiffFilePreviewBytes])
		if !utf8.Valid(chunk) {
			return fmt.Sprintf("(binary file, %s)", FormatSize(fi.Size()))
		}
		return fmt.Sprintf("%s\n... (truncated, %s total)", string(chunk), FormatSize(fi.Size()))
	}

	if !utf8.Valid(data) {
		return fmt.Sprintf("(binary file, %s)", FormatSize(fi.Size()))
	}
	return string(data)
}

func trimIncompleteUTF8Suffix(b []byte) []byte {
	for i := 1; i <= 3 && i <= len(b); i++ {
		tail := b[len(b)-i:]
		if utf8.Valid(tail) {
			return b
		}
		if tail[0] >= 0xC2 && tail[0] <= 0xF4 && !utf8.FullRune(tail) {
			return b[:len(b)-i]
		}
	}
	return b
}

type vendoredItem struct {
	name    string
	version string
	digest  string
}

// DiffVendored compares vendored dependencies between two bundle manifests.
func DiffVendored(a, b *BundleManifest) *VendoredDiff {
	diff := &VendoredDiff{}

	collect := func(m *BundleManifest) []vendoredItem {
		if m == nil {
			return nil
		}
		var out []vendoredItem
		for _, f := range m.Files {
			if strings.HasPrefix(f.Path, ".scafctl/vendor/") {
				stem := strings.TrimPrefix(f.Path, ".scafctl/vendor/")
				stem = strings.TrimSuffix(stem, ".yaml")
				n, v := SplitNameVersion(stem)
				out = append(out, vendoredItem{name: n, version: v, digest: f.Digest})
			}
		}
		return out
	}

	itemsA := collect(a)
	itemsB := collect(b)

	// Cancel exact matching name@version + digest pairs first.
	usedA := make([]bool, len(itemsA))
	usedB := make([]bool, len(itemsB))
	for ib, vb := range itemsB {
		for ia, va := range itemsA {
			if usedA[ia] {
				continue
			}
			if va.name == vb.name && va.version == vb.version && va.digest == vb.digest {
				usedA[ia] = true
				usedB[ib] = true
				break
			}
		}
	}

	// Pair remaining same name@version entries whose digests changed before
	// falling back to cross-version matching by name.
	for ib, vb := range itemsB {
		if usedB[ib] {
			continue
		}
		for ia, va := range itemsA {
			if usedA[ia] {
				continue
			}
			if va.name == vb.name && va.version == vb.version {
				usedA[ia] = true
				usedB[ib] = true
				diff.Upgraded = append(diff.Upgraded, VendoredUpgrade{
					Name: va.name,
					From: va.version,
					To:   vb.version,
				})
				break
			}
		}
	}

	remA := make(map[string][]vendoredItem)
	for ia, va := range itemsA {
		if !usedA[ia] {
			remA[va.name] = append(remA[va.name], va)
		}
	}
	remB := make(map[string][]vendoredItem)
	for ib, vb := range itemsB {
		if !usedB[ib] {
			remB[vb.name] = append(remB[vb.name], vb)
		}
	}

	nameSet := make(map[string]struct{}, len(remA)+len(remB))
	for n := range remA {
		nameSet[n] = struct{}{}
	}
	for n := range remB {
		nameSet[n] = struct{}{}
	}
	names := make([]string, 0, len(nameSet))
	for n := range nameSet {
		names = append(names, n)
	}
	sort.Strings(names)

	for _, n := range names {
		listA := remA[n]
		listB := remB[n]
		if len(listA) == 1 && len(listB) == 1 {
			diff.Upgraded = append(diff.Upgraded, VendoredUpgrade{
				Name: n,
				From: listA[0].version,
				To:   listB[0].version,
			})
			continue
		}
		for _, vb := range listB {
			diff.Added = append(diff.Added, VendoredEntry{Name: vb.name, Version: vb.version})
		}
		for _, va := range listA {
			diff.Removed = append(diff.Removed, VendoredEntry{Name: va.name, Version: va.version})
		}
	}

	sort.Slice(diff.Added, func(i, j int) bool {
		if diff.Added[i].Name != diff.Added[j].Name {
			return diff.Added[i].Name < diff.Added[j].Name
		}
		return diff.Added[i].Version < diff.Added[j].Version
	})
	sort.Slice(diff.Removed, func(i, j int) bool {
		if diff.Removed[i].Name != diff.Removed[j].Name {
			return diff.Removed[i].Name < diff.Removed[j].Name
		}
		return diff.Removed[i].Version < diff.Removed[j].Version
	})
	sort.Slice(diff.Upgraded, func(i, j int) bool {
		if diff.Upgraded[i].Name != diff.Upgraded[j].Name {
			return diff.Upgraded[i].Name < diff.Upgraded[j].Name
		}
		if diff.Upgraded[i].From != diff.Upgraded[j].From {
			return diff.Upgraded[i].From < diff.Upgraded[j].From
		}
		return diff.Upgraded[i].To < diff.Upgraded[j].To
	})

	if len(diff.Added) == 0 && len(diff.Removed) == 0 && len(diff.Upgraded) == 0 {
		return nil
	}
	return diff
}

// DiffPlugins compares plugin dependencies between two bundle manifests.
func DiffPlugins(a, b *BundleManifest) *PluginsDiff {
	diff := &PluginsDiff{}

	var listA, listB []BundlePluginEntry
	if a != nil {
		listA = a.Plugins
	}
	if b != nil {
		listB = b.Plugins
	}

	usedA := make([]bool, len(listA))
	usedB := make([]bool, len(listB))

	// Pair full plugin identities (registry, name, kind) first so distinct kinds
	// sharing a name and registry never overwrite each other.
	for ib, pb := range listB {
		for ia, pa := range listA {
			if usedA[ia] {
				continue
			}
			if pa.Registry == pb.Registry && pa.Name == pb.Name && pa.Kind == pb.Kind {
				usedA[ia] = true
				usedB[ib] = true
				if pa.Version != pb.Version {
					diff.Modified = append(diff.Modified, PluginDiffEntry{
						Name:        pb.Name,
						VersionFrom: pa.Version,
						VersionTo:   pb.Version,
					})
				}
				break
			}
		}
	}

	remA := make(map[string][]BundlePluginEntry)
	for ia, pa := range listA {
		if !usedA[ia] {
			k := pluginEntryKey(pa)
			remA[k] = append(remA[k], pa)
		}
	}
	remB := make(map[string][]BundlePluginEntry)
	for ib, pb := range listB {
		if !usedB[ib] {
			k := pluginEntryKey(pb)
			remB[k] = append(remB[k], pb)
		}
	}

	keysSet := make(map[string]struct{}, len(remA)+len(remB))
	for k := range remA {
		keysSet[k] = struct{}{}
	}
	for k := range remB {
		keysSet[k] = struct{}{}
	}
	keys := make([]string, 0, len(keysSet))
	for k := range keysSet {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	for _, k := range keys {
		unmatchedA := remA[k]
		unmatchedB := remB[k]
		if len(unmatchedA) == 1 && len(unmatchedB) == 1 {
			diff.Modified = append(diff.Modified, PluginDiffEntry{
				Name:        unmatchedB[0].Name,
				VersionFrom: unmatchedA[0].Version,
				VersionTo:   unmatchedB[0].Version,
			})
			continue
		}
		for _, pb := range unmatchedB {
			diff.Added = append(diff.Added, PluginDiffEntry{Name: pb.Name, VersionTo: pb.Version})
		}
		for _, pa := range unmatchedA {
			diff.Removed = append(diff.Removed, PluginDiffEntry{Name: pa.Name, VersionFrom: pa.Version})
		}
	}

	sort.Slice(diff.Added, func(i, j int) bool {
		if diff.Added[i].Name != diff.Added[j].Name {
			return diff.Added[i].Name < diff.Added[j].Name
		}
		return diff.Added[i].VersionTo < diff.Added[j].VersionTo
	})
	sort.Slice(diff.Removed, func(i, j int) bool {
		if diff.Removed[i].Name != diff.Removed[j].Name {
			return diff.Removed[i].Name < diff.Removed[j].Name
		}
		return diff.Removed[i].VersionFrom < diff.Removed[j].VersionFrom
	})
	sort.Slice(diff.Modified, func(i, j int) bool {
		if diff.Modified[i].Name != diff.Modified[j].Name {
			return diff.Modified[i].Name < diff.Modified[j].Name
		}
		if diff.Modified[i].VersionFrom != diff.Modified[j].VersionFrom {
			return diff.Modified[i].VersionFrom < diff.Modified[j].VersionFrom
		}
		return diff.Modified[i].VersionTo < diff.Modified[j].VersionTo
	})

	if len(diff.Added) == 0 && len(diff.Removed) == 0 && len(diff.Modified) == 0 {
		return nil
	}
	return diff
}

// pluginEntryKey identifies a plugin entry by its registry-qualified artifact
// name so the same artifact leaf fetched from different registries does not
// collide.
func pluginEntryKey(p BundlePluginEntry) string {
	return p.Registry + "\x00" + p.Name
}

// MapKeys converts a map with string keys to a map[string]bool.
func MapKeys[V any](m map[string]V) map[string]bool {
	result := make(map[string]bool, len(m))
	for k := range m {
		result[k] = true
	}
	return result
}

// ComputeDiffSets computes added/removed/modified sets from two maps.
func ComputeDiffSets(a, b map[string]bool) DiffSets {
	return ComputeDiffSetsFromBool(a, b)
}

// ComputeDiffSetsFromBool computes added/removed/modified sets from two bool maps.
func ComputeDiffSetsFromBool(a, b map[string]bool) DiffSets {
	var ds DiffSets
	for name := range b {
		if !a[name] {
			ds.Added = append(ds.Added, name)
		}
	}
	for name := range a {
		if !b[name] {
			ds.Removed = append(ds.Removed, name)
		}
	}
	// Items present in both are potentially modified (structural compare would be needed)
	for name := range b {
		if a[name] {
			ds.Modified = append(ds.Modified, name)
		}
	}
	sort.Strings(ds.Added)
	sort.Strings(ds.Removed)
	sort.Strings(ds.Modified)
	return ds
}

// SplitNameVersion splits a "name@version" string into name and version parts.
func SplitNameVersion(s string) (string, string) {
	if idx := strings.LastIndex(s, "@"); idx != -1 {
		return s[:idx], s[idx+1:]
	}
	return s, ""
}

// ShouldIgnore returns true if the given path matches any of the provided glob patterns.
func ShouldIgnore(path string, patterns []string) bool {
	for _, p := range patterns {
		if MatchGlob(p, path) {
			return true
		}
	}
	return false
}

// CountChanges returns a human-readable summary of all changes in a DiffResult.
func CountChanges(result *DiffResult) string {
	var parts []string
	if result.Solution != nil {
		resolverChanges := len(result.Solution.Resolvers.Added) + len(result.Solution.Resolvers.Removed) + len(result.Solution.Resolvers.Modified)
		if resolverChanges > 0 {
			parts = append(parts, fmt.Sprintf("%d resolver(s) changed", resolverChanges))
		}
		actionChanges := len(result.Solution.Actions.Added) + len(result.Solution.Actions.Removed) + len(result.Solution.Actions.Modified)
		if actionChanges > 0 {
			parts = append(parts, fmt.Sprintf("%d action(s) changed", actionChanges))
		}
		if resolverChanges == 0 && actionChanges == 0 && len(result.Solution.Changes) > 0 {
			parts = append(parts, fmt.Sprintf("%d solution change(s)", len(result.Solution.Changes)))
		}
	}
	if result.Files != nil {
		fileChanges := len(result.Files.Added) + len(result.Files.Removed) + len(result.Files.Modified)
		if fileChanges > 0 {
			parts = append(parts, fmt.Sprintf("%d file(s) changed", fileChanges))
		}
	}
	if result.Vendored != nil {
		vendorChanges := len(result.Vendored.Added) + len(result.Vendored.Removed) + len(result.Vendored.Upgraded)
		if vendorChanges > 0 {
			parts = append(parts, fmt.Sprintf("%d dependency(ies) changed", vendorChanges))
		}
	}
	if result.Plugins != nil {
		pluginChanges := len(result.Plugins.Added) + len(result.Plugins.Removed) + len(result.Plugins.Modified)
		if pluginChanges > 0 {
			parts = append(parts, fmt.Sprintf("%d plugin(s) changed", pluginChanges))
		}
	}
	if len(parts) == 0 {
		return "no changes"
	}
	return strings.Join(parts, ", ")
}

// FormatSize returns a human-readable file size string.
func FormatSize(b int64) string {
	switch {
	case b >= 1024*1024:
		return fmt.Sprintf("%.1f MB", float64(b)/(1024*1024))
	case b >= 1024:
		return fmt.Sprintf("%.1f KB", float64(b)/1024)
	default:
		return fmt.Sprintf("%d B", b)
	}
}

// MatchGlob tests whether a path matches a glob pattern.
// Uses filepath.Match for single-level patterns and a simple recursive check for **.
func MatchGlob(pattern, path string) bool {
	matched, _ := filepath.Match(pattern, path)
	if matched {
		return true
	}
	// Simple ** support: if pattern contains **, try matching the suffix
	if len(pattern) > 2 {
		for i := range pattern {
			if i+1 < len(pattern) && pattern[i] == '*' && pattern[i+1] == '*' {
				suffix := pattern[i+2:]
				if len(suffix) > 0 && suffix[0] == '/' {
					suffix = suffix[1:]
				}
				// Try matching suffix against path and all subdirectories
				m, _ := filepath.Match(suffix, filepath.Base(path))
				if m {
					return true
				}
			}
		}
	}
	return false
}
