// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package mcp

import (
	"bytes"
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/mark3labs/mcp-go/server"
)

const (
	// defaultHTTPReadHeaderTimeout bounds how long a client may take to send
	// request headers on SSE and Streamable HTTP transports without cutting off
	// long-lived SSE response streams.
	defaultHTTPReadHeaderTimeout = 10 * time.Second

	corsAllowedMethods = "GET, POST, DELETE, OPTIONS"
	corsExposedHeaders = "Mcp-Session-Id"
)

var defaultCORSAllowedHeaders = []string{
	"Content-Type",
	"Mcp-Session-Id",
	"Mcp-Protocol-Version",
	"Mcp-Method",
	"Mcp-Name",
	"Last-Event-ID",
	"Authorization",
}

// ErrNonLoopbackBindRequiresAuth is returned by ServeSSE and ServeHTTP when
// binding a non-loopback address without HTTP authentication configured via
// WithHTTPAuthToken or WithHTTPAuthMiddleware.
var ErrNonLoopbackBindRequiresAuth = errors.New("non-loopback bind requires HTTP authentication")

// httpSecurityMode controls per-transport HTTP guard behavior.
type httpSecurityMode struct {
	// isLoopback indicates that the transport is bound to a loopback address.
	// Ignored when detectLoopbackFromConn is true.
	isLoopback bool

	// detectLoopbackFromConn derives loopback status from the request's
	// http.LocalAddrContextKey (used by Handler() where the listen address is
	// owned by the caller). When LocalAddrContextKey is absent (for example in
	// httptest.NewRecorder tests), Origin validation falls back to loopback
	// mode while Host DNS-rebinding checks only run when a loopback local
	// address is observed.
	detectLoopbackFromConn bool
}

type parsedOrigin struct {
	canonical string
	host      string
}

// securedHTTPHandler enforces Host DNS-rebinding validation, Origin and CORS
// controls, optional bearer-token or custom authentication middleware, and
// wildcard CORS suppression on top of an MCP HTTP transport handler.
type securedHTTPHandler struct {
	next               http.Handler
	wellKnownHandler   http.Handler // optional RFC 9728 metadata handler served without auth
	mode               httpSecurityMode
	allowedOrigins     map[string]struct{}
	corsAllowedHeaders string
	authTokenHash      [sha256.Size]byte
	hasAuthToken       bool
	customAuthNext     http.Handler // pre-wrapped next when custom auth middleware is set
	hasCustomAuth      bool
	stripWildcardAllow bool
}

func (s *Server) hasHTTPAuth() bool {
	return s.httpAuthToken != "" || s.httpAuthMiddleware != nil
}

// validateListenAddr parses addr via net.SplitHostPort and rejects non-loopback
// binds with ErrNonLoopbackBindRequiresAuth unless HTTP auth is configured.
func (s *Server) validateListenAddr(addr string) (bool, error) {
	isLoopback, err := isLoopbackListenAddr(addr)
	if err != nil {
		return false, err
	}
	if !isLoopback && !s.hasHTTPAuth() {
		return false, fmt.Errorf(
			"%w: listen address %q is not a loopback address; bind to 127.0.0.1, localhost, or [::1], or configure HTTP authentication",
			ErrNonLoopbackBindRequiresAuth,
			addr,
		)
	}
	return isLoopback, nil
}

func (s *Server) wrapHTTPHandler(next, wellKnownHandler http.Handler, mode httpSecurityMode) http.Handler {
	allowedHeaders := s.corsAllowedHeaders
	if allowedHeaders == "" {
		allowedHeaders = strings.Join(defaultCORSAllowedHeaders, ", ")
	}
	h := &securedHTTPHandler{
		next:               next,
		wellKnownHandler:   wellKnownHandler,
		mode:               mode,
		allowedOrigins:     s.allowedOrigins,
		corsAllowedHeaders: allowedHeaders,
		stripWildcardAllow: true,
	}
	if s.httpAuthToken != "" {
		h.authTokenHash = sha256.Sum256([]byte(s.httpAuthToken))
		h.hasAuthToken = true
	}
	if s.httpAuthMiddleware != nil {
		wrapped := s.httpAuthMiddleware(next)
		if wrapped == nil {
			// Fail closed if a configured authentication middleware returns a
			// nil handler rather than falling through to an unauthenticated next.
			wrapped = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				http.Error(w, "Internal Server Error: authentication middleware misconfigured", http.StatusInternalServerError)
			})
		}
		h.customAuthNext = wrapped
		h.hasCustomAuth = true
	}
	return h
}

func (h *securedHTTPHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	enforceHostLoopback, allowLoopbackOrigin := h.loopbackPolicy(r)

	// 1. DNS-rebinding protection: reject non-loopback Host headers on loopback binds.
	if enforceHostLoopback && !isLoopbackHostHeader(r.Host) {
		http.Error(w, "Forbidden: invalid Host header", http.StatusForbidden)
		return
	}

	// 2. Origin validation and explicit-allowlist CORS handling.
	allowedOrigin, ok := h.validateOrigin(r, allowLoopbackOrigin)
	if !ok {
		http.Error(w, "Forbidden: origin not allowed", http.StatusForbidden)
		return
	}

	// Emit CORS headers only when the request Origin matched an explicitly
	// configured allowed origin.
	if allowedOrigin != "" {
		hdr := w.Header()
		hdr.Add("Vary", "Origin")
		hdr.Set("Access-Control-Allow-Origin", allowedOrigin)
		hdr.Set("Access-Control-Expose-Headers", corsExposedHeaders)

		// Answer CORS preflight requests before auth, as browsers do not send
		// Authorization headers on preflight OPTIONS requests.
		if r.Method == http.MethodOptions && r.Header.Get("Access-Control-Request-Method") != "" {
			hdr.Add("Vary", "Access-Control-Request-Method")
			hdr.Add("Vary", "Access-Control-Request-Headers")
			hdr.Set("Access-Control-Allow-Methods", corsAllowedMethods)
			hdr.Set("Access-Control-Allow-Headers", h.corsAllowedHeaders)
			w.WriteHeader(http.StatusNoContent)
			return
		}
	}

	// 3. Wrap the writer to prevent downstream transports from emitting
	// Access-Control-Allow-Origin: *, while preserving http.Flusher and
	// http.ResponseController via Unwrap.
	targetWriter := w
	if h.stripWildcardAllow {
		targetWriter = wrapCORSSanitizingWriter(w, allowedOrigin)
	}

	// 4. Serve RFC 9728 OAuth Protected Resource Metadata without requiring
	// credentials so clients can discover authorization servers before
	// obtaining a token. Host, Origin, and CORS guards above still apply.
	if h.wellKnownHandler != nil && isProtectedResourceMetadataPath(r.URL.Path) {
		h.wellKnownHandler.ServeHTTP(targetWriter, r)
		return
	}

	// 5. Bearer token authentication (Authorization header only; never query params).
	if h.hasAuthToken && !h.verifyBearerToken(r) {
		w.Header().Set("WWW-Authenticate", "Bearer")
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return
	}

	// 6. Dispatch through custom auth middleware (if configured) or directly to next.
	if h.hasCustomAuth {
		h.customAuthNext.ServeHTTP(targetWriter, r)
		return
	}
	h.next.ServeHTTP(targetWriter, r)
}

func isProtectedResourceMetadataPath(urlPath string) bool {
	return urlPath == server.WellKnownProtectedResourcePath ||
		strings.HasPrefix(urlPath, server.WellKnownProtectedResourcePath+"/")
}

func (h *securedHTTPHandler) loopbackPolicy(r *http.Request) (enforceHostLoopback, allowLoopbackOrigin bool) {
	if !h.mode.detectLoopbackFromConn {
		return h.mode.isLoopback, h.mode.isLoopback
	}
	if localAddr, ok := r.Context().Value(http.LocalAddrContextKey).(net.Addr); ok && localAddr != nil {
		isLoopback := isLoopbackNetAddr(localAddr.String())
		return isLoopback, isLoopback
	}
	// No LocalAddrContextKey (e.g. direct Handler() invocation in unit tests):
	// allow loopback origins by default while skipping Host enforcement until
	// a loopback socket is actually present.
	return false, true
}

// validateOrigin checks the request's Origin header.
// It returns (explicitlyAllowedOrigin, allowed).
// explicitlyAllowedOrigin is non-empty only when the Origin matched an entry
// in h.allowedOrigins (and therefore should receive CORS headers).
func (h *securedHTTPHandler) validateOrigin(r *http.Request, allowLoopbackOrigin bool) (string, bool) {
	origins := r.Header.Values("Origin")
	if len(origins) == 0 {
		// Non-browser CLI and IDE MCP clients do not send an Origin header.
		return "", true
	}
	if len(origins) > 1 {
		return "", false
	}

	rawOrigin := origins[0]
	parsed, ok := parseStrictOrigin(rawOrigin)
	if !ok {
		return "", false
	}

	if len(h.allowedOrigins) > 0 {
		if _, matched := h.allowedOrigins[parsed.canonical]; matched {
			return rawOrigin, true
		}
		return "", false
	}

	if allowLoopbackOrigin && isLoopbackHost(parsed.host) {
		return "", true
	}
	return "", false
}

func (h *securedHTTPHandler) verifyBearerToken(r *http.Request) bool {
	vals := r.Header.Values("Authorization")
	if len(vals) != 1 {
		return false
	}
	scheme, creds, ok := strings.Cut(vals[0], " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") || creds == "" {
		return false
	}
	gotHash := sha256.Sum256([]byte(creds))
	return subtle.ConstantTimeCompare(gotHash[:], h.authTokenHash[:]) == 1
}

// isLoopbackListenAddr parses a TCP listen address via net.SplitHostPort and
// reports whether its host component refers exclusively to a loopback interface.
// Empty hosts (":8080"), wildcard addresses ("0.0.0.0", "::"), and non-loopback
// IPs or hostnames return false.
func isLoopbackListenAddr(addr string) (bool, error) {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return false, fmt.Errorf("invalid listen address %q: %w", addr, err)
	}
	if host == "" {
		return false, nil
	}
	return isLoopbackHost(host), nil
}

// isLoopbackNetAddr reports whether a net.Addr string from
// http.LocalAddrContextKey is a loopback address.
func isLoopbackNetAddr(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		host = strings.Trim(addr, "[]")
	}
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip, err := netip.ParseAddr(host)
	if err != nil {
		return false
	}
	return ip.Unmap().IsLoopback()
}

// isLoopbackHost reports whether a bare hostname or IP literal (without port or
// brackets) is a loopback host (localhost, 127.0.0.0/8, or ::1).
func isLoopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip, err := netip.ParseAddr(host)
	if err != nil {
		return false
	}
	return ip.Zone() == "" && !ip.Is4In6() && ip.IsLoopback()
}

// isLoopbackHostHeader strictly validates an HTTP Host header value and reports
// whether its hostname is a loopback host (localhost, 127.0.0.0/8, or ::1).
func isLoopbackHostHeader(rawHost string) bool {
	if rawHost == "" || strings.TrimSpace(rawHost) != rawHost {
		return false
	}
	if strings.ContainsAny(rawHost, " \t\r\n@/\\?#") {
		return false
	}

	var host string
	if h, port, err := net.SplitHostPort(rawHost); err == nil {
		if !isValidPort(port) {
			return false
		}
		host = h
	} else {
		switch {
		case strings.HasPrefix(rawHost, "[") && strings.HasSuffix(rawHost, "]"):
			host = rawHost[1 : len(rawHost)-1]
			ip, parseErr := netip.ParseAddr(host)
			if parseErr != nil || !ip.Is6() || ip.Zone() != "" {
				return false
			}
		case strings.Contains(rawHost, ":"):
			// Unbracketed IPv6 or malformed host:port (e.g. "localhost:").
			return false
		default:
			host = rawHost
		}
	}

	return isLoopbackHost(host)
}

// parseStrictOrigin parses and canonicalizes an HTTP Origin header value.
// It accepts only strict http/https origins with a valid host and optional
// port, rejecting opaque "null", userinfo, paths, queries, and fragments.
func parseStrictOrigin(raw string) (parsedOrigin, bool) {
	if raw == "" || strings.TrimSpace(raw) != raw {
		return parsedOrigin{}, false
	}
	if strings.EqualFold(raw, "null") {
		return parsedOrigin{}, false
	}
	if strings.ContainsAny(raw, " \t\r\n@\\?#") {
		return parsedOrigin{}, false
	}

	u, err := url.Parse(raw)
	if err != nil {
		return parsedOrigin{}, false
	}

	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return parsedOrigin{}, false
	}
	if u.Opaque != "" || u.User != nil || u.Path != "" || u.RawPath != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.RawFragment != "" || u.Host == "" {
		return parsedOrigin{}, false
	}

	// Verify exact "scheme://host[:port]" structure so no trailing slashes,
	// extra slashes, or unparsed suffixes slip through url.Parse.
	prefix := scheme + "://"
	if len(raw) <= len(prefix) || !strings.EqualFold(raw[:len(prefix)], prefix) || raw[len(prefix):] != u.Host {
		return parsedOrigin{}, false
	}

	host, canonicalHost, port, ok := parseOriginHostPort(u.Host)
	if !ok {
		return parsedOrigin{}, false
	}
	// Normalize scheme-default ports out of the canonical origin key so an
	// explicit ":443" (https) or ":80" (http) matches browser Origin headers,
	// which omit default ports per RFC 6454.
	if (scheme == "http" && port == "80") || (scheme == "https" && port == "443") {
		port = ""
	}

	canonical := scheme + "://" + canonicalHost
	if port != "" {
		canonical += ":" + port
	}
	return parsedOrigin{
		canonical: canonical,
		host:      host,
	}, true
}

func parseOriginHostPort(rawHostPort string) (host, canonicalHost, port string, ok bool) {
	if strings.HasPrefix(rawHostPort, "[") {
		if strings.HasSuffix(rawHostPort, "]") {
			host = rawHostPort[1 : len(rawHostPort)-1]
		} else {
			h, p, err := net.SplitHostPort(rawHostPort)
			if err != nil || !isValidPort(p) {
				return "", "", "", false
			}
			host = h
			port = p
		}
		ip, err := netip.ParseAddr(host)
		if err != nil || !ip.Is6() || ip.Zone() != "" {
			return "", "", "", false
		}
		return ip.String(), "[" + ip.String() + "]", port, true
	}

	if strings.Contains(rawHostPort, ":") {
		h, p, err := net.SplitHostPort(rawHostPort)
		if err != nil || !isValidPort(p) {
			return "", "", "", false
		}
		host = h
		port = p
	} else {
		host = rawHostPort
	}

	if host == "" || strings.ContainsAny(host, ":[]%/\\") {
		return "", "", "", false
	}

	if ip, err := netip.ParseAddr(host); err == nil {
		if !ip.Is4() || ip.Zone() != "" {
			return "", "", "", false
		}
		return ip.String(), ip.String(), port, true
	}

	if !isValidOriginHostname(host) {
		return "", "", "", false
	}
	lower := strings.ToLower(host)
	return lower, lower, port, true
}

func isValidOriginHostname(host string) bool {
	if len(host) == 0 || len(host) > 253 {
		return false
	}
	if strings.HasPrefix(host, ".") || strings.HasSuffix(host, ".") {
		return false
	}
	for label := range strings.SplitSeq(host, ".") {
		if len(label) == 0 || len(label) > 63 {
			return false
		}
		if label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for i := range len(label) {
			ch := label[i]
			isAlpha := (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z')
			isDigit := ch >= '0' && ch <= '9'
			if !isAlpha && !isDigit && ch != '-' {
				return false
			}
		}
	}
	return true
}

func isValidPort(port string) bool {
	if port == "" || len(port) > 5 || port[0] == '0' {
		return false
	}
	for i := range len(port) {
		if port[i] < '0' || port[i] > '9' {
			return false
		}
	}
	n, err := strconv.Atoi(port)
	return err == nil && n >= 1 && n <= 65535
}

func normalizeAllowedOrigins(origins []string) (map[string]struct{}, error) {
	if len(origins) == 0 {
		return nil, nil
	}
	normalized := make(map[string]struct{}, len(origins))
	for _, raw := range origins {
		parsed, ok := parseStrictOrigin(raw)
		if !ok {
			return nil, fmt.Errorf("invalid allowed origin %q: must be an http or https origin without path, query, or fragment", raw)
		}
		normalized[parsed.canonical] = struct{}{}
	}
	return normalized, nil
}

func normalizeCORSAllowedHeaders(extra []string) (string, error) {
	headers := make([]string, 0, len(defaultCORSAllowedHeaders)+len(extra))
	seen := make(map[string]struct{}, len(defaultCORSAllowedHeaders)+len(extra))
	for _, h := range defaultCORSAllowedHeaders {
		headers = append(headers, h)
		seen[strings.ToLower(h)] = struct{}{}
	}
	for _, raw := range extra {
		if !isValidHTTPHeaderName(raw) {
			return "", fmt.Errorf("invalid CORS allowed header %q: must be a non-empty HTTP header token", raw)
		}
		key := strings.ToLower(raw)
		if _, exists := seen[key]; exists {
			continue
		}
		seen[key] = struct{}{}
		headers = append(headers, raw)
	}
	return strings.Join(headers, ", "), nil
}

// isValidHTTPHeaderName checks that name is a non-empty RFC 9110 token (tchar).
func isValidHTTPHeaderName(name string) bool {
	if name == "" {
		return false
	}
	for i := range len(name) {
		ch := name[i]
		isAlpha := (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z')
		isDigit := ch >= '0' && ch <= '9'
		if isAlpha || isDigit {
			continue
		}
		switch ch {
		case '!', '#', '$', '%', '&', '\'', '*', '+', '-', '.', '^', '_', '`', '|', '~':
			continue
		default:
			return false
		}
	}
	return true
}

// metadataProbeWriter is a non-flushing ResponseWriter used to delegate RFC
// 9728 OAuth Protected Resource Metadata requests to StreamableHTTPServer
// without allowing unconfigured well-known paths to upgrade into SSE streams.
type metadataProbeWriter struct {
	header http.Header
	body   bytes.Buffer
	status int
}

func (p *metadataProbeWriter) Header() http.Header { return p.header }
func (p *metadataProbeWriter) WriteHeader(code int) {
	if p.status == 0 {
		p.status = code
	}
}

func (p *metadataProbeWriter) Write(b []byte) (int, error) {
	if p.status == 0 {
		p.status = http.StatusOK
	}
	return p.body.Write(b)
}

// wellKnownMetadataHandler serves RFC 9728 Protected Resource Metadata when
// configured on transport via server.WithProtectedResourceMetadata, and
// returns 404 Not Found otherwise without falling through to MCP RPC handling.
func wellKnownMetadataHandler(transport http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead && r.Method != http.MethodOptions {
			probe := &metadataProbeWriter{header: make(http.Header)}
			probeReq := r.Clone(r.Context())
			probeReq.Method = http.MethodHead
			transport.ServeHTTP(probe, probeReq)
			if probe.header.Get("Cache-Control") != "no-store" {
				http.NotFound(w, r)
				return
			}
			transport.ServeHTTP(w, r)
			return
		}

		probe := &metadataProbeWriter{header: make(http.Header)}
		transport.ServeHTTP(probe, r)
		if probe.header.Get("Cache-Control") != "no-store" && (r.Method != http.MethodOptions || probe.status != http.StatusNoContent) {
			http.NotFound(w, r)
			return
		}

		for k, vals := range probe.header {
			if strings.HasPrefix(strings.ToLower(k), "access-control-allow-") {
				continue
			}
			for _, v := range vals {
				w.Header().Add(k, v)
			}
		}
		if probe.status == 0 {
			probe.status = http.StatusOK
		}
		w.WriteHeader(probe.status)
		_, _ = w.Write(probe.body.Bytes())
	})
}

// corsSanitizingResponseWriter strips wildcard Access-Control-Allow-Origin: *
// headers set by downstream handlers (such as mcp-go's SSEServer.handleSSE
// when its internal CORS config is disabled) before headers are committed.
type corsSanitizingResponseWriter struct {
	w             http.ResponseWriter
	allowedOrigin string
	wroteHeader   bool
}

func (rw *corsSanitizingResponseWriter) Header() http.Header {
	return rw.w.Header()
}

func (rw *corsSanitizingResponseWriter) sanitizeCORS() {
	if rw.wroteHeader {
		return
	}
	if rw.allowedOrigin != "" {
		rw.w.Header().Set("Access-Control-Allow-Origin", rw.allowedOrigin)
	} else {
		rw.w.Header().Del("Access-Control-Allow-Origin")
	}
}

func (rw *corsSanitizingResponseWriter) WriteHeader(statusCode int) {
	if !rw.wroteHeader {
		rw.sanitizeCORS()
		rw.wroteHeader = true
	}
	rw.w.WriteHeader(statusCode)
}

func (rw *corsSanitizingResponseWriter) Write(p []byte) (int, error) {
	if !rw.wroteHeader {
		rw.sanitizeCORS()
		rw.wroteHeader = true
	}
	return rw.w.Write(p)
}

// Unwrap exposes the underlying ResponseWriter for http.ResponseController.
func (rw *corsSanitizingResponseWriter) Unwrap() http.ResponseWriter {
	return rw.w
}

// flushingCORSSanitizingResponseWriter preserves the http.Flusher interface so
// SSE streaming and direct w.(http.Flusher) assertions succeed.
type flushingCORSSanitizingResponseWriter struct {
	corsSanitizingResponseWriter
	flusher http.Flusher
}

func (rw *flushingCORSSanitizingResponseWriter) Flush() {
	if !rw.wroteHeader {
		rw.sanitizeCORS()
		rw.wroteHeader = true
	}
	rw.flusher.Flush()
}

func wrapCORSSanitizingWriter(w http.ResponseWriter, allowedOrigin string) http.ResponseWriter {
	base := corsSanitizingResponseWriter{
		w:             w,
		allowedOrigin: allowedOrigin,
	}
	if flusher, ok := w.(http.Flusher); ok {
		return &flushingCORSSanitizingResponseWriter{
			corsSanitizingResponseWriter: base,
			flusher:                      flusher,
		}
	}
	return &base
}
