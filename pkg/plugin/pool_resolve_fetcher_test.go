// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package plugin

import (
	"context"
	"testing"

	"github.com/go-logr/logr"
	"github.com/oakwood-commons/scafctl/pkg/catalog/catalogindex"
	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestFetcher_CacheDir(t *testing.T) {
	dir := t.TempDir()
	tests := []struct {
		name    string
		fetcher *Fetcher
		want    string
	}{
		{name: "nil fetcher", fetcher: nil, want: ""},
		{name: "nil cache", fetcher: &Fetcher{}, want: ""},
		{name: "configured cache", fetcher: NewFetcher(FetcherConfig{Cache: NewCache(dir), Logger: logr.Discard()}), want: dir},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, tc.fetcher.CacheDir())
		})
	}
}

func TestFetcher_DescriptorCacheAllowed(t *testing.T) {
	enforce := &SignaturePolicy{Mode: SignatureModeEnforce}
	warn := &SignaturePolicy{
		Mode:              SignatureModeWarn,
		TrustedIssuers:    []string{"https://token.actions.githubusercontent.com"},
		TrustedIdentities: []string{"https://github.com/example/*"},
	}
	newFetcher := func(pol *SignaturePolicy) *Fetcher {
		return NewFetcher(FetcherConfig{Cache: NewCache(t.TempDir()), SignaturePolicy: pol, Logger: logr.Discard()})
	}
	enforceCfg := &config.Config{Plugins: config.PluginsConfig{Signatures: config.PluginSignaturesConfig{
		Mode:              "enforce",
		TrustedIssuers:    []string{"https://token.actions.githubusercontent.com"},
		TrustedIdentities: []string{"https://github.com/example/*"},
	}}}

	tests := []struct {
		name    string
		fetcher *Fetcher
		ctx     context.Context
		want    bool
	}{
		{name: "nil fetcher no policy", ctx: context.Background(), want: true},
		{name: "nil fetcher context enforce", ctx: WithSignaturePolicy(context.Background(), enforce), want: false},
		{name: "nil fetcher config enforce", ctx: config.WithConfig(context.Background(), enforceCfg), want: false},
		{name: "fetcher enforce", fetcher: newFetcher(enforce), ctx: context.Background(), want: false},
		{name: "fetcher warn", fetcher: newFetcher(warn), ctx: context.Background(), want: true},
		{name: "fetcher policy overrides context", fetcher: newFetcher(warn), ctx: WithSignaturePolicy(context.Background(), enforce), want: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, tc.fetcher.DescriptorCacheAllowed(tc.ctx))
		})
	}
}

func TestFetcherCachedResolveConfig(t *testing.T) {
	acmeIdx := catalogindex.FromConfig(&config.Config{Catalogs: []config.CatalogConfig{
		{Name: "acme", Type: config.CatalogTypeOCI, URL: "oci://acme.example.com/plugins"},
	}})

	t.Run("nil fetcher uses explicit cache dir", func(t *testing.T) {
		dir := t.TempDir()
		cfg := fetcherCachedResolveConfig(context.Background(), nil, "mycli", dir, nil, logr.Discard())
		assert.Equal(t, "mycli", cfg.BinaryName)
		require.NotNil(t, cfg.Cache)
		assert.Equal(t, dir, cfg.Cache.Dir())
		assert.Nil(t, cfg.CatalogIndex)
	})

	t.Run("fetcher settings and context index", func(t *testing.T) {
		pol := &SignaturePolicy{Mode: SignatureModeWarn}
		cache := NewCache(t.TempDir())
		f := NewFetcher(FetcherConfig{Cache: cache, Platform: "linux/arm64", BinaryName: "mycli", SignaturePolicy: pol, Logger: logr.Discard()})

		cfg := fetcherCachedResolveConfig(catalogindex.WithIndex(context.Background(), acmeIdx), f, "", "", nil, logr.Discard())
		assert.Equal(t, "mycli", cfg.BinaryName)
		assert.Same(t, cache, cfg.Cache)
		assert.Equal(t, "linux/arm64", cfg.Platform)
		assert.Same(t, pol, cfg.SignaturePolicy)
		require.NotNil(t, cfg.CatalogIndex)
		_, ok := cfg.CatalogIndex.IdentityForAlias("acme")
		assert.True(t, ok)
	})

	t.Run("explicit cache wins over fetcher cache", func(t *testing.T) {
		explicit := NewCache(t.TempDir())
		f := NewFetcher(FetcherConfig{Cache: NewCache(t.TempDir()), Logger: logr.Discard()})
		cfg := fetcherCachedResolveConfig(context.Background(), f, "mycli", "", explicit, logr.Discard())
		assert.Same(t, explicit, cfg.Cache)
	})
}
