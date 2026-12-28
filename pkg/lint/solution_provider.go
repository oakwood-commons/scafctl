// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package lint

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	iofs "io/fs"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"

	"github.com/bmatcuk/doublestar/v4"
	"github.com/go-logr/logr"
	"github.com/oakwood-commons/scafctl/pkg/action"
	"github.com/oakwood-commons/scafctl/pkg/call"
	"github.com/oakwood-commons/scafctl/pkg/catalog"
	"github.com/oakwood-commons/scafctl/pkg/catalog/catalogindex"
	"github.com/oakwood-commons/scafctl/pkg/config"
	scafpath "github.com/oakwood-commons/scafctl/pkg/filepath"
	"github.com/oakwood-commons/scafctl/pkg/fs"
	"github.com/oakwood-commons/scafctl/pkg/paths"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/resolver"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/solution/bundler"
	"github.com/oakwood-commons/scafctl/pkg/solution/execute"
	"github.com/oakwood-commons/scafctl/pkg/solution/inspect"
	"github.com/oakwood-commons/scafctl/pkg/solution/load"
	"github.com/oakwood-commons/scafctl/pkg/solution/source"
	"github.com/oakwood-commons/scafctl/pkg/solution/walk"
	"github.com/oakwood-commons/scafctl/pkg/spec"
	"github.com/opencontainers/go-digest"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	yaml "gopkg.in/yaml.v3"
)

const (
	solutionProviderName         = "solution"
	ruleSolutionSourceUnresolved = "solution-source-unresolved"
	ruleSolutionInputUnknown     = "solution-input-unknown"
	ruleSolutionInputMissing     = "solution-input-missing"
	ruleSolutionTargetUnknown    = "solution-target-unknown"

	// maxChildCycleScanDepth bounds transitive child-solution cycle walks.
	maxChildCycleScanDepth = 16

	// maxCatalogMetadataBytes bounds OCI manifest and v2 bundle-manifest JSON reads.
	maxCatalogMetadataBytes int64 = 4 * 1024 * 1024
)

var errChildCycle = errors.New("circular child solution reference")

// lintChildSolutions validates 'provider: solution' steps across resolver
// phases (resolve.with, transform.with, validate.with) and workflow sections
// (workflow.actions, workflow.finally) strictly offline against statically
// known child solutions (contained local files or local catalog entries).
func lintChildSolutions(
	ctx context.Context,
	sol *solution.Solution,
	filePath string,
	result *Result,
	registry providerLookup,
) {
	if sol == nil {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}

	solutionDefaults := solutionPluginDefaults(sol)
	analyzer := newChildSolutionAnalyzer(ctx, sol, filePath, registry)
	defer analyzer.close()

	resolveStepInputs := func(prov, callName string, stepInputs, stepArgs map[string]*spec.ValueRef) (map[string]*spec.ValueRef, bool) {
		if prov == solutionProviderName {
			return mergeStepDefaultsForLint(stepInputs, solutionDefaults, callName == ""), true
		}
		if prov == "" && callName != "" && sol.Spec.Calls != nil {
			if def := sol.Spec.Calls[callName]; def != nil && def.Provider == solutionProviderName {
				return bindCallInputsForLint(def, stepArgs), true
			}
		}
		return nil, false
	}

	_ = walk.Walk(sol, &walk.Visitor{
		ProviderSource: func(path string, ps *resolver.ProviderSource) error {
			if inputs, ok := resolveStepInputs(ps.Provider, ps.Call, ps.Inputs, ps.Args); ok {
				analyzer.lintStep(strings.TrimPrefix(path, "spec."), inputs, false, result)
			}
			return nil
		},
		ProviderTransform: func(path string, pt *resolver.ProviderTransform) error {
			if inputs, ok := resolveStepInputs(pt.Provider, pt.Call, pt.Inputs, pt.Args); ok {
				analyzer.lintStep(strings.TrimPrefix(path, "spec."), inputs, false, result)
			}
			return nil
		},
		ProviderValidation: func(path string, pv *resolver.ProviderValidation) error {
			if inputs, ok := resolveStepInputs(pv.Provider, pv.Call, pv.Inputs, pv.Args); ok {
				analyzer.lintStep(strings.TrimPrefix(path, "spec."), inputs, false, result)
			}
			return nil
		},
		Action: func(path, _, _ string, act *action.Action) error {
			if inputs, ok := resolveStepInputs(act.Provider, act.Call, act.Inputs, act.Args); ok {
				analyzer.lintStep(strings.TrimPrefix(path, "spec."), inputs, true, result)
			}
			return nil
		},
	})
}

func effectiveBinaryName(ctx context.Context) string {
	if ctx != nil {
		if s, ok := settings.FromContext(ctx); ok && s != nil && s.BinaryName != "" {
			return settings.SanitizeBinaryName(s.BinaryName)
		}
	}
	if app := paths.AppName(); app != "" {
		return settings.SanitizeBinaryName(app)
	}
	return settings.CliBinaryName
}

func catalogDirFor(ctx context.Context) string {
	return filepath.Join(paths.DataHome(), effectiveBinaryName(ctx), paths.CatalogDirName)
}

func solutionPluginDefaults(sol *solution.Solution) map[string]*spec.ValueRef {
	var defaults map[string]*spec.ValueRef
	for _, p := range sol.Bundle.Plugins {
		if (p.Kind == "" || p.Kind == solution.PluginKindProvider) &&
			p.LocalName() == solutionProviderName && len(p.Defaults) > 0 {
			defaults = p.Defaults
		}
	}
	return defaults
}

func mergeStepDefaultsForLint(
	inputs map[string]*spec.ValueRef,
	defaults map[string]*spec.ValueRef,
	allowDefaults bool,
) map[string]*spec.ValueRef {
	if !allowDefaults || len(defaults) == 0 {
		return inputs
	}
	merged := maps.Clone(defaults)
	maps.Copy(merged, inputs)
	return merged
}

type childSolutionAnalyzer struct {
	ctx       context.Context
	binName   string
	parentDir string
	parentKey string
	lookup    resolver.DescriptorLookup

	rootOpened bool
	root       *os.Root
	rootErr    error

	catOpened bool
	localCat  *catalog.LocalCatalog
	catRoot   *os.Root
	catErr    error

	defaultOriginLoaded bool
	defaultOrigin       string

	cache          map[string]*cachedChildResult
	scannedAtDepth map[string]int
}

type cachedChildResult struct {
	info         *childSolutionInfo
	canonicalKey string
	err          error
}

type childSolutionInfo struct {
	sol              *solution.Solution
	displayName      string
	acceptsAnyParam  bool
	declaredParams   map[string]bool
	sortedParamNames []string
	actionNames      map[string]bool
	actionAliases    map[string]string
	sortedActions    []string
	resolverNames    map[string]bool
	sortedResolvers  []string
}

type requiredChildParam struct {
	primaryName string
	candidates  []string
	description string
}

func newChildSolutionAnalyzer(
	ctx context.Context,
	sol *solution.Solution,
	filePath string,
	registry providerLookup,
) *childSolutionAnalyzer {
	var lookup resolver.DescriptorLookup
	if registry != nil {
		lookup = registry.DescriptorLookup()
	}

	parentPath := resolveLocalParentPath(sol, filePath)
	parentDir := ""
	if parentPath != "" {
		parentDir = filepath.Clean(filepath.Dir(parentPath))
	}

	return &childSolutionAnalyzer{
		ctx:            ctx,
		binName:        effectiveBinaryName(ctx),
		parentDir:      parentDir,
		parentKey:      canonicalParentIdentity(sol, parentPath),
		lookup:         lookup,
		cache:          make(map[string]*cachedChildResult),
		scannedAtDepth: make(map[string]int),
	}
}

func (a *childSolutionAnalyzer) close() {
	if a.root != nil {
		_ = a.root.Close()
		a.root = nil
	}
	if a.catRoot != nil {
		_ = a.catRoot.Close()
		a.catRoot = nil
	}
}

func resolveLocalParentPath(sol *solution.Solution, fallbackPath string) string {
	candidates := make([]string, 0, 2)
	if sol != nil && sol.GetPath() != "" {
		candidates = append(candidates, sol.GetPath())
	}
	if fallbackPath != "" {
		candidates = append(candidates, fallbackPath)
	}

	for _, p := range candidates {
		if !isLocalParentCandidate(p) {
			continue
		}
		if strings.Contains(p, "..") {
			continue
		}
		abs, err := filepath.Abs(p)
		if err != nil {
			continue
		}
		return filepath.Clean(abs)
	}
	return ""
}

func isLocalParentCandidate(p string) bool {
	if p == "" || p == "-" {
		return false
	}
	if strings.HasPrefix(p, "catalog:") || strings.HasPrefix(p, "remote:") || strings.Contains(p, "://") {
		return false
	}
	c, err := source.Classify(p)
	return err == nil && c.Kind == source.KindLocalFile
}

func canonicalParentIdentity(sol *solution.Solution, localParentPath string) string {
	if localParentPath != "" {
		if resolved, err := filepath.EvalSymlinks(localParentPath); err == nil {
			return "file:" + filepath.Clean(resolved)
		}
		return "file:" + localParentPath
	}
	if sol != nil {
		raw := sol.GetPath()
		if ref, ok := strings.CutPrefix(raw, "catalog:local:"); ok && ref != "" {
			if parsed, err := catalog.ParseReference(catalog.ArtifactKindSolution, ref); err == nil {
				return canonicalCatalogIdentity(parsed)
			}
		}
	}
	return ""
}

func canonicalCatalogIdentity(ref catalog.Reference) string {
	ver := ""
	if ref.Version != nil {
		ver = ref.Version.String()
	}
	return fmt.Sprintf("catalog:%s:%s:%s", ref.Remote, ref.Name, ver)
}

func (a *childSolutionAnalyzer) lintStep(
	location string,
	inputs map[string]*spec.ValueRef,
	isAction bool,
	result *Result,
) {
	if len(inputs) == 0 {
		return
	}

	sourceRef, ok := inputs["source"]
	if !ok || !inspect.IsLiteralValueRef(sourceRef) {
		return
	}
	src, ok := sourceRef.Literal.(string)
	if !ok || src == "" {
		return
	}

	visited := make(map[string]bool, 4)
	if a.parentKey != "" {
		visited[a.parentKey] = true
	}

	childInfo, err := a.resolveChildOffline(src, a.parentDir, visited, 0)
	if err != nil {
		if errors.Is(err, errChildCycle) {
			return
		}
		result.addFinding(
			SeverityInfo,
			"provider",
			location+".inputs.source",
			fmt.Sprintf("child solution %q could not be resolved offline (%v); skipping child input and target checks", src, err),
			a.unresolvedSourceSuggestion(src),
			ruleSolutionSourceUnresolved,
		)
		return
	}

	mismatchSeverity := SeverityError
	if propagateErrorsIsLiteralFalse(inputs["propagateErrors"]) {
		mismatchSeverity = SeverityWarning
	}

	a.lintTargetList(location, src, "actions", "action", "workflow actions", "spec.workflow.actions", "action name or alias", inputs["actions"], childInfo.sortedActions, childInfo.hasActionTarget, mismatchSeverity, result)
	a.lintTargetList(location, src, "resolvers", "resolver", "resolvers", "spec.resolvers", "resolver name", inputs["resolvers"], childInfo.sortedResolvers, childInfo.hasResolver, SeverityError, result)
	a.lintChildInputs(location, src, inputs, isAction, childInfo, mismatchSeverity, result)
}

func (a *childSolutionAnalyzer) unresolvedSourceSuggestion(src string) string {
	c, err := source.Classify(src)
	if err != nil {
		return "Fix the child solution reference syntax (use a relative file path within the solution directory or a valid 'name@version' catalog reference)"
	}
	switch c.Kind {
	case source.KindURL:
		return fmt.Sprintf("URL child solutions are not fetched during offline lint; vendor or build the child solution into the local catalog ('%s build solution') or reference a local file", a.binName)
	case source.KindLocalFile:
		return "Verify the child solution file exists within the parent solution directory tree and contains valid Solution YAML"
	case source.KindBareName, source.KindCatalogQualified, source.KindRemoteRef:
		return fmt.Sprintf("Build or pull %q into the local catalog ('%s build solution' or '%s catalog pull') so offline lint can validate its contract", src, a.binName, a.binName)
	case source.KindUnknown, source.KindAutoDiscover, source.KindStdin:
	}
	return "Provide a valid local file path or local catalog reference for 'inputs.source'"
}

func propagateErrorsIsLiteralFalse(vr *spec.ValueRef) bool {
	if !inspect.IsLiteralValueRef(vr) {
		return false
	}
	b, ok := vr.Literal.(bool)
	return ok && !b
}

func (a *childSolutionAnalyzer) resolveChildOffline(
	src string,
	baseDir string,
	visited map[string]bool,
	depth int,
) (*childSolutionInfo, error) {
	if depth > maxChildCycleScanDepth {
		return nil, errChildCycle
	}

	c, err := source.Classify(src)
	if err != nil {
		return nil, err
	}

	switch c.Kind {
	case source.KindLocalFile:
		return a.loadLocalChild(c, baseDir, visited, depth)
	case source.KindBareName, source.KindCatalogQualified, source.KindRemoteRef:
		return a.loadCatalogChild(c, visited, depth)
	case source.KindURL:
		return nil, errors.New("network URL sources are skipped in offline mode")
	case source.KindStdin:
		return nil, errors.New("stdin ('-') is not a valid child solution source")
	case source.KindUnknown, source.KindAutoDiscover:
		return nil, errors.New("empty or unsupported child solution source")
	}
	return nil, fmt.Errorf("unsupported source kind %s", c.Kind)
}

func (a *childSolutionAnalyzer) ensureRoot() (*os.Root, error) {
	if a.rootOpened {
		return a.root, a.rootErr
	}
	a.rootOpened = true
	if a.parentDir == "" {
		a.rootErr = errors.New("parent solution has no local directory")
		return nil, a.rootErr
	}
	a.root, a.rootErr = os.OpenRoot(a.parentDir)
	return a.root, a.rootErr
}

func (a *childSolutionAnalyzer) containedReadFile() (fs.ReadFileFunc, error) {
	root, err := a.ensureRoot()
	if err != nil {
		return nil, err
	}
	parentDir := a.parentDir
	return func(targetPath string) ([]byte, error) {
		cleanTarget := filepath.Clean(targetPath)
		rel, relErr := filepath.Rel(parentDir, cleanTarget)
		if relErr != nil || strings.Contains(rel, "..") || !filepath.IsLocal(rel) {
			return nil, fmt.Errorf("path %q escapes parent solution directory", targetPath)
		}
		fi, statErr := root.Stat(rel)
		if statErr != nil {
			return nil, statErr
		}
		if !fi.Mode().IsRegular() {
			return nil, fmt.Errorf("path %q is not a regular file", targetPath)
		}
		if fi.Size() > bundler.DefaultMaxBundleSize {
			return nil, bundler.ErrBundleTooLarge
		}
		return root.ReadFile(rel)
	}, nil
}

func (a *childSolutionAnalyzer) loadLocalChild(
	c source.Classification,
	baseDir string,
	visited map[string]bool,
	depth int,
) (*childSolutionInfo, error) {
	if a.parentDir == "" || baseDir == "" {
		return nil, errors.New("parent solution has no local filesystem directory")
	}
	if strings.HasPrefix(c.Ref, "~") {
		return nil, fmt.Errorf("home-relative path %q is outside parent solution directory", c.Ref)
	}

	var candidate string
	if filepath.IsAbs(c.Ref) || scafpath.HasWindowsDrivePrefix(c.Ref) || strings.HasPrefix(c.Ref, "/") || strings.HasPrefix(c.Ref, "\\") {
		candidate = filepath.Clean(c.Ref)
	} else {
		candidate = filepath.Join(baseDir, filepath.FromSlash(c.Ref))
		candidate = filepath.Clean(candidate)
	}

	relToRoot, relErr := filepath.Rel(a.parentDir, candidate)
	if relErr != nil || strings.Contains(relToRoot, "..") || !filepath.IsLocal(relToRoot) {
		return nil, fmt.Errorf("path %q escapes parent solution directory", c.Ref)
	}

	// Enforce kernel-level os.Root containment and regular-file bounds BEFORE
	// touching host paths via EvalSymlinks so escaping symlinks, directories,
	// FIFOs, and oversized files are rejected inside the root handle.
	root, rootErr := a.ensureRoot()
	if rootErr != nil {
		return nil, rootErr
	}
	fi, statErr := root.Stat(relToRoot)
	if statErr != nil {
		return nil, statErr
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("path %q is not a regular file", c.Ref)
	}
	if fi.Size() > bundler.DefaultMaxBundleSize {
		return nil, bundler.ErrBundleTooLarge
	}

	canonicalKey := "file:" + candidate
	if resolved, evalErr := filepath.EvalSymlinks(candidate); evalErr == nil {
		canonicalKey = "file:" + filepath.Clean(resolved)
	}
	if visited[canonicalKey] {
		return nil, errChildCycle
	}

	if cached, ok := a.cache[canonicalKey]; ok {
		if cached.err != nil {
			return nil, cached.err
		}
		a.walkDescendantCycles(cached.info.sol, filepath.Dir(candidate), visited, canonicalKey, depth+1)
		return cached.info, nil
	}

	readFn, err := a.containedReadFile()
	if err != nil {
		a.cache[canonicalKey] = &cachedChildResult{err: err}
		return nil, err
	}

	loader := load.NewFileLoader(load.WithLenient(), load.WithParseOnly(), load.WithReadFile(readFn))
	loadCtx := provider.WithWorkingDirectory(a.ctx, baseDir)
	ms, loadErr := loader.Load(loadCtx, c)
	if loadErr != nil {
		a.cache[canonicalKey] = &cachedChildResult{err: loadErr}
		return nil, loadErr
	}

	if len(ms.Solution.Compose) > 0 {
		if compErr := composeFromRoot(ms.Solution, root, relToRoot); compErr != nil {
			a.cache[canonicalKey] = &cachedChildResult{err: compErr}
			return nil, compErr
		}
	}

	info := buildChildSolutionInfo(a.ctx, ms.Solution, a.binName)
	a.cache[canonicalKey] = &cachedChildResult{info: info, canonicalKey: canonicalKey}
	a.walkDescendantCycles(ms.Solution, filepath.Dir(candidate), visited, canonicalKey, depth+1)
	return info, nil
}

// composeFromRoot merges childSol.Compose fragments strictly through root so
// glob discovery, symlink checks, and reads stay inside the parent directory
// without invoking host FilepathGlob or EvalSymlinks.
func composeFromRoot(childSol *solution.Solution, root *os.Root, childRelToRoot string) error {
	if len(childSol.Compose) == 0 {
		return nil
	}

	childRelDir := filepath.ToSlash(filepath.Clean(filepath.Dir(childRelToRoot)))
	if childRelDir == "" {
		childRelDir = "."
	}

	hasGlob := false
	for _, relPath := range childSol.Compose {
		if strings.ContainsAny(relPath, "*?[") {
			hasGlob = true
			break
		}
	}

	var regularRelFiles []string
	if hasGlob {
		_ = iofs.WalkDir(root.FS(), childRelDir, func(p string, d iofs.DirEntry, walkErr error) error {
			if walkErr == nil && p != childRelDir && d.Type()&iofs.ModeSymlink == 0 && !d.IsDir() {
				if st, statErr := root.Stat(filepath.FromSlash(p)); statErr == nil && st.Mode().IsRegular() {
					rel := p
					ok := true
					if childRelDir != "." {
						rel, ok = strings.CutPrefix(p, childRelDir+"/")
					}
					if ok && rel != "" {
						regularRelFiles = append(regularRelFiles, rel)
					}
				}
			}
			return nil
		})
		sort.Strings(regularRelFiles)
	}

	visitedCompose := map[string]bool{
		filepath.Clean(childRelToRoot): true,
	}
	remaining := int64(bundler.DefaultMaxBundleSize)

	for _, relPath := range childSol.Compose {
		matches, matchErr := matchTarComposePattern(relPath, regularRelFiles)
		if matchErr != nil {
			return matchErr
		}
		for _, entryRel := range matches {
			rootRel := filepath.Clean(filepath.Join(filepath.FromSlash(childRelDir), filepath.FromSlash(entryRel)))
			if strings.Contains(rootRel, "..") || !filepath.IsLocal(rootRel) {
				return fmt.Errorf("compose path %q escapes parent solution directory", relPath)
			}
			if visitedCompose[rootRel] {
				return fmt.Errorf("circular or duplicate compose reference %q", relPath)
			}
			visitedCompose[rootRel] = true

			st, statErr := root.Stat(rootRel)
			if statErr != nil {
				return fmt.Errorf("failed to read composed file %q: %w", relPath, statErr)
			}
			if !st.Mode().IsRegular() {
				return fmt.Errorf("composed path %q is not a regular file", relPath)
			}
			if st.Size() < 0 || st.Size() > remaining {
				return bundler.ErrBundleTooLarge
			}
			data, readErr := root.ReadFile(rootRel)
			if readErr != nil {
				return fmt.Errorf("failed to read composed file %q: %w", relPath, readErr)
			}
			if int64(len(data)) > remaining {
				return bundler.ErrBundleTooLarge
			}
			remaining -= int64(len(data))

			var part inMemoryComposePart
			if unmarshalErr := yaml.Unmarshal(data, &part); unmarshalErr != nil {
				return fmt.Errorf("failed to parse composed file %q: %w", relPath, unmarshalErr)
			}
			if mergeErr := mergeInMemoryComposePart(childSol, &part, relPath); mergeErr != nil {
				return mergeErr
			}
		}
	}

	childSol.Compose = nil
	return nil
}

func hasBoundedOCILayout(root *os.Root) bool {
	layoutInfo, err := root.Stat(ocispec.ImageLayoutFile)
	if err != nil || !layoutInfo.Mode().IsRegular() || layoutInfo.Size() < 0 || layoutInfo.Size() > maxCatalogMetadataBytes {
		return false
	}
	indexInfo, err := root.Stat(ocispec.ImageIndexFile)
	if err != nil || !indexInfo.Mode().IsRegular() || indexInfo.Size() < 0 || indexInfo.Size() > maxCatalogMetadataBytes {
		return false
	}
	blobsInfo, err := root.Stat("blobs")
	if err != nil || !blobsInfo.IsDir() {
		return false
	}
	idxFile, err := root.Open(ocispec.ImageIndexFile)
	if err != nil {
		return false
	}
	defer func() { _ = idxFile.Close() }()
	idxData, err := io.ReadAll(io.LimitReader(idxFile, maxCatalogMetadataBytes+1))
	if err != nil || int64(len(idxData)) > maxCatalogMetadataBytes {
		return false
	}
	var idx ocispec.Index
	if err := json.Unmarshal(idxData, &idx); err != nil {
		return false
	}
	for _, desc := range idx.Manifests {
		if desc.Size < 0 || desc.Size > maxCatalogMetadataBytes {
			return false
		}
		dgst, dgstErr := digest.Parse(string(desc.Digest))
		if dgstErr != nil {
			return false
		}
		relPath := filepath.Join("blobs", string(dgst.Algorithm()), dgst.Encoded())
		if strings.Contains(relPath, "..") || !filepath.IsLocal(relPath) {
			return false
		}
		blobInfo, statErr := root.Stat(relPath)
		if statErr != nil || !blobInfo.Mode().IsRegular() || blobInfo.Size() < 0 || blobInfo.Size() > maxCatalogMetadataBytes {
			return false
		}
	}
	return true
}

func (a *childSolutionAnalyzer) ensureLocalCatalog() (*catalog.LocalCatalog, error) {
	if a.catOpened {
		return a.localCat, a.catErr
	}
	a.catOpened = true

	catDir := catalogDirFor(a.ctx)
	if fi, err := os.Stat(catDir); err != nil || !fi.IsDir() { //nolint:gosec // G703: XDG_DATA_HOME catalog directory comes from standard application paths
		a.catErr = errors.New("local catalog is not initialized")
		return nil, a.catErr
	}

	root, rootErr := os.OpenRoot(catDir)
	if rootErr != nil {
		a.catErr = rootErr
		return nil, a.catErr
	}
	if !hasBoundedOCILayout(root) {
		_ = root.Close()
		a.catErr = errors.New("local catalog is not initialized or exceeds metadata size limit")
		return nil, a.catErr
	}
	localCat, catErr := catalog.NewLocalCatalogAt(catDir, logr.Discard())
	if catErr != nil {
		_ = root.Close()
		a.catErr = catErr
		return nil, a.catErr
	}
	a.catRoot = root
	a.localCat = localCat
	return a.localCat, nil
}

func (a *childSolutionAnalyzer) loadCatalogChild(
	c source.Classification,
	visited map[string]bool,
	depth int,
) (*childSolutionInfo, error) {
	ref, err := parseOfflineCatalogReference(c)
	if err != nil {
		return nil, err
	}

	cacheLookupKey := fmt.Sprintf("catreq:%d:%s:%s:%s", c.Kind, c.Catalog, c.Ref, c.Version)
	if cached, ok := a.cache[cacheLookupKey]; ok {
		if cached.err != nil {
			return nil, cached.err
		}
		idKey := cached.canonicalKey
		if idKey == "" {
			idKey = canonicalCatalogIdentity(ref)
		}
		if visited[idKey] {
			return nil, errChildCycle
		}
		a.walkDescendantCycles(cached.info.sol, "", visited, idKey, depth+1)
		return cached.info, nil
	}

	localCat, err := a.ensureLocalCatalog()
	if err != nil {
		a.cache[cacheLookupKey] = &cachedChildResult{err: err}
		return nil, err
	}

	servedInfo, resolveErr := a.resolveFromLocalCatalogOnly(localCat, c.Kind, ref)
	if resolveErr != nil {
		a.cache[cacheLookupKey] = &cachedChildResult{err: resolveErr}
		return nil, resolveErr
	}

	servedKey := canonicalCatalogIdentity(servedInfo.Reference)
	if visited[servedKey] {
		return nil, errChildCycle
	}

	childSol, loadErr := loadBoundedCatalogSolution(a.catRoot, servedInfo, c.Ref)
	if loadErr != nil {
		a.cache[cacheLookupKey] = &cachedChildResult{err: loadErr}
		return nil, loadErr
	}

	info := buildChildSolutionInfo(a.ctx, childSol, a.binName)
	a.cache[cacheLookupKey] = &cachedChildResult{info: info, canonicalKey: servedKey}
	a.walkDescendantCycles(childSol, "", visited, servedKey, depth+1)
	return info, nil
}

func parseOfflineCatalogReference(c source.Classification) (catalog.Reference, error) {
	switch c.Kind {
	case source.KindBareName:
		return catalog.ParseReference(catalog.ArtifactKindSolution, c.Ref)
	case source.KindCatalogQualified:
		if !strings.EqualFold(c.Catalog, catalog.LocalCatalogName) {
			return catalog.Reference{}, fmt.Errorf("remote catalog %q cannot be queried in offline mode", c.Catalog)
		}
		ref, err := catalog.ParseReference(catalog.ArtifactKindSolution, c.Ref)
		if err != nil {
			return catalog.Reference{}, err
		}
		ref.Built = true
		return ref, nil
	case source.KindRemoteRef:
		rr, err := catalog.ParseRemoteReference(c.Ref)
		if err != nil {
			return catalog.Reference{}, err
		}
		if rr.Kind != "" && rr.Kind != catalog.ArtifactKindSolution {
			return catalog.Reference{}, fmt.Errorf("reference %q is a %s, not a solution", c.Ref, rr.Kind)
		}
		ref, err := rr.ToReference()
		if err != nil {
			return catalog.Reference{}, err
		}
		ref.Kind = catalog.ArtifactKindSolution
		if !catalog.IsValidName(ref.Name) {
			return catalog.Reference{}, fmt.Errorf("invalid solution name %q", ref.Name)
		}
		return ref, nil
	case source.KindUnknown, source.KindAutoDiscover, source.KindStdin, source.KindURL, source.KindLocalFile:
	}
	return catalog.Reference{}, fmt.Errorf("unsupported catalog source kind %s", c.Kind)
}

func (a *childSolutionAnalyzer) defaultCatalogOrigin() string {
	if a.defaultOriginLoaded {
		return a.defaultOrigin
	}
	a.defaultOriginLoaded = true

	var (
		cfg *config.Config
		idx *catalogindex.Index
	)
	if a.ctx != nil {
		cfg = config.FromContext(a.ctx)
		if cfg != nil {
			idx = catalogindex.FromContext(a.ctx)
		}
	}
	if cfg == nil {
		// Fall back to read-only XDG config loading so context-free lint.Solution
		// callers (CLI and MCP) honor the user's configured default catalog.
		cfgPath := filepath.Join(paths.ConfigHome(), a.binName, config.DefaultConfigFileName+"."+config.DefaultConfigFileType)
		if loaded, err := config.NewManager(cfgPath, config.WithEnvPrefix(a.binName)).Load(); err == nil && loaded != nil {
			cfg = loaded
			idx = catalogindex.FromConfig(cfg)
		}
	}
	if cfg == nil {
		return ""
	}
	alias := cfg.Settings.DefaultCatalog
	if alias == "" || alias == config.CatalogNameLocal {
		return ""
	}
	if defCat, ok := cfg.GetCatalog(alias); ok && !defCat.ServesArtifactKind(config.CatalogArtifactKindSolution) {
		return ""
	}
	if idx == nil {
		idx = catalogindex.FromConfig(cfg)
	}
	if idx == nil {
		return ""
	}
	id, _ := idx.RegistryForAlias(alias)
	a.defaultOrigin = id
	return a.defaultOrigin
}

func (a *childSolutionAnalyzer) resolveFromLocalCatalogOnly(
	localCat *catalog.LocalCatalog,
	kind source.Kind,
	ref catalog.Reference,
) (catalog.ArtifactInfo, error) {
	if kind == source.KindBareName {
		// Match runtime SolutionFetcher.fetchBare precedence: prefer a locally
		// built artifact first, then consult only the configured default remote's
		// cached artifact (never an unrelated cached remote).
		builtRef := ref
		builtRef.Built = true
		builtRef.Remote = ""
		info, err := localCat.Resolve(a.ctx, builtRef)
		if err == nil {
			return info, nil
		}
		if !catalog.IsNotFound(err) {
			return catalog.ArtifactInfo{}, err
		}

		defaultOrigin := a.defaultCatalogOrigin()
		if defaultOrigin == "" {
			return catalog.ArtifactInfo{}, fmt.Errorf("solution %s is not built locally and no default catalog is configured: %w", ref, err)
		}
		remoteRef := ref
		remoteRef.Built = false
		remoteRef.Remote = defaultOrigin
		return localCat.Resolve(a.ctx, remoteRef)
	}
	return localCat.Resolve(a.ctx, ref)
}

type inMemoryComposePart struct {
	Spec struct {
		Resolvers map[string]*resolver.Resolver `yaml:"resolvers"`
		Workflow  *action.Workflow              `yaml:"workflow"`
	} `yaml:"spec"`
}

type dedupBundleManifest struct {
	Files []dedupBundleFile `json:"files"`
}

type dedupBundleFile struct {
	Path  string `json:"path"`
	Size  int64  `json:"size"`
	Layer int    `json:"layer"`
}

// loadBoundedCatalogSolution reads a resolved local catalog artifact through
// catRoot with strict pre-allocation size checks and fetches bundle layers
// lazily only when childSol.Compose is non-empty.
func loadBoundedCatalogSolution(
	catRoot *os.Root,
	info catalog.ArtifactInfo,
	displayRef string,
) (*solution.Solution, error) {
	if catRoot == nil {
		return nil, errors.New("local catalog root is not available")
	}

	metaBudget := maxCatalogMetadataBytes
	manifestData, err := readBoundedDigestBlob(catRoot, info.Digest, 0, &metaBudget)
	if err != nil {
		return nil, fmt.Errorf("reading catalog manifest: %w", err)
	}

	var ociManifest ocispec.Manifest
	if unmarshalErr := json.Unmarshal(manifestData, &ociManifest); unmarshalErr != nil {
		return nil, fmt.Errorf("parsing catalog manifest: %w", unmarshalErr)
	}
	if len(ociManifest.Layers) == 0 {
		return nil, errors.New("catalog manifest has no content layers")
	}

	remaining := int64(bundler.DefaultMaxBundleSize)
	content, err := readBoundedDescriptorBlob(catRoot, ociManifest.Layers[0], &remaining)
	if err != nil {
		return nil, fmt.Errorf("reading catalog solution content: %w", err)
	}

	childSol := &solution.Solution{}
	childSol.SetPath("catalog:local:" + displayRef)
	if parseErr := childSol.LoadFromBytesLenient(content); parseErr != nil {
		return nil, parseErr
	}

	if len(childSol.Compose) == 0 {
		return childSol, nil
	}

	if bundleDesc, ok := findManifestLayer(ociManifest, catalog.MediaTypeSolutionBundle); ok {
		bundleData, readErr := readBoundedDescriptorBlob(catRoot, bundleDesc, &remaining)
		if readErr != nil {
			return nil, fmt.Errorf("reading catalog bundle archive: %w", readErr)
		}
		if compErr := composeFromBundleTarWithBudget(childSol, bundleData, &remaining); compErr != nil {
			return nil, compErr
		}
		return childSol, nil
	}

	if dedupDesc, ok := findManifestLayer(ociManifest, catalog.MediaTypeSolutionBundleManifest); ok {
		dedupMetaBudget := maxCatalogMetadataBytes
		if remaining < dedupMetaBudget {
			dedupMetaBudget = remaining
		}
		dedupJSON, readErr := readBoundedDescriptorBlob(catRoot, dedupDesc, &dedupMetaBudget)
		if readErr != nil {
			return nil, fmt.Errorf("reading deduplicated bundle manifest: %w", readErr)
		}
		var dedupManifest dedupBundleManifest
		if unmarshalErr := json.Unmarshal(dedupJSON, &dedupManifest); unmarshalErr != nil {
			return nil, fmt.Errorf("parsing deduplicated bundle manifest: %w", unmarshalErr)
		}
		if compErr := composeFromDedupLayers(childSol, catRoot, ociManifest, &dedupManifest, &remaining); compErr != nil {
			return nil, compErr
		}
		return childSol, nil
	}

	return nil, errors.New("child solution declares compose files without a bundle archive")
}

func findManifestLayer(m ocispec.Manifest, mediaType string) (ocispec.Descriptor, bool) {
	for _, layer := range m.Layers {
		if layer.MediaType == mediaType {
			return layer, true
		}
	}
	return ocispec.Descriptor{}, false
}

func readBoundedDescriptorBlob(catRoot *os.Root, desc ocispec.Descriptor, budget *int64) ([]byte, error) {
	if desc.Size < 0 {
		return nil, bundler.ErrBundleTooLarge
	}
	return readBoundedDigestBlob(catRoot, desc.Digest.String(), desc.Size, budget)
}

func readBoundedDigestBlob(catRoot *os.Root, rawDigest string, declaredSize int64, budget *int64) ([]byte, error) {
	dgst, err := digest.Parse(rawDigest)
	if err != nil {
		return nil, fmt.Errorf("invalid catalog blob digest %q: %w", rawDigest, err)
	}
	if declaredSize < 0 || (declaredSize > 0 && declaredSize > *budget) {
		return nil, bundler.ErrBundleTooLarge
	}

	relPath := filepath.Join("blobs", string(dgst.Algorithm()), dgst.Encoded())
	if strings.Contains(relPath, "..") || !filepath.IsLocal(relPath) {
		return nil, fmt.Errorf("unsafe catalog blob path %q", relPath)
	}

	st, statErr := catRoot.Stat(relPath)
	if statErr != nil {
		return nil, statErr
	}
	if !st.Mode().IsRegular() {
		return nil, fmt.Errorf("catalog blob %s is not a regular file", dgst)
	}
	if st.Size() < 0 || st.Size() > *budget {
		return nil, bundler.ErrBundleTooLarge
	}
	if declaredSize > 0 && st.Size() != declaredSize {
		return nil, fmt.Errorf("catalog blob %s size mismatch: declared %d, actual %d", dgst, declaredSize, st.Size())
	}

	f, openErr := catRoot.Open(relPath)
	if openErr != nil {
		return nil, openErr
	}
	defer func() { _ = f.Close() }()

	data, readErr := io.ReadAll(io.LimitReader(f, *budget+1))
	if readErr != nil {
		return nil, readErr
	}
	if int64(len(data)) > *budget {
		return nil, bundler.ErrBundleTooLarge
	}
	if digest.FromBytes(data) != dgst {
		return nil, fmt.Errorf("catalog blob %s digest mismatch", dgst)
	}
	*budget -= int64(len(data))
	return data, nil
}

func composeFromDedupLayers(
	childSol *solution.Solution,
	catRoot *os.Root,
	ociManifest ocispec.Manifest,
	dedupManifest *dedupBundleManifest,
	remaining *int64,
) error {
	filesByPath := make(map[string]dedupBundleFile, len(dedupManifest.Files))
	fileNames := make([]string, 0, len(dedupManifest.Files))
	for _, f := range dedupManifest.Files {
		rawPath := strings.TrimPrefix(filepath.ToSlash(f.Path), "./")
		if rawPath == "" || strings.Contains(rawPath, "..") || !filepath.IsLocal(filepath.FromSlash(rawPath)) {
			return fmt.Errorf("unsafe deduplicated bundle entry path %q", f.Path)
		}
		cleanPath := filepath.ToSlash(filepath.Clean(filepath.FromSlash(rawPath)))
		if _, exists := filesByPath[cleanPath]; !exists {
			fileNames = append(fileNames, cleanPath)
		}
		filesByPath[cleanPath] = f
	}
	sort.Strings(fileNames)

	rawLayerCache := make(map[int][]byte)
	tarLayerCache := make(map[int]map[string][]byte)
	visitedCompose := make(map[string]bool)

	for _, relPath := range childSol.Compose {
		matches, matchErr := matchTarComposePattern(relPath, fileNames)
		if matchErr != nil {
			return matchErr
		}
		for _, entryName := range matches {
			if visitedCompose[entryName] {
				return fmt.Errorf("circular or duplicate compose reference %q", relPath)
			}
			visitedCompose[entryName] = true

			fileMeta, ok := filesByPath[entryName]
			if !ok {
				return fmt.Errorf("composed file %q not found in bundle archive", relPath)
			}
			if fileMeta.Size < 0 || fileMeta.Size > *remaining {
				return bundler.ErrBundleTooLarge
			}
			if fileMeta.Layer < 0 || fileMeta.Layer >= len(ociManifest.Layers) {
				return fmt.Errorf("layer index %d out of range for %q", fileMeta.Layer, entryName)
			}

			layerDesc := ociManifest.Layers[fileMeta.Layer]
			layerBytes, cached := rawLayerCache[fileMeta.Layer]
			if !cached {
				var readErr error
				layerBytes, readErr = readBoundedDescriptorBlob(catRoot, layerDesc, remaining)
				if readErr != nil {
					return fmt.Errorf("reading bundle layer %d for %q: %w", fileMeta.Layer, entryName, readErr)
				}
				rawLayerCache[fileMeta.Layer] = layerBytes
			}

			var data []byte
			if layerDesc.MediaType == catalog.MediaTypeSolutionBundle || layerDesc.MediaType == catalog.MediaTypeSolutionBundleSmallTar {
				tarEntries, tarCached := tarLayerCache[fileMeta.Layer]
				if !tarCached {
					var tarErr error
					tarEntries, tarErr = extractRegularTarEntriesWithBudget(layerBytes, remaining)
					if tarErr != nil {
						return tarErr
					}
					tarLayerCache[fileMeta.Layer] = tarEntries
				}
				var found bool
				data, found = tarEntries[entryName]
				if !found {
					return fmt.Errorf("composed file %q missing from tar layer %d", entryName, fileMeta.Layer)
				}
			} else {
				data = layerBytes
			}

			var part inMemoryComposePart
			if unmarshalErr := yaml.Unmarshal(data, &part); unmarshalErr != nil {
				return fmt.Errorf("failed to parse composed file %q: %w", entryName, unmarshalErr)
			}
			if mergeErr := mergeInMemoryComposePart(childSol, &part, entryName); mergeErr != nil {
				return mergeErr
			}
		}
	}

	childSol.Compose = nil
	return nil
}

// composeFromBundleTarWithBudget merges childSol.Compose partial YAML files
// strictly in memory from bundleData under a shared byte budget without
// touching the host filesystem or process CWD.
func composeFromBundleTarWithBudget(childSol *solution.Solution, bundleData []byte, remaining *int64) error {
	if len(childSol.Compose) == 0 {
		return nil
	}
	if len(bundleData) == 0 {
		return errors.New("child solution declares compose files without a bundle archive")
	}

	entries, err := extractRegularTarEntriesWithBudget(bundleData, remaining)
	if err != nil {
		return err
	}

	entryNames := make([]string, 0, len(entries))
	for name := range entries {
		entryNames = append(entryNames, name)
	}
	sort.Strings(entryNames)

	visitedCompose := make(map[string]bool)
	for _, relPath := range childSol.Compose {
		matches, matchErr := matchTarComposePattern(relPath, entryNames)
		if matchErr != nil {
			return matchErr
		}
		for _, entryName := range matches {
			if visitedCompose[entryName] {
				return fmt.Errorf("circular or duplicate compose reference %q", relPath)
			}
			visitedCompose[entryName] = true

			data, ok := entries[entryName]
			if !ok {
				return fmt.Errorf("composed file %q not found in bundle archive", relPath)
			}

			var part inMemoryComposePart
			if unmarshalErr := yaml.Unmarshal(data, &part); unmarshalErr != nil {
				return fmt.Errorf("failed to parse composed file %q: %w", entryName, unmarshalErr)
			}

			if mergeErr := mergeInMemoryComposePart(childSol, &part, entryName); mergeErr != nil {
				return mergeErr
			}
		}
	}

	childSol.Compose = nil
	return nil
}

func extractRegularTarEntriesWithBudget(bundleData []byte, remaining *int64) (map[string][]byte, error) {
	entries := make(map[string][]byte)
	tr := tar.NewReader(bytes.NewReader(bundleData))

	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return entries, nil
		}
		if err != nil {
			return nil, err
		}

		rawName := strings.TrimPrefix(filepath.ToSlash(hdr.Name), "./")
		rawName = strings.TrimSuffix(rawName, "/")
		if rawName == "" || rawName == "." {
			continue
		}
		if strings.Contains(rawName, "..") || !filepath.IsLocal(filepath.FromSlash(rawName)) {
			return nil, fmt.Errorf("unsafe bundle entry path %q", hdr.Name)
		}
		if hdr.Typeflag != tar.TypeReg {
			continue
		}
		if hdr.Size < 0 || hdr.Size > *remaining {
			return nil, bundler.ErrBundleTooLarge
		}

		limited := io.LimitReader(tr, *remaining+1)
		data, readErr := io.ReadAll(limited)
		if readErr != nil {
			return nil, readErr
		}
		if int64(len(data)) > *remaining {
			return nil, bundler.ErrBundleTooLarge
		}
		*remaining -= int64(len(data))

		cleanName := filepath.ToSlash(filepath.Clean(filepath.FromSlash(rawName)))
		entries[cleanName] = data
	}
}

func matchTarComposePattern(relPath string, sortedEntryNames []string) ([]string, error) {
	if relPath == "" || strings.Contains(relPath, "..") ||
		filepath.IsAbs(relPath) || scafpath.HasWindowsDrivePrefix(relPath) ||
		strings.HasPrefix(relPath, "/") || strings.HasPrefix(relPath, "\\") {
		return nil, fmt.Errorf("invalid compose path %q", relPath)
	}

	pat := strings.TrimPrefix(filepath.ToSlash(relPath), "./")
	if strings.ContainsAny(pat, "*?[") {
		var matches []string
		for _, entryName := range sortedEntryNames {
			matched, err := doublestar.Match(pat, entryName)
			if err != nil {
				return nil, fmt.Errorf("invalid compose glob %q: %w", relPath, err)
			}
			if matched {
				matches = append(matches, entryName)
			}
		}
		if len(matches) == 0 {
			return []string{pat}, nil
		}
		return matches, nil
	}

	if !filepath.IsLocal(filepath.FromSlash(pat)) {
		return nil, fmt.Errorf("unsafe compose path %q", relPath)
	}
	cleanPat := filepath.ToSlash(filepath.Clean(filepath.FromSlash(pat)))
	return []string{cleanPat}, nil
}

func mergeInMemoryComposePart(dst *solution.Solution, part *inMemoryComposePart, sourceFile string) error {
	if len(part.Spec.Resolvers) > 0 {
		if dst.Spec.Resolvers == nil {
			dst.Spec.Resolvers = make(map[string]*resolver.Resolver, len(part.Spec.Resolvers))
		}
		for name, r := range part.Spec.Resolvers {
			if _, exists := dst.Spec.Resolvers[name]; exists {
				return fmt.Errorf("duplicate resolver %q in composed file %s", name, sourceFile)
			}
			dst.Spec.Resolvers[name] = r
		}
	}

	if part.Spec.Workflow != nil {
		if dst.Spec.Workflow == nil {
			dst.Spec.Workflow = &action.Workflow{}
		}
		if part.Spec.Workflow.DefaultOutputDir != nil {
			if dst.Spec.Workflow.DefaultOutputDir != nil {
				return fmt.Errorf("duplicate workflow.defaultOutputDir in composed file %s", sourceFile)
			}
			dst.Spec.Workflow.DefaultOutputDir = part.Spec.Workflow.DefaultOutputDir
		}
		if len(part.Spec.Workflow.Env) > 0 {
			if dst.Spec.Workflow.Env == nil {
				dst.Spec.Workflow.Env = make(map[string]*spec.ValueRef, len(part.Spec.Workflow.Env))
			}
			for key, val := range part.Spec.Workflow.Env {
				if _, exists := dst.Spec.Workflow.Env[key]; exists {
					return fmt.Errorf("duplicate workflow.env key %q in composed file %s", key, sourceFile)
				}
				dst.Spec.Workflow.Env[key] = val
			}
		}
		if len(part.Spec.Workflow.Actions) > 0 {
			if dst.Spec.Workflow.Actions == nil {
				dst.Spec.Workflow.Actions = make(map[string]*action.Action, len(part.Spec.Workflow.Actions))
			}
			for name, a := range part.Spec.Workflow.Actions {
				if _, exists := dst.Spec.Workflow.Actions[name]; exists {
					return fmt.Errorf("duplicate action %q in composed file %s", name, sourceFile)
				}
				dst.Spec.Workflow.Actions[name] = a
			}
		}
		if len(part.Spec.Workflow.Finally) > 0 {
			if dst.Spec.Workflow.Finally == nil {
				dst.Spec.Workflow.Finally = make(map[string]*action.Action, len(part.Spec.Workflow.Finally))
			}
			for name, a := range part.Spec.Workflow.Finally {
				if _, exists := dst.Spec.Workflow.Finally[name]; exists {
					return fmt.Errorf("duplicate finally action %q in composed file %s", name, sourceFile)
				}
				dst.Spec.Workflow.Finally[name] = a
			}
		}
		if len(part.Spec.Workflow.Outputs) > 0 {
			if dst.Spec.Workflow.Outputs == nil {
				dst.Spec.Workflow.Outputs = make(map[string]*action.WorkflowOutput, len(part.Spec.Workflow.Outputs))
			}
			for name, out := range part.Spec.Workflow.Outputs {
				if _, exists := dst.Spec.Workflow.Outputs[name]; exists {
					return fmt.Errorf("duplicate workflow output %q in composed file %s", name, sourceFile)
				}
				dst.Spec.Workflow.Outputs[name] = out
			}
		}
	}
	return nil
}

// walkDescendantCycles traverses static child solution references in childSol
// using a scoped visited set and per-node depth memoization so cyclic or
// diamond child graphs terminate in linear time without emitting child-internal
// lint findings on the parent.
func (a *childSolutionAnalyzer) walkDescendantCycles(
	childSol *solution.Solution,
	childDir string,
	visited map[string]bool,
	currentKey string,
	depth int,
) {
	if childSol == nil || depth > maxChildCycleScanDepth || visited[currentKey] {
		return
	}
	if prevDepth, ok := a.scannedAtDepth[currentKey]; ok && prevDepth <= depth {
		return
	}
	a.scannedAtDepth[currentKey] = depth

	nextVisited := make(map[string]bool, len(visited)+1)
	for k, v := range visited {
		nextVisited[k] = v
	}
	nextVisited[currentKey] = true

	checkStep := func(prov, callName string, inputs, args map[string]*spec.ValueRef) {
		var effInputs map[string]*spec.ValueRef
		switch {
		case prov == solutionProviderName:
			effInputs = inputs
		case prov == "" && callName != "" && childSol.Spec.Calls != nil:
			if def := childSol.Spec.Calls[callName]; def != nil && def.Provider == solutionProviderName {
				effInputs = bindCallInputsForLint(def, args)
			}
		}
		if len(effInputs) == 0 {
			return
		}
		srcRef := effInputs["source"]
		if !inspect.IsLiteralValueRef(srcRef) {
			return
		}
		src, ok := srcRef.Literal.(string)
		if !ok || src == "" {
			return
		}
		_, _ = a.resolveChildOffline(src, childDir, nextVisited, depth)
	}

	_ = walk.Walk(childSol, &walk.Visitor{
		ProviderSource: func(_ string, ps *resolver.ProviderSource) error {
			checkStep(ps.Provider, ps.Call, ps.Inputs, ps.Args)
			return nil
		},
		ProviderTransform: func(_ string, pt *resolver.ProviderTransform) error {
			checkStep(pt.Provider, pt.Call, pt.Inputs, pt.Args)
			return nil
		},
		ProviderValidation: func(_ string, pv *resolver.ProviderValidation) error {
			checkStep(pv.Provider, pv.Call, pv.Inputs, pv.Args)
			return nil
		},
		Action: func(_, _, _ string, act *action.Action) error {
			checkStep(act.Provider, act.Call, act.Inputs, act.Args)
			return nil
		},
	})
}

func buildChildSolutionInfo(ctx context.Context, sol *solution.Solution, binName string) *childSolutionInfo {
	normalizeLoadedChildSolution(sol)

	displayName := sol.Metadata.Name
	if displayName == "" {
		displayName = sol.GetPath()
	}

	info := &childSolutionInfo{
		sol:            sol,
		displayName:    displayName,
		declaredParams: make(map[string]bool),
		actionNames:    make(map[string]bool),
		actionAliases:  make(map[string]string),
		resolverNames:  make(map[string]bool),
	}

	// Seed declared parameters from inspect.BuildUsage so usage view discovery
	// and lint parameter checks share the same baseline (including internal and
	// explicit-action parameters).
	if usage, err := inspect.BuildUsage(ctx, sol, sol.GetPath(), binName, inspect.WithIncludeInternal(true)); err == nil && usage != nil {
		for _, p := range usage.Params {
			if p.Name != "" {
				info.declaredParams[p.Name] = true
			}
		}
	}

	// Supplement with all parameter provider steps (aliases in keys[], as: map
	// keys, secondary fallback steps, transform/validate reads, spec.calls
	// wrappers, and wildcard all: true / dynamic key consumers).
	scanChildParameterDeclarations(sol, info)

	for pName := range info.declaredParams {
		info.sortedParamNames = append(info.sortedParamNames, pName)
	}
	sort.Strings(info.sortedParamNames)

	for rName, r := range sol.Spec.Resolvers {
		if r != nil {
			info.resolverNames[rName] = true
			info.sortedResolvers = append(info.sortedResolvers, rName)
		}
	}
	sort.Strings(info.sortedResolvers)

	if sol.Spec.HasWorkflow() && sol.Spec.Workflow != nil {
		for aName, act := range sol.Spec.Workflow.Actions {
			if act == nil {
				continue
			}
			info.actionNames[aName] = true
			label := aName
			if act.Alias != "" {
				info.actionAliases[act.Alias] = aName
				label = fmt.Sprintf("%s (alias: %s)", aName, act.Alias)
			}
			info.sortedActions = append(info.sortedActions, label)
		}
		sort.Strings(info.sortedActions)
	}

	return info
}

func normalizeLoadedChildSolution(sol *solution.Solution) {
	if sol == nil {
		return
	}
	for name, r := range sol.Spec.Resolvers {
		if r != nil && r.Name != name {
			r.Name = name
		}
	}
	if sol.Spec.Workflow != nil {
		for name, a := range sol.Spec.Workflow.Actions {
			if a != nil && a.Name != name {
				a.Name = name
			}
		}
		for name, a := range sol.Spec.Workflow.Finally {
			if a != nil && a.Name != name {
				a.Name = name
			}
		}
	}
	applyChildPluginDefaults(sol)
}

func applyChildPluginDefaults(sol *solution.Solution) {
	if len(sol.Bundle.Plugins) == 0 {
		return
	}
	defaultsMap := make(map[string]map[string]*spec.ValueRef)
	for _, plug := range sol.Bundle.Plugins {
		if (plug.Kind == "" || plug.Kind == solution.PluginKindProvider) && len(plug.Defaults) > 0 {
			defaultsMap[plug.LocalName()] = plug.Defaults
		}
	}
	if len(defaultsMap) == 0 {
		return
	}
	mergeInto := func(prov string, inputs *map[string]*spec.ValueRef) {
		defs := defaultsMap[prov]
		if len(defs) == 0 {
			return
		}
		if *inputs == nil {
			*inputs = make(map[string]*spec.ValueRef, len(defs))
		}
		for k, v := range defs {
			if _, exists := (*inputs)[k]; !exists {
				(*inputs)[k] = v
			}
		}
	}
	for _, r := range sol.Spec.Resolvers {
		if r == nil {
			continue
		}
		if r.Resolve != nil {
			for i := range r.Resolve.With {
				mergeInto(r.Resolve.With[i].Provider, &r.Resolve.With[i].Inputs)
			}
		}
		if r.Transform != nil {
			for i := range r.Transform.With {
				mergeInto(r.Transform.With[i].Provider, &r.Transform.With[i].Inputs)
			}
		}
		if r.Validate != nil {
			for i := range r.Validate.With {
				mergeInto(r.Validate.With[i].Provider, &r.Validate.With[i].Inputs)
			}
		}
	}
	if sol.Spec.Workflow != nil {
		for _, a := range sol.Spec.Workflow.Actions {
			if a != nil {
				mergeInto(a.Provider, &a.Inputs)
			}
		}
		for _, a := range sol.Spec.Workflow.Finally {
			if a != nil {
				mergeInto(a.Provider, &a.Inputs)
			}
		}
	}
}

func scanChildParameterDeclarations(sol *solution.Solution, info *childSolutionInfo) {
	if sol == nil || len(sol.Spec.Resolvers) == 0 {
		return
	}

	inspectParamInputs := func(resolverName string, inputs map[string]*spec.ValueRef) {
		if len(inputs) == 0 {
			if resolverName != "" {
				info.declaredParams[resolverName] = true
			}
			return
		}

		if allRef, ok := inputs["all"]; ok && allRef != nil {
			if isDynamicValueRef(allRef) {
				info.acceptsAnyParam = true
				return
			}
			if b, isBool := allRef.Literal.(bool); isBool && b {
				info.acceptsAnyParam = true
				return
			}
		}

		keyRef := inputs["key"]
		keysRef := inputs["keys"]
		if keyRef == nil && keysRef == nil {
			if resolverName != "" {
				info.declaredParams[resolverName] = true
			}
			return
		}

		if keyRef != nil {
			if !inspect.IsLiteralValueRef(keyRef) {
				info.acceptsAnyParam = true
			} else if s, ok := keyRef.Literal.(string); ok && s != "" {
				info.declaredParams[s] = true
			}
		}

		if keysRef != nil {
			if isDynamicValueRef(keysRef) {
				info.acceptsAnyParam = true
				return
			}
			strs, hasDynamic := extractStringElements(keysRef.Literal)
			if hasDynamic {
				info.acceptsAnyParam = true
			}
			for _, s := range strs {
				if s != "" {
					info.declaredParams[s] = true
				}
			}
		}
	}

	visitStep := func(resolverName, prov, callName string, when *resolver.Condition, inputs, args map[string]*spec.ValueRef) {
		if isDisabledCondition(when) {
			return
		}
		switch {
		case prov == parameterProviderName:
			inspectParamInputs(resolverName, inputs)
		case callName != "" && sol.Spec.Calls != nil:
			def := sol.Spec.Calls[callName]
			if def != nil && def.Provider == parameterProviderName {
				bound := bindCallInputsForLint(def, args)
				inspectParamInputs(resolverName, bound)
			}
		}
	}

	for rName, r := range sol.Spec.Resolvers {
		if r == nil || isDisabledCondition(r.When) {
			continue
		}
		if r.Resolve != nil && !isDisabledCondition(r.Resolve.When) {
			for i := range r.Resolve.With {
				s := &r.Resolve.With[i]
				visitStep(rName, s.Provider, s.Call, s.When, s.Inputs, s.Args)
			}
		}
		if r.Transform != nil && !isDisabledCondition(r.Transform.When) {
			for i := range r.Transform.With {
				s := &r.Transform.With[i]
				visitStep(rName, s.Provider, s.Call, s.When, s.Inputs, s.Args)
			}
		}
		if r.Validate != nil && !isDisabledCondition(r.Validate.When) {
			for i := range r.Validate.With {
				s := &r.Validate.With[i]
				visitStep(rName, s.Provider, s.Call, s.When, s.Inputs, s.Args)
			}
		}
	}
}

// bindCallInputsForLint statically binds callArgs against def.Args (applying
// declared argument defaults and spec.CoerceType on known literals while
// leaving dynamic or missing required arguments unevaluated) and substitutes
// direct _.args.<name> references in def.Inputs.
func bindCallInputsForLint(
	def *spec.Call,
	callArgs map[string]*spec.ValueRef,
) map[string]*spec.ValueRef {
	if def == nil || len(def.Inputs) == 0 {
		return nil
	}

	boundArgs := make(map[string]*spec.ValueRef, len(def.Args))
	for argName, argDef := range def.Args {
		if argDef == nil {
			argDef = &spec.ArgDef{}
		}
		suppliedVR, supplied := callArgs[argName]
		switch {
		case supplied && suppliedVR != nil:
			switch {
			case isDynamicValueRef(suppliedVR):
				boundArgs[argName] = suppliedVR
			case inspect.IsLiteralValueRef(suppliedVR):
				if coerced, err := spec.CoerceType(suppliedVR.Literal, argDef.Type); err == nil {
					boundArgs[argName] = &spec.ValueRef{Literal: coerced}
				}
			default:
				// Literal container with nested dynamic ValueRefs (e.g. map keys known).
				boundArgs[argName] = suppliedVR
			}
		case !argDef.Required:
			var rawVal any
			if argDef.Default != nil {
				rawVal = argDef.Default
			}
			if coerced, err := spec.CoerceType(rawVal, argDef.Type); err == nil {
				boundArgs[argName] = &spec.ValueRef{Literal: coerced}
			}
		}
	}

	out := make(map[string]*spec.ValueRef, len(def.Inputs))
	prefix := "_." + call.ArgsNamespace + "."
	for k, vr := range def.Inputs {
		if vr == nil {
			out[k] = nil
			continue
		}
		if vr.Expr != nil {
			exprStr := strings.TrimSpace(string(*vr.Expr))
			if argName, ok := strings.CutPrefix(exprStr, prefix); ok && !strings.ContainsAny(argName, ". []()") {
				if boundVR, exists := boundArgs[argName]; exists && boundVR != nil {
					out[k] = boundVR
					continue
				}
			}
		}
		if vr.Literal != nil {
			if substituted, changed := substituteBoundArgLiterals(vr.Literal, prefix, boundArgs); changed {
				cp := *vr
				cp.Literal = substituted
				out[k] = &cp
				continue
			}
		}
		out[k] = vr
	}
	return out
}

func substituteBoundArgLiterals(
	val any,
	prefix string,
	boundArgs map[string]*spec.ValueRef,
) (any, bool) {
	switch v := val.(type) {
	case []any:
		var copied []any
		for i, elem := range v {
			repl, changed := substituteBoundArgLiterals(elem, prefix, boundArgs)
			if changed {
				if copied == nil {
					copied = make([]any, len(v))
					copy(copied, v)
				}
				copied[i] = repl
			}
		}
		if copied != nil {
			return copied, true
		}
	case map[string]any:
		if spec.IsValueRefMap(v) {
			if exprRaw, ok := v["expr"].(string); ok {
				exprStr := strings.TrimSpace(exprRaw)
				if argName, cutOK := strings.CutPrefix(exprStr, prefix); cutOK && !strings.ContainsAny(argName, ". []()") {
					if boundVR, exists := boundArgs[argName]; exists && inspect.IsLiteralValueRef(boundVR) {
						return boundVR.Literal, true
					}
				}
			}
			return val, false
		}
		var copied map[string]any
		for k, elem := range v {
			repl, changed := substituteBoundArgLiterals(elem, prefix, boundArgs)
			if changed {
				if copied == nil {
					copied = make(map[string]any, len(v))
					for origK, origV := range v {
						copied[origK] = origV
					}
				}
				copied[k] = repl
			}
		}
		if copied != nil {
			return copied, true
		}
	}
	return val, false
}

func (c *childSolutionInfo) hasActionTarget(target string) bool {
	if c.actionNames[target] {
		return true
	}
	_, isAlias := c.actionAliases[target]
	return isAlias
}

func (c *childSolutionInfo) hasResolver(target string) bool {
	return c.resolverNames[target]
}

func (a *childSolutionAnalyzer) lintTargetList(
	location, src, inputField, kindSingular, emptyLabel, specSection, availableLabel string,
	targetRef *spec.ValueRef,
	available []string,
	existsFn func(string) bool,
	severity SeverityLevel,
	result *Result,
) {
	if targetRef == nil || isDynamicValueRef(targetRef) {
		return
	}

	items, ok := extractIndexedLiteralStrings(targetRef.Literal)
	if !ok || len(items) == 0 {
		return
	}

	for _, item := range items {
		if existsFn(item.val) {
			continue
		}
		itemLoc := fmt.Sprintf("%s.inputs.%s[%d]", location, inputField, item.index)
		var msg, suggestion string
		if len(available) == 0 {
			msg = fmt.Sprintf("target %s %q does not exist in child solution %q (child defines no %s)", kindSingular, item.val, src, emptyLabel)
			suggestion = fmt.Sprintf("Remove 'inputs.%s' or define the target %s under '%s' in the child solution", inputField, kindSingular, specSection)
		} else {
			msg = fmt.Sprintf("target %s %q does not exist in child solution %q", kindSingular, item.val, src)
			suggestion = fmt.Sprintf("Use a declared child %s (available: %s)", availableLabel, strings.Join(available, ", "))
		}
		result.addFinding(severity, "provider", itemLoc, msg, suggestion, ruleSolutionTargetUnknown)
	}
}

func (a *childSolutionAnalyzer) lintChildInputs(
	location, src string,
	stepInputs map[string]*spec.ValueRef,
	isAction bool,
	childInfo *childSolutionInfo,
	mismatchSeverity SeverityLevel,
	result *Result,
) {
	subInputsRef := stepInputs["inputs"]
	if isDynamicValueRef(subInputsRef) {
		return
	}

	suppliedKeys, ok := extractInputMapKeys(subInputsRef)
	if !ok {
		return
	}

	if len(suppliedKeys) > 0 && !childInfo.acceptsAnyParam {
		sortedSupplied := make([]string, 0, len(suppliedKeys))
		for k := range suppliedKeys {
			sortedSupplied = append(sortedSupplied, k)
		}
		sort.Strings(sortedSupplied)

		for _, key := range sortedSupplied {
			if childInfo.declaredParams[key] {
				continue
			}
			keyLoc := fmt.Sprintf("%s.inputs.inputs.%s", location, key)
			var suggestion string
			if len(childInfo.sortedParamNames) == 0 {
				suggestion = fmt.Sprintf("Remove %q from 'inputs.inputs' or declare a matching 'parameter' resolver in child solution %q (child declares no parameters)", key, src)
			} else {
				suggestion = fmt.Sprintf("Check spelling against child parameters (%s) or declare a 'parameter' resolver for %q in %q", strings.Join(childInfo.sortedParamNames, ", "), key, src)
			}
			result.addFinding(
				SeverityWarning,
				"provider",
				keyLoc,
				fmt.Sprintf("input %q is not a declared parameter of child solution %q and will be ignored", key, src),
				suggestion,
				ruleSolutionInputUnknown,
			)
		}
	}

	requiredParams, canCheckMissing := childInfo.requiredParamsForStep(
		isAction,
		stepInputs["resolvers"],
		stepInputs["actions"],
		a.lookup,
	)
	if !canCheckMissing || len(requiredParams) == 0 {
		return
	}

	missingLoc := location + ".inputs"
	if subInputsRef != nil {
		missingLoc = location + ".inputs.inputs"
	}

	for _, req := range requiredParams {
		if hasAnySuppliedKey(req.candidates, suppliedKeys) {
			continue
		}
		msg := fmt.Sprintf("required parameter %q of child solution %q is not supplied in 'inputs.inputs'", req.primaryName, src)
		if req.description != "" {
			msg = fmt.Sprintf("required parameter %q (%s) of child solution %q is not supplied in 'inputs.inputs'", req.primaryName, req.description, src)
		}
		suggestion := fmt.Sprintf("Pass '%s' under 'inputs.inputs', or add a 'default' fallback to the parameter resolver in %q", req.primaryName, src)
		if len(req.candidates) > 1 {
			suggestion = fmt.Sprintf("Pass '%s' (or alias: %s) under 'inputs.inputs', or add a 'default' fallback in %q", req.primaryName, strings.Join(req.candidates[1:], ", "), src)
		}
		result.addFinding(
			mismatchSeverity,
			"provider",
			missingLoc,
			msg,
			suggestion,
			ruleSolutionInputMissing,
		)
	}
}

func (c *childSolutionInfo) requiredParamsForStep(
	isAction bool,
	resolversRef *spec.ValueRef,
	actionsRef *spec.ValueRef,
	lookup resolver.DescriptorLookup,
) ([]requiredChildParam, bool) {
	if c.sol == nil || !c.sol.Spec.HasResolvers() {
		return nil, true
	}

	scopedResolvers, ok := c.scopedChildResolvers(isAction, resolversRef, actionsRef, lookup)
	if !ok {
		return nil, false
	}
	if len(scopedResolvers) == 0 {
		return nil, true
	}

	sorted := make([]*resolver.Resolver, 0, len(scopedResolvers))
	for _, r := range scopedResolvers {
		if r != nil {
			sorted = append(sorted, r)
		}
	}
	sort.Slice(sorted, func(i, j int) bool {
		return sorted[i].Name < sorted[j].Name
	})

	var required []requiredChildParam
	seenConstraint := make(map[string]bool)

	for _, r := range sorted {
		if !isUnconditionalCondition(r.When) || r.Resolve == nil || !isUnconditionalCondition(r.Resolve.When) {
			continue
		}
		steps := trimDisabledSteps(r.Resolve.With)
		if len(steps) == 0 || !isGuaranteedSourceExecution(steps[0]) {
			continue
		}

		firstStep, isParam := resolveEffectiveParameterStep(steps[0], c.sol.Spec.Calls)
		if !isParam {
			continue
		}
		if inspect.ParameterStepIsMapMode(firstStep) || parameterSourceHasDefault(firstStep) {
			continue
		}
		if childChainHasGuaranteedFallback(steps, c.sol.Spec.Calls, canAcceptEmptyArrayFallback(r)) {
			continue
		}

		candidates := staticResolverCandidateKeys(steps, r.Name, c.sol.Spec.Calls)
		if len(candidates) == 0 {
			continue
		}
		constraintKey := strings.Join(candidates, "\x00")
		if seenConstraint[constraintKey] {
			continue
		}
		seenConstraint[constraintKey] = true
		required = append(required, requiredChildParam{
			primaryName: candidates[0],
			candidates:  candidates,
			description: strings.TrimSpace(r.Description),
		})
	}

	sort.Slice(required, func(i, j int) bool {
		if required[i].primaryName != required[j].primaryName {
			return required[i].primaryName < required[j].primaryName
		}
		return strings.Join(required[i].candidates, "\x00") < strings.Join(required[j].candidates, "\x00")
	})
	return required, true
}

func (c *childSolutionInfo) scopedChildResolvers(
	isAction bool,
	resolversRef *spec.ValueRef,
	actionsRef *spec.ValueRef,
	lookup resolver.DescriptorLookup,
) ([]*resolver.Resolver, bool) {
	// Runtime validates requested action targets ahead of resolver filtering and
	// child resolver execution, aborting immediately if any target is unknown.
	if actionsRef != nil && !isDynamicValueRef(actionsRef) {
		if items, ok := extractIndexedLiteralStrings(actionsRef.Literal); ok {
			for _, item := range items {
				if !c.hasActionTarget(item.val) {
					return nil, false
				}
			}
		}
	}

	allResolvers := c.sol.Spec.ResolversToSlice()

	if resolversRef != nil {
		if isDynamicValueRef(resolversRef) {
			return nil, false
		}
		names, hasDynamic := extractStringElements(resolversRef.Literal)
		if hasDynamic {
			return nil, false
		}
		if len(names) == 0 {
			return allResolvers, true
		}
		byName := make(map[string]*resolver.Resolver, len(allResolvers))
		for _, r := range allResolvers {
			if r != nil {
				byName[r.Name] = r
			}
		}
		selected := make([]*resolver.Resolver, 0, len(names))
		for _, n := range names {
			r, ok := byName[n]
			if !ok {
				// Runtime filterResolvers fails immediately before executing any
				// child resolvers when an allowlisted name does not exist.
				return nil, false
			}
			selected = append(selected, r)
		}
		return selected, true
	}

	if isAction && actionsRef != nil {
		if isDynamicValueRef(actionsRef) {
			return nil, false
		}
		actNames, hasDynamic := extractStringElements(actionsRef.Literal)
		if hasDynamic {
			return nil, false
		}
		if len(actNames) > 0 {
			if !c.sol.Spec.HasWorkflow() || c.sol.Spec.Workflow == nil {
				return nil, false
			}
			filteredWf, err := action.FilterWorkflowActions(c.sol.Spec.Workflow, actNames)
			if err != nil {
				return nil, false
			}
			return execute.ResolversForWorkflow(c.sol, filteredWf, nil, lookup), true
		}
	}

	return allResolvers, true
}

func resolveEffectiveParameterStep(
	step resolver.ProviderSource,
	calls map[string]*spec.Call,
) (resolver.ProviderSource, bool) {
	if step.Provider == parameterProviderName {
		return step, true
	}
	if step.Call != "" && calls != nil {
		if def := calls[step.Call]; def != nil && def.Provider == parameterProviderName {
			cp := step
			cp.Provider = parameterProviderName
			cp.Inputs = bindCallInputsForLint(def, step.Args)
			return cp, true
		}
	}
	return resolver.ProviderSource{}, false
}

func canAcceptEmptyArrayFallback(r *resolver.Resolver) bool {
	if r.Transform != nil && !isDisabledCondition(r.Transform.When) && len(r.Transform.With) > 0 {
		return true
	}
	_, err := spec.CoerceType([]any{}, r.Type)
	return err == nil
}

func childChainHasGuaranteedFallback(
	steps []resolver.ProviderSource,
	calls map[string]*spec.Call,
	allowEmptyArray bool,
) bool {
	if len(steps) < 2 || !inspect.StepAllowsGuaranteedFallthrough(steps[0]) {
		return false
	}
	for _, step := range steps[1:] {
		if isEmptyLiteralForEachSource(step) {
			return allowEmptyArray
		}
		if isGuaranteedSourceExecution(step) {
			paramStep, isParam := resolveEffectiveParameterStep(step, calls)
			if !isParam {
				return true
			}
			if parameterSourceHasDefault(paramStep) || inspect.ParameterStepIsMapMode(paramStep) {
				return true
			}
		}
		if !inspect.StepAllowsGuaranteedFallthrough(step) {
			return false
		}
	}
	return false
}

func staticResolverCandidateKeys(
	steps []resolver.ProviderSource,
	resolverName string,
	calls map[string]*spec.Call,
) []string {
	firstStep, ok := resolveEffectiveParameterStep(steps[0], calls)
	if !ok {
		return nil
	}
	candidates := staticStepParameterKeys(firstStep.Inputs, resolverName)
	if len(steps) < 2 || !inspect.StepAllowsGuaranteedFallthrough(steps[0]) {
		return candidates
	}
	seen := make(map[string]bool, len(candidates))
	for _, k := range candidates {
		seen[k] = true
	}
	for _, step := range steps[1:] {
		if isEmptyLiteralForEachSource(step) {
			break
		}
		if isGuaranteedSourceExecution(step) {
			if paramStep, isParam := resolveEffectiveParameterStep(step, calls); isParam && !inspect.ParameterStepIsMapMode(paramStep) {
				for _, k := range staticStepParameterKeys(paramStep.Inputs, resolverName) {
					if !seen[k] {
						seen[k] = true
						candidates = append(candidates, k)
					}
				}
			}
		}
		if !inspect.StepAllowsGuaranteedFallthrough(step) {
			break
		}
	}
	return candidates
}

func staticStepParameterKeys(inputs map[string]*spec.ValueRef, fallbackName string) []string {
	if len(inputs) == 0 {
		if fallbackName != "" {
			return []string{fallbackName}
		}
		return nil
	}

	keyRef := inputs["key"]
	keysRef := inputs["keys"]
	if keyRef == nil && keysRef == nil {
		if fallbackName != "" {
			return []string{fallbackName}
		}
		return nil
	}

	var out []string
	seen := make(map[string]bool)
	add := func(s string) {
		if s != "" && !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}

	if keyRef != nil {
		if !inspect.IsLiteralValueRef(keyRef) {
			return nil
		}
		if s, ok := keyRef.Literal.(string); ok {
			add(s)
		}
	}
	if keysRef != nil {
		if isDynamicValueRef(keysRef) {
			return nil
		}
		strs, hasDynamic := extractStringElements(keysRef.Literal)
		if hasDynamic {
			return nil
		}
		for _, s := range strs {
			add(s)
		}
	}
	return out
}

func isDynamicValueRef(ref *spec.ValueRef) bool {
	if ref == nil {
		return false
	}
	if ref.Expr != nil || ref.Tmpl != nil || ref.Resolver != nil || ref.Secret != nil || ref.Token != nil {
		return true
	}
	if m, ok := ref.Literal.(map[string]any); ok && spec.IsValueRefMap(m) {
		return true
	}
	return false
}

func extractInputMapKeys(ref *spec.ValueRef) (map[string]bool, bool) {
	if ref == nil {
		return map[string]bool{}, true
	}
	if isDynamicValueRef(ref) {
		return nil, false
	}
	if ref.Literal == nil {
		return map[string]bool{}, true
	}
	switch m := ref.Literal.(type) {
	case map[string]any:
		if spec.IsValueRefMap(m) {
			return nil, false
		}
		keys := make(map[string]bool, len(m))
		for k := range m {
			keys[k] = true
		}
		return keys, true
	case map[string]*spec.ValueRef:
		keys := make(map[string]bool, len(m))
		for k := range m {
			keys[k] = true
		}
		return keys, true
	case map[string]string:
		keys := make(map[string]bool, len(m))
		for k := range m {
			keys[k] = true
		}
		return keys, true
	default:
		return nil, false
	}
}

type indexedString struct {
	index int
	val   string
}

func extractIndexedLiteralStrings(lit any) ([]indexedString, bool) {
	switch arr := lit.(type) {
	case []string:
		out := make([]indexedString, 0, len(arr))
		for i, s := range arr {
			out = append(out, indexedString{index: i, val: s})
		}
		return out, true
	case []any:
		out := make([]indexedString, 0, len(arr))
		for i, elem := range arr {
			if m, isMap := elem.(map[string]any); isMap && spec.IsValueRefMap(m) {
				continue
			}
			if s, ok := elem.(string); ok {
				out = append(out, indexedString{index: i, val: s})
			}
		}
		return out, true
	default:
		return nil, false
	}
}

func extractStringElements(lit any) ([]string, bool) {
	switch arr := lit.(type) {
	case []string:
		out := make([]string, len(arr))
		copy(out, arr)
		return out, false
	case []any:
		out := make([]string, 0, len(arr))
		hasDynamic := false
		for _, elem := range arr {
			if m, isMap := elem.(map[string]any); isMap && spec.IsValueRefMap(m) {
				hasDynamic = true
				continue
			}
			s, ok := elem.(string)
			if !ok {
				hasDynamic = true
				continue
			}
			out = append(out, s)
		}
		return out, hasDynamic
	default:
		return nil, true
	}
}

func hasAnySuppliedKey(candidates []string, supplied map[string]bool) bool {
	for _, k := range candidates {
		if supplied[k] {
			return true
		}
	}
	return false
}

func isUnconditionalCondition(cond *resolver.Condition) bool {
	return cond == nil || cond.Expr == nil || strings.TrimSpace(string(*cond.Expr)) == "true"
}

func isGuaranteedSourceExecution(step resolver.ProviderSource) bool {
	if !isUnconditionalSource(step) {
		return false
	}
	if step.ForEach == nil {
		return true
	}
	if step.ForEach.ValidateAliases() != nil || !inspect.IsLiteralValueRef(step.ForEach.In) {
		return false
	}
	val := reflect.ValueOf(step.ForEach.In.Literal)
	return (val.Kind() == reflect.Slice || val.Kind() == reflect.Array) && val.Len() > 0
}

func isEmptyLiteralForEachSource(step resolver.ProviderSource) bool {
	if !isUnconditionalSource(step) || step.ForEach == nil {
		return false
	}
	if step.ForEach.ValidateAliases() != nil || !inspect.IsLiteralValueRef(step.ForEach.In) {
		return false
	}
	val := reflect.ValueOf(step.ForEach.In.Literal)
	return (val.Kind() == reflect.Slice || val.Kind() == reflect.Array) && val.Len() == 0
}

func isDisabledCondition(cond *resolver.Condition) bool {
	return cond != nil && cond.Expr != nil && strings.TrimSpace(string(*cond.Expr)) == "false"
}

func trimDisabledSteps(steps []resolver.ProviderSource) []resolver.ProviderSource {
	for len(steps) > 0 && isDisabledCondition(steps[0].When) {
		steps = steps[1:]
	}
	return steps
}
