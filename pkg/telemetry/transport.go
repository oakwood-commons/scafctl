// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package telemetry

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/net/http/httpproxy"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/oakwood-commons/scafctl/pkg/auth"
	"github.com/oakwood-commons/scafctl/pkg/settings"
)

// Protocol identifiers for OTLP export.
const (
	// ProtocolGRPC selects OTLP over gRPC.
	ProtocolGRPC = settings.OTelProtocolGRPC

	// ProtocolHTTPProtobuf selects OTLP over HTTP with binary protobuf payloads.
	ProtocolHTTPProtobuf = settings.OTelProtocolHTTPProtobuf
)

// NormalizedEndpoint holds a parsed OTLP collector target separated into the
// components expected by go.opentelemetry.io/otel/exporters/otlp/* options.
type NormalizedEndpoint struct {
	HostPort string
	BasePath string
	Insecure bool
}

// TokenSupplier returns a bearer token using cached, non-interactive credentials
// only, or ("", nil) when no valid token is available.
type TokenSupplier func(ctx context.Context) (string, error)

// TokenHolder holds an atomically-bound TokenSupplier so telemetry exporters
// initialized early in CLI startup can lazily inject bearer tokens once the
// auth registry has been constructed.
type TokenHolder struct {
	fn atomic.Pointer[TokenSupplier]
}

// NewTokenHolder creates an empty TokenHolder.
func NewTokenHolder() *TokenHolder {
	return &TokenHolder{}
}

// Set binds fn as the active non-interactive token supplier. Passing nil clears
// any previously bound supplier.
func (h *TokenHolder) Set(fn TokenSupplier) {
	if h == nil {
		return
	}
	if fn == nil {
		h.fn.Store(nil)
		return
	}
	h.fn.Store(&fn)
}

// Token queries the bound supplier within DefaultOTelAuthTokenTimeout, returning
// an empty string on timeout, unauthenticated state, or header-unsafe characters.
func (h *TokenHolder) Token(ctx context.Context) string {
	if h == nil {
		return ""
	}
	ptr := h.fn.Load()
	if ptr == nil || *ptr == nil {
		return ""
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if ctx.Err() != nil {
		return ""
	}
	tCtx, cancel := context.WithTimeout(ctx, settings.DefaultOTelAuthTokenTimeout)
	defer cancel()

	tok, err := (*ptr)(tCtx)
	if err != nil || tok == "" || !isSafeHeaderValue(tok) {
		return ""
	}
	return tok
}

// NewAuthRegistryTokenSupplier builds a non-interactive TokenSupplier backed by
// already-registered or locally-cached handlers in reg. It intentionally uses
// HasContext + GetRegistered rather than GetContext so cold-start remote plugin
// downloads are never triggered by background telemetry export.
func NewAuthRegistryTokenSupplier(baseCtx context.Context, reg *auth.Registry, providerSelector, scope string) TokenSupplier {
	providerSelector = strings.TrimSpace(providerSelector)
	if reg == nil || providerSelector == "" {
		return nil
	}
	if baseCtx == nil {
		baseCtx = context.Background()
	}

	handlerName := providerSelector
	var explicitProfile string
	hasExplicitProfile := false
	if strings.Contains(providerSelector, auth.ProfileSeparator) {
		handlerName, explicitProfile = auth.ParseProfileKey(providerSelector)
		hasExplicitProfile = true
	}

	return func(reqCtx context.Context) (string, error) {
		if reqCtx != nil && reqCtx.Err() != nil {
			return "", reqCtx.Err()
		}

		timeout := settings.DefaultOTelAuthTokenTimeout
		if reqCtx != nil {
			if dl, ok := reqCtx.Deadline(); ok {
				if rem := time.Until(dl); rem > 0 && rem < timeout {
					timeout = rem
				}
			}
		}

		// Detach parent cancellation so SIGINT on the root CLI context does not
		// pre-cancel final flush token lookups while preserving context values.
		callBase := context.WithoutCancel(baseCtx)
		if hasExplicitProfile {
			if explicitProfile != "" {
				if err := auth.ValidateProfileName(explicitProfile); err != nil {
					return "", nil //nolint:nilerr // non-interactive telemetry drops invalid profile silently
				}
			}
			callBase = auth.WithProfileResolved(auth.WithProfile(callBase, explicitProfile))
		} else {
			callBase = auth.ResetProfileResolution(callBase)
		}

		callCtx, cancel := context.WithTimeout(callBase, timeout)
		defer cancel()
		if reqCtx != nil {
			stop := context.AfterFunc(reqCtx, cancel)
			defer stop()
		}

		// Trigger local-cache discovery (no network I/O) before reading reg.
		_ = reg.HasContext(callCtx, handlerName)
		handler, ok := reg.GetRegistered(handlerName)
		if !ok || handler == nil {
			return "", nil
		}

		tok, err := handler.GetToken(callCtx, auth.TokenOptions{Scope: scope})
		if err != nil || tok == nil || tok.AccessToken == "" {
			return "", nil //nolint:nilerr // telemetry never surfaces auth errors to CLI users
		}
		return tok.AccessToken, nil
	}
}

// IsDisabled reports whether telemetry export is disabled by explicit config
// (enabled == false) or standard opt-out environment variables:
//   - OTEL_SDK_DISABLED=true (or 1)
//   - DO_NOT_TRACK set to any non-empty value other than "0" or "false"
//   - <PREFIX>_TELEMETRY_DISABLED=true (or 1)
func IsDisabled(enabled *bool, envPrefix string) bool {
	if enabled != nil && !*enabled {
		return true
	}
	if isEnvTrue("OTEL_SDK_DISABLED") {
		return true
	}
	if dnt := strings.TrimSpace(os.Getenv("DO_NOT_TRACK")); dnt != "" && dnt != "0" && !strings.EqualFold(dnt, "false") {
		return true
	}
	prefix := settings.SafeEnvPrefix(envPrefix)
	if prefix == "" {
		prefix = settings.SafeEnvPrefix(settings.CliBinaryName)
	}
	if isEnvTrue(prefix + "_TELEMETRY_DISABLED") {
		return true
	}
	return false
}

func isEnvTrue(key string) bool {
	v := strings.TrimSpace(os.Getenv(key))
	return strings.EqualFold(v, "true") || v == "1"
}

// ResolveProtocol returns the effective OTLP transport protocol using precedence:
// explicit > OTEL_EXPORTER_OTLP_PROTOCOL > ProtocolGRPC.
func ResolveProtocol(explicit string) (string, error) {
	p := strings.TrimSpace(explicit)
	if p == "" {
		p = strings.TrimSpace(os.Getenv("OTEL_EXPORTER_OTLP_PROTOCOL"))
	}
	if p == "" {
		return ProtocolGRPC, nil
	}
	switch p {
	case ProtocolGRPC, ProtocolHTTPProtobuf:
		return p, nil
	default:
		return "", fmt.Errorf("unsupported telemetry protocol %q (valid: %s, %s)", p, ProtocolGRPC, ProtocolHTTPProtobuf)
	}
}

// NormalizeEndpoint parses a raw OTLP endpoint ("host:port" or "http(s)://host[:port][/path]")
// into host[:port], optional escaped base URL path, and TLS mode.
func NormalizeEndpoint(raw string, explicitInsecure bool) (NormalizedEndpoint, error) {
	return normalizeEndpoint(raw, explicitInsecure, false)
}

func normalizeEndpoint(raw string, explicitInsecure, explicitInsecureSet bool) (NormalizedEndpoint, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return NormalizedEndpoint{}, nil
	}

	if strings.Contains(trimmed, "://") {
		u, err := url.Parse(trimmed)
		if err != nil {
			return NormalizedEndpoint{}, errors.New("invalid telemetry endpoint URL")
		}
		scheme := strings.ToLower(u.Scheme)
		if scheme != "http" && scheme != "https" {
			return NormalizedEndpoint{}, fmt.Errorf("unsupported scheme %q in telemetry endpoint (expected http or https)", u.Scheme)
		}
		if u.User != nil {
			return NormalizedEndpoint{}, errors.New("telemetry endpoint must not contain userinfo")
		}
		if u.Host == "" {
			return NormalizedEndpoint{}, errors.New("telemetry endpoint is missing host")
		}
		// Explicit https:// preserves TLS over ambient OTEL_EXPORTER_OTLP_INSECURE;
		// only http:// or an explicit insecure=true override disables TLS.
		insecure := scheme == "http" || explicitInsecure
		basePath := strings.TrimRight(u.EscapedPath(), "/")
		return NormalizedEndpoint{
			HostPort: u.Host,
			BasePath: basePath,
			Insecure: insecure,
		}, nil
	}

	if strings.ContainsAny(trimmed, "/?#@\\") {
		return NormalizedEndpoint{}, errors.New("bare telemetry endpoint must not contain userinfo, path, or query components without http(s):// scheme")
	}
	insecure := explicitInsecure
	if !explicitInsecureSet {
		insecure = insecure || isEnvTrue("OTEL_EXPORTER_OTLP_INSECURE")
	}
	return NormalizedEndpoint{
		HostPort: trimmed,
		Insecure: insecure,
	}, nil
}

func signalURLPath(escapedBasePath, suffix string) string {
	trimmed := strings.TrimRight(escapedBasePath, "/")
	if trimmed == "" {
		return suffix
	}
	if !strings.HasPrefix(trimmed, "/") {
		trimmed = "/" + trimmed
	}
	return trimmed + suffix
}

// ParseHeadersEnv parses an OTEL_EXPORTER_OTLP_HEADERS value ("k1=v1,k2=v2"
// with optional URL percent-encoding) into canonicalized HTTP header pairs.
func ParseHeadersEnv(raw string) (map[string]string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, nil
	}
	out := make(map[string]string)
	for _, entry := range strings.Split(trimmed, ",") {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		kRaw, vRaw, ok := strings.Cut(entry, "=")
		if !ok {
			return nil, errors.New("malformed header entry in OTEL_EXPORTER_OTLP_HEADERS (expected key=value)")
		}
		k, kErr := url.PathUnescape(strings.TrimSpace(kRaw))
		if kErr != nil {
			return nil, errors.New("invalid percent-encoding in header key in OTEL_EXPORTER_OTLP_HEADERS")
		}
		v, vErr := url.PathUnescape(strings.TrimSpace(vRaw))
		if vErr != nil {
			return nil, fmt.Errorf("invalid percent-encoding in header value for %q", strings.TrimSpace(k))
		}
		k = strings.TrimSpace(k)
		if k == "" || !isValidHeaderName(k) {
			return nil, fmt.Errorf("invalid HTTP header name %q", k)
		}
		if !isSafeHeaderValue(v) {
			return nil, fmt.Errorf("header %q value contains unsafe control characters", k)
		}
		out[http.CanonicalHeaderKey(k)] = v
	}
	return out, nil
}

func mergeTelemetryHeaders(cfgHeaders map[string]string) (map[string]string, error) {
	envHeaders, err := ParseHeadersEnv(os.Getenv("OTEL_EXPORTER_OTLP_HEADERS"))
	if err != nil {
		return nil, err
	}
	if len(cfgHeaders) == 0 && len(envHeaders) == 0 {
		return nil, nil
	}
	merged := make(map[string]string)
	for k, v := range cfgHeaders {
		ck := strings.TrimSpace(k)
		if ck == "" || !isValidHeaderName(ck) {
			return nil, fmt.Errorf("invalid telemetry header name %q", k)
		}
		if !isSafeHeaderValue(v) {
			return nil, fmt.Errorf("telemetry header %q value contains unsafe control characters", k)
		}
		merged[http.CanonicalHeaderKey(ck)] = v
	}
	// OTEL_EXPORTER_OTLP_HEADERS overrides matching config header keys.
	for k, v := range envHeaders {
		merged[http.CanonicalHeaderKey(k)] = v
	}
	return merged, nil
}

func isValidHeaderName(name string) bool {
	if name == "" || len(name) > 256 {
		return false
	}
	for i := range len(name) {
		c := name[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') {
			continue
		}
		switch c {
		case '!', '#', '$', '%', '&', '\'', '*', '+', '-', '.', '^', '_', '`', '|', '~':
			continue
		default:
			return false
		}
	}
	return true
}

func isSafeHeaderValue(v string) bool {
	if len(v) > 8192 || !utf8.ValidString(v) {
		return false
	}
	for _, r := range v {
		if (r < 0x20 && r != '\t') || r == 0x7f || (r != '\t' && unicode.IsControl(r)) {
			return false
		}
	}
	return true
}

// loadCustomTLSConfig builds a *tls.Config rooted in the system cert pool plus
// any configured CAFile (or OTEL_EXPORTER_OTLP_CERTIFICATE) and inline CACert.
// Returns (nil, nil) when no custom CA material is configured.
func loadCustomTLSConfig(caFile, caCert string) (*tls.Config, error) {
	resolvedFile := strings.TrimSpace(caFile)
	if resolvedFile == "" {
		resolvedFile = strings.TrimSpace(os.Getenv("OTEL_EXPORTER_OTLP_CERTIFICATE"))
	}
	inlinePEM := strings.TrimSpace(caCert)
	if resolvedFile == "" && inlinePEM == "" {
		return nil, nil
	}

	pool, err := x509.SystemCertPool()
	if err != nil || pool == nil {
		pool = x509.NewCertPool()
	}

	if resolvedFile != "" {
		pemBytes, readErr := readCAFileBounded(resolvedFile)
		if readErr != nil {
			return nil, readErr
		}
		if !pool.AppendCertsFromPEM(pemBytes) {
			return nil, fmt.Errorf("telemetry CA file %q contains no valid PEM certificates", resolvedFile)
		}
	}

	if inlinePEM != "" {
		if !pool.AppendCertsFromPEM([]byte(inlinePEM)) {
			return nil, errors.New("telemetry caCert contains no valid PEM certificates")
		}
	}

	return &tls.Config{
		RootCAs:    pool,
		MinVersion: tls.VersionTLS12,
	}, nil
}

func readCAFileBounded(rawPath string) ([]byte, error) {
	if strings.ContainsRune(rawPath, 0) {
		return nil, errors.New("telemetry CA file path must not contain NUL bytes")
	}
	expanded := rawPath
	if expanded == "~" || strings.HasPrefix(expanded, "~/") || strings.HasPrefix(expanded, `~\`) {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			if expanded == "~" {
				expanded = home
			} else {
				expanded = filepath.Join(home, expanded[2:])
			}
		}
	}
	absPath, err := filepath.Abs(filepath.Clean(expanded))
	if err != nil {
		return nil, fmt.Errorf("resolving telemetry CA file path %q: %w", rawPath, err)
	}

	resolvedPath, err := filepath.EvalSymlinks(absPath)
	if err != nil {
		return nil, fmt.Errorf("resolving telemetry CA file %q: %w", rawPath, err)
	}

	root, err := os.OpenRoot(filepath.Dir(resolvedPath))
	if err != nil {
		return nil, fmt.Errorf("opening telemetry CA directory for %q: %w", rawPath, err)
	}
	defer func() { _ = root.Close() }()

	f, err := root.Open(filepath.Base(resolvedPath))
	if err != nil {
		return nil, fmt.Errorf("opening telemetry CA file %q: %w", rawPath, err)
	}
	defer func() { _ = f.Close() }()

	fi, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("stat telemetry CA file %q: %w", rawPath, err)
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("telemetry CA file %q must be a regular file", rawPath)
	}

	data, err := io.ReadAll(io.LimitReader(f, settings.MaxOTelCAFileBytes+1))
	if err != nil {
		return nil, fmt.Errorf("reading telemetry CA file %q: %w", rawPath, err)
	}
	if len(data) > settings.MaxOTelCAFileBytes {
		return nil, fmt.Errorf("telemetry CA file %q exceeds maximum size of %d bytes", rawPath, settings.MaxOTelCAFileBytes)
	}
	return data, nil
}

func resolveExportTimeout() time.Duration {
	if raw := strings.TrimSpace(os.Getenv("OTEL_EXPORTER_OTLP_TIMEOUT")); raw != "" {
		if ms, err := strconv.ParseInt(raw, 10, 64); err == nil && ms > 0 {
			return time.Duration(ms) * time.Millisecond
		}
		if d, err := time.ParseDuration(raw); err == nil && d > 0 {
			return d
		}
	}
	return settings.DefaultOTelExportTimeout
}

// buildOTLPHTTPClient constructs a dedicated *http.Client for OTLP/HTTP export
// cloned from http.DefaultTransport (preserving HTTPS_PROXY / HTTP_PROXY /
// NO_PROXY without wrapping OTel metrics or blocking loopback/RFC1918 collectors),
// plus a cleanup function that aborts any stranded in-flight export requests and
// closes idle sockets.
func buildOTLPHTTPClient(insecure bool, tlsCfg *tls.Config, headers map[string]string, tokenHolder *TokenHolder) (*http.Client, func()) {
	var baseTransport *http.Transport
	if dt, ok := http.DefaultTransport.(*http.Transport); ok && dt != nil {
		baseTransport = dt.Clone()
	} else {
		baseTransport = &http.Transport{}
	}
	// Evaluate proxy environment per client construction rather than relying on
	// net/http's process-global sync.Once cache, so in-process embedder callers
	// and tests observe current HTTPS_PROXY / HTTP_PROXY / NO_PROXY settings.
	proxyFn := httpproxy.FromEnvironment().ProxyFunc()
	baseTransport.Proxy = func(req *http.Request) (*url.URL, error) {
		if req == nil || req.URL == nil {
			return nil, nil
		}
		return proxyFn(req.URL)
	}
	if !insecure && tlsCfg != nil {
		baseTransport.TLSClientConfig = tlsCfg
	}

	stopCtx, stopCancel := context.WithCancel(context.Background())
	rt := &telemetryRoundTripper{
		base:        baseTransport,
		insecure:    insecure,
		headers:     headers,
		tokenHolder: tokenHolder,
		stopCtx:     stopCtx,
	}

	client := &http.Client{
		Transport: rt,
		Timeout:   resolveExportTimeout(),
		// Never follow HTTP redirects so static collector headers and OAuth
		// bearer tokens cannot be exfiltrated across origins or downgraded.
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}

	cleanup := func() {
		stopCancel()
		baseTransport.CloseIdleConnections()
	}
	return client, cleanup
}

type telemetryRoundTripper struct {
	base        *http.Transport
	insecure    bool
	headers     map[string]string
	tokenHolder *TokenHolder
	stopCtx     context.Context
}

type resolvedBearerTokenKey struct{}

var errNoCachedTelemetryToken = errors.New("no cached telemetry token available")

func withResolvedBearerToken(ctx context.Context, tok string) context.Context {
	return context.WithValue(ctx, resolvedBearerTokenKey{}, tok)
}

func resolvedBearerTokenFromContext(ctx context.Context) (string, bool) {
	if ctx == nil {
		return "", false
	}
	tok, ok := ctx.Value(resolvedBearerTokenKey{}).(string)
	return tok, ok && tok != ""
}

type cancelOnCloseBody struct {
	io.ReadCloser
	onClose func()
}

func (b *cancelOnCloseBody) Close() error {
	err := b.ReadCloser.Close()
	b.onClose()
	return err
}

func (rt *telemetryRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	if rt.stopCtx != nil && rt.stopCtx.Err() != nil {
		return nil, rt.stopCtx.Err()
	}
	if !rt.insecure && (req.URL == nil || !strings.EqualFold(req.URL.Scheme, "https")) {
		return nil, errors.New("refusing to export telemetry over non-HTTPS scheme when insecure mode is disabled")
	}

	reqCtx := req.Context()
	cleanupReq := func() {}
	if rt.stopCtx != nil {
		var reqCancel context.CancelFunc
		reqCtx, reqCancel = context.WithCancel(reqCtx)
		stop := context.AfterFunc(rt.stopCtx, reqCancel)
		var once sync.Once
		cleanupReq = func() {
			once.Do(func() {
				stop()
				reqCancel()
			})
		}
	}

	outReq := req.Clone(reqCtx)
	for k, v := range rt.headers {
		if outReq.Header.Get(k) == "" {
			outReq.Header.Set(k, v)
		}
	}
	if rt.tokenHolder != nil && outReq.Header.Get("Authorization") == "" {
		tok, ok := resolvedBearerTokenFromContext(outReq.Context())
		if !ok {
			tok = rt.tokenHolder.Token(outReq.Context())
		}
		if tok == "" {
			cleanupReq()
			return nil, errNoCachedTelemetryToken
		}
		outReq.Header.Set("Authorization", "Bearer "+tok)
	}
	resp, err := rt.base.RoundTrip(outReq)
	if err != nil {
		cleanupReq()
		return nil, err
	}
	if resp == nil || resp.Body == nil || resp.Body == http.NoBody {
		cleanupReq()
		return resp, nil
	}
	resp.Body = &cancelOnCloseBody{
		ReadCloser: resp.Body,
		onClose:    cleanupReq,
	}
	return resp, nil
}

func (rt *telemetryRoundTripper) CloseIdleConnections() {
	if rt.base != nil {
		rt.base.CloseIdleConnections()
	}
}

type grpcBearerCreds struct {
	holder   *TokenHolder
	insecure bool
}

func (c *grpcBearerCreds) GetRequestMetadata(ctx context.Context, _ ...string) (map[string]string, error) {
	if c == nil || c.holder == nil {
		return nil, status.Error(codes.Unauthenticated, errNoCachedTelemetryToken.Error())
	}
	tok, ok := resolvedBearerTokenFromContext(ctx)
	if !ok {
		tok = c.holder.Token(ctx)
	}
	if tok == "" {
		return nil, status.Error(codes.Unauthenticated, errNoCachedTelemetryToken.Error())
	}
	return map[string]string{"authorization": "Bearer " + tok}, nil
}

func (c *grpcBearerCreds) RequireTransportSecurity() bool {
	return c == nil || !c.insecure
}
