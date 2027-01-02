// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package inspect

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/Masterminds/semver/v3"
	"github.com/oakwood-commons/scafctl/pkg/action"
	"github.com/oakwood-commons/scafctl/pkg/catalog"
	"github.com/oakwood-commons/scafctl/pkg/resolver"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/shellquote"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/solution/source"
	"github.com/oakwood-commons/scafctl/pkg/spec"
)

// ExplicitActionInfo describes an opt-in workflow action (explicit: true) and
// the CLI command to execute it selectively.
type ExplicitActionInfo struct {
	Name        string `json:"name" yaml:"name" doc:"Action name" maxLength:"150" example:"deploy" pattern:"^[a-zA-Z_][a-zA-Z0-9_-]*$" patternDescription:"Must start with letter/underscore, followed by alphanumerics, underscores, or hyphens"`
	Alias       string `json:"alias,omitempty" yaml:"alias,omitempty" doc:"Short alias accepted in place of the action name" maxLength:"100" example:"d" pattern:"^[a-zA-Z_][a-zA-Z0-9_-]*$" patternDescription:"Must start with letter/underscore, followed by alphanumerics, underscores, or hyphens"`
	Description string `json:"description,omitempty" yaml:"description,omitempty" doc:"Human-readable description of what the action does" maxLength:"512" example:"Deploy the application" pattern:"^[\\s\\S]*$" patternDescription:"Free-form action description"`
	Command     string `json:"command" yaml:"command" doc:"CLI command to run this opt-in action" maxLength:"2048" example:"scafctl run solution -f ./my-solution.yaml --action deploy" pattern:"^\\S.*$" patternDescription:"Non-empty CLI invocation command"`
}

// RunCommandInfo holds the structured result of analyzing a solution to
// determine how to run it. This is the domain representation used by
// CLI, MCP, and future API consumers.
type RunCommandInfo struct {
	// Command is the full CLI command string with all flags.
	Command string `json:"command" yaml:"command" doc:"Full CLI command to run the solution" maxLength:"2048" example:"scafctl run solution -f ./my-solution.yaml -r name=hello"`

	// Subcommand is the base command (e.g., "scafctl run solution").
	Subcommand string `json:"subcommand" yaml:"subcommand" doc:"Base CLI subcommand" maxLength:"128" example:"scafctl run solution"`

	// BaseCommand is the subcommand plus the resolved solution source
	// (e.g. "scafctl run solution -f ./my-solution.yaml"), without any example
	// parameter flags. Append parameter flags to this to build a runnable command
	// that targets the correct solution rather than relying on cwd auto-discovery.
	BaseCommand string `json:"baseCommand" yaml:"baseCommand" doc:"Subcommand plus the solution source (-f/name), without example params" maxLength:"1152" example:"scafctl run solution -f ./my-solution.yaml"`

	// CatalogCommand is the CLI command to run the solution by catalog name
	// once packaged or pulled into a catalog.
	CatalogCommand string `json:"catalogCommand,omitempty" yaml:"catalogCommand,omitempty" doc:"CLI command to run the solution by catalog name once packaged or pulled" maxLength:"2048" example:"scafctl run solution my-solution -r name=hello" pattern:"^\\S.*$" patternDescription:"Non-empty CLI invocation command"`

	// Explanation describes why this command variant was chosen.
	Explanation string `json:"explanation" yaml:"explanation" doc:"Why this command variant was chosen" maxLength:"512" example:"Solution has a workflow with actions"`

	// Parameters lists the parameter-type resolvers accepted by the solution.
	Parameters []ParamInfo `json:"parameters" yaml:"parameters" doc:"Parameter-type resolvers accepted by the solution" maxItems:"100"`

	// ExplicitActions lists opt-in workflow actions (explicit: true) and their
	// selective CLI commands.
	ExplicitActions []ExplicitActionInfo `json:"explicitActions,omitempty" yaml:"explicitActions,omitempty" doc:"Opt-in workflow actions (explicit: true) with selective --action commands" maxItems:"200"`

	// HasWorkflow indicates whether the solution has a workflow.
	HasWorkflow bool `json:"hasWorkflow" yaml:"hasWorkflow" doc:"Whether the solution has a workflow"`

	// HasResolvers indicates whether the solution has resolvers.
	HasResolvers bool `json:"hasResolvers" yaml:"hasResolvers" doc:"Whether the solution has resolvers"`

	// actionSource holds the pre-formatted source + selector flags for
	// 'run action <name>' commands (e.g. " -f ./sol.yaml" or
	// " -f app --catalog official --version '^1.0.0'").
	actionSource string
}

// RunCommandOption configures source selector flags in BuildRunCommand,
// BuildUsage, BuildUsageCommand, and BuildActionList.
type RunCommandOption func(*runCommandConfig)

type runCommandConfig struct {
	catalog         string
	version         string
	resolvedVersion string
	preRelease      bool
	includeInternal bool
	actionName      string
	cwd             string
	lookup          resolver.DescriptorLookup
	activeResolvers []*resolver.Resolver
	hasActiveRes    bool
}

// WithResolvers restricts parameter extraction in BuildUsage to parameters
// consumed by the provided active resolver set (including map-mode and alias
// keys), bypassing default-workflow filtering when set.
func WithResolvers(resolvers []*resolver.Resolver) RunCommandOption {
	return func(c *runCommandConfig) {
		c.activeResolvers = resolvers
		c.hasActiveRes = true
	}
}

// WithCatalog appends '--catalog <name>' to generated commands when the
// solution source is scoped to a specific catalog.
func WithCatalog(name string) RunCommandOption {
	return func(c *runCommandConfig) { c.catalog = name }
}

// WithVersionConstraint appends '--version <constraint>' to generated commands
// when the solution source is scoped by a semver constraint.
func WithVersionConstraint(constraint string) RunCommandOption {
	return func(c *runCommandConfig) { c.version = constraint }
}

// WithResolvedVersion records the concrete artifact version resolved from a
// catalog or registry so commands that accept 'name@version' rather than
// '--version' / '--pre-release' (such as 'get solution') target the exact
// inspected version when a constraint or pre-release selector was active.
func WithResolvedVersion(version string) RunCommandOption {
	return func(c *runCommandConfig) { c.resolvedVersion = version }
}

// WithPreRelease appends '--pre-release' to generated commands for catalog and
// remote registry sources when pre-release resolution was enabled.
func WithPreRelease(enabled bool) RunCommandOption {
	return func(c *runCommandConfig) { c.preRelease = enabled }
}

// WithIncludeInternal includes internal workflow actions and internal parameter
// resolvers in BuildRunCommand, BuildUsage, BuildUsageCommand, and BuildActionList.
func WithIncludeInternal(include bool) RunCommandOption {
	return func(c *runCommandConfig) { c.includeInternal = include }
}

// WithAction scopes BuildUsage to a single workflow action (matched by name or
// alias) and the parameters consumed by its transitive execution closure.
func WithAction(name string) RunCommandOption {
	return func(c *runCommandConfig) { c.actionName = name }
}

// WithDescriptorLookup supplies a custom provider descriptor lookup for static
// action-to-resolver dependency extraction in BuildUsage.
func WithDescriptorLookup(lookup resolver.DescriptorLookup) RunCommandOption {
	return func(c *runCommandConfig) { c.lookup = lookup }
}

// WithCwd appends '--cwd <dir>' to generated run commands so copied commands
// execute against the discovered project root rather than the caller's folder.
func WithCwd(dir string) RunCommandOption {
	return func(c *runCommandConfig) { c.cwd = dir }
}

// ParamInfo describes a parameter-type resolver that requires a user-provided value.
type ParamInfo struct {
	// Name is the CLI flag name used to supply this parameter (the parameter
	// provider's `inputs.key`, or the first of `inputs.keys`). This is what the
	// user passes via `-r <name>=value`. It may differ from the resolver's name.
	Name string `json:"name" yaml:"name" doc:"Parameter name (CLI flag key)" maxLength:"256" example:"projectName"`

	// ResolverName is the resolver's map-key name in spec.resolvers. CEL
	// when-clauses reference the resolver by this name (e.g. `_.<resolverName>`),
	// which is not necessarily the CLI key.
	ResolverName string `json:"resolverName,omitempty" yaml:"resolverName,omitempty" doc:"Resolver name (as referenced by _.<name> in expressions)" maxLength:"256"`

	Type        string `json:"type,omitempty" yaml:"type,omitempty" doc:"Parameter type" maxLength:"64" example:"string"`
	DisplayName string `json:"displayName,omitempty" yaml:"displayName,omitempty" doc:"Human-readable display name" maxLength:"80" example:"Project Name" pattern:"^[\\s\\S]*$" patternDescription:"Free-form display title"`
	Description string `json:"description,omitempty" yaml:"description,omitempty" doc:"Parameter description" maxLength:"512" example:"Name of the project to create"`
	Example     any    `json:"example,omitempty" yaml:"example,omitempty" doc:"Example value"`

	// Default is the literal default value declared on the parameter provider
	// (its "default" input) or the first reachable unconditional fallback step
	// when that step carries a static literal, if present.
	Default any `json:"default,omitempty" yaml:"default,omitempty" doc:"Default value when the parameter is not supplied"`

	// Required is true when the parameter has no default value and must be
	// supplied by the user.
	Required bool `json:"required,omitempty" yaml:"required,omitempty" doc:"Whether the parameter must be supplied"`

	// Sensitive indicates the parameter holds secret/credential material and
	// must be masked in interactive forms and never echoed as defaults/examples.
	Sensitive bool `json:"sensitive,omitempty" yaml:"sensitive,omitempty" doc:"Whether parameter value is sensitive and should be masked in UIs and logs"`

	// mapMode reports that this entry was expanded from a map-mode parameter
	// selector (keys + as: map), so resolver-level aggregate type, validation,
	// and allowed values do not apply to the individual key.
	mapMode bool
}

// BuildRunCommand analyzes a solution and returns the exact CLI command to run it,
// including any parameter-type resolvers that need values passed via -r flags.
// The binaryName parameter is used in the generated command (e.g., "scafctl" or a
// custom name when scafctl is embedded as a library).
// Returns nil and an error message if the solution has nothing to run.
func BuildRunCommand(sol *solution.Solution, path, binaryName string, opts ...RunCommandOption) (*RunCommandInfo, error) {
	if binaryName == "" {
		binaryName = settings.CliBinaryName
	}

	var cfg runCommandConfig
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}

	hasResolvers := sol.Spec.HasResolvers()
	hasWorkflow := sol.Spec.HasWorkflow()

	var command, explanation string
	switch {
	case hasWorkflow:
		command = binaryName + " run solution"
		explanation = "Solution has a workflow with actions — use 'run solution'"
	case hasResolvers:
		command = binaryName + " run resolver"
		explanation = "Solution has resolvers but no workflow — use 'run resolver'"
	default:
		return nil, fmt.Errorf("solution has neither resolvers nor a workflow")
	}

	// Find parameter-type resolvers and propagate sensitivity across every
	// consumer whose reachable parameter keys overlap a sensitive parameter key.
	definedResolvers := definedResolverSet(sol)
	sensitiveKeys, sensitiveResolvers := collectSensitiveParameters(context.Background(), sol)
	var parameters []ParamInfo
	if hasResolvers {
		names := make([]string, 0, len(sol.Spec.Resolvers))
		for name := range sol.Spec.Resolvers {
			names = append(names, name)
		}
		sort.Strings(names)

		for _, name := range names {
			rslvr := sol.Spec.Resolvers[name]
			if rslvr == nil || rslvr.Resolve == nil {
				continue
			}
			if rslvr.Internal && !cfg.includeInternal {
				continue
			}
			steps := trimLeadingDisabledSteps(rslvr.Resolve.With)
			if len(steps) == 0 {
				continue
			}
			if steps[0].Provider == "parameter" {
				firstStep := steps[0]
				if defAll, _ := parameterStepAllState(context.Background(), firstStep, definedResolvers); defAll {
					continue
				}
				inputs := firstStep.Inputs
				stepKeys, _ := parameterStepKeys(context.Background(), inputs, name, definedResolvers)
				_, resSensitive := sensitiveResolvers[name]
				if ParameterStepIsMapMode(firstStep) {
					seenKeys := make(map[string]struct{}, len(stepKeys))
					for _, key := range stepKeys {
						if key == "" {
							continue
						}
						if _, dup := seenKeys[key]; dup {
							continue
						}
						seenKeys[key] = struct{}{}
						_, keySensitive := sensitiveKeys[key]
						parameters = append(parameters, ParamInfo{
							Name:         key,
							ResolverName: name,
							Required:     false,
							Sensitive:    rslvr.Sensitive || keySensitive || resSensitive,
							mapMode:      true,
						})
					}
					continue
				}
				cliKey := parameterCLIKey(inputs, name)
				if len(stepKeys) > 0 {
					cliKey = stepKeys[0]
				}
				_, keySensitive := sensitiveKeys[cliKey]
				isSensitive := rslvr.Sensitive || keySensitive || resSensitive
				hasInputDefault := inputs != nil && inputs["default"] != nil
				hasFallback := hasGuaranteedFallback(steps)
				def := resolverDefaultValue(steps)
				ex := rslvr.Example
				if isSensitive {
					def = nil
					ex = nil
				}
				parameters = append(parameters, ParamInfo{
					Name:         cliKey,
					ResolverName: name,
					Type:         parameterEffectiveType(rslvr, inputs),
					DisplayName:  rslvr.DisplayName,
					Description:  rslvr.Description,
					Example:      ex,
					Default:      def,
					Required:     !hasInputDefault && !hasFallback,
					Sensitive:    isSensitive,
				})
			}
		}
	}

	// Build the source argument (how to point the command at this solution).
	// It is derived from how the solution was actually loaded, so catalog/URL
	// references become positional args and auto-discovery falls back to the
	// resolved path -- never a bogus "-f ./" or "-f ./my-catalog-ref".
	sourceVal, useFileFlag := resolveSolutionSource(sol, path)
	sourceArg := formatSourceArg(sourceVal, useFileFlag)
	selectorFlags := formatSelectorFlags(sol, sourceVal, useFileFlag, cfg)
	cwdFlag := ""
	if cfg.cwd != "" {
		cwdFlag = " --cwd " + shellQuote(cfg.cwd)
	}
	baseCommand := command
	if sourceArg != "" {
		baseCommand = command + " " + sourceArg + selectorFlags + cwdFlag
	} else if cwdFlag != "" {
		baseCommand = command + cwdFlag
	}
	actionSource := buildActionSourceFlags(sourceVal, selectorFlags+cwdFlag)
	if sourceVal == "" && cwdFlag != "" {
		actionSource = cwdFlag
	}

	var paramFlags strings.Builder
	for _, p := range parameters {
		if !p.Required {
			continue
		}
		if p.Example != nil {
			exampleVal := fmt.Sprintf("%v", p.Example)
			if hasWorkflow {
				// run solution uses -r flags
				paramFlags.WriteString(" -r ")
			} else {
				// run resolver uses positional key=value
				paramFlags.WriteByte(' ')
			}
			paramFlags.WriteString(shellquote.QuoteKeyValue(p.Name, exampleVal))
			continue
		}
		if hasWorkflow {
			// run solution uses -r flags
			fmt.Fprintf(&paramFlags, " -r %s=<value>", p.Name)
		} else {
			// run resolver uses positional key=value
			fmt.Fprintf(&paramFlags, " %s=<value>", p.Name)
		}
	}
	requiredFlags := paramFlags.String()
	fullCommand := baseCommand + requiredFlags

	var catalogCommand string
	if hasWorkflow && catalog.IsValidName(sol.Metadata.Name) && !action.AllActionsExplicit(sol.Spec.Workflow) {
		catalogCommand = command + " " + sol.Metadata.Name + requiredFlags
	}

	var explicitActions []ExplicitActionInfo
	if hasWorkflow && sol.Spec.Workflow != nil && len(sol.Spec.Workflow.Actions) > 0 {
		explicitNames := make([]string, 0)
		for name, act := range sol.Spec.Workflow.Actions {
			if act != nil && act.Explicit && (cfg.includeInternal || !act.Internal) {
				explicitNames = append(explicitNames, name)
			}
		}
		sort.Strings(explicitNames)
		if len(explicitNames) > 0 {
			explicitActions = make([]ExplicitActionInfo, 0, len(explicitNames))
			for _, name := range explicitNames {
				act := sol.Spec.Workflow.Actions[name]
				explicitActions = append(explicitActions, ExplicitActionInfo{
					Name:        name,
					Alias:       act.Alias,
					Description: act.Description,
					Command:     baseCommand + " --action " + shellQuote(name) + requiredFlags,
				})
			}
		}
	}

	return &RunCommandInfo{
		Command:         fullCommand,
		Subcommand:      command,
		BaseCommand:     baseCommand,
		CatalogCommand:  catalogCommand,
		Explanation:     explanation,
		Parameters:      parameters,
		ExplicitActions: explicitActions,
		HasWorkflow:     hasWorkflow,
		HasResolvers:    hasResolvers,
		actionSource:    actionSource,
	}, nil
}

// collectSensitiveParameters scans every reachable parameter read across all
// resolvers in sol (including internal resolvers, multi-key `inputs.keys`
// selectors, map-mode `keys` selectors, and fallback parameter steps) and
// computes the transitive closure of sensitive CLI parameter keys and sensitive
// resolvers across overlapping consumers.
func collectSensitiveParameters(ctx context.Context, sol *solution.Solution) (sensitiveKeys, sensitiveResolvers map[string]struct{}) {
	sensitiveKeys = make(map[string]struct{})
	sensitiveResolvers = make(map[string]struct{})
	if sol == nil || len(sol.Spec.Resolvers) == 0 {
		return sensitiveKeys, sensitiveResolvers
	}
	if ctx == nil {
		ctx = context.Background()
	}

	definedResolvers := definedResolverSet(sol)

	keysByResolver := make(map[string][]string, len(sol.Spec.Resolvers))
	readsAllByResolver := make(map[string]bool, len(sol.Spec.Resolvers))
	allKeysSensitive := false

	for name, rslvr := range sol.Spec.Resolvers {
		if rslvr == nil {
			continue
		}
		if rslvr.Sensitive {
			sensitiveResolvers[name] = struct{}{}
		}
		keys, readsAll := reachableParameterKeys(ctx, rslvr, name, definedResolvers)
		if len(keys) > 0 {
			keysByResolver[name] = keys
		}
		if readsAll {
			readsAllByResolver[name] = true
		}
		if rslvr.Sensitive {
			if readsAll {
				allKeysSensitive = true
			}
			for _, k := range keys {
				sensitiveKeys[k] = struct{}{}
			}
		}
	}

	if allKeysSensitive {
		for name, keys := range keysByResolver {
			sensitiveResolvers[name] = struct{}{}
			for _, k := range keys {
				sensitiveKeys[k] = struct{}{}
			}
		}
		for name := range readsAllByResolver {
			sensitiveResolvers[name] = struct{}{}
		}
		return sensitiveKeys, sensitiveResolvers
	}

	if len(sensitiveKeys) == 0 {
		return sensitiveKeys, sensitiveResolvers
	}

	// Propagate sensitivity transitively across resolvers with overlapping
	// parameter key sets or reachable `all: true` / dynamic-selector reads.
	changed := true
	for changed {
		changed = false
		for name, rslvr := range sol.Spec.Resolvers {
			if rslvr == nil {
				continue
			}
			keys := keysByResolver[name]
			overlaps := readsAllByResolver[name] && len(sensitiveKeys) > 0
			if !overlaps {
				for _, k := range keys {
					if _, ok := sensitiveKeys[k]; ok {
						overlaps = true
						break
					}
				}
			}
			if !overlaps {
				continue
			}
			if _, already := sensitiveResolvers[name]; !already {
				sensitiveResolvers[name] = struct{}{}
				changed = true
			}
			for _, k := range keys {
				if _, already := sensitiveKeys[k]; !already {
					sensitiveKeys[k] = struct{}{}
					changed = true
				}
			}
		}
	}

	return sensitiveKeys, sensitiveResolvers
}

// reachableParameterKeys returns all statically resolvable CLI parameter keys
// read by reachable parameter-provider steps in rslvr, plus readsWildcard when
// any reachable parameter step sets `all: true` or uses an unresolvable dynamic
// `key`/`keys` selector.
func reachableParameterKeys(
	ctx context.Context,
	rslvr *resolver.Resolver,
	resolverName string,
	definedResolvers map[string]struct{},
) ([]string, bool) {
	if rslvr == nil || isStaticallyDisabledCondition(rslvr.When) ||
		rslvr.Resolve == nil || isStaticallyDisabledCondition(rslvr.Resolve.When) {
		return nil, false
	}

	seen := make(map[string]struct{})
	var keys []string
	readsWildcard := false

	for _, step := range rslvr.Resolve.With {
		if isStaticallyDisabledStep(step) {
			continue
		}
		if step.Provider == "parameter" {
			defAll, mayAll := parameterStepAllState(ctx, step, definedResolvers)
			if defAll {
				readsWildcard = true
			} else {
				if mayAll {
					readsWildcard = true
				}
				stepKeys, hasUnresolved := parameterStepKeys(ctx, step.Inputs, resolverName, definedResolvers)
				if hasUnresolved {
					readsWildcard = true
				}
				for _, k := range stepKeys {
					if _, dup := seen[k]; !dup {
						seen[k] = struct{}{}
						keys = append(keys, k)
					}
				}
			}
		}
		if !stepMayFallThrough(step) {
			break
		}
	}

	return keys, readsWildcard
}

func definedResolverSet(sol *solution.Solution) map[string]struct{} {
	if sol == nil || len(sol.Spec.Resolvers) == 0 {
		return nil
	}
	out := make(map[string]struct{}, len(sol.Spec.Resolvers))
	for name, rslvr := range sol.Spec.Resolvers {
		if rslvr != nil && name != "" {
			out[name] = struct{}{}
		}
	}
	return out
}

// parameterStepAllState evaluates step.Inputs["all"] statically when possible.
// It returns definitelyAll=true when `all` resolves statically to true, and
// maybeAll=true when `all` is either statically true or an unresolved dynamic
// ValueRef that could evaluate to true at runtime.
func parameterStepAllState(
	ctx context.Context,
	step resolver.ProviderSource,
	definedResolvers map[string]struct{},
) (definitelyAll, maybeAll bool) {
	if step.Inputs == nil {
		return false, false
	}
	allRef, ok := step.Inputs["all"]
	if !ok || allRef == nil {
		return false, false
	}
	val, resolved := resolveSelectorValue(ctx, allRef, nil, definedResolvers)
	if !resolved {
		return false, true
	}
	if val == nil {
		return false, false
	}
	if b, isBool := val.(bool); isBool {
		return b, b
	}
	return false, false
}

func parameterStepKeys(
	ctx context.Context,
	inputs map[string]*resolver.ValueRef,
	fallbackName string,
	definedResolvers map[string]struct{},
) ([]string, bool) {
	var keys []string
	hasSelector := false
	hasUnresolved := false

	if inputs != nil {
		if ref, ok := inputs["key"]; ok && ref != nil {
			hasSelector = true
			if val, resolved := resolveSelectorValue(ctx, ref, nil, definedResolvers); resolved {
				if s, isStr := val.(string); isStr && s != "" {
					keys = append(keys, s)
				}
			} else {
				hasUnresolved = true
			}
		}
		if ref, ok := inputs["keys"]; ok && ref != nil {
			hasSelector = true
			if val, resolved := resolveSelectorValue(ctx, ref, nil, definedResolvers); resolved {
				switch v := val.(type) {
				case []any:
					for _, e := range v {
						if s, isStr := e.(string); isStr && s != "" {
							keys = append(keys, s)
						} else if !isStr {
							hasUnresolved = true
						}
					}
				case []string:
					for _, s := range v {
						if s != "" {
							keys = append(keys, s)
						}
					}
				default:
					hasUnresolved = true
				}
			} else {
				hasUnresolved = true
			}
		}
	}

	if !hasSelector && fallbackName != "" {
		return []string{fallbackName}, false
	}
	return keys, hasUnresolved
}

func stepMayFallThrough(step resolver.ProviderSource) bool {
	if !isUnconditionalStep(step) {
		return true
	}
	if step.ContinueOnError != nil && step.ContinueOnError.Expr != nil {
		return strings.TrimSpace(string(*step.ContinueOnError.Expr)) != "false"
	}
	return step.OnError != resolver.ErrorBehaviorFail
}

func isCatalogOrRemoteSource(sol *solution.Solution, sourceVal string, useFileFlag bool) bool {
	if sourceVal == "" || useFileFlag {
		return false
	}
	if sol != nil {
		resolved := sol.GetPath()
		if strings.HasPrefix(resolved, "catalog:") || strings.HasPrefix(resolved, "remote:") {
			return true
		}
	}
	return strings.HasPrefix(sourceVal, "oci://") || !strings.Contains(sourceVal, "://")
}

func formatSelectorFlags(sol *solution.Solution, sourceVal string, useFileFlag bool, cfg runCommandConfig) string {
	if !isCatalogOrRemoteSource(sol, sourceVal, useFileFlag) {
		return ""
	}
	var b strings.Builder
	if cfg.catalog != "" {
		b.WriteString(" --catalog ")
		b.WriteString(shellQuote(cfg.catalog))
	}
	if cfg.version != "" {
		b.WriteString(" --version ")
		b.WriteString(shellQuote(cfg.version))
	}
	if cfg.preRelease {
		b.WriteString(" --pre-release")
	}
	return b.String()
}

func formatSourceArg(sourceVal string, useFileFlag bool) string {
	if sourceVal == "" {
		return ""
	}
	if useFileFlag {
		return "-f " + shellQuote(sourceVal)
	}
	return shellQuote(sourceVal)
}

// BuildUsageCommand returns the shell-safe 'get solution --usage' CLI command
// targeting the given solution source, including any catalog or version
// selectors. Pass WithIncludeInternal(true) to append '--all'.
func BuildUsageCommand(sol *solution.Solution, path, binaryName string, opts ...RunCommandOption) string {
	if binaryName == "" {
		binaryName = settings.CliBinaryName
	}
	var cfg runCommandConfig
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}

	cmd := binaryName + " get solution --usage"
	if cfg.includeInternal {
		cmd += " --all"
	}

	sourceVal, useFileFlag := resolveSolutionSource(sol, path)
	if sourceVal == "" {
		return cmd
	}

	var selectorFlags string
	if isCatalogOrRemoteSource(sol, sourceVal, useFileFlag) {
		if cfg.version != "" || cfg.preRelease {
			if base, unpinned := unpinnedRefBase(sourceVal); unpinned {
				if pinned := usagePinnedVersion(sol, cfg); pinned != "" {
					sourceVal = base + "@" + pinned
				}
			}
		}
		if cfg.catalog != "" {
			selectorFlags = " --catalog " + shellQuote(cfg.catalog)
		}
	}

	return cmd + " " + formatSourceArg(sourceVal, useFileFlag) + selectorFlags
}

func unpinnedRefBase(sourceVal string) (string, bool) {
	ref := strings.TrimPrefix(sourceVal, "oci://")
	if atIdx := strings.LastIndex(ref, "@"); atIdx >= 0 {
		if strings.EqualFold(ref[atIdx+1:], "latest") {
			return sourceVal[:len(sourceVal)-len(ref[atIdx:])], true
		}
		return "", false
	}
	if slashIdx := strings.LastIndex(ref, "/"); slashIdx >= 0 {
		if colonIdx := strings.LastIndex(ref, ":"); colonIdx > slashIdx {
			if strings.EqualFold(ref[colonIdx+1:], "latest") {
				return sourceVal[:len(sourceVal)-len(ref[colonIdx:])], true
			}
			return "", false
		}
	}
	return sourceVal, true
}

func usagePinnedVersion(sol *solution.Solution, cfg runCommandConfig) string {
	if cfg.resolvedVersion != "" {
		return cfg.resolvedVersion
	}
	if sol != nil && sol.Metadata.Version != nil {
		return sol.Metadata.Version.String()
	}
	if cfg.version != "" {
		if v, err := semver.NewVersion(cfg.version); err == nil {
			return v.String()
		}
	}
	return ""
}

func buildActionSourceFlags(sourceVal, selectorFlags string) string {
	if sourceVal == "" {
		return ""
	}
	flag := "-f"
	if c, err := source.Classify(sourceVal); err == nil && c.Kind.IsReference() {
		flag = "-s"
	}
	return " " + flag + " " + shellQuote(sourceVal) + selectorFlags
}

// resolveSolutionSource determines the raw source argument value and whether
// 'run solution'/'run resolver' takes it via '-f' (local files, stdin, and
// auto-discovery) or positionally (catalog names, remote OCI refs, and URLs).
// Whitespace in file paths is preserved verbatim so shellQuote can quote the
// exact filename without altering it.
func resolveSolutionSource(sol *solution.Solution, rawPath string) (string, bool) {
	resolved := ""
	if sol != nil {
		resolved = sol.GetPath()
	}

	// Catalog reference: run solution accepts the bare name positionally.
	if ref, ok := strings.CutPrefix(resolved, "catalog:"); ok {
		// catalogPath may be "catalog:<name[@ver]>" or "catalog:<cat>:<name[@ver]>".
		if c, err := source.Classify(rawPath); err == nil && c.Kind.IsReference() {
			return rawPath, false
		}
		if i := strings.LastIndex(ref, ":"); i >= 0 {
			ref = ref[i+1:]
		}
		if ref == "" {
			return "", false
		}
		return ref, false
	}
	// Remote OCI reference: positional.
	if ref, ok := strings.CutPrefix(resolved, "remote:"); ok {
		if rawPath != "" {
			return rawPath, false
		}
		if ref == "" {
			return "", false
		}
		return ref, false
	}
	// URL: positional (no ./ prefixing).
	if strings.Contains(resolved, "://") {
		return resolved, false
	}
	if strings.Contains(rawPath, "://") {
		return rawPath, false
	}

	// Local file. Prefer the user's own -f path when they gave one (preserves
	// their relative form and any intentional whitespace); otherwise fall back
	// to the resolved discovery path.
	filePath := rawPath
	if filePath == "" {
		filePath = resolved
	}
	if filePath == "" {
		return "", false
	}
	if filePath == "-" {
		return "-", true
	}
	// Ensure relative paths have a "./" prefix so chat UIs do not auto-linkify
	// bare filenames into content-reference URLs.
	if !strings.HasPrefix(filePath, "/") && !strings.HasPrefix(filePath, "./") &&
		!strings.HasPrefix(filePath, "../") && !strings.Contains(filePath, "://") {
		filePath = "./" + filePath
	}
	return filePath, true
}

// maxLiteralInspectDepth bounds recursion when checking nested maps and slices
// for embedded ValueRef wrappers.
const maxLiteralInspectDepth = 32

// IsLiteralValueRef reports whether ref holds a plain static literal rather
// than a dynamic expression, template, resolver, or credential reference
// (including nested ValueRef wrappers inside literal maps or slices).
func IsLiteralValueRef(ref *resolver.ValueRef) bool {
	return ref != nil &&
		ref.Expr == nil && ref.Tmpl == nil && ref.Resolver == nil &&
		ref.Secret == nil && ref.Token == nil && ref.Literal != nil &&
		!containsNestedValueRef(ref.Literal, 0)
}

func containsNestedValueRef(val any, depth int) bool {
	if depth > maxLiteralInspectDepth {
		return true
	}
	switch v := val.(type) {
	case map[string]any:
		if spec.IsValueRefMap(v) {
			return true
		}
		for _, elem := range v {
			if containsNestedValueRef(elem, depth+1) {
				return true
			}
		}
	case []any:
		for _, elem := range v {
			if containsNestedValueRef(elem, depth+1) {
				return true
			}
		}
	}
	return false
}

// StepAllowsGuaranteedFallthrough reports whether a resolve source continues to
// the next fallback source when it is skipped or fails. Statically disabled
// sources (when: false) skip directly to the next source regardless of error
// policy; otherwise errors continue by default unless onError is "fail" or
// continueOnError is set to a non-"true" expression (continueOnError wins when
// both are set).
func StepAllowsGuaranteedFallthrough(step resolver.ProviderSource) bool {
	if isStaticallyDisabledStep(step) {
		return true
	}
	if step.ContinueOnError != nil && step.ContinueOnError.Expr != nil {
		return strings.TrimSpace(string(*step.ContinueOnError.Expr)) == "true"
	}
	return step.OnError != resolver.ErrorBehaviorFail
}

// resolverDefaultValue extracts the literal default value for a parameter
// resolver: stopping at steps[0]'s declared "default" input when present
// (returning nil when dynamic), or stopping at the first reachable
// unconditional fallback step (returning its literal when static/defaulted, or
// nil when dynamic or when an earlier source blocks fallthrough on error).
func resolverDefaultValue(steps []resolver.ProviderSource) any {
	steps = trimLeadingDisabledSteps(steps)
	if len(steps) == 0 {
		return nil
	}
	if steps[0].Inputs != nil {
		if defRef, ok := steps[0].Inputs["default"]; ok && defRef != nil {
			if IsLiteralValueRef(defRef) {
				return defRef.Literal
			}
			return nil
		}
	}
	if ParameterStepIsMapMode(steps[0]) || !StepAllowsGuaranteedFallthrough(steps[0]) {
		return nil
	}
	for _, step := range steps[1:] {
		if !isUnconditionalStep(step) {
			if !StepAllowsGuaranteedFallthrough(step) {
				return nil
			}
			continue
		}
		switch step.Provider {
		case "static":
			if step.Inputs != nil {
				if valRef, ok := step.Inputs["value"]; ok && IsLiteralValueRef(valRef) {
					return valRef.Literal
				}
			}
			return nil
		case "parameter":
			if step.Inputs != nil {
				if defRef, ok := step.Inputs["default"]; ok && defRef != nil {
					if IsLiteralValueRef(defRef) {
						return defRef.Literal
					}
					return nil
				}
			}
			if ParameterStepIsMapMode(step) || !StepAllowsGuaranteedFallthrough(step) {
				return nil
			}
		default:
			return nil
		}
	}
	return nil
}

func isUnconditionalStep(step resolver.ProviderSource) bool {
	return step.When == nil || step.When.Expr == nil || strings.TrimSpace(string(*step.When.Expr)) == "true"
}

func isStaticallyDisabledCondition(cond *resolver.Condition) bool {
	return cond != nil && cond.Expr != nil && strings.TrimSpace(string(*cond.Expr)) == "false"
}

func isStaticallyDisabledStep(step resolver.ProviderSource) bool {
	return isStaticallyDisabledCondition(step.When)
}

// FilterEnabledResolvers returns the subset of resolvers that are not
// statically disabled via a constant false when-condition on either the
// resolver or its resolve block.
func FilterEnabledResolvers(resolvers []*resolver.Resolver) []*resolver.Resolver {
	if resolvers == nil {
		return nil
	}
	enabled := make([]*resolver.Resolver, 0, len(resolvers))
	for _, r := range resolvers {
		if r == nil {
			continue
		}
		if isStaticallyDisabledCondition(r.When) {
			continue
		}
		if r.Resolve != nil && isStaticallyDisabledCondition(r.Resolve.When) {
			continue
		}
		enabled = append(enabled, r)
	}
	return enabled
}

// ParameterAliases inspects enabled parameter-backed resolvers and returns a map
// from each canonical CLI parameter name (first candidate key) to its ordered
// candidate key list (including the canonical key and all aliases from keys: [...]
// or fallthrough parameter steps). Only parameters with at least one alias are
// included.
func ParameterAliases(ctx context.Context, resolvers []*resolver.Resolver, params map[string]any) map[string][]string {
	if ctx == nil {
		ctx = context.Background()
	}
	if ctx.Err() != nil {
		return nil
	}

	sorted := make([]*resolver.Resolver, 0, len(resolvers))
	definedResolvers := make(map[string]struct{}, len(resolvers))
	for _, r := range resolvers {
		if r != nil {
			sorted = append(sorted, r)
			if r.Name != "" {
				definedResolvers[r.Name] = struct{}{}
			}
		}
	}
	sort.Slice(sorted, func(i, j int) bool {
		return sorted[i].Name < sorted[j].Name
	})

	aliases := make(map[string][]string)
	for _, rslvr := range sorted {
		if ctx.Err() != nil {
			return aliases
		}
		if isStaticallyDisabledCondition(rslvr.When) || rslvr.Resolve == nil || isStaticallyDisabledCondition(rslvr.Resolve.When) {
			continue
		}
		steps := trimLeadingDisabledSteps(rslvr.Resolve.With)
		if len(steps) == 0 || steps[0].Provider != "parameter" || ParameterStepIsMapMode(steps[0]) {
			continue
		}
		candidates := resolverCandidateKeys(ctx, steps, rslvr.Name, params, definedResolvers)
		if len(candidates) < 2 {
			continue
		}
		canonical := candidates[0]
		if existing, ok := aliases[canonical]; ok {
			seen := make(map[string]struct{}, len(existing))
			for _, k := range existing {
				seen[k] = struct{}{}
			}
			for _, k := range candidates {
				if _, dup := seen[k]; !dup {
					seen[k] = struct{}{}
					existing = append(existing, k)
				}
			}
			aliases[canonical] = existing
		} else {
			aliases[canonical] = candidates
		}
	}
	if len(aliases) == 0 {
		return nil
	}
	return aliases
}

// MissingParameters inspects resolvers and returns the sorted list of missing
// CLI parameter keys and their optional human-readable descriptions for any
// active parameter-type resolver whose value is neither supplied in params nor
// backed by a default or guaranteed fallback step. Dynamic key/keys selectors
// that do not reference defined resolvers are evaluated under ctx (honoring
// cancellation and any CEL cost limit carried on ctx).
func MissingParameters(ctx context.Context, resolvers []*resolver.Resolver, params map[string]any) ([]string, map[string]string) {
	if ctx == nil {
		ctx = context.Background()
	}
	if ctx.Err() != nil {
		return nil, nil
	}

	sorted := make([]*resolver.Resolver, 0, len(resolvers))
	definedResolvers := make(map[string]struct{}, len(resolvers))
	for _, r := range resolvers {
		if r != nil {
			sorted = append(sorted, r)
			if r.Name != "" {
				definedResolvers[r.Name] = struct{}{}
			}
		}
	}
	sort.Slice(sorted, func(i, j int) bool {
		return sorted[i].Name < sorted[j].Name
	})

	var missingNames []string
	seen := make(map[string]struct{})
	descriptions := make(map[string]string)

	for _, rslvr := range sorted {
		if ctx.Err() != nil {
			return nil, nil
		}
		if isStaticallyDisabledCondition(rslvr.When) || rslvr.Resolve == nil || isStaticallyDisabledCondition(rslvr.Resolve.When) {
			continue
		}
		steps := trimLeadingDisabledSteps(rslvr.Resolve.With)
		if len(steps) == 0 || steps[0].Provider != "parameter" {
			continue
		}
		firstStep := steps[0]
		if ParameterStepIsMapMode(firstStep) {
			continue
		}
		if firstStep.Inputs != nil && firstStep.Inputs["default"] != nil {
			continue
		}
		if hasGuaranteedFallback(steps) {
			continue
		}

		candidates := resolverCandidateKeys(ctx, steps, rslvr.Name, params, definedResolvers)
		if len(candidates) == 0 || hasAnyProvidedParameter(candidates, params) {
			continue
		}

		cliKey := candidates[0]
		if _, dup := seen[cliKey]; !dup {
			seen[cliKey] = struct{}{}
			missingNames = append(missingNames, cliKey)
		}
		if _, hasDesc := descriptions[cliKey]; !hasDesc && rslvr.Description != "" {
			descriptions[cliKey] = rslvr.Description
		}
	}

	if len(missingNames) == 0 {
		return nil, nil
	}
	sort.Strings(missingNames)
	return missingNames, descriptions
}

func resolverCandidateKeys(
	ctx context.Context,
	steps []resolver.ProviderSource,
	resolverName string,
	params map[string]any,
	definedResolvers map[string]struct{},
) []string {
	candidates := parameterCandidateKeys(ctx, steps[0].Inputs, resolverName, params, definedResolvers)
	if len(steps) < 2 || !StepAllowsGuaranteedFallthrough(steps[0]) {
		return candidates
	}
	seen := make(map[string]struct{}, len(candidates))
	for _, k := range candidates {
		seen[k] = struct{}{}
	}
	for _, step := range steps[1:] {
		if isUnconditionalStep(step) && step.Provider == "parameter" && !ParameterStepIsMapMode(step) {
			for _, k := range parameterCandidateKeys(ctx, step.Inputs, resolverName, params, definedResolvers) {
				if _, dup := seen[k]; !dup {
					seen[k] = struct{}{}
					candidates = append(candidates, k)
				}
			}
		}
		if !StepAllowsGuaranteedFallthrough(step) {
			break
		}
	}
	return candidates
}

func parameterCandidateKeys(
	ctx context.Context,
	inputs map[string]*resolver.ValueRef,
	fallbackName string,
	params map[string]any,
	definedResolvers map[string]struct{},
) []string {
	seen := make(map[string]struct{})
	var candidates []string
	add := func(k string) {
		if k == "" {
			return
		}
		if _, dup := seen[k]; dup {
			return
		}
		seen[k] = struct{}{}
		candidates = append(candidates, k)
	}

	hasSelector := false
	if inputs != nil {
		if ref, ok := inputs["key"]; ok && ref != nil {
			hasSelector = true
			if val, resolved := resolveSelectorValue(ctx, ref, params, definedResolvers); resolved {
				if s, isStr := val.(string); isStr {
					add(s)
				}
			}
		}
		if ref, ok := inputs["keys"]; ok && ref != nil {
			hasSelector = true
			if val, resolved := resolveSelectorValue(ctx, ref, params, definedResolvers); resolved {
				switch v := val.(type) {
				case []any:
					for _, e := range v {
						if s, isStr := e.(string); isStr {
							add(s)
						}
					}
				case []string:
					for _, s := range v {
						add(s)
					}
				}
			}
		}
	}

	if !hasSelector && fallbackName != "" {
		return []string{fallbackName}
	}
	return candidates
}

func resolveSelectorValue(
	ctx context.Context,
	ref *resolver.ValueRef,
	params map[string]any,
	definedResolvers map[string]struct{},
) (any, bool) {
	if ref == nil || ctx.Err() != nil || ref.ContainsCredentialRef() {
		return nil, false
	}
	if IsLiteralValueRef(ref) {
		switch v := ref.Literal.(type) {
		case string, []string, []any, bool:
			return v, true
		}
	}
	if selectorReferencesResolver(ref, definedResolvers) {
		return nil, false
	}
	evalData := params
	if evalData == nil {
		evalData = map[string]any{}
	}
	val, err := ref.Resolve(ctx, evalData, nil)
	if err != nil {
		return nil, false
	}
	return val, true
}

func selectorReferencesResolver(ref *resolver.ValueRef, definedResolvers map[string]struct{}) bool {
	deps := make(map[string]bool)
	if resolver.ExtractWrapperRefsFromValueRef(ref, deps) {
		return true
	}
	for dep := range deps {
		if _, exists := definedResolvers[dep]; exists {
			return true
		}
	}
	return false
}

func hasAnyProvidedParameter(candidates []string, params map[string]any) bool {
	if len(params) == 0 {
		return false
	}
	for _, name := range candidates {
		if _, exists := params[name]; exists {
			return true
		}
	}
	return false
}

func trimLeadingDisabledSteps(steps []resolver.ProviderSource) []resolver.ProviderSource {
	for len(steps) > 0 && isStaticallyDisabledStep(steps[0]) {
		steps = steps[1:]
	}
	return steps
}

// parameterStepIsAllMode reports whether a parameter step sets "all: true",
// which captures every CLI parameter as a map rather than reading a named key.
func parameterStepIsAllMode(step resolver.ProviderSource) bool {
	if step.Inputs == nil {
		return false
	}
	if allRef, ok := step.Inputs["all"]; ok && allRef != nil {
		if b, isBool := allRef.Literal.(bool); isBool && b {
			return true
		}
	}
	return false
}

// ParameterStepIsMapMode reports whether a parameter step reads a map instead
// of a required scalar ("all: true" or "keys" + "as: map"), which never fails
// when keys are omitted on the CLI.
func ParameterStepIsMapMode(step resolver.ProviderSource) bool {
	if parameterStepIsAllMode(step) {
		return true
	}
	if step.Inputs == nil {
		return false
	}
	if asRef, ok := step.Inputs["as"]; ok && asRef != nil {
		if s, isStr := asRef.Literal.(string); isStr && s == "map" {
			if _, hasKeys := step.Inputs["keys"]; hasKeys {
				return true
			}
		}
	}
	return false
}

// hasGuaranteedFallback reports whether steps[1:] contain a reachable
// unconditional fallback step (respecting continueOnError / onError policies on
// steps[0] and every preceding step) whose provider is either non-parameter or
// a parameter step with a default/map-mode configuration.
func hasGuaranteedFallback(steps []resolver.ProviderSource) bool {
	if len(steps) < 2 || !StepAllowsGuaranteedFallthrough(steps[0]) {
		return false
	}
	for _, step := range steps[1:] {
		if isUnconditionalStep(step) {
			if step.Provider != "parameter" {
				return true
			}
			if (step.Inputs != nil && step.Inputs["default"] != nil) || ParameterStepIsMapMode(step) {
				return true
			}
		}
		if !StepAllowsGuaranteedFallthrough(step) {
			return false
		}
	}
	return false
}

// parameterEffectiveType returns the pre-transform parameter input type when an
// active transform phase sits between CLI input and resolver output; otherwise
// it prefers the resolver's declared type and falls back to the parameter
// provider step's literal type input.
func parameterEffectiveType(rslvr *resolver.Resolver, inputs map[string]*resolver.ValueRef) string {
	stepType := parameterStepType(inputs)
	if resolverHasActiveTransform(rslvr) {
		return stepType
	}
	if rslvr != nil && rslvr.Type != "" {
		return string(rslvr.Type)
	}
	return stepType
}

func parameterStepType(inputs map[string]*resolver.ValueRef) string {
	if inputs == nil {
		return ""
	}
	ref := inputs["type"]
	if !IsLiteralValueRef(ref) {
		return ""
	}
	raw, ok := ref.Literal.(string)
	if !ok {
		return ""
	}
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "string":
		return "string"
	case "int", "integer":
		return "int"
	case "float", "number":
		return "float"
	case "bool", "boolean":
		return "bool"
	case "csv":
		return "array"
	default:
		return ""
	}
}

// parameterCLIKey returns the CLI flag name a user passes to supply this
// parameter (`-r <key>=value`). The parameter provider looks up values by
// `inputs.key` (preferred) or the first of `inputs.keys`; only that key -- not
// the resolver's map-key name -- matches a CLI-provided parameter. Falls back to
// the resolver name when neither is a usable string literal.
func parameterCLIKey(inputs map[string]*resolver.ValueRef, resolverName string) string {
	if inputs != nil {
		if ref, ok := inputs["key"]; ok && ref != nil {
			if s, isStr := ref.Literal.(string); isStr && s != "" {
				return s
			}
		}
		if ref, ok := inputs["keys"]; ok && ref != nil {
			if first, isStr := firstStringInLiteral(ref.Literal); isStr {
				return first
			}
		}
	}
	return resolverName
}

// firstStringInLiteral returns the first string element of a literal list value
// (e.g. an `inputs.keys` array). Handles []any and []string shapes.
func firstStringInLiteral(lit any) (string, bool) {
	switch v := lit.(type) {
	case []any:
		for _, e := range v {
			if s, ok := e.(string); ok && s != "" {
				return s, true
			}
		}
	case []string:
		for _, s := range v {
			if s != "" {
				return s, true
			}
		}
	}
	return "", false
}
