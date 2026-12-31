// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package ociprovider

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
	sdkprovider "github.com/oakwood-commons/scafctl-plugin-sdk/provider"
	"github.com/oakwood-commons/scafctl/pkg/auth"
	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/httpc"
	"github.com/oakwood-commons/scafctl/pkg/paths"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/redact"
	"github.com/oakwood-commons/scafctl/pkg/runmode"
	"github.com/oakwood-commons/scafctl/pkg/secrets"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/spec"
	"gopkg.in/yaml.v3"
)

const (
	// nativeRegPasswordKeyPrefix matches pkg/catalog's secrets-store prefix for
	// encrypted registry passwords in registries.json.
	nativeRegPasswordKeyPrefix = "native-reg-" //nolint:gosec // G101: namespace prefix, not a credential

	// OpenShift integrated image-registry host patterns.
	openshiftRegistryRoutePrefix = "default-route-openshift-image-registry."
	openshiftRegistrySvcPrefix   = "image-registry.openshift-image-registry.svc"

	// maxConfigFileBytes caps local registry/host config reads.
	maxConfigFileBytes int64 = 16 << 20
)

var errAuthUnavailable = errors.New("auth registry not available")

// Ops abstracts auth token acquisition and HTTP transport construction for tests.
type Ops interface {
	ResolveAuthToken(ctx context.Context, handler, scope string) (string, error)
	Transport(ctx context.Context) http.RoundTripper
}

// Settings holds optional provider configuration from ConfigureSettings or
// execution-time context settings.
type Settings struct {
	BinaryName  string `json:"binaryName,omitempty"`
	Registry    string `json:"registry,omitempty"`
	Username    string `json:"username,omitempty"`
	Password    string `json:"password,omitempty"` //nolint:gosec // G117: runtime credential setting, not hardcoded
	AuthHandler string `json:"auth_handler,omitempty"`
	Scope       string `json:"scope,omitempty"`
	Insecure    bool   `json:"insecure,omitempty"`
}

type defaultOps struct{}

func (defaultOps) ResolveAuthToken(ctx context.Context, handler, scope string) (string, error) {
	if authReg := auth.RegistryFromContext(ctx); authReg != nil {
		authCtx, handlerName, err := resolveHandlerContext(ctx, handler)
		if err != nil {
			return "", err
		}
		h, err := auth.GetHandler(authCtx, handlerName)
		if err != nil {
			return "", err
		}
		caps := h.Capabilities()
		effectiveScope := scope
		if effectiveScope != "" && len(caps) > 0 && !auth.HasCapability(caps, auth.CapScopesOnTokenRequest) {
			effectiveScope = ""
		}
		tok, err := h.GetToken(authCtx, auth.TokenOptions{
			Scope:       effectiveScope,
			MinValidFor: 60 * time.Second,
		})
		if err != nil {
			return "", err
		}
		if tok == nil || tok.AccessToken == "" {
			return "", fmt.Errorf("auth handler %q returned empty token", handlerName)
		}
		return tok.AccessToken, nil
	}

	if credRes := spec.CredentialResolverFromContext(ctx); credRes != nil {
		return credRes.ResolveToken(ctx, spec.TokenRef{
			Handler:     handler,
			Scope:       scope,
			MinValidFor: "60s",
		})
	}

	return "", errAuthUnavailable
}

func (defaultOps) Transport(ctx context.Context) http.RoundTripper {
	if runmode.FromContext(ctx) != runmode.API {
		return nil
	}
	var base http.RoundTripper
	if fc := httpc.FetchClient(ctx); fc != nil {
		if rc := fc.RetryableClient(); rc != nil && rc.HTTPClient != nil {
			base = rc.HTTPClient.Transport
		}
	}
	if base == nil {
		base = httpc.ProxyAwareTransport(httpc.TrustedProxyFromContext(ctx))
	}
	if cfg := config.FromContext(ctx); cfg != nil && len(cfg.APIServer.Sandbox.AllowedUpstreamHosts) > 0 {
		return &upstreamAllowlistRoundTripper{
			base:         base,
			allowedHosts: cfg.APIServer.Sandbox.AllowedUpstreamHosts,
		}
	}
	return base
}

type upstreamAllowlistRoundTripper struct {
	base         http.RoundTripper
	allowedHosts []string
}

func (u *upstreamAllowlistRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	if req != nil && req.URL != nil {
		if err := config.MatchAllowedUpstreamURL(req.URL.String(), u.allowedHosts); err != nil {
			return nil, err
		}
	}
	return u.base.RoundTrip(req)
}

func resolveHandlerContext(ctx context.Context, handler string) (context.Context, string, error) {
	handlerName, profile := auth.ParseProfileKey(handler)
	if idx := strings.Index(handler, auth.ProfileSeparator); idx >= 0 {
		if handlerName == "" {
			return ctx, "", fmt.Errorf("auth handler name must not be empty in %q", handler)
		}
		if handler[idx+1:] == "" {
			return ctx, "", fmt.Errorf("invalid profile in auth handler %q: profile name must not be empty", handler)
		}
		if profile != "" {
			if err := auth.ValidateProfileName(profile); err != nil {
				return ctx, "", fmt.Errorf("invalid profile in auth handler %q: %w", handler, err)
			}
		}
		ctx = auth.WithProfile(ctx, profile)
		ctx = auth.WithProfileResolved(ctx)
		return ctx, handlerName, nil
	}
	if !auth.IsProfileResolved(ctx) {
		if active := auth.ResolveActiveProfile(ctx, handlerName); active != "" {
			ctx = auth.WithProfile(ctx, active)
			ctx = auth.WithProfileResolved(ctx)
		}
	}
	return ctx, handlerName, nil
}

// registryAuthHandlers maps well-known registries to the scafctl auth handler
// that can produce tokens for them.
var registryAuthHandlers = map[string]string{
	"ghcr.io":              "github",
	"gcr.io":               "gcp",
	"pkg.dev":              "gcp",
	"azurecr.io":           "entra",
	"docker.io":            "",
	"registry-1.docker.io": "",
	"index.docker.io":      "",
}

// --- staticKeychain: explicit credentials from settings ---

type staticKeychain struct {
	registry string
	auth     authn.Authenticator
	ctx      context.Context
	password string
}

func (k *staticKeychain) Resolve(resource authn.Resource) (authn.Authenticator, error) {
	if k.registry == "" {
		return authn.Anonymous, nil
	}
	target := resource.RegistryStr()
	if target == k.registry || (target == name.DefaultRegistry && k.registry == "docker.io") {
		trackSecret(k.ctx, k.password)
		return k.auth, nil
	}
	return authn.Anonymous, nil
}

func newStaticKeychain(ctx context.Context, registry, username, password string) authn.Keychain {
	return &staticKeychain{
		registry: registry,
		auth:     &authn.Basic{Username: username, Password: password},
		ctx:      ctx,
		password: password,
	}
}

// --- hostKeychain: resolves tokens from in-process auth handlers ---

type hostKeychain struct {
	ctx        context.Context
	ops        Ops
	binaryName string
	handler    string
	scope      string
	username   string
	isAPI      bool
}

func (k *hostKeychain) Resolve(resource authn.Resource) (authn.Authenticator, error) {
	if k.ctx == nil || k.ops == nil {
		return authn.Anonymous, nil
	}

	isAPI := k.isAPI || (k.ctx != nil && runmode.FromContext(k.ctx) == runmode.API)
	registryHost := resource.RegistryStr()
	handler := k.handler
	if handler == "" {
		detected, known := detectAuthHandlerForMode(registryHost, isAPI)
		if known {
			if detected == "" {
				// Registry is explicitly mapped as "no handler needed" (e.g., docker.io).
				return authn.Anonymous, nil
			}
			handler = detected
		}
	}

	// For unknown registries, look up the handler from host config / config.yaml.
	var mappedUsername string
	if handler == "" {
		if mapping := lookupRegistryHandler(k.ctx, k.binaryName, registryHost, isAPI); mapping != nil {
			handler = mapping.Handler
			mappedUsername = mapping.Username
		}
	}

	// Outside API mode, fall back to trying the registry hostname as a handler.
	// In API mode, require an explicit auth_handler or configured customOAuth2 mapping.
	if handler == "" {
		if isAPI {
			return authn.Anonymous, nil
		}
		handler = registryHost
	}

	return k.tryHandler(handler, registryHost, mappedUsername, isAPI)
}

func (k *hostKeychain) tryHandler(handler, registryHost, mappedUsername string, isAPI bool) (authn.Authenticator, error) {
	baseHandler, _ := auth.ParseProfileKey(handler)
	scope := k.scope
	if scope == "" {
		scope = defaultScopeForHandler(baseHandler)
	}

	if spec.IsPlaceholderCredentialResolver(k.ctx) {
		label := handler
		if label == "" {
			label = "default"
		}
		return &authn.Basic{
			Username: "x-access-token",
			Password: fmt.Sprintf("<redacted:tkn:%s>", label),
		}, nil
	}

	accessToken, err := k.ops.ResolveAuthToken(k.ctx, handler, scope)
	if err != nil {
		if errors.Is(err, errAuthUnavailable) {
			return authn.Anonymous, nil
		}
		// If the handler or scope were explicitly configured, surface the error
		// so callers can distinguish broker failures from anonymous fallback.
		if k.handler != "" || k.scope != "" {
			return nil, fmt.Errorf("host auth broker (%s): %w", handler, err)
		}
		return authn.Anonymous, nil
	}

	trackSecret(k.ctx, accessToken)

	username := k.username
	if username == "" {
		username = usernameFromHandler(k.ctx, handler, baseHandler)
	}
	if username == "" && mappedUsername != "" {
		username = mappedUsername
	}
	if username == "" && !isAPI {
		// Fall back to registries.json for a username hint in non-API modes.
		if cfg, cfgErr := loadRegistriesConfig(k.binaryName); cfgErr == nil {
			if entry, ok := cfg.Registries[registryHost]; ok && entry.Username != "" {
				username = entry.Username
			} else if entry, ok := cfg.Registries[handler]; ok && entry.Username != "" {
				username = entry.Username
			}
		}
	}
	if username == "" {
		username = "x-access-token"
	}

	return &authn.Basic{Username: username, Password: accessToken}, nil
}

func usernameFromHandler(ctx context.Context, handler, baseHandler string) string {
	if auth.RegistryFromContext(ctx) != nil {
		if authCtx, handlerName, err := resolveHandlerContext(ctx, handler); err == nil {
			if h, herr := auth.GetHandler(authCtx, handlerName); herr == nil {
				if cp, ok := h.(interface{ RegistryUsernameForContext(context.Context) string }); ok {
					if u := cp.RegistryUsernameForContext(authCtx); u != "" {
						return u
					}
				}
				if p, ok := h.(interface{ RegistryUsername() string }); ok {
					if u := p.RegistryUsername(); u != "" {
						return u
					}
				}
			}
		}
	}
	switch baseHandler {
	case "gcp":
		return "oauth2accesstoken"
	case "entra":
		return "00000000-0000-0000-0000-000000000000"
	default:
		return ""
	}
}

// --- scafctlKeychain: reads from host CLI or scafctl credential store ---

// scafctlKeychain reads credentials from the host CLI's registries.json
// (falling back to defaultBinaryName's registries.json), encrypted secret-store
// entries, and associated container auth files.
type scafctlKeychain struct {
	ctx        context.Context
	binaryName string
}

type registriesConfig struct {
	Registries map[string]registryEntry `json:"registries"`
}

type registryEntry struct {
	Username          string `json:"username"`
	Password          string `json:"password,omitempty"` //nolint:gosec // G117: legacy plaintext credential field
	ContainerAuthFile string `json:"containerAuthFile"`
}

type dockerConfig struct {
	Auths map[string]dockerAuth `json:"auths"`
}

type dockerAuth struct {
	Auth string `json:"auth"` // base64(username:password)
}

func (k *scafctlKeychain) Resolve(resource authn.Resource) (authn.Authenticator, error) {
	registry := resource.RegistryStr()
	normHost := normalizeRegistryHost(registry)

	for _, app := range candidateConfigApps(k.binaryName) {
		cfg, err := loadAppRegistriesConfig(app)
		if err != nil {
			continue
		}

		entry, ok := cfg.Registries[registry]
		if !ok && normHost != registry {
			entry, ok = cfg.Registries[normHost]
		}
		if !ok {
			continue
		}

		if k.ctx != nil && entry.Username != "" && !spec.IsPlaceholderCredentialResolver(k.ctx) {
			if store := secrets.FromContext(k.ctx); store != nil {
				if pwBytes, serr := store.Get(k.ctx, nativeRegPasswordKeyPrefix+normHost); serr == nil && len(pwBytes) > 0 {
					pw := string(pwBytes)
					trackSecret(k.ctx, pw)
					return &authn.Basic{Username: entry.Username, Password: pw}, nil
				}
			}
		}
		if entry.Username != "" && entry.Password != "" {
			trackSecret(k.ctx, entry.Password)
			return &authn.Basic{Username: entry.Username, Password: entry.Password}, nil
		}
		if entry.ContainerAuthFile != "" {
			authCfg, readErr := readContainerAuth(entry.ContainerAuthFile, registry)
			if readErr == nil && authCfg != nil {
				if basic, ok := authCfg.(*authn.Basic); ok {
					trackSecret(k.ctx, basic.Password)
				}
				return authCfg, nil
			}
		}
	}

	for _, p := range scafctlAuthFilePaths() {
		authCfg, err := readContainerAuth(p, registry)
		if err == nil && authCfg != nil {
			if basic, ok := authCfg.(*authn.Basic); ok {
				trackSecret(k.ctx, basic.Password)
			}
			return authCfg, nil
		}
	}

	return authn.Anonymous, nil
}

func normalizeRegistryHost(host string) string {
	switch host {
	case "index.docker.io", "registry-1.docker.io", "https://index.docker.io/v1/":
		return "docker.io"
	default:
		return host
	}
}

func loadAppRegistriesConfig(appName string) (*registriesConfig, error) {
	p := configPath(appName, "registries.json")
	if p == "" {
		return nil, fmt.Errorf("no registries config found")
	}
	data, err := readFileInRoot(filepath.Dir(p), filepath.Base(p), maxConfigFileBytes)
	if err != nil {
		return nil, fmt.Errorf("no registries config found: %w", err)
	}
	var cfg registriesConfig
	if err := json.Unmarshal(data, &cfg); err != nil {
		return nil, fmt.Errorf("no registries config found: %w", err)
	}
	if len(cfg.Registries) == 0 {
		return nil, fmt.Errorf("no registries config found")
	}
	return &cfg, nil
}

func loadRegistriesConfig(binaryName string) (*registriesConfig, error) {
	merged := &registriesConfig{
		Registries: make(map[string]registryEntry),
	}
	var lastErr error
	for _, app := range candidateConfigApps(binaryName) {
		cfg, err := loadAppRegistriesConfig(app)
		if err != nil {
			lastErr = err
			continue
		}
		for reg, entry := range cfg.Registries {
			if existing, exists := merged.Registries[reg]; !exists {
				merged.Registries[reg] = entry
			} else {
				if existing.Username == "" && entry.Username != "" {
					existing.Username = entry.Username
				}
				if existing.Password == "" && entry.Password != "" {
					existing.Password = entry.Password
				}
				if existing.ContainerAuthFile == "" && entry.ContainerAuthFile != "" {
					existing.ContainerAuthFile = entry.ContainerAuthFile
				}
				merged.Registries[reg] = existing
			}
		}
	}
	if len(merged.Registries) == 0 {
		if lastErr != nil {
			return nil, lastErr
		}
		return nil, fmt.Errorf("no registries config found")
	}
	return merged, nil
}

func readContainerAuth(path, registry string) (authn.Authenticator, error) {
	data, err := os.ReadFile(path) //nolint:gosec // G304: path from local container/registry config files
	if err != nil {
		return nil, err
	}
	var dc dockerConfig
	if err := json.Unmarshal(data, &dc); err != nil {
		return nil, err
	}

	entry, ok := dc.Auths[registry]
	if !ok {
		entry, ok = dc.Auths["https://"+registry]
	}
	if !ok && registry == name.DefaultRegistry {
		entry, ok = dc.Auths["docker.io"]
		if !ok {
			entry, ok = dc.Auths["https://index.docker.io/v1/"]
		}
	}
	if !ok || entry.Auth == "" {
		return nil, nil
	}

	decoded, err := base64.StdEncoding.DecodeString(entry.Auth)
	if err != nil {
		return nil, err
	}

	parts := strings.SplitN(string(decoded), ":", 2)
	if len(parts) != 2 {
		return nil, nil
	}

	return &authn.Basic{Username: parts[0], Password: parts[1]}, nil
}

// sanitizeBinaryName validates a host CLI binary name for use as a single
// config-directory path segment. Empty names, names longer than 64 bytes, names
// starting with '.' or '-', names containing '..', or names with any byte
// outside [a-zA-Z0-9._-] fall back to settings.CliBinaryName.
func sanitizeBinaryName(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || len(trimmed) > 64 {
		return settings.CliBinaryName
	}
	if trimmed[0] == '.' || trimmed[0] == '-' {
		return settings.CliBinaryName
	}
	if strings.Contains(trimmed, "..") || strings.ContainsAny(trimmed, `/\`) {
		return settings.CliBinaryName
	}
	for i := 0; i < len(trimmed); i++ {
		c := trimmed[i]
		isAlphaNum := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
		if !isAlphaNum && c != '.' && c != '_' && c != '-' {
			return settings.CliBinaryName
		}
	}
	return trimmed
}

func candidateConfigApps(binaryName string) []string {
	app := sanitizeBinaryName(binaryName)
	if app == settings.CliBinaryName {
		return []string{settings.CliBinaryName}
	}
	return []string{app, settings.CliBinaryName}
}

func configPath(appName, filename string) string {
	if filename == "" || filepath.Base(filename) != filename || filename == "." || filename == ".." {
		return ""
	}
	app := sanitizeBinaryName(appName)
	base := filepath.Clean(paths.ConfigDirFor(app))
	if base == "" || base == "." {
		return ""
	}
	full := filepath.Join(base, filename)
	if !strings.HasPrefix(full, base+string(filepath.Separator)) {
		return ""
	}
	return full
}

func scafctlAuthFilePaths() []string {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil
	}
	result := []string{
		filepath.Join(home, ".config", "containers", "auth.json"),
	}
	if xdg := os.Getenv("XDG_RUNTIME_DIR"); xdg != "" {
		result = append(result, filepath.Join(xdg, "containers", "auth.json"))
	}
	return result
}

// --- host config: resolve registry -> auth handler from config.Config / config.yaml ---

type registryHandlerMapping struct {
	Handler  string
	Username string
}

type hostConfig struct {
	Auth struct {
		CustomOAuth2 []customOAuth2Entry `yaml:"customOAuth2"`
	} `yaml:"auth"`
}

type customOAuth2Entry struct {
	Name             string `yaml:"name"`
	Registry         string `yaml:"registry"`
	RegistryUsername string `yaml:"registryUsername"`
	Username         string `yaml:"username"`
}

func lookupRegistryHandler(ctx context.Context, binaryName, registry string, isAPI bool) *registryHandlerMapping {
	if ctx != nil {
		if cfg := config.FromContext(ctx); cfg != nil {
			for _, entry := range cfg.Auth.CustomOAuth2 {
				if entry.Registry == registry && entry.Name != "" {
					u := entry.RegistryUsername
					if entry.Username != "" && !strings.Contains(entry.Username, "://") {
						u = entry.Username
					}
					return &registryHandlerMapping{
						Handler:  entry.Name,
						Username: u,
					}
				}
			}
		}
	}
	if isAPI {
		return nil
	}
	return lookupRegistryHandlerFromDisk(binaryName, registry)
}

func lookupRegistryHandlerFromDisk(binaryName, registry string) *registryHandlerMapping {
	for _, app := range candidateConfigApps(binaryName) {
		cfgPath := configPath(app, "config.yaml")
		if cfgPath == "" {
			continue
		}
		data, err := os.ReadFile(cfgPath) //nolint:gosec // G304: path validated by configPath, not raw user input
		if err != nil {
			continue
		}
		var cfg hostConfig
		if err := yaml.Unmarshal(data, &cfg); err != nil {
			continue
		}
		for _, entry := range cfg.Auth.CustomOAuth2 {
			if entry.Registry == registry && entry.Name != "" {
				u := entry.RegistryUsername
				if entry.Username != "" && !strings.Contains(entry.Username, "://") {
					u = entry.Username
				}
				return &registryHandlerMapping{
					Handler:  entry.Name,
					Username: u,
				}
			}
		}
	}
	return nil
}

// --- helpers ---

func detectAuthHandler(registry string) (string, bool) {
	return detectAuthHandlerForMode(registry, false)
}

func detectAuthHandlerForMode(registry string, isAPI bool) (string, bool) {
	if h, ok := registryAuthHandlers[registry]; ok {
		return h, true
	}
	for suffix, handler := range registryAuthHandlers {
		if handler != "" && strings.HasSuffix(registry, "."+suffix) {
			return handler, true
		}
	}
	if !isAPI && isOpenShiftRegistryHost(registry) {
		return "openshift", true
	}
	return "", false
}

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

func defaultScopeForHandler(handler string) string {
	switch handler {
	case "github":
		return "read:packages,write:packages"
	case "gcp":
		return "https://www.googleapis.com/auth/cloud-platform"
	default:
		return ""
	}
}

type secretCollectorKey struct{}

type secretCollector struct {
	mu     sync.Mutex
	seen   map[string]struct{}
	values []any
}

func withSecretCollector(ctx context.Context) (context.Context, *secretCollector) {
	sc := &secretCollector{
		seen: make(map[string]struct{}),
	}
	return context.WithValue(ctx, secretCollectorKey{}, sc), sc
}

func secretCollectorFromContext(ctx context.Context) *secretCollector {
	if ctx == nil {
		return nil
	}
	sc, _ := ctx.Value(secretCollectorKey{}).(*secretCollector)
	return sc
}

func (c *secretCollector) add(secret string) {
	if c == nil || secret == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, exists := c.seen[secret]; exists {
		return
	}
	c.seen[secret] = struct{}{}
	c.values = append(c.values, secret)
}

func (c *secretCollector) snapshot() []any {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.values) == 0 {
		return nil
	}
	out := make([]any, len(c.values))
	copy(out, c.values)
	return out
}

func trackSecret(ctx context.Context, secret string) {
	if ctx == nil || secret == "" || spec.IsPlaceholderCredentialResolver(ctx) {
		return
	}
	trackRawSecret(ctx, secret)
	if escaped, ok := marshalJSONStringInner(secret, true); ok && escaped != secret && len(escaped) >= 2 {
		trackRawSecret(ctx, escaped)
	}
	if escaped, ok := marshalJSONStringInner(secret, false); ok && escaped != secret && len(escaped) >= 2 {
		trackRawSecret(ctx, escaped)
	}
}

func trackRawSecret(ctx context.Context, value string) {
	if value == "" {
		return
	}
	if tr := redact.FromContext(ctx); tr != nil {
		tr.Track(value)
	}
	if sc := secretCollectorFromContext(ctx); sc != nil {
		sc.add(value)
	}
	provider.MarkOutputSensitive(ctx, value)
}

func marshalJSONStringInner(s string, escapeHTML bool) (string, bool) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(escapeHTML)
	if err := enc.Encode(s); err != nil {
		return "", false
	}
	encoded := strings.TrimSuffix(buf.String(), "\n")
	if len(encoded) < 2 || encoded[0] != '"' || encoded[len(encoded)-1] != '"' {
		return "", false
	}
	return encoded[1 : len(encoded)-1], true
}

type trackingKeychain struct {
	ctx   context.Context
	inner authn.Keychain
}

func (k *trackingKeychain) Resolve(resource authn.Resource) (authn.Authenticator, error) {
	auth, err := k.inner.Resolve(resource)
	if err != nil || auth == nil || auth == authn.Anonymous {
		return auth, err
	}
	return &trackingAuthenticator{ctx: k.ctx, inner: auth}, nil
}

type trackingAuthenticator struct {
	ctx   context.Context
	inner authn.Authenticator
}

func (a *trackingAuthenticator) Authorization() (*authn.AuthConfig, error) {
	cfg, err := a.inner.Authorization()
	if err != nil || cfg == nil {
		return cfg, err
	}
	trackSecret(a.ctx, cfg.Password)
	trackSecret(a.ctx, cfg.IdentityToken)
	trackSecret(a.ctx, cfg.RegistryToken)
	trackSecret(a.ctx, cfg.Auth)
	if cfg.Password != "" {
		trackSecret(a.ctx, base64.StdEncoding.EncodeToString([]byte(cfg.Username+":"+cfg.Password)))
	}
	return cfg, nil
}

type trackingRoundTripper struct {
	ctx  context.Context
	base http.RoundTripper
}

func newTrackingRoundTripper(ctx context.Context, base http.RoundTripper) http.RoundTripper {
	if base == nil {
		return nil
	}
	return &trackingRoundTripper{ctx: ctx, base: base}
}

func (t *trackingRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	if req != nil {
		for _, authHeader := range req.Header.Values("Authorization") {
			trackAuthorizationHeader(t.ctx, authHeader)
		}
	}
	return t.base.RoundTrip(req)
}

func trackAuthorizationHeader(ctx context.Context, authHeader string) {
	trimmed := strings.TrimSpace(authHeader)
	if trimmed == "" {
		return
	}
	const bearerPrefix = "Bearer "
	if len(trimmed) > len(bearerPrefix) && strings.EqualFold(trimmed[:len(bearerPrefix)], bearerPrefix) {
		if token := strings.TrimSpace(trimmed[len(bearerPrefix):]); token != "" {
			trackSecret(ctx, token)
		}
		return
	}
	const basicPrefix = "Basic "
	if len(trimmed) > len(basicPrefix) && strings.EqualFold(trimmed[:len(basicPrefix)], basicPrefix) {
		encoded := strings.TrimSpace(trimmed[len(basicPrefix):])
		if encoded == "" {
			return
		}
		trackSecret(ctx, encoded)
		decoded, err := base64.StdEncoding.DecodeString(encoded)
		if err != nil {
			decoded, err = base64.RawStdEncoding.DecodeString(encoded)
		}
		if err == nil {
			if _, pass, ok := strings.Cut(string(decoded), ":"); ok && pass != "" {
				trackSecret(ctx, pass)
			}
		}
	}
}

// buildKeychain constructs a multi-keychain with priority:
//  1. Explicit credentials from settings (username/password)
//  2. Host CLI / scafctl credential store (disabled in runmode.API)
//  3. Default Docker/Podman keychain (~/.docker/config.json; disabled in runmode.API)
//  4. In-process host auth token handler (pkg/auth / credential resolver)
func buildKeychain(ctx context.Context, ops Ops, cfg Settings) authn.Keychain {
	isAPI := ctx != nil && runmode.FromContext(ctx) == runmode.API
	var keychains []authn.Keychain

	if cfg.Username != "" && cfg.Password != "" {
		trackSecret(ctx, cfg.Password)
		keychains = append(keychains, newStaticKeychain(ctx, cfg.Registry, cfg.Username, cfg.Password))
	}

	if !isAPI {
		keychains = append(keychains, &scafctlKeychain{
			ctx:        ctx,
			binaryName: cfg.BinaryName,
		})
		keychains = append(keychains, authn.DefaultKeychain)
	}

	if ctx != nil && ops != nil {
		keychains = append(keychains, &hostKeychain{
			ctx:        ctx,
			ops:        ops,
			binaryName: cfg.BinaryName,
			handler:    cfg.AuthHandler,
			scope:      cfg.Scope,
			username:   cfg.Username,
			isAPI:      isAPI,
		})
	}

	if len(keychains) == 0 {
		return authn.NewMultiKeychain()
	}
	return &trackingKeychain{ctx: ctx, inner: authn.NewMultiKeychain(keychains...)}
}

func resolveEffectiveBinaryName(ctx context.Context, configured string) string {
	if strings.TrimSpace(configured) != "" {
		return sanitizeBinaryName(configured)
	}
	if ctx != nil {
		if s, ok := settings.FromContext(ctx); ok && s != nil && strings.TrimSpace(s.BinaryName) != "" {
			return sanitizeBinaryName(s.BinaryName)
		}
		if app := paths.AppNameFromContext(ctx); strings.TrimSpace(app) != "" {
			return sanitizeBinaryName(app)
		}
	}
	if app := paths.AppName(); strings.TrimSpace(app) != "" {
		return sanitizeBinaryName(app)
	}
	return settings.CliBinaryName
}

func (p *OCIProvider) effectiveSettings(ctx context.Context) Settings {
	s := p.settings

	if sdkSettings, ok := sdkprovider.SettingsFromContext(ctx); ok {
		applyRawSettings(&s, sdkSettings)
	}
	if execSettings, ok := provider.ExecutionSettingsFromContext(ctx); ok {
		applyRawSettings(&s, execSettings)
	}

	s.BinaryName = resolveEffectiveBinaryName(ctx, s.BinaryName)
	return s
}

func applyRawSettings(dst *Settings, raw map[string]json.RawMessage) {
	if len(raw) == 0 {
		return
	}
	if nested, ok := raw[ProviderName]; ok && len(nested) > 0 {
		var nestedMap map[string]json.RawMessage
		if err := json.Unmarshal(nested, &nestedMap); err == nil {
			applyFlatRawSettings(dst, nestedMap)
		}
	}
	applyFlatRawSettings(dst, raw)
}

func applyFlatRawSettings(dst *Settings, raw map[string]json.RawMessage) {
	if len(raw) == 0 {
		return
	}
	if v := getSettingString(raw, "binaryName"); v != "" {
		dst.BinaryName = v
	}
	if v := getSettingString(raw, "registry"); v != "" {
		dst.Registry = v
	}
	if v := getSettingString(raw, "username"); v != "" {
		dst.Username = v
	}
	if v := getSettingString(raw, "password"); v != "" {
		dst.Password = v
	}
	if v := getSettingString(raw, "auth_handler"); v != "" {
		dst.AuthHandler = v
	}
	if v := getSettingString(raw, "scope"); v != "" {
		dst.Scope = v
	}
	if b, ok := getSettingBool(raw, "insecure"); ok {
		dst.Insecure = b
	}
}

func getSettingString(rawSettings map[string]json.RawMessage, key string) string {
	raw, ok := rawSettings[key]
	if !ok {
		return ""
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return ""
	}
	return s
}

func getSettingBool(rawSettings map[string]json.RawMessage, key string) (bool, bool) {
	raw, ok := rawSettings[key]
	if !ok {
		return false, false
	}
	var b bool
	if err := json.Unmarshal(raw, &b); err != nil {
		return false, false
	}
	return b, true
}
