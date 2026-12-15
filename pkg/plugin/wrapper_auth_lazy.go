// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package plugin

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/oakwood-commons/scafctl/pkg/auth"
	authofficial "github.com/oakwood-commons/scafctl/pkg/auth/official"
	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/logger"
	"github.com/oakwood-commons/scafctl/pkg/solution"
)

// Compile-time interface checks.
var (
	_ auth.Handler        = (*LazyAuthHandlerWrapper)(nil)
	_ auth.TokenLister    = (*LazyAuthHandlerWrapper)(nil)
	_ auth.TokenPurger    = (*LazyAuthHandlerWrapper)(nil)
	_ auth.FlowDetector   = (*LazyAuthHandlerWrapper)(nil)
	_ auth.Configurer     = (*LazyAuthHandlerWrapper)(nil)
	_ auth.GroupsProvider = (*LazyAuthHandlerWrapper)(nil)
)

// lazyInitTimeout is the maximum time allowed for plugin initialization
// when triggered by metadata queries (SupportedFlows, Capabilities).
const lazyInitTimeout = 30 * time.Second

type reentrantInitChecker interface {
	checkReentrantInit(ctx context.Context) error
}

// lazyInitAttempt captures the immutable outcome of a single lazy plugin
// startup attempt so concurrent waiters read a race-free result even if a
// subsequent call retries after an error.
type lazyInitAttempt struct {
	done    chan struct{}
	wrapper *AuthHandlerWrapper
	err     error
}

// LazyAuthHandlerWrapper implements auth.Handler by deferring plugin subprocess
// startup until the first method that requires it. Name() and DisplayName() are
// served from static metadata, so registry.List() and registry.Has() work
// without any I/O.
type LazyAuthHandlerWrapper struct {
	name              string
	displayName       string
	binPath           string
	version           string
	debugLogging      bool
	verifyBeforeStart func(ctx context.Context) error

	// initFn starts the plugin subprocess and returns the real wrapper.
	// Failed attempts do not latch initDone, allowing later calls to retry.
	initFn func(ctx context.Context) (*AuthHandlerWrapper, error)

	initMu      sync.Mutex
	inflight    *lazyInitAttempt
	initDone    bool
	initLineage map[string]struct{}
	wrapper     atomic.Pointer[AuthHandlerWrapper]

	// baseCtx holds the wired application context captured from the first
	// context-bearing call (Login, ApplyOverrides, etc.). It is used as a
	// fallback by SupportedFlows/Capabilities instead of context.Background()
	// to ensure initialization has access to config, logger, and secret-store.
	baseCtxMu  sync.Mutex
	baseCtx    context.Context
	baseCtxSet bool
}

// LazyAuthHandlerConfig holds parameters needed to construct a lazy wrapper.
type LazyAuthHandlerConfig struct {
	// Name is the handler name (e.g., "entra").
	Name string

	// BinPath is the absolute path to the cached plugin binary.
	BinPath string

	// Version is the resolved plugin version for the cached binary when known.
	Version string

	// VerifyBeforeStart, when non-nil, is invoked before starting or probing
	// the plugin binary so catalog-backed cache hits verify their content
	// digest and signature policy prior to execution.
	VerifyBeforeStart func(ctx context.Context) error

	// PluginCfg is passed to ConfigureAuthHandler after startup.
	// Ignored when PluginCfgFn is set.
	PluginCfg *ProviderConfig

	// PluginCfgFn lazily builds the ProviderConfig only when the plugin
	// subprocess is actually started, avoiding eager asset/template rendering
	// on commands that never invoke the auth handler.
	PluginCfgFn func() *ProviderConfig

	// ClientOpts are options for the plugin client (e.g., host deps).
	ClientOpts []ClientOption

	// OfficialRegistry provides trusted domains for the handler.
	OfficialRegistry *authofficial.Registry
}

// NewLazyAuthHandlerWrapper creates a lazy auth handler that defers plugin
// startup until a method requiring the plugin is called.
func NewLazyAuthHandlerWrapper(cfg LazyAuthHandlerConfig) *LazyAuthHandlerWrapper {
	return &LazyAuthHandlerWrapper{
		name:              cfg.Name,
		displayName:       cfg.Name, // best we can do without starting the plugin
		binPath:           cfg.BinPath,
		version:           cfg.Version,
		debugLogging:      DebugLoggingEnabled(cfg.ClientOpts...),
		verifyBeforeStart: cfg.VerifyBeforeStart,
		initFn: func(ctx context.Context) (*AuthHandlerWrapper, error) {
			if cfg.VerifyBeforeStart != nil {
				if err := cfg.VerifyBeforeStart(ctx); err != nil {
					return nil, fmt.Errorf("verifying auth handler plugin %s: %w", cfg.Name, err)
				}
			}

			lgr := logger.FromContext(ctx)
			lgr.V(1).Info("lazy-starting auth handler plugin", "handler", cfg.Name, "path", cfg.BinPath)

			fp, hasFP := StatBinaryFingerprint(cfg.BinPath)
			client, err := NewAuthHandlerClient(cfg.BinPath, cfg.ClientOpts...)
			if err != nil {
				return nil, fmt.Errorf("starting auth handler plugin %s: %w", cfg.Name, err)
			}
			popInitLineage := client.authCallbackLineage().push(cfg.Name, "", false, lineageFromContext(ctx))
			defer popInitLineage()

			handlers, err := client.GetAuthHandlers(ctx)
			if err != nil {
				client.Kill()
				return nil, fmt.Errorf("getting handlers from plugin %s: %w", cfg.Name, err)
			}

			// Find the handler matching our name.
			for _, info := range handlers {
				if info.Name == cfg.Name {
					w, cfgErr := configureLazyWrapper(ctx, client, info, cfg)
					if cfgErr != nil {
						client.Kill()
						return nil, fmt.Errorf("starting auth handler plugin %s: %w", cfg.Name, cfgErr)
					}
					if hasFP {
						w.SetBinaryFingerprint(fp)
					}
					return w, nil
				}
			}

			client.Kill()
			return nil, fmt.Errorf("plugin %s does not expose handler %q", cfg.BinPath, cfg.Name)
		},
	}
}

// configureLazyWrapper builds and configures an AuthHandlerWrapper once the
// lazy plugin client has started and reported its matching AuthHandlerInfo.
// The only error is a *ProtocolVersionError, when the plugin reports a protocol
// version the host does not support; the client has then already stopped the
// plugin and no wrapper is returned. Any other failure to configure is logged
// and leaves the wrapper unconfigured.
func configureLazyWrapper(ctx context.Context, client *AuthHandlerClient, info AuthHandlerInfo, cfg LazyAuthHandlerConfig) (*AuthHandlerWrapper, error) {
	lgr := logger.FromContext(ctx)
	wrapper := NewAuthHandlerWrapper(client, info)
	if cfg.Version != "" {
		wrapper.SetVersion(cfg.Version)
	}

	// Resolve trusted domains (official + operator config) and fail
	// closed on device-code verification when none resolve. Official
	// handlers whose OAuth host is per-cluster (e.g. openshift) carry
	// no hardcoded domains and rely on this until
	// auth.handlers.<name>.trustedVerificationDomains is set.
	var cfgDomains, handlerDomains []string
	appCfg := config.FromContext(ctx)
	if appCfg != nil {
		cfgDomains = appCfg.Auth.TrustedVerificationDomains
		handlerDomains = appCfg.Auth.Handlers[cfg.Name].TrustedVerificationDomains
	}
	applyTrustedDomains(wrapper, cfg.Name, cfg.OfficialRegistry, cfgDomains, handlerDomains)

	pluginCfg := cfg.PluginCfg
	if cfg.PluginCfgFn != nil {
		pluginCfg = cfg.PluginCfgFn()
	}
	if pluginCfg != nil {
		wrapper.setHostConfig(hostConfig{
			Quiet:             pluginCfg.Quiet,
			NoColor:           pluginCfg.NoColor,
			BinaryName:        pluginCfg.BinaryName,
			Profile:           pluginCfg.Profile,
			GlobalProfile:     auth.GlobalProfileFromContext(ctx),
			AppConfig:         appCfg,
			AuthCallbackPages: pluginCfg.AuthCallbackPages,
			BaseSettings:      cloneSettingsMap(pluginCfg.Settings),
		})
		wrapper.configMu.Lock()
		wrapper.reconfiguring = true
		hostCfg := *pluginCfg
		hostCfg.Settings = maps.Clone(pluginCfg.Settings)
		hostCfg.HostServiceID = client.HostServiceID()
		injectAuthHandlerSettings(ctx, info.Name, &hostCfg)
		cfgCtx, endCfgLineage := wrapper.startLineageLocked(ctx, hostCfg.Profile, true)
		wrapper.configMu.Unlock()
		cfgErr := client.ConfigureAuthHandler(cfgCtx, info.Name, hostCfg)
		wrapper.configMu.Lock()
		endCfgLineage()
		wrapper.reconfiguring = false
		if cfgErr != nil {
			lgr.Info("failed to configure lazy auth handler",
				"handler", info.Name, "error", cfgErr)
		} else {
			wrapper.recordConfiguredLocked(hostCfg.Profile, hostCfg.Settings[info.Name])
		}
		wrapper.broadcastLocked()
		wrapper.configMu.Unlock()
		if isProtocolRejection(cfgErr) {
			return nil, cfgErr
		}
	} else if appCfg != nil || auth.GlobalProfileFromContext(ctx) != "" {
		wrapper.setHostConfig(hostConfig{
			GlobalProfile: auth.GlobalProfileFromContext(ctx),
			AppConfig:     appCfg,
		})
	}

	return wrapper, nil
}

func (l *LazyAuthHandlerWrapper) hasInitLineageLocked(lineage []string) bool {
	if len(lineage) == 0 || len(l.initLineage) == 0 {
		return false
	}
	for _, id := range lineage {
		if _, ok := l.initLineage[id]; ok {
			return true
		}
	}
	return false
}

func (l *LazyAuthHandlerWrapper) checkReentrantInit(ctx context.Context) error {
	l.initMu.Lock()
	defer l.initMu.Unlock()
	if l.inflight != nil && l.hasInitLineageLocked(lineageFromContext(ctx)) {
		return fmt.Errorf("plugin auth handler %s cannot invoke nested callback during lazy initialization", l.name)
	}
	return nil
}

// init starts the plugin if not already started. The provided context is used
// for the initialization call only; reentrant callbacks arriving from the
// active initialization lineage fail fast instead of deadlocking. Failed
// initialization attempts are not latched, allowing subsequent calls to retry.
func (l *LazyAuthHandlerWrapper) init(ctx context.Context) (*AuthHandlerWrapper, error) {
	l.storeBaseCtx(ctx)
	if w := l.wrapper.Load(); w != nil {
		return w, nil
	}

	l.initMu.Lock()
	if l.initDone {
		w := l.wrapper.Load()
		l.initMu.Unlock()
		return w, nil
	}
	if attempt := l.inflight; attempt != nil {
		if l.hasInitLineageLocked(lineageFromContext(ctx)) {
			l.initMu.Unlock()
			return nil, fmt.Errorf("plugin auth handler %s cannot invoke nested callback during lazy initialization", l.name)
		}
		l.initMu.Unlock()
		select {
		case <-attempt.done:
			return attempt.wrapper, attempt.err
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}

	attempt := &lazyInitAttempt{done: make(chan struct{})}
	l.inflight = attempt
	initID := newCallLineageID()
	initCtx := withCallbackLineage(ctx, initID)
	ids := lineageFromContext(initCtx)
	l.initLineage = make(map[string]struct{}, maxCallbackLineageDepth)
	for _, id := range ids {
		l.initLineage[id] = struct{}{}
	}
	l.initMu.Unlock()

	var (
		w   *AuthHandlerWrapper
		err error
	)
	if l.initFn != nil {
		w, err = l.initFn(initCtx)
	}
	if err == nil && w == nil {
		err = fmt.Errorf("auth handler plugin %s initialization returned nil wrapper", l.name)
	}

	l.initMu.Lock()
	attempt.wrapper = w
	attempt.err = err
	if err == nil && w != nil {
		l.wrapper.Store(w)
		l.initDone = true
	}
	l.inflight = nil
	l.initLineage = nil
	close(attempt.done)
	l.initMu.Unlock()

	return w, err
}

// storeBaseCtx captures the first non-background context for use by metadata
// methods that lack a context parameter. The captured context is stripped of
// cancellation and transient call lineage so that a single request context
// cannot later invalidate or taint metadata calls on this handler.
func (l *LazyAuthHandlerWrapper) storeBaseCtx(ctx context.Context) {
	if ctx != nil && ctx != context.Background() && ctx != context.TODO() {
		l.baseCtxMu.Lock()
		defer l.baseCtxMu.Unlock()
		if !l.baseCtxSet {
			l.baseCtx = withoutCallbackLineage(context.WithoutCancel(ctx))
			l.baseCtxSet = true
		}
	}
}

// getBaseCtx returns the stored base context, falling back to context.Background().
func (l *LazyAuthHandlerWrapper) getBaseCtx() context.Context {
	l.baseCtxMu.Lock()
	defer l.baseCtxMu.Unlock()
	if l.baseCtx != nil {
		return l.baseCtx
	}
	return context.Background()
}

// Client returns the underlying AuthHandlerClient, or nil if not yet initialized.
func (l *LazyAuthHandlerWrapper) Client() *AuthHandlerClient {
	if w := l.wrapper.Load(); w != nil {
		return w.Client()
	}
	return nil
}

// SetContext stores a wired application context for later use by metadata
// methods (SupportedFlows, Capabilities) that don't receive a context parameter.
// Only the first call takes effect.
func (l *LazyAuthHandlerWrapper) SetContext(ctx context.Context) {
	l.storeBaseCtx(ctx)
}

// IsInitialized reports whether the plugin subprocess has been started.
func (l *LazyAuthHandlerWrapper) IsInitialized() bool {
	return l.wrapper.Load() != nil
}

// DebugLoggingEnabled reports whether the lazy auth handler's plugin client
// options enable debug logging when the subprocess starts.
func (l *LazyAuthHandlerWrapper) DebugLoggingEnabled() bool {
	return l.debugLogging
}

// BinPath returns the plugin binary path backing this lazy wrapper.
func (l *LazyAuthHandlerWrapper) BinPath() string {
	if w := l.wrapper.Load(); w != nil {
		if p := w.BinPath(); p != "" {
			return p
		}
	}
	return l.binPath
}

// Version returns the resolved plugin version backing this lazy wrapper, or empty when unknown.
func (l *LazyAuthHandlerWrapper) Version() string {
	if w := l.wrapper.Load(); w != nil {
		if v := w.Version(); v != "" {
			return v
		}
	}
	return l.version
}

// HasVerifyBeforeStart reports whether a pre-execution verification callback is configured.
func (l *LazyAuthHandlerWrapper) HasVerifyBeforeStart() bool {
	return l != nil && l.verifyBeforeStart != nil
}

// VerifyBinary runs any configured pre-execution verification callback for the
// backing binary without starting the long-lived plugin subprocess.
func (l *LazyAuthHandlerWrapper) VerifyBinary(ctx context.Context) error {
	if l == nil || l.verifyBeforeStart == nil {
		return nil
	}
	return l.verifyBeforeStart(ctx)
}

// BinaryFingerprint returns the startup BinaryFingerprint of the initialized
// underlying wrapper when available.
func (l *LazyAuthHandlerWrapper) BinaryFingerprint() (BinaryFingerprint, bool) {
	if l == nil {
		return BinaryFingerprint{}, false
	}
	if w := l.wrapper.Load(); w != nil {
		return w.BinaryFingerprint()
	}
	return BinaryFingerprint{}, false
}

// --- auth.Handler (static, no plugin needed) ---

// Name implements auth.Handler.
func (l *LazyAuthHandlerWrapper) Name() string {
	return l.name
}

// DisplayName implements auth.Handler.
func (l *LazyAuthHandlerWrapper) DisplayName() string {
	// After initialization, use the real display name from the plugin.
	if w := l.wrapper.Load(); w != nil {
		return w.DisplayName()
	}
	return l.displayName
}

// SupportedFlows implements auth.Handler.
// This triggers plugin initialization because flow information is needed
// for command validation (e.g., determining which login flags to show).
func (l *LazyAuthHandlerWrapper) SupportedFlows() []auth.Flow {
	if w := l.wrapper.Load(); w != nil {
		return w.SupportedFlows()
	}
	ctx, cancel := context.WithTimeout(l.getBaseCtx(), lazyInitTimeout)
	defer cancel()
	w, err := l.init(ctx)
	if err != nil {
		return nil
	}
	return w.SupportedFlows()
}

// Capabilities implements auth.Handler.
// This triggers plugin initialization because capabilities determine which
// flags and validation rules apply (e.g., CapScopesOnTokenRequest controls
// whether --scope is accepted by 'auth token').
func (l *LazyAuthHandlerWrapper) Capabilities() []auth.Capability {
	if w := l.wrapper.Load(); w != nil {
		return w.Capabilities()
	}
	ctx, cancel := context.WithTimeout(l.getBaseCtx(), lazyInitTimeout)
	defer cancel()
	w, err := l.init(ctx)
	if err != nil {
		return nil
	}
	return w.Capabilities()
}

// --- auth.Configurer ---

// ApplyOverrides implements auth.Configurer.
// Triggers plugin initialization if needed, then delegates to the wrapper.
func (l *LazyAuthHandlerWrapper) ApplyOverrides(ctx context.Context, overrides map[string]string) error {
	if len(overrides) == 0 {
		return nil
	}
	w, err := l.init(ctx)
	if err != nil {
		return err
	}
	return w.ApplyOverrides(ctx, overrides)
}

// --- auth.Handler (requires plugin) ---

// Login implements auth.Handler.
func (l *LazyAuthHandlerWrapper) Login(ctx context.Context, opts auth.LoginOptions) (*auth.Result, error) {
	w, err := l.init(ctx)
	if err != nil {
		return nil, err
	}
	return w.Login(ctx, opts)
}

// Logout implements auth.Handler.
func (l *LazyAuthHandlerWrapper) Logout(ctx context.Context) error {
	w, err := l.init(ctx)
	if err != nil {
		return err
	}
	return w.Logout(ctx)
}

// Status implements auth.Handler.
func (l *LazyAuthHandlerWrapper) Status(ctx context.Context) (*auth.Status, error) {
	w, err := l.init(ctx)
	if err != nil {
		return nil, err
	}
	return w.Status(ctx)
}

// GetToken implements auth.Handler.
func (l *LazyAuthHandlerWrapper) GetToken(ctx context.Context, opts auth.TokenOptions) (*auth.Token, error) {
	w, err := l.init(ctx)
	if err != nil {
		return nil, err
	}
	return w.GetToken(ctx, opts)
}

// InjectAuth implements auth.Handler.
func (l *LazyAuthHandlerWrapper) InjectAuth(ctx context.Context, req *http.Request, opts auth.TokenOptions) error {
	w, err := l.init(ctx)
	if err != nil {
		return err
	}
	return w.InjectAuth(ctx, req, opts)
}

// --- auth.TokenLister ---

// ListCachedTokens implements auth.TokenLister.
func (l *LazyAuthHandlerWrapper) ListCachedTokens(ctx context.Context) ([]*auth.CachedTokenInfo, error) {
	w, err := l.init(ctx)
	if err != nil {
		return nil, err
	}
	return w.ListCachedTokens(ctx)
}

// --- auth.TokenPurger ---

// PurgeExpiredTokens implements auth.TokenPurger.
func (l *LazyAuthHandlerWrapper) PurgeExpiredTokens(ctx context.Context) (int, error) {
	w, err := l.init(ctx)
	if err != nil {
		return 0, err
	}
	return w.PurgeExpiredTokens(ctx)
}

// --- auth.FlowDetector ---

// DetectAvailableFlows implements auth.FlowDetector.
func (l *LazyAuthHandlerWrapper) DetectAvailableFlows(ctx context.Context) ([]auth.FlowAvailability, error) {
	w, err := l.init(ctx)
	if err != nil {
		return nil, err
	}
	return w.DetectAvailableFlows(ctx)
}

// --- auth.GroupsProvider ---

// GetGroups implements auth.GroupsProvider.
func (l *LazyAuthHandlerWrapper) GetGroups(ctx context.Context) ([]string, error) {
	w, err := l.init(ctx)
	if err != nil {
		return nil, err
	}
	return w.GetGroups(ctx)
}

func (l *LazyAuthHandlerWrapper) ActivateServerMode(ctx context.Context, settings json.RawMessage) error {
	w, err := l.init(ctx)
	if err != nil {
		return err
	}
	return w.ActivateServerMode(ctx, settings)
}

// ResolveAuthHandlerCachedOrFetch resolves an auth-handler plugin binary by
// consulting resolveCached first (with zero network I/O) before checking
// cooldown or invoking fetchRemote. This allows out-of-band plugin
// installations or logins to satisfy lookups immediately even when an earlier
// network fetch recorded a failure cooldown.
func ResolveAuthHandlerCachedOrFetch(
	ctx context.Context,
	name string,
	dep solution.PluginDependency,
	cooldown *FetchCooldown,
	resolveCached func(ctx context.Context, dep solution.PluginDependency) (FetchResult, bool, error),
	fetchRemote func(ctx context.Context, dep solution.PluginDependency) ([]FetchResult, error),
) ([]FetchResult, error) {
	if resolveCached != nil {
		if cached, ok, err := resolveCached(ctx, dep); err == nil && ok {
			return []FetchResult{cached}, nil
		}
	}
	if cooldown != nil && cooldown.OnCooldown(name) {
		return nil, fmt.Errorf("auth handler %q fetch on cooldown", name)
	}
	results, err := fetchRemote(ctx, dep)
	if err != nil {
		if cooldown != nil {
			_ = cooldown.RecordFailure(name)
		}
		return nil, fmt.Errorf("fetching auth handler plugin %q: %w", name, err)
	}
	return results, nil
}

// EffectiveHostConfig returns the active host configuration for d, consulting
// any live reload binding attached via BindAuthRegistryLiveHost before falling
// back to the startup HostConfig.
func (d *HostServiceDeps) EffectiveHostConfig() *config.Config {
	return d.effectiveHostConfig()
}
