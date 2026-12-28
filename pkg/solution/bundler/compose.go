// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package bundler

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/bmatcuk/doublestar/v4"
	"github.com/oakwood-commons/scafctl/pkg/action"
	scafpath "github.com/oakwood-commons/scafctl/pkg/filepath"
	"github.com/oakwood-commons/scafctl/pkg/resolver"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/solution/soltesting"
	"github.com/oakwood-commons/scafctl/pkg/sourcepos"
	"github.com/oakwood-commons/scafctl/pkg/spec"
	"gopkg.in/yaml.v3"
)

// composePart represents a partial YAML file that contributes resolvers,
// workflow actions, testing configuration, and/or bundle includes to the parent solution.
type composePart struct {
	Spec struct {
		Resolvers map[string]*resolver.Resolver `yaml:"resolvers"`
		Workflow  *action.Workflow              `yaml:"workflow"`
		Testing   *soltesting.TestSuite         `yaml:"testing"`
	} `yaml:"spec"`
	Bundle struct {
		Include []string `yaml:"include"`
	} `yaml:"bundle"`
}

// ComposeOption configures Compose behavior.
type ComposeOption func(*composeConfig)

type composeConfig struct {
	readFile func(string) ([]byte, error)
}

// WithReadFileFunc overrides the function used to read composed files.
// Useful for testing without touching the filesystem.
func WithReadFileFunc(fn func(string) ([]byte, error)) ComposeOption {
	return func(c *composeConfig) {
		c.readFile = fn
	}
}

// Compose loads and merges all composed files referenced by the solution.
// The composed files are expected to contain partial YAML with spec.resolvers,
// spec.workflow.{env,actions,finally,outputs}, spec.testing, and/or bundle.include sections.
//
// Returns a new Solution with all parts merged and each fragment's path, raw
// bytes, and SourceMap recorded in ComposedParts() without mutating the primary
// solution's RawContent or SourceMap. The original is not modified.
// bundleRoot is the directory containing the root solution YAML — composed file
// paths must stay within bundleRoot and are resolved relative to it.
//
// Merge rules:
//   - Resolvers: merged by name. Duplicate resolver names across files are rejected.
//   - Actions: merged by name. Duplicate action names across files are rejected.
//   - Finally actions: merged by name. Same duplicate rules apply.
//   - Workflow outputs: merged by name. Duplicate output names across files are rejected.
//   - Testing.Cases: merged by name. Duplicate test names across files are rejected.
//   - Testing.Config: skipBuiltins (true-wins for bool, union for lists), env (last wins),
//     setup/cleanup (appended in compose-file order).
//   - bundle.include: unioned (deduplicated).
//   - Circular compose references are detected and rejected.
func Compose(sol *solution.Solution, bundleRoot string, opts ...ComposeOption) (*solution.Solution, error) {
	if sol == nil {
		return nil, fmt.Errorf("solution is nil")
	}
	if len(sol.Compose) == 0 {
		return sol, nil
	}

	cfg := &composeConfig{
		readFile: os.ReadFile,
	}
	for _, opt := range opts {
		opt(cfg)
	}

	// Deep-copy the solution so the original is not modified.
	merged, err := deepCopySolution(sol)
	if err != nil {
		return nil, fmt.Errorf("failed to copy solution for compose: %w", err)
	}

	// Track visited files for circular reference detection.
	visited := map[string]bool{}
	if sol.GetPath() != "" {
		visited[filepath.Clean(sol.GetPath())] = true
	}

	parts := merged.ComposedParts()

	for _, relPath := range sol.Compose {
		if err := validateComposeRelPath(relPath); err != nil {
			return nil, err
		}

		absPattern := filepath.Join(bundleRoot, relPath)

		// Expand glob patterns (e.g., "tests/*.yaml").
		matches, globErr := doublestar.FilepathGlob(absPattern)
		if globErr != nil {
			return nil, fmt.Errorf("failed to expand compose glob %s: %w", relPath, globErr)
		}

		// If no glob metacharacters, treat as a literal path.
		if len(matches) == 0 {
			matches = []string{absPattern}
		}

		// Sort matches for deterministic ordering.
		sort.Strings(matches)

		for _, absPath := range matches {
			cleanPath := filepath.Clean(absPath)

			if err := verifyComposeTargetWithinRoot(bundleRoot, cleanPath, relPath); err != nil {
				return nil, err
			}

			if visited[cleanPath] {
				return nil, fmt.Errorf("circular compose reference detected: %s", relPath)
			}
			visited[cleanPath] = true

			data, err := cfg.readFile(absPath)
			if err != nil {
				return nil, fmt.Errorf("failed to read composed file %s: %w", relPath, err)
			}

			var part composePart
			if err := yaml.Unmarshal(data, &part); err != nil {
				return nil, fmt.Errorf("failed to parse composed file %s: %w", relPath, err)
			}

			if err := mergeResolvers(merged, part.Spec.Resolvers, relPath); err != nil {
				return nil, err
			}

			if err := mergeWorkflow(merged, part.Spec.Workflow, relPath); err != nil {
				return nil, err
			}

			if part.Spec.Testing != nil {
				if err := mergeTests(merged, part.Spec.Testing.Cases, relPath); err != nil {
					return nil, err
				}

				if err := mergeTestConfig(merged, part.Spec.Testing.Config, relPath); err != nil {
					return nil, err
				}
			}

			mergeIncludes(merged, part.Bundle.Include)

			partSM, _ := sourcepos.BuildSourceMap(data, cleanPath)
			parts = append(parts, solution.ComposedPart{
				Path:       cleanPath,
				RawContent: data,
				SourceMap:  partSM,
			})
		}
	}

	merged.SetComposedParts(parts)

	// Clear compose from the merged output — the result is fully composed.
	merged.Compose = nil

	return merged, nil
}

// mergeResolvers adds resolvers from a composed file into the merged solution.
// Duplicate resolver names are rejected.
func mergeResolvers(merged *solution.Solution, resolvers map[string]*resolver.Resolver, sourceFile string) error {
	if len(resolvers) == 0 {
		return nil
	}

	if merged.Spec.Resolvers == nil {
		merged.Spec.Resolvers = make(map[string]*resolver.Resolver)
	}

	for name, r := range resolvers {
		if _, exists := merged.Spec.Resolvers[name]; exists {
			return fmt.Errorf("duplicate resolver %q: already defined (conflict in composed file %s)", name, sourceFile)
		}
		merged.Spec.Resolvers[name] = r
	}
	return nil
}

// mergeWorkflow adds actions from a composed workflow into the merged solution.
// Duplicate action names are rejected.
func mergeWorkflow(merged *solution.Solution, workflow *action.Workflow, sourceFile string) error {
	if workflow == nil {
		return nil
	}

	if merged.Spec.Workflow == nil {
		merged.Spec.Workflow = &action.Workflow{}
	}

	// Merge workflow-level defaultOutputDir (at most one file may declare it).
	if workflow.DefaultOutputDir != nil {
		if merged.Spec.Workflow.DefaultOutputDir != nil {
			return fmt.Errorf("duplicate workflow.defaultOutputDir: already defined (conflict in composed file %s)", sourceFile)
		}
		merged.Spec.Workflow.DefaultOutputDir = workflow.DefaultOutputDir
	}

	// Merge workflow-level env entries (duplicate keys are rejected).
	if len(workflow.Env) > 0 {
		if merged.Spec.Workflow.Env == nil {
			merged.Spec.Workflow.Env = make(map[string]*spec.ValueRef, len(workflow.Env))
		}
		for key, val := range workflow.Env {
			if _, exists := merged.Spec.Workflow.Env[key]; exists {
				return fmt.Errorf("duplicate workflow.env key %q: already defined (conflict in composed file %s)", key, sourceFile)
			}
			merged.Spec.Workflow.Env[key] = val
		}
	}

	// Merge regular actions
	if len(workflow.Actions) > 0 {
		if merged.Spec.Workflow.Actions == nil {
			merged.Spec.Workflow.Actions = make(map[string]*action.Action)
		}
		for name, a := range workflow.Actions {
			if _, exists := merged.Spec.Workflow.Actions[name]; exists {
				return fmt.Errorf("duplicate action %q: already defined (conflict in composed file %s)", name, sourceFile)
			}
			merged.Spec.Workflow.Actions[name] = a
		}
	}

	// Merge finally actions
	if len(workflow.Finally) > 0 {
		if merged.Spec.Workflow.Finally == nil {
			merged.Spec.Workflow.Finally = make(map[string]*action.Action)
		}
		for name, a := range workflow.Finally {
			if _, exists := merged.Spec.Workflow.Finally[name]; exists {
				return fmt.Errorf("duplicate finally action %q: already defined (conflict in composed file %s)", name, sourceFile)
			}
			merged.Spec.Workflow.Finally[name] = a
		}
	}

	// Merge workflow outputs (duplicate names are rejected).
	if len(workflow.Outputs) > 0 {
		if merged.Spec.Workflow.Outputs == nil {
			merged.Spec.Workflow.Outputs = make(map[string]*action.WorkflowOutput, len(workflow.Outputs))
		}
		for name, out := range workflow.Outputs {
			if _, exists := merged.Spec.Workflow.Outputs[name]; exists {
				return fmt.Errorf("duplicate workflow output %q: already defined (conflict in composed file %s)", name, sourceFile)
			}
			merged.Spec.Workflow.Outputs[name] = out
		}
	}

	return nil
}

// mergeIncludes unions bundle.include patterns from a composed file, deduplicating.
func mergeIncludes(merged *solution.Solution, includes []string) {
	if len(includes) == 0 {
		return
	}

	existing := make(map[string]bool, len(merged.Bundle.Include))
	for _, inc := range merged.Bundle.Include {
		existing[inc] = true
	}

	for _, inc := range includes {
		if !existing[inc] {
			merged.Bundle.Include = append(merged.Bundle.Include, inc)
			existing[inc] = true
		}
	}
}

// mergeTests adds tests from a composed file into the merged solution.
// Duplicate test names are rejected (reject-duplicates strategy).
func mergeTests(merged *solution.Solution, tests map[string]*soltesting.TestCase, sourceFile string) error {
	if len(tests) == 0 {
		return nil
	}

	if merged.Spec.Testing == nil {
		merged.Spec.Testing = &soltesting.TestSuite{}
	}
	if merged.Spec.Testing.Cases == nil {
		merged.Spec.Testing.Cases = make(map[string]*soltesting.TestCase)
	}

	for name, tc := range tests {
		if _, exists := merged.Spec.Testing.Cases[name]; exists {
			return fmt.Errorf("duplicate test %q: already defined (conflict in composed file %s)", name, sourceFile)
		}
		// Set the Name field from the map key
		tc.Name = name
		merged.Spec.Testing.Cases[name] = tc
	}
	return nil
}

// mergeTestConfig merges test configuration from a composed file into the merged solution.
// Merge rules:
//   - SkipBuiltins: true-wins for bool; union (deduplicated) for lists.
//   - Env: merged map, last compose file wins on key conflict.
//   - Setup: appended in compose-file order.
//   - Cleanup: appended in compose-file order.
//   - Files: appended in compose-file order, deduplicated (first-seen-wins).
//   - Services: appended in compose-file order; duplicate service names across
//     files are rejected.
func mergeTestConfig(merged *solution.Solution, tc *soltesting.TestConfig, sourceFile string) error {
	if tc == nil {
		return nil
	}

	if merged.Spec.Testing == nil {
		merged.Spec.Testing = &soltesting.TestSuite{}
	}
	if merged.Spec.Testing.Config == nil {
		merged.Spec.Testing.Config = &soltesting.TestConfig{}
	}

	// SkipBuiltins: true-wins for bool; union for lists
	if tc.SkipBuiltins.All {
		merged.Spec.Testing.Config.SkipBuiltins.All = true
	}
	if len(tc.SkipBuiltins.Names) > 0 && !merged.Spec.Testing.Config.SkipBuiltins.All {
		existing := make(map[string]bool, len(merged.Spec.Testing.Config.SkipBuiltins.Names))
		for _, n := range merged.Spec.Testing.Config.SkipBuiltins.Names {
			existing[n] = true
		}
		for _, n := range tc.SkipBuiltins.Names {
			if !existing[n] {
				merged.Spec.Testing.Config.SkipBuiltins.Names = append(merged.Spec.Testing.Config.SkipBuiltins.Names, n)
				existing[n] = true
			}
		}
	}

	// Env: merged map, last file wins on key conflict
	if len(tc.Env) > 0 {
		if merged.Spec.Testing.Config.Env == nil {
			merged.Spec.Testing.Config.Env = make(map[string]string)
		}
		for k, v := range tc.Env {
			merged.Spec.Testing.Config.Env[k] = v
		}
	}

	// Setup: appended in compose-file order
	merged.Spec.Testing.Config.Setup = append(merged.Spec.Testing.Config.Setup, tc.Setup...)

	// Cleanup: appended in compose-file order
	merged.Spec.Testing.Config.Cleanup = append(merged.Spec.Testing.Config.Cleanup, tc.Cleanup...)

	// Files: appended in compose-file order, deduplicated (first-seen-wins)
	if len(tc.Files) > 0 {
		existing := make(map[string]bool, len(merged.Spec.Testing.Config.Files))
		for _, f := range merged.Spec.Testing.Config.Files {
			existing[f] = true
		}
		for _, f := range tc.Files {
			if !existing[f] {
				merged.Spec.Testing.Config.Files = append(merged.Spec.Testing.Config.Files, f)
				existing[f] = true
			}
		}
	}

	// Services: appended in compose-file order; duplicate names rejected
	if len(tc.Services) > 0 {
		existing := make(map[string]bool, len(merged.Spec.Testing.Config.Services))
		for _, s := range merged.Spec.Testing.Config.Services {
			existing[s.Name] = true
		}
		for _, s := range tc.Services {
			if existing[s.Name] {
				return fmt.Errorf("duplicate test service %q: already defined (conflict in composed file %s)", s.Name, sourceFile)
			}
			merged.Spec.Testing.Config.Services = append(merged.Spec.Testing.Config.Services, s)
			existing[s.Name] = true
		}
	}

	return nil
}

// deepCopySolution creates a deep copy of a solution by marshaling to YAML and back.
func deepCopySolution(sol *solution.Solution) (*solution.Solution, error) {
	data, err := sol.ToYAML()
	if err != nil {
		return nil, fmt.Errorf("failed to marshal solution: %w", err)
	}
	var cp solution.Solution
	cp.SetPath(sol.GetPath())
	if err := cp.UnmarshalFromBytes(data); err != nil {
		return nil, fmt.Errorf("failed to unmarshal solution copy: %w", err)
	}
	// Preserve the source's original authored bytes AND its matching source map.
	// The marshal/unmarshal round-trip above regenerates rawContent from the
	// typed struct, which materializes zero-value fields (e.g. an action's empty
	// name) that were never in the user's file. Schema-lint validates rawContent,
	// so leaving the round-tripped bytes here produces false-positive violations
	// (e.g. the spec.workflow.actions.name pattern). Restoring the original bytes
	// keeps lint validating what the user actually wrote.
	//
	// rawContent and the source map must stay consistent: lint parses inline
	// suppression directives from rawContent and enriches findings with
	// line/column positions from the source map. Restoring rawContent from the
	// source without also restoring the source map would map directives and
	// positions against mismatched byte streams, breaking block-scoped
	// suppressions and line reporting. So we restore both from the source.
	cp.SetRawContent(sol.RawContent())
	cp.SetSourceMap(sol.SourceMap())
	cp.SetComposedParts(sol.ComposedParts())
	return &cp, nil
}

func validateComposeRelPath(relPath string) error {
	if strings.TrimSpace(relPath) == "" {
		return fmt.Errorf("compose path must not be empty")
	}
	slashed := filepath.ToSlash(filepath.Clean(relPath))
	if filepath.IsAbs(relPath) || strings.HasPrefix(slashed, "/") || scafpath.HasWindowsDrivePrefix(relPath) {
		return fmt.Errorf("absolute path not allowed in compose: %s", relPath)
	}
	if slashed == ".." || strings.HasPrefix(slashed, "../") {
		return fmt.Errorf("compose path escapes solution directory: %s", relPath)
	}
	return nil
}

func verifyComposeTargetWithinRoot(bundleRoot, cleanPath, relPath string) error {
	if bundleRoot == "" {
		return nil
	}
	cleanRoot := filepath.Clean(bundleRoot)
	rel, err := filepath.Rel(cleanRoot, cleanPath)
	if err != nil || rel == ".." || strings.HasPrefix(filepath.ToSlash(rel), "../") {
		return fmt.Errorf("compose path escapes solution directory: %s", relPath)
	}

	// When the target exists on disk, verify symlinks do not escape bundleRoot.
	resolved, evalErr := filepath.EvalSymlinks(cleanPath)
	if evalErr == nil {
		absRoot, rootErr := filepath.EvalSymlinks(cleanRoot)
		if rootErr != nil {
			absRoot, _ = filepath.Abs(cleanRoot)
		} else {
			absRoot, _ = filepath.Abs(absRoot)
		}
		absResolved, _ := filepath.Abs(resolved)
		relResolved, relErr := filepath.Rel(absRoot, absResolved)
		if relErr != nil || relResolved == ".." || strings.HasPrefix(filepath.ToSlash(relResolved), "../") {
			return fmt.Errorf("compose symlink escapes solution directory: %s -> %s", relPath, resolved)
		}
	}
	return nil
}
