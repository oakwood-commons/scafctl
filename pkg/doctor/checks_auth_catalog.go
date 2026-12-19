// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"time"

	"github.com/go-logr/logr"
	"github.com/oakwood-commons/scafctl/pkg/auth"
	"github.com/oakwood-commons/scafctl/pkg/auth/diagnose"
	authofficial "github.com/oakwood-commons/scafctl/pkg/auth/official"
	"github.com/oakwood-commons/scafctl/pkg/catalog"
	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/httpc"
	"github.com/oakwood-commons/scafctl/pkg/paths"
	"github.com/oakwood-commons/scafctl/pkg/plugin"
	"github.com/oakwood-commons/scafctl/pkg/secrets"
)

func runAuthChecks(ctx context.Context, r *runner) []CheckResult {
	results := make([]CheckResult, 0, 8)

	authReg := auth.RegistryFromContext(ctx)
	var handlerNames []string
	if authReg != nil {
		handlerNames = authReg.ListContext(ctx)
	}

	cfg := config.FromContext(ctx)
	if len(handlerNames) == 0 {
		msg := "no auth handlers installed"
		if officialReg := authofficial.RegistryFromContext(ctx); officialReg != nil && officialReg.Len() > 0 {
			msg = fmt.Sprintf("no auth handlers installed yet; available on demand: %s", strings.Join(officialReg.Names(), ", "))
		}
		results = append(results, CheckResult{
			Status:   StatusPass,
			Category: CategoryAuth,
			Check:    "auth handlers",
			Message:  msg,
		})
	} else {
		var unauthenticated []string
		for _, name := range handlerNames {
			if ctx.Err() != nil {
				return results
			}
			h, ok := authReg.GetRegistered(name)
			if !ok || h == nil {
				continue
			}
			res, simplyUnauth := checkRegisteredAuthHandler(ctx, h, cfg, r.binName, r.opts.Offline)
			if simplyUnauth {
				unauthenticated = append(unauthenticated, name)
				continue
			}
			results = append(results, res)
		}
		if ctx.Err() == nil && len(unauthenticated) > 0 {
			results = append(results, CheckResult{
				Status:   StatusInfo,
				Category: CategoryAuth,
				Check:    "not logged in",
				Message:  fmt.Sprintf("%s (run '%s auth login <handler>' when needed)", strings.Join(unauthenticated, ", "), r.binName),
			})
		}
	}

	for _, envCheck := range diagnose.RunEnvVarChecks() {
		status := mapDiagnoseStatus(envCheck.Status)
		remediation := ""
		if status != StatusPass && status != StatusInfo {
			if strings.Contains(envCheck.Message, "GOOGLE_APPLICATION_CREDENTIALS") {
				remediation = "verify GOOGLE_APPLICATION_CREDENTIALS points to a valid service_account JSON file"
			} else if strings.Contains(envCheck.Message, "GOOGLE_EXTERNAL_ACCOUNT") {
				remediation = "verify GOOGLE_EXTERNAL_ACCOUNT points to a valid external_account JSON file"
			}
		}
		results = append(results, CheckResult{
			Status:      status,
			Category:    CategoryAuth,
			Check:       envCheck.Name,
			Message:     envCheck.Message,
			Remediation: remediation,
		})
	}

	if !r.opts.Offline && ctx.Err() == nil {
		skew := diagnose.RunClockSkewCheck(ctx, r.httpClient(ctx))
		if ctx.Err() != nil {
			return results
		}
		skewStatus := mapDiagnoseStatus(skew.Status)
		skewRemediation := ""
		if skewStatus != StatusPass && skewStatus != StatusInfo {
			skewRemediation = "synchronize system clock with an NTP time server"
		}
		results = append(results, CheckResult{
			Status:      skewStatus,
			Category:    CategoryAuth,
			Check:       skew.Name,
			Message:     skew.Message,
			Remediation: skewRemediation,
		})
	}

	return results
}

func checkRegisteredAuthHandler(ctx context.Context, handler auth.Handler, cfg *config.Config, binName string, offline bool) (CheckResult, bool) {
	name := handler.Name()
	profile := auth.ResolveActiveProfile(ctx, name)
	ctx = auth.WithProfileResolved(auth.WithProfile(ctx, profile))
	checkName := name
	loginRemediation := fmt.Sprintf("%s auth login %s", binName, name)

	if offline {
		if lazy, ok := handler.(*plugin.LazyAuthHandlerWrapper); ok && !lazy.IsInitialized() && lazy.HasVerifyBeforeStart() {
			return CheckResult{
				Status:   StatusPass,
				Category: CategoryAuth,
				Check:    checkName,
				Message:  "cached auth handler plugin installed (online verification skipped in offline mode)",
			}, false
		}
	}

	st, err := handler.Status(ctx)
	if err != nil {
		if errors.Is(err, secrets.ErrReadOnlyStore) {
			return CheckResult{
				Status:      StatusWarn,
				Category:    CategoryAuth,
				Check:       checkName,
				Message:     "cached plugin verification deferred until expired catalog credentials are renewed",
				Remediation: fmt.Sprintf("%s auth status", binName),
			}, false
		}
		return CheckResult{
			Status:      StatusFail,
			Category:    CategoryAuth,
			Check:       checkName,
			Message:     fmt.Sprintf("status check failed: %v", err),
			Remediation: fmt.Sprintf("%s auth diagnose %s", binName, name),
		}, false
	}

	if st == nil || !st.Authenticated {
		if lister, ok := handler.(auth.TokenLister); ok {
			tokens, listErr := lister.ListCachedTokens(ctx)
			expired := countExpiredCachedTokens(tokens)
			if listErr != nil {
				errMsg := fmt.Sprintf("not authenticated (cached token scan incomplete: %v)", listErr)
				remed := loginRemediation
				if expired > 0 {
					errMsg = fmt.Sprintf("not authenticated (%d/%d readable cached token(s) expired; scan incomplete: %v)", expired, len(tokens), listErr)
					remed = fmt.Sprintf("%s auth token purge %s # or: %s", binName, name, loginRemediation)
				}
				return CheckResult{
					Status:      StatusWarn,
					Category:    CategoryAuth,
					Check:       checkName,
					Message:     errMsg,
					Remediation: remed,
				}, false
			}
			if expired > 0 {
				return CheckResult{
					Status:      StatusWarn,
					Category:    CategoryAuth,
					Check:       checkName,
					Message:     fmt.Sprintf("not authenticated (%d/%d cached token(s) expired)", expired, len(tokens)),
					Remediation: fmt.Sprintf("%s auth token purge %s", binName, name),
				}, false
			}
		}
		if st != nil {
			if reason := strings.TrimSpace(st.Reason); !isCleanUnauthenticatedReason(reason) {
				remed := fmt.Sprintf("%s auth diagnose %s", binName, name)
				if strings.Contains(strings.ToLower(reason), "expired") {
					remed = loginRemediation
				}
				return CheckResult{
					Status:      StatusWarn,
					Category:    CategoryAuth,
					Check:       checkName,
					Message:     fmt.Sprintf("not authenticated (%s)", reason),
					Remediation: remed,
				}, false
			}
		}
		return CheckResult{}, true
	}

	if !st.ExpiresAt.IsZero() && time.Now().After(st.ExpiresAt) {
		return CheckResult{
			Status:      StatusWarn,
			Category:    CategoryAuth,
			Check:       checkName,
			Message:     "session credentials have expired",
			Remediation: loginRemediation,
		}, false
	}

	identity := ""
	if st.Claims != nil && !hasSecretRefCustomUsername(cfg, name) {
		identity = st.Claims.DisplayIdentity()
	}
	msg := "authenticated"
	if identity != "" {
		msg = fmt.Sprintf("authenticated as %s", identity)
	}

	if lister, ok := handler.(auth.TokenLister); ok {
		tokens, listErr := lister.ListCachedTokens(ctx)
		expired := countExpiredCachedTokens(tokens)
		if listErr != nil {
			errMsg := fmt.Sprintf("%s (cached token scan incomplete: %v)", msg, listErr)
			remed := loginRemediation
			if expired > 0 {
				errMsg = fmt.Sprintf("%s (%d/%d readable cached token(s) expired; scan incomplete: %v)", msg, expired, len(tokens), listErr)
				remed = fmt.Sprintf("%s auth token purge %s # or: %s", binName, name, loginRemediation)
			}
			return CheckResult{
				Status:      StatusWarn,
				Category:    CategoryAuth,
				Check:       checkName,
				Message:     errMsg,
				Remediation: remed,
			}, false
		}
		if expired > 0 {
			return CheckResult{
				Status:      StatusWarn,
				Category:    CategoryAuth,
				Check:       checkName,
				Message:     fmt.Sprintf("%s (%d/%d cached token(s) expired)", msg, expired, len(tokens)),
				Remediation: fmt.Sprintf("%s auth token purge %s", binName, name),
			}, false
		}
	}

	return CheckResult{
		Status:   StatusPass,
		Category: CategoryAuth,
		Check:    checkName,
		Message:  msg,
	}, false
}

func countExpiredCachedTokens(tokens []*auth.CachedTokenInfo) int {
	expired := 0
	for _, t := range tokens {
		if t != nil && t.IsExpired {
			expired++
		}
	}
	return expired
}

func isCleanUnauthenticatedReason(reason string) bool {
	switch strings.ToLower(strings.TrimSpace(reason)) {
	case "", "not logged in", "not authenticated", "no credentials stored":
		return true
	default:
		return false
	}
}

func hasSecretRefCustomUsername(cfg *config.Config, handlerName string) bool {
	if cfg == nil {
		return false
	}
	for _, oc := range cfg.Auth.CustomOAuth2 {
		if oc.Name == handlerName && config.IsSecretRef(oc.Username) {
			return true
		}
	}
	return false
}

func runCatalogChecks(ctx context.Context, r *runner) []CheckResult {
	results := make([]CheckResult, 0, 4)

	cfg := config.FromContext(ctx)
	results = append(results, checkSignaturePolicy(ctx, cfg, r.binName))

	if cfg == nil || len(cfg.Catalogs) == 0 {
		results = append(results, CheckResult{
			Status:   StatusPass,
			Category: CategoryCatalog,
			Check:    "catalogs",
			Message:  "no remote catalogs configured (using local catalog)",
		})
		return results
	}

	if cfg.Settings.DefaultCatalog != "" {
		if _, ok := cfg.GetCatalog(cfg.Settings.DefaultCatalog); !ok {
			results = append(results, CheckResult{
				Status:      StatusWarn,
				Category:    CategoryCatalog,
				Check:       "default catalog",
				Message:     fmt.Sprintf("settings.defaultCatalog %q does not match any configured catalog", cfg.Settings.DefaultCatalog),
				Remediation: fmt.Sprintf("%s catalog remote list", r.binName),
			})
		}
	}

	if authReg := auth.RegistryFromContext(ctx); authReg != nil {
		_ = authReg.ListContext(ctx)
	}
	credStore := catalog.NewCredentialStoreMetadataOnly(logr.Discard(), r.binName)

	checkedCount := 0
	for i := range cfg.Catalogs {
		if ctx.Err() != nil {
			return results
		}
		cat := cfg.Catalogs[i]
		if cat.Name == config.CatalogNameOfficial && cfg.Settings.DisableOfficialCatalog {
			continue
		}
		checkedCount++
		res := checkSingleCatalog(ctx, r, cfg, credStore, cat)
		if ctx.Err() != nil {
			return results
		}
		results = append(results, res)
	}

	if checkedCount == 0 {
		results = append(results, CheckResult{
			Status:   StatusPass,
			Category: CategoryCatalog,
			Check:    "catalogs",
			Message:  "official catalog disabled and no custom catalogs configured",
		})
	}

	return results
}

func checkSignaturePolicy(ctx context.Context, cfg *config.Config, binName string) CheckResult {
	remediation := fmt.Sprintf("%s config validate", binName)

	if pol := plugin.SignaturePolicyFromContext(ctx); pol != nil {
		if err := pol.Validate(); err != nil {
			return CheckResult{
				Status:      StatusFail,
				Category:    CategoryCatalog,
				Check:       "signature policy",
				Message:     fmt.Sprintf("embedder signature policy invalid: %v", err),
				Remediation: remediation,
			}
		}
		if !pol.IsEnabled() {
			return CheckResult{
				Status:   StatusPass,
				Category: CategoryCatalog,
				Check:    "signature policy",
				Message:  "plugin signature verification disabled (mode: off)",
			}
		}
		return CheckResult{
			Status:   StatusPass,
			Category: CategoryCatalog,
			Check:    "signature policy",
			Message:  fmt.Sprintf("plugin signature verification %s (%d issuer(s), %d identity pattern(s))", pol.Mode, len(pol.TrustedIssuers), len(pol.TrustedIdentities)),
		}
	}

	if cfg == nil {
		return CheckResult{
			Status:   StatusPass,
			Category: CategoryCatalog,
			Check:    "signature policy",
			Message:  "plugin signature verification disabled (mode: off)",
		}
	}

	if err := cfg.Plugins.Signatures.Validate(); err != nil {
		return CheckResult{
			Status:      StatusFail,
			Category:    CategoryCatalog,
			Check:       "signature policy",
			Message:     fmt.Sprintf("plugins.signatures invalid: %v", err),
			Remediation: remediation,
		}
	}

	pol, err := plugin.SignaturePolicyFromRaw(
		cfg.Plugins.Signatures.Mode,
		cfg.Plugins.Signatures.TrustedIssuers,
		cfg.Plugins.Signatures.TrustedIdentities,
	)
	if err != nil {
		return CheckResult{
			Status:      StatusFail,
			Category:    CategoryCatalog,
			Check:       "signature policy",
			Message:     fmt.Sprintf("plugins.signatures invalid: %v", err),
			Remediation: remediation,
		}
	}
	if pol == nil || !pol.IsEnabled() {
		return CheckResult{
			Status:   StatusPass,
			Category: CategoryCatalog,
			Check:    "signature policy",
			Message:  "plugin signature verification disabled (mode: off)",
		}
	}
	if err := pol.Validate(); err != nil {
		return CheckResult{
			Status:      StatusFail,
			Category:    CategoryCatalog,
			Check:       "signature policy",
			Message:     fmt.Sprintf("plugins.signatures invalid: %v", err),
			Remediation: remediation,
		}
	}

	return CheckResult{
		Status:   StatusPass,
		Category: CategoryCatalog,
		Check:    "signature policy",
		Message:  fmt.Sprintf("plugin signature verification %s (%d issuer(s), %d identity pattern(s))", pol.Mode, len(pol.TrustedIssuers), len(pol.TrustedIdentities)),
	}
}

func checkSingleCatalog(ctx context.Context, r *runner, cfg *config.Config, credStore *catalog.CredentialStore, cat config.CatalogConfig) CheckResult {
	name := cat.Name
	if name == "" {
		name = "<unnamed>"
	}
	checkName := name
	cfgRemediation := fmt.Sprintf("%s config validate", r.binName)

	if err := cat.Validate(); err != nil {
		return CheckResult{
			Status:      StatusFail,
			Category:    CategoryCatalog,
			Check:       checkName,
			Message:     fmt.Sprintf("invalid catalog configuration: %v", err),
			Remediation: cfgRemediation,
		}
	}

	switch cat.Type {
	case config.CatalogTypeFilesystem:
		targetPath := cat.Path
		if targetPath == "" && cat.Name == config.CatalogNameLocal {
			targetPath = filepath.Join(paths.DataHome(), r.binName, paths.CatalogDirName)
		}
		if strings.TrimSpace(targetPath) == "" {
			return CheckResult{
				Status:      StatusFail,
				Category:    CategoryCatalog,
				Check:       checkName,
				Message:     "filesystem catalog has an empty path",
				Remediation: cfgRemediation,
			}
		}
		expanded, err := paths.ExpandHome(targetPath)
		if err != nil {
			return CheckResult{
				Status:      StatusWarn,
				Category:    CategoryCatalog,
				Check:       checkName,
				Message:     fmt.Sprintf("cannot expand catalog path %q: %v", targetPath, err),
				Remediation: cfgRemediation,
			}
		}
		existing, collision, statErr := findExistingAncestorDir(expanded)
		if collision != "" {
			return CheckResult{
				Status:      StatusFail,
				Category:    CategoryCatalog,
				Check:       checkName,
				Message:     fmt.Sprintf("filesystem catalog path %s collides with regular file %s", expanded, collision),
				Remediation: fmt.Sprintf("remove or rename %s", collision),
			}
		}
		if statErr != nil {
			return CheckResult{
				Status:      StatusWarn,
				Category:    CategoryCatalog,
				Check:       checkName,
				Message:     fmt.Sprintf("cannot access filesystem catalog path %s: %v", expanded, statErr),
				Remediation: cfgRemediation,
			}
		}
		return CheckResult{
			Status:   StatusPass,
			Category: CategoryCatalog,
			Check:    checkName,
			Message:  fmt.Sprintf("filesystem catalog at %s (verified via %s)", expanded, existing),
		}

	case config.CatalogTypeOCI, "":
		if strings.TrimSpace(cat.URL) == "" {
			return CheckResult{
				Status:      StatusFail,
				Category:    CategoryCatalog,
				Check:       checkName,
				Message:     "OCI catalog has an empty url",
				Remediation: cfgRemediation,
			}
		}
		safeDisplayURL := sanitizeCatalogURLForDisplay(cat.URL)
		registry, _ := catalog.ParseCatalogURL(cat.URL)
		if err := config.ValidateGitHost(registry); err != nil {
			return CheckResult{
				Status:      StatusFail,
				Category:    CategoryCatalog,
				Check:       checkName,
				Message:     fmt.Sprintf("invalid OCI registry host in %q", safeDisplayURL),
				Remediation: cfgRemediation,
			}
		}

		credSource := resolveCatalogCredentialSource(ctx, r, cfg, credStore, cat, registry)

		if r.opts.Offline {
			return CheckResult{
				Status:   StatusPass,
				Category: CategoryCatalog,
				Check:    checkName,
				Message:  fmt.Sprintf("OCI catalog %s syntax valid (reachability skipped in offline mode; credentials: %s)", safeDisplayURL, credSource),
			}
		}

		insecureProbe := cat.Insecure || strings.HasPrefix(cat.URL, "http://")
		statusCode, probeErr := probeOCIRegistry(ctx, r.httpClient(ctx), registry, insecureProbe)
		if probeErr != nil {
			probeScheme := "https"
			if insecureProbe {
				probeScheme = "http"
			}
			explained := httpc.ExplainURLError(ctx, fmt.Sprintf("%s://%s/v2/", probeScheme, registry), probeErr)
			probeRemediation := fmt.Sprintf("check network connectivity or run '%s catalog login %s'", r.binName, registry)
			if errors.Is(probeErr, httpc.ErrBlockedByPolicy) {
				probeRemediation = fmt.Sprintf("add the registry range to httpClient.allowedPrivateCIDRs in config.yaml or check '%s config view'", r.binName)
			}
			return CheckResult{
				Status:      StatusWarn,
				Category:    CategoryCatalog,
				Check:       checkName,
				Message:     fmt.Sprintf("could not reach OCI registry %s (credentials: %s): %v", registry, credSource, explained),
				Remediation: probeRemediation,
			}
		}
		if statusCode == http.StatusUnauthorized || statusCode == http.StatusForbidden {
			return CheckResult{
				Status:   StatusPass,
				Category: CategoryCatalog,
				Check:    checkName,
				Message:  fmt.Sprintf("OCI registry %s reachable (HTTP %d auth challenge on /v2/; credentials: %s)", registry, statusCode, credSource),
			}
		}
		if statusCode < http.StatusOK || statusCode >= http.StatusMultipleChoices {
			return CheckResult{
				Status:      StatusWarn,
				Category:    CategoryCatalog,
				Check:       checkName,
				Message:     fmt.Sprintf("OCI registry %s returned unexpected HTTP %d on /v2/ (credentials: %s)", registry, statusCode, credSource),
				Remediation: fmt.Sprintf("verify OCI /v2/ endpoint and registry URL for %s", registry),
			}
		}
		return CheckResult{
			Status:   StatusPass,
			Category: CategoryCatalog,
			Check:    checkName,
			Message:  fmt.Sprintf("OCI registry %s reachable (HTTP %d; credentials: %s)", registry, statusCode, credSource),
		}

	default:
		return CheckResult{
			Status:      StatusFail,
			Category:    CategoryCatalog,
			Check:       checkName,
			Message:     fmt.Sprintf("unsupported catalog type %q", cat.Type),
			Remediation: cfgRemediation,
		}
	}
}

// resolveCatalogCredentialSource determines the effective credential source
// that runtime OCI catalog access would use for cat/registry, matching the
// precedence in pkg/catalog/remote.go: authenticated auth handler -> env vars
// -> Docker/Podman config -> native store -> anonymous.
func resolveCatalogCredentialSource(
	ctx context.Context,
	r *runner,
	cfg *config.Config,
	credStore *catalog.CredentialStore,
	cat config.CatalogConfig,
	registry string,
) string {
	handlerName := cat.AuthProvider
	if handlerName == "" {
		var customHandlers []config.CustomOAuth2Config
		if cfg != nil {
			customHandlers = cfg.Auth.CustomOAuth2
		}
		handlerName = catalog.InferAuthHandler(registry, customHandlers)
	}

	if handlerName != "" {
		effectiveProvider := catalog.ApplyRequestAuthProfile(cfg, handlerName, catalog.RequestAuthProfileFromContext(ctx))
		baseHandler, explicitProfile := auth.ParseProfileKey(effectiveProvider)
		if authReg := auth.RegistryFromContext(ctx); authReg != nil && baseHandler != "" {
			if h, ok := authReg.GetRegistered(baseHandler); ok && h != nil {
				skipStatus := false
				if r.opts.Offline {
					if lazy, isLazy := h.(*plugin.LazyAuthHandlerWrapper); isLazy && !lazy.IsInitialized() && lazy.HasVerifyBeforeStart() {
						skipStatus = true
					}
				}
				if !skipStatus {
					profile := explicitProfile
					if !strings.Contains(effectiveProvider, auth.ProfileSeparator) {
						profile = auth.ResolveActiveProfile(ctx, baseHandler)
					}
					hCtx := auth.WithReadOnlyTokens(auth.WithProfileResolved(auth.WithProfile(ctx, profile)))
					if st, err := h.Status(hCtx); err == nil && st != nil && st.Authenticated &&
						(st.ExpiresAt.IsZero() || !time.Now().After(st.ExpiresAt)) {
						return fmt.Sprintf("auth handler (%s)", effectiveProvider)
					}
				}
			}
		}
	}

	if credStore != nil {
		return credStore.DescribeCredentialSource(registry)
	}
	return "anonymous"
}

func sanitizeCatalogURLForDisplay(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	if strings.Contains(trimmed, "://") {
		u, err := url.Parse(trimmed)
		if err != nil || u.Opaque != "" || strings.Contains(u.Path, "@") ||
			strings.Contains(u.RawQuery, "@") || strings.Contains(u.Fragment, "@") {
			return "<malformed-catalog-url>"
		}
		u.User = nil
		u.RawQuery = ""
		u.Fragment = ""
		return u.String()
	}
	if idx := strings.IndexAny(trimmed, "?#"); idx >= 0 {
		trimmed = trimmed[:idx]
	}
	if atIdx := strings.LastIndexByte(trimmed, '@'); atIdx >= 0 {
		if slashIdx := strings.IndexByte(trimmed, '/'); slashIdx < 0 || atIdx < slashIdx {
			trimmed = trimmed[atIdx+1:]
		}
	}
	return trimmed
}

func probeOCIRegistry(ctx context.Context, client diagnose.HTTPDoer, registry string, insecure bool) (int, error) {
	scheme := "https"
	if insecure {
		scheme = "http"
	}
	endpoint := fmt.Sprintf("%s://%s/v2/", scheme, registry)

	probeCtx, cancel := context.WithTimeout(ctx, DefaultCatalogProbeTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(probeCtx, http.MethodGet, endpoint, nil)
	if err != nil {
		return 0, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, err
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4<<10))
	_ = resp.Body.Close()
	return resp.StatusCode, nil
}
