// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package bundler

import (
	"context"
	"fmt"
	"os"
	"path/filepath"

	"github.com/go-logr/logr"

	"github.com/oakwood-commons/scafctl/pkg/paths"
	"github.com/oakwood-commons/scafctl/pkg/solution"
)

// VerifyError describes a single verification failure.
type VerifyError struct {
	// Path is the file or dependency path that failed verification.
	Path string `json:"path" yaml:"path" doc:"File or dependency path" maxLength:"500"`
	// Reason describes why the verification failed.
	Reason string `json:"reason" yaml:"reason" doc:"Failure reason" maxLength:"1000"`
}

// VerifyResult holds the outcome of bundle verification.
type VerifyResult struct {
	// Errors are hard failures — missing files or dependencies.
	Errors []VerifyError `json:"errors,omitempty" yaml:"errors,omitempty" doc:"Hard verification failures" maxItems:"10000"`
	// Warnings are non-fatal issues (e.g., empty glob patterns, missing bundle).
	Warnings []string `json:"warnings,omitempty" yaml:"warnings,omitempty" doc:"Non-fatal verification issues" maxItems:"10000"`
	// Successes are items that passed verification.
	Successes []string `json:"successes,omitempty" yaml:"successes,omitempty" doc:"Items that passed verification" maxItems:"10000"`
}

// Passed returns true when there are no errors.
func (r *VerifyResult) Passed() bool {
	return len(r.Errors) == 0
}

// VerifyOption configures VerifyBundle.
type VerifyOption func(*verifyConfig)

type verifyConfig struct {
	lock        *LockFile
	requireLock bool
}

// WithVerifyLock supplies the artifact's lock. For a solution declaring
// bundle.solutions, vendored children are verified from it: each entry's
// vendoredAt must hold the child's document and bundle files, path entries
// must match their file-set digest, and nothing else may sit under the
// vendor directory. Without a lock those checks are skipped with a warning,
// or fail under WithVerifyRequireLock.
func WithVerifyLock(lock *LockFile) VerifyOption {
	return func(c *verifyConfig) { c.lock = lock }
}

// WithVerifyRequireLock makes a missing lock an error for a solution
// declaring bundle.solutions. Producers use it: an artifact built without a
// lock cannot run its sub-solutions under the default lock mode.
func WithVerifyRequireLock() VerifyOption {
	return func(c *verifyConfig) { c.requireLock = true }
}

// VerifyBundle performs completeness verification of a solution bundle.
//
// It checks:
//   - Static file paths referenced by providers exist in the bundle
//   - Glob patterns in bundle.include match at least one bundled file
//   - Vendored catalog dependencies are present (from the lock for
//     bundle.solutions, see WithVerifyLock)
//   - Plugin entries are recorded
//
// When bundleData is empty the function checks whether a bundle would be needed
// and returns warnings if local files, catalog dependencies, or bundle.include
// patterns are detected.
func VerifyBundle(ctx context.Context, sol *solution.Solution, bundleData []byte, lgr logr.Logger, opts ...VerifyOption) (*VerifyResult, error) {
	result := &VerifyResult{}
	cfg := &verifyConfig{}
	for _, opt := range opts {
		opt(cfg)
	}

	if len(bundleData) == 0 {
		return verifyNoBundleCase(sol, result, lgr)
	}

	return verifyWithBundle(ctx, sol, bundleData, result, lgr, cfg)
}

// verifyNoBundleCase handles verification when no bundle data is present.
func verifyNoBundleCase(sol *solution.Solution, result *VerifyResult, _ logr.Logger) (*VerifyResult, error) {
	if sol == nil {
		return result, nil
	}
	// Analyze the solution SPEC directly rather than DiscoverFiles(sol, "."):
	// discovery stats files against the current working directory, so a
	// bundle-less solution run from an unrelated CWD (e.g. `package solution -f
	// path/...` or any `catalog pull`) would discover nothing and emit no
	// warnings -- letting --strict wrongly succeed on an incomplete artifact.
	// fileReadPaths is purely spec-based (no filesystem stat), so the
	// warnings are deterministic and independent of the caller's CWD.
	if n := len(fileReadPaths(sol)); n > 0 {
		result.Warnings = append(result.Warnings, fmt.Sprintf("solution references %d local files but has no bundle", n))
	}
	if n := len(sol.Bundle.Solutions); n > 0 {
		result.Warnings = append(result.Warnings, fmt.Sprintf("solution declares %d sub-solution(s) but has no bundle", n))
	}
	verifyGlobCoverage(sol, &BundleManifest{}, result)
	return result, nil
}

// verifyWithBundle extracts bundleData into a temp directory and runs all verification checks.
func verifyWithBundle(_ context.Context, sol *solution.Solution, bundleData []byte, result *VerifyResult, lgr logr.Logger, cfg *verifyConfig) (*VerifyResult, error) {
	tmpDir, err := os.MkdirTemp("", paths.AppName()+"-verify-*")
	if err != nil {
		return nil, fmt.Errorf("creating temp directory: %w", err)
	}
	defer os.RemoveAll(tmpDir)

	manifest, err := ExtractBundleTar(bundleData, tmpDir)
	if err != nil {
		return nil, fmt.Errorf("extracting bundle: %w", err)
	}

	// Build a set of bundled file paths for quick lookup.
	bundledFiles := make(map[string]bool, len(manifest.Files))
	for _, f := range manifest.Files {
		bundledFiles[f.Path] = true
	}

	// Run discovery against the extracted tree.
	var discOpts []DiscoverOption
	if sol != nil && len(sol.Bundle.Solutions) > 0 {
		if plan := verifyDeclared(sol, tmpDir, bundledFiles, cfg, result); plan != nil {
			discOpts = append(discOpts, WithSolutionPlan(plan))
		}
	}
	discovery, discErr := DiscoverFiles(sol, tmpDir, discOpts...)
	if discErr != nil {
		lgr.V(1).Info("discovery failed during verify", "error", discErr)
	} else {
		verifyStaticPaths(discovery, tmpDir, result)
		verifyGlobCoverage(sol, manifest, result)
		for _, ui := range discovery.UnmatchedIncludes {
			if ui.SolutionPath != "" {
				result.Warnings = append(result.Warnings, ui.String())
			}
		}

		// Verify nested sub-solution bundles: check that all files
		// referenced by sub-solutions are present in the extracted tree.
		verifyNestedBundles(discovery, tmpDir, result, lgr)
	}

	verifyPlugins(manifest, result)

	return result, nil
}

// verifyStaticPaths checks that statically-referenced files exist on disk.
func verifyStaticPaths(discovery *DiscoveryResult, tmpDir string, result *VerifyResult) {
	for _, f := range discovery.LocalFiles {
		if f.Source != StaticAnalysis {
			continue
		}
		filePath := filepath.Join(tmpDir, f.RelPath)
		if _, statErr := os.Stat(filePath); statErr == nil {
			result.Successes = append(result.Successes, f.RelPath)
		} else {
			result.Errors = append(result.Errors, VerifyError{
				Path:   f.RelPath,
				Reason: "not found in bundle",
			})
		}
	}
}

// verifyGlobCoverage checks that each bundle.include pattern matches at least one bundled file.
func verifyGlobCoverage(sol *solution.Solution, manifest *BundleManifest, result *VerifyResult) {
	for _, pattern := range sol.Bundle.Include {
		matched := false
		for _, f := range manifest.Files {
			if MatchGlob(pattern, f.Path) {
				matched = true
				break
			}
		}
		if matched {
			result.Successes = append(result.Successes, fmt.Sprintf("glob:%s", pattern))
		} else {
			result.Warnings = append(result.Warnings, fmt.Sprintf("pattern %q matches no bundled files", pattern))
		}
	}
}

// verifyPlugins records plugin entries from the manifest as successes.
func verifyPlugins(manifest *BundleManifest, result *VerifyResult) {
	for _, p := range manifest.Plugins {
		result.Successes = append(result.Successes, fmt.Sprintf("plugin:%s (%s) %s", p.Name, p.Kind, p.Version))
	}
}

// verifyNestedBundles checks that sub-solution files discovered recursively
// are present in the extracted bundle tree. This validates that nested bundles
// were correctly included when the parent bundle was built.
func verifyNestedBundles(discovery *DiscoveryResult, tmpDir string, result *VerifyResult, lgr logr.Logger) {
	for _, f := range discovery.LocalFiles {
		filePath := filepath.Join(tmpDir, f.RelPath)
		if _, statErr := os.Stat(filePath); statErr != nil {
			// Only report sub-solution files that were discovered by static analysis
			// but not yet reported (dedup with verifyStaticPaths which only checks
			// direct static-analysis entries).
			if f.Source == StaticAnalysis {
				continue // already checked by verifyStaticPaths
			}
			result.Warnings = append(result.Warnings, fmt.Sprintf("nested bundle file %s not found in bundle", f.RelPath))
		}
	}

	// Check for sub-solution YAML files and verify their own bundle integrity
	for _, f := range discovery.LocalFiles {
		if f.Source != StaticAnalysis {
			continue
		}
		filePath := filepath.Join(tmpDir, f.RelPath)
		content, err := os.ReadFile(filePath)
		if err != nil {
			continue
		}

		var subSol solution.Solution
		if err := subSol.UnmarshalFromBytes(content); err != nil {
			continue
		}

		// If the sub-solution has bundle includes or references files, verify them
		subRoot := filepath.Dir(filePath)
		subDiscovery, err := DiscoverFiles(&subSol, subRoot)
		if err != nil {
			lgr.V(1).Info("nested bundle verify: discovery failed for sub-solution", "path", f.RelPath, "error", err)
			continue
		}

		for _, sf := range subDiscovery.LocalFiles {
			subFilePath := filepath.Join(subRoot, sf.RelPath)
			if _, statErr := os.Stat(subFilePath); statErr == nil {
				result.Successes = append(result.Successes, fmt.Sprintf("nested:%s/%s", f.RelPath, sf.RelPath))
			} else {
				result.Errors = append(result.Errors, VerifyError{
					Path:   fmt.Sprintf("nested:%s/%s", f.RelPath, sf.RelPath),
					Reason: "sub-solution file not found in bundle",
				})
			}
		}
	}
}
