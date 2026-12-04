// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"context"

	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
)

// ReportWarnings writes the warnings a provider returned to stderr through
// the writer on ctx, each prefixed with the provider name. Resolver and action
// execution call it so Output.Warnings reach the user instead of being
// dropped. It is a no-op in dry-run, where the dry-run report carries the
// warnings, and when no writer is attached (embedded/library use).
func ReportWarnings(ctx context.Context, providerName string, warnings []string) {
	if len(warnings) == 0 || DryRunFromContext(ctx) {
		return
	}
	w := writer.FromContext(ctx)
	if w == nil {
		return
	}
	for _, msg := range warnings {
		w.WarnStderrf("%s: %s", providerName, msg)
	}
}
