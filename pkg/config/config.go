// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/oakwood-commons/scafctl/pkg/fs"
	"github.com/oakwood-commons/scafctl/pkg/paths"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/spf13/viper"
	"gopkg.in/yaml.v3"
)

const (
	// DefaultConfigFileName is the default config file name (without extension).
	DefaultConfigFileName = "config"

	// DefaultConfigFileType is the default config file type.
	DefaultConfigFileType = "yaml"

	// ConfigDirName is the drop-in directory (relative to the config file's
	// directory) whose *.yaml/*.yml fragments are merged in lexical order
	// between the embedder base layer and the user's config file.
	ConfigDirName = "config.d"

	// EnvPrefix is the environment variable prefix.
	EnvPrefix = "SCAFCTL"

	// LockedProvidersPolicyEnvSuffix is appended to the binary's safe environment
	// prefix when spawning functional-test child processes under active host
	// provider restrictions so child CLI flags cannot weaken inherited policy.
	LockedProvidersPolicyEnvSuffix = "_LOCKED_PROVIDERS_POLICY"
)

var (
	globalConfig            *Config
	globalConfigMu          sync.Mutex
	globalConfigInitialized bool
	globalConfigErr         error
)

// ManagerOption configures a Manager.
type ManagerOption func(*Manager)

// WithBaseConfig sets an embedded configuration layer that is merged after
// built-in defaults but before the user's config file. This allows embedders
// to ship organization-specific defaults without overwriting user config.
// The bytes must be valid YAML.
func WithBaseConfig(data []byte) ManagerOption {
	return func(m *Manager) {
		m.baseConfig = data
	}
}

// WithEnvPrefix overrides the default environment variable prefix ("SCAFCTL").
// The prefix is normalized to a safe env var format (upper-cased, hyphens/dots replaced with underscores).
func WithEnvPrefix(prefix string) ManagerOption {
	return func(m *Manager) {
		m.envPrefix = settings.SafeEnvPrefix(prefix)
	}
}

// WithAppName scopes default XDG config, catalog, and cache paths on Manager
// to the given binary/application name without requiring global paths.SetAppName.
func WithAppName(name string) ManagerOption {
	return func(m *Manager) {
		if name != "" {
			m.appName = settings.SanitizeBinaryName(name)
		}
	}
}

// WithDisableOfficialCatalog sets the embedder default for Settings.DisableOfficialCatalog.
func WithDisableOfficialCatalog(disable bool) ManagerOption {
	return func(m *Manager) {
		m.disableOfficialCatalog = disable
	}
}

// WithDisableEmbeddedAuthDefaults sets the embedder default for Settings.DisableEmbeddedAuthDefaults.
func WithDisableEmbeddedAuthDefaults(disable bool) ManagerOption {
	return func(m *Manager) {
		m.disableEmbeddedAuthDefaults = disable
	}
}

// WithDisableOfficialProviders sets the embedder default for Settings.DisableOfficialProviders.
func WithDisableOfficialProviders(disable bool) ManagerOption {
	return func(m *Manager) {
		m.disableOfficialProviders = disable
	}
}

// WithDisableOfficialAuthHandlers sets the embedder default for Settings.DisableOfficialAuthHandlers.
func WithDisableOfficialAuthHandlers(disable bool) ManagerOption {
	return func(m *Manager) {
		m.disableOfficialAuthHandlers = disable
	}
}

// WithCLIProviderPolicy applies transient CLI flag overrides (--allow-providers
// and --deny-providers) at the highest precedence layer during Load() without
// persisting them to disk on Save().
func WithCLIProviderPolicy(allowedSet bool, allowed []string, deniedSet bool, denied []string) ManagerOption {
	return func(m *Manager) {
		m.cliAllowedProvidersSet = allowedSet
		m.cliAllowedProviders = slices.Clone(allowed)
		m.cliDeniedProvidersSet = deniedSet
		m.cliDeniedProviders = slices.Clone(denied)
	}
}

// Manager handles configuration loading and access.
//
// Manager is not safe for concurrent use by multiple goroutines. Load, Save,
// Set, Delete, Sources, and EnvOverrides all read or write shared state
// without synchronization; callers must ensure single-goroutine access.
type Manager struct {
	v                           *viper.Viper
	configPath                  string
	baseConfig                  []byte
	envPrefix                   string
	appName                     string
	disableOfficialCatalog      bool
	disableEmbeddedAuthDefaults bool
	disableOfficialProviders    bool
	disableOfficialAuthHandlers bool
	cliAllowedProvidersSet      bool
	cliAllowedProviders         []string
	cliDeniedProvidersSet       bool
	cliDeniedProviders          []string
	parsedProviders             ProvidersPolicyConfig
	config                      *Config

	// dropIn holds the merged config.d fragment values (lowercased keys), and
	// userSettings holds the values read from the user's config file alone. Save
	// uses them to avoid baking tooling-supplied drop-in values into the user's
	// config file, which would defeat config.d layering.
	baseSettings     map[string]any
	fragmentSettings map[string]any
	dropIn           map[string]any
	userSettings     map[string]any

	// lowerCustomOAuth2 records auth.customOAuth2 entries supplied by WithBaseConfig
	// and config.d fragments before merging the user's config.yaml, and
	// userCustomOAuth2 tracks handler names explicitly owned by config.yaml.
	lowerCustomOAuth2 []CustomOAuth2Config
	userCustomOAuth2  map[string]struct{}

	// setDiscoveryFields tracks discovery subkeys ("actionFiles",
	// "additionalFileNames") mutated via Set during the current session so an
	// explicitly cleared slice is persisted as [] rather than omitted.
	setDiscoveryFields map[string]struct{}
	setProvidersFields map[string]struct{}
	setTelemetryFields map[string]bool
	setUserOverrides   map[string]any
}

// NewManager creates a new configuration manager.
// If configPath is empty, the XDG-compliant default path will be used.
func NewManager(configPath string, opts ...ManagerOption) *Manager {
	m := &Manager{
		configPath: configPath,
		envPrefix:  EnvPrefix,
	}
	for _, opt := range opts {
		opt(m)
	}

	v := viper.New()
	v.SetConfigType(DefaultConfigFileType)
	v.SetConfigPermissions(0o600)
	v.SetEnvPrefix(m.envPrefix)
	v.SetEnvKeyReplacer(strings.NewReplacer(".", "_"))
	v.AutomaticEnv()
	m.v = v

	return m
}

// Load loads the configuration from file and environment.
func (m *Manager) Load() (*Config, error) {
	// Determine config path
	configPath := m.configPath
	if configPath == "" {
		var err error
		configPath, err = paths.ConfigFileFor(m.appName)
		if err != nil {
			return nil, fmt.Errorf("failed to determine config path: %w", err)
		}
	}

	// Set config file
	m.v.SetConfigFile(configPath)

	// Set defaults
	m.setDefaults()

	// Merge embedder base config (after defaults, before user file) and record
	// its YAML map in m.dropIn so Save/SaveAs prune unchanged embedder defaults
	// (such as telemetry.headers or caCert) instead of baking them into the
	// user's config.yaml.
	m.baseSettings = nil
	m.fragmentSettings = nil
	m.dropIn = nil
	if len(m.baseConfig) > 0 {
		if err := m.v.MergeConfig(bytes.NewReader(m.baseConfig)); err != nil {
			return nil, fmt.Errorf("failed to merge base config: %w", err)
		}
		var baseMap map[string]any
		if err := yaml.Unmarshal(m.baseConfig, &baseMap); err == nil && len(baseMap) > 0 {
			normalizeRawTelemetryHeaders(baseMap)
			m.baseSettings = cloneNestedMap(baseMap)
			m.dropIn = baseMap
		}
	}

	// Merge drop-in config fragments from the config.d directory (after the
	// embedder base layer, before the user's config file). Fragments are
	// merged in lexical filename order, so later files override earlier ones.
	// Precedence: defaults -> base -> config.d -> config.yaml -> env -> flags.
	if err := m.mergeConfigDir(filepath.Dir(configPath)); err != nil {
		return nil, err
	}

	// Capture lower-layer auth.customOAuth2 entries (WithBaseConfig + config.d)
	// before merging config.yaml, and capture the user config file's own values
	// so Save can avoid baking lower-layer entries into config.yaml.
	m.lowerCustomOAuth2 = extractViperCustomOAuth2(m.v)
	m.userSettings = readUserSettings(configPath)
	m.userCustomOAuth2 = extractUserCustomOAuth2Names(m.userSettings)
	m.setDiscoveryFields = nil
	m.setProvidersFields = nil
	m.setTelemetryFields = nil
	m.setUserOverrides = nil

	// Read user config file (not an error if it doesn't exist).
	// MergeInConfig is used unconditionally so that when a base config layer
	// is present the user file merges on top rather than replacing it.
	// When no base config exists MergeInConfig behaves identically to
	// ReadInConfig.
	if err := m.v.MergeInConfig(); err != nil {
		var configFileNotFoundError viper.ConfigFileNotFoundError
		if !errors.As(err, &configFileNotFoundError) && !os.IsNotExist(err) {
			return nil, fmt.Errorf("failed to read config file: %w", err)
		}
	}

	// Unmarshal into struct
	var cfg Config
	if err := m.v.Unmarshal(&cfg); err != nil {
		return nil, fmt.Errorf("failed to parse config: %w", err)
	}

	// Viper/mapstructure drops struct pointers when all fields are zero-valued.
	// This means `auth.github: { profiles: { work: {} } }` round-trips as
	// Auth.GitHub == nil. Fix up by checking the raw viper data for auth
	// handler entries and profile keys that were lost during unmarshal.
	restoreAuthProfileEntries(m.v, &cfg)

	// Viper replaces arrays entirely when merging config files, so lower-layer
	// customOAuth2 entries (WithBaseConfig / config.d) and default catalogs
	// would otherwise be lost when config.yaml supplies its own slice.
	mergeLowerLayerCustomOAuth2(&cfg, m.lowerCustomOAuth2, m.userSettings)
	mergeDefaultCatalogEntriesFor(&cfg, m.appName)
	normalizeDiscoveryEntries(&cfg.Discovery)
	normalizeRequestContextEntries(&cfg.APIServer.RequestContext)
	if m.cliAllowedProvidersSet {
		cfg.Providers.Allowed = slices.Clone(m.cliAllowedProviders)
	}
	if m.cliDeniedProvidersSet {
		cfg.Providers.Denied = slices.Clone(m.cliDeniedProviders)
	}
	normalizeProvidersPolicyEntries(&cfg.Providers)
	cfg.Providers.PolicySources = m.resolveProvidersPolicySources(configPath)
	lockedErr := ApplyLockedProvidersEnv(m.envPrefix, &cfg.Providers)
	m.parsedProviders = ProvidersPolicyConfig{
		Allowed:         slices.Clone(cfg.Providers.Allowed),
		Denied:          slices.Clone(cfg.Providers.Denied),
		AllowedCatalogs: slices.Clone(cfg.Providers.AllowedCatalogs),
		AllowExternal:   cloneBoolPtr(cfg.Providers.AllowExternal),
		PolicySources:   cfg.Providers.PolicySources,
	}
	if lockedErr != nil {
		return nil, fmt.Errorf("invalid config: providers: %w", lockedErr)
	}
	cfg.Telemetry.Headers = lowerHeaderMap(cfg.Telemetry.Headers)

	// Validate configuration
	if err := cfg.Validate(); err != nil {
		return nil, fmt.Errorf("invalid config: %w", err)
	}

	m.config = &cfg
	m.syncEffectiveCustomOAuth2OnLoad()
	return &cfg, nil
}

// DirFragments returns the config.d fragment file paths located next to
// the main config file, in the same lexical order the loader merges them.
// baseDir is the directory containing the config file (i.e. the parent of the
// config.d directory). Both *.yaml and *.yml fragments are included. A missing
// or empty config.d directory yields a nil slice and no error.
//
// This is the single source of truth for config.d discovery: mergeConfigDir
// consumes it during load, and the `config paths` command uses it to list the
// fragments that are actually read. Keeping one implementation prevents the
// listing from drifting from the merge behavior.
func DirFragments(baseDir string) ([]string, error) {
	if baseDir == "" {
		return nil, nil
	}
	dir := filepath.Join(baseDir, ConfigDirName)

	var fragments []string
	for _, pattern := range []string{"*.yaml", "*.yml"} {
		matches, err := filepath.Glob(filepath.Join(dir, pattern))
		if err != nil {
			return nil, fmt.Errorf("failed to scan %s: %w", dir, err)
		}
		fragments = append(fragments, matches...)
	}
	sort.Strings(fragments)
	return fragments, nil
}

// mergeConfigDir merges every *.yaml/*.yml fragment in the config.d directory
// located next to the main config file. Fragments are merged in lexical
// filename order (later files override earlier ones). A missing config.d
// directory is not an error; individual fragments that fail to parse are.
func (m *Manager) mergeConfigDir(baseDir string) error {
	fragments, err := DirFragments(baseDir)
	if err != nil {
		return err
	}
	if len(fragments) == 0 {
		return nil
	}

	// Track drop-in values (parsed with documented yaml-tag casing) so Save can
	// identify and skip them, keeping WithBaseConfig and config.d fragments out
	// of the persisted user config file. Deep-merged in lexical order to mirror
	// the viper merge.
	dropMap := map[string]any{}
	if len(m.dropIn) > 0 {
		deepMergeMap(dropMap, m.dropIn)
	}
	fragOnly := map[string]any{}

	for _, fragment := range fragments {
		data, err := os.ReadFile(fragment) //nolint:gosec // path derived from trusted config dir
		if err != nil {
			return fmt.Errorf("failed to read config fragment %s: %w", fragment, err)
		}
		if err := m.v.MergeConfig(bytes.NewReader(data)); err != nil {
			return fmt.Errorf("failed to merge config fragment %s: %w", fragment, err)
		}
		var fragMap map[string]any
		if err := yaml.Unmarshal(data, &fragMap); err != nil {
			return fmt.Errorf("failed to parse config fragment %s: %w", fragment, err)
		}
		normalizeRawTelemetryHeaders(fragMap)
		deepMergeMap(fragOnly, cloneNestedMap(fragMap))
		deepMergeMap(dropMap, fragMap)
	}
	m.fragmentSettings = fragOnly
	m.dropIn = dropMap
	return nil
}

// deepMergeMap recursively merges src into dst, with src winning on conflicts.
// Nested maps are merged; all other values (including slices) are replaced.
func deepMergeMap(dst, src map[string]any) {
	for k, v := range src {
		if sv, ok := v.(map[string]any); ok {
			if dv, ok := dst[k].(map[string]any); ok {
				deepMergeMap(dv, sv)
				continue
			}
		}
		dst[k] = v
	}
}

// readUserSettings reads the user's config file alone (excluding defaults, the
// embedder base layer, config.d, and env vars) and returns its settings map
// keyed by documented (yaml-tag) names. A missing or unreadable file yields nil.
func readUserSettings(configPath string) map[string]any {
	if configPath == "" {
		return nil
	}
	data, err := os.ReadFile(configPath) //nolint:gosec // path is the configured config file
	if err != nil {
		return nil
	}
	var settings map[string]any
	if err := yaml.Unmarshal(data, &settings); err != nil {
		return nil
	}
	normalizeRawTelemetryHeaders(settings)
	return settings
}

// TelemetryHeaderKey extracts the normalized header name for "telemetry.headers.<name>".
func TelemetryHeaderKey(key string) (string, bool) {
	k, ok := strings.CutPrefix(strings.ToLower(strings.TrimSpace(key)), "telemetry.headers.")
	k = strings.TrimSpace(k)
	return k, ok && k != ""
}

func lowerHeaderMap(in map[string]string) map[string]string {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]string, len(in))
	for k, v := range in {
		out[strings.ToLower(strings.TrimSpace(k))] = v
	}
	return out
}

func normalizeRawTelemetryHeaders(root map[string]any) {
	for tk, tv := range root {
		tm, ok := tv.(map[string]any)
		if !ok || !strings.EqualFold(tk, "telemetry") {
			continue
		}
		for hk, hv := range tm {
			if hm, isMap := hv.(map[string]any); isMap && strings.EqualFold(hk, "headers") {
				norm := make(map[string]any, len(hm))
				for k, v := range hm {
					if v != nil {
						norm[strings.ToLower(strings.TrimSpace(k))] = fmt.Sprint(v)
					}
				}
				delete(tm, hk)
				tm["headers"] = norm
				break
			}
		}
		if tk != "telemetry" {
			delete(root, tk)
			root["telemetry"] = tm
		}
		return
	}
}

// setDefaults sets default configuration values.
func (m *Manager) setDefaults() {
	// Settings defaults
	if m.disableOfficialCatalog {
		m.v.SetDefault("settings.defaultCatalog", "")
	} else {
		m.v.SetDefault("settings.defaultCatalog", CatalogNameOfficial)
	}
	m.v.SetDefault("settings.noColor", false)
	m.v.SetDefault("settings.quiet", false)
	m.v.SetDefault("settings.disableOfficialCatalog", m.disableOfficialCatalog)
	m.v.SetDefault("settings.disableEmbeddedAuthDefaults", m.disableEmbeddedAuthDefaults)
	m.v.SetDefault("settings.disableOfficialProviders", m.disableOfficialProviders)
	m.v.SetDefault("settings.disableOfficialAuthHandlers", m.disableOfficialAuthHandlers)
	m.v.SetDefault("catalogs", defaultCatalogsFor(m.appName, m.disableOfficialCatalog))

	// Logging defaults
	m.v.SetDefault("logging.level", "none")
	m.v.SetDefault("logging.format", LoggingFormatConsole)
	m.v.SetDefault("logging.timestamps", true)
	m.v.SetDefault("logging.enableProfiling", false)

	// Telemetry defaults
	m.v.SetDefault("telemetry.endpoint", "")
	m.v.SetDefault("telemetry.protocol", "")
	m.v.SetDefault("telemetry.insecure", false)
	m.v.SetDefault("telemetry.serviceName", "")
	m.v.SetDefault("telemetry.samplerType", settings.DefaultOTelSamplerType)
	m.v.SetDefault("telemetry.samplerArg", settings.DefaultOTelSamplerArg)
	m.v.SetDefault("telemetry.caFile", "")
	m.v.SetDefault("telemetry.caCert", "")
	m.v.SetDefault("telemetry.authProvider", "")
	m.v.SetDefault("telemetry.authScope", "")
	m.v.SetDefault("telemetry.shutdownTimeout", "")

	httpCacheDir := settings.DefaultHTTPCacheDir()
	httpCacheKeyPrefix := settings.DefaultHTTPCacheKeyPrefix
	buildCacheDir := settings.DefaultBuildCacheDir()
	pluginCacheDir := settings.DefaultPluginCacheDir()
	if m.appName != "" {
		httpCacheDir = settings.HTTPCacheDirFor(m.appName)
		httpCacheKeyPrefix = settings.HTTPCacheKeyPrefixFor(m.appName)
		buildCacheDir = settings.BuildCacheDirFor(m.appName)
		pluginCacheDir = settings.PluginCacheDirFor(m.appName)
	}

	// HTTP client defaults - all values from settings package
	m.v.SetDefault("httpClient.timeout", settings.DefaultHTTPTimeout.String())
	m.v.SetDefault("httpClient.retryMax", settings.DefaultHTTPRetryMax)
	m.v.SetDefault("httpClient.retryWaitMin", settings.DefaultHTTPRetryWaitMinimum.String())
	m.v.SetDefault("httpClient.retryWaitMax", settings.DefaultHTTPRetryWaitMaximum.String())
	m.v.SetDefault("httpClient.enableCache", true)
	m.v.SetDefault("httpClient.cacheType", HTTPClientCacheTypeFilesystem)
	m.v.SetDefault("httpClient.cacheDir", httpCacheDir)
	m.v.SetDefault("httpClient.cacheTTL", settings.DefaultHTTPCacheTTL.String())
	m.v.SetDefault("httpClient.cacheKeyPrefix", httpCacheKeyPrefix)
	m.v.SetDefault("httpClient.maxCacheFileSize", settings.DefaultMaxCacheFileSize)
	m.v.SetDefault("httpClient.memoryCacheSize", settings.DefaultMemoryCacheSize)
	m.v.SetDefault("httpClient.enableCircuitBreaker", false)
	m.v.SetDefault("httpClient.circuitBreakerMaxFailures", settings.DefaultCircuitBreakerMaxFailures)
	m.v.SetDefault("httpClient.circuitBreakerOpenTimeout", settings.DefaultCircuitBreakerOpenTimeout.String())
	m.v.SetDefault("httpClient.circuitBreakerHalfOpenMaxRequests", settings.DefaultCircuitBreakerHalfOpenRequests)

	// Destination-address policy has no SetDefault: "unset" is meaningful and
	// distinct from false, and an unset allowlist is distinct from an empty
	// one. AutomaticEnv only reaches keys Viper already knows, and Unmarshal
	// skips the rest, so these are bound explicitly -- otherwise they could be
	// set only from a config file. The local-development override
	// (<PREFIX>_HTTPCLIENT_ALLOWPRIVATEIPS=true) depends on this binding.
	for _, key := range []string{
		"httpClient.allowPrivateIPs",
		"httpClient.allowedPrivateCIDRs",
		"httpClient.trustProxyResolution",
		"httpClient.trustedProxy",
		"telemetry.enabled",
		"telemetry.headers",
		"auth.browser",
		"auth.git.allowInsecureHttp",
		"discovery.actionFiles",
		"discovery.additionalFileNames",
		"providers.allowed",
		"providers.denied",
		"apiServer.requestContext.allowedHeaders",
		"apiServer.requestContext.includePII",
		"apiServer.requestContext.trustProxy",
	} {
		// Errors only when called with no key, which cannot happen here.
		_ = m.v.BindEnv(key)
	}
	_ = m.v.BindEnv("providers.allowExternal", m.envPrefix+"_PROVIDERS_ALLOW_EXTERNAL", m.envPrefix+"_PROVIDERS_ALLOWEXTERNAL")
	_ = m.v.BindEnv("providers.allowedCatalogs", m.envPrefix+"_PROVIDERS_ALLOWED_CATALOGS", m.envPrefix+"_PROVIDERS_ALLOWEDCATALOGS")
	m.v.SetDefault("httpClient.enableCompression", true)

	// CEL defaults - all values from settings package
	m.v.SetDefault("cel.cacheSize", settings.DefaultCELCacheSize)
	m.v.SetDefault("cel.costLimit", settings.DefaultCELCostLimit)
	m.v.SetDefault("cel.useASTBasedCaching", false)
	m.v.SetDefault("cel.enableMetrics", true)

	// Go template defaults - all values from settings package
	m.v.SetDefault("goTemplate.cacheSize", settings.DefaultGoTemplateCacheSize)
	m.v.SetDefault("goTemplate.enableMetrics", true)

	// Resolver defaults - all values from settings package
	m.v.SetDefault("resolver.timeout", settings.DefaultResolverTimeout.String())
	m.v.SetDefault("resolver.phaseTimeout", settings.DefaultPhaseTimeout.String())
	m.v.SetDefault("resolver.maxConcurrency", 0)
	m.v.SetDefault("resolver.warnValueSize", settings.DefaultWarnValueSize)
	m.v.SetDefault("resolver.maxValueSize", settings.DefaultMaxValueSize)
	m.v.SetDefault("resolver.validateAll", false)

	// Action defaults - all values from settings package
	m.v.SetDefault("action.defaultTimeout", settings.DefaultActionTimeout.String())
	m.v.SetDefault("action.gracePeriod", settings.DefaultGracePeriod.String())
	m.v.SetDefault("action.maxConcurrency", 0)
	m.v.SetDefault("action.outputDir", "")
	m.v.SetDefault("action.ciOutput", settings.DefaultActionCIOutput)

	// Build defaults - all values from settings package
	m.v.SetDefault("build.enableCache", true)
	m.v.SetDefault("build.cacheDir", buildCacheDir)
	m.v.SetDefault("build.autoCacheRemoteArtifacts", true)

	// API Server defaults
	m.v.SetDefault("apiServer.rateLimit.global", &APIRateLimitEntry{
		MaxRequests: settings.DefaultAPIRateLimitMaxRequests,
		Window:      settings.DefaultAPIRateLimitWindow,
		TrustProxy:  false,
	})
	m.v.SetDefault("build.pluginCacheDir", pluginCacheDir)
}

// defaultCatalogsFor returns the built-in default catalog entries for appName.
// Values are read from the embedded defaults.yaml; hardcoded constants serve
// as fallbacks when the embedded config is missing or unparseable.
func defaultCatalogsFor(appName string, disableOfficial bool) []CatalogConfig {
	catalogDir := paths.CatalogDirFor(appName)
	var list []CatalogConfig
	if embedded := EmbeddedCatalogDefaults(); len(embedded) > 0 {
		list = make([]CatalogConfig, 0, len(embedded))
		for i := range embedded {
			if disableOfficial && embedded[i].Name == CatalogNameOfficial {
				continue
			}
			if embedded[i].Type == CatalogTypeFilesystem && embedded[i].Path == "" {
				embedded[i].Path = catalogDir
			}
			list = append(list, embedded[i])
		}
		return list
	}

	// Fallback when embedded defaults are absent.
	list = []CatalogConfig{
		{
			Name: CatalogNameLocal,
			Type: CatalogTypeFilesystem,
			Path: catalogDir,
		},
	}
	if !disableOfficial {
		list = append(list, CatalogConfig{
			Name:         CatalogNameOfficial,
			Type:         CatalogTypeOCI,
			URL:          DefaultOfficialCatalogURL,
			AuthProvider: "github",
		})
	}
	return list
}

// mergeDefaultCatalogEntries ensures built-in default catalog entries are
// present in cfg.Catalogs.
func mergeDefaultCatalogEntries(cfg *Config) {
	mergeDefaultCatalogEntriesFor(cfg, "")
}

// mergeDefaultCatalogEntriesFor ensures built-in default catalog entries are
// present in cfg.Catalogs while honoring cfg.Settings.DisableOfficialCatalog
// regardless of which layer (RootOptions, ConfigDefaults, config.yaml, or env)
// enabled it.
func mergeDefaultCatalogEntriesFor(cfg *Config, appName string) {
	defaults := defaultCatalogsFor(appName, false)
	defaultsByName := make(map[string]CatalogConfig, len(defaults))
	for _, dc := range defaults {
		defaultsByName[dc.Name] = dc
	}

	if cfg.Settings.DisableOfficialCatalog {
		filtered := cfg.Catalogs[:0]
		for _, cat := range cfg.Catalogs {
			if cat.Name == CatalogNameOfficial {
				continue
			}
			filtered = append(filtered, cat)
		}
		cfg.Catalogs = filtered
	}

	// Enforce reserved entries and backfill non-reserved entries.
	seen := make(map[string]struct{}, len(cfg.Catalogs))
	for i := range cfg.Catalogs {
		seen[cfg.Catalogs[i].Name] = struct{}{}
		dc, ok := defaultsByName[cfg.Catalogs[i].Name]
		if !ok {
			continue
		}
		if IsReservedCatalogName(cfg.Catalogs[i].Name) {
			// Reserved: overwrite all fields from defaults.
			cfg.Catalogs[i] = dc
			continue
		}
		// Non-reserved: backfill missing fields only.
		if cfg.Catalogs[i].Type == "" {
			cfg.Catalogs[i].Type = dc.Type
		}
		if cfg.Catalogs[i].Path == "" && dc.Path != "" {
			cfg.Catalogs[i].Path = dc.Path
		}
		if cfg.Catalogs[i].URL == "" && dc.URL != "" {
			cfg.Catalogs[i].URL = dc.URL
		}
		if cfg.Catalogs[i].AuthProvider == "" && dc.AuthProvider != "" {
			cfg.Catalogs[i].AuthProvider = dc.AuthProvider
		}
	}

	// Append entirely missing defaults.
	for _, dc := range defaults {
		if _, ok := seen[dc.Name]; ok {
			continue
		}
		if dc.Name == CatalogNameOfficial && cfg.Settings.DisableOfficialCatalog {
			continue
		}
		cfg.Catalogs = append(cfg.Catalogs, dc)
	}

	// When the official catalog is disabled and defaultCatalog was left unset
	// or still pointed at "official", select a valid fallback catalog.
	if cfg.Settings.DisableOfficialCatalog &&
		(cfg.Settings.DefaultCatalog == "" || cfg.Settings.DefaultCatalog == CatalogNameOfficial) {
		var fallback string
		for _, cat := range cfg.Catalogs {
			if cat.Name != CatalogNameLocal && cat.Name != "" {
				fallback = cat.Name
				break
			}
		}
		if fallback == "" {
			for _, cat := range cfg.Catalogs {
				if cat.Name == CatalogNameLocal {
					fallback = CatalogNameLocal
					break
				}
			}
		}
		cfg.Settings.DefaultCatalog = fallback
	}
}

// normalizeDiscoveryEntries trims incidental whitespace around comma-separated
// environment-variable entries (e.g. "pipeline.yaml, workflow.yaml") while
// preserving empty or whitespace-only elements so Validate rejects them cleanly.
func normalizeDiscoveryEntries(d *DiscoveryConfig) {
	if d == nil {
		return
	}
	trimList := func(entries []string) {
		for i, entry := range entries {
			if trimmed := strings.TrimSpace(entry); trimmed != "" {
				entries[i] = trimmed
			}
		}
	}
	trimList(d.ActionFiles)
	trimList(d.AdditionalFileNames)
}

func normalizeRequestContextEntries(rc *APIRequestContextConfig) {
	if rc == nil {
		return
	}
	for i, entry := range rc.AllowedHeaders {
		if trimmed := strings.TrimSpace(entry); trimmed != "" {
			rc.AllowedHeaders[i] = trimmed
		}
	}
}

func normalizeProvidersPolicyEntries(p *ProvidersPolicyConfig) {
	if p == nil {
		return
	}
	trimList := func(entries []string) {
		for i, entry := range entries {
			if trimmed := strings.TrimSpace(entry); trimmed != "" {
				entries[i] = trimmed
			}
		}
	}
	trimList(p.Allowed)
	trimList(p.Denied)
	trimList(p.AllowedCatalogs)
}

func (m *Manager) resolveProvidersPolicySources(configPath string) ProvidersPolicySources {
	fileKeys := flattenKeys(m.userSettings)
	fragKeys := flattenKeys(m.fragmentSettings)
	baseKeys := flattenKeys(m.baseSettings)
	configDirLabel := ConfigDirName
	if configPath != "" {
		configDirLabel = filepath.Join(filepath.Dir(configPath), ConfigDirName)
	}

	resolveField := func(cliSet bool, cliFlag string, envCandidates []string, dottedKey, yamlField string) string {
		if cliSet {
			return cliFlag
		}
		for _, envName := range envCandidates {
			if _, ok := os.LookupEnv(envName); ok {
				return envName
			}
		}
		if fileKeys[dottedKey] {
			if configPath != "" {
				return fmt.Sprintf("providers.%s in %s", yamlField, configPath)
			}
			return "providers." + yamlField
		}
		if fragKeys[dottedKey] {
			return fmt.Sprintf("providers.%s in %s", yamlField, configDirLabel)
		}
		if baseKeys[dottedKey] {
			return fmt.Sprintf("providers.%s in embedder defaults", yamlField)
		}
		return ""
	}

	return ProvidersPolicySources{
		Allowed: resolveField(
			m.cliAllowedProvidersSet,
			"--allow-providers",
			[]string{m.envPrefix + "_PROVIDERS_ALLOWED"},
			"providers.allowed",
			"allowed",
		),
		Denied: resolveField(
			m.cliDeniedProvidersSet,
			"--deny-providers",
			[]string{m.envPrefix + "_PROVIDERS_DENIED"},
			"providers.denied",
			"denied",
		),
		AllowedCatalogs: resolveField(
			false,
			"",
			[]string{m.envPrefix + "_PROVIDERS_ALLOWED_CATALOGS", m.envPrefix + "_PROVIDERS_ALLOWEDCATALOGS"},
			"providers.allowedcatalogs",
			"allowedCatalogs",
		),
		AllowExternal: resolveField(
			false,
			"",
			[]string{m.envPrefix + "_PROVIDERS_ALLOW_EXTERNAL", m.envPrefix + "_PROVIDERS_ALLOWEXTERNAL"},
			"providers.allowexternal",
			"allowExternal",
		),
	}
}

// restoreAuthProfileEntries fixes up auth handler configs and profile entries
// that viper/mapstructure dropped during Unmarshal. When all fields in a struct
// pointer are zero-valued, mapstructure sets the pointer to nil. This means
// `auth.github: { profiles: { work: {} } }` round-trips as Auth.GitHub == nil.
// We check the raw viper data and restore the empty entries.
func restoreAuthProfileEntries(v *viper.Viper, cfg *Config) {
	type handlerProfiles struct {
		viperKey string
		initFn   func()
		profiles func() map[string]bool
		addFn    func(string)
	}

	handlers := []handlerProfiles{
		{
			viperKey: "auth.entra.profiles",
			initFn: func() {
				if cfg.Auth.Entra == nil {
					cfg.Auth.Entra = &EntraAuthConfig{}
				}
			},
			profiles: func() map[string]bool {
				if cfg.Auth.Entra == nil {
					return nil
				}
				m := make(map[string]bool, len(cfg.Auth.Entra.Profiles))
				for k := range cfg.Auth.Entra.Profiles {
					m[k] = true
				}
				return m
			},
			addFn: func(name string) {
				if cfg.Auth.Entra.Profiles == nil {
					cfg.Auth.Entra.Profiles = make(map[string]*EntraProfileConfig)
				}
				if _, ok := cfg.Auth.Entra.Profiles[name]; !ok {
					cfg.Auth.Entra.Profiles[name] = &EntraProfileConfig{}
				}
			},
		},
		{
			viperKey: "auth.github.profiles",
			initFn: func() {
				if cfg.Auth.GitHub == nil {
					cfg.Auth.GitHub = &GitHubAuthConfig{}
				}
			},
			profiles: func() map[string]bool {
				if cfg.Auth.GitHub == nil {
					return nil
				}
				m := make(map[string]bool, len(cfg.Auth.GitHub.Profiles))
				for k := range cfg.Auth.GitHub.Profiles {
					m[k] = true
				}
				return m
			},
			addFn: func(name string) {
				if cfg.Auth.GitHub.Profiles == nil {
					cfg.Auth.GitHub.Profiles = make(map[string]*GitHubProfileConfig)
				}
				if _, ok := cfg.Auth.GitHub.Profiles[name]; !ok {
					cfg.Auth.GitHub.Profiles[name] = &GitHubProfileConfig{}
				}
			},
		},
		{
			viperKey: "auth.gcp.profiles",
			initFn: func() {
				if cfg.Auth.GCP == nil {
					cfg.Auth.GCP = &GCPAuthConfig{}
				}
			},
			profiles: func() map[string]bool {
				if cfg.Auth.GCP == nil {
					return nil
				}
				m := make(map[string]bool, len(cfg.Auth.GCP.Profiles))
				for k := range cfg.Auth.GCP.Profiles {
					m[k] = true
				}
				return m
			},
			addFn: func(name string) {
				if cfg.Auth.GCP.Profiles == nil {
					cfg.Auth.GCP.Profiles = make(map[string]*GCPProfileConfig)
				}
				if _, ok := cfg.Auth.GCP.Profiles[name]; !ok {
					cfg.Auth.GCP.Profiles[name] = &GCPProfileConfig{}
				}
			},
		},
	}

	for _, h := range handlers {
		raw := v.Get(h.viperKey)
		rawMap, ok := raw.(map[string]any)
		if !ok || len(rawMap) == 0 {
			continue
		}
		// Raw data has profile keys — ensure the struct exists.
		h.initFn()
		existing := h.profiles()
		for name := range rawMap {
			if !existing[name] {
				h.addFn(name)
			}
		}
	}

	// Restore empty profile maps under auth.handlers.<name>.profiles as well.
	// Viper's flattenAndMergeMap drops empty map[string]any{} leaves during
	// Unmarshal, which would otherwise erase profiles registered by 'auth login'.
	if rawHandlers, ok := v.Get("auth.handlers").(map[string]any); ok {
		for handlerName, rawHandler := range rawHandlers {
			handlerMap, ok := rawHandler.(map[string]any)
			if !ok {
				continue
			}
			rawProfiles, ok := handlerMap["profiles"].(map[string]any)
			if !ok || len(rawProfiles) == 0 {
				continue
			}
			if cfg.Auth.Handlers == nil {
				cfg.Auth.Handlers = make(map[string]HandlerConfig)
			}
			hc := cfg.Auth.Handlers[handlerName]
			if hc.Profiles == nil {
				hc.Profiles = make(map[string]map[string]any, len(rawProfiles))
			}
			for profileName := range rawProfiles {
				if _, exists := hc.Profiles[profileName]; !exists {
					hc.Profiles[profileName] = map[string]any{}
				}
			}
			cfg.Auth.Handlers[handlerName] = hc
		}
	}
}

// Save saves the current configuration to file.
// It syncs m.config to viper before atomically writing the configuration file.
// This allows both direct config modification AND Set() calls to be persisted.
//
// The configuration is validated first and refused if it would fail Load:
// `config set` (and direct edits) must not be able to write a file the
// process could not load back.
func (m *Manager) Save() error {
	if m.config == nil {
		return fmt.Errorf("no configuration loaded")
	}

	if err := m.config.Validate(); err != nil {
		return fmt.Errorf("refusing to save invalid config: %w", err)
	}

	configPath := m.v.ConfigFileUsed()
	if configPath == "" {
		var err error
		configPath, err = paths.ConfigFileFor(m.appName)
		if err != nil {
			return fmt.Errorf("failed to determine config path: %w", err)
		}
		m.v.SetConfigFile(configPath)
	}

	// Ensure directory exists
	configDir := filepath.Dir(configPath)
	if err := os.MkdirAll(configDir, 0o700); err != nil {
		return fmt.Errorf("failed to create config directory: %w", err)
	}

	hadCustomOAuth2 := m.v.IsSet("auth.customOAuth2")

	// Sync m.config to viper. This allows direct modifications to cfg.Settings
	// or cfg.Catalogs to be persisted. For individual key changes, use Set() first.
	m.v.Set("version", m.config.Version)
	m.v.Set("catalogs", m.config.Catalogs)
	m.v.Set("settings", m.config.Settings)
	m.v.Set("logging", m.config.Logging)
	m.v.Set("telemetry", persistedTelemetry(m.persistedTelemetryMap()))
	defer m.v.Set("telemetry", m.persistedTelemetryMap())
	m.v.Set("httpClient", m.config.HTTPClient)
	m.v.Set("cel", m.config.CEL)
	m.v.Set("resolver", m.config.Resolver)
	m.v.Set("action", m.config.Action)
	m.v.Set("auth", m.persistedAuthConfig())
	m.v.Set("kube", m.config.Kube)
	m.v.Set("build", m.config.Build)
	m.syncRequestContextToViper()
	if persistedDisc, hasDisc := m.persistedDiscoveryConfig(); hasDisc {
		m.v.Set("discovery", persistedDisc)
		defer m.restoreEffectiveDiscoveryToViper()
	}
	if persistedProv, hasProv := m.persistedProvidersConfig(); hasProv {
		m.v.Set("providers", persistedProv)
		defer m.restoreEffectiveProvidersToViper()
	}
	defer m.restoreEffectiveAuthToViper(hadCustomOAuth2)

	return m.writeConfig(m.v, "")
}

// SaveAs saves the configuration to a specific path.
// The configuration is validated first, for the same reason as Save: no
// written file may be one Load would reject.
func (m *Manager) SaveAs(path string) error {
	if m.config == nil {
		return fmt.Errorf("no configuration loaded")
	}

	if err := m.config.Validate(); err != nil {
		return fmt.Errorf("refusing to save invalid config: %w", err)
	}

	// Ensure directory exists
	configDir := filepath.Dir(path)
	if err := os.MkdirAll(configDir, 0o700); err != nil {
		return fmt.Errorf("failed to create config directory: %w", err)
	}

	hadCustomOAuth2 := m.v.IsSet("auth.customOAuth2")

	// Update viper with current config
	m.v.Set("version", m.config.Version)
	m.v.Set("catalogs", m.config.Catalogs)
	m.v.Set("settings", m.config.Settings)
	m.v.Set("logging", m.config.Logging)
	m.v.Set("telemetry", persistedTelemetry(m.persistedTelemetryMap()))
	defer m.v.Set("telemetry", m.persistedTelemetryMap())
	m.v.Set("httpClient", m.config.HTTPClient)
	m.v.Set("cel", m.config.CEL)
	m.v.Set("resolver", m.config.Resolver)
	m.v.Set("action", m.config.Action)
	m.v.Set("auth", m.persistedAuthConfig())
	m.v.Set("kube", m.config.Kube)
	m.v.Set("build", m.config.Build)
	m.syncRequestContextToViper()
	if persistedDisc, hasDisc := m.persistedDiscoveryConfig(); hasDisc {
		m.v.Set("discovery", persistedDisc)
		defer m.restoreEffectiveDiscoveryToViper()
	}
	if persistedProv, hasProv := m.persistedProvidersConfig(); hasProv {
		m.v.Set("providers", persistedProv)
		defer m.restoreEffectiveProvidersToViper()
	}
	defer m.restoreEffectiveAuthToViper(hadCustomOAuth2)

	return m.writeConfig(m.v, path)
}

// writeConfig persists the configuration, pruning any values that came solely
// from the config.d drop-in layer so they are not baked into the user's config
// file (which would defeat config.d layering). When path is empty the manager's
// current config file is used. Writes go to a private 0600 temporary file and
// atomically replace the destination (preserving symlinks; see
// writePrivateConfigFileAtomic).
func (m *Manager) writeConfig(v *viper.Viper, path string) error {
	target := path
	if target == "" {
		target = v.ConfigFileUsed()
	}
	if target == "" {
		return fmt.Errorf("no config file path available for save")
	}

	if len(m.dropIn) == 0 {
		var buf bytes.Buffer
		if err := writeViperConfigToBuffer(v, target, &buf); err != nil {
			return err
		}
		outBytes := buf.Bytes()
		if !m.userHasProvidersSection() && !m.hasPersistedProvidersValues() {
			outBytes = stripEmptyProvidersFromYAML(outBytes)
		}
		if err := writePrivateConfigFileAtomic(target, outBytes); err != nil {
			return fmt.Errorf("failed to write config file %s: %w", target, err)
		}
		if path == "" {
			m.userSettings = readUserSettings(target)
			m.userCustomOAuth2 = extractUserCustomOAuth2Names(m.userSettings)
			m.setDiscoveryFields = nil
			m.setProvidersFields = nil
			m.setTelemetryFields = nil
			m.setUserOverrides = nil
		}
		return nil
	}

	// Normalize the effective config to documented (yaml-tag) casing so it can
	// be compared against the fragment/user maps, then drop pure drop-in values.
	cfgForSave := *m.config
	cfgForSave.Auth = m.persistedAuthConfig()
	cfgForSave.Providers = m.persistedProvidersStruct()
	effBytes, err := yaml.Marshal(&cfgForSave)
	if err != nil {
		return fmt.Errorf("failed to marshal config for save: %w", err)
	}
	var effMap map[string]any
	if err := yaml.Unmarshal(effBytes, &effMap); err != nil {
		return fmt.Errorf("failed to normalize config for save: %w", err)
	}
	if tm := m.persistedTelemetryMap(); len(tm) > 0 {
		effMap["telemetry"] = tm
	}

	mergedUser := cloneNestedMap(m.userSettings)
	if len(m.setUserOverrides) > 0 {
		if mergedUser == nil {
			mergedUser = map[string]any{}
		}
		deepMergeFoldMap(mergedUser, m.setUserOverrides)
	}
	userForPrune := userSettingsWithPersistedAuth(mergedUser, effMap, len(cfgForSave.Auth.CustomOAuth2) > 0)
	m.applyPersistedDiscovery(effMap, userForPrune)
	m.applyPersistedProviders(effMap, userForPrune)
	m.applyPersistedRequestContext(effMap, userForPrune)
	restoreUserZeroOverrides(effMap, m.dropIn, userForPrune)
	pruned := pruneDropIn(effMap, m.dropIn, userForPrune)
	outBytes, err := yaml.Marshal(pruned)
	if err != nil {
		return fmt.Errorf("failed to marshal config for save: %w", err)
	}

	if err := writePrivateConfigFileAtomic(target, outBytes); err != nil {
		return fmt.Errorf("failed to write config file %s: %w", target, err)
	}
	if path == "" {
		m.userSettings = pruned
		m.userCustomOAuth2 = extractUserCustomOAuth2Names(pruned)
		m.setDiscoveryFields = nil
		m.setProvidersFields = nil
		m.setTelemetryFields = nil
		m.setUserOverrides = nil
	}
	return nil
}

type persistedTelemetry map[string]any

func hasFoldKey(m map[string]any, target string) bool {
	for k, v := range m {
		if strings.EqualFold(k, target) && v != nil {
			return true
		}
	}
	return false
}

func (m *Manager) markUserTelemetryKey(field string, set bool) {
	if m.setTelemetryFields == nil {
		m.setTelemetryFields = map[string]bool{}
	}
	m.setTelemetryFields[field] = set
}

func (m *Manager) persistedTelemetryMap() map[string]any {
	b, _ := yaml.Marshal(&m.config.Telemetry)
	tm := map[string]any{}
	_ = yaml.Unmarshal(b, &tm)
	ut, _ := m.userSettings["telemetry"].(map[string]any)
	for k, v := range map[string]any{"insecure": m.config.Telemetry.Insecure, "samplerArg": m.config.Telemetry.SamplerArg} {
		if set, ok := m.setTelemetryFields[k]; (ok && set) || (!ok && hasFoldKey(ut, k)) {
			tm[k] = v
		}
	}
	return tm
}

func writeViperConfigToBuffer(v *viper.Viper, target string, buf *bytes.Buffer) error {
	configType := DefaultConfigFileType
	if ext := filepath.Ext(target); ext != "" && ext != filepath.Base(target) {
		configType = strings.ToLower(ext[1:])
	}
	v.SetConfigType(configType)
	defer v.SetConfigType(DefaultConfigFileType)
	return v.WriteConfigTo(buf)
}

// writePrivateConfigFileAtomic writes data to target atomically with 0600
// permissions. When target is an existing symlink, it resolves the symlink via
// filepath.EvalSymlinks and stages and renames the temporary file in the
// resolved target's directory so the symlink itself remains intact (supporting
// dotfile managers). Unresolvable symlinks (broken, cyclic, or permission
// errors) and symlinks resolving to a non-regular file (such as a directory,
// FIFO, socket, or device node) return an error rather than replacing the
// symlink.
func writePrivateConfigFileAtomic(target string, data []byte) error {
	if target == "" {
		return fmt.Errorf("no config file path available for save")
	}

	dest := target
	fi, err := os.Lstat(target)
	if err != nil {
		if !os.IsNotExist(err) {
			return fmt.Errorf("statting config file %s: %w", target, err)
		}
	} else if fi.Mode()&os.ModeSymlink != 0 {
		resolved, err := filepath.EvalSymlinks(target)
		if err != nil {
			return fmt.Errorf("resolving symlinked config file %s: %w", target, err)
		}
		resolvedInfo, err := os.Stat(resolved)
		if err != nil {
			return fmt.Errorf("statting resolved config target %s: %w", resolved, err)
		}
		if !resolvedInfo.Mode().IsRegular() {
			return fmt.Errorf("symlinked config file %s resolves to a non-regular file: %s", target, resolved)
		}
		dest = resolved
	}

	return fs.WriteFileAtomic(dest, data, 0o600)
}

func userSettingsWithPersistedAuth(userSettings, effMap map[string]any, hasPersistedCustomOAuth2 bool) map[string]any {
	out := make(map[string]any, len(userSettings)+1)
	var origAuth map[string]any
	for k, v := range userSettings {
		if strings.EqualFold(k, "auth") {
			origAuth, _ = v.(map[string]any)
			continue
		}
		out[k] = v
	}

	authCopy := make(map[string]any, len(origAuth)+1)
	for k, v := range origAuth {
		if !strings.EqualFold(k, "customOAuth2") {
			authCopy[k] = v
		}
	}

	if hasPersistedCustomOAuth2 {
		if effAuth, ok := effMap["auth"].(map[string]any); ok {
			if customSlice, exists := effAuth["customOAuth2"]; exists {
				authCopy["customOAuth2"] = customSlice
			}
		}
	}

	if len(authCopy) > 0 {
		out["auth"] = authCopy
	}
	return out
}

type persistedDiscoveryConfig struct {
	ActionFiles         *[]string `yaml:"actionFiles,omitempty"`
	AdditionalFileNames *[]string `yaml:"additionalFileNames,omitempty"`
}

func (m *Manager) markSetDiscoveryField(field string) {
	if m.setDiscoveryFields == nil {
		m.setDiscoveryFields = make(map[string]struct{}, 2)
	}
	m.setDiscoveryFields[field] = struct{}{}
}

func (m *Manager) isSetDiscoveryField(field string) bool {
	if m.setDiscoveryFields == nil {
		return false
	}
	_, ok := m.setDiscoveryFields[field]
	return ok
}

func (m *Manager) isUserDiscoveryField(field string) bool {
	return m.isSetDiscoveryField(field) || userHasDiscoveryField(m.userSettings, field)
}

func userHasDiscoveryField(userSettings map[string]any, field string) bool {
	if len(userSettings) == 0 {
		return false
	}
	for k, v := range userSettings {
		if !strings.EqualFold(k, "discovery") {
			continue
		}
		discMap, ok := v.(map[string]any)
		if !ok {
			return false
		}
		for fk := range discMap {
			if strings.EqualFold(fk, field) {
				return true
			}
		}
		return false
	}
	return false
}

func (m *Manager) persistedDiscoveryConfig() (persistedDiscoveryConfig, bool) {
	var out persistedDiscoveryConfig
	if len(m.config.Discovery.ActionFiles) > 0 {
		entries := make([]string, len(m.config.Discovery.ActionFiles))
		copy(entries, m.config.Discovery.ActionFiles)
		out.ActionFiles = &entries
	} else if m.config.Discovery.ActionFiles != nil || m.isUserDiscoveryField("actionFiles") {
		empty := []string{}
		out.ActionFiles = &empty
	}

	if len(m.config.Discovery.AdditionalFileNames) > 0 {
		entries := make([]string, len(m.config.Discovery.AdditionalFileNames))
		copy(entries, m.config.Discovery.AdditionalFileNames)
		out.AdditionalFileNames = &entries
	} else if m.config.Discovery.AdditionalFileNames != nil || m.isUserDiscoveryField("additionalFileNames") {
		empty := []string{}
		out.AdditionalFileNames = &empty
	}

	return out, out.ActionFiles != nil || out.AdditionalFileNames != nil
}

func (m *Manager) restoreEffectiveDiscoveryToViper() {
	if m == nil || m.v == nil || m.config == nil {
		return
	}
	discMap := make(map[string]any, 2)
	if len(m.config.Discovery.ActionFiles) > 0 {
		discMap["actionfiles"] = m.config.Discovery.ActionFiles
	} else if m.config.Discovery.ActionFiles != nil || m.isUserDiscoveryField("actionFiles") {
		discMap["actionfiles"] = []string{}
	}
	if len(m.config.Discovery.AdditionalFileNames) > 0 {
		discMap["additionalfilenames"] = m.config.Discovery.AdditionalFileNames
	} else if m.config.Discovery.AdditionalFileNames != nil || m.isUserDiscoveryField("additionalFileNames") {
		discMap["additionalfilenames"] = []string{}
	}
	if len(discMap) > 0 {
		m.v.Set("discovery", discMap)
	}
}

func (m *Manager) applyPersistedDiscovery(effMap, userForPrune map[string]any) {
	ensureSubMap := func(root map[string]any, key string) map[string]any {
		if existing, ok := root[key].(map[string]any); ok {
			return existing
		}
		sub := make(map[string]any, 2)
		root[key] = sub
		return sub
	}

	var origUserDisc map[string]any
	for k, v := range userForPrune {
		if strings.EqualFold(k, "discovery") {
			origUserDisc, _ = v.(map[string]any)
			delete(userForPrune, k)
		}
	}
	if len(origUserDisc) > 0 {
		normDisc := make(map[string]any, len(origUserDisc))
		for k, v := range origUserDisc {
			switch {
			case strings.EqualFold(k, "actionFiles"):
				normDisc["actionFiles"] = v
			case strings.EqualFold(k, "additionalFileNames"):
				normDisc["additionalFileNames"] = v
			default:
				normDisc[k] = v
			}
		}
		userForPrune["discovery"] = normDisc
	}

	applyField := func(field string, current []string) {
		if len(current) == 0 && (current != nil || m.isUserDiscoveryField(field)) {
			effDisc := ensureSubMap(effMap, "discovery")
			effDisc[field] = []any{}
		}
		if m.isSetDiscoveryField(field) {
			effDisc, _ := effMap["discovery"].(map[string]any)
			userDisc := ensureSubMap(userForPrune, "discovery")
			if val, exists := effDisc[field]; exists {
				userDisc[field] = val
			} else {
				userDisc[field] = []any{}
			}
		}
	}

	applyField("actionFiles", m.config.Discovery.ActionFiles)
	applyField("additionalFileNames", m.config.Discovery.AdditionalFileNames)
}

type persistedProvidersConfig struct {
	Allowed         *[]string `yaml:"allowed,omitempty"`
	Denied          *[]string `yaml:"denied,omitempty"`
	AllowedCatalogs *[]string `yaml:"allowedCatalogs,omitempty"`
	AllowExternal   *bool     `yaml:"allowExternal,omitempty"`
}

func (m *Manager) markSetProvidersField(field string) {
	if m.setProvidersFields == nil {
		m.setProvidersFields = make(map[string]struct{}, 4)
	}
	m.setProvidersFields[field] = struct{}{}
}

func (m *Manager) isSetProvidersField(field string) bool {
	if m.setProvidersFields == nil {
		return false
	}
	_, ok := m.setProvidersFields[field]
	return ok
}

func (m *Manager) isUserProvidersField(field string) bool {
	if m.isSetProvidersField(field) {
		return true
	}
	for k, v := range m.userSettings {
		if !strings.EqualFold(k, "providers") {
			continue
		}
		pm, ok := v.(map[string]any)
		if !ok {
			return false
		}
		for fk := range pm {
			if strings.EqualFold(fk, field) {
				return true
			}
		}
		return false
	}
	return false
}

func hasAnyEnvSet(names ...string) bool {
	for _, n := range names {
		if _, ok := os.LookupEnv(n); ok {
			return true
		}
	}
	return false
}

func (m *Manager) persistedProvidersStruct() ProvidersPolicyConfig {
	var out ProvidersPolicyConfig
	lookupPreOverrideSlice := func(field string) []string {
		for _, src := range []map[string]any{m.userSettings, m.dropIn} {
			if slice, found := lookupProvidersMapSlice(src, field); found {
				return slice
			}
		}
		return nil
	}
	lookupPreOverrideBool := func(field string) *bool {
		for _, src := range []map[string]any{m.userSettings, m.dropIn} {
			if b, found := lookupProvidersMapBool(src, field); found {
				return b
			}
		}
		return nil
	}

	lockedEnv := m.envPrefix + LockedProvidersPolicyEnvSuffix
	if m.isSetProvidersField("allowed") || (!m.cliAllowedProvidersSet && !hasAnyEnvSet(m.envPrefix+"_PROVIDERS_ALLOWED", lockedEnv)) {
		out.Allowed = slices.Clone(m.config.Providers.Allowed)
	} else {
		out.Allowed = lookupPreOverrideSlice("allowed")
	}

	if m.isSetProvidersField("denied") || (!m.cliDeniedProvidersSet && !hasAnyEnvSet(m.envPrefix+"_PROVIDERS_DENIED", lockedEnv)) {
		out.Denied = slices.Clone(m.config.Providers.Denied)
	} else {
		out.Denied = lookupPreOverrideSlice("denied")
	}

	if m.isSetProvidersField("allowedCatalogs") || !hasAnyEnvSet(m.envPrefix+"_PROVIDERS_ALLOWED_CATALOGS", m.envPrefix+"_PROVIDERS_ALLOWEDCATALOGS", lockedEnv) {
		out.AllowedCatalogs = slices.Clone(m.config.Providers.AllowedCatalogs)
	} else {
		out.AllowedCatalogs = lookupPreOverrideSlice("allowedCatalogs")
	}

	if m.isSetProvidersField("allowExternal") || !hasAnyEnvSet(m.envPrefix+"_PROVIDERS_ALLOW_EXTERNAL", m.envPrefix+"_PROVIDERS_ALLOWEXTERNAL", lockedEnv) {
		out.AllowExternal = cloneBoolPtr(m.config.Providers.AllowExternal)
	} else {
		out.AllowExternal = lookupPreOverrideBool("allowExternal")
	}
	return out
}

func lookupProvidersMapSlice(root map[string]any, field string) ([]string, bool) {
	_, pv, ok := lookupMapFold(root, "providers")
	if !ok {
		return nil, false
	}
	pm, ok := pv.(map[string]any)
	if !ok {
		return nil, false
	}
	_, fv, ok := lookupMapFold(pm, field)
	if !ok {
		return nil, false
	}
	return discoverySliceFromValue(fv), true
}

func lookupProvidersMapBool(root map[string]any, field string) (*bool, bool) {
	_, pv, ok := lookupMapFold(root, "providers")
	if !ok {
		return nil, false
	}
	pm, ok := pv.(map[string]any)
	if !ok {
		return nil, false
	}
	_, fv, ok := lookupMapFold(pm, field)
	if !ok {
		return nil, false
	}
	return boolPtrFromValue(fv), true
}

func (m *Manager) userHasProvidersSection() bool {
	if len(m.setProvidersFields) > 0 {
		return true
	}
	for k := range m.userSettings {
		if strings.EqualFold(k, "providers") {
			return true
		}
	}
	return false
}

func (m *Manager) hasPersistedProvidersValues() bool {
	p := m.persistedProvidersStruct()
	return len(p.Allowed) > 0 || len(p.Denied) > 0 || len(p.AllowedCatalogs) > 0 || p.AllowExternal != nil
}

func (m *Manager) hasEffectiveProvidersInViper() bool {
	if m == nil {
		return false
	}
	if m.config != nil && (m.config.Providers.HasRestrictions() || m.config.Providers.AllowExternal != nil) {
		return true
	}
	if m.v == nil {
		return false
	}
	return m.v.IsSet("providers") ||
		m.v.IsSet("providers.allowed") ||
		m.v.IsSet("providers.denied") ||
		m.v.IsSet("providers.allowedcatalogs") ||
		m.v.IsSet("providers.allowexternal")
}

func stripEmptyProvidersFromYAML(raw []byte) []byte {
	var doc map[string]any
	if err := yaml.Unmarshal(raw, &doc); err != nil || doc == nil {
		return raw
	}
	changed := false
	for k, v := range doc {
		if !strings.EqualFold(k, "providers") {
			continue
		}
		if pm, ok := v.(map[string]any); ok && len(pm) == 0 {
			delete(doc, k)
			changed = true
		}
	}
	if !changed {
		return raw
	}
	out, err := yaml.Marshal(doc)
	if err != nil {
		return raw
	}
	return out
}

func (m *Manager) persistedProvidersConfig() (persistedProvidersConfig, bool) {
	p := m.persistedProvidersStruct()
	var out persistedProvidersConfig
	if len(p.Allowed) > 0 {
		entries := slices.Clone(p.Allowed)
		out.Allowed = &entries
	} else if m.isUserProvidersField("allowed") {
		empty := []string{}
		out.Allowed = &empty
	}
	if len(p.Denied) > 0 {
		entries := slices.Clone(p.Denied)
		out.Denied = &entries
	} else if m.isUserProvidersField("denied") {
		empty := []string{}
		out.Denied = &empty
	}
	if len(p.AllowedCatalogs) > 0 {
		entries := slices.Clone(p.AllowedCatalogs)
		out.AllowedCatalogs = &entries
	} else if m.isUserProvidersField("allowedCatalogs") {
		empty := []string{}
		out.AllowedCatalogs = &empty
	}
	if p.AllowExternal != nil {
		out.AllowExternal = cloneBoolPtr(p.AllowExternal)
	}
	hasPersisted := out.Allowed != nil || out.Denied != nil || out.AllowedCatalogs != nil || out.AllowExternal != nil
	return out, hasPersisted || m.hasEffectiveProvidersInViper()
}

func (m *Manager) restoreEffectiveProvidersToViper() {
	if m == nil || m.v == nil || m.config == nil {
		return
	}
	provMap := make(map[string]any, 4)
	if len(m.config.Providers.Allowed) > 0 {
		provMap["allowed"] = m.config.Providers.Allowed
	} else if m.isUserProvidersField("allowed") {
		provMap["allowed"] = []string{}
	}
	if len(m.config.Providers.Denied) > 0 {
		provMap["denied"] = m.config.Providers.Denied
	} else if m.isUserProvidersField("denied") {
		provMap["denied"] = []string{}
	}
	if len(m.config.Providers.AllowedCatalogs) > 0 {
		provMap["allowedcatalogs"] = m.config.Providers.AllowedCatalogs
	} else if m.isUserProvidersField("allowedCatalogs") {
		provMap["allowedcatalogs"] = []string{}
	}
	if m.config.Providers.AllowExternal != nil {
		provMap["allowexternal"] = *m.config.Providers.AllowExternal
	}
	if len(provMap) > 0 {
		m.v.Set("providers", provMap)
	}
}

func (m *Manager) applyPersistedProviders(effMap, userForPrune map[string]any) {
	ensureSubMap := func(root map[string]any, key string) map[string]any {
		if existing, ok := root[key].(map[string]any); ok {
			return existing
		}
		sub := make(map[string]any, 4)
		root[key] = sub
		return sub
	}

	var origUserProv map[string]any
	for k, v := range userForPrune {
		if strings.EqualFold(k, "providers") {
			origUserProv, _ = v.(map[string]any)
			delete(userForPrune, k)
		}
	}
	if len(origUserProv) > 0 {
		normProv := make(map[string]any, len(origUserProv))
		for k, v := range origUserProv {
			switch {
			case strings.EqualFold(k, "allowed"):
				normProv["allowed"] = v
			case strings.EqualFold(k, "denied"):
				normProv["denied"] = v
			case strings.EqualFold(k, "allowedCatalogs"):
				normProv["allowedCatalogs"] = v
			case strings.EqualFold(k, "allowExternal"):
				normProv["allowExternal"] = v
			default:
				normProv[k] = v
			}
		}
		userForPrune["providers"] = normProv
	}

	persisted := m.persistedProvidersStruct()
	applySliceField := func(field string, current []string) {
		if len(current) == 0 && m.isUserProvidersField(field) {
			effProv := ensureSubMap(effMap, "providers")
			effProv[field] = []any{}
		}
		if m.isSetProvidersField(field) {
			effProv, _ := effMap["providers"].(map[string]any)
			userProv := ensureSubMap(userForPrune, "providers")
			if val, exists := effProv[field]; exists {
				userProv[field] = val
			} else {
				userProv[field] = []any{}
			}
		}
	}

	applySliceField("allowed", persisted.Allowed)
	applySliceField("denied", persisted.Denied)
	applySliceField("allowedCatalogs", persisted.AllowedCatalogs)
	if persisted.AllowExternal != nil && !*persisted.AllowExternal && m.isUserProvidersField("allowExternal") {
		effProv := ensureSubMap(effMap, "providers")
		effProv["allowExternal"] = false
	}
}

func extractViperCustomOAuth2(v *viper.Viper) []CustomOAuth2Config {
	if v == nil || !v.IsSet("auth.customOAuth2") {
		return nil
	}
	var holder struct {
		Auth struct {
			CustomOAuth2 []CustomOAuth2Config `mapstructure:"customOAuth2"`
		} `mapstructure:"auth"`
	}
	if err := v.Unmarshal(&holder); err != nil || len(holder.Auth.CustomOAuth2) == 0 {
		return nil
	}
	return holder.Auth.CustomOAuth2
}

func extractUserCustomOAuth2Names(userSettings map[string]any) map[string]struct{} {
	rawList, hasKey := lookupUserCustomOAuth2Slice(userSettings)
	if !hasKey {
		return nil
	}
	names := make(map[string]struct{}, len(rawList))
	for _, elem := range rawList {
		m, ok := elem.(map[string]any)
		if !ok {
			continue
		}
		for k, val := range m {
			if strings.EqualFold(k, "name") {
				if s, ok := val.(string); ok && s != "" {
					names[s] = struct{}{}
				}
			}
		}
	}
	return names
}

func lookupUserCustomOAuth2Slice(userSettings map[string]any) ([]any, bool) {
	if len(userSettings) == 0 {
		return nil, false
	}
	var authMap map[string]any
	for k, v := range userSettings {
		if strings.EqualFold(k, "auth") {
			authMap, _ = v.(map[string]any)
			break
		}
	}
	if len(authMap) == 0 {
		return nil, false
	}
	for k, v := range authMap {
		if strings.EqualFold(k, "customOAuth2") {
			slice, _ := v.([]any)
			return slice, true
		}
	}
	return nil, false
}

func mergeLowerLayerCustomOAuth2(cfg *Config, lower []CustomOAuth2Config, userSettings map[string]any) {
	if cfg == nil || len(lower) == 0 {
		return
	}
	if _, userHasCustomOAuth2 := lookupUserCustomOAuth2Slice(userSettings); !userHasCustomOAuth2 {
		return
	}

	userByName := make(map[string]CustomOAuth2Config, len(cfg.Auth.CustomOAuth2))
	for _, u := range cfg.Auth.CustomOAuth2 {
		userByName[u.Name] = u
	}

	merged := make([]CustomOAuth2Config, 0, len(lower)+len(cfg.Auth.CustomOAuth2))
	seenLower := make(map[string]struct{}, len(lower))
	for _, lc := range lower {
		seenLower[lc.Name] = struct{}{}
		if override, ok := userByName[lc.Name]; ok {
			merged = append(merged, override)
		} else {
			merged = append(merged, lc)
		}
	}
	for _, u := range cfg.Auth.CustomOAuth2 {
		if _, inLower := seenLower[u.Name]; !inLower {
			merged = append(merged, u)
		}
	}
	cfg.Auth.CustomOAuth2 = merged
}

// IsLowerLayerCustomOAuth2 reports whether name is defined in WithBaseConfig or config.d.
func (m *Manager) IsLowerLayerCustomOAuth2(name string) bool {
	_, ok := m.LowerLayerCustomOAuth2(name)
	return ok
}

// LowerLayerCustomOAuth2 returns the lower-layer CustomOAuth2Config for name, if any.
func (m *Manager) LowerLayerCustomOAuth2(name string) (CustomOAuth2Config, bool) {
	for _, lc := range m.lowerCustomOAuth2 {
		if lc.Name == name {
			return lc, true
		}
	}
	return CustomOAuth2Config{}, false
}

// IsUserCustomOAuth2 reports whether name is owned by the user's config.yaml.
func (m *Manager) IsUserCustomOAuth2(name string) bool {
	if m.userCustomOAuth2 == nil {
		return false
	}
	_, ok := m.userCustomOAuth2[name]
	return ok
}

// MarkUserCustomOAuth2 marks name as explicitly persisted in the user's config.yaml.
func (m *Manager) MarkUserCustomOAuth2(name string) {
	if name == "" {
		return
	}
	if m.userCustomOAuth2 == nil {
		m.userCustomOAuth2 = make(map[string]struct{})
	}
	m.userCustomOAuth2[name] = struct{}{}
}

// UnmarkUserCustomOAuth2 removes name from the set of user-owned customOAuth2 entries.
func (m *Manager) UnmarkUserCustomOAuth2(name string) {
	if m.userCustomOAuth2 != nil {
		delete(m.userCustomOAuth2, name)
	}
}

func (m *Manager) persistedAuthConfig() GlobalAuthConfig {
	authCfg := m.config.Auth
	if len(m.lowerCustomOAuth2) == 0 || len(authCfg.CustomOAuth2) == 0 {
		return authCfg
	}

	userSlice := make([]CustomOAuth2Config, 0, len(authCfg.CustomOAuth2))
	for _, oc := range authCfg.CustomOAuth2 {
		if m.IsUserCustomOAuth2(oc.Name) {
			userSlice = append(userSlice, oc)
			continue
		}
		if lc, inLower := m.LowerLayerCustomOAuth2(oc.Name); inLower && reflect.DeepEqual(oc, lc) {
			continue
		}
		userSlice = append(userSlice, oc)
	}
	if len(userSlice) == 0 {
		authCfg.CustomOAuth2 = nil
	} else {
		authCfg.CustomOAuth2 = userSlice
	}
	return authCfg
}

// syncEffectiveCustomOAuth2OnLoad merges the effective auth.customOAuth2 slice
// into Viper's config map (without populating Viper's override map) so
// Manager.Get("auth"), Manager.Get("auth.customOAuth2"), sibling auth.* keys,
// and Manager.AllSettings() all stay consistent after Load().
func (m *Manager) syncEffectiveCustomOAuth2OnLoad() {
	if m == nil || m.v == nil || m.config == nil || len(m.config.Auth.CustomOAuth2) == 0 {
		return
	}
	rawBytes, err := yaml.Marshal(m.config.Auth.CustomOAuth2) //nolint:gosec // G117: in-memory normalization to match Viper's YAML map representation
	if err != nil {
		return
	}
	var rawSlice []any
	if err := yaml.Unmarshal(rawBytes, &rawSlice); err != nil {
		return
	}
	_ = m.v.MergeConfigMap(map[string]any{
		"auth": map[string]any{
			"customoauth2": lowercaseMapKeys(rawSlice),
		},
	})
}

// restoreEffectiveAuthToViper restores the full effective m.config.Auth map into
// Viper after Save() or SaveAs() temporarily wrote persistedAuthConfig() to
// disk, preserving sibling auth.* keys and lower-layer customOAuth2 entries for
// subsequent Manager.Get and Manager.AllSettings calls.
func (m *Manager) restoreEffectiveAuthToViper(hadCustomOAuth2 bool) {
	if m == nil || m.v == nil || m.config == nil {
		return
	}
	rawBytes, err := yaml.Marshal(&m.config.Auth) //nolint:gosec // G117: in-memory normalization to match Viper's YAML map representation
	if err != nil {
		return
	}
	var authMap map[string]any
	if err := yaml.Unmarshal(rawBytes, &authMap); err != nil {
		return
	}
	normalized, _ := lowercaseMapKeys(authMap).(map[string]any)
	if normalized == nil {
		normalized = map[string]any{}
	}
	if len(m.config.Auth.CustomOAuth2) == 0 && hadCustomOAuth2 {
		normalized["customoauth2"] = []any{}
	}
	m.v.Set("auth", normalized)
}

func lowercaseMapKeys(v any) any {
	switch val := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(val))
		for k, elem := range val {
			out[strings.ToLower(k)] = lowercaseMapKeys(elem)
		}
		return out
	case []any:
		out := make([]any, len(val))
		for i, elem := range val {
			out[i] = lowercaseMapKeys(elem)
		}
		return out
	default:
		return v
	}
}

// pruneDropIn returns a copy of effective with keys whose values came solely
// from the config.d drop-in layer removed. A key is dropped only when its value
// equals the drop-in value and the user's own config file did not set it; keys
// the user set, or values that differ from the drop-in, are always kept. Nested
// maps are pruned recursively.
func lookupMapFold(m map[string]any, target string) (string, any, bool) {
	if m == nil {
		return "", nil, false
	}
	if v, ok := m[target]; ok {
		return target, v, true
	}
	for k, v := range m {
		if strings.EqualFold(k, target) {
			return k, v, true
		}
	}
	return "", nil, false
}

func cloneNestedMap(src map[string]any) map[string]any {
	if src == nil {
		return nil
	}
	out := make(map[string]any, len(src))
	for k, v := range src {
		if sub, ok := v.(map[string]any); ok {
			out[k] = cloneNestedMap(sub)
		} else {
			out[k] = v
		}
	}
	return out
}

func deepMergeFoldMap(dst, src map[string]any) {
	for k, sv := range src {
		existingKey, dv, exists := lookupMapFold(dst, k)
		destKey := k
		if exists {
			destKey = existingKey
		}
		if sm, sOK := sv.(map[string]any); sOK {
			if dm, dOK := dv.(map[string]any); dOK {
				deepMergeFoldMap(dm, sm)
				continue
			}
			dst[destKey] = cloneNestedMap(sm)
			continue
		}
		dst[destKey] = sv
	}
}

func (m *Manager) recordUserOverride(key string, value any) {
	if key == "" {
		return
	}
	if hk, ok := TelemetryHeaderKey(key); ok {
		key = "telemetry.headers." + hk
	}
	parts := strings.Split(key, ".")
	if value == nil {
		if m.userSettings != nil {
			deleteNestedKeyCaseInsensitive(m.userSettings, parts)
		}
		if m.setUserOverrides != nil {
			deleteNestedKeyCaseInsensitive(m.setUserOverrides, parts)
		}
		return
	}
	if m.setUserOverrides == nil {
		m.setUserOverrides = map[string]any{}
	}
	cur := m.setUserOverrides
	for _, seg := range parts[:len(parts)-1] {
		existingKey, nextVal, ok := lookupMapFold(cur, seg)
		if ok {
			if nextMap, mOK := nextVal.(map[string]any); mOK {
				cur = nextMap
				continue
			}
		} else {
			existingKey = seg
		}
		nextMap := map[string]any{}
		cur[existingKey] = nextMap
		cur = nextMap
	}
	last := parts[len(parts)-1]
	if existingKey, _, ok := lookupMapFold(cur, last); ok {
		cur[existingKey] = value
	} else {
		cur[last] = value
	}
}

func deleteNestedKeyCaseInsensitive(m map[string]any, parts []string) bool {
	if len(parts) == 0 || m == nil {
		return false
	}
	k, val, exists := lookupMapFold(m, parts[0])
	if !exists {
		return false
	}
	if len(parts) == 1 {
		delete(m, k)
		return true
	}
	next, ok := val.(map[string]any)
	if !ok {
		return false
	}
	deleted := deleteNestedKeyCaseInsensitive(next, parts[1:])
	if deleted && len(next) == 0 {
		delete(m, k)
	}
	return deleted
}

func isYAMLZeroScalarOrEmpty(v any) bool {
	switch val := v.(type) {
	case bool:
		return !val
	case int:
		return val == 0
	case int64:
		return val == 0
	case uint64:
		return val == 0
	case float64:
		return val == 0
	case string:
		return val == "" || strings.EqualFold(val, "false") || val == "0"
	case []string:
		return len(val) == 0
	case []any:
		return len(val) == 0
	case map[string]any:
		return len(val) == 0
	default:
		return false
	}
}

func normalizeZeroOverrideValue(dropVal, userVal any) any {
	if s, ok := userVal.(string); ok {
		switch dropVal.(type) {
		case bool:
			if strings.EqualFold(s, "false") {
				return false
			}
		case int, int64, float64:
			if s == "0" {
				return 0
			}
		}
	}
	return userVal
}

// restoreUserZeroOverrides re-inserts explicit zero-valued user overrides
// (false, 0, "", []) that yaml.Marshal omitted from effective via omitempty
// when those keys override a non-zero value in dropIn.
func restoreUserZeroOverrides(effective, dropIn, user map[string]any) {
	if effective == nil || len(dropIn) == 0 || len(user) == 0 {
		return
	}
	for uk, uv := range user {
		dk, dv, inDrop := lookupMapFold(dropIn, uk)
		if !inDrop {
			continue
		}
		if um, uOK := uv.(map[string]any); uOK && len(um) > 0 {
			if dm, dOK := dv.(map[string]any); dOK {
				ek, ev, inEff := lookupMapFold(effective, dk)
				var em map[string]any
				if inEff {
					em, _ = ev.(map[string]any)
				}
				if em == nil {
					em = map[string]any{}
					recurseCopy := em
					restoreUserZeroOverrides(recurseCopy, dm, um)
					if len(recurseCopy) > 0 {
						effective[dk] = recurseCopy
					}
					continue
				}
				_ = ek
				restoreUserZeroOverrides(em, dm, um)
				continue
			}
		}
		if _, _, inEff := lookupMapFold(effective, dk); !inEff && isYAMLZeroScalarOrEmpty(uv) {
			effective[dk] = normalizeZeroOverrideValue(dv, uv)
		}
	}
}

func pruneDropIn(effective, dropIn, user map[string]any) map[string]any {
	out := make(map[string]any, len(effective))
	for k, v := range effective {
		_, dv, inDrop := lookupMapFold(dropIn, k)
		if !inDrop {
			out[k] = v
			continue
		}

		_, uv, inUser := lookupMapFold(user, k)

		// Recurse into nested maps so partially user-owned subtrees survive.
		if vm, ok := v.(map[string]any); ok {
			if dm, ok := dv.(map[string]any); ok {
				um, _ := uv.(map[string]any)
				if pruned := pruneDropIn(vm, dm, um); len(pruned) > 0 {
					out[k] = pruned
				}
				continue
			}
		}

		if inUser {
			out[k] = v
			continue
		}
		if reflect.DeepEqual(v, dv) {
			continue // pure drop-in value; the fragment re-supplies it on load
		}
		out[k] = v
	}
	return out
}

// Get returns a configuration value by key.
func (m *Manager) Get(key string) any {
	return m.v.Get(key)
}

// Set sets a configuration value.
// For individual settings fields (e.g., "logging.level"), this also updates
// m.config to keep it in sync. For top-level struct values like "settings" or
// "catalogs", only viper is updated (the caller should modify cfg directly instead).
func (m *Manager) Set(key string, value any) {
	m.v.Set(key, value)
	m.recordUserOverride(key, value)

	// Keep m.config in sync for individual settings fields
	if m.config != nil {
		switch key {
		case "logging.level":
			switch v := value.(type) {
			case string:
				m.config.Logging.Level = v
			case int:
				m.config.Logging.Level = strconv.Itoa(v)
			}
		case "logging.format":
			if v, ok := value.(string); ok {
				m.config.Logging.Format = v
			}
		case "logging.timestamps":
			if v, ok := value.(bool); ok {
				m.config.Logging.Timestamps = v
			}
		case "logging.enableProfiling":
			if v, ok := value.(bool); ok {
				m.config.Logging.EnableProfiling = v
			}
		case "settings.quiet":
			if v, ok := value.(bool); ok {
				m.config.Settings.Quiet = v
			}
		case "settings.noColor":
			if v, ok := value.(bool); ok {
				m.config.Settings.NoColor = v
			}
		case "settings.defaultCatalog":
			if v, ok := value.(string); ok {
				m.config.Settings.DefaultCatalog = v
			}
		case "settings.disableOfficialCatalog", "settings.disableofficialcatalog":
			b := boolPtrFromValue(value)
			m.config.Settings.DisableOfficialCatalog = b != nil && *b
		case "settings.disableEmbeddedAuthDefaults", "settings.disableembeddedauthdefaults":
			b := boolPtrFromValue(value)
			m.config.Settings.DisableEmbeddedAuthDefaults = b != nil && *b
		case "settings.disableOfficialProviders", "settings.disableofficialproviders":
			b := boolPtrFromValue(value)
			m.config.Settings.DisableOfficialProviders = b != nil && *b
		case "settings.disableOfficialAuthHandlers", "settings.disableofficialauthhandlers":
			b := boolPtrFromValue(value)
			m.config.Settings.DisableOfficialAuthHandlers = b != nil && *b
		case "telemetry.enabled":
			m.config.Telemetry.Enabled = boolPtrFromValue(value)
		case "telemetry.endpoint":
			if v, ok := value.(string); ok {
				m.config.Telemetry.Endpoint = v
			} else if value == nil {
				m.config.Telemetry.Endpoint = ""
			}
		case "telemetry.protocol":
			if v, ok := value.(string); ok {
				m.config.Telemetry.Protocol = v
			} else if value == nil {
				m.config.Telemetry.Protocol = ""
			}
		case "telemetry.insecure":
			b := boolPtrFromValue(value)
			m.config.Telemetry.Insecure = b != nil && *b
			m.markUserTelemetryKey("insecure", value != nil)
		case "telemetry.serviceName", "telemetry.servicename":
			if v, ok := value.(string); ok {
				m.config.Telemetry.ServiceName = v
			} else if value == nil {
				m.config.Telemetry.ServiceName = ""
			}
		case "telemetry.samplerType", "telemetry.samplertype":
			if v, ok := value.(string); ok {
				m.config.Telemetry.SamplerType = v
			} else if value == nil {
				m.config.Telemetry.SamplerType = ""
			}
		case "telemetry.samplerArg", "telemetry.samplerarg":
			switch v := value.(type) {
			case float64:
				m.config.Telemetry.SamplerArg = v
			case int:
				m.config.Telemetry.SamplerArg = float64(v)
			case string:
				if f, err := strconv.ParseFloat(strings.TrimSpace(v), 64); err == nil {
					m.config.Telemetry.SamplerArg = f
				}
			case nil:
				m.config.Telemetry.SamplerArg = 0
			}
			m.markUserTelemetryKey("samplerArg", value != nil)
		case "telemetry.headers":
			if value == nil {
				m.config.Telemetry.Headers = nil
			} else if rawMap, ok := value.(map[string]string); ok {
				m.config.Telemetry.Headers = lowerHeaderMap(rawMap)
			}
			m.v.Set("telemetry", m.persistedTelemetryMap())
		case "telemetry.caFile", "telemetry.cafile":
			if v, ok := value.(string); ok {
				m.config.Telemetry.CAFile = v
			} else if value == nil {
				m.config.Telemetry.CAFile = ""
			}
		case "telemetry.caCert", "telemetry.cacert":
			if v, ok := value.(string); ok {
				m.config.Telemetry.CACert = v
			} else if value == nil {
				m.config.Telemetry.CACert = ""
			}
		case "telemetry.authProvider", "telemetry.authprovider":
			if v, ok := value.(string); ok {
				m.config.Telemetry.AuthProvider = v
			} else if value == nil {
				m.config.Telemetry.AuthProvider = ""
			}
		case "telemetry.authScope", "telemetry.authscope":
			if v, ok := value.(string); ok {
				m.config.Telemetry.AuthScope = v
			} else if value == nil {
				m.config.Telemetry.AuthScope = ""
			}
		case "telemetry.shutdownTimeout", "telemetry.shutdowntimeout":
			if v, ok := value.(string); ok {
				m.config.Telemetry.ShutdownTimeout = v
			} else if value == nil {
				m.config.Telemetry.ShutdownTimeout = ""
			}
		case "httpClient.allowPrivateIPs":
			m.config.HTTPClient.AllowPrivateIPs = boolPtrFromValue(value)
		case "httpClient.trustProxyResolution":
			m.config.HTTPClient.TrustProxyResolution = boolPtrFromValue(value)
		case "httpClient.trustedProxy":
			m.config.HTTPClient.TrustedProxy = boolPtrFromValue(value)
		case "httpClient.allowedPrivateCIDRs":
			m.config.HTTPClient.AllowedPrivateCIDRs = stringSlicePtrFromValue(value)
		case "plugins.env.allow":
			// Synchronize the typed config so Save validates the list before
			// anything is written, and persist it as a list rather than the
			// raw comma-separated string. A malformed entry is kept as given
			// so Validate names it.
			entries := discoverySliceFromValue(value)
			m.config.Plugins.Env.Allow = entries
			m.v.Set("plugins.env.allow", entries)
			m.recordUserOverride("plugins.env.allow", entries)
		case "action.ciOutput":
			switch v := value.(type) {
			case string:
				m.config.Action.CIOutput = v
			case bool:
				m.config.Action.CIOutput = strconv.FormatBool(v)
			case int:
				m.config.Action.CIOutput = strconv.Itoa(v)
			case nil:
				m.config.Action.CIOutput = ""
			}
		case "auth.browser":
			switch v := value.(type) {
			case string:
				m.config.Auth.Browser = v
			case bool:
				m.config.Auth.Browser = strconv.FormatBool(v)
			case int:
				m.config.Auth.Browser = strconv.Itoa(v)
			case nil:
				m.config.Auth.Browser = ""
			}
		case "auth.git.allowInsecureHttp", "auth.git.allowinsecurehttp":
			if m.config.Auth.Git == nil {
				m.config.Auth.Git = &GitAuthConfig{}
			}
			b := boolPtrFromValue(value)
			m.config.Auth.Git.AllowInsecureHTTP = b != nil && *b
		case "discovery.actionFiles", "discovery.actionfiles":
			entries := discoverySliceFromValue(value)
			m.config.Discovery.ActionFiles = entries
			m.markSetDiscoveryField("actionFiles")
			m.v.Set("discovery.actionFiles", entries)
		case "discovery.additionalFileNames", "discovery.additionalfilenames":
			entries := discoverySliceFromValue(value)
			m.config.Discovery.AdditionalFileNames = entries
			m.markSetDiscoveryField("additionalFileNames")
			m.v.Set("discovery.additionalFileNames", entries)
		case "providers.allowed":
			entries := discoverySliceFromValue(value)
			m.config.Providers.Allowed = entries
			m.markSetProvidersField("allowed")
			m.v.Set("providers.allowed", entries)
		case "providers.denied":
			entries := discoverySliceFromValue(value)
			m.config.Providers.Denied = entries
			m.markSetProvidersField("denied")
			m.v.Set("providers.denied", entries)
		case "providers.allowedCatalogs", "providers.allowedcatalogs":
			entries := discoverySliceFromValue(value)
			m.config.Providers.AllowedCatalogs = entries
			m.markSetProvidersField("allowedCatalogs")
			m.v.Set("providers.allowedCatalogs", entries)
		case "providers.allowExternal", "providers.allowexternal":
			b := boolPtrFromValue(value)
			m.config.Providers.AllowExternal = b
			m.markSetProvidersField("allowExternal")
			m.v.Set("providers.allowExternal", b)
		case "apiServer.requestContext.allowedHeaders", "apiserver.requestcontext.allowedheaders":
			entries := discoverySliceFromValue(value)
			m.config.APIServer.RequestContext.AllowedHeaders = entries
			m.v.Set("apiServer.requestContext.allowedHeaders", entries)
		case "apiServer.requestContext.includePII", "apiserver.requestcontext.includepii":
			b := boolPtrFromValue(value)
			m.config.APIServer.RequestContext.IncludePII = b != nil && *b
			m.v.Set("apiServer.requestContext.includePII", m.config.APIServer.RequestContext.IncludePII)
		case "apiServer.requestContext.trustProxy", "apiserver.requestcontext.trustproxy":
			b := boolPtrFromValue(value)
			m.config.APIServer.RequestContext.TrustProxy = b != nil && *b
			m.v.Set("apiServer.requestContext.trustProxy", m.config.APIServer.RequestContext.TrustProxy)
		default:
			if hk, ok := TelemetryHeaderKey(key); ok {
				m.config.Telemetry.Headers = lowerHeaderMap(m.config.Telemetry.Headers)
				if value == nil {
					delete(m.config.Telemetry.Headers, hk)
				} else {
					if m.config.Telemetry.Headers == nil {
						m.config.Telemetry.Headers = map[string]string{}
					}
					m.config.Telemetry.Headers[hk] = fmt.Sprint(value)
				}
				m.v.Set("telemetry", m.persistedTelemetryMap())
			}
		}
	}
}

func lookupRequestContextField(root map[string]any, field string) (any, bool) {
	_, av, ok := lookupMapFold(root, "apiServer")
	if !ok {
		return nil, false
	}
	am, ok := av.(map[string]any)
	if !ok {
		return nil, false
	}
	_, rv, ok := lookupMapFold(am, "requestContext")
	if !ok {
		return nil, false
	}
	rm, ok := rv.(map[string]any)
	if !ok {
		return nil, false
	}
	_, fv, ok := lookupMapFold(rm, field)
	return fv, ok
}

func hasRequestContextField(root map[string]any, field string) bool {
	_, ok := lookupRequestContextField(root, field)
	return ok
}

func dropInHasNonEmptyRequestHeaders(dropIn map[string]any) bool {
	v, ok := lookupRequestContextField(dropIn, "allowedHeaders")
	return ok && len(discoverySliceFromValue(v)) > 0
}

func dropInHasTrueRequestBool(dropIn map[string]any, field string) bool {
	v, ok := lookupRequestContextField(dropIn, field)
	if !ok {
		return false
	}
	b, _ := v.(bool)
	return b
}

func (m *Manager) syncRequestContextToViper() {
	if m.config == nil {
		return
	}
	rc := m.config.APIServer.RequestContext
	if len(rc.AllowedHeaders) > 0 {
		m.v.Set("apiServer.requestContext.allowedHeaders", slices.Clone(rc.AllowedHeaders))
	} else if rc.AllowedHeaders != nil || m.v.IsSet("apiServer.requestContext.allowedHeaders") || hasRequestContextField(m.userSettings, "allowedHeaders") {
		m.v.Set("apiServer.requestContext.allowedHeaders", []string{})
	}
	if rc.IncludePII || m.v.IsSet("apiServer.requestContext.includePII") || hasRequestContextField(m.userSettings, "includePII") {
		m.v.Set("apiServer.requestContext.includePII", rc.IncludePII)
	}
	if rc.TrustProxy || m.v.IsSet("apiServer.requestContext.trustProxy") || hasRequestContextField(m.userSettings, "trustProxy") {
		m.v.Set("apiServer.requestContext.trustProxy", rc.TrustProxy)
	}
}

func (m *Manager) applyPersistedRequestContext(effMap, userForPrune map[string]any) {
	if m.config == nil {
		return
	}

	// Normalize any case-folded userSettings/setUserOverrides entries under apiServer.requestContext
	// so pruneDropIn compares canonical YAML tag names without creating duplicate keys.
	if apiKey, apiVal, ok := lookupMapFold(userForPrune, "apiServer"); ok {
		if apiMap, isMap := apiVal.(map[string]any); isMap {
			if apiKey != "apiServer" {
				delete(userForPrune, apiKey)
				userForPrune["apiServer"] = apiMap
			}
			if rcKey, rcVal, hasRC := lookupMapFold(apiMap, "requestContext"); hasRC {
				if origRC, isRCMap := rcVal.(map[string]any); isRCMap {
					delete(apiMap, rcKey)
					normRC := make(map[string]any, len(origRC))
					for k, v := range origRC {
						switch {
						case strings.EqualFold(k, "allowedHeaders"):
							normRC["allowedHeaders"] = v
						case strings.EqualFold(k, "includePII"):
							normRC["includePII"] = v
						case strings.EqualFold(k, "trustProxy"):
							normRC["trustProxy"] = v
						default:
							normRC[k] = v
						}
					}
					apiMap["requestContext"] = normRC
				}
			}
		}
	}

	ensureRequestContextMap := func(root map[string]any) map[string]any {
		apiMap, ok := root["apiServer"].(map[string]any)
		if !ok {
			apiMap = make(map[string]any, 1)
			root["apiServer"] = apiMap
		}
		rcMap, ok := apiMap["requestContext"].(map[string]any)
		if !ok {
			rcMap = make(map[string]any, 3)
			apiMap["requestContext"] = rcMap
		}
		return rcMap
	}

	rc := m.config.APIServer.RequestContext
	// Non-zero values are already marshaled into effMap with YAML-compatible types ([]any, bool)
	// so unchanged drop-in values match reflect.DeepEqual and prune cleanly. Only materialize
	// zero/empty overrides when revoking a user-configured or non-zero drop-in setting.
	if len(rc.AllowedHeaders) == 0 && (rc.AllowedHeaders != nil || hasRequestContextField(userForPrune, "allowedHeaders") || dropInHasNonEmptyRequestHeaders(m.dropIn)) {
		ensureRequestContextMap(effMap)["allowedHeaders"] = []any{}
		ensureRequestContextMap(userForPrune)["allowedHeaders"] = []any{}
	}
	if !rc.IncludePII && (hasRequestContextField(userForPrune, "includePII") || dropInHasTrueRequestBool(m.dropIn, "includePII")) {
		ensureRequestContextMap(effMap)["includePII"] = false
		ensureRequestContextMap(userForPrune)["includePII"] = false
	}
	if !rc.TrustProxy && (hasRequestContextField(userForPrune, "trustProxy") || dropInHasTrueRequestBool(m.dropIn, "trustProxy")) {
		ensureRequestContextMap(effMap)["trustProxy"] = false
		ensureRequestContextMap(userForPrune)["trustProxy"] = false
	}
}

// discoverySliceFromValue coerces a value passed to Manager.Set into the
// []string slice stored on DiscoveryConfig. Comma-separated strings have
// incidental whitespace trimmed around non-empty elements while preserving
// empty or whitespace-only segments so Config.Validate rejects malformed input.
// Explicit empty inputs ("", nil, []string{}) yield a non-nil empty slice so
// Save and SaveAs preserve cleared overrides over lower configuration layers.
func discoverySliceFromValue(value any) []string {
	switch v := value.(type) {
	case nil:
		return []string{}
	case []string:
		if len(v) == 0 {
			return []string{}
		}
		entries := make([]string, len(v))
		for i, item := range v {
			if trimmed := strings.TrimSpace(item); trimmed != "" {
				entries[i] = trimmed
			} else {
				entries[i] = item
			}
		}
		return entries
	case []any:
		if len(v) == 0 {
			return []string{}
		}
		entries := make([]string, len(v))
		for i, item := range v {
			s, ok := item.(string)
			if !ok {
				return []string{""}
			}
			if trimmed := strings.TrimSpace(s); trimmed != "" {
				entries[i] = trimmed
			} else {
				entries[i] = s
			}
		}
		return entries
	case string:
		if v == "" {
			return []string{}
		}
		parts := strings.Split(v, ",")
		entries := make([]string, len(parts))
		for i, part := range parts {
			if trimmed := strings.TrimSpace(part); trimmed != "" {
				entries[i] = trimmed
			} else {
				entries[i] = part
			}
		}
		return entries
	case bool:
		return []string{strconv.FormatBool(v)}
	case int:
		return []string{strconv.Itoa(v)}
	default:
		return []string{""}
	}
}

// boolPtrFromValue coerces a value passed to Manager.Set into the *bool a
// destination-address policy field stores, preserving the absent-versus-false
// distinction those fields rely on.
//
// Viper stores whatever Set was given, but Save then overwrites the whole
// httpClient subtree from m.config, so any field Set does not synchronize into
// m.config is silently lost on the next save -- a `config set` reports success
// and the value is gone on reload. Both layers must agree.
//
// A value this helper cannot interpret yields nil (unset) rather than a guess:
// persisting an unrecognized form of a security setting would store a value Load
// cannot round-trip, and viper's copy is overwritten from m.config on Save
// regardless.
func boolPtrFromValue(value any) *bool {
	switch v := value.(type) {
	case bool:
		return &v
	case string:
		switch strings.ToLower(v) {
		case "true":
			r := true
			return &r
		case "false":
			r := false
			return &r
		}
	}
	return nil
}

// stringSlicePtrFromValue coerces a value passed to Manager.Set into the
// *[]string AllowedPrivateCIDRs stores, preserving the absent-versus-empty
// distinction that field documents: a nil pointer is omitted from the saved
// file (allowPrivateIPs stays in force), while a pointer to an empty slice
// marshals as "[]" (a deliberate "no exceptions" that overrides it).
//
// A CLI `config set` passes a single argument, so a string value is read as a
// comma-separated entry list. An empty or whitespace-only string is treated as
// clearing the field (absent, nil) rather than an empty list, because
// "no exceptions" silently narrows an allowPrivateIPs: true configuration and
// must not happen by accident; physical removal is Delete's job.
func stringSlicePtrFromValue(value any) *[]string {
	switch v := value.(type) {
	case []string:
		entries := make([]string, len(v))
		copy(entries, v)
		return &entries
	case []any:
		entries := make([]string, 0, len(v))
		for _, item := range v {
			s, ok := item.(string)
			if !ok {
				return nil
			}
			entries = append(entries, s)
		}
		return &entries
	case string:
		if strings.TrimSpace(v) == "" {
			return nil
		}
		entries := make([]string, 0, strings.Count(v, ",")+1)
		for _, part := range strings.Split(v, ",") {
			if entry := strings.TrimSpace(part); entry != "" {
				entries = append(entries, entry)
			}
		}
		return &entries
	}
	return nil
}

// Delete removes a configuration key from the user's config file on disk.
// Unlike Set(key, nil), this physically removes the key from the YAML so that
// embedded defaults or Viper defaults take effect on next Load().
// It operates directly on the YAML file to avoid Viper's inability to truly
// delete keys.
//
// Returns true if the key was found and removed, false if it was not present.
// A missing config file is treated as a no-op (returns false, nil).
func (m *Manager) Delete(key string) (bool, error) {
	configPath, err := m.configPathOrError()
	if err != nil {
		return false, err
	}

	data, err := os.ReadFile(configPath) //nolint:gosec // config path from trusted source
	if err != nil {
		if os.IsNotExist(err) {
			return false, nil // no config file means nothing to delete
		}
		return false, fmt.Errorf("reading config file: %w", err)
	}

	var rawCfg map[string]any
	if err := yaml.Unmarshal(data, &rawCfg); err != nil {
		return false, fmt.Errorf("parsing config file: %w", err)
	}
	if rawCfg == nil {
		return false, nil // nothing to delete
	}

	normalizeRawTelemetryHeaders(rawCfg)
	if hk, ok := TelemetryHeaderKey(key); ok {
		key = "telemetry.headers." + hk
	}
	if !deleteNestedKey(rawCfg, strings.Split(key, ".")) {
		return false, nil // key not present, nothing to do
	}

	out, err := yaml.Marshal(rawCfg)
	if err != nil {
		return false, fmt.Errorf("marshaling config: %w", err)
	}
	if err := writePrivateConfigFileAtomic(configPath, out); err != nil {
		return false, fmt.Errorf("writing config file: %w", err)
	}
	m.userSettings = rawCfg
	if m.setUserOverrides != nil {
		deleteNestedKeyCaseInsensitive(m.setUserOverrides, strings.Split(key, "."))
	}
	switch strings.ToLower(key) {
	case "discovery":
		m.setDiscoveryFields = nil
	case "discovery.actionfiles":
		delete(m.setDiscoveryFields, "actionFiles")
	case "discovery.additionalfilenames":
		delete(m.setDiscoveryFields, "additionalFileNames")
	case "providers":
		m.setProvidersFields = nil
	case "providers.allowed":
		delete(m.setProvidersFields, "allowed")
	case "providers.denied":
		delete(m.setProvidersFields, "denied")
	case "providers.allowedcatalogs":
		delete(m.setProvidersFields, "allowedCatalogs")
	case "providers.allowexternal":
		delete(m.setProvidersFields, "allowExternal")
	case "telemetry":
		m.setTelemetryFields = nil
	case "telemetry.insecure":
		delete(m.setTelemetryFields, "insecure")
	case "telemetry.samplerarg":
		delete(m.setTelemetryFields, "samplerArg")
	}
	return true, nil
}

// deleteNestedKey removes a key from a nested map structure given a path of
// dot-separated segments. Returns true if the key was found and removed.
func deleteNestedKey(m map[string]any, parts []string) bool {
	if len(parts) == 0 {
		return false
	}
	if len(parts) == 1 {
		if _, exists := m[parts[0]]; exists {
			delete(m, parts[0])
			return true
		}
		return false
	}
	// Traverse into the next level.
	next, ok := m[parts[0]].(map[string]any)
	if !ok {
		return false
	}
	deleted := deleteNestedKey(next, parts[1:])
	// Clean up empty parent maps.
	if deleted && len(next) == 0 {
		delete(m, parts[0])
	}
	return deleted
}

// Config returns the loaded configuration.
func (m *Manager) Config() *Config {
	return m.config
}

// ParsedProviders returns the providers policy parsed during Load even when
// validation failed, preserving raw entries so downstream policy resolution
// fails closed on invalid provider rules.
func (m *Manager) ParsedProviders() ProvidersPolicyConfig {
	return ProvidersPolicyConfig{
		Allowed:         slices.Clone(m.parsedProviders.Allowed),
		Denied:          slices.Clone(m.parsedProviders.Denied),
		AllowedCatalogs: slices.Clone(m.parsedProviders.AllowedCatalogs),
		AllowExternal:   cloneBoolPtr(m.parsedProviders.AllowExternal),
		PolicySources:   m.parsedProviders.PolicySources,
	}
}

// EncodeLockedProvidersPolicy serializes p as JSON for propagation to child
// test processes via <PREFIX>_LOCKED_PROVIDERS_POLICY.
func EncodeLockedProvidersPolicy(p ProvidersPolicyConfig) (string, error) {
	raw, err := json.Marshal(p)
	if err != nil {
		return "", fmt.Errorf("encoding locked provider policy: %w", err)
	}
	return string(raw), nil
}

// ApplyLockedProvidersEnv enforces any <PREFIX>_LOCKED_PROVIDERS_POLICY
// inherited from a parent host process onto dst so child CLI flags or config
// files can narrow, never weaken, active host provider restrictions.
func ApplyLockedProvidersEnv(envPrefix string, dst *ProvidersPolicyConfig) error {
	if dst == nil {
		return nil
	}
	if envPrefix == "" {
		envPrefix = EnvPrefix
	}
	raw, ok := os.LookupEnv(envPrefix + LockedProvidersPolicyEnvSuffix)
	if !ok || strings.TrimSpace(raw) == "" {
		return nil
	}
	var locked ProvidersPolicyConfig
	if err := json.Unmarshal([]byte(raw), &locked); err != nil {
		return fmt.Errorf("malformed %s: %w", envPrefix+LockedProvidersPolicyEnvSuffix, err)
	}
	normalizeProvidersPolicyEntries(&locked)
	if err := locked.Validate(); err != nil {
		return fmt.Errorf("invalid %s: %w", envPrefix+LockedProvidersPolicyEnvSuffix, err)
	}

	if len(locked.Denied) > 0 {
		for _, d := range locked.Denied {
			if !slices.Contains(dst.Denied, d) {
				dst.Denied = append(dst.Denied, d)
			}
		}
		dst.PolicySources.Denied = locked.EffectiveDeniedSource()
	}

	if len(locked.Allowed) > 0 {
		if len(dst.Allowed) == 0 {
			dst.Allowed = slices.Clone(locked.Allowed)
			dst.PolicySources.Allowed = locked.EffectiveAllowedSource()
		} else {
			filtered := make([]string, 0, len(dst.Allowed))
			for _, entry := range dst.Allowed {
				if lockedAllowlistCovers(locked.Allowed, entry) {
					filtered = append(filtered, entry)
				}
			}
			if len(filtered) > 0 {
				dst.Allowed = filtered
			} else {
				dst.Allowed = slices.Clone(locked.Allowed)
				for _, entry := range locked.Allowed {
					if !slices.Contains(dst.Denied, entry) {
						dst.Denied = append(dst.Denied, entry)
					}
				}
				dst.PolicySources.Allowed = locked.EffectiveAllowedSource()
				if dst.PolicySources.Denied == "" {
					dst.PolicySources.Denied = locked.EffectiveAllowedSource()
				}
			}
		}
	}

	if len(locked.AllowedCatalogs) > 0 {
		if len(dst.AllowedCatalogs) == 0 {
			dst.AllowedCatalogs = slices.Clone(locked.AllowedCatalogs)
			dst.PolicySources.AllowedCatalogs = locked.EffectiveAllowedCatalogsSource()
		} else {
			filtered := make([]string, 0, len(dst.AllowedCatalogs))
			for _, cat := range dst.AllowedCatalogs {
				if slices.ContainsFunc(locked.AllowedCatalogs, func(lc string) bool {
					return strings.EqualFold(lc, cat)
				}) {
					filtered = append(filtered, cat)
				}
			}
			if len(filtered) > 0 {
				dst.AllowedCatalogs = filtered
			} else {
				dst.AllowedCatalogs = slices.Clone(locked.AllowedCatalogs)
				dst.PolicySources.AllowedCatalogs = locked.EffectiveAllowedCatalogsSource()
				b := false
				dst.AllowExternal = &b
			}
		}
	}

	if locked.AllowExternal != nil && !*locked.AllowExternal {
		b := false
		dst.AllowExternal = &b
		dst.PolicySources.AllowExternal = locked.EffectiveAllowExternalSource()
	}

	return nil
}

func lockedAllowlistCovers(locked []string, candidate string) bool {
	if slices.Contains(locked, candidate) {
		return true
	}
	idx := strings.IndexByte(candidate, '/')
	if idx <= 0 {
		return false
	}
	candCat := candidate[:idx]
	return slices.Contains(locked, candCat+"/*")
}

// ConfigPath returns the path to the config file.
func (m *Manager) ConfigPath() string {
	p, _ := m.configPathOrError()
	return p
}

// ConfigDir returns the directory containing the config file. This is the
// anchor for the config.d drop-in directory and for resolving relative paths
// referenced from configuration. Returns an empty string only when the config
// path cannot be determined.
func (m *Manager) ConfigDir() string {
	p, err := m.configPathOrError()
	if err != nil || p == "" {
		return ""
	}
	return filepath.Dir(p)
}

// configPathOrError resolves the config file path, returning an error with the
// root cause when the path cannot be determined.
func (m *Manager) configPathOrError() (string, error) {
	used := m.v.ConfigFileUsed()
	if used != "" {
		return used, nil
	}
	// Return the configured path if no file has been loaded yet
	if m.configPath != "" {
		return m.configPath, nil
	}
	// Return default XDG path
	defaultPath, err := paths.ConfigFileFor(m.appName)
	if err != nil {
		return "", fmt.Errorf("failed to determine config path: %w", err)
	}
	if defaultPath == "" {
		return "", fmt.Errorf("failed to determine config path: resolved to empty string")
	}
	return defaultPath, nil
}

// IsSet checks if a configuration key is set.
func (m *Manager) IsSet(key string) bool {
	return m.v.IsSet(key)
}

// AllSettings returns all settings as a map.
func (m *Manager) AllSettings() map[string]any {
	return m.v.AllSettings()
}

// Global returns the global configuration (loads once).
func Global() (*Config, error) {
	globalConfigMu.Lock()
	defer globalConfigMu.Unlock()
	if !globalConfigInitialized {
		mgr := NewManager("")
		globalConfig, globalConfigErr = mgr.Load()
		globalConfigInitialized = true
	}
	return globalConfig, globalConfigErr
}

// ResetGlobal resets the global configuration (primarily for testing).
func ResetGlobal() {
	globalConfigMu.Lock()
	defer globalConfigMu.Unlock()
	globalConfigInitialized = false
	globalConfig = nil
	globalConfigErr = nil
}

// DefaultConfigPath returns the default configuration file path.
// Uses XDG Base Directory Specification.
func DefaultConfigPath() (string, error) {
	return paths.ConfigFile()
}
