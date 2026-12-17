// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package update

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"debug/pe"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/oakwood-commons/kvx/pkg/core"
	"github.com/oakwood-commons/kvx/pkg/tui"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/paths"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/input"
	pkgupdate "github.com/oakwood-commons/scafctl/pkg/update"
)

type fakeBackend struct {
	releases  []pkgupdate.Release
	latestErr error
	assets    map[string][]byte
}

func (f *fakeBackend) Latest(_ context.Context, opts pkgupdate.ResolveOptions) (*pkgupdate.Release, error) {
	if f.latestErr != nil {
		return nil, f.latestErr
	}
	filtered, err := pkgupdate.FilterAndSortReleases(f.releases, opts.VersionConstraint, opts.IncludePreReleases)
	if err != nil {
		return nil, err
	}
	if opts.TargetVersion != "" {
		norm := pkgupdate.NormalizeVersion(opts.TargetVersion)
		for i := range f.releases {
			if pkgupdate.NormalizeVersion(f.releases[i].Version) == norm {
				return &f.releases[i], nil
			}
		}
		return nil, errors.New("release not found")
	}
	if len(filtered) == 0 {
		return nil, errors.New("no releases found")
	}
	return &filtered[0], nil
}

func (f *fakeBackend) ListReleases(_ context.Context, opts pkgupdate.ListOptions) ([]pkgupdate.Release, error) {
	return pkgupdate.FilterAndSortReleases(f.releases, opts.VersionConstraint, opts.IncludePreReleases)
}

func (f *fakeBackend) Download(_ context.Context, asset pkgupdate.Asset, dst io.Writer) error {
	if data, ok := f.assets[asset.Name]; ok {
		_, err := dst.Write(data)
		return err
	}
	return nil
}

func TestCommandUpdate_PropertiesAndSchema(t *testing.T) {
	t.Parallel()

	ioStreams, _, _ := terminal.NewTestIOStreams()
	cliParams := settings.NewCliParams()
	cfg := pkgupdate.DefaultScafctlConfig("scafctl", "1.0.0")
	cmd := CommandUpdate(cliParams, ioStreams, "scafctl", cfg)

	assert.Equal(t, "update", cmd.Use)
	assert.Contains(t, cmd.Aliases, "upgrade")

	// Verify shorthand invariants: -y bound to --yes, --force long-only (no -f).
	yesFlag := cmd.Flags().Lookup("yes")
	require.NotNil(t, yesFlag)
	assert.Equal(t, "y", yesFlag.Shorthand)

	forceFlag := cmd.Flags().Lookup("force")
	require.NotNil(t, forceFlag)
	assert.Empty(t, forceFlag.Shorthand, "--force must stay long-only because -f is reserved globally")

	// Verify embedded kvx display schema parses cleanly and renders card list snapshot.
	_, ds, err := tui.ParseSchemaWithDisplay(updateListSchemaJSON)
	require.NoError(t, err)
	require.NotNil(t, ds)
	require.NotNil(t, ds.List)
	assert.Equal(t, "version", ds.List.TitleField)

	rows := []pkgupdate.VersionEntry{
		{
			Version:     "1.2.0",
			Tag:         "v1.2.0",
			Installed:   true,
			Prerelease:  false,
			PublishedAt: "2026-06-01",
			URL:         "https://github.com/oakwood-commons/scafctl/releases/tag/v1.2.0",
			Notes:       "Added native self-update command",
		},
	}
	rootObj, err := core.LoadObject(rows)
	require.NoError(t, err)
	snapshot := tui.RenderSnapshot(rootObj, tui.Config{
		AppName:       "scafctl update",
		Width:         100,
		Height:        24,
		NoColor:       true,
		DisplaySchema: ds,
	})
	assert.Contains(t, snapshot, "1.2.0")
}

func TestCommandUpdate_CheckAndListJSONStdoutClean(t *testing.T) {
	t.Parallel()

	pub := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	fb := &fakeBackend{
		releases: []pkgupdate.Release{
			{Tag: "v1.3.0-alpha.1", Version: "1.3.0-alpha.1", Prerelease: true, PublishedAt: pub, HTMLURL: "https://example.com/v1.3.0-alpha.1"},
			{Tag: "v1.2.0", Version: "1.2.0", Prerelease: false, PublishedAt: pub, HTMLURL: "https://example.com/v1.2.0"},
			{Tag: "v1.1.0", Version: "1.1.0", Prerelease: false, PublishedAt: pub, HTMLURL: "https://example.com/v1.1.0"},
		},
	}

	t.Run("--check -o json emits pure CheckResult JSON on stdout", func(t *testing.T) {
		t.Parallel()
		ioStreams, stdout, _ := terminal.NewTestIOStreams()
		cliParams := settings.NewCliParams()
		cfg := &pkgupdate.Config{
			BinaryName:     "scafctl",
			CurrentVersion: "1.1.0",
			Backend:        fb,
		}

		cmd := CommandUpdate(cliParams, ioStreams, "scafctl", cfg)
		cmd.SetArgs([]string{"--check", "-o", "json"})
		require.NoError(t, cmd.Execute())

		var decoded pkgupdate.CheckResult
		require.NoError(t, json.Unmarshal(stdout.Bytes(), &decoded))
		assert.Equal(t, "1.1.0", decoded.CurrentVersion)
		assert.Equal(t, "1.2.0", decoded.LatestVersion)
		assert.True(t, decoded.UpdateAvailable)
	})

	t.Run("--list -o json emits array and supports -w CEL filtering", func(t *testing.T) {
		t.Parallel()
		ioStreams, stdout, stderr := terminal.NewTestIOStreams()
		cliParams := settings.NewCliParams()
		cfg := &pkgupdate.Config{
			BinaryName:     "scafctl",
			CurrentVersion: "1.1.0",
			Backend:        fb,
		}

		cmd := CommandUpdate(cliParams, ioStreams, "scafctl", cfg)
		cmd.SetArgs([]string{"--list", "--pre-release", "-w", "_.prerelease == true", "-o", "json"})
		require.NoError(t, cmd.Execute())
		assert.Empty(t, stderr.String())

		var entries []pkgupdate.VersionEntry
		require.NoError(t, json.Unmarshal(stdout.Bytes(), &entries))
		require.Len(t, entries, 1)
		assert.Equal(t, "1.3.0-alpha.1", entries[0].Version)
	})

	t.Run("--list empty result emits [] in JSON and human notice on stderr in auto mode", func(t *testing.T) {
		t.Parallel()
		emptyFB := &fakeBackend{releases: nil}

		ioStreams, stdout, _ := terminal.NewTestIOStreams()
		cmdJSON := CommandUpdate(settings.NewCliParams(), ioStreams, "scafctl", &pkgupdate.Config{
			BinaryName: "scafctl",
			Backend:    emptyFB,
		})
		cmdJSON.SetArgs([]string{"--list", "-o", "json"})
		require.NoError(t, cmdJSON.Execute())
		assert.Equal(t, "[]\n", stdout.String())

		ioStreamsAuto, stdoutAuto, stderrAuto := terminal.NewTestIOStreams()
		cmdAuto := CommandUpdate(settings.NewCliParams(), ioStreamsAuto, "scafctl", &pkgupdate.Config{
			BinaryName: "scafctl",
			Backend:    emptyFB,
		})
		cmdAuto.SetArgs([]string{"--list"})
		require.NoError(t, cmdAuto.Execute())
		assert.Empty(t, stdoutAuto.String())
		assert.Contains(t, stderrAuto.String(), "No matching releases found.")
	})
}

func TestCommandUpdate_InvalidFlagCombinationsAndErrorCodes(t *testing.T) {
	t.Parallel()

	invalidArgs := [][]string{
		{"--rollback", "--check"},
		{"--rollback", "--list"},
		{"--rollback", "--version", "1.0.0"},
		{"--rollback", "--pre-release"},
		{"--check", "--list"},
		{"--check", "--dry-run"},
		{"--list", "--version", "1.0.0"},
		{"--list", "--dry-run"},
	}

	for _, args := range invalidArgs {
		ioStreams, _, stderr := terminal.NewTestIOStreams()
		cmd := CommandUpdate(settings.NewCliParams(), ioStreams, "scafctl", pkgupdate.DefaultScafctlConfig("scafctl", "1.0.0"))
		cmd.SetArgs(args)
		err := cmd.Execute()
		require.Error(t, err)
		assert.Equal(t, exitcode.InvalidInput, exitcode.GetCode(err))
		assert.NotEmpty(t, stderr.String())
	}

	// Verify reportUpdateError exit-code mapping.
	ioStreams, _, _ := terminal.NewTestIOStreams()
	opts := &Options{IOStreams: ioStreams, CliParams: settings.NewCliParams(), BinaryName: "scafctl"}
	ctx := input.WithInput(context.Background(), input.NewWithTestResponses(ioStreams, opts.CliParams))

	opts.Config = &pkgupdate.Config{Disabled: true}
	err := opts.Run(ctx)
	assert.Equal(t, exitcode.ConfigError, exitcode.GetCode(err))

	opts.Config = &pkgupdate.Config{
		BinaryName: "scafctl",
		Backend:    &fakeBackend{latestErr: fs.ErrPermission},
	}
	opts.Check = true
	err = opts.Run(ctx)
	assert.Equal(t, exitcode.PermissionDenied, exitcode.GetCode(err))

	opts.Config = &pkgupdate.Config{
		BinaryName: "scafctl",
		Backend:    &fakeBackend{latestErr: context.DeadlineExceeded},
	}
	err = opts.Run(ctx)
	assert.Equal(t, exitcode.TimeoutError, exitcode.GetCode(err))

	opts.Config = &pkgupdate.Config{
		BinaryName: "scafctl",
		Backend:    &fakeBackend{latestErr: pkgupdate.ErrAuthRequired},
	}
	err = opts.Run(ctx)
	assert.Equal(t, exitcode.ConfigError, exitcode.GetCode(err))
}

func TestCommandUpdate_HumanCheckDryRunAndRollbackModes(t *testing.T) {
	pub := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	fb := &fakeBackend{
		releases: []pkgupdate.Release{
			{
				Tag:         "v1.2.0",
				Version:     "1.2.0",
				PublishedAt: pub,
				HTMLURL:     "https://example.com/v1.2.0",
				Assets: []pkgupdate.Asset{
					{Name: "scafctl_1.2.0_Darwin_arm64.tar.gz", Size: 1024},
					{Name: "scafctl_1.2.0_Darwin_x86_64.tar.gz", Size: 1024},
					{Name: "scafctl_1.2.0_Linux_x86_64.tar.gz", Size: 1024},
					{Name: "scafctl_1.2.0_Linux_arm64.tar.gz", Size: 1024},
					{Name: "scafctl_1.2.0_Windows_x86_64.zip", Size: 1024},
					{Name: "scafctl_1.2.0_Windows_arm64.zip", Size: 1024},
					{Name: "scafctl_1.2.0_SHA256SUMS", Size: 128},
				},
			},
		},
	}

	// Human --check when update available: single lightbulb headline + indented subline.
	ioStreams, stdout, stderr := terminal.NewTestIOStreams()
	cmdAvail := CommandUpdate(settings.NewCliParams(), ioStreams, "scafctl", &pkgupdate.Config{
		BinaryName:     "scafctl",
		CurrentVersion: "1.1.0",
		Backend:        fb,
	})
	cmdAvail.SetArgs([]string{"--check"})
	require.NoError(t, cmdAvail.Execute())
	assert.Empty(t, stderr.String())
	assert.Contains(t, stdout.String(), "1.1.0 -> 1.2.0")
	assert.Equal(t, 1, strings.Count(stdout.String(), " i "), "expected info glyph only on headline")
	assert.Contains(t, stdout.String(), "\n   Run 'scafctl update' to upgrade.\n")

	// Human --check when already up to date.
	ioStreams2, stdout2, _ := terminal.NewTestIOStreams()
	cmdUp := CommandUpdate(settings.NewCliParams(), ioStreams2, "scafctl", &pkgupdate.Config{
		BinaryName:     "scafctl",
		CurrentVersion: "1.2.0",
		Backend:        fb,
	})
	cmdUp.SetArgs([]string{"--check"})
	require.NoError(t, cmdUp.Execute())
	assert.Contains(t, stdout2.String(), "is up to date")

	// Default update when already up to date (-o json and human).
	ioStreams3, stdout3, stderr3 := terminal.NewTestIOStreams()
	cmdNoop := CommandUpdate(settings.NewCliParams(), ioStreams3, "scafctl", &pkgupdate.Config{
		BinaryName:     "scafctl",
		CurrentVersion: "1.2.0",
		Backend:        fb,
	})
	cmdNoop.SetArgs([]string{"--force=false", "-y", "-o", "json"})
	// Note: if running from go test binary in /tmp/go-build..., InspectExecutable detects go-run unless --force;
	// verify either ValidationFailed (go-run guard!) or JSON result!
	noopErr := cmdNoop.Execute()
	if noopErr != nil {
		assert.Equal(t, exitcode.ValidationFailed, exitcode.GetCode(noopErr))
		assert.Empty(t, stdout3.String(), "stdout must stay clean on error when -o json is set")
		assert.Contains(t, stderr3.String(), "go run")
	} else {
		var res pkgupdate.Result
		require.NoError(t, json.Unmarshal(stdout3.Bytes(), &res))
		assert.Equal(t, pkgupdate.StatusUpToDate, res.Status)
	}

	// Rollback with no backup available (--force bypasses go-run guard on test binary) -> FileNotFound (4).
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	ioStreamsRb, stdoutRb, stderrRb := terminal.NewTestIOStreams()
	cmdRb := CommandUpdate(settings.NewCliParams(), ioStreamsRb, "scafctl", &pkgupdate.Config{
		BinaryName:     "scafctl",
		CurrentVersion: "1.2.0",
		Backend:        fb,
	})
	cmdRb.SetArgs([]string{"--rollback", "--force", "-y", "-o", "json"})
	rbErr := cmdRb.Execute()
	require.Error(t, rbErr)
	assert.Equal(t, exitcode.FileNotFound, exitcode.GetCode(rbErr))
	assert.Empty(t, stdoutRb.String(), "stdout must stay clean on rollback error")
	assert.Contains(t, stderrRb.String(), "no previous binary backup found")

	// Dry-run with --force -o json on test binary -> pure JSON on stdout, zero stderr noise!
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	ioStreamsDry, stdoutDry, stderrDry := terminal.NewTestIOStreams()
	cmdDry := CommandUpdate(settings.NewCliParams(), ioStreamsDry, "scafctl", &pkgupdate.Config{
		BinaryName:     "scafctl",
		CurrentVersion: "1.1.0",
		Backend:        fb,
	})
	cmdDry.SetArgs([]string{"--dry-run", "--force", "-o", "json"})
	require.NoError(t, cmdDry.Execute())
	var dryRes pkgupdate.Result
	require.NoError(t, json.Unmarshal(stdoutDry.Bytes(), &dryRes))
	assert.True(t, dryRes.DryRun)
	assert.Equal(t, pkgupdate.StatusDryRun, dryRes.Status)
	assert.Empty(t, stderrDry.String(), "-o json must emit zero bytes on stderr when --verbose is false")
}

func TestCommandUpdate_ThreeTierProgressAndQuietJSONStderr(t *testing.T) {
	xdgRoot := t.TempDir()
	t.Setenv(paths.EnvCacheHome, filepath.Join(xdgRoot, "cache"))
	t.Setenv(paths.EnvDataHome, filepath.Join(xdgRoot, "data"))
	t.Setenv(paths.EnvConfigHome, filepath.Join(xdgRoot, "config"))

	ext := ""
	if runtime.GOOS == "windows" {
		ext = ".exe"
	}
	binDir := filepath.Join(xdgRoot, "bin")
	require.NoError(t, os.MkdirAll(binDir, 0o700))
	installedPath := filepath.Join(binDir, "scafctl"+ext)

	binPayload := buildMinimalTestBinaryBytes()
	require.NoError(t, os.WriteFile(installedPath, binPayload, 0o600))

	archiveNames := pkgupdate.ExpectedArchiveNames("scafctl", "1.2.0", runtime.GOOS, runtime.GOARCH)
	require.NotEmpty(t, archiveNames)
	archiveName := archiveNames[0]
	archiveBytes := buildTestArchiveBytes(t, archiveName, "scafctl"+ext, binPayload)
	sum := sha256.Sum256(archiveBytes)
	checksumName := "scafctl_1.2.0_SHA256SUMS"
	checksumBytes := []byte(fmt.Sprintf("%s  %s\n", hex.EncodeToString(sum[:]), archiveName))

	pub := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	fb := &fakeBackend{
		releases: []pkgupdate.Release{
			{
				Tag:         "v1.2.0",
				Version:     "1.2.0",
				PublishedAt: pub,
				HTMLURL:     "https://example.com/v1.2.0",
				Assets: []pkgupdate.Asset{
					{Name: archiveName, Size: int64(len(archiveBytes))},
					{Name: checksumName, Size: int64(len(checksumBytes))},
				},
			},
			{
				Tag:         "v0.48.0",
				Version:     "0.48.0",
				PublishedAt: pub,
				HTMLURL:     "https://example.com/v0.48.0",
			},
		},
		assets: map[string][]byte{
			archiveName:  archiveBytes,
			checksumName: checksumBytes,
		},
	}

	exeInspector := pkgupdate.WithExecutableInspector(func(_ string) (pkgupdate.ExecutableInfo, error) {
		return pkgupdate.InspectExecutablePath(installedPath, installedPath, "scafctl"), nil
	})
	noopSmoke := pkgupdate.WithSmokeCheck(func(_ context.Context, _ string) error { return nil })

	// 1. Human --dry-run and downgrade error emit zero leftover "Checking releases..." lines.
	ioDry, outDry, errDry := terminal.NewTestIOStreams()
	optsDry := &Options{
		IOStreams:   ioDry,
		CliParams:   settings.NewCliParams(),
		BinaryName:  "scafctl",
		DryRun:      true,
		Config:      &pkgupdate.Config{BinaryName: "scafctl", CurrentVersion: "1.1.0", Backend: fb},
		updaterOpts: []pkgupdate.UpdaterOption{exeInspector, noopSmoke},
	}
	require.NoError(t, optsDry.Run(context.Background()))
	assert.Empty(t, errDry.String(), "non-verbose --dry-run must not leave Checking releases lines on stderr")
	assert.Contains(t, outDry.String(), "[dry-run] Would update scafctl from 1.1.0 to 1.2.0")

	// Implicit downgrade (no --version) when installed binary exceeds latest returns DowngradeError
	// with zero leftover "Checking releases..." lines on stderr.
	ioDown, outDown, errDown := terminal.NewTestIOStreams()
	optsDown := &Options{
		IOStreams:   ioDown,
		CliParams:   settings.NewCliParams(),
		BinaryName:  "scafctl",
		DryRun:      true,
		Config:      &pkgupdate.Config{BinaryName: "scafctl", CurrentVersion: "1.3.0", Backend: fb},
		updaterOpts: []pkgupdate.UpdaterOption{exeInspector, noopSmoke},
	}
	downErr := optsDown.Run(context.Background())
	require.Error(t, downErr)
	assert.Equal(t, exitcode.ValidationFailed, exitcode.GetCode(downErr))
	assert.Empty(t, outDown.String())
	assert.NotContains(t, errDown.String(), "Checking releases")
	assert.Equal(t, 1, strings.Count(errDown.String(), "✗"), "expected single error line")

	// 2. Full update -y -o json emits pure JSON on stdout and ZERO bytes on stderr!
	ioJSON, outJSON, errJSON := terminal.NewTestIOStreams()
	optsJSON := &Options{
		IOStreams:   ioJSON,
		CliParams:   settings.NewCliParams(),
		BinaryName:  "scafctl",
		Yes:         true,
		Config:      &pkgupdate.Config{BinaryName: "scafctl", CurrentVersion: "1.1.0", Backend: fb},
		updaterOpts: []pkgupdate.UpdaterOption{exeInspector, noopSmoke},
	}
	optsJSON.Output = "json"
	optsJSON.FormatExplicit = true
	require.NoError(t, optsJSON.Run(context.Background()))
	assert.Empty(t, errJSON.String(), "update -y -o json must emit zero bytes on stderr when --verbose is false")
	var jsonRes pkgupdate.Result
	require.NoError(t, json.Unmarshal(outJSON.Bytes(), &jsonRes))
	assert.Equal(t, pkgupdate.StatusUpdated, jsonRes.Status)

	// 3. Human update -y emits 3 chevron ("▸") steps on stderr (never info glyph) and "✓" outcome on stdout.
	require.NoError(t, os.WriteFile(installedPath, binPayload, 0o600))
	ioHuman, outHuman, errHuman := terminal.NewTestIOStreams()
	optsHuman := &Options{
		IOStreams:   ioHuman,
		CliParams:   settings.NewCliParams(),
		BinaryName:  "scafctl",
		Yes:         true,
		Config:      &pkgupdate.Config{BinaryName: "scafctl", CurrentVersion: "1.1.0", Backend: fb},
		updaterOpts: []pkgupdate.UpdaterOption{exeInspector, noopSmoke},
	}
	require.NoError(t, optsHuman.Run(context.Background()))
	assert.NotContains(t, errHuman.String(), " i ", "stderr progress must use step chevrons, not info glyphs")
	assert.NotContains(t, errHuman.String(), "Checking releases")
	assert.NotContains(t, errHuman.String(), "Extracting and validating binary")
	assert.Equal(t, 3, strings.Count(errHuman.String(), "▸"), "expected exactly 3 high-signal step lines on stderr")
	assert.Contains(t, errHuman.String(), "Verifying release authenticity...")
	assert.Contains(t, errHuman.String(), "Downloading "+archiveName+"...")
	assert.Contains(t, errHuman.String(), "Installing scafctl 1.2.0 to "+installedPath+"...")
	assert.Contains(t, outHuman.String(), "✓")
	assert.Contains(t, outHuman.String(), "Updated scafctl from 1.1.0 to 1.2.0")

	// 4. --verbose includes granular sub-steps on stderr even with -o json while keeping stdout clean JSON.
	require.NoError(t, os.WriteFile(installedPath, binPayload, 0o600))
	ioVerb, outVerb, errVerb := terminal.NewTestIOStreams()
	verbParams := settings.NewCliParams()
	verbParams.Verbose = true
	optsVerb := &Options{
		IOStreams:   ioVerb,
		CliParams:   verbParams,
		BinaryName:  "scafctl",
		Yes:         true,
		Config:      &pkgupdate.Config{BinaryName: "scafctl", CurrentVersion: "1.1.0", Backend: fb},
		updaterOpts: []pkgupdate.UpdaterOption{exeInspector, noopSmoke},
	}
	optsVerb.Output = "json"
	optsVerb.FormatExplicit = true
	require.NoError(t, optsVerb.Run(context.Background()))
	assert.Contains(t, errVerb.String(), "Checking releases for scafctl...")
	assert.Contains(t, errVerb.String(), "Downloading "+checksumName+"...")
	assert.Contains(t, errVerb.String(), "Extracting and validating binary...")
	var verbRes pkgupdate.Result
	require.NoError(t, json.Unmarshal(outVerb.Bytes(), &verbRes))
	assert.Equal(t, pkgupdate.StatusUpdated, verbRes.Status)
}

func buildMinimalTestBinaryBytes() []byte {
	buf := make([]byte, 256)
	buf[0] = 'M'
	buf[1] = 'Z'
	binary.LittleEndian.PutUint32(buf[0x3c:], 0x40)
	copy(buf[0x40:], []byte{'P', 'E', 0, 0})
	var machine uint16 = pe.IMAGE_FILE_MACHINE_AMD64
	if runtime.GOARCH == "arm64" {
		machine = pe.IMAGE_FILE_MACHINE_ARM64
	}
	binary.LittleEndian.PutUint16(buf[0x44:], machine)
	return buf
}

func buildTestArchiveBytes(t *testing.T, archiveName, entryName string, content []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	if filepath.Ext(archiveName) == ".zip" {
		zw := zip.NewWriter(&buf)
		fw, err := zw.Create(entryName)
		require.NoError(t, err)
		_, err = fw.Write(content)
		require.NoError(t, err)
		require.NoError(t, zw.Close())
		return buf.Bytes()
	}
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	require.NoError(t, tw.WriteHeader(&tar.Header{
		Name:     entryName,
		Mode:     0o600,
		Size:     int64(len(content)),
		Typeflag: tar.TypeReg,
	}))
	_, err := tw.Write(content)
	require.NoError(t, err)
	require.NoError(t, tw.Close())
	require.NoError(t, gz.Close())
	return buf.Bytes()
}

func TestCommandUpdate_SameMajorNoticeExplicitVersionAndHelpText(t *testing.T) {
	t.Parallel()

	pub := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	fb := &fakeBackend{
		releases: []pkgupdate.Release{
			{Tag: "v2.0.0", Version: "2.0.0", PublishedAt: pub, HTMLURL: "https://example.com/v2.0.0"},
			{Tag: "v1.3.0", Version: "1.3.0", PublishedAt: pub, HTMLURL: "https://example.com/v1.3.0"},
			{Tag: "v1.2.0", Version: "1.2.0", PublishedAt: pub, HTMLURL: "https://example.com/v1.2.0"},
		},
	}

	t.Run("--check human output uses package-manager guidance for newer major on externally managed installs", func(t *testing.T) {
		t.Parallel()
		ioBrew, outBrew, errBrew := terminal.NewTestIOStreams()
		optsBrew := &Options{
			IOStreams:  ioBrew,
			CliParams:  settings.NewCliParams(),
			BinaryName: "scafctl",
			Check:      true,
			Config: &pkgupdate.Config{
				BinaryName:     "scafctl",
				CurrentVersion: "1.3.0",
				Backend:        fb,
			},
			updaterOpts: []pkgupdate.UpdaterOption{
				pkgupdate.WithExecutableInspector(func(bin string) (pkgupdate.ExecutableInfo, error) {
					return pkgupdate.InspectExecutablePath("/opt/homebrew/bin/scafctl", "/opt/homebrew/Cellar/scafctl/1.3.0/bin/scafctl", bin), nil
				}),
			},
		}
		require.NoError(t, optsBrew.Run(context.Background()))
		assert.Empty(t, errBrew.String())
		assert.Contains(t, outBrew.String(), "Note: v2.0.0 is available -- upgrade via your package manager (brew upgrade oakwood-commons/tap/scafctl).")
		assert.NotContains(t, outBrew.String(), "scafctl update --version")

		ioGoRun, outGoRun, errGoRun := terminal.NewTestIOStreams()
		optsGoRun := &Options{
			IOStreams:  ioGoRun,
			CliParams:  settings.NewCliParams(),
			BinaryName: "scafctl",
			Check:      true,
			Config: &pkgupdate.Config{
				BinaryName:     "scafctl",
				CurrentVersion: "1.3.0",
				Backend:        fb,
			},
			updaterOpts: []pkgupdate.UpdaterOption{
				pkgupdate.WithExecutableInspector(func(bin string) (pkgupdate.ExecutableInfo, error) {
					return pkgupdate.InspectExecutablePath("/tmp/go-build123/b001/exe/scafctl", "/tmp/go-build123/b001/exe/scafctl", bin), nil
				}),
			},
		}
		require.NoError(t, optsGoRun.Run(context.Background()))
		assert.Empty(t, errGoRun.String())
		assert.Contains(t, outGoRun.String(), "Note: v2.0.0 is available.")
		assert.NotContains(t, outGoRun.String(), "scafctl update --version")
	})

	t.Run("forced update on Homebrew install preserves package-manager notice in Result", func(t *testing.T) {
		t.Parallel()
		ioStreams, stdout, stderr := terminal.NewTestIOStreams()
		opts := &Options{
			IOStreams:  ioStreams,
			CliParams:  settings.NewCliParams(),
			BinaryName: "mycli",
			Force:      true,
			DryRun:     true,
			Config: &pkgupdate.Config{
				BinaryName:     "mycli",
				CurrentVersion: "1.2.0",
				Backend: &fakeBackend{
					releases: []pkgupdate.Release{
						{Tag: "v2.0.0", Version: "2.0.0", PublishedAt: pub},
						{
							Tag:         "v1.3.0",
							Version:     "1.3.0",
							PublishedAt: pub,
							Assets: []pkgupdate.Asset{
								{Name: pkgupdate.ExpectedArchiveNames("mycli", "1.3.0", runtime.GOOS, runtime.GOARCH)[0], Size: 1024},
								{Name: "mycli_1.3.0_SHA256SUMS", Size: 64},
							},
						},
					},
				},
			},
			updaterOpts: []pkgupdate.UpdaterOption{
				pkgupdate.WithExecutableInspector(func(bin string) (pkgupdate.ExecutableInfo, error) {
					dir := t.TempDir()
					cellarPath := filepath.Join(dir, "opt", "homebrew", "Cellar", bin, "1.2.0", "bin", bin)
					require.NoError(t, os.MkdirAll(filepath.Dir(cellarPath), 0o700))
					require.NoError(t, os.WriteFile(cellarPath, []byte("bin"), 0o600))
					return pkgupdate.InspectExecutablePath("/opt/homebrew/bin/"+bin, cellarPath, bin), nil
				}),
			},
		}
		require.NoError(t, opts.Run(context.Background()))
		assert.Empty(t, stderr.String())
		assert.Contains(t, stdout.String(), "Note: v2.0.0 is available -- upgrade via your package manager (brew upgrade mycli).")
		assert.NotContains(t, stdout.String(), "mycli update --version")
	})

	t.Run("mounted command tree uses invocation prefix for self-update hints", func(t *testing.T) {
		t.Parallel()
		ioStreams, stdout, stderr := terminal.NewTestIOStreams()
		params := settings.NewCliParams()
		params.BinaryName = "acme"
		params.CommandPrefix = []string{"platform"}
		opts := &Options{
			IOStreams:  ioStreams,
			CliParams:  params,
			BinaryName: "acme",
			Check:      true,
			Config: &pkgupdate.Config{
				BinaryName:     "acme",
				CurrentVersion: "1.2.0",
				Backend:        fb,
			},
			updaterOpts: []pkgupdate.UpdaterOption{
				pkgupdate.WithExecutableInspector(func(bin string) (pkgupdate.ExecutableInfo, error) {
					return pkgupdate.InspectExecutablePath("/usr/local/bin/"+bin, "/usr/local/bin/"+bin, bin), nil
				}),
			},
		}
		require.NoError(t, opts.Run(context.Background()))
		assert.Empty(t, stderr.String())
		assert.Contains(t, stdout.String(), "Run 'acme platform update' to upgrade.")
		assert.Contains(t, stdout.String(), "Note: v2.0.0 is available -- run 'acme platform update --version 2.0.0' to upgrade across major versions.")

		// Explicit --check --version also uses mounted invocation prefix.
		ioVer, outVer, errVer := terminal.NewTestIOStreams()
		optsVer := &Options{
			IOStreams:  ioVer,
			CliParams:  params,
			BinaryName: "acme",
			Check:      true,
			Version:    "2.0.0",
			Config: &pkgupdate.Config{
				BinaryName:     "acme",
				CurrentVersion: "1.2.0",
				Backend:        fb,
			},
			updaterOpts: []pkgupdate.UpdaterOption{
				pkgupdate.WithExecutableInspector(func(bin string) (pkgupdate.ExecutableInfo, error) {
					return pkgupdate.InspectExecutablePath("/usr/local/bin/"+bin, "/usr/local/bin/"+bin, bin), nil
				}),
			},
		}
		require.NoError(t, optsVer.Run(context.Background()))
		assert.Empty(t, errVer.String())
		assert.Contains(t, outVer.String(), "Run 'acme platform update --version 2.0.0' to upgrade.")
	})

	t.Run("--check human output shows newer major notice when same-major update exists", func(t *testing.T) {
		t.Parallel()
		ioStreams, stdout, stderr := terminal.NewTestIOStreams()
		cmd := CommandUpdate(settings.NewCliParams(), ioStreams, "mycli", &pkgupdate.Config{
			BinaryName:     "mycli",
			CurrentVersion: "1.2.0",
			Backend:        fb,
		})
		cmd.SetArgs([]string{"--check"})
		require.NoError(t, cmd.Execute())
		assert.Empty(t, stderr.String())
		assert.Contains(t, stdout.String(), "1.2.0 -> 1.3.0")
		assert.Contains(t, stdout.String(), "Run 'mycli update' to upgrade.")
		assert.Contains(t, stdout.String(), "Note: v2.0.0 is available -- run 'mycli update --version 2.0.0' to upgrade across major versions.")
	})

	t.Run("--check human output shows newer major notice when current major is up to date", func(t *testing.T) {
		t.Parallel()
		ioStreams, stdout, stderr := terminal.NewTestIOStreams()
		cmd := CommandUpdate(settings.NewCliParams(), ioStreams, "scafctl", &pkgupdate.Config{
			BinaryName:     "scafctl",
			CurrentVersion: "1.3.0",
			Backend:        fb,
		})
		cmd.SetArgs([]string{"--check"})
		require.NoError(t, cmd.Execute())
		assert.Empty(t, stderr.String())
		assert.Contains(t, stdout.String(), "scafctl 1.3.0 is up to date (latest: 1.3.0).")
		assert.Contains(t, stdout.String(), "Note: v2.0.0 is available -- run 'scafctl update --version 2.0.0' to upgrade across major versions.")
	})

	t.Run("--check --version 2.0.0 suggests explicit --version upgrade command", func(t *testing.T) {
		t.Parallel()
		ioStreams, stdout, stderr := terminal.NewTestIOStreams()
		cmd := CommandUpdate(settings.NewCliParams(), ioStreams, "scafctl", &pkgupdate.Config{
			BinaryName:     "scafctl",
			CurrentVersion: "1.2.0",
			Backend:        fb,
		})
		cmd.SetArgs([]string{"--check", "--version", "2.0.0"})
		require.NoError(t, cmd.Execute())
		assert.Empty(t, stderr.String())
		assert.Contains(t, stdout.String(), "1.2.0 -> 2.0.0")
		assert.Contains(t, stdout.String(), "Run 'scafctl update --version 2.0.0' to upgrade.")
		assert.NotContains(t, stdout.String(), "Note: v2.0.0")
	})

	t.Run("--check -o json includes newerMajorVersion on clean stdout", func(t *testing.T) {
		t.Parallel()
		ioStreams, stdout, stderr := terminal.NewTestIOStreams()
		cmd := CommandUpdate(settings.NewCliParams(), ioStreams, "scafctl", &pkgupdate.Config{
			BinaryName:     "scafctl",
			CurrentVersion: "1.3.0",
			Backend:        fb,
		})
		cmd.SetArgs([]string{"--check", "-o", "json"})
		require.NoError(t, cmd.Execute())
		assert.Empty(t, stderr.String())
		var decoded pkgupdate.CheckResult
		require.NoError(t, json.Unmarshal(stdout.Bytes(), &decoded))
		assert.Equal(t, "1.3.0", decoded.LatestVersion)
		assert.False(t, decoded.UpdateAvailable)
		assert.Equal(t, "2.0.0", decoded.NewerMajorVersion)
	})

	t.Run("--list keeps showing next-major releases when no VersionConstraint is configured", func(t *testing.T) {
		t.Parallel()
		ioStreams, stdout, stderr := terminal.NewTestIOStreams()
		cmd := CommandUpdate(settings.NewCliParams(), ioStreams, "scafctl", &pkgupdate.Config{
			BinaryName:     "scafctl",
			CurrentVersion: "1.2.0",
			Backend:        fb,
		})
		cmd.SetArgs([]string{"--list", "-o", "json"})
		require.NoError(t, cmd.Execute())
		assert.Empty(t, stderr.String())
		var entries []pkgupdate.VersionEntry
		require.NoError(t, json.Unmarshal(stdout.Bytes(), &entries))
		require.Len(t, entries, 3)
		assert.Equal(t, "2.0.0", entries[0].Version)
	})

	t.Run("human update up-to-date surfaces newer major notice", func(t *testing.T) {
		t.Parallel()
		exePath := filepath.Join(t.TempDir(), "mycli")
		require.NoError(t, os.WriteFile(exePath, []byte("bin"), 0o600))
		ioStreams, stdout, stderr := terminal.NewTestIOStreams()
		opts := &Options{
			IOStreams:  ioStreams,
			CliParams:  settings.NewCliParams(),
			BinaryName: "mycli",
			Config: &pkgupdate.Config{
				BinaryName:     "mycli",
				CurrentVersion: "1.3.0",
				Backend:        fb,
			},
			updaterOpts: []pkgupdate.UpdaterOption{
				pkgupdate.WithExecutableInspector(func(_ string) (pkgupdate.ExecutableInfo, error) {
					return pkgupdate.InspectExecutablePath(exePath, exePath, "mycli"), nil
				}),
			},
		}
		require.NoError(t, opts.Run(context.Background()))
		assert.Empty(t, stderr.String())
		assert.Contains(t, stdout.String(), "mycli 1.3.0 is already up to date")
		assert.Contains(t, stdout.String(), "Note: v2.0.0 is available -- run 'mycli update --version 2.0.0' to upgrade across major versions.")
	})

	t.Run("help text documents same-major default, --version targeting, and --force scope", func(t *testing.T) {
		t.Parallel()
		ioStreams, _, _ := terminal.NewTestIOStreams()
		cmd := CommandUpdate(settings.NewCliParams(), ioStreams, "scafctl", pkgupdate.DefaultScafctlConfig("scafctl", "1.0.0"))
		assert.Contains(t, cmd.Long, "currently installed major version")
		assert.Contains(t, cmd.Long, "--version")

		verFlag := cmd.Flags().Lookup("version")
		require.NotNil(t, verFlag)
		assert.Contains(t, verFlag.Usage, "next-major")

		forceFlag := cmd.Flags().Lookup("force")
		require.NotNil(t, forceFlag)
		assert.Contains(t, forceFlag.Usage, "implicit downgrade")
	})
}

func BenchmarkCommandUpdate_Construction(b *testing.B) {
	ioStreams, _, _ := terminal.NewTestIOStreams()
	cliParams := settings.NewCliParams()
	cfg := pkgupdate.DefaultScafctlConfig("scafctl", "1.0.0")
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		_ = CommandUpdate(cliParams, ioStreams, "scafctl", cfg)
	}
}
