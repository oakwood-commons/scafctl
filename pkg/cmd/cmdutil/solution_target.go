// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package cmdutil

import (
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/oakwood-commons/scafctl/pkg/catalog"
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/solution/load"
	"github.com/oakwood-commons/scafctl/pkg/solution/source"
)

// ResolveDirectoryTarget checks whether positional arg syntactically classifies
// as a local filesystem path ('.', '..', './dir', '/abs/dir', 'sub/dir', 'dir/')
// and resolves to an existing directory on disk. Bare single-segment names
// classify as KindBareName and are never hijacked by same-named CWD folders.
func ResolveDirectoryTarget(ctx context.Context, arg, catalogFlag string) (bool, string, error) {
	c, classifyErr := source.Classify(arg)
	if classifyErr == nil && c.Kind == source.KindLocalFile {
		isExplicitDir := arg == "." || arg == ".." || strings.HasSuffix(arg, "/") || strings.HasSuffix(arg, "\\")
		absTarget, absErr := provider.AbsFromContext(ctx, arg)
		switch {
		case absErr != nil && isExplicitDir:
			return false, "", absErr
		case absErr == nil:
			info, statErr := os.Stat(absTarget)
			switch {
			case statErr != nil && isExplicitDir:
				return false, "", exitcode.WithCode(statErr, exitcode.FileNotFound)
			case statErr == nil && info.IsDir():
				if catalogFlag != "" {
					return false, "", fmt.Errorf("--catalog cannot be used with local directory target %q", arg)
				}
				return true, absTarget, nil
			}
		}
	}
	return false, "", nil
}

// NewURLFallbackCatalogAliases wraps base so configured catalog aliases are
// consulted first and registry URLs (such as oci://host/repo or host/repo)
// fall back to canonical remote catalog identifiers when --catalog is a URL.
func NewURLFallbackCatalogAliases(base load.CatalogAliases) load.CatalogAliases {
	return urlFallbackCatalogAliases{base: base}
}

type urlFallbackCatalogAliases struct {
	base load.CatalogAliases
}

func (a urlFallbackCatalogAliases) AliasForRegistry(registry string) (string, bool) {
	if a.base != nil {
		return a.base.AliasForRegistry(registry)
	}
	return "", false
}

func (a urlFallbackCatalogAliases) RegistryForAlias(alias string) (string, bool) {
	if a.base != nil {
		if reg, ok := a.base.RegistryForAlias(alias); ok {
			return reg, true
		}
	}
	if strings.Contains(alias, "://") &&
		!strings.HasPrefix(alias, "oci://") &&
		!strings.HasPrefix(alias, "https://") &&
		!strings.HasPrefix(alias, "http://") {
		return "", false
	}
	if catalog.LooksLikeCatalogURL(alias) {
		registry, repository := catalog.ParseCatalogURL(alias)
		if registry != "" {
			return catalog.CanonicalRemoteCatalogID(registry, repository), true
		}
	}
	return "", false
}
