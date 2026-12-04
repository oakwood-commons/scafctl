// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package lint

import (
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/solution/bundler"
)

const (
	ruleUndeclaredSolutionDependency = "undeclared-solution-dependency"
	ruleInvalidSolutionDependency    = "invalid-solution-dependency"
	ruleUnusedSolutionDependency     = "unused-solution-dependency"
	ruleBuiltSolutionDependency      = "built-solution-dependency"
)

// lintSolutionDependencies checks bundle.solutions and the aliases that
// solution provider steps reference, with the planner a build uses. When the
// parent has a local directory, source.path entries are also checked through
// the analyzer's contained root. It returns the aliases whose declaration is
// invalid, so the child contract checks skip them.
func (a *childSolutionAnalyzer) lintSolutionDependencies(sol *solution.Solution, result *Result) map[string]bool {
	plan, err := a.planSolutionDependencies(sol)

	declNames := make(map[string]string, len(sol.Bundle.Solutions))
	for i, dep := range sol.Bundle.Solutions {
		declNames[solutionDeclPath(i)] = dep.Name
	}

	broken := make(map[string]bool)
	for _, depErr := range solutionDepErrors(err) {
		if errors.Is(depErr, bundler.ErrInvalidSolutionDependency) {
			if name := declNames[depErr.Path]; name != "" {
				broken[name] = true
			}
			result.addFinding(SeverityError, "bundle", depErr.Path, depErr.Msg, depErr.Hint, ruleInvalidSolutionDependency)
			continue
		}
		result.addFinding(SeverityError, "bundle", refSourceLocation(depErr.Path), depErr.Msg, depErr.Hint, ruleUndeclaredSolutionDependency)
	}

	if plan == nil {
		return broken
	}
	seen := make(map[string]bool, len(plan.Entries))
	for i, entry := range plan.Entries {
		name := entry.Dep.Name
		first := name != "" && !seen[name]
		seen[name] = true
		if !first || broken[name] {
			continue
		}
		if entry.Origin == bundler.OriginBuilt {
			result.addFinding(
				SeverityWarning,
				"bundle",
				solutionDeclPath(i),
				fmt.Sprintf("sub-solution %q resolves the locally built copy, so this solution only builds where %q is in the local catalog", name, entry.Dep.ArtifactName()),
				fmt.Sprintf("Build the child first wherever this solution is built (CI included), or push it to a registry and declare it with source.registry; the published artifact vendors the child either way ('%s package solution')", a.binName),
				ruleBuiltSolutionDependency,
			)
		}
		if len(plan.Dynamic) == 0 && len(entry.UsedBy) == 0 {
			result.addFinding(
				SeverityWarning,
				"bundle",
				solutionDeclPath(i),
				fmt.Sprintf("sub-solution %q is declared but no solution provider step references it", name),
				fmt.Sprintf("Reference it with 'source: %s' on a solution provider step, or remove the entry", name),
				ruleUnusedSolutionDependency,
			)
		}
	}
	return broken
}

// planSolutionDependencies runs the build's dependency planner. source.path
// checks read only inside the parent directory; without one, only the
// declarations and references are matched.
func (a *childSolutionAnalyzer) planSolutionDependencies(sol *solution.Solution) (*bundler.SolutionDepPlan, error) {
	binOpt := bundler.WithSolutionPlanBinaryName(a.binName)
	readFn, err := a.containedReadFile()
	if err != nil {
		return bundler.MatchSolutionDeps(sol, bundler.CollectSolutionRefs(sol, binOpt))
	}
	return bundler.PlanSolutionDeps(sol, a.parentDir, a.parentDir,
		binOpt, bundler.WithSolutionPlanReadFile(readFn), bundler.WithSolutionPlanStat(a.containedStat),
	)
}

// containedStat stats an absolute path through the parent directory root.
func (a *childSolutionAnalyzer) containedStat(targetPath string) (os.FileInfo, error) {
	root, err := a.ensureRoot()
	if err != nil {
		return nil, err
	}
	rel, err := a.relToParent(targetPath)
	if err != nil {
		return nil, err
	}
	return root.Stat(rel)
}

// solutionDepErrors flattens a planner error into its findings.
func solutionDepErrors(err error) []*bundler.SolutionDepError {
	if err == nil {
		return nil
	}
	errs := []error{err}
	var joined interface{ Unwrap() []error }
	if errors.As(err, &joined) {
		errs = joined.Unwrap()
	}
	out := make([]*bundler.SolutionDepError, 0, len(errs))
	for _, e := range errs {
		var depErr *bundler.SolutionDepError
		if errors.As(e, &depErr) {
			out = append(out, depErr)
		}
	}
	return out
}

func solutionDeclPath(i int) string {
	return fmt.Sprintf("bundle.solutions[%d]", i)
}

// refSourceLocation turns a step's spec path into the lint location of its
// source input.
func refSourceLocation(path string) string {
	return strings.TrimPrefix(path, "spec.") + ".inputs.source"
}
