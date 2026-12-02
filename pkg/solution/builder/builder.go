// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

// Package builder provides the build pipeline for composing, discovering,
// vendoring, and bundling solution artifacts. This is the shared domain layer
// used by CLI, MCP, and future API consumers.
package builder

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/go-logr/logr"
	"github.com/oakwood-commons/scafctl/pkg/catalog"
	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/plugin"
	"github.com/oakwood-commons/scafctl/pkg/provider/official"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/solution/bundler"
	"github.com/oakwood-commons/scafctl/pkg/solution/providerdeps"
)

// BuildResult holds the bundle produced for a bundled solution.
type BuildResult struct {
	// TarData is the traditional single tar archive (v1).
	TarData []byte

	// Dedup is the content-addressable dedup result (v2).
	Dedup *bundler.DedupeResult

	// CacheHit indicates the build was served from the build cache: the
	// artifact already exists in the catalog and nothing was stored.
	CacheHit bool

	// CacheEntry contains the cache metadata when CacheHit is true.
	CacheEntry *bundler.BuildCacheEntry

	// BuildFingerprint is the build-cache key of this build; empty when the
	// cache is skipped or the fingerprint could not be computed.
	BuildFingerprint string

	// InputFileCount is the number of input files that contributed to the fingerprint.
	InputFileCount int

	// LockData is the JSON-encoded lock file stored as a dedicated OCI layer
	// (MediaTypeSolutionLock). Empty when nothing was pinned or vendored.
	LockData []byte

	// Discovery holds the file discovery results.
	Discovery *bundler.DiscoveryResult
}

// collectPluginEntries converts plugin dependencies to bundler entries.
func collectPluginEntries(deps []solution.PluginDependency) []bundler.BundlePluginEntry {
	plugins := make([]bundler.BundlePluginEntry, 0, len(deps))
	for _, p := range deps {
		plugins = append(plugins, bundler.BundlePluginEntry{
			Name:     p.ArtifactName(),
			Kind:     string(p.Kind),
			Version:  p.Version,
			Registry: p.Registry(),
		})
	}
	return plugins
}

// ParseByteSize parses a human-readable byte size string (e.g., "50MB", "100KB").
func ParseByteSize(s string) (int64, error) {
	s = strings.TrimSpace(s)
	s = strings.ToUpper(s)

	// Check longer suffixes first to avoid "KB" matching "B"
	suffixes := []struct {
		suffix string
		mult   int64
	}{
		{"GB", 1024 * 1024 * 1024},
		{"MB", 1024 * 1024},
		{"KB", 1024},
		{"B", 1},
	}

	for _, entry := range suffixes {
		if strings.HasSuffix(s, entry.suffix) {
			numStr := strings.TrimSuffix(s, entry.suffix)
			numStr = strings.TrimSpace(numStr)
			if numStr == "" {
				return 0, fmt.Errorf("invalid size %q", s)
			}
			var n int64
			if _, err := fmt.Sscanf(numStr, "%d", &n); err != nil {
				return 0, fmt.Errorf("invalid size %q", s)
			}
			return n * entry.mult, nil
		}
	}

	// Plain number — treat as bytes
	var n int64
	if _, err := fmt.Sscanf(s, "%d", &n); err != nil {
		return 0, fmt.Errorf("invalid size %q", s)
	}
	return n, nil
}

// RegistryFetcherAdapter adapts a catalog.Registry to the bundler.CatalogFetcher interface.
// It supports both exact version fetches and listing all versions for constraint resolution.
type RegistryFetcherAdapter struct {
	Registry *catalog.Registry
}

// FetchSolution retrieves a solution by name[@version] from the registry.
func (a *RegistryFetcherAdapter) FetchSolution(ctx context.Context, nameWithVersion string) ([]byte, catalog.ArtifactInfo, error) {
	ref, err := catalog.ParseReference(catalog.ArtifactKindSolution, nameWithVersion)
	if err != nil {
		return nil, catalog.ArtifactInfo{}, fmt.Errorf("invalid reference %q: %w", nameWithVersion, err)
	}

	content, info, err := a.Registry.Fetch(ctx, ref)
	if err != nil {
		return nil, catalog.ArtifactInfo{}, err
	}

	return content, info, nil
}

// ListSolutions returns all available versions of a named solution artifact.
func (a *RegistryFetcherAdapter) ListSolutions(ctx context.Context, name string) ([]catalog.ArtifactInfo, error) {
	return a.Registry.List(ctx, catalog.ArtifactKindSolution, name)
}

// pluginDependencies returns the plugin dependencies to vendor, classifying the
// solution's providers with providerdeps.Effective: builtins need nothing,
// official short names bind to the official catalog (implicitly when
// undeclared), and every other provider must be declared in bundle.plugins --
// with a source to pin its catalog, or without one to resolve it through the
// catalog chain. Declared entries keep their bundle.plugins order, with auth
// handlers passed through unchanged; implicit official providers follow. With
// strict, official providers no longer resolve implicitly and must be declared
// too, matching 'run --strict'. An undeclared provider error carries a
// paste-ready bundle.plugins snippet.
func pluginDependencies(ctx context.Context, sol *solution.Solution, builtins []string, strict bool) ([]solution.PluginDependency, error) {
	builtinSet := make(map[string]struct{}, len(builtins))
	for _, name := range builtins {
		builtinSet[name] = struct{}{}
	}
	isBuiltin := func(name string) bool {
		_, ok := builtinSet[name]
		return ok
	}
	providers, err := providerdeps.Effective(sol,
		providerdeps.WithHostProvided(isBuiltin),
		providerdeps.WithOfficial(official.ViewFromContext(ctx)),
		providerdeps.WithStrict(strict),
	)
	if err != nil {
		var undeclared *providerdeps.UndeclaredProviderError
		if errors.As(err, &undeclared) && undeclared.Snippet() != "" {
			return nil, fmt.Errorf("%w;\nadd to your solution (source.registry is optional; set it to pin the catalog):\n\n%s", err, undeclared.Snippet())
		}
		return nil, err
	}
	return providerdeps.BundlePlugins(sol, providers), nil
}

// BuildLockSignatureVerifier returns a VerifySignature callback for the bundler
// when a signature policy is active. It checks the context for an explicit
// policy override first, then falls back to the app configuration
// (config.Plugins.Signatures). Returns (nil, nil) when signatures are disabled
// (after validating any configured patterns), which causes VendorAllPlugins to
// skip verification, or an error when policy validation fails.
func BuildLockSignatureVerifier(ctx context.Context, lgr logr.Logger) (bundler.SignatureVerifyFunc, error) {
	return buildLockSignatureVerifierWith(ctx, lgr, nil)
}

func buildLockSignatureVerifierWith(ctx context.Context, lgr logr.Logger, verifier plugin.SignatureVerifier) (bundler.SignatureVerifyFunc, error) {
	policy := plugin.SignaturePolicyFromContext(ctx)
	if policy == nil {
		if loadErr := config.LoadErrorFromContext(ctx); loadErr != nil {
			return nil, fmt.Errorf("plugin signature policy: configuration failed to load: %w", loadErr)
		}
		appCfg := config.FromContext(ctx)
		if appCfg != nil {
			if err := appCfg.Plugins.Signatures.Validate(); err != nil {
				return nil, fmt.Errorf("plugin signature policy: %w", err)
			}
		}
		policy = signaturePolicyFromAppConfig(appCfg, lgr)
	}
	if err := policy.Validate(); err != nil {
		return nil, fmt.Errorf("plugin signature policy: %w", err)
	}
	if !policy.IsEnabled() {
		return nil, nil
	}
	if verifier == nil {
		verifier = plugin.NewSignatureVerifier()
	}
	return func(ctx context.Context, kind catalog.ArtifactKind, name, imageRef string) (*bundler.LockPluginSignature, error) {
		if imageRef == "" {
			err := fmt.Errorf("plugin has no published origin (as for a local build): %w", plugin.ErrSignatureUnverifiable)
			if handleErr := plugin.HandleVerificationError(policy, err, lgr,
				"kind", string(kind), "name", name); handleErr != nil {
				return nil, handleErr
			}
			return nil, nil
		}
		effectivePolicy, err := policy.ForArtifact(kind, name)
		if err != nil {
			if handleErr := plugin.HandleVerificationError(policy, err, lgr,
				"kind", string(kind), "name", name, "imageRef", imageRef); handleErr != nil {
				return nil, handleErr
			}
			return nil, nil
		}
		result, err := verifier.VerifySignature(ctx, imageRef, effectivePolicy)
		if err != nil {
			if handleErr := plugin.HandleVerificationError(policy, err, lgr,
				"kind", string(kind), "name", name, "imageRef", imageRef); handleErr != nil {
				return nil, handleErr
			}
			return nil, nil
		}
		if result == nil || !result.Verified {
			return nil, nil
		}
		return &bundler.LockPluginSignature{
			Issuer:   result.Issuer,
			Identity: result.Identity,
			SignedAt: result.SignedAt,
		}, nil
	}, nil
}

// signaturePolicyFromAppConfig derives a SignaturePolicy from the app
// configuration using the shared plugin.SignaturePolicyFromRaw helper.
// Returns nil when the config is nil, mode is "off", empty, or invalid.
func signaturePolicyFromAppConfig(appCfg *config.Config, lgr logr.Logger) *plugin.SignaturePolicy {
	if appCfg == nil {
		return nil
	}
	sigCfg := appCfg.Plugins.Signatures
	policy, err := plugin.SignaturePolicyFromRaw(sigCfg.Mode, sigCfg.TrustedIssuers, sigCfg.TrustedIdentities)
	if err != nil {
		lgr.Info("invalid plugin signature mode in config, defaulting to off",
			"mode", sigCfg.Mode, "error", err)
		return nil
	}
	return policy
}
