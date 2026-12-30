// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package examples_test

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/provider/builtin"
	"github.com/oakwood-commons/scafctl/pkg/provider/official"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var (
	readmeTableRowRe = regexp.MustCompile("^\\|\\s*`([a-z0-9-]+)`\\s*\\|")
	inlineProviderRe = regexp.MustCompile("`([a-z0-9-]+)`")
)

func canonicalProviderSets() (builtins, officials, all []string) {
	builtins = slices.Clone(builtin.ProviderNames())
	slices.Sort(builtins)

	officials = official.NewRegistry().Names()
	slices.Sort(officials)

	all = make([]string, 0, len(builtins)+len(officials))
	all = append(all, builtins...)
	all = append(all, officials...)
	slices.Sort(all)
	return builtins, officials, all
}

func checkProviderDocsSync(readmeContent, homeContent string, builtinCount, officialCount int, expectedAll []string) []string {
	var errs []string
	totalCount := builtinCount + officialCount

	readmeChecks := []string{
		fmt.Sprintf("%d built-in providers and %d official plugin providers", builtinCount, officialCount),
		fmt.Sprintf("%d built-in + %d official plugin providers", builtinCount, officialCount),
		fmt.Sprintf("%d providers: %d compiled in (built-in) and %d distributed as auto-fetched plugins (official)", totalCount, builtinCount, officialCount),
	}
	for _, want := range readmeChecks {
		if !strings.Contains(readmeContent, want) {
			errs = append(errs, fmt.Sprintf("README.md missing expected provider count phrase %q", want))
		}
	}

	readmeProviders := extractReadmeProviderTable(readmeContent)
	if !slices.Equal(readmeProviders, expectedAll) {
		errs = append(errs, fmt.Sprintf("README.md provider table (%v) does not match registry (%v)", readmeProviders, expectedAll))
	}

	homeChecks := []string{
		fmt.Sprintf("%d PROVIDERS", totalCount),
		fmt.Sprintf("%d built-in providers and %d official plugin providers", builtinCount, officialCount),
		fmt.Sprintf("All %d providers", totalCount),
	}
	for _, want := range homeChecks {
		if !strings.Contains(homeContent, want) {
			errs = append(errs, fmt.Sprintf("home/_index.md missing expected provider count phrase %q", want))
		}
	}

	homeProviders := extractHomeProviderList(homeContent)
	if !slices.Equal(homeProviders, expectedAll) {
		errs = append(errs, fmt.Sprintf("home/_index.md provider list (%v) does not match registry (%v)", homeProviders, expectedAll))
	}

	return errs
}

func extractReadmeProviderTable(content string) []string {
	lines := strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n")
	inProviders := false
	var names []string
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "## Providers" {
			inProviders = true
			continue
		}
		if inProviders && strings.HasPrefix(trimmed, "## ") {
			break
		}
		if !inProviders {
			continue
		}
		if m := readmeTableRowRe.FindStringSubmatch(trimmed); m != nil {
			names = append(names, m[1])
		}
	}
	slices.Sort(names)
	return names
}

func extractHomeProviderList(content string) []string {
	lines := strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n")
	inProviders := false
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "## Providers" {
			inProviders = true
			continue
		}
		if inProviders && strings.HasPrefix(trimmed, "---") {
			break
		}
		if !inProviders || !strings.Contains(trimmed, "|") || !strings.HasPrefix(trimmed, "`") {
			continue
		}
		matches := inlineProviderRe.FindAllStringSubmatch(trimmed, -1)
		names := make([]string, 0, len(matches))
		for _, m := range matches {
			names = append(names, m[1])
		}
		slices.Sort(names)
		return names
	}
	return nil
}

func TestProviderDocsDrift(t *testing.T) {
	t.Parallel()

	builtins, officials, all := canonicalProviderSets()
	reg, err := builtin.DefaultRegistry(t.Context())
	require.NoError(t, err)
	assert.Len(t, builtins, reg.Count(), "builtin.ProviderNames() must match DefaultRegistry count")

	root := filepath.Join("..", "..")
	readmeBytes, err := os.ReadFile(filepath.Join(root, "README.md"))
	require.NoError(t, err)
	homeBytes, err := os.ReadFile(filepath.Join(root, "home", "_index.md"))
	require.NoError(t, err)

	problems := checkProviderDocsSync(string(readmeBytes), string(homeBytes), len(builtins), len(officials), all)
	assert.Empty(t, problems, "root docs provider counts/tables drifted from builtin + official registries:\n%s", strings.Join(problems, "\n"))
}

func TestCheckProviderDocsSync_DetectsDrift(t *testing.T) {
	t.Parallel()

	staleReadme := `
scafctl ships with 11 built-in providers and 11 official plugin providers
- **Providers**: 11 built-in + 11 official plugin providers
## Providers
scafctl ships with 22 providers: 11 compiled in (built-in) and 11 distributed as auto-fetched plugins (official).
| ` + "`cel`" + ` | Eval |
## Next
`
	staleHome := `
22 PROVIDERS
11 built-in providers and 11 official plugin providers
## Providers
` + "`cel`" + ` | ` + "`http`" + `
All 22 providers
---
`
	problems := checkProviderDocsSync(staleReadme, staleHome, 11, 13, []string{"cel", "cosign", "http"})
	assert.NotEmpty(t, problems)
	joined := strings.Join(problems, "\n")
	assert.Contains(t, joined, "README.md missing expected provider count phrase")
	assert.Contains(t, joined, "README.md provider table")
	assert.Contains(t, joined, "home/_index.md missing expected provider count phrase")
	assert.Contains(t, joined, "home/_index.md provider list")
}
