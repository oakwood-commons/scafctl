// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package update

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/oakwood-commons/scafctl/pkg/settings"
)

const (
	backupIndexFileName  = "index.json"
	staleSessionMaxAge   = 24 * time.Hour
	sessionRandomByteLen = 4
	maxSmokeOutputBytes  = 1 << 20
)

// ErrRecoveryFailed indicates that activating the staged binary failed and
// restoring the previous executable into its original location also failed, so
// callers must retain any XDG rollback backup on disk.
var ErrRecoveryFailed = errors.New("executable recovery failed")

// SmokeCheckFunc validates a staged binary before atomic replacement is
// committed.
type SmokeCheckFunc func(ctx context.Context, stagedBinaryPath string) error

// BackupEntry records metadata about a backed-up executable in
// XDG_DATA_HOME/<binary>/backups/.
type BackupEntry struct {
	BackupPath       string    `json:"backupPath" yaml:"backupPath" doc:"Filesystem path to the backup binary" maxLength:"1024" example:"/home/user/.local/share/scafctl/backups/scafctl-1.1.0-1700000000000"`
	TargetPath       string    `json:"targetPath" yaml:"targetPath" doc:"Original resolved executable path" maxLength:"1024" example:"/usr/local/bin/scafctl"`
	PreviousVersion  string    `json:"previousVersion" yaml:"previousVersion" doc:"Version of the backed-up binary" maxLength:"128" example:"1.1.0"`
	UpdatedToVersion string    `json:"updatedToVersion" yaml:"updatedToVersion" doc:"Version installed when the backup was created" maxLength:"128" example:"1.2.0"`
	CreatedAt        time.Time `json:"createdAt" yaml:"createdAt" doc:"Timestamp when the backup was recorded"`
}

// DefaultSmokeCheck executes '<stagedPath> version --offline -o json' with
// DefaultSmokeTimeout and verifies exit code 0 and parseable JSON output.
// If the target binary predates the --offline flag (for example when downgrading
// or rolling back to an earlier release), it falls back to
// 'version --quiet -o json' so legacy network warnings do not pollute stdout.
func DefaultSmokeCheck(ctx context.Context, stagedPath string) error {
	exePath, absErr := filepath.Abs(stagedPath)
	if absErr != nil {
		return fmt.Errorf("resolving staged binary path: %w", absErr)
	}
	argv0 := filepath.Base(exePath)

	outBytes, errText, err := runStagedProcess(ctx, exePath, []string{argv0, "version", "--offline", "-o", "json"})
	if err != nil && strings.Contains(errText, "unknown flag: --offline") {
		outBytes, errText, err = runStagedProcess(ctx, exePath, []string{argv0, "version", "--quiet", "-o", "json"})
	}
	if err != nil {
		if errText != "" {
			return fmt.Errorf("staged binary smoke-check failed (%w): %s", err, errText)
		}
		return fmt.Errorf("staged binary smoke-check failed: %w", err)
	}

	var parsed map[string]any
	if err := json.Unmarshal(outBytes, &parsed); err != nil {
		return fmt.Errorf("staged binary emitted invalid version JSON during smoke-check: %w", err)
	}
	return nil
}

func runStagedProcess(ctx context.Context, exePath string, argv []string) ([]byte, string, error) {
	smokeCtx, cancel := context.WithTimeout(ctx, DefaultSmokeTimeout)
	defer cancel()

	devNull, err := os.Open(os.DevNull)
	if err != nil {
		return nil, "", err
	}
	defer devNull.Close()

	outR, outW, err := os.Pipe()
	if err != nil {
		return nil, "", err
	}
	errR, errW, err := os.Pipe()
	if err != nil {
		_ = outR.Close()
		_ = outW.Close()
		return nil, "", err
	}

	proc, startErr := os.StartProcess(exePath, argv, &os.ProcAttr{
		Files: []*os.File{devNull, outW, errW},
	})
	_ = outW.Close()
	_ = errW.Close()
	if startErr != nil {
		_ = outR.Close()
		_ = errR.Close()
		return nil, "", startErr
	}

	stopKill := context.AfterFunc(smokeCtx, func() {
		_ = proc.Kill()
	})
	defer stopKill()

	var stdoutBytes, stderrBytes []byte
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		stdoutBytes, _ = io.ReadAll(io.LimitReader(outR, maxSmokeOutputBytes))
		_ = outR.Close()
	}()
	go func() {
		defer wg.Done()
		stderrBytes, _ = io.ReadAll(io.LimitReader(errR, maxSmokeOutputBytes))
		_ = errR.Close()
	}()

	state, waitErr := proc.Wait()
	wg.Wait()

	errStr := strings.TrimSpace(string(stderrBytes))
	if waitErr != nil {
		return stdoutBytes, errStr, waitErr
	}
	if !state.Success() {
		return stdoutBytes, errStr, fmt.Errorf("exit status %d", state.ExitCode())
	}
	return stdoutBytes, errStr, nil
}

// CleanupStaleOldExecutable opportunistically removes a leftover Windows
// '<exe>.old.exe' from a prior self-update on normal CLI startup. On non-Windows
// platforms or latency-sensitive stdio subcommands (credential helpers, MCP,
// LSP, API server), this is an immediate no-op.
func CleanupStaleOldExecutable(args []string) {
	if ShouldSkipOldExeCleanup(args) {
		return
	}
	cleanupPlatformStaleArtifacts()
}

// ShouldSkipOldExeCleanup reports whether process argv invokes a hot credential
// helper or stdio/server subcommand that must avoid startup filesystem probes.
func ShouldSkipOldExeCleanup(args []string) bool {
	if len(args) == 0 {
		return false
	}
	prog := strings.ToLower(filepath.Base(strings.ReplaceAll(args[0], `\`, `/`)))
	prog = strings.TrimSuffix(prog, ".exe")
	if strings.HasPrefix(prog, "docker-credential-") || strings.HasPrefix(prog, "git-credential-") {
		return true
	}

	for i := 1; i < len(args); i++ {
		tok := args[i]
		if tok == "--" {
			break
		}
		if strings.HasPrefix(tok, "-") {
			// Skip value argument for known flags that take a value without '='.
			if (tok == "-C" || tok == "--cwd" || tok == "--config" || tok == "--log-level" || tok == "--log-format" || tok == "--log-file" || tok == "--auth-profile") && i+1 < len(args) {
				i++
			}
			continue
		}
		switch strings.ToLower(tok) {
		case "credential-helper", "git-credential", "mcp", "lsp", "serve", "doctor", "diagnose":
			return true
		default:
			return false
		}
	}
	return false
}

// createUpdateSessionDir creates an isolated temporary session directory under
// XDG_CACHE_HOME/<binary>/update-sessions/ and prunes stale sessions older than
// 24 hours on a best-effort basis.
func createUpdateSessionDir(binaryName string) (string, error) {
	baseDir := SessionsBaseDirFor(binaryName)
	if err := os.MkdirAll(baseDir, 0o700); err != nil {
		return "", fmt.Errorf("creating update sessions directory %s: %w", baseDir, err)
	}

	pruneStaleSessions(baseDir, time.Now().Add(-staleSessionMaxAge))

	var rnd [sessionRandomByteLen]byte
	_, _ = rand.Read(rnd[:])
	sessionName := fmt.Sprintf("%s-%s", time.Now().UTC().Format("20060102T150405Z"), hex.EncodeToString(rnd[:]))
	sessionDir := filepath.Join(baseDir, sessionName)
	if err := os.MkdirAll(sessionDir, 0o700); err != nil {
		return "", fmt.Errorf("creating update session directory %s: %w", sessionDir, err)
	}
	return sessionDir, nil
}

func pruneStaleSessions(baseDir string, cutoff time.Time) {
	entries, err := os.ReadDir(baseDir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		info, infoErr := entry.Info()
		if infoErr != nil {
			continue
		}
		if info.ModTime().Before(cutoff) {
			_ = os.RemoveAll(filepath.Join(baseDir, entry.Name()))
		}
	}
}

// StageBackup copies currentExecutablePath into XDG_DATA_HOME/<binary>/backups/
// without modifying index.json or pruning existing backups yet. Call
// CommitBackup once executable activation succeeds (or if recovery fails) so
// aborted updates never discard prior rollback history.
func StageBackup(binaryName, currentExecutablePath, previousVersion, updatedToVersion string) (BackupEntry, error) {
	backupsDir := BackupsDirFor(binaryName)
	if err := os.MkdirAll(backupsDir, 0o700); err != nil {
		return BackupEntry{}, fmt.Errorf("creating backups directory %s: %w", backupsDir, err)
	}

	sanitizedBin := settings.SanitizeBinaryName(binaryName)
	safeVer := settings.SanitizeBinaryName(NormalizeVersion(previousVersion))
	if safeVer == "" {
		safeVer = "unknown"
	}
	ext := ""
	if strings.EqualFold(filepath.Ext(currentExecutablePath), ".exe") {
		ext = ".exe"
	}
	now := time.Now().UTC()
	var backupPath string
	var copyErr error
	for range 5 {
		var rnd [sessionRandomByteLen]byte
		if _, randErr := rand.Read(rnd[:]); randErr != nil {
			return BackupEntry{}, fmt.Errorf("generating unique backup suffix: %w", randErr)
		}
		backupFileName := fmt.Sprintf("%s-%s-%d-%s%s", sanitizedBin, safeVer, now.UnixMilli(), hex.EncodeToString(rnd[:]), ext)
		backupPath = filepath.Join(backupsDir, backupFileName)
		copyErr = copyFileWithFlags(currentExecutablePath, backupPath, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0o600)
		if !errors.Is(copyErr, os.ErrExist) {
			break
		}
	}
	if copyErr != nil {
		return BackupEntry{}, fmt.Errorf("backing up current executable: %w", copyErr)
	}

	return BackupEntry{
		BackupPath:       backupPath,
		TargetPath:       currentExecutablePath,
		PreviousVersion:  previousVersion,
		UpdatedToVersion: updatedToVersion,
		CreatedAt:        now,
	}, nil
}

// CommitBackup records a staged BackupEntry at the head of index.json and
// prunes older backups for the same installation path beyond maxBackups only
// after the updated index has been durably persisted on disk. Shared backup
// index mutations are serialized across installations sharing binaryName.
func CommitBackup(binaryName string, entry BackupEntry, maxBackups int) error {
	return CommitBackupContext(context.Background(), binaryName, entry, maxBackups)
}

// CommitBackupContext is the context-aware variant of CommitBackup.
func CommitBackupContext(ctx context.Context, binaryName string, entry BackupEntry, maxBackups int) error {
	if maxBackups <= 0 {
		maxBackups = DefaultMaxBackups
	}
	backupsDir := BackupsDirFor(binaryName)
	if err := os.MkdirAll(backupsDir, 0o700); err != nil {
		return fmt.Errorf("creating backups directory %s: %w", backupsDir, err)
	}

	unlockStore, lockErr := acquireDirFileLock(ctx, backupsDir, ".backups.lock", false)
	if lockErr != nil {
		return fmt.Errorf("acquiring backup index lock in %s: %w", backupsDir, lockErr)
	}
	defer unlockStore()

	existing, loadErr := loadBackupEntries(backupsDir)
	if loadErr != nil && !errors.Is(loadErr, os.ErrNotExist) {
		return fmt.Errorf("reading existing backup index: %w", loadErr)
	}

	allCandidates := slices.Concat([]BackupEntry{entry}, existing)
	retained := make([]BackupEntry, 0, len(allCandidates))
	var pruned []BackupEntry
	targetClean := cleanTargetPath(entry.TargetPath)
	sameTargetCount := 0

	for _, cand := range allCandidates {
		if cleanTargetPath(cand.TargetPath) == targetClean {
			sameTargetCount++
			if sameTargetCount > maxBackups {
				pruned = append(pruned, cand)
				continue
			}
		}
		retained = append(retained, cand)
	}

	if err := writeBackupEntries(backupsDir, retained); err != nil {
		return fmt.Errorf("recording backup index: %w", err)
	}

	for _, stale := range pruned {
		if stale.BackupPath != "" && stale.BackupPath != entry.BackupPath {
			_ = os.Remove(stale.BackupPath)
		}
	}
	return nil
}

// SaveBackup copies currentExecutablePath into XDG_DATA_HOME/<binary>/backups/,
// records it at the head of index.json, and prunes older backups beyond
// maxBackups.
func SaveBackup(binaryName, currentExecutablePath, previousVersion, updatedToVersion string, maxBackups int) (BackupEntry, error) {
	entry, err := StageBackup(binaryName, currentExecutablePath, previousVersion, updatedToVersion)
	if err != nil {
		return BackupEntry{}, err
	}
	if err := CommitBackup(binaryName, entry, maxBackups); err != nil {
		_ = os.Remove(entry.BackupPath)
		return BackupEntry{}, err
	}
	return entry, nil
}

// LoadLatestBackup returns the most recent valid BackupEntry for binaryName, or
// ErrNoBackupAvailable when none exists.
func LoadLatestBackup(binaryName string) (BackupEntry, error) {
	return LoadLatestBackupForTarget(binaryName, "")
}

// LoadLatestBackupForTarget returns the most recent valid BackupEntry recorded
// for targetPath (when non-empty) under binaryName, or ErrNoBackupAvailable
// when none exists. Corrupt or unreadable index files return a non-nil error.
func LoadLatestBackupForTarget(binaryName, targetPath string) (BackupEntry, error) {
	backupsDir := BackupsDirFor(binaryName)
	entries, err := loadBackupEntries(backupsDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return BackupEntry{}, ErrNoBackupAvailable
		}
		return BackupEntry{}, fmt.Errorf("reading backup index: %w", err)
	}
	if len(entries) == 0 {
		return BackupEntry{}, ErrNoBackupAvailable
	}

	wantTarget := cleanTargetPath(targetPath)
	for _, entry := range entries {
		if entry.BackupPath == "" {
			continue
		}
		if wantTarget != "" && entry.TargetPath != "" && cleanTargetPath(entry.TargetPath) != wantTarget {
			continue
		}
		if info, statErr := os.Stat(entry.BackupPath); statErr == nil && !info.IsDir() {
			return entry, nil
		}
	}
	return BackupEntry{}, ErrNoBackupAvailable
}

// RemoveBackupEntry removes backupPath from index.json under the shared backup
// store lock and then unlinks the backup file from disk.
func RemoveBackupEntry(binaryName, backupPath string) {
	_ = RemoveBackupEntryContext(context.Background(), binaryName, backupPath)
}

// RemoveBackupEntryContext removes backupPath from index.json under the shared
// backup store lock and unlinks backupPath from disk.
func RemoveBackupEntryContext(ctx context.Context, binaryName, backupPath string) error {
	if backupPath == "" {
		return nil
	}
	backupsDir := BackupsDirFor(binaryName)
	if err := os.MkdirAll(backupsDir, 0o700); err != nil {
		return err
	}

	unlockStore, lockErr := acquireDirFileLock(ctx, backupsDir, ".backups.lock", false)
	if lockErr != nil {
		return fmt.Errorf("acquiring backup index lock in %s: %w", backupsDir, lockErr)
	}
	defer unlockStore()

	entries, err := loadBackupEntries(backupsDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			_ = os.Remove(backupPath)
			return nil
		}
		return fmt.Errorf("reading backup index: %w", err)
	}
	filtered := make([]BackupEntry, 0, len(entries))
	for _, e := range entries {
		if e.BackupPath != backupPath {
			filtered = append(filtered, e)
		}
	}
	if err := writeBackupEntries(backupsDir, filtered); err != nil {
		return fmt.Errorf("updating backup index: %w", err)
	}
	_ = os.Remove(backupPath)
	return nil
}

func cleanTargetPath(p string) string {
	if strings.TrimSpace(p) == "" {
		return ""
	}
	return filepath.Clean(p)
}

func loadBackupEntries(backupsDir string) ([]BackupEntry, error) {
	root, err := os.OpenRoot(backupsDir)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()

	f, err := root.Open(backupIndexFileName)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	raw, err := io.ReadAll(io.LimitReader(f, 1<<20))
	if err != nil {
		return nil, err
	}
	var entries []BackupEntry
	if err := json.Unmarshal(raw, &entries); err != nil {
		return nil, err
	}
	return entries, nil
}

func writeBackupEntries(backupsDir string, entries []BackupEntry) error {
	raw, err := json.MarshalIndent(entries, "", "  ")
	if err != nil {
		return err
	}
	indexPath := filepath.Join(backupsDir, backupIndexFileName)
	tmpFile, err := os.CreateTemp(backupsDir, ".index-*")
	if err != nil {
		return err
	}
	tmpPath := tmpFile.Name()
	if _, err := tmpFile.Write(raw); err != nil {
		_ = tmpFile.Close()
		_ = os.Remove(tmpPath)
		return err
	}
	if err := tmpFile.Sync(); err != nil {
		_ = tmpFile.Close()
		_ = os.Remove(tmpPath)
		return err
	}
	if err := tmpFile.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	if err := os.Chmod(tmpPath, 0o600); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	if err := os.Rename(tmpPath, indexPath); err != nil {
		_ = os.Remove(indexPath)
		if retryErr := os.Rename(tmpPath, indexPath); retryErr != nil {
			_ = os.Remove(tmpPath)
			return retryErr
		}
	}
	return nil
}

func copyFileExact(srcPath, dstPath string, perm os.FileMode) error {
	return copyFileWithFlags(srcPath, dstPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, perm)
}

func copyFileWithFlags(srcPath, dstPath string, openFlags int, perm os.FileMode) error {
	srcRoot, err := os.OpenRoot(filepath.Dir(srcPath))
	if err != nil {
		return err
	}
	defer func() { _ = srcRoot.Close() }()

	src, err := srcRoot.Open(filepath.Base(srcPath))
	if err != nil {
		return err
	}
	defer src.Close()

	dstRoot, err := os.OpenRoot(filepath.Dir(dstPath))
	if err != nil {
		return err
	}
	defer func() { _ = dstRoot.Close() }()

	dstName := filepath.Base(dstPath)
	dst, err := dstRoot.OpenFile(dstName, openFlags, perm)
	if err != nil {
		return err
	}

	if _, err := io.Copy(dst, src); err != nil {
		_ = dst.Close()
		_ = dstRoot.Remove(dstName)
		return err
	}
	if err := dst.Sync(); err != nil {
		_ = dst.Close()
		_ = dstRoot.Remove(dstName)
		return err
	}
	if err := dst.Close(); err != nil {
		_ = dstRoot.Remove(dstName)
		return err
	}
	return nil
}

func restoreUnixBackup(backupPath, resolvedTargetPath string, perm os.FileMode) error {
	targetDir := filepath.Dir(resolvedTargetPath)
	tmpFile, err := os.CreateTemp(targetDir, ".rollback-*")
	if err != nil {
		return err
	}
	tmpPath := tmpFile.Name()
	_ = tmpFile.Close()
	if err := copyFileExact(backupPath, tmpPath, perm); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	if err := os.Chmod(tmpPath, perm); err != nil { //nolint:gosec // restoring executable mode
		_ = os.Remove(tmpPath)
		return err
	}
	if err := os.Rename(tmpPath, resolvedTargetPath); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	return nil
}
