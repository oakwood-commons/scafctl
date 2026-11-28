// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package catalog

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Masterminds/semver/v3"
	"github.com/go-logr/logr"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestLocalCatalog_SaveWithKinds_MultiKindAndNoDeadlock(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	cat, err := NewLocalCatalogAt(t.TempDir(), logr.Discard())
	require.NoError(t, err)

	v1 := semver.MustParse("1.0.0")
	_, err = cat.StoreMultiPlatform(ctx, Reference{
		Kind:    ArtifactKindProvider,
		Name:    "exec-plugin",
		Version: v1,
	}, []PlatformBinary{
		{Platform: "linux/amd64", Data: []byte("exec-linux")},
		{Platform: "darwin/arm64", Data: []byte("exec-darwin")},
	}, nil, false)
	require.NoError(t, err)

	// Bare Save resolves non-solution kinds automatically (no hardcoded solution kind).
	outTar := filepath.Join(t.TempDir(), "exec-plugin.tar")
	res, err := cat.Save(ctx, "exec-plugin", "", outTar)
	require.NoError(t, err)
	assert.Equal(t, ArtifactKindProvider, res.Reference.Kind)
	assert.Equal(t, "1.0.0", res.Reference.Version.String())
	assert.FileExists(t, outTar)

	// Dual-kind collision under same bare name fails closed unless narrowed.
	_, err = cat.Store(ctx, Reference{Kind: ArtifactKindProvider, Name: "github", Version: v1}, []byte("prov"), nil, nil, false)
	require.NoError(t, err)
	_, err = cat.Store(ctx, Reference{Kind: ArtifactKindAuthHandler, Name: "github", Version: v1}, []byte("auth"), nil, nil, false)
	require.NoError(t, err)

	_, err = cat.Save(ctx, "github", "1.0.0", filepath.Join(t.TempDir(), "amb.tar"))
	var ambKind *AmbiguousKindError
	require.ErrorAs(t, err, &ambKind)
	assert.Equal(t, []ArtifactKind{ArtifactKindProvider, ArtifactKindAuthHandler}, ambKind.Kinds)

	// Explicit kind disambiguates cleanly.
	authTar := filepath.Join(t.TempDir(), "github-auth.tar")
	authRes, err := cat.SaveWithKinds(ctx, Reference{Name: "github", Version: v1}, []ArtifactKind{ArtifactKindAuthHandler}, authTar)
	require.NoError(t, err)
	assert.Equal(t, ArtifactKindAuthHandler, authRes.Reference.Kind)

	// Deadlock regression check: if Save re-acquired c.mu.RLock() while already
	// holding c.mu.RLock() and a writer queued on c.mu.Lock(), Go's sync.RWMutex
	// would deadlock forever. Run concurrent Save + Store calls under a tight
	// timeout to verify lock safety.
	done := make(chan struct{})
	go func() {
		defer close(done)
		errCh := make(chan error, 8)
		for i := range 4 {
			go func(idx int) {
				p := filepath.Join(t.TempDir(), "concurrent.tar")
				_, sErr := cat.Save(ctx, "exec-plugin", "", p)
				errCh <- sErr
				_ = idx
			}(i)
			go func(idx int) {
				v := semver.MustParse("1.0." + string(rune('1'+idx)))
				_, stErr := cat.Store(ctx, Reference{
					Kind:    ArtifactKindSolution,
					Name:    "writer-sol",
					Version: v,
				}, []byte("name: writer-sol"), nil, nil, true)
				errCh <- stErr
			}(i)
		}
		for range 8 {
			require.NoError(t, <-errCh)
		}
	}()

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("concurrent Save and Store deadlocked on LocalCatalog RWMutex")
	}
}

func TestLocalCatalog_PruneKinds(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	cat, err := NewLocalCatalogAt(t.TempDir(), logr.Discard())
	require.NoError(t, err)

	v1 := semver.MustParse("1.0.0")
	solRef := Reference{Kind: ArtifactKindSolution, Name: "orphan-sol", Version: v1}
	provRef := Reference{Kind: ArtifactKindProvider, Name: "orphan-prov", Version: v1}

	_, err = cat.Store(ctx, solRef, []byte("solution-bytes"), nil, nil, false)
	require.NoError(t, err)
	_, err = cat.Store(ctx, provRef, []byte("provider-bytes"), nil, nil, false)
	require.NoError(t, err)

	require.NoError(t, cat.Delete(ctx, solRef))
	require.NoError(t, cat.Delete(ctx, provRef))

	// Prune only provider orphans: orphan-prov is pruned while orphan-sol's manifest+blobs stay intact.
	resProv, err := cat.PruneKinds(ctx, ArtifactKindProvider)
	require.NoError(t, err)
	assert.Equal(t, 1, resProv.RemovedManifests)
	assert.Greater(t, resProv.RemovedBlobs, 0)

	// Now prune solution orphans: the retained orphan-sol manifest is pruned next.
	resSol, err := cat.PruneKinds(ctx, ArtifactKindSolution)
	require.NoError(t, err)
	assert.Equal(t, 1, resSol.RemovedManifests)
	assert.Greater(t, resSol.RemovedBlobs, 0)
}

func TestLocalCatalog_FindStrictKinds_And_ResolveCatalogKinds(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	cat, err := NewLocalCatalogAt(t.TempDir(), logr.Discard())
	require.NoError(t, err)

	v1 := semver.MustParse("1.0.0")
	_, err = cat.Store(ctx, Reference{Kind: ArtifactKindProvider, Name: "github", Version: v1}, []byte("p"), nil, nil, false)
	require.NoError(t, err)
	_, err = cat.Store(ctx, Reference{Kind: ArtifactKindAuthHandler, Name: "github", Version: v1}, []byte("a"), nil, nil, false)
	require.NoError(t, err)
	_, err = cat.Store(ctx, Reference{Kind: ArtifactKindSolution, Name: "solo", Version: v1}, []byte("s"), nil, nil, false)
	require.NoError(t, err)

	// Unique kind resolves cleanly.
	soloInfo, err := cat.FindStrictKinds(ctx, ArtifactQuery{Name: "solo", Version: "1.0.0"}, nil)
	require.NoError(t, err)
	assert.Equal(t, ArtifactKindSolution, soloInfo.Reference.Kind)

	// Dual-kind fails closed with AmbiguousKindError on both FindStrictKinds and ResolveCatalogKinds.
	_, err = cat.FindStrictKinds(ctx, ArtifactQuery{Name: "github", Version: "1.0.0"}, nil)
	var ambKind *AmbiguousKindError
	require.ErrorAs(t, err, &ambKind)

	_, err = ResolveCatalogKinds(ctx, cat, Reference{Name: "github", Version: v1}, nil)
	require.ErrorAs(t, err, &ambKind)

	// Narrowing to a single kind succeeds.
	ghProv, err := ResolveCatalogKinds(ctx, cat, Reference{Name: "github", Version: v1}, []ArtifactKind{ArtifactKindProvider})
	require.NoError(t, err)
	assert.Equal(t, ArtifactKindProvider, ghProv.Reference.Kind)
}

func TestLocalCatalog_PruneKinds_RetainedManifestBlobErrorAbortsBeforeMutation(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	catDir := t.TempDir()
	cat, err := NewLocalCatalogAt(catDir, logr.Discard())
	require.NoError(t, err)

	v1 := semver.MustParse("1.0.0")
	keptInfo, err := cat.Store(ctx, Reference{Kind: ArtifactKindProvider, Name: "keep-prov", Version: v1}, []byte("prov-payload"), nil, nil, false)
	require.NoError(t, err)
	_, err = cat.Store(ctx, Reference{Kind: ArtifactKindSolution, Name: "drop-sol", Version: v1}, []byte("sol-payload"), nil, nil, false)
	require.NoError(t, err)

	// Orphan both manifests in index.json (strip org.opencontainers.image.ref.name)
	// while keeping their artifact-type annotations, then corrupt/delete the
	// retained provider manifest blob so markReferencedBlobs fails during PruneKinds(solution).
	indexPath := filepath.Join(catDir, "index.json")
	rawIdx, err := os.ReadFile(indexPath)
	require.NoError(t, err)
	var idx ocispec.Index
	require.NoError(t, json.Unmarshal(rawIdx, &idx))
	for i := range idx.Manifests {
		delete(idx.Manifests[i].Annotations, ocispec.AnnotationRefName)
	}
	mutIdx, err := json.MarshalIndent(idx, "", "  ")
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(indexPath, mutIdx, 0o600))

	// Re-open so the shared store reloads the untagged index.json from disk.
	cat, err = NewLocalCatalogAt(catDir, logr.Discard())
	require.NoError(t, err)

	keptManifestBlob := filepath.Join(catDir, "blobs", "sha256", strings.TrimPrefix(keptInfo.Digest, "sha256:"))
	require.NoError(t, os.Remove(keptManifestBlob))

	blobsBefore, err := os.ReadDir(filepath.Join(catDir, "blobs", "sha256"))
	require.NoError(t, err)

	_, err = cat.PruneKinds(ctx, ArtifactKindSolution)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "collecting referenced blobs for retained manifest")

	// Verify neither index.json nor remaining blobs were deleted when collection failed.
	idxAfter, err := os.ReadFile(indexPath)
	require.NoError(t, err)
	assert.Equal(t, string(mutIdx), string(idxAfter))

	blobsAfter, err := os.ReadDir(filepath.Join(catDir, "blobs", "sha256"))
	require.NoError(t, err)
	assert.Len(t, blobsAfter, len(blobsBefore))
}

func TestLocalCatalog_PruneKinds_UnreadableChildManifestInImageIndexAbortsSafely(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	catDir := t.TempDir()
	cat, err := NewLocalCatalogAt(catDir, logr.Discard())
	require.NoError(t, err)

	v1 := semver.MustParse("1.0.0")
	mpInfo, err := cat.StoreMultiPlatform(ctx, Reference{Kind: ArtifactKindProvider, Name: "mp-prov", Version: v1}, []PlatformBinary{
		{Platform: "linux/amd64", Data: []byte("linux-amd64-payload")},
		{Platform: "darwin/arm64", Data: []byte("darwin-arm64-payload")},
	}, nil, false)
	require.NoError(t, err)
	_, err = cat.Store(ctx, Reference{Kind: ArtifactKindSolution, Name: "drop-sol", Version: v1}, []byte("sol-payload"), nil, nil, false)
	require.NoError(t, err)

	// Read the provider's OCI image index to locate one of its child manifests.
	mpIdxBlob := filepath.Join(catDir, "blobs", "sha256", strings.TrimPrefix(mpInfo.Digest, "sha256:"))
	rawMPIdx, err := os.ReadFile(mpIdxBlob)
	require.NoError(t, err)
	var mpIdx ocispec.Index
	require.NoError(t, json.Unmarshal(rawMPIdx, &mpIdx))
	require.Len(t, mpIdx.Manifests, 2)

	// Orphan top-level manifests in index.json and reopen so the shared store reloads.
	indexPath := filepath.Join(catDir, "index.json")
	rawIdx, err := os.ReadFile(indexPath)
	require.NoError(t, err)
	var idx ocispec.Index
	require.NoError(t, json.Unmarshal(rawIdx, &idx))
	for i := range idx.Manifests {
		delete(idx.Manifests[i].Annotations, ocispec.AnnotationRefName)
	}
	mutIdx, err := json.MarshalIndent(idx, "", "  ")
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(indexPath, mutIdx, 0o600))

	cat, err = NewLocalCatalogAt(catDir, logr.Discard())
	require.NoError(t, err)

	// Remove the second child manifest blob so recursive markReferencedBlobs fails.
	childBlob := filepath.Join(catDir, "blobs", "sha256", mpIdx.Manifests[1].Digest.Encoded())
	require.NoError(t, os.Remove(childBlob))

	blobsBefore, err := os.ReadDir(filepath.Join(catDir, "blobs", "sha256"))
	require.NoError(t, err)

	_, err = cat.PruneKinds(ctx, ArtifactKindSolution)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "collecting blobs for index child manifest")

	idxAfter, err := os.ReadFile(indexPath)
	require.NoError(t, err)
	assert.Equal(t, string(mutIdx), string(idxAfter))

	blobsAfter, err := os.ReadDir(filepath.Join(catDir, "blobs", "sha256"))
	require.NoError(t, err)
	assert.Len(t, blobsAfter, len(blobsBefore))
}

func BenchmarkPruneKinds(b *testing.B) {
	ctx := context.Background()
	cat, err := NewLocalCatalogAt(b.TempDir(), logr.Discard())
	if err != nil {
		b.Fatal(err)
	}
	v1 := semver.MustParse("1.0.0")
	_, _ = cat.Store(ctx, Reference{Kind: ArtifactKindProvider, Name: "github", Version: v1}, []byte("p"), nil, nil, false)

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		_, _ = cat.PruneKinds(ctx, ArtifactKindProvider)
	}
}
