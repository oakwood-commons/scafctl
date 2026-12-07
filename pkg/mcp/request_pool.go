// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package mcp

import (
	"context"
	"fmt"

	"github.com/go-logr/logr"
	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/logger"
	"github.com/oakwood-commons/scafctl/pkg/plugin"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/solution/prepare"
)

// signatureFailedPool is the pool a request gets when its plugin signature
// policy cannot be resolved. Every external plugin acquisition fails closed
// with the policy error; host-provided providers never reach a pool, so
// builtin-only execution is unaffected.
type signatureFailedPool struct {
	err error
}

func (p signatureFailedPool) EnsureAndAcquire(context.Context, []solution.PluginDependency) (*plugin.Acquisition, error) {
	return nil, p.err
}

// requestPool returns the pool ctx's request acquires external plugin
// providers from: the server's version pool, or -- when the request's plugin
// signature policy is invalid or its configuration failed to load -- a pool
// that refuses every acquisition. The server's pool is built once at startup
// with the startup policy, so without this check a request whose own config
// cannot be trusted would still run unverified external providers. It returns
// nil when the server has no pool.
func (s *Server) requestPool(ctx context.Context) PluginPool {
	if s.versionPool == nil {
		return nil
	}
	lgr := logr.Discard()
	if l := logger.FromContext(ctx); l != nil {
		lgr = *l
	}
	if _, err := prepare.ResolveSignaturePolicy(ctx, config.FromContext(ctx), nil, lgr); err != nil {
		return signatureFailedPool{err: fmt.Errorf("external plugin providers are unavailable for this request: %w", err)}
	}
	return s.versionPool
}
