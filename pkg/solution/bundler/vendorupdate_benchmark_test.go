// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package bundler

import (
	"testing"

	"github.com/go-logr/logr"
	"github.com/oakwood-commons/scafctl/pkg/catalog"
	"github.com/oakwood-commons/scafctl/pkg/solution"
)

func BenchmarkMatchUpdateFilters(b *testing.B) {
	lock := &LockFile{
		Solutions: map[string]LockSolution{
			"deploy-to-k8s": {Name: "deploy-to-k8s", Version: "1.5.2", Constraint: "^1.5.0"},
			"setup-env":     {Name: "setup-env", Version: "2.0.0", Constraint: "2.0.0"},
		},
	}
	aliases := []string{"deploy-to-k8s", "setup-env"}
	filters := []string{"deploy-to-k8s"}

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		_, _ = matchUpdateFilters(aliases, nil, lock, filters)
	}
}

func BenchmarkUpdateVendoredDependencies(b *testing.B) {
	sol := &solution.Solution{}
	if err := sol.UnmarshalFromBytes([]byte(solDepsHeader + childOnlyParent)); err != nil {
		b.Fatal(err)
	}
	sol.Bundle.Plugins = []solution.PluginDependency{shortExecDep()}

	src := newFakeRemoteSource("official", "ghcr.io/oakwood-commons", "exec", "1.3.0")
	pf, err := catalog.NewPluginFetcher(logr.Discard(), nil, src)
	if err != nil {
		b.Fatal(err)
	}

	existingLock := &LockFile{
		Version: LockFileVersion,
		Solutions: map[string]LockSolution{
			"child": {Name: "child", Constraint: "^1.0.0", Version: "1.0.0", Digest: "sha256:a10", ResolvedFrom: "cat-a", ResolvedCanonical: "reg.a/org", VendoredAt: childDir},
		},
		Plugins: []LockPlugin{
			{Name: "exec", Kind: "provider", Version: "1.2.3", Constraint: "^1.0.0", Digest: "sha256:aaa", ResolvedFrom: "official", ResolvedCanonical: "ghcr.io/oakwood-commons"},
		},
	}
	opts := VendorUpdateRunOptions{
		BundleRoot:       b.TempDir(),
		DryRun:           true,
		SolutionResolver: &MockSolutionResolver{Artifacts: []MockSolution{artA10, artA12}, Remotes: testRemotes},
		PluginOptions: &VendorAllPluginsOptions{
			CatalogResolver: newTestAliasResolver("official", "oci://ghcr.io/oakwood-commons"),
			PluginFetcher:   pf,
			Platform:        "linux/amd64",
		},
	}
	ctx := b.Context()

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if _, err := UpdateVendoredDependencies(ctx, sol, existingLock, opts); err != nil {
			b.Fatal(err)
		}
	}
}
