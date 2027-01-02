// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package settings

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/oakwood-commons/scafctl/pkg/paths"
)

const (
	// CliBinaryName is the default standalone binary name.
	CliBinaryName = "scafctl"

	// ModulePath is the Go module path for the scafctl engine.
	ModulePath = "github.com/oakwood-commons/scafctl"

	// DefaultBuildVersion is the uninjected default value of VersionInformation.BuildVersion.
	DefaultBuildVersion = "v0.0.0-nightly"
)

// safeNameRe matches characters that are NOT alphanumeric, underscore, hyphen, or dot.
var safeNameRe = regexp.MustCompile(`[^A-Za-z0-9._-]`)

// executableExtensions lists platform executable and launcher suffixes stripped
// by SanitizeBinaryName so dotted binary names (e.g. "mycli.tools") remain
// intact and normalization is idempotent.
var executableExtensions = []string{".exe", ".bat", ".ps1", ".sh"}

// SanitizeBinaryName normalizes a raw binary name into a safe identifier.
// It strips directory components and trailing executable extensions, replaces
// unsafe characters with underscores, and falls back to CliBinaryName when the
// result is empty. Normalization is idempotent so passing an already-sanitized
// dotted identifier (such as "mycli.tools") preserves the full name.
func SanitizeBinaryName(raw string) string {
	name := filepath.Base(raw)
	name = safeNameRe.ReplaceAllString(name, "_")
	for {
		prev := name
		name = strings.Trim(name, "_")
		name = trimExecutableExtensions(name)
		if name == prev {
			break
		}
	}
	if name == "" || name == "." || name == ".." {
		return CliBinaryName
	}
	return name
}

func trimExecutableExtensions(name string) string {
	for {
		lower := strings.ToLower(name)
		trimmed := false
		for _, ext := range executableExtensions {
			if strings.HasSuffix(lower, ext) {
				name = name[:len(name)-len(ext)]
				trimmed = true
				break
			}
		}
		if !trimmed {
			return name
		}
	}
}

// SafeEnvPrefix returns an environment variable prefix derived from a binary name.
// It upper-cases the name and replaces non-alphanumeric characters with underscores.
func SafeEnvPrefix(binaryName string) string {
	replacer := strings.NewReplacer("-", "_", ".", "_")
	return strings.ToUpper(replacer.Replace(binaryName))
}

// IsNoColorEnv reports whether terminal color and decorative icons should be
// disabled based on the environment: either NO_COLOR is set to a non-empty
// value (https://no-color.org) or TERM is set to "dumb".
func IsNoColorEnv() bool {
	return os.Getenv("NO_COLOR") != "" || os.Getenv("TERM") == "dumb"
}

// Timeout defaults
const (
	// DefaultResolverTimeout is the default timeout for individual resolver execution.
	DefaultResolverTimeout = 30 * time.Second

	// DefaultPhaseTimeout is the default timeout for resolver phase execution.
	DefaultPhaseTimeout = 5 * time.Minute

	// DefaultActionTimeout is the default timeout for action execution.
	DefaultActionTimeout = 5 * time.Minute

	// DefaultGracePeriod is the default grace period for action cancellation.
	DefaultGracePeriod = 30 * time.Second

	// DefaultActionCIOutput is the default CI output mode for action execution ("auto", "none", "github-actions").
	DefaultActionCIOutput = "auto"

	// DefaultProgressMode is the default progress display mode for execution commands ("auto", "tty", "plain", "none").
	DefaultProgressMode = "auto"

	// DefaultPluginFetchTimeout is the default timeout for fetching plugins from catalogs.
	DefaultPluginFetchTimeout = 2 * time.Minute

	// DefaultPluginResolveTimeout is the default timeout for plugin resolution
	DefaultPluginResolveTimeout = 30 * time.Second
)

// File conflict defaults
const (
	// DefaultConflictStrategy is the default conflict resolution strategy for file writes.
	DefaultConflictStrategy = "error"

	// DefaultMaxBackups is the maximum number of backup files (.bak, .bak.1, etc.) per source file.
	DefaultMaxBackups = 5
)

// HTTP client defaults
const (
	// DefaultHTTPTimeout is the default timeout for HTTP requests.
	DefaultHTTPTimeout = 30 * time.Second

	// DefaultHTTPRetryMax is the default maximum number of HTTP retries.
	DefaultHTTPRetryMax = 3

	// DefaultHTTPRetryWaitMinimum is the minimum wait time between HTTP retries.
	DefaultHTTPRetryWaitMinimum = 1 * time.Second

	// DefaultHTTPRetryWaitMaximum is the maximum wait time between HTTP retries.
	DefaultHTTPRetryWaitMaximum = 30 * time.Second

	// DefaultHTTPCacheTTL is the default TTL for HTTP cache entries.
	DefaultHTTPCacheTTL = 10 * time.Minute

	// DefaultHTTPCacheKeyPrefix is the default prefix for HTTP cache keys.
	DefaultHTTPCacheKeyPrefix = "scafctl:"

	// DefaultRegistryConcurrency is the maximum number of concurrent OCI
	// registry requests when listing artifacts. Bounded to avoid
	// rate-limiting (429s) on registries like GHCR or Docker Hub.
	DefaultRegistryConcurrency = 5
)

// CacheDirFor returns the root cache directory for the given binary name.
// An empty binaryName defaults to CliBinaryName.
func CacheDirFor(binaryName string) string {
	binaryName = SanitizeBinaryName(binaryName)
	return filepath.Join(paths.CacheHome(), binaryName)
}

// HTTPCacheDirFor returns the HTTP cache directory for the given binary name.
// An empty binaryName defaults to CliBinaryName.
func HTTPCacheDirFor(binaryName string) string {
	return filepath.Join(CacheDirFor(binaryName), paths.HTTPCacheDirName)
}

// DefaultHTTPCacheDir returns the default directory for HTTP cache.
// Uses XDG Base Directory Specification:
//   - Linux: ~/.cache/scafctl/http-cache/
//   - macOS: ~/.cache/scafctl/http-cache/
//   - Windows: %LOCALAPPDATA%\cache\scafctl\http-cache\
func DefaultHTTPCacheDir() string {
	return HTTPCacheDirFor(CliBinaryName)
}

// Size limits
const (
	// DefaultPluginCacheMaxSize is the default maximum size for the managed
	// plugin cache in API server mode. Parsed as a human-readable byte string
	// (e.g., "512MB", "1GB"). 512 MB comfortably holds ~35 plugins with room
	// for version overlap during updates.
	DefaultPluginCacheMaxSize = "512MB"

	// DefaultMaxResponseBodySize is the maximum HTTP response body size the
	// HTTP provider will read into memory (100 MB). This prevents denial of
	// service via unbounded response bodies from malicious or misconfigured
	// servers. Configurable per-deployment via httpClient.maxResponseBodySize.
	DefaultMaxResponseBodySize int64 = 100 * 1024 * 1024

	// DefaultMaxCacheFileSize is the maximum size for a single cached file (10MB).
	DefaultMaxCacheFileSize = 10 * 1024 * 1024

	// DefaultMemoryCacheSize is the maximum number of entries in memory caches.
	DefaultMemoryCacheSize = 1000

	// DefaultWarnValueSize is the threshold for warning about large resolver values (1MB).
	DefaultWarnValueSize = 1024 * 1024

	// DefaultMaxValueSize is the maximum allowed resolver value size (10MB).
	DefaultMaxValueSize = 10 * 1024 * 1024
)

// UnknownResolverPolicy controls how the run commands treat -r/--resolver
// parameters whose key does not match any declared parameter (i.e. no resolver
// consumes it). The strict default rejects them to catch typos and stale
// inputs; callers driving a solution with a superset of inputs (e.g. a shared
// parameter file) can relax it.
type UnknownResolverPolicy string

const (
	// UnknownResolverError rejects unknown -r keys with an error (the strict
	// default).
	UnknownResolverError UnknownResolverPolicy = "error"

	// UnknownResolverWarn proceeds after printing a warning that names the
	// unknown -r keys (still surfaces likely typos).
	UnknownResolverWarn UnknownResolverPolicy = "warn"

	// UnknownResolverIgnore silently accepts unknown -r keys.
	UnknownResolverIgnore UnknownResolverPolicy = "ignore"

	// DefaultUnknownResolverPolicy is the strict default: unknown -r keys are
	// treated as errors.
	DefaultUnknownResolverPolicy = UnknownResolverError
)

// ParseUnknownResolverPolicy validates and normalizes a policy string. An empty
// string resolves to DefaultUnknownResolverPolicy. Unrecognized values return
// an error naming the valid choices.
func ParseUnknownResolverPolicy(s string) (UnknownResolverPolicy, error) {
	switch UnknownResolverPolicy(strings.ToLower(strings.TrimSpace(s))) {
	case "":
		return DefaultUnknownResolverPolicy, nil
	case UnknownResolverError:
		return UnknownResolverError, nil
	case UnknownResolverWarn:
		return UnknownResolverWarn, nil
	case UnknownResolverIgnore:
		return UnknownResolverIgnore, nil
	default:
		return "", fmt.Errorf("invalid unknown-resolver policy %q (valid: error, warn, ignore)", s)
	}
}

// ValidationErrorPolicy controls how the run commands react when a resolver
// fails its validation phase. It unifies what used to be two separate booleans
// (--skip-validation and --fail-on-validation) into a single tri-state control,
// mirroring the sibling --on-unknown-resolver flag and kubectl's
// --validate=strict|warn|ignore semantics.
//
// The policy governs only validation-phase failures. Resolve- and
// transform-phase failures (where a resolver produces no value) remain fatal
// under every policy, because downstream actions cannot run without a value.
type ValidationErrorPolicy string

const (
	// ValidationError treats a validation failure as fatal: the run aborts (for
	// execution commands, before any workflow action runs) and exits non-zero.
	// Partial resolved values are still emitted in the failure envelope.
	ValidationError ValidationErrorPolicy = "error"

	// ValidationWarn runs validation but treats failures as non-fatal
	// diagnostics: the resolved values are preserved, the failures are reported
	// on stderr (and in the structured envelope), and execution continues
	// (for execution commands, the workflow still runs). Only validation-only
	// failures are softened; resolve/transform failures remain fatal.
	ValidationWarn ValidationErrorPolicy = "warn"

	// ValidationIgnore skips the validation phase entirely: no validation rules
	// run, so no validation diagnostics are produced.
	ValidationIgnore ValidationErrorPolicy = "ignore"

	// DefaultValidationErrorPolicy is the safe default for execution commands
	// (run solution, run action) and the validate gate: validation failures are
	// fatal. Inspection commands (run resolver) override this to ValidationWarn.
	DefaultValidationErrorPolicy = ValidationError
)

// ParseValidationErrorPolicy validates and normalizes a policy string. An empty
// string resolves to DefaultValidationErrorPolicy. Unrecognized values return
// an error naming the valid choices.
func ParseValidationErrorPolicy(s string) (ValidationErrorPolicy, error) {
	switch ValidationErrorPolicy(strings.ToLower(strings.TrimSpace(s))) {
	case "":
		return DefaultValidationErrorPolicy, nil
	case ValidationError:
		return ValidationError, nil
	case ValidationWarn:
		return ValidationWarn, nil
	case ValidationIgnore:
		return ValidationIgnore, nil
	default:
		return "", fmt.Errorf("invalid on-validation-error policy %q (valid: error, warn, ignore)", s)
	}
}

// OTel / telemetry defaults
const (
	// OTelProtocolGRPC is the OTLP/gRPC transport protocol identifier.
	OTelProtocolGRPC = "grpc"

	// OTelProtocolHTTPProtobuf is the OTLP/HTTP protobuf transport protocol identifier.
	OTelProtocolHTTPProtobuf = "http/protobuf"

	// DefaultOTelProtocol is the default OTLP transport protocol when unset.
	DefaultOTelProtocol = OTelProtocolGRPC

	// DefaultOTelSamplerType is the default trace sampler. always_on means every
	// span is recorded (appropriate for a CLI tool with low call volume).
	DefaultOTelSamplerType = "always_on"

	// DefaultOTelSamplerArg is the default argument for the sampler.
	// For traceidratio this is the sampling probability (0.0-1.0).
	DefaultOTelSamplerArg = 1.0

	// DefaultOTelShutdownTimeout bounds CLI exit flush time when a collector is unreachable.
	DefaultOTelShutdownTimeout = 1500 * time.Millisecond

	// DefaultOTelExportTimeout is the per-batch OTLP HTTP export timeout.
	DefaultOTelExportTimeout = 10 * time.Second

	// DefaultOTelAuthTokenTimeout bounds non-interactive auth token lookup during telemetry export.
	DefaultOTelAuthTokenTimeout = 1 * time.Second

	// MaxOTelCAFileBytes caps custom CA bundle file reads (1 MiB).
	MaxOTelCAFileBytes = 1 << 20

	// MaxTelemetryHeaders caps static telemetry.headers map entries.
	MaxTelemetryHeaders = 32
)

// CEL defaults
const (
	// DefaultCELCacheSize is the default size for the CEL program cache.
	DefaultCELCacheSize = 10000

	// DefaultCELCostLimit is the default cost limit for CEL expression evaluation.
	// Set to 0 to disable cost limiting.
	DefaultCELCostLimit = 1000000
)

// Go template defaults
const (
	// DefaultGoTemplateCacheSize is the default size for the Go template compilation cache.
	DefaultGoTemplateCacheSize = 10000
)

// Plugin defaults
const (
	// DefaultGRPCMaxMessageSize is the default maximum gRPC message size for
	// plugin communication (64 MB). The Go gRPC library default is 4 MB, which
	// is too small for solutions with legitimately large provider inputs or
	// outputs (e.g., large HCL files, API responses). This applies to both
	// send and receive directions.
	DefaultGRPCMaxMessageSize = 64 * 1024 * 1024

	// MinGRPCMaxMessageSize is the minimum accepted gRPC message size (1 MB).
	// Values below this floor are treated as misconfiguration and the default
	// is used instead. Matches the minimum:"1048576" validation tag on the
	// config struct.
	MinGRPCMaxMessageSize = 1024 * 1024

	// DefaultFetchConcurrency is the max concurrency for plugin fetches in FetchPlugins (errgroup limit).
	DefaultFetchConcurrency = 4
	// DefaultResolveConcurrency is the max concurrency for plugin resolves in ResolvePlugins (errgroup limit).
	DefaultResolveConcurrency = 8
	// MaxPluginFetchConcurrency is the upper bound accepted for the
	// plugins.fetchConcurrency config value. Matches the maximum:"64"
	// validation tag on the config struct.
	MaxPluginFetchConcurrency = 64
	// MaxPluginResolveConcurrency is the upper bound accepted for the
	// plugins.resolveConcurrency config value. Matches the maximum:"64"
	// validation tag on the config struct.
	MaxPluginResolveConcurrency = 64
)

// API server defaults
const (
	// DefaultAPIPort is the default port for the API server.
	DefaultAPIPort = 8080

	// DefaultAPIHost is the default host for the API server.
	// Binds to localhost only; use --host 0.0.0.0 or config to expose publicly.
	DefaultAPIHost = "127.0.0.1"

	// DefaultAPIVersion is the default API version prefix.
	DefaultAPIVersion = "v1"

	// DefaultAPIShutdownTimeout is the default graceful shutdown timeout.
	DefaultAPIShutdownTimeout = "30s"

	// DefaultAPIRequestTimeout is the default request timeout.
	DefaultAPIRequestTimeout = "60s"

	// DefaultAPIIdleTimeout is the default keep-alive idle timeout.
	//
	// It matches DefaultAPIRequestTimeout deliberately. When http.Server.IdleTimeout
	// is zero, net/http falls back to ReadTimeout (see Server.idleTimeout), which the
	// API server derives from RequestTimeout. Setting a LARGER value here would widen
	// the window an idle connection can be held open rather than bound it. The value
	// of making it explicit is that operators can now tune it; keep it <= the
	// request timeout unless deliberately loosening.
	DefaultAPIIdleTimeout = "60s"

	// DefaultAPIMaxHeaderBytes is the default maximum size of request headers
	// (1MB). Without an explicit bound, net/http applies its own default; this
	// makes the limit explicit and configurable.
	DefaultAPIMaxHeaderBytes = 1 << 20

	// MaxAPIMaxHeaderBytes is the ceiling accepted for the configurable
	// apiServer.maxHeaderBytes (4MB). Header bytes are buffered per connection
	// before any request handling, so an unbounded allowance is a cheap
	// memory-exhaustion vector; configuration validation rejects anything above
	// this. It must stay in sync with the `maximum` struct tag on
	// APIServerConfig.MaxHeaderBytes.
	MaxAPIMaxHeaderBytes = 4 << 20

	// MaxAPIAllowedHosts is the ceiling accepted for the number of
	// apiServer.allowedHosts entries. The bound is about honouring the
	// advertised schema and catching operator error, not performance -- 50
	// versus 500 suffix comparisons per request is not measurable. It exists
	// because a declared limit that nothing enforces is not a limit. It must
	// stay in sync with the `maxItems` struct tag on
	// APIServerConfig.AllowedHosts.
	MaxAPIAllowedHosts = 50

	// MaxAllowedPrivateCIDRs is the ceiling accepted for the number of
	// httpClient.allowedPrivateCIDRs entries. As with MaxAPIAllowedHosts, the
	// bound catches operator error and honours the advertised schema rather
	// than guarding performance: the list is compiled once per client, not per
	// request. It must stay in sync with the `maxItems` struct tag on
	// HTTPClientConfig.AllowedPrivateCIDRs.
	MaxAllowedPrivateCIDRs = 100

	// DefaultAPIMaxRequestSize is the default maximum request body size in bytes (10MB).
	DefaultAPIMaxRequestSize int64 = 10 * 1024 * 1024

	// DefaultAPICompressionLevel is the default gzip compression level.
	DefaultAPICompressionLevel = 6

	// DefaultAPICORSMaxAge is the default CORS max age in seconds.
	DefaultAPICORSMaxAge = 3600

	// DefaultAPIRateLimitMaxRequests is the default rate limit max requests.
	DefaultAPIRateLimitMaxRequests = 100

	// DefaultAPIRateLimitWindow is the default rate limit window.
	DefaultAPIRateLimitWindow = "1m"

	// DefaultAPIMaxConcurrentRequests is the default max concurrent in-flight requests (chi Throttle).
	DefaultAPIMaxConcurrentRequests = 1000

	// DefaultAPIFilterCostLimit is the CEL cost limit for API filter expressions.
	// Lower than the CLI default (1,000,000) to prevent DoS via user-supplied expressions.
	DefaultAPIFilterCostLimit uint64 = 10000

	// DefaultAPIEvalCostLimit is the CEL cost limit for the eval endpoint.
	// Higher than the filter limit because eval is the primary use-case, but
	// still bounded to protect the server from expensive expressions.
	DefaultAPIEvalCostLimit uint64 = 100000

	// DefaultAPIBodyReadTimeout is the default timeout for reading request bodies.
	DefaultAPIBodyReadTimeout = "15s"

	// DefaultAPIOperationMaxBodyBytes is the default per-operation max body size (1 MiB).
	// This is the Huma-level limit; the chi middleware limit (MaxRequestSize) is the outer bound.
	DefaultAPIOperationMaxBodyBytes int64 = 1 << 20

	// DefaultAPIAdminMaxBodyBytes is the max body size for admin endpoints (1 KiB).
	// Admin POST endpoints have empty or tiny bodies.
	DefaultAPIAdminMaxBodyBytes int64 = 1024

	// DefaultAPIEvalTimeout is the maximum wall-clock time allowed for a single
	// CEL or Go-template evaluation request. Prevents CPU exhaustion from
	// expensive user-supplied expressions.
	DefaultAPIEvalTimeout = 30 * time.Second

	// DefaultAPIIdentityCacheSize is the default LRU cache size for delegated tokens.
	DefaultAPIIdentityCacheSize = 1024
)

// Circuit breaker defaults
const (
	// DefaultCircuitBreakerMaxFailures is the number of consecutive failures before opening the circuit.
	DefaultCircuitBreakerMaxFailures = 5

	// DefaultCircuitBreakerOpenTimeout is how long to wait before transitioning from Open to HalfOpen.
	DefaultCircuitBreakerOpenTimeout = 30 * time.Second

	// DefaultCircuitBreakerHalfOpenRequests is the number of successful requests in HalfOpen before closing.
	DefaultCircuitBreakerHalfOpenRequests = 1
)

// BuildCacheDirFor returns the build cache directory for the given binary name.
// An empty binaryName defaults to CliBinaryName.
func BuildCacheDirFor(binaryName string) string {
	return filepath.Join(CacheDirFor(binaryName), paths.BuildCacheDirName)
}

// DefaultBuildCacheDir returns the default directory for build cache.
// Uses XDG Base Directory Specification:
//   - Linux: ~/.cache/scafctl/build-cache/
//   - macOS: ~/.cache/scafctl/build-cache/
//   - Windows: %LOCALAPPDATA%\cache\scafctl\build-cache\
func DefaultBuildCacheDir() string {
	return BuildCacheDirFor(CliBinaryName)
}

// PluginCacheDirFor returns the plugin cache directory for the given binary name.
// An empty binaryName defaults to CliBinaryName.
func PluginCacheDirFor(binaryName string) string {
	return filepath.Join(CacheDirFor(binaryName), paths.PluginCacheDirName)
}

// DefaultPluginCacheDir returns the default directory for cached plugin binaries.
// Uses XDG Base Directory Specification:
//   - Linux: ~/.cache/scafctl/plugins/
//   - macOS: ~/.cache/scafctl/plugins/
//   - Windows: %LOCALAPPDATA%\cache\scafctl\plugins\
func DefaultPluginCacheDir() string {
	return PluginCacheDirFor(CliBinaryName)
}

// FingerprintCacheDirFor returns the action fingerprint cache directory for the given binary name.
// An empty binaryName defaults to CliBinaryName.
func FingerprintCacheDirFor(binaryName string) string {
	return filepath.Join(CacheDirFor(binaryName), paths.FingerprintCacheDirName)
}

// DefaultFingerprintCacheDir returns the default directory for cached action fingerprints.
// Uses XDG Base Directory Specification:
//   - Linux: ~/.cache/scafctl/fingerprints/
//   - macOS: ~/.cache/scafctl/fingerprints/
//   - Windows: %LOCALAPPDATA%\cache\scafctl\fingerprints\
func DefaultFingerprintCacheDir() string {
	return FingerprintCacheDirFor(CliBinaryName)
}

// Discovery configuration limits. Kept in sync with the maxItems struct tags
// on config.DiscoveryConfig.
const (
	// MaxDiscoveryFileNames is the maximum number of file name entries allowed
	// in each discovery configuration list (actionFiles and additionalFileNames).
	MaxDiscoveryFileNames = 20

	// MaxDiscoveryFileNameLength is the maximum length in bytes of a single
	// configured discovery file name.
	MaxDiscoveryFileNameLength = 255
)

// DiscoveryMode controls which file names auto-discovery searches for.
type DiscoveryMode int

const (
	// DiscoveryModeSolution searches solution and taskfile names (excludes action files).
	// It is the zero value so callers that set no mode search solution files only.
	DiscoveryModeSolution DiscoveryMode = iota
	// DiscoveryModeAction searches action files first, then falls back to solution files.
	DiscoveryModeAction
	// DiscoveryModeResolver searches solution and taskfile names first across all
	// folders, falling back to action files only when no solution file exists.
	DiscoveryModeResolver
)

// String returns a human-readable label for the discovery mode.
func (m DiscoveryMode) String() string {
	switch m {
	case DiscoveryModeSolution:
		return "solution"
	case DiscoveryModeAction:
		return "action"
	case DiscoveryModeResolver:
		return "resolver"
	default:
		return fmt.Sprintf("unknown(%d)", int(m))
	}
}

// SolutionFoldersFor returns the solution folder search paths for the given binary name.
func SolutionFoldersFor(binaryName string) []string {
	return []string{
		binaryName,
		fmt.Sprintf(".%s", binaryName),
		"",
	}
}

// SolutionFileNamesFor returns the solution file names for the given binary name.
// Action file names (actions.yaml/yml) are intentionally excluded; they are
// searched in [DiscoveryModeAction] and as a fallback in [DiscoveryModeResolver].
func SolutionFileNamesFor(binaryName string) []string {
	return []string{
		"solution.yaml",
		"solution.yml",
		fmt.Sprintf("%s.yaml", binaryName),
		fmt.Sprintf("%s.yml", binaryName),
		"solution.json",
		fmt.Sprintf("%s.json", binaryName),
		"taskfile.yaml",
		"taskfile.yml",
	}
}

// ValidateDiscoveryFileName checks that name is a safe bare file name suitable
// for auto-discovery: non-empty, no leading or trailing whitespace, valid UTF-8
// without control characters, within MaxDiscoveryFileNameLength bytes, not "."
// or "..", and free of path or volume separators ('/', '\\', ':').
func ValidateDiscoveryFileName(name string) error {
	if name == "" || strings.TrimSpace(name) == "" {
		return errors.New("must not be empty")
	}
	if len(name) > MaxDiscoveryFileNameLength {
		return fmt.Errorf("exceeds maximum length of %d characters", MaxDiscoveryFileNameLength)
	}
	if !utf8.ValidString(name) {
		return errors.New("contains invalid UTF-8")
	}
	if name != strings.TrimSpace(name) {
		return errors.New("must not have leading or trailing whitespace")
	}
	for _, r := range name {
		if r < 0x20 || r == 0x7f || unicode.IsControl(r) {
			return errors.New("must not contain control characters")
		}
	}
	if name == "." || name == ".." {
		return fmt.Errorf("must be a bare file name, not %q", name)
	}
	if strings.ContainsAny(name, `/\:`) || filepath.Base(name) != name {
		return fmt.Errorf("must be a bare file name without path separators (got %q)", name)
	}
	return nil
}

// AppendAdditionalFileNames returns base followed by any valid bare file names
// from additional that do not already appear in base or earlier in additional.
// Invalid entries (empty, whitespace-padded, ".", "..", or containing path
// separators) are skipped so programmatic callers cannot escape the discovery
// root. Neither input slice is mutated.
func AppendAdditionalFileNames(base, additional []string) []string {
	if len(additional) == 0 {
		return slices.Clone(base)
	}
	seen := make(map[string]struct{}, len(base)+len(additional))
	out := make([]string, 0, len(base)+len(additional))
	for _, name := range base {
		if _, dup := seen[name]; dup {
			continue
		}
		seen[name] = struct{}{}
		out = append(out, name)
	}
	for _, name := range additional {
		if ValidateDiscoveryFileName(name) != nil {
			continue
		}
		if _, dup := seen[name]; dup {
			continue
		}
		seen[name] = struct{}{}
		out = append(out, name)
	}
	return out
}

// sanitizeDiscoveryFileNames filters names down to valid, deduplicated bare
// file names while preserving order.
func sanitizeDiscoveryFileNames(names []string) []string {
	if len(names) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(names))
	out := make([]string, 0, len(names))
	for _, name := range names {
		if ValidateDiscoveryFileName(name) != nil {
			continue
		}
		if _, dup := seen[name]; dup {
			continue
		}
		seen[name] = struct{}{}
		out = append(out, name)
	}
	return out
}

// ActionOnlyFileNames returns valid entries from customActionFiles when
// non-empty (cloned so callers cannot mutate the input slice), otherwise the
// default action file names (actions.yaml, actions.yml) without solution file
// fallbacks.
func ActionOnlyFileNames(customActionFiles []string) []string {
	if valid := sanitizeDiscoveryFileNames(customActionFiles); len(valid) > 0 {
		return valid
	}
	return []string{
		"actions.yaml",
		"actions.yml",
	}
}

// ActionFileNamesFor returns the action-preferred file names for the given binary name.
// Action files come first, then solution files as fallback.
func ActionFileNamesFor(binaryName string) []string {
	return []string{
		"actions.yaml",
		"actions.yml",
		"solution.yaml",
		"solution.yml",
		fmt.Sprintf("%s.yaml", binaryName),
		fmt.Sprintf("%s.yml", binaryName),
		"solution.json",
		fmt.Sprintf("%s.json", binaryName),
	}
}

// FileNamesForMode returns the appropriate file name list based on mode and binary name.
// When customActionFiles contains valid bare file names and mode is
// DiscoveryModeAction or DiscoveryModeResolver, those file names replace the
// default action file names.
func FileNamesForMode(mode DiscoveryMode, binaryName string, customActionFiles []string) []string {
	switch mode {
	case DiscoveryModeSolution:
		return SolutionFileNamesFor(binaryName)
	case DiscoveryModeAction:
		if valid := sanitizeDiscoveryFileNames(customActionFiles); len(valid) > 0 {
			// Concat avoids mutating the caller's backing array.
			return slices.Concat(valid, SolutionFileNamesFor(binaryName))
		}
		return ActionFileNamesFor(binaryName)
	case DiscoveryModeResolver:
		return slices.Concat(SolutionFileNamesFor(binaryName), ActionOnlyFileNames(customActionFiles))
	default:
		return SolutionFileNamesFor(binaryName)
	}
}

// IsActionFile returns true when the given filename is an action file
// (actions.yaml or actions.yml).
func IsActionFile(name string) bool {
	return name == "actions.yaml" || name == "actions.yml"
}

// IsTaskFile returns true when the given filename is a task file
// (taskfile.yaml or taskfile.yml).
func IsTaskFile(name string) bool {
	return name == "taskfile.yaml" || name == "taskfile.yml"
}

// HTTPCacheKeyPrefixFor returns the HTTP cache key prefix for the given binary name.
func HTTPCacheKeyPrefixFor(binaryName string) string {
	return binaryName + ":"
}

var VersionInformation = VersionInfo{
	Commit:       "unknown",
	BuildVersion: DefaultBuildVersion,
	BuildTime:    "unknown",
}

// EntryPointSettings holds configuration options for determining the entry point source.
// It specifies whether the entry point is provided via an API or CLI.
type EntryPointSettings struct {
	FromAPI bool `json:"fromAPI" yaml:"fromAPI" doc:"Whether the entry point is provided via API"`
	FromCli bool `json:"fromCli" yaml:"fromCli" doc:"Whether the entry point is provided via CLI"`
}

// VersionInfo holds metadata about the build, including the commit hash,
// build version, and build timestamp.
type VersionInfo struct {
	Commit       string `json:"commit" yaml:"commit" doc:"Git commit hash" maxLength:"64" example:"abc1234"`
	BuildVersion string `json:"buildVersion" yaml:"buildVersion" doc:"Build version string" maxLength:"64" example:"v1.2.3"`
	BuildTime    string `json:"buildTime" yaml:"buildTime" doc:"Build timestamp" maxLength:"64" example:"2025-01-01T00:00:00Z"`
}

// Run holds configuration settings for a single execution of the application.
// It includes options for logging, entry point configuration, output formatting,
// and error handling behavior.
type Run struct {
	MinLogLevel        string             `json:"minLogLevel" yaml:"minLogLevel" doc:"Minimum log level" maxLength:"16" example:"info"`
	EntryPointSettings EntryPointSettings `json:"entryPointSettings" yaml:"entryPointSettings" doc:"Entry point configuration"`
	IsQuiet            bool               `json:"isQuiet" yaml:"isQuiet" doc:"Whether to suppress non-essential output"`
	NoColor            bool               `json:"noColor" yaml:"noColor" doc:"Whether to disable colored output"`
	NoInput            bool               `json:"noInput" yaml:"noInput" doc:"Whether to disable interactive prompts and forms"`
	Verbose            bool               `json:"verbose" yaml:"verbose" doc:"Whether to enable verbose output"`
	ExitOnError        bool               `json:"exitOnError" yaml:"exitOnError" doc:"Whether to exit on error"`
	BinaryName         string             `json:"binaryName" yaml:"binaryName" doc:"Runtime binary name for the CLI" maxLength:"64" example:"scafctl"`

	// EmbedderVersion is the version string of the embedding CLI/frontend, when
	// scafctl is used as a library. Empty when scafctl runs directly. It is used
	// to record invoking-CLI provenance (distinct from the engine version) in
	// state metadata.
	EmbedderVersion string `json:"embedderVersion,omitempty" yaml:"embedderVersion,omitempty" doc:"Version of the embedding CLI/frontend" maxLength:"64" example:"1.2.3"`

	// DetailedExitCode sets the default for the --detailed-exit-code flag on
	// run solution/run action. When true, a partial-success run (some
	// continueOnError actions failed, none failed hard) returns
	// exitcode.PartialSuccess (12) instead of 0. Defaults to false, so partial
	// success exits 0 (non-breaking). Set via the --detailed-exit-code flag or
	// an embedder via RootOptions.DetailedExitCode; the per-invocation flag
	// overrides this default.
	DetailedExitCode bool `json:"detailedExitCode" yaml:"detailedExitCode" doc:"Return a distinct exit code on partial success"`

	// ActionDiscoveryFileNames overrides the action file names used by
	// auto-discovery in DiscoveryModeAction ("run action", "run resolver --action",
	// "validate resolver --action", "get schema --action") and as the fallback in
	// DiscoveryModeResolver ("validate", "test", "render", "plugins install",
	// "get schema", "get solution .", "lock update", "refactor rename", "doctor",
	// "run resolver", "validate resolver"). When empty, defaults ("actions.yaml",
	// "actions.yml") are used.
	ActionDiscoveryFileNames []string `json:"-" yaml:"-"`

	// ActionDiscoveryFromConfig indicates that ActionDiscoveryFileNames was
	// populated from configuration rather than an embedder RootOptions override,
	// allowing long-lived servers to refresh from reloaded config in context.
	ActionDiscoveryFromConfig bool `json:"-" yaml:"-"`

	// SolutionDiscoveryFileNames specifies additional solution file names
	// appended (without duplicates) after the built-in solution file names
	// during auto-discovery. Unlike ActionDiscoveryFileNames, which replaces
	// default action file names, SolutionDiscoveryFileNames extends the
	// built-in list so standard names such as "solution.yaml" continue to work.
	SolutionDiscoveryFileNames []string `json:"-" yaml:"-"`

	// SolutionDiscoveryFromConfig indicates that SolutionDiscoveryFileNames was
	// populated from configuration rather than an embedder RootOptions override,
	// allowing long-lived servers to refresh from reloaded config in context.
	SolutionDiscoveryFromConfig bool `json:"-" yaml:"-"`

	// CommandPrefix holds the parent subcommand path segments when Root() is
	// mounted beneath an embedding CLI's parent Cobra command (for example
	// []string{"workflow"} when invoked as "acme workflow ..."). Empty when
	// Root() is the top-level CLI command.
	CommandPrefix []string `json:"-" yaml:"-"`
}

// NewCliParams initializes and returns a pointer to a Run struct with default CLI parameters.
// It sets logging level to "none" (no structured logs by default), configures entry point
// settings for CLI usage, and sets default flags for quiet mode, color output, and error handling.
func NewCliParams() *Run {
	return &Run{
		MinLogLevel: "none",
		EntryPointSettings: EntryPointSettings{
			FromAPI: false,
			FromCli: true,
		},
		IsQuiet:     false,
		NoColor:     false,
		ExitOnError: true,
		BinaryName:  CliBinaryName,
	}
}
