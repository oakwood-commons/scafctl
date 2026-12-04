// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package catalog

import (
	"context"
	"fmt"
	"strings"

	"github.com/go-logr/logr"
	"github.com/oakwood-commons/scafctl/pkg/auth"
	"github.com/oakwood-commons/scafctl/pkg/config"
)

// AuthProviderForRegistry returns the auth handler name for a registry host,
// derived from the host alone: the authProvider of a configured catalog on the
// same host, otherwise the handler inferred from the host (InferAuthHandler).
// It returns "" when neither applies.
//
// It never falls back to the default catalog's authProvider: a handler minted
// for one registry must not have its token sent to an unrelated host.
func AuthProviderForRegistry(ctx context.Context, registry string) string {
	cfg := config.FromContext(ctx)
	if cfg == nil {
		return InferAuthHandler(registry, nil)
	}
	for _, cat := range cfg.Catalogs {
		if cat.URL == "" || cat.AuthProvider == "" {
			continue
		}
		if host, _ := ParseCatalogURL(cat.URL); host == registry {
			return cat.AuthProvider
		}
	}
	return InferAuthHandler(registry, cfg.Auth.CustomOAuth2)
}

// AuthHandlerForRegistry returns the auth handler named by
// AuthProviderForRegistry, or nil when there is none or it is not registered.
// A nil handler is not an error: the credential store still applies.
func AuthHandlerForRegistry(ctx context.Context, registry string) auth.Handler {
	name := AuthProviderForRegistry(ctx, registry)
	if name == "" {
		return nil
	}
	handler, err := auth.GetHandler(ctx, name)
	if err != nil {
		return nil
	}
	return handler
}

// AuthScopeForRegistry returns the authScope of a configured catalog on the
// same registry host, otherwise the default scope inferred for well-known
// registries (InferDefaultScope, e.g. GCP Artifact Registry).
func AuthScopeForRegistry(ctx context.Context, registry string) string {
	if cfg := config.FromContext(ctx); cfg != nil {
		for _, cat := range cfg.Catalogs {
			if cat.URL == "" || cat.AuthScope == "" {
				continue
			}
			if host, _ := ParseCatalogURL(cat.URL); host == registry {
				return cat.AuthScope
			}
		}
	}
	return InferDefaultScope(registry)
}

// ContextRemoteFactory returns a RemoteFactory that builds a RemoteCatalog for
// a "registry[/repository]" origin that is not a configured catalog, so a
// fully qualified reference can be fetched without configuring its registry.
//
// Auth comes from the registry host only (the credential store plus
// AuthHandlerForRegistry / AuthScopeForRegistry), and the remote is always
// HTTPS: a registry that needs plain HTTP must be configured as a catalog with
// insecure set.
func ContextRemoteFactory(lgr logr.Logger) RemoteFactory {
	return func(ctx context.Context, remoteID string) (SolutionRemote, error) {
		registry, repository := ParseCatalogURL(remoteID)
		if registry == "" {
			return nil, fmt.Errorf("invalid remote %q: no registry", remoteID)
		}

		// If remoteID matches one or more configured OCI catalogs and none of them
		// serves solution artifacts, fail closed without making network requests.
		if cfg := config.FromContext(ctx); cfg != nil {
			canonical := CanonicalRemoteCatalogID(registry, repository)
			matchedConfigured := false
			servesSolution := false
			var excludedName string
			for _, cat := range cfg.Catalogs {
				if cat.Type != config.CatalogTypeOCI || cat.URL == "" {
					continue
				}
				catReg, catRepo := ParseCatalogURL(cat.URL)
				if CanonicalRemoteCatalogID(catReg, catRepo) != canonical {
					continue
				}
				matchedConfigured = true
				if cat.ServesArtifactKind(config.CatalogArtifactKindSolution) {
					servesSolution = true
					break
				}
				if excludedName == "" {
					excludedName = cat.Name
				}
			}
			if matchedConfigured && !servesSolution {
				return nil, fmt.Errorf("catalog %q does not serve solution artifacts: %w", excludedName, ErrArtifactNotFound)
			}
		}

		credStore, err := NewCredentialStoreFromContext(ctx, lgr)
		if err != nil {
			lgr.V(1).Info("credential store not available, using anonymous auth", "remote", remoteID, "error", err)
		}

		rc, err := NewRemoteCatalog(RemoteCatalogConfig{
			Registry:        registry,
			Repository:      repository,
			CredentialStore: credStore,
			AuthHandler:     AuthHandlerForRegistry(ctx, registry),
			AuthScope:       AuthScopeForRegistry(ctx, registry),
			Logger:          lgr,
		})
		if err != nil {
			return nil, fmt.Errorf("creating remote catalog for %q: %w", remoteID, err)
		}
		return rc, nil
	}
}

// RequestAuthProfileFromContext extracts the raw request-scoped auth profile
// override from ctx (per-call ProfileFromContext / IsProfileResolved first,
// then GlobalProfileFromContext from --auth-profile or
// <ENV_PREFIX>_AUTH_PROFILE), returning "" when no request override is active.
// Explicit built-in selections ("default", "built-in", or IsProfileResolved
// with an empty profile) return auth.DefaultProfileName so callers distinguish
// an explicit built-in override from an unset request profile.
func RequestAuthProfileFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	if p := auth.ProfileFromContext(ctx); p != "" {
		return p
	}
	if auth.IsProfileResolved(ctx) {
		return auth.DefaultProfileName
	}
	return auth.GlobalProfileFromContext(ctx)
}

// ApplyRequestAuthProfile applies a request-level auth profile override
// (for example from --profile, --auth-profile, <ENV_PREFIX>_AUTH_PROFILE, or
// RequestAuthProfileFromContext) onto a resolved handler/provider string.
// When requestProfile is empty, it preserves provider's own profile or falls
// back to cfg's handler-level activeProfile when provider is unqualified.
// Explicit built-in selections ("default" or "built-in", whether in
// requestProfile or an explicit "@default"/"@built-in" suffix on provider)
// always preserve "@default" so FormatAuthLoginCommand emits
// "--auth-profile default" instead of falling back to an environment variable
// or configured activeProfile during login.
func ApplyRequestAuthProfile(cfg *config.Config, provider, requestProfile string) string {
	if provider == "" {
		return ""
	}
	baseHandler, candidateProfile := auth.ParseProfileKey(provider)
	if baseHandler == "" {
		return provider
	}
	rawReq := strings.TrimSpace(requestProfile)
	if rawReq != "" {
		if isReservedBuiltinProfile(rawReq) {
			return baseHandler + auth.ProfileSeparator + auth.DefaultProfileName
		}
		normalized := auth.NormalizeProfileName(rawReq)
		if normalized != "" {
			if err := auth.ValidateProfileName(normalized); err == nil {
				return auth.ProfileKey(baseHandler, normalized)
			}
		}
		return baseHandler
	}
	if strings.Contains(provider, auth.ProfileSeparator) {
		if candidateProfile == "" {
			return baseHandler + auth.ProfileSeparator + auth.DefaultProfileName
		}
		return auth.ProfileKey(baseHandler, candidateProfile)
	}
	if candidateProfile != "" {
		return auth.ProfileKey(baseHandler, candidateProfile)
	}
	if cfg != nil {
		if active := auth.ConfigActiveProfile(config.WithConfig(context.Background(), cfg), baseHandler); active != "" {
			return auth.ProfileKey(baseHandler, active)
		}
	}
	return baseHandler
}

func isReservedBuiltinProfile(name string) bool {
	return strings.EqualFold(name, auth.DefaultProfileName) || strings.EqualFold(name, auth.BuiltinProfileName)
}

// FormatAuthLoginCommand formats "<bin> auth login <handler> [--auth-profile <profile>]"
// for a resolved hint auth provider, preserving explicit "@default"/"@built-in"
// suffixes as "--auth-profile default" so login overrides any ambient
// <ENV_PREFIX>_AUTH_PROFILE environment variable or configured activeProfile.
// Returns "" when provider has no base handler name.
func FormatAuthLoginCommand(bin, provider string) string {
	if provider == "" {
		return ""
	}
	baseHandler, profile := auth.ParseProfileKey(provider)
	if baseHandler == "" {
		return ""
	}
	if _, rawProf, ok := strings.Cut(provider, auth.ProfileSeparator); ok && profile == "" && isReservedBuiltinProfile(rawProf) {
		profile = auth.DefaultProfileName
	}
	if profile != "" {
		return fmt.Sprintf("%s auth login %s --auth-profile %s", bin, baseHandler, profile)
	}
	return fmt.Sprintf("%s auth login %s", bin, baseHandler)
}

// ResolveHintAuthProvider resolves the auth handler (potentially
// profile-qualified, such as "github@team-b") to recommend in login
// remediation hints. It resolves the base handler and catalog profile using:
//  1. explicitHandler when the caller already resolved the request's handler;
//     when explicitHandler is unqualified (for example, "github" from an
//     auth.Handler whose @profile suffix was stripped by auth.GetHandler) and
//     the configured provider resolved below shares the same base handler with
//     a non-empty profile, that profile is retained;
//  2. selectedCatalog (--catalog name or URL) so shared-host catalogs with
//     distinct authProvider profiles never cross-contaminate hints;
//  3. OCI /v2/<repo>/... request path prefix matching against configured
//     catalogs on registry (longest repository prefix wins when unambiguous);
//  4. host-level catalog authProvider only when all configured catalogs on
//     registry agree on the same non-empty authProvider;
//  5. InferAuthHandler (built-in host mappings + Auth.CustomOAuth2);
//
// and then applies requestProfile (from --auth-profile,
// <ENV_PREFIX>_AUTH_PROFILE, or RequestAuthProfileFromContext) via
// ApplyRequestAuthProfile so login hints always target the effective request
// credentials.
func ResolveHintAuthProvider(cfg *config.Config, registry, urlPath, selectedCatalog, explicitHandler, requestProfile string) string {
	var candidate string
	if explicitHandler != "" {
		expBase, expProfile := auth.ParseProfileKey(explicitHandler)
		switch {
		case expBase == "":
			return explicitHandler
		case strings.Contains(explicitHandler, auth.ProfileSeparator):
			if expProfile == "" {
				candidate = expBase + auth.ProfileSeparator + auth.DefaultProfileName
			} else {
				candidate = auth.ProfileKey(expBase, expProfile)
			}
		default:
			configured := resolveConfiguredHintAuthProvider(cfg, registry, urlPath, selectedCatalog)
			if cfgBase, cfgProfile := auth.ParseProfileKey(configured); cfgBase == expBase && (cfgProfile != "" || strings.Contains(configured, auth.ProfileSeparator)) {
				candidate = configured
			} else {
				candidate = explicitHandler
			}
		}
	} else {
		candidate = resolveConfiguredHintAuthProvider(cfg, registry, urlPath, selectedCatalog)
	}
	return ApplyRequestAuthProfile(cfg, candidate, requestProfile)
}

func resolveConfiguredHintAuthProvider(cfg *config.Config, registry, urlPath, selectedCatalog string) string {
	if cfg == nil {
		return InferAuthHandler(registry, nil)
	}
	customHandlers := cfg.Auth.CustomOAuth2

	if selectedCatalog != "" {
		if !LooksLikeCatalogURL(selectedCatalog) {
			if cat, ok := cfg.GetCatalog(selectedCatalog); ok {
				catHost, _ := ParseCatalogURL(cat.URL)
				if registry == "" || catHost == registry {
					if cat.AuthProvider != "" {
						return cat.AuthProvider
					}
					host := registry
					if host == "" {
						host = catHost
					}
					return InferAuthHandler(host, customHandlers)
				}
			}
		} else {
			selHost, selRepo := ParseCatalogURL(selectedCatalog)
			if registry == "" || selHost == registry {
				if provider, decided := matchCatalogAuthProviderByRepo(cfg.Catalogs, selHost, selRepo); decided {
					if provider != "" {
						return provider
					}
					return InferAuthHandler(selHost, customHandlers)
				}
			}
		}
	}

	if registry == "" {
		return ""
	}

	if v2Repo := extractV2RepoPath(urlPath); v2Repo != "" {
		if provider, decided := matchCatalogAuthProviderByRepo(cfg.Catalogs, registry, v2Repo); decided {
			if provider != "" {
				return provider
			}
			return InferAuthHandler(registry, customHandlers)
		}
	}

	if provider := unambiguousHostCatalogAuthProvider(cfg.Catalogs, registry); provider != "" {
		return provider
	}

	return InferAuthHandler(registry, customHandlers)
}

func extractV2RepoPath(urlPath string) string {
	rest, ok := strings.CutPrefix(urlPath, "/v2/")
	if !ok || rest == "" || rest == "_catalog" || strings.HasPrefix(rest, "_catalog/") {
		return ""
	}
	return strings.Trim(rest, "/")
}

func matchCatalogAuthProviderByRepo(catalogs []config.CatalogConfig, host, repoPath string) (string, bool) {
	if host == "" || repoPath == "" {
		return "", false
	}
	bestLen := -1
	var bestProvider string
	ambiguous := false
	for _, cat := range catalogs {
		if cat.URL == "" {
			continue
		}
		catHost, catRepo := ParseCatalogURL(cat.URL)
		if catHost != host || catRepo == "" {
			continue
		}
		if repoPath != catRepo && !strings.HasPrefix(repoPath, catRepo+"/") {
			continue
		}
		if len(catRepo) > bestLen {
			bestLen = len(catRepo)
			bestProvider = cat.AuthProvider
			ambiguous = false
		} else if len(catRepo) == bestLen && cat.AuthProvider != bestProvider {
			ambiguous = true
		}
	}
	if bestLen < 0 {
		return "", false
	}
	if ambiguous {
		return "", true
	}
	return bestProvider, true
}

func unambiguousHostCatalogAuthProvider(catalogs []config.CatalogConfig, host string) string {
	var agreed string
	sawAny := false
	for _, cat := range catalogs {
		if cat.URL == "" {
			continue
		}
		catHost, _ := ParseCatalogURL(cat.URL)
		if catHost != host {
			continue
		}
		if cat.AuthProvider == "" {
			return ""
		}
		if !sawAny {
			agreed = cat.AuthProvider
			sawAny = true
			continue
		}
		if cat.AuthProvider != agreed {
			return ""
		}
	}
	return agreed
}
