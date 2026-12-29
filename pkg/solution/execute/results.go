// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package execute

import (
	"encoding/json"
	"fmt"
	"io"
	"time"

	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/resolver"
)

// ---------------------------------------------------------------------------
// Graph rendering
// ---------------------------------------------------------------------------

// GraphRenderer defines the interface for types that can render as ASCII, DOT, and Mermaid.
type GraphRenderer interface {
	RenderASCII(w io.Writer) error
	RenderDOT(w io.Writer) error
	RenderMermaid(w io.Writer) error
}

// RenderGraph renders a graph in the specified format using the GraphRenderer interface.
func RenderGraph(w io.Writer, graph GraphRenderer, data any, format string) error {
	switch format {
	case "ascii":
		return graph.RenderASCII(w)
	case "dot":
		return graph.RenderDOT(w)
	case "mermaid":
		return graph.RenderMermaid(w)
	case "json":
		encoder := json.NewEncoder(w)
		encoder.SetIndent("", "  ")
		return encoder.Encode(data)
	default:
		return fmt.Errorf("unsupported graph format: %s (supported: ascii, dot, mermaid, json)", format)
	}
}

// ---------------------------------------------------------------------------
// Resolver helpers
// ---------------------------------------------------------------------------

// ResolverProviderName extracts the primary provider name from a resolver.
func ResolverProviderName(r *resolver.Resolver) string {
	if r.Resolve != nil && len(r.Resolve.With) > 0 {
		return r.Resolve.With[0].Provider
	}
	return "unknown"
}

// FilterOption configures resolver dependency filtering.
type FilterOption func(*filterConfig)

type filterConfig struct {
	skipValidationDeps bool
}

// WithSkipValidationDeps omits validation-only resolver dependencies from the
// transitive closure when the validation phase will not execute (for example
// under --skip-transform or --on-validation-error ignore).
func WithSkipValidationDeps(skip bool) FilterOption {
	return func(cfg *filterConfig) {
		cfg.skipValidationDeps = skip
	}
}

// FilterResolversWithDependencies returns the specified resolvers and all their dependencies.
// When targetNames is empty, explicit resolvers are excluded unless they are
// transitively required by a non-explicit resolver.
// Uses resolver.ExtractDependencies and (unless WithSkipValidationDeps(true) is
// passed) resolver.ExtractValidateDependencies to detect resolution and
// cross-resolver deferred-validation dependencies while leaving
// resolver.BuildPhases untouched.
func FilterResolversWithDependencies(
	resolvers []*resolver.Resolver,
	targetNames []string,
	lookup resolver.DescriptorLookup,
	opts ...FilterOption,
) []*resolver.Resolver {
	var fcfg filterConfig
	for _, opt := range opts {
		if opt != nil {
			opt(&fcfg)
		}
	}

	if len(targetNames) == 0 {
		// Exclude explicit resolvers from bare invocations, but preserve
		// dependency closure: start from all non-explicit resolvers, then
		// collect their transitive deps (which may include explicit ones).
		hasExplicit := false
		for _, r := range resolvers {
			if r.Explicit {
				hasExplicit = true
				break
			}
		}
		if !hasExplicit {
			return resolvers
		}

		resolverMap := make(map[string]*resolver.Resolver, len(resolvers))
		for _, r := range resolvers {
			resolverMap[r.Name] = r
		}

		needed := make(map[string]bool)
		var collectDeps func(name string)
		collectDeps = func(name string) {
			if needed[name] {
				return
			}
			r, exists := resolverMap[name]
			if !exists {
				return
			}
			needed[name] = true
			for _, dep := range resolver.ExtractDependencies(r, lookup) {
				collectDeps(dep)
			}
			if !fcfg.skipValidationDeps {
				for _, dep := range resolver.ExtractValidateDependencies(r, lookup) {
					collectDeps(dep)
				}
				if resolver.ValidateReferencesWholeNamespace(r) {
					for _, other := range resolvers {
						if !other.Explicit {
							collectDeps(other.Name)
						}
					}
				}
			}
		}
		for _, r := range resolvers {
			if !r.Explicit {
				collectDeps(r.Name)
			}
		}

		var result []*resolver.Resolver
		for _, r := range resolvers {
			if needed[r.Name] {
				result = append(result, r)
			}
		}
		return result
	}

	// Build a map of resolvers by name
	resolverMap := make(map[string]*resolver.Resolver)
	for _, r := range resolvers {
		resolverMap[r.Name] = r
	}

	// Collect all dependencies recursively
	needed := make(map[string]bool)
	var collectDeps func(name string)
	collectDeps = func(name string) {
		if needed[name] {
			return
		}
		needed[name] = true

		r, exists := resolverMap[name]
		if !exists {
			return
		}

		for _, dep := range resolver.ExtractDependencies(r, lookup) {
			collectDeps(dep)
		}
		if !fcfg.skipValidationDeps {
			for _, dep := range resolver.ExtractValidateDependencies(r, lookup) {
				collectDeps(dep)
			}
			if resolver.ValidateReferencesWholeNamespace(r) {
				for _, other := range resolvers {
					collectDeps(other.Name)
				}
			}
		}
	}

	for _, name := range targetNames {
		if _, exists := resolverMap[name]; exists {
			collectDeps(name)
		}
	}

	// Filter resolvers to only those needed
	var result []*resolver.Resolver
	for _, r := range resolvers {
		if needed[r.Name] {
			result = append(result, r)
		}
	}

	return result
}

// ---------------------------------------------------------------------------
// Execution metadata builders
// ---------------------------------------------------------------------------

// BuildExecutionData constructs structured execution metadata from resolver results.
// The returned map is extensible — new top-level sections can be added without
// breaking consumers (e.g. "diagrams", "timeline", "warnings").
func BuildExecutionData(
	resolverCtx *resolver.Context,
	resolvers []*resolver.Resolver,
	totalElapsed time.Duration,
) map[string]any {
	allResults := resolverCtx.GetAllResults()

	// Build per-resolver execution metadata
	resolverMeta := make(map[string]any, len(resolvers))
	for _, r := range resolvers {
		deps := resolver.ExtractDependencies(r, nil)
		entry := map[string]any{
			"provider":     ResolverProviderName(r),
			"dependencies": deps,
		}

		if result, ok := allResults[r.Name]; ok {
			if result.Provider != "" {
				entry["provider"] = result.Provider
			}
			if result.ProviderVersion != "" {
				entry["providerVersion"] = result.ProviderVersion
			}
			if result.ProviderSource != "" {
				entry["providerSource"] = result.ProviderSource
			}
			entry["phase"] = result.Phase
			entry["duration"] = result.TotalDuration.Round(time.Millisecond).String()
			entry["status"] = string(result.Status)
			entry["providerCallCount"] = result.ProviderCallCount
			entry["valueSizeBytes"] = result.ValueSizeBytes
			entry["dependencyCount"] = result.DependencyCount

			// Per-phase breakdown (resolve, transform, validate)
			if len(result.PhaseMetrics) > 0 {
				metrics := make([]map[string]any, 0, len(result.PhaseMetrics))
				for _, pm := range result.PhaseMetrics {
					metrics = append(metrics, map[string]any{
						"phase":    pm.Phase,
						"duration": pm.Duration.Round(time.Millisecond).String(),
					})
				}
				entry["phaseMetrics"] = metrics
			}

			// Include failed attempts for debugging
			if len(result.FailedAttempts) > 0 {
				attempts := make([]map[string]any, 0, len(result.FailedAttempts))
				for _, fa := range result.FailedAttempts {
					attempt := map[string]any{
						"provider":   fa.Provider,
						"phase":      fa.Phase,
						"duration":   fa.Duration.Round(time.Millisecond).String(),
						"sourceStep": fa.SourceStep,
					}
					if fa.Error != "" {
						attempt["error"] = fa.Error
					}
					if fa.OnError != "" {
						attempt["onError"] = fa.OnError
					}
					attempts = append(attempts, attempt)
				}
				entry["failedAttempts"] = attempts
			}
		} else {
			entry["phase"] = 0
			entry["duration"] = "0s"
			entry["status"] = "unknown"
		}

		resolverMeta[r.Name] = entry
	}

	// Build summary
	phaseCount := 0
	for _, result := range allResults {
		if result.Phase > phaseCount {
			phaseCount = result.Phase
		}
	}

	summary := map[string]any{
		"totalDuration": totalElapsed.Round(time.Millisecond).String(),
		"resolverCount": len(resolvers),
		"phaseCount":    phaseCount,
	}

	data := map[string]any{
		"resolvers": resolverMeta,
		"summary":   summary,
	}
	if len(resolvers) > 0 {
		data["providerSummary"] = BuildProviderSummary(resolverCtx, resolvers)
	}

	if dv := buildDeferredValidationData(resolverCtx.DeferredValidation()); dv != nil {
		data["deferredValidation"] = dv
	}

	return data
}

// buildDeferredValidationData converts a deferred validation summary into a
// serializable map for the __execution metadata. Returns nil when the deferred
// validation phase did not run.
func buildDeferredValidationData(summary *resolver.DeferredValidationSummary) map[string]any {
	if summary == nil {
		return nil
	}

	dv := map[string]any{
		"evaluated": summary.Evaluated,
		"failed":    summary.Failed,
		"skipped":   summary.Skipped,
	}

	if len(summary.Suppressed) > 0 {
		dv["suppressed"] = summary.Suppressed
	}
	if len(summary.Cycles) > 0 {
		dv["cycles"] = summary.Cycles
	}
	if len(summary.Results) > 0 {
		results := make([]map[string]any, 0, len(summary.Results))
		for _, rf := range summary.Results {
			messages := make([]string, 0, len(rf.Failures))
			for _, f := range rf.Failures {
				messages = append(messages, f.Message)
			}
			results = append(results, map[string]any{
				"resolver": rf.ResolverName,
				"messages": messages,
			})
		}
		dv["results"] = results
	}

	return dv
}

// BuildProviderSummary aggregates per-provider usage statistics from resolver execution.
func BuildProviderSummary(
	resolverCtx *resolver.Context,
	resolvers []*resolver.Resolver,
) map[string]any {
	allResults := resolverCtx.GetAllResults()

	type providerStats struct {
		count         int
		totalDuration time.Duration
		callCount     int
		successCount  int
		failedCount   int
		version       string
		source        string
	}

	stats := make(map[string]*providerStats)

	for _, r := range resolvers {
		provName := ResolverProviderName(r)
		result, hasResult := allResults[r.Name]
		if hasResult && result.Provider != "" {
			provName = result.Provider
		}
		ps, ok := stats[provName]
		if !ok {
			ps = &providerStats{}
			stats[provName] = ps
		}
		ps.count++

		if hasResult && result.Status != resolver.ExecutionStatusSkipped {
			if result.ProviderVersion != "" {
				if ps.version == "" {
					ps.version = result.ProviderVersion
				} else if ps.version != result.ProviderVersion {
					ps.version = provider.VersionMultiple
				}
			}
			if result.ProviderSource != "" {
				if ps.source == "" {
					ps.source = result.ProviderSource
				} else if ps.source != result.ProviderSource {
					ps.source = provider.VersionMultiple
				}
			}
			ps.totalDuration += result.TotalDuration
			ps.callCount += result.ProviderCallCount
			if result.Status == resolver.ExecutionStatusSuccess {
				ps.successCount++
			} else {
				ps.failedCount++
			}
		}
	}

	summary := make(map[string]any, len(stats))
	for name, ps := range stats {
		entry := map[string]any{
			"resolverCount": ps.count,
			"totalDuration": ps.totalDuration.Round(time.Millisecond).String(),
			"callCount":     ps.callCount,
			"successCount":  ps.successCount,
			"failedCount":   ps.failedCount,
		}
		if ps.version != "" {
			entry["version"] = ps.version
		}
		if ps.source != "" {
			entry["source"] = ps.source
		}
		if ps.count > 0 {
			entry["avgDuration"] = (ps.totalDuration / time.Duration(ps.count)).Round(time.Millisecond).String()
		}
		summary[name] = entry
	}

	return summary
}

// CalculateValueSize estimates the size of a value in bytes by JSON-marshalling it.
func CalculateValueSize(value any) int64 {
	data, err := json.Marshal(value)
	if err != nil {
		return 0
	}
	return int64(len(data))
}
