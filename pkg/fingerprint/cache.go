// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package fingerprint

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/oakwood-commons/scafctl/pkg/fs"
	"github.com/oakwood-commons/scafctl/pkg/state"
)

var (
	errCacheLockBusy   = errors.New("fingerprint cache lock busy")
	inProcessCacheLock sync.Map // map[string]chan struct{}
)

const cacheLockTimeout = 15 * time.Second

// CacheFilePath returns the deterministic XDG fingerprint cache file path for a
// local solution file and working directory. Both paths are canonicalized
// (resolving symlinks when possible) so invocations via relative paths or
// symlinked directories share the same cache entry while runs from distinct
// working directories remain isolated.
func CacheFilePath(cacheDir, solutionPath, cwd string) string {
	canonCwd := canonicalPath(cwd)
	if solutionPath != "" && !filepath.IsAbs(solutionPath) && canonCwd != "" {
		solutionPath = filepath.Join(canonCwd, solutionPath)
	}
	canonSol := canonicalPath(solutionPath)
	sum := sha256.Sum256([]byte(canonSol + "\x00" + canonCwd))
	return filepath.Join(cacheDir, hex.EncodeToString(sum[:])+".json")
}

func canonicalPath(p string) string {
	if p == "" {
		return ""
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		abs = p
	}
	if resolved, evalErr := filepath.EvalSymlinks(abs); evalErr == nil {
		return filepath.Clean(resolved)
	}
	return filepath.Clean(abs)
}

// LoadCacheReadOnly loads persisted action fingerprints from cacheFile without
// creating directories or writing to disk. Missing or corrupt cache files
// fail open to a fresh empty state.Data so execution proceeds cleanly.
func LoadCacheReadOnly(cacheFile string) *state.Data {
	if cacheFile == "" {
		return state.NewData()
	}
	raw, err := fs.ReadFileConfined(cacheFile)
	if err != nil || len(raw) == 0 {
		return state.NewData()
	}
	var data state.Data
	if unmarshalErr := json.Unmarshal(raw, &data); unmarshalErr != nil {
		return state.NewData()
	}
	if data.SchemaVersion == 0 {
		data.SchemaVersion = state.SchemaVersionCurrent
	}
	if data.Parameters == nil {
		data.Parameters = make(map[string]any)
	}
	if data.Resolvers == nil {
		data.Resolvers = make(map[string]*state.PersistedEntry)
	}
	if data.Fingerprints == nil {
		data.Fingerprints = make(map[string]*state.FingerprintEntry)
	}
	if data.Command.Parameters == nil {
		data.Command.Parameters = make(map[string]string)
	}
	return &data
}

// SaveCache atomically merges all action fingerprints recorded on checker
// during the current run into cacheFile. If zero actions recorded fingerprints,
// nothing is written. Existing entries for other actions in cacheFile are
// preserved so targeted 'run action <name>' runs never clobber sibling actions.
func SaveCache(cacheFile string, checker *Checker, solutionName string) error {
	if cacheFile == "" || checker == nil {
		return nil
	}
	recorded := checker.RecordedActions()
	if len(recorded) == 0 {
		return nil
	}

	cleanFile := filepath.Clean(cacheFile)
	if abs, absErr := filepath.Abs(cleanFile); absErr == nil {
		cleanFile = abs
	}
	dir, base := filepath.Dir(cleanFile), filepath.Base(cleanFile)
	if err := os.MkdirAll(dir, 0o700); err != nil { //nolint:gosec // G703: cacheFile directory is derived from XDG cache home
		return fmt.Errorf("creating fingerprint cache directory %s: %w", dir, err)
	}

	unlock, lockErr := acquireCacheFileLock(cleanFile, dir, base)
	if lockErr != nil {
		return fmt.Errorf("locking fingerprint cache %s: %w", cacheFile, lockErr)
	}
	defer unlock()

	merged := LoadCacheReadOnly(cleanFile)
	checker.mu.RLock()
	for _, actionName := range recorded {
		copyActionFingerprintEntries(merged, checker.stateData, actionName)
	}
	checker.mu.RUnlock()

	now := time.Now().UTC()
	if solutionName != "" {
		merged.Metadata.Solution = solutionName
	}
	if merged.Metadata.CreatedAt.IsZero() {
		merged.Metadata.CreatedAt = now
	}
	merged.Metadata.LastUpdatedAt = now

	encoded, err := json.MarshalIndent(merged, "", "  ")
	if err != nil {
		return fmt.Errorf("marshaling fingerprint cache: %w", err)
	}
	encoded = append(encoded, '\n')
	if err := fs.WriteFileAtomic(cleanFile, encoded, 0o600); err != nil {
		return fmt.Errorf("writing fingerprint cache %s: %w", cacheFile, err)
	}
	return nil
}

func acquireCacheFileLock(cleanFile, dir, base string) (func(), error) {
	ch := make(chan struct{}, 1)
	actual, _ := inProcessCacheLock.LoadOrStore(cleanFile, ch)
	sem, ok := actual.(chan struct{})
	if !ok {
		sem = ch
	}
	deadline := time.Now().Add(cacheLockTimeout)
	memTimer := time.NewTimer(cacheLockTimeout)
	select {
	case sem <- struct{}{}:
		memTimer.Stop()
	case <-memTimer.C:
		return nil, errors.New("timed out waiting for in-process fingerprint cache lock")
	}
	unlockMem := func() { <-sem }

	root, err := os.OpenRoot(dir)
	if err != nil {
		unlockMem()
		return nil, err
	}
	lockFile, err := root.OpenFile("."+base+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	_ = root.Close()
	if err != nil {
		unlockMem()
		return nil, err
	}

	wait := 2 * time.Millisecond
	const maxWait = 25 * time.Millisecond
	for {
		fErr := tryLockCacheFile(lockFile)
		if fErr == nil {
			return func() {
				_ = unlockCacheFile(lockFile)
				_ = lockFile.Close()
				unlockMem()
			}, nil
		}
		if !errors.Is(fErr, errCacheLockBusy) {
			_ = lockFile.Close()
			unlockMem()
			return nil, fErr
		}
		if time.Now().After(deadline) {
			_ = lockFile.Close()
			unlockMem()
			return nil, fmt.Errorf("timed out waiting for fingerprint cache lock: %w", fErr)
		}
		time.Sleep(wait)
		if wait < maxWait {
			wait *= 2
			if wait > maxWait {
				wait = maxWait
			}
		}
	}
}

func copyActionFingerprintEntries(dst, src *state.Data, actionName string) {
	if dst == nil {
		return
	}
	if dst.Fingerprints == nil {
		dst.Fingerprints = make(map[string]*state.FingerprintEntry)
	}
	for _, key := range []string{sourcesKey(actionName), generatesKey(actionName), inputsKey(actionName)} {
		if src != nil && src.Fingerprints != nil {
			if entry, ok := src.Fingerprints[key]; ok && entry != nil {
				cp := *entry
				dst.Fingerprints[key] = &cp
				continue
			}
		}
		delete(dst.Fingerprints, key)
	}
}
