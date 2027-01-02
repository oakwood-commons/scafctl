// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package plugin

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/hashicorp/go-hclog"
	"github.com/hashicorp/go-plugin"
	"github.com/oakwood-commons/scafctl/pkg/auth"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/redact"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"google.golang.org/grpc"
)

// pluginConfig holds the parameters needed to create a plugin client.
type pluginConfig struct {
	handshake          *HandshakeConfigData
	pluginName         string
	grpcPlugin         plugin.Plugin
	cmdFn              func(string) *exec.Cmd // builds the exec.Cmd for the plugin binary
	skipHostEnv        bool                   // prevent go-plugin from re-appending os.Environ() when sanitized
	logger             hclog.Logger           // if nil, a null logger is used
	startTimeout       time.Duration          // if >0, bounds plugin startup/handshake
	grpcMaxMessageSize int                    // if >0, overrides default gRPC max message size

	// socketDir, when non-nil, asks connectPlugin to create a host-owned
	// directory for the plugin's unix socket and to store its path here (empty
	// when no directory is used). The caller removes it once the plugin is
	// gone; see newSocketDir.
	socketDir *string
}

const (
	// socketDirPrefix names the directory the host creates for a plugin's unix
	// socket. It matches the prefix go-plugin uses for directories it creates
	// itself.
	socketDirPrefix = "plugin-dir"

	// maxSocketPathLen is the longest unix socket path the host will allow.
	// sun_path holds 104 bytes on macOS and the BSDs (108 on Linux), including
	// the terminating NUL; one conservative limit is applied everywhere so the
	// behavior does not depend on the platform.
	maxSocketPathLen = 103

	// socketFileNameLen is the longest name go-plugin gives a socket inside
	// its directory: "plugin" followed by a 32-bit decimal number.
	socketFileNameLen = len("plugin") + 10
)

// newSocketDir creates a private directory for a plugin's unix socket. A
// plugin that is killed, or that crashes, cannot remove its own socket, so
// letting it create the socket in the shared temp directory leaves the file
// behind for good. A directory the host created is one the host can delete
// once the plugin is gone, whatever state the plugin died in.
//
// It returns "" when the host should not or cannot own a directory, in which
// case the plugin creates its socket as it always did:
//   - on Windows, where go-plugin talks over TCP;
//   - when PLUGIN_UNIX_SOCKET_DIR is already set to a value in the environment
//     the host runs in and that environment reaches the plugin
//     (inheritsHostEnv). That operator has chosen where plugin sockets go, and
//     go-plugin appends the host's environment after the variables set here, so
//     their value would win and a directory made here would sit unused. An
//     empty value is no choice: the plugin's server ignores it too, so it
//     counts as unset (connectPlugin keeps it from overriding the directory
//     made here). A sanitized environment does not pass the variable on, so it
//     is not a reason to skip there;
//   - when a socket path inside the directory would exceed the platform limit,
//     which would stop the plugin from starting at all.
func newSocketDir(inheritsHostEnv bool) string {
	if runtime.GOOS == "windows" {
		return ""
	}
	if inheritsHostEnv && os.Getenv(plugin.EnvUnixSocketDir) != "" {
		return ""
	}
	dir, err := os.MkdirTemp("", socketDirPrefix)
	if err != nil {
		return ""
	}
	if len(dir)+1+socketFileNameLen > maxSocketPathLen {
		_ = os.RemoveAll(dir)
		return ""
	}
	return dir
}

// envWithout returns a copy of env without any entry for the variable name.
func envWithout(env []string, name string) []string {
	prefix := name + "="
	out := make([]string, 0, len(env))
	for _, kv := range env {
		if !strings.HasPrefix(kv, prefix) {
			out = append(out, kv)
		}
	}
	return out
}

// removeSocketDir deletes a directory made by newSocketDir. An empty dir means
// none was used.
func removeSocketDir(dir string) {
	if dir != "" {
		_ = os.RemoveAll(dir)
	}
}

// resolveGRPCMaxMessageSize returns the effective gRPC max message size.
// A zero or negative value (unset) falls back to DefaultGRPCMaxMessageSize.
// A positive value below MinGRPCMaxMessageSize is clamped to MinGRPCMaxMessageSize,
// matching the minimum:"1048576" validation tag on the config struct and
// ensuring a misconfigured value is never more permissive than the minimum.
func resolveGRPCMaxMessageSize(size int) int {
	if size <= 0 {
		return settings.DefaultGRPCMaxMessageSize
	}
	if size < settings.MinGRPCMaxMessageSize {
		return settings.MinGRPCMaxMessageSize
	}
	return size
}

// connectPlugin creates a go-plugin client, connects, and dispenses the named plugin.
// It returns the raw dispensed interface and the underlying plugin client.
// The caller is responsible for type-asserting the raw interface and calling
// client.Kill() on failure after this function returns.
func connectPlugin(pluginPath string, cfg pluginConfig) (any, *plugin.Client, error) {
	cmdFn := cfg.cmdFn
	if cmdFn == nil {
		cmdFn = pluginCmd
	}

	maxMsgSize := resolveGRPCMaxMessageSize(cfg.grpcMaxMessageSize)

	skipHostEnv := cfg.skipHostEnv
	cmd := cmdFn(pluginPath)
	if cfg.socketDir != nil {
		*cfg.socketDir = newSocketDir(!cfg.skipHostEnv)
		if *cfg.socketDir != "" {
			// go-plugin appends the host environment after cmd.Env, and the
			// last value of a repeated variable wins. newSocketDir makes no
			// directory when the host sets a value for this variable, but one
			// the host carries empty would still override the directory set
			// below and put the socket back in the shared temp directory. So
			// pass the host environment on here, without the variable, and set
			// it last: the value set below is then the only one the plugin
			// sees. When the environment is sanitized the plugin sees only the
			// allowlisted variables and this.
			if !skipHostEnv {
				cmd.Env = append(cmd.Env, envWithout(os.Environ(), plugin.EnvUnixSocketDir)...)
				skipHostEnv = true
			}
			cmd.Env = append(cmd.Env, plugin.EnvUnixSocketDir+"="+*cfg.socketDir)
		}
	}

	//nolint:noctx // Context not available at plugin initialization time
	clientConfig := &plugin.ClientConfig{
		HandshakeConfig: plugin.HandshakeConfig{
			ProtocolVersion:  cfg.handshake.ProtocolVersion,
			MagicCookieKey:   cfg.handshake.MagicCookieKey,
			MagicCookieValue: cfg.handshake.MagicCookieValue,
		},
		Plugins: map[string]plugin.Plugin{
			cfg.pluginName: cfg.grpcPlugin,
		},
		Cmd:              cmd,
		SkipHostEnv:      skipHostEnv,
		AllowedProtocols: []plugin.Protocol{plugin.ProtocolGRPC},
		// Always set an explicit logger so HC_LOG env vars cannot force debug
		// output during normal command invocations. When debug mode is active
		// the caller provides a real logger via pluginConfig.logger.
		Logger: pluginLogger(cfg.logger),
		// Override the default 4MB gRPC max message size to handle
		// legitimately large provider inputs and outputs.
		GRPCDialOptions: []grpc.DialOption{
			grpc.WithDefaultCallOptions(
				grpc.MaxCallRecvMsgSize(maxMsgSize),
				grpc.MaxCallSendMsgSize(maxMsgSize),
			),
		},
	}
	if cfg.startTimeout > 0 {
		clientConfig.StartTimeout = cfg.startTimeout
	}
	client := plugin.NewClient(clientConfig)

	rpcClient, err := client.Client()
	if err != nil {
		client.Kill()
		return nil, nil, connectError(pluginPath, cfg, err)
	}

	raw, err := rpcClient.Dispense(cfg.pluginName)
	if err != nil {
		client.Kill()
		return nil, nil, fmt.Errorf("failed to dispense plugin: %w", err)
	}

	return raw, client, nil
}

// pluginLogger returns cfg.logger when non-nil, otherwise a null logger.
// This prevents hclog from auto-detecting HC_LOG or HASHICORP_LOG env vars
// and emitting debug output during normal (non-debug) invocations.
func pluginLogger(l hclog.Logger) hclog.Logger {
	if l != nil {
		return l
	}
	return hclog.NewNullLogger()
}

// safeEnvKeys is the set of environment variables that are safe to pass to
// plugin processes. This prevents leaking sensitive credentials (AWS_*,
// KUBECONFIG, SSH_AUTH_SOCK, etc.) to potentially untrusted plugin binaries.
var safeEnvKeys = map[string]bool{
	"PATH":    true,
	"HOME":    true,
	"TMPDIR":  true,
	"LANG":    true,
	"TZ":      true,
	"USER":    true,
	"LOGNAME": true,

	// Required for go-plugin gRPC communication
	"PLUGIN_MIN_PORT": true,
	"PLUGIN_MAX_PORT": true,
}

// pluginCmd creates an exec.Cmd for a plugin binary with a sanitized
// environment. Only safe environment variables are propagated to prevent
// leaking secrets to external plugin processes.
func pluginCmd(pluginPath string) *exec.Cmd {
	//nolint:gosec // pluginPath is validated via digest verification before reaching here
	cmd := exec.Command(pluginPath) //nolint:noctx // Context not available at plugin initialization time
	return cmd
}

// pluginCmdSanitized creates an exec.Cmd with a minimal sanitized
// environment. Used in API server context to prevent leaking secrets.
func pluginCmdSanitized(pluginPath string) *exec.Cmd {
	//nolint:gosec // pluginPath is validated via digest verification before reaching here
	cmd := exec.Command(pluginPath) //nolint:noctx // Context not available at plugin initialization time
	cmd.Env = safePluginEnv()
	return cmd
}

// safePluginEnv builds a minimal environment from the current process
// environment, keeping only keys in safeEnvKeys.
func safePluginEnv() []string {
	env := make([]string, 0, len(safeEnvKeys))
	for _, kv := range os.Environ() {
		key, _, ok := strings.Cut(kv, "=")
		if !ok {
			continue
		}
		if safeEnvKeys[key] {
			env = append(env, kv)
		}
	}
	return env
}

// discoverExecutables scans the given directories for executable files and
// calls newClientFn for each one. An executable that cannot be loaded as a
// plugin is skipped with a warning that names it and says why, so one bad
// binary never fails discovery and never hides which plugin was dropped.
func discoverExecutables[T any](ctx context.Context, pluginDirs []string, newClientFn func(path string) (T, error)) ([]T, error) {
	var clients []T
	seen := make(map[string]bool)

	for _, dir := range pluginDirs {
		info, err := os.Stat(dir)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return nil, fmt.Errorf("failed to stat plugin directory %s: %w", dir, err)
		}
		if !info.IsDir() {
			continue
		}

		entries, err := os.ReadDir(dir)
		if err != nil {
			return nil, fmt.Errorf("failed to read plugin directory %s: %w", dir, err)
		}

		for _, entry := range entries {
			if entry.IsDir() {
				continue
			}

			path := filepath.Join(dir, entry.Name())
			fi, err := entry.Info()
			if err != nil {
				continue
			}
			// On Windows permission bits are not meaningful; accept any
			// regular file. On Unix require at least one execute bit.
			if runtime.GOOS != "windows" && fi.Mode()&0o111 == 0 {
				continue
			}
			if seen[path] {
				continue
			}
			seen[path] = true

			client, err := newClientFn(path)
			if err != nil {
				warnSkippedPlugin(ctx, path, err)
				continue
			}
			clients = append(clients, client)
		}
	}

	return clients, nil
}

// pluginNameFromPath extracts a short name from a plugin binary path.
func pluginNameFromPath(pluginPath string) string {
	name := filepath.Base(pluginPath)
	return strings.TrimSuffix(name, filepath.Ext(name))
}

// Client wraps a plugin client and manages its lifecycle
type Client struct {
	pluginClient *plugin.Client
	plugin       ProviderPlugin
	path         string
	name         string
	trackerSlot  *brokerTrackerSlot
	hostServices *hostServiceGroup

	// socketDir is the host-owned directory holding the plugin's unix socket,
	// removed by Kill. Empty when the plugin creates its socket itself.
	socketDir string

	// descriptorCache caches GetProviderDescriptor results to avoid redundant
	// RPCs for the same provider within a single client lifecycle.
	mu              sync.RWMutex
	descriptorCache map[string]*provider.Descriptor
}

// ClientOption configures plugin client creation.
type ClientOption func(*clientOptions)

type clientOptions struct {
	hostDeps           *HostServiceDeps
	secretScope        string        // WithSecretScope handler name; applied by applySecretScope at build time
	secretScopeSet     bool          // WithSecretScope was called (an empty name means fail-closed, not "unset")
	sanitizeEnv        bool          // strip sensitive env vars from plugin process
	debugLog           bool          // emit plugin startup/lifecycle debug traces
	startTimeout       time.Duration // bounds plugin startup/handshake
	grpcMaxMessageSize int           // overrides default gRPC max message size
}

// WithHostDeps provides host-side dependencies (secrets, auth) that are
// exposed to the plugin via the HostService gRPC callback server.
func WithHostDeps(deps *HostServiceDeps) ClientOption {
	return func(o *clientOptions) {
		o.hostDeps = deps
	}
}

// WithSecretScope restricts the host secret store provided via WithHostDeps
// to the named auth handler's own secret namespace: names starting with
// "scafctl.auth.<handlerName>." — the namespace auth-handler SDKs use for
// their persisted secrets (refresh tokens, metadata, cached tokens). The
// scope is applied when the client is built, so the option is independent
// of WithHostDeps ordering, and the deps value is copied, not modified.
// Every auth-handler plugin client must be given its own scope: without it,
// an empty AllowedSecretPrefix grants access to every secret in the store,
// including other handlers' credentials. A client that never receives host
// deps is a no-op. A handlerName that is not a single dot-free segment
// (lowercase alphanumeric plus hyphens, matching the plugin name charset)
// -- including an empty one -- fails closed: the resulting prefix matches
// no valid secret name, so every secret RPC is denied. This keeps the
// namespace prefix unambiguous even if an upstream name source (such as a
// config-pinned handler key) is not validated: a dotted name would
// otherwise nest one handler's namespace inside another's under plain
// prefix matching. The scope applies to the whole plugin client, so a
// binary exposing several auth handlers would see all of them under the
// resolved name's namespace -- register only the scoped handler from such
// a client (see RegisterFetchedAuthHandlerPluginsNamed).
func WithSecretScope(handlerName string) ClientOption {
	return func(o *clientOptions) {
		o.secretScope = handlerName
		o.secretScopeSet = true
	}
}

// applySecretScope applies WithSecretScope after all client options have
// run, making it independent of option order. It copies the deps so the
// value passed to WithHostDeps is never modified.
func (o *clientOptions) applySecretScope() {
	if !o.secretScopeSet || o.hostDeps == nil {
		return
	}
	scoped := *o.hostDeps
	if !validSecretScopeName(o.secretScope) {
		// Fail closed: a space is rejected by validSecretName, so no valid
		// secret name can match this prefix and every secret RPC is denied.
		// This covers an empty name and any name that is not a single
		// dot-free segment: a dotted handler name would nest one handler's
		// namespace inside another's ("foo" reaching "foo.bar.*") under raw
		// prefix matching, and upstream name sources (e.g. config-pinned
		// handler keys) are not all validated.
		scoped.AllowedSecretPrefix = " "
	} else {
		scoped.AllowedSecretPrefix = "scafctl.auth." + o.secretScope + "."
	}
	o.hostDeps = &scoped
}

// isolatePromptBroker gives this client its own AuthPromptBroker and callback
// lineage tracker. Deps are commonly shared across every auth client (and
// WithSecretScope only shallow-copies them), so a shared broker would let
// plugin B answer a prompt window opened for plugin A's login or confuse
// reentrant callback lineage across plugins.
func (o *clientOptions) isolatePromptBroker() {
	if o.hostDeps == nil {
		return
	}
	isolated := *o.hostDeps
	if o.hostDeps.PromptBroker != nil {
		isolated.PromptBroker = &AuthPromptBroker{}
	}
	isolated.callbackLineage = newAuthCallbackLineage()
	o.hostDeps = &isolated
}

// validSecretScopeName reports whether handlerName is safe to embed in a
// namespace prefix: a single lowercase alphanumeric segment, hyphens allowed
// (matching the plugin name charset), no dots.
func validSecretScopeName(handlerName string) bool {
	return secretScopeNamePattern.MatchString(handlerName)
}

var secretScopeNamePattern = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]*[a-z0-9])?$`)

// resolveClientOptions applies opts in order, then finalizes the secret scope.
func resolveClientOptions(opts []ClientOption) clientOptions {
	var o clientOptions
	for _, opt := range opts {
		opt(&o)
	}
	o.applySecretScope()
	o.isolatePromptBroker()
	return o
}

// ResolvedHostDeps returns the HostServiceDeps a plugin client built with opts
// would serve, after WithSecretScope finalization. It lets callers verify
// their option composition without starting a plugin.
func ResolvedHostDeps(opts ...ClientOption) *HostServiceDeps {
	return resolveClientOptions(opts).hostDeps
}

// DebugLoggingEnabled reports whether a plugin client built with opts enables
// hclog debug output via WithDebugLogging. It lets callers verify option
// composition without starting a plugin subprocess.
func DebugLoggingEnabled(opts ...ClientOption) bool {
	return resolveClientOptions(opts).debugLog
}

// WithSanitizedEnv restricts the environment variables passed to the plugin
// process. Only safe variables (PATH, HOME, TMPDIR, etc.) are inherited.
// Use this in API server contexts to prevent leaking secrets to plugins.
func WithSanitizedEnv() ClientOption {
	return func(o *clientOptions) {
		o.sanitizeEnv = true
	}
}

// WithDebugLogging enables plugin lifecycle debug traces (plugin started,
// RPC address, protocol negotiation) in the hclog output. Pass this option
// when --debug or --log-level debug is active so plugin internals are
// visible. Without it a null logger is used and no plugin noise appears.
func WithDebugLogging() ClientOption {
	return func(o *clientOptions) {
		o.debugLog = true
	}
}

// WithStartTimeout bounds the plugin startup/handshake phase.
// If the plugin binary does not complete the gRPC handshake within
// this duration, the connection attempt fails and the process is killed.
func WithStartTimeout(d time.Duration) ClientOption {
	return func(o *clientOptions) {
		o.startTimeout = d
	}
}

// WithGRPCMaxMessageSize sets the maximum gRPC message size in bytes for
// plugin communication. This applies to both send and receive directions.
// If not set, defaults to settings.DefaultGRPCMaxMessageSize (64 MB).
func WithGRPCMaxMessageSize(size int) ClientOption {
	return func(o *clientOptions) {
		o.grpcMaxMessageSize = size
	}
}

// buildPluginClient is a shared helper that processes options, builds the command
// function, constructs an hclog logger if needed, and returns the result.
//
// It also returns the directory the host created for the plugin's socket, which
// the caller must remove after killing the plugin (empty when none was made).
// On any error the directory has already been removed.
func buildPluginClient[T any](
	pluginPath string,
	opts []ClientOption,
	connectFn func(string, pluginConfig) (any, *plugin.Client, error),
	makeCfg func(clientOptions, hclog.Logger, func(string) *exec.Cmd) pluginConfig,
	assertPlugin func(any) (T, error),
) (T, *plugin.Client, string, error) {
	var zero T
	if connectFn == nil {
		connectFn = connectPlugin
	}

	o := resolveClientOptions(opts)

	cmdFn := pluginCmd
	if o.sanitizeEnv {
		cmdFn = pluginCmdSanitized
	}

	var hcLogger hclog.Logger
	if o.debugLog {
		hcLogger = hclog.New(&hclog.LoggerOptions{
			Name:  "plugin",
			Level: hclog.Debug,
		})
	}

	cfg := makeCfg(o, hcLogger, cmdFn)
	var socketDir string
	cfg.socketDir = &socketDir
	raw, client, err := connectFn(pluginPath, cfg)
	if err != nil {
		removeSocketDir(socketDir)
		return zero, nil, "", err
	}

	typed, err := assertPlugin(raw)
	if err != nil {
		client.Kill()
		removeSocketDir(socketDir)
		return zero, nil, "", err
	}

	return typed, client, socketDir, nil
}

// newClientWithConnector creates a provider plugin client using the given connector.
// Tests use this to cover success and failure paths without spawning real binaries.
//
//nolint:dupl // ProviderPlugin and AuthHandlerPlugin connectors share structure but serve distinct types
func newClientWithConnector(
	pluginPath string,
	connectFn func(string, pluginConfig) (any, *plugin.Client, error),
	opts ...ClientOption,
) (*Client, error) {
	slot := newBrokerTrackerSlot()
	hostServices := &hostServiceGroup{}
	providerPlugin, client, socketDir, err := buildPluginClient(
		pluginPath,
		opts,
		connectFn,
		func(o clientOptions, logger hclog.Logger, cmdFn func(string) *exec.Cmd) pluginConfig {
			deps := providerPluginHostDeps(o.hostDeps)
			if deps != nil {
				deps.trackerSlot = slot
			}
			return pluginConfig{
				handshake:          HandshakeConfig,
				pluginName:         PluginName,
				grpcPlugin:         &GRPCPlugin{HostDeps: deps, peer: newPluginPeer(pluginPath), hostServices: hostServices},
				cmdFn:              cmdFn,
				skipHostEnv:        o.sanitizeEnv,
				logger:             logger,
				startTimeout:       o.startTimeout,
				grpcMaxMessageSize: o.grpcMaxMessageSize,
			}
		},
		func(raw any) (ProviderPlugin, error) {
			p, ok := raw.(ProviderPlugin)
			if !ok {
				return nil, fmt.Errorf("plugin does not implement ProviderPlugin interface")
			}
			return p, nil
		},
	)
	if err != nil {
		hostServices.wait()
		return nil, err
	}

	return &Client{
		pluginClient: client,
		plugin:       providerPlugin,
		path:         pluginPath,
		name:         pluginNameFromPath(pluginPath),
		trackerSlot:  slot,
		hostServices: hostServices,
		socketDir:    socketDir,
	}, nil
}

// NewClient creates a new plugin client.
func NewClient(pluginPath string, opts ...ClientOption) (*Client, error) {
	return newClientWithConnector(pluginPath, connectPlugin, opts...)
}

// GetProviders returns all provider names exposed by this plugin
func (c *Client) GetProviders(ctx context.Context) ([]string, error) {
	return c.plugin.GetProviders(ctx)
}

// GetProviderDescriptor returns metadata for a specific provider.
// The result is cached for the lifetime of the client.
//
// Note: concurrent callers for the same uncached provider may both issue an
// RPC (classic check-then-act). This is benign because descriptors are
// immutable — the second writer simply overwrites with an identical value.
func (c *Client) GetProviderDescriptor(ctx context.Context, providerName string) (*provider.Descriptor, error) {
	c.mu.RLock()
	if desc, ok := c.descriptorCache[providerName]; ok {
		c.mu.RUnlock()
		return desc, nil
	}
	c.mu.RUnlock()

	desc, err := c.plugin.GetProviderDescriptor(ctx, providerName)
	if err != nil {
		return nil, err
	}

	c.mu.Lock()
	if c.descriptorCache == nil {
		c.descriptorCache = make(map[string]*provider.Descriptor)
	}
	c.descriptorCache[providerName] = desc
	c.mu.Unlock()

	return desc, nil
}

func (c *Client) acquireTracker(ctx context.Context) (context.Context, func(), error) {
	if c == nil || c.trackerSlot == nil {
		return ctx, func() {}, nil
	}
	tracker := redact.FromContext(ctx)
	if tracker == nil {
		tracker = redact.NewTracker()
		ctx = redact.WithTracker(ctx, tracker)
	}
	release, err := c.trackerSlot.acquire(ctx, tracker)
	if err != nil {
		return ctx, nil, err
	}
	return ctx, release, nil
}

// ExecuteProvider executes a provider with the given input
func (c *Client) ExecuteProvider(ctx context.Context, providerName string, input map[string]any) (*provider.Output, error) {
	execCtx, release, err := c.acquireTracker(ctx)
	if err != nil {
		return nil, err
	}
	defer release()
	return c.plugin.ExecuteProvider(execCtx, providerName, input)
}

// ConfigureProvider sends host-side configuration to a named provider.
//
// The reply carries the protocol version the plugin reports, which is checked
// here against the versions the host supports. A plugin the host refuses
// because of it is stopped by this call, so a caller that does not act on the
// error cannot leave the process running. The error is a *ProtocolVersionError.
func (c *Client) ConfigureProvider(ctx context.Context, providerName string, cfg ProviderConfig) error {
	err := c.plugin.ConfigureProvider(ctx, providerName, cfg)
	if isProtocolRejection(err) {
		c.Kill()
	}
	return err
}

// ExecuteProviderStream executes a provider with streaming output.
func (c *Client) ExecuteProviderStream(ctx context.Context, providerName string, input map[string]any, cb func(StreamChunk)) error {
	execCtx, release, err := c.acquireTracker(ctx)
	if err != nil {
		return err
	}
	defer release()
	return c.plugin.ExecuteProviderStream(execCtx, providerName, input, cb)
}

// DescribeWhatIf returns a human-readable description of what the provider would do
func (c *Client) DescribeWhatIf(ctx context.Context, providerName string, input map[string]any) (string, error) {
	execCtx, release, err := c.acquireTracker(ctx)
	if err != nil {
		return "", err
	}
	defer release()
	return c.plugin.DescribeWhatIf(execCtx, providerName, input)
}

// ExtractDependencies returns resolver dependency names from the provider's inputs.
func (c *Client) ExtractDependencies(ctx context.Context, providerName string, inputs map[string]any) ([]string, error) {
	return c.plugin.ExtractDependencies(ctx, providerName, inputs)
}

// Kill terminates the plugin process and removes the directory that held its
// socket. Removing the directory is what makes a plugin that died without
// closing its socket, by crashing or being killed, leave nothing behind. It is
// safe to call more than once.
func (c *Client) Kill() {
	if c == nil {
		return
	}
	c.hostServices.cancelAll()
	if c.pluginClient != nil {
		c.pluginClient.Kill()
	}
	c.hostServices.wait()
	removeSocketDir(c.socketDir)
}

// Name returns the plugin name
func (c *Client) Name() string {
	return c.name
}

// Path returns the plugin path
func (c *Client) Path() string {
	return c.path
}

// Discover discovers plugins from the given directories. It is DiscoverContext
// with a background context, which carries no writer, so the warning about a
// plugin that cannot be loaded reaches only the process-wide logger.
func Discover(pluginDirs []string, opts ...ClientOption) ([]*Client, error) {
	return DiscoverContext(context.Background(), pluginDirs, opts...)
}

// DiscoverContext discovers plugins from the given directories. An executable
// that cannot be loaded as a provider plugin, because it fails to start or is
// incompatible with this host, is skipped and reported as a warning through
// the writer or logger in ctx.
func DiscoverContext(ctx context.Context, pluginDirs []string, opts ...ClientOption) ([]*Client, error) {
	return discoverExecutables(ctx, pluginDirs, func(path string) (*Client, error) {
		return NewClient(path, opts...)
	})
}

// warnSkippedPlugin reports an executable that discovery could not load as a
// plugin, naming it and giving the reason. A version mismatch already names the
// plugin and says how to fix it, so it is reported as it is, without the
// wording of the call that found it.
func warnSkippedPlugin(ctx context.Context, path string, err error) {
	var perr *ProtocolVersionError
	var herr *HandshakeVersionError
	switch {
	case errors.As(err, &perr):
		warnUser(ctx, "plugin skipped: "+perr.Error(), "path", path, "error", perr)
	case errors.As(err, &herr):
		warnUser(ctx, "plugin skipped: "+herr.Error(), "path", path, "error", herr)
	default:
		warnUser(ctx, fmt.Sprintf("skipping plugin %s: %v", path, err), "path", path, "error", err)
	}
}

// ---- Auth Handler Client ----

// AuthHandlerClient wraps a plugin client for auth handler plugins.
type AuthHandlerClient struct {
	pluginClient    *plugin.Client
	plugin          AuthHandlerPlugin
	path            string
	name            string
	startupDuration time.Duration
	hostDeps        *HostServiceDeps
	hostServices    *hostServiceGroup

	wrappersMu  sync.Mutex
	multiLockMu sync.Mutex
	serverMode  bool
	wrappers    []*AuthHandlerWrapper

	// socketDir is the host-owned directory holding the plugin's unix socket,
	// removed by Kill. Empty when the plugin creates its socket itself.
	socketDir string
}

// newAuthHandlerClientWithConnector creates an auth handler plugin client
// using the given connector. Tests use this for deterministic branch coverage.
//
//nolint:dupl // AuthHandlerPlugin and ProviderPlugin connectors share structure but serve distinct types
func newAuthHandlerClientWithConnector(
	pluginPath string,
	connectFn func(string, pluginConfig) (any, *plugin.Client, error),
	opts ...ClientOption,
) (*AuthHandlerClient, error) {
	startupStart := time.Now()
	// Capture the host deps buildPluginClient actually serves: the login
	// wrapper must gate PromptAuthResponse on the SAME per-client
	// PromptBroker the HostService server sees. Resolving options a second
	// time would allocate a different isolated broker.
	var served *HostServiceDeps
	hostServices := &hostServiceGroup{}
	authPlugin, client, socketDir, err := buildPluginClient(
		pluginPath,
		opts,
		connectFn,
		func(o clientOptions, logger hclog.Logger, cmdFn func(string) *exec.Cmd) pluginConfig {
			served = o.hostDeps
			return pluginConfig{
				handshake:          AuthHandlerHandshakeConfig,
				pluginName:         AuthHandlerPluginName,
				grpcPlugin:         &AuthHandlerGRPCPlugin{HostDeps: o.hostDeps, peer: newPluginPeer(pluginPath), hostServices: hostServices},
				cmdFn:              cmdFn,
				skipHostEnv:        o.sanitizeEnv,
				logger:             logger,
				startTimeout:       o.startTimeout,
				grpcMaxMessageSize: o.grpcMaxMessageSize,
			}
		},
		func(raw any) (AuthHandlerPlugin, error) {
			p, ok := raw.(AuthHandlerPlugin)
			if !ok {
				return nil, fmt.Errorf("plugin does not implement AuthHandlerPlugin interface")
			}
			return p, nil
		},
	)
	if err != nil {
		hostServices.wait()
		return nil, err
	}

	return &AuthHandlerClient{
		pluginClient:    client,
		plugin:          authPlugin,
		path:            pluginPath,
		name:            pluginNameFromPath(pluginPath),
		startupDuration: time.Since(startupStart),
		hostDeps:        served,
		hostServices:    hostServices,
		socketDir:       socketDir,
	}, nil
}

// NewAuthHandlerClient creates a new auth handler plugin client.
func NewAuthHandlerClient(pluginPath string, opts ...ClientOption) (*AuthHandlerClient, error) {
	return newAuthHandlerClientWithConnector(pluginPath, connectPlugin, opts...)
}

// NewAuthHandlerClientFromPlugin wraps an in-process AuthHandlerPlugin
// implementation in an AuthHandlerClient without spawning a subprocess.
// Primarily used by embedders and tests exercising AuthHandlerWrapper directly.
func NewAuthHandlerClientFromPlugin(impl AuthHandlerPlugin) *AuthHandlerClient {
	return &AuthHandlerClient{
		plugin: impl,
	}
}

// GetAuthHandlers returns all auth handler names exposed by this plugin.
func (c *AuthHandlerClient) GetAuthHandlers(ctx context.Context) ([]AuthHandlerInfo, error) {
	return c.plugin.GetAuthHandlers(ctx)
}

// Login delegates to the plugin's Login.
func (c *AuthHandlerClient) Login(ctx context.Context, handlerName string, req LoginRequest, cb func(DeviceCodePrompt)) (*LoginResponse, error) {
	return c.plugin.Login(ctx, handlerName, req, cb)
}

// Logout delegates to the plugin's Logout.
func (c *AuthHandlerClient) Logout(ctx context.Context, handlerName string) error {
	return c.plugin.Logout(ctx, handlerName, LogoutRequest{})
}

// GetStatus delegates to the plugin's GetStatus.
func (c *AuthHandlerClient) GetStatus(ctx context.Context, handlerName string) (*auth.Status, error) {
	return c.plugin.GetStatus(ctx, handlerName, StatusRequest{})
}

// GetToken delegates to the plugin's GetToken.
func (c *AuthHandlerClient) GetToken(ctx context.Context, handlerName string, req TokenRequest) (*TokenResponse, error) {
	return c.plugin.GetToken(ctx, handlerName, req)
}

// ConfigureAuthHandler delegates to the plugin's ConfigureAuthHandler.
//
// The reply carries the protocol version the plugin reports, which is checked
// against the versions the host supports. A plugin the host refuses because of
// it is stopped by this call, so a caller that does not act on the error
// cannot leave the process running. The error is a *ProtocolVersionError.
func (c *AuthHandlerClient) ConfigureAuthHandler(ctx context.Context, handlerName string, cfg ProviderConfig) error {
	err := c.plugin.ConfigureAuthHandler(ctx, handlerName, cfg)
	if isProtocolRejection(err) {
		c.Kill()
	}
	return err
}

// StopAuthHandler delegates to the plugin's StopAuthHandler.
func (c *AuthHandlerClient) StopAuthHandler(ctx context.Context, handlerName string) error {
	return c.plugin.StopAuthHandler(ctx, handlerName)
}

// GetGroups delegates group membership resolution to the plugin when supported.
func (c *AuthHandlerClient) GetGroups(ctx context.Context, handlerName string) ([]string, error) {
	if c == nil || c.plugin == nil {
		return nil, fmt.Errorf("auth handler plugin client is not initialized")
	}
	gp, ok := c.plugin.(AuthGroupsProvider)
	if !ok {
		return nil, auth.NewGroupsNotSupportedError(handlerName)
	}
	return gp.GetGroups(ctx, handlerName)
}

// HostServiceID returns the broker service ID of the HostService callback server.
// Returns 0 if no HostService was registered.
func (c *AuthHandlerClient) HostServiceID() uint32 {
	if gc, ok := c.plugin.(*AuthHandlerGRPCClient); ok {
		return gc.hostServiceID
	}
	return 0
}

// authPromptBroker returns the shared PromptAuthResponse broker for this
// client's HostService, or nil when no host deps are wired.
func (c *AuthHandlerClient) authPromptBroker() *AuthPromptBroker {
	if c == nil || c.hostDeps == nil {
		return nil
	}
	return c.hostDeps.PromptBroker
}

// authCallbackLineage returns the shared callback lineage tracker for this
// client's HostService, or nil when no host deps are wired.
func (c *AuthHandlerClient) authCallbackLineage() *authCallbackLineage {
	if c == nil || c.hostDeps == nil {
		return nil
	}
	return c.hostDeps.callbackLineage
}

// registerWrapper records w on this client in registration order and propagates
// serverMode if plugin-wide server mode was already activated on the client.
func (c *AuthHandlerClient) registerWrapper(w *AuthHandlerWrapper) {
	if c == nil || w == nil {
		return
	}
	c.wrappersMu.Lock()
	if !slices.Contains(c.wrappers, w) {
		c.wrappers = append(c.wrappers, w)
	}
	active := c.serverMode
	c.wrappersMu.Unlock()
	if active {
		w.configMu.Lock()
		w.serverMode = true
		w.configMu.Unlock()
	}
}

func (c *AuthHandlerClient) unregisterWrapper(w *AuthHandlerWrapper) {
	if c == nil || w == nil {
		return
	}
	c.wrappersMu.Lock()
	c.wrappers = slices.DeleteFunc(c.wrappers, func(cur *AuthHandlerWrapper) bool {
		return cur == w
	})
	c.wrappersMu.Unlock()
}

// ensureAndSnapshotWrappers ensures self is registered on c (handling struct-literal
// wrappers in tests) and returns a snapshot of all wrappers sharing c in
// deterministic registration order.
func (c *AuthHandlerClient) ensureAndSnapshotWrappers(self *AuthHandlerWrapper) []*AuthHandlerWrapper {
	if c == nil {
		if self == nil {
			return nil
		}
		return []*AuthHandlerWrapper{self}
	}
	c.wrappersMu.Lock()
	if self != nil && !slices.Contains(c.wrappers, self) {
		c.wrappers = append(c.wrappers, self)
	}
	out := slices.Clone(c.wrappers)
	c.wrappersMu.Unlock()
	return out
}

func (c *AuthHandlerClient) markServerMode() {
	if c == nil {
		return
	}
	c.wrappersMu.Lock()
	c.serverMode = true
	c.wrappersMu.Unlock()
}

func (c *AuthHandlerClient) ActivateServerMode(ctx context.Context, settings []byte) error {
	if c != nil {
		if sm, ok := c.plugin.(*AuthHandlerGRPCClient); ok {
			return sm.ActivateServerMode(ctx, settings)
		}
	}
	if !hasServerModeSettings(settings) {
		return nil
	}
	return fmt.Errorf("activate server mode failed: plugin does not support server mode")
}

// Kill terminates the plugin process and removes the directory that held its
// socket. It is safe to call more than once.
func (c *AuthHandlerClient) Kill() {
	if c == nil {
		return
	}
	c.hostServices.cancelAll()
	if c.pluginClient != nil {
		c.pluginClient.Kill()
	}
	c.hostServices.wait()
	removeSocketDir(c.socketDir)
}

// Name returns the plugin name.
func (c *AuthHandlerClient) Name() string {
	return c.name
}

// Path returns the plugin path.
func (c *AuthHandlerClient) Path() string {
	return c.path
}

// StartupDuration returns the time taken to start and handshake with the plugin process.
func (c *AuthHandlerClient) StartupDuration() time.Duration {
	return c.startupDuration
}

// DiscoverAuthHandlers discovers auth handler plugins from the given
// directories. It is DiscoverAuthHandlersContext with a background context,
// which carries no writer, so the warning about a plugin that cannot be loaded
// reaches only the process-wide logger.
func DiscoverAuthHandlers(pluginDirs []string, opts ...ClientOption) ([]*AuthHandlerClient, error) {
	return DiscoverAuthHandlersContext(context.Background(), pluginDirs, opts...)
}

// DiscoverAuthHandlersContext discovers auth handler plugins from the given
// directories. An executable that cannot be loaded as an auth handler plugin is
// skipped and reported as a warning through the writer or logger in ctx.
func DiscoverAuthHandlersContext(ctx context.Context, pluginDirs []string, opts ...ClientOption) ([]*AuthHandlerClient, error) {
	return discoverExecutables(ctx, pluginDirs, func(path string) (*AuthHandlerClient, error) {
		return NewAuthHandlerClient(path, opts...)
	})
}
