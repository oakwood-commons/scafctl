// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

// Package lint provides business logic for validating solution files.
// This package is the shared domain layer used by CLI, MCP, and future API consumers.
package lint

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"text/template/parse"
	"time"

	"cel.dev/cel-go/cel"
	"cel.dev/cel-go/common/operators"
	"github.com/bmatcuk/doublestar/v4"
	"github.com/google/jsonschema-go/jsonschema"
	"github.com/oakwood-commons/scafctl/pkg/action"
	"github.com/oakwood-commons/scafctl/pkg/authorfuncs"
	"github.com/oakwood-commons/scafctl/pkg/celexp"
	scafpath "github.com/oakwood-commons/scafctl/pkg/filepath"
	"github.com/oakwood-commons/scafctl/pkg/fs"
	"github.com/oakwood-commons/scafctl/pkg/gotmpl"
	"github.com/oakwood-commons/scafctl/pkg/paths"
	"github.com/oakwood-commons/scafctl/pkg/plugin"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/provider/official"
	"github.com/oakwood-commons/scafctl/pkg/resolver"
	resolverRefs "github.com/oakwood-commons/scafctl/pkg/resolver/refs"
	"github.com/oakwood-commons/scafctl/pkg/schema"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/solution/execute"
	"github.com/oakwood-commons/scafctl/pkg/solution/inspect"
	"github.com/oakwood-commons/scafctl/pkg/solution/providerdeps"
	"github.com/oakwood-commons/scafctl/pkg/solution/soltesting"
	"github.com/oakwood-commons/scafctl/pkg/solution/walk"
	"github.com/oakwood-commons/scafctl/pkg/sourcepos"
	"github.com/oakwood-commons/scafctl/pkg/spec"
	"github.com/oakwood-commons/scafctl/pkg/state"
	"github.com/oakwood-commons/scafctl/pkg/tmplfiles"
	exprpb "google.golang.org/genproto/googleapis/api/expr/v1alpha1"
	yaml "gopkg.in/yaml.v3"
)

// SeverityLevel represents the severity of a lint finding.
type SeverityLevel string

const (
	SeverityError   SeverityLevel = "error"
	SeverityWarning SeverityLevel = "warning"
	SeverityInfo    SeverityLevel = "info"
)

// Finding represents a single lint issue found in the solution.
type Finding struct {
	Severity   SeverityLevel `json:"severity" yaml:"severity" doc:"Issue severity level" maxLength:"16" example:"error"`
	Category   string        `json:"category" yaml:"category" doc:"Issue category" maxLength:"64" example:"validation"`
	Location   string        `json:"location" yaml:"location" doc:"Logical path of the issue" maxLength:"512" example:"spec.resolvers.appName"`
	Message    string        `json:"message" yaml:"message" doc:"Issue description" maxLength:"2048" example:"unknown field"`
	Suggestion string        `json:"suggestion,omitempty" yaml:"suggestion,omitempty" doc:"Suggested fix" maxLength:"2048" example:"Remove the unknown field"`
	RuleName   string        `json:"ruleName" yaml:"ruleName" doc:"Lint rule name" maxLength:"128" example:"unknown-field"`
	Line       int           `json:"line,omitempty" yaml:"line,omitempty" doc:"Source line number" maximum:"1000000" example:"42"`
	Column     int           `json:"column,omitempty" yaml:"column,omitempty" doc:"Source column number" maximum:"10000" example:"5"`
	SourceFile string        `json:"sourceFile,omitempty" yaml:"sourceFile,omitempty" doc:"Source file path" maxLength:"512" example:"solution.yaml"`

	// resolvedPath stores the concrete SourceMap path matched when a schema
	// violation's unindexed array or map path resolved uniquely (e.g.
	// "spec.testing.config.services[0].type"), allowing block-scoped suppression
	// directives on individual list items or map entries to match.
	resolvedPath string `json:"-" yaml:"-"`

	// dedupeKey groups multi-occurrence findings (such as repeated references to
	// the same undefined resolver) that are preserved independently through
	// applySuppressions and collapsed to the first surviving occurrence afterward.
	dedupeKey string `json:"-" yaml:"-"`
}

// Result contains all lint findings for a solution.
type Result struct {
	File       string     `json:"file" yaml:"file" doc:"Solution file path" maxLength:"512" example:"solution.yaml"`
	Findings   []*Finding `json:"findings" yaml:"findings" doc:"Lint findings" maxItems:"1000"`
	ErrorCount int        `json:"errorCount" yaml:"errorCount" doc:"Number of error-level findings" maximum:"1000" example:"2"`
	WarnCount  int        `json:"warnCount" yaml:"warnCount" doc:"Number of warning-level findings" maximum:"1000" example:"3"`
	InfoCount  int        `json:"infoCount" yaml:"infoCount" doc:"Number of info-level findings" maximum:"1000" example:"1"`

	// sourceMap is used internally to enrich findings with source positions.
	sourceMap *sourcepos.SourceMap `json:"-" yaml:"-"`

	// composedParts holds composed fragment metadata for position enrichment
	// and per-fragment schema/suppression handling without mutating sourceMap.
	composedParts []solution.ComposedPart `json:"-" yaml:"-"`
}

type providerLookup interface {
	Get(name string) (provider.Provider, bool)
	DescriptorLookup() provider.DescriptorLookup
	Has(name string) bool
}

// OfflineDescriptorLookup resolves a provider Descriptor from an offline
// cache (such as plugin.DescriptorCache) for a plugin dependency without
// spawning plugin subprocesses or performing network I/O.
type OfflineDescriptorLookup func(ctx context.Context, dep solution.PluginDependency) *provider.Descriptor

type options struct {
	official           official.View
	strict             bool
	offlineDescriptors OfflineDescriptorLookup
}

// Option configures Solution.
type Option func(*options)

// WithOfflineDescriptors supplies an offline descriptor resolver consulted for
// declared or official providers that are not registered in the host registry.
func WithOfflineDescriptors(lookup OfflineDescriptorLookup) Option {
	return func(o *options) {
		o.offlineDescriptors = lookup
	}
}

// WithDescriptorCache configures lint to consult plugin.DescriptorCache
// offline for declared and official providers not present in the host registry,
// honoring Fetcher.DescriptorCacheAllowed and bundle.plugins version pins.
func WithDescriptorCache(cfg plugin.OfflineDescriptorConfig) Option {
	return WithOfflineDescriptors(func(ctx context.Context, dep solution.PluginDependency) *provider.Descriptor {
		return plugin.ResolveOfflineDescriptor(ctx, dep, cfg)
	})
}

// WithOfficial sets the official providers: the provider short names that
// resolve implicitly from the official catalog, so they need no
// bundle.plugins entry. Lint uses only the list (v.Static()):
// settings.disableOfficialProviders and settings.disableOfficialCatalog
// describe the machine, not the solution, so the same solution lints the
// same everywhere. Use official.None() to treat no provider as official, and
// WithStrict to require every external provider to be declared, which holds
// wherever the solution runs.
func WithOfficial(v official.View) Option {
	return func(o *options) {
		o.official = v.Static()
	}
}

// WithOfficialFromContext uses the official provider list on ctx
// (official.ViewFromContext), without its settings.
func WithOfficialFromContext(ctx context.Context) Option {
	return WithOfficial(official.ViewFromContext(ctx))
}

// WithStrict mirrors 'run --strict': official providers no longer resolve
// implicitly, so a referenced official provider that is not declared in
// bundle.plugins is reported as missing-provider.
func WithStrict(strict bool) Option {
	return func(o *options) {
		o.strict = strict
	}
}

// Solution validates a solution and returns structured lint findings, using
// paths.AppName() and read-only XDG config when no context overrides are needed.
// Without WithOfficial, the default official provider list is used.
func Solution(sol *solution.Solution, filePath string, registry providerLookup, opts ...Option) *Result {
	return SolutionWithContext(context.Background(), sol, filePath, registry, opts...)
}

// SolutionWithContext validates a solution using settings carried on ctx (such
// as an embedder's configured binary name for XDG catalog paths and remediation
// command hints) and returns structured lint findings. Without WithOfficial,
// the default official provider list is used.
func SolutionWithContext(ctx context.Context, sol *solution.Solution, filePath string, registry providerLookup, opts ...Option) *Result {
	if ctx == nil {
		ctx = context.Background()
	}
	var o options
	for _, opt := range opts {
		opt(&o)
	}
	if registry == nil {
		registry = provider.NewRegistry()
	}
	// Wrap the registry so providers fetched at runtime -- bundle.plugins
	// entries and official providers -- count as known, suppressing
	// missing-provider findings in the other checks. lintProviderReferences
	// classifies those itself, so it gets the caller's registry.
	registered := registry
	registry = solutionProviderRegistry(ctx, registry, sol, o)

	result := &Result{
		File:     filePath,
		Findings: make([]*Finding, 0),
	}

	// Capture source map and composed fragments for enriching findings with
	// line/column/file positions while keeping primary SourceMap untouched.
	result.sourceMap = sol.SourceMap()
	result.composedParts = sol.ComposedParts()

	// Schema validation: validate the primary solution's raw YAML against the
	// generated Solution JSON Schema, and validate each composed partial against
	// the compose-part sub-schema.
	lintSchema(sol.RawContent(), filePath, result)
	lintComposeParts(result.composedParts, result)

	if !sol.Spec.HasResolvers() && !sol.Spec.HasWorkflow() {
		result.addFinding(SeverityError, "structure", "spec", "Solution has no resolvers or workflow", "", "empty-solution")
	} else {
		referencedResolvers := collectReferencedResolvers(sol)

		// Scan external template files on disk for resolver references.
		// This prevents false-positive unused-resolver warnings for resolvers
		// consumed only in .tpl files (not referenced in the solution YAML).
		solutionDir := filepath.Dir(filePath)
		templateFileRefs := collectTemplateFileResolverRefs(sol, solutionDir)
		for ref := range templateFileRefs {
			referencedResolvers[ref] = true
		}
		lintResolvers(sol, result, registry, referencedResolvers)
		lintResolverPhaseVars(sol, result)
		lintProviderReferences(sol, result, registered, o)
		lintTemplateFileDependencies(sol, solutionDir, result, registry)
		lintResolverDependencies(sol, result)
		lintResolverCycles(sol, result, registry)
		lintUnknownResolverRefs(sol, result)
		lintUndefinedOptionalRefs(sol, result)
		lintDeferredValidation(sol, result, registry)
		lintTemplateAccessors(sol, result)
		lintWorkflow(sol, result, registry)
		lintCalls(sol, result)
		lintFunctions(sol, result)
		lintState(sol, result, registry)
		lintImmutableResolvers(sol, result)
		lintParameterNumericMatches(sol, result)
		lintTests(sol, filePath, result)
		lintProviderInputs(sol, result, registry)
		lintResolverMutations(sol, result, registry)
		lintCredentials(sol, result)
		lintDeprecatedFields(sol, result)
		lintBundlePlugins(sol, result)
		lintExecFallbackSources(sol, result)
		lintEnvFallbackSources(sol, result)
		lintPreferProviderOverExec(sol, result)
		lintPreferParameterDefault(sol, result)
		lintChildSolutions(ctx, sol, filePath, result, registry)
	}

	// Apply suppression directives parsed from inline YAML comments in the
	// primary file and each composed fragment, scoped per file SourceMap.
	applySuppressions(sol, filePath, result)

	for _, f := range result.Findings {
		switch f.Severity {
		case SeverityError:
			result.ErrorCount++
		case SeverityWarning:
			result.WarnCount++
		case SeverityInfo:
			result.InfoCount++
		}
	}

	return result
}

func (r *Result) addFinding(severity SeverityLevel, category, location, message, suggestion, rule string) *Finding {
	f := &Finding{
		Severity:   severity,
		Category:   category,
		Location:   location,
		Message:    message,
		Suggestion: suggestion,
		RuleName:   rule,
	}

	// Enrich with source position if a source map is available.
	// Lint paths omit the "spec." prefix (e.g. "resolvers.foo"), while the
	// source map records full YAML paths (e.g. "spec.resolvers.foo").
	// Check the primary source map first, then composed fragments for entity
	// locations (never whole-solution root keys like "spec" or "bundle", which
	// belong to the primary document even when omitted inline).
	if pos, ok := lookupExactPosition(r.sourceMap, location); ok {
		f.Line = pos.Line
		f.Column = pos.Column
		f.SourceFile = pos.File
	} else if !isRootSectionLocation(location) {
		for _, part := range r.composedParts {
			if pos, ok := lookupExactPosition(part.SourceMap, location); ok {
				f.Line = pos.Line
				f.Column = pos.Column
				f.SourceFile = pos.File
				if f.SourceFile == "" {
					f.SourceFile = part.Path
				}
				break
			}
		}
	}

	r.Findings = append(r.Findings, f)
	return f
}

func isRootSectionLocation(location string) bool {
	return location == "" || location == "(root)" || location == "spec" || location == "bundle"
}

func lookupExactPosition(sm *sourcepos.SourceMap, location string) (sourcepos.Position, bool) {
	if sm == nil || location == "" {
		return sourcepos.Position{}, false
	}
	if pos, ok := sm.Get(location); ok {
		return pos, true
	}
	if pos, ok := sm.Get("spec." + location); ok {
		return pos, true
	}
	return sourcepos.Position{}, false
}

func dedupePostSuppression(findings []*Finding) []*Finding {
	seen := make(map[string]bool)
	out := make([]*Finding, 0, len(findings))
	for _, f := range findings {
		if f.dedupeKey != "" {
			if seen[f.dedupeKey] {
				continue
			}
			seen[f.dedupeKey] = true
		}
		out = append(out, f)
	}
	return out
}

func applySuppressions(sol *solution.Solution, filePath string, result *Result) {
	// Prefer sol.GetPath() when set: FileLoader resolves it against --cwd / MCP
	// cwd, matching the File stamp recorded inside sol.SourceMap().
	primaryFile := filePath
	if sol.GetPath() != "" {
		primaryFile = sol.GetPath()
	}
	primarySS := ParseDirectives(sol.RawContent(), primaryFile).WithSourceMap(result.sourceMap)
	if primaryFile != "" {
		primarySS.WithFileSourceMap(primaryFile, result.sourceMap)
	}
	if filePath != "" && filePath != primaryFile {
		primarySS.WithFileSourceMap(filePath, result.sourceMap)
	}

	parts := result.composedParts
	if len(parts) == 0 {
		result.Findings = dedupePostSuppression(primarySS.Filter(result.Findings))
		result.Findings = append(result.Findings, primarySS.UnusedFindings()...)
		return
	}

	partSets := make([]*SuppressionSet, len(parts))
	for i, part := range parts {
		sm := part.SourceMap
		if sm == nil && len(part.RawContent) > 0 {
			sm, _ = sourcepos.BuildSourceMap(part.RawContent, part.Path)
		}
		partSets[i] = ParseDirectives(part.RawContent, part.Path).WithFileSourceMap(part.Path, sm)
	}

	kept := make([]*Finding, 0, len(result.Findings))
	for _, f := range result.Findings {
		owner := primarySS
		if f.SourceFile != "" {
			for i, part := range parts {
				if part.Path != "" && sameSourceFile(f.SourceFile, part.Path) {
					owner = partSets[i]
					break
				}
			}
		}
		if owner.isSuppressed(f) {
			continue
		}
		kept = append(kept, f)
	}

	kept = dedupePostSuppression(kept)
	kept = append(kept, primarySS.UnusedFindings()...)
	for _, ps := range partSets {
		kept = append(kept, ps.UnusedFindings()...)
	}
	result.Findings = kept
}

// parameterProviderName is the name of the built-in parameter provider, whose
// source fails at runtime when the named CLI parameter is missing and no
// 'default' input is declared.
const parameterProviderName = "parameter"

// parameterDefaultInput is the input key the parameter provider treats as a
// fallback value (presence of the key, regardless of value, counts).
const parameterDefaultInput = "default"

// isUnconditionalSource reports whether a resolve source always runs -- it has
// no 'when' condition, or a 'when' that is literally "true".
func isUnconditionalSource(step resolver.ProviderSource) bool {
	return step.When == nil || step.When.Expr == nil || strings.TrimSpace(string(*step.When.Expr)) == "true"
}

// parameterSourceHasDefault reports whether a parameter provider source
// declares a 'default' input. The parameter provider treats the presence of the
// 'default' key (any value) as a fallback.
func parameterSourceHasDefault(step resolver.ProviderSource) bool {
	_, ok := step.Inputs[parameterDefaultInput]
	return ok
}

// parameterSourceIsMapMode reports whether a parameter provider source reads a
// map instead of a single scalar -- either "all: true" (every supplied
// parameter) or "keys" + "as: map" (a distinct key set). Map-mode reads never
// fail on a missing parameter (absent keys are omitted), so they act as a
// guaranteed producer and do not need a 'default'.
func parameterSourceIsMapMode(step resolver.ProviderSource) bool {
	return inspect.ParameterStepIsMapMode(step)
}

// parameterTypeInput is the input key the parameter provider reads to select an
// explicit type instead of automatic inference.
const parameterTypeInput = "type"

// parameterAutoType is the parameter provider's default type name, which enables
// automatic type inference (the behavior that triggers the numeric coercion
// footgun).
const parameterAutoType = "auto"

// lintParameterNumericMatches warns when a resolver reads a 'parameter' source
// with a numeric default and no explicit 'type', yet a transform or validate CEL
// expression calls matches() on the value. Automatic type inference coerces
// numeric values to integers, which have no matches() method and fail at
// runtime even though the solution passes lint.
func lintParameterNumericMatches(sol *solution.Solution, result *Result) {
	if sol.Spec.Resolvers == nil {
		return
	}

	for name, res := range sol.Spec.Resolvers {
		if res == nil || res.Resolve == nil {
			continue
		}
		// A resolver-level 'type: string' declaration already coerces the value
		// to a string, so matches() would work regardless of the parameter source.
		if strings.EqualFold(string(res.Type), typeStringName) {
			continue
		}
		if !hasNumericParameterWithoutType(res.Resolve.With) {
			continue
		}
		if !resolverUsesMatches(res) {
			continue
		}
		location := fmt.Sprintf("resolvers.%s", name)
		result.addFinding(SeverityWarning, "type-inference", location,
			fmt.Sprintf("resolver '%s' reads a bare numeric 'parameter' default without an explicit 'type' but calls matches() on the value; a bare YAML number stays numeric, which has no matches() method and fails at runtime", name),
			"Quote the default as a string (a quoted default keeps its string type under auto) or add 'type: string' to the parameter source so matches() works",
			"parameter-numeric-matches")
	}
}

// typeStringName is the parameter/resolver type name that coerces values to
// strings.
const typeStringName = "string"

// hasNumericParameterWithoutType reports whether any parameter source in the
// resolve steps supplies a bare numeric default while relying on automatic type
// inference (no explicit 'type', or 'type: auto'). A numeric-looking *string*
// default (e.g. "123") is safe under auto because an authored default keeps its
// YAML string type -- only a bare YAML number (Go int/float) stays numeric and
// breaks matches().
func hasNumericParameterWithoutType(steps []resolver.ProviderSource) bool {
	for _, step := range steps {
		if step.Provider != parameterProviderName {
			continue
		}
		if parameterHasExplicitType(step) {
			continue
		}
		defRef, ok := step.Inputs[parameterDefaultInput]
		if !ok || defRef == nil {
			continue
		}
		if isNumericLiteral(defRef.Literal) {
			return true
		}
	}
	return false
}

// parameterHasExplicitType reports whether a parameter source declares a literal
// 'type' input other than the automatic-inference default.
func parameterHasExplicitType(step resolver.ProviderSource) bool {
	typeRef, ok := step.Inputs[parameterTypeInput]
	if !ok || typeRef == nil {
		return false
	}
	t, isStr := typeRef.Literal.(string)
	if !isStr {
		return false
	}
	t = strings.TrimSpace(t)
	return t != "" && !strings.EqualFold(t, parameterAutoType)
}

// isNumericLiteral reports whether a literal value is a bare number (Go
// int/float). A numeric-looking string is intentionally excluded: an authored
// default keeps its YAML string type under auto, so "123" stays a string and
// matches() works -- only a bare YAML number stays numeric.
func isNumericLiteral(v any) bool {
	switch v.(type) {
	case int, int8, int16, int32, int64,
		uint, uint8, uint16, uint32, uint64,
		float32, float64:
		return true
	}
	return false
}

// celBearingInputKeys names the provider inputs whose values are CEL
// expressions (cel/validation providers). Only these keys are scanned for the
// matches() function so that non-CEL inputs (e.g. regex patterns) do not
// trigger false positives.
var celBearingInputKeys = []string{"expression", "failWhen"}

// resolverUsesMatches reports whether any transform or validate CEL expression
// in the resolver calls the matches() function.
func resolverUsesMatches(res *resolver.Resolver) bool {
	if res.Transform != nil {
		for _, step := range res.Transform.With {
			if inputsUseMatches(step.Inputs) {
				return true
			}
		}
	}
	if res.Validate != nil {
		for _, step := range res.Validate.With {
			if inputsUseMatches(step.Inputs) {
				return true
			}
			if step.Message != nil && step.Message.Expr != nil &&
				strings.Contains(string(*step.Message.Expr), "matches(") {
				return true
			}
		}
	}
	return false
}

// inputsUseMatches reports whether any known CEL-bearing input in the map
// carries a matches() call.
func inputsUseMatches(inputs map[string]*resolver.ValueRef) bool {
	for _, key := range celBearingInputKeys {
		if exprContainsMatches(inputs[key]) {
			return true
		}
	}
	return false
}

// exprContainsMatches reports whether a ValueRef carries a CEL expression that
// calls the matches() function. It inspects both explicit expr: references and
// plain string literals (the validation and cel providers take their CEL
// expression as a literal 'expression' input).
func exprContainsMatches(ref *resolver.ValueRef) bool {
	if ref == nil {
		return false
	}
	if ref.Expr != nil && strings.Contains(string(*ref.Expr), "matches(") {
		return true
	}
	if s, ok := ref.Literal.(string); ok && strings.Contains(s, "matches(") {
		return true
	}
	return false
}

// reservedNames are built-in context variables injected by the engine. They
// share the root/`_.` namespace with resolvers but are never resolver names, so
// they are neither valid resolver names nor undefined-reference candidates.
var reservedNames = map[string]bool{
	"__actions":   true,
	"__cwd":       true,
	"__outputDir": true,
	"__error":     true,
	"__item":      true,
	"__index":     true,
	"__request":   true,
	"_":           true,
}

// solutionFilePath returns the effective file path for sol, preferring the
// caller-supplied filePath and falling back to sol.GetPath().
func solutionFilePath(sol *solution.Solution, filePath string) string {
	if filePath != "" {
		return filePath
	}
	if sol != nil {
		return sol.GetPath()
	}
	return ""
}

// isTaskActionFile reports whether filePath names an action or task file
// (actions.yaml, actions.yml, taskfile.yaml, or taskfile.yml). Both slash and
// backslash path separators are normalized so path checks behave identically
// across platforms.
func isTaskActionFile(filePath string) bool {
	if filePath == "" || filePath == "-" {
		return false
	}
	normalized := strings.ReplaceAll(filePath, "\\", "/")
	base := strings.ToLower(filepath.Base(normalized))
	return settings.IsActionFile(base) || settings.IsTaskFile(base)
}

// workflowHasNonNilAction reports whether workflow defines at least one
// non-nil regular action in workflow.actions.
func workflowHasNonNilAction(workflow *action.Workflow) bool {
	if workflow == nil {
		return false
	}
	for _, act := range workflow.Actions {
		if act != nil {
			return true
		}
	}
	return false
}

// workflowAllActionsExplicit reports whether workflow defines at least one
// non-nil regular action and every non-nil action in workflow.actions sets
// explicit: true.
func workflowAllActionsExplicit(workflow *action.Workflow) bool {
	if workflow == nil {
		return false
	}
	hasNonNilAction := false
	for _, act := range workflow.Actions {
		if act == nil {
			continue
		}
		hasNonNilAction = true
		if !act.Explicit {
			return false
		}
	}
	return hasNonNilAction
}

// unusedResolverSeverity returns the severity for an unused-resolver finding
// based on the resolver's visibility and the shape of the solution.
//
// An internal resolver (internal: true) is excluded from default resolver
// output and exists only as internal plumbing for other resolvers or workflow
// steps, so an unreferenced internal resolver is always a WARNING.
//
// For public resolvers (internal: false):
//   - Workflow-less solutions treat every graph-terminal resolver as an
//     intended 'run resolver <name>' output and report at INFO.
//   - Toolbox workflows where every action in workflow.actions sets
//     explicit: true (with no finally actions) and unbundled task/action files
//     (actions.yaml, actions.yml, taskfile.yaml, taskfile.yml without
//     bundle.include) likewise treat public unreferenced resolvers as
//     queryable 'run resolver <name>' entry points and report at INFO.
//   - Standard solutions with a default workflow (or an explicit empty
//     'workflow: {}') report unreferenced resolvers at WARNING.
func unusedResolverSeverity(sol *solution.Solution, res *resolver.Resolver, filePath string) SeverityLevel {
	if res != nil && res.Internal {
		return SeverityWarning
	}
	if sol == nil || !sol.Spec.HasWorkflow() {
		return SeverityInfo
	}
	if workflowAllActionsExplicit(sol.Spec.Workflow) && len(sol.Spec.Workflow.Finally) == 0 {
		return SeverityInfo
	}
	if isTaskActionFile(solutionFilePath(sol, filePath)) && len(sol.Bundle.Include) == 0 && workflowHasNonNilAction(sol.Spec.Workflow) {
		return SeverityInfo
	}
	return SeverityWarning
}

func lintResolvers(sol *solution.Solution, result *Result, registry providerLookup, referencedResolvers map[string]bool) {
	if sol.Spec.Resolvers == nil {
		return
	}

	// Computed once and reused for every resolve step below: the sorted name
	// slice is identical across all steps, so recomputing it per step would
	// needlessly re-sort and re-allocate on large solutions.
	declaredFuncs := declaredFunctionNames(sol)

	for name, res := range sol.Spec.Resolvers {
		location := fmt.Sprintf("resolvers.%s", name)

		if res == nil {
			result.addFinding(SeverityError, "structure", location,
				fmt.Sprintf("resolver '%s' has a null value — a resolve block is required", name),
				"Define the resolver with at least a resolve block, e.g.:\n  resolve:\n    with:\n      - provider: static\n        inputs:\n          value: \"...\"",
				"null-resolver")
			continue
		}

		if reservedNames[name] {
			result.addFinding(SeverityError, "naming", location,
				fmt.Sprintf("resolver name '%s' is reserved", name),
				"Choose a different name that doesn't conflict with built-in variables",
				"reserved-name")
		}

		if strings.Contains(name, "-") {
			result.addFinding(SeverityWarning, "naming", location,
				fmt.Sprintf("resolver name '%s' contains hyphens — use camelCase for CEL compatibility (e.g., '%s')",
					name, hyphensToCamelCase(name)),
				"Hyphens in resolver names require quoting in CEL expressions: _[\"my-resolver\"] instead of _.myResolver",
				"hyphenated-name")
		}

		// A resolver with a validate block exists for its side effect (aborting
		// execution on validation failure), so it is "used" even if no other
		// resolver or action references it.
		hasValidation := res.Validate != nil && len(res.Validate.With) > 0
		if !referencedResolvers[name] && !hasValidation {
			// Severity depends on resolver visibility and solution shape: internal
			// resolvers are always orphans when unreferenced, while public terminal
			// resolvers in workflow-less or toolbox/task files are query outputs.
			severity := unusedResolverSeverity(sol, res, result.File)
			suggestion := "Remove unused resolver or reference it in actions/other resolvers"
			switch {
			case severity == SeverityInfo && (sol == nil || !sol.Spec.HasWorkflow()):
				suggestion = fmt.Sprintf(
					"This solution has no workflow, so a terminal resolver is expected to be run directly via the 'run resolver' command (resolver %q). Add a workflow, mark it 'internal: true' if internal, or reference it elsewhere if it should be consumed.",
					name,
				)
			case severity == SeverityInfo:
				suggestion = fmt.Sprintf(
					"Public resolver %q is not consumed by any workflow action and is treated as a query entry point for the 'run resolver' command. Mark it 'internal: true' if it is internal plumbing, or remove it if unused.",
					name,
				)
			case res.Internal:
				suggestion = "Remove unused resolver, clear 'internal: true' if it is meant for 'run resolver' output, or reference it in actions/other resolvers"
			}
			result.addFinding(severity, "usage", location,
				fmt.Sprintf("resolver '%s' is defined but never referenced", name),
				suggestion,
				"unused-resolver")
		}

		if res.Description == "" {
			result.addFinding(SeverityInfo, "documentation", location,
				"resolver lacks description",
				"Add a description to document the resolver's purpose",
				"missing-description")
		}

		if res.Resolve != nil {
			for i, step := range res.Resolve.With {
				stepLocation := fmt.Sprintf("%s.resolve.with[%d]", location, i)

				lintNilInputs(step.Inputs, stepLocation, result)
				lintExpressions(step.Inputs, stepLocation, result, declaredFuncs)
				lintForEachAliases(step.ForEach, stepLocation, result)

				// forEach on a resolve step is a valid fan-out, but it requires
				// forEach.in: the resolve phase has no __self to default the
				// iteration source to, so the executor hard-fails without it.
				if step.ForEach != nil && step.ForEach.In == nil {
					result.addFinding(SeverityError, "structure", stepLocation,
						"forEach on a resolve step requires 'in'; the resolve phase has no __self to iterate over",
						"Add a forEach.in source, e.g. 'in: {rslvr: urls}' or 'in: {expr: _.items}'",
						"resolve-foreach-missing-in")
				}
			}

			// Warn if all sources have 'when' conditions with no unconditional fallback.
			if len(res.Resolve.With) > 0 {
				allConditional := true
				for _, step := range res.Resolve.With {
					if step.When == nil || step.When.Expr == nil || strings.TrimSpace(string(*step.When.Expr)) == "true" {
						allConditional = false
						break
					}
				}
				if allConditional {
					result.addFinding(SeverityWarning, "structure", location+".resolve",
						"all resolve sources have 'when' conditions with no unconditional fallback; resolver will fail if no condition is met",
						"Add a source without a 'when' condition (e.g. a static provider) as a fallback",
						"missing-fallback-source")
				}
			}

			// Warn if the resolver relies on an unconditional 'parameter' source
			// with no 'default' and has no other unconditional source guaranteed
			// to produce a value. Such a resolver passes lint but fails at runtime
			// with "parameter not provided" when the CLI parameter is absent.
			if len(res.Resolve.With) > 0 {
				unconditionalParamWithoutDefault := false
				hasGuaranteedFallback := false
				for _, step := range res.Resolve.With {
					if !isUnconditionalSource(step) {
						continue
					}
					if step.Provider == parameterProviderName {
						if parameterSourceHasDefault(step) || parameterSourceIsMapMode(step) {
							// A 'default' fallback, or a map-mode read (absent keys
							// omitted), always produces a value.
							hasGuaranteedFallback = true
						} else {
							unconditionalParamWithoutDefault = true
						}
					} else {
						hasGuaranteedFallback = true
					}
				}
				if unconditionalParamWithoutDefault && !hasGuaranteedFallback {
					result.addFinding(SeverityWarning, "structure", location+".resolve",
						"resolver depends on a 'parameter' source with no 'default' and no unconditional fallback; it will fail at runtime if the parameter is not supplied",
						"Add a 'default' to the parameter source, or add an unconditional fallback source (e.g. a static provider)",
						"parameter-missing-default")
				}
			}
		}

		// Check for empty transform.with / validate.with arrays.
		if res.Transform != nil && len(res.Transform.With) == 0 {
			result.addFinding(SeverityWarning, "structure", location+".transform",
				"transform phase has empty 'with' array; no transformations will be applied",
				"Add transform steps or remove the transform section entirely",
				"empty-transform-with")
		}
		if res.Validate != nil && len(res.Validate.With) == 0 {
			result.addFinding(SeverityWarning, "structure", location+".validate",
				"validate phase has empty 'with' array; no validations will be applied",
				"Add validation rules or remove the validate section entirely",
				"empty-validate-with")
		}

		// Check for nil inputs in transform/validate phases.
		if res.Transform != nil {
			for i, step := range res.Transform.With {
				stepLocation := fmt.Sprintf("%s.transform.with[%d]", location, i)
				lintNilInputs(step.Inputs, stepLocation, result)
				lintForEachAliases(step.ForEach, stepLocation, result)
			}
		}
		if res.Validate != nil {
			for i, step := range res.Validate.With {
				stepLocation := fmt.Sprintf("%s.validate.with[%d]", location, i)
				lintNilInputs(step.Inputs, stepLocation, result)

				// Warn if the provider does not declare validation capability.
				if registry != nil && step.Provider != "" {
					if p, exists := registry.Get(step.Provider); exists {
						desc := p.Descriptor()
						hasValidation := false
						for _, cp := range desc.Capabilities {
							if cp == provider.CapabilityValidation {
								hasValidation = true
								break
							}
						}
						if !hasValidation {
							result.addFinding(SeverityWarning, "provider", stepLocation,
								fmt.Sprintf("provider '%s' does not declare validation capability", step.Provider),
								"Use the 'validation' provider or another provider with validation capability",
								"non-validation-provider")
						}
					}
				}
			}
		}

		// Check for self-references in transform/validate phases.
		// Using _.resolverName in these phases creates a circular dependency;
		// the correct idiom is __self.
		lintResolverSelfReferences(name, res, location, result)

		// Check for redundant dependsOn entries that are already inferred.
		lintRedundantDependsOn(res, location, result, registry)

		// Check for transform steps accessing provider-specific fields when
		// the resolve chain includes a fallback with a different output shape.
		lintTransformShapeMismatch(name, res, location, result, registry)
	}
}

// lintResolverSelfReferences checks whether a resolver's transform or validate
// expressions reference their own name via _.resolverName instead of __self.
func lintResolverSelfReferences(name string, res *resolver.Resolver, location string, result *Result) {
	// Build the pattern to detect: _.resolverName (with optional field access)
	selfPattern := "_." + name

	checkInputs := func(inputs map[string]*spec.ValueRef, stepLoc string) {
		for _, val := range inputs {
			if val == nil {
				continue
			}
			if val.Expr != nil && strings.Contains(string(*val.Expr), selfPattern) {
				result.addFinding(SeverityError, "expression", stepLoc,
					fmt.Sprintf("resolver '%s' references itself via _.%s in an expression; use __self instead", name, name),
					fmt.Sprintf("Replace _.%s with __self in the expression to avoid a circular dependency", name),
					"resolver-self-reference")
			}
			if val.Tmpl != nil && strings.Contains(string(*val.Tmpl), selfPattern) {
				result.addFinding(SeverityError, "expression", stepLoc,
					fmt.Sprintf("resolver '%s' references itself via _.%s in a template; use __self instead", name, name),
					fmt.Sprintf("Replace _.%s with __self in the template to avoid a circular dependency", name),
					"resolver-self-reference")
			}
		}
	}

	if res.Transform != nil {
		for i, step := range res.Transform.With {
			stepLoc := fmt.Sprintf("%s.transform.with[%d]", location, i)
			checkInputs(step.Inputs, stepLoc)
		}
	}

	if res.Validate != nil {
		for i, step := range res.Validate.With {
			stepLoc := fmt.Sprintf("%s.validate.with[%d]", location, i)
			checkInputs(step.Inputs, stepLoc)
			// Also check the message field which can be a ValueRef
			if step.Message != nil {
				if step.Message.Expr != nil && strings.Contains(string(*step.Message.Expr), selfPattern) {
					msgLoc := fmt.Sprintf("%s.validate.with[%d].message", location, i)
					result.addFinding(SeverityError, "expression", msgLoc,
						fmt.Sprintf("resolver '%s' references itself via _.%s in message; use __self instead", name, name),
						fmt.Sprintf("Replace _.%s with __self in the message expression", name),
						"resolver-self-reference")
				}
				if step.Message.Tmpl != nil && strings.Contains(string(*step.Message.Tmpl), selfPattern) {
					msgLoc := fmt.Sprintf("%s.validate.with[%d].message", location, i)
					result.addFinding(SeverityError, "expression", msgLoc,
						fmt.Sprintf("resolver '%s' references itself via _.%s in message template; use __self instead", name, name),
						fmt.Sprintf("Replace _.%s with __self in the message template", name),
						"resolver-self-reference")
				}
			}
		}
	}
}

// lintRedundantDependsOn checks if a resolver's explicit dependsOn entries are
// already covered by auto-inferred dependencies from value references.
func lintRedundantDependsOn(res *resolver.Resolver, location string, result *Result, registry providerLookup) {
	if len(res.DependsOn) == 0 {
		return
	}

	var lookup resolver.DescriptorLookup
	if registry != nil {
		lookup = registry.DescriptorLookup()
	}

	inferred := resolver.ExtractInferredDependencies(res, lookup)
	inferredSet := make(map[string]bool, len(inferred))
	for _, dep := range inferred {
		inferredSet[dep] = true
	}

	var redundant []string
	for _, dep := range res.DependsOn {
		if inferredSet[dep] {
			redundant = append(redundant, dep)
		}
	}

	if len(redundant) == 0 {
		return
	}

	if len(redundant) == len(res.DependsOn) {
		result.addFinding(SeverityInfo, "dependency", location+".dependsOn",
			"dependsOn is redundant — all listed dependencies are already inferred from value references",
			"Remove the dependsOn field; dependencies are auto-inferred from expr:, rslvr:, and tmpl: references",
			"redundant-depends-on")
	} else {
		result.addFinding(SeverityInfo, "dependency", location+".dependsOn",
			fmt.Sprintf("dependsOn contains redundant entries already inferred from value references: %s", strings.Join(redundant, ", ")),
			"Remove the redundant entries; only keep dependsOn for ordering dependencies not referenced by value",
			"redundant-depends-on")
	}
}

// lintTransformShapeMismatch detects resolvers where the transform phase accesses
// provider-specific fields (like __self.body) but the resolve chain includes a
// fallback with a different output shape (e.g., static returning a scalar/array).
func lintTransformShapeMismatch(_ string, res *resolver.Resolver, location string, result *Result, registry providerLookup) {
	if res.Resolve == nil || res.Transform == nil {
		return
	}
	// A non-trivial phase-level when guard already protects every transform step,
	// so the shape access is safe — don't flag.
	if isNonTrivialGuard(res.Transform.When) {
		return
	}
	if len(res.Resolve.With) < 2 || len(res.Transform.With) == 0 {
		return
	}

	// Determine which resolve steps produce structured output (map with known fields)
	// versus scalar/array output.
	type sourceShape struct {
		isStructured bool
		fields       map[string]bool // known output fields (e.g., "body", "statusCode", "headers")
	}

	shapes := make([]sourceShape, len(res.Resolve.With))
	hasStructured := false
	hasNonStructured := false

	for i, step := range res.Resolve.With {
		if step.Provider == "static" || step.Provider == "" {
			// Check if the static value is a map — if so, treat it as structured.
			if valRef, ok := step.Inputs["value"]; ok && valRef != nil {
				if m, isMap := valRef.Literal.(map[string]any); isMap && len(m) > 0 {
					fields := make(map[string]bool, len(m))
					for k := range m {
						fields[k] = true
					}
					shapes[i] = sourceShape{isStructured: true, fields: fields}
					hasStructured = true
					continue
				}
			}
			shapes[i] = sourceShape{isStructured: false}
			hasNonStructured = true
			continue
		}

		// Check the provider's output schema for CapabilityFrom (resolve phase).
		if registry != nil {
			if p, exists := registry.Get(step.Provider); exists {
				desc := p.Descriptor()
				if schema, ok := desc.OutputSchemas[provider.CapabilityFrom]; ok && schema != nil && len(schema.Properties) > 0 {
					fields := make(map[string]bool, len(schema.Properties))
					for fieldName := range schema.Properties {
						fields[fieldName] = true
					}
					shapes[i] = sourceShape{isStructured: true, fields: fields}
					hasStructured = true
					continue
				}
			}
		}

		// If we can't determine the shape, assume it might be structured
		// but don't flag — we only flag when we're confident about a mismatch.
		shapes[i] = sourceShape{isStructured: true}
		hasStructured = true
	}

	// Only proceed if the resolve chain has both structured and non-structured sources.
	if !hasStructured || !hasNonStructured {
		return
	}

	// Collect all known fields from structured providers.
	structuredFields := make(map[string]bool)
	for _, s := range shapes {
		if s.isStructured {
			for f := range s.fields {
				structuredFields[f] = true
			}
		}
	}

	// If we couldn't determine specific fields, fall back to well-known HTTP fields.
	if len(structuredFields) == 0 {
		structuredFields = map[string]bool{
			"body":       true,
			"statusCode": true,
			"headers":    true,
		}
	}

	// Scan transform steps for __self.<field> access without a when guard.
	for i, step := range res.Transform.With {
		stepLocation := fmt.Sprintf("%s.transform.with[%d]", location, i)

		// Skip if the transform step has a when guard.
		if isNonTrivialGuard(step.When) {
			continue
		}

		// Scan all inputs for __self.<field> references.
		for _, val := range step.Inputs {
			if val == nil {
				continue
			}

			var exprText string
			if val.Expr != nil {
				exprText = string(*val.Expr)
			} else if val.Tmpl != nil {
				exprText = string(*val.Tmpl)
			} else if s, ok := val.Literal.(string); ok {
				exprText = s
			}
			if exprText == "" {
				continue
			}

			for field := range structuredFields {
				pattern := "__self." + field
				if strings.Contains(exprText, pattern) {
					result.addFinding(SeverityWarning, "provider", stepLocation,
						fmt.Sprintf("transform accesses '__self.%s' but the resolve chain includes a fallback that produces a different shape — add a 'when' condition to guard the transform", field),
						fmt.Sprintf("Add a when guard, e.g.: when: { expr: \"type(__self) == map_type && has(__self.%s)\" }", field),
						"transform-shape-mismatch")
					return // One finding per resolver is sufficient.
				}
			}
		}
	}
}

// isNonTrivialGuard reports whether a when condition is a meaningful guard, i.e.
// it has a non-empty CEL expression that is not the literal "true". Such a guard
// is assumed to protect downstream shape-specific access.
func isNonTrivialGuard(c *resolver.Condition) bool {
	if c == nil || c.Expr == nil {
		return false
	}
	expr := strings.TrimSpace(string(*c.Expr))
	return expr != "" && expr != "true"
}

// lintResolverDependencies reports explicit dependsOn entries that cannot
// reference a real resolver: an undefined target, an empty entry, or a
// self-reference. These are structural errors that would otherwise abort the
// load; reporting them as findings lets a single lint pass surface every
// problem instead of failing on the first one ("onion peeling").
func lintResolverDependencies(sol *solution.Solution, result *Result) {
	if sol.Spec.Resolvers == nil {
		return
	}

	// Build the set of defined resolver names once. A null resolver value is
	// not a valid dependsOn target (strict validation rejects it and execution
	// fails), so it does not count as "defined" for dependency resolution — a
	// dependsOn reference to it is reported as undefined below.
	defined := make(map[string]bool, len(sol.Spec.Resolvers))
	for name, res := range sol.Spec.Resolvers {
		defined[name] = res != nil
	}

	// Iterate in sorted order so findings are emitted deterministically.
	names := make([]string, 0, len(sol.Spec.Resolvers))
	for name := range sol.Spec.Resolvers {
		names = append(names, name)
	}
	sort.Strings(names)

	for _, name := range names {
		res := sol.Spec.Resolvers[name]
		if res == nil {
			continue
		}
		location := fmt.Sprintf("resolvers.%s.dependsOn", name)
		for _, dep := range res.DependsOn {
			switch {
			case dep == "":
				result.addFinding(SeverityError, "dependency", location,
					fmt.Sprintf("resolver %q has an empty dependsOn entry", name),
					"Remove the empty entry or replace it with a valid resolver name",
					"resolver-undefined-dependency")
			case dep == name:
				result.addFinding(SeverityError, "dependency", location,
					fmt.Sprintf("resolver %q cannot depend on itself", name),
					"Remove the self-reference from dependsOn",
					"resolver-undefined-dependency")
			case !defined[dep]:
				result.addFinding(SeverityError, "dependency", location,
					fmt.Sprintf("resolver %q has a dependsOn reference to undefined resolver %q", name, dep),
					fmt.Sprintf("Define a resolver named %q or fix the typo in dependsOn", dep),
					"resolver-undefined-dependency")
			}
		}
	}
}

// lintResolverCycles checks for circular dependencies in the resolver dependency graph.
// Only resolution-phase references (resolve/transform/when) form edges; deferred
// cross-resolver validation references are excluded by ExtractDependencies and
// therefore never reported here as cycles.
func lintResolverCycles(sol *solution.Solution, result *Result, registry providerLookup) {
	if sol.Spec.Resolvers == nil {
		return
	}

	var lookup resolver.DescriptorLookup
	if registry != nil {
		lookup = registry.DescriptorLookup()
	}

	// Build the dependency map for all resolvers.
	deps := make(map[string][]string, len(sol.Spec.Resolvers))
	for name, res := range sol.Spec.Resolvers {
		if res == nil {
			continue
		}
		deps[name] = resolver.ExtractDependencies(res, lookup)
	}

	// Detect cycles using DFS-based cycle detection. Any cycle found is a genuine
	// resolve/transform ordering cycle; validation references cannot contribute.
	cycles := findResolverCycles(deps)
	for _, cycle := range cycles {
		location := fmt.Sprintf("resolvers.%s", cycle[0])
		cycleStr := strings.Join(cycle, " → ")

		result.addFinding(SeverityError, "dependency", location,
			fmt.Sprintf("circular dependency detected: %s", cycleStr),
			"Break the cycle by reordering dependencies or removing unnecessary references",
			"resolver-cycle")
	}
}

// lintDeferredValidation emits an advisory finding for each resolver that has a
// cross-resolver (deferred) validation rule. Deferred rules run after all
// resolvers resolve and therefore cannot fail fast, so authors are guided to
// keep cheap self-only checks (required/regex) as separate inline rules to
// preserve early feedback.
func lintDeferredValidation(sol *solution.Solution, result *Result, registry providerLookup) {
	if sol.Spec.Resolvers == nil {
		return
	}

	var lookup resolver.DescriptorLookup
	if registry != nil {
		lookup = registry.DescriptorLookup()
	}

	for _, res := range sol.Spec.ResolversToSlice() {
		if res == nil || res.Validate == nil {
			continue
		}
		part := resolver.PartitionValidatePhase(res, lookup)
		if !part.HasDeferred() {
			continue
		}
		location := fmt.Sprintf("resolvers.%s.validate", res.Name)
		result.addFinding(SeverityInfo, "structure", location,
			fmt.Sprintf("resolver %q has a cross-resolver validation rule that runs in the deferred phase; it cannot fail fast", res.Name),
			"Keep cheap self-only checks (required/regex) as separate inline validation rules so they still fail fast; deferred rules run after all resolvers resolve",
			"deferred-validation-not-fail-fast")
	}
}

// lintTemplateAccessors reports root-level Go template accessors ({{ .field }}
// or {{ ._.name }}) in resolve or transform steps that cannot resolve to any
// known resolver, data-input key, or forEach alias. Such accessors render empty
// at runtime (missingkey default) rather than failing, so they are surfaced here
// as likely typos. Steps whose data input has a dynamic (non-statically-known)
// key set are not flagged for bare {{ .field }} accessors, avoiding false
// positives when the root is populated at runtime.
func lintTemplateAccessors(sol *solution.Solution, result *Result) {
	if sol.Spec.Resolvers == nil {
		return
	}
	resolvers := sol.Spec.ResolversToSlice()
	for _, acc := range resolver.UnresolvedTemplateAccessors(resolvers) {
		location := fmt.Sprintf("resolvers.%s.%s", acc.Resolver, acc.Step)
		result.addFinding(SeverityWarning, "template", location,
			fmt.Sprintf("Go template references root accessor %q but no resolver, data key, or forEach alias with that name is in scope — it renders empty at runtime", acc.Name),
			fmt.Sprintf("Fix the typo, add a resolver or dependsOn named %q, or provide it via a data input", acc.Name),
			"template-unknown-accessor")
	}
}

// findResolverCycles detects all unique cycles in a dependency graph using DFS.
// Returns a list of cycles, where each cycle is a list of resolver names
// ending with the name that closes the cycle.
func findResolverCycles(deps map[string][]string) [][]string {
	const (
		white = 0 // not visited
		gray  = 1 // in current path
		black = 2 // fully processed
	)

	color := make(map[string]int, len(deps))
	path := make([]string, 0)
	var cycles [][]string
	reported := make(map[string]bool) // deduplicate cycles by canonical signature

	var dfs func(node string)
	dfs = func(node string) {
		color[node] = gray
		path = append(path, node)

		for _, dep := range deps[node] {
			if color[dep] == gray {
				// Found a cycle: extract it from the path.
				cycleStart := -1
				for i, n := range path {
					if n == dep {
						cycleStart = i
						break
					}
				}
				if cycleStart >= 0 {
					cycle := make([]string, len(path)-cycleStart+1)
					copy(cycle, path[cycleStart:])
					cycle[len(cycle)-1] = dep // close the cycle

					// Deduplicate using a canonical signature derived from the
					// whole cycle path so distinct cycles that share the same
					// smallest node (e.g. a->b->a and a->c->a) are both reported.
					key := canonicalCycleKey(cycle)
					if !reported[key] {
						reported[key] = true
						cycles = append(cycles, cycle)
					}
				}
			} else if color[dep] == white {
				dfs(dep)
			}
		}

		path = path[:len(path)-1]
		color[node] = black
	}

	for node := range deps {
		if color[node] == white {
			dfs(node)
		}
	}

	return cycles
}

// canonicalCycleKey builds a rotation-invariant signature for a cycle so that
// the same directed cycle discovered from different start nodes deduplicates,
// while genuinely distinct cycles (even those sharing their smallest node)
// produce different keys. The input cycle is expected to end with the node that
// closes it (i.e. cycle[len-1] == cycle[0]); that closing duplicate is dropped
// before rotating the remaining nodes to start at the lexicographically
// smallest member.
func canonicalCycleKey(cycle []string) string {
	nodes := cycle
	if len(nodes) > 1 && nodes[0] == nodes[len(nodes)-1] {
		nodes = nodes[:len(nodes)-1]
	}
	if len(nodes) == 0 {
		return ""
	}

	start := 0
	for i := 1; i < len(nodes); i++ {
		if nodes[i] < nodes[start] {
			start = i
		}
	}

	rotated := make([]string, 0, len(nodes))
	for i := 0; i < len(nodes); i++ {
		rotated = append(rotated, nodes[(start+i)%len(nodes)])
	}
	return strings.Join(rotated, "\x00")
}

func lintWorkflow(sol *solution.Solution, result *Result, registry providerLookup) {
	if sol.Spec.Workflow == nil {
		return
	}

	workflow := sol.Spec.Workflow
	declaredFuncs := declaredFunctionNames(sol)

	lintDefaultOutputDir(sol, result, declaredFuncs)
	lintMissingDefaultOutputDir(sol, result)
	lintRedundantOutputDirVar(sol, result)

	if len(workflow.Env) > 0 {
		lintValueRefMap(workflow.Env, "workflow.env", result, declaredFuncs)
	}

	if len(workflow.Outputs) > 0 {
		lintWorkflowOutputs(workflow.Outputs, result, declaredFuncs)
	}

	if len(workflow.Actions) == 0 && len(workflow.Finally) == 0 {
		if len(workflow.Outputs) == 0 {
			result.addFinding(SeverityWarning, "structure", "workflow",
				"workflow defined but contains no actions",
				"Add actions or remove the empty workflow section",
				"empty-workflow")
		}
		validateWorkflowStructure(workflow, registry, result)
		return
	}

	if len(workflow.Actions) == 0 && len(workflow.Finally) > 0 {
		result.addFinding(SeverityInfo, "structure", "workflow",
			"finally section exists but no regular actions defined",
			"Consider whether finally actions are needed without regular actions",
			"unused-finally")
	}

	if workflowAllActionsExplicit(workflow) {
		filePath := solutionFilePath(sol, result.File)
		if len(sol.Bundle.Include) > 0 || (filePath != "" && filePath != "-" && !isTaskActionFile(filePath)) {
			result.addFinding(SeverityWarning, "workflow", "workflow.actions",
				"every action in workflow.actions sets explicit: true; a bare 'run solution' invocation will execute zero actions",
				"Omit explicit: true on at least one default workflow action, or name repo task-runner files actions.yaml",
				"no-default-action")
		}
	}

	actionNames := make(map[string]bool)
	for name := range workflow.Actions {
		actionNames[name] = true
	}
	finallyNames := make(map[string]bool)
	for name := range workflow.Finally {
		finallyNames[name] = true
	}

	// Computed once and reused for every action below (see lintResolvers).
	referencedActions := action.ReferencedActionNames(workflow)

	for name, act := range workflow.Actions {
		location := fmt.Sprintf("workflow.actions.%s", name)
		lintAction(act, location, actionNames, result, declaredFuncs)

		if act != nil && act.Internal && act.Explicit && !referencedActions[name] {
			result.addFinding(SeverityWarning, "workflow", location,
				fmt.Sprintf("action '%s' sets both internal: true and explicit: true, and is not reachable from any default or public workflow action via dependsOn or __actions", name),
				"Reference the action via dependsOn or __actions from a reachable workflow action, clear explicit: true or internal: true, or remove the unused action",
				"unused-internal-action")
		}
	}

	for name, act := range workflow.Finally {
		location := fmt.Sprintf("workflow.finally.%s", name)
		lintAction(act, location, finallyNames, result, declaredFuncs)

		if act == nil {
			continue
		}

		if act.ForEach != nil {
			result.addFinding(SeverityError, "validation", location,
				"forEach not allowed in finally actions",
				"Move the action to workflow.actions or remove forEach",
				"finally-with-foreach")
		}

		if act.Explicit {
			result.addFinding(SeverityWarning, "workflow", location,
				"explicit: true has no effect on finally actions",
				"Remove explicit: true or move the action to workflow.actions",
				"explicit-on-finally")
		}

		if act.Internal {
			result.addFinding(SeverityWarning, "workflow", location,
				"internal: true has no effect on finally actions",
				"Remove internal: true or move the action to workflow.actions",
				"internal-on-finally")
		}
	}

	// Validate workflow structure (circular deps, workflow.env, etc.)
	validateWorkflowStructure(workflow, registry, result)
}

func lintResolverPhaseVars(sol *solution.Solution, result *Result) {
	if sol == nil || len(sol.Spec.Resolvers) == 0 {
		return
	}
	_ = walk.Walk(sol, &walk.Visitor{
		ValueRef: func(path string, vr *spec.ValueRef) error {
			if !strings.HasPrefix(path, "spec.resolvers.") || vr == nil {
				return nil
			}
			if vr.ReferencesVariable(celexp.VarOutputDir) {
				location := strings.TrimPrefix(path, "spec.")
				result.addFinding(SeverityError, "expression", location,
					fmt.Sprintf("%s is only available in action and workflow output phases, not in resolvers", celexp.VarOutputDir),
					"Use __cwd in resolvers to inspect the caller's working directory",
					"invalid-expression")
			}
			return nil
		},
		Condition: func(path, _ string, expr *celexp.Expression) error {
			if !strings.HasPrefix(path, "spec.resolvers.") || expr == nil {
				return nil
			}
			if (&spec.ValueRef{Expr: expr}).ReferencesVariable(celexp.VarOutputDir) {
				location := strings.TrimPrefix(path, "spec.")
				result.addFinding(SeverityError, "expression", location,
					fmt.Sprintf("%s is only available in action and workflow output phases, not in resolvers", celexp.VarOutputDir),
					"Use __cwd in resolvers to inspect the caller's working directory",
					"invalid-expression")
			}
			return nil
		},
	})
}

func lintDefaultOutputDir(sol *solution.Solution, result *Result, declaredFuncs []string) {
	if sol == nil || sol.Spec.Workflow == nil || sol.Spec.Workflow.DefaultOutputDir == nil {
		return
	}
	vr := sol.Spec.Workflow.DefaultOutputDir
	const loc = "workflow.defaultOutputDir"

	lintSingleValueRef(vr, loc, result, declaredFuncs)

	if vr.ReferencesVariable(celexp.VarOutputDir) {
		result.addFinding(SeverityError, "expression", loc,
			fmt.Sprintf("workflow.defaultOutputDir cannot reference %s (evaluated before the output directory is resolved)", celexp.VarOutputDir),
			"Use a relative path literal, resolver reference, or expression relative to the working directory",
			"invalid-expression")
	}

	if err := execute.ValidateDefaultOutputDir(sol, sol.Spec.Workflow); err != nil {
		result.addFinding(SeverityError, "workflow", loc,
			err.Error(),
			"Set spec.workflow.defaultOutputDir to a non-sensitive relative folder name or '.' (never embed secrets or sensitive resolvers in directory names)",
			"invalid-default-output-dir")
		return
	}

	if vr.Expr != nil || vr.Tmpl != nil || vr.Resolver != nil || vr.Secret != nil || vr.Token != nil {
		return
	}
	if vr.Literal == nil {
		result.addFinding(SeverityError, "workflow", loc,
			"workflow.defaultOutputDir cannot be empty or null",
			"Set workflow.defaultOutputDir to a relative folder name (e.g. ./output) or '.'",
			"invalid-default-output-dir")
		return
	}

	strVal, ok := vr.Literal.(string)
	if !ok {
		result.addFinding(SeverityError, "workflow", loc,
			fmt.Sprintf("workflow.defaultOutputDir must be a string, got %T", vr.Literal),
			"Set workflow.defaultOutputDir to a relative folder name (e.g. ./output) or '.'",
			"invalid-default-output-dir")
		return
	}

	trimmed := strings.TrimSpace(strVal)
	switch {
	case trimmed == "":
		result.addFinding(SeverityError, "workflow", loc,
			"workflow.defaultOutputDir cannot be empty or whitespace",
			"Set workflow.defaultOutputDir to a relative folder name (e.g. ./output) or '.'",
			"invalid-default-output-dir")
	case strings.HasPrefix(trimmed, "~"):
		result.addFinding(SeverityError, "workflow", loc,
			fmt.Sprintf("workflow.defaultOutputDir %q cannot use '~' home expansion", strVal),
			"Set workflow.defaultOutputDir to a relative path within the working directory (users can still pass --output-dir ~/...)",
			"invalid-default-output-dir")
	case filepath.IsAbs(trimmed) || scafpath.HasWindowsDrivePrefix(trimmed) || strings.HasPrefix(trimmed, "/") || strings.HasPrefix(trimmed, "\\"):
		result.addFinding(SeverityError, "workflow", loc,
			fmt.Sprintf("workflow.defaultOutputDir %q must be a relative path within the working directory", strVal),
			"Use a relative path (e.g. ./output) or '.' instead of an absolute path",
			"invalid-default-output-dir")
	default:
		slashNorm := strings.ReplaceAll(trimmed, "\\", "/")
		if slices.Contains(strings.Split(slashNorm, "/"), "..") || !filepath.IsLocal(filepath.Clean(filepath.FromSlash(slashNorm))) {
			result.addFinding(SeverityError, "workflow", loc,
				fmt.Sprintf("workflow.defaultOutputDir %q cannot contain '..' parent directory traversal", strVal),
				"Use '.' or a relative subfolder inside the working directory",
				"invalid-default-output-dir")
		}
	}
}

func lintMissingDefaultOutputDir(sol *solution.Solution, result *Result) {
	if sol == nil || sol.Spec.Workflow == nil || sol.Spec.Workflow.DefaultOutputDir != nil {
		return
	}
	if isTaskActionFile(solutionFilePath(sol, result.File)) {
		return
	}

	checkSection := func(actions map[string]*action.Action) bool {
		names := make([]string, 0, len(actions))
		for name := range actions {
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			act := actions[name]
			if act == nil {
				continue
			}
			provName, inputs := effectiveActionProviderInputs(sol, act)
			if provName != "file" {
				continue
			}
			opRef := inputs["operation"]
			if opRef == nil {
				continue
			}
			if op, ok := opRef.Literal.(string); ok && op == "write-tree" {
				return true
			}
		}
		return false
	}

	if checkSection(sol.Spec.Workflow.Actions) || checkSection(sol.Spec.Workflow.Finally) {
		result.addFinding(SeverityWarning, "workflow", "workflow",
			"solution uses file 'write-tree' without setting spec.workflow.defaultOutputDir",
			"Set spec.workflow.defaultOutputDir (e.g. defaultOutputDir: ./output) with basePath: ., or set defaultOutputDir: . to opt into writing directly to the working directory",
			"missing-default-output-dir")
	}
}

func lintRedundantOutputDirVar(sol *solution.Solution, result *Result) {
	if sol == nil {
		return
	}

	checkInputs := func(baseLoc, provName string, inputs map[string]*spec.ValueRef) {
		if provName != "file" && provName != "directory" {
			return
		}
		for _, key := range []string{"path", "basePath"} {
			vr := inputs[key]
			if vr == nil {
				continue
			}
			if valueRefOutputsVar(vr, celexp.VarOutputDir) {
				result.addFinding(SeverityWarning, "workflow", fmt.Sprintf("%s.inputs.%s", baseLoc, key),
					fmt.Sprintf("%s action %q references %s unnecessarily; %s paths already resolve relative to the effective output directory and %s is empty on the API server", provName, key, celexp.VarOutputDir, provName, celexp.VarOutputDir),
					fmt.Sprintf("Use a relative path or '.' directly in %q instead of prepending %s", key, celexp.VarOutputDir),
					"redundant-output-dir-var")
			}
		}
	}

	if sol.Spec.Workflow != nil {
		for _, sec := range []struct {
			name    string
			actions map[string]*action.Action
		}{
			{"actions", sol.Spec.Workflow.Actions},
			{"finally", sol.Spec.Workflow.Finally},
		} {
			names := make([]string, 0, len(sec.actions))
			for name := range sec.actions {
				names = append(names, name)
			}
			sort.Strings(names)
			for _, name := range names {
				act := sec.actions[name]
				if act == nil {
					continue
				}
				provName := act.Provider
				if provName == "" && act.Call != "" && sol.Spec.Calls != nil {
					if c := sol.Spec.Calls[act.Call]; c != nil {
						provName = c.Provider
					}
				}
				checkInputs(fmt.Sprintf("workflow.%s.%s", sec.name, name), provName, act.Inputs)
			}
		}
	}

	if len(sol.Spec.Calls) > 0 {
		for _, callName := range sortedCallDefNames(sol.Spec.Calls) {
			c := sol.Spec.Calls[callName]
			if c == nil {
				continue
			}
			checkInputs("calls."+callName, c.Provider, c.Inputs)
		}
	}
}

func effectiveActionProviderInputs(sol *solution.Solution, act *action.Action) (string, map[string]*spec.ValueRef) {
	if act == nil {
		return "", nil
	}
	if act.Provider != "" {
		return act.Provider, act.Inputs
	}
	if act.Call != "" && sol != nil && sol.Spec.Calls != nil {
		if c := sol.Spec.Calls[act.Call]; c != nil {
			return c.Provider, c.Inputs
		}
	}
	return "", act.Inputs
}

func valueRefOutputsVar(vr *spec.ValueRef, varName string) bool {
	if vr == nil || !vr.ReferencesVariable(varName) {
		return false
	}
	if vr.Expr != nil {
		ast, err := parseCELForLint(string(*vr.Expr))
		if err != nil {
			return false
		}
		parsedExpr, err := cel.AstToParsedExpr(ast)
		if err != nil {
			return false
		}
		return celExprOutputsVar(parsedExpr.GetExpr(), map[string]bool{varName: true})
	}
	if vr.Tmpl != nil {
		return goTemplateOutputsVar(string(*vr.Tmpl), varName)
	}
	return true
}

func celExprOutputsVar(expr *exprpb.Expr, tainted map[string]bool) bool {
	if expr == nil {
		return false
	}
	switch k := expr.GetExprKind().(type) {
	case *exprpb.Expr_IdentExpr:
		return tainted[k.IdentExpr.GetName()]
	case *exprpb.Expr_CallExpr:
		fn, args := k.CallExpr.GetFunction(), k.CallExpr.GetArgs()
		if fn == operators.Conditional {
			return slices.ContainsFunc(args[min(1, len(args)):], func(a *exprpb.Expr) bool { return celExprOutputsVar(a, tainted) })
		}
		switch fn {
		case operators.LogicalNot, operators.LogicalAnd, operators.LogicalOr,
			operators.Equals, operators.NotEquals, operators.Less, operators.LessEquals,
			operators.Greater, operators.GreaterEquals, operators.In,
			"endsWith", "startsWith", "contains", "matches", "size", "indexOf", "lastIndexOf":
			return false
		}
		return celExprOutputsVar(k.CallExpr.GetTarget(), tainted) ||
			slices.ContainsFunc(args, func(a *exprpb.Expr) bool { return celExprOutputsVar(a, tainted) })
	case *exprpb.Expr_ComprehensionExpr:
		comp := k.ComprehensionExpr
		next := tainted
		if v := comp.GetAccuVar(); v != "" && celExprOutputsVar(comp.GetAccuInit(), tainted) {
			next = maps.Clone(tainted)
			next[v] = true
		}
		return celExprOutputsVar(comp.GetLoopStep(), next) || celExprOutputsVar(comp.GetResult(), next)
	default:
		return false
	}
}

func goTemplateOutputsVar(tmplContent, varName string) bool {
	t := parse.New("lint")
	t.Mode = parse.SkipFuncCheck
	treeSet := make(map[string]*parse.Tree)
	if _, err := t.Parse(tmplContent, gotmpl.DefaultLeftDelim, gotmpl.DefaultRightDelim, treeSet); err != nil {
		return false
	}
	for _, tree := range treeSet {
		if tree != nil && tmplNodeOutputsVar(tree.Root, varName, false, make(map[string]bool)) {
			return true
		}
	}
	return false
}

func tmplNodeOutputsVar(node parse.Node, varName string, dotIsVar bool, vars map[string]bool) bool {
	switch n := node.(type) {
	case *parse.ListNode:
		return n != nil && slices.ContainsFunc(n.Nodes, func(c parse.Node) bool { return tmplNodeOutputsVar(c, varName, dotIsVar, vars) })
	case *parse.IfNode:
		return tmplNodeOutputsVar(n.List, varName, dotIsVar, maps.Clone(vars)) || tmplNodeOutputsVar(n.ElseList, varName, dotIsVar, maps.Clone(vars))
	case *parse.RangeNode:
		return tmplNodeOutputsVar(n.List, varName, false, maps.Clone(vars)) || tmplNodeOutputsVar(n.ElseList, varName, dotIsVar, maps.Clone(vars))
	case *parse.WithNode:
		withDot := tmplPipeOutputsVar(n.Pipe, varName, dotIsVar, vars)
		return tmplNodeOutputsVar(n.List, varName, withDot, maps.Clone(vars)) || tmplNodeOutputsVar(n.ElseList, varName, dotIsVar, maps.Clone(vars))
	case *parse.ActionNode:
		if n.Pipe == nil {
			return false
		}
		if len(n.Pipe.Decl) > 0 {
			tainted := tmplPipeOutputsVar(n.Pipe, varName, dotIsVar, vars)
			for _, d := range n.Pipe.Decl {
				if len(d.Ident) > 0 {
					vars[d.Ident[0]] = tainted
				}
			}
			return false
		}
		return tmplPipeOutputsVar(n.Pipe, varName, dotIsVar, vars)
	default:
		return false
	}
}

func tmplPipeOutputsVar(pipe *parse.PipeNode, varName string, dotIsVar bool, vars map[string]bool) bool {
	if pipe == nil || len(pipe.Cmds) == 0 {
		return false
	}
	pipeTainted := false
	for _, cmd := range pipe.Cmds {
		if cmd == nil {
			continue
		}
		cmdTainted := pipeTainted || tmplCmdArgsHaveVar(cmd, varName, dotIsVar, vars)
		if len(cmd.Args) > 0 {
			if ident, ok := cmd.Args[0].(*parse.IdentifierNode); ok {
				switch ident.Ident {
				case "eq", "ne", "lt", "le", "gt", "ge", "not", "len", "hasPrefix", "hasSuffix", "contains":
					pipeTainted = false
					continue
				}
			}
		}
		pipeTainted = cmdTainted
	}
	return pipeTainted
}

func tmplCmdArgsHaveVar(cmd *parse.CommandNode, varName string, dotIsVar bool, vars map[string]bool) bool {
	for _, arg := range cmd.Args {
		switch a := arg.(type) {
		case *parse.FieldNode:
			if len(a.Ident) > 0 && a.Ident[0] == varName {
				return true
			}
		case *parse.DotNode:
			if dotIsVar {
				return true
			}
		case *parse.VariableNode:
			if len(a.Ident) > 0 && vars[a.Ident[0]] {
				return true
			}
			if len(a.Ident) > 1 && a.Ident[0] == "$" && a.Ident[1] == varName {
				return true
			}
		case *parse.PipeNode:
			if tmplPipeOutputsVar(a, varName, dotIsVar, vars) {
				return true
			}
		}
	}
	return false
}

func validateWorkflowStructure(workflow *action.Workflow, registry providerLookup, result *Result) {
	adapter := &registryAdapter{registry: registry}
	if err := action.ValidateWorkflow(workflow, adapter); err != nil {
		aggErr := &action.AggregatedValidationError{}
		if errors.As(err, &aggErr) {
			for _, valErr := range aggErr.Errors {
				if valErr != nil && valErr.Field == "defaultOutputDir" && valErr.Message == action.ErrMsgDefaultOutputDirSensitive {
					// Already surfaced as invalid-default-output-dir with fix guidance by lintDefaultOutputDir.
					continue
				}
				location := formatWorkflowValidationLocation(valErr)
				result.addFinding(SeverityError, "validation", location, valErr.Message, "", "workflow-validation")
			}
		} else {
			result.addFinding(SeverityError, "validation", "workflow", err.Error(), "", "workflow-validation")
		}
	}
}

func formatWorkflowValidationLocation(valErr *action.ValidationError) string {
	if valErr == nil {
		return "workflow"
	}
	if valErr.Section != "" && valErr.ActionName != "" {
		return fmt.Sprintf("workflow.%s.%s", valErr.Section, valErr.ActionName)
	}
	parts := []string{"workflow"}
	if valErr.Section != "" {
		parts = append(parts, valErr.Section)
	}
	if valErr.ActionName != "" {
		parts = append(parts, valErr.ActionName)
	}
	if valErr.Field != "" {
		parts = append(parts, valErr.Field)
	}
	return strings.Join(parts, ".")
}

// descriptorOnlyProvider adapts a cached provider.Descriptor to
// provider.Provider so schema- and operation-based lint rules inspect offline
// plugin metadata without spawning a plugin process.
type descriptorOnlyProvider struct {
	desc *provider.Descriptor
}

func (p *descriptorOnlyProvider) Descriptor() *provider.Descriptor {
	return p.desc
}

func (p *descriptorOnlyProvider) Execute(context.Context, any) (*provider.Output, error) {
	return nil, errors.New("offline descriptor-only provider cannot execute")
}

// knownNamesRegistry wraps a providerLookup and adds a set of provider names
// known to resolve at runtime. Has() returns true for those names even if the
// underlying registry does not have them; Get() and DescriptorLookup()
// consult the inner registry first and fall back to offline cached descriptors.
type knownNamesRegistry struct {
	inner   providerLookup
	known   map[string]bool
	offline map[string]provider.Provider
}

func (r *knownNamesRegistry) Get(name string) (provider.Provider, bool) {
	if p, ok := r.inner.Get(name); ok {
		return p, true
	}
	if p, ok := r.offline[name]; ok {
		return p, true
	}
	return nil, false
}

func (r *knownNamesRegistry) Has(name string) bool {
	if r.inner.Has(name) || r.known[name] {
		return true
	}
	_, ok := r.offline[name]
	return ok
}

func (r *knownNamesRegistry) DescriptorLookup() provider.DescriptorLookup {
	innerLookup := r.inner.DescriptorLookup()
	if len(r.offline) == 0 {
		return innerLookup
	}
	return func(name string) *provider.Descriptor {
		if innerLookup != nil {
			if desc := innerLookup(name); desc != nil {
				return desc
			}
		}
		if p, ok := r.offline[name]; ok && p != nil {
			return p.Descriptor()
		}
		return nil
	}
}

func solutionProviderRegistry(ctx context.Context, registry providerLookup, sol *solution.Solution, o options) providerLookup {
	known := declaredProviderNames(sol)
	for _, name := range o.official.Names() {
		known[name] = true
	}

	var offline map[string]provider.Provider
	if o.offlineDescriptors != nil && sol != nil {
		declaredDeps := make(map[string]solution.PluginDependency)
		for _, p := range sol.Bundle.Plugins {
			if (p.Kind == "" || p.Kind == solution.PluginKindProvider) && p.LocalName() != "" {
				declaredDeps[p.LocalName()] = p
			}
		}
		for _, name := range sol.ReferencedProviderNames() {
			if name == "" {
				continue
			}
			if _, hasImpl := registry.Get(name); hasImpl {
				continue
			}
			var (
				dep    solution.PluginDependency
				hasDep bool
			)
			if d, declared := declaredDeps[name]; declared {
				dep, hasDep = d, true
			} else if !o.strict {
				if offProv, avail := o.official.Lookup(name); avail == official.Available {
					dep, hasDep = offProv.ToPluginDependency(), true
				}
			}
			if !hasDep {
				continue
			}
			if desc := o.offlineDescriptors(ctx, dep); desc != nil {
				if offline == nil {
					offline = make(map[string]provider.Provider)
				}
				offline[name] = &descriptorOnlyProvider{desc: desc}
			}
		}
	}

	if len(known) == 0 && len(offline) == 0 {
		return registry
	}
	return &knownNamesRegistry{inner: registry, known: known, offline: offline}
}

// declaredProviderNames returns the local names of the provider entries in
// sol.Bundle.Plugins.
func declaredProviderNames(sol *solution.Solution) map[string]bool {
	declared := make(map[string]bool)
	for _, p := range sol.Bundle.Plugins {
		if (p.Kind == "" || p.Kind == solution.PluginKindProvider) && p.LocalName() != "" {
			declared[p.LocalName()] = true
		}
	}
	return declared
}

// lintProviderReferences reports every resolver step and action whose provider
// is not available: not registered (built in), not an official provider, and
// not declared in bundle.plugins. Under strict (mirroring 'run --strict') an
// undeclared official provider is reported too. The decision is
// providerdeps.Classifier, shared with providerdeps.Effective, over an
// official view with no machine settings applied: where a declared provider
// resolves from, and whether this machine disables official providers or the
// official catalog, are runtime concerns. registered is the caller's
// registry, without the runtime-known names. One finding is emitted per
// reference so each carries its own source position; the fix text is a
// paste-ready bundle.plugins snippet.
func lintProviderReferences(sol *solution.Solution, result *Result, registered providerLookup, o options) {
	classifier := providerdeps.NewClassifier(sol,
		providerdeps.WithHostProvided(registered.Has),
		providerdeps.WithOfficial(o.official),
		providerdeps.WithStrict(o.strict),
	)
	// reportUnknown controls whether a name that is neither host-provided,
	// official, nor declared is reported here. The state rules report an
	// unknown state provider under their own rule names, so state references
	// are classified only for the strict case.
	check := func(path, name string, reportUnknown bool) {
		if name == "" {
			return
		}
		location := strings.TrimPrefix(path, "spec.")
		class := classifier.Classify(name)
		snippet := providerdeps.PluginsSnippet([]solution.PluginDependency{class.Suggestion()})
		switch class.Kind {
		case providerdeps.KindUnknown:
			if !reportUnknown {
				return
			}
			result.addFinding(SeverityError, "provider", location,
				fmt.Sprintf("provider '%s' is not built in, not an official provider, and not declared in bundle.plugins", name),
				"Check spelling, or declare it in bundle.plugins (source.registry is optional; set it to pin the catalog):\n"+
					snippet,
				"missing-provider")
		case providerdeps.KindStrictUndeclared:
			result.addFinding(SeverityError, "provider", location,
				fmt.Sprintf("strict mode: official provider '%s' must be declared in bundle.plugins", name),
				"Declare it in bundle.plugins:\n"+snippet,
				"missing-provider")
		case providerdeps.KindHost, providerdeps.KindDeclared, providerdeps.KindImplicit,
			providerdeps.KindProvidersDisabled, providerdeps.KindCatalogDisabled:
			// Available. The disabled kinds cannot occur: lint applies no
			// machine settings.
		}
	}
	_ = walk.Walk(sol, &walk.Visitor{
		ProviderSource: func(path string, ps *resolver.ProviderSource) error {
			check(path, ps.Provider, true)
			return nil
		},
		ProviderTransform: func(path string, pt *resolver.ProviderTransform) error {
			check(path, pt.Provider, true)
			return nil
		},
		ProviderValidation: func(path string, pv *resolver.ProviderValidation) error {
			check(path, pv.Provider, true)
			return nil
		},
		Action: func(path, _, _ string, act *action.Action) error {
			check(path, act.Provider, true)
			return nil
		},
	})
	// spec.calls definitions name one provider each and are not visited by
	// walk.Walk. They are real dependencies (ReferencedProviderNames includes
	// them), so classify them here rather than only failing at runtime.
	for _, name := range sortedCallDefNames(sol.Spec.Calls) {
		if c := sol.Spec.Calls[name]; c != nil {
			check("spec.calls."+name+".provider", c.Provider, true)
		}
	}
	// The state manager executes state.load/state.save providers around a run,
	// so they are dependencies too. Existence and capability are covered by the
	// state rules; classifying them here catches an official provider that
	// --strict requires to be declared.
	if sol.State != nil {
		if sol.State.Load != nil {
			check("state.load.provider", sol.State.Load.Provider, false)
		}
		for i, target := range sol.State.Save {
			check(fmt.Sprintf("state.save[%d].provider", i), target.Provider, false)
		}
	}
}

// isRepatriatedLocalBuiltin reports whether name is a local built-in provider
// commonly declared in legacy bundle.plugins blocks. Existing solutions emit
// SeverityInfo instead of SeverityWarning so validate --strict stays
// backward-compatible while nudging authors to remove redundant declarations.
func isRepatriatedLocalBuiltin(name string) bool {
	switch name {
	case "directory", "env", "git", "metadata", "secret", "sleep":
		return true
	default:
		return false
	}
}

// lintBundlePlugins reports when bundle.plugins entries reference built-in
// providers. Builtins are compiled into the binary and will be ignored at
// runtime, so declaring them in bundle.plugins is unnecessary. An entry
// without a source is valid: an official name resolves from the official
// catalog and any other name through the catalog chain.
func lintBundlePlugins(sol *solution.Solution, result *Result) {
	for i, p := range sol.Bundle.Plugins {
		if provider.IsBuiltinProviderDependency(string(p.PluginKind()), p.ArtifactName(), p.CatalogName(), p.HasBuilt(), p.HasRegistry()) {
			sev := SeverityWarning
			if isRepatriatedLocalBuiltin(p.ArtifactName()) {
				sev = SeverityInfo
			}
			result.addFinding(
				sev,
				"bundle",
				fmt.Sprintf("bundle.plugins[%d]", i),
				fmt.Sprintf("bundle.plugins entry %q is a builtin provider and will be ignored at runtime", p.LocalName()),
				"Remove this entry; builtin providers are always available without an explicit plugin declaration",
				"builtin-in-bundle-plugins",
			)
		}
	}
}

// registryAdapter adapts providerLookup to action.RegistryInterface
type registryAdapter struct {
	registry providerLookup
}

func (r *registryAdapter) Get(name string) (provider.Provider, bool) {
	p, ok := r.registry.Get(name)
	if ok {
		return p, true
	}
	// For providers known only by name (bundle.plugins), report as found
	// so workflow validation doesn't emit a duplicate missing-provider error.
	if r.registry.Has(name) {
		return nil, true
	}
	return nil, false
}

func (r *registryAdapter) Has(name string) bool {
	return r.registry.Has(name)
}

func lintAction(act *action.Action, location string, validDeps map[string]bool, result *Result, declaredFuncs []string) {
	if act.Description == "" {
		result.addFinding(SeverityInfo, "documentation", location,
			"action lacks description",
			"Add a description to document the action's purpose",
			"missing-description")
	}

	for _, dep := range act.DependsOn {
		if !validDeps[dep] {
			result.addFinding(SeverityError, "dependency", location,
				fmt.Sprintf("depends on non-existent action '%s'", dep),
				"Check the action name or add the missing action",
				"invalid-dependency")
		}
	}

	if act.Timeout != nil {
		timeout := act.Timeout.Duration
		if timeout > 10*time.Minute {
			result.addFinding(SeverityInfo, "performance", location,
				fmt.Sprintf("timeout of %s exceeds recommended 10 minute maximum", act.Timeout.String()),
				"Consider breaking into smaller actions or using async patterns",
				"long-timeout")
		}
	}

	lintExpressions(act.Inputs, location, result, declaredFuncs)
	lintForEachAliases(act.ForEach, location, result)

	if act.When != nil && act.When.Expr != nil {
		if err := validateCELSyntax(string(*act.When.Expr)); err != nil {
			result.addFinding(SeverityError, "expression", location+".when",
				fmt.Sprintf("invalid CEL expression: %v", err),
				"Fix the expression syntax",
				"invalid-expression")
		}
	}

	if act.ResultSchema != nil {
		lintResultSchema(act.ResultSchema, location+".resultSchema", result)
	}

	if act.Fingerprint != nil {
		if len(act.Sources) == 0 {
			result.addFinding(SeverityWarning, "workflow", location,
				"fingerprint block has no effect without sources",
				"Add sources patterns or remove the fingerprint block",
				"fingerprint-without-sources")
		}
		if !act.Fingerprint.Scope.IsValid() {
			result.addFinding(SeverityError, "workflow", location+".fingerprint.scope",
				fmt.Sprintf("unknown fingerprint scope %q", act.Fingerprint.Scope),
				"Use 'all' (check files and inputs) or 'files' (check files only)",
				"invalid-fingerprint-scope")
		}
	}
}

func lintForEachAliases(fe *spec.ForEachClause, stepLocation string, result *Result) {
	if fe == nil {
		return
	}
	if fe.Item != "" && (reservedNames[fe.Item] || spec.IsReservedForEachAlias(fe.Item)) {
		result.addFinding(SeverityError, "naming", stepLocation+".forEach.item",
			fmt.Sprintf("forEach item alias '%s' is reserved", fe.Item),
			"Choose a different alias that doesn't conflict with built-in variables",
			"reserved-name")
	}
	if fe.Index != "" && (reservedNames[fe.Index] || spec.IsReservedForEachAlias(fe.Index)) {
		result.addFinding(SeverityError, "naming", stepLocation+".forEach.index",
			fmt.Sprintf("forEach index alias '%s' is reserved", fe.Index),
			"Choose a different alias that doesn't conflict with built-in variables",
			"reserved-name")
	}
}

func lintResultSchema(schema *jsonschema.Schema, location string, result *Result) {
	// Validate the schema can be resolved (checks for valid $ref, etc.)
	_, err := schema.Resolve(nil)
	if err != nil {
		result.addFinding(SeverityError, "schema", location,
			fmt.Sprintf("invalid result schema: %v", err),
			"Fix the schema definition",
			"invalid-result-schema")
		return
	}

	// Warn if type is not specified (schema is too permissive)
	if schema.Type == "" && len(schema.Types) == 0 {
		result.addFinding(SeverityInfo, "schema", location,
			"result schema has no 'type' specified, which allows any value",
			"Consider adding a 'type' field to constrain the result",
			"permissive-result-schema")
	}

	// Validate required properties exist in properties
	for _, req := range schema.Required {
		if schema.Properties != nil {
			if _, exists := schema.Properties[req]; !exists {
				result.addFinding(SeverityError, "schema", location,
					fmt.Sprintf("required property '%s' not defined in properties", req),
					"Add the property definition or remove from required",
					"undefined-required-property")
			}
		}
	}

	// Lint nested properties
	for name, prop := range schema.Properties {
		lintResultSchema(prop, fmt.Sprintf("%s.properties.%s", location, name), result)
	}

	// Lint array items schema
	if schema.Items != nil {
		lintResultSchema(schema.Items, location+".items", result)
	}
}

// lintNilInputs checks for nil ValueRef entries in provider inputs, which
// typically result from dangling YAML keys with no value.
func lintNilInputs(inputs map[string]*spec.ValueRef, location string, result *Result) {
	for key, val := range inputs {
		if val == nil {
			inputLoc := fmt.Sprintf("%s.inputs.%s", location, key)
			result.addFinding(SeverityError, "provider", inputLoc,
				fmt.Sprintf("input '%s' has no value (dangling YAML key)", key),
				"Provide a value for the input or remove the key entirely",
				"nil-provider-input")
		}
	}
}

func lintWorkflowOutputs(outputs map[string]*action.WorkflowOutput, result *Result, declaredFuncs []string) {
	names := make([]string, 0, len(outputs))
	for name := range outputs {
		names = append(names, name)
	}
	sort.Strings(names)

	for _, name := range names {
		out := outputs[name]
		if out == nil || out.Value == nil {
			continue
		}
		loc := fmt.Sprintf("workflow.outputs.%s.value", name)
		lintSingleValueRef(out.Value, loc, result, declaredFuncs)
	}
}

func lintExpressions(inputs map[string]*spec.ValueRef, location string, result *Result, declaredFuncs []string) {
	lintValueRefMap(inputs, location+".inputs", result, declaredFuncs)
}

func lintValueRefMap(inputs map[string]*spec.ValueRef, mapLocation string, result *Result, declaredFuncs []string) {
	for key, val := range inputs {
		if val == nil {
			continue
		}

		inputLoc := fmt.Sprintf("%s.%s", mapLocation, key)
		lintSingleValueRef(val, inputLoc, result, declaredFuncs)
	}
}

func lintSingleValueRef(val *spec.ValueRef, inputLoc string, result *Result, declaredFuncs []string) {
	lintSingleValueRefDepth(val, inputLoc, result, declaredFuncs, 0)
}

func lintSingleValueRefDepth(val *spec.ValueRef, inputLoc string, result *Result, declaredFuncs []string, depth int) {
	if val == nil || depth > 32 {
		return
	}

	if val.Expr != nil && string(*val.Expr) != "" {
		ast, err := parseCELForLint(string(*val.Expr))
		if err != nil {
			result.addFinding(SeverityError, "expression", inputLoc,
				fmt.Sprintf("invalid CEL expression: %v", err),
				"Fix the expression syntax",
				"invalid-expression")
		} else {
			lintOrValueOnConcrete(ast, inputLoc, result)
		}
	}

	if val.Tmpl != nil && string(*val.Tmpl) != "" {
		tmplStr := string(*val.Tmpl)
		if err := validateTemplateSyntax(tmplStr, declaredFuncs); err != nil {
			result.addFinding(SeverityError, "template", inputLoc,
				fmt.Sprintf("invalid Go template: %v", err),
				"Fix the template syntax",
				"invalid-template")
		}

		// Check for _.resolverName pattern in Go templates — now valid at
		// runtime, but worth an informational note since direct access is
		// shorter and the alias only exists for CEL/template parity.
		lintTemplateUnderscorePrefix(tmplStr, inputLoc, result)
	}

	if val.Literal != nil {
		lintNestedValueRefs(val.Literal, inputLoc, result, declaredFuncs, depth+1)
	}
}

func lintNestedValueRefs(node any, loc string, result *Result, declaredFuncs []string, depth int) {
	if node == nil || depth > 32 {
		return
	}
	switch typed := node.(type) {
	case map[string]any:
		if spec.IsValueRefMap(typed) {
			nested, err := spec.ParseNestedValueRef(typed)
			if err == nil && nested != nil {
				lintSingleValueRefDepth(nested, loc, result, declaredFuncs, depth+1)
			}
			return
		}
		keys := make([]string, 0, len(typed))
		for k := range typed {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			lintNestedValueRefs(typed[k], fmt.Sprintf("%s.%s", loc, k), result, declaredFuncs, depth+1)
		}
	case []any:
		for i, elem := range typed {
			lintNestedValueRefs(elem, fmt.Sprintf("%s[%d]", loc, i), result, declaredFuncs, depth+1)
		}
	}
}

// lintTemplateUnderscorePrefix emits an informational finding when a Go
// template uses {{ ._.resolverName }}. The underscore alias is supported at
// runtime, but direct access ({{ .resolverName }}) is shorter and preferred.
func lintTemplateUnderscorePrefix(tmpl, location string, result *Result) {
	refs, err := gotmpl.GetGoTemplateReferences(tmpl, "", "")
	if err != nil {
		return // Template parse errors are caught by validateTemplateSyntax
	}
	seen := make(map[string]bool)
	for _, ref := range refs {
		// Check for paths starting with "._.something" — the underscore-root pattern.
		// Skip paths starting with ".__" (e.g., .__self, .__actions) which are legitimate.
		if !strings.HasPrefix(ref.Path, "._") || strings.HasPrefix(ref.Path, ".__") {
			continue
		}
		// Extract the resolver name: "._.config.host" → "config"
		parts := strings.SplitN(strings.TrimPrefix(ref.Path, "._"), ".", 3)
		if len(parts) < 2 || parts[1] == "" {
			continue
		}
		name := parts[1]
		if seen[name] {
			continue
		}
		seen[name] = true
		result.addFinding(SeverityInfo, "template", location,
			fmt.Sprintf("Go template uses '{{ ._.%s }}' — consider using '{{ .%s }}' for brevity (both work; the '._' alias exists for CEL/template parity)", name, name),
			fmt.Sprintf("Replace '._.%s' with '.%s' in the template for shorter syntax", name, name),
			"tmpl-underscore-prefix")
	}
}

// celLintEnv holds the shared CEL environment used for all lint-time parsing.
// It is built once via celexp.NewParseEnv -- the same constructor the reference
// collector and runtime evaluation use -- so optional access syntax (_.?name,
// _[?"name"]) and every custom extension parse identically to evaluation and
// cannot drift. The env is immutable and safe for concurrent use, so it is built
// once and reused across every expression instead of being rebuilt per call.
var (
	celLintEnv     *cel.Env
	celLintEnvErr  error
	celLintEnvOnce sync.Once
)

// lintCELEnv returns the shared lint CEL environment, building it on first use.
func lintCELEnv() (*cel.Env, error) {
	celLintEnvOnce.Do(func() {
		celLintEnv, celLintEnvErr = celexp.NewParseEnv(context.Background())
	})
	return celLintEnv, celLintEnvErr
}

// parseCELForLint parses expr with the shared lint env and returns the parsed
// AST. This is the single parse used for both syntax validation and the
// orValue-on-concrete check, so callers must not re-parse the same expression.
func parseCELForLint(expr string) (*cel.Ast, error) {
	env, err := lintCELEnv()
	if err != nil {
		return nil, err
	}
	ast, issues := env.Parse(expr)
	if issues != nil && issues.Err() != nil {
		return nil, issues.Err()
	}
	return ast, nil
}

// validateCELSyntax checks if a CEL expression is syntactically valid.
// It delegates to parseCELForLint and discards the AST, for callers that only
// need a syntax check (e.g. when conditions) without the orValue analysis.
func validateCELSyntax(expr string) error {
	_, err := parseCELForLint(expr)
	return err
}

// lintOrValueOnConcrete flags CEL expressions that call .orValue(...) on a
// provably-concrete (non-optional) receiver. In CEL, orValue() only has an
// overload on optional types, so calling it on a concrete value (e.g.
// __self.orValue([]) or _.field.orValue("")) errors at runtime. The check is
// deliberately conservative: it only flags receivers it can prove are concrete
// (plain identifiers, plain field-access chains, and literals). Anything that
// could produce an optional -- optional access (_.?name, _[?"name"]),
// optional.of/none/ofNonZeroValue, or any function-call result -- is left
// alone, so every finding is a guaranteed runtime failure with no false
// positives.
//
// It accepts the already-parsed AST (produced by parseCELForLint) so the
// expression is parsed exactly once per lint run rather than re-parsed here.
func lintOrValueOnConcrete(ast *cel.Ast, location string, result *Result) {
	parsedExpr, err := cel.AstToParsedExpr(ast)
	if err != nil {
		return
	}

	seen := make(map[string]struct{})
	for _, receiver := range findConcreteOrValueReceivers(parsedExpr.GetExpr()) {
		if _, dup := seen[receiver]; dup {
			continue
		}
		seen[receiver] = struct{}{}
		result.addFinding(SeverityError, "expression", location,
			fmt.Sprintf("'.orValue(...)' is called on non-optional value '%s'; orValue() only has an overload on optional types and will error at runtime", receiver),
			orValueSuggestion(receiver),
			"orvalue-on-non-optional")
	}
}

// orValueSuggestion builds remediation guidance for an orValue()-on-concrete
// finding. When the receiver is a plain "_."-rooted field access, it suggests
// the equivalent optional-access form derived from that field. For any other
// receiver (e.g. "__self", "__parent", or a literal) the "_.?" form cannot be
// mechanically derived, so it falls back to generic guidance instead of
// emitting an invalid example like "_.?__self".
func orValueSuggestion(receiver string) string {
	if field := strings.TrimPrefix(receiver, "_."); field != receiver && field != "" {
		return fmt.Sprintf("Use optional access so the receiver is optional (e.g. '_.?%s'), or drop '.orValue(...)' and provide a fallback another way", field)
	}
	return "Use optional access so the receiver is optional (e.g. '_.?name' or '_[?\"name\"]'), or drop '.orValue(...)' and provide a fallback another way"
}

// findConcreteOrValueReceivers walks a parsed CEL expression and returns a
// rendered description of every receiver on which orValue() is called when that
// receiver is provably concrete.
func findConcreteOrValueReceivers(expr *exprpb.Expr) []string {
	if expr == nil {
		return nil
	}

	var offenders []string
	switch expr.GetExprKind().(type) {
	case *exprpb.Expr_CallExpr:
		call := expr.GetCallExpr()
		if call.GetFunction() == "orValue" && call.GetTarget() != nil && isProvablyConcrete(call.GetTarget()) {
			offenders = append(offenders, renderConcrete(call.GetTarget()))
		}
		// Recurse into target and args to catch nested expressions.
		if call.GetTarget() != nil {
			offenders = append(offenders, findConcreteOrValueReceivers(call.GetTarget())...)
		}
		for _, arg := range call.GetArgs() {
			offenders = append(offenders, findConcreteOrValueReceivers(arg)...)
		}
	case *exprpb.Expr_SelectExpr:
		offenders = append(offenders, findConcreteOrValueReceivers(expr.GetSelectExpr().GetOperand())...)
	case *exprpb.Expr_ListExpr:
		for _, el := range expr.GetListExpr().GetElements() {
			offenders = append(offenders, findConcreteOrValueReceivers(el)...)
		}
	case *exprpb.Expr_StructExpr:
		for _, entry := range expr.GetStructExpr().GetEntries() {
			offenders = append(offenders, findConcreteOrValueReceivers(entry.GetValue())...)
		}
	case *exprpb.Expr_ComprehensionExpr:
		comp := expr.GetComprehensionExpr()
		offenders = append(offenders, findConcreteOrValueReceivers(comp.GetIterRange())...)
		offenders = append(offenders, findConcreteOrValueReceivers(comp.GetAccuInit())...)
		offenders = append(offenders, findConcreteOrValueReceivers(comp.GetLoopCondition())...)
		offenders = append(offenders, findConcreteOrValueReceivers(comp.GetLoopStep())...)
		offenders = append(offenders, findConcreteOrValueReceivers(comp.GetResult())...)
	}
	return offenders
}

// isProvablyConcrete reports whether an expression is guaranteed to be a
// non-optional (concrete) value. Only literals, plain identifiers, and plain
// field-access chains rooted at an identifier or literal qualify. Any call
// (including optional access operators like _?._ and _[?_], optional.of, and a
// prior orValue) is treated as not provably concrete so the check never flags
// a value that might legitimately be optional.
func isProvablyConcrete(expr *exprpb.Expr) bool {
	switch expr.GetExprKind().(type) {
	case *exprpb.Expr_ConstExpr:
		return true
	case *exprpb.Expr_IdentExpr:
		return true
	case *exprpb.Expr_SelectExpr:
		// A regular field access is concrete only when its operand is concrete.
		// (Optional select a.?b is parsed as a CallExpr, not a SelectExpr.)
		return isProvablyConcrete(expr.GetSelectExpr().GetOperand())
	default:
		return false
	}
}

// renderConcrete renders a provably-concrete expression back to a readable
// source-like string for diagnostics (e.g. "_.config.host", "__self").
func renderConcrete(expr *exprpb.Expr) string {
	switch expr.GetExprKind().(type) {
	case *exprpb.Expr_IdentExpr:
		return expr.GetIdentExpr().GetName()
	case *exprpb.Expr_SelectExpr:
		sel := expr.GetSelectExpr()
		return renderConcrete(sel.GetOperand()) + "." + sel.GetField()
	case *exprpb.Expr_ConstExpr:
		return "<literal>"
	default:
		return "<expr>"
	}
}

// hyphensToCamelCase converts a hyphenated name to camelCase.
// e.g., "my-resolver-name" -> "myResolverName"
func hyphensToCamelCase(name string) string {
	parts := strings.Split(name, "-")
	for i := 1; i < len(parts); i++ {
		if len(parts[i]) > 0 {
			parts[i] = strings.ToUpper(parts[i][:1]) + parts[i][1:]
		}
	}
	return strings.Join(parts, "")
}

// validateTemplateSyntax checks if a Go template is syntactically valid.
// Delegates to gotmpl.ValidateSyntaxWithFuncs so that sprig, custom extension
// functions, and solution-author-defined helper functions (declaredFuncs) are
// all recognized during parsing, matching runtime behavior.
func validateTemplateSyntax(tmpl string, declaredFuncs []string) error {
	return gotmpl.ValidateSyntaxWithFuncs(tmpl, "", "", declaredFuncs)
}

// declaredFunctionNames returns the sorted names of the solution's
// author-defined template functions (spec.functions). Templates may invoke
// these, so they must be recognized during lint-time syntax validation to avoid
// false "function not defined" errors.
func declaredFunctionNames(sol *solution.Solution) []string {
	if sol == nil || !sol.Spec.HasFunctions() {
		return nil
	}
	names := make([]string, 0, len(sol.Spec.Functions))
	for name := range sol.Spec.Functions {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// lintFunctions validates the solution's author-defined template functions
// (spec.functions) by compiling them, surfacing each definition problem (invalid
// name, built-in collision, missing/duplicate body, invalid body, parameter
// errors, or a call-graph cycle) as an error finding. This mirrors what
// execution enforces so authors see problems at lint time.
func lintFunctions(sol *solution.Solution, result *Result) {
	if sol == nil || !sol.Spec.HasFunctions() {
		return
	}

	if _, err := authorfuncs.Compile(sol.Spec.Functions); err != nil {
		msg := strings.TrimPrefix(err.Error(), "invalid spec.functions: ")
		for _, problem := range strings.Split(msg, "; ") {
			result.addFinding(SeverityError, "functions", "spec.functions",
				problem,
				"Fix the function definition so it compiles",
				"invalid-function")
		}
	}
}

// lintUndefinedOptionalRefs emits an INFO finding for each optional CEL
// reference (_.?name / _[?"name"]) whose target resolver is not defined.
// Optional access never blocks loading -- the value resolves to absent -- so a
// typo'd optional reference would otherwise pass silently. This surfaces it
// without failing the lint. A name that is a defined resolver is not reported.
func lintUndefinedOptionalRefs(sol *solution.Solution, result *Result) {
	// Note: we intentionally do not early-return when Spec.Resolvers is nil.
	// The rule flags optional references to *undefined* resolvers, so a
	// solution with zero defined resolvers should still have its optional
	// references (e.g. in workflow conditions) checked against an empty set.
	defined := make(map[string]bool, len(sol.Spec.Resolvers))
	for name := range sol.Spec.Resolvers {
		defined[name] = true
	}

	// Emit one finding per (name, location) occurrence so line- or block-scoped
	// suppressions apply per reference site; applySuppressions collapses multiple
	// surviving occurrences of the same undefined resolver via dedupeKey.
	seen := make(map[resolverRefOccurrence]bool)
	report := func(path string, optional map[string]bool) {
		names := make([]string, 0, len(optional))
		for n := range optional {
			names = append(names, n)
		}
		sort.Strings(names)
		for _, n := range names {
			occ := resolverRefOccurrence{name: n, location: path}
			if defined[n] || seen[occ] {
				continue
			}
			// Injected context keys (e.g. __plan) are reachable through the `_`
			// map but are not resolvers, so an optional access to one is not an
			// undefined-resolver reference.
			if strings.HasPrefix(n, "__") {
				continue
			}
			seen[occ] = true
			f := result.addFinding(SeverityInfo, "dependency", path,
				fmt.Sprintf("optional reference to resolver '%s' which is not defined; it will always resolve to absent", n),
				fmt.Sprintf("Define a resolver named '%s' or remove the optional reference if the absence is intentional", n),
				"undefined-optional-reference")
			f.dedupeKey = "undefined-optional-reference:" + n
		}
	}

	walkAllResolverRefs(sol,
		func(path string, vr *spec.ValueRef) {
			optional := make(map[string]bool)
			resolver.ExtractOptionalRefsFromValueRef(vr, optional)
			report(path, optional)
		},
		func(path string, expr *celexp.Expression) {
			optional := make(map[string]bool)
			resolver.ExtractOptionalRefsFromValueRef(&spec.ValueRef{Expr: expr}, optional)
			report(path, optional)
		},
	)
}

// walkAllResolverRefs traverses every ValueRef and Condition in sol -- including
// step-level and bundle fields that walk.Walk does not descend into directly
// (ProviderSource forEach, step/action/forEach continueOnError, CallRef args,
// ProviderValidation when, Resolver messages.error, and bundle.plugins defaults)
// -- invoking visitValueRef and visitExpr.
func walkAllResolverRefs(
	sol *solution.Solution,
	visitValueRef func(path string, vr *spec.ValueRef),
	visitExpr func(path string, expr *celexp.Expression),
) {
	if sol == nil {
		return
	}
	visitSpecCond := func(path string, cond *spec.Condition) {
		if cond != nil && cond.Expr != nil {
			visitExpr(path, cond.Expr)
		}
	}
	visitResolverCond := func(path string, cond *resolver.Condition) {
		if cond != nil && cond.Expr != nil {
			visitExpr(path, cond.Expr)
		}
	}
	visitArgs := func(basePath string, args map[string]*spec.ValueRef) {
		if len(args) == 0 {
			return
		}
		keys := make([]string, 0, len(args))
		for k := range args {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			if vr := args[k]; vr != nil {
				visitValueRef(basePath+"."+k, vr)
			}
		}
	}

	_ = walk.Walk(sol, &walk.Visitor{
		ValueRef: func(path string, vr *spec.ValueRef) error {
			visitValueRef(path, vr)
			return nil
		},
		Condition: func(path, _ string, expr *celexp.Expression) error {
			visitExpr(path, expr)
			return nil
		},
		Resolver: func(path, _ string, r *resolver.Resolver) error {
			if r.Messages != nil && r.Messages.Error != nil {
				visitValueRef(path+".messages.error", r.Messages.Error)
			}
			return nil
		},
		ProviderSource: func(path string, ps *resolver.ProviderSource) error {
			visitResolverCond(path+".continueOnError", ps.ContinueOnError)
			if ps.ForEach != nil {
				if ps.ForEach.In != nil {
					visitValueRef(path+".forEach.in", ps.ForEach.In)
				}
				visitSpecCond(path+".forEach.continueOnError", ps.ForEach.ContinueOnError)
			}
			visitArgs(path+".args", ps.Args)
			return nil
		},
		ProviderTransform: func(path string, pt *resolver.ProviderTransform) error {
			visitResolverCond(path+".continueOnError", pt.ContinueOnError)
			visitArgs(path+".args", pt.Args)
			return nil
		},
		ProviderValidation: func(path string, pv *resolver.ProviderValidation) error {
			visitResolverCond(path+".when", pv.When)
			visitArgs(path+".args", pv.Args)
			return nil
		},
		Action: func(path, _, _ string, act *action.Action) error {
			visitSpecCond(path+".continueOnError", act.ContinueOnError)
			visitArgs(path+".args", act.Args)
			return nil
		},
		ForEach: func(path string, fe *spec.ForEachClause) error {
			visitSpecCond(path+".continueOnError", fe.ContinueOnError)
			return nil
		},
	})

	for i := range sol.Bundle.Plugins {
		visitArgs(fmt.Sprintf("bundle.plugins[%d].defaults", i), sol.Bundle.Plugins[i].Defaults)
	}
}

type resolverRefOccurrence struct {
	name     string
	location string
}

// collectHardResolverRefs collects resolver references made with UNAMBIGUOUS
// syntax: hard CEL access (_.name, _["name"]), explicit `rslvr:` references, and
// explicit `._.name` template accessors. Optional CEL access (_.?name) and bare
// Go-template accessors ({{ .field }}) are excluded -- the former declares the
// resolver may be absent, the latter may resolve against a step's data keys or a
// forEach alias.
//
// Every distinct (name, location) occurrence is returned in deterministic order
// so inline/block suppressions apply per reference site before post-suppression
// deduplication collapses surviving findings to one per undefined resolver.
func collectHardResolverRefs(sol *solution.Solution) []resolverRefOccurrence {
	var occurrences []resolverRefOccurrence
	seen := make(map[resolverRefOccurrence]bool)

	record := func(path string, refs map[string]bool) {
		names := make([]string, 0, len(refs))
		for n := range refs {
			names = append(names, n)
		}
		sort.Strings(names)
		for _, n := range names {
			occ := resolverRefOccurrence{name: n, location: path}
			if seen[occ] {
				continue
			}
			seen[occ] = true
			occurrences = append(occurrences, occ)
		}
	}

	walkAllResolverRefs(sol,
		func(path string, vr *spec.ValueRef) {
			refs := make(map[string]bool)
			resolver.ExtractHardCelRefsFromValueRef(vr, refs)
			record(path, refs)
		},
		func(path string, expr *celexp.Expression) {
			refs := make(map[string]bool)
			resolver.ExtractHardCelRefsFromValueRef(&spec.ValueRef{Expr: expr}, refs)
			record(path, refs)
		},
	)

	sort.SliceStable(occurrences, func(i, j int) bool {
		return occurrences[i].name < occurrences[j].name
	})

	return occurrences
}

// lintUnknownResolverRefs emits an ERROR for each unambiguous resolver reference
// whose target resolver is not defined.
//
// This is almost always a typo (`_.greetng` for `_.greeting`). Such a reference
// hard-fails at run time when the dependency graph is built ("depends on X but X
// wasn't present"), so reporting it as an error at lint time surfaces the same
// problem without executing the solution.
//
// Only unambiguous references are checked (see collectHardResolverRefs):
// bare Go-template accessors are handled by template-unknown-accessor, which
// understands data-key and forEach-alias scope, and optional CEL access is
// handled by undefined-optional-reference.
func lintUnknownResolverRefs(sol *solution.Solution, result *Result) {
	refs := collectHardResolverRefs(sol)
	if len(refs) == 0 {
		return
	}

	for _, occ := range refs {
		name := occ.name
		if _, defined := sol.Spec.Resolvers[name]; defined {
			continue
		}
		// Built-in context variables (__actions, __item, ...) share the root
		// namespace but are not resolvers. Any `__`-prefixed key is treated as
		// engine-injected, not just the names in reservedNames: the engine also
		// injects keys that are not enumerable here (e.g. __plan, see
		// resolver.Executor), and `__` is reserved for the engine by convention.
		// This mirrors undefined-optional-reference's handling of injected keys.
		if reservedNames[name] || strings.HasPrefix(name, "__") {
			continue
		}
		// A declared spec.function shares the `_.` namespace in some contexts;
		// do not report those as undefined resolvers.
		if sol.Spec.Functions != nil {
			if _, isFunc := sol.Spec.Functions[name]; isFunc {
				continue
			}
		}
		f := result.addFinding(SeverityError, "dependency", occ.location,
			fmt.Sprintf("reference to undefined resolver %q", name),
			fmt.Sprintf("Define a resolver named %q, fix the typo, or use optional access (_.?%s) if the value may be absent", name, name),
			"unknown-resolver-reference")
		f.dedupeKey = "unknown-resolver-reference:" + name
	}
}

func collectReferencedResolvers(sol *solution.Solution) map[string]bool {
	refs := make(map[string]bool)

	// Walk every ValueRef and condition in the solution, extracting resolver
	// references via the same AST-based logic used to build the dependency graph.
	// This recognizes plain (_.name), bracket (_["name"]), and optional
	// (_.?name, _[?"name"]) CEL access, Go-template references, and nested
	// literals, and applies go-template data-scope exclusions -- keeping the
	// unused-resolver rule consistent with actual dependency resolution.
	walkAllResolverRefs(sol,
		func(_ string, vr *spec.ValueRef) {
			resolver.ExtractRefsFromValueRef(vr, refs)
		},
		func(_ string, expr *celexp.Expression) {
			resolver.ExtractRefsFromValueRef(&spec.ValueRef{Expr: expr}, refs)
		},
	)

	// A resolver named in another resolver's dependsOn array is used, even when
	// it is not referenced by any expression or template. The walker does not
	// visit dependsOn, so collect those references explicitly.
	if sol.Spec.Resolvers != nil {
		for _, r := range sol.Spec.Resolvers {
			if r == nil {
				continue
			}
			for _, dep := range r.DependsOn {
				if dep != "" {
					refs[dep] = true
				}
			}
		}
	}

	// State configuration (enabled, load inputs, and every save target's inputs
	// and enabled condition) can reference resolvers. The walker does not
	// traverse state, so scan it explicitly.
	if sol.State != nil {
		resolver.ExtractRefsFromValueRef(sol.State.Enabled, refs)
		if sol.State.Load != nil {
			for _, vr := range sol.State.Load.Inputs {
				resolver.ExtractRefsFromValueRef(vr, refs)
			}
		}
		for _, target := range sol.State.Save {
			resolver.ExtractRefsFromValueRef(target.Enabled, refs)
			for _, vr := range target.Inputs {
				resolver.ExtractRefsFromValueRef(vr, refs)
			}
		}
	}

	return refs
}

// collectTemplateFileResolverRefs scans external template files on disk
// for resolver references via pkg/tmplfiles.Discover. Non-template files are
// skipped naturally when ref extraction fails to parse them.
//
// Returns a set of resolver names referenced in external template files.
func collectTemplateFileResolverRefs(sol *solution.Solution, solutionDir string) map[string]bool {
	refs := make(map[string]bool)
	if solutionDir == "" {
		return refs
	}

	disc := tmplfiles.Discover(sol, solutionDir)
	for _, f := range disc.Files {
		fi, statErr := os.Stat(f.Path)
		if statErr != nil || !fi.Mode().IsRegular() {
			continue
		}
		data, readErr := fs.ReadFileConfined(f.Path)
		if readErr != nil {
			continue
		}
		masked := string(tmplfiles.MaskIgnoredBlocks(data, f.IgnoredBlocks))
		fileRefs, err := resolverRefs.ExtractFromTemplate(masked, f.LeftDelim, f.RightDelim)
		if err != nil {
			continue // Skip files that can't be parsed (non-template files, syntax errors)
		}
		for _, ref := range fileRefs {
			refs[ref] = true
		}
	}

	return refs
}

// lintTemplateFileDependencies checks that resolvers using the go-template
// provider with render-tree operation have all resolver names referenced in
// their source template files listed in dependsOn (or reachable via the DAG).
func lintTemplateFileDependencies(sol *solution.Solution, solutionDir string, result *Result, registry providerLookup) {
	if sol.Spec.Resolvers == nil || solutionDir == "" {
		return
	}

	var lookup resolver.DescriptorLookup
	if registry != nil {
		lookup = registry.DescriptorLookup()
	}

	for name, res := range sol.Spec.Resolvers {
		if res == nil || res.Resolve == nil {
			continue
		}

		for _, step := range res.Resolve.With {
			if step.Provider != "go-template" {
				continue
			}

			// Check if this is a render-tree operation.
			opVal, ok := step.Inputs["operation"]
			if !ok || opVal == nil {
				continue
			}
			opStr, ok := opVal.Literal.(string)
			if !ok || opStr != "render-tree" {
				continue
			}

			// Find the source resolver for entries (usually a directory provider).
			sourceResolverName := findEntriesSourceResolver(step, sol)
			if sourceResolverName == "" {
				continue
			}

			// Discover template files from the source resolver's directory provider.
			templateFiles := discoverTemplateFilesFromResolver(sol, sourceResolverName, solutionDir)
			if len(templateFiles) == 0 {
				continue
			}

			// Exclude files matched by the render-tree step's literal rawGlobs:
			// those are emitted verbatim and never template-parsed, so resolver
			// references inside them are not dependencies. Per-entry raw flags
			// come from runtime entries and cannot be resolved statically, so
			// they are not considered here (best-effort, glob-only).
			if rawGlobs := tmplfiles.RawGlobsFromStep(step); len(rawGlobs) > 0 {
				root := tmplfiles.DirectoryProviderRoot(sol, sourceResolverName, solutionDir)
				templateFiles = filterOutRawTemplateFiles(templateFiles, root, rawGlobs)
				if len(templateFiles) == 0 {
					continue
				}
			}

			// Honor any custom delimiters configured on the render-tree step so
			// template parsing matches go-template runtime behavior.
			leftDelim := tmplfiles.StringInput(step, "leftDelim")
			rightDelim := tmplfiles.StringInput(step, "rightDelim")

			// Top-level keys provided by a literal "data" map are local template
			// context, not resolver references, and must not require dependsOn.
			dataKeys := literalDataKeys(step)

			// Fan-out alias names (forEach.item/index) are locally bound
			// iteration variables, not resolver references, so exclude them too.
			aliasKeys := fanOutAliasKeys(step)

			// Collect all resolver names referenced in template files.
			templateRefs := make(map[string]bool)
			for _, f := range templateFiles {
				fileRefs, err := resolverRefs.ExtractFromTemplateFile(f, leftDelim, rightDelim)
				if err != nil {
					continue
				}
				for _, ref := range fileRefs {
					templateRefs[ref] = true
				}
			}

			// Build the set of resolvers reachable from this resolver's dependency graph.
			reachable := collectReachableDependencies(name, sol, lookup)

			// Check for references not covered by dependsOn or inferred deps.
			location := fmt.Sprintf("resolvers.%s", name)
			for ref := range templateRefs {
				// Skip self-reference and reserved names.
				if ref == name || ref == "_" || strings.HasPrefix(ref, "__") {
					continue
				}
				// Skip refs satisfied by a literal data map key, not a resolver.
				if dataKeys[ref] {
					continue
				}
				// Skip refs that are fan-out aliases (locally bound iteration vars).
				if aliasKeys[ref] {
					continue
				}
				// Skip if the referenced resolver doesn't exist (could be a template variable).
				if _, exists := sol.Spec.Resolvers[ref]; !exists {
					continue
				}
				if !reachable[ref] {
					result.addFinding(SeverityWarning, "dependency", location,
						fmt.Sprintf("render-tree resolver '%s' uses template files that reference resolver '%s', but '%s' is not in its dependency graph",
							name, ref, ref),
						fmt.Sprintf("Add '%s' to the dependsOn list of resolver '%s'", ref, name),
						"missing-template-dependency")
				}
			}
		}
	}
}

// literalDataKeys returns the set of top-level keys from a render-tree step's
// literal "data" map. These keys are local template context and must not be
// treated as resolver references when checking template dependencies.
func literalDataKeys(step resolver.ProviderSource) map[string]bool {
	val, ok := step.Inputs["data"]
	if !ok || val == nil || val.Literal == nil {
		return nil
	}
	dataMap, ok := val.Literal.(map[string]any)
	if !ok {
		return nil
	}
	keys := make(map[string]bool, len(dataMap))
	for k := range dataMap {
		keys[k] = true
	}
	return keys
}

// fanOutAliasKeys returns the set of fan-out alias names (forEach.item and
// forEach.index) declared on a render-tree step's literal "forEach" map. These
// are locally bound iteration variables, not resolver references, and must not
// be treated as template dependencies.
func fanOutAliasKeys(step resolver.ProviderSource) map[string]bool {
	val, ok := step.Inputs["forEach"]
	if !ok || val == nil || val.Literal == nil {
		return nil
	}
	feMap, ok := val.Literal.(map[string]any)
	if !ok {
		return nil
	}
	keys := make(map[string]bool, 2)
	if item, ok := feMap["item"].(string); ok && item != "" {
		keys[item] = true
	}
	if index, ok := feMap["index"].(string); ok && index != "" {
		keys[index] = true
	}
	if len(keys) == 0 {
		return nil
	}
	return keys
}

// See tmplfiles.FindEntriesSourceResolver.
func findEntriesSourceResolver(step resolver.ProviderSource, _ *solution.Solution) string {
	return tmplfiles.FindEntriesSourceResolver(step)
}

// See tmplfiles.DiscoverFromResolver.
func discoverTemplateFilesFromResolver(sol *solution.Solution, resolverName, solutionDir string) []string {
	return tmplfiles.DiscoverFromResolver(sol, resolverName, solutionDir)
}

// See tmplfiles.FilterOutRawFiles.
func filterOutRawTemplateFiles(files []string, root string, rawGlobs []string) []string {
	return tmplfiles.FilterOutRawFiles(files, root, rawGlobs)
}

// collectReachableDependencies returns all resolver names reachable from the
// given resolver's dependency graph (direct + transitive). It uses
// resolver.ExtractDependencies so that explicit dependsOn entries and
// dependencies inferred from expr:, rslvr:, and tmpl: references are all
// considered, avoiding false-positive missing-template-dependency warnings.
func collectReachableDependencies(name string, sol *solution.Solution, lookup resolver.DescriptorLookup) map[string]bool {
	reachable := make(map[string]bool)
	var visit func(string)
	visit = func(n string) {
		res, ok := sol.Spec.Resolvers[n]
		if !ok || res == nil {
			return
		}
		for _, dep := range resolver.ExtractDependencies(res, lookup) {
			if dep == "" || dep == n {
				continue
			}
			if !reachable[dep] {
				reachable[dep] = true
				visit(dep)
			}
		}
	}
	visit(name)
	return reachable
}

func lintTests(sol *solution.Solution, solutionPath string, result *Result) {
	if !sol.Spec.HasTests() {
		return
	}

	solutionDir := filepath.Dir(solutionPath)

	// Test name validation regexes (same as soltesting package).
	testNameRegex := soltesting.TestNamePattern()
	templateNameRegex := soltesting.TemplateNamePattern()

	// Collect all extends references to detect unused templates.
	extendsRefs := make(map[string]bool)
	for _, tc := range sol.Spec.Testing.Cases {
		if tc == nil {
			continue
		}
		for _, ext := range tc.Extends {
			extendsRefs[ext] = true
		}
	}

	for name, tc := range sol.Spec.Testing.Cases {
		location := fmt.Sprintf("testing.cases.%s", name)

		// Rule: invalid-test-name — validate naming pattern.
		// Use the map key directly rather than tc.Name, which may not be set yet.
		isTemplate := strings.HasPrefix(name, "_")
		if isTemplate {
			if !templateNameRegex.MatchString(name) {
				result.addFinding(SeverityError, "naming", location,
					fmt.Sprintf("template name %q does not match pattern %s", name, templateNameRegex.String()),
					"Template names must start with _ followed by a letter or digit",
					"invalid-test-name")
			}
		} else {
			if !testNameRegex.MatchString(name) {
				result.addFinding(SeverityError, "naming", location,
					fmt.Sprintf("test name %q does not match pattern %s", name, testNameRegex.String()),
					"Test names must start with a letter or digit and contain only letters, digits, hyphens, and underscores",
					"invalid-test-name")
			}
		}

		// Rule: unbundled-test-file — check files are covered by bundle.include
		// when explicit static file bundling (bundle.include) is configured.
		// Declaring runtime plugin dependencies in bundle.plugins alone does not
		// configure static file bundling globs.
		if len(sol.Bundle.Include) > 0 && tc != nil && len(tc.Files) > 0 {
			for i, file := range tc.Files {
				fileLoc := fmt.Sprintf("%s.files[%d]", location, i)
				if !isCoveredByBundleInclude(file, sol.Bundle.Include) {
					result.addFinding(SeverityError, "bundling", fileLoc,
						fmt.Sprintf("test file %q is not covered by any bundle.include pattern", file),
						"Add a matching glob pattern to bundle.include so the file is included in the bundle",
						"unbundled-test-file")
				}
			}
		}

		// Rule: unreachable-test-path — warn when a files entry doesn't resolve to anything on disk.
		if solutionDir != "" && tc != nil && len(tc.Files) > 0 {
			for i, file := range tc.Files {
				fileLoc := fmt.Sprintf("%s.files[%d]", location, i)
				if !testFileReachable(solutionDir, file) {
					result.addFinding(SeverityWarning, "testing", fileLoc,
						fmt.Sprintf("test file path %q does not match any existing file or directory", file),
						"Check for typos, verify the file exists, or use a valid glob pattern (e.g., 'templates/**/*.yaml')",
						"unreachable-test-path")
				}
			}
		}

		// Rule: unused-template — templates not referenced by any extends.
		if isTemplate && !extendsRefs[name] {
			result.addFinding(SeverityWarning, "usage", location,
				fmt.Sprintf("test template %q is defined but never referenced by any extends field", name),
				"Remove the unused template or reference it via extends in another test",
				"unused-template")
		}
	}
}

// isCoveredByBundleInclude checks if a file path matches any bundle.include glob pattern.
func isCoveredByBundleInclude(file string, includes []string) bool {
	for _, pattern := range includes {
		// Use doublestar for ** glob support.
		matched, err := doublestar.Match(pattern, file)
		if err == nil && matched {
			return true
		}
	}
	return false
}

// testFileReachable returns true if a test file entry resolves to at least one
// existing file or directory on disk. Supports plain paths, directories, and glob patterns.
func testFileReachable(solutionDir, entry string) bool {
	cleaned := filepath.Clean(entry)

	// Reject path traversal and absolute paths — let other rules handle those.
	if strings.HasPrefix(cleaned, "..") || filepath.IsAbs(cleaned) || strings.HasPrefix(cleaned, "/") || strings.HasPrefix(cleaned, "\\") {
		return true // don't double-flag, other rules will catch this
	}

	// Glob patterns: check if they expand to at least one match.
	if strings.ContainsAny(entry, "*?[{") {
		absPattern := filepath.Join(solutionDir, entry)
		matches, err := doublestar.FilepathGlob(absPattern)
		return err == nil && len(matches) > 0
	}

	// Plain path or directory: check if it exists on disk.
	absPath := filepath.Join(solutionDir, cleaned)
	// Verify the resolved path is within solutionDir (defence-in-depth on top
	// of the ".." and IsAbs guards above that already exclude traversal).
	// Use filepath.Rel so that the check is correct when solutionDir is the
	// filesystem root ("/") where cleanedBase+Sep would be "//" — a prefix
	// that no normal path starts with, causing false negatives.
	cleanedBase := filepath.Clean(solutionDir)
	rel, relErr := filepath.Rel(cleanedBase, absPath)
	if relErr != nil || strings.HasPrefix(rel, "..") {
		return false
	}
	_, err := os.Stat(absPath) //nolint:gosec // path validated to be within solutionDir
	return err == nil
}

// lintSchema unmarshals the solution's raw content into a generic map
// (preserving unknown fields) and validates it against the generated JSON
// Schema. Any violations are added to the result as schema-violation findings.
//
// It prefers rawContent (the bytes the solution was actually loaded from,
// available for file, URL, and catalog sources alike). Only when rawContent is
// empty does it fall back to reading filePath from disk, so schema violations
// are never silently skipped for non-file sources.
func lintSchema(rawContent []byte, filePath string, result *Result) {
	data := rawContent
	if len(data) == 0 {
		var err error
		data, err = os.ReadFile(filePath)
		if err != nil {
			// No raw content and no readable file: nothing to validate.
			// This should be rare, since the caller already loaded the
			// solution (which populates raw content for byte-based sources).
			return
		}
	}

	var raw any
	if err := yaml.Unmarshal(data, &raw); err != nil {
		// If raw YAML parsing fails, skip — the typed unmarshal already succeeded.
		return
	}

	violations, err := schema.ValidateSolutionAgainstSchema(raw)
	if err != nil {
		// Schema compilation error — report as a single finding so users know.
		result.addFinding(SeverityWarning, "schema", "", fmt.Sprintf("schema validation unavailable: %v", err), "", "schema-error")
		return
	}

	appendSchemaViolations(violations, result.sourceMap, "", result)
}

// lintComposeParts validates each composed partial YAML file against the
// compose-part sub-schema and records findings with the fragment's own file
// path, line, and column.
func lintComposeParts(parts []solution.ComposedPart, result *Result) {
	for _, part := range parts {
		lintComposePart(part, result)
	}
}

func lintComposePart(part solution.ComposedPart, result *Result) {
	data := part.RawContent
	if len(data) == 0 {
		return
	}

	var raw any
	if err := yaml.Unmarshal(data, &raw); err != nil {
		return
	}

	violations, err := schema.ValidateComposePartAgainstSchema(raw)
	if err != nil {
		result.Findings = append(result.Findings, &Finding{
			Severity:   SeverityWarning,
			Category:   "schema",
			Location:   "",
			Message:    fmt.Sprintf("schema validation unavailable: %v", err),
			RuleName:   "schema-error",
			SourceFile: part.Path,
		})
		return
	}

	if len(violations) == 0 {
		return
	}

	sm := part.SourceMap
	if sm == nil {
		sm, _ = sourcepos.BuildSourceMap(data, part.Path)
	}

	appendSchemaViolations(violations, sm, part.Path, result)
}

// appendSchemaViolations converts schema violations into Finding entries
// enriched with positions from sm. When a single violation names multiple
// unknown sibling keys, it is split into one independently positioned finding
// per key so line- or block-scoped suppression directives on one key never mask
// unsuppressed sibling keys.
func appendSchemaViolations(violations []schema.Violation, sm *sourcepos.SourceMap, defaultSourceFile string, result *Result) {
	for _, v := range violations {
		location := v.Path
		if location == "" {
			location = "(root)"
		}

		unknownKeys := extractUnknownKeys(v.Message)
		if len(unknownKeys) > 1 {
			split := make([]*Finding, 0, len(unknownKeys))
			for _, k := range unknownKeys {
				msg := fmt.Sprintf("unknown key %q", k)
				split = append(split, buildSchemaViolationFinding(location, v.Path, msg, sm, defaultSourceFile))
			}
			sort.SliceStable(split, func(i, j int) bool {
				if (split[i].Line > 0) != (split[j].Line > 0) {
					return split[i].Line > 0
				}
				if split[i].Line != split[j].Line {
					return split[i].Line < split[j].Line
				}
				if split[i].Column != split[j].Column {
					return split[i].Column < split[j].Column
				}
				return split[i].Message < split[j].Message
			})
			result.Findings = append(result.Findings, split...)
			continue
		}

		result.Findings = append(result.Findings, buildSchemaViolationFinding(location, v.Path, v.Message, sm, defaultSourceFile))
	}
}

func buildSchemaViolationFinding(location, rawPath, message string, sm *sourcepos.SourceMap, defaultSourceFile string) *Finding {
	f := &Finding{
		Severity:   SeverityError,
		Category:   "schema",
		Location:   location,
		Message:    message,
		Suggestion: "Check field name spelling and value types against the solution schema",
		RuleName:   "schema-violation",
		SourceFile: defaultSourceFile,
	}
	if pos, matchedPath, ok := resolveSchemaViolationPosition(sm, rawPath, message); ok {
		f.Line = pos.Line
		f.Column = pos.Column
		if pos.File != "" {
			f.SourceFile = pos.File
		}
		f.resolvedPath = matchedPath
	}
	return f
}

// resolveSchemaViolationPosition resolves a schema violation's dot-path against
// sm. Schema validators emit unindexed array paths (e.g.
// "spec.testing.config.services.type") and omit dynamic map keys on
// additionalProperties containers (e.g. "spec.resolvers.resolve"), and report
// unknown keys against the parent object with Message `unknown key "x"`.
//
// Resolution order:
//  1. Unknown-key child paths parsed from Message, picking the earliest
//     (Line, Column) match deterministically across multi-key violations.
//  2. Exact match on path (or "spec." + path), provided path does not cross an
//     omitted dynamic map-key boundary.
//  3. Unique wildcard match over unindexed array segments and known dynamic map
//     containers when len(matches) == 1.
//  4. Longest prefix in sm (exact or unique wildcard match).
func resolveSchemaViolationPosition(sm *sourcepos.SourceMap, path, message string) (sourcepos.Position, string, bool) {
	if sm == nil {
		return sourcepos.Position{}, "", false
	}

	if unknownKeys := extractUnknownKeys(message); len(unknownKeys) > 0 {
		var bestPos sourcepos.Position
		var bestPath string
		found := false
		for _, k := range unknownKeys {
			keyPath := k
			if path != "" {
				keyPath = path + "." + k
			}
			pos, matched, ok := resolveExactOrUniqueWildcard(sm, keyPath)
			if !ok {
				continue
			}
			if !found || positionBefore(pos, bestPos) {
				bestPos = pos
				bestPath = matched
				found = true
			}
		}
		if found {
			return bestPos, bestPath, true
		}
	}

	return resolveFragmentPosition(sm, path)
}

func positionBefore(a, b sourcepos.Position) bool {
	if a.Line != b.Line {
		return a.Line < b.Line
	}
	return a.Column < b.Column
}

func resolveFragmentPosition(sm *sourcepos.SourceMap, path string) (sourcepos.Position, string, bool) {
	if sm == nil || path == "" || path == "(root)" {
		return sourcepos.Position{}, "", false
	}
	if pos, matched, ok := resolveExactOrUniqueWildcard(sm, path); ok {
		return pos, matched, true
	}
	for prefix := trimLastPathSegment(path); prefix != ""; prefix = trimLastPathSegment(prefix) {
		if pos, matched, ok := resolveExactOrUniqueWildcard(sm, prefix); ok {
			return pos, matched, true
		}
	}
	return sourcepos.Position{}, "", false
}

func resolveExactOrUniqueWildcard(sm *sourcepos.SourceMap, path string) (sourcepos.Position, string, bool) {
	if sm == nil || path == "" {
		return sourcepos.Position{}, "", false
	}
	if !crossesDynamicMapContainer(path) {
		if pos, ok := sm.Get(path); ok {
			return pos, path, true
		}
	}
	specPrefixed := "spec." + path
	if !strings.HasPrefix(path, "spec.") && !strings.HasPrefix(path, "bundle.") && path != "spec" && path != "bundle" {
		if !crossesDynamicMapContainer(specPrefixed) {
			if pos, ok := sm.Get(specPrefixed); ok {
				return pos, specPrefixed, true
			}
		}
	}
	if pos, matched, ok := uniqueWildcardMatch(sm, path); ok {
		return pos, matched, true
	}
	if !strings.HasPrefix(path, "spec.") && !strings.HasPrefix(path, "bundle.") && path != "spec" && path != "bundle" {
		if pos, matched, ok := uniqueWildcardMatch(sm, specPrefixed); ok {
			return pos, matched, true
		}
	}
	return sourcepos.Position{}, "", false
}

// dynamicMapContainers lists YAML mapping paths whose child keys are user-named
// entries validated via JSON Schema additionalProperties, which jsonschema-go
// omits from error chains (e.g. emitting "spec.resolvers.resolve" instead of
// "spec.resolvers.myResolver.resolve").
var dynamicMapContainers = map[string]bool{
	"spec.resolvers":          true,
	"spec.workflow.env":       true,
	"spec.workflow.actions":   true,
	"spec.workflow.finally":   true,
	"spec.testing.cases":      true,
	"spec.calls":              true,
	"spec.functions":          true,
	"spec.calls.args":         true,
	"bundle.plugins.defaults": true,
}

func isDynamicMapContainer(prefix string) bool {
	if dynamicMapContainers[prefix] {
		return true
	}
	if strings.HasSuffix(prefix, ".inputs") {
		return strings.HasPrefix(prefix, "spec.resolvers.") ||
			strings.HasPrefix(prefix, "spec.workflow.") ||
			strings.HasPrefix(prefix, "spec.calls.") ||
			strings.HasPrefix(prefix, "state.")
	}
	if strings.HasSuffix(prefix, ".args") {
		return strings.HasPrefix(prefix, "spec.resolvers.") ||
			strings.HasPrefix(prefix, "spec.workflow.")
	}
	return false
}

// crossesDynamicMapContainer reports whether path continues past at least one
// dynamic map container whose user key jsonschema-go omits, meaning a direct
// SourceMap lookup would collide with a sibling entry named after the child
// field (e.g. an action named "alias" vs. another action's invalid "alias").
func crossesDynamicMapContainer(path string) bool {
	segs := strings.Split(path, ".")
	for i := 1; i < len(segs); i++ {
		if isDynamicMapContainer(strings.Join(segs[:i], ".")) {
			return true
		}
	}
	return false
}

// uniqueWildcardMatch matches target against paths in sm by treating unindexed
// non-terminal array segments as wildcards over "[N]" indices and requiring a
// concrete dynamic map-key segment immediately after known map containers. It
// returns a position only when len(matches) == 1.
func uniqueWildcardMatch(sm *sourcepos.SourceMap, target string) (sourcepos.Position, string, bool) {
	if sm == nil || target == "" {
		return sourcepos.Position{}, "", false
	}
	tSegs := strings.Split(target, ".")
	var matched string
	count := 0
	for _, candidate := range sm.Paths() {
		if wildcardSegmentsMatch(candidate, tSegs) {
			matched = candidate
			count++
			if count > 1 {
				return sourcepos.Position{}, "", false
			}
		}
	}
	if count == 1 {
		pos, ok := sm.Get(matched)
		return pos, matched, ok
	}
	return sourcepos.Position{}, "", false
}

func wildcardSegmentsMatch(candidate string, targetSegs []string) bool {
	cSegs := strings.Split(candidate, ".")
	return matchSegments(cSegs, 0, targetSegs, 0, "", false)
}

func matchSegments(cSegs []string, ci int, tSegs []string, ti int, matchedTargetPrefix string, usedWildcard bool) bool {
	if ti == len(tSegs) {
		return ci == len(cSegs) && usedWildcard
	}
	if ci >= len(cSegs) {
		return false
	}

	cSeg := cSegs[ci]
	tSeg := tSegs[ti]
	nextPrefix := tSeg
	if matchedTargetPrefix != "" {
		nextPrefix = matchedTargetPrefix + "." + tSeg
	}

	segMatches := false
	segWildcard := usedWildcard
	switch {
	case cSeg == tSeg:
		segMatches = true
	case ti < len(tSegs)-1 && !strings.Contains(tSeg, "["):
		if base, ok := stripTrailingIndexBrackets(cSeg); ok && base == tSeg {
			segMatches = true
			segWildcard = true
		}
	}
	if !segMatches {
		return false
	}

	// When nextPrefix is a dynamic map container and target continues past it,
	// jsonschema-go omitted the user's map key, so candidate must supply one
	// concrete map-key segment before matching ti+1.
	if ti < len(tSegs)-1 && isDynamicMapContainer(nextPrefix) {
		if ci+1 < len(cSegs) {
			keySeg := cSegs[ci+1]
			if keySeg != "" && !strings.Contains(keySeg, "[") {
				return matchSegments(cSegs, ci+2, tSegs, ti+1, nextPrefix, true)
			}
		}
		return false
	}

	return matchSegments(cSegs, ci+1, tSegs, ti+1, nextPrefix, segWildcard)
}

func stripTrailingIndexBrackets(seg string) (string, bool) {
	hadBrackets := false
	for strings.HasSuffix(seg, "]") {
		open := strings.LastIndex(seg, "[")
		if open <= 0 {
			return "", false
		}
		digits := seg[open+1 : len(seg)-1]
		if digits == "" {
			return "", false
		}
		for i := 0; i < len(digits); i++ {
			if digits[i] < '0' || digits[i] > '9' {
				return "", false
			}
		}
		seg = seg[:open]
		hadBrackets = true
	}
	return seg, hadBrackets
}

func trimLastPathSegment(path string) string {
	lastDot := strings.LastIndex(path, ".")
	lastBracket := strings.LastIndex(path, "[")
	if strings.HasSuffix(path, "]") && lastBracket > lastDot {
		return path[:lastBracket]
	}
	if lastDot > 0 {
		return path[:lastDot]
	}
	return ""
}

// extractUnknownKeys extracts all quoted property names from a cleaned schema
// violation message containing `unknown key ...`, supporting both
// space-separated (`unknown key "a" "b"`) and comma-separated
// (`unknown key "a", "b"`) formats.
func extractUnknownKeys(msg string) []string {
	const prefix = `unknown key "`
	idx := strings.Index(msg, prefix)
	if idx < 0 {
		return nil
	}
	rest := msg[idx+len("unknown key "):]
	var keys []string
	for {
		rest = strings.TrimLeft(rest, " ,")
		if !strings.HasPrefix(rest, `"`) {
			break
		}
		rest = rest[1:]
		var b strings.Builder
		closed := false
		for i := 0; i < len(rest); i++ {
			if rest[i] == '\\' && i+1 < len(rest) {
				i++
				b.WriteByte(rest[i])
				continue
			}
			if rest[i] == '"' {
				rest = rest[i+1:]
				closed = true
				break
			}
			b.WriteByte(rest[i])
		}
		if !closed {
			break
		}
		if b.Len() > 0 {
			keys = append(keys, b.String())
		}
	}
	return keys
}

// lintProviderInputs validates that resolver and action inputs match the
// provider's declared JSON Schema. It checks:
//   - Unknown input keys (keys not in the provider schema's properties)
//   - Literal values that violate the provider schema's type constraints
//
// Expression, template, and resolver-reference values are silently skipped
// because they can only be validated at runtime.
func lintProviderInputs(sol *solution.Solution, result *Result, registry providerLookup) {
	_ = walk.Walk(sol, &walk.Visitor{
		ProviderSource: func(path string, ps *resolver.ProviderSource) error {
			lintProviderInputsForStep(ps.Provider, ps.Inputs, strings.TrimPrefix(path, "spec."), result, registry)
			return nil
		},
		ProviderTransform: func(path string, pt *resolver.ProviderTransform) error {
			lintProviderInputsForStep(pt.Provider, pt.Inputs, strings.TrimPrefix(path, "spec."), result, registry)
			return nil
		},
		ProviderValidation: func(path string, pv *resolver.ProviderValidation) error {
			lintProviderInputsForStep(pv.Provider, pv.Inputs, strings.TrimPrefix(path, "spec."), result, registry)
			return nil
		},
		Action: func(path, _, _ string, act *action.Action) error {
			lintProviderInputsForStep(act.Provider, act.Inputs, strings.TrimPrefix(path, "spec."), result, registry)
			return nil
		},
	})
}

// lintProviderInputsForStep validates inputs for a single provider step.
func lintProviderInputsForStep(providerName string, inputs map[string]*spec.ValueRef, location string, result *Result, registry providerLookup) {
	if providerName == "" || inputs == nil {
		return
	}

	p, found := registry.Get(providerName)
	if !found {
		// missing-provider is already reported by lintResolvers/lintAction.
		return
	}

	desc := p.Descriptor()
	if desc.Schema == nil {
		return
	}

	// Get the allowed property names from the provider schema.
	allowedProps := desc.Schema.Properties

	for key, val := range inputs {
		inputLoc := fmt.Sprintf("%s.inputs.%s", location, key)

		// Check for unknown input keys.
		if allowedProps != nil {
			if _, exists := allowedProps[key]; !exists {
				// If the schema allows additional properties, skip the unknown-input check.
				if desc.Schema.AdditionalProperties != nil {
					continue
				}
				result.addFinding(SeverityError, "provider", inputLoc,
					fmt.Sprintf("unknown input %q for provider %q", key, providerName),
					fmt.Sprintf("Check the provider's accepted inputs. Run: %s get provider %s", paths.AppName(), providerName),
					"unknown-provider-input")
				continue
			}
		}

		// Validate literal values against the property schema type.
		if val != nil && val.Literal != nil && allowedProps != nil {
			propSchema, exists := allowedProps[key]
			if !exists || propSchema == nil {
				continue
			}

			resolved, err := propSchema.Resolve(nil)
			if err != nil {
				continue
			}

			candidate := substituteNestedValueRefPlaceholders(val.Literal)
			if err := resolved.Validate(candidate); err != nil {
				result.addFinding(SeverityError, "provider", inputLoc,
					fmt.Sprintf("invalid value for input %q of provider %q: %v", key, providerName, err),
					"Check the expected type and constraints for this input",
					"invalid-provider-input-type")
			}
		}
	}

	// Security rule: warn when exec provider's 'command' input uses a dynamic expression or
	// template. Shell metacharacters in resolved values can cause command injection.
	// Pass dynamic data via 'args' instead — args are shell-quoted before being appended
	// to the command, which reduces injection risk compared to embedding dynamic values
	// directly in the command string.
	if providerName == "exec" {
		if cmdVal, ok := inputs["command"]; ok && cmdVal != nil {
			if cmdVal.Expr != nil || cmdVal.Tmpl != nil {
				result.addFinding(SeverityWarning, "security", location+".inputs.command",
					"exec provider 'command' uses a dynamic expression or template; shell metacharacters in resolved values may cause command injection",
					"Pass dynamic values via the 'args' input instead — args are shell-quoted before being appended to the command, reducing injection risk",
					"exec-command-injection")
			}
		}
	}
}

// FilterBySeverity filters lint findings to only include those at or above
// the specified minimum severity level.
func FilterBySeverity(result *Result, minSeverity string) *Result {
	severityOrder := map[SeverityLevel]int{
		SeverityError:   3,
		SeverityWarning: 2,
		SeverityInfo:    1,
	}

	minLevel := severityOrder[SeverityLevel(strings.ToLower(minSeverity))]
	if minLevel == 0 {
		minLevel = 1
	}

	filtered := &Result{
		File:     result.File,
		Findings: make([]*Finding, 0),
	}

	for _, f := range result.Findings {
		if severityOrder[f.Severity] >= minLevel {
			filtered.Findings = append(filtered.Findings, f)
			switch f.Severity {
			case SeverityError:
				filtered.ErrorCount++
			case SeverityWarning:
				filtered.WarnCount++
			case SeverityInfo:
				filtered.InfoCount++
			}
		}
	}

	return filtered
}

// githubStateProvider is the name of the GitHub state provider plugin, used to
// hint at a missing save branch for PR workflows.
const githubStateProvider = "github"

// lintState validates the solution's state configuration.
func lintState(sol *solution.Solution, result *Result, registry providerLookup) {
	if sol.State == nil {
		return
	}

	if sol.State.Load == nil && len(sol.State.Save) == 0 {
		result.addFinding(SeverityWarning, "state", "state",
			"the state block configures neither load nor save",
			"Add a state.load block to read state, state.save targets to write it, or remove the state block",
			"empty-state-config")
		return
	}

	lintStateLoad(sol, result, registry)
	lintStateRefs(sol, result, registry)
	lintStateSave(sol, result, registry)
	lintStateRequirements(sol, result)
}

// lintStateLoad validates the load block's provider and inputs.
func lintStateLoad(sol *solution.Solution, result *Result, registry providerLookup) {
	load := sol.State.Load
	if load == nil {
		return
	}
	if lintStateProvider(load.Provider, "state.load", result, registry,
		"missing-state-load-provider", "invalid-state-load-provider") {
		lintNilInputs(load.Inputs, "state.load", result)
	}
}

// lintStateProvider validates that a state provider name is set and refers to
// a registered provider with CapabilityState. location is the config path of
// the block naming the provider (e.g. "state.load" or "state.save[0]");
// missingRule/invalidRule name the findings for a missing/unregistered
// provider so each call site reports under its own rule name. Returns false
// when the provider name is empty, so the caller can skip provider-dependent
// checks (there is nothing to validate against an unspecified provider).
func lintStateProvider(name, location string, result *Result, registry providerLookup, missingRule, invalidRule string) bool {
	if name == "" {
		result.addFinding(SeverityError, "state", location+".provider",
			"state provider is not specified",
			"Set provider to a registered provider with CapabilityState (e.g., 'file')",
			missingRule)
		return false
	}

	prov, found := registry.Get(name)
	if !found {
		// If the provider is declared in bundle.plugins (or is an official
		// provider), it will be resolved at runtime. We cannot verify
		// capabilities at lint time, so skip the finding.
		if !registry.Has(name) {
			result.addFinding(SeverityError, "state", location+".provider",
				fmt.Sprintf("state provider '%s' not found in registry", name),
				"Use a registered provider with CapabilityState such as 'file' or 'http'. External providers like 'github' require an installed plugin",
				invalidRule)
		}
		return true
	}

	for _, capability := range prov.Descriptor().Capabilities {
		if capability == provider.CapabilityState {
			return true
		}
	}
	result.addFinding(SeverityError, "state", location+".provider",
		fmt.Sprintf("provider '%s' does not have CapabilityState", name),
		"Use a provider that implements CapabilityState",
		invalidRule)
	return true
}

// lintStateSave validates each save target. Targets are independent of the
// load block and of each other, so a problem with one does not block validating
// the rest.
func lintStateSave(sol *solution.Solution, result *Result, registry providerLookup) {
	for i, target := range sol.State.Save {
		location := fmt.Sprintf("state.save[%d]", i)
		lintSaveTargetShape(target, location, result)
		lintSaveTargetSource(sol, target, location, result, registry)
		lintNilInputs(target.Inputs, location, result)
		lintSaveTargetStateRefs(target, location, result)
		lintSaveTargetGitHubBranch(sol, target, location, result)
	}
}

// lintSaveTargetShape validates a save target's format, parameter narrowing,
// and checkpoint flag. Parameter narrowing is only meaningful under format:
// intent (narrowing the authoritative "full" document would silently drop a
// value still relied on for replay), include/exclude are mutually exclusive,
// and a checkpoint is only meaningful for a full-format target (an intent
// document carries no locks).
func lintSaveTargetShape(target state.SaveTarget, location string, result *Result) {
	format := target.Format
	if format == "" {
		format = state.FormatFull
	}

	// The format-dependent checks below only apply to a recognized format; an
	// unrecognized one is reported once, here.
	knownFormat := format == state.FormatFull || format == state.FormatIntent
	if !knownFormat {
		result.addFinding(SeverityError, "state", location+".format",
			fmt.Sprintf("unknown state save target format %q", target.Format),
			fmt.Sprintf("Use %q (default) or %q", state.FormatFull, state.FormatIntent),
			"invalid-state-format")
	}

	if p := target.Parameters; p != nil {
		if knownFormat && format != state.FormatIntent {
			result.addFinding(SeverityError, "state", location+".parameters",
				"parameter narrowing is only valid with format: intent",
				fmt.Sprintf("Remove %s.parameters, or set %s.format to %q -- narrowing a %q (or unset) target would silently drop parameters from the authoritative state document, breaking replay", location, location, state.FormatIntent, state.FormatFull),
				"invalid-state-parameter-narrowing")
		}
		if len(p.Include) > 0 && len(p.Exclude) > 0 {
			result.addFinding(SeverityError, "state", location+".parameters",
				fmt.Sprintf("%s.parameters.include and %s.parameters.exclude are mutually exclusive", location, location),
				"Set only one of include or exclude",
				"conflicting-state-parameter-narrowing")
		}
	}

	if target.Checkpoint && knownFormat && format != state.FormatFull {
		result.addFinding(SeverityError, "state", location+".checkpoint",
			fmt.Sprintf("checkpoint is only valid on a %q-format save target", state.FormatFull),
			fmt.Sprintf("Remove %s.checkpoint, or move checkpoint: true to a %q-format target -- a checkpoint locks immutable values, and a %q document carries no locks", location, state.FormatFull, format),
			"invalid-state-save-checkpoint")
	}
}

// lintSaveTargetSource validates where a save target writes: either through
// its own provider, or via extends: load (which inherits the load block's
// provider, already validated by lintStateLoad) -- never both.
func lintSaveTargetSource(sol *solution.Solution, target state.SaveTarget, location string, result *Result, registry providerLookup) {
	switch {
	case target.Extends == "":
		lintStateProvider(target.Provider, location, result, registry,
			"missing-state-save-provider", "invalid-state-save-provider")
	case target.Extends != state.ExtendsLoad:
		result.addFinding(SeverityError, "state", location+".extends",
			fmt.Sprintf("unsupported extends value %q", target.Extends),
			fmt.Sprintf("Set extends: %s, or remove extends and set provider instead", state.ExtendsLoad),
			"invalid-state-save-extends")
	case target.Provider != "":
		result.addFinding(SeverityError, "state", location+".extends",
			"extends and provider are mutually exclusive",
			fmt.Sprintf("Remove %s.provider to inherit the load block's provider, or remove extends to write through a different provider", location),
			"invalid-state-save-extends")
	case sol.State.Load == nil:
		result.addFinding(SeverityError, "state", location+".extends",
			fmt.Sprintf("extends: %s requires a state.load block", state.ExtendsLoad),
			"Add a state.load block, or remove extends and set provider and inputs on this target",
			"invalid-state-save-extends")
	}
}

// lintSaveTargetStateRefs flags save-target fields that reference the state
// being saved (__state), a circular dependency. Unlike load inputs, save-target
// fields may freely reference resolvers -- every resolver has run by save time.
func lintSaveTargetStateRefs(target state.SaveTarget, location string, result *Result) {
	check := func(vr *spec.ValueRef, field string) {
		if vr != nil && vr.ReferencesVariable("__state") {
			result.addFinding(SeverityError, "state", field,
				fmt.Sprintf("%s references the state being saved, creating a circular dependency", field),
				"Use a resolver reference (rslvr:) or CEL expression that does not depend on the state provider",
				"state-save-state-ref")
		}
	}

	check(target.Enabled, location+".enabled")
	keys := make([]string, 0, len(target.Inputs))
	for key := range target.Inputs {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		check(target.Inputs[key], location+".inputs."+key)
	}
}

// lintSaveTargetGitHubBranch fires an info hint when a save target writes
// through the github provider without a branch input: state is then saved to
// the branch it was loaded from (typically main) rather than a PR branch.
func lintSaveTargetGitHubBranch(sol *solution.Solution, target state.SaveTarget, location string, result *Result) {
	providerName := target.Provider
	if target.Extends == state.ExtendsLoad && sol.State.Load != nil {
		providerName = sol.State.Load.Provider
		if _, ok := sol.State.Load.Inputs["branch"]; ok {
			return
		}
	}
	if providerName != githubStateProvider {
		return
	}
	if _, ok := target.Inputs["branch"]; ok {
		return
	}
	result.addFinding(SeverityInfo, "state", location,
		"GitHub save target has no branch configured",
		"For PR workflows, set the branch on this target from a resolver:\n  inputs:\n    branch: { rslvr: <your-branch-resolver> }\nThis saves state to the same branch as your scaffolded files",
		"state-github-no-save-branch")
}

// lintStateRequirements checks that a solution relying on what only a full
// state document carries -- immutable resolver locks and action fingerprints
// -- both reads state back (a load block) and writes a full document (a
// full-format save target). It also hints when immutable values locked before
// workflow actions would be lost to a later action failure.
func lintStateRequirements(sol *solution.Solution, result *Result) {
	hasImmutable := solutionHasImmutableResolver(sol)
	usesFingerprints := solutionUsesFingerprints(sol)
	if !hasImmutable && !usesFingerprints {
		return
	}

	features := "action fingerprints"
	switch {
	case hasImmutable && usesFingerprints:
		features = "immutable resolvers and action fingerprints"
	case hasImmutable:
		features = "immutable resolvers"
	}

	if sol.State.Load == nil {
		result.addFinding(SeverityWarning, "state", "state.load",
			fmt.Sprintf("the solution uses %s but state has no load block, so saved values are never read back", features),
			"Add a state.load block that reads the full state document a save target writes (e.g. pair it with save: [{extends: load}])",
			"state-requires-load")
	}

	hasFullTarget, hasCheckpoint := false, false
	for _, target := range sol.State.Save {
		if target.Format == "" || target.Format == state.FormatFull {
			hasFullTarget = true
			// Only a full-format target can checkpoint; a checkpoint on any
			// other target is invalid-state-save-checkpoint and locks nothing.
			if target.Checkpoint {
				hasCheckpoint = true
			}
		}
	}
	if !hasFullTarget {
		result.addFinding(SeverityWarning, "state", "state.save",
			fmt.Sprintf("the solution uses %s but no save target writes the %q format, so they are never saved", features, state.FormatFull),
			fmt.Sprintf("Add a %q-format save target (e.g. extends: load); an %q document carries no resolver locks or fingerprints", state.FormatFull, state.FormatIntent),
			"state-requires-full-save")
	}

	if hasImmutable && sol.Spec.HasActions() && !hasCheckpoint {
		result.addFinding(SeverityInfo, "state", "state.save",
			"immutable values locked this run are saved only after every workflow action succeeds",
			"If an action can fail after creating something named from an immutable value, add checkpoint: true to a full-format save target so the value is kept for the next run",
			"immutable-without-checkpoint")
	}
}

// solutionHasImmutableResolver reports whether any resolver is immutable: true.
func solutionHasImmutableResolver(sol *solution.Solution) bool {
	for _, res := range sol.Spec.Resolvers {
		if res != nil && res.Immutable {
			return true
		}
	}
	return false
}

// solutionUsesFingerprints reports whether any workflow action (regular or
// finally) declares a fingerprint block.
func solutionUsesFingerprints(sol *solution.Solution) bool {
	if sol.Spec.Workflow == nil {
		return false
	}
	for _, group := range []map[string]*action.Action{sol.Spec.Workflow.Actions, sol.Spec.Workflow.Finally} {
		for _, act := range group {
			if act != nil && act.Fingerprint != nil {
				return true
			}
		}
	}
	return false
}

// lintStateRefs validates that state config fields evaluated at load time
// (state.enabled and load inputs) reference only state-INDEPENDENT resolvers.
//
// The engine resolves these fields in a pre-load pass, so references to
// state-independent resolvers are permitted. Two things are still errors:
//   - a reference to a state-DEPENDENT resolver (one that reads the state
//     snapshot, or transitively depends on one that does): it cannot run before
//     state is loaded, so this is a circular dependency;
//   - a reference to an undefined resolver: almost always a typo.
//
// Save targets are excluded here because they resolve at SAVE time (after all
// resolvers have run); lintSaveTargetStateRefs covers them.
func lintStateRefs(sol *solution.Solution, result *Result, registry providerLookup) {
	var lookup resolver.DescriptorLookup
	if registry != nil {
		lookup = registry.DescriptorLookup()
	}
	part := state.BuildPartition(sol.Spec.ResolversToSlice(), lookup, sol.Spec.Calls, state.ReadProviderName)

	check := func(vr *spec.ValueRef, location string) {
		if vr == nil {
			return
		}
		refs := make(map[string]bool)
		resolver.ExtractRefsFromValueRef(vr, refs)

		unknown := make([]string, 0)
		dependent := make([]string, 0)
		for ref := range refs {
			switch {
			case !part.IsKnown(ref):
				unknown = append(unknown, ref)
			case part.IsStateDependent(ref):
				dependent = append(dependent, ref)
			}
		}
		sort.Strings(unknown)
		sort.Strings(dependent)

		for _, ref := range unknown {
			result.addFinding(SeverityError, "state", location,
				fmt.Sprintf("%s references unknown resolver %q", location, ref),
				"Fix the resolver name, or remove the reference",
				"state-ref-unknown")
		}
		for _, ref := range dependent {
			result.addFinding(SeverityError, "state", location,
				fmt.Sprintf("%s references state-dependent resolver %q, which reads the state snapshot (or depends on one that does) and cannot run before state is loaded -- a circular dependency", location, ref),
				"Reference only a state-independent resolver, a CEL expression over __params, or a literal here",
				"state-ref-state-dependent")
		}
	}

	check(sol.State.Enabled, "state.enabled")

	if sol.State.Load == nil {
		return
	}
	inputKeys := make([]string, 0, len(sol.State.Load.Inputs))
	for key := range sol.State.Load.Inputs {
		inputKeys = append(inputKeys, key)
	}
	sort.Strings(inputKeys)
	for _, key := range inputKeys {
		check(sol.State.Load.Inputs[key], "state.load.inputs."+key)
	}
}

// lintImmutableResolvers checks that resolvers with immutable: true have a
// state block configured on the solution. Without state, immutable values
// cannot be persisted or verified across runs.
func lintImmutableResolvers(sol *solution.Solution, result *Result) {
	// A state block that configures neither load nor save persists nothing,
	// so it cannot honor the immutable contract any better than no block.
	var problem string
	switch {
	case sol.State == nil:
		problem = "no state block is configured on the solution"
	case sol.State.Load == nil && len(sol.State.Save) == 0:
		problem = "the solution's state block configures neither load nor save"
	default:
		return
	}
	for name, res := range sol.Spec.Resolvers {
		if res == nil || !res.Immutable {
			continue
		}
		location := fmt.Sprintf("resolvers.%s", name)
		result.addFinding(SeverityError, "state", location,
			fmt.Sprintf("resolver %q has immutable: true but %s", name, problem),
			"Add a state block with a load block and a full-format save target (e.g. save: [{extends: load}]) so the resolver value can be persisted and verified.",
			"immutable-requires-state")
	}
}
