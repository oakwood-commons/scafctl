// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package update

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/oakwood-commons/scafctl/pkg/paths"
	"github.com/oakwood-commons/scafctl/pkg/settings"
)

func TestResolveEffectiveConfig_EmbedderSafetyContract(t *testing.T) {
	t.Parallel()

	t.Run("default scafctl with nil UpdateConfig enables upstream scafctl config", func(t *testing.T) {
		t.Parallel()
		cfg, ok := ResolveEffectiveConfig("", nil, nil)
		require.True(t, ok)
		require.NotNil(t, cfg)
		assert.Equal(t, settings.CliBinaryName, cfg.BinaryName)
		require.NotNil(t, cfg.GitHub)
		assert.Equal(t, DefaultScafctlGitHubOwner, cfg.GitHub.Owner)
		assert.Equal(t, DefaultScafctlGitHubRepo, cfg.GitHub.Repo)
		require.NotNil(t, cfg.Sigstore)
		assert.Equal(t, DefaultGitHubOIDCIssuer, cfg.Sigstore.OIDCIssuer)
	})

	t.Run("custom BinaryName with nil UpdateConfig auto-disables self-update", func(t *testing.T) {
		t.Parallel()
		cfg, ok := ResolveEffectiveConfig("mycli", nil, nil)
		assert.False(t, ok)
		assert.Nil(t, cfg)
	})

	t.Run("VersionExtra with nil UpdateConfig auto-disables self-update", func(t *testing.T) {
		t.Parallel()
		cfg, ok := ResolveEffectiveConfig(settings.CliBinaryName, &settings.VersionInfo{BuildVersion: "2.0.0"}, nil)
		assert.False(t, ok)
		assert.Nil(t, cfg)
	})

	t.Run("custom embedder with explicit UpdateConfig enables self-update using VersionExtra", func(t *testing.T) {
		t.Parallel()
		cfg, ok := ResolveEffectiveConfig(
			"mycli",
			&settings.VersionInfo{BuildVersion: "v2.4.1"},
			&Config{
				GitHub: &GitHubConfig{
					Owner:       "example-org",
					Repo:        "mycli-releases",
					RequireAuth: true,
				},
			},
		)
		require.True(t, ok)
		require.NotNil(t, cfg)
		assert.Equal(t, "mycli", cfg.BinaryName)
		assert.Equal(t, "v2.4.1", cfg.CurrentVersion)
		assert.Equal(t, DefaultMaxBackups, cfg.MaxBackups)
		assert.Equal(t, DefaultGitHubAPIBaseURL, cfg.GitHub.APIBaseURL)
		assert.Equal(t, DefaultGitHubAuthHandler, cfg.GitHub.AuthHandler)
		assert.Equal(t, "mycli-releases", cfg.GitHub.ProjectName)
		assert.Nil(t, cfg.Sigstore, "checksum-only mode preserved when Sigstore is nil")
	})

	t.Run("explicit Disabled flag disables self-update", func(t *testing.T) {
		t.Parallel()
		_, ok := ResolveEffectiveConfig("mycli", nil, &Config{
			Disabled: true,
			GitHub:   &GitHubConfig{Owner: "example-org", Repo: "mycli"},
		})
		assert.False(t, ok)
	})
}

func TestNormalizeAndPreReleaseVersion(t *testing.T) {
	t.Parallel()

	assert.Equal(t, "1.2.3", NormalizeVersion("v1.2.3"))
	assert.Equal(t, "1.2.3", NormalizeVersion("V1.2.3"))
	assert.Equal(t, "1.2.3", NormalizeVersion(" 1.2.3 "))
	assert.Equal(t, "dev", NormalizeVersion("dev"))

	assert.True(t, IsPreReleaseVersion("1.0.0-alpha.19"))
	assert.True(t, IsPreReleaseVersion("v0.15.0-rc.2"))
	assert.True(t, IsPreReleaseVersion("0.0.1-beta.1"))
	assert.False(t, IsPreReleaseVersion("1.0.0"))
	assert.False(t, IsPreReleaseVersion("v1.2.3"))
	assert.False(t, IsPreReleaseVersion("v0.0.0-nightly"))
	assert.False(t, IsPreReleaseVersion("dev"))
	assert.False(t, IsPreReleaseVersion("unknown"))
	assert.False(t, IsPreReleaseVersion(""))
}

func TestXDGPathsParameterizedByBinaryName(t *testing.T) {
	cacheDir := filepath.Join(t.TempDir(), "cache")
	dataDir := filepath.Join(t.TempDir(), "data")
	t.Setenv(paths.EnvCacheHome, cacheDir)
	t.Setenv(paths.EnvDataHome, dataDir)

	assert.Equal(t, filepath.Join(cacheDir, "mycli", UpdateSessionsDirName), SessionsBaseDirFor("mycli.exe"))
	assert.Equal(t, filepath.Join(dataDir, "mycli", BackupsDirName), BackupsDirFor("mycli.exe"))
	assert.Equal(t, filepath.Join(cacheDir, "mycli", SigstoreTUFDirName), SigstoreTUFDirFor("mycli"))
}

func TestInspectExecutablePath_PackageManagersAndSymlinks(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name         string
		execPath     string
		resolvedPath string
		binaryName   string
		wantMgr      PackageManager
		wantSymlink  bool
		wantHintSub  string
	}{
		{
			name:         "Homebrew Apple Silicon Cellar via symlink",
			execPath:     "/opt/homebrew/bin/scafctl",
			resolvedPath: "/opt/homebrew/Cellar/scafctl/1.0.0/bin/scafctl",
			binaryName:   "scafctl",
			wantMgr:      PackageManagerHomebrew,
			wantSymlink:  true,
			wantHintSub:  "brew upgrade oakwood-commons/tap/scafctl",
		},
		{
			name:         "Homebrew Caskroom embedder binary",
			execPath:     "/usr/local/bin/mycli",
			resolvedPath: "/usr/local/Caskroom/mycli/2.0.0/mycli",
			binaryName:   "mycli",
			wantMgr:      PackageManagerHomebrew,
			wantSymlink:  true,
			wantHintSub:  "brew upgrade mycli",
		},
		{
			name:         "Linuxbrew installation",
			execPath:     "/home/linuxbrew/.linuxbrew/bin/scafctl",
			resolvedPath: "/home/linuxbrew/.linuxbrew/Cellar/scafctl/1.0.0/bin/scafctl",
			binaryName:   "scafctl",
			wantMgr:      PackageManagerHomebrew,
			wantSymlink:  true,
			wantHintSub:  "brew upgrade",
		},
		{
			name:         "Windows Winget Packages path",
			execPath:     `C:\Users\dev\AppData\Local\Microsoft\WinGet\Links\scafctl.exe`,
			resolvedPath: `C:\Users\dev\AppData\Local\Microsoft\WinGet\Packages\OakwoodCommons.scafctl\scafctl.exe`,
			binaryName:   "scafctl",
			wantMgr:      PackageManagerWinget,
			wantSymlink:  true,
			wantHintSub:  "winget upgrade OakwoodCommons.scafctl",
		},
		{
			name:         "Windows MSIX WindowsApps path",
			execPath:     `C:\Program Files\WindowsApps\MyOrg.MyCLI_1.0.0_x64\mycli.exe`,
			resolvedPath: `C:\Program Files\WindowsApps\MyOrg.MyCLI_1.0.0_x64\mycli.exe`,
			binaryName:   "mycli",
			wantMgr:      PackageManagerWinget,
			wantSymlink:  false,
			wantHintSub:  "winget upgrade mycli",
		},
		{
			name:         "Nix store path",
			execPath:     "/run/current-system/sw/bin/scafctl",
			resolvedPath: "/nix/store/abc123-scafctl-1.0.0/bin/scafctl",
			binaryName:   "scafctl",
			wantMgr:      PackageManagerNix,
			wantSymlink:  true,
			wantHintSub:  "nix profile upgrade",
		},
		{
			name:         "Ubuntu Snap path",
			execPath:     "/snap/bin/scafctl",
			resolvedPath: "/snap/scafctl/42/bin/scafctl",
			binaryName:   "scafctl",
			wantMgr:      PackageManagerSnap,
			wantSymlink:  true,
			wantHintSub:  "snap refresh scafctl",
		},
		{
			name:         "go run build cache executable",
			execPath:     "/tmp/go-build987654/b001/exe/scafctl",
			resolvedPath: "/tmp/go-build987654/b001/exe/scafctl",
			binaryName:   "scafctl",
			wantMgr:      PackageManagerGoRun,
			wantSymlink:  false,
			wantHintSub:  "go run",
		},
		{
			name:         "protocol helper symlink to standalone user binary",
			execPath:     "/home/dev/.local/bin/git-credential-scafctl",
			resolvedPath: "/home/dev/.local/bin/scafctl",
			binaryName:   "scafctl",
			wantMgr:      PackageManagerNone,
			wantSymlink:  true,
			wantHintSub:  "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			info := InspectExecutablePath(tt.execPath, tt.resolvedPath, tt.binaryName)
			assert.Equal(t, tt.wantMgr, info.PackageManager)
			assert.Equal(t, tt.wantSymlink, info.IsSymlink)
			if tt.wantHintSub != "" {
				assert.Contains(t, info.Remediation, tt.wantHintSub)
			} else {
				assert.Empty(t, info.Remediation)
			}
		})
	}
}

func TestCheckWritableAndSpace(t *testing.T) {
	t.Parallel()

	t.Run("writable target and XDG directories pass in dry-run without creating dirs", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		targetDir := filepath.Join(root, "bin")
		require.NoError(t, os.MkdirAll(targetDir, 0o700))
		sessionsDir := filepath.Join(root, "cache", "scafctl", "update-sessions")
		backupsDir := filepath.Join(root, "data", "scafctl", "backups")

		err := CheckWritableAndSpace(targetDir, sessionsDir, backupsDir, "scafctl", 1024, true)
		require.NoError(t, err)

		_, statErr := os.Stat(sessionsDir)
		assert.True(t, errors.Is(statErr, os.ErrNotExist), "dry-run must not create missing session directory")
	})

	t.Run("read-only target directory wraps fs.ErrPermission", func(t *testing.T) {
		if runtime.GOOS == "windows" || os.Geteuid() == 0 {
			t.Skip("POSIX non-root directory permission test")
		}
		t.Parallel()
		roDir := filepath.Join(t.TempDir(), "readonly")
		require.NoError(t, os.MkdirAll(roDir, 0o500))
		t.Cleanup(func() { _ = os.Remove(roDir) })

		err := CheckWritableAndSpace(roDir, "", "", "scafctl", 1024, false)
		require.Error(t, err)
		assert.ErrorIs(t, err, fs.ErrPermission)
		assert.Contains(t, err.Error(), "not writable")
	})

	t.Run("unreasonably large disk requirement returns insufficient space error", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		err := CheckWritableAndSpace(dir, "", "", "scafctl", 1<<60, true)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "insufficient disk space")
	})
}

func TestFilterAndSortReleasesAndAssetMatching(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC)
	releases := []Release{
		{Tag: "v1.0.0", Version: "1.0.0", PublishedAt: now},
		{Tag: "v2.0.0-alpha.1", Version: "2.0.0-alpha.1", Prerelease: true, PublishedAt: now},
		{Tag: "v1.2.0", Version: "1.2.0", PublishedAt: now},
		{Tag: "v1.3.0-draft", Version: "1.3.0", Draft: true, PublishedAt: now},
		{Tag: "v2.1.0", Version: "2.1.0", PublishedAt: now},
	}

	stableOnly, err := FilterAndSortReleases(releases, "", false)
	require.NoError(t, err)
	require.Len(t, stableOnly, 3)
	assert.Equal(t, "2.1.0", stableOnly[0].Version)
	assert.Equal(t, "1.2.0", stableOnly[1].Version)
	assert.Equal(t, "1.0.0", stableOnly[2].Version)

	withPre, err := FilterAndSortReleases(releases, "< 2.1.0", true)
	require.NoError(t, err)
	require.Len(t, withPre, 3)
	assert.Equal(t, "2.0.0-alpha.1", withPre[0].Version)

	_, badConstraintErr := FilterAndSortReleases(releases, "not-a-constraint", false)
	require.Error(t, badConstraintErr)

	// Verify GoReleaser archive naming for Linux amd64, Darwin arm64, Windows amd64.
	assert.Contains(t, ExpectedArchiveNames("scafctl", "1.2.0", "linux", "amd64"), "scafctl_1.2.0_Linux_x86_64.tar.gz")
	assert.Contains(t, ExpectedArchiveNames("scafctl", "1.2.0", "darwin", "arm64"), "scafctl_1.2.0_Darwin_arm64.tar.gz")
	assert.Contains(t, ExpectedArchiveNames("scafctl", "1.2.0", "windows", "amd64"), "scafctl_1.2.0_Windows_x86_64.zip")

	assets := []Asset{
		{Name: "scafctl_1.2.0_Darwin_arm64.tar.gz", ID: 10},
		{Name: "scafctl_1.2.0_SHA256SUMS", ID: 11},
		{Name: "scafctl_1.2.0_SHA256SUMS.bundle", ID: 12},
	}
	archAsset, ok := FindAsset(assets, ExpectedArchiveNames("scafctl", "1.2.0", "darwin", "arm64"))
	require.True(t, ok)
	assert.EqualValues(t, 10, archAsset.ID)

	sumAsset, ok := FindAsset(assets, ExpectedChecksumNames("scafctl", "1.2.0"))
	require.True(t, ok)
	assert.EqualValues(t, 11, sumAsset.ID)

	bndlAsset, ok := FindAsset(assets, ExpectedBundleNames(sumAsset.Name))
	require.True(t, ok)
	assert.EqualValues(t, 12, bndlAsset.ID)
}

func TestUpgradeCommand(t *testing.T) {
	t.Parallel()

	assert.Equal(t, "scafctl update", UpgradeCommand(PackageManagerNone, "scafctl"))
	assert.Equal(t, "", UpgradeCommand(PackageManagerGoRun, "scafctl"))
	assert.Equal(t, "brew upgrade oakwood-commons/tap/scafctl", UpgradeCommand(PackageManagerHomebrew, "scafctl"))
	assert.Equal(t, "brew upgrade mycli", UpgradeCommand(PackageManagerHomebrew, "mycli"))
	assert.Equal(t, "winget upgrade OakwoodCommons.scafctl", UpgradeCommand(PackageManagerWinget, "scafctl"))
	assert.Equal(t, "winget upgrade mycli", UpgradeCommand(PackageManagerWinget, "mycli"))
	assert.Equal(t, "nix profile upgrade", UpgradeCommand(PackageManagerNix, "scafctl"))
	assert.Equal(t, "sudo snap refresh mycli", UpgradeCommand(PackageManagerSnap, "mycli"))
}
