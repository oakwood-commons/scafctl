package mcp

import (
	"context"
	"io"

	"github.com/go-logr/logr"
	"github.com/oakwood-commons/scafctl/pkg/auth"
	"github.com/oakwood-commons/scafctl/pkg/catalog/catalogindex"
	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/credentials"
	"github.com/oakwood-commons/scafctl/pkg/logger"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/redact"
	"github.com/oakwood-commons/scafctl/pkg/secrets"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
)

// ContextOption configures the MCP context setup.
type ContextOption func(*contextConfig)

type contextConfig struct {
	config       *config.Config
	logger       *logr.Logger
	authRegistry *auth.Registry
	secretStore  secrets.Store
	settings     *settings.Run
	ioStreams    *terminal.IOStreams
}

// WithConfig injects application configuration into the MCP context.
func WithConfig(cfg *config.Config) ContextOption {
	return func(c *contextConfig) {
		c.config = cfg
	}
}

// WithLogger injects a logger into the MCP context.
// If not set, a discard logger is used.
func WithLogger(lgr logr.Logger) ContextOption {
	return func(c *contextConfig) {
		c.logger = &lgr
	}
}

// WithAuthRegistry injects an auth handler registry into the MCP context.
// If not set, an empty registry is created.
func WithAuthRegistry(reg *auth.Registry) ContextOption {
	return func(c *contextConfig) {
		c.authRegistry = reg
	}
}

// WithContextSecretStore injects a secret store into the MCP context.
func WithContextSecretStore(store secrets.Store) ContextOption {
	return func(c *contextConfig) {
		c.secretStore = store
	}
}

// WithSettings injects runtime settings into the MCP context.
// If not set, quiet/no-color defaults are used.
func WithSettings(s *settings.Run) ContextOption {
	return func(c *contextConfig) {
		c.settings = s
	}
}

// WithIOStreams injects custom IO streams into the MCP context.
// If not set, discard writers are used (MCP output goes through JSON-RPC).
func WithIOStreams(ios *terminal.IOStreams) ContextOption {
	return func(c *contextConfig) {
		c.ioStreams = ios
	}
}

// NewContext creates a context.Context pre-populated with all values that
// scafctl packages pull from context. This ensures MCP tool handlers do not
// need to figure out which context values each package expects.
//
// Injected values:
//   - logger (logr.Logger) - defaults to discard
//   - config (*config.Config) - optional
//   - auth registry (*auth.Registry) - defaults to empty
//   - writer (*writer.Writer) - defaults to quiet/no-op
//   - settings (*settings.Run) - defaults to quiet mode
func NewContext(opts ...ContextOption) context.Context {
	cfg := &contextConfig{}
	for _, opt := range opts {
		opt(cfg)
	}

	ctx := context.Background()

	// Logger
	if cfg.logger != nil {
		ctx = logger.WithLogger(ctx, cfg.logger)
	} else {
		discardLogger := logr.Discard()
		ctx = logger.WithLogger(ctx, &discardLogger)
	}

	// Config
	if cfg.config != nil {
		ctx = config.WithConfig(ctx, cfg.config)
	}

	// Auth registry
	authReg := cfg.authRegistry
	if authReg == nil {
		authReg = auth.NewRegistry()
	}
	ctx = auth.WithRegistry(ctx, authReg)

	// Secret store and credential resolver
	if cfg.secretStore != nil {
		ctx = secrets.WithStore(ctx, cfg.secretStore)
	}
	ctx = credentials.WithResolver(ctx, credentials.NewResolver())

	// Settings
	s := cfg.settings
	if s == nil {
		s = &settings.Run{
			IsQuiet: true,
			NoColor: true,
		}
	}
	ctx = settings.IntoContext(ctx, s)

	// IO streams (route provider fallback writers here and suppress GitHub Actions
	// ::add-mask:: commands so stdio JSON-RPC streams are never corrupted).
	ios := cfg.ioStreams
	if ios == nil {
		ios = &terminal.IOStreams{
			Out:    io.Discard,
			ErrOut: io.Discard,
		}
	}
	ctx = provider.WithFallbackWriters(ctx, ios.Out, ios.ErrOut)
	ctx = redact.WithSuppressGitHubActionsMasks(ctx)

	// Writer
	w := writer.New(ios, s)
	ctx = writer.WithWriter(ctx, w)

	return ctx
}

// requestContext prepares a per-invocation context that combines cancellation
// and the earliest deadline from ctx and s.ctx while preserving caller and
// middleware values on ctx and falling back to s.ctx for server-injected
// dependencies. Callers must invoke the returned CancelFunc when the tool call
// ends to release cancellation-forwarding hooks on s.ctx.
type reloaderManagedConfigKey struct{}

func withReloaderManagedConfig(ctx context.Context) context.Context {
	return context.WithValue(ctx, reloaderManagedConfigKey{}, true)
}

func isReloaderManagedConfig(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	v, _ := ctx.Value(reloaderManagedConfigKey{}).(bool)
	return v
}

func (s *Server) requestContext(ctx context.Context) (context.Context, context.CancelFunc) {
	if ctx == nil {
		ctx = context.Background()
	}
	hasCallerConfig := config.FromContext(ctx) != nil && !isReloaderManagedConfig(ctx) && (s == nil || (ctx != s.ctx && config.FromContext(ctx) != s.config))
	hasCallerLoadErr := !isReloaderManagedConfig(ctx) && (s == nil || ctx != s.ctx) && config.LoadErrorFromContext(ctx) != nil
	hasCallerProfile := auth.ProfileFromContext(ctx) != "" || auth.IsProfileResolved(ctx)

	out, cancel := fallbackContext(ctx, s.ctx)
	if !hasCallerConfig {
		if s.cfgReloader != nil {
			cfg, loadErr := s.cfgReloader.ConfigWithError()
			if cfg != nil {
				out = config.WithConfig(out, cfg)
				out = catalogindex.WithIndex(out, catalogindex.FromConfig(cfg).Layer(catalogindex.FromContext(out)))
			}
			if loadErr != nil {
				out = config.WithLoadError(out, loadErr)
			} else if !hasCallerLoadErr {
				out = config.ClearLoadError(out)
			}
			out = withReloaderManagedConfig(out)
		} else if s.config != nil {
			out = config.WithConfig(out, s.config)
		}
	}
	if !hasCallerProfile {
		if p := s.ActiveProfileOverride(); p != "" {
			out = auth.WithProfile(out, p)
			out = auth.WithProfileResolved(out)
		}
	}
	return redact.WithTracker(out, redact.NewTracker()), cancel
}

// contextWithCwd returns the server context with reloaded config, active
// session profile override, a fresh per-call redaction tracker, and optional
// working directory override while preserving cancellation and deadlines from
// WithServerContext.
func (s *Server) contextWithCwd(cwd string) (context.Context, error) {
	base := s.ctx
	if base == nil {
		base = context.Background()
	}
	baseCtx := redact.WithTracker(base, redact.NewTracker())
	if s.cfgReloader != nil {
		cfg, loadErr := s.cfgReloader.ConfigWithError()
		if cfg != nil {
			baseCtx = config.WithConfig(baseCtx, cfg)
			baseCtx = catalogindex.WithIndex(baseCtx, catalogindex.FromConfig(cfg).Layer(catalogindex.FromContext(baseCtx)))
		}
		if loadErr != nil {
			baseCtx = config.WithLoadError(baseCtx, loadErr)
		} else {
			baseCtx = config.ClearLoadError(baseCtx)
		}
	} else if s.config != nil {
		baseCtx = config.WithConfig(baseCtx, s.config)
	}
	if p := s.ActiveProfileOverride(); p != "" {
		baseCtx = auth.WithProfile(baseCtx, p)
		baseCtx = auth.WithProfileResolved(baseCtx)
	}
	if cwd == "" {
		return baseCtx, nil
	}
	absCwd, err := provider.ValidateDirectory(cwd)
	if err != nil {
		return nil, err
	}
	return provider.WithWorkingDirectory(baseCtx, absCwd), nil
}

// requestContextWithCwd combines requestContext(ctx) with optional working
// directory validation and injection. When directory validation fails, any
// cancellation hooks are released before returning the error.
func (s *Server) requestContextWithCwd(ctx context.Context, cwd string) (context.Context, context.CancelFunc, error) {
	baseCtx, cancel := s.requestContext(ctx)
	if cwd == "" {
		return baseCtx, cancel, nil
	}
	absCwd, err := provider.ValidateDirectory(cwd)
	if err != nil {
		cancel()
		return nil, nil, err
	}
	return provider.WithWorkingDirectory(baseCtx, absCwd), cancel, nil
}

// withSolutionDir anchors path resolution to the solution file's directory so
// that relativeTo:"solution" reads and the directory/hcl providers resolve
// against the solution being executed rather than the MCP server's CWD. When
// solutionDir is empty (e.g. stdin or unbundled catalog runs), the context is
// returned unchanged. This mirrors the CLI run commands, which set the solution
// directory after loading the solution.
func withSolutionDir(ctx context.Context, solutionDir string) context.Context {
	if solutionDir == "" {
		return ctx
	}
	return provider.WithSolutionDirectory(ctx, solutionDir)
}
