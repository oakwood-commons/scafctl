// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package mcp

import (
	"fmt"
	"sync"
	"time"

	"github.com/go-logr/logr"
	"github.com/oakwood-commons/scafctl/pkg/config"
)

// configReloader provides cached, TTL-based config reloading from disk.
// It avoids re-reading the config file on every MCP request while still
// picking up changes (e.g. auth profile switches) within the TTL window.
type configReloader struct {
	mu       sync.Mutex
	cached   *config.Config
	lastErr  error
	loadedAt time.Time
	ttl      time.Duration
	logger   logr.Logger
	loadFn   func() (*config.Config, error)
}

// newConfigReloader creates a reloader that caches config for the given TTL.
// An initial config snapshot may be provided; if nil, the first call to
// Config() will load from disk.
func newConfigReloader(initial *config.Config, ttl time.Duration, logger logr.Logger) *configReloader {
	return newConfigReloaderWithLoader(initial, ttl, logger, nil)
}

func newConfigReloaderWithLoader(initial *config.Config, ttl time.Duration, logger logr.Logger, loadFn func() (*config.Config, error)) *configReloader {
	r := &configReloader{
		cached: initial,
		ttl:    ttl,
		logger: logger,
		loadFn: loadFn,
	}
	if initial != nil {
		r.loadedAt = time.Now()
	}
	return r
}

// Config returns the current configuration. If the cached value is older
// than the TTL, the config is re-read from disk. If the disk read fails,
// the stale cached value is returned (never returns nil if a prior load
// succeeded).
func (r *configReloader) Config() *config.Config {
	cfg, _ := r.ConfigWithError()
	return cfg
}

// ConfigWithError returns the current configuration along with any error from
// the most recent reload attempt so security-critical gates (such as runtime
// provider policy) can fail closed until configuration loads cleanly.
func (r *configReloader) ConfigWithError() (*config.Config, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	if r.cached != nil && r.lastErr == nil && time.Since(r.loadedAt) < r.ttl {
		return r.cached, nil
	}

	var (
		cfg *config.Config
		err error
	)
	if r.loadFn != nil {
		cfg, err = r.loadFn()
	} else {
		// Reset the global singleton first so Global() re-reads from disk
		// instead of returning its cached in-memory value.
		config.ResetGlobal()
		cfg, err = config.Global()
	}
	if err != nil {
		// Wrap reload failures in a plain error so signature-only exceptions never
		// authorize execution against a stale prior configuration snapshot when a
		// reload failed to parse or validate updated provider restrictions.
		reloadErr := fmt.Errorf("configuration reload failed: %s", err.Error())
		r.lastErr = reloadErr
		r.logger.V(1).Info("config reload failed, using cached value", "error", err)
		return r.cached, reloadErr
	}

	r.cached = cfg
	r.lastErr = nil
	r.loadedAt = time.Now()
	return r.cached, nil
}
