// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

// Package doctor orchestrates read-only environment and setup diagnostics across
// CLI shims, configuration, XDG directories, secrets, authentication, catalogs,
// cached plugins, local solution lockfiles, and MCP harness integrations.
package doctor

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/oakwood-commons/scafctl/pkg/auth/diagnose"
	"github.com/oakwood-commons/scafctl/pkg/plugin"
	"github.com/oakwood-commons/scafctl/pkg/update"
)

// Status represents the outcome of a diagnostic check.
type Status string

// Diagnostic status values.
const (
	StatusPass Status = "pass"
	StatusInfo Status = "info"
	StatusWarn Status = "warn"
	StatusFail Status = "fail"
)

// Built-in diagnostic category names.
const (
	CategoryCLI     = "cli"
	CategoryConfig  = "config"
	CategorySecrets = "secrets"
	CategoryAuth    = "auth"
	CategoryCatalog = "catalog"
	CategoryPlugins = "plugins"
	CategoryMCP     = "mcp"
	CategoryCustom  = "custom"
)

// Diagnostic bounds and timeout defaults.
const (
	// DefaultCatalogProbeTimeout bounds each online OCI /v2/ catalog reachability probe.
	DefaultCatalogProbeTimeout = 5 * time.Second

	// DefaultPluginUpdateTimeout bounds online plugin update planning checks.
	DefaultPluginUpdateTimeout = 10 * time.Second

	// MaxCAFileBytes bounds telemetry CA certificate bundle files read during PEM validation.
	MaxCAFileBytes int64 = 1 << 20

	// MaxSystemCAFileBytes bounds SSL_CERT_FILE system CA bundle files read during PEM validation.
	MaxSystemCAFileBytes int64 = 16 << 20

	// MaxShimHeaderBytes bounds how many bytes are scanned when inspecting a credential-helper shim.
	MaxShimHeaderBytes = 512

	// MaxVendoredFileBytes bounds vendored sub-solution files read during digest verification.
	MaxVendoredFileBytes = 64 << 20
)

// ErrUnknownCategory is returned when --category names an unrecognized category.
var ErrUnknownCategory = errors.New("unknown diagnostic category")

// CheckResult represents one diagnostic check row emitted by Run.
type CheckResult struct {
	Status      Status `json:"status" yaml:"status" doc:"Diagnostic check status (pass, info, warn, or fail)" maxLength:"16" example:"pass" pattern:"^(pass|info|warn|fail)$" patternDescription:"Diagnostic status"`
	Category    string `json:"category" yaml:"category" doc:"Diagnostic check category" maxLength:"64" example:"config"`
	Check       string `json:"check" yaml:"check" doc:"Short identifier of the diagnostic check" maxLength:"128" example:"config file"`
	Message     string `json:"message" yaml:"message" doc:"Human-readable diagnostic details" maxLength:"2048" example:"valid configuration loaded"`
	Remediation string `json:"remediation" yaml:"remediation" doc:"Actionable command or step to resolve warnings or failures" maxLength:"1024" example:"scafctl config validate"`
}

// Summary aggregates pass, informational, warning, and failure counts across CheckResult entries.
type Summary struct {
	Passed   int `json:"passed" yaml:"passed" doc:"Number of passing checks" maximum:"10000" example:"12"`
	Info     int `json:"info" yaml:"info" doc:"Number of informational checks" maximum:"10000" example:"1"`
	Warnings int `json:"warnings" yaml:"warnings" doc:"Number of warning checks" maximum:"10000" example:"1"`
	Failed   int `json:"failed" yaml:"failed" doc:"Number of failing checks" maximum:"10000" example:"0"`
	Total    int `json:"total" yaml:"total" doc:"Total number of checks executed" maximum:"30000" example:"14"`
}

// Summarize computes aggregate counts for results.
func Summarize(results []CheckResult) Summary {
	var s Summary
	s.Total = len(results)
	for _, r := range results {
		switch r.Status {
		case StatusPass:
			s.Passed++
		case StatusInfo:
			s.Info++
		case StatusWarn:
			s.Warnings++
		case StatusFail:
			s.Failed++
		default:
			s.Warnings++
		}
	}
	return s
}

// RunOptions exposes resolved runtime parameters to custom embedder CheckFunc hooks.
type RunOptions struct {
	BinaryName string
	Offline    bool
	WorkDir    string
	HomeDir    string
}

// CheckFunc executes one or more custom environment diagnostic checks.
type CheckFunc func(ctx context.Context, opts RunOptions) []CheckResult

// Check registers a custom diagnostic check group for embedders via RootOptions.DoctorChecks.
type Check struct {
	// Name identifies the check when a returned CheckResult leaves Check empty.
	Name string
	// Category groups the check for display and --category filtering (defaults to "custom" when empty).
	Category string
	// OnlineOnly skips this check when Options.Offline is true.
	OnlineOnly bool
	// Run executes the diagnostic check.
	Run CheckFunc
}

// Options configures a doctor.Run invocation.
type Options struct {
	// BinaryName overrides settings.BinaryNameFromContext(ctx) when non-empty.
	BinaryName string
	// EmbedderVersion records an optional embedder CLI version alongside engine version.
	EmbedderVersion string
	// ConfigPath is an explicit --config path when supplied on the CLI.
	ConfigPath string
	// WorkDir overrides the logical working directory when non-empty.
	WorkDir string
	// HomeDir overrides the user's home directory when non-empty.
	HomeDir string
	// PluginCacheDir overrides settings.PluginCacheDirFor(BinaryName) when non-empty.
	PluginCacheDir string
	// Offline skips all network-dependent checks (CLI version freshness, clock skew,
	// remote catalog reachability, outdated plugin checks, and OnlineOnly custom checks).
	Offline bool
	// UpdateConfig enables online CLI version freshness checks when non-nil and not disabled.
	UpdateConfig *update.Config
	// Category restricts execution to one or more comma-separated categories when non-empty.
	Category string
	// Categories restricts execution to one or more categories (supports repeatable and comma-separated values).
	Categories []string
	// CustomChecks appends embedder-registered diagnostic checks.
	CustomChecks []Check

	// Injectable seams for deterministic unit testing without host side effects.
	HTTPClient           diagnose.HTTPDoer
	PluginCatalogFetcher plugin.CatalogFetcher
	InspectExecutable    func(binaryName string) (update.ExecutableInfo, error)
	LookPath             func(file string) (string, error)
	LookupEnv            func(key string) (string, bool)
	SecretsStoreCheck    func(binaryName string, requireSecureKeyring bool) diagnose.Check
	GOOS                 string
	GOARCH               string
}

// BuiltinCategories returns the ordered built-in category identifiers.
func BuiltinCategories() []string {
	return []string{
		CategoryCLI,
		CategoryConfig,
		CategorySecrets,
		CategoryAuth,
		CategoryCatalog,
		CategoryPlugins,
		CategoryMCP,
	}
}

// ValidCategories returns the deduplicated list of built-in and custom category names.
func ValidCategories(custom []Check) []string {
	cats := BuiltinCategories()
	for _, c := range custom {
		cat := normalizeCategoryAlias(c.Category)
		if cat == "" {
			cat = CategoryCustom
		}
		if !slices.Contains(cats, cat) {
			cats = append(cats, cat)
		}
	}
	return cats
}

func normalizeCategoryAlias(raw string) string {
	norm := strings.ToLower(strings.TrimSpace(raw))
	switch norm {
	case "secret":
		return CategorySecrets
	case "catalogs":
		return CategoryCatalog
	case "plugin":
		return CategoryPlugins
	default:
		return norm
	}
}

// NormalizeCategory validates and canonicalizes a single --category filter string.
// An empty raw string returns ("", nil), selecting all categories.
func NormalizeCategory(raw string, custom []Check) (string, error) {
	if strings.TrimSpace(raw) == "" {
		return "", nil
	}
	norm := normalizeCategoryAlias(raw)
	valid := ValidCategories(custom)
	if slices.Contains(valid, norm) {
		return norm, nil
	}
	return "", fmt.Errorf("%w %q (valid: %s)", ErrUnknownCategory, raw, strings.Join(valid, ", "))
}

// NormalizeCategories validates and canonicalizes a combination of Category and
// Categories values (supporting comma-separated and repeated values).
// Returns (nil, nil) when no category filter was supplied.
func NormalizeCategories(single string, list []string, custom []Check) ([]string, error) {
	var inputs []string
	if strings.TrimSpace(single) != "" {
		inputs = append(inputs, single)
	}
	for _, item := range list {
		if strings.TrimSpace(item) != "" {
			inputs = append(inputs, item)
		}
	}
	if len(inputs) == 0 {
		if len(list) > 0 {
			return nil, fmt.Errorf("%w %q (valid: %s)", ErrUnknownCategory, strings.Join(list, ","), strings.Join(ValidCategories(custom), ", "))
		}
		return nil, nil
	}

	var out []string
	for _, raw := range inputs {
		parts := strings.Split(raw, ",")
		addedFromRaw := 0
		for _, part := range parts {
			if strings.TrimSpace(part) == "" {
				continue
			}
			norm, err := NormalizeCategory(part, custom)
			if err != nil {
				return nil, err
			}
			addedFromRaw++
			if !slices.Contains(out, norm) {
				out = append(out, norm)
			}
		}
		if addedFromRaw == 0 {
			return nil, fmt.Errorf("%w %q (valid: %s)", ErrUnknownCategory, raw, strings.Join(ValidCategories(custom), ", "))
		}
	}
	return out, nil
}
