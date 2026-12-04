// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package catalog

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Masterminds/semver/v3"
	"github.com/go-logr/logr"
	scafctlauth "github.com/oakwood-commons/scafctl/pkg/auth"
	config "github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/secrets"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/opencontainers/go-digest"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"oras.land/oras-go/v2"
	"oras.land/oras-go/v2/content"
	"oras.land/oras-go/v2/errdef"
	"oras.land/oras-go/v2/registry/remote"
	"oras.land/oras-go/v2/registry/remote/auth"
	"oras.land/oras-go/v2/registry/remote/retry"
)

// RemoteCatalog implements Catalog interface for OCI registries.
type RemoteCatalog struct {
	name              string
	registry          string
	repository        string
	client            *auth.Client
	insecure          bool
	logger            logr.Logger
	enumerator        registryEnumerator
	discoveryStrategy config.DiscoveryStrategy
	authHandlerUsed   string
	credentialSource  atomic.Value // stores string; written from credential callbacks

	// probeCredentials overrides the credential check; nil uses
	// pingWithCredentials. Set by tests.
	probeCredentials credentialProbe
}

// RemoteCatalogConfig holds configuration for creating a remote catalog.
type RemoteCatalogConfig struct {
	// Name is the catalog identifier (e.g., "company-registry")
	Name string

	// RegistryURL is the registry address (e.g., "ghcr.io", "registry.example.com")
	Registry string

	// Repository is the base repository path (e.g., "myorg/scafctl")
	Repository string

	// CredentialStore provides authentication credentials
	CredentialStore *CredentialStore

	// AuthHandler provides dynamic token injection for this catalog.
	// When set, if the CredentialStore has no credentials for the registry,
	// the handler's token is bridged to OCI registry credentials.
	AuthHandler scafctlauth.Handler

	// AuthScope is the OAuth scope for auth handler token requests.
	AuthScope string

	// Insecure allows HTTP connections (for testing)
	Insecure bool

	// DiscoveryStrategy controls how artifacts are discovered.
	// Empty or "auto" uses API then index fallback (default).
	// "index" skips API and fetches the catalog-index directly.
	// "api" uses API only, no index fallback.
	DiscoveryStrategy config.DiscoveryStrategy

	// Logger for logging operations
	Logger logr.Logger
}

// NewRemoteCatalog creates a remote catalog client.
func NewRemoteCatalog(cfg RemoteCatalogConfig) (*RemoteCatalog, error) {
	if cfg.Name == "" {
		cfg.Name = cfg.Registry
	}

	rc := &RemoteCatalog{
		name:              cfg.Name,
		registry:          cfg.Registry,
		repository:        cfg.Repository,
		insecure:          cfg.Insecure,
		discoveryStrategy: cfg.DiscoveryStrategy,
		authHandlerUsed:   authHandlerName(cfg.AuthHandler),
	}

	// Create auth client with retry
	client := &auth.Client{
		Client: retry.DefaultClient,
		Cache:  auth.NewCache(),
	}

	if cfg.AuthHandler != nil {
		if cfg.CredentialStore != nil {
			// Composite credential function: try auth handler bridge first,
			// fall back to Docker/native credentials.
			client.Credential = func(ctx context.Context, host string) (auth.Credential, error) {
				username, password, bridgeErr := BridgeAuthToRegistry(ctx, cfg.AuthHandler, host, cfg.AuthScope)
				if bridgeErr == nil {
					// Token source bridge succeeded. Log a warning if Docker
					// config also has credentials for this host, since those
					// would have silently taken precedence before this fix.
					if cfg.Logger.V(1).Enabled() {
						if dockerCred, dockerSource, _ := cfg.CredentialStore.CredentialWithSource(ctx, host); dockerCred != auth.EmptyCredential {
							cfg.Logger.V(1).Info("authProvider token used; Docker config credentials for this host were skipped",
								"handler", cfg.AuthHandler.Name(),
								"host", host,
								"dockerSource", dockerSource)
						}
					}
					rc.credentialSource.Store(fmt.Sprintf("%s auth handler token", cfg.AuthHandler.Name()))
					return auth.Credential{
						Username: username,
						Password: password,
					}, nil
				}
				cfg.Logger.V(1).Info("auth handler bridge failed, trying credential store",
					"handler", cfg.AuthHandler.Name(),
					"host", host,
					"error", bridgeErr.Error())
				// Fall back to credential store (Docker config, native store, etc.)
				cred, source, err := cfg.CredentialStore.CredentialWithSource(ctx, host)
				if err == nil && cred != auth.EmptyCredential {
					rc.credentialSource.Store(source)
					return cred, nil
				}
				if errors.Is(bridgeErr, secrets.ErrReadOnlyStore) {
					return auth.EmptyCredential, bridgeErr
				}
				return auth.EmptyCredential, nil
			}
		} else {
			// No credential store, use auth handler directly
			client.Credential = func(ctx context.Context, host string) (auth.Credential, error) {
				username, password, bridgeErr := BridgeAuthToRegistry(ctx, cfg.AuthHandler, host, cfg.AuthScope)
				if bridgeErr != nil {
					if errors.Is(bridgeErr, secrets.ErrReadOnlyStore) {
						return auth.EmptyCredential, bridgeErr
					}
					cfg.Logger.V(1).Info("auth handler bridge failed, using anonymous",
						"handler", cfg.AuthHandler.Name(),
						"host", host,
						"error", bridgeErr.Error())
					return auth.EmptyCredential, nil //nolint:nilerr // graceful degradation to anonymous auth
				}
				rc.credentialSource.Store(fmt.Sprintf("%s auth handler token", cfg.AuthHandler.Name()))
				return auth.Credential{
					Username: username,
					Password: password,
				}, nil
			}
		}
	} else if cfg.CredentialStore != nil {
		client.Credential = func(ctx context.Context, host string) (auth.Credential, error) {
			cred, source, err := cfg.CredentialStore.CredentialWithSource(ctx, host)
			if err == nil && source != "" {
				rc.credentialSource.Store(source)
			}
			return cred, err
		}
	}

	// Set insecure for local development/testing
	if cfg.Insecure {
		client.Client = &http.Client{
			Transport: &http.Transport{
				TLSClientConfig: &tls.Config{
					InsecureSkipVerify: true, //nolint:gosec // Opt-in via --insecure flag for local dev/testing only
				},
			},
		}
	}

	catalogLogger := cfg.Logger.WithName("remote-catalog").WithValues("catalog", cfg.Name)

	enumCfg := enumeratorConfig{
		authHandler: cfg.AuthHandler,
		authScope:   cfg.AuthScope,
		registry:    cfg.Registry,
		repository:  cfg.Repository,
		client:      client,
		insecure:    cfg.Insecure,
		logger:      catalogLogger,
	}

	rc.client = client
	rc.logger = catalogLogger
	rc.enumerator = selectEnumerator(enumCfg)

	return rc, nil
}

// authHandlerName returns the handler name or empty string if nil.
func authHandlerName(h scafctlauth.Handler) string {
	if h == nil {
		return ""
	}
	return h.Name()
}

// Name returns the catalog identifier.
func (c *RemoteCatalog) Name() string {
	return c.name
}

// Registry returns the registry address.
func (c *RemoteCatalog) Registry() string {
	return c.registry
}

// Repository returns the base repository path.
func (c *RemoteCatalog) Repository() string {
	return c.repository
}

// AuthHandlerName returns the base name of the auth handler configured on this
// remote catalog (for example, "github"), or "" when none was configured.
func (c *RemoteCatalog) AuthHandlerName() string {
	if c == nil {
		return ""
	}
	return c.authHandlerUsed
}

// canonicalID returns the stable, machine-independent identity of this remote
// catalog: "registry" or "registry/repository". It mirrors the canonical form
// used by the plugin cache identity (see plugin.IdentityFromCatalog) so that
// locks record a rename-proof, portable origin rather than the config alias.
func (c *RemoteCatalog) canonicalID() string {
	return CanonicalRemoteCatalogID(c.registry, c.repository)
}

// CanonicalRemoteCatalogID returns the stable, machine-independent identity of
// a remote catalog: "registry" or "registry/repository".
func CanonicalRemoteCatalogID(registry, repository string) string {
	canonical := registry
	if repository != "" {
		canonical += "/" + repository
	}
	return canonical
}

// normalizeRemoteResultRef stamps the reference as originating from this
// remote catalog. The Remote field records base catalog provenance, not the
// full artifact repository path, and Built is cleared because the returned
// artifact now represents registry state rather than a local rebuild.
func (c *RemoteCatalog) normalizeRemoteResultRef(ref Reference) Reference {
	normalized := ref
	normalized.Remote = c.canonicalID()
	normalized.Built = false
	return normalized
}

// clientUpdatable is implemented by enumerators that can update the OCI
// auth client they use for registry operations.
type clientUpdatable interface {
	setClient(client *auth.Client)
}

// SetClient overrides the OCI auth client used for registry operations.
// This is useful for injecting credentials in tooling (e.g. push-index).
// When the catalog enumerator also supports client replacement, it is
// updated so that enumeration and repository access use the same credentials.
func (c *RemoteCatalog) SetClient(client *auth.Client) {
	c.client = client

	if updatable, ok := c.enumerator.(clientUpdatable); ok {
		updatable.setClient(client)
	}
}

// IsAuthError reports whether err represents a registry authentication or
// authorization failure: a structured 401/403 ErrorResponse, rejected
// credentials (ErrCredentialsRejected or AuthDegradedError), or a flattened
// "status code 401"/"status code 403" transport error. Bare "401"/"403"
// substrings are intentionally not matched to avoid false positives on port
// numbers such as 127.0.0.1:56403.
func IsAuthError(err error) bool {
	if err == nil {
		return false
	}
	if isOCIAuthError(err) || errors.Is(err, ErrCredentialsRejected) {
		return true
	}
	_, degraded := IsAuthDegraded(err)
	return degraded
}

// isOCIAuthError returns true if the error is a registry
// authentication/authorization failure (401 or 403) from the registry or its
// token endpoint. Flattened errors are matched on "status code 401/403" only:
// a bare "401"/"403" or "denied" also appears in port numbers and artifact
// names (127.0.0.1:56403, providers/denied), which would otherwise degrade a
// healthy catalog to anonymous access.
func isOCIAuthError(err error) bool {
	if err == nil {
		return false
	}
	if isRegistryDenied(err) {
		return true
	}
	s := err.Error()
	return strings.Contains(s, "status code 401") || strings.Contains(s, "status code 403")
}

// isOCIServerError returns true if the error looks like a registry
// internal server error (HTTP 500). The match uses "status code 500" to
// avoid false positives on port numbers like ":5000".
func isOCIServerError(err error) bool {
	if err == nil {
		return false
	}
	s := err.Error()
	return strings.Contains(s, "status code 500") || strings.Contains(s, "INTERNAL_SERVER_ERROR")
}

// networkErrorSubstrings is a best-effort fallback for classifying transport
// failures whose error values do not unwrap cleanly to a structured net.Error
// (e.g. some ORAS/oras-go transport wrappers flatten errors to plain
// strings). Structural checks in isNetworkError are preferred; this list only
// catches what falls through them.
var networkErrorSubstrings = []string{
	"dial tcp",
	"no such host",
	"connection refused",
	"i/o timeout",
	"network is unreachable",
	"tls handshake timeout",
	"connection reset by peer",
}

// isNetworkError returns true if err represents a network/transport-level
// failure (DNS resolution, dial, timeout, connection reset) reaching a
// catalog, as opposed to the catalog being reached and reporting that an
// artifact does not exist. This distinction lets callers surface "catalog
// unreachable" instead of misleadingly reporting "not found".
//
// context.Canceled is intentionally NOT classified as a network error: it
// indicates the caller gave up (e.g. a CLI-level timeout or explicit
// cancellation), not that the catalog itself could not be reached.
// context.DeadlineExceeded, by contrast, commonly originates from a dial or
// request timeout against an unreachable catalog and is treated as such.
func isNetworkError(err error) bool {
	if err == nil || errors.Is(err, context.Canceled) {
		return false
	}

	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) {
		return true
	}
	var opErr *net.OpError
	if errors.As(err, &opErr) {
		return true
	}
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		return true
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return true
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}

	s := strings.ToLower(err.Error())
	for _, substr := range networkErrorSubstrings {
		if strings.Contains(s, substr) {
			return true
		}
	}
	return false
}

// lookupError classifies a failed manifest resolve or tag listing. Only a
// definitive miss is not-found, the one outcome a strict chain may fall
// through on:
//
//   - a 404;
//   - a 401/403 to an anonymous request. GHCR, for one, answers an anonymous
//     token request for a repository that does not exist with 403 DENIED, so
//     for an anonymous caller "no access" and "does not exist" are the same.
//   - a 401/403 to a credentialed request when the registry accepts those
//     credentials (see credentialsAccepted). GHCR answers a logged-in request
//     for a package that does not exist with 403 DENIED too, so the denial is
//     of the repository, not of the credentials.
//
// Transport and proxy/gateway failures (407, 502, 503, 504) are unreachable so
// warm caches can fall back and cold caches report ErrCatalogUnreachable. Any
// other failure (e.g. 500, or a 401/403 to credentials that are rejected or
// could not be checked) is returned wrapped so it halts; retryAnonymously then
// decides whether anonymous access can still serve the request.
//
// client is the client the failed request used, not necessarily the catalog's
// configured client: during an anonymous retry it carries no credentials, so
// classification must not consult the configured client and must not probe the
// registry for credentials it never sent.
func (c *RemoteCatalog) lookupError(ctx context.Context, client *auth.Client, action string, ref Reference, err error) error {
	absent := errors.Is(err, errdef.ErrNotFound) || isRegistryNotFound(err)
	denied := isRegistryDenied(err)
	switch {
	case isTransportOrGatewayUnavailable(err):
		return &UnreachableError{Catalog: c.name, Cause: err}
	case absent:
		return &ArtifactNotFoundError{Reference: ref, Catalog: c.name}
	case denied && (!c.sendsCredentialsWith(ctx, client) || c.credentialsAcceptedWith(ctx, client)):
		return &ArtifactNotFoundError{Reference: ref, Catalog: c.name}
	default:
		return fmt.Errorf("%s %s in catalog %q: %w", action, ref.String(), c.name, err)
	}
}

// manifestResolveError classifies a failed tag/digest resolve; see lookupError.
func (c *RemoteCatalog) manifestResolveError(ctx context.Context, client *auth.Client, ref Reference, err error) error {
	return c.lookupError(ctx, client, "resolving", ref, err)
}

// sendsCredentials reports whether requests from this catalog carry
// credentials for its registry. A catalog with a credential source that yields
// nothing for the registry host (the common case for a public registry) is
// anonymous. A failing credential lookup counts as credentialed so
// classification fails closed.
func (c *RemoteCatalog) sendsCredentials(ctx context.Context) bool {
	return c.sendsCredentialsWith(ctx, c.client)
}

// sendsCredentialsWith reports whether requests made with client carry
// credentials for the catalog's registry.
func (c *RemoteCatalog) sendsCredentialsWith(ctx context.Context, client *auth.Client) bool {
	if client == nil || client.Credential == nil {
		return false
	}
	cred, err := client.Credential(ctx, c.registry)
	return err != nil || cred != auth.EmptyCredential
}

// retryAnonymously runs op and, when the registry rejects the credentials it
// carried, falls back to anonymous access and runs op once more, so a public
// artifact stays reachable with an expired token.
//
// The fallback can only turn a failure into a success. If the anonymous retry
// also fails -- including with a 404, which registries commonly return to
// anonymous callers for a private repository -- the original auth error is
// returned wrapped in ErrCredentialsRejected and never as not-found, so a
// strict source chain halts instead of falling through. A request that sent
// no credentials is not retried: anonymous access is what it already had.
//
// Whether the catalog sends credentials is decided only after an auth
// failure: the credential callback may launch a docker-credential-* helper,
// which the common successful path must not pay for.
//
// The fallback is scoped to this call: the catalog keeps its credentials for
// every other request. The rejection is recorded on ctx (see
// WithCredentialRejections) whatever the retry's outcome, so a caller can
// tell an anonymous result, which may omit private content, from an
// authoritative one.
func retryAnonymously[T any](ctx context.Context, c *RemoteCatalog, op string, ref Reference, fn func(*auth.Client) (T, error)) (T, error) {
	result, err := fn(c.client)
	isReadOnlyAuth := errors.Is(err, secrets.ErrReadOnlyStore)
	if err == nil || (!isOCIAuthError(err) && !isReadOnlyAuth) || errors.Is(err, ErrCredentialsRejected) {
		return result, err
	}
	if !c.sendsCredentials(ctx) {
		return result, err
	}

	c.logger.V(1).Info(op+" rejected by registry, retrying anonymously",
		"kind", ref.Kind, "name", ref.Name, "error", err.Error())
	if !isReadOnlyAuth {
		RecordCredentialRejection(ctx, AuthDegradedError{
			Registry:         c.registry,
			Handler:          c.AuthHandlerUsed(),
			CredentialSource: c.CredentialSource(),
		})
	}

	anon, release := c.anonymousClient()
	defer release()
	result, retryErr := fn(anon)
	if retryErr == nil {
		return result, nil
	}
	var zero T
	// retryErr is reported as text only: wrapping it would let a not-found
	// from the anonymous retry satisfy IsNotFound and fall through a strict chain.
	return zero, fmt.Errorf("%s %s in catalog %q: %w (anonymous retry: %s): %w",
		op, ref.String(), c.name, ErrCredentialsRejected, retryErr.Error(), err)
}

// wrapWithCredentialHint enriches err with a credential diagnostic hint when
// the registry returned a 500 and the catalog was using non-anonymous credentials.
// Some registries (e.g. ACR) return 500 instead of 401 for expired tokens.
func (c *RemoteCatalog) wrapWithCredentialHint(err error) error {
	if err == nil || !isOCIServerError(err) {
		return err
	}
	src := c.CredentialSource()
	if src == "" {
		return err
	}
	return fmt.Errorf("%w (hint: registry returned 500 while using %q credentials -- the token may be expired; try re-authenticating)", err, src)
}

// anonymousClient returns a plain auth.Client with no credentials, plus a
// release func the caller must run once the attempt is done. Used to retry OCI
// operations when the stored credentials are rejected (e.g. expired token) but
// the resource may be publicly accessible.
//
// In insecure mode the client owns a private transport, and release closes its
// idle connections so repeated fallbacks in a long-lived process do not
// accumulate keep-alive sockets. Otherwise the client uses the process-wide
// retry.DefaultClient, whose connections are shared and must not be closed,
// and release does nothing.
func (c *RemoteCatalog) anonymousClient() (*auth.Client, func()) {
	client := &auth.Client{
		Client: retry.DefaultClient,
		Cache:  auth.NewCache(),
	}
	if !c.insecure {
		return client, func() {}
	}
	transport := &http.Transport{
		TLSClientConfig: &tls.Config{
			InsecureSkipVerify: true, //nolint:gosec // Opt-in via --insecure flag for local dev/testing only
		},
	}
	client.Client = &http.Client{Transport: transport}
	return client, transport.CloseIdleConnections
}

// SetCredentialSourceForTest stores a credential source string.
// This is intended for use by CLI-layer tests that need to exercise
// the credential-source display path.
func (c *RemoteCatalog) SetCredentialSourceForTest(source string) {
	c.credentialSource.Store(source)
}

// AuthHandlerUsed returns the name of the auth handler configured for this
// catalog (e.g. "github", "gcp", "entra"). Returns empty if no handler.
func (c *RemoteCatalog) AuthHandlerUsed() string {
	return c.authHandlerUsed
}

// CredentialSource returns a human-readable description of the credential
// source that was last resolved for registry authentication (e.g.
// "docker credential helper (desktop)", "github auth handler token",
// "native credential store"). Empty when no credentials were resolved.
func (c *RemoteCatalog) CredentialSource() string {
	if v, ok := c.credentialSource.Load().(string); ok {
		return v
	}
	return ""
}

// getRepository creates a remote.Repository for an artifact that uses the
// catalog's configured client.
func (c *RemoteCatalog) getRepository(ref Reference) (*remote.Repository, error) {
	return c.repositoryWithClient(ref, c.client)
}

// repositoryWithClient creates a remote.Repository for an artifact that uses
// client. retryAnonymously passes a per-attempt client here so an anonymous
// retry is scoped to one call and never replaces the catalog's client.
func (c *RemoteCatalog) repositoryWithClient(ref Reference, client *auth.Client) (*remote.Repository, error) {
	// Build full repository path: registry/repository/name
	repoPath := c.buildRepositoryPath(ref)

	repo, err := remote.NewRepository(repoPath)
	if err != nil {
		return nil, fmt.Errorf("failed to create repository: %w", err)
	}

	repo.Client = client

	return repo, nil
}

// RepositoryPath returns the full OCI repository path for an artifact reference.
// This is useful for displaying the resolved path in CLI output.
func (c *RemoteCatalog) RepositoryPath(ref Reference) string {
	return c.buildRepositoryPath(ref)
}

// buildRepositoryPath builds the full OCI repository path for an artifact.
// The path includes the pluralized kind segment for namespace isolation:
//
//	registry/repository/solutions/name
//	registry/repository/providers/name
//	registry/repository/auth-handlers/name
//
// When kind is empty, the kind segment is omitted (used for kindless lookups).
func (c *RemoteCatalog) buildRepositoryPath(ref Reference) string {
	parts := []string{c.registry}
	if c.repository != "" {
		parts = append(parts, c.repository)
	}
	if ref.Kind != "" {
		parts = append(parts, ref.Kind.Plural())
	}
	parts = append(parts, ref.Name)

	return strings.Join(parts, "/")
}

// Store saves an artifact to the remote catalog.
// For solutions with bundled files, bundleData contains the tar archive.
// If bundleData is nil, only the primary content layer is stored.
func (c *RemoteCatalog) Store(ctx context.Context, ref Reference, content, bundleData []byte, annotations map[string]string, force bool, extraLayers ...Layer) (ArtifactInfo, error) {
	repo, err := c.getRepository(ref)
	if err != nil {
		return ArtifactInfo{}, err
	}

	// Check if artifact already exists (unless force is set)
	if !force {
		exists, err := c.Exists(ctx, ref)
		if err != nil {
			return ArtifactInfo{}, fmt.Errorf("failed to check existence: %w", err)
		}
		if exists {
			return ArtifactInfo{}, &ArtifactExistsError{Reference: ref, Catalog: c.name}
		}
	}

	// Create the OCI artifact
	now := time.Now().UTC()

	// Merge annotations with required fields
	if annotations == nil {
		annotations = make(map[string]string)
	}
	annotations[AnnotationArtifactType] = ref.Kind.String()
	annotations[AnnotationArtifactName] = ref.Name
	if ref.Version != nil {
		annotations[AnnotationVersion] = ref.Version.String()
	}
	annotations[AnnotationCreated] = now.Format(time.RFC3339)

	// Create content layer
	contentDesc := ocispec.Descriptor{
		MediaType: MediaTypeForKind(ref.Kind),
		Digest:    digest.FromBytes(content),
		Size:      int64(len(content)),
	}

	if err := repo.Push(ctx, contentDesc, bytes.NewReader(content)); err != nil {
		return ArtifactInfo{}, fmt.Errorf("failed to push content blob: %w", err)
	}

	// Create config blob with metadata
	configData, err := json.Marshal(map[string]any{
		"kind":        ref.Kind.String(),
		"name":        ref.Name,
		"version":     ref.Version.String(),
		"createdAt":   now.Format(time.RFC3339),
		"annotations": annotations,
	})
	if err != nil {
		return ArtifactInfo{}, fmt.Errorf("failed to marshal config: %w", err)
	}

	configDesc := ocispec.Descriptor{
		MediaType: ConfigMediaTypeForKind(ref.Kind),
		Digest:    digest.FromBytes(configData),
		Size:      int64(len(configData)),
	}

	if err := repo.Push(ctx, configDesc, bytes.NewReader(configData)); err != nil {
		return ArtifactInfo{}, fmt.Errorf("failed to push config blob: %w", err)
	}

	// Create manifest layers
	layers := []ocispec.Descriptor{contentDesc}

	// Add bundle layer if present
	if len(bundleData) > 0 {
		bundleDesc := ocispec.Descriptor{
			MediaType: MediaTypeSolutionBundle,
			Digest:    digest.FromBytes(bundleData),
			Size:      int64(len(bundleData)),
		}

		if err := repo.Push(ctx, bundleDesc, bytes.NewReader(bundleData)); err != nil {
			return ArtifactInfo{}, fmt.Errorf("failed to push bundle blob: %w", err)
		}

		layers = append(layers, bundleDesc)
	}

	// Append optional extra layers (e.g. solution lock) last; empty skipped.
	for _, l := range extraLayers {
		if len(l.Data) == 0 {
			continue
		}
		extraDesc := ocispec.Descriptor{
			MediaType: l.MediaType,
			Digest:    digest.FromBytes(l.Data),
			Size:      int64(len(l.Data)),
		}
		if err := repo.Push(ctx, extraDesc, bytes.NewReader(l.Data)); err != nil {
			return ArtifactInfo{}, fmt.Errorf("failed to push %s layer: %w", l.MediaType, err)
		}
		layers = append(layers, extraDesc)
	}

	// Pack and push the OCI manifest
	manifestDesc, err := oras.PackManifest(ctx, repo, oras.PackManifestVersion1_1, MediaTypeForKind(ref.Kind), oras.PackManifestOptions{
		Layers:              layers,
		ManifestAnnotations: annotations,
		ConfigDescriptor:    &configDesc,
	})
	if err != nil {
		return ArtifactInfo{}, fmt.Errorf("failed to pack manifest: %w", err)
	}

	// Tag the manifest with version
	tag := c.tagForRef(ref)
	if err := repo.Tag(ctx, manifestDesc, tag); err != nil {
		return ArtifactInfo{}, fmt.Errorf("failed to tag manifest: %w", err)
	}

	c.logger.V(1).Info("stored artifact",
		"name", ref.Name,
		"version", ref.Version.String(),
		"digest", manifestDesc.Digest.String())

	return ArtifactInfo{
		Reference:   ref,
		Digest:      manifestDesc.Digest.String(),
		ImageRef:    c.buildRepositoryPath(ref) + "@" + manifestDesc.Digest.String(),
		CreatedAt:   now,
		Size:        int64(len(content)),
		Annotations: annotations,
		Catalog:     c.name,
		Canonical:   c.canonicalID(),
	}, nil
}

// Fetch retrieves an artifact from the remote catalog.
func (c *RemoteCatalog) Fetch(ctx context.Context, ref Reference) ([]byte, ArtifactInfo, error) {
	type fetched struct {
		data []byte
		info ArtifactInfo
	}
	r, err := retryAnonymously(ctx, c, "fetch", ref, func(client *auth.Client) (fetched, error) {
		data, info, err := c.fetchInternal(ctx, ref, client)
		return fetched{data: data, info: info}, err
	})
	return r.data, r.info, c.wrapWithCredentialHint(err)
}

func (c *RemoteCatalog) fetchInternal(ctx context.Context, ref Reference, client *auth.Client) ([]byte, ArtifactInfo, error) {
	// When no version is specified, resolve to the latest version first.
	if !ref.HasVersion() && !ref.HasDigest() {
		resolved, err := c.resolveWithKindInternal(ctx, ref, client)
		if err != nil {
			return nil, ArtifactInfo{}, err
		}
		ref = resolved.Reference
	}

	repo, err := c.repositoryWithClient(ref, client)
	if err != nil {
		return nil, ArtifactInfo{}, err
	}

	// Resolve to get the manifest descriptor
	tag := c.tagForRef(ref)
	manifestDesc, err := repo.Resolve(ctx, tag)
	if err != nil {
		return nil, ArtifactInfo{}, c.manifestResolveError(ctx, client, ref, err)
	}

	// Fetch manifest with digest verification
	manifestData, err := content.FetchAll(ctx, repo, manifestDesc)
	if err != nil {
		return nil, ArtifactInfo{}, fmt.Errorf("failed to fetch manifest: %w", err)
	}

	var manifest ocispec.Manifest
	if err := json.Unmarshal(manifestData, &manifest); err != nil {
		return nil, ArtifactInfo{}, fmt.Errorf("failed to unmarshal manifest: %w", err)
	}

	if len(manifest.Layers) == 0 {
		return nil, ArtifactInfo{}, fmt.Errorf("manifest has no content layers")
	}

	// Fetch content layer with digest verification
	contentData, err := fetchLayerContent(ctx, repo, manifest.Layers[0])
	if err != nil {
		return nil, ArtifactInfo{}, fmt.Errorf("failed to fetch content: %w", err)
	}

	// Parse annotations for metadata
	createdAt := time.Now()
	if created, ok := manifest.Annotations[AnnotationCreated]; ok {
		if t, err := time.Parse(time.RFC3339, created); err == nil {
			createdAt = t
		}
	}

	info := ArtifactInfo{
		Reference:   c.normalizeRemoteResultRef(ref),
		Digest:      manifestDesc.Digest.String(),
		ImageRef:    c.buildRepositoryPath(ref) + "@" + manifestDesc.Digest.String(),
		CreatedAt:   createdAt,
		Size:        int64(len(contentData)),
		Annotations: manifest.Annotations,
		Catalog:     c.name,
		Canonical:   c.canonicalID(),
	}

	return contentData, info, nil
}

// FetchWithBundle retrieves an artifact's primary content and bundle layer.
// If the artifact has no bundle layer, bundleData is nil.
func (c *RemoteCatalog) FetchWithBundle(ctx context.Context, ref Reference) ([]byte, []byte, ArtifactInfo, error) {
	type fetched struct {
		data, bundle []byte
		info         ArtifactInfo
	}
	r, err := retryAnonymously(ctx, c, "fetch", ref, func(client *auth.Client) (fetched, error) {
		data, bundle, info, err := c.fetchWithBundleInternal(ctx, ref, client)
		return fetched{data: data, bundle: bundle, info: info}, err
	})
	return r.data, r.bundle, r.info, c.wrapWithCredentialHint(err)
}

func (c *RemoteCatalog) fetchWithBundleInternal(ctx context.Context, ref Reference, client *auth.Client) ([]byte, []byte, ArtifactInfo, error) {
	// When no version is specified, resolve to the latest version first.
	if !ref.HasVersion() && !ref.HasDigest() {
		resolved, err := c.resolveWithKindInternal(ctx, ref, client)
		if err != nil {
			return nil, nil, ArtifactInfo{}, err
		}
		ref = resolved.Reference
	}

	repo, err := c.repositoryWithClient(ref, client)
	if err != nil {
		return nil, nil, ArtifactInfo{}, err
	}

	// Resolve to get the manifest descriptor
	tag := c.tagForRef(ref)
	manifestDesc, err := repo.Resolve(ctx, tag)
	if err != nil {
		return nil, nil, ArtifactInfo{}, c.manifestResolveError(ctx, client, ref, err)
	}

	// Fetch manifest with digest verification
	manifestData, err := content.FetchAll(ctx, repo, manifestDesc)
	if err != nil {
		return nil, nil, ArtifactInfo{}, fmt.Errorf("failed to fetch manifest: %w", err)
	}

	var manifest ocispec.Manifest
	if err := json.Unmarshal(manifestData, &manifest); err != nil {
		return nil, nil, ArtifactInfo{}, fmt.Errorf("failed to unmarshal manifest: %w", err)
	}

	if len(manifest.Layers) == 0 {
		return nil, nil, ArtifactInfo{}, fmt.Errorf("manifest has no content layers")
	}

	// Fetch content layer with digest verification
	contentData, err := fetchLayerContent(ctx, repo, manifest.Layers[0])
	if err != nil {
		return nil, nil, ArtifactInfo{}, fmt.Errorf("failed to fetch content: %w", err)
	}

	// Fetch bundle layer if present
	var bundleData []byte
	if len(manifest.Layers) > 1 {
		switch manifest.Layers[1].MediaType {
		case MediaTypeSolutionBundle:
			// Version 1: single tar layer
			bundleData, err = fetchLayerContent(ctx, repo, manifest.Layers[1])
			if err != nil {
				return nil, nil, ArtifactInfo{}, fmt.Errorf("failed to fetch bundle: %w", err)
			}
		case MediaTypeSolutionBundleManifest:
			// Version 2: deduplicated — reassemble into a v1-compatible tar
			fetchBlob := func(desc ocispec.Descriptor) ([]byte, error) {
				return fetchLayerContent(ctx, repo, desc)
			}
			bundleData, err = reassembleDedupBundle(manifest, fetchBlob)
			if err != nil {
				return nil, nil, ArtifactInfo{}, fmt.Errorf("failed to reassemble dedup bundle: %w", err)
			}
		}
	}

	// Parse annotations for metadata
	createdAt := time.Now()
	if created, ok := manifest.Annotations[AnnotationCreated]; ok {
		if t, err := time.Parse(time.RFC3339, created); err == nil {
			createdAt = t
		}
	}

	info := ArtifactInfo{
		Reference:   c.normalizeRemoteResultRef(ref),
		Digest:      manifestDesc.Digest.String(),
		CreatedAt:   createdAt,
		Size:        int64(len(contentData)),
		Annotations: manifest.Annotations,
		Catalog:     c.name,
		Canonical:   c.canonicalID(),
	}

	return contentData, bundleData, info, nil
}

// FetchWithLayer retrieves an artifact's primary content together with one or
// more auxiliary layers (each located by media type) in one manifest round-trip.
// The returned map is keyed by the requested media type; absent layers are
// omitted from the map (not an error).
func (c *RemoteCatalog) FetchWithLayer(ctx context.Context, ref Reference, mediaTypes ...string) ([]byte, map[string][]byte, ArtifactInfo, error) {
	type fetched struct {
		data   []byte
		layers map[string][]byte
		info   ArtifactInfo
	}
	r, err := retryAnonymously(ctx, c, "fetch", ref, func(client *auth.Client) (fetched, error) {
		data, layers, info, err := c.fetchWithLayersInternal(ctx, ref, client, mediaTypes...)
		return fetched{data: data, layers: layers, info: info}, err
	})
	return r.data, r.layers, r.info, c.wrapWithCredentialHint(err)
}

func (c *RemoteCatalog) fetchWithLayersInternal(ctx context.Context, ref Reference, client *auth.Client, mediaTypes ...string) ([]byte, map[string][]byte, ArtifactInfo, error) {
	for _, mt := range mediaTypes {
		if !isAuxLayerMediaType(mt) {
			return nil, nil, ArtifactInfo{}, fmt.Errorf("FetchWithLayer: %q is not a fetchable auxiliary layer", mt)
		}
	}

	// When no version is specified, resolve to the latest version first.
	if !ref.HasVersion() && !ref.HasDigest() {
		resolved, err := c.resolveWithKindInternal(ctx, ref, client)
		if err != nil {
			return nil, nil, ArtifactInfo{}, err
		}
		ref = resolved.Reference
	}

	repo, err := c.repositoryWithClient(ref, client)
	if err != nil {
		return nil, nil, ArtifactInfo{}, err
	}

	// Resolve to get the manifest descriptor
	tag := c.tagForRef(ref)
	manifestDesc, err := repo.Resolve(ctx, tag)
	if err != nil {
		return nil, nil, ArtifactInfo{}, c.manifestResolveError(ctx, client, ref, err)
	}

	// Fetch manifest with digest verification (single round-trip for all layers)
	manifestData, err := content.FetchAll(ctx, repo, manifestDesc)
	if err != nil {
		return nil, nil, ArtifactInfo{}, fmt.Errorf("failed to fetch manifest: %w", err)
	}

	var manifest ocispec.Manifest
	if err := json.Unmarshal(manifestData, &manifest); err != nil {
		return nil, nil, ArtifactInfo{}, fmt.Errorf("failed to unmarshal manifest: %w", err)
	}

	if len(manifest.Layers) == 0 {
		return nil, nil, ArtifactInfo{}, fmt.Errorf("manifest has no content layers")
	}

	// Fetch content layer with digest verification
	contentData, err := fetchLayerContent(ctx, repo, manifest.Layers[0])
	if err != nil {
		return nil, nil, ArtifactInfo{}, fmt.Errorf("failed to fetch content: %w", err)
	}

	// Fetch each requested auxiliary layer (located by media type, never index).
	layers := make(map[string][]byte, len(mediaTypes))
	for _, mt := range mediaTypes {
		var layerData []byte
		switch mt {
		case MediaTypeSolutionBundle:
			// Probe v1 (plain tar) first, then v2 deduplicated.
			if desc, ok := findLayerByMediaType(manifest, MediaTypeSolutionBundle); ok {
				layerData, err = fetchLayerContent(ctx, repo, desc)
			} else if _, ok := findLayerByMediaType(manifest, MediaTypeSolutionBundleManifest); ok {
				fetchBlob := func(d ocispec.Descriptor) ([]byte, error) {
					return fetchLayerContent(ctx, repo, d)
				}
				layerData, err = reassembleDedupBundle(manifest, fetchBlob)
			}
		default:
			if desc, ok := findLayerByMediaType(manifest, mt); ok {
				layerData, err = fetchLayerContent(ctx, repo, desc)
			}
		}
		if err != nil {
			return nil, nil, ArtifactInfo{}, fmt.Errorf("failed to fetch %s layer: %w", mt, err)
		}
		if len(layerData) > 0 {
			layers[mt] = layerData
		}
	}

	// Parse annotations for metadata
	createdAt := time.Now()
	if created, ok := manifest.Annotations[AnnotationCreated]; ok {
		if t, err := time.Parse(time.RFC3339, created); err == nil {
			createdAt = t
		}
	}

	info := ArtifactInfo{
		Reference:   c.normalizeRemoteResultRef(ref),
		Digest:      manifestDesc.Digest.String(),
		ImageRef:    c.buildRepositoryPath(ref) + "@" + manifestDesc.Digest.String(),
		CreatedAt:   createdAt,
		Size:        int64(len(contentData)),
		Annotations: manifest.Annotations,
		Catalog:     c.name,
		Canonical:   c.canonicalID(),
	}

	return contentData, layers, info, nil
}

// Resolve finds the best matching version for a reference.
func (c *RemoteCatalog) Resolve(ctx context.Context, ref Reference) (ArtifactInfo, error) {
	// When kind is empty, try resolving across all kind paths (solutions/,
	// providers/, auth-handlers/). This handles the common case where a user
	// does `catalog pull my-solution@1.0.0` without specifying --kind.
	if ref.Kind == "" {
		info, err := c.resolveAcrossKinds(ctx, ref)
		if err == nil {
			return info, nil
		}
		// Auth/network errors should not fall through to kindless resolution —
		// the registry is reachable but failing, so retrying without a kind
		// prefix will likely hit the same error.
		if !IsNotFound(err) {
			return ArtifactInfo{}, err
		}
		// Fall through to kindless resolution as a last resort (for registries
		// that don't use kind path prefixes).
	}

	return c.resolveWithKind(ctx, ref)
}

// resolveAcrossKinds tries to resolve a reference by probing each known kind
// path prefix. Returns the first successful match.
func (c *RemoteCatalog) resolveAcrossKinds(ctx context.Context, ref Reference) (ArtifactInfo, error) {
	kinds := []ArtifactKind{ArtifactKindSolution, ArtifactKindProvider, ArtifactKindAuthHandler}
	var firstErr error
	for _, k := range kinds {
		candidate := ref
		candidate.Kind = k
		info, err := c.resolveWithKind(ctx, candidate)
		if err == nil {
			c.logger.V(1).Info("resolved artifact kind by probing remote",
				"name", ref.Name, "kind", k, "version", info.Reference.Version)
			return info, nil
		}
		if !IsNotFound(err) {
			c.logger.V(1).Info("remote catalog kind probe error",
				"catalog", c.name, "kind", k, "error", err)
			if firstErr == nil {
				if _, ok := IsCatalogUnreachable(err); ok {
					firstErr = err
				} else {
					firstErr = fmt.Errorf("remote catalog %q kind %q: %w", c.name, k, err)
				}
			}
		}
	}
	if firstErr != nil {
		return ArtifactInfo{}, firstErr
	}
	return ArtifactInfo{}, &ArtifactNotFoundError{Reference: ref, Catalog: c.name}
}

// resolveWithKind resolves a reference that has a known kind (or is intentionally kindless).
func (c *RemoteCatalog) resolveWithKind(ctx context.Context, ref Reference) (ArtifactInfo, error) {
	return retryAnonymously(ctx, c, "resolve", ref, func(client *auth.Client) (ArtifactInfo, error) {
		return c.resolveWithKindInternal(ctx, ref, client)
	})
}

// resolveWithKindInternal is resolveWithKind using client for every registry
// request and without an anonymous retry, so callers already inside a
// retryAnonymously attempt keep one identity for the whole attempt.
func (c *RemoteCatalog) resolveWithKindInternal(ctx context.Context, ref Reference, client *auth.Client) (ArtifactInfo, error) {
	// If version is specified, resolve directly
	if ref.HasVersion() || ref.HasDigest() {
		repo, err := c.repositoryWithClient(ref, client)
		if err != nil {
			return ArtifactInfo{}, err
		}
		desc, err := repo.Resolve(ctx, c.tagForRef(ref))
		if err != nil {
			return ArtifactInfo{}, c.manifestResolveError(ctx, client, ref, err)
		}

		return ArtifactInfo{
			Reference:      c.normalizeRemoteResultRef(ref),
			Digest:         desc.Digest.String(),
			ManifestDigest: desc.Digest.String(),
			ImageRef:       c.buildRepositoryPath(ref) + "@" + desc.Digest.String(),
			Size:           desc.Size,
			Catalog:        c.name,
			Canonical:      c.canonicalID(),
		}, nil
	}

	// No version specified - find the latest
	versions, err := c.listVersionsInternal(ctx, ref, client)
	if err != nil {
		// listVersions already classifies network vs. list-tags failures;
		// propagate as-is rather than re-wrapping as not-found.
		return ArtifactInfo{}, err
	}

	if len(versions) == 0 {
		return ArtifactInfo{}, &ArtifactNotFoundError{Reference: ref, Catalog: c.name}
	}

	// Filter out pre-release versions unless explicitly included
	if !IncludePreReleaseFromContext(ctx) {
		stable := make([]*semver.Version, 0, len(versions))
		for _, v := range versions {
			if IsPreRelease(v) {
				c.logger.V(1).Info("skipping pre-release version",
					"name", ref.Name,
					"version", v.String())
				continue
			}
			stable = append(stable, v)
		}
		if len(stable) > 0 {
			versions = stable
		} else {
			c.logger.V(1).Info("no stable versions found, falling back to pre-release",
				"name", ref.Name)
		}
	}

	// Sort versions descending
	sort.Slice(versions, func(i, j int) bool {
		return versions[i].GreaterThan(versions[j])
	})

	// Return highest version
	ref.Version = versions[0]
	c.logger.V(1).Info("resolved latest version",
		"name", ref.Name,
		"version", ref.Version.String(),
		"catalog", c.name)
	return c.resolveWithKindInternal(ctx, ref, client)
}

// listVersions lists all versions of an artifact.
func (c *RemoteCatalog) listVersions(ctx context.Context, ref Reference) ([]*semver.Version, error) {
	return retryAnonymously(ctx, c, "tag fetch", ref, func(client *auth.Client) ([]*semver.Version, error) {
		return c.listVersionsInternal(ctx, ref, client)
	})
}

// listVersionsInternal is listVersions using client and without an anonymous retry.
func (c *RemoteCatalog) listVersionsInternal(ctx context.Context, ref Reference, client *auth.Client) ([]*semver.Version, error) {
	repo, err := c.repositoryWithClient(ref, client)
	if err != nil {
		return nil, err
	}
	versions, err := c.fetchTags(ctx, repo)
	if err != nil {
		return nil, c.lookupError(ctx, client, "listing tags of", ref, err)
	}
	return versions, nil
}

// fetchTags enumerates semver tags from a repository.
func (c *RemoteCatalog) fetchTags(ctx context.Context, repo *remote.Repository) ([]*semver.Version, error) {
	var versions []*semver.Version

	err := repo.Tags(ctx, "", func(tags []string) error {
		for _, tag := range tags {
			if v, err := semver.NewVersion(tag); err == nil {
				versions = append(versions, v)
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}

	return versions, nil
}

// ResolveLatestVersions enriches a slice of discovered artifacts with their
// latest semver version by fetching tags from the registry. Uses bounded
// concurrency to avoid overwhelming the registry. Artifacts whose tags
// cannot be fetched are left with an empty LatestVersion.
func (c *RemoteCatalog) ResolveLatestVersions(ctx context.Context, artifacts []DiscoveredArtifact) {
	sem := make(chan struct{}, settings.DefaultRegistryConcurrency)
	var wg sync.WaitGroup

	for i := range artifacts {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()

			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				return
			}

			ref := Reference{Kind: artifacts[idx].Kind, Name: artifacts[idx].Name}
			versions, err := c.listVersions(ctx, ref)
			if err != nil {
				c.logger.V(1).Info("failed to resolve latest version",
					"kind", artifacts[idx].Kind, "name", artifacts[idx].Name, "error", err.Error())
				return
			}

			if latest := latestVersion(versions); latest != nil {
				artifacts[idx].LatestVersion = latest.String()
			}
		}(i)
	}
	wg.Wait()
}

// latestVersion returns the highest semver version from the slice, or nil.
func latestVersion(versions []*semver.Version) *semver.Version {
	if len(versions) == 0 {
		return nil
	}
	best := versions[0]
	for _, v := range versions[1:] {
		if v.GreaterThan(best) {
			best = v
		}
	}
	return best
}

// List returns all artifacts matching the criteria.
func (c *RemoteCatalog) List(ctx context.Context, kind ArtifactKind, name string) ([]ArtifactInfo, error) {
	// If name is specified, list versions of that artifact
	if name != "" {
		// When kind is not specified, search across all kind paths
		if kind == "" {
			return c.listAcrossKinds(ctx, name)
		}

		ref := Reference{Kind: kind, Name: name}
		versions, err := c.listVersions(ctx, ref)
		if err != nil {
			return nil, err
		}

		var infos []ArtifactInfo
		for _, v := range versions {
			infos = append(infos, ArtifactInfo{
				Reference: c.normalizeRemoteResultRef(Reference{Kind: kind, Name: name, Version: v}),
				Catalog:   c.name,
				Canonical: c.canonicalID(),
			})
		}
		return infos, nil
	}

	// Enumerate all artifacts in the registry using the _catalog endpoint.
	return c.listAllArtifacts(ctx, kind)
}

// listAcrossKinds searches for an artifact name across all kind paths
// (solutions/, providers/, auth-handlers/) and returns combined results.
func (c *RemoteCatalog) listAcrossKinds(ctx context.Context, name string) ([]ArtifactInfo, error) {
	kinds := []ArtifactKind{ArtifactKindSolution, ArtifactKindProvider, ArtifactKindAuthHandler}
	var allInfos []ArtifactInfo
	var firstErr error

	for _, k := range kinds {
		ref := Reference{Kind: k, Name: name}
		versions, err := c.listVersions(ctx, ref)
		if err != nil {
			if !IsNotFound(err) && firstErr == nil {
				firstErr = err
			}
			c.logger.V(1).Info("no artifacts found under kind", "kind", k, "name", name)
			continue
		}
		for _, v := range versions {
			allInfos = append(allInfos, ArtifactInfo{
				Reference: c.normalizeRemoteResultRef(Reference{Kind: k, Name: name, Version: v}),
				Catalog:   c.name,
				Canonical: c.canonicalID(),
			})
		}
	}

	if len(allInfos) == 0 && firstErr != nil {
		return nil, firstErr
	}
	return allInfos, nil
}

// DiscoveredArtifact represents an artifact discovered via registry enumeration.
// Exported for use by embedders that call ListRepositories directly.
type DiscoveredArtifact struct {
	Kind          ArtifactKind `json:"kind"           yaml:"kind"           doc:"Artifact kind" example:"solution" enum:"solution,provider,auth-handler"`
	Name          string       `json:"name"           yaml:"name"           doc:"Artifact name" example:"starter-kit" maxLength:"255"`
	LatestVersion string       `json:"latestVersion"  yaml:"latestVersion"  doc:"Latest semver version" example:"1.2.0"`

	// Enriched metadata fields, populated from solution YAML when available.
	// Empty for old indexes or non-solution artifacts.
	Description string   `json:"description,omitempty" yaml:"description,omitempty" doc:"Solution description" maxLength:"5000"`
	DisplayName string   `json:"displayName,omitempty" yaml:"displayName,omitempty" doc:"Human-friendly display name" maxLength:"80"`
	Category    string   `json:"category,omitempty"    yaml:"category,omitempty"    doc:"Solution category" example:"deployment" maxLength:"30"`
	Tags        []string `json:"tags,omitempty"        yaml:"tags,omitempty"        doc:"Searchable keywords" maxItems:"100"`

	// Extended metadata for MCP and rich discovery. Populated during index push
	// from the solution YAML's metadata and resolver sections.
	Maintainers []string         `json:"maintainers,omitempty" yaml:"maintainers,omitempty" doc:"Maintainer names" maxItems:"10"`
	Links       []DiscoveredLink `json:"links,omitempty"       yaml:"links,omitempty"       doc:"Related links" maxItems:"10"`
	Providers   []string         `json:"providers,omitempty"   yaml:"providers,omitempty"   doc:"Providers used by the solution" maxItems:"50"`
	Parameters  []string         `json:"parameters,omitempty"  yaml:"parameters,omitempty"  doc:"Parameter resolver names (user inputs)" maxItems:"50"`

	Source      string            `json:"source,omitempty"      yaml:"source,omitempty"      doc:"Source repository URL" maxLength:"500"`
	Annotations map[string]string `json:"annotations,omitempty" yaml:"annotations,omitempty" doc:"Free-form key-value annotations"`
}

// ToAnnotations converts enriched metadata fields into an OCI annotation map.
// Only non-empty fields are included.
func (d DiscoveredArtifact) ToAnnotations() map[string]string {
	return NewAnnotationBuilder().
		SetMap(d.Annotations).
		Set(AnnotationSource, d.Source).
		Set(AnnotationDisplayName, d.DisplayName).
		Set(AnnotationDescription, d.Description).
		Set(AnnotationCategory, d.Category).
		SetTags(d.Tags).
		Build()
}

// DiscoveredLink is a named URL reference (documentation, homepage, etc.).
type DiscoveredLink struct {
	Name string `json:"name" yaml:"name" doc:"Link label" example:"Documentation" maxLength:"30"`
	URL  string `json:"url"  yaml:"url"  doc:"Link URL" example:"https://example.com/docs" maxLength:"500"`
}

// listAllArtifacts enumerates repositories under this catalog's prefix,
// parses artifact kind+name from the repository paths, and fetches version
// info for each discovered artifact using bounded concurrency.
//
// Filters applied before the expensive tag-fetch step:
//   - kind: only artifacts of the specified kind
//   - search pattern: only artifacts whose name contains the query (from context)
func (c *RemoteCatalog) listAllArtifacts(ctx context.Context, kind ArtifactKind) ([]ArtifactInfo, error) {
	discovered, err := c.ListRepositories(ctx)
	if err != nil {
		return nil, err
	}

	// Pre-filter before the expensive tag-fetch step.
	searchPattern := SearchPatternFromContext(ctx)
	var filtered []DiscoveredArtifact
	for _, d := range discovered {
		if kind != "" && d.Kind != kind {
			continue
		}
		if !matchesSearchPattern(searchPattern, d.Name) {
			c.logger.V(1).Info("skipping artifact (search filter)",
				"name", d.Name, "pattern", searchPattern)
			continue
		}
		filtered = append(filtered, d)
	}

	if len(filtered) == 0 {
		return nil, nil
	}

	// Fetch tags concurrently with bounded parallelism.
	type result struct {
		artifact DiscoveredArtifact
		versions []*semver.Version
	}

	results := make([]result, len(filtered))
	sem := make(chan struct{}, settings.DefaultRegistryConcurrency)
	var wg sync.WaitGroup
	var failCount atomic.Int32

	for i, d := range filtered {
		wg.Add(1)
		go func(idx int, art DiscoveredArtifact) {
			defer wg.Done()

			// Acquire semaphore slot (or bail on context cancellation).
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				return
			}

			ref := Reference{Kind: art.Kind, Name: art.Name}
			versions, err := c.listVersions(ctx, ref)
			if err != nil {
				failCount.Add(1)
				c.logger.V(1).Info("failed to list versions for discovered artifact",
					"kind", art.Kind, "name", art.Name, "error", err.Error())
				return
			}
			results[idx] = result{artifact: art, versions: versions}
		}(i, d)
	}
	wg.Wait()

	if n := failCount.Load(); n > 0 {
		c.logger.Info("some artifacts could not be listed (version fetch failed)",
			"failed", n, "total", len(filtered))
	}

	// Collect results (order preserved by index).
	var allInfos []ArtifactInfo
	for _, r := range results {
		annotations := r.artifact.ToAnnotations()
		for _, v := range r.versions {
			allInfos = append(allInfos, ArtifactInfo{
				Reference:   c.normalizeRemoteResultRef(Reference{Kind: r.artifact.Kind, Name: r.artifact.Name, Version: v}),
				Catalog:     c.name,
				Canonical:   c.canonicalID(),
				Annotations: annotations,
			})
		}
	}

	// When all version fetches failed (e.g. 403 on private GHCR packages),
	// use the LatestVersion already carried by DiscoveredArtifact (populated
	// by the index fallback in ListRepositories).
	if len(allInfos) == 0 && len(filtered) > 0 && c.discoveryStrategy != config.DiscoveryStrategyAPI {
		c.logger.V(1).Info("all version fetches failed, using discovered artifact metadata")
		for _, d := range filtered {
			if d.LatestVersion == "" {
				continue
			}
			v, err := semver.NewVersion(d.LatestVersion)
			if err != nil {
				c.logger.V(1).Info("skipping artifact with invalid version",
					"name", d.Name, "version", d.LatestVersion, "error", err.Error())
				continue
			}
			allInfos = append(allInfos, ArtifactInfo{
				Reference:   c.normalizeRemoteResultRef(Reference{Kind: d.Kind, Name: d.Name, Version: v}),
				Catalog:     c.name,
				Canonical:   c.canonicalID(),
				Annotations: d.ToAnnotations(),
			})
		}
	}

	return allInfos, nil
}

// ListRepositories enumerates all artifact repositories in this catalog using
// a registry-specific enumerator. The enumerator is selected automatically
// based on the auth handler name and registry hostname.
//
// Returns ErrEnumerationNotSupported if the registry cannot be enumerated.
func (c *RemoteCatalog) ListRepositories(ctx context.Context) ([]DiscoveredArtifact, error) {
	callerDone := ctx.Err() != nil
	// Apply a timeout to the entire enumeration flow so slow or
	// non-responsive endpoints do not block indefinitely.
	ctx, cancel := context.WithTimeout(ctx, settings.DefaultHTTPTimeout)
	defer cancel()

	// Index-only strategy: skip API enumeration entirely.
	if c.discoveryStrategy == config.DiscoveryStrategyIndex {
		c.logger.V(1).Info("using index-only discovery strategy")
		indexed, err := c.FetchIndex(ctx)
		if err != nil {
			return nil, fmt.Errorf("fetching catalog index for %s: %w", c.name, err)
		}
		return indexed, nil
	}

	repos, err := c.enumerator.enumerate(ctx)
	if err != nil {
		// If enumeration is not supported (e.g. GHCR without org auth),
		// fall back to the well-known catalog-index artifact (unless api-only).
		if IsEnumerationNotSupported(err) && c.discoveryStrategy != config.DiscoveryStrategyAPI {
			c.logger.V(1).Info("enumeration not supported, trying catalog index fallback")
			indexed, indexErr := c.FetchIndex(ctx)
			if indexErr != nil {
				c.logger.V(1).Info("catalog index fallback failed",
					"error", indexErr.Error())
				if !callerDone {
					if _, ok := IsCatalogUnreachable(indexErr); ok {
						return nil, fmt.Errorf("fetching catalog index for %s: %w", c.name, indexErr)
					}
					if errors.Is(indexErr, ErrCredentialsRejected) {
						return nil, fmt.Errorf("fetching catalog index for %s: %w", c.name, indexErr)
					}
				}
				return nil, fmt.Errorf("enumerating repositories in %s: %w", c.name, err)
			}
			return indexed, nil
		}
		if !callerDone && isTransportOrGatewayUnavailable(err) {
			return nil, fmt.Errorf("enumerating repositories in %s: %w", c.name, &UnreachableError{Catalog: c.name, Cause: err})
		}
		return nil, fmt.Errorf("enumerating repositories in %s: %w", c.name, err)
	}

	var discovered []DiscoveredArtifact
	seen := make(map[string]bool)

	for _, repo := range repos {
		d, ok := c.parseRepositoryPath(repo)
		if !ok {
			continue
		}
		key := string(d.Kind) + "/" + d.Name
		if seen[key] {
			continue
		}
		seen[key] = true
		discovered = append(discovered, d)
	}

	// Auto strategy: when API enumeration returns zero results (e.g. GHCR
	// without org-level auth), fall back to the catalog index artifact.
	if len(discovered) == 0 && c.discoveryStrategy != config.DiscoveryStrategyAPI {
		c.logger.V(1).Info("API enumeration returned no results, trying catalog index fallback")
		indexed, indexErr := c.FetchIndex(ctx)
		if indexErr != nil {
			c.logger.V(1).Info("catalog index fallback failed", "error", indexErr.Error())
			// Not an error — enumeration legitimately returned nothing.
			return discovered, nil
		}
		return indexed, nil
	}

	// Auto strategy: enrich API-discovered artifacts with index metadata
	// (LatestVersion, Description, etc.) so callers can use it when per-repo
	// version fetches are unavailable (e.g. 403 on private GHCR packages).
	if c.discoveryStrategy != config.DiscoveryStrategyAPI {
		indexed, indexErr := c.FetchIndex(ctx)
		if indexErr != nil {
			c.logger.V(1).Info("index enrichment failed", "error", indexErr.Error())
		} else {
			indexMap := make(map[string]DiscoveredArtifact, len(indexed))
			for _, a := range indexed {
				indexMap[string(a.Kind)+"/"+a.Name] = a
			}
			for i, d := range discovered {
				key := string(d.Kind) + "/" + d.Name
				if enriched, ok := indexMap[key]; ok {
					discovered[i] = enriched
				}
			}
		}
	}

	c.logger.V(1).Info("discovered artifacts",
		"count", len(discovered), "registry", c.registry)
	return discovered, nil
}

// parseRepositoryPath extracts the artifact kind and name from a full
// repository path by stripping the catalog's base prefix and splitting
// the remainder into kind-plural/name segments.
//
// Example: given repository="myorg/scafctl" and path="myorg/scafctl/solutions/myapp",
// returns (ArtifactKindSolution, "myapp", true).
func (c *RemoteCatalog) parseRepositoryPath(repoPath string) (DiscoveredArtifact, bool) {
	prefix := c.repository
	if prefix != "" {
		if !strings.HasPrefix(repoPath, prefix+"/") {
			return DiscoveredArtifact{}, false
		}
		repoPath = repoPath[len(prefix)+1:]
	}

	// Expect exactly "kind-plural/name"
	parts := strings.SplitN(repoPath, "/", 2)
	if len(parts) != 2 || parts[1] == "" {
		return DiscoveredArtifact{}, false
	}

	kind, ok := ParseArtifactKindFromPlural(parts[0])
	if !ok {
		return DiscoveredArtifact{}, false
	}

	return DiscoveredArtifact{Kind: kind, Name: parts[1]}, true
}

// TagInfo represents a single tag in a remote OCI repository.
type TagInfo struct {
	Tag      string `json:"tag" yaml:"tag"`
	IsSemver bool   `json:"isSemver" yaml:"isSemver"`
	Version  string `json:"version,omitempty" yaml:"version,omitempty"`
}

// ListTags returns all tags (semver versions and aliases) for an artifact
// in the remote registry.
func (c *RemoteCatalog) ListTags(ctx context.Context, ref Reference) ([]TagInfo, error) {
	tags, err := retryAnonymously(ctx, c, "tag list", ref, func(client *auth.Client) ([]TagInfo, error) {
		repo, err := c.repositoryWithClient(ref, client)
		if err != nil {
			return nil, err
		}
		return c.listTagsFromRepo(ctx, repo, ref)
	})
	return tags, c.wrapWithCredentialHint(err)
}

func (c *RemoteCatalog) listTagsFromRepo(ctx context.Context, repo *remote.Repository, ref Reference) ([]TagInfo, error) {
	var tags []TagInfo

	err := repo.Tags(ctx, "", func(rawTags []string) error {
		for _, tag := range rawTags {
			info := TagInfo{Tag: tag}
			if v, parseErr := semver.NewVersion(tag); parseErr == nil {
				info.IsSemver = true
				info.Version = v.String()
			}
			tags = append(tags, info)
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("failed to list tags for %q: %w", ref.Name, err)
	}

	// Sort: semver tags first (descending), then aliases alphabetically
	sort.Slice(tags, func(i, j int) bool {
		if tags[i].IsSemver != tags[j].IsSemver {
			return tags[i].IsSemver
		}
		if tags[i].IsSemver {
			vi, _ := semver.NewVersion(tags[i].Version)
			vj, _ := semver.NewVersion(tags[j].Version)
			return vi.GreaterThan(vj)
		}
		return tags[i].Tag < tags[j].Tag
	})

	return tags, nil
}

// Exists checks if an artifact exists in the catalog.
func (c *RemoteCatalog) Exists(ctx context.Context, ref Reference) (bool, error) {
	if !ref.HasVersion() && !ref.HasDigest() {
		return false, fmt.Errorf("cannot check existence without version or digest for %q", ref.Name)
	}
	// A malformed repository path is a configuration error, not a missing
	// artifact: report it before the lookup can classify it as absent.
	if _, err := c.getRepository(ref); err != nil {
		return false, err
	}

	tag := c.tagForRef(ref)
	_, err := retryAnonymously(ctx, c, "existence check", ref, func(client *auth.Client) (ocispec.Descriptor, error) {
		return c.resolveTagWithClient(ctx, ref, tag, client)
	})
	if err == nil {
		return true, nil
	}
	if _, ok := IsCatalogUnreachable(err); ok {
		return false, err
	}
	if isTransportOrGatewayUnavailable(err) {
		return false, &UnreachableError{Catalog: c.name, Cause: err}
	}
	// Rejected credentials leave "absent" and "hidden" indistinguishable, so
	// existence cannot be answered: report the failure rather than a false
	// negative that would let a chain fall through to a lower-priority catalog.
	if errors.Is(err, ErrCredentialsRejected) {
		return false, err
	}
	// Any other resolve error means the artifact doesn't exist.
	return false, nil
}

// Delete removes an artifact from the catalog.
//
// The method first attempts a standard OCI delete by digest. If the registry
// rejects it because the manifest still has tags (e.g., GCP Artifact Registry
// returns 400 "dangling tag"), it retries by deleting via the tag reference.
func (c *RemoteCatalog) Delete(ctx context.Context, ref Reference) error {
	repo, err := c.getRepository(ref)
	if err != nil {
		return err
	}

	// Resolve to get the manifest descriptor
	tag := c.tagForRef(ref)
	desc, err := repo.Resolve(ctx, tag)
	if err != nil {
		if isTransportOrGatewayUnavailable(err) {
			return &UnreachableError{Catalog: c.name, Cause: err}
		}
		return &ArtifactNotFoundError{Reference: ref, Catalog: c.name}
	}

	// Delete the manifest (this may not be supported by all registries)
	if err := repo.Delete(ctx, desc); err != nil {
		errStr := err.Error()

		// Some registries require tag-based DELETE instead of digest-based:
		//   - GCP Artifact Registry rejects digest-based DELETE when the manifest
		//     still has a tag ("dangling tag" / "still referenced").
		//   - Quay-based registries reject the "delete" auth scope action in the
		//     Docker V2 token endpoint, returning a 400 ("Unable to decode").
		// In both cases, fall back to a direct HTTP DELETE using the tag reference,
		// which avoids the ORAS-injected "delete" scope.
		needsTagDelete := (strings.Contains(errStr, "dangling tag") || strings.Contains(errStr, "still referenced")) ||
			(strings.Contains(errStr, "400") && strings.Contains(errStr, "delete"))
		if needsTagDelete && ref.Version != nil {
			c.logger.V(1).Info("digest delete rejected, retrying with tag reference",
				"tag", tag, "digest", desc.Digest.String(), "reason", errStr)

			if deleteErr := c.deleteByTag(ctx, ref, tag); deleteErr != nil {
				return fmt.Errorf("failed to delete artifact by tag after digest rejection: %w", deleteErr)
			}

			c.logger.V(1).Info("deleted artifact via tag reference",
				"name", ref.Name,
				"tag", tag)

			return nil
		}

		return fmt.Errorf("failed to delete artifact: %w", err)
	}

	c.logger.V(1).Info("deleted artifact",
		"name", ref.Name,
		"version", ref.VersionOrDigest())

	return nil
}

// deleteByTag issues an HTTP DELETE using the tag reference instead of the
// digest. Some registries (GCP Artifact Registry) require this when the
// manifest is still tagged.
func (c *RemoteCatalog) deleteByTag(ctx context.Context, ref Reference, tag string) error {
	// Build the OCI repository name (without registry host).
	parts := []string{}
	if c.repository != "" {
		parts = append(parts, c.repository)
	}
	if ref.Kind != "" {
		parts = append(parts, ref.Kind.Plural())
	}
	parts = append(parts, ref.Name)
	repoName := strings.Join(parts, "/")

	// Try HTTPS first, fall back to HTTP if insecure.
	schemes := []string{"https"}
	if c.insecure {
		schemes = append(schemes, "http")
	}

	var lastErr error
	for _, scheme := range schemes {
		deleteURL := fmt.Sprintf("%s://%s/v2/%s/manifests/%s", scheme, c.registry, repoName, tag)

		req, err := http.NewRequestWithContext(ctx, http.MethodDelete, deleteURL, nil)
		if err != nil {
			return fmt.Errorf("failed to create delete request: %w", err)
		}

		resp, err := c.client.Do(req)
		if err != nil {
			lastErr = err
			continue
		}

		status := resp.StatusCode
		_, _ = io.Copy(io.Discard, resp.Body)
		resp.Body.Close()

		if status == http.StatusOK || status == http.StatusAccepted || status == http.StatusNoContent {
			return nil
		}
		return fmt.Errorf("delete by tag returned status %d", status)
	}

	return fmt.Errorf("delete by tag request failed: %w", lastErr)
}

// Tag creates an alias tag for an existing remote artifact.
// Returns a non-empty string if the alias already existed pointing to a different digest.
func (c *RemoteCatalog) Tag(ctx context.Context, ref Reference, alias string) (string, error) {
	repo, err := c.getRepository(ref)
	if err != nil {
		return "", err
	}

	// Resolve the source artifact
	tag := c.tagForRef(ref)
	desc, err := repo.Resolve(ctx, tag)
	if err != nil {
		if isTransportOrGatewayUnavailable(err) {
			return "", &UnreachableError{Catalog: c.name, Cause: err}
		}
		return "", &ArtifactNotFoundError{Reference: ref, Catalog: c.name}
	}

	// Check if alias already exists and points to a different artifact
	var oldVersion string
	if oldDesc, resolveErr := repo.Resolve(ctx, alias); resolveErr == nil {
		if oldDesc.Digest != desc.Digest {
			oldVersion = oldDesc.Digest.String()
		}
	}

	// Tag with alias
	if err := repo.Tag(ctx, desc, alias); err != nil {
		return "", fmt.Errorf("failed to tag artifact: %w", err)
	}

	c.logger.V(1).Info("tagged artifact",
		"name", ref.Name,
		"source", tag,
		"alias", alias)

	return oldVersion, nil
}

// compile-time check that RemoteCatalog can back a SolutionFetcher.
var _ SolutionRemote = (*RemoteCatalog)(nil)

// pull resolves ref (which must carry a version or digest) in its remote
// repository and copies the artifact into dst tagged dstTag, returning the
// root descriptor.
func (c *RemoteCatalog) pull(ctx context.Context, ref Reference, dst oras.Target, dstTag string) (ocispec.Descriptor, error) {
	desc, err := c.resolveByTag(ctx, ref, c.tagForRef(ref))
	if err != nil {
		return ocispec.Descriptor{}, err
	}
	if err := c.copyToStorage(ctx, ref, desc, dstTag, dst); err != nil {
		return ocispec.Descriptor{}, err
	}
	return desc, nil
}

// CanonicalID returns the stable, machine-independent identity of this remote
// catalog ("registry" or "registry/repository").
func (c *RemoteCatalog) CanonicalID() string {
	return c.canonicalID()
}

// resolveByTag resolves tag (a version or digest) to the manifest descriptor in
// ref's repository. ref is only used to locate the repository (kind/name); tag
// is passed to the registry as-is, with no latest-version lookup.
func (c *RemoteCatalog) resolveByTag(ctx context.Context, ref Reference, tag string) (ocispec.Descriptor, error) {
	// A malformed repository path is a configuration error, not a missing
	// artifact: report it before the lookup can classify it as not-found.
	if _, err := c.getRepository(ref); err != nil {
		return ocispec.Descriptor{}, err
	}
	desc, err := retryAnonymously(ctx, c, "resolve", ref, func(client *auth.Client) (ocispec.Descriptor, error) {
		return c.resolveTagWithClient(ctx, ref, tag, client)
	})
	if err != nil {
		if _, ok := IsCatalogUnreachable(err); ok {
			return ocispec.Descriptor{}, err
		}
		if isTransportOrGatewayUnavailable(err) {
			return ocispec.Descriptor{}, &UnreachableError{Catalog: c.name, Cause: err}
		}
		// A rejected-credential failure cannot be reported as not-found: the
		// artifact may exist but be hidden from anonymous access.
		if errors.Is(err, ErrCredentialsRejected) {
			return ocispec.Descriptor{}, err
		}
		return ocispec.Descriptor{}, &ArtifactNotFoundError{Reference: ref, Catalog: c.name}
	}

	return desc, nil
}

// resolveTagWithClient resolves tag in ref's repository using client and
// classifies a failure with that same client (see manifestResolveError). A
// denial of credentials the registry accepts -- a missing repository answers
// 403 even to a valid login -- becomes not-found here, so retryAnonymously
// does not mistake it for rejected credentials.
func (c *RemoteCatalog) resolveTagWithClient(ctx context.Context, ref Reference, tag string, client *auth.Client) (ocispec.Descriptor, error) {
	repo, err := c.repositoryWithClient(ref, client)
	if err != nil {
		return ocispec.Descriptor{}, err
	}
	desc, err := repo.Resolve(ctx, tag)
	if err != nil {
		return ocispec.Descriptor{}, c.manifestResolveError(ctx, client, ref, err)
	}
	return desc, nil
}

// copyToStorage copies the artifact identified by ref from its remote
// repository into target and tags it as destinationReference (when empty,
// oras.Copy reuses the source tag). The source tag comes from tagForRef, so
// the caller must pass a ref (with version or digest) that pairs with desc.
// The copied root must match desc, so a tag that moved after resolveByTag is
// reported rather than silently copying different content.
func (c *RemoteCatalog) copyToStorage(ctx context.Context, ref Reference, desc ocispec.Descriptor, destinationReference string, target oras.Target) error {
	srcTag := c.tagForRef(ref)
	// The target may be an in-memory store, so bound every blob by its
	// advertised size before it is transferred. oras verifies the copied bytes
	// against the descriptor, so the advertised size cannot be exceeded.
	copyOpts := oras.DefaultCopyOptions
	copyOpts.PreCopy = func(_ context.Context, desc ocispec.Descriptor) error {
		return checkLayerSize(desc)
	}
	root, err := retryAnonymously(ctx, c, "copy", ref, func(client *auth.Client) (ocispec.Descriptor, error) {
		repo, err := c.repositoryWithClient(ref, client)
		if err != nil {
			return ocispec.Descriptor{}, err
		}
		return oras.Copy(ctx, repo, srcTag, target, destinationReference, copyOpts)
	})
	if err != nil {
		if isTransportOrGatewayUnavailable(err) {
			return &UnreachableError{Catalog: c.name, Cause: err}
		}
		return c.wrapWithCredentialHint(fmt.Errorf("copying %s:%s from catalog %q: %w", ref.Name, srcTag, c.name, err))
	}

	if root.Digest != desc.Digest {
		return fmt.Errorf("copying %s:%s from catalog %q: resolved %s but copied %s (tag moved)",
			ref.Name, srcTag, c.name, desc.Digest, root.Digest)
	}

	return nil
}

// tagForRef returns the OCI tag string for a reference.
// The reference must have a version or digest — scafctl does not use
// arbitrary tags like "latest". Callers must resolve the version before
// calling this method (e.g. via resolveWithKind or listVersions).
func (c *RemoteCatalog) tagForRef(ref Reference) string {
	if ref.HasDigest() {
		return ref.Digest
	}
	if ref.HasVersion() {
		return ref.Version.String()
	}
	// This should never happen — callers must resolve the version first.
	// Panic in debug builds; return a sentinel that will fail OCI resolution
	// rather than silently creating a "latest" tag.
	c.logger.Error(nil, "BUG: tagForRef called without version or digest", "name", ref.Name, "kind", ref.Kind)
	return "__unresolved__"
}

// CopyOptions configures a copy operation between catalogs.
type CopyOptions struct {
	// TargetName overrides the artifact name in the target catalog
	TargetName string

	// Force overwrites existing artifacts
	Force bool

	// OnProgress reports copy progress
	OnProgress func(desc ocispec.Descriptor)
}

// ReferrerInfo describes an artifact attached to a subject via OCI referrers.
type ReferrerInfo struct {
	// ArtifactType is the media type or artifactType of the referrer.
	ArtifactType string `json:"artifactType" yaml:"artifactType"`

	// Digest is the referrer manifest digest.
	Digest string `json:"digest" yaml:"digest"`

	// Size is the referrer manifest size.
	Size int64 `json:"size" yaml:"size"`

	// Annotations from the referrer manifest.
	Annotations map[string]string `json:"annotations,omitempty" yaml:"annotations,omitempty"`
}

// Attach pushes an artifact that references (is attached to) a subject artifact
// via the OCI referrers mechanism. The subject is identified by ref; the
// attachment is described by artifactType and its raw bytes.
func (c *RemoteCatalog) Attach(ctx context.Context, ref Reference, artifactType string, data []byte, annotations map[string]string) (ocispec.Descriptor, error) {
	repo, err := c.getRepository(ref)
	if err != nil {
		return ocispec.Descriptor{}, err
	}

	// Resolve subject descriptor
	tag := c.tagForRef(ref)
	subjectDesc, err := repo.Resolve(ctx, tag)
	if err != nil {
		if isTransportOrGatewayUnavailable(err) {
			return ocispec.Descriptor{}, &UnreachableError{Catalog: c.name, Cause: err}
		}
		return ocispec.Descriptor{}, &ArtifactNotFoundError{Reference: ref, Catalog: c.name}
	}

	// Push the attachment data as a layer
	layerDesc := ocispec.Descriptor{
		MediaType: artifactType,
		Digest:    digest.FromBytes(data),
		Size:      int64(len(data)),
	}
	if err := repo.Push(ctx, layerDesc, bytes.NewReader(data)); err != nil {
		return ocispec.Descriptor{}, fmt.Errorf("failed to push attachment blob: %w", err)
	}

	// Pack manifest with Subject pointing to the resolved artifact
	manifestDesc, err := oras.PackManifest(ctx, repo, oras.PackManifestVersion1_1, artifactType, oras.PackManifestOptions{
		Subject:             &subjectDesc,
		Layers:              []ocispec.Descriptor{layerDesc},
		ManifestAnnotations: annotations,
	})
	if err != nil {
		return ocispec.Descriptor{}, fmt.Errorf("failed to pack attachment manifest: %w", err)
	}

	c.logger.V(1).Info("attached artifact",
		"subject", ref.String(),
		"artifactType", artifactType,
		"digest", manifestDesc.Digest.String())

	return manifestDesc, nil
}

// Referrers lists all artifacts that reference the given subject artifact.
// If artifactType is non-empty, only referrers matching that type are returned.
func (c *RemoteCatalog) Referrers(ctx context.Context, ref Reference, artifactType string) ([]ReferrerInfo, error) {
	repo, err := c.getRepository(ref)
	if err != nil {
		return nil, err
	}

	// Resolve subject descriptor
	tag := c.tagForRef(ref)
	subjectDesc, err := repo.Resolve(ctx, tag)
	if err != nil {
		if isTransportOrGatewayUnavailable(err) {
			return nil, &UnreachableError{Catalog: c.name, Cause: err}
		}
		return nil, &ArtifactNotFoundError{Reference: ref, Catalog: c.name}
	}

	var infos []ReferrerInfo
	err = repo.Referrers(ctx, subjectDesc, artifactType, func(referrers []ocispec.Descriptor) error {
		for _, desc := range referrers {
			infos = append(infos, ReferrerInfo{
				ArtifactType: desc.ArtifactType,
				Digest:       desc.Digest.String(),
				Size:         desc.Size,
				Annotations:  desc.Annotations,
			})
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("failed to list referrers: %w", err)
	}

	return infos, nil
}

// Ensure RemoteCatalog implements Catalog interface.
var _ Catalog = (*RemoteCatalog)(nil)

// Ensure content.Storage is satisfied for oras.Copy (compile-time check).
var _ content.Storage = (*remote.Repository)(nil)

// remoteRefToLocalRef converts a remote reference into the local reference a
// pull stores under: Remote records the base catalog origin (registry and
// repository) and Built is cleared. Remote is the base provenance, not the full
// repository path — the full kind/name path is re-derived when the local tag is
// built, so carrying it here too would double it.
func (c *RemoteCatalog) remoteRefToLocalRef(ref Reference) Reference {
	return c.normalizeRemoteResultRef(ref)
}

// CopyToLocal pulls ref from this remote catalog into a LocalCatalog.
//
// Without a rename the artifact is streamed verbatim with oras.Copy, so the
// digest is preserved and the remote origin is recorded on the local tag
// descriptor (which lives in index.json and therefore does not affect the
// digest).
//
// With a rename (opts.TargetName, in "name@version" form) the artifact is
// stored under the renamed reference and its identity annotations are rewritten
// to match.
// invariant : ref.Name , ref.Version, ref.kind must be resolved before this function is called
func (c *RemoteCatalog) CopyToLocal(ctx context.Context, ref Reference, local *LocalCatalog, opts CopyOptions) (ArtifactInfo, error) {
	if local == nil {
		return ArtifactInfo{}, errors.New("copying artifact: nil local catalog")
	}

	// The reference is resolved before this call, possibly through an
	// anonymous fallback. Copying must make the same fallback: otherwise the
	// configured credentials fail here even though the same artifact just
	// resolved anonymously. The retry is scoped to this call, and the
	// repository is rebuilt per attempt so the copy uses that attempt's client.
	return retryAnonymously(ctx, c, "copy", ref, func(client *auth.Client) (ArtifactInfo, error) {
		repo, err := c.repositoryWithClient(ref, client)
		if err != nil {
			return ArtifactInfo{}, fmt.Errorf("getting repository for %q: %w", ref, err)
		}

		srcTag := c.tagForRef(ref)

		if opts.TargetName == "" {
			return c.copyVerbatim(ctx, repo, srcTag, ref, local, opts)
		}
		return c.copyRenamed(ctx, repo, srcTag, ref, local, opts)
	})
}

// copyVerbatim streams the artifact unchanged and records its remote origin on
// the local tag descriptor.
func (c *RemoteCatalog) copyVerbatim(
	ctx context.Context,
	repo oras.ReadOnlyTarget,
	srcTag string,
	ref Reference,
	local *LocalCatalog,
	opts CopyOptions,
) (ArtifactInfo, error) {
	localRef := c.remoteRefToLocalRef(ref)

	return local.IngestVerbatim(ctx, repo, srcTag, localRef, copyOptions(opts))
}

// copyRenamed rebuilds the artifact under the --as target, which must be a
// concrete "name@version" (see ResolveLocalTarget), so the identity annotations
// embedded in the rebuilt manifest match the local reference it is stored as.
//
// A rename is classified as locally built, not as a copy of the remote: the
// rebuilt artifact has content the source registry never published under the
// target name, so claiming that origin would make the remote answerable for an
// artifact it has no copy of.
func (c *RemoteCatalog) copyRenamed(
	ctx context.Context,
	repo oras.ReadOnlyTarget,
	srcTag string,
	ref Reference,
	local *LocalCatalog,
	opts CopyOptions,
) (ArtifactInfo, error) {
	targetRef, err := ResolveLocalTarget(ref, opts.TargetName)
	if err != nil {
		return ArtifactInfo{}, fmt.Errorf("invalid target name %q: %w", opts.TargetName, err)
	}
	targetRef.Built = true

	desc, err := repo.Resolve(ctx, srcTag)
	if err != nil {
		return ArtifactInfo{}, fmt.Errorf("resolving remote artifact %q: %w", ref, err)
	}

	builder, err := rebuildArtifact(ctx, repo, desc, targetRef, opts.OnProgress)
	if err != nil {
		return ArtifactInfo{}, fmt.Errorf("rebuilding artifact %q as %q: %w", ref, targetRef, err)
	}

	return local.storeArtifact(ctx, builder, opts.Force)
}

// CopyFromLocal publishes an artifact from a LocalCatalog to this remote
// catalog. Without a rename the artifact is streamed verbatim with oras.Copy,
// preserving its digest. With a rename (opts.TargetName, in "name@version"
// form) the artifact is rebuilt under the renamed reference so the identity
// embedded in the manifest matches what is published.
// invariant : ref.Name , ref.Version, ref.Kind and ref.Remote must be resolved before this function is called
func (c *RemoteCatalog) CopyFromLocal(ctx context.Context, ref Reference, local *LocalCatalog, opts CopyOptions) (ArtifactInfo, error) {
	if local == nil {
		return ArtifactInfo{}, errors.New("publishing artifact: nil local catalog")
	}

	srcTag, err := tagForLocalRef(ref)
	if err != nil {
		return ArtifactInfo{}, err
	}

	target := ref
	if opts.TargetName != "" {
		if target, err = ResolveLocalTarget(ref, opts.TargetName); err != nil {
			return ArtifactInfo{}, err
		}
	}

	dstTag := c.tagForRef(target)
	repo, err := c.getRepository(target)
	if err != nil {
		return ArtifactInfo{}, fmt.Errorf("getting repository for %q: %w", target, err)
	}

	if !opts.Force {
		if _, err := repo.Resolve(ctx, dstTag); err == nil {
			return ArtifactInfo{}, &ArtifactExistsError{Reference: target, Catalog: c.name}
		}
	}

	var desc ocispec.Descriptor
	if opts.TargetName == "" {
		desc, err = local.ExportVerbatim(ctx, srcTag, repo, dstTag, copyOptions(opts))
	} else {
		desc, err = local.ExportRebuilt(ctx, srcTag, repo, dstTag, target, opts.OnProgress)
	}
	if err != nil {
		return ArtifactInfo{}, err
	}

	return c.publishedInfo(target, dstTag, desc), nil
}

// publishedInfo describes the artifact as it now exists in the registry: its
// canonical home is this repository, so the returned reference reports remote
// provenance regardless of how the local copy was classified.
func (c *RemoteCatalog) publishedInfo(target Reference, tag string, desc ocispec.Descriptor) ArtifactInfo {
	repoPath := c.buildRepositoryPath(target)

	published := c.normalizeRemoteResultRef(target)
	published.Digest = desc.Digest.String()

	return ArtifactInfo{
		Reference:   published,
		Tag:         tag,
		Digest:      desc.Digest.String(),
		ImageRef:    repoPath + "@" + desc.Digest.String(),
		Size:        desc.Size,
		Annotations: desc.Annotations,
		Catalog:     c.name,
		Canonical:   c.canonicalID(),
	}
}

func copyOptions(opts CopyOptions) oras.CopyOptions {
	copyOpts := oras.DefaultCopyOptions
	if opts.OnProgress == nil {
		return copyOpts
	}

	report := func(_ context.Context, desc ocispec.Descriptor) error {
		opts.OnProgress(desc)
		return nil
	}
	copyOpts.OnCopySkipped = report
	copyOpts.PostCopy = report
	return copyOpts
}

// ResolveLocalTarget names the local reference a pull stores under. Without a
// rename the source ref is used unchanged. With --as the target must be a
// concrete "name@version": it is parsed into a Reference from which the local
// tag and its identity annotations later derive. A digest pin or a bare name
// (which includes the "latest" alias) is rejected because neither can
// round-trip into the version a local tag implies. The input is never mutated.
func ResolveLocalTarget(source Reference, targetName string) (Reference, error) {
	if targetName == "" {
		return source, nil
	}

	target, err := ParseReference(source.Kind, targetName)
	if err != nil {
		return Reference{}, fmt.Errorf("invalid --as %q: %w", targetName, err)
	}
	if target.HasDigest() {
		return Reference{}, &InvalidReferenceError{
			Input:   targetName,
			Message: "expected name@version, got a digest pin",
		}
	}
	if !target.HasVersion() {
		return Reference{}, &InvalidReferenceError{
			Input:   targetName,
			Message: "expected name@version, got a bare name",
		}
	}
	return target, nil
}

// CachedRemoteCatalog serves a remote catalog through the local catalog's cache
// of it. It backs plugin fetching only, so every ref and query it receives
// carries an artifact kind.
//
// A cached pinned version is served without re-checking the remote and is
// never refreshed: version tags are treated as immutable. If a publisher
// re-pushes an existing version tag with different content, this catalog keeps
// serving the cached copy, and a lock file pinned to the new digest fails
// digest verification until the stale copy is removed from the local catalog.
// Digest pinning in the lock file is what keeps such a mismatch from ever
// being run silently.
type CachedRemoteCatalog struct {
	*RemoteCatalog
	local *LocalCatalog
}

// NewCachedRemoteCatalog returns a CachedRemoteCatalog that serves remote
// through local's cache of it. Both catalogs are required.
func NewCachedRemoteCatalog(local *LocalCatalog, remote *RemoteCatalog) (*CachedRemoteCatalog, error) {
	if local == nil {
		return nil, errors.New("creating cached remote catalog: nil local catalog")
	}
	if remote == nil {
		return nil, errors.New("creating cached remote catalog: nil remote catalog")
	}
	return &CachedRemoteCatalog{RemoteCatalog: remote, local: local}, nil
}

func (c *CachedRemoteCatalog) localRef(ref Reference) Reference {
	return sanitizeRefForRemote(ref, c.canonicalID())
}

// Resolve resolves ref through the local cache of this remote, then the remote.
// A pinned ref (version or digest) found in the cache is served without
// contacting the remote, since a pinned identity cannot move. An unpinned ref
// always asks the remote (a newer version may have been published) and falls
// back to the newest cached copy only when the remote is unreachable.
func (c *CachedRemoteCatalog) Resolve(ctx context.Context, ref Reference) (ArtifactInfo, error) {
	cachedRef := c.localRef(ref)

	if isPinned(ref) {
		if info, ok := c.cached(ref, func() (ArtifactInfo, error) {
			return c.local.Resolve(ctx, cachedRef)
		}); ok {
			return info, nil
		}
		return c.RemoteCatalog.Resolve(ctx, ref)
	}

	info, err := c.RemoteCatalog.Resolve(ctx, ref)
	if _, unreachable := IsCatalogUnreachable(err); !unreachable {
		return info, err
	}
	return c.cachedFallback(ctx, queryFromRef(cachedRef), err)
}

// Find resolves query against this remote, using the local cache of it. The
// query's source is pinned to this remote, so local builds and copies from
// other remotes never match; a SourceBuilt selector or one naming another
// remote is not-found, as for RemoteCatalog.Find. A pinned query (exact version
// or digest) found in the cache is served without contacting the remote. An
// open query or constraint always asks the remote and falls back to the newest
// matching cached copy only when the remote is unreachable.
func (c *CachedRemoteCatalog) Find(ctx context.Context, query ArtifactQuery) (ArtifactInfo, error) {
	if err := query.Validate(); err != nil {
		return ArtifactInfo{}, err
	}
	if !c.servesSource(query.Source) {
		return ArtifactInfo{}, &ArtifactNotFoundError{
			Reference: Reference{Kind: query.Kind, Name: query.Name},
			Catalog:   c.Name(),
		}
	}
	query.Source = SourceSelector{Kind: SourceRemote, Remote: c.canonicalID()}

	if isPinnedQuery(query) {
		if info, ok := c.cached(Reference{Kind: query.Kind, Name: query.Name}, func() (ArtifactInfo, error) {
			return c.local.Find(ctx, query)
		}); ok {
			return info, nil
		}
	}

	info, err := c.RemoteCatalog.Find(ctx, query)
	if _, unreachable := IsCatalogUnreachable(err); !unreachable {
		return info, err
	}
	return c.cachedFallback(ctx, query, err)
}

// cached runs a local cache lookup. A miss reports false; any other cache
// failure is logged and also reports false, since the cache is best-effort and
// must not block a lookup the remote can still answer.
func (c *CachedRemoteCatalog) cached(ref Reference, lookup func() (ArtifactInfo, error)) (ArtifactInfo, bool) {
	info, err := lookup()
	if err == nil {
		return c.fromCache(info), true
	}
	if !IsNotFound(err) {
		c.logger.V(1).Info("local cache lookup failed; asking remote",
			"ref", ref.String(), "error", err.Error())
	}
	return ArtifactInfo{}, false
}

// cachedFallback answers query from the local cache after the remote was
// unreachable. When nothing cached matches, the remote's error is returned so
// callers still see that the remote could not be reached.
func (c *CachedRemoteCatalog) cachedFallback(ctx context.Context, query ArtifactQuery, remoteErr error) (ArtifactInfo, error) {
	info, err := c.local.Find(ctx, query)
	if err != nil {
		return ArtifactInfo{}, remoteErr
	}
	c.logger.Info("remote unreachable; using newest locally cached version",
		"query", query.String(),
		"version", info.Reference.VersionOrDigest(), "error", remoteErr.Error())
	return c.fromCache(info), nil
}

// fromCache presents a cached copy as served by this catalog, so callers see
// the same catalog identity and registry image reference whether the answer
// came from the cache or the registry.
func (c *CachedRemoteCatalog) fromCache(info ArtifactInfo) ArtifactInfo {
	info.Catalog = c.Name()
	info.Canonical = c.canonicalID()
	if info.ImageRef == "" && info.Digest != "" {
		info.ImageRef = c.buildRepositoryPath(info.Reference) + "@" + info.Digest
		if info.ManifestDigest == "" {
			info.ManifestDigest = info.Digest
		}
	}
	return info
}

// isPinnedQuery reports whether query names one exact artifact: a digest or an
// exact version (not latest and not a constraint).
func isPinnedQuery(query ArtifactQuery) bool {
	if query.Digest != "" {
		return true
	}
	var v VersionOrConstraint
	v.Set(query.Version)
	return v.Type() == IsVersion
}

// ListPlatforms returns the platforms available for ref, using the local cache
// of this remote. A pinned ref found in the cache is served without contacting
// the remote. An unpinned ref asks the remote first and falls back to the
// newest cached copy when the remote is unreachable.
func (c *CachedRemoteCatalog) ListPlatforms(ctx context.Context, ref Reference) ([]string, error) {
	cachedRef := c.localRef(ref)

	if isPinned(ref) {
		platforms, err := c.local.ListPlatforms(ctx, cachedRef)
		if err == nil {
			return platforms, nil
		}
		if !IsNotFound(err) {
			c.logger.V(1).Info("local cache lookup failed; asking remote",
				"ref", ref.String(), "error", err.Error())
		}
		return c.RemoteCatalog.ListPlatforms(ctx, ref)
	}

	platforms, err := c.RemoteCatalog.ListPlatforms(ctx, ref)
	if _, unreachable := IsCatalogUnreachable(err); !unreachable {
		return platforms, err
	}

	query := queryFromRef(cachedRef)
	info, findErr := c.local.Find(ctx, query)
	if findErr != nil {
		return nil, err
	}
	cachedPlatforms, platErr := c.local.ListPlatforms(ctx, info.Reference)
	if platErr != nil {
		return nil, err
	}
	c.logger.Info("remote unreachable; using newest locally cached version",
		"query", query.String(),
		"version", info.Reference.VersionOrDigest(), "error", err.Error())
	return cachedPlatforms, nil
}

// FetchByPlatform fetches the binary for platform from the local cache of this
// remote, falling back to the remote. It never writes the cache. Only a pinned
// ref (version or digest) is served from the cache; an unpinned ref goes
// straight to the remote, which resolves it, so a stale cached version is never
// served while the remote has a newer one. Callers such as the plugin fetcher
// resolve the version before fetching.
func (c *CachedRemoteCatalog) FetchByPlatform(ctx context.Context, ref Reference, platform string) ([]byte, ArtifactInfo, error) {
	if !isPinned(ref) {
		return c.RemoteCatalog.FetchByPlatform(ctx, ref, platform)
	}

	data, info, err := c.local.FetchByPlatform(ctx, c.localRef(ref), platform)
	switch {
	case err == nil:
		return data, c.fromCachedFetch(ref, info), nil
	case IsPlatformNotFound(err):
		// The cached copy is a verbatim pull of this pinned artifact, so the
		// remote does not have the platform either.
		return nil, ArtifactInfo{}, err
	case !IsNotFound(err):
		c.logger.V(1).Info("local cache lookup failed; asking remote",
			"ref", ref.String(), "platform", platform, "error", err.Error())
	}

	return c.RemoteCatalog.FetchByPlatform(ctx, ref, platform)
}

// fromCachedFetch presents fetched cached content as served by this catalog and
// points ImageRef at the same manifest in the remote registry. A cached copy is
// a verbatim pull, so the remote's signature for that manifest digest covers
// it; a tampered or re-packaged copy has a different digest and fails
// verification. Without a manifest digest ImageRef stays empty, which signature
// enforcement rejects.
func (c *CachedRemoteCatalog) fromCachedFetch(ref Reference, info ArtifactInfo) ArtifactInfo {
	info.Catalog = c.Name()
	info.Canonical = c.canonicalID()
	if info.ManifestDigest != "" {
		info.ImageRef = c.buildRepositoryPath(ref) + "@" + info.ManifestDigest
	} else {
		info.ImageRef = ""
	}
	return info
}

// ResolveContentDigest resolves the content-layer digest for platform from the
// local cache of this remote, falling back to the remote. Like FetchByPlatform,
// only a pinned ref is served from the cache; an unpinned ref goes straight to
// the remote so a stale cached version is never reported.
func (c *CachedRemoteCatalog) ResolveContentDigest(ctx context.Context, ref Reference, platform, mediaType string) (ContentDigestInfo, error) {
	if !isPinned(ref) {
		return c.RemoteCatalog.ResolveContentDigest(ctx, ref, platform, mediaType)
	}

	info, err := c.local.ResolveContentDigest(ctx, c.localRef(ref), platform, mediaType)
	switch {
	case err == nil:
		info.ArtifactInfo = c.fromCachedFetch(ref, info.ArtifactInfo)
		return info, nil
	case IsPlatformNotFound(err):
		// The cached copy is a verbatim pull of this pinned artifact, so the
		// remote does not have the platform either.
		return ContentDigestInfo{}, err
	case !IsNotFound(err):
		c.logger.V(1).Info("local cache lookup failed; asking remote",
			"ref", ref.String(), "platform", platform, "error", err.Error())
	}

	return c.RemoteCatalog.ResolveContentDigest(ctx, ref, platform, mediaType)
}
