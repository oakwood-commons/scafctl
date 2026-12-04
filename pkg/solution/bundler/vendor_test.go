// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package bundler

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/Masterminds/semver/v3"
	"github.com/oakwood-commons/scafctl/pkg/catalog"
	"github.com/oakwood-commons/scafctl/pkg/logger"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func testContext() context.Context {
	return logger.WithLogger(context.Background(), logger.Get(-1))
}

func TestVendorResult_WriteFiles_Error(t *testing.T) {
	dir := t.TempDir()

	// Path outside .scafctl/vendor is rejected before touching disk.
	outsideErr := (&VendorResult{Fetched: map[string][]byte{"blocker/dep.yaml": []byte("x")}}).WriteFiles(dir)
	require.Error(t, outsideErr)
	assert.Contains(t, outsideErr.Error(), "blocker/dep.yaml")

	// Filesystem blocker inside .scafctl/vendor surfaces path in error.
	require.NoError(t, os.MkdirAll(filepath.Join(dir, ".scafctl", "vendor"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(dir, ".scafctl", "vendor", "blocker"), nil, 0o600))
	fsErr := (&VendorResult{Fetched: map[string][]byte{".scafctl/vendor/blocker/dep.yaml": []byte("x")}}).WriteFiles(dir)
	require.Error(t, fsErr)
	assert.Contains(t, fsErr.Error(), ".scafctl/vendor/blocker/dep.yaml")
}

func TestVendorResult_Contents(t *testing.T) {
	t.Parallel()

	result := &VendorResult{
		Fetched:  map[string][]byte{"a.yaml": []byte("a")},
		Replayed: map[string][]byte{"b.yaml": []byte("b")},
	}
	assert.Equal(t, map[string][]byte{"a.yaml": []byte("a"), "b.yaml": []byte("b")}, result.Contents())
	assert.Empty(t, (&VendorResult{}).Contents())
}

func TestFormatAvailableVersions(t *testing.T) {
	v100 := semver.MustParse("1.0.0")
	v200 := semver.MustParse("2.0.0")

	assert.Equal(t, "none", formatAvailableVersions(nil))
	assert.Equal(t, "none", formatAvailableVersions([]catalog.ArtifactInfo{}))
	assert.Equal(t, "none", formatAvailableVersions([]catalog.ArtifactInfo{
		{Reference: catalog.Reference{Name: "x"}}, // no version
	}))
	assert.Equal(t, "1.0.0, 2.0.0", formatAvailableVersions([]catalog.ArtifactInfo{
		{Reference: catalog.Reference{Name: "x", Version: v100}},
		{Reference: catalog.Reference{Name: "x", Version: v200}},
	}))
}
