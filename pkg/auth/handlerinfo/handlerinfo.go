// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package handlerinfo

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"strings"

	"github.com/Masterminds/semver/v3"
	"github.com/oakwood-commons/scafctl/pkg/auth"
	"github.com/oakwood-commons/scafctl/pkg/auth/handlerdep"
	customoauth2 "github.com/oakwood-commons/scafctl/pkg/auth/oauth2"
	"github.com/oakwood-commons/scafctl/pkg/catalog"
	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/logger"
	"github.com/oakwood-commons/scafctl/pkg/paths"
	"github.com/oakwood-commons/scafctl/pkg/plugin"
	"github.com/oakwood-commons/scafctl/pkg/settings"
)

// Handler installation status values.
const (
	StatusInstalled = "installed"
	StatusAvailable = "available"
	StatusNotFound  = "not-found"
)

// Handler origin source values.
const (
	SourceBuiltIn      = "built-in"
	SourceCustomOAuth2 = "custom-oauth2"
	SourcePlugin       = "plugin"
	SourceConfig       = "config"
	SourceCatalog      = "catalog"
)

// ErrNotFound indicates that a requested auth handler is not installed or known.
var ErrNotFound = errors.New("auth handler not found")

// Summary is a flat, homogeneous row representation of static auth handler
// discovery metadata for table, JSON, YAML, quiet, and CEL-filtered list output.
// Live credential state is intentionally excluded from list rows so listing
// handlers never spawns plugin subprocesses or reports false-negative login state;
// use single-handler Get or 'auth status' for live authentication status.
type Summary struct {
	Name         string `json:"name" yaml:"name" doc:"Handler identifier" maxLength:"64" example:"github"`
	DisplayName  string `json:"displayName" yaml:"displayName" doc:"Human-readable handler name" maxLength:"128" example:"GitHub"`
	Status       string `json:"status" yaml:"status" doc:"Installation status (installed, available)" maxLength:"32" example:"installed"`
	Source       string `json:"source" yaml:"source" doc:"Handler origin (built-in, custom-oauth2, plugin, config, catalog)" maxLength:"32" example:"plugin"`
	Version      string `json:"version" yaml:"version" doc:"Cached or catalog version when known" maxLength:"64" example:"0.4.0"`
	Flows        string `json:"flows" yaml:"flows" doc:"Comma-separated supported authentication flows" maxLength:"256" example:"device_code, interactive"`
	Capabilities string `json:"capabilities" yaml:"capabilities" doc:"Comma-separated handler capabilities" maxLength:"256" example:"scopes_on_login"`
	Hint         string `json:"hint" yaml:"hint" doc:"Actionable hint when the handler is not yet installed" maxLength:"256" example:"Run 'scafctl plugins install github --kind auth-handler' to fetch and inspect it."`
}

// Detail is the structured representation of an auth handler with array-typed
// flows and capabilities, used by single-handler detail views, interactive TUI
// cards, and MCP tool responses. LoggedIn is populated on single-handler lookups
// (Get and BuildDetailFromHandler with checkLiveStatus=true) and omitted on
// static 0-arg list projections.
type Detail struct {
	Name         string   `json:"name" yaml:"name" doc:"Handler identifier" maxLength:"64" example:"github"`
	DisplayName  string   `json:"displayName" yaml:"displayName" doc:"Human-readable handler name" maxLength:"128" example:"GitHub"`
	Status       string   `json:"status" yaml:"status" doc:"Installation status (installed, available, not-found)" maxLength:"32" example:"installed"`
	Source       string   `json:"source" yaml:"source" doc:"Handler origin (built-in, custom-oauth2, plugin, config, catalog)" maxLength:"32" example:"plugin"`
	Version      string   `json:"version,omitempty" yaml:"version,omitempty" doc:"Cached or catalog version when known" maxLength:"64" example:"0.4.0"`
	Flows        []string `json:"flows" yaml:"flows" doc:"Supported authentication flows" maxItems:"16"`
	Capabilities []string `json:"capabilities" yaml:"capabilities" doc:"Handler capabilities" maxItems:"32"`
	LoggedIn     *bool    `json:"loggedIn,omitempty" yaml:"loggedIn,omitempty" doc:"Whether the handler is currently authenticated"`
	Hint         string   `json:"hint,omitempty" yaml:"hint,omitempty" doc:"Actionable hint when the handler is not yet installed" maxLength:"256" example:"Run 'scafctl plugins install github --kind auth-handler' to fetch and inspect it."`
}

// ToSummary converts d into its flat table-friendly Summary form.
func (d Detail) ToSummary() Summary {
	return Summary{
		Name:         d.Name,
		DisplayName:  d.DisplayName,
		Status:       d.Status,
		Source:       d.Source,
		Version:      d.Version,
		Flows:        strings.Join(d.Flows, ", "),
		Capabilities: strings.Join(d.Capabilities, ", "),
		Hint:         d.Hint,
	}
}

func boolPtr(v bool) *bool {
	return &v
}

// Options configures auth-handler discovery and metadata resolution.
type Options struct {
	// AuthRegistry overrides auth.RegistryFromContext(ctx) when non-nil.
	AuthRegistry *auth.Registry

	// BinaryName scopes plugin and schema cache directories as well as CLI hints.
	// Empty falls back to settings.BinaryNameFromContext(ctx).
	BinaryName string

	// InfoCache overrides the default binary-scoped AuthHandlerInfoCache when non-nil.
	InfoCache *plugin.AuthHandlerInfoCache

	// IncludeCatalog opts into querying local and configured remote catalogs
	// for uninstalled auth-handler artifacts. Default false keeps runs offline.
	IncludeCatalog bool

	// ScanPluginCache scans the binary-scoped plugin cache directly even when
	// AuthRegistry has no discovery callback wired (e.g., standalone callers).
	ScanPluginCache bool
}

func (o Options) resolveBinaryName(ctx context.Context) string {
	if o.BinaryName != "" {
		return o.BinaryName
	}
	bin := settings.BinaryNameFromContext(ctx)
	if bin == "" {
		return settings.CliBinaryName
	}
	return bin
}

func (o Options) resolveAuthRegistry(ctx context.Context) *auth.Registry {
	if o.AuthRegistry != nil {
		return o.AuthRegistry
	}
	if ctx == nil {
		return nil
	}
	return auth.RegistryFromContext(ctx)
}

func (o Options) resolveInfoCache(binName string) *plugin.AuthHandlerInfoCache {
	if o.InfoCache != nil {
		return o.InfoCache
	}
	return plugin.NewAuthHandlerInfoCacheFor(binName, 0)
}

// ClassifyHandlerSource returns the canonical source string ("built-in",
// "custom-oauth2", or "plugin") for an installed auth.Handler.
func ClassifyHandlerSource(handler auth.Handler) string {
	switch h := auth.UnwrapHandler(handler).(type) {
	case *plugin.AuthHandlerWrapper, *plugin.LazyAuthHandlerWrapper:
		return SourcePlugin
	case *customoauth2.Handler:
		if h.IsCustomConfig() {
			return SourceCustomOAuth2
		}
		return SourceBuiltIn
	default:
		return SourceBuiltIn
	}
}

// DiscoverNames returns the sorted union of known auth handler names from the
// active registry, config pins, official allowlist, and (when enabled) the
// binary-scoped plugin cache or configured catalogs, without network I/O by default.
func DiscoverNames(ctx context.Context, opts Options) []string {
	if ctx == nil {
		ctx = context.Background()
	}
	binName := opts.resolveBinaryName(ctx)
	authReg := opts.resolveAuthRegistry(ctx)
	cfg := config.FromContext(ctx)

	nameSet := make(map[string]struct{})
	if authReg != nil {
		for _, n := range authReg.ListContext(ctx) {
			nameSet[n] = struct{}{}
		}
	}

	if cfg != nil && !cfg.Settings.DisableThirdPartyAuthHandlers {
		for name, hc := range cfg.Auth.Handlers {
			if hc.Plugin != nil && isValidHandlerName(name) && handlerdep.IsKnown(ctx, name) {
				nameSet[name] = struct{}{}
			}
		}
	}

	if officialReg := effectiveOfficialRegistry(ctx, cfg); officialReg != nil {
		for _, n := range officialReg.Names() {
			nameSet[n] = struct{}{}
		}
	}

	if opts.ScanPluginCache {
		scanFetcher, _ := buildCachedPluginFetcher(ctx, binName)
		for _, n := range CandidateCachedHandlerNames(ctx, cfg, authReg, binName) {
			dep, _, depErr := handlerdep.Resolve(ctx, n)
			if depErr != nil {
				continue
			}
			if _, ok, cacheErr := resolveCachedFetchResult(ctx, dep, scanFetcher, binName); cacheErr == nil && ok {
				nameSet[n] = struct{}{}
			}
		}
	}

	if opts.IncludeCatalog {
		for name := range listCatalogAuthHandlers(ctx, cfg, authReg, binName) {
			nameSet[name] = struct{}{}
		}
	}

	names := make([]string, 0, len(nameSet))
	for n := range nameSet {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

// List returns flat Summary rows for all discovered auth handlers, avoiding
// subprocess startup for uninitialized lazy plugin wrappers when static
// metadata is cached on disk.
func List(ctx context.Context, opts Options) []Summary {
	details := ListDetails(ctx, opts)
	summaries := make([]Summary, 0, len(details))
	for _, d := range details {
		summaries = append(summaries, d.ToSummary())
	}
	return summaries
}

// ListDetails returns static Detail objects for all discovered auth handlers.
// For uninitialized LazyAuthHandlerWrappers, static metadata (DisplayName,
// Flows, Capabilities) is served from AuthHandlerInfoCache (probing once on a
// cold cache) without initializing long-lived gRPC plugin clients.
func ListDetails(ctx context.Context, opts Options) []Detail {
	if ctx == nil {
		ctx = context.Background()
	}
	binName := opts.resolveBinaryName(ctx)
	authReg := opts.resolveAuthRegistry(ctx)
	cfg := config.FromContext(ctx)
	infoCache := opts.resolveInfoCache(binName)

	var registered map[string]auth.Handler
	if authReg != nil {
		registered = authReg.AllContext(ctx)
	}

	var catalogEntries map[string]catalogArtifactSummary
	if opts.IncludeCatalog {
		catalogEntries = listCatalogAuthHandlers(ctx, cfg, authReg, binName)
	}

	nameSet := make(map[string]struct{}, len(registered))
	for n := range registered {
		nameSet[n] = struct{}{}
	}
	if cfg != nil && !cfg.Settings.DisableThirdPartyAuthHandlers {
		for name, hc := range cfg.Auth.Handlers {
			if hc.Plugin != nil && isValidHandlerName(name) && handlerdep.IsKnown(ctx, name) {
				nameSet[name] = struct{}{}
			}
		}
	}
	officialReg := effectiveOfficialRegistry(ctx, cfg)
	if officialReg != nil {
		for _, n := range officialReg.Names() {
			nameSet[n] = struct{}{}
		}
	}
	var (
		scanFetcher *plugin.Fetcher
		scanCached  map[string]plugin.FetchResult
	)
	if opts.ScanPluginCache {
		scanFetcher, _ = buildCachedPluginFetcher(ctx, binName)
		scanCached = make(map[string]plugin.FetchResult)
		for _, n := range CandidateCachedHandlerNames(ctx, cfg, authReg, binName) {
			dep, _, depErr := handlerdep.Resolve(ctx, n)
			if depErr != nil {
				continue
			}
			if res, ok, cacheErr := resolveCachedFetchResult(ctx, dep, scanFetcher, binName); cacheErr == nil && ok {
				scanCached[n] = res
				nameSet[n] = struct{}{}
			}
		}
	}
	for n := range catalogEntries {
		nameSet[n] = struct{}{}
	}

	names := make([]string, 0, len(nameSet))
	for n := range nameSet {
		names = append(names, n)
	}
	sort.Strings(names)

	details := make([]Detail, 0, len(names))
	for _, name := range names {
		if h, ok := registered[name]; ok && h != nil {
			details = append(details, detailFromRegisteredHandler(ctx, h, binName, infoCache, false))
			continue
		}

		if res, ok := scanCached[name]; ok && !isDisabledByPolicy(ctx, name) {
			details = append(details, detailFromCachedResult(ctx, name, res, scanFetcher, binName, infoCache, false))
			continue
		}

		if isConfigPinned(ctx, cfg, name) {
			details = append(details, BuildAvailableDetail(name, SourceConfig, "", binName, "", false))
			continue
		}

		if officialReg != nil && officialReg.Has(name) {
			details = append(details, BuildAvailableDetail(name, SourceCatalog, "", binName, "", false))
			continue
		}

		if catEntry, ok := catalogEntries[name]; ok {
			details = append(details, BuildAvailableDetail(name, SourceCatalog, catEntry.version, binName, catEntry.displayName, false))
			continue
		}
	}

	return details
}

// Get inspects a single named auth handler. Installed handlers query live
// authentication status; available (uncached official, config-pinned, or
// catalog) handlers return availability metadata with zero network I/O when
// IncludeCatalog is false; unknown names return ErrNotFound.
func Get(ctx context.Context, name string, opts Options) (*Detail, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if name == "" {
		return nil, fmt.Errorf("%w: empty handler name", ErrNotFound)
	}

	binName := opts.resolveBinaryName(ctx)
	authReg := opts.resolveAuthRegistry(ctx)
	cfg := config.FromContext(ctx)
	infoCache := opts.resolveInfoCache(binName)

	if authReg != nil && authReg.HasContext(ctx, name) {
		if h, ok := authReg.GetRegistered(name); ok && h != nil {
			d := detailFromRegisteredHandler(ctx, h, binName, infoCache, true)
			return &d, nil
		}
	}

	if opts.ScanPluginCache && !isDisabledByPolicy(ctx, name) {
		if res, fetcher, ok := ResolveCachedResult(ctx, name, binName); ok {
			d := detailFromCachedResult(ctx, name, res, fetcher, binName, infoCache, true)
			return &d, nil
		}
	}

	if isConfigPinned(ctx, cfg, name) {
		d := BuildAvailableDetail(name, SourceConfig, "", binName, "", true)
		return &d, nil
	}

	if officialReg := effectiveOfficialRegistry(ctx, cfg); officialReg != nil && officialReg.Has(name) {
		d := BuildAvailableDetail(name, SourceCatalog, "", binName, "", true)
		return &d, nil
	}

	if opts.IncludeCatalog {
		catalogEntries := listCatalogAuthHandlers(ctx, cfg, authReg, binName)
		if catEntry, ok := catalogEntries[name]; ok {
			d := BuildAvailableDetail(name, SourceCatalog, catEntry.version, binName, catEntry.displayName, true)
			return &d, nil
		}
	}

	return nil, fmt.Errorf("%w: %q", ErrNotFound, name)
}

// BuildAvailableDetail constructs a Detail record for an uninstalled handler
// available via configuration pin or catalog auto-resolution. When
// includeLoggedIn is true (single-handler detail view), LoggedIn is set to false.
func BuildAvailableDetail(name, source, version, binaryName, displayName string, includeLoggedIn bool) Detail {
	if binaryName == "" {
		binaryName = settings.CliBinaryName
	}
	if displayName == "" {
		displayName = name
	}
	var loggedIn *bool
	if includeLoggedIn {
		loggedIn = boolPtr(false)
	}
	return Detail{
		Name:         name,
		DisplayName:  displayName,
		Status:       StatusAvailable,
		Source:       source,
		Version:      version,
		Flows:        []string{},
		Capabilities: []string{},
		LoggedIn:     loggedIn,
		Hint:         fmt.Sprintf("Run '%s plugins install %s --kind auth-handler' to fetch and inspect it.", binaryName, name),
	}
}

// BuildDetailFromHandler constructs a Detail record directly from an in-memory
// auth.Handler, querying Status(ctx) when checkLiveStatus is true.
func BuildDetailFromHandler(ctx context.Context, handler auth.Handler, checkLiveStatus bool) Detail {
	return detailFromRegisteredHandler(ctx, handler, settings.BinaryNameFromContext(ctx), nil, checkLiveStatus)
}

func detailFromRegisteredHandler(
	ctx context.Context,
	handler auth.Handler,
	binaryName string,
	infoCache *plugin.AuthHandlerInfoCache,
	checkLiveStatus bool,
) Detail {
	name := handler.Name()
	source := ClassifyHandlerSource(handler)
	unwrapped := auth.UnwrapHandler(handler)
	binPath, cachedVer, startupFP, hasStartupFP, verifyFn := wrapperBinaryProvenance(ctx, unwrapped, name, binaryName)
	hasCachedBin := binPath != ""

	if lazy, isLazy := unwrapped.(*plugin.LazyAuthHandlerWrapper); isLazy && !lazy.IsInitialized() && !checkLiveStatus {
		// Serve static metadata from disk cache when warm without network I/O or
		// subprocess startup; on a cold cache, verify catalog digest provenance
		// before starting a one-shot sanitized probe subprocess.
		displayName := lazy.DisplayName()
		flows := []string{}
		caps := []string{}

		if hasCachedBin {
			if info, ok := lookupOrProbeVerifiedInfo(ctx, infoCache, binPath, name, verifyFn); ok && info != nil {
				displayName = info.DisplayName
				flows = flowsToStrings(info.Flows)
				caps = capabilitiesToStrings(info.Capabilities)
			}
		} else if infoCache != nil {
			if info := infoCache.Get(name); info != nil {
				displayName = info.DisplayName
				flows = flowsToStrings(info.Flows)
				caps = capabilitiesToStrings(info.Capabilities)
			}
		}

		return Detail{
			Name:         name,
			DisplayName:  displayName,
			Status:       StatusInstalled,
			Source:       source,
			Version:      cachedVer,
			Flows:        flows,
			Capabilities: caps,
		}
	}

	var loggedInPtr *bool
	if checkLiveStatus {
		loggedIn := false
		if st, err := handler.Status(ctx); err == nil && st != nil {
			loggedIn = st.Authenticated
		}
		loggedInPtr = boolPtr(loggedIn)
	}

	if lazy, isLazy := unwrapped.(*plugin.LazyAuthHandlerWrapper); isLazy && !lazy.IsInitialized() {
		displayName := lazy.DisplayName()
		flows := []string{}
		caps := []string{}
		if infoCache != nil {
			var cachedInfo *plugin.AuthHandlerInfo
			if hasCachedBin {
				cachedInfo, _ = infoCache.GetForBinary(name, binPath)
			} else {
				cachedInfo = infoCache.Get(name)
			}
			if cachedInfo != nil {
				displayName = cachedInfo.DisplayName
				flows = flowsToStrings(cachedInfo.Flows)
				caps = capabilitiesToStrings(cachedInfo.Capabilities)
			}
		}
		return Detail{
			Name:         name,
			DisplayName:  displayName,
			Status:       StatusInstalled,
			Source:       source,
			Version:      cachedVer,
			Flows:        flows,
			Capabilities: caps,
			LoggedIn:     loggedInPtr,
		}
	}

	rawFlows := handler.SupportedFlows()
	rawCaps := handler.Capabilities()
	displayName := handler.DisplayName()
	if displayName == "" {
		displayName = name
	}

	if source == SourcePlugin && hasStartupFP && infoCache != nil {
		_ = infoCache.PutForFingerprint(name, startupFP, plugin.AuthHandlerInfo{
			Name:         name,
			DisplayName:  displayName,
			Flows:        rawFlows,
			Capabilities: rawCaps,
		})
	}

	return Detail{
		Name:         name,
		DisplayName:  displayName,
		Status:       StatusInstalled,
		Source:       source,
		Version:      cachedVer,
		Flows:        flowsToStrings(rawFlows),
		Capabilities: capabilitiesToStrings(rawCaps),
		LoggedIn:     loggedInPtr,
	}
}

func wrapperBinaryProvenance(
	ctx context.Context,
	unwrapped auth.Handler,
	name, binaryName string,
) (binPath, version string, startupFP plugin.BinaryFingerprint, hasStartupFP bool, verifyFn func(context.Context) error) {
	switch w := unwrapped.(type) {
	case *plugin.LazyAuthHandlerWrapper:
		binPath = w.BinPath()
		version = w.Version()
		startupFP, hasStartupFP = w.BinaryFingerprint()
		verifyFn = func(vCtx context.Context) error {
			if w.HasVerifyBeforeStart() {
				return w.VerifyBinary(vCtx)
			}
			if binPath != "" {
				if res, fetcher, ok := ResolveCachedResult(vCtx, name, binaryName); ok &&
					filepath.Clean(res.Path) == filepath.Clean(binPath) {
					return verifyCachedFetchResult(vCtx, res, fetcher, binaryName)
				}
			}
			return nil
		}
	case *plugin.AuthHandlerWrapper:
		binPath = w.BinPath()
		version = w.Version()
		startupFP, hasStartupFP = w.BinaryFingerprint()
	}
	if binPath != "" && version == "" {
		if res, _, ok := ResolveCachedResult(ctx, name, binaryName); ok &&
			filepath.Clean(res.Path) == filepath.Clean(binPath) {
			version = res.Version
		}
	}
	return binPath, version, startupFP, hasStartupFP, verifyFn
}

func lookupOrProbeVerifiedInfo(
	ctx context.Context,
	infoCache *plugin.AuthHandlerInfoCache,
	binPath, name string,
	verifyFn func(context.Context) error,
) (*plugin.AuthHandlerInfo, bool) {
	if infoCache != nil {
		if cached, ok := infoCache.GetForBinary(name, binPath); ok {
			return cached, true
		}
	}
	if verifyFn != nil {
		if err := verifyFn(ctx); err != nil {
			logger.FromContext(ctx).V(1).Info("skipping cold auth-handler metadata probe: binary verification failed", "handler", name, "error", err)
			return nil, false
		}
	}
	fp, hasFP := plugin.StatBinaryFingerprint(binPath)
	info, err := plugin.ProbeAuthHandlerInfo(ctx, binPath, name)
	if err != nil || info == nil {
		return nil, false
	}
	if infoCache != nil && hasFP {
		_ = infoCache.PutForFingerprint(name, fp, *info)
	}
	return info, true
}

func detailFromCachedResult(
	ctx context.Context,
	name string,
	res plugin.FetchResult,
	fetcher *plugin.Fetcher,
	binaryName string,
	infoCache *plugin.AuthHandlerInfoCache,
	includeLoggedIn bool,
) Detail {
	displayName := name
	flows := []string{}
	caps := []string{}
	verifyFn := func(vCtx context.Context) error {
		return verifyCachedFetchResult(vCtx, res, fetcher, binaryName)
	}
	if info, ok := lookupOrProbeVerifiedInfo(ctx, infoCache, res.Path, name, verifyFn); ok && info != nil {
		displayName = info.DisplayName
		flows = flowsToStrings(info.Flows)
		caps = capabilitiesToStrings(info.Capabilities)
	}
	var loggedInPtr *bool
	if includeLoggedIn {
		loggedInPtr = boolPtr(false)
	}
	return Detail{
		Name:         name,
		DisplayName:  displayName,
		Status:       StatusInstalled,
		Source:       SourcePlugin,
		Version:      res.Version,
		Flows:        flows,
		Capabilities: caps,
		LoggedIn:     loggedInPtr,
	}
}

func isConfigPinned(ctx context.Context, cfg *config.Config, name string) bool {
	if cfg == nil || !isValidHandlerName(name) {
		return false
	}
	hc, ok := cfg.Auth.Handlers[name]
	if !ok || hc.Plugin == nil {
		return false
	}
	return handlerdep.IsKnown(ctx, name)
}

func isDisabledByPolicy(ctx context.Context, name string) bool {
	_, _, err := handlerdep.Resolve(ctx, name)
	return err != nil
}

func flowsToStrings(flows []auth.Flow) []string {
	out := make([]string, 0, len(flows))
	for _, f := range flows {
		out = append(out, string(f))
	}
	return out
}

func capabilitiesToStrings(caps []auth.Capability) []string {
	out := make([]string, 0, len(caps))
	for _, c := range caps {
		out = append(out, string(c))
	}
	return out
}

type catalogArtifactSummary struct {
	version     string
	semver      *semver.Version
	displayName string
}

func mergeCatalogArtifacts(ctx context.Context, dst map[string]catalogArtifactSummary, items []catalog.ArtifactInfo) {
	perCatalog := make(map[string]catalogArtifactSummary)
	for _, a := range items {
		name := a.Reference.Name
		if !isValidHandlerName(name) || isDisabledByPolicy(ctx, name) {
			continue
		}
		if _, alreadyFromHigherPriorityCatalog := dst[name]; alreadyFromHigherPriorityCatalog {
			continue
		}
		verStr := ""
		if a.Reference.Version != nil {
			verStr = a.Reference.Version.String()
		}
		disp := a.Annotations[catalog.AnnotationDisplayName]
		if disp == "" {
			disp = a.Annotations[catalog.AnnotationTitle]
		}
		if cur, exists := perCatalog[name]; exists {
			if a.Reference.Version == nil || (cur.semver != nil && !a.Reference.Version.GreaterThan(cur.semver)) {
				continue
			}
		}
		perCatalog[name] = catalogArtifactSummary{
			version:     verStr,
			semver:      a.Reference.Version,
			displayName: disp,
		}
	}
	for name, summary := range perCatalog {
		dst[name] = summary
	}
}

func listCatalogAuthHandlers(
	ctx context.Context,
	cfg *config.Config,
	authReg *auth.Registry,
	binaryName string,
) map[string]catalogArtifactSummary {
	lgr := *logger.FromContext(ctx)
	out := make(map[string]catalogArtifactSummary)

	localCatDir := filepath.Join(paths.DataHome(), settings.SanitizeBinaryName(binaryName), paths.CatalogDirName)
	if localCat, err := catalog.NewLocalCatalogAt(localCatDir, lgr); err == nil {
		if items, listErr := localCat.List(ctx, catalog.ArtifactKindAuthHandler, ""); listErr == nil {
			mergeCatalogArtifacts(ctx, out, items)
		}
	}

	if cfg == nil {
		return out
	}

	remoteCatalogs := authHandlerRemoteCatalogs(cfg)
	if len(remoteCatalogs) == 0 {
		return out
	}
	credCtx := ctx
	if binaryName != "" {
		if s, ok := settings.FromContext(ctx); ok && s != nil {
			sCopy := *s
			sCopy.BinaryName = binaryName
			credCtx = settings.IntoContext(credCtx, &sCopy)
		} else {
			credCtx = settings.IntoContext(credCtx, &settings.Run{BinaryName: binaryName})
		}
		credCtx = paths.WithAppName(credCtx, binaryName)
	}
	credStore, _ := catalog.NewCredentialStoreFromContext(credCtx, lgr)
	seenCatalogs := make(map[string]bool, len(remoteCatalogs))
	for _, catCfg := range remoteCatalogs {
		if catCfg.URL == "" || !catCfg.ServesArtifactKind(config.CatalogArtifactKindAuthHandler) {
			continue
		}
		dedupKey := catCfg.Name + "|" + catCfg.URL
		if seenCatalogs[dedupKey] {
			continue
		}
		seenCatalogs[dedupKey] = true

		rc, buildErr := catalog.BuildRemoteCatalogFromConfig(catCfg, credStore, authReg, lgr)
		if buildErr != nil {
			continue
		}
		items, listErr := rc.List(ctx, catalog.ArtifactKindAuthHandler, "")
		if listErr != nil {
			lgr.V(1).Info("failed to list catalog auth handlers", "catalog", catCfg.Name, "error", listErr)
			continue
		}
		mergeCatalogArtifacts(ctx, out, items)
	}

	return out
}

// authHandlerRemoteCatalogs returns configured OCI catalogs that can serve auth
// handlers in plugin-resolution priority order: user/embedder OCI catalogs in
// configuration order (excluding reserved local/official names), followed by
// the official catalog unless disabled.
func authHandlerRemoteCatalogs(cfg *config.Config) []config.CatalogConfig {
	if cfg == nil {
		return nil
	}
	var out []config.CatalogConfig
	for _, catCfg := range cfg.Catalogs {
		if catCfg.Name == config.CatalogNameLocal || catCfg.Name == config.CatalogNameOfficial {
			continue
		}
		if catCfg.Type != config.CatalogTypeOCI || catCfg.URL == "" || !catCfg.ServesArtifactKind(config.CatalogArtifactKindAuthHandler) {
			continue
		}
		out = append(out, catCfg)
	}
	if !cfg.Settings.DisableOfficialCatalog {
		if officialCfg, ok := cfg.GetCatalog(config.CatalogNameOfficial); ok &&
			officialCfg.Type == config.CatalogTypeOCI &&
			officialCfg.URL != "" &&
			officialCfg.ServesArtifactKind(config.CatalogArtifactKindAuthHandler) {
			out = append(out, *officialCfg)
		}
	}
	return out
}
