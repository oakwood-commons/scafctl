// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

// Package inspect provides business logic for inspecting and explaining solutions.
// This package is the shared domain layer used by CLI, MCP, and future API consumers.
package inspect

import (
	"context"
	"fmt"
	"path/filepath"
	"sort"

	"github.com/oakwood-commons/scafctl/pkg/action"
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/logger"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/provider/builtin"
	"github.com/oakwood-commons/scafctl/pkg/resolver"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/solution/bundler"
	"github.com/oakwood-commons/scafctl/pkg/solution/load"
	"github.com/oakwood-commons/scafctl/pkg/solution/source"
	"github.com/oakwood-commons/scafctl/pkg/sourcepos"
	"github.com/oakwood-commons/scafctl/pkg/spec"
	"github.com/oakwood-commons/scafctl/pkg/state"
)

// SolutionExplanation holds structured explanation data for a solution.
// This can be serialized to JSON/YAML or formatted for terminal output.
type SolutionExplanation struct {
	Name        string `json:"name" yaml:"name" doc:"Solution name" maxLength:"256" example:"my-solution"`
	DisplayName string `json:"displayName,omitempty" yaml:"displayName,omitempty" doc:"Human-readable display name" maxLength:"256" example:"My Solution"`
	Version     string `json:"version" yaml:"version" doc:"Solution version" maxLength:"64" example:"1.0.0"`
	Description string `json:"description,omitempty" yaml:"description,omitempty" doc:"Solution description" maxLength:"2048" example:"Deploys infrastructure"`
	Category    string `json:"category,omitempty" yaml:"category,omitempty" doc:"Solution category" maxLength:"128" example:"infrastructure"`
	Path        string `json:"path,omitempty" yaml:"path,omitempty" doc:"Source file path" maxLength:"512" example:"./solution.yaml"`

	Catalog *CatalogInfo `json:"catalog,omitempty" yaml:"catalog,omitempty" doc:"Catalog visibility info"`

	Resolvers       []ResolverInfo       `json:"resolvers,omitempty" yaml:"resolvers,omitempty" doc:"Resolver configurations" maxItems:"1000"`
	Actions         []ActionInfo         `json:"actions,omitempty" yaml:"actions,omitempty" doc:"Action configurations" maxItems:"1000"`
	Finally         []ActionInfo         `json:"finally,omitempty" yaml:"finally,omitempty" doc:"Finally/cleanup actions" maxItems:"100"`
	WorkflowOutputs []WorkflowOutputInfo `json:"workflowOutputs,omitempty" yaml:"workflowOutputs,omitempty" doc:"Declared workflow outputs" maxItems:"100"`

	Source      string            `json:"source,omitempty" yaml:"source,omitempty" doc:"Source repository URL" maxLength:"500"`
	Annotations map[string]string `json:"annotations,omitempty" yaml:"annotations,omitempty" doc:"Free-form key-value annotations"`

	State *StateInfo `json:"state,omitempty" yaml:"state,omitempty" doc:"State persistence configuration"`

	Tags        []string         `json:"tags,omitempty" yaml:"tags,omitempty" doc:"Solution tags" maxItems:"50"`
	Links       []LinkInfo       `json:"links,omitempty" yaml:"links,omitempty" doc:"Related links" maxItems:"50"`
	Maintainers []MaintainerInfo `json:"maintainers,omitempty" yaml:"maintainers,omitempty" doc:"Solution maintainers" maxItems:"20"`

	// FileDependencies lists files discovered through static analysis of provider inputs.
	FileDependencies []FileDependencyInfo `json:"fileDependencies,omitempty" yaml:"fileDependencies,omitempty" doc:"File dependencies discovered via static analysis" maxItems:"500"`
}

// CatalogInfo holds catalog metadata.
type CatalogInfo struct {
	Visibility string `json:"visibility,omitempty" yaml:"visibility,omitempty" doc:"Catalog visibility level" maxLength:"32" example:"public"`
	Beta       bool   `json:"beta,omitempty" yaml:"beta,omitempty" doc:"Whether the solution is in beta"`
	Disabled   bool   `json:"disabled,omitempty" yaml:"disabled,omitempty" doc:"Whether the solution is disabled"`
}

// ResolverInfo holds structured information about a resolver.
type ResolverInfo struct {
	Name        string              `json:"name" yaml:"name" doc:"Resolver name" maxLength:"256" example:"api-data"`
	Providers   []string            `json:"providers,omitempty" yaml:"providers,omitempty" doc:"Provider names used" maxItems:"20"`
	DependsOn   []string            `json:"dependsOn,omitempty" yaml:"dependsOn,omitempty" doc:"Resolver dependencies" maxItems:"100"`
	Conditional bool                `json:"conditional,omitempty" yaml:"conditional,omitempty" doc:"Whether resolver has a when condition"`
	Explicit    bool                `json:"explicit,omitempty" yaml:"explicit,omitempty" doc:"Whether resolver only runs when explicitly named on the CLI"`
	Internal    bool                `json:"internal,omitempty" yaml:"internal,omitempty" doc:"Whether resolver is internal and excluded from default output"`
	Phases      []string            `json:"phases,omitempty" yaml:"phases,omitempty" doc:"Configured phases (resolve, transform, validate)" maxItems:"3"`
	SourcePos   *sourcepos.Position `json:"sourcePos,omitempty" yaml:"sourcePos,omitempty" doc:"Source file location"`
}

// ActionInfo holds structured information about an action.
type ActionInfo struct {
	Name        string              `json:"name" yaml:"name" doc:"Action name" maxLength:"256" example:"deploy"`
	Provider    string              `json:"provider" yaml:"provider" doc:"Provider used by this action" maxLength:"128" example:"shell"`
	DependsOn   []string            `json:"dependsOn,omitempty" yaml:"dependsOn,omitempty" doc:"Action dependencies" maxItems:"100"`
	Conditional bool                `json:"conditional,omitempty" yaml:"conditional,omitempty" doc:"Whether action has a when condition"`
	Explicit    bool                `json:"explicit,omitempty" yaml:"explicit,omitempty" doc:"Whether action only runs when explicitly named on the CLI"`
	Internal    bool                `json:"internal,omitempty" yaml:"internal,omitempty" doc:"Whether action is an internal helper step"`
	HasRetry    bool                `json:"hasRetry,omitempty" yaml:"hasRetry,omitempty" doc:"Whether retry is configured"`
	HasForEach  bool                `json:"hasForEach,omitempty" yaml:"hasForEach,omitempty" doc:"Whether forEach is configured"`
	SourcePos   *sourcepos.Position `json:"sourcePos,omitempty" yaml:"sourcePos,omitempty" doc:"Source file location"`
}

// WorkflowOutputInfo holds structured metadata about a declared workflow output.
type WorkflowOutputInfo struct {
	Name        string              `json:"name" yaml:"name" doc:"Output name" maxLength:"256" example:"appUrl"`
	Description string              `json:"description,omitempty" yaml:"description,omitempty" doc:"Human-readable description of the output" maxLength:"500" example:"URL of the deployed application"`
	Sensitive   bool                `json:"sensitive,omitempty" yaml:"sensitive,omitempty" doc:"Whether the output value is marked sensitive"`
	SourcePos   *sourcepos.Position `json:"sourcePos,omitempty" yaml:"sourcePos,omitempty" doc:"Source file location"`
}

// LinkInfo holds a named link.
type LinkInfo struct {
	Name string `json:"name" yaml:"name" doc:"Link display name" maxLength:"128" example:"Documentation"`
	URL  string `json:"url" yaml:"url" doc:"Link URL" maxLength:"1024" example:"https://example.com/docs"`
}

// MaintainerInfo holds maintainer contact info.
type MaintainerInfo struct {
	Name  string `json:"name" yaml:"name" doc:"Maintainer name" maxLength:"128" example:"Jane Doe"`
	Email string `json:"email,omitempty" yaml:"email,omitempty" doc:"Maintainer email" maxLength:"256" example:"jane@example.com"`
}

// StateInfo holds structured information about the state configuration.
type StateInfo struct {
	Enabled bool            `json:"enabled" yaml:"enabled" doc:"Whether state is configured as enabled"`
	Load    *StateLoadInfo  `json:"load,omitempty" yaml:"load,omitempty" doc:"Where state is read from, when a load block is configured"`
	Save    []StateSaveInfo `json:"save,omitempty" yaml:"save,omitempty" doc:"Where state is written, one entry per save target" maxItems:"20"`
}

// StateLoadInfo describes the state load block.
type StateLoadInfo struct {
	Provider  string   `json:"provider" yaml:"provider" doc:"Load provider name" maxLength:"253" example:"file"`
	InputKeys []string `json:"inputKeys,omitempty" yaml:"inputKeys,omitempty" doc:"Configured load input keys" maxItems:"50"`
}

// StateSaveInfo describes one state save target.
type StateSaveInfo struct {
	Provider   string   `json:"provider,omitempty" yaml:"provider,omitempty" doc:"Save provider name (the load provider when extends is set)" maxLength:"253" example:"file"`
	Extends    string   `json:"extends,omitempty" yaml:"extends,omitempty" doc:"Block the target inherits provider and inputs from, when set" maxLength:"16" example:"load"`
	Format     string   `json:"format" yaml:"format" doc:"Document shape written: full or intent" maxLength:"16" example:"full"`
	Checkpoint bool     `json:"checkpoint,omitempty" yaml:"checkpoint,omitempty" doc:"Whether the target is also written before actions run"`
	InputKeys  []string `json:"inputKeys,omitempty" yaml:"inputKeys,omitempty" doc:"The target's own input keys (excluding keys inherited via extends)" maxItems:"50"`
}

// FileDependencyInfo describes a file dependency discovered via static analysis.
type FileDependencyInfo struct {
	Path   string `json:"path" yaml:"path" doc:"Relative file path" maxLength:"512" example:"templates/main.tf"`
	Source string `json:"source" yaml:"source" doc:"How the dependency was discovered (static-analysis, explicit-include, test-include)" maxLength:"64" example:"static-analysis"`
}

// LoadSolution loads a solution from a path (local file, stdin when enabled via
// routerOpts, URL, catalog or registry reference; empty auto-discovers) with
// strict validation. This function is reusable by CLI, MCP, and future API.
func LoadSolution(ctx context.Context, path string, routerOpts ...load.RouterOption) (*solution.Solution, error) {
	c, err := source.Classify(path)
	if err != nil {
		return nil, exitcode.WithCode(
			fmt.Errorf("failed to load solution: %w", err),
			exitcode.InvalidInput,
		)
	}

	lgr := logger.FromContext(ctx)
	ms, err := load.NewRouterFromContext(ctx, *lgr, routerOpts...).Load(ctx, c)
	if err != nil {
		return nil, exitcode.WithCode(
			fmt.Errorf("failed to load solution: %w", err),
			exitcode.FileNotFound,
		)
	}
	sol := ms.Solution

	lgr.V(1).Info("solution loaded", "name", sol.Metadata.Name, "version", sol.Metadata.Version, "path", sol.GetPath())

	return sol, nil
}

// BuildSolutionExplanation builds a structured explanation from a loaded solution.
// This returns data that can be serialized (JSON/YAML) or formatted for display.
func BuildSolutionExplanation(sol *solution.Solution) *SolutionExplanation {
	exp := &SolutionExplanation{
		Name: sol.Metadata.Name,
		Path: sol.GetPath(),
	}

	if sol.Metadata.DisplayName != "" {
		exp.DisplayName = sol.Metadata.DisplayName
	}
	if sol.Metadata.Version != nil {
		exp.Version = sol.Metadata.Version.String()
	} else {
		exp.Version = "unknown"
	}
	if sol.Metadata.Description != "" {
		exp.Description = sol.Metadata.Description
	}
	if sol.Metadata.Category != "" {
		exp.Category = sol.Metadata.Category
	}
	if sol.Metadata.Source != "" {
		exp.Source = sol.Metadata.Source
	}
	if len(sol.Metadata.Annotations) > 0 {
		exp.Annotations = sol.Metadata.Annotations
	}

	// Catalog info
	if sol.Catalog.Visibility != "" || sol.Catalog.Beta || sol.Catalog.Disabled {
		exp.Catalog = &CatalogInfo{
			Visibility: string(sol.Catalog.Visibility),
			Beta:       sol.Catalog.Beta,
			Disabled:   sol.Catalog.Disabled,
		}
	}

	// Resolvers
	sm := sol.SourceMap()
	if sol.Spec.HasResolvers() {
		exp.Resolvers = buildResolverInfos(sol, sm)
	}

	// Actions
	if sol.Spec.HasActions() && sol.Spec.Workflow != nil {
		exp.Actions = buildActionInfos(sol.Spec.Workflow.Actions, sm, "spec.workflow.actions")
		exp.Finally = buildActionInfos(sol.Spec.Workflow.Finally, sm, "spec.workflow.finally")
	}

	// Workflow outputs
	if sol.Spec.Workflow != nil && len(sol.Spec.Workflow.Outputs) > 0 {
		exp.WorkflowOutputs = buildWorkflowOutputInfos(sol.Spec.Workflow.Outputs, sm)
	}

	// State
	if sol.State != nil {
		exp.State = buildStateInfo(sol)
	}

	// Tags
	if len(sol.Metadata.Tags) > 0 {
		exp.Tags = sol.Metadata.Tags
	}

	// Links
	for _, link := range sol.Metadata.Links {
		exp.Links = append(exp.Links, LinkInfo{
			Name: link.Name,
			URL:  link.URL,
		})
	}

	// Maintainers
	for _, m := range sol.Metadata.Maintainers {
		exp.Maintainers = append(exp.Maintainers, MaintainerInfo{
			Name:  m.Name,
			Email: m.Email,
		})
	}

	// File dependencies via static analysis
	if solPath := sol.GetPath(); solPath != "" {
		bundleRoot := filepath.Dir(solPath)
		if result, err := bundler.DiscoverFiles(sol, bundleRoot); err == nil && result != nil {
			for _, f := range result.LocalFiles {
				exp.FileDependencies = append(exp.FileDependencies, FileDependencyInfo{
					Path:   f.RelPath,
					Source: f.Source.String(),
				})
			}
		}
	}

	return exp
}

// LookupProvider looks up a provider by name and returns its descriptor.
// This is a standalone function reusable by CLI, MCP, and future API.
func LookupProvider(ctx context.Context, name string, reg *provider.Registry) (*provider.Descriptor, error) {
	if reg == nil {
		var err error
		reg, err = builtin.DefaultRegistry(ctx)
		if err != nil {
			reg = provider.GetGlobalRegistry()
		}
	}

	p, ok := reg.Get(name)
	if !ok {
		return nil, exitcode.WithCode(
			fmt.Errorf("provider %q not found", name),
			exitcode.FileNotFound,
		)
	}

	return p.Descriptor(), nil
}

// buildResolverInfos extracts structured resolver information from a solution.
func buildResolverInfos(sol *solution.Solution, sm *sourcepos.SourceMap) []ResolverInfo {
	names := make([]string, 0, len(sol.Spec.Resolvers))
	for name := range sol.Spec.Resolvers {
		names = append(names, name)
	}
	sort.Strings(names)

	infos := make([]ResolverInfo, 0, len(names))
	for _, name := range names {
		r := sol.Spec.Resolvers[name]
		if r == nil {
			continue
		}

		info := ResolverInfo{
			Name:        name,
			Providers:   extractProviderNames(r),
			DependsOn:   r.DependsOn,
			Conditional: r.When != nil,
			Explicit:    r.Explicit,
			Internal:    r.Internal,
			Phases:      extractPhases(r),
		}

		// Enrich with source position
		if sm != nil {
			if pos, ok := sm.Get("spec.resolvers." + name); ok {
				info.SourcePos = &pos
			}
		}

		infos = append(infos, info)
	}

	return infos
}

// buildActionInfos extracts structured action information.
func buildActionInfos(actions map[string]*action.Action, sm *sourcepos.SourceMap, basePath string) []ActionInfo {
	if len(actions) == 0 {
		return nil
	}

	names := make([]string, 0, len(actions))
	for name := range actions {
		names = append(names, name)
	}
	sort.Strings(names)

	infos := make([]ActionInfo, 0, len(names))
	for _, name := range names {
		act := actions[name]
		if act == nil {
			continue
		}

		prov := act.Provider
		if prov == "" {
			prov = "unknown"
		}

		info := ActionInfo{
			Name:        name,
			Provider:    prov,
			DependsOn:   act.DependsOn,
			Conditional: act.When != nil,
			Explicit:    act.Explicit,
			Internal:    act.Internal,
			HasRetry:    act.Retry != nil,
			HasForEach:  act.ForEach != nil,
		}

		// Enrich with source position
		if sm != nil {
			if pos, ok := sm.Get(basePath + "." + name); ok {
				info.SourcePos = &pos
			}
		}

		infos = append(infos, info)
	}

	return infos
}

// buildWorkflowOutputInfos extracts structured metadata for declared workflow outputs.
func buildWorkflowOutputInfos(outputs map[string]*action.WorkflowOutput, sm *sourcepos.SourceMap) []WorkflowOutputInfo {
	if len(outputs) == 0 {
		return nil
	}

	names := make([]string, 0, len(outputs))
	for name := range outputs {
		names = append(names, name)
	}
	sort.Strings(names)

	infos := make([]WorkflowOutputInfo, 0, len(names))
	for _, name := range names {
		out := outputs[name]
		if out == nil {
			continue
		}
		info := WorkflowOutputInfo{
			Name:        name,
			Description: out.Description,
			Sensitive:   out.Sensitive,
		}
		if sm != nil {
			if pos, ok := sm.Get("spec.workflow.outputs." + name); ok {
				info.SourcePos = &pos
			}
		}
		infos = append(infos, info)
	}

	return infos
}

// extractProviderNames returns sorted unique provider names from a resolver.
func extractProviderNames(r *resolver.Resolver) []string {
	providers := make(map[string]bool)

	if r.Resolve != nil {
		for _, source := range r.Resolve.With {
			if source.Provider != "" {
				providers[source.Provider] = true
			}
		}
	}

	if r.Transform != nil {
		for _, transform := range r.Transform.With {
			if transform.Provider != "" {
				providers[transform.Provider] = true
			}
		}
	}

	if r.Validate != nil {
		for _, validation := range r.Validate.With {
			if validation.Provider != "" {
				providers[validation.Provider] = true
			}
		}
	}

	result := make([]string, 0, len(providers))
	for p := range providers {
		result = append(result, p)
	}
	sort.Strings(result)
	return result
}

// extractPhases returns which phases are configured on a resolver.
func extractPhases(r *resolver.Resolver) []string {
	var phases []string
	if r.Resolve != nil && len(r.Resolve.With) > 0 {
		phases = append(phases, "resolve")
	}
	if r.Transform != nil && len(r.Transform.With) > 0 {
		phases = append(phases, "transform")
	}
	if r.Validate != nil && len(r.Validate.With) > 0 {
		phases = append(phases, "validate")
	}
	return phases
}

// buildStateInfo extracts structured state configuration information from a solution.
func buildStateInfo(sol *solution.Solution) *StateInfo {
	info := &StateInfo{Enabled: stateEnabled(sol.State.Enabled)}

	if load := sol.State.Load; load != nil {
		info.Load = &StateLoadInfo{Provider: load.Provider, InputKeys: sortedKeys(load.Inputs)}
	}

	for _, target := range sol.State.Save {
		save := StateSaveInfo{
			Provider:   target.Provider,
			Extends:    target.Extends,
			Format:     target.Format,
			Checkpoint: target.Checkpoint,
			InputKeys:  sortedKeys(target.Inputs),
		}
		if save.Format == "" {
			save.Format = state.FormatFull
		}
		if target.Extends == state.ExtendsLoad && info.Load != nil {
			save.Provider = info.Load.Provider
		}
		info.Save = append(info.Save, save)
	}

	return info
}

// stateEnabled determines the effective enabled value from a ValueRef.
// Returns true (the default) when the ValueRef is nil or contains a non-literal
// expression (dynamic values are assumed enabled for inspect purposes).
func stateEnabled(vr *spec.ValueRef) bool {
	if vr == nil {
		return true
	}
	if b, ok := vr.Literal.(bool); ok {
		return b
	}
	// Non-literal (expr/tmpl) -- assume enabled for inspect display
	return true
}

// sortedKeys returns the sorted keys of a map.
func sortedKeys[V any](m map[string]V) []string {
	if len(m) == 0 {
		return nil
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
