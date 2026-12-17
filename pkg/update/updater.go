// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package update

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/Masterminds/semver/v3"

	"github.com/oakwood-commons/scafctl/pkg/settings"
)

// Status identifies the outcome of an Update or Rollback invocation.
type Status string

const (
	// StatusUpdated indicates a new binary was verified and atomically installed.
	StatusUpdated Status = "updated"
	// StatusUpToDate indicates the installed binary already matches or exceeds the target release.
	StatusUpToDate Status = "up-to-date"
	// StatusDryRun indicates pre-flight succeeded and no disk changes were made.
	StatusDryRun Status = "dry-run"
	// StatusCancelled indicates the user declined the interactive confirmation prompt.
	StatusCancelled Status = "cancelled"
	// StatusRolledBack indicates the previous backup binary was restored.
	StatusRolledBack Status = "rolled-back"
)

// ConfirmFunc asks the user whether to proceed with the planned binary
// replacement or rollback. Prompts must be written to stderr.
type ConfirmFunc func(ctx context.Context, prompt string) (bool, error)

// ProgressFunc emits a human-readable progress stage on stderr.
type ProgressFunc func(message string)

// StatusFunc displays an ephemeral status message during network queries and
// returns an idempotent cleanup function that clears it once finished.
type StatusFunc func(message string) func()

// UpdaterOption customizes an Updater instance (used for CLI wiring and tests).
type UpdaterOption func(*Updater)

// WithConfirmFunc sets the interactive confirmation callback.
func WithConfirmFunc(fn ConfirmFunc) UpdaterOption {
	return func(u *Updater) {
		u.confirmFn = fn
	}
}

// WithProgressFunc sets the progress callback invoked on stderr for high-signal
// mutation stages during binary verification, download, and installation.
func WithProgressFunc(fn ProgressFunc) UpdaterOption {
	return func(u *Updater) {
		u.progressFn = fn
	}
}

// WithStatusFunc sets the transient status callback invoked around network
// release discovery calls.
func WithStatusFunc(fn StatusFunc) UpdaterOption {
	return func(u *Updater) {
		u.statusFn = fn
	}
}

// WithVerboseFunc sets the verbose diagnostic callback invoked for granular
// download and extraction sub-steps.
func WithVerboseFunc(fn ProgressFunc) UpdaterOption {
	return func(u *Updater) {
		u.verboseFn = fn
	}
}

// WithExecutableInspector overrides executable discovery (used in tests).
func WithExecutableInspector(fn func(binaryName string) (ExecutableInfo, error)) UpdaterOption {
	return func(u *Updater) {
		u.inspectExeFn = fn
	}
}

// WithSmokeCheck overrides the staged-binary smoke-check callback (used in tests).
func WithSmokeCheck(fn SmokeCheckFunc) UpdaterOption {
	return func(u *Updater) {
		u.smokeCheckFn = fn
	}
}

// WithPlatform overrides runtime.GOOS and runtime.GOARCH for cross-platform
// asset selection and archive extraction tests.
func WithPlatform(goos, goarch string) UpdaterOption {
	return func(u *Updater) {
		if goos != "" {
			u.goos = goos
		}
		if goarch != "" {
			u.goarch = goarch
		}
	}
}

// CheckOptions configures Updater.Check.
type CheckOptions struct {
	TargetVersion      string
	IncludePreReleases bool
}

// ListVersionsOptions configures Updater.ListVersions.
type ListVersionsOptions struct {
	IncludePreReleases bool
}

// RunOptions configures Updater.Update.
type RunOptions struct {
	TargetVersion      string
	IncludePreReleases bool
	DryRun             bool
	SkipConfirm        bool
	Force              bool
}

// RollbackOptions configures Updater.Rollback.
type RollbackOptions struct {
	DryRun      bool
	SkipConfirm bool
	Force       bool
}

// CheckResult holds the structured output of 'update --check'.
type CheckResult struct {
	BinaryName        string         `json:"binaryName" yaml:"binaryName" doc:"CLI binary name" maxLength:"64" example:"scafctl"`
	CurrentVersion    string         `json:"currentVersion" yaml:"currentVersion" doc:"Currently installed version" maxLength:"128" example:"1.1.0"`
	LatestVersion     string         `json:"latestVersion" yaml:"latestVersion" doc:"Latest matching release version" maxLength:"128" example:"1.2.0"`
	UpdateAvailable   bool           `json:"updateAvailable" yaml:"updateAvailable" doc:"Whether a newer version is available"`
	NewerMajorVersion string         `json:"newerMajorVersion,omitempty" yaml:"newerMajorVersion,omitempty" doc:"Newest available release in a newer major version outside the default same-major range" maxLength:"128" example:"2.0.0"`
	Prerelease        bool           `json:"prerelease" yaml:"prerelease" doc:"Whether the resolved release is a pre-release"`
	PublishedAt       string         `json:"publishedAt,omitempty" yaml:"publishedAt,omitempty" doc:"Release publication date (RFC3339)" maxLength:"64" example:"2026-01-15T12:00:00Z"`
	ReleaseURL        string         `json:"releaseUrl,omitempty" yaml:"releaseUrl,omitempty" doc:"Browser URL for the release" maxLength:"1024" example:"https://github.com/oakwood-commons/scafctl/releases/tag/v1.2.0"`
	InstallPath       string         `json:"installPath,omitempty" yaml:"installPath,omitempty" doc:"Resolved filesystem path of the running binary" maxLength:"1024" example:"/usr/local/bin/scafctl"`
	PackageManager    PackageManager `json:"packageManager,omitempty" yaml:"packageManager,omitempty" doc:"Detected external package manager if any" maxLength:"32" example:"homebrew"`
	Remediation       string         `json:"remediation,omitempty" yaml:"remediation,omitempty" doc:"Recommended package-manager upgrade command when externally managed" maxLength:"512" example:"scafctl is installed via Homebrew; run 'brew upgrade oakwood-commons/tap/scafctl'"`
}

// VersionEntry represents a single row emitted by 'update --list'.
type VersionEntry struct {
	Version     string `json:"version" yaml:"version" doc:"Normalized semantic version" maxLength:"128" example:"1.2.0"`
	Tag         string `json:"tag" yaml:"tag" doc:"Git release tag" maxLength:"128" example:"v1.2.0"`
	Installed   bool   `json:"installed" yaml:"installed" doc:"Whether this version is currently installed"`
	Prerelease  bool   `json:"prerelease" yaml:"prerelease" doc:"Whether this release is a pre-release"`
	PublishedAt string `json:"publishedAt" yaml:"publishedAt" doc:"Publication date (YYYY-MM-DD)" maxLength:"32" example:"2026-01-15"`
	URL         string `json:"url,omitempty" yaml:"url,omitempty" doc:"Release URL" maxLength:"1024" example:"https://github.com/oakwood-commons/scafctl/releases/tag/v1.2.0"`
	Notes       string `json:"notes,omitempty" yaml:"notes,omitempty" doc:"Release notes markdown" maxLength:"65536" example:"Added self-update support"`
}

// Result holds the structured output of 'update', 'update --dry-run', and
// 'update --rollback'.
type Result struct {
	Status            Status           `json:"status" yaml:"status" doc:"Outcome of the update operation" maxLength:"32" example:"updated"`
	DryRun            bool             `json:"dryRun" yaml:"dryRun" doc:"Whether execution stopped before modifying disk"`
	BinaryName        string           `json:"binaryName" yaml:"binaryName" doc:"CLI binary name" maxLength:"64" example:"scafctl"`
	PreviousVersion   string           `json:"previousVersion" yaml:"previousVersion" doc:"Previously installed version" maxLength:"128" example:"1.1.0"`
	TargetVersion     string           `json:"targetVersion" yaml:"targetVersion" doc:"Target or restored version" maxLength:"128" example:"1.2.0"`
	NewerMajorVersion string           `json:"newerMajorVersion,omitempty" yaml:"newerMajorVersion,omitempty" doc:"Newest available release in a newer major version outside the default same-major range" maxLength:"128" example:"2.0.0"`
	InstallPath       string           `json:"installPath" yaml:"installPath" doc:"Resolved target executable path" maxLength:"1024" example:"/usr/local/bin/scafctl"`
	PackageManager    PackageManager   `json:"packageManager,omitempty" yaml:"packageManager,omitempty" doc:"Detected external package manager if any" maxLength:"32" example:"homebrew"`
	BackupPath        string           `json:"backupPath,omitempty" yaml:"backupPath,omitempty" doc:"Rollback backup path in XDG_DATA_HOME" maxLength:"1024" example:"/home/user/.local/share/scafctl/backups/scafctl-1.1.0-1700000000000"`
	AssetName         string           `json:"assetName,omitempty" yaml:"assetName,omitempty" doc:"Release archive filename" maxLength:"256" example:"scafctl_1.2.0_Darwin_arm64.tar.gz"`
	SHA256            string           `json:"sha256,omitempty" yaml:"sha256,omitempty" doc:"Verified archive SHA-256 digest" maxLength:"64" example:"e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"`
	VerificationMode  VerificationMode `json:"verificationMode,omitempty" yaml:"verificationMode,omitempty" doc:"Cryptographic verification mode applied" maxLength:"32" example:"sigstore-oidc"`
	ReleaseURL        string           `json:"releaseUrl,omitempty" yaml:"releaseUrl,omitempty" doc:"Browser URL for the release" maxLength:"1024" example:"https://github.com/oakwood-commons/scafctl/releases/tag/v1.2.0"`
	Message           string           `json:"message,omitempty" yaml:"message,omitempty" doc:"Human-readable status summary" maxLength:"512" example:"Updated scafctl from 1.1.0 to 1.2.0"`
}

// Updater coordinates release lookup, ownership pre-flight, Sigstore/SHA-256
// verification, safe archive extraction, rollback backups, and atomic binary
// replacement.
type Updater struct {
	cfg          *Config
	backend      Backend
	confirmFn    ConfirmFunc
	progressFn   ProgressFunc
	statusFn     StatusFunc
	verboseFn    ProgressFunc
	inspectExeFn func(binaryName string) (ExecutableInfo, error)
	smokeCheckFn SmokeCheckFunc
	goos         string
	goarch       string
}

// NewUpdater creates an Updater for cfg and optional customizations.
func NewUpdater(cfg *Config, opts ...UpdaterOption) (*Updater, error) {
	if cfg == nil {
		return nil, fmt.Errorf("update configuration is nil")
	}
	cloned := cfg.Clone()
	if cloned.BinaryName == "" {
		cloned.BinaryName = settings.CliBinaryName
	} else {
		cloned.BinaryName = settings.SanitizeBinaryName(cloned.BinaryName)
	}
	if cloned.MaxBackups <= 0 {
		cloned.MaxBackups = DefaultMaxBackups
	}

	backend := cloned.Backend
	if backend == nil {
		if cloned.GitHub == nil || cloned.GitHub.Owner == "" || cloned.GitHub.Repo == "" {
			return nil, fmt.Errorf("update configuration requires either Backend or GitHub Owner/Repo")
		}
		backend = NewGitHubBackend(*cloned.GitHub, cloned.BinaryName)
	}

	u := &Updater{
		cfg:          cloned,
		backend:      backend,
		inspectExeFn: InspectExecutable,
		smokeCheckFn: DefaultSmokeCheck,
		goos:         runtime.GOOS,
		goarch:       runtime.GOARCH,
	}
	for _, opt := range opts {
		opt(u)
	}
	return u, nil
}

func (u *Updater) effectiveIncludePre(flagPreRelease bool) bool {
	return flagPreRelease || u.cfg.IncludePreReleases || IsPreReleaseVersion(u.cfg.CurrentVersion)
}

func (u *Updater) projectName() string {
	if u.cfg.GitHub != nil && u.cfg.GitHub.ProjectName != "" {
		return u.cfg.GitHub.ProjectName
	}
	if u.cfg.GitHub != nil && u.cfg.GitHub.Repo != "" {
		return u.cfg.GitHub.Repo
	}
	return u.cfg.BinaryName
}

func (u *Updater) emitProgress(msg string) {
	if u.progressFn != nil {
		u.progressFn(msg)
	}
}

type transientStopCtxKey struct{}

func withTransientStop(ctx context.Context, stop func()) context.Context {
	if stop == nil {
		return ctx
	}
	return context.WithValue(ctx, transientStopCtxKey{}, stop)
}

func clearTransientStatus(ctx context.Context) {
	if ctx == nil {
		return
	}
	if stop, ok := ctx.Value(transientStopCtxKey{}).(func()); ok && stop != nil {
		stop()
	}
}

func (u *Updater) emitStatus(msg string) func() {
	if u.statusFn != nil {
		if stop := u.statusFn(msg); stop != nil {
			var once sync.Once
			return func() {
				once.Do(stop)
			}
		}
	}
	return func() {}
}

func (u *Updater) emitVerbose(msg string) {
	if u.verboseFn != nil {
		u.verboseFn(msg)
	}
}

// LatestVersionNonInteractive performs a fast, bounded, non-interactive latest
// version lookup suitable for 'scafctl version' (and embedded '<bin> version').
func LatestVersionNonInteractive(ctx context.Context, cfg *Config, ghOpts ...GitHubOption) (string, error) {
	if cfg == nil || cfg.Disabled {
		return "", fmt.Errorf("update check is disabled")
	}
	cloned := cfg.Clone()
	if cloned.Backend == nil && cloned.GitHub != nil {
		cloned.Backend = NewGitHubBackend(*cloned.GitHub, cloned.BinaryName, ghOpts...)
	} else if ghBackend, ok := cloned.Backend.(*GitHubBackend); ok && ghBackend != nil && len(ghOpts) > 0 {
		cloned.Backend = ghBackend.cloneWithOptions(ghOpts...)
	}
	u, err := NewUpdater(cloned)
	if err != nil {
		return "", err
	}

	checkCtx, cancel := context.WithTimeout(ctx, DefaultVersionCheckTimeout)
	defer cancel()

	resolved, err := u.resolveTargetRelease(checkCtx, "", u.effectiveIncludePre(false), false)
	if err != nil {
		return "", err
	}
	return NormalizeVersion(resolved.release.Version), nil
}

// Check resolves the latest matching release without downloading or modifying
// disk.
func (u *Updater) Check(ctx context.Context, opts CheckOptions) (*CheckResult, error) {
	stopStatus := u.emitStatus(fmt.Sprintf("Checking releases for %s...", u.cfg.BinaryName))
	defer stopStatus()
	resolved, err := u.resolveTargetRelease(
		withTransientStop(ctx, stopStatus),
		opts.TargetVersion,
		u.effectiveIncludePre(opts.IncludePreReleases),
		true,
	)
	stopStatus()
	if err != nil {
		return nil, err
	}
	rel := resolved.release

	res := &CheckResult{
		BinaryName:        u.cfg.BinaryName,
		CurrentVersion:    u.cfg.CurrentVersion,
		LatestVersion:     NormalizeVersion(rel.Version),
		UpdateAvailable:   isNewerVersion(u.cfg.CurrentVersion, rel.Version),
		NewerMajorVersion: resolved.newerMajorVersion,
		Prerelease:        rel.Prerelease,
		ReleaseURL:        rel.HTMLURL,
	}
	if !rel.PublishedAt.IsZero() {
		res.PublishedAt = rel.PublishedAt.UTC().Format(time.RFC3339)
	}
	if exeInfo, exeErr := u.inspectExeFn(u.cfg.BinaryName); exeErr == nil {
		res.InstallPath = exeInfo.ResolvedPath
		res.PackageManager = exeInfo.PackageManager
		res.Remediation = exeInfo.Remediation
	}
	return res, nil
}

// ListVersions returns available releases matching any configured constraint,
// always returning a non-nil slice so structured output serializes empty lists
// as '[]' rather than 'null'.
func (u *Updater) ListVersions(ctx context.Context, opts ListVersionsOptions) ([]VersionEntry, error) {
	stopStatus := u.emitStatus(fmt.Sprintf("Checking releases for %s...", u.cfg.BinaryName))
	defer stopStatus()
	releases, err := u.backend.ListReleases(withTransientStop(ctx, stopStatus), ListOptions{
		VersionConstraint:    u.cfg.VersionConstraint,
		IncludePreReleases:   u.effectiveIncludePre(opts.IncludePreReleases),
		AllowInteractiveAuth: true,
	})
	stopStatus()
	if err != nil {
		return nil, err
	}

	normCurrent := NormalizeVersion(u.cfg.CurrentVersion)
	rows := make([]VersionEntry, 0, len(releases))
	for _, r := range releases {
		normVer := NormalizeVersion(r.Version)
		pub := ""
		if !r.PublishedAt.IsZero() {
			pub = r.PublishedAt.UTC().Format("2006-01-02")
		}
		rows = append(rows, VersionEntry{
			Version:     normVer,
			Tag:         r.Tag,
			Installed:   normCurrent != "" && normCurrent == normVer,
			Prerelease:  r.Prerelease,
			PublishedAt: pub,
			URL:         r.HTMLURL,
			Notes:       strings.TrimSpace(r.Body),
		})
	}
	return rows, nil
}

// Update executes pre-flight ownership and permission checks, downloads and
// verifies the target release, backs up the existing executable, and performs
// an atomic in-place replacement.
func (u *Updater) Update(ctx context.Context, opts RunOptions) (*Result, error) {
	cleanupPlatformStaleArtifacts()

	// 1. Inspect executable symlinks & external package-manager ownership first,
	// and snapshot the resolved target file identity so we can detect concurrent
	// updates after acquiring the install lock.
	exeInfo, err := u.inspectExeFn(u.cfg.BinaryName)
	if err != nil {
		return nil, err
	}
	preLockStat, preLockStatErr := os.Stat(exeInfo.ResolvedPath)
	if exeInfo.PackageManager != PackageManagerNone && !opts.Force {
		return nil, &ExternalManagerError{
			Manager:     exeInfo.PackageManager,
			BinaryName:  u.cfg.BinaryName,
			ResolvedExe: exeInfo.ResolvedPath,
			Remediation: exeInfo.Remediation,
		}
	}

	// 2. Resolve target release.
	stopStatus := u.emitStatus(fmt.Sprintf("Checking releases for %s...", u.cfg.BinaryName))
	resolved, err := u.resolveTargetRelease(
		withTransientStop(ctx, stopStatus),
		opts.TargetVersion,
		u.effectiveIncludePre(opts.IncludePreReleases),
		true,
	)
	stopStatus()
	if err != nil {
		return nil, err
	}
	rel := resolved.release

	targetVer := NormalizeVersion(rel.Version)
	cmp := compareVersions(u.cfg.CurrentVersion, targetVer)
	if cmp == 0 && !opts.Force {
		return &Result{
			Status:            StatusUpToDate,
			DryRun:            opts.DryRun,
			BinaryName:        u.cfg.BinaryName,
			PreviousVersion:   u.cfg.CurrentVersion,
			TargetVersion:     targetVer,
			NewerMajorVersion: resolved.newerMajorVersion,
			InstallPath:       exeInfo.ResolvedPath,
			PackageManager:    exeInfo.PackageManager,
			ReleaseURL:        rel.HTMLURL,
			Message:           fmt.Sprintf("%s %s is already up to date", u.cfg.BinaryName, targetVer),
		}, nil
	}
	if resolved.synthesized {
		invPrefix := settings.InvocationPrefix(u.cfg.BinaryName, settings.CommandPrefixFromContext(ctx))
		return nil, fmt.Errorf(
			"%w in current major version for %s %s (v%s is available -- run '%s update --version %s' to upgrade across major versions)",
			ErrNoMatchingRelease, u.cfg.BinaryName, targetVer, resolved.newerMajorVersion, invPrefix, resolved.newerMajorVersion,
		)
	}
	if cmp < 0 && strings.TrimSpace(opts.TargetVersion) == "" && !opts.Force {
		return nil, &DowngradeError{
			BinaryName:     u.cfg.BinaryName,
			CurrentVersion: u.cfg.CurrentVersion,
			TargetVersion:  targetVer,
		}
	}
	crossMajor := isCrossMajorUpgrade(u.cfg.CurrentVersion, targetVer)

	// 3. Locate required release assets for the target OS/arch before downloading.
	proj := u.projectName()
	archiveAsset, ok := FindAsset(rel.Assets, ExpectedArchiveNames(proj, targetVer, u.goos, u.goarch))
	if !ok {
		return nil, fmt.Errorf("release %s does not include a binary archive for %s/%s", rel.Tag, u.goos, u.goarch)
	}
	checksumAsset, ok := FindAsset(rel.Assets, ExpectedChecksumNames(proj, targetVer))
	if !ok {
		return nil, fmt.Errorf("release %s does not include a SHA256SUMS manifest", rel.Tag)
	}

	var bundleAsset *Asset
	plannedMode := VerificationModeChecksum
	if u.cfg.Sigstore != nil {
		bAsset, foundBundle := FindAsset(rel.Assets, ExpectedBundleNames(checksumAsset.Name))
		if !foundBundle {
			return nil, fmt.Errorf("release %s is missing required Sigstore bundle %q", rel.Tag, checksumAsset.Name+".bundle")
		}
		bundleAsset = bAsset
		if len(u.cfg.Sigstore.PublicKeyPEM) > 0 {
			plannedMode = VerificationModeSigstoreKey
		} else {
			plannedMode = VerificationModeSigstoreOIDC
		}
	}

	// 4. Writable-directory and disk-space pre-flight.
	requiredSpace := DefaultMinDiskSpaceBytes
	if archiveAsset.Size > 0 && uint64(archiveAsset.Size)*3 > requiredSpace {
		requiredSpace = uint64(archiveAsset.Size) * 3
	}
	if err := CheckWritableAndSpace(
		exeInfo.TargetDir,
		SessionsBaseDirFor(u.cfg.BinaryName),
		BackupsDirFor(u.cfg.BinaryName),
		u.cfg.BinaryName,
		requiredSpace,
		opts.DryRun,
	); err != nil {
		return nil, err
	}

	if opts.DryRun {
		return &Result{
			Status:            StatusDryRun,
			DryRun:            true,
			BinaryName:        u.cfg.BinaryName,
			PreviousVersion:   u.cfg.CurrentVersion,
			TargetVersion:     targetVer,
			NewerMajorVersion: resolved.newerMajorVersion,
			InstallPath:       exeInfo.ResolvedPath,
			PackageManager:    exeInfo.PackageManager,
			AssetName:         archiveAsset.Name,
			VerificationMode:  plannedMode,
			ReleaseURL:        rel.HTMLURL,
			Message:           formatDryRunMessage(u.cfg.BinaryName, u.cfg.CurrentVersion, targetVer, exeInfo.ResolvedPath, cmp, crossMajor),
		}, nil
	}

	// 5. Interactive confirmation prompt (written strictly to stderr by ConfirmFunc).
	if !opts.SkipConfirm && u.confirmFn != nil {
		prompt := formatConfirmPrompt(u.cfg.BinaryName, u.cfg.CurrentVersion, targetVer, exeInfo.ResolvedPath, cmp, crossMajor)
		confirmed, confirmErr := u.confirmFn(ctx, prompt)
		if confirmErr != nil {
			return nil, confirmErr
		}
		if !confirmed {
			cancelMsg := "Update cancelled"
			if cmp < 0 {
				cancelMsg = "Downgrade cancelled"
			}
			return &Result{
				Status:            StatusCancelled,
				BinaryName:        u.cfg.BinaryName,
				PreviousVersion:   u.cfg.CurrentVersion,
				TargetVersion:     targetVer,
				NewerMajorVersion: resolved.newerMajorVersion,
				InstallPath:       exeInfo.ResolvedPath,
				PackageManager:    exeInfo.PackageManager,
				Message:           cancelMsg,
			}, nil
		}
	}

	// 6. Download release checksums, Sigstore bundle (if configured), and archive into an XDG session dir.
	sessionDir, err := createUpdateSessionDir(u.cfg.BinaryName)
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.RemoveAll(sessionDir) }()

	u.emitProgress("Verifying release authenticity...")
	u.emitVerbose(fmt.Sprintf("Downloading %s...", checksumAsset.Name))
	var checksumBuf bytes.Buffer
	if err := u.backend.Download(ctx, *checksumAsset, &checksumBuf); err != nil {
		return nil, fmt.Errorf("downloading checksums %s: %w", checksumAsset.Name, err)
	}
	checksumBytes := checksumBuf.Bytes()

	var bundleBytes []byte
	if bundleAsset != nil {
		u.emitVerbose(fmt.Sprintf("Downloading %s...", bundleAsset.Name))
		var bundleBuf bytes.Buffer
		if err := u.backend.Download(ctx, *bundleAsset, &bundleBuf); err != nil {
			return nil, fmt.Errorf("downloading Sigstore bundle %s: %w", bundleAsset.Name, err)
		}
		bundleBytes = bundleBuf.Bytes()
	}

	// Verify Sigstore bundle over SHA256SUMS BEFORE downloading/extracting the large binary archive!
	verifiedMode, err := VerifySigstoreBundle(ctx, u.cfg.Sigstore, u.cfg.BinaryName, rel.Tag, targetVer, checksumBytes, bundleBytes)
	if err != nil {
		return nil, err
	}

	archivePath := filepath.Join(sessionDir, filepath.Base(archiveAsset.Name))
	archiveFile, err := os.OpenFile(archivePath, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0o600) //nolint:gosec // controlled session directory path
	if err != nil {
		return nil, fmt.Errorf("creating staged archive file: %w", err)
	}
	u.emitProgress(fmt.Sprintf("Downloading %s...", archiveAsset.Name))
	if dlErr := u.backend.Download(ctx, *archiveAsset, archiveFile); dlErr != nil {
		_ = archiveFile.Close()
		return nil, dlErr
	}
	if err := archiveFile.Sync(); err != nil {
		_ = archiveFile.Close()
		return nil, fmt.Errorf("syncing downloaded archive: %w", err)
	}
	if err := archiveFile.Close(); err != nil {
		return nil, fmt.Errorf("closing downloaded archive: %w", err)
	}

	// 7. Verify archive SHA-256 digest BEFORE extraction.
	verifiedDigest, err := VerifyFileSHA256(archivePath, archiveAsset.Name, checksumBytes)
	if err != nil {
		return nil, err
	}

	// 8. Extract binary safely inside sessionDir/extracted.
	u.emitVerbose("Extracting and validating binary...")
	candidateNames := []string{u.cfg.BinaryName}
	if proj != "" && !strings.EqualFold(proj, u.cfg.BinaryName) {
		candidateNames = append(candidateNames, proj)
	}
	extractedBinPath, err := ExtractBinary(archivePath, filepath.Join(sessionDir, "extracted"), ExtractOptions{
		MaxBytes:    DefaultMaxExtractBytes,
		MaxEntries:  DefaultMaxArchiveEntries,
		BinaryNames: candidateNames,
		TargetOS:    u.goos,
	})
	if err != nil {
		return nil, err
	}

	// 9. Acquire an exclusive install lock across backup staging, executable
	// replacement, and backup index commit so concurrent updates/rollbacks
	// cannot race on shared staging files or backup history.
	releaseLock, lockErr := acquireInstallLock(ctx, exeInfo.ResolvedPath, false)
	if lockErr != nil {
		return nil, fmt.Errorf("acquiring install lock for %s: %w", exeInfo.ResolvedPath, lockErr)
	}
	defer releaseLock()

	if !opts.Force {
		lockedExeInfo, reErr := u.inspectExeFn(u.cfg.BinaryName)
		if reErr != nil {
			return nil, reErr
		}
		postLockStat, postLockStatErr := os.Stat(lockedExeInfo.ResolvedPath)
		if lockedExeInfo.ResolvedPath != exeInfo.ResolvedPath ||
			(preLockStatErr == nil && (postLockStatErr != nil || !sameInstalledFile(preLockStat, postLockStat))) {
			return nil, fmt.Errorf(
				"installed %s executable at %s changed while downloading %s; re-run '%s update' to verify the current version",
				u.cfg.BinaryName,
				exeInfo.ResolvedPath,
				targetVer,
				u.cfg.BinaryName,
			)
		}
	}

	backupEntry, err := StageBackup(u.cfg.BinaryName, exeInfo.ResolvedPath, u.cfg.CurrentVersion, targetVer)
	if err != nil {
		return nil, err
	}

	u.emitProgress(fmt.Sprintf("Installing %s %s to %s...", u.cfg.BinaryName, targetVer, exeInfo.ResolvedPath))
	if err := replaceExecutable(ctx, extractedBinPath, exeInfo.ResolvedPath, backupEntry.BackupPath, u.smokeCheckFn); err != nil {
		if errors.Is(err, ErrRecoveryFailed) {
			if commitErr := CommitBackupContext(ctx, u.cfg.BinaryName, backupEntry, u.cfg.MaxBackups); commitErr != nil {
				return nil, fmt.Errorf("%w (backup copy preserved at %s; indexing failed: %w)", err, backupEntry.BackupPath, commitErr)
			}
			return nil, fmt.Errorf("%w (backup copy indexed at %s)", err, backupEntry.BackupPath)
		}
		_ = os.Remove(backupEntry.BackupPath)
		return nil, err
	}
	if err := CommitBackupContext(ctx, u.cfg.BinaryName, backupEntry, u.cfg.MaxBackups); err != nil {
		return nil, fmt.Errorf("updated %s to %s at %s, but failed to record rollback index (backup copy preserved at %s): %w",
			u.cfg.BinaryName, targetVer, exeInfo.ResolvedPath, backupEntry.BackupPath, err)
	}

	doneMsg := fmt.Sprintf("Updated %s from %s to %s", u.cfg.BinaryName, u.cfg.CurrentVersion, targetVer)
	if cmp < 0 {
		doneMsg = fmt.Sprintf("Downgraded %s from %s to %s", u.cfg.BinaryName, u.cfg.CurrentVersion, targetVer)
	}

	return &Result{
		Status:            StatusUpdated,
		BinaryName:        u.cfg.BinaryName,
		PreviousVersion:   u.cfg.CurrentVersion,
		TargetVersion:     targetVer,
		NewerMajorVersion: resolved.newerMajorVersion,
		InstallPath:       exeInfo.ResolvedPath,
		PackageManager:    exeInfo.PackageManager,
		BackupPath:        backupEntry.BackupPath,
		AssetName:         archiveAsset.Name,
		SHA256:            verifiedDigest,
		VerificationMode:  verifiedMode,
		ReleaseURL:        rel.HTMLURL,
		Message:           doneMsg,
	}, nil
}

// Rollback restores the most recent binary backup recorded in
// XDG_DATA_HOME/<binary>/backups/.
func (u *Updater) Rollback(ctx context.Context, opts RollbackOptions) (*Result, error) {
	exeInfo, err := u.inspectExeFn(u.cfg.BinaryName)
	if err != nil {
		return nil, err
	}
	if exeInfo.PackageManager != PackageManagerNone && !opts.Force {
		return nil, &ExternalManagerError{
			Manager:     exeInfo.PackageManager,
			BinaryName:  u.cfg.BinaryName,
			ResolvedExe: exeInfo.ResolvedPath,
			Remediation: exeInfo.Remediation,
		}
	}

	backup, err := LoadLatestBackupForTarget(u.cfg.BinaryName, exeInfo.ResolvedPath)
	if err != nil {
		return nil, err
	}

	if err := CheckWritableAndSpace(exeInfo.TargetDir, "", BackupsDirFor(u.cfg.BinaryName), u.cfg.BinaryName, DefaultMinDiskSpaceBytes, opts.DryRun); err != nil {
		return nil, err
	}

	if opts.DryRun {
		return &Result{
			Status:          StatusDryRun,
			DryRun:          true,
			BinaryName:      u.cfg.BinaryName,
			PreviousVersion: u.cfg.CurrentVersion,
			TargetVersion:   backup.PreviousVersion,
			InstallPath:     exeInfo.ResolvedPath,
			PackageManager:  exeInfo.PackageManager,
			BackupPath:      backup.BackupPath,
			Message:         fmt.Sprintf("[dry-run] Would roll back %s from %s to %s (%s)", u.cfg.BinaryName, u.cfg.CurrentVersion, backup.PreviousVersion, backup.BackupPath),
		}, nil
	}

	confirmedSelection := false
	selectedBackupPath := backup.BackupPath
	selectedVersion := backup.PreviousVersion
	if !opts.SkipConfirm && u.confirmFn != nil {
		confirmedSelection = true
		prompt := fmt.Sprintf("Roll back %s from %s to %s (%s)?", u.cfg.BinaryName, u.cfg.CurrentVersion, backup.PreviousVersion, exeInfo.ResolvedPath)
		confirmed, confirmErr := u.confirmFn(ctx, prompt)
		if confirmErr != nil {
			return nil, confirmErr
		}
		if !confirmed {
			return &Result{
				Status:          StatusCancelled,
				BinaryName:      u.cfg.BinaryName,
				PreviousVersion: u.cfg.CurrentVersion,
				TargetVersion:   backup.PreviousVersion,
				InstallPath:     exeInfo.ResolvedPath,
				PackageManager:  exeInfo.PackageManager,
				BackupPath:      backup.BackupPath,
				Message:         "Rollback cancelled",
			}, nil
		}
	}

	releaseLock, lockErr := acquireInstallLock(ctx, exeInfo.ResolvedPath, false)
	if lockErr != nil {
		return nil, fmt.Errorf("acquiring install lock for %s: %w", exeInfo.ResolvedPath, lockErr)
	}
	defer releaseLock()

	// Re-load the latest backup under the exclusive lock and verify that a
	// concurrent rollback or update did not swap out the user-approved backup
	// while the confirmation prompt was open.
	latestBackup, err := LoadLatestBackupForTarget(u.cfg.BinaryName, exeInfo.ResolvedPath)
	if err != nil {
		return nil, err
	}
	if confirmedSelection && latestBackup.BackupPath != selectedBackupPath {
		return nil, fmt.Errorf("rollback target changed while awaiting confirmation (approved %s, now %s); re-run '%s update --rollback' to confirm",
			selectedVersion, latestBackup.PreviousVersion, u.cfg.BinaryName)
	}
	backup = latestBackup

	if err := replaceExecutable(ctx, backup.BackupPath, exeInfo.ResolvedPath, "", u.smokeCheckFn); err != nil {
		return nil, fmt.Errorf("rolling back %s: %w", u.cfg.BinaryName, err)
	}
	if err := RemoveBackupEntryContext(ctx, u.cfg.BinaryName, backup.BackupPath); err != nil {
		return nil, fmt.Errorf("rolled back %s to %s at %s, but failed to update backup index: %w",
			u.cfg.BinaryName, backup.PreviousVersion, exeInfo.ResolvedPath, err)
	}

	return &Result{
		Status:          StatusRolledBack,
		BinaryName:      u.cfg.BinaryName,
		PreviousVersion: u.cfg.CurrentVersion,
		TargetVersion:   backup.PreviousVersion,
		InstallPath:     exeInfo.ResolvedPath,
		PackageManager:  exeInfo.PackageManager,
		BackupPath:      backup.BackupPath,
		Message:         fmt.Sprintf("Rolled back %s from %s to %s", u.cfg.BinaryName, u.cfg.CurrentVersion, backup.PreviousVersion),
	}, nil
}

// compareVersions compares targetVer against currentVer:
//   - returns  1 when targetVer > currentVer (or currentVer is a non-semver placeholder such as "dev")
//   - returns  0 when targetVer == currentVer
//   - returns -1 when targetVer < currentVer
func compareVersions(currentVer, targetVer string) int {
	normCur := NormalizeVersion(currentVer)
	normTgt := NormalizeVersion(targetVer)
	if normCur == normTgt {
		return 0
	}
	if normCur == "" || normCur == "dev" || normCur == "unknown" || normCur == "0.0.0-nightly" {
		return 1
	}
	curSV, curErr := semver.NewVersion(normCur)
	tgtSV, tgtErr := semver.NewVersion(normTgt)
	if curErr != nil || tgtErr != nil {
		// Distinct non-semver versions (for example custom snapshot builds) treat the
		// target release as installable.
		return 1
	}
	return tgtSV.Compare(curSV)
}

func isNewerVersion(currentVer, latestVer string) bool {
	return compareVersions(currentVer, latestVer) > 0
}

type resolvedRelease struct {
	release           *Release
	newerMajorVersion string
	synthesized       bool
}

func parseCurrentMajor(currentVersion string) (uint64, string, bool) {
	norm := NormalizeVersion(currentVersion)
	if norm == "" ||
		strings.EqualFold(norm, "dev") ||
		strings.EqualFold(norm, "unknown") ||
		strings.EqualFold(norm, "0.0.0-nightly") {
		return 0, "", false
	}
	sv, err := semver.NewVersion(norm)
	if err != nil {
		return 0, "", false
	}
	return sv.Major(), norm, true
}

// defaultSameMajorConstraint returns a semver range that bounds automatic
// release discovery to the same major version as currentVersion.
//
// For 0.x releases, returns "< 1.0.0-0". For major version M >= 1, returns
// ">= M.0.0-0, < (M+1).0.0-0". Returns "" (unconstrained) when currentVersion
// is empty, a synthetic local development placeholder ("dev", "unknown",
// "0.0.0-nightly"), or not a valid semantic version.
func defaultSameMajorConstraint(currentVersion string) string {
	major, _, ok := parseCurrentMajor(currentVersion)
	if !ok {
		return ""
	}
	if major == 0 {
		return "< 1.0.0-0"
	}
	return fmt.Sprintf(">= %d.0.0-0, < %d.0.0-0", major, major+1)
}

func (u *Updater) resolveTargetRelease(
	ctx context.Context,
	targetVersion string,
	includePre bool,
	allowInteractiveAuth bool,
) (*resolvedRelease, error) {
	if trimmed := strings.TrimSpace(targetVersion); trimmed != "" {
		rel, err := u.backend.Latest(ctx, ResolveOptions{
			TargetVersion:        trimmed,
			VersionConstraint:    "",
			IncludePreReleases:   true,
			AllowInteractiveAuth: allowInteractiveAuth,
		})
		if err != nil {
			return nil, err
		}
		return &resolvedRelease{release: rel}, nil
	}

	if explicit := strings.TrimSpace(u.cfg.VersionConstraint); explicit != "" {
		rel, err := u.backend.Latest(ctx, ResolveOptions{
			VersionConstraint:    explicit,
			IncludePreReleases:   includePre,
			AllowInteractiveAuth: allowInteractiveAuth,
		})
		if err != nil {
			return nil, err
		}
		return &resolvedRelease{release: rel}, nil
	}

	curMajor, curNorm, hasMajor := parseCurrentMajor(u.cfg.CurrentVersion)
	sameMajorConstraint := defaultSameMajorConstraint(u.cfg.CurrentVersion)

	// When pre-release tracking is enabled on GitHubBackend, Latest always reads
	// paginated /releases; fetch once and derive both the same-major target and
	// any newer-major notice without issuing a duplicate discovery scan.
	if includePre && hasMajor && sameMajorConstraint != "" {
		if ghBackend, ok := u.backend.(*GitHubBackend); ok {
			return resolveGitHubSameMajorSinglePass(ctx, ghBackend, curMajor, curNorm, sameMajorConstraint, allowInteractiveAuth)
		}
	}

	rel, err := u.backend.Latest(ctx, ResolveOptions{
		IncludePreReleases:   includePre,
		AllowInteractiveAuth: allowInteractiveAuth,
	})
	if err != nil {
		return nil, err
	}
	if !hasMajor || sameMajorConstraint == "" {
		return &resolvedRelease{release: rel}, nil
	}

	constraint, err := semver.NewConstraint(sameMajorConstraint)
	if err != nil {
		return nil, fmt.Errorf("invalid same-major constraint %q: %w", sameMajorConstraint, err)
	}
	constraint.IncludePrerelease = true

	var isNewerMajor bool
	var newerMajor string
	relSV, relNorm, relOK := releaseVersion(rel)
	if relOK {
		if constraint.Check(relSV) {
			return &resolvedRelease{release: rel}, nil
		}
		if relSV.Major() > curMajor {
			isNewerMajor = true
			newerMajor = relNorm
		}
	}

	sameRel, sameErr := u.backend.Latest(ctx, ResolveOptions{
		VersionConstraint:    sameMajorConstraint,
		IncludePreReleases:   includePre,
		AllowInteractiveAuth: allowInteractiveAuth,
	})
	if sameErr == nil {
		if sameSV, _, sameOK := releaseVersion(sameRel); sameOK && constraint.Check(sameSV) {
			return &resolvedRelease{
				release:           sameRel,
				newerMajorVersion: newerMajor,
			}, nil
		}
		// Custom backend ignored VersionConstraint; treat as no matching same-major release.
		sameErr = ErrNoMatchingRelease
	}

	if !isNoMatchingReleaseError(sameErr) {
		return nil, sameErr
	}

	if !relOK {
		label := rel.Tag
		if label == "" {
			label = relNorm
		}
		invPrefix := settings.InvocationPrefix(u.cfg.BinaryName, settings.CommandPrefixFromContext(ctx))
		return nil, fmt.Errorf("could not parse latest release version %q as semantic version; run '%s update --version %s' to install it explicitly", label, invPrefix, label)
	}

	if !isNewerMajor {
		return &resolvedRelease{release: rel}, nil
	}

	return &resolvedRelease{
		release: &Release{
			Tag:        "v" + curNorm,
			Version:    curNorm,
			Prerelease: IsPreReleaseVersion(curNorm),
		},
		newerMajorVersion: newerMajor,
		synthesized:       true,
	}, nil
}

func resolveGitHubSameMajorSinglePass(
	ctx context.Context,
	ghBackend *GitHubBackend,
	curMajor uint64,
	curNorm string,
	sameMajorConstraint string,
	allowInteractiveAuth bool,
) (*resolvedRelease, error) {
	allSorted, matched, scanned, truncated, err := ghBackend.listReleasesForLatest(ctx, sameMajorConstraint, true, allowInteractiveAuth)
	if err != nil {
		return nil, err
	}
	if truncated {
		return nil, fmt.Errorf("pagination limit reached after scanning %d GitHub releases in %s/%s for constraint %q", scanned, ghBackend.cfg.Owner, ghBackend.cfg.Repo, sameMajorConstraint)
	}

	var newerMajor string
	if len(allSorted) > 0 {
		if topSV, topNorm, ok := releaseVersion(&allSorted[0]); ok && topSV.Major() > curMajor {
			newerMajor = topNorm
		}
	}

	if len(matched) > 0 {
		rel := matched[0]
		return &resolvedRelease{
			release:           &rel,
			newerMajorVersion: newerMajor,
		}, nil
	}
	if len(allSorted) == 0 {
		return nil, fmt.Errorf("%w: no releases found in %s/%s", ErrNoMatchingRelease, ghBackend.cfg.Owner, ghBackend.cfg.Repo)
	}
	if newerMajor == "" {
		rel := allSorted[0]
		return &resolvedRelease{release: &rel}, nil
	}
	return &resolvedRelease{
		release: &Release{
			Tag:        "v" + curNorm,
			Version:    curNorm,
			Prerelease: IsPreReleaseVersion(curNorm),
		},
		newerMajorVersion: newerMajor,
		synthesized:       true,
	}, nil
}

func releaseVersion(rel *Release) (*semver.Version, string, bool) {
	if rel == nil {
		return nil, "", false
	}
	norm := NormalizeVersion(rel.Version)
	if norm == "" {
		norm = NormalizeVersion(rel.Tag)
	}
	if norm == "" {
		return nil, "", false
	}
	sv, err := semver.NewVersion(norm)
	if err != nil {
		return nil, norm, false
	}
	return sv, norm, true
}

func isNoMatchingReleaseError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, ErrNoMatchingRelease) {
		return true
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, ErrAuthRequired) {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "no releases") || strings.Contains(msg, "no matching release")
}

func isCrossMajorUpgrade(currentVer, targetVer string) bool {
	normCur := NormalizeVersion(currentVer)
	if normCur == "" ||
		strings.EqualFold(normCur, "dev") ||
		strings.EqualFold(normCur, "unknown") ||
		strings.EqualFold(normCur, "0.0.0-nightly") {
		return false
	}
	curSV, curErr := semver.NewVersion(normCur)
	tgtSV, tgtErr := semver.NewVersion(NormalizeVersion(targetVer))
	if curErr != nil || tgtErr != nil {
		return false
	}
	return tgtSV.Compare(curSV) > 0 && tgtSV.Major() > curSV.Major()
}

func formatConfirmPrompt(binaryName, currentVer, targetVer, installPath string, cmp int, crossMajor bool) string {
	switch {
	case cmp < 0:
		return fmt.Sprintf("Downgrade %s from %s to %s (%s)?", binaryName, currentVer, targetVer, installPath)
	case crossMajor:
		return fmt.Sprintf("Upgrade %s across major version from %s to %s (%s)?", binaryName, currentVer, targetVer, installPath)
	default:
		return fmt.Sprintf("Update %s from %s to %s (%s)?", binaryName, currentVer, targetVer, installPath)
	}
}

func formatDryRunMessage(binaryName, currentVer, targetVer, installPath string, cmp int, crossMajor bool) string {
	switch {
	case cmp < 0:
		return fmt.Sprintf("[dry-run] Would downgrade %s from %s to %s at %s", binaryName, currentVer, targetVer, installPath)
	case crossMajor:
		return fmt.Sprintf("[dry-run] Would upgrade %s across major version from %s to %s at %s", binaryName, currentVer, targetVer, installPath)
	default:
		return fmt.Sprintf("[dry-run] Would update %s from %s to %s at %s", binaryName, currentVer, targetVer, installPath)
	}
}

func sameInstalledFile(before, after os.FileInfo) bool {
	if before == nil || after == nil {
		return false
	}
	return os.SameFile(before, after) &&
		before.Size() == after.Size() &&
		before.ModTime().Equal(after.ModTime())
}
