// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package fingerprint

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/oakwood-commons/scafctl/pkg/state"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCacheFilePath_CanonicalAndCwdScoped(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	realRepo := filepath.Join(root, "real-repo")
	require.NoError(t, os.MkdirAll(filepath.Join(realRepo, "sub"), 0o755))
	solPath := filepath.Join(realRepo, "actions.yaml")
	require.NoError(t, os.WriteFile(solPath, []byte("kind: Solution\n"), 0o600))

	cacheDir := filepath.Join(root, "cache")

	// Relative dots normalize to the same hash as the canonical path.
	p1 := CacheFilePath(cacheDir, solPath, realRepo)
	p2 := CacheFilePath(cacheDir, filepath.Join(realRepo, "sub", "..", "actions.yaml"), realRepo)
	assert.Equal(t, p1, p2)

	// Relative solutionPath resolves against cwd rather than process os.Getwd().
	pRel := CacheFilePath(cacheDir, "actions.yaml", realRepo)
	assert.Equal(t, p1, pRel)

	// Different CWD produces a distinct cache file.
	p3 := CacheFilePath(cacheDir, solPath, filepath.Join(realRepo, "sub"))
	assert.NotEqual(t, p1, p3)

	// Symlink to repo resolves to the same cache file as realRepo.
	linkRepo := filepath.Join(root, "link-repo")
	if err := os.Symlink(realRepo, linkRepo); err == nil {
		pLink := CacheFilePath(cacheDir, filepath.Join(linkRepo, "actions.yaml"), linkRepo)
		assert.Equal(t, p1, pLink)
	}
}

func TestLoadAndSaveCache_ReadMergeWriteAndCorruptFailOpen(t *testing.T) {
	t.Parallel()

	workDir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(workDir, "a.txt"), []byte("alpha"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(workDir, "b.txt"), []byte("beta"), 0o600))

	cacheDir := filepath.Join(t.TempDir(), "fingerprints")
	cacheFile := CacheFilePath(cacheDir, filepath.Join(workDir, "actions.yaml"), workDir)

	// Missing file loads empty state without creating cacheDir.
	emptyData := LoadCacheReadOnly(cacheFile)
	assert.Empty(t, emptyData.Fingerprints)
	_, statErr := os.Stat(cacheDir)
	assert.True(t, os.IsNotExist(statErr), "LoadCacheReadOnly must not create directories")

	// SaveCache with zero recorded actions writes nothing.
	idleChecker := NewChecker(emptyData)
	require.NoError(t, SaveCache(cacheFile, idleChecker, "test-sol"))
	_, statErr = os.Stat(cacheFile)
	assert.True(t, os.IsNotExist(statErr))

	// Run 1 records actionA.
	c1 := NewChecker(LoadCacheReadOnly(cacheFile))
	require.NoError(t, c1.Record(context.Background(), "actionA", []string{"a.txt"}, nil, workDir, map[string]any{"k": "v1"}))
	require.NoError(t, SaveCache(cacheFile, c1, "test-sol"))
	assert.FileExists(t, cacheFile)

	// Run 2 records actionB from an earlier snapshot: atomic read-merge-write keeps actionA intact!
	c2 := NewChecker(state.NewData())
	require.NoError(t, c2.Record(context.Background(), "actionB", []string{"b.txt"}, nil, workDir, map[string]any{"k": "v2"}))
	require.NoError(t, SaveCache(cacheFile, c2, "test-sol"))

	reloaded := LoadCacheReadOnly(cacheFile)
	checkBoth := NewChecker(reloaded)
	resA, err := checkBoth.Check(context.Background(), "actionA", []string{"a.txt"}, nil, workDir, map[string]any{"k": "v1"})
	require.NoError(t, err)
	assert.False(t, resA.Stale, "actionA fingerprint must survive actionB merge")

	resB, err := checkBoth.Check(context.Background(), "actionB", []string{"b.txt"}, nil, workDir, map[string]any{"k": "v2"})
	require.NoError(t, err)
	assert.False(t, resB.Stale)

	// Corrupt cache file fails open on read and recovers on next SaveCache.
	require.NoError(t, os.WriteFile(cacheFile, []byte("{corrupt-json"), 0o600))
	corruptLoaded := LoadCacheReadOnly(cacheFile)
	assert.Empty(t, corruptLoaded.Fingerprints)

	cRecover := NewChecker(corruptLoaded)
	require.NoError(t, cRecover.Record(context.Background(), "actionA", []string{"a.txt"}, nil, workDir, nil))
	require.NoError(t, SaveCache(cacheFile, cRecover, "test-sol"))
	recovered := LoadCacheReadOnly(cacheFile)
	assert.NotEmpty(t, recovered.Fingerprints)
}

func TestChecker_ConcurrentCheckAndRecord(t *testing.T) {
	t.Parallel()

	workDir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(workDir, "src.go"), []byte("package p\n"), 0o600))

	checker := NewChecker(state.NewData())
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			actName := "act-" + string(rune('a'+id))
			_, err := checker.Check(context.Background(), actName, []string{"*.go"}, nil, workDir, map[string]any{"id": id})
			assert.NoError(t, err)
			assert.NoError(t, checker.Record(context.Background(), actName, []string{"*.go"}, nil, workDir, map[string]any{"id": id}))
		}(i)
	}
	wg.Wait()
	assert.Len(t, checker.RecordedActions(), 8)
}

func TestSaveCache_ConcurrentOverlappingDisjointActions(t *testing.T) {
	t.Parallel()

	workDir := t.TempDir()
	cacheDir := filepath.Join(t.TempDir(), "fingerprints")
	require.NoError(t, os.MkdirAll(cacheDir, 0o700))
	cacheFile := CacheFilePath(cacheDir, filepath.Join(workDir, "actions.yaml"), workDir)

	const numWorkers = 6
	for i := range numWorkers {
		srcName := "f-" + string(rune('a'+i)) + ".txt"
		require.NoError(t, os.WriteFile(filepath.Join(workDir, srcName), []byte(srcName), 0o600))
	}

	cleanFile := filepath.Clean(cacheFile)
	if abs, err := filepath.Abs(cleanFile); err == nil {
		cleanFile = abs
	}
	dir, base := filepath.Dir(cleanFile), filepath.Base(cleanFile)

	// 1. Verify OS file lock rejects a second independent file descriptor while held
	// (exercising the exact kernel lock path that serializes separate processes).
	unlockHold, err := acquireCacheFileLock(cleanFile, dir, base)
	require.NoError(t, err)

	root, err := os.OpenRoot(dir)
	require.NoError(t, err)
	secondFD, err := root.OpenFile("."+base+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	_ = root.Close()
	require.NoError(t, err)
	assert.ErrorIs(t, tryLockCacheFile(secondFD), errCacheLockBusy, "independent descriptor must observe errCacheLockBusy while lock is held")
	require.NoError(t, secondFD.Close())

	// 2. Queue concurrent SaveCache writers for disjoint actions while lock is held,
	// then release and confirm every action's fingerprint survives read-merge-write.
	var overlapWG sync.WaitGroup
	started := make(chan struct{}, numWorkers)
	for i := range numWorkers {
		overlapWG.Add(1)
		go func(idx int) {
			defer overlapWG.Done()
			actName := "disjoint-" + string(rune('a'+idx))
			srcName := "f-" + string(rune('a'+idx)) + ".txt"
			c := NewChecker(state.NewData())
			assert.NoError(t, c.Record(context.Background(), actName, []string{srcName}, nil, workDir, map[string]any{"idx": idx}))
			started <- struct{}{}
			assert.NoError(t, SaveCache(cacheFile, c, "disjoint-sol"))
		}(i)
	}
	for range numWorkers {
		<-started
	}
	time.Sleep(15 * time.Millisecond)
	unlockHold()
	overlapWG.Wait()

	merged := LoadCacheReadOnly(cacheFile)
	checkAll := NewChecker(merged)
	for i := range numWorkers {
		actName := "disjoint-" + string(rune('a'+idxRune(i)))
		srcName := "f-" + string(rune('a'+idxRune(i))) + ".txt"
		res, checkErr := checkAll.Check(context.Background(), actName, []string{srcName}, nil, workDir, map[string]any{"idx": i})
		require.NoError(t, checkErr)
		assert.False(t, res.Stale, "action %s fingerprint must survive overlapping SaveCache calls", actName)
	}
}

func idxRune(i int) rune {
	return rune(i)
}
