// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package config

import (
	"fmt"
	"time"

	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal/output"
)

// CELConfigValues holds parsed CEL configuration values.
// This avoids circular dependencies between config and celexp packages.
type CELConfigValues struct {
	CacheSize          int   `json:"cacheSize" yaml:"cacheSize" doc:"CEL program cache size" maximum:"100000" example:"1000"`
	CostLimit          int64 `json:"costLimit" yaml:"costLimit" doc:"CEL evaluation cost limit" maximum:"1000000000" example:"100000"`
	UseASTBasedCaching bool  `json:"useASTBasedCaching" yaml:"useASTBasedCaching" doc:"Use AST-based cache keys for deduplication"`
	EnableMetrics      bool  `json:"enableMetrics" yaml:"enableMetrics" doc:"Enable CEL evaluation metrics"`
}

// ToCELValues converts CELConfig to a CELConfigValues struct.
// If a config value is zero/empty, the default value from settings is used.
func (c *CELConfig) ToCELValues() CELConfigValues {
	enableMetrics := true
	if c.EnableMetrics != nil {
		enableMetrics = *c.EnableMetrics
	}

	cacheSize := c.CacheSize
	if cacheSize == 0 {
		cacheSize = settings.DefaultCELCacheSize
	}

	costLimit := c.CostLimit
	if costLimit == 0 {
		costLimit = settings.DefaultCELCostLimit
	}

	return CELConfigValues{
		CacheSize:          cacheSize,
		CostLimit:          costLimit,
		UseASTBasedCaching: c.UseASTBasedCaching,
		EnableMetrics:      enableMetrics,
	}
}

// GoTemplateConfigValues holds parsed Go template config values.
// This avoids circular dependencies between config and gotmpl packages.
type GoTemplateConfigValues struct {
	CacheSize         int  `json:"cacheSize" yaml:"cacheSize" doc:"Template compilation cache size" maximum:"100000" example:"500"`
	EnableMetrics     bool `json:"enableMetrics" yaml:"enableMetrics" doc:"Enable template execution metrics"`
	AllowEnvFunctions bool `json:"allowEnvFunctions" yaml:"allowEnvFunctions" doc:"Allow sprig env/expandenv functions"`
}

// ToGoTemplateValues converts GoTemplateConfig to a GoTemplateConfigValues struct.
// If a config value is zero/empty, the default value from settings is used.
func (g *GoTemplateConfig) ToGoTemplateValues() GoTemplateConfigValues {
	enableMetrics := true
	if g.EnableMetrics != nil {
		enableMetrics = *g.EnableMetrics
	}

	cacheSize := g.CacheSize
	if cacheSize == 0 {
		cacheSize = settings.DefaultGoTemplateCacheSize
	}

	return GoTemplateConfigValues{
		CacheSize:         cacheSize,
		EnableMetrics:     enableMetrics,
		AllowEnvFunctions: g.AllowEnvFunctions,
	}
}

// ResolverConfigValues holds parsed resolver config values with durations.
type ResolverConfigValues struct {
	Timeout        time.Duration `json:"timeout" yaml:"timeout" doc:"Per-resolver execution timeout"`
	PhaseTimeout   time.Duration `json:"phaseTimeout" yaml:"phaseTimeout" doc:"Per-phase execution timeout"`
	MaxConcurrency int           `json:"maxConcurrency" yaml:"maxConcurrency" doc:"Maximum concurrent resolver executions" maximum:"1000" example:"10"`
	WarnValueSize  int64         `json:"warnValueSize" yaml:"warnValueSize" doc:"Value size threshold for warnings (bytes)" maximum:"1073741824" example:"1048576"`
	MaxValueSize   int64         `json:"maxValueSize" yaml:"maxValueSize" doc:"Maximum allowed value size (bytes)" maximum:"1073741824" example:"10485760"`
	ValidateAll    bool          `json:"validateAll" yaml:"validateAll" doc:"Run all validators even if one fails"`
}

// ToResolverValues converts ResolverConfig to a ResolverConfigValues struct.
// Duration strings are parsed, and zero/empty values use defaults from settings.
func (r *ResolverConfig) ToResolverValues() (ResolverConfigValues, error) {
	timeout := settings.DefaultResolverTimeout
	if r.Timeout != "" {
		d, err := time.ParseDuration(r.Timeout)
		if err != nil {
			return ResolverConfigValues{}, err
		}
		timeout = d
	}

	phaseTimeout := settings.DefaultPhaseTimeout
	if r.PhaseTimeout != "" {
		d, err := time.ParseDuration(r.PhaseTimeout)
		if err != nil {
			return ResolverConfigValues{}, err
		}
		phaseTimeout = d
	}

	warnValueSize := r.WarnValueSize
	if warnValueSize == 0 {
		warnValueSize = settings.DefaultWarnValueSize
	}

	maxValueSize := r.MaxValueSize
	if maxValueSize == 0 {
		maxValueSize = settings.DefaultMaxValueSize
	}

	return ResolverConfigValues{
		Timeout:        timeout,
		PhaseTimeout:   phaseTimeout,
		MaxConcurrency: r.MaxConcurrency,
		WarnValueSize:  warnValueSize,
		MaxValueSize:   maxValueSize,
		ValidateAll:    r.ValidateAll,
	}, nil
}

// PluginFetchValues holds parsed plugin fetch/resolve tuning values.
type PluginFetchValues struct {
	FetchTimeout       time.Duration `json:"fetchTimeout" yaml:"fetchTimeout" doc:"Timeout for a single plugin artifact download"`
	ResolveTimeout     time.Duration `json:"resolveTimeout" yaml:"resolveTimeout" doc:"Timeout for a single plugin version resolution"`
	FetchConcurrency   int           `json:"fetchConcurrency" yaml:"fetchConcurrency" doc:"Maximum number of plugin downloads run in parallel" maximum:"64" example:"4"`
	ResolveConcurrency int           `json:"resolveConcurrency" yaml:"resolveConcurrency" doc:"Maximum number of plugin version resolutions run in parallel" maximum:"64" example:"8"`
}

// ToFetchValues converts the plugin fetch/resolve tuning fields to a
// PluginFetchValues struct. Empty durations and zero concurrency values use
// the defaults from settings. Unparseable or non-positive durations, negative
// concurrency, and concurrency above the settings maximum return an error.
func (p *PluginsConfig) ToFetchValues() (PluginFetchValues, error) {
	fetchTimeout, err := parsePositiveDuration("fetchTimeout", p.FetchTimeout, settings.DefaultPluginFetchTimeout)
	if err != nil {
		return PluginFetchValues{}, err
	}
	resolveTimeout, err := parsePositiveDuration("resolveTimeout", p.ResolveTimeout, settings.DefaultPluginResolveTimeout)
	if err != nil {
		return PluginFetchValues{}, err
	}
	fetchConcurrency, err := boundedConcurrency("fetchConcurrency", p.FetchConcurrency, settings.DefaultFetchConcurrency, settings.MaxPluginFetchConcurrency)
	if err != nil {
		return PluginFetchValues{}, err
	}
	resolveConcurrency, err := boundedConcurrency("resolveConcurrency", p.ResolveConcurrency, settings.DefaultResolveConcurrency, settings.MaxPluginResolveConcurrency)
	if err != nil {
		return PluginFetchValues{}, err
	}
	return PluginFetchValues{
		FetchTimeout:       fetchTimeout,
		ResolveTimeout:     resolveTimeout,
		FetchConcurrency:   fetchConcurrency,
		ResolveConcurrency: resolveConcurrency,
	}, nil
}

// parsePositiveDuration parses raw as a Go duration, returning def when raw is
// empty. Values that fail to parse or are not positive return an error
// prefixed with field.
func parsePositiveDuration(field, raw string, def time.Duration) (time.Duration, error) {
	if raw == "" {
		return def, nil
	}
	d, err := time.ParseDuration(raw)
	if err != nil {
		return 0, fmt.Errorf("%s: invalid duration %q: %w", field, raw, err)
	}
	if d <= 0 {
		return 0, fmt.Errorf("%s: must be positive, got %q", field, raw)
	}
	return d, nil
}

// boundedConcurrency returns def when v is zero and v when it is within
// [1, maxVal]. Negative values or values above maxVal return an error
// prefixed with field.
func boundedConcurrency(field string, v, def, maxVal int) (int, error) {
	switch {
	case v == 0:
		return def, nil
	case v < 0:
		return 0, fmt.Errorf("%s: must not be negative, got %d", field, v)
	case v > maxVal:
		return 0, fmt.Errorf("%s: must be at most %d, got %d", field, maxVal, v)
	}
	return v, nil
}

// ActionConfigValues holds parsed action config values with durations.
type ActionConfigValues struct {
	DefaultTimeout time.Duration `json:"defaultTimeout" yaml:"defaultTimeout" doc:"Default per-action execution timeout"`
	GracePeriod    time.Duration `json:"gracePeriod" yaml:"gracePeriod" doc:"Cancellation grace period"`
	MaxConcurrency int           `json:"maxConcurrency" yaml:"maxConcurrency" doc:"Maximum concurrent action executions" maximum:"1000" example:"5"`
	OutputDir      string        `json:"outputDir" yaml:"outputDir" doc:"Default target directory for action file operations" maxLength:"4096" example:"/tmp/output"`
	CIOutput       string        `json:"ciOutput" yaml:"ciOutput" doc:"CI output format for action execution (auto|none|github-actions)" enum:"auto,none,github-actions" example:"auto" maxLength:"32"`
}

// ToActionValues converts ActionConfig to an ActionConfigValues struct.
// Duration strings are parsed, and zero/empty values use defaults from settings.
func (a *ActionConfig) ToActionValues() (ActionConfigValues, error) {
	defaultTimeout := settings.DefaultActionTimeout
	if a.DefaultTimeout != "" {
		d, err := time.ParseDuration(a.DefaultTimeout)
		if err != nil {
			return ActionConfigValues{}, err
		}
		defaultTimeout = d
	}

	gracePeriod := settings.DefaultGracePeriod
	if a.GracePeriod != "" {
		d, err := time.ParseDuration(a.GracePeriod)
		if err != nil {
			return ActionConfigValues{}, err
		}
		gracePeriod = d
	}

	ciOutput := settings.DefaultActionCIOutput
	if a.CIOutput != "" {
		parsed, err := output.ParseCIMode(a.CIOutput)
		if err != nil {
			return ActionConfigValues{}, err
		}
		ciOutput = parsed
	}

	return ActionConfigValues{
		DefaultTimeout: defaultTimeout,
		GracePeriod:    gracePeriod,
		MaxConcurrency: a.MaxConcurrency,
		OutputDir:      a.OutputDir,
		CIOutput:       ciOutput,
	}, nil
}
