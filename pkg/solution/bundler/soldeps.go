// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package bundler

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/Masterminds/semver/v3"
	"github.com/agext/levenshtein"
	"github.com/oakwood-commons/scafctl/pkg/action"
	"github.com/oakwood-commons/scafctl/pkg/catalog"
	scafpath "github.com/oakwood-commons/scafctl/pkg/filepath"
	"github.com/oakwood-commons/scafctl/pkg/resolver"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/solution/source"
	"github.com/oakwood-commons/scafctl/pkg/solution/walk"
	"github.com/oakwood-commons/scafctl/pkg/spec"
)

const (
	// SolutionProviderName is the provider that runs a sub-solution.
	SolutionProviderName = "solution"
	// fileProviderName is the provider whose literal read paths are bundled.
	fileProviderName = "file"
	// SolutionSourceInput is the solution provider input naming the
	// bundle.solutions alias to run.
	SolutionSourceInput = "source"

	// maxAliasSuggestionDistance is the largest edit distance at which an
	// undeclared alias gets a "did you mean" suggestion.
	maxAliasSuggestionDistance = 3
	// fallbackChildAlias is the alias suggested in a migration hint when none
	// can be derived from the old source value.
	fallbackChildAlias = "child"
	// maxAliasLength mirrors catalog.IsValidName.
	maxAliasLength = 128
	// declarationPathFormat is the spec path of a bundle.solutions entry.
	declarationPathFormat = "bundle.solutions[%d]"
)

var (
	// ErrInvalidSolutionDependency marks an invalid bundle.solutions entry.
	ErrInvalidSolutionDependency = errors.New("invalid solution dependency")
	// ErrInvalidSolutionSourceRef marks a solution provider source that is not
	// an alias.
	ErrInvalidSolutionSourceRef = errors.New("invalid solution source")
	// ErrUndeclaredSolution marks a solution provider source naming an alias
	// that bundle.solutions does not declare.
	ErrUndeclaredSolution = errors.New("undeclared solution dependency")
)

// SolutionDepError is one sub-solution dependency finding. Kind is one of the
// Err*Solution* sentinels; Hint, when set, shows how to fix it.
type SolutionDepError struct {
	Path string
	Kind error
	Msg  string
	Hint string
}

// Error returns "<path>: <msg>" (just the message without a path), followed
// by the hint on the next line.
func (e *SolutionDepError) Error() string {
	msg := e.Msg
	if e.Path != "" {
		msg = e.Path + ": " + msg
	}
	if e.Hint != "" {
		msg += "\n" + e.Hint
	}
	return msg
}

// Unwrap returns the sentinel kind.
func (e *SolutionDepError) Unwrap() error { return e.Kind }

// SolutionRef is one solution-provider step found in a solution.
type SolutionRef struct {
	// Path is the spec path of the step, e.g. spec.resolvers.x.resolve.with[0].
	Path string
	// Alias is the literal alias; empty when Dynamic or Err is set.
	Alias string
	// Dynamic reports a source computed at run time (expr, tmpl, or rslvr).
	Dynamic bool
	// Err is set when the source value is not an alias.
	Err *SolutionDepError
}

// SolutionDepOrigin is where a declared sub-solution comes from.
type SolutionDepOrigin int

const (
	// OriginShortName is a name resolved through the configured catalogs.
	OriginShortName SolutionDepOrigin = iota
	// OriginRegistry is fetched from source.registry.
	OriginRegistry
	// OriginBuilt is the locally built copy.
	OriginBuilt
	// OriginPath is a local file bundled with the parent.
	OriginPath
)

// String returns the origin name used in messages.
func (o SolutionDepOrigin) String() string {
	switch o {
	case OriginRegistry:
		return "registry"
	case OriginBuilt:
		return "built"
	case OriginPath:
		return "path"
	case OriginShortName:
	}
	return "short-name"
}

// OriginOf returns where d comes from.
func OriginOf(d solution.SubSolution) SolutionDepOrigin {
	switch {
	case d.HasPath():
		return OriginPath
	case d.HasBuilt():
		return OriginBuilt
	case d.HasRegistry():
		return OriginRegistry
	}
	return OriginShortName
}

// PlannedSolutionDep is one declared sub-solution and its literal references.
type PlannedSolutionDep struct {
	Dep    solution.SubSolution
	Origin SolutionDepOrigin
	// UsedBy lists the spec paths of the literal references to this alias.
	UsedBy []string
	// File is the child solution file relative to the bundle root, slash
	// separated. Set by PlanSolutionDeps for OriginPath entries.
	File string
}

// SolutionDepPlan is the result of matching solution-provider references to
// bundle.solutions. Later build steps read it instead of re-scanning the spec.
type SolutionDepPlan struct {
	// Entries are the declared dependencies, in declaration order.
	Entries []PlannedSolutionDep
	// Dynamic are the references whose alias is computed at run time.
	Dynamic []SolutionRef
	// Warnings are non-fatal findings, such as unused declarations.
	Warnings []string
}

// aliases returns the declared aliases of p in declaration order.
func (p *SolutionDepPlan) aliases() []string {
	out := make([]string, 0, len(p.Entries))
	for _, e := range p.Entries {
		out = append(out, e.Dep.Name)
	}
	return out
}

// CollectSolutionRefs returns every solution-provider step in sol, in walk
// order: spec.calls, resolvers (resolve, transform, validate), then workflow
// actions and finally actions. A forEach step or a call definition is one
// reference however many times it runs. It does no IO.
func CollectSolutionRefs(sol *solution.Solution, opts ...SolutionPlanOption) []SolutionRef {
	cfg := newSolutionPlanConfig(opts)
	var refs []SolutionRef
	visit := func(path, provider string, inputs map[string]*spec.ValueRef) {
		if provider != SolutionProviderName {
			return
		}
		if ref, ok := readSolutionSource(path, inputs[SolutionSourceInput], cfg.binaryName); ok {
			refs = append(refs, ref)
		}
	}

	// The callbacks never return an error, so neither does Walk.
	_ = walk.Walk(sol, &walk.Visitor{
		Call: func(path, _ string, c *spec.Call) error {
			visit(path, c.Provider, c.Inputs)
			return nil
		},
		ProviderSource: func(path string, ps *resolver.ProviderSource) error {
			visit(path, ps.Provider, ps.Inputs)
			return nil
		},
		ProviderTransform: func(path string, pt *resolver.ProviderTransform) error {
			visit(path, pt.Provider, pt.Inputs)
			return nil
		},
		ProviderValidation: func(path string, pv *resolver.ProviderValidation) error {
			visit(path, pv.Provider, pv.Inputs)
			return nil
		},
		Action: func(path, _, _ string, a *action.Action) error {
			visit(path, a.Provider, a.Inputs)
			return nil
		},
	})
	return refs
}

// readSolutionSource turns a source input into a reference. A missing or null
// source is left to provider input validation and reports ok=false.
func readSolutionSource(path string, v *spec.ValueRef, binaryName string) (SolutionRef, bool) {
	ref := SolutionRef{Path: path}
	switch {
	case v == nil:
		return ref, false
	case v.Secret != nil || v.Token != nil:
		ref.Err = &SolutionDepError{Path: path, Kind: ErrInvalidSolutionSourceRef, Msg: "source must be an alias, not a secret or token"}
	case v.Expr != nil || v.Tmpl != nil || v.Resolver != nil:
		ref.Dynamic = true
	case v.Literal == nil:
		return ref, false
	default:
		s, isString := v.Literal.(string)
		switch {
		case !isString:
			ref.Err = &SolutionDepError{Path: path, Kind: ErrInvalidSolutionSourceRef, Msg: "source must be a string alias"}
		case s == "":
			ref.Err = &SolutionDepError{Path: path, Kind: ErrInvalidSolutionSourceRef, Msg: "source must not be empty"}
		default:
			ref.Alias, ref.Err = classifySourceLiteral(path, s, binaryName)
		}
	}
	return ref, true
}

// classifySourceLiteral accepts a literal alias. Any older source form
// (path, name@version, registry reference, URL) is rejected with a hint
// showing the bundle.solutions entry that replaces it.
func classifySourceLiteral(path, value, binaryName string) (string, *SolutionDepError) {
	newErr := func(msg, hint string) *SolutionDepError {
		return &SolutionDepError{Path: path, Kind: ErrInvalidSolutionSourceRef, Msg: msg, Hint: hint}
	}

	c, err := source.Classify(value)
	if err != nil {
		return "", newErr(fmt.Sprintf("source %q is not an alias", value), aliasRulesHint)
	}

	switch c.Kind {
	case source.KindBareName:
		name, version, versioned := strings.Cut(value, "@")
		if versioned {
			dep := solution.SubSolution{Name: name, Version: version}
			return "", newErr(fmt.Sprintf("source %q is a versioned name, not an alias", value), declareHint(dep))
		}
		if !catalog.IsValidName(value) {
			return "", newErr(fmt.Sprintf("source %q is not a valid alias", value), aliasRulesHint)
		}
		return value, nil
	case source.KindLocalFile:
		dep := solution.SubSolution{
			Name:   aliasFromPath(value, binaryName),
			Source: &solution.DependencySource{Path: value},
		}
		return "", newErr(fmt.Sprintf("source %q is a path, not an alias", value), declareHint(dep))
	case source.KindRemoteRef:
		return "", newErr(fmt.Sprintf("source %q is a registry reference, not an alias", value), declareHint(depFromRemoteRef(value)))
	case source.KindURL:
		return "", newErr(fmt.Sprintf("source %q is a URL, not an alias", value), urlHint)
	case source.KindUnknown, source.KindAutoDiscover, source.KindStdin, source.KindCatalogQualified:
	}
	return "", newErr(fmt.Sprintf("source %q is not an alias", value), aliasRulesHint)
}

const (
	aliasRulesHint = "An alias names a bundle.solutions entry: lowercase letters, digits, and hyphens, starting with a letter."
	urlHint        = "URLs are not supported. Publish the child to a registry and declare it with source.registry, or copy it into the bundle and declare it with source.path."
	pathChildHint  = "A path child cannot have sub-solutions. Build the child first and declare it with `source: { built: true }`, or push it to a registry and declare it with source.registry."
)

// declareHint renders the bundle.solutions entry for dep and the provider
// input that references it.
func declareHint(dep solution.SubSolution) string {
	var b strings.Builder
	b.WriteString("Declare it and reference the alias:\n\n")
	writeDeclaration(&b, dep)
	b.WriteString("\n  inputs:\n    source: " + dep.Name)
	return b.String()
}

func writeDeclaration(b *strings.Builder, dep solution.SubSolution) {
	b.WriteString("  bundle:\n    solutions:\n      - name: " + dep.Name + "\n")
	if dep.Version != "" {
		b.WriteString("        version: " + strconv.Quote(dep.Version) + "\n")
	}
	if dep.Source == nil {
		return
	}
	b.WriteString("        source:\n")
	if dep.Source.Registry != "" {
		b.WriteString("          registry: " + strconv.Quote(dep.Source.Registry) + "\n")
	}
	if dep.Source.Artifact != "" {
		b.WriteString("          artifact: " + strconv.Quote(dep.Source.Artifact) + "\n")
	}
	if dep.Source.Path != "" {
		b.WriteString("          path: " + strconv.Quote(dep.Source.Path) + "\n")
	}
}

// aliasFromPath derives an alias from a solution path: the file name without
// its extension, or the directory name when the file has a discovery name
// such as solution.yaml.
func aliasFromPath(p, binaryName string) string {
	p = strings.ReplaceAll(p, `\`, "/")
	base := pathBase(p)
	for _, name := range settings.SolutionFileNamesFor(binaryName) {
		if strings.EqualFold(base, name) {
			base = pathBase(strings.TrimSuffix(p, "/"+pathBase(p)))
			break
		}
	}
	return sanitizeAlias(strings.TrimSuffix(base, pathExt(base)))
}

func pathBase(p string) string {
	p = strings.TrimRight(p, "/")
	if i := strings.LastIndex(p, "/"); i >= 0 {
		return p[i+1:]
	}
	return p
}

func pathExt(base string) string {
	if i := strings.LastIndex(base, "."); i > 0 {
		return base[i:]
	}
	return ""
}

// depFromRemoteRef splits "[oci://]host/repo/name[@version|:tag]" into a
// registry dependency.
func depFromRemoteRef(ref string) solution.SubSolution {
	repo := strings.TrimPrefix(ref, "oci://")
	var version string
	if r, v, ok := strings.Cut(repo, "@"); ok {
		repo, version = r, v
	} else if i := strings.LastIndex(repo, ":"); i > strings.LastIndex(repo, "/") {
		repo, version = repo[:i], repo[i+1:]
	}
	if _, err := semver.NewConstraint(version); err != nil {
		version = "" // a digest or non-semver tag has no declared equivalent
	}

	registry, artifact := repo, ""
	if i := strings.LastIndex(repo, "/"); i >= 0 {
		registry, artifact = repo[:i], repo[i+1:]
	}
	dep := solution.SubSolution{
		Name:    sanitizeAlias(artifact),
		Version: version,
		Source:  &solution.DependencySource{Registry: registry},
	}
	if artifact != dep.Name {
		dep.Source.Artifact = artifact
	}
	return dep
}

// sanitizeAlias lowercases s and replaces anything outside [a-z0-9-] so the
// result passes catalog.IsValidName, or returns fallbackChildAlias.
func sanitizeAlias(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
		default:
			if b.Len() > 0 && !strings.HasSuffix(b.String(), "-") {
				b.WriteByte('-')
			}
		}
	}
	alias := strings.TrimLeft(b.String(), "0123456789-")
	if len(alias) > maxAliasLength {
		alias = alias[:maxAliasLength]
	}
	alias = strings.TrimRight(alias, "-")
	if !catalog.IsValidName(alias) {
		return fallbackChildAlias
	}
	return alias
}

// MatchSolutionDeps validates bundle.solutions and matches refs against it.
// It does no IO: source.path entries are checked only for shape (see
// PlanSolutionDeps for the file checks). The plan is returned even when the
// error is non-nil. Declaration errors come first, in declaration order,
// followed by reference errors in walk order. The error unwraps to the
// individual *SolutionDepError findings.
func MatchSolutionDeps(sol *solution.Solution, refs []SolutionRef) (*SolutionDepPlan, error) {
	return matchSolutionDeps(sol, refs, nil)
}

// pathChecker checks a source.path entry that passed the shape checks; it
// returns the child file relative to the bundle root.
type pathChecker func(declPath string, dep solution.SubSolution) (string, *SolutionDepError)

func matchSolutionDeps(sol *solution.Solution, refs []SolutionRef, checkPath pathChecker) (*SolutionDepPlan, error) {
	plan := &SolutionDepPlan{}
	if sol == nil {
		return plan, nil
	}

	var errs []error
	declared := make(map[string]int, len(sol.Bundle.Solutions))
	for i, dep := range sol.Bundle.Solutions {
		declPath := fmt.Sprintf(declarationPathFormat, i)
		entry := PlannedSolutionDep{Dep: dep, Origin: OriginOf(dep)}

		declErrs := validateSolutionDependency(declPath, dep)
		if first, dup := declared[dep.Name]; dup && dep.Name != "" {
			declErrs = append(declErrs, &SolutionDepError{
				Path: declPath, Kind: ErrInvalidSolutionDependency,
				Msg: fmt.Sprintf("name %q is already declared at "+declarationPathFormat, dep.Name, first),
			})
		} else if dep.Name != "" {
			declared[dep.Name] = i
		}
		if len(declErrs) == 0 && entry.Origin == OriginPath && checkPath != nil {
			file, err := checkPath(declPath, dep)
			if err != nil {
				declErrs = append(declErrs, err)
			}
			entry.File = file
		}
		errs = append(errs, declErrs...)
		plan.Entries = append(plan.Entries, entry)
	}

	used := make(map[string]bool, len(refs))
	for _, ref := range refs {
		switch {
		case ref.Err != nil:
			errs = append(errs, ref.Err)
		case ref.Dynamic:
			plan.Dynamic = append(plan.Dynamic, ref)
		default:
			idx, ok := declared[ref.Alias]
			if !ok {
				errs = append(errs, undeclaredError(ref, sol.Bundle.Solutions))
				continue
			}
			used[ref.Alias] = true
			plan.Entries[idx].UsedBy = append(plan.Entries[idx].UsedBy, ref.Path)
		}
	}

	// A dynamic reference could select any entry, so only warn without one.
	if len(plan.Dynamic) == 0 {
		for i, dep := range sol.Bundle.Solutions {
			if dep.Name != "" && !used[dep.Name] && declared[dep.Name] == i {
				plan.Warnings = append(plan.Warnings,
					fmt.Sprintf(declarationPathFormat+" %q is declared but never referenced", i, dep.Name))
			}
		}
	}

	return plan, joinSolutionDepErrors(errs)
}

// solutionDepErrors joins findings one per line, with a blank line after a
// finding that carries a multi-line hint.
type solutionDepErrors []error

func joinSolutionDepErrors(errs []error) error {
	if len(errs) == 0 {
		return nil
	}
	return solutionDepErrors(errs)
}

func (e solutionDepErrors) Error() string {
	var b strings.Builder
	for i, err := range e {
		if i > 0 {
			b.WriteByte('\n')
			var prev *SolutionDepError
			if errors.As(e[i-1], &prev) && prev.Hint != "" {
				b.WriteByte('\n')
			}
		}
		b.WriteString(err.Error())
	}
	return b.String()
}

// Unwrap returns the individual findings.
func (e solutionDepErrors) Unwrap() []error { return e }

// validateSolutionDependency checks one bundle.solutions entry on its own.
func validateSolutionDependency(declPath string, dep solution.SubSolution) []error {
	var errs []error
	add := func(format string, args ...any) {
		errs = append(errs, &SolutionDepError{Path: declPath, Kind: ErrInvalidSolutionDependency, Msg: fmt.Sprintf(format, args...)})
	}

	switch {
	case dep.Name == "":
		add("name is required")
	case !catalog.IsValidName(dep.Name):
		add("name %q is not a valid alias: use lowercase letters, digits, and hyphens, starting with a letter and ending with a letter or digit", dep.Name)
	}

	if src := dep.Source; src != nil {
		var set []string
		if src.Registry != "" {
			set = append(set, "registry")
		}
		if src.Built {
			set = append(set, "built")
		}
		if src.Path != "" {
			set = append(set, "path")
		}
		switch {
		case len(set) == 0:
			add("source must set exactly one of registry, built, or path")
		case len(set) > 1:
			add("source sets %s; set exactly one of registry, built, or path", strings.Join(set, " and "))
		}
		if src.Artifact != "" && src.Registry == "" {
			add("source.artifact is only valid with source.registry")
		}
		if src.Path != "" && isAbsoluteSolutionPath(src.Path) {
			add("source.path %q must be relative to the solution file", src.Path)
		}
	}

	if dep.Version != "" {
		if dep.HasPath() {
			add("version is not allowed with source.path")
		} else if !strings.EqualFold(dep.Version, latestVersion) {
			if _, err := semver.NewConstraint(dep.Version); err != nil {
				add("version %q is not a valid version or constraint: %v", dep.Version, err)
			}
		}
	}
	return errs
}

func isAbsoluteSolutionPath(p string) bool {
	return filepath.IsAbs(p) || strings.HasPrefix(p, "/") || strings.HasPrefix(p, `\`) || scafpath.HasWindowsDrivePrefix(p)
}

// undeclaredError reports a literal alias missing from bundle.solutions, with
// a suggestion when a declared name is close.
func undeclaredError(ref SolutionRef, declared []solution.SubSolution) *SolutionDepError {
	e := &SolutionDepError{
		Path: ref.Path,
		Kind: ErrUndeclaredSolution,
		Msg:  fmt.Sprintf("source %q is not declared in bundle.solutions", ref.Alias),
	}

	best, bestDist := "", maxAliasSuggestionDistance+1
	for _, d := range declared {
		if dist := levenshtein.Distance(ref.Alias, d.Name, nil); dist < bestDist {
			best, bestDist = d.Name, dist
		}
	}

	var b strings.Builder
	if best != "" {
		fmt.Fprintf(&b, "Did you mean %q? Otherwise declare it:\n\n", best)
	} else {
		b.WriteString("Declare it:\n\n")
	}
	writeDeclaration(&b, solution.SubSolution{Name: ref.Alias})
	e.Hint = strings.TrimRight(b.String(), "\n")
	return e
}

// SolutionPlanOption configures CollectSolutionRefs and PlanSolutionDeps.
type SolutionPlanOption func(*solutionPlanConfig)

type solutionPlanConfig struct {
	binaryName string
	readFile   func(string) ([]byte, error)
	stat       func(string) (os.FileInfo, error)
}

func newSolutionPlanConfig(opts []SolutionPlanOption) *solutionPlanConfig {
	cfg := &solutionPlanConfig{
		binaryName: settings.CliBinaryName,
		readFile:   os.ReadFile,
		stat:       os.Stat,
	}
	for _, opt := range opts {
		opt(cfg)
	}
	return cfg
}

// WithSolutionPlanBinaryName sets the CLI binary name used for discovery file
// names (solution.yaml, <binary>.yaml, ...). Empty keeps the default.
func WithSolutionPlanBinaryName(name string) SolutionPlanOption {
	return func(c *solutionPlanConfig) {
		if name != "" {
			c.binaryName = name
		}
	}
}

// WithSolutionPlanReadFile overrides os.ReadFile for testing.
func WithSolutionPlanReadFile(fn func(string) ([]byte, error)) SolutionPlanOption {
	return func(c *solutionPlanConfig) { c.readFile = fn }
}

// WithSolutionPlanStat overrides os.Stat for testing.
func WithSolutionPlanStat(fn func(string) (os.FileInfo, error)) SolutionPlanOption {
	return func(c *solutionPlanConfig) { c.stat = fn }
}

// PlanSolutionDeps collects and matches sol's sub-solution references, then
// checks each source.path entry: it must stay inside bundleRoot, exist, and
// resolve to a solution file that declares no bundle.solutions of its own.
// A directory is searched with the solution discovery names. solutionDir is
// the directory of the solution file that source.path values are relative to.
func PlanSolutionDeps(sol *solution.Solution, solutionDir, bundleRoot string, opts ...SolutionPlanOption) (*SolutionDepPlan, error) {
	cfg := newSolutionPlanConfig(opts)
	refs := CollectSolutionRefs(sol, opts...)
	return matchSolutionDeps(sol, refs, func(declPath string, dep solution.SubSolution) (string, *SolutionDepError) {
		return checkPathChild(cfg, declPath, dep.Source.Path, solutionDir, bundleRoot)
	})
}

func checkPathChild(cfg *solutionPlanConfig, declPath, relPath, solutionDir, bundleRoot string) (string, *SolutionDepError) {
	fail := func(hint, format string, args ...any) (string, *SolutionDepError) {
		return "", &SolutionDepError{Path: declPath, Kind: ErrInvalidSolutionDependency, Msg: fmt.Sprintf(format, args...), Hint: hint}
	}

	target := filepath.Join(solutionDir, filepath.FromSlash(relPath))
	if !withinRoot(bundleRoot, target) {
		return fail("", "source.path %q escapes the bundle root", relPath)
	}

	info, err := cfg.stat(target)
	if err != nil {
		return fail("", "source.path %q does not exist", relPath)
	}
	if info.IsDir() {
		file, found := findSolutionFile(cfg, target)
		if !found {
			return fail("", "source.path %q is a directory with no solution file", relPath)
		}
		target = file
	}

	content, err := cfg.readFile(target)
	if err != nil {
		return fail("", "source.path %q: %v", relPath, err)
	}
	var child solution.Solution
	if err := child.UnmarshalFromBytes(content); err != nil {
		return fail("", "source.path %q is not a valid solution: %v", relPath, err)
	}
	if len(child.Bundle.Solutions) > 0 {
		return fail(pathChildHint, "source.path %q declares bundle.solutions", relPath)
	}
	if refs := CollectSolutionRefs(&child, WithSolutionPlanBinaryName(cfg.binaryName)); len(refs) > 0 {
		return fail(pathChildHint, "source.path %q runs sub-solutions (%s)", relPath, refs[0].Path)
	}

	rel, err := filepath.Rel(bundleRoot, target)
	if err != nil {
		return fail("", "source.path %q: %v", relPath, err)
	}
	return filepath.ToSlash(rel), nil
}

// findSolutionFile searches dir with the solution discovery folders and names.
func findSolutionFile(cfg *solutionPlanConfig, dir string) (string, bool) {
	for _, folder := range settings.SolutionFoldersFor(cfg.binaryName) {
		for _, name := range settings.SolutionFileNamesFor(cfg.binaryName) {
			candidate := filepath.Join(dir, folder, name)
			if info, err := cfg.stat(candidate); err == nil && !info.IsDir() {
				return candidate, true
			}
		}
	}
	return "", false
}

// withinRoot reports whether target is root or below it, lexically.
func withinRoot(root, target string) bool {
	rel, err := filepath.Rel(root, target)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}
