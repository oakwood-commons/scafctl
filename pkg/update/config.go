// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

// Package update provides cross-platform self-update discovery, cryptographic
// verification, archive extraction, backup management, and atomic binary
// replacement for scafctl and embedded CLIs.
package update

import (
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/Masterminds/semver/v3"
	"github.com/sigstore/sigstore-go/pkg/root"

	"github.com/oakwood-commons/scafctl/pkg/paths"
	"github.com/oakwood-commons/scafctl/pkg/settings"
)

const (
	// DefaultGitHubAPIBaseURL is the default GitHub REST API base URL.
	DefaultGitHubAPIBaseURL = "https://api.github.com"

	// DefaultGitHubAuthHandler is the default scafctl auth handler name for GitHub.
	DefaultGitHubAuthHandler = "github"

	// DefaultScafctlGitHubOwner is the upstream GitHub organization for scafctl releases.
	DefaultScafctlGitHubOwner = "oakwood-commons"

	// DefaultScafctlGitHubRepo is the upstream GitHub repository for scafctl releases.
	DefaultScafctlGitHubRepo = "scafctl"

	// DefaultGitHubOIDCIssuer is the OIDC token issuer for GitHub Actions workflows.
	DefaultGitHubOIDCIssuer = "https://token.actions.githubusercontent.com"

	// DefaultScafctlIdentityPattern is the Sigstore certificate identity pattern
	// for official scafctl GitHub Actions release builds.
	DefaultScafctlIdentityPattern = "https://github.com/oakwood-commons/scafctl/.github/workflows/release.yml@refs/tags/{tag}"

	// DefaultMaxAssetBytes is the minimum HTTP response body ceiling (250 MiB)
	// applied when streaming release archives.
	DefaultMaxAssetBytes int64 = 250 * 1024 * 1024

	// DefaultMaxExtractBytes is the maximum total uncompressed bytes (200 MiB)
	// permitted when extracting a release archive (decompression-bomb guard).
	DefaultMaxExtractBytes int64 = 200 * 1024 * 1024

	// DefaultMaxArchiveEntries is the maximum number of entries permitted inside
	// a release archive.
	DefaultMaxArchiveEntries = 1000

	// DefaultMaxBackups is the default number of previous binaries retained in
	// XDG_DATA_HOME/<binary>/backups/ for --rollback.
	DefaultMaxBackups = 2

	// DefaultSmokeTimeout bounds execution of '<staged> version --offline -o json'
	// prior to finalizing binary replacement.
	DefaultSmokeTimeout = 10 * time.Second

	// DefaultVersionCheckTimeout bounds non-interactive latest-version checks
	// executed by the version command.
	DefaultVersionCheckTimeout = 5 * time.Second

	// DefaultDownloadTimeout is the minimum HTTP client timeout applied when
	// streaming release binary archives.
	DefaultDownloadTimeout = 5 * time.Minute

	// DefaultMinDiskSpaceBytes is the minimum free disk space floor (64 MiB)
	// checked during pre-flight before downloading release assets.
	DefaultMinDiskSpaceBytes uint64 = 64 * 1024 * 1024

	// UpdateSessionsDirName is the cache subdirectory under XDG_CACHE_HOME/<binary>/
	// used for ephemeral download and extraction sessions.
	UpdateSessionsDirName = "update-sessions"

	// BackupsDirName is the data subdirectory under XDG_DATA_HOME/<binary>/
	// used to store rollback backups of replaced binaries.
	BackupsDirName = "backups"

	// SigstoreTUFDirName is the cache subdirectory under XDG_CACHE_HOME/<binary>/
	// used to cache Sigstore TUF root metadata.
	SigstoreTUFDirName = "sigstore-tuf"
)

// Config configures self-update and latest-version lookup behavior for scafctl
// or an embedding CLI via RootOptions.UpdateConfig.
type Config struct {
	// Disabled turns off the update command and remote version checks when true.
	Disabled bool

	// BinaryName is the CLI binary name used for XDG paths, backup naming, and
	// remediation messages. Defaults to RootOptions.BinaryName or "scafctl".
	BinaryName string

	// CurrentVersion is the installed version of the CLI binary. When empty,
	// falls back to RootOptions.VersionExtra.BuildVersion (if set) and then
	// settings.VersionInformation.BuildVersion.
	CurrentVersion string

	// VersionConstraint is an optional semver range (for example ">= 1.0.0-0" or
	// "^2.0") that filters candidate releases during automatic discovery in both
	// version and update. When empty, automatic discovery stays within the
	// currently installed major version. Explicit --version targets bypass both
	// VersionConstraint and the default same-major range.
	VersionConstraint string

	// IncludePreReleases includes pre-release versions (alpha, beta, rc) by
	// default without requiring --pre-release on the command line. Also enabled
	// automatically when CurrentVersion is itself a semver pre-release.
	IncludePreReleases bool

	// MaxBackups controls how many rollback binaries are retained under
	// XDG_DATA_HOME/<binary>/backups/. Zero or negative values default to
	// DefaultMaxBackups (2).
	MaxBackups int

	// GitHub configures the GitHub Releases backend when Backend is nil.
	GitHub *GitHubConfig

	// Sigstore configures cryptographic Sigstore bundle verification over
	// SHA256SUMS. When nil, checksum-only verification (SHA256SUMS over TLS) is
	// performed without requiring a .bundle asset.
	Sigstore *SigstoreConfig

	// Backend overrides the release discovery and download backend (for example
	// a custom OCI or artifact-repository backend). When nil, a GitHubBackend is
	// constructed from GitHub.
	Backend Backend
}

// GitHubConfig configures release discovery and asset downloads against public
// or private GitHub (or GitHub Enterprise) repositories.
type GitHubConfig struct {
	// Owner is the GitHub organization or user owning the release repository.
	Owner string

	// Repo is the GitHub repository name publishing releases.
	Repo string

	// ProjectName is the GoReleaser project name prefix used in asset filenames
	// (<ProjectName>_<Version>_<OS>_<Arch>.<ext> and <ProjectName>_<Version>_SHA256SUMS).
	// When empty, defaults to Repo.
	ProjectName string

	// APIBaseURL overrides the GitHub REST API base URL (for example
	// "https://github.example.com/api/v3"). Defaults to DefaultGitHubAPIBaseURL.
	APIBaseURL string

	// AuthHandler names the scafctl auth handler consulted for tokens after
	// GH_TOKEN / GITHUB_TOKEN. Defaults to DefaultGitHubAuthHandler ("github").
	AuthHandler string

	// RequireAuth indicates that the repository requires authentication (for
	// example a private enterprise repository). When true and credentials are
	// missing, interactive TTY sessions prompt on stderr to log in in-process
	// and non-TTY sessions fail fast with remediation guidance.
	RequireAuth bool

	// DisableGHCLIFallback disables falling back to 'gh auth token' when env
	// vars and scafctl auth handlers yield no token.
	DisableGHCLIFallback bool
}

// SigstoreConfig configures Sigstore bundle verification for SHA256SUMS.bundle.
//
// Two cryptographic bundle modes are supported:
//  1. Keyless OIDC + Transparency Log: set OIDCIssuer (or OIDCIssuerRegex) and
//     IdentityPattern.
//  2. Offline Static Public-Key / KMS: set PublicKeyPEM (and optionally
//     IgnoreTlog: true for bundles created with --tlog-upload=false).
type SigstoreConfig struct {
	// OIDCIssuer is the exact OIDC issuer URL expected in the Fulcio certificate.
	OIDCIssuer string

	// OIDCIssuerRegex is an optional regular expression matching the OIDC issuer
	// when OIDCIssuer is empty.
	OIDCIssuerRegex string

	// IdentityPattern is the expected certificate Subject Alternative Name.
	// Placeholders "{tag}", "{{.Tag}}", "{version}", and "{{.Version}}" are
	// expanded against the target release before matching. Interpreted as a
	// regular expression when IdentityIsRegex is true.
	IdentityPattern string

	// IdentityIsRegex treats IdentityPattern as a regular expression rather than
	// an exact SAN match.
	IdentityIsRegex bool

	// PublicKeyPEM is a PEM-encoded public key used to verify key-signed or
	// KMS-signed Sigstore bundles (cosign sign-blob --key ... --bundle=...).
	// When non-empty, key verification mode is used instead of keyless OIDC.
	PublicKeyPEM []byte

	// IgnoreTlog skips Rekor transparency-log and observer-timestamp checks when
	// verifying a PublicKeyPEM bundle (for offline builds signed with
	// --tlog-upload=false).
	IgnoreTlog bool

	// DisableSCT skips Signed Certificate Timestamp (CTLog) verification on
	// Fulcio certificates when using a private CA or test root that does not
	// embed SCT extensions.
	DisableSCT bool

	// TrustedRootJSON is an optional Sigstore TrustedRoot protobuf-JSON document
	// used for keyless OIDC verification instead of fetching via TUF (for
	// air-gapped environments or private Sigstore deployments).
	TrustedRootJSON []byte

	// TrustedMaterial is an optional pre-parsed Sigstore TrustedMaterial used
	// directly by the verifier (primarily for programmatic embedders and tests).
	TrustedMaterial root.TrustedMaterial `json:"-" yaml:"-"`
}

// Clone returns a deep copy of Config safe for per-invocation mutation.
func (c *Config) Clone() *Config {
	if c == nil {
		return nil
	}
	cp := *c
	if c.GitHub != nil {
		gh := *c.GitHub
		cp.GitHub = &gh
	}
	if c.Sigstore != nil {
		sig := *c.Sigstore
		sig.PublicKeyPEM = slices.Clone(c.Sigstore.PublicKeyPEM)
		sig.TrustedRootJSON = slices.Clone(c.Sigstore.TrustedRootJSON)
		cp.Sigstore = &sig
	}
	return &cp
}

// DefaultScafctlConfig returns the built-in self-update configuration for
// upstream scafctl releases on GitHub with keyless Sigstore verification.
func DefaultScafctlConfig(binaryName, currentVersion string) *Config {
	bin := settings.SanitizeBinaryName(binaryName)
	if currentVersion == "" {
		currentVersion = settings.VersionInformation.BuildVersion
	}
	return &Config{
		BinaryName:     bin,
		CurrentVersion: currentVersion,
		MaxBackups:     DefaultMaxBackups,
		GitHub: &GitHubConfig{
			Owner:       DefaultScafctlGitHubOwner,
			Repo:        DefaultScafctlGitHubRepo,
			ProjectName: DefaultScafctlGitHubRepo,
			APIBaseURL:  DefaultGitHubAPIBaseURL,
			AuthHandler: DefaultGitHubAuthHandler,
		},
		Sigstore: &SigstoreConfig{
			OIDCIssuer:      DefaultGitHubOIDCIssuer,
			IdentityPattern: DefaultScafctlIdentityPattern,
		},
	}
}

// ResolveEffectiveConfig resolves the effective update Config and whether
// self-update is enabled for the given CLI invocation.
//
// Embedder safety invariant: when BinaryName differs from settings.CliBinaryName
// ("scafctl") or VersionExtra is non-nil, and userCfg is nil, self-update is
// automatically disabled so an embedded CLI can never overwrite itself with an
// upstream scafctl binary.
func ResolveEffectiveConfig(binaryName string, versionExtra *settings.VersionInfo, userCfg *Config) (*Config, bool) {
	sanitized := settings.CliBinaryName
	if binaryName != "" {
		sanitized = settings.SanitizeBinaryName(binaryName)
	}
	isCustomEmbedder := (binaryName != "" && sanitized != settings.CliBinaryName) || versionExtra != nil

	if userCfg == nil {
		if isCustomEmbedder {
			return nil, false
		}
		return DefaultScafctlConfig(sanitized, settings.VersionInformation.BuildVersion), true
	}

	resolved := userCfg.Clone()
	if resolved.BinaryName == "" {
		resolved.BinaryName = sanitized
	} else {
		resolved.BinaryName = settings.SanitizeBinaryName(resolved.BinaryName)
	}

	if resolved.CurrentVersion == "" {
		if versionExtra != nil && versionExtra.BuildVersion != "" {
			resolved.CurrentVersion = versionExtra.BuildVersion
		} else {
			resolved.CurrentVersion = settings.VersionInformation.BuildVersion
		}
	}

	if resolved.MaxBackups <= 0 {
		resolved.MaxBackups = DefaultMaxBackups
	}

	if resolved.GitHub != nil {
		if resolved.GitHub.APIBaseURL == "" {
			resolved.GitHub.APIBaseURL = DefaultGitHubAPIBaseURL
		}
		if resolved.GitHub.AuthHandler == "" {
			resolved.GitHub.AuthHandler = DefaultGitHubAuthHandler
		}
		if resolved.GitHub.ProjectName == "" {
			if resolved.GitHub.Repo != "" {
				resolved.GitHub.ProjectName = resolved.GitHub.Repo
			} else {
				resolved.GitHub.ProjectName = resolved.BinaryName
			}
		}
	}

	if resolved.Disabled {
		return resolved, false
	}
	if resolved.Backend == nil && (resolved.GitHub == nil || resolved.GitHub.Owner == "" || resolved.GitHub.Repo == "") {
		return resolved, false
	}

	return resolved, true
}

// NormalizeVersion trims whitespace and strips a single leading 'v' or 'V'
// prefix when followed by an ASCII digit so tags ("v1.2.3") and versions
// ("1.2.3") normalize identically.
func NormalizeVersion(raw string) string {
	s := strings.TrimSpace(raw)
	if len(s) >= 2 && (s[0] == 'v' || s[0] == 'V') && s[1] >= '0' && s[1] <= '9' {
		return s[1:]
	}
	return s
}

// IsPreReleaseVersion reports whether ver is a valid semantic version carrying
// a pre-release identifier (for example "1.0.0-alpha.19" or "v0.8.0-rc.1"),
// excluding synthetic local development placeholders such as "v0.0.0-nightly",
// "dev", or "unknown".
func IsPreReleaseVersion(ver string) bool {
	trimmed := strings.TrimSpace(ver)
	if trimmed == "" || trimmed == "dev" || trimmed == "unknown" {
		return false
	}
	norm := NormalizeVersion(trimmed)
	if norm == "0.0.0-nightly" {
		return false
	}
	sv, err := semver.NewVersion(norm)
	if err != nil {
		return false
	}
	return sv.Prerelease() != ""
}

// SessionsBaseDirFor returns the XDG cache directory used for ephemeral update
// staging sessions: $XDG_CACHE_HOME/<binary>/update-sessions.
func SessionsBaseDirFor(binaryName string) string {
	return filepath.Join(settings.CacheDirFor(binaryName), UpdateSessionsDirName)
}

// BackupsDirFor returns the XDG data directory used for rollback binary
// backups: $XDG_DATA_HOME/<binary>/backups.
func BackupsDirFor(binaryName string) string {
	return filepath.Join(paths.DataHome(), settings.SanitizeBinaryName(binaryName), BackupsDirName)
}

// SigstoreTUFDirFor returns the XDG cache directory used for Sigstore TUF
// metadata: $XDG_CACHE_HOME/<binary>/sigstore-tuf.
func SigstoreTUFDirFor(binaryName string) string {
	return filepath.Join(settings.CacheDirFor(binaryName), SigstoreTUFDirName)
}
