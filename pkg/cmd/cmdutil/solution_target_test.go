// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package cmdutil

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestResolveDirectoryTarget(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir := t.TempDir()

	isDir, abs, err := ResolveDirectoryTarget(ctx, dir, "")
	require.NoError(t, err)
	assert.True(t, isDir)
	assert.Equal(t, dir, abs)

	_, _, err = ResolveDirectoryTarget(ctx, dir, "official")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "--catalog cannot be used")

	missingExplicit := filepath.Join(dir, "missing") + "/"
	_, _, err = ResolveDirectoryTarget(ctx, missingExplicit, "")
	require.Error(t, err)
	assert.Equal(t, exitcode.FileNotFound, exitcode.GetCode(err))

	isDir, _, err = ResolveDirectoryTarget(ctx, "bare-catalog-name", "")
	require.NoError(t, err)
	assert.False(t, isDir)
}

func TestNewURLFallbackCatalogAliases(t *testing.T) {
	t.Parallel()
	aliases := NewURLFallbackCatalogAliases(nil)

	_, ok := aliases.AliasForRegistry("ghcr.io")
	assert.False(t, ok)

	reg, ok := aliases.RegistryForAlias("oci://ghcr.io/example-org")
	assert.True(t, ok)
	assert.NotEmpty(t, reg)

	_, ok = aliases.RegistryForAlias("s3://bucket/path")
	assert.False(t, ok)

	_, ok = aliases.RegistryForAlias("plainalias")
	assert.False(t, ok)
}
