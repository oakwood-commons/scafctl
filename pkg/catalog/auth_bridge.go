// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package catalog

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/oakwood-commons/scafctl/pkg/auth"
	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/secrets"
)

// RegistryUsernameDefault is the default username for OAuth2 token-based registry auth.
const RegistryUsernameDefault = "oauth2accesstoken"

// RegistryUsernameACR is the Azure Container Registry username for token auth.
// ACR uses a zero-GUID as the username when authenticating with an Entra token.
const RegistryUsernameACR = "00000000-0000-0000-0000-000000000000"

// OpenShift integrated image-registry host patterns. The registry is exposed
// either through a default route (external) or the in-cluster service DNS
// (internal). Custom/renamed registry routes are not matched here; they are
// handled via config.CustomOAuth2Config.Registry exact-host mappings.
const (
	// openshiftRegistryRoutePrefix matches the default exposed route form,
	// e.g. default-route-openshift-image-registry.apps.<cluster-domain>.
	openshiftRegistryRoutePrefix = "default-route-openshift-image-registry."
	// openshiftRegistrySvcPrefix matches the in-cluster service form,
	// e.g. image-registry.openshift-image-registry.svc(.cluster.local)(:5000).
	openshiftRegistrySvcPrefix = "image-registry.openshift-image-registry.svc"
)

// RegistryUsernameProvider is an optional interface for auth handlers that declare
// a custom registry username convention. BridgeAuthToRegistry checks for this
// interface via type assertion on the default (non-built-in) path.
type RegistryUsernameProvider interface {
	RegistryUsername() string
}

// ContextualRegistryUsernameProvider is an optional context-aware extension of
// RegistryUsernameProvider that resolves the registry username for the active
// profile in ctx rather than handler-wide state.
type ContextualRegistryUsernameProvider interface {
	RegistryUsernameForContext(ctx context.Context) string
}

// BridgeAuthToRegistry converts an auth handler's token into OCI registry credentials.
// Each registry type expects a specific username/password convention:
//   - GitHub (ghcr.io): username=<github-username>, password=<access-token>
//   - GCP (gcr.io, *.pkg.dev): username=oauth2accesstoken, password=<access-token>
//   - Entra (*.azurecr.io): username=00000000-0000-0000-0000-000000000000, password=<access-token>
//   - Generic OAuth2: username=oauth2accesstoken (or custom registryUsername), password=<access-token>
func BridgeAuthToRegistry(ctx context.Context, handler auth.Handler, registryHost, scope string) (string, string, error) {
	if handler == nil {
		return "", "", fmt.Errorf("auth handler is nil for registry %s", registryHost)
	}

	opts := auth.TokenOptions{
		Scope:         scope,
		ServerContext: auth.Server,
	}

	token, err := handler.GetToken(ctx, opts)
	if err != nil {
		return "", "", fmt.Errorf("get token from %s handler: %w", handler.Name(), err)
	}
	if token == nil || token.AccessToken == "" {
		return "", "", fmt.Errorf("auth handler %s returned empty token for registry %s", handler.Name(), registryHost)
	}

	username, err := RegistryUsername(ctx, handler, registryHost)
	if err != nil {
		return "", "", fmt.Errorf("determine registry username for %s: %w", registryHost, err)
	}

	return username, token.AccessToken, nil
}

// RegistryUsername determines the appropriate username for a registry based on the auth handler.
func RegistryUsername(ctx context.Context, handler auth.Handler, _ string) (string, error) {
	switch handler.Name() {
	case "github":
		// GHCR expects the GitHub username as the registry username, falling
		// back to the default when Status/claims are unavailable.
		return claimsUsernameOrDefault(ctx, handler), nil

	case "entra":
		// ACR expects the zero-GUID as username
		return RegistryUsernameACR, nil

	case "gcp":
		// GCR/Artifact Registry expects "oauth2accesstoken"
		return RegistryUsernameDefault, nil

	case "openshift":
		// The OpenShift integrated registry accepts the user's token as the
		// password with the OpenShift username as the docker username (like the
		// GitHub case), falling back to the default when unavailable.
		return claimsUsernameOrDefault(ctx, handler), nil

	default:
		// Check if the handler provides a profile-aware or static custom registry
		// username override (e.g., "$oauthtoken" for Quay.io or per-profile robot
		// username configured via CustomOAuth2Config).
		if cp, ok := handler.(ContextualRegistryUsernameProvider); ok {
			if username := cp.RegistryUsernameForContext(ctx); username != "" {
				return username, nil
			}
			return RegistryUsernameDefault, nil
		}
		if p, ok := handler.(RegistryUsernameProvider); ok {
			if username := p.RegistryUsername(); username != "" {
				return username, nil
			}
		}
		// Generic OAuth2 handlers default to oauth2accesstoken
		return RegistryUsernameDefault, nil
	}
}

// claimsUsernameOrDefault returns the handler's authenticated username from its
// Status claims, falling back to RegistryUsernameDefault when Status is
// unavailable or the claim is empty. Used by registries (GHCR, the OpenShift
// integrated registry) that expect the user's own name as the docker username.
func claimsUsernameOrDefault(ctx context.Context, handler auth.Handler) string {
	status, err := handler.Status(ctx)
	if err != nil {
		return RegistryUsernameDefault
	}
	if status.Claims != nil && status.Claims.Username != "" {
		return status.Claims.Username
	}
	return RegistryUsernameDefault
}

// InferAuthHandler maps a registry host to a built-in or custom auth handler name.
// Returns empty string if no handler can be inferred for the registry.
func InferAuthHandler(registryHost string, customHandlers []config.CustomOAuth2Config) string {
	// Built-in mappings
	switch {
	case registryHost == "ghcr.io":
		return "github"
	case strings.HasSuffix(registryHost, ".pkg.dev"),
		registryHost == "gcr.io",
		strings.HasSuffix(registryHost, ".gcr.io"):
		return "gcp"
	case strings.HasSuffix(registryHost, ".azurecr.io"):
		return "entra"
	case isOpenShiftRegistryHost(registryHost):
		return "openshift"
	}

	// Check custom OAuth2 handler registry mappings
	for _, h := range customHandlers {
		if h.Registry != "" && h.Registry == registryHost {
			return h.Name
		}
	}

	return ""
}

// isOpenShiftRegistryHost reports whether host is an OpenShift integrated
// image-registry host: the exposed default route or the in-cluster service DNS.
// The service-form match enforces a boundary after the ".svc" segment (end of
// host, ":" for a port, or "." for a domain suffix) so look-alike hosts such as
// "image-registry.openshift-image-registry.svcevil.example" are not matched and
// cannot be sent an OpenShift token.
func isOpenShiftRegistryHost(host string) bool {
	if strings.HasPrefix(host, openshiftRegistryRoutePrefix) {
		return true
	}
	rest, ok := strings.CutPrefix(host, openshiftRegistrySvcPrefix)
	if !ok {
		return false
	}
	return rest == "" || rest[0] == ':' || rest[0] == '.'
}

// InferDefaultScope returns the default OAuth scope for a known registry host.
// Returns empty string if no default scope is known for the registry.
func InferDefaultScope(registryHost string) string {
	switch {
	case strings.HasSuffix(registryHost, ".pkg.dev"),
		registryHost == "gcr.io",
		strings.HasSuffix(registryHost, ".gcr.io"):
		return "https://www.googleapis.com/auth/cloud-platform"
	}
	return ""
}

// readOnlyCatalogAuthHandler wraps an auth.Handler during read-only catalog
// operations so expired credentials never trigger token refreshes, lock files,
// or refresh-token rotation against a read-only secrets store.
type readOnlyCatalogAuthHandler struct {
	auth.Handler
}

func newReadOnlyCatalogAuthHandler(h auth.Handler) auth.Handler {
	if h == nil {
		return nil
	}
	return &readOnlyCatalogAuthHandler{Handler: h}
}

func (r *readOnlyCatalogAuthHandler) Status(ctx context.Context) (*auth.Status, error) {
	return r.Handler.Status(auth.WithReadOnlyTokens(ctx))
}

func (r *readOnlyCatalogAuthHandler) GetToken(ctx context.Context, opts auth.TokenOptions) (*auth.Token, error) {
	if opts.ForceRefresh {
		return nil, secrets.ErrReadOnlyStore
	}
	ctx = auth.WithReadOnlyTokens(ctx)
	st, err := r.Status(ctx)
	if err != nil {
		return nil, err
	}
	if st == nil || !st.Authenticated {
		return nil, auth.ErrNotAuthenticated
	}
	minValid := opts.MinValidFor
	if minValid <= 0 {
		minValid = auth.DefaultMinValidFor
	}
	if st.ExpiresAt.IsZero() {
		switch st.Flow { //nolint:exhaustive // only mint-on-demand flows can report zero expiry without a cached token
		case auth.FlowClientCredentials,
			auth.FlowWorkloadIdentity,
			auth.FlowServicePrincipal,
			auth.FlowGitHubApp,
			auth.FlowMetadata,
			auth.FlowOnBehalfOf:
			return nil, secrets.ErrReadOnlyStore
		}
	} else if !st.ExpiresAt.After(time.Now().Add(minValid)) {
		return nil, secrets.ErrReadOnlyStore
	}
	return r.Handler.GetToken(ctx, opts)
}

func (r *readOnlyCatalogAuthHandler) InjectAuth(ctx context.Context, req *http.Request, opts auth.TokenOptions) error {
	tok, err := r.GetToken(ctx, opts)
	if err != nil {
		return err
	}
	tokenType := tok.TokenType
	if tokenType == "" {
		tokenType = "Bearer"
	}
	req.Header.Set("Authorization", tokenType+" "+tok.AccessToken)
	return nil
}

func (r *readOnlyCatalogAuthHandler) RegistryUsername() string {
	if p, ok := r.Handler.(RegistryUsernameProvider); ok {
		return p.RegistryUsername()
	}
	return ""
}

func (r *readOnlyCatalogAuthHandler) RegistryUsernameForContext(ctx context.Context) string {
	ctx = auth.WithReadOnlyTokens(ctx)
	if p, ok := r.Handler.(ContextualRegistryUsernameProvider); ok {
		return p.RegistryUsernameForContext(ctx)
	}
	return r.RegistryUsername()
}
