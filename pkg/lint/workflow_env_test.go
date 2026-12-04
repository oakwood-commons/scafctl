// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package lint

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/provider/builtin"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/solution/bundler"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestLintWorkflowEnv(t *testing.T) {
	t.Parallel()

	reg, err := builtin.DefaultRegistry(t.Context())
	require.NoError(t, err)

	t.Run("valid workflow.env marks referenced resolver as used", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		solFile := filepath.Join(dir, "solution.yaml")
		raw := []byte(`apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: wf-env-valid
  version: 1.0.0
  description: Test valid workflow.env
spec:
  resolvers:
    cacheDir:
      description: Cache directory
      resolve:
        with:
          - provider: static
            inputs:
              value: /tmp/cache
  workflow:
    env:
      CGO_ENABLED: "0"
      CACHE_DIR:
        rslvr: cacheDir
    actions:
      build:
        description: Build binary
        provider: exec
        inputs:
          command: go build ./...
`)
		require.NoError(t, os.WriteFile(solFile, raw, 0o600))
		var sol solution.Solution
		require.NoError(t, sol.LoadFromBytes(raw))
		sol.SetPath(solFile)

		res := Solution(&sol, solFile, reg)
		for _, f := range res.Findings {
			assert.NotEqual(t, SeverityError, f.Severity, "unexpected error finding: %+v", f)
			assert.NotEqual(t, "unused-resolver", f.RuleName, "resolver referenced by workflow.env must not be reported unused")
		}
	})

	t.Run("invalid env key, invalid CEL, and __actions in workflow.env produce targeted locations", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		solFile := filepath.Join(dir, "solution.yaml")
		raw := []byte(`apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: wf-env-invalid
  version: 1.0.0
  description: Test invalid workflow.env
spec:
  workflow:
    env:
      BAD-KEY: "1"
      BROKEN_EXPR:
        expr: "1 + ("
      ACT_REF:
        expr: "__actions.build.status"
    actions:
      build:
        description: Build binary
        provider: exec
        inputs:
          command: go build ./...
`)
		require.NoError(t, os.WriteFile(solFile, raw, 0o600))
		var sol solution.Solution
		require.NoError(t, sol.LoadFromBytes(raw))
		sol.SetPath(solFile)

		res := Solution(&sol, solFile, reg)
		locations := make([]string, 0, len(res.Findings))
		for _, f := range res.Findings {
			locations = append(locations, f.RuleName+"@"+f.Location)
		}
		assert.Contains(t, locations, "workflow-validation@workflow.env.BAD-KEY")
		assert.Contains(t, locations, "invalid-expression@workflow.env.BROKEN_EXPR")
		assert.Contains(t, locations, "workflow-validation@workflow.env.ACT_REF")
	})

	t.Run("composed partial contributing workflow.env passes compose-part schema lint", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		partFile := filepath.Join(dir, "workflow.yaml")
		partRaw := []byte(`spec:
  workflow:
    env:
      CGO_ENABLED: "0"
    actions:
      build:
        description: Build binary
        provider: exec
        inputs:
          command: go build ./...
`)
		require.NoError(t, os.WriteFile(partFile, partRaw, 0o600))

		rootFile := filepath.Join(dir, "solution.yaml")
		rootRaw := []byte(`apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: composed-wf-env
  version: 1.0.0
  description: Test composed workflow.env
compose:
  - workflow.yaml
spec: {}
`)
		require.NoError(t, os.WriteFile(rootFile, rootRaw, 0o600))
		var sol solution.Solution
		require.NoError(t, sol.LoadFromBytes(rootRaw))
		sol.SetPath(rootFile)
		composed, err := bundler.Compose(&sol, dir)
		require.NoError(t, err)

		res := Solution(composed, rootFile, reg)
		for _, f := range res.Findings {
			assert.NotEqual(t, SeverityError, f.Severity, "unexpected error finding: %+v", f)
		}
	})
}
