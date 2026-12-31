// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package builtin

import (
	"context"
	"fmt"
	"sync"

	"github.com/oakwood-commons/scafctl/pkg/logger"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/provider/builtin/celprovider"
	"github.com/oakwood-commons/scafctl/pkg/provider/builtin/debugprovider"
	"github.com/oakwood-commons/scafctl/pkg/provider/builtin/directoryprovider"
	"github.com/oakwood-commons/scafctl/pkg/provider/builtin/envprovider"
	"github.com/oakwood-commons/scafctl/pkg/provider/builtin/execprovider"
	"github.com/oakwood-commons/scafctl/pkg/provider/builtin/fileprovider"
	"github.com/oakwood-commons/scafctl/pkg/provider/builtin/gitprovider"
	"github.com/oakwood-commons/scafctl/pkg/provider/builtin/gotmplprovider"
	"github.com/oakwood-commons/scafctl/pkg/provider/builtin/httpprovider"
	"github.com/oakwood-commons/scafctl/pkg/provider/builtin/identityprovider"
	"github.com/oakwood-commons/scafctl/pkg/provider/builtin/messageprovider"
	"github.com/oakwood-commons/scafctl/pkg/provider/builtin/metadataprovider"
	"github.com/oakwood-commons/scafctl/pkg/provider/builtin/ociprovider"
	"github.com/oakwood-commons/scafctl/pkg/provider/builtin/parameterprovider"
	"github.com/oakwood-commons/scafctl/pkg/provider/builtin/secretprovider"
	"github.com/oakwood-commons/scafctl/pkg/provider/builtin/sleepprovider"
	"github.com/oakwood-commons/scafctl/pkg/provider/builtin/solutionprovider"
	"github.com/oakwood-commons/scafctl/pkg/provider/builtin/stateprovider"
	"github.com/oakwood-commons/scafctl/pkg/provider/builtin/staticprovider"
	"github.com/oakwood-commons/scafctl/pkg/provider/builtin/validationprovider"
)

var (
	defaultRegistryOnce sync.Once
	defaultRegistry     *provider.Registry
	registrationErr     error
)

// DefaultRegistry returns a shared registry with all built-in providers pre-registered.
// Thread-safe and initialized only once using sync.Once.
// This is the recommended way to get a provider registry for resolver execution.
func DefaultRegistry(ctx context.Context) (*provider.Registry, error) {
	defaultRegistryOnce.Do(func() {
		defaultRegistry = provider.NewRegistry()
		registrationErr = registerAllToRegistry(ctx, defaultRegistry)
	})
	return defaultRegistry, registrationErr
}

// registerAllToRegistry registers all built-in providers to the given registry.
func registerAllToRegistry(ctx context.Context, reg *provider.Registry) error {
	lgr := logger.FromContext(ctx)

	providers := []provider.Provider{
		httpprovider.NewHTTPProvider(),
		celprovider.NewCelProvider(),
		fileprovider.NewFileProvider(),
		validationprovider.NewValidationProvider(),
		debugprovider.NewDebugProvider(),
		gotmplprovider.NewGoTemplateProvider(),
		messageprovider.NewMessageProvider(),
		staticprovider.New(),
		stateprovider.New(),
		parameterprovider.NewParameterProvider(),
		envprovider.New(),
		metadataprovider.New(),
		sleepprovider.New(),
		directoryprovider.New(),
		gitprovider.New(),
		secretprovider.New(),
		identityprovider.New(),
		execprovider.New(),
		ociprovider.New(),
		// solution provider is registered bare (no runtime deps). At execution
		// time, callers inject a loader and registry via context (preferred) or
		// via Configure() (legacy fallback). See prepare.SolutionFromLoader() which
		// builds a ProviderCtx function to inject these deps per execution.
		solutionprovider.New(),
	}

	lgr.V(2).Info("registering built-in providers", "count", len(providers))

	var errs []error
	for _, p := range providers {
		if regErr := reg.Register(p); regErr != nil {
			lgr.V(1).Info("failed to register built-in provider", "name", p.Descriptor().Name, "error", regErr)
			errs = append(errs, regErr)
		} else {
			lgr.V(3).Info("registered built-in provider", "name", p.Descriptor().Name)
		}
	}

	if len(errs) > 0 {
		return fmt.Errorf("failed to register %d provider(s): %w", len(errs), errs[0])
	}

	lgr.V(2).Info("all built-in providers registered successfully", "count", len(providers))
	return nil
}

// ProviderNames returns the names of all built-in providers.
// This is useful for documentation and testing.
func ProviderNames() []string {
	return []string{
		"http",
		"cel",
		"file",
		"validation",
		"debug",
		"go-template",
		"message",
		"static",
		"state",
		"parameter",
		"env",
		"metadata",
		"sleep",
		"directory",
		"git",
		"secret",
		"identity",
		"exec",
		"oci",
		"solution",
	}
}
