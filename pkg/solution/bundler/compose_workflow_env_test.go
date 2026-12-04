// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package bundler

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCompose_WorkflowEnvMergeAndConflict(t *testing.T) {
	t.Parallel()

	t.Run("merges disjoint workflow.env keys across root and composed partials", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		part := []byte(`spec:
  workflow:
    env:
      GOWORK: "off"
    actions:
      build:
        provider: exec
        inputs:
          command: go build
`)
		require.NoError(t, os.WriteFile(filepath.Join(dir, "part.yaml"), part, 0o600))

		rootRaw := []byte(`apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: test
  version: 1.0.0
compose:
  - part.yaml
spec:
  workflow:
    env:
      CGO_ENABLED: "0"
`)
		var sol solution.Solution
		require.NoError(t, sol.LoadFromBytes(rootRaw))
		merged, err := Compose(&sol, dir)
		require.NoError(t, err)
		require.NotNil(t, merged.Spec.Workflow)
		assert.Equal(t, "0", merged.Spec.Workflow.Env["CGO_ENABLED"].Literal)
		assert.Equal(t, "off", merged.Spec.Workflow.Env["GOWORK"].Literal)
	})

	t.Run("rejects duplicate workflow.env key across composed files", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		part := []byte(`spec:
  workflow:
    env:
      CGO_ENABLED: "1"
`)
		require.NoError(t, os.WriteFile(filepath.Join(dir, "part.yaml"), part, 0o600))

		rootRaw := []byte(`apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: test
  version: 1.0.0
compose:
  - part.yaml
spec:
  workflow:
    env:
      CGO_ENABLED: "0"
`)
		var sol solution.Solution
		require.NoError(t, sol.LoadFromBytes(rootRaw))
		_, err := Compose(&sol, dir)
		require.Error(t, err)
		assert.Contains(t, err.Error(), `duplicate workflow.env key "CGO_ENABLED"`)
	})
}
