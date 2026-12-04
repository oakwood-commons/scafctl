// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package bundler

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/oakwood-commons/scafctl/pkg/catalog"
	"github.com/oakwood-commons/scafctl/pkg/solution"
)

// lockLayerReader reads layers of a stored artifact.
type lockLayerReader interface {
	FetchWithLayer(ctx context.Context, ref catalog.Reference, mediaTypes ...string) ([]byte, map[string][]byte, catalog.ArtifactInfo, error)
}

// ReadArtifactLock reads the lock layer of a stored solution artifact; nil
// when the artifact has none.
func ReadArtifactLock(ctx context.Context, cat lockLayerReader, ref catalog.Reference) (*LockFile, error) {
	_, layers, _, err := cat.FetchWithLayer(ctx, ref, catalog.MediaTypeSolutionLock)
	if err != nil {
		return nil, fmt.Errorf("fetching lock layer: %w", err)
	}
	data := layers[catalog.MediaTypeSolutionLock]
	if len(data) == 0 {
		return nil, nil
	}
	return ParseLockJSON(data)
}

// verifyDeclared checks a bundle's declared sub-solutions against the lock
// in cfg (2e) and returns the plan for discovery, or nil when planning failed.
func verifyDeclared(sol *solution.Solution, tmpDir string, bundled map[string]bool, cfg *verifyConfig, result *VerifyResult) *SolutionDepPlan {
	plan, err := PlanSolutionDeps(sol, tmpDir, tmpDir)
	if err != nil {
		result.Errors = append(result.Errors, VerifyError{Path: "bundle.solutions", Reason: err.Error()})
		return nil
	}
	lock := cfg.lock
	if lock == nil {
		if cfg.requireLock {
			result.Errors = append(result.Errors, VerifyError{Path: "bundle.solutions", Reason: "no lock for the declared sub-solutions; build without --no-vendor"})
		} else {
			result.Warnings = append(result.Warnings, "no lock available; declared sub-solutions not verified")
		}
		return plan
	}

	vendorDirs := make([]string, 0, len(plan.Entries))
	for _, e := range plan.Entries {
		alias := e.Dep.Name
		entry, ok := lock.FindSolution(alias)
		if !ok {
			result.Errors = append(result.Errors, VerifyError{Path: alias, Reason: "declared sub-solution has no lock entry"})
			continue
		}
		if e.Origin == OriginPath {
			verifyPathChild(tmpDir, e, entry, result)
			continue
		}
		dir, _, ok := cleanVendorPath(entry.VendoredAt)
		if !ok {
			result.Errors = append(result.Errors, VerifyError{Path: alias, Reason: fmt.Sprintf("lock vendoredAt %q is not under %s", entry.VendoredAt, VendorDirName)})
			continue
		}
		vendorDirs = append(vendorDirs, dir+"/")
		verifyVendoredChild(tmpDir, dir+"/", bundled, result)
	}

	for _, p := range slices.Sorted(func(yield func(string) bool) {
		for f := range bundled {
			if !yield(f) {
				return
			}
		}
	}) {
		if !strings.HasPrefix(p, VendorDirName+"/") {
			continue
		}
		if !slices.ContainsFunc(vendorDirs, func(d string) bool { return strings.HasPrefix(p, d) }) {
			result.Errors = append(result.Errors, VerifyError{Path: p, Reason: "vendored file not referenced by the lock"})
		}
	}
	return plan
}

// verifyPathChild recomputes a path child's file-set digest.
func verifyPathChild(tmpDir string, e PlannedSolutionDep, entry LockSolution, result *VerifyResult) {
	files, err := PathChildFiles(tmpDir, e.File)
	if err == nil {
		var digest string
		if digest, err = PathChildDigest(tmpDir, files, nil); err == nil && digest != entry.Digest {
			err = fmt.Errorf("file-set digest %s does not match lock digest %s", digest, entry.Digest)
		}
	}
	if err != nil {
		result.Errors = append(result.Errors, VerifyError{Path: e.File, Reason: err.Error()})
		return
	}
	result.Successes = append(result.Successes, e.File)
}

// verifyVendoredChild checks dir holds the child's document and every file
// its bundle manifest lists.
func verifyVendoredChild(tmpDir, dir string, bundled map[string]bool, result *VerifyResult) {
	doc := dir + vendoredSolutionFile
	if !bundled[doc] {
		result.Errors = append(result.Errors, VerifyError{Path: doc, Reason: "not found in bundle"})
		return
	}
	manifestPath := dir + BundleManifestPath
	if !bundled[manifestPath] {
		result.Successes = append(result.Successes, doc)
		return
	}
	data, err := os.ReadFile(filepath.Join(tmpDir, filepath.FromSlash(manifestPath)))
	if err != nil {
		result.Errors = append(result.Errors, VerifyError{Path: manifestPath, Reason: err.Error()})
		return
	}
	var m BundleManifest
	if err := json.Unmarshal(data, &m); err != nil {
		result.Errors = append(result.Errors, VerifyError{Path: manifestPath, Reason: fmt.Sprintf("invalid bundle manifest: %v", err)})
		return
	}
	ok := true
	for _, f := range m.Files {
		if p := dir + f.Path; !bundled[p] {
			result.Errors = append(result.Errors, VerifyError{Path: p, Reason: "not found in bundle"})
			ok = false
		}
	}
	if ok {
		result.Successes = append(result.Successes, doc)
	}
}
