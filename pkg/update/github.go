// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package update

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"

	"golang.org/x/term"

	"github.com/oakwood-commons/scafctl/pkg/auth"
	"github.com/oakwood-commons/scafctl/pkg/auth/loginui"
	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/httpc"
	"github.com/oakwood-commons/scafctl/pkg/secrets"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/input"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
)

const (
	githubAPIVersionHeader = "2022-11-28"
	githubJSONAccept       = "application/vnd.github+json"
	githubOctetAccept      = "application/octet-stream"
	githubReleasesPerPage  = 100
	maxGitHubReleasePages  = 3
	maxLatestSearchPages   = 10
	ghCLITokenTimeout      = 2 * time.Second
)

// AuthPromptFunc prompts the user on stderr when authentication is required
// and missing, runs interactive login against handler, and returns a fresh
// access token. Implementations must never write to stdout.
type AuthPromptFunc func(ctx context.Context, handler auth.Handler, owner, repo string) (string, error)

// GitHubOption configures a GitHubBackend instance.
type GitHubOption func(*GitHubBackend)

// WithGitHubIOStreams configures terminal streams used to detect TTY sessions
// and render stderr authentication prompts without touching stdout.
func WithGitHubIOStreams(ioStreams *terminal.IOStreams, cliParams *settings.Run) GitHubOption {
	return func(b *GitHubBackend) {
		b.ioStreams = ioStreams
		b.cliParams = cliParams
	}
}

// WithGitHubAuthPrompter overrides the interactive login prompt callback.
func WithGitHubAuthPrompter(fn AuthPromptFunc) GitHubOption {
	return func(b *GitHubBackend) {
		b.authPrompter = fn
	}
}

// WithGitHubTTYDetector overrides TTY detection on stdin/stderr (used in tests).
func WithGitHubTTYDetector(fn func() bool) GitHubOption {
	return func(b *GitHubBackend) {
		b.isInteractiveTTY = fn
	}
}

// WithGHTokenFallback overrides the 'gh auth token' CLI fallback (used in tests).
func WithGHTokenFallback(fn func(ctx context.Context, apiBaseURL string) (string, error)) GitHubOption {
	return func(b *GitHubBackend) {
		b.ghTokenFallback = fn
	}
}

// WithReadOnlyAuth prevents GitHubBackend from triggering lazy auth-handler
// plugin downloads or refreshing unauthenticated/expired credentials when
// resolving tokens from auth.Registry. Read-only diagnostic callers (such as
// doctor) use this option so version checks never mutate the plugin cache,
// XDG directories, or credential stores.
func WithReadOnlyAuth() GitHubOption {
	return func(b *GitHubBackend) {
		b.readOnlyAuth = true
	}
}

// GitHubBackend implements Backend against the GitHub Releases REST API
// (supporting both public github.com and private/enterprise repositories).
type GitHubBackend struct {
	cfg              GitHubConfig
	binaryName       string
	ioStreams        *terminal.IOStreams
	cliParams        *settings.Run
	authPrompter     AuthPromptFunc
	isInteractiveTTY func() bool
	ghTokenFallback  func(ctx context.Context, apiBaseURL string) (string, error)
	readOnlyAuth     bool

	tokenMu     sync.Mutex
	cachedToken string
}

// NewGitHubBackend constructs a GitHubBackend for cfg and binaryName.
func NewGitHubBackend(cfg GitHubConfig, binaryName string, opts ...GitHubOption) *GitHubBackend {
	if cfg.APIBaseURL == "" {
		cfg.APIBaseURL = DefaultGitHubAPIBaseURL
	}
	cfg.APIBaseURL = strings.TrimRight(cfg.APIBaseURL, "/")
	if cfg.AuthHandler == "" {
		cfg.AuthHandler = DefaultGitHubAuthHandler
	}
	if cfg.ProjectName == "" {
		cfg.ProjectName = cfg.Repo
	}
	sanitized := settings.SanitizeBinaryName(binaryName)

	b := &GitHubBackend{
		cfg:             cfg,
		binaryName:      sanitized,
		ghTokenFallback: defaultGHCLIToken,
	}
	for _, opt := range opts {
		opt(b)
	}
	if b.isInteractiveTTY == nil {
		b.isInteractiveTTY = b.defaultIsInteractiveTTY
	}
	if b.authPrompter == nil {
		b.authPrompter = b.defaultAuthPrompt
	}
	return b
}

func (b *GitHubBackend) cloneWithOptions(opts ...GitHubOption) *GitHubBackend {
	cloned := &GitHubBackend{
		cfg:              b.cfg,
		binaryName:       b.binaryName,
		ioStreams:        b.ioStreams,
		cliParams:        b.cliParams,
		authPrompter:     b.authPrompter,
		isInteractiveTTY: b.isInteractiveTTY,
		ghTokenFallback:  b.ghTokenFallback,
		readOnlyAuth:     b.readOnlyAuth,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(cloned)
		}
	}
	return cloned
}

// githubReleasePayload models the GitHub REST API release JSON object.
type githubReleasePayload struct {
	TagName     string               `json:"tag_name"`
	Name        string               `json:"name"`
	Prerelease  bool                 `json:"prerelease"`
	Draft       bool                 `json:"draft"`
	PublishedAt time.Time            `json:"published_at"`
	HTMLURL     string               `json:"html_url"`
	Body        string               `json:"body"`
	Assets      []githubAssetPayload `json:"assets"`
}

type githubAssetPayload struct {
	ID                 int64  `json:"id"`
	Name               string `json:"name"`
	Size               int64  `json:"size"`
	URL                string `json:"url"`
	BrowserDownloadURL string `json:"browser_download_url"`
}

func (p githubReleasePayload) toRelease() Release {
	assets := make([]Asset, len(p.Assets))
	for i, a := range p.Assets {
		assets[i] = Asset{
			ID:                 a.ID,
			Name:               a.Name,
			Size:               a.Size,
			APIURL:             a.URL,
			BrowserDownloadURL: a.BrowserDownloadURL,
		}
	}
	return Release{
		Tag:         p.TagName,
		Version:     NormalizeVersion(p.TagName),
		Name:        p.Name,
		Prerelease:  p.Prerelease,
		Draft:       p.Draft,
		PublishedAt: p.PublishedAt,
		HTMLURL:     p.HTMLURL,
		Body:        p.Body,
		Assets:      assets,
	}
}

// Latest resolves either an exact target version or the highest matching release.
func (b *GitHubBackend) Latest(ctx context.Context, opts ResolveOptions) (*Release, error) {
	if trimmed := strings.TrimSpace(opts.TargetVersion); trimmed != "" {
		return b.fetchReleaseByVersion(ctx, trimmed, opts)
	}

	if !opts.IncludePreReleases && strings.TrimSpace(opts.VersionConstraint) == "" {
		endpoint := fmt.Sprintf("%s/repos/%s/%s/releases/latest", b.cfg.APIBaseURL, url.PathEscape(b.cfg.Owner), url.PathEscape(b.cfg.Repo))
		var payload githubReleasePayload
		if err := b.getJSON(ctx, endpoint, opts.AllowInteractiveAuth, &payload); err != nil {
			return nil, err
		}
		rel := payload.toRelease()
		if rel.Draft {
			return nil, fmt.Errorf("latest release %q in %s/%s is a draft", rel.Tag, b.cfg.Owner, b.cfg.Repo)
		}
		return &rel, nil
	}

	_, releases, scanned, truncated, err := b.listReleasesForLatest(ctx, opts.VersionConstraint, opts.IncludePreReleases, opts.AllowInteractiveAuth)
	if err != nil {
		return nil, err
	}
	if truncated {
		if strings.TrimSpace(opts.VersionConstraint) != "" {
			return nil, fmt.Errorf("pagination limit reached after scanning %d GitHub releases in %s/%s for constraint %q", scanned, b.cfg.Owner, b.cfg.Repo, opts.VersionConstraint)
		}
		return nil, fmt.Errorf("pagination limit reached after scanning %d GitHub releases in %s/%s", scanned, b.cfg.Owner, b.cfg.Repo)
	}
	if len(releases) == 0 {
		if opts.VersionConstraint != "" {
			return nil, fmt.Errorf("%w: no releases in %s/%s satisfy constraint %q", ErrNoMatchingRelease, b.cfg.Owner, b.cfg.Repo, opts.VersionConstraint)
		}
		return nil, fmt.Errorf("%w: no releases found in %s/%s", ErrNoMatchingRelease, b.cfg.Owner, b.cfg.Repo)
	}
	return &releases[0], nil
}

func (b *GitHubBackend) fetchReleaseByVersion(ctx context.Context, target string, opts ResolveOptions) (*Release, error) {
	norm := NormalizeVersion(target)
	tagCandidates := []string{"v" + norm, norm}
	if strings.HasPrefix(target, "v") || strings.HasPrefix(target, "V") {
		tagCandidates = []string{target, norm}
	}

	var lastErr error
	for _, tag := range tagCandidates {
		endpoint := fmt.Sprintf("%s/repos/%s/%s/releases/tags/%s",
			b.cfg.APIBaseURL,
			url.PathEscape(b.cfg.Owner),
			url.PathEscape(b.cfg.Repo),
			url.PathEscape(tag),
		)
		var payload githubReleasePayload
		err := b.getJSON(ctx, endpoint, opts.AllowInteractiveAuth, &payload)
		if err == nil {
			rel := payload.toRelease()
			if rel.Draft {
				return nil, fmt.Errorf("release %q in %s/%s is an unpublished draft", rel.Tag, b.cfg.Owner, b.cfg.Repo)
			}
			return &rel, nil
		}
		lastErr = err
		if !isNotFoundError(err) {
			return nil, err
		}
	}
	if lastErr != nil {
		return nil, fmt.Errorf("release %q not found in %s/%s: %w", target, b.cfg.Owner, b.cfg.Repo, lastErr)
	}
	return nil, fmt.Errorf("release %q not found in %s/%s", target, b.cfg.Owner, b.cfg.Repo)
}

// ListReleases lists releases from the GitHub Releases API filtered by
// VersionConstraint and IncludePreReleases, sorted newest-first.
func (b *GitHubBackend) ListReleases(ctx context.Context, opts ListOptions) ([]Release, error) {
	rawReleases := make([]Release, 0, githubReleasesPerPage)

	for page := 1; page <= maxGitHubReleasePages; page++ {
		endpoint := fmt.Sprintf(
			"%s/repos/%s/%s/releases?per_page=%d&page=%d",
			b.cfg.APIBaseURL,
			url.PathEscape(b.cfg.Owner),
			url.PathEscape(b.cfg.Repo),
			githubReleasesPerPage,
			page,
		)
		var pagePayloads []githubReleasePayload
		if err := b.getJSON(ctx, endpoint, opts.AllowInteractiveAuth, &pagePayloads); err != nil {
			return nil, err
		}
		for i := range pagePayloads {
			rawReleases = append(rawReleases, pagePayloads[i].toRelease())
		}
		if len(pagePayloads) < githubReleasesPerPage {
			break
		}
	}

	return FilterAndSortReleases(rawReleases, opts.VersionConstraint, opts.IncludePreReleases)
}

// listReleasesForLatest paginates GitHub releases for Latest and same-major
// resolution until the release list ends or the page cap is reached
// (maxGitHubReleasePages without a constraint, maxLatestSearchPages with one).
// Because GitHub release pages are not ordered by semantic version, truncated
// is true whenever the page cap is reached without observing a short final page
// so callers do not return a stale match or synthesize a false up-to-date stub.
func (b *GitHubBackend) listReleasesForLatest(
	ctx context.Context,
	constraint string,
	includePre bool,
	allowInteractiveAuth bool,
) (allSorted, matched []Release, scanned int, truncated bool, err error) {
	rawReleases := make([]Release, 0, githubReleasesPerPage)
	hasConstraint := strings.TrimSpace(constraint) != ""

	maxPages := maxGitHubReleasePages
	if hasConstraint {
		maxPages = maxLatestSearchPages
	}

	exhausted := false
	for page := 1; page <= maxPages; page++ {
		endpoint := fmt.Sprintf(
			"%s/repos/%s/%s/releases?per_page=%d&page=%d",
			b.cfg.APIBaseURL,
			url.PathEscape(b.cfg.Owner),
			url.PathEscape(b.cfg.Repo),
			githubReleasesPerPage,
			page,
		)
		var pagePayloads []githubReleasePayload
		if reqErr := b.getJSON(ctx, endpoint, allowInteractiveAuth, &pagePayloads); reqErr != nil {
			return nil, nil, 0, false, reqErr
		}
		for i := range pagePayloads {
			rawReleases = append(rawReleases, pagePayloads[i].toRelease())
		}
		if len(pagePayloads) < githubReleasesPerPage {
			exhausted = true
			break
		}
	}

	if !exhausted {
		return nil, nil, len(rawReleases), true, nil
	}

	allSorted, err = FilterAndSortReleases(rawReleases, "", includePre)
	if err != nil {
		return nil, nil, len(rawReleases), false, err
	}
	if !hasConstraint {
		return allSorted, allSorted, len(rawReleases), false, nil
	}
	matched, err = FilterAndSortReleases(rawReleases, constraint, includePre)
	if err != nil {
		return nil, nil, len(rawReleases), false, err
	}
	return allSorted, matched, len(rawReleases), false, nil
}

// Download streams asset into dest via the GitHub Release Asset REST API
// (Accept: application/octet-stream), honoring cfg.HTTPClient egress/proxy
// policy, disabling response caching, enforcing >= 250 MiB body ceiling, and
// stripping Authorization headers across cross-origin 302 redirects.
func (b *GitHubBackend) Download(ctx context.Context, asset Asset, dest io.Writer) error {
	downloadURL := asset.APIURL
	useOctetAccept := true
	if downloadURL == "" {
		downloadURL = asset.BrowserDownloadURL
		useOctetAccept = false
	}
	if downloadURL == "" {
		return fmt.Errorf("asset %q has no download URL", asset.Name)
	}

	token, err := b.resolveToken(ctx, true, false)
	if err != nil {
		return err
	}

	dlClient := buildAssetDownloadClient(ctx)
	defer func() { _ = dlClient.Close() }()

	doDownload := func(bearer string) (*http.Response, error) {
		req, reqErr := http.NewRequestWithContext(ctx, http.MethodGet, downloadURL, nil)
		if reqErr != nil {
			return nil, fmt.Errorf("creating asset download request: %w", reqErr)
		}
		if useOctetAccept {
			req.Header.Set("Accept", githubOctetAccept)
			req.Header.Set("X-GitHub-Api-Version", githubAPIVersionHeader)
		}
		if bearer != "" {
			req.Header.Set("Authorization", "Bearer "+bearer)
		}
		resp, doErr := dlClient.Do(req) //nolint:gosec // URL originates from verified release asset API response
		if doErr != nil {
			return nil, fmt.Errorf("downloading asset %s: %w", asset.Name, httpc.ExplainRequestError(ctx, req, doErr))
		}
		return resp, nil
	}

	resp, err := doDownload(token)
	if err != nil {
		return err
	}

	if b.cfg.RequireAuth && (resp.StatusCode == http.StatusUnauthorized || (resp.StatusCode == http.StatusNotFound && token == "")) {
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()

		refreshed, promptErr := b.promptLoginOrFail(ctx, true)
		if promptErr != nil {
			return promptErr
		}
		resp, err = doDownload(refreshed)
		if err != nil {
			return err
		}
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("downloading asset %s failed: HTTP %d", asset.Name, resp.StatusCode)
	}

	if _, err := io.Copy(dest, resp.Body); err != nil {
		return fmt.Errorf("streaming asset %s: %w", asset.Name, err)
	}
	return nil
}

func buildAssetDownloadClient(ctx context.Context) *httpc.Client {
	dlClient := httpc.NewClient(buildAssetDownloadClientConfig(ctx))
	if rc := dlClient.RetryableClient(); rc != nil && rc.HTTPClient != nil {
		prevRedirect := rc.HTTPClient.CheckRedirect
		rc.HTTPClient.CheckRedirect = func(req *http.Request, via []*http.Request) error {
			if len(via) > 0 {
				origin := via[0].URL
				if !strings.EqualFold(req.URL.Host, origin.Host) || !strings.EqualFold(req.URL.Scheme, origin.Scheme) {
					req.Header.Del("Authorization")
				}
			}
			if prevRedirect != nil {
				return prevRedirect(req, via)
			}
			return nil
		}
	}

	return dlClient
}

func buildAssetDownloadClientConfig(ctx context.Context) *httpc.ClientConfig {
	appCfg := config.FromContext(ctx)
	var httpCfg *config.HTTPClientConfig
	if appCfg != nil {
		httpCfg = &appCfg.HTTPClient
	}

	clientCfg := httpc.DefaultConfig()
	clientCfg.EnableCache = false
	clientCfg.Timeout = DefaultDownloadTimeout
	clientCfg.MaxResponseBodySize = DefaultMaxAssetBytes

	clientCfg.IPPolicy = httpc.PolicyFromContext(ctx)
	clientCfg.Transport = httpc.ProxyAwareTransport(httpc.TrustedProxyFromContext(ctx))

	if httpCfg != nil {
		if d, err := time.ParseDuration(httpCfg.Timeout); err == nil && d > DefaultDownloadTimeout {
			clientCfg.Timeout = d
		}
		if httpCfg.RetryMax > 0 {
			clientCfg.RetryMax = httpCfg.RetryMax
		}
		if d, err := time.ParseDuration(httpCfg.RetryWaitMin); err == nil && d > 0 {
			clientCfg.RetryWaitMin = d
		}
		if d, err := time.ParseDuration(httpCfg.RetryWaitMax); err == nil && d > 0 {
			clientCfg.RetryWaitMax = d
		}
		if httpCfg.EnableCompression != nil {
			clientCfg.EnableCompression = *httpCfg.EnableCompression
		}
		if httpCfg.EnableCircuitBreaker != nil {
			clientCfg.EnableCircuitBreaker = *httpCfg.EnableCircuitBreaker
		}
		if httpCfg.MaxResponseBodySize > DefaultMaxAssetBytes {
			clientCfg.MaxResponseBodySize = httpCfg.MaxResponseBodySize
		}
	}

	return clientCfg
}

type statusError struct {
	statusCode int
	message    string
}

func (e *statusError) Error() string {
	return e.message
}

func isNotFoundError(err error) bool {
	var se *statusError
	return errors.As(err, &se) && se.statusCode == http.StatusNotFound
}

func (b *GitHubBackend) getJSON(ctx context.Context, endpoint string, allowInteractive bool, out any) error {
	token, err := b.resolveToken(ctx, allowInteractive, false)
	if err != nil {
		return err
	}

	client := httpc.FetchClient(ctx)
	doReq := func(bearer string) (*http.Response, error) {
		req, reqErr := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
		if reqErr != nil {
			return nil, fmt.Errorf("creating GitHub API request: %w", reqErr)
		}
		req.Header.Set("Accept", githubJSONAccept)
		req.Header.Set("X-GitHub-Api-Version", githubAPIVersionHeader)
		if bearer != "" {
			req.Header.Set("Authorization", "Bearer "+bearer)
		}
		resp, doErr := client.Do(req) //nolint:gosec // endpoint is built from configured GitHub API base URL
		if doErr != nil {
			return nil, fmt.Errorf("requesting GitHub releases metadata: %w", httpc.ExplainRequestError(ctx, req, doErr))
		}
		return resp, nil
	}

	resp, err := doReq(token)
	if err != nil {
		return err
	}

	// On 401/403/404 without an initial token (or expired token on auth-required repo),
	// attempt lazy handler fetch and/or interactive login if permitted.
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden || (resp.StatusCode == http.StatusNotFound && b.cfg.RequireAuth) {
		if token == "" {
			if lazyToken, lazyErr := b.resolveTokenFromRegistry(ctx, true); lazyErr == nil && lazyToken != "" {
				_, _ = io.Copy(io.Discard, resp.Body)
				_ = resp.Body.Close()
				token = lazyToken
				b.setCachedToken(token)
				resp, err = doReq(token)
				if err != nil {
					return err
				}
			}
		}
		if b.cfg.RequireAuth && (resp.StatusCode == http.StatusUnauthorized || (resp.StatusCode == http.StatusNotFound && token == "")) {
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
			refreshed, promptErr := b.promptLoginOrFail(ctx, allowInteractive)
			if promptErr != nil {
				return promptErr
			}
			resp, err = doReq(refreshed)
			if err != nil {
				return err
			}
		}
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		bodySnippet, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		msg := fmt.Sprintf("GitHub API returned status %d for %s/%s", resp.StatusCode, b.cfg.Owner, b.cfg.Repo)
		if resp.StatusCode == http.StatusForbidden && strings.Contains(strings.ToLower(string(bodySnippet)), "rate limit") {
			msg = fmt.Sprintf("GitHub API rate limit exceeded for %s/%s; run '%s auth login %s' or set GH_TOKEN", b.cfg.Owner, b.cfg.Repo, b.binaryName, b.cfg.AuthHandler)
		}
		return &statusError{statusCode: resp.StatusCode, message: msg}
	}

	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
		return fmt.Errorf("decoding GitHub release metadata: %w", err)
	}
	return nil
}

func (b *GitHubBackend) setCachedToken(tok string) {
	b.tokenMu.Lock()
	b.cachedToken = tok
	b.tokenMu.Unlock()
}

func (b *GitHubBackend) getCachedToken() string {
	b.tokenMu.Lock()
	defer b.tokenMu.Unlock()
	return b.cachedToken
}

func (b *GitHubBackend) resolveToken(ctx context.Context, allowInteractive, forceFetchHandler bool) (string, error) {
	if cached := b.getCachedToken(); cached != "" {
		return cached, nil
	}

	// 1. Environment variables: GH_TOKEN -> GITHUB_TOKEN.
	if tok := strings.TrimSpace(os.Getenv("GH_TOKEN")); tok != "" {
		b.setCachedToken(tok)
		return tok, nil
	}
	if tok := strings.TrimSpace(os.Getenv("GITHUB_TOKEN")); tok != "" {
		b.setCachedToken(tok)
		return tok, nil
	}

	// 2. Configured scafctl auth handler from context.
	if tok, err := b.resolveTokenFromRegistry(ctx, b.cfg.RequireAuth || forceFetchHandler); err == nil && tok != "" {
		b.setCachedToken(tok)
		return tok, nil
	}

	// 3. Optional 'gh auth token' CLI fallback.
	if !b.cfg.DisableGHCLIFallback && b.ghTokenFallback != nil {
		if tok, err := b.ghTokenFallback(ctx, b.cfg.APIBaseURL); err == nil && tok != "" {
			b.setCachedToken(tok)
			return tok, nil
		}
	}

	// 4. Enforce RequireAuth when still unauthenticated.
	if b.cfg.RequireAuth {
		return b.promptLoginOrFail(ctx, allowInteractive)
	}

	return "", nil
}

func (b *GitHubBackend) resolveTokenFromRegistry(ctx context.Context, allowFallbackFetch bool) (string, error) {
	reg := auth.RegistryFromContext(ctx)
	if reg == nil || b.cfg.AuthHandler == "" {
		return "", nil
	}

	var handler auth.Handler
	if reg.HasContext(ctx, b.cfg.AuthHandler) {
		handler, _ = reg.GetRegistered(b.cfg.AuthHandler)
	} else if allowFallbackFetch && !b.readOnlyAuth {
		fetched, err := reg.GetContext(ctx, b.cfg.AuthHandler)
		if err != nil {
			return "", err
		}
		handler = fetched
	}
	if handler == nil {
		return "", nil
	}

	tokenCtx := ctx
	if profile := auth.ResolveActiveProfile(ctx, b.cfg.AuthHandler); profile != "" {
		tokenCtx = auth.WithProfile(ctx, profile)
	}

	if b.readOnlyAuth {
		tokenCtx = auth.WithReadOnlyTokens(tokenCtx)
		st, err := handler.Status(tokenCtx)
		if err != nil {
			return "", err
		}
		if st == nil || !st.Authenticated {
			return "", nil
		}
		if st.ExpiresAt.IsZero() {
			// Headless/mint-on-demand flows report authenticated status with zero
			// expiry when credentials are configured but no token is cached yet;
			// skip them so read-only checks never mint or persist tokens, while
			// preserving non-expiring personal access tokens.
			switch st.Flow { //nolint:exhaustive // only mint-on-demand flows require skipping on zero expiry
			case auth.FlowClientCredentials,
				auth.FlowWorkloadIdentity,
				auth.FlowServicePrincipal,
				auth.FlowGitHubApp,
				auth.FlowMetadata,
				auth.FlowOnBehalfOf:
				return "", nil
			}
		} else if !st.ExpiresAt.After(time.Now().Add(auth.DefaultMinValidFor)) {
			return "", nil
		}
	}

	tok, err := handler.GetToken(tokenCtx, auth.TokenOptions{})
	if err != nil {
		if b.readOnlyAuth && (errors.Is(err, secrets.ErrReadOnlyStore) || errors.Is(err, auth.ErrNotAuthenticated)) {
			return "", nil
		}
		return "", err
	}
	if tok == nil {
		return "", nil
	}
	return strings.TrimSpace(tok.AccessToken), nil
}

func (b *GitHubBackend) promptLoginOrFail(ctx context.Context, allowInteractive bool) (string, error) {
	remediationErr := fmt.Errorf(
		"%w: repository %s/%s requires authentication; run '%s auth login %s' or set GH_TOKEN",
		ErrAuthRequired, b.cfg.Owner, b.cfg.Repo, b.binaryName, b.cfg.AuthHandler,
	)

	if !allowInteractive || !b.isInteractiveTTY() {
		return "", remediationErr
	}
	if b.cliParams != nil && b.cliParams.IsQuiet {
		return "", remediationErr
	}

	reg := auth.RegistryFromContext(ctx)
	if reg == nil || b.cfg.AuthHandler == "" {
		return "", remediationErr
	}
	handler, err := reg.GetContext(ctx, b.cfg.AuthHandler)
	if err != nil || handler == nil {
		return "", remediationErr
	}

	loginCtx := ctx
	if profile := auth.ResolveActiveProfile(ctx, b.cfg.AuthHandler); profile != "" {
		loginCtx = auth.WithProfile(ctx, profile)
	}

	clearTransientStatus(ctx)
	tok, err := b.authPrompter(loginCtx, handler, b.cfg.Owner, b.cfg.Repo)
	if err != nil {
		return "", err
	}
	if tok == "" {
		return "", remediationErr
	}
	b.setCachedToken(tok)
	return tok, nil
}

func (b *GitHubBackend) defaultIsInteractiveTTY() bool {
	if b.ioStreams == nil {
		return false
	}
	inFile, inOK := b.ioStreams.In.(*os.File)
	errFile, errOK := b.ioStreams.ErrOut.(*os.File)
	if !inOK || !errOK {
		return false
	}
	return term.IsTerminal(int(inFile.Fd())) && term.IsTerminal(int(errFile.Fd())) //nolint:gosec // G115: file descriptor fits int on all supported platforms
}

func (b *GitHubBackend) defaultAuthPrompt(ctx context.Context, handler auth.Handler, owner, repo string) (string, error) {
	if b.ioStreams == nil {
		return "", fmt.Errorf("%w: interactive terminal unavailable", ErrAuthRequired)
	}
	params := b.cliParams
	if params == nil {
		params = settings.NewCliParams()
	}

	in := input.FromContext(ctx)
	if in == nil {
		in = input.New(b.ioStreams, params).WithContext(ctx)
	}

	confirmed, err := in.Confirm(
		input.NewConfirmOptions().
			WithPrompt(fmt.Sprintf("Authentication is required to access releases in %s/%s. Log in with %q now?", owner, repo, handler.Name())).
			WithDefault(true),
	)
	if err != nil {
		return "", fmt.Errorf("reading authentication confirmation: %w", err)
	}
	if !confirmed {
		return "", fmt.Errorf("%w: authentication declined; run '%s auth login %s' or set GH_TOKEN", ErrAuthRequired, b.binaryName, handler.Name())
	}

	// Route all login TUI and status lines exclusively to stderr so structured
	// stdout output (such as 'update -o json') remains valid JSON.
	stderrStreams := &terminal.IOStreams{
		In:           b.ioStreams.In,
		Out:          b.ioStreams.ErrOut,
		ErrOut:       b.ioStreams.ErrOut,
		ColorEnabled: b.ioStreams.ColorEnabled,
	}
	stderrWriter := writer.New(stderrStreams, params, writer.WithHumanToStderr())

	if _, loginErr := loginui.RunLogin(ctx, stderrWriter, b.binaryName, handler, auth.LoginOptions{}); loginErr != nil {
		return "", loginErr
	}

	tok, tokErr := handler.GetToken(ctx, auth.TokenOptions{ForceRefresh: true})
	if tokErr != nil || tok == nil || strings.TrimSpace(tok.AccessToken) == "" {
		return "", fmt.Errorf("acquiring token after %s login: %w", handler.Name(), tokErr)
	}
	return strings.TrimSpace(tok.AccessToken), nil
}

func defaultGHCLIToken(ctx context.Context, apiBaseURL string) (string, error) {
	if _, err := exec.LookPath("gh"); err != nil {
		return "", err
	}

	ghHost := githubHostFromAPIBase(apiBaseURL)
	if ghHost == "" {
		// Skip 'gh auth token' for loopback/local test servers so host credentials
		// do not leak into unauthenticated unit test expectations.
		return "", nil
	}

	ghCtx, cancel := context.WithTimeout(ctx, ghCLITokenTimeout)
	defer cancel()

	// Keep argv 100% literal and pass any enterprise hostname via GH_HOST env.
	cmd := exec.CommandContext(ghCtx, "gh", "auth", "token")
	if !strings.EqualFold(ghHost, "github.com") {
		cmd.Env = append(os.Environ(), "GH_HOST="+ghHost)
	}
	var outBuf bytes.Buffer
	cmd.Stdout = &outBuf
	cmd.Stderr = io.Discard
	if err := cmd.Run(); err != nil {
		return "", err
	}
	return strings.TrimSpace(outBuf.String()), nil
}

func githubHostFromAPIBase(apiBaseURL string) string {
	u, err := url.Parse(apiBaseURL)
	if err != nil || u.Hostname() == "" {
		return ""
	}
	host := strings.ToLower(u.Hostname())
	if host == "127.0.0.1" || host == "localhost" || host == "::1" {
		return ""
	}
	if host == "api.github.com" {
		return "github.com"
	}
	return strings.TrimPrefix(host, "api.")
}
