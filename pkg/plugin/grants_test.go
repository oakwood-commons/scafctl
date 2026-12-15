// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package plugin

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/oakwood-commons/scafctl/pkg/paths"
	"github.com/oakwood-commons/scafctl/pkg/secrets"
	"github.com/oakwood-commons/scafctl/pkg/solution"
)

// TestEffectiveProviderHostDeps_InternalSecretsAlwaysDenied proves that
// providerPluginHostDeps always denies the reserved internal secret
// namespaces (scafctl.* and <binaryName>.*) even when a grant lists a
// wildcard that would otherwise match them. A hand-composed HostServiceDeps
// with no DeniedSecretPrefixes set exercises the reserved-prefix injection in
// isolation, so this test fails if either of the two `add(...)` calls that
// inject them in providerPluginHostDeps is removed.
func TestEffectiveProviderHostDeps_InternalSecretsAlwaysDenied(t *testing.T) {
	src := &HostServiceDeps{}
	require.Empty(t, src.DeniedSecretPrefixes, "the source deps must carry no denials of their own")

	opts := GrantClientOptions(solution.PluginDependency{
		Name: "deploy", Kind: solution.PluginKindProvider, Secrets: []string{"s*"},
	}, "")

	deps := EffectiveProviderHostDeps(src, opts...)
	require.NotNil(t, deps)

	assert.Equal(t, []string{"s*"}, deps.AllowedSecretPatterns, "the wildcard grant itself must still be honored")
	assert.Contains(t, deps.DeniedSecretPrefixes, secrets.InternalSecretPrefix,
		"scafctl.* must be denied regardless of an otherwise-matching wildcard grant")
	assert.Contains(t, deps.DeniedSecretPrefixes, secrets.InternalSecretPrefixFor(paths.AppName()),
		"<binaryName>.* must be denied regardless of an otherwise-matching wildcard grant")
}
