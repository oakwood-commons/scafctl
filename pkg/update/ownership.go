// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package update

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/oakwood-commons/scafctl/pkg/settings"
)

// PackageManager identifies an external package manager or build cache that owns
// the currently running executable.
type PackageManager string

const (
	// PackageManagerNone indicates a standalone user-managed executable.
	PackageManagerNone PackageManager = ""
	// PackageManagerHomebrew indicates a Homebrew Cellar or Cask installation.
	PackageManagerHomebrew PackageManager = "homebrew"
	// PackageManagerWinget indicates a Windows Package Manager (Winget/MSIX) installation.
	PackageManagerWinget PackageManager = "winget"
	// PackageManagerNix indicates a Nix store installation.
	PackageManagerNix PackageManager = "nix"
	// PackageManagerSnap indicates an Ubuntu Snap installation.
	PackageManagerSnap PackageManager = "snap"
	// PackageManagerGoRun indicates a temporary 'go run' build-cache executable.
	PackageManagerGoRun PackageManager = "go-run"
)

// Sentinel and structured errors returned by update pre-flight and execution.
var (
	// ErrNoBackupAvailable is returned by Rollback when no backup binary exists
	// in XDG_DATA_HOME/<binary>/backups/.
	ErrNoBackupAvailable = errors.New("no previous binary backup found for rollback")

	// ErrAuthRequired is returned when a release repository requires
	// authentication and no credentials could be obtained.
	ErrAuthRequired = errors.New("authentication required to access release repository")

	// ErrNoMatchingRelease is returned when a backend finds no published release
	// satisfying the requested constraint or pre-release filter.
	ErrNoMatchingRelease = errors.New("no matching release found")
)

// ExternalManagerError reports that the running binary is managed by an
// external package manager (or 'go run') and should not be mutated in place
// without --force.
type ExternalManagerError struct {
	Manager     PackageManager
	BinaryName  string
	ResolvedExe string
	Remediation string
}

// Error implements the error interface.
func (e *ExternalManagerError) Error() string {
	if e.Remediation != "" {
		return e.Remediation
	}
	return fmt.Sprintf("%s at %s is managed by %s (pass --force to overwrite in place)", e.BinaryName, e.ResolvedExe, e.Manager)
}

// DowngradeError reports that an implicit update resolved to a release older
// than the currently installed version and --force was not specified. Explicit
// --version targets bypass this guard.
type DowngradeError struct {
	BinaryName     string
	CurrentVersion string
	TargetVersion  string
}

// Error implements the error interface.
func (e *DowngradeError) Error() string {
	return fmt.Sprintf("target version %s is older than installed %s version %s (pass --force to downgrade)", e.TargetVersion, e.BinaryName, e.CurrentVersion)
}

// ExecutableInfo describes the resolved filesystem location and ownership of the
// running executable.
type ExecutableInfo struct {
	// ExecPath is the raw path returned by os.Executable().
	ExecPath string
	// ResolvedPath is the canonical target path after filepath.EvalSymlinks.
	// Atomic replacement targets ResolvedPath so symlinks (such as
	// /usr/local/bin/<bin> or git-credential-<bin>) remain intact.
	ResolvedPath string
	// IsSymlink reports whether ExecPath differed from ResolvedPath.
	IsSymlink bool
	// TargetDir is filepath.Dir(ResolvedPath).
	TargetDir string
	// PackageManager identifies any external package manager owning the binary.
	PackageManager PackageManager
	// Remediation provides an actionable upgrade command when PackageManager is set.
	Remediation string
}

// InspectExecutable resolves os.Executable() via filepath.EvalSymlinks and
// classifies package-manager ownership for binaryName.
func InspectExecutable(binaryName string) (ExecutableInfo, error) {
	execPath, resolvedPath, err := resolveCurrentExecutablePaths()
	if err != nil {
		return ExecutableInfo{}, err
	}
	return InspectExecutablePath(execPath, resolvedPath, binaryName), nil
}

func resolveCurrentExecutablePaths() (string, string, error) {
	execPath, err := os.Executable()
	if err != nil {
		return "", "", fmt.Errorf("locating current executable: %w", err)
	}
	resolvedPath, err := filepath.EvalSymlinks(execPath)
	if err != nil {
		return "", "", fmt.Errorf("resolving executable symlinks for %s: %w", execPath, err)
	}
	return execPath, resolvedPath, nil
}

// InspectExecutablePath classifies ownership for explicit execPath and
// resolvedPath strings. Exported so cross-platform path rules (Homebrew,
// Winget/MSIX, Nix, Snap, go-build, and protocol symlinks) can be unit-tested
// deterministically on any host OS.
func InspectExecutablePath(execPath, resolvedPath, binaryName string) ExecutableInfo {
	bin := settings.SanitizeBinaryName(binaryName)
	if resolvedPath == "" {
		resolvedPath = execPath
	}
	cleanExec := filepath.Clean(execPath)
	cleanResolved := filepath.Clean(resolvedPath)

	info := ExecutableInfo{
		ExecPath:     cleanExec,
		ResolvedPath: cleanResolved,
		IsSymlink:    cleanExec != cleanResolved,
		TargetDir:    filepath.Dir(cleanResolved),
	}

	mgr := detectPackageManager(cleanExec, cleanResolved)
	info.PackageManager = mgr
	info.Remediation = formatRemediation(mgr, bin)
	return info
}

func detectPackageManager(execPath, resolvedPath string) PackageManager {
	for _, p := range []string{resolvedPath, execPath} {
		slash := strings.ToLower(strings.ReplaceAll(p, `\`, `/`))

		// Temporary 'go run' build cache executables (e.g. .../go-build12345/b001/exe/main).
		if strings.Contains(slash, "/go-build") && strings.Contains(slash, "/exe/") {
			return PackageManagerGoRun
		}
		// Nix store (/nix/store/...).
		if strings.HasPrefix(slash, "/nix/store/") || strings.Contains(slash, "/nix/store/") {
			return PackageManagerNix
		}
		// Ubuntu Snap (/snap/... or /var/lib/snapd/snap/...).
		if strings.HasPrefix(slash, "/snap/") || strings.Contains(slash, "/var/lib/snapd/snap/") {
			return PackageManagerSnap
		}
		// Homebrew Cellar / Caskroom on macOS (Apple Silicon & Intel) and Linuxbrew.
		if strings.Contains(slash, "/opt/homebrew/cellar/") ||
			strings.Contains(slash, "/opt/homebrew/caskroom/") ||
			strings.HasPrefix(slash, "/opt/homebrew/") ||
			strings.Contains(slash, "/usr/local/cellar/") ||
			strings.Contains(slash, "/usr/local/caskroom/") ||
			strings.Contains(slash, "/.linuxbrew/") ||
			strings.Contains(slash, "/home/linuxbrew/") {
			return PackageManagerHomebrew
		}
		// Windows Winget & MSIX WindowsApps directories.
		if strings.Contains(slash, "/microsoft/winget/packages/") ||
			strings.Contains(slash, "/microsoft/winget/links/") ||
			strings.Contains(slash, "/program files/windowsapps/") ||
			strings.Contains(slash, "/microsoft/windowsapps/") {
			return PackageManagerWinget
		}
	}
	return PackageManagerNone
}

// UpgradeCommand returns a copy-pasteable upgrade command for mgr and binaryName,
// or an empty string when no direct command applies (such as a temporary 'go run' binary).
func UpgradeCommand(mgr PackageManager, binaryName string) string {
	switch mgr {
	case PackageManagerNone:
		return fmt.Sprintf("%s update", binaryName)
	case PackageManagerGoRun:
		return ""
	case PackageManagerHomebrew:
		formula := binaryName
		if binaryName == settings.CliBinaryName {
			formula = "oakwood-commons/tap/scafctl"
		}
		return fmt.Sprintf("brew upgrade %s", formula)
	case PackageManagerWinget:
		pkgID := binaryName
		if binaryName == settings.CliBinaryName {
			pkgID = "OakwoodCommons.scafctl"
		}
		return fmt.Sprintf("winget upgrade %s", pkgID)
	case PackageManagerNix:
		return "nix profile upgrade"
	case PackageManagerSnap:
		return fmt.Sprintf("sudo snap refresh %s", binaryName)
	default:
		return fmt.Sprintf("%s update", binaryName)
	}
}

func formatRemediation(mgr PackageManager, binaryName string) string {
	switch mgr {
	case PackageManagerNone:
		return ""
	case PackageManagerGoRun:
		return fmt.Sprintf("cannot self-update a temporary 'go run' executable; build and install a persistent %s binary first (pass --force to override)", binaryName)
	case PackageManagerHomebrew:
		formula := binaryName
		if binaryName == settings.CliBinaryName {
			formula = "oakwood-commons/tap/scafctl"
		}
		return fmt.Sprintf("%s is installed via Homebrew; run 'brew upgrade %s' (pass --force to overwrite in place)", binaryName, formula)
	case PackageManagerWinget:
		pkgID := binaryName
		if binaryName == settings.CliBinaryName {
			pkgID = "OakwoodCommons.scafctl"
		}
		return fmt.Sprintf("%s is installed via Winget; run 'winget upgrade %s' (pass --force to overwrite in place)", binaryName, pkgID)
	case PackageManagerNix:
		return fmt.Sprintf("%s is installed in the Nix store; upgrade it with 'nix profile upgrade' or your Nix configuration (pass --force to overwrite in place)", binaryName)
	case PackageManagerSnap:
		return fmt.Sprintf("%s is installed via Snap; run 'sudo snap refresh %s' (pass --force to overwrite in place)", binaryName, binaryName)
	default:
		return ""
	}
}

// CheckWritableAndSpace verifies that targetDir, sessionsDir, and backupsDir
// are writable (creating XDG staging/backup directories when dryRun is false,
// or checking their nearest existing parent when dryRun is true) and have at
// least requiredBytes of free disk space.
//
// Permission failures wrap fs.ErrPermission so CLI callers map them to
// exitcode.PermissionDenied.
func CheckWritableAndSpace(targetDir, sessionsDir, backupsDir, binaryName string, requiredBytes uint64, dryRun bool) error {
	if requiredBytes < DefaultMinDiskSpaceBytes {
		requiredBytes = DefaultMinDiskSpaceBytes
	}

	if err := checkDirWritable(targetDir, dryRun); err != nil {
		if errors.Is(err, fs.ErrPermission) {
			return fmt.Errorf("target directory %s is not writable (%w); re-run with elevated privileges or install %s in a user-writable directory such as ~/.local/bin", targetDir, err, binaryName)
		}
		return fmt.Errorf("checking target directory %s: %w", targetDir, err)
	}
	if free, ok := availableDiskBytes(targetDir); ok && free < requiredBytes {
		return fmt.Errorf("insufficient disk space in %s: %d MiB available, need at least %d MiB", targetDir, free/(1024*1024), requiredBytes/(1024*1024))
	}

	for _, dir := range []string{sessionsDir, backupsDir} {
		if dir == "" {
			continue
		}
		checkPath := dir
		if dryRun {
			checkPath = nearestExistingParent(dir)
		} else if err := os.MkdirAll(dir, 0o700); err != nil {
			if errors.Is(err, fs.ErrPermission) {
				return fmt.Errorf("directory %s is not writable (%w)", dir, err)
			}
			return fmt.Errorf("creating directory %s: %w", dir, err)
		}
		if err := checkDirWritable(checkPath, dryRun); err != nil {
			if errors.Is(err, fs.ErrPermission) {
				return fmt.Errorf("directory %s is not writable (%w)", checkPath, err)
			}
			return fmt.Errorf("checking directory %s: %w", checkPath, err)
		}
		if free, ok := availableDiskBytes(checkPath); ok && free < requiredBytes {
			return fmt.Errorf("insufficient disk space in %s: %d MiB available, need at least %d MiB", checkPath, free/(1024*1024), requiredBytes/(1024*1024))
		}
	}

	return nil
}

func nearestExistingParent(p string) string {
	cur := filepath.Clean(p)
	for {
		if _, err := os.Stat(cur); err == nil {
			return cur
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return cur
		}
		cur = parent
	}
}
