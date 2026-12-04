// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

// Package catalog provides commands for inspecting and managing local and remote artifact catalogs.
package catalog

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/MakeNowJust/heredoc/v2"
	"github.com/oakwood-commons/scafctl/pkg/auth"
	"github.com/oakwood-commons/scafctl/pkg/catalog"
	"github.com/oakwood-commons/scafctl/pkg/cmd/cmdutil"
	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/spf13/cobra"
	"oras.land/oras-go/v2/registry/remote/errcode"
)

// CommandCatalog creates the catalog command group.
func CommandCatalog(cliParams *settings.Run, ioStreams *terminal.IOStreams, path string) *cobra.Command {
	bin := cliBinaryName(cliParams)
	cmd := cmdutil.MakeHelpOnlyGroup(&cobra.Command{
		Use:          "catalog",
		Aliases:      []string{"cat"},
		Short:        "Manage local and remote artifact catalogs",
		SilenceUsage: true,
		Long: heredoc.Docf(`
			Manage local and remote OCI artifact catalogs.

			Catalogs store and distribute solutions, providers, and auth handlers
			as versioned OCI artifacts for execution with '%[1]s run'.

			Catalog target scope by operation:
			  - Discovery ('list', 'search', 'inspect'): queries the local catalog
			    first, followed by the configured default remote catalog and official
			    catalog fallback (use --local for local-only or --catalog for one remote).
			  - Remote distribution ('pull', 'push', 'attach', 'tags', 'index'):
			    transfers or inspects artifacts in remote OCI registries.
			  - Local archive & cleanup ('save', 'load', 'prune'): operates on the
			    local catalog only.
			  - Deletion ('delete'): short references (<name@version>) and --all
			    delete from the local catalog only; remote deletion requires an
			    explicit --catalog <remote> or a full remote OCI reference.

			The local catalog is stored at:
			  - Linux: ~/.local/share/%[1]s/catalog/
			  - macOS: ~/.local/share/%[1]s/catalog/
			  - Windows: %%LOCALAPPDATA%%\%[1]s\catalog\
		`, bin),
	})

	cmd.AddCommand(CommandList(cliParams, ioStreams, path))
	cmd.AddCommand(CommandSearch(cliParams, ioStreams, path))
	cmd.AddCommand(CommandInspect(cliParams, ioStreams, path))
	cmd.AddCommand(CommandDelete(cliParams, ioStreams, path))
	cmd.AddCommand(CommandPrune(cliParams, ioStreams, path))
	cmd.AddCommand(CommandSave(cliParams, ioStreams, path))
	cmd.AddCommand(CommandLoad(cliParams, ioStreams, path))
	cmd.AddCommand(CommandPush(cliParams, ioStreams, path))
	cmd.AddCommand(CommandPull(cliParams, ioStreams, path))
	cmd.AddCommand(CommandTags(cliParams, ioStreams, path))
	cmd.AddCommand(CommandLogin(cliParams, ioStreams, path))
	cmd.AddCommand(CommandLogout(cliParams, ioStreams, path))
	cmd.AddCommand(CommandRemote(cliParams, ioStreams, path))
	cmd.AddCommand(CommandAttach(cliParams, ioStreams, path))
	cmd.AddCommand(CommandIndex(cliParams, ioStreams, path))

	return cmd
}

// hintOnAuthError checks whether err represents a 401/403 authentication
// failure and writes an actionable remediation Hint: line to stderr suggesting
// 'auth login' (when a matching handler exists) or 'catalog login', skipping
// emission only when WriteError already emitted equivalent login guidance.
func hintOnAuthError(ctx context.Context, w *writer.Writer, registry string, err error) {
	hintOnCatalogAuthError(ctx, w, registry, "", "", err)
}

func hintOnCatalogAuthError(ctx context.Context, w *writer.Writer, registry, selectedCatalog, explicitHandler string, err error) {
	if err == nil || w == nil {
		return
	}
	errStr := err.Error()
	if !catalog.IsAuthError(err) &&
		!strings.Contains(errStr, "Unauthorized") &&
		!strings.Contains(errStr, "Forbidden") {
		return
	}

	var urlPath string
	var errResp *errcode.ErrorResponse
	if errors.As(err, &errResp) && errResp != nil && errResp.URL != nil {
		urlPath = errResp.URL.Path
	}

	bin := settings.InvocationPrefixFromContext(ctx)
	reqProfile := catalog.RequestAuthProfileFromContext(ctx)
	handler := catalog.ResolveHintAuthProvider(config.FromContext(ctx), registry, urlPath, selectedCatalog, explicitHandler, reqProfile)

	var targetCmd, contextualHint string
	if loginCmd := catalog.FormatAuthLoginCommand(bin, handler); loginCmd != "" {
		targetCmd = loginCmd
		if registry != "" {
			contextualHint = fmt.Sprintf("run '%s' to authenticate (credentials are bridged to %s automatically)", targetCmd, registry)
		} else {
			contextualHint = fmt.Sprintf("run '%s' to authenticate", targetCmd)
		}
	}
	if contextualHint == "" {
		if registry == "" {
			if w.WasHinted(err) {
				return
			}
			w.Hintf("run '%s catalog login <registry>' to authenticate", bin)
			return
		}
		targetCmd = fmt.Sprintf("%s catalog login %s", bin, registry)
		contextualHint = fmt.Sprintf("run '%s' to authenticate", targetCmd)
	}

	quotedCmd := "'" + targetCmd + "'"
	for _, prev := range w.LastHintsFor(err) {
		if strings.Contains(prev, quotedCmd) {
			return
		}
	}
	w.Hint(contextualHint)
}

// warnStaleCredentials emits a user-facing warning when a request made with
// ctx (prepared with catalog.WithCredentialRejections) fell back to anonymous
// access because the registry rejected the stored credentials. Includes the
// credential source and a fix command.
func warnStaleCredentials(ctx context.Context, w *writer.Writer) {
	degraded := catalog.CredentialRejection(ctx)
	if degraded == nil {
		return
	}

	// Use the specific credential source when available, fall back to
	// a handler-based or generic description.
	source := degraded.CredentialSource
	if source == "" {
		if degraded.Handler != "" {
			source = fmt.Sprintf("%s auth handler credentials", degraded.Handler)
		} else {
			source = "stored credentials"
		}
	}

	w.WarnStderrf("Your %s for %s were rejected — fell back to anonymous access.", source, degraded.Registry)
	w.PlainStderrf("  To fix: %s", authLoginHint(ctx, degraded.Registry, degraded.Handler))
}

// resolveAuthProvider attempts to find and return the auth provider name for a registry.
// It checks:
//  1. Catalog config authProvider field (when catalogFlag resolves to a named catalog)
//  2. catalog.AuthProviderForRegistry (host-matched catalog config, then
//     InferAuthHandler built-in + custom OAuth2 mappings)
//  3. The default catalog's authProvider
//
// Returns "" if no provider can be resolved.
// This is best-effort — push/pull/delete still work via credential store alone.
func resolveAuthProvider(ctx context.Context, registry, catalogFlag string) string {
	var handlerName string
	cfg := config.FromContext(ctx)

	// Try catalog config first (has explicit authProvider field)
	if catalogFlag != "" && !catalog.LooksLikeCatalogURL(catalogFlag) && cfg != nil {
		if cat, ok := cfg.GetCatalog(catalogFlag); ok && cat.AuthProvider != "" {
			handlerName = cat.AuthProvider
		}
	}

	// Try inference from registry host (e.g. *.pkg.dev → gcp, ghcr.io → github).
	// This must run before the default-catalog fallback so that a full OCI ref
	// like "us-central1-docker.pkg.dev/..." picks up the correct handler even
	// when the default catalog points to a different provider.
	if handlerName == "" {
		handlerName = catalog.AuthProviderForRegistry(ctx, registry)
	}

	// Fall back to default catalog's authProvider (last resort).
	if handlerName == "" && cfg != nil {
		if cat, ok := cfg.GetDefaultCatalog(); ok && cat.AuthProvider != "" {
			handlerName = cat.AuthProvider
		}
	}

	return handlerName
}

// resolveAuthHandler resolves the auth handler for a registry. Returns nil if
// no handler can be resolved (push/pull still works via credential store alone).
func resolveAuthHandler(ctx context.Context, registry, catalogFlag string) auth.Handler {
	name := resolveAuthProvider(ctx, registry, catalogFlag)
	if name == "" {
		return nil
	}
	handler, err := auth.GetHandler(ctx, name)
	if err != nil {
		return nil
	}
	return handler
}

// authHandlerName returns the handler name or empty string if nil.
func authHandlerName(h auth.Handler) string {
	if h == nil {
		return ""
	}
	return h.Name()
}

// resolveAuthScope returns the authScope for a registry. It checks:
//  1. The named catalog's authScope (when catalogFlag names a catalog)
//  2. A configured catalog on the same host as catalogFlag (when it is a URL)
//  3. catalog.AuthScopeForRegistry for the resolved registry, so a full remote
//     reference without --catalog still gets the scope configured for its host
func resolveAuthScope(ctx context.Context, registry, catalogFlag string) string {
	if cfg := config.FromContext(ctx); cfg != nil && catalogFlag != "" {
		// Try named catalog first.
		if cat, ok := cfg.GetCatalog(catalogFlag); ok && cat.AuthScope != "" {
			return cat.AuthScope
		}

		// Match by registry host from catalogFlag (when it's a URL).
		if catalog.LooksLikeCatalogURL(catalogFlag) {
			host, _ := catalog.ParseCatalogURL(catalogFlag)
			for _, cat := range cfg.Catalogs {
				if cat.URL == "" || cat.AuthScope == "" {
					continue
				}
				catHost, _ := catalog.ParseCatalogURL(cat.URL)
				if catHost == host {
					return cat.AuthScope
				}
			}
		}
	}

	return catalog.AuthScopeForRegistry(ctx, registry)
}

// resolveDiscoveryStrategy returns the discovery strategy for a named catalog.
// Returns empty string (treated as "auto") when no catalog config is found.
func resolveDiscoveryStrategy(ctx context.Context, catalogFlag string) config.DiscoveryStrategy {
	cfg := config.FromContext(ctx)
	if cfg == nil || catalogFlag == "" {
		return ""
	}
	if cat, ok := cfg.GetCatalog(catalogFlag); ok {
		return cat.DiscoveryStrategy
	}
	return ""
}

// resolveCatalogInsecure returns true when insecure TLS is enabled by CLI flag
// or configured on the matching catalog entry in application config.
func resolveCatalogInsecure(ctx context.Context, registry, catalogFlag string, flagInsecure bool) bool {
	if flagInsecure {
		return true
	}
	cfg := config.FromContext(ctx)
	if cfg == nil {
		return false
	}
	if catalogFlag != "" {
		if cat, ok := cfg.GetCatalog(catalogFlag); ok {
			return cat.Insecure
		}
	}
	if registry != "" {
		var sawInsecure, sawSecure bool
		for _, cat := range cfg.Catalogs {
			if cat.URL == "" {
				continue
			}
			catHost, _ := catalog.ParseCatalogURL(cat.URL)
			if catHost != registry {
				continue
			}
			if cat.Insecure {
				sawInsecure = true
			} else {
				sawSecure = true
			}
		}
		return sawInsecure && !sawSecure
	}
	return false
}

// verboseRemoteInfo logs user-facing verbose diagnostics about how a remote
// catalog operation was resolved: registry, repository, auth provider, scope,
// credential source, and provider auth status.
// Safe to call even when --verbose is off (Writer.Verbosef short-circuits).
func verboseRemoteInfo(ctx context.Context, w *writer.Writer, registry, repository, provider, scope string) {
	if !w.VerboseEnabled() {
		return
	}

	w.Verbosef("Registry: %s", registry)
	w.Verbosef("Repository: %s", repository)

	if provider != "" {
		w.Verbosef("Auth provider: %s", provider)
		if scope != "" {
			w.Verbosef("Auth scope: %s", scope)
		}

		// Try to get handler from context for status diagnostics (CLI only).
		handler, err := auth.GetHandler(ctx, provider)
		if err != nil || handler == nil {
			w.Verbosef("Auth status: unknown (handler %q not available)", provider)
			w.Verbose("Credentials: bridged from auth handler on-the-fly")
			return
		}

		// Check handler auth status for troubleshooting.
		status, err := handler.Status(ctx)
		switch {
		case err != nil:
			w.Verbosef("Auth status: unknown (check failed: %v)", err)
		case !status.Authenticated:
			reason := status.Reason
			if reason == "" {
				reason = "not logged in"
			}
			w.Verbosef("Auth status: NOT AUTHENTICATED (%s)", reason)
			w.Verbosef("Credential bridging will fail -- run 'auth login %s' first", provider)
		default:
			identity := ""
			if status.Claims != nil {
				if status.Claims.Email != "" {
					identity = status.Claims.Email
				} else if status.Claims.Username != "" {
					identity = status.Claims.Username
				}
			}
			if identity != "" {
				w.Verbosef("Auth status: authenticated as %s", identity)
			} else {
				w.Verbose("Auth status: authenticated")
			}
			if !status.ExpiresAt.IsZero() {
				remaining := time.Until(status.ExpiresAt)
				if remaining <= 0 {
					w.Verbose("Auth expiry: EXPIRED -- credentials may fail, re-authenticate if needed")
				} else {
					w.Verbosef("Auth expiry: %s remaining", remaining.Truncate(time.Second))
				}
			}
		}
		w.Verbose("Credentials: bridged from auth provider on-the-fly")
	} else {
		w.Verbose("Auth provider: none (using stored registry credentials)")
	}
}

// verboseCredentialSource logs the actual credential source that was resolved
// during the most recent OCI operation. Call after the first OCI call (Fetch,
// List, CopyToLocal, FetchIndex) so the lazy credential function has executed.
func verboseCredentialSource(w *writer.Writer, rc *catalog.RemoteCatalog) {
	if source := rc.CredentialSource(); source != "" {
		w.Verbosef("Credential source: %s", source)
	}
}

// verboseRefInfo logs user-facing verbose diagnostics about how a reference
// was parsed.
func verboseRefInfo(w *writer.Writer, name, kind, version string) {
	msg := "Reference: name=" + name
	if kind != "" {
		msg += " kind=" + kind
	}
	if version != "" {
		msg += " version=" + version
	}
	w.Verbose(msg)
}

// resolveVersionConstraint lists all versions of the artifact in the
// catalog, applies the constraint, and returns the best (highest) match.
// The returned Reference has Kind, Name, and Version populated.
func resolveVersionConstraint(ctx context.Context, cat catalog.Catalog, ref catalog.Reference, constraint string) (catalog.Reference, error) {
	artifacts, err := cat.List(ctx, ref.Kind, ref.Name)
	if err != nil {
		return ref, fmt.Errorf("failed to list versions for constraint resolution: %w", err)
	}

	filtered, err := filterArtifactsByConstraint(artifacts, constraint)
	if err != nil {
		return ref, err
	}

	if len(filtered) == 0 {
		return ref, fmt.Errorf("no versions of %q match constraint %q", ref.Name, constraint)
	}

	// filtered is sorted descending (newest first) by filterArtifactsByConstraint
	best := filtered[0].Reference
	return best, nil
}

// filterArtifactsByConstraint filters a list of catalog artifacts by a semver
// version constraint string. When a constraint is provided, artifacts with nil
// versions are excluded from the result. When constraint is empty, the input
// is returned unchanged. Results are sorted descending (newest first).
func filterArtifactsByConstraint(artifacts []catalog.ArtifactInfo, constraint string) ([]catalog.ArtifactInfo, error) {
	return catalog.FilterByVersionConstraint(artifacts, constraint)
}

// filterPreReleaseArtifacts removes artifacts with pre-release versions
// (e.g. 1.0.0-beta.1). If all artifacts are pre-release, returns the
// original slice unchanged to avoid returning empty results.
func filterPreReleaseArtifacts(artifacts []catalog.ArtifactInfo) []catalog.ArtifactInfo {
	stable := make([]catalog.ArtifactInfo, 0, len(artifacts))
	for _, a := range artifacts {
		if !catalog.IsPreRelease(a.Reference.Version) {
			stable = append(stable, a)
		}
	}
	if len(stable) == 0 {
		return artifacts
	}
	return stable
}

// filterArtifactsByCatalog keeps only artifacts whose Catalog field matches the
// given name (case-sensitive).
func filterArtifactsByCatalog(artifacts []catalog.ArtifactInfo, catalogName string) []catalog.ArtifactInfo {
	filtered := make([]catalog.ArtifactInfo, 0, len(artifacts))
	for _, a := range artifacts {
		if a.Catalog == catalogName {
			filtered = append(filtered, a)
		}
	}
	return filtered
}

// isConfiguredCatalog returns true if the given name matches a catalog entry
// in the application configuration.
func isConfiguredCatalog(ctx context.Context, name string) bool {
	cfg := config.FromContext(ctx)
	if cfg == nil {
		return false
	}
	_, ok := cfg.GetCatalog(name)
	return ok
}

// deduplicateArtifacts merges rows with the same name+tag+kind across catalogs.
// It delegates to catalog.DeduplicateArtifacts (shared with the MCP
// catalog_list_plugins tool) so dedup behavior is identical across surfaces.
func deduplicateArtifacts(artifacts []catalog.ArtifactInfo) []catalog.ArtifactInfo {
	return catalog.DeduplicateArtifacts(artifacts)
}
